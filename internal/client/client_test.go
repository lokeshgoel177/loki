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
	"github.com/lokeshgoel177/loki/internal/protocol"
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
	srv.SetPromptHandler(nil)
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

func TestClient_MultiplexAttachDetachedAndCommands(t *testing.T) {
	tmp := t.TempDir()
	cfg, err := config.NewDefaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.LokiDir = tmp
	cfg.ConfigDir = filepath.Join(tmp, "cfg")
	cfg.SocketPath = fmt.Sprintf(`\\.\pipe\loki-multiplex-test-%d`, time.Now().UnixNano())

	broker := events.NewEventBroker()
	srv := daemon.NewServer(cfg, broker, ipc.NewDefaultTransport())
	srv.SetPromptHandler(nil)
	if err := srv.Start(); err != nil {
		t.Fatalf("daemon Start: %v", err)
	}
	defer srv.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Client 1 creates a session and disconnects (detached lifecycle)
	c1, err := Dial(cfg, ipc.NewDefaultTransport())
	if err != nil {
		t.Fatalf("Dial c1: %v", err)
	}
	sessID, err := c1.CreateSession(ctx, tmp, "main")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	_ = c1.Close()

	// Publish an event while no clients are attached
	_, _ = broker.Publish("session."+sessID+".message.delta", sessID, map[string]any{"delta": "buffered "})

	// Two clients attach simultaneously to the same session
	c2, err := Dial(cfg, ipc.NewDefaultTransport())
	if err != nil {
		t.Fatalf("Dial c2: %v", err)
	}
	defer c2.Close()

	c3, err := Dial(cfg, ipc.NewDefaultTransport())
	if err != nil {
		t.Fatalf("Dial c3: %v", err)
	}
	defer c3.Close()

	snap2, err := c2.AttachSession(ctx, sessID, 0)
	if err != nil {
		t.Fatalf("c2 AttachSession: %v", err)
	}
	if len(snap2.ReplayEvents) == 0 {
		t.Fatalf("expected ring buffer replay events on attach")
	}

	if _, err := c3.AttachSession(ctx, sessID, 0); err != nil {
		t.Fatalf("c3 AttachSession: %v", err)
	}

	// Verify concurrent broadcast to both c2 and c3
	go func() {
		time.Sleep(20 * time.Millisecond)
		_, _ = broker.Publish("session."+sessID+".message.delta", sessID, map[string]any{"delta": "live"})
		_, _ = broker.Publish("session."+sessID+".session.finished", sessID, map[string]any{})
	}()

	var out2, out3 bytes.Buffer
	errCh := make(chan error, 2)
	go func() { errCh <- RenderStream(ctx, c2, sessID, &out2) }()
	go func() { errCh <- RenderStream(ctx, c3, sessID, &out3) }()
	for i := 0; i < 2; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("RenderStream: %v", err)
		}
	}
	if !strings.Contains(out2.String(), "live") || !strings.Contains(out3.String(), "live") {
		t.Fatalf("expected both clients to receive broadcast; got c2=%q c3=%q", out2.String(), out3.String())
	}

	// ListSessions & DaemonStatus
	list, err := c2.ListSessions(ctx)
	if err != nil || len(list) == 0 {
		t.Fatalf("ListSessions: list=%+v err=%v", list, err)
	}
	st, err := c2.DaemonStatus(ctx)
	if err != nil || st.ActiveSessions < 1 || st.ConnectedClients < 2 {
		t.Fatalf("DaemonStatus: %+v err=%v", st, err)
	}

	// KillSession
	if err := c2.KillSession(ctx, sessID); err != nil {
		t.Fatalf("KillSession: %v", err)
	}
}

func TestClient_NoDroppedEventsOnBurst(t *testing.T) {
	c := &Client{
		events:      make(chan *protocol.MessageEnvelope, defaultEventChanCap),
		done:        make(chan struct{}),
		eventNotify: make(chan struct{}, 1),
		lastSeq:     make(map[string]uint64),
	}
	go c.eventPump()

	const total = 250
	for i := 1; i <= total; i++ {
		c.enqueueEvent(&protocol.MessageEnvelope{
			JSONRPC:   protocol.JSONRPCVersion,
			Method:    "message.delta",
			SessionID: "sess-burst",
			SeqID:     uint64(i),
		})
	}
	close(c.done)

	received := 0
	for range c.Events() {
		received++
	}
	if received != total {
		t.Fatalf("received %d events, want %d (dropped=%d)", received, total, c.DroppedEvents())
	}
	if got := c.LastSeqID("sess-burst"); got != total {
		t.Fatalf("LastSeqID = %d, want %d", got, total)
	}
}
