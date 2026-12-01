package core

import (
	"context"

	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model"
	"github.com/Long-Honey-Road/Go-loom/tool"
)

type EventKind string

const (
	AnswerDelta    EventKind = "answer_delta"
	ReasoningDelta EventKind = "reasoning_delta"
	Waiting        EventKind = "waiting"
	Reset          EventKind = "reset"
	ToolCall       EventKind = "tool_call"
	ToolEvent      EventKind = "tool_event"
)

type Event struct {
	Kind     EventKind
	Text     string
	ToolCall *model.ToolCall
	Tool     *tool.Event
}

func runTurn(ctx context.Context, a *agent.Agent, system string, history []CompletedTurn, text string, emit func(Event)) (string, error) {
	messages := make([]model.Message, 0, len(history)*2+1)
	for _, turn := range history {
		messages = append(messages, model.Message{Role: model.RoleUser, Content: turn.Prompt},
			model.Message{Role: model.RoleAssistant, Content: turn.Answer})
	}
	messages = append(messages, model.Message{Role: model.RoleUser, Content: text})
	turn := agent.Turn{
		System:   system,
		Messages: messages,
		Stream: agent.Stream{
			OnAnswer:    func(d string) { emit(Event{Kind: AnswerDelta, Text: d}) },
			OnReasoning: func(d string) { emit(Event{Kind: ReasoningDelta, Text: d}) },
			Waiting:     func() { emit(Event{Kind: Waiting}) },
			Reset:       func() { emit(Event{Kind: Reset}) },
			ToolCall:    func(c model.ToolCall) { emit(Event{Kind: ToolCall, ToolCall: &c}) },
			Event:       func(e tool.Event) { emit(Event{Kind: ToolEvent, Tool: &e}) },
		},
	}

	res, err := a.Run(ctx, turn)
	return res.Text, err
}
