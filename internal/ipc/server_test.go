package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model"
	"github.com/Long-Honey-Road/Go-loom/model/fake"
)

func startTestServer(t *testing.T, a *agent.Agent) string {
	t.Helper()
	// Keep the socket path within the Darwin sockaddr limit even under go test.
	dir, err := os.MkdirTemp("/tmp", "cyan-mint-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "ui.sock")
	listener, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, listener, &core.Session{Agent: a})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("socket after shutdown: %v, want it removed", err)
		}
	})
	return path
}

func dialTestClient(t *testing.T, path string) (net.Conn, *json.Decoder) {
	t.Helper()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn, json.NewDecoder(conn)
}

func readMessage(t *testing.T, dec *json.Decoder, kind string) ServerMessage {
	t.Helper()
	var msg ServerMessage
	if err := dec.Decode(&msg); err != nil {
		t.Fatalf("reading %s: %v", kind, err)
	}
	if msg.Type != kind {
		t.Fatalf("message = %+v, want type %q", msg, kind)
	}
	return msg
}

func TestSharedTurnStreamsAndSurvivesClientDisconnect(t *testing.T) {
	release := make(chan struct{})
	m := fake.New(fake.Text("42"))
	a := agent.New(m, agent.WrapModel(func(next agent.ModelFunc) agent.ModelFunc {
		return func(ctx context.Context, req model.Request, callbacks model.StreamCallbacks) (model.Response, error) {
			callbacks.OnReasoning("calculating")
			select {
			case <-release:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
			return next(ctx, req, callbacks)
		}
	}))
	path := startTestServer(t, a)
	owner, ownerDec := dialTestClient(t, path)
	readMessage(t, ownerDec, "history")
	_, observerDec := dialTestClient(t, path)
	readMessage(t, observerDec, "history")

	if _, err := owner.Write([]byte("{\"type\":\"prompt\",\"text\":\"question\"}\n")); err != nil {
		t.Fatal(err)
	}
	for _, dec := range []*json.Decoder{ownerDec, observerDec} {
		if msg := readMessage(t, dec, "turn_started"); msg.Text != "question" {
			t.Fatalf("prompt = %q", msg.Text)
		}
		if msg := readMessage(t, dec, "reasoning_delta"); msg.Text != "calculating" {
			t.Fatalf("reasoning = %q", msg.Text)
		}
	}
	late, lateDec := dialTestClient(t, path)
	readMessage(t, lateDec, "history")
	readMessage(t, lateDec, "turn_started")
	readMessage(t, lateDec, "reasoning_delta")
	if _, err := late.Write([]byte("{\"type\":\"prompt\",\"text\":\"too early\"}\n")); err != nil {
		t.Fatal(err)
	}
	readMessage(t, lateDec, "rejected")

	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)
	for _, dec := range []*json.Decoder{observerDec, lateDec} {
		readMessage(t, dec, "answer_delta")
		if msg := readMessage(t, dec, "done"); msg.Text != "42" {
			t.Fatalf("answer = %q", msg.Text)
		}
	}
	_, reconnectDec := dialTestClient(t, path)
	got := readMessage(t, reconnectDec, "history").Messages
	if len(got) != 2 || got[0] != (Message{Role: "user", Content: "question"}) ||
		got[1] != (Message{Role: "assistant", Content: "42"}) {
		t.Fatalf("reconnected history = %+v", got)
	}
}

func TestNextClientUsesSharedHistoryAfterTurnError(t *testing.T) {
	m := fake.New(fake.Text("one"), fake.Fail(errors.New("model failed")), fake.Text("two"))
	path := startTestServer(t, agent.New(m))
	first, firstDec := dialTestClient(t, path)
	readMessage(t, firstDec, "history")
	if err := json.NewEncoder(first).Encode(ClientMessage{Type: "prompt", Text: "first"}); err != nil {
		t.Fatal(err)
	}
	readMessage(t, firstDec, "turn_started")
	readMessage(t, firstDec, "answer_delta")
	readMessage(t, firstDec, "done")
	first.Close()

	second, secondDec := dialTestClient(t, path)
	readMessage(t, secondDec, "history")
	enc := json.NewEncoder(second)
	if err := enc.Encode(ClientMessage{Type: "prompt", Text: "failed"}); err != nil {
		t.Fatal(err)
	}
	readMessage(t, secondDec, "turn_started")
	readMessage(t, secondDec, "error")
	if err := enc.Encode(ClientMessage{Type: "prompt", Text: "next"}); err != nil {
		t.Fatal(err)
	}
	readMessage(t, secondDec, "turn_started")
	readMessage(t, secondDec, "answer_delta")
	readMessage(t, secondDec, "done")

	got := m.Calls()[2].Messages
	if len(got) != 3 || got[0].Content != "first" || got[1].Content != "one" || got[2].Content != "next" {
		t.Fatalf("last model request = %+v", got)
	}
}

func TestListenKeepsExistingSocket(t *testing.T) {
	path := startTestServer(t, agent.New(fake.New()))
	if listener, err := Listen(path); err == nil {
		listener.Close()
		t.Fatal("second listener opened the same path")
	}
	_, dec := dialTestClient(t, path)
	readMessage(t, dec, "history")
}
