package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPermissionApprovesOnlyRequestedCapability(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	for _, column := range ApprovalColumns {
		kind := strings.TrimSuffix(column, "_approved")
		if kind == "inference" {
			kind = "ai"
		}
		require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: kind, OwnerID: 1, Title: kind, SourceBlobID: "v1", Tier: Tier1}))
		p, err := s.ArtifactPermissions(ctx, 1, kind, "", kind)
		require.NoError(t, err)
		require.NoError(t, s.ApprovePermission(ctx, 1, kind, kind, "", p.Revision))
		a, err := s.GetArtifact(ctx, 1, kind)
		require.NoError(t, err)
		raw, err := json.Marshal(a)
		require.NoError(t, err)
		var fields map[string]any
		require.NoError(t, json.Unmarshal(raw, &fields))
		for _, key := range ApprovalColumns {
			require.Equal(t, key == column, fields[key], "%s approving %s", key, kind)
		}
		require.Equal(t, p.Artifact.VersionSeq, a.VersionSeq)
		require.Equal(t, p.Artifact.SourceRevision, a.SourceRevision)
	}
}

func TestPermissionReviewBindsOwnerSourceAndAccess(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const id = "app"
	const site = "https://example.test"
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: id, OwnerID: 1, Title: "Demo", SourceBlobID: "v1", Tier: Tier1}))
	review := func(kind, origin string) *PermissionState {
		p, err := s.ArtifactPermissions(ctx, 1, id, origin, kind)
		require.NoError(t, err)
		require.NotEmpty(t, p.Revision)
		return p
	}
	before := review("site", site)
	_, err := s.ArtifactPermissions(ctx, 2, id, site, "site")
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, s.ApprovePermission(ctx, 2, id, "site", site, before.Revision), ErrNotFound)
	require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, "site", "https://other.test", before.Revision), ErrSetupConflict)
	require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, "clipboard", "", review("downloads", "").Revision), ErrSetupConflict)

	require.NoError(t, s.SetOriginDecision(ctx, 1, id, site, DecisionBlock, "user"))
	require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, "site", site, before.Revision), ErrSetupConflict)
	require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, "site", site, review("site", site).Revision), ErrSetupConflict)
	relay := review("relay", "")
	require.NoError(t, s.SetOriginDecision(ctx, 1, id, "https://other.test", DecisionAllow, "user"))
	require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, "relay", "", relay.Revision), ErrSetupConflict)
	require.NoError(t, s.ApprovePermission(ctx, 1, id, "relay", "", review("relay", "").Revision))
	require.True(t, review("relay", "").RelayAllowed)
	require.NoError(t, s.SetRelayGrant(ctx, 1, id, RelayGrant{}))
	revoked := review("relay", "")
	require.Equal(t, "denied", revoked.RelayDecision)
	require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, "relay", "", revoked.Revision), ErrSetupConflict)

	for _, change := range []map[string]any{{"agent_state_private": true}, {"share_state_mode": "shared"}, {"network_unrestricted": true}, {"links_approved": true}} {
		card := review("camera", "")
		require.NoError(t, s.UpdateArtifact(ctx, 1, id, change))
		require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, "camera", "", card.Revision), ErrSetupConflict)
	}
	card := review("camera", "")
	_, err = s.CommitVersion(ctx, 1, id, VersionChange{BodyBlobID: strPtr("v2"), ExpectedSourceRevision: &card.Artifact.SourceRevision})
	require.NoError(t, err)
	require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, "camera", "", card.Revision), ErrSetupConflict)
	card = review("camera", "")
	require.NoError(t, s.ApprovePermission(ctx, 1, id, "camera", "", card.Revision))
	require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, "camera", "", card.Revision), ErrSetupConflict)
	after := review("camera", "")
	require.True(t, after.Artifact.CameraApproved)
	require.False(t, after.Artifact.MicrophoneApproved)
	require.False(t, after.Artifact.InferenceApproved)
	require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, "", "", ""), ErrSetupConflict)
	for _, kind := range []string{"network_unrestricted", "agent_state_private", "inference", "owner_id"} {
		require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, kind, "", review(kind, "").Revision), ErrSetupConflict)
	}
}

