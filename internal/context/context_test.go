package context

import (
	stdctx "context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lokeshgoel177/loki/internal/llm"
)

func TestLoadAgentsMD_HierarchyAndDedup(t *testing.T) {
	root := t.TempDir()
	cfgDir := filepath.Join(root, "cfg")
	repoDir := filepath.Join(root, "repo")
	subDir := filepath.Join(repoDir, "sub")
	lokiDir := filepath.Join(repoDir, ".loki")

	for _, d := range []string{cfgDir, repoDir, subDir, lokiDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	_ = os.WriteFile(filepath.Join(cfgDir, "AGENTS.md"), []byte("global rule"), 0o644)
	_ = os.WriteFile(filepath.Join(repoDir, "Agents.md"), []byte("repo rule"), 0o644)
	_ = os.WriteFile(filepath.Join(lokiDir, "agents.md"), []byte("loki rule"), 0o644)
	_ = os.WriteFile(filepath.Join(subDir, "AGENTS.md"), []byte("cwd rule"), 0o644)

	text, paths, err := LoadAgentsMD(subDir, repoDir, cfgDir)
	if err != nil {
		t.Fatalf("LoadAgentsMD: %v", err)
	}
	if len(paths) != 4 {
		t.Fatalf("expected 4 files loaded, got %d (%v)", len(paths), paths)
	}
	if !strings.Contains(text, "global rule") || !strings.Contains(text, "cwd rule") {
		t.Fatalf("unexpected combined AGENTS.md: %q", text)
	}

	// Dedup when cwd == repoRoot
	_, dedupPaths, err := LoadAgentsMD(repoDir, repoDir, cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(dedupPaths) != 3 {
		t.Fatalf("expected 3 deduplicated files, got %d (%v)", len(dedupPaths), dedupPaths)
	}
}

type mockCompactionProvider struct{}

func (m *mockCompactionProvider) StreamChat(_ stdctx.Context, _ llm.ChatRequest) (<-chan llm.StreamChunk, error) {
	ch := make(chan llm.StreamChunk, 3)
	ch <- llm.StreamChunk{Type: llm.ChunkTextDelta, DeltaText: "Goals: build Loki.\nNext: tests."}
	ch <- llm.StreamChunk{Type: llm.ChunkUsage, Usage: &llm.TokenUsage{OutputTokens: 12}}
	ch <- llm.StreamChunk{Type: llm.ChunkStop, StopReason: "end_turn"}
	close(ch)
	return ch, nil
}

func TestBudgetAndCompaction(t *testing.T) {
	tracker := NewBudgetTracker("claude-sonnet-4-20250514")
	tracker.Update(llm.TokenUsage{InputTokens: 140000, OutputTokens: 15000})
	if !tracker.ShouldCompact() {
		t.Fatalf("expected ShouldCompact=true at 155k / 200k")
	}

	history := []llm.Message{
		{Role: llm.RoleUser, Content: []llm.ContentBlock{{Type: "text", Text: "msg1"}}},
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: "text", Text: "msg2"}}},
		{Role: llm.RoleUser, Content: []llm.ContentBlock{{Type: "text", Text: "msg3"}}},
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: "text", Text: "msg4"}}},
	}

	compactor := NewCompactor(&mockCompactionProvider{}, "claude-sonnet-4-20250514")
	res, err := compactor.Compact(stdctx.Background(), history, "tests", 155000)
	if err != nil {
		t.Fatalf("Compact failed: %v", err)
	}
	if len(res.Messages) != 3 {
		t.Fatalf("expected 1 summary + 2 recent messages, got %d", len(res.Messages))
	}
	if !strings.Contains(res.Messages[0].Content[0].Text, "Goals: build Loki.") {
		t.Fatalf("unexpected summary message: %q", res.Messages[0].Content[0].Text)
	}
	if res.Messages[1].Content[0].Text != "msg3" || res.Messages[2].Content[0].Text != "msg4" {
		t.Fatalf("expected last 2 turns preserved")
	}
}
