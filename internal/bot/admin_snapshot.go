package bot

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/security"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

// AdminOwnersResponse is served by OIDC-protected GET /v1/admin/owners.
type AdminOwnersResponse struct {
	Timestamp     string   `json:"timestamp"`
	ApplicationID string   `json:"application_id,omitempty"`
	OwnerIDs      []string `json:"owner_ids"`
	Synced        bool     `json:"synced"`
}

// ActiveVCSessionInfo describes a currently connected VC session for admin observability
// using only keyed pseudonymous guild identifiers (zero guild names, icons, or channel IDs).
type ActiveVCSessionInfo struct {
	GuildKey        string `json:"guild_key"`
	Banned          bool   `json:"banned,omitempty"`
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
	BotPresence        *BotPresencePayload      `json:"bot_presence,omitempty"`
	TotalGuilds        int                      `json:"total_guilds"`
	ActiveGuilds24h    int                      `json:"active_guilds_24h"`
	ActiveGuilds7d     int                      `json:"active_guilds_7d"`
	Usage30d           *UsageTotals30d          `json:"usage_30d,omitempty"`
	ChibiLoaded        bool                     `json:"chibi_loaded"`
	AudioCacheMaxBytes int64                    `json:"audio_cache_max_bytes"`
	Telemetry          speech.TelemetryResponse `json:"telemetry"`
	ActiveLiveSessions int                      `json:"active_live_sessions"`
	ActiveSessions     []ActiveVCSessionInfo    `json:"active_sessions"`
	Store              store.AdminStoreStats    `json:"store"`
}

// AdminTimeSeriesResponse is served by OIDC-protected GET /v1/admin/timeseries.
type AdminTimeSeriesResponse struct {
	Timestamp string                       `json:"timestamp"`
	Range     string                       `json:"range"`
	Buckets   []speech.TelemetryTimeBucket `json:"buckets"`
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
		guildKey := b.pseudonymizeDiscordGuildID(s.GuildID)
		joinedAtStr := ""
		var durSec int64
		if !s.JoinedAt.IsZero() {
			joinedAtStr = s.JoinedAt.UTC().Format(time.RFC3339)
			durSec = max(int64(0), int64(now.Sub(s.JoinedAt.UTC()).Seconds()))
		}
		activeSessions = append(activeSessions, ActiveVCSessionInfo{
			GuildKey:        guildKey,
			Banned:          b.isSubjectKeyBanned(store.SubjectTypeDiscordGuild, guildKey, ""),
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
		return strings.Compare(a.GuildKey, b.GuildKey)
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

	activeLiveSessions := 0
	if b.coordinator != nil {
		activeLiveSessions = b.coordinator.Snapshot().AudibleStreams
	}

	return AdminOverviewResponse{
		Timestamp:        now.Format(time.RFC3339),
		StartedAt:        b.startedAt.UTC().Format(time.RFC3339),
		UptimeSeconds:    max(int64(0), int64(now.Sub(b.startedAt.UTC()).Seconds())),
		DiscordConnected: discordConnected,
		ApplicationID:    appIDStr,
		BotPresence:      b.currentPresencePayload(ctx),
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
		ActiveLiveSessions: activeLiveSessions,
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
