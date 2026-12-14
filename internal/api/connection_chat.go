package api

import (
	"context"
	"net/url"
	"slices"

	"github.com/momja/Exhibit/internal/store"
)

type connectionChatStart struct {
	Account string
	Icon    string
	Draft   string
}

// A URL can point to a link, never supply words for the composer. Recheck the
// owner's grant and service destinations in case they changed since review.
// Account labels and agent-supplied reasons are display data, not instructions.
func (ro *Router) connectionChat(ctx context.Context, a *store.Artifact, id string) (*connectionChatStart, error) {
	service := ro.cfg.Connections
	if id == "" || service == nil || !ro.cfg.Relay.Enabled {
		return nil, nil
	}
	grants, err := service.Grants(ctx, a.OwnerID, a.ID)
	if err != nil {
		return nil, err
	}
	for _, grant := range grants {
		c := grant.Connection
		if c.ID != id || c.Status != "active" || len(c.Origins) == 0 {
			continue
		}
		for _, o := range c.Origins {
			if !slices.Contains(a.NetworkAllowlist, o) {
				return nil, nil
			}
		}
		start := &connectionChatStart{Account: c.Name, Icon: c.Provider}
		switch c.Kind {
		case "vendor":
			for _, app := range service.VendorProviders() {
				if app.ID == c.Provider && app.Engine == c.Engine {
					start.Icon = app.Toolkit
					start.Draft = "Use my " + app.Name + " connection to "
					return start, nil
				}
			}
			return nil, nil
		case "oauth":
			start.Draft = "Use my GitHub connection to "
		default:
			// Custom accounts have no reviewed service name. The approved
			// hostname distinguishes multiple accounts without including a path.
			u, err := url.Parse(c.Origins[0])
			if err != nil || u.Hostname() == "" {
				return nil, nil
			}
			start.Draft = "Use my linked account at " + u.Hostname() + " to "
		}
		return start, nil
	}
	return nil, nil
}
