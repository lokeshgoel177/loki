package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/lokeshgoel177/loki/internal/config"
	"github.com/lokeshgoel177/loki/internal/daemon"
	"github.com/lokeshgoel177/loki/internal/ipc"
	"github.com/lokeshgoel177/loki/internal/protocol"
)

const (
	defaultEventChanCap = 512
	maxOverflowQueue    = 4096
)

// Client is a thin IPC client for communicating with agentd.
type Client struct {
	cfg       *config.Config
	transport ipc.Transport
	conn      net.Conn
	fc        *protocol.FramedConn

	mu      sync.Mutex
	nextID  int
	pending map[string]chan *protocol.MessageEnvelope

	events        chan *protocol.MessageEnvelope
	done          chan struct{}
	eventMu       sync.Mutex
	eventQueue    []*protocol.MessageEnvelope
	eventNotify   chan struct{}
	droppedEvents uint64
	dropNoticeDue bool
	lastSeq       map[string]uint64
}

// Connect ensures agentd is running (auto-spawning if needed), dials IPC, and
// completes a ping handshake.
func Connect(cfg *config.Config, transport ipc.Transport) (*Client, error) {
	if transport == nil {
		transport = ipc.NewDefaultTransport()
	}

	sup := daemon.NewSupervisor(cfg, transport)
	if err := sup.EnsureRunning(); err != nil {
		return nil, fmt.Errorf("client: ensure daemon running: %w", err)
	}

	return Dial(cfg, transport)
}

// Dial connects directly to an already-running agentd socket without spawning.
func Dial(cfg *config.Config, transport ipc.Transport) (*Client, error) {
	if transport == nil {
		transport = ipc.NewDefaultTransport()
	}

	conn, err := transport.Dial(cfg.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("client: dial %q: %w", cfg.SocketPath, err)
	}

	c := &Client{
		cfg:         cfg,
		transport:   transport,
		conn:        conn,
		fc:          protocol.NewFramedConn(conn),
		pending:     make(map[string]chan *protocol.MessageEnvelope),
		events:      make(chan *protocol.MessageEnvelope, defaultEventChanCap),
		done:        make(chan struct{}),
		eventNotify: make(chan struct{}, 1),
		lastSeq:     make(map[string]uint64),
	}

	go c.eventPump()
	go c.readLoop()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := c.Call(ctx, "ping", nil); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("client: handshake failed: %w", err)
	}

	return c, nil
}

// Close closes the underlying IPC connection.
func (c *Client) Close() error {
	return c.conn.Close()
}

// Events returns the channel of server-pushed streaming notifications.
func (c *Client) Events() <-chan *protocol.MessageEnvelope {
	return c.events
}

// DroppedEvents returns the total number of notifications dropped due to
// consumer backpressure exceeding the bounded overflow queue.
func (c *Client) DroppedEvents() uint64 {
	c.eventMu.Lock()
	defer c.eventMu.Unlock()
	return c.droppedEvents
}

// LastSeqID returns the highest notification sequence ID observed for sessionID.
func (c *Client) LastSeqID(sessionID string) uint64 {
	c.eventMu.Lock()
	defer c.eventMu.Unlock()
	return c.lastSeq[sessionID]
}

func (c *Client) enqueueEvent(env *protocol.MessageEnvelope) {
	c.eventMu.Lock()
	if env.SeqID > 0 && env.SessionID != "" {
		if env.SeqID > c.lastSeq[env.SessionID] {
			c.lastSeq[env.SessionID] = env.SeqID
		}
	}
	if len(c.eventQueue) < maxOverflowQueue {
		c.eventQueue = append(c.eventQueue, env)
	} else {
		c.droppedEvents++
		c.dropNoticeDue = true
	}
	c.eventMu.Unlock()

	select {
	case c.eventNotify <- struct{}{}:
	default:
	}
}

