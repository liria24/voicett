package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type cachedJSONPayload struct {
	body      []byte
	etag      string
	expiresAt time.Time
}

const (
	maxChangelogBodyBytes      = 128 * 1024
	maxDraftFailureBodyBytes   = 16 * 1024
	maxOfficialServerBodyBytes = 4 * 1024
	maxPresenceBodyBytes       = 4 * 1024
	maxFlagsBodyBytes          = 16 * 1024
)

func (s *Server) requireAdminRead(w http.ResponseWriter, r *http.Request) (Handlers, bool) {
	if !s.authenticateAdminOIDC(w, r) {
		return Handlers{}, false
	}
	return s.currentHandlers(), true
}

func (s *Server) requireAdminWrite(w http.ResponseWriter, r *http.Request) (Handlers, bool) {
	if !s.authenticateAdminOIDC(w, r) {
		return Handlers{}, false
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return Handlers{}, false
	}
	return s.currentHandlers(), true
}

func requireAdminProvider(w http.ResponseWriter, configured bool, name string) bool {
	if configured {
		return true
	}
	writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", name+" provider is not configured")
	return false
}

func parseClampedIntQuery(r *http.Request, param string, def, minVal, maxVal int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(param))
	if raw == "" {
		return def
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed <= 0 {
		return def
	}
	return min(max(parsed, minVal), maxVal)
}

func parsePositivePathID(w http.ResponseWriter, r *http.Request, label string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_id", label+" id must be a positive integer")
		return 0, false
	}
	return id, true
}

func requirePathParam(w http.ResponseWriter, r *http.Request, param, errCode, label string) (string, bool) {
	v := strings.TrimSpace(r.PathValue(param))
	if v == "" {
		writeJSONError(w, http.StatusBadRequest, errCode, label+" is required")
		return "", false
	}
	return v, true
}

func (s *Server) readBoundedJSONBody(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", "failed to read request body")
		return nil, false
	}
	if int64(len(body)) > maxBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds size limit")
		return nil, false
	}
	if !json.Valid(body) {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return nil, false
	}
	return body, true
}

func (s *Server) writeAdminMutationError(w http.ResponseWriter, action string, err error, fallbackMsg string) {
	switch {
	case errors.Is(err, ErrBadRequest):
		writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "not_found", "resource not found")
	case errors.Is(err, ErrConflict):
		writeJSONError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, ErrTooManyRequests):
		w.Header().Set("Retry-After", "20")
		writeJSONError(w, http.StatusTooManyRequests, "rate_limited", err.Error())
	case errors.Is(err, ErrServiceUnavailable):
		writeJSONError(w, http.StatusServiceUnavailable, "service_unavailable", err.Error())
	default:
		s.logger.Error(action+" failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "admin_error", fallbackMsg)
	}
}

func (s *Server) finishAdminMutation(
	w http.ResponseWriter,
	r *http.Request,
	statusCode int,
	action string,
	fallbackMsg string,
	res any,
	err error,
	invalidatePrefixes ...string,
) {
	if err != nil {
		s.writeAdminMutationError(w, action, err, fallbackMsg)
		return
	}
	for _, prefix := range invalidatePrefixes {
		s.invalidateSnapCachePrefix(prefix)
	}
	writeJSONForRequest(w, r, statusCode, res, false)
}

func (s *Server) serveAdminSimpleGet(
	w http.ResponseWriter,
	r *http.Request,
	fn func(context.Context) (any, error),
	providerName string,
	cacheKey string,
	ttl time.Duration,
	errMsg string,
) {
	if !requireAdminProvider(w, fn != nil, providerName) {
		return
	}
	s.serveCachedAdminJSON(w, r, cacheKey, ttl, errMsg, fn)
}

func (s *Server) handleTelemetry(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateTelemetry(w, r) {
		return
	}
	fn := s.currentHandlers().Telemetry
	if fn == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "telemetry_unavailable", "telemetry provider is not configured")
		return
	}
	snap, err := fn(r.Context())
	if err != nil {
		s.logger.Error("telemetry snapshot failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "telemetry_error", "failed to read telemetry snapshot")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, snap, true)
}

func (s *Server) handleAdminOwners(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok {
		return
	}
	s.serveAdminSimpleGet(w, r, h.AdminOwners, "admin owners", "owners", ownersSnapTTL, "failed to read owners snapshot")
}

func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok {
		return
	}
	s.serveAdminSimpleGet(w, r, h.AdminOverview, "admin overview", "overview", adminSnapTTL, "failed to read overview snapshot")
}

