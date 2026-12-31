package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/obs"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/streamsource"
)

var (
	// ErrBanNotFound indicates no moderation ban matched the requested ID.
	ErrBanNotFound = errors.New("ban not found")
	// ErrBanBadRequest indicates invalid moderation ban parameters.
	ErrBanBadRequest = errors.New("invalid ban request")
)

const maxBanDurationSeconds = int64(10 * 365 * 24 * 3600)

// AdminBanItem is the wire representation of one pseudonymized moderation ban entry.
type AdminBanItem struct {
	ID         int64  `json:"id"`
	TargetType string `json:"target_type"`
	SubjectKey string `json:"subject_key"`
	Scope      string `json:"scope"`
	Reason     string `json:"reason,omitempty"`
	CreatedBy  string `json:"created_by,omitempty"`
	CreatedAt  string `json:"created_at"`
	ExpiresAt  string `json:"expires_at,omitempty"`
	Expired    bool   `json:"expired"`
}

// AdminBanListResponse is served by OIDC-protected GET /v1/admin/bans.
type AdminBanListResponse struct {
	Timestamp      string         `json:"timestamp"`
	TargetType     string         `json:"target_type"`
	IncludeExpired bool           `json:"include_expired"`
	Total          int            `json:"total"`
	Items          []AdminBanItem `json:"items"`
}

// AdminBanCreateRequest is the decoded JSON payload for POST /v1/admin/bans.
// Callers provide either a pseudonymous SubjectKey (e.g. "du_...") or a RawID
// (plus Platform "twitch"|"youtube" for stream_source/stream_viewer) which is
// hashed server-side immediately and never stored or echoed in plaintext.
type AdminBanCreateRequest struct {
	TargetType      string `json:"target_type"`
	SubjectKey      string `json:"subject_key,omitempty"`
	RawID           string `json:"raw_id,omitempty"`
	Platform        string `json:"platform,omitempty"`
	Scope           string `json:"scope,omitempty"`
	Reason          string `json:"reason,omitempty"`
	CreatedBy       string `json:"created_by,omitempty"`
	DurationSeconds *int64 `json:"duration_seconds,omitempty"`
	ExpiresAt       string `json:"expires_at,omitempty"`
}

// AdminBanCreateResponse is served by OIDC-protected POST /v1/admin/bans.
type AdminBanCreateResponse struct {
	Timestamp            string       `json:"timestamp"`
	Item                 AdminBanItem `json:"item"`
	DisconnectedSessions int          `json:"disconnected_sessions"`
}

// AdminBanDeleteResponse is served by OIDC-protected DELETE /v1/admin/bans/{id}.
type AdminBanDeleteResponse struct {
	Timestamp string `json:"timestamp"`
	Deleted   bool   `json:"deleted"`
	ID        int64  `json:"id"`
}

type banEntryLight struct {
	scope     string
	expiresAt int64 // 0 means permanent
}

type banSnapshot struct {
	loadedFromStore bool
	bySubject       map[string][]banEntryLight
}

func newEmptyBanSnapshot(loaded bool) *banSnapshot {
	return &banSnapshot{
		loadedFromStore: loaded,
		bySubject:       make(map[string][]banEntryLight),
	}
}

func banSubjectIndexKey(targetType, subjectKey string) string {
	return targetType + "|" + subjectKey
}

func (s *banSnapshot) match(targetType, subjectKey, requiredScope string, nowUnix int64) bool {
	if s == nil || len(s.bySubject) == 0 || subjectKey == "" {
		return false
	}
	entries := s.bySubject[banSubjectIndexKey(targetType, subjectKey)]
	for _, ent := range entries {
		if ent.expiresAt > 0 && ent.expiresAt <= nowUnix {
			continue
		}
		if requiredScope == "" || ent.scope == store.BanScopeAll || ent.scope == requiredScope {
			return true
		}
	}
	return false
}

