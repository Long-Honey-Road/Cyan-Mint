package ipc

import (
	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Go-loom/model"
	"github.com/Long-Honey-Road/Go-loom/tool"
)

type ClientMessage struct {
	Type         string      `json:"type"`
	RequestID    string      `json:"request_id,omitempty"`
	ChatID       core.ChatID `json:"chat_id,omitempty"`
	Title        string      `json:"title,omitempty"`
	Text         string      `json:"text,omitempty"`
	BeforeTurnID core.TurnID `json:"before_turn_id,omitempty"`
	Limit        int         `json:"limit,omitempty"`
}

type ChatSummary struct {
	ID    core.ChatID `json:"id"`
	Title string      `json:"title"`
}

type CompletedTurn struct {
	ID     core.TurnID `json:"id"`
	Prompt string      `json:"prompt"`
	Answer string      `json:"answer"`
}

type ServerMessage struct {
	Type          string          `json:"type"`
	RequestID     string          `json:"request_id,omitempty"`
	ChatID        core.ChatID     `json:"chat_id,omitempty"`
	TurnID        core.TurnID     `json:"turn_id,omitempty"`
	DefaultChatID core.ChatID     `json:"default_chat_id,omitempty"`
	ActiveTurnID  core.TurnID     `json:"active_turn_id,omitempty"`
	Chat          *ChatSummary    `json:"chat,omitempty"`
	Chats         []ChatSummary   `json:"chats,omitempty"`
	Turns         []CompletedTurn `json:"turns,omitempty"`
	BeforeTurnID  core.TurnID     `json:"before_turn_id,omitempty"`
	Code          string          `json:"code,omitempty"`
	Text          string          `json:"text,omitempty"`
	ToolCall      *model.ToolCall `json:"tool_call,omitempty"`
	Tool          *tool.Event     `json:"tool,omitempty"`
}

func historyMessage(kind string, req ClientMessage, page core.HistoryPage) ServerMessage {
	msg := ServerMessage{Type: kind, ChatID: req.ChatID, RequestID: req.RequestID, BeforeTurnID: page.Before}
	for _, turn := range page.Turns {
		msg.Turns = append(msg.Turns, CompletedTurn(turn))
	}
	return msg
}

func eventMessage(event core.ChatEvent) ServerMessage {
	return ServerMessage{
		Type: string(event.Kind), ChatID: event.ChatID, TurnID: event.TurnID,
		Text: event.Text, ToolCall: event.ToolCall, Tool: event.Tool,
	}
}
