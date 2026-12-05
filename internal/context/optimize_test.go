package context

import (
	"strings"
	"testing"

	"github.com/lokeshgoel177/loki/internal/llm"
)

func TestIsolatedSubagentAndPruneToolTraces(t *testing.T) {
	sub := IsolatedSubagentWindow("Run tests on internal/tools")
	if len(sub) != 1 || sub[0].Role != llm.RoleUser {
		t.Fatalf("unexpected isolated subagent window: %+v", sub)
	}

	bigSuccess := strings.Repeat("ok ", 100)
	errOutput := "FAIL: assertion failed at line 42"

	history := []llm.Message{
		{
			Role: llm.RoleUser,
			Content: []llm.ContentBlock{
				{Type: "tool_result", ToolUseID: "t1", Content: bigSuccess, IsError: false},
				{Type: "tool_result", ToolUseID: "t2", Content: errOutput, IsError: true},
			},
		},
		{
			Role: llm.RoleAssistant,
			Content: []llm.ContentBlock{
				{Type: "text", Text: "Fixed the failure."},
			},
		},
		{
			Role: llm.RoleUser,
			Content: []llm.ContentBlock{
				{Type: "tool_result", ToolUseID: "t3", Content: bigSuccess, IsError: false},
			},
		},
	}

	pruned := PruneToolTraces(history, 1)
	if !strings.Contains(pruned[0].Content[0].Content, "[pruned tool_result t1") {
		t.Fatalf("expected old non-error tool_result to be pruned, got %q", pruned[0].Content[0].Content)
	}
	if pruned[0].Content[1].Content != errOutput {
		t.Fatalf("expected error checkpoint to be preserved, got %q", pruned[0].Content[1].Content)
	}
	if pruned[2].Content[0].Content != bigSuccess {
		t.Fatalf("expected recent turn to be preserved intact")
	}

	merged := MergeSubagentSummary(pruned, "test_runner-1", "All 15 tests green.")
	if len(merged) != 4 || !strings.Contains(merged[3].Content[0].Text, "All 15 tests green.") {
		t.Fatalf("unexpected merged history: %+v", merged)
	}
}
