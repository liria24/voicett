package bot

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/liria24/voicett/internal/obs"
	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/streamsource"
)

const (
	maxStudioWorkspacesPerOwner   = 10
	maxStudioSessionsPerWorkspace = 4
	maxStudioBindingsPerWorkspace = 10
	maxStudioPolicyJSONBytes      = 4096
	maxStudioRoleVoicesJSONBytes  = 4096
	maxStudioBindingConfigBytes   = 4096
)

var (
	// ErrStudioBadRequest maps Studio input validation errors to HTTP 400.
	ErrStudioBadRequest = errors.New("studio bad request")
	// ErrStudioForbidden maps ownership / cross-tenant / scope violations to HTTP 403.
	ErrStudioForbidden = errors.New("studio forbidden")
	// ErrStudioNotFound maps missing Studio resources to HTTP 404.
	ErrStudioNotFound = errors.New("studio not found")
	// ErrStudioConflict maps Studio resource caps or conflicts to HTTP 409.
	ErrStudioConflict = errors.New("studio conflict")

	studioExternalIDRe       = regexp.MustCompile(`^[A-Za-z0-9_:@.-]{1,128}$`)
	studioYouTubeChannelIDRe = regexp.MustCompile(`^UC[A-Za-z0-9_-]{20,30}$`)
	studioYouTubeVideoIDRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	studioVoiceIDRe          = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// StudioWorkspaceDTO is the privacy-safe Studio API projection of store.Workspace.
type StudioWorkspaceDTO struct {
	WorkspaceID     string    `json:"workspace_id"`
	Kind            string    `json:"kind"`
	DefaultProvider string    `json:"default_provider"`
	DefaultVoiceID  string    `json:"default_voice_id"`
	DefaultStyleID  int       `json:"default_style_id"`
	SpeedScale      float64   `json:"speed_scale"`
	VolumePercent   int       `json:"volume_percent"`
	MaxChars        int       `json:"max_chars"`
	Locale          string    `json:"locale"`
	PolicyJSON      string    `json:"policy_json"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// StudioSessionDTO is the safe Studio API projection of store.StreamSession.
// obs_token_hash is NEVER returned; OBSToken is populated ONLY once on creation or token rotation.
type StudioSessionDTO struct {
	SessionID          string     `json:"session_id"`
	WorkspaceID        string     `json:"workspace_id"`
	Status             string     `json:"status"`
	SpeakerMode        string     `json:"speaker_mode"`
	RoleVoicesJSON     string     `json:"role_voices_json"`
	CaptionEnabled     bool       `json:"caption_enabled"`
	CreditBadgeEnabled bool       `json:"credit_badge_enabled"`
	LastConnectedAt    *time.Time `json:"last_connected_at,omitempty"`
	UpdatedAt          time.Time  `json:"updated_at"`
	OBSToken           string     `json:"obs_token,omitempty"`
}

// StudioBindingDTO is the sanitized Studio API projection of store.WorkspaceBinding.
// Secret fields (such as an optional BYO YouTube api_key) are stripped from ConfigJSON on read.
type StudioBindingDTO struct {
	BindingID   int64     `json:"binding_id"`
	WorkspaceID string    `json:"workspace_id"`
	Platform    string    `json:"platform"`
	ExternalID  string    `json:"external_id"`
	Role        string    `json:"role"`
	Enabled     bool      `json:"enabled"`
	ConfigJSON  string    `json:"config_json"`
	HasAPIKey   bool      `json:"has_api_key"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// StudioDictEntryDTO is the Studio API projection of store.WorkspaceDictEntry.
type StudioDictEntryDTO struct {
	EntryID     int64     `json:"entry_id"`
	WorkspaceID string    `json:"workspace_id"`
	Pattern     string    `json:"pattern"`
	IsRegex     bool      `json:"is_regex"`
	Replacement string    `json:"replacement"`
	Priority    int       `json:"priority"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// StudioSessionStatusDTO reports live OBS connection metrics without raw chat text.
type StudioSessionStatusDTO struct {
	SessionID          string     `json:"session_id"`
	Status             string     `json:"status"`
	OBSClients         int        `json:"obs_clients"`
	HasAudibleLeader   bool       `json:"has_audible_leader"`
	CaptionEnabled     bool       `json:"caption_enabled"`
	CreditBadgeEnabled bool       `json:"credit_badge_enabled"`
	LastConnectedAt    *time.Time `json:"last_connected_at,omitempty"`
}

// StudioWorkspaceStatusDTO reports privacy-safe live session and stream source connectivity.
type StudioWorkspaceStatusDTO struct {
	WorkspaceID string                      `json:"workspace_id"`
	Sessions    []StudioSessionStatusDTO    `json:"sessions"`
	Sources     []streamsource.SourceStatus `json:"sources"`
}

// StudioWorkspaceCreateRequest configures a newly created livestream workspace.
type StudioWorkspaceCreateRequest struct {
	Kind            string   `json:"kind"`
	DefaultProvider string   `json:"default_provider"`
	DefaultVoiceID  string   `json:"default_voice_id"`
	DefaultStyleID  *int     `json:"default_style_id"`
	SpeedScale      *float64 `json:"speed_scale"`
	VolumePercent   *int     `json:"volume_percent"`
	MaxChars        *int     `json:"max_chars"`
	Locale          string   `json:"locale"`
	PolicyJSON      string   `json:"policy_json"`
}

// StudioWorkspaceUpdateRequest updates mutable workspace reading settings.
type StudioWorkspaceUpdateRequest struct {
	DefaultProvider *string  `json:"default_provider"`
	DefaultVoiceID  *string  `json:"default_voice_id"`
	DefaultStyleID  *int     `json:"default_style_id"`
	SpeedScale      *float64 `json:"speed_scale"`
	VolumePercent   *int     `json:"volume_percent"`
	MaxChars        *int     `json:"max_chars"`
	Locale          *string  `json:"locale"`
	PolicyJSON      *string  `json:"policy_json"`
}

// StudioSessionCreateRequest configures a newly created OBS Browser Source stream session.
type StudioSessionCreateRequest struct {
	SpeakerMode        string `json:"speaker_mode"`
	RoleVoicesJSON     string `json:"role_voices_json"`
	CaptionEnabled     *bool  `json:"caption_enabled"`
	CreditBadgeEnabled *bool  `json:"credit_badge_enabled"`
}

// StudioSessionUpdateRequest updates mutable OBS overlay & speaker tiering flags.
type StudioSessionUpdateRequest struct {
	SpeakerMode        *string `json:"speaker_mode"`
	RoleVoicesJSON     *string `json:"role_voices_json"`
	CaptionEnabled     *bool   `json:"caption_enabled"`
	CreditBadgeEnabled *bool   `json:"credit_badge_enabled"`
}

// StudioBindingUpsertRequest connects or updates a platform binding on a workspace.
type StudioBindingUpsertRequest struct {
	Platform   string `json:"platform"`
	ExternalID string `json:"external_id"`
	Role       string `json:"role"`
	Enabled    *bool  `json:"enabled"`
	ConfigJSON string `json:"config_json"`
}

// StudioDictUpsertRequest creates or updates a workspace reading dictionary rule.
type StudioDictUpsertRequest struct {
	Pattern     string `json:"pattern"`
	IsRegex     bool   `json:"is_regex"`
	Replacement string `json:"replacement"`
	Priority    *int   `json:"priority"`
}

func randomPrefixedID(prefix string) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(raw[:]), nil
}

func workspaceToDTO(ws store.Workspace) StudioWorkspaceDTO {
	return StudioWorkspaceDTO{
		WorkspaceID:     ws.WorkspaceID,
		Kind:            ws.Kind,
		DefaultProvider: ws.DefaultProvider,
		DefaultVoiceID:  ws.DefaultVoiceID,
		DefaultStyleID:  ws.DefaultStyleID,
		SpeedScale:      ws.SpeedScale,
		VolumePercent:   ws.VolumePercent,
		MaxChars:        ws.MaxChars,
		Locale:          ws.Locale,
		PolicyJSON:      ws.PolicyJSON,
		UpdatedAt:       ws.UpdatedAt,
	}
}

func sessionToDTO(ss store.StreamSession, plainToken string) StudioSessionDTO {
	var lastConn *time.Time
	if !ss.LastConnectedAt.IsZero() {
		t := ss.LastConnectedAt
		lastConn = &t
	}
	return StudioSessionDTO{
		SessionID:          ss.SessionID,
		WorkspaceID:        ss.WorkspaceID,
		Status:             ss.Status,
		SpeakerMode:        ss.SpeakerMode,
		RoleVoicesJSON:     ss.RoleVoicesJSON,
		CaptionEnabled:     ss.CaptionEnabled,
		CreditBadgeEnabled: ss.CreditBadgeEnabled,
		LastConnectedAt:    lastConn,
		UpdatedAt:          ss.UpdatedAt,
		OBSToken:           plainToken,
	}
}

func sanitizeBindingConfigForRead(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return "{}", false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return "{}", false
	}
	hasKey := false
	for _, secretKey := range []string{"api_key", "access_token", "refresh_token", "client_secret"} {
		if v, ok := obj[secretKey]; ok {
			if s, okStr := v.(string); okStr && strings.TrimSpace(s) != "" && secretKey == "api_key" {
				hasKey = true
			}
			delete(obj, secretKey)
		}
	}
	clean, err := json.Marshal(obj)
	if err != nil {
		return "{}", hasKey
	}
	return string(clean), hasKey
}

func bindingToDTO(b store.WorkspaceBinding) StudioBindingDTO {
	cleanCfg, hasAPIKey := sanitizeBindingConfigForRead(b.ConfigJSON)
	return StudioBindingDTO{
		BindingID:   b.BindingID,
		WorkspaceID: b.WorkspaceID,
		Platform:    b.Platform,
		ExternalID:  b.ExternalID,
		Role:        b.Role,
		Enabled:     b.Enabled,
		ConfigJSON:  cleanCfg,
		HasAPIKey:   hasAPIKey,
		UpdatedAt:   b.UpdatedAt,
	}
}

func dictEntryToDTO(e store.WorkspaceDictEntry) StudioDictEntryDTO {
	return StudioDictEntryDTO{
		EntryID:     e.EntryID,
		WorkspaceID: e.WorkspaceID,
		Pattern:     e.Pattern,
		IsRegex:     e.IsRegex,
		Replacement: e.Replacement,
		Priority:    e.Priority,
		UpdatedAt:   e.UpdatedAt,
	}
}

func validateJSONObject(raw string, maxBytes int, field string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}", nil
	}
	if len(trimmed) > maxBytes {
		return "", fmt.Errorf("%w: %s exceeds %d bytes", ErrStudioBadRequest, field, maxBytes)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return "", fmt.Errorf("%w: %s must be a JSON object", ErrStudioBadRequest, field)
	}
	norm, err := json.Marshal(obj)
	if err != nil {
		return "", fmt.Errorf("%w: invalid %s", ErrStudioBadRequest, field)
	}
	return string(norm), nil
}

func validateWorkspaceProvider(provider string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(provider))
	switch p {
	case speech.ProviderVoicevox, speech.ProviderChibi, speech.ProviderOpenJTalk:
		return p, nil
	default:
		return "", fmt.Errorf("%w: unsupported default_provider", ErrStudioBadRequest)
	}
}

func validateWorkspaceLocale(locale string) (string, error) {
	l := strings.ToLower(strings.TrimSpace(locale))
	switch l {
	case "ja", "en":
		return l, nil
	default:
		return "", fmt.Errorf("%w: locale must be ja or en", ErrStudioBadRequest)
	}
}

func validateWorkspaceSettings(ws *store.Workspace) error {
	p, err := validateWorkspaceProvider(ws.DefaultProvider)
	if err != nil {
		return err
	}
	ws.DefaultProvider = p

	ws.DefaultVoiceID = strings.TrimSpace(ws.DefaultVoiceID)
	if ws.DefaultVoiceID != "" && !studioVoiceIDRe.MatchString(ws.DefaultVoiceID) {
		return fmt.Errorf("%w: invalid default_voice_id", ErrStudioBadRequest)
	}
	if ws.DefaultStyleID < 0 || ws.DefaultStyleID > 100000 {
		return fmt.Errorf("%w: default_style_id out of range", ErrStudioBadRequest)
	}
	if ws.SpeedScale < 0.5 || ws.SpeedScale > 2.0 {
		return fmt.Errorf("%w: speed_scale must be between 0.5 and 2.0", ErrStudioBadRequest)
	}
	if ws.VolumePercent < 10 || ws.VolumePercent > 200 {
		return fmt.Errorf("%w: volume_percent must be between 10 and 200", ErrStudioBadRequest)
	}
	if ws.MaxChars < 10 || ws.MaxChars > 200 {
		return fmt.Errorf("%w: max_chars must be between 10 and 200", ErrStudioBadRequest)
	}
	l, err := validateWorkspaceLocale(ws.Locale)
	if err != nil {
		return err
	}
	ws.Locale = l

	pol, err := validateJSONObject(ws.PolicyJSON, maxStudioPolicyJSONBytes, "policy_json")
	if err != nil {
		return err
	}
	ws.PolicyJSON = pol
	return nil
}

func validateSpeakerMode(mode string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	switch m {
	case "", store.SpeakerModeFixed:
		return store.SpeakerModeFixed, nil
	case store.SpeakerModeRoleTiered:
		return store.SpeakerModeRoleTiered, nil
	default:
		return "", fmt.Errorf("%w: speaker_mode must be fixed or role_tiered", ErrStudioBadRequest)
	}
}

func (b *Bot) loadOwnedWorkspace(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string) (store.Workspace, error) {
	if b == nil || b.store == nil {
		return store.Workspace{}, errors.New("store is not configured")
	}
	sub := strings.TrimSpace(actor.Subject)
	wsID := strings.TrimSpace(workspaceID)
	if sub == "" || wsID == "" || strings.HasPrefix(wsID, store.DiscordWorkspacePrefix) {
		return store.Workspace{}, ErrStudioForbidden
	}
	if actor.WorkspaceID != "" && actor.WorkspaceID != wsID {
		return store.Workspace{}, ErrStudioForbidden
	}
	ws, found, err := b.store.GetWorkspace(ctx, wsID)
	if err != nil {
		return store.Workspace{}, err
	}
	if !found {
		return store.Workspace{}, ErrStudioNotFound
	}
	if ws.OwnerAccountID == "" || ws.OwnerAccountID != sub {
		return store.Workspace{}, ErrStudioForbidden
	}
	return ws, nil
}

// StudioListWorkspaces returns all livestream workspaces owned by the verified actor.
func (b *Bot) StudioListWorkspaces(ctx context.Context, actor oidc.StudioActorClaims) (map[string]any, error) {
	if b == nil || b.store == nil {
		return nil, errors.New("store is not configured")
	}
	sub := strings.TrimSpace(actor.Subject)
	if sub == "" {
		return nil, ErrStudioForbidden
	}
	rows, err := b.store.ListWorkspacesByOwner(ctx, sub)
	if err != nil {
		return nil, err
	}
	items := make([]StudioWorkspaceDTO, 0, len(rows))
	for _, ws := range rows {
		if actor.WorkspaceID != "" && ws.WorkspaceID != actor.WorkspaceID {
			continue
		}
		items = append(items, workspaceToDTO(ws))
	}
	return map[string]any{"workspaces": items}, nil
}

// StudioCreateWorkspace creates a new livestream workspace owned by actor.Subject.
func (b *Bot) StudioCreateWorkspace(ctx context.Context, actor oidc.StudioActorClaims, req StudioWorkspaceCreateRequest) (StudioWorkspaceDTO, error) {
	if b == nil || b.store == nil {
		return StudioWorkspaceDTO{}, errors.New("store is not configured")
	}
	sub := strings.TrimSpace(actor.Subject)
	if sub == "" || actor.WorkspaceID != "" {
		return StudioWorkspaceDTO{}, ErrStudioForbidden
	}
	existing, err := b.store.ListWorkspacesByOwner(ctx, sub)
	if err != nil {
		return StudioWorkspaceDTO{}, err
	}
	if len(existing) >= maxStudioWorkspacesPerOwner {
		return StudioWorkspaceDTO{}, fmt.Errorf("%w: workspace limit reached (%d)", ErrStudioConflict, maxStudioWorkspacesPerOwner)
	}

	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = store.WorkspaceKindStreamChannel
	}
	if kind != store.WorkspaceKindStreamChannel && kind != store.WorkspaceKindHybrid {
		return StudioWorkspaceDTO{}, fmt.Errorf("%w: kind must be stream_channel or hybrid", ErrStudioBadRequest)
	}

	wsID, err := randomPrefixedID("ws_")
	if err != nil {
		return StudioWorkspaceDTO{}, err
	}
	ws := store.Workspace{
		WorkspaceID:     wsID,
		Kind:            kind,
		OwnerAccountID:  sub,
		DefaultProvider: cmp.Or(strings.TrimSpace(req.DefaultProvider), speech.ProviderVoicevox),
		DefaultVoiceID:  cmp.Or(strings.TrimSpace(req.DefaultVoiceID), "mei_normal"),
		DefaultStyleID:  speech.DefaultStyleID,
		SpeedScale:      1.15,
		VolumePercent:   100,
		MaxChars:        60,
		Locale:          cmp.Or(strings.TrimSpace(req.Locale), "ja"),
		PolicyJSON:      cmp.Or(strings.TrimSpace(req.PolicyJSON), "{}"),
		UpdatedAt:       b.nowFn().UTC(),
	}
	if req.DefaultStyleID != nil {
		ws.DefaultStyleID = *req.DefaultStyleID
	}
	if req.SpeedScale != nil {
		ws.SpeedScale = *req.SpeedScale
	}
	if req.VolumePercent != nil {
		ws.VolumePercent = *req.VolumePercent
	}
	if req.MaxChars != nil {
		ws.MaxChars = *req.MaxChars
	}
	if err := validateWorkspaceSettings(&ws); err != nil {
		return StudioWorkspaceDTO{}, err
	}
	if err := b.store.UpsertWorkspace(ctx, ws); err != nil {
		return StudioWorkspaceDTO{}, err
	}
	return workspaceToDTO(ws), nil
}

// StudioGetWorkspace loads a single owned workspace.
func (b *Bot) StudioGetWorkspace(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string) (StudioWorkspaceDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return StudioWorkspaceDTO{}, err
	}
	return workspaceToDTO(ws), nil
}

// StudioUpdateWorkspace mutates voice/speed/volume/policy settings on an owned workspace.
func (b *Bot) StudioUpdateWorkspace(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string, req StudioWorkspaceUpdateRequest) (StudioWorkspaceDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return StudioWorkspaceDTO{}, err
	}
	if req.DefaultProvider != nil {
		ws.DefaultProvider = *req.DefaultProvider
	}
	if req.DefaultVoiceID != nil {
		ws.DefaultVoiceID = *req.DefaultVoiceID
	}
	if req.DefaultStyleID != nil {
		ws.DefaultStyleID = *req.DefaultStyleID
	}
	if req.SpeedScale != nil {
		ws.SpeedScale = *req.SpeedScale
	}
	if req.VolumePercent != nil {
		ws.VolumePercent = *req.VolumePercent
	}
	if req.MaxChars != nil {
		ws.MaxChars = *req.MaxChars
	}
	if req.Locale != nil {
		ws.Locale = *req.Locale
	}
	if req.PolicyJSON != nil {
		ws.PolicyJSON = *req.PolicyJSON
	}
	ws.UpdatedAt = b.nowFn().UTC()

	if err := validateWorkspaceSettings(&ws); err != nil {
		return StudioWorkspaceDTO{}, err
	}
	if err := b.store.UpsertWorkspace(ctx, ws); err != nil {
		return StudioWorkspaceDTO{}, err
	}
	b.RefreshWorkspaceStreamSessions(ctx, ws.WorkspaceID, false)
	return workspaceToDTO(ws), nil
}

// StudioDeleteWorkspace removes an owned workspace from SQLite FIRST (#7) and then tears down all active OBS sessions and chat sources.
func (b *Bot) StudioDeleteWorkspace(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	sessions, err := b.store.ListStreamSessionsByWorkspace(ctx, ws.WorkspaceID)
	if err != nil {
		return nil, err
	}
	deleted, err := b.store.DeleteWorkspace(ctx, ws.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if !deleted {
		return nil, ErrStudioNotFound
	}
	b.stopWorkspaceSources(ws.WorkspaceID)
	for _, ss := range sessions {
		if b.obsHub != nil {
			b.obsHub.RevokeTokenHashAndDisconnect(ss.SessionID, ss.OBSTokenHash, obs.CloseCodeSessionClosed, "workspace deleted")
		}
		b.RemoveStreamSession(ctx, ss.SessionID)
	}
	return map[string]any{"deleted": true, "workspace_id": ws.WorkspaceID}, nil
}

// StudioListSessions lists all OBS stream sessions configured for an owned workspace.
func (b *Bot) StudioListSessions(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := b.store.ListStreamSessionsByWorkspace(ctx, ws.WorkspaceID)
	if err != nil {
		return nil, err
	}
	items := make([]StudioSessionDTO, 0, len(rows))
	for _, ss := range rows {
		items = append(items, sessionToDTO(ss, ""))
	}
	return map[string]any{"sessions": items}, nil
}

// StudioCreateSession creates a stream session, hashes a fresh 256-bit CSPRNG OBS token, and returns plaintext once.
func (b *Bot) StudioCreateSession(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string, req StudioSessionCreateRequest) (StudioSessionDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return StudioSessionDTO{}, err
	}
	existing, err := b.store.ListStreamSessionsByWorkspace(ctx, ws.WorkspaceID)
	if err != nil {
		return StudioSessionDTO{}, err
	}
	if len(existing) >= maxStudioSessionsPerWorkspace {
		return StudioSessionDTO{}, fmt.Errorf("%w: session limit reached (%d)", ErrStudioConflict, maxStudioSessionsPerWorkspace)
	}

	mode, err := validateSpeakerMode(req.SpeakerMode)
	if err != nil {
		return StudioSessionDTO{}, err
	}
	roleVoices, err := validateJSONObject(req.RoleVoicesJSON, maxStudioRoleVoicesJSONBytes, "role_voices_json")
	if err != nil {
		return StudioSessionDTO{}, err
	}
	sid, err := randomPrefixedID("sess_")
	if err != nil {
		return StudioSessionDTO{}, err
	}
	rawToken, err := obs.GenerateOBSToken()
	if err != nil {
		return StudioSessionDTO{}, err
	}

	creditBadge := true
	if req.CreditBadgeEnabled != nil {
		creditBadge = *req.CreditBadgeEnabled
	}
	captionEnabled := false
	if req.CaptionEnabled != nil {
		captionEnabled = *req.CaptionEnabled
	}

	ss := store.StreamSession{
		SessionID:          sid,
		WorkspaceID:        ws.WorkspaceID,
		OBSTokenHash:       obs.HashOBSToken(rawToken),
		Status:             store.StreamStatusIdle,
		SpeakerMode:        mode,
		RoleVoicesJSON:     roleVoices,
		CaptionEnabled:     captionEnabled,
		CreditBadgeEnabled: creditBadge,
		UpdatedAt:          b.nowFn().UTC(),
	}
	if err := b.store.UpsertStreamSession(ctx, ss); err != nil {
		return StudioSessionDTO{}, err
	}
	return sessionToDTO(ss, rawToken), nil
}

// StudioUpdateSession updates caption, credit badge, and speaker tiering via targeted SQL UPDATE so
// concurrent OBS token rotations can never be clobbered or resurrected (#2).
func (b *Bot) StudioUpdateSession(ctx context.Context, actor oidc.StudioActorClaims, workspaceID, sessionID string, req StudioSessionUpdateRequest) (StudioSessionDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return StudioSessionDTO{}, err
	}
	sid := strings.TrimSpace(sessionID)
	ss, err := b.store.GetStreamSession(ctx, sid)
	if err != nil {
		return StudioSessionDTO{}, err
	}
	if ss == nil || ss.WorkspaceID != ws.WorkspaceID {
		return StudioSessionDTO{}, ErrStudioNotFound
	}
	if req.SpeakerMode != nil {
		mode, mErr := validateSpeakerMode(*req.SpeakerMode)
		if mErr != nil {
			return StudioSessionDTO{}, mErr
		}
		ss.SpeakerMode = mode
	}
	if req.RoleVoicesJSON != nil {
		rv, rvErr := validateJSONObject(*req.RoleVoicesJSON, maxStudioRoleVoicesJSONBytes, "role_voices_json")
		if rvErr != nil {
			return StudioSessionDTO{}, rvErr
		}
		ss.RoleVoicesJSON = rv
	}
	if req.CaptionEnabled != nil {
		ss.CaptionEnabled = *req.CaptionEnabled
	}
	if req.CreditBadgeEnabled != nil {
		ss.CreditBadgeEnabled = *req.CreditBadgeEnabled
	}
	ss.UpdatedAt = b.nowFn().UTC()

	updated, err := b.store.UpdateStreamSessionSettings(
		ctx,
		ws.WorkspaceID,
		sid,
		ss.SpeakerMode,
		ss.RoleVoicesJSON,
		ss.CaptionEnabled,
		ss.CreditBadgeEnabled,
		ss.UpdatedAt,
	)
	if err != nil {
		return StudioSessionDTO{}, err
	}
	if !updated {
		return StudioSessionDTO{}, ErrStudioNotFound
	}
	b.RefreshWorkspaceStreamSessions(ctx, ws.WorkspaceID, false)
	return sessionToDTO(*ss, ""), nil
}

// StudioDeleteSession deletes a stream session from SQLite FIRST (#7), revokes its token hash,
// and closes any active OBS connections for it.
func (b *Bot) StudioDeleteSession(ctx context.Context, actor oidc.StudioActorClaims, workspaceID, sessionID string) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	sid := strings.TrimSpace(sessionID)
	ss, err := b.store.GetStreamSession(ctx, sid)
	if err != nil {
		return nil, err
	}
	if ss == nil || ss.WorkspaceID != ws.WorkspaceID {
		return nil, ErrStudioNotFound
	}
	deleted, err := b.store.DeleteStreamSession(ctx, ws.WorkspaceID, sid)
	if err != nil {
		return nil, err
	}
	if !deleted {
		return nil, ErrStudioNotFound
	}
	if b.obsHub != nil {
		b.obsHub.RevokeTokenHashAndDisconnect(sid, ss.OBSTokenHash, obs.CloseCodeSessionClosed, "session deleted")
	}
	b.RemoveStreamSession(ctx, sid)
	return map[string]any{"deleted": true, "session_id": sid}, nil
}

// StudioRotateSessionToken atomically rotates obs_token_hash via targeted SQL UPDATE (#2),
// revokes the prior hash against pre-auth TOCTOU races (#7), disconnects active OBS tabs,
// and returns the newly generated plaintext OBS token once.
func (b *Bot) StudioRotateSessionToken(ctx context.Context, actor oidc.StudioActorClaims, workspaceID, sessionID string) (StudioSessionDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return StudioSessionDTO{}, err
	}
	sid := strings.TrimSpace(sessionID)
	ss, err := b.store.GetStreamSession(ctx, sid)
	if err != nil {
		return StudioSessionDTO{}, err
	}
	if ss == nil || ss.WorkspaceID != ws.WorkspaceID {
		return StudioSessionDTO{}, ErrStudioNotFound
	}
	oldHash := ss.OBSTokenHash
	newToken, err := obs.GenerateOBSToken()
	if err != nil {
		return StudioSessionDTO{}, err
	}
	newHash := obs.HashOBSToken(newToken)
	now := b.nowFn().UTC()
	updated, err := b.store.UpdateStreamSessionTokenHash(ctx, ws.WorkspaceID, sid, newHash, now)
	if err != nil {
		return StudioSessionDTO{}, err
	}
	if !updated {
		return StudioSessionDTO{}, ErrStudioNotFound
	}
	ss.OBSTokenHash = newHash
	ss.UpdatedAt = now
	if b.obsHub != nil {
		b.obsHub.RevokeTokenHashAndDisconnect(sid, oldHash, obs.CloseCodeUnauthorized, "token rotated")
	}
	return sessionToDTO(*ss, newToken), nil
}

// StudioListBindings lists all bindings for an owned workspace with secret config fields stripped.
func (b *Bot) StudioListBindings(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := b.store.ListWorkspaceBindings(ctx, ws.WorkspaceID)
	if err != nil {
		return nil, err
	}
	items := make([]StudioBindingDTO, 0, len(rows))
	for _, row := range rows {
		items = append(items, bindingToDTO(row))
	}
	return map[string]any{"bindings": items}, nil
}

// StudioUpsertBinding saves or updates a Twitch/YouTube/Discord binding on an owned workspace.
func (b *Bot) StudioUpsertBinding(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string, req StudioBindingUpsertRequest) (StudioBindingDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return StudioBindingDTO{}, err
	}
	platform := strings.ToLower(strings.TrimSpace(req.Platform))
	switch platform {
	case "twitch", "youtube", "discord":
	default:
		return StudioBindingDTO{}, fmt.Errorf("%w: platform must be twitch, youtube, or discord", ErrStudioBadRequest)
	}
	role := strings.ToLower(strings.TrimSpace(req.Role))
	if role == "" {
		role = "source"
	}
	switch role {
	case "source", "control", "sink":
	default:
		return StudioBindingDTO{}, fmt.Errorf("%w: role must be source, control, or sink", ErrStudioBadRequest)
	}
	externalID := strings.TrimSpace(req.ExternalID)
	if !studioExternalIDRe.MatchString(externalID) {
		return StudioBindingDTO{}, fmt.Errorf("%w: invalid external_id", ErrStudioBadRequest)
	}
	if platform == "youtube" && role == "source" && !studioYouTubeChannelIDRe.MatchString(externalID) && !studioYouTubeVideoIDRe.MatchString(externalID) {
		return StudioBindingDTO{}, fmt.Errorf("%w: youtube source external_id must be a UC channel ID or 11-char video ID", ErrStudioBadRequest)
	}
	cfgJSON, err := validateJSONObject(req.ConfigJSON, maxStudioBindingConfigBytes, "config_json")
	if err != nil {
		return StudioBindingDTO{}, err
	}
	// Reject accidental persistence of OAuth access/refresh tokens in Railway SQLite (H5 SoT separation)
	// and ensure optional YouTube config fields have string types.
	var cfgObj map[string]any
	if err := json.Unmarshal([]byte(cfgJSON), &cfgObj); err == nil {
		for _, forbidden := range []string{"access_token", "refresh_token", "client_secret"} {
			if _, exists := cfgObj[forbidden]; exists {
				return StudioBindingDTO{}, fmt.Errorf("%w: oauth secrets must not be stored in workspace bindings", ErrStudioBadRequest)
			}
		}
		for _, strField := range []string{"api_key", "google_account_id"} {
			if rawVal, exists := cfgObj[strField]; exists && rawVal != nil {
				if _, ok := rawVal.(string); !ok {
					return StudioBindingDTO{}, fmt.Errorf("%w: %s must be a string", ErrStudioBadRequest, strField)
				}
			}
		}
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	// Enforce single active workspace per external livestream source to prevent cross-tenant hijack
	// and preserve the max-1-WS/broadcaster invariant (#1).
	if enabled && role == "source" && (platform == "twitch" || platform == "youtube") {
		if conflictBind, fErr := b.store.FindWorkspaceByBinding(ctx, platform, externalID, "source"); fErr != nil {
			return StudioBindingDTO{}, fErr
		} else if conflictBind != nil && conflictBind.WorkspaceID != ws.WorkspaceID {
			otherWS, foundOther, oErr := b.store.GetWorkspace(ctx, conflictBind.WorkspaceID)
			if oErr != nil {
				return StudioBindingDTO{}, oErr
			}
			if foundOther && otherWS.OwnerAccountID != "" && otherWS.OwnerAccountID != actor.Subject {
				return StudioBindingDTO{}, ErrStudioForbidden
			}
			return StudioBindingDTO{}, fmt.Errorf("%w: %s source is already bound to another workspace", ErrStudioConflict, platform)
		}
	}

	existing, err := b.store.ListWorkspaceBindings(ctx, ws.WorkspaceID)
	if err != nil {
		return StudioBindingDTO{}, err
	}
	isUpdate := false
	for _, ex := range existing {
		if ex.Platform == platform && ex.ExternalID == externalID && ex.Role == role {
			isUpdate = true
			// Preserve an existing BYO api_key when omitted during an unrelated config update.
			if _, hasNewKey := cfgObj["api_key"]; !hasNewKey {
				var exObj map[string]any
				if json.Unmarshal([]byte(ex.ConfigJSON), &exObj) == nil {
					if oldKey, ok := exObj["api_key"]; ok {
						cfgObj["api_key"] = oldKey
						if merged, mErr := json.Marshal(cfgObj); mErr == nil {
							cfgJSON = string(merged)
						}
					}
				}
			}
			break
		}
	}
	if !isUpdate && len(existing) >= maxStudioBindingsPerWorkspace {
		return StudioBindingDTO{}, fmt.Errorf("%w: binding limit reached (%d)", ErrStudioConflict, maxStudioBindingsPerWorkspace)
	}

	saved, err := b.store.UpsertWorkspaceBinding(ctx, store.WorkspaceBinding{
		WorkspaceID: ws.WorkspaceID,
		Platform:    platform,
		ExternalID:  externalID,
		Role:        role,
		Enabled:     enabled,
		ConfigJSON:  cfgJSON,
		UpdatedAt:   b.nowFn().UTC(),
	})
	if err != nil {
		return StudioBindingDTO{}, err
	}
	b.reconcileWorkspaceSources(ctx, ws.WorkspaceID)
	return bindingToDTO(saved), nil
}

// StudioDeleteBinding removes a binding belonging to an owned workspace and reconciles live sources.
func (b *Bot) StudioDeleteBinding(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string, bindingID int64) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	deleted, err := b.store.DeleteWorkspaceBinding(ctx, ws.WorkspaceID, bindingID)
	if err != nil {
		return nil, err
	}
	if !deleted {
		return nil, ErrStudioNotFound
	}
	b.reconcileWorkspaceSources(ctx, ws.WorkspaceID)
	return map[string]any{"deleted": true, "binding_id": bindingID}, nil
}

// StudioListDict lists reading dictionary entries scoped to an owned workspace.
func (b *Bot) StudioListDict(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := b.store.ListWorkspaceDictEntries(ctx, ws.WorkspaceID)
	if err != nil {
		return nil, err
	}
	items := make([]StudioDictEntryDTO, 0, len(rows))
	for _, row := range rows {
		items = append(items, dictEntryToDTO(row))
	}
	return map[string]any{"entries": items}, nil
}

// StudioUpsertDict creates or updates a validated reading dictionary entry for an owned workspace.
func (b *Bot) StudioUpsertDict(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string, req StudioDictUpsertRequest) (StudioDictEntryDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return StudioDictEntryDTO{}, err
	}
	pattern := strings.TrimSpace(req.Pattern)
	if err := speech.ValidateDictPattern(pattern, req.IsRegex); err != nil {
		return StudioDictEntryDTO{}, fmt.Errorf("%w: %v", ErrStudioBadRequest, err)
	}
	replacement := strings.TrimSpace(req.Replacement)
	if utf8.RuneCountInString(replacement) > speech.MaxDictReplacementRunes {
		return StudioDictEntryDTO{}, fmt.Errorf("%w: replacement exceeds %d characters", ErrStudioBadRequest, speech.MaxDictReplacementRunes)
	}

	existing, err := b.store.ListWorkspaceDictEntries(ctx, ws.WorkspaceID)
	if err != nil {
		return StudioDictEntryDTO{}, err
	}
	isUpdate := false
	for _, ex := range existing {
		if ex.Pattern == pattern && ex.IsRegex == req.IsRegex {
			isUpdate = true
			break
		}
	}
	if !isUpdate && len(existing) >= speech.MaxDictEntriesPerGuild {
		return StudioDictEntryDTO{}, fmt.Errorf("%w: dictionary limit reached (%d)", ErrStudioConflict, speech.MaxDictEntriesPerGuild)
	}

	priority := 100
	if req.Priority != nil {
		if *req.Priority < -1000 || *req.Priority > 1000 {
			return StudioDictEntryDTO{}, fmt.Errorf("%w: priority must be between -1000 and 1000", ErrStudioBadRequest)
		}
		priority = *req.Priority
	}

	saved, err := b.store.UpsertWorkspaceDictEntry(ctx, store.WorkspaceDictEntry{
		WorkspaceID: ws.WorkspaceID,
		Pattern:     pattern,
		IsRegex:     req.IsRegex,
		Replacement: replacement,
		Priority:    priority,
		CreatedBy:   actor.Subject,
		UpdatedAt:   b.nowFn().UTC(),
	})
	if err != nil {
		return StudioDictEntryDTO{}, err
	}
	b.RefreshWorkspaceStreamSessions(ctx, ws.WorkspaceID, true)
	return dictEntryToDTO(saved), nil
}

// StudioDeleteDict deletes a dictionary entry from an owned workspace and invalidates live dict caches.
func (b *Bot) StudioDeleteDict(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string, entryID int64) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	deleted, err := b.store.DeleteWorkspaceDictEntry(ctx, ws.WorkspaceID, entryID)
	if err != nil {
		return nil, err
	}
	if !deleted {
		return nil, ErrStudioNotFound
	}
	b.RefreshWorkspaceStreamSessions(ctx, ws.WorkspaceID, true)
	return map[string]any{"deleted": true, "entry_id": entryID}, nil
}

// StudioWorkspaceStatus returns live OBS client counts and stream source connectivity (zero raw chat text).
func (b *Bot) StudioWorkspaceStatus(ctx context.Context, actor oidc.StudioActorClaims, workspaceID string) (StudioWorkspaceStatusDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return StudioWorkspaceStatusDTO{}, err
	}
	rows, err := b.store.ListStreamSessionsByWorkspace(ctx, ws.WorkspaceID)
	if err != nil {
		return StudioWorkspaceStatusDTO{}, err
	}
	sessStatuses := make([]StudioSessionStatusDTO, 0, len(rows))
	for _, ss := range rows {
		clients := 0
		if b.obsHub != nil {
			clients = b.obsHub.ClientCount(ss.SessionID)
		}
		var lastConn *time.Time
		if !ss.LastConnectedAt.IsZero() {
			t := ss.LastConnectedAt
			lastConn = &t
		}
		liveStatus := ss.Status
		if clients > 0 {
			liveStatus = store.StreamStatusActive
		}
		sessStatuses = append(sessStatuses, StudioSessionStatusDTO{
			SessionID:          ss.SessionID,
			Status:             liveStatus,
			OBSClients:         clients,
			HasAudibleLeader:   clients > 0,
			CaptionEnabled:     ss.CaptionEnabled,
			CreditBadgeEnabled: ss.CreditBadgeEnabled,
			LastConnectedAt:    lastConn,
		})
	}
	sources := b.workspaceSourceStatuses(ws.WorkspaceID)
	if sources == nil {
		sources = []streamsource.SourceStatus{}
	}
	return StudioWorkspaceStatusDTO{
		WorkspaceID: ws.WorkspaceID,
		Sessions:    sessStatuses,
		Sources:     sources,
	}, nil
}
