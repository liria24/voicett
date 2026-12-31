package testkit

import (
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestValidateComponentsV2CatchesViolations(t *testing.T) {
	t.Parallel()

	// Valid minimal V2 container passes.
	valid := []discord.LayoutComponent{
		discord.NewContainer(discord.NewTextDisplay("こんにちは")),
	}
	if err := ValidateComponentsV2(valid); err != nil {
		t.Fatalf("expected valid container to pass, got %v", err)
	}

	// TextDisplay total > 4000 runes must fail.
	overText := []discord.LayoutComponent{
		discord.NewContainer(discord.NewTextDisplay(strings.Repeat("あ", 4001))),
	}
	if err := ValidateComponentsV2(overText); err == nil {
		t.Fatal("expected >4000 rune TextDisplay to fail")
	}

	// Duplicate custom_id must fail.
	dupID := []discord.LayoutComponent{
		discord.NewActionRow(
			discord.NewPrimaryButton("A", "dup:id"),
			discord.NewSecondaryButton("B", "dup:id"),
		),
	}
	if err := ValidateComponentsV2(dupID); err == nil {
		t.Fatal("expected duplicate custom_id to fail")
	}

	// Forbidden internal token must fail (case-insensitively).
	leaked := []discord.LayoutComponent{
		discord.NewTextDisplay("requires manageguild permission"),
	}
	if err := ValidateComponentsV2(leaked); err == nil {
		t.Fatal("expected forbidden token to fail case-insensitively")
	}

	// CollapsibleItem with Markdown must fail.
	mdCollapsible := []discord.LayoutComponent{
		discord.NewCollapsible(
			discord.NewCollapsibleItem("**bold**", discord.NewTextDisplay("body")),
		),
	}
	if err := ValidateComponentsV2(mdCollapsible); err == nil {
		t.Fatal("expected Markdown in CollapsibleItem label to fail")
	}
}

func TestValidateModalV2CatchesViolations(t *testing.T) {
	t.Parallel()

	valid := discord.NewModalCreate("modal:ok", "設定",
		discord.NewLabel("エンジン", discord.NewRadioGroup("prov",
			discord.NewRadioGroupOption("a", "A").WithDefault(true),
			discord.NewRadioGroupOption("b", "B"),
		)),
	)
	if err := ValidateModalV2(valid); err != nil {
		t.Fatalf("expected valid modal to pass, got %v", err)
	}

	// RadioGroup with 2 defaults must fail.
	twoDefaults := discord.NewModalCreate("modal:bad", "設定",
		discord.NewLabel("エンジン", discord.NewRadioGroup("prov",
			discord.NewRadioGroupOption("a", "A").WithDefault(true),
			discord.NewRadioGroupOption("b", "B").WithDefault(true),
		)),
	)
	if err := ValidateModalV2(twoDefaults); err == nil {
		t.Fatal("expected radio group with 2 defaults to fail")
	}

	// Title > 45 runes must fail.
	longTitle := discord.NewModalCreate("modal:long", strings.Repeat("あ", 46),
		discord.NewLabel("入力", discord.NewShortTextInput("in")),
	)
	if err := ValidateModalV2(longTitle); err == nil {
		t.Fatal("expected >45 rune modal title to fail")
	}

	// Nil child component inside LabelComponent must fail.
	nilChild := discord.NewModalCreate("modal:nil", "設定",
		discord.LabelComponent{Label: "空ラベル"},
	)
	if err := ValidateModalV2(nilChild); err == nil {
		t.Fatal("expected nil label child component to fail")
	}
}
