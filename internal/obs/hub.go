package obs

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/liria24/voicett/internal/store"
)

const (
	// MaxClientsPerSession caps concurrent OBS Browser Source tabs per stream session (C7).
	MaxClientsPerSession = 4
	// MaxPreAuthConnections caps concurrent unauthenticated upgraded WS sockets awaiting first-frame auth.
	MaxPreAuthConnections = 64
	// DefaultClientSendQueueCap bounds queued outbound WS frames per client before slow-client eviction.
	DefaultClientSendQueueCap = 64
	// DefaultAuthTimeout caps the time allowed to send the initial JSON auth frame.
	DefaultAuthTimeout = 10 * time.Second
	// DefaultReadTimeout refreshes on incoming control messages and Pong frames (C6/§4.2).
	DefaultReadTimeout = 60 * time.Second
	// DefaultWriteTimeout bounds every WS frame write so stalled TCP peers never hang the hub.
	DefaultWriteTimeout = 10 * time.Second
	// DefaultPingInterval keeps Railway edge proxy WebSocket tunnels alive.
	DefaultPingInterval = 20 * time.Second
	// DefaultMaxInboundMessageBytes limits inbound JSON control frames from untrusted clients.
	DefaultMaxInboundMessageBytes = 4096
	// DefaultReconnectAfterMs is sent in drain_notice so OBS tabs jitter-reconnect after restart.
	DefaultReconnectAfterMs = 1500
	// handoffFlushGrace caps per-client sendCh flush before sending WS Close 4000 during handoff.
	handoffFlushGrace = 750 * time.Millisecond
)

// TokenAuthenticator resolves an obs_token_hash to a StreamSession (nil when unknown).
type TokenAuthenticator interface {
	GetStreamSessionByTokenHash(ctx context.Context, tokenHash string) (*store.StreamSession, error)
}

// SessionClientChange describes a transition in connected OBS tabs for a stream session.
type SessionClientChange struct {
	SessionID   string
	WorkspaceID string
	ClientCount int
}

// HubConfig configures OBSHub timing, authentication, and lifecycle callbacks.
type HubConfig struct {
	Authenticator        TokenAuthenticator
	AuthTimeout          time.Duration
	ReadTimeout          time.Duration
	WriteTimeout         time.Duration
	PingInterval         time.Duration
	ClientSendQueueCap   int
	Logger               *slog.Logger
	OnClientCountChanged func(change SessionClientChange)
	NextSeqProvider      func(sessionID string) uint64
}

type outboundFrame struct {
	msgType int // websocket.TextMessage or websocket.BinaryMessage
	payload []byte
}

type obsClient struct {
	id            uint64
	sessionID     string
	workspaceID   string
	tokenHash     string
	conn          *websocket.Conn
	webcodecs     bool
	visible       bool
	audibleLeader bool

	sendCh    chan outboundFrame
	flushCh   chan struct{}
	flushOnce sync.Once
	doneCh    chan struct{}
	closeOnce sync.Once
	closed    atomic.Bool
	flushing  atomic.Bool
	writeDone chan struct{}
}

func (c *obsClient) enqueue(frame outboundFrame) bool {
	if c.closed.Load() || c.flushing.Load() {
		return false
	}
	select {
	case c.sendCh <- frame:
		return true
	default:
		// Slow client: never block the hub or healthy tabs.
		return false
	}
}

// enqueueBlocking delivers an audio frame to the Single-Audible-Leader with ctx-aware backpressure
// bounded by writeTimeout so long utterances (>5s) never overflow sendCh on healthy links while
// genuinely stalled TCP peers still time out and get evicted.
func (c *obsClient) enqueueBlocking(ctx context.Context, frame outboundFrame, maxWait time.Duration) (ok bool, timedOut bool) {
	if c.closed.Load() || c.flushing.Load() {
		return false, false
	}
	// Fast path: non-blocking send avoids allocating a timer on healthy connections.
	select {
	case c.sendCh <- frame:
		return true, false
	case <-c.doneCh:
		return false, false
	case <-ctx.Done():
		return false, false
	default:
	}

	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	select {
	case c.sendCh <- frame:
		return true, false
	case <-c.doneCh:
		return false, false
	case <-ctx.Done():
		return false, false
	case <-timer.C:
		return false, true
	}
}

