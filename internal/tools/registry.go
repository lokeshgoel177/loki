package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"sync"

	"github.com/lokeshgoel177/loki/internal/agent"
)

// Tool defines a stateless built-in tool.
type Tool interface {
	Name() string
	Description() string
	InputSchema() json.RawMessage
	IsSafe() bool
	Execute(ctx context.Context, input json.RawMessage) (string, error)
}

// Registry stores registered tools and implements agent.ToolExecutor.
type Registry struct {
	mu    sync.RWMutex
	tools map[string]Tool
}

// NewRegistry creates an empty tool registry.
func NewRegistry() *Registry {
	return &Registry{
		tools: make(map[string]Tool),
	}
}

// NewDefaultRegistry creates a Registry pre-populated with all built-in tools
// rooted at workDir.
func NewDefaultRegistry(workDir string) *Registry {
	r := NewRegistry()
	r.Register(NewReadTool(workDir))
	r.Register(NewGlobTool(workDir))
	r.Register(NewGrepTool(workDir))
	r.Register(NewListTool(workDir))
	r.Register(NewEditTool(workDir))
	r.Register(NewWriteTool(workDir))
	r.Register(NewBashTool(workDir, 0))
	return r
}

// Register adds or replaces a tool in the registry.
func (r *Registry) Register(t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools[t.Name()] = t
}

// Definitions returns sorted agent.ToolDefinition schemas for all registered tools.
func (r *Registry) Definitions() []agent.ToolDefinition {
	r.mu.RLock()
	defer r.mu.RUnlock()

	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	sort.Strings(names)

	defs := make([]agent.ToolDefinition, 0, len(names))
	for _, name := range names {
		t := r.tools[name]
		defs = append(defs, agent.ToolDefinition{
			Name:        t.Name(),
			Description: t.Description(),
			InputSchema: t.InputSchema(),
		})
	}
	return defs
}

// IsSafe reports whether the named tool is read-only / non-destructive.
func (r *Registry) IsSafe(toolName string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[toolName]
	return ok && t.IsSafe()
}

// Execute dispatches a ToolUseCall to the matching registered tool.
func (r *Registry) Execute(ctx context.Context, call agent.ToolUseCall) agent.ToolResult {
	r.mu.RLock()
	t, ok := r.tools[call.Name]
	r.mu.RUnlock()

	if !ok {
		return agent.ToolResult{
			ToolUseID: call.ID,
			Content:   fmt.Sprintf("unknown tool: %s", call.Name),
			IsError:   true,
		}
	}

	out, err := t.Execute(ctx, call.InputJSON)
	if err != nil {
		return agent.ToolResult{
			ToolUseID: call.ID,
			Content:   err.Error(),
			IsError:   true,
		}
	}

	return agent.ToolResult{
		ToolUseID: call.ID,
		Content:   out,
		IsError:   false,
	}
}

// resolvePath resolves p relative to workDir if p is not already absolute.
func resolvePath(workDir, p string) string {
	if p == "" {
		return workDir
	}
	if filepath.IsAbs(p) || workDir == "" {
		return filepath.Clean(p)
	}
	return filepath.Clean(filepath.Join(workDir, p))
}
