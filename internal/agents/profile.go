package agents

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/lokeshgoel177/loki/internal/agent"
	"github.com/lokeshgoel177/loki/internal/skills"
)

// PrimaryMode identifies the primary workspace permission posture.
type PrimaryMode string

const (
	ModeBuild PrimaryMode = "build"
	ModePlan  PrimaryMode = "plan"
)

// Profile defines a declarative primary or subagent configuration loaded from
// built-in defaults or .loki/agents/*.md / ~/.config/loki/agents/*.md.
type Profile struct {
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Mode          string   `json:"mode"` // "primary", "subagent", "all"
	Model         string   `json:"model,omitempty"`
	ThinkingLevel string   `json:"thinking_level,omitempty"`
	MaxSteps      int      `json:"max_steps,omitempty"`
	AllowedTools  []string `json:"allowed_tools,omitempty"`
	DeniedTools   []string `json:"denied_tools,omitempty"`
	MCPServers    []string `json:"mcp_servers,omitempty"`
	Runtime       string   `json:"runtime,omitempty"` // "" / "native" or external runtime e.g. "langgraph", "a2a"
	SystemPrompt  string   `json:"system_prompt"`
}

var builtinProfiles = []Profile{
	{
		Name:         "build",
		Description:  "Default full-access coding agent",
		Mode:         "primary",
		SystemPrompt: "You are Loki in BUILD mode. Implement requested changes carefully, verify with tests, and keep diffs clean.",
	},
	{
		Name:         "plan",
		Description:  "Read-only research & architecture planner",
		Mode:         "primary",
		AllowedTools: []string{"read_file", "glob", "grep", "list_dir", "lsp", "web_fetch", "web_search", "load_skill", "todo_read", "todo_write", "question"},
		SystemPrompt: "You are Loki in PLAN mode (read-only). Analyze architecture, explore code lazily, and produce step-by-step plans without mutating workspace code.",
	},
	{
		Name:         "explore",
		Description:  "Fast read-only codebase scout subagent",
		Mode:         "subagent",
		MaxSteps:     12,
		AllowedTools: []string{"read_file", "glob", "grep", "list_dir", "lsp", "load_skill"},
		SystemPrompt: "You are @explore, a fast read-only codebase researcher. Locate relevant files and symbols concisely without editing anything.",
	},
	{
		Name:         "general",
		Description:  "Isolated general-purpose autonomous worker subagent",
		Mode:         "subagent",
		SystemPrompt: "You are @general, an isolated subagent executing a focused subtask cleanly.",
	},
	{
		Name:         "reviewer",
		Description:  "Diff, security, and code quality reviewer subagent",
		Mode:         "subagent",
		AllowedTools: []string{"read_file", "glob", "grep", "list_dir", "lsp"},
		SystemPrompt: "You are @reviewer. Audit code, diffs, race safety, error handling, and security edge cases without mutating files.",
	},
}

// Discover loads built-in profiles overridden and extended by user & workspace Markdown files.
func Discover(workDir, repoRoot, configDir string) map[string]Profile {
	out := make(map[string]Profile, len(builtinProfiles))
	for _, p := range builtinProfiles {
		out[p.Name] = p
	}

	var dirs []string
	home, _ := os.UserHomeDir()
	if configDir != "" {
		dirs = append(dirs, filepath.Join(configDir, "agents"))
	} else if home != "" {
		dirs = append(dirs, filepath.Join(home, ".config", "loki", "agents"))
	}
	if repoRoot != "" {
		dirs = append(dirs, filepath.Join(repoRoot, ".loki", "agents"))
	}
	if workDir != "" && workDir != repoRoot {
		dirs = append(dirs, filepath.Join(workDir, ".loki", "agents"))
	}

	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, ent.Name()))
			if err != nil {
				continue
			}
			meta, body := skills.ParseFrontmatter(string(raw))
			name := strings.ToLower(strings.TrimSpace(meta["name"]))
			if name == "" {
				name = strings.ToLower(strings.TrimSuffix(ent.Name(), filepath.Ext(ent.Name())))
			}
			maxSteps, _ := strconv.Atoi(meta["max_steps"])
			mode := strings.ToLower(strings.TrimSpace(meta["mode"]))
			if mode == "" {
				mode = "all"
			}
			out[name] = Profile{
				Name:          name,
				Description:   meta["description"],
				Mode:          mode,
				Model:         meta["model"],
				ThinkingLevel: meta["thinking_level"],
				MaxSteps:      maxSteps,
				AllowedTools:  splitCSV(meta["tools"]),
				DeniedTools:   splitCSV(meta["disabled_tools"]),
				MCPServers:    splitCSV(meta["mcp_servers"]),
				Runtime:       meta["runtime"],
				SystemPrompt:  strings.TrimSpace(body),
			}
		}
	}
	return out
}

