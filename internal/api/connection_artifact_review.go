package api

import (
	"net/url"

	"github.com/momja/Exhibit/internal/connectors"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/store"
)

// This review has its own destination and lifetime. It never resumes a
// conversation, even if a tab still has a draft for the same service.
type artifactConnectionReview struct {
	connectors.SetupReview
	ReturnURL, ServiceName, Icon, Reason string
	Accounts                             []connectionReview
}

func (v connectionPageView) CancelURL() string {
	if v.ArtifactReview != nil {
		return v.ArtifactReview.ReturnURL
	}
	return v.BaseURL
}

func (v connectionPageView) SuggestionReason() string {
	if v.ArtifactReview != nil {
		return v.ArtifactReview.Reason
	}
	if v.ReviewRequest != nil {
		return v.ReviewRequest.Reason
	}
	return ""
}

// Use the same directory and operator restrictions for the artifact's
// Review link, account selection, sign-in and the final link action.
func (ro *Router) reviewServiceIdentity(provider string) string {
	service := ro.setupProviders().find(provider)
	if !service.Enabled {
		return ""
	}
	return ro.cfg.Connections.RequestFingerprint(provider)
}

func (v *connectionPageView) prepareArtifactReview(q url.Values, setup *store.ArtifactSetup, fingerprint string) {
	review := &artifactConnectionReview{ReturnURL: "/artifacts/" + url.PathEscape(v.Artifact.ID)}
	if setup != nil {
		review.ReturnURL += "?review_access=" + url.QueryEscape(setup.ID)
	}
	v.Header.Back.URL = review.ReturnURL
	v.ArtifactReview, v.ExpiredRequest = review, true
	v.Preview, v.Reconnect = nil, nil
	v.AgentEnabled = false

	directory := connectionApps(v.Providers, v.VendorProviders)
	service := directory.providers.find(q.Get("provider"))
	app, available := directory.apps[connectionSetupID(service.kind, service.ID)]
	if !available || !service.Enabled || !setup.RequestsConnection(q.Get("setup"), service.ID, fingerprint) ||
		q.Has("request") || q.Has("handoff") || q.Has("advanced") || q.Get("connection_error") == "stale" {
		return
	}
	for _, key := range []string{"artifact", "setup", "provider", "connection", "reconnect", "add"} {
		if len(q[key]) > 1 {
			return
		}
	}
	// A provider return names a single account. Never silently substitute a
	// different saved account if that one has since disappeared or changed.
	selected := q.Get("connection")
	if q.Has("reconnect") {
		if q.Has("connection") {
			return
		}
		selected = q.Get("reconnect")
	}
	if (q.Has("connection") || q.Has("reconnect") || q.Has("connected")) && selected == "" {
		return
	}
	v.BaseURL = setupConnectionURL(v.Artifact.ID, setup.ID, service.ID)
	var matches []*connectionCard
	for i := range v.Connections {
		c := &v.Connections[i]
		if !service.matches(c.Connection) {
			continue
		}
		if c.Linked {
			// A broken link still reserves the destination for its account.
			if q.Has("add") || (selected != "" && c.ID != selected) {
				return
			}
			matches = []*connectionCard{c}
			break
		}
		if selected == "" || selected == c.ID {
			matches = append(matches, c)
		}
	}
	if selected != "" && (len(matches) == 0 || q.Has("add")) {
		return
	}
	v.ExpiredRequest = false
	review.SetupReview = connectors.SetupReview{ID: setup.ID, Provider: service.ID, Revision: setup.ReviewRevision()}
	review.ServiceName, review.Icon = app.Name, app.Icon
	for _, request := range setup.Connections {
		if request.Provider == service.ID {
			review.Reason = request.Reason
			break
		}
	}
	switch {
	case len(matches) == 0 || q.Has("add"):
		v.Setup = &app
		v.SetupName = suggestedAccountName(app.Name, v.Connections)
	case len(matches) > 1:
		for _, c := range matches {
			review.Accounts = append(review.Accounts, v.reviewAccount(c.Connection))
		}
	case matches[0].Status != "active" || (q.Has("replace") && q.Has("reconnect")):
		v.Reconnect = matches[0]
	default:
		v.Preview = matches[0]
		if !v.Preview.Linked {
			review.Revision = v.Preview.ReviewGeneration.LinkRevision(review.Revision)
		}
		if q.Has("connected") {
			v.Notice = messages.Text(v.loc, "server.api.connectionsPage.connected")
		}
	}
}
