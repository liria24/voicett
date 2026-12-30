package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/security"
	"github.com/liria24/voicett/internal/supervisor"
	"golang.org/x/sync/singleflight"
)

const (
	minGzipBytes         = 512
	maxPooledBufferBytes = 512 * 1024
	maxSnapCacheEntries  = 64
	ownersSnapTTL        = 5 * time.Second
	adminSnapTTL         = 2 * time.Second
)

var (
	// ErrBadRequest maps provider input errors to HTTP 400.
	ErrBadRequest = errors.New("bad request")
	// ErrForbidden maps ownership or scope violations to HTTP 403.
	ErrForbidden = errors.New("forbidden")
	// ErrNotFound maps missing resource errors to HTTP 404.
	ErrNotFound = errors.New("not found")
	// ErrConflict maps resource conflicts (e.g. duplicate slug) to HTTP 409.
	ErrConflict = errors.New("conflict")
	// ErrTooManyRequests maps rate-limit errors to HTTP 429.
	ErrTooManyRequests = errors.New("too many requests")
	// ErrServiceUnavailable maps upstream/dependency unavailability (e.g. disconnected Discord client) to HTTP 503.
	ErrServiceUnavailable = errors.New("service unavailable")
)

// HealthProvider supplies current module statuses for GET /health.
type HealthProvider func() map[string]bool

// HealthMeta supplies optional boot handoff and draining metadata for GET /health.
type HealthMeta struct {
	BootMode string
	Draining bool
}

// HealthMetaProvider returns live HealthMeta without blocking or waking TTS engines.
type HealthMetaProvider func() HealthMeta

// TokenVerifier validates incoming OIDC JWT bearer tokens.
type TokenVerifier interface {
	Verify(ctx context.Context, rawToken string) (oidc.VerifiedClaims, error)
}

// DelegationTokenVerifier validates short-lived ES256 X-Voicett-Actor-Token JWTs for /v1/studio/* (C4).
type DelegationTokenVerifier interface {
	Verify(rawToken string) (oidc.StudioActorClaims, error)
}

// Config configures the lightweight voicett HTTP server.
type Config struct {
	Addr                     string
	BootID                   string
	ShutdownPriority         int
	HealthMetaProvider       HealthMetaProvider
	TelemetryBearerToken     string
	OIDCVerifier             TokenVerifier
	StudioOIDCVerifier       TokenVerifier
	StudioDelegationVerifier DelegationTokenVerifier
	AllowStaticBearer        bool
}

// Handlers groups all telemetry, OIDC-protected admin API, and two-stage Studio API callbacks served by Server.
type Handlers struct {
	Telemetry func(context.Context) (any, error)

	AdminOwners     func(context.Context) (any, error)
	AdminOverview   func(context.Context) (any, error)
	AdminTimeSeries func(context.Context, string) (any, error)
	AdminGuilds     func(context.Context, string, int) (any, error)
	AdminActivity   func(context.Context, int) (any, error)
	AdminSecurity   func(context.Context) (any, error)

	AdminFeedbackList   func(context.Context, string, int) (any, error)
	AdminFeedbackUpdate func(context.Context, int64, string) (any, error)

	AdminChangelogList         func(context.Context, string, int) (any, error)
	AdminChangelogCreate       func(context.Context, []byte) (any, error)
	AdminChangelogUpsertBySlug func(context.Context, string, []byte) (any, error)
	AdminChangelogUpdate       func(context.Context, int64, []byte) (any, error)
	AdminChangelogSyncDiscord  func(context.Context, int64) (any, error)
	AdminChangelogDraftFailure func(context.Context, []byte) (any, error)
	AdminChangelogDelete       func(context.Context, int64) (any, error)

	AdminOfficialServerGet        func(context.Context, string, string) (any, error)
	AdminOfficialServerUpdate     func(context.Context, string, []byte) (any, error)
	AdminOfficialServerReset      func(context.Context, string) (any, error)
	AdminOfficialServerTestReview func(context.Context) (any, error)

	AdminPresenceGet    func(context.Context) (any, error)
	AdminPresenceUpdate func(context.Context, []byte) (any, error)
	AdminPresenceReset  func(context.Context) (any, error)

	AdminFlagsList   func(context.Context) (any, error)
	AdminFlagsUpdate func(context.Context, string, []byte) (any, error)
	AdminFlagsReset  func(context.Context, string) (any, error)

	StudioWorkspacesList     func(context.Context, oidc.StudioActorClaims) (any, error)
	StudioWorkspacesCreate   func(context.Context, oidc.StudioActorClaims, []byte) (any, error)
	StudioWorkspaceGet       func(context.Context, oidc.StudioActorClaims, string) (any, error)
	StudioWorkspaceUpdate    func(context.Context, oidc.StudioActorClaims, string, []byte) (any, error)
	StudioWorkspaceDelete    func(context.Context, oidc.StudioActorClaims, string) (any, error)
	StudioSessionsList       func(context.Context, oidc.StudioActorClaims, string) (any, error)
	StudioSessionsCreate     func(context.Context, oidc.StudioActorClaims, string, []byte) (any, error)
	StudioSessionUpdate      func(context.Context, oidc.StudioActorClaims, string, string, []byte) (any, error)
	StudioSessionDelete      func(context.Context, oidc.StudioActorClaims, string, string) (any, error)
	StudioSessionRotateToken func(context.Context, oidc.StudioActorClaims, string, string) (any, error)
	StudioBindingsList       func(context.Context, oidc.StudioActorClaims, string) (any, error)
	StudioBindingsUpsert     func(context.Context, oidc.StudioActorClaims, string, []byte) (any, error)
	StudioBindingsDelete     func(context.Context, oidc.StudioActorClaims, string, int64) (any, error)
	StudioDictList           func(context.Context, oidc.StudioActorClaims, string) (any, error)
	StudioDictUpsert         func(context.Context, oidc.StudioActorClaims, string, []byte) (any, error)
	StudioDictDelete         func(context.Context, oidc.StudioActorClaims, string, int64) (any, error)
	StudioWorkspaceStatus    func(context.Context, oidc.StudioActorClaims, string) (any, error)

	OBSWebSocket http.HandlerFunc
}

