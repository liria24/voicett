package bot

import (
	"context"
	"log/slog"

	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
)

// BenchMemberVoiceState mirrors VC member mute/deaf flags for offline benchmark harnesses.
type BenchMemberVoiceState struct {
	UserID   snowflake.ID
	SelfMute bool
	Mute     bool
	SelfDeaf bool
	Deaf     bool
}

// EventListener exposes the Bot's synchronous trackedEventDispatcher for offline
// benchmark harnesses without altering production Discord lifecycle behavior.
func (b *Bot) EventListener() disgobot.EventListener {
	if b == nil {
		return nil
	}
	return b.dispatcher
}

// BenchResolveSettingsAndDict exercises the production guild-settings LRU cache,
// user-preference LRU cache, and guild dictionary cache lookup path.
func (b *Bot) BenchResolveSettingsAndDict(ctx context.Context, guildID, userID string) (int, error) {
	if b == nil {
		return 0, nil
	}
	if _, _, _, err := b.resolveUserSynthesisRequest(ctx, guildID, userID); err != nil {
		return 0, err
	}
	rules := b.dictCache.Get(ctx, guildID)
	return len(rules), nil
}

// BenchRecordSpeakerUsage seeds EWMA usage history for predictive prewarm benchmarks.
func (b *Bot) BenchRecordSpeakerUsage(guildID, userID string) {
	if b == nil || b.predictor == nil {
		return
	}
	b.predictor.RecordUsage(guildID, userID)
}

// BenchTriggerJoinPrewarm invokes the production predictive /join prewarm path.
func (b *Bot) BenchTriggerJoinPrewarm(guildID, callerID snowflake.ID, members []BenchMemberVoiceState) {
	if b == nil {
		return
	}
	converted := make([]vcMemberVoiceState, len(members))
	for i, m := range members {
		converted[i] = vcMemberVoiceState{
			UserID:   m.UserID,
			SelfMute: m.SelfMute,
			Mute:     m.Mute,
			SelfDeaf: m.SelfDeaf,
			Deaf:     m.Deaf,
		}
	}
	b.handleJoinPrewarmWithMembers(guildID, callerID, converted)
}

// BenchTriggerCallerOnlyJoinPrewarm invokes the legacy caller-only /join prewarm baseline.
func (b *Bot) BenchTriggerCallerOnlyJoinPrewarm(guildID, callerID snowflake.ID) {
	if b == nil {
		return
	}
	b.handleJoinPrewarm(guildID, callerID)
}

// BenchTriggerQueueNextPrewarm invokes the production N+1 queued task lookahead prewarm hook.
func (b *Bot) BenchTriggerQueueNextPrewarm(guildID snowflake.ID, req speech.SynthesisRequest) {
	if b == nil {
		return
	}
	b.handleQueueNextPrewarm(guildID, speech.UtteranceTask{Request: req})
}

// BenchObserveSynthesis updates prewarm hit tracking when a benchmark utterance executes.
func (b *Bot) BenchObserveSynthesis(guildID snowflake.ID, req speech.SynthesisRequest) bool {
	if b == nil || b.prewarmCoord == nil {
		return false
	}
	return b.prewarmCoord.ObserveSynthesis(guildID, req)
}

// NewBenchDAVESession constructs the same DAVE E2EE session factory used by production
// voice connections (libdave via CGO when enabled, noop fallback otherwise).
func NewBenchDAVESession(logger *slog.Logger, selfUserID godave.UserID) godave.Session {
	if logger == nil {
		logger = slog.Default()
	}
	return newDaveSessionCreateFunc(logger)(logger, selfUserID, nil)
}
