package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Skill describes a discovered progressive-disclosure SKILL.md bundle.
type Skill struct {
	Name                   string   `json:"name"`
	Description            string   `json:"description"`
	AllowedTools           []string `json:"allowed_tools,omitempty"`
	DisableModelInvocation bool     `json:"disable_model_invocation,omitempty"`
	Dir                    string   `json:"dir"`
	Path                   string   `json:"path"`
	Body                   string   `json:"-"` // loaded lazily on demand
}

// Discover scans standard user and workspace skill directories cleanly without
// pre-loading heavy skill bodies until explicitly requested.
func Discover(workDir, repoRoot, configDir string) []Skill {
	var bases []string
	home, _ := os.UserHomeDir()
	if configDir != "" {
		bases = append(bases, filepath.Join(configDir, "skills"))
	} else if home != "" {
		bases = append(bases, filepath.Join(home, ".config", "loki", "skills"))
	}
	if home != "" {
		bases = append(bases,
			filepath.Join(home, ".agents", "skills"),
			filepath.Join(home, ".claude", "skills"),
		)
	}
	if repoRoot != "" {
		bases = append(bases,
			filepath.Join(repoRoot, ".loki", "skills"),
			filepath.Join(repoRoot, ".agents", "skills"),
			filepath.Join(repoRoot, ".claude", "skills"),
		)
	}
	if workDir != "" && workDir != repoRoot {
		bases = append(bases,
			filepath.Join(workDir, ".loki", "skills"),
			filepath.Join(workDir, ".agents", "skills"),
		)
	}

	byName := make(map[string]Skill)
	for _, base := range bases {
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			skillFile := filepath.Join(base, ent.Name(), "SKILL.md")
			raw, err := os.ReadFile(skillFile)
			if err != nil {
				continue
			}
			meta, _ := ParseFrontmatter(string(raw))
			name := meta["name"]
			if name == "" {
				name = ent.Name()
			}
			var allowed []string
			if rawAllowed := meta["allowed-tools"]; rawAllowed != "" {
				for _, part := range strings.Split(rawAllowed, ",") {
					if p := strings.TrimSpace(part); p != "" {
						allowed = append(allowed, p)
					}
				}
			}
			byName[name] = Skill{
				Name:                   name,
				Description:            meta["description"],
				AllowedTools:           allowed,
				DisableModelInvocation: strings.EqualFold(meta["disable-model-invocation"], "true"),
				Dir:                    filepath.Join(base, ent.Name()),
				Path:                   skillFile,
			}
		}
	}

	out := make([]Skill, 0, len(byName))
	for _, s := range byName {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// LoadFull reads the complete SKILL.md markdown body for a discovered skill.
func LoadFull(skill Skill) (string, error) {
	raw, err := os.ReadFile(skill.Path)
	if err != nil {
		return "", err
	}
	_, body := ParseFrontmatter(string(raw))
	return fmt.Sprintf("Skill directory: %s\n\n%s", skill.Dir, strings.TrimSpace(body)), nil
}

// FormatAvailablePrompt emits compact progressive-disclosure XML metadata (~100 bytes/skill)
// suitable for the cached static system prompt prefix.
func FormatAvailablePrompt(skills []Skill) string {
	var visible []Skill
	for _, s := range skills {
		if !s.DisableModelInvocation {
			visible = append(visible, s)
		}
	}
	if len(visible) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<available_skills>\n")
	for _, s := range visible {
		b.WriteString(fmt.Sprintf("  <skill name=%q path=%q>%s</skill>\n", s.Name, s.Path, s.Description))
	}
	b.WriteString("</available_skills>")
	return b.String()
}

// ParseFrontmatter extracts simple YAML-like key:value header fields delimited by --- lines.
func ParseFrontmatter(raw string) (map[string]string, string) {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	meta := make(map[string]string)
	if !strings.HasPrefix(norm, "---\n") {
		return meta, norm
	}
	rest := norm[len("---\n"):]
	idx := strings.Index(rest, "\n---\n")
	if idx < 0 {
		return meta, norm
	}
	header := rest[:idx]
	body := rest[idx+len("\n---\n"):]
	for _, line := range strings.Split(header, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		colon := strings.Index(line, ":")
		if colon <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(line[:colon]))
		v := strings.Trim(strings.TrimSpace(line[colon+1:]), `"'`)
		meta[k] = v
	}
	return meta, body
}
