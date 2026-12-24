package store

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// av-ep8k: owner_id is a real predicate. These tests fix the invariant the
// whole ticket exists for — **another owner's artifact id is
// indistinguishable from an id that does not exist** — across every Store
// method that names an artifact.
//
// The table is the point. AC#4 asks that a method added without owner
// coverage be visible in review, so a new artifact-scoped method that isn't
// listed here also trips TestEveryArtifactScopedMethodTakesAnOwner below.

const (
	alice int64 = 1
	bob   int64 = 2
)

// seedOwnerAccounts gives alice and bob `users` rows, in that order so their
// ids are the constants above. A grant names users(id) for real (av-lrae), so
// a share directed at somebody needs that somebody to exist. Idempotent: an
// upsert on the external id, so calling it once per artifact is free.
func seedOwnerAccounts(t *testing.T, s *SQLiteStore) {
	t.Helper()
	ctx := context.Background()
	for _, account := range []struct {
		id  int64
		sub string
	}{{alice, "sub-alice"}, {bob, "sub-bob"}} {
		u, err := s.UpsertUser(ctx, account.sub, account.sub+"@example.test")
		require.NoError(t, err)
		require.Equal(t, account.id, u.ID,
			"the fixture owner ids must be the ids `users` actually hands out")
	}
}

// otherOwner is the account that is not this artifact's owner — the recipient
// a grant in these fixtures is directed at.
func otherOwner(artifactID string) int64 {
	if ownerOf(artifactID) == alice {
		return bob
	}
	return alice
}

// putOwnedArtifact seeds one artifact plus its state, origin decision,
// transcript, share, tag and collection, so every method under test has
// something to find when it is allowed to — and something to leave alone
// when it isn't.
func putOwnedArtifact(t *testing.T, s *SQLiteStore, owner int64, id string) {
	t.Helper()
	seedOwnerAccounts(t, s)
	ctx := context.Background()
	require.NoError(t, s.PutArtifact(ctx, &Artifact{
		ID: id, OwnerID: owner, Title: id, SourceBlobID: "blob-" + id, Tier: Tier1,
		NetworkAllowlist: []string{"https://seed.example.com"},
		SourceText:       id + " seedsearchterm",
	}))
	_, err := s.db.ExecContext(ctx, `INSERT INTO artifact_version_assets
		(artifact_id, seq, id, generation_id, source_url, blob_id, content_type, size_bytes, created_at)
		VALUES (?, 1, ?, 'seed', 'https://seed.test/a.wasm', 'asset-blob', 'application/wasm', 1, datetime('now'))`, id, "asset-"+id)
	require.NoError(t, err)
	require.NoError(t, s.RecordBlobSize(ctx, "blob-"+id, 1))
	require.NoError(t, s.RecordBlobSize(ctx, "asset-blob", 1))
	require.NoError(t, s.SetState(ctx, OwnerID(owner), id, ViewerID(owner), "seed", "value"))
	require.NoError(t, s.SaveTranscript(ctx, owner, Transcript{ArtifactID: id, SessionID: "session-" + id, Title: "seed", SessionFile: "{}\n"}))
	// Stable fixture identity for the table-driven GetShare/DeleteShare cases.
	_, err = s.db.ExecContext(ctx, "INSERT INTO share_links (id, artifact_id) VALUES (?, ?)", "share-"+id, id)
	require.NoError(t, err)
	require.NoError(t, s.CreateTag(ctx, &Tag{ID: "tag-" + id, OwnerID: owner, Name: "tag-" + id}))
	require.NoError(t, s.CreateCollection(ctx, &Collection{ID: "col-" + id, OwnerID: owner, Name: "col-" + id}))
}

// denial is how a method reports "not yours". All three shapes are also what
// the method reports for an id that never existed — which is the invariant.
type denial int

const (
	denyEmptyRead   denial = iota // reads: (nil, nil) or an empty collection
	denyErrNotFound               // writes: store.ErrNotFound, never a 403
	denySilentNoop                // idempotent deletes: no error, and no effect
)

// ownerCase is one Store method exercised twice: once by the artifact's owner
// (must work) and once by the other owner (must be denied in deny's shape).
type ownerCase struct {
	name string
	deny denial
	// run performs the operation as owner against artifactID, reporting
	// whether a read came back empty.
	run func(ctx context.Context, s *SQLiteStore, owner int64, artifactID string) (empty bool, err error)
}

