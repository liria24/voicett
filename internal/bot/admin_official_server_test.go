package bot

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/testkit"
)

type officialRestMock struct {
	rest.Rest
	mu              sync.Mutex
	memberPerms     map[string]discord.Permissions
	memberPermErr   map[string]error
	memberPermCalls atomic.Int32
	channelsByGuild map[snowflake.ID][]discord.GuildChannel
	channelsErr     error
	rolesByGuild    map[snowflake.ID][]discord.Role
	membersByKey    map[string]*discord.Member
	channelByID     map[snowflake.ID]discord.Channel
	createdMsgs     []discord.MessageCreate
	updatedMsgs     []discord.MessageUpdate
	createMsgErr    error
	updateMsgErr    error
	crosspostErr    error
	crosspostCalls  atomic.Int32
	nextMsgID       atomic.Int64
}

func newOfficialRestMock() *officialRestMock {
	m := &officialRestMock{
		memberPerms:     make(map[string]discord.Permissions),
		memberPermErr:   make(map[string]error),
		channelsByGuild: make(map[snowflake.ID][]discord.GuildChannel),
		rolesByGuild:    make(map[snowflake.ID][]discord.Role),
		membersByKey:    make(map[string]*discord.Member),
		channelByID:     make(map[snowflake.ID]discord.Channel),
	}
	m.nextMsgID.Store(900000000000000000)
	return m
}

func (m *officialRestMock) Close(_ context.Context) {}

func (m *officialRestMock) GetGuildMemberPermissions(guildID, userID snowflake.ID, _ ...rest.RequestOpt) (discord.Permissions, error) {
	m.memberPermCalls.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	key := guildID.String() + ":" + userID.String()
	if err, ok := m.memberPermErr[key]; ok {
		return 0, err
	}
	return m.memberPerms[key], nil
}

func (m *officialRestMock) GetGuildChannels(guildID snowflake.ID, _ ...rest.RequestOpt) ([]discord.GuildChannel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.channelsErr != nil {
		return nil, m.channelsErr
	}
	return m.channelsByGuild[guildID], nil
}

func (m *officialRestMock) GetRoles(guildID snowflake.ID, _ ...rest.RequestOpt) ([]discord.Role, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rolesByGuild[guildID], nil
}

func (m *officialRestMock) GetMember(guildID, userID snowflake.ID, _ ...rest.RequestOpt) (*discord.Member, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.membersByKey[guildID.String()+":"+userID.String()], nil
}

func (m *officialRestMock) CreateMessage(_ snowflake.ID, mc discord.MessageCreate, _ ...rest.RequestOpt) (*discord.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.createMsgErr != nil {
		return nil, m.createMsgErr
	}
	m.createdMsgs = append(m.createdMsgs, mc)
	id := snowflake.ID(m.nextMsgID.Add(1))
	return &discord.Message{ID: id}, nil
}

func (m *officialRestMock) UpdateMessage(_ snowflake.ID, msgID snowflake.ID, mu discord.MessageUpdate, _ ...rest.RequestOpt) (*discord.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.updateMsgErr != nil {
		return nil, m.updateMsgErr
	}
	m.updatedMsgs = append(m.updatedMsgs, mu)
	return &discord.Message{ID: msgID}, nil
}

func (m *officialRestMock) GetChannel(channelID snowflake.ID, _ ...rest.RequestOpt) (discord.Channel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ch, ok := m.channelByID[channelID]; ok {
		return ch, nil
	}
	return nil, errors.New("channel not found")
}

func (m *officialRestMock) CrosspostMessage(_ snowflake.ID, msgID snowflake.ID, _ ...rest.RequestOpt) (*discord.Message, error) {
	m.crosspostCalls.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.crosspostErr != nil {
		return nil, m.crosspostErr
	}
	return &discord.Message{ID: msgID}, nil
}

func makeRichGuildChannel(t *testing.T, raw map[string]any) discord.GuildChannel {
	t.Helper()
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal channel: %v", err)
	}
	var ch discord.UnmarshalChannel
	if err := json.Unmarshal(b, &ch); err != nil {
		t.Fatalf("unmarshal channel: %v", err)
	}
	return ch.Channel.(discord.GuildChannel)
}