// Keep routine inspection independent of the size of saved data and
// bound the first page even with a long allowlist. Only an actual owner
// decision needs a digest of the full access snapshot.
func BenchmarkArtifactPermissions(b *testing.B) {
	for _, count := range []int{0, 1000} {
		s, err := OpenSQLite(filepath.Join(b.TempDir(), "access.db"))
		require.NoError(b, err)
		b.Cleanup(func() { s.Close() })
		ctx := b.Context()
		sites := make([]string, count)
		for i := range sites {
			sites[i] = fmt.Sprintf("https://%04d.example", i)
		}
		require.NoError(b, s.PutArtifact(ctx, &Artifact{ID: "app", OwnerID: 1, Title: "App", SourceBlobID: "v1", Tier: Tier1, NetworkAllowlist: sites}))
		require.NoError(b, s.SetState(ctx, 1, "app", 1, "saved", strings.Repeat("x", 1<<20)))
		for _, mode := range []string{"page", "site", "review"} {
			b.Run(fmt.Sprintf("%s/%d", mode, count), func(b *testing.B) {
				site, review := "https://new.example", ""
				switch mode {
				case "page":
					site = ""
				case "review":
					review = "site"
				}
				for b.Loop() {
					if _, err := s.ArtifactPermissions(ctx, 1, "app", site, review); err != nil {
						b.Fatal(err)
					}
					if mode == "page" {
						if _, err := s.PermissionSites(ctx, 1, "app", PermissionSiteQuery{}); err != nil {
							b.Fatal(err)
						}
					}
				}
			})
		}
	}
}

func TestPermissionReviewBindsDeclarationAndPreservesOtherSites(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const id = "app"
	const site = "https://new.example"
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: id, OwnerID: 1, Title: "Demo", SourceBlobID: "v1", Tier: Tier1}))
	for i := range PermissionPageSize + 3 {
		require.NoError(t, s.SetOriginDecision(ctx, 1, id, fmt.Sprintf("https://%02d.example", i), DecisionAllow, "user"))
	}
	require.NoError(t, s.SetOriginDecision(ctx, 1, id, "https://blocked.example", DecisionBlock, "user"))
	p, err := s.ArtifactPermissions(ctx, 1, id, site, "site")
	require.NoError(t, err)
	_, err = s.CommitVersion(ctx, 1, id, VersionChange{CheckOnly: true, ExpectedSourceRevision: &p.Artifact.SourceRevision, Setup: setupFixture()})
	require.NoError(t, err)
	require.ErrorIs(t, s.ApprovePermission(ctx, 1, id, "site", site, p.Revision), ErrSetupConflict)
	p, err = s.ArtifactPermissions(ctx, 1, id, site, "site")
	require.NoError(t, err)
	require.NoError(t, s.ApprovePermission(ctx, 1, id, "site", site, p.Revision))
	decisions, err := s.PermissionSites(ctx, 1, id, PermissionSiteQuery{})
	require.NoError(t, err)
	require.Len(t, decisions, PermissionPageSize+1)
	require.Equal(t, DecisionAllow, decisions[0].Decision)
	after := decisions[PermissionPageSize-1].Origin
	next, err := s.PermissionSites(ctx, 1, id, PermissionSiteQuery{After: after})
	require.NoError(t, err)
	require.Len(t, next, 5)
	require.Equal(t, decisions[PermissionPageSize], next[0])
	require.Equal(t, PermissionSite{Origin: "https://example.test"}, next[3])
	require.Equal(t, PermissionSite{Origin: site, Decision: DecisionAllow}, next[4])
	// Insertion before a page boundary must not duplicate or skip the
	// next origin. Only later decisions can affect the next page.
	require.NoError(t, s.SetOriginDecision(ctx, 1, id, "https://00-a.example", DecisionAllow, "user"))
	reloaded, err := s.PermissionSites(ctx, 1, id, PermissionSiteQuery{After: after})
	require.NoError(t, err)
	require.Equal(t, next, reloaded)
	// Approval must not duplicate the entry also declared by the source.
	require.NoError(t, s.SetOriginDecision(ctx, 1, id, "https://example.test", DecisionAllow, "user"))
	next, err = s.PermissionSites(ctx, 1, id, PermissionSiteQuery{After: after})
	require.NoError(t, err)
	require.Len(t, next, 5)
	require.Equal(t, PermissionSite{Origin: "https://example.test", Decision: DecisionAllow}, next[3])
	foreign, err := s.PermissionSites(ctx, 2, id, PermissionSiteQuery{})
	require.NoError(t, err)
	require.Empty(t, foreign)
}

