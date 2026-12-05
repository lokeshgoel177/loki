package store

import (
	"context"
	"strings"
	"testing"
)

func TestStore_SQLiteAndArtifacts(t *testing.T) {
	lokiDir := t.TempDir()
	st, err := Open(lokiDir)
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	// Verify WAL mode is active
	var mode string
	if err := st.db.QueryRow("PRAGMA journal_mode;").Scan(&mode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if strings.ToLower(mode) != "wal" {
		t.Fatalf("expected wal journal_mode, got %q", mode)
	}

	ctx := context.Background()
	err = st.UpsertSession(ctx, SessionRecord{
		ID:         "sess-1",
		WorkingDir: "/tmp/work",
		GitBranch:  "main",
		State:      "Idle",
	})
	if err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}

	gotSess, err := st.GetSession(ctx, "sess-1")
	if err != nil || gotSess.WorkingDir != "/tmp/work" {
		t.Fatalf("GetSession: got %+v, err=%v", gotSess, err)
	}

	err = st.AppendMessage(ctx, MessageRecord{
		ID:         "msg-1",
		SessionID:  "sess-1",
		Role:       "user",
		Content:    "hello",
		TokenCount: 5,
	})
	if err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	msgs, err := st.ListMessages(ctx, "sess-1")
	if err != nil || len(msgs) != 1 || msgs[0].Content != "hello" {
		t.Fatalf("ListMessages: got %+v, err=%v", msgs, err)
	}

	// Spill > 64KB tool output to artifact disk store
	bigOutput := strings.Repeat("X", ArtifactThresholdBytes+1024)
	err = st.SaveToolCall(ctx, ToolCallRecord{
		ID:         "tc-1",
		SessionID:  "sess-1",
		MessageID:  "msg-1",
		ToolName:   "bash",
		InputJSON:  `{"command":"cat big"}`,
		OutputText: bigOutput,
		Status:     "completed",
		DurationMs: 12,
	})
	if err != nil {
		t.Fatalf("SaveToolCall: %v", err)
	}

	var storedText, storedRef string
	err = st.db.QueryRowContext(ctx, "SELECT output_text, output_ref FROM tool_calls WHERE id = 'tc-1'").Scan(&storedText, &storedRef)
	if err != nil {
		t.Fatalf("query tool_calls: %v", err)
	}
	if storedRef == "" || !strings.Contains(storedText, "artifact stored") {
		t.Fatalf("expected artifact spill, got text=%q ref=%q", storedText, storedRef)
	}

	spilledContent, err := st.Artifacts().Read(storedRef)
	if err != nil || spilledContent != bigOutput {
		t.Fatalf("artifact content mismatch: len=%d err=%v", len(spilledContent), err)
	}

	if err := st.SavePermission(ctx, PermissionRecord{
		ID:        "perm-1",
		SessionID: "sess-1",
		ToolName:  "bash",
		Command:   "rm -rf /",
		Decision:  "deny",
	}); err != nil {
		t.Fatalf("SavePermission: %v", err)
	}

	if err := st.SaveCompaction(ctx, CompactionRecord{
		ID:        "cmp-1",
		SessionID: "sess-1",
		Summary:   "compacted",
		OldTokens: 150000,
		NewTokens: 1200,
	}); err != nil {
		t.Fatalf("SaveCompaction: %v", err)
	}

	if err := st.RecordUsage(ctx, UsageRecord{
		ID:             "use-1",
		SessionID:      "sess-1",
		Provider:       "anthropic",
		Model:          "claude-sonnet-4-20250514",
		InputTokens:    1000,
		OutputTokens:   200,
		ThinkingTokens: 50,
		CostUSD:        0.006,
	}); err != nil {
		t.Fatalf("RecordUsage 1: %v", err)
	}
	if err := st.RecordUsage(ctx, UsageRecord{
		ID:           "use-2",
		SessionID:    "sess-1",
		Provider:     "anthropic",
		Model:        "claude-sonnet-4-20250514",
		InputTokens:  500,
		OutputTokens: 100,
		CostUSD:      0.003,
	}); err != nil {
		t.Fatalf("RecordUsage 2: %v", err)
	}

	stats, err := st.GetUsageStats(ctx, 7)
	if err != nil {
		t.Fatalf("GetUsageStats: %v", err)
	}
	if stats.TotalCalls != 2 || stats.InputTokens != 1500 || stats.ThinkingTokens != 50 || len(stats.ByModel) != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}
