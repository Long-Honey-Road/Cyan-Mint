package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
)

type toolResult struct {
	response ipc.ServerMessage
	err      error
}

func startToolCall(ctx context.Context, address net.Addr, req ipc.ClientMessage) <-chan toolResult {
	result := make(chan toolResult, 1)
	// An approval must be sent on the chat connection while this call is waiting.
	go func() {
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, address.Network(), address.String())
		if err != nil {
			result <- toolResult{err: err}
			return
		}
		defer conn.Close()
		response, err := exchangeToolRequest(ctx, conn, req)
		result <- toolResult{response: response, err: err}
	}()
	return result
}

func (c *terminalChat) toolCommand(command, arg string) error {
	var args []string
	switch command {
	case "/tools":
		args = []string{"list"}
	case "/approvals":
		args = []string{"approvals"}
	case "/allow", "/deny":
		if len(strings.Fields(arg)) != 1 {
			fmt.Fprintf(c.stderr, "Usage: %s <call-id>\n", command)
			return nil
		}
		args = []string{command[1:], arg}
	case "/tool":
		// Split the command, source and name without changing the JSON argument.
		for field := range strings.FieldsSeq(arg) {
			if len(args) == 3 {
				break
			}
			args = append(args, field)
			_, arg, _ = strings.Cut(arg, field)
		}
		if rest := strings.TrimSpace(arg); rest != "" {
			args = append(args, rest)
		}
		if len(args) == 0 || (args[0] != "explain" && args[0] != "call") {
			fmt.Fprintln(c.stderr, "Usage: /tool explain <source> <name> or /tool call <source> <name> [JSON]")
			return nil
		}
	}
	req, err := toolRequest(args)
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return nil
	}
	if req.Type != "tool_invoke" {
		return c.request(req)
	}
	if c.toolCall != nil {
		fmt.Fprintln(c.stderr, "A direct tool call is already running.")
		return nil
	}
	c.toolCall = startToolCall(c.ctx, c.toolAddress, req)
	fmt.Fprintf(c.stderr, "[tool] Calling %s / %s\n", req.ToolID.SourceID, req.ToolID.Name)
	return nil
}

func (c *terminalChat) showApprovals(list []tools.ApprovalRequest, all bool) {
	seen := make(map[string]bool, len(list))
	printed := false
	for _, req := range list {
		seen[req.CallID] = true
		if !all && c.approvals[req.CallID] {
			continue
		}
		if !printed {
			c.endReasoning()
			fmt.Fprintln(c.stderr, "\nPending tool approvals")
			printed = true
		}
		fmt.Fprintf(c.stderr, "  %s  %s / %s\n", req.CallID, req.Tool.SourceID, req.Tool.Name)
		if req.Caller.ChatID != "" {
			fmt.Fprintf(c.stderr, "    Chat %s, turn %d\n", req.Caller.ChatID, req.Caller.TurnID)
		}
		var args bytes.Buffer
		if err := json.Compact(&args, []byte(req.Args)); err != nil {
			fmt.Fprintf(c.stderr, "    Arguments %q\n", req.Args)
		} else {
			fmt.Fprintf(c.stderr, "    Arguments %s\n", args.String())
		}
	}
	c.approvals = seen
	if printed {
		fmt.Fprintln(c.stderr, "Use /allow <call-id> or /deny <call-id>.")
		c.promptVisible = false
	} else if all {
		fmt.Fprintln(c.stdout, "No pending tool approvals.")
	}
}

func (c *terminalChat) printToolResult(result toolResult) {
	c.toolCall = nil
	c.endReasoning()
	c.promptVisible = false
	if result.err != nil {
		fmt.Fprintln(c.stderr, "Tool request failed:", result.err)
		return
	}
	out := result.response.Outcome
	if result.response.Type != "tool_outcome" || out == nil {
		fmt.Fprintln(c.stderr, "Invalid tool response.")
		return
	}
	output := json.NewEncoder(c.stdout)
	output.SetIndent("", "  ")
	fmt.Fprintln(c.stdout)
	if err := output.Encode(out); err != nil {
		fmt.Fprintln(c.stderr, "Cannot print tool result:", err)
	}
}
