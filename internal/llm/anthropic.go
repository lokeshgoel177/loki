package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"strings"
	"time"
)

const (
	defaultAnthropicBaseURL = "https://api.anthropic.com"
	defaultAnthropicVersion = "2023-06-01"
	defaultMaxTokens        = 4096
	defaultMaxRetries       = 3
	defaultBaseBackoff      = 250 * time.Millisecond
	maxSSEScannerTokenSize  = 2 * 1024 * 1024 // 2MB
)

// AnthropicConfig configures the Anthropic Messages API provider.
type AnthropicConfig struct {
	APIKey      string
	BaseURL     string
	HTTPClient  *http.Client
	MaxRetries  int
	BaseBackoff time.Duration
}

// AnthropicProvider implements Provider against the Anthropic Messages API.
type AnthropicProvider struct {
	apiKey      string
	baseURL     string
	httpClient  *http.Client
	maxRetries  int
	baseBackoff time.Duration
}

// NewAnthropicProvider creates a configured AnthropicProvider.
func NewAnthropicProvider(cfg AnthropicConfig) (*AnthropicProvider, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, errors.New("llm: anthropic API key is required")
	}
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = defaultAnthropicBaseURL
	}
	client := cfg.HTTPClient
	if client == nil {
		client = NewPooledHTTPClient()
	}
	maxRetries := cfg.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	} else if maxRetries == 0 {
		maxRetries = defaultMaxRetries
	}
	baseBackoff := cfg.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = defaultBaseBackoff
	}

	return &AnthropicProvider{
		apiKey:      cfg.APIKey,
		baseURL:     baseURL,
		httpClient:  client,
		maxRetries:  maxRetries,
		baseBackoff: baseBackoff,
	}, nil
}

type cacheControl struct {
	Type string `json:"type"`
}

type anthropicSystemBlock struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type anthropicTool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"input_schema"`
	CacheControl *cacheControl   `json:"cache_control,omitempty"`
}

type anthropicThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens"`
}

type anthropicSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type anthropicBlock struct {
	Type      string           `json:"type"`
	Text      string           `json:"text,omitempty"`
	Source    *anthropicSource `json:"source,omitempty"`
	ID        string           `json:"id,omitempty"`
	Name      string           `json:"name,omitempty"`
	Input     json.RawMessage  `json:"input,omitempty"`
	ToolUseID string           `json:"tool_use_id,omitempty"`
	Content   string           `json:"content,omitempty"`
	IsError   bool             `json:"is_error,omitempty"`
}

type anthropicMessage struct {
	Role    Role             `json:"role"`
	Content []anthropicBlock `json:"content"`
}

type anthropicRequest struct {
	Model     string                 `json:"model"`
	MaxTokens int                    `json:"max_tokens"`
	System    []anthropicSystemBlock `json:"system,omitempty"`
	Tools     []anthropicTool        `json:"tools,omitempty"`
	Messages  []anthropicMessage     `json:"messages"`
	Thinking  *anthropicThinking     `json:"thinking,omitempty"`
	Stream    bool                   `json:"stream"`
}

// StreamChat sends a streaming Messages API request with ephemeral prompt caching
// and returns a channel of StreamChunk events.
func (p *AnthropicProvider) StreamChat(ctx context.Context, req ChatRequest) (<-chan StreamChunk, error) {
	if strings.TrimSpace(req.Model) == "" {
		return nil, errors.New("llm: model is required")
	}

	payload, err := p.buildPayload(req)
	if err != nil {
		return nil, err
	}

	resp, err := p.doWithRetry(ctx, payload)
	if err != nil {
		return nil, err
	}

	out := make(chan StreamChunk, 32)
	go p.consumeSSE(ctx, resp.Body, out)
	return out, nil
}

