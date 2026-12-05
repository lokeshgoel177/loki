package web

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/session"
)

//go:embed static/*
var staticFS embed.FS

// Config configures the embedded web dashboard and optional secure remote gateway.
type Config struct {
	ListenAddr   string // e.g. "127.0.0.1:7777"
	AuthToken    string // Optional bearer token for remote access
	TLSCertFile  string // Optional TLS certificate path
	TLSKeyFile   string // Optional TLS private key path
	ClientCAFile string // Optional CA bundle for mTLS client verification
}

// Server serves the embedded dashboard, REST metrics/sessions API, and SSE stream.
type Server struct {
	cfg       Config
	sessions  *session.Manager
	broker    *events.EventBroker
	startedAt time.Time
	httpSrv   *http.Server
	listener  net.Listener
}

// NewServer constructs a web dashboard Server.
func NewServer(cfg Config, sessions *session.Manager, broker *events.EventBroker) (*Server, error) {
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:0"
	}
	s := &Server{
		cfg:       cfg,
		sessions:  sessions,
		broker:    broker,
		startedAt: time.Now().UTC(),
	}

	mux := http.NewServeMux()
	subFS, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	mux.Handle("/", s.withAuth(http.FileServer(http.FS(subFS))))
	mux.Handle("/api/metrics", s.withAuth(http.HandlerFunc(s.handleMetrics)))
	mux.Handle("/api/sessions", s.withAuth(http.HandlerFunc(s.handleSessions)))
	mux.Handle("/api/events", s.withAuth(http.HandlerFunc(s.handleEvents)))

	s.httpSrv = &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	if cfg.TLSCertFile != "" && cfg.TLSKeyFile != "" {
		tlsCfg, err := buildTLSConfig(cfg)
		if err != nil {
			return nil, err
		}
		s.httpSrv.TLSConfig = tlsCfg
	}

	return s, nil
}

func buildTLSConfig(cfg Config) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("web: load tls keypair: %w", err)
	}
	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	if cfg.ClientCAFile != "" {
		caBytes, err := os.ReadFile(cfg.ClientCAFile)
		if err != nil {
			return nil, fmt.Errorf("web: read client CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caBytes) {
			return nil, fmt.Errorf("web: invalid client CA PEM")
		}
		tlsCfg.ClientCAs = pool
		tlsCfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return tlsCfg, nil
}

// Handler returns the configured HTTP handler (useful for httptest).
func (s *Server) Handler() http.Handler {
	return s.httpSrv.Handler
}

// Start begins listening in the background.
func (s *Server) Start() (string, error) {
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return "", err
	}
	if s.httpSrv.TLSConfig != nil {
		ln = tls.NewListener(ln, s.httpSrv.TLSConfig)
	}
	s.listener = ln
	go func() {
		_ = s.httpSrv.Serve(ln)
	}()
	return ln.Addr().String(), nil
}

// Stop gracefully shuts down the HTTP server.
func (s *Server) Stop(ctx context.Context) error {
	return s.httpSrv.Shutdown(ctx)
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.AuthToken != "" {
			token := ""
			if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
				token = strings.TrimPrefix(auth, "Bearer ")
			} else if q := r.URL.Query().Get("token"); q != "" {
				token = q
			}
			if subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.AuthToken)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	active := 0
	if s.sessions != nil {
		active = s.sessions.Count()
	}
	writeJSON(w, map[string]any{
		"pid":             os.Getpid(),
		"uptime_seconds":  int64(time.Since(s.startedAt).Seconds()),
		"active_sessions": active,
		"alloc_bytes":     ms.Alloc,
		"sys_bytes":       ms.Sys,
		"goroutines":      runtime.NumGoroutine(),
	})
}

func (s *Server) handleSessions(w http.ResponseWriter, _ *http.Request) {
	type item struct {
		ID         string `json:"id"`
		WorkingDir string `json:"working_dir"`
		State      string `json:"state"`
	}
	var out []item
	if s.sessions != nil {
		for _, sess := range s.sessions.List() {
			out = append(out, item{
				ID:         sess.ID,
				WorkingDir: sess.WorkingDir,
				State:      string(sess.GetState()),
			})
		}
	}
	writeJSON(w, out)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if s.broker == nil {
		http.Error(w, "event broker unavailable", http.StatusServiceUnavailable)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	subID := fmt.Sprintf("web-%d", time.Now().UnixNano())
	sub := s.broker.Subscribe(subID, []string{">"})
	defer s.broker.Unsubscribe(subID)

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-sub.Queue:
			if !ok {
				return
			}
			b, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", string(b))
			flusher.Flush()
		}
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
