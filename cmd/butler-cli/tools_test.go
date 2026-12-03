package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/ipc"
	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
)

func TestToolCLIPrintsDeniedOutcomeAndFails(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, server := net.Pipe()
	defer client.Close()
	requests := make(chan ipc.ClientMessage, 1)
	go func() {
		defer server.Close()
		var req ipc.ClientMessage
		if json.NewDecoder(server).Decode(&req) != nil {
			return
		}
		requests <- req
		_ = json.NewEncoder(server).Encode(ipc.ServerMessage{
			Type: "tool_outcome", RequestID: req.RequestID,
			Outcome: &tools.Outcome{Status: tools.Denied, Code: "forbidden"},
		})
	}()
	var output bytes.Buffer
	err := runTools(ctx, client, []string{"call", "local:demo", "set_mode", `{"mode":"on"}`}, &output)
	if err == nil {
		t.Fatal("denied tool call should fail the command")
	}
	var out tools.Outcome
	if err := json.Unmarshal(output.Bytes(), &out); err != nil || out.Code != "forbidden" {
		t.Fatalf("stdout = %q, err = %v", output.String(), err)
	}
	select {
	case req := <-requests:
		if req.Type != "tool_invoke" || req.ToolID == nil || req.ToolID.Name != "set_mode" || string(req.Args) != `{"mode":"on"}` {
			t.Fatalf("request = %+v", req)
		}
	case <-ctx.Done():
		t.Fatal("CLI sent no request")
	}
}
