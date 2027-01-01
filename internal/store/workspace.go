package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"
)

const (
	// DiscordWorkspacePrefix namespaces legacy Discord guild_id rows in the unified workspace layer.
	DiscordWorkspacePrefix = "discord:"

	WorkspaceKindDiscordGuild  = "discord_guild"
	WorkspaceKindStreamChannel = "stream_channel"
	WorkspaceKindHybrid        = "hybrid"

	StreamStatusIdle   = "idle"
	StreamStatusActive = "active"
	StreamStatusPaused = "paused"

	SpeakerModeFixed      = "fixed"
	SpeakerModeRoleTiered = "role_tiered"

	DefaultYouTubeDailyQuotaBudget = 10000
)

var (
	// ErrWorkspaceNotFound is returned by atomic workspace mutations when the target workspace does not exist.
	ErrWorkspaceNotFound = errors.New("workspace not found")
	// ErrWorkspaceForbidden is returned by atomic workspace mutations when the actor does not own the workspace or conflicting source.
	ErrWorkspaceForbidden = errors.New("workspace forbidden")
	// ErrWorkspaceConflict is returned when an enabled external source binding is already bound to another workspace owned by the same actor.
	ErrWorkspaceConflict = errors.New("workspace conflict")
	// ErrWorkspaceQuotaExceeded is returned when an atomic create/upsert would exceed per-owner or per-workspace limits.
	ErrWorkspaceQuotaExceeded = errors.New("workspace quota exceeded")
)

// Workspace represents a platform-agnostic reading configuration unit (Discord guild, livestream channel, or hybrid).
type Workspace struct {
	WorkspaceID     string
	Name            string
	Kind            string
	OwnerAccountID  string
	DefaultProvider string
	DefaultVoiceID  string
	DefaultStyleID  int
	SpeedScale      float64
	VolumePercent   int
	MaxChars        int
	Locale          string
	PolicyJSON      string
	UpdatedAt       time.Time
}

// WorkspaceBinding connects an external platform identity (Discord guild, Twitch broadcaster, YouTube channel)
// to a Workspace with a specific role ("control", "source", "sink").
type WorkspaceBinding struct {
	BindingID   int64
	WorkspaceID string
	Platform    string
	ExternalID  string
	Role        string
	Enabled     bool
	ConfigJSON  string
	UpdatedAt   time.Time
}

// StreamSession represents an OBS Browser Source / livestream reading session bound to a Workspace.
type StreamSession struct {
	SessionID          string
	WorkspaceID        string
	OBSTokenHash       string
	Status             string
	SpeakerMode        string
	RoleVoicesJSON     string
	CaptionEnabled     bool
	CreditBadgeEnabled bool
	LastConnectedAt    time.Time
	UpdatedAt          time.Time
}

// ActorVoicePref stores per-actor voice overrides across platforms ("discord", "twitch", "youtube").
type ActorVoicePref struct {
	WorkspaceID     string
	ActorPlatform   string
	ActorExternalID string
	Provider        string
	VoiceID         string
	StyleID         int
	SpeedScale      float64
	PitchScale      float64
	AlphaScale      *float64
	IsAuto          bool
	UpdatedAt       time.Time
}

// WorkspaceDictEntry stores a reading dictionary entry scoped to a WorkspaceID.
type WorkspaceDictEntry struct {
	WorkspaceID string
	EntryID     int64
	Pattern     string
	IsRegex     bool
	Replacement string
	Priority    int
	CreatedBy   string
	UpdatedAt   time.Time
}

// YouTubeQuotaDay records daily YouTube Data API v3 unit usage aligned to America/Los_Angeles (PT).
type YouTubeQuotaDay struct {
	DayPT       string
	UnitsUsed   int
	DailyBudget int
	UpdatedAt   time.Time
}

// DiscordWorkspaceID returns the canonical workspace ID ("discord:<guildID>") for a Discord guild.
func DiscordWorkspaceID(guildID string) string {
	return DiscordWorkspacePrefix + strings.TrimSpace(guildID)
}

// ParseDiscordWorkspaceID extracts the raw guild ID if workspaceID uses the "discord:" namespace.
func ParseDiscordWorkspaceID(workspaceID string) (string, bool) {
	if !strings.HasPrefix(workspaceID, DiscordWorkspacePrefix) {
		return "", false
	}
	gid := strings.TrimSpace(strings.TrimPrefix(workspaceID, DiscordWorkspacePrefix))
	if gid == "" {
		return "", false
	}
	return gid, true
}

func normalizeWorkspace(ws *Workspace) {
	ws.Name = strings.TrimSpace(ws.Name)
	ws.Kind = cmp.Or(strings.TrimSpace(ws.Kind), WorkspaceKindStreamChannel)
	ws.DefaultProvider = cmp.Or(strings.TrimSpace(ws.DefaultProvider), "voicevox")
	ws.DefaultVoiceID = cmp.Or(strings.TrimSpace(ws.DefaultVoiceID), "mei_normal")
	if ws.DefaultStyleID < 0 {
		ws.DefaultStyleID = 3
	}
	if ws.SpeedScale <= 0 {
		if ws.Kind == WorkspaceKindDiscordGuild {
			ws.SpeedScale = 1.0
		} else {
			ws.SpeedScale = 1.15
		}
	}
	if ws.VolumePercent <= 0 {
		ws.VolumePercent = 100
	}
	if ws.MaxChars <= 0 {
		if ws.Kind == WorkspaceKindDiscordGuild {
			ws.MaxChars = 90
		} else {
			ws.MaxChars = 60
		}
	}
	if ws.Locale == "" {
		if ws.Kind != WorkspaceKindDiscordGuild {
			ws.Locale = "ja"
		}
	} else {
		ws.Locale = normalizeGuildLocale(ws.Locale)
	}
	ws.PolicyJSON = cmp.Or(strings.TrimSpace(ws.PolicyJSON), "{}")
}

func defaultWorkspace(workspaceID string) Workspace {
	ws := Workspace{
		WorkspaceID:     workspaceID,
		Kind:            WorkspaceKindStreamChannel,
		DefaultProvider: "voicevox",
		DefaultVoiceID:  "mei_normal",
		DefaultStyleID:  3,
		SpeedScale:      1.15,
		VolumePercent:   100,
		MaxChars:        60,
		Locale:          "ja",
		PolicyJSON:      "{}",
	}
	return ws
}

