package streamsource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/speech"
)

const (
	// DefaultTwitchEventSubWSURL is Twitch's EventSub WebSocket endpoint with 30s keepalive (H4).
	DefaultTwitchEventSubWSURL = "wss://eventsub.wss.twitch.tv/ws?keepalive_timeout_seconds=30"
	// DefaultTwitchHelixBaseURL is Twitch Helix API origin for EventSub subscription creation.
	DefaultTwitchHelixBaseURL = "https://api.twitch.tv"

	twitchWelcomeTimeout      = 10 * time.Second
	twitchSubscribeTimeout    = 8 * time.Second
	twitchKeepaliveGrace      = 15 * time.Second
	twitchDefaultKeepaliveSec = 30
	twitchMaxFrameBytes       = 64 * 1024
	twitchMaxHelixRespBytes   = 16 * 1024
	twitchDedupRingSize       = 64

	twitchBackoffInitial      = 2 * time.Second
	twitchBackoffMax          = 60 * time.Second
	twitchTerminalAuthBackoff = 10 * time.Minute
)

// TwitchConfig configures a single broadcaster Twitch EventSub WebSocket ChatSource (H4).
type TwitchConfig struct {
	WorkspaceID       string
	SessionKey        session.SessionKey
	BroadcasterUserID string
	ExpectedUserID    string
	TwitchClientID    string
	WSURL             string
	HelixBaseURL      string
	TokenProvider     TokenProvider
	OnMessage         func(session.InboundMessage)
	OnModeration      func(session.ModerationEvent)
	HTTPClient        *http.Client
	Dialer            *websocket.Dialer
	Logger            *slog.Logger
	Now               func() time.Time
	BackoffInitial    time.Duration
	BackoffMax        time.Duration
}

