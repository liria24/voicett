package store

import (
	"context"
	"database/sql"
	"time"
)

// TelemetryRollupRow represents an aggregated hourly telemetry window per TTS provider.
type TelemetryRollupRow struct {
	WindowStart       int64   `json:"window_start"`
	WindowSeconds     int64   `json:"window_seconds"`
	Provider          string  `json:"provider"`
	Requests          int64   `json:"requests"`
	CacheHits         int64   `json:"cache_hits"`
	Errors            int64   `json:"errors"`
	SynthMsSum        int64   `json:"synth_ms_sum"`
	AudioMsSum        int64   `json:"audio_ms_sum"`
	LoadMsSum         int64   `json:"load_ms_sum"`
	VVMLoads          int64   `json:"vvm_loads"`
	VVMEvictions      int64   `json:"vvm_evictions"`
	P50Ms             int64   `json:"p50_ms"`
	P95Ms             int64   `json:"p95_ms"`
	PeakActiveVCs     int64   `json:"peak_active_vcs"`
	PeakParentRSSMB   float64 `json:"peak_parent_rss_mb"`
	PeakVoicevoxRSSMB float64 `json:"peak_voicevox_rss_mb"`
	PeakOJTRSSMB      float64 `json:"peak_ojt_rss_mb"`
}

