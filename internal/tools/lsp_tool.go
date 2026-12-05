package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lokeshgoel177/loki/internal/lsp"
)

// LspTool exposes semantic code-intelligence queries powered by agentd's shared LSP Manager.
type LspTool struct {
	workDir string
	mgr     *lsp.Manager
}

// NewLspTool constructs an LspTool backed by a shared *lsp.Manager.
func NewLspTool(workDir string, mgr *lsp.Manager) *LspTool {
	return &LspTool{workDir: workDir, mgr: mgr}
}

func (t *LspTool) Name() string { return "lsp" }
func (t *LspTool) Description() string {
	return "Query a language server for semantic intelligence: goToDefinition, findReferences, hover, documentSymbol, workspaceSymbol, goToImplementation, incomingCalls, outgoingCalls."
}
func (t *LspTool) IsSafe() bool { return true }

func (t *LspTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"operation": {
				"type": "string",
				"enum": ["goToDefinition", "findReferences", "hover", "documentSymbol", "workspaceSymbol", "goToImplementation", "incomingCalls", "outgoingCalls"]
			},
			"file_path": {"type": "string", "description": "File path to inspect"},
			"line": {"type": "integer", "description": "0-based line number (or 1-based converted when line >= 1)"},
			"character": {"type": "integer", "description": "0-based character column"},
			"query": {"type": "string", "description": "Symbol query string for workspaceSymbol"}
		},
		"required": ["operation", "file_path"]
	}`)
}

func (t *LspTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if t.mgr == nil {
		return "", fmt.Errorf("lsp: language server manager unavailable")
	}
	var in struct {
		Operation string `json:"operation"`
		FilePath  string `json:"file_path"`
		Line      int    `json:"line"`
		Character int    `json:"character"`
		Query     string `json:"query"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("lsp: invalid input: %w", err)
	}
	if strings.TrimSpace(in.FilePath) == "" {
		return "", fmt.Errorf("lsp: file_path is required")
	}

	target := resolvePath(t.workDir, in.FilePath)
	c, err := t.mgr.GetOrStart(ctx, t.workDir, target)
	if err != nil {
		return "", fmt.Errorf("lsp: start server: %w", err)
	}
	if c == nil {
		return fmt.Sprintf("No language server configured or installed for %s", target), nil
	}

	res, err := c.Query(ctx, in.Operation, target, in.Line, in.Character, in.Query)
	if err != nil {
		return "", err
	}
	return string(res), nil
}
