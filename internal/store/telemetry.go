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
