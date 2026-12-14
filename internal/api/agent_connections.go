package api

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/momja/Exhibit/internal/connectors"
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

func (ro *Router) connectionRequestStore(w http.ResponseWriter) store.ConnectionRequestStore {
	requests, ok := ro.cfg.Store.(store.ConnectionRequestStore)
	if ro.cfg.Connections == nil || !ro.cfg.Relay.Enabled || !ok {
		writeError(w, http.StatusNotFound, "experimental connections are not enabled")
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
		writeError(w, http.StatusNotFound, "artifact not found")
		return nil, false
	}
	grants, err := ro.cfg.Connections.Grants(r.Context(), ownerID, artifactID)
	if err != nil {
		serverError(w, r, "load artifact connection grants", err)
		return nil, false
	}
	return grants, true
}

// A native recipe (e.g. bearer) describes how to sign in, not which
// service is linked. It cannot satisfy a request for another site.
func hasActiveNamedConnection(grants []connectors.Grant, provider string) bool {
	return slices.ContainsFunc(grants, func(g connectors.Grant) bool {
		return g.Connection.Kind != "native" && g.Connection.Provider == provider && g.Connection.Status == "active"
	})
}

func (ro *Router) agentConnections(w http.ResponseWriter, r *http.Request) {
	requests := ro.connectionRequestStore(w)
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
	metadata := make([]agentConnectionMetadata, 0, len(connections))
	for _, connection := range connections {
		metadata = append(metadata, agentConnectionMetadata{
			Name: connection.Name, Provider: connection.Provider, Origins: connection.Origins,
			Status: connection.Status, Linked: linked[connection.ID],
			Endpoint: connection.Endpoint,
		})
	}
	pending, err := requests.ListArtifactConnectionRequests(r.Context(), ownerID, artifactID)
	if err != nil {
		serverError(w, r, "list connection requests", err)
		return
	}
	// Older repairs may have left a pending request behind.
	pending = slices.DeleteFunc(pending, func(req store.ArtifactConnectionRequest) bool {
		return hasActiveNamedConnection(grants, req.Provider)
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"connections": metadata, "pending_requests": pending,
		"providers": connectionRequestProviders(ro.cfg.Connections.Providers(), ro.cfg.Connections.VendorProviders()),
	})
}

func (ro *Router) agentRequestConnection(w http.ResponseWriter, r *http.Request) {
	requests := ro.connectionRequestStore(w)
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
		writeError(w, http.StatusBadRequest, "a reason of at most 1000 characters is required; never include credentials")
		return
	}
	providers := connectionRequestProviders(ro.cfg.Connections.Providers(), ro.cfg.Connections.VendorProviders())
	provider := providers.find(req.Provider)
	if !provider.Enabled {
		writeError(w, http.StatusBadRequest, "choose an enabled provider from list_connections")
		return
	}
	grants, ok := ro.agentConnectionGrants(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if hasActiveNamedConnection(grants, req.Provider) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "already_linked"})
		return
	}
	artifactID := urlParamID(r, "artifactID")
	request, err := requests.RequestArtifactConnection(r.Context(), ownerIDFromCtx(r.Context()), artifactID, req.Provider, req.Reason)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "artifact not found")
		case errors.Is(err, store.ErrConnectionRequestLimit):
			writeError(w, http.StatusTooManyRequests, err.Error())
		default:
			serverError(w, r, "queue connection request", err)
		}
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"request": request, "status": "pending", "manage_url": provider.setupURL(*request),
	})
}

// Dismissal belongs to the app UI, never the agent credential's allowlist.
func (ro *Router) dismissConnectionRequest(w http.ResponseWriter, r *http.Request) {
	requests := ro.connectionRequestStore(w)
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

func connectionRequestProviders(builtins []connectors.Provider, managed []connectors.VendorProviderInfo) requestProviders {
	providers := make(requestProviders, 0, len(builtins)+len(managed))
	for _, p := range managed {
		if p.ID != "vendor" {
			providers = append(providers, agentConnectionProvider{ID: p.ID, Name: p.Name, Enabled: true, Origins: p.Origins, kind: "vendor", icon: p.Toolkit})
		}
	}
	for _, p := range builtins {
		if p.Kind != "vendor" && providers.find(p.ID).ID == "" {
			providers = append(providers, agentConnectionProvider{ID: p.ID, Name: p.Name, Enabled: p.Enabled, kind: p.Kind, icon: p.ID})
		}
	}
	return providers
}

func (providers requestProviders) find(id string) agentConnectionProvider {
	for _, p := range providers {
		if p.ID == id {
			return p
		}
	}
	return agentConnectionProvider{Name: "This app"}
}

func (p agentConnectionProvider) setupURL(request store.ArtifactConnectionRequest) string {
	base := "/connections?artifact=" + url.QueryEscape(request.ArtifactID)
	id := p.ID
	switch p.kind {
	case "native":
		base += "&request=" + url.QueryEscape(request.ID) + "&advanced=1"
	case "vendor":
		id = "vendor:" + id
	}
	return base + "&provider=" + url.QueryEscape(id) + "#connection-setup"
}
