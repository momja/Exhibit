package api

import (
	"context"
	"io"
	"testing"

	"github.com/momja/Jigsmith/internal/blob"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestHomeNamedRecipientsAndAccountRemoval(t *testing.T) {
	f := newHomeFixture(t)
	s := f.ro.cfg.Store.(*store.SQLiteStore)
	ctx := t.Context()
	third, err := s.UpsertUser(ctx, "sub-three", "three@example.test")
	require.NoError(t, err)
	for _, viewer := range []int64{f.ownerOne, third.ID} {
		_, err := s.CreateGrant(ctx, f.ownerTwo, f.artifactTwo, viewer)
		require.NoError(t, err)
	}
	f.seed(f.ownerOne, 1)
	f.seed(third.ID, 2)
	a, b, owner := f.pair(f.ownerOne), f.pair(third.ID), f.pair(f.ownerTwo)
	pa, pb, po := f.install(a), f.install(b), f.install(owner)
	require.Equal(t, 404, f.call(b, "GET", pa+"/projection", nil).Code)
	require.Equal(t, 404, f.call(owner, "GET", pb+"/projection", nil).Code)

	var notices []int64
	s.OnStateChange(func(artifact string, principal int64) {
		require.Equal(t, f.artifactTwo, artifact)
		notices = append(notices, principal)
	})
	private := f.command(b, pb, 2)
	require.Equal(t, 200, f.call(b, "POST", pb+"/actions", private).Code)
	f.command(b, pb, 3)
	f.command(a, pa, 1)
	f.command(owner, po, 3)
	require.Equal(t, []int64{third.ID}, notices)

	// A mode transition removes the right to replay an existing receipt.
	require.NoError(t, s.UpdateArtifact(ctx, f.ownerTwo, f.artifactTwo, map[string]any{"share_state_mode": "shared"}))
	receipt := pb + "/operations/" + private.OperationID
	require.Equal(t, 409, f.call(b, "GET", receipt, nil).Code)
	require.Equal(t, pa, f.install(a))
	require.Equal(t, pb, f.install(b))
	require.Equal(t, po, f.install(owner))
	shared := f.command(a, pa, 3)
	require.Equal(t, 200, f.call(a, "POST", pa+"/actions", shared).Code)
	f.command(b, pb, 4)
	f.command(owner, po, 4)
	require.Equal(t, []int64{third.ID, f.ownerTwo}, notices)
	require.NoError(t, s.DeleteGrant(ctx, f.ownerTwo, f.artifactTwo, f.ownerOne))
	require.Equal(t, 404, f.call(a, "GET", pa+"/operations/"+shared.OperationID, nil).Code)
	f.command(b, pb, 4)

	require.NoError(t, s.SetUserDisabled(ctx, third.ID, true))
	require.Equal(t, 401, f.call(b, "GET", pb+"/projection", nil).Code)
	require.NoError(t, s.SetUserDisabled(ctx, third.ID, false))
	require.Equal(t, 401, f.call(b, "POST", pb+"/actions", private).Code)
	fresh := f.pair(third.ID)
	updated := f.install(fresh)
	require.NotEqual(t, pb, updated)
	f.command(fresh, updated, 4)
	v, err := s.GetVersion(ctx, f.ownerTwo, f.artifactTwo, f.document.HeadSeq)
	require.NoError(t, err)
	removed, err := s.DeleteAccount(ctx, f.ownerTwo)
	require.NoError(t, err)
	require.Contains(t, removed, v.Home.BlobID)
	require.Contains(t, removed, v.WidgetBlobID)
	require.Equal(t, 401, f.call(owner, "GET", po+"/projection", nil).Code)
	require.Equal(t, 404, f.call(fresh, "GET", updated+"/projection", nil).Code)
	require.NotContains(t, f.call(fresh, "GET", "/picker", nil).Body.String(), "Water")
}

// Read permission was checked at routing time. Force a second writer to
// commit after the definition lookup, just before the serialized mutation.
type beforeHomeWrite struct {
	blob.Store
	interleave func()
}

func (s beforeHomeWrite) Get(ctx context.Context, id string) (io.ReadCloser, error) {
	result, err := s.Store.Get(ctx, id)
	if err == nil {
		s.interleave()
	}
	return result, err
}

func TestHomeAuthorizationDuringWrite(t *testing.T) {
	for _, change := range []string{"disable", "revoke", "unshare", "mode"} {
		t.Run(change, func(t *testing.T) {
			f := newHomeFixture(t)
			ctx := t.Context()
			s := f.ro.cfg.Store.(*store.SQLiteStore)
			recipient, err := s.UpsertUser(ctx, "participant", "participant@example.test")
			require.NoError(t, err)
			_, err = s.CreateGrant(ctx, f.ownerTwo, f.artifactTwo, recipient.ID)
			require.NoError(t, err)
			f.seed(recipient.ID, 1)
			next := f.pair(recipient.ID)
			path := f.install(next)
			command := f.command(next, path, 1)
			s.OnStateChange(func(string, int64) { t.Error("unauthorized action committed") })
			expected := 401
			called := false
			f.ro.cfg.Blob = beforeHomeWrite{f.ro.cfg.Blob, func() {
				called = true
				switch change {
				case "disable":
					require.NoError(t, s.SetUserDisabled(ctx, recipient.ID, true))
				case "revoke":
					require.NoError(t, s.RevokeDevice(ctx, recipient.ID, next.Device.ID))
				case "unshare":
					expected = 404
					require.NoError(t, s.DeleteGrant(ctx, f.ownerTwo, f.artifactTwo, recipient.ID))
				case "mode":
					expected = 409
					require.NoError(t, s.UpdateArtifact(ctx, f.ownerTwo, f.artifactTwo, map[string]any{"share_state_mode": "shared"}))
				}
			}}
			w := f.call(next, "POST", path+"/actions", command)
			require.True(t, called)
			require.Equal(t, expected, w.Code)
			require.NotContains(t, w.Body.String(), "receipt")
			require.NotContains(t, w.Body.String(), "projection")
		})
	}
}
