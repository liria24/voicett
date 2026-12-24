package speech

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/discord"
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
)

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
	disconnectAckWait      time.Duration
	switchAckWait          time.Duration
	voiceReadyWait         time.Duration
	directAttachTimeout    time.Duration
	sameChannelOpenTimeout time.Duration
	recoverBackoffs        []time.Duration

	mgrMu     sync.RWMutex
	voiceMgr  VoiceManager
	botUserID snowflake.ID
	inspector VoiceChannelInspector

	drainOnce sync.Once
	drainCh   chan struct{}
	draining  atomic.Bool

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
}

// NewPipeline creates a voice speech Pipeline.
func NewPipeline(synth Synthesizer, logger *slog.Logger) *Pipeline {
	if logger == nil {
		logger = slog.Default()
	}
	return &Pipeline{
		synth:                  synth,
		logger:                 logger.With(slog.String("component", "speech-pipeline")),
		silenceFn:              func() time.Duration { return silenceFlushGrace },
		drainTailFn:            func() time.Duration { return drainTailGrace },
		playbackTimeoutFn:      defaultPlaybackTimeout,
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

	cCtx, cCancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
	closeVoiceConn(cCtx, conn)
	cCancel()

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

func (p *Pipeline) invokeSessionJoined(guildID snowflake.ID, cb func(snowflake.ID)) {
	if cb == nil {
		return
	}
	p.cbMu.Lock()
	defer p.cbMu.Unlock()
	cb(guildID)
}

func (p *Pipeline) invokeSessionLeft(guildID snowflake.ID, cb func(snowflake.ID)) {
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
	p.mgrMu.Unlock()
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

// Join initiates an asynchronous voice connection to voiceChannelID (never blocking Gateway handlers)
// and monitors textChannelID for messages to speak. Re-joining the same VC updates textChannelID
// immediately without tearing down or reopening the active voice connection.
func (p *Pipeline) Join(
	ctx context.Context,
	guildID snowflake.ID,
	voiceChannelID snowflake.ID,
	textChannelID snowflake.ID,
	initialMembers map[snowflake.ID]struct{},
	onReady func(err error),
) error {
	_, err := p.joinInternal(ctx, guildID, voiceChannelID, textChannelID, initialMembers, false, onReady)
	return err
}

// JoinIfNotConnected atomically joins voiceChannelID only when guildID has no active session.
// Returns (false, nil) if a session already exists without modifying it.
func (p *Pipeline) JoinIfNotConnected(
	ctx context.Context,
	guildID snowflake.ID,
	voiceChannelID snowflake.ID,
	textChannelID snowflake.ID,
	initialMembers map[snowflake.ID]struct{},
	onReady func(err error),
) (bool, error) {
	return p.joinInternal(ctx, guildID, voiceChannelID, textChannelID, initialMembers, true, onReady)
}

func (p *Pipeline) joinInternal(
	ctx context.Context,
	guildID snowflake.ID,
	voiceChannelID snowflake.ID,
	textChannelID snowflake.ID,
	initialMembers map[snowflake.ID]struct{},
	onlyIfNotConnected bool,
	onReady func(err error),
) (bool, error) {
	mgr, _ := p.getVoiceManager()
	if mgr == nil {
		return false, errors.New("speech: voice manager not ready")
	}

	p.mu.Lock()
	if p.shuttingDown || p.draining.Load() {
		p.mu.Unlock()
		return false, errors.New("speech: pipeline shutting down")
	}
	if existing, ok := p.sessions[guildID]; ok {
		if onlyIfNotConnected {
			p.mu.Unlock()
			return false, nil
		}
		if existing.voiceChannelID == voiceChannelID {
			curStream := existing.getStream()
			healthy := !existing.moving && existing.getConn() != nil && curStream != nil && !curStream.closed.Load()
			if healthy {
				existing.textChannelID = textChannelID
				if len(initialMembers) > 0 {
					m := make(map[snowflake.ID]struct{}, len(initialMembers))
					for uid := range initialMembers {
						m[uid] = struct{}{}
					}
					existing.vcMembers[voiceChannelID] = m
				}
				joinedCb := p.onSessionJoined
				p.mu.Unlock()
				p.invokeSessionJoined(guildID, joinedCb)
				if onReady != nil {
					onReady(nil)
				}
				return true, nil
			}
		}
	}

	var oldConn voice.Conn
	var oldWorkerDone <-chan struct{}
	// Replacing an existing session in the same guild MUST NOT trigger onAllSessionsClosed or onSessionLeft.
	if existing, ok := p.sessions[guildID]; ok {
		p.stopSessionLocked(guildID, existing)
		oldConn = existing.takeConn()
		oldWorkerDone = existing.getWorkerDone()
	}

	sCtx, cancel := context.WithCancel(context.Background())
	sess := &guildSession{
		guildID:        guildID,
		voiceChannelID: voiceChannelID,
		textChannelID:  textChannelID,
		joinedAt:       time.Now().UTC(),
		autoReadVCChat: true,
		selfDeaf:       true,
		moving:         true,
		moveGen:        1,
		queue:          NewGuildQueue(MaxGuildQueueSize),
		ctx:            sCtx,
		cancel:         cancel,
		vcMembers:      make(map[snowflake.ID]map[snowflake.ID]struct{}),
	}
	if len(initialMembers) > 0 {
		m := make(map[snowflake.ID]struct{}, len(initialMembers))
		for uid := range initialMembers {
			m[uid] = struct{}{}
		}
		sess.vcMembers[voiceChannelID] = m
	}
	p.sessions[guildID] = sess
	p.sessionSeq++
	joinedCb := p.onSessionJoined
	switchWait := p.switchAckWait
	if switchWait <= 0 {
		switchWait = defaultSwitchAckWait
	}
	p.mu.Unlock()

	p.invokeSessionJoined(guildID, joinedCb)

	// CRITICAL: conn.Close / conn.Open MUST run asynchronously outside Gateway event listener threads.
	go func() {
		unlockGuild := p.lockGuildConn(guildID)
		defer unlockGuild()

		if oldConn != nil {
			if p.draining.Load() {
				closeVoiceConnLocally(mgr, guildID, oldConn)
				return
			}
			cCtx, cCancel := context.WithTimeout(sCtx, voiceCloseTimeout)
			waitWorkerDone(cCtx, oldWorkerDone)
			cCancel()
			p.closeConnAndWaitDisconnectAck(sCtx, guildID, oldConn, switchWait)
			p.mu.Lock()
			if curAfter, exists := p.sessions[guildID]; exists && curAfter == sess {
				curAfter.voiceToken = ""
				curAfter.needsRemoteDisconnect = false
			}
			p.mu.Unlock()
		}

		p.mu.Lock()
		if cur, ok := p.sessions[guildID]; p.shuttingDown || p.draining.Load() || !ok || cur != sess || cur.moveGen != 1 {
			p.mu.Unlock()
			return
		}
		conn := mgr.CreateConn(guildID)
		sess.setConn(conn)
		p.mu.Unlock()

		// Derive openCtx from session-scoped sCtx so replacing/leaving cancels stale conn.Open immediately.
		openCtx, openCancel := context.WithTimeout(sCtx, 15*time.Second)
		if ctx != nil && ctx.Done() != nil {
			stop := context.AfterFunc(ctx, openCancel)
			defer stop()
		}
		defer openCancel()

		if err := conn.Open(openCtx, voiceChannelID, false, true); err != nil {
			p.logger.Error("failed to open voice connection",
				slog.String("guild_id", guildID.String()),
				slog.String("channel_id", voiceChannelID.String()),
				slog.Any("err", err),
			)
			if p.draining.Load() {
				if sess.takeIfConn(conn) {
					closeVoiceConnLocally(mgr, guildID, conn)
				}
				if onReady != nil {
					onReady(err)
				}
				return
			}
			// Only tear down if this initial join generation is still active; otherwise release conn if unclaimed.
			if !p.leaveSessionIfGen(guildID, sess, 1) && sess.takeIfConn(conn) {
				cCtx, cCancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
				closeVoiceConn(cCtx, conn)
				cCancel()
			}
			if onReady != nil {
				onReady(err)
			}
			return
		}

		p.mu.Lock()
		draining := p.draining.Load()
		if cur, ok := p.sessions[guildID]; p.shuttingDown || draining || !ok || cur != sess || cur.moveGen != 1 {
			useLocal := p.shuttingDown || draining
			p.mu.Unlock()
			if sess.takeIfConn(conn) {
				if useLocal {
					closeVoiceConnLocally(mgr, guildID, conn)
				} else {
					cCtx, cCancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
					closeVoiceConn(cCtx, conn)
					cCancel()
				}
			}
			return
		}
		sess.moving = false
		stream := newSessionOpusProvider()
		sess.setStream(stream)
		sess.notifyReady()
		p.ensureWorkerStartedLocked(sess)
		p.mu.Unlock()

		conn.SetOpusFrameProvider(stream)
		if onReady != nil {
			onReady(nil)
		}
	}()

	return true, nil
}

// SetAutoReadVCChat updates whether Text-in-Voice messages inside the connected VC are auto-read.
func (p *Pipeline) SetAutoReadVCChat(guildID snowflake.ID, enabled bool) {
	p.mu.Lock()
	if sess, ok := p.sessions[guildID]; ok {
		sess.autoReadVCChat = enabled
	}
	p.mu.Unlock()
}

// ShouldReadChannel reports whether messages posted in channelID should be spoken for guildID.
func (p *Pipeline) ShouldReadChannel(guildID, channelID snowflake.ID) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	sess, ok := p.sessions[guildID]
	if !ok {
		return false
	}
	return ShouldMonitorChannel(sess.voiceChannelID, sess.textChannelID, channelID, sess.autoReadVCChat)
}

// Leave disconnects the bot from guildID's VC and clears queued utterances asynchronously.
func (p *Pipeline) Leave(_ context.Context, guildID snowflake.ID) bool {
	p.mu.Lock()
	sess, ok := p.sessions[guildID]
	var becameEmpty bool
	var seq uint64
	var cb func(context.Context)
	var leftCb func(snowflake.ID)
	var conn voice.Conn
	var needsRemote bool
	if ok {
		needsRemote = sess.awaitingHandoff || sess.needsRemoteDisconnect
		sess.needsRemoteDisconnect = false
		p.stopSessionLocked(guildID, sess)
		conn = sess.takeConn()
		becameEmpty = !p.shuttingDown && len(p.sessions) == 0
		seq = p.sessionSeq
		cb = p.onAllSessionsClosed
		if !p.shuttingDown {
			leftCb = p.onSessionLeft
		}
	}
	p.mu.Unlock()
	if !ok {
		return false
	}

	p.invokeSessionLeft(guildID, leftCb)
	if conn == nil && needsRemote {
		p.disconnectAwaitingHandoffAndNotify(guildID, sess.getWorkerDone(), becameEmpty, seq, cb)
		return true
	}
	p.closeConnAndMaybeNotifyEmpty(guildID, conn, sess.getWorkerDone(), becameEmpty, seq, cb)
	return true
}

func (p *Pipeline) leaveSession(guildID snowflake.ID, target *guildSession) bool {
	p.mu.Lock()
	cur, ok := p.sessions[guildID]
	if !ok || cur != target {
		p.mu.Unlock()
		return false
	}
	p.stopSessionLocked(guildID, cur)
	becameEmpty := !p.shuttingDown && len(p.sessions) == 0
	seq := p.sessionSeq
	cb := p.onAllSessionsClosed
	var leftCb func(snowflake.ID)
	if !p.shuttingDown {
		leftCb = p.onSessionLeft
	}
	p.mu.Unlock()

	p.invokeSessionLeft(guildID, leftCb)
	p.closeConnAndMaybeNotifyEmpty(guildID, cur.takeConn(), cur.getWorkerDone(), becameEmpty, seq, cb)
	return true
}

func (p *Pipeline) leaveSessionIfGen(guildID snowflake.ID, target *guildSession, gen uint64) bool {
	p.mu.Lock()
	cur, ok := p.sessions[guildID]
	if !ok || cur != target || cur.moveGen != gen {
		p.mu.Unlock()
		return false
	}
	p.stopSessionLocked(guildID, cur)
	becameEmpty := !p.shuttingDown && len(p.sessions) == 0
	seq := p.sessionSeq
	cb := p.onAllSessionsClosed
	var leftCb func(snowflake.ID)
	if !p.shuttingDown {
		leftCb = p.onSessionLeft
	}
	p.mu.Unlock()

	p.invokeSessionLeft(guildID, leftCb)
	p.closeConnAndMaybeNotifyEmpty(guildID, cur.takeConn(), cur.getWorkerDone(), becameEmpty, seq, cb)
	return true
}

func (p *Pipeline) stopSessionLocked(guildID snowflake.ID, sess *guildSession) {
	delete(p.sessions, guildID)
	p.sessionSeq++
	sess.skipGen.Add(1)
	sess.cancel()
	sess.queue.Clear()

	sess.mu.Lock()
	cancelSynth := sess.synthCancel
	sess.synthCancel = nil
	cancelPreStart := sess.preStartCancel
	sess.preStartCancel = nil
	cancelMove := sess.moveCancel
	sess.moveCancel = nil
	stream := sess.stream
	sess.stream = nil
	sess.mu.Unlock()

	if cancelMove != nil {
		cancelMove()
	}
	if cancelPreStart != nil {
		cancelPreStart()
	}
	if cancelSynth != nil {
		cancelSynth()
	}
	if stream != nil {
		stream.Close()
	}
	sess.notifyReady()
}

// EnqueueText sanitizes raw message content, applies compiled dictionary rules, chunks (<=100 runes,
// capped at DefaultMaxMessageChunks), and queues one message task if guildID is monitoring textChannelID.
func (p *Pipeline) EnqueueText(
	guildID snowflake.ID,
	textChannelID snowflake.ID,
	rawText string,
	req SynthesisRequest,
	dictRules []DictRule,
	maxChunkRunes int,
	autoReadTextInVoice bool,
) (int, error) {
	return p.EnqueueTextWithMessageID(guildID, textChannelID, 0, rawText, req, dictRules, maxChunkRunes, autoReadTextInVoice)
}

// EnqueueTextWithMessageID behaves like EnqueueText while attaching the Discord message ID
// to the queued UtteranceTask for handoff tracking and deduplication.
func (p *Pipeline) EnqueueTextWithMessageID(
	guildID snowflake.ID,
	textChannelID snowflake.ID,
	messageID snowflake.ID,
	rawText string,
	req SynthesisRequest,
	dictRules []DictRule,
	maxChunkRunes int,
	autoReadTextInVoice bool,
) (int, error) {
	p.mu.RLock()
	sess, ok := p.sessions[guildID]
	var vcID, monitoredCh snowflake.ID
	var awaitingHandoff bool
	if ok {
		vcID = sess.voiceChannelID
		monitoredCh = sess.textChannelID
		awaitingHandoff = sess.awaitingHandoff
	}
	p.mu.RUnlock()

	if !ok || !ShouldMonitorChannel(vcID, monitoredCh, textChannelID, autoReadTextInVoice) {
		return 0, nil
	}

	chunks := CapMessageChunks(ChunkTextWithRules(rawText, dictRules, maxChunkRunes), DefaultMaxMessageChunks)
	if len(chunks) == 0 {
		return 0, nil
	}

	baseReq := NormalizeRequest(req)
	if err := sess.queue.Push(UtteranceTask{
		MessageID: messageID,
		ChannelID: textChannelID,
		Request:   baseReq,
		Chunks:    chunks,
	}); err != nil {
		return 0, err
	}
	// If a restored handoff session had an empty queue until a RESUME-replayed message arrived,
	// start its worker immediately so Lane B pre-synthesizes chunk 0 during Voice/DAVE handshake.
	if awaitingHandoff && !p.draining.Load() {
		p.mu.Lock()
		if cur, exists := p.sessions[guildID]; exists && cur == sess && !p.shuttingDown {
			p.ensureWorkerStartedLocked(cur)
		}
		p.mu.Unlock()
	}
	return len(chunks), nil
}

// SkipCurrent aborts only the currently playing/synthesizing message for guildID while leaving queued messages intact.
func (p *Pipeline) SkipCurrent(guildID snowflake.ID) bool {
	p.mu.RLock()
	sess, ok := p.sessions[guildID]
	p.mu.RUnlock()
	if !ok {
		return false
	}
	sess.skipGen.Add(1)
	sess.mu.Lock()
	cancelSynth := sess.synthCancel
	stream := sess.stream
	sess.mu.Unlock()
	if cancelSynth != nil {
		cancelSynth()
	}
	if stream != nil {
		stream.SkipCurrent()
	}
	return true
}

// Skip aborts any in-flight synthesis or Opus playback and clears pending queue entries for guildID.
func (p *Pipeline) Skip(guildID snowflake.ID) bool {
	p.mu.RLock()
	sess, ok := p.sessions[guildID]
	p.mu.RUnlock()
	if !ok {
		return false
	}
	sess.skipGen.Add(1)
	sess.queue.Clear()
	sess.mu.Lock()
	cancelSynth := sess.synthCancel
	stream := sess.stream
	sess.mu.Unlock()
	if cancelSynth != nil {
		cancelSynth()
	}
	if stream != nil {
		stream.SkipCurrent()
	}
	return true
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

// HandleVoiceStateUpdate maintains non-bot VC membership counts (auto-leaving empty VCs)
// and handles admin drag-moves cleanly while ignoring transient self-disconnect events
// emitted when closing the previous voice.Conn during a channel switch.
func (p *Pipeline) HandleVoiceStateUpdate(vs discord.VoiceState, isBot bool) {
	_, botID := p.getVoiceManager()
	if botID == 0 {
		return
	}
	inspector := p.getInspector()

	p.mu.Lock()
	if vs.UserID == botID && (vs.ChannelID == nil || *vs.ChannelID == 0) {
		p.signalDisconnectAckLocked(vs.GuildID)
	}
	sess, ok := p.sessions[vs.GuildID]
	if !ok {
		p.mu.Unlock()
		return
	}

	// Case 1: Update for the TTS bot itself.
	if vs.UserID == botID {
		if vs.ChannelID == nil || *vs.ChannelID == 0 {
			if sess.moving && !sess.awaitingHandoff {
				// Ignore transient ChannelID=nil emitted by oldConn.Close during a Join/Move/Recover transition.
				p.mu.Unlock()
				return
			}
			// Guard against out-of-order async VOICE_STATE_UPDATE(nil) arriving after a fresh rejoin.
			if !sess.awaitingHandoff {
				if vmi, ok := inspector.(VoiceMemberInspector); ok && vmi != nil {
					vcID := sess.voiceChannelID
					moveGen := sess.moveGen
					p.mu.Unlock()
					inVC, known := vmi.IsMemberInChannel(vs.GuildID, vcID, botID)
					if known && inVC {
						p.logger.Debug("ignoring stale async self-disconnect event; bot is present in VC",
							slog.String("guild_id", vs.GuildID.String()),
							slog.String("channel_id", vcID.String()),
						)
						return
					}
					p.mu.Lock()
					cur, exists := p.sessions[vs.GuildID]
					if !exists || cur != sess || (cur.moving && !cur.awaitingHandoff) || cur.moveGen != moveGen {
						p.mu.Unlock()
						return
					}
				}
			}
			// Disconnected externally -> tear down cleanly.
			sess.needsRemoteDisconnect = false
			p.stopSessionLocked(vs.GuildID, sess)
			becameEmpty := !p.shuttingDown && len(p.sessions) == 0
			seq := p.sessionSeq
			cb := p.onAllSessionsClosed
			var leftCb func(snowflake.ID)
			if !p.shuttingDown {
				leftCb = p.onSessionLeft
			}
			p.mu.Unlock()
			p.invokeSessionLeft(vs.GuildID, leftCb)
			p.closeConnAndMaybeNotifyEmpty(vs.GuildID, sess.takeConn(), sess.getWorkerDone(), becameEmpty, seq, cb)
			return
		}

		if vs.SessionID != "" {
			sess.voiceSessionID = vs.SessionID
		}
		sess.selfMute = vs.SelfMute
		sess.selfDeaf = vs.SelfDeaf

		if *vs.ChannelID != sess.voiceChannelID {
			if sess.awaitingHandoff {
				// Bot was moved while container was restarting; update target channel so ReattachHandoffVoice attaches there.
				newVC := *vs.ChannelID
				oldVC := sess.voiceChannelID
				sess.voiceChannelID = newVC
				delete(sess.vcMembers, oldVC)
				if sess.textChannelID == oldVC && sess.autoReadVCChat {
					sess.textChannelID = newVC
				}
				p.mu.Unlock()
				return
			}
			newVC := *vs.ChannelID
			oldVC := sess.voiceChannelID
			moveGen := sess.moveGen
			if inspector != nil {
				p.mu.Unlock()
				isStage := inspector.IsStageChannel(newVC)
				destCount, destKnown := inspector.NonBotMemberCount(vs.GuildID, newVC)
				p.mu.Lock()

				cur, ok := p.sessions[vs.GuildID]
				if !ok || cur != sess || cur.voiceChannelID != oldVC || cur.moveGen != moveGen {
					p.mu.Unlock()
					return
				}
				if isStage {
					p.stopSessionLocked(vs.GuildID, sess)
					becameEmpty := !p.shuttingDown && len(p.sessions) == 0
					seq := p.sessionSeq
					cb := p.onAllSessionsClosed
					var leftCb func(snowflake.ID)
					if !p.shuttingDown {
						leftCb = p.onSessionLeft
					}
					p.mu.Unlock()
					p.logger.Info("auto-leaving stage channel after forced move",
						slog.String("guild_id", vs.GuildID.String()),
						slog.String("channel_id", newVC.String()),
					)
					p.invokeSessionLeft(vs.GuildID, leftCb)
					p.closeConnAndMaybeNotifyEmpty(vs.GuildID, sess.takeConn(), sess.getWorkerDone(), becameEmpty, seq, cb)
					return
				}
				if destKnown && destCount == 0 {
					p.stopSessionLocked(vs.GuildID, sess)
					becameEmpty := !p.shuttingDown && len(p.sessions) == 0
					seq := p.sessionSeq
					cb := p.onAllSessionsClosed
					var leftCb func(snowflake.ID)
					if !p.shuttingDown {
						leftCb = p.onSessionLeft
					}
					p.mu.Unlock()
					p.logger.Info("auto-leaving empty destination VC after forced move",
						slog.String("guild_id", vs.GuildID.String()),
						slog.String("channel_id", newVC.String()),
					)
					p.invokeSessionLeft(vs.GuildID, leftCb)
					p.closeConnAndMaybeNotifyEmpty(vs.GuildID, sess.takeConn(), sess.getWorkerDone(), becameEmpty, seq, cb)
					return
				}
			}

			if p.draining.Load() {
				p.mu.Unlock()
				return
			}
			mgr, _ := p.getVoiceManager()
			if mgr == nil {
				p.logger.Warn("cannot follow forced VC move: voice manager not ready",
					slog.String("guild_id", vs.GuildID.String()),
					slog.String("new_vc", newVC.String()),
				)
				p.mu.Unlock()
				return
			}

			// Bot was force-moved by an admin to a new VC.
			sess.voiceChannelID = newVC
			if sess.textChannelID == oldVC && sess.autoReadVCChat {
				sess.textChannelID = newVC
			}
			sess.moving = true
			sess.moveGen++
			myGen := sess.moveGen
			moveCtx, moveCancel := context.WithCancel(sess.ctx)
			sess.setMoveCancel(moveCancel)
			switchWait := p.switchAckWait
			if switchWait <= 0 {
				switchWait = defaultSwitchAckWait
			}
			p.mu.Unlock()

			go func() {
				defer moveCancel()
				unlockGuild := p.lockGuildConn(vs.GuildID)
				defer unlockGuild()

				p.mu.Lock()
				cur, ok := p.sessions[vs.GuildID]
				if p.shuttingDown || p.draining.Load() || !ok || cur != sess || cur.moveGen != myGen {
					p.mu.Unlock()
					return
				}
				oldConn := cur.takeConn()
				cur.setStream(nil)
				p.mu.Unlock()

				if oldConn != nil {
					if p.draining.Load() {
						closeVoiceConnLocally(mgr, vs.GuildID, oldConn)
						return
					}
					p.closeConnAndWaitDisconnectAck(moveCtx, vs.GuildID, oldConn, switchWait)
					p.mu.Lock()
					if curAfter, exists := p.sessions[vs.GuildID]; exists && curAfter == sess {
						curAfter.voiceToken = ""
						curAfter.needsRemoteDisconnect = false
					}
					p.mu.Unlock()
				}

				p.mu.Lock()
				cur, ok = p.sessions[vs.GuildID]
				if p.shuttingDown || p.draining.Load() || !ok || cur != sess || cur.moveGen != myGen {
					p.mu.Unlock()
					return
				}
				newConn := mgr.CreateConn(vs.GuildID)
				cur.setConn(newConn)
				p.mu.Unlock()

				oCtx, oCancel := context.WithTimeout(moveCtx, 15*time.Second)
				err := newConn.Open(oCtx, newVC, false, true)
				oCancel()
				if err != nil {
					p.logger.Error("failed to reconnect after forced VC move",
						slog.String("guild_id", vs.GuildID.String()),
						slog.String("new_vc", newVC.String()),
						slog.Any("err", err),
					)
					if p.draining.Load() {
						if sess.takeIfConn(newConn) {
							closeVoiceConnLocally(mgr, vs.GuildID, newConn)
						}
						return
					}
					if !p.leaveSessionIfGen(vs.GuildID, sess, myGen) && sess.takeIfConn(newConn) {
						nCtx, nCancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
						closeVoiceConn(nCtx, newConn)
						nCancel()
					}
					return
				}

				p.mu.Lock()
				draining := p.draining.Load()
				cur2, ok := p.sessions[vs.GuildID]
				if p.shuttingDown || draining || !ok || cur2 != sess || cur2.moveGen != myGen {
					useLocal := p.shuttingDown || draining
					p.mu.Unlock()
					if sess.takeIfConn(newConn) {
						if useLocal {
							closeVoiceConnLocally(mgr, vs.GuildID, newConn)
						} else {
							nCtx, nCancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
							closeVoiceConn(nCtx, newConn)
							nCancel()
						}
					}
					return
				}
				cur2.moving = false
				newStream := newSessionOpusProvider()
				cur2.setStream(newStream)
				cur2.notifyReady()
				p.ensureWorkerStartedLocked(cur2)
				p.mu.Unlock()

				newConn.SetOpusFrameProvider(newStream)
				p.logger.Info("followed forced VC move",
					slog.String("guild_id", vs.GuildID.String()),
					slog.String("old_vc", oldVC.String()),
					slog.String("new_vc", newVC.String()),
				)
			}()
			return
		}
		p.mu.Unlock()
		return
	}

	// Case 2: Human/other member voice state update -> check live inspector or tracked map.
	// When an inspector is attached, track fallback membership ONLY for the connected VC so
	// unrelated channels in large guilds do not allocate map entries.
	vcID := sess.voiceChannelID
	if inspector != nil {
		if members := sess.vcMembers[vcID]; members != nil {
			delete(members, vs.UserID)
			if len(members) == 0 {
				delete(sess.vcMembers, vcID)
			}
		}
		if !isBot && vs.ChannelID != nil && *vs.ChannelID == vcID {
			members := sess.vcMembers[vcID]
			if members == nil {
				members = make(map[snowflake.ID]struct{})
				sess.vcMembers[vcID] = members
			}
			members[vs.UserID] = struct{}{}
		}
	} else {
		for chID, members := range sess.vcMembers {
			delete(members, vs.UserID)
			if len(members) == 0 {
				delete(sess.vcMembers, chID)
			}
		}
		if !isBot && vs.ChannelID != nil && *vs.ChannelID != 0 {
			members := sess.vcMembers[*vs.ChannelID]
			if members == nil {
				members = make(map[snowflake.ID]struct{})
				sess.vcMembers[*vs.ChannelID] = members
			}
			members[vs.UserID] = struct{}{}
		}
	}

	remaining := len(sess.vcMembers[vcID])
	if inspector != nil {
		p.mu.Unlock()
		cnt, known := inspector.NonBotMemberCount(vs.GuildID, vcID)
		p.mu.Lock()
		cur, ok := p.sessions[vs.GuildID]
		if !ok || cur != sess || cur.voiceChannelID != vcID {
			p.mu.Unlock()
			return
		}
		if known {
			remaining = cnt
		} else {
			remaining = len(cur.vcMembers[vcID])
		}
	}
	if remaining == 0 {
		needsRemote := sess.awaitingHandoff || sess.needsRemoteDisconnect
		sess.needsRemoteDisconnect = false
		p.stopSessionLocked(vs.GuildID, sess)
		conn := sess.takeConn()
		becameEmpty := !p.shuttingDown && len(p.sessions) == 0
		seq := p.sessionSeq
		cb := p.onAllSessionsClosed
		var leftCb func(snowflake.ID)
		if !p.shuttingDown {
			leftCb = p.onSessionLeft
		}
		p.mu.Unlock()
		p.logger.Info("auto-leaving empty voice channel",
			slog.String("guild_id", vs.GuildID.String()),
			slog.String("channel_id", vcID.String()),
		)
		p.invokeSessionLeft(vs.GuildID, leftCb)
		if conn == nil && needsRemote {
			p.disconnectAwaitingHandoffAndNotify(vs.GuildID, sess.getWorkerDone(), becameEmpty, seq, cb)
			return
		}
		p.closeConnAndMaybeNotifyEmpty(vs.GuildID, conn, sess.getWorkerDone(), becameEmpty, seq, cb)
		return
	}
	p.mu.Unlock()
}

func (p *Pipeline) ensureWorkerStartedLocked(sess *guildSession) {
	sess.workerOnce.Do(func() {
		workerDone := make(chan struct{})
		sess.setWorkerDone(workerDone)
		go func() {
			defer close(workerDone)
			p.runSessionWorker(sess.ctx, sess)
		}()
	})
}

func waitWorkerDone(ctx context.Context, done <-chan struct{}) {
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// closeVoiceConn closes UDP and the voice gateway websocket before sending VOICE_STATE_UPDATE
// (channel_id=nil) via conn.Close so Discord's 1006 close cannot race disgo's reconnect loop (1006 -> 4006).
func closeVoiceConn(ctx context.Context, conn voice.Conn) {
	if conn == nil {
		return
	}
	if udp := conn.UDP(); udp != nil {
		_ = udp.Close()
	}
	if gw := conn.Gateway(); gw != nil {
		gw.Close()
	}
	conn.Close(ctx)
}

func (p *Pipeline) closeConnAndMaybeNotifyEmpty(guildID snowflake.ID, conn voice.Conn, workerDone <-chan struct{}, becameEmpty bool, expectedSeq uint64, cb func(ctx context.Context)) {
	if conn != nil {
		go func() {
			p.mu.Lock()
			switchWait := p.switchAckWait
			if switchWait <= 0 {
				switchWait = defaultSwitchAckWait
			}
			p.mu.Unlock()
			unlockGuild := p.lockGuildConn(guildID)
			cCtx, cancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
			waitWorkerDone(cCtx, workerDone)
			cancel()
			p.closeConnAndWaitDisconnectAck(context.Background(), guildID, conn, switchWait)
			unlockGuild()
			if becameEmpty && cb != nil {
				p.invokeAllSessionsClosedIfSeq(expectedSeq, cb)
			}
		}()
		return
	}
	if becameEmpty && cb != nil {
		go p.invokeAllSessionsClosedIfSeq(expectedSeq, cb)
	}
}

// Shutdown disconnects all active voice sessions gracefully in parallel without firing
// onAllSessionsClosed or onSessionLeft so callers can persist active sessions and stop
// subprocesses in strict order within the platform shutdown budget.
func (p *Pipeline) Shutdown(ctx context.Context) {
	p.mu.Lock()
	p.shuttingDown = true
	sessions := make([]*guildSession, 0, len(p.sessions))
	for gid, sess := range p.sessions {
		p.stopSessionLocked(gid, sess)
		sessions = append(sessions, sess)
	}
	p.mu.Unlock()

	var wg sync.WaitGroup
	for _, sess := range sessions {
		s := sess
		wg.Go(func() {
			cCtx, cancel := context.WithTimeout(ctx, voiceCloseTimeout)
			waitWorkerDone(cCtx, s.getWorkerDone())
			if conn := s.takeConn(); conn != nil {
				closeVoiceConn(cCtx, conn)
			}
			cancel()
		})
	}
	wg.Wait()
}

func (p *Pipeline) runSessionWorker(ctx context.Context, sess *guildSession) {
	for {
		task, ok := sess.queue.WaitOrStop(ctx, p.drainCh)
		if !ok {
			return
		}
		// Evaluate remaining queued messages once per message so all chunks share the same speed boost.
		pending := sess.queue.Len()
		task.Request.SpeedBoostMultiplier = BurstSpeedBoostMultiplier(pending)
		if err := p.playOne(ctx, sess, task); err != nil && !errors.Is(err, context.Canceled) {
			p.logger.Error("tts playback failed",
				slog.String("guild_id", sess.guildID.String()),
				slog.Any("err", err),
			)
		}
		if p.draining.Load() {
			return
		}
	}
}

type prefetchedChunk struct {
	opusBlob []byte
	cacheHit bool
	err      error
}

func (p *Pipeline) playOne(ctx context.Context, sess *guildSession, task UtteranceTask) error {
	chunks := task.Chunks
	if len(chunks) == 0 && task.Request.Text != "" {
		chunks = []string{task.Request.Text}
	}
	if len(chunks) == 0 {
		return nil
	}
	startSkipGen := sess.skipGen.Load()

	taskCtx, taskCancel := context.WithCancel(WithTelemetryGuildID(ctx, sess.guildID.String()))
	preStartCtx, preStartCancel := context.WithCancel(taskCtx)
	sess.mu.Lock()
	sess.synthCancel = taskCancel
	sess.preStartCancel = preStartCancel
	sess.mu.Unlock()
	if p.draining.Load() {
		preStartCancel()
	}

	var wg sync.WaitGroup
	defer func() {
		sess.mu.Lock()
		sess.synthCancel = nil
		sess.preStartCancel = nil
		sess.mu.Unlock()
		preStartCancel()
		taskCancel()
		wg.Wait()
	}()

	var (
		ready      <-chan prefetchedChunk
		prefetchCh chan struct{}
	)
	if len(chunks) >= 2 {
		ch := make(chan prefetchedChunk, 1)
		prefetchCh = make(chan struct{}, len(chunks))
		ready = ch
		wg.Go(func() {
			defer close(ch)
			for idx, chunkText := range chunks {
				if idx > 0 {
					select {
					case <-prefetchCh:
					case <-taskCtx.Done():
						return
					}
				}
				synthCtx := taskCtx
				if idx == 0 {
					synthCtx = preStartCtx
				}
				if synthCtx.Err() != nil || sess.skipGen.Load() != startSkipGen {
					return
				}
				chunkReq := task.Request
				chunkReq.Text = chunkText
				opusBlob, cacheHit, err := p.synth.Synthesize(synthCtx, chunkReq)
				res := prefetchedChunk{
					opusBlob: opusBlob,
					cacheHit: cacheHit,
					err:      err,
				}
				select {
				case ch <- res:
				case <-synthCtx.Done():
					return
				}
				if err != nil {
					return
				}
			}
		})
	}

	startedPlayback := false
	requeueIfDraining := func(err error) bool {
		if startedPlayback || !p.draining.Load() || ctx.Err() != nil || sess.skipGen.Load() != startSkipGen {
			return false
		}
		if err != nil && !errors.Is(err, context.Canceled) && preStartCtx.Err() == nil {
			return false
		}
		sess.queue.PushFront(task)
		return true
	}

	for idx, chunkText := range chunks {
		activeCtx := taskCtx
		if idx == 0 {
			activeCtx = preStartCtx
		}
		if activeCtx.Err() != nil {
			if requeueIfDraining(activeCtx.Err()) {
				return nil
			}
			return activeCtx.Err()
		}
		if sess.skipGen.Load() != startSkipGen {
			return nil
		}

		chunkReq := task.Request
		chunkReq.Text = chunkText

		var res prefetchedChunk
		if ready != nil {
			select {
			case <-activeCtx.Done():
				if requeueIfDraining(activeCtx.Err()) {
					return nil
				}
				return activeCtx.Err()
			case got, ok := <-ready:
				if !ok {
					if sess.skipGen.Load() != startSkipGen {
						return nil
					}
					if requeueIfDraining(activeCtx.Err()) {
						return nil
					}
					return activeCtx.Err()
				}
				res = got
			}
		} else {
			res.opusBlob, res.cacheHit, res.err = p.synth.Synthesize(activeCtx, chunkReq)
		}

		if sess.skipGen.Load() != startSkipGen {
			return nil
		}
		if res.err != nil {
			if requeueIfDraining(res.err) {
				return nil
			}
			return fmt.Errorf("synthesize: %w", res.err)
		}

		stream := p.waitForVoiceReady(activeCtx, sess)
		if stream == nil {
			if requeueIfDraining(activeCtx.Err()) {
				return nil
			}
			if activeCtx.Err() != nil {
				return activeCtx.Err()
			}
			return errors.New("speech: voice opus stream not attached")
		}

		if idx == 0 {
			// Commit point: detach preStartCancel under sess.mu before checking p.draining.
			// Once committed, ALL chunks of this message play through to completion before drain returns.
			sess.mu.Lock()
			sess.preStartCancel = nil
			sess.mu.Unlock()
			if requeueIfDraining(nil) {
				return nil
			}
			startedPlayback = true
		}

		p.logger.Debug("playing tts utterance",
			slog.String("guild_id", sess.guildID.String()),
			slog.String("provider", chunkReq.Provider),
			slog.Bool("cache_hit", res.cacheHit),
			slog.Int("bytes", len(res.opusBlob)),
		)

		prov := newUtteranceOpusProvider(res.opusBlob)
		stream.SetUtterance(prov)

		// Just-in-time prefetch for chunk idx+1: wait until ~chunkPrefetchLead before chunk idx
		// finishes playing so early /skip avoids wasting CPU on unplayed chunks while preserving
		// zero inter-chunk gaps.
		var (
			prefetchTimer *time.Timer
			prefetchOnce  sync.Once
		)
		triggerNextPrefetch := func() {
			if prefetchCh == nil || idx+1 >= len(chunks) {
				return
			}
			prefetchOnce.Do(func() {
				select {
				case prefetchCh <- struct{}{}:
				default:
				}
			})
		}
		if prefetchCh != nil && idx+1 < len(chunks) {
			estDur := time.Duration(CountLE32OpusFrames(res.opusBlob)) * voice.OpusFrameSizeMs * time.Millisecond
			if estDur <= chunkPrefetchLead {
				triggerNextPrefetch()
			} else {
				prefetchTimer = time.AfterFunc(estDur-chunkPrefetchLead, triggerNextPrefetch)
			}
		}

		pbTimeout := defaultPlaybackTimeout(res.opusBlob)
		if p.playbackTimeoutFn != nil {
			pbTimeout = p.playbackTimeoutFn(res.opusBlob)
		}
		pbTimer := time.NewTimer(pbTimeout)
		select {
		case <-taskCtx.Done():
			pbTimer.Stop()
			if prefetchTimer != nil {
				prefetchTimer.Stop()
			}
			prov.Skip()
			return taskCtx.Err()
		case <-prov.Done():
			pbTimer.Stop()
			if prefetchTimer != nil {
				prefetchTimer.Stop()
			}
			if sess.skipGen.Load() == startSkipGen {
				triggerNextPrefetch()
			}
		case <-pbTimer.C:
			if prefetchTimer != nil {
				prefetchTimer.Stop()
			}
			prov.Skip()
			prov.Close()
			return fmt.Errorf("speech: playback timed out after %s (voice/DAVE may be stalled)", pbTimeout)
		}

		if sess.skipGen.Load() != startSkipGen {
			return nil
		}

		// Allow audioSender to transmit 5x 20ms silence frames (0xF8, 0xFF, 0xFE)
		// and SpeakingFlagNone before swapping or finishing. During deploy drain on the
		// final chunk, additionally wait for SpeakingFlagNone confirmation + jitter tail.
		isFinalChunk := idx == len(chunks)-1
		if isFinalChunk && p.draining.Load() {
			if err := p.waitDrainSilenceFlush(taskCtx, sess, stream); err != nil {
				return err
			}
			continue
		}

		grace := p.silenceFn()
		if grace > 0 {
			t := time.NewTimer(grace)
			select {
			case <-taskCtx.Done():
				t.Stop()
				return taskCtx.Err()
			case <-t.C:
			}
		}
	}
	return nil
}

func (p *Pipeline) waitDrainSilenceFlush(ctx context.Context, sess *guildSession, stream *sessionOpusProvider) error {
	conn := sess.getConn()
	if conn != nil && conn.UDP() != nil && stream != nil {
		maxWait := max(p.silenceFn(), 500*time.Millisecond)
		t := time.NewTimer(maxWait)
		select {
		case <-stream.SilenceFlushed():
			t.Stop()
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	} else if grace := p.silenceFn(); grace > 0 {
		t := time.NewTimer(grace)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	if p.drainTailFn != nil {
		if tail := p.drainTailFn(); tail > 0 {
			t := time.NewTimer(tail)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
	}
	return nil
}

func (p *Pipeline) waitForVoiceReady(ctx context.Context, sess *guildSession) *sessionOpusProvider {
	checkState := func() (stream *sessionOpusProvider, ready bool, waitMore bool, davePending bool) {
		// Snapshot moving/awaitingHandoff, stream, and conn atomically under p.mu.RLock (lock order: p.mu -> sess.mu)
		// so a concurrent forced move or 4006 recovery cannot interleave moving=true + setStream(nil) in between.
		p.mu.RLock()
		transitioning := sess.moving || sess.awaitingHandoff
		st := sess.getStream()
		conn := sess.getConn()
		p.mu.RUnlock()
		if transitioning {
			return nil, false, true, false
		}
		if st == nil {
			return nil, false, false, false
		}
		if conn != nil && conn.UDP() != nil && !isVoiceConnReady(conn) {
			return nil, false, true, true
		}
		return st, true, false, false
	}

	if st, ok, _, _ := checkState(); ok {
		return st
	}
	maxWait := p.voiceReadyWait
	if maxWait <= 0 {
		maxWait = defaultVoiceReadyWait
	}
	deadline := time.Now().Add(maxWait)
	daveBackoff := 15 * time.Millisecond
	const maxDaveBackoff = 50 * time.Millisecond

	for {
		// Subscribe BEFORE checking state so a concurrent notifyReady() cannot be missed.
		waitCh := sess.readyWaitCh()
		st, ok, waitMore, davePending := checkState()
		if ok {
			return st
		}
		if !waitMore {
			return nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}

		if !davePending {
			// Waiting for moving/awaitingHandoff to finish: block purely on channel notify (0 polling).
			timer := time.NewTimer(remaining)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-waitCh:
				timer.Stop()
				daveBackoff = 15 * time.Millisecond
			case <-timer.C:
				st, ok, _, _ := checkState()
				if ok {
					return st
				}
				return nil
			}
			continue
		}

		// Waiting for DAVE handshake completion: backoff 15ms -> 30ms -> 50ms to reduce CGO calls.
		sleepDur := min(daveBackoff, remaining)
		timer := time.NewTimer(sleepDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-waitCh:
			timer.Stop()
		case <-timer.C:
			if daveBackoff < maxDaveBackoff {
				daveBackoff = min(daveBackoff*2, maxDaveBackoff)
			}
		}
	}
	if st, ok, _, _ := checkState(); ok {
		return st
	}
	return nil
}
