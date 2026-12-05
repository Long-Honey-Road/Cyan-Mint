package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/config"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/toolmcp"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model/openai"
	"golang.org/x/sync/errgroup"
)

const approvalTimeout = 2 * time.Minute
const systemPrompt = "do what you think ypu should to do."

func runDaemon(ctx context.Context, cfg config.Config) error {
	path := cfg.Socket
	if path == "" {
		var err error
		path, err = ipc.SocketPath()
		if err != nil {
			return err
		}
	}
	dir := cfg.Directory
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(home, ".config", "cyan-mint")
	}

	policy, err := configuredPolicy(dir)
	if err != nil {
		return err
	}
	if cfg.CodeMode && policy == nil {
		return errors.New("Code Mode requires a dispatcher policy")
	}
	uiListener, err := ipc.Listen(path)
	if err != nil {
		return err
	}
	defer uiListener.Close()

	var dispatcher *tools.Dispatcher
	var mcpListener *net.UnixListener
	if policy != nil {
		stateDir := filepath.Join(dir, "dispatcher")
		// Reserve the state directory before opening its audit log or connecting to MCP.
		mcpListener, err = ipc.Listen(filepath.Join(stateDir, "mcp.sock"))
		if err != nil {
			return err
		}
		defer mcpListener.Close()
		var closeDispatcher func()
		dispatcher, closeDispatcher, err = openDispatcher(ctx, dir, stateDir, policy)
		if err != nil {
			return err
		}
		defer closeDispatcher()
		dispatcher = dispatcher.WithApprovals(approvalTimeout)
		if cfg.CodeMode {
			dispatcher, err = enableCodeMode(dispatcher)
			if err != nil {
				return err
			}
		}
	}

	m := openai.New(cfg.OpenAI())
	chats := core.NewChats(newChatAgent(m, dispatcher, agent.Timeout(3*time.Minute)), systemPrompt)
	return serveDaemon(ctx, uiListener, mcpListener, chats, dispatcher)
}

func configuredPolicy(dir string) (*tools.Policy, error) {
	file := filepath.Join(dir, "policy.toml")
	policy, err := tools.LoadPolicyFile(file)
	if !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return nil, fmt.Errorf("load dispatcher policy %q: %w", file, err)
		}
		return policy, nil
	}
	if _, err := os.Lstat(filepath.Join(dir, "mcp.toml")); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("MCP configuration requires a policy at %q", file)
}

func openDispatcher(ctx context.Context, configDir, stateDir string, policy *tools.Policy,
	registrations ...tools.Registration) (*tools.Dispatcher, func(), error) {
	connections, err := loadMCPConfig(filepath.Join(configDir, "mcp.toml"))
	if err != nil {
		return nil, nil, err
	}
	journal, err := tools.OpenJournal(filepath.Join(stateDir, "audit.jsonl"))
	if err != nil {
		return nil, nil, err
	}
	closers := []func() error{journal.Close}
	cleanup := func() {
		for i := len(closers) - 1; i >= 0; i-- {
			if err := closers[i](); err != nil {
				log.Printf("close dispatcher resource: %v", err)
			}
		}
	}
	for _, cfg := range connections {
		external, closeSession, err := toolmcp.Connect(ctx, stateDir, cfg)
		if err != nil {
			if ctx.Err() == nil && errors.Is(err, toolmcp.ErrSourceUnavailable) {
				log.Printf("MCP source %q unavailable at startup; restart after the source is reachable", cfg.ID)
				continue
			}
			cleanup()
			return nil, nil, err
		}
		closers = append(closers, closeSession)
		registrations = append(registrations, external...)
	}
	dispatcher, err := tools.NewDispatcher(policy, journal, registrations...)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return dispatcher, cleanup, nil
}

func loadMCPConfig(path string) ([]toolmcp.Config, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	connections, err := toolmcp.LoadConfig(file)
	if err != nil {
		return nil, fmt.Errorf("load MCP configuration %q: %w", path, err)
	}
	return connections, nil
}

func serveDaemon(ctx context.Context, ui, mcp *net.UnixListener, chats *core.Chats, dispatcher *tools.Dispatcher) error {
	group, ctx := errgroup.WithContext(ctx)
	if mcp != nil {
		server := http.Server{
			Handler:           dispatcherMCPHandler(dispatcher),
			ReadHeaderTimeout: 5 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return ctx },
		}
		group.Go(func() error {
			err := server.Serve(mcp)
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		})
		group.Go(func() error {
			<-ctx.Done()
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := server.Shutdown(shutdown); err != nil {
				return errors.Join(err, server.Close())
			}
			return nil
		})
		log.Printf("dispatcher MCP listening on %s", mcp.Addr())
	}
	group.Go(func() error { return ipc.Serve(ctx, ui, chats, dispatcher) })
	log.Printf("listening on %s", ui.Addr())
	return group.Wait()
}
