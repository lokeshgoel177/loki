package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/lokeshgoel177/loki/internal/tools"
)

// ToolSpec describes a tool advertised by an MCP server via tools/list.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type managedServer struct {
	name string
	cfg  ServerConfig

	mu        sync.RWMutex
	transport Transport
	tools     []ToolSpec
	restarts  int
}

// Manager supervises shared MCP server instances across all agent sessions.
type Manager struct {
	mu          sync.RWMutex
	servers     map[string]*managedServer
	baseBackoff time.Duration
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
}

// NewManager constructs an MCP Manager.
func NewManager(baseBackoff time.Duration) *Manager {
	if baseBackoff <= 0 {
		baseBackoff = 200 * time.Millisecond
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		servers:     make(map[string]*managedServer),
		baseBackoff: baseBackoff,
		ctx:         ctx,
		cancel:      cancel,
	}
}

// StartAll launches and initializes all servers defined in cfg, discovering
// their tools and registering them into registry (if non-nil).
func (m *Manager) StartAll(cfg *Config, registry *tools.Registry) error {
	if cfg == nil {
		return nil
	}
	for name, sc := range cfg.MCPServers {
		if err := m.StartServer(name, sc, registry); err != nil {
			return err
		}
	}
	return nil
}

// StartServer starts a single named MCP server and supervises it for crashes.
func (m *Manager) StartServer(name string, sc ServerConfig, registry *tools.Registry) error {
	srv := &managedServer{
		name: name,
		cfg:  sc,
	}

	if err := m.connectAndDiscover(srv, registry); err != nil {
		return err
	}

	m.mu.Lock()
	m.servers[name] = srv
	m.mu.Unlock()

	m.wg.Add(1)
	go m.supervise(srv, registry)
	return nil
}

func (m *Manager) connectAndDiscover(srv *managedServer, registry *tools.Registry) error {
	var tr Transport
	var err error

	switch strings.ToLower(srv.cfg.Transport) {
	case "", "stdio":
		tr, err = NewStdioTransport(m.ctx, srv.cfg)
	case "sse", "http", "streamable_http":
		tr, err = NewHTTPTransport(srv.cfg)
	default:
		return fmt.Errorf("mcp: unsupported transport %q for server %q", srv.cfg.Transport, srv.name)
	}
	if err != nil {
		return err
	}

	initCtx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
	defer cancel()
	_, _ = tr.Call(initCtx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"clientInfo":      map[string]string{"name": "loki", "version": "0.1.0"},
	})

	rawTools, err := tr.Call(initCtx, "tools/list", nil)
	if err != nil {
		_ = tr.Close()
		return fmt.Errorf("mcp: tools/list for %q: %w", srv.name, err)
	}

	var listResp struct {
		Tools []ToolSpec `json:"tools"`
	}
	if err := json.Unmarshal(rawTools, &listResp); err != nil {
		_ = tr.Close()
		return fmt.Errorf("mcp: decode tools/list for %q: %w", srv.name, err)
	}

	srv.mu.Lock()
	srv.transport = tr
	srv.tools = listResp.Tools
	srv.mu.Unlock()

	if registry != nil {
		for _, spec := range listResp.Tools {
			registry.Register(&mcpToolAdapter{
				serverName: srv.name,
				spec:       spec,
				srv:        srv,
			})
		}
	}
	return nil
}

func (m *Manager) supervise(srv *managedServer, registry *tools.Registry) {
	defer m.wg.Done()

	for {
		srv.mu.RLock()
		tr := srv.transport
		srv.mu.RUnlock()
		if tr == nil {
			return
		}

		select {
		case <-m.ctx.Done():
			return
		case <-tr.Closed():
		}

		// Server exited unexpectedly; restart with exponential backoff.
		for attempt := 0; ; attempt++ {
			wait := time.Duration(float64(m.baseBackoff) * math.Pow(2, float64(attempt)))
			if wait > 10*time.Second {
				wait = 10 * time.Second
			}
			timer := time.NewTimer(wait)
			select {
			case <-m.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}

			if err := m.connectAndDiscover(srv, registry); err == nil {
				srv.mu.Lock()
				srv.restarts++
				srv.mu.Unlock()
				break
			}
		}
	}
}

// Restarts returns how many times a named server has been restarted.
func (m *Manager) Restarts(name string) int {
	m.mu.RLock()
	srv, ok := m.servers[name]
	m.mu.RUnlock()
	if !ok {
		return 0
	}
	srv.mu.RLock()
	defer srv.mu.RUnlock()
	return srv.restarts
}

// Close shuts down all managed MCP servers and stops supervision.
func (m *Manager) Close() error {
	m.cancel()
	m.mu.RLock()
	for _, srv := range m.servers {
		srv.mu.RLock()
		tr := srv.transport
		srv.mu.RUnlock()
		if tr != nil {
			_ = tr.Close()
		}
	}
	m.mu.RUnlock()
	m.wg.Wait()
	return nil
}

// mcpToolAdapter exposes an MCP server tool as a standard tools.Tool.
type mcpToolAdapter struct {
	serverName string
	spec       ToolSpec
	srv        *managedServer
}

func (a *mcpToolAdapter) Name() string {
	return fmt.Sprintf("mcp_%s_%s", a.serverName, a.spec.Name)
}

func (a *mcpToolAdapter) Description() string {
	return a.spec.Description
}

func (a *mcpToolAdapter) InputSchema() json.RawMessage {
	if len(a.spec.InputSchema) == 0 {
		return json.RawMessage(`{"type":"object"}`)
	}
	return a.spec.InputSchema
}

func (a *mcpToolAdapter) IsSafe() bool { return false }

func (a *mcpToolAdapter) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	a.srv.mu.RLock()
	tr := a.srv.transport
	a.srv.mu.RUnlock()
	if tr == nil {
		return "", fmt.Errorf("mcp: server %q unavailable", a.serverName)
	}

	var args any = map[string]any{}
	if len(input) > 0 {
		_ = json.Unmarshal(input, &args)
	}

	raw, err := tr.Call(ctx, "tools/call", map[string]any{
		"name":      a.spec.Name,
		"arguments": args,
	})
	if err != nil {
		return "", err
	}

	var callResp struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &callResp); err == nil && len(callResp.Content) > 0 {
		var parts []string
		for _, c := range callResp.Content {
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
		joined := strings.Join(parts, "\n")
		if callResp.IsError {
			return "", fmt.Errorf("mcp tool error: %s", joined)
		}
		return joined, nil
	}
	return string(raw), nil
}
