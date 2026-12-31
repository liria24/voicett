package bot

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/liria24/voicett/internal/guildguard"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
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

// voiceSearchIndex caches the pre-lowercased cross-engine autocomplete index with a 30s TTL.
type voiceSearchIndex struct {
	mu       sync.RWMutex
	synced   bool
	builtAt  time.Time
	defaults []discord.AutocompleteChoice
	entries  []voiceSearchEntry
}

func newVoiceSearchIndex() *voiceSearchIndex {
	return &voiceSearchIndex{}
}

func (idx *voiceSearchIndex) Invalidate() {
	idx.mu.Lock()
	idx.defaults = nil
	idx.entries = nil
	idx.builtAt = time.Time{}
	idx.mu.Unlock()
}

func (idx *voiceSearchIndex) Ensure(catalog *speech.SpeakerCatalog, now time.Time) ([]discord.AutocompleteChoice, []voiceSearchEntry) {
	synced := catalog.IsSynced()
	idx.mu.RLock()
	if len(idx.entries) > 0 && idx.synced == synced && now.Sub(idx.builtAt) < 30*time.Second {
		def := idx.defaults
		entries := idx.entries
		idx.mu.RUnlock()
		return def, entries
	}
	idx.mu.RUnlock()

	vvLabel := ttsui.FormatProviderName(speech.ProviderVoicevox)
	vvLabelLower := strings.ToLower(vvLabel)
	chibiLabel := ttsui.FormatProviderName(speech.ProviderChibi)
	chibiLabelLower := strings.ToLower(chibiLabel)
	ojtLabel := ttsui.FormatProviderName(speech.ProviderOpenJTalk)
	ojtLabelLower := strings.ToLower(ojtLabel)

	groups := catalog.Speakers()
	def := make([]discord.AutocompleteChoice, 0, 25)
	vvLimit := min(13, len(groups))
	for i := 0; i < vvLimit && len(def) < 25; i++ {
		st := groups[i].PreferredStyle()
		def = append(def, discord.AutocompleteChoiceString{
			Name:  clampChoiceName(fmt.Sprintf("%s — %s", st.DisplayName(), vvLabel)),
			Value: encodeCrossEngineVoiceValue(speech.ProviderVoicevox, "", st.ID),
		})
	}
	appendDefault := func(provider, label, id, name string) {
		if len(def) >= 25 {
			return
		}
		def = append(def, discord.AutocompleteChoiceString{
			Name:  clampChoiceName(fmt.Sprintf("%s — %s", name, label)),
			Value: encodeCrossEngineVoiceValue(provider, id, 0),
		})
	}
	chibiVoices := speech.ChibiVoices()
	ojtVoices := speech.OpenJTalkVoices()
	for _, v := range chibiVoices {
		appendDefault(speech.ProviderChibi, chibiLabel, v.ID, v.Name)
	}
	for _, v := range ojtVoices {
		appendDefault(speech.ProviderOpenJTalk, ojtLabel, v.ID, v.Name)
	}

	allStyles := catalog.All()
	entries := make([]voiceSearchEntry, 0, len(allStyles)+len(chibiVoices)+len(ojtVoices))
	for _, st := range allStyles {
		dn := st.DisplayName()
		entries = append(entries, voiceSearchEntry{
			choice: discord.AutocompleteChoiceString{
				Name:  clampChoiceName(fmt.Sprintf("%s — %s", dn, vvLabel)),
				Value: encodeCrossEngineVoiceValue(speech.ProviderVoicevox, "", st.ID),
			},
			nameLower: strings.ToLower(dn),
			idLower:   strconv.Itoa(st.ID),
			provLower: vvLabelLower,
			rawProv:   speech.ProviderVoicevox,
		})
	}
	appendEntry := func(provider, label, labelLower, id, name string) {
		entries = append(entries, voiceSearchEntry{
			choice: discord.AutocompleteChoiceString{
				Name:  clampChoiceName(fmt.Sprintf("%s — %s", name, label)),
				Value: encodeCrossEngineVoiceValue(provider, id, 0),
			},
			nameLower: strings.ToLower(name),
			idLower:   strings.ToLower(id),
			provLower: labelLower,
			rawProv:   provider,
		})
	}
	for _, v := range chibiVoices {
		appendEntry(speech.ProviderChibi, chibiLabel, chibiLabelLower, v.ID, v.Name)
	}
	for _, v := range ojtVoices {
		appendEntry(speech.ProviderOpenJTalk, ojtLabel, ojtLabelLower, v.ID, v.Name)
	}

	idx.mu.Lock()
	idx.synced = synced
	idx.builtAt = now
	idx.defaults = def
	idx.entries = entries
	idx.mu.Unlock()
	return def, entries
}

func (b *Bot) invalidateVoiceSearchIndex() {
	b.voiceSearch.Invalidate()
}

func (b *Bot) searchCrossEngineVoices(query string, limit int) []discord.AutocompleteChoice {
	if limit <= 0 || limit > 25 {
		limit = 25
	}
	def, idx := b.voiceSearch.Ensure(b.catalog, b.nowFn())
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

func (b *Bot) parseCrossEngineVoiceSelection(loc i18n.Locale, raw string) (provider, voiceID string, styleID int, label string, err error) {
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
	if b.checkDiscordInteractionBan(e.GuildID(), e.User().ID, store.BanScopeTTS, "autocomplete") {
		_ = e.AutocompleteResult([]discord.AutocompleteChoice{})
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
		choices := b.dictRemoveAutocompleteChoices(ctx, i18n.ResolveUserLocale(e.Locale()), guildID, query, canManage)
		cancel()
		_ = e.AutocompleteResult(choices)
	}
}

func (b *Bot) dictRemoveAutocompleteChoices(ctx context.Context, loc i18n.Locale, guildID, query string, canManage bool) []discord.AutocompleteChoice {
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
