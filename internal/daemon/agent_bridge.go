package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/lokeshgoel177/loki/internal/agent"
	lokictx "github.com/lokeshgoel177/loki/internal/context"
	"github.com/lokeshgoel177/loki/internal/llm"
	"github.com/lokeshgoel177/loki/internal/session"
	"github.com/lokeshgoel177/loki/internal/store"
	"github.com/lokeshgoel177/loki/internal/tools"
)

const defaultModel = "claude-sonnet-4-20250514"

// providerBridge adapts llm.Provider to agent.LLMProvider.
type providerBridge struct {
	provider llm.Provider
	model    string
	agentsMD string
}

func (b *providerBridge) StreamChat(ctx context.Context, messages []agent.ChatMessage, defs []agent.ToolDefinition) (<-chan agent.StreamChunk, error) {
	llmMsgs := make([]llm.Message, len(messages))
	for i, m := range messages {
		blocks := make([]llm.ContentBlock, len(m.Content))
		for j, blk := range m.Content {
			blocks[j] = llm.ContentBlock{
				Type:      string(blk.Type),
				Text:      blk.Text,
				ID:        blk.ID,
				Name:      blk.Name,
				Input:     blk.Input,
				ToolUseID: blk.ToolUseID,
				Content:   blk.Content,
				IsError:   blk.IsError,
			}
		}
		llmMsgs[i] = llm.Message{
			Role:    llm.Role(m.Role),
			Content: blocks,
		}
	}

	llmTools := make([]llm.ToolSchema, len(defs))
	for i, d := range defs {
		llmTools[i] = llm.ToolSchema{
			Name:        d.Name,
			Description: d.Description,
			InputSchema: d.InputSchema,
		}
	}

	ch, err := b.provider.StreamChat(ctx, llm.ChatRequest{
		Model:        b.model,
		SystemPrompt: "You are Loki, a helpful coding assistant.",
		AgentsMD:     b.agentsMD,
		Tools:        llmTools,
		Messages:     llmMsgs,
	})
	if err != nil {
		return nil, err
	}

	out := make(chan agent.StreamChunk, 32)
	go func() {
		defer close(out)
		for chunk := range ch {
			switch chunk.Type {
			case llm.ChunkTextDelta:
				out <- agent.StreamChunk{Type: "text_delta", DeltaText: chunk.DeltaText}
			case llm.ChunkToolUse:
				if chunk.ToolCall != nil {
					out <- agent.StreamChunk{
						Type: "tool_call_delta",
						ToolCall: &agent.ToolUseCall{
							ID:        chunk.ToolCall.ID,
							Name:      chunk.ToolCall.Name,
							InputJSON: chunk.ToolCall.InputJSON,
						},
					}
				}
			case llm.ChunkStop:
				out <- agent.StreamChunk{Type: "stop", StopReason: chunk.StopReason}
			case llm.ChunkError:
				out <- agent.StreamChunk{Error: chunk.Err}
			}
		}
	}()
	return out, nil
}

func (s *Server) runSessionPrompt(sess *session.Session, prompt string) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()

		apiKey := os.Getenv("ANTHROPIC_API_KEY")
		if apiKey == "" {
			_, _ = s.broker.Publish(fmt.Sprintf("session.%s.message.delta", sess.ID), sess.ID, map[string]any{
				"session_id": sess.ID,
				"delta":      "ANTHROPIC_API_KEY is not set. Set ANTHROPIC_API_KEY and restart agentd to run LLM prompts.",
			})
			_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.finished", sess.ID), sess.ID, map[string]any{
				"session_id": sess.ID,
			})
			return
		}

		provider, err := llm.NewAnthropicProvider(llm.AnthropicConfig{APIKey: apiKey})
		if err != nil {
			_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.failed", sess.ID), sess.ID, map[string]any{
				"session_id": sess.ID,
				"error":      err.Error(),
			})
			return
		}

		agentsMD, _, _ := lokictx.LoadAgentsMD(sess.WorkingDir, sess.WorkingDir, s.cfg.ConfigDir)
		reg := tools.NewDefaultRegistry(sess.WorkingDir)
		bridge := &providerBridge{
			provider: provider,
			model:    defaultModel,
			agentsMD: agentsMD,
		}
		eng := agent.NewEngine(bridge, reg, s.broker, reg.Definitions())

		var history []agent.ChatMessage
		for _, item := range sess.History() {
			if msg, ok := item.(agent.ChatMessage); ok {
				history = append(history, msg)
			}
		}

		updated, runErr := eng.RunTurn(sess.Context(), sess, history, prompt)
		if runErr != nil {
			_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.failed", sess.ID), sess.ID, map[string]any{
				"session_id": sess.ID,
				"error":      runErr.Error(),
			})
			return
		}

		rawHist := make([]any, len(updated))
		for i, m := range updated {
			rawHist[i] = m
		}
		sess.SetHistory(rawHist)

		if s.store != nil {
			b, _ := json.Marshal(prompt)
			_ = s.store.AppendMessage(s.ctx, store.MessageRecord{
				ID:        fmt.Sprintf("%s-u-%d", sess.ID, len(updated)),
				SessionID: sess.ID,
				Role:      "user",
				Content:   string(b),
			})
		}

		_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.finished", sess.ID), sess.ID, map[string]any{
			"session_id": sess.ID,
		})
	}()
}
