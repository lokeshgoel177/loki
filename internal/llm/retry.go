package llm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// requestDecorator mutates an outgoing HTTP request (e.g. headers, auth, SigV4).
type requestDecorator func(*http.Request, []byte) error

// doJSONStreamWithRetry posts a JSON payload with jittered exponential backoff on
// transient network failures and retryable HTTP status codes.
func doJSONStreamWithRetry(
	ctx context.Context,
	client *http.Client,
	providerName string,
	endpoint string,
	payload []byte,
	maxRetries int,
	baseBackoff time.Duration,
	decorate requestDecorator,
) (*http.Response, error) {
	if client == nil {
		client = NewPooledHTTPClient()
	}
	if baseBackoff <= 0 {
		baseBackoff = defaultBaseBackoff
	}

	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			wait := jitteredBackoff(baseBackoff, attempt-1)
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
			return nil, fmt.Errorf("llm: create %s request: %w", providerName, err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		if decorate != nil {
			if err := decorate(httpReq, payload); err != nil {
				return nil, fmt.Errorf("llm: sign/auth %s request: %w", providerName, err)
			}
		}

		resp, err := client.Do(httpReq)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = fmt.Errorf("llm: %s request failed: %w", providerName, err)
			continue
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}

		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		resp.Body.Close()

		apiErr := fmt.Errorf("llm: %s API status %d: %s", providerName, resp.StatusCode, strings.TrimSpace(string(errBody)))
		if !isRetryableStatus(resp.StatusCode) {
			return nil, apiErr
		}
		lastErr = apiErr
	}

	return nil, lastErr
}

// normalizeRetrySettings validates retry count and base backoff uniformly.
func normalizeRetrySettings(maxRetries int, baseBackoff time.Duration) (int, time.Duration) {
	if maxRetries < 0 {
		maxRetries = 0
	} else if maxRetries == 0 {
		maxRetries = defaultMaxRetries
	}
	if baseBackoff <= 0 {
		baseBackoff = defaultBaseBackoff
	}
	return maxRetries, baseBackoff
}