func (c *obsClient) forceClose(code int, reason string, writeTimeout time.Duration) {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		close(c.doneCh)
		_ = c.conn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(code, reason),
			time.Now().Add(min(writeTimeout, 2*time.Second)),
		)
		_ = c.conn.Close()
	})
}

// flushAndClose allows writePump to drain already-queued frames (such as drain_notice, audio tail,
// and utterance_end) up to maxWait before sending Close(code, reason) and closing the socket.
func (c *obsClient) flushAndClose(ctx context.Context, code int, reason string, writeTimeout, maxWait time.Duration) {
	c.flushing.Store(true)
	c.flushOnce.Do(func() {
		close(c.flushCh)
	})

	timer := time.NewTimer(maxWait)
	select {
	case <-c.writeDone:
		timer.Stop()
	case <-ctx.Done():
		timer.Stop()
	case <-timer.C:
	}

	c.forceClose(code, reason, writeTimeout)
}

type sessionBucket struct {
	sessionID   string
	workspaceID string
	clients     []*obsClient
	leaderID    uint64
}

// Hub manages hijacked OBS Browser Source WebSocket connections, Single-Audible-Leader election,
// slow-client isolation, and Priority 20 deploy handoff draining (C6, C7).
type Hub struct {
	auth                 TokenAuthenticator
	authTimeout          time.Duration
	readTimeout          time.Duration
	writeTimeout         time.Duration
	pingInterval         time.Duration
	sendQueueCap         int
	logger               *slog.Logger
	onClientCountChanged func(change SessionClientChange)
	nextSeqProvider      func(sessionID string) uint64

	upgrader websocket.Upgrader

	draining    atomic.Bool
	nextClient  atomic.Uint64
	activeConns atomic.Int64

	mu            sync.RWMutex
	sessions      map[string]*sessionBucket
	preAuthConns  map[*websocket.Conn]struct{}
	revokedHashes map[string]time.Time
	cbMu          sync.Mutex

	wg sync.WaitGroup
}

// NewHub constructs an OBS WebSocket Hub.
func NewHub(cfg HubConfig) *Hub {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	authTimeout := cfg.AuthTimeout
	if authTimeout <= 0 {
		authTimeout = DefaultAuthTimeout
	}
	readTimeout := cfg.ReadTimeout
	if readTimeout <= 0 {
		readTimeout = DefaultReadTimeout
	}
	writeTimeout := cfg.WriteTimeout
	if writeTimeout <= 0 {
		writeTimeout = DefaultWriteTimeout
	}
	pingInterval := cfg.PingInterval
	if pingInterval <= 0 {
		pingInterval = DefaultPingInterval
	}
	sendCap := cfg.ClientSendQueueCap
	if sendCap <= 0 {
		sendCap = DefaultClientSendQueueCap
	}
	return &Hub{
		auth:                 cfg.Authenticator,
		authTimeout:          authTimeout,
		readTimeout:          readTimeout,
		writeTimeout:         writeTimeout,
		pingInterval:         pingInterval,
		sendQueueCap:         sendCap,
		logger:               logger.With(slog.String("component", "obs-hub")),
		onClientCountChanged: cfg.OnClientCountChanged,
		nextSeqProvider:      cfg.NextSeqProvider,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 16384,
			// OBS Browser Source CEF connects with empty or overlay-domain Origin and authenticates
			// via first-frame high-entropy token (never ambient browser cookies), so CSRF does not apply.
			CheckOrigin: func(_ *http.Request) bool { return true },
		},
		sessions:      make(map[string]*sessionBucket),
		preAuthConns:  make(map[*websocket.Conn]struct{}),
		revokedHashes: make(map[string]time.Time),
	}
}

// IsDraining reports whether the hub is rejecting new WS upgrades for deploy handoff.
func (h *Hub) IsDraining() bool {
	return h != nil && h.draining.Load()
}

