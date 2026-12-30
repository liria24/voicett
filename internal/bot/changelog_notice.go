package bot

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

const maxGuildChangelogSeenCache = 2048

type guildChangelogCursor struct {
	seq     int64
	existed bool
}

// changelogState owns the in-memory published changelog cache, per-guild seen cursor cache,
// and background persistence WaitGroup for /join changelog delivery.
type changelogState struct {
	mu               sync.RWMutex
	loaded           bool
	gen              uint64
	published        []store.ChangelogEntry
	latestPublishSeq int64

	guildMu   sync.Mutex
	guildGen  uint64
	guildSeen map[string]guildChangelogCursor

	wg sync.WaitGroup
}

func newChangelogState() *changelogState {
	return &changelogState{}
}

func (s *changelogState) Invalidate() {
	s.mu.Lock()
	s.gen++
	s.loaded = false
	s.published = nil
	s.latestPublishSeq = 0
	s.mu.Unlock()
}

func (s *changelogState) EvictGuild(guildID string) {
	s.guildMu.Lock()
	s.guildGen++
	delete(s.guildSeen, guildID)
	s.guildMu.Unlock()
}

func (s *changelogState) ListPublished(ctx context.Context, st *store.Store) ([]store.ChangelogEntry, int64, error) {
	s.mu.RLock()
	if s.loaded {
		entries := s.published
		latest := s.latestPublishSeq
		s.mu.RUnlock()
		return entries, latest, nil
	}
	gen := s.gen
	s.mu.RUnlock()

	if st == nil {
		return nil, 0, nil
	}
	entries, err := st.ListPublishedChangelog(ctx, 200)
	if err != nil {
		return nil, 0, err
	}
	var latest int64
	for _, ent := range entries {
		if ent.PublishSeq > latest {
			latest = ent.PublishSeq
		}
	}
	s.mu.Lock()
	if s.gen == gen {
		s.published = entries
		s.latestPublishSeq = latest
		s.loaded = true
	}
	s.mu.Unlock()
	return entries, latest, nil
}

func (s *changelogState) GetGuildSeen(ctx context.Context, st *store.Store, guildID string) (guildChangelogCursor, error) {
	s.guildMu.Lock()
	if s.guildSeen != nil {
		if cur, ok := s.guildSeen[guildID]; ok {
			s.guildMu.Unlock()
			return cur, nil
		}
	}
	gen := s.guildGen
	s.guildMu.Unlock()

	if st == nil {
		return guildChangelogCursor{}, nil
	}
	seq, existed, err := st.GetGuildChangelogSeen(ctx, guildID)
	if err != nil {
		return guildChangelogCursor{}, err
	}
	cur := guildChangelogCursor{seq: seq, existed: existed}
	s.guildMu.Lock()
	if s.guildGen == gen {
		if s.guildSeen == nil {
			s.guildSeen = make(map[string]guildChangelogCursor)
		}
		if len(s.guildSeen) >= maxGuildChangelogSeenCache {
			clear(s.guildSeen)
		}
		s.guildSeen[guildID] = cur
	}
	s.guildMu.Unlock()
	return cur, nil
}

func (s *changelogState) SetGuildSeenMemory(guildID string, seq int64) {
	s.guildMu.Lock()
	s.guildGen++
	if s.guildSeen == nil {
		s.guildSeen = make(map[string]guildChangelogCursor)
	}
	if len(s.guildSeen) >= maxGuildChangelogSeenCache {
		clear(s.guildSeen)
	}
	cur := s.guildSeen[guildID]
	if !cur.existed || seq > cur.seq {
		s.guildSeen[guildID] = guildChangelogCursor{seq: seq, existed: true}
	}
	s.guildMu.Unlock()
}

func (s *changelogState) RollbackGuildSeenMemory(guildID string, expectedSeq int64, prev guildChangelogCursor) {
	s.guildMu.Lock()
	s.guildGen++
	if s.guildSeen != nil {
		if cur, ok := s.guildSeen[guildID]; ok && cur.existed && cur.seq == expectedSeq {
			if prev.existed {
				s.guildSeen[guildID] = prev
			} else {
				delete(s.guildSeen, guildID)
			}
		}
	}
	s.guildMu.Unlock()
}

func (s *changelogState) Wait(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-timer.C:
	}
}

func (b *Bot) publicURLWithPath(suffix string) string {
	raw := strings.TrimSpace(b.cfg.PublicBaseURL)
	if raw == "" || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	u.Path = strings.TrimRight(u.Path, "/") + suffix
	return u.String()
}

func (b *Bot) publicChangelogURL() string {
	return b.publicURLWithPath("/changelog")
}

func (b *Bot) invalidateChangelogCache() {
	b.changelog.Invalidate()
	b.invalidateAdminCache("changelog:")
}

func (b *Bot) evictGuildChangelogSeen(guildID string) {
	b.changelog.EvictGuild(guildID)
}

func (b *Bot) listPublishedChangelogCached(ctx context.Context) ([]store.ChangelogEntry, int64, error) {
	return b.changelog.ListPublished(ctx, b.store)
}

