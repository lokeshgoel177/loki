package agent

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/session"
)

// MockLLM simulates a multi-turn LLM response.
type MockLLM struct {
	mu   sync.Mutex
	turn int
}

func (m *MockLLM) StreamChat(ctx context.Context, messages []ChatMessage, tools []ToolDefinition) (<-chan StreamChunk, error) {
	ch := make(chan StreamChunk, 10)
	m.mu.Lock()
	m.turn++
	turn := m.turn
	m.mu.Unlock()

	go func() {
		defer close(ch)
		if turn == 1 {
			ch <- StreamChunk{DeltaText: "Inspecting main.go"}
			ch <- StreamChunk{
				ToolCall: &ToolUseCall{
					ID:        "call_1",
					Name:      "read_file",
					InputJSON: json.RawMessage(`{"path": "main.go"}`),
				},
				StopReason: "tool_use",
			}
		} else {
			ch <- StreamChunk{DeltaText: "File contains main package."}
			ch <- StreamChunk{StopReason: "end_turn"}
		}
	}()

	return ch, nil
}

// MockExecutor simulates tool execution.
type MockExecutor struct {
	mu          sync.Mutex
	calledTools []string
}

func (m *MockExecutor) Execute(ctx context.Context, call ToolUseCall) ToolResult {
	m.mu.Lock()
	m.calledTools = append(m.calledTools, call.Name)
	m.mu.Unlock()

	return ToolResult{
		ToolUseID: call.ID,
		Content:   "package main\nfunc main() {}",
		IsError:   false,
	}
}

func (m *MockExecutor) IsSafe(toolName string) bool {
	return true
}

func TestReActLoopExecution(t *testing.T) {
	broker := events.NewEventBroker()

	sess := session.NewSession("/workspace", "master", broker)
	mockLLM := &MockLLM{}
	mockExec := &MockExecutor{}

	engine := NewEngine(mockLLM, mockExec, broker, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	history, err := engine.RunTurn(ctx, sess, nil, "What is in main.go?")
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}

	// Verify history turns:
	// Turn 0: User ("What is in main.go?")
	// Turn 1: Assistant (text + tool_use)
	// Turn 2: User (tool_result)
	// Turn 3: Assistant (final answer)
	if len(history) != 4 {
		t.Fatalf("expected 4 message turns, got %d", len(history))
	}

	if history[1].Role != RoleAssistant || len(history[1].Content) != 2 {
		t.Fatalf("expected assistant turn with text and tool_use")
	}

	if history[2].Role != RoleUser || history[2].Content[0].Type != BlockTypeToolResult {
		t.Fatalf("expected user turn with tool_result")
	}

	if history[3].Role != RoleAssistant || history[3].Content[0].Text != "File contains main package." {
		t.Fatalf("expected final assistant text")
	}

	if sess.GetState() != session.StateIdle {
		t.Fatalf("expected session state to return to Idle, got: %s", sess.GetState())
	}
}

func TestReActLoopCancellation(t *testing.T) {
	broker := events.NewEventBroker()
	sess := session.NewSession("/workspace", "master", broker)

	// Create an LLM that hangs waiting for context cancellation
	hangingLLM := &hangingProvider{}
	engine := NewEngine(hangingLLM, &MockExecutor{}, broker, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	_, err := engine.RunTurn(ctx, sess, nil, "Should abort")
	if err == nil {
		t.Fatalf("expected error on cancelled context")
	}
}

type hangingProvider struct{}

func (h *hangingProvider) StreamChat(ctx context.Context, messages []ChatMessage, tools []ToolDefinition) (<-chan StreamChunk, error) {
	ch := make(chan StreamChunk)
	go func() {
		defer close(ch)
		<-ctx.Done()
	}()
	return ch, nil
}

func TestReActLoopToolErrorRecovery(t *testing.T) {
	broker := events.NewEventBroker()
	sess := session.NewSession("/workspace", "master", broker)

	errLLM := &errorRecoveryLLM{}
	errExec := &erroringExecutor{}

	engine := NewEngine(errLLM, errExec, broker, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	history, err := engine.RunTurn(ctx, sess, nil, "Read nonexistent file")
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}

	if len(history) != 4 {
		t.Fatalf("expected 4 message turns, got %d", len(history))
	}

	// Turn 2 is the tool_result with is_error = true
	toolResult := history[2].Content[0]
	if !toolResult.IsError {
		t.Fatalf("expected tool_result to indicate error")
	}

	// Turn 3 is the assistant acknowledging the error and finishing
	if history[3].Content[0].Text != "Handled missing file." {
		t.Fatalf("unexpected assistant response: %s", history[3].Content[0].Text)
	}
}

type errorRecoveryLLM struct {
	turn int
}

func (e *errorRecoveryLLM) StreamChat(ctx context.Context, messages []ChatMessage, tools []ToolDefinition) (<-chan StreamChunk, error) {
	ch := make(chan StreamChunk, 5)
	e.turn++

	go func() {
		defer close(ch)
		if e.turn == 1 {
			ch <- StreamChunk{
				ToolCall: &ToolUseCall{
					ID:        "err_call",
					Name:      "read_file",
					InputJSON: json.RawMessage(`{"path": "missing.txt"}`),
				},
				StopReason: "tool_use",
			}
		} else {
			ch <- StreamChunk{
				DeltaText:  "Handled missing file.",
				StopReason: "end_turn",
			}
		}
	}()

	return ch, nil
}

type erroringExecutor struct{}

func (e *erroringExecutor) Execute(ctx context.Context, call ToolUseCall) ToolResult {
	return ToolResult{
		ToolUseID: call.ID,
		Content:   "file not found: missing.txt",
		IsError:   true,
	}
}

func (e *erroringExecutor) IsSafe(toolName string) bool {
	return true
}
