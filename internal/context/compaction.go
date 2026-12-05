package context

import (
	stdctx "context"
	"fmt"
	"strings"

	"github.com/lokeshgoel177/loki/internal/llm"
)

const (
	DefaultContextWindow = 200000
	AutoCompactRatio     = 0.75
	KeepRecentTurns      = 2
)

// ModelWindowSize returns the token capacity for known models.
func ModelWindowSize(model string) int {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "claude"):
		return 200000
	case strings.Contains(m, "gpt-4o"):
		return 128000
	case strings.Contains(m, "gemini"):
		return 1000000
	default:
		return DefaultContextWindow
	}
}

// BudgetTracker tracks token consumption against a model's context window.
type BudgetTracker struct {
	Model         string
	WindowSize    int
	CurrentTokens int
}

// NewBudgetTracker constructs a BudgetTracker for the given model.
func NewBudgetTracker(model string) *BudgetTracker {
	return &BudgetTracker{
		Model:      model,
		WindowSize: ModelWindowSize(model),
	}
}

// Update records the latest token count from provider usage.
func (b *BudgetTracker) Update(usage llm.TokenUsage) {
	b.CurrentTokens = usage.InputTokens + usage.CacheCreationInputTokens + usage.CacheReadInputTokens + usage.OutputTokens
}

// ShouldCompact returns true when CurrentTokens reaches 75% of WindowSize.
func (b *BudgetTracker) ShouldCompact() bool {
	if b.WindowSize <= 0 {
		return false
	}
	return float64(b.CurrentTokens) >= float64(b.WindowSize)*AutoCompactRatio
}

// CompactionResult holds the compressed conversation and summary metadata.
type CompactionResult struct {
	Summary      string
	Messages     []llm.Message
	OldTokens    int
	NewEstTokens int
}

// Compactor summarizes older conversation turns via an LLM provider while preserving
// the most recent turns.
type Compactor struct {
	provider llm.Provider
	model    string
}

// NewCompactor constructs a Compactor.
func NewCompactor(provider llm.Provider, model string) *Compactor {
	return &Compactor{
		provider: provider,
		model:    model,
	}
}

// Compact summarizes older messages and returns [Summary] + [Last 2 Turns].
// focusArea is optional (used by `/compact --focus=<area>`).
func (c *Compactor) Compact(ctx stdctx.Context, history []llm.Message, focusArea string, oldTokens int) (CompactionResult, error) {
	if len(history) <= KeepRecentTurns {
		return CompactionResult{
			Messages:  history,
			OldTokens: oldTokens,
		}, nil
	}

	splitIdx := len(history) - KeepRecentTurns
	toSummarize := history[:splitIdx]
	recent := history[splitIdx:]

	prompt := buildCompactionPrompt(toSummarize, focusArea)
	ch, err := c.provider.StreamChat(ctx, llm.ChatRequest{
		Model:        c.model,
		SystemPrompt: "You are a concise technical session summarizer.",
		Messages: []llm.Message{
			{
				Role: llm.RoleUser,
				Content: []llm.ContentBlock{
					{Type: "text", Text: prompt},
				},
			},
		},
		MaxTokens: 1024,
	})
	if err != nil {
		return CompactionResult{}, fmt.Errorf("compaction: stream failed: %w", err)
	}

	var summaryBuilder strings.Builder
	var outTokens int
	for chunk := range ch {
		if chunk.Err != nil {
			return CompactionResult{}, fmt.Errorf("compaction: %w", chunk.Err)
		}
		if chunk.Type == llm.ChunkTextDelta {
			summaryBuilder.WriteString(chunk.DeltaText)
		}
		if chunk.Type == llm.ChunkUsage && chunk.Usage != nil {
			outTokens = chunk.Usage.OutputTokens
		}
	}

	summary := strings.TrimSpace(summaryBuilder.String())
	if summary == "" {
		summary = "Session history compacted."
	}

	summaryMsg := llm.Message{
		Role: llm.RoleUser,
		Content: []llm.ContentBlock{
			{Type: "text", Text: "[Compacted Conversation Summary]\n" + summary},
		},
	}

	compressed := make([]llm.Message, 0, 1+len(recent))
	compressed = append(compressed, summaryMsg)
	compressed = append(compressed, recent...)

	if outTokens == 0 {
		outTokens = len(summary) / 4
	}

	return CompactionResult{
		Summary:      summary,
		Messages:     compressed,
		OldTokens:    oldTokens,
		NewEstTokens: outTokens,
	}, nil
}

func buildCompactionPrompt(msgs []llm.Message, focusArea string) string {
	var b strings.Builder
	b.WriteString("Summarize the conversation below into a structured checkpoint covering:\n")
	b.WriteString("1. Goals & decisions\n2. Files modified or read\n3. Test/command results\n4. Next steps\n")
	if strings.TrimSpace(focusArea) != "" {
		b.WriteString("Pay special attention to: " + strings.TrimSpace(focusArea) + "\n")
	}
	b.WriteString("\n--- CONVERSATION ---\n")
	for _, m := range msgs {
		b.WriteString(string(m.Role) + ": ")
		for _, blk := range m.Content {
			switch blk.Type {
			case "text":
				b.WriteString(blk.Text + "\n")
			case "tool_use":
				b.WriteString(fmt.Sprintf("[tool_use %s] %s\n", blk.Name, string(blk.Input)))
			case "tool_result":
				b.WriteString(fmt.Sprintf("[tool_result %s] %s\n", blk.ToolUseID, blk.Content))
			}
		}
	}
	return b.String()
}
