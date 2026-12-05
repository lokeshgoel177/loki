package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/lokeshgoel177/loki/internal/events"
)

// TodoItem represents one structured session checklist task.
type TodoItem struct {
	ID       string `json:"id"`
	Content  string `json:"content"`
	Status   string `json:"status"`   // "pending", "in_progress", "completed", "cancelled"
	Priority string `json:"priority"` // "low", "medium", "high"
}

// TodoStore maintains per-session checklists cleanly in memory and notifies subscribed clients.
type TodoStore struct {
	mu     sync.RWMutex
	items  []TodoItem
	sessID string
	broker *events.EventBroker
}

// NewTodoStore creates a TodoStore bound optionally to an EventBroker session stream.
func NewTodoStore(sessionID string, broker *events.EventBroker) *TodoStore {
	return &TodoStore{sessID: sessionID, broker: broker}
}

func (s *TodoStore) Set(items []TodoItem) {
	s.mu.Lock()
	s.items = append([]TodoItem(nil), items...)
	s.mu.Unlock()
	if s.broker != nil && s.sessID != "" {
		_, _ = s.broker.Publish(fmt.Sprintf("session.%s.todos_updated", s.sessID), s.sessID, map[string]any{
			"session_id": s.sessID,
			"todos":      items,
		})
	}
}

func (s *TodoStore) List() []TodoItem {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]TodoItem(nil), s.items...)
}

// TodoWriteTool replaces/updates the structured session todo list.
type TodoWriteTool struct {
	store *TodoStore
}

func NewTodoWriteTool(store *TodoStore) *TodoWriteTool { return &TodoWriteTool{store: store} }
func (t *TodoWriteTool) Name() string                  { return "todo_write" }
func (t *TodoWriteTool) Description() string {
	return "Update the structured task checklist for the current session."
}
func (t *TodoWriteTool) IsSafe() bool { return true }
func (t *TodoWriteTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"todos": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"id": {"type": "string"},
						"content": {"type": "string"},
						"status": {"type": "string", "enum": ["pending", "in_progress", "completed", "cancelled"]},
						"priority": {"type": "string", "enum": ["low", "medium", "high"]}
					},
					"required": ["id", "content", "status"]
				}
			}
		},
		"required": ["todos"]
	}`)
}

func (t *TodoWriteTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		Todos []TodoItem `json:"todos"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("todo_write: invalid input: %w", err)
	}
	t.store.Set(in.Todos)
	return fmt.Sprintf("updated %d todo items", len(in.Todos)), nil
}

// TodoReadTool returns the current session todo list as JSON.
type TodoReadTool struct {
	store *TodoStore
}

func NewTodoReadTool(store *TodoStore) *TodoReadTool { return &TodoReadTool{store: store} }
func (t *TodoReadTool) Name() string                 { return "todo_read" }
func (t *TodoReadTool) Description() string {
	return "Read the current structured task checklist."
}
func (t *TodoReadTool) IsSafe() bool { return true }
func (t *TodoReadTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (t *TodoReadTool) Execute(_ context.Context, _ json.RawMessage) (string, error) {
	b, _ := json.MarshalIndent(t.store.List(), "", "  ")
	return string(b), nil
}

// QuestionAsker resolves structured clarification prompts interactively or via default callback.
type QuestionAsker interface {
	Ask(ctx context.Context, q QuestionRequest) ([]string, error)
}

type QuestionRequest struct {
	Question    string   `json:"question"`
	Options     []string `json:"options,omitempty"`
	MultiSelect bool     `json:"multi_select,omitempty"`
}

// QuestionTool asks the user clarifying multiple-choice or freeform questions.
type QuestionTool struct {
	asker QuestionAsker
}

func NewQuestionTool(asker QuestionAsker) *QuestionTool { return &QuestionTool{asker: asker} }
func (t *QuestionTool) Name() string                   { return "question" }
func (t *QuestionTool) Description() string {
	return "Ask the user a structured single-select or multi-select clarification question and await their response."
}
func (t *QuestionTool) IsSafe() bool { return true }
func (t *QuestionTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"question": {"type": "string"},
			"options": {"type": "array", "items": {"type": "string"}},
			"multi_select": {"type": "boolean"}
		},
		"required": ["question"]
	}`)
}

func (t *QuestionTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var req QuestionRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return "", fmt.Errorf("question: invalid input: %w", err)
	}
	if req.Question == "" {
		return "", fmt.Errorf("question: prompt text is required")
	}
	if t.asker == nil {
		return "No interactive UI attached to answer question.", nil
	}
	answers, err := t.asker.Ask(ctx, req)
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(map[string]any{"answers": answers})
	return string(b), nil
}
