package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/lokeshgoel177/loki/internal/client"
	"github.com/lokeshgoel177/loki/internal/config"
	"github.com/lokeshgoel177/loki/internal/runtime/acp"
	"github.com/lokeshgoel177/loki/internal/runtime/rpc"
	"github.com/lokeshgoel177/loki/internal/service"
	"github.com/lokeshgoel177/loki/internal/session"
	"github.com/lokeshgoel177/loki/internal/share"
	"github.com/lokeshgoel177/loki/internal/tui"
	"github.com/lokeshgoel177/loki/internal/web"
	"github.com/spf13/cobra"
)

var version = "0.2.0"

type cliOptions struct {
	configPath string
	newSession bool
	sessionID  string
	focus      string
	days       int
	attachFile string
	mode       string
	format     string
	printMode  bool
}

func connectDaemon(configPath string) (*config.Config, *client.Client, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load config: %w", err)
	}
	c, err := client.Connect(cfg, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to connect to agentd: %w", err)
	}
	return cfg, c, nil
}

func newRootCmd() *cobra.Command {
	opts := &cliOptions{
		days:   30,
		format: "text",
	}

	rootCmd := &cobra.Command{
		Use:     "loki [prompt]",
		Short:   "Loki — daemon-backed AI coding assistant",
		Version: version,
		Example: `  loki "explain this repository"
  loki run "summarize changes" --format json
  loki tui --session <id>
  loki sessions`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 && !opts.newSession && opts.sessionID == "" && !opts.printMode && opts.mode != "rpc" {
				return cmd.Help()
			}
			if len(args) > 0 || opts.printMode {
				cfg, err := config.Load(opts.configPath)
				if err != nil {
					return fmt.Errorf("failed to load config: %w", err)
				}
				if err := checkProviderReadiness(cfg); err != nil {
					return err
				}
			}

			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			if opts.mode == "rpc" {
				if err := rpc.ServeNDJSON(ctx, os.Stdin, os.Stdout, &daemonRPCDriver{c: c}, opts.sessionID); err != nil && ctx.Err() == nil {
					return fmt.Errorf("rpc error: %w", err)
				}
				return nil
			}

			if opts.printMode {
				runHeadlessCI(ctx, c, opts.sessionID, opts.attachFile, opts.format, args)
				return nil
			}

			return runInteractivePrompt(ctx, cancel, c, opts, args)
		},
	}

	pf := rootCmd.PersistentFlags()
	pf.StringVar(&opts.configPath, "config", "", "Path to loki configuration file")
	pf.BoolVar(&opts.newSession, "new", false, "Start a new session")
	pf.StringVar(&opts.sessionID, "session", "", "Resume or target an existing session by ID")
	pf.StringVar(&opts.focus, "focus", "", "Focus area for compact command")
	pf.IntVar(&opts.days, "days", 30, "Lookback window in days for stats command (0 = all time)")
	pf.StringVarP(&opts.attachFile, "file", "f", "", "Attach an image or PDF file to the prompt")
	pf.StringVar(&opts.mode, "mode", "", "Execution mode override (e.g. rpc)")
	pf.StringVar(&opts.format, "format", "text", "Output format for headless run mode (text or json)")
	pf.BoolVarP(&opts.printMode, "print", "p", false, "Non-interactive headless print mode")

	rootCmd.AddCommand(
		newRunCmd(opts),
		newDoctorCmd(opts),
		newSetupCmd(opts),
		newSocketPathCmd(opts),
		newAuthCmd(opts),
		newModelsCmd(opts),
		newInitCmd(),
		newGithubCmd(),
		newMCPCmd(opts),
		newPkgCmd(opts, "pkg"),
		newPkgCmd(opts, "install"),
		newServiceCmd(),
		newServeCmd(opts),
		newSessionsCmd(opts),
		newAttachCmd(opts),
		newKillCmd(opts),
		newLogsCmd(opts),
		newCompactCmd(opts),
		newStatusCmd(opts),
		newStatsCmd(opts),
		newTreeCmd(opts),
		newForkCmd(opts, "fork"),
		newForkCmd(opts, "clone"),
		newSessionCmd(opts),
		newUndoCmd(opts),
		newRedoCmd(opts),
		newDiffCmd(opts),
		newExportCmd(opts, "export"),
		newExportCmd(opts, "share"),
		newExportCmd(opts, "unshare"),
		newACPCmd(opts),
		newTUICmd(opts),
	)

	return rootCmd
}