func localizeChangelogEntryView(loc i18n.Locale, ent store.ChangelogEntry) ttsui.ChangelogEntryView {
	title := ent.TitleJA
	lead := ent.LeadJA()
	fallback := false
	if loc == i18n.LocaleEN {
		if strings.TrimSpace(ent.TitleEN) != "" {
			title = ent.TitleEN
		} else {
			fallback = true
		}
		if enLead := ent.LeadEN(); enLead != "" {
			lead = enLead
		} else {
			fallback = true
		}
	}
	var pubAt time.Time
	if ent.PublishedAt != nil {
		pubAt = *ent.PublishedAt
	} else {
		pubAt = ent.UpdatedAt
	}
	return ttsui.ChangelogEntryView{
		Slug:         ent.Slug,
		Version:      ent.Version,
		Categories:   append([]string(nil), ent.Categories...),
		Title:        title,
		Lead:         lead,
		FallbackToJA: fallback,
		PublishedAt:  pubAt,
	}
}

func (b *Bot) listLocalizedChangelogViews(ctx context.Context, loc i18n.Locale) ([]ttsui.ChangelogEntryView, error) {
	entries, _, err := b.listPublishedChangelogCached(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]ttsui.ChangelogEntryView, 0, len(entries))
	for _, ent := range entries {
		views = append(views, localizeChangelogEntryView(loc, ent))
	}
	return views, nil
}

type joinChangelogPlan struct {
	notice     *ttsui.JoinChangelogNotice
	commit     func()
	rollback   func()
	needsWrite bool
}

// prepareJoinChangelogNotice determines whether unread notify_on_join release notes should be
// attached to a /join control panel.
//   - First-ever /join in a guild (no state row): returns no notice, records latestPublishSeq on commit.
//   - Existing guild with seen < latestPublishSeq: attaches up to 3 unread notify_on_join items.
//   - Already caught up or zero published entries: no notice and zero DB writes.
func (b *Bot) prepareJoinChangelogNotice(ctx context.Context, guildID string, loc i18n.Locale) joinChangelogPlan {
	if b.store == nil {
		return joinChangelogPlan{}
	}
	entries, latestSeq, err := b.listPublishedChangelogCached(ctx)
	if err != nil {
		b.logger.Warn("failed to load published changelog for /join", slog.String("guild_id", guildID), slog.Any("err", err))
		return joinChangelogPlan{}
	}
	if latestSeq <= 0 || len(entries) == 0 {
		return joinChangelogPlan{}
	}

	prev, err := b.changelog.GetGuildSeen(ctx, b.store, guildID)
	if err != nil {
		b.logger.Warn("failed to load guild changelog cursor for /join", slog.String("guild_id", guildID), slog.Any("err", err))
		return joinChangelogPlan{}
	}
	if prev.existed && prev.seq >= latestSeq {
		return joinChangelogPlan{}
	}

	commitDone := make(chan struct{})
	var commitStarted atomic.Bool
	var committed atomic.Bool
	var aborted atomic.Bool

	commit := func() {
		if !commitStarted.CompareAndSwap(false, true) {
			return
		}
		if aborted.Load() {
			close(commitDone)
			return
		}
		b.changelog.SetGuildSeenMemory(guildID, latestSeq)
		b.changelog.wg.Add(1)
		go func(gid string, seq int64) {
			defer b.changelog.wg.Done()
			defer close(commitDone)
			if aborted.Load() {
				return
			}
			wCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if wErr := b.store.UpsertGuildChangelogSeen(wCtx, gid, seq, b.nowFn().UTC()); wErr != nil {
				b.logger.Warn("failed to persist guild changelog cursor", slog.String("guild_id", gid), slog.Int64("seq", seq), slog.Any("err", wErr))
				return
			}
			committed.Store(true)
		}(guildID, latestSeq)
	}
	rollback := func() {
		aborted.Store(true)
		b.changelog.RollbackGuildSeenMemory(guildID, latestSeq, prev)
		if !commitStarted.Load() {
			return
		}
		b.changelog.wg.Add(1)
		go func(gid string, expectedSeq int64, p guildChangelogCursor) {
			defer b.changelog.wg.Done()
			<-commitDone
			if !committed.Load() {
				return
			}
			wCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if rErr := b.store.RollbackGuildChangelogSeen(wCtx, gid, expectedSeq, p.seq, p.existed, b.nowFn().UTC()); rErr != nil {
				b.logger.Warn("failed to rollback guild changelog cursor", slog.String("guild_id", gid), slog.Any("err", rErr))
			}
		}(guildID, latestSeq, prev)
	}

	if !prev.existed {
		// New guild first /join: silently mark latest published entry as seen without spamming past history.
		return joinChangelogPlan{
			commit:     commit,
			rollback:   rollback,
			needsWrite: true,
		}
	}

	matched := make([]ttsui.ChangelogEntryView, 0, ttsui.JoinChangelogMaxItems)
	totalMatched := 0
	for _, ent := range entries {
		if !ent.NotifyOnJoin || ent.PublishSeq <= prev.seq {
			continue
		}
		totalMatched++
		if len(matched) < ttsui.JoinChangelogMaxItems {
			matched = append(matched, localizeChangelogEntryView(loc, ent))
		}
	}
	if totalMatched == 0 {
		return joinChangelogPlan{
			commit:     commit,
			rollback:   rollback,
			needsWrite: true,
		}
	}
	return joinChangelogPlan{
		notice: &ttsui.JoinChangelogNotice{
			Entries:       matched,
			OverflowCount: max(0, totalMatched-len(matched)),
			ChangelogURL:  b.publicChangelogURL(),
		},
		commit:     commit,
		rollback:   rollback,
		needsWrite: true,
	}
}
