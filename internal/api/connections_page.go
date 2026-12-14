package api

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/momja/Exhibit/internal/bundle"
	"github.com/momja/Exhibit/internal/connectors"
	"github.com/momja/Exhibit/internal/export"
	"github.com/momja/Exhibit/internal/scanner"
	"github.com/momja/Exhibit/internal/store"
)

type connectionCard struct {
	connectors.Connection
	LastUsed       string
	Usage          []store.ConnectionUsageArtifact
	App            connectionSetupOption
	Linked         bool
	MissingOrigins []string
	Conflict       string
}
type connectionSetupOption struct {
	ID, Name, Icon       string
	Engine, DeliveryMode string
}
type connectionRequestView struct {
	store.ArtifactConnectionRequest
	ServiceName    string
	Icon           string
	Accounts       []connectionReview
	CustomSetupURL string
	Unavailable    bool
	Linked         bool
	Action         string
	URL            string
}
type connectionPageView struct {
	Header           appHeaderView
	Advanced         bool
	CustomEnabled    bool
	BaseURL          string
	AdvancedURL      string
	WorkspaceURL     string
	SelectedProvider string
	Setup            *connectionSetupOption
	SetupName        string
	AvailableApps    []connectionSetupOption
	Reconnect        *connectionCard
	AgentEnabled     bool
	Notice           string
	SetupFailed      bool
	Favicon          template.URL
	Enabled          bool
	Artifact         *store.Artifact
	IsOwner          bool
	OwnerName        string
	Connections      []connectionCard
	Providers        []connectors.Provider
	VendorProviders  []connectors.VendorProviderInfo
	Grants           []connectors.Grant
	CanClearData     bool
	Relay            store.RelayGrant
	Activity         []store.RelayActivity
	Schedules        []store.RelaySchedule
	SchedulesEnabled bool
	Requests         []connectionRequestView
	ReviewRequest    *connectionRequestView
	Warnings         []scanner.Warning
	Preview          *connectionCard
	Operator         bool
	VendorUsage      []store.VendorUsage
	UsagePeriod      string
	pageCredentials
}

func (ro *Router) connectionOrigins(ctx context.Context, viewer int64, artifact string, base []string) ([]string, error) {
	policy := ro.cfg.Connections
	if policy == nil {
		policy = ro.cfg.ConnectionPolicy
	}
	if policy == nil {
		return base, nil
	}
	return policy.AllowedEgress(ctx, viewer, artifact, base)
}

