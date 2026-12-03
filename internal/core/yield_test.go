//go:build loom_dispatcher

package core

import (
	"context"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model/fake"
	"github.com/Long-Honey-Road/Go-loom/tool"
)

func TestWaitingTurnReleasesSlotAndResumesOriginalChat(t *testing.T) {
	const budget = 150 * time.Millisecond
	started, approve := make(chan struct{}), make(chan struct{})
	wait := tool.MustDefine("confirm", "wait for approval", func(ctx context.Context, _ struct{}) (string, error) {
		err := agent.Suspend(ctx, func(ctx context.Context) error {
			close(started)
			select {
			case <-approve:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		return "confirmed", err
	})
	model := fake.New(fake.ToolCall("confirm", struct{}{}), fake.Text("second chat"), fake.Text("first chat"))
	chats := NewChats(agent.New(model, agent.Timeout(budget), agent.Tools(tool.MustSet(wait))), "")
	defer chats.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	a := chats.DefaultID()
	b := chats.Create("B").ID
	_, subA, err := chats.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	defer subA.Close()
	_, subB, err := chats.Open(b)
	if err != nil {
		t.Fatal(err)
	}
	defer subB.Close()

	first, err := chats.SubmitTurn(ctx, a, "pause")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first chat never waited")
	}
	snapshot, reopened, err := chats.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
	if len(snapshot.Replay) == 0 || snapshot.Replay[0].TurnID != first.TurnID {
		t.Fatal("reopened chat lost its waiting turn")
	}
	if _, err := chats.SubmitTurn(ctx, b, "continue"); err != nil {
		t.Fatal(err)
	}
	readDone := func(sub *Subscription, want string) {
		t.Helper()
		for {
			select {
			case event := <-sub.Events():
				if event.Kind == TurnError {
					t.Fatalf("turn failed: %+v", event)
				}
				if event.Kind == TurnDone {
					if event.Text != want {
						t.Fatalf("answer = %q, want %q", event.Text, want)
					}
					return
				}
			case <-ctx.Done():
				t.Fatal("turn did not finish")
			}
		}
	}
	readDone(subB, "second chat")
	time.Sleep(2 * budget)
	close(approve)
	readDone(subA, "first chat")
	history, err := chats.History(a, 0, 0)
	if err != nil || len(history.Turns) != 1 || history.Turns[0].ID != first.TurnID {
		t.Fatalf("history = %+v, error = %v", history, err)
	}
}
