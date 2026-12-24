package bot

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/security"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

var (
	// ErrFeedbackNotFound reports that no feedback item matched the requested ID.
	ErrFeedbackNotFound = errors.New("feedback not found")
	// ErrInvalidFeedbackStatus reports that the requested status is not open or resolved.
	ErrInvalidFeedbackStatus = errors.New("invalid feedback status")
)

// AdminOwnersResponse is served by OIDC-protected GET /v1/admin/owners.
type AdminOwnersResponse struct {
	Timestamp     string   `json:"timestamp"`
	ApplicationID string   `json:"application_id,omitempty"`
	OwnerIDs      []string `json:"owner_ids"`
	Synced        bool     `json:"synced"`
}

// ActiveVCSessionInfo describes a currently connected VC session for admin observability.
type ActiveVCSessionInfo struct {
	GuildID         string `json:"guild_id"`
	GuildName       string `json:"guild_name"`
	GuildIconURL    string `json:"guild_icon_url,omitempty"`
	VoiceChannelID  string `json:"voice_channel_id"`
	TextChannelID   string `json:"text_channel_id"`
	MemberCount     int    `json:"member_count"`
	QueueDepth      int    `json:"queue_depth"`
	AutoReadVCChat  bool   `json:"auto_read_vc_chat"`
	JoinedAt        string `json:"joined_at,omitempty"`
	DurationSeconds int64  `json:"duration_seconds"`
}

// UsageTotals30d carries lightweight 30-day scalar usage totals for cost-per-unit metrics
// without requiring a full /v1/admin/guilds?limit=200 payload fetch.
type UsageTotals30d struct {
	Requests        int64 `json:"requests"`
	ActiveVCSeconds int64 `json:"active_vc_seconds"`
}

// AdminOverviewResponse is served by OIDC-protected GET /v1/admin/overview.
type AdminOverviewResponse struct {
	Timestamp          string                   `json:"timestamp"`
	StartedAt          string                   `json:"started_at"`
	UptimeSeconds      int64                    `json:"uptime_seconds"`
	DiscordConnected   bool                     `json:"discord_connected"`
	ApplicationID      string                   `json:"application_id,omitempty"`
	TotalGuilds        int                      `json:"total_guilds"`
	ActiveGuilds24h    int                      `json:"active_guilds_24h"`
	ActiveGuilds7d     int                      `json:"active_guilds_7d"`
	Usage30d           *UsageTotals30d          `json:"usage_30d,omitempty"`
	ChibiLoaded        bool                     `json:"chibi_loaded"`
	AudioCacheMaxBytes int64                    `json:"audio_cache_max_bytes"`
	Telemetry          speech.TelemetryResponse `json:"telemetry"`
	ActiveSessions     []ActiveVCSessionInfo    `json:"active_sessions"`
	Store              store.AdminStoreStats    `json:"store"`
}

// AdminTimeSeriesResponse is served by OIDC-protected GET /v1/admin/timeseries.
type AdminTimeSeriesResponse struct {
	Timestamp string                       `json:"timestamp"`
	Range     string                       `json:"range"`
	Buckets   []speech.TelemetryTimeBucket `json:"buckets"`
}

