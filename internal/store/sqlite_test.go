package store

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Migrating an empty database costs far more than most tests here do, so the
// suite migrates once and each test opens a copy. storetest does the same for
// other packages; this one cannot import it without a cycle.
var emptyDatabase = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "test-schema-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "empty.db")
	s, err := OpenSQLite(path)
	if err != nil {
		return nil, err
	}
	if err := s.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

func newTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	schema, err := emptyDatabase()
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "test.db")
	require.NoError(t, os.WriteFile(path, schema, 0o600))
	s, err := OpenSQLite(path)
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	return s
}

func TestPutGetArtifact(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	a := &Artifact{
		ID:               "test-id-1",
		OwnerID:          1,
		Title:            "Test Artifact",
		SourceBlobID:     "blob-1",
		Tier:             Tier1,
		NetworkAllowlist: []string{"https://cdn.example.com"},
	}

	err := s.PutArtifact(ctx, a)
	require.NoError(t, err)

	got, err := s.GetArtifact(ctx, 1, "test-id-1")
	require.NoError(t, err)
	require.NotNil(t, got)

	assert.Equal(t, a.ID, got.ID)
	assert.Equal(t, a.Title, got.Title)
	assert.Equal(t, a.NetworkAllowlist, got.NetworkAllowlist)
}

func TestListArtifacts(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	for i, title := range []string{"foo chart", "bar graph", "foo table"} {
		err := s.PutArtifact(ctx, &Artifact{
			ID:           fmt.Sprintf("id-%d", i),
			OwnerID:      1,
			Title:        title,
			SourceBlobID: fmt.Sprintf("blob-%d", i),
			Tier:         Tier1,
		})
		require.NoError(t, err)
	}

	all, err := s.ListArtifacts(ctx, ListOptions{OwnerID: 1})
	require.NoError(t, err)
	assert.Len(t, all, 3)
}

// TestFTSMatchExpression covers av-hic3 at the unit level: every token is
// emitted as a quoted literal phrase with the prefix `*` preserved.
func TestFTSMatchExpression(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"single word", "chart", `"chart"*`},
		{"multi word", "bar chart", `"bar"* "chart"*`},
		{"extra whitespace", "  bar \t chart ", `"bar"* "chart"*`},
		{"empty", "", ""},
		{"whitespace only", "   ", ""},
		{"punctuation only", "<> - ^", ""},
		{"metacharacters kept literal", "<script>", `"<script>"*`},
		{"inner quote doubled", `say"hi`, `"say""hi"*`},
		{"bare quote dropped", `"`, ""},
		{"colon and hyphen", "a:b -c", `"a:b"* "-c"*`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ftsMatchExpression(tc.in))
		})
	}
}

// TestSearchQuerySyntaxCharacters is the regression for av-hic3: a query
// carrying FTS5 metacharacters used to reach MATCH raw and fail with
// "fts5: syntax error". It must now search literally and simply return
// whatever matches — often nothing.
func TestSearchQuerySyntaxCharacters(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.PutArtifact(ctx, &Artifact{
		ID: "s1", OwnerID: 1, Title: "Bar Chart Builder", SourceBlobID: "b1", Tier: Tier1,
		SourceText: "renders a chart from pasted numbers",
	}))
	require.NoError(t, s.PutArtifact(ctx, &Artifact{
		ID: "s2", OwnerID: 1, Title: "Note Pad", SourceBlobID: "b2", Tier: Tier1,
		SourceText: "scratch notes",
	}))

	// Each of these used to 500. None need to match anything; they must not error.
	for _, q := range []string{
		"<script>", `"`, `say"hi`, "(", ")", "a:b", "-foo", "^bar", "NEAR(", "*", "**",
		`" OR 1=1 --`, "chart OR", "<>", "   ", "😀",
	} {
		_, err := s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: q})
		require.NoErrorf(t, err, "query %q", q)
	}

	// A word wrapped in syntax characters still finds the artifact, because the
	// tokenizer drops the punctuation inside the quoted phrase.
	found, err := s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "<chart>"})
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, "s1", found[0].ID)

	// Prefix search still works, for one token and for several.
	found, err = s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "cha"})
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, "s1", found[0].ID)

	found, err = s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "bar cha"})
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, "s1", found[0].ID)

	// Multi-token search is still a conjunction: an unmatched token excludes.
	found, err = s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "bar notepad"})
	require.NoError(t, err)
	assert.Len(t, found, 0)

	// A query of pure punctuation is no filter at all, not an error.
	found, err = s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "<>"})
	require.NoError(t, err)
	assert.Len(t, found, 2)
}

