package connectors

import (
	"context"
	"errors"

	"github.com/momja/Exhibit/internal/store"
)

// HasActiveConnection checks one personal account without decrypting credentials
// or loading usage metadata for every account on each search.
func (s *Service) HasActiveConnection(ctx context.Context, ownerID int64, id string) (bool, error) {
	account, err := s.cfg.Store.GetConnection(ctx, ownerID, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return account.Status == "active", nil
}
