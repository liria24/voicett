package bot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/authz"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

const (
	officialServerPermCacheTTL = 60 * time.Second
	officialServerMaxRestScan  = 40
	officialServerScanWorkers  = 4
)

var (
	// ErrOfficialServerBadRequest indicates invalid official server settings or permissions.
	ErrOfficialServerBadRequest = errors.New("invalid official server request")
	// ErrOfficialServerUnavailable indicates the Discord client is not connected.
	ErrOfficialServerUnavailable = errors.New("discord client is not connected")
)

func badOfficialServerReq(message string) error {
	return adminAPIError{sentinel: ErrOfficialServerBadRequest, message: message}
}

func metaToGuildOption(meta GuildMeta, role string) OfficialServerGuildOption {
	return OfficialServerGuildOption{
		ID:             meta.ID.String(),
		Name:           meta.Name,
		IconURL:        meta.IconURL,
		MemberCount:    meta.MemberCount,
		PermissionRole: role,
		BotJoined:      true,
	}
}

type userGuildPermCacheEntry struct {
	canManage bool
	roleLabel string
	expiresAt time.Time
}

// OfficialServerConfigPayload is the wire representation of saved official_server_settings.
type OfficialServerConfigPayload struct {
	GuildID           string `json:"guild_id"`
	ReviewChannelID   string `json:"review_channel_id"`
	AnnounceChannelID string `json:"announce_channel_id"`
	AutoCrosspost     bool   `json:"auto_crosspost"`
	UpdatedAt         string `json:"updated_at,omitempty"`
}

// OfficialServerGuildOption represents a Bot-joined guild the signed-in owner can manage.
type OfficialServerGuildOption struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	IconURL        string `json:"icon_url,omitempty"`
	MemberCount    int    `json:"member_count"`
	PermissionRole string `json:"permission_role"` // "owner" | "administrator" | "manage_guild" | "configured"
	BotJoined      bool   `json:"bot_joined"`
}

// OfficialServerChannelOption represents a selectable text or announcement channel with live Bot permissions.
type OfficialServerChannelOption struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Type         string `json:"type"` // "text" | "announcement"
	CategoryName string `json:"category_name,omitempty"`
	Position     int    `json:"position"`
	CanView      bool   `json:"can_view"`
	CanSend      bool   `json:"can_send"`
	CanCrosspost bool   `json:"can_crosspost"`
}

// OfficialServerChannelStatus summarizes permission readiness for one configured channel slot.
type OfficialServerChannelStatus struct {
	ChannelID          string   `json:"channel_id"`
	ChannelName        string   `json:"channel_name,omitempty"`
	ChannelType        string   `json:"channel_type,omitempty"`
	Ready              bool     `json:"ready"`
	MissingPermissions []string `json:"missing_permissions"`
	Warning            string   `json:"warning,omitempty"`
}

// OfficialServerReadiness reports live Bot permission readiness for configured review & announcement channels.
type OfficialServerReadiness struct {
	GuildJoined     bool                        `json:"guild_joined"`
	ReviewChannel   OfficialServerChannelStatus `json:"review_channel"`
	AnnounceChannel OfficialServerChannelStatus `json:"announce_channel"`
}

// AdminOfficialServerResponse is served by GET / PUT / DELETE /v1/admin/official-server.
type AdminOfficialServerResponse struct {
	Timestamp        string                        `json:"timestamp"`
	Configured       bool                          `json:"configured"`
	DiscordConnected bool                          `json:"discord_connected"`
	Settings         OfficialServerConfigPayload   `json:"settings"`
	SelectedGuild    *OfficialServerGuildOption    `json:"selected_guild,omitempty"`
	InspectedGuildID string                        `json:"inspected_guild_id,omitempty"`
	EligibleGuilds   []OfficialServerGuildOption   `json:"eligible_guilds"`
	Channels         []OfficialServerChannelOption `json:"channels"`
	Readiness        OfficialServerReadiness       `json:"readiness"`
}

// AdminOfficialServerUpdateRequest is the decoded JSON payload for PUT /v1/admin/official-server.
type AdminOfficialServerUpdateRequest struct {
	GuildID           string `json:"guild_id"`
	ReviewChannelID   string `json:"review_channel_id"`
	AnnounceChannelID string `json:"announce_channel_id"`
	AutoCrosspost     *bool  `json:"auto_crosspost"`
}

