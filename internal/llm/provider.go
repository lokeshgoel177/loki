package llm

import "context"

// Provider abstracts a streaming LLM backend (e.g. Anthropic Claude).
type Provider interface {
	StreamChat(ctx context.Context, req ChatRequest) (<-chan StreamChunk, error)
}
