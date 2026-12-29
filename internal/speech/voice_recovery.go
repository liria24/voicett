package speech

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
	"github.com/gorilla/websocket"
)

// ShouldRecoverVoiceGatewayClose reports whether a voice gateway close error should be
// recovered by leaving and reopening a fresh voice session instead of relying on disgo's
// default same-channel reopen (which times out on Discord 4006 when already in the channel).
func ShouldRecoverVoiceGatewayClose(err error) bool {
	if err == nil ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, discord.ErrGatewayPayload) ||
		errors.Is(err, discord.ErrGatewayAlreadyConnected) {
		return false
	}
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		return voice.GatewayCloseEventCodeByCode(closeErr.Code).NewConnection
	}
	return true
}

// HandleVoiceServerUpdate detects mid-call Discord voice server migrations/failovers
// (which disgo's connImpl.tryOpenGateway ignores when no VOICE_STATE_UPDATE accompanies them)
// and triggers a clean session recovery against the new voice server.
func (p *Pipeline) HandleVoiceServerUpdate(guildID snowflake.ID, endpoint *string, token string) {
	if endpoint == nil || *endpoint == "" {
		return
	}
	ep := *endpoint
	p.mu.Lock()
	sess, ok := p.sessions[guildID]
	if !ok || p.shuttingDown {
		p.mu.Unlock()
		return
	}
	if sess.phase != connPhaseReady || sess.voiceEndpoint == "" {
		sess.voiceEndpoint = ep
		sess.voiceToken = token
		p.mu.Unlock()
		return
	}
	if sess.voiceEndpoint == ep && sess.voiceToken == token {
		p.mu.Unlock()
		return
	}
	sess.voiceEndpoint = ep
	sess.voiceToken = token
	curConn := sess.getConn()
	p.mu.Unlock()

	if curConn != nil {
		p.RecoverVoiceConn(guildID, curConn, errors.New("voice server migrated"))
	}
}

// RecoverVoiceConn intercepts a recoverable voice gateway close on failedConn and performs
// a clean leave -> wait disconnect ACK -> fresh conn.Open sequence while keeping the guild
// TTS session alive. Returns true when disgo's default handleGatewayClose must be suppressed.
func (p *Pipeline) RecoverVoiceConn(guildID snowflake.ID, failedConn voice.Conn, cause error) bool {
	if failedConn == nil {
		return false
	}

	p.mu.Lock()
	if p.shuttingDown || p.draining.Load() {
		p.mu.Unlock()
		return true
	}
	sess, ok := p.sessions[guildID]
	if !ok || sess.getConn() != failedConn || sess.phase != connPhaseReady {
		p.mu.Unlock()
		return true
	}
	if !ShouldRecoverVoiceGatewayClose(cause) {
		p.mu.Unlock()
		go p.scheduleZombieCleanup(guildID, sess, failedConn, cause)
		return false
	}
	if mgr, _ := p.getVoiceManager(); mgr == nil {
		p.mu.Unlock()
		return false
	}

	vcID := sess.voiceChannelID
	sess.phase = connPhaseConnecting
	sess.moveGen++
	myGen := sess.moveGen
	moveCtx, moveCancel := context.WithCancel(sess.ctx)
	sess.setMoveCancel(moveCancel)
	ackWait := p.disconnectAckWait
	if ackWait <= 0 {
		ackWait = defaultDisconnectAckWait
	}
	switchWait := p.effectiveSwitchAckWaitLocked()
	backoffs := slices.Clone(p.recoverBackoffs)
	if len(backoffs) == 0 {
		backoffs = []time.Duration{0, 2 * time.Second, 5 * time.Second}
	}
	p.mu.Unlock()

	p.logger.Warn("voice gateway closed; recovering fresh voice session",
		slog.String("guild_id", guildID.String()),
		slog.String("channel_id", vcID.String()),
		slog.Any("err", cause),
	)

	go p.runVoiceRecovery(moveCtx, moveCancel, guildID, vcID, sess, myGen, ackWait, switchWait, backoffs)
	return true
}

