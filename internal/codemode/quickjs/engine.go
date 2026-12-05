package quickjs

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/codemode"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

//go:embed quickjs.wasm
var program []byte

//go:embed prelude.js
var prelude string

const (
	memoryPages   = 512
	heapBytes     = 24 << 20
	argumentBytes = 64 << 10
)

type engineFailure string

func Evaluate(ctx context.Context, req codemode.RunRequest, invoke codemode.InvokeTool, emit codemode.EmitPartial) (result codemode.RunResult) {
	vm := &guest{ctx: ctx, invoke: invoke, emit: emit}
	defer func() {
		if failure := recover(); failure != nil {
			if message, ok := failure.(engineFailure); ok {
				result = codemode.RunResult{Error: string(message)}
			} else {
				panic(failure)
			}
		}
		result.Log = vm.log.String()
	}()

	r := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().
		WithMemoryLimitPages(memoryPages).WithCloseOnContextDone(true))
	defer r.Close(context.Background())
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, r); err != nil {
		return codemode.RunResult{Error: "could not initialize WASI"}
	}
	// The pinned binary imports these hooks. Disabled extension points get inert
	// implementations. The module config grants no files, environment or streams.
	_, err := r.NewHostModuleBuilder("env").
		NewFunctionBuilder().WithFunc(vm.hostCall).Export("host_call").
		NewFunctionBuilder().WithFunc(func(uint32, uint32) uint32 { return 0 }).Export("host_get_timezone_offset").
		NewFunctionBuilder().WithFunc(func() uint32 { return 0 }).Export("host_interrupt").
		NewFunctionBuilder().WithFunc(func(uint32, uint32) uint32 { return 0 }).Export("host_module_load").
		NewFunctionBuilder().WithFunc(func(uint32, uint32) uint32 { return 0 }).Export("host_module_normalize").
		NewFunctionBuilder().WithFunc(func(uint32, uint32, uint32) {}).Export("host_promise_rejection").
		Instantiate(ctx)
	if err != nil {
		return codemode.RunResult{Error: "could not initialize QuickJS bridge"}
	}
	vm.module, err = r.InstantiateWithConfig(ctx, program, wazero.NewModuleConfig().WithStartFunctions("_initialize"))
	if err != nil {
		return codemode.RunResult{Error: "could not load QuickJS WASM"}
	}
	if vm.call("qjs_init") != 0 {
		return codemode.RunResult{Error: "could not initialize QuickJS"}
	}
	vm.call("qjs_set_memory_limit", heapBytes)
	vm.length = vm.alloc(4)
	vm.bindHost()

	toolList, _ := json.Marshal(req.Tools)
	script, _ := json.Marshal(req.Code)
	source := prelude + "(" + string(toolList) + ", " + string(script) + ")"
	code := vm.writeString(source)
	file := vm.writeString("code-mode.js")
	promise := vm.check(vm.call("qjs_eval", code, uint32(len(source)), file, 0))

	const pending, fulfilled = 0, 1
	for vm.call("qjs_promise_state", promise) == pending {
		switch int32(vm.call("qjs_execute_pending_job")) {
		case 0:
			return codemode.RunResult{Error: "script has an unresolved promise with no pending work"}
		case -1:
			panic(engineFailure(vm.exception()))
		}
	}
	state := vm.call("qjs_promise_state", promise)
	value := vm.call("qjs_promise_result", promise)
	if state != fulfilled {
		return codemode.RunResult{Error: vm.diagnostic(value)}
	}
	raw, clipped := vm.readString(value, codemode.MaxResult)
	if clipped {
		return codemode.RunResult{Error: "script result exceeds the 64 KiB limit"}
	}
	if !json.Valid([]byte(raw)) {
		return codemode.RunResult{Error: "script did not return a JSON value"}
	}
	return codemode.RunResult{Value: json.RawMessage(raw)}
}

type guest struct {
	ctx    context.Context
	module api.Module
	invoke codemode.InvokeTool
	emit   codemode.EmitPartial
	length uint32
	log    strings.Builder
}

func (g *guest) call(name string, args ...uint32) uint32 {
	f := g.module.ExportedFunction(name)
	if f == nil {
		panic(engineFailure("QuickJS WASM is missing " + name))
	}
	params := make([]uint64, len(args))
	for i, arg := range args {
		params[i] = uint64(arg)
	}
	out, err := f.Call(g.ctx, params...)
	if err != nil {
		if g.ctx.Err() != nil {
			panic(engineFailure("script canceled"))
		}
		panic(engineFailure("QuickJS WASM stopped in " + name))
	}
	if len(out) == 0 {
		return 0
	}
	return uint32(out[0])
}

