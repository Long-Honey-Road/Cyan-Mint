package toolmcp

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type httpContextKey struct{}

func NewHandler(d *tools.Dispatcher) http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "cyan-mint", Version: "1"}, nil)
	call := func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		// The stateless SDK detaches legacy handlers from their HTTP request.
		if requestCtx, ok := ctx.Value(httpContextKey{}).(context.Context); ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(requestCtx, cancel)
			defer stop()
			if err := requestCtx.Err(); err != nil {
				return nil, err
			}
		}
		ctx = tools.WithCaller(ctx, tools.Caller{Source: "local_mcp"})
		var params mcp.CallToolParamsRaw
		if request.Params != nil {
			params = *request.Params
		}
		out, err := d.InvokeNamed(ctx, params.Name, params.Arguments)
		if out.Status == "" && err != nil {
			return nil, err
		}
		content, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: string(content)}},
			StructuredContent: out,
			IsError:           out.Status != tools.Succeeded,
		}, nil
	}

	// Route direct calls for hidden names through policy and audit too.
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if request, ok := req.(*mcp.CallToolRequest); ok {
				return call(ctx, request)
			}
			return next(ctx, method, req)
		}
	})
	for _, def := range d.Catalog() {
		server.AddTool(&mcp.Tool{
			Name: def.Name, Title: def.Tool.SourceID + " / " + def.Tool.Name,
			Description: def.Description, InputSchema: def.Parameters,
		}, call)
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 128 << 10})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), httpContextKey{}, r.Context())
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}
