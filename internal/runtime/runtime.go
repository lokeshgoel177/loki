package runtime

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"github.com/lokeshgoel177/loki/internal/agent"
	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/session"
)

// EventKind normalizes runtime stream emissions onto Loki's canonical event broker.
type EventKind string

const (
	EventTextDelta         EventKind = "message.delta"
	EventThinkingDelta     EventKind = "thinking.delta"
	EventToolStarted       EventKind = "tool.started"
	EventToolCompleted     EventKind = "tool.completed"
	EventGraphNodeStarted  EventKind = "graph.node_started"
	EventGraphNodeFinished EventKind = "graph.node_finished"
	EventGraphStateUpdated EventKind = "graph.state_updated"
	EventInterrupt         EventKind = "runtime.interrupt"
	EventFinished          EventKind = "session.finished"
	EventFailed            EventKind = "session.failed"
)

// RuntimeCapabilities advertises optional features supported by an AgentRuntime.
type RuntimeCapabilities struct {
	Streaming  bool `json:"streaming"`
	Interrupts bool `json:"interrupts"`
	TimeTravel bool `json:"time_travel"`
	Branching  bool `json:"branching"`
	GraphNodes bool `json:"graph_nodes"`
}

// ControlAction steers, cancels, or forks an active runtime execution.
type ControlAction struct {
	Type    string `json:"type"` // "cancel", "steer", "rewind"
	Prompt  string `json:"prompt,omitempty"`
	NodeID  string `json:"node_id,omitempty"`
}

// RunRequest initiates a turn or workflow run against any AgentRuntime backend.
type RunRequest struct {
	SessionID     string
	ThreadID      string
	AssistantID   string
	CheckpointID  string
	WorkingDir    string
	Prompt        string
	History       []agent.ChatMessage
	Metadata      map[string]any
}

// InterruptPayload describes a human-in-the-loop pause requested by a graph or agent.
type InterruptPayload struct {
	InterruptID string         `json:"interrupt_id"`
	NodeName    string         `json:"node_name,omitempty"`
	Question    string         `json:"question,omitempty"`
	Value       any            `json:"value,omitempty"`
	Options     []string       `json:"options,omitempty"`
}

// RuntimeEvent is the normalized stream item yielded by every AgentRuntime.
type RuntimeEvent struct {
	Kind         EventKind
	Text         string
	ToolID       string
	ToolName     string
	NodeName     string
	ThreadID     string
	CheckpointID string
	StateValues  map[string]any
	Interrupt    *InterruptPayload
	History      []agent.ChatMessage
	Err          error
}

// RuntimeSnapshot captures checkpoint/channel state for inspection or time travel.
type RuntimeSnapshot struct {
	ThreadID     string         `json:"thread_id"`
	CheckpointID string         `json:"checkpoint_id,omitempty"`
	NextNodes    []string       `json:"next_nodes,omitempty"`
	Values       map[string]any `json:"values,omitempty"`
}

// AgentRuntime decouples session execution from Loki's built-in Go ReAct loop so
// native ReAct, LangGraph, A2A, ACP, and custom subprocess runtimes run identically under agentd.
type AgentRuntime interface {
	ID() string
	Capabilities() RuntimeCapabilities
	StartRun(ctx context.Context, req RunRequest) (<-chan RuntimeEvent, error)
	ResumeInterrupt(ctx context.Context, threadID, interruptID string, payload any) (<-chan RuntimeEvent, error)
	SteerOrCancel(ctx context.Context, threadID string, action ControlAction) error
	InspectState(ctx context.Context, threadID string) (*RuntimeSnapshot, error)
}

// Registry stores registered AgentRuntime backends by ID.
type Registry struct {
	mu       sync.RWMutex
	runtimes map[string]AgentRuntime
}

func NewRegistry() *Registry {
	return &Registry{runtimes: make(map[string]AgentRuntime)}
}

func (r *Registry) Register(rt AgentRuntime) {
	if rt == nil || rt.ID() == "" {
		return
	}
	r.mu.Lock()
	r.runtimes[rt.ID()] = rt
	r.mu.Unlock()
}

func (r *Registry) Get(id string) (AgentRuntime, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rt, ok := r.runtimes[id]
	return rt, ok
}