// TwitchEventSubSource maintains at most 1 EventSub WebSocket per broadcaster (2 briefly during
// session_reconnect handoff), pre-fetching a fresh OAuth access token before dialing so the 10s
// welcome->subscribe window is always met (H4).
type TwitchEventSubSource struct {
	cfg            TwitchConfig
	wsURL          string
	helixBaseURL   string
	customWSURL    *url.URL
	httpClient     *http.Client
	dialer         *websocket.Dialer
	logger         *slog.Logger
	nowFn          func() time.Time
	backoffInitial time.Duration
	backoffMax     time.Duration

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

// NewTwitchEventSubSource constructs a TwitchEventSubSource ready to Start().
func NewTwitchEventSubSource(cfg TwitchConfig) *TwitchEventSubSource {
	wsURL := strings.TrimSpace(cfg.WSURL)
	var customWS *url.URL
	if wsURL == "" {
		wsURL = DefaultTwitchEventSubWSURL
	} else if u, err := url.Parse(wsURL); err == nil {
		customWS = u
	}
	helix := strings.TrimRight(strings.TrimSpace(cfg.HelixBaseURL), "/")
	if helix == "" {
		helix = DefaultTwitchHelixBaseURL
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: twitchSubscribeTimeout}
	}
	dialer := cfg.Dialer
	if dialer == nil {
		dialer = &websocket.Dialer{
			HandshakeTimeout: 10 * time.Second,
			Proxy:            http.ProxyFromEnvironment,
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	backoffInit := cfg.BackoffInitial
	if backoffInit <= 0 {
		backoffInit = twitchBackoffInitial
	}
	backoffMax := cfg.BackoffMax
	if backoffMax <= 0 {
		backoffMax = twitchBackoffMax
	}
	return &TwitchEventSubSource{
		cfg:            cfg,
		wsURL:          wsURL,
		helixBaseURL:   helix,
		customWSURL:    customWS,
		httpClient:     client,
		dialer:         dialer,
		logger:         logger.With(slog.String("component", "twitch-eventsub"), slog.String("workspace_id", cfg.WorkspaceID), slog.String("broadcaster_id", cfg.BroadcasterUserID)),
		nowFn:          nowFn,
		backoffInitial: backoffInit,
		backoffMax:     backoffMax,
		seen:           newSeenIDRing(twitchDedupRingSize),
	}
}

// Start launches the background Twitch EventSub connection loop. Calling Start multiple times is a no-op.
func (s *TwitchEventSubSource) Start(ctx context.Context) {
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

	go s.runLoop(runCtx)
}

// Stop terminates the EventSub WebSocket loop and waits for the goroutine to exit cleanly.
func (s *TwitchEventSubSource) Stop() {
	s.lifeMu.Lock()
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
}

// Status returns a privacy-safe snapshot of current EventSub connectivity.
func (s *TwitchEventSubSource) Status() SourceStatus {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	return SourceStatus{
		Platform:      "twitch",
		ExternalID:    s.cfg.BroadcasterUserID,
		Connected:     s.connected,
		LastEventAt:   s.lastEventAt,
		LastErrorCode: s.lastErrorCode,
	}
}

func (s *TwitchEventSubSource) setStatus(connected bool, errCode string) {
	s.statusMu.Lock()
	s.connected = connected
	if errCode != "" || connected {
		s.lastErrorCode = errCode
	}
	s.statusMu.Unlock()
}

func (s *TwitchEventSubSource) markEvent(now time.Time) {
	s.statusMu.Lock()
	s.lastEventAt = now
	s.statusMu.Unlock()
}

func (s *TwitchEventSubSource) runLoop(ctx context.Context) {
	defer func() {
		s.setStatus(false, "")
		close(s.doneCh)
	}()

	if strings.TrimSpace(s.cfg.BroadcasterUserID) == "" ||
		strings.TrimSpace(s.cfg.ExpectedUserID) == "" ||
		strings.TrimSpace(s.cfg.TwitchClientID) == "" ||
		s.cfg.TokenProvider == nil {
		s.setStatus(false, "twitch_unconfigured")
		return
	}

	backoff := s.backoffInitial
	for {
		if ctx.Err() != nil {
			return
		}

		// H4: Pre-fetch fresh access token BEFORE dialing EventSub WS so the 10-second
		// welcome -> subscribe deadline is never consumed by D1/OAuth token refresh latency.
		tokCtx, tokCancel := context.WithTimeout(ctx, defaultTokenClientTimeout)
		tok, err := s.cfg.TokenProvider.GetAccessToken(tokCtx, "twitch", s.cfg.BroadcasterUserID, s.cfg.ExpectedUserID, false)
		tokCancel()
		if err != nil {
			code := "token_refresh_failed"
			terminal := false
			switch {
			case errors.Is(err, ErrTokenRevoked):
				code = "token_revoked"
				terminal = true
			case errors.Is(err, ErrTokenNotFound):
				code = "account_not_connected"
				terminal = true
			case errors.Is(err, ErrTokenForbidden):
				code = "token_forbidden"
				terminal = true
			}
			s.setStatus(false, code)
			s.logger.Warn("twitch pre-connect token fetch failed", slog.String("error_code", code))
			wait := backoff
			if terminal {
				wait = max(backoff, twitchTerminalAuthBackoff)
			}
			if !sleepWithJitter(ctx, wait) {
				return
			}
			backoff = min(backoff*2, s.backoffMax)
			continue
		}

		ranCleanly, errCode := s.runConnection(ctx, tok.AccessToken)
		s.setStatus(false, errCode)
		if ctx.Err() != nil {
			return
		}
		if ranCleanly {
			backoff = s.backoffInitial
		}
		wait := backoff
		if errCode == "token_revoked" || errCode == "token_forbidden" || errCode == "subscription_revoked" {
			wait = max(backoff, twitchTerminalAuthBackoff)
		}
		if !sleepWithJitter(ctx, wait) {
			return
		}
		backoff = min(backoff*2, s.backoffMax)
	}
}

func (s *TwitchEventSubSource) runConnection(ctx context.Context, accessToken string) (ranCleanly bool, errCode string) {
	conn, welcome, err := s.dialAndAwaitWelcome(ctx, s.wsURL)
	if err != nil {
		s.logger.Warn("twitch eventsub dial/welcome failed", slog.Any("err", err))
		return false, "ws_dial_failed"
	}

	closeActive := func(c *websocket.Conn) {
		if c == nil {
			return
		}
		_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
		_ = c.Close()
	}
	// Capture c by value per connection so swapping activeConn during session_reconnect cannot race (#4).
	watchClose := func(c *websocket.Conn) func() bool {
		return context.AfterFunc(ctx, func() {
			_ = c.Close()
		})
	}

	activeConn := conn
	stopClose := watchClose(activeConn)
	defer func() {
		stopClose()
		closeActive(activeConn)
	}()

	if err := s.subscribeAll(ctx, welcome.SessionID, accessToken); err != nil {
		code := "subscription_failed"
		if errors.Is(err, ErrTokenRevoked) {
			code = "token_revoked"
		} else if errors.Is(err, ErrTokenForbidden) {
			code = "token_forbidden"
		}
		s.logger.Warn("twitch eventsub subscription setup failed", slog.String("error_code", code))
		return false, code
	}

	keepalive := time.Duration(welcome.KeepaliveTimeoutSec) * time.Second
	if keepalive < 10*time.Second || keepalive > 120*time.Second {
		keepalive = twitchDefaultKeepaliveSec * time.Second
	}

	s.setStatus(true, "")
	s.logger.Info("twitch eventsub connected", slog.Int("keepalive_sec", int(keepalive.Seconds())))

	for {
		_ = activeConn.SetReadDeadline(time.Now().Add(keepalive + twitchKeepaliveGrace))
		msgType, raw, err := activeConn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return true, ""
			}
			s.logger.Warn("twitch eventsub read closed", slog.Any("err", err))
			return true, "ws_disconnected"
		}
		if msgType != websocket.TextMessage {
			continue
		}

		var env twitchEventSubEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		if env.Metadata.MessageID != "" && s.seen.Seen(env.Metadata.MessageID) {
			continue
		}

		switch env.Metadata.MessageType {
		case "session_keepalive":
			continue

		case "notification":
			s.markEvent(s.nowFn().UTC())
			s.handleNotification(env.Metadata.SubscriptionType, env.Payload)

		case "session_reconnect":
			var rp twitchSessionPayload
			if err := json.Unmarshal(env.Payload, &rp); err != nil || strings.TrimSpace(rp.Session.ReconnectURL) == "" {
				return true, "reconnect_invalid"
			}
			reconnURL := strings.TrimSpace(rp.Session.ReconnectURL)
			if !s.isAllowedReconnectURL(reconnURL) {
				s.logger.Warn("rejected untrusted twitch reconnect_url")
				return true, "reconnect_rejected"
			}
			// H4: Brief 2-connection overlap ONLY until new WS delivers session_welcome,
			// then immediately close the old WS to preserve max 1 WS/broadcaster invariant.
			newConn, newWelcome, dialErr := s.dialAndAwaitWelcome(ctx, reconnURL)
			if dialErr != nil {
				s.logger.Warn("twitch session_reconnect handoff failed", slog.Any("err", dialErr))
				return true, "reconnect_failed"
			}
			oldConn := activeConn
			stopClose()
			activeConn = newConn
			stopClose = watchClose(newConn)
			closeActive(oldConn)
			if newWelcome.KeepaliveTimeoutSec >= 10 && newWelcome.KeepaliveTimeoutSec <= 120 {
				keepalive = time.Duration(newWelcome.KeepaliveTimeoutSec) * time.Second
			}
			s.logger.Info("twitch eventsub reconnected seamlessly")

		case "revocation":
			subType := strings.TrimSpace(env.Metadata.SubscriptionType)
			if subType == "" && len(env.Payload) > 0 {
				var revPayload struct {
					Subscription struct {
						Type string `json:"type"`
					} `json:"subscription"`
				}
				if err := json.Unmarshal(env.Payload, &revPayload); err == nil {
					subType = strings.TrimSpace(revPayload.Subscription.Type)
				}
			}
			s.logger.Warn("twitch eventsub subscription revoked", slog.String("subscription_type", subType))
			// Only disconnect and enter terminal backoff when the required chat subscription itself is revoked;
			// optional moderation subscription revocations should not interrupt live chat TTS.
			if subType == "channel.chat.message" {
				return false, "subscription_revoked"
			}
		}
	}
}