// Server serves sleep-safe GET /health, OIDC-protected GET /v1/telemetry,
// and strictly OIDC-only /v1/admin/* observability and management endpoints.
type Server struct {
	cfg            Config
	bootID         string
	healthFn       HealthProvider
	handlers       atomic.Pointer[Handlers]
	secTracker     atomic.Pointer[security.Tracker]
	lastAuthWarnNs atomic.Int64
	logger         *slog.Logger

	snapMu         sync.RWMutex
	snapCache      map[string]cachedJSONPayload
	snapInvalidGen map[string]uint64
	snapGroup      singleflight.Group

	server  *http.Server
	healthy atomic.Bool
}

// SetHandlers replaces the active telemetry and admin handler set atomically.
func (s *Server) SetHandlers(h Handlers) {
	cp := h
	s.handlers.Store(&cp)
}

func (s *Server) currentHandlers() Handlers {
	if p := s.handlers.Load(); p != nil {
		return *p
	}
	return Handlers{}
}

// SetSecurityTracker attaches a lightweight in-memory security telemetry tracker.
func (s *Server) SetSecurityTracker(tracker *security.Tracker) {
	s.secTracker.Store(tracker)
}

// BootID returns the opaque process boot identifier exposed via /health.
func (s *Server) BootID() string { return s.bootID }

func generateBootID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return hex.EncodeToString(raw[:])
	}
	return fmt.Sprintf("boot-%x", time.Now().UTC().UnixNano())
}

