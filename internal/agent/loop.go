package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/media"
	"github.com/lokeshgoel177/loki/internal/session"
)

// Engine orchestrates the multi-turn ReAct reasoning and acting loop.
type Engine struct {
	provider LLMProvider
	executor ToolExecutor
	broker   *events.EventBroker
	tools    []ToolDefinition
}

// NewEngine constructs an Engine instance.
func NewEngine(provider LLMProvider, executor ToolExecutor, broker *events.EventBroker, tools []ToolDefinition) *Engine {
	return &Engine{
		provider: provider,
		executor: executor,
		broker:   broker,
		tools:    tools,
	}
}

// RunTurn executes a complete turn: ingests user prompt, runs the ReAct cycle, and terminates on "end_turn".
func (e *Engine) RunTurn(ctx context.Context, sess *session.Session, history []ChatMessage, userPrompt string) ([]ChatMessage, error) {
	if err := sess.Transition(session.StateRunning); err != nil {
		return history, err
	}
	defer func() {
		_ = sess.Transition(session.StateIdle)
	}()

	// 1. Append the new user prompt (plus any @image/@pdf mentions) as a user message
	userContent := []ContentBlock{{Type: BlockTypeText, Text: userPrompt}}
	for _, att := range media.ExtractMentionAttachments(userPrompt, sess.WorkingDir) {
		kind := BlockTypeImage
		if att.MediaType == "application/pdf" {
			kind = BlockTypeDocument
		}
		userContent = append(userContent, ContentBlock{
			Type:       kind,
			MediaType:  att.MediaType,
			DataBase64: att.DataBase64,
			Filename:   att.Filename,
		})
	}
	userMsg := ChatMessage{
		Role:    RoleUser,
		Content: userContent,
	}
	history = append(history, userMsg)

	// 2. ReAct reasoning cycle
	for {
		select {
		case <-ctx.Done():
			return history, ctx.Err()
		default:
		}

		// Stream LLM response
		chunkChan, err := e.provider.StreamChat(ctx, history, e.tools)
		if err != nil {
			return history, fmt.Errorf("llm stream error: %w", err)
		}

		var fullAssistantText string
		var toolCalls []ToolUseCall
		var stopReason string

		for chunk := range chunkChan {
			if chunk.Error != nil {
				return history, chunk.Error
			}

			if chunk.DeltaThinking != "" && e.broker != nil {
				topic := fmt.Sprintf("session.%s.thinking.delta", sess.ID)
				_, _ = e.broker.Publish(topic, sess.ID, map[string]any{
					"session_id": sess.ID,
					"delta":      chunk.DeltaThinking,
				})
			}

			if chunk.DeltaText != "" {
				fullAssistantText += chunk.DeltaText
				if e.broker != nil {
					topic := fmt.Sprintf("session.%s.message.delta", sess.ID)
					_, _ = e.broker.Publish(topic, sess.ID, map[string]any{
						"session_id": sess.ID,
						"delta":      chunk.DeltaText,
					})
				}
			}

			if chunk.ToolCall != nil {
				toolCalls = append(toolCalls, *chunk.ToolCall)
			}

			if chunk.StopReason != "" {
				stopReason = chunk.StopReason
			}
		}

		// Assemble assistant message
		var assistantBlocks []ContentBlock
		if fullAssistantText != "" {
			assistantBlocks = append(assistantBlocks, ContentBlock{
				Type: BlockTypeText,
				Text: fullAssistantText,
			})
		}
		for _, tc := range toolCalls {
			assistantBlocks = append(assistantBlocks, ContentBlock{
				Type:  BlockTypeToolUse,
				ID:    tc.ID,
				Name:  tc.Name,
				Input: tc.InputJSON,
			})
		}

		history = append(history, ChatMessage{
			Role:    RoleAssistant,
			Content: assistantBlocks,
		})

		// Check stopping conditions
		if stopReason == "end_turn" || len(toolCalls) == 0 {
			// If user injected a steering message while the assistant was responding, immediately continue.
			if steered := sess.DrainSteer(); len(steered) > 0 {
				combined := strings.Join(steered, "\n")
				history = append(history, ChatMessage{
					Role:    RoleUser,
					Content: []ContentBlock{{Type: BlockTypeText, Text: combined}},
				})
				continue
			}
			if e.broker != nil {
				topic := fmt.Sprintf("session.%s.message.completed", sess.ID)
				_, _ = e.broker.Publish(topic, sess.ID, map[string]any{
					"session_id": sess.ID,
					"content":    fullAssistantText,
				})
			}
			break
		}

		// 3. Execute tools (Act & Observe) with mid-run steering checkpointing
		if err := sess.Transition(session.StateExecuting); err != nil {
			return history, err
		}

		toolResults := e.executeToolCallsWithSteer(ctx, sess, toolCalls)

		if err := sess.Transition(session.StateRunning); err != nil {
			return history, err
		}

		// Append tool results enforcing Atomic Pair Retention
		var resultBlocks []ContentBlock
		for _, res := range toolResults {
			resultBlocks = append(resultBlocks, ContentBlock{
				Type:      BlockTypeToolResult,
				ToolUseID: res.ToolUseID,
				Content:   res.Content,
				IsError:   res.IsError,
			})
		}
		if steered := sess.DrainSteer(); len(steered) > 0 {
			resultBlocks = append(resultBlocks, ContentBlock{
				Type: BlockTypeText,
				Text: "[User Steering]: " + strings.Join(steered, "\n"),
			})
		}

		history = append(history, ChatMessage{
			Role:    RoleUser,
			Content: resultBlocks,
		})
	}

	return history, nil
}

// executeToolCallsWithSteer runs tools sequentially so that mid-run steering messages
// skip any unstarted remaining tools cleanly after the active tool completes.
func (e *Engine) executeToolCallsWithSteer(ctx context.Context, sess *session.Session, calls []ToolUseCall) []ToolResult {
	results := make([]ToolResult, len(calls))
	sessionID := ""
	if sess != nil {
		sessionID = sess.ID
	}

	for idx, c := range calls {
		if idx > 0 && sess != nil && sess.HasSteer() {
			results[idx] = ToolResult{
				ToolUseID: c.ID,
				Content:   "Skipped due to user steering.",
				IsError:   true,
			}
			continue
		}

		if e.broker != nil {
			startTopic := fmt.Sprintf("session.%s.tool.started", sessionID)
			_, _ = e.broker.Publish(startTopic, sessionID, map[string]any{
				"session_id": sessionID,
				"tool_id":    c.ID,
				"tool_name":  c.Name,
			})
		}

		res := e.executor.Execute(ctx, c)
		results[idx] = res

		if e.broker != nil {
			completeTopic := fmt.Sprintf("session.%s.tool.completed", sessionID)
			_, _ = e.broker.Publish(completeTopic, sessionID, map[string]any{
				"session_id": sessionID,
				"tool_id":    c.ID,
				"tool_name":  c.Name,
				"is_error":   res.IsError,
			})
		}
	}

	return results
}
