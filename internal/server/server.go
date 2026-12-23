package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/supervisor"
)

var (
	// ErrBadRequest maps provider input errors to HTTP 400.
	ErrBadRequest = errors.New("bad request")
	// ErrNotFound maps missing resource errors to HTTP 404.
	ErrNotFound = errors.New("not found")
)

// HealthProvider supplies current module statuses for GET /health.
type HealthProvider func() map[string]bool

// TokenVerifier validates incoming OIDC JWT bearer tokens.
type TokenVerifier interface {
	Verify(ctx context.Context, rawToken string) (oidc.VerifiedClaims, error)
}

// Config configures the lightweight voicett HTTP server.
type Config struct {
	Addr                 string
	TelemetryBearerToken string
	OIDCVerifier         TokenVerifier
	AllowStaticBearer    bool
}

// Server serves sleep-safe GET /health, OIDC-protected GET /v1/telemetry,
// and strictly OIDC-only GET /v1/admin/* observability endpoints.
type Server struct {
	cfg                   Config
	healthFn              HealthProvider
	telemetryFn           atomic.Pointer[func(context.Context) (any, error)]
	adminOwnersFn         atomic.Pointer[func(context.Context) (any, error)]
	adminOverviewFn       atomic.Pointer[func(context.Context) (any, error)]
	adminTimeSeriesFn     atomic.Pointer[func(context.Context, string) (any, error)]
	adminGuildsFn         atomic.Pointer[func(context.Context, string, int) (any, error)]
	adminUptimeFn         atomic.Pointer[func(context.Context, string) (any, error)]
	adminActivityFn       atomic.Pointer[func(context.Context, int) (any, error)]
	adminFeedbackListFn   atomic.Pointer[func(context.Context, string, int) (any, error)]
	adminFeedbackUpdateFn atomic.Pointer[func(context.Context, int64, string) (any, error)]
	logger                *slog.Logger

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

// SetAdminOwnersProvider registers the handler backing GET /v1/admin/owners.
func (s *Server) SetAdminOwnersProvider(fn func(context.Context) (any, error)) {
	if fn == nil {
		s.adminOwnersFn.Store(nil)
		return
	}
	s.adminOwnersFn.Store(&fn)
}

// SetAdminOverviewProvider registers the handler backing GET /v1/admin/overview.
func (s *Server) SetAdminOverviewProvider(fn func(context.Context) (any, error)) {
	if fn == nil {
		s.adminOverviewFn.Store(nil)
		return
	}
	s.adminOverviewFn.Store(&fn)
}

// SetAdminTimeSeriesProvider registers the handler backing GET /v1/admin/timeseries.
func (s *Server) SetAdminTimeSeriesProvider(fn func(context.Context, string) (any, error)) {
	if fn == nil {
		s.adminTimeSeriesFn.Store(nil)
		return
	}
	s.adminTimeSeriesFn.Store(&fn)
}

// SetAdminGuildsProvider registers the handler backing GET /v1/admin/guilds.
func (s *Server) SetAdminGuildsProvider(fn func(context.Context, string, int) (any, error)) {
	if fn == nil {
		s.adminGuildsFn.Store(nil)
		return
	}
	s.adminGuildsFn.Store(&fn)
}

// SetAdminUptimeProvider registers the handler backing GET /v1/admin/uptime.
func (s *Server) SetAdminUptimeProvider(fn func(context.Context, string) (any, error)) {
	if fn == nil {
		s.adminUptimeFn.Store(nil)
		return
	}
	s.adminUptimeFn.Store(&fn)
}

// SetAdminActivityProvider registers the handler backing GET /v1/admin/activity.
func (s *Server) SetAdminActivityProvider(fn func(context.Context, int) (any, error)) {
	if fn == nil {
		s.adminActivityFn.Store(nil)
		return
	}
	s.adminActivityFn.Store(&fn)
}

// SetAdminFeedbackListProvider registers the handler backing GET /v1/admin/feedback.
func (s *Server) SetAdminFeedbackListProvider(fn func(context.Context, string, int) (any, error)) {
	if fn == nil {
		s.adminFeedbackListFn.Store(nil)
		return
	}
	s.adminFeedbackListFn.Store(&fn)
}

// SetAdminFeedbackUpdateProvider registers the handler backing PATCH /v1/admin/feedback/{id}.
func (s *Server) SetAdminFeedbackUpdateProvider(fn func(context.Context, int64, string) (any, error)) {
	if fn == nil {
		s.adminFeedbackUpdateFn.Store(nil)
		return
	}
	s.adminFeedbackUpdateFn.Store(&fn)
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
	mux.HandleFunc("GET /v1/admin/owners", s.handleAdminOwners)
	mux.HandleFunc("GET /v1/admin/overview", s.handleAdminOverview)
	mux.HandleFunc("GET /v1/admin/timeseries", s.handleAdminTimeSeries)
	mux.HandleFunc("GET /v1/admin/guilds", s.handleAdminGuilds)
	mux.HandleFunc("GET /v1/admin/uptime", s.handleAdminUptime)
	mux.HandleFunc("GET /v1/admin/activity", s.handleAdminActivity)
	mux.HandleFunc("GET /v1/admin/feedback", s.handleAdminFeedbackList)
	mux.HandleFunc("PATCH /v1/admin/feedback/{id}", s.handleAdminFeedbackUpdate)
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

func (s *Server) handleAdminOwners(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminOwnersFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin owners provider is not configured")
		return
	}
	res, err := (*fnPtr)(r.Context())
	if err != nil {
		s.logger.Error("admin owners snapshot failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "admin_error", "failed to read owners snapshot")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminOverviewFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin overview provider is not configured")
		return
	}
	res, err := (*fnPtr)(r.Context())
	if err != nil {
		s.logger.Error("admin overview snapshot failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "admin_error", "failed to read overview snapshot")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminTimeSeries(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminTimeSeriesFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin timeseries provider is not configured")
		return
	}
	rangeParam := normalizeRangeParam(r.URL.Query().Get("range"))
	res, err := (*fnPtr)(r.Context(), rangeParam)
	if err != nil {
		s.logger.Error("admin timeseries snapshot failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "admin_error", "failed to read timeseries snapshot")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminGuilds(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminGuildsFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin guilds provider is not configured")
		return
	}
	rangeParam := normalizeRangeParam(r.URL.Query().Get("range"))
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = min(parsed, 200)
		}
	}
	res, err := (*fnPtr)(r.Context(), rangeParam, limit)
	if err != nil {
		s.logger.Error("admin guilds snapshot failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "admin_error", "failed to read guilds snapshot")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminUptime(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminUptimeFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin uptime provider is not configured")
		return
	}
	windowParam := normalizeUptimeWindowParam(r.URL.Query().Get("window"))
	res, err := (*fnPtr)(r.Context(), windowParam)
	if err != nil {
		s.logger.Error("admin uptime snapshot failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "admin_error", "failed to read uptime snapshot")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminActivity(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminActivityFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin activity provider is not configured")
		return
	}
	days := 365
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			days = min(max(parsed, 30), 365)
		}
	}
	res, err := (*fnPtr)(r.Context(), days)
	if err != nil {
		s.logger.Error("admin daily activity snapshot failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "admin_error", "failed to read daily activity snapshot")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func normalizeUptimeWindowParam(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "30d", "90d":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "72h"
	}
}

