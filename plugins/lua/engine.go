package lua

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/tools"
	glua "github.com/yuin/gopher-lua"
)

const defaultExecTimeout = 2 * time.Second

// Capabilities controls which privileged host bindings a Lua plugin may invoke.
type Capabilities struct {
	AllowBash   bool
	AllowEvents bool
	AllowTools  bool
	AllowUI     bool
}

// DefaultCapabilities enables UI notifications, event hooks, and tool registration
// while disabling shell execution unless explicitly granted.
func DefaultCapabilities() Capabilities {
	return Capabilities{
		AllowBash:   false,
		AllowEvents: true,
		AllowTools:  true,
		AllowUI:     true,
	}
}

// Engine hosts sandboxed gopher-lua VMs for Loki plugins.
type Engine struct {
	broker      *events.EventBroker
	registry    *tools.Registry
	bashTool    *tools.BashTool
	caps        Capabilities
	execTimeout time.Duration

	mu       sync.Mutex
	plugins  []*loadedPlugin
	hooks    map[string][]luaHook
	commands map[string]luaCommand
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

type luaHook struct {
	lp *loadedPlugin
	fn *glua.LFunction
}

type luaCommand struct {
	Name        string
	Description string
	lp          *loadedPlugin
	fn          *glua.LFunction
}

type loadedPlugin struct {
	path   string
	state  *glua.LState
	mu     sync.Mutex
	subIDs []string
}

// NewEngine constructs a capability-isolated Lua plugin engine.
func NewEngine(broker *events.EventBroker, registry *tools.Registry, workDir string, caps Capabilities, execTimeout time.Duration) *Engine {
	if execTimeout <= 0 {
		execTimeout = defaultExecTimeout
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Engine{
		broker:      broker,
		registry:    registry,
		bashTool:    tools.NewBashTool(workDir, execTimeout),
		caps:        caps,
		execTimeout: execTimeout,
		hooks:       make(map[string][]luaHook),
		commands:    make(map[string]luaCommand),
		ctx:         ctx,
		cancel:      cancel,
	}
}

// DiscoverAndLoad loads all *.lua files from <configDir>/plugins and
// <workspaceDir>/.loki/plugins.
func (e *Engine) DiscoverAndLoad(configDir, workspaceDir string) ([]string, error) {
	var dirs []string
	if configDir != "" {
		dirs = append(dirs, filepath.Join(configDir, "plugins"))
	} else if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".config", "loki", "plugins"))
	}
	if workspaceDir != "" {
		dirs = append(dirs, filepath.Join(workspaceDir, ".loki", "plugins"))
	}

	var loaded []string
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		var files []string
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(strings.ToLower(ent.Name()), ".lua") {
				files = append(files, filepath.Join(dir, ent.Name()))
			}
		}
		sort.Strings(files)
		for _, f := range files {
			if err := e.LoadFile(f); err != nil {
				return loaded, err
			}
			loaded = append(loaded, f)
		}
	}
	return loaded, nil
}

// LoadFile loads and executes a Lua plugin file in a fresh sandboxed LState.
func (e *Engine) LoadFile(path string) error {
	src, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("lua: read %q: %w", path, err)
	}
	return e.LoadString(path, string(src))
}

// LoadString executes Lua source code in a fresh sandboxed LState.
func (e *Engine) LoadString(name, source string) error {
	L := glua.NewState(glua.Options{
		SkipOpenLibs: true,
	})
	// Open only pure, side-effect-free standard libraries (no os, io, package, debug).
	for _, pair := range []struct {
		name string
		fn   glua.LGFunction
	}{
		{glua.BaseLibName, glua.OpenBase},
		{glua.TabLibName, glua.OpenTable},
		{glua.StringLibName, glua.OpenString},
		{glua.MathLibName, glua.OpenMath},
	} {
		L.Push(L.NewFunction(pair.fn))
		L.Push(glua.LString(pair.name))
		L.Call(1, 0)
	}

	lp := &loadedPlugin{
		path:  name,
		state: L,
	}

	e.installLokiAPI(lp)

	runCtx, cancel := context.WithTimeout(e.ctx, e.execTimeout)
	defer cancel()
	L.SetContext(runCtx)

	lp.mu.Lock()
	err := L.DoString(source)
	lp.mu.Unlock()
	if err != nil {
		L.Close()
		return fmt.Errorf("lua: execute %q: %w", name, err)
	}

	e.mu.Lock()
	e.plugins = append(e.plugins, lp)
	e.mu.Unlock()
	return nil
}

