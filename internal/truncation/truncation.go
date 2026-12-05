package truncation

import (
	"fmt"
	"strings"
)

const (
	MaxLines  = 500
	MaxBytes  = 40 * 1024 // 40KB
	HeadLines = 200
	TailLines = 100
)

// Result holds the potentially truncated output and metadata.
type Result struct {
	Text         string
	Truncated    bool
	OmittedLines int
}

// Truncate enforces the 500-line / 40KB ingestion cap on tool output.
// When exceeded, it retains the first 200 and last 100 lines with an omission marker,
// and further trims bytes if the retained lines still exceed 40KB.
func Truncate(raw string) Result {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	if len(lines) <= MaxLines && len(normalized) <= MaxBytes {
		return Result{Text: raw, Truncated: false}
	}

	var out string
	omitted := 0

	if len(lines) > HeadLines+TailLines {
		head := strings.Join(lines[:HeadLines], "\n")
		tail := strings.Join(lines[len(lines)-TailLines:], "\n")
		omitted = len(lines) - HeadLines - TailLines
		out = fmt.Sprintf("%s\n[truncated: %d lines omitted]\n%s", head, omitted, tail)
	} else {
		out = normalized
	}

	if len(out) > MaxBytes {
		half := (MaxBytes - 64) / 2
		if half < 0 {
			half = 0
		}
		out = fmt.Sprintf("%s\n[truncated: %d bytes omitted]\n%s",
			out[:half], len(out)-2*half, out[len(out)-half:])
	}

	return Result{
		Text:         out,
		Truncated:    true,
		OmittedLines: omitted,
	}
}
