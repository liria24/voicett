package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/testkit"
)

func TestModalsRespectDiscordV2LimitsAllLocales(t *testing.T) {
	t.Parallel()
	voiceOpts := BuildVoiceSelectOptions(speech.ProviderOpenJTalk, speech.DefaultOpenJTalkVoiceID)
	cfg := store.GuildSettings{
		DefaultProvider:     speech.ProviderOpenJTalk,
		DefaultVoiceID:      speech.DefaultOpenJTalkVoiceID,
		StyleID:             speech.DefaultStyleID,
		SpeedScale:          1.0,
		VolumePercent:       100,
		AutoReadTextInVoice: true,
		AllowMemberDict:     true,
	}
	chibiCfg := cfg
	chibiCfg.DefaultProvider = speech.ProviderChibi
	chibiCfg.DefaultVoiceID = "yamato"
	req := speech.SynthesisRequest{
		Provider:      speech.ProviderOpenJTalk,
		VoiceID:       speech.DefaultOpenJTalkVoiceID,
		SpeedScale:    1.0,
		VolumePercent: 100,
	}

	v2Opts := testkit.V2CheckOptions{ForbiddenTokens: testkit.DefaultForbiddenUserTokens}
	for _, loc := range []i18n.Locale{i18n.LocaleJA, i18n.LocaleEN} {
		modals := []discord.ModalCreate{
			BuildVoiceEditModal(loc, req, "global", voiceOpts),
			BuildVoiceEditModal(loc, speech.SynthesisRequest{Provider: speech.ProviderVoicevox, StyleID: 3, SpeedScale: 1.0}, "guild", voiceOpts),
			BuildVoiceEditModal(loc, speech.SynthesisRequest{Provider: speech.ProviderChibi, VoiceID: "yamato", SpeedScale: 1.0, PitchScale: 1.5}, "global", voiceOpts),
			BuildSettingsEditModal(loc, cfg, voiceOpts),
			BuildSettingsEditModal(loc, chibiCfg, voiceOpts),
			BuildDictAddModal(loc, 0, true),
			BuildDictAddModal(loc, 0, false),
			BuildDictRemoveModal(loc, 0),
			BuildFeedbackModal(loc),
		}
		for _, m := range modals {
			testkit.AssertModalV2(t, m, v2Opts)
		}

		fbModalRaw, err := json.Marshal(BuildFeedbackModal(loc))
		if err != nil {
			t.Fatalf("marshal feedback modal (%s): %v", loc, err)
		}
		if !strings.Contains(string(fbModalRaw), "Markdown") || !strings.Contains(string(fbModalRaw), fmt.Sprintf("%d", store.MaxFeedbackMessageRunes)) {
			t.Fatalf("locale=%s expected feedback modal to mention Markdown and %d limit: %s", loc, store.MaxFeedbackMessageRunes, string(fbModalRaw))
		}
	}
}
