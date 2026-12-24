package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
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
	jsonBufPool = sync.Pool{
		New: func() any {
			return bytes.NewBuffer(make([]byte, 0, 4096))
		},
	}
	gzipBufPool = sync.Pool{
		New: func() any {
			return bytes.NewBuffer(make([]byte, 0, 2048))
		},
	}
	gzipWriterPool = sync.Pool{
		New: func() any {
			w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
			return w
		},
	}
)

type cachedJSONPayload struct {
	body      []byte
	etag      string
	expiresAt time.Time
}

var (
	// ErrBadRequest maps provider input errors to HTTP 400.
	ErrBadRequest = errors.New("bad request")
	// ErrNotFound maps missing resource errors to HTTP 404.
	ErrNotFound = errors.New("not found")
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
	cfg                   Config
	bootID                string
	healthFn              HealthProvider
	telemetryFn           atomic.Pointer[func(context.Context) (any, error)]
	adminOwnersFn         atomic.Pointer[func(context.Context) (any, error)]
	adminOverviewFn       atomic.Pointer[func(context.Context) (any, error)]
	adminTimeSeriesFn     atomic.Pointer[func(context.Context, string) (any, error)]
	adminGuildsFn         atomic.Pointer[func(context.Context, string, int) (any, error)]
	adminActivityFn       atomic.Pointer[func(context.Context, int) (any, error)]
	adminFeedbackListFn   atomic.Pointer[func(context.Context, string, int) (any, error)]
	adminFeedbackUpdateFn atomic.Pointer[func(context.Context, int64, string) (any, error)]
	adminSecurityFn       atomic.Pointer[func(context.Context) (any, error)]
	secTracker            atomic.Pointer[security.Tracker]
	lastAuthWarnNs        atomic.Int64
	logger                *slog.Logger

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

const hexDigits = "0123456789abcdef"

// appendJSONString appends s encoded as a strictly RFC 8259-compliant JSON string without reflection.
func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		if start < i {
			dst = append(dst, s[start:i]...)
		}
		switch c {
		case '"':
			dst = append(dst, `\"`...)
		case '\\':
			dst = append(dst, `\\`...)
		case '\b':
			dst = append(dst, `\b`...)
		case '\f':
			dst = append(dst, `\f`...)
		case '\n':
			dst = append(dst, `\n`...)
		case '\r':
			dst = append(dst, `\r`...)
		case '\t':
			dst = append(dst, `\t`...)
		default:
			dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0x0f])
		}
		start = i + 1
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	return append(dst, '"')
}

