package client

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lokeshgoel177/loki/internal/config"
	"github.com/lokeshgoel177/loki/internal/daemon"
	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/ipc"
)

func TestClient_SessionStreamAndCancel(t *testing.T) {
	tmp := t.TempDir()
	cfg, err := config.NewDefaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.LokiDir = tmp
	cfg.ConfigDir = filepath.Join(tmp, "cfg")
	cfg.SocketPath = fmt.Sprintf(`\\.\pipe\loki-client-test-%d`, time.Now().UnixNano())

	broker := events.NewEventBroker()
	srv := daemon.NewServer(cfg, broker, ipc.NewDefaultTransport())
	if err := srv.Start(); err != nil {
		t.Fatalf("daemon Start: %v", err)
	}
	defer srv.Stop()

	c, err := Dial(cfg, ipc.NewDefaultTransport())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sessID, err := c.CreateSession(ctx, tmp, "main")
	if err != nil || sessID == "" {
		t.Fatalf("CreateSession: id=%q err=%v", sessID, err)
	}

	if err := c.ResumeSession(ctx, sessID); err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}

	if err := c.SendPrompt(ctx, sessID, "hello"); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}

	// Simulate streaming events from daemon broker
	go func() {
		time.Sleep(20 * time.Millisecond)
		_, _ = broker.Publish("session."+sessID+".message.delta", sessID, map[string]any{"delta": "Hi "})
		_, _ = broker.Publish("session."+sessID+".tool.started", sessID, map[string]any{"tool": "read_file"})
		_, _ = broker.Publish("session."+sessID+".tool.completed", sessID, map[string]any{"tool": "read_file"})
		_, _ = broker.Publish("session."+sessID+".message.delta", sessID, map[string]any{"delta": "there!"})
		_, _ = broker.Publish("session."+sessID+".session.finished", sessID, map[string]any{})
	}()

	var out bytes.Buffer
	if err := RenderStream(ctx, c, sessID, &out); err != nil {
		t.Fatalf("RenderStream: %v", err)
	}

	rendered := out.String()
	if !strings.Contains(rendered, "Hi ") || !strings.Contains(rendered, "there!") || !strings.Contains(rendered, "read_file done") {
		t.Fatalf("unexpected rendered output:\n%s", rendered)
	}

	// Cancel session and verify daemon stays alive
	if err := c.CancelSession(ctx, sessID); err != nil {
		t.Fatalf("CancelSession: %v", err)
	}
	if !srv.IsRunning() {
		t.Fatalf("expected daemon to remain running after session cancel")
	}
}
