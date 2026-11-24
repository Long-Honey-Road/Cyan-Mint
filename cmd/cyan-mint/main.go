package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/config"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model/openai"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	m := openai.New(cfg.OpenAI())
	session := &core.Session{
		Agent:  agent.New(m, agent.Timeout(3*time.Minute)),
		System: "do what you think ypu should to do.",
	}
	if err := runLocalCLI(context.Background(), session, os.Stdin, os.Stdout, os.Stderr); err != nil {
		log.Fatal(err)
	}
}
