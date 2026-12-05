package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/toolmcp"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model"
)

func newDemoAgent(d *tools.Dispatcher, opts ...agent.Option) *agent.Agent {
	return newChatAgent(demoChatModel{}, d, opts...)
}

func newChatAgent(m model.Model, dispatcher *tools.Dispatcher, opts ...agent.Option) *agent.Agent {
	if dispatcher != nil {
		opts = append(opts, agent.WithToolRuntime(dispatcher.LoomRuntime(tools.Caller{Source: "loom_chat"})))
	}
	return agent.New(m, opts...)
}

func dispatcherMCPHandler(d *tools.Dispatcher) http.Handler {
	return toolmcp.NewHandler(d)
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
	case last.Role == model.RoleUser && strings.TrimSpace(last.Content) == "ping":
		return demoChatReply("pong"), nil
	case last.Role == model.RoleUser && len(req.Tools) > 0:
		if text, ok := strings.CutPrefix(last.Content, "execute "); ok && demoHasTool(req.Tools, "execute_code") {
			args, _ := json.Marshal(map[string]string{"code": text})
			return demoToolCall("execute_code", args), nil
		}
		if text, ok := strings.CutPrefix(last.Content, "discover "); ok && demoHasTool(req.Tools, "discover_tools") {
			args, _ := json.Marshal(map[string]string{"query": text})
			return demoToolCall("discover_tools", args), nil
		}
		if text, ok := strings.CutPrefix(last.Content, "call "); ok {
			name, args, _ := strings.Cut(strings.TrimSpace(text), " ")
			if name != "" {
				return demoToolCall(name, json.RawMessage(args)), nil
			}
		}
	}
	if demoHasTool(req.Tools, "execute_code") {
		return demoChatReply("Enter discover <query> or execute <JavaScript function>."), nil
	}
	return demoChatReply("Enter call <tool name> <JSON object>. Use MCP tools/list to find tool names."), nil
}

func demoHasTool(definitions []model.ToolDef, name string) bool {
	for _, def := range definitions {
		if def.Name == name {
			return true
		}
	}
	return false
}

func demoToolCall(name string, args json.RawMessage) model.Response {
	return model.Response{
		Message: model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{{
			ID: "demo_call", Name: name, Arguments: args,
		}}},
		FinishReason: model.FinishToolCalls,
	}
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