// ActiveConnections returns the total number of live authenticated OBS WS connections across all sessions.
func (h *Hub) ActiveConnections() int {
	if h == nil {
		return 0
	}
	return int(h.activeConns.Load())
}

// ClientCount returns the number of currently authenticated OBS WS clients attached to sessionID.
func (h *Hub) ClientCount(sessionID string) int {
	if h == nil || sessionID == "" {
		return 0
	}
	h.mu.RLock()
	b := h.sessions[sessionID]
	n := 0
	if b != nil {
		n = len(b.clients)
	}
	h.mu.RUnlock()
	return n
}

// LeaderInfo returns (leaderID, webcodecs, ok) for the currently elected Single-Audible-Leader of sessionID.
func (h *Hub) LeaderInfo(sessionID string) (uint64, bool, bool) {
	if h == nil || sessionID == "" {
		return 0, false, false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	b := h.sessions[sessionID]
	if b == nil || b.leaderID == 0 {
		return 0, false, false
	}
	for _, c := range b.clients {
		if c.id == b.leaderID {
			return c.id, c.webcodecs, true
		}
	}
	return 0, false, false
}

// ServeHTTP upgrades GET /v1/obs/ws connections, authenticates the first JSON frame, and pumps traffic.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.auth == nil {
		http.Error(w, "obs hub unavailable", http.StatusServiceUnavailable)
		return
	}
	// Defense-in-depth: never accept tokens in query parameters (prevents URL logging leakage).
	if r.URL != nil && r.URL.Query().Get("token") != "" {
		http.Error(w, "token must be sent in initial websocket auth frame, not query string", http.StatusBadRequest)
		return
	}
	if h.draining.Load() {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "service draining for deploy handoff", http.StatusServiceUnavailable)
		return
	}

	h.mu.Lock()
	if h.draining.Load() || len(h.preAuthConns) >= MaxPreAuthConnections {
		h.mu.Unlock()
		w.Header().Set("Retry-After", "2")
		http.Error(w, "too many pending websocket handshakes", http.StatusServiceUnavailable)
		return
	}
	h.mu.Unlock()

	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	if !h.trackPreAuthConn(conn) {
		h.rejectConn(conn, CloseCodeHandoff, "deploy handoff")
		return
	}
	defer h.untrackPreAuthConn(conn)

	conn.SetReadLimit(DefaultMaxInboundMessageBytes)

	// Step 1: Authenticate via first JSON text frame within authTimeout (never via query string).
	_ = conn.SetReadDeadline(time.Now().Add(h.authTimeout))
	msgType, raw, err := conn.ReadMessage()
	if err != nil || msgType != websocket.TextMessage {
		h.rejectConn(conn, CloseCodeUnauthorized, "auth required")
		return
	}
	var authMsg ClientMessage
	if err := json.Unmarshal(raw, &authMsg); err != nil || authMsg.Type != "auth" {
		h.rejectConn(conn, CloseCodeUnauthorized, "invalid auth frame")
		return
	}
	if !ValidateRawTokenSyntax(authMsg.Token) {
		h.rejectConn(conn, CloseCodeUnauthorized, "invalid token")
		return
	}
	tokenHash := HashOBSToken(authMsg.Token)
	if tokenHash == "" {
		h.rejectConn(conn, CloseCodeUnauthorized, "missing token")
		return
	}

	authCtx, authCancel := context.WithTimeout(r.Context(), 5*time.Second)
	sess, err := h.auth.GetStreamSessionByTokenHash(authCtx, tokenHash)
	authCancel()
	if err != nil || sess == nil || sess.SessionID == "" {
		h.rejectConn(conn, CloseCodeUnauthorized, "unauthorized")
		return
	}

	// Compute nextSeq before acquiring h.mu to preserve clean lock ordering against Bot.streamMu.
	var nextSeq uint64
	if h.nextSeqProvider != nil {
		nextSeq = h.nextSeqProvider(sess.SessionID)
	}

	visible := true
	if authMsg.Visible != nil {
		visible = *authMsg.Visible
	}
	client := &obsClient{
		id:          h.nextClient.Add(1),
		sessionID:   sess.SessionID,
		workspaceID: sess.WorkspaceID,
		tokenHash:   tokenHash,
		conn:        conn,
		webcodecs:   authMsg.Caps.WebCodecs,
		visible:     visible,
		sendCh:      make(chan outboundFrame, h.sendQueueCap),
		flushCh:     make(chan struct{}),
		doneCh:      make(chan struct{}),
		writeDone:   make(chan struct{}),
	}

	// Atomically promote from preAuthConns to sessions and enqueue ready as the guaranteed 1st frame.
	leaderChanges, count, initialLeader, rejCode, rejReason, ok := h.registerClient(client, authMsg.LastAckSeq > 0, nextSeq)
	if !ok {
		h.rejectConn(conn, rejCode, rejReason)
		return
	}

	go h.writePump(client)

	h.notifyLeaderChanges(leaderChanges, client.id)
	h.emitClientCountChanged(SessionClientChange{
		SessionID:   sess.SessionID,
		WorkspaceID: sess.WorkspaceID,
		ClientCount: count,
	})

	h.logger.Info("obs client connected",
		slog.String("session_id", sess.SessionID),
		slog.String("workspace_id", sess.WorkspaceID),
		slog.Uint64("client_id", client.id),
		slog.Bool("webcodecs", client.webcodecs),
		slog.Bool("visible", visible),
		slog.Bool("audible_leader", initialLeader),
		slog.Int("session_clients", count),
	)

	h.readPump(client)
}

