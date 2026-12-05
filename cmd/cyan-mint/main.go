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
)

func main() {
	if serveCodeModeWorker(os.Args[1:]) {
		return
	}
	codeMode := flag.Bool("code-mode", false, "enable Code Mode for chat models")
	demoDir := flag.String("dispatcher-demo", "", "run the dispatcher demo in this data directory")
	approvals := flag.Bool("dispatcher-approvals", false, "wait for approval on the dispatcher demo")
	demoTimeout := flag.Duration("dispatcher-turn-timeout", 80*time.Second, "active turn budget for the dispatcher demo")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *demoDir != "" {
		if err := runDispatcherDemo(ctx, *demoDir, *approvals, *demoTimeout, *codeMode); err != nil {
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

	cfg.CodeMode = *codeMode
	if err := runDaemon(ctx, cfg); err != nil {
		log.Fatal(err)
	}
}
