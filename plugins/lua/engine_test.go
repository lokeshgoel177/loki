package lua

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lokeshgoel177/loki/internal/agent"
	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/tools"
)

func TestEngine_SandboxAndCapabilities(t *testing.T) {
	broker := events.NewEventBroker()
	reg := tools.NewRegistry()
	eng := NewEngine(broker, reg, t.TempDir(), DefaultCapabilities(), 500*time.Millisecond)
	defer eng.Close()

	// 1. OS/IO libraries must be absent in sandbox
	err := eng.LoadString("bad_os", `local x = os.getenv("PATH")`)
	if err == nil {
		t.Fatalf("expected error accessing os library in sandbox")
	}

	// 2. Disallowed bash capability raises error
	err = eng.LoadString("bad_bash", `loki.bash.execute("echo nope")`)
	if err == nil || !strings.Contains(err.Error(), "capability denied") {
		t.Fatalf("expected capability denied for bash, got %v", err)
	}

	// 3. Infinite loop aborted by execution timeout context
	err = eng.LoadString("loop", `while true do end`)
	if err == nil {
		t.Fatalf("expected infinite loop to be aborted by timeout")
	}
}

func TestEngine_DiscoverLoadToolsEventsAndUI(t *testing.T) {
	root := t.TempDir()
	cfgDir := filepath.Join(root, "cfg")
	wsDir := filepath.Join(root, "ws")
	_ = os.MkdirAll(filepath.Join(cfgDir, "plugins"), 0o755)
	_ = os.MkdirAll(filepath.Join(wsDir, ".loki", "plugins"), 0o755)

	pluginSrc := `
loki.ui.notify("plugin loaded", "info")

loki.tools.register({
	name = "lua_greet",
	description = "Greets from Lua"
}, function(input)
	return "hello_from_lua:" .. input
end)

loki.events.on("session.>", function(ev)
	loki.ui.notify("saw:" .. ev.topic, "debug")
end)
`
	if err := os.WriteFile(filepath.Join(wsDir, ".loki", "plugins", "demo.lua"), []byte(pluginSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	broker := events.NewEventBroker()
	sub := broker.Subscribe("test-lua-ui", []string{"plugin.ui.notify"})
	defer broker.Unsubscribe("test-lua-ui")

	reg := tools.NewRegistry()
	eng := NewEngine(broker, reg, wsDir, DefaultCapabilities(), time.Second)
	defer eng.Close()

	loaded, err := eng.DiscoverAndLoad(cfgDir, wsDir)
	if err != nil || len(loaded) != 1 {
		t.Fatalf("DiscoverAndLoad: loaded=%v err=%v", loaded, err)
	}

	// Verify UI notification on load
	select {
	case ev := <-sub.Queue:
		if !strings.Contains(string(ev.Params), "plugin loaded") {
			t.Fatalf("unexpected notify params: %s", string(ev.Params))
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for plugin.ui.notify")
	}

	// Verify custom Lua tool execution
	res := reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "1",
		Name:      "lua_greet",
		InputJSON: json.RawMessage(`{"name":"loki"}`),
	})
	if res.IsError || !strings.Contains(res.Content, "hello_from_lua:") {
		t.Fatalf("unexpected lua tool result: %+v", res)
	}

	// Verify event hook fires
	_, _ = broker.Publish("session.abc.created", "abc", map[string]any{})
	select {
	case ev := <-sub.Queue:
		if !strings.Contains(string(ev.Params), "saw:session.abc.created") {
			t.Fatalf("unexpected hook notify params: %s", string(ev.Params))
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for Lua event hook notification")
	}
}

func TestLuaEngine_LifecycleHooksAndCustomCommands(t *testing.T) {
	dir := t.TempDir()
	plugPath := filepath.Join(dir, "hooks.lua")
	_ = os.WriteFile(plugPath, []byte(`
		loki.hooks.on("tool.execute.before", function(arg)
			return arg .. "|redacted"
		end)
		loki.commands.register("hello", "Greets user", function(args)
			return "hi:" .. args
		end)
	`), 0o644)

	eng := NewEngine(nil, nil, dir, DefaultCapabilities(), time.Second)
	defer eng.Close()
	if err := eng.LoadFile(plugPath); err != nil {
		t.Fatal(err)
	}

	out, err := eng.InvokeHook(context.Background(), "tool.execute.before", "cmd")
	if err != nil || out != "cmd|redacted" {
		t.Fatalf("InvokeHook = %q err=%v", out, err)
	}
	cmdOut, found, err := eng.RunCommand(context.Background(), "/hello", "world")
	if err != nil || !found || cmdOut != "hi:world" {
		t.Fatalf("RunCommand = %q found=%v err=%v", cmdOut, found, err)
	}
}
