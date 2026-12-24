package api

import (
	"net/url"
	"slices"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// This review has its own destination and lifetime. It never resumes a
// conversation, even if a tab still has a draft for the same service.
type artifactConnectionReview struct {
	connectors.SetupReview
	Request accessRequest
}

func (v *connectionPageView) returnToReview(id string) {
	v.ReviewURL = "/artifacts/" + url.PathEscape(v.Artifact.ID)
	if id != "" {
		v.ReviewURL += "?review_access=" + url.QueryEscape(id)
	}
	v.Header.Back.URL = v.ReviewURL
}

func (v connectionPageView) CancelURL() string {
	if v.ReviewURL != "" {
		return v.ReviewURL
	}
	return v.BaseURL
}

func (v connectionPageView) SuggestionReason() string {
	if v.ArtifactReview != nil {
		return v.ArtifactReview.Request.Reason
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
	review := &artifactConnectionReview{}
	var id string
	if setup != nil {
		id = setup.ID
	}
	v.returnToReview(id)
	v.ArtifactReview, v.ExpiredRequest = review, true
	v.Preview, v.Reconnect = nil, nil
	v.AgentEnabled = false

	directory := v.Directory
	service := directory.providers.find(q.Get("provider"))
	app, available := directory.apps[connectionSetupID(service.kind, service.ID)]
	request := setup.RequestedConnection(q.Get("setup"), service.ID, fingerprint)
	if !available || !service.Enabled || request == nil ||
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
	review.Request = service.request(request.Reason, v.Grants)
	matches := review.Request.matchingAccounts(v.Connections, v.Grants)
	if review.Request.linkedID != "" && (q.Has("add") || len(matches) == 0) {
		return
	}
	if selected != "" {
		index := slices.IndexFunc(matches, func(c *connectionCard) bool { return c.ID == selected })
		if index < 0 || q.Has("add") {
			return
		}
		matches = matches[index : index+1]
	}
	v.ExpiredRequest = false
	review.SetupReview = connectors.SetupReview{ID: setup.ID, Provider: service.ID, Revision: setup.ReviewRevision()}
	switch {
	case len(matches) == 0 || q.Has("add"):
		v.Setup = &app
		v.SetupName = suggestedAccountName(app.Name, v.Connections)
	case len(matches) > 1:
		review.Request.Accounts = accountLinks(v.BaseURL, matches)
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
