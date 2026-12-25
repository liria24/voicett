package bot

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

const maxGuildChangelogSeenCache = 2048

var (
	// ErrChangelogNotFound reports that no changelog entry matched the requested ID.
	ErrChangelogNotFound = errors.New("changelog entry not found")
	// ErrChangelogBadRequest maps invalid changelog input or disallowed delete operations.
	ErrChangelogBadRequest = errors.New("invalid changelog request")
	// ErrChangelogConflict maps duplicate slug creation/update attempts.
	ErrChangelogConflict = errors.New("changelog slug conflict")
)

type guildChangelogCursor struct {
	seq     int64
	existed bool
}

// AdminChangelogItem represents one changelog entry serialized for OIDC-protected Admin APIs.
type AdminChangelogItem struct {
	ID           int64  `json:"id"`
	Slug         string `json:"slug"`
	Version      string `json:"version"`
	Category     string `json:"category"`
	Status       string `json:"status"`
	NotifyOnJoin bool   `json:"notify_on_join"`
	PublishSeq   int64  `json:"publish_seq"`
	TitleJA      string `json:"title_ja"`
	SummaryJA    string `json:"summary_ja"`
	BodyJA       string `json:"body_ja"`
	TitleEN      string `json:"title_en"`
	SummaryEN    string `json:"summary_en"`
	BodyEN       string `json:"body_en"`
	PublishedAt  string `json:"published_at,omitempty"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

// AdminChangelogListResponse is served by GET /v1/admin/changelog.
type AdminChangelogListResponse struct {
	Timestamp string                `json:"timestamp"`
	Status    string                `json:"status"`
	Counts    store.ChangelogCounts `json:"counts"`
	Items     []AdminChangelogItem  `json:"items"`
}

// AdminChangelogMutationResponse is served by POST / PUT / PATCH /v1/admin/changelog*.
type AdminChangelogMutationResponse struct {
	Timestamp string                `json:"timestamp"`
	Created   bool                  `json:"created,omitempty"`
	Item      AdminChangelogItem    `json:"item"`
	Counts    store.ChangelogCounts `json:"counts"`
}

// AdminChangelogDeleteResponse is served by DELETE /v1/admin/changelog/{id}.
type AdminChangelogDeleteResponse struct {
	Timestamp string                `json:"timestamp"`
	DeletedID int64                 `json:"deleted_id"`
	Counts    store.ChangelogCounts `json:"counts"`
}

// AdminChangelogUpsertRequest is the decoded payload for POST /v1/admin/changelog.
type AdminChangelogUpsertRequest struct {
	Slug         string `json:"slug"`
	Version      string `json:"version"`
	Category     string `json:"category"`
	Status       string `json:"status"`
	NotifyOnJoin *bool  `json:"notify_on_join"`
	TitleJA      string `json:"title_ja"`
	SummaryJA    string `json:"summary_ja"`
	BodyJA       string `json:"body_ja"`
	TitleEN      string `json:"title_en"`
	SummaryEN    string `json:"summary_en"`
	BodyEN       string `json:"body_en"`
}

// AdminChangelogSlugUpsertRequest is the decoded payload for PUT /v1/admin/changelog/slug/{slug}.
// Optional pointer fields preserve existing values on update when omitted in JSON.
type AdminChangelogSlugUpsertRequest struct {
	Version      *string `json:"version"`
	Category     *string `json:"category"`
	Status       *string `json:"status"`
	NotifyOnJoin *bool   `json:"notify_on_join"`
	TitleJA      string  `json:"title_ja"`
	SummaryJA    string  `json:"summary_ja"`
	BodyJA       *string `json:"body_ja"`
	TitleEN      *string `json:"title_en"`
	SummaryEN    *string `json:"summary_en"`
	BodyEN       *string `json:"body_en"`
}

// AdminChangelogPatchRequest is the decoded payload for PATCH /v1/admin/changelog/{id}.
type AdminChangelogPatchRequest struct {
	Slug         *string `json:"slug"`
	Version      *string `json:"version"`
	Category     *string `json:"category"`
	Status       *string `json:"status"`
	NotifyOnJoin *bool   `json:"notify_on_join"`
	TitleJA      *string `json:"title_ja"`
	SummaryJA    *string `json:"summary_ja"`
	BodyJA       *string `json:"body_ja"`
	TitleEN      *string `json:"title_en"`
	SummaryEN    *string `json:"summary_en"`
	BodyEN       *string `json:"body_en"`
}

func normalizeChangelogFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case store.ChangelogStatusDraft:
		return store.ChangelogStatusDraft
	case store.ChangelogStatusPublished:
		return store.ChangelogStatusPublished
	case store.ChangelogStatusArchived:
		return store.ChangelogStatusArchived
	default:
		return "all"
	}
}

func toAdminChangelogItem(ent store.ChangelogEntry) AdminChangelogItem {
	publishedAt := ""
	if ent.PublishedAt != nil && !ent.PublishedAt.IsZero() {
		publishedAt = ent.PublishedAt.UTC().Format(time.RFC3339)
	}
	return AdminChangelogItem{
		ID:           ent.ID,
		Slug:         ent.Slug,
		Version:      ent.Version,
		Category:     ent.Category,
		Status:       ent.Status,
		NotifyOnJoin: ent.NotifyOnJoin,
		PublishSeq:   ent.PublishSeq,
		TitleJA:      ent.TitleJA,
		SummaryJA:    ent.SummaryJA,
		BodyJA:       ent.BodyJA,
		TitleEN:      ent.TitleEN,
		SummaryEN:    ent.SummaryEN,
		BodyEN:       ent.BodyEN,
		PublishedAt:  publishedAt,
		CreatedAt:    ent.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:    ent.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

func (b *Bot) publicChangelogURL() string {
	raw := strings.TrimSpace(b.cfg.PublicBaseURL)
	if raw == "" {
		return ""
	}
	if strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/changelog"
	return u.String()
}

func (b *Bot) invalidateChangelogCache() {
	b.changelogMu.Lock()
	b.changelogGen++
	b.changelogLoaded = false
	b.publishedChangelog = nil
	b.latestPublishSeq = 0
	b.changelogMu.Unlock()
}

func (b *Bot) evictGuildChangelogSeen(guildID string) {
	b.guildChangelogMu.Lock()
	b.guildChangelogGen++
	delete(b.guildChangelogSeen, guildID)
	b.guildChangelogMu.Unlock()
}

func (b *Bot) listPublishedChangelogCached(ctx context.Context) ([]store.ChangelogEntry, int64, error) {
	b.changelogMu.RLock()
	if b.changelogLoaded {
		entries := b.publishedChangelog
		latest := b.latestPublishSeq
		b.changelogMu.RUnlock()
		return entries, latest, nil
	}
	gen := b.changelogGen
	b.changelogMu.RUnlock()

	if b.store == nil {
		return nil, 0, nil
	}
	entries, err := b.store.ListPublishedChangelog(ctx, 200)
	if err != nil {
		return nil, 0, err
	}
	var latest int64
	for _, ent := range entries {
		if ent.PublishSeq > latest {
			latest = ent.PublishSeq
		}
	}
	b.changelogMu.Lock()
	if b.changelogGen == gen {
		b.publishedChangelog = entries
		b.latestPublishSeq = latest
		b.changelogLoaded = true
	}
	b.changelogMu.Unlock()
	return entries, latest, nil
}

func (b *Bot) getGuildChangelogSeen(ctx context.Context, guildID string) (guildChangelogCursor, error) {
	b.guildChangelogMu.Lock()
	if b.guildChangelogSeen != nil {
		if cur, ok := b.guildChangelogSeen[guildID]; ok {
			b.guildChangelogMu.Unlock()
			return cur, nil
		}
	}
	gen := b.guildChangelogGen
	b.guildChangelogMu.Unlock()

	if b.store == nil {
		return guildChangelogCursor{}, nil
	}
	seq, existed, err := b.store.GetGuildChangelogSeen(ctx, guildID)
	if err != nil {
		return guildChangelogCursor{}, err
	}
	cur := guildChangelogCursor{seq: seq, existed: existed}
	b.guildChangelogMu.Lock()
	if b.guildChangelogGen == gen {
		if b.guildChangelogSeen == nil {
			b.guildChangelogSeen = make(map[string]guildChangelogCursor)
		}
		if len(b.guildChangelogSeen) >= maxGuildChangelogSeenCache {
			clear(b.guildChangelogSeen)
		}
		b.guildChangelogSeen[guildID] = cur
	}
	b.guildChangelogMu.Unlock()
	return cur, nil
}

func (b *Bot) setGuildChangelogSeenMemory(guildID string, seq int64) {
	b.guildChangelogMu.Lock()
	b.guildChangelogGen++
	if b.guildChangelogSeen == nil {
		b.guildChangelogSeen = make(map[string]guildChangelogCursor)
	}
	if len(b.guildChangelogSeen) >= maxGuildChangelogSeenCache {
		clear(b.guildChangelogSeen)
	}
	cur := b.guildChangelogSeen[guildID]
	if !cur.existed || seq > cur.seq {
		b.guildChangelogSeen[guildID] = guildChangelogCursor{seq: seq, existed: true}
	}
	b.guildChangelogMu.Unlock()
}

func (b *Bot) rollbackGuildChangelogSeenMemory(guildID string, expectedSeq int64, prev guildChangelogCursor) {
	b.guildChangelogMu.Lock()
	b.guildChangelogGen++
	if b.guildChangelogSeen != nil {
		if cur, ok := b.guildChangelogSeen[guildID]; ok && cur.existed && cur.seq == expectedSeq {
			if prev.existed {
				b.guildChangelogSeen[guildID] = prev
			} else {
				delete(b.guildChangelogSeen, guildID)
			}
		}
	}
	b.guildChangelogMu.Unlock()
}

func (b *Bot) waitChangelogTasks(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		b.changelogWG.Wait()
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

func localizeChangelogEntryView(loc i18n.Locale, ent store.ChangelogEntry) ttsui.ChangelogEntryView {
	title := ent.TitleJA
	summary := ent.SummaryJA
	fallback := false
	if loc == i18n.LocaleEN {
		if ent.TitleEN != "" {
			title = ent.TitleEN
		} else {
			fallback = true
		}
		if ent.SummaryEN != "" {
			summary = ent.SummaryEN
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
		Category:     ent.Category,
		Title:        title,
		Summary:      summary,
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

	prev, err := b.getGuildChangelogSeen(ctx, guildID)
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
		b.setGuildChangelogSeenMemory(guildID, latestSeq)
		b.changelogWG.Add(1)
		go func(gid string, seq int64) {
			defer b.changelogWG.Done()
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
		b.rollbackGuildChangelogSeenMemory(guildID, latestSeq, prev)
		if !commitStarted.Load() {
			return
		}
		b.changelogWG.Add(1)
		go func(gid string, expectedSeq int64, p guildChangelogCursor) {
			defer b.changelogWG.Done()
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

type changelogAPIError struct {
	sentinel error
	message  string
}

func (e changelogAPIError) Error() string { return e.message }
func (e changelogAPIError) Unwrap() error { return e.sentinel }

func mapStoreChangelogError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrChangelogSlugConflict) {
		return changelogAPIError{sentinel: ErrChangelogConflict, message: "changelog slug already exists"}
	}
	if errors.Is(err, store.ErrChangelogPublishedDelete) {
		return changelogAPIError{sentinel: ErrChangelogBadRequest, message: store.ErrChangelogPublishedDelete.Error()}
	}
	if errors.Is(err, store.ErrChangelogInvalidInput) {
		msg := strings.TrimPrefix(err.Error(), store.ErrChangelogInvalidInput.Error()+": ")
		return changelogAPIError{sentinel: ErrChangelogBadRequest, message: msg}
	}
	return err
}

// AdminListChangelog returns changelog entries for OIDC-protected GET /v1/admin/changelog.
func (b *Bot) AdminListChangelog(ctx context.Context, statusParam string, limit int) (AdminChangelogListResponse, error) {
	now := b.nowFn().UTC()
	filter := normalizeChangelogFilter(statusParam)
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	if b.store == nil {
		return AdminChangelogListResponse{
			Timestamp: now.Format(time.RFC3339),
			Status:    filter,
			Items:     make([]AdminChangelogItem, 0),
		}, nil
	}
	entries, counts, err := b.store.ListChangelog(ctx, filter, limit)
	if err != nil {
		return AdminChangelogListResponse{}, err
	}
	items := make([]AdminChangelogItem, 0, len(entries))
	for _, ent := range entries {
		items = append(items, toAdminChangelogItem(ent))
	}
	return AdminChangelogListResponse{
		Timestamp: now.Format(time.RFC3339),
		Status:    filter,
		Counts:    counts,
		Items:     items,
	}, nil
}

// AdminCreateChangelog creates a new changelog entry.
func (b *Bot) AdminCreateChangelog(ctx context.Context, req AdminChangelogUpsertRequest) (AdminChangelogMutationResponse, error) {
	now := b.nowFn().UTC()
	if b.store == nil {
		return AdminChangelogMutationResponse{}, ErrChangelogBadRequest
	}
	created, err := b.store.CreateChangelog(ctx, store.ChangelogUpsertInput{
		Slug:         req.Slug,
		Version:      req.Version,
		Category:     req.Category,
		Status:       req.Status,
		NotifyOnJoin: req.NotifyOnJoin,
		TitleJA:      req.TitleJA,
		SummaryJA:    req.SummaryJA,
		BodyJA:       req.BodyJA,
		TitleEN:      req.TitleEN,
		SummaryEN:    req.SummaryEN,
		BodyEN:       req.BodyEN,
	}, now)
	if err != nil {
		return AdminChangelogMutationResponse{}, mapStoreChangelogError(err)
	}
	b.invalidateChangelogCache()
	counts, err := b.store.CountChangelog(ctx)
	if err != nil {
		return AdminChangelogMutationResponse{}, err
	}
	return AdminChangelogMutationResponse{
		Timestamp: now.Format(time.RFC3339),
		Created:   true,
		Item:      toAdminChangelogItem(created),
		Counts:    counts,
	}, nil
}

// AdminUpsertChangelogBySlug creates or updates a changelog entry idempotently by slug.
func (b *Bot) AdminUpsertChangelogBySlug(ctx context.Context, slug string, req AdminChangelogSlugUpsertRequest) (AdminChangelogMutationResponse, error) {
	now := b.nowFn().UTC()
	if b.store == nil {
		return AdminChangelogMutationResponse{}, ErrChangelogBadRequest
	}
	entry, created, err := b.store.UpsertChangelogBySlug(ctx, slug, store.ChangelogSlugUpsertInput{
		Version:      req.Version,
		Category:     req.Category,
		Status:       req.Status,
		NotifyOnJoin: req.NotifyOnJoin,
		TitleJA:      req.TitleJA,
		SummaryJA:    req.SummaryJA,
		BodyJA:       req.BodyJA,
		TitleEN:      req.TitleEN,
		SummaryEN:    req.SummaryEN,
		BodyEN:       req.BodyEN,
	}, now)
	if err != nil {
		return AdminChangelogMutationResponse{}, mapStoreChangelogError(err)
	}
	b.invalidateChangelogCache()
	counts, err := b.store.CountChangelog(ctx)
	if err != nil {
		return AdminChangelogMutationResponse{}, err
	}
	return AdminChangelogMutationResponse{
		Timestamp: now.Format(time.RFC3339),
		Created:   created,
		Item:      toAdminChangelogItem(entry),
		Counts:    counts,
	}, nil
}

// AdminUpdateChangelog partially updates an existing changelog entry by ID.
func (b *Bot) AdminUpdateChangelog(ctx context.Context, id int64, req AdminChangelogPatchRequest) (AdminChangelogMutationResponse, error) {
	now := b.nowFn().UTC()
	if id <= 0 || b.store == nil {
		return AdminChangelogMutationResponse{}, ErrChangelogNotFound
	}
	updated, err := b.store.UpdateChangelog(ctx, id, store.ChangelogPatchInput{
		Slug:         req.Slug,
		Version:      req.Version,
		Category:     req.Category,
		Status:       req.Status,
		NotifyOnJoin: req.NotifyOnJoin,
		TitleJA:      req.TitleJA,
		SummaryJA:    req.SummaryJA,
		BodyJA:       req.BodyJA,
		TitleEN:      req.TitleEN,
		SummaryEN:    req.SummaryEN,
		BodyEN:       req.BodyEN,
	}, now)
	if err != nil {
		return AdminChangelogMutationResponse{}, mapStoreChangelogError(err)
	}
	if updated == nil {
		return AdminChangelogMutationResponse{}, ErrChangelogNotFound
	}
	b.invalidateChangelogCache()
	counts, err := b.store.CountChangelog(ctx)
	if err != nil {
		return AdminChangelogMutationResponse{}, err
	}
	return AdminChangelogMutationResponse{
		Timestamp: now.Format(time.RFC3339),
		Item:      toAdminChangelogItem(*updated),
		Counts:    counts,
	}, nil
}

// AdminDeleteChangelog deletes a draft or archived changelog entry by ID.
func (b *Bot) AdminDeleteChangelog(ctx context.Context, id int64) (AdminChangelogDeleteResponse, error) {
	now := b.nowFn().UTC()
	if id <= 0 || b.store == nil {
		return AdminChangelogDeleteResponse{}, ErrChangelogNotFound
	}
	deleted, err := b.store.DeleteChangelog(ctx, id)
	if err != nil {
		return AdminChangelogDeleteResponse{}, mapStoreChangelogError(err)
	}
	if !deleted {
		return AdminChangelogDeleteResponse{}, ErrChangelogNotFound
	}
	b.invalidateChangelogCache()
	counts, err := b.store.CountChangelog(ctx)
	if err != nil {
		return AdminChangelogDeleteResponse{}, err
	}
	return AdminChangelogDeleteResponse{
		Timestamp: now.Format(time.RFC3339),
		DeletedID: id,
		Counts:    counts,
	}, nil
}
