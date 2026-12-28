package speech

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

const (
	// silenceFlushGrace waits for disgo's defaultAudioSender to emit 5x 20ms Opus silence frames
	// (0xF8, 0xFF, 0xFE) and SpeakingFlagNone before attaching the next utterance provider.
	silenceFlushGrace = 160 * time.Millisecond

	// drainTailGrace waits after SpeakingFlagNone during deploy drain so Discord clients'
	// jitter buffers finish playing the last 60-100ms of speech before the socket closes.
	drainTailGrace = 110 * time.Millisecond

	// voiceCloseTimeout bounds waiting for worker shutdown and closing voice.Conn on disconnect.
	voiceCloseTimeout = 3 * time.Second

	// defaultDisconnectAckWait bounds waiting for Discord to echo VOICE_STATE_UPDATE(channel_id=nil)
	// before sending a fresh join during voice session recovery.
	defaultDisconnectAckWait = 1500 * time.Millisecond

	// defaultSwitchAckWait bounds waiting for disconnect ACK during VC switches, forced moves, and retries.
	defaultSwitchAckWait = 400 * time.Millisecond

	// defaultVoiceReadyWait bounds waiting for Voice WS + UDP + DAVE readiness before frame 0.
	defaultVoiceReadyWait = 20 * time.Second

	// defaultDirectAttachTimeout bounds direct Voice WS re-attach using persisted voice credentials.
	defaultDirectAttachTimeout = 5 * time.Second

	// defaultSameChannelOpenTimeout bounds same-channel Opcode 4 fallback during handoff re-attach.
	defaultSameChannelOpenTimeout = 1500 * time.Millisecond

	// chunkPrefetchLead starts synthesizing chunk k+1 this long before chunk k finishes playing
	// so inter-chunk gaps stay zero while early /skip avoids wasting chunk k+1 CPU.
	chunkPrefetchLead = 2 * time.Second

	// streamingChunkPrefetchLead gives streaming VOICEVOX chunk k+1 enough headroom to fill
	// Slice 0 + Slice 1 prebuffer (~1.0-1.5s warm) before chunk k finishes playing.
	streamingChunkPrefetchLead = 3 * time.Second

	// maxNonStreamingPrefetchLead bounds dynamic rune-based prefetch lead for non-streaming providers.
	maxNonStreamingPrefetchLead = 10 * time.Second

	// defaultUpstreamStallTimeout aborts a streaming utterance if upstream stops producing frames
	// before EOF for this duration.
	defaultUpstreamStallTimeout = 15 * time.Second

	// defaultMinConsumerStallTimeout floors consumer stall detection above voiceReadyWait so
	// transient DAVE handshakes and Voice 4006 recoveries are never prematurely aborted.
	defaultMinConsumerStallTimeout = 25 * time.Second

	// defaultMaxChunkPlaybackDuration caps wall duration of any single streaming chunk playback,
	// matching synthFlightMaxBudget so 100-rune chunks at 0.50x speed plus recovery finish safely.
	defaultMaxChunkPlaybackDuration = 2 * time.Minute
)

type monitoredChannelPair struct {
	vcID snowflake.ID
	tcID snowflake.ID
}

type guildLockEntry struct {
	mu   sync.Mutex
	refs int
}

// Pipeline orchestrates per-guild voice connections, async VC opening, bounded FIFO playback,
// empty-VC auto-disconnect, forced VC move tracking, deploy handoff draining, and zero-session unload callbacks.
//
// Lock order hierarchy (never acquire an earlier lock while holding a later lock):
//  1. p.guildConnMu[guildID] (serializes Open/Close/Move/Recover per guild)
//  2. p.cbMu (serializes lifecycle callbacks; callbacks must never synchronously acquire guildConnMu)
//  3. p.mu (guards session map, sessionSeq, shuttingDown, guildDisconnectAck)
//  4. sess.mu (leaf lock guarding per-session conn, stream, workerDone, cancel fns)
//  5. p.handoffProbeMu (leaf lock guarding per-conn direct re-attach probes)
type Pipeline struct {
	synth                  Synthesizer
	logger                 *slog.Logger
	silenceFn              func() time.Duration
	drainTailFn            func() time.Duration
	playbackTimeoutFn      func(opusBlob []byte) time.Duration
	prebufferFrames        int
	upstreamStallTimeout   time.Duration
	consumerStallTimeout   time.Duration
	maxPlaybackDuration    time.Duration
	disconnectAckWait      time.Duration
	switchAckWait          time.Duration
	voiceReadyWait         time.Duration
	directAttachTimeout    time.Duration
	sameChannelOpenTimeout time.Duration
	recoverBackoffs        []time.Duration

	mgrMu         sync.RWMutex
	voiceMgr      VoiceManager
	botUserID     snowflake.ID
	botUserIDFast atomic.Uint64
	inspector     VoiceChannelInspector

	drainOnce sync.Once
	drainCh   chan struct{}
	draining  atomic.Bool

	monitoredSnap atomic.Pointer[map[snowflake.ID]monitoredChannelPair]

	handoffProbeMu sync.Mutex
	handoffProbes  map[voice.Conn]chan error

	cbMu                sync.Mutex
	mu                  sync.RWMutex
	shuttingDown        bool
	sessionSeq          uint64
	sessions            map[snowflake.ID]*guildSession
	guildConnMu         map[snowflake.ID]*guildLockEntry
	guildDisconnectAck  map[snowflake.ID]chan struct{}
	onAllSessionsClosed func(ctx context.Context)
	onSessionJoined     func(guildID snowflake.ID)
	onSessionLeft       func(guildID snowflake.ID)
	onNextQueuedTask    func(guildID snowflake.ID, next UtteranceTask)
}