// handleHealth never contacts voicevox-go so idle teardown remains unaffected.
// It returns an opaque process boot_id (plus optional boot_mode and draining flags) so external
// monitors can distinguish seamless deploy handoffs from disruptive restarts and active drains,
// encoding the compact JSON directly to avoid reflection and map allocations on frequent probes.
func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	var modules map[string]bool
	if s.healthFn != nil {
		modules = s.healthFn()
	}
	buf := make([]byte, 0, 192)
	buf = append(buf, `{"boot_id":`...)
	buf = appendJSONString(buf, s.bootID)
	if s.cfg.HealthMetaProvider != nil {
		meta := s.cfg.HealthMetaProvider()
		if meta.BootMode != "" {
			buf = append(buf, `,"boot_mode":`...)
			buf = appendJSONString(buf, meta.BootMode)
		}
		buf = append(buf, `,"draining":`...)
		buf = strconv.AppendBool(buf, meta.Draining)
	}
	buf = append(buf, `,"modules":`...)
	if modules == nil {
		buf = append(buf, "null"...)
	} else {
		buf = append(buf, '{')
		if len(modules) > 0 {
			var keyBuf [8]string
			keys := keyBuf[:0]
			if len(modules) > len(keyBuf) {
				keys = make([]string, 0, len(modules))
			}
			for k := range modules {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for i, k := range keys {
				if i > 0 {
					buf = append(buf, ',')
				}
				buf = appendJSONString(buf, k)
				buf = append(buf, ':')
				buf = strconv.AppendBool(buf, modules[k])
			}
		}
		buf = append(buf, '}')
	}
	buf = append(buf, `,"status":"ok"}`...)
	buf = append(buf, '\n')

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(buf)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf)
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
	writeJSONForRequest(w, r, http.StatusOK, snap, true)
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
	s.serveCachedAdminJSON(w, r, "owners", ownersSnapTTL, "failed to read owners snapshot", *fnPtr)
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
	s.serveCachedAdminJSON(w, r, "overview", adminSnapTTL, "failed to read overview snapshot", *fnPtr)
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
	fn := *fnPtr
	s.serveCachedAdminJSON(w, r, "timeseries:"+rangeParam, adminSnapTTL, "failed to read timeseries snapshot", func(ctx context.Context) (any, error) {
		return fn(ctx, rangeParam)
	})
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
	fn := *fnPtr
	key := fmt.Sprintf("guilds:%s:%d", rangeParam, limit)
	s.serveCachedAdminJSON(w, r, key, adminSnapTTL, "failed to read guilds snapshot", func(ctx context.Context) (any, error) {
		return fn(ctx, rangeParam, limit)
	})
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
	fn := *fnPtr
	key := fmt.Sprintf("activity:%d", days)
	s.serveCachedAdminJSON(w, r, key, adminSnapTTL, "failed to read daily activity snapshot", func(ctx context.Context) (any, error) {
		return fn(ctx, days)
	})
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
	fn := *fnPtr
	key := fmt.Sprintf("feedback:%s:%d", status, limit)
	s.serveCachedAdminJSON(w, r, key, adminSnapTTL, "failed to load feedback list", func(ctx context.Context) (any, error) {
		return fn(ctx, status, limit)
	})
}

func (s *Server) handleAdminFeedbackUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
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
	s.invalidateSnapCachePrefix("feedback:")
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminSecurity(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminSecurityFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin security provider is not configured")
		return
	}
	s.serveCachedAdminJSON(w, r, "security", adminSnapTTL, "failed to read security snapshot", *fnPtr)
}

func (s *Server) invalidateSnapCachePrefix(prefix string) {
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	if s.snapInvalidGen == nil {
		s.snapInvalidGen = make(map[string]uint64)
	}
	s.snapInvalidGen[prefix]++
	for k := range s.snapCache {
		if strings.HasPrefix(k, prefix) {
			delete(s.snapCache, k)
		}
	}
}

func (s *Server) snapGenerationLocked(cacheKey string) uint64 {
	var gen uint64
	for prefix, v := range s.snapInvalidGen {
		if strings.HasPrefix(cacheKey, prefix) {
			gen += v
		}
	}
	return gen
}

