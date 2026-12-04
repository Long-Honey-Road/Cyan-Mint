package ipc

import (
	"encoding/json"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/Long-Honey-Road/Go-loom/model"
	"github.com/Long-Honey-Road/Go-loom/tool"
)

type ClientMessage struct {
	Type           string             `json:"type"`
	RequestID      string             `json:"request_id,omitempty"`
	CallID         string             `json:"call_id,omitempty"`
	ChatID         core.ChatID        `json:"chat_id,omitempty"`
	Title          string             `json:"title,omitempty"`
	Text           string             `json:"text,omitempty"`
	BeforeTurnID   core.TurnID        `json:"before_turn_id,omitempty"`
	Limit          int                `json:"limit,omitempty"`
	ToolID         *tools.ToolID      `json:"tool_id,omitempty"`
	Args           json.RawMessage    `json:"args,omitempty"`
	PolicyRevision string             `json:"policy_revision,omitempty"`
	PolicyEdits    *tools.PolicyEdits `json:"policy_edits,omitempty"`
}

type ChatSummary struct {
	ID    core.ChatID `json:"id"`
	Title string      `json:"title"`
}

type UserMessage struct {
	ID         uint64    `json:"id"`
	Text       string    `json:"text"`
	AcceptedAt time.Time `json:"accepted_at"`
}

type TurnMessages struct {
	ID       core.TurnID   `json:"id"`
	Messages []UserMessage `json:"messages"`
}

type CompletedTurn struct {
	TurnMessages
	Answer  string `json:"answer,omitempty"`
	Failure string `json:"failure,omitempty"`
}

type ServerMessage struct {
	Type             string                  `json:"type"`
	RequestID        string                  `json:"request_id,omitempty"`
	ChatID           core.ChatID             `json:"chat_id,omitempty"`
	TurnID           core.TurnID             `json:"turn_id,omitempty"`
	MessageID        uint64                  `json:"message_id,omitempty"`
	Queued           bool                    `json:"queued,omitempty"`
	QueuedTurn       *TurnMessages           `json:"queued_turn,omitempty"`
	Messages         []UserMessage           `json:"messages,omitempty"`
	DefaultChatID    core.ChatID             `json:"default_chat_id,omitempty"`
	ActiveTurnID     core.TurnID             `json:"active_turn_id,omitempty"`
	Chat             *ChatSummary            `json:"chat,omitempty"`
	Chats            []ChatSummary           `json:"chats,omitempty"`
	Turns            []CompletedTurn         `json:"turns,omitempty"`
	BeforeTurnID     core.TurnID             `json:"before_turn_id,omitempty"`
	Code             string                  `json:"code,omitempty"`
	Text             string                  `json:"text,omitempty"`
	ToolCall         *model.ToolCall         `json:"tool_call,omitempty"`
	Tool             *tool.Event             `json:"tool,omitempty"`
	Tools            []tools.Access          `json:"tools,omitempty"`
	Groups           []tools.PolicyGroup     `json:"groups,omitempty"`
	PolicyRevision   string                  `json:"policy_revision,omitempty"`
	Impact           []tools.PolicyImpact    `json:"impact,omitempty"`
	Access           *tools.Access           `json:"access,omitempty"`
	Outcome          *tools.Outcome          `json:"outcome,omitempty"`
	CallID           string                  `json:"call_id,omitempty"`
	ApprovalsEnabled bool                    `json:"approvals_enabled,omitempty"`
	Approvals        []tools.ApprovalRequest `json:"approvals,omitempty"`
}

func historyMessage(kind string, req ClientMessage, page core.HistoryPage) ServerMessage {
	msg := ServerMessage{Type: kind, ChatID: req.ChatID, RequestID: req.RequestID, BeforeTurnID: page.Before}
	for _, turn := range page.Turns {
		msg.Turns = append(msg.Turns, CompletedTurn{
			TurnMessages: TurnMessages{ID: turn.ID, Messages: userMessages(turn.Messages)},
			Answer:       turn.Answer, Failure: turn.Failure,
		})
	}
	return msg
}

func eventMessage(event core.ChatEvent) ServerMessage {
	return ServerMessage{
		Type: string(event.Kind), ChatID: event.ChatID, TurnID: event.TurnID,
		Text: event.Text, ToolCall: event.ToolCall, Tool: event.Tool,
		Messages: userMessages(event.Messages), Code: event.Code,
	}
}

func userMessages(messages []core.UserMessage) []UserMessage {
	if len(messages) == 0 {
		return nil
	}
	out := make([]UserMessage, 0, len(messages))
	for _, message := range messages {
		out = append(out, UserMessage(message))
	}
	return out
}
