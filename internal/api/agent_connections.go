package api

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/momja/Exhibit/internal/connectors"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/store"
)

// These DTOs deliberately select metadata instead of serializing an engine's
// connection or persistence record. No future credential field can silently
// become part of the model's context when a connector implementation changes.
type agentConnectionMetadata struct {
	Name     string   `json:"name"`
	Provider string   `json:"provider"`
	Origins  []string `json:"origins"`
	Status   string   `json:"status"`
	Linked   bool     `json:"linked"`
	Endpoint string   `json:"endpoint,omitempty"`
}

type agentConnectionProvider struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Enabled bool     `json:"enabled"`
	Origins []string `json:"origins,omitempty"`
	kind    string
	icon    string
}

func (ro *Router) connectionRequestStore(w http.ResponseWriter, r *http.Request) store.ConnectionRequestStore {
	requests := ro.cfg.Connections.Requests()
	if requests == nil || !ro.cfg.Relay.Enabled {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.agentconnections.experimentalConnectionsNotEnabled"))
		return nil
	}
	return requests
}

// Both tools require ownership, even when an artifact is otherwise readable.
// A grant can outlive a working credential, so keep linkage separate from status.
func (ro *Router) agentConnectionGrants(w http.ResponseWriter, r *http.Request) ([]connectors.Grant, bool) {
	artifactID := urlParamID(r, "artifactID")
	ownerID := ownerIDFromCtx(r.Context())
	artifact, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, artifactID)
	if err != nil {
		serverError(w, r, "load connection request artifact", err)
		return nil, false
	}
	if artifact == nil {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
		return nil, false
	}
	grants, err := ro.cfg.Connections.Grants(r.Context(), ownerID, artifactID)
	if err != nil {
		serverError(w, r, "load artifact connection grants", err)
		return nil, false
	}
	return grants, true
}

func (ro *Router) agentConnections(w http.ResponseWriter, r *http.Request) {
	requests := ro.connectionRequestStore(w, r)
	if requests == nil {
		return
	}
	grants, ok := ro.agentConnectionGrants(w, r)
	if !ok {
		return
	}
	linked := make(map[string]bool, len(grants))
	for _, grant := range grants {
		linked[grant.Connection.ID] = true
	}
	artifactID := urlParamID(r, "artifactID")
	ownerID := ownerIDFromCtx(r.Context())
	connections, err := ro.cfg.Connections.List(r.Context(), ownerID)
	if err != nil {
		serverError(w, r, "list agent connection metadata", err)
		return
	}
	providers := ro.connectionDirectory().providers
	metadata := make([]agentConnectionMetadata, 0, len(connections))
	for _, connection := range connections {
		provider := providers.find(connection.Provider)
		key := ""
		if provider.matches(connection) {
			key = provider.ID
		}
		metadata = append(metadata, agentConnectionMetadata{
			Name: connection.Name, Provider: key, Origins: connection.Origins,
			Status: connection.Status, Linked: linked[connection.ID],
			Endpoint: connection.Endpoint,
		})
	}
	pending, err := requests.ListArtifactConnectionRequests(r.Context(), ownerID, artifactID)
	if err != nil {
		serverError(w, r, "list connection requests", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"connections": metadata, "pending_requests": pending,
		"providers": providers,
	})
}

func (ro *Router) agentRequestConnection(w http.ResponseWriter, r *http.Request) {
	requests := ro.connectionRequestStore(w, r)
	if requests == nil {
		return
	}
	var req struct {
		Provider string `json:"provider"`
		Reason   string `json:"reason"`
	}
	if !decodeStrictJSON(w, r, &req) {
		return
	}
	req.Provider, req.Reason = strings.TrimSpace(req.Provider), strings.TrimSpace(req.Reason)
	if req.Reason == "" || utf8.RuneCountInString(req.Reason) > 1000 {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agentconnections.reasonMost1000CharactersRequiredNever"))
		return
	}
	providers := ro.connectionDirectory().providers
	provider := providers.find(req.Provider)
	if !provider.Enabled {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agentconnections.chooseEnabledProviderListConnections"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	artifactID := urlParamID(r, "artifactID")
	request, err := requests.RequestArtifactConnection(r.Context(), ownerIDFromCtx(r.Context()), artifactID, req.Provider, req.Reason)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
		case errors.Is(err, store.ErrConnectionRequestLimit):
			writeError(w, http.StatusTooManyRequests, err.Error())
		default:
			serverError(w, r, "queue connection request", err)
		}
		return
	}
	if request == nil {
		writeJSON(w, http.StatusOK, map[string]string{"status": "already_linked"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"request": request, "status": "pending", "manage_url": provider.setupURL(*request),
	})
}

// Presentation is a receipt for specific suggestions, never a grant or
// dismissal. Loading the artifact or a hidden conversation is not a receipt.
func (ro *Router) seeConnectionRequests(w http.ResponseWriter, r *http.Request) {
	if !ro.mayManageAgentGrants(r) || !ro.fromAppPage(r) {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.navigation.reopenAsViewer"))
		return
	}
	requests := ro.connectionRequestStore(w, r)
	if requests == nil {
		return
	}
	var in struct {
		Requests []string `json:"requests"`
	}
	if !decodeStrictJSON(w, r, &in) {
		return
	}
	if len(in.Requests) == 0 || len(in.Requests) > store.MaxConnectionRequests {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.accessReview.invalid"))
		return
	}
	owner, id := ownerIDFromCtx(r.Context()), urlParamID(r, "artifactID")
	// The session may have switched between rendering the account labels
	// and acknowledging the row. Tell that page to retire its private UI.
	a, err := ro.cfg.Store.GetArtifact(r.Context(), owner, id)
	if err != nil {
		serverError(w, r, "check connection request owner", err)
		return
	}
	if a == nil {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
		return
	}
	err = requests.MarkConnectionRequestsSeen(r.Context(), owner, id, in.Requests)
	if err != nil {
		serverError(w, r, "record connection suggestions shown", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Dismissal belongs to the app UI, never the agent credential's allowlist.
func (ro *Router) dismissConnectionRequest(w http.ResponseWriter, r *http.Request) {
	requests := ro.connectionRequestStore(w, r)
	if requests == nil {
		return
	}
	if err := requests.DeleteArtifactConnectionRequest(r.Context(), ownerIDFromCtx(r.Context()), urlParamID(r, "artifactID"), urlParamID(r, "requestID")); err != nil {
		serverError(w, r, "dismiss connection request", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Agent requests and their Review links use the same configured directory.
// A managed app can share a built-in ID (e.g. GitHub). Offer it once.
type requestProviders []agentConnectionProvider

func (providers requestProviders) find(id string) agentConnectionProvider {
	for _, p := range providers {
		if p.ID == id {
			return p
		}
	}
	return agentConnectionProvider{}
}

func (p agentConnectionProvider) setupURL(request store.ArtifactConnectionRequest) string {
	base := "/connections?artifact=" + url.QueryEscape(request.ArtifactID) + "&request=" + url.QueryEscape(request.ID)
	id := connectionSetupID(p.kind, p.ID)
	if p.kind == "native" {
		base += "&advanced=1"
	}
	return base + "&provider=" + url.QueryEscape(id) + "#connection-setup"
}
