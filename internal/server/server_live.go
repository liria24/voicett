package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/liria24/voicett/internal/oidc"
)

const (
	maxLiveBodyBytes = 16 * 1024

	liveScopeRead        = "live:read"
	liveScopeWrite       = "live:write"
	liveScopeRotateToken = "live:token:rotate"
)

func (s *Server) requireLiveRead(w http.ResponseWriter, r *http.Request, workspaceID string) (Handlers, oidc.LiveActorClaims, bool) {
	claims, ok := s.authenticateLive(w, r, liveScopeRead, workspaceID)
	if !ok {
		return Handlers{}, oidc.LiveActorClaims{}, false
	}
	return s.currentHandlers(), claims, true
}

func (s *Server) requireLiveWrite(w http.ResponseWriter, r *http.Request, requiredScope, workspaceID string) (Handlers, oidc.LiveActorClaims, bool) {
	claims, ok := s.authenticateLive(w, r, requiredScope, workspaceID)
	if !ok {
		return Handlers{}, oidc.LiveActorClaims{}, false
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return Handlers{}, oidc.LiveActorClaims{}, false
	}
	return s.currentHandlers(), claims, true
}

func requireLiveProvider(w http.ResponseWriter, configured bool, name string) bool {
	if configured {
		return true
	}
	writeJSONError(w, http.StatusServiceUnavailable, "live_unavailable", name+" provider is not configured")
	return false
}

func parsePositiveNamedPathID(w http.ResponseWriter, r *http.Request, param, label string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue(param)), 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_id", label+" id must be a positive integer")
		return 0, false
	}
	return id, true
}

func (s *Server) writeLiveError(w http.ResponseWriter, action string, err error, fallbackMsg string) {
	switch {
	case errors.Is(err, ErrBadRequest):
		writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, ErrAccountSuspended):
		writeJSONError(w, http.StatusForbidden, "account_suspended", "access restricted")
	case errors.Is(err, ErrForbidden):
		writeJSONError(w, http.StatusForbidden, "forbidden", "access denied")
	case errors.Is(err, ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "not_found", "resource not found")
	case errors.Is(err, ErrConflict):
		writeJSONError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, ErrTooManyRequests):
		w.Header().Set("Retry-After", "20")
		writeJSONError(w, http.StatusTooManyRequests, "rate_limited", err.Error())
	default:
		s.logger.Error(action+" failed", slog.Any("err", err))
		writeJSONError(w, http.StatusInternalServerError, "live_error", fallbackMsg)
	}
}

func (s *Server) finishLiveResult(w http.ResponseWriter, r *http.Request, status int, action, fallbackMsg string, payload any, err error) {
	if err != nil {
		s.writeLiveError(w, action, err, fallbackMsg)
		return
	}
	writeJSONForRequest(w, r, status, payload, false)
}

func (s *Server) handleLiveWorkspaceAction(
	w http.ResponseWriter,
	r *http.Request,
	scope string,
	status int,
	action string,
	fallbackMsg string,
	fn func(context.Context, oidc.LiveActorClaims, string) (any, error),
) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	var (
		actor oidc.LiveActorClaims
		auth  bool
	)
	if scope == liveScopeRead {
		_, actor, auth = s.requireLiveRead(w, r, wsID)
	} else {
		_, actor, auth = s.requireLiveWrite(w, r, scope, wsID)
	}
	if !auth || !requireLiveProvider(w, fn != nil, action) {
		return
	}
	payload, err := fn(r.Context(), actor, wsID)
	s.finishLiveResult(w, r, status, action, fallbackMsg, payload, err)
}

func (s *Server) handleLiveWorkspaceBodyAction(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	action string,
	fallbackMsg string,
	fn func(context.Context, oidc.LiveActorClaims, string, []byte) (any, error),
) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	_, actor, ok := s.requireLiveWrite(w, r, liveScopeWrite, wsID)
	if !ok || !requireLiveProvider(w, fn != nil, action) {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxLiveBodyBytes)
	if !ok {
		return
	}
	payload, err := fn(r.Context(), actor, wsID, body)
	s.finishLiveResult(w, r, status, action, fallbackMsg, payload, err)
}

func (s *Server) handleLiveSessionAction(
	w http.ResponseWriter,
	r *http.Request,
	scope string,
	action string,
	fallbackMsg string,
	fn func(context.Context, oidc.LiveActorClaims, string, string) (any, error),
) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	sid, ok := requirePathParam(w, r, "sid", "invalid_session_id", "session id")
	if !ok {
		return
	}
	_, actor, ok := s.requireLiveWrite(w, r, scope, wsID)
	if !ok || !requireLiveProvider(w, fn != nil, action) {
		return
	}
	payload, err := fn(r.Context(), actor, wsID, sid)
	s.finishLiveResult(w, r, http.StatusOK, action, fallbackMsg, payload, err)
}

func (s *Server) handleLiveNumericDelete(
	w http.ResponseWriter,
	r *http.Request,
	param string,
	label string,
	action string,
	fallbackMsg string,
	fn func(context.Context, oidc.LiveActorClaims, string, int64) (any, error),
) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	itemID, ok := parsePositiveNamedPathID(w, r, param, label)
	if !ok {
		return
	}
	_, actor, ok := s.requireLiveWrite(w, r, liveScopeWrite, wsID)
	if !ok || !requireLiveProvider(w, fn != nil, action) {
		return
	}
	payload, err := fn(r.Context(), actor, wsID, itemID)
	s.finishLiveResult(w, r, http.StatusOK, action, fallbackMsg, payload, err)
}

