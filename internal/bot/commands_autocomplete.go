package bot

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/liria24/voicett/internal/guildguard"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func (b *Bot) resolveAutocompleteProvider(ctx context.Context, guildID, userID, cmdName, optProvider string) string {
	if p := strings.TrimSpace(optProvider); p != "" {
		return p
	}
	if guildID != "" && b.store != nil {
		if cmdName == "settings" {
			if cfg, err := b.loadGuildSettings(ctx, guildID); err == nil && cfg.DefaultProvider != "" {
				return cfg.DefaultProvider
			}
		} else if userID != "" {
			if req, _, _, err := b.resolveUserSynthesisRequest(ctx, guildID, userID); err == nil && req.Provider != "" {
				return req.Provider
			}
		}
	}
	return speech.DefaultProvider
}

func encodeCrossEngineVoiceValue(provider, voiceID string, styleID int) string {
	if provider == speech.ProviderVoicevox {
		return fmt.Sprintf("%s:%d", speech.ProviderVoicevox, styleID)
	}
	return fmt.Sprintf("%s:%s", provider, voiceID)
}

type voiceSearchEntry struct {
	choice    discord.AutocompleteChoiceString
	nameLower string
	idLower   string
	provLower string
	rawProv   string
}

func (b *Bot) invalidateVoiceSearchIndex() {
	b.voiceSearchMu.Lock()
	b.voiceSearchDef = nil
	b.voiceSearchIdx = nil
	b.voiceSearchAt = time.Time{}
	b.voiceSearchMu.Unlock()
}

func (b *Bot) ensureVoiceSearchIndex() ([]discord.AutocompleteChoice, []voiceSearchEntry) {
	synced := b.catalog.IsSynced()
	now := b.nowFn()
	b.voiceSearchMu.RLock()
	if len(b.voiceSearchIdx) > 0 && b.voiceSearchSynced == synced && now.Sub(b.voiceSearchAt) < 30*time.Second {
		def := b.voiceSearchDef
		idx := b.voiceSearchIdx
		b.voiceSearchMu.RUnlock()
		return def, idx
	}
	b.voiceSearchMu.RUnlock()

	vvLabel := ttsui.FormatProviderName(speech.ProviderVoicevox)
	vvLabelLower := strings.ToLower(vvLabel)
	chibiLabel := ttsui.FormatProviderName(speech.ProviderChibi)
	chibiLabelLower := strings.ToLower(chibiLabel)
	ojtLabel := ttsui.FormatProviderName(speech.ProviderOpenJTalk)
	ojtLabelLower := strings.ToLower(ojtLabel)

	groups := b.catalog.Speakers()
	def := make([]discord.AutocompleteChoice, 0, 25)
	vvLimit := min(13, len(groups))
	for i := 0; i < vvLimit && len(def) < 25; i++ {
		st := groups[i].PreferredStyle()
		def = append(def, discord.AutocompleteChoiceString{
			Name:  clampChoiceName(fmt.Sprintf("%s — %s", st.DisplayName(), vvLabel)),
			Value: encodeCrossEngineVoiceValue(speech.ProviderVoicevox, "", st.ID),
		})
	}
	chibiVoices := speech.ChibiVoices()
	for _, v := range chibiVoices {
		if len(def) >= 25 {
			break
		}
		def = append(def, discord.AutocompleteChoiceString{
			Name:  clampChoiceName(fmt.Sprintf("%s — %s", v.Name, chibiLabel)),
			Value: encodeCrossEngineVoiceValue(speech.ProviderChibi, v.ID, 0),
		})
	}
	ojtVoices := speech.OpenJTalkVoices()
	for _, v := range ojtVoices {
		if len(def) >= 25 {
			break
		}
		def = append(def, discord.AutocompleteChoiceString{
			Name:  clampChoiceName(fmt.Sprintf("%s — %s", v.Name, ojtLabel)),
			Value: encodeCrossEngineVoiceValue(speech.ProviderOpenJTalk, v.ID, 0),
		})
	}

	allStyles := b.catalog.All()
	idx := make([]voiceSearchEntry, 0, len(allStyles)+len(chibiVoices)+len(ojtVoices))
	for _, st := range allStyles {
		dn := st.DisplayName()
		idStr := strconv.Itoa(st.ID)
		idx = append(idx, voiceSearchEntry{
			choice: discord.AutocompleteChoiceString{
				Name:  clampChoiceName(fmt.Sprintf("%s — %s", dn, vvLabel)),
				Value: encodeCrossEngineVoiceValue(speech.ProviderVoicevox, "", st.ID),
			},
			nameLower: strings.ToLower(dn),
			idLower:   idStr,
			provLower: vvLabelLower,
			rawProv:   speech.ProviderVoicevox,
		})
	}
	for _, v := range chibiVoices {
		idx = append(idx, voiceSearchEntry{
			choice: discord.AutocompleteChoiceString{
				Name:  clampChoiceName(fmt.Sprintf("%s — %s", v.Name, chibiLabel)),
				Value: encodeCrossEngineVoiceValue(speech.ProviderChibi, v.ID, 0),
			},
			nameLower: strings.ToLower(v.Name),
			idLower:   strings.ToLower(v.ID),
			provLower: chibiLabelLower,
			rawProv:   speech.ProviderChibi,
		})
	}
	for _, v := range ojtVoices {
		idx = append(idx, voiceSearchEntry{
			choice: discord.AutocompleteChoiceString{
				Name:  clampChoiceName(fmt.Sprintf("%s — %s", v.Name, ojtLabel)),
				Value: encodeCrossEngineVoiceValue(speech.ProviderOpenJTalk, v.ID, 0),
			},
			nameLower: strings.ToLower(v.Name),
			idLower:   strings.ToLower(v.ID),
			provLower: ojtLabelLower,
			rawProv:   speech.ProviderOpenJTalk,
		})
	}

	b.voiceSearchMu.Lock()
	b.voiceSearchSynced = synced
	b.voiceSearchAt = now
	b.voiceSearchDef = def
	b.voiceSearchIdx = idx
	b.voiceSearchMu.Unlock()
	return def, idx
}

