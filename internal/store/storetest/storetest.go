// Package storetest opens SQLite stores for tests.
package storetest

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// Migrating an empty database costs far more than most tests do, so each test
// binary migrates once. Closing the only connection checkpoints the WAL into
// the file before it is read.
var emptyDatabase = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "test-schema-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "empty.db")
	st, err := store.OpenSQLite(path)
	if err != nil {
		return nil, err
	}
	if err := st.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// Open returns an empty, fully migrated store of the test's own, closed when
// the test ends, and the path of its database file.
func Open(t testing.TB) (*store.SQLiteStore, string) {
	t.Helper()
	schema, err := emptyDatabase()
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "test.db")
	require.NoError(t, os.WriteFile(path, schema, 0o600))
	st, err := store.OpenSQLite(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	return st, path
}
