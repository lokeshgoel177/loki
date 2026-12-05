package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSpawnAndDie_ZeroResidualHeap(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 20; i++ {
		p := filepath.Join(dir, "file"+string(rune('a'+i))+".txt")
		_ = os.WriteFile(p, []byte("hello loki world\n"), 0o644)
	}

	glob := NewGlobTool(dir)
	grep := NewGrepTool(dir)

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	for i := 0; i < 50; i++ {
		_, err := glob.Execute(context.Background(), json.RawMessage(`{"pattern":"*.txt"}`))
		if err != nil {
			t.Fatalf("glob: %v", err)
		}
		_, err = grep.Execute(context.Background(), json.RawMessage(`{"pattern":"loki"}`))
		if err != nil {
			t.Fatalf("grep: %v", err)
		}
	}

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	const maxDelta = 2 * 1024 * 1024 // 2MB tolerance for Go runtime noise
	if after.HeapAlloc > before.HeapAlloc+maxDelta {
		t.Fatalf("unexpected residual heap growth: before=%d after=%d", before.HeapAlloc, after.HeapAlloc)
	}
}