func (b *Bot) loadModerationBans(ctx context.Context) {
	if b == nil {
		return
	}
	if b.store == nil {
		b.bansSnap.Store(newEmptyBanSnapshot(true))
		return
	}
	b.bansMu.Lock()
	defer b.bansMu.Unlock()

	now := b.nowFn().UTC()
	rows, err := b.store.ListActiveModerationBans(ctx, now)
	if err != nil {
		if b.logger != nil {
			b.logger.Warn("failed to load moderation bans from store", slog.Any("err", err))
		}
		b.bansRetryAfterUnix.Store(now.Add(5 * time.Second).Unix())
		if b.bansSnap.Load() == nil {
			b.bansSnap.Store(newEmptyBanSnapshot(false))
		}
		return
	}
	snap := newEmptyBanSnapshot(true)
	for _, row := range rows {
		var expUnix int64
		if row.ExpiresAt != nil && !row.ExpiresAt.IsZero() {
			expUnix = row.ExpiresAt.UTC().Unix()
		}
		k := banSubjectIndexKey(row.TargetType, row.SubjectHash)
		snap.bySubject[k] = append(snap.bySubject[k], banEntryLight{
			scope:     row.Scope,
			expiresAt: expUnix,
		})
	}
	b.bansRetryAfterUnix.Store(0)
	b.bansSnap.Store(snap)
}