func (h *Hub) trackPreAuthConn(conn *websocket.Conn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.draining.Load() || len(h.preAuthConns) >= MaxPreAuthConnections {
		return false
	}
	h.preAuthConns[conn] = struct{}{}
	return true
}

func (h *Hub) untrackPreAuthConn(conn *websocket.Conn) {
	h.mu.Lock()
	delete(h.preAuthConns, conn)
	h.mu.Unlock()
}

func (h *Hub) rejectConn(conn *websocket.Conn, code int, reason string) {
	_ = conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(code, reason),
		time.Now().Add(min(h.writeTimeout, 2*time.Second)),
	)
	_ = conn.Close()
}

type leaderNotification struct {
	client *obsClient
	leader bool
}

func (h *Hub) registerClient(c *obsClient, resumed bool, nextSeq uint64) ([]leaderNotification, int, bool, int, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.preAuthConns, c.conn)
	if h.draining.Load() {
		return nil, 0, false, CloseCodeHandoff, "deploy handoff", false
	}
	if c.tokenHash != "" {
		if expAt, revoked := h.revokedHashes[c.tokenHash]; revoked {
			if time.Now().Before(expAt) {
				return nil, 0, false, CloseCodeUnauthorized, "token revoked", false
			}
			delete(h.revokedHashes, c.tokenHash)
		}
	}
	b := h.sessions[c.sessionID]
	if b == nil {
		b = &sessionBucket{
			sessionID:   c.sessionID,
			workspaceID: c.workspaceID,
		}
		h.sessions[c.sessionID] = b
	}
	if len(b.clients) >= MaxClientsPerSession {
		return nil, len(b.clients), false, CloseCodeTooManyConnections, "max 4 obs connections per session", false
	}
	b.clients = append(b.clients, c)
	h.activeConns.Add(1)
	changes := electLeaderLocked(b)
	initialLeader := c.audibleLeader

	// Enqueue ready while holding h.mu so no leader_state or utterance_start can overtake it.
	readyBytes, _ := json.Marshal(ServerReadyMessage{
		Type:          "ready",
		SessionID:     c.sessionID,
		Resumed:       resumed,
		AudibleLeader: initialLeader,
		NextSeq:       nextSeq,
	})
	c.sendCh <- outboundFrame{msgType: websocket.TextMessage, payload: readyBytes}
	h.wg.Add(2)

	return changes, len(b.clients), initialLeader, 0, "", true
}

