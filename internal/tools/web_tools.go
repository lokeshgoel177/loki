package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/lokeshgoel177/loki/internal/truncation"
)

var (
	reScriptStyle = regexp.MustCompile(`(?is)<(script|style|noscript)[^>]*>.*?</(script|style|noscript)>`)
	reTags        = regexp.MustCompile(`(?s)<[^>]+>`)
	reMultiBlank  = regexp.MustCompile(`\n{3,}`)
)

// WebFetchTool retrieves a web URL and extracts clean readable text capped via the Ingestion Gate.
type WebFetchTool struct {
	client *http.Client
}

// NewWebFetchTool constructs a WebFetchTool with an optional custom HTTP client.
func NewWebFetchTool(client *http.Client) *WebFetchTool {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &WebFetchTool{client: client}
}

func (t *WebFetchTool) Name() string { return "web_fetch" }
func (t *WebFetchTool) Description() string {
	return "Fetch a URL over HTTP/HTTPS and return clean readable text or markdown (capped via truncation gate)."
}
func (t *WebFetchTool) IsSafe() bool { return true }
func (t *WebFetchTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"url": {"type": "string", "description": "HTTP or HTTPS URL to fetch"}
		},
		"required": ["url"]
	}`)
}

func (t *WebFetchTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("web_fetch: invalid input: %w", err)
	}
	parsed, err := url.Parse(strings.TrimSpace(in.URL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("web_fetch: valid http/https url is required")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Loki/1.0")

	resp, err := t.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("web_fetch: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("web_fetch: HTTP %d", resp.StatusCode)
	}

	text := string(body)
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "html") || strings.Contains(strings.ToLower(text), "<html") {
		text = htmlToText(text)
	}
	res := truncation.Truncate(text)
	return res.Text, nil
}

func htmlToText(raw string) string {
	clean := reScriptStyle.ReplaceAllString(raw, " ")
	clean = reTags.ReplaceAllString(clean, "\n")
	clean = html.UnescapeString(clean)
	lines := strings.Split(clean, "\n")
	var kept []string
	for _, l := range lines {
		if trimmed := strings.TrimSpace(l); trimmed != "" {
			kept = append(kept, trimmed)
		}
	}
	return reMultiBlank.ReplaceAllString(strings.Join(kept, "\n"), "\n\n")
}

// WebSearchTool queries a web search backend (Tavily when TAVILY_API_KEY is set, else DuckDuckGo Instant Answer).
type WebSearchTool struct {
	client     *http.Client
	endpoint   string // optional test endpoint override
	tavilyKey  string
}

// NewWebSearchTool constructs a WebSearchTool.
func NewWebSearchTool(client *http.Client) *WebSearchTool {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &WebSearchTool{
		client:    client,
		tavilyKey: strings.TrimSpace(os.Getenv("TAVILY_API_KEY")),
	}
}

func (t *WebSearchTool) Name() string { return "web_search" }
func (t *WebSearchTool) Description() string {
	return "Search the web for documentation, APIs, and current technical answers."
}
func (t *WebSearchTool) IsSafe() bool { return true }
func (t *WebSearchTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"query": {"type": "string", "description": "Search query"},
			"max_results": {"type": "integer", "description": "Maximum results (default 5)"}
		},
		"required": ["query"]
	}`)
}

func (t *WebSearchTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("web_search: invalid input: %w", err)
	}
	q := strings.TrimSpace(in.Query)
	if q == "" {
		return "", fmt.Errorf("web_search: query is required")
	}
	if in.MaxResults <= 0 {
		in.MaxResults = 5
	}

	if t.tavilyKey != "" {
		ep := t.endpoint
		if ep == "" {
			ep = "https://api.tavily.com/search"
		}
		payload, _ := json.Marshal(map[string]any{
			"api_key":     t.tavilyKey,
			"query":       q,
			"max_results": in.MaxResults,
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep, strings.NewReader(string(payload)))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := t.client.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		var parsed struct {
			Results []struct {
				Title   string `json:"title"`
				URL     string `json:"url"`
				Content string `json:"content"`
			} `json:"results"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
			return "", err
		}
		var b strings.Builder
		for i, r := range parsed.Results {
			b.WriteString(fmt.Sprintf("%d. %s\n   URL: %s\n   %s\n\n", i+1, r.Title, r.URL, r.Content))
		}
		return truncation.Truncate(b.String()).Text, nil
	}

	ep := t.endpoint
	if ep == "" {
		ep = "https://api.duckduckgo.com/"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep+"?q="+url.QueryEscape(q)+"&format=json&no_html=1", nil)
	if err != nil {
		return "", err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var ddg struct {
		AbstractText  string `json:"AbstractText"`
		AbstractURL   string `json:"AbstractURL"`
		RelatedTopics []struct {
			Text     string `json:"Text"`
			FirstURL string `json:"FirstURL"`
		} `json:"RelatedTopics"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ddg); err != nil {
		return "", err
	}
	var b strings.Builder
	if ddg.AbstractText != "" {
		b.WriteString(fmt.Sprintf("Summary (%s):\n%s\n\n", ddg.AbstractURL, ddg.AbstractText))
	}
	for i, rt := range ddg.RelatedTopics {
		if i >= in.MaxResults {
			break
		}
		if rt.Text != "" {
			b.WriteString(fmt.Sprintf("- %s (%s)\n", rt.Text, rt.FirstURL))
		}
	}
	return truncation.Truncate(strings.TrimSpace(b.String())).Text, nil
}
