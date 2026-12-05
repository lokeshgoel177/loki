package session

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/protocol"
)

func TestSessionTransitions(t *testing.T) {
	broker := events.NewEventBroker()

	sess := NewSession("/tmp", "main", broker)
	if sess.GetState() != StateCreated {
		t.Fatalf("expected StateCreated, got %s", sess.GetState())
	}

	// Created -> Running
	if err := sess.Transition(StateRunning); err != nil {
		t.Fatalf("failed transition to Running: %v", err)
	}

	// Running -> Executing
	if err := sess.Transition(StateExecuting); err != nil {
		t.Fatalf("failed transition to Executing: %v", err)
	}

	// Executing -> AwaitingPermission
	if err := sess.Transition(StateAwaitingPermission); err != nil {
		t.Fatalf("failed transition to AwaitingPermission: %v", err)
	}

	// AwaitingPermission -> Running
	if err := sess.Transition(StateRunning); err != nil {
		t.Fatalf("failed transition to Running: %v", err)
	}

	// Running -> Idle
	if err := sess.Transition(StateIdle); err != nil {
		t.Fatalf("failed transition to Idle: %v", err)
	}

	// Invalid transition: Idle -> Executing directly
	if err := sess.Transition(StateExecuting); err == nil {
		t.Fatalf("expected error on Idle -> Executing transition")
	}

	// Idle -> Running -> Terminated
	if err := sess.Transition(StateRunning); err != nil {
		t.Fatalf("failed transition to Running: %v", err)
	}
	if err := sess.Transition(StateTerminated); err != nil {
		t.Fatalf("failed transition to Terminated: %v", err)
	}

	// Cannot transition out of Terminated
	if err := sess.Transition(StateRunning); err == nil {
		t.Fatalf("expected error on transition from Terminated")
	}
}

func TestSessionInbox(t *testing.T) {
	sess := NewSession("/tmp", "main", nil)
	env := &protocol.MessageEnvelope{Method: "session.prompt"}

	if err := sess.Post(env); err != nil {
		t.Fatalf("failed to post: %v", err)
	}

	select {
	case received := <-sess.Inbox():
		if received.Method != "session.prompt" {
			t.Fatalf("unexpected method: %s", received.Method)
		}
	default:
		t.Fatalf("expected message in inbox")
	}

	// Terminate session and verify post fails
	sess.Cancel()
	_ = sess.Transition(StateRunning)
	_ = sess.Transition(StateTerminated)

	if err := sess.Post(env); err == nil {
		t.Fatalf("expected error posting to terminated session")
	}
}

func TestSessionManager(t *testing.T) {
	broker := events.NewEventBroker()

	mgr := NewManager(broker)

	sess := mgr.CreateSession("/workspace", "feat/agent")
	if sess == nil {
		t.Fatalf("expected non-nil session")
	}

	if mgr.Count() != 1 {
		t.Fatalf("expected count 1, got %d", mgr.Count())
	}

	retrieved, ok := mgr.Get(sess.ID)
	if !ok || retrieved.ID != sess.ID {
		t.Fatalf("failed to retrieve session by ID")
	}

	list := mgr.List()
	if len(list) != 1 || list[0].ID != sess.ID {
		t.Fatalf("expected 1 session in list, got %d", len(list))
	}

	// Terminate session
	if err := mgr.Terminate(sess.ID); err != nil {
		t.Fatalf("failed to terminate session: %v", err)
	}

	if mgr.Count() != 0 {
		t.Fatalf("expected count 0 after termination, got %d", mgr.Count())
	}

	if sess.GetState() != StateTerminated {
		t.Fatalf("expected session state to be Terminated, got %s", sess.GetState())
	}

	// Ensure session context is canceled
	select {
	case <-sess.Context().Done():
		// OK
	case <-time.After(100 * time.Millisecond):
		t.Fatalf("expected session context to be canceled")
	}
}

func TestSession_SteerAndFollowUpQueues(t *testing.T) {
	sess := NewSession("/repo", "main", nil)
	sess.EnqueueSteer("stop and fix tests")
	sess.EnqueueFollowUp("then summarize")
	sess.EnqueueFollowUp("finally push")

	sc, fc := sess.QueueCounts()
	if sc != 1 || fc != 2 {
		t.Fatalf("counts = (%d,%d), want (1,2)", sc, fc)
	}

	popped, ok := sess.PopQueued()
	if !ok || popped != "finally push" {
		t.Fatalf("PopQueued = %q ok=%v", popped, ok)
	}
	f1, ok := sess.DequeueFollowUp()
	if !ok || f1 != "then summarize" {
		t.Fatalf("DequeueFollowUp = %q ok=%v", f1, ok)
	}
	steered := sess.DrainSteer()
	if len(steered) != 1 || steered[0] != "stop and fix tests" {
		t.Fatalf("DrainSteer = %v", steered)
	}
}

func TestSessionStateEvents(t *testing.T) {
	broker := events.NewEventBroker()

	sub := broker.Subscribe("sub-1", []string{"session.*.state_changed"})
	defer broker.Unsubscribe("sub-1")

	sess := NewSession("/tmp", "main", broker)
	_ = sess.Transition(StateRunning)

	select {
	case env := <-sub.Queue:
		if env.SessionID != sess.ID {
			t.Fatalf("expected session_id %s, got %v", sess.ID, env.SessionID)
		}

		var payload map[string]any
		if err := json.Unmarshal(env.Params, &payload); err != nil {
			t.Fatalf("failed to unmarshal payload: %v", err)
		}

		if payload["session_id"] != sess.ID {
			t.Fatalf("expected session_id %s, got %v", sess.ID, payload["session_id"])
		}
		if payload["old_state"] != string(StateCreated) || payload["new_state"] != string(StateRunning) {
			t.Fatalf("unexpected states: old=%v, new=%v", payload["old_state"], payload["new_state"])
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("timed out waiting for state change event")
	}
}
