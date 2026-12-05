package commands

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/lokeshgoel177/loki/internal/skills"
	"github.com/lokeshgoel177/loki/internal/truncation"
)

var (
	reShellInject = regexp.MustCompile("!`" + `([^` + "`" + `]+)` + "`")
	rePosArg      = regexp.MustCompile(`\$(\d+)`)
)

// Template represents a user-defined Markdown slash command template.
type Template struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Agent       string `json:"agent,omitempty"`
	Model       string `json:"model,omitempty"`
	Subtask     bool   `json:"subtask,omitempty"`
	Body        string `json:"body"`
	Path        string `json:"path"`
}

// Discover loads Markdown command templates from user & workspace command directories.
func Discover(workDir, repoRoot, configDir string) []Template {
	var dirs []string
	home, _ := os.UserHomeDir()
	if configDir != "" {
		dirs = append(dirs, filepath.Join(configDir, "commands"))
	} else if home != "" {
		dirs = append(dirs, filepath.Join(home, ".config", "loki", "commands"))
	}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".pi", "agent", "prompts"))
	}
	if repoRoot != "" {
		dirs = append(dirs, filepath.Join(repoRoot, ".loki", "commands"))
	}
	if workDir != "" && workDir != repoRoot {
		dirs = append(dirs, filepath.Join(workDir, ".loki", "commands"))
	}

	byName := make(map[string]Template)
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
				continue
			}
			fullPath := filepath.Join(d, ent.Name())
			raw, err := os.ReadFile(fullPath)
			if err != nil {
				continue
			}
			meta, body := skills.ParseFrontmatter(string(raw))
			name := strings.TrimSuffix(ent.Name(), filepath.Ext(ent.Name()))
			byName[name] = Template{
				Name:        name,
				Description: meta["description"],
				Agent:       meta["agent"],
				Model:       meta["model"],
				Subtask:     strings.EqualFold(meta["subtask"], "true"),
				Body:        strings.TrimSpace(body),
				Path:        fullPath,
			}
		}
	}

	out := make([]Template, 0, len(byName))
	for _, t := range byName {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Render expands $ARGUMENTS, $1..$N, $@, and optionally !<command> shell snippets.
func Render(ctx context.Context, tpl Template, rawArgs, workDir string, allowShell bool) string {
	fields := strings.Fields(rawArgs)
	text := strings.ReplaceAll(tpl.Body, "$ARGUMENTS", rawArgs)
	text = strings.ReplaceAll(text, "$@", rawArgs)

	text = rePosArg.ReplaceAllStringFunc(text, func(tok string) string {
		idx, err := strconv.Atoi(tok[1:])
		if err != nil || idx <= 0 || idx > len(fields) {
			return ""
		}
		return fields[idx-1]
	})

	if allowShell {
		text = reShellInject.ReplaceAllStringFunc(text, func(match string) string {
			sub := reShellInject.FindStringSubmatch(match)
			if len(sub) < 2 {
				return match
			}
			out, err := runTransientShell(ctx, workDir, sub[1])
			if err != nil {
				return fmt.Sprintf("[command error: %v]", err)
			}
			return truncation.Truncate(strings.TrimSpace(out)).Text
		})
	}
	return strings.TrimSpace(text)
}

func runTransientShell(ctx context.Context, workDir, command string) (string, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", command)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", command)
	}
	if workDir != "" {
		cmd.Dir = workDir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	combined := stdout.String() + stderr.String()
	return combined, err
}
