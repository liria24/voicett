package bot

import (
	"sync"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// GuildMeta holds minimal guild metadata without enabling disgo's heavy guild cache.
type GuildMeta struct {
	ID          snowflake.ID `json:"id"`
	Name        string       `json:"name"`
	IconURL     string       `json:"icon_url,omitempty"`
	MemberCount int          `json:"member_count"`
	OwnerID     snowflake.ID `json:"owner_id,omitempty"`
}

type guildMetaCache struct {
	mu     sync.RWMutex
	guilds map[snowflake.ID]GuildMeta
}

func newGuildMetaCache() *guildMetaCache {
	return &guildMetaCache{
		guilds: make(map[snowflake.ID]GuildMeta),
	}
}

func (c *guildMetaCache) UpsertCacheGuild(g discord.CacheGuild) {
	if c == nil || g.ID == 0 {
		return
	}
	icon := ""
	if ptr := g.IconURL(); ptr != nil {
		icon = *ptr
	}
	c.mu.Lock()
	c.guilds[g.ID] = GuildMeta{
		ID:          g.ID,
		Name:        g.Name,
		IconURL:     icon,
		MemberCount: g.MemberCount,
		OwnerID:     g.OwnerID,
	}
	c.mu.Unlock()
}

func (c *guildMetaCache) UpdateGuild(g discord.Guild) {
	if c == nil || g.ID == 0 {
		return
	}
	icon := ""
	if ptr := g.IconURL(); ptr != nil {
		icon = *ptr
	}
	c.mu.Lock()
	existing := c.guilds[g.ID]
	existing.ID = g.ID
	existing.Name = g.Name
	existing.IconURL = icon
	if g.OwnerID != 0 {
		existing.OwnerID = g.OwnerID
	}
	c.guilds[g.ID] = existing
	c.mu.Unlock()
}

func (c *guildMetaCache) Delete(guildID snowflake.ID) {
	if c == nil || guildID == 0 {
		return
	}
	c.mu.Lock()
	delete(c.guilds, guildID)
	c.mu.Unlock()
}

func (c *guildMetaCache) Get(guildID snowflake.ID) (GuildMeta, bool) {
	if c == nil || guildID == 0 {
		return GuildMeta{}, false
	}
	c.mu.RLock()
	m, ok := c.guilds[guildID]
	c.mu.RUnlock()
	return m, ok
}

func (c *guildMetaCache) Count() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	n := len(c.guilds)
	c.mu.RUnlock()
	return n
}

func (c *guildMetaCache) All() []GuildMeta {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	out := make([]GuildMeta, 0, len(c.guilds))
	for _, m := range c.guilds {
		out = append(out, m)
	}
	c.mu.RUnlock()
	return out
}

func (c *guildMetaCache) SnapshotByIDString() map[string]GuildMeta {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	out := make(map[string]GuildMeta, len(c.guilds))
	for id, m := range c.guilds {
		out[id.String()] = m
	}
	c.mu.RUnlock()
	return out
}

func (c *guildMetaCache) Seed(metas []GuildMeta) {
	if c == nil || len(metas) == 0 {
		return
	}
	c.mu.Lock()
	for _, m := range metas {
		if m.ID == 0 {
			continue
		}
		if _, exists := c.guilds[m.ID]; !exists {
			c.guilds[m.ID] = m
		}
	}
	c.mu.Unlock()
}
