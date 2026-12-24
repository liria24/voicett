package speech

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

type apiSpeakerStyle struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

type apiSpeaker struct {
	Name        string            `json:"name"`
	SpeakerUUID string            `json:"speaker_uuid"`
	Styles      []apiSpeakerStyle `json:"styles"`
}

func isTalkStyleType(styleType string) bool {
	return styleType == "" ||
		strings.EqualFold(styleType, "talk") ||
		strings.EqualFold(styleType, "streaming_talk")
}

// FetchSpeakers fetches available talk styles (including "streaming_talk" from VOICEVOX 0.17.x)
// from GET /speakers, falling back to GET /v1/speakers on 404.
func (c *VoicevoxClient) FetchSpeakers(ctx context.Context) ([]Style, error) {
	if c.baseURL == "" {
		return nil, errors.New("speech: VOICEVOX_URL is not configured")
	}

	styles, status, err := c.fetchSpeakersPath(ctx, "/speakers")
	if status == http.StatusNotFound {
		styles, _, err = c.fetchSpeakersPath(ctx, "/v1/speakers")
	}
	if err != nil {
		return nil, err
	}
	return styles, nil
}

func (c *VoicevoxClient) fetchSpeakersPath(ctx context.Context, path string) ([]Style, int, error) {
	reqCtx, cancel := withDefaultTimeout(ctx, defaultVoicevoxControlRPCTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, 0, err
	}
	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("voicevox GET %s: %w", path, err)
	}
	defer drainAndCloseBody(resp.Body)

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, resp.StatusCode, fmt.Errorf("voicevox GET %s HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	styles, err := parseAPISpeakers(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("voicevox decode %s: %w", path, err)
	}
	return styles, resp.StatusCode, nil
}

func parseAPISpeakers(r io.Reader) ([]Style, error) {
	var speakers []apiSpeaker
	if err := json.NewDecoder(r).Decode(&speakers); err != nil {
		return nil, err
	}

	var styles []Style
	for _, sp := range speakers {
		for _, st := range sp.Styles {
			if !isTalkStyleType(st.Type) {
				continue
			}
			styles = append(styles, Style{
				ID:          st.ID,
				SpeakerName: sp.Name,
				StyleName:   st.Name,
				SpeakerUUID: sp.SpeakerUUID,
			})
		}
	}
	return styles, nil
}

// SyncCatalog fetches speakers from voicevox-go and updates the attached SpeakerCatalog + SQLite.
func (c *VoicevoxClient) SyncCatalog(ctx context.Context) error {
	if c.catalog == nil {
		return nil
	}
	styles, err := c.FetchSpeakers(ctx)
	if err != nil {
		return err
	}
	return c.catalog.UpdateFromSpeakers(ctx, styles)
}

// SyncCatalogIfNeeded triggers a non-blocking singleflight background speaker catalog refresh
// only when the catalog is missing/stale, voicevox-go is already known to be awake, and any
// failure backoff window has elapsed.
func (c *VoicevoxClient) SyncCatalogIfNeeded() {
	now := c.nowFn()
	if c.catalog == nil || !c.catalog.NeedsSync(now, c.catalogTTL) {
		return
	}
	if c.supervisor != nil && !c.supervisor.IsRunning() {
		return
	}
	c.catalogSyncMu.Lock()
	if !c.catalogSyncNextAllowed.IsZero() && now.Before(c.catalogSyncNextAllowed) {
		c.catalogSyncMu.Unlock()
		return
	}
	c.catalogSyncMu.Unlock()
	if !c.catalogSyncInFlight.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer c.catalogSyncInFlight.Store(false)
		_, _, _ = c.syncSF.Do("sync-speakers", func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := c.SyncCatalog(ctx); err != nil {
				c.recordCatalogSyncFailure()
				c.logger.Debug("background speaker catalog sync failed", slog.Any("err", err))
				return nil, err
			}
			c.resetCatalogSyncBackoff()
			c.logger.Info("synced dynamic voicevox speaker catalog", slog.Int("styles", len(c.catalog.All())))
			return nil, nil
		})
	}()
}

func (c *VoicevoxClient) recordCatalogSyncFailure() {
	c.catalogSyncMu.Lock()
	defer c.catalogSyncMu.Unlock()
	c.catalogSyncFailures++
	base := c.catalogSyncInitialBackoff
	if base <= 0 {
		base = defaultCatalogSyncInitialBackoff
	}
	maxBackoff := c.catalogSyncMaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultCatalogSyncMaxBackoff
	}
	delay := base
	for i := 1; i < c.catalogSyncFailures; i++ {
		delay *= 2
		if delay >= maxBackoff {
			delay = maxBackoff
			break
		}
	}
	if delay > maxBackoff {
		delay = maxBackoff
	}
	c.catalogSyncNextAllowed = c.nowFn().Add(delay)
}

func (c *VoicevoxClient) resetCatalogSyncBackoff() {
	c.catalogSyncMu.Lock()
	c.catalogSyncFailures = 0
	c.catalogSyncNextAllowed = time.Time{}
	c.catalogSyncMu.Unlock()
}
