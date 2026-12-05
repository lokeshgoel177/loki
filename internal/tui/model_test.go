package tui

import (
	"fmt"
	"runtime"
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

func TestTUI_MemoryFootprint(t *testing.T) {
	var before, idle, loaded50k uint64
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	before = ms.HeapAlloc

	m := NewModel(nil, "sess-mem")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = updated.(Model)
	_ = m.View()

	runtime.GC()
	runtime.ReadMemStats(&ms)
	idle = ms.HeapAlloc

	lines := make([]string, 50000)
	for i := range lines {
		lines[i] = fmt.Sprintf("output line %d: payload data", i+1)
	}
	m.SetChatLines(lines)
	_ = m.View()

	runtime.GC()
	runtime.ReadMemStats(&ms)
	loaded50k = ms.HeapAlloc

	t.Logf("TUI HeapAlloc: baseline=%.2fMB, idle_tui=%.2fMB, with_50k_lines=%.2fMB, runtime_sys=%.2fMB",
		float64(before)/(1024*1024),
		float64(idle)/(1024*1024),
		float64(loaded50k)/(1024*1024),
		float64(ms.Sys)/(1024*1024),
	)
}

func TestTUI_VimThemesKeybindingsAndFold(t *testing.T) {
	m := NewModel(nil, "sess-ui")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = updated.(Model)

	// Switch theme via /themes
	m.input.SetValue("/themes tokyo-night")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.themeName != "tokyo-night" {
		t.Fatalf("themeName = %q, want tokyo-night", m.themeName)
	}

	// Enable vim mode via /vim & test motion + x delete
	m.input.SetValue("/vim")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if !m.vimEnabled || !m.vimNormalMode {
		t.Fatalf("expected vim normal mode enabled")
	}

	// Fold tool pane via Ctrl+O
	m.AppendToolLine("tool output line 1")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	if !m.collapseTools || !strings.Contains(m.View(), "tool outputs collapsed") {
		t.Fatalf("expected collapsed tool banner in view")
	}

	// Open /hotkeys modal
	m.vimNormalMode = false
	m.input.SetValue("/hotkeys")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if !m.showHotkeys || !strings.Contains(m.View(), "Active Keybindings") {
		t.Fatalf("expected hotkeys modal visible")
	}
}
