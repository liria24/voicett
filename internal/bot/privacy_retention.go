package bot

import (
	"context"
	"crypto/rand"
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

// ensurePrivacyHasher loads and caches the persistent HMAC-SHA256 hasher.
// When b.store != nil, transient DB failures NEVER cache an ephemeral random key (which would
// silently break blind-bans and corrupt feedback backfill); callers see nil and retry later.
// Ephemeral keys are only used in nil-store unit tests.
func (b *Bot) ensurePrivacyHasher(ctx context.Context) *store.PrivacyHasher {
	if b == nil {
		return nil
	}
	if h := b.privacyHasher.Load(); h != nil {
		return h
	}
	b.privacyMu.Lock()
	defer b.privacyMu.Unlock()
	if h := b.privacyHasher.Load(); h != nil {
		return h
	}

	if envHex := strings.TrimSpace(b.cfg.PrivacyHMACKey); envHex != "" {
		h, err := store.NewPrivacyHasherFromHex(envHex)
		if err == nil {
			b.privacyHasher.Store(h)
			return h
		}
		if b.logger != nil {
			// Log a static message so invalid bytes from the secret env var are never echoed.
			b.logger.Warn("invalid PRIVACY_HMAC_KEY format; falling back to persistent store key")
		}
	}

	if b.store != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		key, err := b.store.GetOrCreatePrivacyHMACKey(ctx, b.nowFn().UTC())
		if err != nil {
			if b.logger != nil {
				b.logger.Warn("failed to load persistent privacy HMAC key; will retry on next call", slog.Any("err", err))
			}
			return nil
		}
		h, hErr := store.NewPrivacyHasher(key)
		if hErr != nil {
			if b.logger != nil {
				b.logger.Warn("invalid persistent privacy HMAC key length", slog.Any("err", hErr))
			}
			return nil
		}
		b.privacyHasher.Store(h)
		return h
	}

	// Ephemeral process-local fallback for nil-store unit tests only so raw IDs are never leaked.
	ephemeral := make([]byte, 32)
	_, _ = rand.Read(ephemeral)
	h, _ := store.NewPrivacyHasher(ephemeral)
	b.privacyHasher.Store(h)
	return h
}

func (b *Bot) pseudonymizeDiscordGuild(guildID string) string {
	gid := strings.TrimSpace(guildID)
	if gid == "" {
		return ""
	}
	if store.IsPseudonymousKey(store.SubjectTypeDiscordGuild, gid) {
		return strings.ToLower(gid)
	}
	h := b.ensurePrivacyHasher(context.Background())
	if h == nil {
		return ""
	}
	return h.Hash(store.SubjectTypeDiscordGuild, gid)
}

func (b *Bot) pseudonymizeDiscordGuildID(guildID snowflake.ID) string {
	if guildID == 0 {
		return ""
	}
	return b.pseudonymizeDiscordGuild(guildID.String())
}

func (b *Bot) pseudonymizeDiscordUser(userID string) string {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return ""
	}
	if store.IsPseudonymousKey(store.SubjectTypeDiscordUser, uid) {
		return strings.ToLower(uid)
	}
	h := b.ensurePrivacyHasher(context.Background())
	if h == nil {
		return ""
	}
	return h.Hash(store.SubjectTypeDiscordUser, uid)
}

func (b *Bot) pseudonymizeDiscordUserID(userID snowflake.ID) string {
	if userID == 0 {
		return ""
	}
	return b.pseudonymizeDiscordUser(userID.String())
}

func (b *Bot) pseudonymizeStreamAccount(accountID string) string {
	aid := strings.TrimSpace(accountID)
	if aid == "" {
		return ""
	}
	if store.IsPseudonymousKey(store.SubjectTypeStreamAccount, aid) {
		return strings.ToLower(aid)
	}
	h := b.ensurePrivacyHasher(context.Background())
	if h == nil {
		return ""
	}
	return h.Hash(store.SubjectTypeStreamAccount, aid)
}

func (b *Bot) pseudonymizeStreamSource(platform, externalID string) string {
	h := b.ensurePrivacyHasher(context.Background())
	if h == nil {
		return ""
	}
	return h.HashStreamSubject(store.SubjectTypeStreamSource, platform, externalID)
}

func (b *Bot) pseudonymizeStreamViewer(platform, externalID string) string {
	h := b.ensurePrivacyHasher(context.Background())
	if h == nil {
		return ""
	}
	return h.HashStreamSubject(store.SubjectTypeStreamViewer, platform, externalID)
}

