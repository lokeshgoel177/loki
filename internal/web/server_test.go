package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/session"
)

func TestWebServer_EmbeddedDashboardAuthAndAPI(t *testing.T) {
	broker := events.NewEventBroker()
	mgr := session.NewManager(broker)
	mgr.CreateSession("/tmp/demo", "main")

	srv, err := NewServer(Config{AuthToken: "secret-token"}, mgr, broker)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// 1. Unauthenticated request is rejected
	req := httptest.NewRequest(http.MethodGet, "/api/metrics", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// 2. Embedded dashboard HTML served with valid bearer token
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Loki agentd Dashboard") {
		t.Fatalf("expected embedded dashboard HTML, got code=%d", rec.Code)
	}

	// 3. /api/sessions returns created session
	req = httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/sessions, got %d", rec.Code)
	}
	var sessions []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &sessions); err != nil || len(sessions) != 1 {
		t.Fatalf("unexpected sessions response: %s (err=%v)", rec.Body.String(), err)
	}

	// 4. Agent Protocol /threads + /runs/stream SSE verification
	req = httptest.NewRequest(http.MethodPost, "/threads", strings.NewReader(`{"metadata":{"working_dir":"/work"}}`))
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "thread_id") {
		t.Fatalf("expected 200 thread creation, got %d: %s", rec.Code, rec.Body.String())
	}
	var tr map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &tr)

	req = httptest.NewRequest(http.MethodPost, "/threads/"+tr["thread_id"]+"/runs/stream", strings.NewReader(`{"assistant_id":"native","input":{"prompt":"hi"}}`))
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("expected SSE [DONE], got %d: %s", rec.Code, rec.Body.String())
	}
}
