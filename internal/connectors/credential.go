package connectors

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/momja/Exhibit/internal/secrets"
	"github.com/momja/Exhibit/internal/store"
)

// The format identifies both the version on disk and the purpose used to
// derive its key. Readers never fall back to a less restrictive format.
const (
	credentialFormat = "exhibit-connection-v1:"
	cacheFormat      = "exhibit-connection-cache-v1:"
)

// Use the same parsed policy for verification and for delivery. Its typed
// encoding is independent of JSON field order and whitespace. Private Basic
// paths are inside the authenticated payload and never leave it as metadata.
func credentialContext(rec *store.ConnectionRecord, policy recipe) ([]byte, error) {
	data, err := json.Marshal(struct {
		OwnerID                                 int64
		ID, Kind, Provider, Engine, ExternalRef string
		Policy                                  recipe
	}{rec.OwnerID, rec.ID, rec.Kind, rec.Provider, rec.Engine, rec.ExternalRef, policy})
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(data)
	return digest[:], nil
}

func (s *Service) newConnection(ownerID int64, name, provider, kind string, policy recipe, c credential) (*store.ConnectionRecord, error) {
	data, err := json.Marshal(policy)
	if err != nil {
		return nil, err
	}
	rec := &store.ConnectionRecord{ID: uuid.NewString(), OwnerID: ownerID, Name: name, Provider: provider, Kind: kind, RecipeJSON: string(data)}
	if kind == "vendor" {
		rec.Engine = policy.VendorEngine
		rec.ExternalRef = c.VendorConnectionID
	}
	rec.EncryptedSecret, err = sealCredential(s.cfg.Box, rec, policy, c)
	if err != nil {
		return nil, errors.New("encrypt connection credential")
	}
	return rec, nil
}

func sealCredential(box *secrets.Box, rec *store.ConnectionRecord, policy recipe, c credential) (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	context, err := credentialContext(rec, policy)
	if err != nil {
		return "", err
	}
	sealed, err := box.EncryptFor(credentialFormat, raw, context)
	if err != nil {
		return "", err
	}
	return credentialFormat + sealed, nil
}

func (s *Service) readCredential(rec *store.ConnectionRecord) (recipe, credential, error) {
	var policy recipe
	var c credential
	encoded, ok := strings.CutPrefix(rec.EncryptedSecret, credentialFormat)
	if !ok || json.Unmarshal([]byte(rec.RecipeJSON), &policy) != nil {
		return recipe{}, credential{}, vendorFailure(rec.Engine, VendorNeedsReconnect)
	}
	context, err := credentialContext(rec, policy)
	if err != nil {
		return recipe{}, credential{}, err
	}
	raw, err := s.cfg.Box.DecryptFor(credentialFormat, encoded, context)
	if err != nil || json.Unmarshal([]byte(raw), &c) != nil {
		return recipe{}, credential{}, vendorFailure(rec.Engine, VendorNeedsReconnect)
	}
	return policy, c, nil
}

// An entry belongs to one viewer's connection and one request, even if
// several connections would otherwise accept the same cached response.
func cacheContext(rec *store.ConnectionRecord, hash string) ([]byte, error) {
	return json.Marshal(struct {
		OwnerID                          int64
		ID, Engine, ExternalRef, Request string
	}{rec.OwnerID, rec.ID, rec.Engine, rec.ExternalRef, hash})
}

func (s *Service) sealCache(rec *store.ConnectionRecord, hash string, raw []byte) (string, error) {
	context, err := cacheContext(rec, hash)
	if err != nil {
		return "", err
	}
	sealed, err := s.cfg.Box.EncryptFor(cacheFormat, raw, context)
	if err != nil {
		return "", err
	}
	return cacheFormat + sealed, nil
}

func (s *Service) openCache(rec *store.ConnectionRecord, hash, sealed string) (string, error) {
	encoded, ok := strings.CutPrefix(sealed, cacheFormat)
	if !ok {
		return "", errors.New("unknown connection cache format")
	}
	context, err := cacheContext(rec, hash)
	if err != nil {
		return "", err
	}
	return s.cfg.Box.DecryptFor(cacheFormat, encoded, context)
}
