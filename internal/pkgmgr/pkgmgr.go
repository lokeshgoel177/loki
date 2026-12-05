package pkgmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// PackageManifest describes installed skills, agents, commands, Lua plugins, themes, or LangGraph templates.
type PackageManifest struct {
	Name        string    `json:"name"`
	Source      string    `json:"source"`
	InstallPath string    `json:"install_path"`
	Scope       string    `json:"scope"` // "user" or "project"
	Skills      []string  `json:"skills,omitempty"`
	Agents      []string  `json:"agents,omitempty"`
	Commands    []string  `json:"commands,omitempty"`
	LuaPlugins  []string  `json:"lua_plugins,omitempty"`
	Themes      []string  `json:"themes,omitempty"`
	HasLangGraph bool     `json:"has_langgraph,omitempty"`
	InstalledAt time.Time `json:"installed_at"`
}

// RegistryFile mirrors .loki/packages.json (or ~/.config/loki/packages.json).
type RegistryFile struct {
	Packages map[string]PackageManifest `json:"packages"`
}

// Manager manages shareable extension bundles (`loki pkg` / `loki install`).
type Manager struct {
	manifestPath string
	packagesDir  string
	scope        string
}

// NewManager creates a package manager rooted under baseDir (configDir for user scope, <repo>/.loki for project scope).
func NewManager(baseDir, scope string) *Manager {
	if scope == "" {
		scope = "user"
	}
	return &Manager{
		manifestPath: filepath.Join(baseDir, "packages.json"),
		packagesDir:  filepath.Join(baseDir, "packages"),
		scope:        scope,
	}
}

func (m *Manager) load() (*RegistryFile, error) {
	raw, err := os.ReadFile(m.manifestPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &RegistryFile{Packages: make(map[string]PackageManifest)}, nil
		}
		return nil, err
	}
	var rf RegistryFile
	if err := json.Unmarshal(raw, &rf); err != nil {
		return nil, err
	}
	if rf.Packages == nil {
		rf.Packages = make(map[string]PackageManifest)
	}
	return &rf, nil
}

func (m *Manager) save(rf *RegistryFile) error {
	if err := os.MkdirAll(filepath.Dir(m.manifestPath), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rf, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.manifestPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, m.manifestPath)
}

// Install installs a bundle from a local directory or Git URL and indexes its exported capabilities.
func (m *Manager) Install(ctx context.Context, source string) (PackageManifest, error) {
	src := strings.TrimSpace(source)
	if src == "" {
		return PackageManifest{}, errors.New("pkgmgr: source is required")
	}
	name := derivePkgName(src)
	targetDir := filepath.Join(m.packagesDir, name)
	_ = os.RemoveAll(targetDir)
	if err := os.MkdirAll(m.packagesDir, 0o755); err != nil {
		return PackageManifest{}, err
	}

	if info, err := os.Stat(src); err == nil && info.IsDir() {
		if err := copyDir(src, targetDir); err != nil {
			return PackageManifest{}, err
		}
	} else {
		cmd := exec.CommandContext(ctx, "git", "clone", "--depth", "1", src, targetDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			return PackageManifest{}, fmt.Errorf("pkgmgr: git clone %q: %w (%s)", src, err, strings.TrimSpace(string(out)))
		}
	}

	pm := scanPackageCapabilities(name, src, targetDir, m.scope)
	rf, err := m.load()
	if err != nil {
		return PackageManifest{}, err
	}
	rf.Packages[name] = pm
	if err := m.save(rf); err != nil {
		return PackageManifest{}, err
	}
	return pm, nil
}

// List returns all installed packages sorted by name.
func (m *Manager) List() ([]PackageManifest, error) {
	rf, err := m.load()
	if err != nil {
		return nil, err
	}
	out := make([]PackageManifest, 0, len(rf.Packages))
	for _, p := range rf.Packages {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Remove uninstalls a named package and updates packages.json.
func (m *Manager) Remove(name string) (bool, error) {
	rf, err := m.load()
	if err != nil {
		return false, err
	}
	pm, ok := rf.Packages[name]
	if !ok {
		return false, nil
	}
	_ = os.RemoveAll(pm.InstallPath)
	delete(rf.Packages, name)
	return true, m.save(rf)
}

func scanPackageCapabilities(name, source, root, scope string) PackageManifest {
	pm := PackageManifest{
		Name:        name,
		Source:      source,
		InstallPath: root,
		Scope:       scope,
		InstalledAt: time.Now().UTC(),
	}
	if _, err := os.Stat(filepath.Join(root, "langgraph.json")); err == nil {
		pm.HasLangGraph = true
	}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		relSlash := filepath.ToSlash(rel)
		lower := strings.ToLower(relSlash)
		switch {
		case filepath.Base(p) == "SKILL.md":
			pm.Skills = append(pm.Skills, relSlash)
		case (strings.HasPrefix(lower, "agents/") || strings.Contains(lower, "/agents/")) && strings.HasSuffix(lower, ".md"):
			pm.Agents = append(pm.Agents, relSlash)
		case (strings.HasPrefix(lower, "commands/") || strings.Contains(lower, "/commands/")) && strings.HasSuffix(lower, ".md"):
			pm.Commands = append(pm.Commands, relSlash)
		case strings.HasSuffix(lower, ".lua"):
			pm.LuaPlugins = append(pm.LuaPlugins, relSlash)
		case (strings.HasPrefix(lower, "themes/") || strings.Contains(lower, "/themes/")) && strings.HasSuffix(lower, ".json"):
			pm.Themes = append(pm.Themes, relSlash)
		}
		return nil
	})
	return pm
}

func derivePkgName(src string) string {
	trimmed := strings.TrimRight(strings.TrimSuffix(src, ".git"), "/\\")
	base := filepath.Base(trimmed)
	if base == "" || base == "." {
		return "bundle"
	}
	return strings.ToLower(base)
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}
