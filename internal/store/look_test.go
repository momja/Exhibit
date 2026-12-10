package store

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidLookAcceptsCanonicalAndEmpty(t *testing.T) {
	assert.True(t, ValidLook(""))
	for _, look := range Looks() {
		assert.True(t, ValidLook(look), look)
	}
	assert.False(t, ValidLook("Folio"))
	assert.False(t, ValidLook("dark"))
	assert.False(t, ValidLook("studio "))
	assert.False(t, ValidLook("noir"))
}

func TestLooksListsSixInPreferenceOrder(t *testing.T) {
	assert.Equal(t, []string{"folio", "studio", "grove", "tide", "kiln", "iris"}, Looks())
}

func TestResolveLookPrefersArtifactThenLibraryThenFolio(t *testing.T) {
	assert.Equal(t, LookFolio, ResolveLook("", ""))
	assert.Equal(t, LookStudio, ResolveLook("", LookStudio))
	assert.Equal(t, LookFolio, ResolveLook("", LookFolio))
	assert.Equal(t, LookStudio, ResolveLook(LookStudio, LookFolio))
	assert.Equal(t, LookFolio, ResolveLook(LookFolio, LookStudio))
	assert.Equal(t, LookFolio, ResolveLook("unknown", "also-unknown"))
	assert.Equal(t, LookFolio, ResolveLook("", "unknown-studio"))
	// Unknown artifact falls through to a valid library default.
	assert.Equal(t, LookStudio, ResolveLook("unknown", LookStudio))
	// Every later look resolves in both positions and keeps its order:
	// the artifact override beats the library default either way round.
	for _, look := range []string{LookGrove, LookTide, LookKiln, LookIris} {
		assert.Equal(t, look, ResolveLook(look, ""))
		assert.Equal(t, look, ResolveLook("", look))
		assert.Equal(t, look, ResolveLook(look, LookFolio))
		assert.Equal(t, LookFolio, ResolveLook(LookFolio, look))
		assert.Equal(t, look, ResolveLook("unknown", look))
	}
}

func TestLibraryLookRoundTripsAndClears(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	got, err := s.GetLibraryLook(ctx, OwnerID(1))
	require.NoError(t, err)
	assert.Equal(t, "", got, "no row reads as inherit")

	require.NoError(t, s.SetLibraryLook(ctx, OwnerID(1), LookStudio))
	got, err = s.GetLibraryLook(ctx, OwnerID(1))
	require.NoError(t, err)
	assert.Equal(t, LookStudio, got)

	require.NoError(t, s.SetLibraryLook(ctx, OwnerID(1), ""))
	got, err = s.GetLibraryLook(ctx, OwnerID(1))
	require.NoError(t, err)
	assert.Equal(t, "", got)

	assert.Error(t, s.SetLibraryLook(ctx, OwnerID(1), "midnight"))
}

func TestLibraryLookValidWithoutUsersRow(t *testing.T) {
	// No-login instances use owner 1 before any users row exists. The
	// preference must work without one.
	s := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.SetLibraryLook(ctx, OwnerID(1), LookFolio))
	got, err := s.GetLibraryLook(ctx, OwnerID(1))
	require.NoError(t, err)
	assert.Equal(t, LookFolio, got)
}

func TestArtifactLookPersistsAndValidates(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "a1", OwnerID: 1, Title: "A", SourceBlobID: "b1", Tier: Tier1, Look: LookStudio}))
	got, err := s.GetArtifact(ctx, 1, "a1")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, LookStudio, got.Look)

	require.NoError(t, s.UpdateArtifact(ctx, 1, "a1", map[string]any{"look": LookFolio}))
	got, err = s.GetArtifact(ctx, 1, "a1")
	require.NoError(t, err)
	assert.Equal(t, LookFolio, got.Look)

	// Every canonical look round-trips through both write paths.
	for _, look := range Looks() {
		require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "look-" + look, OwnerID: 1, Title: look, SourceBlobID: "b", Tier: Tier1, Look: look}))
		got, err := s.GetArtifact(ctx, 1, "look-"+look)
		require.NoError(t, err)
		assert.Equal(t, look, got.Look)
		require.NoError(t, s.UpdateArtifact(ctx, 1, "look-"+look, map[string]any{"look": ""}))
		got, err = s.GetArtifact(ctx, 1, "look-"+look)
		require.NoError(t, err)
		assert.Equal(t, "", got.Look)
		require.NoError(t, s.UpdateArtifact(ctx, 1, "look-"+look, map[string]any{"look": look}))
		got, err = s.GetArtifact(ctx, 1, "look-"+look)
		require.NoError(t, err)
		assert.Equal(t, look, got.Look)
		require.NoError(t, s.SetLibraryLook(ctx, OwnerID(1), look))
			lib, err := s.GetLibraryLook(ctx, OwnerID(1))
		require.NoError(t, err)
		assert.Equal(t, look, lib)
	}
	require.NoError(t, s.SetLibraryLook(ctx, OwnerID(1), ""))

	assert.Error(t, s.UpdateArtifact(ctx, 1, "a1", map[string]any{"look": "midnight"}))
	assert.Error(t, s.PutArtifact(ctx, &Artifact{ID: "bad", OwnerID: 1, Title: "B", SourceBlobID: "b", Tier: Tier1, Look: "midnight"}))
}

func TestDuplicateCopiesArtifactLook(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "source", OwnerID: 1, Title: "S", SourceBlobID: "body", Tier: Tier1, Look: LookStudio}))
	require.NoError(t, s.SetLibraryLook(ctx, OwnerID(1), LookFolio))

	src, err := s.GetArtifact(ctx, 1, "source")
	require.NoError(t, err)
	assets, err := s.ListArtifactAssets(ctx, 1, "source")
	require.NoError(t, err)
	dup := ArtifactDuplicate{ID: "clone", Title: "C", BodyBlobID: "body", SourceText: "x", GenerationID: "g1", SourceVersion: src.VersionSeq, SourceAssets: assets, Assets: []ArtifactAsset{}}
	created, err := s.DuplicateArtifact(ctx, 1, "source", dup)
	require.NoError(t, err)
	require.True(t, created)
	clone, err := s.GetArtifact(ctx, 1, "clone")
	require.NoError(t, err)
	assert.Equal(t, LookStudio, clone.Look, "duplication copies the override, not the library default")
}
