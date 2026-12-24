package api

import (
	"context"
	"net/url"
	"slices"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

type connectionReview struct {
	Name, URL string
	Reconnect bool
}

// Modify, Connections and first open all resolve the same suggestions.
func (d connectionDirectory) suggestions(loc messages.Locale, requests []store.ArtifactConnectionRequest, cards []connectionCard, grants []connectors.Grant, handoff string) []accessRequest {
	var rows []accessRequest
	for _, request := range requests {
		service := d.providers.find(request.Provider)
		row := service.request(request.Reason, grants)
		if row.Status == "approved" {
			continue
		}
		row.Suggestion = &request
		if service.Enabled {
			if !request.Seen {
				row.UnseenID = request.ID
			}
			// Build the destination into every action. A new tab or copied
			// link may never run the review's click handler.
			setup := connectors.SetupContext{ArtifactID: request.ArtifactID, RequestID: request.ID, Handoff: handoff}
			row.URL = service.setupURL(setup)
			if row.Custom() {
				row.Name = messages.Text(loc, "server.api.connectionsPage.customConnection")
			}
			// Repairing an existing grant resolves the suggestion before
			// sign-in returns. Keep the handoff even without a pending ID.
			if row.linkedID != "" {
				setup.RequestID = ""
			}
			row.chooseAccounts(connectionSetupURL(setup, url.Values{}), cards, grants)
		}
		rows = append(rows, row)
	}
	return rows
}

// Account labels belong only in the owner's UI. The foreground check
// only needs to know which services are still available.
func (ro *Router) agentSuggestions(ctx context.Context, loc messages.Locale, owner int64, id, handoff string, checkOnly bool) ([]accessRequest, error) {
	requests := ro.cfg.Connections.Requests()
	if requests == nil || !ro.cfg.Relay.Enabled {
		return nil, nil
	}
	pending, err := requests.ListArtifactConnectionRequests(ctx, owner, id)
	if err != nil || len(pending) == 0 {
		return nil, err
	}
	d := ro.connectionDirectory()
	if checkOnly {
		return d.suggestions(loc, pending, nil, nil, handoff), nil
	}
	accounts, err := ro.cfg.Connections.List(ctx, owner)
	if err != nil {
		return nil, err
	}
	grants, err := ro.cfg.Connections.Grants(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	return d.suggestions(loc, pending, connectionCards(accounts), grants, handoff), nil
}

// Only the owner's rendered HTML needs personal account labels. Avoid
// loading them for discovery, status checks or runtime permission checks.
// The service Review link remains usable if the list can't be read here.
func (ro *Router) reviewAccounts(ctx context.Context, owner int64, review *accessReview) {
	if review == nil {
		return
	}
	var cards []connectionCard
	for i := range review.Items {
		row := &review.Items[i]
		if row.URL == "" {
			continue
		}
		if cards == nil {
			accounts, err := ro.cfg.Connections.List(ctx, owner)
			if err != nil {
				return
			}
			cards = connectionCards(accounts)
		}
		row.chooseAccounts(row.URL, cards, nil)
	}
}

// A broken grant reserves its original destination. A custom sign-in method
// can represent unrelated sites, so only omit accounts already in use.
func (r accessRequest) matchingAccounts(cards []connectionCard, grants []connectors.Grant) []*connectionCard {
	var matches []*connectionCard
	for i := range cards {
		c := &cards[i]
		if !r.service.matches(c.Connection) || (r.linkedID != "" && c.ID != r.linkedID) {
			continue
		}
		if c.Kind == "native" && slices.ContainsFunc(grants, func(g connectors.Grant) bool {
			return g.Connection.ID == c.ID && g.Connection.Status == "active"
		}) {
			continue
		}
		matches = append(matches, c)
	}
	return matches
}

func (r accessRequest) Custom() bool { return r.service.kind == "native" }

func (r *accessRequest) chooseAccounts(base string, cards []connectionCard, grants []connectors.Grant) {
	r.Accounts = accountLinks(base, r.matchingAccounts(cards, grants))
	// A custom sign-in method can match other sites, even with one account.
	if len(r.Accounts) > 1 || (len(r.Accounts) == 1 && r.Custom()) {
		r.AddURL = r.URL
		if r.Suggestion == nil {
			r.AddURL += "&add=1"
		}
	}
}

func (r accessRequest) AccountLink() *connectionReview {
	if r.URL == "" || len(r.Accounts) > 1 {
		return nil
	}
	if len(r.Accounts) == 1 {
		return &r.Accounts[0]
	}
	return &connectionReview{Name: r.Name, URL: r.URL, Reconnect: r.Status == "needs_reconnect"}
}

func accountLinks(base string, cards []*connectionCard) []connectionReview {
	links := make([]connectionReview, len(cards))
	for i, c := range cards {
		links[i] = c.ReviewLink(base)
	}
	return links
}

func (c connectionCard) ReviewLink(base string) connectionReview {
	link := connectionReview{Name: c.Label, Reconnect: c.Status != "active"}
	// A custom recipe can cover unrelated apps. Name the destination
	// before the user picks one, even if there is only a single match.
	if c.Kind == "native" {
		if host := connectionHost(c.Origins); host != "" {
			link.Name += " · " + host
		}
	}
	if link.Reconnect {
		link.URL = c.ReconnectURL(base)
	} else {
		link.URL = base + "&connection=" + url.QueryEscape(c.ID) + "#connection-access"
	}
	return link
}

func (c connectionCard) ReconnectURL(base string) string {
	if c.Kind == "native" {
		base += "&advanced=1"
	}
	return base + "&reconnect=" + url.QueryEscape(c.ID) + "#connection-setup"
}
