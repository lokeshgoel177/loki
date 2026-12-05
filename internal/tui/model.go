package tui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/lokeshgoel177/loki/internal/client"
	"github.com/lokeshgoel177/loki/internal/media"
	"github.com/lokeshgoel177/loki/internal/protocol"
)

type activePane int

const (
	paneChat activePane = iota
	paneTools
)

// PaletteItem represents a quick-action entry in the Ctrl+P / '/' command palette.
type PaletteItem struct {
	Label       string
	Description string
	Action      string // "switch_session", "inspect_tools", "select_model", "compact"
	Value       string
}

// PermissionPrompt represents an active interactive permission dialog.
type PermissionPrompt struct {
	RequestID string
	ToolName  string
	Command   string
	Reason    string
	Selected  int // 0=Allow once, 1=Allow for session, 2=Deny
}

// EventMsg wraps a streaming notification from agentd.
type EventMsg struct {
	Env *protocol.MessageEnvelope
}

// StreamClosedMsg signals the daemon event stream closed.
type StreamClosedMsg struct{}

// Model is the Bubble Tea TUI workspace model.
type Model struct {
	client        *client.Client
	sessionID     string
	modelName     string
	primaryMode   string
	thinkingLevel string
	totalTokens   int
	totalCostUSD  float64
	isBusy        bool
	steerCount    int
	followUpCount int

	width  int
	height int

	chatVP  viewport.Model
	toolsVP viewport.Model
	input   textinput.Model

	chatLines []string
	toolLines []string
	diffText  string
	focus     activePane

	// Command palette (Ctrl+P or '/')
	showPalette  bool
	paletteItems []PaletteItem
	paletteIdx   int

	// Interactive session tree modal (/tree)
	showTree  bool
	treeNodes []client.TreeNodeInfo
	treeIdx   int

	// Interactive permission modal
	permPrompt *PermissionPrompt
	OnPerm     func(reqID, decision string)
}

// NewModel constructs a TUI Model bound to an optional IPC client and session ID.
func NewModel(c *client.Client, sessionID string) Model {
	ti := textinput.New()
	ti.Placeholder = "Ask Loki... (Ctrl+P: palette, Tab: switch pane, Ctrl+C: quit)"
	ti.Focus()
	ti.CharLimit = 4096

	chatVP := viewport.New(60, 20)
	toolsVP := viewport.New(40, 20)

	return Model{
		client:        c,
		sessionID:     sessionID,
		modelName:     "claude-sonnet-4-20250514",
		primaryMode:   "build",
		thinkingLevel: "off",
		chatVP:        chatVP,
		toolsVP:   toolsVP,
		input:     ti,
		paletteItems: []PaletteItem{
			{Label: "Switch Session", Description: "List and attach to another session", Action: "switch_session"},
			{Label: "Inspect Tools", Description: "Focus live tool & diff panel", Action: "inspect_tools"},
			{Label: "Model: Claude Sonnet 4", Description: "Switch active model", Action: "select_model", Value: "claude-sonnet-4-20250514"},
			{Label: "Model: Claude Opus 4", Description: "Switch active model", Action: "select_model", Value: "claude-opus-4-20250514"},
			{Label: "Compact Context", Description: "Trigger /compact on current session", Action: "compact"},
		},
	}
}

func (m Model) Init() tea.Cmd {
	if m.client == nil {
		return textinput.Blink
	}
	return tea.Batch(textinput.Blink, waitForEvent(m.client))
}

