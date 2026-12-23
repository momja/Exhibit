package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/mcpapi"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// Library access is sufficient to suggest a named service, never an account.
// A generic recipe such as "basic" can represent unrelated private sites.
func (ro *Router) setupProviders() requestProviders {
	if ro.cfg.Connections == nil || !ro.cfg.Relay.Enabled {
		return nil
	}
	s := ro.cfg.Connections
	var providers requestProviders
	for _, p := range ro.connectionDirectory().providers {
		if !p.Enabled || p.kind == "native" {
			continue
		}
		if p.kind == "oauth" {
			p.Origins = s.OAuthOrigins(p.ID)
		}
		if len(p.Origins) != 0 && !slices.Contains(p.Origins, canonicalOrigin(ro.cfg.RenderOrigin)) &&
			!slices.ContainsFunc(p.Origins, ro.relaySiteUnavailable) {
			providers = append(providers, p)
		}
	}
	return providers
}

func (ro *Router) mcpConnections(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	g := agentGrantFromCtx(r.Context())
	if g == nil || !g.Scope().Library {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.agentgrants.agentCredentialRequired"))
		return
	}
	ctx := r.Context()
	owner := ownerIDFromCtx(ctx)
	var artifactID string
	if ids, ok := r.URL.Query()["artifact_id"]; ok {
		id, err := uuid.Parse(ids[0])
		if err != nil || len(ids) != 1 || id.String() != ids[0] {
			writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
			return
		}
		artifactID = ids[0]
	}
	// A concurrent save can replace the setup after the source read. Retry
	// discovery once with a fresh owner lookup, never a partial directory.
	for range 2 {
		var a *store.Artifact
		if artifactID != "" {
			var err error
			a, err = ro.cfg.Store.GetArtifact(ctx, owner, artifactID)
			if err != nil {
				serverError(w, r, "read discovery artifact", err)
				return
			}
			if a == nil {
				writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
				return
			}
		}
		out, err := ro.connectionDiscovery(ctx, owner, a)
		if errors.Is(err, store.ErrSetupConflict) {
			continue
		}
		if err != nil {
			serverError(w, r, "read connection directory", err)
			return
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.accessReview.changed"))
}

func (ro *Router) connectionDiscovery(ctx context.Context, owner int64, a *store.Artifact) (mcpapi.Directory, error) {
	enabled := ro.cfg.Connections != nil && ro.cfg.Relay.Enabled
	out := mcpapi.Directory{
		Enabled:   &enabled,
		Providers: []mcpapi.Service{}, Connections: []mcpapi.Link{}, PendingRequests: []string{},
	}
	providers := ro.setupProviders()
	if len(providers) != 0 {
		accounts, err := ro.cfg.Connections.List(ctx, owner)
		if err != nil {
			return out, err
		}
		for _, p := range providers {
			service := mcpapi.Service{ID: p.ID, Name: p.Name, Origins: p.Origins}
			for _, account := range accounts {
				if p.matches(account) {
					service.Saved = true
					service.NeedsReconnect = account.Status != "active"
					if !service.NeedsReconnect {
						break
					}
				}
			}
			out.Providers = append(out.Providers, service)
		}
	}
	if a == nil {
		return out, nil
	}
	setup, err := ro.cfg.Store.GetArtifactSetup(ctx, owner, a.ID)
	if err != nil {
		return out, err
	}
	access, err := ro.linkedAccess(ctx, a)
	if err != nil {
		return out, err
	}
	for _, grant := range access.grants {
		c := grant.Connection
		link := mcpapi.Link{Origins: c.Origins, Linked: true, Status: "active", RelayAllowed: access.relay,
			MissingOrigins: append([]string{}, missingConnectionOrigins(c, a)...)}
		if p := providers.find(c.Provider); p.matches(c) {
			link.Provider = p.ID
		} else if c.Kind != "native" {
			link.Status = "unavailable"
		}
		if link.Status == "active" && c.Status != "active" {
			link.Status = "needs_reconnect"
		}
		if slices.ContainsFunc(c.Origins, ro.relaySiteUnavailable) {
			link.Status = "unavailable"
		}
		out.Connections = append(out.Connections, link)
	}
	if setup != nil {
		review, err := ro.assessSetup(ctx, a, setup, access, providers)
		if err != nil {
			return out, err
		}
		out.SetupStatus = review.status()
		for _, item := range out.SetupStatus.Items {
			if item.Kind == "connection" && item.Status != "approved" {
				out.PendingRequests = append(out.PendingRequests, item.Provider)
			}
		}
	}
	return out, nil
}

type linkedAccess struct {
	grants []connectors.Grant
	relay  bool
}

func (ro *Router) linkedAccess(ctx context.Context, a *store.Artifact) (linkedAccess, error) {
	if ro.cfg.Connections == nil || !ro.cfg.Relay.Enabled {
		return linkedAccess{}, nil
	}
	grants, err := ro.cfg.Connections.Grants(ctx, a.OwnerID, a.ID)
	if err != nil {
		return linkedAccess{}, err
	}
	st, ok := ro.relayStore()
	if !ok {
		return linkedAccess{}, store.ErrNotFound
	}
	g, err := st.GetRelayGrant(ctx, a.OwnerID, a.ID)
	return linkedAccess{grants: grants, relay: g.Allowed}, err
}

func (ro *Router) relaySiteUnavailable(origin string) bool {
	cfg := ro.cfg.Relay
	return slices.Contains(cfg.OperatorDenyOrigins, origin) ||
		(len(cfg.OperatorAllowOrigins) > 0 && !slices.Contains(cfg.OperatorAllowOrigins, origin))
}
