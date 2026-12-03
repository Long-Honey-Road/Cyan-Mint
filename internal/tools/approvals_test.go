package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestApprovalIsConsumedOnceBeforeToolExecution(t *testing.T) {
	policy, err := ParsePolicy(strings.NewReader(samplePolicy))
	if err != nil {
		t.Fatal(err)
	}
	var records []Record
	var calls int
	d, err := NewDispatcher(policy, auditFunc(func(record Record) error {
		records = append(records, record)
		return nil
	}), exampleTool(prod, func(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
		calls++
		if len(records) != 3 || records[0].Status != AwaitingApproval || records[1].Status != ApprovalGranted || records[2].Status != Started ||
			string(args) != `{"enabled":true}` {
			t.Errorf("before call: records = %+v, args = %s", records, args)
		}
		return json.RawMessage(`{"done":true}`), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	d = d.WithApprovals(time.Second)
	updates, unsubscribe := d.SubscribeApprovals()
	defer unsubscribe()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = WithCaller(ctx, Caller{Source: "loom_chat", ChatID: "chat", TurnID: 1})
	done := make(chan Outcome, 1)
	go func() {
		result, err := d.Invoke(ctx, Invocation{Tool: prod, Args: json.RawMessage(`{"enabled":true}`)})
		if err != nil {
			t.Error(err)
		}
		done <- result
	}()
	select {
	case <-updates:
	case <-ctx.Done():
		t.Fatal("approval was not published")
	}
	pending := d.ListApprovals()
	if len(pending) != 1 || pending[0].Tool != prod || pending[0].Caller.ChatID != "chat" ||
		string(pending[0].Args) != `{"enabled":true}` || calls != 0 {
		t.Fatalf("waiting approval = %+v, calls = %d", pending, calls)
	}
	id := pending[0].CallID
	if err := d.ResolveApproval(id, true); err != nil {
		t.Fatal(err)
	}
	if err := d.ResolveApproval(id, true); !errors.Is(err, ErrApprovalNotFound) {
		t.Fatalf("duplicate approval error = %v", err)
	}
	result := <-done
	if result.CallID != id || result.Status != Succeeded || calls != 1 || len(records) != 4 {
		t.Fatalf("result = %+v, calls = %d, records = %+v", result, calls, records)
	}
}

func TestApprovalExpiresWithoutStartingTool(t *testing.T) {
	policy, err := ParsePolicy(strings.NewReader(samplePolicy))
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewDispatcher(policy, auditFunc(func(Record) error { return nil }),
		exampleTool(prod, func(context.Context, json.RawMessage) (json.RawMessage, error) {
			t.Error("expired approval ran the tool")
			return nil, nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	d = d.WithApprovals(10 * time.Millisecond)
	ctx := WithCaller(context.Background(), Caller{Source: "local_ipc"})
	out, err := d.Invoke(ctx, Invocation{Tool: prod, Args: json.RawMessage(`{"enabled":true}`)})
	if err != nil || out.Status != Denied || out.Code != "approval_expired" || len(d.ListApprovals()) != 0 {
		t.Fatalf("out = %+v, err = %v, pending = %+v", out, err, d.ListApprovals())
	}
}

func TestJournalRecoversInterruptedApprovalWithoutStartingIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	journal, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(Record{CallID: "pending", Tool: prod, Status: AwaitingApproval}); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		journal, err := OpenJournal(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.Close(); err != nil {
			t.Fatal(err)
		}
	}
	log, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(log), `"status":"interrupted"`) != 1 ||
		!strings.Contains(string(log), `"code":"approval_interrupted"`) ||
		strings.Contains(string(log), `"status":"started"`) {
		t.Fatalf("audit: %s", log)
	}
}

func TestDeclineIsDurableBeforeTheTurnCanResume(t *testing.T) {
	policy, err := ParsePolicy(strings.NewReader(samplePolicy))
	if err != nil {
		t.Fatal(err)
	}
	audit := make(chan Record, 4)
	d, err := NewDispatcher(policy, auditFunc(func(record Record) error {
		audit <- record
		return nil
	}), exampleTool(prod, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		t.Error("declined tool ran")
		return nil, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	d = d.WithApprovals(time.Second)
	updates, unsubscribe := d.SubscribeApprovals()
	defer unsubscribe()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	finishYield := make(chan struct{})
	ctx = context.WithValue(WithCaller(ctx, Caller{Source: "loom_chat"}), approvalWaitKey{},
		func(ctx context.Context, wait func(context.Context) error) error {
			_ = wait(ctx)
			<-finishYield
			return ctx.Err()
		})
	done := make(chan Outcome, 1)
	go func() {
		out, _ := d.Invoke(ctx, Invocation{Tool: prod, Args: json.RawMessage(`{"enabled":true}`)})
		done <- out
	}()
	defer func() {
		cancel()
		close(finishYield)
		if out := <-done; out.Status != Denied || out.Code != "approval_denied" {
			t.Errorf("decline was lost during cancellation: %+v", out)
		}
	}()
	select {
	case <-updates:
	case <-ctx.Done():
		t.Fatal("no approval published")
	}
	entry := d.ListApprovals()[0]
	if err := d.ResolveApproval(entry.CallID, false); err != nil {
		t.Fatal(err)
	}
	if record := <-audit; record.Status != AwaitingApproval {
		t.Fatalf("first record: %+v", record)
	}
	select {
	case record := <-audit:
		if record.Status != Denied || record.Code != "approval_denied" {
			t.Fatalf("decline record: %+v", record)
		}
	default:
		t.Fatal("acknowledged decline is missing from audit")
	}
}
