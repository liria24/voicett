package speech

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ErrPolicyUnsupported is returned when voicevox-go does not expose PUT /v1/pool/policy (e.g. v0.4.0).
var ErrPolicyUnsupported = errors.New("speech: voicevox server does not support /v1/pool/policy")

// PrewarmLease represents an in-flight cooldown reservation that can be rolled back on failure.
type PrewarmLease struct {
	StyleID    int
	acquiredAt time.Time
	prev       time.Time
	hadPrev    bool
	valid      bool
}

// PrewarmTracker tracks per-style recent prewarm/synthesis timestamps to suppress redundant requests.
type PrewarmTracker struct {
	cooldown time.Duration
	nowFn    func() time.Time

	mu           sync.Mutex
	lastActivity map[int]time.Time
}

// NewPrewarmTracker creates a PrewarmTracker with the given cooldown (defaults to 30s).
func NewPrewarmTracker(cooldown time.Duration, nowFn ...func() time.Time) *PrewarmTracker {
	if cooldown <= 0 {
		cooldown = DefaultPrewarmCooldown
	}
	clock := time.Now
	if len(nowFn) > 0 && nowFn[0] != nil {
		clock = nowFn[0]
	}
	return &PrewarmTracker{
		cooldown:     cooldown,
		nowFn:        clock,
		lastActivity: make(map[int]time.Time),
	}
}

// RecordActivity records that styleID was just synthesized or explicitly prewarmed.
func (t *PrewarmTracker) RecordActivity(styleID int) {
	if t == nil {
		return
	}
	now := t.nowFn()
	t.mu.Lock()
	t.lastActivity[styleID] = now
	t.mu.Unlock()
}

// TryAcquirePrewarm reserves a cooldown slot if styleID has not been warmed/synthesized within
// the cooldown window. Call Rollback(lease) if the subsequent HTTP prewarm fails.
func (t *PrewarmTracker) TryAcquirePrewarm(styleID int) (PrewarmLease, bool) {
	if t == nil {
		return PrewarmLease{}, true
	}
	now := t.nowFn()
	t.mu.Lock()
	defer t.mu.Unlock()
	prev, hadPrev := t.lastActivity[styleID]
	if hadPrev && now.Sub(prev) < t.cooldown {
		return PrewarmLease{}, false
	}
	t.lastActivity[styleID] = now
	return PrewarmLease{
		StyleID:    styleID,
		acquiredAt: now,
		prev:       prev,
		hadPrev:    hadPrev,
		valid:      true,
	}, true
}

// Rollback releases a previously acquired cooldown slot if no newer activity superseded it.
func (t *PrewarmTracker) Rollback(lease PrewarmLease) {
	if t == nil || !lease.valid {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	cur, ok := t.lastActivity[lease.StyleID]
	if !ok || !cur.Equal(lease.acquiredAt) {
		return
	}
	if lease.hadPrev {
		t.lastActivity[lease.StyleID] = lease.prev
	} else {
		delete(t.lastActivity, lease.StyleID)
	}
}

// Reset clears recorded style timestamps (called after /v1/unload).
func (t *PrewarmTracker) Reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	clear(t.lastActivity)
	t.mu.Unlock()
}

type prewarmRequest struct {
	StyleIDs  []int `json:"style_ids"`
	Unclaimed bool  `json:"unclaimed"`
}

type prewarmResponseBody struct {
	Results []struct {
		ModelID string `json:"model_id"`
	} `json:"results"`
}

// Prewarm requests voicevox-go to preload styleIDs ahead of synthesis.
func (c *VoicevoxClient) Prewarm(ctx context.Context, styleIDs []int, unclaimed bool) error {
	if len(styleIDs) == 0 {
		return nil
	}
	if c.baseURL == "" {
		return errors.New("speech: VOICEVOX_URL is not configured")
	}

	if c.supervisor == nil && c.beforeLoad != nil && (c.wakeup == nil || !c.wakeup.IsRecentlyAwake()) {
		c.beforeLoad(ctx)
	}
	endActivity := c.beginActivity()
	defer endActivity()

	var gen uint64
	if c.supervisor != nil {
		var err error
		gen, err = c.supervisor.ensureRunningGen(ctx)
		if err != nil {
			return err
		}
	} else if c.wakeup != nil {
		if err := c.wakeup.EnsureAwake(ctx); err != nil {
			return err
		}
	}

	modelIDs, err := c.postPrewarm(ctx, styleIDs, unclaimed)
	if err != nil {
		if c.supervisor != nil {
			if ctx.Err() == nil && isEmbeddedRetryable(err) {
				if recErr := c.supervisor.RecoverFromError(ctx, gen); recErr != nil {
					return recErr
				}
				modelIDs, err = c.postPrewarm(ctx, styleIDs, unclaimed)
			}
		} else if c.wakeup != nil && isRemoteRetryable(err) {
			c.wakeup.MarkPossiblySleeping()
			if wakeErr := c.wakeup.EnsureAwake(ctx); wakeErr != nil {
				return wakeErr
			}
			modelIDs, err = c.postPrewarm(ctx, styleIDs, unclaimed)
		}
		if err != nil {
			return err
		}
	}

	if c.supervisor != nil {
		c.supervisor.MarkWorkSucceeded()
	} else if c.wakeup != nil {
		c.wakeup.MarkAwake()
	}
	if c.prewarm != nil {
		for _, id := range styleIDs {
			c.prewarm.RecordActivity(id)
		}
	}
	if len(modelIDs) > 0 {
		for _, mid := range modelIDs {
			c.notifyModelUsed(mid, 0)
		}
	} else {
		for _, id := range styleIDs {
			c.notifyModelUsed("", id)
		}
	}
	c.SyncCatalogIfNeeded()
	return nil
}