func (r *Registry) List() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.runtimes))
	for k := range r.runtimes {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// BridgeEventsToBroker drains a RuntimeEvent stream and publishes normalized events onto EventBroker.
func BridgeEventsToBroker(broker *events.EventBroker, sessionID string, ch <-chan RuntimeEvent) ([]agent.ChatMessage, *InterruptPayload, error) {
	var finalHistory []agent.ChatMessage
	var pendingInterrupt *InterruptPayload
	var runErr error

	for ev := range ch {
		if ev.History != nil {
			finalHistory = ev.History
		}
		switch ev.Kind {
		case EventTextDelta:
			if broker != nil && ev.Text != "" {
				_, _ = broker.Publish(fmt.Sprintf("session.%s.message.delta", sessionID), sessionID, map[string]any{
					"session_id": sessionID,
					"delta":      ev.Text,
				})
			}
		case EventThinkingDelta:
			if broker != nil && ev.Text != "" {
				_, _ = broker.Publish(fmt.Sprintf("session.%s.thinking.delta", sessionID), sessionID, map[string]any{
					"session_id": sessionID,
					"delta":      ev.Text,
				})
			}
		case EventGraphNodeStarted, EventGraphNodeFinished, EventGraphStateUpdated:
			if broker != nil {
				_, _ = broker.Publish(fmt.Sprintf("session.%s.%s", sessionID, ev.Kind), sessionID, map[string]any{
					"session_id":    sessionID,
					"node":          ev.NodeName,
					"thread_id":     ev.ThreadID,
					"checkpoint_id": ev.CheckpointID,
					"values":        ev.StateValues,
				})
			}
		case EventInterrupt:
			pendingInterrupt = ev.Interrupt
			if broker != nil && ev.Interrupt != nil {
				_, _ = broker.Publish(fmt.Sprintf("session.%s.runtime.interrupt", sessionID), sessionID, map[string]any{
					"session_id":   sessionID,
					"interrupt_id": ev.Interrupt.InterruptID,
					"node_name":    ev.Interrupt.NodeName,
					"question":     ev.Interrupt.Question,
					"value":        ev.Interrupt.Value,
					"options":      ev.Interrupt.Options,
				})
			}
		case EventFailed:
			runErr = ev.Err
		}
	}
	return finalHistory, pendingInterrupt, runErr
}

// NativeReActRuntime wraps agent.Engine behind the unified AgentRuntime contract.
type NativeReActRuntime struct {
	engine  *agent.Engine
	session *session.Session
}

// NewNativeReActRuntime adapts Loki's built-in Go ReAct engine to AgentRuntime.
func NewNativeReActRuntime(engine *agent.Engine, sess *session.Session) *NativeReActRuntime {
	return &NativeReActRuntime{engine: engine, session: sess}
}

func (n *NativeReActRuntime) ID() string { return "native" }

func (n *NativeReActRuntime) Capabilities() RuntimeCapabilities {
	return RuntimeCapabilities{
		Streaming: true,
		Branching: true,
	}
}

func (n *NativeReActRuntime) StartRun(ctx context.Context, req RunRequest) (<-chan RuntimeEvent, error) {
	ch := make(chan RuntimeEvent, 4)
	go func() {
		defer close(ch)
		updated, err := n.engine.RunTurn(ctx, n.session, req.History, req.Prompt)
		if err != nil {
			ch <- RuntimeEvent{Kind: EventFailed, Err: err}
			return
		}
		ch <- RuntimeEvent{Kind: EventFinished, History: updated}
	}()
	return ch, nil
}

func (n *NativeReActRuntime) ResumeInterrupt(context.Context, string, string, any) (<-chan RuntimeEvent, error) {
	return nil, fmt.Errorf("runtime %q does not use external graph interrupts", n.ID())
}

func (n *NativeReActRuntime) SteerOrCancel(_ context.Context, _ string, action ControlAction) error {
	if n.session == nil {
		return nil
	}
	switch action.Type {
	case "cancel":
		n.session.Cancel()
	case "steer":
		n.session.EnqueueSteer(action.Prompt)
	}
	return nil
}

func (n *NativeReActRuntime) InspectState(context.Context, string) (*RuntimeSnapshot, error) {
	if n.session == nil {
		return &RuntimeSnapshot{}, nil
	}
	return &RuntimeSnapshot{
		ThreadID: n.session.ID,
		Values: map[string]any{
			"state":         n.session.GetState(),
			"history_turns": len(n.session.History()),
		},
	}, nil
}
