package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model/fake"
	"github.com/Long-Honey-Road/Go-loom/tool"
)

func runDispatcherDemo(ctx context.Context, dir string) error {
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
	dispatcher, err := tools.NewDispatcher(policy, journal, registrations...)
	if err != nil {
		return err
	}
	chats := core.NewChats(agent.New(fake.NewEcho("Use butler-cli tools to try the dispatcher.")), "")
	log.Printf("dispatcher demo listening on %s", path)
	return ipc.Serve(ctx, listener, chats, dispatcher)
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
