package share

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShare_ScrubSecretsExportInitAndGitHubWorkflow(t *testing.T) {
	entries := []TranscriptEntry{
		{Role: "user", Content: "Use key sk-ant-secret1234567890 and Bearer abc.def.ghi"},
		{Role: "assistant", Content: "Done cleanly. GEMINI_API_KEY=AIzaSyDummySecretValue12345"},
	}

	lokiDir := t.TempDir()
	sharePath, count, err := SaveShare(lokiDir, "sess-share-1", entries)
	if err != nil {
		t.Fatal(err)
	}
	if count < 3 {
		t.Fatalf("expected >=3 scrubbed secrets, got %d", count)
	}
	rawHTML, _ := os.ReadFile(sharePath)
	if strings.Contains(string(rawHTML), "sk-ant-") || strings.Contains(string(rawHTML), "AIzaSy") || !strings.Contains(string(rawHTML), "[REDACTED]") {
		t.Fatalf("secret leaked in shared HTML: %s", string(rawHTML))
	}

	revoked, err := RevokeShare(lokiDir, "sess-share-1")
	if err != nil || !revoked {
		t.Fatalf("RevokeShare failed: %v %v", revoked, err)
	}

	work := t.TempDir()
	_ = os.WriteFile(filepath.Join(work, "go.mod"), []byte("module demo\n"), 0o644)
	_ = os.WriteFile(filepath.Join(work, "langgraph.json"), []byte("{}"), 0o644)
	agentsMD := GenerateStarterAgentsMD(work)
	if !strings.Contains(agentsMD, "Go") || !strings.Contains(agentsMD, "LangGraph") {
		t.Fatalf("unexpected AGENTS.md:\n%s", agentsMD)
	}

	wfPath, err := InstallGitHubWorkflow(work)
	if err != nil {
		t.Fatal(err)
	}
	wfRaw, _ := os.ReadFile(wfPath)
	if !strings.Contains(string(wfRaw), "loki run") {
		t.Fatalf("unexpected workflow yaml:\n%s", string(wfRaw))
	}
}
