package api

import (
	"net/url"
	"slices"
	"strings"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/messages"
)

// Setup can offer direct and managed sign-in for the same provider key.
// Suggestions use the unqualified ID, with the configured managed service
// taking precedence. Never use a built-in account for a managed request.
type connectionDirectory struct {
	Custom    []connectors.Provider
	apps      map[string]connectionSetupOption
	providers requestProviders
}

func (ro *Router) connectionDirectory() connectionDirectory {
	s := ro.cfg.Connections
	if s == nil {
		return connectionDirectory{}
	}
	return connectionApps(s.Providers(), s.VendorProviders())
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
	// Display names are operator-defined and can be shared by independent
	// services. Use the same qualified name in setup, suggestions and Build.
	names := make(map[string]int)
	for _, p := range managed {
		names[strings.ToLower(p.Name)]++
	}
	for _, p := range managed {
		id := connectionSetupID("vendor", p.ID)
		name := p.Name
		if names[strings.ToLower(p.Name)] > 1 {
			name += " (" + serviceQualifier(p, managed) + ")"
		}
		d.apps[id] = connectionSetupOption{ID: id, Name: name, Icon: p.Toolkit, Engine: p.Engine, DeliveryMode: p.DeliveryMode}
		d.providers = append(d.providers, agentConnectionProvider{ID: p.ID, Name: name, Enabled: true, Origins: p.Origins, kind: "vendor", icon: p.Toolkit})
	}
	for _, p := range builtins {
		switch p.Kind {
		case "vendor":
			continue // Generic acquisition method, not an actual service.
		case "native":
			d.Custom = append(d.Custom, p)
		}
		_, shadowed := d.apps[connectionSetupID("vendor", p.ID)]
		if p.Enabled && p.Kind == "oauth" {
			if names[strings.ToLower(p.Name)] > 0 {
				p.Name += " (direct)"
			}
			d.apps[p.ID] = connectionSetupOption{ID: p.ID, Name: p.Name, Icon: p.ID}
		}
		if !shadowed {
			d.providers = append(d.providers, agentConnectionProvider{ID: p.ID, Name: p.Name, Enabled: p.Enabled, kind: p.Kind, icon: p.ID})
		}
	}
	return d
}

func serviceQualifier(app connectors.VendorProviderInfo, apps []connectors.VendorProviderInfo) string {
	host := connectionHost(app.Origins)
	if host == "" || slices.ContainsFunc(apps, func(other connectors.VendorProviderInfo) bool {
		return other.ID != app.ID && strings.EqualFold(other.Name, app.Name) && connectionHost(other.Origins) == host
	}) {
		return app.ID
	}
	return host
}

func (d connectionDirectory) forAccount(c connectors.Connection) connectionSetupOption {
	if c.Kind == "native" {
		return connectionSetupOption{Name: messages.Text(messages.EnglishUS, "server.api.connectionsPage.customConnection")}
	}
	if app, ok := d.apps[connectionSetupID(c.Kind, c.Provider)]; ok && !c.ProviderChanged {
		return app
	}
	// Don't offer Build using the identity of an app that has changed or
	// disappeared. Keep the original label, or the approved host for legacy rows.
	name := c.SavedAppName
	if name == "" {
		name = connectionHost(c.Origins)
	}
	return connectionSetupOption{Name: name, Icon: c.SavedToolkit}
}

func (p agentConnectionProvider) matches(c connectors.Connection) bool {
	return p.ID != "" && c.Provider == p.ID && c.Kind == p.kind && !c.ProviderChanged
}

// Custom recipes identify a sign-in method shared by unrelated sites.
// A named service with a broken grant still reserves its original account.
func (p agentConnectionProvider) grant(grants []connectors.Grant) *connectors.Connection {
	if p.kind == "native" {
		return nil
	}
	var found *connectors.Connection
	for i := range grants {
		c := &grants[i].Connection
		if p.matches(*c) {
			found = c
			if c.Status == "active" {
				break
			}
		}
	}
	return found
}

// An approved origin can distinguish services on different ports without
// including account labels, paths or credentials.
func connectionHost(origins []string) string {
	if len(origins) == 0 {
		return ""
	}
	u, err := url.Parse(origins[0])
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return u.Host
}
