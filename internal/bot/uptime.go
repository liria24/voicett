package bot

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/liria24/voicett/internal/store"
)

const (
	uptimeSampleInterval = time.Minute
	uptimeFlushInterval  = 5 * time.Minute
	uptimeRetentionDays  = 95
)

// AdminUptimeBucket represents one vertical bar on the status uptime strip.
type AdminUptimeBucket struct {
	StartUnix       int64   `json:"start_unix"`
	EndUnix         int64   `json:"end_unix"`
	Label           string  `json:"label"`
	Status          string  `json:"status"` // "operational" | "degraded" | "down" | "no_data"
	UptimePct       float64 `json:"uptime_pct"`
	OnlineMinutes   int64   `json:"online_minutes"`
	ExpectedMinutes int64   `json:"expected_minutes"`
	DowntimeMinutes int64   `json:"downtime_minutes"`
}

// AdminUptimeResponse is served by OIDC-protected GET /v1/admin/uptime.
type AdminUptimeResponse struct {
	Timestamp            string              `json:"timestamp"`
	Window               string              `json:"window"`
	OverallPct           float64             `json:"overall_pct"`
	HasData              bool                `json:"has_data"`
	TrackedSince         string              `json:"tracked_since,omitempty"`
	TotalDowntimeMinutes int64               `json:"total_downtime_minutes"`
	Buckets              []AdminUptimeBucket `json:"buckets"`
}

// AdminDailyActivityResponse is served by OIDC-protected GET /v1/admin/activity.
type AdminDailyActivityResponse struct {
	Timestamp     string                   `json:"timestamp"`
	Days          int                      `json:"days"`
	TotalRequests int64                    `json:"total_requests"`
	ActiveDays    int                      `json:"active_days"`
	MaxRequests   int64                    `json:"max_requests"`
	Items         []store.DailyActivityRow `json:"items"`
}

type uptimeTracker struct {
	mu              sync.Mutex
	curHour         int64
	pendingOnline   int64
	pendingDegraded int64
	firstSampleAt   int64
	lastFlush       time.Time
	lastPrune       time.Time
}

func newUptimeTracker() *uptimeTracker {
	return &uptimeTracker{}
}

// RecordSample records one 1-minute sample and returns any completed previous hour row to flush.
func (u *uptimeTracker) RecordSample(now time.Time, online bool) (*store.UptimeHourlyRow, bool) {
	nowUTC := now.UTC()
	hourStart := nowUTC.Truncate(time.Hour).Unix()
	nowUnix := nowUTC.Unix()

	u.mu.Lock()
	defer u.mu.Unlock()

	var rotated *store.UptimeHourlyRow
	if u.curHour != 0 && u.curHour != hourStart && (u.pendingOnline > 0 || u.pendingDegraded > 0) {
		rotated = &store.UptimeHourlyRow{
			HourStart:       u.curHour,
			OnlineSamples:   u.pendingOnline,
			DegradedSamples: u.pendingDegraded,
			FirstSampleAt:   u.firstSampleAt,
		}
		u.pendingOnline = 0
		u.pendingDegraded = 0
		u.firstSampleAt = 0
		u.lastFlush = nowUTC
	}

	if u.curHour != hourStart {
		u.curHour = hourStart
		u.firstSampleAt = nowUnix
	} else if u.firstSampleAt == 0 || nowUnix < u.firstSampleAt {
		u.firstSampleAt = nowUnix
	}

	if online {
		u.pendingOnline++
	} else {
		u.pendingDegraded++
	}

	shouldFlush := u.lastFlush.IsZero() || nowUTC.Sub(u.lastFlush) >= uptimeFlushInterval
	return rotated, shouldFlush
}

// TakePending drains the current pending delta for persistence.
func (u *uptimeTracker) TakePending(now time.Time) *store.UptimeHourlyRow {
	nowUTC := now.UTC()
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.curHour == 0 || (u.pendingOnline == 0 && u.pendingDegraded == 0) {
		return nil
	}
	row := &store.UptimeHourlyRow{
		HourStart:       u.curHour,
		OnlineSamples:   u.pendingOnline,
		DegradedSamples: u.pendingDegraded,
		FirstSampleAt:   u.firstSampleAt,
	}
	u.pendingOnline = 0
	u.pendingDegraded = 0
	u.lastFlush = nowUTC
	return row
}

