package store

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"strings"
	"time"
)

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func collectRows[T any](rows *sql.Rows, scan func(*sql.Rows) (T, error)) ([]T, error) {
	defer rows.Close()
	var out []T
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func utcNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now().UTC()
	}
	return t.UTC()
}

func clampListLimit(limit, def, maxVal int) int {
	if limit <= 0 {
		return def
	}
	return min(limit, maxVal)
}

func cloneBoolMap(src map[string]bool) map[string]bool {
	dst := make(map[string]bool, len(src))
	maps.Copy(dst, src)
	return dst
}

func validateOptionalSnowflake(raw, field string, sentinel error) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if !snowflakeDigitsPattern.MatchString(v) {
		return "", fmt.Errorf("%w: %s must be a valid Discord ID", sentinel, field)
	}
	return v, nil
}

func execDeleteBool(ctx context.Context, execer sqlExecer, query string, args ...any) (bool, error) {
	res, err := execer.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func execBatchIN(
	ctx context.Context,
	tx *sql.Tx,
	prefix, suffix string,
	fixedPrefixArgs []any,
	keys []string,
	batchSize int,
) error {
	if len(keys) == 0 {
		return nil
	}
	if batchSize <= 0 {
		batchSize = evictDeleteBatchSize
	}
	for i := 0; i < len(keys); i += batchSize {
		end := min(i+batchSize, len(keys))
		batch := keys[i:end]
		placeholders := strings.Repeat("?,", len(batch))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, 0, len(fixedPrefixArgs)+len(batch))
		args = append(args, fixedPrefixArgs...)
		for _, k := range batch {
			args = append(args, k)
		}
		if _, err := tx.ExecContext(ctx, prefix+placeholders+suffix, args...); err != nil {
			return fmt.Errorf("exec batch IN: %w", err)
		}
	}
	return nil
}

func scanUserPref(scanner interface{ Scan(dest ...any) error }) (UserPref, error) {
	var pref UserPref
	var alpha sql.NullFloat64
	var isAuto int
	var updatedAt int64
	if err := scanner.Scan(
		&pref.GuildID, &pref.UserID, &pref.Provider, &pref.VoiceID, &pref.StyleID,
		&pref.SpeedScale, &pref.PitchScale, &alpha, &isAuto, &updatedAt,
	); err != nil {
		return UserPref{}, err
	}
	if alpha.Valid {
		v := alpha.Float64
		pref.AlphaScale = &v
	}
	pref.IsAuto = isAuto != 0
	pref.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return pref, nil
}

func scanUserPrefRow(rows *sql.Rows) (UserPref, error) {
	pref, err := scanUserPref(rows)
	if err != nil {
		return UserPref{}, fmt.Errorf("scan guild user pref: %w", err)
	}
	return pref, nil
}

func userPrefWriteArgs(pref UserPref, now time.Time) []any {
	var alpha sql.NullFloat64
	if pref.AlphaScale != nil {
		alpha = sql.NullFloat64{Float64: *pref.AlphaScale, Valid: true}
	}
	return []any{
		pref.GuildID, pref.UserID, pref.Provider, pref.VoiceID, pref.StyleID,
		pref.SpeedScale, pref.PitchScale, alpha, boolToInt(pref.IsAuto), now.Unix(),
	}
}
