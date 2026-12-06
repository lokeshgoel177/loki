# Loki Project Roadmap: Persistent Local AI Agent Runtime (v2 Architecture)

> **Vision:** _The AI agent is a local service, not a terminal process. Code is fetched on demand, not cached in advance. Build the agent once. Render it everywhere._

This document outlines the detailed development roadmap for **Loki**, a lightweight, persistent local AI coding-agent platform. It reflects the **v2 Architecture** established in [Loki Master Architecture & System Design Document](DESIGN.md), incorporating a **zero-index, lazy-fetch, minimal-cache** philosophy while delivering daemon-based multi-client multiplexing and detached execution.

---

## 1. Architectural Principles & North Star

The roadmap is strictly guided by the architectural invariants defined in `docs/DESIGN.md`:

1. **Persistent Daemon Backend (`agentd`):** A single per-user Go service manages all sessions, tool connections, LLM communication, subprocesses, context, and state.
2. **Thin, Ephemeral Clients:** Terminal CLIs, IDE extensions (Neovim, VS Code), and future Web UIs are lightweight rendering viewports that connect, attach, detach, and reconnect via local IPC without disrupting running tasks.
3. **Zero Pre-Indexing & Lazy Code Retrieval:** No vector databases, no AST indexers, and no persistent filesystem watchers in the core retrieval path. Code is discovered on demand using fast command-line utilities (`ripgrep`, glob, line-sliced reads).
4. **Context-as-Cache with Ephemeral Prompt Caching:** The LLM's context window serves as the active working memory. Static blocks (system prompt, tool schemas, `AGENTS.md` / `Agents.md`) leverage API ephemeral prompt caching for 90% cost and 85%+ latency reductions.
5. **Spawn-and-Die Tooling & Ingestion Truncation:** Tools run as transient subprocesses or direct Go I/O that exit immediately, leaving **0 bytes on the daemon heap**. All tool output passes through an aggressive truncation gate (500 lines / 40KB cap) before entering context.
6. **Exact String Replacement File Editing:** Avoid brittle unified diff / patch generation. Edits use exact string replacement (`old_string` -> `new_string`) with uniqueness validation.
7. **Tool Danger Classification & Permission Handshake:** Safe read-only tools auto-execute; workspace modifications show diffs and require consent; shell commands use heuristic allowlists/denylists.
8. **Shared System Resources:** Multiplex connections across all clients—a single MCP manager, one LLM connection pool, and one subprocess supervisor.
9. **Decoupled Event Streaming:** Daemon activity is broadcast through a multiplexed, filterable pub/sub event broker, allowing clients to subscribe selectively to relevant streams.
10. **Capability-Gated Lua Extensibility:** Guest extensions use an embedded pure-Go Lua VM (`gopher-lua`) with strict capability sandboxing (no WASM).
11. **Durable vs. Ephemeral State Partitioning:** Full execution state, message history, checkpoints, and permissions are stored in SQLite (WAL mode), while active streaming buffers remain in daemon memory.
12. **Radically Low Resource Footprint:** Target **< 20MB idle RSS** and **< 50MB active RSS** for the daemon, with **0% idle CPU**.

---

## 2. Roadmap Overview

```text
┌──────────────────────────────────────────────────────────────────────────────────┐
│                                LOKI ROADMAP (v2)                                 │
└──────────────────────────────────────────────────────────────────────────────────┘
  Phase 0: Foundation & Core Skeleton (v0.1.0)
    │  ├── Go workspace & modular package scaffolding (per v2 package layout)
    │  ├── Cross-platform IPC transport (Unix Sockets & Windows Named Pipes)
    │  └── Length-prefixed framed JSON protocol & handshake
    ▼
  Phase 1: MVP Daemon, Lazy Tools & CLI Client (v0.2.0 – v0.3.0)
    │  ├── Background daemon lifecycle & auto-spawn supervisor
    │  ├── In-memory event broker with wildcard subscriptions
    │  ├── Session engine & ReAct agent loop (goroutine per active session)
    │  ├── Anthropic LLM provider with ephemeral prompt caching breakpoints
    │  ├── Lazy retrieval & editing tools (Read, Glob, Grep/ripgrep, List, Edit, Write, Bash)
    │  ├── Ingestion output truncation gate (500 lines / 40KB cap)
    │  ├── Context manager with AGENTS.md project loader & auto-compaction
    │  ├── SQLite persistence (WAL mode, CGO-free) & artifact disk store
    │  └── Minimal terminal CLI thin client with live markdown streaming
    ▼
  Phase 2: Multi-Client Multiplexing, MCP & Lua Extensibility (v0.4.0 – v0.6.0)
    │  ├── Multi-client simultaneous session attachment & live rehydration
    │  ├── Detached execution & graceful re-attachment (in-memory ring buffer)
    │  ├── Shared MCP manager (single instance per server across sessions)
    │  ├── Tool danger classification & interactive permission handshake
    │  ├── Embedded Lua runtime (gopher-lua) with capability API bindings
    │  └── CLI session management commands (attach, sessions, kill, logs, compact)
    ▼
  Phase 3: IDE Integrations & Rich Terminal UI (v0.7.0 – v0.8.0)
    │  ├── Interactive Bubble Tea / Lipgloss terminal UI (split-view, virtual scroll, diffs)
    │  ├── Neovim Lua plugin (loki.nvim) via local IPC
    │  └── VS Code extension (loki-vscode) via local IPC
    ▼
  Phase 4: Multi-Agent Orchestration & Web/Remote Interfaces (v0.9.0 – v1.0.0)
    │  ├── Multi-agent coordination (planner, coder, test runner, reviewer subagents)
    │  ├── Workspace file reservation & subagent context isolation
    │  ├── Advanced multi-turn context compaction
    │  └── Local Web dashboard & authenticated remote gateway
    ▼
  Phase 5: Production Hardening, Ecosystem & Scaling (v1.0.0)
    │  ├── Benchmarking & memory optimization (<20MB daemon idle RSS target)
    │  ├── OS packaging (Homebrew, Scoop, AUR, systemd/Windows services)
    │  └── Compact wire protocol evaluation (Protobuf/FlatBuffers if needed)
    ▼
┌──────────────────────────────────────────────────────────────────────────────────┐
│        PARITY TRACK: OPENCODE / PI PARITY & NATIVE EXTERNAL AGENT RUNTIMES       │
└──────────────────────────────────────────────────────────────────────────────────┘
  Phase 6: Multi-Provider Ecosystem, Reasoning & Multimodality (v1.1.0)
    │  ├── Universal LLM providers (OpenAI, Bedrock, Vertex, OpenRouter, Ollama, Groq)
    │  ├── Encrypted credential vault, OAuth flows & live capability/pricing registry
    │  ├── Unified ThinkingLevel controls, reasoning streams & token/cost telemetry
    │  └── Multimodal vision/PDF attachments & terminal clipboard image paste
    ▼
  Phase 7: Tree-Structured Sessions, Time-Travel Undo & Queues (v1.2.0)
    │  ├── Parent-linked session DAG (/tree, /fork, /clone, branch summaries, JSONL I/O)
    │  ├── Shadow Git snapshots, atomic /undo & /redo, and turn-level /diff
    │  └── Mid-run Steering (Enter) vs. Follow-Up Queue (Alt+Enter) semantics
    ▼
  Phase 8: Native LSP, Expanded Tooling, Skills (SKILL.md) & Agent Modes (v1.3.0)
    │  ├── Shared daemon LSP manager (gopls, tsserver, pyright, rust-analyzer + auto diagnostics)
    │  ├── Expanded tools (WebFetch, WebSearch, Patch/Batch, Todo, Question, Formatters, HTTP MCP)
    │  ├── Progressive-disclosure SKILL.md standard & custom slash command templates
    │  └── Build/Plan mode toggle, declarative .loki/agents/*.md & pluggable compaction hooks
    ▼
  Phase 9: Native External Agent Runtimes — LangGraph, A2A, ACP & SDKs (v1.4.0)
    │  ├── Polymorphic AgentRuntime interface in agentd (decouple ReAct from session engine)
    │  ├── First-class LangGraph runtime (local supervised + remote Agent Protocol, interrupts, sync)
    │  ├── Bidirectional ACP (stdio IDE host/agent) & A2A (.well-known/agent.json + JSON-RPC)
    │  └── Non-interactive CI `loki run`, HTTP `loki serve`, NDJSON RPC & Go/TS/Python SDKs
    ▼
  Phase 10: Rich TUI Polish, Extension Packages & Sharing Workflows (v1.5.0)
       ├── Vim editor mode, $EDITOR handoff, theme engine, custom keybindings & @file/#cmd autocomplete
       ├── Extended Lua lifecycle/UI hooks & `loki pkg` shareable bundle manager
       └── Secret-scrubbed `/share`, `/unshare`, `/export`, `/init` wizard & `loki github` CI runner
```

---

## 3. Detailed Phase Breakdown

### Phase 0: Foundation & Core Skeleton

**Objective:** Lay down the Go project architecture, standard tooling, and establish a cross-platform local IPC transport with framed messaging.

#### Milestone 0.1: Project Scaffolding & Tooling