// preloadGuildDepartures caches pending guild_departures IDs once on startup so onGuildReady
// skips guilds with no pending departure in O(1) without spawning goroutines or SQLite writes.
func (b *Bot) preloadGuildDepartures(ctx context.Context) {
	if b == nil || b.store == nil {
		return
	}
	ids, err := b.store.ListGuildDepartureIDs(ctx)
	if err != nil {
		if b.logger != nil {
			b.logger.Warn("failed to preload guild departures", slog.Any("err", err))
		}
		return
	}
	m := make(map[string]struct{}, len(ids))
	for _, gid := range ids {
		if gid != "" {
			m[gid] = struct{}{}
		}
	}
	b.guildDeparturesMu.Lock()
	// Merge with any live onGuildLeave events that arrived before preload completed.
	for gid := range b.guildDepartures {
		m[gid] = struct{}{}
	}
	b.guildDepartures = m
	b.guildDeparturesLoaded = true
	b.guildDeparturesMu.Unlock()
}

// recordGuildDeparture tracks a guild leave in memory (bumping its generation counter to defeat
// any stale in-flight clear goroutine) and persists it for the 30-day retention grace period.
func (b *Bot) recordGuildDeparture(ctx context.Context, guildID snowflake.ID, now time.Time) {
	if b == nil || guildID == 0 || b.store == nil {
		return
	}
	gid := guildID.String()
	b.guildDeparturesMu.Lock()
	if b.guildDepartures == nil {
		b.guildDepartures = make(map[string]struct{})
	}
	if b.guildDepartureGen == nil {
		b.guildDepartureGen = make(map[string]uint64)
	}
	b.guildDepartureGen[gid]++
	b.guildDepartures[gid] = struct{}{}
	b.guildDeparturesMu.Unlock()

	if err := b.store.RecordGuildDeparture(ctx, gid, now); err != nil {
		if b.logger != nil {
			b.logger.Warn("failed to record guild departure for retention purge",
				slog.String("guild_key", b.pseudonymizeDiscordGuildID(guildID)),
				slog.Any("err", err),
			)
		}
		return
	}
	b.scheduleNextRetentionPurge(now.Add(store.GuildDepartureGracePeriod).Unix())
}

// clearGuildDepartureIfPresent cancels a pending post-departure purge only if guildID is tracked
// in guild_departures (or departures have not yet been preloaded). Uses a generation check so a
// stale clear cannot erase a fresher onGuildLeave record.
func (b *Bot) clearGuildDepartureIfPresent(guildID snowflake.ID, async bool) {
	if b == nil || guildID == 0 || b.store == nil {
		return
	}
	gid := guildID.String()
	b.guildDeparturesMu.Lock()
	if b.guildDeparturesLoaded {
		if _, pending := b.guildDepartures[gid]; !pending {
			b.guildDeparturesMu.Unlock()
			return
		}
	}
	gen := b.guildDepartureGen[gid]
	b.guildDeparturesMu.Unlock()

	doClear := func() {
		b.guildDeparturesMu.Lock()
		if b.guildDepartureGen[gid] != gen {
			b.guildDeparturesMu.Unlock()
			return
		}
		b.guildDeparturesMu.Unlock()

		cCtx, cCancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := b.store.ClearGuildDeparture(cCtx, gid)
		cCancel()
		if err != nil {
			if b.logger != nil {
				b.logger.Warn("failed to clear guild departure grace timer",
					slog.String("guild_key", b.pseudonymizeDiscordGuildID(guildID)),
					slog.Any("err", err),
				)
			}
			return
		}

		b.guildDeparturesMu.Lock()
		if b.guildDepartureGen[gid] == gen {
			delete(b.guildDepartures, gid)
		}
		b.guildDeparturesMu.Unlock()
	}

	if async {
		go doClear()
	} else {
		doClear()
	}
}

// initPrivacyAndRetention runs once on startup while SQLite is already warm:
// loads the persistent HMAC key, backfills any legacy plaintext feedback rows,
// loads the lock-free ban snapshot, preloads pending guild departures, and purges
// already-expired retention items.
func (b *Bot) initPrivacyAndRetention(ctx context.Context) {
	if b == nil {
		return
	}
	hasher := b.ensurePrivacyHasher(ctx)
	if b.store == nil {
		return
	}
	if hasher != nil {
		if n, err := b.store.BackfillPseudonymizeFeedback(ctx, hasher); err != nil {
			if b.logger != nil {
				b.logger.Warn("failed to backfill feedback pseudonymization", slog.Any("err", err))
			}
		} else if n > 0 && b.logger != nil {
			b.logger.Info("pseudonymized legacy feedback rows", slog.Int64("rows", n))
		}
	}
	b.loadModerationBans(ctx)
	b.runRetentionPurge(ctx)
	b.preloadGuildDepartures(ctx)
}