func waitForEvent(c *client.Client) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-c.Events()
		if !ok {
			return StreamClosedMsg{}
		}
		return EventMsg{Env: ev}
	}
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.resizeViewports()

	case EventMsg:
		m.handleDaemonEvent(msg.Env)
		if m.client != nil {
			cmds = append(cmds, waitForEvent(m.client))
		}

	case tea.KeyMsg:
		// 1. Permission modal takes priority when active
		if m.permPrompt != nil {
			switch msg.String() {
			case "left", "shift+tab":
				if m.permPrompt.Selected > 0 {
					m.permPrompt.Selected--
				}
			case "right", "tab":
				if m.permPrompt.Selected < 2 {
					m.permPrompt.Selected++
				}
			case "1":
				m.resolvePerm("allow_once")
			case "2":
				m.resolvePerm("allow_session")
			case "3", "esc":
				m.resolvePerm("deny")
			case "alt+up":
			if m.client != nil && m.sessionID != "" {
				if popped, ok, err := m.client.PopQueue(context.Background(), m.sessionID); err == nil && ok {
					m.input.SetValue(popped)
					m.AppendChatLine("[system] popped queued message into editor")
				}
			}
			return m, nil
		case "alt+enter":
			val := strings.TrimSpace(m.input.Value())
			m.input.SetValue("")
			if val != "" {
				m.AppendChatLine("You (queued follow-up): " + val)
				if m.client != nil && m.sessionID != "" {
					_ = m.client.SendPromptWithMode(context.Background(), m.sessionID, val, "follow_up")
				}
			}
			return m, nil
		case "enter":
				decisions := []string{"allow_once", "allow_session", "deny"}
				m.resolvePerm(decisions[m.permPrompt.Selected])
			}
			return m, nil
		}

		// 2. Command palette navigation
		if m.showPalette {
			switch msg.String() {
			case "esc", "ctrl+p":
				m.showPalette = false
			case "up", "k":
				if m.paletteIdx > 0 {
					m.paletteIdx--
				}
			case "down", "j":
				if m.paletteIdx < len(m.paletteItems)-1 {
					m.paletteIdx++
				}
			case "alt+up":
			if m.client != nil && m.sessionID != "" {
				if popped, ok, err := m.client.PopQueue(context.Background(), m.sessionID); err == nil && ok {
					m.input.SetValue(popped)
					m.AppendChatLine("[system] popped queued message into editor")
				}
			}
			return m, nil
		case "alt+enter":
			val := strings.TrimSpace(m.input.Value())
			m.input.SetValue("")
			if val != "" {
				m.AppendChatLine("You (queued follow-up): " + val)
				if m.client != nil && m.sessionID != "" {
					_ = m.client.SendPromptWithMode(context.Background(), m.sessionID, val, "follow_up")
				}
			}
			return m, nil
		case "enter":
				m.executePaletteItem(m.paletteItems[m.paletteIdx])
				m.showPalette = false
			}
			return m, nil
		}

		// 2b. Session tree DAG modal navigation
		if m.showTree {
			switch msg.String() {
			case "esc":
				m.showTree = false
			case "up", "k":
				if m.treeIdx > 0 {
					m.treeIdx--
				}
			case "down", "j":
				if m.treeIdx < len(m.treeNodes)-1 {
					m.treeIdx++
				}
			case "alt+up":
			if m.client != nil && m.sessionID != "" {
				if popped, ok, err := m.client.PopQueue(context.Background(), m.sessionID); err == nil && ok {
					m.input.SetValue(popped)
					m.AppendChatLine("[system] popped queued message into editor")
				}
			}
			return m, nil
		case "alt+enter":
			val := strings.TrimSpace(m.input.Value())
			m.input.SetValue("")
			if val != "" {
				m.AppendChatLine("You (queued follow-up): " + val)
				if m.client != nil && m.sessionID != "" {
					_ = m.client.SendPromptWithMode(context.Background(), m.sessionID, val, "follow_up")
				}
			}
			return m, nil
		case "enter":
				if m.treeIdx >= 0 && m.treeIdx < len(m.treeNodes) && m.client != nil {
					node := m.treeNodes[m.treeIdx]
					_ = m.client.SwitchBranch(context.Background(), m.sessionID, node.ID, "")
					m.AppendChatLine("[system] switched branch to " + node.ID)
				}
				m.showTree = false
			case "f":
				if m.treeIdx >= 0 && m.treeIdx < len(m.treeNodes) && m.client != nil {
					node := m.treeNodes[m.treeIdx]
					if newID, err := m.client.ForkSession(context.Background(), m.sessionID, node.ID); err == nil {
						m.AppendChatLine("[system] forked into session " + newID)
					}
				}
				m.showTree = false
			}
			return m, nil
		}

		// 3. Global shortcuts
		switch msg.String() {
		case "ctrl+c":
			if m.client != nil && m.sessionID != "" {
				_ = m.client.CancelSession(context.Background(), m.sessionID)
			}
			return m, tea.Quit
		case "ctrl+p":
			m.showPalette = true
			m.paletteIdx = 0
			return m, nil
		case "ctrl+v":
			att, err := media.ReadClipboardImage(context.Background())
			if err == nil && att != nil {
				raw, derr := base64.StdEncoding.DecodeString(att.DataBase64)
				if derr == nil {
					p := filepath.Join(os.TempDir(), fmt.Sprintf("loki-clip-%d.png", time.Now().UnixNano()))
					if os.WriteFile(p, raw, 0o600) == nil {
						cur := m.input.Value()
						if cur != "" && !strings.HasSuffix(cur, " ") {
							cur += " "
						}
						m.input.SetValue(cur + "@" + p + " ")
						m.AppendChatLine("[system] attached clipboard image: " + p)
						return m, nil
					}
				}
			}
			m.AppendChatLine("[system] no image in clipboard")
			return m, nil
		case "shift+tab":
			levels := []string{"off", "low", "medium", "high"}
			next := "low"
			for i, l := range levels {
				if l == m.thinkingLevel {
					next = levels[(i+1)%len(levels)]
					break
				}
			}
			m.thinkingLevel = next
			if m.client != nil && m.sessionID != "" {
				_ = m.client.SetThinkingLevel(context.Background(), m.sessionID, next)
			}
			m.AppendChatLine("[system] thinking level -> " + next)
			return m, nil
		case "tab":
			if m.focus == paneChat {
				m.focus = paneTools
			} else {
				m.focus = paneChat
			}
			return m, nil
		case "pgup", "pgdown", "up", "down":
			if m.focus == paneChat {
				var cmd tea.Cmd
				m.chatVP, cmd = m.chatVP.Update(msg)
				cmds = append(cmds, cmd)
			} else {
				var cmd tea.Cmd
				m.toolsVP, cmd = m.toolsVP.Update(msg)
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		case "alt+up":
			if m.client != nil && m.sessionID != "" {
				if popped, ok, err := m.client.PopQueue(context.Background(), m.sessionID); err == nil && ok {
					m.input.SetValue(popped)
					m.AppendChatLine("[system] popped queued message into editor")
				}
			}
			return m, nil
		case "alt+enter":
			val := strings.TrimSpace(m.input.Value())
			m.input.SetValue("")
			if val != "" {
				m.AppendChatLine("You (queued follow-up): " + val)
				if m.client != nil && m.sessionID != "" {
					_ = m.client.SendPromptWithMode(context.Background(), m.sessionID, val, "follow_up")
				}
			}
			return m, nil
		case "enter":
			val := strings.TrimSpace(m.input.Value())
			m.input.SetValue("")
			if val == "/" {
				m.showPalette = true
				m.paletteIdx = 0
				return m, nil
			}
			if val == "/tree" && m.client != nil && m.sessionID != "" {
				if tree, err := m.client.GetSessionTree(context.Background(), m.sessionID); err == nil {
					m.treeNodes = tree.Nodes
					m.treeIdx = 0
					m.showTree = true
				}
				return m, nil
			}
			if strings.HasPrefix(val, "/fork") && m.client != nil && m.sessionID != "" {
				nodeID := strings.TrimSpace(strings.TrimPrefix(val, "/fork"))
				if newID, err := m.client.ForkSession(context.Background(), m.sessionID, nodeID); err == nil {
					m.AppendChatLine("[system] forked into session " + newID)
				} else {
					m.AppendChatLine("[error] fork failed: " + err.Error())
				}
				return m, nil
			}
			if val == "/clone" && m.client != nil && m.sessionID != "" {
				if newID, err := m.client.ForkSession(context.Background(), m.sessionID, ""); err == nil {
					m.AppendChatLine("[system] cloned session -> " + newID)
				}
				return m, nil
			}
			if val == "/undo" && m.client != nil && m.sessionID != "" {
				if oid, err := m.client.UndoSession(context.Background(), m.sessionID); err == nil {
					m.AppendChatLine("[system] undone turn -> snapshot " + oid)
				} else {
					m.AppendChatLine("[error] undo failed: " + err.Error())
				}
				return m, nil
			}
			if val == "/redo" && m.client != nil && m.sessionID != "" {
				if oid, err := m.client.RedoSession(context.Background(), m.sessionID); err == nil {
					m.AppendChatLine("[system] redone turn -> snapshot " + oid)
				} else {
					m.AppendChatLine("[error] redo failed: " + err.Error())
				}
				return m, nil
			}
			if val == "/plan" || val == "/build" {
				mode := strings.TrimPrefix(val, "/")
				m.primaryMode = mode
				if m.client != nil && m.sessionID != "" {
					_ = m.client.SetPrimaryMode(context.Background(), m.sessionID, mode)
				}
				m.AppendChatLine("[system] mode -> " + strings.ToUpper(mode))
				return m, nil
			}
			if val == "/diff" && m.client != nil && m.sessionID != "" {
				if patch, err := m.client.DiffSession(context.Background(), m.sessionID); err == nil {
					m.SetDiffPreview(patch)
					m.focus = paneTools
				} else {
					m.AppendChatLine("[error] diff failed: " + err.Error())
				}
				return m, nil
			}
			if val != "" {
				wasBusy := m.isBusy
				m.isBusy = true
				m.AppendChatLine("You: " + val)
				if m.client != nil && m.sessionID != "" {
					mode := ""
					if wasBusy {
						mode = "steer"
					}
					_ = m.client.SendPromptWithMode(context.Background(), m.sessionID, val, mode)
				}
			}
			return m, nil
		}
	}

	var tiCmd tea.Cmd
	m.input, tiCmd = m.input.Update(msg)
	cmds = append(cmds, tiCmd)
	return m, tea.Batch(cmds...)
}

