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
	// ErrChangelogConflict maps duplicate version/slug creation/update attempts or overwriting published releases.
	ErrChangelogConflict = errors.New("changelog version conflict")
)

type guildChangelogCursor struct {
	seq     int64
	existed bool
}

// AdminChangelogItem represents one changelog entry serialized for OIDC-protected Admin APIs.
type AdminChangelogItem struct {
	ID                int64    `json:"id"`
	Slug              string   `json:"slug"`
	Version           string   `json:"version"`
	Categories        []string `json:"categories"`
	Status            string   `json:"status"`
	NotifyOnJoin      bool     `json:"notify_on_join"`
	PublishSeq        int64    `json:"publish_seq"`
	TitleJA           string   `json:"title_ja"`
	BodyJA            string   `json:"body_ja"`
	TitleEN           string   `json:"title_en"`
	BodyEN            string   `json:"body_en"`
	GitFromRef        string   `json:"git_from_ref,omitempty"`
	GitToSHA          string   `json:"git_to_sha,omitempty"`
	GitHubReleaseID   int64    `json:"github_release_id,omitempty"`
	GitHubReleaseURL  string   `json:"github_release_url,omitempty"`
	ReviewChannelID   string   `json:"review_channel_id,omitempty"`
	ReviewMessageID   string   `json:"review_message_id,omitempty"`
	AnnounceChannelID string   `json:"announce_channel_id,omitempty"`
	AnnounceMessageID string   `json:"announce_message_id,omitempty"`
	ExternalSyncedAt  string   `json:"external_synced_at,omitempty"`
	PublishedAt       string   `json:"published_at,omitempty"`
	CreatedAt         string   `json:"created_at"`
	UpdatedAt         string   `json:"updated_at"`
}

// AdminChangelogListResponse is served by GET /v1/admin/changelog.
type AdminChangelogListResponse struct {
	Timestamp string                `json:"timestamp"`
	Status    string                `json:"status"`
	Counts    store.ChangelogCounts `json:"counts"`
	Items     []AdminChangelogItem  `json:"items"`
}

// AdminChangelogMutationResponse is served by POST / PUT / PATCH / sync-discord /v1/admin/changelog*.
type AdminChangelogMutationResponse struct {
	Timestamp               string                `json:"timestamp"`
	Created                 bool                  `json:"created,omitempty"`
	TransitionedToPublished bool                  `json:"transitioned_to_published,omitempty"`
	Crossposted             bool                  `json:"crossposted,omitempty"`
	DiscordWarning          string                `json:"discord_warning,omitempty"`
	Item                    AdminChangelogItem    `json:"item"`
	Counts                  store.ChangelogCounts `json:"counts"`
}

// AdminChangelogDeleteResponse is served by DELETE /v1/admin/changelog/{id}.
type AdminChangelogDeleteResponse struct {
	Timestamp string                `json:"timestamp"`
	DeletedID int64                 `json:"deleted_id"`
	Counts    store.ChangelogCounts `json:"counts"`
}

// AdminChangelogUpsertRequest is the decoded payload for POST /v1/admin/changelog.
type AdminChangelogUpsertRequest struct {
	Slug         string   `json:"slug"`
	Version      string   `json:"version"`
	Categories   []string `json:"categories"`
	Status       string   `json:"status"`
	NotifyOnJoin *bool    `json:"notify_on_join"`
	TitleJA      string   `json:"title_ja"`
	BodyJA       string   `json:"body_ja"`
	TitleEN      string   `json:"title_en"`
	BodyEN       string   `json:"body_en"`
	GitFromRef   string   `json:"git_from_ref"`
	GitToSHA     string   `json:"git_to_sha"`
	NotifyReview bool     `json:"notify_review"`
}

// AdminChangelogSlugUpsertRequest is the decoded payload for PUT /v1/admin/changelog/slug/{slug}.
// Optional pointer fields preserve existing values on update when omitted in JSON.
type AdminChangelogSlugUpsertRequest struct {
	Categories        *[]string `json:"categories"`
	Status            *string   `json:"status"`
	NotifyOnJoin      *bool     `json:"notify_on_join"`
	TitleJA           string    `json:"title_ja"`
	BodyJA            string    `json:"body_ja"`
	TitleEN           *string   `json:"title_en"`
	BodyEN            *string   `json:"body_en"`
	GitFromRef        *string   `json:"git_from_ref"`
	GitToSHA          *string   `json:"git_to_sha"`
	NotifyReview      bool      `json:"notify_review"`
	RejectIfPublished bool      `json:"reject_if_published"`
}