func ownerCases() []ownerCase {
	return []ownerCase{
		{"GetArtifact", denyEmptyRead, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			a, err := s.GetArtifact(ctx, o, id)
			return a == nil, err
		}},
		{"UpdateArtifact", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.UpdateArtifact(ctx, o, id, map[string]any{"title": "rewritten"})
		}},
		{"UpdateArtifact/allowlist-only", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.UpdateArtifact(ctx, o, id, map[string]any{"network_allowlist": []string{"https://evil.example.com"}})
		}},
		{"DeleteArtifact", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			_, err := s.DeleteArtifact(ctx, o, id)
			return false, err
		}},
		{"VersionAssets", denyEmptyRead, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			v, err := s.VersionAssets(ctx, o, id, 1)
			return len(v) == 0, err
		}},
		{"ListVersions", denyEmptyRead, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			v, err := s.ListVersions(ctx, o, id)
			return len(v) == 0, err
		}},
		{"GetVersion", denyEmptyRead, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			v, err := s.GetVersion(ctx, o, id, 1)
			return v == nil, err
		}},
		{"CommitVersion", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			blob := "version-blob-" + id
			_, err := s.CommitVersion(ctx, o, id, VersionChange{BodyBlobID: &blob})
			return false, err
		}},
		{"RestoreVersion", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			_, err := s.RestoreVersion(ctx, o, id, 1, 0, Provenance{}, "")
			if errors.Is(err, ErrAlreadyCurrent) {
				// The owner reached the artifact; a fresh one's only version is its
				// head, so there was nothing to return to. Ownership is what this
				// case asserts, and it held.
				err = nil
			}
			return false, err
		}},
		{"ReplaceArtifactSnapshot", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			_, err := s.ReplaceArtifactSnapshot(ctx, o, id, ArtifactSnapshot{SourceBlobID: "refetched-blob-" + id, SourceText: "refetched text"})
			return false, err
		}},
		{"ListOriginDecisions", denyEmptyRead, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			d, err := s.ListOriginDecisions(ctx, o, id)
			return len(d) == 0, err
		}},
		{"AllowedOrigins", denyEmptyRead, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			origins, err := s.AllowedOrigins(ctx, o, id)
			return len(origins) == 0, err
		}},
		{"SetOriginDecision", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.SetOriginDecision(ctx, o, id, "https://evil.example.com", DecisionAllow, "user")
		}},
		{"DeleteOriginDecision", denySilentNoop, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.DeleteOriginDecision(ctx, o, id, "https://seed.example.com")
		}},
		{"ReplaceAllowedOrigins", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.ReplaceAllowedOrigins(ctx, o, id, []string{"https://evil.example.com"}, "user")
		}},
		{"AddArtifactToCollection", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.AddArtifactToCollection(ctx, o, id, "col-"+id)
		}},
		{"RemoveArtifactFromCollection", denySilentNoop, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			_ = s.AddArtifactToCollection(ctx, ownerOf(id), id, "col-"+id)
			return false, s.RemoveArtifactFromCollection(ctx, o, id, "col-"+id)
		}},
		{"AddArtifactTag", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.AddArtifactTag(ctx, o, id, "tag-"+id)
		}},
		{"RemoveArtifactTag", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			// Attach first as the rightful owner so the detach has something
			// to find; the denial must then be about the owner, not absence.
			_ = s.AddArtifactTag(ctx, ownerOf(id), id, "tag-"+id)
			return false, s.RemoveArtifactTag(ctx, o, id, "tag-"+id)
		}},
		{"GetActionPolicy", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			_, err := s.GetActionPolicy(ctx, o, id)
			return false, err
		}},
		{"SetActionPolicy", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.SetActionPolicy(ctx, o, id, ContentRevision("blob-"+id), ActionPolicy{SourceRevision: ContentRevision("blob-" + id)})
		}},
		{"GetState", denyEmptyRead, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			st, err := s.GetState(ctx, OwnerID(o), id, ViewerID(o))
			return len(st) == 0, err
		}},
		{"ImportState", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.ImportState(ctx, o, id, map[string]string{"new": "value"}, true)
		}},
		{"ImportArtifactAssets", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			_, err := s.ImportArtifactAssets(ctx, o, id, "generation", nil, true)
			return false, err
		}},
		{"ProjectAssetReplacementUsage", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			_, _, err := s.ProjectAssetReplacementUsage(ctx, o, id, nil)
			return false, err
		}},
		{"SetState", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.SetState(ctx, OwnerID(o), id, ViewerID(o), "planted", "by the wrong owner")
		}},
		{"DeleteState", denySilentNoop, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.DeleteState(ctx, OwnerID(o), id, ViewerID(o), "seed")
		}},
		{"ClearState", denySilentNoop, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.ClearState(ctx, OwnerID(o), id, ViewerID(o))
		}},
		{"SaveTranscript", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.SaveTranscript(ctx, o, Transcript{ArtifactID: id, SessionID: "planted-session", SessionFile: "{}\n"})
		}},
		{"ListTranscripts", denyEmptyRead, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			ts, err := s.ListTranscripts(ctx, o, id)
			return len(ts) == 0, err
		}},
		{"GetTranscript", denyEmptyRead, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			t, err := s.GetTranscript(ctx, o, id, "session-"+id)
			return t == nil, err
		}},
		{"HeadVersionSeq", denyEmptyRead, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			seq, err := s.HeadVersionSeq(ctx, o, id)
			return seq == 0, err
		}},
		{"CreateGrant", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			_, err := s.CreateGrant(ctx, o, id, otherOwner(id))
			return false, err
		}},
		{"CreateAnonymousLink", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			_, err := s.CreateAnonymousLink(ctx, o, id)
			// The owner already has a fixture link. A duplicate still proves
			// the owner check passed; a stranger must get ErrNotFound first.
			if errors.Is(err, ErrDuplicateShare) {
				return false, nil
			}
			return false, err
		}},
		{"DeleteGrant", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			if _, err := s.CreateGrant(ctx, ownerOf(id), id, otherOwner(id)); err != nil && !errors.Is(err, ErrDuplicateShare) {
				return false, err
			}
			return false, s.DeleteGrant(ctx, o, id, otherOwner(id))
		}},
		{"GetShare", denyEmptyRead, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			sh, err := s.GetShare(ctx, o, "share-"+id)
			return sh == nil, err
		}},
		{"DeleteShare", denyErrNotFound, func(ctx context.Context, s *SQLiteStore, o int64, id string) (bool, error) {
			return false, s.DeleteShare(ctx, o, "share-"+id)
		}},
	}
}

