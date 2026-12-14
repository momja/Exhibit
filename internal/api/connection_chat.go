package api

import (
	"context"
	"net/url"

	"github.com/momja/Exhibit/internal/store"
)

type connectionChatStart struct {
	ID      string
	App     string
	Account string
	Icon    string
}

func (ro *Router) promptConnection(ctx context.Context, ownerID int64, artifactID, connectionID string) (string, error) {
	a, err := ro.cfg.Store.GetArtifact(ctx, ownerID, artifactID)
	if err != nil || a == nil {
		return "", err
	}
	link, err := ro.connectionChat(ctx, a, connectionID)
	if err != nil || link == nil {
		return "", err
	}
	return link.App, nil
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
		if c.ID != id {
			continue
		}
		card := connectionCard{Connection: c, Linked: true,
			App:            namedConnectionApps(service.Providers(), service.VendorProviders()).forAccount(c),
			MissingOrigins: missingConnectionOrigins(c, a)}
		if !card.CanChat() {
			return nil, nil
		}
		start := &connectionChatStart{ID: id, App: card.App.Name, Account: c.Name, Icon: card.App.Icon}
		if c.Kind == "native" {
			// Custom accounts have no reviewed service name. The approved
			// hostname distinguishes multiple accounts without including a path.
			u, err := url.Parse(c.Origins[0])
			if err != nil || u.Hostname() == "" {
				return nil, nil
			}
			start.App = u.Hostname()
		}
		return start, nil
	}
	return nil, nil
}