func (s *Server) serveCachedAdminJSON(
	w http.ResponseWriter,
	r *http.Request,
	cacheKey string,
	ttl time.Duration,
	errMessage string,
	provider func(context.Context) (any, error),
) {
	now := time.Now()
	s.snapMu.RLock()
	cached, ok := s.snapCache[cacheKey]
	startGen := s.snapGenerationLocked(cacheKey)
	s.snapMu.RUnlock()

	if ok && now.Before(cached.expiresAt) {
		writeEncodedJSON(w, r, http.StatusOK, cached.body, cached.etag, true)
		return
	}

	sfKey := fmt.Sprintf("%s#%d", cacheKey, startGen)
	ch := s.snapGroup.DoChan(sfKey, func() (any, error) {
		callCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		data, pErr := provider(callCtx)
		if pErr != nil {
			return nil, pErr
		}
		raw, mErr := marshalJSONBytes(data)
		if mErr != nil {
			return nil, mErr
		}
		entry := cachedJSONPayload{
			body:      raw,
			etag:      computeWeakETag(raw),
			expiresAt: time.Now().Add(ttl),
		}
		s.snapMu.Lock()
		// Skip writing back into cache if the prefix was invalidated while provider ran.
		if s.snapGenerationLocked(cacheKey) == startGen {
			if len(s.snapCache) > 0 {
				nowClear := time.Now()
				for k, v := range s.snapCache {
					if !nowClear.Before(v.expiresAt) {
						delete(s.snapCache, k)
					}
				}
				if len(s.snapCache) >= maxSnapCacheEntries {
					clear(s.snapCache)
				}
			}
			s.snapCache[cacheKey] = entry
		}
		s.snapMu.Unlock()
		return entry, nil
	})

	select {
	case <-r.Context().Done():
		return
	case res := <-ch:
		if res.Err != nil {
			s.logger.Error("admin snapshot failed", slog.String("key", cacheKey), slog.Any("err", res.Err))
			writeJSONError(w, http.StatusInternalServerError, "admin_error", errMessage)
			return
		}
		entry := res.Val.(cachedJSONPayload)
		writeEncodedJSON(w, r, http.StatusOK, entry.body, entry.etag, true)
	}
}

func normalizeFeedbackStatusFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "open":
		return "open"
	case "resolved":
		return "resolved"
	default:
		return "all"
	}
}

func normalizeRangeParam(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "24h":
		return "24h"
	case "7d":
		return "7d"
	case "30d":
		return "30d"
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

func isOIDCJWKSFetchError(err error) bool {
	return errors.Is(err, oidc.ErrJWKSFetch)
}

func (s *Server) logAuthWarnRateLimited(msg string, path string, err error) {
	nowNs := time.Now().UnixNano()
	if prev := s.lastAuthWarnNs.Load(); nowNs-prev >= int64(time.Second) && s.lastAuthWarnNs.CompareAndSwap(prev, nowNs) {
		s.logger.Warn(msg, slog.String("path", path), slog.Any("err", err))
	}
}

func (s *Server) authenticateAdminOIDC(w http.ResponseWriter, r *http.Request) bool {
	if s.cfg.OIDCVerifier == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "oidc_unavailable", "OIDC authentication is not configured")
		return false
	}
	token, ok := extractBearerToken(r)
	if !ok {
		if tr := s.secTracker.Load(); tr != nil {
			tr.RecordHTTPAuthFailure(r.URL.Path, "missing_bearer")
		}
		writeJSONError(w, http.StatusUnauthorized, "missing_bearer", "Authorization: Bearer token is required")
		return false
	}
	if _, err := s.cfg.OIDCVerifier.Verify(r.Context(), token); err != nil {
		if isOIDCJWKSFetchError(err) {
			s.logAuthWarnRateLimited("admin oidc jwks unavailable", r.URL.Path, err)
			writeJSONError(w, http.StatusServiceUnavailable, "jwks_unavailable", "OIDC verification temporarily unavailable")
			return false
		}
		if tr := s.secTracker.Load(); tr != nil {
			tr.RecordHTTPAuthFailure(r.URL.Path, "invalid_token")
		}
		s.logAuthWarnRateLimited("admin oidc auth rejected", r.URL.Path, err)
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
		if tr := s.secTracker.Load(); tr != nil {
			tr.RecordHTTPAuthFailure(r.URL.Path, "missing_bearer")
		}
		writeJSONError(w, http.StatusUnauthorized, "missing_bearer", "Authorization: Bearer token is required")
		return false
	}
	if s.cfg.OIDCVerifier != nil {
		if _, err := s.cfg.OIDCVerifier.Verify(r.Context(), token); err == nil {
			return true
		} else if !allowStatic {
			if isOIDCJWKSFetchError(err) {
				s.logAuthWarnRateLimited("telemetry oidc jwks unavailable", r.URL.Path, err)
				writeJSONError(w, http.StatusServiceUnavailable, "jwks_unavailable", "OIDC verification temporarily unavailable")
				return false
			}
			s.logAuthWarnRateLimited("telemetry oidc auth rejected", r.URL.Path, err)
		}
	}
	if allowStatic && subtle.ConstantTimeCompare([]byte(token), []byte(bearerToken)) == 1 {
		if tr := s.secTracker.Load(); tr != nil {
			tr.RecordHTTPStaticBearerUse(r.URL.Path)
		}
		return true
	}
	if tr := s.secTracker.Load(); tr != nil {
		tr.RecordHTTPAuthFailure(r.URL.Path, "invalid_token")
	}
	writeJSONError(w, http.StatusUnauthorized, "invalid_token", "telemetry authorization failed")
	return false
}

