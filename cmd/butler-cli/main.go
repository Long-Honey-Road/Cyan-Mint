package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
)

func main() {
	path, err := ipc.SocketPath()
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		log.Fatalf("connect to %s: %v (start cyan-mint first)", path, err)
	}
	if err := run(ctx, conn, os.Stdin, os.Stdout, os.Stderr); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, conn net.Conn, stdin io.ReadCloser, stdout, stderr io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() {
		conn.Close()
		stdin.Close()
	})
	defer func() {
		if stop() {
			conn.Close()
			stdin.Close()
		}
		cancel()
	}()

	type input struct {
		text string
		err  error
	}
	lines := make(chan input)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdin)
		for scanner.Scan() {
			select {
			case lines <- input{text: scanner.Text()}:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case lines <- input{err: err}:
			case <-ctx.Done():
			}
		}
	}()

	type update struct {
		message ipc.ServerMessage
		err     error
	}
	updates := make(chan update)
	go func() {
		dec := json.NewDecoder(conn)
		for {
			var msg ipc.ServerMessage
			err := dec.Decode(&msg)
			select {
			case updates <- update{message: msg, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	enc := json.NewEncoder(conn)
	var ready, active, promptVisible, answerStreamed bool
	var submitted string
	for {
		var nextLine <-chan input
		if ready && !active && submitted == "" {
			nextLine = lines
			if !promptVisible {
				fmt.Fprint(stdout, "> ")
				promptVisible = true
			}
		}

		select {
		case <-ctx.Done():
			return nil
		case line, ok := <-nextLine:
			if !ok {
				return nil
			}
			if line.err != nil {
				return line.err
			}
			promptVisible = false
			if strings.TrimSpace(line.text) == "" {
				continue
			}
			if err := enc.Encode(ipc.ClientMessage{Type: "prompt", Text: line.text}); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("send prompt: %w", err)
			}
			submitted = line.text
		case event := <-updates:
			if event.err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("read from cyan-mint: %w", event.err)
			}
			msg := event.message
			switch msg.Type {
			case "history":
				for _, item := range msg.Messages {
					fmt.Fprintf(stdout, "%s: %s\n", item.Role, item.Content)
				}
				ready = true
			case "turn_started":
				if promptVisible {
					fmt.Fprintln(stdout)
					promptVisible = false
				}
				if msg.Text == submitted {
					submitted = ""
				} else {
					fmt.Fprintf(stdout, "user: %s\n", msg.Text)
				}
				active, answerStreamed = true, false
			case "reasoning_delta":
				fmt.Fprint(stdout, "\033[33m"+msg.Text+"\033[0m")
			case "answer_delta":
				fmt.Fprint(stdout, msg.Text)
				answerStreamed = true
			case "waiting":
				fmt.Fprintln(stderr, "[waiting for model]")
			case "reset":
				fmt.Fprintln(stdout, "\n[discarded draft]")
				answerStreamed = false
			case "tool_call":
				fmt.Fprintf(stderr, "\n[tool call] %+v\n", msg.ToolCall)
			case "tool_event":
				fmt.Fprintf(stderr, "\n[tool event] %+v\n", msg.Tool)
			case "done":
				if !answerStreamed {
					fmt.Fprint(stdout, msg.Text)
				}
				fmt.Fprintln(stdout)
				active = false
			case "error":
				fmt.Fprintln(stdout)
				fmt.Fprintln(stderr, "error:", msg.Text)
				active = false
			case "rejected":
				fmt.Fprintln(stderr, "rejected:", msg.Text)
				submitted = ""
			}
		}
	}
}
