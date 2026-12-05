package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ServerConfig describes how to launch a language server for given file extensions.
type ServerConfig struct {
	Language   string   `json:"language"`
	Command    string   `json:"command"`
	Args       []string `json:"args,omitempty"`
	Extensions []string `json:"extensions"`
	Disabled   bool     `json:"disabled,omitempty"`
}

// Diagnostic represents a compiler or type error emitted by an LSP server.
type Diagnostic struct {
	Range struct {
		Start struct {
			Line      int `json:"line"`
			Character int `json:"character"`
		} `json:"start"`
	} `json:"range"`
	Severity int    `json:"severity"` // 1=Error, 2=Warning, 3=Info, 4=Hint
	Message  string `json:"message"`
	Source   string `json:"source,omitempty"`
}

var defaultServerConfigs = []ServerConfig{
	{Language: "go", Command: "gopls", Extensions: []string{".go"}},
	{Language: "typescript", Command: "typescript-language-server", Args: []string{"--stdio"}, Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mjs"}},
	{Language: "python", Command: "pyright-langserver", Args: []string{"--stdio"}, Extensions: []string{".py"}},
	{Language: "rust", Command: "rust-analyzer", Extensions: []string{".rs"}},
	{Language: "c", Command: "clangd", Extensions: []string{".c", ".h", ".cpp", ".hpp", ".cc"}},
	{Language: "lua", Command: "lua-language-server", Extensions: []string{".lua"}},
}

// Manager coordinates shared lazy-started LSP client processes with idle eviction.
type Manager struct {
	mu          sync.Mutex
	configs     map[string]ServerConfig // keyed by lowercase file extension
	clients     map[string]*Client      // keyed by "<lang>|<workspace>"
	idleTimeout time.Duration
	lookPath    func(string) (string, error)
}

// NewManager initializes an LSP Manager with optional idle timeout (default 15m).
func NewManager(configPath string, idleTimeout time.Duration) *Manager {
	if idleTimeout <= 0 {
		idleTimeout = 15 * time.Minute
	}
	m := &Manager{
		configs:     make(map[string]ServerConfig),
		clients:     make(map[string]*Client),
		idleTimeout: idleTimeout,
		lookPath:    exec.LookPath,
	}
	for _, cfg := range defaultServerConfigs {
		m.RegisterConfig(cfg)
	}
	if configPath != "" {
		if raw, err := os.ReadFile(configPath); err == nil {
			var custom map[string]ServerConfig
			if json.Unmarshal(raw, &custom) == nil {
				for _, cfg := range custom {
					m.RegisterConfig(cfg)
				}
			}
		}
	}
	return m
}

// RegisterConfig registers or overrides an LSP server configuration.
func (m *Manager) RegisterConfig(cfg ServerConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ext := range cfg.Extensions {
		m.configs[strings.ToLower(ext)] = cfg
	}
}

// EvictIdle stops LSP processes that have been unused longer than idleTimeout.
func (m *Manager) EvictIdle() int {
	m.mu.Lock()
	now := time.Now()
	var stale []*Client
	for k, c := range m.clients {
		if now.Sub(c.LastUsed()) >= m.idleTimeout {
			stale = append(stale, c)
			delete(m.clients, k)
		}
	}
	m.mu.Unlock()

	for _, c := range stale {
		_ = c.Close()
	}
	return len(stale)
}

// Close terminates all running LSP servers managed by agentd.
func (m *Manager) Close() {
	m.mu.Lock()
	all := make([]*Client, 0, len(m.clients))
	for k, c := range m.clients {
		all = append(all, c)
		delete(m.clients, k)
	}
	m.mu.Unlock()
	for _, c := range all {
		_ = c.Close()
	}
}

// GetOrStart lazily returns a shared Client for filePath within workspaceRoot.
// Returns (nil, nil) cleanly if no language server applies or its binary is not installed.
func (m *Manager) GetOrStart(ctx context.Context, workspaceRoot, filePath string) (*Client, error) {
	ext := strings.ToLower(filepath.Ext(filePath))
	m.mu.Lock()
	cfg, ok := m.configs[ext]
	if !ok || cfg.Disabled {
		m.mu.Unlock()
		return nil, nil
	}
	key := cfg.Language + "|" + filepath.Clean(workspaceRoot)
	if existing, exists := m.clients[key]; exists {
		m.mu.Unlock()
		existing.touch()
		return existing, nil
	}
	m.mu.Unlock()

	if _, err := m.lookPath(cfg.Command); err != nil {
		return nil, nil
	}

	c, err := StartProcessClient(ctx, cfg.Command, cfg.Args, workspaceRoot)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if existing, exists := m.clients[key]; exists {
		m.mu.Unlock()
		_ = c.Close()
		existing.touch()
		return existing, nil
	}
	m.clients[key] = c
	m.mu.Unlock()
	return c, nil
}

// PostEditDiagnostics notifies the matching LSP server of a file change and returns
// formatted error/warning diagnostics (bounded timeout so slow servers never block edits).
func (m *Manager) PostEditDiagnostics(ctx context.Context, workspaceRoot, filePath string) string {
	c, err := m.GetOrStart(ctx, workspaceRoot, filePath)
	if err != nil || c == nil {
		return ""
	}
	diags, err := c.SyncAndCollectDiagnostics(ctx, filePath, 1200*time.Millisecond)
	if err != nil || len(diags) == 0 {
		return ""
	}
	var b strings.Builder
	for _, d := range diags {
		if d.Severity > 2 { // focus on errors (1) and warnings (2)
			continue
		}
		sev := "error"
		if d.Severity == 2 {
			sev = "warning"
		}
		b.WriteString(fmt.Sprintf("%s:%d:%d [%s]: %s\n",
			filePath, d.Range.Start.Line+1, d.Range.Start.Character+1, sev, d.Message))
	}
	return strings.TrimSpace(b.String())
}

// Client speaks LSP JSON-RPC 2.0 (Content-Length framed) over streams/subprocess pipes.
type Client struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser

	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  atomic.Int64
	pending map[int64]chan rpcMessage
	diags   map[string][]Diagnostic
	diagCh  chan string
	opened  map[string]int

	lastUsed atomic.Int64
	closed   atomic.Bool
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// StartProcessClient spawns an LSP executable and completes initialize/initialized handshake.
func StartProcessClient(ctx context.Context, command string, args []string, workspaceRoot string) (*Client, error) {
	cmd := exec.Command(command, args...)
	cmd.Dir = workspaceRoot
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := NewStreamClient(cmd, stdin, stdout)
	if err := c.Initialize(ctx, workspaceRoot); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// NewStreamClient wraps an arbitrary bidirectional stream pair for LSP JSON-RPC.
func NewStreamClient(cmd *exec.Cmd, w io.WriteCloser, r io.ReadCloser) *Client {
	c := &Client{
		cmd:     cmd,
		stdin:   w,
		stdout:  r,
		pending: make(map[int64]chan rpcMessage),
		diags:   make(map[string][]Diagnostic),
		diagCh:  make(chan string, 16),
		opened:  make(map[string]int),
	}
	c.touch()
	go c.readLoop()
	return c
}

func (c *Client) touch() {
	c.lastUsed.Store(time.Now().UnixNano())
}

// LastUsed reports when this LSP client last serviced a request.
func (c *Client) LastUsed() time.Time {
	return time.Unix(0, c.lastUsed.Load())
}

// SetLastUsedForTest overrides the idle timer timestamp in tests.
func (c *Client) SetLastUsedForTest(t time.Time) {
	c.lastUsed.Store(t.UnixNano())
}

// Close shuts down the LSP stream and subprocess.
func (c *Client) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	if c.stdout != nil {
		_ = c.stdout.Close()
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
		_, _ = c.cmd.Process.Wait()
	}
	return nil
}

func (c *Client) readLoop() {
	br := bufio.NewReader(c.stdout)
	for {
		msgBytes, err := readLSPFrame(br)
		if err != nil {
			return
		}
		var msg rpcMessage
		if json.Unmarshal(msgBytes, &msg) != nil {
			continue
		}
		if msg.ID != nil {
			c.mu.Lock()
			ch := c.pending[*msg.ID]
			delete(c.pending, *msg.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- msg
				close(ch)
			}
			continue
		}
		if msg.Method == "textDocument/publishDiagnostics" && len(msg.Params) > 0 {
			var p struct {
				URI         string       `json:"uri"`
				Diagnostics []Diagnostic `json:"diagnostics"`
			}
			if json.Unmarshal(msg.Params, &p) == nil {
				c.mu.Lock()
				c.diags[p.URI] = p.Diagnostics
				c.mu.Unlock()
				select {
				case c.diagCh <- p.URI:
				default:
				}
			}
		}
	}
}

// Call invokes an LSP request method and waits for its response.
func (c *Client) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.touch()
	id := c.nextID.Add(1)
	rawParams, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	ch := make(chan rpcMessage, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()

	if err := c.writeMessage(rpcMessage{
		JSONRPC: "2.0",
		ID:      &id,
		Method:  method,
		Params:  rawParams,
	}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case resp := <-ch:
		if resp.Error != nil {
			return nil, fmt.Errorf("lsp %s error (%d): %s", method, resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	}
}

// Notify sends a one-way LSP notification.
func (c *Client) Notify(method string, params any) error {
	c.touch()
	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.writeMessage(rpcMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	})
}

func (c *Client) writeMessage(msg rpcMessage) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := io.WriteString(c.stdin, header); err != nil {
		return err
	}
	_, err = c.stdin.Write(body)
	return err
}

// FileURI converts a local path to a canonical file:// URI.
func FileURI(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	slashed := filepath.ToSlash(abs)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

// Initialize sends initialize + initialized to complete LSP session startup.
func (c *Client) Initialize(ctx context.Context, workspaceRoot string) error {
	params := map[string]any{
		"processId": os.Getpid(),
		"rootUri":   FileURI(workspaceRoot),
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"publishDiagnostics": map[string]any{},
			},
		},
	}
	if _, err := c.Call(ctx, "initialize", params); err != nil {
		return err
	}
	return c.Notify("initialized", map[string]any{})
}

