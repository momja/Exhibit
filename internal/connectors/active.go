package connectors

import (
	"context"
	"errors"

	"github.com/momja/Jigsmith/internal/store"
)

// HasActiveConnection verifies only the selected personal account. The picker
// does not need usage metadata or credentials from any other account.
func (s *Service) HasActiveConnection(ctx context.Context, ownerID int64, id string) (bool, error) {
	account, err := s.cfg.Store.GetConnection(ctx, ownerID, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if account.Status != "active" {
		return false, nil
	}
	_, verified := s.verifiedPolicy(account)
	return verified, nil
}
