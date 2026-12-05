package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lokeshgoel177/loki/internal/agent"
)

func TestRegistryAndTools(t *testing.T) {
	dir := t.TempDir()
	reg := NewDefaultRegistry(dir)

	if !reg.IsSafe("read_file") || !reg.IsSafe("glob") || !reg.IsSafe("grep") || !reg.IsSafe("list_dir") {
		t.Fatalf("expected read-only tools to be marked safe")
	}
	if reg.IsSafe("edit_file") || reg.IsSafe("write_file") || reg.IsSafe("bash") {
		t.Fatalf("expected mutating tools to be marked unsafe")
	}
	if len(reg.Definitions()) != 7 {
		t.Fatalf("expected 7 tool definitions, got %d", len(reg.Definitions()))
	}

	// WriteTool with nested directory scaffolding
	res := reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "1",
		Name:      "write_file",
		InputJSON: json.RawMessage(`{"path":"sub/hello.txt","content":"line1\nline2\nline3\n"}`),
	})
	if res.IsError {
		t.Fatalf("write_file failed: %s", res.Content)
	}

	// ReadTool with line slicing
	res = reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "2",
		Name:      "read_file",
		InputJSON: json.RawMessage(`{"path":"sub/hello.txt","start_line":2,"end_line":3}`),
	})
	if res.IsError || !strings.Contains(res.Content, "2: line2") || strings.Contains(res.Content, "1: line1") {
		t.Fatalf("unexpected read_file output: %+v", res)
	}

	// EditTool uniqueness validation and replacement
	res = reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "3",
		Name:      "edit_file",
		InputJSON: json.RawMessage(`{"path":"sub/hello.txt","old_string":"line2","new_string":"lineTWO"}`),
	})
	if res.IsError {
		t.Fatalf("edit_file failed: %s", res.Content)
	}

	data, err := os.ReadFile(filepath.Join(dir, "sub", "hello.txt"))
	if err != nil || !strings.Contains(string(data), "lineTWO") {
		t.Fatalf("expected updated file, got %q (err=%v)", string(data), err)
	}

	// EditTool error on non-existent match
	res = reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "4",
		Name:      "edit_file",
		InputJSON: json.RawMessage(`{"path":"sub/hello.txt","old_string":"does_not_exist","new_string":"x"}`),
	})
	if !res.IsError {
		t.Fatalf("expected edit_file to fail when old_string not found")
	}

	// GlobTool
	res = reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "5",
		Name:      "glob",
		InputJSON: json.RawMessage(`{"pattern":"*.txt"}`),
	})
	if res.IsError || !strings.Contains(res.Content, "sub/hello.txt") {
		t.Fatalf("unexpected glob output: %+v", res)
	}

	// ListTool
	res = reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "6",
		Name:      "list_dir",
		InputJSON: json.RawMessage(`{"depth":2}`),
	})
	if res.IsError || !strings.Contains(res.Content, "sub/") {
		t.Fatalf("unexpected list_dir output: %+v", res)
	}

	// GrepTool
	res = reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "7",
		Name:      "grep",
		InputJSON: json.RawMessage(`{"pattern":"lineTWO"}`),
	})
	if res.IsError || !strings.Contains(res.Content, "lineTWO") {
		t.Fatalf("unexpected grep output: %+v", res)
	}

	// BashTool
	res = reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "8",
		Name:      "bash",
		InputJSON: json.RawMessage(`{"command":"echo loki_ok"}`),
	})
	if res.IsError || !strings.Contains(res.Content, "loki_ok") {
		t.Fatalf("unexpected bash output: %+v", res)
	}
}
