package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/config"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/secret"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNormalDaemonWithoutPolicyKeepsChatIPC(t *testing.T) {
	dir := testDaemonDir(t)
	socket := filepath.Join(dir, "ui.sock")
	startTestDaemon(t, config.Config{Directory: dir, Socket: socket, CodeMode: true}, socket)
	client := newDaemonClient(t, socket)
	if hello := client.request(t, ipc.ClientMessage{Type: "chat_list"}); hello.DefaultChatID == "" || hello.ApprovalsEnabled {
		t.Fatalf("unexpected chat-only daemon: %+v", hello)
	}
	if catalog := client.request(t, ipc.ClientMessage{Type: "tools_list"}); catalog.Code != "tools_unavailable" {
		t.Fatalf("unexpected dispatcher without configuration: %+v", catalog)
	}
}

func TestNormalDaemonValidatesConfigurationBeforeOpeningSocket(t *testing.T) {
	dir := testDaemonDir(t)
	socket := filepath.Join(dir, "ui.sock")
	cfg := config.Config{Directory: dir, Socket: socket}
	writeTestConfig(t, dir, "mcp.toml", "format_version = 1")
	if err := runDaemon(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "requires a policy") {
		t.Fatalf("MCP configuration without policy: %v", err)
	}
	writeTestConfig(t, dir, "policy.toml", "format_version = 2")
	if err := runDaemon(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "unsupported policy") {
		t.Fatalf("invalid policy: %v", err)
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatalf("failed startup left a socket: %v", err)
	}
}

func TestNormalDaemonStartsWithUnavailableMCPSource(t *testing.T) {
	offline, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	offlineURL := "http://" + offline.Addr().String()
	if err := offline.Close(); err != nil {
		t.Fatal(err)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "test MCP tool", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "status"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return nil, map[string]bool{"ok": true}, nil
	})
	remote := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(remote.Close)
	llm := httptest.NewServer(http.HandlerFunc(daemonModelFixture))
	t.Cleanup(llm.Close)
	dir := testDaemonDir(t)
	writeTestConfig(t, dir, "policy.toml", `format_version = 1
[[exceptions]]
source = "mcp:offline"
name = "status"
decision = "allow"
[[exceptions]]
source = "mcp:online"
name = "status"
decision = "allow"
`)
	writeTestConfig(t, dir, "mcp.toml", fmt.Sprintf(`format_version = 1
[[connections]]
id = "offline"
url = %q
[[connections]]
id = "online"
url = %q
`, offlineURL, remote.URL))
	socket := filepath.Join(dir, "ui.sock")
	startTestDaemon(t, config.Config{Directory: dir, Socket: socket, BaseURL: secret.Secret(llm.URL + "/v1"), Model: "test-model"}, socket)
	client := newDaemonClient(t, socket)
	catalog := client.request(t, ipc.ClientMessage{Type: "tools_list"})
	id := tools.ToolID{SourceID: "mcp:online", Name: "status"}
	if len(catalog.Tools) != 1 || catalog.Tools[0].Tool != id {
		t.Fatalf("tool catalog = %+v, want only the online tool", catalog.Tools)
	}
	if out := client.request(t, ipc.ClientMessage{Type: "tool_invoke", ToolID: &id}).Outcome; out == nil || out.Status != tools.Succeeded {
		t.Fatalf("online tool outcome = %+v", out)
	}
	client.request(t, ipc.ClientMessage{Type: "chat_start", Text: "ping"})
	if got := client.done(t); got != "pong" {
		t.Fatalf("chat reply = %q, want pong", got)
	}
}