func (ro *Router) connectionPageView(r *http.Request) (connectionPageView, error) {
	v := connectionPageView{Header: subpageHeader("Connections"), Favicon: template.URL(exhibitLogoDataURI), Enabled: ro.cfg.Relay.Enabled, Connections: []connectionCard{}, Grants: []connectors.Grant{}, pageCredentials: ro.pageCredentials(r), SchedulesEnabled: ro.cfg.Relay.SchedulesEnabled}
	v.Advanced = r.URL.Query().Get("advanced") == "1"
	v.SelectedProvider = r.URL.Query().Get("provider")
	v.AgentEnabled = ro.cfg.Agent != nil
	q := url.Values{"artifact": {r.URL.Query().Get("artifact")}}
	v.BaseURL = "/connections?" + q.Encode()
	q.Set("advanced", "1")
	v.AdvancedURL = "/connections?" + q.Encode()
	v.WorkspaceURL = "/partials/connections?artifact=" + url.QueryEscape(r.URL.Query().Get("artifact"))
	if v.Advanced {
		v.WorkspaceURL += "&advanced=1"
	}
	if r.URL.Query().Get("connection_error") != "" {
		v.SetupFailed = true
		v.Notice = "The account was not connected. Your existing access has not changed. You can try again."
	}
	viewer := ownerIDFromCtx(r.Context())
	var err error
	if v.Advanced && ro.adminRequest(r) {
		v.Operator = true
		if s, ok := ro.cfg.Store.(vendorUsageStore); ok {
			now := time.Now().UTC()
			v.UsagePeriod = now.Format("January 2006") + " · UTC"
			v.VendorUsage, err = s.VendorUsage(r.Context(), now)
			if err != nil {
				return v, err
			}
		}
	}
	if v.Enabled && ro.cfg.Connections != nil {
		v.CustomEnabled = ro.cfg.Connections.CustomEnabled()
		v.Providers = ro.cfg.Connections.Providers()
		v.VendorProviders = ro.cfg.Connections.VendorProviders()
		connections, err := ro.cfg.Connections.List(r.Context(), viewer)
		if err != nil {
			return v, err
		}
		for _, c := range connections {
			used := "Never used"
			if c.LastUsedAt != nil {
				used = c.LastUsedAt.Local().Format("2 Jan, 15:04")
			}
			usage, err := ro.cfg.Connections.Usage(r.Context(), viewer, c.ID)
			if err != nil {
				return v, err
			}
			v.Connections = append(v.Connections, connectionCard{Connection: c, LastUsed: used, Usage: usage})
		}
	}
	if id := r.URL.Query().Get("artifact"); id != "" {
		v.Artifact, err = ro.cfg.Store.GetArtifactReadableBy(r.Context(), store.ViewerID(viewer), id)
		if err != nil {
			return v, err
		}
		if v.Artifact == nil {
			return v, store.ErrNotFound
		}
		v.Header.Back = &appHeaderBack{URL: "/artifacts/" + v.Artifact.ID, Label: "Return to artifact", CollapseLabel: true}
		v.IsOwner = v.Artifact.OwnerID == viewer
		if !v.IsOwner {
			owner, err := ro.cfg.Store.GetUser(r.Context(), v.Artifact.OwnerID)
			if err != nil {
				return v, err
			}
			if owner != nil {
				v.OwnerName, _ = owner.DisplayName()
			}
		}
		v.CanClearData = v.IsOwner || v.Artifact.ShareStateMode != store.ShareStateShared
		// Optional saved-data cleanup remains available with the engines off.
		if !v.Enabled {
			return v, nil
		}
		if v.Advanced {
			s, ok := ro.relayStore()
			if !ok {
				return v, fmt.Errorf("relay storage unavailable")
			}
			v.Relay, err = s.GetRelayGrant(r.Context(), viewer, id)
			if err != nil {
				return v, err
			}
			v.Activity, err = s.ListRelayActivity(r.Context(), viewer, id)
			if err != nil {
				return v, err
			}
			v.Schedules, err = s.ListRelaySchedules(r.Context(), viewer, id)
			if err != nil {
				return v, err
			}
		}
		if ro.cfg.Connections != nil {
			v.Grants, err = ro.cfg.Connections.Grants(r.Context(), viewer, id)
			if err != nil {
				return v, err
			}
		}
		if s, ok := ro.cfg.Store.(store.ConnectionRequestStore); ok && v.IsOwner {
			requests, requestErr := s.ListArtifactConnectionRequests(r.Context(), viewer, id)
			if requestErr != nil {
				return v, requestErr
			}
			for _, request := range requests {
				if suggestion := v.requestView(request); !suggestion.Linked {
					v.Requests = append(v.Requests, suggestion)
				}
			}
		}
		if v.IsOwner && r.URL.Query().Get("connection") != "" {
			body, err := ro.readBlobString(r.Context(), v.Artifact.SourceBlobID)
			if err != nil {
				return v, err
			}
			v.Warnings = scanner.Warnings(body, v.Artifact.SourceURL)
		}
	}
	q = r.URL.Query()
	v.prepareDirectory(q)
	for _, req := range v.Requests {
		if req.ID != q.Get("request") || req.Unavailable {
			continue
		}
		if (v.Preview != nil && v.Preview.Kind == "native" && v.Preview.Provider == req.Provider && !v.Preview.Linked) ||
			(v.Advanced && v.SelectedProvider == req.Provider) {
			v.ReviewRequest = &req
		}
	}
	if q.Get("reconnect") != "" && v.Reconnect == nil {
		return v, store.ErrNotFound
	}
	if q.Get("connection") != "" && v.Preview == nil {
		v.SetupFailed = true
		v.Notice = "This account is no longer available. Choose another account."
	} else if q.Get("connected") != "" && v.Preview != nil {
		v.Notice = "Account connected."
	}
	if v.Setup != nil || v.Reconnect != nil || v.Preview != nil || v.Advanced {
		v.Header.Back = &appHeaderBack{URL: v.BaseURL, Label: "Connections"}
	}
	return v, nil
}

