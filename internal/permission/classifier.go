package permission

import (
	"encoding/json"
	"strings"
)

// PolicyMode defines how aggressively Loki prompts for tool approval.
type PolicyMode string

const (
	PolicyStrict    PolicyMode = "strict"    // Always prompt for every tool
	PolicyWorkspace PolicyMode = "workspace" // Auto-allow read-only + safe workspace commands
	PolicyTrusted   PolicyMode = "trusted"   // Auto-allow all tools
)

// DangerLevel classifies the risk of a tool invocation.
type DangerLevel string

const (
	DangerSafe            DangerLevel = "safe"
	DangerWorkspaceModify DangerLevel = "workspace_modify"
	DangerShell           DangerLevel = "shell"
	DangerHighRisk        DangerLevel = "high_risk"
)

// Classification holds the risk assessment and human-readable justification.
type Classification struct {
	Level       DangerLevel
	RequiresAsk bool
	Command     string
	Reason      string
}

var safeTools = map[string]bool{
	"read_file": true,
	"glob":      true,
	"grep":      true,
	"list_dir":  true,
}

var workspaceModifyTools = map[string]bool{
	"edit_file":  true,
	"write_file": true,
}

var safeBashPrefixes = []string{
	"go test",
	"go vet",
	"go build",
	"npm test",
	"pnpm test",
	"pytest",
	"cargo test",
	"git status",
	"git diff",
	"git log",
	"ls",
	"dir",
	"pwd",
	"echo ",
}

var highRiskBashTokens = []string{
	"rm ",
	"rm\t",
	"rmdir",
	"del ",
	"git reset",
	"git push --force",
	"git push -f",
	"npm publish",
	"sudo ",
	"chmod ",
	"chown ",
	"mkfs",
	"dd ",
}

// Classify evaluates a tool call under the active PolicyMode.
func Classify(mode PolicyMode, toolName string, inputJSON json.RawMessage) Classification {
	if mode == "" {
		mode = PolicyWorkspace
	}

	if mode == PolicyTrusted {
		return Classification{
			Level:       DangerSafe,
			RequiresAsk: false,
			Reason:      "trusted policy auto-approves all tools",
		}
	}

	if safeTools[toolName] {
		return Classification{
			Level:       DangerSafe,
			RequiresAsk: mode == PolicyStrict,
			Reason:      "read-only retrieval tool",
		}
	}

	if workspaceModifyTools[toolName] {
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(inputJSON, &p)
		return Classification{
			Level:       DangerWorkspaceModify,
			RequiresAsk: true,
			Command:     p.Path,
			Reason:      "modifies workspace file: " + p.Path,
		}
	}

	if toolName == "bash" {
		var p struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(inputJSON, &p)
		cmdLower := strings.ToLower(strings.TrimSpace(p.Command))

		for _, tok := range highRiskBashTokens {
			if strings.Contains(cmdLower, tok) {
				return Classification{
					Level:       DangerHighRisk,
					RequiresAsk: true,
					Command:     p.Command,
					Reason:      "high-risk shell command detected",
				}
			}
		}

		if mode == PolicyWorkspace {
			for _, prefix := range safeBashPrefixes {
				if strings.HasPrefix(cmdLower, prefix) || cmdLower == strings.TrimSpace(prefix) {
					return Classification{
						Level:       DangerSafe,
						RequiresAsk: false,
						Command:     p.Command,
						Reason:      "safe workspace test/inspection command",
					}
				}
			}
		}

		return Classification{
			Level:       DangerShell,
			RequiresAsk: true,
			Command:     p.Command,
			Reason:      "shell command requires approval",
		}
	}

	return Classification{
		Level:       DangerShell,
		RequiresAsk: true,
		Reason:      "external or mutating tool requires approval",
	}
}