// AdminChangelogPatchRequest is the decoded payload for PATCH /v1/admin/changelog/{id}.
type AdminChangelogPatchRequest struct {
	Slug              *string   `json:"slug"`
	Version           *string   `json:"version"`
	Categories        *[]string `json:"categories"`
	Status            *string   `json:"status"`
	NotifyOnJoin      *bool     `json:"notify_on_join"`
	TitleJA           *string   `json:"title_ja"`
	BodyJA            *string   `json:"body_ja"`
	TitleEN           *string   `json:"title_en"`
	BodyEN            *string   `json:"body_en"`
	GitFromRef        *string   `json:"git_from_ref"`
	GitToSHA          *string   `json:"git_to_sha"`
	GitHubReleaseID   *int64    `json:"github_release_id"`
	GitHubReleaseURL  *string   `json:"github_release_url"`
	ExternalSyncedAt  *string   `json:"external_synced_at"`
	SkipDiscordNotify bool      `json:"skip_discord_notify"`
}

// AdminChangelogDraftFailureRequest is the decoded payload for POST /v1/admin/changelog/notify-draft-failure.
type AdminChangelogDraftFailureRequest struct {
	Version        string `json:"version"`
	Reason         string `json:"reason"`
	WorkflowRunURL string `json:"workflow_run_url"`
}

// AdminChangelogDraftFailureResponse is served by POST /v1/admin/changelog/notify-draft-failure.
type AdminChangelogDraftFailureResponse struct {
	Timestamp string `json:"timestamp"`
	Notified  bool   `json:"notified"`
	MessageID string `json:"message_id,omitempty"`
}

func normalizeChangelogFilter(raw string) string {
	if status, ok := store.NormalizeChangelogStatus(raw); ok {
		return status
	}
	return "all"
}

func toAdminChangelogItem(ent store.ChangelogEntry) AdminChangelogItem {
	publishedAt := ""
	if ent.PublishedAt != nil && !ent.PublishedAt.IsZero() {
		publishedAt = ent.PublishedAt.UTC().Format(time.RFC3339)
	}
	externalSyncedAt := ""
	if ent.ExternalSyncedAt != nil && !ent.ExternalSyncedAt.IsZero() {
		externalSyncedAt = ent.ExternalSyncedAt.UTC().Format(time.RFC3339)
	}
	cats := append([]string(nil), ent.Categories...)
	if len(cats) == 0 {
		cats = []string{store.ChangelogCategoryFeature}
	}
	return AdminChangelogItem{
		ID:                ent.ID,
		Slug:              ent.Slug,
		Version:           ent.Version,
		Categories:        cats,
		Status:            ent.Status,
		NotifyOnJoin:      ent.NotifyOnJoin,
		PublishSeq:        ent.PublishSeq,
		TitleJA:           ent.TitleJA,
		BodyJA:            ent.BodyJA,
		TitleEN:           ent.TitleEN,
		BodyEN:            ent.BodyEN,
		GitFromRef:        ent.GitFromRef,
		GitToSHA:          ent.GitToSHA,
		GitHubReleaseID:   ent.GitHubReleaseID,
		GitHubReleaseURL:  ent.GitHubReleaseURL,
		ReviewChannelID:   ent.ReviewChannelID,
		ReviewMessageID:   ent.ReviewMessageID,
		AnnounceChannelID: ent.AnnounceChannelID,
		AnnounceMessageID: ent.AnnounceMessageID,
		ExternalSyncedAt:  externalSyncedAt,
		PublishedAt:       publishedAt,
		CreatedAt:         ent.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:         ent.UpdatedAt.UTC().Format(time.RFC3339),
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
		return changelogAPIError{sentinel: ErrChangelogConflict, message: "changelog version already exists"}
	}
	if errors.Is(err, store.ErrChangelogAlreadyPublished) {
		return changelogAPIError{sentinel: ErrChangelogConflict, message: "changelog version is already published"}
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
		Categories:   req.Categories,
		Status:       req.Status,
		NotifyOnJoin: req.NotifyOnJoin,
		TitleJA:      req.TitleJA,
		BodyJA:       req.BodyJA,
		TitleEN:      req.TitleEN,
		BodyEN:       req.BodyEN,
		GitFromRef:   req.GitFromRef,
		GitToSHA:     req.GitToSHA,
	}, now)
	if err != nil {
		return AdminChangelogMutationResponse{}, mapStoreChangelogError(err)
	}
	b.invalidateChangelogCache()

	var (
		crossposted bool
		discordWarn string
	)
	transitioned := created.Status == store.ChangelogStatusPublished
	if transitioned {
		created, crossposted, discordWarn = b.postOrUpdateChangelogAnnouncement(ctx, created, false)
	} else if req.NotifyReview && created.Status == store.ChangelogStatusDraft {
		created, discordWarn = b.postOrUpdateChangelogReview(ctx, created, "")
	}

	counts, err := b.store.CountChangelog(ctx)
	if err != nil {
		return AdminChangelogMutationResponse{}, err
	}
	return AdminChangelogMutationResponse{
		Timestamp:               now.Format(time.RFC3339),
		Created:                 true,
		TransitionedToPublished: transitioned,
		Crossposted:             crossposted,
		DiscordWarning:          discordWarn,
		Item:                    toAdminChangelogItem(created),
		Counts:                  counts,
	}, nil
}