func marshalJSONBytes(v any) ([]byte, error) {
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	err := json.NewEncoder(buf).Encode(v)
	if err != nil {
		if buf.Cap() <= maxPooledBufferBytes {
			jsonBufPool.Put(buf)
		}
		return nil, err
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	if buf.Cap() <= maxPooledBufferBytes {
		jsonBufPool.Put(buf)
	}
	return out, nil
}

func computeWeakETag(body []byte) string {
	h := fnv.New64a()
	_, _ = h.Write(body)
	return fmt.Sprintf(`W/"%x-%x"`, len(body), h.Sum64())
}

func etagMatches(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" || etag == "" {
		return false
	}
	target := strings.TrimPrefix(etag, "W/")
	for _, part := range strings.Split(ifNoneMatch, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" || cand == etag || strings.TrimPrefix(cand, "W/") == target {
			return true
		}
	}
	return false
}

func acceptsGzip(r *http.Request) bool {
	if r == nil {
		return false
	}
	ae := r.Header.Get("Accept-Encoding")
	if ae == "" {
		return false
	}
	for _, part := range strings.Split(ae, ",") {
		part = strings.TrimSpace(part)
		enc, params, hasParams := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		if !hasParams {
			return true
		}
		for _, param := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(param, "=")
			if !ok {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(k), "q") {
				continue
			}
			q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || math.IsNaN(q) || math.IsInf(q, 0) || q <= 0 {
				return false
			}
			return true
		}
		return true
	}
	return false
}

func writeEncodedJSON(w http.ResponseWriter, r *http.Request, status int, raw []byte, etag string, allowConditional bool) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Add("Vary", "Accept-Encoding")

	if allowConditional && etag != "" {
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("ETag", etag)
		if r != nil && etagMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}

	if len(raw) >= minGzipBytes && acceptsGzip(r) {
		gzBuf := gzipBufPool.Get().(*bytes.Buffer)
		gzBuf.Reset()
		gz := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(gzBuf)
		_, wErr := gz.Write(raw)
		cErr := gz.Close()
		gzipWriterPool.Put(gz)
		if wErr == nil && cErr == nil && gzBuf.Len() < len(raw) {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.Itoa(gzBuf.Len()))
			w.WriteHeader(status)
			_, _ = w.Write(gzBuf.Bytes())
			if gzBuf.Cap() <= maxPooledBufferBytes {
				gzipBufPool.Put(gzBuf)
			}
			return
		}
		if gzBuf.Cap() <= maxPooledBufferBytes {
			gzipBufPool.Put(gzBuf)
		}
	}

	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeJSONForRequest(w http.ResponseWriter, r *http.Request, status int, v any, allowConditional bool) {
	raw, err := marshalJSONBytes(v)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "encode_error", "failed to encode json response")
		return
	}
	var etag string
	if allowConditional {
		etag = computeWeakETag(raw)
	}
	writeEncodedJSON(w, r, status, raw, etag, allowConditional)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	writeJSONForRequest(w, nil, status, v, false)
}

type jsonErrorPayload struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	raw, _ := json.Marshal(jsonErrorPayload{
		Error:   code,
		Message: message,
	})
	raw = append(raw, '\n')
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
