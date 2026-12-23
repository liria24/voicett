package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// UptimeHourlyRow stores 1-minute process/gateway health sample counts for one UTC hour.
type UptimeHourlyRow struct {
	HourStart       int64
	OnlineSamples   int64
	DegradedSamples int64
	FirstSampleAt   int64
}

// UpsertUptimeHourly accumulates minute-level uptime sample counts for one UTC hour.
func (s *Store) UpsertUptimeHourly(ctx context.Context, row UptimeHourlyRow) error {
	if row.HourStart <= 0 || (row.OnlineSamples <= 0 && row.DegradedSamples <= 0) {
		return nil
	}
	return withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		const stmt = `INSERT INTO uptime_hourly (
			hour_start, online_samples, degraded_samples, first_sample_at
		) VALUES (?, ?, ?, ?)
		ON CONFLICT(hour_start) DO UPDATE SET
			online_samples = MIN(60, uptime_hourly.online_samples + excluded.online_samples),
			degraded_samples = MIN(60, uptime_hourly.degraded_samples + excluded.degraded_samples),
			first_sample_at = CASE
				WHEN uptime_hourly.first_sample_at <= 0 THEN excluded.first_sample_at
				WHEN excluded.first_sample_at <= 0 THEN uptime_hourly.first_sample_at
				ELSE MIN(uptime_hourly.first_sample_at, excluded.first_sample_at)
			END;`
		if _, err := tx.ExecContext(ctx, stmt,
			row.HourStart, row.OnlineSamples, row.DegradedSamples, row.FirstSampleAt,
		); err != nil {
			return fmt.Errorf("upsert uptime_hourly: %w", err)
		}
		return nil
	})
}

// QueryUptimeHourly returns hourly uptime rows with hour_start >= since.Unix()
// together with the earliest recorded sample timestamp across the entire table.
func (s *Store) QueryUptimeHourly(ctx context.Context, since time.Time) ([]UptimeHourlyRow, int64, error) {
	var earliest int64
	if err := s.MainReader().QueryRowContext(ctx, `
		SELECT COALESCE(MIN(CASE WHEN first_sample_at > 0 THEN first_sample_at ELSE hour_start END), 0)
		FROM uptime_hourly;
	`).Scan(&earliest); err != nil {
		return nil, 0, fmt.Errorf("query earliest uptime sample: %w", err)
	}

	rows, err := s.MainReader().QueryContext(ctx, `
		SELECT hour_start, online_samples, degraded_samples, first_sample_at
		FROM uptime_hourly
		WHERE hour_start >= ?
		ORDER BY hour_start ASC;
	`, since.UTC().Unix())
	if err != nil {
		return nil, 0, fmt.Errorf("query uptime_hourly: %w", err)
	}
	out, err := collectRows(rows, func(rs *sql.Rows) (UptimeHourlyRow, error) {
		var r UptimeHourlyRow
		if scanErr := rs.Scan(&r.HourStart, &r.OnlineSamples, &r.DegradedSamples, &r.FirstSampleAt); scanErr != nil {
			return UptimeHourlyRow{}, scanErr
		}
		return r, nil
	})
	if err != nil {
		return nil, 0, err
	}
	return out, earliest, nil
}

// PruneUptimeHourly removes uptime rows strictly older than cutoff.
func (s *Store) PruneUptimeHourly(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.MainWriter().ExecContext(ctx, `DELETE FROM uptime_hourly WHERE hour_start < ?;`, cutoff.UTC().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
