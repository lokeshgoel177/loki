package agent

import (
	"context"
	"encoding/json"
)

// Role defines the author of a conversation message.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// ContentBlockType denotes the kind of content inside a turn.
type ContentBlockType string

const (
	BlockTypeText       ContentBlockType = "text"
	BlockTypeToolUse    ContentBlockType = "tool_use"
	BlockTypeToolResult ContentBlockType = "tool_result"
)

// ContentBlock represents a typed piece of content (text, tool request, or tool output).
type ContentBlock struct {
	Type      ContentBlockType `json:"type"`
	Text      string           `json:"text,omitempty"`
	ID        string           `json:"id,omitempty"`          // tool_use block ID
	Name      string           `json:"name,omitempty"`        // tool name
	Input     json.RawMessage  `json:"input,omitempty"`       // tool arguments
	ToolUseID string           `json:"tool_use_id,omitempty"` // references tool_use block ID
	Content   string           `json:"content,omitempty"`     // tool output string
	IsError   bool             `json:"is_error,omitempty"`    // marks tool execution failure
}

// ChatMessage represents a single turn in the conversation.
type ChatMessage struct {
	Role    Role           `json:"role"`
	Content []ContentBlock `json:"content"`
}

// ToolDefinition defines the JSON schema for a tool provided to the LLM.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// StreamChunk represents a partial token or event emitted by the LLM during streaming.
type StreamChunk struct {
	Type       string       `json:"type"` // "text_delta", "tool_call_delta", "stop"
	DeltaText  string       `json:"delta_text,omitempty"`
	ToolCall   *ToolUseCall `json:"tool_call,omitempty"`
	StopReason string       `json:"stop_reason,omitempty"`
	Error      error        `json:"-"`
}

// ToolUseCall specifies a parsed tool request from the model.
type ToolUseCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	InputJSON json.RawMessage `json:"input_json"`
}

// ToolResult encapsulates the outcome of executing a tool.
type ToolResult struct {
	ToolUseID string `json:"tool_use_id"`
	Content   string `json:"content"`
	IsError   bool   `json:"is_error"`
}

// LLMProvider abstracts the model backend (e.g. Anthropic Messages API).
type LLMProvider interface {
	StreamChat(ctx context.Context, messages []ChatMessage, tools []ToolDefinition) (<-chan StreamChunk, error)
}

// ToolExecutor abstracts tool invocation.
type ToolExecutor interface {
	Execute(ctx context.Context, call ToolUseCall) ToolResult
	IsSafe(toolName string) bool
}
