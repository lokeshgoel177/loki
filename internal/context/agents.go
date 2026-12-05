package context

import (
	"os"
	"path/filepath"
	"strings"
)

var agentFilenames = []string{"AGENTS.md", "Agents.md", "agents.md"}

// LoadAgentsMD discovers and concatenates AGENTS.md files following the hierarchy:
// 1. ~/.config/loki/AGENTS.md
// 2. <repo>/AGENTS.md
// 3. <repo>/.loki/AGENTS.md
// 4. <cwd>/AGENTS.md
// Duplicate resolved paths are loaded only once.
func LoadAgentsMD(cwd, repoRoot, configDir string) (string, []string, error) {
	var searchDirs []string

	if configDir != "" {
		searchDirs = append(searchDirs, configDir)
	} else if home, err := os.UserHomeDir(); err == nil {
		searchDirs = append(searchDirs, filepath.Join(home, ".config", "loki"))
	}

	if repoRoot != "" {
		searchDirs = append(searchDirs, repoRoot, filepath.Join(repoRoot, ".loki"))
	}
	if cwd != "" {
		searchDirs = append(searchDirs, cwd)
	}

	seen := make(map[string]struct{})
	var loadedPaths []string
	var sections []string

	for _, dir := range searchDirs {
		absDir, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		for _, name := range agentFilenames {
			candidate := filepath.Join(absDir, name)
			clean := filepath.Clean(candidate)
			if _, ok := seen[clean]; ok {
				break
			}
			data, err := os.ReadFile(clean)
			if err != nil {
				continue
			}
			seen[clean] = struct{}{}
			trimmed := strings.TrimSpace(string(data))
			if trimmed != "" {
				loadedPaths = append(loadedPaths, clean)
				sections = append(sections, trimmed)
			}
			break
		}
	}

	return strings.Join(sections, "\n\n---\n\n"), loadedPaths, nil
}
