package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// FormatterRule maps file extensions to a transient spawn-and-die formatter command.
type FormatterRule struct {
	Extensions []string `json:"extensions"`
	Command    string   `json:"command"`
	Args       []string `json:"args,omitempty"` // "{file}" replaced with target path, or appended if absent
	Disabled   bool     `json:"disabled,omitempty"`
}

var defaultFormatters = []FormatterRule{
	{Extensions: []string{".go"}, Command: "gofmt", Args: []string{"-w", "{file}"}},
	{Extensions: []string{".rs"}, Command: "rustfmt", Args: []string{"{file}"}},
	{Extensions: []string{".py"}, Command: "ruff", Args: []string{"format", "{file}"}},
	{Extensions: []string{".ts", ".tsx", ".js", ".jsx"}, Command: "prettier", Args: []string{"--write", "{file}"}},
}

// FormatterRunner runs configured auto-formatters transiently after approved file edits.
type FormatterRunner struct {
	rules    map[string]FormatterRule
	lookPath func(string) (string, error)
}

// NewFormatterRunner loads default rules and optional overrides from <configDir>/formatters.json.
func NewFormatterRunner(configDir string) *FormatterRunner {
	r := &FormatterRunner{
		rules:    make(map[string]FormatterRule),
		lookPath: exec.LookPath,
	}
	for _, rule := range defaultFormatters {
		r.AddRule(rule)
	}
	if configDir != "" {
		path := filepath.Join(configDir, "formatters.json")
		if raw, err := os.ReadFile(path); err == nil {
			var custom []FormatterRule
			if json.Unmarshal(raw, &custom) == nil {
				for _, rule := range custom {
					r.AddRule(rule)
				}
			}
		}
	}
	return r
}

// AddRule registers a formatter rule for its extensions.
func (f *FormatterRunner) AddRule(rule FormatterRule) {
	for _, ext := range rule.Extensions {
		f.rules[strings.ToLower(ext)] = rule
	}
}

// FormatFile executes the matching formatter if available on PATH and returns status feedback.
func (f *FormatterRunner) FormatFile(ctx context.Context, filePath string) string {
	ext := strings.ToLower(filepath.Ext(filePath))
	rule, ok := f.rules[ext]
	if !ok || rule.Disabled || rule.Command == "" {
		return ""
	}
	if _, err := f.lookPath(rule.Command); err != nil {
		return ""
	}

	args := make([]string, 0, len(rule.Args)+1)
	replaced := false
	for _, a := range rule.Args {
		if strings.Contains(a, "{file}") {
			a = strings.ReplaceAll(a, "{file}", filePath)
			replaced = true
		}
		args = append(args, a)
	}
	if !replaced {
		args = append(args, filePath)
	}

	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, rule.Command, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Sprintf("[formatter %s warning] %v: %s", rule.Command, err, strings.TrimSpace(string(out)))
	}
	return fmt.Sprintf("[formatted with %s]", rule.Command)
}
