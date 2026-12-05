package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

const (
	defaultGeminiBaseURL = "https://generativelanguage.googleapis.com"
	defaultGeminiModel   = "gemini-2.5-flash"
)

// GeminiConfig configures the Google AI Studio (Gemini API) provider.
type GeminiConfig struct {
	APIKey      string
	BaseURL     string
	HTTPClient  *http.Client
	MaxRetries  int
	BaseBackoff time.Duration
}

// GeminiProvider implements Provider against the Google AI Studio Gemini API.
type GeminiProvider struct {
	apiKey      string
	baseURL     string
	httpClient  *http.Client
	maxRetries  int
	baseBackoff time.Duration
	callSeq     atomic.Uint64
}

// NewGeminiProvider creates a configured GeminiProvider.
func NewGeminiProvider(cfg GeminiConfig) (*GeminiProvider, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, errors.New("llm: gemini API key is required")
	}
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = defaultGeminiBaseURL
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

	return &GeminiProvider{
		apiKey:      cfg.APIKey,
		baseURL:     baseURL,
		httpClient:  client,
		maxRetries:  maxRetries,
		baseBackoff: baseBackoff,
	}, nil
}

type geminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiPart struct {
	Text             string                  `json:"text,omitempty"`
	InlineData       *geminiInlineData       `json:"inlineData,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
}

type geminiFunctionCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type geminiFunctionResponse struct {
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiToolDecl struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type geminiTool struct {
	FunctionDeclarations []geminiToolDecl `json:"functionDeclarations"`
}

type geminiThinkingConfig struct {
	ThinkingBudget int  `json:"thinkingBudget,omitempty"`
	IncludeThoughts bool `json:"includeThoughts,omitempty"`
}

type geminiGenerationConfig struct {
	MaxOutputTokens int                   `json:"maxOutputTokens,omitempty"`
	ThinkingConfig  *geminiThinkingConfig `json:"thinkingConfig,omitempty"`
}

type geminiRequest struct {
	SystemInstruction *geminiContent          `json:"systemInstruction,omitempty"`
	Contents          []geminiContent         `json:"contents"`
	Tools             []geminiTool            `json:"tools,omitempty"`
	GenerationConfig  *geminiGenerationConfig `json:"generationConfig,omitempty"`
}

// StreamChat sends a streaming generateContent request to Google AI Studio and
// emits StreamChunk events.
func (p *GeminiProvider) StreamChat(ctx context.Context, req ChatRequest) (<-chan StreamChunk, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = defaultGeminiModel
	}

	payload, err := p.buildPayload(req)
	if err != nil {
		return nil, err
	}

	resp, err := p.doWithRetry(ctx, model, payload)
	if err != nil {
		return nil, err
	}

	out := make(chan StreamChunk, 32)
	go p.consumeSSE(ctx, resp.Body, out)
	return out, nil
}

func (p *GeminiProvider) buildPayload(req ChatRequest) ([]byte, error) {
	var sysParts []geminiPart
	if strings.TrimSpace(req.SystemPrompt) != "" {
		sysParts = append(sysParts, geminiPart{Text: req.SystemPrompt})
	}
	if strings.TrimSpace(req.AgentsMD) != "" {
		sysParts = append(sysParts, geminiPart{Text: req.AgentsMD})
	}

	var sysInst *geminiContent
	if len(sysParts) > 0 {
		sysInst = &geminiContent{Parts: sysParts}
	}

	// Track tool_use ID -> tool name so tool_result can populate functionResponse.name.
	toolNames := make(map[string]string)
	var contents []geminiContent
	for _, m := range req.Messages {
		role := "user"
		if m.Role == RoleAssistant {
			role = "model"
		}
		var parts []geminiPart
		for _, blk := range m.Content {
			switch blk.Type {
			case "text":
				if blk.Text != "" {
					parts = append(parts, geminiPart{Text: blk.Text})
				}
			case "image", "document":
				if blk.DataBase64 != "" {
					parts = append(parts, geminiPart{
						InlineData: &geminiInlineData{
							MimeType: blk.MediaType,
							Data:     blk.DataBase64,
						},
					})
				}
			case "tool_use":
				toolNames[blk.ID] = blk.Name
				args := blk.Input
				if len(args) == 0 {
					args = json.RawMessage(`{}`)
				}
				parts = append(parts, geminiPart{
					FunctionCall: &geminiFunctionCall{
						Name: blk.Name,
						Args: args,
					},
				})
			case "tool_result":
				name := toolNames[blk.ToolUseID]
				if name == "" {
					name = blk.ToolUseID
				}
				parts = append(parts, geminiPart{
					FunctionResponse: &geminiFunctionResponse{
						Name: name,
						Response: map[string]any{
							"result":   blk.Content,
							"is_error": blk.IsError,
						},
					},
				})
			}
		}
		if len(parts) > 0 {
			contents = append(contents, geminiContent{Role: role, Parts: parts})
		}
	}

	var tools []geminiTool
	if len(req.Tools) > 0 {
		decls := make([]geminiToolDecl, len(req.Tools))
		for i, t := range req.Tools {
			decls[i] = geminiToolDecl{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.InputSchema,
			}
		}
		tools = []geminiTool{{FunctionDeclarations: decls}}
	}

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}

	genCfg := &geminiGenerationConfig{MaxOutputTokens: maxTokens}
	if budget := req.ThinkingLevel.BudgetTokens(); budget > 0 {
		genCfg.ThinkingConfig = &geminiThinkingConfig{
			ThinkingBudget:  budget,
			IncludeThoughts: true,
		}
	}

	body := geminiRequest{
		SystemInstruction: sysInst,
		Contents:          contents,
		Tools:             tools,
		GenerationConfig:  genCfg,
	}

	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("llm: marshal gemini request: %w", err)
	}
	return data, nil
}

func (p *GeminiProvider) doWithRetry(ctx context.Context, model string, payload []byte) (*http.Response, error) {
	endpoint := fmt.Sprintf("%s/v1beta/models/%s:streamGenerateContent?alt=sse", p.baseURL, model)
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
			return nil, fmt.Errorf("llm: create gemini request: %w", err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		httpReq.Header.Set("x-goog-api-key", p.apiKey)

		resp, err := p.httpClient.Do(httpReq)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = fmt.Errorf("llm: gemini request failed: %w", err)
			continue
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}

		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		resp.Body.Close()

		apiErr := fmt.Errorf("llm: gemini API status %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
		if !isRetryableStatus(resp.StatusCode) {
			return nil, apiErr
		}
		lastErr = apiErr
	}

	return nil, lastErr
}

type geminiStreamResponse struct {
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text         string              `json:"text"`
				Thought      bool                `json:"thought"`
				FunctionCall *geminiFunctionCall `json:"functionCall"`
			} `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata *struct {
		PromptTokenCount     int `json:"promptTokenCount"`
		CandidatesTokenCount int `json:"candidatesTokenCount"`
		ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (p *GeminiProvider) consumeSSE(ctx context.Context, body io.ReadCloser, out chan<- StreamChunk) {
	defer close(out)
	defer body.Close()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), maxSSEScannerTokenSize)

	var (
		dataLines    []string
		sawToolCalls bool
		stopReason   = "end_turn"
	)

	emit := func(chunk StreamChunk) bool {
		select {
		case <-ctx.Done():
			return false
		case out <- chunk:
			return true
		}
	}

	flushFrame := func() bool {
		if len(dataLines) == 0 {
			return true
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		if payload == "[DONE]" {
			return true
		}

		var frame geminiStreamResponse
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			return true
		}
		if frame.Error != nil {
			emit(StreamChunk{
				Type: ChunkError,
				Err:  fmt.Errorf("llm: gemini stream error (%d): %s", frame.Error.Code, frame.Error.Message),
			})
			return false
		}

		if len(frame.Candidates) > 0 {
			cand := frame.Candidates[0]
			for _, part := range cand.Content.Parts {
				if part.Text != "" {
					if part.Thought {
						if !emit(StreamChunk{Type: ChunkThinkingDelta, DeltaThinking: part.Text}) {
							return false
						}
					} else {
						if !emit(StreamChunk{Type: ChunkTextDelta, DeltaText: part.Text}) {
							return false
						}
					}
				}
				if part.FunctionCall != nil {
					sawToolCalls = true
					args := part.FunctionCall.Args
					if len(args) == 0 {
						args = json.RawMessage(`{}`)
					}
					id := fmt.Sprintf("gemini-call-%d", p.callSeq.Add(1))
					if !emit(StreamChunk{
						Type: ChunkToolUse,
						ToolCall: &ToolCall{
							ID:        id,
							Name:      part.FunctionCall.Name,
							InputJSON: args,
						},
					}) {
						return false
					}
				}
			}
			if cand.FinishReason != "" {
				switch cand.FinishReason {
				case "STOP":
					if sawToolCalls {
						stopReason = "tool_use"
					} else {
						stopReason = "end_turn"
					}
				case "MAX_TOKENS":
					stopReason = "max_tokens"
				default:
					stopReason = strings.ToLower(cand.FinishReason)
				}
			}
		}

		if frame.UsageMetadata != nil {
			u := TokenUsage{
				InputTokens:    frame.UsageMetadata.PromptTokenCount,
				OutputTokens:   frame.UsageMetadata.CandidatesTokenCount,
				ThinkingTokens: frame.UsageMetadata.ThoughtsTokenCount,
			}
			if !emit(StreamChunk{Type: ChunkUsage, Usage: &u}) {
				return false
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
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}

	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		emit(StreamChunk{Type: ChunkError, Err: fmt.Errorf("llm: gemini sse read error: %w", err)})
		return
	}
	if !flushFrame() {
		return
	}
	emit(StreamChunk{Type: ChunkStop, StopReason: stopReason})
}
