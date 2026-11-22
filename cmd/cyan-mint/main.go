package main

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/config"
	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model"
	"github.com/Long-Honey-Road/Go-loom/model/openai"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	m := openai.New(cfg.OpenAI())
	// Systems Integrator agent
	si := agent.New(m, agent.Timeout(3*time.Minute))

	var ctx []model.Message
	in := bufio.NewScanner(os.Stdin)
	for fmt.Print("> "); in.Scan(); fmt.Print("> ") {
		messages := append(ctx, model.Message{
			Role:    model.RoleUser,
			Content: in.Text(),
		})

		res, err := si.Run(context.Background(), agent.Turn{
			System:   "do what you think ypu should to do.",
			Messages: messages,
			Stream: agent.Stream{
				OnAnswer:    func(d string) { fmt.Print(d) },
				OnReasoning: func(d string) { fmt.Print("\033[33m" + d + "\033[0m") },
			},
		})

		fmt.Println()

		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			continue
		}

		ctx = append(messages, model.Message{
			Role:    model.RoleAssistant,
			Content: res.Text,
		})
	}
}
