package ipc

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
)

func TestLocalToolCommandsUseDispatcher(t *testing.T) {
	id := tools.ToolID{SourceID: "local:demo", Name: "status"}
	p, err := tools.ParsePolicy(strings.NewReader(`format_version = 1
[groups.diagnostics]
title = "Read demo state"
tools = [{ source = "local:demo", name = "status" }]
[groups.empty]
title = "Blocked group"
[defaults]
diagnostics = "ask"
[[denies]]
group = "empty"
[[exceptions]]
source = "local:demo"
name = "status"
decision = "allow"
`))
	if err != nil {
		t.Fatal(err)
	}
	j, err := tools.OpenJournal(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	d, err := tools.NewDispatcher(p, j, tools.Registration{
		ID:         id,
		Parameters: json.RawMessage(`{"type":"object"}`),
		Call: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"mode":"off"}`), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	server, client := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveClient(context.Background(), server, nil, d)
	}()
	defer func() {
		client.Close()
		<-done
	}()
	if err := client.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	enc, dec := json.NewEncoder(client), json.NewDecoder(client)
	request := func(msg ClientMessage) ServerMessage {
		t.Helper()
		msg.RequestID = "test"
		if err := enc.Encode(msg); err != nil {
			t.Fatal(err)
		}
		var response ServerMessage
		if err := dec.Decode(&response); err != nil {
			t.Fatal(err)
		}
		if response.RequestID != msg.RequestID {
			t.Fatalf("response request ID = %q", response.RequestID)
		}
		return response
	}
	list := request(ClientMessage{Type: "tools_list"})
	if list.Type != "tools_list" || len(list.Tools) != 1 || list.Tools[0].Tool != id {
		t.Fatalf("list = %+v", list)
	}
	if got := list.Tools[0]; got.GroupID != "diagnostics" || got.Exception != tools.Allow || got.Rule != "exception" {
		t.Fatalf("group membership and exception were not independently reported: %+v", got)
	}
	if len(list.Groups) != 2 || list.Groups[0].ID != "diagnostics" ||
		list.Groups[0].Title != "Read demo state" || list.Groups[0].Default != tools.Ask ||
		list.Groups[0].Blocked || list.Groups[1].ID != "empty" || !list.Groups[1].Blocked {
		t.Fatalf("permission groups = %+v", list.Groups)
	}
	access := request(ClientMessage{Type: "tool_explain", ToolID: &id})
	if access.Access == nil || access.Access.Decision != tools.Allow || access.Access.Rule != "exception" {
		t.Fatalf("access = %+v", access.Access)
	}
	out := request(ClientMessage{Type: "tool_invoke", ToolID: &id})
	if out.Outcome == nil || out.Outcome.Status != tools.Succeeded || string(out.Outcome.Value) != `{"mode":"off"}` {
		t.Fatalf("outcome = %+v", out.Outcome)
	}
	args := json.RawMessage(`{"data":"` + strings.Repeat("a", (64<<10)-len(`{"data":""}`)) + `"}`)
	out = request(ClientMessage{Type: "tool_invoke", ToolID: &id, Args: args})
	if out.Outcome == nil || out.Outcome.Status != tools.Succeeded {
		t.Fatalf("64 KiB argument object was not accepted: %+v", out.Outcome)
	}
}
