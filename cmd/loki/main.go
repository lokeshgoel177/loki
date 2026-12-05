package main

import (
	"context"
	"encoding/json"
	"flag"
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
	"github.com/lokeshgoel177/loki/internal/service"
	"github.com/lokeshgoel177/loki/internal/tui"
)

func main() {
	configPath := flag.String("config", "", "Path to loki configuration file")
	newSession := flag.Bool("new", false, "Start a new session")
	sessionID := flag.String("session", "", "Resume an existing session by ID")
	focus := flag.String("focus", "", "Focus area for compact command")
	flag.Parse()

	args := flag.Args()
	if len(args) == 0 && !*newSession && *sessionID == "" {
		fmt.Fprintln(os.Stderr, "Usage: loki [--new] [--session <id>] [--config <path>] [prompt | sessions | attach <id> | kill <id> | logs <id> | compact | status | tui | service <install|uninstall>]")
		os.Exit(2)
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