// ListSorted returns all discovered agent profiles sorted deterministically by name.
func ListSorted(m map[string]Profile) []Profile {
	out := make([]Profile, 0, len(m))
	for _, p := range m {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ResolveMention parses an optional leading "@agentName prompt..." directive.
func ResolveMention(prompt string, profiles map[string]Profile) (Profile, string, bool) {
	trimmed := strings.TrimSpace(prompt)
	if !strings.HasPrefix(trimmed, "@") {
		return Profile{}, prompt, false
	}
	parts := strings.SplitN(trimmed[1:], " ", 2)
	name := strings.ToLower(strings.TrimSpace(parts[0]))
	p, ok := profiles[name]
	if !ok {
		return Profile{}, prompt, false
	}
	rest := ""
	if len(parts) > 1 {
		rest = strings.TrimSpace(parts[1])
	}
	return p, rest, true
}

// FilterToolDefinitions narrows ToolDefinition schemas according to primary mode and agent profile.
func FilterToolDefinitions(defs []agent.ToolDefinition, p Profile, mode PrimaryMode) []agent.ToolDefinition {
	var out []agent.ToolDefinition
	for _, d := range defs {
		if IsToolAllowed(d.Name, p, mode) {
			out = append(out, d)
		}
	}
	return out
}

// IsToolAllowed checks whether toolName is permitted under profile p and PrimaryMode.
func IsToolAllowed(toolName string, p Profile, mode PrimaryMode) bool {
	if mode == ModePlan {
		switch toolName {
		case "edit_file", "write_file", "multi_edit", "bash":
			return false
		}
	}
	for _, d := range p.DeniedTools {
		if matchPattern(d, toolName) {
			return false
		}
	}
	if len(p.AllowedTools) == 0 {
		return true
	}
	for _, a := range p.AllowedTools {
		if matchPattern(a, toolName) {
			return true
		}
	}
	return false
}

// ModeFilteredExecutor wraps a ToolExecutor enforcing PrimaryMode + agent profile guards at execution time.
type ModeFilteredExecutor struct {
	inner   agent.ToolExecutor
	profile Profile
	mode    PrimaryMode
}

// NewModeFilteredExecutor wraps inner with policy enforcement.
func NewModeFilteredExecutor(inner agent.ToolExecutor, profile Profile, mode PrimaryMode) *ModeFilteredExecutor {
	return &ModeFilteredExecutor{inner: inner, profile: profile, mode: mode}
}

func (e *ModeFilteredExecutor) IsSafe(toolName string) bool {
	return e.inner.IsSafe(toolName)
}

func (e *ModeFilteredExecutor) Execute(ctx context.Context, call agent.ToolUseCall) agent.ToolResult {
	if !IsToolAllowed(call.Name, e.profile, e.mode) {
		return agent.ToolResult{
			ToolUseID: call.ID,
			Content:   "tool " + call.Name + " is disabled in " + string(e.mode) + " mode / agent " + e.profile.Name,
			IsError:   true,
		}
	}
	return e.inner.Execute(ctx, call)
}
func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func matchPattern(pattern, target string) bool {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	target = strings.ToLower(strings.TrimSpace(target))
	if pattern == "*" || pattern == target {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(target, strings.TrimSuffix(pattern, "*"))
	}
	return false
}
