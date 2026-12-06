package codemode

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sync"
	"time"
)

type ToolAlias struct {
	Alias  string `json:"alias"`
	Source string `json:"source"`
	Name   string `json:"name"`
}

type RunRequest struct {
	ID    string      `json:"id"`
	Code  string      `json:"code"`
	Tools []ToolAlias `json:"tools"`
}

type RunResult struct {
	Value   json.RawMessage `json:"value,omitempty"`
	Log     string          `json:"log,omitempty"`
	Error   string          `json:"error,omitempty"`
	Partial json.RawMessage `json:"-"`
}

type ToolReply struct {
	Outcome json.RawMessage `json:"outcome"`
}

type InvokeTool func(context.Context, string, json.RawMessage) (ToolReply, error)

type EmitPartial func(context.Context, json.RawMessage) (bool, error)

const toolLimitOutcome = `{"status":"denied","code":"call_limit"}`

type Runner struct {
	Program     string
	Args        []string
	IdleTimeout time.Duration
	Lifetime    time.Duration
	MaxCalls    uint32
}

func (r *Runner) Run(ctx context.Context, req RunRequest, invoke InvokeTool) (result RunResult, runErr error) {
	if req.ID == "" || req.Code == "" || len(req.Code) > MaxCode {
		return RunResult{}, errors.New("invalid Code Mode run request")
	}
	life, stop := context.WithTimeoutCause(ctx, r.Lifetime, ErrWorkerTimeout)
	defer stop()
	ctx, cancel := context.WithCancelCause(life)
	defer cancel(nil)

	workerInput, send, err := os.Pipe()
	if err != nil {
		return RunResult{}, errors.Join(ErrWorkerStart, err)
	}
	defer workerInput.Close()
	defer send.Close()
	receive, workerOutput, err := os.Pipe()
	if err != nil {
		return RunResult{}, errors.Join(ErrWorkerStart, err)
	}
	defer receive.Close()
	defer workerOutput.Close()

	cmd := exec.CommandContext(ctx, r.Program, r.Args...)
	cmd.Dir = "/"
	cmd.Env = []string{}
	cmd.Stdin, cmd.Stdout = workerInput, workerOutput
	if err := cmd.Start(); err != nil {
		return RunResult{}, errors.Join(ErrWorkerStart, err)
	}
	workerInput.Close()
	workerOutput.Close()
	defer func() {
		cancel(nil)
		_ = cmd.Wait()
	}()

	state := runChannel{permit: rand.Text()}
	start := frame{Start: &startFrame{Request: req, Permit: state.permit}}
	events, readerDone := make(chan frame, 1), make(chan struct{})
	go func() {
		defer close(readerDone)
		state.readCalls(ctx, receive, req.Tools, events, cancel)
	}()
	defer func() {
		cancel(nil)
		receive.Close()
		<-readerDone
	}()
	closeWriter := context.AfterFunc(ctx, func() { send.Close() })
	defer closeWriter()

	var partial json.RawMessage
	defer func() {
		if runErr != nil || result.Error != "" {
			result.Partial = partial
		}
	}()

	outgoing := start
	var calls, updates uint32
	for {
		timer := time.AfterFunc(r.IdleTimeout, func() { cancel(ErrWorkerTimeout) })
		message, err := exchange(ctx, send, outgoing, events)
		timer.Stop()
		if err != nil {
			return RunResult{}, err
		}
		if message.Finished != nil {
			return message.Finished.RunResult, nil
		}

		request := message.Call
		reply := replyFrame{Seq: request.Seq}
		switch {
		case len(request.Partial) != 0:
			switch {
			case updates > maxPartialUpdates:
				return RunResult{}, fmt.Errorf("%w: checkpoint after refusal", ErrProtocol)
			case updates == maxPartialUpdates:
				reply.Outcome = json.RawMessage("false")
			default:
				partial = request.Partial
				reply.Outcome = json.RawMessage("true")
			}
			updates++
		case calls > r.MaxCalls:
			return RunResult{}, fmt.Errorf("%w: tool call after quota denial", ErrProtocol)
		case calls == r.MaxCalls:
			calls++
			reply.ToolLimit = true
			reply.Outcome = json.RawMessage(toolLimitOutcome)
		default:
			if invoke == nil {
				return RunResult{}, fmt.Errorf("%w: no tool bridge", ErrProtocol)
			}
			calls++
			// Loom's suspension hook must return before its turn can continue.
			outcome, err := invoke(ctx, request.Alias, request.Args)
			if cause := context.Cause(ctx); cause != nil {
				return RunResult{}, cause
			}
			if err != nil {
				return RunResult{}, err
			}
			if len(outcome.Outcome) > MaxToolReply {
				return RunResult{}, fmt.Errorf("%w: tool reply size", ErrProtocol)
			}
			reply.ToolReply = outcome
		}
		reply.Permit = state.nextPermit()
		outgoing = frame{Reply: &reply}
	}
}

func exchange(ctx context.Context, send *os.File, outgoing frame, events <-chan frame) (frame, error) {
	if err := writeFrame(send, outgoing); err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return frame{}, cause
		}
		return frame{}, fmt.Errorf("%w: write frame: %v", ErrWorkerLost, err)
	}
	select {
	case message := <-events:
		return message, context.Cause(ctx)
	case <-ctx.Done():
		return frame{}, context.Cause(ctx)
	}
}

type runChannel struct {
	mu     sync.Mutex
	permit string
}

func (s *runChannel) nextPermit() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.permit = rand.Text()
	return s.permit
}

func (s *runChannel) readCalls(ctx context.Context, r *os.File, aliases []ToolAlias,
	events chan<- frame, cancel context.CancelCauseFunc) {
	for seq := uint32(1); ; seq++ {
		message, err := readFrame(r)
		if err == nil {
			err = s.accept(message, seq, aliases)
		} else if !errors.Is(err, ErrProtocol) {
			err = errors.Join(ErrWorkerLost, err)
		}
		if err != nil {
			cancel(err)
			return
		}
		select {
		case events <- message:
		case <-ctx.Done():
			return
		}
		if message.Finished != nil {
			return
		}
	}
}

func (s *runChannel) accept(message frame, seq uint32, aliases []ToolAlias) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.permit == "" {
		return fmt.Errorf("%w: message before tool reply", ErrProtocol)
	}
	if message.Finished != nil {
		res := message.Finished
		if res.Permit != s.permit || (len(res.Value) == 0) == (res.Error == "") {
			return fmt.Errorf("%w: expected a result or an error", ErrProtocol)
		}
		if len(res.Value) > MaxResult || len(res.Log) > MaxLog || len(res.Error) > MaxDiagnostic {
			return fmt.Errorf("%w: finished payload size", ErrProtocol)
		}
		return nil
	}
	call := message.Call
	if call == nil || call.Seq != seq || call.Permit != s.permit {
		return fmt.Errorf("%w: unexpected call", ErrProtocol)
	}
	if len(call.Partial) != 0 {
		if call.Alias != "" || len(call.Args) != 0 || len(call.Partial) > MaxPartial {
			return fmt.Errorf("%w: invalid checkpoint frame", ErrProtocol)
		}
	} else if !slices.ContainsFunc(aliases, func(tool ToolAlias) bool { return tool.Alias == call.Alias }) {
		return fmt.Errorf("%w: unknown worker tool", ErrProtocol)
	}
	// The next token is revealed only in Reply, which rules out pipelining.
	s.permit = ""
	return nil
}
