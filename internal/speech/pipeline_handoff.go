package speech

import (
	"context"
	"errors"
	"log/slog"
	"sync"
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
				if conn != nil {
					dCtx, dCancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
					closeVoiceConn(dCtx, conn)
					dCancel()
				}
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
	var becameEmpty bool
	var seq uint64
	var cb func(context.Context)
	var leftCb func(snowflake.ID)
	if ok {
		sess.needsRemoteDisconnect = false
		p.stopSessionLocked(guildID, sess)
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
	if becameEmpty && cb != nil {
		go p.invokeAllSessionsClosedIfSeq(seq, cb)
	}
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
	p.BeginDrain()
	mgr, _ := p.getVoiceManager()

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
			cancel()
			if conn := s.takeConn(); conn != nil {
				closeVoiceConnLocally(mgr, s.guildID, conn)
			}
		})
	}
	wg.Wait()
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
			guildID:               spec.GuildID,
			voiceChannelID:        spec.VoiceChannelID,
			textChannelID:         spec.TextChannelID,
			joinedAt:              joinedAt,
			autoReadVCChat:        spec.AutoReadVCChat,
			selfMute:              spec.SelfMute,
			selfDeaf:              spec.SelfDeaf,
			moving:                true,
			awaitingHandoff:       true,
			needsRemoteDisconnect: true,
			moveGen:               1,
			queue:                 q,
			ctx:                   sCtx,
			cancel:                cancel,
			vcMembers:             make(map[snowflake.ID]map[snowflake.ID]struct{}),
			voiceSessionID:        spec.VoiceSessionID,
			voiceEndpoint:         spec.VoiceEndpoint,
			voiceToken:            spec.VoiceToken,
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
	p.mu.Unlock()

	for _, gid := range joinedGuilds {
		p.invokeSessionJoined(gid, joinedCb)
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

func (p *Pipeline) attachHandoffStream(mgr VoiceManager, guildID, vcID snowflake.ID, sess *guildSession, myGen uint64, conn voice.Conn, mode string, localOnStale bool) bool {
	p.mu.Lock()
	draining := p.draining.Load()
	cur, exists := p.sessions[guildID]
	if p.shuttingDown || draining || !exists || cur != sess || cur.moveGen != myGen {
		// If the session was explicitly left/removed (not draining/shuttingDown) and we still hold conn,
		// send Opcode 4 Leave rather than only closing locally.
		useLocal := p.shuttingDown || draining || (localOnStale && exists && cur == sess)
		if !useLocal {
			sess.needsRemoteDisconnect = false
		}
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
		return false
	}
	cur.moving = false
	cur.needsRemoteDisconnect = false
	stream := newSessionOpusProvider()
	cur.setStream(stream)
	cur.notifyReady()
	p.ensureWorkerStartedLocked(cur)
	p.mu.Unlock()

	conn.SetOpusFrameProvider(stream)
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
	shouldDisconnect := sess.needsRemoteDisconnect
	sess.needsRemoteDisconnect = false
	p.mu.Unlock()

	if ownedConn {
		cCtx, cCancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
		closeVoiceConn(cCtx, conn)
		cCancel()
		return
	}
	if shouldDisconnect && mgr != nil {
		c := mgr.GetConn(guildID)
		if c == nil {
			c = mgr.CreateConn(guildID)
		}
		if c != nil {
			cCtx, cCancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
			closeVoiceConn(cCtx, c)
			cCancel()
		}
	}
}

func (p *Pipeline) createConnIfSessionGen(mgr VoiceManager, guildID snowflake.ID, sess *guildSession, myGen uint64) (voice.Conn, bool) {
	p.mu.Lock()
	cur, exists := p.sessions[guildID]
	if p.shuttingDown || p.draining.Load() || !exists || cur != sess || cur.moveGen != myGen {
		p.mu.Unlock()
		return nil, false
	}
	conn := mgr.CreateConn(guildID)
	cur.setConn(conn)
	p.mu.Unlock()
	return conn, true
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
	if p.shuttingDown || p.draining.Load() || !ok || !sess.awaitingHandoff {
		p.mu.Unlock()
		unlockGuild()
		return true, nil
	}
	vcID := sess.voiceChannelID
	p.mu.Unlock()

	// Guard against stage channels or VCs that emptied during the deploy window.
	if ins := p.getInspector(); ins != nil {
		isStage := ins.IsStageChannel(vcID)
		cnt, known := ins.NonBotMemberCount(guildID, vcID)
		if isStage || (known && cnt == 0) {
			p.logger.Info("leaving empty or stage VC after RESUME handoff",
				slog.String("guild_id", guildID.String()),
				slog.String("channel_id", vcID.String()),
				slog.Bool("stage", isStage),
			)
			p.mu.Lock()
			cur, exists := p.sessions[guildID]
			var becameEmpty bool
			var seq uint64
			var cb func(context.Context)
			var leftCb func(snowflake.ID)
			removed := !p.shuttingDown && !p.draining.Load() && exists && cur == sess && cur.awaitingHandoff
			if removed {
				cur.needsRemoteDisconnect = false
				p.stopSessionLocked(guildID, cur)
				becameEmpty = !p.shuttingDown && len(p.sessions) == 0
				seq = p.sessionSeq
				cb = p.onAllSessionsClosed
				if !p.shuttingDown {
					leftCb = p.onSessionLeft
				}
			}
			p.mu.Unlock()
			if removed && !p.draining.Load() {
				if conn := mgr.CreateConn(guildID); conn != nil {
					dCtx, dCancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
					closeVoiceConn(dCtx, conn)
					dCancel()
				}
			}
			unlockGuild()
			if removed {
				p.invokeSessionLeft(guildID, leftCb)
				if becameEmpty && cb != nil {
					go p.invokeAllSessionsClosedIfSeq(seq, cb)
				}
			}
			return true, nil
		}
	}
	defer unlockGuild()

	p.mu.Lock()
	sess, ok = p.sessions[guildID]
	if p.shuttingDown || p.draining.Load() || !ok || !sess.awaitingHandoff {
		p.mu.Unlock()
		return true, nil
	}
	sess.awaitingHandoff = false
	sess.needsRemoteDisconnect = true
	sess.moving = true
	sess.moveGen++
	myGen := sess.moveGen
	vcID = sess.voiceChannelID
	selfMute := sess.selfMute
	selfDeaf := sess.selfDeaf
	vSessionID := sess.voiceSessionID
	vEndpoint := sess.voiceEndpoint
	vToken := sess.voiceToken
	sCtx := sess.ctx
	directTimeout := p.directAttachTimeout
	if directTimeout <= 0 {
		directTimeout = defaultDirectAttachTimeout
	}
	sameChTimeout := p.sameChannelOpenTimeout
	if sameChTimeout <= 0 {
		sameChTimeout = defaultSameChannelOpenTimeout
	}
	switchWait := p.switchAckWait
	if switchWait <= 0 {
		switchWait = defaultSwitchAckWait
	}
	p.mu.Unlock()

	skipSameChannel := false

	// Attempt 1: Direct Voice WS re-attach using persisted/updated voice server credentials.
	if vSessionID != "" && vEndpoint != "" && vToken != "" && botID != 0 {
		conn, ok := p.createConnIfSessionGen(mgr, guildID, sess, myGen)
		if !ok {
			p.finishCancelledHandoffConn(mgr, guildID, sess, nil)
			return true, nil
		}
		probeCh := p.registerHandoffProbe(conn)

		ep := vEndpoint
		chID := vcID
		conn.HandleVoiceStateUpdate(gateway.EventVoiceStateUpdate{
			VoiceState: discord.VoiceState{
				GuildID:   guildID,
				ChannelID: &chID,
				UserID:    botID,
				SessionID: vSessionID,
				SelfMute:  selfMute,
				SelfDeaf:  selfDeaf,
			},
		})
		conn.HandleVoiceServerUpdate(gateway.EventVoiceServerUpdate{
			GuildID:  guildID,
			Endpoint: &ep,
			Token:    vToken,
		})

		dCtx, dCancel := derivedTimeoutCtx(sCtx, ctx, directTimeout)
		var directErr error
		select {
		case directErr = <-probeCh:
		case <-dCtx.Done():
			directErr = dCtx.Err()
		}
		dCancel()
		p.unregisterHandoffProbe(conn)

		if directErr == nil {
			attached := p.attachHandoffStream(mgr, guildID, vcID, sess, myGen, conn, "direct_voice_reattach", true)
			return attached, nil
		}
		if sCtx.Err() != nil {
			p.finishCancelledHandoffConn(mgr, guildID, sess, conn)
			return true, nil
		}
		skipSameChannel = isInvalidVoiceSessionClose(directErr)
		p.logger.Warn("direct handoff voice reattach failed; falling back",
			slog.String("guild_id", guildID.String()),
			slog.String("channel_id", vcID.String()),
			slog.Bool("skip_same_channel", skipSameChannel),
			slog.Any("err", directErr),
		)
		if sess.takeIfConn(conn) {
			if skipSameChannel && !p.draining.Load() {
				p.mu.Lock()
				sess.needsRemoteDisconnect = false
				sess.voiceToken = ""
				p.mu.Unlock()
				p.closeConnAndWaitDisconnectAck(sCtx, guildID, conn, switchWait)
				if rem, ok := mgr.(voiceConnRemover); ok && rem != nil {
					rem.RemoveConn(guildID)
				}
			} else {
				closeVoiceConnLocally(mgr, guildID, conn)
			}
		}
	}

	// Attempt 2: Same-channel Opcode 4 without leaving VC first.
	if !skipSameChannel && sCtx.Err() == nil && !p.draining.Load() && (ctx == nil || ctx.Err() == nil) {
		conn, ok := p.createConnIfSessionGen(mgr, guildID, sess, myGen)
		if !ok {
			p.finishCancelledHandoffConn(mgr, guildID, sess, nil)
			return true, nil
		}
		oCtx, oCancel := derivedTimeoutCtx(sCtx, ctx, sameChTimeout)
		err := conn.Open(oCtx, vcID, selfMute, selfDeaf)
		oCancel()
		if err == nil {
			attached := p.attachHandoffStream(mgr, guildID, vcID, sess, myGen, conn, "same_channel_op4", true)
			return attached, nil
		}
		if sCtx.Err() != nil {
			p.finishCancelledHandoffConn(mgr, guildID, sess, conn)
			return true, nil
		}
		p.logger.Warn("same-channel Opcode 4 reattach failed; falling back to clean leave+rejoin",
			slog.String("guild_id", guildID.String()),
			slog.String("channel_id", vcID.String()),
			slog.Any("err", err),
		)
		if sess.takeIfConn(conn) {
			if p.draining.Load() {
				closeVoiceConnLocally(mgr, guildID, conn)
			} else {
				p.mu.Lock()
				sess.needsRemoteDisconnect = false
				sess.voiceToken = ""
				p.mu.Unlock()
				p.closeConnAndWaitDisconnectAck(sCtx, guildID, conn, switchWait)
				if rem, ok := mgr.(voiceConnRemover); ok && rem != nil {
					rem.RemoveConn(guildID)
				}
			}
		}
	}

	// Attempt 3: Clean fresh join (guaranteed recovery if Discord invalidated the old voice token).
	if sCtx.Err() != nil {
		p.finishCancelledHandoffConn(mgr, guildID, sess, nil)
		return true, nil
	}
	if p.draining.Load() {
		return false, nil
	}
	if ctx != nil && ctx.Err() != nil {
		// Clean up orphaned session (and send Opcode 4 if still remotely connected) on caller cancellation.
		p.leaveSessionIfGen(guildID, sess, myGen)
		p.finishCancelledHandoffConn(mgr, guildID, sess, nil)
		return false, ctx.Err()
	}
	conn, ok := p.createConnIfSessionGen(mgr, guildID, sess, myGen)
	if !ok {
		p.finishCancelledHandoffConn(mgr, guildID, sess, nil)
		return true, nil
	}
	oCtx, oCancel := derivedTimeoutCtx(sCtx, ctx, 15*time.Second)
	err := conn.Open(oCtx, vcID, selfMute, selfDeaf)
	oCancel()
	if err != nil {
		if sCtx.Err() != nil {
			p.finishCancelledHandoffConn(mgr, guildID, sess, conn)
			return true, nil
		}
		p.logger.Error("handoff voice reattach failed after all fallbacks",
			slog.String("guild_id", guildID.String()),
			slog.String("channel_id", vcID.String()),
			slog.Any("err", err),
		)
		if p.draining.Load() {
			if sess.takeIfConn(conn) {
				closeVoiceConnLocally(mgr, guildID, conn)
			}
			return false, err
		}
		if !p.leaveSessionIfGen(guildID, sess, myGen) && sess.takeIfConn(conn) {
			cCtx, cCancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
			closeVoiceConn(cCtx, conn)
			cCancel()
		}
		return false, err
	}
	attached := p.attachHandoffStream(mgr, guildID, vcID, sess, myGen, conn, "clean_rejoin_fallback", false)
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
	if p.shuttingDown || p.draining.Load() || !ok || !sess.awaitingHandoff {
		p.mu.Unlock()
		return nil
	}
	sess.awaitingHandoff = false
	sess.needsRemoteDisconnect = false
	sess.moving = true
	sess.moveGen++
	myGen := sess.moveGen
	vcID := sess.voiceChannelID
	selfMute := sess.selfMute
	selfDeaf := sess.selfDeaf
	sCtx := sess.ctx
	if len(liveMembers) > 0 {
		m := make(map[snowflake.ID]struct{}, len(liveMembers))
		for uid := range liveMembers {
			m[uid] = struct{}{}
		}
		sess.vcMembers[vcID] = m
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
		if p.draining.Load() {
			if sess.takeIfConn(conn) {
				closeVoiceConnLocally(mgr, guildID, conn)
			}
			return err
		}
		if !p.leaveSessionIfGen(guildID, sess, myGen) && sess.takeIfConn(conn) {
			cCtx, cCancel := context.WithTimeout(context.Background(), voiceCloseTimeout)
			closeVoiceConn(cCtx, conn)
			cCancel()
		}
		return err
	}

	p.attachHandoffStream(mgr, guildID, vcID, sess, myGen, conn, "invalid_session_fallback", false)
	return nil
}
