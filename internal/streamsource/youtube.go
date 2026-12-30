package streamsource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/store"
)

const (
	// DefaultYouTubeAPIBaseURL is the YouTube Data API v3 origin.
	DefaultYouTubeAPIBaseURL = "https://www.googleapis.com"

	// YouTube Data API v3 documented unit costs per call (C5).
	youtubeCostLiveBroadcastsList   = 1
	youtubeCostVideosList           = 1
	youtubeCostLiveChatMessagesList = 5

	youtubeHTTPTimeout          = 10 * time.Second
	youtubeMaxResponseBytes     = 2 * 1024 * 1024
	youtubeDefaultMaxResults    = 100
	youtubeMinMaxResults        = 25
	youtubeDedupRingSize        = 512
	youtubeDefaultMinPoll       = 5 * time.Second
	youtubeDefaultQuietPoll     = 15 * time.Second
	youtubeDefaultOfflinePoll   = 30 * time.Second
	youtubeDefaultBYOSearchPoll = 60 * time.Second
	youtubeBYOSearchBackoffMax  = 10 * time.Minute
	youtubeBackoffInitial       = 5 * time.Second
	youtubeBackoffMax           = 60 * time.Second
	youtubeRateLimitMinBackoff  = 30 * time.Second
	youtubeRateLimitMaxBackoff  = 5 * time.Minute
	youtubeTerminalAuthBackoff  = 10 * time.Minute
	youtubeQuotaRecheckCap      = 15 * time.Minute
	youtubeInitialBacklogGrace  = 10 * time.Second
	youtubeQuietStepThreshold   = 2
	youtubeQuietMaxThreshold    = 4
	youtubeMaxErrorReasonBytes  = 64

	// youtubeLiveChatFields projects only fields consumed by youtubeLiveChatListResponse,
	// cutting response payload size by ~60-70% to avoid response truncation on active chats.
	youtubeLiveChatFields = "nextPageToken,pollingIntervalMillis,offlineAt," +
		"items(id," +
		"snippet(type,publishedAt,displayMessage," +
		"textMessageDetails/messageText," +
		"superChatDetails/userComment," +
		"superStickerDetails/superStickerMetadata/altText," +
		"messageDeletedDetails/deletedMessageId," +
		"userBannedDetails/bannedUserDetails/channelId)," +
		"authorDetails(channelId,displayName,isChatOwner,isChatModerator,isChatSponsor))"
)

var (
	youtubeChannelIDRe = regexp.MustCompile(`^UC[A-Za-z0-9_-]{20,30}$`)
	youtubeVideoIDRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
)

// YouTubeQuotaStore atomically enforces the America/Los_Angeles (PT) daily YouTube Data API v3
// quota budget for shared OAuth mode (C5). Satisfied by *store.Store.
type YouTubeQuotaStore interface {
	ConsumeYouTubeQuota(ctx context.Context, now time.Time, units int, dailyBudget int) (bool, store.YouTubeQuotaDay, error)
}

// YouTubeConfig configures a Sleep-Safe adaptive YouTube Live Chat source (C5).
// When APIKey is non-empty, requests authenticate via the X-Goog-Api-Key header and bypass the
// shared OAuth daily quota ledger. When APIKey is empty, requests use TokenProvider ("google")
// and reserve exact YouTube Data API v3 units via QuotaStore before every HTTP call.
type YouTubeConfig struct {
	WorkspaceID       string
	SessionKey        session.SessionKey
	ExternalID        string // YouTube channel ID ("UC...") or 11-char live video ID
	ExpectedUserID    string
	GoogleAccountID   string // Optional explicit Google provider_account_id; empty resolves owner's linked Google account
	APIKey            string // Optional streamer BYO YouTube Data API v3 key (sent via X-Goog-Api-Key header only)
	APIBaseURL        string
	TokenProvider     TokenProvider
	QuotaStore        YouTubeQuotaStore
	DailyQuotaBudget  int
	OnMessage         func(session.InboundMessage)
	OnModeration      func(session.ModerationEvent)
	HTTPClient        *http.Client
	Logger            *slog.Logger
	Now               func() time.Time
	MinPollInterval   time.Duration
	QuietPollInterval time.Duration
	OfflinePoll       time.Duration
	BYOSearchPoll     time.Duration
	BackoffInitial    time.Duration
	BackoffMax        time.Duration
}