// ownerOf maps a fixture artifact id back to its owner, so a case can set
// itself up as the rightful owner before testing the denial.
func ownerOf(artifactID string) int64 {
	if artifactID == "bobs" {
		return bob
	}
	return alice
}

// TestArtifactScopedMethodsAllowTheOwner is the control: every case succeeds
// for the owner. Without it, a store that denied *everyone* would pass the
// cross-tenant test below.
func TestArtifactScopedMethodsAllowTheOwner(t *testing.T) {
	for _, tc := range ownerCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := context.Background()
			putOwnedArtifact(t, s, alice, "alices")

			empty, err := tc.run(ctx, s, alice, "alices")
			require.NoError(t, err, "the owner's own call must succeed")
			assert.False(t, empty, "the owner must see their own rows")
		})
	}
}

// TestArtifactScopedMethodsDenyAnotherOwner is the ticket's core assertion:
// Bob's id, used by Alice, behaves exactly like an id that isn't there.
func TestArtifactScopedMethodsDenyAnotherOwner(t *testing.T) {
	for _, tc := range ownerCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := context.Background()
			putOwnedArtifact(t, s, alice, "alices")
			putOwnedArtifact(t, s, bob, "bobs")

			empty, err := tc.run(ctx, s, alice, "bobs")

			switch tc.deny {
			case denyEmptyRead:
				require.NoError(t, err, "a foreign id is absent, not an error")
				assert.True(t, empty, "another owner's rows must read as absent")
			case denyErrNotFound:
				require.Error(t, err)
				assert.True(t, errors.Is(err, ErrNotFound),
					"a cross-tenant write must report ErrNotFound (404), never a permission "+
						"error: a 403 confirms the row exists and makes the API a membership "+
						"oracle over artifact ids; got %v", err)
			case denySilentNoop:
				require.NoError(t, err, "these deletes are idempotent by contract")
			}

			// Whatever the shape of the denial, Bob's library is untouched.
			assertBobIntact(t, s)

			// And the *same* call against an id that never existed behaves
			// identically — which is what "indistinguishable" means.
			emptyGhost, errGhost := tc.run(ctx, s, alice, "no-such-artifact")
			assert.Equal(t, empty, emptyGhost, "foreign id and unknown id must read alike")
			assert.Equal(t, errors.Is(err, ErrNotFound), errors.Is(errGhost, ErrNotFound),
				"foreign id and unknown id must fail alike")
		})
	}
}

