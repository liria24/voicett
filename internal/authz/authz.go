package authz

import (
	"strings"
	"sync"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// Authorizer tracks Discord Application Owners and accepted Team owners/admins
// alongside optional static fallback owner IDs.
type Authorizer struct {
	staticOwners map[snowflake.ID]struct{}

	mu     sync.RWMutex
	owners map[snowflake.ID]struct{}
}

// NewAuthorizer initializes an Authorizer with optional static fallback owner IDs.
func NewAuthorizer(fallbackOwners []snowflake.ID) *Authorizer {
	staticOwners := make(map[snowflake.ID]struct{}, len(fallbackOwners))
	owners := make(map[snowflake.ID]struct{}, len(fallbackOwners))
	for _, id := range fallbackOwners {
		if id != 0 {
			staticOwners[id] = struct{}{}
			owners[id] = struct{}{}
		}
	}
	return &Authorizer{
		staticOwners: staticOwners,
		owners:       owners,
	}
}

// SyncApplication refreshes owners from static fallback owners, the Discord Application's Owner,
// and accepted Team owners/admins (explicitly excluding developer and read_only team members).
func (a *Authorizer) SyncApplication(app *discord.Application) {
	if a == nil || app == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	rebuilt := make(map[snowflake.ID]struct{}, len(a.staticOwners)+4)
	for id := range a.staticOwners {
		rebuilt[id] = struct{}{}
	}
	if app.Owner != nil && app.Owner.ID != 0 {
		rebuilt[app.Owner.ID] = struct{}{}
	}
	if app.Team != nil {
		if app.Team.OwnerID != 0 {
			rebuilt[app.Team.OwnerID] = struct{}{}
		}
		for _, m := range app.Team.Members {
			if m.MembershipState != discord.MembershipStateAccepted || m.User.ID == 0 {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(string(m.Role)))
			if role == string(discord.TeamRoleAdmin) || role == "owner" {
				rebuilt[m.User.ID] = struct{}{}
			}
		}
	}
	a.owners = rebuilt
}

// IsOwner returns true if userID is an Application Owner.
func (a *Authorizer) IsOwner(userID snowflake.ID) bool {
	if a == nil || userID == 0 {
		return false
	}
	a.mu.RLock()
	_, ok := a.owners[userID]
	a.mu.RUnlock()
	return ok
}

// OwnerIDs returns all known Application Owner snowflake IDs.
func (a *Authorizer) OwnerIDs() []snowflake.ID {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]snowflake.ID, 0, len(a.owners))
	for id := range a.owners {
		out = append(out, id)
	}
	return out
}

// CanManageGuild reports whether perms grants Administrator or ManageGuild permission.
func CanManageGuild(perms discord.Permissions) bool {
	return perms.Has(discord.PermissionAdministrator) || perms.Has(discord.PermissionManageGuild)
}