func (e *Engine) installLokiAPI(lp *loadedPlugin) {
	L := lp.state
	lokiMod := L.NewTable()

	// loki.events.on(pattern, callback)
	eventsTbl := L.NewTable()
	L.SetField(eventsTbl, "on", L.NewFunction(func(L *glua.LState) int {
		if !e.caps.AllowEvents {
			L.RaiseError("capability denied: events")
			return 0
		}
		pattern := L.CheckString(1)
		cb := L.CheckFunction(2)
		if e.broker == nil {
			return 0
		}

		subID := fmt.Sprintf("lua-%p-%d", lp, len(lp.subIDs)+1)
		lp.subIDs = append(lp.subIDs, subID)
		sub := e.broker.Subscribe(subID, []string{pattern})

		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			for {
				select {
				case <-e.ctx.Done():
					return
				case ev, ok := <-sub.Queue:
					if !ok {
						return
					}
					lp.mu.Lock()
					ctx, cancel := context.WithTimeout(e.ctx, e.execTimeout)
					L.SetContext(ctx)
					evTbl := L.NewTable()
					L.SetField(evTbl, "topic", glua.LString(ev.Method))
					L.SetField(evTbl, "session_id", glua.LString(ev.SessionID))
					L.SetField(evTbl, "params", glua.LString(string(ev.Params)))
					_ = L.CallByParam(glua.P{
						Fn:      cb,
						NRet:    0,
						Protect: true,
					}, evTbl)
					cancel()
					lp.mu.Unlock()
				}
			}
		}()
		return 0
	}))
	L.SetField(lokiMod, "events", eventsTbl)

	// loki.ui.notify(message, level)
	uiTbl := L.NewTable()
	L.SetField(uiTbl, "notify", L.NewFunction(func(L *glua.LState) int {
		if !e.caps.AllowUI {
			L.RaiseError("capability denied: ui")
			return 0
		}
		msg := L.CheckString(1)
		level := L.OptString(2, "info")
		if e.broker != nil {
			_, _ = e.broker.Publish("plugin.ui.notify", "", map[string]any{
				"message": msg,
				"level":   level,
			})
		}
		return 0
	}))
	L.SetField(lokiMod, "ui", uiTbl)

	// loki.tools.register(spec, callback)
	toolsTbl := L.NewTable()
	L.SetField(toolsTbl, "register", L.NewFunction(func(L *glua.LState) int {
		if !e.caps.AllowTools {
			L.RaiseError("capability denied: tools")
			return 0
		}
		specTbl := L.CheckTable(1)
		cb := L.CheckFunction(2)

		name := specTbl.RawGetString("name").String()
		desc := specTbl.RawGetString("description").String()
		if strings.TrimSpace(name) == "" {
			L.ArgError(1, "tool spec requires name")
			return 0
		}

		if e.registry != nil {
			e.registry.Register(&luaToolAdapter{
				name:        name,
				description: desc,
				lp:          lp,
				cb:          cb,
				ctx:         e.ctx,
				timeout:     e.execTimeout,
			})
		}
		return 0
	}))
	L.SetField(lokiMod, "tools", toolsTbl)

	// loki.bash.execute(command)
	bashTbl := L.NewTable()
	L.SetField(bashTbl, "execute", L.NewFunction(func(L *glua.LState) int {
		if !e.caps.AllowBash {
			L.RaiseError("capability denied: bash")
			return 0
		}
		command := L.CheckString(1)
		in, _ := json.Marshal(map[string]string{"command": command})
		out, err := e.bashTool.Execute(e.ctx, in)
		if err != nil {
			L.Push(glua.LString(out))
			L.Push(glua.LString(err.Error()))
			return 2
		}
		L.Push(glua.LString(out))
		L.Push(glua.LNil)
		return 2
	}))
	L.SetField(lokiMod, "bash", bashTbl)

	// loki.hooks.on(hookName, callback) — Milestone 10.2 lifecycle intercepts:
	// before_agent_start, context.transform, session.before_compact,
	// tool.execute.before, tool.execute.after, session.tree.before_branch
	hooksTbl := L.NewTable()
	L.SetField(hooksTbl, "on", L.NewFunction(func(L *glua.LState) int {
		hookName := L.CheckString(1)
		cb := L.CheckFunction(2)
		e.mu.Lock()
		e.hooks[hookName] = append(e.hooks[hookName], luaHook{lp: lp, fn: cb})
		e.mu.Unlock()
		return 0
	}))
	L.SetField(lokiMod, "hooks", hooksTbl)

	// loki.commands.register(name, description, callback)
	cmdsTbl := L.NewTable()
	L.SetField(cmdsTbl, "register", L.NewFunction(func(L *glua.LState) int {
		name := strings.TrimPrefix(strings.TrimSpace(L.CheckString(1)), "/")
		desc := L.CheckString(2)
		cb := L.CheckFunction(3)
		if name != "" {
			e.mu.Lock()
			e.commands[name] = luaCommand{Name: name, Description: desc, lp: lp, fn: cb}
			e.mu.Unlock()
		}
		return 0
	}))
	L.SetField(lokiMod, "commands", cmdsTbl)

	L.SetGlobal("loki", lokiMod)
}

