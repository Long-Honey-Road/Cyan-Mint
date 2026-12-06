package toolmcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var ErrEndpointChanged = errors.New("MCP connection points to a different endpoint")
var ErrSourceUnavailable = errors.New("MCP source unavailable")

const maxErrorDetailBytes = 1024

func Connect(ctx context.Context, stateDir string, cfg Config) ([]tools.Registration, func() error, error) {
	endpoint, err := cfg.endpoint()
	if err != nil {
		return nil, nil, err
	}
	if err := bindEndpoint(stateDir, cfg.ID, endpoint); err != nil {
		return nil, nil, fmt.Errorf("MCP connection %q: %w", cfg.ID, err)
	}

	var stale atomic.Bool
	client := mcp.NewClient(&mcp.Implementation{Name: "cyan-mint", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			stale.Store(true)
		},
	})
	connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 10 * time.Second
	session, err := client.Connect(connectCtx, &mcp.StreamableClientTransport{
		Endpoint: endpoint,
		HTTPClient: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		MaxRetries: -1,
	}, nil)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, nil, fmt.Errorf("%w: initialize MCP source %q: %w", ErrSourceUnavailable, cfg.ID, err)
	}
	closeSession := func() error {
		err := session.Close()
		transport.CloseIdleConnections()
		return err
	}

	var registrations []tools.Registration
	for def, err := range session.Tools(connectCtx, nil) {
		if err != nil {
			return nil, nil, errors.Join(fmt.Errorf("%w: list tools from MCP source %q: %w", ErrSourceUnavailable, cfg.ID, err), closeSession())
		}
		schema, err := json.Marshal(def.InputSchema)
		if err != nil {
			return nil, nil, errors.Join(err, closeSession())
		}
		registrations = append(registrations, tools.Registration{
			ID:          tools.ToolID{SourceID: "mcp:" + cfg.ID, Name: def.Name},
			Description: def.Description,
			Parameters:  schema,
			Call: func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
				if stale.Load() {
					return nil, tools.DiagnosticError{Cause: "mcp_catalog_stale", Err: tools.ReportedError("MCP tool catalog changed; reconnect to refresh it.")}
				}
				return callTool(ctx, session, def.Name, args)
			},
		})
	}
	return registrations, closeSession, nil
}

func callTool(ctx context.Context, session *mcp.ClientSession, name string, args json.RawMessage) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return nil, tools.DiagnosticError{Cause: mcpTransportCause(err, ctx.Err()), Err: errors.Join(tools.ErrOutcomeUnknown, err)}
	}
	if result == nil {
		return nil, tools.DiagnosticError{Cause: "mcp_invalid_response", Err: tools.ErrOutcomeUnknown}
	}
	if result.IsError {
		detail := errorDetail(result.Content)
		if detail == "" {
			detail = "The remote MCP tool reported an error."
		}
		return nil, tools.DiagnosticError{Cause: "mcp_remote_error", Err: tools.ReportedError(detail)}
	}
	if len(result.InputRequests) != 0 {
		return nil, tools.DiagnosticError{Cause: "mcp_input_required", Err: tools.ReportedError("The MCP tool requires additional input, which this connection does not support.")}
	}
	if result.StructuredContent != nil {
		return json.Marshal(result.StructuredContent)
	}
	return json.Marshal(result)
}

func mcpTransportCause(err, contextErr error) string {
	switch {
	case errors.Is(contextErr, context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return "mcp_call_timeout"
	case errors.Is(contextErr, context.Canceled), errors.Is(err, context.Canceled):
		return "mcp_call_canceled"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "mcp_connection_refused"
	default:
		return "mcp_transport_error"
	}
}

func errorDetail(content []mcp.Content) string {
	var detail strings.Builder
	for _, block := range content {
		text, ok := block.(*mcp.TextContent)
		if !ok || text == nil {
			continue
		}
		line := strings.TrimSpace(text.Text)
		if line == "" {
			continue
		}
		if detail.Len() > 0 {
			detail.WriteByte('\n')
		}
		remaining := maxErrorDetailBytes + 1 - detail.Len()
		detail.WriteString(line[:min(remaining, len(line))])
		if detail.Len() > maxErrorDetailBytes {
			const ellipsis = "…"
			prefix := detail.String()
			end := maxErrorDetailBytes - len(ellipsis)
			for !utf8.RuneStart(prefix[end]) {
				end--
			}
			return prefix[:end] + ellipsis
		}
	}
	return detail.String()
}

func bindEndpoint(dir, id, endpoint string) error {
	digest := sha256.Sum256([]byte(endpoint))
	want := []byte(hex.EncodeToString(digest[:]) + "\n")
	path := filepath.Join(dir, "mcp-"+id+".endpoint")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := writeBinding(path, want); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(data, want) {
		return ErrEndpointChanged
	}
	// The link must survive a restart before the connection may use its old permissions.
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func writeBinding(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".mcp-endpoint-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Link(f.Name(), path)
}
