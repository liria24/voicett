package bot

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/liria24/voicett/internal/store"
)

var (
	// ErrChangelogNotFound reports that no changelog entry matched the requested ID.
	ErrChangelogNotFound = errors.New("changelog entry not found")
	// ErrChangelogBadRequest maps invalid changelog input or disallowed delete operations.
	ErrChangelogBadRequest = errors.New("invalid changelog request")
	// ErrChangelogConflict maps duplicate version/slug creation/update attempts or overwriting published releases.
	ErrChangelogConflict = errors.New("changelog version conflict")
)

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

type changelogMutationOpts struct {
	created           bool
	transitioned      bool
	notifyReview      bool
	skipDiscordNotify bool
}

func (b *Bot) finishChangelogMutation(ctx context.Context, now time.Time, ent store.ChangelogEntry, opts changelogMutationOpts) (AdminChangelogMutationResponse, error) {
	b.invalidateChangelogCache()

	var (
		crossposted bool
		discordWarn string
	)
	if !opts.skipDiscordNotify {
		if opts.transitioned {
			ent, crossposted, discordWarn = b.postOrUpdateChangelogAnnouncement(ctx, ent, false)
			if ent.ReviewMessageID != "" {
				ent, _ = b.postOrUpdateChangelogReview(ctx, ent, "Web admin")
			}
		} else if opts.notifyReview && ent.Status == store.ChangelogStatusDraft {
			ent, discordWarn = b.postOrUpdateChangelogReview(ctx, ent, "")
		}
	}

	return b.buildChangelogMutationResponse(ctx, now, ent, opts.created, opts.transitioned, crossposted, discordWarn)
}

func (b *Bot) buildChangelogMutationResponse(
	ctx context.Context,
	now time.Time,
	ent store.ChangelogEntry,
	created, transitioned, crossposted bool,
	discordWarn string,
) (AdminChangelogMutationResponse, error) {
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
		Item:                    toAdminChangelogItem(ent),
		Counts:                  counts,
	}, nil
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
	return b.finishChangelogMutation(ctx, now, created, changelogMutationOpts{
		created:      true,
		transitioned: created.Status == store.ChangelogStatusPublished,
		notifyReview: req.NotifyReview,
	})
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
	return b.finishChangelogMutation(ctx, now, entry, changelogMutationOpts{
		created:      created,
		transitioned: prevStatus != store.ChangelogStatusPublished && entry.Status == store.ChangelogStatusPublished,
		notifyReview: req.NotifyReview,
	})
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
	return b.finishChangelogMutation(ctx, now, *updated, changelogMutationOpts{
		transitioned:      prevStatus != store.ChangelogStatusPublished && updated.Status == store.ChangelogStatusPublished,
		skipDiscordNotify: req.SkipDiscordNotify,
	})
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
	return b.buildChangelogMutationResponse(ctx, now, syncedEnt, false, false, crossposted, warn)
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
