package session

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/lokeshgoel177/loki/internal/events"
)

// Manager coordinates concurrent sessions across the agentd daemon.
type Manager struct {
	mu       sync.RWMutex
	sessions map[string]*Session
	broker   *events.EventBroker
}

// NewManager constructs a new Session Manager.
func NewManager(broker *events.EventBroker) *Manager {
	return &Manager{
		sessions: make(map[string]*Session),
		broker:   broker,
	}
}

// CreateSession initializes and registers a new session.
func (m *Manager) CreateSession(workingDir, gitBranch string) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()

	sess := NewSession(workingDir, gitBranch, m.broker)
	m.sessions[sess.ID] = sess

	if m.broker != nil {
		m.broker.InitSessionBuffer(sess.ID, 100)
		topic := fmt.Sprintf("session.%s.created", sess.ID)
		_, _ = m.broker.Publish(topic, sess.ID, map[string]any{
			"session_id":  sess.ID,
			"working_dir": workingDir,
			"git_branch":  gitBranch,
		})
	}

	return sess
}

// Get retrieves an active session by ID.
func (m *Manager) Get(id string) (*Session, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	sess, ok := m.sessions[id]
	return sess, ok
}

// Terminate cancels and terminates an active session.
func (m *Manager) Terminate(id string) error {
	m.mu.Lock()
	sess, ok := m.sessions[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("session not found: %s", id)
	}
	delete(m.sessions, id)
	m.mu.Unlock()

	if m.broker != nil {
		m.broker.RemoveSessionBuffer(id)
	}

	sess.Cancel()
	return sess.Transition(StateTerminated)
}

// List returns a snapshot slice of all tracked sessions.
func (m *Manager) List() []*Session {
	m.mu.RLock()
	defer m.mu.RUnlock()

	list := make([]*Session, 0, len(m.sessions))
	for _, sess := range m.sessions {
		list = append(list, sess)
	}
	return list
}

// Count returns the number of active sessions.
func (m *Manager) Count() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.sessions)
}

// EvictIdle evicts in-memory message arrays and ring buffers for sessions that
// have been idle for at least idleTimeout. Returns the number of evicted sessions.
func (m *Manager) EvictIdle(idleTimeout time.Duration) int {
	if idleTimeout <= 0 {
		idleTimeout = 30 * time.Minute
	}
	now := time.Now().UTC()

	m.mu.RLock()
	candidates := make([]*Session, 0, len(m.sessions))
	for _, sess := range m.sessions {
		candidates = append(candidates, sess)
	}
	m.mu.RUnlock()

	evicted := 0
	for _, sess := range candidates {
		if sess.IsEvicted() {
			continue
		}
		if now.Sub(sess.LastActive()) < idleTimeout {
			continue
		}
		if sess.EvictHeap() {
			if m.broker != nil {
				m.broker.RemoveSessionBuffer(sess.ID)
			}
			evicted++
		}
	}
	return evicted
}

// StartEvictionLoop periodically calls EvictIdle until ctx is cancelled.
func (m *Manager) StartEvictionLoop(ctx context.Context, interval, idleTimeout time.Duration) {
	if interval <= 0 {
		interval = 1 * time.Minute
	}
	ticker := time.NewTicker(interval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.EvictIdle(idleTimeout)
			}
		}
	}()
}