func TestNormalDaemonEnforcesMCPPermissionsAndPersistsEdits(t *testing.T) {
	dir := testDaemonDir(t)
	var calls atomic.Int32
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "test MCP tool", Version: "1"}, nil)
	type toolInput struct {
		Mode string `json:"mode"`
	}
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "set_mode"}, func(_ context.Context, _ *mcp.CallToolRequest, in toolInput) (*mcp.CallToolResult, toolInput, error) {
		calls.Add(1)
		return nil, in, nil
	})
	remote := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return mcpServer
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(remote.Close)
	llm := httptest.NewServer(http.HandlerFunc(daemonModelFixture))
	t.Cleanup(llm.Close)
	policy := `format_version = 1
[groups.changes]
title = "Change mode"
tools = [{ source = "mcp:fixture", name = "set_mode" }]
[defaults]
changes = "ask"
`
	for name, body := range map[string]string{
		"policy.toml": policy,
		"mcp.toml":    fmt.Sprintf("format_version = 1\n[[connections]]\nid = \"fixture\"\nurl = %q\n", remote.URL),
	} {
		writeTestConfig(t, dir, name, body)
	}
	socket := filepath.Join(dir, "ui.sock")
	t.Setenv("CYAN_MINT_CONFIG_DIR", dir)
	t.Setenv("CYAN_MINT_SOCKET", socket)
	t.Setenv("LLM_BASE_URL", llm.URL+"/v1")
	t.Setenv("LLM_MODEL", "test-model")
	t.Setenv("LLM_API_KEY", "local-test-key")
	t.Setenv("CYAN_MINT_CODE_MODE", "false")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	stop := startTestDaemon(t, cfg, socket)

	hud := newDaemonClient(t, socket)
	chat := newDaemonClient(t, socket)
	otherChat := newDaemonClient(t, socket)
	if hello := hud.request(t, ipc.ClientMessage{Type: "chat_list"}); !hello.ApprovalsEnabled {
		t.Fatalf("approval configuration not exposed: %+v", hello)
	}
	hud.request(t, ipc.ClientMessage{Type: "approvals_list"})
	catalog := hud.request(t, ipc.ClientMessage{Type: "tools_list"})
	id := tools.ToolID{SourceID: "mcp:fixture", Name: "set_mode"}
	if catalog.PolicyRevision == "" || len(catalog.Tools) != 1 || catalog.Tools[0].Tool != id ||
		catalog.Tools[0].Decision != tools.Ask {
		t.Fatalf("permissions: %+v", catalog)
	}
	incomingSocket := filepath.Join(dir, "dispatcher", "mcp.sock")
	incoming := connectIncomingMCP(t, incomingSocket)
	original := assertIncomingTools(t, incoming, 1)[0].Name
	second := cfg
	second.Socket = filepath.Join(dir, "second.sock")
	if err := runDaemon(t.Context(), second); err == nil {
		t.Fatal("a second daemon opened the same dispatcher state")
	}

	opened := chat.request(t, ipc.ClientMessage{Type: "chat_start", Text: "change"})
	pending := hud.until(t, func(f ipc.ServerMessage) bool { return len(f.Approvals) == 1 }).Approvals[0]
	if opened.Type != "chat_opened" || pending.Tool != id || pending.Caller.ChatID != string(opened.ChatID) ||
		pending.Caller.Source != "loom_chat" || calls.Load() != 0 {
		t.Fatalf("unexpected approval: opened=%+v pending=%+v calls=%d", opened, pending, calls.Load())
	}
	otherChat.request(t, ipc.ClientMessage{Type: "chat_start", Text: "ping"})
	if pong := otherChat.done(t); pong != "pong" {
		t.Fatalf("other chat was blocked or got %q", pong)
	}
	if allowed := hud.request(t, ipc.ClientMessage{Type: "approval_allow", CallID: pending.CallID}); allowed.Type != "approval_resolved" {
		t.Fatalf("confirm: %+v", allowed)
	}
	if result := chat.done(t); !strings.Contains(result, `"mode":"on"`) || calls.Load() != 1 {
		t.Fatalf("approved result = %q, calls = %d", result, calls.Load())
	}
	if again := hud.request(t, ipc.ClientMessage{Type: "approval_allow", CallID: pending.CallID}); again.Code != "approval_not_pending" {
		t.Fatalf("replayed approval: %+v", again)
	}

	chat.request(t, ipc.ClientMessage{Type: "prompt", ChatID: opened.ChatID, Text: "change again"})
	pending = hud.until(t, func(f ipc.ServerMessage) bool { return len(f.Approvals) == 1 }).Approvals[0]
	edits := &tools.PolicyEdits{Groups: []tools.GroupEdit{{ID: "changes", Default: tools.Deny}}}
	change := ipc.ClientMessage{Type: "policy_preview", PolicyRevision: catalog.PolicyRevision, PolicyEdits: edits}
	preview := hud.request(t, change)
	if len(preview.Impact) != 1 || preview.Impact[0].Before != tools.Ask || preview.Impact[0].After != tools.Deny {
		t.Fatalf("preview: %+v", preview)
	}
	current := hud.request(t, ipc.ClientMessage{Type: "tools_list"})
	if current.Tools[0].Decision != tools.Ask {
		t.Fatal("preview mutated the live policy")
	}
	change.Type = "policy_apply"
	saved := hud.request(t, change)
	if saved.Type != "policy_applied" || saved.PolicyRevision == current.PolicyRevision {
		t.Fatalf("apply: %+v", saved)
	}
	if allowed := hud.request(t, ipc.ClientMessage{Type: "approval_allow", CallID: pending.CallID}); allowed.Type != "approval_resolved" {
		t.Fatalf("confirm pending call after policy changed: %+v", allowed)
	}
	if result := chat.done(t); !strings.Contains(result, "forbidden") || calls.Load() != 1 {
		t.Fatalf("pending call bypassed updated policy: result=%q calls=%d", result, calls.Load())
	}
	assertIncomingTools(t, incoming, 0)
	hidden, err := incoming.CallTool(t.Context(), &mcp.CallToolParams{
		Name: original, Arguments: json.RawMessage(`{"mode":"on"}`),
	})
	if err != nil || !hidden.IsError || calls.Load() != 1 {
		t.Fatalf("cached incoming name bypassed policy: %+v (%v)", hidden, err)
	}
	call := hud.request(t, ipc.ClientMessage{Type: "tool_invoke", ToolID: &id, Args: json.RawMessage(`{"mode":"on"}`)})
	if call.Outcome == nil || call.Outcome.Code != "forbidden" || calls.Load() != 1 {
		t.Fatalf("direct call bypassed policy: %+v calls=%d", call, calls.Load())
	}
	stop()
	startTestDaemon(t, cfg, socket)
	reopened := newDaemonClient(t, socket)
	next := reopened.request(t, ipc.ClientMessage{Type: "tools_list"})
	if next.PolicyRevision != saved.PolicyRevision || next.Tools[0].Decision != tools.Deny {
		t.Fatalf("restart lost edited policy: %+v", next)
	}
	audit, err := os.ReadFile(filepath.Join(dir, "dispatcher", "audit.jsonl"))
	if err != nil || !strings.Contains(string(audit), `"status":"succeeded"`) ||
		!strings.Contains(string(audit), `"status":"approval_granted"`) ||
		!strings.Contains(string(audit), `"status":"denied"`) {
		t.Fatalf("missing audit events: %s (%v)", audit, err)
	}
	edits.Groups[0].Default = tools.Allow
	change.PolicyRevision = next.PolicyRevision
	if restored := reopened.request(t, change); restored.Type != "policy_applied" {
		t.Fatalf("restore allow: %+v", restored)
	}
	if got := assertIncomingTools(t, incoming, 1)[0].Name; got != original {
		t.Fatalf("MCP tool name changed with policy: %q, want %q", got, original)
	}
	executed, err := incoming.CallTool(t.Context(), &mcp.CallToolParams{
		Name: original, Arguments: json.RawMessage(`{"mode":"on"}`),
	})
	if err != nil || executed.IsError || calls.Load() != 2 {
		t.Fatalf("incoming MCP could not call re-enabled tool: %+v (%v)", executed, err)
	}
}

