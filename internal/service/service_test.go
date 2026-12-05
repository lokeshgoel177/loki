package service

import (
	"strings"
	"testing"
)

func TestRenderDefinition_AllPlatforms(t *testing.T) {
	target, body, err := RenderDefinition("linux", "/home/dev", "", "/usr/local/bin/agentd")
	if err != nil || !strings.HasSuffix(target, "agentd.service") || !strings.Contains(body, "ExecStart=/usr/local/bin/agentd") {
		t.Fatalf("linux render failed: target=%q err=%v", target, err)
	}

	target, body, err = RenderDefinition("darwin", "/Users/dev", "", "/usr/local/bin/agentd")
	if err != nil || !strings.HasSuffix(target, "com.loki.agentd.plist") || !strings.Contains(body, "<string>com.loki.agentd</string>") {
		t.Fatalf("darwin render failed: target=%q err=%v", target, err)
	}

	target, body, err = RenderDefinition("windows", `C:\Users\dev`, `C:\Users\dev\AppData\Roaming`, `C:\loki\agentd.exe`)
	if err != nil || !strings.HasSuffix(target, "loki-agentd.cmd") || !strings.Contains(body, `C:\loki\agentd.exe`) {
		t.Fatalf("windows render failed: target=%q err=%v", target, err)
	}
}
