package snapshot

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestShadowSnapshot_CaptureDiffRestoreWithoutTouchingRealGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not installed")
	}

	ctx := context.Background()
	work := t.TempDir()
	lokiDir := t.TempDir()
	t.Cleanup(func() {
		// Git sets object blobs read-only (0444); clear read-only bit so TempDir removes cleanly on Windows.
		_ = filepath.WalkDir(lokiDir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				_ = os.Chmod(p, 0o600)
			}
			return nil
		})
	})

	// Create a fake user .git marker file to prove shadow snapshots never touch it.
	if err := os.MkdirAll(filepath.Join(work, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fileA := filepath.Join(work, "a.txt")
	if err := os.WriteFile(fileA, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st := NewStore(lokiDir)
	snap1, err := st.Capture(ctx, work)
	if err != nil || len(snap1) != 40 {
		t.Fatalf("Capture 1 failed: snap=%q err=%v", snap1, err)
	}

	// Modify fileA and create fileB
	if err := os.WriteFile(fileA, []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fileB := filepath.Join(work, "b.txt")
	if err := os.WriteFile(fileB, []byte("new file\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	snap2, err := st.Capture(ctx, work)
	if err != nil || snap2 == snap1 {
		t.Fatalf("Capture 2 failed: snap2=%q err=%v", snap2, err)
	}

	diff, err := st.Diff(ctx, work, snap1, snap2)
	if err != nil || !strings.Contains(diff, "+v2") || !strings.Contains(diff, "b.txt") {
		t.Fatalf("unexpected diff: %q err=%v", diff, err)
	}

	// Restore back to snap1: fileA reverts to v1 and fileB is removed!
	if err := st.Restore(ctx, work, snap1); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	gotA, _ := os.ReadFile(fileA)
	if string(gotA) != "v1\n" {
		t.Fatalf("a.txt = %q, want v1", string(gotA))
	}
	if _, err := os.Stat(fileB); !os.IsNotExist(err) {
		t.Fatalf("expected b.txt to be removed on restore")
	}
	headData, _ := os.ReadFile(filepath.Join(work, ".git", "HEAD"))
	if string(headData) != "ref: refs/heads/main\n" {
		t.Fatalf(".git/HEAD was mutated: %q", string(headData))
	}
}
