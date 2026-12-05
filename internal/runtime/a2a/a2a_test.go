package a2a

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	agentrt "github.com/lokeshgoel177/loki/internal/runtime"
)

func TestA2ARuntime_DiscoverCardAndStreamTask(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/agent.json" {
			_ = json.NewEncoder(w).Encode(AgentCard{
				Name:        "Security Auditor",
				Description: "Reviews PR diffs",
				URL:         "http://example.local/a2a",
			})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"artifact\":{\"parts\":[{\"text\":\"No vulns found.\"}]}}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	rt := NewRuntime(srv.URL, "tok", srv.Client())
	card, err := rt.DiscoverCard(context.Background())
	if err != nil || card.Name != "Security Auditor" {
		t.Fatalf("DiscoverCard = %+v err=%v", card, err)
	}

	evCh, err := rt.StartRun(context.Background(), agentrt.RunRequest{
		SessionID: "s1",
		ThreadID:  "ctx-1",
		Prompt:    "Audit diff",
	})
	if err != nil {
		t.Fatal(err)
	}
	var text string
	var done bool
	for ev := range evCh {
		if ev.Kind == agentrt.EventTextDelta {
			text += ev.Text
		}
		if ev.Kind == agentrt.EventFinished {
			done = true
		}
	}
	if !done || text != "No vulns found." {
		t.Fatalf("unexpected A2A output: text=%q done=%v", text, done)
	}
}
