package speech

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

type detachedSession struct {
	guildID     snowflake.ID
	conn        voice.Conn
	workerDone  <-chan struct{}
	needsRemote bool
	becameEmpty bool
	seq         uint64
	emptyCb     func(context.Context)
	leftCb      func(snowflake.ID)
}

// detachSessionLocked removes and stops sess under p.mu, capturing callback/teardown metadata
// so callers can invoke callbacks and close connections safely after unlocking p.mu.
func (p *Pipeline) detachSessionLocked(guildID snowflake.ID, sess *guildSession, takeConn, clearRemoteFlag bool) detachedSession {
	needsRemote := sess.awaitingHandoff || sess.needsRemoteDisconnect
	if clearRemoteFlag {
		sess.needsRemoteDisconnect = false
	}
	p.stopSessionLocked(guildID, sess)
	var conn voice.Conn
	if takeConn {
		conn = sess.takeConn()
	}
	var leftCb func(snowflake.ID)
	if !p.shuttingDown {
		leftCb = p.onSessionLeft
	}
	return detachedSession{
		guildID:     guildID,
		conn:        conn,
		workerDone:  sess.getWorkerDone(),
		needsRemote: needsRemote,
		becameEmpty: !p.shuttingDown && len(p.sessions) == 0,
		seq:         p.sessionSeq,
		emptyCb:     p.onAllSessionsClosed,
		leftCb:      leftCb,
	}
}

func (p *Pipeline) finishDetach(d detachedSession, disconnectRemoteIfNil bool) {
	p.invokeSessionLeft(d.guildID, d.leftCb)
	if disconnectRemoteIfNil && d.conn == nil && d.needsRemote {
		p.disconnectAwaitingHandoffAndNotify(d.guildID, d.workerDone, d.becameEmpty, d.seq, d.emptyCb)
		return
	}
	p.closeConnAndMaybeNotifyEmpty(d.guildID, d.conn, d.workerDone, d.becameEmpty, d.seq, d.emptyCb)
}

func (p *Pipeline) finishDetachLocal(d detachedSession) {
	p.invokeSessionLeft(d.guildID, d.leftCb)
	if d.becameEmpty && d.emptyCb != nil {
		go p.invokeAllSessionsClosedIfSeq(d.seq, d.emptyCb)
	}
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
				p.publishMonitoredSnapshotLocked()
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
	p.publishMonitoredSnapshotLocked()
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

// Leave disconnects the bot from guildID's VC and clears queued utterances asynchronously.
func (p *Pipeline) Leave(_ context.Context, guildID snowflake.ID) bool {
	p.mu.Lock()
	sess, ok := p.sessions[guildID]
	if !ok {
		p.mu.Unlock()
		return false
	}
	d := p.detachSessionLocked(guildID, sess, true, true)
	p.mu.Unlock()

	p.finishDetach(d, true)
	return true
}

func (p *Pipeline) leaveSession(guildID snowflake.ID, target *guildSession) bool {
	p.mu.Lock()
	cur, ok := p.sessions[guildID]
	if !ok || cur != target {
		p.mu.Unlock()
		return false
	}
	d := p.detachSessionLocked(guildID, cur, true, false)
	p.mu.Unlock()

	p.finishDetach(d, false)
	return true
}

func (p *Pipeline) leaveSessionIfGen(guildID snowflake.ID, target *guildSession, gen uint64) bool {
	p.mu.Lock()
	cur, ok := p.sessions[guildID]
	if !ok || cur != target || cur.moveGen != gen {
		p.mu.Unlock()
		return false
	}
	d := p.detachSessionLocked(guildID, cur, true, false)
	p.mu.Unlock()

	p.finishDetach(d, false)
	return true
}

func (p *Pipeline) stopSessionLocked(guildID snowflake.ID, sess *guildSession) {
	delete(p.sessions, guildID)
	p.publishMonitoredSnapshotLocked()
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