// AdminGuildItem summarizes operational activity and settings for one Discord guild.
type AdminGuildItem struct {
	GuildID             string  `json:"guild_id"`
	Name                string  `json:"name"`
	IconURL             string  `json:"icon_url,omitempty"`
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

// AdminFeedbackItem represents one Discord user feedback submission for the web admin console.
type AdminFeedbackItem struct {
	ID         int64  `json:"id"`
	Category   string `json:"category"`
	Message    string `json:"message"`
	Status     string `json:"status"`
	GuildID    string `json:"guild_id"`
	GuildName  string `json:"guild_name"`
	UserID     string `json:"user_id"`
	UserName   string `json:"user_name"`
	CreatedAt  string `json:"created_at"`
	ResolvedAt string `json:"resolved_at,omitempty"`
}

// AdminFeedbackListResponse is served by OIDC-protected GET /v1/admin/feedback.
type AdminFeedbackListResponse struct {
	Timestamp string               `json:"timestamp"`
	Status    string               `json:"status"`
	Counts    store.FeedbackCounts `json:"counts"`
	Items     []AdminFeedbackItem  `json:"items"`
}

// AdminFeedbackUpdateResponse is served by OIDC-protected PATCH /v1/admin/feedback/{id}.
type AdminFeedbackUpdateResponse struct {
	Timestamp string               `json:"timestamp"`
	Item      AdminFeedbackItem    `json:"item"`
	Counts    store.FeedbackCounts `json:"counts"`
}

// AdminOwnersSnapshot returns current Discord Application Owner / Team Admin snowflake IDs.
func (b *Bot) AdminOwnersSnapshot(_ context.Context) (AdminOwnersResponse, error) {
	now := b.nowFn().UTC()
	ids := b.authz.OwnerIDs()
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != 0 {
			out = append(out, id.String())
		}
	}
	slices.Sort(out)

	appID := snowflake.ID(b.appID.Load())
	synced := b.appSynced.Load()

	appIDStr := ""
	if appID != 0 {
		appIDStr = appID.String()
	}
	return AdminOwnersResponse{
		Timestamp:     now.Format(time.RFC3339),
		ApplicationID: appIDStr,
		OwnerIDs:      out,
		Synced:        synced,
	}, nil
}

// AdminOverviewSnapshot builds a sleep-safe operational overview for the web admin dashboard.
func (b *Bot) AdminOverviewSnapshot(ctx context.Context) (AdminOverviewResponse, error) {
	now := b.nowFn().UTC()
	telSnap, err := b.SampleAndTelemetrySnapshot(ctx)
	if err != nil {
		return AdminOverviewResponse{}, err
	}

	var storeStats store.AdminStoreStats
	if b.store != nil {
		storeStats, err = b.store.QueryAdminStoreStats(ctx)
		if err != nil {
			return AdminOverviewResponse{}, err
		}
	} else {
		storeStats = store.AdminStoreStats{
			GuildDefaultProviders: make(map[string]int64),
			UserPrefProviders:     make(map[string]int64),
			PopularVoices:         make([]store.PopularVoiceStat, 0),
		}
	}

	activityOverview, err := b.telemetry.GuildActivityOverview(ctx, now)
	if err != nil {
		return AdminOverviewResponse{}, err
	}

	activeSnaps := b.pipeline.ActiveSessions()
	activeSessions := make([]ActiveVCSessionInfo, 0, len(activeSnaps))
	for _, s := range activeSnaps {
		meta, _ := b.guildMeta.Get(s.GuildID)
		name := meta.Name
		if strings.TrimSpace(name) == "" {
			name = s.GuildID.String()
		}
		joinedAtStr := ""
		var durSec int64
		if !s.JoinedAt.IsZero() {
			joinedAtStr = s.JoinedAt.UTC().Format(time.RFC3339)
			durSec = max(int64(0), int64(now.Sub(s.JoinedAt.UTC()).Seconds()))
		}
		activeSessions = append(activeSessions, ActiveVCSessionInfo{
			GuildID:         s.GuildID.String(),
			GuildName:       name,
			GuildIconURL:    meta.IconURL,
			VoiceChannelID:  s.VoiceChannelID.String(),
			TextChannelID:   s.TextChannelID.String(),
			MemberCount:     s.MemberCount,
			QueueDepth:      s.QueueDepth,
			AutoReadVCChat:  s.AutoReadVCChat,
			JoinedAt:        joinedAtStr,
			DurationSeconds: durSec,
		})
	}
	slices.SortFunc(activeSessions, func(a, b ActiveVCSessionInfo) int {
		if a.DurationSeconds != b.DurationSeconds {
			if a.DurationSeconds > b.DurationSeconds {
				return -1
			}
			return 1
		}
		return strings.Compare(a.GuildID, b.GuildID)
	})

	appID := snowflake.ID(b.appID.Load())
	discordConnected := b.clientReady.Load() && b.healthy.Load()
	appIDStr := ""
	if appID != 0 {
		appIDStr = appID.String()
	}

	totalGuilds := b.guildMeta.Count()
	if int(storeStats.ConfiguredGuilds) > totalGuilds {
		totalGuilds = int(storeStats.ConfiguredGuilds)
	}

	return AdminOverviewResponse{
		Timestamp:        now.Format(time.RFC3339),
		StartedAt:        b.startedAt.UTC().Format(time.RFC3339),
		UptimeSeconds:    max(int64(0), int64(now.Sub(b.startedAt.UTC()).Seconds())),
		DiscordConnected: discordConnected,
		ApplicationID:    appIDStr,
		TotalGuilds:      totalGuilds,
		ActiveGuilds24h:  activityOverview.ActiveGuilds24h,
		ActiveGuilds7d:   activityOverview.ActiveGuilds7d,
		Usage30d: &UsageTotals30d{
			Requests:        activityOverview.Requests30d,
			ActiveVCSeconds: activityOverview.ActiveVCSeconds30,
		},
		ChibiLoaded:        b.chibi != nil && b.chibi.IsLoaded(),
		AudioCacheMaxBytes: speech.DefaultTTSCacheMaxBytes,
		Telemetry:          telSnap,
		ActiveSessions:     activeSessions,
		Store:              storeStats,
	}, nil
}

