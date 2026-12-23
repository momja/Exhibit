package store

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Exh-3qkq: a browser resends a conditional edit whose response it lost, under
// the name it gave the edit. If the first attempt committed, the repeat is told
// it saved, and changes nothing.
func TestCompareStateAcceptsAnEditAlreadyApplied(t *testing.T) {
	ctx := context.Background()
	f := newSharedFixture(t, ShareStateOwn)
	s, id, viewer := f.s, f.artifactID, ViewerID(alice)
	text := func(v string) *string { return &v }
	compare := func(edit StateEdit) error { return s.CompareStateAsViewer(ctx, viewer, id, edit) }
	saved := func() map[string]string {
		state, err := s.GetStateAsViewer(ctx, viewer, id)
		require.NoError(t, err)
		return state
	}

	set := StateEdit{Key: text("water"), Value: text("4"), Expected: &StateMatch{}, Write: "set-1"}
	require.NoError(t, compare(set))
	require.NoError(t, compare(set), "the repeat of a committed set")
	assert.ErrorIs(t, compare(StateEdit{Key: text("water"), Value: text("5"), Expected: &StateMatch{}, Write: "set-2"}), ErrStateChanged,
		"a different value over a predecessor that moved is still a conflict")

	require.NoError(t, s.SetStateAsViewer(ctx, viewer, id, "water", "7"))
	require.NoError(t, compare(set), "the repeat of a set that committed and was then overwritten")
	assert.Equal(t, "7", saved()["water"], "and it does not undo the change made since")

	remove := StateEdit{Key: text("water"), Expected: &StateMatch{Value: text("7")}, Write: "remove-1"}
	require.NoError(t, compare(remove))
	require.NoError(t, compare(remove), "the repeat of a committed delete")

	clear := StateEdit{Expected: &StateMatch{All: saved()}, Write: "clear-1"}
	require.NoError(t, compare(clear))
	require.NoError(t, s.SetStateAsViewer(ctx, viewer, id, "water", "1"))
	require.NoError(t, compare(clear), "the repeat of a committed clear")
	assert.Equal(t, map[string]string{"water": "1"}, saved(), "and it does not clear what was saved since")
}

// A resend must not apply an edit a second time when a change made since
// happens to put its predecessor back.
func TestCompareStateNeverAppliesAnEditTwice(t *testing.T) {
	ctx := context.Background()
	f := newSharedFixture(t, ShareStateOwn)
	s, id, viewer := f.s, f.artifactID, ViewerID(alice)
	text := func(v string) *string { return &v }
	compare := func(edit StateEdit) error { return s.CompareStateAsViewer(ctx, viewer, id, edit) }
	saved := func() map[string]string {
		state, err := s.GetStateAsViewer(ctx, viewer, id)
		require.NoError(t, err)
		return state
	}

	// A phone adds a key, loses the answer, and meanwhile a laptop deletes it.
	add := StateEdit{Key: text("note"), Value: text("milk"), Expected: &StateMatch{}, Write: "phone-add"}
	require.NoError(t, compare(add))
	require.NoError(t, s.DeleteStateAsViewer(ctx, viewer, id, "note"))
	require.NoError(t, compare(add))
	assert.NotContains(t, saved(), "note", "the laptop's deletion stands")

	// A phone deletes a key, loses the answer, and meanwhile it is saved again.
	require.NoError(t, s.SetStateAsViewer(ctx, viewer, id, "note", "eggs"))
	remove := StateEdit{Key: text("note"), Expected: &StateMatch{Value: text("eggs")}, Write: "phone-remove"}
	require.NoError(t, compare(remove))
	require.NoError(t, s.SetStateAsViewer(ctx, viewer, id, "note", "eggs"))
	require.NoError(t, compare(remove))
	assert.Equal(t, "eggs", saved()["note"], "the value saved since stands")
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

// Receipts are kept a week, so a person's stay few.
func TestCompareStateForgetsOldReceipts(t *testing.T) {
	ctx := context.Background()
	f := newSharedFixture(t, ShareStateOwn)
	s, id, viewer := f.s, f.artifactID, ViewerID(alice)
	text := func(v string) *string { return &v }
	compare := func(edit StateEdit) error { return s.CompareStateAsViewer(ctx, viewer, id, edit) }
	receipts := func() int {
		var n int
		require.NoError(t, s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM artifact_state_writes WHERE artifact_id=?`, id).Scan(&n))
		return n
	}

	require.NoError(t, compare(StateEdit{Key: text("a"), Value: text("1"), Expected: &StateMatch{}, Write: "old"}))
	require.NoError(t, compare(StateEdit{Key: text("c"), Value: text("1"), Expected: &StateMatch{}, Write: "recent"}))
	_, err := s.db.ExecContext(ctx, `UPDATE artifact_state_writes SET saved_at = datetime('now', '-169 hours') WHERE write_id='old'`)
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `UPDATE artifact_state_writes SET saved_at = datetime('now', '-6 days') WHERE write_id='recent'`)
	require.NoError(t, err)
	// Not yet pruned, an expired receipt is still not an earlier commit: the
	// resend is checked against its predecessor like any other edit.
	assert.ErrorIs(t, compare(StateEdit{Key: text("a"), Value: text("2"), Expected: &StateMatch{}, Write: "old"}), ErrStateChanged)
	require.NoError(t, compare(StateEdit{Key: text("a"), Value: text("2"), Expected: &StateMatch{Value: text("1")}, Write: "old"}),
		"and recorded afresh once it saves")
	require.NoError(t, compare(StateEdit{Key: text("b"), Value: text("1"), Expected: &StateMatch{}, Write: "new"}))
	assert.Equal(t, 3, receipts(), "the receipt from six days ago is kept")
}

// A receipt belongs to the person who saved, not to the rows they saved to:
// everyone on a shared board writes its owner's rows, and changing the sharing
// mode moves a recipient to other rows between two sends of one edit.
func TestCompareStateReceiptsBelongToTheSaver(t *testing.T) {
	ctx := context.Background()
	f := newSharedFixture(t, ShareStateShared)
	s, id := f.s, f.artifactID
	text := func(v string) *string { return &v }
	edit := func(value string) StateEdit {
		return StateEdit{Key: text("count"), Value: text(value), Expected: &StateMatch{}, Write: "1"}
	}

	require.NoError(t, s.CompareStateAsViewer(ctx, ViewerID(bob), id, edit("4")))
	assert.ErrorIs(t, s.CompareStateAsViewer(ctx, ViewerID(alice), id, edit("5")), ErrStateChanged,
		"another person's edit of the same name is not this one")

	require.NoError(t, s.UpdateArtifact(ctx, alice, id, map[string]any{"share_state_mode": ShareStateOwn}))
	require.NoError(t, s.CompareStateAsViewer(ctx, ViewerID(bob), id, edit("4")), "a resend after the mode changed")
	his, err := s.GetStateAsViewer(ctx, ViewerID(bob), id)
	require.NoError(t, err)
	assert.Empty(t, his, "the edit already saved to the board, so it is not applied to his own rows")
}
