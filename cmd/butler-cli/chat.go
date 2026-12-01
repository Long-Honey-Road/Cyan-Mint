package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
)

type terminalChat struct {
	enc                     *json.Encoder
	stdout, stderr          io.Writer
	serial                  uint64
	id                      core.ChatID
	before, active          core.TurnID
	ownMessages             map[core.TurnID]map[uint64]bool
	pending, control        string
	promptVisible, streamed bool
}

func (c *terminalChat) responding() bool {
	return c.active != 0 || len(c.ownMessages) != 0 || c.pending != ""
}

func (c *terminalChat) send(req ipc.ClientMessage) (string, error) {
	c.serial++
	req.RequestID = strconv.FormatUint(c.serial, 10)
	if err := c.enc.Encode(req); err != nil {
		return "", fmt.Errorf("send %s: %w", req.Type, err)
	}
	return req.RequestID, nil
}

func (c *terminalChat) request(req ipc.ClientMessage) error {
	id, err := c.send(req)
	c.control = id
	return err
}

func (c *terminalChat) sendPrompt(text string) error {
	id, err := c.send(ipc.ClientMessage{Type: "prompt", ChatID: c.id, Text: text})
	c.pending = id
	return err
}

func (c *terminalChat) command(line string) (string, error) {
	command, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
	arg = strings.TrimSpace(arg)
	switch command {
	case "/chats":
		return "", c.request(ipc.ClientMessage{Type: "chat_list"})
	case "/new":
		return "", c.request(ipc.ClientMessage{Type: "chat_create", Title: arg})
	case "/open":
		if arg == "" {
			fmt.Fprintln(c.stderr, "usage: /open <chat-id>")
			return "", nil
		}
		return "", c.request(ipc.ClientMessage{Type: "chat_open", ChatID: core.ChatID(arg)})
	case "/older":
		if c.before == 0 {
			fmt.Fprintln(c.stdout, "No older turns.")
			return "", nil
		}
		return "", c.request(ipc.ClientMessage{Type: "chat_history", ChatID: c.id, BeforeTurnID: c.before})
	case "":
		return "", nil
	default:
		return line, nil
	}
}

func (c *terminalChat) printHistory(msg ipc.ServerMessage) {
	for _, turn := range msg.Turns {
		for _, message := range turn.Messages {
			fmt.Fprintf(c.stdout, "user: %s\n", message.Text)
		}
		if turn.Failure != "" {
			fmt.Fprintln(c.stdout, "assistant: couldn't generate a response")
		} else {
			fmt.Fprintf(c.stdout, "assistant: %s\n", turn.Answer)
		}
	}
	c.before = msg.BeforeTurnID
}

func (c *terminalChat) apply(msg ipc.ServerMessage) error {
	if msg.RequestID != "" && msg.RequestID == c.control {
		c.control = ""
		switch msg.Type {
		case "chat_list":
			if c.id == "" {
				if msg.DefaultChatID == "" {
					return fmt.Errorf("cyan-mint did not send a default chat")
				}
				return c.request(ipc.ClientMessage{Type: "chat_open", ChatID: msg.DefaultChatID})
			}
			for _, chat := range msg.Chats {
				fmt.Fprintf(c.stdout, "%s\t%s\n", chat.ID, chat.Title)
			}
		case "chat_created":
			return c.request(ipc.ClientMessage{Type: "chat_open", ChatID: msg.ChatID})
		case "chat_opened":
			c.id = msg.ChatID
			c.active, c.ownMessages = msg.ActiveTurnID, nil
			c.pending = ""
			c.streamed = false
			c.printHistory(msg)
		case "chat_history":
			c.printHistory(msg)
		case "rejected":
			if c.id == "" {
				return fmt.Errorf("open chat: %s", msg.Text)
			}
			fmt.Fprintln(c.stderr, "rejected:", msg.Text)
		}
		return nil
	}

	if msg.ChatID != c.id {
		return nil
	}
	switch msg.Type {
	case "turn_accepted":
		if c.pending != "" && msg.RequestID == c.pending {
			c.pending = ""
			if c.ownMessages == nil {
				c.ownMessages = make(map[core.TurnID]map[uint64]bool)
			}
			if c.ownMessages[msg.TurnID] == nil {
				c.ownMessages[msg.TurnID] = make(map[uint64]bool)
			}
			c.ownMessages[msg.TurnID][msg.MessageID] = true
			if msg.Queued {
				fmt.Fprintln(c.stderr, "[queued]")
			}
		}
		return nil
	case "rejected":
		if c.pending != "" && msg.RequestID == c.pending {
			c.pending = ""
			fmt.Fprintln(c.stderr, "rejected:", msg.Text)
		}
		return nil
	case "turn_started":
		if c.promptVisible {
			fmt.Fprintln(c.stdout)
			c.promptVisible = false
		}
		for _, message := range msg.Messages {
			if !c.ownMessages[msg.TurnID][message.ID] {
				fmt.Fprintf(c.stdout, "user: %s\n", message.Text)
			}
		}
		c.active, c.streamed = msg.TurnID, false
		return nil
	}
	if c.active == 0 || msg.TurnID != c.active {
		return nil
	}
	switch msg.Type {
	case "reasoning_delta":
		fmt.Fprint(c.stdout, "\033[33m"+msg.Text+"\033[0m")
	case "answer_delta":
		fmt.Fprint(c.stdout, msg.Text)
		c.streamed = true
	case "waiting":
		fmt.Fprintln(c.stderr, "[waiting for model]")
	case "reset":
		fmt.Fprintln(c.stdout, "\n[discarded draft]")
		c.streamed = false
	case "tool_call":
		fmt.Fprintf(c.stderr, "\n[tool call] %+v\n", msg.ToolCall)
	case "tool_event":
		fmt.Fprintf(c.stderr, "\n[tool event] %+v\n", msg.Tool)
	case "done", "error":
		if msg.Type == "done" && !c.streamed {
			fmt.Fprint(c.stdout, msg.Text)
		}
		fmt.Fprintln(c.stdout)
		if msg.Type == "error" {
			fmt.Fprintln(c.stderr, "error: couldn't generate a response")
		}
		c.active = 0
		delete(c.ownMessages, msg.TurnID)
	}
	return nil
}
