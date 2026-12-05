package codemode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

const WorkerArgument = "--code-mode-worker"

type Evaluator func(context.Context, RunRequest, InvokeTool, EmitPartial) RunResult

// RunWorker serves one script in a dedicated process. Its caller exits on channel loss.
func RunWorker(ctx context.Context, in io.Reader, out io.Writer, evaluate Evaluator) error {
	ctx, lost := context.WithCancelCause(ctx)
	defer lost(nil)
	replies := make(chan frame, 1)
	go func() {
		for {
			message, err := readFrame(in)
			if err != nil {
				lost(err)
				return
			}
			select {
			case replies <- message:
			case <-ctx.Done():
				return
			default:
				lost(fmt.Errorf("%w: unsolicited daemon message", ErrProtocol))
				return
			}
		}
	}()

	initCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	start, err := awaitFrame(initCtx, replies)
	stop()
	if err != nil {
		return err
	}
	if start.Start == nil || start.Start.Permit == "" || len(start.Start.Request.Code) > MaxCode {
		return fmt.Errorf("%w: expected a start frame", ErrProtocol)
	}
	finished := make(chan error, 1)
	go func() {
		permit := start.Start.Permit
		seq := uint32(0)
		exchange := func(ctx context.Context, call callFrame) (*replyFrame, error) {
			seq++
			call.Seq, call.Permit = seq, permit
			if err := writeFrame(out, frame{Call: &call}); err != nil {
				lost(err)
				return nil, err
			}
			message, err := awaitFrame(ctx, replies)
			if err != nil {
				return nil, err
			}
			if message.Reply == nil || message.Reply.Seq != seq || message.Reply.Permit == "" {
				err := fmt.Errorf("%w: unexpected reply", ErrProtocol)
				lost(err)
				return nil, err
			}
			permit = message.Reply.Permit
			return message.Reply, nil
		}
		toolLimit, checkpointLimit := false, false
		invoke := func(ctx context.Context, alias string, args json.RawMessage) (ToolReply, error) {
			if toolLimit {
				return ToolReply{Outcome: json.RawMessage(toolLimitOutcome)}, nil
			}
			reply, err := exchange(ctx, callFrame{Alias: alias, Args: args})
			if err != nil {
				return ToolReply{}, err
			}
			toolLimit = reply.ToolLimit
			return reply.ToolReply, nil
		}
		emit := func(ctx context.Context, partial json.RawMessage) (bool, error) {
			if checkpointLimit || len(partial) > MaxPartial || !json.Valid(partial) {
				return false, nil
			}
			reply, err := exchange(ctx, callFrame{Partial: partial})
			if err != nil {
				return false, err
			}
			checkpointLimit = string(reply.Outcome) != "true"
			return !checkpointLimit, nil
		}
		result := evaluate(ctx, start.Start.Request, invoke, emit)
		finished <- writeFrame(out, frame{Finished: &finishFrame{Permit: permit, RunResult: result}})
	}()
	select {
	case err := <-finished:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func awaitFrame(ctx context.Context, frames <-chan frame) (frame, error) {
	select {
	case message := <-frames:
		return message, context.Cause(ctx)
	case <-ctx.Done():
		return frame{}, context.Cause(ctx)
	}
}
