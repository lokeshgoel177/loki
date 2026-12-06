package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lokeshgoel177/loki/internal/auth"
	"github.com/lokeshgoel177/loki/internal/client"
	"github.com/lokeshgoel177/loki/internal/config"
	"github.com/lokeshgoel177/loki/internal/llm"
	"github.com/lokeshgoel177/loki/internal/mcp"
	"github.com/lokeshgoel177/loki/internal/pkgmgr"
)

func main() {
	if err := config.LoadDotEnv(); err != nil {
		fmt.Fprintf(os.Stderr, "loki: warning: %v\n", err)
	}

	if err := newRootCmd().Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "loki: %v\n", err)
		os.Exit(1)
	}
}

func handleAuthCLI(configPath string, args []string) {
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "loki: failed to load config: %v\n", err)
		os.Exit(1)
	}
	v, err := auth.OpenVault(filepath.Join(cfg.ConfigDir, "auth.json"), "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "loki: failed to open auth vault: %v\n", err)
		os.Exit(1)
	}
	if len(args) == 0 || args[0] == "list" {
		for _, c := range v.List() {
			fmt.Printf("%s\t%s\t%s\tupdated=%s\n", c.Provider, c.Profile, c.Type, c.UpdatedAt.Format(time.RFC3339))
		}
		return
	}
	switch args[0] {
	case "status":
		for _, spec := range knownProviders {
			src := providerCredentialSource(v, spec)
			if src == "" {
				src = "not configured"
			}
			fmt.Printf("%-10s %s\n", spec.name, src)
		}
	case "login":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: loki auth login <provider> [api_key] [profile]")
			os.Exit(2)
		}
		provider := args[1]
		var apiKey string
		profile := "default"
		if len(args) >= 3 {
			apiKey = args[2]
			if len(args) >= 4 {
				profile = args[3]
			}
		} else {
			var rerr error
			apiKey, rerr = readMaskedSecret(fmt.Sprintf("Enter API key for %s (input hidden): ", provider))
			if rerr != nil {
				fmt.Fprintf(os.Stderr, "loki: failed to read API key: %v\n", rerr)
				os.Exit(1)
			}
			if apiKey == "" {
				fmt.Fprintln(os.Stderr, "loki: API key cannot be empty")
				os.Exit(2)
			}
		}
		if err := v.Set(auth.Credential{
			Provider: provider,
			Profile:  profile,
			Type:     auth.CredentialAPIKey,
			APIKey:   apiKey,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "loki: auth login failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("stored credentials for %s (%s)\n", provider, profile)
	case "logout":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: loki auth logout <provider> [profile]")
			os.Exit(2)
		}
		profile := "default"
		if len(args) >= 3 {
			profile = args[2]
		}
		ok, err := v.Delete(args[1], profile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "loki: auth logout failed: %v\n", err)
			os.Exit(1)
		}
		if !ok {
			fmt.Printf("no stored credentials for %s (%s)\n", args[1], profile)
			return
		}
		fmt.Printf("removed credentials for %s (%s)\n", args[1], profile)
	default:
		fmt.Fprintln(os.Stderr, "Usage: loki auth <login|list|status|logout>")
		os.Exit(2)
	}
}