// PeekPending returns a copy of any un-flushed samples without clearing them.
func (u *uptimeTracker) PeekPending() *store.UptimeHourlyRow {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.curHour == 0 || (u.pendingOnline == 0 && u.pendingDegraded == 0) {
		return nil
	}
	return &store.UptimeHourlyRow{
		HourStart:       u.curHour,
		OnlineSamples:   u.pendingOnline,
		DegradedSamples: u.pendingDegraded,
		FirstSampleAt:   u.firstSampleAt,
	}
}

func (u *uptimeTracker) ShouldPrune(now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.lastPrune.IsZero() || now.UTC().Sub(u.lastPrune) >= 24*time.Hour {
		u.lastPrune = now.UTC()
		return true
	}
	return false
}

func (b *Bot) flushUptimeRow(ctx context.Context, row *store.UptimeHourlyRow, now time.Time) {
	if row == nil || b.store == nil {
		return
	}
	if err := b.store.UpsertUptimeHourly(ctx, *row); err != nil {
		b.logger.Warn("failed to persist uptime hourly heartbeat", slog.Any("err", err))
		return
	}
	if b.uptime.ShouldPrune(now) {
		cutoff := now.UTC().Add(-uptimeRetentionDays * 24 * time.Hour)
		if _, err := b.store.PruneUptimeHourly(ctx, cutoff); err != nil {
			b.logger.Warn("failed to prune old uptime hourly rows", slog.Any("err", err))
		}
	}
}

func (b *Bot) runUptimeLoop(ctx context.Context) {
	if b.uptime == nil {
		return
	}
	recordAndFlush := func() {
		now := b.nowFn().UTC()
		rotated, shouldFlush := b.uptime.RecordSample(now, b.healthy.Load())
		if rotated != nil {
			fCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			b.flushUptimeRow(fCtx, rotated, now)
			cancel()
		}
		if shouldFlush {
			if pending := b.uptime.TakePending(now); pending != nil {
				fCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				b.flushUptimeRow(fCtx, pending, now)
				cancel()
			}
		}
	}

	recordAndFlush()
	ticker := time.NewTicker(uptimeSampleInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			recordAndFlush()
		}
	}
}

func normalizeUptimeWindow(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "30d":
		return "30d"
	case "90d":
		return "90d"
	default:
		return "72h"
	}
}

func expectedHourMinutes(hourStart, earliestSample, nowUnix int64) int64 {
	hourEnd := hourStart + 3600
	if earliestSample <= 0 || hourEnd <= earliestSample {
		return 0
	}
	effectiveStart := max(hourStart, earliestSample)
	effectiveEnd := min(hourEnd, nowUnix)
	if effectiveEnd <= effectiveStart {
		if nowUnix >= earliestSample && hourStart == (nowUnix/3600)*3600 {
			return 1
		}
		return 0
	}
	elapsedSecs := effectiveEnd - effectiveStart
	mins := (elapsedSecs + 59) / 60
	if mins < 1 {
		mins = 1
	}
	if mins > 60 {
		mins = 60
	}
	return mins
}

func classifyUptimeStatus(expected, online, degraded int64, isDaily bool) (string, float64, int64) {
	if expected <= 0 {
		return "no_data", 0, 0
	}
	clampedOnline := min(online, expected)
	down := max(int64(0), expected-clampedOnline)
	pct := math.Round((float64(clampedOnline)/float64(expected))*10000) / 100
	if pct > 100 {
		pct = 100
	}

	if down == 0 && degraded == 0 {
		return "operational", 100, 0
	}
	if isDaily {
		if down <= 1 && degraded == 0 {
			return "operational", pct, down
		}
		if pct >= 98.0 {
			return "degraded", pct, down
		}
		return "down", pct, down
	}

	// Hourly bar (expected up to 60 minutes)
	if down <= 1 && degraded == 0 {
		return "operational", pct, down
	}
	if pct >= 90.0 {
		return "degraded", pct, down
	}
	return "down", pct, down
}

