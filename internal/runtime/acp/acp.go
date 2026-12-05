package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// Backend connects an ACP stdio server to a real or daemon-backed Loki session engine.
type Backend interface {
	NewSession(ctx context.Context, cwd string) (string, error)
	Prompt(ctx context.Context, sessionID, text string, emitUpdate func(method string, params any)) error
	Cancel(ctx context.Context, sessionID string) error
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// ServeStdio runs a line-delimited JSON-RPC 2.0 Agent Client Protocol (ACP) server
// over in/out streams (allowing Zed, JetBrains, Emacs, and ACP hosts to talk to Loki).
func ServeStdio(ctx context.Context, in io.Reader, out io.Writer, backend Backend) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var writeMu sync.Mutex
	send := func(env rpcEnvelope) error {
		env.JSONRPC = "2.0"
		b, err := json.Marshal(env)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_, err = out.Write(append(b, '\n'))
		return err
	}

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var req rpcEnvelope
		if json.Unmarshal(line, &req) != nil {
			continue
		}

		switch req.Method {
		case "initialize":
			_ = send(rpcEnvelope{
				ID: req.ID,
				Result: map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]string{"name": "loki", "version": "1.0.0"},
					"agentCapabilities": map[string]any{
						"loadSession": true,
					},
				},
			})

		case "session/new", "session/load":
			var p struct {
				Cwd       string `json:"cwd"`
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			sid := p.SessionID
			if req.Method == "session/new" || sid == "" {
				var err error
				sid, err = backend.NewSession(ctx, p.Cwd)
				if err != nil {
					_ = send(rpcEnvelope{ID: req.ID, Error: &struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					}{Code: -32000, Message: err.Error()}})
					continue
				}
			}
			_ = send(rpcEnvelope{ID: req.ID, Result: map[string]string{"sessionId": sid}})

		case "session/prompt":
			var p struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(req.Params, &p)
			text := ""
			for _, blk := range p.Prompt {
				if blk.Text != "" {
					if text != "" {
						text += "\n"
					}
					text += blk.Text
				}
			}
			err := backend.Prompt(ctx, p.SessionID, text, func(method string, params any) {
				rawP, _ := json.Marshal(params)
				_ = send(rpcEnvelope{Method: method, Params: rawP})
			})
			if err != nil {
				_ = send(rpcEnvelope{ID: req.ID, Error: &struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				}{Code: -32000, Message: err.Error()}})
				continue
			}
			_ = send(rpcEnvelope{ID: req.ID, Result: map[string]string{"stopReason": "end_turn"}})

		case "session/cancel":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			_ = backend.Cancel(ctx, p.SessionID)
			if req.ID != nil {
				_ = send(rpcEnvelope{ID: req.ID, Result: map[string]bool{"cancelled": true}})
			}

		default:
			if req.ID != nil {
				_ = send(rpcEnvelope{ID: req.ID, Error: &struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				}{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}})
			}
		}
	}
	return scanner.Err()
}