- [x] Initialize Go module (`go.mod`, Go 1.23+) at repository root.
- [x] Implement directory structure matching `docs/DESIGN.md` Section 5.1 (Package Layout):
  ```text
  cmd/
    agentd/             # Daemon entrypoint
    loki/               # CLI thin client entrypoint
  internal/
    daemon/             # Lifecycle, startup, shutdown, PID management
    agent/              # ReAct execution loop, turn orchestration
    session/            # Session lifecycle, state machine, goroutine management
    context/            # Token budget, auto-compaction, Agents.md discovery
    llm/                # Model provider interface and adapters (Anthropic/OpenAI)
    tools/              # Tool registry, dispatch, and built-in tool implementations
    truncation/         # Ingestion output truncation gate
    permission/         # Danger classification, approval handshake
    mcp/                # MCP client manager, tool discovery
    process/            # Subprocess spawn-and-die, process group isolation
    events/             # In-memory pub/sub broker
    ipc/                # Transport abstraction (Unix sockets, Windows named pipes)
    protocol/           # Wire framing, envelope encoding, versioning
    persistence/        # SQLite operations, schema migrations, artifact disk store
    config/             # Configuration loading, permission policies
  plugins/
    api/                # Capability API contracts for guest plugins
    lua/                # Embedded gopher-lua VM, capability export bindings
  pkg/
    client/             # Public client SDK for IDE extensions and external tools
  ```