func (m *Model) resizeViewports() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	bodyHeight := m.height - 5
	if bodyHeight < 5 {
		bodyHeight = 5
	}
	leftW := int(float64(m.width)*0.6) - 4
	rightW := m.width - leftW - 8
	if leftW < 20 {
		leftW = 20
	}
	if rightW < 20 {
		rightW = 20
	}
	m.chatVP.Width = leftW
	m.chatVP.Height = bodyHeight
	m.toolsVP.Width = rightW
	m.toolsVP.Height = bodyHeight
	m.input.Width = m.width - 4
}

func (m *Model) AppendChatLine(line string) {
	m.chatLines = append(m.chatLines, line)
	m.chatVP.SetContent(strings.Join(m.chatLines, "\n"))
	m.chatVP.GotoBottom()
}

// SetChatLines replaces the conversation buffer (used for virtual-scroll tests with 50k+ lines).
func (m *Model) SetChatLines(lines []string) {
	m.chatLines = lines
	m.chatVP.SetContent(strings.Join(lines, "\n"))
}

func (m *Model) AppendToolLine(line string) {
	m.toolLines = append(m.toolLines, line)
	m.refreshToolsPane()
}

func (m *Model) SetDiffPreview(patch string) {
	m.diffText = RenderDiff(patch)
	m.refreshToolsPane()
}

