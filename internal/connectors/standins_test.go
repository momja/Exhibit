package connectors

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBasicStandinRequiresValidDestinationBeforeIssuingToken(t *testing.T) {
	s, path := testService(t)
	ctx := t.Context()
	account, err := s.Create(ctx, 1, CreateRequest{Name: "Calendar", Recipe: "basic", Origin: "https://calendar.example.test", Username: "fixture", Password: "fixture"}, UnlimitedLimits())
	require.NoError(t, err)
	_, err = s.Grant(ctx, 1, "app", GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)
	row, err := s.cfg.Store.GetConnection(ctx, 1, account.ID)
	require.NoError(t, err)
	policy, c, err := s.readCredential(row)
	require.NoError(t, err)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()

	// Exercise the reader independently of the import and setup checks.
	// Even an authenticated Basic record must have a usable destination.
	for _, origins := range [][]string{nil, {"https://%"}, {"http://localhost"}, {"https://calendar.example.test/path"}} {
		policy.Origins = origins
		raw, err := json.Marshal(policy)
		require.NoError(t, err)
		sealed, err := sealCredential(s.cfg.Box, row, policy, c)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE connections SET recipe_json=?,encrypted_secret=? WHERE id=?`, string(raw), sealed, row.ID)
		require.NoError(t, err)
		handle, err := s.Standin(ctx, 1, "app", row.ID)
		require.ErrorIs(t, err, ErrNeedsReconnect)
		require.Nil(t, handle)
		require.Empty(t, s.standins)
	}
}