func (b *Bot) searchCrossEngineVoices(query string, limit int) []discord.AutocompleteChoice {
	if limit <= 0 || limit > 25 {
		limit = 25
	}
	def, idx := b.ensureVoiceSearchIndex()
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		if len(def) <= limit {
			return def
		}
		return def[:limit]
	}

	prefixMatches := make([]discord.AutocompleteChoice, 0, min(limit, 8))
	otherMatches := make([]discord.AutocompleteChoice, 0, min(limit, 8))

	for i := range idx {
		ent := &idx[i]
		if !strings.Contains(ent.nameLower, q) &&
			!strings.Contains(ent.idLower, q) &&
			!strings.Contains(ent.provLower, q) &&
			!strings.Contains(ent.rawProv, q) {
			continue
		}
		if strings.HasPrefix(ent.nameLower, q) || strings.HasPrefix(ent.idLower, q) {
			prefixMatches = append(prefixMatches, ent.choice)
			if len(prefixMatches) >= limit {
				return prefixMatches[:limit]
			}
		} else if len(prefixMatches)+len(otherMatches) < limit {
			otherMatches = append(otherMatches, ent.choice)
		}
	}

	need := limit - len(prefixMatches)
	if len(otherMatches) > need {
		otherMatches = otherMatches[:need]
	}
	return append(prefixMatches, otherMatches...)
}

func (b *Bot) parseCrossEngineVoiceSelection(raw string) (provider, voiceID string, styleID int, label string, err error) {
	return b.parseCrossEngineVoiceSelectionLocale(i18n.LocaleJA, raw)
}

func (b *Bot) parseCrossEngineVoiceSelectionLocale(loc i18n.Locale, raw string) (provider, voiceID string, styleID int, label string, err error) {
	m := i18n.Catalog(loc)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", 0, "", fmt.Errorf("%s", m.VoiceErrInputEmpty)
	}

	// 1. Explicit "<provider>:<id>" value produced by cross-engine autocomplete.
	if idx := strings.IndexByte(trimmed, ':'); idx > 0 {
		prefix := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
		rest := strings.TrimSpace(trimmed[idx+1:])
		if isValidProvider(prefix) {
			vID, sID, lbl, parseErr := b.parseVoiceSelection(loc, prefix, rest)
			if parseErr != nil {
				return "", "", 0, "", parseErr
			}
			return prefix, vID, sID, lbl, nil
		}
	}

	// 2. Strip optional " — <Provider>" suffix if pasted verbatim.
	clean := trimmed
	if sepIdx := strings.Index(clean, " — "); sepIdx > 0 {
		clean = strings.TrimSpace(clean[:sepIdx])
	}

	// 3. Exact Chibi-TTS / Open JTalk ID or display name.
	if v, ok := speech.LookupChibiVoice(clean); ok {
		return speech.ProviderChibi, v.ID, speech.DefaultStyleID, v.Name, nil
	}
	if v, ok := speech.LookupOpenJTalkVoice(clean); ok {
		return speech.ProviderOpenJTalk, v.ID, speech.DefaultStyleID, v.Name, nil
	}
	for _, v := range speech.ChibiVoices() {
		if strings.EqualFold(v.Name, clean) {
			return speech.ProviderChibi, v.ID, speech.DefaultStyleID, v.Name, nil
		}
	}
	for _, v := range speech.OpenJTalkVoices() {
		if strings.EqualFold(v.Name, clean) {
			return speech.ProviderOpenJTalk, v.ID, speech.DefaultStyleID, v.Name, nil
		}
	}

	// 4. VOICEVOX exact display name, speaker name (preferred style), or numeric style ID.
	for _, st := range b.catalog.All() {
		if strings.EqualFold(st.DisplayName(), clean) {
			return speech.ProviderVoicevox, "", st.ID, st.DisplayName(), nil
		}
	}
	for _, grp := range b.catalog.Speakers() {
		if strings.EqualFold(grp.SpeakerName, clean) {
			st := grp.PreferredStyle()
			return speech.ProviderVoicevox, "", st.ID, st.DisplayName(), nil
		}
	}
	if id, convErr := strconv.Atoi(clean); convErr == nil && id >= 0 {
		_, sID, lbl, parseErr := b.parseVoiceSelection(loc, speech.ProviderVoicevox, clean)
		if parseErr != nil {
			return "", "", 0, "", parseErr
		}
		return speech.ProviderVoicevox, "", sID, lbl, nil
	}

	return "", "", 0, "", fmt.Errorf(m.VoiceErrNotFoundFmt, trimmed)
}

