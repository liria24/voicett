package store

import (
	"context"
	"time"
)

// AudioCacheStore abstracts audio_cache.db Opus blob caching operations.
type AudioCacheStore interface {
	GetAudioCache(ctx context.Context, cacheKey string, now time.Time) (*AudioCacheEntry, error)
	PutAudioCache(ctx context.Context, entry AudioCacheEntry, maxBytes int64) error
}

// AudioCacheBatchStore is an optional extension implemented by *Store for amortizing
// burst audio_cache.db writes and eviction checks inside a single SQLite IMMEDIATE transaction.
type AudioCacheBatchStore interface {
	PutAudioCacheBatch(ctx context.Context, entries []AudioCacheEntry, maxBytes int64) error
}

// AudioCacheKeyHintStore is an optional extension implemented by *Store providing zero-I/O O(1)
// in-memory L1 membership hints for prosody-safe sentence-terminal splitting (H6) and L1 eviction
// counters for future L2 re-evaluation telemetry (C8).
type AudioCacheKeyHintStore interface {
	HasKnownCacheKey(cacheKey string) bool
	AudioCacheEvictions() int64
}

// ConfigStore abstracts voicett.db guild settings, user preferences, dictionary,
// speaker catalog, and active session persistence.
type ConfigStore interface {
	GetGuildSettings(ctx context.Context, guildID string) (GuildSettings, error)
	UpsertGuildSettings(ctx context.Context, st GuildSettings) error
	GetUserPref(ctx context.Context, guildID, userID string) (*UserPref, error)
	ResolveUserPref(ctx context.Context, guildID, userID string) (*UserPref, error)
	UpsertUserPref(ctx context.Context, pref UserPref) error
	InsertUserPrefIfAbsent(ctx context.Context, pref UserPref) (bool, error)
	ListGuildUserPrefs(ctx context.Context, guildID string) ([]UserPref, error)
	DeleteUserPref(ctx context.Context, guildID, userID string) (bool, error)
	DeleteAllUserPrefs(ctx context.Context, guildID, userID string) (int64, error)
	ListDictEntries(ctx context.Context, guildID string) ([]DictEntry, error)
	UpsertDictEntry(ctx context.Context, entry DictEntry) (DictEntry, error)
	DeleteDictEntry(ctx context.Context, guildID string, entryID int64) (bool, error)
	ListSpeakerCatalog(ctx context.Context) ([]SpeakerCatalogEntry, error)
	ReplaceSpeakerCatalog(ctx context.Context, entries []SpeakerCatalogEntry, now time.Time) error
	ReplaceSpeakerCatalogWithMeta(ctx context.Context, entries []SpeakerCatalogEntry, meta CatalogMeta) error
	SaveActiveSessions(ctx context.Context, sessions []ActiveSession) error
	DeleteActiveSession(ctx context.Context, guildID string) error
	PopActiveSession(ctx context.Context, guildID string) (*ActiveSession, error)
	ListActiveSessions(ctx context.Context) ([]ActiveSession, error)
	GetCatalogMeta(ctx context.Context) (*CatalogMeta, error)
	UpsertCatalogMeta(ctx context.Context, meta CatalogMeta) error
}

// TelemetryStore abstracts voicett.db telemetry rollup persistence.
type TelemetryStore interface {
	InsertTelemetryRollup(ctx context.Context, rows []TelemetryRollupRow) error
	QueryTelemetryRollup(ctx context.Context, since time.Time) ([]TelemetryRollupRow, error)
	PruneTelemetryRollup(ctx context.Context, cutoff time.Time) (int64, error)
	UpsertGuildUsageDaily(ctx context.Context, rows []GuildUsageDailyRow) error
	QueryGuildUsageSince(ctx context.Context, sinceDayUTC string) ([]GuildUsageAggregate, error)
	QueryDailyActivitySince(ctx context.Context, sinceDayUTC string) ([]DailyActivityRow, error)
	PruneGuildUsageDaily(ctx context.Context, cutoffDayUTC string) (int64, error)
	InsertPrewarmTelemetryRollup(ctx context.Context, rows []PrewarmTelemetryRollupRow) error
	QueryPrewarmTelemetryRollup(ctx context.Context, since time.Time) ([]PrewarmTelemetryRollupRow, error)
	PrunePrewarmTelemetryRollup(ctx context.Context, cutoff time.Time) (int64, error)
}

