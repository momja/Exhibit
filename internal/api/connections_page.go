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
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/portableui"
	"github.com/momja/Exhibit/internal/scanner"
	"github.com/momja/Exhibit/internal/store"
)

type connectionCard struct {
	connectors.Connection
	Label          string
	LastUsed       string
	Usage          []store.ConnectionUsageArtifact
	App            connectionSetupOption
	Linked         bool
	MissingOrigins []string
	Conflict       string
}

// UsageLinks lists the artifacts using this account, each linked to its row
// on the Connections page, separated as the locale separates list members.
func (c connectionCard) UsageLinks(loc messages.Locale) (template.HTML, error) {
	links := make([]template.HTML, 0, len(c.Usage))
	for _, use := range c.Usage {
		link, err := renderPage(loc, "connectionUsageLink", struct{ ArtifactID, ConnectionID, Title string }{use.ArtifactID, c.ID, use.Title})
		if err != nil {
			return "", err
		}
		links = append(links, template.HTML(link))
	}
	return messages.ListHTML(loc, links), nil
}

type connectionSetupOption struct {
	ID, Name, Icon       string
	Engine, DeliveryMode string
}
type connectionRequestView struct {
	store.ArtifactConnectionRequest
	service        agentConnectionProvider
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
	GalleryTheme     string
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
	ArtifactReview   *artifactConnectionReview
	ReplacementKey   string
	ExpiredRequest   bool
	Warnings         []scanner.Warning
	Preview          *connectionCard
	Operator         bool
	VendorUsage      []store.VendorUsage
	UsagePeriod      string
	pageCredentials
	// loc is the locale of copy the view builds, such as suggestion actions.
	loc messages.Locale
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
	v := connectionPageView{Header: subpageHeader(messages.Text(requestLocale(r), "server.api.connectionsPage.title")), Favicon: template.URL(exhibitLogoDataURI), Enabled: ro.cfg.Relay.Enabled, Connections: []connectionCard{}, Grants: []connectors.Grant{}, pageCredentials: ro.pageCredentials(r), SchedulesEnabled: ro.cfg.Relay.SchedulesEnabled, loc: requestLocale(r)}
	reviewingSetup := r.URL.Query().Has("setup")
	if !reviewingSetup {
		v.Advanced = r.URL.Query().Get("advanced") == "1"
		v.SelectedProvider = r.URL.Query().Get("provider")
	}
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
		v.Notice = messages.Text(requestLocale(r), "server.api.connectionsPage.notConnected")
		if r.URL.Query().Get("connection_error") == "interrupted" {
			v.Notice = messages.Text(requestLocale(r), "server.api.connectionsPage.interrupted")
		}
	}
	viewer := ownerIDFromCtx(r.Context())
	var err error
	var setup *store.ArtifactSetup
	if reviewingSetup {
		// Bind the form before loading any mutable access information for
		// display. A concurrent change then invalidates the form, even if it
		// happened while the page was assembling the account or site warnings.
		setup, err = ro.cfg.Store.GetArtifactSetup(r.Context(), viewer, q.Get("artifact"))
		if err != nil {
			return v, err
		}
	}
	if v.Advanced && ro.adminRequest(r) {
		v.Operator = true
		if s, ok := ro.cfg.Store.(vendorUsageStore); ok {
			now := time.Now().UTC()
			v.UsagePeriod = messages.Date(requestLocale(r), now, messages.MonthYear)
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
		v.Connections = connectionCards(connections)
		// The review has no account usage history or links to other artifacts.
		if !reviewingSetup {
			for i, c := range connections {
				used := messages.Text(requestLocale(r), "server.api.connectionsPage.neverUsed")
				if c.LastUsedAt != nil {
					used = messages.Date(requestLocale(r), c.LastUsedAt.Local(), messages.MonthDayTime)
				}
				usage, err := ro.cfg.Connections.Usage(r.Context(), viewer, c.ID)
				if err != nil {
					return v, err
				}
				v.Connections[i].LastUsed = used
				v.Connections[i].Usage = usage
			}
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
		v.Header.Back = &appHeaderBack{URL: "/artifacts/" + v.Artifact.ID, Label: messages.Text(requestLocale(r), "server.api.connectionsPage.returnToArtifact"), CollapseLabel: true}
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
		if !v.Enabled && !reviewingSetup {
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
		if s := ro.cfg.Connections.Requests(); s != nil && v.IsOwner && !reviewingSetup {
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
		if v.IsOwner && !reviewingSetup && r.URL.Query().Get("connection") != "" {
			body, err := ro.readBlobString(r.Context(), v.Artifact.SourceBlobID)
			if err != nil {
				return v, err
			}
			v.Warnings = scanner.Warnings(body, v.Artifact.SourceURL)
		}
	}
	q = r.URL.Query()
	v.prepareDirectory(q)
	if reviewingSetup {
		if !v.IsOwner {
			return v, store.ErrNotFound
		}
		if setup != nil && setup.SourceRevision != store.ContentRevision(v.Artifact.SourceBlobID) {
			setup = nil
		}
		v.prepareArtifactReview(q, setup, ro.reviewServiceIdentity(q.Get("provider")))
		if !v.ExpiredRequest && v.Preview != nil && !v.Preview.Linked {
			body, err := ro.readBlobString(r.Context(), v.Artifact.SourceBlobID)
			if err != nil {
				return v, err
			}
			v.Warnings = scanner.Warnings(body, v.Artifact.SourceURL)
		}
		err = ro.prepareReplacement(r, &v)
		return v, err
	}
	// Older Review links may have a return marker but no service binding.
	fromChat := q.Get("handoff") != "" && v.Setup != nil && !v.SetupFailed && v.Reconnect == nil
	if id := q.Get("request"); id != "" || fromChat {
		v.ReviewRequest = v.reviewRequest(id)
		if v.ReviewRequest == nil {
			v.ExpiredRequest = true
			return v, nil
		}
	}
	if q.Get("reconnect") != "" && v.Reconnect == nil {
		if !v.SetupFailed || v.Setup == nil {
			return v, store.ErrNotFound
		}
		v.Notice = messages.Text(requestLocale(r), "server.api.connectionsPage.disconnected")
	}
	if q.Get("connection") != "" && v.Preview == nil {
		v.SetupFailed = true
		v.Notice = messages.Text(requestLocale(r), "server.api.connectionsPage.accountUnavailable")
	} else if q.Get("connected") != "" && v.Preview != nil && !v.Preview.RecoveryRequired {
		v.Notice = messages.Text(requestLocale(r), "server.api.connectionsPage.connected")
	}
	if v.Setup != nil || v.Reconnect != nil || v.Preview != nil || v.Advanced {
		v.Header.Back = &appHeaderBack{URL: v.BaseURL, Label: messages.Text(requestLocale(r), "server.api.connectionsPage.back")}
	}
	err = ro.prepareReplacement(r, &v)
	return v, err
}

// Old links to sign-in and grant review must reach the same recovery page
// as the directory when the server can no longer verify the saved account.
func (v connectionPageView) RecoveryAccount() *connectionCard {
	if v.Reconnect != nil && v.Reconnect.RecoveryRequired {
		return v.Reconnect
	}
	if v.Preview != nil && v.Preview.RecoveryRequired {
		return v.Preview
	}
	return nil
}

func (v connectionPageView) RecoveryIDField() copyFieldView {
	return copyFieldView{
		ID: "recovery-connection-id", Value: v.RecoveryAccount().ID,
		Label:     messages.Text(v.loc, "server.api.connectionsPage.recoveryID"),
		CopyLabel: messages.Text(v.loc, "server.api.connectionsPage.copyRecoveryID"),
	}
}

// A suggestion link can outlive a catalog change. Check the actual pending
// request and the service currently shown, including after returning from setup.
func (v connectionPageView) reviewRequest(id string) *connectionRequestView {
	for i := range v.Requests {
		req := &v.Requests[i]
		if req.ID != id || req.Unavailable {
			continue
		}
		switch {
		case v.Reconnect != nil:
			if req.service.matches(v.Reconnect.Connection) {
				return req
			}
		case v.Setup != nil:
			if v.Setup.ID == connectionSetupID(req.service.kind, req.Provider) {
				return req
			}
		case v.Preview != nil:
			if req.service.matches(v.Preview.Connection) {
				return req
			}
		case v.Advanced && req.service.kind == "native" && v.SelectedProvider == req.Provider:
			return req
		}
	}
	return nil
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

// An individual site can already be used even while Build requires the
// complete set. Make that access visible before the user links the account.
func (c connectionCard) ApprovedOrigins() []string {
	var approved []string
	for _, site := range c.Origins {
		if !slices.Contains(c.MissingOrigins, site) {
			approved = append(approved, site)
		}
	}
	return approved
}

func (c connectionCard) CanChat() bool {
	return c.Linked && c.Status == "active" && len(c.Origins) != 0 && len(c.MissingOrigins) == 0 && (c.Kind == "native" || c.App.ID != "")
}

// A saved account and a grant to a particular artifact are independent.
// Derive every action (including a deep link after sign-in) from the viewer's
// current accounts, grants and configured services, never from the URL alone.
func (v *connectionPageView) prepareDirectory(q url.Values) {
	directory := connectionApps(v.Providers, v.VendorProviders)
	if app, ok := directory.apps[v.SelectedProvider]; ok {
		v.Setup = &app
		v.SetupName = suggestedAccountName(app.Name, v.Connections)
	}
	connected := make(map[string]bool)
	for i, c := range v.Connections {
		c.App = directory.forAccount(c.Connection)
		connected[c.App.ID] = true
		if v.Artifact != nil {
			for _, grant := range v.Grants {
				if grant.Connection.ID == c.ID {
					c.Linked = true
				} else if slices.ContainsFunc(c.Origins, func(o string) bool { return slices.Contains(grant.Connection.Origins, o) }) {
					c.Conflict = v.accountLabel(grant.Connection)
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
	for _, app := range directory.apps {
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
	provider := connectionApps(v.Providers, v.VendorProviders).providers.find(request.Provider)
	result := connectionRequestView{
		ArtifactConnectionRequest: request, service: provider, ServiceName: provider.Name, Icon: provider.icon, Unavailable: !provider.Enabled,
		Action: messages.Text(v.loc, "server.api.connectionsPage.reviewConnections"), URL: v.BaseURL,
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
		result.ServiceName = messages.Text(v.loc, "server.api.connectionsPage.customConnection")
		result.CustomSetupURL = provider.setupURL(request)
	}
	if provider.linked(v.Grants) {
		result.Linked, result.Action, result.URL = true, messages.Text(v.loc, "server.api.connectionsPage.reviewAccess"), v.BaseURL+"#connection-access"
		return result
	}

	// A broken link still reserves its destination. Repair that account instead
	// of suggesting a different one that would conflict with the existing grant.
	for _, grant := range v.Grants {
		if provider.kind != "native" && provider.matches(grant.Connection) {
			result.Accounts = append(result.Accounts, v.reviewAccount(grant.Connection))
		}
	}
	if len(result.Accounts) == 0 {
		for _, c := range v.Connections {
			if !provider.matches(c.Connection) {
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
		result.URL, result.Action = provider.setupURL(request), messages.Text(v.loc, "server.api.connectionsPage.connect")
		switch provider.kind {
		case "native":
			result.Action = messages.Text(v.loc, "server.api.connectionsPage.setUpCustom")
		case "vendor":
			result.Action = messages.Text(v.loc, "server.api.connectionsPage.connectProvider", "provider", provider.Name)
		}
	case 1:
		result.URL, result.Action = result.Accounts[0].URL, messages.Text(v.loc, "server.api.connectionsPage.reviewAccess")
		if result.Accounts[0].Reconnect {
			result.Action = messages.Text(v.loc, "server.api.connectionsPage.reconnect")
		}
	default:
		result.Action, result.URL = messages.Text(v.loc, "server.api.connectionsPage.chooseAccount"), v.BaseURL+"#connection-access"
	}
	return result
}

func (ro *Router) connectionsPage(w http.ResponseWriter, r *http.Request) {
	v, err := ro.connectionPageView(r)
	if err != nil {
		writeArtifactError(w, r, "connections page", err)
		return
	}
	theme, err := ro.libraryTheme(r)
	if err != nil {
		serverError(w, r, "connections page theme", err)
		return
	}
	v.GalleryTheme = theme
	page, err := renderPage(requestLocale(r), "connections", v)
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
	if r.URL.Query().Get("preview") == "true" && v.RecoveryAccount() == nil && v.ArtifactReview == nil {
		name = "connectionGrantPreview"
	}
	page, err := renderPage(requestLocale(r), name, v)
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
		writeError(w, 404, messages.Text(requestLocale(r), "server.api.status.experimentalRelayDisabled"))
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
		writeError(w, 404, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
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
	// The portable design system rides along in the page itself (mct-4egj):
	// the bundle server serves it byte-for-byte, so the runner shows the
	// presentation the owner exported. The resolved look is also recorded on
	// the manifest, so the runner's own toolbar and Connections form wear the
	// same look from the styles each runner already ships.
	page, look := portableui.MaterializeWithChrome(r.Context(), ro.cfg.Store, a, page)
	app := bundle.New(a.Title, export.DisableAI(page), state, allowed, requirements)
	app.Manifest.Look = look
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
