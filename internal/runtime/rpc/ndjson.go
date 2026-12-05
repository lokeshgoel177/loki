package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// SessionDriver connects Pi-style NDJSON stdin/stdout RPC commands to a Loki backend.
type SessionDriver interface {
	CreateSession(ctx context.Context, cwd string) (string, error)
	Prompt(ctx context.Context, sessionID, text, mode string) error
	Abort(ctx context.Context, sessionID string) error
	Compact(ctx context.Context, sessionID, focus string) error
	SwitchBranch(ctx context.Context, sessionID, nodeID string) error
	GetState(ctx context.Context, sessionID string) (any, error)
}

type ndjsonCmd struct {
	ID        string `json:"id,omitempty"`
	Type      string `json:"type"`
	SessionID string `json:"session_id,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	Message   string `json:"message,omitempty"`
	Focus     string `json:"focus,omitempty"`
	NodeID    string `json:"node_id,omitempty"`
}

// ServeNDJSON runs a Pi-compatible line-delimited JSON RPC loop on in/out.
func ServeNDJSON(ctx context.Context, in io.Reader, out io.Writer, drv SessionDriver, activeSession string) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var writeMu sync.Mutex
	emit := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		_, _ = out.Write(append(b, '\n'))
		writeMu.Unlock()
	}

	replyOK := func(cmd ndjsonCmd, data any) {
		emit(map[string]any{"type": "response", "command": cmd.Type, "id": cmd.ID, "success": true, "data": data})
	}
	replyErr := func(cmd ndjsonCmd, err error) {
		emit(map[string]any{"type": "response", "command": cmd.Type, "id": cmd.ID, "success": false, "error": err.Error()})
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
		var cmd ndjsonCmd
		if err := json.Unmarshal(line, &cmd); err != nil {
			replyErr(cmd, fmt.Errorf("invalid json: %w", err))
			continue
		}
		sid := cmd.SessionID
		if sid == "" {
			sid = activeSession
		}

		switch cmd.Type {
		case "new_session":
			created, err := drv.CreateSession(ctx, cmd.Cwd)
			if err != nil {
				replyErr(cmd, err)
				continue
			}
			activeSession = created
			replyOK(cmd, map[string]string{"session_id": created})
		case "prompt":
			if err := drv.Prompt(ctx, sid, cmd.Message, ""); err != nil {
				replyErr(cmd, err)
				continue
			}
			replyOK(cmd, map[string]string{"status": "accepted"})
		case "steer":
			if err := drv.Prompt(ctx, sid, cmd.Message, "steer"); err != nil {
				replyErr(cmd, err)
				continue
			}
			replyOK(cmd, map[string]string{"status": "queued_steer"})
		case "follow_up":
			if err := drv.Prompt(ctx, sid, cmd.Message, "follow_up"); err != nil {
				replyErr(cmd, err)
				continue
			}
			replyOK(cmd, map[string]string{"status": "queued_follow_up"})
		case "abort":
			if err := drv.Abort(ctx, sid); err != nil {
				replyErr(cmd, err)
				continue
			}
			replyOK(cmd, map[string]string{"status": "aborted"})
		case "compact":
			if err := drv.Compact(ctx, sid, cmd.Focus); err != nil {
				replyErr(cmd, err)
				continue
			}
			replyOK(cmd, map[string]string{"status": "compacted"})
		case "switch_branch":
			if err := drv.SwitchBranch(ctx, sid, cmd.NodeID); err != nil {
				replyErr(cmd, err)
				continue
			}
			replyOK(cmd, map[string]string{"status": "switched"})
		case "get_state":
			st, err := drv.GetState(ctx, sid)
			if err != nil {
				replyErr(cmd, err)
				continue
			}
			replyOK(cmd, st)
		default:
			replyErr(cmd, fmt.Errorf("unknown command %q", cmd.Type))
		}
	}
	return scanner.Err()
}
