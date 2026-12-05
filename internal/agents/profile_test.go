package agents

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lokeshgoel177/loki/internal/agent"
)

func TestDiscoverProfiles_PlanModeAndToolFiltering(t *testing.T) {
	repo := t.TempDir()
	agentDir := filepath.Join(repo, ".loki", "agents")
	_ = os.MkdirAll(agentDir, 0o755)
	_ = os.WriteFile(filepath.Join(agentDir, "langgraph-coder.md"), []byte("---\nname: lg-coder\ndescription: Runs LangGraph coder\nmode: subagent\nmodel: anthropic/claude-sonnet-4-20250514\nruntime: langgraph\ntools: read_file,mcp_*\n---\nCustom LG prompt.\n"), 0o644)

	profiles := Discover(repo, repo, "")
	if _, ok := profiles["explore"]; !ok {
		t.Fatalf("missing built-in explore profile")
	}
	lg, ok := profiles["lg-coder"]
	if !ok || lg.Runtime != "langgraph" || lg.SystemPrompt != "Custom LG prompt." {
		t.Fatalf("unexpected custom profile: ok=%v %+v", ok, lg)
	}

	p, rest, ok := ResolveMention("@lg-coder inspect auth.go", profiles)
	if !ok || p.Name != "lg-coder" || rest != "inspect auth.go" {
		t.Fatalf("ResolveMention failed: ok=%v p=%+v rest=%q", ok, p, rest)
	}

	allTools := []agent.ToolDefinition{
		{Name: "read_file"},
		{Name: "write_file"},
		{Name: "bash"},
		{Name: "mcp_github_get"},
	}

	planFiltered := FilterToolDefinitions(allTools, profiles["build"], ModePlan)
	for _, td := range planFiltered {
		if td.Name == "write_file" || td.Name == "bash" {
			t.Fatalf("plan mode must deny %s", td.Name)
		}
	}

	lgFiltered := FilterToolDefinitions(allTools, lg, ModeBuild)
	if len(lgFiltered) != 2 || lgFiltered[0].Name != "read_file" || lgFiltered[1].Name != "mcp_github_get" {
		t.Fatalf("unexpected custom tool filter result: %+v", lgFiltered)
	}
}
