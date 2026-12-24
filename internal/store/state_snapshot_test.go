package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The owner switches to private state and then saves, both while a recipient's
// read waits for the writer. The recipient must never see that private save.
func TestRecipientReadDoesNotStraddleSwitchToPrivateState(t *testing.T) {
	f := newSharedFixture(t, ShareStateShared)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// A data policy is what makes the recipient's read need the writer.
	putPolicyConnection(t, f.s, alice, "policy", "https://api.example.test")
	require.NoError(t, f.s.PutConnectionGrant(ctx, ConnectionGrantRecord{ArtifactID: f.artifactID, ViewerID: alice, ConnectionID: "policy"}))

	waits := f.s.db.Stats().WaitCount
	tx, err := f.s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	require.NoError(t, updateArtifactTx(ctx, tx, alice, f.artifactID, map[string]any{"share_state_mode": ShareStateOwn}))
	_, err = tx.ExecContext(ctx, "UPDATE artifact_state SET value='private' WHERE artifact_id=? AND user_id=?", f.artifactID, alice)
	require.NoError(t, err)

	type result struct {
		state map[string]string
		err   error
	}
	read := make(chan result, 1)
	go func() {
		state, err := f.s.GetStateAsViewer(ctx, ViewerID(bob), f.artifactID)
		read <- result{state, err}
	}()
	require.Eventually(t, func() bool { return f.s.db.Stats().WaitCount > waits }, 5*time.Second, time.Millisecond,
		"the read did not reach the writer")
	require.NoError(t, tx.Commit())

	got := <-read
	require.NoError(t, got.err)
	require.Empty(t, got.state, "the recipient has no private rows of their own")
}

// Most artifacts have no data policy, so their reads never reach the writer.
// Here the owner goes private and saves after the recipient's access check,
// ahead of each query that follows it.
func TestRecipientReadUsesTheSnapshotThatAuthorizedIt(t *testing.T) {
	for _, table := range []string{"artifact_connection_data_policies", "artifact_state"} {
		t.Run("before "+table, func(t *testing.T) {
			f := newSharedFixture(t, ShareStateShared)
			ctx := t.Context()
			switched := false
			pool := f.s.reads
			f.s.reads = sql.OpenDB(hookedReads{pool: pool, beforeQuery: func(query string) {
				if switched || !strings.Contains(query, "FROM "+table) {
					return
				}
				switched = true
				require.NoError(t, f.s.UpdateArtifact(ctx, alice, f.artifactID, map[string]any{"share_state_mode": ShareStateOwn}))
				_, err := f.s.db.ExecContext(ctx, "UPDATE artifact_state SET value='private' WHERE artifact_id=? AND user_id=?", f.artifactID, alice)
				require.NoError(t, err)
			}})
			t.Cleanup(func() { require.NoError(t, pool.Close()) })

			state, err := f.s.GetStateAsViewer(ctx, ViewerID(bob), f.artifactID)
			require.NoError(t, err)
			require.True(t, switched, "the owner's switch did not run")
			require.Equal(t, map[string]string{"seed": "value"}, state)
		})
	}
}

// hookedReads opens connections that call beforeQuery ahead of each query.
type hookedReads struct {
	pool        *sql.DB
	beforeQuery func(query string)
}

func (h hookedReads) Driver() driver.Driver { return h.pool.Driver() }

func (h hookedReads) Connect(ctx context.Context) (driver.Conn, error) {
	held, err := h.pool.Conn(ctx)
	if err != nil {
		return nil, err
	}
	conn := &hookedConn{held: held, beforeQuery: h.beforeQuery}
	return conn, held.Raw(func(c any) error { conn.Conn = c.(driver.Conn); return nil })
}

type hookedConn struct {
	driver.Conn
	held        *sql.Conn
	beforeQuery func(query string)
}

func (c *hookedConn) Close() error { return c.held.Close() }

func (c *hookedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c *hookedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.beforeQuery(query)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}
