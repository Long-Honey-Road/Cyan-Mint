//go:build !loom_dispatcher

package main

import (
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model/fake"
)

func newDemoAgent(_ *tools.Dispatcher) *agent.Agent {
	return agent.New(fake.NewEcho("Use butler-cli tools or the local MCP socket to try the dispatcher."))
}
