package connectors

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"slices"

	"github.com/momja/Jigsmith/internal/origin"
	"github.com/momja/Jigsmith/internal/store"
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
	_, managedEnabled := s.managedRequestApp(rec.Provider)
	if managedEnabled != (rec.Kind == "vendor") {
		return ""
	}
	return rec.Provider
}

// An owner can unlink an account after its app disappears or the provider
// key is reused. Only withdrawals can use the old identity. The caller must
// authenticate the saved policy before identifying the service.
func (s *Service) withdrawalFingerprint(rec *store.ConnectionRecord, policy recipe) string {
	if !validStoredOrigins(policy.Origins) {
		return ""
	}
	switch rec.Kind {
	case "oauth":
		if rec.Provider == "github" && len(policy.Origins) == 1 {
			return serviceFingerprint(rec.Provider, "oauth", "native", rec.Provider, policy.Origins)
		}
	case "vendor":
		if policy.VendorProvider != "" && policy.VendorProvider != rec.Provider {
			return ""
		}
		spec := policy.VendorSpec
		if spec == nil || spec.Toolkit == "" {
			// Legacy accounts can still match a live request. Without that
			// match, the alias and sites alone cannot recover the old toolkit.
			if s.requestProvider(rec, policy) != "" {
				return s.RequestFingerprint(rec.Provider)
			}
			return ""
		}
		engine := savedEngine(rec, policy)
		if (spec.Engine != "" && spec.Engine != engine) || (policy.VendorEngine != "" && policy.VendorEngine != engine) ||
			!sameDestinations(spec.Origins, policy.Origins) {
			return ""
		}
		return serviceFingerprint(rec.Provider, "vendor", engine, spec.Toolkit, policy.Origins)
	}
	return ""
}

func (s *Service) managedRequestApp(provider string) (VendorProvider, bool) {
	raw, ok := s.cfg.Vendor.Providers[provider]
	if !ok || !s.cfg.VendorEnabled {
		return VendorProvider{}, false
	}
	app := raw.defaults(provider)
	return app, s.cfg.Vendor.engineConfigured(app.Engine)
}

// RequestFingerprint binds the explanation to the app the agent selected. Labels, sign-in
// settings and credentials are not service identity. When an app is absent,
// leave its bound request available for dismissal or an unchanged return.
func (s *Service) RequestFingerprint(provider string) string {
	if s == nil {
		return ""
	}
	if app, ok := s.managedRequestApp(provider); ok {
		return serviceFingerprint(provider, "vendor", app.Engine, app.Toolkit, app.Origins)
	}
	for _, p := range s.Providers() {
		if p.ID != provider {
			continue
		}
		switch p.Kind {
		case "oauth":
			return serviceFingerprint(provider, p.Kind, "native", p.ID, []string{s.cfg.GitHub.APIOrigin})
		case "native":
			return serviceFingerprint(provider, p.Kind, "native", p.ID, nil)
		}
	}
	return ""
}

func serviceFingerprint(provider, kind, engine, toolkit string, sites []string) string {
	origins, err := origin.NormalizeOrigins(sites)
	if err != nil {
		return ""
	}
	slices.Sort(origins)
	data, err := json.Marshal(append([]string{provider, kind, engine, toolkit}, origins...))
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(data)
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

// Authenticate the saved settings inside the store transaction. No database
// or provider calls are made here, and no credentials enter the request.
func (s *Service) matchesConnectionRequest(rec *store.ConnectionRecord) bool {
	policy, ok := s.verifiedPolicy(rec)
	return ok && s.requestProvider(rec, policy) != ""
}

// Requests checks active grants against this instance's provider configuration.
func (s *Service) Requests() store.ConnectionRequestStore {
	if s == nil || s.cfg.Store == nil {
		return nil
	}
	return s.cfg.Store.VerifiedConnectionRequests(s.matchesConnectionRequest, s.RequestFingerprint)
}
