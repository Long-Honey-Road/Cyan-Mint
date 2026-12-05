package core

import (
	"context"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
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

func runTurn(ctx context.Context, a *agent.Agent, system string, history []CompletedTurn, input []UserMessage, run *runningTurn, yield func(context.Context, func(context.Context) error) error, emit func(Event)) (string, error) {
	messages := make([]model.Message, 0, len(history)*2+len(input))
	for _, turn := range history {
		if turn.Failure != "" {
			continue
		}
		messages = appendUserMessages(messages, turn.Messages)
		messages = append(messages, model.Message{Role: model.RoleAssistant, Content: turn.Answer})
	}
	messages = appendUserMessages(messages, input)
	turn := agent.Turn{
		System:   system,
		Caller:   tools.Caller{ChatID: string(run.chatID), TurnID: uint64(run.id)},
		Messages: messages,
		Yield:    yield,
		Stream: agent.Stream{
			OnAnswer:    func(d string) { emit(Event{Kind: AnswerDelta, Text: d}) },
			OnReasoning: func(d string) { emit(Event{Kind: ReasoningDelta, Text: d}) },
			Waiting:     func() { emit(Event{Kind: Waiting}) },
			Reset:       func() { emit(Event{Kind: Reset}) },
			ToolCall:    func(c model.ToolCall) { emit(Event{Kind: ToolCall, ToolCall: &c}) },
			Event:       func(e tool.Event) { emit(Event{Kind: ToolEvent, Tool: &e}) },
		},
	}

	res, err := a.Run(tools.WithCodeModeTurn(ctx), turn)
	return res.Text, err
}

func appendUserMessages(messages []model.Message, input []UserMessage) []model.Message {
	for _, message := range input {
		messages = append(messages, model.Message{Role: model.RoleUser, Content: message.Text})
	}
	return messages
}