func (p *AnthropicProvider) buildPayload(req ChatRequest) ([]byte, error) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}

	var sysBlocks []anthropicSystemBlock
	if strings.TrimSpace(req.SystemPrompt) != "" {
		sysBlocks = append(sysBlocks, anthropicSystemBlock{
			Type: "text",
			Text: req.SystemPrompt,
		})
	}
	if strings.TrimSpace(req.AgentsMD) != "" {
		sysBlocks = append(sysBlocks, anthropicSystemBlock{
			Type: "text",
			Text: req.AgentsMD,
		})
	}
	// Place ephemeral cache breakpoint on the final static system block.
	if len(sysBlocks) > 0 {
		sysBlocks[len(sysBlocks)-1].CacheControl = &cacheControl{Type: "ephemeral"}
	}

	var tools []anthropicTool
	if len(req.Tools) > 0 {
		tools = make([]anthropicTool, len(req.Tools))
		for i, t := range req.Tools {
			tools[i] = anthropicTool{
				Name:        t.Name,
				Description: t.Description,
				InputSchema: t.InputSchema,
			}
		}
		// Place ephemeral cache breakpoint on the last tool schema.
		tools[len(tools)-1].CacheControl = &cacheControl{Type: "ephemeral"}
	}

	anthMsgs := make([]anthropicMessage, len(req.Messages))
	for i, m := range req.Messages {
		blks := make([]anthropicBlock, 0, len(m.Content))
		for _, c := range m.Content {
			if (c.Type == "image" || c.Type == "document") && c.DataBase64 != "" {
				kind := "image"
				if c.MediaType == "application/pdf" || c.Type == "document" {
					kind = "document"
				}
				blks = append(blks, anthropicBlock{
					Type: kind,
					Source: &anthropicSource{
						Type:      "base64",
						MediaType: c.MediaType,
						Data:      c.DataBase64,
					},
				})
				continue
			}
			blks = append(blks, anthropicBlock{
				Type:      c.Type,
				Text:      c.Text,
				ID:        c.ID,
				Name:      c.Name,
				Input:     c.Input,
				ToolUseID: c.ToolUseID,
				Content:   c.Content,
				IsError:   c.IsError,
			})
		}
		anthMsgs[i] = anthropicMessage{Role: m.Role, Content: blks}
	}

	body := anthropicRequest{
		Model:     req.Model,
		MaxTokens: maxTokens,
		System:    sysBlocks,
		Tools:     tools,
		Messages:  anthMsgs,
		Stream:    true,
	}
	if budget := req.ThinkingLevel.BudgetTokens(); budget > 0 {
		body.Thinking = &anthropicThinking{
			Type:         "enabled",
			BudgetTokens: budget,
		}
		if body.MaxTokens <= budget {
			body.MaxTokens = budget + 4096
		}
	}

	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("llm: marshal request: %w", err)
	}
	return data, nil
}