// NewPipeline creates a voice speech Pipeline.
func NewPipeline(synth Synthesizer, logger *slog.Logger) *Pipeline {
	if logger == nil {
		logger = slog.Default()
	}
	p := &Pipeline{
		synth:                  synth,
		logger:                 logger.With(slog.String("component", "speech-pipeline")),
		silenceFn:              func() time.Duration { return silenceFlushGrace },
		drainTailFn:            func() time.Duration { return drainTailGrace },
		playbackTimeoutFn:      defaultPlaybackTimeout,
		prebufferFrames:        streamPrebufferFrames,
		upstreamStallTimeout:   defaultUpstreamStallTimeout,
		maxPlaybackDuration:    defaultMaxChunkPlaybackDuration,
		disconnectAckWait:      defaultDisconnectAckWait,
		switchAckWait:          defaultSwitchAckWait,
		voiceReadyWait:         defaultVoiceReadyWait,
		directAttachTimeout:    defaultDirectAttachTimeout,
		sameChannelOpenTimeout: defaultSameChannelOpenTimeout,
		recoverBackoffs:        []time.Duration{0, 2 * time.Second, 5 * time.Second},
		drainCh:                make(chan struct{}),
		handoffProbes:          make(map[voice.Conn]chan error),
		sessions:               make(map[snowflake.ID]*guildSession),
		guildConnMu:            make(map[snowflake.ID]*guildLockEntry),
		guildDisconnectAck:     make(map[snowflake.ID]chan struct{}),
	}
	empty := make(map[snowflake.ID]monitoredChannelPair)
	p.monitoredSnap.Store(&empty)
	return p
}

func (p *Pipeline) lockGuildConn(guildID snowflake.ID) func() {
	p.mu.Lock()
	e := p.guildConnMu[guildID]
	if e == nil {
		e = &guildLockEntry{}
		p.guildConnMu[guildID] = e
	}
	e.refs++
	p.mu.Unlock()

	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		p.mu.Lock()
		e.refs--
		if e.refs == 0 && p.guildConnMu[guildID] == e {
			if _, active := p.sessions[guildID]; !active {
				delete(p.guildConnMu, guildID)
			}
		}
		p.mu.Unlock()
	}
}

// CleanupGuild releases idle per-guild lock state when the bot leaves a guild.
func (p *Pipeline) CleanupGuild(guildID snowflake.ID) {
	p.mu.Lock()
	if _, active := p.sessions[guildID]; !active {
		if e, ok := p.guildConnMu[guildID]; ok && e.refs == 0 {
			delete(p.guildConnMu, guildID)
		}
	}
	p.mu.Unlock()
}

func (p *Pipeline) signalDisconnectAckLocked(guildID snowflake.ID) {
	if ch, ok := p.guildDisconnectAck[guildID]; ok && ch != nil {
		close(ch)
		delete(p.guildDisconnectAck, guildID)
	}
}