func (m *Model) refreshToolsPane() {
	content := strings.Join(m.toolLines, "\n")
	if m.diffText != "" {
		if content != "" {
			content += "\n\n"
		}
		content += "=== Diff Preview ===\n" + m.diffText
	}
	m.toolsVP.SetContent(content)
	m.toolsVP.GotoBottom()
}

func (m *Model) handleDaemonEvent(env *protocol.MessageEnvelope) {
	if env == nil {
		return
	}
	var payload map[string]any
	if len(env.Params) > 0 {
		_ = json.Unmarshal(env.Params, &payload)
	}

	switch env.Method {
	case "thinking.delta":
		if d, ok := payload["delta"].(string); ok {
			if len(m.chatLines) == 0 || !strings.HasPrefix(m.chatLines[len(m.chatLines)-1], "[thinking] ") {
				m.chatLines = append(m.chatLines, "[thinking] "+d)
			} else {
				m.chatLines[len(m.chatLines)-1] += d
			}
			m.chatVP.SetContent(strings.Join(m.chatLines, "\n"))
			m.chatVP.GotoBottom()
		}
	case "usage.updated":
		inTok, _ := payload["input_tokens"].(float64)
		outTok, _ := payload["output_tokens"].(float64)
		cost, _ := payload["cost_usd"].(float64)
		m.totalTokens += int(inTok) + int(outTok)
		m.totalCostUSD += cost
	case "message.delta":
		if d, ok := payload["delta"].(string); ok {
			if len(m.chatLines) == 0 || strings.HasPrefix(m.chatLines[len(m.chatLines)-1], "You: ") || strings.HasPrefix(m.chatLines[len(m.chatLines)-1], "[") {
				m.chatLines = append(m.chatLines, "Loki: "+d)
			} else {
				m.chatLines[len(m.chatLines)-1] += d
			}
			m.chatVP.SetContent(strings.Join(m.chatLines, "\n"))
			m.chatVP.GotoBottom()
		}
	case "tool.started":
		name, _ := payload["tool"].(string)
		m.AppendToolLine(fmt.Sprintf("[running] %s", name))
	case "tool.output":
		out, _ := payload["output"].(string)
		if out != "" {
			m.AppendToolLine(out)
		}
	case "tool.completed":
		name, _ := payload["tool"].(string)
		m.AppendToolLine(fmt.Sprintf("[done] %s", name))
	case "tool.error":
		name, _ := payload["tool"].(string)
		errMsg, _ := payload["error"].(string)
		m.AppendToolLine(fmt.Sprintf("[error] %s: %s", name, errMsg))
	case "graph.node_started":
		node, _ := payload["node"].(string)
		m.AppendToolLine("[graph] -> node " + node)
	case "graph.node_finished":
		node, _ := payload["node"].(string)
		m.AppendToolLine("[graph] <- done " + node)
	case "runtime.interrupt":
		q, _ := payload["question"].(string)
		m.AppendChatLine("[interrupt] " + q)
		intrID, _ := payload["interrupt_id"].(string)
		m.permPrompt = &PermissionPrompt{
			RequestID: intrID,
			ToolName:  "langgraph.interrupt",
			Command:   q,
			Reason:    "Graph execution paused for human input",
		}
	case "queue.updated":
		sc, _ := payload["steer_count"].(float64)
		fc, _ := payload["follow_up_count"].(float64)
		m.steerCount = int(sc)
		m.followUpCount = int(fc)
	case "session.failed":
		m.isBusy = false
		errMsg, _ := payload["error"].(string)
		m.AppendChatLine("[error] " + errMsg)
	case "session.finished":
		m.isBusy = false
		m.AppendChatLine("")
	case "permission.requested":
		reqID, _ := payload["request_id"].(string)
		toolName, _ := payload["tool_name"].(string)
		cmd, _ := payload["command"].(string)
		reason, _ := payload["reason"].(string)
		m.permPrompt = &PermissionPrompt{
			RequestID: reqID,
			ToolName:  toolName,
			Command:   cmd,
			Reason:    reason,
		}
	}
}

