package api

import (
	"net/url"
	"slices"

	"github.com/momja/Exhibit/internal/connectors"
)

// Setup can offer direct and managed sign-in for the same provider key.
// Suggestions use the unqualified ID, with the configured managed service
// taking precedence. Never use a built-in account for a managed request.
type connectionDirectory struct {
	apps      map[string]connectionSetupOption
	providers requestProviders
}

func connectionSetupID(kind, provider string) string {
	if kind == "vendor" {
		return "vendor:" + provider
	}
	return provider
}

func connectionApps(builtins []connectors.Provider, managed []connectors.VendorProviderInfo) connectionDirectory {
	d := connectionDirectory{
		apps:      make(map[string]connectionSetupOption),
		providers: make(requestProviders, 0, len(builtins)+len(managed)),
	}
	for _, p := range managed {
		id := connectionSetupID("vendor", p.ID)
		d.apps[id] = connectionSetupOption{ID: id, Name: p.Name, Icon: p.Toolkit, Engine: p.Engine, DeliveryMode: p.DeliveryMode}
		d.providers = append(d.providers, agentConnectionProvider{ID: p.ID, Name: p.Name, Enabled: true, Origins: p.Origins, kind: "vendor", icon: p.Toolkit})
	}
	for _, p := range builtins {
		if p.Kind == "vendor" {
			continue // Generic acquisition method, not an actual service.
		}
		managedApp, shadowed := d.apps[connectionSetupID("vendor", p.ID)]
		if p.Enabled && p.Kind == "oauth" {
			name := p.Name
			if shadowed && managedApp.Name == name {
				name += " (direct)"
			}
			d.apps[p.ID] = connectionSetupOption{ID: p.ID, Name: name, Icon: p.ID}
		}
		if !shadowed {
			d.providers = append(d.providers, agentConnectionProvider{ID: p.ID, Name: p.Name, Enabled: p.Enabled, kind: p.Kind, icon: p.ID})
		}
	}
	return d
}

func (d connectionDirectory) forAccount(c connectors.Connection) connectionSetupOption {
	if c.Kind == "native" {
		return connectionSetupOption{Name: "Custom connection"}
	}
	if app, ok := d.apps[connectionSetupID(c.Kind, c.Provider)]; ok && !c.ProviderChanged {
		return app
	}
	// Don't offer Build using the identity of an app that has changed or
	// disappeared. Keep the original label, or the approved host for legacy rows.
	name := c.SavedAppName
	if name == "" {
		name = connectionHost(c)
	}
	return connectionSetupOption{Name: name, Icon: c.SavedToolkit}
}

func (p agentConnectionProvider) matches(c connectors.Connection) bool {
	return p.ID != "" && c.Provider == p.ID && c.Kind == p.kind && !c.ProviderChanged
}

func (p agentConnectionProvider) linked(grants []connectors.Grant) bool {
	// Custom recipes identify a sign-in method shared by unrelated sites.
	return p.kind != "native" && slices.ContainsFunc(grants, func(g connectors.Grant) bool {
		return p.matches(g.Connection) && g.Connection.Status == "active"
	})
}

// An approved origin can distinguish services on different ports without
// including account labels, paths or credentials.
func connectionHost(c connectors.Connection) string {
	if len(c.Origins) == 0 {
		return ""
	}
	u, err := url.Parse(c.Origins[0])
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return u.Host
}
