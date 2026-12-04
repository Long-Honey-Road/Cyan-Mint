package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
)

func Serve(ctx context.Context, listener *net.UnixListener, chats *core.Chats, dispatcher *tools.Dispatcher) error {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	var clients sync.WaitGroup
	defer func() {
		cancel()
		stop()
		listener.Close()
		clients.Wait()
		chats.Wait()
	}()

	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		clients.Go(func() { serveClient(ctx, conn, chats, dispatcher) })
	}
}

func serveClient(ctx context.Context, conn net.Conn, chats *core.Chats, dispatcher *tools.Dispatcher) {
	clientCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(clientCtx, func() { conn.Close() })
	requests := make(chan ClientMessage)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer cancel()
		input := bufio.NewScanner(conn)
		input.Buffer(nil, 128<<10)
		for input.Scan() {
			var req ClientMessage
			if err := json.Unmarshal(input.Bytes(), &req); err != nil {
				var header struct {
					RequestID string      `json:"request_id"`
					ChatID    core.ChatID `json:"chat_id"`
				}
				_ = json.Unmarshal(input.Bytes(), &header)
				req = ClientMessage{RequestID: header.RequestID, ChatID: header.ChatID}
			}
			select {
			case requests <- req:
			case <-clientCtx.Done():
				return
			}
		}
	}()

	var selected core.ChatID
	var subscription *core.Subscription
	var events <-chan core.ChatEvent
	var approvalUpdates <-chan struct{}
	var stopApprovals func()
	var subscriptionDone <-chan struct{}
	selectChat := func(id core.ChatID, next *core.Subscription) {
		if subscription != nil {
			subscription.Close()
		}
		selected, subscription = id, next
		events, subscriptionDone = next.Events(), next.Done()
	}
	defer func() {
		if stopApprovals != nil {
			stopApprovals()
		}
		if subscription != nil {
			subscription.Close()
		}
		cancel()
		stop()
		conn.Close()
		<-readerDone
	}()

	enc := json.NewEncoder(conn)
	write := func(msg ServerMessage) error {
		if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		return enc.Encode(msg)
	}
	writeApprovals := func(requestID string) error {
		return write(ServerMessage{
			Type: "approvals_snapshot", RequestID: requestID, Approvals: dispatcher.ListApprovals(),
		})
	}
	reject := func(req ClientMessage, code, text string) error {
		return write(ServerMessage{Type: "rejected", ChatID: req.ChatID, RequestID: req.RequestID, Code: code, Text: text})
	}
	rejectTurn := func(req ClientMessage, err error) error {
		switch {
		case errors.Is(err, core.ErrQueueFull):
			return reject(req, "queue_full", err.Error())
		case errors.Is(err, core.ErrChatNotFound):
			return reject(req, "chat_not_found", err.Error())
		case errors.Is(err, core.ErrEmptyPrompt):
			return reject(req, "invalid_request", err.Error())
		default:
			return err
		}
	}

	for {
		select {
		case <-subscriptionDone:
			return
		default:
		}
		select {
		case <-clientCtx.Done():
			return
		case <-subscriptionDone:
			return
		case <-approvalUpdates:
			if writeApprovals("") != nil {
				return
			}
		case event := <-events:
			if write(eventMessage(event)) != nil {
				return
			}
		case req := <-requests:
			var err error
			switch req.Type {
			case "approvals_list", "approval_allow", "approval_deny":
				if !dispatcher.ApprovalsEnabled() {
					err = reject(req, "approvals_unavailable", "approval requests are unavailable")
					break
				}
				if req.Type == "approvals_list" {
					if approvalUpdates == nil {
						approvalUpdates, stopApprovals = dispatcher.SubscribeApprovals()
					}
					err = writeApprovals(req.RequestID)
					break
				}
				if resolveErr := dispatcher.ResolveApproval(req.CallID, req.Type == "approval_allow"); resolveErr != nil {
					if errors.Is(resolveErr, tools.ErrApprovalNotFound) {
						err = reject(req, "approval_not_pending", resolveErr.Error())
					} else {
						err = reject(req, "audit_unavailable", "could not record the approval decision")
					}
					break
				}
				err = write(ServerMessage{Type: "approval_resolved", RequestID: req.RequestID, CallID: req.CallID})
			case "policy_preview", "policy_apply":
				if req.PolicyEdits == nil || req.PolicyRevision == "" {
					err = reject(req, "invalid_request", "Policy edits and revision are required.")
					break
				}
				apply := req.Type == "policy_apply"
				catalog, impact, policyErr := dispatcher.EditPolicy(req.PolicyRevision, *req.PolicyEdits, apply)
				if policyErr != nil {
					switch {
					case errors.Is(policyErr, tools.ErrPolicyReadOnly):
						err = reject(req, "policy_read_only", policyErr.Error())
					case errors.Is(policyErr, tools.ErrPolicyConflict):
						err = reject(req, "policy_conflict", policyErr.Error())
					case errors.Is(policyErr, tools.ErrPolicyFileChanged):
						err = reject(req, "policy_file_changed", policyErr.Error())
					case errors.Is(policyErr, tools.ErrPolicyInvalid):
						err = reject(req, "policy_invalid", policyErr.Error())
					default:
						slog.Error("policy update failed", "error", policyErr)
						err = reject(req, "policy_unavailable", "Could not read or save the policy file.")
					}
					break
				}
				kind := "policy_preview"
				if apply {
					kind = "policy_applied"
				}
				err = write(ServerMessage{Type: kind, RequestID: req.RequestID, Tools: catalog.Tools,
					Groups: catalog.Groups, PolicyRevision: catalog.Revision, Impact: impact})
			case "tools_list", "tool_explain", "tool_invoke":
				if dispatcher == nil {
					err = reject(req, "tools_unavailable", "tool dispatcher is unavailable")
					break
				}
				reply := ServerMessage{RequestID: req.RequestID, Type: req.Type}
				if req.Type == "tools_list" {
					catalog := dispatcher.Permissions()
					reply.Tools, reply.Groups, reply.PolicyRevision = catalog.Tools, catalog.Groups, catalog.Revision
				} else if req.ToolID == nil {
					err = reject(req, "invalid_request", "tool_id is required")
					break
				} else if req.Type == "tool_explain" {
					access := dispatcher.Explain(*req.ToolID)
					reply.Access = &access
				} else {
					callerCtx := tools.WithCaller(clientCtx, tools.Caller{Source: "local_ipc"})
					out, invokeErr := dispatcher.Invoke(callerCtx, tools.Invocation{Tool: *req.ToolID, Args: req.Args})
					if invokeErr != nil {
						slog.Error("tool invocation failed", "call_id", out.CallID, "error", invokeErr)
						if out.CallID == "" {
							err = reject(req, "tool_failed", "tool invocation did not start")
							break
						}
					}
					reply.Type, reply.Outcome = "tool_outcome", &out
				}
				err = write(reply)
			case "chat_list":
				summaries := make([]ChatSummary, 0)
				for _, chat := range chats.List() {
					summaries = append(summaries, ChatSummary(chat))
				}
				err = write(ServerMessage{Type: "chat_list", RequestID: req.RequestID, DefaultChatID: chats.DefaultID(), Chats: summaries, ApprovalsEnabled: dispatcher.ApprovalsEnabled()})
			case "chat_create":
				chat := ChatSummary(chats.Create(req.Title))
				err = write(ServerMessage{Type: "chat_created", RequestID: req.RequestID, ChatID: chat.ID, Chat: &chat})
			case "chat_start":
				info, admission, next, startErr := chats.StartChat(ctx, req.Title, req.Text)
				if startErr != nil {
					err = rejectTurn(req, startErr)
					break
				}
				selectChat(info.ID, next)
				chat := ChatSummary(info)
				opened := ServerMessage{
					Type: "chat_opened", RequestID: req.RequestID, ChatID: chat.ID, Chat: &chat,
					TurnID: admission.TurnID, MessageID: admission.MessageID, Queued: admission.Queued,
				}
				if !admission.Queued {
					opened.ActiveTurnID = admission.TurnID
				}
				err = write(opened)
			case "chat_open":
				snapshot, next, openErr := chats.Open(req.ChatID)
				if openErr != nil {
					err = reject(req, "chat_not_found", openErr.Error())
					break
				}
				selectChat(req.ChatID, next)
				opened := historyMessage("chat_opened", req, snapshot.History)
				if snapshot.Queued != nil {
					opened.QueuedTurn = &TurnMessages{ID: snapshot.Queued.ID, Messages: userMessages(snapshot.Queued.Messages)}
				}
				if len(snapshot.Replay) > 0 {
					opened.ActiveTurnID = snapshot.Replay[0].TurnID
				}
				if write(opened) != nil {
					return
				}
				for _, event := range snapshot.Replay {
					select {
					case <-subscriptionDone:
						return
					default:
					}
					if write(eventMessage(event)) != nil {
						return
					}
				}
			case "chat_history":
				page, historyErr := chats.History(req.ChatID, req.BeforeTurnID, req.Limit)
				if historyErr != nil {
					err = reject(req, "chat_not_found", historyErr.Error())
					break
				}
				err = write(historyMessage("chat_history", req, page))
			case "prompt":
				if selected == "" || req.ChatID != selected {
					err = reject(req, "chat_not_open", "open the target chat first")
					break
				}
				admission, turnErr := chats.SubmitTurn(ctx, req.ChatID, req.Text)
				if turnErr != nil {
					err = rejectTurn(req, turnErr)
					break
				}
				err = write(ServerMessage{
					Type: "turn_accepted", ChatID: req.ChatID, RequestID: req.RequestID,
					TurnID: admission.TurnID, MessageID: admission.MessageID, Queued: admission.Queued,
				})
			default:
				err = reject(req, "invalid_request", "expected a chat command")
			}
			if err != nil {
				return
			}
		}
	}
}
