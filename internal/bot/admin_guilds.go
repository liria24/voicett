package bot

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

// AdminGuildItem summarizes operational activity and settings for one Discord guild
// using only a keyed pseudonymous identifier (zero guild names, icons, or raw Snowflake IDs).
type AdminGuildItem struct {
	GuildKey            string  `json:"guild_key"`
	Banned              bool    `json:"banned,omitempty"`
	MemberCount         int     `json:"member_count"`
	ActiveVC            bool    `json:"active_vc"`
	DefaultProvider     string  `json:"default_provider"`
	AutoAssignVoice     bool    `json:"auto_assign_voice"`
	ReadVCMembersOnly   bool    `json:"read_vc_members_only"`
	AllowMemberDict     bool    `json:"allow_member_dict"`
	AutoReadTextInVoice bool    `json:"auto_read_text_in_voice"`
	DictCount           int64   `json:"dict_count"`
	UserPrefCount       int64   `json:"user_pref_count"`
	Requests            int64   `json:"requests"`
	CacheHits           int64   `json:"cache_hits"`
	CacheHitRate        float64 `json:"cache_hit_rate"`
	Errors              int64   `json:"errors"`
	AudioMsSum          int64   `json:"audio_ms_sum"`
	ActiveVCSeconds     int64   `json:"active_vc_seconds"`
	LastActiveDay       string  `json:"last_active_day,omitempty"`
}

// AdminGuildsResponse is served by OIDC-protected GET /v1/admin/guilds.
type AdminGuildsResponse struct {
	Timestamp   string           `json:"timestamp"`
	Range       string           `json:"range"`
	TotalGuilds int              `json:"total_guilds"`
	Guilds      []AdminGuildItem `json:"guilds"`
}

// AdminGuildsSnapshot combines pseudonymized guild identifiers, settings/dict counts, and privacy-safe usage rollups.
func (b *Bot) AdminGuildsSnapshot(ctx context.Context, rangeParam string, limit int) (AdminGuildsResponse, error) {
	b.runRetentionPurgeIfDue(ctx)
	now := b.nowFn().UTC()
	since, normalized := resolveRangeWindow(now, rangeParam)
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	usageList, err := b.telemetry.GuildUsageSince(ctx, since)
	if err != nil {
		return AdminGuildsResponse{}, err
	}
	usageByGuild := make(map[string]store.GuildUsageAggregate, len(usageList))
	for _, u := range usageList {
		usageByGuild[u.GuildID] = u
	}

	activeSet := make(map[string]struct{})
	for _, s := range b.pipeline.ActiveSessions() {
		activeSet[s.GuildID.String()] = struct{}{}
	}

	// Collect candidate guild IDs first and sort strictly on activity criteria before loading
	// per-guild settings/dict/user_prefs counts for only the top `limit` winners.
	metaByID := b.guildMeta.SnapshotByIDString()
	guildIDSet := make(map[string]struct{}, len(metaByID))
	for gid := range metaByID {
		guildIDSet[gid] = struct{}{}
	}
	if b.store != nil {
		knownIDs, idErr := b.store.ListKnownGuildIDs(ctx)
		if idErr != nil {
			return AdminGuildsResponse{}, idErr
		}
		for _, gid := range knownIDs {
			guildIDSet[gid] = struct{}{}
		}
	}
	for gid := range usageByGuild {
		guildIDSet[gid] = struct{}{}
	}
	for gid := range activeSet {
		guildIDSet[gid] = struct{}{}
	}

	type guildCandidate struct {
		guildID         string
		guildKey        string
		activeVC        bool
		requests        int64
		activeVCSeconds int64
	}
	candidates := make([]guildCandidate, 0, len(guildIDSet))
	for gid := range guildIDSet {
		usage := usageByGuild[gid]
		_, isActive := activeSet[gid]
		candidates = append(candidates, guildCandidate{
			guildID:         gid,
			guildKey:        b.pseudonymizeDiscordGuild(gid),
			activeVC:        isActive,
			requests:        usage.Requests,
			activeVCSeconds: usage.ActiveVCSeconds,
		})
	}
	slices.SortFunc(candidates, func(a, b guildCandidate) int {
		if a.activeVC != b.activeVC {
			if a.activeVC {
				return -1
			}
			return 1
		}
		if a.requests != b.requests {
			if a.requests > b.requests {
				return -1
			}
			return 1
		}
		if a.activeVCSeconds != b.activeVCSeconds {
			if a.activeVCSeconds > b.activeVCSeconds {
				return -1
			}
			return 1
		}
		return strings.Compare(a.guildKey, b.guildKey)
	})

	total := len(candidates)
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	selectedIDs := make([]string, len(candidates))
	for i, c := range candidates {
		selectedIDs[i] = c.guildID
	}

	var records map[string]store.GuildAdminRecord
	if b.store != nil {
		records, err = b.store.ListGuildAdminRecordsForIDs(ctx, selectedIDs)
		if err != nil {
			return AdminGuildsResponse{}, err
		}
	} else {
		records = make(map[string]store.GuildAdminRecord)
	}

	items := make([]AdminGuildItem, 0, len(candidates))
	for _, cand := range candidates {
		gid := cand.guildID
		meta := metaByID[gid]
		rec, hasRec := records[gid]
		if !hasRec {
			rec = store.GuildAdminRecord{
				GuildID:             gid,
				DefaultProvider:     speech.DefaultProvider,
				AllowMemberDict:     true,
				AutoReadTextInVoice: true,
			}
		}
		usage := usageByGuild[gid]
		hitRate := 0.0
		if usage.Requests > 0 {
			hitRate = math.Round((float64(usage.CacheHits)/float64(usage.Requests))*1000) / 1000
		}
		items = append(items, AdminGuildItem{
			GuildKey:            cand.guildKey,
			Banned:              b.isSubjectKeyBanned(store.SubjectTypeDiscordGuild, cand.guildKey, ""),
			MemberCount:         meta.MemberCount,
			ActiveVC:            cand.activeVC,
			DefaultProvider:     rec.DefaultProvider,
			AutoAssignVoice:     rec.AutoAssignVoice,
			ReadVCMembersOnly:   rec.ReadVCMembersOnly,
			AllowMemberDict:     rec.AllowMemberDict,
			AutoReadTextInVoice: rec.AutoReadTextInVoice,
			DictCount:           rec.DictCount,
			UserPrefCount:       rec.UserPrefCount,
			Requests:            usage.Requests,
			CacheHits:           usage.CacheHits,
			CacheHitRate:        hitRate,
			Errors:              usage.Errors,
			AudioMsSum:          usage.AudioMsSum,
			ActiveVCSeconds:     usage.ActiveVCSeconds,
			LastActiveDay:       usage.LastActiveDay,
		})
	}

	return AdminGuildsResponse{
		Timestamp:   now.Format(time.RFC3339),
		Range:       normalized,
		TotalGuilds: total,
		Guilds:      items,
	}, nil
}