// GetWorkspace loads a workspace with transparent Dual-Read for "discord:<guild_id>" workspaces
// backed by legacy guild_settings without mutating existing Discord tables.
func (s *Store) GetWorkspace(ctx context.Context, workspaceID string) (Workspace, bool, error) {
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" {
		return Workspace{}, false, nil
	}
	if guildID, ok := ParseDiscordWorkspaceID(workspaceID); ok {
		gs, err := s.GetGuildSettings(ctx, guildID)
		if err != nil {
			return Workspace{}, false, err
		}
		return Workspace{
			WorkspaceID:     workspaceID,
			Kind:            WorkspaceKindDiscordGuild,
			DefaultProvider: gs.DefaultProvider,
			DefaultVoiceID:  gs.DefaultVoiceID,
			DefaultStyleID:  gs.StyleID,
			SpeedScale:      gs.SpeedScale,
			VolumePercent:   gs.VolumePercent,
			MaxChars:        gs.MaxChars,
			Locale:          gs.Locale,
			PolicyJSON:      "{}",
			UpdatedAt:       gs.UpdatedAt,
		}, !gs.UpdatedAt.IsZero(), nil
	}

	var ws Workspace
	var updatedAt int64
	err := s.main.reader.QueryRowContext(ctx,
		`SELECT workspace_id, name, kind, owner_account_id, default_provider, default_voice_id,
		        default_style_id, speed_scale, volume_percent, max_chars, locale, policy_json, updated_at
		 FROM workspaces
		 WHERE workspace_id = ?;`,
		workspaceID,
	).Scan(
		&ws.WorkspaceID, &ws.Name, &ws.Kind, &ws.OwnerAccountID, &ws.DefaultProvider, &ws.DefaultVoiceID,
		&ws.DefaultStyleID, &ws.SpeedScale, &ws.VolumePercent, &ws.MaxChars, &ws.Locale, &ws.PolicyJSON, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultWorkspace(workspaceID), false, nil
	}
	if err != nil {
		return Workspace{}, false, fmt.Errorf("get workspace: %w", err)
	}
	normalizeWorkspace(&ws)
	ws.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return ws, true, nil
}

// UpsertWorkspace inserts or updates a non-Discord workspace row (or delegates discord:<guild_id>
// back to guild_settings inside a single IMMEDIATE transaction to maintain zero split-brain during dual-read).
func (s *Store) UpsertWorkspace(ctx context.Context, ws Workspace) error {
	ws.WorkspaceID = strings.TrimSpace(ws.WorkspaceID)
	if ws.WorkspaceID == "" {
		return errors.New("upsert workspace: empty workspace_id")
	}
	if guildID, ok := ParseDiscordWorkspaceID(ws.WorkspaceID); ok {
		now := ws.UpdatedAt
		if now.IsZero() {
			now = time.Now().UTC()
		}
		return withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
			existing := GuildSettings{
				GuildID:             guildID,
				DefaultProvider:     "voicevox",
				DefaultVoiceID:      "mei_normal",
				AutoAssignVoice:     false,
				StyleID:             3,
				SpeedScale:          1.0,
				VolumePercent:       100,
				MaxChars:            90,
				AutoReadTextInVoice: true,
				ReadVCMembersOnly:   false,
				AllowMemberDict:     true,
				Locale:              "",
			}
			var autoRead, autoAssign, readVCMembersOnly, allowMemberDict int
			var updatedAt int64
			err := tx.QueryRowContext(ctx,
				`SELECT guild_id, default_provider, default_voice_id, auto_assign_voice,
				        style_id, speed_scale, volume_percent, max_chars, auto_read_text_in_voice,
				        read_vc_members_only, allow_member_dict, locale, updated_at
				 FROM guild_settings
				 WHERE guild_id = ?;`,
				guildID,
			).Scan(
				&existing.GuildID, &existing.DefaultProvider, &existing.DefaultVoiceID, &autoAssign,
				&existing.StyleID, &existing.SpeedScale, &existing.VolumePercent, &existing.MaxChars, &autoRead,
				&readVCMembersOnly, &allowMemberDict, &existing.Locale, &updatedAt,
			)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("load guild settings for workspace upsert: %w", err)
			}
			if err == nil {
				existing.AutoAssignVoice = autoAssign != 0
				existing.AutoReadTextInVoice = autoRead != 0
				existing.ReadVCMembersOnly = readVCMembersOnly != 0
				existing.AllowMemberDict = allowMemberDict != 0
			}
			existing.DefaultProvider = cmp.Or(strings.TrimSpace(ws.DefaultProvider), existing.DefaultProvider)
			existing.DefaultVoiceID = cmp.Or(strings.TrimSpace(ws.DefaultVoiceID), existing.DefaultVoiceID)
			if ws.DefaultStyleID >= 0 {
				existing.StyleID = ws.DefaultStyleID
			}
			if ws.SpeedScale > 0 {
				existing.SpeedScale = ws.SpeedScale
			}
			if ws.VolumePercent > 0 {
				existing.VolumePercent = ws.VolumePercent
			}
			if ws.MaxChars > 0 {
				existing.MaxChars = ws.MaxChars
			}
			switch strings.ToLower(strings.TrimSpace(ws.Locale)) {
			case "auto":
				existing.Locale = ""
			case "":
				// Preserve existing guild locale when omitted on partial update.
			default:
				existing.Locale = normalizeGuildLocale(ws.Locale)
			}
			normalizeGuildSettings(&existing)
			_, err = tx.ExecContext(ctx,
				`INSERT INTO guild_settings
				   (guild_id, default_provider, default_voice_id, auto_assign_voice,
				    style_id, speed_scale, volume_percent, max_chars, auto_read_text_in_voice,
				    read_vc_members_only, allow_member_dict, locale, updated_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				 ON CONFLICT(guild_id) DO UPDATE SET
				   default_provider = excluded.default_provider,
				   default_voice_id = excluded.default_voice_id,
				   auto_assign_voice = excluded.auto_assign_voice,
				   style_id = excluded.style_id,
				   speed_scale = excluded.speed_scale,
				   volume_percent = excluded.volume_percent,
				   max_chars = excluded.max_chars,
				   auto_read_text_in_voice = excluded.auto_read_text_in_voice,
				   read_vc_members_only = excluded.read_vc_members_only,
				   allow_member_dict = excluded.allow_member_dict,
				   locale = excluded.locale,
				   updated_at = excluded.updated_at;`,
				existing.GuildID, existing.DefaultProvider, existing.DefaultVoiceID, boolToInt(existing.AutoAssignVoice),
				existing.StyleID, existing.SpeedScale, existing.VolumePercent, existing.MaxChars, boolToInt(existing.AutoReadTextInVoice),
				boolToInt(existing.ReadVCMembersOnly), boolToInt(existing.AllowMemberDict), existing.Locale, now.Unix(),
			)
			return err
		})
	}

	now := ws.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	normalizeWorkspace(&ws)
	return withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO workspaces
			   (workspace_id, name, kind, owner_account_id, default_provider, default_voice_id,
			    default_style_id, speed_scale, volume_percent, max_chars, locale, policy_json, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(workspace_id) DO UPDATE SET
			   name = excluded.name,
			   kind = excluded.kind,
			   owner_account_id = excluded.owner_account_id,
			   default_provider = excluded.default_provider,
			   default_voice_id = excluded.default_voice_id,
			   default_style_id = excluded.default_style_id,
			   speed_scale = excluded.speed_scale,
			   volume_percent = excluded.volume_percent,
			   max_chars = excluded.max_chars,
			   locale = excluded.locale,
			   policy_json = excluded.policy_json,
			   updated_at = excluded.updated_at;`,
			ws.WorkspaceID, ws.Name, ws.Kind, ws.OwnerAccountID, ws.DefaultProvider, ws.DefaultVoiceID,
			ws.DefaultStyleID, ws.SpeedScale, ws.VolumePercent, ws.MaxChars, ws.Locale, ws.PolicyJSON, now.Unix(),
		)
		return err
	})
}

func verifyOwnedWorkspaceTx(ctx context.Context, tx *sql.Tx, workspaceID, ownerAccountID string) error {
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT owner_account_id FROM workspaces WHERE workspace_id = ?;`, workspaceID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrWorkspaceNotFound
	}
	if err != nil {
		return err
	}
	if ownerAccountID == "" || owner == "" || owner != ownerAccountID {
		return ErrWorkspaceForbidden
	}
	return nil
}

