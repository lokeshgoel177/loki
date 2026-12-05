package a2a

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	agentrt "github.com/lokeshgoel177/loki/internal/runtime"
)

// AgentCard mirrors the standard /.well-known/agent.json A2A discovery manifest.
type AgentCard struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	URL         string `json:"url"`
	Version     string `json:"version,omitempty"`
	Skills      []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"skills,omitempty"`
}

// Runtime adapts any A2A-compliant remote agent (Google ADK, CrewAI, AutoGen, OpenAI Agents SDK,
// or LangGraph A2A endpoints) into Loki's AgentRuntime interface.
type Runtime struct {
	baseURL    string
	bearerAuth string
	httpClient *http.Client
}

// NewRuntime creates an A2A AgentRuntime targeting baseURL.
func NewRuntime(baseURL, bearerAuth string, client *http.Client) *Runtime {
	if client == nil {
		client = &http.Client{}
	}
	return &Runtime{
		baseURL:    strings.TrimRight(baseURL, "/"),
		bearerAuth: strings.TrimSpace(bearerAuth),
		httpClient: client,
	}
}

func (r *Runtime) ID() string { return "a2a" }

func (r *Runtime) Capabilities() agentrt.RuntimeCapabilities {
	return agentrt.RuntimeCapabilities{
		Streaming: true,
	}
}

// DiscoverCard fetches /.well-known/agent.json from the remote A2A agent.
func (r *Runtime) DiscoverCard(ctx context.Context) (*AgentCard, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.baseURL+"/.well-known/agent.json", nil)
	if err != nil {
		return nil, err
	}
	if r.bearerAuth != "" {
		req.Header.Set("Authorization", "Bearer "+r.bearerAuth)
	}
	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("a2a: agent card status %d", resp.StatusCode)
	}
	var card AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
		return nil, err
	}
	return &card, nil
}

func (r *Runtime) StartRun(ctx context.Context, runReq agentrt.RunRequest) (<-chan agentrt.RuntimeEvent, error) {
	if r.baseURL == "" {
		return nil, errors.New("a2a: baseURL is required")
	}
	rpcBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      runReq.SessionID,
		"method":  "message/stream",
		"params": map[string]any{
			"message": map[string]any{
				"role":  "user",
				"parts": []map[string]string{{"kind": "text", "text": runReq.Prompt}},
			},
			"contextId": runReq.ThreadID,
		},
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL, bytes.NewReader(rpcBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	if r.bearerAuth != "" {
		req.Header.Set("Authorization", "Bearer "+r.bearerAuth)
	}

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("a2a: message/stream status %d", resp.StatusCode)
	}

	out := make(chan agentrt.RuntimeEvent, 16)
	go func() {
		defer close(out)
		defer resp.Body.Close()

		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if !strings.Contains(ct, "text/event-stream") {
			var parsed struct {
				Result struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"result"`
			}
			if json.NewDecoder(resp.Body).Decode(&parsed) == nil {
				for _, p := range parsed.Result.Parts {
					if p.Text != "" {
						out <- agentrt.RuntimeEvent{Kind: agentrt.EventTextDelta, ThreadID: runReq.ThreadID, Text: p.Text}
					}
				}
			}
			out <- agentrt.RuntimeEvent{Kind: agentrt.EventFinished, ThreadID: runReq.ThreadID}
			return
		}

		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "[DONE]" {
				break
			}
			var chunk struct {
				Result struct {
					Artifact *struct {
						Parts []struct {
							Text string `json:"text"`
						} `json:"parts"`
					} `json:"artifact"`
					Status *struct {
						Message *struct {
							Parts []struct {
								Text string `json:"text"`
							} `json:"parts"`
						} `json:"message"`
					} `json:"status"`
				} `json:"result"`
			}
			if json.Unmarshal([]byte(payload), &chunk) == nil {
				if chunk.Result.Artifact != nil {
					for _, p := range chunk.Result.Artifact.Parts {
						if p.Text != "" {
							out <- agentrt.RuntimeEvent{Kind: agentrt.EventTextDelta, ThreadID: runReq.ThreadID, Text: p.Text}
						}
					}
				}
				if chunk.Result.Status != nil && chunk.Result.Status.Message != nil {
					for _, p := range chunk.Result.Status.Message.Parts {
						if p.Text != "" {
							out <- agentrt.RuntimeEvent{Kind: agentrt.EventTextDelta, ThreadID: runReq.ThreadID, Text: p.Text}
						}
					}
				}
			}
		}
		out <- agentrt.RuntimeEvent{Kind: agentrt.EventFinished, ThreadID: runReq.ThreadID}
	}()
	return out, nil
}

func (r *Runtime) ResumeInterrupt(context.Context, string, string, any) (<-chan agentrt.RuntimeEvent, error) {
	return nil, errors.New("a2a: explicit interrupts use subsequent message turns")
}

func (r *Runtime) SteerOrCancel(context.Context, string, agentrt.ControlAction) error {
	return nil
}

func (r *Runtime) InspectState(_ context.Context, threadID string) (*agentrt.RuntimeSnapshot, error) {
	return &agentrt.RuntimeSnapshot{ThreadID: threadID}, nil
}