// assertBobIntact checks the victim's rows survived whatever Alice attempted.
func assertBobIntact(t *testing.T, s *SQLiteStore) {
	t.Helper()
	ctx := context.Background()

	a, err := s.GetArtifact(ctx, bob, "bobs")
	require.NoError(t, err)
	require.NotNil(t, a, "the artifact itself must survive")
	assert.Equal(t, "bobs", a.Title, "the title must not have been rewritten")
	assert.Equal(t, []string{"https://seed.example.com"}, a.NetworkAllowlist,
		"the allowlist is the CSP's input — no other owner may widen it")
	// Some cases legitimately attach Bob's own tag as setup, so the assertion
	// is not "no tags" but "none of Alice's".
	for _, tag := range a.Tags {
		assert.Equal(t, bob, tag.OwnerID, "no tag from another owner may be attached")
	}

	state, err := s.GetState(ctx, OwnerID(bob), "bobs", ViewerID(bob))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"seed": "value"}, state,
		"state must be neither erased nor planted into")

	ts, err := s.ListTranscripts(ctx, bob, "bobs")
	require.NoError(t, err)
	assert.Len(t, ts, 1, "no transcript may be planted on someone else's artifact")

	sh, err := s.GetShare(ctx, bob, "share-bobs")
	require.NoError(t, err)
	assert.NotNil(t, sh, "a share may only be revoked by the artifact's owner")
}

// AC#1: one owner's library never leaks into another's listing — including
// through the FTS5 search path, which matches on text both artifacts share.
func TestListArtifactsIsOneOwnersLibrary(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	putOwnedArtifact(t, s, alice, "alices")
	putOwnedArtifact(t, s, bob, "bobs")

	for _, opts := range []ListOptions{
		{OwnerID: alice},
		{OwnerID: alice, Query: "seedsearchterm"}, // both artifacts match the index
	} {
		got, err := s.ListArtifacts(ctx, opts)
		require.NoError(t, err)
		require.Len(t, got, 1, "query %q returned someone else's artifact", opts.Query)
		assert.Equal(t, "alices", got[0].ID)
	}

	// A caller that forgets OwnerID gets nothing, not everything: the zero
	// value must fail closed.
	got, err := s.ListArtifacts(ctx, ListOptions{})
	require.NoError(t, err)
	assert.Empty(t, got, "an unset OwnerID must match no owner")
}

// AC#6: the two unscoped accessors resolve across owners on purpose. They are
// asserted here so their behaviour is a decision on record, not a leftover.
func TestUnscopedAccessorsAreDeliberatelyOwnerBlind(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	putOwnedArtifact(t, s, bob, "bobs")

	a, err := s.GetArtifactUnscoped(ctx, "bobs")
	require.NoError(t, err)
	require.NotNil(t, a, "the render surface has no owner in context (av-c5aq)")
	assert.Equal(t, bob, a.OwnerID, "it carries its owner, so the state read can be scoped")

	sh, err := s.GetAnonymousShareUnscoped(ctx, "share-bobs")
	require.NoError(t, err)
	require.NotNil(t, sh, "the link row is the authorization (architecture §7)")

	missing, err := s.GetArtifactUnscoped(ctx, "no-such-artifact")
	require.NoError(t, err)
	assert.Nil(t, missing)

	// Owner-blind, and no wider than that. A granted artifact id is not a credential —
	// identity at the door is (av-lrae) — so it must not resolve on the one
	// accessor that takes an id and asks nothing else.
	recipient := alice
	_, createdGrantErr := s.CreateGrant(ctx, bob, "bobs", recipient)
	require.NoError(t, createdGrantErr)
	grant, err := s.GetAnonymousShareUnscoped(ctx, "bobs")
	require.NoError(t, err, "a granted artifact id is absent here, not an error")
	assert.Nil(t, grant, "a grant does not make the artifact id a public link")
}

