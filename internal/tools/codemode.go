package tools

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/codemode"
)

const (
	codeModeSource     = "local:code_mode"
	maxAttemptsPerTurn = 3
	maxRunTools        = 256
)

type codeModeTurnKey struct{}

type codeModeCallKey struct{}

type codeModeCall struct {
	dispatcher *Dispatcher
	id         string
}

type codeModeFailure struct {
	detail string
	cause  string
	result json.RawMessage
}

func (e codeModeFailure) Error() string { return e.detail }

func WithCodeModeTurn(ctx context.Context) context.Context {
	return context.WithValue(ctx, codeModeTurnKey{}, new(atomic.Uint32))
}

type scriptRunner interface {
	Run(context.Context, codemode.RunRequest, codemode.InvokeTool) (codemode.RunResult, error)
}

func (d *Dispatcher) WithCodeMode(program string) (*Dispatcher, error) {
	return d.withCodeMode(&codemode.Runner{
		Program: program, Args: []string{codemode.WorkerArgument},
		IdleTimeout: 15 * time.Second, Lifetime: 5 * time.Minute, MaxCalls: 24,
	})
}

func isCodeModeControl(id ToolID) bool {
	return id.SourceID == codeModeSource && (id.Name == "discover_tools" || id.Name == "execute_code")
}

func (d *Dispatcher) withCodeMode(runner scriptRunner) (*Dispatcher, error) {
	out := *d
	out.tools = maps.Clone(d.tools)
	out.names = maps.Clone(d.names)
	out.codeMode = true
	slots := make(chan struct{}, 4)
	for _, reg := range []Registration{
		{
			ID:          ToolID{codeModeSource, "discover_tools"},
			Description: "Find tools by source, name or description. Returns JavaScript names and JSON argument schemas. Use an empty query to list tools.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","maxLength":256}},"required":["query"],"additionalProperties":false}`),
			Call: func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
				return ctx.Value(codeModeCallKey{}).(codeModeCall).dispatcher.discoverTools(ctx, args)
			},
		},
		{
			ID:          ToolID{codeModeSource, "execute_code"},
			Description: "Execute one JavaScript function, e.g. async () => { const r = await tools[\"local:example\"][\"status\"]({}); return r.value; }. Each tool returns an object with status, value or an error code. Discover the tool and schema first. When a tool returns call_limit, stop requesting tools and return findings. Publish useful progress with emitPartial(value), which returns true if the daemon saved it for this run. If execution fails, the latest saved progress is included in the error. Return a JSON value.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"code":{"type":"string","minLength":1,"maxLength":32768}},"required":["code"],"additionalProperties":false}`),
			Call: func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
				call := ctx.Value(codeModeCallKey{}).(codeModeCall)
				return call.dispatcher.executeCode(ctx, args, runner, slots, call.id)
			},
		},
	} {
		if err := out.register(reg, reg.ID.Name); err != nil {
			return nil, err
		}
	}
	return &out, nil
}

func (d *Dispatcher) codeModeCatalog() ([]Definition, bool) {
	definitions := d.Catalog()
	return definitions[:min(len(definitions), maxRunTools)], len(definitions) > maxRunTools
}