// AdminTimeSeriesSnapshot returns hourly rollup buckets over the requested range (24h, 7d, 30d).
func (b *Bot) AdminTimeSeriesSnapshot(ctx context.Context, rangeParam string) (AdminTimeSeriesResponse, error) {
	now := b.nowFn().UTC()
	since, normalized := resolveRangeWindow(now, rangeParam)
	buckets, err := b.telemetry.TimeSeries(ctx, since)
	if err != nil {
		return AdminTimeSeriesResponse{}, err
	}
	return AdminTimeSeriesResponse{
		Timestamp: now.Format(time.RFC3339),
		Range:     normalized,
		Buckets:   buckets,
	}, nil
}

// AdminGuildsSnapshot combines live guild metadata, settings/dict counts, and privacy-safe usage rollups.
func (b *Bot) AdminGuildsSnapshot(ctx context.Context, rangeParam string, limit int) (AdminGuildsResponse, error) {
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
	guildIDSet := make(map[string]struct{})
	for _, m := range b.guildMeta.All() {
		guildIDSet[m.ID.String()] = struct{}{}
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
		return strings.Compare(a.guildID, b.guildID)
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
		var meta GuildMeta
		if parsed, err := snowflake.Parse(gid); err == nil {
			meta, _ = b.guildMeta.Get(parsed)
		}
		name := strings.TrimSpace(meta.Name)
		if name == "" {
			name = gid
		}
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
			GuildID:             gid,
			Name:                name,
			IconURL:             meta.IconURL,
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

func resolveRangeWindow(now time.Time, rangeParam string) (time.Time, string) {
	switch strings.ToLower(strings.TrimSpace(rangeParam)) {
	case "7d":
		return now.Add(-7 * 24 * time.Hour), "7d"
	case "30d":
		return now.Add(-30 * 24 * time.Hour), "30d"
	default:
		return now.Add(-24 * time.Hour), "24h"
	}
}

func normalizeFeedbackFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case store.FeedbackStatusOpen:
		return store.FeedbackStatusOpen
	case store.FeedbackStatusResolved:
		return store.FeedbackStatusResolved
	default:
		return "all"
	}
}

