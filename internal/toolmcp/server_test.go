//go:build loom_dispatcher

package toolmcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestIncomingMCPUsesDispatcherViewAndRights(t *testing.T) {
	var calls [3]atomic.Int32
	const configuredPolicy = `format_version = 1
[[exceptions]]
source = "local:approved"
name = "set_mode"
decision = "allow"
[[exceptions]]
source = "local:confirm"
name = "set_mode"
decision = "ask"
[[exceptions]]
source = "local:private"
name = "set_mode"
decision = "allow"
`
	policy, err := tools.ParsePolicy(strings.NewReader(configuredPolicy + `
[[denies]]
source = "local:private"
`))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := tools.OpenJournal(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	var registrations []tools.Registration
	for i, source := range []string{"local:approved", "local:confirm", "local:private"} {
		registrations = append(registrations, tools.Registration{
			ID:         tools.ToolID{SourceID: source, Name: "set_mode"},
			Parameters: json.RawMessage(`{"type":"object"}`),
			Call: func(context.Context, json.RawMessage) (json.RawMessage, error) {
				calls[i].Add(1)
				return json.RawMessage(`"on"`), nil
			},
		})
	}
	d, err := tools.NewDispatcher(policy, journal, registrations...)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(NewHandler(d))
	defer s.Close()
	ctx := context.Background()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: s.URL, HTTPClient: s.Client()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog := d.Catalog()
	if len(list.Tools) != 2 || list.Tools[0].Name != catalog[0].Name || list.Tools[1].Name != catalog[1].Name {
		t.Fatalf("unexpected MCP list: %+v", list.Tools)
	}
	previousPolicy, err := tools.ParsePolicy(strings.NewReader(configuredPolicy))
	if err != nil {
		t.Fatal(err)
	}
	previousDispatcher, err := tools.NewDispatcher(previousPolicy, journal, registrations...)
	if err != nil {
		t.Fatal(err)
	}
	hidden := previousDispatcher.Catalog()[2].Name
	cases := []struct {
		name   string
		status tools.Status
		code   string
	}{
		{catalog[0].Name, tools.Succeeded, ""},
		{catalog[1].Name, tools.ApprovalRequired, "approval_required"},
		{hidden, tools.Denied, "forbidden"},
		{"not_registered", tools.Denied, "unknown_tool"},
	}
	for _, tt := range cases {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tt.name})
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var out tools.Outcome
		wantError := tt.status != tools.Succeeded
		if err := json.Unmarshal(data, &out); err != nil || out.Status != tt.status || out.Code != tt.code || result.IsError != wantError {
			t.Fatalf("MCP tool %q: out = %+v, isError = %v, err = %v", tt.name, out, result.IsError, err)
		}
	}
	if calls[0].Load() != 1 || calls[1].Load() != 0 || calls[2].Load() != 0 {
		t.Fatalf("unexpected calls: %d / %d / %d", calls[0].Load(), calls[1].Load(), calls[2].Load())
	}
}

func TestIncomingMCPDisconnectCancelsCall(t *testing.T) {
	id := tools.ToolID{SourceID: "local:approved", Name: "wait"}
	policy, err := tools.ParsePolicy(strings.NewReader(`format_version = 1
[[exceptions]]
source = "local:approved"
name = "wait"
decision = "allow"
`))
	if err != nil {
		t.Fatal(err)
	}
	started, stopped, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	d, err := tools.NewDispatcher(policy, &memoryJournal{}, tools.Registration{
		ID:         id,
		Parameters: json.RawMessage(`{"type":"object"}`),
		Call: func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
			close(started)
			select {
			case <-ctx.Done():
				close(stopped)
				return nil, ctx.Err()
			case <-release:
				return json.RawMessage(`{}`), nil
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewHandler(d))
	defer server.Close()
	defer close(release)
	name := d.Catalog()[0].Name
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	done := make(chan error, 1)
	go func() {
		resp, err := server.Client().Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("call ended before reaching handler: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("tool call did not start")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("tool call kept running after HTTP disconnect")
	}
}
