package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
)

const toolUsage = "tools list | tools explain SOURCE NAME | tools call SOURCE NAME [JSON] | tools approvals | tools allow|deny CALL_ID"

func runTools(ctx context.Context, conn net.Conn, args []string, out io.Writer) error {
	req, err := toolRequest(args)
	if err != nil {
		return err
	}
	response, err := exchangeToolRequest(ctx, conn, req)
	if err != nil {
		return err
	}
	output := json.NewEncoder(out)
	output.SetIndent("", "  ")
	switch response.Type {
	case "tools_list":
		if response.Tools == nil {
			response.Tools = []tools.Access{}
		}
		return output.Encode(response.Tools)
	case "approvals_snapshot":
		if response.Approvals == nil {
			response.Approvals = []tools.ApprovalRequest{}
		}
		return output.Encode(response.Approvals)
	case "approval_resolved":
		return output.Encode(map[string]string{"call_id": response.CallID})
	case "tool_explain":
		if response.Access != nil {
			return output.Encode(response.Access)
		}
	case "tool_outcome":
		if response.Outcome != nil {
			if err := output.Encode(response.Outcome); err != nil {
				return err
			}
			if response.Outcome.Status != tools.Succeeded {
				return fmt.Errorf("tool call %s: %s", response.Outcome.Status, response.Outcome.Code)
			}
			return nil
		}
	}
	return fmt.Errorf("invalid tool response: %s", response.Type)
}

func exchangeToolRequest(ctx context.Context, conn net.Conn, req ipc.ClientMessage) (ipc.ServerMessage, error) {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return ipc.ServerMessage{}, err
	}
	var response ipc.ServerMessage
	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		return ipc.ServerMessage{}, err
	}
	if response.RequestID != req.RequestID {
		return ipc.ServerMessage{}, errors.New("tool response did not match the request")
	}
	if response.Type == "rejected" {
		return ipc.ServerMessage{}, fmt.Errorf("%s: %s", response.Code, response.Text)
	}
	return response, nil
}

func toolRequest(args []string) (ipc.ClientMessage, error) {
	req := ipc.ClientMessage{RequestID: "tools"}
	switch {
	case len(args) == 1 && args[0] == "approvals":
		req.Type = "approvals_list"
	case len(args) == 2 && (args[0] == "allow" || args[0] == "deny"):
		req.Type, req.CallID = "approval_"+args[0], args[1]
	case len(args) == 1 && args[0] == "list":
		req.Type = "tools_list"
	case len(args) == 3 && args[0] == "explain":
		req.Type = "tool_explain"
	case (len(args) == 3 || len(args) == 4) && args[0] == "call":
		req.Type = "tool_invoke"
		if len(args) == 4 {
			req.Args = json.RawMessage(args[3])
			if !json.Valid(req.Args) {
				return ipc.ClientMessage{}, errors.New("arguments must be valid JSON")
			}
		}
	default:
		return ipc.ClientMessage{}, fmt.Errorf("usage: %s", toolUsage)
	}
	if len(args) >= 3 {
		req.ToolID = &tools.ToolID{SourceID: args[1], Name: args[2]}
	}
	return req, nil
}
