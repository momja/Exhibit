package connectors

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/momja/Exhibit/internal/secrets"
	"github.com/momja/Exhibit/internal/store"
)

// BackfillCredentials runs after the SQL migrations, before any connector
// traffic. This is the only place that accepts the old encryption format.
func BackfillCredentials(ctx context.Context, db *store.SQLiteStore, box *secrets.Box) error {
	return db.BackfillConnectionCredentials(ctx, func(rec *store.ConnectionRecord) error {
		policy, c, ok := legacyCredential(box, rec)
		if !ok {
			// Keep the original bytes for recovery. A bad row must neither stop
			// unrelated accounts nor silently turn into an anonymous request.
			if rec.Status == "active" {
				rec.Status = "reconnect"
			}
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
		return nil
	})
}

func legacyCredential(box *secrets.Box, rec *store.ConnectionRecord) (recipe, credential, bool) {
	var policy recipe
	var c credential
	encoded, ok := strings.CutPrefix(rec.EncryptedSecret, "legacy:")
	if !ok || json.Unmarshal([]byte(rec.RecipeJSON), &policy) != nil || len(policy.Origins) == 0 {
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
