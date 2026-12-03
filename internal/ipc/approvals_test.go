package ipc

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
)

func TestApprovalControlReconnectsAndConsumesOnlyOnce(t *testing.T) {
	id := tools.ToolID{SourceID: "local:demo", Name: "change"}
	policy, err := tools.ParsePolicy(strings.NewReader(`format_version = 1
[[exceptions]]
source = "local:demo"
name = "change"
decision = "ask"
`))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := tools.OpenJournal(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	d, err := tools.NewDispatcher(policy, journal, tools.Registration{
		ID: id, Parameters: json.RawMessage(`{"type":"object"}`),
		Call: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"mode":"on"}`), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	d = d.WithApprovals(time.Second)
	connect := func() (net.Conn, *json.Decoder) {
		t.Helper()
		server, client := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			serveClient(context.Background(), server, nil, d)
		}()
		t.Cleanup(func() {
			client.Close()
			<-done
		})
		if err := client.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		return client, json.NewDecoder(client)
	}
	first, firstDec := connect()
	request(t, first, `{"type":"approvals_list","request_id":"initial"}`)
	if msg := readMessage(t, firstDec, "approvals_snapshot"); len(msg.Approvals) != 0 || msg.RequestID != "initial" {
		t.Fatalf("initial approvals = %+v", msg)
	}
	invoke, invokeDec := connect()
	request(t, invoke, `{"type":"tool_invoke","tool_id":{"source":"local:demo","name":"change"}}`)
	pending := readMessage(t, firstDec, "approvals_snapshot")
	if len(pending.Approvals) != 1 {
		t.Fatalf("pending approvals = %+v", pending)
	}
	callID := pending.Approvals[0].CallID
	first.Close()

	next, nextDec := connect()
	request(t, next, `{"type":"approvals_list","request_id":"reconnect"}`)
	pending = readMessage(t, nextDec, "approvals_snapshot")
	if len(pending.Approvals) != 1 || pending.Approvals[0].CallID != callID {
		t.Fatalf("approvals after reconnect = %+v", pending)
	}
	allow := fmt.Sprintf(`{"type":"approval_allow","request_id":"decision","call_id":%q}`, callID)
	request(t, next, allow)
	decision := readMessage(t, nextDec, "approval_resolved")
	if decision.CallID != callID || decision.RequestID != "decision" {
		t.Fatalf("approval reply = %+v", decision)
	}
	if msg := readMessage(t, nextDec, "approvals_snapshot"); len(msg.Approvals) != 0 {
		t.Fatalf("approvals after decision = %+v", msg)
	}
	if out := readMessage(t, invokeDec, "tool_outcome"); out.Outcome == nil || out.Outcome.Status != tools.Succeeded {
		t.Fatalf("tool outcome = %+v", out)
	}
	request(t, next, allow)
	if msg := readMessage(t, nextDec, "rejected"); msg.Code != "approval_not_pending" {
		t.Fatalf("repeated approval = %+v", msg)
	}
}
