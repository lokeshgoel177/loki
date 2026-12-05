package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/lokeshgoel177/loki/internal/agents"
	"github.com/lokeshgoel177/loki/internal/config"
	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/ipc"
	"github.com/lokeshgoel177/loki/internal/lsp"
	"github.com/lokeshgoel177/loki/internal/protocol"
	agentrt "github.com/lokeshgoel177/loki/internal/runtime"
	"github.com/lokeshgoel177/loki/internal/runtime/a2a"
	"github.com/lokeshgoel177/loki/internal/runtime/langgraph"
	"github.com/lokeshgoel177/loki/internal/session"
	"github.com/lokeshgoel177/loki/internal/snapshot"
	"github.com/lokeshgoel177/loki/internal/store"
)

// Server encapsulates the background agentd daemon runtime.
type Server struct {
	cfg           *config.Config
	transport     ipc.Transport
	broker        *events.EventBroker
	sessions      *session.Manager
	clients       *ClientRegistry
	store         *store.Store
	lspMgr        *lsp.Manager
	runtimes      *agentrt.Registry
	lgRuntime     *langgraph.Runtime
	listener      net.Listener
	startedAt     time.Time
	promptHandler func(*session.Session, string)

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	running bool
	conns   map[net.Conn]struct{}
}

// NewServer constructs an unstarted daemon Server.
func NewServer(cfg *config.Config, broker *events.EventBroker, transport ipc.Transport) *Server {
	if transport == nil {
		transport = ipc.NewDefaultTransport()
	}
	if broker == nil {
		broker = events.NewEventBroker()
	}

	lspCfgPath := ""
	if cfg != nil && cfg.ConfigDir != "" {
		lspCfgPath = filepath.Join(cfg.ConfigDir, "lsp.json")
	}

	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		cfg:       cfg,
		transport: transport,
		broker:    broker,
		sessions:  session.NewManager(broker),
		clients:   NewClientRegistry(),
		lspMgr:    lsp.NewManager(lspCfgPath, 15*time.Minute),
		runtimes:  agentrt.NewRegistry(),
		ctx:       ctx,
		cancel:    cancel,
		conns:     make(map[net.Conn]struct{}),
	}
	if lgURL := strings.TrimSpace(os.Getenv("LOKI_LANGGRAPH_URL")); lgURL != "" || strings.TrimSpace(os.Getenv("LANGGRAPH_URL")) != "" {
		if lgURL == "" {
			lgURL = strings.TrimSpace(os.Getenv("LANGGRAPH_URL"))
		}
		assistantID := firstNonEmpty(os.Getenv("LOKI_LANGGRAPH_ASSISTANT"), os.Getenv("LANGGRAPH_ASSISTANT_ID"), "agent")
		lgRT := langgraph.NewRuntime(langgraph.Config{
			BaseURL:     lgURL,
			AssistantID: assistantID,
			APIKey:      firstNonEmpty(os.Getenv("LANGSMITH_API_KEY"), os.Getenv("LANGGRAPH_API_KEY")),
		})
		s.lgRuntime = lgRT
		s.runtimes.Register(lgRT)
	}
	if a2aURL := strings.TrimSpace(os.Getenv("LOKI_A2A_URL")); a2aURL != "" {
		s.runtimes.Register(a2a.NewRuntime(a2aURL, os.Getenv("LOKI_A2A_TOKEN"), nil))
	}
	s.promptHandler = s.runSessionPrompt
	return s
}

// SetPromptHandler overrides the handler invoked on session.prompt (useful for tests).
func (s *Server) SetPromptHandler(fn func(*session.Session, string)) {
	s.promptHandler = fn
}

