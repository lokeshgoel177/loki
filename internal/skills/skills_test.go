package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscoverAndProgressiveDisclosure(t *testing.T) {
	cfgDir := t.TempDir()
	repoDir := t.TempDir()

	globalSkillDir := filepath.Join(cfgDir, "skills", "tdd")
	_ = os.MkdirAll(globalSkillDir, 0o755)
	_ = os.WriteFile(filepath.Join(globalSkillDir, "SKILL.md"), []byte("---\nname: tdd\ndescription: Global TDD workflow\n---\nGlobal instructions\n"), 0o644)

	// Project override of same skill name should win cleanly.
	projSkillDir := filepath.Join(repoDir, ".loki", "skills", "tdd")
	_ = os.MkdirAll(projSkillDir, 0o755)
	_ = os.WriteFile(filepath.Join(projSkillDir, "SKILL.md"), []byte("---\nname: tdd\ndescription: Project TDD override\nallowed-tools: read_file,bash\n---\n# Detailed TDD Steps\nWrite test first.\n"), 0o644)

	found := Discover(repoDir, repoDir, cfgDir)
	if len(found) != 1 || found[0].Description != "Project TDD override" || len(found[0].AllowedTools) != 2 {
		t.Fatalf("unexpected discovered skills: %+v", found)
	}

	prefix := FormatAvailablePrompt(found)
	if !strings.Contains(prefix, `name="tdd"`) || strings.Contains(prefix, "Write test first.") {
		t.Fatalf("progressive disclosure leaked body or missed metadata: %s", prefix)
	}

	full, err := LoadFull(found[0])
	if err != nil || !strings.Contains(full, "Write test first.") {
		t.Fatalf("LoadFull = %q err=%v", full, err)
	}
}
