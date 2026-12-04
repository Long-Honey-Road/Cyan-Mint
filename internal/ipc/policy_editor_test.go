package ipc

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
)

func TestPolicyEditorPreviewsAndPersistsRules(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.toml")
	initial := []byte(`format_version = 1
[groups.changes]
title = "Change state"
tools = [{ source = "local:demo", name = "set_mode" }]
[groups.other]
title = "Other tools"
[defaults]
changes = "ask"
[[exceptions]]
source = "local:offline"
name = "reconnect"
decision = "deny"
`)
	if err := os.WriteFile(path, initial, 0600); err != nil {
		t.Fatal(err)
	}
	journal, err := tools.OpenJournal(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	id := tools.ToolID{SourceID: "local:demo", Name: "set_mode"}
	reg := tools.Registration{ID: id, Parameters: json.RawMessage(`{"type":"object"}`), Call: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage("{}"), nil
	}}
	newDispatcher := func() *tools.Dispatcher {
		t.Helper()
		policy, err := tools.LoadPolicyFile(path)
		if err != nil {
			t.Fatal(err)
		}
		dispatcher, err := tools.NewDispatcher(policy, journal, reg)
		if err != nil {
			t.Fatal(err)
		}
		return dispatcher.WithApprovals(time.Second)
	}
	dispatcher := newDispatcher()
	server, client := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveClient(context.Background(), server, nil, dispatcher)
	}()
	defer func() { client.Close(); <-done }()
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	enc, dec := json.NewEncoder(client), json.NewDecoder(client)
	request := func(msg ClientMessage) ServerMessage {
		t.Helper()
		msg.RequestID = "policy-test"
		if err := enc.Encode(msg); err != nil {
			t.Fatal(err)
		}
		var reply ServerMessage
		if err := dec.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if reply.RequestID != msg.RequestID {
			t.Fatalf("unexpected reply: %+v", reply)
		}
		return reply
	}

	list := request(ClientMessage{Type: "tools_list"})
	if list.PolicyRevision == "" || list.Tools[0].Decision != tools.Ask {
		t.Fatalf("unexpected initial policy: %+v", list)
	}
	edits := &tools.PolicyEdits{
		Groups:  []tools.GroupEdit{{ID: "changes", Default: tools.Allow}},
		Tools:   []tools.ToolEdit{{Tool: id, GroupID: "changes", Exception: tools.Allow}},
		Sources: []tools.SourceEdit{{Source: id.SourceID, Blocked: true}},
	}
	change := ClientMessage{Type: "policy_preview", PolicyRevision: list.PolicyRevision, PolicyEdits: edits}
	preview := request(change)
	if preview.Type != "policy_preview" || len(preview.Impact) != 1 ||
		preview.Impact[0].Before != tools.Ask || preview.Impact[0].After != tools.Deny ||
		preview.Impact[0].AfterRule != "deny:source" {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	if got := dispatcher.Explain(id); got.Decision != tools.Ask {
		t.Fatalf("preview changed live policy: %+v", got)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(initial) {
		t.Fatalf("preview changed policy file: %v", err)
	}

	change.Type = "policy_apply"
	applied := request(change)
	if applied.Type != "policy_applied" || applied.PolicyRevision == list.PolicyRevision ||
		applied.Tools[0].Exception != tools.Allow || !applied.Tools[0].SourceBlocked {
		t.Fatalf("unexpected apply reply: %+v", applied)
	}
	call := request(ClientMessage{Type: "tool_invoke", ToolID: &id})
	if call.Outcome == nil || call.Outcome.Status != tools.Denied || call.Outcome.Rule != "deny:source" {
		t.Fatalf("live dispatcher did not use new rules: %+v", call.Outcome)
	}
	if stale := request(change); stale.Code != "policy_conflict" {
		t.Fatalf("stale edit was accepted: %+v", stale)
	}
	if got := newDispatcher().Explain(id); got.Decision != tools.Deny || got.Rule != "deny:source" {
		t.Fatalf("updated policy was not persisted: %+v", got)
	}

	move := ClientMessage{Type: "policy_apply", PolicyRevision: applied.PolicyRevision, PolicyEdits: &tools.PolicyEdits{
		Tools:   []tools.ToolEdit{{Tool: id, GroupID: "other", Blocked: true}},
		Sources: []tools.SourceEdit{{Source: id.SourceID, Blocked: false}},
	}}
	moved := request(move)
	if moved.Type != "policy_applied" || len(moved.Tools) != 1 {
		t.Fatalf("unexpected move reply: %+v", moved)
	}
	if got := moved.Tools[0]; got.Rule != "deny:tool" || got.GroupID != "other" || got.Exception != "" || got.SourceBlocked {
		t.Fatalf("tool move or rule removal was not applied: %+v", got)
	}

	persisted, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(persisted, []byte("tools = [\n")) ||
		bytes.Contains(persisted, []byte("[[groups.")) {
		t.Fatalf("group tools should remain a multiline list of inline tables:\n%s", persisted)
	}
	if !bytes.Contains(persisted, []byte("local:offline")) {
		t.Fatal("apply erased an unrelated rule for an offline tool")
	}
	if err := os.WriteFile(path, append(persisted, []byte("\n# manual edit\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	change.PolicyRevision = moved.PolicyRevision
	if stale := request(change); stale.Code != "policy_file_changed" {
		t.Fatalf("manual edit was overwritten: %+v", stale)
	}
}
