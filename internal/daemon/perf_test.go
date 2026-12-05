package daemon

import (
	"fmt"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/lokeshgoel177/loki/internal/config"
	"github.com/lokeshgoel177/loki/internal/ipc"
	"github.com/lokeshgoel177/loki/internal/protocol"
)

func TestPerf_IPCRoundTripLatencyAndIdleMemory(t *testing.T) {
	tmp := t.TempDir()
	cfg, err := config.NewDefaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.LokiDir = tmp
	cfg.ConfigDir = filepath.Join(tmp, "cfg")
	cfg.SocketPath = fmt.Sprintf(`\\.\pipe\loki-perf-%d`, time.Now().UnixNano())

	tr := ipc.NewDefaultTransport()
	srv := NewServer(cfg, nil, tr)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	conn, err := tr.Dial(cfg.SocketPath)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	fc := protocol.NewFramedConn(conn)
	const iterations = 500
	start := time.Now()
	for i := 0; i < iterations; i++ {
		req := &protocol.MessageEnvelope{
			JSONRPC: protocol.JSONRPCVersion,
			ID:      fmt.Sprintf("p-%d", i),
			Method:  "ping",
		}
		if err := fc.WriteEnvelope(req); err != nil {
			t.Fatalf("WriteEnvelope: %v", err)
		}
		resp, err := fc.ReadEnvelope()
		if err != nil || resp.ID != req.ID {
			t.Fatalf("ReadEnvelope: resp=%+v err=%v", resp, err)
		}
	}
	avg := time.Since(start) / iterations
	if avg > 2*time.Millisecond {
		t.Fatalf("expected low IPC round-trip latency, got %s", avg)
	}

	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if ms.HeapAlloc >= 20*1024*1024 {
		t.Fatalf("expected idle HeapAlloc < 20MB, got %d bytes", ms.HeapAlloc)
	}
}

func BenchmarkProtocol_MarshalEnvelope(b *testing.B) {
	env := &protocol.MessageEnvelope{
		JSONRPC:   protocol.JSONRPCVersion,
		ID:        "bench-1",
		Method:    "message.delta",
		Params:    []byte(`{"delta":"hello world"}`),
		SessionID: "sess-1",
		Timestamp: time.Now().UTC(),
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = env.Kind()
	}
}