// TestSearchIndexesSourceAndTags exercises av-b6o9: the FTS index must match
// on artifact source text and tag names, not just title. (Callers pass
// ExtractSearchText output as SourceText, so these fixtures are the visible
// text of a body, not raw HTML.)
func TestSearchIndexesSourceAndTags(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.PutArtifact(ctx, &Artifact{
		ID: "a1", OwnerID: 1, Title: "Untitled Tool", SourceBlobID: "b1", Tier: Tier1,
		SourceText: "uniquefunctionname dashboard",
	}))
	require.NoError(t, s.PutArtifact(ctx, &Artifact{
		ID: "a2", OwnerID: 1, Title: "Other Tool", SourceBlobID: "b2", Tier: Tier1,
		SourceText: "no matching terms here",
	}))

	// Matches on source text a title search would never find.
	found, err := s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "uniquefunctionname"})
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, "a1", found[0].ID)

	tag := &Tag{ID: "tag1", OwnerID: 1, Name: "gadget"}
	require.NoError(t, s.CreateTag(ctx, tag))
	require.NoError(t, s.AddArtifactTag(ctx, 1, "a2", "tag1"))

	// Matches on tag name.
	found, err = s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "gadget"})
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, "a2", found[0].ID)

	// Renaming the tag updates the index: old name stops matching, new name does.
	_, err = s.UpdateTag(ctx, 1, "tag1", strPtr("widget"), nil)
	require.NoError(t, err)

	found, err = s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "gadget"})
	require.NoError(t, err)
	assert.Len(t, found, 0)

	found, err = s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "widget"})
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, "a2", found[0].ID)

	// Removing the tag stops it from matching.
	require.NoError(t, s.RemoveArtifactTag(ctx, 1, "a2", "tag1"))
	found, err = s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "widget"})
	require.NoError(t, err)
	assert.Len(t, found, 0)
}

// TestBackfillSourceText covers artifacts written before migration 010 added
// source_text (simulated here by inserting with an empty SourceText, then
// backfilling from a fake blob store) — legacy bodies must become searchable
// without a re-edit. The backfill runs bodies through ExtractSearchText, so
// only visible text becomes searchable, not markup or script.
func TestBackfillSourceText(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.PutArtifact(ctx, &Artifact{
		ID: "legacy-1", OwnerID: 1, Title: "Legacy Tool", SourceBlobID: "blob-legacy", Tier: Tier1,
	}))

	// Not yet backfilled: no match on body content.
	found, err := s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "legacyuniqueterm"})
	require.NoError(t, err)
	assert.Len(t, found, 0)

	blobs := fakeBlobGetter{
		"blob-legacy": "<p>body containing legacyuniqueterm</p><script>const legacyscripttoken = 1</script>",
	}
	require.NoError(t, s.BackfillSourceText(ctx, blobs))

	// Visible text from the blob is now searchable.
	found, err = s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "legacyuniqueterm"})
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, "legacy-1", found[0].ID)

	// Script content from the blob is not.
	found, err = s.ListArtifacts(ctx, ListOptions{OwnerID: 1, Query: "legacyscripttoken"})
	require.NoError(t, err)
	assert.Len(t, found, 0)

	// Idempotent: calling again is a no-op (already-filled rows are excluded).
	require.NoError(t, s.BackfillSourceText(ctx, blobs))
}

type fakeBlobGetter map[string]string

func (f fakeBlobGetter) Get(_ context.Context, id string) (io.ReadCloser, error) {
	body, ok := f[id]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(strings.NewReader(body)), nil
}

func TestState(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	err := s.PutArtifact(ctx, &Artifact{
		ID: "state-test", OwnerID: 1, Title: "T", SourceBlobID: "b", Tier: Tier1,
	})
	require.NoError(t, err)

	state, err := s.GetState(ctx, 1, "state-test", 1)
	require.NoError(t, err)
	assert.Empty(t, state)

	err = s.SetState(ctx, 1, "state-test", 1, "key1", "value1")
	require.NoError(t, err)

	state, err = s.GetState(ctx, 1, "state-test", 1)
	require.NoError(t, err)
	assert.Equal(t, "value1", state["key1"])

	// Upsert
	err = s.SetState(ctx, 1, "state-test", 1, "key1", "updated")
	require.NoError(t, err)
	state, _ = s.GetState(ctx, 1, "state-test", 1)
	assert.Equal(t, "updated", state["key1"])
}

// DeleteState removes the row outright — the key reads back absent, not as the
// empty string the shim's removeItem currently leaves behind (av-ms3r).
func TestDeleteState(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.PutArtifact(ctx, &Artifact{
		ID: "del-state", OwnerID: 1, Title: "T", SourceBlobID: "b", Tier: Tier1,
	}))
	require.NoError(t, s.SetState(ctx, 1, "del-state", 1, "keep", "1"))
	require.NoError(t, s.SetState(ctx, 1, "del-state", 1, "drop", "2"))

	require.NoError(t, s.DeleteState(ctx, 1, "del-state", 1, "drop"))

	state, err := s.GetState(ctx, 1, "del-state", 1)
	require.NoError(t, err)
	_, present := state["drop"]
	assert.False(t, present, "deleted key must be absent, not blank")
	assert.Equal(t, "1", state["keep"])

	// Idempotent: "this key must not exist" is already true the second time,
	// which is what lets the shim's removeItem call it unconditionally.
	require.NoError(t, s.DeleteState(ctx, 1, "del-state", 1, "drop"))
	require.NoError(t, s.DeleteState(ctx, 1, "del-state", 1, "never-existed"))
}

