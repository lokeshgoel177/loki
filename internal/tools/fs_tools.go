package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	maxReadLines = 500
	maxReadBytes = 40 * 1024 // 40KB
	maxGlobHits  = 100
)

// --- ReadTool ---

type ReadTool struct {
	workDir string
}

func NewReadTool(workDir string) *ReadTool { return &ReadTool{workDir: workDir} }
func (t *ReadTool) Name() string           { return "read_file" }
func (t *ReadTool) Description() string {
	return "Read a file with optional 1-based start_line and end_line slicing (capped at 500 lines or 40KB)."
}
func (t *ReadTool) IsSafe() bool { return true }
func (t *ReadTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string", "description": "File path to read"},
			"start_line": {"type": "integer", "description": "1-based start line"},
			"end_line": {"type": "integer", "description": "1-based end line (inclusive)"}
		},
		"required": ["path"]
	}`)
}

func (t *ReadTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("read_file: invalid input: %w", err)
	}
	if strings.TrimSpace(in.Path) == "" {
		return "", fmt.Errorf("read_file: path is required")
	}

	target := resolvePath(t.workDir, in.Path)
	data, err := os.ReadFile(target)
	if err != nil {
		return "", fmt.Errorf("read_file: %w", err)
	}

	normalized := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	start := 1
	if in.StartLine > 0 {
		start = in.StartLine
	}
	end := len(lines)
	if in.EndLine > 0 && in.EndLine < end {
		end = in.EndLine
	}
	if start > len(lines) {
		return "", nil
	}
	if end < start {
		return "", fmt.Errorf("read_file: end_line (%d) < start_line (%d)", end, start)
	}

	var b strings.Builder
	linesWritten := 0
	truncated := false
	for i := start - 1; i < end; i++ {
		if linesWritten >= maxReadLines {
			truncated = true
			break
		}
		line := fmt.Sprintf("%d: %s\n", i+1, lines[i])
		if b.Len()+len(line) > maxReadBytes {
			truncated = true
			break
		}
		b.WriteString(line)
		linesWritten++
	}
	if truncated {
		b.WriteString(fmt.Sprintf("[truncated at %d lines / %d bytes]\n", linesWritten, b.Len()))
	}
	return b.String(), nil
}

// --- GlobTool ---

type GlobTool struct {
	workDir string
}

func NewGlobTool(workDir string) *GlobTool { return &GlobTool{workDir: workDir} }
func (t *GlobTool) Name() string           { return "glob" }
func (t *GlobTool) Description() string {
	return "Find files matching a glob pattern (capped at 100 results)."
}
func (t *GlobTool) IsSafe() bool { return true }
func (t *GlobTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"pattern": {"type": "string", "description": "Glob pattern (e.g. *.go or **/*.go)"},
			"path": {"type": "string", "description": "Base directory to search"}
		},
		"required": ["pattern"]
	}`)
}

func (t *GlobTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("glob: invalid input: %w", err)
	}
	if strings.TrimSpace(in.Pattern) == "" {
		return "", fmt.Errorf("glob: pattern is required")
	}

	root := resolvePath(t.workDir, in.Path)
	pattern := filepath.ToSlash(in.Pattern)
	// Support "**/*.ext" by matching base name when prefixed with "**/".
	baseOnly := strings.HasPrefix(pattern, "**/")
	if baseOnly {
		pattern = strings.TrimPrefix(pattern, "**/")
	}

	var matches []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}

		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)

		candidate := relSlash
		if baseOnly || !strings.Contains(pattern, "/") {
			candidate = d.Name()
		}

		matched, err := filepath.Match(pattern, candidate)
		if err != nil {
			return err
		}
		if matched {
			matches = append(matches, relSlash)
			if len(matches) >= maxGlobHits {
				return filepath.SkipAll
			}
		}
		return nil
	})
	if err != nil && err != filepath.SkipAll {
		return "", fmt.Errorf("glob: %w", err)
	}

	sort.Strings(matches)
	return strings.Join(matches, "\n"), nil
}

// --- ListTool ---

type ListTool struct {
	workDir string
}