// SpeakerActivityStore abstracts voicett.db privacy-safe speaker usage score persistence.
type SpeakerActivityStore interface {
	ListGuildUserTTSActivity(ctx context.Context, guildID string, limit int) ([]UserTTSActivity, error)
	UpsertUserTTSActivity(ctx context.Context, rows []UserTTSActivity) error
	DeleteGuildUserTTSActivity(ctx context.Context, guildID string) error
	PruneUserTTSActivity(ctx context.Context, cutoff time.Time) (int64, error)
}

// WorkspaceStore abstracts multi-platform workspace, binding, stream session, actor voice preference,
// stream dictionary, and YouTube PT daily quota ledger operations (with transparent Dual-Read for Discord guilds).
type WorkspaceStore interface {
	GetWorkspace(ctx context.Context, workspaceID string) (Workspace, bool, error)
	UpsertWorkspace(ctx context.Context, ws Workspace) error
	CreateWorkspaceAtomic(ctx context.Context, ws Workspace, maxPerOwner int) error
	UpdateWorkspaceAtomic(ctx context.Context, ownerAccountID string, ws Workspace) error
	ListWorkspacesByOwner(ctx context.Context, ownerAccountID string) ([]Workspace, error)
	DeleteWorkspace(ctx context.Context, workspaceID string) (bool, error)
	UpsertWorkspaceBinding(ctx context.Context, b WorkspaceBinding) (WorkspaceBinding, error)
	UpsertWorkspaceBindingAtomic(ctx context.Context, ownerAccountID string, b WorkspaceBinding, maxPerWorkspace int, mergeConfig func(existingConfigJSON string) (string, error)) (WorkspaceBinding, error)
	ListWorkspaceBindings(ctx context.Context, workspaceID string) ([]WorkspaceBinding, error)
	DeleteWorkspaceBinding(ctx context.Context, workspaceID string, bindingID int64) (bool, error)
	FindWorkspaceByBinding(ctx context.Context, platform, externalID, role string) (*WorkspaceBinding, error)
	UpsertStreamSession(ctx context.Context, ss StreamSession) error
	CreateStreamSessionAtomic(ctx context.Context, ownerAccountID string, ss StreamSession, maxPerWorkspace int) error
	GetStreamSession(ctx context.Context, sessionID string) (*StreamSession, error)
	GetStreamSessionByTokenHash(ctx context.Context, tokenHash string) (*StreamSession, error)
	ListStreamSessionsByWorkspace(ctx context.Context, workspaceID string) ([]StreamSession, error)
	UpdateStreamSessionStatus(ctx context.Context, sessionID, status string, connectedAt time.Time) error
	UpdateStreamSessionSettings(ctx context.Context, workspaceID, sessionID, speakerMode, roleVoicesJSON string, captionEnabled, creditBadgeEnabled bool, updatedAt time.Time) (bool, error)
	UpdateStreamSessionTokenHash(ctx context.Context, workspaceID, sessionID, obsTokenHash string, updatedAt time.Time) (bool, error)
	DeleteStreamSession(ctx context.Context, workspaceID, sessionID string) (bool, error)
	ResolveActorVoicePref(ctx context.Context, workspaceID, platform, externalID string) (*ActorVoicePref, error)
	UpsertActorVoicePref(ctx context.Context, p ActorVoicePref) error
	ListWorkspaceDictEntries(ctx context.Context, workspaceID string) ([]WorkspaceDictEntry, error)
	UpsertWorkspaceDictEntry(ctx context.Context, entry WorkspaceDictEntry) (WorkspaceDictEntry, error)
	UpsertWorkspaceDictEntryAtomic(ctx context.Context, ownerAccountID string, entry WorkspaceDictEntry, maxPerWorkspace int) (WorkspaceDictEntry, error)
	DeleteWorkspaceDictEntry(ctx context.Context, workspaceID string, entryID int64) (bool, error)
	GetYouTubeQuotaDay(ctx context.Context, dayPT string, defaultBudget int) (YouTubeQuotaDay, error)
	ConsumeYouTubeQuota(ctx context.Context, now time.Time, units int, dailyBudget int) (bool, YouTubeQuotaDay, error)
}

var (
	_ AudioCacheStore        = (*Store)(nil)
	_ AudioCacheBatchStore   = (*Store)(nil)
	_ AudioCacheKeyHintStore = (*Store)(nil)
	_ ConfigStore            = (*Store)(nil)
	_ TelemetryStore         = (*Store)(nil)
	_ SpeakerActivityStore   = (*Store)(nil)
	_ WorkspaceStore         = (*Store)(nil)
)
