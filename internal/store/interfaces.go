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
	CountDictEntries(ctx context.Context, guildID string) (int, error)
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

// FeatureFlagStore abstracts voicett.db runtime feature flag persistence.
type FeatureFlagStore interface {
	ListFeatureFlags(ctx context.Context) ([]FeatureFlag, error)
	UpsertFeatureFlag(ctx context.Context, input FeatureFlagInput, now time.Time) (FeatureFlag, error)
	ResetFeatureFlag(ctx context.Context, key string) (FeatureFlag, error)
}

// FeedbackStore abstracts voicett.db user feedback persistence.
type FeedbackStore interface {
	InsertFeedback(ctx context.Context, entry FeedbackEntry) (FeedbackEntry, error)
	CountFeedback(ctx context.Context) (FeedbackCounts, error)
	ListFeedback(ctx context.Context, statusFilter string, limit int) ([]FeedbackEntry, FeedbackCounts, error)
	UpdateFeedbackStatus(ctx context.Context, id int64, status string, now time.Time) (*FeedbackEntry, error)
}

// ChangelogStore abstracts voicett.db changelog entries and per-guild read cursor persistence.
type ChangelogStore interface {
	CountChangelog(ctx context.Context) (ChangelogCounts, error)
	ListChangelog(ctx context.Context, statusFilter string, limit int) ([]ChangelogEntry, ChangelogCounts, error)
	ListPublishedChangelog(ctx context.Context, limit int) ([]ChangelogEntry, error)
	GetChangelogByID(ctx context.Context, id int64) (*ChangelogEntry, error)
	GetChangelogBySlug(ctx context.Context, slug string) (*ChangelogEntry, error)
	CreateChangelog(ctx context.Context, input ChangelogUpsertInput, now time.Time) (ChangelogEntry, error)
	UpsertChangelogBySlug(ctx context.Context, slug string, input ChangelogSlugUpsertInput, now time.Time) (ChangelogEntry, bool, string, error)
	UpdateChangelog(ctx context.Context, id int64, patch ChangelogPatchInput, now time.Time) (*ChangelogEntry, string, error)
	PatchChangelogSyncMeta(ctx context.Context, id int64, patch ChangelogSyncMetaPatch) (*ChangelogEntry, error)
	DeleteChangelog(ctx context.Context, id int64) (bool, error)
	GetGuildChangelogSeen(ctx context.Context, guildID string) (int64, bool, error)
	UpsertGuildChangelogSeen(ctx context.Context, guildID string, seq int64, now time.Time) error
	RollbackGuildChangelogSeen(ctx context.Context, guildID string, expectedSeq int64, prevSeq int64, prevExisted bool, now time.Time) error
}

// OfficialServerStore abstracts voicett.db official Discord server configuration persistence.
type OfficialServerStore interface {
	GetOfficialServerSettings(ctx context.Context) (OfficialServerSettings, error)
	UpsertOfficialServerSettings(ctx context.Context, input OfficialServerSettingsInput, now time.Time) (OfficialServerSettings, error)
	ClearOfficialServerSettings(ctx context.Context) error
}

// PresenceStore abstracts voicett.db bot presence persistence.
type PresenceStore interface {
	GetBotPresence(ctx context.Context) (BotPresence, error)
	UpsertBotPresence(ctx context.Context, input BotPresenceInput, now time.Time) (BotPresence, error)
	ResetBotPresence(ctx context.Context) error
}

var (
	_ AudioCacheStore      = (*Store)(nil)
	_ AudioCacheBatchStore = (*Store)(nil)
	_ ConfigStore          = (*Store)(nil)
	_ TelemetryStore       = (*Store)(nil)
	_ SpeakerActivityStore = (*Store)(nil)
	_ FeatureFlagStore     = (*Store)(nil)
	_ FeedbackStore        = (*Store)(nil)
	_ ChangelogStore       = (*Store)(nil)
	_ OfficialServerStore  = (*Store)(nil)
	_ PresenceStore        = (*Store)(nil)
)
