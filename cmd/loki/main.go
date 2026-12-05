package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lokeshgoel177/loki/internal/client"
	"github.com/lokeshgoel177/loki/internal/config"
)

func main() {
	configPath := flag.String("config", "", "Path to loki configuration file")
	newSession := flag.Bool("new", false, "Start a new session")
	sessionID := flag.String("session", "", "Resume an existing session by ID")
	flag.Parse()

	prompt := strings.TrimSpace(strings.Join(flag.Args(), " "))
	if prompt == "" && !*newSession && *sessionID == "" {
		fmt.Fprintln(os.Stderr, "Usage: loki [--new] [--session <id>] [--config <path>] [prompt]")
		os.Exit(2)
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
