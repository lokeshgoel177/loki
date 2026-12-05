package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lokeshgoel177/loki/internal/agent"
	"github.com/lokeshgoel177/loki/internal/tools"
)

// TestHelperMCPProcess acts as a mock stdio MCP server when invoked by tests.
func TestHelperMCPProcess(t *testing.T) {
	if os.Getenv("LOKI_MCP_HELPER") != "1" {
		return
	}

	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req struct {
			ID     uint64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			continue
		}

		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05"}
		case "tools/list":
			result = map[string]any{
				"tools": []map[string]any{
					{
						"name":        "echo",
						"description": "Echo input text",
						"inputSchema": map[string]any{"type": "object"},
					},
				},
			}
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if msg, ok := p.Arguments["crash"].(bool); ok && msg {
				os.Exit(1)
			}
			result = map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": fmt.Sprintf("echo:%v", p.Arguments["msg"])},
				},
			}
		}

		resp, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
		fmt.Println(string(resp))
	}
	os.Exit(0)
}

func TestManager_LoadDiscoveryCallAndRestart(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	cfgJSON, _ := json.Marshal(Config{
		MCPServers: map[string]ServerConfig{
			"mock": {
				Transport: "stdio",
				Command:   os.Args[0],
				Args:      []string{"-test.run=TestHelperMCPProcess"},
				Env:       map[string]string{"LOKI_MCP_HELPER": "1"},
			},
		},
	})
	if err := os.WriteFile(cfgPath, cfgJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	reg := tools.NewRegistry()
	mgr := NewManager(20 * time.Millisecond)
	defer mgr.Close()

	if err := mgr.StartAll(cfg, reg); err != nil {
		t.Fatalf("StartAll: %v", err)
	}

	// Verify tool discovery registered mcp_mock_echo
	res := reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "1",
		Name:      "mcp_mock_echo",
		InputJSON: json.RawMessage(`{"msg":"hello_mcp"}`),
	})
	if res.IsError || res.Content != "echo:hello_mcp" {
		t.Fatalf("unexpected tool result: %+v", res)
	}

	// Trigger crash and verify resilient supervision restarts the server
	_ = reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "2",
		Name:      "mcp_mock_echo",
		InputJSON: json.RawMessage(`{"crash":true}`),
	})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Restarts("mock") >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if mgr.Restarts("mock") < 1 {
		t.Fatalf("expected MCP server to be restarted by supervisor")
	}

	// Verify tool works again after restart
	res = reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "3",
		Name:      "mcp_mock_echo",
		InputJSON: json.RawMessage(`{"msg":"after_restart"}`),
	})
	if res.IsError || res.Content != "echo:after_restart" {
		t.Fatalf("expected working tool after restart, got %+v", res)
	}
}
