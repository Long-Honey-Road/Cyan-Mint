package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
)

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
		finished <- run(ctx, client, io.NopCloser(strings.NewReader("question\nnext\n")), &stdout, &stderr)
	}()

	enc, dec := json.NewEncoder(server), json.NewDecoder(server)
	if err := enc.Encode(ipc.ServerMessage{Type: "history"}); err != nil {
		t.Fatal(err)
	}
	for _, question := range []string{"question", "next"} {
		var request ipc.ClientMessage
		if err := dec.Decode(&request); err != nil || request.Type != "prompt" || request.Text != question {
			t.Fatalf("request = %+v, err = %v, want prompt %q", request, err, question)
		}
		for _, msg := range []ipc.ServerMessage{
			{Type: "turn_started", Text: request.Text},
			{Type: "reasoning_delta", Text: "thinking"},
			{Type: "answer_delta", Text: "the answer"},
			{Type: "done", Text: "the answer"},
		} {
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
	go func() { finished <- run(ctx, client, in, output, io.Discard) }()
	shown := make(chan string, 1)
	go func() {
		buf := make([]byte, len("user: earlier\n> \nuser: remote\nshared answer\n> "))
		n, _ := io.ReadFull(out, buf)
		shown <- string(buf[:n])
	}()

	enc := json.NewEncoder(server)
	for _, msg := range []ipc.ServerMessage{
		{Type: "history", Messages: []ipc.Message{{Role: "user", Content: "earlier"}}},
		{Type: "turn_started", Text: "remote"},
		{Type: "answer_delta", Text: "shared answer"},
		{Type: "done", Text: "shared answer"},
	} {
		if err := enc.Encode(msg); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case got := <-shown:
		if got != "user: earlier\n> \nuser: remote\nshared answer\n> " {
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