// CreateWorkspaceAtomic enforces per-owner workspace quota and inserts ws inside a single IMMEDIATE transaction.
func (s *Store) CreateWorkspaceAtomic(ctx context.Context, ws Workspace, maxPerOwner int) error {
	ws.WorkspaceID = strings.TrimSpace(ws.WorkspaceID)
	ws.OwnerAccountID = strings.TrimSpace(ws.OwnerAccountID)
	if ws.WorkspaceID == "" || strings.HasPrefix(ws.WorkspaceID, DiscordWorkspacePrefix) {
		return errors.New("create workspace: invalid workspace_id")
	}
	if ws.OwnerAccountID == "" {
		return ErrWorkspaceForbidden
	}
	now := ws.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	normalizeWorkspace(&ws)
	return withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		if maxPerOwner > 0 {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspaces WHERE owner_account_id = ?;`, ws.OwnerAccountID).Scan(&count); err != nil {
				return err
			}
			if count >= maxPerOwner {
				return ErrWorkspaceQuotaExceeded
			}
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO workspaces
			   (workspace_id, name, kind, owner_account_id, default_provider, default_voice_id,
			    default_style_id, speed_scale, volume_percent, max_chars, locale, policy_json, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			ws.WorkspaceID, ws.Name, ws.Kind, ws.OwnerAccountID, ws.DefaultProvider, ws.DefaultVoiceID,
			ws.DefaultStyleID, ws.SpeedScale, ws.VolumePercent, ws.MaxChars, ws.Locale, ws.PolicyJSON, now.Unix(),
		)
		return err
	})
}

// UpdateWorkspaceAtomic updates an existing owned workspace inside a single IMMEDIATE transaction,
// preventing resurrection of a concurrently deleted workspace.
func (s *Store) UpdateWorkspaceAtomic(ctx context.Context, ownerAccountID string, ws Workspace) error {
	ws.WorkspaceID = strings.TrimSpace(ws.WorkspaceID)
	ownerAccountID = strings.TrimSpace(ownerAccountID)
	if ws.WorkspaceID == "" || strings.HasPrefix(ws.WorkspaceID, DiscordWorkspacePrefix) {
		return ErrWorkspaceNotFound
	}
	now := ws.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	normalizeWorkspace(&ws)
	return withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		if err := verifyOwnedWorkspaceTx(ctx, tx, ws.WorkspaceID, ownerAccountID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE workspaces
			 SET name = ?,
			     default_provider = ?,
			     default_voice_id = ?,
			     default_style_id = ?,
			     speed_scale = ?,
			     volume_percent = ?,
			     max_chars = ?,
			     locale = ?,
			     policy_json = ?,
			     updated_at = ?
			 WHERE workspace_id = ?;`,
			ws.Name, ws.DefaultProvider, ws.DefaultVoiceID, ws.DefaultStyleID, ws.SpeedScale,
			ws.VolumePercent, ws.MaxChars, ws.Locale, ws.PolicyJSON, now.Unix(), ws.WorkspaceID,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrWorkspaceNotFound
		}
		return nil
	})
}

// ListWorkspacesByOwner returns all workspaces owned by ownerAccountID ordered by most recently updated.
func (s *Store) ListWorkspacesByOwner(ctx context.Context, ownerAccountID string) ([]Workspace, error) {
	rows, err := s.main.reader.QueryContext(ctx,
		`SELECT workspace_id, name, kind, owner_account_id, default_provider, default_voice_id,
		        default_style_id, speed_scale, volume_percent, max_chars, locale, policy_json, updated_at
		 FROM workspaces
		 WHERE owner_account_id = ?
		 ORDER BY updated_at DESC, workspace_id ASC;`,
		strings.TrimSpace(ownerAccountID),
	)
	if err != nil {
		return nil, fmt.Errorf("list workspaces by owner: %w", err)
	}
	defer rows.Close()

	var out []Workspace
	for rows.Next() {
		var ws Workspace
		var updatedAt int64
		if err := rows.Scan(
			&ws.WorkspaceID, &ws.Name, &ws.Kind, &ws.OwnerAccountID, &ws.DefaultProvider, &ws.DefaultVoiceID,
			&ws.DefaultStyleID, &ws.SpeedScale, &ws.VolumePercent, &ws.MaxChars, &ws.Locale, &ws.PolicyJSON, &updatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan workspace: %w", err)
		}
		normalizeWorkspace(&ws)
		ws.UpdatedAt = time.Unix(updatedAt, 0).UTC()
		out = append(out, ws)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate workspaces: %w", err)
	}
	return out, nil
}

// DeleteWorkspace removes a non-Discord workspace and its dependent bindings, stream sessions,
// actor preferences, and workspace dictionary entries inside a single transaction.
func (s *Store) DeleteWorkspace(ctx context.Context, workspaceID string) (bool, error) {
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" || strings.HasPrefix(workspaceID, DiscordWorkspacePrefix) {
		return false, nil
	}
	var deleted bool
	err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM stream_sessions WHERE workspace_id = ?;`,
			`DELETE FROM workspace_bindings WHERE workspace_id = ?;`,
			`DELETE FROM actor_voice_prefs WHERE workspace_id = ?;`,
			`DELETE FROM workspace_dict_entries WHERE workspace_id = ?;`,
		} {
			if _, err := tx.ExecContext(ctx, q, workspaceID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM workspaces WHERE workspace_id = ?;`, workspaceID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		deleted = n > 0
		return nil
	})
	return deleted, err
}

