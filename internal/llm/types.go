package llm

import "encoding/json"

// Role identifies the speaker of a message in the conversation.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// ContentBlock represents a single typed block inside a message
// (plain text, multimodal image/document, a model tool_use request, or a tool_result response).
type ContentBlock struct {
	Type       string          `json:"type"`
	Text       string          `json:"text,omitempty"`
	MediaType  string          `json:"media_type,omitempty"`
	DataBase64 string          `json:"data_base64,omitempty"`
	Filename   string          `json:"filename,omitempty"`
	ID         string          `json:"id,omitempty"`
	Name       string          `json:"name,omitempty"`
	Input      json.RawMessage `json:"input,omitempty"`
	ToolUseID  string          `json:"tool_use_id,omitempty"`
	Content    string          `json:"content,omitempty"`
	IsError    bool            `json:"is_error,omitempty"`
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

// ThinkingLevel controls extended reasoning effort across providers.
type ThinkingLevel string

const (
	ThinkingOff     ThinkingLevel = "off"
	ThinkingMinimal ThinkingLevel = "minimal"
	ThinkingLow     ThinkingLevel = "low"
	ThinkingMedium  ThinkingLevel = "medium"
	ThinkingHigh    ThinkingLevel = "high"
	ThinkingXHigh   ThinkingLevel = "xhigh"
)

// BudgetTokens maps a ThinkingLevel to a token budget for Anthropic/Gemini thinking APIs.
func (l ThinkingLevel) BudgetTokens() int {
	switch l {
	case ThinkingMinimal:
		return 1024
	case ThinkingLow:
		return 2048
	case ThinkingMedium:
		return 8192
	case ThinkingHigh:
		return 16384
	case ThinkingXHigh:
		return 32768
	default:
		return 0
	}
}

// ReasoningEffort maps a ThinkingLevel to OpenAI's reasoning effort strings.
func (l ThinkingLevel) ReasoningEffort() string {
	switch l {
	case ThinkingMinimal, ThinkingLow:
		return "low"
	case ThinkingMedium:
		return "medium"
	case ThinkingHigh, ThinkingXHigh:
		return "high"
	default:
		return ""
	}
}

// ChatRequest contains everything needed to invoke a streaming LLM completion.
type ChatRequest struct {
	Model         string
	SystemPrompt  string
	AgentsMD      string
	Tools         []ToolSchema
	Messages      []Message
	MaxTokens     int
	ThinkingLevel ThinkingLevel
}

// TokenUsage tracks input, output, reasoning, and prompt-cache token counters.
type TokenUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	ThinkingTokens           int `json:"thinking_tokens,omitempty"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
}

// ChunkType classifies events emitted by StreamChat.
type ChunkType string

const (
	ChunkTextDelta     ChunkType = "text_delta"
	ChunkThinkingDelta ChunkType = "thinking_delta"
	ChunkToolUse       ChunkType = "tool_use"
	ChunkUsage         ChunkType = "usage"
	ChunkStop          ChunkType = "stop"
	ChunkError         ChunkType = "error"
)

// ToolCall represents a completed tool invocation parsed from the model stream.
type ToolCall struct {
	ID        string
	Name      string
	InputJSON json.RawMessage
}

// StreamChunk is a single incremental event emitted by a Provider.
type StreamChunk struct {
	Type          ChunkType
	DeltaText     string
	DeltaThinking string
	ToolCall      *ToolCall
	Usage         *TokenUsage
	StopReason    string
	Err           error
}