func handleModelsCLI(configPath string, args []string) {
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "loki: failed to load config: %v\n", err)
		os.Exit(1)
	}
	reg := llm.NewDefaultModelRegistry()
	cachePath := filepath.Join(cfg.LokiDir, "models_cache.json")
	if data, rerr := os.ReadFile(cachePath); rerr == nil {
		_, _ = reg.ImportModelsDevJSON(data)
	}

	if len(args) > 0 && args[0] == "refresh" {
		src := "https://models.dev/api.json"
		if len(args) >= 2 {
			src = args[1]
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		n, err := reg.RefreshFromURL(ctx, src, cachePath, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "loki: models refresh failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("imported %d models into %s\n", n, cachePath)
		return
	}

	filter := ""
	if len(args) >= 2 && args[0] == "list" {
		filter = args[1]
	} else if len(args) == 1 && args[0] != "list" {
		filter = args[0]
	}
	for _, m := range reg.List(filter) {
		fmt.Printf("%s/%s\tctx=%d\tout=%d\tvision=%v\tthinking=%v\tcost=$%.2f/$%.2f\n",
			m.Provider, m.ID, m.ContextWindow, m.MaxOutputTokens,
			m.SupportsVision, m.SupportsThinking, m.InputCostPerMTok, m.OutputCostPerMTok)
	}
}

func handleMCPCLI(configPath string, args []string) {
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "loki: failed to load config: %v\n", err)
		os.Exit(1)
	}
	mcpPath := mcp.DefaultConfigPath(cfg.ConfigDir)
	mc, err := mcp.LoadConfig(mcpPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "loki: failed to load mcp config: %v\n", err)
		os.Exit(1)
	}
	if len(args) == 0 || args[0] == "list" {
		for name, sc := range mc.MCPServers {
			fmt.Printf("%s\ttransport=%s\tcmd=%s\turl=%s\n", name, sc.Transport, sc.Command, sc.URL)
		}
		return
	}
	switch args[0] {
	case "add":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "Usage: loki mcp add <name> <url-or-command> [args...]")
			os.Exit(2)
		}
		target := args[2]
		var entry mcp.ServerConfig
		if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
			entry = mcp.ServerConfig{Transport: "http", URL: target}
		} else {
			entry = mcp.ServerConfig{Transport: "stdio", Command: target, Args: args[3:]}
		}
		mc.MCPServers[args[1]] = entry
		if err := mcp.SaveConfig(mcpPath, mc); err != nil {
			fmt.Fprintf(os.Stderr, "loki: save mcp config failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("added MCP server %q to %s\n", args[1], mcpPath)
	case "remove":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: loki mcp remove <name>")
			os.Exit(2)
		}
		delete(mc.MCPServers, args[1])
		if err := mcp.SaveConfig(mcpPath, mc); err != nil {
			fmt.Fprintf(os.Stderr, "loki: save mcp config failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("removed MCP server %q\n", args[1])
	default:
		fmt.Fprintln(os.Stderr, "Usage: loki mcp <list|add|remove>")
		os.Exit(2)
	}
}

type daemonACPBackend struct {
	c *client.Client
}

func (b *daemonACPBackend) NewSession(ctx context.Context, cwd string) (string, error) {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	return b.c.CreateSession(ctx, cwd, "")
}

func (b *daemonACPBackend) Prompt(ctx context.Context, sessionID, text string, emitUpdate func(string, any)) error {
	if err := b.c.ResumeSession(ctx, sessionID); err != nil {
		return err
	}
	if err := b.c.SendPrompt(ctx, sessionID, text); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case env, ok := <-b.c.Events():
			if !ok {
				return nil
			}
			var payload map[string]any
			if len(env.Params) > 0 {
				_ = json.Unmarshal(env.Params, &payload)
			}
			switch env.Method {
			case "message.delta":
				if d, ok := payload["delta"].(string); ok && d != "" {
					emitUpdate("session/update", map[string]any{
						"sessionId": sessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]string{"type": "text", "text": d},
						},
					})
				}
			case "session.finished":
				return nil
			case "session.failed":
				msg, _ := payload["error"].(string)
				return fmt.Errorf("%s", msg)
			}
		}
	}
}

func (b *daemonACPBackend) Cancel(ctx context.Context, sessionID string) error {
	return b.c.CancelSession(ctx, sessionID)
}

type daemonRPCDriver struct {
	c *client.Client
}

func (d *daemonRPCDriver) CreateSession(ctx context.Context, cwd string) (string, error) {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	return d.c.CreateSession(ctx, cwd, "")
}
func (d *daemonRPCDriver) Prompt(ctx context.Context, sessionID, text, mode string) error {
	return d.c.SendPromptWithMode(ctx, sessionID, text, mode)
}
func (d *daemonRPCDriver) Abort(ctx context.Context, sessionID string) error {
	return d.c.CancelSession(ctx, sessionID)
}
func (d *daemonRPCDriver) Compact(ctx context.Context, sessionID, focus string) error {
	return d.c.CompactSession(ctx, sessionID, focus)
}
func (d *daemonRPCDriver) SwitchBranch(ctx context.Context, sessionID, nodeID string) error {
	return d.c.SwitchBranch(ctx, sessionID, nodeID, "")
}
func (d *daemonRPCDriver) GetState(ctx context.Context, sessionID string) (any, error) {
	return d.c.AttachSession(ctx, sessionID, 0)
}

