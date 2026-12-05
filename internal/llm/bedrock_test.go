package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBedrockProvider_SigV4AndEventStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIAFAKE/20261206/us-east-1/bedrock/aws4_request,") {
			t.Errorf("unexpected SigV4 Authorization header: %q", auth)
		}
		if r.Header.Get("X-Amz-Date") != "20261206T010203Z" {
			t.Errorf("unexpected X-Amz-Date: %q", r.Header.Get("X-Amz-Date"))
		}

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(EncodeEventStreamFrame(map[string]string{":event-type": "contentBlockDelta"}, []byte(`{"delta":{"text":"Bedrock says hi"}}`)))
		_, _ = w.Write(EncodeEventStreamFrame(map[string]string{":event-type": "contentBlockStart"}, []byte(`{"start":{"toolUse":{"toolUseId":"tu-1","name":"Glob"}}}`)))
		_, _ = w.Write(EncodeEventStreamFrame(map[string]string{":event-type": "contentBlockDelta"}, []byte(`{"delta":{"toolUse":{"input":"{\"pattern\":\"*.go\"}"}}}`)))
		_, _ = w.Write(EncodeEventStreamFrame(map[string]string{":event-type": "contentBlockStop"}, []byte(`{}`)))
		_, _ = w.Write(EncodeEventStreamFrame(map[string]string{":event-type": "messageStop"}, []byte(`{"stopReason":"tool_use"}`)))
		_, _ = w.Write(EncodeEventStreamFrame(map[string]string{":event-type": "metadata"}, []byte(`{"usage":{"inputTokens":20,"outputTokens":10}}`)))
	}))
	defer srv.Close()

	fixedTime := time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)
	p, err := NewBedrockProvider(BedrockConfig{
		Region:          "us-east-1",
		AccessKeyID:     "AKIAFAKE",
		SecretAccessKey: "SECRETFAKE",
		EndpointURL:     srv.URL,
		Clock:           func() time.Time { return fixedTime },
	})
	if err != nil {
		t.Fatalf("NewBedrockProvider: %v", err)
	}

	ch, err := p.StreamChat(context.Background(), ChatRequest{
		Model:    "anthropic.claude-sonnet-4-v1:0",
		Messages: []Message{{Role: RoleUser, Content: []ContentBlock{{Type: "text", Text: "hi"}}}},
	})
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}

	var text string
	var tool *ToolCall
	var stop string
	var usage *TokenUsage
	for c := range ch {
		switch c.Type {
		case ChunkTextDelta:
			text += c.DeltaText
		case ChunkToolUse:
			tool = c.ToolCall
		case ChunkStop:
			stop = c.StopReason
		case ChunkUsage:
			usage = c.Usage
		case ChunkError:
			t.Fatalf("unexpected error: %v", c.Err)
		}
	}

	if text != "Bedrock says hi" {
		t.Fatalf("text = %q", text)
	}
	if tool == nil || tool.ID != "tu-1" || tool.Name != "Glob" {
		t.Fatalf("unexpected tool: %+v", tool)
	}
	if stop != "tool_use" || usage == nil || usage.InputTokens != 20 {
		t.Fatalf("stop=%q usage=%+v", stop, usage)
	}
}