func (c *Client) eventPump() {
	defer close(c.events)

	for {
		c.eventMu.Lock()
		var batch []*protocol.MessageEnvelope
		if len(c.eventQueue) > 0 {
			batch = c.eventQueue
			c.eventQueue = nil
		}
		emitDrop := c.dropNoticeDue
		dropped := c.droppedEvents
		if emitDrop {
			c.dropNoticeDue = false
		}
		c.eventMu.Unlock()

		for i, ev := range batch {
			select {
			case c.events <- ev:
			case <-c.done:
				for _, rest := range batch[i:] {
					select {
					case c.events <- rest:
					default:
						return
					}
				}
				return
			}
		}
		if emitDrop {
			raw, _ := json.Marshal(map[string]any{"dropped": dropped})
			notice := &protocol.MessageEnvelope{
				JSONRPC: protocol.JSONRPCVersion,
				Method:  "events.dropped",
				Params:  raw,
			}
			select {
			case c.events <- notice:
			case <-c.done:
				return
			}
		}

		select {
		case <-c.eventNotify:
		case <-c.done:
			// Drain any final events queued right before readLoop exited.
			c.eventMu.Lock()
			remaining := c.eventQueue
			c.eventQueue = nil
			c.eventMu.Unlock()
			for _, ev := range remaining {
				select {
				case c.events <- ev:
				default:
					return
				}
			}
			return
		}
	}
}

func (c *Client) readLoop() {
	defer close(c.done)

	for {
		env, err := c.fc.ReadEnvelope()
		if err != nil {
			return
		}
		if env.IsResponse() {
			c.mu.Lock()
			ch, ok := c.pending[env.ID]
			if ok {
				delete(c.pending, env.ID)
			}
			c.mu.Unlock()
			if ok {
				ch <- env
				close(ch)
			}
			continue
		}
		if env.IsNotification() {
			c.enqueueEvent(env)
		}
	}
}

// Call sends a JSON-RPC request and waits for its matching response.
func (c *Client) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		rawParams = b
	}

	c.mu.Lock()
	c.nextID++
	id := fmt.Sprintf("req-%d", c.nextID)
	ch := make(chan *protocol.MessageEnvelope, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	err := c.fc.WriteEnvelope(&protocol.MessageEnvelope{
		JSONRPC: protocol.JSONRPCVersion,
		ID:      id,
		Method:  method,
		Params:  rawParams,
	})
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, io.EOF
	case resp, ok := <-ch:
		if !ok {
			return nil, io.EOF
		}
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	}
}

