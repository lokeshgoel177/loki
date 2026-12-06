package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/lokeshgoel177/loki/internal/auth"
	"github.com/lokeshgoel177/loki/internal/client"
	"github.com/lokeshgoel177/loki/internal/config"
	"github.com/lokeshgoel177/loki/internal/llm"
	"github.com/lokeshgoel177/loki/internal/mcp"
	"github.com/lokeshgoel177/loki/internal/pkgmgr"
	"github.com/lokeshgoel177/loki/internal/runtime/acp"
	"github.com/lokeshgoel177/loki/internal/runtime/rpc"
	"github.com/lokeshgoel177/loki/internal/service"
	"github.com/lokeshgoel177/loki/internal/session"
	"github.com/lokeshgoel177/loki/internal/share"
	"github.com/lokeshgoel177/loki/internal/tui"
	"github.com/lokeshgoel177/loki/internal/web"
)

func main() {
	if err := config.LoadDotEnv(); err != nil {
		fmt.Fprintf(os.Stderr, "loki: warning: %v\n", err)
	}

	configPath := flag.String("config", "", "Path to loki configuration file")
	newSession := flag.Bool("new", false, "Start a new session")
	sessionID := flag.String("session", "", "Resume an existing session by ID")
	focus := flag.String("focus", "", "Focus area for compact command")
	daysFlag := flag.Int("days", 30, "Lookback window in days for stats command (0 = all time)")
	attachFile := flag.String("f", "", "Attach an image or PDF file to the prompt")
	modeFlag := flag.String("mode", "", "Execution mode override (e.g. rpc)")
	formatFlag := flag.String("format", "text", "Output format for headless run mode (text or json)")
	printFlag := flag.Bool("p", false, "Non-interactive headless print mode")
	flag.Parse()

	args := flag.Args()
	if len(args) == 0 && !*newSession && *sessionID == "" {
		fmt.Fprintln(os.Stderr, "Usage: loki [--new] [--session <id>] [--config <path>] [prompt | sessions | attach <id> | kill <id> | logs <id> | compact | status | tui | auth <login|list|logout> | models [list|refresh] | service <install|uninstall>]")
		os.Exit(2)
	}

	if len(args) > 0 && args[0] == "auth" {
		handleAuthCLI(*configPath, args[1:])
		return
	}
	if len(args) > 0 && args[0] == "models" {
		handleModelsCLI(*configPath, args[1:])
		return
	}
	if len(args) > 0 && args[0] == "socket-path" {
		cfg, err := config.Load(*configPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "loki: failed to load config: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(cfg.SocketPath)
		return
	}
	if len(args) > 0 && args[0] == "init" {
		cwd, _ := os.Getwd()
		content := share.GenerateStarterAgentsMD(cwd)
		target := filepath.Join(cwd, "AGENTS.md")
		if _, err := os.Stat(target); err == nil {
			fmt.Printf("AGENTS.md already exists at %s\n", target)
			return
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "loki: init failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("created %s\n", target)
		return
	}
	if len(args) > 0 && args[0] == "github" {
		if len(args) >= 2 && args[1] == "install" {
			cwd, _ := os.Getwd()
			p, err := share.InstallGitHubWorkflow(cwd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: github install failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("installed workflow at %s\n", p)
			return
		}
		fmt.Fprintln(os.Stderr, "Usage: loki github install")
		os.Exit(2)
	}
	if len(args) > 0 && args[0] == "mcp" {
		handleMCPCLI(*configPath, args[1:])
		return
	}
	if len(args) > 0 && (args[0] == "pkg" || args[0] == "install") {
		pkgArgs := args[1:]
		if args[0] == "install" {
			pkgArgs = append([]string{"install"}, pkgArgs...)
		}
		handlePkgCLI(*configPath, pkgArgs)
		return
	}

	if len(args) > 0 && args[0] == "service" {
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: loki service <install|uninstall>")
			os.Exit(2)
		}
		switch args[1] {
		case "install":
			exe, _ := os.Executable()
			daemonBin := filepath.Join(filepath.Dir(exe), "agentd")
			target, err := service.Install(daemonBin)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: service install failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("installed service definition at %s\n", target)
			return
		case "uninstall":
			target, err := service.Uninstall()
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: service uninstall failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("removed service definition %s\n", target)
			return
		default:
			fmt.Fprintln(os.Stderr, "Usage: loki service <install|uninstall>")
			os.Exit(2)
		}
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "loki: failed to load config: %v\n", err)
		os.Exit(1)
	}

	c, err := client.Connect(cfg, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "loki: failed to connect to agentd: %v\n", err)
		os.Exit(1)
	}
	defer c.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if len(args) > 0 && args[0] == "serve" {
		addr := "127.0.0.1:7432"
		if len(args) >= 2 {
			addr = args[1]
		}
		mgr := session.NewManager(nil)
		wsrv, err := web.NewServer(web.Config{ListenAddr: addr, AuthToken: os.Getenv("LOKI_HTTP_TOKEN")}, mgr, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "loki: serve failed: %v\n", err)
			os.Exit(1)
		}
		wsrv.SetPromptHandler(func(sess *session.Session, _ string, prompt string) {
			sid, err := c.CreateSession(ctx, sess.WorkingDir, "")
			if err == nil {
				_ = c.SendPrompt(ctx, sid, prompt)
			}
		})
		bound, err := wsrv.Start()
		if err != nil {
			fmt.Fprintf(os.Stderr, "loki: serve listen failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("loki HTTP/Agent-Protocol server listening on http://%s\n", bound)
		<-ctx.Done()
		_ = wsrv.Stop(context.Background())
		return
	}

	if *modeFlag == "rpc" {
		if err := rpc.ServeNDJSON(ctx, os.Stdin, os.Stdout, &daemonRPCDriver{c: c}, *sessionID); err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "loki: rpc error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *printFlag || (len(args) > 0 && args[0] == "run") {
		runArgs := args
		if len(runArgs) > 0 && runArgs[0] == "run" {
			runArgs = runArgs[1:]
		}
		runHeadlessCI(ctx, c, *sessionID, *attachFile, *formatFlag, runArgs)
		return
	}

	if len(args) > 0 {
		switch args[0] {
		case "sessions":
			list, err := c.ListSessions(ctx)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: list sessions failed: %v\n", err)
				os.Exit(1)
			}
			for _, s := range list {
				fmt.Printf("%s\t%s\tactive=%v\t%s\n", s.ID, s.State, s.Active, s.WorkingDir)
			}
			return

		case "attach":
			if len(args) < 2 {
				fmt.Fprintln(os.Stderr, "Usage: loki attach <session_id>")
				os.Exit(2)
			}
			snap, err := c.AttachSession(ctx, args[1], 0)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: attach failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("attached to %s (state=%s, dir=%s, replay=%d)\n", snap.SessionID, snap.State, snap.WorkingDir, len(snap.ReplayEvents))
			if err := client.RenderStream(ctx, c, snap.SessionID, os.Stdout); err != nil && ctx.Err() == nil {
				fmt.Fprintf(os.Stderr, "loki: stream error: %v\n", err)
				os.Exit(1)
			}
			return

		case "kill":
			if len(args) < 2 {
				fmt.Fprintln(os.Stderr, "Usage: loki kill <session_id>")
				os.Exit(2)
			}
			if err := c.KillSession(ctx, args[1]); err != nil {
				fmt.Fprintf(os.Stderr, "loki: kill failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("killed %s\n", args[1])
			return

		case "logs":
			if len(args) < 2 {
				fmt.Fprintln(os.Stderr, "Usage: loki logs <session_id>")
				os.Exit(2)
			}
			msgs, err := c.GetLogs(ctx, args[1])
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: logs failed: %v\n", err)
				os.Exit(1)
			}
			for _, raw := range msgs {
				var m map[string]any
				if json.Unmarshal(raw, &m) == nil {
					fmt.Printf("[%v] %v\n", m["Role"], m["Content"])
				}
			}
			return

		case "compact":
			if *sessionID == "" {
				fmt.Fprintln(os.Stderr, "Usage: loki --session <id> compact [--focus=<area>]")
				os.Exit(2)
			}
			if err := c.CompactSession(ctx, *sessionID, *focus); err != nil {
				fmt.Fprintf(os.Stderr, "loki: compact failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("compacted %s\n", *sessionID)
			return

		case "status":
			st, err := c.DaemonStatus(ctx)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: status failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("pid=%d uptime=%ds active_sessions=%d clients=%d alloc=%.2fMB sys=%.2fMB\n",
				st.PID, st.UptimeSeconds, st.ActiveSessions, st.ConnectedClients,
				float64(st.AllocBytes)/(1024*1024), float64(st.SysBytes)/(1024*1024))
			return

		case "stats":
			stats, err := c.GetUsageStats(ctx, *daysFlag)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: stats failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("Calls: %d | Input: %d | Output: %d | Thinking: %d | CacheRead: %d | Total Cost: $%.4f\n",
				stats.TotalCalls, stats.InputTokens, stats.OutputTokens, stats.ThinkingTokens, stats.CacheReadTokens, stats.TotalCostUSD)
			for _, m := range stats.ByModel {
				fmt.Printf("  %s/%s\tcalls=%d\tin=%d\tout=%d\tthink=%d\tcost=$%.4f\n",
					m.Provider, m.Model, m.Calls, m.InputTokens, m.OutputTokens, m.ThinkingTokens, m.TotalCostUSD)
			}
			return

		case "tree":
			if *sessionID == "" {
				fmt.Fprintln(os.Stderr, "Usage: loki --session <id> tree")
				os.Exit(2)
			}
			tree, err := c.GetSessionTree(ctx, *sessionID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: tree failed: %v\n", err)
				os.Exit(1)
			}
			for _, n := range tree.Nodes {
				marker := "o"
				if n.ID == tree.HeadNodeID {
					marker = "*"
				} else if n.IsActive {
					marker = "+"
				}
				fmt.Printf("%s%s %s (%s): %s\n", strings.Repeat("  ", n.Depth), marker, n.ID, n.Role, n.Preview)
			}
			return

		case "fork", "clone":
			if *sessionID == "" {
				fmt.Fprintln(os.Stderr, "Usage: loki --session <id> fork [node_id]")
				os.Exit(2)
			}
			nodeID := ""
			if len(args) >= 2 && args[0] == "fork" {
				nodeID = args[1]
			}
			newID, err := c.ForkSession(ctx, *sessionID, nodeID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: %s failed: %v\n", args[0], err)
				os.Exit(1)
			}
			fmt.Printf("created session: %s\n", newID)
			return

		case "session":
			if len(args) < 3 {
				fmt.Fprintln(os.Stderr, "Usage: loki session <export <id> <file>|import <file>>")
				os.Exit(2)
			}
			switch args[1] {
			case "export":
				if len(args) < 4 {
					fmt.Fprintln(os.Stderr, "Usage: loki session export <session_id> <out.jsonl>")
					os.Exit(2)
				}
				jsonl, err := c.ExportPiJSONL(ctx, args[2])
				if err != nil {
					fmt.Fprintf(os.Stderr, "loki: export failed: %v\n", err)
					os.Exit(1)
				}
				if err := os.WriteFile(args[3], []byte(jsonl), 0o600); err != nil {
					fmt.Fprintf(os.Stderr, "loki: write export failed: %v\n", err)
					os.Exit(1)
				}
				fmt.Printf("exported %s -> %s\n", args[2], args[3])
			case "import":
				raw, err := os.ReadFile(args[2])
				if err != nil {
					fmt.Fprintf(os.Stderr, "loki: read import failed: %v\n", err)
					os.Exit(1)
				}
				cwd, _ := os.Getwd()
				sid, err := c.ImportPiJSONL(ctx, cwd, string(raw))
				if err != nil {
					fmt.Fprintf(os.Stderr, "loki: import failed: %v\n", err)
					os.Exit(1)
				}
				fmt.Printf("imported session: %s\n", sid)
			default:
				fmt.Fprintln(os.Stderr, "Usage: loki session <export <id> <file>|import <file>>")
				os.Exit(2)
			}
			return

		case "undo":
			if *sessionID == "" {
				fmt.Fprintln(os.Stderr, "Usage: loki --session <id> undo")
				os.Exit(2)
			}
			oid, err := c.UndoSession(ctx, *sessionID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: undo failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("reverted workspace & history to %s\n", oid)
			return

		case "redo":
			if *sessionID == "" {
				fmt.Fprintln(os.Stderr, "Usage: loki --session <id> redo")
				os.Exit(2)
			}
			oid, err := c.RedoSession(ctx, *sessionID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: redo failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("restored workspace & history to %s\n", oid)
			return

		case "diff":
			if *sessionID == "" {
				fmt.Fprintln(os.Stderr, "Usage: loki --session <id> diff")
				os.Exit(2)
			}
			patch, err := c.DiffSession(ctx, *sessionID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: diff failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Print(patch)
			return

		case "export", "share", "unshare":
			if *sessionID == "" {
				fmt.Fprintln(os.Stderr, "Usage: loki --session <id> <export [path]|share|unshare>")
				os.Exit(2)
			}
			if args[0] == "unshare" {
				ok, err := share.RevokeShare(cfg.LokiDir, *sessionID)
				if err != nil {
					fmt.Fprintf(os.Stderr, "loki: unshare failed: %v\n", err)
					os.Exit(1)
				}
				fmt.Printf("share revoked=%v\n", ok)
				return
			}
			rawMsgs, err := c.GetLogs(ctx, *sessionID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "loki: logs failed: %v\n", err)
				os.Exit(1)
			}
			entries := make([]share.TranscriptEntry, 0, len(rawMsgs))
			for _, raw := range rawMsgs {
				var m struct {
					Role    string `json:"Role"`
					Content string `json:"Content"`
				}
				if json.Unmarshal(raw, &m) == nil {
					entries = append(entries, share.TranscriptEntry{Role: m.Role, Content: m.Content})
				}
			}
			if args[0] == "share" {
				p, redacted, err := share.SaveShare(cfg.LokiDir, *sessionID, entries)
				if err != nil {
					fmt.Fprintf(os.Stderr, "loki: share failed: %v\n", err)
					os.Exit(1)
				}
				fmt.Printf("shared session bundle: %s (redacted %d secret(s))\n", p, redacted)
				return
			}
			outPath := *sessionID + ".md"
			if len(args) >= 2 {
				outPath = args[1]
			}
			var body string
			var redacted int
			if strings.HasSuffix(strings.ToLower(outPath), ".html") {
				body, redacted = share.ExportHTML(*sessionID, entries)
			} else {
				body, redacted = share.ExportMarkdown(*sessionID, entries)
			}
			if err := os.WriteFile(outPath, []byte(body), 0o600); err != nil {
				fmt.Fprintf(os.Stderr, "loki: export write failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("exported %s -> %s (redacted %d secret(s))\n", *sessionID, outPath, redacted)
			return

		case "acp":
			if err := acp.ServeStdio(ctx, os.Stdin, os.Stdout, &daemonACPBackend{c: c}); err != nil && ctx.Err() == nil {
				fmt.Fprintf(os.Stderr, "loki: acp error: %v\n", err)
				os.Exit(1)
			}
			return

		case "tui":
			sid := strings.TrimSpace(*sessionID)
			if sid == "" {
				cwd, _ := os.Getwd()
				sid, err = c.CreateSession(ctx, cwd, "")
				if err != nil {
					fmt.Fprintf(os.Stderr, "loki: create session failed: %v\n", err)
					os.Exit(1)
				}
			} else {
				if _, err := c.AttachSession(ctx, sid, 0); err != nil {
					fmt.Fprintf(os.Stderr, "loki: attach failed: %v\n", err)
					os.Exit(1)
				}
			}
			p := tea.NewProgram(tui.NewModel(c, sid), tea.WithAltScreen())
			if _, err := p.Run(); err != nil {
				fmt.Fprintf(os.Stderr, "loki: tui error: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}

	prompt := strings.TrimSpace(strings.Join(args, " "))
	if *attachFile != "" && prompt != "" {
		absFile, err := filepath.Abs(*attachFile)
		if err == nil {
			prompt = "@" + absFile + " " + prompt
		}
	}
	activeSession := strings.TrimSpace(*sessionID)
	if activeSession != "" && !*newSession {
		if err := c.ResumeSession(ctx, activeSession); err != nil {
			fmt.Fprintf(os.Stderr, "loki: resume session %q failed: %v\n", activeSession, err)
			os.Exit(1)
		}
	} else {
		cwd, _ := os.Getwd()
		activeSession, err = c.CreateSession(ctx, cwd, "")
		if err != nil {
			fmt.Fprintf(os.Stderr, "loki: create session failed: %v\n", err)
			os.Exit(1)
		}
	}

	if prompt == "" {
		fmt.Printf("session: %s\n", activeSession)
		return
	}

	// Handle Ctrl+C by cancelling only the active session, leaving agentd running.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		cancelCtx, cancelTimeout := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelTimeout()
		_ = c.CancelSession(cancelCtx, activeSession)
		cancel()
	}()

	if err := c.SendPrompt(ctx, activeSession, prompt); err != nil {
		fmt.Fprintf(os.Stderr, "loki: send prompt failed: %v\n", err)
		os.Exit(1)
	}

	if err := client.RenderStream(ctx, c, activeSession, os.Stdout); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "loki: stream error: %v\n", err)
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
	case "login":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "Usage: loki auth login <provider> <api_key> [profile]")
			os.Exit(2)
		}
		profile := "default"
		if len(args) >= 4 {
			profile = args[3]
		}
		if err := v.Set(auth.Credential{
			Provider: args[1],
			Profile:  profile,
			Type:     auth.CredentialAPIKey,
			APIKey:   args[2],
		}); err != nil {
			fmt.Fprintf(os.Stderr, "loki: auth login failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("stored credentials for %s (%s)\n", args[1], profile)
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
		fmt.Fprintln(os.Stderr, "Usage: loki auth <login|list|logout>")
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