type twitchWelcomeInfo struct {
	SessionID           string
	KeepaliveTimeoutSec int
}

func (s *TwitchEventSubSource) dialAndAwaitWelcome(ctx context.Context, targetURL string) (*websocket.Conn, twitchWelcomeInfo, error) {
	dialCtx, cancel := context.WithTimeout(ctx, twitchWelcomeTimeout)
	defer cancel()

	conn, _, err := s.dialer.DialContext(dialCtx, targetURL, nil)
	if err != nil {
		return nil, twitchWelcomeInfo{}, err
	}
	conn.SetReadLimit(twitchMaxFrameBytes)

	stopOnCancel := context.AfterFunc(dialCtx, func() {
		_ = conn.Close()
	})
	defer stopOnCancel()

	_ = conn.SetReadDeadline(time.Now().Add(twitchWelcomeTimeout))
	msgType, raw, err := conn.ReadMessage()
	if err != nil {
		_ = conn.Close()
		return nil, twitchWelcomeInfo{}, fmt.Errorf("await session_welcome: %w", err)
	}
	if msgType != websocket.TextMessage {
		_ = conn.Close()
		return nil, twitchWelcomeInfo{}, errors.New("expected text session_welcome frame")
	}

	var env twitchEventSubEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		_ = conn.Close()
		return nil, twitchWelcomeInfo{}, fmt.Errorf("decode session_welcome: %w", err)
	}
	if env.Metadata.MessageType != "session_welcome" {
		_ = conn.Close()
		return nil, twitchWelcomeInfo{}, fmt.Errorf("expected session_welcome, got %q", env.Metadata.MessageType)
	}
	var payload twitchSessionPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		_ = conn.Close()
		return nil, twitchWelcomeInfo{}, fmt.Errorf("decode welcome payload: %w", err)
	}
	sid := strings.TrimSpace(payload.Session.ID)
	if sid == "" {
		_ = conn.Close()
		return nil, twitchWelcomeInfo{}, errors.New("empty eventsub session_id")
	}
	return conn, twitchWelcomeInfo{
		SessionID:           sid,
		KeepaliveTimeoutSec: payload.Session.KeepaliveTimeoutSeconds,
	}, nil
}

