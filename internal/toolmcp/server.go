//go:build loom_dispatcher

package toolmcp

import (
	"net/http"
	"sync"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/Long-Honey-Road/Go-loom/mcp"
)

func NewHandler(d *tools.Dispatcher) http.Handler {
	runtime := d.LoomRuntime(tools.Caller{Source: "local_mcp"})
	var mu sync.Mutex
	var revision string
	var handler http.Handler
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		current := d.PolicyRevision()
		if handler == nil || revision != current {
			// Loom registers the tools visible at server construction.
			server := mcp.NewRuntimeServer(runtime, nil, mcp.Options{Name: "cyan-mint", Version: "1"})
			handler = mcp.NewStatelessHTTPHandler(server, 128<<10)
			revision = current
		}
		active := handler
		mu.Unlock()
		active.ServeHTTP(w, r)
	})
}