func (h *Hub) unregisterClient(c *obsClient) ([]leaderNotification, int, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	b := h.sessions[c.sessionID]
	if b == nil {
		return nil, 0, false
	}
	idx := -1
	for i, existing := range b.clients {
		if existing == c {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, len(b.clients), false
	}
	copy(b.clients[idx:], b.clients[idx+1:])
	b.clients[len(b.clients)-1] = nil
	b.clients = b.clients[:len(b.clients)-1]
	h.activeConns.Add(-1)

	var changes []leaderNotification
	if len(b.clients) == 0 {
		delete(h.sessions, c.sessionID)
		b.leaderID = 0
		return nil, 0, true
	}
	changes = electLeaderLocked(b)
	return changes, len(b.clients), true
}

// electLeaderLocked enforces Single-Audible-Leader (C7):
// strictly prefers the earliest-connected visible client; falls back to the earliest-connected
// client if none report visible so single-tab background previews still produce audio.
func electLeaderLocked(b *sessionBucket) []leaderNotification {
	var winner *obsClient
	for _, c := range b.clients {
		if c.visible {
			winner = c
			break
		}
	}
	if winner == nil && len(b.clients) > 0 {
		winner = b.clients[0]
	}
	var winnerID uint64
	if winner != nil {
		winnerID = winner.id
	}
	b.leaderID = winnerID

	var changes []leaderNotification
	for _, c := range b.clients {
		isLeader := c.id == winnerID
		if c.audibleLeader != isLeader {
			c.audibleLeader = isLeader
			changes = append(changes, leaderNotification{client: c, leader: isLeader})
		}
	}
	return changes
}

func (h *Hub) notifyLeaderChanges(changes []leaderNotification, skipClientID uint64) {
	for _, ch := range changes {
		if ch.client.id == skipClientID {
			continue
		}
		payload, _ := json.Marshal(ServerLeaderStateMessage{
			Type:          "leader_state",
			AudibleLeader: ch.leader,
		})
		if !ch.client.enqueue(outboundFrame{msgType: websocket.TextMessage, payload: payload}) {
			h.evictSlowClient(ch.client)
		}
	}
}

func (h *Hub) emitClientCountChanged(change SessionClientChange) {
	if h.onClientCountChanged == nil {
		return
	}
	h.cbMu.Lock()
	// Re-read live ClientCount under cbMu (lock order: cbMu -> mu) so concurrent register/unregister
	// goroutines acquiring cbMu out of order can never regress ClientCount to a stale snapshot.
	change.ClientCount = h.ClientCount(change.SessionID)
	h.onClientCountChanged(change)
	h.cbMu.Unlock()
}

func (h *Hub) readPump(c *obsClient) {
	defer h.wg.Done()
	defer func() {
		c.forceClose(websocket.CloseNormalClosure, "", h.writeTimeout)
		changes, count, removed := h.unregisterClient(c)
		if removed {
			h.notifyLeaderChanges(changes, 0)
			h.emitClientCountChanged(SessionClientChange{
				SessionID:   c.sessionID,
				WorkspaceID: c.workspaceID,
				ClientCount: count,
			})
			h.logger.Info("obs client disconnected",
				slog.String("session_id", c.sessionID),
				slog.Uint64("client_id", c.id),
				slog.Int("session_clients", count),
			)
		}
	}()

	_ = c.conn.SetReadDeadline(time.Now().Add(h.readTimeout))
	c.conn.SetPongHandler(func(_ string) error {
		return c.conn.SetReadDeadline(time.Now().Add(h.readTimeout))
	})

	for {
		msgType, raw, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(h.readTimeout))
		if msgType != websocket.TextMessage {
			continue
		}
		var msg ClientMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		switch msg.Type {
		case "client_state":
			if msg.Visible != nil {
				var changes []leaderNotification
				h.mu.Lock()
				if c.visible != *msg.Visible {
					c.visible = *msg.Visible
					if b := h.sessions[c.sessionID]; b != nil {
						changes = electLeaderLocked(b)
					}
				}
				h.mu.Unlock()
				h.notifyLeaderChanges(changes, 0)
			}
		}
	}
}

