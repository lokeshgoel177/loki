package session

import (
	"context"
	"crypto/rand"
	"fmt"
	"sync"
	"time"

	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/protocol"
)

// State represents the execution state of an agent session.
type State string

const (
	StateCreated            State = "created"
	StateRunning            State = "running"
	StateExecuting          State = "executing"
	StateAwaitingPermission State = "awaiting_permission"
	StateIdle               State = "idle"
	StateTerminated         State = "terminated"
)

// Session represents an isolated, persistent agent execution context.
type Session struct {
	ID         string         `json:"id"`
	WorkingDir string         `json:"working_dir"`
	GitBranch  string         `json:"git_branch"`
	State      State          `json:"state"`
	TokenCount int            `json:"token_count"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
	Metadata   map[string]any `json:"metadata"`

	mu            sync.RWMutex
	ctx           context.Context
	cancel        context.CancelFunc
	broker        *events.EventBroker
	inbox         chan *protocol.MessageEnvelope
	lastActive    time.Time
	history       []any
	evicted       bool
	steerQueue    []string
	followUpQueue []string
}

// newUUID generates a standard RFC 4122 v4 UUID without external dependencies.
func newUUID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	buf[6] = (buf[6] & 0x0f) | 0x40 // Version 4
	buf[8] = (buf[8] & 0x3f) | 0x80 // Variant RFC 4122
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16])
}

// NewSession creates an initialized Session in StateCreated.
func NewSession(workingDir, gitBranch string, broker *events.EventBroker) *Session {
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now().UTC()
	sess := &Session{
		ID:         newUUID(),
		WorkingDir: workingDir,
		GitBranch:  gitBranch,
		State:      StateCreated,
		CreatedAt:  now,
		UpdatedAt:  now,
		Metadata:   make(map[string]any),
		ctx:        ctx,
		cancel:     cancel,
		broker:     broker,
		inbox:      make(chan *protocol.MessageEnvelope, 64),
		lastActive: now,
	}

	if broker != nil {
		broker.InitSessionBuffer(sess.ID, 100)
	}

	return sess
}

// Context returns the session's cancellation context.
func (s *Session) Context() context.Context {
	return s.ctx
}

// Transition validates and updates the session's state, emitting an event to the broker.
func (s *Session) Transition(next State) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	valid := false
	switch s.State {
	case StateCreated:
		valid = (next == StateRunning || next == StateTerminated)
	case StateRunning:
		valid = (next == StateExecuting || next == StateAwaitingPermission || next == StateIdle || next == StateTerminated)
	case StateExecuting:
		valid = (next == StateRunning || next == StateAwaitingPermission || next == StateIdle || next == StateTerminated)
	case StateAwaitingPermission:
		valid = (next == StateRunning || next == StateExecuting || next == StateIdle || next == StateTerminated)
	case StateIdle:
		valid = (next == StateRunning || next == StateTerminated)
	case StateTerminated:
		valid = false
	}

	if !valid {
		return fmt.Errorf("session: invalid transition from %s to %s", s.State, next)
	}

	prev := s.State
	s.State = next
	s.UpdatedAt = time.Now().UTC()
	s.lastActive = s.UpdatedAt

	if s.broker != nil {
		topic := fmt.Sprintf("session.%s.state_changed", s.ID)
		_, _ = s.broker.Publish(topic, s.ID, map[string]any{
			"session_id": s.ID,
			"old_state":  prev,
			"new_state":  next,
		})
	}

	return nil
}

// Cancel signals the context to cancel all in-flight requests and tools.
func (s *Session) Cancel() {
	s.cancel()
}

// GetState safely returns the current state.
func (s *Session) GetState() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.State
}

// Inbox returns the read-only inbox channel for the session execution loop.
func (s *Session) Inbox() <-chan *protocol.MessageEnvelope {
	return s.inbox
}

// Post queues an incoming client message into the session inbox.
func (s *Session) Post(msg *protocol.MessageEnvelope) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.State == StateTerminated {
		return fmt.Errorf("session: cannot post message to terminated session")
	}

	select {
	case s.inbox <- msg:
		return nil
	default:
		return fmt.Errorf("session: inbox is full")
	}
}

// LastActive returns the timestamp when the session was last active.
func (s *Session) LastActive() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastActive
}

// SetHistory caches conversation messages in heap memory and marks the session non-evicted.
func (s *Session) SetHistory(msgs []any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history = msgs
	s.evicted = false
	s.lastActive = time.Now().UTC()
}

// History returns the cached in-memory message slice (nil if evicted).
func (s *Session) History() []any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.history
}

// EvictHeap releases cached message arrays from heap memory for idle sessions.
func (s *Session) EvictHeap() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.State != StateIdle && s.State != StateCreated {
		return false
	}
	s.history = nil
	s.evicted = true
	return true
}

// IsEvicted reports whether the session's message history has been evicted from heap.
func (s *Session) IsEvicted() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.evicted
}

// SetLastActiveForTest overrides lastActive (used in eviction tests).
func (s *Session) SetLastActiveForTest(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastActive = t
}

// SetMetadata safely updates a session metadata key.
func (s *Session) SetMetadata(key string, val any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Metadata == nil {
		s.Metadata = make(map[string]any)
	}
	s.Metadata[key] = val
}

// GetMetadata safely reads a session metadata key.
func (s *Session) GetMetadata(key string) (any, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.Metadata == nil {
		return nil, false
	}
	v, ok := s.Metadata[key]
	return v, ok
}

// IsBusy reports whether the session is currently executing an active turn.
func (s *Session) IsBusy() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.State == StateRunning || s.State == StateExecuting || s.State == StateAwaitingPermission
}

// EnqueueSteer queues a mid-run steering message that interrupts remaining tools after the active one.
func (s *Session) EnqueueSteer(prompt string) {
	s.mu.Lock()
	s.steerQueue = append(s.steerQueue, prompt)
	s.lastActive = time.Now().UTC()
	s.mu.Unlock()
	s.publishQueueEvent()
}

// HasSteer reports whether one or more steering messages are pending.
func (s *Session) HasSteer() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.steerQueue) > 0
}

// DrainSteer dequeues all pending steering messages cleanly.
func (s *Session) DrainSteer() []string {
	s.mu.Lock()
	if len(s.steerQueue) == 0 {
		s.mu.Unlock()
		return nil
	}
	out := s.steerQueue
	s.steerQueue = nil
	s.mu.Unlock()
	s.publishQueueEvent()
	return out
}

// EnqueueFollowUp appends a prompt to run automatically after the current turn settles.
func (s *Session) EnqueueFollowUp(prompt string) {
	s.mu.Lock()
	s.followUpQueue = append(s.followUpQueue, prompt)
	s.lastActive = time.Now().UTC()
	s.mu.Unlock()
	s.publishQueueEvent()
}

// DequeueFollowUp pops the oldest follow-up prompt (FIFO) for execution.
func (s *Session) DequeueFollowUp() (string, bool) {
	s.mu.Lock()
	if len(s.followUpQueue) == 0 {
		s.mu.Unlock()
		return "", false
	}
	first := s.followUpQueue[0]
	s.followUpQueue = s.followUpQueue[1:]
	s.mu.Unlock()
	s.publishQueueEvent()
	return first, true
}

// PopQueued restores the most recently queued message (preferring follow-up, then steer) for editing.
func (s *Session) PopQueued() (string, bool) {
	s.mu.Lock()
	if n := len(s.followUpQueue); n > 0 {
		last := s.followUpQueue[n-1]
		s.followUpQueue = s.followUpQueue[:n-1]
		s.mu.Unlock()
		s.publishQueueEvent()
		return last, true
	}
	if n := len(s.steerQueue); n > 0 {
		last := s.steerQueue[n-1]
		s.steerQueue = s.steerQueue[:n-1]
		s.mu.Unlock()
		s.publishQueueEvent()
		return last, true
	}
	s.mu.Unlock()
	return "", false
}

// QueueCounts returns pending (steerCount, followUpCount).
func (s *Session) QueueCounts() (int, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.steerQueue), len(s.followUpQueue)
}

func (s *Session) publishQueueEvent() {
	if s.broker == nil {
		return
	}
	sc, fc := s.QueueCounts()
	_, _ = s.broker.Publish(fmt.Sprintf("session.%s.queue.updated", s.ID), s.ID, map[string]any{
		"session_id":      s.ID,
		"steer_count":     sc,
		"follow_up_count": fc,
	})
}
