package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/lokeshgoel177/loki/internal/protocol"
)

func TestTUI_VirtualScroll50kLinesAndDiff(t *testing.T) {
	m := NewModel(nil, "sess-tui-1")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = updated.(Model)

	lines := make([]string, 50000)
	for i := range lines {
		lines[i] = fmt.Sprintf("output line %d: payload data", i+1)
	}

	start := time.Now()
	m.SetChatLines(lines)
	view := m.View()
	elapsed := time.Since(start)

	if elapsed > 500*time.Millisecond {
		t.Fatalf("expected fast virtual scroll render for 50k lines, took %s", elapsed)
	}
	if !strings.Contains(view, "Conversation") || !strings.Contains(view, "Tools & Diffs") {
		t.Fatalf("expected split-view workspace headers")
	}

	patch := BuildEditPreview("main.go", "oldLine()", "newLine()")
	m.SetDiffPreview(patch)
	if !strings.Contains(m.toolsVP.View(), "newLine()") {
		t.Fatalf("expected diff preview in tools viewport")
	}
}

func TestTUI_CommandPaletteAndPermissionModal(t *testing.T) {
	m := NewModel(nil, "sess-tui-2")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = updated.(Model)

	// Open command palette with Ctrl+P and select model
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlP})
	m = updated.(Model)
	if !m.showPalette {
		t.Fatalf("expected command palette open on Ctrl+P")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.showPalette {
		t.Fatalf("expected palette to close on Enter")
	}

	// Trigger permission modal via daemon event
	var gotReqID, gotDecision string
	m.OnPerm = func(reqID, decision string) {
		gotReqID = reqID
		gotDecision = decision
	}
	updated, _ = m.Update(EventMsg{
		Env: &protocol.MessageEnvelope{
			Method: "permission.requested",
			Params: []byte(`{"request_id":"perm-9","tool_name":"bash","command":"rm -rf tmp","reason":"high risk"}`),
		},
	})
	m = updated.(Model)
	if m.permPrompt == nil || !strings.Contains(m.View(), "Permission Required") {
		t.Fatalf("expected permission modal visible")
	}

	// Move right to [Allow for session] and press Enter
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if gotReqID != "perm-9" || gotDecision != "allow_session" {
		t.Fatalf("unexpected permission resolution: req=%q dec=%q", gotReqID, gotDecision)
	}
}
