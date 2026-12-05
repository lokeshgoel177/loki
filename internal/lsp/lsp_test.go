package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLSPClient_HandshakeQueryDiagnosticsAndIdleEviction(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	dir := t.TempDir()
	sampleFile := filepath.Join(dir, "main.go")
	if err := os.WriteFile(sampleFile, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Mock in-memory LSP server goroutine
	go func() {
		defer s2cW.Close()
		br := bufio.NewReader(c2sR)
		for {
			raw, err := readLSPFrame(br)
			if err != nil {
				return
			}
			var req rpcMessage
			if json.Unmarshal(raw, &req) != nil {
				continue
			}
			if req.ID != nil {
				switch req.Method {
				case "initialize":
					_ = WriteLSPFrame(s2cW, map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": map[string]any{"capabilities": map[string]any{}}})
				case "textDocument/hover":
					_ = WriteLSPFrame(s2cW, map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": map[string]any{"contents": "func main()"}})
				default:
					_ = WriteLSPFrame(s2cW, map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": []any{}})
				}
			} else if req.Method == "textDocument/didOpen" {
				_ = WriteLSPFrame(s2cW, map[string]any{
					"jsonrpc": "2.0",
					"method":  "textDocument/publishDiagnostics",
					"params": map[string]any{
						"uri": FileURI(sampleFile),
						"diagnostics": []map[string]any{{
							"severity": 1,
							"message":  "undefined: foo",
							"range":    map[string]any{"start": map[string]int{"line": 1, "character": 5}},
						}},
					},
				})
			}
		}
	}()

	client := NewStreamClient(nil, c2sW, s2cR)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if err := client.Initialize(ctx, dir); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}

	hoverRes, err := client.Query(ctx, "hover", sampleFile, 1, 5, "")
	if err != nil || !strings.Contains(string(hoverRes), "func main()") {
		t.Fatalf("hover failed: %s err=%v", string(hoverRes), err)
	}

	diags, err := client.SyncAndCollectDiagnostics(ctx, sampleFile, 500*time.Millisecond)
	if err != nil || len(diags) != 1 || diags[0].Message != "undefined: foo" {
		t.Fatalf("diagnostics = %+v err=%v", diags, err)
	}

	mgr := NewManager("", 100*time.Millisecond)
	mgr.mu.Lock()
	mgr.clients["go|"+filepath.Clean(dir)] = client
	mgr.mu.Unlock()
	client.SetLastUsedForTest(time.Now().Add(-time.Second))
	if evicted := mgr.EvictIdle(); evicted != 1 {
		t.Fatalf("expected 1 evicted LSP client, got %d", evicted)
	}
}