func NewListTool(workDir string) *ListTool { return &ListTool{workDir: workDir} }
func (t *ListTool) Name() string           { return "list_dir" }
func (t *ListTool) Description() string {
	return "List directory contents up to a configurable depth limit."
}
func (t *ListTool) IsSafe() bool { return true }
func (t *ListTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string", "description": "Directory path"},
			"depth": {"type": "integer", "description": "Max traversal depth (default 2)"}
		}
	}`)
}

func (t *ListTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		Path  string `json:"path"`
		Depth int    `json:"depth"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", fmt.Errorf("list_dir: invalid input: %w", err)
		}
	}
	if in.Depth <= 0 {
		in.Depth = 2
	}

	root := resolvePath(t.workDir, in.Path)
	var b strings.Builder

	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		depth := strings.Count(relSlash, "/") + 1
		if depth > in.Depth {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			b.WriteString(relSlash + "/ (skipped)\n")
			return filepath.SkipDir
		}
		if d.IsDir() {
			entries, _ := os.ReadDir(p)
			b.WriteString(fmt.Sprintf("%s/ (%d items)\n", relSlash, len(entries)))
		} else {
			info, err := d.Info()
			if err == nil {
				b.WriteString(fmt.Sprintf("%s (%d bytes)\n", relSlash, info.Size()))
			} else {
				b.WriteString(relSlash + "\n")
			}
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("list_dir: %w", err)
	}
	return b.String(), nil
}

// --- EditTool ---

type EditTool struct {
	workDir string
}

func NewEditTool(workDir string) *EditTool { return &EditTool{workDir: workDir} }
func (t *EditTool) Name() string           { return "edit_file" }
func (t *EditTool) Description() string {
	return "Replace an exact unique old_string with new_string using atomic file writes."
}
func (t *EditTool) IsSafe() bool { return false }
func (t *EditTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string"},
			"old_string": {"type": "string"},
			"new_string": {"type": "string"}
		},
		"required": ["path", "old_string", "new_string"]
	}`)
}

func (t *EditTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		Path      string `json:"path"`
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("edit_file: invalid input: %w", err)
	}
	if strings.TrimSpace(in.Path) == "" {
		return "", fmt.Errorf("edit_file: path is required")
	}
	if in.OldString == "" {
		return "", fmt.Errorf("edit_file: old_string cannot be empty")
	}

	target := resolvePath(t.workDir, in.Path)
	data, err := os.ReadFile(target)
	if err != nil {
		return "", fmt.Errorf("edit_file: %w", err)
	}

	content := string(data)
	count := strings.Count(content, in.OldString)
	if count == 0 {
		return "", fmt.Errorf("edit_file: old_string not found in %s", in.Path)
	}
	if count > 1 {
		return "", fmt.Errorf("edit_file: old_string matched %d times in %s; must be unique", count, in.Path)
	}

	updated := strings.Replace(content, in.OldString, in.NewString, 1)
	if err := atomicWriteFile(target, []byte(updated), 0o644); err != nil {
		return "", fmt.Errorf("edit_file: %w", err)
	}
	return fmt.Sprintf("edited %s", in.Path), nil
}

// --- WriteTool ---

type WriteTool struct {
	workDir string
}

func NewWriteTool(workDir string) *WriteTool { return &WriteTool{workDir: workDir} }
func (t *WriteTool) Name() string            { return "write_file" }
func (t *WriteTool) Description() string {
	return "Atomically create or overwrite a file, scaffolding parent directories if needed."
}
func (t *WriteTool) IsSafe() bool { return false }
func (t *WriteTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string"},
			"content": {"type": "string"}
		},
		"required": ["path", "content"]
	}`)
}

func (t *WriteTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("write_file: invalid input: %w", err)
	}
	if strings.TrimSpace(in.Path) == "" {
		return "", fmt.Errorf("write_file: path is required")
	}

	target := resolvePath(t.workDir, in.Path)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", fmt.Errorf("write_file: mkdir: %w", err)
	}
	if err := atomicWriteFile(target, []byte(in.Content), 0o644); err != nil {
		return "", fmt.Errorf("write_file: %w", err)
	}
	return fmt.Sprintf("wrote %d bytes to %s", len(in.Content), in.Path), nil
}

func atomicWriteFile(target string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".loki-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}