func runInteractivePrompt(ctx context.Context, cancel context.CancelFunc, c *client.Client, opts *cliOptions, args []string) error {
	prompt := strings.TrimSpace(strings.Join(args, " "))
	if opts.attachFile != "" && prompt != "" {
		if absFile, err := filepath.Abs(opts.attachFile); err == nil {
			prompt = "@" + absFile + " " + prompt
		}
	}

	var err error
	activeSession := strings.TrimSpace(opts.sessionID)
	if activeSession != "" && !opts.newSession {
		if err := c.ResumeSession(ctx, activeSession); err != nil {
			return fmt.Errorf("resume session %q failed: %w", activeSession, err)
		}
	} else {
		cwd, _ := os.Getwd()
		activeSession, err = c.CreateSession(ctx, cwd, "")
		if err != nil {
			return fmt.Errorf("create session failed: %w", err)
		}
	}

	if prompt == "" {
		fmt.Printf("session: %s\n", activeSession)
		return nil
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
		return fmt.Errorf("send prompt failed: %w", err)
	}
	if err := client.RenderStream(ctx, c, activeSession, os.Stdout); err != nil && ctx.Err() == nil {
		return fmt.Errorf("stream error: %w", err)
	}
	return nil
}

func newRunCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:     "run [prompt]",
		Short:   "Run a non-interactive headless prompt",
		Example: `  loki run "explain main.go" --format json`,
		Args:    cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}
			if err := checkProviderReadiness(cfg); err != nil {
				return err
			}
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runHeadlessCI(ctx, c, opts.sessionID, opts.attachFile, opts.format, args)
			return nil
		},
	}
}

func newSocketPathCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "socket-path",
		Short: "Print the canonical daemon IPC socket or named-pipe path",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), cfg.SocketPath)
			return nil
		},
	}
}

func newAuthCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:                "auth [login|list|logout]",
		Short:              "Manage stored provider credentials",
		DisableFlagParsing: true,
		Run: func(cmd *cobra.Command, args []string) {
			handleAuthCLI(opts.configPath, args)
		},
	}
}

func newModelsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:                "models [list|refresh]",
		Short:              "List or refresh available LLM models",
		DisableFlagParsing: true,
		Run: func(cmd *cobra.Command, args []string) {
			handleModelsCLI(opts.configPath, args)
		},
	}
}

func newInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Create a starter AGENTS.md in the current directory",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, _ := os.Getwd()
			content := share.GenerateStarterAgentsMD(cwd)
			target := filepath.Join(cwd, "AGENTS.md")
			if _, err := os.Stat(target); err == nil {
				fmt.Printf("AGENTS.md already exists at %s\n", target)
				return nil
			}
			if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
				return fmt.Errorf("init failed: %w", err)
			}
			fmt.Printf("created %s\n", target)
			return nil
		},
	}
}

func newGithubCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "github",
		Short: "GitHub integration helpers",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "install",
		Short: "Install the Loki GitHub Actions workflow",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, _ := os.Getwd()
			p, err := share.InstallGitHubWorkflow(cwd)
			if err != nil {
				return fmt.Errorf("github install failed: %w", err)
			}
			fmt.Printf("installed workflow at %s\n", p)
			return nil
		},
	})
	return cmd
}

func newMCPCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:                "mcp [list|add|remove]",
		Short:              "Manage configured MCP servers",
		DisableFlagParsing: true,
		Run: func(cmd *cobra.Command, args []string) {
			handleMCPCLI(opts.configPath, args)
		},
	}
}

func newPkgCmd(opts *cliOptions, name string) *cobra.Command {
	return &cobra.Command{
		Use:                name,
		Short:              "Manage Loki packages and plugins",
		DisableFlagParsing: true,
		Run: func(cmd *cobra.Command, args []string) {
			pkgArgs := args
			if name == "install" {
				pkgArgs = append([]string{"install"}, args...)
			}
			handlePkgCLI(opts.configPath, pkgArgs)
		},
	}
}

func newServiceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Install or uninstall the background daemon service",
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "install",
			Short: "Install the agentd OS service definition",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				exe, _ := os.Executable()
				daemonBin := filepath.Join(filepath.Dir(exe), "agentd")
				target, err := service.Install(daemonBin)
				if err != nil {
					return fmt.Errorf("service install failed: %w", err)
				}
				fmt.Printf("installed service definition at %s\n", target)
				return nil
			},
		},
		&cobra.Command{
			Use:   "uninstall",
			Short: "Remove the agentd OS service definition",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				target, err := service.Uninstall()
				if err != nil {
					return fmt.Errorf("service uninstall failed: %w", err)
				}
				fmt.Printf("removed service definition %s\n", target)
				return nil
			},
		},
	)
	return cmd
}

func newServeCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "serve [addr]",
		Short: "Start the HTTP/Agent-Protocol server",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			addr := "127.0.0.1:7432"
			if len(args) >= 1 {
				addr = args[0]
			}
			mgr := session.NewManager(nil)
			wsrv, err := web.NewServer(web.Config{ListenAddr: addr, AuthToken: os.Getenv("LOKI_HTTP_TOKEN")}, mgr, nil)
			if err != nil {
				return fmt.Errorf("serve failed: %w", err)
			}
			wsrv.SetPromptHandler(func(sess *session.Session, _ string, prompt string) {
				sid, err := c.CreateSession(ctx, sess.WorkingDir, "")
				if err == nil {
					_ = c.SendPrompt(ctx, sid, prompt)
				}
			})
			bound, err := wsrv.Start()
			if err != nil {
				return fmt.Errorf("serve listen failed: %w", err)
			}
			fmt.Printf("loki HTTP/Agent-Protocol server listening on http://%s\n", bound)
			<-ctx.Done()
			_ = wsrv.Stop(context.Background())
			return nil
		},
	}
}

func newSessionsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "sessions",
		Short: "List active and persisted sessions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			ctx := context.Background()
			list, err := c.ListSessions(ctx)
			if err != nil {
				return fmt.Errorf("list sessions failed: %w", err)
			}
			for _, s := range list {
				fmt.Printf("%s\t%s\tactive=%v\t%s\n", s.ID, s.State, s.Active, s.WorkingDir)
			}
			return nil
		},
	}
}

func newAttachCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "attach <session_id>",
		Short: "Attach to a running session and stream its output",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			snap, err := c.AttachSession(ctx, args[0], 0)
			if err != nil {
				return fmt.Errorf("attach failed: %w", err)
			}
			fmt.Printf("attached to %s (state=%s, dir=%s, replay=%d)\n", snap.SessionID, snap.State, snap.WorkingDir, len(snap.ReplayEvents))
			if err := client.RenderStream(ctx, c, snap.SessionID, os.Stdout); err != nil && ctx.Err() == nil {
				return fmt.Errorf("stream error: %w", err)
			}
			return nil
		},
	}
}

func newKillCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "kill <session_id>",
		Short: "Terminate a session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			if err := c.KillSession(context.Background(), args[0]); err != nil {
				return fmt.Errorf("kill failed: %w", err)
			}
			fmt.Printf("killed %s\n", args[0])
			return nil
		},
	}
}

func newLogsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "logs <session_id|daemon> [lines]",
		Short: "Print conversation logs for a session or tail agentd.log",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] == "daemon" {
				cfg, err := config.Load(opts.configPath)
				if err != nil {
					return fmt.Errorf("failed to load config: %w", err)
				}
				countArg := ""
				if len(args) >= 2 {
					countArg = args[1]
				}
				return printDaemonLogTail(cfg, countArg)
			}
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			msgs, err := c.GetLogs(context.Background(), args[0])
			if err != nil {
				return fmt.Errorf("logs failed: %w", err)
			}
			for _, raw := range msgs {
				var m map[string]any
				if json.Unmarshal(raw, &m) == nil {
					fmt.Printf("[%v] %v\n", m["Role"], m["Content"])
				}
			}
			return nil
		},
	}
}

func newCompactCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "compact",
		Short: "Compact session conversation history (requires --session)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.sessionID == "" {
				return fmt.Errorf("compact requires --session <id>")
			}
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			if err := c.CompactSession(context.Background(), opts.sessionID, opts.focus); err != nil {
				return fmt.Errorf("compact failed: %w", err)
			}
			fmt.Printf("compacted %s\n", opts.sessionID)
			return nil
		},
	}
}

func newStatusCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show agentd daemon status and memory usage",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			st, err := c.DaemonStatus(context.Background())
			if err != nil {
				return fmt.Errorf("status failed: %w", err)
			}
			fmt.Printf("pid=%d uptime=%ds active_sessions=%d clients=%d alloc=%.2fMB sys=%.2fMB\n",
				st.PID, st.UptimeSeconds, st.ActiveSessions, st.ConnectedClients,
				float64(st.AllocBytes)/(1024*1024), float64(st.SysBytes)/(1024*1024))
			return nil
		},
	}
}

func newStatsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "stats",
		Short: "Show token and cost usage statistics",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			stats, err := c.GetUsageStats(context.Background(), opts.days)
			if err != nil {
				return fmt.Errorf("stats failed: %w", err)
			}
			fmt.Printf("Calls: %d | Input: %d | Output: %d | Thinking: %d | CacheRead: %d | Total Cost: $%.4f\n",
				stats.TotalCalls, stats.InputTokens, stats.OutputTokens, stats.ThinkingTokens, stats.CacheReadTokens, stats.TotalCostUSD)
			for _, m := range stats.ByModel {
				fmt.Printf("  %s/%s\tcalls=%d\tin=%d\tout=%d\tthink=%d\tcost=$%.4f\n",
					m.Provider, m.Model, m.Calls, m.InputTokens, m.OutputTokens, m.ThinkingTokens, m.TotalCostUSD)
			}
			return nil
		},
	}
}

func newTreeCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "tree",
		Short: "Print session conversation branch tree (requires --session)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.sessionID == "" {
				return fmt.Errorf("tree requires --session <id>")
			}
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			tree, err := c.GetSessionTree(context.Background(), opts.sessionID)
			if err != nil {
				return fmt.Errorf("tree failed: %w", err)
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
			return nil
		},
	}
}

func newForkCmd(opts *cliOptions, name string) *cobra.Command {
	return &cobra.Command{
		Use:   name + " [node_id]",
		Short: "Fork or clone an existing session (requires --session)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.sessionID == "" {
				return fmt.Errorf("%s requires --session <id>", name)
			}
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			nodeID := ""
			if name == "fork" && len(args) >= 1 {
				nodeID = args[0]
			}
			newID, err := c.ForkSession(context.Background(), opts.sessionID, nodeID)
			if err != nil {
				return fmt.Errorf("%s failed: %w", name, err)
			}
			fmt.Printf("created session: %s\n", newID)
			return nil
		},
	}
}

func newSessionCmd(opts *cliOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "Import or export Pi-format JSONL sessions",
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "export <session_id> <out.jsonl>",
			Short: "Export a session to Pi JSONL",
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				_, c, err := connectDaemon(opts.configPath)
				if err != nil {
					return err
				}
				defer c.Close()
				jsonl, err := c.ExportPiJSONL(context.Background(), args[0])
				if err != nil {
					return fmt.Errorf("export failed: %w", err)
				}
				if err := os.WriteFile(args[1], []byte(jsonl), 0o600); err != nil {
					return fmt.Errorf("write export failed: %w", err)
				}
				fmt.Printf("exported %s -> %s\n", args[0], args[1])
				return nil
			},
		},
		&cobra.Command{
			Use:   "import <in.jsonl>",
			Short: "Import a Pi JSONL session",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				raw, err := os.ReadFile(args[0])
				if err != nil {
					return fmt.Errorf("read import failed: %w", err)
				}
				_, c, err := connectDaemon(opts.configPath)
				if err != nil {
					return err
				}
				defer c.Close()
				cwd, _ := os.Getwd()
				sid, err := c.ImportPiJSONL(context.Background(), cwd, string(raw))
				if err != nil {
					return fmt.Errorf("import failed: %w", err)
				}
				fmt.Printf("imported session: %s\n", sid)
				return nil
			},
		},
	)
	return cmd
}

func newUndoCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "undo",
		Short: "Undo workspace and history to previous snapshot (requires --session)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.sessionID == "" {
				return fmt.Errorf("undo requires --session <id>")
			}
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			oid, err := c.UndoSession(context.Background(), opts.sessionID)
			if err != nil {
				return fmt.Errorf("undo failed: %w", err)
			}
			fmt.Printf("reverted workspace & history to %s\n", oid)
			return nil
		},
	}
}

func newRedoCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "redo",
		Short: "Redo workspace and history snapshot (requires --session)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.sessionID == "" {
				return fmt.Errorf("redo requires --session <id>")
			}
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			oid, err := c.RedoSession(context.Background(), opts.sessionID)
			if err != nil {
				return fmt.Errorf("redo failed: %w", err)
			}
			fmt.Printf("restored workspace & history to %s\n", oid)
			return nil
		},
	}
}

func newDiffCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "diff",
		Short: "Show git diff for a session (requires --session)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.sessionID == "" {
				return fmt.Errorf("diff requires --session <id>")
			}
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			patch, err := c.DiffSession(context.Background(), opts.sessionID)
			if err != nil {
				return fmt.Errorf("diff failed: %w", err)
			}
			fmt.Print(patch)
			return nil
		},
	}
}

func newExportCmd(opts *cliOptions, name string) *cobra.Command {
	return &cobra.Command{
		Use:   name + " [path]",
		Short: "Export, share, or unshare a session transcript (requires --session)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.sessionID == "" {
				return fmt.Errorf("%s requires --session <id>", name)
			}
			cfg, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			ctx := context.Background()

			if name == "unshare" {
				ok, err := share.RevokeShare(cfg.LokiDir, opts.sessionID)
				if err != nil {
					return fmt.Errorf("unshare failed: %w", err)
				}
				fmt.Printf("share revoked=%v\n", ok)
				return nil
			}
			rawMsgs, err := c.GetLogs(ctx, opts.sessionID)
			if err != nil {
				return fmt.Errorf("logs failed: %w", err)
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
			if name == "share" {
				p, redacted, err := share.SaveShare(cfg.LokiDir, opts.sessionID, entries)
				if err != nil {
					return fmt.Errorf("share failed: %w", err)
				}
				fmt.Printf("shared session bundle: %s (redacted %d secret(s))\n", p, redacted)
				return nil
			}
			outPath := opts.sessionID + ".md"
			if len(args) >= 1 {
				outPath = args[0]
			}
			var body string
			var redacted int
			if strings.HasSuffix(strings.ToLower(outPath), ".html") {
				body, redacted = share.ExportHTML(opts.sessionID, entries)
			} else {
				body, redacted = share.ExportMarkdown(opts.sessionID, entries)
			}
			if err := os.WriteFile(outPath, []byte(body), 0o600); err != nil {
				return fmt.Errorf("export write failed: %w", err)
			}
			fmt.Printf("exported %s -> %s (redacted %d secret(s))\n", opts.sessionID, outPath, redacted)
			return nil
		},
	}
}

func newACPCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "acp",
		Short: "Run Agent Client Protocol stdio bridge",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := acp.ServeStdio(ctx, os.Stdin, os.Stdout, &daemonACPBackend{c: c}); err != nil && ctx.Err() == nil {
				return fmt.Errorf("acp error: %w", err)
			}
			return nil
		},
	}
}

func newTUICmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: "Launch the interactive terminal UI",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, c, err := connectDaemon(opts.configPath)
			if err != nil {
				return err
			}
			defer c.Close()
			ctx := context.Background()
			sid := strings.TrimSpace(opts.sessionID)
			if sid == "" {
				cwd, _ := os.Getwd()
				sid, err = c.CreateSession(ctx, cwd, "")
				if err != nil {
					return fmt.Errorf("create session failed: %w", err)
				}
			} else {
				if _, err := c.AttachSession(ctx, sid, 0); err != nil {
					return fmt.Errorf("attach failed: %w", err)
				}
			}
			p := tea.NewProgram(tui.NewModel(c, sid), tea.WithAltScreen())
			if _, err := p.Run(); err != nil {
				return fmt.Errorf("tui error: %w", err)
			}
			return nil
		},
	}
}