func (m *Model) resolvePerm(decision string) {
	if m.permPrompt == nil {
		return
	}
	reqID := m.permPrompt.RequestID
	m.permPrompt = nil
	if m.OnPerm != nil {
		m.OnPerm(reqID, decision)
	}
	m.AppendToolLine(fmt.Sprintf("[permission] %s -> %s", reqID, decision))
}

func (m *Model) executePaletteItem(item PaletteItem) {
	switch item.Action {
	case "inspect_tools":
		m.focus = paneTools
	case "select_model":
		m.modelName = item.Value
		m.AppendChatLine("[system] switched model to " + item.Value)
	case "compact":
		if m.client != nil && m.sessionID != "" {
			_ = m.client.CompactSession(context.Background(), m.sessionID, "")
		}
		m.AppendChatLine("[system] compaction requested")
	case "switch_session":
		m.AppendChatLine("[system] use `loki attach <id>` or select session")
	}
}

func (m Model) View() string {
	chatStyle := paneBorder
	toolsStyle := paneBorder
	if m.focus == paneChat {
		chatStyle = activePaneBorder
	} else {
		toolsStyle = activePaneBorder
	}

	leftPane := chatStyle.Render(titleStyle.Render("Conversation") + "\n" + m.chatVP.View())
	rightPane := toolsStyle.Render(titleStyle.Render("Tools & Diffs") + "\n" + m.toolsVP.View())
	split := lipgloss.JoinHorizontal(lipgloss.Top, leftPane, rightPane)

	if m.permPrompt != nil {
		btns := []string{"Allow once", "Allow for session", "Deny"}
		var renderedBtns []string
		for i, b := range btns {
			if i == m.permPrompt.Selected {
				renderedBtns = append(renderedBtns, selectedBtnStyle.Render("["+b+"]"))
			} else {
				renderedBtns = append(renderedBtns, normalBtnStyle.Render("["+b+"]"))
			}
		}
		modal := modalStyle.Render(fmt.Sprintf(
			"Permission Required: %s\nCommand: %s\nReason: %s\n\n%s",
			m.permPrompt.ToolName, m.permPrompt.Command, m.permPrompt.Reason,
			strings.Join(renderedBtns, "  "),
		))
		split = lipgloss.JoinVertical(lipgloss.Left, split, modal)
	} else if m.showTree {
		var rows []string
		rows = append(rows, titleStyle.Render("Session Tree (Enter: switch branch, f: fork, Esc: close)"))
		for i, n := range m.treeNodes {
			cursor := "  "
			if i == m.treeIdx {
				cursor = "> "
			}
			marker := "o"
			if n.IsActive {
				marker = "*"
			}
			rows = append(rows, fmt.Sprintf("%s%s%s %s (%s): %s", cursor, strings.Repeat("  ", n.Depth), marker, n.ID, n.Role, n.Preview))
		}
		split = lipgloss.JoinVertical(lipgloss.Left, split, modalStyle.Render(strings.Join(rows, "\n")))
	} else if m.showPalette {
		var rows []string
		rows = append(rows, titleStyle.Render("Command Palette (Esc to close)"))
		for i, it := range m.paletteItems {
			prefix := "  "
			if i == m.paletteIdx {
				prefix = "> "
			}
			rows = append(rows, fmt.Sprintf("%s%s — %s", prefix, it.Label, it.Description))
		}
		split = lipgloss.JoinVertical(lipgloss.Left, split, modalStyle.Render(strings.Join(rows, "\n")))
	}

	status := statusBarStyle.Render(fmt.Sprintf(" session=%s | mode=%s | model=%s | think=%s | tok=%d | $%.4f | q=%d/%d | scroll=%.0f%% ",
		m.sessionID, strings.ToUpper(m.primaryMode), m.modelName, m.thinkingLevel, m.totalTokens, m.totalCostUSD, m.steerCount, m.followUpCount, m.chatVP.ScrollPercent()*100))

	return lipgloss.JoinVertical(lipgloss.Left, split, m.input.View(), status)
}
