package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAIChatCompletions_StreamTextAndToolCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-oai" {
			t.Errorf("unexpected auth: %q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"world\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"Read\",\"arguments\":\"{\\\"path\\\":\\\"\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"go.mod\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"prompt_tokens_details\":{\"cached_tokens\":4}}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p, err := NewOpenAICompatibleProvider(OpenAIConfig{
		Dialect: "openai",
		APIKey:  "sk-oai",
		BaseURL: srv.URL,
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatibleProvider: %v", err)
	}

	ch, err := p.StreamChat(context.Background(), ChatRequest{
		Model:        "gpt-4.1",
		SystemPrompt: "Be helpful",
		Messages: []Message{{
			Role:    RoleUser,
			Content: []ContentBlock{{Type: "text", Text: "hi"}},
		}},
	})
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}

	var text strings.Builder
	var tool *ToolCall
	var usage *TokenUsage
	var stopReason string
	for c := range ch {
		switch c.Type {
		case ChunkTextDelta:
			text.WriteString(c.DeltaText)
		case ChunkToolUse:
			tool = c.ToolCall
		case ChunkUsage:
			usage = c.Usage
		case ChunkStop:
			stopReason = c.StopReason
		case ChunkError:
			t.Fatalf("unexpected error chunk: %v", c.Err)
		}
	}

	if text.String() != "Hello world" {
		t.Fatalf("text = %q, want Hello world", text.String())
	}
	if tool == nil || tool.ID != "call_1" || tool.Name != "Read" || string(tool.InputJSON) != `{"path":"go.mod"}` {
		t.Fatalf("unexpected tool call: %+v", tool)
	}
	if usage == nil || usage.InputTokens != 10 || usage.OutputTokens != 5 || usage.CacheReadInputTokens != 4 {
		t.Fatalf("unexpected usage: %+v", usage)
	}
	if stopReason != "tool_use" {
		t.Fatalf("stopReason = %q, want tool_use", stopReason)
	}
}

func TestOpenAIResponsesAPI_StreamAndOllamaDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"delta\":\"Hi from responses\"}\n\n")
			fmt.Fprint(w, "event: response.output_item.done\ndata: {\"item\":{\"type\":\"function_call\",\"call_id\":\"fc_1\",\"name\":\"Bash\",\"arguments\":\"{\\\"command\\\":\\\"ls\\\"}\"}}\n\n")
			fmt.Fprint(w, "event: response.completed\ndata: {\"response\":{\"usage\":{\"input_tokens\":12,\"output_tokens\":8}}}\n\n")
		case "/api/tags":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]string{{"name": "qwen2.5-coder:7b"}, {"name": "llama3.2:3b"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p, err := NewOpenAICompatibleProvider(OpenAIConfig{
		Dialect:         "ollama",
		BaseURL:         srv.URL + "/v1",
		UseResponsesAPI: true,
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatibleProvider ollama: %v", err)
	}

	ch, err := p.StreamChat(context.Background(), ChatRequest{
		Messages: []Message{{Role: RoleUser, Content: []ContentBlock{{Type: "text", Text: "run"}}}},
	})
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}
	var gotText string
	var gotTool bool
	for c := range ch {
		if c.Type == ChunkTextDelta {
			gotText += c.DeltaText
		}
		if c.Type == ChunkToolUse && c.ToolCall.Name == "Bash" {
			gotTool = true
		}
	}
	if gotText != "Hi from responses" || !gotTool {
		t.Fatalf("unexpected responses stream: text=%q tool=%v", gotText, gotTool)
	}

	models, err := DiscoverOllamaModels(context.Background(), srv.URL, srv.Client())
	if err != nil || len(models) != 2 || models[0] != "qwen2.5-coder:7b" {
		t.Fatalf("DiscoverOllamaModels = %v, err=%v", models, err)
	}
}

func TestOpenAIChat_ThinkingDeltaAndReasoningEffort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["reasoning_effort"] != "high" {
			t.Errorf("reasoning_effort = %v, want high", body["reasoning_effort"])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"Step 1: inspect\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Answer\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p, err := NewOpenAICompatibleProvider(OpenAIConfig{Dialect: "deepseek", APIKey: "sk-ds", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.StreamChat(context.Background(), ChatRequest{
		Model:         "deepseek-reasoner",
		ThinkingLevel: ThinkingHigh,
		Messages:      []Message{{Role: RoleUser, Content: []ContentBlock{{Type: "text", Text: "solve"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var think, text string
	for c := range ch {
		if c.Type == ChunkThinkingDelta {
			think += c.DeltaThinking
		}
		if c.Type == ChunkTextDelta {
			text += c.DeltaText
		}
	}
	if think != "Step 1: inspect" || text != "Answer" {
		t.Fatalf("think=%q text=%q", think, text)
	}
}
