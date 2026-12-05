package orchestrator

import (
	"fmt"
	"path/filepath"
	"sync"
)

// FileReservations prevents parallel subagents from editing the same file simultaneously.
type FileReservations struct {
	mu    sync.Mutex
	locks map[string]string // clean path -> owner agentID
}

// NewFileReservations constructs an empty FileReservations registry.
func NewFileReservations() *FileReservations {
	return &FileReservations{
		locks: make(map[string]string),
	}
}

// Acquire reserves path exclusively for agentID. Returns an error if another
// agent currently holds the reservation.
func (r *FileReservations) Acquire(agentID, path string) error {
	clean := filepath.Clean(path)
	r.mu.Lock()
	defer r.mu.Unlock()

	if owner, exists := r.locks[clean]; exists && owner != agentID {
		return fmt.Errorf("orchestrator: file %q is reserved by agent %q", clean, owner)
	}
	r.locks[clean] = agentID
	return nil
}

// Release frees a single file reservation held by agentID.
func (r *FileReservations) Release(agentID, path string) {
	clean := filepath.Clean(path)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.locks[clean] == agentID {
		delete(r.locks, clean)
	}
}

// ReleaseAll frees every file reservation held by agentID.
func (r *FileReservations) ReleaseAll(agentID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for p, owner := range r.locks {
		if owner == agentID {
			delete(r.locks, p)
		}
	}
}