func (s *TwitchEventSubSource) isAllowedReconnectURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	if s.customWSURL != nil {
		return strings.EqualFold(u.Scheme, s.customWSURL.Scheme) && strings.EqualFold(u.Host, s.customWSURL.Host)
	}
	if !strings.EqualFold(u.Scheme, "wss") {
		return false
	}
	if port := u.Port(); port != "" && port != "443" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "eventsub.wss.twitch.tv" || strings.HasSuffix(host, ".wss.twitch.tv")
}

type twitchSubSpec struct {
	subType  string
	required bool
}

var twitchEventSubSpecs = []twitchSubSpec{
	{subType: "channel.chat.message", required: true},
	{subType: "channel.chat.message_delete", required: false},
	{subType: "channel.chat.clear", required: false},
	{subType: "channel.chat.clear_user_messages", required: false},
}

func (s *TwitchEventSubSource) subscribeAll(ctx context.Context, sessionID, accessToken string) error {
	tok := accessToken
	refreshedOnce := false

	for _, spec := range twitchEventSubSpecs {
		status, err := s.createSubscription(ctx, sessionID, spec.subType, tok)
		if err != nil && status == http.StatusUnauthorized && !refreshedOnce {
			refreshedOnce = true
			fresh, rErr := s.cfg.TokenProvider.GetAccessToken(ctx, "twitch", s.cfg.BroadcasterUserID, s.cfg.ExpectedUserID, true)
			if rErr != nil {
				return rErr
			}
			tok = fresh.AccessToken
			status, err = s.createSubscription(ctx, sessionID, spec.subType, tok)
		}
		if err != nil {
			if status == http.StatusForbidden {
				if !spec.required {
					// Optional moderation subscription omitted when scope was not granted.
					continue
				}
				return ErrTokenForbidden
			}
			if status == http.StatusUnauthorized {
				if inv, ok := s.cfg.TokenProvider.(tokenInvalidator); ok {
					inv.Invalidate("twitch", s.cfg.BroadcasterUserID, s.cfg.ExpectedUserID)
				}
				return ErrTokenRevoked
			}
			return err
		}
	}
	return nil
}

