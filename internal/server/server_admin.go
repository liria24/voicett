package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type cachedJSONPayload struct {
	body      []byte
	etag      string
	expiresAt time.Time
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

const (
	maxChangelogBodyBytes      = 128 * 1024
	maxOfficialServerBodyBytes = 4 * 1024
	maxPresenceBodyBytes       = 4 * 1024
	maxFlagsBodyBytes          = 16 * 1024
)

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
	default:
		s.logger.Error(action+" failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "admin_error", fallbackMsg)
	}
}

func (s *Server) handleAdminChangelogList(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminChangelogListFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin changelog provider is not configured")
		return
	}
	status := normalizeChangelogStatusFilter(r.URL.Query().Get("status"))
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = min(parsed, 200)
		}
	}
	fn := *fnPtr
	key := fmt.Sprintf("changelog:%s:%d", status, limit)
	s.serveCachedAdminJSON(w, r, key, adminSnapTTL, "failed to load changelog list", func(ctx context.Context) (any, error) {
		return fn(ctx, status, limit)
	})
}

func (s *Server) handleAdminChangelogCreate(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminChangelogCreateFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin changelog create provider is not configured")
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxChangelogBodyBytes)
	if !ok {
		return
	}
	res, err := (*fnPtr)(r.Context(), body)
	if err != nil {
		s.writeAdminMutationError(w, "admin changelog create", err, "failed to create changelog entry")
		return
	}
	s.invalidateSnapCachePrefix("changelog:")
	writeJSONForRequest(w, r, http.StatusCreated, res, false)
}

