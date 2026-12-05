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

// PostWriteHook runs synchronously after a mutating file tool (edit_file, write_file, multi_edit)
// succeeds and returns optional formatted feedback (e.g. formatter status or LSP diagnostics).
type PostWriteHook func(ctx context.Context, filePath string) string

// Registry stores registered tools and implements agent.ToolExecutor.
type Registry struct {
	mu             sync.RWMutex
	workDir        string
	tools          map[string]Tool
	postWriteHooks []PostWriteHook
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
	r := &Registry{
		workDir: workDir,
		tools:   make(map[string]Tool),
	}
	r.Register(NewReadTool(workDir))
	r.Register(NewGlobTool(workDir))
	r.Register(NewGrepTool(workDir))
	r.Register(NewListTool(workDir))
	r.Register(NewEditTool(workDir))
	r.Register(NewWriteTool(workDir))
	r.Register(NewBashTool(workDir, 0))
	return r
}

// NewExpandedRegistry creates a Registry pre-populated with all built-in tools plus
// Milestone 8.2 expanded utilities (multi_edit, web_fetch, web_search, todo_write/read).
func NewExpandedRegistry(workDir string, todoStore *TodoStore) *Registry {
	r := NewDefaultRegistry(workDir)
	r.Register(NewMultiEditTool(workDir))
	r.Register(NewWebFetchTool(nil))
	r.Register(NewWebSearchTool(nil))
	if todoStore != nil {
		r.Register(NewTodoWriteTool(todoStore))
		r.Register(NewTodoReadTool(todoStore))
	}
	return r
}

// Register adds or replaces a tool in the registry.
func (r *Registry) Register(t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools[t.Name()] = t
}

// AddPostWriteHook registers a callback invoked after successful file mutations.
func (r *Registry) AddPostWriteHook(fn PostWriteHook) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.postWriteHooks = append(r.postWriteHooks, fn)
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
	hooks := append([]PostWriteHook(nil), r.postWriteHooks...)
	workDir := r.workDir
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

	if len(hooks) > 0 && (call.Name == "edit_file" || call.Name == "write_file" || call.Name == "multi_edit") {
		var target struct {
			Path  string          `json:"path"`
			Paths []string        `json:"paths"`
			Edits []MultiEditHunk `json:"edits"`
		}
		if json.Unmarshal(call.InputJSON, &target) == nil {
			seen := make(map[string]bool)
			var paths []string
			add := func(p string) {
				if p == "" {
					return
				}
				abs := resolvePath(workDir, p)
				if !seen[abs] {
					seen[abs] = true
					paths = append(paths, abs)
				}
			}
			add(target.Path)
			for _, p := range target.Paths {
				add(p)
			}
			for _, h := range target.Edits {
				add(h.Path)
			}
			for _, p := range paths {
				for _, hook := range hooks {
					if msg := hook(ctx, p); msg != "" {
						out += "\n" + msg
					}
				}
			}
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
