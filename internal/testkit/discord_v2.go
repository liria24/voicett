package testkit

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
)

// DefaultForbiddenUserTokens lists internal implementation tokens and raw error patterns
// that must never leak into end-user Discord UI or i18n copy.
var DefaultForbiddenUserTokens = []string{
	"/usr/share/licenses/",
	"$0",
	"voicevox-go",
	"ManageGuild",
	"CHANGE_NICKNAME",
	"RE2",
	"%v",
	"dict:",
}

// V2CheckOptions configures Discord Components V2 / Modal V2 structural verification.
type V2CheckOptions struct {
	RequireNoSection   bool
	ForbiddenTokens    []string
	SkipForbiddenCheck bool
	MaxComponents      int
	MaxTextRunes       int
	MaxOverflowItems   int
}

func (o V2CheckOptions) withDefaults() V2CheckOptions {
	if o.MaxComponents <= 0 {
		o.MaxComponents = 40
	}
	if o.MaxTextRunes <= 0 {
		o.MaxTextRunes = 4000
	}
	if o.MaxOverflowItems <= 0 {
		o.MaxOverflowItems = 8
	}
	if !o.SkipForbiddenCheck && len(o.ForbiddenTokens) == 0 {
		o.ForbiddenTokens = DefaultForbiddenUserTokens
	}
	return o
}

