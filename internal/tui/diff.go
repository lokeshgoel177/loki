package tui

import (
	"fmt"
	"strings"
)

// RenderDiff applies syntax highlighting to a unified diff or patch string.
func RenderDiff(patch string) string {
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	var b strings.Builder
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---"):
			b.WriteString(diffMetaStyle.Render(line))
		case strings.HasPrefix(line, "@@"):
			b.WriteString(diffHunkStyle.Render(line))
		case strings.HasPrefix(line, "+"):
			b.WriteString(diffAddStyle.Render(line))
		case strings.HasPrefix(line, "-"):
			b.WriteString(diffDelStyle.Render(line))
		default:
			b.WriteString(line)
		}
		if i < len(lines)-1 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// BuildEditPreview formats a simple unified-style diff preview from oldString and newString.
func BuildEditPreview(path, oldString, newString string) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ edit @@\n", path, path))
	for _, l := range strings.Split(strings.ReplaceAll(oldString, "\r\n", "\n"), "\n") {
		b.WriteString("-" + l + "\n")
	}
	for _, l := range strings.Split(strings.ReplaceAll(newString, "\r\n", "\n"), "\n") {
		b.WriteString("+" + l + "\n")
	}
	return b.String()
}