// UpsertWorkspaceBinding saves an external platform binding for a workspace.
func (s *Store) UpsertWorkspaceBinding(ctx context.Context, b WorkspaceBinding) (WorkspaceBinding, error) {
	now := b.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	b.ConfigJSON = cmp.Or(strings.TrimSpace(b.ConfigJSON), "{}")
	var out WorkspaceBinding
	err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO workspace_bindings
			   (workspace_id, platform, external_id, role, enabled, config_json, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(workspace_id, platform, external_id, role) DO UPDATE SET
			   enabled = excluded.enabled,
			   config_json = excluded.config_json,
			   updated_at = excluded.updated_at;`,
			b.WorkspaceID, b.Platform, b.ExternalID, b.Role, boolToInt(b.Enabled), b.ConfigJSON, now.Unix(),
		)
		if err != nil {
			return err
		}
		var enabled int
		var updatedAt int64
		return tx.QueryRowContext(ctx,
			`SELECT binding_id, workspace_id, platform, external_id, role, enabled, config_json, updated_at
			 FROM workspace_bindings
			 WHERE workspace_id = ? AND platform = ? AND external_id = ? AND role = ?;`,
			b.WorkspaceID, b.Platform, b.ExternalID, b.Role,
		).Scan(&out.BindingID, &out.WorkspaceID, &out.Platform, &out.ExternalID, &out.Role, &enabled, &out.ConfigJSON, &updatedAt)
	})
	if err != nil {
		return WorkspaceBinding{}, fmt.Errorf("upsert workspace binding: %w", err)
	}
	out.Enabled = b.Enabled
	out.UpdatedAt = now.UTC()
	return out, nil
}

// UpsertWorkspaceBindingAtomic verifies workspace ownership, single-active-source uniqueness, and
// per-workspace binding limits inside a single IMMEDIATE transaction, preventing cross-tenant TOCTOU races.
func (s *Store) UpsertWorkspaceBindingAtomic(
	ctx context.Context,
	ownerAccountID string,
	b WorkspaceBinding,
	maxPerWorkspace int,
	mergeConfig func(existingConfigJSON string) (string, error),
) (WorkspaceBinding, error) {
	now := b.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	b.ConfigJSON = cmp.Or(strings.TrimSpace(b.ConfigJSON), "{}")
	var out WorkspaceBinding
	err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		if err := verifyOwnedWorkspaceTx(ctx, tx, b.WorkspaceID, strings.TrimSpace(ownerAccountID)); err != nil {
			return err
		}
		if b.Enabled && b.Role == "source" && (b.Platform == "twitch" || b.Platform == "youtube") {
			var conflictWSID, conflictOwner string
			cErr := tx.QueryRowContext(ctx,
				`SELECT b.workspace_id, w.owner_account_id
				 FROM workspace_bindings b
				 JOIN workspaces w ON w.workspace_id = b.workspace_id
				 WHERE b.platform = ? AND b.external_id = ? AND b.role = 'source' AND b.enabled = 1 AND b.workspace_id != ?
				 LIMIT 1;`,
				b.Platform, b.ExternalID, b.WorkspaceID,
			).Scan(&conflictWSID, &conflictOwner)
			if cErr == nil {
				if conflictOwner != "" && conflictOwner != strings.TrimSpace(ownerAccountID) {
					return ErrWorkspaceForbidden
				}
				return ErrWorkspaceConflict
			}
			if !errors.Is(cErr, sql.ErrNoRows) {
				return cErr
			}
		}

		var existingConfig string
		exErr := tx.QueryRowContext(ctx,
			`SELECT config_json
			 FROM workspace_bindings
			 WHERE workspace_id = ? AND platform = ? AND external_id = ? AND role = ?;`,
			b.WorkspaceID, b.Platform, b.ExternalID, b.Role,
		).Scan(&existingConfig)
		isUpdate := exErr == nil
		if exErr != nil && !errors.Is(exErr, sql.ErrNoRows) {
			return exErr
		}
		if isUpdate && mergeConfig != nil {
			merged, mErr := mergeConfig(existingConfig)
			if mErr != nil {
				return mErr
			}
			b.ConfigJSON = cmp.Or(strings.TrimSpace(merged), "{}")
		}
		if !isUpdate && maxPerWorkspace > 0 {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_bindings WHERE workspace_id = ?;`, b.WorkspaceID).Scan(&count); err != nil {
				return err
			}
			if count >= maxPerWorkspace {
				return ErrWorkspaceQuotaExceeded
			}
		}

		if _, err := tx.ExecContext(ctx,
			`INSERT INTO workspace_bindings
			   (workspace_id, platform, external_id, role, enabled, config_json, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(workspace_id, platform, external_id, role) DO UPDATE SET
			   enabled = excluded.enabled,
			   config_json = excluded.config_json,
			   updated_at = excluded.updated_at;`,
			b.WorkspaceID, b.Platform, b.ExternalID, b.Role, boolToInt(b.Enabled), b.ConfigJSON, now.Unix(),
		); err != nil {
			return err
		}
		var enabled int
		var updatedAt int64
		return tx.QueryRowContext(ctx,
			`SELECT binding_id, workspace_id, platform, external_id, role, enabled, config_json, updated_at
			 FROM workspace_bindings
			 WHERE workspace_id = ? AND platform = ? AND external_id = ? AND role = ?;`,
			b.WorkspaceID, b.Platform, b.ExternalID, b.Role,
		).Scan(&out.BindingID, &out.WorkspaceID, &out.Platform, &out.ExternalID, &out.Role, &enabled, &out.ConfigJSON, &updatedAt)
	})
	if err != nil {
		return WorkspaceBinding{}, err
	}
	out.Enabled = b.Enabled
	out.UpdatedAt = now.UTC()
	return out, nil
}

// ListWorkspaceBindings lists bindings configured on workspaceID.
func (s *Store) ListWorkspaceBindings(ctx context.Context, workspaceID string) ([]WorkspaceBinding, error) {
	rows, err := s.main.reader.QueryContext(ctx,
		`SELECT binding_id, workspace_id, platform, external_id, role, enabled, config_json, updated_at
		 FROM workspace_bindings
		 WHERE workspace_id = ?
		 ORDER BY binding_id ASC;`,
		workspaceID,
	)
	if err != nil {
		return nil, fmt.Errorf("list workspace bindings: %w", err)
	}
	defer rows.Close()

	var out []WorkspaceBinding
	for rows.Next() {
		var b WorkspaceBinding
		var enabled int
		var updatedAt int64
		if err := rows.Scan(&b.BindingID, &b.WorkspaceID, &b.Platform, &b.ExternalID, &b.Role, &enabled, &b.ConfigJSON, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan workspace binding: %w", err)
		}
		b.Enabled = enabled != 0
		b.UpdatedAt = time.Unix(updatedAt, 0).UTC()
		out = append(out, b)
	}
	return out, rows.Err()
}

