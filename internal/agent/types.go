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
	BlockTypeImage      ContentBlockType = "image"
	BlockTypeDocument   ContentBlockType = "document"
	BlockTypeToolUse    ContentBlockType = "tool_use"
	BlockTypeToolResult ContentBlockType = "tool_result"
)

// ContentBlock represents a typed piece of content (text, multimodal media, tool request, or tool output).
type ContentBlock struct {
	Type       ContentBlockType `json:"type"`
	Text       string           `json:"text,omitempty"`
	MediaType  string           `json:"media_type,omitempty"`
	DataBase64 string           `json:"data_base64,omitempty"`
	Filename   string           `json:"filename,omitempty"`
	ID         string           `json:"id,omitempty"`          // tool_use block ID
	Name       string           `json:"name,omitempty"`        // tool name
	Input      json.RawMessage  `json:"input,omitempty"`       // tool arguments
	ToolUseID  string           `json:"tool_use_id,omitempty"` // references tool_use block ID
	Content    string           `json:"content,omitempty"`     // tool output string
	IsError    bool             `json:"is_error,omitempty"`    // marks tool execution failure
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

// TokenUsage mirrors token consumption for a turn or call.
type TokenUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	ThinkingTokens           int `json:"thinking_tokens,omitempty"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
}

// StreamChunk represents a partial token or event emitted by the LLM during streaming.
type StreamChunk struct {
	Type          string       `json:"type"` // "text_delta", "thinking_delta", "tool_call_delta", "usage", "stop"
	DeltaText     string       `json:"delta_text,omitempty"`
	DeltaThinking string       `json:"delta_thinking,omitempty"`
	ToolCall      *ToolUseCall `json:"tool_call,omitempty"`
	Usage         *TokenUsage  `json:"usage,omitempty"`
	StopReason    string       `json:"stop_reason,omitempty"`
	Error         error        `json:"-"`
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
