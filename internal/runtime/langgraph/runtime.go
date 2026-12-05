package langgraph

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	agentrt "github.com/lokeshgoel177/loki/internal/runtime"
)

// Config configures local managed or remote LangGraph Agent Protocol execution.
type Config struct {
	BaseURL           string        `json:"base_url"`
	AssistantID       string        `json:"assistant_id"`
	APIKey            string        `json:"api_key,omitempty"`
	LocalCommand      string        `json:"local_command,omitempty"`
	LocalArgs         []string      `json:"local_args,omitempty"`
	WorkingDir        string        `json:"working_dir,omitempty"`
	LangGraphJSONPath string        `json:"langgraph_json_path,omitempty"`
	IdleTimeout       time.Duration `json:"idle_timeout,omitempty"`
	HTTPClient        *http.Client  `json:"-"`
}

// AssistantInfo summarizes a compiled graph exposed by LangGraph Agent Server.
type AssistantInfo struct {
	AssistantID string         `json:"assistant_id"`
	GraphID     string         `json:"graph_id"`
	Name        string         `json:"name"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

// Runtime implements agentrt.AgentRuntime natively against LangGraph's Agent Protocol
// (supporting both managed local LangGraph servers and remote LangGraph Platform).
type Runtime struct {
	cfg        Config
	httpClient *http.Client

	mu       sync.Mutex
	cmd      *exec.Cmd
	lastUsed atomic.Int64
}

// NewRuntime constructs a LangGraph AgentRuntime adapter.
func NewRuntime(cfg Config) *Runtime {
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 15 * time.Minute
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{}
	}
	rt := &Runtime{
		cfg:        cfg,
		httpClient: client,
	}
	rt.touch()
	return rt
}

func (r *Runtime) ID() string { return "langgraph" }

func (r *Runtime) Capabilities() agentrt.RuntimeCapabilities {
	return agentrt.RuntimeCapabilities{
		Streaming:  true,
		Interrupts: true,
		TimeTravel: true,
		Branching:  true,
		GraphNodes: true,
	}
}

func (r *Runtime) touch() {
	r.lastUsed.Store(time.Now().UnixNano())
}

// EvictIdle shuts down a locally spawned LangGraph worker process when unused beyond IdleTimeout.
func (r *Runtime) EvictIdle() bool {
	if time.Since(time.Unix(0, r.lastUsed.Load())) < r.cfg.IdleTimeout {
		return false
	}
	return r.StopLocal()
}

// StopLocal terminates any local LangGraph subprocess managed by Loki.
func (r *Runtime) StopLocal() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cmd == nil || r.cmd.Process == nil {
		return false
	}
	_ = r.cmd.Process.Kill()
	_, _ = r.cmd.Process.Wait()
	r.cmd = nil
	return true
}

// EnsureLocalStarted spawns the configured local LangGraph server lazily if not already live.
func (r *Runtime) EnsureLocalStarted(ctx context.Context) error {
	r.touch()
	if strings.TrimSpace(r.cfg.LocalCommand) == "" && strings.TrimSpace(r.cfg.LangGraphJSONPath) == "" {
		return nil // remote endpoint mode
	}
	r.mu.Lock()
	alreadyUp := r.cmd != nil && r.cmd.Process != nil
	r.mu.Unlock()
	if alreadyUp {
		return nil
	}

	command := r.cfg.LocalCommand
	args := append([]string(nil), r.cfg.LocalArgs...)
	if command == "" && r.cfg.LangGraphJSONPath != "" {
		if _, err := os.Stat(r.cfg.LangGraphJSONPath); err != nil {
			return fmt.Errorf("langgraph: missing config %q: %w", r.cfg.LangGraphJSONPath, err)
		}
		command = "uv"
		args = []string{"run", "langgraph", "dev", "--no-browser"}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cmd != nil && r.cmd.Process != nil {
		return nil
	}
	cmd := exec.Command(command, args...)
	if r.cfg.WorkingDir != "" {
		cmd.Dir = r.cfg.WorkingDir
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("langgraph: start local worker %q: %w", command, err)
	}
	r.cmd = cmd

	// Poll /ok up to 3s for local worker readiness.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(r.cfg.BaseURL, "/")+"/ok", nil)
		if resp, err := r.httpClient.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode < 400 {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// ListAssistants queries Agent Protocol POST /assistants/search to discover compiled graphs.
func (r *Runtime) ListAssistants(ctx context.Context) ([]AssistantInfo, error) {
	if err := r.EnsureLocalStarted(ctx); err != nil {
		return nil, err
	}
	resp, err := r.doJSON(ctx, http.MethodPost, "/assistants/search", map[string]any{"limit": 50})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("langgraph: search assistants status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var out []AssistantInfo
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// EnsureThread idempotently creates or reuses a thread_id bound to Loki's session_id.
func (r *Runtime) EnsureThread(ctx context.Context, threadID string) error {
	resp, err := r.doJSON(ctx, http.MethodPost, "/threads", map[string]any{
		"thread_id": threadID,
		"if_exists": "do_nothing",
	})
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("langgraph: ensure thread status %d", resp.StatusCode)
	}
	return nil
}

// StartRun launches a streaming LangGraph run on threadID and normalizes multi-mode SSE events.
func (r *Runtime) StartRun(ctx context.Context, req agentrt.RunRequest) (<-chan agentrt.RuntimeEvent, error) {
	if err := r.EnsureLocalStarted(ctx); err != nil {
		return nil, err
	}
	threadID := req.ThreadID
	if threadID == "" {
		threadID = req.SessionID
	}
	if err := r.EnsureThread(ctx, threadID); err != nil {
		return nil, err
	}
	assistantID := req.AssistantID
	if assistantID == "" || assistantID == "langgraph" {
		assistantID = r.cfg.AssistantID
	}
	if assistantID == "" {
		return nil, errors.New("langgraph: assistant_id is required")
	}

	body := map[string]any{
		"assistant_id": assistantID,
		"input": map[string]any{
			"messages": []map[string]any{{"role": "user", "content": req.Prompt}},
		},
		"stream_mode": []string{"messages", "updates", "values", "custom", "events"},
	}
	if req.CheckpointID != "" {
		body["checkpoint"] = map[string]string{"checkpoint_id": req.CheckpointID}
	}

	return r.streamRun(ctx, threadID, body)
}

// ResumeInterrupt resumes a paused graph execution using Command(resume=payload).
func (r *Runtime) ResumeInterrupt(ctx context.Context, threadID, interruptID string, payload any) (<-chan agentrt.RuntimeEvent, error) {
	r.touch()
	assistantID := r.cfg.AssistantID
	if assistantID == "" {
		return nil, errors.New("langgraph: assistant_id is required to resume interrupt")
	}
	resumeVal := payload
	if interruptID != "" {
		// Standard LangGraph Command(resume=...) works both with direct scalar/obj or map[interruptID]payload.
		resumeVal = payload
	}
	body := map[string]any{
		"assistant_id": assistantID,
		"command": map[string]any{
			"resume": resumeVal,
		},
		"stream_mode": []string{"messages", "updates", "values", "custom", "events"},
	}
	return r.streamRun(ctx, threadID, body)
}

func (r *Runtime) streamRun(ctx context.Context, threadID string, body map[string]any) (<-chan agentrt.RuntimeEvent, error) {
	resp, err := r.doJSON(ctx, http.MethodPost, fmt.Sprintf("/threads/%s/runs/stream", threadID), body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("langgraph: runs/stream status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}

	out := make(chan agentrt.RuntimeEvent, 32)
	go r.consumeSSE(ctx, threadID, resp.Body, out)
	return out, nil
}

func (r *Runtime) SteerOrCancel(ctx context.Context, threadID string, action agentrt.ControlAction) error {
	r.touch()
	switch action.Type {
	case "cancel":
		resp, err := r.doJSON(ctx, http.MethodPost, fmt.Sprintf("/threads/%s/runs/cancel", threadID), map[string]any{})
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
	case "steer":
		if action.Prompt != "" {
			resp, err := r.doJSON(ctx, http.MethodPost, fmt.Sprintf("/threads/%s/state", threadID), map[string]any{
				"values": map[string]any{
					"messages": []map[string]any{{"role": "user", "content": action.Prompt}},
				},
			})
			if err != nil {
				return err
			}
			_ = resp.Body.Close()
		}
	}
	return nil
}

func (r *Runtime) InspectState(ctx context.Context, threadID string) (*agentrt.RuntimeSnapshot, error) {
	r.touch()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(r.cfg.BaseURL, "/")+"/threads/"+threadID+"/state", nil)
	if err != nil {
		return nil, err
	}
	r.applyHeaders(req)
	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("langgraph: inspect state status %d", resp.StatusCode)
	}
	var parsed struct {
		Values     map[string]any `json:"values"`
		Next       []string       `json:"next"`
		Checkpoint struct {
			CheckpointID string `json:"checkpoint_id"`
		} `json:"checkpoint"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	return &agentrt.RuntimeSnapshot{
		ThreadID:     threadID,
		CheckpointID: parsed.Checkpoint.CheckpointID,
		NextNodes:    parsed.Next,
		Values:       parsed.Values,
	}, nil
}

