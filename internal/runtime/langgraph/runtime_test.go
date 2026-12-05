package langgraph

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	agentrt "github.com/lokeshgoel177/loki/internal/runtime"
	"github.com/lokeshgoel177/loki/internal/tools"
)

func TestLangGraphRuntime_FullLifecycleWithInterruptAndMCPBridge(t *testing.T) {
	var mu sync.Mutex
	resumed := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/assistants/search":
			_ = json.NewEncoder(w).Encode([]AssistantInfo{{AssistantID: "coder_graph", GraphID: "coder", Name: "Coder Graph"}})
		case r.Method == http.MethodPost && r.URL.Path == "/threads":
			_ = json.NewEncoder(w).Encode(map[string]string{"thread_id": "t-1"})
		case r.Method == http.MethodPost && r.URL.Path == "/threads/t-1/runs/stream":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("Content-Type", "text/event-stream")
			if cmd, hasCmd := body["command"].(map[string]any); hasCmd && cmd["resume"] != nil {
				mu.Lock()
				resumed = true
				mu.Unlock()
				fmt.Fprint(w, "event: updates\ndata: {\"apply_patch\":{\"applied\":true}}\n\n")
				fmt.Fprint(w, "event: messages\ndata: [{\"type\":\"ai\",\"content\":\"Approved and applied!\"},{}]\n\n")
				return
			}
			fmt.Fprint(w, "event: messages\ndata: [{\"type\":\"ai\",\"content\":\"Drafting plan...\"},{}]\n\n")
			fmt.Fprint(w, "event: updates\ndata: {\"planner\":{\"plan\":\"edit auth\"}}\n\n")
			fmt.Fprint(w, "event: updates\ndata: {\"__interrupt__\":[{\"id\":\"intr-1\",\"value\":{\"question\":\"Apply patch?\",\"options\":[\"yes\",\"no\"]}}]}\n\n")
		case r.Method == http.MethodGet && r.URL.Path == "/threads/t-1/state":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"values":     map[string]any{"step": 2},
				"next":       []string{"apply_patch"},
				"checkpoint": map[string]string{"checkpoint_id": "ckpt-99"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rt := NewRuntime(Config{BaseURL: srv.URL, AssistantID: "coder_graph", HTTPClient: srv.Client()})
	assistants, err := rt.ListAssistants(context.Background())
	if err != nil || len(assistants) != 1 || assistants[0].AssistantID != "coder_graph" {
		t.Fatalf("ListAssistants = %+v err=%v", assistants, err)
	}

	evCh, err := rt.StartRun(context.Background(), agentrt.RunRequest{
		SessionID: "t-1",
		ThreadID:  "t-1",
		Prompt:    "Refactor auth",
	})
	if err != nil {
		t.Fatal(err)
	}
	var gotText string
	var gotNode string
	var gotIntr *agentrt.InterruptPayload
	for ev := range evCh {
		switch ev.Kind {
		case agentrt.EventTextDelta:
			gotText += ev.Text
		case agentrt.EventGraphNodeFinished:
			gotNode = ev.NodeName
		case agentrt.EventInterrupt:
			gotIntr = ev.Interrupt
		case agentrt.EventFailed:
			t.Fatalf("unexpected failed event: %v", ev.Err)
		}
	}
	if gotText != "Drafting plan..." || gotNode != "planner" || gotIntr == nil || gotIntr.Question != "Apply patch?" {
		t.Fatalf("unexpected pre-interrupt run outputs: text=%q node=%q intr=%+v", gotText, gotNode, gotIntr)
	}

	snap, err := rt.InspectState(context.Background(), "t-1")
	if err != nil || snap.CheckpointID != "ckpt-99" || len(snap.NextNodes) != 1 {
		t.Fatalf("InspectState = %+v err=%v", snap, err)
	}

	resCh, err := rt.ResumeInterrupt(context.Background(), "t-1", gotIntr.InterruptID, "yes")
	if err != nil {
		t.Fatal(err)
	}
	var finalText string
	var finished bool
	for ev := range resCh {
		if ev.Kind == agentrt.EventTextDelta {
			finalText += ev.Text
		}
		if ev.Kind == agentrt.EventFinished {
			finished = true
		}
	}
	mu.Lock()
	wasResumed := resumed
	mu.Unlock()
	if !wasResumed || !finished || finalText != "Approved and applied!" {
		t.Fatalf("resume failed: resumed=%v finished=%v text=%q", wasResumed, finished, finalText)
	}

	// Verify embedded Loki ToolBridgeServer serves Read tool over MCP HTTP cleanly.
	work := t.TempDir()
	_ = os.WriteFile(filepath.Join(work, "hello.txt"), []byte("loki-bridge"), 0o644)
	bridge, err := StartToolBridgeServer(tools.NewDefaultRegistry(work))
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()

	reqBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"hello.txt"}}}`
	httpReq, _ := http.NewRequest(http.MethodPost, bridge.URL(), strings.NewReader(reqBody))
	httpReq.Header.Set("Authorization", "Bearer "+bridge.Token())
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var rpcOut struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&rpcOut)
	if len(rpcOut.Result.Content) == 0 || !strings.Contains(rpcOut.Result.Content[0].Text, "loki-bridge") {
		t.Fatalf("unexpected MCP tool bridge response: %+v", rpcOut)
	}
}
