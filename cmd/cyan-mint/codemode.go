package main

import (
	"context"
	"log"
	"os"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/codemode"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/codemode/quickjs"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
)

func serveCodeModeWorker(args []string) bool {
	if len(args) != 1 || args[0] != codemode.WorkerArgument {
		return false
	}
	if err := codemode.RunWorker(context.Background(), os.Stdin, os.Stdout, quickjs.Evaluate); err != nil {
		log.Fatal(err)
	}
	return true
}

func enableCodeMode(d *tools.Dispatcher) (*tools.Dispatcher, error) {
	program, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return d.WithCodeMode(program)
}