// CreateSession requests a new session in agentd.
func (c *Client) CreateSession(ctx context.Context, workingDir, gitBranch string) (string, error) {
	res, err := c.Call(ctx, "session.create", map[string]string{
		"working_dir": workingDir,
		"git_branch":  gitBranch,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", err
	}
	return out.SessionID, nil
}

// ResumeSession checks and attaches to an existing session ID.
func (c *Client) ResumeSession(ctx context.Context, sessionID string) error {
	_, err := c.Call(ctx, "session.resume", map[string]string{
		"session_id": sessionID,
	})
	return err
}

// SendPrompt dispatches a user prompt to the target session.
func (c *Client) SendPrompt(ctx context.Context, sessionID, prompt string) error {
	return c.SendPromptWithMode(ctx, sessionID, prompt, "")
}

// SendPromptWithMode dispatches a prompt with an explicit queue mode ("", "steer", "follow_up").
func (c *Client) SendPromptWithMode(ctx context.Context, sessionID, prompt, mode string) error {
	_, err := c.Call(ctx, "session.prompt", map[string]string{
		"session_id": sessionID,
		"prompt":     prompt,
		"mode":       mode,
	})
	return err
}

// PopQueue removes and returns the last pending queued message for editing.
func (c *Client) PopQueue(ctx context.Context, sessionID string) (string, bool, error) {
	res, err := c.Call(ctx, "session.queue_pop", map[string]string{"session_id": sessionID})
	if err != nil {
		return "", false, err
	}
	var out struct {
		Found  bool   `json:"found"`
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", false, err
	}
	return out.Prompt, out.Found, nil
}

// CancelSession sends a cancellation signal for the given session without
// stopping the daemon.
func (c *Client) CancelSession(ctx context.Context, sessionID string) error {
	_, err := c.Call(ctx, "session.cancel", map[string]string{
		"session_id": sessionID,
	})
	return err
}

// SessionSummary describes a session returned by ListSessions.
type SessionSummary struct {
	ID         string `json:"id"`
	WorkingDir string `json:"working_dir"`
	State      string `json:"state"`
	Active     bool   `json:"active"`
}

// AttachSnapshot contains SQLite state and buffered replay events on attach.
type AttachSnapshot struct {
	SessionID    string                      `json:"session_id"`
	State        string                      `json:"state"`
	WorkingDir   string                      `json:"working_dir"`
	Messages     []json.RawMessage           `json:"messages"`
	ReplayEvents []*protocol.MessageEnvelope `json:"replay_events"`
}

// DaemonStatusInfo holds daemon runtime metrics.
type DaemonStatusInfo struct {
	PID              int    `json:"pid"`
	UptimeSeconds    int64  `json:"uptime_seconds"`
	ActiveSessions   int    `json:"active_sessions"`
	ConnectedClients int    `json:"connected_clients"`
	AllocBytes       uint64 `json:"alloc_bytes"`
	SysBytes         uint64 `json:"sys_bytes"`
}

// AttachSession attaches to a running or completed session and retrieves replay state.
func (c *Client) AttachSession(ctx context.Context, sessionID string, afterSeqID uint64) (*AttachSnapshot, error) {
	res, err := c.Call(ctx, "session.attach", map[string]any{
		"session_id":   sessionID,
		"after_seq_id": afterSeqID,
	})
	if err != nil {
		return nil, err
	}
	var snap AttachSnapshot
	if err := json.Unmarshal(res, &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

// ListSessions returns active and historical sessions.
func (c *Client) ListSessions(ctx context.Context) ([]SessionSummary, error) {
	res, err := c.Call(ctx, "session.list", nil)
	if err != nil {
		return nil, err
	}
	var out []SessionSummary
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// KillSession terminates a running session.
func (c *Client) KillSession(ctx context.Context, sessionID string) error {
	_, err := c.Call(ctx, "session.kill", map[string]string{
		"session_id": sessionID,
	})
	return err
}

// GetLogs returns stored message records for a session.
func (c *Client) GetLogs(ctx context.Context, sessionID string) ([]json.RawMessage, error) {
	res, err := c.Call(ctx, "session.logs", map[string]string{
		"session_id": sessionID,
	})
	if err != nil {
		return nil, err
	}
	var out []json.RawMessage
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// CompactSession triggers context compaction on an active session.
func (c *Client) CompactSession(ctx context.Context, sessionID, focus string) error {
	_, err := c.Call(ctx, "session.compact", map[string]string{
		"session_id": sessionID,
		"focus":      focus,
	})
	return err
}

// UsageModelSummary aggregates token & USD metrics per model.
type UsageModelSummary struct {
	Provider        string  `json:"provider"`
	Model           string  `json:"model"`
	Calls           int     `json:"calls"`
	InputTokens     int     `json:"input_tokens"`
	OutputTokens    int     `json:"output_tokens"`
	CacheReadTokens int     `json:"cache_read_tokens"`
	ThinkingTokens  int     `json:"thinking_tokens"`
	TotalCostUSD    float64 `json:"total_cost_usd"`
}

// UsageStats reports aggregate token and spend metrics.
type UsageStats struct {
	Days            int                 `json:"days"`
	TotalCalls      int                 `json:"total_calls"`
	InputTokens     int                 `json:"input_tokens"`
	OutputTokens    int                 `json:"output_tokens"`
	CacheReadTokens int                 `json:"cache_read_tokens"`
	ThinkingTokens  int                 `json:"thinking_tokens"`
	TotalCostUSD    float64             `json:"total_cost_usd"`
	ByModel         []UsageModelSummary `json:"by_model"`
}

// TreeNodeInfo mirrors a branch node returned by session.tree.
type TreeNodeInfo struct {
	ID          string `json:"id"`
	ParentID    string `json:"parent_id,omitempty"`
	BranchLabel string `json:"branch_label,omitempty"`
	EntryType   string `json:"entry_type"`
	Role        string `json:"role"`
	Preview     string `json:"preview"`
	Depth       int    `json:"depth"`
	IsActive    bool   `json:"is_active"`
}

// SessionTreeInfo describes the branching DAG of a session.
type SessionTreeInfo struct {
	SessionID  string         `json:"session_id"`
	HeadNodeID string         `json:"head_node_id"`
	Nodes      []TreeNodeInfo `json:"nodes"`
}

// GetSessionTree retrieves the branching conversation DAG for a session.
func (c *Client) GetSessionTree(ctx context.Context, sessionID string) (*SessionTreeInfo, error) {
	res, err := c.Call(ctx, "session.tree", map[string]string{"session_id": sessionID})
	if err != nil {
		return nil, err
	}
	var out SessionTreeInfo
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SwitchBranch moves the active leaf pointer to targetNodeID.
func (c *Client) SwitchBranch(ctx context.Context, sessionID, targetNodeID, summary string) error {
	_, err := c.Call(ctx, "session.switch_branch", map[string]string{
		"session_id":     sessionID,
		"target_node_id": targetNodeID,
		"branch_summary": summary,
	})
	return err
}

// ForkSession forks a session branch (at nodeID, or current head when empty) into a new session.
func (c *Client) ForkSession(ctx context.Context, sessionID, nodeID string) (string, error) {
	res, err := c.Call(ctx, "session.fork", map[string]string{
		"session_id": sessionID,
		"node_id":    nodeID,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", err
	}
	return out.SessionID, nil
}

// ExportPiJSONL exports a session tree in Pi v3 JSONL format.
func (c *Client) ExportPiJSONL(ctx context.Context, sessionID string) (string, error) {
	res, err := c.Call(ctx, "session.export_jsonl", map[string]string{"session_id": sessionID})
	if err != nil {
		return "", err
	}
	var out struct {
		JSONL string `json:"jsonl"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", err
	}
	return out.JSONL, nil
}

// ImportPiJSONL imports a Pi v3 JSONL session file and returns the new session ID.
func (c *Client) ImportPiJSONL(ctx context.Context, workingDir, jsonl string) (string, error) {
	res, err := c.Call(ctx, "session.import_jsonl", map[string]string{
		"working_dir": workingDir,
		"jsonl":       jsonl,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", err
	}
	return out.SessionID, nil
}

// UndoSession reverts workspace files and session leaf pointer by one turn.
func (c *Client) UndoSession(ctx context.Context, sessionID string) (string, error) {
	res, err := c.Call(ctx, "session.undo", map[string]string{"session_id": sessionID})
	if err != nil {
		return "", err
	}
	var out struct {
		TreeOID string `json:"tree_oid"`
	}
	_ = json.Unmarshal(res, &out)
	return out.TreeOID, nil
}

// RedoSession re-applies the most recently undone snapshot.
func (c *Client) RedoSession(ctx context.Context, sessionID string) (string, error) {
	res, err := c.Call(ctx, "session.redo", map[string]string{"session_id": sessionID})
	if err != nil {
		return "", err
	}
	var out struct {
		TreeOID string `json:"tree_oid"`
	}
	_ = json.Unmarshal(res, &out)
	return out.TreeOID, nil
}

// DiffSession returns the unified diff of workspace changes from the latest turn snapshot.
func (c *Client) DiffSession(ctx context.Context, sessionID string) (string, error) {
	res, err := c.Call(ctx, "session.diff", map[string]string{"session_id": sessionID})
	if err != nil {
		return "", err
	}
	var out struct {
		Diff string `json:"diff"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", err
	}
	return out.Diff, nil
}

// GetUsageStats queries daemon SQLite token and cost statistics for the past N days (0 = all time).
func (c *Client) GetUsageStats(ctx context.Context, days int) (*UsageStats, error) {
	res, err := c.Call(ctx, "usage.stats", map[string]int{"days": days})
	if err != nil {
		return nil, err
	}
	var out UsageStats
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetThinkingLevel updates a session's extended reasoning effort level.
func (c *Client) SetThinkingLevel(ctx context.Context, sessionID, level string) error {
	_, err := c.Call(ctx, "session.set_thinking", map[string]string{
		"session_id": sessionID,
		"level":      level,
	})
	return err
}

// ResumeRuntimeInterrupt resumes a paused external runtime (e.g. LangGraph interrupt()) with user payload.
func (c *Client) ResumeRuntimeInterrupt(ctx context.Context, sessionID, runtimeID, threadID, interruptID string, payload any) error {
	_, err := c.Call(ctx, "session.resume_interrupt", map[string]any{
		"session_id":   sessionID,
		"runtime_id":   runtimeID,
		"thread_id":    threadID,
		"interrupt_id": interruptID,
		"payload":      payload,
	})
	return err
}

// SetPrimaryMode toggles between "build" (full access) and "plan" (read-only) mode.
func (c *Client) SetPrimaryMode(ctx context.Context, sessionID, mode string) error {
	_, err := c.Call(ctx, "session.set_mode", map[string]string{
		"session_id": sessionID,
		"mode":       mode,
	})
	return err
}

// DaemonStatus queries daemon uptime, active sessions, and memory consumption.
func (c *Client) DaemonStatus(ctx context.Context) (*DaemonStatusInfo, error) {
	res, err := c.Call(ctx, "daemon.status", nil)
	if err != nil {
		return nil, err
	}
	var out DaemonStatusInfo
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RenderStream consumes streaming notifications until the session finishes,
// fails, or ctx is cancelled, printing deltas and tool progress to out.
func RenderStream(ctx context.Context, c *Client, sessionID string, out io.Writer) error {
	if out == nil {
		out = os.Stdout
	}
	toolStarts := make(map[string]time.Time)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case env, ok := <-c.Events():
			if !ok {
				return nil
			}
			if env.SessionID != "" && env.SessionID != sessionID {
				continue
			}

			var payload map[string]any
			if len(env.Params) > 0 {
				_ = json.Unmarshal(env.Params, &payload)
			}

			switch env.Method {
			case "message.delta":
				if d, ok := payload["delta"].(string); ok {
					_, _ = fmt.Fprint(out, d)
				}
			case "tool.started":
				name, _ := payload["tool"].(string)
				if name != "" {
					toolStarts[name] = time.Now()
					_, _ = fmt.Fprintf(out, "\n[tool] running %s...\n", name)
				}
			case "tool.output":
				if s, ok := payload["output"].(string); ok && s != "" {
					_, _ = fmt.Fprintln(out, s)
				}
			case "tool.completed":
				name, _ := payload["tool"].(string)
				elapsed := ""
				if started, ok := toolStarts[name]; ok {
					elapsed = fmt.Sprintf(" (%s)", time.Since(started).Round(time.Millisecond))
					delete(toolStarts, name)
				}
				_, _ = fmt.Fprintf(out, "[tool] %s done%s\n", name, elapsed)
			case "tool.error":
				name, _ := payload["tool"].(string)
				errMsg, _ := payload["error"].(string)
				_, _ = fmt.Fprintf(out, "[tool] %s error: %s\n", name, errMsg)
			case "events.dropped":
				_, _ = fmt.Fprintf(out, "\n[warning] some streaming events were dropped (%v)\n", payload["dropped"])
			case "session.finished":
				_, _ = fmt.Fprintln(out)
				return nil
			case "session.failed":
				errMsg, _ := payload["error"].(string)
				return fmt.Errorf("session failed: %s", errMsg)
			}
		}
	}
}