// Keep the sign-in directory, the saved account labels and the chat
// starter on the same service identity. A managed GitHub integration and
// direct GitHub sign-in can both be configured on the same instance.
type connectionApps map[string]connectionSetupOption

func namedConnectionApps(providers []connectors.Provider, managed []connectors.VendorProviderInfo) connectionApps {
	apps := make(connectionApps)
	for _, p := range providers {
		if p.Enabled && p.Kind == "oauth" {
			apps[p.ID] = connectionSetupOption{ID: p.ID, Name: p.Name, Icon: p.ID}
		}
	}
	for _, p := range managed {
		id := "vendor:" + p.ID
		apps[id] = connectionSetupOption{ID: id, Name: p.Name, Icon: p.Toolkit, Engine: p.Engine, DeliveryMode: p.DeliveryMode}
		if direct, ok := apps[p.ID]; ok && direct.Name == p.Name {
			direct.Name += " (direct)"
			apps[p.ID] = direct
		}
	}
	return apps
}

func (apps connectionApps) forAccount(c connectors.Connection) connectionSetupOption {
	if c.Kind == "native" {
		return connectionSetupOption{Name: "Custom connection"}
	}
	id := c.Provider
	if c.Kind == "vendor" {
		id = "vendor:" + id
	}
	// Do not label a saved grant as a newly configured service when its
	// original engine and permissions are still pinned to the old service.
	if app, ok := apps[id]; ok && (c.Kind != "vendor" || c.Engine == app.Engine) {
		return app
	}
	return connectionSetupOption{Name: c.Provider, Icon: c.Provider}
}

func missingConnectionOrigins(c connectors.Connection, a *store.Artifact) []string {
	var missing []string
	for _, o := range c.Origins {
		if !slices.Contains(a.NetworkAllowlist, o) {
			missing = append(missing, o)
		}
	}
	return missing
}

func (c connectionCard) CanChat() bool {
	return c.Linked && c.Status == "active" && len(c.Origins) != 0 && len(c.MissingOrigins) == 0 && (c.Kind == "native" || c.App.ID != "")
}