func (h *Hub) writePump(c *obsClient) {
	defer h.wg.Done()
	defer close(c.writeDone)
	ticker := time.NewTicker(h.pingInterval)
	defer ticker.Stop()

	writeOne := func(frame outboundFrame) bool {
		if c.closed.Load() {
			return false
		}
		_ = c.conn.SetWriteDeadline(time.Now().Add(h.writeTimeout))
		if err := c.conn.WriteMessage(frame.msgType, frame.payload); err != nil {
			c.forceClose(websocket.CloseGoingAway, "write failed", h.writeTimeout)
			return false
		}
		return true
	}

	for {
		select {
		case <-c.doneCh:
			return
		case frame := <-c.sendCh:
			if !writeOne(frame) {
				return
			}
		case <-c.flushCh:
			// Drain all frames already queued in sendCh (drain_notice, audio tail, utterance_end)
			// before allowing CloseAllForHandoff to write Close 4000 and tear down the socket.
			for {
				select {
				case <-c.doneCh:
					return
				case frame := <-c.sendCh:
					if !writeOne(frame) {
						return
					}
				default:
					return
				}
			}
		case <-ticker.C:
			if c.closed.Load() {
				return
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(h.writeTimeout))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				c.forceClose(websocket.CloseGoingAway, "ping failed", h.writeTimeout)
				return
			}
		}
	}
}

func (h *Hub) evictSlowClient(c *obsClient) {
	if c.flushing.Load() || c.closed.Swap(true) {
		return
	}
	h.logger.Warn("evicting slow obs client",
		slog.String("session_id", c.sessionID),
		slog.Uint64("client_id", c.id),
	)
	// Close asynchronously so a stalled TCP peer's WriteControl deadline never stalls broadcasts to healthy tabs.
	go func() {
		c.closeOnce.Do(func() {
			close(c.doneCh)
			_ = c.conn.WriteControl(
				websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseTryAgainLater, "slow consumer"),
				time.Now().Add(min(h.writeTimeout, 2*time.Second)),
			)
			_ = c.conn.Close()
		})
	}()
}

// BroadcastJSON sends a JSON text frame to all clients in sessionID.
func (h *Hub) BroadcastJSON(sessionID string, msg any) {
	if h == nil || sessionID == "" {
		return
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return
	}
	h.mu.RLock()
	b := h.sessions[sessionID]
	var clients []*obsClient
	if b != nil && len(b.clients) > 0 {
		clients = make([]*obsClient, len(b.clients))
		copy(clients, b.clients)
	}
	h.mu.RUnlock()

	for _, c := range clients {
		if !c.enqueue(outboundFrame{msgType: websocket.TextMessage, payload: payload}) {
			h.evictSlowClient(c)
		}
	}
}

// BroadcastUtteranceStart sends utterance_start to all tabs in sessionID, setting Codec to
// "opus"/"ogg_opus" for the elected audible leader and "caption_only" for non-leader tabs (C7).
// The audible leader uses ctx-aware backpressure (matching SendBinaryToLeader) so back-to-back
// long utterances never falsely evict a healthy leader whose sendCh is transiently full.
// Returns (leaderID, leaderWebCodecs, hasLeader).
func (h *Hub) BroadcastUtteranceStart(ctx context.Context, sessionID string, base ServerUtteranceStartMessage) (uint64, bool, bool) {
	if h == nil || sessionID == "" {
		return 0, false, false
	}
	h.mu.RLock()
	b := h.sessions[sessionID]
	if b == nil || len(b.clients) == 0 {
		h.mu.RUnlock()
		return 0, false, false
	}
	leaderID := b.leaderID
	clients := make([]*obsClient, len(b.clients))
	copy(clients, b.clients)
	var leaderClient *obsClient
	for _, c := range clients {
		if c.id == leaderID {
			leaderClient = c
			break
		}
	}
	h.mu.RUnlock()
	if leaderClient == nil {
		return 0, false, false
	}

	leaderMsg := base
	if leaderClient.webcodecs {
		leaderMsg.Codec = "opus"
	} else {
		leaderMsg.Codec = "ogg_opus"
	}
	leaderBytes, _ := json.Marshal(leaderMsg)

	ok, timedOut := leaderClient.enqueueBlocking(ctx, outboundFrame{msgType: websocket.TextMessage, payload: leaderBytes}, h.writeTimeout)
	if !ok {
		if timedOut {
			h.evictSlowClient(leaderClient)
		}
		return 0, false, false
	}

	var nonLeaderBytes []byte
	if len(clients) > 1 {
		nonLeaderMsg := base
		nonLeaderMsg.Codec = "caption_only"
		nonLeaderBytes, _ = json.Marshal(nonLeaderMsg)
	}

	for _, c := range clients {
		if c.id == leaderID || len(nonLeaderBytes) == 0 {
			continue
		}
		if !c.enqueue(outboundFrame{msgType: websocket.TextMessage, payload: nonLeaderBytes}) {
			h.evictSlowClient(c)
		}
	}
	return leaderID, leaderClient.webcodecs, true
}