// AdminUpsertChangelogBySlug creates or updates a changelog entry idempotently by version/slug.
func (b *Bot) AdminUpsertChangelogBySlug(ctx context.Context, slug string, req AdminChangelogSlugUpsertRequest) (AdminChangelogMutationResponse, error) {
	now := b.nowFn().UTC()
	if b.store == nil {
		return AdminChangelogMutationResponse{}, ErrChangelogBadRequest
	}

	entry, created, prevStatus, err := b.store.UpsertChangelogBySlug(ctx, slug, store.ChangelogSlugUpsertInput{
		Categories:        req.Categories,
		Status:            req.Status,
		NotifyOnJoin:      req.NotifyOnJoin,
		TitleJA:           req.TitleJA,
		BodyJA:            req.BodyJA,
		TitleEN:           req.TitleEN,
		BodyEN:            req.BodyEN,
		GitFromRef:        req.GitFromRef,
		GitToSHA:          req.GitToSHA,
		RejectIfPublished: req.RejectIfPublished,
	}, now)
	if err != nil {
		return AdminChangelogMutationResponse{}, mapStoreChangelogError(err)
	}
	b.invalidateChangelogCache()

	var (
		crossposted bool
		discordWarn string
	)
	transitioned := prevStatus != store.ChangelogStatusPublished && entry.Status == store.ChangelogStatusPublished
	if transitioned {
		entry, crossposted, discordWarn = b.postOrUpdateChangelogAnnouncement(ctx, entry, false)
		if entry.ReviewMessageID != "" {
			entry, _ = b.postOrUpdateChangelogReview(ctx, entry, "Web admin")
		}
	} else if req.NotifyReview && entry.Status == store.ChangelogStatusDraft {
		entry, discordWarn = b.postOrUpdateChangelogReview(ctx, entry, "")
	}

	counts, err := b.store.CountChangelog(ctx)
	if err != nil {
		return AdminChangelogMutationResponse{}, err
	}
	return AdminChangelogMutationResponse{
		Timestamp:               now.Format(time.RFC3339),
		Created:                 created,
		TransitionedToPublished: transitioned,
		Crossposted:             crossposted,
		DiscordWarning:          discordWarn,
		Item:                    toAdminChangelogItem(entry),
		Counts:                  counts,
	}, nil
}

