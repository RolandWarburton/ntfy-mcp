// Package server serves ntfy-mcp over HTTP.
package server

import (
	"encoding/json"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/RolandWarburton/ntfy-mcp/internal/config"
)

// maxRequest is plenty for any tool call; a message is at most 4 KB.
const maxRequest = 256 << 10

// NewHandler serves every route:
//
//	GET  /health                                       unauthenticated, for container health checks
//	GET  /.well-known/oauth-protected-resource[/mcp]   tells claude.ai to sign in with Dex
//	POST /mcp                                          signed in: MCP Streamable HTTP, stateless
func NewHandler(svc *Service, auth config.Auth, version string) (http.Handler, error) {
	dex, err := newDexAuth(auth)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	meta := func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, dex.metadata()) }
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", meta)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", meta)

	mcpServer := NewMCP(svc, version)
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	mux.Handle("/mcp", dex.require(http.MaxBytesHandler(mcpHandler, maxRequest)))
	return mux, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
