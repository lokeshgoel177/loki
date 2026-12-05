package orchestrator

import (
	"fmt"
	"sync"
	"time"
)

// AgentMessage represents an inter-agent delegation, handoff, or consensus message.
type AgentMessage struct {
	From      string
	To        string
	Kind      string // "delegate", "handoff", "consensus", "report"
	Payload   any
	Timestamp time.Time
}

// MessageBus routes messages between active subagents and the coordinator.
type MessageBus struct {
	mu      sync.RWMutex
	inboxes map[string]chan AgentMessage
}

// NewMessageBus constructs a MessageBus.
func NewMessageBus() *MessageBus {
	return &MessageBus{
		inboxes: make(map[string]chan AgentMessage),
	}
}

// Register creates a buffered inbox for agentID.
func (b *MessageBus) Register(agentID string) <-chan AgentMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch := make(chan AgentMessage, 32)
	b.inboxes[agentID] = ch
	return ch
}

// Unregister closes and removes an agent's inbox.
func (b *MessageBus) Unregister(agentID string) {
	b.mu.Lock()
	if ch, ok := b.inboxes[agentID]; ok {
		delete(b.inboxes, agentID)
		close(ch)
	}
	b.mu.Unlock()
}

// Send delivers a message to target agentID's inbox.
func (b *MessageBus) Send(msg AgentMessage) error {
	if msg.Timestamp.IsZero() {
		msg.Timestamp = time.Now().UTC()
	}
	b.mu.RLock()
	ch, ok := b.inboxes[msg.To]
	b.mu.RUnlock()
	if !ok {
		return fmt.Errorf("orchestrator: unknown recipient %q", msg.To)
	}
	select {
	case ch <- msg:
		return nil
	default:
		return fmt.Errorf("orchestrator: inbox full for %q", msg.To)
	}
}
