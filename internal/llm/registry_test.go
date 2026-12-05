package llm

import (
	"math"
	"testing"
)

func TestModelRegistry_ResolveCostAndImport(t *testing.T) {
	reg := NewDefaultModelRegistry()
	m, ok := reg.Resolve("anthropic/claude-sonnet-4-20250514")
	if !ok || m.ContextWindow != 200000 || !m.SupportsVision {
		t.Fatalf("Resolve failed: ok=%v m=%+v", ok, m)
	}

	cost := reg.EstimateCostUSD("claude-sonnet-4-20250514", TokenUsage{
		InputTokens:          1_000_000,
		CacheReadInputTokens: 500_000,
		OutputTokens:         100_000,
	})
	// 500k uncached * $3/M ($1.50) + 500k cached * $0.30/M ($0.15) + 100k out * $15/M ($1.50) = $3.15
	if math.Abs(cost-3.15) > 0.0001 {
		t.Fatalf("EstimateCostUSD = %v, want 3.15", cost)
	}

	payload := []byte(`{
		"openrouter": {
			"models": {
				"qwen/qwen3-coder": {
					"name": "Qwen3 Coder",
					"tool_call": true,
					"reasoning": true,
					"modalities": {"input": ["text", "image"]},
					"limit": {"context": 262144, "output": 32768},
					"cost": {"input": 0.4, "output": 1.6, "cache_read": 0.1}
				}
			}
		}
	}`)
	n, err := reg.ImportModelsDevJSON(payload)
	if err != nil || n != 1 {
		t.Fatalf("ImportModelsDevJSON n=%d err=%v", n, err)
	}
	imported, ok := reg.Resolve("openrouter/qwen/qwen3-coder")
	if !ok || !imported.SupportsThinking || !imported.SupportsVision || imported.ContextWindow != 262144 {
		t.Fatalf("unexpected imported model: ok=%v %+v", ok, imported)
	}
}
