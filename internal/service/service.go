package service

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// RenderDefinition returns the OS-specific service unit/plist/script and its target file path.
func RenderDefinition(goos, homeDir, appDataDir, binaryPath string) (string, string, error) {
	switch goos {
	case "linux":
		target := filepath.Join(homeDir, ".config", "systemd", "user", "agentd.service")
		content := fmt.Sprintf(`[Unit]
Description=Loki Agent Daemon
After=network.target

[Service]
ExecStart=%s
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`, binaryPath)
		return target, content, nil

	case "darwin":
		target := filepath.Join(homeDir, "Library", "LaunchAgents", "com.loki.agentd.plist")
		content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>com.loki.agentd</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
</dict>
</plist>
`, binaryPath)
		return target, content, nil

	case "windows":
		base := appDataDir
		if base == "" {
			base = filepath.Join(homeDir, "AppData", "Roaming")
		}
		target := filepath.Join(base, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "loki-agentd.cmd")
		content := fmt.Sprintf("@echo off\r\nstart \"\" /B \"%s\"\r\n", binaryPath)
		return target, content, nil

	default:
		return "", "", fmt.Errorf("service: unsupported OS %q", goos)
	}
}

// Install writes the OS service definition for the current platform.
func Install(binaryPath string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	target, content, err := RenderDefinition(runtime.GOOS, home, os.Getenv("APPDATA"), binaryPath)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		return "", err
	}
	return target, nil
}

// Uninstall removes the OS service definition for the current platform.
func Uninstall() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	target, _, err := RenderDefinition(runtime.GOOS, home, os.Getenv("APPDATA"), "")
	if err != nil {
		return "", err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return target, nil
}
