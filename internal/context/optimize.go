package context

import (
	"fmt"
	"strings"

	"github.com/lokeshgoel177/loki/internal/llm"
)

// IsolatedSubagentWindow creates a private, lightweight message history for a
// subagent so it does not inherit the parent session's full token history.
func IsolatedSubagentWindow(taskPrompt string) []llm.Message {
	return []llm.Message{
		{
			Role: llm.RoleUser,
			Content: []llm.ContentBlock{
				{Type: "text", Text: strings.TrimSpace(taskPrompt)},
			},
		},
	}
}

// MergeSubagentSummary appends only the final distilled artifact/summary from a
// subagent into the parent conversation history.
func MergeSubagentSummary(parentHistory []llm.Message, agentID, summary string) []llm.Message {
	block := llm.ContentBlock{
		Type: "text",
		Text: fmt.Sprintf("[Subagent %s Summary]\n%s", agentID, strings.TrimSpace(summary)),
	}
	return append(parentHistory, llm.Message{
		Role:    llm.RoleUser,
		Content: []llm.ContentBlock{block},
	})
}

// PruneToolTraces compacts verbose non-error tool_result blocks in older turns
// (before the last keepRecentTurns messages) while preserving error checkpoints
// and recent turns intact.
func PruneToolTraces(history []llm.Message, keepRecentTurns int) []llm.Message {
	if keepRecentTurns < 0 {
		keepRecentTurns = 0
	}
	if len(history) <= keepRecentTurns {
		return history
	}

	cutoff := len(history) - keepRecentTurns
	out := make([]llm.Message, len(history))

	for i, msg := range history {
		if i >= cutoff {
			out[i] = msg
			continue
		}

		clonedBlocks := make([]llm.ContentBlock, len(msg.Content))
		for j, blk := range msg.Content {
			if blk.Type == "tool_result" && !blk.IsError && len(blk.Content) > 120 {
				blk.Content = fmt.Sprintf("[pruned tool_result %s (%d bytes)]", blk.ToolUseID, len(blk.Content))
			}
			clonedBlocks[j] = blk
		}
		out[i] = llm.Message{
			Role:    msg.Role,
			Content: clonedBlocks,
		}
	}
	return out
}
