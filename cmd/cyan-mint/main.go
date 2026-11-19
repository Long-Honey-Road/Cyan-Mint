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
	si := agent.New(m, agent.Timeout(10*time.Minute))

	in := bufio.NewScanner(os.Stdin)
	for fmt.Print("> "); in.Scan(); fmt.Print("> ") {
		_, err := si.Run(context.Background(), agent.Turn{
			System:   "do what ypu think ypu should to do.",
			Messages: []model.Message{{Role: model.RoleUser, Content: in.Text()}},
			Stream:   agent.Stream{Delta: func(d string) { fmt.Print(d) }},
		})
		fmt.Println()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			continue
		}
	}
}
