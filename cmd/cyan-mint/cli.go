package main

import (
	"bufio"
	"context"
	"fmt"
	"io"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
)

func runLocalCLI(ctx context.Context, session *core.Session, stdin io.Reader, stdout, stderr io.Writer) error {
	printEvent := func(event core.Event) {
		switch event.Kind {
		case core.AnswerDelta:
			fmt.Fprint(stdout, event.Text)
		case core.ReasoningDelta:
			fmt.Fprint(stdout, "\033[33m"+event.Text+"\033[0m")
		}
	}

	in := bufio.NewScanner(stdin)
	for fmt.Fprint(stdout, "> "); in.Scan(); fmt.Fprint(stdout, "> ") {
		_, err := session.Run(ctx, in.Text(), printEvent)
		fmt.Fprintln(stdout)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
		}
	}
	return in.Err()
}