// TestUnscopedAccessorsAreCalledOnlyFromTheRenderSurface is AC#6's tripwire,
// and the reason the accessors are named the way they are: the un-owner-scoped
// read surface must stay small enough to enumerate, and enumerating it must be
// a grep.
//
// The render surface is the whole of it. Closing that gap — carrying a
// principal onto RENDER_ORIGIN in a signed token — is av-c5aq's job; until it
// lands, this test is what keeps the gap from quietly growing a second call
// site somewhere nobody is looking.
func TestUnscopedAccessorsAreCalledOnlyFromTheRenderSurface(t *testing.T) {
	// Package paths permitted to call an Unscoped accessor, each with the
	// reason it has no owner to scope by.
	allowed := map[string]string{
		"internal/store":  "the definitions themselves, and the test asserting them",
		"internal/render": "RENDER_ORIGIN has no session; share reads are authorized by the share row",
	}

	var offenders []string
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// node_modules and the like carry no Go we control. Dot-directories
			// are skipped wholesale rather than named one at a time: .git,
			// .claude/worktrees and their kin hold *copies* of this repo, and a
			// stale copy of a file that was fixed here would fail this test
			// against code nobody is going to edit. Everything git tracks is
			// visible without them.
			// (path != root guards the walk's own root entry, whose Name() is
			// the ".." this relative root ends in — skipping that would skip
			// everything and leave the test vacuously green.)
			name := d.Name()
			if path != root && (name == "node_modules" || strings.HasPrefix(name, ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if !strings.Contains(string(body), "Unscoped(") {
			return nil
		}
		rel := filepath.ToSlash(filepath.Dir(strings.TrimPrefix(filepath.ToSlash(path), "../../")))
		if _, ok := allowed[rel]; !ok {
			offenders = append(offenders, filepath.ToSlash(path))
		}
		return nil
	})
	require.NoError(t, err)

	assert.Empty(t, offenders,
		"an Unscoped accessor is an un-owner-scoped read. New call sites belong in "+
			"internal/render (or in this test's allowlist, with a reason) — see av-ep8k AC#6, av-c5aq")
}