func (b *Bot) currentBanSnapshot() *banSnapshot {
	if b == nil {
		return nil
	}
	snap := b.bansSnap.Load()
	if snap != nil && snap.loadedFromStore {
		return snap
	}
	if b.store == nil {
		if snap == nil {
			snap = newEmptyBanSnapshot(true)
			b.bansSnap.Store(snap)
		}
		return snap
	}
	if retryAfter := b.bansRetryAfterUnix.Load(); retryAfter > 0 && b.nowFn().UTC().Unix() < retryAfter {
		return snap
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	b.loadModerationBans(ctx)
	return b.bansSnap.Load()
}

func (b *Bot) isSubjectKeyBanned(targetType, subjectKey, requiredScope string) bool {
	if b == nil || subjectKey == "" {
		return false
	}
	snap := b.currentBanSnapshot()
	if snap == nil || len(snap.bySubject) == 0 {
		return false
	}
	return snap.match(targetType, subjectKey, requiredScope, b.nowFn().UTC().Unix())
}

func (b *Bot) isDiscordGuildBanned(guildID snowflake.ID, scope string) (bool, string) {
	if b == nil || guildID == 0 {
		return false, ""
	}
	snap := b.currentBanSnapshot()
	if snap == nil || len(snap.bySubject) == 0 {
		return false, ""
	}
	key := b.pseudonymizeDiscordGuildID(guildID)
	if snap.match(store.SubjectTypeDiscordGuild, key, scope, b.nowFn().UTC().Unix()) {
		return true, key
	}
	return false, key
}

func (b *Bot) isDiscordUserBanned(userID snowflake.ID, scope string) (bool, string) {
	if b == nil || userID == 0 {
		return false, ""
	}
	snap := b.currentBanSnapshot()
	if snap == nil || len(snap.bySubject) == 0 {
		return false, ""
	}
	key := b.pseudonymizeDiscordUserID(userID)
	if snap.match(store.SubjectTypeDiscordUser, key, scope, b.nowFn().UTC().Unix()) {
		return true, key
	}
	return false, key
}

// checkDiscordInteractionBan verifies whether either the guild or user is banned for scope.
// Records a lightweight ban_blocked security signal when matched.
func (b *Bot) checkDiscordInteractionBan(guildID *snowflake.ID, userID snowflake.ID, scope, surface string) bool {
	if b == nil {
		return false
	}
	if guildID != nil && *guildID != 0 {
		if banned, gKey := b.isDiscordGuildBanned(*guildID, scope); banned {
			b.security.RecordBanBlocked(store.SubjectTypeDiscordGuild, gKey, surface)
			return true
		}
	}
	if userID != 0 {
		if banned, uKey := b.isDiscordUserBanned(userID, scope); banned {
			b.security.RecordBanBlocked(store.SubjectTypeDiscordUser, uKey, surface)
			return true
		}
	}
	return false
}

func (b *Bot) isStreamAccountBanned(accountID string) (bool, string) {
	if b == nil || strings.TrimSpace(accountID) == "" {
		return false, ""
	}
	snap := b.currentBanSnapshot()
	if snap == nil || len(snap.bySubject) == 0 {
		return false, ""
	}
	key := b.pseudonymizeStreamAccount(accountID)
	if snap.match(store.SubjectTypeStreamAccount, key, store.BanScopeAll, b.nowFn().UTC().Unix()) {
		return true, key
	}
	return false, key
}

func (b *Bot) isStreamSourceBanned(platform, externalID string) (bool, string) {
	if b == nil || strings.TrimSpace(externalID) == "" {
		return false, ""
	}
	snap := b.currentBanSnapshot()
	if snap == nil || len(snap.bySubject) == 0 {
		return false, ""
	}
	key := b.pseudonymizeStreamSource(platform, externalID)
	if key != "" && snap.match(store.SubjectTypeStreamSource, key, store.BanScopeAll, b.nowFn().UTC().Unix()) {
		return true, key
	}
	return false, key
}

func (b *Bot) isStreamViewerBanned(platform, externalID string) (bool, string) {
	if b == nil || strings.TrimSpace(externalID) == "" {
		return false, ""
	}
	snap := b.currentBanSnapshot()
	if snap == nil || len(snap.bySubject) == 0 {
		return false, ""
	}
	key := b.pseudonymizeStreamViewer(platform, externalID)
	if key != "" && snap.match(store.SubjectTypeStreamViewer, key, store.BanScopeTTS, b.nowFn().UTC().Unix()) {
		return true, key
	}
	return false, key
}

func toAdminBanItem(ent store.ModerationBan, now time.Time) AdminBanItem {
	expiresAt := ""
	expired := false
	if ent.ExpiresAt != nil && !ent.ExpiresAt.IsZero() {
		expiresAt = ent.ExpiresAt.UTC().Format(time.RFC3339)
		expired = !ent.ExpiresAt.UTC().After(now)
	}
	return AdminBanItem{
		ID:         ent.ID,
		TargetType: ent.TargetType,
		SubjectKey: ent.SubjectHash,
		Scope:      ent.Scope,
		Reason:     ent.Reason,
		CreatedBy:  ent.CreatedBy,
		CreatedAt:  ent.CreatedAt.UTC().Format(time.RFC3339),
		ExpiresAt:  expiresAt,
		Expired:    expired,
	}
}

// AdminListBans returns pseudonymized moderation bans for the web admin console.
func (b *Bot) AdminListBans(ctx context.Context, targetType string, includeExpired bool) (AdminBanListResponse, error) {
	b.runRetentionPurgeIfDue(ctx)
	now := b.nowFn().UTC()
	filter := strings.ToLower(strings.TrimSpace(targetType))
	if filter == "" {
		filter = "all"
	} else if filter != "all" {
		norm, ok := store.NormalizeBanTargetType(filter)
		if !ok {
			return AdminBanListResponse{}, fmt.Errorf("%w: invalid target_type", ErrBanBadRequest)
		}
		filter = norm
	}

	if b.store == nil {
		return AdminBanListResponse{
			Timestamp:      now.Format(time.RFC3339),
			TargetType:     filter,
			IncludeExpired: includeExpired,
			Total:          0,
			Items:          make([]AdminBanItem, 0),
		}, nil
	}

	rows, err := b.store.ListModerationBans(ctx, filter, includeExpired, now)
	if err != nil {
		return AdminBanListResponse{}, err
	}
	items := make([]AdminBanItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, toAdminBanItem(row, now))
	}
	return AdminBanListResponse{
		Timestamp:      now.Format(time.RFC3339),
		TargetType:     filter,
		IncludeExpired: includeExpired,
		Total:          len(items),
		Items:          items,
	}, nil
}