func TestOfficialServerPermCacheAndScanEligibleGuilds(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()

	mockRest := newOfficialRestMock()
	const (
		userID      = snowflake.ID(700001)
		ownerGuild  = snowflake.ID(700100)
		adminGuild  = snowflake.ID(700200)
		manageGuild = snowflake.ID(700300)
		memberGuild = snowflake.ID(700400)
		errGuild    = snowflake.ID(700500)
	)
	mockRest.memberPerms[adminGuild.String()+":"+userID.String()] = discord.PermissionAdministrator
	mockRest.memberPerms[manageGuild.String()+":"+userID.String()] = discord.PermissionManageGuild
	mockRest.memberPerms[memberGuild.String()+":"+userID.String()] = discord.PermissionViewChannel
	mockRest.memberPermErr[errGuild.String()+":"+userID.String()] = errors.New("transient 502")

	var nowUnix atomic.Int64
	baseNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	nowUnix.Store(baseNow.Unix())
	fix.bot.nowFn = func() time.Time { return time.Unix(nowUnix.Load(), 0).UTC() }
	fix.bot.mu.Lock()
	fix.bot.client = &bot.Client{ApplicationID: snowflake.ID(999999), Caches: fix.caches, Rest: mockRest}
	fix.bot.mu.Unlock()

	fix.bot.guildMeta.UpsertCacheGuild(discord.CacheGuild{Guild: discord.Guild{ID: ownerGuild, Name: "Owner Guild", OwnerID: userID}, MemberCount: 50})
	fix.bot.guildMeta.UpsertCacheGuild(discord.CacheGuild{Guild: discord.Guild{ID: adminGuild, Name: "Admin Guild", OwnerID: 1}, MemberCount: 20})
	fix.bot.guildMeta.UpsertCacheGuild(discord.CacheGuild{Guild: discord.Guild{ID: manageGuild, Name: "Manage Guild", OwnerID: 1}, MemberCount: 10})
	fix.bot.guildMeta.UpsertCacheGuild(discord.CacheGuild{Guild: discord.Guild{ID: memberGuild, Name: "Regular Guild", OwnerID: 1}, MemberCount: 5})
	fix.bot.guildMeta.UpsertCacheGuild(discord.CacheGuild{Guild: discord.Guild{ID: errGuild, Name: "Err Guild", OwnerID: 1}, MemberCount: 3})
	fix.bot.guildMeta.UpdateGuild(discord.Guild{ID: ownerGuild, Name: "Owner Guild Renamed", OwnerID: userID})
	if meta, ok := fix.bot.guildMeta.Get(ownerGuild); !ok || meta.Name != "Owner Guild Renamed" {
		t.Fatalf("guildMeta.UpdateGuild did not persist renamed title: got %+v ok=%v", meta, ok)
	}

	// 1. Owner guild requires zero REST calls.
	if ok, role := fix.bot.checkUserManageGuild(ctx, GuildMeta{ID: ownerGuild, OwnerID: userID}, userID); !ok || role != "owner" {
		t.Fatalf("owner guild check = (%v, %q), want (true, owner)", ok, role)
	}
	if mockRest.memberPermCalls.Load() != 0 {
		t.Fatalf("owner guild check must not hit REST, got %d calls", mockRest.memberPermCalls.Load())
	}

	// 2. Scan returns owner + administrator + manage_guild with configured guild sorted first; excludes regular/err guilds.
	eligible := fix.bot.listEligibleOfficialGuilds(ctx, userID, manageGuild.String())
	if len(eligible) != 3 {
		t.Fatalf("expected 3 eligible guilds, got %+v", eligible)
	}
	if eligible[0].ID != manageGuild.String() || eligible[0].PermissionRole != "manage_guild" {
		t.Fatalf("configured guild must sort first, got %+v", eligible[0])
	}
	if eligible[1].ID != adminGuild.String() || eligible[1].PermissionRole != "administrator" ||
		eligible[2].ID != ownerGuild.String() || eligible[2].PermissionRole != "owner" {
		t.Fatalf("unexpected remaining eligible guilds order/roles: %+v", eligible[1:])
	}

	// 3. Cached permissions avoid repeat REST calls within TTL; advancing clock past negative (10s) and positive (60s) TTL refreshes.
	callsBefore := mockRest.memberPermCalls.Load()
	if ok, role := fix.bot.checkUserManageGuild(ctx, GuildMeta{ID: adminGuild, OwnerID: 1}, userID); !ok || role != "administrator" {
		t.Fatalf("cached admin guild = (%v, %q)", ok, role)
	}
	if mockRest.memberPermCalls.Load() != callsBefore {
		t.Fatal("expected admin guild permission served from cache without REST call")
	}

	// Transient REST error recovers after 10s negative cache TTL.
	mockRest.mu.Lock()
	delete(mockRest.memberPermErr, errGuild.String()+":"+userID.String())
	mockRest.memberPerms[errGuild.String()+":"+userID.String()] = discord.PermissionManageGuild
	mockRest.mu.Unlock()
	nowUnix.Store(baseNow.Add(15 * time.Second).Unix())
	if ok, role := fix.bot.checkUserManageGuild(ctx, GuildMeta{ID: errGuild, OwnerID: 1}, userID); !ok || role != "manage_guild" {
		t.Fatalf("expected transient error guild to recover after 10s negative TTL, got (%v, %q)", ok, role)
	}

	// Positive cache entry expires after officialServerPermCacheTTL (60s) and reflects revoked perms.
	mockRest.mu.Lock()
	mockRest.memberPerms[adminGuild.String()+":"+userID.String()] = discord.PermissionViewChannel
	mockRest.mu.Unlock()
	nowUnix.Store(baseNow.Add(officialServerPermCacheTTL + time.Second).Unix())
	callsBeforePos := mockRest.memberPermCalls.Load()
	if ok, role := fix.bot.checkUserManageGuild(ctx, GuildMeta{ID: adminGuild, OwnerID: 1}, userID); ok || role != "" {
		t.Fatalf("expected expired positive cache to refresh revoked perms, got (%v, %q)", ok, role)
	}
	if mockRest.memberPermCalls.Load() != callsBeforePos+1 {
		t.Fatalf("expected exactly 1 REST call after positive TTL expiry, got %d -> %d", callsBeforePos, mockRest.memberPermCalls.Load())
	}
}