// TestEveryArtifactScopedMethodTakesAnOwner is AC#4's tripwire. A Store method
// added without an ownerID parameter fails here, so the omission surfaces in
// review rather than as a cross-tenant read in production.
func TestEveryArtifactScopedMethodTakesAnOwner(t *testing.T) {
	// Each exemption carries its reason. Adding to this list is the
	// deliberate act; forgetting the parameter is not.
	exempt := map[string]string{
		"HomeBindings":              "requires the device owner's live credential and filters both membership and approvals",
		"HomePointer":               "HomeTarget carries the authenticated viewer and a device-scoped binding or artifact id",
		"StopHome":                  "MobileIdentity is checked against a live foreground credential inside the transaction",
		"UseHome":                   "re-authorizes the viewer, grant and binding in the state mutation transaction",
		"CompareStateAsViewer":      "takes the viewer and resolves only that viewer's authorized rows inside the transaction",
		"AuthenticateMobile":        "derives the signed-in viewer from the presented issuer and access token",
		"EnrollDevice":              "the account accompanies the verified grant in MobileEnrollment.OwnerID",
		"RefreshMobile":             "rotation scopes to the device and viewer of the one-use refresh digest",
		"Close":                     "no data in its signature at all",
		"PutArtifact":               "carries the owner in Artifact.OwnerID",
		"ListArtifacts":             "carries the owner in ListOptions.OwnerID",
		"CreateCollection":          "carries the owner in Collection.OwnerID",
		"CreateTag":                 "carries the owner in Tag.OwnerID",
		"SetAgentKey":               "carries the owner in AgentKey.OwnerID",
		"GetArtifactUnscoped":       "deliberate render/share exception (av-c5aq)",
		"GetAnonymousShareUnscoped": "deliberate share exception (architecture §7); narrowed to the link (av-lrae)",

		// The non-owner read accessor (av-lrae). It takes a ViewerID and not
		// an owner, and that is the point rather than an omission: the two
		// principals answer different questions — the OWNER authorizes and may
		// mutate, the VIEWER may read and writes state under their own id — and
		// this method exists precisely to admit a viewer who is not the owner.
		// It is scoped, tightly: the artifact's owner, or an account a grant
		// row names on it, and nothing else. What keeps that narrow is that it
		// is a *separate* accessor rather than a wider predicate inside
		// ownedArtifact, which every mutating query would have inherited.
		"ArtifactPreferences":              "takes the VIEWER; personal preferences never grant access to the underlying artifact",
		"SetArtifactStarred":               "takes the VIEWER; writes only that viewer's preferences after a readable-artifact check",
		"RecordArtifactOpened":             "takes the VIEWER; records only that viewer's opening history after checking access",
		"ListViewerGallery":                "takes the VIEWER; selects owned and explicitly granted artifacts, including personal stars",
		"SearchArtifactsReadableBy":        "takes the VIEWER; searches only owned artifacts and explicit incoming grants (Exh-im5m)",
		"GetArtifactReadableBy":            "takes the VIEWER, deliberately not the owner; read-only by construction (av-lrae)",
		"ArtifactIDForShareLinkReadableBy": "takes the VIEWER; same predicate as GetArtifactReadableBy, joined through a live link (mct-r8if)",
		"ListArtifactsSharedWith":          "takes the VIEWER; lists only incoming grants, never widens the owner predicate (Exh-wcxf)",
		"SharedWithOwners":                 "takes the VIEWER; counts only incoming grants by owner (Exh-wcxf)",
		"SpaceCounts":                      "takes the VIEWER; counts incoming grants and the viewer’s own shared artifacts (Exh-wcxf)",

		// The state methods a viewer reaches (av-v991), on the same grounds one
		// step further: they take a ViewerID and no owner because a viewer
		// writing on somebody else's artifact can only ever write on their own
		// behalf. A second parameter here would be a way to spell "write as
		// somebody else", which is exactly what collapsing them to one
		// principal makes unrepresentable.
		//
		// They are not unscoped. Each resolves the artifact through
		// readableByViewer — its owner, or an account a grant names on it —
		// before touching a row, and then resolves *whose* rows from the
		// artifact's share_state_mode rather than from anything the caller
		// passed. What they widen is state, and only state, deliberately: the
		// owner-scoped four beside them are untouched, and
		// TestAGrantDoesNotWidenAnyOwnerScopedMethod walks everything else.
		"ReadAction":             "ActionTarget carries the viewer. Resolve that viewer's access, principal and action permission at admission.",
		"CommitAction":           "ActionTarget carries the viewer. Recheck access, principal and action permission inside the transaction.",
		"GetStateAsViewer":       "takes the VIEWER; whose rows is resolved inside, never passed (av-v991)",
		"SetStateAsViewer":       "takes the VIEWER; a viewer can only write on their own behalf (av-v991)",
		"DeleteStateAsViewer":    "takes the VIEWER; a viewer can only delete on their own behalf (av-v991)",
		"ClearStateAsViewer":     "takes the VIEWER; erase-all means mine, resolved inside (av-v991, av-q0ub)",
		"StatePrincipalAsViewer": "takes the VIEWER; answers whose rows their writes land in, the same resolution the four above use (Exh-1axc)",

		// Artifact inference consent (Exh-zbwk): a recipient's own decision to
		// spend their own allowance. Viewer-scoped for the same reason as the
		// state methods above; SetInferenceConsent resolves readability inside.
		"HasInferenceConsent":      "takes the VIEWER; reads only that viewer's own consent row",
		"SetInferenceConsent":      "takes the VIEWER; writes only that viewer's consent after a readable-artifact check",
		"ListInferencePermissions": "takes the VIEWER; lists owned approvals and that viewer's consents on still-granted artifacts",

		// Out-of-line assets (av-20fk). Both are render-path reads, and the
		// render path serves shares to people with no account — there is no
		// owner to scope by, the same exception GetArtifactUnscoped carries.
		// Neither widens what a render already exposes: these are exactly the
		// bytes the served document is about to fetch, and the asset lookup
		// still requires the artifact id, so one artifact cannot address
		// another's bytes.
		"ArtifactAssetsUnscoped":   "deliberate render/share exception (av-20fk)",
		"GetArtifactAssetUnscoped": "deliberate render/share exception (av-20fk)",

		// The blob deletion queue (av-8gyd). A blob id is written here only by
		// the transaction that deleted the last row naming it — which is also
		// the last record of whose it was. There is no owner left to scope by,
		// and nothing to leak: the queue holds ids of bytes already condemned,
		// never a way to reach a live artifact.
		// The startup attachment janitor (Exh-b81t) sweeps abandoned staged
		// uploads across the whole instance. Like the blob drain above it only
		// removes already-expired, unaccepted upload rows and queues their
		// blobs; live turns and pending saves are passed as protected ids.
		"ExpireAllStagedAttachments": "startup janitor for expired staged uploads across owners; protects live turns and pending saves by id",

		"QueueUnreferencedBlobs": "failed-write cleanup by server-minted blob id; skips every blob still referenced by any owner",
		"PendingBlobDeletions":   "queued ids outlive the rows that owned them; there is no owner left",
		"DrainBlobDeletions":     "removes bytes already condemned; the ids come from the caller's own delete",
		"DrainAllBlobDeletions":  "a janitor over the whole queue, owned by no one",

		// Identity and sessions (av-30rj). These methods *establish* who the
		// owner is; they cannot take one as input without assuming the answer
		// to the question they exist to ask. A session id is a bearer
		// credential looked up before any owner is known, and a user row is
		// keyed by the provider's external id, not by owner_id. They are
		// exempt because they sit upstream of owner scoping, not outside it.
		"UpsertUser":                     "resolves a provider identity to an owner; there is no owner yet",
		"PendingHostedIdentityDeletions": "system cleanup queue after owner rows have been erased; contains no artifact payload",
		"CompleteHostedIdentityDeletion": "acknowledges provider cleanup by immutable external identity after its owner was erased",
		"UpsertHostedUser":               "resolves a verified hosted identity with its durable erasure fence; no owner exists yet",
		"GetUser":                        "keyed by user id, which *is* the owner id",
		"CreateSession":                  "session rows carry their own UserID; the caller has just authenticated",
		"ResolveAgentGrant":              "looks up a token digest to establish the owner, before owner scoping",
		"GetSession":                     "looks up a bearer credential before any owner is known",
		"DeleteSession":                  "revocation by session id; the holder need not be resolved first",
		"DeleteExpiredSessions":          "a janitor over all rows, owned by no one",

		// Local credentials (av-rzvf). The same reasoning one step further:
		// these resolve or provision the identity an owner id *is*, so there
		// is no owner to scope them by at the moment they are called. The two
		// that act on an existing user are administration of the instance
		// rather than access to a library — av-utap puts the authorization on
		// that surface, where the acting admin is known.
		"LookupLocalCredential": "resolves a login name to an owner; there is no owner yet",
		"CreateLocalUser":       "creates an owner; taking one would assume the answer",
		"SetLocalPassword":      "keyed by the user id it acts on; an instance-admin operation (av-utap)",
		"CountLocalCredentials": "a property of the instance, owned by no one",
		"ListUsers":             "the instance's user directory, not any one owner's library (av-utap)",

		// Administration (av-utap). Listed rather than left to pass on the
		// shape of their signature: the int64 two of them take is the
		// *target* account, so the assertion below would wave them through
		// for a reason that is not true of them. They are exempt on
		// SetLocalPassword's grounds — an admin acting on the instance is not
		// a reader of somebody's library, and the authorization for it lives
		// on the route (adminOnly, internal/api/admin.go), where the acting
		// admin is known and the target is not yet.
		"GetUserByExternalID": "resolves a login name to an owner; there is no owner yet",
		// Resolving a typed handle to an account (av-6xjd), on exactly
		// GetUserByExternalID's grounds: it answers "who is this name", a
		// question about the instance's directory rather than about anybody's
		// library. The caller that spends the answer is owner-scoped where it
		// counts — CreateGrant refuses to share an artifact you do not own.
		"GetUserByEmail":        "resolves a typed handle to an account; the owner scoping is on the share it feeds (av-6xjd)",
		"SetUserAdmin":          "keyed by the user id it acts on; an instance-admin operation (av-utap)",
		"SetUserDisabled":       "keyed by the user id it acts on; an instance-admin operation (av-utap)",
		"SetHostedUserAdmin":    "keyed by the target user id; hosted instance-admin operation",
		"SetHostedUserDisabled": "keyed by the target user id; hosted instance-admin operation",

		// Entitlements (av-2p8z), on exactly SetUserAdmin's grounds. The
		// int64 SetEntitlement takes is the *target* account, not the
		// requesting owner — it would pass the assertion below for a reason
		// that is not true of it — and the authorization is the route's
		// (adminOnly), because an entitlement a person can raise on
		// themselves is not a limit. ListEntitlementOverrides is the
		// instance's drift list, no more one owner's than ListUsers is.
		"SetEntitlement":           "keyed by the user id it acts on; an instance-admin operation (av-2p8z)",
		"ListEntitlementOverrides": "the instance's accounts on their own entitlement, not any one owner's (av-2p8z)",

		// Storage accounting (av-fw1b). These two are keyed by *blob id*, and
		// that is the design rather than an omission: a blob's length is a
		// fact about bytes, and with refcounted shared assets (av-20fk) the
		// same blob can be named by rows belonging to several owners. An owner
		// parameter here would have to mean "record this length for this
		// owner", which is a per-owner size — the thing this ticket
		// deliberately does not store.
		//
		// Nor do they leak anything across owners. Neither reads a length back
		// out; RecordBlobSize writes one for an id the caller just wrote the
		// bytes of, and ForgetBlobSizes only removes rows *nothing*
		// references. Reading is StorageUsage, which is owner-scoped and takes
		// the owner first like everything else.
		"RecordBlobSize":  "keyed by blob id; a length belongs to the bytes, not to an owner (av-fw1b)",
		"ForgetBlobSizes": "keyed by blob id, and only removes rows no owner's rows reference (av-fw1b)",

		// The usage ledger (av-2yws), in the same two shapes seen above.
		// RecordAgentUsage carries its owner in AgentUsage.OwnerID exactly as
		// SetAgentKey carries its own; InstanceAgentSpend is the operator's
		// total exposure across every owner — the instance ceiling's meter,
		// and no more one owner's than ListUsers is.
		"RecordAgentUsage":   "carries the owner in AgentUsage.OwnerID",
		"InstanceAgentSpend": "the operator's total across all owners; what the instance ceiling meters (av-99f4)",

		// The blob deletion queue's mutual exclusion (av-8gyd), keyed by blob
		// id on the same grounds and one step further: it reads and writes no
		// row at all. It excludes a writer of bytes from the drain about to
		// unlink those bytes, and a lock that took an owner would be a lock
		// two owners could hold at once over one shared, refcounted asset —
		// exactly the case it exists for.
		"LockBlobs":   "keyed by blob id; excludes writers from the unlink of the same bytes, reads no rows (av-8gyd)",
		"LockStorage": "keyed by the requesting owner, with no context or row access; excludes concurrent quota checks (av-10bw)",
	}

	iface := reflect.TypeOf((*Store)(nil)).Elem()
	for i := 0; i < iface.NumMethod(); i++ {
		m := iface.Method(i)
		if _, ok := exempt[m.Name]; ok {
			continue
		}
		ft := m.Type
		require.Greater(t, ft.NumIn(), 1, "Store.%s takes no arguments beyond ctx", m.Name)
		// OwnerID is int64 under a distinct name (the state methods use it so a
		// transposed ownerID/userID argument fails to compile rather than
		// silently reading or writing the wrong viewer's rows); either spelling
		// satisfies "takes the requesting owner first".
		got := ft.In(1)
		assert.True(t, got == reflect.TypeOf(int64(0)) || got == reflect.TypeOf(OwnerID(0)),
			"Store.%s must take the requesting ownerID (int64 or store.OwnerID) as its first argument after ctx, "+
				"or be listed in this test's exemptions with a reason (av-ep8k AC#4)", m.Name)
	}
}

