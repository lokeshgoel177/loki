package snapshot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Store manages isolated shadow Git object stores under <lokiDir>/snapshots
// so file-level /undo, /redo, and /diff never touch the user's real .git state.
type Store struct {
	lokiDir string
}

// NewStore creates a shadow snapshot manager anchored under lokiDir.
func NewStore(lokiDir string) *Store {
	return &Store{lokiDir: lokiDir}
}

func workspaceKey(workingDir string) string {
	abs, err := filepath.Abs(workingDir)
	if err != nil {
		abs = workingDir
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	return hex.EncodeToString(sum[:8])
}

func (s *Store) repoPaths(workingDir string) (gitDir, indexFile string) {
	key := workspaceKey(workingDir)
	base := filepath.Join(s.lokiDir, "snapshots")
	return filepath.Join(base, key+".git"), filepath.Join(base, key+".index")
}

func (s *Store) ensureRepo(ctx context.Context, workingDir string) (string, string, error) {
	gitDir, indexFile := s.repoPaths(workingDir)
	if err := os.MkdirAll(filepath.Dir(gitDir), 0o755); err != nil {
		return "", "", err
	}
	if _, err := os.Stat(filepath.Join(gitDir, "HEAD")); errors.Is(err, os.ErrNotExist) {
		cmd := exec.CommandContext(ctx, "git", "init", "--bare", gitDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", "", fmt.Errorf("snapshot: git init --bare: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}
	return gitDir, indexFile, nil
}

func runGit(ctx context.Context, gitDir, indexFile, workTree string, args ...string) (string, error) {
	fullArgs := append([]string{
		"-c", "core.autocrlf=false",
		"-c", "core.fsmonitor=false",
		"-c", "gc.auto=0",
		"-c", "core.longpaths=true",
	}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Dir = workTree
	env := os.Environ()
	env = append(env,
		"GIT_DIR="+gitDir,
		"GIT_WORK_TREE="+workTree,
		"GIT_INDEX_FILE="+indexFile,
	)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// Capture takes an atomic filesystem tree snapshot of workingDir and returns its Git tree OID.
func (s *Store) Capture(ctx context.Context, workingDir string) (string, error) {
	if strings.TrimSpace(workingDir) == "" {
		return "", errors.New("snapshot: workingDir is required")
	}
	gitDir, indexFile, err := s.ensureRepo(ctx, workingDir)
	if err != nil {
		return "", err
	}
	// Reset isolated index so deletions since last snapshot are captured cleanly.
	_ = os.Remove(indexFile)

	// Stage workspace files cleanly while excluding .git and .loki runtime artifacts.
	if _, err := runGit(ctx, gitDir, indexFile, workingDir, "add", "-A", "--", ".", ":(exclude).git", ":(exclude).loki"); err != nil {
		return "", err
	}
	treeOID, err := runGit(ctx, gitDir, indexFile, workingDir, "write-tree")
	if err != nil {
		return "", err
	}
	return treeOID, nil
}

// Restore reverts workingDir back to the exact file state represented by treeOID.
// User .git/ and .loki/ directories are never touched.
func (s *Store) Restore(ctx context.Context, workingDir, treeOID string) error {
	if strings.TrimSpace(workingDir) == "" || strings.TrimSpace(treeOID) == "" {
		return errors.New("snapshot: workingDir and treeOID are required")
	}
	gitDir, indexFile, err := s.ensureRepo(ctx, workingDir)
	if err != nil {
		return err
	}

	// Load target tree into shadow index.
	if _, err := runGit(ctx, gitDir, indexFile, workingDir, "read-tree", "--reset", treeOID); err != nil {
		return err
	}
	// Overwrite tracked files with exact snapshot bytes.
	if _, err := runGit(ctx, gitDir, indexFile, workingDir, "checkout-index", "-a", "-f"); err != nil {
		return err
	}
	// Remove files created after target snapshot while protecting .git and .loki.
	if _, err := runGit(ctx, gitDir, indexFile, workingDir, "clean", "-fd", "-e", ".git", "-e", ".loki"); err != nil {
		return err
	}
	return nil
}

// Diff returns a unified patch between two tree OIDs (or fromTreeOID vs current working tree if toTreeOID is empty).
func (s *Store) Diff(ctx context.Context, workingDir, fromTreeOID, toTreeOID string) (string, error) {
	gitDir, indexFile, err := s.ensureRepo(ctx, workingDir)
	if err != nil {
		return "", err
	}
	if toTreeOID == "" {
		toTreeOID, err = s.Capture(ctx, workingDir)
		if err != nil {
			return "", err
		}
	}
	return runGit(ctx, gitDir, indexFile, workingDir, "diff-tree", "-p", "--no-commit-id", fromTreeOID, toTreeOID)
}

// GC prunes unreferenced shadow snapshot objects older than 14 days.
func (s *Store) GC(ctx context.Context, workingDir string) error {
	gitDir, indexFile, err := s.ensureRepo(ctx, workingDir)
	if err != nil {
		return err
	}
	_, err = runGit(ctx, gitDir, indexFile, workingDir, "gc", "--prune=14.days.ago")
	return err
}
