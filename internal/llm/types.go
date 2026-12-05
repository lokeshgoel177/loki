package llm

import "encoding/json"

// Role identifies the speaker of a message in the conversation.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// ContentBlock represents a single typed block inside a message
// (plain text, a model tool_use request, or a tool_result response).
type ContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

// Message represents a single turn in the LLM conversation history.
type Message struct {
	Role    Role           `json:"role"`
	Content []ContentBlock `json:"content"`
}

// ToolSchema describes a tool's name, purpose, and JSON Schema parameters.
type ToolSchema struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// ChatRequest contains everything needed to invoke a streaming LLM completion.
type ChatRequest struct {
	Model        string
	SystemPrompt string
	AgentsMD     string
	Tools        []ToolSchema
	Messages     []Message
	MaxTokens    int
}

// TokenUsage tracks input, output, and prompt-cache token counters.
type TokenUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
}

// ChunkType classifies events emitted by StreamChat.
type ChunkType string

const (
	ChunkTextDelta ChunkType = "text_delta"
	ChunkToolUse   ChunkType = "tool_use"
	ChunkUsage     ChunkType = "usage"
	ChunkStop      ChunkType = "stop"
	ChunkError     ChunkType = "error"
)

// ToolCall represents a completed tool invocation parsed from the model stream.
type ToolCall struct {
	ID        string
	Name      string
	InputJSON json.RawMessage
}

// StreamChunk is a single incremental event emitted by a Provider.
type StreamChunk struct {
	Type       ChunkType
	DeltaText  string
	ToolCall   *ToolCall
	Usage      *TokenUsage
	StopReason string
	Err        error
}
