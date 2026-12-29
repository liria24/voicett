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

// studioAudienceCollision checks defense-in-depth that Studio OIDC and Admin OIDC verifiers
// never share the same audience or verifier pointer (C4).
func (s *Server) studioAuthMisconfigured() bool {
	if s.cfg.StudioOIDCVerifier == nil || s.cfg.StudioDelegationVerifier == nil {
		return true
	}
	if s.cfg.OIDCVerifier != nil && s.cfg.OIDCVerifier == s.cfg.StudioOIDCVerifier {
		return true
	}
	type audienceGetter interface{ Audience() string }
	studioGetter, hasStudioAud := s.cfg.StudioOIDCVerifier.(audienceGetter)
	if !hasStudioAud {
		return true
	}
	studioAud := oidc.NormalizeAudience(studioGetter.Audience())
	if studioAud == "" || studioAud == oidc.NormalizeAudience(oidc.DefaultAdminOIDCAudience) {
		return true
	}
	if adminGetter, hasAdminAud := s.cfg.OIDCVerifier.(audienceGetter); hasAdminAud {
		if studioAud == oidc.NormalizeAudience(adminGetter.Audience()) {
			return true
		}
	}
	return false
}

// authenticateStudio enforces strict two-stage C4 authentication on /v1/studio/*:
//  1. Authorization: Bearer <Cloudflare Workers VOICETT_STUDIO_OIDC> (distinct from Admin OIDC)
//  2. X-Voicett-Actor-Token: <60s ES256 Studio Delegation JWT> with required scope & optional workspace_id lock.
func (s *Server) authenticateStudio(w http.ResponseWriter, r *http.Request, requiredScope, workspaceID string) (oidc.StudioActorClaims, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")

	if s.studioAuthMisconfigured() {
		writeJSONError(w, http.StatusServiceUnavailable, "studio_auth_unavailable", "Studio authentication is not configured")
		return oidc.StudioActorClaims{}, false
	}

	bearer, ok := s.requireBearerToken(w, r)
	if !ok {
		return oidc.StudioActorClaims{}, false
	}
	if _, err := s.cfg.StudioOIDCVerifier.Verify(r.Context(), bearer); err != nil {
		if isOIDCJWKSFetchError(err) {
			s.logAuthWarnRateLimited("studio oidc jwks unavailable", r.URL.Path, err)
			writeJSONError(w, http.StatusServiceUnavailable, "jwks_unavailable", "OIDC verification temporarily unavailable")
			return oidc.StudioActorClaims{}, false
		}
		s.recordAuthFailure(r, "invalid_studio_oidc")
		s.logAuthWarnRateLimited("studio oidc auth rejected", r.URL.Path, err)
		writeJSONError(w, http.StatusUnauthorized, "invalid_token", "Studio OIDC authorization failed")
		return oidc.StudioActorClaims{}, false
	}

	actorToken := strings.TrimSpace(r.Header.Get("X-Voicett-Actor-Token"))
	if actorToken == "" {
		s.recordAuthFailure(r, "missing_actor_token")
		writeJSONError(w, http.StatusUnauthorized, "missing_actor_token", "X-Voicett-Actor-Token is required")
		return oidc.StudioActorClaims{}, false
	}

	claims, err := s.cfg.StudioDelegationVerifier.Verify(actorToken)
	if err != nil {
		s.recordAuthFailure(r, "invalid_actor_token")
		s.logAuthWarnRateLimited("studio delegation jwt rejected", r.URL.Path, err)
		writeJSONError(w, http.StatusUnauthorized, "invalid_actor_token", "Studio actor authorization failed")
		return oidc.StudioActorClaims{}, false
	}

	if !claims.HasScope(requiredScope) {
		s.recordAuthFailure(r, "insufficient_studio_scope")
		writeJSONError(w, http.StatusForbidden, "insufficient_scope", "Studio actor token lacks required scope")
		return oidc.StudioActorClaims{}, false
	}
	if workspaceID != "" && claims.WorkspaceID != "" && claims.WorkspaceID != workspaceID {
		s.recordAuthFailure(r, "workspace_scope_mismatch")
		writeJSONError(w, http.StatusForbidden, "forbidden", "Studio actor token is scoped to a different workspace")
		return oidc.StudioActorClaims{}, false
	}
	return claims, true
}