// AdminCreateBan adds or updates a pseudonymized ban and immediately disconnects any matching active sessions.
func (b *Bot) AdminCreateBan(ctx context.Context, req AdminBanCreateRequest) (AdminBanCreateResponse, error) {
	if b.store == nil {
		return AdminBanCreateResponse{}, errors.New("store is not configured")
	}
	now := b.nowFn().UTC()
	targetType, ok := store.NormalizeBanTargetType(req.TargetType)
	if !ok {
		return AdminBanCreateResponse{}, fmt.Errorf("%w: target_type must be discord_guild, discord_user, stream_account, stream_source, or stream_viewer", ErrBanBadRequest)
	}
	scope, ok := store.NormalizeBanScope(targetType, req.Scope)
	if !ok {
		return AdminBanCreateResponse{}, fmt.Errorf("%w: invalid scope %q for %s", ErrBanBadRequest, req.Scope, targetType)
	}

	subjectKey, err := b.resolveBanSubjectKey(ctx, targetType, req)
	if err != nil {
		return AdminBanCreateResponse{}, err
	}

	var expiresAt *time.Time
	rawExp := strings.TrimSpace(req.ExpiresAt)
	if rawExp != "" && req.DurationSeconds != nil {
		return AdminBanCreateResponse{}, fmt.Errorf("%w: specify either expires_at or duration_seconds, not both", ErrBanBadRequest)
	}
	if rawExp != "" {
		parsed, pErr := time.Parse(time.RFC3339, rawExp)
		if pErr != nil {
			return AdminBanCreateResponse{}, fmt.Errorf("%w: expires_at must be RFC3339", ErrBanBadRequest)
		}
		utc := parsed.UTC()
		if !utc.After(now) {
			return AdminBanCreateResponse{}, fmt.Errorf("%w: expires_at must be in the future", ErrBanBadRequest)
		}
		if utc.Sub(now) > time.Duration(maxBanDurationSeconds)*time.Second {
			return AdminBanCreateResponse{}, fmt.Errorf("%w: expires_at exceeds maximum duration", ErrBanBadRequest)
		}
		expiresAt = &utc
	} else if req.DurationSeconds != nil {
		secs := *req.DurationSeconds
		if secs <= 0 {
			return AdminBanCreateResponse{}, fmt.Errorf("%w: duration_seconds must be positive", ErrBanBadRequest)
		}
		if secs > maxBanDurationSeconds {
			return AdminBanCreateResponse{}, fmt.Errorf("%w: duration_seconds exceeds maximum duration", ErrBanBadRequest)
		}
		utc := now.Add(time.Duration(secs) * time.Second)
		expiresAt = &utc
	}

	reason := strings.TrimSpace(req.Reason)
	if utf8.RuneCountInString(reason) > store.MaxBanReasonRunes {
		return AdminBanCreateResponse{}, fmt.Errorf("%w: reason exceeds %d characters", ErrBanBadRequest, store.MaxBanReasonRunes)
	}

	saved, err := b.store.UpsertModerationBan(ctx, store.ModerationBan{
		TargetType:  targetType,
		SubjectHash: subjectKey,
		Scope:       scope,
		Reason:      reason,
		CreatedBy:   strings.TrimSpace(req.CreatedBy),
		CreatedAt:   now,
		ExpiresAt:   expiresAt,
	})
	if err != nil {
		return AdminBanCreateResponse{}, err
	}

	// Post-commit snapshot reload & immediate teardown must not abort if the caller disconnects.
	postCtx, postCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer postCancel()
	b.loadModerationBans(postCtx)
	if saved.ExpiresAt != nil {
		b.scheduleNextRetentionPurge(saved.ExpiresAt.UTC().Unix())
	}
	disconnected := b.enforceNewBanImmediately(postCtx, saved)

	b.invalidateAdminCache("bans:")
	b.invalidateAdminCache("overview:")
	b.invalidateAdminCache("guilds:")
	b.invalidateAdminCache("feedback:")

	if b.logger != nil {
		b.logger.Info("applied moderation ban",
			slog.Int64("ban_id", saved.ID),
			slog.String("target_type", saved.TargetType),
			slog.String("subject_key", saved.SubjectHash),
			slog.String("scope", saved.Scope),
			slog.Int("disconnected_sessions", disconnected),
		)
	}

	return AdminBanCreateResponse{
		Timestamp:            now.Format(time.RFC3339),
		Item:                 toAdminBanItem(saved, now),
		DisconnectedSessions: disconnected,
	}, nil
}

