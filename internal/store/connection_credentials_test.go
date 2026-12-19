package store

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCredentialUpgradeKeepsAllBatchesAndAgentKeysAtomic(t *testing.T) {
	ctx := t.Context()
	db := newTestStore(t)
	_, err := db.db.ExecContext(ctx, `WITH RECURSIVE ids(i) AS (
 VALUES(1) UNION ALL SELECT i+1 FROM ids WHERE i<201
 ) INSERT INTO connections(id,owner_id,name,provider,kind,recipe_json,encrypted_secret)
 SELECT printf('account-%03d',i),1,'Example','bearer','native','{}','legacy:old' FROM ids`)
	require.NoError(t, err)
	require.NoError(t, db.SetAgentKey(ctx, &AgentKey{OwnerID: 2, Provider: "fixture", KeyCiphertext: "old"}))
	upgrade := func(c *ConnectionRecord) error {
		c.EncryptedSecret = "converted"
		return nil
	}
	check := func(connection, agent string) {
		t.Helper()
		var count int
		require.NoError(t, db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM connections WHERE encrypted_secret=?", connection).Scan(&count))
		require.Equal(t, 201, count)
		key, err := db.GetAgentKey(ctx, 2)
		require.NoError(t, err)
		require.Equal(t, agent, key.KeyCiphertext)
	}
	failed := errors.New("could not verify agent key")
	err = db.BackfillConnectionCredentials(ctx, upgrade, func(string) (string, error) { return "", failed })
	require.ErrorIs(t, err, failed)
	check("legacy:old", "old")
	require.NoError(t, db.BackfillConnectionCredentials(ctx, upgrade, func(string) (string, error) { return "new", nil }))
	check("converted", "new")
}