// A large current setup can include sites already approved. Exercise
// deduplication on later pages as well as the first result.
func BenchmarkPermissionSites(b *testing.B) {
	for _, count := range []int{100, 1000, 10000} {
		s, err := OpenSQLite(filepath.Join(b.TempDir(), "sites.db"))
		require.NoError(b, err)
		b.Cleanup(func() { s.Close() })
		ctx := b.Context()
		sites := make([]string, count)
		for i := range sites {
			sites[i] = fmt.Sprintf("https://%05d.example", i)
		}
		require.NoError(b, s.PutArtifact(ctx, &Artifact{ID: "app", OwnerID: 1, Title: "App", SourceBlobID: "v1", Tier: Tier1, NetworkAllowlist: sites[:count/2]}))
		require.NoError(b, s.UpdateArtifact(ctx, 1, "app", map[string]any{"network_unrestricted": true}))
		rev := ContentRevision("v1")
		_, err = s.CommitVersion(ctx, 1, "app", VersionChange{CheckOnly: true, ExpectedSourceRevision: &rev,
			Setup: &ArtifactSetup{Agent: "Library builder", Sites: sites}})
		require.NoError(b, err)
		// This site is scanned but has no individual grant. Any site
		// covers direct access while a relay grant still needs review.
		b.Run(fmt.Sprintf("declared-%d/exact-any-site", count), func(b *testing.B) {
			for b.Loop() {
				p, err := s.ArtifactPermissions(ctx, 1, "app", sites[count-1], "")
				if err != nil || !p.Artifact.NetworkUnrestricted || !p.SiteDeclared || p.SiteDecision != "" {
					b.Fatalf("incorrect exact origin lookup: %v", err)
				}
			}
		})
		for _, offset := range []int{0, count / 2} {
			after := ""
			if offset > 0 {
				after = sites[offset-1]
			}
			b.Run(fmt.Sprintf("declared-%d/offset-%d", count, offset), func(b *testing.B) {
				for b.Loop() {
					got, err := s.PermissionSites(ctx, 1, "app", PermissionSiteQuery{After: after})
					if err != nil || len(got) != PermissionPageSize+1 || got[0].Origin != sites[offset] {
						b.Fatalf("incorrect permission page: %v (%d entries)", err, len(got))
					}
				}
			})
		}
	}
}

func TestPermissionSitesFollowCurrentSetupAcrossUpgrade(t *testing.T) {
	ctx := t.Context()
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 76)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	old := &SQLiteStore{db: db, reads: db}
	const id = "app"
	const site = "https://example.test"
	require.NoError(t, old.PutArtifact(ctx, &Artifact{
		ID: id, OwnerID: alice, Title: "Demo", SourceBlobID: "v1", Tier: Tier1, InitialSetup: setupFixture(),
	}))
	require.NoError(t, old.SetOriginDecision(ctx, alice, id, site, DecisionBlock, "user"))
	require.NoError(t, db.Close())

	s, err := OpenSQLite(path)
	require.NoError(t, err)
	defer s.Close()
	check := func(expected ...PermissionSite) {
		t.Helper()
		sites, err := s.PermissionSites(ctx, alice, id, PermissionSiteQuery{})
		require.NoError(t, err)
		require.Equal(t, expected, sites)
	}
	check(PermissionSite{Origin: site, Decision: DecisionBlock})
	p, err := s.ArtifactPermissions(ctx, alice, id, site, "")
	require.NoError(t, err)
	require.True(t, p.SiteDeclared && p.AIDeclared)
	require.Equal(t, setupFixture().Connections, p.SetupConnections)
	const service = "https://service.example"
	query := PermissionSiteQuery{SetupID: p.SetupID, ServiceSites: []string{site, service}}
	rows, err := s.PermissionSites(ctx, alice, id, query)
	require.NoError(t, err)
	require.Equal(t, []PermissionSite{{Origin: site, Decision: DecisionBlock}, {Origin: service}}, rows)
	query.After = site
	rows, err = s.PermissionSites(ctx, alice, id, query)
	require.NoError(t, err)
	require.Equal(t, []PermissionSite{{Origin: service}}, rows)
	rows, err = s.PermissionSites(ctx, 2, id, query)
	require.NoError(t, err)
	require.Empty(t, rows)
	rev := ContentRevision("v1")
	const other = "https://new.example"
	_, err = s.CommitVersion(ctx, alice, id, VersionChange{
		CheckOnly: true, ExpectedSourceRevision: &rev,
		Setup: &ArtifactSetup{Agent: "Builder", Sites: []string{other}},
	})
	require.NoError(t, err)
	check(PermissionSite{Origin: other})
	rows, err = s.PermissionSites(ctx, alice, id, query)
	require.NoError(t, err)
	require.Equal(t, []PermissionSite{{Origin: other}}, rows, "the service belonged to the previous setup")
	p, err = s.ArtifactPermissions(ctx, alice, id, site, "")
	require.NoError(t, err)
	require.False(t, p.SiteDeclared || p.AIDeclared)
	require.Empty(t, p.SetupConnections)
	require.Equal(t, DecisionBlock, p.SiteDecision, "replacing setup must not change stored decisions")
	_, err = s.CommitVersion(ctx, alice, id, VersionChange{ExpectedSourceRevision: &rev, BodyBlobID: strPtr("v2")})
	require.NoError(t, err)
	check()
	var remaining int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT count(*) FROM artifact_setup_sites").Scan(&remaining))
	require.Zero(t, remaining, "retiring the declaration removes the projection")
}
