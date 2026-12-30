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
	maxStudioBodyBytes = 16 * 1024

	studioScopeRead        = "studio:read"
	studioScopeWrite       = "studio:write"
	studioScopeRotateToken = "studio:token:rotate"
)

func (s *Server) requireStudioRead(w http.ResponseWriter, r *http.Request, workspaceID string) (Handlers, oidc.StudioActorClaims, bool) {
	claims, ok := s.authenticateStudio(w, r, studioScopeRead, workspaceID)
	if !ok {
		return Handlers{}, oidc.StudioActorClaims{}, false
	}
	return s.currentHandlers(), claims, true
}

func (s *Server) requireStudioWrite(w http.ResponseWriter, r *http.Request, requiredScope, workspaceID string) (Handlers, oidc.StudioActorClaims, bool) {
	claims, ok := s.authenticateStudio(w, r, requiredScope, workspaceID)
	if !ok {
		return Handlers{}, oidc.StudioActorClaims{}, false
	}
	if s.isDraining() {
		writeJSONError(w, http.StatusServiceUnavailable, "draining", "server is draining for deployment")
		return Handlers{}, oidc.StudioActorClaims{}, false
	}
	return s.currentHandlers(), claims, true
}

func requireStudioProvider(w http.ResponseWriter, configured bool, name string) bool {
	if configured {
		return true
	}
	writeJSONError(w, http.StatusServiceUnavailable, "studio_unavailable", name+" provider is not configured")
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

func (s *Server) writeStudioError(w http.ResponseWriter, action string, err error, fallbackMsg string) {
	switch {
	case errors.Is(err, ErrBadRequest):
		writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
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
		writeJSONError(w, http.StatusInternalServerError, "studio_error", fallbackMsg)
	}
}

func (s *Server) finishStudioResult(w http.ResponseWriter, r *http.Request, status int, action, fallbackMsg string, payload any, err error) {
	if err != nil {
		s.writeStudioError(w, action, err, fallbackMsg)
		return
	}
	writeJSONForRequest(w, r, status, payload, false)
}

func (s *Server) handleStudioWorkspaceAction(
	w http.ResponseWriter,
	r *http.Request,
	scope string,
	status int,
	action string,
	fallbackMsg string,
	fn func(context.Context, oidc.StudioActorClaims, string) (any, error),
) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	var (
		actor oidc.StudioActorClaims
		auth  bool
	)
	if scope == studioScopeRead {
		_, actor, auth = s.requireStudioRead(w, r, wsID)
	} else {
		_, actor, auth = s.requireStudioWrite(w, r, scope, wsID)
	}
	if !auth || !requireStudioProvider(w, fn != nil, action) {
		return
	}
	payload, err := fn(r.Context(), actor, wsID)
	s.finishStudioResult(w, r, status, action, fallbackMsg, payload, err)
}

func (s *Server) handleStudioWorkspaceBodyAction(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	action string,
	fallbackMsg string,
	fn func(context.Context, oidc.StudioActorClaims, string, []byte) (any, error),
) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	_, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, wsID)
	if !ok || !requireStudioProvider(w, fn != nil, action) {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxStudioBodyBytes)
	if !ok {
		return
	}
	payload, err := fn(r.Context(), actor, wsID, body)
	s.finishStudioResult(w, r, status, action, fallbackMsg, payload, err)
}

func (s *Server) handleStudioSessionAction(
	w http.ResponseWriter,
	r *http.Request,
	scope string,
	action string,
	fallbackMsg string,
	fn func(context.Context, oidc.StudioActorClaims, string, string) (any, error),
) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	sid, ok := requirePathParam(w, r, "sid", "invalid_session_id", "session id")
	if !ok {
		return
	}
	_, actor, ok := s.requireStudioWrite(w, r, scope, wsID)
	if !ok || !requireStudioProvider(w, fn != nil, action) {
		return
	}
	payload, err := fn(r.Context(), actor, wsID, sid)
	s.finishStudioResult(w, r, http.StatusOK, action, fallbackMsg, payload, err)
}

func (s *Server) handleStudioNumericDelete(
	w http.ResponseWriter,
	r *http.Request,
	param string,
	label string,
	action string,
	fallbackMsg string,
	fn func(context.Context, oidc.StudioActorClaims, string, int64) (any, error),
) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	itemID, ok := parsePositiveNamedPathID(w, r, param, label)
	if !ok {
		return
	}
	_, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, wsID)
	if !ok || !requireStudioProvider(w, fn != nil, action) {
		return
	}
	payload, err := fn(r.Context(), actor, wsID, itemID)
	s.finishStudioResult(w, r, http.StatusOK, action, fallbackMsg, payload, err)
}

func (s *Server) handleStudioWorkspacesList(w http.ResponseWriter, r *http.Request) {
	h, actor, ok := s.requireStudioRead(w, r, "")
	if !ok || !requireStudioProvider(w, h.StudioWorkspacesList != nil, "studio workspaces") {
		return
	}
	payload, err := h.StudioWorkspacesList(r.Context(), actor)
	s.finishStudioResult(w, r, http.StatusOK, "studio workspaces list", "failed to list workspaces", payload, err)
}

