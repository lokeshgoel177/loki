package runtime

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/lokeshgoel177/loki/internal/agent"
	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/session"
)

type stubLLM struct{}

func (s *stubLLM) StreamChat(ctx context.Context, _ []agent.ChatMessage, _ []agent.ToolDefinition) (<-chan agent.StreamChunk, error) {
	ch := make(chan agent.StreamChunk, 4)
	go func() {
		defer close(ch)
		ch <- agent.StreamChunk{DeltaText: "ok", StopReason: "end_turn"}
	}()
	return ch, nil
}

type stubExec struct{}

func (s *stubExec) Execute(context.Context, agent.ToolUseCall) agent.ToolResult {
	return agent.ToolResult{}
}
func (s *stubExec) IsSafe(string) bool { return true }

var _ = json.RawMessage{}

func TestNativeReActRuntime_AndBridgeEvents(t *testing.T) {
	broker := events.NewEventBroker()
	sub := broker.Subscribe("t", []string{"session.s1.>"})
	defer broker.Unsubscribe(sub.ID)

	sess := session.NewSession("/repo", "main", broker)
	sess.ID = "s1"
	eng := agent.NewEngine(&stubLLM{}, &stubExec{}, broker, nil)

	reg := NewRegistry()
	rt := NewNativeReActRuntime(eng, sess)
	reg.Register(rt)

	gotRT, ok := reg.Get("native")
	if !ok || !gotRT.Capabilities().Streaming {
		t.Fatalf("expected native runtime registered")
	}

	evCh, err := gotRT.StartRun(context.Background(), RunRequest{SessionID: "s1", Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	hist, intr, err := BridgeEventsToBroker(broker, "s1", evCh)
	if err != nil || intr != nil || len(hist) != 2 {
		t.Fatalf("unexpected run output: hist=%d intr=%v err=%v", len(hist), intr, err)
	}
}