// AdminUpdateChangelog partially updates an existing changelog entry by ID.
// Transitioning a draft to published triggers the initial official #announcements post;
// post-publish content edits update DB/Web/Bot immediately without overwriting Discord/GitHub externally.
func (b *Bot) AdminUpdateChangelog(ctx context.Context, id int64, req AdminChangelogPatchRequest) (AdminChangelogMutationResponse, error) {
	now := b.nowFn().UTC()
	if id <= 0 || b.store == nil {
		return AdminChangelogMutationResponse{}, ErrChangelogNotFound
	}

	var parsedSyncedAt *time.Time
	if req.ExternalSyncedAt != nil && strings.TrimSpace(*req.ExternalSyncedAt) != "" {
		t, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(*req.ExternalSyncedAt))
		if parseErr != nil {
			return AdminChangelogMutationResponse{}, changelogAPIError{sentinel: ErrChangelogBadRequest, message: "external_synced_at must be RFC3339"}
		}
		utc := t.UTC()
		parsedSyncedAt = &utc
	}

	updated, prevStatus, err := b.store.UpdateChangelog(ctx, id, store.ChangelogPatchInput{
		Slug:             req.Slug,
		Version:          req.Version,
		Categories:       req.Categories,
		Status:           req.Status,
		NotifyOnJoin:     req.NotifyOnJoin,
		TitleJA:          req.TitleJA,
		BodyJA:           req.BodyJA,
		TitleEN:          req.TitleEN,
		BodyEN:           req.BodyEN,
		GitFromRef:       req.GitFromRef,
		GitToSHA:         req.GitToSHA,
		GitHubReleaseID:  req.GitHubReleaseID,
		GitHubReleaseURL: req.GitHubReleaseURL,
		ExternalSyncedAt: parsedSyncedAt,
	}, now)
	if err != nil {
		return AdminChangelogMutationResponse{}, mapStoreChangelogError(err)
	}
	if updated == nil {
		return AdminChangelogMutationResponse{}, ErrChangelogNotFound
	}
	b.invalidateChangelogCache()

	resultEnt := *updated
	var (
		crossposted bool
		discordWarn string
	)
	transitioned := prevStatus != store.ChangelogStatusPublished && resultEnt.Status == store.ChangelogStatusPublished
	if !req.SkipDiscordNotify && transitioned {
		resultEnt, crossposted, discordWarn = b.postOrUpdateChangelogAnnouncement(ctx, resultEnt, false)
		if resultEnt.ReviewMessageID != "" {
			resultEnt, _ = b.postOrUpdateChangelogReview(ctx, resultEnt, "Web admin")
		}
	}

	counts, err := b.store.CountChangelog(ctx)
	if err != nil {
		return AdminChangelogMutationResponse{}, err
	}
	return AdminChangelogMutationResponse{
		Timestamp:               now.Format(time.RFC3339),
		TransitionedToPublished: transitioned,
		Crossposted:             crossposted,
		DiscordWarning:          discordWarn,
		Item:                    toAdminChangelogItem(resultEnt),
		Counts:                  counts,
	}, nil
}

// AdminSyncChangelogDiscord explicitly edits the existing official #announcements Discord message
// (or posts a new one if none was posted yet) for a published changelog entry.
func (b *Bot) AdminSyncChangelogDiscord(ctx context.Context, id int64) (AdminChangelogMutationResponse, error) {
	now := b.nowFn().UTC()
	if id <= 0 || b.store == nil {
		return AdminChangelogMutationResponse{}, ErrChangelogNotFound
	}
	ent, err := b.store.GetChangelogByID(ctx, id)
	if err != nil {
		return AdminChangelogMutationResponse{}, err
	}
	if ent == nil {
		return AdminChangelogMutationResponse{}, ErrChangelogNotFound
	}
	if ent.Status != store.ChangelogStatusPublished {
		return AdminChangelogMutationResponse{}, changelogAPIError{
			sentinel: ErrChangelogBadRequest,
			message:  "only published changelog entries can be synced to Discord",
		}
	}
	syncedEnt, crossposted, warn := b.postOrUpdateChangelogAnnouncement(ctx, *ent, true)
	b.invalidateChangelogCache()
	counts, err := b.store.CountChangelog(ctx)
	if err != nil {
		return AdminChangelogMutationResponse{}, err
	}
	return AdminChangelogMutationResponse{
		Timestamp:      now.Format(time.RFC3339),
		Crossposted:    crossposted,
		DiscordWarning: warn,
		Item:           toAdminChangelogItem(syncedEnt),
		Counts:         counts,
	}, nil
}

// AdminNotifyChangelogDraftFailure posts a Gemini draft generation failure alert to the official review channel.
func (b *Bot) AdminNotifyChangelogDraftFailure(ctx context.Context, req AdminChangelogDraftFailureRequest) (AdminChangelogDraftFailureResponse, error) {
	now := b.nowFn().UTC()
	if strings.TrimSpace(req.Reason) == "" {
		return AdminChangelogDraftFailureResponse{}, changelogAPIError{
			sentinel: ErrChangelogBadRequest,
			message:  "reason is required",
		}
	}
	msgID, err := b.postChangelogDraftFailure(ctx, req)
	if err != nil {
		return AdminChangelogDraftFailureResponse{}, err
	}
	return AdminChangelogDraftFailureResponse{
		Timestamp: now.Format(time.RFC3339),
		Notified:  msgID != "",
		MessageID: msgID,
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