func TestOfficialServerChannelSelectionAndReadiness(t *testing.T) {
	t.Parallel()
	const (
		guildID  = snowflake.ID(701000)
		botID    = snowflake.ID(999999)
		catID    = snowflake.ID(701001)
		textOK   = snowflake.ID(701010)
		newsOK   = snowflake.ID(701011)
		textDeny = snowflake.ID(701012)
		vcID     = snowflake.ID(701013)
	)
	channels := []discord.GuildChannel{
		makeRichGuildChannel(t, map[string]any{"id": catID.String(), "guild_id": guildID.String(), "type": int(discord.ChannelTypeGuildCategory), "name": "Ops", "position": 1}),
		makeRichGuildChannel(t, map[string]any{"id": vcID.String(), "guild_id": guildID.String(), "type": int(discord.ChannelTypeGuildVoice), "name": "Voice", "position": 0}),
		makeRichGuildChannel(t, map[string]any{"id": textOK.String(), "guild_id": guildID.String(), "type": int(discord.ChannelTypeGuildText), "name": "review", "parent_id": catID.String(), "position": 2}),
		makeRichGuildChannel(t, map[string]any{"id": newsOK.String(), "guild_id": guildID.String(), "type": int(discord.ChannelTypeGuildNews), "name": "announcements", "parent_id": catID.String(), "position": 1}),
		makeRichGuildChannel(t, map[string]any{
			"id": textDeny.String(), "guild_id": guildID.String(), "type": int(discord.ChannelTypeGuildText), "name": "locked", "position": 0,
			"permission_overwrites": []map[string]any{
				{"id": guildID.String(), "type": 0, "allow": "0", "deny": "2048"}, // Deny SendMessages
			},
		}),
	}
	roles := []discord.Role{
		{ID: guildID, Permissions: discord.PermissionViewChannel | discord.PermissionSendMessages},
	}
	botMem := &discord.Member{GuildID: guildID, RoleIDs: nil}

	opts := buildSelectableChannelOptions(guildID, botID, channels, roles, botMem)
	if len(opts) != 3 {
		t.Fatalf("expected 3 selectable channels (voice & category excluded), got %+v", opts)
	}
	// Uncategorized channel (catPos=-1) sorts before category (catPos=1), then by position.
	if opts[0].ID != textDeny.String() || !opts[0].CanView || opts[0].CanSend {
		t.Fatalf("unexpected locked channel option: %+v", opts[0])
	}
	if opts[1].ID != newsOK.String() || !opts[1].CanCrosspost || opts[1].CategoryName != "Ops" {
		t.Fatalf("unexpected announcement channel option: %+v", opts[1])
	}
	if opts[2].ID != textOK.String() || !opts[2].CanSend || opts[2].CanCrosspost {
		t.Fatalf("unexpected text channel option: %+v", opts[2])
	}

	// Readiness evaluation branches.
	if st := evaluateOfficialChannelReadiness("", opts, true, false); st.Ready || st.Warning == "" {
		t.Fatalf("unconfigured channel must warn: %+v", st)
	}
	if st := evaluateOfficialChannelReadiness(textOK.String(), opts, false, false); st.Ready || st.Warning == "" {
		t.Fatalf("not-joined guild must warn: %+v", st)
	}
	if st := evaluateOfficialChannelReadiness(textDeny.String(), opts, true, false); st.Ready || len(st.MissingPermissions) != 1 {
		t.Fatalf("denied send channel must report missing permission: %+v", st)
	}
	if st := evaluateOfficialChannelReadiness(textOK.String(), opts, true, true); !st.Ready || st.Warning == "" {
		t.Fatalf("text channel with requireCrosspost must be ready with crosspost warning: %+v", st)
	}
	if st := evaluateOfficialChannelReadiness(newsOK.String(), opts, true, true); !st.Ready || st.Warning != "" {
		t.Fatalf("announcement channel with requireCrosspost must be cleanly ready: %+v", st)
	}
	if st := evaluateOfficialChannelReadiness("999999999", opts, true, false); st.Ready || st.Warning == "" {
		t.Fatalf("missing channel ID must warn: %+v", st)
	}
}

