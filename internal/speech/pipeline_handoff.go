package speech

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/gorilla/websocket"
)

func (p *Pipeline) registerHandoffProbe(conn voice.Conn) chan error {
	ch := make(chan error, 1)
	p.handoffProbeMu.Lock()
	if p.handoffProbes == nil {
		p.handoffProbes = make(map[voice.Conn]chan error)
	}
	p.handoffProbes[conn] = ch
	p.handoffProbeMu.Unlock()
	return ch
}

func (p *Pipeline) unregisterHandoffProbe(conn voice.Conn) {
	p.handoffProbeMu.Lock()
	delete(p.handoffProbes, conn)
	p.handoffProbeMu.Unlock()
}

func (p *Pipeline) notifyHandoffProbe(conn voice.Conn, err error) bool {
	p.handoffProbeMu.Lock()
	ch, ok := p.handoffProbes[conn]
	p.handoffProbeMu.Unlock()
	if !ok {
		return false
	}
	select {
	case ch <- err:
	default:
	}
	return true
}

// closeVoiceConnLocally tears down local Voice WS (with non-1000/1001 handoff close code),
// UDP, and DAVE resources WITHOUT calling conn.Close (so Discord NEVER receives Opcode 4 channel_id=null).
// Gateway is closed BEFORE UDP so a concurrent OpcodeReady cannot re-open a UDP socket after Close.
func closeVoiceConnLocally(mgr VoiceManager, guildID snowflake.ID, conn voice.Conn) {
	if conn == nil {
		return
	}
	if gw := conn.Gateway(); gw != nil {
		gw.CloseWithCode(HandoffCloseCode, "deploy handoff")
	}
	if udp := conn.UDP(); udp != nil {
		_ = udp.Close()
		if dave := conn.DAVE(); dave != nil {
			_ = dave.Close()
		}
	}
	if rem, ok := mgr.(voiceConnRemover); ok && rem != nil {
		rem.RemoveConn(guildID)
	}
}

// disconnectAwaitingHandoffAndNotify sends Opcode 4 (channel_id=nil) when a restored handoff
// session is left or becomes empty while conn == nil, so the bot is never stranded alone in a VC on Discord.
func (p *Pipeline) disconnectAwaitingHandoffAndNotify(guildID snowflake.ID, workerDone <-chan struct{}, becameEmpty bool, expectedSeq uint64, cb func(ctx context.Context)) {
	go func() {
		unlockGuild := p.lockGuildConn(guildID)
		cCtx, cancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
		waitWorkerDone(cCtx, workerDone)
		cancel()
		if !p.draining.Load() && !p.isShuttingDown() {
			if mgr, _ := p.getVoiceManager(); mgr != nil {
				conn := mgr.GetConn(guildID)
				if conn == nil {
					conn = mgr.CreateConn(guildID)
				}
				closeVoiceConnTimeout(conn)
			}
		}
		unlockGuild()
		if becameEmpty && cb != nil {
			p.invokeAllSessionsClosedIfSeq(expectedSeq, cb)
		}
	}()
}

// DiscardHandoffSession drops a restored handoff session locally without sending Opcode 4
// (used after INVALID_SESSION fallback when Discord already invalidated the old voice state
// and the VC is now empty or unavailable).
func (p *Pipeline) DiscardHandoffSession(guildID snowflake.ID) bool {
	p.mu.Lock()
	sess, ok := p.sessions[guildID]
	if !ok {
		p.mu.Unlock()
		return false
	}
	d := p.detachSessionLocked(guildID, sess, false, true)
	p.mu.Unlock()
	p.finishDetachLocal(d)
	return true
}

