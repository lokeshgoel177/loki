package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lokeshgoel177/loki/internal/skills"
)

// LoadSkillTool implements progressive-disclosure loading of SKILL.md instructions.
type LoadSkillTool struct {
	byName map[string]skills.Skill
}

// NewLoadSkillTool constructs a LoadSkillTool indexed over discovered skills.
func NewLoadSkillTool(list []skills.Skill) *LoadSkillTool {
	m := make(map[string]skills.Skill, len(list))
	for _, s := range list {
		m[strings.ToLower(s.Name)] = s
	}
	return &LoadSkillTool{byName: m}
}

func (t *LoadSkillTool) Name() string { return "load_skill" }
func (t *LoadSkillTool) Description() string {
	return "Load full instructions and bundled scripts/references for a named skill from <available_skills>."
}
func (t *LoadSkillTool) IsSafe() bool { return true }
func (t *LoadSkillTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"name": {"type": "string", "description": "Skill name to load"}
		},
		"required": ["name"]
	}`)
}

func (t *LoadSkillTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("load_skill: invalid input: %w", err)
	}
	sk, ok := t.byName[strings.ToLower(strings.TrimSpace(in.Name))]
	if !ok {
		return "", fmt.Errorf("load_skill: unknown skill %q", in.Name)
	}
	return skills.LoadFull(sk)
}