func (b *Bot) resolveBanSubjectKey(ctx context.Context, targetType string, req AdminBanCreateRequest) (string, error) {
	subjectKey := strings.ToLower(strings.TrimSpace(req.SubjectKey))
	rawID := strings.TrimSpace(req.RawID)

	if subjectKey != "" && rawID != "" {
		return "", fmt.Errorf("%w: specify either subject_key or raw_id, not both", ErrBanBadRequest)
	}
	if subjectKey == "" && rawID == "" {
		return "", fmt.Errorf("%w: subject_key or raw_id is required", ErrBanBadRequest)
	}
	if subjectKey != "" {
		if !store.IsPseudonymousKey(targetType, subjectKey) {
			return "", fmt.Errorf("%w: subject_key does not match target_type %s", ErrBanBadRequest, targetType)
		}
		return subjectKey, nil
	}

	hasher := b.ensurePrivacyHasher(ctx)
	if hasher == nil {
		return "", errors.New("privacy hasher unavailable")
	}

	switch targetType {
	case store.SubjectTypeDiscordGuild, store.SubjectTypeDiscordUser:
		if _, err := snowflake.Parse(rawID); err != nil {
			return "", fmt.Errorf("%w: raw_id must be a valid Discord snowflake ID", ErrBanBadRequest)
		}
		return hasher.Hash(targetType, rawID), nil
	case store.SubjectTypeStreamAccount:
		clean, err := store.ValidateRawSubjectID(rawID)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrBanBadRequest, err)
		}
		return hasher.Hash(targetType, clean), nil
	case store.SubjectTypeStreamSource, store.SubjectTypeStreamViewer:
		canonical, err := store.NormalizeStreamSubject(req.Platform, rawID)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrBanBadRequest, err)
		}
		return hasher.Hash(targetType, canonical), nil
	default:
		return "", fmt.Errorf("%w: unsupported target_type", ErrBanBadRequest)
	}
}

