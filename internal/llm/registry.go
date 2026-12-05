package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// ModelInfo describes a model's capabilities, context limits, and token pricing.
type ModelInfo struct {
	Provider            string  `json:"provider"`
	ID                  string  `json:"id"`
	Name                string  `json:"name"`
	ContextWindow       int     `json:"context_window"`
	MaxOutputTokens     int     `json:"max_output_tokens"`
	SupportsTools       bool    `json:"supports_tools"`
	SupportsVision      bool    `json:"supports_vision"`
	SupportsThinking    bool    `json:"supports_thinking"`
	SupportsPromptCache bool    `json:"supports_prompt_cache"`
	InputCostPerMTok    float64 `json:"input_cost_per_mtok"`
	OutputCostPerMTok   float64 `json:"output_cost_per_mtok"`
	CacheReadCostPerMTok float64 `json:"cache_read_cost_per_mtok,omitempty"`
}

// ModelRegistry stores normalized capabilities and pricing for LLM models.
type ModelRegistry struct {
	mu     sync.RWMutex
	models map[string]ModelInfo // keyed by "provider/id"
}

// NewDefaultModelRegistry initializes the offline built-in catalog.
func NewDefaultModelRegistry() *ModelRegistry {
	reg := &ModelRegistry{
		models: make(map[string]ModelInfo, len(defaultCatalog)),
	}
	for _, m := range defaultCatalog {
		reg.Register(m)
	}
	return reg
}

var defaultCatalog = []ModelInfo{
	{Provider: "anthropic", ID: "claude-sonnet-4-20250514", Name: "Claude Sonnet 4", ContextWindow: 200000, MaxOutputTokens: 64000, SupportsTools: true, SupportsVision: true, SupportsThinking: true, SupportsPromptCache: true, InputCostPerMTok: 3.0, OutputCostPerMTok: 15.0, CacheReadCostPerMTok: 0.30},
	{Provider: "anthropic", ID: "claude-opus-4-20250514", Name: "Claude Opus 4", ContextWindow: 200000, MaxOutputTokens: 32000, SupportsTools: true, SupportsVision: true, SupportsThinking: true, SupportsPromptCache: true, InputCostPerMTok: 15.0, OutputCostPerMTok: 75.0, CacheReadCostPerMTok: 1.50},
	{Provider: "anthropic", ID: "claude-3-5-haiku-20241022", Name: "Claude 3.5 Haiku", ContextWindow: 200000, MaxOutputTokens: 8192, SupportsTools: true, SupportsVision: true, SupportsThinking: false, SupportsPromptCache: true, InputCostPerMTok: 0.80, OutputCostPerMTok: 4.0, CacheReadCostPerMTok: 0.08},
	{Provider: "gemini", ID: "gemini-2.5-pro", Name: "Gemini 2.5 Pro", ContextWindow: 1048576, MaxOutputTokens: 65536, SupportsTools: true, SupportsVision: true, SupportsThinking: true, SupportsPromptCache: true, InputCostPerMTok: 1.25, OutputCostPerMTok: 10.0, CacheReadCostPerMTok: 0.31},
	{Provider: "gemini", ID: "gemini-2.5-flash", Name: "Gemini 2.5 Flash", ContextWindow: 1048576, MaxOutputTokens: 65536, SupportsTools: true, SupportsVision: true, SupportsThinking: true, SupportsPromptCache: true, InputCostPerMTok: 0.15, OutputCostPerMTok: 0.60, CacheReadCostPerMTok: 0.0375},
	{Provider: "openai", ID: "gpt-4.1", Name: "GPT-4.1", ContextWindow: 1047576, MaxOutputTokens: 32768, SupportsTools: true, SupportsVision: true, SupportsThinking: false, SupportsPromptCache: true, InputCostPerMTok: 2.0, OutputCostPerMTok: 8.0, CacheReadCostPerMTok: 0.50},
	{Provider: "openai", ID: "gpt-4o", Name: "GPT-4o", ContextWindow: 128000, MaxOutputTokens: 16384, SupportsTools: true, SupportsVision: true, SupportsThinking: false, SupportsPromptCache: true, InputCostPerMTok: 2.50, OutputCostPerMTok: 10.0, CacheReadCostPerMTok: 1.25},
	{Provider: "openai", ID: "o3", Name: "OpenAI o3", ContextWindow: 200000, MaxOutputTokens: 100000, SupportsTools: true, SupportsVision: true, SupportsThinking: true, SupportsPromptCache: true, InputCostPerMTok: 2.0, OutputCostPerMTok: 8.0, CacheReadCostPerMTok: 0.50},
	{Provider: "openai", ID: "o4-mini", Name: "OpenAI o4-mini", ContextWindow: 200000, MaxOutputTokens: 100000, SupportsTools: true, SupportsVision: true, SupportsThinking: true, SupportsPromptCache: true, InputCostPerMTok: 1.10, OutputCostPerMTok: 4.40, CacheReadCostPerMTok: 0.275},
	{Provider: "deepseek", ID: "deepseek-chat", Name: "DeepSeek V3", ContextWindow: 65536, MaxOutputTokens: 8192, SupportsTools: true, SupportsVision: false, SupportsThinking: false, SupportsPromptCache: true, InputCostPerMTok: 0.27, OutputCostPerMTok: 1.10, CacheReadCostPerMTok: 0.07},
	{Provider: "deepseek", ID: "deepseek-reasoner", Name: "DeepSeek R1", ContextWindow: 65536, MaxOutputTokens: 8192, SupportsTools: true, SupportsVision: false, SupportsThinking: true, SupportsPromptCache: true, InputCostPerMTok: 0.55, OutputCostPerMTok: 2.19, CacheReadCostPerMTok: 0.14},
	{Provider: "groq", ID: "llama-3.3-70b-versatile", Name: "Llama 3.3 70B (Groq)", ContextWindow: 131072, MaxOutputTokens: 32768, SupportsTools: true, SupportsVision: false, SupportsThinking: false, SupportsPromptCache: false, InputCostPerMTok: 0.59, OutputCostPerMTok: 0.79},
	{Provider: "xai", ID: "grok-3", Name: "Grok 3", ContextWindow: 131072, MaxOutputTokens: 16384, SupportsTools: true, SupportsVision: false, SupportsThinking: true, SupportsPromptCache: false, InputCostPerMTok: 3.0, OutputCostPerMTok: 15.0},
	{Provider: "ollama", ID: "qwen2.5-coder:7b", Name: "Qwen 2.5 Coder 7B (Local)", ContextWindow: 32768, MaxOutputTokens: 8192, SupportsTools: true, SupportsVision: false, SupportsThinking: false, SupportsPromptCache: false, InputCostPerMTok: 0, OutputCostPerMTok: 0},
}