// YouTubeLiveChatSource polls YouTube Data API v3 live chat adaptively while OBS clients are connected,
// consuming zero quota when stopped (Sleep-Safe) and degrading gracefully on PT daily quota exhaustion (C5).
// Privacy invariant: chat text, display names, OAuth tokens, and BYO API keys are NEVER logged.
type YouTubeLiveChatSource struct {
	cfg               YouTubeConfig
	apiBaseURL        string
	httpClient        *http.Client
	logger            *slog.Logger
	nowFn             func() time.Time
	dailyBudget       int
	minPollInterval   time.Duration
	quietPollInterval time.Duration
	offlinePoll       time.Duration
	byoSearchPoll     time.Duration
	backoffInitial    time.Duration
	backoffMax        time.Duration
	maxResponseBytes  int64

	lifeMu  sync.Mutex
	started bool
	stopped bool
	cancel  context.CancelFunc
	doneCh  chan struct{}

	statusMu      sync.RWMutex
	connected     bool
	lastEventAt   time.Time
	lastErrorCode string

	seen seenIDRing
}

// NewYouTubeLiveChatSource constructs a YouTubeLiveChatSource ready to Start().
func NewYouTubeLiveChatSource(cfg YouTubeConfig) *YouTubeLiveChatSource {
	apiBase := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if apiBase == "" {
		apiBase = DefaultYouTubeAPIBaseURL
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: youtubeHTTPTimeout}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	budget := cfg.DailyQuotaBudget
	if budget == 0 {
		budget = store.DefaultYouTubeDailyQuotaBudget
	}
	minPoll := cfg.MinPollInterval
	if minPoll <= 0 {
		minPoll = youtubeDefaultMinPoll
	}
	quietPoll := cfg.QuietPollInterval
	if quietPoll < minPoll {
		quietPoll = max(youtubeDefaultQuietPoll, minPoll)
	}
	offlinePoll := cfg.OfflinePoll
	if offlinePoll <= 0 {
		offlinePoll = youtubeDefaultOfflinePoll
	}
	byoSearchPoll := cfg.BYOSearchPoll
	if byoSearchPoll <= 0 {
		byoSearchPoll = youtubeDefaultBYOSearchPoll
	}
	backoffInit := cfg.BackoffInitial
	if backoffInit <= 0 {
		backoffInit = youtubeBackoffInitial
	}
	backoffMax := cfg.BackoffMax
	if backoffMax <= 0 {
		backoffMax = youtubeBackoffMax
	}
	cfg.ExternalID = strings.TrimSpace(cfg.ExternalID)
	cfg.ExpectedUserID = strings.TrimSpace(cfg.ExpectedUserID)
	cfg.GoogleAccountID = strings.TrimSpace(cfg.GoogleAccountID)
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)

	return &YouTubeLiveChatSource{
		cfg:               cfg,
		apiBaseURL:        apiBase,
		httpClient:        client,
		logger:            logger.With(slog.String("component", "youtube-livechat"), slog.String("workspace_id", cfg.WorkspaceID), slog.String("external_id", cfg.ExternalID)),
		nowFn:             nowFn,
		dailyBudget:       budget,
		minPollInterval:   minPoll,
		quietPollInterval: quietPoll,
		offlinePoll:       offlinePoll,
		byoSearchPoll:     byoSearchPoll,
		backoffInitial:    backoffInit,
		backoffMax:        backoffMax,
		maxResponseBytes:  youtubeMaxResponseBytes,
		seen:              newSeenIDRing(youtubeDedupRingSize),
	}
}