func (b *Bot) toAdminFeedbackItem(ent store.FeedbackEntry) AdminFeedbackItem {
	guildName := strings.TrimSpace(ent.GuildName)
	if guildName == "" {
		if parsed, err := snowflake.Parse(ent.GuildID); err == nil {
			if meta, ok := b.guildMeta.Get(parsed); ok {
				guildName = strings.TrimSpace(meta.Name)
			}
		}
	}
	if guildName == "" {
		guildName = ent.GuildID
	}
	userName := strings.TrimSpace(ent.UserName)
	if userName == "" {
		userName = ent.UserID
	}
	resolvedAt := ""
	if ent.ResolvedAt != nil && !ent.ResolvedAt.IsZero() {
		resolvedAt = ent.ResolvedAt.UTC().Format(time.RFC3339)
	}
	return AdminFeedbackItem{
		ID:         ent.ID,
		Category:   ent.Category,
		Message:    ent.Message,
		Status:     ent.Status,
		GuildID:    ent.GuildID,
		GuildName:  guildName,
		UserID:     ent.UserID,
		UserName:   userName,
		CreatedAt:  ent.CreatedAt.UTC().Format(time.RFC3339),
		ResolvedAt: resolvedAt,
	}
}

// AdminListFeedback returns persisted Discord user feedback for the admin console.
func (b *Bot) AdminListFeedback(ctx context.Context, statusParam string, limit int) (AdminFeedbackListResponse, error) {
	now := b.nowFn().UTC()
	filter := normalizeFeedbackFilter(statusParam)
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}

	if b.store == nil {
		return AdminFeedbackListResponse{
			Timestamp: now.Format(time.RFC3339),
			Status:    filter,
			Items:     make([]AdminFeedbackItem, 0),
		}, nil
	}

	entries, counts, err := b.store.ListFeedback(ctx, filter, limit)
	if err != nil {
		return AdminFeedbackListResponse{}, err
	}
	items := make([]AdminFeedbackItem, 0, len(entries))
	for _, ent := range entries {
		items = append(items, b.toAdminFeedbackItem(ent))
	}
	return AdminFeedbackListResponse{
		Timestamp: now.Format(time.RFC3339),
		Status:    filter,
		Counts:    counts,
		Items:     items,
	}, nil
}

// AdminUpdateFeedbackStatus toggles one feedback entry between open and resolved.
func (b *Bot) AdminUpdateFeedbackStatus(ctx context.Context, id int64, status string) (AdminFeedbackUpdateResponse, error) {
	now := b.nowFn().UTC()
	if id <= 0 {
		return AdminFeedbackUpdateResponse{}, ErrFeedbackNotFound
	}
	normStatus, ok := store.NormalizeFeedbackStatus(status)
	if !ok {
		return AdminFeedbackUpdateResponse{}, ErrInvalidFeedbackStatus
	}
	if b.store == nil {
		return AdminFeedbackUpdateResponse{}, ErrFeedbackNotFound
	}
	updated, err := b.store.UpdateFeedbackStatus(ctx, id, normStatus, now)
	if err != nil {
		return AdminFeedbackUpdateResponse{}, err
	}
	if updated == nil {
		return AdminFeedbackUpdateResponse{}, ErrFeedbackNotFound
	}
	counts, err := b.store.CountFeedback(ctx)
	if err != nil {
		return AdminFeedbackUpdateResponse{}, err
	}
	return AdminFeedbackUpdateResponse{
		Timestamp: now.Format(time.RFC3339),
		Item:      b.toAdminFeedbackItem(*updated),
		Counts:    counts,
	}, nil
}

// AdminSecuritySnapshot returns sleep-safe process-lifetime security counters and recent events.
func (b *Bot) AdminSecuritySnapshot(_ context.Context) (security.Snapshot, error) {
	if b.security == nil {
		return security.Snapshot{
			Timestamp:    b.nowFn().UTC().Format(time.RFC3339),
			StartedAt:    b.startedAt.UTC().Format(time.RFC3339),
			RecentEvents: make([]security.Event, 0),
		}, nil
	}
	return b.security.Snapshot(), nil
}
