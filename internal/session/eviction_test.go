package session

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lokeshgoel177/loki/internal/events"
)

func TestManager_EvictIdleAndMemoryBounds(t *testing.T) {
	broker := events.NewEventBroker()
	mgr := NewManager(broker)

	idleSess := mgr.CreateSession("/tmp/idle", "main")
	bigPayload := strings.Repeat("Z", 1024*1024) // 1MB in heap
	idleSess.SetHistory([]any{bigPayload, bigPayload})
	idleSess.SetLastActiveForTest(time.Now().UTC().Add(-31 * time.Minute))

	activeSess := mgr.CreateSession("/tmp/active", "main")
	if err := activeSess.Transition(StateRunning); err != nil {
		t.Fatal(err)
	}
	activeSess.SetHistory([]any{"keep me"})
	activeSess.SetLastActiveForTest(time.Now().UTC().Add(-31 * time.Minute))

	evicted := mgr.EvictIdle(30 * time.Minute)
	if evicted != 1 {
		t.Fatalf("expected 1 evicted session, got %d", evicted)
	}
	if !idleSess.IsEvicted() || idleSess.History() != nil {
		t.Fatalf("expected idle session history to be evicted")
	}
	if activeSess.IsEvicted() || len(activeSess.History()) != 1 {
		t.Fatalf("expected running session history to remain intact")
	}

	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	const maxIdleHeap = 20 * 1024 * 1024 // 20MB
	if ms.HeapAlloc >= maxIdleHeap {
		t.Fatalf("expected HeapAlloc < 20MB after eviction, got %d bytes", ms.HeapAlloc)
	}
}
