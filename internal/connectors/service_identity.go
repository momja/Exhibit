package connectors

import (
	"encoding/json"
	"slices"

	"github.com/momja/Exhibit/internal/store"
)

// A provider key is an operator-defined alias. A change of label alone is
// harmless, but reusing an alias for another service must not reinterpret the
// existing credential, even when both services use the same OAuth engine.
func (s *Service) matchesProvider(rec *store.ConnectionRecord, policy recipe) bool {
	switch rec.Kind {
	case "vendor":
		raw, ok := s.cfg.Vendor.Providers[rec.Provider]
		if !ok || (policy.VendorProvider != "" && policy.VendorProvider != rec.Provider) {
			return false
		}
		current := raw.defaults(rec.Provider)
		if current.Engine != savedEngine(rec, policy) || !sameDestinations(current.Origins, policy.Origins) {
			return false
		}
		// Older managed accounts pinned only the provider and its origins.
		return policy.VendorSpec == nil || policy.VendorSpec.Toolkit == "" || current.Toolkit == policy.VendorSpec.Toolkit
	case "oauth":
		return rec.Provider == "github" && len(policy.Origins) == 1 && s.cfg.GitHub.APIOrigin == policy.Origins[0]
	default:
		return rec.Kind == "native"
	}
}

func savedEngine(rec *store.ConnectionRecord, policy recipe) string {
	if rec.Engine != "" {
		return rec.Engine
	}
	if policy.VendorEngine != "" {
		return policy.VendorEngine
	}
	return "nango"
}

// Both lists have been normalized and deduplicated. The operator's order
// does not change the sites a service can use.
func sameDestinations(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, site := range a {
		if !slices.Contains(b, site) {
			return false
		}
	}
	return true
}

// A request names a configured provider. If a managed alias shadows a
// built-in provider, only the managed account can satisfy that request.
func (s *Service) requestProvider(rec *store.ConnectionRecord, policy recipe) string {
	if !s.matchesProvider(rec, policy) {
		return ""
	}
	managed, ok := s.cfg.Vendor.Providers[rec.Provider]
	managedEnabled := ok && s.cfg.VendorEnabled && s.cfg.Vendor.engineConfigured(managed.defaults(rec.Provider).Engine)
	if managedEnabled != (rec.Kind == "vendor") {
		return ""
	}
	return rec.Provider
}

// Match inside the store transaction without reading account secrets or
// performing further database work.
func (s *Service) matchesConnectionRequest(rec *store.ConnectionRecord) bool {
	var policy recipe
	return json.Unmarshal([]byte(rec.RecipeJSON), &policy) == nil && s.requestProvider(rec, policy) != ""
}

// Requests checks active grants against this instance's provider configuration.
func (s *Service) Requests() store.ConnectionRequestStore {
	if s == nil || s.cfg.Store == nil {
		return nil
	}
	return s.cfg.Store.ConnectionRequests(s.matchesConnectionRequest)
}
