package session

import (
	"fmt"
	"strings"

	"github.com/lokeshgoel177/loki/internal/store"
)

// FormatTreeASCII renders a session DAG as a readable indented tree for CLI/TUI views.
func FormatTreeASCII(tree *store.SessionTree) string {
	if tree == nil || len(tree.Nodes) == 0 {
		return "(empty session tree)"
	}
	var b strings.Builder
	for _, n := range tree.Nodes {
		indent := strings.Repeat("  ", n.Depth)
		marker := "○"
		if n.ID == tree.HeadNodeID {
			marker = "★"
		} else if n.IsActive {
			marker = "●"
		}
		label := ""
		if n.BranchLabel != "" {
			label = fmt.Sprintf(" [%s]", n.BranchLabel)
		}
		b.WriteString(fmt.Sprintf("%s%s %s (%s)%s: %s\n", indent, marker, n.ID, n.Role, label, n.Preview))
	}
	return b.String()
}
