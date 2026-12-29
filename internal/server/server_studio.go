package server

import (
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

func (s *Server) handleStudioWorkspacesList(w http.ResponseWriter, r *http.Request) {
	h, actor, ok := s.requireStudioRead(w, r, "")
	if !ok || !requireStudioProvider(w, h.StudioWorkspacesList != nil, "studio workspaces") {
		return
	}
	payload, err := h.StudioWorkspacesList(r.Context(), actor)
	if err != nil {
		s.writeStudioError(w, "studio workspaces list", err, "failed to list workspaces")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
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
	if err != nil {
		s.writeStudioError(w, "studio workspaces create", err, "failed to create workspace")
		return
	}
	writeJSONForRequest(w, r, http.StatusCreated, payload, false)
}

func (s *Server) handleStudioWorkspaceGet(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioRead(w, r, wsID)
	if !ok || !requireStudioProvider(w, h.StudioWorkspaceGet != nil, "studio workspace get") {
		return
	}
	payload, err := h.StudioWorkspaceGet(r.Context(), actor, wsID)
	if err != nil {
		s.writeStudioError(w, "studio workspace get", err, "failed to load workspace")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioWorkspaceUpdate(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, wsID)
	if !ok || !requireStudioProvider(w, h.StudioWorkspaceUpdate != nil, "studio workspace update") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxStudioBodyBytes)
	if !ok {
		return
	}
	payload, err := h.StudioWorkspaceUpdate(r.Context(), actor, wsID, body)
	if err != nil {
		s.writeStudioError(w, "studio workspace update", err, "failed to update workspace")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioWorkspaceDelete(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, wsID)
	if !ok || !requireStudioProvider(w, h.StudioWorkspaceDelete != nil, "studio workspace delete") {
		return
	}
	payload, err := h.StudioWorkspaceDelete(r.Context(), actor, wsID)
	if err != nil {
		s.writeStudioError(w, "studio workspace delete", err, "failed to delete workspace")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioSessionsList(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioRead(w, r, wsID)
	if !ok || !requireStudioProvider(w, h.StudioSessionsList != nil, "studio sessions list") {
		return
	}
	payload, err := h.StudioSessionsList(r.Context(), actor, wsID)
	if err != nil {
		s.writeStudioError(w, "studio sessions list", err, "failed to list stream sessions")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioSessionsCreate(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, wsID)
	if !ok || !requireStudioProvider(w, h.StudioSessionsCreate != nil, "studio sessions create") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxStudioBodyBytes)
	if !ok {
		return
	}
	payload, err := h.StudioSessionsCreate(r.Context(), actor, wsID, body)
	if err != nil {
		s.writeStudioError(w, "studio sessions create", err, "failed to create stream session")
		return
	}
	writeJSONForRequest(w, r, http.StatusCreated, payload, false)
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
	if err != nil {
		s.writeStudioError(w, "studio session update", err, "failed to update stream session")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioSessionDelete(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	sid, ok := requirePathParam(w, r, "sid", "invalid_session_id", "session id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, wsID)
	if !ok || !requireStudioProvider(w, h.StudioSessionDelete != nil, "studio session delete") {
		return
	}
	payload, err := h.StudioSessionDelete(r.Context(), actor, wsID, sid)
	if err != nil {
		s.writeStudioError(w, "studio session delete", err, "failed to delete stream session")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioSessionRotateToken(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	sid, ok := requirePathParam(w, r, "sid", "invalid_session_id", "session id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioWrite(w, r, studioScopeRotateToken, wsID)
	if !ok || !requireStudioProvider(w, h.StudioSessionRotateToken != nil, "studio session rotate token") {
		return
	}
	payload, err := h.StudioSessionRotateToken(r.Context(), actor, wsID, sid)
	if err != nil {
		s.writeStudioError(w, "studio session rotate token", err, "failed to rotate OBS token")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioBindingsList(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioRead(w, r, wsID)
	if !ok || !requireStudioProvider(w, h.StudioBindingsList != nil, "studio bindings list") {
		return
	}
	payload, err := h.StudioBindingsList(r.Context(), actor, wsID)
	if err != nil {
		s.writeStudioError(w, "studio bindings list", err, "failed to list workspace bindings")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioBindingsUpsert(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, wsID)
	if !ok || !requireStudioProvider(w, h.StudioBindingsUpsert != nil, "studio bindings upsert") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxStudioBodyBytes)
	if !ok {
		return
	}
	payload, err := h.StudioBindingsUpsert(r.Context(), actor, wsID, body)
	if err != nil {
		s.writeStudioError(w, "studio bindings upsert", err, "failed to save workspace binding")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioBindingsDelete(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	bid, ok := parsePositiveNamedPathID(w, r, "bid", "binding")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, wsID)
	if !ok || !requireStudioProvider(w, h.StudioBindingsDelete != nil, "studio bindings delete") {
		return
	}
	payload, err := h.StudioBindingsDelete(r.Context(), actor, wsID, bid)
	if err != nil {
		s.writeStudioError(w, "studio bindings delete", err, "failed to delete workspace binding")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioDictList(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioRead(w, r, wsID)
	if !ok || !requireStudioProvider(w, h.StudioDictList != nil, "studio dict list") {
		return
	}
	payload, err := h.StudioDictList(r.Context(), actor, wsID)
	if err != nil {
		s.writeStudioError(w, "studio dict list", err, "failed to list workspace dictionary")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioDictUpsert(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, wsID)
	if !ok || !requireStudioProvider(w, h.StudioDictUpsert != nil, "studio dict upsert") {
		return
	}
	body, ok := s.readBoundedJSONBody(w, r, maxStudioBodyBytes)
	if !ok {
		return
	}
	payload, err := h.StudioDictUpsert(r.Context(), actor, wsID, body)
	if err != nil {
		s.writeStudioError(w, "studio dict upsert", err, "failed to save dictionary entry")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioDictDelete(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	eid, ok := parsePositiveNamedPathID(w, r, "eid", "dictionary entry")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioWrite(w, r, studioScopeWrite, wsID)
	if !ok || !requireStudioProvider(w, h.StudioDictDelete != nil, "studio dict delete") {
		return
	}
	payload, err := h.StudioDictDelete(r.Context(), actor, wsID, eid)
	if err != nil {
		s.writeStudioError(w, "studio dict delete", err, "failed to delete dictionary entry")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}

func (s *Server) handleStudioWorkspaceStatus(w http.ResponseWriter, r *http.Request) {
	wsID, ok := requirePathParam(w, r, "id", "invalid_workspace_id", "workspace id")
	if !ok {
		return
	}
	h, actor, ok := s.requireStudioRead(w, r, wsID)
	if !ok || !requireStudioProvider(w, h.StudioWorkspaceStatus != nil, "studio workspace status") {
		return
	}
	payload, err := h.StudioWorkspaceStatus(r.Context(), actor, wsID)
	if err != nil {
		s.writeStudioError(w, "studio workspace status", err, "failed to load workspace status")
		return
	}
	writeJSONForRequest(w, r, http.StatusOK, payload, false)
}
