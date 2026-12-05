package langgraph

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/lokeshgoel177/loki/internal/agent"
	"github.com/lokeshgoel177/loki/internal/tools"
)

// ToolBridgeServer exposes Loki's workspace tools (Read, Glob, Grep, Edit, Write, Bash, LSP)
// over an authenticated localhost HTTP JSON-RPC MCP endpoint so Python/TS LangGraph workers
// inherit Loki's zero-index lazy retrieval, truncation gate, and shadow snapshots.
type ToolBridgeServer struct {
	registry *tools.Registry
	token    string
	listener net.Listener
	srv      *http.Server
}

// StartToolBridgeServer binds 127.0.0.1:0 with a random per-run bearer token.
func StartToolBridgeServer(registry *tools.Registry) (*ToolBridgeServer, error) {
	var rawTok [16]byte
	_, _ = rand.Read(rawTok[:])
	token := hex.EncodeToString(rawTok[:])

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}

	b := &ToolBridgeServer{
		registry: registry,
		token:    token,
		listener: ln,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", b.handleMCP)
	b.srv = &http.Server{Handler: mux}
	go func() {
		_ = b.srv.Serve(ln)
	}()
	return b, nil
}

func (b *ToolBridgeServer) URL() string   { return "http://" + b.listener.Addr().String() + "/mcp" }
func (b *ToolBridgeServer) Token() string { return b.token }

func (b *ToolBridgeServer) Close() error {
	if b.srv != nil {
		return b.srv.Shutdown(context.Background())
	}
	return nil
}

func (b *ToolBridgeServer) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+b.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	writeResp := func(result any, errMsg string) {
		w.Header().Set("Content-Type", "application/json")
		env := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if errMsg != "" {
			env["error"] = map[string]any{"code": -32000, "message": errMsg}
		} else {
			env["result"] = result
		}
		_ = json.NewEncoder(w).Encode(env)
	}

	switch req.Method {
	case "initialize":
		writeResp(map[string]any{
			"protocolVersion": "2024-11-05",
			"serverInfo":      map[string]string{"name": "loki-mcp-bridge", "version": "1.0.0"},
			"capabilities":    map[string]any{"tools": map[string]any{}},
		}, "")
	case "tools/list":
		defs := b.registry.Definitions()
		out := make([]map[string]any, 0, len(defs))
		for _, d := range defs {
			out = append(out, map[string]any{
				"name":        d.Name,
				"description": d.Description,
				"inputSchema": d.InputSchema,
			})
		}
		writeResp(map[string]any{"tools": out}, "")
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			writeResp(nil, fmt.Sprintf("invalid params: %v", err))
			return
		}
		res := b.registry.Execute(r.Context(), agent.ToolUseCall{
			ID:        strings.TrimSpace(fmt.Sprint(req.ID)),
			Name:      p.Name,
			InputJSON: p.Arguments,
		})
		writeResp(map[string]any{
			"content": []map[string]string{{"type": "text", "text": res.Content}},
			"isError": res.IsError,
		}, "")
	default:
		writeResp(nil, "method not found: "+req.Method)
	}
}