// Start validates PID locks, binds the IPC listener, and begins accepting connections in the background.
func (s *Server) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running {
		return fmt.Errorf("daemon: server is already running")
	}

	// 1. Check for stale or active daemon PID
	existingPID, isLive, err := CheckStalePID(s.cfg.PIDFile())
	if err != nil {
		return fmt.Errorf("daemon: failed to check PID file: %w", err)
	}
	if isLive {
		return fmt.Errorf("daemon: agentd is already running with PID %d", existingPID)
	}

	// 2. Bind the local IPC listener (Unix socket or Windows named pipe)
	listener, err := s.transport.Listen(s.cfg.SocketPath)
	if err != nil {
		return fmt.Errorf("daemon: failed to bind IPC listener on %q: %w", s.cfg.SocketPath, err)
	}
	s.listener = listener

	// 3. Write our current PID
	if err := WritePID(s.cfg.PIDFile(), os.Getpid()); err != nil {
		_ = listener.Close()
		return fmt.Errorf("daemon: failed to write PID file: %w", err)
	}

	// 4. Open SQLite persistence store
	if s.store == nil && s.cfg.LokiDir != "" {
		st, err := store.Open(s.cfg.LokiDir)
		if err != nil {
			slog.Warn("failed to open sqlite store; continuing in-memory", "error", err)
		} else {
			s.store = st
		}
	}

	s.startedAt = time.Now().UTC()
	s.running = true
	slog.Info("agentd started", "pid", os.Getpid(), "address", s.cfg.SocketPath)

	// 5. Start background idle session & LSP eviction loop
	s.sessions.StartEvictionLoop(s.ctx, time.Minute, s.cfg.IdleTimeout.Duration())
	if s.lspMgr != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			t := time.NewTicker(time.Minute)
			defer t.Stop()
			for {
				select {
				case <-s.ctx.Done():
					return
				case <-t.C:
					s.lspMgr.EvictIdle()
					if s.lgRuntime != nil {
						s.lgRuntime.EvictIdle()
					}
				}
			}
		}()
	}

	// 6. Start accept loop
	s.wg.Add(1)
	go s.acceptLoop()

	return nil
}

// Stop initiates a graceful shutdown of the daemon, closing connections and cleaning up the PID file.
func (s *Server) Stop() error {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return nil
	}
	s.running = false

	// Cancel context to notify all workers
	s.cancel()

	// Close listener to unblock acceptLoop()
	var closeErr error
	if s.listener != nil {
		closeErr = s.listener.Close()
	}

	// Close all active client connections
	for conn := range s.conns {
		_ = conn.Close()
	}
	s.mu.Unlock()

	// Wait for background connection handlers and accept loop to exit
	s.wg.Wait()

	// Remove PID file
	if err := RemovePID(s.cfg.PIDFile()); err != nil {
		slog.Warn("failed to remove PID file during shutdown", "error", err)
	}

	if s.lspMgr != nil {
		s.lspMgr.Close()
	}
	if s.lgRuntime != nil {
		s.lgRuntime.StopLocal()
	}

	if s.store != nil {
		if err := s.store.Close(); err != nil {
			slog.Warn("failed to close sqlite store", "error", err)
		}
		s.store = nil
	}

	slog.Info("agentd cleanly stopped")
	return closeErr
}

// acceptLoop accepts incoming client connections until the server is stopped.
func (s *Server) acceptLoop() {
	defer s.wg.Done()

	for {
		conn, err := s.listener.Accept()
		if err != nil {
			// Check if listener was closed due to server shutdown
			select {
			case <-s.ctx.Done():
				return
			default:
				slog.Debug("accept error", "error", err)
				return
			}
		}

		s.mu.Lock()
		if !s.running {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}

		// Enforce MaxConnections limit
		if s.cfg.MaxConnections > 0 && len(s.conns) >= s.cfg.MaxConnections {
			s.mu.Unlock()
			slog.Warn("rejecting connection: max connections reached", "limit", s.cfg.MaxConnections)
			_ = conn.Close()
			continue
		}

		s.conns[conn] = struct{}{}
		s.mu.Unlock()

		s.wg.Add(1)
		go s.handleConnection(conn)
	}
}

