package truncation

import (
	"fmt"
	"strings"
	"testing"
)

func TestTruncate_WithinLimits(t *testing.T) {
	in := "line1\nline2\nline3"
	res := Truncate(in)
	if res.Truncated || res.Text != in || res.OmittedLines != 0 {
		t.Fatalf("expected no truncation, got %+v", res)
	}
}

func TestTruncate_ExceedsLineLimit(t *testing.T) {
	var lines []string
	for i := 1; i <= 600; i++ {
		lines = append(lines, fmt.Sprintf("line-%d", i))
	}
	res := Truncate(strings.Join(lines, "\n"))
	if !res.Truncated {
		t.Fatalf("expected truncation for 600 lines")
	}
	if res.OmittedLines != 300 {
		t.Fatalf("expected 300 omitted lines, got %d", res.OmittedLines)
	}
	if !strings.Contains(res.Text, "line-1\n") || !strings.Contains(res.Text, "line-600") {
		t.Fatalf("expected head and tail lines preserved")
	}
	if !strings.Contains(res.Text, "[truncated: 300 lines omitted]") {
		t.Fatalf("expected omission marker, got:\n%s", res.Text)
	}
}

func TestTruncate_ExceedsByteLimit(t *testing.T) {
	big := strings.Repeat("A", MaxBytes+5000)
	res := Truncate(big)
	if !res.Truncated {
		t.Fatalf("expected byte truncation")
	}
	if len(res.Text) > MaxBytes+128 {
		t.Fatalf("expected output near MaxBytes, got %d", len(res.Text))
	}
}
