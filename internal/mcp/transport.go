package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
)

// Transport abstracts a JSON-RPC 2.0 connection to an MCP server.
type Transport interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
	Closed() <-chan struct{}
	Close() error
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      uint64 `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      uint64          `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// StdioTransport communicates with an MCP subprocess over stdin/stdout JSON lines.
type StdioTransport struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	writeM sync.Mutex

	mu      sync.Mutex
	pending map[uint64]chan rpcResponse
	nextID  atomic.Uint64
	closed  chan struct{}
	once    sync.Once
}

// NewStdioTransport spawns an MCP server subprocess and starts its reader loop.
func NewStdioTransport(ctx context.Context, cfg ServerConfig) (*StdioTransport, error) {
	if strings.TrimSpace(cfg.Command) == "" {
		return nil, errors.New("mcp: stdio transport requires command")
	}

	cmd := exec.CommandContext(ctx, cfg.Command, cfg.Args...)
	if len(cfg.Env) > 0 {
		env := os.Environ()
		for k, v := range cfg.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp: start %q: %w", cfg.Command, err)
	}

	t := &StdioTransport{
		cmd:     cmd,
		stdin:   stdin,
		pending: make(map[uint64]chan rpcResponse),
		closed:  make(chan struct{}),
	}

	go t.readLoop(stdout)
	return t, nil
}

func (t *StdioTransport) readLoop(stdout io.Reader) {
	defer func() {
		_ = t.cmd.Wait()
		t.once.Do(func() { close(t.closed) })
		t.mu.Lock()
		for id, ch := range t.pending {
			close(ch)
			delete(t.pending, id)
		}
		t.mu.Unlock()
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var resp rpcResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil || resp.ID == 0 {
			continue
		}
		t.mu.Lock()
		ch, ok := t.pending[resp.ID]
		if ok {
			delete(t.pending, resp.ID)
		}
		t.mu.Unlock()
		if ok {
			ch <- resp
			close(ch)
		}
	}
}

// Call sends a JSON-RPC request over stdin and awaits the matching response.
func (t *StdioTransport) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := t.nextID.Add(1)
	ch := make(chan rpcResponse, 1)

	t.mu.Lock()
	select {
	case <-t.closed:
		t.mu.Unlock()
		return nil, io.EOF
	default:
	}
	t.pending[id] = ch
	t.mu.Unlock()

	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		t.mu.Lock()
		delete(t.pending, id)
		t.mu.Unlock()
		return nil, err
	}

	t.writeM.Lock()
	_, err = t.stdin.Write(append(payload, '\n'))
	t.writeM.Unlock()
	if err != nil {
		t.mu.Lock()
		delete(t.pending, id)
		t.mu.Unlock()
		return nil, err
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.closed:
		return nil, io.EOF
	case resp, ok := <-ch:
		if !ok {
			return nil, io.EOF
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("mcp error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	}
}

func (t *StdioTransport) Closed() <-chan struct{} { return t.closed }

func (t *StdioTransport) Close() error {
	_ = t.stdin.Close()
	if t.cmd.Process != nil {
		_ = t.cmd.Process.Kill()
	}
	t.once.Do(func() { close(t.closed) })
	return nil
}

// SSETransport communicates with a remote HTTP/SSE or Streamable HTTP MCP endpoint.
type SSETransport struct {
	url       string
	headers   map[string]string
	sessionID string
	mu        sync.RWMutex
	client    *http.Client
	nextID    atomic.Uint64
	closed    chan struct{}
	once      sync.Once
}

// NewSSETransport creates an HTTP/SSE or Streamable HTTP MCP transport.
func NewSSETransport(url string) (*SSETransport, error) {
	return NewHTTPTransport(ServerConfig{URL: url})
}

// NewHTTPTransport creates a configured HTTP/SSE/Streamable-HTTP transport supporting Bearer & custom headers.
func NewHTTPTransport(cfg ServerConfig) (*SSETransport, error) {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, errors.New("mcp: http/sse transport requires url")
	}
	hdrs := make(map[string]string, len(cfg.Headers)+1)
	for k, v := range cfg.Headers {
		hdrs[k] = v
	}
	if strings.TrimSpace(cfg.BearerToken) != "" {
		hdrs["Authorization"] = "Bearer " + strings.TrimSpace(cfg.BearerToken)
	}
	return &SSETransport{
		url:     strings.TrimRight(cfg.URL, "/"),
		headers: hdrs,
		client:  &http.Client{},
		closed:  make(chan struct{}),
	}, nil
}

func (t *SSETransport) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := t.nextID.Add(1)
	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	t.mu.RLock()
	if t.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", t.sessionID)
	}
	t.mu.RUnlock()

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
		t.mu.Lock()
		t.sessionID = sid
		t.mu.Unlock()
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("mcp: http status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}

	var rawBody []byte
	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data:") {
				rawBody = []byte(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
				break
			}
		}
	} else {
		rawBody, err = io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
	}

	var rpcResp rpcResponse
	if err := json.Unmarshal(rawBody, &rpcResp); err != nil {
		return nil, fmt.Errorf("mcp: decode response: %w", err)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("mcp error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
	}
	return rpcResp.Result, nil
}

func (t *SSETransport) Closed() <-chan struct{} { return t.closed }
func (t *SSETransport) Close() error {
	t.once.Do(func() { close(t.closed) })
	return nil
}
