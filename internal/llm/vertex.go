package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// TokenProvider returns a short-lived GCP OAuth2 access token for Vertex AI.
type TokenProvider func(ctx context.Context) (string, error)

// VertexConfig configures the Google Cloud Vertex AI Gemini provider.
type VertexConfig struct {
	ProjectID     string
	Location      string
	AccessToken   string
	TokenProvider TokenProvider
	BaseURL       string // optional override for tests/proxies
	HTTPClient    *http.Client
	MaxRetries    int
	BaseBackoff   time.Duration
}

// VertexProvider implements Provider against Google Cloud Vertex AI
// using Gemini's native streaming generateContent schema.
type VertexProvider struct {
	projectID     string
	location      string
	baseURL       string
	tokenProvider TokenProvider
	httpClient    *http.Client
	maxRetries    int
	baseBackoff   time.Duration
	gemini        *GeminiProvider
}

// NewVertexProvider constructs a Vertex AI Gemini streaming provider.
func NewVertexProvider(cfg VertexConfig) (*VertexProvider, error) {
	projectID := strings.TrimSpace(cfg.ProjectID)
	if projectID == "" {
		return nil, errors.New("llm: vertex ProjectID is required")
	}
	location := strings.TrimSpace(cfg.Location)
	if location == "" {
		location = "us-central1"
	}

	tp := cfg.TokenProvider
	if tp == nil && strings.TrimSpace(cfg.AccessToken) != "" {
		tok := strings.TrimSpace(cfg.AccessToken)
		tp = func(context.Context) (string, error) { return tok, nil }
	}
	if tp == nil {
		return nil, errors.New("llm: vertex AccessToken or TokenProvider is required")
	}

	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = fmt.Sprintf("https://%s-aiplatform.googleapis.com", location)
	}
	client := cfg.HTTPClient
	if client == nil {
		client = NewPooledHTTPClient()
	}
	maxRetries, baseBackoff := normalizeRetrySettings(cfg.MaxRetries, cfg.BaseBackoff)

	return &VertexProvider{
		projectID:     projectID,
		location:      location,
		baseURL:       baseURL,
		tokenProvider: tp,
		httpClient:    client,
		maxRetries:    maxRetries,
		baseBackoff:   baseBackoff,
		gemini:        &GeminiProvider{}, // reused cleanly for payload & SSE framing
	}, nil
}

// StreamChat sends a streaming generateContent request to Vertex AI.
func (p *VertexProvider) StreamChat(ctx context.Context, req ChatRequest) (<-chan StreamChunk, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = defaultGeminiModel
	}

	payload, err := p.gemini.buildPayload(req)
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf(
		"%s/v1/projects/%s/locations/%s/publishers/google/models/%s:streamGenerateContent?alt=sse",
		p.baseURL, p.projectID, p.location, model,
	)

	resp, err := doJSONStreamWithRetry(ctx, p.httpClient, "vertex", endpoint, payload, p.maxRetries, p.baseBackoff, func(httpReq *http.Request, _ []byte) error {
		tok, tokErr := p.tokenProvider(httpReq.Context())
		if tokErr != nil {
			return tokErr
		}
		httpReq.Header.Set("Authorization", "Bearer "+tok)
		return nil
	})
	if err != nil {
		return nil, err
	}

	out := make(chan StreamChunk, 32)
	go p.gemini.consumeSSE(ctx, resp.Body, out)
	return out, nil
}
