package permission

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/session"
)

// Decision represents the user's response to a permission prompt.
type Decision string

const (
	DecisionAllowOnce    Decision = "allow_once"
	DecisionAllowSession Decision = "allow_session"
	DecisionDeny         Decision = "deny"
)

type pendingRequest struct {
	sessionID string
	toolName  string
	command   string
	ch        chan Decision
}

// Manager coordinates tool permission classification, session allow-lists,
// and interactive client handshakes.
type Manager struct {
	mode    PolicyMode
	broker  *events.EventBroker
	timeout time.Duration

	mu           sync.Mutex
	sessionAllow map[string]map[string]bool // sessionID -> toolName -> allowed
	pending      map[string]*pendingRequest
	seq          atomic.Uint64
}

// NewManager creates a permission Manager.
func NewManager(mode PolicyMode, broker *events.EventBroker, timeout time.Duration) *Manager {
	if mode == "" {
		mode = PolicyWorkspace
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return &Manager{
		mode:         mode,
		broker:       broker,
		timeout:      timeout,
		sessionAllow: make(map[string]map[string]bool),
		pending:      make(map[string]*pendingRequest),
	}
}

// Authorize checks policy/session allow-lists and, if required, transitions the
// session to StateAwaitingPermission, emits permission.requested, and awaits
// Resolve() or timeout auto-deny.
func (m *Manager) Authorize(ctx context.Context, sess *session.Session, toolName string, inputJSON json.RawMessage) (Decision, error) {
	cls := Classify(m.mode, toolName, inputJSON)
	if !cls.RequiresAsk {
		return DecisionAllowOnce, nil
	}

	if sess != nil {
		m.mu.Lock()
		allowed := m.sessionAllow[sess.ID][toolName]
		m.mu.Unlock()
		if allowed {
			return DecisionAllowSession, nil
		}
	}

	reqID := fmt.Sprintf("perm-%d", m.seq.Add(1))
	ch := make(chan Decision, 1)

	var sessID string
	if sess != nil {
		sessID = sess.ID
		_ = sess.Transition(session.StateAwaitingPermission)
		defer func() {
			if sess.GetState() == session.StateAwaitingPermission {
				_ = sess.Transition(session.StateRunning)
			}
		}()
	}

	m.mu.Lock()
	m.pending[reqID] = &pendingRequest{
		sessionID: sessID,
		toolName:  toolName,
		command:   cls.Command,
		ch:        ch,
	}
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.pending, reqID)
		m.mu.Unlock()
	}()

	if m.broker != nil && sessID != "" {
		_, _ = m.broker.Publish(fmt.Sprintf("session.%s.permission.requested", sessID), sessID, map[string]any{
			"request_id": reqID,
			"session_id": sessID,
			"tool_name":  toolName,
			"command":    cls.Command,
			"level":      cls.Level,
			"reason":     cls.Reason,
		})
	}

	timer := time.NewTimer(m.timeout)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return DecisionDeny, ctx.Err()
	case <-timer.C:
		if m.broker != nil && sessID != "" {
			_, _ = m.broker.Publish(fmt.Sprintf("session.%s.permission.resolved", sessID), sessID, map[string]any{
				"request_id": reqID,
				"decision":   DecisionDeny,
				"reason":     "timeout",
			})
		}
		return DecisionDeny, nil
	case dec := <-ch:
		if dec == DecisionAllowSession && sessID != "" {
			m.mu.Lock()
			if m.sessionAllow[sessID] == nil {
				m.sessionAllow[sessID] = make(map[string]bool)
			}
			m.sessionAllow[sessID][toolName] = true
			m.mu.Unlock()
		}
		if m.broker != nil && sessID != "" {
			_, _ = m.broker.Publish(fmt.Sprintf("session.%s.permission.resolved", sessID), sessID, map[string]any{
				"request_id": reqID,
				"decision":   dec,
			})
		}
		return dec, nil
	}
}

// Resolve delivers a client's permission decision to an awaiting Authorize call.
func (m *Manager) Resolve(reqID string, dec Decision) error {
	m.mu.Lock()
	req, ok := m.pending[reqID]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("permission: unknown or expired request %q", reqID)
	}
	select {
	case req.ch <- dec:
	default:
	}
	return nil
}