// InvokeHook invokes all registered Lua callbacks for hookName with payload JSON string,
// threading modified string results sequentially across plugins.
func (e *Engine) InvokeHook(ctx context.Context, hookName, payload string) (string, error) {
	e.mu.Lock()
	list := append([]luaHook(nil), e.hooks[hookName]...)
	e.mu.Unlock()

	cur := payload
	for _, h := range list {
		h.lp.mu.Lock()
		runCtx, cancel := context.WithTimeout(ctx, e.execTimeout)
		h.lp.state.SetContext(runCtx)
		err := h.lp.state.CallByParam(glua.P{Fn: h.fn, NRet: 1, Protect: true}, glua.LString(cur))
		if err == nil {
			ret := h.lp.state.Get(-1)
			h.lp.state.Pop(1)
			if ret.Type() == glua.LTString {
				cur = ret.String()
			}
		}
		cancel()
		h.lp.mu.Unlock()
		if err != nil {
			return cur, fmt.Errorf("lua hook %s: %w", hookName, err)
		}
	}
	return cur, nil
}

// RunCommand executes a custom Lua slash command registered via loki.commands.register.
func (e *Engine) RunCommand(ctx context.Context, name, args string) (string, bool, error) {
	e.mu.Lock()
	cmd, ok := e.commands[strings.TrimPrefix(strings.TrimSpace(name), "/")]
	e.mu.Unlock()
	if !ok {
		return "", false, nil
	}
	cmd.lp.mu.Lock()
	defer cmd.lp.mu.Unlock()
	runCtx, cancel := context.WithTimeout(ctx, e.execTimeout)
	defer cancel()
	cmd.lp.state.SetContext(runCtx)
	if err := cmd.lp.state.CallByParam(glua.P{Fn: cmd.fn, NRet: 1, Protect: true}, glua.LString(args)); err != nil {
		return "", true, fmt.Errorf("lua command %s: %w", name, err)
	}
	ret := cmd.lp.state.Get(-1)
	cmd.lp.state.Pop(1)
	return ret.String(), true, nil
}

// Close unsubscribes all Lua event hooks and closes all plugin VMs.
func (e *Engine) Close() error {
	e.cancel()
	e.mu.Lock()
	plugins := e.plugins
	e.plugins = nil
	e.mu.Unlock()

	for _, lp := range plugins {
		if e.broker != nil {
			for _, id := range lp.subIDs {
				e.broker.Unsubscribe(id)
			}
		}
	}
	e.wg.Wait()

	for _, lp := range plugins {
		lp.mu.Lock()
		lp.state.Close()
		lp.mu.Unlock()
	}
	return nil
}

type luaToolAdapter struct {
	name        string
	description string
	lp          *loadedPlugin
	cb          *glua.LFunction
	ctx         context.Context
	timeout     time.Duration
}

func (a *luaToolAdapter) Name() string        { return a.name }
func (a *luaToolAdapter) Description() string { return a.description }
func (a *luaToolAdapter) IsSafe() bool        { return false }
func (a *luaToolAdapter) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"input":{"type":"string"}}}`)
}

func (a *luaToolAdapter) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	a.lp.mu.Lock()
	defer a.lp.mu.Unlock()

	runCtx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	a.lp.state.SetContext(runCtx)

	err := a.lp.state.CallByParam(glua.P{
		Fn:      a.cb,
		NRet:    1,
		Protect: true,
	}, glua.LString(string(input)))
	if err != nil {
		return "", fmt.Errorf("lua tool %q: %w", a.name, err)
	}
	ret := a.lp.state.Get(-1)
	a.lp.state.Pop(1)
	return ret.String(), nil
}