// NewServer constructs the lightweight HTTP Server module.
func NewServer(cfg Config, healthFn HealthProvider, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	if strings.TrimSpace(cfg.Addr) == "" {
		cfg.Addr = ":8080"
	}
	bootID := strings.TrimSpace(cfg.BootID)
	if bootID == "" {
		bootID = generateBootID()
	}
	s := &Server{
		cfg:            cfg,
		bootID:         bootID,
		healthFn:       healthFn,
		logger:         logger.With(slog.String("module", "http")),
		snapCache:      make(map[string]cachedJSONPayload),
		snapInvalidGen: make(map[string]uint64),
	}
	s.server = &http.Server{
		Addr:              cfg.Addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       15 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
	return s
}

// Name returns the supervisor module name.
func (s *Server) Name() string { return "http" }

// ShutdownPriority returns the configured shutdown phase (defaulting to ShutdownPriorityIngress).
func (s *Server) ShutdownPriority() int {
	if s.cfg.ShutdownPriority > 0 {
		return s.cfg.ShutdownPriority
	}
	return supervisor.ShutdownPriorityIngress
}

func (s *Server) isDraining() bool {
	if s.cfg.HealthMetaProvider == nil {
		return false
	}
	return s.cfg.HealthMetaProvider().Draining
}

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
	mux.HandleFunc("GET /v1/admin/activity", s.handleAdminActivity)
	mux.HandleFunc("GET /v1/admin/feedback", s.handleAdminFeedbackList)
	mux.HandleFunc("PATCH /v1/admin/feedback/{id}", s.handleAdminFeedbackUpdate)
	mux.HandleFunc("GET /v1/admin/changelog", s.handleAdminChangelogList)
	mux.HandleFunc("POST /v1/admin/changelog", s.handleAdminChangelogCreate)
	mux.HandleFunc("PUT /v1/admin/changelog/slug/{slug}", s.handleAdminChangelogUpsertBySlug)
	mux.HandleFunc("POST /v1/admin/changelog/notify-draft-failure", s.handleAdminChangelogDraftFailure)
	mux.HandleFunc("PATCH /v1/admin/changelog/{id}", s.handleAdminChangelogUpdate)
	mux.HandleFunc("POST /v1/admin/changelog/{id}/sync-discord", s.handleAdminChangelogSyncDiscord)
	mux.HandleFunc("DELETE /v1/admin/changelog/{id}", s.handleAdminChangelogDelete)
	mux.HandleFunc("GET /v1/admin/official-server", s.handleAdminOfficialServerGet)
	mux.HandleFunc("PUT /v1/admin/official-server", s.handleAdminOfficialServerUpdate)
	mux.HandleFunc("DELETE /v1/admin/official-server", s.handleAdminOfficialServerReset)
	mux.HandleFunc("POST /v1/admin/official-server/test-review", s.handleAdminOfficialServerTestReview)
	mux.HandleFunc("GET /v1/admin/presence", s.handleAdminPresenceGet)
	mux.HandleFunc("PUT /v1/admin/presence", s.handleAdminPresenceUpdate)
	mux.HandleFunc("DELETE /v1/admin/presence", s.handleAdminPresenceReset)
	mux.HandleFunc("GET /v1/admin/flags", s.handleAdminFlagsList)
	mux.HandleFunc("PUT /v1/admin/flags/{key}", s.handleAdminFlagsUpdate)
	mux.HandleFunc("DELETE /v1/admin/flags/{key}", s.handleAdminFlagsReset)
	mux.HandleFunc("GET /v1/admin/security", s.handleAdminSecurity)
	mux.HandleFunc("GET /v1/studio/workspaces", s.handleStudioWorkspacesList)
	mux.HandleFunc("POST /v1/studio/workspaces", s.handleStudioWorkspacesCreate)
	mux.HandleFunc("GET /v1/studio/workspaces/{id}", s.handleStudioWorkspaceGet)
	mux.HandleFunc("PATCH /v1/studio/workspaces/{id}", s.handleStudioWorkspaceUpdate)
	mux.HandleFunc("DELETE /v1/studio/workspaces/{id}", s.handleStudioWorkspaceDelete)
	mux.HandleFunc("GET /v1/studio/workspaces/{id}/sessions", s.handleStudioSessionsList)
	mux.HandleFunc("POST /v1/studio/workspaces/{id}/sessions", s.handleStudioSessionsCreate)
	mux.HandleFunc("PATCH /v1/studio/workspaces/{id}/sessions/{sid}", s.handleStudioSessionUpdate)
	mux.HandleFunc("DELETE /v1/studio/workspaces/{id}/sessions/{sid}", s.handleStudioSessionDelete)
	mux.HandleFunc("POST /v1/studio/workspaces/{id}/sessions/{sid}/rotate-token", s.handleStudioSessionRotateToken)
	mux.HandleFunc("GET /v1/studio/workspaces/{id}/bindings", s.handleStudioBindingsList)
	mux.HandleFunc("PUT /v1/studio/workspaces/{id}/bindings", s.handleStudioBindingsUpsert)
	mux.HandleFunc("DELETE /v1/studio/workspaces/{id}/bindings/{bid}", s.handleStudioBindingsDelete)
	mux.HandleFunc("GET /v1/studio/workspaces/{id}/dict", s.handleStudioDictList)
	mux.HandleFunc("PUT /v1/studio/workspaces/{id}/dict", s.handleStudioDictUpsert)
	mux.HandleFunc("DELETE /v1/studio/workspaces/{id}/dict/{eid}", s.handleStudioDictDelete)
	mux.HandleFunc("GET /v1/studio/workspaces/{id}/status", s.handleStudioWorkspaceStatus)
	mux.HandleFunc("GET /v1/obs/ws", s.handleOBSWebSocket)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "*" {
			h, pattern := mux.Handler(r)
			if pattern != "" {
				// Avoid a second ServeMux lookup for static routes (e.g. GET /health,
				// GET /v1/admin/security); only wildcard routes need mux.ServeHTTP to
				// populate PathValue parameters.
				if strings.Contains(pattern, "{") {
					mux.ServeHTTP(w, r)
					return
				}
				h.ServeHTTP(w, r)
				return
			}
			sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
			h.ServeHTTP(sw, r)
			if sw.status == http.StatusNotFound {
				if tr := s.secTracker.Load(); tr != nil {
					tr.RecordHTTPNotFoundProbe(r.URL.Path)
				}
			}
			return
		}
		mux.ServeHTTP(w, r)
	})
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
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

func (s *Server) handleOBSWebSocket(w http.ResponseWriter, r *http.Request) {
	if s.isDraining() {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "service draining", http.StatusServiceUnavailable)
		return
	}
	h := s.currentHandlers().OBSWebSocket
	if h == nil {
		http.Error(w, "obs websocket unavailable", http.StatusServiceUnavailable)
		return
	}
	h(w, r)
}

// Shutdown gracefully drains HTTP connections.
func (s *Server) Shutdown(ctx context.Context) error {
	s.healthy.Store(false)
	if s.server != nil {
		return s.server.Shutdown(ctx)
	}
	return nil
}
