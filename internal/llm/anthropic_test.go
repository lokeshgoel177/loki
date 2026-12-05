package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAnthropicStreamChat_TextToolAndPromptCaching(t *testing.T) {
	var capturedBody map[string]any
	var capturedHeaders http.Header

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedHeaders = r.Header.Clone()
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if err := json.Unmarshal(raw, &capturedBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}

		w.Header().Set("Content-Type", "text/event-stream")
		sse := strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"usage":{"input_tokens":120,"cache_creation_input_tokens":100,"cache_read_input_tokens":50}}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello "}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"world!"}}`,
			``,
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":0}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_123","name":"read_file"}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"main.go\"}"}}`,
			``,
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":1}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":42}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
		}, "\n")
		_, _ = fmt.Fprint(w, sse)
	}))
	defer srv.Close()

	provider, err := NewAnthropicProvider(AnthropicConfig{
		APIKey:  "test-key",
		BaseURL: srv.URL,
	})
	if err != nil {
		t.Fatalf("NewAnthropicProvider: %v", err)
	}

	ch, err := provider.StreamChat(context.Background(), ChatRequest{
		Model:        "claude-sonnet-4-20250514",
		SystemPrompt: "You are Loki.",
		AgentsMD:     "Follow AGENTS.md.",
		Tools: []ToolSchema{
			{
				Name:        "read_file",
				Description: "Read a file",
				InputSchema: json.RawMessage(`{"type":"object"}`),
			},
		},
		Messages: []Message{
			{Role: RoleUser, Content: []ContentBlock{{Type: "text", Text: "hi"}}},
		},
	})
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}

	var text strings.Builder
	var toolCalls []*ToolCall
	var usage *TokenUsage
	var stopReason string

	for chunk := range ch {
		if chunk.Err != nil {
			t.Fatalf("unexpected chunk error: %v", chunk.Err)
		}
		switch chunk.Type {
		case ChunkTextDelta:
			text.WriteString(chunk.DeltaText)
		case ChunkToolUse:
			toolCalls = append(toolCalls, chunk.ToolCall)
		case ChunkUsage:
			usage = chunk.Usage
		case ChunkStop:
			stopReason = chunk.StopReason
		}
	}

	if text.String() != "Hello world!" {
		t.Fatalf("expected text %q, got %q", "Hello world!", text.String())
	}
	if len(toolCalls) != 1 || toolCalls[0].ID != "toolu_123" || toolCalls[0].Name != "read_file" {
		t.Fatalf("unexpected toolCalls: %+v", toolCalls)
	}
	if string(toolCalls[0].InputJSON) != `{"path":"main.go"}` {
		t.Fatalf("unexpected tool input JSON: %s", string(toolCalls[0].InputJSON))
	}
	if usage == nil || usage.InputTokens != 120 || usage.OutputTokens != 42 || usage.CacheReadInputTokens != 50 {
		t.Fatalf("unexpected usage: %+v", usage)
	}
	if stopReason != "tool_use" {
		t.Fatalf("expected stop_reason tool_use, got %q", stopReason)
	}

	if capturedHeaders.Get("x-api-key") != "test-key" {
		t.Fatalf("missing x-api-key header")
	}

	// Verify ephemeral cache_control on system and tools
	sysSlice := capturedBody["system"].([]any)
	lastSys := sysSlice[len(sysSlice)-1].(map[string]any)
	if cc := lastSys["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Fatalf("expected ephemeral cache_control on system, got %+v", cc)
	}
	toolsSlice := capturedBody["tools"].([]any)
	lastTool := toolsSlice[len(toolsSlice)-1].(map[string]any)
	if cc := lastTool["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Fatalf("expected ephemeral cache_control on last tool, got %+v", cc)
	}
}

func TestAnthropicStreamChat_RetryOnTransientError(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&attempts, 1)
		if n < 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\nevent: message_stop\ndata: {}\n\n")
	}))
	defer srv.Close()

	provider, err := NewAnthropicProvider(AnthropicConfig{
		APIKey:      "test-key",
		BaseURL:     srv.URL,
		MaxRetries:  3,
		BaseBackoff: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewAnthropicProvider: %v", err)
	}

	ch, err := provider.StreamChat(context.Background(), ChatRequest{
		Model: "claude-sonnet-4-20250514",
		Messages: []Message{
			{Role: RoleUser, Content: []ContentBlock{{Type: "text", Text: "ping"}}},
		},
	})
	if err != nil {
		t.Fatalf("StreamChat failed after retries: %v", err)
	}

	var gotStop string
	for chunk := range ch {
		if chunk.Type == ChunkStop {
			gotStop = chunk.StopReason
		}
	}
	if gotStop != "end_turn" {
		t.Fatalf("expected end_turn, got %q", gotStop)
	}
	if atomic.LoadInt32(&attempts) != 3 {
		t.Fatalf("expected 3 attempts, got %d", attempts)
	}
}
