package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/toolmcp"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/tool"
	"golang.org/x/sync/errgroup"
)

func runDispatcherDemo(ctx context.Context, dir string, approvals bool, turnTimeout time.Duration) error {
	if turnTimeout <= 0 {
		return errors.New("dispatcher turn timeout must be positive")
	}
	path := filepath.Join(dir, "ui.sock")
	listener, err := ipc.Listen(path)
	if err != nil {
		return err
	}
	defer listener.Close()

	file, err := os.Open(filepath.Join(dir, "policy.toml"))
	if err != nil {
		return err
	}
	policy, err := tools.ParsePolicy(file)
	_ = file.Close()
	if err != nil {
		return err
	}
	journal, err := tools.OpenJournal(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		return err
	}
	defer journal.Close()

	var registrations []tools.Registration
	for _, name := range []string{"stage", "prod", "retired"} {
		registrations = append(registrations, demoTools("local:"+name, filepath.Join(dir, name+".mode"))...)
	}
	connections, err := loadDemoMCP(dir)
	if err != nil {
		return err
	}
	for _, cfg := range connections {
		external, closeSession, err := toolmcp.Connect(ctx, dir, cfg)
		if err != nil {
			return err
		}
		defer closeSession()
		registrations = append(registrations, external...)
	}
	dispatcher, err := tools.NewDispatcher(policy, journal, registrations...)
	if err != nil {
		return err
	}
	if approvals {
		dispatcher = dispatcher.WithApprovals(2 * time.Minute)
	}
	group, ctx := errgroup.WithContext(ctx)
	if handler := demoMCPHandler(dispatcher); handler != nil {
		mcpPath := filepath.Join(dir, "mcp.sock")
		if err := serveDemoMCP(ctx, group, mcpPath, handler); err != nil {
			return err
		}
		log.Printf("dispatcher demo MCP listening on %s", mcpPath)
	}
	chats := core.NewChats(newDemoAgent(dispatcher, agent.Timeout(turnTimeout)), "")
	group.Go(func() error {
		return ipc.Serve(ctx, listener, chats, dispatcher)
	})
	log.Printf("dispatcher demo listening on %s", path)
	return group.Wait()
}

func serveDemoMCP(ctx context.Context, group *errgroup.Group, path string, handler http.Handler) error {
	listener, err := ipc.Listen(path)
	if err != nil {
		return err
	}
	mcpServer := http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	group.Go(func() error {
		err := mcpServer.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	})
	group.Go(func() error {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := mcpServer.Shutdown(shutdown); err != nil {
			return errors.Join(err, mcpServer.Close())
		}
		return nil
	})
	return nil
}

func loadDemoMCP(dir string) ([]toolmcp.Config, error) {
	file, err := os.Open(filepath.Join(dir, "mcp.toml"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return toolmcp.LoadConfig(file)
}

type demoMode struct {
	Mode string `json:"mode"`
}

func demoTools(source, path string) []tools.Registration {
	status := tool.MustDefine("status", "Read the demo service mode", func(context.Context, struct{}) (demoMode, error) {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return demoMode{Mode: "off"}, nil
		}
		return demoMode{Mode: strings.TrimSpace(string(data))}, err
	})
	setMode := tool.MustDefine("set_mode", "Set the demo service mode", func(_ context.Context, in demoMode) (demoMode, error) {
		if in.Mode != "on" && in.Mode != "off" {
			return demoMode{}, fmt.Errorf("%w: mode must be on or off", tool.ErrInvalidArgs)
		}
		return in, storeDemoMode(path, in.Mode)
	})
	set := tool.MustSet(status, setMode)
	var registrations []tools.Registration
	for _, def := range set.Defs(context.Background(), nil) {
		registrations = append(registrations, tools.Registration{
			ID: tools.ToolID{SourceID: source, Name: def.Name}, Description: def.Description,
			Parameters: def.Parameters,
			Call: func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
				return set.Call(ctx, nil, def.Name, args)
			},
		})
	}
	return registrations
}

func storeDemoMode(path, mode string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".mode-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.WriteString(mode + "\n")
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