func handlePkgCLI(configPath string, args []string) {
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "loki: load config failed: %v\n", err)
		os.Exit(1)
	}
	baseDir := cfg.ConfigDir
	scope := "user"
	var filtered []string
	for _, a := range args {
		if a == "--project" || a == "-project" {
			cwd, _ := os.Getwd()
			baseDir = filepath.Join(cwd, ".loki")
			scope = "project"
			continue
		}
		if a == "--global" || a == "-global" {
			continue
		}
		filtered = append(filtered, a)
	}

	mgr := pkgmgr.NewManager(baseDir, scope)
	if len(filtered) == 0 || filtered[0] == "list" {
		list, err := mgr.List()
		if err != nil {
			fmt.Fprintf(os.Stderr, "loki: pkg list failed: %v\n", err)
			os.Exit(1)
		}
		for _, p := range list {
			fmt.Printf("%s\tscope=%s\tskills=%d\tagents=%d\tplugins=%d\n",
				p.Name, p.Scope, len(p.Skills), len(p.Agents), len(p.LuaPlugins))
		}
		return
	}
	switch filtered[0] {
	case "install":
		if len(filtered) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: loki pkg install <git-url|local-path> [--project]")
			os.Exit(2)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		pm, err := mgr.Install(ctx, filtered[1])
		if err != nil {
			fmt.Fprintf(os.Stderr, "loki: pkg install failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("installed %s (skills=%v agents=%v commands=%v lua=%v langgraph=%v)\n",
			pm.Name, pm.Skills, pm.Agents, pm.Commands, pm.LuaPlugins, pm.HasLangGraph)
	case "remove":
		if len(filtered) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: loki pkg remove <name> [--project]")
			os.Exit(2)
		}
		ok, err := mgr.Remove(filtered[1])
		if err != nil {
			fmt.Fprintf(os.Stderr, "loki: pkg remove failed: %v\n", err)
			os.Exit(1)
		}
		if !ok {
			fmt.Printf("package %q not installed\n", filtered[1])
			return
		}
		fmt.Printf("removed package %q\n", filtered[1])
	default:
		fmt.Fprintln(os.Stderr, "Usage: loki pkg <install|list|remove> [--project]")
		os.Exit(2)
	}
}

func runHeadlessCI(ctx context.Context, c *client.Client, sid, attachFile, format string, args []string) {
	prompt := strings.TrimSpace(strings.Join(args, " "))
	if info, err := os.Stdin.Stat(); err == nil && (info.Mode()&os.ModeCharDevice) == 0 {
		if rawStdin, err := io.ReadAll(os.Stdin); err == nil && len(rawStdin) > 0 {
			stdinText := strings.TrimSpace(string(rawStdin))
			if stdinText != "" {
				if prompt != "" {
					prompt = stdinText + "\n\n" + prompt
				} else {
					prompt = stdinText
				}
			}
		}
	}
	if attachFile != "" && prompt != "" {
		if absFile, err := filepath.Abs(attachFile); err == nil {
			prompt = "@" + absFile + " " + prompt
		}
	}
	if prompt == "" {
		fmt.Fprintln(os.Stderr, "Usage: loki run \"<prompt>\" [--format text|json]")
		os.Exit(2)
	}
	var err error
	if sid == "" {
		cwd, _ := os.Getwd()
		sid, err = c.CreateSession(ctx, cwd, "")
		if err != nil {
			fmt.Fprintf(os.Stderr, "loki: create session failed: %v\n", err)
			os.Exit(1)
		}
	} else if err := c.ResumeSession(ctx, sid); err != nil {
		fmt.Fprintf(os.Stderr, "loki: resume failed: %v\n", err)
		os.Exit(1)
	}
	if err := c.SendPrompt(ctx, sid, prompt); err != nil {
		fmt.Fprintf(os.Stderr, "loki: send prompt failed: %v\n", err)
		os.Exit(1)
	}
	if strings.EqualFold(format, "json") {
		for {
			select {
			case <-ctx.Done():
				return
			case env, ok := <-c.Events():
				if !ok {
					return
				}
				b, _ := json.Marshal(env)
				fmt.Println(string(b))
				if env.Method == "session.finished" {
					return
				}
				if env.Method == "session.failed" {
					os.Exit(1)
				}
			}
		}
	}
	if err := client.RenderStream(ctx, c, sid, os.Stdout); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "loki: run error: %v\n", err)
		os.Exit(1)
	}
}
