package core

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model"
	"github.com/Long-Honey-Road/Go-loom/model/fake"
)

func TestSessionKeepsOnlyCompletedTurns(t *testing.T) {
	failed := errors.New("model failed")
	m := fake.New(fake.Text("first answer"), fake.Fail(failed), fake.Text("next answer"))
	session := Session{Agent: agent.New(m), System: "system prompt"}
	ctx := context.Background()
	discard := func(Event) {}

	if _, err := session.Run(ctx, "first question", discard); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Run(ctx, "failed question", discard); !errors.Is(err, failed) {
		t.Fatalf("failed turn error = %v, want %v", err, failed)
	}
	answer, err := session.Run(ctx, "next question", discard)
	if err != nil || answer != "next answer" {
		t.Fatalf("answer = %q, error = %v", answer, err)
	}

	want := []model.Message{
		{Role: model.RoleSystem, Content: "system prompt"},
		{Role: model.RoleUser, Content: "first question"},
		{Role: model.RoleAssistant, Content: "first answer"},
		{Role: model.RoleUser, Content: "next question"},
	}
	if got := m.Calls()[2].Messages; !reflect.DeepEqual(got, want) {
		t.Fatalf("messages = %+v, want %+v", got, want)
	}
}

func TestSessionEmitsSeparateTextEvents(t *testing.T) {
	m := fake.New(fake.Text("42"))
	a := agent.New(m, agent.WrapModel(func(next agent.ModelFunc) agent.ModelFunc {
		return func(ctx context.Context, req model.Request, callbacks model.StreamCallbacks) (model.Response, error) {
			callbacks.OnReasoning("thinking")
			return next(ctx, req, callbacks)
		}
	}))
	session := Session{Agent: a}

	var events []Event
	_, err := session.Run(context.Background(), "question", func(event Event) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Event{
		{Kind: ReasoningDelta, Text: "thinking"},
		{Kind: AnswerDelta, Text: "42"},
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %+v, want %+v", events, want)
	}
}
