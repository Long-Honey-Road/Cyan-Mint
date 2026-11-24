package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/config"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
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
	const localCLI = false
	if localCLI {
		if err := runLocalCLI(context.Background(), session, os.Stdin, os.Stdout, os.Stderr); err != nil {
			log.Fatal(err)
		}
		return
	}

	path, err := ipc.SocketPath()
	if err != nil {
		log.Fatal(err)
	}
	listener, err := ipc.Listen(path)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Printf("listening on %s", path)
	if err := ipc.Serve(ctx, listener, session); err != nil {
		log.Fatal(err)
	}
}
