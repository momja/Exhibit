package connectors

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/momja/Exhibit/internal/store"
)

// ReviewHandoff routes a built-in suggestion back to the artifact's review.
// Like a draft marker, it conveys no authorization and is never a URL.
const ReviewHandoff = "review"

// SetupContext is a server-validated destination and optional existing account.
// It travels inside the browser-bound authentication flow, never in a callback
// redirect URL supplied by the provider.
type SetupContext struct {
	RequestID string       `json:"request_id,omitempty"`
	Review    *SetupReview `json:"review,omitempty"`
	// Handoff identifies a tab-local draft or the artifact review.
	Handoff      string `json:"handoff,omitempty"`
	ArtifactID   string `json:"artifact_id,omitempty"`
	ConnectionID string `json:"connection_id,omitempty"`
}

// SetupReview identifies a particular owner review, independent of a chat
// suggestion. The browser cannot supply a return URL or service fingerprint.
type SetupReview struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Revision string `json:"revision"`
}

func (s *Service) reviewBinding(artifactID string, review *SetupReview, kind, provider string) (*store.ConnectionSetup, error) {
	if review == nil {
		return nil, nil
	}
	_, managed := s.managedRequestApp(provider)
	direct := kind == "oauth" && provider == "github" && s.cfg.OAuthEnabled && s.cfg.GitHub.ClientID != "" && s.cfg.GitHub.ClientSecret != ""
	if artifactID == "" || provider != review.Provider || (managed && kind != "vendor") || (!managed && !direct) {
		return nil, store.ErrSetupConflict
	}
	return &store.ConnectionSetup{
		ArtifactID: artifactID, ID: review.ID, Revision: review.Revision, Provider: provider,
		Fingerprint: s.RequestFingerprint(provider), VerifyAccount: s.matchesConnectionRequest,
	}, nil
}

func (s *Service) validateSetup(ctx context.Context, ownerID int64, setup SetupContext, kind, provider string) (*store.ConnectionSetup, error) {
	if setup.Review != nil {
		if setup.Handoff != "" || setup.RequestID != "" {
			return nil, store.ErrSetupConflict
		}
		binding, err := s.reviewBinding(setup.ArtifactID, setup.Review, kind, provider)
		if err != nil {
			return nil, err
		}
		current, err := s.cfg.Store.GetArtifactSetup(ctx, ownerID, setup.ArtifactID)
		if err != nil {
			return nil, err
		}
		if current.RequestedConnection(binding.ID, binding.Provider, binding.Fingerprint) == nil || current.ReviewRevision() != binding.Revision {
			return nil, store.ErrSetupConflict
		}
		return binding, nil
	}
	if setup.Handoff != "" && (setup.ArtifactID == "" || (setup.Handoff != ReviewHandoff &&
		(len(setup.Handoff) != 36 || uuid.Validate(setup.Handoff) != nil))) {
		return nil, ErrInvalid
	}
	if setup.ArtifactID == "" {
		return nil, nil
	}
	a, err := s.cfg.Store.GetArtifactReadableBy(ctx, store.ViewerID(ownerID), setup.ArtifactID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, store.ErrNotFound
	}
	return nil, nil
}

// ReconnectRequest carries replacement secrets only. A repair cannot change
// the destinations, credential position, quota, or account type already granted.
type ReconnectRequest struct {
	Secret    string `json:"secret,omitempty"`
	Username  string `json:"username,omitempty"`
	Password  string `json:"password,omitempty"`
	AccessURL string `json:"access_url,omitempty"`
}

func (s *Service) Reconnect(ctx context.Context, ownerID int64, id string, in ReconnectRequest) (*Connection, error) {
	if !s.cfg.CustomEnabled || s.cfg.Store == nil || s.cfg.Box == nil {
		return nil, ErrDisabled
	}
	lock, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	rec, err := s.cfg.Store.GetConnection(ctx, ownerID, id)
	if err != nil {
		return nil, err
	}
	if rec.Kind != "native" {
		return nil, fmt.Errorf("%w: reconnect this account with its sign-in provider", ErrInvalid)
	}
	repair, old, err := s.prepareRepair(rec)
	if err != nil {
		return nil, err
	}
	var next credential
	switch rec.Provider {
	case "api-key", "bearer":
		if in.Secret == "" || in.Username != "" || in.Password != "" || in.AccessURL != "" {
			return nil, fmt.Errorf("%w: enter a replacement credential", ErrInvalid)
		}
		next.Value = in.Secret
	case "basic":
		if in.Secret != "" {
			return nil, ErrInvalid
		}
		if in.AccessURL != "" {
			if in.Username != "" || in.Password != "" {
				return nil, fmt.Errorf("%w: use a credential URL or separate username and password", ErrInvalid)
			}
			origin, parsed, err := parseBasicAccessURL(in.AccessURL)
			if err != nil {
				return nil, err
			}
			if len(repair.policy.Origins) != 1 || origin != repair.policy.Origins[0] || parsed.BasePath != old.BasePath {
				return nil, fmt.Errorf("%w: the replacement URL must keep the existing service and path", ErrInvalid)
			}
			next = parsed
		} else {
			next = credential{Username: in.Username, Password: in.Password, BasePath: old.BasePath, Endpoint: old.Endpoint}
		}
		if next.Username == "" || next.Password == "" || strings.Contains(next.Username, ":") {
			return nil, fmt.Errorf("%w: enter a username and password", ErrInvalid)
		}
	default:
		return nil, ErrInvalid
	}
	if strings.ContainsAny(next.Value+next.Username+next.Password, "\r\n") || len(next.Value)+len(next.Username)+len(next.Password) > 16384 {
		return nil, fmt.Errorf("%w: credential has an invalid format", ErrInvalid)
	}
	return s.repairCredential(ctx, repair, next)
}

// Keep the authenticated policy with the exact record the store must compare
// before replacing a credential. A pending sign-in never holds the old secret.
type credentialRepair struct {
	record     *store.ConnectionRecord
	policy     recipe
	setup      *store.ConnectionSetup
	retirement *store.PendingVendorConnection
}

func (s *Service) prepareRepair(rec *store.ConnectionRecord) (*credentialRepair, credential, error) {
	policy, old, err := s.readCredential(rec)
	if err != nil {
		return nil, credential{}, err
	}
	return &credentialRepair{record: rec, policy: policy}, old, nil
}

// Caller holds the connection lock where concurrent request refresh is possible.
func (s *Service) repairCredential(ctx context.Context, repair *credentialRepair, next credential) (*Connection, error) {
	rec, policy := repair.record, repair.policy
	updatedRecord := *rec
	updatedRecord.ExternalRef = next.VendorConnectionID
	sealed, err := sealCredential(s.cfg.Box, &updatedRecord, policy, next)
	if err != nil {
		return nil, err
	}
	// Finish fallible metadata reads before committing. Reporting an error
	// after commit would send the adopted credential through abort cleanup.
	updatedRecord.Status = "active"
	updatedRecord.EncryptedSecret = sealed
	meta, err := s.verifiedMetadata(ctx, &updatedRecord, policy)
	if err != nil {
		return nil, err
	}
	if err := s.cfg.Store.RepairConnectionForSetup(ctx, rec, sealed, updatedRecord.ExternalRef, s.requestProvider(rec, policy), repair.setup, repair.retirement); err != nil {
		return nil, err
	}
	s.mu.Lock()
	for token, binding := range s.standins {
		if binding.connectionID == rec.ID {
			delete(s.standins, token)
		}
	}
	s.mu.Unlock()
	return meta, nil
}
