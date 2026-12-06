package toolmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type memoryJournal struct{ records []tools.Record }

func (j *memoryJournal) Append(r tools.Record) error {
	j.records = append(j.records, r)
	return nil
}

func TestMCPCallsPassThroughDispatcher(t *testing.T) {
	var allowedCalls, deniedCalls atomic.Int32
	first := demoServer(t, &allowedCalls)
	second := demoServer(t, &deniedCalls)
	ctx := tools.WithCaller(context.Background(), tools.Caller{Source: "test"})
	dir := t.TempDir()
	alpha, closeAlpha, err := Connect(ctx, dir, Config{ID: "alpha", URL: first.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer closeAlpha()
	beta, closeBeta, err := Connect(ctx, dir, Config{ID: "beta", URL: second.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer closeBeta()
	policy, err := tools.ParsePolicy(strings.NewReader(`format_version = 1
[[exceptions]]
source = "mcp:alpha"
name = "set_mode"
decision = "allow"
`))
	if err != nil {
		t.Fatal(err)
	}
	journal := &memoryJournal{}
	d, err := tools.NewDispatcher(policy, journal, append(alpha, beta...)...)
	if err != nil {
		t.Fatal(err)
	}
	call := func(source, args string) tools.Outcome {
		t.Helper()
		out, err := d.Invoke(ctx, tools.Invocation{
			Tool: tools.ToolID{SourceID: source, Name: "set_mode"}, Args: []byte(args),
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := call("mcp:alpha", `{"mode":"on"}`); out.Status != tools.Succeeded || string(out.Value) != `{"ok":true}` {
		t.Fatalf("allowed: %+v", out)
	}
	if out := call("mcp:beta", `{"mode":"on"}`); out.Status != tools.Denied {
		t.Fatalf("denied: %+v", out)
	}
	if out := call("mcp:alpha", `{"mode":3}`); out.Code != "invalid_args" {
		t.Fatalf("invalid arguments: %+v", out)
	}
	if allowedCalls.Load() != 1 || deniedCalls.Load() != 0 || len(journal.records) != 4 {
		t.Fatalf("server calls: %d / %d; records: %+v", allowedCalls.Load(), deniedCalls.Load(), journal.records)
	}
}

func TestConnectionIDRejectsChangedEndpoint(t *testing.T) {
	s := demoServer(t, new(atomic.Int32))
	var requests atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(other.Close)
	dir := t.TempDir()
	ctx := context.Background()
	for range 2 {
		_, closeSession, err := Connect(ctx, dir, Config{ID: "demo", URL: s.URL})
		if err != nil {
			t.Fatal(err)
		}
		if err := closeSession(); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err := Connect(ctx, dir, Config{ID: "demo", URL: other.URL})
	if !errors.Is(err, ErrEndpointChanged) || requests.Load() != 0 {
		t.Fatalf("changed endpoint: err = %v, requests = %d", err, requests.Load())
	}
}

func TestConnectionDoesNotFollowRedirect(t *testing.T) {
	var requests atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(other.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	_, _, err := Connect(context.Background(), t.TempDir(), Config{ID: "demo", URL: redirect.URL})
	if err == nil || requests.Load() != 0 {
		t.Fatalf("redirect: err = %v, requests = %d", err, requests.Load())
	}
}

func TestLostMCPResponseHasUnknownOutcome(t *testing.T) {
	var calls atomic.Int32
	handler := demoHandler(&calls)
	lostResponse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			handler.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var request struct {
			Method string `json:"method"`
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Error(err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if request.Method != "tools/call" {
			handler.ServeHTTP(w, r)
			return
		}
		handler.ServeHTTP(httptest.NewRecorder(), r)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(lostResponse.Close)
	regs, closeSession, err := Connect(context.Background(), t.TempDir(), Config{ID: "demo", URL: lostResponse.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession()
	_, err = regs[0].Call(context.Background(), []byte(`{"mode":"on"}`))
	diagnostic, ok := errors.AsType[tools.DiagnosticError](err)
	if !errors.Is(err, tools.ErrOutcomeUnknown) || calls.Load() != 1 || !ok || diagnostic.Cause != "mcp_transport_error" {
		t.Fatalf("lost response: err = %v, remote calls = %d", err, calls.Load())
	}
}

func TestErrorDetailKeepsOnlyBoundedText(t *testing.T) {
	blocks := []mcp.Content{
		&mcp.TextContent{Text: "Search limit reached.  "},
		&mcp.ImageContent{},
		&mcp.TextContent{Text: "  Narrow the path. "},
	}
	if got := errorDetail(blocks); got != "Search limit reached.\nNarrow the path." {
		t.Fatalf("detail = %q", got)
	}
	blocks = append(blocks, &mcp.TextContent{Text: strings.Repeat("я", maxErrorDetailBytes) + "outside the limit"})
	detail := errorDetail(blocks)
	if len(detail) > maxErrorDetailBytes || !utf8.ValidString(detail) || !strings.HasSuffix(detail, "…") ||
		strings.Contains(detail, "outside the limit") {
		t.Fatalf("detail should be truncated on a UTF-8 boundary, got %d bytes", len(detail))
	}
}

func demoServer(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(demoHandler(calls))
	t.Cleanup(server.Close)
	return server
}

func demoHandler(calls *atomic.Int32) http.Handler {
	s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	type input struct {
		Mode string `json:"mode"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "set_mode"}, func(_ context.Context, _ *mcp.CallToolRequest, _ input) (*mcp.CallToolResult, map[string]bool, error) {
		calls.Add(1)
		return nil, map[string]bool{"ok": true}, nil
	})
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return s
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}
