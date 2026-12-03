package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		done <- Serve(ctx, listener, core.NewChats(a, ""), nil)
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

func request(t *testing.T, conn net.Conn, msg string) {
	t.Helper()
	if _, err := conn.Write([]byte(msg + "\n")); err != nil {
		t.Fatal(err)
	}
}

func openDefaultChat(t *testing.T, conn net.Conn, dec *json.Decoder) string {
	t.Helper()
	request(t, conn, `{"type":"chat_list","request_id":"list"}`)
	msg := readMessage(t, dec, "chat_list")
	id := string(msg.DefaultChatID)
	if id == "" || msg.RequestID != "list" {
		t.Fatalf("chat list = %+v", msg)
	}
	request(t, conn, fmt.Sprintf(`{"type":"chat_open","chat_id":%q}`, id))
	readMessage(t, dec, "chat_opened")
	return id
}

func TestSharedTurnStreamsAndSurvivesClientDisconnect(t *testing.T) {
	release := make(chan struct{})
	a := agent.New(fake.New(fake.Text("42"), fake.Text("queued")), agent.WrapModel(func(next agent.ModelFunc) agent.ModelFunc {
		return func(ctx context.Context, req model.Request, callbacks model.StreamCallbacks) (model.Response, error) {
			callbacks.OnReasoning("calculating")
			select {
			case <-release:
				return next(ctx, req, callbacks)
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		}
	}))
	path := startTestServer(t, a)
	owner, ownerDec := dialTestClient(t, path)
	aID := openDefaultChat(t, owner, ownerDec)
	observer, observerDec := dialTestClient(t, path)
	openDefaultChat(t, observer, observerDec)

	request(t, owner, fmt.Sprintf(`{"type":"prompt","chat_id":%q,"request_id":"p","text":"question"}`, aID))
	ack := readMessage(t, ownerDec, "turn_accepted")
	if ack.RequestID != "p" || ack.TurnID == 0 {
		t.Fatalf("ack = %+v", ack)
	}
	for _, dec := range []*json.Decoder{ownerDec, observerDec} {
		if msg := readMessage(t, dec, "turn_started"); len(msg.Messages) != 1 || msg.Messages[0].Text != "question" || msg.TurnID != ack.TurnID || string(msg.ChatID) != aID {
			t.Fatalf("started = %+v", msg)
		}
		if msg := readMessage(t, dec, "reasoning_delta"); msg.Text != "calculating" {
			t.Fatalf("reasoning = %q", msg.Text)
		}
	}

	late, lateDec := dialTestClient(t, path)
	request(t, late, fmt.Sprintf(`{"type":"chat_open","chat_id":%q}`, aID))
	if opened := readMessage(t, lateDec, "chat_opened"); opened.ActiveTurnID != ack.TurnID {
		t.Fatalf("snapshot = %+v, want active turn %d", opened, ack.TurnID)
	}
	readMessage(t, lateDec, "turn_started")
	readMessage(t, lateDec, "reasoning_delta")
	request(t, owner, `{"type":"chat_start","request_id":"new","title":"Separate","text":"B1"}`)
	opened := readMessage(t, ownerDec, "chat_opened")
	if opened.Chat == nil || opened.Chat.Title != "Separate" || opened.RequestID != "new" ||
		!opened.Queued || opened.ActiveTurnID != 0 || opened.TurnID != 1 || opened.MessageID != 1 {
		t.Fatalf("queued chat start = %+v", opened)
	}
	b := opened.Chat
	readMessage(t, ownerDec, "message_queued")
	request(t, owner, fmt.Sprintf(`{"type":"prompt","chat_id":%q,"request_id":"more","text":"B2"}`, b.ID))
	if msg := readMessage(t, ownerDec, "turn_accepted"); !msg.Queued || msg.TurnID != 1 || msg.MessageID != 2 {
		t.Fatalf("acceptance = %+v", msg)
	}
	readMessage(t, ownerDec, "message_queued")
	other, otherDec := dialTestClient(t, path)
	request(t, other, fmt.Sprintf(`{"type":"chat_open","chat_id":%q}`, b.ID))
	if msg := readMessage(t, otherDec, "chat_opened"); msg.QueuedTurn == nil || msg.QueuedTurn.ID != 1 ||
		len(msg.QueuedTurn.Messages) != 2 || msg.QueuedTurn.Messages[1].Text != "B2" {
		t.Fatalf("queued snapshot = %+v", msg)
	}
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
	started := readMessage(t, otherDec, "turn_started")
	if len(started.Messages) != 2 || started.Messages[0].Text != "B1" || started.Messages[1].Text != "B2" {
		t.Fatalf("queued start = %+v", started)
	}
	readMessage(t, otherDec, "reasoning_delta")
	readMessage(t, otherDec, "answer_delta")
	if msg := readMessage(t, otherDec, "done"); msg.Text != "queued" {
		t.Fatalf("queued answer = %+v", msg)
	}
	request(t, other, `{"type":"chat_open","chat_id":"unknown","request_id":"bad"}`)
	if msg := readMessage(t, otherDec, "rejected"); msg.Code != "chat_not_found" || msg.RequestID != "bad" {
		t.Fatalf("rejection = %+v", msg)
	}
	request(t, other, fmt.Sprintf(`{"type":"chat_history","chat_id":%q}`, b.ID))
	if msg := readMessage(t, otherDec, "chat_history"); len(msg.Turns) != 1 || len(msg.Turns[0].Messages) != 2 {
		t.Fatalf("B history = %+v", msg)
	}
	request(t, observer, fmt.Sprintf(`{"type":"chat_open","chat_id":%q}`, b.ID))
	readMessage(t, observerDec, "chat_opened")
	request(t, observer, fmt.Sprintf(`{"type":"chat_open","chat_id":%q}`, aID))
	got := readMessage(t, observerDec, "chat_opened").Turns
	if len(got) != 1 || len(got[0].Messages) != 1 || got[0].Messages[0].Text != "question" || got[0].Answer != "42" || got[0].ID != ack.TurnID {
		t.Fatalf("reopened history = %+v", got)
	}
}

func TestNextClientUsesSharedHistoryAfterTurnError(t *testing.T) {
	m := fake.New(fake.Text("one"), fake.Fail(errors.New("model failed")), fake.Text("two"))
	path := startTestServer(t, agent.New(m))
	conn, dec := dialTestClient(t, path)
	id := openDefaultChat(t, conn, dec)
	for _, turn := range []struct{ question, terminal string }{
		{"first", "done"}, {"failed", "error"}, {"next", "done"},
	} {
		request(t, conn, fmt.Sprintf(`{"type":"prompt","chat_id":%q,"text":%q}`, id, turn.question))
		readMessage(t, dec, "turn_accepted")
		readMessage(t, dec, "turn_started")
		if turn.terminal == "done" {
			readMessage(t, dec, "answer_delta")
		}
		terminal := readMessage(t, dec, turn.terminal)
		if turn.terminal == "error" && (terminal.Code != core.ResponseFailed || terminal.Text != "") {
			t.Fatalf("failure event = %+v", terminal)
		}
	}

	got := m.Calls()[2].Messages
	if len(got) != 3 || got[0].Content != "first" || got[1].Content != "one" || got[2].Content != "next" {
		t.Fatalf("last model request = %+v", got)
	}
	request(t, conn, fmt.Sprintf(`{"type":"chat_history","chat_id":%q,"limit":1}`, id))
	page := readMessage(t, dec, "chat_history")
	if len(page.Turns) != 1 || page.Turns[0].Answer != "two" || page.BeforeTurnID == 0 {
		t.Fatalf("history page = %+v", page)
	}
	request(t, conn, fmt.Sprintf(`{"type":"chat_history","chat_id":%q,"limit":2,"before_turn_id":%d}`, id, page.BeforeTurnID))
	page = readMessage(t, dec, "chat_history")
	if len(page.Turns) != 2 || page.Turns[0].Answer != "one" ||
		page.Turns[1].Failure != core.ResponseFailed || len(page.Turns[1].Messages) != 1 ||
		page.Turns[1].Messages[0].Text != "failed" || page.BeforeTurnID != 0 {
		t.Fatalf("older history page = %+v", page)
	}
}

func TestChatStartOpensNewChatAndStreamsFirstTurn(t *testing.T) {
	m := fake.New(fake.Text("first"), fake.Text("second"), fake.Text("third"), fake.Text("follow-up"))
	path := startTestServer(t, agent.New(m))
	conn, dec := dialTestClient(t, path)
	defaultID := openDefaultChat(t, conn, dec)
	request(t, conn, `{"type":"chat_create","title":"New chat 2"}`)
	readMessage(t, dec, "chat_created")

	var lastID core.ChatID
	for i, test := range []struct {
		requestID string
		title     string
		wantTitle string
		answer    string
	}{
		{"first", "", "New chat", "first"},
		{"second", " ", "New chat 3", "second"},
		{"third", "  Project notes  ", "Project notes", "third"},
	} {
		request(t, conn, fmt.Sprintf(`{"type":"chat_start","request_id":%q,"title":%q,"text":"first question"}`, test.requestID, test.title))
		opened := readMessage(t, dec, "chat_opened")
		if opened.RequestID != test.requestID || opened.ChatID == "" || string(opened.ChatID) == defaultID ||
			opened.Chat == nil || opened.Chat.ID != opened.ChatID || opened.Chat.Title != test.wantTitle ||
			opened.ActiveTurnID != 1 || len(opened.Turns) != 0 {
			t.Fatalf("opened = %+v (chat: %+v), want a new chat titled %q", opened, opened.Chat, test.wantTitle)
		}
		lastID = opened.ChatID
		for _, event := range []struct{ kind, text string }{
			{"turn_started", "first question"},
			{"answer_delta", test.answer},
			{"done", test.answer},
		} {
			msg := readMessage(t, dec, event.kind)
			gotText := msg.Text
			if event.kind == "turn_started" && len(msg.Messages) == 1 {
				gotText = msg.Messages[0].Text
			}
			if msg.ChatID != opened.ChatID || msg.TurnID != opened.ActiveTurnID || msg.RequestID != "" || gotText != event.text {
				t.Fatalf("%s = %+v, want text %q for new chat %s", event.kind, msg, event.text, opened.ChatID)
			}
		}

		request(t, conn, fmt.Sprintf(`{"type":"chat_history","chat_id":%q}`, opened.ChatID))
		history := readMessage(t, dec, "chat_history")
		if len(history.Turns) != 1 || history.Turns[0].ID != opened.ActiveTurnID ||
			history.Turns[0].Answer != test.answer || len(history.Turns[0].Messages) != 1 ||
			history.Turns[0].Messages[0].Text != "first question" {
			t.Fatalf("history = %+v", history.Turns)
		}
		request(t, conn, `{"type":"chat_list"}`)
		list := readMessage(t, dec, "chat_list").Chats
		if len(list) != i+3 || list[len(list)-1] != *opened.Chat {
			t.Fatalf("chat list = %+v, want %d chats ending in %+v", list, i+3, *opened.Chat)
		}
	}

	request(t, conn, fmt.Sprintf(`{"type":"prompt","chat_id":%q,"text":"follow-up question"}`, lastID))
	if ack := readMessage(t, dec, "turn_accepted"); ack.ChatID != lastID || ack.TurnID != 2 {
		t.Fatalf("follow-up acknowledgement = %+v", ack)
	}
}

func TestChatStartRejectionPreservesCatalogueAndSubscription(t *testing.T) {
	release := make(chan struct{})
	a := agent.New(fake.New(fake.Text("unchanged"), fake.Text("queued answer")), agent.WrapModel(func(next agent.ModelFunc) agent.ModelFunc {
		return func(ctx context.Context, req model.Request, callbacks model.StreamCallbacks) (model.Response, error) {
			select {
			case <-release:
				return next(ctx, req, callbacks)
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		}
	}))
	path := startTestServer(t, a)
	conn, dec := dialTestClient(t, path)
	id := openDefaultChat(t, conn, dec)
	checkCatalogue := func() {
		t.Helper()
		request(t, conn, `{"type":"chat_list"}`)
		list := readMessage(t, dec, "chat_list")
		if len(list.Chats) != 1 || string(list.Chats[0].ID) != id {
			t.Fatalf("chat list = %+v, want only the previous chat %s", list.Chats, id)
		}
	}

	request(t, conn, `{"type":"chat_start","request_id":"blank","text":" \t\n "}`)
	if msg := readMessage(t, dec, "rejected"); msg.RequestID != "blank" || msg.Code != "invalid_request" {
		t.Fatalf("blank rejection = %+v", msg)
	}
	checkCatalogue()

	request(t, conn, fmt.Sprintf(`{"type":"prompt","chat_id":%q,"text":"original question"}`, id))
	accepted := readMessage(t, dec, "turn_accepted")
	readMessage(t, dec, "turn_started")
	for range core.MaxQueuedMessages {
		request(t, conn, fmt.Sprintf(`{"type":"prompt","chat_id":%q,"text":"queued question"}`, id))
		readMessage(t, dec, "turn_accepted")
		readMessage(t, dec, "message_queued")
	}
	request(t, conn, `{"type":"chat_start","request_id":"occupied","text":"new question"}`)
	if msg := readMessage(t, dec, "rejected"); msg.RequestID != "occupied" || msg.Code != "queue_full" {
		t.Fatalf("queue rejection = %+v", msg)
	}
	checkCatalogue()

	close(release)
	for _, kind := range []string{"answer_delta", "done"} {
		msg := readMessage(t, dec, kind)
		if string(msg.ChatID) != id || msg.TurnID != accepted.TurnID || msg.Text != "unchanged" {
			t.Fatalf("%s = %+v, want the original chat's answer", kind, msg)
		}
	}
}

func TestInvalidCommandKeepsRequestID(t *testing.T) {
	path := startTestServer(t, agent.New(fake.New()))
	conn, dec := dialTestClient(t, path)
	request(t, conn, `{"type":"chat_history","request_id":"bad","limit":"ten"}`)
	if msg := readMessage(t, dec, "rejected"); msg.RequestID != "bad" || msg.Code != "invalid_request" {
		t.Fatalf("rejection = %+v", msg)
	}
}

func TestListenKeepsExistingSocket(t *testing.T) {
	path := startTestServer(t, agent.New(fake.New()))
	if listener, err := Listen(path); err == nil {
		listener.Close()
		t.Fatal("second listener opened the same path")
	}
	conn, dec := dialTestClient(t, path)
	request(t, conn, `{"type":"chat_list"}`)
	readMessage(t, dec, "chat_list")
}
