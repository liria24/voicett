package bot

import (
	"container/list"
	"context"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

const (
	speakerPredictorMaxGuilds        = 256
	speakerPredictorMaxUsersPerGuild = 64
	speakerActivityHalfLife          = 7 * 24 * time.Hour
	speakerActivityRecentWindow      = 24 * time.Hour
	speakerActivityMaxEWMA           = 50.0
)

type vcMemberVoiceState struct {
	UserID   snowflake.ID
	SelfMute bool
	Mute     bool
	SelfDeaf bool
	Deaf     bool
}

type speakerCandidate struct {
	UserID snowflake.ID
	Score  float64
	Req    speech.SynthesisRequest
	Source string
}

type speakerActivityEntry struct {
	ewmaScore      float64
	utteranceCount int64
	lastUsedAt     time.Time
}

type guildActivityCacheEntry struct {
	guildID string
	loaded  bool
	users   map[string]*speakerActivityEntry
	elem    *list.Element
}

type dirtyActivityKey struct {
	guildID string
	userID  string
}

type speakerPredictor struct {
	store  store.SpeakerActivityStore
	nowFn  func() time.Time
	logger *slog.Logger

	mu     sync.Mutex
	guilds map[string]*guildActivityCacheEntry
	lru    *list.List
	dirty  map[dirtyActivityKey]store.UserTTSActivity
}

func newSpeakerPredictor(st store.SpeakerActivityStore, nowFn func() time.Time, logger *slog.Logger) *speakerPredictor {
	if nowFn == nil {
		nowFn = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &speakerPredictor{
		store:  st,
		nowFn:  nowFn,
		logger: logger.With(slog.String("component", "speaker-predictor")),
		guilds: make(map[string]*guildActivityCacheEntry),
		lru:    list.New(),
		dirty:  make(map[dirtyActivityKey]store.UserTTSActivity),
	}
}

func decayedEWMAScore(score float64, lastUsed, now time.Time) float64 {
	if score <= 0 {
		return 0
	}
	if lastUsed.IsZero() || !now.After(lastUsed) {
		return score
	}
	elapsed := now.Sub(lastUsed)
	return score * math.Pow(0.5, float64(elapsed)/float64(speakerActivityHalfLife))
}

func (p *speakerPredictor) getOrCreateGuildLocked(guildID string) *guildActivityCacheEntry {
	if g, ok := p.guilds[guildID]; ok {
		p.lru.MoveToFront(g.elem)
		return g
	}
	g := &guildActivityCacheEntry{
		guildID: guildID,
		users:   make(map[string]*speakerActivityEntry),
	}
	g.elem = p.lru.PushFront(g)
	p.guilds[guildID] = g
	p.evictOverflowGuildsLocked()
	return g
}

func (p *speakerPredictor) evictOverflowGuildsLocked() {
	for len(p.guilds) > speakerPredictorMaxGuilds {
		back := p.lru.Back()
		if back == nil {
			return
		}
		g := back.Value.(*guildActivityCacheEntry)
		p.lru.Remove(back)
		delete(p.guilds, g.guildID)
	}
}

func (p *speakerPredictor) trimGuildUsersLocked(g *guildActivityCacheEntry, now time.Time) {
	for len(g.users) > speakerPredictorMaxUsersPerGuild {
		var (
			victimID    string
			victimScore = math.Inf(1)
			victimTime  time.Time
		)
		for uid, entry := range g.users {
			sc := decayedEWMAScore(entry.ewmaScore, entry.lastUsedAt, now)
			if victimID == "" || sc < victimScore || (sc == victimScore && entry.lastUsedAt.Before(victimTime)) {
				victimID = uid
				victimScore = sc
				victimTime = entry.lastUsedAt
			}
		}
		if victimID == "" {
			return
		}
		delete(g.users, victimID)
	}
}

// EnsureGuildLoaded lazily loads persisted speaker activity for guildID at most once per LRU residency.
func (p *speakerPredictor) EnsureGuildLoaded(ctx context.Context, guildID string) {
	if p == nil || guildID == "" {
		return
	}
	p.mu.Lock()
	if g, ok := p.guilds[guildID]; ok && g.loaded {
		p.lru.MoveToFront(g.elem)
		p.mu.Unlock()
		return
	}
	st := p.store
	p.mu.Unlock()

	if st == nil {
		p.mu.Lock()
		g := p.getOrCreateGuildLocked(guildID)
		g.loaded = true
		p.mu.Unlock()
		return
	}

	rows, err := st.ListGuildUserTTSActivity(ctx, guildID, speakerPredictorMaxUsersPerGuild)
	if err != nil {
		p.logger.Debug("failed to load guild speaker activity", slog.String("guild_id", guildID), slog.Any("err", err))
		return
	}

	now := p.nowFn().UTC()
	p.mu.Lock()
	g := p.getOrCreateGuildLocked(guildID)
	for _, r := range rows {
		if existing, ok := g.users[r.UserID]; ok {
			// Keep newer in-memory updates if RecordUsage raced with initial load.
			if !existing.lastUsedAt.Before(r.LastUsedAt) {
				continue
			}
		}
		g.users[r.UserID] = &speakerActivityEntry{
			ewmaScore:      r.EWMAScore,
			utteranceCount: r.UtteranceCount,
			lastUsedAt:     r.LastUsedAt.UTC(),
		}
	}
	g.loaded = true
	p.trimGuildUsersLocked(g, now)
	p.mu.Unlock()
}

// RecordUsage updates the in-memory time-decayed EWMA activity score for (guildID, userID)
// and marks the row dirty for batched Sleep-Safe persistence.
func (p *speakerPredictor) RecordUsage(guildID, userID string) {
	if p == nil || guildID == "" || userID == "" {
		return
	}
	now := p.nowFn().UTC()
	p.mu.Lock()
	g := p.getOrCreateGuildLocked(guildID)
	entry := g.users[userID]
	if entry == nil {
		entry = &speakerActivityEntry{}
		g.users[userID] = entry
	}
	decayed := decayedEWMAScore(entry.ewmaScore, entry.lastUsedAt, now)
	entry.ewmaScore = min(speakerActivityMaxEWMA, decayed+1.0)
	entry.utteranceCount++
	entry.lastUsedAt = now

	p.dirty[dirtyActivityKey{guildID: guildID, userID: userID}] = store.UserTTSActivity{
		GuildID:        guildID,
		UserID:         userID,
		EWMAScore:      entry.ewmaScore,
		UtteranceCount: entry.utteranceCount,
		LastUsedAt:     entry.lastUsedAt,
	}
	p.trimGuildUsersLocked(g, now)
	p.mu.Unlock()
}

// FlushGuild persists dirty speaker activity rows for guildID only (0 DB writes when clean).
func (p *speakerPredictor) FlushGuild(ctx context.Context, guildID string) error {
	if p == nil || guildID == "" || p.store == nil {
		return nil
	}
	p.mu.Lock()
	var rows []store.UserTTSActivity
	for k, v := range p.dirty {
		if k.guildID == guildID {
			rows = append(rows, v)
			delete(p.dirty, k)
		}
	}
	p.mu.Unlock()
	if len(rows) == 0 {
		return nil
	}
	return p.persistRows(ctx, rows)
}

// FlushAll persists all dirty speaker activity rows in one transaction (0 DB writes when clean).
func (p *speakerPredictor) FlushAll(ctx context.Context) error {
	if p == nil || p.store == nil {
		return nil
	}
	p.mu.Lock()
	if len(p.dirty) == 0 {
		p.mu.Unlock()
		return nil
	}
	rows := make([]store.UserTTSActivity, 0, len(p.dirty))
	for _, v := range p.dirty {
		rows = append(rows, v)
	}
	clear(p.dirty)
	p.mu.Unlock()
	return p.persistRows(ctx, rows)
}

func (p *speakerPredictor) persistRows(ctx context.Context, rows []store.UserTTSActivity) error {
	if err := p.store.UpsertUserTTSActivity(ctx, rows); err != nil {
		p.logger.Warn("failed to persist speaker activity batch", slog.Int("rows", len(rows)), slog.Any("err", err))
		p.mu.Lock()
		for _, r := range rows {
			k := dirtyActivityKey{guildID: r.GuildID, userID: r.UserID}
			if cur, exists := p.dirty[k]; !exists || cur.LastUsedAt.Before(r.LastUsedAt) {
				p.dirty[k] = r
			}
		}
		p.mu.Unlock()
		return err
	}
	return nil
}

// DeleteGuild drops in-memory state and persisted activity rows when the bot leaves a guild.
func (p *speakerPredictor) DeleteGuild(ctx context.Context, guildID string) {
	if p == nil || guildID == "" {
		return
	}
	p.mu.Lock()
	if g, ok := p.guilds[guildID]; ok {
		p.lru.Remove(g.elem)
		delete(p.guilds, guildID)
	}
	for k := range p.dirty {
		if k.guildID == guildID {
			delete(p.dirty, k)
		}
	}
	st := p.store
	p.mu.Unlock()

	if st != nil {
		if err := st.DeleteGuildUserTTSActivity(ctx, guildID); err != nil {
			p.logger.Debug("failed to delete guild speaker activity", slog.String("guild_id", guildID), slog.Any("err", err))
		}
	}
}

// Prune removes persisted speaker activity rows older than cutoff.
func (p *speakerPredictor) Prune(ctx context.Context, cutoff time.Time) (int64, error) {
	if p == nil || p.store == nil {
		return 0, nil
	}
	return p.store.PruneUserTTSActivity(ctx, cutoff)
}

// RankCandidates scores and sorts VC members by likelihood of using TTS next.
// Signals:
//   - SelfMute / Mute (text-only listener in VC): +4.0
//   - Time-decayed EWMA history: min(8.0, 2.5 * ln(1 + decayedScore))
//   - Used TTS within last 24h: +1.5
//   - Explicit personal voice preference (guild_override / global_pref): +1.5
//   - /join caller tie-breaker bonus: +1.0
//   - SelfDeaf / Deaf: -3.0
func (p *speakerPredictor) RankCandidates(
	guildID string,
	callerID snowflake.ID,
	members []vcMemberVoiceState,
	resolve func(userID snowflake.ID) (speech.SynthesisRequest, string, bool),
) []speakerCandidate {
	if len(members) == 0 || resolve == nil {
		return nil
	}
	now := time.Now().UTC()
	if p != nil && p.nowFn != nil {
		now = p.nowFn().UTC()
	}

	type activitySnap struct {
		decayed  float64
		recent24 bool
	}
	snaps := make(map[string]activitySnap, len(members))
	if p != nil && guildID != "" {
		p.mu.Lock()
		if g, ok := p.guilds[guildID]; ok {
			p.lru.MoveToFront(g.elem)
			for _, m := range members {
				uid := m.UserID.String()
				if entry, exists := g.users[uid]; exists {
					decayed := decayedEWMAScore(entry.ewmaScore, entry.lastUsedAt, now)
					recent := !entry.lastUsedAt.IsZero() && now.Sub(entry.lastUsedAt) <= speakerActivityRecentWindow
					snaps[uid] = activitySnap{decayed: decayed, recent24: recent}
				}
			}
		}
		p.mu.Unlock()
	}

	seen := make(map[snowflake.ID]struct{}, len(members))
	candidates := make([]speakerCandidate, 0, len(members))
	for _, m := range members {
		if m.UserID == 0 {
			continue
		}
		if _, dup := seen[m.UserID]; dup {
			continue
		}
		seen[m.UserID] = struct{}{}

		req, source, ok := resolve(m.UserID)
		if !ok {
			continue
		}

		score := 0.0
		if m.SelfMute || m.Mute {
			score += 4.0
		}
		if snap, ok := snaps[m.UserID.String()]; ok {
			if snap.decayed > 0 {
				score += min(8.0, 2.5*math.Log1p(snap.decayed))
			}
			if snap.recent24 {
				score += 1.5
			}
		}
		if source == "guild_override" || source == "global_pref" {
			score += 1.5
		}
		if callerID != 0 && m.UserID == callerID {
			score += 1.0
		}
		if m.SelfDeaf || m.Deaf {
			score -= 3.0
		}

		candidates = append(candidates, speakerCandidate{
			UserID: m.UserID,
			Score:  score,
			Req:    req,
			Source: source,
		})
	}

	slices.SortFunc(candidates, func(a, b speakerCandidate) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		aCaller := callerID != 0 && a.UserID == callerID
		bCaller := callerID != 0 && b.UserID == callerID
		if aCaller != bCaller {
			if aCaller {
				return -1
			}
			return 1
		}
		if a.UserID < b.UserID {
			return -1
		}
		if a.UserID > b.UserID {
			return 1
		}
		return 0
	})
	return candidates
}