func modelKey(provider, id string) string {
	return strings.ToLower(strings.TrimSpace(provider)) + "/" + strings.ToLower(strings.TrimSpace(id))
}

// Register adds or updates a model definition in the registry.
func (r *ModelRegistry) Register(info ModelInfo) {
	if info.Provider == "" || info.ID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.models[modelKey(info.Provider, info.ID)] = info
}

// Resolve looks up a model by "provider/id" or bare "id".
func (r *ModelRegistry) Resolve(ref string) (ModelInfo, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	trimmed := strings.TrimSpace(ref)
	if strings.Contains(trimmed, "/") {
		if m, ok := r.models[strings.ToLower(trimmed)]; ok {
			return m, true
		}
	}
	lower := strings.ToLower(trimmed)
	for _, m := range r.models {
		if strings.ToLower(m.ID) == lower {
			return m, true
		}
	}
	return ModelInfo{}, false
}

// List returns all registered models sorted deterministically by provider then ID.
func (r *ModelRegistry) List(providerFilter string) []ModelInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	filter := strings.ToLower(strings.TrimSpace(providerFilter))
	out := make([]ModelInfo, 0, len(r.models))
	for _, m := range r.models {
		if filter != "" && strings.ToLower(m.Provider) != filter {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// EstimateCostUSD calculates approximate USD spend for a TokenUsage measurement.
func (r *ModelRegistry) EstimateCostUSD(modelRef string, usage TokenUsage) float64 {
	m, ok := r.Resolve(modelRef)
	if !ok {
		return 0
	}
	uncachedIn := usage.InputTokens - usage.CacheReadInputTokens
	if uncachedIn < 0 {
		uncachedIn = 0
	}
	inCost := float64(uncachedIn) * m.InputCostPerMTok / 1_000_000.0
	cacheCost := float64(usage.CacheReadInputTokens) * m.CacheReadCostPerMTok / 1_000_000.0
	outCost := float64(usage.OutputTokens) * m.OutputCostPerMTok / 1_000_000.0
	return inCost + cacheCost + outCost
}

// ImportModelsDevJSON parses a models.dev-style provider/model JSON payload into the registry.
func (r *ModelRegistry) ImportModelsDevJSON(data []byte) (int, error) {
	var raw map[string]struct {
		Models map[string]struct {
			Name       string `json:"name"`
			ToolCall   bool   `json:"tool_call"`
			Reasoning  bool   `json:"reasoning"`
			Modalities struct {
				Input []string `json:"input"`
			} `json:"modalities"`
			Limit struct {
				Context int `json:"context"`
				Output  int `json:"output"`
			} `json:"limit"`
			Cost struct {
				Input     float64 `json:"input"`
				Output    float64 `json:"output"`
				CacheRead float64 `json:"cache_read"`
			} `json:"cost"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return 0, fmt.Errorf("llm: decode models catalog: %w", err)
	}

	count := 0
	for provID, prov := range raw {
		for modID, mod := range prov.Models {
			hasVision := false
			for _, in := range mod.Modalities.Input {
				if in == "image" || in == "pdf" {
					hasVision = true
					break
				}
			}
			r.Register(ModelInfo{
				Provider:             provID,
				ID:                   modID,
				Name:                 mod.Name,
				ContextWindow:        mod.Limit.Context,
				MaxOutputTokens:      mod.Limit.Output,
				SupportsTools:        mod.ToolCall,
				SupportsVision:       hasVision,
				SupportsThinking:     mod.Reasoning,
				SupportsPromptCache:  mod.Cost.CacheRead > 0,
				InputCostPerMTok:     mod.Cost.Input,
				OutputCostPerMTok:    mod.Cost.Output,
				CacheReadCostPerMTok: mod.Cost.CacheRead,
			})
			count++
		}
	}
	return count, nil
}

// RefreshFromURL fetches a remote models.dev-compatible JSON catalog and caches it to cachePath.
func (r *ModelRegistry) RefreshFromURL(ctx context.Context, urlStr, cachePath string, client *http.Client) (int, error) {
	if client == nil {
		client = NewPooledHTTPClient()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("llm: refresh models status %d", resp.StatusCode)
	}
	var data []byte
	buf := make([]byte, 0, 64*1024)
	tmp := make([]byte, 32*1024)
	for {
		n, rerr := resp.Body.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		if rerr != nil {
			break
		}
	}
	data = buf
	count, err := r.ImportModelsDevJSON(data)
	if err != nil {
		return 0, err
	}
	if cachePath != "" {
		_ = os.MkdirAll(filepath.Dir(cachePath), 0o700)
		_ = os.WriteFile(cachePath, data, 0o600)
	}
	return count, nil
}
