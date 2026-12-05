package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

const maxGrepMatches = 50

// GrepTool searches files using ripgrep (rg --json) with a Go regexp fallback.
type GrepTool struct {
	workDir string
}

func NewGrepTool(workDir string) *GrepTool { return &GrepTool{workDir: workDir} }
func (t *GrepTool) Name() string           { return "grep" }
func (t *GrepTool) Description() string {
	return "Search files with regex via ripgrep (rg --json), capped at 50 matches."
}
func (t *GrepTool) IsSafe() bool { return true }
func (t *GrepTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"pattern": {"type": "string", "description": "Regular expression pattern"},
			"path": {"type": "string", "description": "Directory or file to search"}
		},
		"required": ["pattern"]
	}`)
}

func (t *GrepTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("grep: invalid input: %w", err)
	}
	if strings.TrimSpace(in.Pattern) == "" {
		return "", fmt.Errorf("grep: pattern is required")
	}

	target := resolvePath(t.workDir, in.Path)

	if rgPath, err := exec.LookPath("rg"); err == nil {
		return runRipgrep(ctx, rgPath, in.Pattern, target)
	}
	return runGoGrep(ctx, in.Pattern, target)
}

type rgJSONEvent struct {
	Type string `json:"type"`
	Data struct {
		Path struct {
			Text string `json:"text"`
		} `json:"path"`
		LineNumber int `json:"line_number"`
		Lines      struct {
			Text string `json:"text"`
		} `json:"lines"`
	} `json:"data"`
}

func runRipgrep(ctx context.Context, rgPath, pattern, target string) (string, error) {
	cmd := exec.CommandContext(ctx, rgPath, "--json", "--max-count", "50", pattern, target)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			// Exit code 1 means no matches found.
			return "", nil
		}
		if stdout.Len() == 0 {
			return "", fmt.Errorf("grep: rg failed: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
	}

	var results []string
	scanner := bufio.NewScanner(&stdout)
	for scanner.Scan() {
		var ev rgJSONEvent
		if json.Unmarshal(scanner.Bytes(), &ev) != nil || ev.Type != "match" {
			continue
		}
		lineText := strings.TrimSpace(ev.Data.Lines.Text)
		results = append(results, fmt.Sprintf("%s:%d: %s", ev.Data.Path.Text, ev.Data.LineNumber, lineText))
		if len(results) >= maxGrepMatches {
			break
		}
	}
	return strings.Join(results, "\n"), nil
}

func runGoGrep(ctx context.Context, pattern, target string) (string, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", fmt.Errorf("grep: invalid regex: %w", err)
	}

	var results []string
	walkErr := filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		for idx, line := range lines {
			if re.MatchString(line) {
				results = append(results, fmt.Sprintf("%s:%d: %s", p, idx+1, strings.TrimSpace(line)))
				if len(results) >= maxGrepMatches {
					return filepath.SkipAll
				}
			}
		}
		return nil
	})
	if walkErr != nil && walkErr != filepath.SkipAll {
		return "", fmt.Errorf("grep: %w", walkErr)
	}
	return strings.Join(results, "\n"), nil
}
