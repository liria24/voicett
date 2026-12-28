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
	// ErrNotFound maps missing resource errors to HTTP 404.
	ErrNotFound = errors.New("not found")
	// ErrConflict maps resource conflicts (e.g. duplicate slug) to HTTP 409.
	ErrConflict = errors.New("conflict")
	// ErrTooManyRequests maps rate-limit errors to HTTP 429.
	ErrTooManyRequests = errors.New("too many requests")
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

// Config configures the lightweight voicett HTTP server.
type Config struct {
	Addr                 string
	BootID               string
	ShutdownPriority     int
	HealthMetaProvider   HealthMetaProvider
	TelemetryBearerToken string
	OIDCVerifier         TokenVerifier
	AllowStaticBearer    bool
}

// Server serves sleep-safe GET /health, OIDC-protected GET /v1/telemetry,
// and strictly OIDC-only GET /v1/admin/* observability endpoints.
type Server struct {
	cfg                             Config
	bootID                          string
	healthFn                        HealthProvider
	telemetryFn                     atomic.Pointer[func(context.Context) (any, error)]
	adminOwnersFn                   atomic.Pointer[func(context.Context) (any, error)]
	adminOverviewFn                 atomic.Pointer[func(context.Context) (any, error)]
	adminTimeSeriesFn               atomic.Pointer[func(context.Context, string) (any, error)]
	adminGuildsFn                   atomic.Pointer[func(context.Context, string, int) (any, error)]
	adminActivityFn                 atomic.Pointer[func(context.Context, int) (any, error)]
	adminFeedbackListFn             atomic.Pointer[func(context.Context, string, int) (any, error)]
	adminFeedbackUpdateFn           atomic.Pointer[func(context.Context, int64, string) (any, error)]
	adminChangelogListFn            atomic.Pointer[func(context.Context, string, int) (any, error)]
	adminChangelogCreateFn          atomic.Pointer[func(context.Context, []byte) (any, error)]
	adminChangelogUpsertSlugFn      atomic.Pointer[func(context.Context, string, []byte) (any, error)]
	adminChangelogUpdateFn          atomic.Pointer[func(context.Context, int64, []byte) (any, error)]
	adminChangelogSyncDiscordFn     atomic.Pointer[func(context.Context, int64) (any, error)]
	adminChangelogDraftFailureFn    atomic.Pointer[func(context.Context, []byte) (any, error)]
	adminChangelogDeleteFn          atomic.Pointer[func(context.Context, int64) (any, error)]
	adminOfficialServerGetFn        atomic.Pointer[func(context.Context, string, string) (any, error)]
	adminOfficialServerUpdateFn     atomic.Pointer[func(context.Context, string, []byte) (any, error)]
	adminOfficialServerResetFn      atomic.Pointer[func(context.Context, string) (any, error)]
	adminOfficialServerTestReviewFn atomic.Pointer[func(context.Context) (any, error)]
	adminPresenceGetFn              atomic.Pointer[func(context.Context) (any, error)]
	adminPresenceUpdateFn           atomic.Pointer[func(context.Context, []byte) (any, error)]
	adminPresenceResetFn            atomic.Pointer[func(context.Context) (any, error)]
	adminFlagsListFn                atomic.Pointer[func(context.Context) (any, error)]
	adminFlagsUpdateFn              atomic.Pointer[func(context.Context, string, []byte) (any, error)]
	adminFlagsResetFn               atomic.Pointer[func(context.Context, string) (any, error)]
	adminSecurityFn                 atomic.Pointer[func(context.Context) (any, error)]
	secTracker                      atomic.Pointer[security.Tracker]
	lastAuthWarnNs                  atomic.Int64
	logger                          *slog.Logger

	snapMu         sync.RWMutex
	snapCache      map[string]cachedJSONPayload
	snapInvalidGen map[string]uint64
	snapGroup      singleflight.Group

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

// SetAdminChangelogListProvider registers the handler backing GET /v1/admin/changelog.
func (s *Server) SetAdminChangelogListProvider(fn func(context.Context, string, int) (any, error)) {
	if fn == nil {
		s.adminChangelogListFn.Store(nil)
		return
	}
	s.adminChangelogListFn.Store(&fn)
}

// SetAdminChangelogCreateProvider registers the handler backing POST /v1/admin/changelog.
func (s *Server) SetAdminChangelogCreateProvider(fn func(context.Context, []byte) (any, error)) {
	if fn == nil {
		s.adminChangelogCreateFn.Store(nil)
		return
	}
	s.adminChangelogCreateFn.Store(&fn)
}

// SetAdminChangelogUpsertBySlugProvider registers the handler backing PUT /v1/admin/changelog/slug/{slug}.
func (s *Server) SetAdminChangelogUpsertBySlugProvider(fn func(context.Context, string, []byte) (any, error)) {
	if fn == nil {
		s.adminChangelogUpsertSlugFn.Store(nil)
		return
	}
	s.adminChangelogUpsertSlugFn.Store(&fn)
}

// SetAdminChangelogUpdateProvider registers the handler backing PATCH /v1/admin/changelog/{id}.
func (s *Server) SetAdminChangelogUpdateProvider(fn func(context.Context, int64, []byte) (any, error)) {
	if fn == nil {
		s.adminChangelogUpdateFn.Store(nil)
		return
	}
	s.adminChangelogUpdateFn.Store(&fn)
}

// SetAdminChangelogSyncDiscordProvider registers the handler backing POST /v1/admin/changelog/{id}/sync-discord.
func (s *Server) SetAdminChangelogSyncDiscordProvider(fn func(context.Context, int64) (any, error)) {
	if fn == nil {
		s.adminChangelogSyncDiscordFn.Store(nil)
		return
	}
	s.adminChangelogSyncDiscordFn.Store(&fn)
}

// SetAdminChangelogDraftFailureProvider registers the handler backing POST /v1/admin/changelog/notify-draft-failure.
func (s *Server) SetAdminChangelogDraftFailureProvider(fn func(context.Context, []byte) (any, error)) {
	if fn == nil {
		s.adminChangelogDraftFailureFn.Store(nil)
		return
	}
	s.adminChangelogDraftFailureFn.Store(&fn)
}

// SetAdminChangelogDeleteProvider registers the handler backing DELETE /v1/admin/changelog/{id}.
func (s *Server) SetAdminChangelogDeleteProvider(fn func(context.Context, int64) (any, error)) {
	if fn == nil {
		s.adminChangelogDeleteFn.Store(nil)
		return
	}
	s.adminChangelogDeleteFn.Store(&fn)
}

// SetAdminOfficialServerGetProvider registers the handler backing GET /v1/admin/official-server.
func (s *Server) SetAdminOfficialServerGetProvider(fn func(context.Context, string, string) (any, error)) {
	if fn == nil {
		s.adminOfficialServerGetFn.Store(nil)
		return
	}
	s.adminOfficialServerGetFn.Store(&fn)
}

// SetAdminOfficialServerUpdateProvider registers the handler backing PUT /v1/admin/official-server.
func (s *Server) SetAdminOfficialServerUpdateProvider(fn func(context.Context, string, []byte) (any, error)) {
	if fn == nil {
		s.adminOfficialServerUpdateFn.Store(nil)
		return
	}
	s.adminOfficialServerUpdateFn.Store(&fn)
}

// SetAdminOfficialServerResetProvider registers the handler backing DELETE /v1/admin/official-server.
func (s *Server) SetAdminOfficialServerResetProvider(fn func(context.Context, string) (any, error)) {
	if fn == nil {
		s.adminOfficialServerResetFn.Store(nil)
		return
	}
	s.adminOfficialServerResetFn.Store(&fn)
}

// SetAdminOfficialServerTestReviewProvider registers the handler backing POST /v1/admin/official-server/test-review.
func (s *Server) SetAdminOfficialServerTestReviewProvider(fn func(context.Context) (any, error)) {
	if fn == nil {
		s.adminOfficialServerTestReviewFn.Store(nil)
		return
	}
	s.adminOfficialServerTestReviewFn.Store(&fn)
}

// SetAdminPresenceGetProvider registers the handler backing GET /v1/admin/presence.
func (s *Server) SetAdminPresenceGetProvider(fn func(context.Context) (any, error)) {
	if fn == nil {
		s.adminPresenceGetFn.Store(nil)
		return
	}
	s.adminPresenceGetFn.Store(&fn)
}

// SetAdminPresenceUpdateProvider registers the handler backing PUT /v1/admin/presence.
func (s *Server) SetAdminPresenceUpdateProvider(fn func(context.Context, []byte) (any, error)) {
	if fn == nil {
		s.adminPresenceUpdateFn.Store(nil)
		return
	}
	s.adminPresenceUpdateFn.Store(&fn)
}

// SetAdminPresenceResetProvider registers the handler backing DELETE /v1/admin/presence.
func (s *Server) SetAdminPresenceResetProvider(fn func(context.Context) (any, error)) {
	if fn == nil {
		s.adminPresenceResetFn.Store(nil)
		return
	}
	s.adminPresenceResetFn.Store(&fn)
}

// SetAdminFlagsListProvider registers the handler backing GET /v1/admin/flags.
func (s *Server) SetAdminFlagsListProvider(fn func(context.Context) (any, error)) {
	if fn == nil {
		s.adminFlagsListFn.Store(nil)
		return
	}
	s.adminFlagsListFn.Store(&fn)
}

// SetAdminFlagsUpdateProvider registers the handler backing PUT /v1/admin/flags/{key}.
func (s *Server) SetAdminFlagsUpdateProvider(fn func(context.Context, string, []byte) (any, error)) {
	if fn == nil {
		s.adminFlagsUpdateFn.Store(nil)
		return
	}
	s.adminFlagsUpdateFn.Store(&fn)
}

// SetAdminFlagsResetProvider registers the handler backing DELETE /v1/admin/flags/{key}.
func (s *Server) SetAdminFlagsResetProvider(fn func(context.Context, string) (any, error)) {
	if fn == nil {
		s.adminFlagsResetFn.Store(nil)
		return
	}
	s.adminFlagsResetFn.Store(&fn)
}

// SetAdminSecurityProvider registers the handler backing GET /v1/admin/security.
func (s *Server) SetAdminSecurityProvider(fn func(context.Context) (any, error)) {
	if fn == nil {
		s.adminSecurityFn.Store(nil)
		return
	}
	s.adminSecurityFn.Store(&fn)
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

// Shutdown gracefully drains HTTP connections.
func (s *Server) Shutdown(ctx context.Context) error {
	s.healthy.Store(false)
	if s.server != nil {
		return s.server.Shutdown(ctx)
	}
	return nil
}
