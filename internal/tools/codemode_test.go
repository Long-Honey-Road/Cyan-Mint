package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/codemode"
	"github.com/Long-Honey-Road/Go-loom/tool"
)

func setupCodeMode(t *testing.T, journal interface{ Append(Record) error }, run scriptRunner, effect func()) *Dispatcher {
	t.Helper()
	p, err := ParsePolicy(strings.NewReader(strings.Replace(samplePolicy, "changes = \"ask\"", "changes = \"ask\"\nscripts = \"allow\"", 1) + `
[groups.scripts]
title = "Code Mode"
tools = [
  { source = "local:code_mode", name = "discover_tools" },
  { source = "local:code_mode", name = "execute_code" },
]
`))
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewDispatcher(p, journal, exampleTool(stage, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		effect()
		return json.RawMessage(`{"changed":true}`), nil
	}), exampleTool(retired, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		t.Fatal("blocked tool executed")
		return nil, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	d, err = d.withCodeMode(run)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

type scriptFunc func(context.Context, codemode.RunRequest, codemode.InvokeTool) (codemode.RunResult, error)

func (f scriptFunc) Run(ctx context.Context, req codemode.RunRequest, call codemode.InvokeTool) (codemode.RunResult, error) {
	return f(ctx, req, call)
}

func TestCodeModeUsesOriginalPolicyAndLinksAudit(t *testing.T) {
	var records []Record
	var runID string
	didChange := false
	var d *Dispatcher
	d = setupCodeMode(t, auditFunc(func(r Record) error {
		records = append(records, r)
		return nil
	}), scriptFunc(func(ctx context.Context, req codemode.RunRequest, call codemode.InvokeTool) (codemode.RunResult, error) {
		runID = req.ID
		if len(req.Tools) != 1 || req.Tools[0].Source != stage.SourceID || req.Tools[0].Name != stage.Name {
			t.Fatalf("unexpected worker tools %+v", req.Tools)
		}
		alias := req.Tools[0].Alias
		reply, err := call(ctx, alias, json.RawMessage(`{"enabled":true}`))
		if err != nil || !strings.Contains(string(reply.Outcome), "succeeded") {
			t.Fatalf("tool reply = %+v, error = %v", reply, err)
		}
		restricted, err := ParsePolicy(strings.NewReader("format_version = 1"))
		if err != nil {
			t.Fatal(err)
		}
		d.policy.active.Store(restricted)
		reply, err = call(ctx, alias, json.RawMessage(`{"enabled":true}`))
		if err != nil || !strings.Contains(string(reply.Outcome), "forbidden") {
			t.Fatalf("tool reply after deny = %+v, error = %v", reply, err)
		}
		return codemode.RunResult{Value: json.RawMessage("42")}, nil
	}), func() { didChange = true })
	ctx := tool.WithCaller(WithCodeModeTurn(t.Context()), Caller{ChatID: "test-chat", TurnID: 1})
	runtime := d.LoomRuntime(Caller{Source: "loom_chat"})
	if defs := runtime.Definitions(ctx); len(defs) != 2 || defs[0].Name != "discover_tools" || defs[1].Name != "execute_code" {
		t.Fatalf("definitions = %+v", defs)
	}
	if catalog := d.Catalog(); len(catalog) != 1 || catalog[0].Tool != stage {
		t.Fatalf("MCP catalog = %+v", catalog)
	}
	discovery, err := runtime.Call(ctx, tool.Invocation{Name: "discover_tools", Arguments: json.RawMessage(`{"query":"set_mode"}`)})
	if err != nil || !strings.Contains(string(discovery), "local:stage") || strings.Contains(string(discovery), "local:retired") {
		t.Fatalf("discovery = %s, error = %v", discovery, err)
	}
	out, err := runtime.Call(ctx, tool.Invocation{Name: "execute_code", Arguments: json.RawMessage(`{"code":"async () => 42"}`)})
	if err != nil || !didChange || !strings.Contains(string(out), `"value":42`) {
		t.Fatalf("execute = %s, changed = %v, error = %v", out, didChange, err)
	}
	var related []Record
	for _, r := range records {
		if r.Caller.RunID == runID {
			related = append(related, r)
			if r.Caller.ChatID != "test-chat" || r.Caller.TurnID != 1 || r.Caller.Source != "loom_chat" {
				t.Fatalf("lost caller identity: %+v", r)
			}
		}
	}
	if len(related) != 5 || related[0].Kind != CodeRunRecord || related[0].Status != Started ||
		related[3].Status != Denied || related[4].Kind != CodeRunRecord || related[4].Status != Succeeded {
		t.Fatalf("related records = %+v", related)
	}
}

func TestCodeModeCountsFailedScriptsAndRejectsOtherCallers(t *testing.T) {
	runs := 0
	d := setupCodeMode(t, auditFunc(func(Record) error { return nil }),
		scriptFunc(func(context.Context, codemode.RunRequest, codemode.InvokeTool) (codemode.RunResult, error) {
			runs++
			return codemode.RunResult{Error: "SyntaxError: expected a function"}, nil
		}), func() { t.Fatal("ordinary tool unexpectedly ran") })
	ctx := tool.WithCaller(WithCodeModeTurn(t.Context()), Caller{ChatID: "dev", TurnID: 1})
	args := json.RawMessage(`{"code":"bad("}`)
	out, err := d.Invoke(WithCaller(ctx, Caller{Source: "local_mcp"}), Invocation{Tool: ToolID{"local:code_mode", "execute_code"}, Args: args})
	if err != nil || out.Status != Denied || runs != 0 {
		t.Fatalf("external execution = %+v, error = %v", out, err)
	}
	if _, err := d.LoomRuntime(Caller{Source: "loom_chat"}).Call(ctx, tool.Invocation{Name: toolName(stage), Arguments: json.RawMessage(`{"enabled":true}`)}); err == nil {
		t.Fatal("ordinary tool callable by guessing its alias in Code Mode")
	}
	r := d.LoomRuntime(Caller{Source: "loom_chat"})
	for range maxAttemptsPerTurn {
		if _, err := r.Call(ctx, tool.Invocation{Name: "execute_code", Arguments: args}); err == nil || !strings.Contains(err.Error(), "tool_failed") {
			t.Fatalf("syntax error = %v", err)
		}
	}
	_, err = r.Call(ctx, tool.Invocation{Name: "execute_code", Arguments: args})
	var response *tool.ResponseError
	if !errors.As(err, &response) || !strings.Contains(string(response.JSON), "attempt limit") || runs != maxAttemptsPerTurn {
		t.Fatalf("runs = %d, error = %v", runs, err)
	}
}

func TestJournalRecoversCodeRunWithoutReplaying(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	journal, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	run := Record{Kind: CodeRunRecord, CallID: "run-id", Caller: Caller{RunID: "run-id"}, Status: Started}
	if err := journal.Append(run); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err = OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	for _, want := range []Status{Started, Interrupted} {
		var got Record
		if err := dec.Decode(&got); err != nil || got.Kind != CodeRunRecord || got.Status != want || got.CallID != run.CallID {
			t.Fatalf("audit row = %+v, error = %v", got, err)
		}
	}
	if err := dec.Decode(&Record{}); !errors.Is(err, io.EOF) {
		t.Fatalf("extra audit records: %v", err)
	}
}

func TestCodeModePreservesToolStatusWhenResultIsTooLarge(t *testing.T) {
	id := ToolID{SourceID: "local:large", Name: "produce"}
	p, err := ParsePolicy(strings.NewReader(`format_version = 1
[[exceptions]]
source = "local:code_mode"
name = "execute_code"
decision = "allow"
[[exceptions]]
source = "local:large"
name = "produce"
decision = "allow"
`))
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewDispatcher(p, auditFunc(func(Record) error { return nil }), exampleTool(id,
		func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.Marshal(strings.Repeat("x", 120<<10))
		}))
	if err != nil {
		t.Fatal(err)
	}
	d, err = d.withCodeMode(scriptFunc(func(ctx context.Context, req codemode.RunRequest, invoke codemode.InvokeTool) (codemode.RunResult, error) {
		reply, err := invoke(ctx, req.Tools[0].Alias, json.RawMessage(`{"enabled":true}`))
		var outcome Outcome
		if err != nil || json.Unmarshal(reply.Outcome, &outcome) != nil ||
			outcome.Status != Succeeded || outcome.Code != "result_too_large" || outcome.CallID == "" || len(outcome.Value) != 0 {
			t.Fatalf("large reply status = %s, code = %s, value bytes = %d, error = %v", outcome.Status, outcome.Code, len(outcome.Value), err)
		}
		return codemode.RunResult{Value: json.RawMessage("null")}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := tool.WithCaller(WithCodeModeTurn(t.Context()), Caller{ChatID: "test-chat", TurnID: 1})
	if _, err := d.LoomRuntime(Caller{Source: "loom_chat"}).Call(ctx, tool.Invocation{
		Name: "execute_code", Arguments: json.RawMessage(`{"code":"async () => null"}`),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCodeModeKeepsOrdinaryToolsForMCPRuntime(t *testing.T) {
	calls := 0
	d := setupCodeMode(t, auditFunc(func(Record) error { return nil }),
		scriptFunc(func(context.Context, codemode.RunRequest, codemode.InvokeTool) (codemode.RunResult, error) {
			t.Fatal("MCP attempted to launch a worker")
			return codemode.RunResult{}, nil
		}), func() { calls++ })
	r := d.LoomRuntime(Caller{Source: "local_mcp"})
	definitions := r.Definitions(t.Context())
	if len(definitions) != 1 || definitions[0].Name != toolName(stage) {
		t.Fatalf("incoming MCP definitions = %+v", definitions)
	}
	out, err := r.Call(t.Context(), tool.Invocation{
		Name: definitions[0].Name, Arguments: json.RawMessage(`{"enabled":true}`),
	})
	if err != nil || calls != 1 || !strings.Contains(string(out), `"changed":true`) {
		t.Fatalf("out = %s, calls = %d, error = %v", out, calls, err)
	}
}

func TestCodeModeUsesApprovalStateOfDispatcherHandlingTheTurn(t *testing.T) {
	run := scriptFunc(func(ctx context.Context, req codemode.RunRequest, invoke codemode.InvokeTool) (codemode.RunResult, error) {
		reply, err := invoke(ctx, req.Tools[0].Alias, json.RawMessage(`{"enabled":true}`))
		return codemode.RunResult{Value: reply.Outcome}, err
	})
	d := setupCodeMode(t, auditFunc(func(Record) error { return nil }), run, func() {})
	p := d.policy.active.Load()
	p.exceptions[stage] = Ask
	d = d.WithApprovals(time.Second)
	sub, stop := d.SubscribeApprovals()
	defer stop()
	ctx := tool.WithCaller(WithCodeModeTurn(t.Context()), Caller{ChatID: "test-chat", TurnID: 1})
	type result struct {
		out json.RawMessage
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := d.LoomRuntime(Caller{Source: "loom_chat"}).Call(ctx, tool.Invocation{
			Name: "execute_code", Arguments: json.RawMessage(`{"code":"async () => null"}`),
		})
		done <- result{out, err}
	}()
	select {
	case <-sub:
		pending := d.ListApprovals()
		if len(pending) != 1 {
			t.Fatalf("pending approvals = %+v", pending)
		}
		if err := d.ResolveApproval(pending[0].CallID, true); err != nil {
			t.Fatal(err)
		}
	case got := <-done:
		t.Fatalf("run skipped approval: %s (%v)", got.out, got.err)
	case <-time.After(time.Second):
		t.Fatal("run did not request approval")
	}
	if got := <-done; got.err != nil || !strings.Contains(string(got.out), `"changed":true`) {
		t.Fatalf("approved result = %s (%v)", got.out, got.err)
	}
}

func TestDiscoverReportsWhenCatalogLimitHidesMatches(t *testing.T) {
	var config strings.Builder
	config.WriteString("format_version = 1\n")
	var registrations []Registration
	for index := range maxRunTools + 1 {
		id := ToolID{SourceID: "local:large", Name: fmt.Sprintf("tool_%03d", index)}
		fmt.Fprintf(&config, "[[exceptions]]\nsource = %q\nname = %q\ndecision = \"allow\"\n", id.SourceID, id.Name)
		registrations = append(registrations, exampleTool(id, func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage("null"), nil
		}))
	}
	policy, err := ParsePolicy(strings.NewReader(config.String()))
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewDispatcher(policy, auditFunc(func(Record) error { return nil }), registrations...)
	if err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(fmt.Sprintf(`{"query":"tool_%03d"}`, maxRunTools))
	reply, err := d.discoverTools(t.Context(), args)
	if err != nil || !strings.Contains(string(reply), `"catalog_truncated":true`) {
		t.Fatalf("discovery = %s, error = %v", reply, err)
	}
}

func TestCodeModeAuditIdentifiesFailureAndParentCall(t *testing.T) {
	for _, tc := range []struct {
		name, diagnostic, cause string
		runErr                  error
	}{
		{name: "syntax", diagnostic: "SyntaxError: test-private-detail", cause: "js_syntax"},
		{name: "memory", diagnostic: "InternalError: out of memory", cause: "js_memory_limit"},
		{name: "protocol", runErr: codemode.ErrProtocol, cause: "worker_protocol"},
		{name: "exit", runErr: codemode.ErrWorkerLost, cause: "worker_exit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var records []Record
			d := setupCodeMode(t, auditFunc(func(record Record) error {
				records = append(records, record)
				return nil
			}), scriptFunc(func(context.Context, codemode.RunRequest, codemode.InvokeTool) (codemode.RunResult, error) {
				return codemode.RunResult{Error: tc.diagnostic}, tc.runErr
			}), func() { t.Fatal("ordinary tool unexpectedly ran") })
			ctx := tool.WithCaller(WithCodeModeTurn(t.Context()), Caller{ChatID: "diagnostics", TurnID: 1})
			_, err := d.LoomRuntime(Caller{Source: "loom_chat"}).Call(ctx, tool.Invocation{
				Name: "execute_code", Arguments: json.RawMessage(`{"code":"async () => null"}`),
			})
			if err == nil || len(records) != 4 {
				t.Fatalf("audit records = %+v, error = %v", records, err)
			}
			type auditFields struct {
				Cause        string `json:"cause"`
				ParentCallID string `json:"parent_call_id"`
			}
			for i, record := range records[1:3] {
				line, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				var fields auditFields
				if err := json.Unmarshal(line, &fields); err != nil {
					t.Fatal(err)
				}
				if fields.ParentCallID != records[0].CallID || (i == 1 && fields.Cause != tc.cause) ||
					(i == 0 && fields.Cause != "") || strings.Contains(string(line), "test-private-detail") {
					t.Fatalf("unexpected run audit row: %s", line)
				}
			}
		})
	}
}