func TestAdminOfficialServerCRUDAndTestReview(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()

	const (
		ownerID    = snowflake.ID(702001000000000001)
		nonMgrID   = snowflake.ID(702002000000000002)
		guildID    = snowflake.ID(702100000000000100)
		reviewChID = snowflake.ID(702110000000000110)
		annChID    = snowflake.ID(702111000000000111)
	)
	mockRest := newOfficialRestMock()
	reviewCh := makeRichGuildChannel(t, map[string]any{"id": reviewChID.String(), "guild_id": guildID.String(), "type": int(discord.ChannelTypeGuildText), "name": "review", "position": 0})
	annCh := makeRichGuildChannel(t, map[string]any{"id": annChID.String(), "guild_id": guildID.String(), "type": int(discord.ChannelTypeGuildNews), "name": "news", "position": 1})
	mockRest.channelsByGuild[guildID] = []discord.GuildChannel{reviewCh, annCh}
	mockRest.rolesByGuild[guildID] = []discord.Role{{ID: guildID, Permissions: discord.PermissionViewChannel | discord.PermissionSendMessages}}
	mockRest.membersByKey[guildID.String()+":999999"] = &discord.Member{GuildID: guildID}
	mockRest.channelByID[annChID] = annCh

	// 1. Disconnected Discord client returns ErrOfficialServerUnavailable.
	if _, err := fix.bot.AdminUpdateOfficialServer(ctx, ownerID.String(), AdminOfficialServerUpdateRequest{GuildID: guildID.String()}); !errors.Is(err, ErrOfficialServerUnavailable) {
		t.Fatalf("disconnected update expected ErrOfficialServerUnavailable, got %v", err)
	}
	if _, err := fix.bot.AdminTestOfficialReviewChannel(ctx); !errors.Is(err, ErrOfficialServerBadRequest) {
		t.Fatalf("unconfigured test-review expected ErrOfficialServerBadRequest, got %v", err)
	}

	// Connect client and register guild metadata.
	fix.bot.mu.Lock()
	fix.bot.client = &bot.Client{ApplicationID: snowflake.ID(999999), Caches: fix.caches, Rest: mockRest}
	fix.bot.mu.Unlock()
	fix.bot.appID.Store(999999)
	fix.bot.guildMeta.UpsertCacheGuild(discord.CacheGuild{Guild: discord.Guild{ID: guildID, Name: "Official HQ", OwnerID: ownerID}, MemberCount: 100})

	// 2. Live access validation rejects invalid guild, unjoined guild, missing user, non-manager, and unknown channel.
	if _, err := fix.bot.AdminUpdateOfficialServer(ctx, ownerID.String(), AdminOfficialServerUpdateRequest{GuildID: "not-a-snowflake"}); !errors.Is(err, ErrOfficialServerBadRequest) {
		t.Fatalf("invalid guild_id expected bad request, got %v", err)
	}
	if _, err := fix.bot.AdminUpdateOfficialServer(ctx, ownerID.String(), AdminOfficialServerUpdateRequest{GuildID: "888888888888888888"}); !errors.Is(err, ErrOfficialServerBadRequest) {
		t.Fatalf("unjoined guild expected bad request, got %v", err)
	}
	if _, err := fix.bot.AdminUpdateOfficialServer(ctx, "", AdminOfficialServerUpdateRequest{GuildID: guildID.String()}); !errors.Is(err, ErrOfficialServerBadRequest) {
		t.Fatalf("empty operator user_id expected bad request, got %v", err)
	}
	if _, err := fix.bot.AdminUpdateOfficialServer(ctx, nonMgrID.String(), AdminOfficialServerUpdateRequest{GuildID: guildID.String()}); !errors.Is(err, ErrOfficialServerBadRequest) {
		t.Fatalf("non-manager user expected bad request, got %v", err)
	}
	if _, err := fix.bot.AdminUpdateOfficialServer(ctx, ownerID.String(), AdminOfficialServerUpdateRequest{GuildID: guildID.String(), ReviewChannelID: "702999000000000999"}); !errors.Is(err, ErrOfficialServerBadRequest) {
		t.Fatalf("unknown review_channel_id expected bad request, got %v", err)
	}
	if _, err := fix.bot.AdminUpdateOfficialServer(ctx, ownerID.String(), AdminOfficialServerUpdateRequest{GuildID: guildID.String(), AnnounceChannelID: "702999000000000999"}); !errors.Is(err, ErrOfficialServerBadRequest) {
		t.Fatalf("unknown announce_channel_id expected bad request, got %v", err)
	}

	// 3. Valid update persists settings, returns readiness, and allows AdminGetOfficialServer & TestReview & Reset.
	autoCross := true
	resp, err := fix.bot.AdminUpdateOfficialServer(ctx, ownerID.String(), AdminOfficialServerUpdateRequest{
		GuildID:           guildID.String(),
		ReviewChannelID:   reviewChID.String(),
		AnnounceChannelID: annChID.String(),
		AutoCrosspost:     &autoCross,
	})
	if err != nil {
		t.Fatalf("AdminUpdateOfficialServer: %v", err)
	}
	if !resp.Configured || !resp.Readiness.ReviewChannel.Ready || !resp.Readiness.AnnounceChannel.Ready {
		t.Fatalf("expected configured + ready official server, got %+v", resp)
	}

	gotResp, err := fix.bot.AdminGetOfficialServer(ctx, ownerID.String(), "999999999999999999")
	if err != nil || gotResp.InspectedGuildID != guildID.String() || !gotResp.Configured {
		t.Fatalf("AdminGetOfficialServer fallback inspect failed: %+v err=%v", gotResp, err)
	}

	testResp, err := fix.bot.AdminTestOfficialReviewChannel(ctx)
	if err != nil || !testResp.OK || testResp.ChannelID != reviewChID.String() || testResp.MessageID == "" {
		t.Fatalf("AdminTestOfficialReviewChannel: %+v err=%v", testResp, err)
	}
	mockRest.mu.Lock()
	createdCopy := append([]discord.MessageCreate(nil), mockRest.createdMsgs...)
	mockRest.mu.Unlock()
	if len(createdCopy) != 1 {
		t.Fatalf("expected 1 test review message posted, got %d", len(createdCopy))
	}
	testkit.AssertMessageCreateV2(t, createdCopy[0], false)

	// REST failure during test review maps to ErrOfficialServerBadRequest.
	mockRest.mu.Lock()
	mockRest.createMsgErr = errors.New("missing access")
	mockRest.mu.Unlock()
	if _, err := fix.bot.AdminTestOfficialReviewChannel(ctx); !errors.Is(err, ErrOfficialServerBadRequest) {
		t.Fatalf("REST failure expected ErrOfficialServerBadRequest, got %v", err)
	}
	mockRest.mu.Lock()
	mockRest.createMsgErr = nil
	mockRest.mu.Unlock()

	resetResp, err := fix.bot.AdminResetOfficialServer(ctx, ownerID.String())
	if err != nil || resetResp.Configured {
		t.Fatalf("AdminResetOfficialServer expected Configured=false, got %+v err=%v", resetResp, err)
	}
	if persisted, err := fix.store.GetOfficialServerSettings(ctx); err != nil || persisted.Configured() {
		t.Fatalf("expected official server settings cleared in DB, got %+v err=%v", persisted, err)
	}
}

