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
