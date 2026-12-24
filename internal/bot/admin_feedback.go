package bot

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/store"
)

var (
	// ErrFeedbackNotFound reports that no feedback item matched the requested ID.
	ErrFeedbackNotFound = errors.New("feedback not found")
	// ErrInvalidFeedbackStatus reports that the requested status is not open or resolved.
	ErrInvalidFeedbackStatus = errors.New("invalid feedback status")
)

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
