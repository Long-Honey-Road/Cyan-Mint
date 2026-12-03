//go:build !loom_dispatcher

package core

import (
	"context"

	"github.com/Long-Honey-Road/Go-loom/agent"
)

func setYield(*agent.Turn, func(context.Context, func(context.Context) error) error) {}