func (p *Pipeline) closeConnAndWaitDisconnectAck(ctx context.Context, guildID snowflake.ID, conn voice.Conn, maxWait time.Duration) {
	if conn == nil {
		return
	}
	ackCh := make(chan struct{})
	p.mu.Lock()
	if prev, ok := p.guildDisconnectAck[guildID]; ok && prev != nil {
		close(prev)
	}
	p.guildDisconnectAck[guildID] = ackCh
	p.mu.Unlock()

	closeVoiceConnTimeout(conn)

	if maxWait > 0 {
		timer := time.NewTimer(maxWait)
		select {
		case <-ackCh:
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}

	p.mu.Lock()
	if p.guildDisconnectAck[guildID] == ackCh {
		delete(p.guildDisconnectAck, guildID)
	}
	p.mu.Unlock()
}

func (p *Pipeline) isSessionGenActiveLocked(guildID snowflake.ID, sess *guildSession, expectedGen uint64) (*guildSession, bool) {
	if p.shuttingDown || p.draining.Load() {
		return nil, false
	}
	cur, ok := p.sessions[guildID]
	if !ok || cur != sess || cur.moveGen != expectedGen {
		return nil, false
	}
	return cur, true
}

func (p *Pipeline) effectiveSwitchAckWaitLocked() time.Duration {
	if p.switchAckWait > 0 {
		return p.switchAckWait
	}
	return defaultSwitchAckWait
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	select {
	case <-ctx.Done():
		t.Stop()
		return false
	case <-t.C:
		return true
	}
}

func (p *Pipeline) invokeGuildCallback(guildID snowflake.ID, cb func(snowflake.ID)) {
	if cb == nil {
		return
	}
	p.cbMu.Lock()
	defer p.cbMu.Unlock()
	cb(guildID)
}

func (p *Pipeline) invokeAllSessionsClosedIfSeq(expectedSeq uint64, cb func(context.Context)) {
	if cb == nil {
		return
	}
	p.cbMu.Lock()
	defer p.cbMu.Unlock()
	p.mu.Lock()
	stillEmpty := !p.shuttingDown && len(p.sessions) == 0 && p.sessionSeq == expectedSeq
	p.mu.Unlock()
	if !stillEmpty {
		return
	}
	uCtx, uCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer uCancel()
	cb(uCtx)
}

// SetOnAllSessionsClosed registers a hook invoked whenever active VC session count drops to 0
// during normal operation (never during Shutdown).
func (p *Pipeline) SetOnAllSessionsClosed(fn func(ctx context.Context)) {
	p.mu.Lock()
	p.onAllSessionsClosed = fn
	p.mu.Unlock()
}

// SetOnSessionJoined registers a hook invoked whenever a guild VC session is created or re-joined.
func (p *Pipeline) SetOnSessionJoined(fn func(guildID snowflake.ID)) {
	p.mu.Lock()
	p.onSessionJoined = fn
	p.mu.Unlock()
}

// SetOnSessionLeft registers a hook invoked when a guild VC session ends explicitly or automatically
// during normal operation (never when replaced by Join or during Shutdown).
func (p *Pipeline) SetOnSessionLeft(fn func(guildID snowflake.ID)) {
	p.mu.Lock()
	p.onSessionLeft = fn
	p.mu.Unlock()
}

// SetOnNextQueuedTask registers a non-destructive lookahead hook invoked asynchronously during the
// final chunk playback of the current utterance when another task is already queued behind it.
func (p *Pipeline) SetOnNextQueuedTask(fn func(guildID snowflake.ID, next UtteranceTask)) {
	p.mu.Lock()
	p.onNextQueuedTask = fn
	p.mu.Unlock()
}

func (p *Pipeline) getOnNextQueuedTask() func(guildID snowflake.ID, next UtteranceTask) {
	p.mu.RLock()
	fn := p.onNextQueuedTask
	p.mu.RUnlock()
	return fn
}

// ActiveSessions returns a snapshot of all currently connected guild VC sessions.
func (p *Pipeline) ActiveSessions() []SessionSnapshot {
	inspector := p.getInspector()
	p.mu.RLock()
	out := make([]SessionSnapshot, 0, len(p.sessions))
	for _, sess := range p.sessions {
		qDepth := 0
		if sess.queue != nil {
			qDepth = sess.queue.Len()
		}
		memberCount := len(sess.vcMembers[sess.voiceChannelID])
		out = append(out, SessionSnapshot{
			GuildID:        sess.guildID,
			VoiceChannelID: sess.voiceChannelID,
			TextChannelID:  sess.textChannelID,
			JoinedAt:       sess.joinedAt,
			QueueDepth:     qDepth,
			MemberCount:    memberCount,
			AutoReadVCChat: sess.autoReadVCChat,
		})
	}
	p.mu.RUnlock()
	if inspector != nil {
		for i := range out {
			if cnt, known := inspector.NonBotMemberCount(out[i].GuildID, out[i].VoiceChannelID); known {
				out[i].MemberCount = cnt
			}
		}
	}
	return out
}

func (p *Pipeline) isShuttingDown() bool {
	p.mu.RLock()
	sd := p.shuttingDown
	p.mu.RUnlock()
	return sd
}

// SetVoiceManager binds the disgo voice.Manager and self bot user ID.
func (p *Pipeline) SetVoiceManager(mgr VoiceManager, botUserID snowflake.ID) {
	p.mgrMu.Lock()
	p.voiceMgr = mgr
	p.botUserID = botUserID
	p.botUserIDFast.Store(uint64(botUserID))
	p.mgrMu.Unlock()
}

// BotUserIDFast returns the cached bot user ID without acquiring mgrMu.
func (p *Pipeline) BotUserIDFast() snowflake.ID {
	if p == nil {
		return 0
	}
	return snowflake.ID(p.botUserIDFast.Load())
}

// SetInspector binds a live Discord cache inspector for accurate Stage & occupancy checks.
func (p *Pipeline) SetInspector(ins VoiceChannelInspector) {
	p.mgrMu.Lock()
	p.inspector = ins
	p.mgrMu.Unlock()
}

func (p *Pipeline) getVoiceManager() (VoiceManager, snowflake.ID) {
	p.mgrMu.RLock()
	mgr, uid := p.voiceMgr, p.botUserID
	p.mgrMu.RUnlock()
	return mgr, uid
}

func (p *Pipeline) getInspector() VoiceChannelInspector {
	p.mgrMu.RLock()
	ins := p.inspector
	p.mgrMu.RUnlock()
	return ins
}

// publishMonitoredSnapshotLocked replaces the lock-free monitored channels map.
// Caller MUST hold p.mu.Lock().
func (p *Pipeline) publishMonitoredSnapshotLocked() {
	snap := make(map[snowflake.ID]monitoredChannelPair, len(p.sessions))
	for gid, sess := range p.sessions {
		snap[gid] = monitoredChannelPair{
			vcID: sess.voiceChannelID,
			tcID: sess.textChannelID,
		}
	}
	p.monitoredSnap.Store(&snap)
}

// HasGuildSessionFast reports whether guildID currently has an active VC session without acquiring p.mu.
func (p *Pipeline) HasGuildSessionFast(guildID snowflake.ID) bool {
	if p == nil || guildID == 0 {
		return false
	}
	snap := p.monitoredSnap.Load()
	if snap == nil || len(*snap) == 0 {
		return false
	}
	_, ok := (*snap)[guildID]
	return ok
}

// IsChannelMonitoredFast reports whether (guildID, channelID) could possibly be read by an active VC
// session (matching either textChannelID or voiceChannelID) without acquiring any lock.
func (p *Pipeline) IsChannelMonitoredFast(guildID, channelID snowflake.ID) bool {
	if p == nil || guildID == 0 || channelID == 0 {
		return false
	}
	snap := p.monitoredSnap.Load()
	if snap == nil || len(*snap) == 0 {
		return false
	}
	pair, ok := (*snap)[guildID]
	if !ok {
		return false
	}
	return ShouldMonitorChannel(pair.vcID, pair.tcID, channelID, true)
}

// ShouldMonitorChannel reports whether targetChID should be read/prewarmed for a session.
// When autoReadTextInVoice is true, the connected VC's built-in Text-in-Voice channel is also monitored.
func ShouldMonitorChannel(vcID, textChID, targetChID snowflake.ID, autoReadTextInVoice bool) bool {
	if targetChID == 0 {
		return false
	}
	if targetChID == textChID {
		return true
	}
	return autoReadTextInVoice && vcID != 0 && targetChID == vcID
}

// ActiveSessionCount returns the total number of guilds with an active VC session.
func (p *Pipeline) ActiveSessionCount() int {
	p.mu.RLock()
	n := len(p.sessions)
	p.mu.RUnlock()
	return n
}

// IsMemberInVC reports whether userID is currently tracked inside the bot's active VC in guildID.
func (p *Pipeline) IsMemberInVC(guildID, userID snowflake.ID) bool {
	p.mu.RLock()
	sess, ok := p.sessions[guildID]
	var vcID snowflake.ID
	var fallbackPresent bool
	if ok {
		vcID = sess.voiceChannelID
		_, fallbackPresent = sess.vcMembers[vcID][userID]
	}
	p.mu.RUnlock()
	if !ok {
		return false
	}
	if ins, ok := p.getInspector().(VoiceMemberInspector); ok && ins != nil {
		if inVC, known := ins.IsMemberInChannel(guildID, vcID, userID); known {
			return inVC
		}
	}
	return fallbackPresent
}

// SetAutoReadVCChat updates whether Text-in-Voice messages inside the connected VC are auto-read.
func (p *Pipeline) SetAutoReadVCChat(guildID snowflake.ID, enabled bool) {
	p.mu.Lock()
	if sess, ok := p.sessions[guildID]; ok {
		sess.autoReadVCChat = enabled
	}
	p.mu.Unlock()
}

// MonitoredChannels returns (voiceChannelID, textChannelID, connected) for guildID.
func (p *Pipeline) MonitoredChannels(guildID snowflake.ID) (snowflake.ID, snowflake.ID, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	sess, ok := p.sessions[guildID]
	if !ok {
		return 0, 0, false
	}
	return sess.voiceChannelID, sess.textChannelID, true
}
