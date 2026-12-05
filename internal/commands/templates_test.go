package commands

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscoverAndRenderCommandTemplate(t *testing.T) {
	repoDir := t.TempDir()
	cmdDir := filepath.Join(repoDir, ".loki", "commands")
	_ = os.MkdirAll(cmdDir, 0o755)
	_ = os.WriteFile(filepath.Join(cmdDir, "review.md"), []byte("---\ndescription: Review target file\nagent: reviewer\nsubtask: true\n---\nInspect $1 carefully with focus=$2.\nArgs=$ARGUMENTS\nShell=!`echo ok_from_shell`\n"), 0o644)

	list := Discover(repoDir, repoDir, "")
	if len(list) != 1 || list[0].Name != "review" || !list[0].Subtask || list[0].Agent != "reviewer" {
		t.Fatalf("unexpected discovered commands: %+v", list)
	}

	rendered := Render(context.Background(), list[0], "main.go security", repoDir, true)
	if !strings.Contains(rendered, "Inspect main.go carefully with focus=security.") || !strings.Contains(rendered, "ok_from_shell") {
		t.Fatalf("unexpected rendered command:\n%s", rendered)
	}
}
