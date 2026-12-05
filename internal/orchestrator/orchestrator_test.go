package orchestrator

import (
	"context"
	"strings"
	"testing"
)

func TestCoordinator_ParallelAgentsReservationsAndBus(t *testing.T) {
	coord := NewCoordinator()
	parentInbox := coord.Bus().Register("parent")
	defer coord.Bus().Unregister("parent")

	// Verify file reservation conflict prevention
	if err := coord.Reservations().Acquire("coder-a", "internal/main.go"); err != nil {
		t.Fatalf("unexpected acquire error: %v", err)
	}
	if err := coord.Reservations().Acquire("coder-b", "internal/main.go"); err == nil {
		t.Fatalf("expected conflict when second agent reserves same file")
	}
	coord.Reservations().ReleaseAll("coder-a")
	if err := coord.Reservations().Acquire("coder-b", "internal/main.go"); err != nil {
		t.Fatalf("expected acquire to succeed after release: %v", err)
	}
	coord.Reservations().ReleaseAll("coder-b")

	// Spawn Planner, Coder, TestRunner, Reviewer
	ctx := context.Background()
	coord.Spawn(ctx, RolePlanner, func(_ context.Context, id string, bus *MessageBus, _ *FileReservations) (string, error) {
		_ = bus.Send(AgentMessage{From: id, To: "parent", Kind: "handoff", Payload: "plan ready"})
		return "planned 3 steps", nil
	})
	coord.Spawn(ctx, RoleCoder, func(_ context.Context, id string, _ *MessageBus, files *FileReservations) (string, error) {
		if err := files.Acquire(id, "app.go"); err != nil {
			return "", err
		}
		return "edited app.go", nil
	})
	coord.Spawn(ctx, RoleTestRunner, func(_ context.Context, _ string, _ *MessageBus, _ *FileReservations) (string, error) {
		return "all 12 tests passed", nil
	})
	coord.Spawn(ctx, RoleReviewer, func(_ context.Context, _ string, _ *MessageBus, _ *FileReservations) (string, error) {
		return "diff approved", nil
	})

	results := coord.WaitAll()
	if len(results) != 4 {
		t.Fatalf("expected 4 results, got %d", len(results))
	}
	agg := AggregateSummary(results)
	if !strings.Contains(agg, "edited app.go") || !strings.Contains(agg, "all 12 tests passed") {
		t.Fatalf("unexpected aggregated summary:\n%s", agg)
	}

	msg := <-parentInbox
	if msg.Kind != "handoff" || msg.Payload != "plan ready" {
		t.Fatalf("unexpected bus message: %+v", msg)
	}
}
