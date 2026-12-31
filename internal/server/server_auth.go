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

// liveAuthMisconfigured checks defense-in-depth that Live OIDC and Admin OIDC verifiers
// never share the same audience or verifier pointer (C4).
func (s *Server) liveAuthMisconfigured() bool {
	if s.cfg.LiveOIDCVerifier == nil || s.cfg.LiveDelegationVerifier == nil {
		return true
	}
	if s.cfg.OIDCVerifier != nil && s.cfg.OIDCVerifier == s.cfg.LiveOIDCVerifier {
		return true
	}
	type audienceGetter interface{ Audience() string }
	liveGetter, hasLiveAud := s.cfg.LiveOIDCVerifier.(audienceGetter)
	if !hasLiveAud {
		return true
	}
	liveAud := oidc.NormalizeAudience(liveGetter.Audience())
	if liveAud == "" || liveAud == oidc.NormalizeAudience(oidc.DefaultAdminOIDCAudience) {
		return true
	}
	if adminGetter, hasAdminAud := s.cfg.OIDCVerifier.(audienceGetter); hasAdminAud {
		if liveAud == oidc.NormalizeAudience(adminGetter.Audience()) {
			return true
		}
	}
	return false
}

// authenticateLive enforces strict two-stage C4 authentication on /v1/live/*:
//  1. Authorization: Bearer <Cloudflare Workers VOICETT_LIVE_OIDC> (distinct from Admin OIDC)
//  2. X-Voicett-Actor-Token: <60s ES256 Live Delegation JWT> with required scope & optional workspace_id lock.
func (s *Server) authenticateLive(w http.ResponseWriter, r *http.Request, requiredScope, workspaceID string) (oidc.LiveActorClaims, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")

	if s.liveAuthMisconfigured() {
		writeJSONError(w, http.StatusServiceUnavailable, "live_auth_unavailable", "Live authentication is not configured")
		return oidc.LiveActorClaims{}, false
	}

	bearer, ok := s.requireBearerToken(w, r)
	if !ok {
		return oidc.LiveActorClaims{}, false
	}
	if _, err := s.cfg.LiveOIDCVerifier.Verify(r.Context(), bearer); err != nil {
		if isOIDCJWKSFetchError(err) {
			s.logAuthWarnRateLimited("live oidc jwks unavailable", r.URL.Path, err)
			writeJSONError(w, http.StatusServiceUnavailable, "jwks_unavailable", "OIDC verification temporarily unavailable")
			return oidc.LiveActorClaims{}, false
		}
		s.recordAuthFailure(r, "invalid_live_oidc")
		s.logAuthWarnRateLimited("live oidc auth rejected", r.URL.Path, err)
		writeJSONError(w, http.StatusUnauthorized, "invalid_token", "Live OIDC authorization failed")
		return oidc.LiveActorClaims{}, false
	}

	actorToken := strings.TrimSpace(r.Header.Get("X-Voicett-Actor-Token"))
	if actorToken == "" {
		s.recordAuthFailure(r, "missing_actor_token")
		writeJSONError(w, http.StatusUnauthorized, "missing_actor_token", "X-Voicett-Actor-Token is required")
		return oidc.LiveActorClaims{}, false
	}

	claims, err := s.cfg.LiveDelegationVerifier.Verify(actorToken)
	if err != nil {
		s.recordAuthFailure(r, "invalid_actor_token")
		s.logAuthWarnRateLimited("live delegation jwt rejected", r.URL.Path, err)
		writeJSONError(w, http.StatusUnauthorized, "invalid_actor_token", "Live actor authorization failed")
		return oidc.LiveActorClaims{}, false
	}

	if !claims.HasScope(requiredScope) {
		s.recordAuthFailure(r, "insufficient_live_scope")
		writeJSONError(w, http.StatusForbidden, "insufficient_scope", "Live actor token lacks required scope")
		return oidc.LiveActorClaims{}, false
	}
	if workspaceID != "" && claims.WorkspaceID != "" && claims.WorkspaceID != workspaceID {
		s.recordAuthFailure(r, "workspace_scope_mismatch")
		writeJSONError(w, http.StatusForbidden, "forbidden", "Live actor token is scoped to a different workspace")
		return oidc.LiveActorClaims{}, false
	}
	return claims, true
}
