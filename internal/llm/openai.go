package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// DialectSpec defines connection defaults for an OpenAI-compatible dialect.
type DialectSpec struct {
	Name                string
	DefaultBaseURL      string
	DefaultModel        string
	RequiresAPIKey      bool
	SupportsStreamUsage bool
	AuthHeader          string // empty => Authorization: Bearer <key>
	DefaultHeaders      map[string]string
}

var openaiDialects = map[string]DialectSpec{
	"openai": {
		Name:                "openai",
		DefaultBaseURL:      "https://api.openai.com/v1",
		DefaultModel:        "gpt-4.1",
		RequiresAPIKey:      true,
		SupportsStreamUsage: true,
	},
	"azure": {
		Name:                "azure",
		DefaultBaseURL:      "",
		DefaultModel:        "gpt-4o",
		RequiresAPIKey:      true,
		SupportsStreamUsage: true,
		AuthHeader:          "api-key",
	},
	"openrouter": {
		Name:                "openrouter",
		DefaultBaseURL:      "https://openrouter.ai/api/v1",
		DefaultModel:        "anthropic/claude-sonnet-4",
		RequiresAPIKey:      true,
		SupportsStreamUsage: true,
		DefaultHeaders: map[string]string{
			"X-Title": "Loki",
		},
	},
	"groq": {
		Name:                "groq",
		DefaultBaseURL:      "https://api.groq.com/openai/v1",
		DefaultModel:        "llama-3.3-70b-versatile",
		RequiresAPIKey:      true,
		SupportsStreamUsage: true,
	},
	"together": {
		Name:                "together",
		DefaultBaseURL:      "https://api.together.xyz/v1",
		DefaultModel:        "meta-llama/Llama-3.3-70B-Instruct-Turbo",
		RequiresAPIKey:      true,
		SupportsStreamUsage: true,
	},
	"fireworks": {
		Name:                "fireworks",
		DefaultBaseURL:      "https://api.fireworks.ai/inference/v1",
		DefaultModel:        "accounts/fireworks/models/deepseek-r1",
		RequiresAPIKey:      true,
		SupportsStreamUsage: true,
	},
	"deepseek": {
		Name:                "deepseek",
		DefaultBaseURL:      "https://api.deepseek.com/v1",
		DefaultModel:        "deepseek-chat",
		RequiresAPIKey:      true,
		SupportsStreamUsage: true,
	},
	"xai": {
		Name:                "xai",
		DefaultBaseURL:      "https://api.x.ai/v1",
		DefaultModel:        "grok-3",
		RequiresAPIKey:      true,
		SupportsStreamUsage: true,
	},
	"mistral": {
		Name:                "mistral",
		DefaultBaseURL:      "https://api.mistral.ai/v1",
		DefaultModel:        "mistral-large-latest",
		RequiresAPIKey:      true,
		SupportsStreamUsage: false,
	},
	"ollama": {
		Name:                "ollama",
		DefaultBaseURL:      "http://localhost:11434/v1",
		DefaultModel:        "qwen2.5-coder:7b",
		RequiresAPIKey:      false,
		SupportsStreamUsage: true,
	},
	"vllm": {
		Name:                "vllm",
		DefaultBaseURL:      "http://localhost:8000/v1",
		DefaultModel:        "default",
		RequiresAPIKey:      false,
		SupportsStreamUsage: true,
	},
	"lmstudio": {
		Name:                "lmstudio",
		DefaultBaseURL:      "http://localhost:1234/v1",
		DefaultModel:        "local-model",
		RequiresAPIKey:      false,
		SupportsStreamUsage: true,
	},
}

// GetDialectSpec resolves a preset dialect configuration by name.
func GetDialectSpec(name string) (DialectSpec, bool) {
	spec, ok := openaiDialects[strings.ToLower(strings.TrimSpace(name))]
	return spec, ok
}

// OpenAIConfig configures OpenAICompatibleProvider.
type OpenAIConfig struct {
	Dialect         string
	APIKey          string
	BaseURL         string
	APIVersion      string // used by Azure endpoints
	UseResponsesAPI bool
	ExtraHeaders    map[string]string
	HTTPClient      *http.Client
	MaxRetries      int
	BaseBackoff     time.Duration
}