// CollectCustomIDs walks a marshaled component/modal tree and returns every non-empty custom_id.
func CollectCustomIDs(tb testing.TB, comps any) []string {
	tb.Helper()
	raw, err := json.Marshal(comps)
	if err != nil {
		tb.Fatalf("marshal components: %v", err)
	}
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		tb.Fatalf("unmarshal components: %v", err)
	}
	var out []string
	var walk func(node any)
	walk = func(node any) {
		switch v := node.(type) {
		case []any:
			for _, elem := range v {
				walk(elem)
			}
		case map[string]any:
			if cid, ok := v["custom_id"].(string); ok && cid != "" {
				out = append(out, cid)
			}
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(root)
	return out
}

// ValidateComponentsV2 checks Discord Components V2 physical limits and returns an error on violation.
func ValidateComponentsV2(comps []discord.LayoutComponent, opts ...V2CheckOptions) error {
	var cfg V2CheckOptions
	if len(opts) > 0 {
		cfg = opts[0]
	}
	cfg = cfg.withDefaults()

	raw, err := json.Marshal(comps)
	if err != nil {
		return fmt.Errorf("marshal components: %w", err)
	}
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return fmt.Errorf("unmarshal components: %w", err)
	}

	var (
		total        int
		textRunes    int
		maxOverflow  int
		sectionCount int
		seenIDs      = make(map[string]struct{})
	)

	var walk func(node any) error
	walk = func(node any) error {
		switch v := node.(type) {
		case []any:
			for _, elem := range v {
				if err := walk(elem); err != nil {
					return err
				}
			}
		case map[string]any:
			if cid, ok := v["custom_id"].(string); ok && cid != "" {
				if utf8.RuneCountInString(cid) > 100 {
					return fmt.Errorf("custom_id exceeds 100 chars: %q", cid)
				}
				if _, dup := seenIDs[cid]; dup {
					return fmt.Errorf("duplicate component custom_id %q in message tree", cid)
				}
				seenIDs[cid] = struct{}{}
			}
			if tv, ok := v["type"].(float64); ok {
				cType := int(tv)
				total++
				switch cType {
				case int(discord.ComponentTypeTextDisplay):
					if content, ok := v["content"].(string); ok {
						textRunes += utf8.RuneCountInString(content)
					}
				case int(discord.ComponentTypeSection):
					sectionCount++
					if v["accessory"] == nil {
						return fmt.Errorf("Section must have non-nil accessory: %+v", v)
					}
					children, _ := v["components"].([]any)
					if len(children) < 1 || len(children) > 3 {
						return fmt.Errorf("Section must have 1..3 child components, got %d", len(children))
					}
				case int(discord.ComponentTypeActionRow):
					children, _ := v["components"].([]any)
					if len(children) == 0 {
						return fmt.Errorf("ActionRow must have at least 1 component")
					}
					btnCount := 0
					selectCount := 0
					for _, rawChild := range children {
						cm, ok := rawChild.(map[string]any)
						if !ok {
							continue
						}
						ct := int(asFloat(cm["type"]))
						if ct == int(discord.ComponentTypeButton) {
							btnCount++
						} else if ct == int(discord.ComponentTypeStringSelectMenu) {
							selectCount++
						}
					}
					if btnCount > 5 {
						return fmt.Errorf("ActionRow exceeds 5 buttons: %d", btnCount)
					}
					if selectCount > 1 || (selectCount > 0 && btnCount > 0) {
						return fmt.Errorf("ActionRow cannot mix select menus with other components (selects=%d buttons=%d)", selectCount, btnCount)
					}
				case int(discord.ComponentTypeButton):
					if lbl, ok := v["label"].(string); ok && utf8.RuneCountInString(lbl) > 80 {
						return fmt.Errorf("Button label exceeds 80 runes: %q", lbl)
					}
					if u, ok := v["url"].(string); ok && len(u) > 512 {
						return fmt.Errorf("Button link URL exceeds 512 bytes: len=%d", len(u))
					}
				case int(discord.ComponentTypeStringSelectMenu):
					if err := validateStringSelectMap(v); err != nil {
						return err
					}
				case int(discord.ComponentTypeCollapsible):
					items, _ := v["items"].([]any)
					for _, rawIt := range items {
						it, ok := rawIt.(map[string]any)
						if !ok {
							continue
						}
						lbl, ok := it["label"].(string)
						if !ok || strings.TrimSpace(lbl) == "" {
							return fmt.Errorf("CollapsibleItem missing required label: %+v", it)
						}
						if err := validatePlainCollapsibleField("label", lbl); err != nil {
							return err
						}
						if desc, ok := it["description"].(string); ok && desc != "" {
							if err := validatePlainCollapsibleField("description", desc); err != nil {
								return err
							}
						}
					}
				case int(discord.ComponentTypeOverflowMenu):
					items := 0
					if groups, ok := v["groups"].([]any); ok {
						for _, g := range groups {
							gm, ok := g.(map[string]any)
							if !ok {
								continue
							}
							if gc, ok := gm["components"].([]any); ok {
								items += len(gc)
								for _, rawItem := range gc {
									im, ok := rawItem.(map[string]any)
									if !ok {
										continue
									}
									if lbl, ok := im["label"].(string); ok && utf8.RuneCountInString(lbl) > 100 {
										return fmt.Errorf("MenuActionItem label exceeds 100 runes: %q", lbl)
									}
									if desc, ok := im["description"].(string); ok && utf8.RuneCountInString(desc) > 100 {
										return fmt.Errorf("MenuActionItem description exceeds 100 runes: %q", desc)
									}
								}
							}
						}
					}
					if items > maxOverflow {
						maxOverflow = items
					}
				}
			}
			for _, child := range v {
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root); err != nil {
		return err
	}
	if total < 1 || total > cfg.MaxComponents {
		return fmt.Errorf("component count %d outside 1..%d", total, cfg.MaxComponents)
	}
	if maxOverflow > cfg.MaxOverflowItems {
		return fmt.Errorf("overflow menu item count %d exceeds %d", maxOverflow, cfg.MaxOverflowItems)
	}
	if textRunes > cfg.MaxTextRunes {
		return fmt.Errorf("total TextDisplay length %d runes exceeds %d", textRunes, cfg.MaxTextRunes)
	}
	if cfg.RequireNoSection && sectionCount > 0 {
		return fmt.Errorf("expected no Section components when avatar is empty, found %d", sectionCount)
	}
	if !cfg.SkipForbiddenCheck {
		if tok, ok := findForbiddenVisibleText(root, cfg.ForbiddenTokens); ok {
			return fmt.Errorf("components expose forbidden internal token %q", tok)
		}
	}
	return nil
}

// AssertComponentsV2 asserts Discord Components V2 structural invariants.
func AssertComponentsV2(tb testing.TB, comps []discord.LayoutComponent, opts ...V2CheckOptions) {
	tb.Helper()
	if err := ValidateComponentsV2(comps, opts...); err != nil {
		tb.Fatal(err)
	}
}

// AssertMessageCreateV2 verifies a V2 message never mixes content/embeds and meets all V2 constraints.
func AssertMessageCreateV2(tb testing.TB, msg discord.MessageCreate, expectEphemeral bool, opts ...V2CheckOptions) {
	tb.Helper()
	if !msg.Flags.Has(discord.MessageFlagIsComponentsV2) {
		tb.Fatalf("expected MessageFlagIsComponentsV2, got flags=%v", msg.Flags)
	}
	if expectEphemeral && !msg.Flags.Has(discord.MessageFlagEphemeral) {
		tb.Fatalf("expected MessageFlagEphemeral, got flags=%v", msg.Flags)
	}
	if !expectEphemeral && msg.Flags.Has(discord.MessageFlagEphemeral) {
		tb.Fatalf("expected public message without MessageFlagEphemeral, got flags=%v", msg.Flags)
	}
	if msg.Content != "" || len(msg.Embeds) != 0 {
		tb.Fatalf("IS_COMPONENTS_V2 message must not set content or embeds (content=%q embeds=%d)", msg.Content, len(msg.Embeds))
	}
	AssertComponentsV2(tb, msg.Components, opts...)
}

// ValidateModalV2 checks all Discord Modal V2 limits across TextInput, RadioGroup, CheckboxGroup,
// Checkbox, StringSelectMenu, and FileUpload children.
func ValidateModalV2(modal discord.ModalCreate, opts ...V2CheckOptions) error {
	var cfg V2CheckOptions
	if len(opts) > 0 {
		cfg = opts[0]
	}
	cfg = cfg.withDefaults()

	if strings.TrimSpace(modal.CustomID) == "" || utf8.RuneCountInString(modal.CustomID) > 100 {
		return fmt.Errorf("modal custom_id must be 1..100 chars: %q", modal.CustomID)
	}
	if n := utf8.RuneCountInString(modal.Title); n < 1 || n > 45 {
		return fmt.Errorf("modal %s title must be 1..45 runes: %q (%d)", modal.CustomID, modal.Title, n)
	}
	if len(modal.Components) < 1 || len(modal.Components) > 5 {
		return fmt.Errorf("modal %s must have 1..5 top-level labels, got %d", modal.CustomID, len(modal.Components))
	}

	childIDs := make(map[string]struct{}, len(modal.Components))
	recordChildID := func(cid string) error {
		if strings.TrimSpace(cid) == "" || utf8.RuneCountInString(cid) > 100 {
			return fmt.Errorf("modal %s child custom_id must be 1..100 chars: %q", modal.CustomID, cid)
		}
		if _, dup := childIDs[cid]; dup {
			return fmt.Errorf("modal %s duplicate child custom_id %q", modal.CustomID, cid)
		}
		childIDs[cid] = struct{}{}
		return nil
	}

	for _, comp := range modal.Components {
		lbl, ok := comp.(discord.LabelComponent)
		if !ok {
			return fmt.Errorf("modal %s top-level component must be LabelComponent, got %T", modal.CustomID, comp)
		}
		if n := utf8.RuneCountInString(lbl.Label); n < 1 || n > 45 {
			return fmt.Errorf("modal %s label must be 1..45 runes: %q (%d)", modal.CustomID, lbl.Label, n)
		}
		if n := utf8.RuneCountInString(lbl.Description); n > 100 {
			return fmt.Errorf("modal %s label description exceeds 100 runes: %q (%d)", modal.CustomID, lbl.Description, n)
		}
		if lbl.Component == nil {
			return fmt.Errorf("modal %s label %q has nil child component", modal.CustomID, lbl.Label)
		}
		switch child := lbl.Component.(type) {
		case discord.TextInputComponent:
			if err := recordChildID(child.CustomID); err != nil {
				return err
			}
			if utf8.RuneCountInString(child.Placeholder) > 100 {
				return fmt.Errorf("modal %s text input placeholder exceeds 100 runes: %q", modal.CustomID, child.Placeholder)
			}
			if child.MinLength != nil && (*child.MinLength < 0 || *child.MinLength > 4000) {
				return fmt.Errorf("modal %s text input min_length out of 0..4000: %d", modal.CustomID, *child.MinLength)
			}
			if child.MaxLength < 0 || child.MaxLength > 4000 {
				return fmt.Errorf("modal %s text input max_length out of 0..4000: %d", modal.CustomID, child.MaxLength)
			}
			if child.MinLength != nil && child.MaxLength > 0 && *child.MinLength > child.MaxLength {
				return fmt.Errorf("modal %s text input min_length (%d) > max_length (%d)", modal.CustomID, *child.MinLength, child.MaxLength)
			}
			if child.MaxLength > 0 && utf8.RuneCountInString(child.Value) > child.MaxLength {
				return fmt.Errorf("modal %s text input value exceeds max_length %d", modal.CustomID, child.MaxLength)
			}
		case discord.RadioGroupComponent:
			if err := recordChildID(child.CustomID); err != nil {
				return err
			}
			if len(child.Options) < 2 || len(child.Options) > 10 {
				return fmt.Errorf("modal %s radio group %s must have 2..10 options, got %d", modal.CustomID, child.CustomID, len(child.Options))
			}
			seenVals := make(map[string]struct{}, len(child.Options))
			defaults := 0
			for _, o := range child.Options {
				if utf8.RuneCountInString(o.Value) < 1 || utf8.RuneCountInString(o.Value) > 100 {
					return fmt.Errorf("modal %s radio option value invalid: %q", modal.CustomID, o.Value)
				}
				if utf8.RuneCountInString(o.Label) < 1 || utf8.RuneCountInString(o.Label) > 100 {
					return fmt.Errorf("modal %s radio option label invalid: %q", modal.CustomID, o.Label)
				}
				if utf8.RuneCountInString(o.Description) > 100 {
					return fmt.Errorf("modal %s radio option description exceeds 100 runes: %q", modal.CustomID, o.Description)
				}
				if _, dup := seenVals[o.Value]; dup {
					return fmt.Errorf("modal %s duplicate radio option value %q", modal.CustomID, o.Value)
				}
				seenVals[o.Value] = struct{}{}
				if o.Default {
					defaults++
				}
			}
			if defaults > 1 {
				return fmt.Errorf("modal %s radio group %s has %d default options (max 1)", modal.CustomID, child.CustomID, defaults)
			}
		case discord.CheckboxGroupComponent:
			if err := recordChildID(child.CustomID); err != nil {
				return err
			}
			if len(child.Options) < 1 || len(child.Options) > 10 {
				return fmt.Errorf("modal %s checkbox group %s must have 1..10 options, got %d", modal.CustomID, child.CustomID, len(child.Options))
			}
			seenVals := make(map[string]struct{}, len(child.Options))
			for _, o := range child.Options {
				if utf8.RuneCountInString(o.Value) < 1 || utf8.RuneCountInString(o.Value) > 100 {
					return fmt.Errorf("modal %s checkbox option value invalid: %q", modal.CustomID, o.Value)
				}
				if utf8.RuneCountInString(o.Label) < 1 || utf8.RuneCountInString(o.Label) > 100 {
					return fmt.Errorf("modal %s checkbox option label invalid: %q", modal.CustomID, o.Label)
				}
				if utf8.RuneCountInString(o.Description) > 100 {
					return fmt.Errorf("modal %s checkbox option description exceeds 100 runes: %q", modal.CustomID, o.Description)
				}
				if _, dup := seenVals[o.Value]; dup {
					return fmt.Errorf("modal %s duplicate checkbox option value %q", modal.CustomID, o.Value)
				}
				seenVals[o.Value] = struct{}{}
			}
		case discord.CheckboxComponent:
			if err := recordChildID(child.CustomID); err != nil {
				return err
			}
		case discord.StringSelectMenuComponent:
			if err := recordChildID(child.CustomID); err != nil {
				return err
			}
			if utf8.RuneCountInString(child.Placeholder) > 150 {
				return fmt.Errorf("modal %s string select placeholder exceeds 150 runes: %q", modal.CustomID, child.Placeholder)
			}
			if len(child.Options) < 1 || len(child.Options) > 25 {
				return fmt.Errorf("modal %s string select %s must have 1..25 options, got %d", modal.CustomID, child.CustomID, len(child.Options))
			}
			seenVals := make(map[string]struct{}, len(child.Options))
			for _, o := range child.Options {
				if utf8.RuneCountInString(o.Value) < 1 || utf8.RuneCountInString(o.Value) > 100 {
					return fmt.Errorf("modal %s select option value invalid: %q", modal.CustomID, o.Value)
				}
				if utf8.RuneCountInString(o.Label) < 1 || utf8.RuneCountInString(o.Label) > 100 {
					return fmt.Errorf("modal %s select option label invalid: %q", modal.CustomID, o.Label)
				}
				if utf8.RuneCountInString(o.Description) > 100 {
					return fmt.Errorf("modal %s select option description exceeds 100 runes: %q", modal.CustomID, o.Description)
				}
				if _, dup := seenVals[o.Value]; dup {
					return fmt.Errorf("modal %s duplicate select option value %q", modal.CustomID, o.Value)
				}
				seenVals[o.Value] = struct{}{}
			}
		case discord.FileUploadComponent:
			if err := recordChildID(child.CustomID); err != nil {
				return err
			}
			if child.MaxValues < 0 || child.MaxValues > 10 {
				return fmt.Errorf("modal %s file upload max_values out of 0..10: %d", modal.CustomID, child.MaxValues)
			}
			if len(child.FileTypes) > 10 {
				return fmt.Errorf("modal %s file upload file_types exceeds 10: %d", modal.CustomID, len(child.FileTypes))
			}
		}
	}

	if !cfg.SkipForbiddenCheck {
		raw, err := json.Marshal(modal)
		if err != nil {
			return fmt.Errorf("marshal modal %s: %w", modal.CustomID, err)
		}
		var root any
		if err := json.Unmarshal(raw, &root); err != nil {
			return fmt.Errorf("unmarshal modal %s: %w", modal.CustomID, err)
		}
		if tok, ok := findForbiddenVisibleText(root, cfg.ForbiddenTokens); ok {
			return fmt.Errorf("modal %s exposes forbidden internal token %q", modal.CustomID, tok)
		}
	}
	return nil
}

func findForbiddenVisibleText(node any, tokens []string) (string, bool) {
	lowerTokens := make([]string, len(tokens))
	for i, tok := range tokens {
		lowerTokens[i] = strings.ToLower(tok)
	}
	var found string
	var walk func(any) bool
	walk = func(n any) bool {
		switch v := n.(type) {
		case []any:
			for _, elem := range v {
				if walk(elem) {
					return true
				}
			}
		case map[string]any:
			for _, key := range []string{"content", "label", "description", "placeholder", "title"} {
				if s, ok := v[key].(string); ok && s != "" {
					lowerS := strings.ToLower(s)
					for i, tok := range lowerTokens {
						if tok != "" && strings.Contains(lowerS, tok) {
							found = tokens[i]
							return true
						}
					}
				}
			}
			for _, child := range v {
				if walk(child) {
					return true
				}
			}
		}
		return false
	}
	if walk(node) {
		return found, true
	}
	return "", false
}

// AssertModalV2 asserts Discord Modal V2 structural invariants.
func AssertModalV2(tb testing.TB, modal discord.ModalCreate, opts ...V2CheckOptions) {
	tb.Helper()
	if err := ValidateModalV2(modal, opts...); err != nil {
		tb.Fatal(err)
	}
}

func validatePlainCollapsibleField(name, s string) error {
	if utf8.RuneCountInString(s) > 100 {
		return fmt.Errorf("CollapsibleItem %s exceeds 100 runes: %q", name, s)
	}
	if strings.ContainsAny(s, "\n\r") {
		return fmt.Errorf("CollapsibleItem %s must be single-line plain text: %q", name, s)
	}
	for _, md := range []string{"**", "```", "`", "](", "### ", "## ", "# "} {
		if strings.Contains(s, md) {
			return fmt.Errorf("CollapsibleItem %s must be plain text without Markdown (%q): %q", name, md, s)
		}
	}
	return nil
}

func validateStringSelectMap(v map[string]any) error {
	if ph, ok := v["placeholder"].(string); ok && utf8.RuneCountInString(ph) > 150 {
		return fmt.Errorf("StringSelectMenu placeholder exceeds 150 runes: %q", ph)
	}
	opts, _ := v["options"].([]any)
	if len(opts) < 1 || len(opts) > 25 {
		return fmt.Errorf("StringSelectMenu must have 1..25 options, got %d", len(opts))
	}
	seenVals := make(map[string]struct{}, len(opts))
	for _, rawOpt := range opts {
		om, ok := rawOpt.(map[string]any)
		if !ok {
			continue
		}
		val, _ := om["value"].(string)
		lbl, _ := om["label"].(string)
		desc, _ := om["description"].(string)
		if utf8.RuneCountInString(val) < 1 || utf8.RuneCountInString(val) > 100 {
			return fmt.Errorf("StringSelectMenu option value invalid: %q", val)
		}
		if utf8.RuneCountInString(lbl) < 1 || utf8.RuneCountInString(lbl) > 100 {
			return fmt.Errorf("StringSelectMenu option label invalid: %q", lbl)
		}
		if utf8.RuneCountInString(desc) > 100 {
			return fmt.Errorf("StringSelectMenu option description exceeds 100 runes: %q", desc)
		}
		if _, dup := seenVals[val]; dup {
			return fmt.Errorf("StringSelectMenu duplicate option value %q", val)
		}
		seenVals[val] = struct{}{}
	}
	return nil
}

func asFloat(v any) float64 {
	f, _ := v.(float64)
	return f
}