// ClearState drops every row for one artifact and only that artifact.
func TestClearState(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	for _, id := range []string{"clear-a", "clear-b"} {
		require.NoError(t, s.PutArtifact(ctx, &Artifact{
			ID: id, OwnerID: 1, Title: "T", SourceBlobID: "b", Tier: Tier1,
		}))
		require.NoError(t, s.SetState(ctx, 1, id, 1, "k1", "v1"))
		require.NoError(t, s.SetState(ctx, 1, id, 1, "k2", "v2"))
	}

	require.NoError(t, s.ClearState(ctx, 1, "clear-a", 1))

	state, err := s.GetState(ctx, 1, "clear-a", 1)
	require.NoError(t, err)
	assert.Empty(t, state)

	other, err := s.GetState(ctx, 1, "clear-b", 1)
	require.NoError(t, err)
	assert.Len(t, other, 2, "clearing one artifact must not touch another's state")

	// The artifact itself survives its state being erased.
	a, err := s.GetArtifact(ctx, 1, "clear-a")
	require.NoError(t, err)
	require.NotNil(t, a)

	// Idempotent on an artifact that has no state at all.
	require.NoError(t, s.ClearState(ctx, 1, "clear-a", 1))
}

func TestCollectionsAndTags(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	err := s.PutArtifact(ctx, &Artifact{
		ID: "a1", OwnerID: 1, Title: "Artifact 1", SourceBlobID: "b1", Tier: Tier1,
	})
	require.NoError(t, err)

	col := &Collection{ID: "col1", OwnerID: 1, Name: "My Collection"}
	err = s.CreateCollection(ctx, col)
	require.NoError(t, err)

	err = s.AddArtifactToCollection(ctx, 1, "a1", "col1")
	require.NoError(t, err)

	tag := &Tag{ID: "tag1", OwnerID: 1, Name: "charts"}
	err = s.CreateTag(ctx, tag)
	require.NoError(t, err)

	err = s.AddArtifactTag(ctx, 1, "a1", "tag1")
	require.NoError(t, err)

	cols, err := s.ListCollections(ctx, 1)
	require.NoError(t, err)
	assert.Len(t, cols, 1)

	tags, err := s.ListTags(ctx, 1)
	require.NoError(t, err)
	assert.Len(t, tags, 1)
}

func TestCreateTagColor(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// Explicit color is persisted verbatim.
	err := s.CreateTag(ctx, &Tag{ID: "tag-red", OwnerID: 1, Name: "urgent", Color: "#FF0000"})
	require.NoError(t, err)

	// Omitted color falls back to the default.
	defaulted := &Tag{ID: "tag-default", OwnerID: 1, Name: "misc"}
	err = s.CreateTag(ctx, defaulted)
	require.NoError(t, err)
	assert.Equal(t, DefaultTagColor, defaulted.Color, "CreateTag should backfill the default color on the passed tag")

	tags, err := s.ListTags(ctx, 1)
	require.NoError(t, err)
	require.Len(t, tags, 2)

	colors := map[string]string{}
	for _, tag := range tags {
		colors[tag.ID] = tag.Color
	}
	assert.Equal(t, "#FF0000", colors["tag-red"])
	assert.Equal(t, DefaultTagColor, colors["tag-default"])
}

func strPtr(s string) *string { return &s }

func TestCreateTagDuplicateName(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.CreateTag(ctx, &Tag{ID: "t1", OwnerID: 1, Name: "charts"}))

	err := s.CreateTag(ctx, &Tag{ID: "t2", OwnerID: 1, Name: "charts"})
	assert.ErrorIs(t, err, ErrDuplicateName)

	// Same name under a different owner is fine.
	require.NoError(t, s.CreateTag(ctx, &Tag{ID: "t3", OwnerID: 2, Name: "charts"}))

	tags, err := s.ListTags(ctx, 1)
	require.NoError(t, err)
	assert.Len(t, tags, 1, "duplicate must not create a second row")
}