- [x] Configure structured logging with standard library `log/slog`.
- [x] Configure configuration management (JSON/TOML loader with OS-specific default paths: `~/.config/loki/` on Linux/macOS, `%APPDATA%\Loki\` on Windows).
- [x] Set up GitHub Actions CI with cross-platform matrix testing (`ubuntu-latest`, `macos-latest`, `windows-latest`).

#### Milestone 0.2: Cross-Platform IPC Transport Layer

- [x] Define abstract transport interfaces:
  ```go
  type Transport interface {
      Listen(addr string) (net.Listener, error)
      Dial(addr string) (net.Conn, error)
  }
  ```
- [x] Implement Unix Domain Socket transport for Linux and macOS (`$XDG_RUNTIME_DIR/loki/agentd.sock` or `~/.loki/agentd.sock`) with POSIX permission checks (`0600`).
- [x] Implement Windows Named Pipe transport (`\\.\pipe\loki-agentd-<username>`) with secure DACLs (restricted to current user token).
- [x] Implement length-prefixed message framing layer:
  - 4-byte big-endian payload length header.
  - JSON-encoded message envelope: `version`, `id`, `type`, `payload`, `timestamp`.
  - Handle partial reads, write buffering, and frame reassembly.
- [x] Write integration test verifying bidirectional streaming and 10,000 framed message exchanges across Unix sockets and Windows pipes.

---

### Phase 1: MVP Daemon, Lazy Tools & CLI Client

**Objective:** Deliver an end-to-end coding agent using the Claude Code lazy retrieval model: a background `agentd` daemon that handles a session, streams LLM completions with prompt caching, executes on-demand search and edit tools, truncates bloated output, persists data in SQLite, and communicates with a minimal terminal CLI client.

#### Milestone 1.1: Daemon Lifecycle & Auto-Spawn Supervisor

- [x] Implement `agentd` background process management:
  - PID file management with stale lock detection (`~/.loki/agentd.pid`).
  - Graceful shutdown on `SIGINT`/`SIGTERM` closing active sessions and flushing DB.
- [x] Implement client auto-spawn supervisor in `loki` CLI:
  - Client attempts IPC connection.
  - If daemon is not running, client launches `agentd` detached as a background subprocess, polls socket availability with exponential backoff (up to 3 seconds), and completes handshake.

#### Milestone 1.2: Multiplexed Event Broker

- [x] Implement thread-safe in-memory publish/subscribe broker (`internal/events`):
  - Topic/pattern subscription system supporting exact matching (`session.abc123.tool.started`) and wildcards (`session.abc123.*`, `*.delta`).
  - Buffered client subscriber channels with drop/backpressure metrics and slow consumer protection.
- [x] Define canonical core event taxonomy:
  - `session.created`, `session.state_changed`, `session.finished`, `session.failed`, `session.compacted`
  - `message.delta`, `message.completed`
  - `tool.started`, `tool.output`, `tool.completed`, `tool.error`
  - `permission.requested`, `permission.resolved`

#### Milestone 1.3: Session Engine & ReAct Agent Loop

- [x] Implement session state machine (`internal/session`):
  - States: `Idle`, `Running`, `Executing`, `AwaitingPermission`, `Terminated`.
  - Dedicated goroutine per active session. Idle sessions consume zero CPU.
  - Context cancellation (`context.WithCancel`) tied to stop/abort requests.
- [x] Implement ReAct execution loop (`internal/agent`):
  - Ingests user prompt -> updates context -> calls LLM streaming API.
  - Dispatches `tool_use` blocks to tool executor.
  - Streams `message.delta` and `tool.output` events in real-time.
  - Ingests truncated `tool_result` payloads back into context.
  - Loops until LLM returns `stop_reason: "end_turn"` or error.

#### Milestone 1.4: LLM Provider with Ephemeral Prompt Caching

- [x] Define generic LLM provider interface (`internal/llm`):
  ```go
  type Provider interface {
      StreamChat(ctx context.Context, req ChatRequest) (<-chan StreamChunk, error)
  }
  ```
- [x] Implement Anthropic Claude Messages API adapter:
  - Server-Sent Events (SSE) parser emitting chunks and token counters.
  - **Ephemeral Prompt Caching:** Place `cache_control: {"type": "ephemeral"}` breakpoint on the static prefix (system instructions + tool schemas + `AGENTS.md`).
  - Error recovery: transient network retry with jittered exponential backoff.

#### Milestone 1.5: Lazy Retrieval & Editing Tool Set

- [x] Implement stateless, spawn-and-die built-in tools (`internal/tools`):
  - `ReadTool`: Direct `os.ReadFile` with line slicing (`start_line`, `end_line`), capped at 500 lines or 40KB.
  - `GlobTool`: Fast file pattern matching via `filepath.WalkDir`, capped at 100 results.
  - `GrepTool`: Regex search spawning native `ripgrep` (`rg --json`) as a transient subprocess, capped at 50 matches (file, line, trimmed content). Subprocess terminates in milliseconds.
  - `ListTool`: Directory listing with depth limit and child summary.
  - `EditTool`: Exact string replacement (`old_string` -> `new_string`) with uniqueness validation (errors on 0 or >1 matches) and atomic file writes.
  - `WriteTool`: Atomic file creation and overwrite with automatic directory scaffolding.
  - `BashTool`: Subprocess command execution via `os/exec.CommandContext`, isolated with process groups (`Setpgid` / Windows Job Objects) and configurable execution timeouts.

#### Milestone 1.6: Ingestion Truncation Gate, Context Management & `AGENTS.md`

- [x] Implement output truncation gate (`internal/truncation`):
  - Intercepts all tool stdout/stderr before context insertion.
  - Rules: Max 500 lines, max 40KB. If exceeded, retains first 200 + last 100 lines with `[truncated: N lines omitted]` indicator.
- [x] Implement project context loader (`internal/context`):
  - Discovery hierarchy: `~/.config/loki/AGENTS.md` -> `<repo>/AGENTS.md` -> `<repo>/.loki/AGENTS.md` -> `<cwd>/AGENTS.md` (supports `AGENTS.md`, `Agents.md`, and `agents.md`).
  - Injects parsed guidelines into the cached static system prompt prefix.
- [x] Implement context compaction engine:
  - Token budget tracker with model-specific counters.
  - Auto-compaction: Triggers when session token count reaches 75% of context window capacity.
  - Compaction loop: Pauses agent loop, asks LLM to produce structured summary (goals, files modified, test results, next steps), and compresses history down to `[Cached Prefix] + [Summary] + [Last 2 Turns]`.
  - Manual `/compact` slash command support.

#### Milestone 1.7: SQLite Persistence & Artifact Disk Store

- [x] Embed SQLite engine (using CGO-free `modernc.org/sqlite`).
- [x] Enable WAL mode (`PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000;`).
- [x] Database schema migrations:
  - `sessions` (id, working_dir, git_branch, state, metadata, created_at, updated_at)
  - `messages` (id, session_id, role, content, token_count, created_at)
  - `tool_calls` (id, session_id, message_id, tool_name, input_json, output_text, output_ref, status, exit_code, duration_ms, created_at)
  - `permissions` (id, session_id, tool_name, command, decision, created_at)
  - `compactions` (id, session_id, summary, old_tokens, new_tokens, created_at)
- [x] Artifact disk manager: Tool outputs exceeding 64KB are written to `~/.loki/artifacts/<session_id>/<hash>.txt` and referenced by `output_ref` in SQLite.

#### Milestone 1.8: Minimal Terminal CLI Thin Client (`loki`)

- [x] Implement thin CLI client:
  - Command flags: `loki [prompt]`, `loki --new`, `loki --session <id>`.
  - Connect to `agentd` IPC, authenticate, request or resume session.
  - Live stream rendering of markdown chunks to stdout.
  - Visual indicator for active tools with elapsed runtime.
  - Handle `Ctrl+C`: Send cancellation signal to session without terminating the daemon.

---

### Phase 2: Multi-Client Multiplexing, MCP & Lua Extensibility

**Objective:** Evolve the runtime to support multiple simultaneous thin clients connecting to the same daemon/sessions, detached execution and re-attachment, shared MCP servers, tool danger classification permissions, and an embedded Lua plugin engine.

#### Milestone 2.1: Multi-Client Session Multiplexing & Detached Execution

- [x] Implement client registry in `agentd`:
  - Track active client connections, IDs, and subscribed sessions.
  - Multiple clients can subscribe to the exact same `session_id`.
  - Broadcast session deltas to all subscribed clients concurrently.
- [x] Detached lifecycle:
  - When all clients disconnect from a running session, the session continues uninterrupted in the daemon.
- [x] In-memory ring buffer & session rehydration:
  - Maintain ring buffer of last 100 events per session in memory.
  - Re-attachment protocol: Client sends `session.attach`; daemon responds with catch-up state snapshot from SQLite + recent event ring buffer, then transitions to live stream.
- [x] CLI Session Commands:
  - `loki sessions`: List active and historical sessions, status, and directory.
  - `loki attach <id>`: Attach to a running or completed session.
  - `loki kill <id>`: Abort and cancel a running session.
  - `loki logs <id>`: Print execution transcript and tool events.
  - `loki compact [--focus=<area>]`: Trigger context compaction on active session.
  - `loki status`: Display daemon uptime, active sessions, and memory consumption.

#### Milestone 2.2: Shared MCP (Model Context Protocol) Manager

- [x] Implement central MCP Manager (`internal/mcp`):
  - Read user MCP configuration (`~/.config/loki/mcp.json`).
  - Manage MCP server lifecycles over standard I/O (stdio) and Server-Sent Events (SSE).
  - Single server instance shared across multiple agent sessions (e.g., one GitHub MCP server instance serving Terminal 1 and Neovim).
  - Dynamic tool discovery: Query MCP servers for available tools and register them into the agent tool catalog.
  - Resilient supervision: Automatic restart on server crash with exponential backoff.

#### Milestone 2.3: Centralized Resource Pooling & Memory Management

- [x] Shared LLM Connection Pooling (`internal/llm`):
  - Shared HTTP transport with connection pooling and keep-alive optimization.
- [x] Session Memory Eviction:
  - Inactive session eviction: Sessions idle for >30 minutes have message arrays evicted from heap; rehydrated on demand from SQLite when a client attaches.
  - Memory bounds verification ensuring idle daemon stays strictly under 20MB RSS.

#### Milestone 2.4: Tool Danger Classification & Permission Handshake

- [x] Implement danger classification engine (`internal/permission`):
  - Safe (read-only): `ReadTool`, `GlobTool`, `GrepTool`, `ListTool` -> auto-approved.
  - Workspace-modify: `EditTool`, `WriteTool` -> diff preview generated -> prompt client.
  - Shell execution: `BashTool` categorized via command heuristics (e.g. `go test`, `npm test` auto-approved; `rm`, `git reset`, `npm publish` require prompt).
  - Policy modes: `strict` (always prompt), `workspace` (auto-allow safe commands in project), `trusted` (auto-allow all).
- [x] Interactive Permission Handshake Protocol:
  - Daemon transitions session to `AwaitingPermission` and emits `permission.requested` event with command and justification.
  - Attached clients render interactive approval prompt (`[Allow once] [Allow for session] [Deny]`).
  - Client sends `permission.resolved` event back.
  - Timeout fallback: Auto-deny or pause if no client is attached.

#### Milestone 2.5: Capability-Based Lua Plugin Engine

- [x] Embed pure-Go Lua VM (`github.com/yuin/gopher-lua`). Zero CGO, no WASM overhead.
- [x] Establish strict capability isolation: Lua code has **zero** direct access to Go memory or OS primitives.
- [x] Implement Lua Capability API bindings (`plugins/lua`):
  - `loki.events.on(pattern, callback)`: Listen to daemon events.
  - `loki.ui.notify(message, level)`: Send notifications to attached clients.
  - `loki.tools.register(spec, callback)`: Register custom user tools in Lua.
  - `loki.bash.execute(command)`: Capability-checked shell execution.
- [x] Plugin discovery and loading:
  - Search paths: `~/.config/loki/plugins/*.lua` and `<workspace>/.loki/plugins/*.lua`.
  - Execution step limits (`SetExecutionLimit`) to prevent infinite loops.

---

### Phase 3: IDE Integrations & Rich Terminal UI

**Objective:** Deliver first-class interactive user interfaces across terminal and code editors: a feature-rich Bubble Tea terminal UI, a native Neovim plugin, and a dedicated VS Code extension, all attaching to the same `agentd` backend via local IPC.

#### Milestone 3.1: Rich Terminal User Interface (TUI)

- [x] Build high-performance TUI client using `bubbletea`, `lipgloss`, and `bubbles`:
  - **Split-View Workspace:** Conversation viewport, live tool execution panel, file diff viewer.
  - **Virtual Scrolling:** Viewport rendering handling 50,000+ line outputs without UI lag.
  - **Interactive Diffs:** Syntax-highlighted patch and diff preview before applying `EditTool` modifications.
  - **Command Palette (`Ctrl+P` / `/`):** Quick session switching, tool inspection, model selection.
  - **Interactive Permission Dialogs:** Interactive modal for permission prompts and multi-choice selections.

#### Milestone 3.2: Neovim Integration Plugin (`loki.nvim`)

- [x] Create native Neovim plugin written in Lua:
  - Direct IPC connection to `agentd` via Unix socket / Windows named pipe.
  - Session attachment inside Neovim split buffers.
  - Inline code actions: Send visual selection to Loki as context.
  - Buffer diff review: Apply agent-generated code changes directly into active Neovim buffers with undo history.
  - Floating status window and background task indicator in statusline.

#### Milestone 3.3: VS Code Extension (`loki-vscode`)

- [x] Create VS Code extension (TypeScript):
  - Connects to `agentd` IPC socket.
  - Primary Sidebar Webview for agent chat, session list, and tool streaming.
  - Multi-file diff integration using VS Code's native diff editor.
  - Editor context providers: Send active file, cursor position, diagnostics, and workspace symbols.
  - Status bar item showing daemon state, active sessions, and quick attach menu.

---

### Phase 4: Multi-Agent Orchestration & Web/Remote Interfaces

**Objective:** Coordinate parallel specialized agents under the daemon, implement workspace conflict prevention, and provide an embedded local web dashboard with secure remote access.

#### Milestone 4.1: Multi-Agent Orchestration Engine

- [x] Multi-Agent Coordination Protocol within `agentd`:
  - Role-based subagents:
    - **Planner:** Breaks requirements into dependency graphs and milestones.
    - **Coder:** Implements file edits and structural modifications.
    - **Test Runner:** Executes test suites, analyzes failures, and reports back.
    - **Reviewer:** Validates diffs against security and code quality rules.
  - Subagent lifecycle supervision: Daemon spawns, tracks, cancels, and aggregates subagents.
  - Workspace file reservation: Prevent parallel agents from creating colliding edits on the same file.
  - Inter-agent messaging bus for delegation, handoff, and consensus.

#### Milestone 4.2: Advanced Multi-Turn Context Optimization

- [x] Sliding-window summarization refinements:
  - Subagent context isolation: Subagents run in private, lightweight context windows; only their final artifacts/summaries are merged into the parent session.
  - Pruning redundant tool invocation traces from older conversation turns while keeping error and resolution checkpoints.

#### Milestone 4.3: Local Web Dashboard & Remote Gateway

- [x] Embedded Web Server inside `agentd`:
  - Lightweight embedded HTTP/WebSocket server.
  - Modern web dashboard (React/Svelte compiled into static Go assets with `embed`).
  - View all daemon sessions, active tool executions, system metrics, and memory usage.
- [x] Secure Remote Gateway:
  - Optional TLS/mTLS and bearer token authentication for remote connections.
  - Enable attaching to local `agentd` from mobile devices, remote terminals, or cloud workstations over Tailscale or SSH tunnels.

---

### Phase 5: Production Hardening, Ecosystem & Scaling

**Objective:** Optimize resource consumption to achieve industry-leading performance, stabilize public APIs, and establish cross-platform distribution channels.

#### Milestone 5.1: Performance Profiling & Optimization

- [x] Target verification:
  - Daemon idle footprint: **< 20MB RSS**.
  - Daemon active footprint (1 session): **< 50MB RSS**.
  - Thin CLI client idle footprint: **< 10MB RSS**.
  - IPC round-trip latency: **< 1 millisecond**.
- [x] Verification of spawn-and-die model: Confirm search tools (`GrepTool`, `GlobTool`) leave 0 residual heap bytes upon termination.
- [x] Profile goroutine allocations using `net/http/pprof` and automated 24-hour soak benchmark tests.

#### Milestone 5.2: Compact Wire Protocol Evaluation (Optional)

- [x] Benchmark framed JSON vs. Protocol Buffers / FlatBuffers:
  - If JSON marshaling overhead becomes a bottleneck under high event streaming volume, introduce Protobuf v2 wire protocol with handshake version negotiation.

#### Milestone 5.3: OS Service Integration & Distribution

- [x] Service installation commands:
  - `loki service install` / `uninstall`:
    - Linux: `systemd` user service (`~/.config/systemd/user/agentd.service`).
    - macOS: `launchd` user agent (`~/Library/LaunchAgents/com.loki.agentd.plist`).
    - Windows: Windows Background Service or Startup Task.
- [x] Cross-platform release packaging via GoReleaser:
  - Binaries for Linux (`amd64`, `arm64`), macOS (`darwin/amd64`, `darwin/arm64`), Windows (`windows/amd64`, `windows/arm64`).
  - Package registries: Homebrew tap, Scoop bucket, Arch AUR, Debian `.deb`, RPM `.rpm`.

---

## 3B. Dedicated Parity Plan: OpenCode, Pi & Native External Agent Runtimes

**Strategic Objective:** Achieve 100% functional parity with both **OpenCode** (`anomalyco/opencode`) and **Pi** (`@mariozechner/pi-coding-agent` / `pi-mono`), while introducing first-class native support for **external & graph-based agent runtimes** (starting with **LangGraph**, **A2A**, **ACP**, OpenAI Agents SDK, and custom subprocess runtimes)—without violating Loki's core invariants (`<20MB` idle `agentd` RSS, lazy retrieval, spawn-and-die tools, and client-agnostic IPC).

### Parity Coverage Matrix

| Capability Domain | OpenCode Equivalent | Pi (`pi-coding-agent`) Equivalent | Native External / LangGraph Equivalent | Loki Target Phase |
| :--- | :--- | :--- | :--- | :--- |
| **Multi-Provider & Auth** | 75+ providers, Bedrock/Vertex/Ollama, `/connect` | `pi-ai` unified API, `AuthStorage`, `ModelRegistry` | Passthrough provider env / per-assistant credentials | Phase 6 (6.1) |
| **Reasoning & Cost Stats** | Reasoning toggle, `opencode stats` | `ThinkingLevel` cycling (`Shift+Tab`), token/cost footer | LangGraph usage metadata & trace tokens | Phase 6 (6.2) |
| **Multimodal & Clipboard** | Image/PDF drag & paste | `@image` mentions, CLI images, clipboard paste | Base64/URL multimodal message blocks | Phase 6 (6.3) |
| **Session History & Branching** | Session list, resume, fork | JSONL Tree DAG (`/tree`, `/fork`, `/clone`, branch summary) | LangGraph `thread_id` + `checkpoint_id` time-travel | Phase 7 (7.1), 9.2 |
| **File Snapshots & Undo** | Shadow Git snapshots, `/undo`, `/redo`, `/diff` | File rollback via extensions | State checkpoint rewind synced with workspace snapshot | Phase 7 (7.2) |
| **Live Input Control** | Queue prompt during run | Steer (`Enter` mid-turn) vs. Follow-up (`Alt+Enter`) | LangGraph thread interruption / run queuing | Phase 7 (7.3) |
| **Semantic Code Intelligence** | Built-in multi-language LSP + diagnostics | Extension-based LSP integration | LSP exposed as MCP tools to external agents | Phase 8 (8.1) |
| **Tools & Auto-Formatting** | `webfetch`, `websearch`, `batch`, `todowrite`, `question`, formatters | Lean core + custom extension tools | Loki tools exported via local MCP server | Phase 8 (8.2), 9.2 |
| **Skills & Templates** | `SKILL.md` progressive loading, `.opencode/commands/*.md` | `SKILL.md`, `/skill:<name>`, prompt templates | Shared skill discovery injected into assistant context | Phase 8 (8.3) |
| **Modes, Agents & Compaction** | `plan`/`build` (`Tab`), `.opencode/agents/*.md`, `@subagent` | `before_agent_start`, custom `session_before_compact` | Compiled graphs / A2A specialists as first-class `@agent` targets | Phase 8 (8.4), 9.1 |
| **External & Graph Runtimes** | ACP (`opencode acp`), custom tool plugins | NDJSON `--mode rpc`, TypeScript SDK | Native **LangGraph** (local + Platform), **A2A**, OpenAI Agents SDK | Phase 9 (9.1–9.4) |
| **Headless & Programmatic API** | `opencode run`, `opencode serve` | `pi -p`, `--mode rpc`, `createAgentSession()` SDK | Agent Protocol (`/assistants`, `/threads`, `/runs/stream`) | Phase 9 (9.4) |
| **TUI Polish, Packages & Share** | Themes, Vim/Leader keys, `/share`, `/export`, `/init`, `opencode github` | Themes, `keybindings.json`, `/reload`, `/hotkeys`, `pi install` | Trace links, graph step visualizer, interrupt modal | Phase 10 (10.1–10.3) |

---

### Phase 6: Multi-Provider Ecosystem, Reasoning & Multimodality

**Objective:** Expand Loki from two direct providers (Anthropic, Gemini) into a model-agnostic universal LLM layer matching `pi-ai` and OpenCode's provider catalog, complete with OAuth/encrypted credential management, reasoning level controls, live cost analytics, and multimodal inputs.

#### Milestone 6.1: Universal Provider Adapters, Credential Vault & Model Registry

- [x] Implement `OpenAICompatibleProvider` (`internal/llm/openai.go`):
  - Support both **OpenAI Responses API** (native reasoning summaries & stateful items) and **Chat Completions SSE API** (`stream_options: {"include_usage": true}`).
  - Preconfigured dialect profiles via base URL & header templates: OpenAI, Azure OpenAI, OpenRouter, Groq, Together, Fireworks, DeepSeek, xAI, Mistral, Ollama (with live `/api/tags` local model auto-discovery), vLLM, and LM Studio.
- [x] Implement enterprise cloud adapters (`internal/llm/bedrock.go`, `internal/llm/vertex.go`):
  - AWS Bedrock Converse Stream API using AWS SDK/SigV4 credential chain (`AWS_PROFILE`, STS, SSO).
  - Google Vertex AI Gemini & Anthropic-on-Vertex endpoints using Application Default Credentials (ADC).
- [x] Implement encrypted credential vault & auth CLI (`internal/auth`):
  - Store API keys and OAuth tokens in OS keychain (`keyring` / Windows Credential Manager / macOS Keychain / Secret Service) with encrypted file fallback (`~/.config/loki/auth.json`, mode `0600`).
  - Support multi-profile credentials and interactive login flows (`loki auth login`, `loki auth list`, `loki auth logout`, `/connect` TUI modal).
- [x] Implement offline-first Model Registry (`internal/llm/registry.go`):
  - Embedded default catalog + optional `loki models refresh` sync from `models.dev`-compatible JSON schema; zero background daemon heap overhead when querying inactive models.
  - Track model capabilities (`supports_tools`, `supports_vision`, `supports_thinking`, `supports_prompt_cache`, `context_window`, `max_output_tokens`, `input_cost_per_mtok`, `output_cost_per_mtok`, `cache_read_cost_per_mtok`).
  - Support provider/model failover chains and `LOKI_MODEL` / per-agent overrides (`provider/model-id`).

#### Milestone 6.2: Extended Thinking / Reasoning Traces & Cost Telemetry

- [x] Add unified `ThinkingLevel` parameter (`off`, `minimal`, `low`, `medium`, `high`, `xhigh`) on session config, per-turn requests, and TUI hotkey (`Shift+Tab` or `Ctrl+T` configurable):
  - Map cleanly to Anthropic `thinking.budget_tokens`, Gemini `thinkingConfig.thinkingBudget` / `thinkingLevel`, and OpenAI `reasoning.effort`.
- [x] Extend `llm.StreamChunk`, `events.Broker`, and `protocol.MessageEnvelope`:
  - Add `ChunkThinkingDelta` / `thinking.delta` event stream so thinking traces render in dedicated collapsible panels in TUI, VS Code, Neovim, and Web UI without polluting final assistant prose.
- [x] Implement token & USD cost accounting (`internal/store` + `loki stats`):
  - Persist `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_write_tokens`, `thinking_tokens`, and computed USD cost per message and per session in SQLite.
  - Add `loki stats [--days N] [--project]` CLI command displaying model breakdowns, cache-hit savings, and daily spend (`opencode stats` parity).

#### Milestone 6.3: Multimodal Attachments & Clipboard Pipeline

- [x] Extend `llm.ContentBlock`, `agent.ContentBlock`, and SQLite message blobs to support typed binary attachments (`image/png`, `image/jpeg`, `image/webp`, `image/gif`, `application/pdf`):
  - Automatically encode base64 inline blocks for Anthropic, Gemini (`inlineData`), and OpenAI (`input_image`), and reject cleanly with actionable warnings if the active model lacks vision support.
  - Externalize large attachment payloads (>64KB) via `internal/store/artifacts.go` so daemon RAM stays flat.
- [x] Multi-surface image & file ingestion:
  - CLI positional/flag attachments (`loki -f screenshot.png "fix this layout"`).
  - Prompt `@path/to/image.png` parser across CLI, TUI, Web, and IDE extensions.
  - Transient system clipboard reader in CLI/TUI (`Ctrl+V` / paste event spawns ephemeral OS helper or native clipboard call to capture PNG bytes/file paths and exits immediately).

---

### Phase 7: Tree-Structured Sessions, Time-Travel Undo & Input Queues

**Objective:** Upgrade Loki's linear conversation log into a non-destructive branching DAG (matching Pi's `/tree` and `/fork`), pair it with filesystem shadow Git snapshots for instant `/undo` / `/redo` (matching OpenCode), and support Pi's dual steering vs. follow-up message queues.

#### Milestone 7.1: Session Tree DAG, Branching & Pi JSONL Interop

- [x] Upgrade SQLite session storage schema (`internal/store`):
  - Add `parent_id`, `branch_label`, `entry_type` (`message`, `compaction`, `branch_summary`, `custom`, `snapshot_ref`), and `sessions.head_node_id` pointer.
  - Write idempotent migration preserving existing flat Phase 1–5 sessions as linear chains (`parent_id = prev_id`).
- [x] Implement tree traversal & branch context linearization (`internal/session/tree.go`):
  - Reconstruct active LLM context by walking `head_node_id -> root`, respecting compaction checkpoints and branch summaries along that path.
  - Automatic branch summary generation (optional toggle) when switching between sibling branches so insights from abandoned explorations carry forward concisely.
- [x] Tree UI & CLI/slash commands:
  - `/tree`: Interactive ASCII tree navigator in TUI & Web dashboard showing user prompts, branch points, timestamps, bookmarked labels, and branch folding; select any node to rewind/switch branch non-destructively.
  - `/fork [<node-id>]`: Spin an earlier branch point out into a new independent `session_id`.
  - `/clone`: Duplicate the active branch history into a fresh session.
  - JSONL importer/exporter (`loki session import <file.jsonl>`, `loki session export <id> --format jsonl`) compatible with Pi's session tree format.

#### Milestone 7.2: Shadow Git Snapshots, Atomic `/undo` & `/redo`

- [x] Implement transient shadow Git snapshot engine (`internal/snapshot`):
  - Initialize an isolated bare/shadow git object repository per workspace (`~/.loki/snapshots/<workspace-hash>.git`) using `GIT_DIR` + `GIT_WORK_TREE`—**never touches the user's real `.git/index`, `HEAD`, or commit history**, and honors `.gitignore` / oversized-binary exclusions.
  - Run `git write-tree` / `git read-tree` as spawn-and-die subprocesses (0 residual daemon heap) before and after every turn or file-mutating tool group, storing resulting tree OIDs in SQLite `snapshots` linked to message tree nodes.
- [x] Atomic `/undo`, `/redo`, and `/diff` commands:
  - `/undo [steps]`: Restores modified, deleted, AND newly created files back to the target snapshot state AND simultaneously moves session `head_node_id` back to the pre-turn node (with redo stack preserved!).
  - `/redo [steps]`: Re-applies the undone filesystem snapshot and advances `head_node_id`.
  - `/diff [<node-id>]`: Computes and displays unified colored diffs across all files touched in a turn or across the entire session in TUI / Web / IDE diff panels.
  - Snapshot garbage collection policy (prune unreferenced tree objects older than configurable TTL, e.g. 14 days).

#### Milestone 7.3: Mid-Run Steering & Follow-Up Message Queues

- [x] Extend `agentd` session input pipeline (`internal/session`, `internal/agent`):
  - **Steering Queue (`mode: "steer"`):** Sent via `Enter` while the agent is executing tools or streaming. Delivered at the next tool boundary: after the currently executing tool finishes, remaining queued `tool_use` calls in that assistant turn are marked skipped (`"Interrupted by user steering"`) and the steering message enters context immediately so the model course-corrects without losing session state.
  - **Follow-Up Queue (`mode: "follow_up"`):** Sent via `Alt+Enter`. Held in FIFO order until the current run naturally completes (`end_turn`), then automatically dispatched as the next turn.
- [x] Client UX & Queue Control:
  - Visual queue badge in TUI, VS Code, and Web showing pending steered vs. queued follow-up prompts.
  - `Alt+Up` / `/queue pop` restores queued messages back into the input box for editing; config flag `queue_delivery` (`one-at-a-time` vs `all`).

---

### Phase 8: Native LSP, Expanded Tooling, Skills (`SKILL.md`) & Agent Modes

**Objective:** Give Loki semantic compiler/IDE intelligence via shared LSP servers, complete OpenCode's built-in toolset, implement the open `SKILL.md` progressive-disclosure standard, introduce `plan` vs `build` primary modes with declarative custom agents, and allow pluggable context/compaction hooks.

#### Milestone 8.1: Shared Daemon-Managed LSP Client Engine (`internal/lsp`)

- [x] Implement centralized LSP Manager in `agentd` (mirroring `internal/mcp`'s shared single-instance lifecycle):
  - Auto-discover or load explicit definitions (`~/.config/loki/lsp.json`) for major servers: `gopls`, `typescript-language-server`, `pyright`/`basedpyright`, `rust-analyzer`, `clangd`, `lua-language-server`, `jdtls`.
  - **Resource-Budget Guardrail (Lazy Start & Idle Eviction):** LSP servers ONLY spawn when an active session touches a matching workspace language, share one instance per `(language, workspace_root)` across all clients, and automatically terminate after configurable inactivity (e.g., 15 minutes) so daemon idle memory budget stays intact.
- [x] Expose semantic tools & post-edit feedback loop:
  - `LspTool` supporting `goToDefinition`, `findReferences`, `hover`, `documentSymbol`, `workspaceSymbol`, `goToImplementation`, `incomingCalls`, and `outgoingCalls`.
  - **Automatic Post-Edit Diagnostics:** After `EditTool`, `WriteTool`, or `PatchTool` modifies a file, query `textDocument/publishDiagnostics` / pull diagnostics (bounded wait, e.g. 1.5s) and append newly introduced compiler/type errors directly into the tool result so the agent self-heals immediately.

#### Milestone 8.2: Expanded Tool Catalog, Auto-Formatters & Streamable MCP

- [x] Implement additional stateless built-in tools (`internal/tools`):
  - `WebFetchTool`: Transient HTTP fetch + HTML-to-Markdown/text readability extraction routed through the 500-line / 40KB Ingestion Truncation Gate.
  - `WebSearchTool`: Pluggable search adapter (Tavily, Exa, Brave, DuckDuckGo, or custom MCP/HTTP endpoint).
  - `MultiEditTool` / `PatchTool`: Atomic multi-hunk or multi-file exact-replacement transaction (all-or-nothing rollback on validation failure).
  - `TodoWriteTool` / `TodoReadTool`: Structured session task list persisted in SQLite and synced via `session.todos_updated` events to TUI/VS Code/Web panels.
  - `QuestionTool`: Structured single-select / multi-select clarification prompt emitted to attached clients (matching OpenCode's `question` tool & Antigravity's structured UX).
- [x] Post-edit auto-formatter pipeline (`internal/tools/formatter.go`):
  - Configurable map of file globs -> transient formatter commands (`*.go -> gofmt`, `*.ts,*.tsx -> prettier / biome`, `*.py -> ruff format`, `*.rs -> rustfmt`), executed via spawn-and-die `os/exec` immediately after approved writes.
- [x] Complete MCP parity (`internal/mcp`):
  - Add **Streamable HTTP (`http`)** transport alongside `stdio` and legacy `sse`, plus OAuth 2.1 dynamic client auth & bearer headers for remote MCP servers.
  - Add CLI management (`loki mcp add`, `loki mcp list`, `loki mcp auth`, `loki mcp remove`) and per-agent MCP tool filtering.

#### Milestone 8.3: Progressive-Disclosure Skills (`SKILL.md`) & Slash Command Templates

- [x] Implement Agent Skills loader (`internal/skills`):
  - Full compatibility with the open **`SKILL.md` specification** (YAML frontmatter `name`, `description`, `allowed-tools`, `disable-model-invocation` + Markdown body + relative `scripts/`, `references/`, `assets/`).
  - Discovery paths: `~/.config/loki/skills/`, `~/.agents/skills/`, `~/.claude/skills/`, `<repo>/.loki/skills/`, `<repo>/.agents/skills/`.
  - **Prompt-Cache-Friendly Progressive Disclosure:** Only concise `<available_skills>` (`name`, `description`, `path`) metadata enters the static cached system prompt prefix. Full instructions load on demand when the agent invokes `LoadSkillTool` (or user types `/skill:<name>`).
- [x] Implement Markdown Prompt & Command Templates (`internal/commands`):
  - Discovery paths: `~/.config/loki/commands/*.md`, `<repo>/.loki/commands/*.md`, and `~/.pi/agent/prompts/*.md` compatibility.
  - Template expansion engine supporting `$ARGUMENTS`, positional parameters (`$1..$N`, `$@`), `@filepath` inline file/image inclusion, and `!<command>` dynamic shell context injection.
  - Configurable `agent`, `model`, and `subtask: true` frontmatter so custom commands can dispatch straight into isolated subagents.

#### Milestone 8.4: Primary Modes (`plan`/`build`), Custom Agents & Pluggable Compaction

- [x] Implement Primary Modes (`build` vs. `plan`) toggled instantaneously with `Tab`:
  - **`build` mode:** Full workspace modification & bash access governed by configured permission policy.
  - **`plan` mode:** Read-only & research-focused system prompt override + tool/permission guard denying file writes/mutations outside explicit `.loki/plans/*.md` design docs unless user promotes/approves.
- [x] Declarative Custom Agent Profiles (`.loki/agents/*.md`, `~/.config/loki/agents/*.md`):
  - Frontmatter fields: `name`, `description`, `mode` (`primary` | `subagent` | `all`), `model`, `thinking_level`, `temperature`, `max_steps`, `tools` allow/deny wildcards, `permissions` overrides, `mcp_servers`, and `runtime` (binding either Loki ReAct or an external runtime like LangGraph!).
  - Built-in default subagents: `@explore` (fast read-only codebase scout on lightweight model), `@general` (isolated full-capability worker), `@reviewer` (diff/security auditor), plus interactive parent-child session drill-down in TUI/IDE.
- [x] Pluggable Context Engineering & Compaction Hooks (Pi parity):
  - Expose lifecycle intercepts (`before_agent_start`, `context.transform`, `session_before_compact`) to both Lua plugins (`plugins/lua`) and RPC/SDK extensions.
  - Support custom compaction strategies (topic-aware summarization, custom summarization model override, pinned anchor messages immune to pruning).

---

### Phase 9: Native External Agent Runtimes — LangGraph, A2A, ACP & SDKs

**Objective:** Make `agentd` a **universal runtime host** rather than a single-loop monolith. Support running external and graph-based agents—especially **LangGraph**—natively as first-class sessions or `@mention` subagents, expose Loki over **ACP** and **A2A**, and match Pi/OpenCode's headless CLI, RPC, HTTP server, and SDK modes.

#### Milestone 9.1: Polymorphic `AgentRuntime` Abstraction (`internal/runtime`)

- [x] Decouple `internal/session` from directly owning only `internal/agent.Engine` by introducing a clean driver interface:
  ```go
  type AgentRuntime interface {
      ID() string
      Capabilities() RuntimeCapabilities // streaming, interrupts, time_travel, branching
      StartRun(ctx context.Context, req RunRequest) (<-chan RuntimeEvent, error)
      ResumeInterrupt(ctx context.Context, threadID, interruptID string, payload any) (<-chan RuntimeEvent, error)
      SteerOrCancel(ctx context.Context, threadID string, action ControlAction) error
      InspectState(ctx context.Context, threadID string) (*RuntimeSnapshot, error)
  }
  ```
- [x] Wrap Loki's existing Go ReAct loop as `NativeReActRuntime` (the zero-overhead default).
- [x] Normalize all runtime backends into Loki's existing `internal/events.Broker`, SQLite `store`, and TUI/VS Code/Neovim/Web viewports—so a **LangGraph**, **OpenAI Agents SDK**, **Google ADK**, or **CrewAI** agent streams tokens, node graphs, tool calls, diffs, and approval modals identically in every Loki UI.

#### Milestone 9.2: First-Class Native LangGraph Support (`internal/runtime/langgraph`)

- [x] **Two Seamless Execution Topologies:**
  1. **Local Managed Graph Supervisor (`langgraph.json` / `loki.json`):** Configure local Python (`uv run langgraph dev` / `uvicorn` ASGI worker) or TypeScript (`npx @langchain/langgraph-cli`) projects. `agentd` auto-spawns the local LangGraph server on demand using OS process-group isolation (`Setpgid` / Windows Job Objects), streams stderr logs cleanly via `slog`, and **auto-stops idle graph workers** after inactivity so Python/Node RAM never leaks into idle system footprint.
  2. **Remote LangGraph Platform / Self-Hosted Agent Server:** Attach directly to any remote LangGraph endpoint (`url`, `assistant_id`, bearer/API key from `internal/auth`) using the official **Agent Protocol** REST + SSE specification.
- [x] **Full LangGraph Protocol & Semantic Feature Mapping:**
  - **Assistants Discovery:** Auto-list compiled graphs/assistants (`GET /assistants/search`) as selectable Loki models/agents (`@langgraph:<assistant_id>` or `/agent` picker).
  - **Threads & Checkpointer Synchronization:** Map each Loki `session_id` (and `/fork` branch) cleanly to a LangGraph `thread_id`; expose `checkpoint_id` & `checkpoint_ns` inside Loki's `/tree` view so time-traveling a Loki node can also replay/rewind LangGraph checkpointer state (`POST /threads/{id}/state` / `checkpoint_id` resume).
  - **Multi-Mode SSE Streaming Translation:** Subscribe to `stream_mode: ["messages", "updates", "values", "custom", "events"]`:
    - `messages` deltas -> Loki `message.delta` / `thinking.delta`.
    - `updates` / subgraph node transitions -> new structured `graph.node_started` & `graph.node_finished` events rendered as live graph execution pipelines in TUI/Web/VS Code!
    - `values` / state channel snapshots -> inspectable JSON State Drawer in TUI/Web UI (plus LangSmith trace deep-link if trace metadata is present).
  - **Native `interrupt()` -> Loki Permission & HIL Handshake:** Detect `__interrupt__` payloads mid-run, suspend session into `AwaitingPermission` / `AwaitingInput`, surface rich prompt/choice/edit cards in CLI/TUI/VS Code/Neovim/Web, and send `command: {"resume": <user_decision>}` cleanly back to `/threads/{id}/runs/stream`.
- [x] **Bidirectional Loki Tool Bridge (Embedded MCP Endpoint for External Graphs):**
  - Expose `agentd`'s workspace capabilities (`Read`, `Glob`, `Grep`, `Edit`, `Write`, `Bash`, `LspTool`) over a local authenticated MCP server URL (`http://127.0.0.1:<ephemeral-port>/mcp`) that spawned LangGraph Python/JS agents can mount automatically.
  - Result: **LangGraph Python/TS agents gain Loki's zero-index lazy retrieval, 500-line output truncation gate, interactive permission prompts, and shadow Git `/undo` safety automatically!**

#### Milestone 9.3: Bidirectional ACP (Agent Client Protocol) & A2A Integration

- [x] **Loki as an ACP Server (`loki acp`):**
  - Implement JSON-RPC 2.0 over `stdio` compliant with the open **Agent Client Protocol** (`initialize`, `session/new`, `session/load`, `session/prompt`, `session/cancel`, `session/update`, `session/request_permission`).
  - Bridges directly to `agentd` over local IPC so **Zed**, JetBrains IDEs, Emacs, and ACP-compatible editors connect natively while still sharing Loki's persistent sessions and MCP pool.
- [x] **Loki as an ACP & A2A Host (`internal/runtime/a2a`, `internal/runtime/acp`):**
  - Discover external agents via standard **A2A Agent Cards** (`/.well-known/agent.json`) and A2A JSON-RPC task/artifact streaming (supporting Google ADK, OpenAI Agents SDK A2A wrappers, CrewAI, AutoGen, and remote LangGraph `/a2a/{assistant_id}` endpoints).
  - Integrate external ACP/A2A runtimes with `internal/orchestrator` so a parent Loki planner can coordinate native Go subagents + LangGraph + A2A specialists behind unified workspace file reservations (`internal/orchestrator/reservations.go`).

#### Milestone 9.4: Headless CI, HTTP Agent Server, NDJSON RPC & Multi-Language SDKs

- [x] **Headless One-Shot & CI Mode (`loki run` / `loki -p`):**
  - `loki run "<prompt>" [--agent <name>] [--model <id>] [--file <path>...] [--format text|json] [--attach <url>] [--session <id>]` matching both `opencode run` and `pi -p`.
  - Clean structured exit codes, stdin piping (`git diff | loki run "review this"`), and NDJSON event output for CI/CD automation.
- [x] **Headless HTTP / Agent Protocol Server (`loki serve` / `agentd --http`):**
  - Expose OpenAPI-documented REST + SSE endpoints covering both OpenCode-style session routes AND Agent Protocol `/assistants`, `/threads`, `/runs` routes with bearer/mTLS auth (`internal/web`).
- [x] **Pi-Compatible Stdio NDJSON RPC Mode (`loki --mode rpc`):**
  - Accept line-delimited JSON commands (`prompt`, `steer`, `follow_up`, `abort`, `compact`, `get_state`, `set_model`, `new_session`, `switch_branch`) over stdin and emit structured JSON events over stdout so editors or custom wrappers can embed Loki in any language.
- [x] **First-Class Client SDKs:**
  - Harden Go `pkg/client` for embedded & daemon-attached usage (matching `createAgentSession()` ergonomics).
  - Add lightweight zero-dependency TypeScript (`sdk/typescript`) and Python (`sdk/python`) client packages targeting `agentd` HTTP/IPC/RPC.

---

### Phase 10: Rich TUI Polish, Extension Packages & Sharing Workflows

**Objective:** Complete the end-user craft across terminal UX, customizable themes/keybindings, shareable plugin packages, and team/GitHub workflows so Loki feels as cohesive and hackable as both Pi and OpenCode.

#### Milestone 10.1: Next-Gen TUI Ergonomics, Vim Mode, Themes & Keybindings

- [x] **Full Vim Keybinding Mode & External `$EDITOR` Integration:**
  - Optional `vim` modal input editor (`INSERT` / `NORMAL` / `VISUAL`, `hjkl`, motions, operators) + `Ctrl+X Ctrl+E` (or `/editor`) to compose large prompts in `$EDITOR` (`nvim`, `code --wait`, `notepad`) and pull contents cleanly back on save/close.
- [x] **Live Theme Engine (`internal/tui/themes.go`):**
  - Built-in theme pack (Tokyo Night, Catppuccin Mocha/Latte, Gruvbox, Dracula, Nord, One Dark, Solarized, System ANSI) + custom JSON/TOML themes (`~/.config/loki/themes/*.json` with variable inheritance matching Pi/OpenCode).
  - `/themes` interactive live-preview switcher & `/reload` hot-reload without restarting `agentd`.
- [x] **Customizable Keybindings & Leader Workflows:**
  - Load user overrides from `~/.config/loki/keybindings.json` supporting OpenCode leader chords (`Ctrl+X ...`) and Pi shortcuts (`Ctrl+L` model selector, `Shift+Tab` mode/thinking cycle, `Ctrl+O` toggle collapsible tool/thinking bodies, `Ctrl+R` fuzzy session search, `Escape` abort).
  - `/hotkeys` modal rendering active bindings cleanly.
- [x] **Interactive Autocomplete & Rich Session Widgets:**
  - Real-time fuzzy popup completions in input box for `/` slash commands + templates, `@` workspace files + agents/subagents + MCP resources + LangGraph assistants.
  - Persistent status footer showing active agent mode (`BUILD` / `PLAN` / `LANGGRAPH`), active model + thinking level, context window bar (`%` used + tokens), and cumulative session USD cost.
  - Live Graph / Multi-Agent Pipeline visualizer widget when running `LangGraphRuntime` or `internal/orchestrator`.

#### Milestone 10.2: Shareable Package Manager (`loki pkg`) & Extended Lua Extension API

- [x] Expand `plugins/api` & `plugins/lua` for complete OpenCode/Pi parity:
  - Lifecycle & pipeline hooks: `before_agent_start`, `context.transform`, `session.before_compact`, `tool.execute.before` (can rewrite args or short-circuit), `tool.execute.after` (post-process/redact output), `session.tree.before_branch`.
  - UI & command registration: `loki.commands.register(name, opts, fn)`, `loki.tui.register_widget(...)`, `loki.themes.register(...)`, custom interactive dialogs.
  - Custom runtime registration: allow Lua plugins or manifest descriptors to wire local HTTP/NDJSON external agents into `internal/runtime`.
- [x] Implement declarative Package Manager (`loki pkg` / `loki install`):
  - Install, update, pin, list, and remove community/team extension bundles from Git URLs, tarballs, or local directories (`--global` vs `--project` in `.loki/packages.json`).
  - A single package can bundle `SKILL.md` directories, `.loki/agents/*.md`, `.loki/commands/*.md`, `plugins/*.lua`, themes, and `langgraph.json` templates—with explicit capability summary displayed before activation.

#### Milestone 10.3: Sharing, Onboarding (`/init`, `/connect`) & CI/GitHub Automation

- [x] **Privacy-Safe Session Sharing (`/share`, `/unshare`, `/export`):**
  - `/export [path] [--format md|html|jsonl]`: Generate clean Markdown, standalone single-file dark/light HTML transcript (no external CDN deps), or Pi-compatible JSONL.
  - `/share` & `/unshare`: Mandatory secret/credential scrubbing pass (API keys, JWTs, high-entropy tokens, `.env` values) before publishing to configured share backend (local web gateway permalink, GitHub Gist, S3/R2, or custom team endpoint) with instant revocation via `/unshare`.
- [x] **Guided Onboarding (`/init`, `/connect`):**
  - `/init`: Scans workspace build files (`go.mod`, `package.json`, `pyproject.toml`, `Cargo.toml`, `langgraph.json`) using lazy read tools and drafts/updates tailored `AGENTS.md`.
  - `/connect`: Interactive terminal/UI wizard for provider API keys, OAuth login, Ollama endpoint verification, and optional LangGraph server registration.
- [x] **GitHub CI & PR Automation (`loki github`):**
  - `loki github install` generates `.github/workflows/loki.yml` allowing `@loki` mentions in PR comments and issues to execute `loki run` headlessly inside CI, run tests, commit fixes/patches, and post structured PR review comments.

---

## 4. Architecture & Package Alignment Matrix

| Package Path           | Primary Subsystem      | Corresponding Milestone | Key Responsibilities                                                              |
| :--------------------- | :--------------------- | :---------------------- | :-------------------------------------------------------------------------------- |
| `cmd/agentd`           | Daemon Entrypoint      | 0.1, 1.1                | Process bootstrap, CLI flags, signal handling, graceful shutdown                  |
| `cmd/loki`             | Thin CLI Client        | 0.1, 1.8, 3.1           | User input parsing, auto-spawn supervisor, terminal streaming, TUI                |
| `internal/daemon`      | Lifecycle Supervision  | 1.1, 5.3                | PID management, OS service integration, client connection listener                |
| `internal/agent`       | ReAct Execution Loop   | 1.3, 4.1                | Turn orchestration, tool dispatch, model streaming, cancellation                  |
| `internal/session`     | Session Engine         | 1.3, 2.1, 4.1           | Session state machine, goroutine supervision, multi-agent coordination            |
| `internal/context`     | Context Manager        | 1.4, 1.6, 4.2           | Token budget tracking, auto-compaction, Agents.md discovery & injection           |
| `internal/llm`         | Model Client           | 1.4, 2.3                | Provider adapters (Claude Messages API), ephemeral prompt caching                 |
| `internal/tools`       | Tool Execution         | 1.5, 2.2                | Tool catalog, built-ins (`Read`, `Glob`, `Grep`, `List`, `Edit`, `Write`, `Bash`) |
| `internal/truncation`  | Output Truncation Gate | 1.6                     | Line/byte caps (500 lines / 40KB) on tool outputs prior to context entry          |
| `internal/permission`  | Permission Gate        | 2.4                     | Danger classification, command heuristics, interactive approval handshake         |
| `internal/process`     | Subprocess Manager     | 1.5                     | Spawn-and-die process execution, process group killing, output capture            |
| `internal/mcp`         | MCP Manager            | 2.2                     | MCP client lifecycle (stdio/SSE), tool registration, connection sharing           |
| `internal/events`      | Event Broker           | 1.2, 2.1                | Fan-out pub/sub broker, wildcard topic filtering, subscriber buffers              |
| `internal/ipc`         | Local Transport        | 0.2                     | Unix domain socket & Windows named pipe implementations                           |
| `internal/protocol`    | Wire Protocol          | 0.2, 5.2                | Length-prefixed framed JSON encoding/decoding, version negotiation                |
| `internal/persistence` | SQLite Storage         | 1.7                     | Schema migrations, session/message records, artifact disk manager                 |
| `internal/config`      | Configuration          | 0.1, 1.6, 2.4           | Config file loader, permission rules, Agents.md search order                      |
| `plugins/api`          | Plugin Interface       | 2.5                     | Capability API contracts for guest Lua plugins                                    |
| `plugins/lua`          | Lua Runtime            | 2.5, 8.4, 10.2          | Embedded `gopher-lua` VM, capability export bindings, hook runner                 |
| `pkg/client`           | Public Client SDK      | 2.1, 3.2, 3.3, 9.4      | Go client library for third-party tools, IDEs, and external integrations          |
| `internal/auth`        | Credential Vault       | 6.1                     | OS keychain + encrypted `auth.json` profiles, OAuth tokens, Bedrock/Vertex auth   |
| `internal/snapshot`    | Shadow Git Snapshots   | 7.2                     | Isolated shadow Git object store for atomic `/undo`, `/redo`, and `/diff`         |
| `internal/lsp`         | Shared LSP Manager     | 8.1                     | Lazy-started, idle-evicted language servers, semantic tools, post-edit diagnostics |
| `internal/skills`      | Agent Skills Loader    | 8.3                     | Progressive-disclosure `SKILL.md` discovery & command template expansion          |
| `internal/runtime`     | External Agent Bridge  | 9.1, 9.2, 9.3           | Polymorphic `AgentRuntime`, LangGraph Agent Protocol, A2A, and ACP adapters       |
| `sdk/typescript`       | TypeScript Client SDK  | 9.4                     | Lightweight TS/Node client targeting `agentd` HTTP/SSE and NDJSON RPC             |
| `sdk/python`           | Python Client SDK      | 9.4                     | Lightweight Python client + LangGraph helper bridge for `agentd`                  |

---

## 5. Technical Risk Analysis & Mitigation Matrix

| Risk Category                        | Potential Issue                                                                                 | Impact | Mitigation Strategy                                                                                                                                               |
| :----------------------------------- | :---------------------------------------------------------------------------------------------- | :----- | :---------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Output Context Flooding**          | Large command outputs (e.g. `go test ./...` with 50k lines) quickly exhaust LLM context window. | High   | Enforce mandatory Truncation Gate at ingestion: cap outputs at 500 lines / 40KB, preserving the first 200 and last 100 lines.                                     |
| **Edit Hallucination / Alignment**   | LLMs struggle to produce valid unified diffs or correctly apply patches on large files.         | High   | Use `EditTool` with exact string replacement (`old_string` -> `new_string`) and uniqueness validation (fail on 0 or >1 matches).                                  |
| **Event Replay / Re-attachment Gap** | A client attaching mid-stream might miss critical state or receive duplicate deltas.            | High   | Combine SQLite durable history with an in-memory ring buffer (last 100 events) in `agentd`. Send catch-up snapshot followed by live event cutover.                |
| **Orphaned Subprocesses**            | Long-running shell commands or MCP servers leak if the daemon or client crashes.                | Medium | Use OS process group isolation (`Setpgid` on Unix, Job Objects on Windows) to terminate all descendant processes on timeout or cancellation.                      |
| **SQLite Concurrency Contention**    | Multiple parallel agents and clients writing simultaneously could cause `SQLITE_BUSY`.          | Medium | Configure WAL mode (`PRAGMA journal_mode=WAL`), set busy timeouts to 5000ms, and dedicate a single serialized writer queue in Go.                                 |
| **Lua Execution Starvation**         | Buggy user Lua plugins running infinite loops or consuming excessive memory.                    | Low    | Configure `SetExecutionLimit` step trap in `gopher-lua` to preempt infinite loops and enforce memory bounds per VM instance.                                      |
| **Daemon Resource Creep**            | Over time, long-running daemons accumulate excessive memory from historical sessions.           | High   | Evict inactive session message arrays from heap after 30 minutes of idle time. Reload on-demand from SQLite when attached. Transient tools leave 0 bytes on heap. |
| **LSP / Managed Graph RAM Bloat**    | Language servers (`gopls`, `tsserver`) or local Python LangGraph workers consume 200MB–1GB+ RAM. | High   | Strict lazy-start only on demand, single shared instance per `(kind, workspace)`, and aggressive idle shutdown TTL (15 min) + OS process-group kill so `agentd` itself stays <20MB idle. |
| **Shadow Snapshot Disk Growth**      | Frequent pre/post-turn Git snapshots in large repos could grow `.loki/snapshots` rapidly.       | Medium | Honor `.gitignore`, enforce max single-file size threshold (e.g., 5MB) for snapshots, share deduplicated Git blob/tree objects, and run automatic TTL pruning (`git gc`). |
| **External Runtime Hang / Divergence** | Remote/local LangGraph or A2A servers may stall mid-interrupt or emit incompatible event schemas. | High   | Isolate behind `AgentRuntime` circuit breakers/timeouts, bind `interrupt()` directly to `AwaitingPermission` recovery paths, and degrade unmapped events into inspectable JSON logs. |
| **Secret Exposure in `/share`**      | Publishing shared transcripts could inadvertently leak `.env` keys, bearer tokens, or credentials. | High   | Mandatory multi-pass secret scanner (known provider prefixes, JWTs, connection strings, Shannon entropy filter) + interactive redaction diff review prior to upload. |

---

## 6. Definition of Done (DoD) & Quality Gates

Every milestone must satisfy the following criteria prior to merging and release:

1. **Unit & Package Testing:** Minimum 80% line test coverage on core packages (`internal/ipc`, `internal/protocol`, `internal/session`, `internal/permission`, `internal/events`, `internal/truncation`).
2. **Deterministic Concurrency:** All multithreaded and channel-based code must pass tests with the Go race detector enabled (`go test -race ./...`).
3. **Cross-Platform Verification:** Automated green CI runs on Ubuntu (x86_64), macOS (ARM64 & x86_64), and Windows (x86_64).
4. **Detachment & Rehydration Integrity:** Integration test demonstrating client disconnect during an active task, followed by successful re-attachment and output verification.
5. **Memory Footprint Budget:** Daemon idle RSS must remain strictly **< 20MB** verified across 24-hour soak tests.
6. **Zero Search Tool Leakage:** Automated verification ensuring `GrepTool` and `GlobTool` executions return all memory to the OS immediately after completion.
7. **Undo & Snapshot Integrity (Parity Track):** Integration tests proving `/undo` and `/redo` restore exact workspace bytes (created, edited, deleted files) AND session tree `head_node_id` without altering user `.git` staging/HEAD.
8. **External Runtime & LangGraph Conformance (Parity Track):** End-to-end integration test executing a multi-node LangGraph workflow with streaming updates, mid-graph `interrupt()` -> interactive approval -> `Command(resume=...)` completion, and checkpoint rewind.
9. **Protocol & Headless Compatibility (Parity Track):** Automated conformance tests for ACP (`loki acp`), Pi NDJSON RPC (`--mode rpc`), and CI exit-code stability (`loki run`).

---

## 7. Versioning & Milestone Timeline

| Version    | Codename    | Target Milestones       | Primary Deliverable                                         | Exit Criteria                                                           |
| :--------- | :---------- | :---------------------- | :---------------------------------------------------------- | :---------------------------------------------------------------------- |
| **v0.1.0** | _Spine_     | Phase 0 (0.1, 0.2)      | Go skeleton, IPC transport layer, framed protocol           | Cross-platform IPC benchmark passes 10k messages without error          |
| **v0.2.0** | _Spark_     | Phase 1 (1.1 – 1.5)     | Single-session daemon, prompt caching, lazy retrieval tools | `agentd` streams Claude responses, runs ripgrep search & exact edits    |
| **v0.3.0** | _Anchor_    | Phase 1 (1.6 – 1.8)     | Truncation gate, context compaction, AGENTS.md, SQLite, CLI | Full conversation survives client restart; auto-compaction functions    |
| **v0.4.0** | _Multiplex_ | Phase 2 (2.1, 2.3)      | Multi-client attachment, detached execution, idle eviction  | Two terminal clients stream same session simultaneously; idle RAM <20MB |
| **v0.5.0** | _Sentry_    | Phase 2 (2.2, 2.4)      | Shared MCP manager, permission handshake protocol           | Single MCP server shared; risky shell/edit tools prompt for approval    |
| **v0.6.0** | _Script_    | Phase 2 (2.5)           | Capability-based embedded Lua plugin engine                 | Lua plugin intercepts events and registers custom tool                  |
| **v0.7.0** | _Canvas_    | Phase 3 (3.1)           | Rich interactive Bubble Tea terminal UI (TUI)               | Split-view TUI with virtual scroll, diffs, and interactive modals       |
| **v0.8.0** | _Bridge_    | Phase 3 (3.2, 3.3)      | First-party Neovim and VS Code plugins                      | Neovim & VS Code attach to `agentd` and apply buffer diffs via IPC      |
| **v0.9.0** | _Legion_    | Phase 4 (4.1, 4.2)      | Multi-agent coordination, workspace reservation             | Parallel coder and tester agents collaborate on task                    |
| **v1.0.0** | _Omni_      | Phase 4 (4.3) + Phase 5 | Web UI, production hardening, OS packaging                  | Production release; idle daemon <20MB; full platform packaging          |
| **v1.1.0** | _Prism_     | Phase 6 (6.1 – 6.3)     | Universal providers, auth vault, thinking traces, images    | OpenAI/Bedrock/Vertex/Ollama work identically; vision & stats live      |
| **v1.2.0** | _Chronos_   | Phase 7 (7.1 – 7.3)     | Session tree DAG, shadow Git `/undo`/`/redo`, input queues  | `/tree` branching, atomic file+chat `/undo`, steering & follow-up queues |
| **v1.3.0** | _Craft_     | Phase 8 (8.1 – 8.4)     | Shared LSP, full tools, `SKILL.md`, `plan`/`build`, agents  | Post-edit LSP diagnostics, progressive skills, custom `.loki/agents/`   |
| **v1.4.0** | _Nexus_     | Phase 9 (9.1 – 9.4)     | Native LangGraph, A2A, ACP, `run`/`serve`/RPC & SDKs        | Local/remote LangGraph runs with HIL interrupts; Zed ACP & CI headless  |
| **v1.5.0** | _Studio_    | Phase 10 (10.1 – 10.3)  | Vim TUI, themes, `loki pkg`, secret-safe `/share`, GitHub   | Shareable packages, `/share` redaction, theme/keybinding customization  |

---

## 8. Development Workflow & Contribution

- **Branching Strategy:** Feature branches branched from `master` (`feat/<feature-name>`, `fix/<bug-name>`).
- **Code Standards:** Strictly formatted with `gofmt`, checked with `golangci-lint` (including `govet`, `staticcheck`, `errcheck`, and `gosec`).
- **Documentation Updates:** Any architectural changes must be reflected in `docs/DESIGN.md` and tracked in `docs/roadmap.md`.

---

## 9. Hardening & UX Polish Roadmap (Phase 11)

### Milestone 11.1: Core IPC, Streaming & CLI Foundation

- [x] **Unify Daemon Socket Discovery:** Expose `loki socket-path` and `LOKI_SOCKET_PATH` override; update VS Code (`ipcClient.ts`) and Neovim (`init.lua`) to resolve canonical socket/named-pipe paths dynamically with platform-accurate fallbacks (`$XDG_RUNTIME_DIR/loki/agentd.sock`, `\\.\pipe\loki-agentd-<username>`).
- [x] **Fix CLI Flag Parsing & Help:** Migrate `cmd/loki` to Cobra (`cmd/loki/cli.go`) so flags work after positional arguments (`loki run "prompt" --format json`), with per-command `--help`, `--version`, examples, and shell completion.
- [x] **Eliminate Dropped Streaming Events:** Replace silent 64-slot channel drops in `internal/client/client.go` with a bounded overflow queue + `eventPump`, `seq_id` tracking (`LastSeqID`), and explicit `events.dropped` notifications.
- [x] **Client Reconnection & RPC Timeouts:** Add per-call RPC timeouts, periodic `ping` heartbeats, and exponential-backoff reconnection in VS Code (`ipcClient.ts`) and Neovim (`ipc.lua`).

### Milestone 11.2: Reliability Feedback, Diagnostics & Auth UX

- [x] **Daemon Diagnostics & Logs (`loki doctor`, `loki logs daemon`):** Verify config validity, active credential source (CLI env vs `.env` vs `auth.json` vault), provider readiness before running prompts, `agentd` socket reachability + `ping`, and tail `~/.loki/agentd.log`.
- [x] **Interactive Credential UX (`loki auth login`, `loki auth status`):** Support masked terminal API key input (`golang.org/x/term`) instead of exposing keys in `argv`, and report active credential sources per provider.
- [x] **Guided First-Run Setup (`loki setup`):** Interactive onboarding covering provider credentials, default model selection, `AGENTS.md` generation, MCP check, and IPC smoke test.

### Milestone 11.3: TUI & Terminal UX Polish

- [ ] **Consistent Error Surfacing & Predictable Interrupts (`internal/tui/model.go`):** Surface RPC errors (`SendPrompt`, mode switches, branch operations) inline with retry guidance, and distinguish `Esc` (cancel active turn) from `Ctrl+C` (confirm before quitting when active).
- [ ] **Terminal Markdown & Session Discovery:** Add incremental terminal markdown rendering alongside `internal/tui/diff.go`, and upgrade `loki sessions` / `loki attach` with relative timestamps, workspace/branch labels, active markers, and interactive selection.
- [ ] **Destructive Action Confirmations:** Add confirmation prompts and preview summaries for `kill`, `undo`/`redo`, and `export`/`share`.

### Milestone 11.4: Editor Parity (VS Code & Neovim)

- [ ] **VS Code Extension (`editors/vscode/loki-vscode`):** Wire `loki.sendContext` in `contextProvider.ts` to attach file/selection/diagnostics to prompts, add Accept/Reject/Apply controls in `diffProvider.ts`, and upgrade `sidebarProvider.ts` with session switching, cancel button, model/mode controls, permission approvals, and markdown/copy actions.
- [ ] **Neovim Plugin (`editors/nvim/loki.nvim`):** Add daemon auto-spawn, session picker (`vim.ui.select`), cancel/queue controls, permission prompt UI, diff accept/reject, and configurable keymaps/split options.

### Milestone 11.5: Documentation & Feature Matrix

- [ ] **Practical User Documentation (`README.md`):** Add installation steps, working-today feature matrix, Windows named-pipe vs Unix socket notes, `.env` / `auth` priority, VS Code & Neovim setup, and troubleshooting with `loki doctor`.
