package permission

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/session"
)

func TestClassify_PoliciesAndHeuristics(t *testing.T) {
	// Safe read-only tool in workspace mode
	c := Classify(PolicyWorkspace, "read_file", json.RawMessage(`{"path":"a.go"}`))
	if c.RequiresAsk || c.Level != DangerSafe {
		t.Fatalf("expected read_file auto-approved in workspace mode, got %+v", c)
	}

	// Safe read-only tool in strict mode prompts
	c = Classify(PolicyStrict, "read_file", json.RawMessage(`{"path":"a.go"}`))
	if !c.RequiresAsk {
		t.Fatalf("expected read_file to prompt in strict mode")
	}

	// Safe bash command in workspace mode
	c = Classify(PolicyWorkspace, "bash", json.RawMessage(`{"command":"go test ./..."}`))
	if c.RequiresAsk {
		t.Fatalf("expected 'go test ./...' auto-approved in workspace mode")
	}

	// High-risk bash command always prompts in workspace mode
	c = Classify(PolicyWorkspace, "bash", json.RawMessage(`{"command":"rm -rf /tmp/foo"}`))
	if !c.RequiresAsk || c.Level != DangerHighRisk {
		t.Fatalf("expected high-risk rm command to prompt, got %+v", c)
	}

	// Trusted mode auto-approves everything
	c = Classify(PolicyTrusted, "bash", json.RawMessage(`{"command":"rm -rf /tmp/foo"}`))
	if c.RequiresAsk {
		t.Fatalf("expected trusted mode to auto-approve")
	}
}

func TestManager_HandshakeResolveAndTimeout(t *testing.T) {
	broker := events.NewEventBroker()
	mgr := NewManager(PolicyWorkspace, broker, 100*time.Millisecond)

	sess := session.NewSession("/tmp", "main", broker)
	_ = sess.Transition(session.StateRunning)

	sub := broker.Subscribe("test-perm", []string{"session." + sess.ID + ".>"})
	defer broker.Unsubscribe("test-perm")

	// 1. Timeout auto-deny when no client responds
	dec, err := mgr.Authorize(context.Background(), sess, "edit_file", json.RawMessage(`{"path":"main.go"}`))
	if err != nil || dec != DecisionDeny {
		t.Fatalf("expected timeout DecisionDeny, got dec=%q err=%v", dec, err)
	}

	// Drain events from timeout run
	for len(sub.Queue) > 0 {
		<-sub.Queue
	}

	// 2. Interactive allow_session
	done := make(chan Decision, 1)
	go func() {
		d, _ := mgr.Authorize(context.Background(), sess, "edit_file", json.RawMessage(`{"path":"main.go"}`))
		done <- d
	}()

	var reqID string
	deadline := time.After(2 * time.Second)
	for reqID == "" {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for permission.requested event")
		case ev := <-sub.Queue:
			if ev.Method == "session."+sess.ID+".permission.requested" {
				var p map[string]any
				_ = json.Unmarshal(ev.Params, &p)
				reqID, _ = p["request_id"].(string)
			}
		}
	}

	if err := mgr.Resolve(reqID, DecisionAllowSession); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if d := <-done; d != DecisionAllowSession {
		t.Fatalf("expected DecisionAllowSession, got %q", d)
	}

	// 3. Subsequent edit_file in same session is auto-allowed
	dec2, err := mgr.Authorize(context.Background(), sess, "edit_file", json.RawMessage(`{"path":"other.go"}`))
	if err != nil || dec2 != DecisionAllowSession {
		t.Fatalf("expected cached DecisionAllowSession, got dec=%q err=%v", dec2, err)
	}
}
