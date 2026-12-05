package pkgmgr

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPackageManager_InstallLocalListAndRemove(t *testing.T) {
	bundle := filepath.Join(t.TempDir(), "awesome-loki-pack")
	_ = os.MkdirAll(filepath.Join(bundle, "skills", "deploy"), 0o755)
	_ = os.MkdirAll(filepath.Join(bundle, "plugins"), 0o755)
	_ = os.MkdirAll(filepath.Join(bundle, "agents"), 0o755)
	_ = os.WriteFile(filepath.Join(bundle, "skills", "deploy", "SKILL.md"), []byte("---\nname: deploy\ndescription: deploy app\n---\n"), 0o644)
	_ = os.WriteFile(filepath.Join(bundle, "plugins", "guard.lua"), []byte("-- lua hook"), 0o644)
	_ = os.WriteFile(filepath.Join(bundle, "agents", "sec.md"), []byte("---\nname: sec\n---\nAudit"), 0o644)
	_ = os.WriteFile(filepath.Join(bundle, "langgraph.json"), []byte(`{"graphs":{}}`), 0o644)

	mgr := NewManager(t.TempDir(), "project")
	pm, err := mgr.Install(context.Background(), bundle)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if !pm.HasLangGraph || len(pm.Skills) != 1 || len(pm.LuaPlugins) != 1 || len(pm.Agents) != 1 {
		t.Fatalf("unexpected manifest capabilities: %+v", pm)
	}

	list, err := mgr.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("List failed: %+v err=%v", list, err)
	}
	removed, err := mgr.Remove("awesome-loki-pack")
	if err != nil || !removed {
		t.Fatalf("Remove failed: %v %v", removed, err)
	}
	list2, _ := mgr.List()
	if len(list2) != 0 {
		t.Fatalf("expected 0 packages after removal")
	}
}
