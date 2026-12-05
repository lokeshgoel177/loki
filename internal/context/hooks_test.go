package context

import (
	stdctx "context"
	"testing"

	"github.com/lokeshgoel177/loki/internal/llm"
)

func TestHookRegistry_ContextTransformAndCustomCompact(t *testing.T) {
	reg := NewHookRegistry()
	reg.OnBeforeAgentStart(func(_ stdctx.Context, sys, user string) (string, string, error) {
		return sys + "\n[Injected Rule]", user, nil
	})
	reg.OnContextTransform(func(_ stdctx.Context, msgs []llm.Message) ([]llm.Message, error) {
		// Pin first message, drop everything else as a test transform
		if len(msgs) > 1 {
			return msgs[:1], nil
		}
		return msgs, nil
	})
	reg.OnBeforeCompact(func(_ stdctx.Context, history []llm.Message, focus string) (bool, CompactionResult, error) {
		return true, CompactionResult{
			Summary:      "Custom topic summary (" + focus + ")",
			Messages:     history[len(history)-1:],
			OldTokens:    1000,
			NewEstTokens: 120,
		}, nil
	})

	sys, user, err := reg.RunBeforeAgentStart(stdctx.Background(), "Base", "hi")
	if err != nil || sys != "Base\n[Injected Rule]" || user != "hi" {
		t.Fatalf("RunBeforeAgentStart = %q %q err=%v", sys, user, err)
	}

	msgs := []llm.Message{
		{Role: llm.RoleUser, Content: []llm.ContentBlock{{Type: "text", Text: "one"}}},
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: "text", Text: "two"}}},
	}
	transformed, err := reg.RunContextTransform(stdctx.Background(), msgs)
	if err != nil || len(transformed) != 1 {
		t.Fatalf("RunContextTransform = %+v err=%v", transformed, err)
	}

	res, err := reg.CompactWithHooks(stdctx.Background(), nil, msgs, "auth", 1000)
	if err != nil || res.Summary != "Custom topic summary (auth)" || len(res.Messages) != 1 {
		t.Fatalf("CompactWithHooks = %+v err=%v", res, err)
	}
}
