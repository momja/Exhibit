package api

import (
	"context"

	"github.com/momja/Exhibit/internal/store"
)

type connectionChatStart struct {
	ID          string
	App         string
	Account     string
	Icon        string
	ShowAccount bool
}

func (ro *Router) promptConnection(ctx context.Context, ownerID int64, artifactID, connectionID string) (string, error) {
	a, err := ro.stores.artifacts.GetArtifact(ctx, ownerID, artifactID)
	if err != nil || a == nil {
		return "", err
	}
	link, err := ro.verifiedConnection(ctx, a, connectionID)
	if err != nil || link == nil {
		return "", err
	}
	return link.App, nil
}

// Account labels are for the user choosing between sign-ins. Keep that
// lookup and the account name out of the service notice sent to the model.
func (ro *Router) connectionChat(ctx context.Context, a *store.Artifact, id string) (*connectionChatStart, error) {
	start, err := ro.verifiedConnection(ctx, a, id)
	if err != nil || start == nil {
		return start, err
	}
	accounts, err := ro.cfg.Connections.List(ctx, a.OwnerID)
	if err != nil {
		return nil, err
	}
	cards := connectionCards(accounts)
	for _, selected := range cards {
		if selected.ID != id {
			continue
		}
		start.Account = selected.Label
		for _, other := range cards {
			if other.ID != id && other.Provider == selected.Provider && other.Kind == selected.Kind {
				start.ShowAccount = start.Account != start.App
				break
			}
		}
		return start, nil
	}
	return nil, nil
}

// A URL can point to a link, never supply words for the composer. Recheck the
// owner's grant and service destinations in case they changed since review.
// Account labels and agent-supplied reasons are display data, not instructions.
func (ro *Router) verifiedConnection(ctx context.Context, a *store.Artifact, id string) (*connectionChatStart, error) {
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
			App:            connectionApps(service.Providers(), service.VendorProviders()).forAccount(c),
			MissingOrigins: missingConnectionOrigins(c, a)}
		if !card.CanChat() {
			return nil, nil
		}
		start := &connectionChatStart{ID: id, App: card.App.Name, Account: c.Name, Icon: card.App.Icon}
		if c.Kind == "native" {
			start.App = connectionHost(c.Origins)
			if start.App == "" {
				return nil, nil
			}
		}
		return start, nil
	}
	return nil, nil
}