// OpenAICompatibleProvider implements Provider for OpenAI Chat Completions,
// OpenAI Responses API, and OpenAI-compatible dialects (Ollama, OpenRouter, Groq, etc.).
type OpenAICompatibleProvider struct {
	spec            DialectSpec
	apiKey          string
	baseURL         string
	apiVersion      string
	useResponsesAPI bool
	extraHeaders    map[string]string
	httpClient      *http.Client
	maxRetries      int
	baseBackoff     time.Duration
}

// NewOpenAICompatibleProvider constructs a configured OpenAICompatibleProvider.
func NewOpenAICompatibleProvider(cfg OpenAIConfig) (*OpenAICompatibleProvider, error) {
	dialectName := strings.ToLower(strings.TrimSpace(cfg.Dialect))
	if dialectName == "" {
		dialectName = "openai"
	}
	spec, ok := openaiDialects[dialectName]
	if !ok {
		spec = DialectSpec{
			Name:                dialectName,
			DefaultBaseURL:      strings.TrimRight(cfg.BaseURL, "/"),
			SupportsStreamUsage: true,
		}
	}

	if spec.RequiresAPIKey && strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("llm: %s API key is required", spec.Name)
	}

	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = spec.DefaultBaseURL
	}
	if baseURL == "" {
		return nil, fmt.Errorf("llm: %s base URL is required", spec.Name)
	}

	client := cfg.HTTPClient
	if client == nil {
		client = NewPooledHTTPClient()
	}

	headers := make(map[string]string)
	for k, v := range spec.DefaultHeaders {
		headers[k] = v
	}
	for k, v := range cfg.ExtraHeaders {
		headers[k] = v
	}

	maxRetries, baseBackoff := normalizeRetrySettings(cfg.MaxRetries, cfg.BaseBackoff)

	return &OpenAICompatibleProvider{
		spec:            spec,
		apiKey:          strings.TrimSpace(cfg.APIKey),
		baseURL:         baseURL,
		apiVersion:      strings.TrimSpace(cfg.APIVersion),
		useResponsesAPI: cfg.UseResponsesAPI,
		extraHeaders:    headers,
		httpClient:      client,
		maxRetries:      maxRetries,
		baseBackoff:     baseBackoff,
	}, nil
}

