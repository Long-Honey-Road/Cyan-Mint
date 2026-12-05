package quickjs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/codemode"
	"github.com/tetratelabs/wazero"
)

func TestEvaluateCallsToolsSequentiallyAndReturnsJSON(t *testing.T) {
	var seen []string
	res := Evaluate(t.Context(), codemode.RunRequest{Tools: []codemode.ToolAlias{
		{Source: "local:test", Name: "read", Alias: "read"},
		{Source: "local:test", Name: "write", Alias: "write"},
	}, Code: `async () => {
    const t = tools["local:test"];
    const [current, next] = await Promise.all([t.read({}), t.write({mode:"on"})]);
    console.log("modes", current.value.mode, next.value.mode);
    return {changed: current.value.mode !== next.value.mode};
}`}, func(_ context.Context, alias string, args json.RawMessage) (codemode.ToolReply, error) {
		seen = append(seen, alias)
		if alias == "read" && string(args) == "{}" {
			return codemode.ToolReply{Outcome: json.RawMessage(`{"status":"succeeded","value":{"mode":"off"}}`)}, nil
		}
		if alias == "write" && string(args) == `{"mode":"on"}` {
			return codemode.ToolReply{Outcome: json.RawMessage(`{"status":"succeeded","value":{"mode":"on"}}`)}, nil
		}
		t.Fatalf("unexpected call %s %s", alias, args)
		return codemode.ToolReply{}, nil
	}, nil)
	if res.Error != "" || string(res.Value) != `{"changed":true}` ||
		strings.Join(seen, ",") != "read,write" || !strings.Contains(res.Log, "modes off on") {
		t.Fatalf("result = %+v, calls = %v", res, seen)
	}
}

func TestEvaluateCannotReachHostModulesOrEnvironment(t *testing.T) {
	t.Setenv("CYAN_MINT_TEST_SECRET", "must stay in Go")
	sentinel := filepath.Join(t.TempDir(), "private.js")
	if err := os.WriteFile(sentinel, []byte(`globalThis.leaked = "must stay on disk";`), 0600); err != nil {
		t.Fatal(err)
	}
	path, _ := json.Marshal(sentinel)
	res := Evaluate(t.Context(), codemode.RunRequest{Code: `async () => {
    for (const name of ["std","os","qjs:std","qjs:os","node:fs",` + string(path) + `]) {
        try { await import(name); return {loaded:name}; } catch {}
    }
    return {isolated: typeof process === "undefined" && typeof fetch === "undefined" &&
        typeof std === "undefined" && typeof os === "undefined" &&
        typeof __mint_host === "undefined" && typeof leaked === "undefined"};
}`}, nil, nil)
	if res.Error != "" || string(res.Value) != `{"isolated":true}` {
		t.Fatalf("result = %+v", res)
	}
}

func TestEvaluateBoundsGuestMemoryAndHandlesFailures(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"async () => new ArrayBuffer(80 * 1024 * 1024)", "memory"},
		{"async () => { &", "SyntaxError"},
		{"async () => new Promise(() => {})", "unresolved promise"},
		{"async () => 'x'.repeat(100_000)", "result exceeds"},
	} {
		res := Evaluate(t.Context(), codemode.RunRequest{Code: tc.code}, nil, nil)
		if !strings.Contains(res.Error, tc.want) || len(res.Value) != 0 {
			t.Errorf("%s: expected %q, got %+v", tc.code, tc.want, res)
		}
	}
}

func TestEvaluateStopsInfiniteComputationOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	done := make(chan codemode.RunResult, 1)
	go func() {
		done <- Evaluate(ctx, codemode.RunRequest{Tools: []codemode.ToolAlias{{Source: "test", Name: "ready", Alias: "ready"}},
			Code: `async () => { await tools.test.ready({}); while (true) {} }`},
			func(context.Context, string, json.RawMessage) (codemode.ToolReply, error) {
				close(started)
				return codemode.ToolReply{Outcome: json.RawMessage("null")}, nil
			}, nil)
	}()
	select {
	case <-started:
	case res := <-done:
		t.Fatalf("script exited before entering the loop: %+v", res)
	case <-time.After(5 * time.Second):
		t.Fatal("script did not start")
	}
	cancel()
	select {
	case res := <-done:
		if res.Error == "" {
			t.Fatal("canceled script succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("infinite script ignored cancellation")
	}
}

func TestEvaluateSolvesLogByteLimitWithValidUTF8(t *testing.T) {
	res := Evaluate(t.Context(), codemode.RunRequest{Code: `async () => { console.log("🫖".repeat(3000)); return true; }`}, nil, nil)
	if res.Error != "" || !utf8.ValidString(res.Log) || len(res.Log) > codemode.MaxLog {
		t.Fatalf("error = %q, valid log = %v, bytes = %d", res.Error, utf8.ValidString(res.Log), len(res.Log))
	}
}

func TestPinnedWASMHostImports(t *testing.T) {
	r := wazero.NewRuntime(t.Context())
	defer r.Close(t.Context())
	compiled, err := r.CompileModule(t.Context(), program)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"env": {"host_call", "host_get_timezone_offset", "host_interrupt",
			"host_module_load", "host_module_normalize", "host_promise_rejection"},
		"wasi_snapshot_preview1": {"clock_time_get", "fd_close", "fd_fdstat_get", "fd_seek", "fd_write", "random_get"},
	}
	for _, imported := range compiled.ImportedFunctions() {
		module, name, _ := imported.Import()
		group := want[module]
		i := slices.Index(group, name)
		if i == -1 {
			t.Errorf("unexpected import %s.%s", module, name)
			continue
		}
		want[module] = slices.Delete(group, i, i+1)
	}
	for module, missing := range want {
		if len(missing) != 0 {
			t.Errorf("missing imports in %s: %v", module, missing)
		}
	}
	if len(compiled.ImportedMemories()) != 0 {
		t.Fatal("guest must use its own memory")
	}
}