func (p *AnthropicProvider) doWithRetry(ctx context.Context, payload []byte) (*http.Response, error) {
	endpoint := p.baseURL + "/v1/messages"
	var lastErr error

	for attempt := 0; attempt <= p.maxRetries; attempt++ {
		if attempt > 0 {
			wait := jitteredBackoff(p.baseBackoff, attempt-1)
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}

		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, fmt.Errorf("llm: create request: %w", err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		httpReq.Header.Set("x-api-key", p.apiKey)
		httpReq.Header.Set("anthropic-version", defaultAnthropicVersion)

		resp, err := p.httpClient.Do(httpReq)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = fmt.Errorf("llm: request failed: %w", err)
			continue
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}

		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		resp.Body.Close()

		apiErr := fmt.Errorf("llm: anthropic API status %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
		if !isRetryableStatus(resp.StatusCode) {
			return nil, apiErr
		}
		lastErr = apiErr
	}

	return nil, lastErr
}

func isRetryableStatus(status int) bool {
	return status == http.StatusTooManyRequests ||
		status == http.StatusInternalServerError ||
		status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable ||
		status == 529 // Anthropic overloaded
}

func jitteredBackoff(base time.Duration, attempt int) time.Duration {
	exp := float64(base) * math.Pow(2, float64(attempt))
	if exp > float64(10*time.Second) {
		exp = float64(10 * time.Second)
	}
	jitter := rand.Float64() * 0.5 * exp
	return time.Duration(exp + jitter)
}

type sseMessageStart struct {
	Message struct {
		Usage TokenUsage `json:"usage"`
	} `json:"message"`
}

type sseContentBlockStart struct {
	Index        int `json:"index"`
	ContentBlock struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"`
}

type sseContentBlockDelta struct {
	Index int `json:"index"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
	} `json:"delta"`
}

type sseMessageDelta struct {
	Delta struct {
		StopReason string `json:"stop_reason"`
	} `json:"delta"`
	Usage struct {
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

type sseErrorEvent struct {
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func (p *AnthropicProvider) consumeSSE(ctx context.Context, body io.ReadCloser, out chan<- StreamChunk) {
	defer close(out)
	defer body.Close()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), maxSSEScannerTokenSize)

	var (
		eventType  string
		dataLines  []string
		usage      TokenUsage
		stopReason string

		activeToolID   string
		activeToolName string
		activeToolJSON strings.Builder
		inToolUse      bool
	)

	emit := func(chunk StreamChunk) bool {
		select {
		case <-ctx.Done():
			return false
		case out <- chunk:
			return true
		}
	}

	dispatchEvent := func() bool {
		if len(dataLines) == 0 {
			eventType = ""
			return true
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		ev := eventType
		eventType = ""

		if payload == "[DONE]" {
			return true
		}

		switch ev {
		case "message_start":
			var msg sseMessageStart
			if err := json.Unmarshal([]byte(payload), &msg); err == nil {
				usage = msg.Message.Usage
			}

		case "content_block_start":
			var blk sseContentBlockStart
			if err := json.Unmarshal([]byte(payload), &blk); err == nil {
				if blk.ContentBlock.Type == "tool_use" {
					inToolUse = true
					activeToolID = blk.ContentBlock.ID
					activeToolName = blk.ContentBlock.Name
					activeToolJSON.Reset()
				}
			}

		case "content_block_delta":
			var delta sseContentBlockDelta
			if err := json.Unmarshal([]byte(payload), &delta); err == nil {
				switch delta.Delta.Type {
				case "text_delta":
					if delta.Delta.Text != "" {
						if !emit(StreamChunk{Type: ChunkTextDelta, DeltaText: delta.Delta.Text}) {
							return false
						}
					}
				case "thinking_delta":
					if delta.Delta.Thinking != "" {
						if !emit(StreamChunk{Type: ChunkThinkingDelta, DeltaThinking: delta.Delta.Thinking}) {
							return false
						}
					}
				case "input_json_delta":
					if inToolUse {
						activeToolJSON.WriteString(delta.Delta.PartialJSON)
					}
				}
			}

		case "content_block_stop":
			if inToolUse {
				raw := strings.TrimSpace(activeToolJSON.String())
				if raw == "" {
					raw = "{}"
				}
				tc := &ToolCall{
					ID:        activeToolID,
					Name:      activeToolName,
					InputJSON: json.RawMessage(raw),
				}
				inToolUse = false
				activeToolID = ""
				activeToolName = ""
				activeToolJSON.Reset()
				if !emit(StreamChunk{Type: ChunkToolUse, ToolCall: tc}) {
					return false
				}
			}

		case "message_delta":
			var md sseMessageDelta
			if err := json.Unmarshal([]byte(payload), &md); err == nil {
				if md.Delta.StopReason != "" {
					stopReason = md.Delta.StopReason
				}
				if md.Usage.OutputTokens > 0 {
					usage.OutputTokens = md.Usage.OutputTokens
				}
				u := usage
				if !emit(StreamChunk{Type: ChunkUsage, Usage: &u}) {
					return false
				}
			}

		case "message_stop":
			if !emit(StreamChunk{Type: ChunkStop, StopReason: stopReason}) {
				return false
			}

		case "error":
			var ee sseErrorEvent
			if err := json.Unmarshal([]byte(payload), &ee); err == nil && ee.Error.Message != "" {
				emit(StreamChunk{
					Type: ChunkError,
					Err:  fmt.Errorf("llm: stream error (%s): %s", ee.Error.Type, ee.Error.Message),
				})
			} else {
				emit(StreamChunk{Type: ChunkError, Err: fmt.Errorf("llm: stream error: %s", payload)})
			}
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
			if !dispatchEvent() {
				return
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}

	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		emit(StreamChunk{Type: ChunkError, Err: fmt.Errorf("llm: sse read error: %w", err)})
		return
	}
	_ = dispatchEvent()
}
