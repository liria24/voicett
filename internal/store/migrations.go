package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type migration struct {
	version int
	stmts   []string
}

var mainMigrations = []migration{
	{
		version: 1,
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS guild_settings (
				guild_id TEXT PRIMARY KEY,
				default_provider TEXT NOT NULL DEFAULT 'voicevox',
				default_voice_id TEXT NOT NULL DEFAULT 'mei_normal',
				auto_assign_voice INTEGER NOT NULL DEFAULT 0,
				style_id INTEGER NOT NULL DEFAULT 3,
				speed_scale REAL NOT NULL DEFAULT 1.0,
				volume_percent INTEGER NOT NULL DEFAULT 100,
				max_chars INTEGER NOT NULL DEFAULT 90,
				auto_read_text_in_voice INTEGER NOT NULL DEFAULT 1,
				read_vc_members_only INTEGER NOT NULL DEFAULT 0,
				allow_member_dict INTEGER NOT NULL DEFAULT 1,
				updated_at INTEGER NOT NULL
			);`,

			`CREATE TABLE IF NOT EXISTS user_prefs (
				guild_id TEXT NOT NULL DEFAULT '',
				user_id TEXT NOT NULL,
				provider TEXT NOT NULL,
				voice_id TEXT NOT NULL DEFAULT '',
				style_id INTEGER NOT NULL DEFAULT 3,
				speed_scale REAL NOT NULL DEFAULT 1.0,
				pitch_scale REAL NOT NULL DEFAULT 0.0,
				alpha_scale REAL,
				is_auto INTEGER NOT NULL DEFAULT 0,
				updated_at INTEGER NOT NULL,
				PRIMARY KEY (guild_id, user_id)
			);`,
			`CREATE INDEX IF NOT EXISTS idx_user_prefs_user_guild ON user_prefs (user_id, guild_id);`,
			`CREATE INDEX IF NOT EXISTS idx_user_prefs_guild_auto ON user_prefs (guild_id, is_auto);`,

			`CREATE TABLE IF NOT EXISTS dict_entries (
				guild_id TEXT NOT NULL,
				entry_id INTEGER PRIMARY KEY AUTOINCREMENT,
				pattern TEXT NOT NULL,
				is_regex INTEGER NOT NULL DEFAULT 0,
				replacement TEXT NOT NULL,
				priority INTEGER NOT NULL DEFAULT 100,
				created_by TEXT NOT NULL DEFAULT '',
				updated_at INTEGER NOT NULL,
				UNIQUE (guild_id, pattern, is_regex)
			);`,
			`CREATE INDEX IF NOT EXISTS idx_dict_entries_guild_prio ON dict_entries (guild_id, priority DESC, entry_id ASC);`,

			`CREATE TABLE IF NOT EXISTS speaker_catalog (
				style_id INTEGER PRIMARY KEY,
				speaker_name TEXT NOT NULL,
				style_name TEXT NOT NULL,
				speaker_uuid TEXT NOT NULL DEFAULT '',
				updated_at INTEGER NOT NULL
			);`,

			`CREATE TABLE IF NOT EXISTS catalog_meta (
				id INTEGER PRIMARY KEY CHECK (id = 1),
				vvm_tier TEXT NOT NULL,
				bin_fingerprint TEXT NOT NULL,
				synced_at INTEGER NOT NULL
			);`,

			`CREATE TABLE IF NOT EXISTS active_sessions (
				guild_id TEXT PRIMARY KEY,
				voice_channel_id TEXT NOT NULL,
				text_channel_id TEXT NOT NULL,
				saved_at INTEGER NOT NULL
			);`,

			`CREATE TABLE IF NOT EXISTS telemetry_rollup (
				window_start INTEGER NOT NULL,
				window_seconds INTEGER NOT NULL,
				provider TEXT NOT NULL,
				requests INTEGER NOT NULL DEFAULT 0,
				cache_hits INTEGER NOT NULL DEFAULT 0,
				errors INTEGER NOT NULL DEFAULT 0,
				synth_ms_sum INTEGER NOT NULL DEFAULT 0,
				audio_ms_sum INTEGER NOT NULL DEFAULT 0,
				load_ms_sum INTEGER NOT NULL DEFAULT 0,
				vvm_loads INTEGER NOT NULL DEFAULT 0,
				vvm_evictions INTEGER NOT NULL DEFAULT 0,
				p50_ms INTEGER NOT NULL DEFAULT 0,
				p95_ms INTEGER NOT NULL DEFAULT 0,
				peak_active_vcs INTEGER NOT NULL DEFAULT 0,
				peak_parent_rss_mb REAL NOT NULL DEFAULT 0,
				peak_voicevox_rss_mb REAL NOT NULL DEFAULT 0,
				peak_ojt_rss_mb REAL NOT NULL DEFAULT 0,
				PRIMARY KEY (window_start, provider)
			);`,
			`CREATE INDEX IF NOT EXISTS idx_telemetry_rollup_window ON telemetry_rollup (window_start DESC);`,
		},
	},
	{
		version: 2,
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS guild_usage_daily (
				day_utc TEXT NOT NULL,
				guild_id TEXT NOT NULL,
				requests INTEGER NOT NULL DEFAULT 0,
				cache_hits INTEGER NOT NULL DEFAULT 0,
				errors INTEGER NOT NULL DEFAULT 0,
				audio_ms_sum INTEGER NOT NULL DEFAULT 0,
				active_vc_seconds INTEGER NOT NULL DEFAULT 0,
				PRIMARY KEY (day_utc, guild_id)
			);`,
			`CREATE INDEX IF NOT EXISTS idx_guild_usage_daily_day ON guild_usage_daily (day_utc DESC);`,
		},
	},
	{
		version: 3,
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS feedback (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				category TEXT NOT NULL,
				message TEXT NOT NULL,
				status TEXT NOT NULL DEFAULT 'open',
				guild_id TEXT NOT NULL,
				guild_name TEXT NOT NULL DEFAULT '',
				user_id TEXT NOT NULL,
				user_name TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				resolved_at INTEGER
			);`,
			`CREATE INDEX IF NOT EXISTS idx_feedback_status_created ON feedback (status, created_at DESC, id DESC);`,
			`CREATE TABLE IF NOT EXISTS uptime_hourly (
				hour_start INTEGER PRIMARY KEY,
				online_samples INTEGER NOT NULL DEFAULT 0,
				degraded_samples INTEGER NOT NULL DEFAULT 0,
				first_sample_at INTEGER NOT NULL DEFAULT 0
			);`,
		},
	},
	{
		version: 4,
		stmts: []string{
			`CREATE INDEX IF NOT EXISTS idx_user_prefs_provider_voice ON user_prefs (provider, style_id, voice_id, is_auto);`,
			`CREATE INDEX IF NOT EXISTS idx_feedback_created ON feedback (created_at DESC, id DESC);`,
			`DROP INDEX IF EXISTS idx_telemetry_rollup_window;`,
			`DROP INDEX IF EXISTS idx_guild_usage_daily_day;`,
			`DROP TABLE IF EXISTS uptime_hourly;`,
		},
	},
	{
		version: 5,
		stmts: []string{
			`ALTER TABLE guild_settings ADD COLUMN locale TEXT NOT NULL DEFAULT '';`,
			`CREATE TABLE IF NOT EXISTS changelog_entries (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				slug TEXT NOT NULL UNIQUE,
				version TEXT NOT NULL DEFAULT '',
				category TEXT NOT NULL DEFAULT 'feature',
				status TEXT NOT NULL DEFAULT 'draft',
				notify_on_join INTEGER NOT NULL DEFAULT 1,
				publish_seq INTEGER NOT NULL DEFAULT 0,
				title_ja TEXT NOT NULL,
				summary_ja TEXT NOT NULL,
				body_ja TEXT NOT NULL DEFAULT '',
				title_en TEXT NOT NULL DEFAULT '',
				summary_en TEXT NOT NULL DEFAULT '',
				body_en TEXT NOT NULL DEFAULT '',
				published_at INTEGER,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_changelog_status_seq ON changelog_entries (status, publish_seq DESC, id DESC);`,
			`CREATE TABLE IF NOT EXISTS changelog_meta (
				id INTEGER PRIMARY KEY CHECK (id = 1),
				last_publish_seq INTEGER NOT NULL DEFAULT 0
			);`,
			`INSERT OR IGNORE INTO changelog_meta (id, last_publish_seq) VALUES (1, 0);`,
			`CREATE TABLE IF NOT EXISTS guild_changelog_state (
				guild_id TEXT PRIMARY KEY,
				last_seen_publish_seq INTEGER NOT NULL DEFAULT 0,
				updated_at INTEGER NOT NULL
			);`,
			`INSERT OR IGNORE INTO guild_changelog_state (guild_id, last_seen_publish_seq, updated_at)
				SELECT guild_id, 0, strftime('%s', 'now') FROM guild_settings
				UNION
				SELECT DISTINCT guild_id, 0, strftime('%s', 'now') FROM guild_usage_daily;`,
		},
	},
	{
		version: 6,
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS bot_presence (
				id INTEGER PRIMARY KEY CHECK (id = 1),
				status TEXT NOT NULL DEFAULT 'online',
				activity_type TEXT NOT NULL DEFAULT 'custom',
				activity_text TEXT NOT NULL DEFAULT '',
				updated_at INTEGER NOT NULL
			);`,
		},
	},
	{
		version: 7,
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS user_tts_activity (
				guild_id TEXT NOT NULL,
				user_id TEXT NOT NULL,
				ewma_score REAL NOT NULL DEFAULT 0,
				utterance_count INTEGER NOT NULL DEFAULT 0,
				last_used_at INTEGER NOT NULL,
				PRIMARY KEY (guild_id, user_id)
			);`,
			`CREATE INDEX IF NOT EXISTS idx_user_tts_activity_guild_recent ON user_tts_activity (guild_id, last_used_at DESC);`,
			`CREATE TABLE IF NOT EXISTS prewarm_telemetry_rollup (
				window_start INTEGER NOT NULL,
				source TEXT NOT NULL,
				attempts INTEGER NOT NULL DEFAULT 0,
				hits INTEGER NOT NULL DEFAULT 0,
				skipped_guard INTEGER NOT NULL DEFAULT 0,
				skipped_cooldown INTEGER NOT NULL DEFAULT 0,
				errors INTEGER NOT NULL DEFAULT 0,
				PRIMARY KEY (window_start, source)
			);`,
			`CREATE TABLE IF NOT EXISTS feature_flags (
				flag_key TEXT PRIMARY KEY,
				enabled INTEGER NOT NULL DEFAULT 1,
				rollout_percent INTEGER NOT NULL DEFAULT 0,
				rollout_scope TEXT NOT NULL DEFAULT 'guild',
				guild_overrides_json TEXT NOT NULL DEFAULT '{}',
				user_overrides_json TEXT NOT NULL DEFAULT '{}',
				updated_at INTEGER NOT NULL
			);`,
		},
	},
	{
		version: 8,
		stmts: []string{
			`ALTER TABLE changelog_entries ADD COLUMN categories_json TEXT NOT NULL DEFAULT '["feature"]';`,
			`ALTER TABLE changelog_entries ADD COLUMN git_from_ref TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE changelog_entries ADD COLUMN git_to_sha TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE changelog_entries ADD COLUMN github_release_id INTEGER NOT NULL DEFAULT 0;`,
			`ALTER TABLE changelog_entries ADD COLUMN github_release_url TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE changelog_entries ADD COLUMN review_channel_id TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE changelog_entries ADD COLUMN review_message_id TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE changelog_entries ADD COLUMN announce_channel_id TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE changelog_entries ADD COLUMN announce_message_id TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE changelog_entries ADD COLUMN external_synced_at INTEGER;`,
			`UPDATE changelog_entries SET categories_json = '["' || category || '"]' WHERE category IN ('feature', 'improvement', 'fix', 'announcement');`,
			`CREATE TABLE IF NOT EXISTS official_server_settings (
				id INTEGER PRIMARY KEY CHECK (id = 1),
				guild_id TEXT NOT NULL DEFAULT '',
				review_channel_id TEXT NOT NULL DEFAULT '',
				announce_channel_id TEXT NOT NULL DEFAULT '',
				auto_crosspost INTEGER NOT NULL DEFAULT 1,
				updated_at INTEGER NOT NULL
			);`,
		},
	},
	{
		version: 9,
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS workspaces (
				workspace_id TEXT PRIMARY KEY,
				kind TEXT NOT NULL DEFAULT 'stream_channel',
				owner_account_id TEXT NOT NULL DEFAULT '',
				default_provider TEXT NOT NULL DEFAULT 'voicevox',
				default_voice_id TEXT NOT NULL DEFAULT 'mei_normal',
				default_style_id INTEGER NOT NULL DEFAULT 3,
				speed_scale REAL NOT NULL DEFAULT 1.15,
				volume_percent INTEGER NOT NULL DEFAULT 100,
				max_chars INTEGER NOT NULL DEFAULT 60,
				locale TEXT NOT NULL DEFAULT 'ja',
				policy_json TEXT NOT NULL DEFAULT '{}',
				updated_at INTEGER NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_workspaces_owner ON workspaces (owner_account_id, updated_at DESC);`,
			`CREATE TABLE IF NOT EXISTS workspace_bindings (
				binding_id INTEGER PRIMARY KEY AUTOINCREMENT,
				workspace_id TEXT NOT NULL,
				platform TEXT NOT NULL,
				external_id TEXT NOT NULL,
				role TEXT NOT NULL,
				enabled INTEGER NOT NULL DEFAULT 1,
				config_json TEXT NOT NULL DEFAULT '{}',
				updated_at INTEGER NOT NULL,
				UNIQUE (workspace_id, platform, external_id, role)
			);`,
			`CREATE INDEX IF NOT EXISTS idx_workspace_bindings_lookup ON workspace_bindings (platform, external_id, role);`,
			`CREATE INDEX IF NOT EXISTS idx_workspace_bindings_ws ON workspace_bindings (workspace_id, platform);`,
			`CREATE TABLE IF NOT EXISTS stream_sessions (
				session_id TEXT PRIMARY KEY,
				workspace_id TEXT NOT NULL,
				obs_token_hash TEXT NOT NULL UNIQUE,
				status TEXT NOT NULL DEFAULT 'idle',
				speaker_mode TEXT NOT NULL DEFAULT 'fixed',
				role_voices_json TEXT NOT NULL DEFAULT '{}',
				caption_enabled INTEGER NOT NULL DEFAULT 0,
				credit_badge_enabled INTEGER NOT NULL DEFAULT 1,
				last_connected_at INTEGER NOT NULL DEFAULT 0,
				updated_at INTEGER NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_stream_sessions_workspace ON stream_sessions (workspace_id, updated_at DESC);`,
			`CREATE TABLE IF NOT EXISTS actor_voice_prefs (
				workspace_id TEXT NOT NULL DEFAULT '',
				actor_platform TEXT NOT NULL,
				actor_external_id TEXT NOT NULL,
				provider TEXT NOT NULL DEFAULT 'voicevox',
				voice_id TEXT NOT NULL DEFAULT '',
				style_id INTEGER NOT NULL DEFAULT 3,
				speed_scale REAL NOT NULL DEFAULT 1.15,
				pitch_scale REAL NOT NULL DEFAULT 0.0,
				alpha_scale REAL,
				is_auto INTEGER NOT NULL DEFAULT 0,
				updated_at INTEGER NOT NULL,
				PRIMARY KEY (workspace_id, actor_platform, actor_external_id)
			);`,
			`CREATE TABLE IF NOT EXISTS workspace_dict_entries (
				workspace_id TEXT NOT NULL,
				entry_id INTEGER PRIMARY KEY AUTOINCREMENT,
				pattern TEXT NOT NULL,
				is_regex INTEGER NOT NULL DEFAULT 0,
				replacement TEXT NOT NULL,
				priority INTEGER NOT NULL DEFAULT 100,
				created_by TEXT NOT NULL DEFAULT '',
				updated_at INTEGER NOT NULL,
				UNIQUE (workspace_id, pattern, is_regex)
			);`,
			`CREATE INDEX IF NOT EXISTS idx_workspace_dict_entries_ws_prio ON workspace_dict_entries (workspace_id, priority DESC, entry_id ASC);`,
			`CREATE TABLE IF NOT EXISTS youtube_quota_daily (
				day_pt TEXT PRIMARY KEY,
				units_used INTEGER NOT NULL DEFAULT 0,
				daily_budget INTEGER NOT NULL DEFAULT 10000,
				updated_at INTEGER NOT NULL
			);`,
		},
	},
	{
		version: 10,
		stmts: []string{
			// Rebuild workspace_bindings with FK ON DELETE CASCADE, dropping any orphaned rows first.
			`CREATE TABLE workspace_bindings_v10 (
				binding_id INTEGER PRIMARY KEY AUTOINCREMENT,
				workspace_id TEXT NOT NULL REFERENCES workspaces(workspace_id) ON DELETE CASCADE,
				platform TEXT NOT NULL,
				external_id TEXT NOT NULL,
				role TEXT NOT NULL,
				enabled INTEGER NOT NULL DEFAULT 1,
				config_json TEXT NOT NULL DEFAULT '{}',
				updated_at INTEGER NOT NULL,
				UNIQUE (workspace_id, platform, external_id, role)
			);`,
			`INSERT INTO workspace_bindings_v10 (binding_id, workspace_id, platform, external_id, role, enabled, config_json, updated_at)
			 SELECT binding_id, workspace_id, platform, external_id, role, enabled, config_json, updated_at
			 FROM workspace_bindings
			 WHERE workspace_id IN (SELECT workspace_id FROM workspaces);`,
			`DROP TABLE workspace_bindings;`,
			`ALTER TABLE workspace_bindings_v10 RENAME TO workspace_bindings;`,
			// Clean up any pre-existing duplicate active source bindings among valid workspaces before creating the partial unique index.
			`UPDATE workspace_bindings
			 SET enabled = 0
			 WHERE enabled = 1
			   AND role = 'source'
			   AND binding_id NOT IN (
			     SELECT wb1.binding_id
			     FROM workspace_bindings wb1
			     WHERE wb1.enabled = 1
			       AND wb1.role = 'source'
			       AND NOT EXISTS (
			         SELECT 1 FROM workspace_bindings wb2
			         WHERE wb2.enabled = 1
			           AND wb2.role = 'source'
			           AND wb2.platform = wb1.platform
			           AND wb2.external_id = wb1.external_id
			           AND (wb2.updated_at > wb1.updated_at OR (wb2.updated_at = wb1.updated_at AND wb2.binding_id > wb1.binding_id))
			       )
			   );`,
			`CREATE INDEX IF NOT EXISTS idx_workspace_bindings_lookup ON workspace_bindings (platform, external_id, role);`,
			`CREATE INDEX IF NOT EXISTS idx_workspace_bindings_ws ON workspace_bindings (workspace_id, platform);`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_workspace_bindings_active_source ON workspace_bindings (platform, external_id, role) WHERE enabled = 1 AND role = 'source';`,
			// Rebuild stream_sessions with FK ON DELETE CASCADE, dropping any orphaned rows.
			`CREATE TABLE stream_sessions_v10 (
				session_id TEXT PRIMARY KEY,
				workspace_id TEXT NOT NULL REFERENCES workspaces(workspace_id) ON DELETE CASCADE,
				obs_token_hash TEXT NOT NULL UNIQUE,
				status TEXT NOT NULL DEFAULT 'idle',
				speaker_mode TEXT NOT NULL DEFAULT 'fixed',
				role_voices_json TEXT NOT NULL DEFAULT '{}',
				caption_enabled INTEGER NOT NULL DEFAULT 0,
				credit_badge_enabled INTEGER NOT NULL DEFAULT 1,
				last_connected_at INTEGER NOT NULL DEFAULT 0,
				updated_at INTEGER NOT NULL
			);`,
			`INSERT INTO stream_sessions_v10 (session_id, workspace_id, obs_token_hash, status, speaker_mode, role_voices_json, caption_enabled, credit_badge_enabled, last_connected_at, updated_at)
			 SELECT session_id, workspace_id, obs_token_hash, status, speaker_mode, role_voices_json, caption_enabled, credit_badge_enabled, last_connected_at, updated_at
			 FROM stream_sessions
			 WHERE workspace_id IN (SELECT workspace_id FROM workspaces);`,
			`DROP TABLE stream_sessions;`,
			`ALTER TABLE stream_sessions_v10 RENAME TO stream_sessions;`,
			`CREATE INDEX IF NOT EXISTS idx_stream_sessions_workspace ON stream_sessions (workspace_id, updated_at DESC);`,
			// Rebuild workspace_dict_entries with FK ON DELETE CASCADE, dropping any orphaned rows.
			`CREATE TABLE workspace_dict_entries_v10 (
				workspace_id TEXT NOT NULL REFERENCES workspaces(workspace_id) ON DELETE CASCADE,
				entry_id INTEGER PRIMARY KEY AUTOINCREMENT,
				pattern TEXT NOT NULL,
				is_regex INTEGER NOT NULL DEFAULT 0,
				replacement TEXT NOT NULL,
				priority INTEGER NOT NULL DEFAULT 100,
				created_by TEXT NOT NULL DEFAULT '',
				updated_at INTEGER NOT NULL,
				UNIQUE (workspace_id, pattern, is_regex)
			);`,
			`INSERT INTO workspace_dict_entries_v10 (workspace_id, entry_id, pattern, is_regex, replacement, priority, created_by, updated_at)
			 SELECT workspace_id, entry_id, pattern, is_regex, replacement, priority, created_by, updated_at
			 FROM workspace_dict_entries
			 WHERE workspace_id IN (SELECT workspace_id FROM workspaces);`,
			`DROP TABLE workspace_dict_entries;`,
			`ALTER TABLE workspace_dict_entries_v10 RENAME TO workspace_dict_entries;`,
			`CREATE INDEX IF NOT EXISTS idx_workspace_dict_entries_ws_prio ON workspace_dict_entries (workspace_id, priority DESC, entry_id ASC);`,
		},
	},
	{
		version: 11,
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS privacy_meta (
				key TEXT PRIMARY KEY,
				value TEXT NOT NULL,
				updated_at INTEGER NOT NULL
			);`,
			`CREATE TABLE IF NOT EXISTS moderation_bans (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				target_type TEXT NOT NULL,
				subject_hash TEXT NOT NULL,
				scope TEXT NOT NULL,
				reason TEXT NOT NULL DEFAULT '',
				created_by TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				expires_at INTEGER,
				UNIQUE (target_type, subject_hash, scope)
			);`,
			`CREATE INDEX IF NOT EXISTS idx_moderation_bans_expires ON moderation_bans (expires_at);`,
			`CREATE TABLE IF NOT EXISTS guild_departures (
				guild_id TEXT PRIMARY KEY,
				left_at INTEGER NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_guild_departures_left_at ON guild_departures (left_at);`,
			`CREATE INDEX IF NOT EXISTS idx_feedback_status_resolved ON feedback (status, resolved_at);`,
			`UPDATE feedback SET guild_name = '', user_name = '';`,
		},
	},
	{
		version: 12,
		stmts: []string{
			`ALTER TABLE workspaces ADD COLUMN name TEXT NOT NULL DEFAULT '';`,
		},
	},
}

