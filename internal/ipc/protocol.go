package ipc

import (
	"github.com/Long-Honey-Road/Go-loom/model"
	"github.com/Long-Honey-Road/Go-loom/tool"
)

type ClientMessage struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type Message struct {
	Role    model.Role `json:"role"`
	Content string     `json:"content"`
}

type ServerMessage struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	Messages []Message       `json:"messages,omitempty"`
	ToolCall *model.ToolCall `json:"tool_call,omitempty"`
	Tool     *tool.Event     `json:"tool,omitempty"`
}
