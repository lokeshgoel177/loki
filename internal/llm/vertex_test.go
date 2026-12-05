package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestVertexProvider_StreamChat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantPath := "/v1/projects/my-proj/locations/us-central1/publishers/google/models/gemini-2.5-pro:streamGenerateContent"
		if r.URL.Path != wantPath {
			t.Errorf("path = %s, want %s", r.URL.Path, wantPath)
		}
		if r.Header.Get("Authorization") != "Bearer gcp-tok-1" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Vertex ok\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	}))
	defer srv.Close()

	p, err := NewVertexProvider(VertexConfig{
		ProjectID:   "my-proj",
		Location:    "us-central1",
		AccessToken: "gcp-tok-1",
		BaseURL:     srv.URL,
	})
	if err != nil {
		t.Fatalf("NewVertexProvider: %v", err)
	}
	ch, err := p.StreamChat(context.Background(), ChatRequest{
		Model:    "gemini-2.5-pro",
		Messages: []Message{{Role: RoleUser, Content: []ContentBlock{{Type: "text", Text: "hello"}}}},
	})
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}
	var text string
	for c := range ch {
		if c.Type == ChunkTextDelta {
			text += c.DeltaText
		}
	}
	if text != "Vertex ok" {
		t.Fatalf("text = %q, want Vertex ok", text)
	}
}
