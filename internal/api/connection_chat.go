package api

import (
	"context"
	"net/url"

	"github.com/momja/Exhibit/internal/store"
)

type connectionChatStart struct {
	Account string
	Icon    string
	Draft   string
	Example string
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
		start := &connectionChatStart{Account: c.Name, Icon: card.App.Icon}
		if c.Kind != "native" {
			start.Draft = "Use my " + card.App.Name + " connection to "
			start.Example = connectionExample(card.App.Icon)
		} else {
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

// Examples describe a possible change. They are never submitted or used
// to infer which permissions a person granted at the service.
func connectionExample(app string) string {
	switch app {
	case "linear", "jira", "asana", "todoist":
		return "Show my open tasks in order of due date."
	case "googlecalendar", "google_calendar", "outlookcalendar":
		return "Show my next three meetings."
	case "googledrive", "google_drive", "dropbox", "onedrive":
		return "List the files I edited this week."
	case "gmail", "outlook":
		return "Show unread emails from my team."
	case "slack", "discord", "microsoft_teams":
		return "Show recent messages from our project channel."
	case "github", "gitlab":
		return "Show open changes waiting for my review."
	case "notion", "googledocs", "google_docs":
		return "List the pages I updated this week."
	default:
		return ""
	}
}