// BeginDrain transitions the pipeline into deploy-drain mode:
//   - Session workers stop popping new utterances from queues.
//   - Any utterance currently synthesizing chunk 0 (before frame 0 has started playing) is cancelled
//     via sess.preStartCancel (zero per-utterance goroutine overhead) and returned to the front of
//     its guild queue so the replacement container speaks it.
//   - Any utterance that has ALREADY begun transmitting audio frames plays all remaining chunks
//     plus trailing silence frames and Speaking(false) to completion.
//   - Incoming EnqueueText calls continue appending to queues until Gateway closes.
func (p *Pipeline) BeginDrain() {
	p.draining.Store(true)
	p.drainOnce.Do(func() {
		close(p.drainCh)
	})

	p.mu.RLock()
	cancels := make([]context.CancelFunc, 0, len(p.sessions))
	for _, sess := range p.sessions {
		sess.mu.Lock()
		if sess.preStartCancel != nil {
			cancels = append(cancels, sess.preStartCancel)
		}
		sess.mu.Unlock()
	}
	p.mu.RUnlock()

	for _, fn := range cancels {
		fn()
	}
}

// WaitDrain blocks until every active session worker finishes its already-started utterance
// (returning immediately when idle) or ctx expires.
func (p *Pipeline) WaitDrain(ctx context.Context) error {
	p.BeginDrain()

	p.mu.RLock()
	dones := make([]<-chan struct{}, 0, len(p.sessions))
	for _, sess := range p.sessions {
		if done := sess.getWorkerDone(); done != nil {
			dones = append(dones, done)
		}
	}
	p.mu.RUnlock()

	for _, done := range dones {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// SnapshotForHandoff captures active guild VC coordinates, voice gateway credentials,
// VC member IDs, and all remaining queued utterances for persistence in handoff.json.
func (p *Pipeline) SnapshotForHandoff() []HandoffSessionState {
	p.mu.RLock()
	defer p.mu.RUnlock()

	out := make([]HandoffSessionState, 0, len(p.sessions))
	for _, sess := range p.sessions {
		members := make([]snowflake.ID, 0, len(sess.vcMembers[sess.voiceChannelID]))
		for uid := range sess.vcMembers[sess.voiceChannelID] {
			members = append(members, uid)
		}
		var pending []UtteranceTask
		if sess.queue != nil {
			pending = sess.queue.Snapshot()
		}
		out = append(out, HandoffSessionState{
			GuildID:           sess.guildID,
			VoiceChannelID:    sess.voiceChannelID,
			TextChannelID:     sess.textChannelID,
			AutoReadVCChat:    sess.autoReadVCChat,
			SelfMute:          sess.selfMute,
			SelfDeaf:          sess.selfDeaf,
			VoiceSessionID:    sess.voiceSessionID,
			VoiceEndpoint:     sess.voiceEndpoint,
			VoiceToken:        sess.voiceToken,
			VCMemberIDs:       members,
			PendingUtterances: pending,
			JoinedAt:          sess.joinedAt,
		})
	}
	return out
}

// ShutdownForHandoff tears down all local voice pipelines and sockets without sending
// Opcode 4 (channel_id=null) so Discord keeps the bot in every VC across a deploy RESUME.
func (p *Pipeline) ShutdownForHandoff(ctx context.Context) {
	p.shutdownAll(ctx, true)
}

// RestoreHandoffSessions restores persisted VC sessions and pending utterance queues before
// OpenGateway begins. For any session with pending utterances, its synthesis worker starts
// immediately so Lane B pre-synthesizes chunk 0 in parallel while Lane A completes Gateway
// RESUME and Voice/DAVE handshakes.
func (p *Pipeline) RestoreHandoffSessions(specs []HandoffSessionState) int {
	if len(specs) == 0 {
		return 0
	}

	var joinedGuilds []snowflake.ID
	var joinedCb func(snowflake.ID)

	p.mu.Lock()
	if p.shuttingDown {
		p.mu.Unlock()
		return 0
	}
	joinedCb = p.onSessionJoined
	for _, spec := range specs {
		if spec.GuildID == 0 || spec.VoiceChannelID == 0 || spec.TextChannelID == 0 {
			continue
		}
		if _, exists := p.sessions[spec.GuildID]; exists {
			continue
		}
		joinedAt := spec.JoinedAt
		if joinedAt.IsZero() {
			joinedAt = time.Now().UTC()
		}
		sCtx, cancel := context.WithCancel(context.Background())
		q := NewGuildQueue(MaxGuildQueueSize)
		q.Seed(spec.PendingUtterances)
		sess := &guildSession{
			guildID:        spec.GuildID,
			voiceChannelID: spec.VoiceChannelID,
			textChannelID:  spec.TextChannelID,
			joinedAt:       joinedAt,
			autoReadVCChat: spec.AutoReadVCChat,
			selfMute:       spec.SelfMute,
			selfDeaf:       spec.SelfDeaf,
			phase:          connPhaseAwaitingHandoff,
			moveGen:        1,
			queue:          q,
			ctx:            sCtx,
			cancel:         cancel,
			vcMembers:      make(map[snowflake.ID]map[snowflake.ID]struct{}),
			voiceSessionID: spec.VoiceSessionID,
			voiceEndpoint:  spec.VoiceEndpoint,
			voiceToken:     spec.VoiceToken,
		}
		if len(spec.VCMemberIDs) > 0 {
			m := make(map[snowflake.ID]struct{}, len(spec.VCMemberIDs))
			for _, uid := range spec.VCMemberIDs {
				if uid != 0 {
					m[uid] = struct{}{}
				}
			}
			sess.vcMembers[spec.VoiceChannelID] = m
		}
		p.sessions[spec.GuildID] = sess
		p.sessionSeq++
		joinedGuilds = append(joinedGuilds, spec.GuildID)
		if q.Len() > 0 {
			p.ensureWorkerStartedLocked(sess)
		}
	}
	if len(joinedGuilds) > 0 {
		p.publishMonitoredSnapshotLocked()
	}
	p.mu.Unlock()

	for _, gid := range joinedGuilds {
		p.invokeGuildCallback(gid, joinedCb)
	}
	return len(joinedGuilds)
}

func derivedTimeoutCtx(sCtx, callerCtx context.Context, timeout time.Duration) (context.Context, func()) {
	tCtx, tCancel := context.WithTimeout(sCtx, timeout)
	if callerCtx != nil && callerCtx.Done() != nil {
		stop := context.AfterFunc(callerCtx, tCancel)
		return tCtx, func() {
			stop()
			tCancel()
		}
	}
	return tCtx, tCancel
}

func isInvalidVoiceSessionClose(err error) bool {
	var closeErr *websocket.CloseError
	if !errors.As(err, &closeErr) {
		return false
	}
	switch closeErr.Code {
	case voice.GatewayCloseEventCodeAuthenticationFailed.Code,
		voice.GatewayCloseEventCodeSessionNoLongerValid.Code,
		voice.GatewayCloseEventCodeDisconnected.Code:
		return true
	default:
		return false
	}
}

func (p *Pipeline) attachHandoffConn(mgr VoiceManager, guildID, vcID snowflake.ID, sess *guildSession, myGen uint64, conn voice.Conn, mode string, stalePolicy staleClosePolicy) bool {
	if !p.attachOpenedConn(mgr, guildID, sess, myGen, conn, stalePolicy) {
		return false
	}
	p.logger.Info("attached handoff voice session",
		slog.String("guild_id", guildID.String()),
		slog.String("channel_id", vcID.String()),
		slog.String("mode", mode),
	)
	return true
}

// finishCancelledHandoffConn closes conn locally during drain or sends Opcode 4 Leave
// when the session was cancelled externally and nobody else claimed remote disconnect ownership.
func (p *Pipeline) finishCancelledHandoffConn(mgr VoiceManager, guildID snowflake.ID, sess *guildSession, conn voice.Conn) {
	if p.draining.Load() || p.isShuttingDown() {
		if conn != nil && sess.takeIfConn(conn) {
			closeVoiceConnLocally(mgr, guildID, conn)
		}
		return
	}
	ownedConn := conn != nil && sess.takeIfConn(conn)
	p.mu.Lock()
	shouldDisconnect := sess.claimRemoteDisconnect()
	p.mu.Unlock()

	if ownedConn {
		closeVoiceConnTimeout(conn)
		return
	}
	if shouldDisconnect && mgr != nil {
		c := mgr.GetConn(guildID)
		if c == nil {
			c = mgr.CreateConn(guildID)
		}
		closeVoiceConnTimeout(c)
	}
}

func (p *Pipeline) createConnIfSessionGen(mgr VoiceManager, guildID snowflake.ID, sess *guildSession, myGen uint64) (voice.Conn, bool) {
	p.mu.Lock()
	cur, ok := p.isSessionGenActiveLocked(guildID, sess, myGen)
	if !ok {
		p.mu.Unlock()
		return nil, false
	}
	conn := mgr.CreateConn(guildID)
	cur.setConn(conn)
	p.mu.Unlock()
	return conn, true
}

type handoffReattachParams struct {
	mgr           VoiceManager
	botID         snowflake.ID
	guildID       snowflake.ID
	vcID          snowflake.ID
	sess          *guildSession
	myGen         uint64
	selfMute      bool
	selfDeaf      bool
	vSessionID    string
	vEndpoint     string
	vToken        string
	directTimeout time.Duration
	sameChTimeout time.Duration
	switchWait    time.Duration
}

// ReattachHandoffVoice re-establishes Voice WS, UDP, and DAVE after a successful Gateway RESUME
// without causing a VC leave/join sound:
//  1. Direct Voice WS re-attach using persisted/updated (voice_session_id, voice_endpoint, voice_token).
//  2. Fallback A: same-channel Opcode 4 conn.Open (skipped when Discord explicitly closed with 4004/4006/4014).
//  3. Fallback B: clean leave -> wait disconnect ACK -> fresh conn.Open.
//
// It returns seamless=true when re-attach succeeded without leaving VC (Attempt 1, Attempt 2, or
// intentional cleanup of an empty/stage VC), and seamless=false when Attempt 3 (leave+rejoin) or
// an error occurred.
func (p *Pipeline) ReattachHandoffVoice(ctx context.Context, guildID snowflake.ID) (bool, error) {
	mgr, botID := p.getVoiceManager()
	if mgr == nil {
		return false, errors.New("speech: voice manager not ready")
	}

	unlockGuild := p.lockGuildConn(guildID)

	p.mu.Lock()
	sess, ok := p.sessions[guildID]
	if p.shuttingDown || p.draining.Load() || !ok || sess.phase != connPhaseAwaitingHandoff {
		p.mu.Unlock()
		unlockGuild()
		return true, nil
	}
	vcID := sess.voiceChannelID
	p.mu.Unlock()

	// Guard against stage channels or VCs that emptied during the deploy window.
	if detached, removed, aborted := p.abortIfEmptyOrStageHandoffVC(mgr, guildID, sess, vcID); aborted {
		unlockGuild()
		if removed {
			p.finishDetachLocal(detached)
		}
		return true, nil
	}
	defer unlockGuild()

	hp, ok := p.beginHandoffReattach(mgr, botID, guildID)
	if !ok {
		return true, nil
	}

	// Attempt 1: Direct Voice WS re-attach using persisted/updated voice server credentials.
	done, seamless, skipSameChannel := p.tryDirectVoiceReattach(ctx, hp)
	if done {
		return seamless, nil
	}

	// Attempt 2: Same-channel Opcode 4 without leaving VC first.
	if !skipSameChannel {
		if done, seamless := p.trySameChannelOp4Reattach(ctx, hp); done {
			return seamless, nil
		}
	}

	// Attempt 3: Clean fresh join (guaranteed recovery if Discord invalidated the old voice token).
	return p.tryCleanRejoinFallback(ctx, hp)
}

func (p *Pipeline) abortIfEmptyOrStageHandoffVC(mgr VoiceManager, guildID snowflake.ID, sess *guildSession, vcID snowflake.ID) (detachedSession, bool, bool) {
	ins := p.getInspector()
	if ins == nil {
		return detachedSession{}, false, false
	}
	isStage := ins.IsStageChannel(vcID)
	cnt, known := ins.NonBotMemberCount(guildID, vcID)
	if !isStage && (!known || cnt > 0) {
		return detachedSession{}, false, false
	}

	p.logger.Info("leaving empty or stage VC after RESUME handoff",
		slog.String("guild_id", guildID.String()),
		slog.String("channel_id", vcID.String()),
		slog.Bool("stage", isStage),
	)
	p.mu.Lock()
	cur, exists := p.sessions[guildID]
	var detached detachedSession
	removed := !p.shuttingDown && !p.draining.Load() && exists && cur == sess && cur.phase == connPhaseAwaitingHandoff
	if removed {
		detached = p.detachSessionLocked(guildID, cur, false, true)
	}
	p.mu.Unlock()
	if removed && !p.draining.Load() {
		closeVoiceConnTimeout(mgr.CreateConn(guildID))
	}
	return detached, removed, true
}

func (p *Pipeline) beginHandoffReattach(mgr VoiceManager, botID, guildID snowflake.ID) (handoffReattachParams, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	sess, ok := p.sessions[guildID]
	if p.shuttingDown || p.draining.Load() || !ok || sess.phase != connPhaseAwaitingHandoff {
		return handoffReattachParams{}, false
	}
	sess.phase = connPhaseReattaching
	sess.moveGen++
	directTimeout := p.directAttachTimeout
	if directTimeout <= 0 {
		directTimeout = defaultDirectAttachTimeout
	}
	sameChTimeout := p.sameChannelOpenTimeout
	if sameChTimeout <= 0 {
		sameChTimeout = defaultSameChannelOpenTimeout
	}
	return handoffReattachParams{
		mgr:           mgr,
		botID:         botID,
		guildID:       guildID,
		vcID:          sess.voiceChannelID,
		sess:          sess,
		myGen:         sess.moveGen,
		selfMute:      sess.selfMute,
		selfDeaf:      sess.selfDeaf,
		vSessionID:    sess.voiceSessionID,
		vEndpoint:     sess.voiceEndpoint,
		vToken:        sess.voiceToken,
		directTimeout: directTimeout,
		sameChTimeout: sameChTimeout,
		switchWait:    p.effectiveSwitchAckWaitLocked(),
	}, true
}

func (p *Pipeline) tryDirectVoiceReattach(ctx context.Context, hp handoffReattachParams) (done bool, seamless bool, skipSameChannel bool) {
	if hp.vSessionID == "" || hp.vEndpoint == "" || hp.vToken == "" || hp.botID == 0 {
		return false, false, false
	}
	conn, ok := p.createConnIfSessionGen(hp.mgr, hp.guildID, hp.sess, hp.myGen)
	if !ok {
		p.finishCancelledHandoffConn(hp.mgr, hp.guildID, hp.sess, nil)
		return true, true, false
	}
	probeCh := p.registerHandoffProbe(conn)

	ep := hp.vEndpoint
	chID := hp.vcID
	conn.HandleVoiceStateUpdate(gateway.EventVoiceStateUpdate{
		VoiceState: discord.VoiceState{
			GuildID:   hp.guildID,
			ChannelID: &chID,
			UserID:    hp.botID,
			SessionID: hp.vSessionID,
			SelfMute:  hp.selfMute,
			SelfDeaf:  hp.selfDeaf,
		},
	})
	conn.HandleVoiceServerUpdate(gateway.EventVoiceServerUpdate{
		GuildID:  hp.guildID,
		Endpoint: &ep,
		Token:    hp.vToken,
	})

	dCtx, dCancel := derivedTimeoutCtx(hp.sess.ctx, ctx, hp.directTimeout)
	var directErr error
	select {
	case directErr = <-probeCh:
	case <-dCtx.Done():
		directErr = dCtx.Err()
	}
	dCancel()
	p.unregisterHandoffProbe(conn)

	if directErr == nil {
		attached := p.attachHandoffConn(hp.mgr, hp.guildID, hp.vcID, hp.sess, hp.myGen, conn, "direct_voice_reattach", staleCloseLocalWhileSessionAlive)
		return true, attached, false
	}
	if hp.sess.ctx.Err() != nil {
		p.finishCancelledHandoffConn(hp.mgr, hp.guildID, hp.sess, conn)
		return true, true, false
	}
	skipSameChannel = isInvalidVoiceSessionClose(directErr)
	p.logger.Warn("direct handoff voice reattach failed; falling back",
		slog.String("guild_id", hp.guildID.String()),
		slog.String("channel_id", hp.vcID.String()),
		slog.Bool("skip_same_channel", skipSameChannel),
		slog.Any("err", directErr),
	)
	if hp.sess.takeIfConn(conn) {
		if skipSameChannel && !p.draining.Load() {
			p.disconnectAndClearToken(hp.sess.ctx, hp.guildID, hp.sess, conn, hp.switchWait)
			if rem, ok := hp.mgr.(voiceConnRemover); ok && rem != nil {
				rem.RemoveConn(hp.guildID)
			}
		} else {
			closeVoiceConnLocally(hp.mgr, hp.guildID, conn)
		}
	}
	return false, false, skipSameChannel
}

func (p *Pipeline) trySameChannelOp4Reattach(ctx context.Context, hp handoffReattachParams) (done bool, seamless bool) {
	if hp.sess.ctx.Err() != nil || p.draining.Load() || (ctx != nil && ctx.Err() != nil) {
		return false, false
	}
	conn, ok := p.createConnIfSessionGen(hp.mgr, hp.guildID, hp.sess, hp.myGen)
	if !ok {
		p.finishCancelledHandoffConn(hp.mgr, hp.guildID, hp.sess, nil)
		return true, true
	}
	oCtx, oCancel := derivedTimeoutCtx(hp.sess.ctx, ctx, hp.sameChTimeout)
	err := conn.Open(oCtx, hp.vcID, hp.selfMute, hp.selfDeaf)
	oCancel()
	if err == nil {
		attached := p.attachHandoffConn(hp.mgr, hp.guildID, hp.vcID, hp.sess, hp.myGen, conn, "same_channel_op4", staleCloseLocalWhileSessionAlive)
		return true, attached
	}
	if hp.sess.ctx.Err() != nil {
		p.finishCancelledHandoffConn(hp.mgr, hp.guildID, hp.sess, conn)
		return true, true
	}
	p.logger.Warn("same-channel Opcode 4 reattach failed; falling back to clean leave+rejoin",
		slog.String("guild_id", hp.guildID.String()),
		slog.String("channel_id", hp.vcID.String()),
		slog.Any("err", err),
	)
	if hp.sess.takeIfConn(conn) {
		if p.draining.Load() {
			closeVoiceConnLocally(hp.mgr, hp.guildID, conn)
		} else {
			p.disconnectAndClearToken(hp.sess.ctx, hp.guildID, hp.sess, conn, hp.switchWait)
			if rem, ok := hp.mgr.(voiceConnRemover); ok && rem != nil {
				rem.RemoveConn(hp.guildID)
			}
		}
	}
	return false, false
}

func (p *Pipeline) tryCleanRejoinFallback(ctx context.Context, hp handoffReattachParams) (bool, error) {
	if hp.sess.ctx.Err() != nil {
		p.finishCancelledHandoffConn(hp.mgr, hp.guildID, hp.sess, nil)
		return true, nil
	}
	if p.draining.Load() {
		return false, nil
	}
	if ctx != nil && ctx.Err() != nil {
		// Clean up orphaned session (and send Opcode 4 if still remotely connected) on caller cancellation.
		p.leaveSession(hp.guildID, hp.sess, hp.myGen)
		p.finishCancelledHandoffConn(hp.mgr, hp.guildID, hp.sess, nil)
		return false, ctx.Err()
	}
	conn, ok := p.createConnIfSessionGen(hp.mgr, hp.guildID, hp.sess, hp.myGen)
	if !ok {
		p.finishCancelledHandoffConn(hp.mgr, hp.guildID, hp.sess, nil)
		return true, nil
	}
	oCtx, oCancel := derivedTimeoutCtx(hp.sess.ctx, ctx, 15*time.Second)
	err := conn.Open(oCtx, hp.vcID, hp.selfMute, hp.selfDeaf)
	oCancel()
	if err != nil {
		if hp.sess.ctx.Err() != nil {
			p.finishCancelledHandoffConn(hp.mgr, hp.guildID, hp.sess, conn)
			return true, nil
		}
		p.logger.Error("handoff voice reattach failed after all fallbacks",
			slog.String("guild_id", hp.guildID.String()),
			slog.String("channel_id", hp.vcID.String()),
			slog.Any("err", err),
		)
		p.cleanupFailedOpenConn(hp.mgr, hp.guildID, hp.sess, hp.myGen, conn)
		return false, err
	}
	attached := p.attachHandoffConn(hp.mgr, hp.guildID, hp.vcID, hp.sess, hp.myGen, conn, "clean_rejoin_fallback", staleCloseRemoteIfRemoved)
	if !attached && ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	return false, nil
}

// ReconnectFallbackHandoffVoice opens a fresh voice connection on an existing restored handoff
// session after INVALID_SESSION forced a fresh IDENTIFY, preserving all queued PendingUtterances.
func (p *Pipeline) ReconnectFallbackHandoffVoice(ctx context.Context, guildID snowflake.ID, liveMembers map[snowflake.ID]struct{}) error {
	mgr, _ := p.getVoiceManager()
	if mgr == nil {
		return errors.New("speech: voice manager not ready")
	}

	unlockGuild := p.lockGuildConn(guildID)
	defer unlockGuild()

	p.mu.Lock()
	sess, ok := p.sessions[guildID]
	if p.shuttingDown || p.draining.Load() || !ok || sess.phase != connPhaseAwaitingHandoff {
		p.mu.Unlock()
		return nil
	}
	sess.phase = connPhaseConnecting
	sess.moveGen++
	myGen := sess.moveGen
	vcID := sess.voiceChannelID
	selfMute := sess.selfMute
	selfDeaf := sess.selfDeaf
	sCtx := sess.ctx
	if len(liveMembers) > 0 {
		sess.vcMembers[vcID] = maps.Clone(liveMembers)
	}
	conn := mgr.CreateConn(guildID)
	sess.setConn(conn)
	p.mu.Unlock()

	oCtx, oCancel := derivedTimeoutCtx(sCtx, ctx, 15*time.Second)
	err := conn.Open(oCtx, vcID, selfMute, selfDeaf)
	oCancel()
	if err != nil {
		p.logger.Error("handoff fallback voice reconnect failed",
			slog.String("guild_id", guildID.String()),
			slog.String("channel_id", vcID.String()),
			slog.Any("err", err),
		)
		p.cleanupFailedOpenConn(mgr, guildID, sess, myGen, conn)
		return err
	}

	p.attachHandoffConn(mgr, guildID, vcID, sess, myGen, conn, "invalid_session_fallback", staleCloseRemoteIfRemoved)
	return nil
}
