package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/codemode"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/config"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMain(m *testing.M) {
	if serveCodeModeWorker(os.Args[1:]) {
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestCodeModeDaemonWaitsForApprovalWhileAnotherChatResponds(t *testing.T) {
	dir := testDaemonDir(t)
	var calls atomic.Int32
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "test MCP tool", Version: "1"}, nil)
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "status"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return nil, map[string]string{"mode": "off"}, nil
	})
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "set_mode"}, func(context.Context, *mcp.CallToolRequest, map[string]string) (*mcp.CallToolResult, any, error) {
		calls.Add(1)
		return nil, map[string]string{"mode": "on"}, nil
	})
	remote := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return mcpServer
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(remote.Close)
	llm := httptest.NewServer(http.HandlerFunc(codeModeModelFixture))
	t.Cleanup(llm.Close)
	for name, body := range map[string]string{
		"policy.toml": `format_version = 1
[[exceptions]]
source = "mcp:fixture"
name = "status"
decision = "allow"
[[exceptions]]
source = "mcp:fixture"
name = "set_mode"
decision = "ask"
[[exceptions]]
source = "local:code_mode"
name = "discover_tools"
decision = "allow"
[[exceptions]]
source = "local:code_mode"
name = "execute_code"
decision = "allow"
`,
		"mcp.toml": fmt.Sprintf("format_version = 1\n[[connections]]\nid = \"fixture\"\nurl = %q\n", remote.URL),
	} {
		writeTestConfig(t, dir, name, body)
	}
	socket := filepath.Join(dir, "ui.sock")
	t.Setenv("CYAN_MINT_CONFIG_DIR", dir)
	t.Setenv("CYAN_MINT_SOCKET", socket)
	t.Setenv("LLM_BASE_URL", llm.URL+"/v1")
	t.Setenv("LLM_MODEL", "test-model")
	t.Setenv("CYAN_MINT_CODE_MODE", "true")
	if err := os.Unsetenv("CYAN_MINT_CODE_MODE"); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil || !cfg.CodeMode {
		t.Fatalf("normal startup CodeMode = %v, error = %v", cfg.CodeMode, err)
	}
	startTestDaemon(t, cfg, socket)
	incoming := connectIncomingMCP(t, filepath.Join(dir, "dispatcher", "mcp.sock"))
	for _, definition := range assertIncomingTools(t, incoming, 2) {
		switch {
		case strings.HasPrefix(definition.Name, "mcp_fixture_status_"):
			out, err := incoming.CallTool(t.Context(), &mcp.CallToolParams{Name: definition.Name})
			if err != nil || out.IsError {
				t.Fatalf("incoming MCP status = %+v, error = %v", out, err)
			}
		case strings.HasPrefix(definition.Name, "mcp_fixture_set_mode_"):
		default:
			t.Fatalf("incoming MCP exposed unexpected tool %q", definition.Name)
		}
	}
	hud, a, b := newDaemonClient(t, socket), newDaemonClient(t, socket), newDaemonClient(t, socket)
	hud.request(t, ipc.ClientMessage{Type: "approvals_list"})
	opened := a.request(t, ipc.ClientMessage{Type: "chat_start", Text: "change"})
	pending := hud.until(t, func(msg ipc.ServerMessage) bool { return len(msg.Approvals) == 1 }).Approvals[0]
	if pending.Tool != (tools.ToolID{SourceID: "mcp:fixture", Name: "set_mode"}) ||
		pending.Caller.ChatID != string(opened.ChatID) || pending.Caller.RunID == "" || calls.Load() != 0 {
		t.Fatalf("unexpected approval: %+v, executions=%d", pending, calls.Load())
	}
	b.request(t, ipc.ClientMessage{Type: "chat_start", Text: "ping"})
	if pong := b.done(t); pong != "pong" {
		t.Fatalf("chat B responded %q", pong)
	}
	if allowed := hud.request(t, ipc.ClientMessage{Type: "approval_allow", CallID: pending.CallID}); allowed.Type != "approval_resolved" {
		t.Fatalf("confirm: %+v", allowed)
	}
	if result := a.done(t); !strings.Contains(result, `"mode":"on"`) || calls.Load() != 1 {
		t.Fatalf("Code Mode result = %q, executions=%d", result, calls.Load())
	}
	audit, err := os.ReadFile(filepath.Join(dir, "dispatcher", "audit.jsonl"))
	if err != nil || !strings.Contains(string(audit), `"kind":"code_run"`) || !strings.Contains(string(audit), pending.Caller.RunID) {
		t.Fatalf("Code Mode audit missing run %q: %v", pending.Caller.RunID, err)
	}

	a.request(t, ipc.ClientMessage{Type: "chat_start", Text: "checkpoint"})
	answer := a.done(t)
	var failure struct {
		Status string `json:"status"`
		Detail string `json:"detail"`
		Value  struct {
			RunID   string          `json:"run_id"`
			Code    string          `json:"code"`
			Partial json.RawMessage `json:"partial"`
		} `json:"value"`
	}
	if err := json.Unmarshal([]byte(answer), &failure); err != nil ||
		failure.Status != "failed" || failure.Value.Code != "script_error" ||
		failure.Value.RunID == "" || !strings.Contains(failure.Detail, "out of memory") ||
		string(failure.Value.Partial) != `{"processed":2,"note":"checkpoint-marker"}` {
		t.Fatalf("model did not receive OOM with the latest checkpoint: %s (%v)", answer, err)
	}
	audit, err = os.ReadFile(filepath.Join(dir, "dispatcher", "audit.jsonl"))
	if err != nil || strings.Contains(string(audit), "checkpoint-marker") || !strings.Contains(string(audit), failure.Value.RunID) {
		t.Fatalf("audit checkpoint metadata mismatch: %v", err)
	}

}

