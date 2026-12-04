package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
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
	path := flag.String("socket", "", "Unix socket path")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: butler-cli [-socket PATH] [tools COMMAND]")
		flag.PrintDefaults()
		fmt.Fprintln(flag.CommandLine.Output(), "In chat, type /help for commands.")
		fmt.Fprintln(flag.CommandLine.Output(), toolUsage)
	}
	flag.Parse()
	if flag.NArg() == 2 && flag.Arg(0) == "tools" && (flag.Arg(1) == "help" || flag.Arg(1) == "-h" || flag.Arg(1) == "--help") {
		fmt.Println(toolUsage)
		return
	}
	if *path == "" {
		var err error
		*path, err = ipc.SocketPath()
		if err != nil {
			log.Fatal(err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", *path)
	if err != nil {
		log.Fatalf("connect to %s: %v (start cyan-mint first)", *path, err)
	}
	defer conn.Close()
	if flag.NArg() > 0 {
		if flag.Arg(0) != "tools" {
			log.Fatalf("unknown command: %s", flag.Arg(0))
		}
		if err := runTools(ctx, conn, flag.Args()[1:], os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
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

	client := terminalChat{
		enc: json.NewEncoder(conn), stdout: stdout, stderr: stderr,
		interactive: interactive, ctx: ctx, toolAddress: conn.RemoteAddr(),
	}
	if err := client.request(ipc.ClientMessage{Type: "chat_list"}); err != nil {
		return err
	}

	for {
		ready := client.id != "" && client.control == ""
		if ready && !client.responding() {
			if lines == nil {
				return nil
			}
			if !client.promptVisible {
				fmt.Fprint(stdout, "> ")
				client.promptVisible = true
			}
		}

		var nextLine <-chan input
		if ready && client.pending == "" && (interactive || !client.responding()) {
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
			if interactive && strings.TrimSpace(line.text) == "/quit" {
				return nil
			}
			client.promptVisible = false
			text, err := client.command(line.text)
			if err != nil {
				return err
			}
			if text != "" {
				if err := client.sendPrompt(text); err != nil {
					return err
				}
			}
		case result := <-client.toolCall:
			client.printToolResult(result)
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
