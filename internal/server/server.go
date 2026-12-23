package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/liria24/voicett/internal/supervisor"
)

// HealthProvider supplies current module statuses for GET /health.
type HealthProvider func() map[string]bool

// Config configures the lightweight VoiceTT HTTP server.
type Config struct {
	Addr                 string
	TelemetryBearerToken string
}

// Server serves sleep-safe GET /health and optional Bearer-authenticated GET /v1/telemetry.
type Server struct {
	cfg         Config
	healthFn    HealthProvider
	telemetryFn atomic.Pointer[func(context.Context) (any, error)]
	logger      *slog.Logger

	server  *http.Server
	healthy atomic.Bool
}

// SetTelemetryProvider registers the handler backing GET /v1/telemetry.
func (s *Server) SetTelemetryProvider(fn func(context.Context) (any, error)) {
	if fn == nil {
		s.telemetryFn.Store(nil)
		return
	}
	s.telemetryFn.Store(&fn)
}

// NewServer constructs the lightweight HTTP Server module.
func NewServer(cfg Config, healthFn HealthProvider, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	if strings.TrimSpace(cfg.Addr) == "" {
		cfg.Addr = ":8080"
	}
	s := &Server{
		cfg:      cfg,
		healthFn: healthFn,
		logger:   logger.With(slog.String("module", "http")),
	}
	s.server = &http.Server{
		Addr:              cfg.Addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return s
}

// Name returns the supervisor module name.
func (s *Server) Name() string { return "http" }

// ShutdownPriority stops HTTP ingress before worker modules drain.
func (s *Server) ShutdownPriority() int { return supervisor.ShutdownPriorityIngress }

// Healthy reports whether the HTTP server is currently listening.
func (s *Server) Healthy() bool { return s.healthy.Load() }

// Handler builds the HTTP router.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /v1/telemetry", s.handleTelemetry)
	return mux
}

// Start binds and serves HTTP traffic until ctx is cancelled.
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return err
	}
	s.healthy.Store(true)
	defer s.healthy.Store(false)

	errCh := make(chan error, 1)
	go func() {
		s.logger.Info("http server listening", slog.String("addr", ln.Addr().String()))
		if err := s.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-errCh:
		return err
	}
}

// Shutdown gracefully drains HTTP connections.
func (s *Server) Shutdown(ctx context.Context) error {
	s.healthy.Store(false)
	if s.server != nil {
		return s.server.Shutdown(ctx)
	}
	return nil
}

// handleHealth never contacts voicevox-go so idle teardown remains unaffected.
func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	var modules map[string]bool
	if s.healthFn != nil {
		modules = s.healthFn()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"modules": modules,
	})
}

func (s *Server) handleTelemetry(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateTelemetry(w, r) {
		return
	}
	fnPtr := s.telemetryFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "telemetry_unavailable", "telemetry provider is not configured")
		return
	}
	snap, err := (*fnPtr)(r.Context())
	if err != nil {
		s.logger.Error("telemetry snapshot failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "telemetry_error", "failed to read telemetry snapshot")
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) authenticateTelemetry(w http.ResponseWriter, r *http.Request) bool {
	bearerToken := strings.TrimSpace(s.cfg.TelemetryBearerToken)
	if bearerToken == "" {
		writeJSONError(w, http.StatusServiceUnavailable, "auth_unavailable", "telemetry authentication is not configured")
		return false
	}
	authzHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authzHeader) < 7 || !strings.EqualFold(authzHeader[:7], "Bearer ") {
		writeJSONError(w, http.StatusUnauthorized, "missing_bearer", "Authorization: Bearer token is required")
		return false
	}
	token := strings.TrimSpace(authzHeader[7:])
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(bearerToken)) != 1 {
		writeJSONError(w, http.StatusUnauthorized, "invalid_token", "telemetry authorization failed")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{
		"error":   code,
		"message": message,
	})
}
