package bot

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/liria24/voicett/internal/store"
)

var (
	// ErrFeedbackNotFound reports that no feedback item matched the requested ID.
	ErrFeedbackNotFound = errors.New("feedback not found")
	// ErrInvalidFeedbackStatus reports that the requested status is not open or resolved.
	ErrInvalidFeedbackStatus = errors.New("invalid feedback status")
)

// AdminFeedbackItem represents one Discord user feedback submission for the web admin console
// using only keyed pseudonymous identifiers (zero usernames, guild names, or raw Snowflake IDs).
type AdminFeedbackItem struct {
	ID          int64  `json:"id"`
	Category    string `json:"category"`
	Message     string `json:"message"`
	Status      string `json:"status"`
	GuildKey    string `json:"guild_key"`
	UserKey     string `json:"user_key"`
	GuildBanned bool   `json:"guild_banned,omitempty"`
	UserBanned  bool   `json:"user_banned,omitempty"`
	CreatedAt   string `json:"created_at"`
	ResolvedAt  string `json:"resolved_at,omitempty"`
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

// AdminFeedbackDeleteResponse is served by OIDC-protected DELETE /v1/admin/feedback/{id}.
type AdminFeedbackDeleteResponse struct {
	Timestamp string               `json:"timestamp"`
	Deleted   bool                 `json:"deleted"`
	ID        int64                `json:"id"`
	Counts    store.FeedbackCounts `json:"counts"`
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
	guildKey := b.pseudonymizeDiscordGuild(ent.GuildID)
	userKey := b.pseudonymizeDiscordUser(ent.UserID)
	resolvedAt := ""
	if ent.ResolvedAt != nil && !ent.ResolvedAt.IsZero() {
		resolvedAt = ent.ResolvedAt.UTC().Format(time.RFC3339)
	}
	return AdminFeedbackItem{
		ID:          ent.ID,
		Category:    ent.Category,
		Message:     ent.Message,
		Status:      ent.Status,
		GuildKey:    guildKey,
		UserKey:     userKey,
		GuildBanned: b.isSubjectKeyBanned(store.SubjectTypeDiscordGuild, guildKey, store.BanScopeFeedback),
		UserBanned:  b.isSubjectKeyBanned(store.SubjectTypeDiscordUser, userKey, store.BanScopeFeedback),
		CreatedAt:   ent.CreatedAt.UTC().Format(time.RFC3339),
		ResolvedAt:  resolvedAt,
	}
}

// AdminListFeedback returns persisted Discord user feedback for the admin console.
func (b *Bot) AdminListFeedback(ctx context.Context, statusParam string, limit int) (AdminFeedbackListResponse, error) {
	b.runRetentionPurgeIfDue(ctx)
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
	if normStatus == store.FeedbackStatusResolved {
		b.scheduleNextRetentionPurge(now.Add(store.ResolvedFeedbackRetentionPeriod).Unix())
	} else {
		b.recomputeNextRetentionPurge(ctx)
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

// AdminDeleteFeedback permanently deletes a single feedback entry by ID.
func (b *Bot) AdminDeleteFeedback(ctx context.Context, id int64) (AdminFeedbackDeleteResponse, error) {
	now := b.nowFn().UTC()
	if id <= 0 || b.store == nil {
		return AdminFeedbackDeleteResponse{}, ErrFeedbackNotFound
	}
	deleted, err := b.store.DeleteFeedback(ctx, id)
	if err != nil {
		return AdminFeedbackDeleteResponse{}, err
	}
	if !deleted {
		return AdminFeedbackDeleteResponse{}, ErrFeedbackNotFound
	}
	b.recomputeNextRetentionPurge(ctx)
	counts, err := b.store.CountFeedback(ctx)
	if err != nil {
		return AdminFeedbackDeleteResponse{}, err
	}
	return AdminFeedbackDeleteResponse{
		Timestamp: now.Format(time.RFC3339),
		Deleted:   true,
		ID:        id,
		Counts:    counts,
	}, nil
}