// StreamChat dispatches either a Chat Completions or Responses API streaming request.
func (p *OpenAICompatibleProvider) StreamChat(ctx context.Context, req ChatRequest) (<-chan StreamChunk, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = p.spec.DefaultModel
	}
	if model == "" {
		return nil, errors.New("llm: model is required")
	}

	var (
		endpoint string
		payload  []byte
		err      error
	)

	if p.useResponsesAPI {
		endpoint = p.endpoint("/responses")
		payload, err = p.buildResponsesPayload(model, req)
	} else {
		endpoint = p.endpoint("/chat/completions")
		payload, err = p.buildChatPayload(model, req)
	}
	if err != nil {
		return nil, err
	}

	resp, err := doJSONStreamWithRetry(ctx, p.httpClient, p.spec.Name, endpoint, payload, p.maxRetries, p.baseBackoff, func(httpReq *http.Request, _ []byte) error {
		if p.apiKey != "" {
			if p.spec.AuthHeader != "" {
				httpReq.Header.Set(p.spec.AuthHeader, p.apiKey)
			} else {
				httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
			}
		}
		for k, v := range p.extraHeaders {
			httpReq.Header.Set(k, v)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	out := make(chan StreamChunk, 32)
	if p.useResponsesAPI {
		go p.consumeResponsesSSE(ctx, resp.Body, out)
	} else {
		go p.consumeChatSSE(ctx, resp.Body, out)
	}
	return out, nil
}

func (p *OpenAICompatibleProvider) endpoint(path string) string {
	ep := p.baseURL + path
	if p.apiVersion != "" {
		sep := "?"
		if strings.Contains(ep, "?") {
			sep = "&"
		}
		ep += sep + "api-version=" + p.apiVersion
	}
	return ep
}

type oaiToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type oaiTool struct {
	Type     string          `json:"type"`
	Function oaiToolFunction `json:"function"`
}

type oaiToolCall struct {
	Index    int    `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type oaiMessage struct {
	Role       string        `json:"role"`
	Content    any           `json:"content,omitempty"`
	ToolCalls  []oaiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
}

type oaiStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type oaiChatRequest struct {
	Model           string            `json:"model"`
	Messages        []oaiMessage      `json:"messages"`
	Tools           []oaiTool         `json:"tools,omitempty"`
	MaxTokens       int               `json:"max_tokens,omitempty"`
	ReasoningEffort string            `json:"reasoning_effort,omitempty"`
	Stream          bool              `json:"stream"`
	StreamOptions   *oaiStreamOptions `json:"stream_options,omitempty"`
}

func (p *OpenAICompatibleProvider) buildChatPayload(model string, req ChatRequest) ([]byte, error) {
	var msgs []oaiMessage
	var sysBuilder strings.Builder
	if s := strings.TrimSpace(req.SystemPrompt); s != "" {
		sysBuilder.WriteString(s)
	}
	if a := strings.TrimSpace(req.AgentsMD); a != "" {
		if sysBuilder.Len() > 0 {
			sysBuilder.WriteString("\n\n")
		}
		sysBuilder.WriteString(a)
	}
	if sysBuilder.Len() > 0 {
		msgs = append(msgs, oaiMessage{Role: "system", Content: sysBuilder.String()})
	}

	for _, m := range req.Messages {
		if m.Role == RoleAssistant {
			var textParts strings.Builder
			var calls []oaiToolCall
			for _, blk := range m.Content {
				switch blk.Type {
				case "text":
					textParts.WriteString(blk.Text)
				case "tool_use":
					args := strings.TrimSpace(string(blk.Input))
					if args == "" {
						args = "{}"
					}
					var tc oaiToolCall
					tc.ID = blk.ID
					tc.Type = "function"
					tc.Function.Name = blk.Name
					tc.Function.Arguments = args
					calls = append(calls, tc)
				}
			}
			msg := oaiMessage{Role: "assistant", ToolCalls: calls}
			if textParts.Len() > 0 {
				msg.Content = textParts.String()
			}
			msgs = append(msgs, msg)
			continue
		}

		// User message may carry plain text blocks, multimodal blocks, and/or tool_result blocks.
		var userText strings.Builder
		var userParts []map[string]any
		for _, blk := range m.Content {
			switch blk.Type {
			case "text":
				if blk.Text != "" {
					if userText.Len() > 0 {
						userText.WriteString("\n")
					}
					userText.WriteString(blk.Text)
					userParts = append(userParts, map[string]any{"type": "text", "text": blk.Text})
				}
			case "image", "document":
				if blk.DataBase64 != "" {
					userParts = append(userParts, map[string]any{
						"type": "image_url",
						"image_url": map[string]string{
							"url": "data:" + blk.MediaType + ";base64," + blk.DataBase64,
						},
					})
				}
			case "tool_result":
				msgs = append(msgs, oaiMessage{
					Role:       "tool",
					ToolCallID: blk.ToolUseID,
					Content:    blk.Content,
				})
			}
		}
		if len(userParts) > 1 || (len(userParts) == 1 && userParts[0]["type"] != "text") {
			msgs = append(msgs, oaiMessage{Role: "user", Content: userParts})
		} else if userText.Len() > 0 {
			msgs = append(msgs, oaiMessage{Role: "user", Content: userText.String()})
		}
	}

	var tools []oaiTool
	for _, t := range req.Tools {
		tools = append(tools, oaiTool{
			Type: "function",
			Function: oaiToolFunction{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.InputSchema,
			},
		})
	}

	body := oaiChatRequest{
		Model:           model,
		Messages:        msgs,
		Tools:           tools,
		MaxTokens:       req.MaxTokens,
		ReasoningEffort: req.ThinkingLevel.ReasoningEffort(),
		Stream:          true,
	}
	if p.spec.SupportsStreamUsage {
		body.StreamOptions = &oaiStreamOptions{IncludeUsage: true}
	}
	return json.Marshal(body)
}

func (p *OpenAICompatibleProvider) buildResponsesPayload(model string, req ChatRequest) ([]byte, error) {
	var sys strings.Builder
	if s := strings.TrimSpace(req.SystemPrompt); s != "" {
		sys.WriteString(s)
	}
	if a := strings.TrimSpace(req.AgentsMD); a != "" {
		if sys.Len() > 0 {
			sys.WriteString("\n\n")
		}
		sys.WriteString(a)
	}

	var input []map[string]any
	for _, m := range req.Messages {
		for _, blk := range m.Content {
			switch blk.Type {
			case "text":
				if blk.Text != "" {
					input = append(input, map[string]any{
						"role":    string(m.Role),
						"content": blk.Text,
					})
				}
			case "image", "document":
				if blk.DataBase64 != "" {
					input = append(input, map[string]any{
						"role": string(m.Role),
						"content": []map[string]any{{
							"type":      "input_image",
							"image_url": "data:" + blk.MediaType + ";base64," + blk.DataBase64,
						}},
					})
				}
			case "tool_use":
				args := strings.TrimSpace(string(blk.Input))
				if args == "" {
					args = "{}"
				}
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   blk.ID,
					"name":      blk.Name,
					"arguments": args,
				})
			case "tool_result":
				input = append(input, map[string]any{
					"type":    "function_call_output",
					"call_id": blk.ToolUseID,
					"output":  blk.Content,
				})
			}
		}
	}

	var tools []map[string]any
	for _, t := range req.Tools {
		tools = append(tools, map[string]any{
			"type":        "function",
			"name":        t.Name,
			"description": t.Description,
			"parameters":  t.InputSchema,
		})
	}

	body := map[string]any{
		"model":  model,
		"input":  input,
		"stream": true,
	}
	if sys.Len() > 0 {
		body["instructions"] = sys.String()
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if req.MaxTokens > 0 {
		body["max_output_tokens"] = req.MaxTokens
	}
	if effort := req.ThinkingLevel.ReasoningEffort(); effort != "" {
		body["reasoning"] = map[string]any{"effort": effort}
	}
	return json.Marshal(body)
}

type oaiStreamFrame struct {
	Choices []struct {
		Delta struct {
			Content          string        `json:"content"`
			ReasoningContent string        `json:"reasoning_content"`
			ToolCalls        []oaiToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

func (p *OpenAICompatibleProvider) consumeChatSSE(ctx context.Context, body io.ReadCloser, out chan<- StreamChunk) {
	defer close(out)
	defer body.Close()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), maxSSEScannerTokenSize)

	type pendingCall struct {
		id   string
		name string
		args strings.Builder
	}
	pending := make(map[int]*pendingCall)
	stopReason := "end_turn"
	flushedTools := false

	emit := func(chunk StreamChunk) bool {
		select {
		case <-ctx.Done():
			return false
		case out <- chunk:
			return true
		}
	}

	flushTools := func() bool {
		if flushedTools || len(pending) == 0 {
			return true
		}
		flushedTools = true
		indices := make([]int, 0, len(pending))
		for idx := range pending {
			indices = append(indices, idx)
		}
		sort.Ints(indices)
		for _, idx := range indices {
			c := pending[idx]
			raw := strings.TrimSpace(c.args.String())
			if raw == "" {
				raw = "{}"
			}
			if c.id == "" {
				c.id = fmt.Sprintf("call-%d", idx)
			}
			if !emit(StreamChunk{
				Type: ChunkToolUse,
				ToolCall: &ToolCall{
					ID:        c.id,
					Name:      c.name,
					InputJSON: json.RawMessage(raw),
				},
			}) {
				return false
			}
		}
		return true
	}

	var dataLines []string
	flushFrame := func() bool {
		if len(dataLines) == 0 {
			return true
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		if payload == "[DONE]" {
			return flushTools()
		}

		var frame oaiStreamFrame
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			return true
		}
		if frame.Error != nil && frame.Error.Message != "" {
			emit(StreamChunk{Type: ChunkError, Err: fmt.Errorf("llm: %s stream error: %s", p.spec.Name, frame.Error.Message)})
			return false
		}
		if frame.Usage != nil {
			u := TokenUsage{
				InputTokens:  frame.Usage.PromptTokens,
				OutputTokens: frame.Usage.CompletionTokens,
			}
			if frame.Usage.PromptTokensDetails != nil {
				u.CacheReadInputTokens = frame.Usage.PromptTokensDetails.CachedTokens
			}
			if !emit(StreamChunk{Type: ChunkUsage, Usage: &u}) {
				return false
			}
		}
		if len(frame.Choices) > 0 {
			ch := frame.Choices[0]
			if ch.Delta.ReasoningContent != "" {
				if !emit(StreamChunk{Type: ChunkThinkingDelta, DeltaThinking: ch.Delta.ReasoningContent}) {
					return false
				}
			}
			if ch.Delta.Content != "" {
				if !emit(StreamChunk{Type: ChunkTextDelta, DeltaText: ch.Delta.Content}) {
					return false
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				entry, exists := pending[tc.Index]
				if !exists {
					entry = &pendingCall{}
					pending[tc.Index] = entry
				}
				if tc.ID != "" {
					entry.id = tc.ID
				}
				if tc.Function.Name != "" {
					entry.name = tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					entry.args.WriteString(tc.Function.Arguments)
				}
			}
			switch ch.FinishReason {
			case "tool_calls", "function_call":
				stopReason = "tool_use"
				if !flushTools() {
					return false
				}
			case "stop":
				stopReason = "end_turn"
			case "length":
				stopReason = "max_tokens"
			case "":
			default:
				stopReason = ch.FinishReason
			}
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
			if !flushFrame() {
				return
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}

	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		emit(StreamChunk{Type: ChunkError, Err: fmt.Errorf("llm: %s sse read error: %w", p.spec.Name, err)})
		return
	}
	if !flushFrame() || !flushTools() {
		return
	}
	emit(StreamChunk{Type: ChunkStop, StopReason: stopReason})
}

func (p *OpenAICompatibleProvider) consumeResponsesSSE(ctx context.Context, body io.ReadCloser, out chan<- StreamChunk) {
	defer close(out)
	defer body.Close()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), maxSSEScannerTokenSize)

	stopReason := "end_turn"
	sawTool := false
	emit := func(chunk StreamChunk) bool {
		select {
		case <-ctx.Done():
			return false
		case out <- chunk:
			return true
		}
	}

	var eventType string
	var dataLines []string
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

		var obj struct {
			Type      string `json:"type"`
			Delta     string `json:"delta"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Item      *struct {
				Type      string `json:"type"`
				CallID    string `json:"call_id"`
				ID        string `json:"id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"item"`
			Response *struct {
				Usage *struct {
					InputTokens  int `json:"input_tokens"`
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
			} `json:"response"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(payload), &obj); err != nil {
			return true
		}
		if ev == "" {
			ev = obj.Type
		}

		switch ev {
		case "response.output_text.delta":
			if obj.Delta != "" && !emit(StreamChunk{Type: ChunkTextDelta, DeltaText: obj.Delta}) {
				return false
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			if obj.Delta != "" && !emit(StreamChunk{Type: ChunkThinkingDelta, DeltaThinking: obj.Delta}) {
				return false
			}
		case "response.output_item.done":
			if obj.Item != nil && obj.Item.Type == "function_call" {
				sawTool = true
				id := obj.Item.CallID
				if id == "" {
					id = obj.Item.ID
				}
				args := strings.TrimSpace(obj.Item.Arguments)
				if args == "" {
					args = "{}"
				}
				if !emit(StreamChunk{
					Type: ChunkToolUse,
					ToolCall: &ToolCall{
						ID:        id,
						Name:      obj.Item.Name,
						InputJSON: json.RawMessage(args),
					},
				}) {
					return false
				}
			}
		case "response.completed":
			if sawTool {
				stopReason = "tool_use"
			}
			if obj.Response != nil && obj.Response.Usage != nil {
				u := TokenUsage{
					InputTokens:  obj.Response.Usage.InputTokens,
					OutputTokens: obj.Response.Usage.OutputTokens,
				}
				if !emit(StreamChunk{Type: ChunkUsage, Usage: &u}) {
					return false
				}
			}
		case "error", "response.failed":
			msg := "responses stream error"
			if obj.Error != nil && obj.Error.Message != "" {
				msg = obj.Error.Message
			}
			emit(StreamChunk{Type: ChunkError, Err: fmt.Errorf("llm: %s %s", p.spec.Name, msg)})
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
		emit(StreamChunk{Type: ChunkError, Err: fmt.Errorf("llm: %s responses sse error: %w", p.spec.Name, err)})
		return
	}
	if !flush() {
		return
	}
	emit(StreamChunk{Type: ChunkStop, StopReason: stopReason})
}

// DiscoverOllamaModels queries an Ollama /api/tags endpoint for locally pulled models.
func DiscoverOllamaModels(ctx context.Context, baseURL string, client *http.Client) ([]string, error) {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "http://localhost:11434"
	}
	baseURL = strings.TrimRight(strings.TrimSuffix(strings.TrimRight(baseURL, "/"), "/v1"), "/")
	if client == nil {
		client = NewPooledHTTPClient()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/tags", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("llm: ollama /api/tags status %d", resp.StatusCode)
	}

	var parsed struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		if m.Name != "" {
			names = append(names, m.Name)
		}
	}
	return names, nil
}
