package speech

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

type stubMemberInspector struct {
	mu          sync.Mutex
	nonBotCount int
	countKnown  bool
	inChannel   bool
	inKnown     bool
}

func (s *stubMemberInspector) IsStageChannel(snowflake.ID) bool { return false }

func (s *stubMemberInspector) NonBotMemberCount(_, _ snowflake.ID) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nonBotCount, s.countKnown
}

func (s *stubMemberInspector) IsMemberInChannel(_, _, _ snowflake.ID) (bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inChannel, s.inKnown
}

func (s *stubMemberInspector) set(nonBot int, countKnown, inCh, inKnown bool) {
	s.mu.Lock()
	s.nonBotCount = nonBot
	s.countKnown = countKnown
	s.inChannel = inCh
	s.inKnown = inKnown
	s.mu.Unlock()
}

func newEventsTestVoiceMgr() *fakeVoiceMgr {
	return &fakeVoiceMgr{
		factory: func(snowflake.ID) voice.Conn {
			return &fakeVoiceConn{
				openCh:  make(chan snowflake.ID, 4),
				closeCh: make(chan struct{}, 4),
			}
		},
	}
}

func TestHandleMemberVoiceStateUpdateAndAutoLeave(t *testing.T) {
	t.Parallel()

	guildID := snowflake.ID(7001)
	vcID := snowflake.ID(7002)
	otherVC := snowflake.ID(7003)
	textCh := snowflake.ID(7004)
	botID := snowflake.ID(7099)
	user1 := snowflake.ID(7101)
	user2 := snowflake.ID(7102)

	t.Run("fallback_without_inspector_tracks_nonbot_and_autoleaves_when_empty", func(t *testing.T) {
		t.Parallel()
		p := NewPipeline(nil, nil)
		p.SetVoiceManager(newEventsTestVoiceMgr(), botID)
		t.Cleanup(func() { p.Shutdown(context.Background()) })

		ready := make(chan error, 1)
		if err := p.Join(context.Background(), guildID, vcID, textCh, map[snowflake.ID]struct{}{user1: {}}, func(err error) {
			ready <- err
		}); err != nil {
			t.Fatalf("Join: %v", err)
		}
		select {
		case err := <-ready:
			if err != nil {
				t.Fatalf("Join onReady: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Join timed out")
		}

		// User2 joins another VC, then moves into our VC.
		p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: user2, ChannelID: &otherVC}, false)
		p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: user2, ChannelID: &vcID}, false)
		if !p.IsMemberInVC(guildID, user2) {
			t.Fatal("expected user2 tracked in connected VC")
		}

		// Bot user joining must not keep VC alive.
		otherBot := snowflake.ID(7103)
		p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: otherBot, ChannelID: &vcID}, true)

		// User1 leaves -> user2 still present, session stays active.
		p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: user1, ChannelID: nil}, false)
		if _, _, ok := p.MonitoredChannels(guildID); !ok {
			t.Fatal("session should remain joined while user2 is still in VC")
		}

		// User2 leaves -> VC empty (only otherBot left), auto-leave triggers.
		p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: user2, ChannelID: nil}, false)
		if _, _, ok := p.MonitoredChannels(guildID); ok {
			t.Fatal("expected auto-leave when last non-bot member leaves VC")
		}
	})

	t.Run("inspector_authoritative_count_and_IsMemberInVC", func(t *testing.T) {
		t.Parallel()
		ins := &stubMemberInspector{nonBotCount: 2, countKnown: true, inChannel: true, inKnown: true}
		p := NewPipeline(nil, nil)
		p.SetVoiceManager(newEventsTestVoiceMgr(), botID)
		p.SetInspector(ins)
		t.Cleanup(func() { p.Shutdown(context.Background()) })

		ready := make(chan error, 1)
		if err := p.Join(context.Background(), guildID, vcID, textCh, map[snowflake.ID]struct{}{user1: {}}, func(err error) {
			ready <- err
		}); err != nil {
			t.Fatalf("Join: %v", err)
		}
		if err := <-ready; err != nil {
			t.Fatalf("Join onReady: %v", err)
		}

		if !p.IsMemberInVC(guildID, user2) {
			t.Fatal("IsMemberInVC should defer to known inspector true")
		}
		ins.set(2, true, false, true)
		if p.IsMemberInVC(guildID, user1) {
			t.Fatal("IsMemberInVC should defer to known inspector false")
		}
		ins.set(2, true, false, false)
		if !p.IsMemberInVC(guildID, user1) {
			t.Fatal("IsMemberInVC should fall back to local vcMembers when inspector unknown")
		}

		// Inspector says 2 members remain even after user1 leaves -> stays joined.
		p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: user1, ChannelID: nil}, false)
		if _, _, ok := p.MonitoredChannels(guildID); !ok {
			t.Fatal("should stay joined when inspector reports remaining members > 0")
		}

		// Inspector reports 0 members -> auto-leave triggers.
		ins.set(0, true, false, true)
		p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: user2, ChannelID: nil}, false)
		if _, _, ok := p.MonitoredChannels(guildID); ok {
			t.Fatal("expected auto-leave when inspector reports 0 non-bot members")
		}
	})
}