func (s *Server) handleAdminChangelogUpsertBySlug(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminChangelogUpsertSlugFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin changelog upsert provider is not configured")
		return
	}
	slug := strings.TrimSpace(r.PathValue("slug"))
	if slug == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_slug", "changelog slug is required")
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxChangelogBodyBytes)
	if !ok {
		return
	}
	res, err := (*fnPtr)(r.Context(), slug, body)
	if err != nil {
		s.writeAdminMutationError(w, "admin changelog upsert", err, "failed to upsert changelog entry")
		return
	}
	s.invalidateSnapCachePrefix("changelog:")
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminChangelogUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminChangelogUpdateFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin changelog update provider is not configured")
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_id", "changelog id must be a positive integer")
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxChangelogBodyBytes)
	if !ok {
		return
	}
	res, err := (*fnPtr)(r.Context(), id, body)
	if err != nil {
		s.writeAdminMutationError(w, "admin changelog update", err, "failed to update changelog entry")
		return
	}
	s.invalidateSnapCachePrefix("changelog:")
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminChangelogSyncDiscord(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminChangelogSyncDiscordFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin changelog discord sync provider is not configured")
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_id", "changelog id must be a positive integer")
		return
	}
	res, err := (*fnPtr)(r.Context(), id)
	if err != nil {
		s.writeAdminMutationError(w, "admin changelog sync discord", err, "failed to sync changelog announcement to Discord")
		return
	}
	s.invalidateSnapCachePrefix("changelog:")
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminChangelogDraftFailure(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminChangelogDraftFailureFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin changelog draft failure provider is not configured")
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, 16*1024)
	if !ok {
		return
	}
	res, err := (*fnPtr)(r.Context(), body)
	if err != nil {
		s.writeAdminMutationError(w, "admin changelog draft failure", err, "failed to send draft failure notification")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminChangelogDelete(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminChangelogDeleteFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin changelog delete provider is not configured")
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_id", "changelog id must be a positive integer")
		return
	}
	res, err := (*fnPtr)(r.Context(), id)
	if err != nil {
		s.writeAdminMutationError(w, "admin changelog delete", err, "failed to delete changelog entry")
		return
	}
	s.invalidateSnapCachePrefix("changelog:")
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminOfficialServerGet(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminOfficialServerGetFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin official server provider is not configured")
		return
	}
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	inspectGuildID := strings.TrimSpace(r.URL.Query().Get("inspect_guild_id"))
	fn := *fnPtr
	res, err := fn(r.Context(), userID, inspectGuildID)
	if err != nil {
		s.logger.Error("admin official server get failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "admin_error", "failed to load official server settings")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminOfficialServerUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminOfficialServerUpdateFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin official server update provider is not configured")
		return
	}
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	body, ok := s.readBoundedJSONBody(w, r, maxOfficialServerBodyBytes)
	if !ok {
		return
	}
	res, err := (*fnPtr)(r.Context(), userID, body)
	if err != nil {
		s.writeAdminMutationError(w, "admin official server update", err, "failed to update official server settings")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminOfficialServerReset(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminOfficialServerResetFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin official server reset provider is not configured")
		return
	}
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	res, err := (*fnPtr)(r.Context(), userID)
	if err != nil {
		s.writeAdminMutationError(w, "admin official server reset", err, "failed to reset official server settings")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminOfficialServerTestReview(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminOfficialServerTestReviewFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin official server test provider is not configured")
		return
	}
	res, err := (*fnPtr)(r.Context())
	if err != nil {
		s.writeAdminMutationError(w, "admin official server test review", err, "failed to send review test message")
		return
	}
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

func (s *Server) handleAdminPresenceGet(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminPresenceGetFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin presence provider is not configured")
		return
	}
	s.serveCachedAdminJSON(w, r, "presence", adminSnapTTL, "failed to load bot presence", *fnPtr)
}

func (s *Server) handleAdminPresenceUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminPresenceUpdateFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin presence update provider is not configured")
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxPresenceBodyBytes)
	if !ok {
		return
	}
	res, err := (*fnPtr)(r.Context(), body)
	if err != nil {
		s.writeAdminMutationError(w, "admin presence update", err, "failed to update bot presence")
		return
	}
	s.invalidateSnapCachePrefix("presence")
	s.invalidateSnapCachePrefix("overview")
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminPresenceReset(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminPresenceResetFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin presence reset provider is not configured")
		return
	}
	res, err := (*fnPtr)(r.Context())
	if err != nil {
		s.writeAdminMutationError(w, "admin presence reset", err, "failed to reset bot presence")
		return
	}
	s.invalidateSnapCachePrefix("presence")
	s.invalidateSnapCachePrefix("overview")
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminFlagsList(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	fnPtr := s.adminFlagsListFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin flags provider is not configured")
		return
	}
	s.serveCachedAdminJSON(w, r, "flags", adminSnapTTL, "failed to load feature flags", *fnPtr)
}

func (s *Server) handleAdminFlagsUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminFlagsUpdateFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin flags update provider is not configured")
		return
	}
	key := strings.TrimSpace(r.PathValue("key"))
	if key == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_key", "feature flag key is required")
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxFlagsBodyBytes)
	if !ok {
		return
	}
	res, err := (*fnPtr)(r.Context(), key, body)
	if err != nil {
		s.writeAdminMutationError(w, "admin feature flag update", err, "failed to update feature flag")
		return
	}
	s.invalidateSnapCachePrefix("flags")
	writeJSONForRequest(w, r, http.StatusOK, res, false)
}

func (s *Server) handleAdminFlagsReset(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdminOIDC(w, r) {
		return
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return
	}
	fnPtr := s.adminFlagsResetFn.Load()
	if fnPtr == nil || *fnPtr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "admin_unavailable", "admin flags reset provider is not configured")
		return
	}
	key := strings.TrimSpace(r.PathValue("key"))
	if key == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_key", "feature flag key is required")
		return
	}
	res, err := (*fnPtr)(r.Context(), key)
	if err != nil {
		s.writeAdminMutationError(w, "admin feature flag reset", err, "failed to reset feature flag")
		return
	}
	s.invalidateSnapCachePrefix("flags")
	writeJSONForRequest(w, r, http.StatusOK, res, false)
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

func normalizeChangelogStatusFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "draft":
		return "draft"
	case "published":
		return "published"
	case "archived":
		return "archived"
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