// Start launches the background YouTube Live Chat polling loop. Calling Start multiple times is a no-op.
func (s *YouTubeLiveChatSource) Start(ctx context.Context) {
	s.lifeMu.Lock()
	if s.started || s.stopped {
		s.lifeMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.started = true
	s.cancel = cancel
	s.doneCh = make(chan struct{})
	s.lifeMu.Unlock()

	go func() {
		defer close(s.doneCh)
		s.runLoop(runCtx)
	}()
}

// Stop shuts down the background polling loop and waits until it exits.
func (s *YouTubeLiveChatSource) Stop() {
	s.lifeMu.Lock()
	if s.stopped {
		done := s.doneCh
		s.lifeMu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	s.stopped = true
	cancel := s.cancel
	done := s.doneCh
	s.lifeMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	s.setStatus(false, "")
}

// Status returns privacy-safe connection and error-code telemetry for Studio live status.
func (s *YouTubeLiveChatSource) Status() SourceStatus {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	return SourceStatus{
		Platform:      "youtube",
		ExternalID:    s.cfg.ExternalID,
		Connected:     s.connected,
		LastEventAt:   s.lastEventAt,
		LastErrorCode: s.lastErrorCode,
	}
}

func (s *YouTubeLiveChatSource) setStatus(connected bool, errCode string) {
	s.statusMu.Lock()
	s.connected = connected
	s.lastErrorCode = errCode
	s.statusMu.Unlock()
}

func (s *YouTubeLiveChatSource) markEvent(now time.Time) {
	s.statusMu.Lock()
	s.connected = true
	s.lastEventAt = now.UTC()
	s.lastErrorCode = ""
	s.statusMu.Unlock()
}

func (s *YouTubeLiveChatSource) useBYOKey() bool {
	return s.cfg.APIKey != ""
}

type youtubeAPIError struct {
	Status int
	Reason string
}

func (e *youtubeAPIError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("youtube api http %d (%s)", e.Status, e.Reason)
	}
	return fmt.Sprintf("youtube api http %d", e.Status)
}

var (
	errYouTubeQuotaExhausted    = errors.New("youtube quota exhausted")
	errYouTubeQuotaStore        = errors.New("youtube quota store error")
	errYouTubeInvalidExternalID = errors.New("youtube invalid external id")
	errYouTubeNoActiveChat      = errors.New("youtube no active live chat")
	errYouTubeResponseTooLarge  = errors.New("youtube response exceeded size limit")
)

func (s *YouTubeLiveChatSource) nextBYOSearchOfflineWait(current time.Duration) time.Duration {
	base := s.byoSearchPoll
	if base <= 0 {
		base = youtubeDefaultBYOSearchPoll
	}
	maxWait := min(base*10, youtubeBYOSearchBackoffMax)
	if maxWait < base {
		maxWait = base
	}
	switch {
	case current < base:
		return base
	case current < base*2:
		return min(base*2, maxWait)
	case current < base*5:
		return min(base*5, maxWait)
	default:
		return maxWait
	}
}

func (s *YouTubeLiveChatSource) runLoop(ctx context.Context) {
	backoff := s.backoffInitial
	pollMaxResults := youtubeDefaultMaxResults
	byoOfflineWait := s.byoSearchPoll
	var (
		activeChatID       string
		nextPageToken      string
		chatConnectedAt    time.Time
		emptyPolls         int
		forceTokenNext     bool
		authRefreshRetried bool
	)

	for {
		if ctx.Err() != nil {
			return
		}

		// Step 1: Resolve OAuth token if operating in shared OAuth mode.
		var accessToken string
		if !s.useBYOKey() {
			if s.dailyBudget < 0 {
				s.setStatus(false, "quota_disabled")
				if !sleepWithContext(ctx, youtubeTerminalAuthBackoff) {
					return
				}
				continue
			}
			if s.cfg.TokenProvider == nil || s.cfg.ExpectedUserID == "" {
				s.setStatus(false, "oauth_unconfigured")
				if !sleepWithContext(ctx, youtubeTerminalAuthBackoff) {
					return
				}
				continue
			}
			if s.cfg.QuotaStore == nil {
				s.setStatus(false, "quota_store_unavailable")
				if !sleepWithContext(ctx, youtubeTerminalAuthBackoff) {
					return
				}
				continue
			}
			tok, err := s.cfg.TokenProvider.GetAccessToken(ctx, "google", s.cfg.GoogleAccountID, s.cfg.ExpectedUserID, forceTokenNext)
			forceTokenNext = false
			if err != nil {
				authRefreshRetried = false
				errCode := "token_fetch_failed"
				wait := jitterBackoff(backoff, s.backoffMax, youtubeBackoffInitial)
				if errors.Is(err, ErrTokenRevoked) || errors.Is(err, ErrTokenNotFound) || errors.Is(err, ErrTokenForbidden) {
					errCode = "token_revoked"
					wait = youtubeTerminalAuthBackoff
				}
				s.setStatus(false, errCode)
				s.logger.Warn("youtube oauth token fetch failed", slog.String("error_code", errCode))
				if !sleepWithContext(ctx, wait) {
					return
				}
				backoff = min(backoff*2, s.backoffMax)
				continue
			}
			accessToken = tok.AccessToken
		}

		// Step 2: Discover active liveChatId when not yet attached to a live broadcast.
		if activeChatID == "" {
			chatID, err := s.discoverActiveLiveChatID(ctx, accessToken)
			if err != nil {
				var apiErr *youtubeAPIError
				switch {
				case errors.Is(err, errYouTubeNoActiveChat):
					authRefreshRetried = false
					s.setStatus(false, "")
					wait := s.offlinePoll
					if s.useBYOKey() && youtubeChannelIDRe.MatchString(s.cfg.ExternalID) {
						wait = byoOfflineWait
						byoOfflineWait = s.nextBYOSearchOfflineWait(byoOfflineWait)
					}
					if !sleepWithContext(ctx, wait) {
						return
					}
					backoff = s.backoffInitial
				case errors.Is(err, errYouTubeInvalidExternalID):
					authRefreshRetried = false
					s.setStatus(false, "invalid_external_id")
					s.logger.Warn("youtube source external_id is neither a UC channel ID nor an 11-char video ID; pausing")
					if !sleepWithContext(ctx, youtubeTerminalAuthBackoff) {
						return
					}
				case errors.Is(err, errYouTubeQuotaExhausted):
					authRefreshRetried = false
					s.setStatus(false, "quota_exhausted")
					s.logger.Warn("youtube shared daily quota exhausted; pausing live chat polling")
					if !sleepWithContext(ctx, s.quotaResetWait()) {
						return
					}
				case errors.Is(err, errYouTubeQuotaStore):
					authRefreshRetried = false
					if ctx.Err() != nil {
						return
					}
					s.setStatus(false, "quota_store_error")
					s.logger.Warn("youtube quota store reservation failed during discovery", slog.String("error_code", "quota_store_error"))
					if !sleepWithContext(ctx, jitterBackoff(backoff, s.backoffMax, youtubeBackoffInitial)) {
						return
					}
					backoff = min(backoff*2, s.backoffMax)
				case errors.As(err, &apiErr):
					wait, retryForce, nextBackoff, nextAuthRetried := s.handleAPIError(apiErr, backoff, authRefreshRetried)
					forceTokenNext = retryForce
					backoff = nextBackoff
					authRefreshRetried = nextAuthRetried
					if !sleepWithContext(ctx, wait) {
						return
					}
				default:
					authRefreshRetried = false
					if ctx.Err() != nil {
						return
					}
					s.setStatus(false, "network_error")
					s.logger.Warn("youtube live broadcast discovery failed", slog.String("error_code", "network_error"))
					if !sleepWithContext(ctx, jitterBackoff(backoff, s.backoffMax, youtubeBackoffInitial)) {
						return
					}
					backoff = min(backoff*2, s.backoffMax)
				}
				continue
			}

			authRefreshRetried = false
			activeChatID = chatID
			nextPageToken = ""
			chatConnectedAt = s.nowFn().UTC()
			emptyPolls = 0
			pollMaxResults = youtubeDefaultMaxResults
			byoOfflineWait = s.byoSearchPoll
			backoff = s.backoffInitial
			s.setStatus(true, "")
			s.logger.Info("attached to youtube live chat")
		}

		// Step 3: Poll liveChatMessages.list adaptively.
		isInitialPoll := nextPageToken == ""
		pollResp, err := s.pollLiveChatMessages(ctx, accessToken, activeChatID, nextPageToken, pollMaxResults)
		if err != nil {
			var apiErr *youtubeAPIError
			switch {
			case errors.Is(err, errYouTubeResponseTooLarge):
				authRefreshRetried = false
				nextMax := max(pollMaxResults/2, youtubeMinMaxResults)
				s.logger.Warn("youtube live chat response exceeded size cap; reducing maxResults",
					slog.Int("prev_max_results", pollMaxResults),
					slog.Int("next_max_results", nextMax),
				)
				pollMaxResults = nextMax
				s.setStatus(false, "response_too_large")
				if !sleepWithContext(ctx, jitterBackoff(backoff, s.backoffMax, youtubeBackoffInitial)) {
					return
				}
				backoff = min(backoff*2, s.backoffMax)
			case errors.Is(err, errYouTubeQuotaExhausted):
				authRefreshRetried = false
				s.setStatus(false, "quota_exhausted")
				s.logger.Warn("youtube shared daily quota exhausted during poll")
				if !sleepWithContext(ctx, s.quotaResetWait()) {
					return
				}
			case errors.Is(err, errYouTubeQuotaStore):
				authRefreshRetried = false
				if ctx.Err() != nil {
					return
				}
				s.setStatus(false, "quota_store_error")
				s.logger.Warn("youtube quota store reservation failed during poll", slog.String("error_code", "quota_store_error"))
				if !sleepWithContext(ctx, jitterBackoff(backoff, s.backoffMax, youtubeBackoffInitial)) {
					return
				}
				backoff = min(backoff*2, s.backoffMax)
			case errors.As(err, &apiErr):
				if isYouTubeChatClosedError(apiErr) {
					authRefreshRetried = false
					activeChatID = ""
					nextPageToken = ""
					emptyPolls = 0
					byoOfflineWait = s.byoSearchPoll
					s.setStatus(false, "")
					if !sleepWithContext(ctx, s.offlinePoll) {
						return
					}
					continue
				}
				wait, retryForce, nextBackoff, nextAuthRetried := s.handleAPIError(apiErr, backoff, authRefreshRetried)
				forceTokenNext = retryForce
				backoff = nextBackoff
				authRefreshRetried = nextAuthRetried
				if !sleepWithContext(ctx, wait) {
					return
				}
			default:
				authRefreshRetried = false
				if ctx.Err() != nil {
					return
				}
				s.setStatus(false, "network_error")
				s.logger.Warn("youtube live chat poll failed", slog.String("error_code", "network_error"))
				if !sleepWithContext(ctx, jitterBackoff(backoff, s.backoffMax, youtubeBackoffInitial)) {
					return
				}
				backoff = min(backoff*2, s.backoffMax)
			}
			continue
		}

		authRefreshRetried = false
		backoff = s.backoffInitial
		if pollMaxResults < youtubeDefaultMaxResults && len(pollResp.Items) < pollMaxResults/2 {
			pollMaxResults = min(pollMaxResults*2, youtubeDefaultMaxResults)
		}
		if pollResp.OfflineAt != "" {
			activeChatID = ""
			nextPageToken = ""
			emptyPolls = 0
			byoOfflineWait = s.byoSearchPoll
			s.setStatus(false, "")
			if !sleepWithContext(ctx, s.offlinePoll) {
				return
			}
			continue
		}

		if pollResp.NextPageToken != "" {
			nextPageToken = pollResp.NextPageToken
		}

		spoken, moderated := s.dispatchItems(pollResp.Items, isInitialPoll, chatConnectedAt)
		if spoken > 0 {
			emptyPolls = 0
			s.markEvent(s.nowFn())
		} else if moderated > 0 {
			// Moderation-only polls update lastEventAt but do not reset adaptive quiet-chat backoff.
			emptyPolls++
			s.markEvent(s.nowFn())
		} else {
			emptyPolls++
			s.setStatus(true, "")
		}

		wait := s.computePollDelay(pollResp.PollingIntervalMillis, emptyPolls)
		if !sleepWithContext(ctx, wait) {
			return
		}
	}
}

func (s *YouTubeLiveChatSource) handleAPIError(apiErr *youtubeAPIError, backoff time.Duration, authRefreshRetried bool) (wait time.Duration, forceRefresh bool, nextBackoff time.Duration, nextAuthRetried bool) {
	reason := strings.ToLower(strings.TrimSpace(apiErr.Reason))
	switch {
	case apiErr.Status == http.StatusUnauthorized && !s.useBYOKey():
		if authRefreshRetried {
			if inv, ok := s.cfg.TokenProvider.(tokenInvalidator); ok {
				inv.Invalidate("google", s.cfg.GoogleAccountID, s.cfg.ExpectedUserID)
			}
			s.setStatus(false, "token_revoked")
			s.logger.Warn("youtube oauth token rejected after forced refresh", slog.Int("status", apiErr.Status), slog.String("reason", reason))
			return youtubeTerminalAuthBackoff, false, s.backoffMax, false
		}
		s.setStatus(false, "token_refreshing")
		return time.Second, true, backoff, true
	case reason == "quotaexceeded" || reason == "dailylimitexceeded":
		s.setStatus(false, "quota_exhausted")
		s.logger.Warn("youtube api returned daily quota exceeded error", slog.Int("status", apiErr.Status), slog.String("reason", reason))
		if s.useBYOKey() {
			return youtubeTerminalAuthBackoff, false, s.backoffMax, false
		}
		return s.quotaResetWait(), false, s.backoffMax, false
	case reason == "ratelimitexceeded" || reason == "userratelimitexceeded":
		s.setStatus(false, "rate_limited")
		s.logger.Warn("youtube api returned transient rate limit error", slog.Int("status", apiErr.Status), slog.String("reason", reason))
		next := max(backoff, youtubeRateLimitMinBackoff)
		return jitterBackoff(next, youtubeRateLimitMaxBackoff, youtubeBackoffInitial), false, min(next*2, youtubeRateLimitMaxBackoff), false
	case reason == "keyinvalid" || reason == "api_key_invalid" || (s.useBYOKey() && apiErr.Status == http.StatusBadRequest && strings.Contains(reason, "key")):
		s.setStatus(false, "invalid_api_key")
		s.logger.Warn("youtube byo api key rejected", slog.Int("status", apiErr.Status), slog.String("reason", reason))
		return youtubeTerminalAuthBackoff, false, s.backoffMax, false
	case apiErr.Status == http.StatusForbidden && !s.useBYOKey() && (reason == "forbidden" || reason == "insufficientpermissions"):
		s.setStatus(false, "token_revoked")
		s.logger.Warn("youtube oauth permission denied", slog.Int("status", apiErr.Status), slog.String("reason", reason))
		return youtubeTerminalAuthBackoff, false, s.backoffMax, false
	default:
		code := fmt.Sprintf("api_http_%d", apiErr.Status)
		s.setStatus(false, code)
		s.logger.Warn("youtube api request failed", slog.Int("status", apiErr.Status), slog.String("reason", reason))
		return jitterBackoff(backoff, s.backoffMax, youtubeBackoffInitial), false, min(backoff*2, s.backoffMax), false
	}
}

func isYouTubeChatClosedError(apiErr *youtubeAPIError) bool {
	if apiErr == nil {
		return false
	}
	if apiErr.Status == http.StatusNotFound {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(apiErr.Reason)) {
	case "livechatended", "livechatdisabled", "livechatnotfound":
		return true
	default:
		return false
	}
}

func (s *YouTubeLiveChatSource) computePollDelay(serverMillis int, emptyPolls int) time.Duration {
	delay := s.minPollInterval
	if serverMillis > 0 {
		srv := time.Duration(serverMillis) * time.Millisecond
		if srv > delay {
			delay = srv
		}
	}
	// Adaptive quiet-chat backoff saves ~3x quota during slow stretches without sacrificing responsiveness.
	if emptyPolls >= youtubeQuietMaxThreshold {
		if s.quietPollInterval > delay {
			delay = s.quietPollInterval
		}
	} else if emptyPolls >= youtubeQuietStepThreshold {
		mid := (s.minPollInterval + s.quietPollInterval) / 2
		if mid > delay {
			delay = mid
		}
	}
	return delay
}

func (s *YouTubeLiveChatSource) quotaResetWait() time.Duration {
	now := s.nowFn().UTC()
	ptLoc := store.YouTubePTLocation()
	nowPT := now.In(ptLoc)
	nextMidnight := time.Date(nowPT.Year(), nowPT.Month(), nowPT.Day()+1, 0, 0, 5, 0, ptLoc)
	untilReset := nextMidnight.Sub(nowPT)
	if untilReset <= 0 || untilReset > youtubeQuotaRecheckCap {
		untilReset = youtubeQuotaRecheckCap
	}
	return untilReset + time.Duration(rand.IntN(5000))*time.Millisecond
}

func (s *YouTubeLiveChatSource) reserveSharedQuota(ctx context.Context, units int) error {
	if s.useBYOKey() {
		return nil
	}
	if s.dailyBudget < 0 || s.cfg.QuotaStore == nil {
		return errYouTubeQuotaExhausted
	}
	allowed, _, err := s.cfg.QuotaStore.ConsumeYouTubeQuota(ctx, s.nowFn().UTC(), units, s.dailyBudget)
	if err != nil {
		return errYouTubeQuotaStore
	}
	if !allowed {
		return errYouTubeQuotaExhausted
	}
	return nil
}

func (s *YouTubeLiveChatSource) doYouTubeGet(ctx context.Context, accessToken string, endpointPath string, query url.Values, dst any) error {
	reqURL := s.apiBaseURL + endpointPath
	if len(query) > 0 {
		reqURL += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if s.useBYOKey() {
		// Send BYO API key strictly in header (never in URL query string) so Go url.Error cannot leak it.
		req.Header.Set("X-Goog-Api-Key", s.cfg.APIKey)
	} else {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return errors.New("youtube http request failed")
	}
	defer resp.Body.Close()

	maxBytes := s.maxResponseBytes
	if maxBytes <= 0 {
		maxBytes = youtubeMaxResponseBytes
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return errors.New("youtube http read failed")
	}
	if resp.StatusCode != http.StatusOK {
		if int64(len(body)) > maxBytes {
			body = body[:maxBytes]
		}
		return &youtubeAPIError{
			Status: resp.StatusCode,
			Reason: parseYouTubeErrorReason(body),
		}
	}
	if int64(len(body)) > maxBytes {
		return errYouTubeResponseTooLarge
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return errors.New("youtube json decode failed")
	}
	return nil
}

func sanitizeYouTubeReason(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(trimmed), youtubeMaxErrorReasonBytes))
	for i := 0; i < len(trimmed) && b.Len() < youtubeMaxErrorReasonBytes; i++ {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func parseYouTubeErrorReason(body []byte) string {
	var env struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) != nil {
		return ""
	}
	for _, e := range env.Error.Errors {
		if r := sanitizeYouTubeReason(e.Reason); r != "" {
			return r
		}
	}
	for _, d := range env.Error.Details {
		if r := sanitizeYouTubeReason(d.Reason); r != "" {
			return r
		}
	}
	return ""
}

func (s *YouTubeLiveChatSource) discoverActiveLiveChatID(ctx context.Context, accessToken string) (string, error) {
	ext := s.cfg.ExternalID
	if ext == "" {
		return "", errYouTubeNoActiveChat
	}

	// Direct 11-char video ID lookup (1 unit in both OAuth and BYO modes).
	if !youtubeChannelIDRe.MatchString(ext) && youtubeVideoIDRe.MatchString(ext) {
		return s.lookupVideoLiveChatID(ctx, accessToken, ext)
	}

	// Reject malformed external IDs (e.g. "@handle" or typos) before spending any API quota.
	if !youtubeChannelIDRe.MatchString(ext) {
		return "", errYouTubeInvalidExternalID
	}

	// Shared OAuth mode: liveBroadcasts.list costs only 1 unit (vs 100 units for search.list).
	if !s.useBYOKey() {
		if err := s.reserveSharedQuota(ctx, youtubeCostLiveBroadcastsList); err != nil {
			return "", err
		}
		q := url.Values{
			"part":            {"snippet"},
			"broadcastStatus": {"active"},
			"broadcastType":   {"all"},
			"maxResults":      {"5"},
		}
		var resp struct {
			Items []struct {
				Snippet struct {
					ChannelID  string `json:"channelId"`
					LiveChatID string `json:"liveChatId"`
				} `json:"snippet"`
			} `json:"items"`
		}
		if err := s.doYouTubeGet(ctx, accessToken, "/youtube/v3/liveBroadcasts", q, &resp); err != nil {
			return "", err
		}
		for _, item := range resp.Items {
			cid := strings.TrimSpace(item.Snippet.LiveChatID)
			itemChannelID := strings.TrimSpace(item.Snippet.ChannelID)
			if cid == "" || itemChannelID == "" {
				continue
			}
			if strings.EqualFold(itemChannelID, ext) {
				return cid, nil
			}
		}
		return "", errYouTubeNoActiveChat
	}

	// BYO API Key mode with a UC... channel ID: search.list (broadcaster's own quota) -> videos.list.
	qSearch := url.Values{
		"part":       {"id"},
		"channelId":  {ext},
		"eventType":  {"live"},
		"type":       {"video"},
		"maxResults": {"1"},
	}
	var searchResp struct {
		Items []struct {
			ID struct {
				VideoID string `json:"videoId"`
			} `json:"id"`
		} `json:"items"`
	}
	if err := s.doYouTubeGet(ctx, "", "/youtube/v3/search", qSearch, &searchResp); err != nil {
		return "", err
	}
	if len(searchResp.Items) == 0 || strings.TrimSpace(searchResp.Items[0].ID.VideoID) == "" {
		return "", errYouTubeNoActiveChat
	}
	return s.lookupVideoLiveChatID(ctx, "", strings.TrimSpace(searchResp.Items[0].ID.VideoID))
}

func (s *YouTubeLiveChatSource) lookupVideoLiveChatID(ctx context.Context, accessToken, videoID string) (string, error) {
	if err := s.reserveSharedQuota(ctx, youtubeCostVideosList); err != nil {
		return "", err
	}
	q := url.Values{
		"part": {"liveStreamingDetails"},
		"id":   {videoID},
	}
	var resp struct {
		Items []struct {
			LiveStreamingDetails struct {
				ActiveLiveChatID string `json:"activeLiveChatId"`
			} `json:"liveStreamingDetails"`
		} `json:"items"`
	}
	if err := s.doYouTubeGet(ctx, accessToken, "/youtube/v3/videos", q, &resp); err != nil {
		return "", err
	}
	for _, item := range resp.Items {
		if cid := strings.TrimSpace(item.LiveStreamingDetails.ActiveLiveChatID); cid != "" {
			return cid, nil
		}
	}
	return "", errYouTubeNoActiveChat
}

type youtubeLiveChatListResponse struct {
	NextPageToken         string                   `json:"nextPageToken"`
	PollingIntervalMillis int                      `json:"pollingIntervalMillis"`
	OfflineAt             string                   `json:"offlineAt"`
	Items                 []youtubeLiveChatMessage `json:"items"`
}

type youtubeLiveChatMessage struct {
	ID      string `json:"id"`
	Snippet struct {
		Type               string `json:"type"`
		PublishedAt        string `json:"publishedAt"`
		DisplayMessage     string `json:"displayMessage"`
		TextMessageDetails *struct {
			MessageText string `json:"messageText"`
		} `json:"textMessageDetails"`
		SuperChatDetails *struct {
			UserComment string `json:"userComment"`
		} `json:"superChatDetails"`
		SuperStickerDetails *struct {
			SuperStickerMetadata *struct {
				AltText string `json:"altText"`
			} `json:"superStickerMetadata"`
		} `json:"superStickerDetails"`
		MessageDeletedDetails *struct {
			DeletedMessageID string `json:"deletedMessageId"`
		} `json:"messageDeletedDetails"`
		UserBannedDetails *struct {
			BannedUserDetails *struct {
				ChannelID string `json:"channelId"`
			} `json:"bannedUserDetails"`
		} `json:"userBannedDetails"`
	} `json:"snippet"`
	AuthorDetails struct {
		ChannelID       string `json:"channelId"`
		DisplayName     string `json:"displayName"`
		IsChatOwner     bool   `json:"isChatOwner"`
		IsChatModerator bool   `json:"isChatModerator"`
		IsChatSponsor   bool   `json:"isChatSponsor"`
	} `json:"authorDetails"`
}

func (s *YouTubeLiveChatSource) pollLiveChatMessages(ctx context.Context, accessToken, liveChatID, pageToken string, maxResults int) (youtubeLiveChatListResponse, error) {
	if err := s.reserveSharedQuota(ctx, youtubeCostLiveChatMessagesList); err != nil {
		return youtubeLiveChatListResponse{}, err
	}
	if maxResults <= 0 {
		maxResults = youtubeDefaultMaxResults
	}
	q := url.Values{
		"liveChatId": {liveChatID},
		"part":       {"id,snippet,authorDetails"},
		"fields":     {youtubeLiveChatFields},
		"maxResults": {strconv.Itoa(maxResults)},
	}
	if pageToken != "" {
		q.Set("pageToken", pageToken)
	}
	var resp youtubeLiveChatListResponse
	if err := s.doYouTubeGet(ctx, accessToken, "/youtube/v3/liveChat/messages", q, &resp); err != nil {
		return youtubeLiveChatListResponse{}, err
	}
	return resp, nil
}

func (s *YouTubeLiveChatSource) dispatchItems(items []youtubeLiveChatMessage, isInitialPoll bool, connectedAt time.Time) (spoken int, moderated int) {
	cutoff := connectedAt.Add(-youtubeInitialBacklogGrace)
	for _, item := range items {
		msgID := strings.TrimSpace(item.ID)
		if msgID != "" && s.seen.Seen(msgID) {
			continue
		}

		pubAt := s.nowFn().UTC()
		if rawPub := strings.TrimSpace(item.Snippet.PublishedAt); rawPub != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, rawPub); err == nil {
				pubAt = parsed.UTC()
			}
		}

		switch item.Snippet.Type {
		case "messageDeletedEvent":
			if s.cfg.OnModeration != nil && item.Snippet.MessageDeletedDetails != nil {
				delID := strings.TrimSpace(item.Snippet.MessageDeletedDetails.DeletedMessageID)
				if delID != "" {
					s.cfg.OnModeration(session.ModerationEvent{
						SessionKey:      s.cfg.SessionKey,
						Source:          "youtube",
						TargetMessageID: delID,
					})
					moderated++
				}
			}
			continue

		case "userBannedEvent":
			if s.cfg.OnModeration != nil && item.Snippet.UserBannedDetails != nil && item.Snippet.UserBannedDetails.BannedUserDetails != nil {
				actorID := strings.TrimSpace(item.Snippet.UserBannedDetails.BannedUserDetails.ChannelID)
				if actorID != "" {
					s.cfg.OnModeration(session.ModerationEvent{
						SessionKey:    s.cfg.SessionKey,
						Source:        "youtube",
						TargetActorID: actorID,
					})
					moderated++
				}
			}
			continue
		}

		// Skip pre-connection historical backlog on the very first page fetch so joining a live
		// stream never floods TTS with old messages.
		if isInitialPoll && pubAt.Before(cutoff) {
			continue
		}

		var rawText string
		var priority uint8
		switch item.Snippet.Type {
		case "textMessageEvent":
			if item.Snippet.TextMessageDetails != nil {
				rawText = item.Snippet.TextMessageDetails.MessageText
			}
			if strings.TrimSpace(rawText) == "" {
				rawText = item.Snippet.DisplayMessage
			}
		case "superChatEvent":
			priority = 1
			if item.Snippet.SuperChatDetails != nil {
				rawText = item.Snippet.SuperChatDetails.UserComment
			}
			if strings.TrimSpace(rawText) == "" {
				rawText = item.Snippet.DisplayMessage
			}
		case "superStickerEvent":
			priority = 1
			if item.Snippet.SuperStickerDetails != nil && item.Snippet.SuperStickerDetails.SuperStickerMetadata != nil {
				rawText = item.Snippet.SuperStickerDetails.SuperStickerMetadata.AltText
			}
		default:
			continue
		}

		rawText = strings.TrimSpace(rawText)
		if rawText == "" || s.cfg.OnMessage == nil {
			continue
		}
		var role session.RoleFlags
		if item.AuthorDetails.IsChatOwner {
			role |= session.RoleBroadcaster
		}
		if item.AuthorDetails.IsChatModerator {
			role |= session.RoleModerator
		}
		if item.AuthorDetails.IsChatSponsor {
			role |= session.RoleSubscriber
		}

		s.cfg.OnMessage(session.InboundMessage{
			WorkspaceID:     s.cfg.WorkspaceID,
			SessionKey:      s.cfg.SessionKey,
			Source:          "youtube",
			SourceMessageID: msgID,
			Actor: session.ActorRef{
				Platform:    "youtube",
				ExternalID:  strings.TrimSpace(item.AuthorDetails.ChannelID),
				DisplayName: strings.TrimSpace(item.AuthorDetails.DisplayName),
				RoleFlags:   role,
			},
			RawText:    rawText,
			Priority:   priority,
			ReceivedAt: pubAt,
		})
		spoken++
	}
	return spoken, moderated
}
