package share

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`sk-ant-[A-Za-z0-9\-_]{12,}`),
	regexp.MustCompile(`sk-[A-Za-z0-9\-_]{16,}`),
	regexp.MustCompile(`AIza[0-9A-Za-z\-_]{20,}`),
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	regexp.MustCompile(`xox[baprs]-[A-Za-z0-9\-]{10,}`),
	regexp.MustCompile(`Bearer\s+[A-Za-z0-9\-._~+/]+=*`),
	regexp.MustCompile(`eyJ[A-Za-z0-9\-_]+\.eyJ[A-Za-z0-9\-_]+\.[A-Za-z0-9\-_]+`),
	regexp.MustCompile(`(?i)(api_key|token|secret|password)\s*[=:]\s*["']?[A-Za-z0-9\-._+/]{8,}["']?`),
}

// TranscriptEntry represents one rendered turn exported or shared by Loki.
type TranscriptEntry struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ScrubSecrets redacts API keys, tokens, JWTs, and secret assignments before sharing.
func ScrubSecrets(raw string) (cleaned string, redactedCount int) {
	cleaned = raw
	for _, re := range secretPatterns {
		matches := re.FindAllStringIndex(cleaned, -1)
		if len(matches) > 0 {
			redactedCount += len(matches)
			cleaned = re.ReplaceAllString(cleaned, "[REDACTED]")
		}
	}
	return cleaned, redactedCount
}

// ExportMarkdown formats scrubbed conversation turns as clean Markdown.
func ExportMarkdown(sessionID string, entries []TranscriptEntry) (string, int) {
	var b strings.Builder
	totalRedacted := 0
	b.WriteString(fmt.Sprintf("# Loki Session %s\n\n_Exported: %s_\n\n", sessionID, time.Now().UTC().Format(time.RFC3339)))
	for _, e := range entries {
		safe, n := ScrubSecrets(e.Content)
		totalRedacted += n
		b.WriteString(fmt.Sprintf("## %s\n\n%s\n\n", strings.Title(strings.ToLower(e.Role)), safe))
	}
	return b.String(), totalRedacted
}

// ExportHTML formats scrubbed conversation turns into a standalone self-contained HTML page.
func ExportHTML(sessionID string, entries []TranscriptEntry) (string, int) {
	var b strings.Builder
	totalRedacted := 0
	b.WriteString("<!DOCTYPE html><html><head><meta charset=\"utf-8\"><title>Loki Session " + html.EscapeString(sessionID) + "</title>")
	b.WriteString(`<style>body{font-family:system-ui,sans-serif;max-width:900px;margin:2rem auto;padding:0 1rem;background:#0f172a;color:#e2e8f0} .msg{padding:1rem;border-radius:8px;margin-bottom:1rem;background:#1e293b} .role{font-weight:700;color:#38bdf8;margin-bottom:.4rem} pre{white-space:pre-wrap;margin:0;font-family:ui-monospace,monospace}</style></head><body>`)
	b.WriteString("<h1>Loki Session: " + html.EscapeString(sessionID) + "</h1>")
	for _, e := range entries {
		safe, n := ScrubSecrets(e.Content)
		totalRedacted += n
		b.WriteString(`<div class="msg"><div class="role">` + html.EscapeString(e.Role) + `</div><pre>` + html.EscapeString(safe) + `</pre></div>`)
	}
	b.WriteString("</body></html>")
	return b.String(), totalRedacted
}

// SaveShare writes a scrubbed HTML share bundle under <lokiDir>/shares/<sessionID>.html.
func SaveShare(lokiDir, sessionID string, entries []TranscriptEntry) (string, int, error) {
	htmlBody, redacted := ExportHTML(sessionID, entries)
	dir := filepath.Join(lokiDir, "shares")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", 0, err
	}
	target := filepath.Join(dir, sessionID+".html")
	if err := os.WriteFile(target, []byte(htmlBody), 0o600); err != nil {
		return "", 0, err
	}
	return target, redacted, nil
}

// RevokeShare removes a previously shared HTML transcript bundle.
func RevokeShare(lokiDir, sessionID string) (bool, error) {
	target := filepath.Join(lokiDir, "shares", sessionID+".html")
	err := os.Remove(target)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// GenerateStarterAgentsMD inspects workspace build manifests and drafts a tailored AGENTS.md.
func GenerateStarterAgentsMD(workDir string) string {
	var stack []string
	var commands []string
	checks := []struct {
		file string
		lang string
		cmd  string
	}{
		{"go.mod", "Go", "`go test ./...`"},
		{"package.json", "Node.js / TypeScript", "`npm test` / `npm run build`"},
		{"pyproject.toml", "Python", "`pytest`"},
		{"Cargo.toml", "Rust", "`cargo test`"},
		{"langgraph.json", "LangGraph Agent Server", "`uv run langgraph dev`"},
	}
	for _, c := range checks {
		if _, err := os.Stat(filepath.Join(workDir, c.file)); err == nil {
			stack = append(stack, c.lang)
			commands = append(commands, c.cmd)
		}
	}
	if len(stack) == 0 {
		stack = []string{"General Software Project"}
	}

	var b strings.Builder
	b.WriteString("# Project Agent Guidelines (AGENTS.md)\n\n")
	b.WriteString("## Stack Detected\n")
	for _, s := range stack {
		b.WriteString("- " + s + "\n")
	}
	if len(commands) > 0 {
		b.WriteString("\n## Verification Commands\n")
		for _, cmd := range commands {
			b.WriteString("- " + cmd + "\n")
		}
	}
	b.WriteString("\n## Working Rules\n")
	b.WriteString("- Read target files cleanly before modifying code.\n")
	b.WriteString("- Keep edits minimal, well-tested, and formatted.\n")
	return b.String()
}

// InstallGitHubWorkflow writes a starter @loki CI workflow under <workDir>/.github/workflows/loki.yml.
func InstallGitHubWorkflow(workDir string) (string, error) {
	dir := filepath.Join(workDir, ".github", "workflows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(dir, "loki.yml")
	yaml := `name: Loki AI Assistant
on:
  issue_comment:
    types: [created]
jobs:
  loki:
    if: contains(github.event.comment.body, '@loki')
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - name: Run Loki Headless
        env:
          ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}
          GEMINI_API_KEY: ${{ secrets.GEMINI_API_KEY }}
        run: loki run "${{ github.event.comment.body }}" --format text
`
	if err := os.WriteFile(target, []byte(yaml), 0o644); err != nil {
		return "", err
	}
	return target, nil
}
