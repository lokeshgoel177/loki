package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Theme defines foreground/background ANSI/hex colors for TUI panels.
type Theme struct {
	Name         string `json:"name"`
	Border       string `json:"border"`
	ActiveBorder string `json:"active_border"`
	TitleFG      string `json:"title_fg"`
	TitleBG      string `json:"title_bg"`
	StatusFG     string `json:"status_fg"`
	StatusBG     string `json:"status_bg"`
	Accent       string `json:"accent"`
}

var builtinThemes = map[string]Theme{
	"default":     {Name: "default", Border: "62", ActiveBorder: "205", TitleFG: "229", TitleBG: "57", StatusFG: "252", StatusBG: "236", Accent: "214"},
	"tokyo-night": {Name: "tokyo-night", Border: "#3b4261", ActiveBorder: "#7aa2f7", TitleFG: "#c0caf5", TitleBG: "#1a1b26", StatusFG: "#a9b1d6", StatusBG: "#16161e", Accent: "#bb9af7"},
	"catppuccin":  {Name: "catppuccin", Border: "#45475a", ActiveBorder: "#cba6f7", TitleFG: "#1e1e2e", TitleBG: "#89b4fa", StatusFG: "#cdd6f4", StatusBG: "#181825", Accent: "#f5c2e7"},
	"gruvbox":     {Name: "gruvbox", Border: "#504945", ActiveBorder: "#fe8019", TitleFG: "#fbf1c7", TitleBG: "#3c3836", StatusFG: "#ebdbb2", StatusBG: "#282828", Accent: "#fabd2f"},
	"dracula":     {Name: "dracula", Border: "#6272a4", ActiveBorder: "#ff79c6", TitleFG: "#f8f8f2", TitleBG: "#44475a", StatusFG: "#f8f8f2", StatusBG: "#282a36", Accent: "#bd93f9"},
	"nord":        {Name: "nord", Border: "#4c566a", ActiveBorder: "#88c0d0", TitleFG: "#eceff4", TitleBG: "#3b4252", StatusFG: "#d8dee9", StatusBG: "#2e3440", Accent: "#81a1c1"},
	"one-dark":    {Name: "one-dark", Border: "#3e4451", ActiveBorder: "#61afef", TitleFG: "#abb2bf", TitleBG: "#282c34", StatusFG: "#abb2bf", StatusBG: "#21252b", Accent: "#c678dd"},
	"solarized":   {Name: "solarized", Border: "#586e75", ActiveBorder: "#268bd2", TitleFG: "#fdf6e3", TitleBG: "#073642", StatusFG: "#93a1a1", StatusBG: "#002b36", Accent: "#b58900"},
}

// LoadThemes returns built-in themes merged with any custom JSON themes in <configDir>/themes/*.json.
func LoadThemes(configDir string) map[string]Theme {
	out := make(map[string]Theme, len(builtinThemes))
	for k, v := range builtinThemes {
		out[k] = v
	}
	if configDir != "" {
		dir := filepath.Join(configDir, "themes")
		if entries, err := os.ReadDir(dir); err == nil {
			for _, ent := range entries {
				if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".json") {
					continue
				}
				if raw, err := os.ReadFile(filepath.Join(dir, ent.Name())); err == nil {
					var t Theme
					if json.Unmarshal(raw, &t) == nil {
						if t.Name == "" {
							t.Name = strings.TrimSuffix(ent.Name(), ".json")
						}
						out[strings.ToLower(t.Name)] = t
					}
				}
			}
		}
	}
	return out
}

// ApplyTheme applies Theme colors cleanly to active Lipgloss styles.
func ApplyTheme(t Theme) {
	if t.Border != "" {
		paneBorder = paneBorder.BorderForeground(lipgloss.Color(t.Border))
	}
	if t.ActiveBorder != "" {
		activePaneBorder = activePaneBorder.BorderForeground(lipgloss.Color(t.ActiveBorder))
	}
	if t.TitleFG != "" && t.TitleBG != "" {
		titleStyle = titleStyle.Foreground(lipgloss.Color(t.TitleFG)).Background(lipgloss.Color(t.TitleBG))
	}
	if t.StatusFG != "" && t.StatusBG != "" {
		statusBarStyle = statusBarStyle.Foreground(lipgloss.Color(t.StatusFG)).Background(lipgloss.Color(t.StatusBG))
	}
	if t.Accent != "" {
		modalStyle = modalStyle.BorderForeground(lipgloss.Color(t.Accent))
		selectedBtnStyle = selectedBtnStyle.Background(lipgloss.Color(t.Accent))
	}
}

// ListThemeNames returns sorted available theme names.
func ListThemeNames(themes map[string]Theme) []string {
	names := make([]string, 0, len(themes))
	for k := range themes {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// Keybindings holds customizable TUI keyboard shortcuts.
type Keybindings struct {
	Palette        string `json:"palette"`
	TogglePane     string `json:"toggle_pane"`
	ThinkingCycle  string `json:"thinking_cycle"`
	ToggleFold     string `json:"toggle_fold"`
	ToggleVim      string `json:"toggle_vim"`
	ClipboardPaste string `json:"clipboard_paste"`
	ExternalEditor string `json:"external_editor"`
	FollowUp       string `json:"follow_up"`
	PopQueue       string `json:"pop_queue"`
	Abort          string `json:"abort"`
}

// DefaultKeybindings returns Pi & OpenCode compatible defaults.
func DefaultKeybindings() Keybindings {
	return Keybindings{
		Palette:        "ctrl+p",
		TogglePane:     "tab",
		ThinkingCycle:  "shift+tab",
		ToggleFold:     "ctrl+o",
		ToggleVim:      "ctrl+g",
		ClipboardPaste: "ctrl+v",
		ExternalEditor: "ctrl+e",
		FollowUp:       "alt+enter",
		PopQueue:       "alt+up",
		Abort:          "ctrl+c",
	}
}

// LoadKeybindings loads user overrides from <configDir>/keybindings.json.
func LoadKeybindings(configDir string) Keybindings {
	kb := DefaultKeybindings()
	if configDir != "" {
		if raw, err := os.ReadFile(filepath.Join(configDir, "keybindings.json")); err == nil {
			_ = json.Unmarshal(raw, &kb)
		}
	}
	return kb
}
