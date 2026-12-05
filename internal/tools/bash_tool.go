package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const defaultBashTimeout = 30 * time.Second

// BashTool executes shell commands with process-group isolation and timeouts.
type BashTool struct {
	workDir        string
	defaultTimeout time.Duration
}

func NewBashTool(workDir string, defaultTimeout time.Duration) *BashTool {
	if defaultTimeout <= 0 {
		defaultTimeout = defaultBashTimeout
	}
	return &BashTool{
		workDir:        workDir,
		defaultTimeout: defaultTimeout,
	}
}

func (t *BashTool) Name() string { return "bash" }
func (t *BashTool) Description() string {
	return "Execute a shell command in the workspace with timeout and process-group isolation."
}
func (t *BashTool) IsSafe() bool { return false }
func (t *BashTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"command": {"type": "string", "description": "Shell command to run"},
			"timeout_ms": {"type": "integer", "description": "Optional timeout in milliseconds"}
		},
		"required": ["command"]
	}`)
}

func (t *BashTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		Command   string `json:"command"`
		TimeoutMs int    `json:"timeout_ms"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("bash: invalid input: %w", err)
	}
	if strings.TrimSpace(in.Command) == "" {
		return "", fmt.Errorf("bash: command is required")
	}

	timeout := t.defaultTimeout
	if in.TimeoutMs > 0 {
		timeout = time.Duration(in.TimeoutMs) * time.Millisecond
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(runCtx, "cmd", "/C", in.Command)
	} else {
		cmd = exec.CommandContext(runCtx, "sh", "-c", in.Command)
	}
	if t.workDir != "" {
		cmd.Dir = t.workDir
	}

	prepareCmd(cmd)

	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("bash: start failed: %w", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	var waitErr error
	select {
	case waitErr = <-done:
	case <-runCtx.Done():
		killCmdGroup(cmd)
		waitErr = <-done
		if runCtx.Err() == context.DeadlineExceeded {
			return combined.String(), fmt.Errorf("bash: command timed out after %s", timeout)
		}
		return combined.String(), fmt.Errorf("bash: command cancelled: %w", runCtx.Err())
	}

	out := combined.String()
	if waitErr != nil {
		return out, fmt.Errorf("bash: %w\n%s", waitErr, strings.TrimSpace(out))
	}
	return out, nil
}
