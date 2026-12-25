package guildprofile

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/discordx"
	"github.com/liria24/voicett/internal/i18n"
)

// HandlerConfig configures shared /profile slash command, component, and modal handling.
type HandlerConfig struct {
	Prefix          string
	BotDisplayName  string
	AccentColor     int
	AutoBio         func(i18n.Locale) string
	HTTPClient      *http.Client
	Logger          *slog.Logger
	ManageDeniedMsg func(i18n.Locale) string
}

// Handler encapsulates the shared guild-profile card, button, overflow reset, and modal flows.
type Handler struct {
	cfg HandlerConfig
}

// NewHandler creates a Handler with safe defaults.
func NewHandler(cfg HandlerConfig) *Handler {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Handler{cfg: cfg}
}

func (h *Handler) autoBio(loc i18n.Locale) string {
	if h.cfg.AutoBio == nil {
		return ""
	}
	return h.cfg.AutoBio(loc)
}

func (h *Handler) manageDeniedMsg(loc i18n.Locale) string {
	if h.cfg.ManageDeniedMsg != nil {
		if msg := h.cfg.ManageDeniedMsg(loc); msg != "" {
			return msg
		}
	}
	return i18n.Catalog(loc).ProfileManageDenied
}

func (h *Handler) buildCard(loc i18n.Locale, avatarURL, notice string) []discord.LayoutComponent {
	return BuildCardLocale(loc, h.cfg.Prefix, h.cfg.BotDisplayName, avatarURL, h.autoBio(loc), h.cfg.AccentColor, notice)
}

// HandleSlashCommand renders the ephemeral V2 profile management card when permitted.
func (h *Handler) HandleSlashCommand(e *events.ApplicationCommandInteractionCreate, canManage bool) {
	loc := i18n.ResolveUserLocale(e.Locale())
	if !canManage {
		discordx.ReplyEphemeral(e, h.cfg.Logger, h.manageDeniedMsg(loc))
		return
	}
	_ = e.CreateMessage(discord.NewMessageCreateV2(
		h.buildCard(loc, discordx.SelfAvatarURL(e.Client()), "")...,
	).WithEphemeral(true))
}

// HandleComponent handles edit/auto-bio/reset profile interactions and reports whether customID matched.
// Caller must pass a validated guildID and permission check.
func (h *Handler) HandleComponent(
	e *events.ComponentInteractionCreate,
	guildID snowflake.ID,
	customID string,
	canManage bool,
) bool {
	isEdit := customID == CustomIDEdit(h.cfg.Prefix)
	isAutoBio := customID == CustomIDAutoBio(h.cfg.Prefix)
	isReset := customID == CustomIDReset(h.cfg.Prefix)
	if !isEdit && !isAutoBio && !isReset {
		return false
	}
	loc := i18n.ResolveUserLocale(e.Locale())
	if !canManage {
		discordx.ReplyComponentEphemeral(e, h.cfg.Logger, h.manageDeniedMsg(loc))
		return true
	}
	if isEdit {
		// Modal-opening action: never call DeferUpdateMessage here.
		_ = e.Modal(BuildEditModalLocale(loc, h.cfg.Prefix))
		return true
	}
	if err := e.DeferUpdateMessage(); err != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		notice string
		err    error
		action string
	)
	if isAutoBio {
		action = "auto-bio"
		bio := h.autoBio(loc)
		notice, err = ApplyUpdateLocale(ctx, loc, e.Client().Rest, guildID, UpdateInput{Bio: &bio})
	} else {
		action = "reset"
		notice, err = ApplyResetLocale(ctx, loc, e.Client().Rest, guildID)
	}
	if err != nil {
		notice = "⚠️ " + err.Error()
	}
	if _, uErr := e.Client().Rest.UpdateInteractionResponse(
		e.ApplicationID(),
		e.Token(),
		discord.NewMessageUpdateV2(h.buildCard(loc, discordx.SelfAvatarURL(e.Client()), notice)...),
	); uErr != nil {
		h.cfg.Logger.Warn("failed to update profile card", slog.String("prefix", h.cfg.Prefix), slog.String("action", action), slog.Any("err", uErr))
	}
	return true
}

// HandleModalSubmit handles the profile edit modal submit interaction and reports whether customID matched.
func (h *Handler) HandleModalSubmit(
	e *events.ModalSubmitInteractionCreate,
	guildID snowflake.ID,
	canManage bool,
) bool {
	if e.Data.CustomID != CustomIDModal(h.cfg.Prefix) {
		return false
	}
	loc := i18n.ResolveUserLocale(e.Locale())
	if !canManage {
		discordx.ReplyModalEphemeral(e, h.cfg.Logger, h.manageDeniedMsg(loc))
		return true
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	notice, err := applyModalUpdateLocale(ctx, loc, e.Client().Rest, h.cfg.HTTPClient, guildID, e.Data)
	if err != nil {
		var parseErr *modalParseError
		if errors.As(err, &parseErr) {
			_, _ = e.Client().Rest.UpdateInteractionResponse(
				e.ApplicationID(),
				e.Token(),
				discord.NewMessageUpdate().WithContent("⚠️ "+parseErr.Error()),
			)
			return true
		}
		notice = "⚠️ " + err.Error()
	}
	_, _ = e.Client().Rest.UpdateInteractionResponse(
		e.ApplicationID(),
		e.Token(),
		discord.NewMessageUpdateV2(h.buildCard(loc, discordx.SelfAvatarURL(e.Client()), notice)...),
	)
	return true
}
