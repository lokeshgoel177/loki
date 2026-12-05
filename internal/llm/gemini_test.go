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

func TestGeminiStreamChat_TextToolAndUsage(t *testing.T) {
	var capturedPath string
	var capturedKey string
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path + "?" + r.URL.RawQuery
		capturedKey = r.Header.Get("x-goog-api-key")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &capturedBody)

		w.Header().Set("Content-Type", "text/event-stream")
		sse := strings.Join([]string{
			`data: {"candidates":[{"content":{"parts":[{"text":"Hello from "}]}}]}`,
			``,
			`data: {"candidates":[{"content":{"parts":[{"text":"Gemini!"},{"functionCall":{"name":"read_file","args":{"path":"go.mod"}}}]}}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":18}}`,
			``,
			`data: {"candidates":[{"finishReason":"STOP"}]}`,
			``,
		}, "\n")
		_, _ = fmt.Fprint(w, sse)
	}))
	defer srv.Close()

	provider, err := NewGeminiProvider(GeminiConfig{
		APIKey:  "ai-studio-key",
		BaseURL: srv.URL,
	})
	if err != nil {
		t.Fatalf("NewGeminiProvider: %v", err)
	}

	ch, err := provider.StreamChat(context.Background(), ChatRequest{
		Model:        "gemini-2.5-flash",
		SystemPrompt: "You are Loki.",
		AgentsMD:     "Follow rules.",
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
			t.Fatalf("unexpected error: %v", chunk.Err)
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

	if capturedKey != "ai-studio-key" {
		t.Fatalf("expected x-goog-api-key header, got %q", capturedKey)
	}
	if !strings.Contains(capturedPath, "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse") {
		t.Fatalf("unexpected path: %s", capturedPath)
	}
	if text.String() != "Hello from Gemini!" {
		t.Fatalf("unexpected text: %q", text.String())
	}
	if len(toolCalls) != 1 || toolCalls[0].Name != "read_file" {
		t.Fatalf("unexpected tool calls: %+v", toolCalls)
	}
	if usage == nil || usage.InputTokens != 50 || usage.OutputTokens != 18 {
		t.Fatalf("unexpected usage: %+v", usage)
	}
	if stopReason != "tool_use" {
		t.Fatalf("expected stopReason tool_use, got %q", stopReason)
	}
	if capturedBody["systemInstruction"] == nil || capturedBody["tools"] == nil {
		t.Fatalf("expected systemInstruction and tools in request body")
	}
}

func TestGeminiStreamChat_RetryOnTransientError(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) < 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"quota"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	}))
	defer srv.Close()

	provider, err := NewGeminiProvider(GeminiConfig{
		APIKey:      "ai-studio-key",
		BaseURL:     srv.URL,
		MaxRetries:  2,
		BaseBackoff: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	ch, err := provider.StreamChat(context.Background(), ChatRequest{
		Messages: []Message{{Role: RoleUser, Content: []ContentBlock{{Type: "text", Text: "ping"}}}},
	})
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}

	var gotStop string
	for chunk := range ch {
		if chunk.Type == ChunkStop {
			gotStop = chunk.StopReason
		}
	}
	if gotStop != "end_turn" || atomic.LoadInt32(&attempts) != 2 {
		t.Fatalf("expected end_turn after 2 attempts, got stop=%q attempts=%d", gotStop, attempts)
	}
}
