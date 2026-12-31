package bot

import (
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

func TestBotFlagMemberCacheOnlyRetainsBotFlags(t *testing.T) {
	t.Parallel()
	c := newBotFlagMemberCache()
	g1 := snowflake.ID(100)
	g2 := snowflake.ID(200)
	botID := snowflake.ID(1)
	humanID := snowflake.ID(2)

	c.AddMember(discord.Member{GuildID: g1, User: discord.User{ID: humanID, Username: "alice", Bot: false}})
	c.AddMember(discord.Member{GuildID: g1, User: discord.User{ID: botID, Username: "helper", Bot: true}})
	c.AddMember(discord.Member{GuildID: g2, User: discord.User{ID: botID, Username: "helper2", Bot: true}})

	if c.MemberCache() != nil {
		t.Fatal("expected nil underlying GroupedCache")
	}
	if got := c.MembersLen(g1); got != 1 {
		t.Fatalf("expected only 1 bot entry in g1, got %d", got)
	}
	if got := c.MembersAllLen(); got != 2 {
		t.Fatalf("expected 2 bot entries total, got %d", got)
	}
	if _, ok := c.Member(g1, humanID); ok {
		t.Fatal("human member must not be retained")
	}
	m, ok := c.Member(g1, botID)
	if !ok || !m.User.Bot || m.User.ID != botID || m.GuildID != g1 || m.User.Username != "" {
		t.Fatalf("unexpected bot member entry: ok=%v member=%+v", ok, m)
	}
	var iterated []snowflake.ID
	for bm := range c.Members(g1) {
		iterated = append(iterated, bm.User.ID)
	}
	if len(iterated) != 1 || iterated[0] != botID {
		t.Fatalf("unexpected Members iterator output: %+v", iterated)
	}

	// Updating bot to non-bot evicts entry and prunes empty guild map.
	c.AddMember(discord.Member{GuildID: g1, User: discord.User{ID: botID, Bot: false}})
	if _, ok := c.Member(g1, botID); ok || c.MembersLen(g1) != 0 {
		t.Fatalf("expected bot evicted on non-bot update, ok=%v len=%d", ok, c.MembersLen(g1))
	}

	if _, removed := c.RemoveMember(g2, botID); !removed || c.MembersAllLen() != 0 {
		t.Fatalf("expected RemoveMember to clean up g2, removed=%v total=%d", removed, c.MembersAllLen())
	}
	c.AddMember(discord.Member{GuildID: g2, User: discord.User{ID: botID, Bot: true}})
	c.RemoveMembersByGuildID(g2)
	if c.MembersAllLen() != 0 {
		t.Fatalf("expected RemoveMembersByGuildID to clear g2, total=%d", c.MembersAllLen())
	}
}