func (s *Server) handleAdminTimeSeries(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok || !requireAdminProvider(w, h.AdminTimeSeries != nil, "admin timeseries") {
		return
	}
	rangeParam := normalizeRangeParam(r.URL.Query().Get("range"))
	s.serveCachedAdminJSON(w, r, "timeseries:"+rangeParam, adminSnapTTL, "failed to read timeseries snapshot", func(ctx context.Context) (any, error) {
		return h.AdminTimeSeries(ctx, rangeParam)
	})
}

func (s *Server) handleAdminGuilds(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok || !requireAdminProvider(w, h.AdminGuilds != nil, "admin guilds") {
		return
	}
	rangeParam := normalizeRangeParam(r.URL.Query().Get("range"))
	limit := parseClampedIntQuery(r, "limit", 50, 1, 200)
	key := fmt.Sprintf("guilds:%s:%d", rangeParam, limit)
	s.serveCachedAdminJSON(w, r, key, adminSnapTTL, "failed to read guilds snapshot", func(ctx context.Context) (any, error) {
		return h.AdminGuilds(ctx, rangeParam, limit)
	})
}

func (s *Server) handleAdminActivity(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok || !requireAdminProvider(w, h.AdminActivity != nil, "admin activity") {
		return
	}
	days := parseClampedIntQuery(r, "days", 365, 30, 365)
	key := fmt.Sprintf("activity:%d", days)
	s.serveCachedAdminJSON(w, r, key, adminSnapTTL, "failed to read daily activity snapshot", func(ctx context.Context) (any, error) {
		return h.AdminActivity(ctx, days)
	})
}

func (s *Server) handleAdminFeedbackList(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok || !requireAdminProvider(w, h.AdminFeedbackList != nil, "admin feedback") {
		return
	}
	status := normalizeChoice(r.URL.Query().Get("status"), "all", "open", "resolved")
	limit := parseClampedIntQuery(r, "limit", 100, 1, 200)
	key := fmt.Sprintf("feedback:%s:%d", status, limit)
	s.serveCachedAdminJSON(w, r, key, adminSnapTTL, "failed to load feedback list", func(ctx context.Context) (any, error) {
		return h.AdminFeedbackList(ctx, status, limit)
	})
}

func (s *Server) handleAdminFeedbackUpdate(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminFeedbackUpdate != nil, "admin feedback update") {
		return
	}
	id, ok := parsePositivePathID(w, r, "feedback")
	if !ok {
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
	res, err := h.AdminFeedbackUpdate(r.Context(), id, status)
	s.finishAdminMutation(w, r, http.StatusOK, "admin feedback update", "failed to update feedback status", res, err, "feedback:")
}

func (s *Server) handleAdminFeedbackDelete(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminFeedbackDelete != nil, "admin feedback delete") {
		return
	}
	id, ok := parsePositivePathID(w, r, "feedback")
	if !ok {
		return
	}
	res, err := h.AdminFeedbackDelete(r.Context(), id)
	s.finishAdminMutation(w, r, http.StatusOK, "admin feedback delete", "failed to delete feedback entry", res, err, "feedback:")
}

func (s *Server) handleAdminBansList(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok || !requireAdminProvider(w, h.AdminBansList != nil, "admin bans") {
		return
	}
	targetType := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("target_type")))
	switch targetType {
	case "", "all":
		targetType = "all"
	case "discord_guild", "discord_user", "stream_account", "stream_source", "stream_viewer":
	default:
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "target_type must be all, discord_guild, discord_user, stream_account, stream_source, or stream_viewer")
		return
	}
	rawExp := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("include_expired")))
	includeExpired := rawExp == "1" || rawExp == "true"
	key := fmt.Sprintf("bans:%s:%t", targetType, includeExpired)
	s.serveCachedAdminJSON(w, r, key, adminSnapTTL, "failed to load moderation bans", func(ctx context.Context) (any, error) {
		return h.AdminBansList(ctx, targetType, includeExpired)
	})
}

func (s *Server) handleAdminBansCreate(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminBansCreate != nil, "admin bans create") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxPresenceBodyBytes*2)
	if !ok {
		return
	}
	res, err := h.AdminBansCreate(r.Context(), body)
	s.finishAdminMutation(w, r, http.StatusCreated, "admin bans create", "failed to create moderation ban", res, err, "bans:", "overview:", "guilds:", "feedback:")
}

func (s *Server) handleAdminBansDelete(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminBansDelete != nil, "admin bans delete") {
		return
	}
	id, ok := parsePositivePathID(w, r, "ban")
	if !ok {
		return
	}
	res, err := h.AdminBansDelete(r.Context(), id)
	s.finishAdminMutation(w, r, http.StatusOK, "admin bans delete", "failed to delete moderation ban", res, err, "bans:", "overview:", "guilds:", "feedback:")
}

