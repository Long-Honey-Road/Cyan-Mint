//go:build !loom_dispatcher

package main

import (
	"net/http"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model/fake"
)

func newDemoAgent(_ *tools.Dispatcher, opts ...agent.Option) *agent.Agent {
	return agent.New(fake.NewEcho("Use butler-cli tools to try the dispatcher."), opts...)
}

func demoMCPHandler(*tools.Dispatcher) http.Handler { return nil }
