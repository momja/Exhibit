package connectors

// OAuthOrigins returns only the API sites of a reviewed direct service.
// Sign-in, token exchange and account-specific URLs are never discovery data.
func (s *Service) OAuthOrigins(id string) []string {
	if id == "github" && s.cfg.OAuthEnabled {
		if site, err := normalizeHTTPSOrigin(s.cfg.GitHub.APIOrigin); err == nil {
			return []string{site}
		}
	}
	return nil
}
