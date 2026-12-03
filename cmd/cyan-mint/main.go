package main

import (
	"context"
	"flag"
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
	demoDir := flag.String("dispatcher-demo", "", "run the dispatcher demo in this data directory")
	approvals := flag.Bool("dispatcher-approvals", false, "wait for approval on the dispatcher demo")
	demoTimeout := flag.Duration("dispatcher-turn-timeout", 80*time.Second, "active turn budget for the dispatcher demo")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *demoDir != "" {
		if err := runDispatcherDemo(ctx, *demoDir, *approvals, *demoTimeout); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *approvals {
		log.Fatal("-dispatcher-approvals requires -dispatcher-demo")
	}
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	m := openai.New(cfg.OpenAI())
	chats := core.NewChats(agent.New(m, agent.Timeout(3*time.Minute)), "do what you think ypu should to do.")
	const localCLI = false
	if localCLI {
		if err := runLocalCLI(context.Background(), chats, os.Stdin, os.Stdout, os.Stderr); err != nil {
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
	log.Printf("listening on %s", path)
	if err := ipc.Serve(ctx, listener, chats, nil); err != nil {
		log.Fatal(err)
	}
}
