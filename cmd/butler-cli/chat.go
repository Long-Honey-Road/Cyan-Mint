package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
)

const chatHelp = `Chat
  /chats                           List chats and mark the current one
  /open <number-or-id>             Open a chat
  /new [title]                     Create and open a chat
  /older                           Show earlier messages
  /quit                            Exit the terminal chat
Tools
  /tools                           List tools and their permissions
  /tool explain <source> <name>    Explain a permission
  /tool call <source> <name> [JSON] Call a tool directly
  /approvals                       List pending tool approvals
  /allow <call-id>                  Allow a call once
  /deny <call-id>                   Decline a call
`

type terminalChat struct {
	enc                     *json.Encoder
	stdout, stderr          io.Writer
	serial                  uint64
	id                      core.ChatID
	before, active          core.TurnID
	ownMessages             map[core.TurnID]map[uint64]bool
	pending, control        string
	promptVisible, streamed bool
	interactive, reasoning  bool
	chats                   []ipc.ChatSummary
	approvals               map[string]bool
	ctx                     context.Context
	toolAddress             net.Addr
	toolCall                <-chan toolResult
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
	if c.interactive {
		switch command {
		case "/help":
			fmt.Fprint(c.stdout, chatHelp)
			return "", nil
		case "/tools", "/tool", "/approvals", "/allow", "/deny":
			return "", c.toolCommand(command, arg)
		}
	}
	switch command {
	case "/chats":
		return "", c.request(ipc.ClientMessage{Type: "chat_list"})
	case "/new":
		return "", c.request(ipc.ClientMessage{Type: "chat_create", Title: arg})
	case "/open":
		if arg == "" {
			fmt.Fprintln(c.stderr, "Usage: /open <number-or-id>")
			return "", nil
		}
		if number, err := strconv.Atoi(arg); c.interactive && err == nil {
			if number < 1 || number > len(c.chats) {
				fmt.Fprintln(c.stderr, "Use /chats to see chat numbers.")
				return "", nil
			}
			arg = string(c.chats[number-1].ID)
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
			c.chats = msg.Chats
			if c.id == "" {
				if msg.DefaultChatID == "" {
					return fmt.Errorf("cyan-mint did not send a default chat")
				}
				if c.interactive && msg.ApprovalsEnabled {
					if _, err := c.send(ipc.ClientMessage{Type: "approvals_list"}); err != nil {
						return err
					}
				}
				return c.request(ipc.ClientMessage{Type: "chat_open", ChatID: msg.DefaultChatID})
			}
			for i, chat := range c.chats {
				if c.interactive {
					marker := " "
					if chat.ID == c.id {
						marker = "*"
					}
					fmt.Fprintf(c.stdout, "%s %d  %s  (%s)\n", marker, i+1, chat.Title, chat.ID)
				} else {
					fmt.Fprintf(c.stdout, "%s\t%s\n", chat.ID, chat.Title)
				}
			}
		case "chat_created":
			if msg.Chat != nil {
				c.chats = append(c.chats, *msg.Chat)
			}
			return c.request(ipc.ClientMessage{Type: "chat_open", ChatID: msg.ChatID})
		case "chat_opened":
			first := c.id == ""
			c.id = msg.ChatID
			c.active, c.ownMessages = msg.ActiveTurnID, nil
			c.pending = ""
			c.streamed = false
			c.endReasoning()
			if c.interactive {
				if i := slices.IndexFunc(c.chats, func(chat ipc.ChatSummary) bool { return chat.ID == c.id }); i >= 0 {
					fmt.Fprintf(c.stdout, "Chat: %s\n", c.chats[i].Title)
				}
				if first {
					fmt.Fprintln(c.stdout, "Type /help for commands.")
				}
			}
			c.printHistory(msg)
		case "chat_history":
			c.printHistory(msg)
		case "approvals_snapshot":
			c.showApprovals(msg.Approvals, true)
		case "approval_resolved":
			fmt.Fprintf(c.stdout, "Decision recorded for %s.\n", msg.CallID)
		case "tools_list":
			if len(msg.Tools) == 0 {
				fmt.Fprintln(c.stdout, "No tools registered.")
			}
			for _, access := range msg.Tools {
				fmt.Fprintf(c.stdout, "%-5s  %s / %s\n", access.Decision, access.Tool.SourceID, access.Tool.Name)
			}
		case "tool_explain":
			if a := msg.Access; a != nil {
				fmt.Fprintf(c.stdout, "%s / %s  %s (%s)\n", a.Tool.SourceID, a.Tool.Name, a.Decision, a.Rule)
				if a.Description != "" {
					fmt.Fprintf(c.stdout, "%q\n", a.Description)
				}
			}
		case "rejected":
			if c.id == "" {
				return fmt.Errorf("open chat: %s", msg.Text)
			}
			fmt.Fprintln(c.stderr, "rejected:", msg.Text)
		}
		return nil
	}
	if c.interactive && msg.Type == "approvals_snapshot" {
		c.showApprovals(msg.Approvals, false)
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
		if c.interactive && !c.reasoning {
			fmt.Fprint(c.stdout, "\nReasoning: ")
			c.reasoning = true
		}
		fmt.Fprint(c.stdout, "\033[33m"+msg.Text+"\033[0m")
	case "answer_delta":
		c.endReasoning()
		if c.interactive && !c.streamed {
			fmt.Fprint(c.stdout, "assistant: ")
		}
		fmt.Fprint(c.stdout, msg.Text)
		c.streamed = true
	case "waiting":
		fmt.Fprintln(c.stderr, "[waiting for model]")
	case "reset":
		c.endReasoning()
		fmt.Fprintln(c.stdout, "\n[discarded draft]")
		c.streamed = false
	case "tool_call":
		c.endReasoning()
		if !c.interactive {
			fmt.Fprintf(c.stderr, "\n[tool call] %+v\n", msg.ToolCall)
			break
		}
		if call := msg.ToolCall; call != nil {
			fmt.Fprintf(c.stderr, "\n[tool call] %s %s\n", call.Name, call.Arguments)
		}
	case "tool_event":
		c.endReasoning()
		if !c.interactive {
			fmt.Fprintf(c.stderr, "\n[tool event] %+v\n", msg.Tool)
			break
		}
		if event := msg.Tool; event != nil {
			fmt.Fprintf(c.stderr, "\n[tool event] %s: %s", event.Tool, event.Type)
			if data, err := json.Marshal(event.Data); event.Data != nil && err == nil {
				fmt.Fprintf(c.stderr, " %s", data)
			}
			fmt.Fprintln(c.stderr)
		}
	case "done", "error":
		c.endReasoning()
		if msg.Type == "done" && !c.streamed {
			if c.interactive {
				fmt.Fprint(c.stdout, "assistant: ")
			}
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

func (c *terminalChat) endReasoning() {
	if c.reasoning {
		fmt.Fprintln(c.stdout)
		c.reasoning = false
	}
}
