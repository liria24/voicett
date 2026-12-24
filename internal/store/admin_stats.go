package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// PopularVoiceStat summarizes the most configured voice/style across user preferences.
type PopularVoiceStat struct {
	Provider    string `json:"provider"`
	VoiceID     string `json:"voice_id,omitempty"`
	StyleID     int    `json:"style_id,omitempty"`
	Label       string `json:"label"`
	UserCount   int64  `json:"user_count"`
	AutoCount   int64  `json:"auto_count"`
	ManualCount int64  `json:"manual_count"`
}

// AudioCacheStats summarizes current audio_cache.db storage utilization.
type AudioCacheStats struct {
	TotalBytes    int64 `json:"total_bytes"`
	WindowBytes   int64 `json:"window_bytes"`
	MainBytes     int64 `json:"main_bytes"`
	TotalEntries  int   `json:"total_entries"`
	WindowEntries int   `json:"window_entries"`
	MainEntries   int   `json:"main_entries"`
	MaxEntries    int   `json:"max_entries"`
}

// AdminStoreStats aggregates operational adoption statistics across voicett.db and audio_cache.db.
type AdminStoreStats struct {
	ConfiguredGuilds       int64              `json:"configured_guilds"`
	GuildDefaultProviders  map[string]int64   `json:"guild_default_providers"`
	AutoAssignGuilds       int64              `json:"auto_assign_guilds"`
	ReadVCMembersOnlyCount int64              `json:"read_vc_members_only_guilds"`
	AllowMemberDictCount   int64              `json:"allow_member_dict_guilds"`
	AutoReadTiVCount       int64              `json:"auto_read_tiv_guilds"`
	TotalUserPrefs         int64              `json:"total_user_prefs"`
	ManualUserPrefs        int64              `json:"manual_user_prefs"`
	AutoUserPrefs          int64              `json:"auto_user_prefs"`
	UserPrefProviders      map[string]int64   `json:"user_pref_providers"`
	TotalDictEntries       int64              `json:"total_dict_entries"`
	DictGuilds             int64              `json:"dict_guilds"`
	PopularVoices          []PopularVoiceStat `json:"popular_voices"`
	AudioCache             AudioCacheStats    `json:"audio_cache"`
}

// GuildAdminRecord combines per-guild configuration summary and dictionary count for admin tables.
type GuildAdminRecord struct {
	GuildID             string
	DefaultProvider     string
	AutoAssignVoice     bool
	ReadVCMembersOnly   bool
	AllowMemberDict     bool
	AutoReadTextInVoice bool
	DictCount           int64
	UserPrefCount       int64
	UpdatedAt           time.Time
}