// A saved account and a grant to a particular artifact are independent.
// Derive every action (including a deep link after sign-in) from the viewer's
// current accounts, grants and configured services, never from the URL alone.
func (v *connectionPageView) prepareDirectory(q url.Values) {
	apps := namedConnectionApps(v.Providers, v.VendorProviders)
	if app, ok := apps[v.SelectedProvider]; ok {
		v.Setup = &app
		v.SetupName = app.Name
		for n := 2; slices.ContainsFunc(v.Connections, func(c connectionCard) bool {
			return strings.EqualFold(c.Name, v.SetupName)
		}); n++ {
			v.SetupName = fmt.Sprintf("%s %d", app.Name, n)
		}
	}
	connected := make(map[string]bool)
	for i, c := range v.Connections {
		c.App = apps.forAccount(c.Connection)
		connected[c.App.ID] = true
		if v.Artifact != nil {
			for _, grant := range v.Grants {
				if grant.Connection.ID == c.ID {
					c.Linked = true
				} else if slices.ContainsFunc(c.Origins, func(o string) bool { return slices.Contains(grant.Connection.Origins, o) }) {
					c.Conflict = grant.Connection.Name
				}
			}
			c.MissingOrigins = missingConnectionOrigins(c.Connection, v.Artifact)
		}
		v.Connections[i] = c
		if c.ID == q.Get("reconnect") {
			v.Reconnect = &c
		} else if c.ID == q.Get("connection") {
			v.Preview = &c
		}
	}
	slices.SortStableFunc(v.Connections, func(a, b connectionCard) int {
		if a.Linked == b.Linked {
			return 0
		}
		if a.Linked {
			return -1
		}
		return 1
	})
	for _, app := range apps {
		if !connected[app.ID] {
			v.AvailableApps = append(v.AvailableApps, app)
		}
	}
	slices.SortFunc(v.AvailableApps, func(a, b connectionSetupOption) int {
		if order := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
}

func (v connectionPageView) AppCount() int { return len(v.Connections) + len(v.AvailableApps) }

func (v connectionPageView) requestView(request store.ArtifactConnectionRequest) connectionRequestView {
	provider := connectionRequestProviders(v.Providers, v.VendorProviders).find(request.Provider)
	result := connectionRequestView{
		ArtifactConnectionRequest: request, ServiceName: provider.Name, Icon: provider.icon, Unavailable: !provider.Enabled,
		Action: "Review connections", URL: v.BaseURL,
	}
	if result.Unavailable {
		return result
	}
	if provider.kind == "native" {
		// Keep the exact suggestion through account selection and setup.
		v.BaseURL += "&request=" + url.QueryEscape(request.ID)
		v.AdvancedURL += "&request=" + url.QueryEscape(request.ID)
		// A matching sign-in method doesn't mean the user has an account
		// for this site. Always offer setup alongside any saved choices.
		result.ServiceName = "Custom connection"
		result.CustomSetupURL = provider.setupURL(request)
	}
	if hasActiveNamedConnection(v.Grants, request.Provider) {
		result.Linked, result.Action, result.URL = true, "Review access", v.BaseURL+"#connection-access"
		return result
	}

	// A broken link still reserves its destination. Repair that account instead
	// of suggesting a different one that would conflict with the existing grant.
	for _, grant := range v.Grants {
		if grant.Connection.Kind != "native" && grant.Connection.Provider == request.Provider {
			result.Accounts = append(result.Accounts, v.reviewAccount(grant.Connection))
		}
	}
	if len(result.Accounts) == 0 {
		for _, c := range v.Connections {
			if c.Provider != request.Provider {
				continue
			}
			if c.Kind == "native" && slices.ContainsFunc(v.Grants, func(g connectors.Grant) bool {
				return g.Connection.ID == c.ID && g.Connection.Status == "active"
			}) {
				continue
			}
			result.Accounts = append(result.Accounts, v.reviewAccount(c.Connection))
		}
	}
	switch len(result.Accounts) {
	case 0:
		result.URL, result.Action = provider.setupURL(request), "Connect account"
		switch provider.kind {
		case "native":
			result.Action = "Set up custom connection"
		case "vendor":
			result.Action = "Connect " + provider.Name
		}
	case 1:
		result.URL, result.Action = result.Accounts[0].URL, "Review access"
		if result.Accounts[0].Reconnect {
			result.Action = "Reconnect account"
		}
	default:
		result.Action, result.URL = "Choose an account", v.BaseURL+"#connection-access"
		// Saved names need not be unique. Distinguish repeated names in both
		// visible text and accessible link labels without exposing account IDs.
		counts := make(map[string]int)
		for _, account := range result.Accounts {
			counts[account.Name]++
		}
		for i, account := range result.Accounts {
			if counts[account.Name] > 1 {
				result.Accounts[i].Name = fmt.Sprintf("%s (%d)", account.Name, i+1)
			}
		}
	}
	return result
}

func (ro *Router) connectionsPage(w http.ResponseWriter, r *http.Request) {
	v, err := ro.connectionPageView(r)
	if err != nil {
		writeArtifactError(w, r, "connections page", err)
		return
	}
	page, err := renderPage("connections", v)
	if err != nil {
		serverError(w, r, "connections render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, page)
}

func (ro *Router) connectionsPartial(w http.ResponseWriter, r *http.Request) {
	v, err := ro.connectionPageView(r)
	if err != nil {
		writeArtifactError(w, r, "connections panel", err)
		return
	}
	name := "connectionsBody"
	if r.URL.Query().Get("preview") == "true" {
		name = "connectionGrantPreview"
	}
	page, err := renderPage(name, v)
	if err != nil {
		serverError(w, r, "connections partial", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, page)
}

func (ro *Router) exportRelayBundle(w http.ResponseWriter, r *http.Request) {
	if !ro.cfg.Relay.Enabled {
		writeError(w, 404, "experimental relay is disabled")
		return
	}
	viewer := ownerIDFromCtx(r.Context())
	id := urlParamID(r, "artifactID")
	a, err := ro.cfg.Store.GetArtifact(r.Context(), viewer, id)
	if err != nil {
		serverError(w, r, "bundle artifact", err)
		return
	}
	if a == nil {
		writeError(w, 404, "artifact not found")
		return
	}
	body, err := ro.readBlobString(r.Context(), a.SourceBlobID)
	if err != nil {
		serverError(w, r, "bundle source", err)
		return
	}
	assets, err := ro.cfg.Store.ListArtifactAssets(r.Context(), viewer, id)
	if err != nil {
		serverError(w, r, "bundle assets", err)
		return
	}
	page, err := export.Materialize(body, assets, func(as store.ArtifactAsset) string { return ro.cfg.RenderOrigin + "/a/" + id + "/assets/" + as.ID }, func(blobID string) ([]byte, error) {
		s, err := ro.readBlobString(r.Context(), blobID)
		return []byte(s), err
	})
	if err != nil {
		serverError(w, r, "bundle materialize", err)
		return
	}
	state, err := ro.cfg.Store.GetStateAsViewer(r.Context(), store.ViewerID(viewer), id)
	if err != nil {
		serverError(w, r, "bundle state", err)
		return
	}
	requirements := []bundle.ConnectionRequirement{}
	allowed, err := ro.connectionOrigins(r.Context(), viewer, id, a.NetworkAllowlist)
	if err != nil {
		serverError(w, r, "bundle destinations", err)
		return
	}
	allowedOrigins := make(map[string]bool, len(allowed))
	for _, origin := range allowed {
		allowedOrigins[origin] = true
	}
	policy := ro.cfg.Connections
	if policy == nil {
		policy = ro.cfg.ConnectionPolicy
	}
	if policy != nil {
		grants, err := policy.Grants(r.Context(), viewer, id)
		if err != nil {
			serverError(w, r, "bundle requirements", err)
			return
		}
		for _, g := range grants {
			kind := g.Connection.Provider
			if g.Connection.Kind == "oauth" || g.Connection.Kind == "vendor" {
				kind = "bearer"
			}
			for _, o := range g.Connection.Origins {
				if allowedOrigins[o] {
					requirements = append(requirements, bundle.ConnectionRequirement{
						Name: g.Connection.Name, Kind: kind, Origin: o, Header: g.Connection.Header,
						DailyLimit: g.Connection.DailyLimit, CacheMinutes: g.Connection.CacheMinutes,
					})
				}
			}
		}
	}
	// AI is off in exported copies, the ZIP included (Exh-i902): the bundle
	// carries no inference route, and its page gets the unavailable stand-in.
	app := bundle.New(a.Title, export.DisableAI(page), state, allowed, requirements)
	data, err := app.Bytes(strings.TrimSuffix(exportFilename(a.Title), ".html"))
	if err != nil {
		serverError(w, r, "bundle export", err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.TrimSuffix(exportFilename(a.Title), ".html")+`-app.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}