// BroadcastUtteranceEnd sends utterance_end to the target audible leader using ctx-aware
// backpressure (so the final SendBinaryToLeader batch filling sendCh never triggers false
// slow-consumer eviction), then broadcasts non-blocking to non-leader caption tabs.
// Returns true iff the leader received utterance_end.
func (h *Hub) BroadcastUtteranceEnd(ctx context.Context, sessionID string, leaderID uint64, msg ServerUtteranceEndMessage) bool {
	if h == nil || sessionID == "" || leaderID == 0 {
		return false
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return false
	}
	h.mu.RLock()
	b := h.sessions[sessionID]
	var (
		clients      []*obsClient
		leaderClient *obsClient
	)
	if b != nil && len(b.clients) > 0 {
		clients = make([]*obsClient, len(b.clients))
		copy(clients, b.clients)
		for _, c := range clients {
			if c.id == leaderID {
				leaderClient = c
				break
			}
		}
	}
	h.mu.RUnlock()
	if leaderClient == nil {
		return false
	}

	ok, timedOut := leaderClient.enqueueBlocking(ctx, outboundFrame{msgType: websocket.TextMessage, payload: payload}, h.writeTimeout)
	if !ok {
		if timedOut {
			h.evictSlowClient(leaderClient)
		}
		return false
	}

	for _, c := range clients {
		if c.id == leaderID {
			continue
		}
		if !c.enqueue(outboundFrame{msgType: websocket.TextMessage, payload: payload}) {
			h.evictSlowClient(c)
		}
	}
	return true
}

// SendBinaryToLeader delivers a binary audio frame strictly to the target audible leader client (C7),
// using ctx-aware backpressure bounded by writeTimeout so long utterances never evict healthy leaders.
func (h *Hub) SendBinaryToLeader(ctx context.Context, sessionID string, leaderID uint64, payload []byte) bool {
	if h == nil || sessionID == "" || leaderID == 0 || len(payload) == 0 {
		return false
	}
	h.mu.RLock()
	b := h.sessions[sessionID]
	var target *obsClient
	if b != nil {
		for _, c := range b.clients {
			if c.id == leaderID {
				target = c
				break
			}
		}
	}
	h.mu.RUnlock()
	if target == nil {
		return false
	}
	ok, timedOut := target.enqueueBlocking(ctx, outboundFrame{msgType: websocket.BinaryMessage, payload: payload}, h.writeTimeout)
	if !ok {
		if timedOut {
			h.evictSlowClient(target)
		}
		return false
	}
	return true
}

// DisconnectSession concurrently closes all active OBS tabs for sessionID (used on token rotation or session deletion).
func (h *Hub) DisconnectSession(sessionID string, code int, reason string) {
	h.RevokeTokenHashAndDisconnect(sessionID, "", code, reason)
}