// QueryAdminStoreStats computes read-only adoption and cache stats without touching writer locks.
func (s *Store) QueryAdminStoreStats(ctx context.Context) (AdminStoreStats, error) {
	stats := AdminStoreStats{
		GuildDefaultProviders: make(map[string]int64),
		UserPrefProviders:     make(map[string]int64),
		PopularVoices:         make([]PopularVoiceStat, 0),
	}

	// Single grouped scan over guild_settings computes totals, feature flags, and provider breakdown.
	gsRows, err := s.main.reader.QueryContext(ctx, `SELECT
		default_provider,
		COUNT(*),
		COALESCE(SUM(CASE WHEN auto_assign_voice != 0 THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN read_vc_members_only != 0 THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN allow_member_dict != 0 THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN auto_read_text_in_voice != 0 THEN 1 ELSE 0 END), 0)
		FROM guild_settings
		GROUP BY default_provider;`)
	if err != nil {
		return AdminStoreStats{}, fmt.Errorf("query guild_settings summary: %w", err)
	}
	func() {
		defer gsRows.Close()
		for gsRows.Next() {
			var (
				prov      string
				cnt       int64
				autoAsg   int64
				vcOnly    int64
				allowDict int64
				autoRead  int64
			)
			if scanErr := gsRows.Scan(&prov, &cnt, &autoAsg, &vcOnly, &allowDict, &autoRead); scanErr != nil {
				err = scanErr
				return
			}
			stats.ConfiguredGuilds += cnt
			stats.AutoAssignGuilds += autoAsg
			stats.ReadVCMembersOnlyCount += vcOnly
			stats.AllowMemberDictCount += allowDict
			stats.AutoReadTiVCount += autoRead
			stats.GuildDefaultProviders[prov] = cnt
		}
		err = gsRows.Err()
	}()
	if err != nil {
		return AdminStoreStats{}, fmt.Errorf("scan guild_settings summary: %w", err)
	}

	// Single covering-index scan over user_prefs (idx_user_prefs_provider_voice) computes totals & provider counts.
	upRows, err := s.main.reader.QueryContext(ctx, `SELECT
		provider,
		COUNT(*),
		COALESCE(SUM(CASE WHEN is_auto = 0 THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN is_auto != 0 THEN 1 ELSE 0 END), 0)
		FROM user_prefs
		GROUP BY provider;`)
	if err != nil {
		return AdminStoreStats{}, fmt.Errorf("query user_prefs summary: %w", err)
	}
	func() {
		defer upRows.Close()
		for upRows.Next() {
			var (
				prov   string
				cnt    int64
				manual int64
				auto   int64
			)
			if scanErr := upRows.Scan(&prov, &cnt, &manual, &auto); scanErr != nil {
				err = scanErr
				return
			}
			stats.TotalUserPrefs += cnt
			stats.ManualUserPrefs += manual
			stats.AutoUserPrefs += auto
			stats.UserPrefProviders[prov] = cnt
		}
		err = upRows.Err()
	}()
	if err != nil {
		return AdminStoreStats{}, fmt.Errorf("scan user_prefs summary: %w", err)
	}

	if err := s.main.reader.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(DISTINCT guild_id) FROM dict_entries;`).Scan(
		&stats.TotalDictEntries,
		&stats.DictGuilds,
	); err != nil {
		return AdminStoreStats{}, fmt.Errorf("query dict_entries summary: %w", err)
	}

	voiceRows, err := s.main.reader.QueryContext(ctx, `SELECT
		u.provider,
		CASE WHEN u.provider = 'voicevox' THEN '' ELSE u.voice_id END AS vid,
		CASE WHEN u.provider = 'voicevox' THEN u.style_id ELSE 0 END AS sid,
		COALESCE(sc.speaker_name, '') AS speaker_name,
		COALESCE(sc.style_name, '') AS style_name,
		COUNT(*) AS total_cnt,
		COALESCE(SUM(CASE WHEN u.is_auto != 0 THEN 1 ELSE 0 END), 0) AS auto_cnt,
		COALESCE(SUM(CASE WHEN u.is_auto = 0 THEN 1 ELSE 0 END), 0) AS manual_cnt
		FROM user_prefs u
		LEFT JOIN speaker_catalog sc ON u.provider = 'voicevox' AND u.style_id = sc.style_id
		GROUP BY u.provider, vid, sid
		ORDER BY total_cnt DESC, u.provider ASC
		LIMIT 10;`)
	if err != nil {
		return AdminStoreStats{}, fmt.Errorf("query popular voices: %w", err)
	}
	popular, err := collectRows(voiceRows, func(r *sql.Rows) (PopularVoiceStat, error) {
		var (
			pv          PopularVoiceStat
			speakerName string
			styleName   string
		)
		if err := r.Scan(&pv.Provider, &pv.VoiceID, &pv.StyleID, &speakerName, &styleName, &pv.UserCount, &pv.AutoCount, &pv.ManualCount); err != nil {
			return PopularVoiceStat{}, err
		}
		switch pv.Provider {
		case "voicevox":
			if speakerName != "" && styleName != "" {
				pv.Label = fmt.Sprintf("%s（%s）", speakerName, styleName)
			} else if speakerName != "" {
				pv.Label = speakerName
			} else {
				pv.Label = fmt.Sprintf("Style #%d", pv.StyleID)
			}
		default:
			if pv.VoiceID != "" {
				pv.Label = pv.VoiceID
			} else {
				pv.Label = pv.Provider
			}
		}
		return pv, nil
	})
	if err != nil {
		return AdminStoreStats{}, err
	}
	stats.PopularVoices = popular

	cacheStats, err := s.QueryAudioCacheStats(ctx)
	if err != nil {
		return AdminStoreStats{}, err
	}
	stats.AudioCache = cacheStats
	return stats, nil
}

// QueryAudioCacheStats returns O(1) cache_meta metrics from audio_cache.db.
func (s *Store) QueryAudioCacheStats(ctx context.Context) (AudioCacheStats, error) {
	var cs AudioCacheStats
	cs.MaxEntries = s.maxAudioCacheEntries
	if cs.MaxEntries <= 0 {
		cs.MaxEntries = MaxAudioCacheEntries
	}
	if err := s.waitCacheReady(ctx); err != nil {
		return cs, err
	}
	err := s.cache.reader.QueryRowContext(ctx,
		`SELECT total_bytes, window_bytes, total_entries, window_entries FROM cache_meta WHERE id = 1;`,
	).Scan(&cs.TotalBytes, &cs.WindowBytes, &cs.TotalEntries, &cs.WindowEntries)
	if errors.Is(err, sql.ErrNoRows) {
		return cs, nil
	}
	if err != nil {
		return AudioCacheStats{}, fmt.Errorf("query cache_meta: %w", err)
	}
	cs.MainBytes = max(int64(0), cs.TotalBytes-cs.WindowBytes)
	cs.MainEntries = max(0, cs.TotalEntries-cs.WindowEntries)
	return cs, nil
}

// ListGuildAdminRecords returns per-guild settings, dictionary count, and user pref count.
func (s *Store) ListGuildAdminRecords(ctx context.Context) (map[string]GuildAdminRecord, error) {
	out := make(map[string]GuildAdminRecord)

	rows, err := s.main.reader.QueryContext(ctx, `SELECT
		guild_id, default_provider, auto_assign_voice, read_vc_members_only,
		allow_member_dict, auto_read_text_in_voice, updated_at
		FROM guild_settings;`)
	if err != nil {
		return nil, fmt.Errorf("list guild_settings: %w", err)
	}
	settingsList, err := collectRows(rows, func(r *sql.Rows) (GuildAdminRecord, error) {
		var (
			rec        GuildAdminRecord
			autoAssign int
			vcOnly     int
			allowDict  int
			autoRead   int
			updatedAt  int64
		)
		if err := r.Scan(&rec.GuildID, &rec.DefaultProvider, &autoAssign, &vcOnly, &allowDict, &autoRead, &updatedAt); err != nil {
			return GuildAdminRecord{}, err
		}
		rec.AutoAssignVoice = autoAssign != 0
		rec.ReadVCMembersOnly = vcOnly != 0
		rec.AllowMemberDict = allowDict != 0
		rec.AutoReadTextInVoice = autoRead != 0
		rec.UpdatedAt = time.Unix(updatedAt, 0).UTC()
		return rec, nil
	})
	if err != nil {
		return nil, err
	}
	for _, rec := range settingsList {
		out[rec.GuildID] = rec
	}

	dictRows, err := s.main.reader.QueryContext(ctx, `SELECT guild_id, COUNT(*) FROM dict_entries GROUP BY guild_id;`)
	if err != nil {
		return nil, fmt.Errorf("count dict_entries by guild: %w", err)
	}
	if err := mergeGuildCounts(dictRows, out, func(rec *GuildAdminRecord, cnt int64) { rec.DictCount = cnt }); err != nil {
		return nil, err
	}

	prefRows, err := s.main.reader.QueryContext(ctx, `SELECT guild_id, COUNT(*) FROM user_prefs WHERE guild_id != '' GROUP BY guild_id;`)
	if err != nil {
		return nil, fmt.Errorf("count user_prefs by guild: %w", err)
	}
	if err := mergeGuildCounts(prefRows, out, func(rec *GuildAdminRecord, cnt int64) { rec.UserPrefCount = cnt }); err != nil {
		return nil, err
	}

	return out, nil
}

// ListKnownGuildIDs returns the union of guild IDs present in guild_settings, dict_entries,
// or user_prefs without loading full settings/count aggregates for every guild.
func (s *Store) ListKnownGuildIDs(ctx context.Context) ([]string, error) {
	rows, err := s.main.reader.QueryContext(ctx, `
		SELECT guild_id FROM guild_settings
		UNION
		SELECT DISTINCT guild_id FROM dict_entries
		UNION
		SELECT DISTINCT guild_id FROM user_prefs WHERE guild_id != '';`)
	if err != nil {
		return nil, fmt.Errorf("list known guild ids: %w", err)
	}
	return collectRows(rows, func(r *sql.Rows) (string, error) {
		var gid string
		if err := r.Scan(&gid); err != nil {
			return "", err
		}
		return gid, nil
	})
}

// ListGuildAdminRecordsForIDs returns per-guild settings, dictionary count, and user pref count
// restricted strictly to the requested guild IDs (O(len(guildIDs)) memory & scans).
func (s *Store) ListGuildAdminRecordsForIDs(ctx context.Context, guildIDs []string) (map[string]GuildAdminRecord, error) {
	out := make(map[string]GuildAdminRecord, len(guildIDs))
	if len(guildIDs) == 0 {
		return out, nil
	}

	const chunkSize = 200
	for start := 0; start < len(guildIDs); start += chunkSize {
		end := min(start+chunkSize, len(guildIDs))
		chunk := guildIDs[start:end]
		args := make([]any, len(chunk))
		placeholders := make([]string, len(chunk))
		for i, gid := range chunk {
			args[i] = gid
			placeholders[i] = "?"
		}
		inClause := strings.Join(placeholders, ", ")

		rows, err := s.main.reader.QueryContext(ctx, `SELECT
			guild_id, default_provider, auto_assign_voice, read_vc_members_only,
			allow_member_dict, auto_read_text_in_voice, updated_at
			FROM guild_settings
			WHERE guild_id IN (`+inClause+`);`, args...)
		if err != nil {
			return nil, fmt.Errorf("list guild_settings by ids: %w", err)
		}
		settingsList, err := collectRows(rows, func(r *sql.Rows) (GuildAdminRecord, error) {
			var (
				rec        GuildAdminRecord
				autoAssign int
				vcOnly     int
				allowDict  int
				autoRead   int
				updatedAt  int64
			)
			if err := r.Scan(&rec.GuildID, &rec.DefaultProvider, &autoAssign, &vcOnly, &allowDict, &autoRead, &updatedAt); err != nil {
				return GuildAdminRecord{}, err
			}
			rec.AutoAssignVoice = autoAssign != 0
			rec.ReadVCMembersOnly = vcOnly != 0
			rec.AllowMemberDict = allowDict != 0
			rec.AutoReadTextInVoice = autoRead != 0
			rec.UpdatedAt = time.Unix(updatedAt, 0).UTC()
			return rec, nil
		})
		if err != nil {
			return nil, err
		}
		for _, rec := range settingsList {
			out[rec.GuildID] = rec
		}

		dictRows, err := s.main.reader.QueryContext(ctx, `SELECT guild_id, COUNT(*)
			FROM dict_entries
			WHERE guild_id IN (`+inClause+`)
			GROUP BY guild_id;`, args...)
		if err != nil {
			return nil, fmt.Errorf("count dict_entries by guild ids: %w", err)
		}
		if err := mergeGuildCounts(dictRows, out, func(rec *GuildAdminRecord, cnt int64) { rec.DictCount = cnt }); err != nil {
			return nil, err
		}

		prefRows, err := s.main.reader.QueryContext(ctx, `SELECT guild_id, COUNT(*)
			FROM user_prefs
			WHERE guild_id IN (`+inClause+`)
			GROUP BY guild_id;`, args...)
		if err != nil {
			return nil, fmt.Errorf("count user_prefs by guild ids: %w", err)
		}
		if err := mergeGuildCounts(prefRows, out, func(rec *GuildAdminRecord, cnt int64) { rec.UserPrefCount = cnt }); err != nil {
			return nil, err
		}
	}

	return out, nil
}

func mergeGuildCounts(rows *sql.Rows, dst map[string]GuildAdminRecord, assign func(*GuildAdminRecord, int64)) error {
	defer rows.Close()
	for rows.Next() {
		var (
			guildID string
			count   int64
		)
		if err := rows.Scan(&guildID, &count); err != nil {
			return err
		}
		rec := dst[guildID]
		if rec.GuildID == "" {
			rec.GuildID = guildID
			rec.DefaultProvider = "voicevox"
			rec.AllowMemberDict = true
			rec.AutoReadTextInVoice = true
		}
		assign(&rec, count)
		dst[guildID] = rec
	}
	return rows.Err()
}
