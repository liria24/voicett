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
				p.publishMonitoredSnapshotLocked()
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
					d := p.detachSessionLocked(vs.GuildID, sess, true, false)
					p.mu.Unlock()
					p.logger.Info("auto-leaving stage channel after forced move",
						slog.String("guild_id", vs.GuildID.String()),
						slog.String("channel_id", newVC.String()),
					)
					p.finishDetach(d, false)
					return
				}
				if destKnown && destCount == 0 {
					d := p.detachSessionLocked(vs.GuildID, sess, true, false)
					p.mu.Unlock()
					p.logger.Info("auto-leaving empty destination VC after forced move",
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