func (r *Runtime) doJSON(ctx context.Context, method, path string, body any) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	url := strings.TrimRight(r.cfg.BaseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	r.applyHeaders(req)
	return r.httpClient.Do(req)
}

func (r *Runtime) applyHeaders(req *http.Request) {
	if r.cfg.APIKey != "" {
		req.Header.Set("X-Api-Key", r.cfg.APIKey)
		req.Header.Set("Authorization", "Bearer "+r.cfg.APIKey)
	}
}

func (r *Runtime) consumeSSE(ctx context.Context, threadID string, body io.ReadCloser, out chan<- agentrt.RuntimeEvent) {
	defer close(out)
	defer body.Close()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	emit := func(ev agentrt.RuntimeEvent) bool {
		select {
		case <-ctx.Done():
			return false
		case out <- ev:
			return true
		}
	}

	var eventType string
	var dataLines []string
	sawInterrupt := false

	flush := func() bool {
		if len(dataLines) == 0 {
			return true
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		ev := eventType
		eventType = ""
		if payload == "[DONE]" {
			return true
		}

		switch {
		case strings.HasPrefix(ev, "messages"):
			// LangGraph emits either [chunkObj, metadata] tuples or an array of message objects.
			var arr []json.RawMessage
			if json.Unmarshal([]byte(payload), &arr) == nil && len(arr) > 0 {
				var msgObj struct {
					Content string `json:"content"`
					Type    string `json:"type"`
				}
				if json.Unmarshal(arr[0], &msgObj) == nil && msgObj.Content != "" {
					if !emit(agentrt.RuntimeEvent{Kind: agentrt.EventTextDelta, ThreadID: threadID, Text: msgObj.Content}) {
						return false
					}
				}
			}
		case ev == "updates":
			var upd map[string]any
			if json.Unmarshal([]byte(payload), &upd) == nil {
				for key, val := range upd {
					if key == "__interrupt__" {
						sawInterrupt = true
						intr := parseLangGraphInterrupt(val)
						if !emit(agentrt.RuntimeEvent{
							Kind:      agentrt.EventInterrupt,
							ThreadID:  threadID,
							Interrupt: intr,
						}) {
							return false
						}
						continue
					}
					if !emit(agentrt.RuntimeEvent{Kind: agentrt.EventGraphNodeFinished, ThreadID: threadID, NodeName: key}) {
						return false
					}
				}
			}
		case ev == "values":
			var vals map[string]any
			if json.Unmarshal([]byte(payload), &vals) == nil {
				if !emit(agentrt.RuntimeEvent{Kind: agentrt.EventGraphStateUpdated, ThreadID: threadID, StateValues: vals}) {
					return false
				}
			}
		case ev == "error":
			emit(agentrt.RuntimeEvent{Kind: agentrt.EventFailed, ThreadID: threadID, Err: fmt.Errorf("langgraph stream error: %s", payload)})
			return false
		}
		return true
	}

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return
		default:
		}
		line := scanner.Text()
		if line == "" {
			if !flush() {
				return
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "event:"):
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}

	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		emit(agentrt.RuntimeEvent{Kind: agentrt.EventFailed, ThreadID: threadID, Err: err})
		return
	}
	if !flush() {
		return
	}
	if !sawInterrupt {
		emit(agentrt.RuntimeEvent{Kind: agentrt.EventFinished, ThreadID: threadID})
	}
}

func parseLangGraphInterrupt(raw any) *agentrt.InterruptPayload {
	intr := &agentrt.InterruptPayload{InterruptID: "interrupt-0", Value: raw}
	if arr, ok := raw.([]any); ok && len(arr) > 0 {
		if first, ok := arr[0].(map[string]any); ok {
			if id, ok := first["id"].(string); ok && id != "" {
				intr.InterruptID = id
			}
			if val, exists := first["value"]; exists {
				intr.Value = val
				if vm, ok := val.(map[string]any); ok {
					if q, ok := vm["question"].(string); ok {
						intr.Question = q
					}
					if opts, ok := vm["options"].([]any); ok {
						for _, o := range opts {
							if s, ok := o.(string); ok {
								intr.Options = append(intr.Options, s)
							}
						}
					}
				} else if q, ok := val.(string); ok {
					intr.Question = q
				}
			}
		}
	}
	return intr
}