func codeModeModelFixture(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		Tools []struct {
			Function struct{ Name string }
		}
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) == 0 || len(req.Tools) != 2 ||
		req.Tools[0].Function.Name != "discover_tools" || req.Tools[1].Function.Name != "execute_code" {
		http.Error(w, "unexpected tool catalog", http.StatusBadRequest)
		return
	}
	last := req.Messages[len(req.Messages)-1]
	delta := map[string]any{"role": "assistant"}
	finish := "stop"
	name, args := "", ""
	switch {
	case last.Content == "ping":
		delta["content"] = "pong"
	case last.Content == "checkpoint":
		name = "execute_code"
		input, _ := json.Marshal(map[string]string{"code": `async () => {
    if (!emitPartial({processed:1}) || !emitPartial({processed:2,note:"checkpoint-marker"})) throw new Error("could not emit");
    if (emitPartial({processed:3,payload:"x".repeat(20_000)})) throw new Error("oversized checkpoint accepted");
    return new ArrayBuffer(80 * 1024 * 1024);
}`})
		args = string(input)
	case last.Role == "user":
		name, args = "discover_tools", `{"query":"mcp:fixture"}`
	case strings.Contains(last.Content, `"javascript":`) && strings.Contains(last.Content, "set_mode"):
		name = "execute_code"
		input, _ := json.Marshal(map[string]string{"code": `async () => {
    const target = tools["mcp:fixture"];
    const read = await target.status({});
    if (read.status !== "succeeded") return read;
    if (read.value.mode === "off") return (await target.set_mode({mode:"on"})).value;
    return read.value;
}`})
		args = string(input)
	default:
		delta["content"] = last.Content
	}
	if name != "" {
		delta["tool_calls"] = []any{
			map[string]any{"index": 0, "id": "code_" + name, "type": "function",
				"function": map[string]string{"name": name, "arguments": args}},
		}
		finish = "tool_calls"
	}
	payload, _ := json.Marshal(delta)
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"id\":\"fixture\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", payload, finish)
}

func TestCodeModeReturnsAfterToolQuota(t *testing.T) {
	r := codemode.Runner{
		Program: os.Args[0], Args: []string{codemode.WorkerArgument},
		IdleTimeout: 5 * time.Second, Lifetime: 10 * time.Second, MaxCalls: 2,
	}
	count := 0
	res, err := r.Run(t.Context(), codemode.RunRequest{ID: "quota-test",
		Tools: []codemode.ToolAlias{{Source: "test", Name: "read", Alias: "read"}},
		Code: `async () => {
    const data = [];
    for (let i = 0; i < 2; i++) data.push((await tools.test.read({})).value);
    const denied = await tools.test.read({});
    const repeated = await tools.test.read({});
    return {data, denied: denied.code, repeated: repeated.code};
}`}, func(context.Context, string, json.RawMessage) (codemode.ToolReply, error) {
		count++
		return codemode.ToolReply{Outcome: json.RawMessage(`{"status":"succeeded","value":42}`)}, nil
	})
	if err != nil || res.Error != "" || count != 2 || string(res.Value) != `{"data":[42,42],"denied":"call_limit","repeated":"call_limit"}` {
		t.Fatalf("result = %+v, calls = %d, error = %v", res, count, err)
	}
}

func TestCodeModePreservesCheckpointOnTimeout(t *testing.T) {
	r := codemode.Runner{
		Program: os.Args[0], Args: []string{codemode.WorkerArgument},
		IdleTimeout: 4 * time.Second, Lifetime: 12 * time.Second, MaxCalls: 1,
	}
	res, err := r.Run(t.Context(), codemode.RunRequest{ID: "timeout-test",
		Code: `async () => { if (!emitPartial({processed:7})) throw new Error("checkpoint failed"); while (true) {} }`}, nil)
	if !errors.Is(err, codemode.ErrWorkerTimeout) || string(res.Partial) != `{"processed":7}` {
		t.Fatalf("result = %+v, error = %v", res, err)
	}
}

func TestCodeModeBoundsCheckpointCount(t *testing.T) {
	r := codemode.Runner{
		Program: os.Args[0], Args: []string{codemode.WorkerArgument},
		IdleTimeout: 5 * time.Second, Lifetime: 10 * time.Second, MaxCalls: 1,
	}
	res, err := r.Run(t.Context(), codemode.RunRequest{ID: "checkpoint-quota-test",
		Code: `async () => {
    const cycle = {};
    cycle.self = cycle;
    if (emitPartial(cycle) || emitPartial(undefined)) throw new Error("invalid snapshot accepted");
    let accepted = 0;
    for (let i = 0; i < 40; i++) if (emitPartial(i)) accepted++;
    return accepted;
}`}, nil)
	if err != nil || res.Error != "" || string(res.Value) != "32" || len(res.Partial) != 0 {
		t.Fatalf("result = %+v, error = %v", res, err)
	}
}