// SyncAndCollectDiagnostics notifies didOpen/didChange for filePath and waits briefly for publishDiagnostics.
func (c *Client) SyncAndCollectDiagnostics(ctx context.Context, filePath string, wait time.Duration) ([]Diagnostic, error) {
	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	uri := FileURI(filePath)
	c.mu.Lock()
	ver := c.opened[uri]
	c.opened[uri] = ver + 1
	c.mu.Unlock()

	if ver == 0 {
		err = c.Notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": strings.TrimPrefix(filepath.Ext(filePath), "."),
				"version":    1,
				"text":       string(content),
			},
		})
	} else {
		err = c.Notify("textDocument/didChange", map[string]any{
			"textDocument": map[string]any{
				"uri":     uri,
				"version": ver + 1,
			},
			"contentChanges": []map[string]string{{"text": string(content)}},
		})
	}
	if err != nil {
		return nil, err
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			c.mu.Lock()
			d := c.diags[uri]
			c.mu.Unlock()
			return d, nil
		case updatedURI := <-c.diagCh:
			if updatedURI == uri {
				c.mu.Lock()
				d := c.diags[uri]
				c.mu.Unlock()
				return d, nil
			}
		}
	}
}

// Query executes a semantic LSP operation at (filePath, line, character) or workspace query.
func (c *Client) Query(ctx context.Context, operation, filePath string, line, character int, query string) (json.RawMessage, error) {
	uri := FileURI(filePath)
	posParams := map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]int{"line": line, "character": character},
	}

	switch operation {
	case "goToDefinition":
		return c.Call(ctx, "textDocument/definition", posParams)
	case "goToImplementation":
		return c.Call(ctx, "textDocument/implementation", posParams)
	case "findReferences":
		posParams["context"] = map[string]bool{"includeDeclaration": true}
		return c.Call(ctx, "textDocument/references", posParams)
	case "hover":
		return c.Call(ctx, "textDocument/hover", posParams)
	case "documentSymbol":
		return c.Call(ctx, "textDocument/documentSymbol", map[string]any{
			"textDocument": map[string]any{"uri": uri},
		})
	case "workspaceSymbol":
		return c.Call(ctx, "workspace/symbol", map[string]any{"query": query})
	case "incomingCalls", "outgoingCalls":
		itemsRaw, err := c.Call(ctx, "textDocument/prepareCallHierarchy", posParams)
		if err != nil {
			return nil, err
		}
		var items []any
		if json.Unmarshal(itemsRaw, &items) != nil || len(items) == 0 {
			return json.RawMessage(`[]`), nil
		}
		method := "callHierarchy/incomingCalls"
		if operation == "outgoingCalls" {
			method = "callHierarchy/outgoingCalls"
		}
		return c.Call(ctx, method, map[string]any{"item": items[0]})
	default:
		return nil, fmt.Errorf("lsp: unsupported operation %q", operation)
	}
}

// WriteLSPFrame writes one Content-Length framed JSON-RPC message to w.
func WriteLSPFrame(w io.Writer, msg any) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, fmt.Sprintf("Content-Length: %d\r\n\r\n", len(b)))
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

func readLSPFrame(br *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "content-length:") {
			val := strings.TrimSpace(line[len("content-length:"):])
			n, perr := strconv.Atoi(val)
			if perr == nil {
				contentLength = n
			}
		}
	}
	if contentLength < 0 {
		return nil, errors.New("lsp: missing Content-Length header")
	}
	buf := make([]byte, contentLength)
	if _, err := io.ReadFull(br, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

var _ = bytes.NewReader
