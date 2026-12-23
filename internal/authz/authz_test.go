package authz

import (
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

func TestAuthorizerOwnerSyncAndGuildPerms(t *testing.T) {
	az := NewAuthorizer([]snowflake.ID{100})

	az.SyncApplication(&discord.Application{
		Owner: &discord.User{ID: 101},
		Team: &discord.Team{
			OwnerID: 102,
			Members: []discord.TeamMember{
				{MembershipState: discord.MembershipStateAccepted, Role: discord.TeamRoleAdmin, User: discord.User{ID: 103}},
				{MembershipState: discord.MembershipStateAccepted, Role: discord.TeamRole("owner"), User: discord.User{ID: 105}},
				{MembershipState: discord.MembershipStateAccepted, Role: discord.TeamRoleDeveloper, User: discord.User{ID: 106}},
				{MembershipState: discord.MembershipStateAccepted, Role: discord.TeamRoleReadOnly, User: discord.User{ID: 107}},
				{MembershipState: discord.MembershipStateAccepted, User: discord.User{ID: 108}},
				{MembershipState: discord.MembershipStateInvited, Role: discord.TeamRoleAdmin, User: discord.User{ID: 104}},
			},
		},
	})

	for _, id := range []snowflake.ID{100, 101, 102, 103, 105} {
		if !az.IsOwner(id) {
			t.Fatalf("expected owner %s to pass IsOwner", id)
		}
	}
	for _, nonOwner := range []snowflake.ID{104, 106, 107, 108} {
		if az.IsOwner(nonOwner) {
			t.Fatalf("team member %s must not be owner", nonOwner)
		}
	}

	// Re-syncing without removed team admin 103 revokes 103 while keeping static owner 100.
	az.SyncApplication(&discord.Application{
		Owner: &discord.User{ID: 101},
		Team: &discord.Team{
			OwnerID: 102,
			Members: []discord.TeamMember{
				{MembershipState: discord.MembershipStateAccepted, Role: discord.TeamRole("owner"), User: discord.User{ID: 105}},
			},
		},
	})
	if az.IsOwner(103) {
		t.Fatal("removed team admin 103 must be revoked after SyncApplication")
	}
	if !az.IsOwner(100) {
		t.Fatal("static fallback owner 100 must be retained across SyncApplication")
	}

	if CanManageGuild(discord.PermissionSendMessages) {
		t.Fatal("send messages alone must not pass ManageGuild check")
	}
	if !CanManageGuild(discord.PermissionManageGuild) || !CanManageGuild(discord.PermissionAdministrator) {
		t.Fatal("ManageGuild or Administrator must pass permission check")
	}
}