func (b *Bot) onAutocomplete(e *events.AutocompleteInteractionCreate) {
	if err := guildguard.RequireGuild(e.GuildID()); err != nil {
		b.recordDMRejected(e.User().ID, "autocomplete")
		return
	}
	data := e.Data
	focused := data.Focused()
	query := strings.TrimSpace(focused.String())

	switch data.CommandName {
	case "voice":
		if focused.Name != "voice" {
			return
		}
		_ = e.AutocompleteResult(b.searchCrossEngineVoices(query, 25))

	case "settings":
		if focused.Name != "voice" {
			return
		}
		optProvider, _ := data.OptString("provider")
		guildID := ""
		if e.GuildID() != nil {
			guildID = e.GuildID().String()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		provider := b.resolveAutocompleteProvider(ctx, guildID, e.User().ID.String(), data.CommandName, optProvider)
		cancel()

		var choices []discord.AutocompleteChoice
		switch provider {
		case speech.ProviderVoicevox:
			for _, st := range b.catalog.Search(query, 25) {
				name := clampChoiceName(fmt.Sprintf("%s (ID: %d)", st.DisplayName(), st.ID))
				choices = append(choices, discord.AutocompleteChoiceString{
					Name:  name,
					Value: strconv.Itoa(st.ID),
				})
			}
		case speech.ProviderChibi:
			for _, v := range speech.SearchChibiVoices(query, 25) {
				choices = append(choices, discord.AutocompleteChoiceString{
					Name:  clampChoiceName(v.Name),
					Value: v.ID,
				})
			}
		default:
			for _, v := range speech.SearchOpenJTalkVoices(query, 25) {
				choices = append(choices, discord.AutocompleteChoiceString{
					Name:  clampChoiceName(v.Name),
					Value: v.ID,
				})
			}
		}
		_ = e.AutocompleteResult(choices)

	case "dict":
		if data.SubCommandName == nil || *data.SubCommandName != "remove" || focused.Name != "word" {
			return
		}
		if e.GuildID() == nil || b.store == nil {
			return
		}
		guildID := e.GuildID().String()
		canManage := hasManageGuild(e.Member())
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		choices := b.dictRemoveAutocompleteChoicesLocale(ctx, i18n.ResolveUserLocale(e.Locale()), guildID, query, canManage)
		cancel()
		_ = e.AutocompleteResult(choices)
	}
}

func (b *Bot) dictRemoveAutocompleteChoices(ctx context.Context, guildID, query string, canManage bool) []discord.AutocompleteChoice {
	return b.dictRemoveAutocompleteChoicesLocale(ctx, i18n.LocaleJA, guildID, query, canManage)
}

func (b *Bot) dictRemoveAutocompleteChoicesLocale(ctx context.Context, loc i18n.Locale, guildID, query string, canManage bool) []discord.AutocompleteChoice {
	if b.store == nil || guildID == "" {
		return nil
	}
	cfg, cfgErr := b.loadGuildSettings(ctx, guildID)
	if !canManage && (cfgErr != nil || !cfg.AllowMemberDict) {
		if cfgErr != nil {
			b.logger.Warn("failed to load guild settings for /dict remove autocomplete; failing closed",
				slog.String("guild_id", guildID),
				slog.Any("err", cfgErr),
			)
		}
		return nil
	}
	entries, err := b.dictCache.GetEntries(ctx, guildID)
	if err != nil {
		return nil
	}
	regexTag := i18n.Catalog(loc).DictAutocompleteRegexTag
	q := strings.ToLower(strings.TrimSpace(query))
	choices := make([]discord.AutocompleteChoice, 0, min(25, len(entries)))
	for i := range entries {
		item := &entries[i]
		if item.Entry.IsRegex && !canManage {
			continue
		}
		if q != "" &&
			!strings.Contains(item.PatternLower, q) &&
			!strings.Contains(item.ReplacementLower, q) &&
			!strings.Contains(item.IDTag, q) {
			continue
		}
		prefix := ""
		if item.Entry.IsRegex {
			prefix = regexTag
		}
		choices = append(choices, discord.AutocompleteChoiceString{
			Name:  clampChoiceName(prefix + fmt.Sprintf("%s → %s (%s)", item.Entry.Pattern, item.Entry.Replacement, item.IDTag)),
			Value: strconv.FormatInt(item.Entry.EntryID, 10),
		})
		if len(choices) >= 25 {
			break
		}
	}
	return choices
}
