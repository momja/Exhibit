package store

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// HoldWriter occupies the only writer connection until the returned function
// is called, for tests that drive the store through another package.
func HoldWriter(t *testing.T, s *SQLiteStore) (release func()) {
	t.Helper()
	tx, err := s.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	return func() { require.NoError(t, tx.Rollback()) }
}