func (s *Server) handleAdminChangelogList(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok || !requireAdminProvider(w, h.AdminChangelogList != nil, "admin changelog") {
		return
	}
	status := normalizeChoice(r.URL.Query().Get("status"), "all", "draft", "published", "archived")
	limit := parseClampedIntQuery(r, "limit", 100, 1, 200)
	key := fmt.Sprintf("changelog:%s:%d", status, limit)
	s.serveCachedAdminJSON(w, r, key, adminSnapTTL, "failed to load changelog list", func(ctx context.Context) (any, error) {
		return h.AdminChangelogList(ctx, status, limit)
	})
}

func (s *Server) handleAdminChangelogCreate(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminChangelogCreate != nil, "admin changelog create") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxChangelogBodyBytes)
	if !ok {
		return
	}
	res, err := h.AdminChangelogCreate(r.Context(), body)
	s.finishAdminMutation(w, r, http.StatusCreated, "admin changelog create", "failed to create changelog entry", res, err, "changelog:")
}

func (s *Server) handleAdminChangelogUpsertBySlug(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminChangelogUpsertBySlug != nil, "admin changelog upsert") {
		return
	}
	slug, ok := requirePathParam(w, r, "slug", "invalid_slug", "changelog slug")
	if !ok {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxChangelogBodyBytes)
	if !ok {
		return
	}
	res, err := h.AdminChangelogUpsertBySlug(r.Context(), slug, body)
	s.finishAdminMutation(w, r, http.StatusOK, "admin changelog upsert", "failed to upsert changelog entry", res, err, "changelog:")
}

func (s *Server) handleAdminChangelogUpdate(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminChangelogUpdate != nil, "admin changelog update") {
		return
	}
	id, ok := parsePositivePathID(w, r, "changelog")
	if !ok {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxChangelogBodyBytes)
	if !ok {
		return
	}
	res, err := h.AdminChangelogUpdate(r.Context(), id, body)
	s.finishAdminMutation(w, r, http.StatusOK, "admin changelog update", "failed to update changelog entry", res, err, "changelog:")
}

func (s *Server) handleAdminChangelogSyncDiscord(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminChangelogSyncDiscord != nil, "admin changelog discord sync") {
		return
	}
	id, ok := parsePositivePathID(w, r, "changelog")
	if !ok {
		return
	}
	res, err := h.AdminChangelogSyncDiscord(r.Context(), id)
	s.finishAdminMutation(w, r, http.StatusOK, "admin changelog sync discord", "failed to sync changelog announcement to Discord", res, err, "changelog:")
}

func (s *Server) handleAdminChangelogDraftFailure(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminChangelogDraftFailure != nil, "admin changelog draft failure") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxDraftFailureBodyBytes)
	if !ok {
		return
	}
	res, err := h.AdminChangelogDraftFailure(r.Context(), body)
	s.finishAdminMutation(w, r, http.StatusOK, "admin changelog draft failure", "failed to send draft failure notification", res, err)
}

func (s *Server) handleAdminChangelogDelete(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminChangelogDelete != nil, "admin changelog delete") {
		return
	}
	id, ok := parsePositivePathID(w, r, "changelog")
	if !ok {
		return
	}
	res, err := h.AdminChangelogDelete(r.Context(), id)
	s.finishAdminMutation(w, r, http.StatusOK, "admin changelog delete", "failed to delete changelog entry", res, err, "changelog:")
}

func (s *Server) handleAdminOfficialServerGet(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok || !requireAdminProvider(w, h.AdminOfficialServerGet != nil, "admin official server") {
		return
	}
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	inspectGuildID := strings.TrimSpace(r.URL.Query().Get("inspect_guild_id"))
	res, err := h.AdminOfficialServerGet(r.Context(), userID, inspectGuildID)
	if err != nil {
		s.writeAdminMutationError(w, "admin official server get", err, "failed to load official server settings")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminOfficialServerUpdate(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminOfficialServerUpdate != nil, "admin official server update") {
		return
	}
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	body, ok := s.readBoundedJSONBody(w, r, maxOfficialServerBodyBytes)
	if !ok {
		return
	}
	res, err := h.AdminOfficialServerUpdate(r.Context(), userID, body)
	s.finishAdminMutation(w, r, http.StatusOK, "admin official server update", "failed to update official server settings", res, err)
}

func (s *Server) handleAdminOfficialServerReset(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminOfficialServerReset != nil, "admin official server reset") {
		return
	}
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	res, err := h.AdminOfficialServerReset(r.Context(), userID)
	s.finishAdminMutation(w, r, http.StatusOK, "admin official server reset", "failed to reset official server settings", res, err)
}

