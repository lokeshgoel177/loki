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

// Client is a thin IPC client for communicating with agentd.
type Client struct {
	cfg       *config.Config
	transport ipc.Transport
	conn      net.Conn
	fc        *protocol.FramedConn

	mu      sync.Mutex
	nextID  int
	pending map[string]chan *protocol.MessageEnvelope

	events chan *protocol.MessageEnvelope
	done   chan struct{}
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
		cfg:       cfg,
		transport: transport,
		conn:      conn,
		fc:        protocol.NewFramedConn(conn),
		pending:   make(map[string]chan *protocol.MessageEnvelope),
		events:    make(chan *protocol.MessageEnvelope, 64),
		done:      make(chan struct{}),
	}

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

func (c *Client) readLoop() {
	defer close(c.done)
	defer close(c.events)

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
			select {
			case c.events <- env:
			default:
			}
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
	_, err := c.Call(ctx, "session.prompt", map[string]string{
		"session_id": sessionID,
		"prompt":     prompt,
	})
	return err
}

// CancelSession sends a cancellation signal for the given session without
// stopping the daemon.
func (c *Client) CancelSession(ctx context.Context, sessionID string) error {
	_, err := c.Call(ctx, "session.cancel", map[string]string{
		"session_id": sessionID,
	})
	return err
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