// InsertTelemetryRollup upserts aggregated telemetry rows, accumulating counters if a process
// restarts and flushes again within the same window_start bucket.
func (s *Store) InsertTelemetryRollup(ctx context.Context, rows []TelemetryRollupRow) error {
	if len(rows) == 0 {
		return nil
	}
	return withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		const stmt = `INSERT INTO telemetry_rollup (
			window_start, window_seconds, provider, requests, cache_hits, errors,
			synth_ms_sum, audio_ms_sum, load_ms_sum, vvm_loads, vvm_evictions,
			p50_ms, p95_ms, peak_active_vcs, peak_parent_rss_mb, peak_voicevox_rss_mb, peak_ojt_rss_mb
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(window_start, provider) DO UPDATE SET
			window_seconds = MAX(telemetry_rollup.window_seconds, excluded.window_seconds),
			requests = telemetry_rollup.requests + excluded.requests,
			cache_hits = telemetry_rollup.cache_hits + excluded.cache_hits,
			errors = telemetry_rollup.errors + excluded.errors,
			synth_ms_sum = telemetry_rollup.synth_ms_sum + excluded.synth_ms_sum,
			audio_ms_sum = telemetry_rollup.audio_ms_sum + excluded.audio_ms_sum,
			load_ms_sum = telemetry_rollup.load_ms_sum + excluded.load_ms_sum,
			vvm_loads = telemetry_rollup.vvm_loads + excluded.vvm_loads,
			vvm_evictions = telemetry_rollup.vvm_evictions + excluded.vvm_evictions,
			p50_ms = MAX(telemetry_rollup.p50_ms, excluded.p50_ms),
			p95_ms = MAX(telemetry_rollup.p95_ms, excluded.p95_ms),
			peak_active_vcs = MAX(telemetry_rollup.peak_active_vcs, excluded.peak_active_vcs),
			peak_parent_rss_mb = MAX(telemetry_rollup.peak_parent_rss_mb, excluded.peak_parent_rss_mb),
			peak_voicevox_rss_mb = MAX(telemetry_rollup.peak_voicevox_rss_mb, excluded.peak_voicevox_rss_mb),
			peak_ojt_rss_mb = MAX(telemetry_rollup.peak_ojt_rss_mb, excluded.peak_ojt_rss_mb);`
		for _, r := range rows {
			if _, err := tx.ExecContext(ctx, stmt,
				r.WindowStart, r.WindowSeconds, r.Provider, r.Requests, r.CacheHits, r.Errors,
				r.SynthMsSum, r.AudioMsSum, r.LoadMsSum, r.VVMLoads, r.VVMEvictions,
				r.P50Ms, r.P95Ms, r.PeakActiveVCs, r.PeakParentRSSMB, r.PeakVoicevoxRSSMB, r.PeakOJTRSSMB,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// QueryTelemetryRollup returns all telemetry rollup rows with window_start >= since.Unix().
func (s *Store) QueryTelemetryRollup(ctx context.Context, since time.Time) ([]TelemetryRollupRow, error) {
	rows, err := s.MainReader().QueryContext(ctx, `SELECT
		window_start, window_seconds, provider, requests, cache_hits, errors,
		synth_ms_sum, audio_ms_sum, load_ms_sum, vvm_loads, vvm_evictions,
		p50_ms, p95_ms, peak_active_vcs, peak_parent_rss_mb, peak_voicevox_rss_mb, peak_ojt_rss_mb
		FROM telemetry_rollup
		WHERE window_start >= ?
		ORDER BY window_start ASC, provider ASC;`, since.UTC().Unix())
	if err != nil {
		return nil, err
	}
	return collectRows(rows, func(rs *sql.Rows) (TelemetryRollupRow, error) {
		var r TelemetryRollupRow
		if err := rs.Scan(
			&r.WindowStart, &r.WindowSeconds, &r.Provider, &r.Requests, &r.CacheHits, &r.Errors,
			&r.SynthMsSum, &r.AudioMsSum, &r.LoadMsSum, &r.VVMLoads, &r.VVMEvictions,
			&r.P50Ms, &r.P95Ms, &r.PeakActiveVCs, &r.PeakParentRSSMB, &r.PeakVoicevoxRSSMB, &r.PeakOJTRSSMB,
		); err != nil {
			return TelemetryRollupRow{}, err
		}
		return r, nil
	})
}

// PruneTelemetryRollup deletes telemetry rollup rows older than cutoff.
func (s *Store) PruneTelemetryRollup(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.MainWriter().ExecContext(ctx, `DELETE FROM telemetry_rollup WHERE window_start < ?;`, cutoff.UTC().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GuildUsageDailyRow represents privacy-safe daily aggregated usage counters for one guild.
type GuildUsageDailyRow struct {
	DayUTC          string `json:"day_utc"`
	GuildID         string `json:"guild_id"`
	Requests        int64  `json:"requests"`
	CacheHits       int64  `json:"cache_hits"`
	Errors          int64  `json:"errors"`
	AudioMsSum      int64  `json:"audio_ms_sum"`
	ActiveVCSeconds int64  `json:"active_vc_seconds"`
}

// GuildUsageAggregate sums daily usage rows per guild over a requested range.
type GuildUsageAggregate struct {
	GuildID         string `json:"guild_id"`
	Requests        int64  `json:"requests"`
	CacheHits       int64  `json:"cache_hits"`
	Errors          int64  `json:"errors"`
	AudioMsSum      int64  `json:"audio_ms_sum"`
	ActiveVCSeconds int64  `json:"active_vc_seconds"`
	LastActiveDay   string `json:"last_active_day"`
}

// UpsertGuildUsageDaily accumulates daily usage counters per guild without storing message contents.
func (s *Store) UpsertGuildUsageDaily(ctx context.Context, rows []GuildUsageDailyRow) error {
	if len(rows) == 0 {
		return nil
	}
	return withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		const stmt = `INSERT INTO guild_usage_daily (
			day_utc, guild_id, requests, cache_hits, errors, audio_ms_sum, active_vc_seconds
		) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(day_utc, guild_id) DO UPDATE SET
			requests = guild_usage_daily.requests + excluded.requests,
			cache_hits = guild_usage_daily.cache_hits + excluded.cache_hits,
			errors = guild_usage_daily.errors + excluded.errors,
			audio_ms_sum = guild_usage_daily.audio_ms_sum + excluded.audio_ms_sum,
			active_vc_seconds = guild_usage_daily.active_vc_seconds + excluded.active_vc_seconds;`
		for _, r := range rows {
			if r.DayUTC == "" || r.GuildID == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, stmt,
				r.DayUTC, r.GuildID, r.Requests, r.CacheHits, r.Errors, r.AudioMsSum, r.ActiveVCSeconds,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// GuildActivityOverviewRow holds active guild sets (24h/7d) and 30d scalar totals
// computed from a single scan of guild_usage_daily.
type GuildActivityOverviewRow struct {
	ActiveGuilds24h   map[string]struct{}
	ActiveGuilds7d    map[string]struct{}
	Requests30d       int64
	ActiveVCSeconds30 int64
}

// QueryGuildActivityOverview computes 24h/7d distinct active guild IDs and 30d scalar totals
// in a single pass over guild_usage_daily without sorting or per-guild full aggregates.
func (s *Store) QueryGuildActivityOverview(ctx context.Context, since24h, since7d, since30d string) (GuildActivityOverviewRow, error) {
	out := GuildActivityOverviewRow{
		ActiveGuilds24h: make(map[string]struct{}),
		ActiveGuilds7d:  make(map[string]struct{}),
	}
	rows, err := s.MainReader().QueryContext(ctx, `SELECT
		day_utc, guild_id, requests, active_vc_seconds
		FROM guild_usage_daily
		WHERE day_utc >= ?;`, since30d)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			dayUTC  string
			guildID string
			reqs    int64
			vcSec   int64
		)
		if err := rows.Scan(&dayUTC, &guildID, &reqs, &vcSec); err != nil {
			return GuildActivityOverviewRow{}, err
		}
		out.Requests30d += reqs
		out.ActiveVCSeconds30 += vcSec
		if dayUTC >= since7d {
			out.ActiveGuilds7d[guildID] = struct{}{}
			if dayUTC >= since24h {
				out.ActiveGuilds24h[guildID] = struct{}{}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return GuildActivityOverviewRow{}, err
	}
	return out, nil
}

// QueryGuildUsageSince returns per-guild aggregated usage for all days >= sinceDayUTC (YYYY-MM-DD).
func (s *Store) QueryGuildUsageSince(ctx context.Context, sinceDayUTC string) ([]GuildUsageAggregate, error) {
	rows, err := s.MainReader().QueryContext(ctx, `SELECT
		guild_id,
		SUM(requests) AS requests,
		SUM(cache_hits) AS cache_hits,
		SUM(errors) AS errors,
		SUM(audio_ms_sum) AS audio_ms_sum,
		SUM(active_vc_seconds) AS active_vc_seconds,
		MAX(day_utc) AS last_active_day
		FROM guild_usage_daily
		WHERE day_utc >= ?
		GROUP BY guild_id
		ORDER BY requests DESC, active_vc_seconds DESC, guild_id ASC;`, sinceDayUTC)
	if err != nil {
		return nil, err
	}
	return collectRows(rows, func(rs *sql.Rows) (GuildUsageAggregate, error) {
		var a GuildUsageAggregate
		if err := rs.Scan(
			&a.GuildID, &a.Requests, &a.CacheHits, &a.Errors,
			&a.AudioMsSum, &a.ActiveVCSeconds, &a.LastActiveDay,
		); err != nil {
			return GuildUsageAggregate{}, err
		}
		return a, nil
	})
}

// PruneGuildUsageDaily deletes daily guild usage rows strictly older than cutoffDayUTC (YYYY-MM-DD).
func (s *Store) PruneGuildUsageDaily(ctx context.Context, cutoffDayUTC string) (int64, error) {
	res, err := s.MainWriter().ExecContext(ctx, `DELETE FROM guild_usage_daily WHERE day_utc < ?;`, cutoffDayUTC)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DailyActivityRow aggregates total usage across all guilds for one UTC calendar day.
type DailyActivityRow struct {
	DayUTC          string `json:"day"`
	Requests        int64  `json:"requests"`
	CacheHits       int64  `json:"cache_hits"`
	Errors          int64  `json:"errors"`
	AudioMsSum      int64  `json:"audio_ms_sum"`
	ActiveVCSeconds int64  `json:"active_vc_seconds"`
	ActiveGuilds    int    `json:"active_guilds"`
}

// QueryDailyActivitySince returns per-day aggregated usage for all UTC days >= sinceDayUTC (YYYY-MM-DD).
func (s *Store) QueryDailyActivitySince(ctx context.Context, sinceDayUTC string) ([]DailyActivityRow, error) {
	rows, err := s.MainReader().QueryContext(ctx, `SELECT
		day_utc,
		SUM(requests) AS requests,
		SUM(cache_hits) AS cache_hits,
		SUM(errors) AS errors,
		SUM(audio_ms_sum) AS audio_ms_sum,
		SUM(active_vc_seconds) AS active_vc_seconds,
		COUNT(DISTINCT guild_id) AS active_guilds
		FROM guild_usage_daily
		WHERE day_utc >= ?
		GROUP BY day_utc
		ORDER BY day_utc ASC;`, sinceDayUTC)
	if err != nil {
		return nil, err
	}
	return collectRows(rows, func(rs *sql.Rows) (DailyActivityRow, error) {
		var r DailyActivityRow
		if err := rs.Scan(
			&r.DayUTC, &r.Requests, &r.CacheHits, &r.Errors,
			&r.AudioMsSum, &r.ActiveVCSeconds, &r.ActiveGuilds,
		); err != nil {
			return DailyActivityRow{}, err
		}
		return r, nil
	})
}

// PrewarmTelemetryRollupRow represents hourly aggregated predictive prewarm statistics per trigger source.
type PrewarmTelemetryRollupRow struct {
	WindowStart     int64  `json:"window_start"`
	Source          string `json:"source"`
	Attempts        int64  `json:"attempts"`
	Hits            int64  `json:"hits"`
	SkippedGuard    int64  `json:"skipped_guard"`
	SkippedCooldown int64  `json:"skipped_cooldown"`
	Errors          int64  `json:"errors"`
}

// InsertPrewarmTelemetryRollup upserts hourly prewarm rollup rows, accumulating counters on conflict.
func (s *Store) InsertPrewarmTelemetryRollup(ctx context.Context, rows []PrewarmTelemetryRollupRow) error {
	if len(rows) == 0 {
		return nil
	}
	return withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		const stmt = `INSERT INTO prewarm_telemetry_rollup (
			window_start, source, attempts, hits, skipped_guard, skipped_cooldown, errors
		) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(window_start, source) DO UPDATE SET
			attempts = prewarm_telemetry_rollup.attempts + excluded.attempts,
			hits = prewarm_telemetry_rollup.hits + excluded.hits,
			skipped_guard = prewarm_telemetry_rollup.skipped_guard + excluded.skipped_guard,
			skipped_cooldown = prewarm_telemetry_rollup.skipped_cooldown + excluded.skipped_cooldown,
			errors = prewarm_telemetry_rollup.errors + excluded.errors;`
		for _, r := range rows {
			if r.Source == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, stmt,
				r.WindowStart, r.Source, r.Attempts, r.Hits, r.SkippedGuard, r.SkippedCooldown, r.Errors,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// QueryPrewarmTelemetryRollup returns prewarm rollup rows with window_start >= since.Unix().
func (s *Store) QueryPrewarmTelemetryRollup(ctx context.Context, since time.Time) ([]PrewarmTelemetryRollupRow, error) {
	rows, err := s.MainReader().QueryContext(ctx, `SELECT
		window_start, source, attempts, hits, skipped_guard, skipped_cooldown, errors
		FROM prewarm_telemetry_rollup
		WHERE window_start >= ?
		ORDER BY window_start ASC, source ASC;`, since.UTC().Unix())
	if err != nil {
		return nil, err
	}
	return collectRows(rows, func(rs *sql.Rows) (PrewarmTelemetryRollupRow, error) {
		var r PrewarmTelemetryRollupRow
		if err := rs.Scan(
			&r.WindowStart, &r.Source, &r.Attempts, &r.Hits, &r.SkippedGuard, &r.SkippedCooldown, &r.Errors,
		); err != nil {
			return PrewarmTelemetryRollupRow{}, err
		}
		return r, nil
	})
}

// PrunePrewarmTelemetryRollup deletes prewarm rollup rows strictly older than cutoff.
func (s *Store) PrunePrewarmTelemetryRollup(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.MainWriter().ExecContext(ctx, `DELETE FROM prewarm_telemetry_rollup WHERE window_start < ?;`, cutoff.UTC().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