// DeleteWorkspaceBinding deletes a specific binding belonging to workspaceID.
func (s *Store) DeleteWorkspaceBinding(ctx context.Context, workspaceID string, bindingID int64) (bool, error) {
	var deleted bool
	err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM workspace_bindings WHERE workspace_id = ? AND binding_id = ?;`, workspaceID, bindingID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		deleted = n > 0
		return nil
	})
	return deleted, err
}

// FindWorkspaceByBinding looks up an enabled binding by (platform, external_id, role).
func (s *Store) FindWorkspaceByBinding(ctx context.Context, platform, externalID, role string) (*WorkspaceBinding, error) {
	var b WorkspaceBinding
	var enabled int
	var updatedAt int64
	err := s.main.reader.QueryRowContext(ctx,
		`SELECT binding_id, workspace_id, platform, external_id, role, enabled, config_json, updated_at
		 FROM workspace_bindings
		 WHERE platform = ? AND external_id = ? AND role = ? AND enabled = 1
		 ORDER BY updated_at DESC
		 LIMIT 1;`,
		platform, externalID, role,
	).Scan(&b.BindingID, &b.WorkspaceID, &b.Platform, &b.ExternalID, &b.Role, &enabled, &b.ConfigJSON, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find workspace by binding: %w", err)
	}
	b.Enabled = enabled != 0
	b.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return &b, nil
}

func scanStreamSession(row interface{ Scan(dest ...any) error }) (StreamSession, error) {
	var ss StreamSession
	var capEnabled, credEnabled int
	var lastConn, updatedAt int64
	if err := row.Scan(
		&ss.SessionID, &ss.WorkspaceID, &ss.OBSTokenHash, &ss.Status, &ss.SpeakerMode,
		&ss.RoleVoicesJSON, &capEnabled, &credEnabled, &lastConn, &updatedAt,
	); err != nil {
		return StreamSession{}, err
	}
	ss.CaptionEnabled = capEnabled != 0
	ss.CreditBadgeEnabled = credEnabled != 0
	if lastConn > 0 {
		ss.LastConnectedAt = time.Unix(lastConn, 0).UTC()
	}
	ss.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return ss, nil
}

// UpsertStreamSession inserts or updates a livestream/OBS session record.
func (s *Store) UpsertStreamSession(ctx context.Context, ss StreamSession) error {
	now := ss.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ss.Status = cmp.Or(strings.TrimSpace(ss.Status), StreamStatusIdle)
	ss.SpeakerMode = cmp.Or(strings.TrimSpace(ss.SpeakerMode), SpeakerModeFixed)
	ss.RoleVoicesJSON = cmp.Or(strings.TrimSpace(ss.RoleVoicesJSON), "{}")
	var lastConn int64
	if !ss.LastConnectedAt.IsZero() {
		lastConn = ss.LastConnectedAt.Unix()
	}
	return withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO stream_sessions
			   (session_id, workspace_id, obs_token_hash, status, speaker_mode, role_voices_json,
			    caption_enabled, credit_badge_enabled, last_connected_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(session_id) DO UPDATE SET
			   workspace_id = excluded.workspace_id,
			   obs_token_hash = excluded.obs_token_hash,
			   status = excluded.status,
			   speaker_mode = excluded.speaker_mode,
			   role_voices_json = excluded.role_voices_json,
			   caption_enabled = excluded.caption_enabled,
			   credit_badge_enabled = excluded.credit_badge_enabled,
			   last_connected_at = excluded.last_connected_at,
			   updated_at = excluded.updated_at;`,
			ss.SessionID, ss.WorkspaceID, ss.OBSTokenHash, ss.Status, ss.SpeakerMode, ss.RoleVoicesJSON,
			boolToInt(ss.CaptionEnabled), boolToInt(ss.CreditBadgeEnabled), lastConn, now.Unix(),
		)
		return err
	})
}

// CreateStreamSessionAtomic verifies workspace ownership and session quota inside a single IMMEDIATE transaction,
// preventing orphaned OBS tokens when racing against concurrent DeleteWorkspace.
func (s *Store) CreateStreamSessionAtomic(ctx context.Context, ownerAccountID string, ss StreamSession, maxPerWorkspace int) error {
	now := ss.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ss.Status = cmp.Or(strings.TrimSpace(ss.Status), StreamStatusIdle)
	ss.SpeakerMode = cmp.Or(strings.TrimSpace(ss.SpeakerMode), SpeakerModeFixed)
	ss.RoleVoicesJSON = cmp.Or(strings.TrimSpace(ss.RoleVoicesJSON), "{}")
	var lastConn int64
	if !ss.LastConnectedAt.IsZero() {
		lastConn = ss.LastConnectedAt.Unix()
	}
	return withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		if err := verifyOwnedWorkspaceTx(ctx, tx, ss.WorkspaceID, strings.TrimSpace(ownerAccountID)); err != nil {
			return err
		}
		if maxPerWorkspace > 0 {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM stream_sessions WHERE workspace_id = ?;`, ss.WorkspaceID).Scan(&count); err != nil {
				return err
			}
			if count >= maxPerWorkspace {
				return ErrWorkspaceQuotaExceeded
			}
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO stream_sessions
			   (session_id, workspace_id, obs_token_hash, status, speaker_mode, role_voices_json,
			    caption_enabled, credit_badge_enabled, last_connected_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			ss.SessionID, ss.WorkspaceID, ss.OBSTokenHash, ss.Status, ss.SpeakerMode, ss.RoleVoicesJSON,
			boolToInt(ss.CaptionEnabled), boolToInt(ss.CreditBadgeEnabled), lastConn, now.Unix(),
		)
		return err
	})
}

// GetStreamSession loads a stream session by its session_id.
func (s *Store) GetStreamSession(ctx context.Context, sessionID string) (*StreamSession, error) {
	ss, err := scanStreamSession(s.main.reader.QueryRowContext(ctx,
		`SELECT session_id, workspace_id, obs_token_hash, status, speaker_mode, role_voices_json,
		        caption_enabled, credit_badge_enabled, last_connected_at, updated_at
		 FROM stream_sessions
		 WHERE session_id = ?;`,
		sessionID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get stream session: %w", err)
	}
	return &ss, nil
}

// GetStreamSessionByTokenHash resolves an OBS Browser Source authentication token hash (SHA-256 hex).
func (s *Store) GetStreamSessionByTokenHash(ctx context.Context, tokenHash string) (*StreamSession, error) {
	ss, err := scanStreamSession(s.main.reader.QueryRowContext(ctx,
		`SELECT session_id, workspace_id, obs_token_hash, status, speaker_mode, role_voices_json,
		        caption_enabled, credit_badge_enabled, last_connected_at, updated_at
		 FROM stream_sessions
		 WHERE obs_token_hash = ?;`,
		strings.TrimSpace(tokenHash),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get stream session by token hash: %w", err)
	}
	return &ss, nil
}

// ListStreamSessionsByWorkspace returns all stream sessions configured for workspaceID.
func (s *Store) ListStreamSessionsByWorkspace(ctx context.Context, workspaceID string) ([]StreamSession, error) {
	rows, err := s.main.reader.QueryContext(ctx,
		`SELECT session_id, workspace_id, obs_token_hash, status, speaker_mode, role_voices_json,
		        caption_enabled, credit_badge_enabled, last_connected_at, updated_at
		 FROM stream_sessions
		 WHERE workspace_id = ?
		 ORDER BY updated_at DESC, session_id ASC;`,
		workspaceID,
	)
	if err != nil {
		return nil, fmt.Errorf("list stream sessions: %w", err)
	}
	defer rows.Close()

	var out []StreamSession
	for rows.Next() {
		ss, err := scanStreamSession(rows)
		if err != nil {
			return nil, fmt.Errorf("scan stream session: %w", err)
		}
		out = append(out, ss)
	}
	return out, rows.Err()
}

// UpdateStreamSessionStatus updates session status and last_connected_at timestamp.
func (s *Store) UpdateStreamSessionStatus(ctx context.Context, sessionID, status string, connectedAt time.Time) error {
	now := time.Now().UTC()
	var connUnix int64
	if !connectedAt.IsZero() {
		connUnix = connectedAt.Unix()
	}
	return withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE stream_sessions
			 SET status = ?,
			     last_connected_at = CASE WHEN ? > 0 THEN ? ELSE last_connected_at END,
			     updated_at = ?
			 WHERE session_id = ?;`,
			status, connUnix, connUnix, now.Unix(), sessionID,
		)
		return err
	})
}

