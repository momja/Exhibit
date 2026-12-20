package store

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Exh-3qkq: a browser resends a conditional edit whose response it lost. When
// the first attempt committed, the repeat finds its own outcome instead of the
// predecessor it names, and that is not a change made elsewhere.
func TestCompareStateAcceptsAnEditAlreadyApplied(t *testing.T) {
	ctx := context.Background()
	f := newSharedFixture(t, ShareStateOwn)
	s, id, viewer := f.s, f.artifactID, ViewerID(alice)
	text := func(v string) *string { return &v }
	compare := func(edit StateEdit) error { return s.CompareStateAsViewer(ctx, viewer, id, edit) }

	set := StateEdit{Key: text("water"), Value: text("4"), Expected: &StateMatch{}, Write: "w1"}
	require.NoError(t, compare(set))
	require.NoError(t, compare(set), "the repeat of a committed set")
	assert.ErrorIs(t, compare(StateEdit{Key: text("water"), Value: text("5"), Expected: &StateMatch{}, Write: "w2"}), ErrStateChanged,
		"a different value over a predecessor that moved is still a conflict")

	require.NoError(t, s.SetStateAsViewer(ctx, viewer, id, "water", "7"))
	require.NoError(t, compare(set), "the repeat of a set that committed and was then overwritten")

	remove := StateEdit{Key: text("water"), Expected: &StateMatch{Value: text("7")}}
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

// Two people who each count 3 to 4 send the same value with the same
// predecessor. Only the first counted; the second must hear that it did not,
// or a count is lost while both believe it saved.
func TestCompareStateRefusesASecondEditWithTheSameValue(t *testing.T) {
	ctx := context.Background()
	f := newSharedFixture(t, ShareStateOwn)
	s, id, viewer := f.s, f.artifactID, ViewerID(alice)
	text := func(v string) *string { return &v }
	compare := func(edit StateEdit) error { return s.CompareStateAsViewer(ctx, viewer, id, edit) }

	require.NoError(t, s.SetStateAsViewer(ctx, viewer, id, "count", "3"))
	first := StateEdit{Key: text("count"), Value: text("4"), Expected: &StateMatch{Value: text("3")}, Write: "phone"}
	second := first
	second.Write = "laptop"
	require.NoError(t, compare(first))
	assert.ErrorIs(t, compare(second), ErrStateChanged)

	unnamed := first
	unnamed.Write = ""
	assert.ErrorIs(t, compare(unnamed), ErrStateChanged, "an edit with no name cannot claim an earlier one")
}