func (s *Server) handleAdminOfficialServerTestReview(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminOfficialServerTestReview != nil, "admin official server test") {
		return
	}
	res, err := h.AdminOfficialServerTestReview(r.Context())
	s.finishAdminMutation(w, r, http.StatusOK, "admin official server test review", "failed to send review test message", res, err)
}

func (s *Server) handleAdminSecurity(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok {
		return
	}
	s.serveAdminSimpleGet(w, r, h.AdminSecurity, "admin security", "security", adminSnapTTL, "failed to read security snapshot")
}

func (s *Server) handleAdminPresenceGet(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok {
		return
	}
	s.serveAdminSimpleGet(w, r, h.AdminPresenceGet, "admin presence", "presence", adminSnapTTL, "failed to load bot presence")
}

func (s *Server) handleAdminPresenceUpdate(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminPresenceUpdate != nil, "admin presence update") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxPresenceBodyBytes)
	if !ok {
		return
	}
	res, err := h.AdminPresenceUpdate(r.Context(), body)
	s.finishAdminMutation(w, r, http.StatusOK, "admin presence update", "failed to update bot presence", res, err, "presence", "overview")
}

func (s *Server) handleAdminPresenceReset(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminPresenceReset != nil, "admin presence reset") {
		return
	}
	res, err := h.AdminPresenceReset(r.Context())
	s.finishAdminMutation(w, r, http.StatusOK, "admin presence reset", "failed to reset bot presence", res, err, "presence", "overview")
}

func (s *Server) handleAdminFlagsList(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminRead(w, r)
	if !ok {
		return
	}
	s.serveAdminSimpleGet(w, r, h.AdminFlagsList, "admin flags", "flags", adminSnapTTL, "failed to load feature flags")
}

func (s *Server) handleAdminFlagsUpdate(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminFlagsUpdate != nil, "admin flags update") {
		return
	}
	key, ok := requirePathParam(w, r, "key", "invalid_key", "feature flag key")
	if !ok {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxFlagsBodyBytes)
	if !ok {
		return
	}
	res, err := h.AdminFlagsUpdate(r.Context(), key, body)
	s.finishAdminMutation(w, r, http.StatusOK, "admin feature flag update", "failed to update feature flag", res, err, "flags")
}

func (s *Server) handleAdminFlagsReset(w http.ResponseWriter, r *http.Request) {
	h, ok := s.requireAdminWrite(w, r)
	if !ok || !requireAdminProvider(w, h.AdminFlagsReset != nil, "admin flags reset") {
		return
	}
	key, ok := requirePathParam(w, r, "key", "invalid_key", "feature flag key")
	if !ok {
		return
	}
	res, err := h.AdminFlagsReset(r.Context(), key)
	s.finishAdminMutation(w, r, http.StatusOK, "admin feature flag reset", "failed to reset feature flag", res, err, "flags")
}

// InvalidateAdminCache evicts cached admin JSON snapshots matching prefix (e.g. "changelog:", "feedback:").
// Safe to call from out-of-band mutation paths such as Discord interactions (GO-01).
func (s *Server) InvalidateAdminCache(prefix string) {
	if s == nil || prefix == "" {
		return
	}
	s.invalidateSnapCachePrefix(prefix)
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

func requestBypassesCache(r *http.Request) bool {
	cc := strings.ToLower(r.Header.Get("Cache-Control"))
	return strings.Contains(cc, "no-cache") || strings.Contains(cc, "no-store")
}

func (s *Server) serveCachedAdminJSON(
	w http.ResponseWriter,
	r *http.Request,
	cacheKey string,
	ttl time.Duration,
	errMessage string,
	provider func(context.Context) (any, error),
) {
	bypassCache := requestBypassesCache(r)
	now := time.Now()
	s.snapMu.RLock()
	cached, ok := s.snapCache[cacheKey]
	startGen := s.snapGenerationLocked(cacheKey)
	s.snapMu.RUnlock()

	if !bypassCache && ok && now.Before(cached.expiresAt) {
		writeEncodedJSON(w, r, http.StatusOK, cached.body, cached.etag, true)
		return
	}

	sfKey := fmt.Sprintf("%s#%d", cacheKey, startGen)
	if bypassCache {
		sfKey = fmt.Sprintf("%s#%d#nocache#%d", cacheKey, startGen, now.UnixNano())
	}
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

func normalizeChoice(raw, fallback string, allowed ...string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if slices.Contains(allowed, v) {
		return v
	}
	return fallback
}

func normalizeRangeParam(raw string) string {
	return normalizeChoice(raw, "24h", "24h", "7d", "30d")
}
