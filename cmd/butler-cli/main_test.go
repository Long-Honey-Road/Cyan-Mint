package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
)

func startCLIChat(t *testing.T, enc *json.Encoder, decode func(any) error, turns ...ipc.CompletedTurn) {
	t.Helper()
	for _, frame := range []struct {
		command string
		reply   ipc.ServerMessage
	}{
		{"chat_list", ipc.ServerMessage{Type: "chat_list", DefaultChatID: "a"}},
		{"chat_open", ipc.ServerMessage{Type: "chat_opened", ChatID: "a", Turns: turns}},
	} {
		var req ipc.ClientMessage
		if err := decode(&req); err != nil || req.Type != frame.command || req.RequestID == "" {
			t.Fatalf("startup request = %+v, %v, want %s", req, err, frame.command)
		}
		if req.Type == "chat_open" && req.ChatID != "a" {
			t.Fatalf("opened %v, want a", req.ChatID)
		}
		frame.reply.RequestID = req.RequestID
		if err := enc.Encode(frame.reply); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRunWaitsForPipedTurns(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close(); server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := server.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	finished := make(chan error, 1)
	go func() {
		finished <- run(ctx, client, io.NopCloser(strings.NewReader("question\nnext\n")), &stdout, &stderr, false)
	}()

	enc, dec := json.NewEncoder(server), json.NewDecoder(server)
	startCLIChat(t, enc, dec.Decode)
	for i, question := range []string{"question", "next"} {
		var request ipc.ClientMessage
		if err := dec.Decode(&request); err != nil || request.Type != "prompt" || request.Text != question || request.ChatID != "a" || request.RequestID == "" {
			t.Fatalf("request = %+v, err = %v, want prompt %q", request, err, question)
		}
		for _, msg := range []ipc.ServerMessage{
			{Type: "turn_accepted", MessageID: 1, RequestID: request.RequestID},
			{Type: "turn_started", Messages: []ipc.UserMessage{{ID: 1, Text: request.Text}}},
			{Type: "reasoning_delta", Text: "thinking"},
			{Type: "answer_delta", Text: "the answer"},
			{Type: "done", Text: "the answer"},
		} {
			msg.ChatID, msg.TurnID = "a", core.TurnID(i+1)
			if err := enc.Encode(msg); err != nil {
				t.Fatal(err)
			}
		}
	}

	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("CLI did not exit after stdin EOF and both answers")
	}
	if got := stdout.String(); strings.Count(got, "the answer") != 2 || strings.Count(got, "\033[33mthinking\033[0m") != 2 {
		t.Fatalf("stdout = %q, want each streamed answer and colored reasoning once", got)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunDisplaysSharedTurnWhileStdinIsIdle(t *testing.T) {
	client, server := net.Pipe()
	in, input := io.Pipe()
	out, output := io.Pipe()
	t.Cleanup(func() {
		client.Close()
		server.Close()
		in.Close()
		input.Close()
		out.Close()
		output.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := server.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}

	finished := make(chan error, 1)
	go func() { finished <- run(ctx, client, in, output, io.Discard, true) }()
	const expected = "Type /help for commands.\nuser: earlier\nassistant: before\n> \nuser: remote\nassistant: shared answer\n> "
	shown := make(chan string, 1)
	go func() {
		buf := make([]byte, len(expected))
		n, _ := io.ReadFull(out, buf)
		shown <- string(buf[:n])
	}()

	enc := json.NewEncoder(server)
	startCLIChat(t, enc, json.NewDecoder(server).Decode, ipc.CompletedTurn{TurnMessages: ipc.TurnMessages{ID: 1, Messages: []ipc.UserMessage{{ID: 1, Text: "earlier"}}}, Answer: "before"})
	for _, msg := range []ipc.ServerMessage{
		{ChatID: "a", TurnID: 2, Type: "turn_started", Messages: []ipc.UserMessage{{ID: 1, Text: "remote"}}},
		{ChatID: "a", TurnID: 2, Type: "answer_delta", Text: "shared answer"},
		{ChatID: "a", TurnID: 2, Type: "done", Text: "shared answer"},
	} {
		if err := enc.Encode(msg); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case got := <-shown:
		if got != expected {
			t.Fatalf("stdout = %q", got)
		}
	case <-ctx.Done():
		t.Fatal("CLI did not display the shared turn with stdin left open")
	}
	input.Close()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("CLI did not exit after stdin EOF")
	}
}

func TestPipedChatCommandsWaitForPreviousTurn(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close(); server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := server.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	finished := make(chan error, 1)
	go func() {
		in := io.NopCloser(strings.NewReader("first\n/new Separate\nsecond\n"))
		finished <- run(ctx, client, in, &stdout, io.Discard, false)
	}()
	enc, dec := json.NewEncoder(server), json.NewDecoder(server)
	startCLIChat(t, enc, dec.Decode)

	read := func(kind string) ipc.ClientMessage {
		t.Helper()
		var req ipc.ClientMessage
		if err := dec.Decode(&req); err != nil || req.Type != kind {
			t.Fatalf("request = %+v, %v, want %s", req, err, kind)
		}
		return req
	}
	send := func(msg ipc.ServerMessage) {
		t.Helper()
		if err := enc.Encode(msg); err != nil {
			t.Fatal(err)
		}
	}

	first := read("prompt")
	if first.ChatID != "a" || first.Text != "first" {
		t.Fatalf("first prompt = %+v", first)
	}
	if err := server.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var early ipc.ClientMessage
	if err := dec.Decode(&early); !os.IsTimeout(err) {
		t.Fatalf("read before done = %+v, %v", early, err)
	}
	if err := server.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// A decoder remembers a pipe timeout. Start a fresh decoder for later commands.
	dec = json.NewDecoder(server)
	send(ipc.ServerMessage{Type: "turn_accepted", MessageID: 1, ChatID: "a", TurnID: 1, RequestID: first.RequestID})
	send(ipc.ServerMessage{Type: "turn_started", ChatID: "a", TurnID: 1, Text: first.Text})
	send(ipc.ServerMessage{Type: "done", ChatID: "a", TurnID: 1, Text: "first answer"})

	create := read("chat_create")
	if create.Title != "Separate" {
		t.Fatalf("create request = %+v", create)
	}
	send(ipc.ServerMessage{Type: "chat_created", ChatID: "b", RequestID: create.RequestID})
	open := read("chat_open")
	if open.ChatID != "b" {
		t.Fatalf("open request = %+v", open)
	}
	send(ipc.ServerMessage{Type: "chat_opened", ChatID: "b", RequestID: open.RequestID})

	second := read("prompt")
	if second.ChatID != "b" || second.Text != "second" {
		t.Fatalf("second prompt = %+v", second)
	}
	send(ipc.ServerMessage{Type: "turn_accepted", MessageID: 1, ChatID: "b", TurnID: 1, RequestID: second.RequestID})
	send(ipc.ServerMessage{Type: "turn_started", ChatID: "b", TurnID: 1, Text: second.Text})
	send(ipc.ServerMessage{Type: "done", ChatID: "b", TurnID: 1, Text: "second answer"})
	select {
	case err := <-finished:
		if err != nil || !strings.Contains(stdout.String(), "first answer") || !strings.Contains(stdout.String(), "second answer") {
			t.Fatalf("output = %q, error = %v", stdout.String(), err)
		}
	case <-ctx.Done():
		t.Fatal("CLI did not exit after both turns")
	}
}

func TestInteractiveCLIQueuesAnotherLineWhileATurnRuns(t *testing.T) {
	client, server := net.Pipe()
	in, input := io.Pipe()
	t.Cleanup(func() { client.Close(); server.Close(); in.Close(); input.Close() })
	if err := server.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	finished := make(chan error, 1)
	go func() {
		finished <- run(ctx, client, in, io.Discard, &stderr, true)
	}()

	enc, reader := json.NewEncoder(server), bufio.NewReader(server)
	decode := func(message any) error {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return err
		}
		return json.Unmarshal(line, message)
	}
	startCLIChat(t, enc, decode)
	readPrompt := func(text string) ipc.ClientMessage {
		t.Helper()
		var prompt ipc.ClientMessage
		if err := decode(&prompt); err != nil || prompt.Type != "prompt" || prompt.Text != text {
			t.Fatalf("request = %+v, %v, want prompt %q", prompt, err, text)
		}
		return prompt
	}
	send := func(message ipc.ServerMessage) {
		t.Helper()
		message.ChatID = "a"
		if err := enc.Encode(message); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.WriteString(input, "first\n"); err != nil {
		t.Fatal(err)
	}
	first := readPrompt("first")
	send(ipc.ServerMessage{Type: "turn_accepted", RequestID: first.RequestID, TurnID: 1, MessageID: 1})
	send(ipc.ServerMessage{Type: "turn_started", TurnID: 1, Messages: []ipc.UserMessage{{ID: 1, Text: first.Text}}})

	if _, err := io.WriteString(input, "second\n"); err != nil {
		t.Fatal(err)
	}
	second := readPrompt("second")
	input.Close()
	send(ipc.ServerMessage{Type: "turn_accepted", RequestID: second.RequestID, TurnID: 2, MessageID: 1, Queued: true})
	send(ipc.ServerMessage{Type: "done", TurnID: 1})
	send(ipc.ServerMessage{Type: "turn_started", TurnID: 2, Messages: []ipc.UserMessage{{ID: 1, Text: second.Text}}})
	send(ipc.ServerMessage{Type: "done", TurnID: 2})
	select {
	case err := <-finished:
		if err != nil || !strings.Contains(stderr.String(), "[queued]") {
			t.Fatalf("stderr = %q, error = %v", stderr.String(), err)
		}
	case <-ctx.Done():
		t.Fatal("CLI did not exit after both turns")
	}
}

func TestInteractiveCLIHandlesApprovalDuringATurn(t *testing.T) {
	client, server := net.Pipe()
	in, input := io.Pipe()
	t.Cleanup(func() { client.Close(); server.Close(); in.Close(); input.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := server.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	finished := make(chan error, 1)
	go func() { finished <- run(ctx, client, in, &stdout, &stderr, true) }()
	enc, dec := json.NewEncoder(server), json.NewDecoder(server)
	read := func(kind string) ipc.ClientMessage {
		t.Helper()
		var req ipc.ClientMessage
		if err := dec.Decode(&req); err != nil || req.Type != kind {
			t.Fatalf("request = %+v, %v, want %s", req, err, kind)
		}
		return req
	}
	send := func(msg ipc.ServerMessage) {
		t.Helper()
		if err := enc.Encode(msg); err != nil {
			t.Fatal(err)
		}
	}
	hello := read("chat_list")
	send(ipc.ServerMessage{Type: "chat_list", RequestID: hello.RequestID, DefaultChatID: "a", ApprovalsEnabled: true,
		Chats: []ipc.ChatSummary{{ID: "a", Title: "General"}}})
	subscription := read("approvals_list")
	open := read("chat_open")
	send(ipc.ServerMessage{Type: "approvals_snapshot", RequestID: subscription.RequestID})
	send(ipc.ServerMessage{Type: "chat_opened", RequestID: open.RequestID, ChatID: "a", ActiveTurnID: 1})
	pending := ipc.ServerMessage{Type: "approvals_snapshot", Approvals: []tools.ApprovalRequest{{
		CallID: "pending-id", Tool: tools.ToolID{SourceID: "mcp:fixture", Name: "read_text_file"}, Args: `{"path":"example.md"}`,
	}}}
	send(pending)
	send(pending)
	if _, err := io.WriteString(input, "/allow pending-id\n"); err != nil {
		t.Fatal(err)
	}
	approval := read("approval_allow")
	if approval.CallID != "pending-id" {
		t.Fatalf("approval request = %+v", approval)
	}
	send(ipc.ServerMessage{Type: "approval_resolved", RequestID: approval.RequestID, CallID: approval.CallID})
	send(ipc.ServerMessage{Type: "done", ChatID: "a", TurnID: 1, Text: "finished"})
	input.Close()
	select {
	case err := <-finished:
		if err != nil || strings.Count(stderr.String(), "read_text_file") != 1 ||
			!strings.Contains(stderr.String(), "example.md") || !strings.Contains(stdout.String(), "finished") {
			t.Fatalf("stdout = %q, stderr = %q, err = %v", stdout.String(), stderr.String(), err)
		}
	case <-ctx.Done():
		t.Fatal("CLI did not exit after the confirmed turn")
	}
}