func TestAdminChangelogLifecycleDiscordSyncAndDraftFailure(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()

	const (
		guildID    = snowflake.ID(703100000000000100)
		reviewChID = snowflake.ID(703110000000000110)
		annChID    = snowflake.ID(703111000000000111)
	)
	mockRest := newOfficialRestMock()
	annCh := makeRichGuildChannel(t, map[string]any{"id": annChID.String(), "guild_id": guildID.String(), "type": int(discord.ChannelTypeGuildNews), "name": "news", "position": 0})
	mockRest.channelByID[annChID] = annCh

	fix.bot.mu.Lock()
	fix.bot.client = &bot.Client{ApplicationID: snowflake.ID(999999), Caches: fix.caches, Rest: mockRest}
	fix.bot.mu.Unlock()
	fix.bot.cfg.PublicBaseURL = "https://voicett.liria.me"

	autoCross := true
	if _, err := fix.store.UpsertOfficialServerSettings(ctx, store.OfficialServerSettingsInput{
		GuildID:           guildID.String(),
		ReviewChannelID:   reviewChID.String(),
		AnnounceChannelID: annChID.String(),
		AutoCrosspost:     &autoCross,
	}, time.Now().UTC()); err != nil {
		t.Fatalf("seed official server settings: %v", err)
	}

	// 1. Create draft with NotifyReview=true posts review card to Discord and stores ReviewMessageID.
	created, err := fix.bot.AdminCreateChangelog(ctx, AdminChangelogUpsertRequest{
		Version:      "v2.1.0",
		Status:       store.ChangelogStatusDraft,
		TitleJA:      "新機能ドラフト",
		BodyJA:       "変更点まとめ",
		TitleEN:      "New feature draft",
		BodyEN:       "Summary of changes",
		NotifyReview: true,
	})
	if err != nil || !created.Created || created.Item.ReviewMessageID == "" {
		t.Fatalf("AdminCreateChangelog draft: %+v err=%v", created, err)
	}

	// 2. AdminListChangelog normalizes filter and bounds limit.
	listed, err := fix.bot.AdminListChangelog(ctx, "draft", 0)
	if err != nil || listed.Status != "draft" || len(listed.Items) != 1 {
		t.Fatalf("AdminListChangelog(draft): %+v err=%v", listed, err)
	}
	listedAll, err := fix.bot.AdminListChangelog(ctx, "unknown_filter", 9999)
	if err != nil || listedAll.Status != "all" || len(listedAll.Items) != 1 {
		t.Fatalf("AdminListChangelog(all fallback): %+v err=%v", listedAll, err)
	}

	// 3. Sync Discord rejects unpublished draft; UpdateChangelog rejects bad RFC3339 ExternalSyncedAt.
	if _, err := fix.bot.AdminSyncChangelogDiscord(ctx, created.Item.ID); !errors.Is(err, ErrChangelogBadRequest) {
		t.Fatalf("sync draft expected ErrChangelogBadRequest, got %v", err)
	}
	badSync := "not-a-timestamp"
	if _, err := fix.bot.AdminUpdateChangelog(ctx, created.Item.ID, AdminChangelogPatchRequest{ExternalSyncedAt: &badSync}); !errors.Is(err, ErrChangelogBadRequest) {
		t.Fatalf("bad ExternalSyncedAt expected ErrChangelogBadRequest, got %v", err)
	}

	// 4. Publishing via AdminUpdateChangelog posts announcement + auto-crossposts + updates review card in-place.
	pubStatus := store.ChangelogStatusPublished
	published, err := fix.bot.AdminUpdateChangelog(ctx, created.Item.ID, AdminChangelogPatchRequest{
		Status: &pubStatus,
	})
	if err != nil || !published.TransitionedToPublished || !published.Crossposted || published.Item.AnnounceMessageID == "" {
		t.Fatalf("AdminUpdateChangelog publish: %+v err=%v", published, err)
	}
	if mockRest.crosspostCalls.Load() != 1 {
		t.Fatalf("expected 1 auto-crosspost call, got %d", mockRest.crosspostCalls.Load())
	}

	// 5. Explicit AdminSyncChangelogDiscord edits existing announcement message in-place.
	synced, err := fix.bot.AdminSyncChangelogDiscord(ctx, created.Item.ID)
	if err != nil || synced.DiscordWarning != "" {
		t.Fatalf("AdminSyncChangelogDiscord: %+v err=%v", synced, err)
	}

	// 6. AdminNotifyChangelogDraftFailure validates empty reason and posts V2 alert card.
	if _, err := fix.bot.AdminNotifyChangelogDraftFailure(ctx, AdminChangelogDraftFailureRequest{Version: "v2.2.0", Reason: "   "}); !errors.Is(err, ErrChangelogBadRequest) {
		t.Fatalf("empty draft failure reason expected ErrChangelogBadRequest, got %v", err)
	}
	failRes, err := fix.bot.AdminNotifyChangelogDraftFailure(ctx, AdminChangelogDraftFailureRequest{
		Version:        "v2.2.0",
		Reason:         "Gemini quota exceeded",
		WorkflowRunURL: "https://github.com/liria24/voicett/actions/runs/123",
	})
	if err != nil || !failRes.Notified || failRes.MessageID == "" {
		t.Fatalf("AdminNotifyChangelogDraftFailure: %+v err=%v", failRes, err)
	}

	// Validate every Discord V2 message created (review card, announcement card, failure alert) and updated (review card, announcement sync).
	mockRest.mu.Lock()
	allCreated := append([]discord.MessageCreate(nil), mockRest.createdMsgs...)
	allUpdated := append([]discord.MessageUpdate(nil), mockRest.updatedMsgs...)
	mockRest.mu.Unlock()
	if len(allCreated) != 3 {
		t.Fatalf("expected 3 created Discord messages (review, announce, draft-failure), got %d", len(allCreated))
	}
	for _, mc := range allCreated {
		testkit.AssertMessageCreateV2(t, mc, false)
	}
	if len(allUpdated) != 2 {
		t.Fatalf("expected 2 in-place updated Discord messages (review card + announcement resync), got %d", len(allUpdated))
	}
	for _, mu := range allUpdated {
		if mu.Components == nil {
			t.Fatal("expected V2 components in changelog Discord update")
		}
		testkit.AssertComponentsV2(t, *mu.Components)
	}
}