func (d *Dispatcher) discoverTools(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	var query struct{ Query string }
	if err := json.Unmarshal(args, &query); err != nil {
		return nil, err
	}
	type toolInfo struct {
		Source      string          `json:"source"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		JavaScript  string          `json:"javascript"`
		Parameters  json.RawMessage `json:"parameters"`
	}
	definitions, truncated := d.codeModeCatalog()
	result := struct {
		Tools            []json.RawMessage `json:"tools"`
		More             bool              `json:"more"`
		CatalogTruncated bool              `json:"catalog_truncated,omitempty"`
	}{Tools: []json.RawMessage{}, CatalogTruncated: truncated}
	query.Query = strings.ToLower(strings.TrimSpace(query.Query))
	size := 0
	for _, def := range definitions {
		source, name := def.Tool.SourceID, def.Tool.Name
		text := strings.ToLower(source + "/" + name + " " + def.Description)
		if !strings.Contains(text, query.Query) {
			continue
		}
		jsSource, _ := json.Marshal(source)
		jsName, _ := json.Marshal(name)
		item, err := json.Marshal(toolInfo{
			Source: source, Name: name, Description: def.Description, Parameters: def.Parameters,
			JavaScript: "tools[" + string(jsSource) + "][" + string(jsName) + "]",
		})
		if err != nil {
			return nil, err
		}
		if len(result.Tools) >= 12 || size+len(item) > 48<<10 {
			result.More = true
			continue
		}
		size += len(item)
		result.Tools = append(result.Tools, item)
	}
	return json.Marshal(result)
}

func (d *Dispatcher) executeCode(ctx context.Context, args json.RawMessage, runner scriptRunner, slots chan struct{}, parentCallID string) (json.RawMessage, error) {
	attempts, _ := ctx.Value(codeModeTurnKey{}).(*atomic.Uint32)
	if attempts == nil {
		return nil, ReportedError("code mode requires an active chat turn")
	}
	if attempts.Add(1) > maxAttemptsPerTurn {
		return nil, ReportedError("code mode attempt limit reached for this turn")
	}
	var input struct{ Code string }
	if err := json.Unmarshal(args, &input); err != nil {
		return nil, err
	}
	if len(input.Code) > codemode.MaxCode {
		return nil, ReportedError("script exceeds the 32 KiB limit")
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		return nil, ReportedError("all Code Mode workers are busy")
	}

	caller, _ := ctx.Value(callerKey{}).(Caller)
	caller.RunID = rand.Text()
	ctx = WithCaller(ctx, caller)
	req := codemode.RunRequest{ID: caller.RunID, Code: input.Code}
	targets := make(map[string]ToolID)
	definitions, _ := d.codeModeCatalog()
	for _, def := range definitions {
		req.Tools = append(req.Tools, codemode.ToolAlias{Alias: def.Name, Source: def.Tool.SourceID, Name: def.Tool.Name})
		targets[def.Name] = def.Tool
	}
	record := Record{Kind: CodeRunRecord, CallID: req.ID, ParentCallID: parentCallID, Tool: ToolID{codeModeSource, "execute_code"},
		Caller: caller, At: time.Now().UTC(), Status: Started}
	if err := d.journal.Append(record); err != nil {
		return nil, ReportedError("could not persist Code Mode run")
	}

	res, err := runner.Run(ctx, req, func(ctx context.Context, alias string, args json.RawMessage) (codemode.ToolReply, error) {
		id, found := targets[alias]
		if !found {
			return codemode.ToolReply{}, codemode.ErrProtocol
		}
		outcome, err := d.Invoke(ctx, Invocation{Tool: id, Args: args})
		if outcome.Status == "" && err != nil {
			return codemode.ToolReply{}, err
		}
		result, err := json.Marshal(outcome)
		if len(result) > codemode.MaxToolReply {
			outcome.Value = nil
			outcome.Detail = "Tool response exceeds the Code Mode bridge size limit"
			if outcome.Status == Succeeded {
				outcome.Code = "result_too_large"
			}
			result, err = json.Marshal(outcome)
		}
		return codemode.ToolReply{Outcome: result}, err
	})
	record.At, record.Status = time.Now().UTC(), Succeeded
	switch {
	case ctx.Err() != nil:
		record.Status, record.Code = Interrupted, "turn_canceled"
	case errors.Is(err, codemode.ErrWorkerTimeout):
		record.Status, record.Code = Failed, "worker_timeout"
	case err != nil:
		record.Status, record.Code = Failed, "worker_failed"
		switch {
		case errors.Is(err, codemode.ErrWorkerStart):
			record.Cause = "worker_start"
		case errors.Is(err, codemode.ErrWorkerLost):
			record.Cause = "worker_exit"
		case errors.Is(err, codemode.ErrProtocol):
			record.Cause = "worker_protocol"
		}
	case res.Error != "":
		record.Status, record.Code = Failed, "script_error"
		record.Cause = codeModeScriptCause(res.Error)
	}
	if err := d.journal.Append(record); err != nil {
		return nil, ReportedError("could not persist Code Mode result")
	}
	if record.Status != Succeeded {
		detail := record.Code
		if res.Error != "" {
			detail += ": " + res.Error
		}
		payload, err := json.Marshal(struct {
			RunID   string          `json:"run_id"`
			Code    string          `json:"code"`
			Partial json.RawMessage `json:"partial,omitempty"`
		}{req.ID, record.Code, res.Partial})
		if err != nil {
			return nil, ReportedError(detail)
		}
		return nil, codeModeFailure{detail: detail, cause: record.Cause, result: payload}
	}
	return json.Marshal(struct {
		RunID string          `json:"run_id"`
		Value json.RawMessage `json:"value"`
		Log   string          `json:"log,omitempty"`
	}{req.ID, res.Value, res.Log})
}

// Classify the pinned engine's diagnostics without persisting guest-provided text.
func codeModeScriptCause(diagnostic string) string {
	switch {
	case strings.HasPrefix(diagnostic, "SyntaxError:"):
		return "js_syntax"
	case diagnostic == "InternalError: out of memory" || diagnostic == "QuickJS WASM out of memory":
		return "js_memory_limit"
	case diagnostic == "script result exceeds the 64 KiB limit":
		return "js_result_limit"
	case diagnostic == "script has an unresolved promise with no pending work":
		return "js_unresolved_promise"
	case diagnostic == "could not initialize WASI", diagnostic == "could not initialize QuickJS bridge",
		diagnostic == "could not load QuickJS WASM", diagnostic == "could not initialize QuickJS":
		return "worker_vm_init"
	default:
		return "js_exception"
	}
}
