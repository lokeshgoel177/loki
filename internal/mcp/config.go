package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// ServerConfig defines a single MCP server entry in mcp.json.
type ServerConfig struct {
	Transport   string            `json:"transport,omitempty"` // "stdio" (default), "sse", or "http" (Streamable HTTP)
	Command     string            `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	URL         string            `json:"url,omitempty"`
	BearerToken string            `json:"bearer_token,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
}

// Config mirrors ~/.config/loki/mcp.json.
type Config struct {
	MCPServers map[string]ServerConfig `json:"mcpServers"`
}

// DefaultConfigPath returns ~/.config/loki/mcp.json (or %APPDATA%\Loki\mcp.json).
func DefaultConfigPath(configDir string) string {
	return filepath.Join(configDir, "mcp.json")
}

// LoadConfig reads and parses an mcp.json file. Returns an empty Config if the
// file does not exist.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Config{MCPServers: make(map[string]ServerConfig)}, nil
		}
		return nil, fmt.Errorf("mcp: read config %q: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("mcp: parse config %q: %w", path, err)
	}
	if cfg.MCPServers == nil {
		cfg.MCPServers = make(map[string]ServerConfig)
	}
	return &cfg, nil
}

// SaveConfig writes cfg atomically back to path (mode 0600).
func SaveConfig(path string, cfg *Config) error {
	if cfg == nil {
		cfg = &Config{MCPServers: make(map[string]ServerConfig)}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