func (s *TwitchEventSubSource) createSubscription(ctx context.Context, sessionID, subType, accessToken string) (int, error) {
	bodyBytes, err := json.Marshal(map[string]any{
		"type":    subType,
		"version": "1",
		"condition": map[string]string{
			"broadcaster_user_id": s.cfg.BroadcasterUserID,
			"user_id":             s.cfg.BroadcasterUserID,
		},
		"transport": map[string]string{
			"method":     "websocket",
			"session_id": sessionID,
		},
	})
	if err != nil {
		return 0, err
	}

	subCtx, cancel := context.WithTimeout(ctx, twitchSubscribeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(subCtx, http.MethodPost, s.helixBaseURL+"/helix/eventsub/subscriptions", bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Client-Id", s.cfg.TwitchClientID)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "voicett-bot/twitch-eventsub")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, twitchMaxHelixRespBytes))

	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusConflict {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, fmt.Errorf("helix eventsub subscribe %s returned HTTP %d", subType, resp.StatusCode)
}

func (s *TwitchEventSubSource) handleNotification(subType string, rawPayload json.RawMessage) {
	var wrapper struct {
		Event json.RawMessage `json:"event"`
	}
	if err := json.Unmarshal(rawPayload, &wrapper); err != nil || len(wrapper.Event) == 0 {
		return
	}

	switch subType {
	case "channel.chat.message":
		if s.cfg.OnMessage == nil {
			return
		}
		if msg, ok := ParseTwitchChatMessage(s.cfg.WorkspaceID, s.cfg.SessionKey, wrapper.Event, s.nowFn().UTC()); ok {
			s.cfg.OnMessage(msg)
		}

	case "channel.chat.message_delete", "channel.chat.clear", "channel.chat.clear_user_messages":
		if s.cfg.OnModeration == nil {
			return
		}
		if mod, ok := ParseTwitchModeration(s.cfg.SessionKey, subType, wrapper.Event); ok {
			s.cfg.OnModeration(mod)
		}
	}
}

type twitchEventSubEnvelope struct {
	Metadata struct {
		MessageID        string `json:"message_id"`
		MessageType      string `json:"message_type"`
		SubscriptionType string `json:"subscription_type"`
	} `json:"metadata"`
	Payload json.RawMessage `json:"payload"`
}

type twitchSessionPayload struct {
	Session struct {
		ID                      string `json:"id"`
		Status                  string `json:"status"`
		KeepaliveTimeoutSeconds int    `json:"keepalive_timeout_seconds"`
		ReconnectURL            string `json:"reconnect_url"`
	} `json:"session"`
}

type twitchChatMessageEvent struct {
	BroadcasterUserID string `json:"broadcaster_user_id"`
	ChatterUserID     string `json:"chatter_user_id"`
	ChatterUserLogin  string `json:"chatter_user_login"`
	ChatterUserName   string `json:"chatter_user_name"`
	MessageID         string `json:"message_id"`
	Message           struct {
		Text      string `json:"text"`
		Fragments []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"fragments"`
	} `json:"message"`
	Badges []struct {
		SetID string `json:"set_id"`
	} `json:"badges"`
	Cheer *struct {
		Bits int `json:"bits"`
	} `json:"cheer"`
}

// ParseTwitchChatMessage normalizes a Twitch channel.chat.message EventSub payload into a platform-agnostic
// InboundMessage with exact UTF-8 byte EmoteSpans for O(N) emote/cheermote stripping.
func ParseTwitchChatMessage(workspaceID string, sessionKey session.SessionKey, rawEvent []byte, now time.Time) (session.InboundMessage, bool) {
	var ev twitchChatMessageEvent
	if err := json.Unmarshal(rawEvent, &ev); err != nil {
		return session.InboundMessage{}, false
	}
	chatterID := strings.TrimSpace(ev.ChatterUserID)
	if chatterID == "" {
		return session.InboundMessage{}, false
	}

	var (
		rawText string
		spans   []speech.TextSpan
	)
	if len(ev.Message.Fragments) > 0 {
		var b strings.Builder
		b.Grow(len(ev.Message.Text))
		for _, frag := range ev.Message.Fragments {
			start := b.Len()
			b.WriteString(frag.Text)
			end := b.Len()
			if (frag.Type == "emote" || frag.Type == "cheermote") && end > start {
				spans = append(spans, speech.TextSpan{Start: start, End: end})
			}
		}
		rawText = b.String()
	} else {
		rawText = ev.Message.Text
	}
	if strings.TrimSpace(rawText) == "" {
		return session.InboundMessage{}, false
	}

	var roles session.RoleFlags
	for _, badge := range ev.Badges {
		switch strings.ToLower(strings.TrimSpace(badge.SetID)) {
		case "broadcaster":
			roles |= session.RoleBroadcaster
		case "moderator", "lead_moderator":
			roles |= session.RoleModerator
		case "vip":
			roles |= session.RoleVIP
		case "subscriber", "founder":
			roles |= session.RoleSubscriber
		}
	}

	var priority uint8
	if ev.Cheer != nil && ev.Cheer.Bits > 0 {
		priority = 1
	} else if roles&session.RoleBroadcaster != 0 {
		priority = 2
	}

	displayName := strings.TrimSpace(ev.ChatterUserName)
	if displayName == "" {
		displayName = strings.TrimSpace(ev.ChatterUserLogin)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	return session.InboundMessage{
		WorkspaceID:     workspaceID,
		SessionKey:      sessionKey,
		Source:          "twitch",
		SourceMessageID: strings.TrimSpace(ev.MessageID),
		Actor: session.ActorRef{
			Platform:    "twitch",
			ExternalID:  chatterID,
			DisplayName: displayName,
			RoleFlags:   roles,
		},
		RawText:    rawText,
		EmoteSpans: spans,
		Priority:   priority,
		ReceivedAt: now,
	}, true
}

// ParseTwitchModeration converts Twitch EventSub moderation notifications into a platform-agnostic ModerationEvent.
func ParseTwitchModeration(sessionKey session.SessionKey, subType string, rawEvent []byte) (session.ModerationEvent, bool) {
	switch subType {
	case "channel.chat.message_delete":
		var ev struct {
			MessageID string `json:"message_id"`
		}
		if err := json.Unmarshal(rawEvent, &ev); err != nil || strings.TrimSpace(ev.MessageID) == "" {
			return session.ModerationEvent{}, false
		}
		return session.ModerationEvent{
			SessionKey:      sessionKey,
			Source:          "twitch",
			TargetMessageID: strings.TrimSpace(ev.MessageID),
		}, true

	case "channel.chat.clear_user_messages":
		var ev struct {
			TargetUserID string `json:"target_user_id"`
		}
		if err := json.Unmarshal(rawEvent, &ev); err != nil || strings.TrimSpace(ev.TargetUserID) == "" {
			return session.ModerationEvent{}, false
		}
		return session.ModerationEvent{
			SessionKey:    sessionKey,
			Source:        "twitch",
			TargetActorID: strings.TrimSpace(ev.TargetUserID),
		}, true

	case "channel.chat.clear":
		return session.ModerationEvent{
			SessionKey: sessionKey,
			Source:     "twitch",
			ClearAll:   true,
		}, true
	}
	return session.ModerationEvent{}, false
}