func (g *guest) alloc(size uint32) uint32 {
	ptr := g.call("wasm_malloc", size)
	if ptr == 0 {
		panic(engineFailure("QuickJS WASM out of memory"))
	}
	return ptr
}

func (g *guest) writeString(value string) uint32 {
	ptr := g.alloc(uint32(len(value) + 1))
	if !g.module.Memory().WriteString(ptr, value) || !g.module.Memory().WriteByte(ptr+uint32(len(value)), 0) {
		panic(engineFailure("invalid QuickJS string allocation"))
	}
	return ptr
}

func (g *guest) readString(value uint32, maxLen uint32) (string, bool) {
	if value == 0 {
		panic(engineFailure("QuickJS returned an empty handle"))
	}
	ptr := g.call("qjs_get_string_len", value, g.length)
	if ptr == 0 {
		panic(engineFailure("QuickJS string conversion failed"))
	}
	defer g.call("qjs_free_cstring", ptr)
	size, ok := g.module.Memory().ReadUint32Le(g.length)
	if !ok {
		panic(engineFailure("invalid QuickJS string length"))
	}
	data, ok := g.module.Memory().Read(ptr, min(size, maxLen))
	if !ok {
		panic(engineFailure("invalid QuickJS string"))
	}
	return string(data), size > maxLen
}

func (g *guest) check(value uint32) uint32 {
	if value == 0 {
		panic(engineFailure("QuickJS WASM out of memory"))
	}
	if g.call("qjs_is_exception", value) != 0 {
		panic(engineFailure(g.exception()))
	}
	return value
}

func (g *guest) exception() string {
	return g.diagnostic(g.call("qjs_get_exception"))
}

func (g *guest) diagnostic(value uint32) string {
	str, _ := g.readString(value, codemode.MaxDiagnostic)
	if str == "" {
		return "script raised an exception"
	}
	return strings.ToValidUTF8(str, "?")
}

func (g *guest) bindHost() {
	const name = "__mint_host"
	key := g.writeString(name)
	fn := g.check(g.call("qjs_new_host_function", key, uint32(len(name)), 2))
	global := g.check(g.call("qjs_get_global"))
	if int32(g.call("qjs_set_prop_string", global, key, fn)) < 0 {
		panic(engineFailure(g.exception()))
	}
}

func (g *guest) hostCall(_ context.Context, _ api.Module, namePtr, nameLen, _ uint32, argc, argv uint32) uint32 {
	const hostName = "__mint_host"
	if nameLen != uint32(len(hostName)) || argc != 2 {
		return g.newString(`{"status":"failed","code":"invalid_bridge_call"}`)
	}
	name, ok := g.module.Memory().Read(namePtr, nameLen)
	if !ok || string(name) != hostName {
		return g.newString(`{"status":"failed","code":"invalid_bridge_call"}`)
	}
	alias, aliasClipped := g.stringArg(argv, 64)
	limit := uint32(argumentBytes)
	if alias == "$partial" {
		limit = codemode.MaxPartial
	}
	args, argsClipped := g.stringArg(argv+4, limit)
	if alias == "$partial" {
		if aliasClipped || argsClipped || g.emit == nil || !json.Valid([]byte(args)) {
			return g.newString("false")
		}
		accepted, err := g.emit(g.ctx, json.RawMessage(args))
		if accepted && err == nil {
			return g.newString("true")
		}
		return g.newString("false")
	}
	if !aliasClipped && alias == "" {
		g.appendLog(args)
		return g.newString("null")
	}
	if aliasClipped || argsClipped || !json.Valid([]byte(args)) || g.invoke == nil {
		return g.newString(`{"status":"failed","code":"invalid_bridge_call"}`)
	}
	reply, err := g.invoke(g.ctx, alias, json.RawMessage(args))
	if err != nil {
		return g.newString(`{"status":"failed","code":"bridge_unavailable"}`)
	}
	return g.newString(string(reply.Outcome))
}

func (g *guest) stringArg(ptr, limit uint32) (string, bool) {
	handle, ok := g.module.Memory().ReadUint32Le(ptr)
	if !ok || handle == 0 || g.call("qjs_is_string", handle) == 0 {
		return "", true
	}
	return g.readString(handle, limit)
}

func (g *guest) newString(value string) uint32 {
	p := g.writeString(value)
	defer g.call("wasm_free", p)
	return g.call("qjs_new_string", p, uint32(len(value)))
}

func (g *guest) appendLog(value string) {
	if left := codemode.MaxLog - g.log.Len(); left > 0 {
		fmt.Fprintln(&g.log, strings.ToValidUTF8(value[:min(len(value), left-1)], "?"))
	}
}
