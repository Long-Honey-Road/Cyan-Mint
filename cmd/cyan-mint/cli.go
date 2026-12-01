package main

import (
	"bufio"
	"context"
	"fmt"
	"io"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
)

func runLocalCLI(ctx context.Context, chats *core.Chats, stdin io.Reader, stdout, stderr io.Writer) error {
	id := chats.DefaultID()
	_, sub, err := chats.Open(id)
	if err != nil {
		return err
	}
	defer sub.Close()

	in := bufio.NewScanner(stdin)
	for fmt.Fprint(stdout, "> "); in.Scan(); fmt.Fprint(stdout, "> ") {
		if _, err := chats.SubmitTurn(ctx, id, in.Text()); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			continue
		}
		if err := printLocalTurn(ctx, sub, stdout, stderr); err != nil {
			return err
		}
	}
	return in.Err()
}

func printLocalTurn(ctx context.Context, sub *core.Subscription, stdout, stderr io.Writer) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-sub.Done():
			return fmt.Errorf("chat subscription closed")
		case event := <-sub.Events():
			switch event.Kind {
			case core.AnswerDelta:
				fmt.Fprint(stdout, event.Text)
			case core.ReasoningDelta:
				fmt.Fprint(stdout, "\033[33m"+event.Text+"\033[0m")
			case core.TurnDone:
				fmt.Fprintln(stdout)
				return nil
			case core.TurnError:
				fmt.Fprintln(stdout)
				fmt.Fprintln(stderr, "error: couldn't generate a response")
				return nil
			}
		}
	}
}
