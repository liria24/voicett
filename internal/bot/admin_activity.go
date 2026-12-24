package bot

import (
	"context"
	"time"

	"github.com/liria24/voicett/internal/store"
)

// AdminDailyActivityResponse is served by OIDC-protected GET /v1/admin/activity.
type AdminDailyActivityResponse struct {
	Timestamp     string                   `json:"timestamp"`
	Days          int                      `json:"days"`
	TotalRequests int64                    `json:"total_requests"`
	ActiveDays    int                      `json:"active_days"`
	MaxRequests   int64                    `json:"max_requests"`
	Items         []store.DailyActivityRow `json:"items"`
}

// AdminDailyActivitySnapshot returns daily aggregated usage for the contribution heatmap.
func (b *Bot) AdminDailyActivitySnapshot(ctx context.Context, days int) (AdminDailyActivityResponse, error) {
	now := b.nowFn().UTC()
	if days <= 0 {
		days = 365
	}
	if days < 30 {
		days = 30
	}
	if days > 365 {
		days = 365
	}

	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	since := todayStart.AddDate(0, 0, -(days - 1))

	items, err := b.telemetry.DailyActivitySince(ctx, since)
	if err != nil {
		return AdminDailyActivityResponse{}, err
	}

	var totalReqs, maxReqs int64
	activeDays := 0
	for _, it := range items {
		totalReqs += it.Requests
		if it.Requests > 0 || it.ActiveVCSeconds > 0 {
			activeDays++
		}
		if it.Requests > maxReqs {
			maxReqs = it.Requests
		}
	}

	return AdminDailyActivityResponse{
		Timestamp:     now.Format(time.RFC3339),
		Days:          days,
		TotalRequests: totalReqs,
		ActiveDays:    activeDays,
		MaxRequests:   maxReqs,
		Items:         items,
	}, nil
}
