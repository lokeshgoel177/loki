package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MultiEditHunk defines a single exact-replacement operation on a target path.
type MultiEditHunk struct {
	Path      string `json:"path"`
	OldString string `json:"old_string"`
	NewString string `json:"new_string"`
}

// MultiEditTool performs an atomic multi-hunk / multi-file exact replacement transaction.
// Every hunk is validated against staged file buffers before writing anything to disk.
type MultiEditTool struct {
	workDir string
}

// NewMultiEditTool constructs a MultiEditTool rooted at workDir.
func NewMultiEditTool(workDir string) *MultiEditTool {
	return &MultiEditTool{workDir: workDir}
}

func (t *MultiEditTool) Name() string { return "multi_edit" }
func (t *MultiEditTool) Description() string {
	return "Atomically apply multiple exact string replacements across one or more files. Validates all matches before writing."
}
func (t *MultiEditTool) IsSafe() bool { return false }
func (t *MultiEditTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"edits": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"path": {"type": "string"},
						"old_string": {"type": "string"},
						"new_string": {"type": "string"}
					},
					"required": ["path", "old_string", "new_string"]
				}
			}
		},
		"required": ["edits"]
	}`)
}

func (t *MultiEditTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		Edits []MultiEditHunk `json:"edits"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("multi_edit: invalid input: %w", err)
	}
	if len(in.Edits) == 0 {
		return "", fmt.Errorf("multi_edit: at least one edit hunk is required")
	}

	originals := make(map[string][]byte)
	staged := make(map[string]string)
	var order []string

	for i, h := range in.Edits {
		if strings.TrimSpace(h.Path) == "" || h.OldString == "" {
			return "", fmt.Errorf("multi_edit: edit[%d] requires path and old_string", i)
		}
		abs := resolvePath(t.workDir, h.Path)
		content, loaded := staged[abs]
		if !loaded {
			rawBytes, err := os.ReadFile(abs)
			if err != nil {
				return "", fmt.Errorf("multi_edit: edit[%d] read %q: %w", i, h.Path, err)
			}
			originals[abs] = rawBytes
			content = strings.ReplaceAll(string(rawBytes), "\r\n", "\n")
			order = append(order, abs)
		}

		oldNorm := strings.ReplaceAll(h.OldString, "\r\n", "\n")
		newNorm := strings.ReplaceAll(h.NewString, "\r\n", "\n")
		count := strings.Count(content, oldNorm)
		if count == 0 {
			return "", fmt.Errorf("multi_edit: edit[%d] old_string not found in %q", i, h.Path)
		}
		if count > 1 {
			return "", fmt.Errorf("multi_edit: edit[%d] old_string matched %d times in %q (must be unique)", i, count, h.Path)
		}
		staged[abs] = strings.Replace(content, oldNorm, newNorm, 1)
	}

	// Commit staged writes cleanly with rollback on I/O failure.
	var written []string
	for _, abs := range order {
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			rollbackWrites(written, originals)
			return "", err
		}
		if err := os.WriteFile(abs, []byte(staged[abs]), 0o644); err != nil {
			rollbackWrites(written, originals)
			return "", fmt.Errorf("multi_edit: write %q: %w", abs, err)
		}
		written = append(written, abs)
	}

	return fmt.Sprintf("multi_edit applied %d edits across %d file(s)", len(in.Edits), len(order)), nil
}

func rollbackWrites(paths []string, originals map[string][]byte) {
	for _, p := range paths {
		if orig, ok := originals[p]; ok {
			_ = os.WriteFile(p, orig, 0o644)
		}
	}
}
