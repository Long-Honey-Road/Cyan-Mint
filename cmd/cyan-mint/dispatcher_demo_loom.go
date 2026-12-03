//go:build loom_dispatcher

package main

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model"
)

func newDemoAgent(d *tools.Dispatcher) *agent.Agent {
	return agent.New(demoChatModel{}, agent.WithToolRuntime(dispatcherRuntime{d}))
}

type dispatcherRuntime struct{ dispatcher *tools.Dispatcher }

func (r dispatcherRuntime) Definitions(context.Context) []model.ToolDef {
	var definitions []model.ToolDef
	for _, def := range r.dispatcher.Catalog() {
		definitions = append(definitions, model.ToolDef{
			Name: def.Name, Description: def.Description, Parameters: def.Parameters,
		})
	}
	return definitions
}

func (r dispatcherRuntime) Call(ctx context.Context, call model.ToolCall) (json.RawMessage, error) {
	ctx = tools.WithCaller(ctx, tools.Caller{Source: "loom_chat"})
	out, err := r.dispatcher.InvokeNamed(ctx, call.Name, call.Arguments)
	if out.Status == "" && err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

type demoChatModel struct{}

func (demoChatModel) Chat(ctx context.Context, req model.Request) (model.Response, error) {
	if err := ctx.Err(); err != nil {
		return model.Response{}, err
	}
	if len(req.Messages) == 0 {
		return demoChatReply("Enter call <tool name> <JSON object>."), nil
	}
	last := req.Messages[len(req.Messages)-1]
	switch {
	case last.Role == model.RoleTool:
		return demoChatReply(last.Content), nil
	case last.Role == model.RoleUser && len(req.Tools) > 0:
		if text, ok := strings.CutPrefix(last.Content, "call "); ok {
			name, args, _ := strings.Cut(strings.TrimSpace(text), " ")
			if name != "" {
				return model.Response{
					Message: model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{{
						ID: "demo_call", Name: name, Arguments: json.RawMessage(args),
					}}},
					FinishReason: model.FinishToolCalls,
				}, nil
			}
		}
	}
	return demoChatReply("Enter call <tool name> <JSON object>. Use MCP tools/list to find tool names."), nil
}

func (m demoChatModel) Stream(ctx context.Context, req model.Request, callbacks model.StreamCallbacks) (model.Response, error) {
	resp, err := m.Chat(ctx, req)
	if err == nil && resp.Message.Content != "" && callbacks.OnAnswer != nil {
		callbacks.OnAnswer(resp.Message.Content)
	}
	return resp, err
}

func demoChatReply(content string) model.Response {
	return model.Response{
		Message: model.Message{Role: model.RoleAssistant, Content: content}, FinishReason: model.FinishStop,
	}
}