// UpdateStreamSessionSettings updates mutable overlay/speaker settings without overwriting obs_token_hash or status (#2).
func (s *Store) UpdateStreamSessionSettings(
	ctx context.Context,
	workspaceID, sessionID, speakerMode, roleVoicesJSON string,
	captionEnabled, creditBadgeEnabled bool,
	updatedAt time.Time,
) (bool, error) {
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	speakerMode = cmp.Or(strings.TrimSpace(speakerMode), SpeakerModeFixed)
	roleVoicesJSON = cmp.Or(strings.TrimSpace(roleVoicesJSON), "{}")
	var updated bool
	err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE stream_sessions
			 SET speaker_mode = ?,
			     role_voices_json = ?,
			     caption_enabled = ?,
			     credit_badge_enabled = ?,
			     updated_at = ?
			 WHERE workspace_id = ? AND session_id = ?;`,
			speakerMode, roleVoicesJSON, boolToInt(captionEnabled), boolToInt(creditBadgeEnabled),
			updatedAt.Unix(), workspaceID, sessionID,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		updated = n > 0
		return nil
	})
	return updated, err
}

// UpdateStreamSessionTokenHash atomically rotates obs_token_hash without clobbering concurrent settings updates (#2).
func (s *Store) UpdateStreamSessionTokenHash(
	ctx context.Context,
	workspaceID, sessionID, obsTokenHash string,
	updatedAt time.Time,
) (bool, error) {
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	var updated bool
	err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE stream_sessions
			 SET obs_token_hash = ?,
			     updated_at = ?
			 WHERE workspace_id = ? AND session_id = ?;`,
			strings.TrimSpace(obsTokenHash), updatedAt.Unix(), workspaceID, sessionID,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		updated = n > 0
		return nil
	})
	return updated, err
}

// DeleteStreamSession deletes a stream session belonging to workspaceID.
func (s *Store) DeleteStreamSession(ctx context.Context, workspaceID, sessionID string) (bool, error) {
	var deleted bool
	err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM stream_sessions WHERE workspace_id = ? AND session_id = ?;`, workspaceID, sessionID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		deleted = n > 0
		return nil
	})
	return deleted, err
}

// ResolveActorVoicePref resolves an actor's voice preference with Dual-Read for Discord workspaces.
func (s *Store) ResolveActorVoicePref(ctx context.Context, workspaceID, platform, externalID string) (*ActorVoicePref, error) {
	if guildID, ok := ParseDiscordWorkspaceID(workspaceID); ok && platform == "discord" {
		up, err := s.ResolveUserPref(ctx, guildID, externalID)
		if err != nil || up == nil {
			return nil, err
		}
		wsID := ""
		if up.GuildID != "" {
			wsID = DiscordWorkspaceID(up.GuildID)
		}
		return &ActorVoicePref{
			WorkspaceID:     wsID,
			ActorPlatform:   "discord",
			ActorExternalID: up.UserID,
			Provider:        up.Provider,
			VoiceID:         up.VoiceID,
			StyleID:         up.StyleID,
			SpeedScale:      up.SpeedScale,
			PitchScale:      up.PitchScale,
			AlphaScale:      up.AlphaScale,
			IsAuto:          up.IsAuto,
			UpdatedAt:       up.UpdatedAt,
		}, nil
	}

	var p ActorVoicePref
	var alpha sql.NullFloat64
	var isAuto int
	var updatedAt int64
	err := s.main.reader.QueryRowContext(ctx,
		`SELECT workspace_id, actor_platform, actor_external_id, provider, voice_id, style_id,
		        speed_scale, pitch_scale, alpha_scale, is_auto, updated_at
		 FROM actor_voice_prefs
		 WHERE actor_platform = ? AND actor_external_id = ? AND workspace_id IN (?, '')
		 ORDER BY is_auto ASC, (workspace_id = ?) DESC
		 LIMIT 1;`,
		platform, externalID, workspaceID, workspaceID,
	).Scan(
		&p.WorkspaceID, &p.ActorPlatform, &p.ActorExternalID, &p.Provider, &p.VoiceID, &p.StyleID,
		&p.SpeedScale, &p.PitchScale, &alpha, &isAuto, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resolve actor voice pref: %w", err)
	}
	if alpha.Valid {
		v := alpha.Float64
		p.AlphaScale = &v
	}
	p.IsAuto = isAuto != 0
	p.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return &p, nil
}

// UpsertActorVoicePref saves an actor voice preference row.
func (s *Store) UpsertActorVoicePref(ctx context.Context, p ActorVoicePref) error {
	if guildID, ok := ParseDiscordWorkspaceID(p.WorkspaceID); ok && p.ActorPlatform == "discord" {
		return s.UpsertUserPref(ctx, UserPref{
			GuildID:    guildID,
			UserID:     p.ActorExternalID,
			Provider:   p.Provider,
			VoiceID:    p.VoiceID,
			StyleID:    p.StyleID,
			SpeedScale: p.SpeedScale,
			PitchScale: p.PitchScale,
			AlphaScale: p.AlphaScale,
			IsAuto:     p.IsAuto,
			UpdatedAt:  p.UpdatedAt,
		})
	}
	now := p.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var alpha any
	if p.AlphaScale != nil {
		alpha = *p.AlphaScale
	}
	return withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO actor_voice_prefs
			   (workspace_id, actor_platform, actor_external_id, provider, voice_id, style_id,
			    speed_scale, pitch_scale, alpha_scale, is_auto, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(workspace_id, actor_platform, actor_external_id) DO UPDATE SET
			   provider = excluded.provider,
			   voice_id = excluded.voice_id,
			   style_id = excluded.style_id,
			   speed_scale = excluded.speed_scale,
			   pitch_scale = excluded.pitch_scale,
			   alpha_scale = excluded.alpha_scale,
			   is_auto = excluded.is_auto,
			   updated_at = excluded.updated_at;`,
			p.WorkspaceID, p.ActorPlatform, p.ActorExternalID, cmp.Or(p.Provider, "voicevox"), p.VoiceID,
			p.StyleID, p.SpeedScale, p.PitchScale, alpha, boolToInt(p.IsAuto), now.Unix(),
		)
		return err
	})
}

