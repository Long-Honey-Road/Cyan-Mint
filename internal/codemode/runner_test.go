package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func testRunner(t *testing.T, mode string) *Runner {
	t.Helper()
	return &Runner{
		Program: os.Args[0], Args: []string{"-test.run=^TestWorkerProcess$", "--", mode},
		IdleTimeout: time.Second, Lifetime: 5 * time.Second, MaxCalls: 2,
	}
}

func TestRunnerSequentialWorkerCalls(t *testing.T) {
	r := testRunner(t, "sequential")
	var aliases []string
	res, err := r.Run(t.Context(), RunRequest{ID: "test", Code: "script", Tools: []ToolAlias{{Alias: "read"}, {Alias: "write"}}},
		func(_ context.Context, alias string, args json.RawMessage) (ToolReply, error) {
			aliases = append(aliases, alias)
			if string(args) != "{}" {
				t.Errorf("args = %s", args)
			}
			return ToolReply{Outcome: json.RawMessage(`{"status":"succeeded","value":42}`)}, nil
		})
	if err != nil || string(res.Value) != "42" || strings.Join(aliases, ",") != "read,write" {
		t.Fatalf("result = %+v, calls = %v, error = %v", res, aliases, err)
	}
}

func TestRunnerRejectsPipelinedCallAndCancelsHandler(t *testing.T) {
	r := testRunner(t, "pipeline")
	calls := 0
	_, err := r.Run(t.Context(), RunRequest{ID: "test", Code: "script", Tools: []ToolAlias{{Alias: "read"}}},
		func(ctx context.Context, _ string, _ json.RawMessage) (ToolReply, error) {
			calls++
			<-ctx.Done()
			return ToolReply{}, ctx.Err()
		})
	if !errors.Is(err, ErrProtocol) || calls > 1 {
		t.Fatalf("calls = %d, error = %v", calls, err)
	}
}

func TestRunnerStopsOnTimeoutOrLostWorker(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want error
	}{
		{"hang", ErrWorkerTimeout},
		{"exit", ErrWorkerLost},
		{"oversized", ErrProtocol},
		{"oversized_result", ErrProtocol},
		{"oversized_log", ErrProtocol},
		{"oversized_diagnostic", ErrProtocol},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			r := testRunner(t, tc.mode)
			if tc.mode == "hang" {
				r.IdleTimeout = 150 * time.Millisecond
			}
			_, err := r.Run(t.Context(), RunRequest{ID: "test", Code: "script"}, nil)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestRunnerRejectsUnknownAliasAndCapsCalls(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want error
		runs int
	}{
		{"unknown", ErrProtocol, 0},
		{"sequential", nil, 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			r := testRunner(t, tc.mode)
			r.MaxCalls = 1
			count := 0
			_, err := r.Run(t.Context(), RunRequest{ID: "test", Code: "script", Tools: []ToolAlias{{Alias: "read"}, {Alias: "write"}}},
				func(ctx context.Context, alias string, args json.RawMessage) (ToolReply, error) {
					count++
					return ToolReply{Outcome: json.RawMessage(`{"status":"denied"}`)}, nil
				})
			if !errors.Is(err, tc.want) || tc.runs != count {
				t.Fatalf("calls = %d, error = %v", count, err)
			}
		})
	}
}

func TestRunnerCancellationCancelsTool(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := testRunner(t, "sequential")
	_, err := r.Run(ctx, RunRequest{ID: "test", Code: "script", Tools: []ToolAlias{{Alias: "read"}}},
		func(ctx context.Context, _ string, _ json.RawMessage) (ToolReply, error) {
			cancel()
			<-ctx.Done()
			return ToolReply{}, ctx.Err()
		})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
}

func TestWorkerProcess(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	start, err := readFrame(os.Stdin)
	if err != nil || start.Start == nil || start.Start.Request.ID != "test" || len(os.Environ()) != 0 {
		os.Exit(2)
	}
	mode := os.Args[len(os.Args)-1]
	switch mode {
	case "exit":
		os.Exit(1)
	case "hang":
		time.Sleep(time.Minute)
	case "oversized":
		_, _ = os.Stdout.Write([]byte{255, 255, 255, 255})
	case "oversized_result", "oversized_log", "oversized_diagnostic":
		result := RunResult{Value: json.RawMessage("null")}
		switch mode {
		case "oversized_result":
			result.Value, _ = json.Marshal(strings.Repeat("x", 64<<10))
		case "oversized_log":
			result.Log = strings.Repeat("x", (8<<10)+1)
		case "oversized_diagnostic":
			result.Value = nil
			result.Error = strings.Repeat("x", 1025)
		}
		_ = writeFrame(os.Stdout, frame{Finished: &finishFrame{Permit: start.Start.Permit, RunResult: result}})
	case "unknown":
		_ = writeFrame(os.Stdout, frame{Call: &callFrame{Seq: 1, Permit: start.Start.Permit, Alias: "unknown", Args: json.RawMessage("{}")}})
	case "pipeline":
		for seq := uint32(1); seq <= 2; seq++ {
			_ = writeFrame(os.Stdout, frame{Call: &callFrame{Seq: seq, Permit: start.Start.Permit, Alias: "read", Args: json.RawMessage("{}")}})
		}
	case "sequential":
		permit := start.Start.Permit
		for i, alias := range []string{"read", "write"} {
			seq := uint32(i + 1)
			if err := writeFrame(os.Stdout, frame{Call: &callFrame{Seq: seq, Permit: permit, Alias: alias, Args: json.RawMessage("{}")}}); err != nil {
				os.Exit(2)
			}
			reply, err := readFrame(os.Stdin)
			if err != nil || reply.Reply == nil || reply.Reply.Seq != seq {
				os.Exit(2)
			}
			permit = reply.Reply.Permit
		}
		_ = writeFrame(os.Stdout, frame{Finished: &finishFrame{Permit: permit, RunResult: RunResult{Value: json.RawMessage("42")}}})
	}
	os.Exit(0)
}