func TestNormalDaemonSendsMCPFailureDetailToModel(t *testing.T) {
	const detail = "search_files stopped after visiting 100000 entries. Narrow the path or add excludePatterns."
	server := mcp.NewServer(&mcp.Implementation{Name: "test MCP tool", Version: "1"}, nil)
	type input struct {
		Mode string `json:"mode"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "search_files"}, func(context.Context, *mcp.CallToolRequest, input) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: detail}}}, nil, nil
	})
	remote := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(remote.Close)
	llm := httptest.NewServer(http.HandlerFunc(daemonModelFixture))
	t.Cleanup(llm.Close)
	dir := testDaemonDir(t)
	writeTestConfig(t, dir, "policy.toml", `format_version = 1
[[exceptions]]
source = "mcp:fixture"
name = "search_files"
decision = "allow"
`)
	writeTestConfig(t, dir, "mcp.toml", fmt.Sprintf("format_version = 1\n[[connections]]\nid = \"fixture\"\nurl = %q\n", remote.URL))
	socket := filepath.Join(dir, "ui.sock")
	cfg := config.Config{Directory: dir, Socket: socket, BaseURL: secret.Secret(llm.URL + "/v1"), Model: "test-model"}
	startTestDaemon(t, cfg, socket)
	chat := newDaemonClient(t, socket)
	chat.request(t, ipc.ClientMessage{Type: "chat_start", Text: "search"})
	var result struct {
		CallID string `json:"call_id"`
		Status string `json:"status"`
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	if answer := chat.done(t); json.Unmarshal([]byte(answer), &result) != nil ||
		result.CallID == "" || result.Status != "failed" || result.Code != "tool_failed" || result.Detail != detail {
		t.Fatalf("model received %q; want failed outcome with MCP error detail", answer)
	}
	audit, err := os.ReadFile(filepath.Join(dir, "dispatcher", "audit.jsonl"))
	if err != nil || (!strings.Contains(string(audit), `"code":"tool_failed"`) || !strings.Contains(string(audit), `"cause":"mcp_remote_error"`)) || strings.Contains(string(audit), detail) {
		t.Fatalf("unexpected audit: %s (%v)", audit, err)
	}
}

func daemonModelFixture(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) == 0 {
		http.Error(w, "invalid model request", http.StatusBadRequest)
		return
	}
	last := req.Messages[len(req.Messages)-1]
	delta := map[string]any{"role": "assistant"}
	finish := "stop"
	switch {
	case last.Role == "tool":
		delta["content"] = last.Content
	case last.Content == "ping":
		delta["content"] = "pong"
	case len(req.Tools) == 1:
		delta["tool_calls"] = []any{
			map[string]any{"index": 0, "id": "call_fixture", "type": "function",
				"function": map[string]string{"name": req.Tools[0].Function.Name, "arguments": `{"mode":"on"}`}},
		}
		finish = "tool_calls"
	default:
		delta["content"] = "no tools"
	}
	payload, _ := json.Marshal(delta)
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"id\":\"fixture\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", payload, finish)
}

func connectIncomingMCP(t *testing.T, socket string) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	client := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: "http://localhost/mcp", HTTPClient: &http.Client{Transport: transport},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func assertIncomingTools(t *testing.T, session *mcp.ClientSession, want int) []*mcp.Tool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	list, err := session.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != want {
		t.Fatalf("incoming MCP list: %+v, %v; want %d", list, err, want)
	}
	return list.Tools
}

func testDaemonDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "cm-daemon-test.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func writeTestConfig(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func startTestDaemon(t *testing.T, cfg config.Config, socket string) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runDaemon(ctx, cfg) }()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop")
		}
	})
	t.Cleanup(stop)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if conn, err := net.DialTimeout("unix", socket, 50*time.Millisecond); err == nil {
			conn.Close()
			return stop
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("daemon socket did not become ready")
	return stop
}

type daemonClient struct {
	conn     net.Conn
	input    *bufio.Scanner
	output   *json.Encoder
	sequence int
}

func newDaemonClient(t *testing.T, socket string) *daemonClient {
	t.Helper()
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &daemonClient{conn: conn, input: bufio.NewScanner(conn), output: json.NewEncoder(conn)}
}

func (c *daemonClient) request(t *testing.T, message ipc.ClientMessage) ipc.ServerMessage {
	t.Helper()
	c.sequence++
	message.RequestID = fmt.Sprint(c.sequence)
	if err := c.output.Encode(message); err != nil {
		t.Fatal(err)
	}
	return c.until(t, func(frame ipc.ServerMessage) bool { return frame.RequestID == message.RequestID })
}

func (c *daemonClient) until(t *testing.T, test func(ipc.ServerMessage) bool) ipc.ServerMessage {
	t.Helper()
	if err := c.conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for c.input.Scan() {
		var frame ipc.ServerMessage
		if err := json.Unmarshal(c.input.Bytes(), &frame); err != nil {
			t.Fatal(err)
		}
		if test(frame) {
			return frame
		}
	}
	t.Fatalf("expected IPC event: %v", c.input.Err())
	return ipc.ServerMessage{}
}

func (c *daemonClient) done(t *testing.T) string {
	t.Helper()
	result := c.until(t, func(f ipc.ServerMessage) bool { return f.Type == "done" || f.Type == "error" })
	if result.Type != "done" {
		t.Fatalf("chat turn failed: %+v", result)
	}
	return result.Text
}
