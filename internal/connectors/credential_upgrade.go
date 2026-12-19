package connectors

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/momja/Exhibit/internal/secrets"
	"github.com/momja/Exhibit/internal/store"
)

// UpgradeLegacyCredentials is an offline operation on a trusted snapshot.
// The old format authenticated no settings. A database value alone must
// never authorize conversion during normal server startup or a request.
func UpgradeLegacyCredentials(ctx context.Context, db *store.SQLiteStore, box *secrets.Box) (upgraded, unreadable int, err error) {
	err = db.BackfillConnectionCredentials(ctx, func(rec *store.ConnectionRecord) error {
		policy, c, ok := legacyCredential(box, rec)
		if !ok {
			// Leave both bytes and provider status intact. Reads report
			// needs_reconnect until a trusted retry succeeds with the old key.
			unreadable++
			return nil
		}
		if rec.Kind == "vendor" {
			rec.ExternalRef = c.VendorConnectionID
		}
		sealed, err := sealCredential(box, rec, policy, c)
		if err != nil {
			return err
		}
		rec.EncryptedSecret = sealed
		upgraded++
		return nil
	})
	return upgraded, unreadable, err
}

func legacyCredential(box *secrets.Box, rec *store.ConnectionRecord) (recipe, credential, bool) {
	var policy recipe
	var c credential
	encoded, ok := strings.CutPrefix(rec.EncryptedSecret, "legacy:")
	if !ok || json.Unmarshal([]byte(rec.RecipeJSON), &policy) != nil || !validStoredOrigins(policy.Origins) {
		return policy, c, false
	}
	if policy.VendorSpec != nil && !validStoredOrigins(policy.VendorSpec.Origins) {
		return policy, c, false
	}
	raw, err := box.Decrypt(encoded)
	if err != nil || json.Unmarshal([]byte(raw), &c) != nil {
		return policy, c, false
	}
	switch rec.Kind {
	case "vendor":
		// Migration 049 left some Nango references only in the sealed payload.
		if !validVendorReference(c.VendorConnectionID) || rec.ExternalRef != "" && rec.ExternalRef != c.VendorConnectionID {
			return policy, c, false
		}
	case "oauth":
		var token struct {
			AccessToken string `json:"access_token"`
		}
		if json.Unmarshal(c.OAuthToken, &token) != nil || token.AccessToken == "" {
			return policy, c, false
		}
	case "native":
		if rec.Provider == "basic" {
			if c.Username == "" || c.Password == "" {
				return policy, c, false
			}
			if c.BasePath == "" && c.Endpoint != "" && policy.Endpoint != "" {
				// Older Basic credentials stored the complete private endpoint.
				c.BasePath = (&url.URL{Path: strings.TrimSuffix(c.Endpoint, policy.Endpoint)}).EscapedPath()
				if c.BasePath == "" {
					c.BasePath = "/"
				}
			}
		} else if c.Value == "" {
			return policy, c, false
		}
	default:
		return policy, c, false
	}
	return policy, c, true
}

// The relay matches exact, canonical HTTPS origins. Do not silently rewrite a
// stored destination that the user would need to review again.
func validStoredOrigins(origins []string) bool {
	for _, site := range origins {
		if normalized, err := normalizeHTTPSOrigin(site); err != nil || normalized != site {
			return false
		}
	}
	return len(origins) > 0
}
