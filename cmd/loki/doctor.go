package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/lokeshgoel177/loki/internal/auth"
	"github.com/lokeshgoel177/loki/internal/client"
	"github.com/lokeshgoel177/loki/internal/config"
	"github.com/lokeshgoel177/loki/internal/share"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type providerSpec struct {
	name    string
	envVars []string
}

var knownProviders = []providerSpec{
	{name: "gemini", envVars: []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}},
	{name: "openai", envVars: []string{"OPENAI_API_KEY"}},
	{name: "anthropic", envVars: []string{"ANTHROPIC_API_KEY"}},
}

func providerCredentialSource(v *auth.Vault, spec providerSpec) string {
	for _, envName := range spec.envVars {
		if strings.TrimSpace(os.Getenv(envName)) != "" {
			return fmt.Sprintf("env (%s)", envName)
		}
	}
	if v != nil {
		if _, ok := v.Get(spec.name, "default"); ok {
			return "auth.json vault"
		}
	}
	return ""
}

func checkProviderReadiness(cfg *config.Config) error {
	v, _ := auth.OpenVault(filepath.Join(cfg.ConfigDir, "auth.json"), "")
	for _, spec := range knownProviders {
		if providerCredentialSource(v, spec) != "" {
			return nil
		}
	}
	if os.Getenv("OLLAMA_HOST") != "" || os.Getenv("AWS_ACCESS_KEY_ID") != "" || os.Getenv("GOOGLE_CLOUD_PROJECT") != "" {
		return nil
	}
	return fmt.Errorf("no LLM provider credentials configured; run 'loki setup', 'loki auth login <provider>', or set GEMINI_API_KEY / OPENAI_API_KEY / ANTHROPIC_API_KEY")
}

func readMaskedSecret(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		raw, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(raw)), nil
	}
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && len(line) == 0 {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func newDoctorCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose Loki config, credentials, daemon connectivity, and logs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			cfg, err := config.Load(opts.configPath)
			if err != nil {
				fmt.Fprintf(out, "[FAIL] config: %v\n", err)
				return err
			}
			fmt.Fprintf(out, "[OK]   config dir: %s\n", cfg.ConfigDir)
			fmt.Fprintf(out, "[OK]   socket path: %s\n", cfg.SocketPath)

			if _, err := os.Stat(".env"); err == nil {
				fmt.Fprintln(out, "[OK]   .env: found in current directory")
			} else {
				fmt.Fprintln(out, "[INFO] .env: not found in current directory (optional)")
			}

			v, verr := auth.OpenVault(filepath.Join(cfg.ConfigDir, "auth.json"), "")
			if verr != nil {
				fmt.Fprintf(out, "[WARN] auth vault: %v\n", verr)
			}
			anyCred := false
			for _, spec := range knownProviders {
				src := providerCredentialSource(v, spec)
				if src != "" {
					anyCred = true
					fmt.Fprintf(out, "[OK]   provider %-10s (%s)\n", spec.name+":", src)
				} else {
					fmt.Fprintf(out, "[INFO] provider %-10s not configured\n", spec.name+":")
				}
			}
			if !anyCred {
				fmt.Fprintln(out, "[WARN] no provider API key found; run 'loki setup' or 'loki auth login <provider>'")
			}

			daemonName := "agentd"
			if runtime.GOOS == "windows" {
				daemonName = "agentd.exe"
			}
			exe, _ := os.Executable()
			sibling := filepath.Join(filepath.Dir(exe), daemonName)
			if _, err := os.Stat(sibling); err == nil {
				fmt.Fprintf(out, "[OK]   agentd binary: %s\n", sibling)
			} else if pathBin, err := exec.LookPath(daemonName); err == nil {
				fmt.Fprintf(out, "[OK]   agentd binary: %s\n", pathBin)
			} else {
				fmt.Fprintf(out, "[WARN] agentd binary: not found next to loki or in PATH\n")
			}

			c, err := client.Dial(cfg, nil)
			if err != nil {
				fmt.Fprintf(out, "[INFO] daemon IPC: not currently running (%v)\n", err)
			} else {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				st, serr := c.DaemonStatus(ctx)
				cancel()
				_ = c.Close()
				if serr != nil {
					fmt.Fprintf(out, "[WARN] daemon status: %v\n", serr)
				} else {
					fmt.Fprintf(out, "[OK]   daemon IPC: pid=%d uptime=%ds sessions=%d clients=%d\n",
						st.PID, st.UptimeSeconds, st.ActiveSessions, st.ConnectedClients)
				}
			}

			logPath := filepath.Join(cfg.LokiDir, "agentd.log")
			if fi, err := os.Stat(logPath); err == nil {
				fmt.Fprintf(out, "[OK]   daemon log: %s (%d bytes)\n", logPath, fi.Size())
			} else {
				fmt.Fprintf(out, "[INFO] daemon log: %s (not created yet)\n", logPath)
			}
			return nil
		},
	}
}

func newSetupCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "setup",
		Short: "Interactive first-run setup for credentials, AGENTS.md, and daemon check",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.configPath)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}
			in := bufio.NewReader(os.Stdin)

			fmt.Println("Loki Setup Wizard")
			fmt.Println("-----------------")

			v, err := auth.OpenVault(filepath.Join(cfg.ConfigDir, "auth.json"), "")
			if err != nil {
				return fmt.Errorf("failed to open auth vault: %w", err)
			}

			if err := checkProviderReadiness(cfg); err != nil {
				fmt.Println("No provider API key detected.")
				fmt.Print("Choose provider to configure [gemini/openai/anthropic] (default: gemini): ")
				prov, _ := in.ReadString('\n')
				prov = strings.ToLower(strings.TrimSpace(prov))
				if prov == "" {
					prov = "gemini"
				}
				key, kerr := readMaskedSecret(fmt.Sprintf("Enter API key for %s (input hidden): ", prov))
				if kerr != nil {
					return fmt.Errorf("failed to read API key: %w", kerr)
				}
				if key != "" {
					if err := v.Set(auth.Credential{
						Provider: prov,
						Profile:  "default",
						Type:     auth.CredentialAPIKey,
						APIKey:   key,
					}); err != nil {
						return fmt.Errorf("failed to store credential: %w", err)
					}
					fmt.Printf("Stored API key for %s in %s\n", prov, filepath.Join(cfg.ConfigDir, "auth.json"))
				}
			} else {
				fmt.Println("[OK] Provider credentials already configured.")
			}

			cwd, _ := os.Getwd()
			agentsPath := filepath.Join(cwd, "AGENTS.md")
			if _, err := os.Stat(agentsPath); os.IsNotExist(err) {
				fmt.Print("Create starter AGENTS.md in current directory? [Y/n]: ")
				ans, _ := in.ReadString('\n')
				ans = strings.ToLower(strings.TrimSpace(ans))
				if ans == "" || ans == "y" || ans == "yes" {
					if err := os.WriteFile(agentsPath, []byte(share.GenerateStarterAgentsMD(cwd)), 0o644); err != nil {
						return fmt.Errorf("failed to write AGENTS.md: %w", err)
					}
					fmt.Printf("Created %s\n", agentsPath)
				}
			} else {
				fmt.Printf("[OK] AGENTS.md present at %s\n", agentsPath)
			}

			mcpPath := filepath.Join(cfg.ConfigDir, "mcp.json")
			if _, err := os.Stat(mcpPath); err == nil {
				fmt.Printf("[OK] MCP config found at %s\n", mcpPath)
			} else {
				fmt.Printf("[INFO] No MCP config at %s (add servers anytime with 'loki mcp add')\n", mcpPath)
			}

			fmt.Println("Testing daemon connection...")
			c, err := client.Connect(cfg, nil)
			if err != nil {
				return fmt.Errorf("daemon smoke test failed: %w", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			st, serr := c.DaemonStatus(ctx)
			cancel()
			_ = c.Close()
			if serr != nil {
				return fmt.Errorf("daemon status check failed: %w", serr)
			}
			fmt.Printf("[OK] agentd ready (pid=%d, socket=%s)\n", st.PID, cfg.SocketPath)
			fmt.Println("Setup complete! Try: loki \"explain this repository\"")
			return nil
		},
	}
}

func printDaemonLogTail(cfg *config.Config, countArg string) error {
	linesToShow := 50
	if countArg != "" {
		if n, err := strconv.Atoi(countArg); err == nil && n > 0 {
			linesToShow = n
		}
	}
	logPath := filepath.Join(cfg.LokiDir, "agentd.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		return fmt.Errorf("failed to read daemon log %s: %w", logPath, err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\r\n"), "\n")
	if len(lines) > linesToShow {
		lines = lines[len(lines)-linesToShow:]
	}
	for _, line := range lines {
		fmt.Println(line)
	}
	return nil
}