func TestUpdateTag(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.CreateTag(ctx, &Tag{ID: "t1", OwnerID: 1, Name: "charts", Color: "#FF0000"}))
	require.NoError(t, s.CreateTag(ctx, &Tag{ID: "t2", OwnerID: 1, Name: "maps"}))

	// Rename + recolor together.
	got, err := s.UpdateTag(ctx, 1, "t1", strPtr("graphs"), strPtr("#00FF00"))
	require.NoError(t, err)
	assert.Equal(t, "graphs", got.Name)
	assert.Equal(t, "#00FF00", got.Color)

	// Partial update: only color; name untouched.
	got, err = s.UpdateTag(ctx, 1, "t1", nil, strPtr("#0000FF"))
	require.NoError(t, err)
	assert.Equal(t, "graphs", got.Name)
	assert.Equal(t, "#0000FF", got.Color)

	// Renaming onto an existing name collides.
	_, err = s.UpdateTag(ctx, 1, "t1", strPtr("maps"), nil)
	assert.ErrorIs(t, err, ErrDuplicateName)

	// Renaming to its own current name is a no-op, not a collision.
	_, err = s.UpdateTag(ctx, 1, "t1", strPtr("graphs"), nil)
	assert.NoError(t, err)

	// Unknown id and foreign owner both read as not found.
	_, err = s.UpdateTag(ctx, 1, "missing", strPtr("x"), nil)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = s.UpdateTag(ctx, 2, "t1", strPtr("x"), nil)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestDeleteTagCascades(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "a1", OwnerID: 1, Title: "A", SourceBlobID: "b1", Tier: Tier1}))
	require.NoError(t, s.CreateTag(ctx, &Tag{ID: "t1", OwnerID: 1, Name: "charts"}))
	require.NoError(t, s.AddArtifactTag(ctx, 1, "a1", "t1"))

	// Foreign owner cannot delete it.
	assert.ErrorIs(t, s.DeleteTag(ctx, 2, "t1"), ErrNotFound)

	require.NoError(t, s.DeleteTag(ctx, 1, "t1"))

	tags, err := s.ListTags(ctx, 1)
	require.NoError(t, err)
	assert.Empty(t, tags)

	// The artifact association is gone too.
	a, err := s.GetArtifact(ctx, 1, "a1")
	require.NoError(t, err)
	assert.Empty(t, a.Tags)

	assert.ErrorIs(t, s.DeleteTag(ctx, 1, "t1"), ErrNotFound)
}

func TestArtifactTagValidation(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "a1", OwnerID: 1, Title: "A", SourceBlobID: "b1", Tier: Tier1}))
	require.NoError(t, s.CreateTag(ctx, &Tag{ID: "t1", OwnerID: 1, Name: "charts"}))
	require.NoError(t, s.CreateTag(ctx, &Tag{ID: "t-other", OwnerID: 2, Name: "foreign"}))

	// Attach: nonexistent artifact, nonexistent tag, or another owner's tag all fail.
	assert.ErrorIs(t, s.AddArtifactTag(ctx, 1, "missing", "t1"), ErrNotFound)
	assert.ErrorIs(t, s.AddArtifactTag(ctx, 1, "a1", "missing"), ErrNotFound)
	assert.ErrorIs(t, s.AddArtifactTag(ctx, 1, "a1", "t-other"), ErrNotFound)

	// Detach before any attach: no pairing.
	assert.ErrorIs(t, s.RemoveArtifactTag(ctx, 1, "a1", "t1"), ErrNotFound)

	require.NoError(t, s.AddArtifactTag(ctx, 1, "a1", "t1"))
	// Attaching again is idempotent.
	require.NoError(t, s.AddArtifactTag(ctx, 1, "a1", "t1"))

	// Foreign owner cannot detach.
	assert.ErrorIs(t, s.RemoveArtifactTag(ctx, 2, "a1", "t1"), ErrNotFound)

	require.NoError(t, s.RemoveArtifactTag(ctx, 1, "a1", "t1"))
	assert.ErrorIs(t, s.RemoveArtifactTag(ctx, 1, "a1", "t1"), ErrNotFound)
}

func TestArtifactTagsHydrated(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	for _, id := range []string{"a1", "a2", "a3"} {
		require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: id, OwnerID: 1, Title: id, SourceBlobID: "b-" + id, Tier: Tier1}))
	}
	require.NoError(t, s.CreateTag(ctx, &Tag{ID: "t1", OwnerID: 1, Name: "charts", Color: "#FF0000"}))
	require.NoError(t, s.CreateTag(ctx, &Tag{ID: "t2", OwnerID: 1, Name: "maps", Color: "#00FF00"}))
	require.NoError(t, s.AddArtifactTag(ctx, 1, "a1", "t1"))
	require.NoError(t, s.AddArtifactTag(ctx, 1, "a1", "t2"))
	require.NoError(t, s.AddArtifactTag(ctx, 1, "a2", "t2"))

	arts, err := s.ListArtifacts(ctx, ListOptions{OwnerID: 1})
	require.NoError(t, err)
	require.Len(t, arts, 3)

	tagNames := map[string][]string{}
	for _, a := range arts {
		require.NotNil(t, a.Tags, "Tags must be hydrated, not nil")
		names := []string{}
		for _, tag := range a.Tags {
			assert.NotEmpty(t, tag.ID)
			assert.NotEmpty(t, tag.Color)
			names = append(names, tag.Name)
		}
		tagNames[a.ID] = names
	}
	assert.Equal(t, []string{"charts", "maps"}, tagNames["a1"])
	assert.Equal(t, []string{"maps"}, tagNames["a2"])
	assert.Empty(t, tagNames["a3"])

	// GetArtifact hydrates too.
	a, err := s.GetArtifact(ctx, 1, "a1")
	require.NoError(t, err)
	require.Len(t, a.Tags, 2)
	assert.Equal(t, "charts", a.Tags[0].Name)
	assert.Equal(t, "#FF0000", a.Tags[0].Color)
}