// AdminUptimeSnapshot returns vertical bar buckets for 72h (hourly), 30d (daily), or 90d (daily).
func (b *Bot) AdminUptimeSnapshot(ctx context.Context, windowParam string) (AdminUptimeResponse, error) {
	now := b.nowFn().UTC()
	nowUnix := now.Unix()
	window := normalizeUptimeWindow(windowParam)

	var (
		since      time.Time
		bucketSecs int64
		numBuckets int
		isDaily    bool
	)
	switch window {
	case "30d":
		isDaily = true
		numBuckets = 30
		bucketSecs = 86400
		todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		since = todayStart.AddDate(0, 0, -(numBuckets - 1))
	case "90d":
		isDaily = true
		numBuckets = 90
		bucketSecs = 86400
		todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		since = todayStart.AddDate(0, 0, -(numBuckets - 1))
	default:
		isDaily = false
		numBuckets = 72
		bucketSecs = 3600
		curHourStart := now.Truncate(time.Hour)
		since = curHourStart.Add(-time.Duration(numBuckets-1) * time.Hour)
	}

	hourMap := make(map[int64]store.UptimeHourlyRow)
	var earliest int64
	if b.store != nil {
		rows, dbEarliest, err := b.store.QueryUptimeHourly(ctx, since)
		if err != nil {
			return AdminUptimeResponse{}, err
		}
		earliest = dbEarliest
		for _, r := range rows {
			hourMap[r.HourStart] = r
		}
	}

	if b.uptime != nil {
		if pending := b.uptime.PeekPending(); pending != nil {
			cur := hourMap[pending.HourStart]
			cur.HourStart = pending.HourStart
			cur.OnlineSamples = min(60, cur.OnlineSamples+pending.OnlineSamples)
			cur.DegradedSamples = min(60, cur.DegradedSamples+pending.DegradedSamples)
			if cur.FirstSampleAt == 0 || (pending.FirstSampleAt > 0 && pending.FirstSampleAt < cur.FirstSampleAt) {
				cur.FirstSampleAt = pending.FirstSampleAt
			}
			hourMap[pending.HourStart] = cur
			if pending.FirstSampleAt > 0 && (earliest == 0 || pending.FirstSampleAt < earliest) {
				earliest = pending.FirstSampleAt
			}
		}
	}

	buckets := make([]AdminUptimeBucket, 0, numBuckets)
	var totalExpected, totalOnline, totalDown int64

	for i := 0; i < numBuckets; i++ {
		bStart := since.Unix() + int64(i)*bucketSecs
		bEnd := bStart + bucketSecs

		var expMins, onMins, degMins int64
		for h := bStart; h < bEnd; h += 3600 {
			hExp := expectedHourMinutes(h, earliest, nowUnix)
			if hExp <= 0 {
				continue
			}
			expMins += hExp
			if row, ok := hourMap[h]; ok {
				onMins += min(hExp, row.OnlineSamples)
				degMins += min(hExp, row.DegradedSamples)
			}
		}

		status, pct, downMins := classifyUptimeStatus(expMins, onMins, degMins, isDaily)
		if expMins > 0 {
			totalExpected += expMins
			totalOnline += min(onMins, expMins)
			totalDown += downMins
		}

		var label string
		if isDaily {
			label = time.Unix(bStart, 0).UTC().Format("2006-01-02")
		} else {
			label = time.Unix(bStart, 0).UTC().Format(time.RFC3339)
		}

		buckets = append(buckets, AdminUptimeBucket{
			StartUnix:       bStart,
			EndUnix:         bEnd,
			Label:           label,
			Status:          status,
			UptimePct:       pct,
			OnlineMinutes:   min(onMins, expMins),
			ExpectedMinutes: expMins,
			DowntimeMinutes: downMins,
		})
	}

	var overallPct float64
	hasData := totalExpected > 0
	if hasData {
		overallPct = math.Round((float64(totalOnline)/float64(totalExpected))*10000) / 100
		if overallPct > 100 {
			overallPct = 100
		}
	}
	trackedSince := ""
	if earliest > 0 {
		trackedSince = time.Unix(earliest, 0).UTC().Format(time.RFC3339)
	}

	return AdminUptimeResponse{
		Timestamp:            now.Format(time.RFC3339),
		Window:               window,
		OverallPct:           overallPct,
		HasData:              hasData,
		TrackedSince:         trackedSince,
		TotalDowntimeMinutes: totalDown,
		Buckets:              buckets,
	}, nil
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
