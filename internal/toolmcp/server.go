//go:build loom_dispatcher

package toolmcp

import (
	"net/http"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/Long-Honey-Road/Go-loom/mcp"
)

func NewHandler(d *tools.Dispatcher) http.Handler {
	runtime := d.LoomRuntime(tools.Caller{Source: "local_mcp"})
	server := mcp.NewRuntimeServer(runtime, nil, mcp.Options{Name: "cyan-mint", Version: "1"})
	return mcp.NewStatelessHTTPHandler(server, 128<<10)
}
