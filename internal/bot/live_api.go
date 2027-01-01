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
	"unicode"
	"unicode/utf8"

	"github.com/liria24/voicett/internal/obs"
	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/streamsource"
)

const (
	maxLiveWorkspacesPerOwner   = 10
	maxLiveWorkspaceNameRunes   = 64
	maxLiveSessionsPerWorkspace = 4
	maxLiveBindingsPerWorkspace = 10
	maxLivePolicyJSONBytes      = 4096
	maxLiveRoleVoicesJSONBytes  = 4096
	maxLiveBindingConfigBytes   = 4096
)

var (
	// ErrLiveBadRequest maps Live input validation errors to HTTP 400.
	ErrLiveBadRequest = errors.New("live bad request")
	// ErrLiveForbidden maps ownership / cross-tenant / scope violations to HTTP 403.
	ErrLiveForbidden = errors.New("live forbidden")
	// ErrLiveBanned maps moderated / suspended stream accounts or channels to HTTP 403 account_suspended.
	ErrLiveBanned = errors.New("live account suspended")
	// ErrLiveNotFound maps missing Live resources to HTTP 404.
	ErrLiveNotFound = errors.New("live not found")
	// ErrLiveConflict maps Live resource caps or conflicts to HTTP 409.
	ErrLiveConflict = errors.New("live conflict")

	liveExternalIDRe       = regexp.MustCompile(`^[A-Za-z0-9_:@.-]{1,128}$`)
	liveYouTubeChannelIDRe = regexp.MustCompile(`^UC[A-Za-z0-9_-]{20,30}$`)
	liveYouTubeVideoIDRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	liveVoiceIDRe          = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// LiveWorkspaceDTO is the privacy-safe Live API projection of store.Workspace.
type LiveWorkspaceDTO struct {
	WorkspaceID     string    `json:"workspace_id"`
	Name            string    `json:"name"`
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

// LiveSessionDTO is the safe Live API projection of store.StreamSession.
// obs_token_hash is NEVER returned; OBSToken is populated ONLY once on creation or token rotation.
type LiveSessionDTO struct {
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

// LiveBindingDTO is the sanitized Live API projection of store.WorkspaceBinding.
// Secret fields (such as an optional BYO YouTube api_key) are stripped from ConfigJSON on read.
type LiveBindingDTO struct {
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

// LiveDictEntryDTO is the Live API projection of store.WorkspaceDictEntry.
type LiveDictEntryDTO struct {
	EntryID     int64     `json:"entry_id"`
	WorkspaceID string    `json:"workspace_id"`
	Pattern     string    `json:"pattern"`
	IsRegex     bool      `json:"is_regex"`
	Replacement string    `json:"replacement"`
	Priority    int       `json:"priority"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// LiveSessionStatusDTO reports live OBS connection metrics without raw chat text.
type LiveSessionStatusDTO struct {
	SessionID          string     `json:"session_id"`
	Status             string     `json:"status"`
	OBSClients         int        `json:"obs_clients"`
	HasAudibleLeader   bool       `json:"has_audible_leader"`
	CaptionEnabled     bool       `json:"caption_enabled"`
	CreditBadgeEnabled bool       `json:"credit_badge_enabled"`
	LastConnectedAt    *time.Time `json:"last_connected_at,omitempty"`
}

// LiveWorkspaceStatusDTO reports privacy-safe live session and stream source connectivity.
type LiveWorkspaceStatusDTO struct {
	WorkspaceID string                      `json:"workspace_id"`
	Sessions    []LiveSessionStatusDTO      `json:"sessions"`
	Sources     []streamsource.SourceStatus `json:"sources"`
}

// LiveWorkspaceCreateRequest configures a newly created livestream workspace.
type LiveWorkspaceCreateRequest struct {
	Name            string   `json:"name"`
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

// LiveWorkspaceUpdateRequest updates mutable workspace reading settings.
type LiveWorkspaceUpdateRequest struct {
	Name            *string  `json:"name"`
	DefaultProvider *string  `json:"default_provider"`
	DefaultVoiceID  *string  `json:"default_voice_id"`
	DefaultStyleID  *int     `json:"default_style_id"`
	SpeedScale      *float64 `json:"speed_scale"`
	VolumePercent   *int     `json:"volume_percent"`
	MaxChars        *int     `json:"max_chars"`
	Locale          *string  `json:"locale"`
	PolicyJSON      *string  `json:"policy_json"`
}

// LiveSessionCreateRequest configures a newly created OBS Browser Source stream session.
type LiveSessionCreateRequest struct {
	SpeakerMode        string `json:"speaker_mode"`
	RoleVoicesJSON     string `json:"role_voices_json"`
	CaptionEnabled     *bool  `json:"caption_enabled"`
	CreditBadgeEnabled *bool  `json:"credit_badge_enabled"`
}

// LiveSessionUpdateRequest updates mutable OBS overlay & speaker tiering flags.
type LiveSessionUpdateRequest struct {
	SpeakerMode        *string `json:"speaker_mode"`
	RoleVoicesJSON     *string `json:"role_voices_json"`
	CaptionEnabled     *bool   `json:"caption_enabled"`
	CreditBadgeEnabled *bool   `json:"credit_badge_enabled"`
}

// LiveBindingUpsertRequest connects or updates a platform binding on a workspace.
type LiveBindingUpsertRequest struct {
	Platform   string `json:"platform"`
	ExternalID string `json:"external_id"`
	Role       string `json:"role"`
	Enabled    *bool  `json:"enabled"`
	ConfigJSON string `json:"config_json"`
}

// LiveDictUpsertRequest creates or updates a workspace reading dictionary rule.
type LiveDictUpsertRequest struct {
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

func workspaceToDTO(ws store.Workspace) LiveWorkspaceDTO {
	return LiveWorkspaceDTO{
		WorkspaceID:     ws.WorkspaceID,
		Name:            ws.Name,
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

func sessionToDTO(ss store.StreamSession, plainToken string) LiveSessionDTO {
	var lastConn *time.Time
	if !ss.LastConnectedAt.IsZero() {
		t := ss.LastConnectedAt
		lastConn = &t
	}
	return LiveSessionDTO{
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

func bindingToDTO(b store.WorkspaceBinding) LiveBindingDTO {
	cleanCfg, hasAPIKey := sanitizeBindingConfigForRead(b.ConfigJSON)
	return LiveBindingDTO{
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

func dictEntryToDTO(e store.WorkspaceDictEntry) LiveDictEntryDTO {
	return LiveDictEntryDTO{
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
		return "", fmt.Errorf("%w: %s exceeds %d bytes", ErrLiveBadRequest, field, maxBytes)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return "", fmt.Errorf("%w: %s must be a JSON object", ErrLiveBadRequest, field)
	}
	norm, err := json.Marshal(obj)
	if err != nil {
		return "", fmt.Errorf("%w: invalid %s", ErrLiveBadRequest, field)
	}
	return string(norm), nil
}

func validateWorkspaceProvider(provider string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(provider))
	switch p {
	case speech.ProviderVoicevox, speech.ProviderChibi, speech.ProviderOpenJTalk:
		return p, nil
	default:
		return "", fmt.Errorf("%w: unsupported default_provider", ErrLiveBadRequest)
	}
}

func validateWorkspaceLocale(locale string) (string, error) {
	l := strings.ToLower(strings.TrimSpace(locale))
	switch l {
	case "ja", "en":
		return l, nil
	default:
		return "", fmt.Errorf("%w: locale must be ja or en", ErrLiveBadRequest)
	}
}

func validateWorkspaceName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if utf8.RuneCountInString(trimmed) > maxLiveWorkspaceNameRunes {
		return "", fmt.Errorf("%w: name exceeds %d characters", ErrLiveBadRequest, maxLiveWorkspaceNameRunes)
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: name must not contain control characters", ErrLiveBadRequest)
		}
	}
	return trimmed, nil
}

func validateWorkspaceSettings(ws *store.Workspace) error {
	n, err := validateWorkspaceName(ws.Name)
	if err != nil {
		return err
	}
	ws.Name = n

	p, err := validateWorkspaceProvider(ws.DefaultProvider)
	if err != nil {
		return err
	}
	ws.DefaultProvider = p

	ws.DefaultVoiceID = strings.TrimSpace(ws.DefaultVoiceID)
	if ws.DefaultVoiceID != "" && !liveVoiceIDRe.MatchString(ws.DefaultVoiceID) {
		return fmt.Errorf("%w: invalid default_voice_id", ErrLiveBadRequest)
	}
	if ws.DefaultStyleID < 0 || ws.DefaultStyleID > 100000 {
		return fmt.Errorf("%w: default_style_id out of range", ErrLiveBadRequest)
	}
	if ws.SpeedScale < 0.5 || ws.SpeedScale > 2.0 {
		return fmt.Errorf("%w: speed_scale must be between 0.5 and 2.0", ErrLiveBadRequest)
	}
	if ws.VolumePercent < 10 || ws.VolumePercent > 200 {
		return fmt.Errorf("%w: volume_percent must be between 10 and 200", ErrLiveBadRequest)
	}
	if ws.MaxChars < 10 || ws.MaxChars > 200 {
		return fmt.Errorf("%w: max_chars must be between 10 and 200", ErrLiveBadRequest)
	}
	l, err := validateWorkspaceLocale(ws.Locale)
	if err != nil {
		return err
	}
	ws.Locale = l

	pol, err := validateJSONObject(ws.PolicyJSON, maxLivePolicyJSONBytes, "policy_json")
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
		return "", fmt.Errorf("%w: speaker_mode must be fixed or role_tiered", ErrLiveBadRequest)
	}
}

func (b *Bot) loadOwnedWorkspace(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string) (store.Workspace, error) {
	return b.loadOwnedWorkspaceWithPolicy(ctx, actor, workspaceID, false)
}

func (b *Bot) loadOwnedWorkspaceWithPolicy(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string, allowSuspended bool) (store.Workspace, error) {
	if b == nil || b.store == nil {
		return store.Workspace{}, errors.New("store is not configured")
	}
	sub := strings.TrimSpace(actor.Subject)
	wsID := strings.TrimSpace(workspaceID)
	if sub == "" || wsID == "" || strings.HasPrefix(wsID, store.DiscordWorkspacePrefix) {
		return store.Workspace{}, ErrLiveForbidden
	}
	if !allowSuspended {
		if banned, key := b.isStreamAccountBanned(sub); banned {
			b.security.RecordBanBlocked(store.SubjectTypeStreamAccount, key, "live_api")
			return store.Workspace{}, ErrLiveBanned
		}
	}
	if actor.WorkspaceID != "" && actor.WorkspaceID != wsID {
		return store.Workspace{}, ErrLiveForbidden
	}
	ws, found, err := b.store.GetWorkspace(ctx, wsID)
	if err != nil {
		return store.Workspace{}, err
	}
	if !found {
		return store.Workspace{}, ErrLiveNotFound
	}
	if ws.OwnerAccountID == "" || ws.OwnerAccountID != sub {
		return store.Workspace{}, ErrLiveForbidden
	}
	return ws, nil
}

// LiveListWorkspaces returns all livestream workspaces owned by the verified actor.
func (b *Bot) LiveListWorkspaces(ctx context.Context, actor oidc.LiveActorClaims) (map[string]any, error) {
	if b == nil || b.store == nil {
		return nil, errors.New("store is not configured")
	}
	sub := strings.TrimSpace(actor.Subject)
	if sub == "" {
		return nil, ErrLiveForbidden
	}
	if banned, key := b.isStreamAccountBanned(sub); banned {
		b.security.RecordBanBlocked(store.SubjectTypeStreamAccount, key, "live_list")
		return nil, ErrLiveBanned
	}
	rows, err := b.store.ListWorkspacesByOwner(ctx, sub)
	if err != nil {
		return nil, err
	}
	items := make([]LiveWorkspaceDTO, 0, len(rows))
	for _, ws := range rows {
		if actor.WorkspaceID != "" && ws.WorkspaceID != actor.WorkspaceID {
			continue
		}
		items = append(items, workspaceToDTO(ws))
	}
	return map[string]any{"workspaces": items}, nil
}

func mapStoreWorkspaceErr(err error, quotaMsg string) error {
	switch {
	case errors.Is(err, store.ErrWorkspaceNotFound):
		return ErrLiveNotFound
	case errors.Is(err, store.ErrWorkspaceForbidden):
		return ErrLiveForbidden
	case errors.Is(err, store.ErrWorkspaceConflict):
		return fmt.Errorf("%w: source is already bound to another workspace", ErrLiveConflict)
	case errors.Is(err, store.ErrWorkspaceQuotaExceeded):
		return fmt.Errorf("%w: %s", ErrLiveConflict, quotaMsg)
	default:
		return err
	}
}

// LiveCreateWorkspace creates a new livestream workspace owned by actor.Subject.
func (b *Bot) LiveCreateWorkspace(ctx context.Context, actor oidc.LiveActorClaims, req LiveWorkspaceCreateRequest) (LiveWorkspaceDTO, error) {
	if b == nil || b.store == nil {
		return LiveWorkspaceDTO{}, errors.New("store is not configured")
	}
	sub := strings.TrimSpace(actor.Subject)
	if sub == "" || actor.WorkspaceID != "" {
		return LiveWorkspaceDTO{}, ErrLiveForbidden
	}
	if banned, key := b.isStreamAccountBanned(sub); banned {
		b.security.RecordBanBlocked(store.SubjectTypeStreamAccount, key, "live_create")
		return LiveWorkspaceDTO{}, ErrLiveBanned
	}

	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = store.WorkspaceKindStreamChannel
	}
	if kind != store.WorkspaceKindStreamChannel && kind != store.WorkspaceKindHybrid {
		return LiveWorkspaceDTO{}, fmt.Errorf("%w: kind must be stream_channel or hybrid", ErrLiveBadRequest)
	}

	wsID, err := randomPrefixedID("ws_")
	if err != nil {
		return LiveWorkspaceDTO{}, err
	}
	ws := store.Workspace{
		WorkspaceID:     wsID,
		Name:            req.Name,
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
		return LiveWorkspaceDTO{}, err
	}
	if err := b.store.CreateWorkspaceAtomic(ctx, ws, maxLiveWorkspacesPerOwner); err != nil {
		return LiveWorkspaceDTO{}, mapStoreWorkspaceErr(err, fmt.Sprintf("workspace limit reached (%d)", maxLiveWorkspacesPerOwner))
	}
	return workspaceToDTO(ws), nil
}

// LiveGetWorkspace loads a single owned workspace.
func (b *Bot) LiveGetWorkspace(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string) (LiveWorkspaceDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return LiveWorkspaceDTO{}, err
	}
	return workspaceToDTO(ws), nil
}

// LiveUpdateWorkspace mutates voice/speed/volume/policy settings on an owned workspace.
func (b *Bot) LiveUpdateWorkspace(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string, req LiveWorkspaceUpdateRequest) (LiveWorkspaceDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return LiveWorkspaceDTO{}, err
	}
	if req.Name != nil {
		ws.Name = *req.Name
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
		return LiveWorkspaceDTO{}, err
	}
	if err := b.store.UpdateWorkspaceAtomic(ctx, actor.Subject, ws); err != nil {
		return LiveWorkspaceDTO{}, mapStoreWorkspaceErr(err, "")
	}
	b.RefreshWorkspaceStreamSessions(ctx, ws.WorkspaceID, false)
	return workspaceToDTO(ws), nil
}

// LiveDeleteWorkspace removes an owned workspace from SQLite FIRST (#7) and then tears down all active OBS sessions and chat sources.
// Authenticated owners are always allowed to self-delete their own workspace even while suspended (Terms/Privacy opt-out guarantee).
func (b *Bot) LiveDeleteWorkspace(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspaceWithPolicy(ctx, actor, workspaceID, true)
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
		return nil, ErrLiveNotFound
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

// LiveListSessions lists all OBS stream sessions configured for an owned workspace.
func (b *Bot) LiveListSessions(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := b.store.ListStreamSessionsByWorkspace(ctx, ws.WorkspaceID)
	if err != nil {
		return nil, err
	}
	items := make([]LiveSessionDTO, 0, len(rows))
	for _, ss := range rows {
		items = append(items, sessionToDTO(ss, ""))
	}
	return map[string]any{"sessions": items}, nil
}

// LiveCreateSession creates a stream session, hashes a fresh 256-bit CSPRNG OBS token, and returns plaintext once.
func (b *Bot) LiveCreateSession(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string, req LiveSessionCreateRequest) (LiveSessionDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return LiveSessionDTO{}, err
	}

	mode, err := validateSpeakerMode(req.SpeakerMode)
	if err != nil {
		return LiveSessionDTO{}, err
	}
	roleVoices, err := validateJSONObject(req.RoleVoicesJSON, maxLiveRoleVoicesJSONBytes, "role_voices_json")
	if err != nil {
		return LiveSessionDTO{}, err
	}
	sid, err := randomPrefixedID("sess_")
	if err != nil {
		return LiveSessionDTO{}, err
	}
	rawToken, err := obs.GenerateOBSToken()
	if err != nil {
		return LiveSessionDTO{}, err
	}

	creditBadge := false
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
	if err := b.store.CreateStreamSessionAtomic(ctx, actor.Subject, ss, maxLiveSessionsPerWorkspace); err != nil {
		return LiveSessionDTO{}, mapStoreWorkspaceErr(err, fmt.Sprintf("session limit reached (%d)", maxLiveSessionsPerWorkspace))
	}
	return sessionToDTO(ss, rawToken), nil
}

// LiveUpdateSession updates caption, credit badge, and speaker tiering via targeted SQL UPDATE so
// concurrent OBS token rotations can never be clobbered or resurrected (#2).
func (b *Bot) LiveUpdateSession(ctx context.Context, actor oidc.LiveActorClaims, workspaceID, sessionID string, req LiveSessionUpdateRequest) (LiveSessionDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return LiveSessionDTO{}, err
	}
	sid := strings.TrimSpace(sessionID)
	ss, err := b.store.GetStreamSession(ctx, sid)
	if err != nil {
		return LiveSessionDTO{}, err
	}
	if ss == nil || ss.WorkspaceID != ws.WorkspaceID {
		return LiveSessionDTO{}, ErrLiveNotFound
	}
	if req.SpeakerMode != nil {
		mode, mErr := validateSpeakerMode(*req.SpeakerMode)
		if mErr != nil {
			return LiveSessionDTO{}, mErr
		}
		ss.SpeakerMode = mode
	}
	if req.RoleVoicesJSON != nil {
		rv, rvErr := validateJSONObject(*req.RoleVoicesJSON, maxLiveRoleVoicesJSONBytes, "role_voices_json")
		if rvErr != nil {
			return LiveSessionDTO{}, rvErr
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
		return LiveSessionDTO{}, err
	}
	if !updated {
		return LiveSessionDTO{}, ErrLiveNotFound
	}
	b.RefreshWorkspaceStreamSessions(ctx, ws.WorkspaceID, false)
	return sessionToDTO(*ss, ""), nil
}

// LiveDeleteSession deletes a stream session from SQLite FIRST (#7), revokes its token hash,
// and closes any active OBS connections for it.
func (b *Bot) LiveDeleteSession(ctx context.Context, actor oidc.LiveActorClaims, workspaceID, sessionID string) (map[string]any, error) {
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
		return nil, ErrLiveNotFound
	}
	deleted, err := b.store.DeleteStreamSession(ctx, ws.WorkspaceID, sid)
	if err != nil {
		return nil, err
	}
	if !deleted {
		return nil, ErrLiveNotFound
	}
	if b.obsHub != nil {
		b.obsHub.RevokeTokenHashAndDisconnect(sid, ss.OBSTokenHash, obs.CloseCodeSessionClosed, "session deleted")
	}
	b.RemoveStreamSession(ctx, sid)
	return map[string]any{"deleted": true, "session_id": sid}, nil
}

// LiveRotateSessionToken atomically rotates obs_token_hash via targeted SQL UPDATE (#2),
// revokes the prior hash against pre-auth TOCTOU races (#7), disconnects active OBS tabs,
// and returns the newly generated plaintext OBS token once.
func (b *Bot) LiveRotateSessionToken(ctx context.Context, actor oidc.LiveActorClaims, workspaceID, sessionID string) (LiveSessionDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return LiveSessionDTO{}, err
	}
	sid := strings.TrimSpace(sessionID)
	ss, err := b.store.GetStreamSession(ctx, sid)
	if err != nil {
		return LiveSessionDTO{}, err
	}
	if ss == nil || ss.WorkspaceID != ws.WorkspaceID {
		return LiveSessionDTO{}, ErrLiveNotFound
	}
	oldHash := ss.OBSTokenHash
	newToken, err := obs.GenerateOBSToken()
	if err != nil {
		return LiveSessionDTO{}, err
	}
	newHash := obs.HashOBSToken(newToken)
	now := b.nowFn().UTC()
	updated, err := b.store.UpdateStreamSessionTokenHash(ctx, ws.WorkspaceID, sid, newHash, now)
	if err != nil {
		return LiveSessionDTO{}, err
	}
	if !updated {
		return LiveSessionDTO{}, ErrLiveNotFound
	}
	ss.OBSTokenHash = newHash
	ss.UpdatedAt = now
	if b.obsHub != nil {
		b.obsHub.RevokeTokenHashAndDisconnect(sid, oldHash, obs.CloseCodeUnauthorized, "token rotated")
	}
	return sessionToDTO(*ss, newToken), nil
}

// LiveListBindings lists all bindings for an owned workspace with secret config fields stripped.
func (b *Bot) LiveListBindings(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := b.store.ListWorkspaceBindings(ctx, ws.WorkspaceID)
	if err != nil {
		return nil, err
	}
	items := make([]LiveBindingDTO, 0, len(rows))
	for _, row := range rows {
		items = append(items, bindingToDTO(row))
	}
	return map[string]any{"bindings": items}, nil
}

// LiveUpsertBinding saves or updates a Twitch/YouTube/Discord binding on an owned workspace.
func (b *Bot) LiveUpsertBinding(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string, req LiveBindingUpsertRequest) (LiveBindingDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return LiveBindingDTO{}, err
	}
	platform := strings.ToLower(strings.TrimSpace(req.Platform))
	switch platform {
	case "twitch", "youtube", "discord":
	default:
		return LiveBindingDTO{}, fmt.Errorf("%w: platform must be twitch, youtube, or discord", ErrLiveBadRequest)
	}
	role := strings.ToLower(strings.TrimSpace(req.Role))
	if role == "" {
		role = "source"
	}
	switch role {
	case "source", "control", "sink":
	default:
		return LiveBindingDTO{}, fmt.Errorf("%w: role must be source, control, or sink", ErrLiveBadRequest)
	}
	externalID := strings.TrimSpace(req.ExternalID)
	if !liveExternalIDRe.MatchString(externalID) {
		return LiveBindingDTO{}, fmt.Errorf("%w: invalid external_id", ErrLiveBadRequest)
	}
	if platform == "youtube" && role == "source" && !liveYouTubeChannelIDRe.MatchString(externalID) && !liveYouTubeVideoIDRe.MatchString(externalID) {
		return LiveBindingDTO{}, fmt.Errorf("%w: youtube source external_id must be a UC channel ID or 11-char video ID", ErrLiveBadRequest)
	}
	if role == "source" && (platform == "twitch" || platform == "youtube") {
		if banned, key := b.isStreamSourceBanned(platform, externalID); banned {
			b.security.RecordBanBlocked(store.SubjectTypeStreamSource, key, "live_binding")
			return LiveBindingDTO{}, ErrLiveBanned
		}
	}
	cfgJSON, err := validateJSONObject(req.ConfigJSON, maxLiveBindingConfigBytes, "config_json")
	if err != nil {
		return LiveBindingDTO{}, err
	}
	// Reject accidental persistence of OAuth access/refresh tokens in Railway SQLite (H5 SoT separation)
	// and ensure optional YouTube config fields have string types.
	var cfgObj map[string]any
	if err := json.Unmarshal([]byte(cfgJSON), &cfgObj); err == nil {
		for _, forbidden := range []string{"access_token", "refresh_token", "client_secret"} {
			if _, exists := cfgObj[forbidden]; exists {
				return LiveBindingDTO{}, fmt.Errorf("%w: oauth secrets must not be stored in workspace bindings", ErrLiveBadRequest)
			}
		}
		for _, strField := range []string{"api_key", "google_account_id"} {
			if rawVal, exists := cfgObj[strField]; exists && rawVal != nil {
				if _, ok := rawVal.(string); !ok {
					return LiveBindingDTO{}, fmt.Errorf("%w: %s must be a string", ErrLiveBadRequest, strField)
				}
			}
		}
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	mergeConfig := func(existingConfigJSON string) (string, error) {
		// Preserve an existing BYO api_key when omitted during an unrelated config update.
		if cfgObj != nil {
			if _, hasNewKey := cfgObj["api_key"]; !hasNewKey {
				var exObj map[string]any
				if json.Unmarshal([]byte(existingConfigJSON), &exObj) == nil {
					if oldKey, ok := exObj["api_key"]; ok {
						mergedObj := make(map[string]any, len(cfgObj)+1)
						for k, v := range cfgObj {
							mergedObj[k] = v
						}
						mergedObj["api_key"] = oldKey
						if merged, mErr := json.Marshal(mergedObj); mErr == nil {
							return string(merged), nil
						}
					}
				}
			}
		}
		return cfgJSON, nil
	}

	saved, err := b.store.UpsertWorkspaceBindingAtomic(ctx, actor.Subject, store.WorkspaceBinding{
		WorkspaceID: ws.WorkspaceID,
		Platform:    platform,
		ExternalID:  externalID,
		Role:        role,
		Enabled:     enabled,
		ConfigJSON:  cfgJSON,
		UpdatedAt:   b.nowFn().UTC(),
	}, maxLiveBindingsPerWorkspace, mergeConfig)
	if err != nil {
		if errors.Is(err, store.ErrWorkspaceConflict) {
			return LiveBindingDTO{}, fmt.Errorf("%w: %s source is already bound to another workspace", ErrLiveConflict, platform)
		}
		return LiveBindingDTO{}, mapStoreWorkspaceErr(err, fmt.Sprintf("binding limit reached (%d)", maxLiveBindingsPerWorkspace))
	}
	b.reconcileWorkspaceSources(ctx, ws.WorkspaceID)
	return bindingToDTO(saved), nil
}

// LiveDeleteBinding removes a binding belonging to an owned workspace and reconciles live sources.
func (b *Bot) LiveDeleteBinding(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string, bindingID int64) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	deleted, err := b.store.DeleteWorkspaceBinding(ctx, ws.WorkspaceID, bindingID)
	if err != nil {
		return nil, err
	}
	if !deleted {
		return nil, ErrLiveNotFound
	}
	b.reconcileWorkspaceSources(ctx, ws.WorkspaceID)
	return map[string]any{"deleted": true, "binding_id": bindingID}, nil
}

// LiveListDict lists reading dictionary entries scoped to an owned workspace.
func (b *Bot) LiveListDict(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := b.store.ListWorkspaceDictEntries(ctx, ws.WorkspaceID)
	if err != nil {
		return nil, err
	}
	items := make([]LiveDictEntryDTO, 0, len(rows))
	for _, row := range rows {
		items = append(items, dictEntryToDTO(row))
	}
	return map[string]any{"entries": items}, nil
}

// LiveUpsertDict creates or updates a validated reading dictionary entry for an owned workspace.
func (b *Bot) LiveUpsertDict(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string, req LiveDictUpsertRequest) (LiveDictEntryDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return LiveDictEntryDTO{}, err
	}
	pattern := strings.TrimSpace(req.Pattern)
	if err := speech.ValidateDictPattern(pattern, req.IsRegex); err != nil {
		return LiveDictEntryDTO{}, fmt.Errorf("%w: %v", ErrLiveBadRequest, err)
	}
	replacement := strings.TrimSpace(req.Replacement)
	if utf8.RuneCountInString(replacement) > speech.MaxDictReplacementRunes {
		return LiveDictEntryDTO{}, fmt.Errorf("%w: replacement exceeds %d characters", ErrLiveBadRequest, speech.MaxDictReplacementRunes)
	}

	priority := 100
	if req.Priority != nil {
		if *req.Priority < -1000 || *req.Priority > 1000 {
			return LiveDictEntryDTO{}, fmt.Errorf("%w: priority must be between -1000 and 1000", ErrLiveBadRequest)
		}
		priority = *req.Priority
	}

	saved, err := b.store.UpsertWorkspaceDictEntryAtomic(ctx, actor.Subject, store.WorkspaceDictEntry{
		WorkspaceID: ws.WorkspaceID,
		Pattern:     pattern,
		IsRegex:     req.IsRegex,
		Replacement: replacement,
		Priority:    priority,
		CreatedBy:   actor.Subject,
		UpdatedAt:   b.nowFn().UTC(),
	}, speech.MaxDictEntriesPerGuild)
	if err != nil {
		return LiveDictEntryDTO{}, mapStoreWorkspaceErr(err, fmt.Sprintf("dictionary limit reached (%d)", speech.MaxDictEntriesPerGuild))
	}
	b.RefreshWorkspaceStreamSessions(ctx, ws.WorkspaceID, true)
	return dictEntryToDTO(saved), nil
}

// LiveDeleteDict deletes a dictionary entry from an owned workspace and invalidates live dict caches.
func (b *Bot) LiveDeleteDict(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string, entryID int64) (map[string]any, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return nil, err
	}
	deleted, err := b.store.DeleteWorkspaceDictEntry(ctx, ws.WorkspaceID, entryID)
	if err != nil {
		return nil, err
	}
	if !deleted {
		return nil, ErrLiveNotFound
	}
	b.RefreshWorkspaceStreamSessions(ctx, ws.WorkspaceID, true)
	return map[string]any{"deleted": true, "entry_id": entryID}, nil
}

// LiveWorkspaceStatus returns live OBS client counts and stream source connectivity (zero raw chat text).
func (b *Bot) LiveWorkspaceStatus(ctx context.Context, actor oidc.LiveActorClaims, workspaceID string) (LiveWorkspaceStatusDTO, error) {
	ws, err := b.loadOwnedWorkspace(ctx, actor, workspaceID)
	if err != nil {
		return LiveWorkspaceStatusDTO{}, err
	}
	rows, err := b.store.ListStreamSessionsByWorkspace(ctx, ws.WorkspaceID)
	if err != nil {
		return LiveWorkspaceStatusDTO{}, err
	}
	sessStatuses := make([]LiveSessionStatusDTO, 0, len(rows))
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
		sessStatuses = append(sessStatuses, LiveSessionStatusDTO{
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
	return LiveWorkspaceStatusDTO{
		WorkspaceID: ws.WorkspaceID,
		Sessions:    sessStatuses,
		Sources:     sources,
	}, nil
}
