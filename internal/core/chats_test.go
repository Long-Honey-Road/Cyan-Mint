package core

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model"
	"github.com/Long-Honey-Road/Go-loom/model/fake"
)

func nextEvent(t *testing.T, sub *Subscription, kind EventKind) ChatEvent {
	t.Helper()
	select {
	case event := <-sub.Events():
		if event.Kind != kind {
			t.Fatalf("event = %+v, want %q", event, kind)
		}
		return event
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %q", kind)
		return ChatEvent{}
	}
}

func openChat(t *testing.T, chats *Chats, id ChatID) (HistoryPage, []ChatEvent, *Subscription) {
	t.Helper()
	page, replay, sub, err := chats.Open(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	return page, replay, sub
}

func TestChatsKeepIndependentModelHistories(t *testing.T) {
	m := fake.New(fake.Text("first"), fake.Text("separate"), fake.Fail(errors.New("model failed")), fake.Text("last"))
	chats := NewChats(agent.New(m), "system prompt")
	a := chats.DefaultID()
	b := chats.Create("Other").ID
	_, _, aSub := openChat(t, chats, a)
	_, _, bSub := openChat(t, chats, b)

	for _, step := range []struct {
		id     ChatID
		sub    *Subscription
		input  string
		finish EventKind
	}{
		{a, aSub, "question A", TurnDone},
		{b, bSub, "question B", TurnDone},
		{a, aSub, "failed", TurnError},
		{a, aSub, "follow-up A", TurnDone},
	} {
		id, err := chats.StartTurn(context.Background(), step.id, step.input)
		if err != nil {
			t.Fatal(err)
		}
		started := nextEvent(t, step.sub, TurnStarted)
		if started.ChatID != step.id || started.TurnID != id || started.Text != step.input {
			t.Fatalf("started = %+v", started)
		}
		if step.finish == TurnDone {
			nextEvent(t, step.sub, AnswerDelta)
		}
		nextEvent(t, step.sub, step.finish)
	}
	chats.Wait()

	var contents [][]string
	for _, request := range m.Calls() {
		var messages []string
		for _, message := range request.Messages {
			messages = append(messages, message.Content)
		}
		contents = append(contents, messages)
	}
	want := [][]string{
		{"system prompt", "question A"},
		{"system prompt", "question B"},
		{"system prompt", "question A", "first", "failed"},
		{"system prompt", "question A", "first", "follow-up A"},
	}
	if !reflect.DeepEqual(contents, want) {
		t.Fatalf("model got %v, want %v", contents, want)
	}
	page, err := chats.History(a, 0, 1)
	if err != nil || len(page.Turns) != 1 || page.Turns[0].Answer != "last" || page.Before == 0 {
		t.Fatalf("recent history = %+v, %v", page, err)
	}
	older, err := chats.History(a, page.Before, 1)
	if err != nil || len(older.Turns) != 1 || older.Turns[0].Answer != "first" || older.Before != 0 {
		t.Fatalf("older history = %+v, %v", older, err)
	}
}

func TestOpenCatchesCompletionWhileSlowSubscriberFallsBehind(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	streaming := make(chan struct{})
	advance := make(chan struct{})
	a := agent.New(fake.New(fake.Text("result")), agent.WrapModel(func(next agent.ModelFunc) agent.ModelFunc {
		return func(ctx context.Context, req model.Request, callbacks model.StreamCallbacks) (model.Response, error) {
			callbacks.OnReasoning("thinking")
			close(streaming)
			for range 128 {
				select {
				case <-advance:
				case <-ctx.Done():
					return model.Response{}, ctx.Err()
				}
				callbacks.OnReasoning("more")
			}
			return next(ctx, req, callbacks)
		}
	}))
	chats := NewChats(a, "")
	id := chats.DefaultID()
	_, _, slow := openChat(t, chats, id)
	turnID, err := chats.StartTurn(ctx, id, "question")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-streaming:
	case <-time.After(3 * time.Second):
		t.Fatal("model did not start")
	}
	page, replay, late := openChat(t, chats, id)
	if len(page.Turns) != 0 || len(replay) != 2 || replay[0].TurnID != turnID ||
		replay[0].Kind != TurnStarted || replay[1].Kind != ReasoningDelta {
		t.Fatalf("initial history = %+v, replay = %+v", page, replay)
	}
	for range 128 {
		select {
		case advance <- struct{}{}:
		case <-time.After(3 * time.Second):
			t.Fatal("model did not advance")
		}
		nextEvent(t, late, ReasoningDelta)
	}
	select {
	case <-slow.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("slow subscriber stayed attached")
	}
	nextEvent(t, late, AnswerDelta)
	nextEvent(t, late, TurnDone)
	page, replay, _ = openChat(t, chats, id)
	if len(page.Turns) != 1 || page.Turns[0].ID != turnID || len(replay) != 0 {
		t.Fatalf("final history = %+v, replay = %+v", page, replay)
	}
}
