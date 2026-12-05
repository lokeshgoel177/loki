package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

const ArtifactThresholdBytes = 64 * 1024 // 64KB

// ArtifactStore persists oversized tool outputs to disk under <lokiDir>/artifacts/<session_id>/<hash>.txt.
type ArtifactStore struct {
	baseDir string
}

// NewArtifactStore creates an ArtifactStore rooted at <lokiDir>/artifacts.
func NewArtifactStore(lokiDir string) *ArtifactStore {
	return &ArtifactStore{
		baseDir: filepath.Join(lokiDir, "artifacts"),
	}
}

// MaybeSpill writes content to disk if its length exceeds 64KB, returning
// (inlineText, outputRef, err). If under threshold, outputRef is empty.
func (a *ArtifactStore) MaybeSpill(sessionID, content string) (string, string, error) {
	if len(content) <= ArtifactThresholdBytes {
		return content, "", nil
	}

	sum := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(sum[:])

	sessDir := filepath.Join(a.baseDir, sessionID)
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		return "", "", fmt.Errorf("artifacts: mkdir: %w", err)
	}

	filePath := filepath.Join(sessDir, hash+".txt")
	if err := os.WriteFile(filePath, []byte(content), 0o644); err != nil {
		return "", "", fmt.Errorf("artifacts: write %s: %w", filePath, err)
	}

	preview := fmt.Sprintf("[artifact stored: %s (%d bytes)]", filePath, len(content))
	return preview, filePath, nil
}

// Read retrieves an artifact file by its stored output_ref path.
func (a *ArtifactStore) Read(outputRef string) (string, error) {
	data, err := os.ReadFile(outputRef)
	if err != nil {
		return "", fmt.Errorf("artifacts: read %s: %w", outputRef, err)
	}
	return string(data), nil
}