func (s *Server) handleLiveWorkspacesList(w http.ResponseWriter, r *http.Request) {
	h, actor, ok := s.requireLiveRead(w, r, "")
	if !ok || !requireLiveProvider(w, h.LiveWorkspacesList != nil, "live workspaces") {
		return
	}
	payload, err := h.LiveWorkspacesList(r.Context(), actor)
	s.finishLiveResult(w, r, http.StatusOK, "live workspaces list", "failed to list workspaces", payload, err)
}

func (s *Server) handleLiveWorkspacesCreate(w http.ResponseWriter, r *http.Request) {
	h, actor, ok := s.requireLiveWrite(w, r, liveScopeWrite, "")
	if !ok || !requireLiveProvider(w, h.LiveWorkspacesCreate != nil, "live workspaces create") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxLiveBodyBytes)
	if !ok {
		return
	}
	payload, err := h.LiveWorkspacesCreate(r.Context(), actor, body)
	s.finishLiveResult(w, r, http.StatusCreated, "live workspaces create", "failed to create workspace", payload, err)
}

func (s *Server) handleLiveWorkspaceGet(w http.ResponseWriter, r *http.Request) {
	s.handleLiveWorkspaceAction(w, r, liveScopeRead, http.StatusOK, "live workspace get", "failed to load workspace", s.currentHandlers().LiveWorkspaceGet)
}

func (s *Server) handleLiveWorkspaceUpdate(w http.ResponseWriter, r *http.Request) {
	s.handleLiveWorkspaceBodyAction(w, r, http.StatusOK, "live workspace update", "failed to update workspace", s.currentHandlers().LiveWorkspaceUpdate)
}

func (s *Server) handleLiveWorkspaceDelete(w http.ResponseWriter, r *http.Request) {
	s.handleLiveWorkspaceAction(w, r, liveScopeWrite, http.StatusOK, "live workspace delete", "failed to delete workspace", s.currentHandlers().LiveWorkspaceDelete)
}

func (s *Server) handleLiveSessionsList(w http.ResponseWriter, r *http.Request) {
	s.handleLiveWorkspaceAction(w, r, liveScopeRead, http.StatusOK, "live sessions list", "failed to list stream sessions", s.currentHandlers().LiveSessionsList)
}

func (s *Server) handleLiveSessionsCreate(w http.ResponseWriter, r *http.Request) {
	s.handleLiveWorkspaceBodyAction(w, r, http.StatusCreated, "live sessions create", "failed to create stream session", s.currentHandlers().LiveSessionsCreate)
}

func (s *Server) handleLiveSessionUpdate(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	sid, ok := requirePathParam(w, r, "sid", "invalid_session_id", "session id")
	if !ok {
		return
	}
	h, actor, ok := s.requireLiveWrite(w, r, liveScopeWrite, wsID)
	if !ok || !requireLiveProvider(w, h.LiveSessionUpdate != nil, "live session update") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxLiveBodyBytes)
	if !ok {
		return
	}
	payload, err := h.LiveSessionUpdate(r.Context(), actor, wsID, sid, body)
	s.finishLiveResult(w, r, http.StatusOK, "live session update", "failed to update stream session", payload, err)
}

func (s *Server) handleLiveSessionDelete(w http.ResponseWriter, r *http.Request) {
	s.handleLiveSessionAction(w, r, liveScopeWrite, "live session delete", "failed to delete stream session", s.currentHandlers().LiveSessionDelete)
}

func (s *Server) handleLiveSessionRotateToken(w http.ResponseWriter, r *http.Request) {
	s.handleLiveSessionAction(w, r, liveScopeRotateToken, "live session rotate token", "failed to rotate OBS token", s.currentHandlers().LiveSessionRotateToken)
}

func (s *Server) handleLiveBindingsList(w http.ResponseWriter, r *http.Request) {
	s.handleLiveWorkspaceAction(w, r, liveScopeRead, http.StatusOK, "live bindings list", "failed to list workspace bindings", s.currentHandlers().LiveBindingsList)
}

func (s *Server) handleLiveBindingsUpsert(w http.ResponseWriter, r *http.Request) {
	s.handleLiveWorkspaceBodyAction(w, r, http.StatusOK, "live bindings upsert", "failed to save workspace binding", s.currentHandlers().LiveBindingsUpsert)
}

func (s *Server) handleLiveBindingsDelete(w http.ResponseWriter, r *http.Request) {
	s.handleLiveNumericDelete(w, r, "bid", "binding", "live bindings delete", "failed to delete workspace binding", s.currentHandlers().LiveBindingsDelete)
}

func (s *Server) handleLiveDictList(w http.ResponseWriter, r *http.Request) {
	s.handleLiveWorkspaceAction(w, r, liveScopeRead, http.StatusOK, "live dict list", "failed to list workspace dictionary", s.currentHandlers().LiveDictList)
}

func (s *Server) handleLiveDictUpsert(w http.ResponseWriter, r *http.Request) {
	s.handleLiveWorkspaceBodyAction(w, r, http.StatusOK, "live dict upsert", "failed to save dictionary entry", s.currentHandlers().LiveDictUpsert)
}

func (s *Server) handleLiveDictDelete(w http.ResponseWriter, r *http.Request) {
	s.handleLiveNumericDelete(w, r, "eid", "dictionary entry", "live dict delete", "failed to delete dictionary entry", s.currentHandlers().LiveDictDelete)
}

func (s *Server) handleLiveWorkspaceStatus(w http.ResponseWriter, r *http.Request) {
	s.handleLiveWorkspaceAction(w, r, liveScopeRead, http.StatusOK, "live workspace status", "failed to load workspace status", s.currentHandlers().LiveWorkspaceStatus)
}