func (c *VoicevoxClient) postPrewarm(ctx context.Context, styleIDs []int, unclaimed bool) ([]string, error) {
	reqCtx, cancel := withDefaultTimeout(ctx, defaultVoicevoxPrewarmRPCTimeout)
	defer cancel()

	bodyBytes, err := json.Marshal(prewarmRequest{
		StyleIDs:  styleIDs,
		Unclaimed: unclaimed,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.baseURL+"/v1/prewarm", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, &udsTransportError{op: "voicevox /v1/prewarm", err: err}
	}
	defer drainAndCloseBody(resp.Body)

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, &udsHTTPError{
			op:     "voicevox /v1/prewarm",
			status: resp.StatusCode,
			body:   strings.TrimSpace(string(body)),
		}
	}

	var parsed prewarmResponseBody
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&parsed); err != nil {
		return nil, nil
	}
	var modelIDs []string
	seen := make(map[string]struct{}, len(parsed.Results))
	for _, r := range parsed.Results {
		mid := strings.TrimSpace(r.ModelID)
		if mid == "" {
			continue
		}
		if _, dup := seen[mid]; dup {
			continue
		}
		seen[mid] = struct{}{}
		modelIDs = append(modelIDs, mid)
	}
	return modelIDs, nil
}

type unloadRequest struct {
	All bool `json:"all"`
}

// UnloadAll sends POST /v1/unload {"all": true} ONLY if voicevox-go is currently running
// (embedded mode) or was recently awake (remote Serverless mode).
func (c *VoicevoxClient) UnloadAll(ctx context.Context) error {
	if c.baseURL == "" {
		return nil
	}
	var targets []*http.Client
	if c.pool != nil {
		for _, sup := range c.pool.RunningSupervisors() {
			targets = append(targets, sup.HTTPClient())
		}
		if len(targets) == 0 {
			return nil
		}
	} else if c.supervisor != nil {
		if !c.supervisor.IsRunning() {
			return nil
		}
		targets = []*http.Client{c.httpClient}
	} else {
		if c.wakeup != nil && !c.wakeup.IsRecentlyAwake() {
			return nil
		}
		targets = []*http.Client{c.httpClient}
	}

	reqCtx, cancel := withDefaultTimeout(ctx, defaultVoicevoxControlRPCTimeout)
	defer cancel()

	bodyBytes, err := json.Marshal(unloadRequest{All: true})
	if err != nil {
		return err
	}
	var firstErr error
	for _, client := range targets {
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.baseURL+"/v1/unload", bytes.NewReader(bodyBytes))
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		c.applyAuth(req)

		resp, err := client.Do(req)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("voicevox /v1/unload: %w", err)
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			drainAndCloseBody(resp.Body)
			if firstErr == nil {
				firstErr = fmt.Errorf("voicevox /v1/unload HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			}
			continue
		}
		drainAndCloseBody(resp.Body)
	}
	if firstErr != nil {
		return firstErr
	}
	if c.prewarm != nil {
		c.prewarm.Reset()
	}
	return nil
}

// UpdatePoolPolicy pushes a dynamic residency policy to PUT /v1/pool/policy ONLY when
// voicevox-go is already running (embedded) or recently awake (remote). Never wakes a sleeping server.
func (c *VoicevoxClient) UpdatePoolPolicy(ctx context.Context, policy VoicevoxPoolPolicy) error {
	if c == nil || c.baseURL == "" {
		return nil
	}
	var targets []*http.Client
	if c.pool != nil {
		for _, sup := range c.pool.RunningSupervisors() {
			targets = append(targets, sup.HTTPClient())
		}
		if len(targets) == 0 {
			return nil
		}
		policy = c.pool.PolicyForWorker(policy)
	} else if c.supervisor != nil {
		if !c.supervisor.IsRunning() {
			return nil
		}
		targets = []*http.Client{c.httpClient}
	} else {
		if c.wakeup != nil && !c.wakeup.IsRecentlyAwake() {
			return nil
		}
		targets = []*http.Client{c.httpClient}
	}

	reqCtx, cancel := withDefaultTimeout(ctx, defaultVoicevoxControlRPCTimeout)
	defer cancel()

	bodyBytes, err := json.Marshal(policy)
	if err != nil {
		return fmt.Errorf("voicevox marshal /v1/pool/policy: %w", err)
	}
	var firstErr error
	for _, client := range targets {
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPut, c.baseURL+"/v1/pool/policy", bytes.NewReader(bodyBytes))
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		c.applyAuth(req)

		resp, err := client.Do(req)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("voicevox PUT /v1/pool/policy: %w", err)
			}
			continue
		}
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
			drainAndCloseBody(resp.Body)
			if c.policyWarned.CompareAndSwap(false, true) {
				c.logger.Debug("voicevox server does not support PUT /v1/pool/policy; ignoring dynamically", slog.Int("status", resp.StatusCode))
			}
			return ErrPolicyUnsupported
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			drainAndCloseBody(resp.Body)
			if firstErr == nil {
				firstErr = fmt.Errorf("voicevox PUT /v1/pool/policy HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			}
			continue
		}
		drainAndCloseBody(resp.Body)
	}
	return firstErr
}
