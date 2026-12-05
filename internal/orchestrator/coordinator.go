package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
)

// Role identifies a specialized subagent role.
type Role string

const (
	RolePlanner    Role = "planner"
	RoleCoder      Role = "coder"
	RoleTestRunner Role = "test_runner"
	RoleReviewer   Role = "reviewer"
)

// TaskFunc is the execution unit for a spawned subagent.
type TaskFunc func(ctx context.Context, agentID string, bus *MessageBus, files *FileReservations) (string, error)

// SubagentResult captures the outcome of a subagent run.
type SubagentResult struct {
	AgentID string
	Role    Role
	Summary string
	Err     error
}

type runningAgent struct {
	id     string
	role   Role
	cancel context.CancelFunc
	done   chan SubagentResult
}

// Coordinator supervises parallel role-based subagents, file reservations,
// and inter-agent messaging.
type Coordinator struct {
	bus   *MessageBus
	files *FileReservations

	mu     sync.Mutex
	agents map[string]*runningAgent
	seq    atomic.Uint64
}

// NewCoordinator constructs a multi-agent Coordinator.
func NewCoordinator() *Coordinator {
	return &Coordinator{
		bus:    NewMessageBus(),
		files:  NewFileReservations(),
		agents: make(map[string]*runningAgent),
	}
}

func (c *Coordinator) Bus() *MessageBus                { return c.bus }
func (c *Coordinator) Reservations() *FileReservations { return c.files }

// Spawn launches a role-based subagent in its own goroutine and returns its ID.
func (c *Coordinator) Spawn(parentCtx context.Context, role Role, fn TaskFunc) string {
	id := fmt.Sprintf("%s-%d", role, c.seq.Add(1))
	ctx, cancel := context.WithCancel(parentCtx)
	c.bus.Register(id)

	ra := &runningAgent{
		id:     id,
		role:   role,
		cancel: cancel,
		done:   make(chan SubagentResult, 1),
	}

	c.mu.Lock()
	c.agents[id] = ra
	c.mu.Unlock()

	go func() {
		defer c.files.ReleaseAll(id)
		defer c.bus.Unregister(id)

		summary, err := fn(ctx, id, c.bus, c.files)
		ra.done <- SubagentResult{
			AgentID: id,
			Role:    role,
			Summary: summary,
			Err:     err,
		}
		close(ra.done)
	}()

	return id
}

// Cancel aborts a specific running subagent.
func (c *Coordinator) Cancel(agentID string) {
	c.mu.Lock()
	ra, ok := c.agents[agentID]
	c.mu.Unlock()
	if ok {
		ra.cancel()
	}
}

// Wait blocks until the specified subagent completes and returns its result.
func (c *Coordinator) Wait(agentID string) (SubagentResult, bool) {
	c.mu.Lock()
	ra, ok := c.agents[agentID]
	c.mu.Unlock()
	if !ok {
		return SubagentResult{}, false
	}
	res := <-ra.done
	return res, true
}

// WaitAll waits for all spawned subagents and returns their aggregated results.
func (c *Coordinator) WaitAll() []SubagentResult {
	c.mu.Lock()
	list := make([]*runningAgent, 0, len(c.agents))
	for _, ra := range c.agents {
		list = append(list, ra)
	}
	c.mu.Unlock()

	results := make([]SubagentResult, 0, len(list))
	for _, ra := range list {
		if res, ok := <-ra.done; ok {
			results = append(results, res)
		}
	}
	return results
}

// AggregateSummary formats multiple subagent outcomes into a concise report.
func AggregateSummary(results []SubagentResult) string {
	var b strings.Builder
	for _, r := range results {
		status := "ok"
		if r.Err != nil {
			status = "error: " + r.Err.Error()
		}
		b.WriteString(fmt.Sprintf("[%s (%s)] %s — %s\n", r.AgentID, r.Role, status, r.Summary))
	}
	return b.String()
}