func (s *Server) handleAdminFeedbackList(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminFeedbackListFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin feedback provider is not configured")
		return
	}
	status := normalizeFeedbackStatusFilter(r.URL.Query().Get("status"))
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = min(parsed, 200)
		}
	}
	res, err := (*fnPtr)(r.Context(), status, limit)
	if err != nil {
		s.logger.Error("admin feedback list failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "admin_error", "failed to load feedback list")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminFeedbackUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminFeedbackUpdateFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin feedback update provider is not configured")
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_id", "feedback id must be a positive integer")
		return
	}
	var payload struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&payload); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	status := strings.ToLower(strings.TrimSpace(payload.Status))
	if status != "open" && status != "resolved" {
		writeJSONError(w, http.StatusBadRequest, "invalid_status", "status must be open or resolved")
		return
	}
	res, err := (*fnPtr)(r.Context(), id, status)
	if err != nil {
		if errors.Is(err, ErrBadRequest) {
			writeJSONError(w, http.StatusBadRequest, "invalid_request", "invalid feedback update request")
			return
		}
		if errors.Is(err, ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "not_found", "feedback item not found")
			return
		}
		s.logger.Error("admin feedback update failed", slog.Int64("id", id), slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "admin_error", "failed to update feedback status")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func normalizeFeedbackStatusFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "open", "resolved":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "all"
	}
}

func normalizeRangeParam(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "24h", "7d", "30d":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "24h"
	}
}

func extractBearerToken(r *http.Request) (string, bool) {
	authzHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authzHeader) < 7 || !strings.EqualFold(authzHeader[:7], "Bearer ") {
		return "", false
	}
	token := strings.TrimSpace(authzHeader[7:])
	return token, token != ""
}

func (s *Server) authenticateAdminOIDC(w http.ResponseWriter, r *http.Request) bool {
	if s.cfg.OIDCVerifier == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "oidc_unavailable", "OIDC authentication is not configured")
		return false
	}
	token, ok := extractBearerToken(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "missing_bearer", "Authorization: Bearer token is required")
		return false
	}
	if _, err := s.cfg.OIDCVerifier.Verify(r.Context(), token); err != nil {
		s.logger.Warn("admin oidc auth rejected", slog.String("path", r.URL.Path), slog.Any("err", err))
		writeJSONError(w, http.StatusUnauthorized, "invalid_token", "OIDC authorization failed")
		return false
	}
	return true
}

func (s *Server) authenticateTelemetry(w http.ResponseWriter, r *http.Request) bool {
	bearerToken := strings.TrimSpace(s.cfg.TelemetryBearerToken)
	allowStatic := bearerToken != "" && (s.cfg.OIDCVerifier == nil || s.cfg.AllowStaticBearer)
	if s.cfg.OIDCVerifier == nil && !allowStatic {
		writeJSONError(w, http.StatusServiceUnavailable, "auth_unavailable", "telemetry authentication is not configured")
		return false
	}
	token, ok := extractBearerToken(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "missing_bearer", "Authorization: Bearer token is required")
		return false
	}
	if s.cfg.OIDCVerifier != nil {
		if _, err := s.cfg.OIDCVerifier.Verify(r.Context(), token); err == nil {
			return true
		} else if !allowStatic {
			s.logger.Warn("telemetry oidc auth rejected", slog.Any("err", err))
		}
	}
	if allowStatic && subtle.ConstantTimeCompare([]byte(token), []byte(bearerToken)) == 1 {
		return true
	}
	writeJSONError(w, http.StatusUnauthorized, "invalid_token", "telemetry authorization failed")
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{
		"error":   code,
		"message": message,
	})
}