// ListWorkspaceDictEntries returns dictionary rules for workspaceID with Dual-Read for Discord guilds.
func (s *Store) ListWorkspaceDictEntries(ctx context.Context, workspaceID string) ([]WorkspaceDictEntry, error) {
	if guildID, ok := ParseDiscordWorkspaceID(workspaceID); ok {
		legacy, err := s.ListDictEntries(ctx, guildID)
		if err != nil {
			return nil, err
		}
		out := make([]WorkspaceDictEntry, 0, len(legacy))
		for _, e := range legacy {
			out = append(out, WorkspaceDictEntry{
				WorkspaceID: workspaceID,
				EntryID:     e.EntryID,
				Pattern:     e.Pattern,
				IsRegex:     e.IsRegex,
				Replacement: e.Replacement,
				Priority:    e.Priority,
				CreatedBy:   e.CreatedBy,
				UpdatedAt:   e.UpdatedAt,
			})
		}
		return out, nil
	}

	rows, err := s.main.reader.QueryContext(ctx,
		`SELECT workspace_id, entry_id, pattern, is_regex, replacement, priority, created_by, updated_at
		 FROM workspace_dict_entries
		 WHERE workspace_id = ?
		 ORDER BY priority DESC, entry_id ASC;`,
		workspaceID,
	)
	if err != nil {
		return nil, fmt.Errorf("list workspace dict entries: %w", err)
	}
	defer rows.Close()

	var out []WorkspaceDictEntry
	for rows.Next() {
		var e WorkspaceDictEntry
		var isRegex int
		var updatedAt int64
		if err := rows.Scan(&e.WorkspaceID, &e.EntryID, &e.Pattern, &isRegex, &e.Replacement, &e.Priority, &e.CreatedBy, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan workspace dict entry: %w", err)
		}
		e.IsRegex = isRegex != 0
		e.UpdatedAt = time.Unix(updatedAt, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// UpsertWorkspaceDictEntry inserts or updates a dictionary rule for workspaceID.
func (s *Store) UpsertWorkspaceDictEntry(ctx context.Context, entry WorkspaceDictEntry) (WorkspaceDictEntry, error) {
	if guildID, ok := ParseDiscordWorkspaceID(entry.WorkspaceID); ok {
		saved, err := s.UpsertDictEntry(ctx, DictEntry{
			GuildID:     guildID,
			Pattern:     entry.Pattern,
			IsRegex:     entry.IsRegex,
			Replacement: entry.Replacement,
			Priority:    entry.Priority,
			CreatedBy:   entry.CreatedBy,
			UpdatedAt:   entry.UpdatedAt,
		})
		if err != nil {
			return WorkspaceDictEntry{}, err
		}
		return WorkspaceDictEntry{
			WorkspaceID: entry.WorkspaceID,
			EntryID:     saved.EntryID,
			Pattern:     saved.Pattern,
			IsRegex:     saved.IsRegex,
			Replacement: saved.Replacement,
			Priority:    saved.Priority,
			CreatedBy:   saved.CreatedBy,
			UpdatedAt:   saved.UpdatedAt,
		}, nil
	}
	now := entry.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var saved WorkspaceDictEntry
	err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO workspace_dict_entries
			   (workspace_id, pattern, is_regex, replacement, priority, created_by, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(workspace_id, pattern, is_regex) DO UPDATE SET
			   replacement = excluded.replacement,
			   priority = excluded.priority,
			   created_by = excluded.created_by,
			   updated_at = excluded.updated_at;`,
			entry.WorkspaceID, entry.Pattern, boolToInt(entry.IsRegex), entry.Replacement, entry.Priority, entry.CreatedBy, now.Unix(),
		)
		if err != nil {
			return err
		}
		var isRegex int
		var updatedAt int64
		return tx.QueryRowContext(ctx,
			`SELECT workspace_id, entry_id, pattern, is_regex, replacement, priority, created_by, updated_at
			 FROM workspace_dict_entries
			 WHERE workspace_id = ? AND pattern = ? AND is_regex = ?;`,
			entry.WorkspaceID, entry.Pattern, boolToInt(entry.IsRegex),
		).Scan(&saved.WorkspaceID, &saved.EntryID, &saved.Pattern, &isRegex, &saved.Replacement, &saved.Priority, &saved.CreatedBy, &updatedAt)
	})
	if err != nil {
		return WorkspaceDictEntry{}, fmt.Errorf("upsert workspace dict entry: %w", err)
	}
	saved.IsRegex = entry.IsRegex
	saved.UpdatedAt = now.UTC()
	return saved, nil
}

// UpsertWorkspaceDictEntryAtomic verifies workspace ownership and dictionary entry quota inside
// a single IMMEDIATE transaction.
func (s *Store) UpsertWorkspaceDictEntryAtomic(
	ctx context.Context,
	ownerAccountID string,
	entry WorkspaceDictEntry,
	maxPerWorkspace int,
) (WorkspaceDictEntry, error) {
	now := entry.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var saved WorkspaceDictEntry
	err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		if err := verifyOwnedWorkspaceTx(ctx, tx, entry.WorkspaceID, strings.TrimSpace(ownerAccountID)); err != nil {
			return err
		}
		var existingID int64
		exErr := tx.QueryRowContext(ctx,
			`SELECT entry_id FROM workspace_dict_entries WHERE workspace_id = ? AND pattern = ? AND is_regex = ?;`,
			entry.WorkspaceID, entry.Pattern, boolToInt(entry.IsRegex),
		).Scan(&existingID)
		isUpdate := exErr == nil
		if exErr != nil && !errors.Is(exErr, sql.ErrNoRows) {
			return exErr
		}
		if !isUpdate && maxPerWorkspace > 0 {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_dict_entries WHERE workspace_id = ?;`, entry.WorkspaceID).Scan(&count); err != nil {
				return err
			}
			if count >= maxPerWorkspace {
				return ErrWorkspaceQuotaExceeded
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO workspace_dict_entries
			   (workspace_id, pattern, is_regex, replacement, priority, created_by, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(workspace_id, pattern, is_regex) DO UPDATE SET
			   replacement = excluded.replacement,
			   priority = excluded.priority,
			   created_by = excluded.created_by,
			   updated_at = excluded.updated_at;`,
			entry.WorkspaceID, entry.Pattern, boolToInt(entry.IsRegex), entry.Replacement, entry.Priority, entry.CreatedBy, now.Unix(),
		); err != nil {
			return err
		}
		var isRegex int
		var updatedAt int64
		return tx.QueryRowContext(ctx,
			`SELECT workspace_id, entry_id, pattern, is_regex, replacement, priority, created_by, updated_at
			 FROM workspace_dict_entries
			 WHERE workspace_id = ? AND pattern = ? AND is_regex = ?;`,
			entry.WorkspaceID, entry.Pattern, boolToInt(entry.IsRegex),
		).Scan(&saved.WorkspaceID, &saved.EntryID, &saved.Pattern, &isRegex, &saved.Replacement, &saved.Priority, &saved.CreatedBy, &updatedAt)
	})
	if err != nil {
		return WorkspaceDictEntry{}, err
	}
	saved.IsRegex = entry.IsRegex
	saved.UpdatedAt = now.UTC()
	return saved, nil
}

// DeleteWorkspaceDictEntry deletes a dictionary rule from workspaceID.
func (s *Store) DeleteWorkspaceDictEntry(ctx context.Context, workspaceID string, entryID int64) (bool, error) {
	if guildID, ok := ParseDiscordWorkspaceID(workspaceID); ok {
		return s.DeleteDictEntry(ctx, guildID, entryID)
	}
	var deleted bool
	err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM workspace_dict_entries WHERE workspace_id = ? AND entry_id = ?;`, workspaceID, entryID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		deleted = n > 0
		return nil
	})
	return deleted, err
}

var youtubeQuotaLocation = func() *time.Location {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		// Fallback to fixed PST (-8h) if tzdata is absent in minimal environments.
		return time.FixedZone("PST", -8*3600)
	}
	return loc
}()

// YouTubePTLocation returns the America/Los_Angeles timezone used for YouTube Data API v3 daily quota resets.
func YouTubePTLocation() *time.Location {
	return youtubeQuotaLocation
}

// YouTubeQuotaDayPT formats t as the YouTube Data API v3 reset day ("YYYY-MM-DD" in America/Los_Angeles).
func YouTubeQuotaDayPT(t time.Time) string {
	return t.In(youtubeQuotaLocation).Format("2006-01-02")
}

// GetYouTubeQuotaDay reads the YouTube PT daily quota ledger row for dayPT.
func (s *Store) GetYouTubeQuotaDay(ctx context.Context, dayPT string, defaultBudget int) (YouTubeQuotaDay, error) {
	if defaultBudget <= 0 {
		defaultBudget = DefaultYouTubeDailyQuotaBudget
	}
	var q YouTubeQuotaDay
	var updatedAt int64
	err := s.main.reader.QueryRowContext(ctx,
		`SELECT day_pt, units_used, daily_budget, updated_at
		 FROM youtube_quota_daily
		 WHERE day_pt = ?;`,
		dayPT,
	).Scan(&q.DayPT, &q.UnitsUsed, &q.DailyBudget, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return YouTubeQuotaDay{DayPT: dayPT, UnitsUsed: 0, DailyBudget: defaultBudget}, nil
	}
	if err != nil {
		return YouTubeQuotaDay{}, fmt.Errorf("get youtube quota day: %w", err)
	}
	q.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return q, nil
}

// ConsumeYouTubeQuota atomically reserves units against the America/Los_Angeles daily YouTube API quota budget.
// Returns (allowed=false, currentState, nil) without mutating units_used if units would exceed dailyBudget.
func (s *Store) ConsumeYouTubeQuota(ctx context.Context, now time.Time, units int, dailyBudget int) (bool, YouTubeQuotaDay, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if dailyBudget <= 0 {
		dailyBudget = DefaultYouTubeDailyQuotaBudget
	}
	dayPT := YouTubeQuotaDayPT(now)
	if units <= 0 {
		q, err := s.GetYouTubeQuotaDay(ctx, dayPT, dailyBudget)
		return true, q, err
	}

	var allowed bool
	var state YouTubeQuotaDay
	err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		var used, budget int
		var updatedAt int64
		var hasRow bool
		err := tx.QueryRowContext(ctx,
			`SELECT units_used, daily_budget, updated_at FROM youtube_quota_daily WHERE day_pt = ?;`,
			dayPT,
		).Scan(&used, &budget, &updatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			used = 0
			budget = dailyBudget
		} else if err != nil {
			return err
		} else {
			hasRow = true
			if dailyBudget > 0 {
				budget = dailyBudget
			}
		}

		if units > budget-used {
			allowed = false
			var upd time.Time
			if hasRow {
				upd = time.Unix(updatedAt, 0).UTC()
			}
			state = YouTubeQuotaDay{
				DayPT:       dayPT,
				UnitsUsed:   used,
				DailyBudget: budget,
				UpdatedAt:   upd,
			}
			return nil
		}

		newUsed := used + units
		nowUnix := now.UTC().Unix()
		_, err = tx.ExecContext(ctx,
			`INSERT INTO youtube_quota_daily (day_pt, units_used, daily_budget, updated_at)
			 VALUES (?, ?, ?, ?)
			 ON CONFLICT(day_pt) DO UPDATE SET
			   units_used = excluded.units_used,
			   daily_budget = excluded.daily_budget,
			   updated_at = excluded.updated_at;`,
			dayPT, newUsed, budget, nowUnix,
		)
		if err != nil {
			return err
		}
		allowed = true
		state = YouTubeQuotaDay{
			DayPT:       dayPT,
			UnitsUsed:   newUsed,
			DailyBudget: budget,
			UpdatedAt:   time.Unix(nowUnix, 0).UTC(),
		}
		return nil
	})
	return allowed, state, err
}