// handleConnection manages the lifecycle of an individual client connection.
func (s *Server) handleConnection(conn net.Conn) {
	clientInfo := s.clients.Register(conn)
	defer func() {
		s.clients.Unregister(clientInfo.ID)
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		_ = conn.Close()
		s.wg.Done()
	}()

	fc := protocol.NewFramedConn(conn)

	for {
		env, err := fc.ReadEnvelope()
		if err != nil {
			// Client disconnected or closed connection; sessions remain running detached.
			return
		}

		if err := s.dispatchEnvelope(fc, env, clientInfo); err != nil {
			return
		}
	}
}

func (s *Server) dispatchEnvelope(fc *protocol.FramedConn, env *protocol.MessageEnvelope, clientInfo *ClientInfo) error {
	writeResult := func(res any) error {
		b, err := json.Marshal(res)
		if err != nil {
			return err
		}
		return fc.WriteEnvelope(&protocol.MessageEnvelope{
			JSONRPC:   protocol.JSONRPCVersion,
			ID:        env.ID,
			Result:    b,
			Timestamp: env.Timestamp,
		})
	}
	writeErr := func(code int, msg string) error {
		return fc.WriteEnvelope(&protocol.MessageEnvelope{
			JSONRPC: protocol.JSONRPCVersion,
			ID:      env.ID,
			Error: &protocol.RPCError{
				Code:    code,
				Message: msg,
			},
			Timestamp: env.Timestamp,
		})
	}

	switch env.Method {
	case "ping":
		return writeResult("pong")

	case "session.create":
		var params struct {
			WorkingDir string `json:"working_dir"`
			GitBranch  string `json:"git_branch"`
		}
		if len(env.Params) > 0 {
			_ = json.Unmarshal(env.Params, &params)
		}
		sess := s.sessions.CreateSession(params.WorkingDir, params.GitBranch)
		if s.lspMgr != nil {
		s.lspMgr.Close()
	}
	if s.lgRuntime != nil {
		s.lgRuntime.StopLocal()
	}

	if s.store != nil {
			_ = s.store.UpsertSession(s.ctx, store.SessionRecord{
				ID:         sess.ID,
				WorkingDir: params.WorkingDir,
				GitBranch:  params.GitBranch,
				State:      string(sess.State),
			})
		}
		if !clientInfo.Subscribed[sess.ID] {
			s.clients.Subscribe(clientInfo.ID, sess.ID)
			s.forwardSessionEvents(fc, sess.ID)
		}
		return writeResult(map[string]string{"session_id": sess.ID})

	case "session.resume":
		var params struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		sess, ok := s.sessions.Get(params.SessionID)
		if !ok {
			return writeErr(protocol.ErrCodeInvalidParams, "session not found")
		}
		if !clientInfo.Subscribed[sess.ID] {
			s.clients.Subscribe(clientInfo.ID, sess.ID)
			s.forwardSessionEvents(fc, sess.ID)
		}
		return writeResult(map[string]any{"session_id": sess.ID, "state": sess.State})

	case "session.attach":
		var params struct {
			SessionID  string `json:"session_id"`
			AfterSeqID uint64 `json:"after_seq_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}

		var sessState string
		var workingDir string
		if sess, ok := s.sessions.Get(params.SessionID); ok {
			sessState = string(sess.State)
			workingDir = sess.WorkingDir
		} else if s.store != nil {
			rec, err := s.store.GetSession(s.ctx, params.SessionID)
			if err != nil {
				return writeErr(protocol.ErrCodeInvalidParams, "session not found")
			}
			sessState = rec.State
			workingDir = rec.WorkingDir
		} else {
			return writeErr(protocol.ErrCodeInvalidParams, "session not found")
		}

		var messages []store.MessageRecord
		if s.lspMgr != nil {
		s.lspMgr.Close()
	}
	if s.lgRuntime != nil {
		s.lgRuntime.StopLocal()
	}

	if s.store != nil {
			messages, _ = s.store.ListMessages(s.ctx, params.SessionID)
		}
		var replay []*protocol.MessageEnvelope
		if s.broker != nil {
			replay = s.broker.GetReplay(params.SessionID, params.AfterSeqID)
		}

		if !clientInfo.Subscribed[params.SessionID] {
			s.clients.Subscribe(clientInfo.ID, params.SessionID)
			s.forwardSessionEvents(fc, params.SessionID)
		}

		return writeResult(map[string]any{
			"session_id":    params.SessionID,
			"state":         sessState,
			"working_dir":   workingDir,
			"messages":      messages,
			"replay_events": replay,
		})

	case "session.list":
		type sessionSummary struct {
			ID         string `json:"id"`
			WorkingDir string `json:"working_dir"`
			State      string `json:"state"`
			Active     bool   `json:"active"`
		}
		byID := make(map[string]sessionSummary)
		if s.lspMgr != nil {
		s.lspMgr.Close()
	}
	if s.lgRuntime != nil {
		s.lgRuntime.StopLocal()
	}

	if s.store != nil {
			if recs, err := s.store.ListSessions(s.ctx); err == nil {
				for _, r := range recs {
					byID[r.ID] = sessionSummary{
						ID:         r.ID,
						WorkingDir: r.WorkingDir,
						State:      r.State,
					}
				}
			}
		}
		for _, sess := range s.sessions.List() {
			byID[sess.ID] = sessionSummary{
				ID:         sess.ID,
				WorkingDir: sess.WorkingDir,
				State:      string(sess.State),
				Active:     true,
			}
		}
		list := make([]sessionSummary, 0, len(byID))
		for _, item := range byID {
			list = append(list, item)
		}
		return writeResult(list)

	case "session.kill":
		var params struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		if err := s.sessions.Terminate(params.SessionID); err != nil {
			return writeErr(protocol.ErrCodeInvalidParams, err.Error())
		}
		if s.lspMgr != nil {
		s.lspMgr.Close()
	}
	if s.lgRuntime != nil {
		s.lgRuntime.StopLocal()
	}

	if s.store != nil {
			if rec, err := s.store.GetSession(s.ctx, params.SessionID); err == nil {
				rec.State = string(session.StateTerminated)
				_ = s.store.UpsertSession(s.ctx, *rec)
			}
		}
		return writeResult(map[string]string{"status": "terminated"})

	case "session.logs":
		var params struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		var messages []store.MessageRecord
		if s.lspMgr != nil {
		s.lspMgr.Close()
	}
	if s.lgRuntime != nil {
		s.lgRuntime.StopLocal()
	}

	if s.store != nil {
			messages, _ = s.store.ListMessages(s.ctx, params.SessionID)
		}
		return writeResult(messages)

	case "session.compact":
		var params struct {
			SessionID string `json:"session_id"`
			Focus     string `json:"focus"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		if _, ok := s.sessions.Get(params.SessionID); !ok {
			return writeErr(protocol.ErrCodeInvalidParams, "session not found")
		}
		if s.broker != nil {
			_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.compacted", params.SessionID), params.SessionID, map[string]any{
				"session_id": params.SessionID,
				"focus":      params.Focus,
			})
		}
		return writeResult(map[string]string{"status": "compacted"})

	case "daemon.status":
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return writeResult(map[string]any{
			"pid":               os.Getpid(),
			"uptime_seconds":    int64(time.Since(s.startedAt).Seconds()),
			"active_sessions":   s.sessions.Count(),
			"connected_clients": s.clients.Count(),
			"alloc_bytes":       ms.Alloc,
			"sys_bytes":         ms.Sys,
		})

	case "session.prompt":
		var params struct {
			SessionID string `json:"session_id"`
			Prompt    string `json:"prompt"`
			Mode      string `json:"mode"` // "", "steer", "follow_up"
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id and prompt are required")
		}
		sess, ok := s.sessions.Get(params.SessionID)
		if !ok {
			return writeErr(protocol.ErrCodeInvalidParams, "session not found")
		}
		if sess.IsBusy() {
			if params.Mode == "follow_up" {
				sess.EnqueueFollowUp(params.Prompt)
				return writeResult(map[string]string{"status": "queued_follow_up"})
			}
			sess.EnqueueSteer(params.Prompt)
			return writeResult(map[string]string{"status": "queued_steer"})
		}
		if s.promptHandler != nil {
			s.promptHandler(sess, params.Prompt)
		}
		return writeResult(map[string]string{"status": "accepted"})

	case "session.queue_pop":
		var params struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		sess, ok := s.sessions.Get(params.SessionID)
		if !ok {
			return writeErr(protocol.ErrCodeInvalidParams, "session not found")
		}
		text, found := sess.PopQueued()
		return writeResult(map[string]any{"found": found, "prompt": text})

	case "session.cancel":
		var params struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		sess, ok := s.sessions.Get(params.SessionID)
		if !ok {
			return writeErr(protocol.ErrCodeInvalidParams, "session not found")
		}
		sess.Cancel()
		_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.finished", sess.ID), sess.ID, map[string]any{
			"session_id": sess.ID,
			"cancelled":  true,
		})
		return writeResult(map[string]string{"status": "cancelled"})

	case "session.set_thinking":
		var params struct {
			SessionID string `json:"session_id"`
			Level     string `json:"level"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		sess, ok := s.sessions.Get(params.SessionID)
		if !ok {
			return writeErr(protocol.ErrCodeInvalidParams, "session not found")
		}
		sess.SetMetadata("thinking_level", params.Level)
		return writeResult(map[string]string{"status": "ok", "thinking_level": params.Level})

	case "session.set_mode":
		var params struct {
			SessionID string `json:"session_id"`
			Mode      string `json:"mode"` // "build" or "plan"
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		sess, ok := s.sessions.Get(params.SessionID)
		if !ok {
			return writeErr(protocol.ErrCodeInvalidParams, "session not found")
		}
		mode := strings.ToLower(strings.TrimSpace(params.Mode))
		if mode != "build" && mode != "plan" {
			return writeErr(protocol.ErrCodeInvalidParams, "mode must be build or plan")
		}
		sess.SetMetadata("primary_mode", mode)
		return writeResult(map[string]string{"status": "ok", "mode": mode})

	case "session.resume_interrupt":
		var params struct {
			SessionID   string `json:"session_id"`
			RuntimeID   string `json:"runtime_id"`
			ThreadID    string `json:"thread_id"`
			InterruptID string `json:"interrupt_id"`
			Payload     any    `json:"payload"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		rtID := params.RuntimeID
		if rtID == "" {
			if sess, ok := s.sessions.Get(params.SessionID); ok {
				if v, ok := sess.GetMetadata("runtime"); ok {
					rtID, _ = v.(string)
				}
			}
		}
		rt, ok := s.runtimes.Get(rtID)
		if !ok {
			return writeErr(protocol.ErrCodeInvalidParams, "runtime not found: "+rtID)
		}
		threadID := params.ThreadID
		if threadID == "" {
			threadID = params.SessionID
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			ch, err := rt.ResumeInterrupt(s.ctx, threadID, params.InterruptID, params.Payload)
			if err != nil {
				_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.failed", params.SessionID), params.SessionID, map[string]any{
					"session_id": params.SessionID,
					"error":      err.Error(),
				})
				return
			}
			_, intr, runErr := agentrt.BridgeEventsToBroker(s.broker, params.SessionID, ch)
			if runErr != nil {
				_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.failed", params.SessionID), params.SessionID, map[string]any{
					"session_id": params.SessionID,
					"error":      runErr.Error(),
				})
				return
			}
			if intr == nil {
				_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.finished", params.SessionID), params.SessionID, map[string]any{
					"session_id": params.SessionID,
				})
			}
		}()
		return writeResult(map[string]string{"status": "resuming"})

	case "agent.list":
		var params struct {
			WorkingDir string `json:"working_dir"`
		}
		if len(env.Params) > 0 {
			_ = json.Unmarshal(env.Params, &params)
		}
		cfgDir := ""
		if s.cfg != nil {
			cfgDir = s.cfg.ConfigDir
		}
		profiles := agents.Discover(params.WorkingDir, params.WorkingDir, cfgDir)
		return writeResult(agents.ListSorted(profiles))

	case "session.tree":
		var params struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		if s.store == nil {
			return writeErr(protocol.ErrCodeInternalError, "store unavailable")
		}
		tree, err := s.store.GetSessionTree(s.ctx, params.SessionID)
		if err != nil {
			return writeErr(protocol.ErrCodeInvalidParams, err.Error())
		}
		return writeResult(tree)

	case "session.switch_branch":
		var params struct {
			SessionID     string `json:"session_id"`
			TargetNodeID  string `json:"target_node_id"`
			BranchSummary string `json:"branch_summary"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		if s.store == nil {
			return writeErr(protocol.ErrCodeInternalError, "store unavailable")
		}
		if err := s.store.SwitchBranch(s.ctx, params.SessionID, params.TargetNodeID, params.BranchSummary); err != nil {
			return writeErr(protocol.ErrCodeInvalidParams, err.Error())
		}
		if sess, ok := s.sessions.Get(params.SessionID); ok {
			sess.SetHistory(nil) // rehydrate on next turn from active branch
		}
		return writeResult(map[string]string{"status": "switched", "head_node_id": params.TargetNodeID})

	case "session.fork":
		var params struct {
			SessionID string `json:"session_id"`
			NodeID    string `json:"node_id"`
			NewID     string `json:"new_session_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		if s.store == nil {
			return writeErr(protocol.ErrCodeInternalError, "store unavailable")
		}
		forkID, err := s.store.ForkSession(s.ctx, params.SessionID, params.NodeID, params.NewID)
		if err != nil {
			return writeErr(protocol.ErrCodeInvalidParams, err.Error())
		}
		return writeResult(map[string]string{"session_id": forkID})

	case "session.export_jsonl":
		var params struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		if s.store == nil {
			return writeErr(protocol.ErrCodeInternalError, "store unavailable")
		}
		data, err := s.store.ExportPiJSONL(s.ctx, params.SessionID)
		if err != nil {
			return writeErr(protocol.ErrCodeInvalidParams, err.Error())
		}
		return writeResult(map[string]string{"jsonl": string(data)})

	case "session.import_jsonl":
		var params struct {
			WorkingDir string `json:"working_dir"`
			SessionID  string `json:"session_id"`
			JSONL      string `json:"jsonl"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.JSONL == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "jsonl is required")
		}
		if s.store == nil {
			return writeErr(protocol.ErrCodeInternalError, "store unavailable")
		}
		sid, err := s.store.ImportPiJSONL(s.ctx, params.WorkingDir, params.SessionID, strings.NewReader(params.JSONL))
		if err != nil {
			return writeErr(protocol.ErrCodeInvalidParams, err.Error())
		}
		return writeResult(map[string]string{"session_id": sid})

	case "session.undo":
		var params struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		if s.store == nil {
			return writeErr(protocol.ErrCodeInternalError, "store unavailable")
		}
		rec, err := s.store.PopUndoSnapshot(s.ctx, params.SessionID)
		if err != nil {
			return writeErr(protocol.ErrCodeInvalidParams, "nothing to undo")
		}
		workDir := s.resolveSessionWorkingDir(params.SessionID)
		if workDir != "" && rec.PreTreeOID != "" {
			if err := snapshot.NewStore(s.cfg.LokiDir).Restore(s.ctx, workDir, rec.PreTreeOID); err != nil {
				return writeErr(protocol.ErrCodeInternalError, err.Error())
			}
		}
		if sess, ok := s.sessions.Get(params.SessionID); ok {
			sess.SetHistory(nil)
		}
		return writeResult(map[string]string{"status": "undone", "tree_oid": rec.PreTreeOID})

	case "session.redo":
		var params struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		if s.store == nil {
			return writeErr(protocol.ErrCodeInternalError, "store unavailable")
		}
		rec, err := s.store.PopRedoSnapshot(s.ctx, params.SessionID)
		if err != nil {
			return writeErr(protocol.ErrCodeInvalidParams, "nothing to redo")
		}
		workDir := s.resolveSessionWorkingDir(params.SessionID)
		if workDir != "" && rec.PostTreeOID != "" {
			if err := snapshot.NewStore(s.cfg.LokiDir).Restore(s.ctx, workDir, rec.PostTreeOID); err != nil {
				return writeErr(protocol.ErrCodeInternalError, err.Error())
			}
		}
		if sess, ok := s.sessions.Get(params.SessionID); ok {
			sess.SetHistory(nil)
		}
		return writeResult(map[string]string{"status": "redone", "tree_oid": rec.PostTreeOID})

	case "session.diff":
		var params struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil || params.SessionID == "" {
			return writeErr(protocol.ErrCodeInvalidParams, "session_id is required")
		}
		if s.store == nil {
			return writeErr(protocol.ErrCodeInternalError, "store unavailable")
		}
		rec, err := s.store.LatestSnapshot(s.ctx, params.SessionID)
		if err != nil {
			return writeResult(map[string]string{"diff": ""})
		}
		workDir := s.resolveSessionWorkingDir(params.SessionID)
		if workDir == "" || rec.PreTreeOID == "" {
			return writeResult(map[string]string{"diff": ""})
		}
		patch, err := snapshot.NewStore(s.cfg.LokiDir).Diff(s.ctx, workDir, rec.PreTreeOID, "")
		if err != nil {
			return writeErr(protocol.ErrCodeInternalError, err.Error())
		}
		return writeResult(map[string]string{"diff": patch})

	case "usage.stats":
		var params struct {
			Days int `json:"days"`
		}
		if len(env.Params) > 0 {
			_ = json.Unmarshal(env.Params, &params)
		}
		if s.store == nil {
			return writeResult(&store.UsageStats{Days: params.Days})
		}
		stats, err := s.store.GetUsageStats(s.ctx, params.Days)
		if err != nil {
			return writeErr(protocol.ErrCodeInternalError, err.Error())
		}
		return writeResult(stats)

	default:
		return writeErr(protocol.ErrCodeMethodNotFound, "method not found: "+env.Method)
	}
}

func (s *Server) resolveSessionWorkingDir(sessionID string) string {
	if sess, ok := s.sessions.Get(sessionID); ok && sess.WorkingDir != "" {
		return sess.WorkingDir
	}
	if s.lspMgr != nil {
		s.lspMgr.Close()
	}
	if s.lgRuntime != nil {
		s.lgRuntime.StopLocal()
	}

	if s.store != nil {
		if rec, err := s.store.GetSession(s.ctx, sessionID); err == nil {
			return rec.WorkingDir
		}
	}
	return ""
}

func (s *Server) forwardSessionEvents(fc *protocol.FramedConn, sessionID string) {
	if s.broker == nil {
		return
	}
	subID := fmt.Sprintf("conn-%p-%s", fc, sessionID)
	sub := s.broker.Subscribe(subID, []string{"session." + sessionID + ".>"})
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.broker.Unsubscribe(sub.ID)

		prefix := "session." + sessionID + "."
		for {
			select {
			case <-s.ctx.Done():
				return
			case ev, ok := <-sub.Queue:
				if !ok {
					return
				}
				env := *ev
				env.Method = strings.TrimPrefix(env.Method, prefix)
				if err := fc.WriteEnvelope(&env); err != nil {
					return
				}
			}
		}
	}()
}

// IsRunning reports whether the server is actively running.
func (s *Server) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// EventBroker returns the internal pub/sub broker.
func (s *Server) EventBroker() *events.EventBroker {
	return s.broker
}