func (b *Bot) enforceNewBanImmediately(ctx context.Context, ban store.ModerationBan) int {
	disconnected := 0
	switch ban.TargetType {
	case store.SubjectTypeDiscordGuild:
		if ban.Scope != store.BanScopeAll && ban.Scope != store.BanScopeTTS {
			return 0
		}
		for _, sess := range b.pipeline.ActiveSessions() {
			if b.pseudonymizeDiscordGuildID(sess.GuildID) != ban.SubjectHash {
				continue
			}
			leaveCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			if b.pipeline.Leave(leaveCtx, sess.GuildID) {
				disconnected++
			}
			cancel()
			if b.store != nil {
				delCtx, dCancel := context.WithTimeout(ctx, 2*time.Second)
				_ = b.store.DeleteActiveSession(delCtx, sess.GuildID.String())
				dCancel()
			}
		}

	case store.SubjectTypeStreamAccount:
		if b.store == nil {
			return 0
		}
		owners, err := b.store.ListAllWorkspaceOwners(ctx)
		if err != nil {
			if b.logger != nil {
				b.logger.Warn("failed to enumerate workspace owners for ban teardown", slog.Any("err", err))
			}
			return 0
		}
		for _, ref := range owners {
			if b.pseudonymizeStreamAccount(ref.OwnerAccountID) != ban.SubjectHash {
				continue
			}
			b.stopWorkspaceSources(ref.WorkspaceID)
			sessions, sErr := b.store.ListStreamSessionsByWorkspace(ctx, ref.WorkspaceID)
			if sErr != nil {
				continue
			}
			for _, ss := range sessions {
				if b.obsHub != nil {
					if b.obsHub.ClientCount(ss.SessionID) > 0 {
						disconnected++
					}
					// Use DisconnectSession (without 5-min token hash lockout) because banAwareOBSAuthenticator
					// already rejects reconnects immediately while banned and unbanning restores access at once.
					b.obsHub.DisconnectSession(ss.SessionID, obs.CloseCodeUnauthorized, "access restricted")
				}
				b.RemoveStreamSession(ctx, ss.SessionID)
			}
		}

	case store.SubjectTypeStreamSource:
		var toStop []streamsource.ChatSource
		b.streamSourceMu.Lock()
		for key, ms := range b.globalStreamSources {
			idx := strings.IndexByte(key, ':')
			if idx <= 0 {
				continue
			}
			if b.pseudonymizeStreamSource(key[:idx], key[idx+1:]) == ban.SubjectHash {
				for wsID := range ms.workspaces {
					b.sourceGen[wsID]++
				}
				delete(b.globalStreamSources, key)
				toStop = append(toStop, ms.source)
				disconnected++
			}
		}
		b.streamSourceMu.Unlock()
		for _, src := range toStop {
			src.Stop()
		}
	}
	return disconnected
}

// AdminDeleteBan permanently removes one moderation ban entry and reloads the lock-free ban snapshot.
func (b *Bot) AdminDeleteBan(ctx context.Context, id int64) (AdminBanDeleteResponse, error) {
	now := b.nowFn().UTC()
	if id <= 0 {
		return AdminBanDeleteResponse{}, ErrBanNotFound
	}
	if b.store == nil {
		return AdminBanDeleteResponse{}, ErrBanNotFound
	}
	deleted, err := b.store.DeleteModerationBan(ctx, id)
	if err != nil {
		return AdminBanDeleteResponse{}, err
	}
	if !deleted {
		return AdminBanDeleteResponse{}, ErrBanNotFound
	}
	postCtx, postCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer postCancel()
	b.loadModerationBans(postCtx)
	b.recomputeNextRetentionPurge(postCtx)
	b.invalidateAdminCache("bans:")
	b.invalidateAdminCache("overview:")
	b.invalidateAdminCache("guilds:")
	b.invalidateAdminCache("feedback:")

	return AdminBanDeleteResponse{
		Timestamp: now.Format(time.RFC3339),
		Deleted:   true,
		ID:        id,
	}, nil
}

type banAwareOBSAuthenticator struct {
	bot   *Bot
	store *store.Store
}

func (a banAwareOBSAuthenticator) GetStreamSessionByTokenHash(ctx context.Context, tokenHash string) (*store.StreamSession, error) {
	if a.store == nil {
		return nil, nil
	}
	ss, err := a.store.GetStreamSessionByTokenHash(ctx, tokenHash)
	if err != nil || ss == nil {
		return ss, err
	}
	if a.bot != nil && ss.WorkspaceID != "" {
		ws, found, wErr := a.store.GetWorkspace(ctx, ss.WorkspaceID)
		if wErr != nil {
			return nil, wErr
		}
		if !found {
			return nil, nil
		}
		if banned, key := a.bot.isStreamAccountBanned(ws.OwnerAccountID); banned {
			a.bot.security.RecordBanBlocked(store.SubjectTypeStreamAccount, key, "obs_ws_auth")
			return nil, nil
		}
	}
	return ss, nil
}