// Library credentials carry authority for precisely the owner who issued them.
// An incoming share does not make another owner's credentials visible or revocable.
func TestAgentGrantManagementIsOwnerScoped(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	putOwnedArtifact(t, s, bob, "bobs")
	_, err := s.CreateGrant(ctx, bob, "bobs", alice)
	require.NoError(t, err)
	mine, err := s.CreateAgentGrant(ctx, alice, "mine", "", "digest-alice")
	require.NoError(t, err)
	theirs, err := s.CreateAgentGrant(ctx, bob, "theirs", "", "digest-bob")
	require.NoError(t, err)
	for _, tc := range []struct {
		owner      int64
		own, other *AgentGrant
	}{
		{alice, mine, theirs}, {bob, theirs, mine},
	} {
		list, err := s.ListAgentGrants(ctx, tc.owner)
		require.NoError(t, err)
		require.Len(t, list, 1)
		assert.Equal(t, tc.own.ID, list[0].ID)
		assert.Equal(t, tc.owner, list[0].OwnerID)
		assert.ErrorIs(t, s.DeleteAgentGrant(ctx, tc.owner, tc.other.ID), ErrNotFound)
	}
	empty, err := s.ListAgentGrants(ctx, 0)
	require.NoError(t, err)
	assert.Empty(t, empty)
	assert.ErrorIs(t, s.DeleteAgentGrant(ctx, 0, mine.ID), ErrNotFound)
	assert.ErrorIs(t, s.DeleteAgentGrant(ctx, alice, "unknown"), ErrNotFound)
}