// TestMigration004DedupesTags applies migrations only up to 003, seeds
// duplicate tag names (legal before the unique index), then applies 004 and
// verifies duplicates are folded into the first-created tag with attachments
// re-pointed.
func TestMigration004DedupesTags(t *testing.T) {
	f, err := os.CreateTemp("", "test-mig-*.db")
	require.NoError(t, err)
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	db, err := sql.Open("sqlite", f.Name())
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;`)
	require.NoError(t, err)

	goose.SetBaseFS(migrationsFS)
	require.NoError(t, goose.SetDialect("sqlite3"))
	require.NoError(t, goose.UpTo(db, "migrations", 3))

	mustExec := func(q string) {
		_, err := db.Exec(q)
		require.NoError(t, err)
	}
	mustExec(`INSERT INTO artifacts (id, source_blob_id) VALUES ('a1','b1'), ('a2','b2')`)
	mustExec(`INSERT INTO tags (id, owner_id, name) VALUES ('t1',1,'charts'), ('t2',1,'charts'), ('t3',2,'charts')`)
	mustExec(`INSERT INTO artifact_tags (artifact_id, tag_id) VALUES ('a1','t1'), ('a1','t2'), ('a2','t2')`)

	require.NoError(t, goose.UpTo(db, "migrations", 4))

	// Owner 1 keeps a single 'charts' (t1); owner 2's identically named tag survives.
	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM tags`).Scan(&n))
	assert.Equal(t, 2, n)
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM tags WHERE id='t1'`).Scan(&n))
	assert.Equal(t, 1, n)

	// Both artifacts now point at the surviving tag, with no leftovers.
	rows, err := db.Query(`SELECT artifact_id, tag_id FROM artifact_tags ORDER BY artifact_id`)
	require.NoError(t, err)
	defer rows.Close()
	pairs := map[string]string{}
	for rows.Next() {
		var art, tag string
		require.NoError(t, rows.Scan(&art, &tag))
		pairs[art] = tag
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]string{"a1": "t1", "a2": "t1"}, pairs)

	// The unique index is enforced from here on.
	_, err = db.Exec(`INSERT INTO tags (id, owner_id, name) VALUES ('t4',1,'charts')`)
	assert.True(t, isUniqueViolation(err))
}

// downloads_approved is the download bridge's first-use approval flag
// (av-ryby): it must default to false, round-trip through Put/Get, and flip
// via UpdateArtifact — that persistence is what makes the approval survive
// reloads and devices.
func TestDownloadsApproved(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "dl-1", OwnerID: 1, SourceBlobID: "b1"}))
	got, err := s.GetArtifact(ctx, 1, "dl-1")
	require.NoError(t, err)
	assert.False(t, got.DownloadsApproved, "new artifacts must not be pre-approved for downloads")

	require.NoError(t, s.UpdateArtifact(ctx, 1, "dl-1", map[string]any{"downloads_approved": true}))
	got, err = s.GetArtifact(ctx, 1, "dl-1")
	require.NoError(t, err)
	assert.True(t, got.DownloadsApproved)

	// Revoke.
	require.NoError(t, s.UpdateArtifact(ctx, 1, "dl-1", map[string]any{"downloads_approved": false}))
	got, err = s.GetArtifact(ctx, 1, "dl-1")
	require.NoError(t, err)
	assert.False(t, got.DownloadsApproved)

	// A non-bool would be stored as an unscannable value and brick reads of
	// the artifact, so the store rejects it outright.
	err = s.UpdateArtifact(ctx, 1, "dl-1", map[string]any{"downloads_approved": "yes"})
	assert.Error(t, err)
}

// clipboard_approved is the sibling capability-bridge approval (av-hll6): same
// default-false, round-trip, flip, and non-bool rejection as downloads_approved,
// and the two are independent columns.
func TestClipboardApproved(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "cl-1", OwnerID: 1, SourceBlobID: "b1"}))
	got, err := s.GetArtifact(ctx, 1, "cl-1")
	require.NoError(t, err)
	assert.False(t, got.ClipboardApproved, "new artifacts must not be pre-approved for clipboard")

	require.NoError(t, s.UpdateArtifact(ctx, 1, "cl-1", map[string]any{"clipboard_approved": true}))
	got, err = s.GetArtifact(ctx, 1, "cl-1")
	require.NoError(t, err)
	assert.True(t, got.ClipboardApproved)
	assert.False(t, got.DownloadsApproved, "clipboard approval must not leak into downloads")

	require.NoError(t, s.UpdateArtifact(ctx, 1, "cl-1", map[string]any{"clipboard_approved": false}))
	got, err = s.GetArtifact(ctx, 1, "cl-1")
	require.NoError(t, err)
	assert.False(t, got.ClipboardApproved)

	err = s.UpdateArtifact(ctx, 1, "cl-1", map[string]any{"clipboard_approved": "yes"})
	assert.Error(t, err)
}

// links_approved is the link navigation bridge's first-use approval (av-r0dk):
// the third capability-bridge sibling, same default-false, round-trip, flip,
// and non-bool rejection as downloads/clipboard, independent of both.
func TestLinksApproved(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "lk-1", OwnerID: 1, SourceBlobID: "b1"}))
	got, err := s.GetArtifact(ctx, 1, "lk-1")
	require.NoError(t, err)
	assert.False(t, got.LinksApproved, "new artifacts must not be pre-approved for external links")

	require.NoError(t, s.UpdateArtifact(ctx, 1, "lk-1", map[string]any{"links_approved": true}))
	got, err = s.GetArtifact(ctx, 1, "lk-1")
	require.NoError(t, err)
	assert.True(t, got.LinksApproved)
	assert.False(t, got.DownloadsApproved, "links approval must not leak into downloads")
	assert.False(t, got.ClipboardApproved, "links approval must not leak into clipboard")

	require.NoError(t, s.UpdateArtifact(ctx, 1, "lk-1", map[string]any{"links_approved": false}))
	got, err = s.GetArtifact(ctx, 1, "lk-1")
	require.NoError(t, err)
	assert.False(t, got.LinksApproved)

	err = s.UpdateArtifact(ctx, 1, "lk-1", map[string]any{"links_approved": "yes"})
	assert.Error(t, err)
}

// camera_approved / microphone_approved are the media bridge's first-use
// approvals (av-mv3k): two independent grants — a tool approved for a
// microphone was never approved for a camera — with the same default-false,
// round-trip, flip, and non-bool rejection as their three siblings.
func TestMediaApprovals(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "md-1", OwnerID: 1, SourceBlobID: "b1"}))
	got, err := s.GetArtifact(ctx, 1, "md-1")
	require.NoError(t, err)
	assert.False(t, got.CameraApproved, "new artifacts must not be pre-approved for the camera")
	assert.False(t, got.MicrophoneApproved, "new artifacts must not be pre-approved for the microphone")

	require.NoError(t, s.UpdateArtifact(ctx, 1, "md-1", map[string]any{"camera_approved": true}))
	got, err = s.GetArtifact(ctx, 1, "md-1")
	require.NoError(t, err)
	assert.True(t, got.CameraApproved)
	assert.False(t, got.MicrophoneApproved, "a camera grant must not carry the microphone with it")
	assert.False(t, got.DownloadsApproved, "media approval must not leak into downloads")
	assert.False(t, got.ClipboardApproved, "media approval must not leak into clipboard")
	assert.False(t, got.LinksApproved, "media approval must not leak into links")

	require.NoError(t, s.UpdateArtifact(ctx, 1, "md-1", map[string]any{"microphone_approved": true}))
	require.NoError(t, s.UpdateArtifact(ctx, 1, "md-1", map[string]any{"camera_approved": false}))
	got, err = s.GetArtifact(ctx, 1, "md-1")
	require.NoError(t, err)
	assert.False(t, got.CameraApproved)
	assert.True(t, got.MicrophoneApproved, "revoking the camera must leave the microphone alone")

	for _, field := range []string{"camera_approved", "microphone_approved"} {
		err = s.UpdateArtifact(ctx, 1, "md-1", map[string]any{field: "yes"})
		assert.Error(t, err, "%s must reject a non-bool", field)
	}
}

// geolocation_approved (av-f446) is a seventh grant, independent of the other
// six: approving location approves no capture device, and approving a device
// approves no location. Same default-false, round-trip, flip, and non-bool
// rejection as its siblings.
func TestGeolocationApproval(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "geo-1", OwnerID: 1, SourceBlobID: "b1"}))
	got, err := s.GetArtifact(ctx, 1, "geo-1")
	require.NoError(t, err)
	assert.False(t, got.GeolocationApproved, "new artifacts must not be pre-approved for location")

	require.NoError(t, s.UpdateArtifact(ctx, 1, "geo-1", map[string]any{"geolocation_approved": true}))
	got, err = s.GetArtifact(ctx, 1, "geo-1")
	require.NoError(t, err)
	assert.True(t, got.GeolocationApproved)
	assert.False(t, got.CameraApproved, "a location grant must not carry the camera with it")
	assert.False(t, got.MicrophoneApproved, "a location grant must not carry the microphone with it")
	assert.False(t, got.DownloadsApproved)
	assert.False(t, got.ClipboardApproved)
	assert.False(t, got.LinksApproved)

	// And the other way round: devices approved, location revoked.
	require.NoError(t, s.UpdateArtifact(ctx, 1, "geo-1", map[string]any{
		"camera_approved": true, "microphone_approved": true, "geolocation_approved": false,
	}))
	got, err = s.GetArtifact(ctx, 1, "geo-1")
	require.NoError(t, err)
	assert.False(t, got.GeolocationApproved, "a device grant must not carry location with it")
	assert.True(t, got.CameraApproved)
	assert.True(t, got.MicrophoneApproved)

	err = s.UpdateArtifact(ctx, 1, "geo-1", map[string]any{"geolocation_approved": "yes"})
	assert.Error(t, err, "geolocation_approved must reject a non-bool")
}

// Every capability-approval column named for the API's strict-bool check must
// also be one the store accepts and refuses a non-bool for. The two lists live
// in one place precisely so a new capability cannot reach the handler's
// validation and miss the store's — this pins that they stay one list.
func TestApprovalColumnsAreUpdatableAndBoolChecked(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "ac-1", OwnerID: 1, SourceBlobID: "b1"}))

	for _, col := range ApprovalColumns {
		assert.True(t, updatableArtifactColumns[col], "%s must be writable by a PATCH body", col)
		require.NoError(t, s.UpdateArtifact(ctx, 1, "ac-1", map[string]any{col: true}), col)
		assert.Error(t, s.UpdateArtifact(ctx, 1, "ac-1", map[string]any{col: "yes"}),
			"%s must reject a non-bool", col)
	}
}

// TestMigration008RepairsRenumberCollision guards against the version-5 reuse
// introduced when 005_agent.sql was renumbered to 007 (commit 1162b17) and
// version 5 was reassigned to 005_downloads_approved.sql. goose records
// applied migrations by version number, so any database that had already
// applied version 5 — as the agent migration — now sees version 5 as "already
// applied" and silently skips 005_downloads_approved.sql. The downloads_approved
// column is never added while clipboard_approved (006) is, and the runtime
// blows up with "no such column: a.downloads_approved".
//
// This test stages exactly that history — migrations 001-004 applied, then a
// goose_db_version row claiming version 5 is already applied (but no
// downloads_approved column, as when v5 was the agent migration) — and asserts
// that store.OpenSQLite converges the schema via the guarded v8 repair:
// both capability columns end up present and a query selecting the column
// succeeds. It also covers the fresh/under-migrated paths by construction,
// since OpenSQLite runs the same goose.Up for everyone.
func TestMigration008RepairsRenumberCollision(t *testing.T) {
	f, err := os.CreateTemp("", "test-mig-collision-*.db")
	require.NoError(t, err)
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	db, err := sql.Open("sqlite", f.Name())
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;`)
	require.NoError(t, err)

	// Apply only 001-004, then forge the collision: record version 5 as already
	// applied WITHOUT adding downloads_approved. This is the on-disk state of a
	// database that ran the agent-PoC-era 005_agent.sql and then upgrades.
	goose.SetBaseFS(migrationsFS)
	require.NoError(t, goose.SetDialect("sqlite3"))
	require.NoError(t, goose.UpTo(db, "migrations", 4))
	_, err = db.Exec(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (5, 1)`)
	require.NoError(t, err)
	db.Close()

	// OpenSQLite runs goose.Up with the embedded migrations plus the registered
	// v8 repair. goose skips on-disk 005 (version 5 is "already applied"),
	// applies 006 (clipboard) and 007 (agent), then the v8 repair adds the
	// missing downloads_approved column.
	st, err := OpenSQLite(f.Name())
	require.NoError(t, err)
	t.Cleanup(func() { st.Close() })

	db, err = sql.Open("sqlite", f.Name())
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })

	// Assert the v8 row specifically rather than MAX(version_id): migrations
	// numbered above the repair (009 onward) legitimately run after it.
	var repairApplied int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM goose_db_version WHERE version_id=8 AND is_applied=1`).Scan(&repairApplied))
	assert.Equal(t, 1, repairApplied, "v8 repair migration must run and be recorded")

	assert.True(t, artifactHasColumn(t, db, "downloads_approved"),
		"v8 repair must add the skipped downloads_approved column")
	assert.True(t, artifactHasColumn(t, db, "clipboard_approved"),
		"006 must add clipboard_approved even when 005 was skipped")

	// The decisive check: the SELECT that failed at runtime must now succeed.
	_, err = db.Exec(`SELECT downloads_approved FROM artifacts LIMIT 1`)
	require.NoError(t, err)
}

