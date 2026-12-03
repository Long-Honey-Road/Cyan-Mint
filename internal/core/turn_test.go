package core

import (
	"context"
	"reflect"
	"testing"

	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model"
	"github.com/Long-Honey-Road/Go-loom/model/fake"
)

func TestRunTurnEmitsSeparateTextEvents(t *testing.T) {
	m := fake.New(fake.Text("42"))
	a := agent.New(m, agent.WrapModel(func(next agent.ModelFunc) agent.ModelFunc {
		return func(ctx context.Context, req model.Request, callbacks model.StreamCallbacks) (model.Response, error) {
			callbacks.OnReasoning("thinking")
			return next(ctx, req, callbacks)
		}
	}))

	var events []Event
	_, err := runTurn(context.Background(), a, "", nil, []UserMessage{{Text: "question"}}, &runningTurn{}, nil, func(event Event) {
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