// scheduleZombieCleanup guards against zombie sessions if the main gateway dropped and
// VOICE_STATE_UPDATE(nil) never arrives after a non-recoverable voice close.
func (p *Pipeline) scheduleZombieCleanup(guildID snowflake.ID, sess *guildSession, failedConn voice.Conn, cause error) {
	t := time.NewTimer(2 * time.Second)
	defer t.Stop()
	select {
	case <-sess.ctx.Done():
		return
	case <-p.drainCh:
		return
	case <-t.C:
	}
	p.mu.Lock()
	cur, exists := p.sessions[guildID]
	if p.shuttingDown || p.draining.Load() || !exists || cur != sess || cur.phase != connPhaseReady || cur.getConn() != failedConn {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	p.logger.Warn("cleaning up zombie voice session after non-recoverable close",
		slog.String("guild_id", guildID.String()),
		slog.Any("err", cause),
	)
	p.leaveSession(guildID, sess, 0)
}

func (p *Pipeline) runVoiceRecovery(
	moveCtx context.Context,
	moveCancel context.CancelFunc,
	guildID snowflake.ID,
	vcID snowflake.ID,
	sess *guildSession,
	myGen uint64,
	ackWait time.Duration,
	switchWait time.Duration,
	backoffs []time.Duration,
) {
	defer moveCancel()
	unlockGuild := p.lockGuildConn(guildID)
	defer unlockGuild()

	p.mu.Lock()
	cur, ok := p.isSessionGenActiveLocked(guildID, sess, myGen)
	if !ok {
		p.mu.Unlock()
		return
	}
	oldConn := cur.takeConn()
	cur.setStream(nil)
	p.mu.Unlock()

	if oldConn != nil {
		if p.draining.Load() {
			mgr, _ := p.getVoiceManager()
			closeVoiceConnLocally(mgr, guildID, oldConn)
			return
		}
		// Opcode 4 Leave invalidates old voiceToken so any subsequent handoff skips direct re-attach.
		p.disconnectAndClearToken(moveCtx, guildID, sess, oldConn, ackWait)
	}

	p.mu.Lock()
	_, ok = p.isSessionGenActiveLocked(guildID, sess, myGen)
	p.mu.Unlock()
	if !ok {
		return
	}

	for attempt, delay := range backoffs {
		if delay > 0 {
			t := time.NewTimer(delay)
			select {
			case <-moveCtx.Done():
				t.Stop()
				return
			case <-p.drainCh:
				t.Stop()
				return
			case <-t.C:
			}
		}
		if moveCtx.Err() != nil || p.draining.Load() {
			return
		}

		p.mu.Lock()
		cur, ok = p.isSessionGenActiveLocked(guildID, sess, myGen)
		var curVC snowflake.ID
		if ok {
			curVC = cur.voiceChannelID
		}
		p.mu.Unlock()
		if !ok {
			return
		}

		if ins := p.getInspector(); ins != nil {
			isStage := ins.IsStageChannel(curVC)
			cnt, known := ins.NonBotMemberCount(guildID, curVC)
			if isStage || (known && cnt == 0) {
				if p.draining.Load() {
					return
				}
				p.logger.Info("aborting voice recovery for empty or stage voice channel",
					slog.String("guild_id", guildID.String()),
					slog.String("channel_id", curVC.String()),
					slog.Bool("stage", isStage),
				)
				p.leaveSession(guildID, sess, myGen)
				return
			}
		}

		mgr, _ := p.getVoiceManager()
		if mgr == nil {
			break
		}

		newConn, ok := p.createConnIfSessionGen(mgr, guildID, sess, myGen)
		if !ok {
			return
		}

		oCtx, oCancel := context.WithTimeout(moveCtx, 15*time.Second)
		err := newConn.Open(oCtx, curVC, false, true)
		oCancel()
		if err == nil {
			if p.attachOpenedConn(mgr, guildID, sess, myGen, newConn, staleCloseRemoteIfRemoved) {
				p.logger.Info("recovered voice connection with fresh session",
					slog.String("guild_id", guildID.String()),
					slog.String("channel_id", curVC.String()),
					slog.Int("attempt", attempt+1),
				)
			}
			return
		}

		p.logger.Warn("voice recovery attempt failed",
			slog.String("guild_id", guildID.String()),
			slog.String("channel_id", curVC.String()),
			slog.Int("attempt", attempt+1),
			slog.Any("err", err),
		)
		if sess.takeIfConn(newConn) {
			if p.draining.Load() {
				closeVoiceConnLocally(mgr, guildID, newConn)
				return
			}
			p.disconnectAndClearToken(moveCtx, guildID, sess, newConn, switchWait)
		}
	}

	if moveCtx.Err() == nil && !p.draining.Load() {
		p.logger.Error("failed to recover voice connection after retries",
			slog.String("guild_id", guildID.String()),
			slog.String("channel_id", vcID.String()),
		)
		p.leaveSession(guildID, sess, myGen)
	}
}

// NewRecoveringConnCreateFunc wraps voice.NewConn with:
//   - upstream voice.NewGateway / voice.NewManager (including disgo #693, #696, #697, #700, #703, and v8 seq/seq_ack)
//   - NewVoiceAudioSender (fixes nil cancelFunc panic, speaking retry, and silent death on transient reconnects)
//   - Pipeline.RecoverVoiceConn interception for recoverable closes such as Discord 4006.
func NewRecoveringConnCreateFunc(p *Pipeline) voice.ConnCreateFunc {
	return newRecoveringConnCreateFuncWithGateway(p, nil)
}

type probeNotifyingVoiceGateway struct {
	voice.Gateway
	onOpenErr func(error)
}

func (g *probeNotifyingVoiceGateway) Open(ctx context.Context, state voice.State) error {
	err := g.Gateway.Open(ctx, state)
	if err != nil && g.onOpenErr != nil {
		g.onOpenErr(err)
	}
	return err
}

func (p *Pipeline) wrapRecoveringGatewayCreateFunc(
	guildID snowflake.ID,
	baseGW voice.GatewayCreateFunc,
	loadConn func() voice.Conn,
) voice.GatewayCreateFunc {
	return func(daveSession godave.Session, eventHandlerFunc voice.EventHandlerFunc, closeHandlerFunc voice.CloseHandlerFunc, gwOpts ...voice.GatewayConfigOpt) voice.Gateway {
		wrappedClose := func(gw voice.Gateway, err error) {
			c := loadConn()
			probeErr := err
			if probeErr == nil {
				probeErr = errors.New("voice gateway closed before session description")
			}
			if c != nil && p.notifyHandoffProbe(c, probeErr) {
				return
			}
			if c != nil && p.RecoverVoiceConn(guildID, c, err) {
				return
			}
			if closeHandlerFunc != nil {
				closeHandlerFunc(gw, err)
			}
		}
		var inner voice.Gateway
		if baseGW != nil {
			inner = baseGW(daveSession, eventHandlerFunc, wrappedClose, gwOpts...)
		} else {
			inner = voice.NewGateway(daveSession, eventHandlerFunc, wrappedClose, gwOpts...)
		}
		return &probeNotifyingVoiceGateway{
			Gateway: inner,
			onOpenErr: func(err error) {
				if c := loadConn(); c != nil {
					p.notifyHandoffProbe(c, err)
				}
			},
		}
	}
}

func newRecoveringConnCreateFuncWithGateway(p *Pipeline, baseGW voice.GatewayCreateFunc) voice.ConnCreateFunc {
	return func(guildID snowflake.ID, userID snowflake.ID, voiceStateUpdateFunc voice.StateUpdateFunc, removeConnFunc func(), opts ...voice.ConnConfigOpt) voice.Conn {
		if p == nil {
			return voice.NewConn(guildID, userID, voiceStateUpdateFunc, removeConnFunc, opts...)
		}
		var createdConn atomic.Pointer[voice.Conn]
		loadConn := func() voice.Conn {
			if cp := createdConn.Load(); cp != nil {
				return *cp
			}
			return nil
		}
		wrappedOpts := make([]voice.ConnConfigOpt, 0, len(opts)+3)
		wrappedOpts = append(wrappedOpts, opts...)
		wrappedOpts = append(wrappedOpts,
			voice.WithConnAudioSenderCreateFunc(NewVoiceAudioSender),
			voice.WithConnEventHandlerFunc(func(_ voice.Gateway, op voice.Opcode, _ int, _ voice.GatewayMessageData) {
				if op == voice.OpcodeSessionDescription {
					if c := loadConn(); c != nil {
						p.notifyHandoffProbe(c, nil)
					}
				}
			}),
			voice.WithConnGatewayCreateFunc(p.wrapRecoveringGatewayCreateFunc(guildID, baseGW, loadConn)),
		)
		conn := voice.NewConn(guildID, userID, voiceStateUpdateFunc, removeConnFunc, wrappedOpts...)
		createdConn.Store(&conn)
		return conn
	}
}
