package core

import (
	"context"
	"slices"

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

// Callers must run turns on the same session in sequence.
type Session struct {
	Agent   *agent.Agent
	System  string
	history []model.Message
}

func (s *Session) History() []model.Message {
	return slices.Clone(s.history)
}

func (s *Session) Run(ctx context.Context, text string, emit func(Event)) (string, error) {
	turn := agent.Turn{
		System:   s.System,
		Messages: append(s.history, model.Message{Role: model.RoleUser, Content: text}),
		Stream: agent.Stream{
			OnAnswer:    func(d string) { emit(Event{Kind: AnswerDelta, Text: d}) },
			OnReasoning: func(d string) { emit(Event{Kind: ReasoningDelta, Text: d}) },
			Waiting:     func() { emit(Event{Kind: Waiting}) },
			Reset:       func() { emit(Event{Kind: Reset}) },
			ToolCall:    func(c model.ToolCall) { emit(Event{Kind: ToolCall, ToolCall: &c}) },
			Event:       func(e tool.Event) { emit(Event{Kind: ToolEvent, Tool: &e}) },
		},
	}

	res, err := s.Agent.Run(ctx, turn)
	if err != nil {
		return "", err
	}
	s.history = append(turn.Messages, model.Message{Role: model.RoleAssistant, Content: res.Text})
	return res.Text, nil
}
