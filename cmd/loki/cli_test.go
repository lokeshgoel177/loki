package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCobraFlagsAfterPositional(t *testing.T) {
	cmd := newRootCmd()
	runCmd, _, err := cmd.Find([]string{"run"})
	if err != nil {
		t.Fatalf("find run: %v", err)
	}
	if err := runCmd.ParseFlags([]string{"explain this", "--format", "json"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	got, err := cmd.PersistentFlags().GetString("format")
	if err != nil {
		t.Fatalf("GetString(format): %v", err)
	}
	if got != "json" {
		t.Fatalf("format = %q, want %q", got, "json")
	}
}

func TestHelpAndSocketPathCommands(t *testing.T) {
	var buf bytes.Buffer
	cmd := newRootCmd()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"socket-path"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("socket-path failed: %v", err)
	}
	if strings.TrimSpace(buf.String()) == "" {
		t.Fatalf("expected non-empty socket-path output")
	}

	buf.Reset()
	cmd = newRootCmd()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"run", "--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("run --help failed: %v", err)
	}
	if !strings.Contains(buf.String(), "--format") {
		t.Fatalf("expected --format in run --help output, got:\n%s", buf.String())
	}
}
