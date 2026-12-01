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
	snapshot, sub, err := chats.Open(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	return snapshot.History, snapshot.Replay, sub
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
		admission, err := chats.SubmitTurn(context.Background(), step.id, step.input)
		if err != nil {
			t.Fatal(err)
		}
		started := nextEvent(t, step.sub, TurnStarted)
		if started.ChatID != step.id || started.TurnID != admission.TurnID || len(started.Messages) != 1 || started.Messages[0].Text != step.input {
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
	older, err := chats.History(a, page.Before, 2)
	if err != nil || len(older.Turns) != 2 || older.Turns[0].Answer != "first" ||
		older.Turns[1].Failure != ResponseFailed || older.Turns[1].Messages[0].Text != "failed" || older.Before != 0 {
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
	admission, err := chats.SubmitTurn(ctx, id, "question")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-streaming:
	case <-time.After(3 * time.Second):
		t.Fatal("model did not start")
	}
	page, replay, late := openChat(t, chats, id)
	if len(page.Turns) != 0 || len(replay) != 2 || replay[0].TurnID != admission.TurnID ||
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
	if len(page.Turns) != 1 || page.Turns[0].ID != admission.TurnID || len(replay) != 0 {
		t.Fatalf("final history = %+v, replay = %+v", page, replay)
	}
}

func TestQueuedMessagesRunTogetherInFirstChatOrder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	releaseInitial := make(chan struct{})
	releaseGroup := make(chan struct{})
	startedGroup := make(chan struct{})
	m := fake.New(fake.Text("initial answer"), fake.Text("group answer"), fake.Fail(errors.New("B failed")), fake.Text("last"))
	a := agent.New(m, agent.WrapModel(func(next agent.ModelFunc) agent.ModelFunc {
		return func(ctx context.Context, req model.Request, callbacks model.StreamCallbacks) (model.Response, error) {
			var release <-chan struct{}
			switch req.Messages[len(req.Messages)-1].Content {
			case "initial":
				release = releaseInitial
			case "A2":
				close(startedGroup)
				release = releaseGroup
			}
			if release != nil {
				select {
				case <-release:
				case <-ctx.Done():
					return model.Response{}, ctx.Err()
				}
			}
			return next(ctx, req, callbacks)
		}
	}))
	chats := NewChats(a, "")
	aID, bID := chats.DefaultID(), chats.Create("B").ID

	submit := func(id ChatID, text string) TurnID {
		t.Helper()
		turn, err := chats.SubmitTurn(ctx, id, text)
		if err != nil {
			t.Fatalf("submit %q: %v", text, err)
		}
		return turn.TurnID
	}
	submit(aID, "initial")
	a1 := submit(aID, "A1")
	submit(bID, "B1")
	if a2 := submit(aID, "A2"); a2 != a1 {
		t.Fatalf("A2 turn = %d, want %d", a2, a1)
	}
	close(releaseInitial)
	select {
	case <-startedGroup:
	case <-time.After(3 * time.Second):
		t.Fatal("group did not start")
	}
	if a3 := submit(aID, "A3"); a3 == a1 {
		t.Fatalf("A3 joined the already active turn %d", a3)
	}
	close(releaseGroup)
	chats.Wait()

	calls := m.Calls()
	if len(calls) != 4 {
		t.Fatalf("model calls = %d, want 4", len(calls))
	}
	wantA := []model.Message{
		{Role: model.RoleUser, Content: "initial"},
		{Role: model.RoleAssistant, Content: "initial answer"},
		{Role: model.RoleUser, Content: "A1"},
		{Role: model.RoleUser, Content: "A2"},
	}
	wantB := []model.Message{{Role: model.RoleUser, Content: "B1"}}
	wantA3 := append(wantA, model.Message{Role: model.RoleAssistant, Content: "group answer"},
		model.Message{Role: model.RoleUser, Content: "A3"})
	if !reflect.DeepEqual(calls[1].Messages, wantA) || !reflect.DeepEqual(calls[2].Messages, wantB) ||
		!reflect.DeepEqual(calls[3].Messages, wantA3) {
		t.Fatalf("model got A = %+v, B = %+v, A3 = %+v", calls[1].Messages, calls[2].Messages, calls[3].Messages)
	}
}
