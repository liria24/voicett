package speech

import (
	"context"
	"log/slog"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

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

	if vs.UserID == botID {
		p.handleBotVoiceStateUpdateLocked(vs, botID, sess, inspector)
		return
	}
	p.handleMemberVoiceStateUpdateLocked(vs, isBot, sess, inspector)
}

// handleBotVoiceStateUpdateLocked handles VoiceStateUpdate events for the bot itself.
// Caller MUST hold p.mu.Lock(); this method always unlocks p.mu before returning.
func (p *Pipeline) handleBotVoiceStateUpdateLocked(
	vs discord.VoiceState,
	botID snowflake.ID,
	sess *guildSession,
	inspector VoiceChannelInspector,
) {
	if vs.ChannelID == nil || *vs.ChannelID == 0 {
		if sess.isActivelyMoving() {
			// Ignore transient ChannelID=nil emitted by oldConn.Close during a Join/Move/Recover transition.
			p.mu.Unlock()
			return
		}
		// Guard against out-of-order async VOICE_STATE_UPDATE(nil) arriving after a fresh rejoin.
		if sess.phase != connPhaseAwaitingHandoff {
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
				if !exists || cur != sess || cur.isActivelyMoving() || cur.moveGen != moveGen {
					p.mu.Unlock()
					return
				}
			}
		}
		// Disconnected externally -> tear down cleanly.
		d := p.detachSessionLocked(vs.GuildID, sess, true, true)
		p.mu.Unlock()
		p.finishDetach(d, false)
		return
	}

	if vs.SessionID != "" {
		sess.voiceSessionID = vs.SessionID
	}
	sess.selfMute = vs.SelfMute
	sess.selfDeaf = vs.SelfDeaf

	newVC := *vs.ChannelID
	oldVC := sess.voiceChannelID
	if newVC == oldVC {
		p.mu.Unlock()
		return
	}

	if sess.phase == connPhaseAwaitingHandoff {
		// Bot was moved while container was restarting; update target channel so ReattachHandoffVoice attaches there.
		sess.voiceChannelID = newVC
		delete(sess.vcMembers, oldVC)
		if sess.textChannelID == oldVC && sess.autoReadVCChat {
			sess.textChannelID = newVC
		}
		p.publishMonitoredSnapshotLocked()
		p.mu.Unlock()
		return
	}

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
		if isStage || (destKnown && destCount == 0) {
			d := p.detachSessionLocked(vs.GuildID, sess, true, false)
			p.mu.Unlock()
			msg := "auto-leaving empty destination VC after forced move"
			if isStage {
				msg = "auto-leaving stage channel after forced move"
			}
			p.logger.Info(msg,
				slog.String("guild_id", vs.GuildID.String()),
				slog.String("channel_id", newVC.String()),
			)
			p.finishDetach(d, false)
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
	p.publishMonitoredSnapshotLocked()
	sess.phase = connPhaseConnecting
	sess.moveGen++
	myGen := sess.moveGen
	moveCtx, moveCancel := context.WithCancel(sess.ctx)
	sess.setMoveCancel(moveCancel)
	switchWait := p.effectiveSwitchAckWaitLocked()
	p.mu.Unlock()

	go p.followForcedMoveAsync(moveCtx, moveCancel, mgr, vs.GuildID, oldVC, newVC, sess, myGen, switchWait)
}

func (p *Pipeline) followForcedMoveAsync(
	moveCtx context.Context,
	moveCancel context.CancelFunc,
	mgr VoiceManager,
	guildID snowflake.ID,
	oldVC snowflake.ID,
	newVC snowflake.ID,
	sess *guildSession,
	myGen uint64,
	switchWait time.Duration,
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
			closeVoiceConnLocally(mgr, guildID, oldConn)
			return
		}
		p.disconnectAndClearToken(moveCtx, guildID, sess, oldConn, switchWait)
	}

	newConn, ok := p.createConnIfSessionGen(mgr, guildID, sess, myGen)
	if !ok {
		return
	}

	oCtx, oCancel := context.WithTimeout(moveCtx, 15*time.Second)
	err := newConn.Open(oCtx, newVC, false, true)
	oCancel()
	if err != nil {
		p.logger.Error("failed to reconnect after forced VC move",
			slog.String("guild_id", guildID.String()),
			slog.String("new_vc", newVC.String()),
			slog.Any("err", err),
		)
		p.cleanupFailedOpenConn(mgr, guildID, sess, myGen, newConn)
		return
	}

	if !p.attachOpenedConn(mgr, guildID, sess, myGen, newConn, staleCloseRemoteIfRemoved) {
		return
	}
	p.logger.Info("followed forced VC move",
		slog.String("guild_id", guildID.String()),
		slog.String("old_vc", oldVC.String()),
		slog.String("new_vc", newVC.String()),
	)
}

// handleMemberVoiceStateUpdateLocked updates non-bot VC membership and auto-leaves when empty.
// Caller MUST hold p.mu.Lock(); this method always unlocks p.mu before returning.
func (p *Pipeline) handleMemberVoiceStateUpdateLocked(
	vs discord.VoiceState,
	isBot bool,
	sess *guildSession,
	inspector VoiceChannelInspector,
) {
	// When an inspector is attached, track fallback membership ONLY for the connected VC so
	// unrelated channels in large guilds do not allocate map entries.
	vcID := sess.voiceChannelID
	if inspector != nil {
		removeVCMember(sess.vcMembers, vcID, vs.UserID)
		if !isBot && vs.ChannelID != nil && *vs.ChannelID == vcID {
			addVCMember(sess.vcMembers, vcID, vs.UserID)
		}
	} else {
		for chID := range sess.vcMembers {
			removeVCMember(sess.vcMembers, chID, vs.UserID)
		}
		if !isBot && vs.ChannelID != nil && *vs.ChannelID != 0 {
			addVCMember(sess.vcMembers, *vs.ChannelID, vs.UserID)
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
		d := p.detachSessionLocked(vs.GuildID, sess, true, true)
		p.mu.Unlock()
		p.logger.Info("auto-leaving empty voice channel",
			slog.String("guild_id", vs.GuildID.String()),
			slog.String("channel_id", vcID.String()),
		)
		p.finishDetach(d, true)
		return
	}
	p.mu.Unlock()
}

func addVCMember(byChannel map[snowflake.ID]map[snowflake.ID]struct{}, chID, userID snowflake.ID) {
	members := byChannel[chID]
	if members == nil {
		members = make(map[snowflake.ID]struct{})
		byChannel[chID] = members
	}
	members[userID] = struct{}{}
}

func removeVCMember(byChannel map[snowflake.ID]map[snowflake.ID]struct{}, chID, userID snowflake.ID) {
	if members := byChannel[chID]; members != nil {
		delete(members, userID)
		if len(members) == 0 {
			delete(byChannel, chID)
		}
	}
}
