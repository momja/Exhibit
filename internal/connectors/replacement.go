package connectors

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"

	"github.com/momja/Jigsmith/internal/store"
)

// ReplacementRequired means sign-in returned, but existing access has not
// moved. ID identifies a short-lived, browser-bound decision. It is neither
// a provider reference nor a credential.
type ReplacementRequired struct{ ID string }

func (*ReplacementRequired) Error() string { return "confirm the replacement sign-in" }

func (s *Service) checkReplacement(ctx context.Context, rec *store.ConnectionRecord, setup SetupContext) error {
	if _, err := s.validateSetup(ctx, rec.OwnerID, setup, rec.Kind, rec.Provider); err != nil {
		return err
	}
	current, err := s.cfg.Store.GetConnection(ctx, rec.OwnerID, rec.ID)
	if err != nil {
		return err
	}
	if current.EncryptedSecret != rec.EncryptedSecret || current.RecipeJSON != rec.RecipeJSON || current.ExternalRef != rec.ExternalRef {
		return ErrInvalid
	}
	return nil
}

// A replacement belongs to one sign-in, saved account, viewer and browser.
// Both the confirmation screen and its POST must match all four.
func (s *Service) replacement(ownerID int64, binding, account, id string) (*oauthFlow, *vendorFlow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hash := sha256.Sum256([]byte(binding))
	if f, ok := s.flows[id]; ok && f.repair != nil && f.code != "" && f.ownerID == ownerID &&
		f.repair.record.ID == account && f.expires.After(s.cfg.Now()) && subtle.ConstantTimeCompare(hash[:], f.binding[:]) == 1 {
		return &f, nil
	}
	if f, ok := s.vendorFlows[id]; ok && f.repair != nil && f.awaitingReplacement && f.ownerID == ownerID &&
		f.repair.ID == account && f.expires.After(s.cfg.Now()) && subtle.ConstantTimeCompare(hash[:], f.binding[:]) == 1 {
		return nil, &f
	}
	return nil, nil
}

func (s *Service) ReplacementSetup(ownerID int64, binding, account, id string) *SetupContext {
	oauth, managed := s.replacement(ownerID, binding, account, id)
	if oauth != nil {
		return &oauth.setup
	}
	if managed != nil {
		return &managed.setup
	}
	return nil
}

// DecideReplacement consumes the exact sign-in displayed to the owner.
// Concurrent confirmations and the managed cleanup worker share a flow lock.
func (s *Service) DecideReplacement(ctx context.Context, ownerID int64, binding, account, id string, confirm bool) (*Connection, *SetupContext, error) {
	release := s.vendorFlowLocks.acquire(id)
	defer release()
	oauth, managed := s.replacement(ownerID, binding, account, id)
	if oauth != nil {
		s.mu.Lock()
		delete(s.flows, id)
		s.mu.Unlock()
		if !confirm {
			return nil, &oauth.setup, nil
		}
		if err := s.checkReplacement(ctx, oauth.repair.record, oauth.setup); err != nil {
			return nil, nil, err
		}
		return s.exchangeOAuth(ctx, *oauth, oauth.code, Limits{})
	}
	if managed != nil {
		if !confirm {
			// A failed revocation remains queued for maintenance. The saved
			// account and its access are unchanged in either case.
			_ = s.abortVendorFlow(ctx, *managed)
			return nil, &managed.setup, nil
		}
		c, err := s.saveReadyVendor(ctx, *managed, "", Limits{})
		return c, &managed.setup, err
	}
	return nil, nil, store.ErrSetupConflict
}
