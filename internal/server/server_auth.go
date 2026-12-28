package server

import (
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/liria24/voicett/internal/oidc"
)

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

func (s *Server) recordAuthFailure(r *http.Request, code string) {
	if tr := s.secTracker.Load(); tr != nil {
		tr.RecordHTTPAuthFailure(r.URL.Path, code)
	}
}

func (s *Server) requireBearerToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	token, ok := extractBearerToken(r)
	if !ok {
		s.recordAuthFailure(r, "missing_bearer")
		writeJSONError(w, http.StatusUnauthorized, "missing_bearer", "Authorization: Bearer token is required")
		return "", false
	}
	return token, true
}

func (s *Server) authenticateAdminOIDC(w http.ResponseWriter, r *http.Request) bool {
	if s.cfg.OIDCVerifier == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "oidc_unavailable", "OIDC authentication is not configured")
		return false
	}
	token, ok := s.requireBearerToken(w, r)
	if !ok {
		return false
	}
	if _, err := s.cfg.OIDCVerifier.Verify(r.Context(), token); err != nil {
		if isOIDCJWKSFetchError(err) {
			s.logAuthWarnRateLimited("admin oidc jwks unavailable", r.URL.Path, err)
			writeJSONError(w, http.StatusServiceUnavailable, "jwks_unavailable", "OIDC verification temporarily unavailable")
			return false
		}
		s.recordAuthFailure(r, "invalid_token")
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
	token, ok := s.requireBearerToken(w, r)
	if !ok {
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
	s.recordAuthFailure(r, "invalid_token")
	writeJSONError(w, http.StatusUnauthorized, "invalid_token", "telemetry authorization failed")
	return false
}
