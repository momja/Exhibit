package store

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Exh-3qkq: a browser resends a conditional write whose response it lost. When
// the first attempt committed, the repeat finds its own result instead of the
// predecessor it names, and that is not a change made elsewhere.
func TestCompareStateAcceptsAWriteAlreadyApplied(t *testing.T) {
	ctx := context.Background()
	f := newSharedFixture(t, ShareStateOwn)
	s, id, viewer := f.s, f.artifactID, ViewerID(alice)
	text := func(v string) *string { return &v }
	compare := func(edit StateEdit) error { return s.CompareStateAsViewer(ctx, viewer, id, edit) }

	set := StateEdit{Key: text("water"), Value: text("4"), Expected: &StateMatch{}}
	require.NoError(t, compare(set))
	require.NoError(t, compare(set), "the repeat of a committed set")
	assert.ErrorIs(t, compare(StateEdit{Key: text("water"), Value: text("5"), Expected: &StateMatch{}}), ErrStateChanged,
		"a different value over a predecessor that moved is still a conflict")

	remove := StateEdit{Key: text("water"), Expected: &StateMatch{Value: text("4")}}
	require.NoError(t, compare(remove))
	require.NoError(t, compare(remove), "the repeat of a committed delete")

	require.NoError(t, s.SetStateAsViewer(ctx, viewer, id, "water", "9"))
	assert.ErrorIs(t, compare(remove), ErrStateChanged, "a delete over a value written elsewhere is still a conflict")

	before, err := s.GetStateAsViewer(ctx, viewer, id)
	require.NoError(t, err)
	clear := StateEdit{Expected: &StateMatch{All: before}}
	require.NoError(t, compare(clear))
	require.NoError(t, compare(clear), "the repeat of a committed clear")
	after, err := s.GetStateAsViewer(ctx, viewer, id)
	require.NoError(t, err)
	assert.Empty(t, after)

	require.NoError(t, s.SetStateAsViewer(ctx, viewer, id, "water", "1"))
	assert.ErrorIs(t, compare(clear), ErrStateChanged, "a clear over rows written elsewhere is still a conflict")
}
