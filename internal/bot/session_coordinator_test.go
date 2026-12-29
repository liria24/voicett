package bot

import (
	"context"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/speech"
)

func TestBotSessionCoordinatorKeepsRuntimeAwakeAcrossDiscordVCLeaveWhenStreamAudible(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	b := NewBot(Config{
		Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"},
	}, nil, nil, nil)
	defer func() {
		cCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = b.Shutdown(cCtx)
	}()
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))

	// Register an audible virtual livestream session alongside a Discord VC.
	streamKey := session.StreamSessionKey("ws_stream1", "sess_stream1")
	b.SessionCoordinator().SetStreamSession(streamKey, session.StreamDemand{
		WorkspaceID: "ws_stream1",
		Audible:     true,
		VVMKey:      "voicevox:style:3",
	})
	if err := b.pipeline.Join(ctx, snowflake.ID(100), snowflake.ID(200), snowflake.ID(300), nil, nil); err != nil {
		t.Fatalf("pipeline Join: %v", err)
	}
	if got := b.ActiveSessionCount(); got != 2 {
		t.Fatalf("expected combined ActiveSessionCount=2 (1 VC + 1 stream), got %d", got)
	}

	// Discord VC leaves -> combined ActiveSessionCount stays 1 and residency stays out of TierSleep.
	b.pipeline.Leave(ctx, snowflake.ID(100))
	if got := b.ActiveSessionCount(); got != 1 {
		t.Fatalf("expected ActiveSessionCount=1 while stream audible, got %d", got)
	}
	if tier := b.Residency().Snapshot().Tier; tier == "sleep" {
		t.Fatalf("expected residency to remain awake while stream audible, got tier=%q", tier)
	}

	// Disconnect the audible stream -> combined demand drops to 0 and residency returns to TierSleep.
	b.SessionCoordinator().RemoveStreamSession(streamKey)
	if got := b.ActiveSessionCount(); got != 0 {
		t.Fatalf("expected ActiveSessionCount=0 after stream removed, got %d", got)
	}
	if tier := b.Residency().Snapshot().Tier; tier != "sleep" {
		t.Fatalf("expected residency to return to sleep after last stream removed, got tier=%q", tier)
	}
}
