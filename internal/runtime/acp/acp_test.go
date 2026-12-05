package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

type mockBackend struct{}

func (m *mockBackend) NewSession(_ context.Context, cwd string) (string, error) {
	return "acp-sess-1", nil
}
func (m *mockBackend) Prompt(_ context.Context, sessionID, text string, emit func(string, any)) error {
	emit("session/update", map[string]any{
		"sessionId": sessionID,
		"update": map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]string{"type": "text", "text": "Echo: " + text},
		},
	})
	return nil
}
func (m *mockBackend) Cancel(context.Context, string) error { return nil }

func TestServeStdio_ACPHandshakeAndPrompt(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- ServeStdio(ctx, inR, outW, &mockBackend{})
	}()

	go func() {
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`+"\n")
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/repo"}}`+"\n")
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"acp-sess-1","prompt":[{"type":"text","text":"hi zed"}]}}`+"\n")
		_ = inW.Close()
	}()

	var lines []string
	sc := bufio.NewScanner(outR)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) == 4 {
			break
		}
	}
	if len(lines) != 4 {
		t.Fatalf("expected 4 ACP output lines, got %d: %v", len(lines), lines)
	}
	var update map[string]any
	_ = json.Unmarshal([]byte(lines[2]), &update)
	if update["method"] != "session/update" || !strings.Contains(lines[2], "Echo: hi zed") {
		t.Fatalf("unexpected ACP update line: %s", lines[2])
	}
}