// TestMigration012RepairsWidgetVersionCollision guards the second version
// collision (av-9pm8). The deployed instance recorded goose version 11 on
// 2026-07-25 for a migration adding artifacts.last_visit — a build that exists
// nowhere in this repo. 011_widget.sql was authored six days later, so that
// database reports "no migrations to run. current version: 11" while never
// gaining widget_blob_id, and every gallery query dies on
// "no such column: a.widget_blob_id".
//
// This stages that exact on-disk state — 001-010 applied, then a version-11
// row plus the foreign last_visit column and no widget_blob_id — and asserts
// OpenSQLite converges the schema through the guarded v12 repair. Opening
// twice also pins the repair's idempotence: the second run must find the
// column present and do nothing rather than fail on a duplicate column.
func TestMigration012RepairsWidgetVersionCollision(t *testing.T) {
	f, err := os.CreateTemp("", "test-mig-widget-collision-*.db")
	require.NoError(t, err)
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	db, err := sql.Open("sqlite", f.Name())
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;`)
	require.NoError(t, err)

	goose.SetBaseFS(migrationsFS)
	require.NoError(t, goose.SetDialect("sqlite3"))
	require.NoError(t, goose.UpTo(db, "migrations", 10))
	_, err = db.Exec(`ALTER TABLE artifacts ADD COLUMN last_visit DATETIME`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (11, 1)`)
	require.NoError(t, err)
	db.Close()

	// Open twice: the first run repairs, the second must be a no-op.
	for _, pass := range []string{"repair", "idempotent re-open"} {
		st, err := OpenSQLite(f.Name())
		require.NoError(t, err, pass)
		require.NoError(t, st.Close())
	}

	db, err = sql.Open("sqlite", f.Name())
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })

	var repairApplied int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM goose_db_version WHERE version_id=12 AND is_applied=1`).Scan(&repairApplied))
	assert.Equal(t, 1, repairApplied, "v12 repair migration must run and be recorded exactly once")

	assert.True(t, artifactHasColumn(t, db, "widget_blob_id"),
		"v12 repair must add the column 011 was skipped for")

	// The decisive check: the gallery's own column list must now resolve.
	_, err = db.Exec(`SELECT ` + artifactColsA + ` FROM artifacts a LIMIT 1`)
	require.NoError(t, err)
}

// artifactHasColumn reports whether the artifacts table defines column name.
func artifactHasColumn(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	return tableHasColumn(t, db, "artifacts", name)
}

// TestMigration015DropsShareExpiry stages a database at 014 — the schema every
// deployed instance is on — with a share that carries an expiry, then applies
// 015 and asserts the column is gone while the share itself survives. Expiry
// was never set through any caller (av-8ipt), but a migration that would lose
// rows if it had been is the one worth proving otherwise about.
func TestMigration015DropsShareExpiry(t *testing.T) {
	db := openMigrationTestDB(t)
	require.NoError(t, goose.UpTo(db, "migrations", 14))

	_, err := db.Exec(`INSERT INTO artifacts (id, source_blob_id) VALUES ('a1','b1')`)
	require.NoError(t, err)
	_, err = db.Exec(
		`INSERT INTO shares (id, artifact_id, public, expires_at)
		 VALUES ('s-live','a1',1,NULL), ('s-dated','a1',1,'2020-01-01T00:00:00Z')`)
	require.NoError(t, err, "expires_at is still a column at 014")

	require.NoError(t, goose.UpTo(db, "migrations", 15))

	assert.False(t, tableHasColumn(t, db, "shares", "expires_at"),
		"015 must drop the column")

	// Both shares are still here, including the one that had a date on it: the
	// column went, the links did not.
	var ids []string
	rows, err := db.Query(`SELECT id FROM shares ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"s-dated", "s-live"}, ids)

	// The Down migration restores the column (empty — the values are gone, as
	// its comment says), so a rollback leaves a schema 014's code can read.
	require.NoError(t, goose.DownTo(db, "migrations", 14))
	assert.True(t, tableHasColumn(t, db, "shares", "expires_at"))
	require.NoError(t, goose.UpTo(db, "migrations", 15))
	assert.False(t, tableHasColumn(t, db, "shares", "expires_at"))
}

// TestFreshSchemaHasNoShareExpiry is the other half: a database created from
// nothing goes through 001's CREATE TABLE and 015's drop, and must land in the
// same place as a migrated one.
func TestFreshSchemaHasNoShareExpiry(t *testing.T) {
	s := newTestStore(t)
	for _, table := range []string{"share_links", "share_grants"} {
		assert.False(t, tableHasColumn(t, s.db, table, "expires_at"))
	}
}

// tableHasColumn reports whether table defines column name.
func tableHasColumn(t *testing.T, db *sql.DB, table, name string) bool {
	t.Helper()
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%q)`, table))
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var col, ctype string
		var dflt sql.NullString
		require.NoError(t, rows.Scan(&cid, &col, &ctype, &notnull, &dflt, &pk))
		if col == name {
			return true
		}
	}
	require.NoError(t, rows.Err())
	return false
}