func (s *Server) handleStudioWorkspacesCreate(w http.ResponseWriter, r *http.Request) {
	h, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, "")
	if !ok || !requireStudioProvider(w, h.StudioWorkspacesCreate != nil, "studio workspaces create") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxStudioBodyBytes)
	if !ok {
		return
	}
	payload, err := h.StudioWorkspacesCreate(r.Context(), actor, body)
	s.finishStudioResult(w, r, http.StatusCreated, "studio workspaces create", "failed to create workspace", payload, err)
}

func (s *Server) handleStudioWorkspaceGet(w http.ResponseWriter, r *http.Request) {
	s.handleStudioWorkspaceAction(w, r, studioScopeRead, http.StatusOK, "studio workspace get", "failed to load workspace", s.currentHandlers().StudioWorkspaceGet)
}

func (s *Server) handleStudioWorkspaceUpdate(w http.ResponseWriter, r *http.Request) {
	s.handleStudioWorkspaceBodyAction(w, r, http.StatusOK, "studio workspace update", "failed to update workspace", s.currentHandlers().StudioWorkspaceUpdate)
}

func (s *Server) handleStudioWorkspaceDelete(w http.ResponseWriter, r *http.Request) {
	s.handleStudioWorkspaceAction(w, r, studioScopeWrite, http.StatusOK, "studio workspace delete", "failed to delete workspace", s.currentHandlers().StudioWorkspaceDelete)
}

func (s *Server) handleStudioSessionsList(w http.ResponseWriter, r *http.Request) {
	s.handleStudioWorkspaceAction(w, r, studioScopeRead, http.StatusOK, "studio sessions list", "failed to list stream sessions", s.currentHandlers().StudioSessionsList)
}

func (s *Server) handleStudioSessionsCreate(w http.ResponseWriter, r *http.Request) {
	s.handleStudioWorkspaceBodyAction(w, r, http.StatusCreated, "studio sessions create", "failed to create stream session", s.currentHandlers().StudioSessionsCreate)
}

func (s *Server) handleStudioSessionUpdate(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	sid, ok := requirePathParam(w, r, "sid", "invalid_session_id", "session id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, wsID)
	if !ok || !requireStudioProvider(w, h.StudioSessionUpdate != nil, "studio session update") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxStudioBodyBytes)
	if !ok {
		return
	}
	payload, err := h.StudioSessionUpdate(r.Context(), actor, wsID, sid, body)
	s.finishStudioResult(w, r, http.StatusOK, "studio session update", "failed to update stream session", payload, err)
}

func (s *Server) handleStudioSessionDelete(w http.ResponseWriter, r *http.Request) {
	s.handleStudioSessionAction(w, r, studioScopeWrite, "studio session delete", "failed to delete stream session", s.currentHandlers().StudioSessionDelete)
}

func (s *Server) handleStudioSessionRotateToken(w http.ResponseWriter, r *http.Request) {
	s.handleStudioSessionAction(w, r, studioScopeRotateToken, "studio session rotate token", "failed to rotate OBS token", s.currentHandlers().StudioSessionRotateToken)
}

func (s *Server) handleStudioBindingsList(w http.ResponseWriter, r *http.Request) {
	s.handleStudioWorkspaceAction(w, r, studioScopeRead, http.StatusOK, "studio bindings list", "failed to list workspace bindings", s.currentHandlers().StudioBindingsList)
}

func (s *Server) handleStudioBindingsUpsert(w http.ResponseWriter, r *http.Request) {
	s.handleStudioWorkspaceBodyAction(w, r, http.StatusOK, "studio bindings upsert", "failed to save workspace binding", s.currentHandlers().StudioBindingsUpsert)
}

func (s *Server) handleStudioBindingsDelete(w http.ResponseWriter, r *http.Request) {
	s.handleStudioNumericDelete(w, r, "bid", "binding", "studio bindings delete", "failed to delete workspace binding", s.currentHandlers().StudioBindingsDelete)
}

func (s *Server) handleStudioDictList(w http.ResponseWriter, r *http.Request) {
	s.handleStudioWorkspaceAction(w, r, studioScopeRead, http.StatusOK, "studio dict list", "failed to list workspace dictionary", s.currentHandlers().StudioDictList)
}

func (s *Server) handleStudioDictUpsert(w http.ResponseWriter, r *http.Request) {
	s.handleStudioWorkspaceBodyAction(w, r, http.StatusOK, "studio dict upsert", "failed to save dictionary entry", s.currentHandlers().StudioDictUpsert)
}

func (s *Server) handleStudioDictDelete(w http.ResponseWriter, r *http.Request) {
	s.handleStudioNumericDelete(w, r, "eid", "dictionary entry", "studio dict delete", "failed to delete dictionary entry", s.currentHandlers().StudioDictDelete)
}

func (s *Server) handleStudioWorkspaceStatus(w http.ResponseWriter, r *http.Request) {
	s.handleStudioWorkspaceAction(w, r, studioScopeRead, http.StatusOK, "studio workspace status", "failed to load workspace status", s.currentHandlers().StudioWorkspaceStatus)
}
