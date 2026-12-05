package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"
)

func TestWorkerReturnsWhileEvaluatorComputesAfterParentEOF(t *testing.T) {
	in, send := io.Pipe()
	defer send.Close()
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	finished := make(chan error, 1)
	go func() {
		finished <- RunWorker(t.Context(), in, io.Discard, func(context.Context, RunRequest, InvokeTool, EmitPartial) RunResult {
			close(started)
			<-release
			return RunResult{Value: json.RawMessage("null")}
		})
	}()
	if err := writeFrame(send, frame{Start: &startFrame{
		Request: RunRequest{ID: "test", Code: "while (true) {}"}, Permit: "first",
	}}); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := send.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker stayed up after losing the daemon")
	}
}

func TestWorkerExchangesStructuredReply(t *testing.T) {
	in, send := io.Pipe()
	recv, out := io.Pipe()
	defer send.Close()
	defer recv.Close()
	done := make(chan error, 1)
	go func() {
		done <- RunWorker(t.Context(), in, out, func(ctx context.Context, req RunRequest, invoke InvokeTool, _ EmitPartial) RunResult {
			reply, err := invoke(ctx, "status", json.RawMessage("{}"))
			if err != nil {
				return RunResult{Error: err.Error()}
			}
			return RunResult{Value: reply.Outcome}
		})
	}()
	if err := writeFrame(send, frame{Start: &startFrame{
		Request: RunRequest{ID: "test", Code: "script", Tools: []ToolAlias{{Alias: "status"}}}, Permit: "first",
	}}); err != nil {
		t.Fatal(err)
	}
	call, err := readFrame(recv)
	if err != nil || call.Call == nil || call.Call.Alias != "status" || call.Call.Permit != "first" {
		t.Fatalf("call = %+v, error = %v", call, err)
	}
	if err := writeFrame(send, frame{Reply: &replyFrame{Seq: 1, Permit: "second",
		ToolReply: ToolReply{Outcome: json.RawMessage(`{"status":"denied"}`)},
	}}); err != nil {
		t.Fatal(err)
	}
	finish, err := readFrame(recv)
	if err != nil || finish.Finished == nil || finish.Finished.Permit != "second" || string(finish.Finished.Value) != `{"status":"denied"}` {
		t.Fatalf("finish = %+v, error = %v", finish, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
