package tools

import (
	"context"
	"encoding/json"

	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/tool"
)

func (d *Dispatcher) LoomRuntime(caller Caller) tool.Runtime {
	return loomRuntime{dispatcher: d, caller: caller}
}

type loomRuntime struct {
	dispatcher *Dispatcher
	caller     Caller
}

func (r loomRuntime) usesCodeMode() bool {
	return r.dispatcher.codeMode && r.caller.Source == "loom_chat"
}

func (r loomRuntime) Definitions(context.Context) []tool.Definition {
	var definitions []tool.Definition
	for _, def := range r.dispatcher.catalog(r.usesCodeMode()) {
		definitions = append(definitions, tool.Definition{
			Name: def.Name, Title: def.Tool.SourceID + " / " + def.Tool.Name,
			Description: def.Description, Parameters: def.Parameters,
		})
	}
	return definitions
}

func (r loomRuntime) Call(ctx context.Context, call tool.Invocation) (json.RawMessage, error) {
	caller := r.caller
	if origin, ok := tool.CallerFrom[Caller](ctx); ok {
		caller.ChatID, caller.TurnID = origin.ChatID, origin.TurnID
	}
	ctx = context.WithValue(ctx, approvalWaitKey{}, agent.Suspend)
	id := r.dispatcher.names[call.Name]
	if r.usesCodeMode() && !isCodeModeControl(id) {
		id = ToolID{}
	}
	out, err := r.dispatcher.Invoke(WithCaller(ctx, caller), Invocation{Tool: id, Args: call.Arguments})
	if out.Status == "" && err != nil {
		return nil, err
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	if out.Status != Succeeded {
		return nil, &tool.ResponseError{Code: out.Code, JSON: payload}
	}
	return payload, nil
}