func (b *Bot) scheduleNextRetentionPurge(deadlineUnix int64) {
	if b == nil || deadlineUnix <= 0 {
		return
	}
	for {
		cur := b.nextRetentionPurgeUnix.Load()
		if cur > 0 && cur <= deadlineUnix {
			return
		}
		if b.nextRetentionPurgeUnix.CompareAndSwap(cur, deadlineUnix) {
			return
		}
	}
}

func (b *Bot) runRetentionPurgeIfDue(ctx context.Context) {
	if b == nil || b.store == nil {
		return
	}
	next := b.nextRetentionPurgeUnix.Load()
	if next <= 0 || b.nowFn().UTC().Unix() < next {
		return
	}
	b.runRetentionPurge(ctx)
}

func (b *Bot) runRetentionPurge(ctx context.Context) {
	if b == nil || b.store == nil {
		return
	}
	if !b.retentionPurgeMu.TryLock() {
		return
	}
	defer b.retentionPurgeMu.Unlock()

	now := b.nowFn().UTC()

	guildCutoff := now.Add(-store.GuildDepartureGracePeriod)
	purgedGuilds, err := b.store.PurgeDepartedGuilds(ctx, guildCutoff)
	if err != nil {
		if b.logger != nil {
			b.logger.Warn("failed to purge departed guilds", slog.Any("err", err))
		}
	} else if purgedGuilds > 0 {
		b.preloadGuildDepartures(ctx)
		b.invalidateAdminCache("guilds:")
		b.invalidateAdminCache("overview:")
		if b.logger != nil {
			b.logger.Info("purged departed guild data after grace period", slog.Int64("guilds", purgedGuilds))
		}
	}

	feedbackCutoff := now.Add(-store.ResolvedFeedbackRetentionPeriod)
	purgedFeedback, err := b.store.PruneResolvedFeedback(ctx, feedbackCutoff)
	if err != nil {
		if b.logger != nil {
			b.logger.Warn("failed to prune expired resolved feedback", slog.Any("err", err))
		}
	} else if purgedFeedback > 0 {
		b.invalidateAdminCache("feedback:")
		if b.logger != nil {
			b.logger.Info("pruned expired resolved feedback", slog.Int64("rows", purgedFeedback))
		}
	}

	prunedBans, err := b.store.PruneExpiredModerationBans(ctx, now)
	if err != nil {
		if b.logger != nil {
			b.logger.Warn("failed to prune expired moderation bans", slog.Any("err", err))
		}
	} else if prunedBans > 0 {
		b.loadModerationBans(ctx)
		b.invalidateAdminCache("bans:")
		if b.logger != nil {
			b.logger.Info("pruned expired moderation bans", slog.Int64("rows", prunedBans))
		}
	}

	b.recomputeNextRetentionPurge(ctx)
}

func (b *Bot) recomputeNextRetentionPurge(ctx context.Context) {
	if b == nil || b.store == nil {
		return
	}
	var earliest int64
	consider := func(ts time.Time) {
		u := ts.UTC().Unix()
		if u <= 0 {
			return
		}
		if earliest == 0 || u < earliest {
			earliest = u
		}
	}
	tsGuild, okGuild, errGuild := b.store.EarliestGuildDepartureTime(ctx)
	tsFb, okFb, errFb := b.store.EarliestResolvedFeedbackTime(ctx)
	tsBan, okBan, errBan := b.store.EarliestExpiringBanTime(ctx)
	if errGuild != nil || errFb != nil || errBan != nil {
		// Preserve existing next deadline on transient read error so no due purge is skipped.
		return
	}
	if okGuild {
		consider(tsGuild.Add(store.GuildDepartureGracePeriod))
	}
	if okFb {
		consider(tsFb.Add(store.ResolvedFeedbackRetentionPeriod))
	}
	if okBan {
		consider(tsBan)
	}
	b.nextRetentionPurgeUnix.Store(earliest)
}

func (b *Bot) helpLegalLinks() ttsui.HelpLinks {
	if b == nil {
		return ttsui.HelpLinks{}
	}
	return ttsui.HelpLinks{
		TermsURL:   b.publicURLWithPath("/terms"),
		PrivacyURL: b.publicURLWithPath("/privacy"),
	}
}