// RevokeTokenHashAndDisconnect atomically records revokedTokenHash (if non-empty) and closes all
// active OBS tabs for sessionID under h.mu so in-flight pre-auth connections authenticated with the
// revoked hash right before rotation/deletion cannot slip through registerClient (#7).
func (h *Hub) RevokeTokenHashAndDisconnect(sessionID, revokedTokenHash string, code int, reason string) {
	if h == nil || sessionID == "" {
		return
	}
	if code == 0 {
		code = CloseCodeSessionClosed
	}
	var clients []*obsClient
	h.mu.Lock()
	if trimmedHash := strings.TrimSpace(revokedTokenHash); trimmedHash != "" {
		now := time.Now()
		if len(h.revokedHashes) >= 256 {
			for k, expAt := range h.revokedHashes {
				if !expAt.After(now) {
					delete(h.revokedHashes, k)
				}
			}
		}
		h.revokedHashes[trimmedHash] = now.Add(5 * time.Minute)
	}
	if b := h.sessions[sessionID]; b != nil {
		clients = make([]*obsClient, len(b.clients))
		copy(clients, b.clients)
	}
	h.mu.Unlock()

	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Add(1)
		go func(cl *obsClient) {
			defer wg.Done()
			cl.forceClose(code, reason, h.writeTimeout)
		}(c)
	}
	wg.Wait()
}

// BeginDrain marks the hub as draining (rejecting new upgrades with HTTP 503) and broadcasts
// drain_notice to all currently connected OBS clients so they prepare for jittered reconnect (C6).
func (h *Hub) BeginDrain(reconnectAfterMs int) {
	if h == nil {
		return
	}
	if reconnectAfterMs <= 0 {
		reconnectAfterMs = DefaultReconnectAfterMs
	}

	payload, _ := json.Marshal(ServerDrainNoticeMessage{
		Type:             "drain_notice",
		ReconnectAfterMs: reconnectAfterMs,
	})
	h.mu.Lock()
	h.draining.Store(true)
	var clients []*obsClient
	for _, b := range h.sessions {
		clients = append(clients, b.clients...)
	}
	h.mu.Unlock()

	for _, c := range clients {
		_ = c.enqueue(outboundFrame{msgType: websocket.TextMessage, payload: payload})
	}
}

// CloseAllForHandoff flushes queued outbound frames (drain_notice, utterance tail), sends WS Close
// (default CloseCodeHandoff=4000), and explicitly closes every hijacked WebSocket connection
// (including in-flight pre-auth handshakes) concurrently before http.Server.Shutdown runs (C6).
func (h *Hub) CloseAllForHandoff(ctx context.Context) error {
	return h.CloseAllWithCode(ctx, CloseCodeHandoff, "deploy handoff")
}

// CloseAllWithCode closes all authenticated and pre-auth WS connections with the given close code/reason.
func (h *Hub) CloseAllWithCode(ctx context.Context, code int, reason string) error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	h.draining.Store(true)
	var clients []*obsClient
	for _, b := range h.sessions {
		clients = append(clients, b.clients...)
	}
	preAuth := make([]*websocket.Conn, 0, len(h.preAuthConns))
	for conn := range h.preAuthConns {
		preAuth = append(preAuth, conn)
	}
	h.mu.Unlock()

	var closeWG sync.WaitGroup
	for _, conn := range preAuth {
		closeWG.Add(1)
		go func(c *websocket.Conn) {
			defer closeWG.Done()
			h.rejectConn(c, code, reason)
		}(conn)
	}
	for _, cl := range clients {
		closeWG.Add(1)
		go func(c *obsClient) {
			defer closeWG.Done()
			c.flushAndClose(ctx, code, reason, h.writeTimeout, handoffFlushGrace)
		}(cl)
	}
	closeWG.Wait()

	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ActiveSessionIDs returns a snapshot of session IDs that currently have >= 1 connected OBS client.
func (h *Hub) ActiveSessionIDs() []string {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]string, 0, len(h.sessions))
	for sid, b := range h.sessions {
		if len(b.clients) > 0 {
			out = append(out, sid)
		}
	}
	return out
}

// ValidateRawTokenSyntax rejects empty or overly long tokens before hashing.
func ValidateRawTokenSyntax(token string) bool {
	trimmed := strings.TrimSpace(token)
	return len(trimmed) >= 16 && len(trimmed) <= 256
}
