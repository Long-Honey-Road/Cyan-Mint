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
	info, err := os.Stdin.Stat()
	interactive := err == nil && info.Mode()&os.ModeCharDevice != 0
	if err := run(ctx, conn, os.Stdin, os.Stdout, os.Stderr, interactive); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, conn net.Conn, stdin io.ReadCloser, stdout, stderr io.Writer, interactive bool) error {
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

	client := terminalChat{enc: json.NewEncoder(conn), stdout: stdout, stderr: stderr}
	if err := client.request(ipc.ClientMessage{Type: "chat_list"}); err != nil {
		return err
	}

	var waiting string
	for {
		ready := client.id != "" && client.control == ""
		if ready && !client.responding() {
			if waiting != "" {
				if err := client.sendPrompt(waiting); err != nil {
					return err
				}
				waiting = ""
			} else if lines == nil {
				return nil
			} else if !client.promptVisible {
				fmt.Fprint(stdout, "> ")
				client.promptVisible = true
			}
		}

		var nextLine <-chan input
		if ready && waiting == "" && (interactive || !client.responding()) {
			nextLine = lines
		}
		select {
		case <-ctx.Done():
			return nil
		case line, ok := <-nextLine:
			if !ok {
				lines = nil
				continue
			}
			if line.err != nil {
				return line.err
			}
			client.promptVisible = false
			text, err := client.command(line.text)
			if err != nil {
				return err
			}
			waiting = text
		case event := <-updates:
			if event.err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("read from cyan-mint: %w", event.err)
			}
			if err := client.apply(event.message); err != nil {
				return err
			}
		}
	}
}