var audioCacheMigrations = []migration{
	{
		version: 1,
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS audio_cache (
				cache_key TEXT PRIMARY KEY,
				provider TEXT NOT NULL DEFAULT 'voicevox',
				voice_id TEXT NOT NULL DEFAULT '',
				style_id INTEGER NOT NULL,
				speed_scale REAL NOT NULL,
				text_hash TEXT NOT NULL,
				opus_blob BLOB NOT NULL,
				byte_size INTEGER NOT NULL,
				segment TEXT NOT NULL DEFAULT 'window',
				hit_score REAL NOT NULL DEFAULT 1.0,
				score_updated_at INTEGER NOT NULL DEFAULT 0,
				last_accessed_at INTEGER NOT NULL,
				created_at INTEGER NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_audio_cache_seg_lru ON audio_cache (segment, last_accessed_at ASC, created_at ASC, cache_key ASC);`,
			`CREATE INDEX IF NOT EXISTS idx_audio_cache_seg_lfu ON audio_cache (segment, hit_score ASC, last_accessed_at ASC, cache_key ASC);`,
			`CREATE TABLE IF NOT EXISTS cache_meta (
				id INTEGER PRIMARY KEY CHECK (id = 1),
				total_bytes INTEGER NOT NULL DEFAULT 0,
				window_bytes INTEGER NOT NULL DEFAULT 0,
				total_entries INTEGER NOT NULL DEFAULT 0,
				window_entries INTEGER NOT NULL DEFAULT 0
			);`,
			`INSERT OR IGNORE INTO cache_meta (id, total_bytes, window_bytes, total_entries, window_entries)
			 VALUES (1, 0, 0, 0, 0);`,
		},
	},
	{
		version: 2,
		stmts: []string{
			// Upgrade eviction indexes to covering indexes so cold-eviction batch scans
			// never touch the opus_blob table B-tree pages.
			`DROP INDEX IF EXISTS idx_audio_cache_seg_lfu;`,
			`CREATE INDEX IF NOT EXISTS idx_audio_cache_seg_lfu ON audio_cache (segment, hit_score ASC, last_accessed_at ASC, cache_key ASC, byte_size, score_updated_at, created_at);`,
			`DROP INDEX IF EXISTS idx_audio_cache_seg_lru;`,
			`CREATE INDEX IF NOT EXISTS idx_audio_cache_seg_lru ON audio_cache (segment, last_accessed_at ASC, created_at ASC, cache_key ASC, byte_size, hit_score, score_updated_at);`,
		},
	},
}

func migrateMainDB(ctx context.Context, writer *sql.DB) error {
	return applyMigrations(ctx, writer, mainMigrations)
}

func migrateAudioCacheDB(ctx context.Context, writer *sql.DB) error {
	return applyMigrations(ctx, writer, audioCacheMigrations)
}

func applyMigrations(ctx context.Context, writer *sql.DB, migrations []migration) error {
	if _, err := writer.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		applied_at INTEGER NOT NULL
	);`); err != nil {
		return fmt.Errorf("ensure schema_migrations: %w", err)
	}

	var current int
	if err := writer.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations;`).Scan(&current); err != nil {
		return fmt.Errorf("query schema version: %w", err)
	}

	now := time.Now().UTC().Unix()
	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		if err := withImmediateTx(ctx, writer, func(tx *sql.Tx) error {
			for _, stmt := range m.stmts {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("migration v%d statement failed: %w", m.version, err)
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?);`, m.version, now); err != nil {
				return fmt.Errorf("record migration v%d: %w", m.version, err)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