// AdminOfficialServerTestResponse is served by POST /v1/admin/official-server/test-review.
type AdminOfficialServerTestResponse struct {
	Timestamp string `json:"timestamp"`
	OK        bool   `json:"ok"`
	ChannelID string `json:"channel_id"`
	MessageID string `json:"message_id"`
}

func toOfficialServerPayload(st store.OfficialServerSettings) OfficialServerConfigPayload {
	updatedAt := ""
	if !st.UpdatedAt.IsZero() {
		updatedAt = st.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return OfficialServerConfigPayload{
		GuildID:           st.GuildID,
		ReviewChannelID:   st.ReviewChannelID,
		AnnounceChannelID: st.AnnounceChannelID,
		AutoCrosspost:     st.AutoCrosspost,
		UpdatedAt:         updatedAt,
	}
}

// computeMemberChannelPermissions evaluates Discord's guild + role + channel overwrite permission rules.
func computeMemberChannelPermissions(
	guildID snowflake.ID,
	memberID snowflake.ID,
	memberRoleIDs []snowflake.ID,
	roles []discord.Role,
	overwrites discord.PermissionOverwrites,
) discord.Permissions {
	roleMap := make(map[snowflake.ID]discord.Permissions, len(roles))
	for _, r := range roles {
		roleMap[r.ID] = r.Permissions
	}
	memberRoleSet := make(map[snowflake.ID]struct{}, len(memberRoleIDs))
	perms := roleMap[guildID] // @everyone base permissions
	for _, rid := range memberRoleIDs {
		memberRoleSet[rid] = struct{}{}
		perms |= roleMap[rid]
	}
	if perms.Has(discord.PermissionAdministrator) {
		return discord.PermissionsAll
	}

	var (
		everyoneAllow, everyoneDeny discord.Permissions
		hasEveryoneOW               bool
		roleAllow, roleDeny         discord.Permissions
		memberAllow, memberDeny     discord.Permissions
		hasMemberOW                 bool
	)
	for _, ow := range overwrites {
		switch o := ow.(type) {
		case discord.RolePermissionOverwrite:
			if o.RoleID == guildID {
				everyoneAllow = o.Allow
				everyoneDeny = o.Deny
				hasEveryoneOW = true
			} else if _, ok := memberRoleSet[o.RoleID]; ok {
				roleAllow |= o.Allow
				roleDeny |= o.Deny
			}
		case discord.MemberPermissionOverwrite:
			if o.UserID == memberID {
				memberAllow = o.Allow
				memberDeny = o.Deny
				hasMemberOW = true
			}
		}
	}
	if hasEveryoneOW {
		perms &^= everyoneDeny
		perms |= everyoneAllow
	}
	perms &^= roleDeny
	perms |= roleAllow
	if hasMemberOW {
		perms &^= memberDeny
		perms |= memberAllow
	}
	if !perms.Has(discord.PermissionViewChannel) {
		return discord.PermissionsNone
	}
	return perms
}

func (b *Bot) cachedUserGuildPerm(key string, now time.Time) (userGuildPermCacheEntry, bool) {
	b.officialPermMu.Lock()
	defer b.officialPermMu.Unlock()
	if b.officialPermCache == nil {
		return userGuildPermCacheEntry{}, false
	}
	ent, ok := b.officialPermCache[key]
	if !ok || !now.Before(ent.expiresAt) {
		return userGuildPermCacheEntry{}, false
	}
	return ent, true
}

func (b *Bot) storeUserGuildPerm(key string, ent userGuildPermCacheEntry) {
	b.officialPermMu.Lock()
	defer b.officialPermMu.Unlock()
	if b.officialPermCache == nil {
		b.officialPermCache = make(map[string]userGuildPermCacheEntry)
	}
	if len(b.officialPermCache) >= 512 {
		clear(b.officialPermCache)
	}
	b.officialPermCache[key] = ent
}

func (b *Bot) checkUserManageGuild(ctx context.Context, g GuildMeta, userID snowflake.ID) (bool, string) {
	if userID == 0 {
		return false, ""
	}
	if g.OwnerID != 0 && g.OwnerID == userID {
		return true, "owner"
	}
	now := b.nowFn().UTC()
	cacheKey := userID.String() + ":" + g.ID.String()
	if cached, ok := b.cachedUserGuildPerm(cacheKey, now); ok {
		return cached.canManage, cached.roleLabel
	}
	client := b.discordClient()
	if client == nil || client.Rest == nil {
		return false, ""
	}
	callCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	perms, err := client.Rest.GetGuildMemberPermissions(g.ID, userID, rest.WithCtx(callCtx))
	if err != nil {
		// Short negative TTL on REST error so transient Discord failures recover quickly.
		b.storeUserGuildPerm(cacheKey, userGuildPermCacheEntry{
			canManage: false,
			expiresAt: now.Add(10 * time.Second),
		})
		return false, ""
	}
	role := ""
	canManage := authz.CanManageGuild(perms)
	if perms.Has(discord.PermissionAdministrator) {
		role = "administrator"
	} else if perms.Has(discord.PermissionManageGuild) {
		role = "manage_guild"
	}
	b.storeUserGuildPerm(cacheKey, userGuildPermCacheEntry{
		canManage: canManage,
		roleLabel: role,
		expiresAt: now.Add(officialServerPermCacheTTL),
	})
	return canManage, role
}

func (b *Bot) listEligibleOfficialGuilds(ctx context.Context, userID snowflake.ID, configuredGuildID string) []OfficialServerGuildOption {
	key := userID.String() + ":" + configuredGuildID
	ch := b.officialGuildScanGroup.DoChan(key, func() (any, error) {
		scanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return b.scanEligibleOfficialGuilds(scanCtx, userID, configuredGuildID), nil
	})
	select {
	case <-ctx.Done():
		return nil
	case res := <-ch:
		opts, _ := res.Val.([]OfficialServerGuildOption)
		return slices.Clone(opts)
	}
}

func (b *Bot) scanEligibleOfficialGuilds(ctx context.Context, userID snowflake.ID, configuredGuildID string) []OfficialServerGuildOption {
	all := b.guildMeta.All()
	slices.SortFunc(all, func(a, b GuildMeta) int {
		if a.ID.String() == configuredGuildID {
			return -1
		}
		if b.ID.String() == configuredGuildID {
			return 1
		}
		aOwner := userID != 0 && a.OwnerID == userID
		bOwner := userID != 0 && b.OwnerID == userID
		if aOwner != bOwner {
			if aOwner {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(b.MemberCount, a.MemberCount); c != 0 {
			return c
		}
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})

	// Partition zero-REST owner guilds (always included regardless of total guild count)
	// from non-owner guilds (bounded to officialServerMaxRestScan REST lookups).
	restCandidates := make([]GuildMeta, 0, min(len(all), officialServerMaxRestScan))
	ownerMatches := make([]OfficialServerGuildOption, 0)
	for _, g := range all {
		if userID != 0 && g.OwnerID != 0 && g.OwnerID == userID {
			ownerMatches = append(ownerMatches, metaToGuildOption(g, "owner"))
			continue
		}
		if userID != 0 && len(restCandidates) < officialServerMaxRestScan {
			restCandidates = append(restCandidates, g)
		}
	}

	type checkRes struct {
		opt OfficialServerGuildOption
		ok  bool
	}
	results := make([]checkRes, len(restCandidates))
	sem := make(chan struct{}, officialServerScanWorkers)
	var wg sync.WaitGroup
	for i, g := range restCandidates {
		wg.Add(1)
		go func(idx int, meta GuildMeta) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if canManage, role := b.checkUserManageGuild(ctx, meta, userID); canManage {
				results[idx] = checkRes{ok: true, opt: metaToGuildOption(meta, role)}
			}
		}(i, g)
	}
	wg.Wait()

	out := make([]OfficialServerGuildOption, 0, len(ownerMatches)+len(results))
	out = append(out, ownerMatches...)
	for _, r := range results {
		if r.ok {
			out = append(out, r.opt)
		}
	}
	slices.SortFunc(out, func(a, b OfficialServerGuildOption) int {
		if a.ID == configuredGuildID {
			return -1
		}
		if b.ID == configuredGuildID {
			return 1
		}
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out
}

func (b *Bot) fetchGuildChannelResources(
	ctx context.Context,
	restClient rest.Rest,
	guildID, botID snowflake.ID,
) ([]discord.GuildChannel, []discord.Role, *discord.Member, error) {
	callCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	var (
		channels []discord.GuildChannel
		roles    []discord.Role
		botMem   *discord.Member
		chErr    error
		roleErr  error
		memErr   error
		wg       sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		channels, chErr = restClient.GetGuildChannels(guildID, rest.WithCtx(callCtx))
	}()
	go func() {
		defer wg.Done()
		roles, roleErr = restClient.GetRoles(guildID, rest.WithCtx(callCtx))
	}()
	go func() {
		defer wg.Done()
		if botID != 0 {
			botMem, memErr = restClient.GetMember(guildID, botID, rest.WithCtx(callCtx))
		}
	}()
	wg.Wait()

	if chErr != nil {
		return nil, nil, nil, fmt.Errorf("get guild channels: %w", chErr)
	}
	if roleErr != nil {
		b.logger.Warn("failed to load guild roles for permission inspection", slog.String("guild_id", guildID.String()), slog.Any("err", roleErr))
	}
	if memErr != nil {
		b.logger.Warn("failed to load bot member for permission inspection", slog.String("guild_id", guildID.String()), slog.Any("err", memErr))
	}
	return channels, roles, botMem, nil
}

func buildSelectableChannelOptions(
	guildID, botID snowflake.ID,
	channels []discord.GuildChannel,
	roles []discord.Role,
	botMem *discord.Member,
) []OfficialServerChannelOption {
	type catInfo struct {
		name string
		pos  int
	}
	categories := make(map[snowflake.ID]catInfo)
	for _, ch := range channels {
		if ch.Type() == discord.ChannelTypeGuildCategory {
			categories[ch.ID()] = catInfo{name: ch.Name(), pos: ch.Position()}
		}
	}

	var botRoleIDs []snowflake.ID
	if botMem != nil {
		botRoleIDs = botMem.RoleIDs
	}

	type sortableChan struct {
		catPos int
		opt    OfficialServerChannelOption
	}
	collected := make([]sortableChan, 0, len(channels))
	for _, ch := range channels {
		var (
			chType     string
			overwrites discord.PermissionOverwrites
			parentID   *snowflake.ID
		)
		switch c := ch.(type) {
		case discord.GuildTextChannel:
			chType = "text"
			overwrites = c.PermissionOverwrites()
			parentID = c.ParentID()
		case discord.GuildNewsChannel:
			chType = "announcement"
			overwrites = c.PermissionOverwrites()
			parentID = c.ParentID()
		default:
			continue
		}

		catName, catPos := "", -1
		if parentID != nil {
			if ci, ok := categories[*parentID]; ok {
				catName, catPos = ci.name, ci.pos
			}
		}

		canView, canSend := false, false
		if botMem != nil && len(roles) > 0 {
			perms := computeMemberChannelPermissions(guildID, botID, botRoleIDs, roles, overwrites)
			canView = perms.Has(discord.PermissionViewChannel)
			canSend = canView && perms.Has(discord.PermissionSendMessages)
		}
		collected = append(collected, sortableChan{
			catPos: catPos,
			opt: OfficialServerChannelOption{
				ID:           ch.ID().String(),
				Name:         ch.Name(),
				Type:         chType,
				CategoryName: catName,
				Position:     ch.Position(),
				CanView:      canView,
				CanSend:      canSend,
				CanCrosspost: chType == "announcement" && canSend,
			},
		})
	}

	slices.SortFunc(collected, func(a, b sortableChan) int {
		if c := cmp.Compare(a.catPos, b.catPos); c != 0 {
			return c
		}
		if c := cmp.Compare(a.opt.Position, b.opt.Position); c != 0 {
			return c
		}
		return cmp.Compare(a.opt.Name, b.opt.Name)
	})

	out := make([]OfficialServerChannelOption, 0, len(collected))
	for _, item := range collected {
		out = append(out, item.opt)
	}
	return out
}

func (b *Bot) fetchGuildSelectableChannels(ctx context.Context, guildID snowflake.ID) ([]OfficialServerChannelOption, error) {
	client := b.discordClient()
	if client == nil || client.Rest == nil || guildID == 0 {
		return nil, nil
	}
	botID := client.ID()
	if botID == 0 {
		botID = snowflake.ID(b.appID.Load())
	}
	channels, roles, botMem, err := b.fetchGuildChannelResources(ctx, client.Rest, guildID, botID)
	if err != nil {
		return nil, err
	}
	return buildSelectableChannelOptions(guildID, botID, channels, roles, botMem), nil
}

func evaluateOfficialChannelReadiness(
	channelID string,
	channels []OfficialServerChannelOption,
	guildJoined bool,
	requireCrosspost bool,
) OfficialServerChannelStatus {
	status := OfficialServerChannelStatus{
		ChannelID:          channelID,
		MissingPermissions: make([]string, 0),
	}
	if channelID == "" {
		status.Warning = "Not configured"
		return status
	}
	if !guildJoined {
		status.Warning = "Bot is not in the configured server"
		return status
	}
	for _, ch := range channels {
		if ch.ID != channelID {
			continue
		}
		status.ChannelName = ch.Name
		status.ChannelType = ch.Type
		if !ch.CanView {
			status.MissingPermissions = append(status.MissingPermissions, "View Channel")
		}
		if !ch.CanSend {
			status.MissingPermissions = append(status.MissingPermissions, "Send Messages")
		}
		status.Ready = ch.CanView && ch.CanSend
		if requireCrosspost && ch.Type != "announcement" {
			status.Warning = "Channel is a regular text channel; auto-crosspost requires an Announcement channel"
		}
		return status
	}
	status.Warning = "Configured channel was not found in this server"
	return status
}

// AdminGetOfficialServer returns the saved official server settings, eligible Bot-joined servers for
// the logged-in owner, and selectable channels + live Bot permissions for the inspected/configured guild.
func (b *Bot) AdminGetOfficialServer(ctx context.Context, userIDRaw, inspectGuildIDRaw string) (AdminOfficialServerResponse, error) {
	var st store.OfficialServerSettings
	if b.store != nil {
		loaded, err := b.store.GetOfficialServerSettings(ctx)
		if err != nil {
			return AdminOfficialServerResponse{}, err
		}
		st = loaded
	} else {
		st.AutoCrosspost = true
	}
	return b.buildOfficialServerResponse(ctx, st, userIDRaw, inspectGuildIDRaw, nil, ""), nil
}

func findEligibleGuild(eligible []OfficialServerGuildOption, guildID string) (OfficialServerGuildOption, bool) {
	for _, eg := range eligible {
		if eg.ID == guildID {
			return eg, true
		}
	}
	return OfficialServerGuildOption{}, false
}

func (b *Bot) resolveSelectedOfficialGuild(
	guildIDStr string,
	eligible []OfficialServerGuildOption,
) (*OfficialServerGuildOption, bool) {
	if guildIDStr == "" {
		return nil, false
	}
	gid, err := snowflake.Parse(guildIDStr)
	if err != nil {
		return nil, false
	}
	if meta, ok := b.guildMeta.Get(gid); ok {
		role := "configured"
		if eg, found := findEligibleGuild(eligible, guildIDStr); found {
			role = eg.PermissionRole
		}
		opt := metaToGuildOption(meta, role)
		return &opt, true
	}
	return &OfficialServerGuildOption{
		ID:             guildIDStr,
		Name:           "Unavailable server",
		PermissionRole: "configured",
		BotJoined:      false,
	}, false
}

func (b *Bot) loadOfficialGuildChannels(
	ctx context.Context,
	guildID string,
	connected bool,
	prefetched []OfficialServerChannelOption,
	prefetchedGuildID string,
	logFailures bool,
) []OfficialServerChannelOption {
	if guildID == "" {
		return make([]OfficialServerChannelOption, 0)
	}
	if prefetched != nil && prefetchedGuildID == guildID {
		return prefetched
	}
	if !connected {
		return make([]OfficialServerChannelOption, 0)
	}
	gid, err := snowflake.Parse(guildID)
	if err != nil {
		return make([]OfficialServerChannelOption, 0)
	}
	fetched, err := b.fetchGuildSelectableChannels(ctx, gid)
	if err != nil {
		if logFailures {
			b.logger.Warn("failed to fetch official server channels", slog.String("guild_id", guildID), slog.Any("err", err))
		}
		return make([]OfficialServerChannelOption, 0)
	}
	if fetched == nil {
		return make([]OfficialServerChannelOption, 0)
	}
	return fetched
}

func (b *Bot) buildOfficialServerResponse(
	ctx context.Context,
	st store.OfficialServerSettings,
	userIDRaw, inspectGuildIDRaw string,
	prefetchedChannels []OfficialServerChannelOption,
	prefetchedGuildID string,
) AdminOfficialServerResponse {
	now := b.nowFn().UTC()
	var userID snowflake.ID
	if trimmed := strings.TrimSpace(userIDRaw); trimmed != "" {
		if parsed, err := snowflake.Parse(trimmed); err == nil {
			userID = parsed
		}
	}

	eligible := b.listEligibleOfficialGuilds(ctx, userID, st.GuildID)
	connected := b.discordClient() != nil
	selectedGuild, guildJoined := b.resolveSelectedOfficialGuild(st.GuildID, eligible)

	// Determine which guild's channels to fetch: inspect_guild_id (if eligible or configured) or configured GuildID.
	inspectGuildID := strings.TrimSpace(inspectGuildIDRaw)
	if inspectGuildID != "" && inspectGuildID != st.GuildID {
		if _, allowed := findEligibleGuild(eligible, inspectGuildID); !allowed {
			inspectGuildID = st.GuildID
		}
	}
	if inspectGuildID == "" {
		inspectGuildID = st.GuildID
	}

	channels := b.loadOfficialGuildChannels(ctx, inspectGuildID, connected, prefetchedChannels, prefetchedGuildID, true)
	readinessChannels := channels
	if st.GuildID != "" && inspectGuildID != st.GuildID && guildJoined {
		readinessChannels = b.loadOfficialGuildChannels(ctx, st.GuildID, connected, prefetchedChannels, prefetchedGuildID, false)
	}

	return AdminOfficialServerResponse{
		Timestamp:        now.Format(time.RFC3339),
		Configured:       st.Configured(),
		DiscordConnected: connected,
		Settings:         toOfficialServerPayload(st),
		SelectedGuild:    selectedGuild,
		InspectedGuildID: inspectGuildID,
		EligibleGuilds:   eligible,
		Channels:         channels,
		Readiness: OfficialServerReadiness{
			GuildJoined:     guildJoined,
			ReviewChannel:   evaluateOfficialChannelReadiness(st.ReviewChannelID, readinessChannels, guildJoined, false),
			AnnounceChannel: evaluateOfficialChannelReadiness(st.AnnounceChannelID, readinessChannels, guildJoined, st.AutoCrosspost),
		},
	}
}

func (b *Bot) validateOfficialServerLiveAccess(
	ctx context.Context,
	guildID snowflake.ID,
	userIDRaw string,
	req AdminOfficialServerUpdateRequest,
) ([]OfficialServerChannelOption, error) {
	meta, ok := b.guildMeta.Get(guildID)
	if !ok {
		return nil, badOfficialServerReq("bot is not a member of the selected server")
	}
	trimmedUser := strings.TrimSpace(userIDRaw)
	uid, uErr := snowflake.Parse(trimmedUser)
	if trimmedUser == "" || uErr != nil || uid == 0 {
		return nil, badOfficialServerReq("operator user_id is required")
	}
	if canManage, _ := b.checkUserManageGuild(ctx, meta, uid); !canManage {
		return nil, badOfficialServerReq("you need Manage Server or Administrator permission in the selected server")
	}
	channels, chErr := b.fetchGuildSelectableChannels(ctx, guildID)
	if chErr != nil {
		return nil, badOfficialServerReq("could not inspect channels in the selected server")
	}
	channelSet := make(map[string]struct{}, len(channels))
	for _, ch := range channels {
		channelSet[ch.ID] = struct{}{}
	}
	if rCh := strings.TrimSpace(req.ReviewChannelID); rCh != "" {
		if _, ok := channelSet[rCh]; !ok {
			return nil, badOfficialServerReq("review_channel_id is not a selectable text or announcement channel in the selected server")
		}
	}
	if aCh := strings.TrimSpace(req.AnnounceChannelID); aCh != "" {
		if _, ok := channelSet[aCh]; !ok {
			return nil, badOfficialServerReq("announce_channel_id is not a selectable text or announcement channel in the selected server")
		}
	}
	return channels, nil
}

// AdminUpdateOfficialServer validates and persists official Discord server settings.
func (b *Bot) AdminUpdateOfficialServer(ctx context.Context, userIDRaw string, req AdminOfficialServerUpdateRequest) (AdminOfficialServerResponse, error) {
	if b.store == nil {
		return AdminOfficialServerResponse{}, badOfficialServerReq("store unavailable")
	}
	guildIDStr := strings.TrimSpace(req.GuildID)
	guildID, err := snowflake.Parse(guildIDStr)
	if err != nil || guildID == 0 {
		return AdminOfficialServerResponse{}, badOfficialServerReq("guild_id must be a valid Discord server ID")
	}

	if b.discordClient() == nil {
		return AdminOfficialServerResponse{}, ErrOfficialServerUnavailable
	}
	prefetchedChannels, err := b.validateOfficialServerLiveAccess(ctx, guildID, userIDRaw, req)
	if err != nil {
		return AdminOfficialServerResponse{}, err
	}

	saved, err := b.store.UpsertOfficialServerSettings(ctx, store.OfficialServerSettingsInput{
		GuildID:           guildIDStr,
		ReviewChannelID:   req.ReviewChannelID,
		AnnounceChannelID: req.AnnounceChannelID,
		AutoCrosspost:     req.AutoCrosspost,
	}, b.nowFn().UTC())
	if err != nil {
		if errors.Is(err, store.ErrOfficialServerInvalidInput) {
			msg := strings.TrimPrefix(err.Error(), store.ErrOfficialServerInvalidInput.Error()+": ")
			return AdminOfficialServerResponse{}, badOfficialServerReq(msg)
		}
		return AdminOfficialServerResponse{}, err
	}

	return b.buildOfficialServerResponse(ctx, saved, userIDRaw, guildIDStr, prefetchedChannels, guildIDStr), nil
}

// AdminResetOfficialServer clears saved official server settings.
func (b *Bot) AdminResetOfficialServer(ctx context.Context, userIDRaw string) (AdminOfficialServerResponse, error) {
	if b.store == nil {
		return AdminOfficialServerResponse{}, badOfficialServerReq("store unavailable")
	}
	if err := b.store.ClearOfficialServerSettings(ctx); err != nil {
		return AdminOfficialServerResponse{}, err
	}
	return b.AdminGetOfficialServer(ctx, userIDRaw, "")
}

// AdminTestOfficialReviewChannel sends a verification card to the configured review channel.
func (b *Bot) AdminTestOfficialReviewChannel(ctx context.Context) (AdminOfficialServerTestResponse, error) {
	now := b.nowFn().UTC()
	target, issue, err := b.resolveOfficialChannel(ctx, func(st store.OfficialServerSettings) string { return st.ReviewChannelID })
	switch issue {
	case officialChannelNoStore:
		return AdminOfficialServerTestResponse{}, badOfficialServerReq("store unavailable")
	case officialChannelStoreError:
		return AdminOfficialServerTestResponse{}, err
	case officialChannelNotConfigured:
		return AdminOfficialServerTestResponse{}, badOfficialServerReq("review channel is not configured")
	case officialChannelDisconnected:
		return AdminOfficialServerTestResponse{}, ErrOfficialServerUnavailable
	case officialChannelInvalidID:
		return AdminOfficialServerTestResponse{}, badOfficialServerReq("invalid review_channel_id")
	}

	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	msg, err := target.rest.CreateMessage(
		target.channelID,
		discord.NewMessageCreateV2(ttsui.BuildOfficialServerTestReviewCard(now)...).
			WithAllowedMentions(&discord.AllowedMentions{}),
		rest.WithCtx(callCtx),
	)
	if err != nil {
		b.logger.Warn("official server review test message failed", slog.String("channel_id", target.rawID), slog.Any("err", err))
		return AdminOfficialServerTestResponse{}, badOfficialServerReq("failed to post test notification; check View Channel and Send Messages permissions")
	}
	return AdminOfficialServerTestResponse{
		Timestamp: now.Format(time.RFC3339),
		OK:        true,
		ChannelID: target.rawID,
		MessageID: msg.ID.String(),
	}, nil
}
