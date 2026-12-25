package connectors

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func proposalSpec() APIProposalSpec {
	return APIProposalSpec{Name: "Weather", Origin: "https://api.weather.com", Auth: "api-key", Header: "X-API-Key", Reason: "Read your weather observations"}
}

func TestValidateAPIProposal(t *testing.T) {
	spec := proposalSpec()
	spec.Origin = "https://API.Weather.COM.:0443"
	spec.Name = " Weather "
	spec.Header = "x-api-key"
	got, err := ValidateAPIProposal(spec)
	require.NoError(t, err)
	assert.Equal(t, "Weather", got.Name)
	assert.Equal(t, "https://api.weather.com", got.Origin)
	assert.Equal(t, "X-Api-Key", got.Header)

	for _, origin := range []string{
		"http://api.weather.com", "https://api.weather.com/", "https://api.weather.com/data", "https://api.weather.com/%2f",
		"https://user:password@api.weather.com", "https://api.weather.com?key=private", "https://api.weather.com?", "https://api.weather.com#", "https://api.weather.com#fragment",
		"https://127.0.0.1", "https://10.0.0.1", "https://8.8.8.8", "https://[::1]", "https://[2606:4700:4700::1111]",
		"https://127.1", "https://2130706433", "https://0x7f.0.0.1", "https://0177.0.0.1", "https://foo.123",
		"https://localhost", "https://api.localhost", "https://database", "https://db.internal", "https://db.local", "https://db.home.arpa", "https://service.onion", "https://api.example.test",
		"https://-bad.weather.com", "https://bad-.weather.com", "https://bad_name.weather.com", "https://api.weather.com:", " https://api.weather.com", "https://*.weather.com",
	} {
		t.Run(origin, func(t *testing.T) {
			bad := proposalSpec()
			bad.Origin = origin
			_, err := ValidateAPIProposal(bad)
			assert.ErrorIs(t, err, ErrInvalid)
		})
	}
	for _, header := range []string{"Cookie", "Host", "Proxy-Authorization", "Sec-Fetch-Site", "X-Forwarded-For", "X-Key\r\nBad", strings.Repeat("A", 101)} {
		bad := proposalSpec()
		bad.Header = header
		_, err := ValidateAPIProposal(bad)
		assert.ErrorIs(t, err, ErrInvalid, header)
	}
	spec = proposalSpec()
	spec.Auth, spec.Header = "bearer", ""
	got, err = ValidateAPIProposal(spec)
	require.NoError(t, err)
	assert.Equal(t, "Authorization", got.Header)
	spec.Header = "X-Api-Key"
	_, err = ValidateAPIProposal(spec)
	assert.ErrorIs(t, err, ErrInvalid)
	for _, auth := range []string{"basic", "oauth", "Bearer", "", "header-template"} {
		spec = proposalSpec()
		spec.Auth = auth
		_, err = ValidateAPIProposal(spec)
		assert.ErrorIs(t, err, ErrInvalid)
	}
	spec = proposalSpec()
	spec.Reason = "reason\x00control"
	_, err = ValidateAPIProposal(spec)
	assert.ErrorIs(t, err, ErrInvalid)
}

func TestAPIProposalPrivateApprovalAndDurableRetry(t *testing.T) {
	s, path := testService(t)
	ctx := context.Background()
	p, err := s.ProposeAPI(ctx, 1, "app", proposalSpec())
	require.NoError(t, err)
	assert.Equal(t, "pending", p.State)
	assert.Empty(t, p.ConnectionID)
	const key = "private-weather-key-4532"
	for _, trustedOrigin := range []string{"", "https://evil.com", "https://api.weather.com/data", "https://API.weather.com"} {
		_, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, trustedOrigin, key, p.Review, UnlimitedLimits())
		assert.ErrorIs(t, err, ErrInvalid)
	}
	_, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, p.Spec.Origin, "sk-proj-wrong-service", p.Review, UnlimitedLimits())
	var mismatch *CredentialOriginError
	assert.ErrorAs(t, err, &mismatch)
	for _, secret := range []string{"", "   ", "key\r\nInjected: bad", "\x00bad", "\xffbad", strings.Repeat("x", 16385)} {
		_, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, p.Spec.Origin, secret, p.Review, UnlimitedLimits())
		assert.ErrorIs(t, err, ErrInvalid)
	}
	connections, err := s.List(ctx, 1)
	require.NoError(t, err)
	assert.Empty(t, connections)
	p, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, p.Spec.Origin, key, p.Review, UnlimitedLimits())
	require.NoError(t, err)
	assert.Equal(t, "approved", p.State)
	require.NotEmpty(t, p.ConnectionID)
	rec, err := s.cfg.Store.GetConnection(ctx, 1, p.ConnectionID)
	require.NoError(t, err)
	_, credential, err := s.readCredential(rec)
	require.NoError(t, err)
	assert.Equal(t, key, credential.Value)
	assert.NotContains(t, rec.EncryptedSecret, key)
	grants, err := s.cfg.Store.ListConnectionGrants(ctx, 1, "app")
	require.NoError(t, err)
	require.Len(t, grants, 1)
	assert.Equal(t, p.ConnectionID, grants[0].ConnectionID)
	a, err := s.cfg.Store.GetArtifact(ctx, 1, "app")
	require.NoError(t, err)
	assert.Equal(t, []string{p.Spec.Origin}, a.NetworkAllowlist)
	// A restarted service can deliver the recorded result without the key,
	// even when the pending agent interaction has not recorded its answer yet.
	s = New(s.cfg)
	retry, err := s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, "", "", p.Review, Limits{})
	require.NoError(t, err)
	assert.Equal(t, p, retry)
	deniedRetry, err := s.ResolveAPIProposal(ctx, 1, "app", p.ID, false, "", "", "", Limits{})
	require.NoError(t, err)
	assert.Equal(t, p, deniedRetry)
	encoded, err := json.Marshal(p)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), key)
	disk, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(disk), key)
}

func TestAPIProposalOwnerScopeAndDenialCannotBeReopened(t *testing.T) {
	s, _ := testService(t)
	ctx := context.Background()
	p, err := s.ProposeAPI(ctx, 1, "app", proposalSpec())
	require.NoError(t, err)
	for _, ownerID := range []int64{0, 2} {
		_, err := s.GetAPIProposal(ctx, ownerID, "app", p.ID)
		assert.ErrorIs(t, err, store.ErrNotFound)
		_, err = s.ResolveAPIProposal(ctx, ownerID, "app", p.ID, true, p.Spec.Origin, "private", p.Review, UnlimitedLimits())
		assert.ErrorIs(t, err, store.ErrNotFound)
		_, err = s.ProposeAPI(ctx, ownerID, "app", proposalSpec())
		assert.ErrorIs(t, err, store.ErrNotFound)
	}
	_, err = s.ResolveAPIProposal(ctx, 1, "other", p.ID, false, "", "", "", UnlimitedLimits())
	assert.ErrorIs(t, err, store.ErrNotFound)
	p, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, false, "", "", "", Limits{})
	require.NoError(t, err)
	assert.Equal(t, "denied", p.State)
	spec := proposalSpec()
	spec.Name, spec.Reason = "Repeated prompt", "Try again"
	spec.Origin, spec.Header = "https://API.WEATHER.COM:443", "x-api-key"
	repeat, err := s.ProposeAPI(ctx, 1, "app", spec)
	require.NoError(t, err)
	assert.Equal(t, p, repeat)
	repeat, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, p.Spec.Origin, "private", p.Review, UnlimitedLimits())
	require.NoError(t, err)
	assert.Equal(t, p, repeat)
	connections, err := s.List(ctx, 1)
	require.NoError(t, err)
	assert.Empty(t, connections)
	s.cfg.CustomEnabled = false
	_, err = s.ProposeAPI(ctx, 1, "app", proposalSpec())
	assert.ErrorIs(t, err, ErrDisabled)
	_, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, p.Spec.Origin, "private", p.Review, UnlimitedLimits())
	assert.ErrorIs(t, err, ErrDisabled)
}

func TestAPIProposalReusesConnectionWithoutReplacingKey(t *testing.T) {
	s, _ := testService(t)
	ctx := context.Background()
	spec := proposalSpec()
	spec.Auth, spec.Header = "bearer", ""
	p, err := s.ProposeAPI(ctx, 1, "app", spec)
	require.NoError(t, err)
	existing, err := s.Create(ctx, 1, CreateRequest{Name: "Already connected", Recipe: "api-key", Origin: p.Spec.Origin, Header: "authorization", Secret: "original-key"}, UnlimitedLimits())
	require.NoError(t, err)
	// The card asked for a key, so approving it cannot use an account saved since.
	_, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, p.Spec.Origin, "replacement-key", p.Review, UnlimitedLimits())
	require.ErrorIs(t, err, store.ErrProposalChanged)
	p, err = s.GetAPIProposal(ctx, 1, "app", p.ID)
	require.NoError(t, err)
	require.Equal(t, existing.ID, p.ConnectionID)
	p, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, p.Spec.Origin, "", p.Review, Limits{})
	require.NoError(t, err, "reuse does not consume connection quota")
	assert.Equal(t, existing.ID, p.ConnectionID)
	rec, err := s.cfg.Store.GetConnection(ctx, 1, existing.ID)
	require.NoError(t, err)
	_, credential, err := s.readCredential(rec)
	require.NoError(t, err)
	assert.Equal(t, "original-key", credential.Value)
	require.NoError(t, s.cfg.Store.PutArtifact(ctx, &store.Artifact{ID: "second", OwnerID: 1, Title: "Second", SourceBlobID: "body", Tier: store.Tier1}))
	other, err := s.ProposeAPI(ctx, 1, "second", spec)
	require.NoError(t, err)
	assert.Equal(t, "pending", other.State, "another artifact asks before using the account")
	assert.Equal(t, existing.ID, other.ConnectionID)
	other, err = s.ResolveAPIProposal(ctx, 1, "second", other.ID, true, other.Spec.Origin, "", other.Review, Limits{})
	require.NoError(t, err, "a saved account needs no key")
	assert.True(t, other.Linked)

	// Proposing again stays approved until the person unlinks, then asks.
	again, err := s.ProposeAPI(ctx, 1, "second", spec)
	require.NoError(t, err)
	assert.Equal(t, "approved", again.State)
	require.NoError(t, s.Ungrant(ctx, 1, "second", existing.ID))
	again, err = s.ProposeAPI(ctx, 1, "second", spec)
	require.NoError(t, err)
	assert.Equal(t, "pending", again.State)
	assert.Equal(t, other.ID, again.ID)
	_, err = s.Create(ctx, 1, CreateRequest{Name: "Duplicate", Recipe: "bearer", Origin: p.Spec.Origin, Secret: "another-key"}, UnlimitedLimits())
	assert.ErrorIs(t, err, store.ErrConnectionDuplicate)
}

func TestAPIProposalRequiresVerifiedAccountForReuse(t *testing.T) {
	s, _ := testService(t)
	ctx := t.Context()
	spec := proposalSpec()
	pending, err := s.ProposeAPI(ctx, 1, "app", spec)
	require.NoError(t, err)
	req := CreateRequest{Name: "Weather", Recipe: spec.Auth, Origin: spec.Origin, Header: spec.Header, Secret: "original"}
	account, err := s.Create(ctx, 1, req, UnlimitedLimits())
	require.NoError(t, err)
	for _, id := range []string{"approved", "new"} {
		require.NoError(t, s.cfg.Store.PutArtifact(ctx, &store.Artifact{ID: id, OwnerID: 1, Title: id, SourceBlobID: "body", Tier: store.Tier1}))
	}
	approved, err := s.ProposeAPI(ctx, 1, "approved", spec)
	require.NoError(t, err)
	approved, err = s.ResolveAPIProposal(ctx, 1, "approved", approved.ID, true, spec.Origin, "", approved.Review, Limits{})
	require.NoError(t, err)
	require.Equal(t, account.ID, approved.ConnectionID)
	row, err := s.cfg.Store.GetConnection(ctx, 1, account.ID)
	require.NoError(t, err)
	require.NoError(t, s.cfg.Store.UpdateConnectionSecret(ctx, 1, account.ID, credentialFormat+"unavailable"))

	// A new proposal, a pending approval and a replay must all stop before
	// reporting a broken account as ready, even with an active database row.
	_, err = s.ProposeAPI(ctx, 1, "new", spec)
	require.ErrorIs(t, err, ErrNeedsReconnect)
	_, err = s.ResolveAPIProposal(ctx, 1, "app", pending.ID, true, spec.Origin, "replacement", pending.Review, UnlimitedLimits())
	require.ErrorIs(t, err, ErrNeedsReconnect)
	unchanged, err := s.GetAPIProposal(ctx, 1, "app", pending.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", unchanged.State)
	require.Empty(t, unchanged.ConnectionID)
	_, err = s.GetAPIProposal(ctx, 1, "approved", approved.ID)
	require.ErrorIs(t, err, ErrNeedsReconnect)
	_, err = s.ProposeAPI(ctx, 1, "approved", spec)
	require.ErrorIs(t, err, ErrNeedsReconnect)
	_, err = s.Create(ctx, 1, req, UnlimitedLimits())
	require.ErrorIs(t, err, store.ErrConnectionDuplicate)

	require.NoError(t, s.cfg.Store.UpdateConnectionSecret(ctx, 1, account.ID, row.EncryptedSecret))
	repaired, err := s.GetAPIProposal(ctx, 1, "app", pending.ID)
	require.NoError(t, err)
	require.Equal(t, account.ID, repaired.ConnectionID)
	retry, err := s.ResolveAPIProposal(ctx, 1, "app", pending.ID, true, spec.Origin, "", repaired.Review, Limits{})
	require.NoError(t, err)
	require.Equal(t, account.ID, retry.ConnectionID)
}

func TestAPIProposalAndCreateIgnoreUnrelatedMalformedPolicy(t *testing.T) {
	s, path := testService(t)
	ctx := t.Context()
	broken, err := s.Create(ctx, 1, CreateRequest{Name: "Broken", Recipe: "bearer", Origin: "https://other.weather.com", Secret: "fixture"}, UnlimitedLimits())
	require.NoError(t, err)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.ExecContext(ctx, `UPDATE connections SET recipe_json='{' WHERE id=?`, broken.ID)
	require.NoError(t, err)
	spec := proposalSpec()
	good, err := s.Create(ctx, 1, CreateRequest{Name: spec.Name, Recipe: spec.Auth, Origin: spec.Origin, Header: spec.Header, Secret: "fixture"}, UnlimitedLimits())
	require.NoError(t, err)
	p, err := s.ProposeAPI(ctx, 1, "app", spec)
	require.NoError(t, err)
	require.Equal(t, "pending", p.State)
	require.Equal(t, good.ID, p.ConnectionID)
	spec.Origin = "https://another.weather.com"
	p, err = s.ProposeAPI(ctx, 1, "app", spec)
	require.NoError(t, err)
	require.Equal(t, "pending", p.State)
	p, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, spec.Origin, "fixture", p.Review, UnlimitedLimits())
	require.NoError(t, err)
	require.Equal(t, "approved", p.State)
	require.NotEqual(t, broken.ID, p.ConnectionID)
}

func TestAPIProposalConcurrentApprovalAndNormalCreate(t *testing.T) {
	s, _ := testService(t)
	ctx := context.Background()
	p, err := s.ProposeAPI(ctx, 1, "app", proposalSpec())
	require.NoError(t, err)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if i%2 == 0 {
				approved, err := s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, p.Spec.Origin, "proposal-key", p.Review, UnlimitedLimits())
				// Losing to the normal create asks for another review.
				if err != nil {
					assert.ErrorIs(t, err, store.ErrProposalChanged)
				} else {
					assert.Equal(t, "approved", approved.State)
				}
			} else {
				_, err := s.Create(ctx, 1, CreateRequest{Name: "Concurrent create", Recipe: "api-key", Origin: p.Spec.Origin, Header: p.Spec.Header, Secret: "normal-key"}, UnlimitedLimits())
				if err != nil {
					assert.ErrorIs(t, err, store.ErrConnectionDuplicate)
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()
	connections, err := s.List(ctx, 1)
	require.NoError(t, err)
	require.Len(t, connections, 1)
	final, err := s.GetAPIProposal(ctx, 1, "app", p.ID)
	require.NoError(t, err)
	if final.State == "pending" {
		final, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, p.Spec.Origin, "", final.Review, UnlimitedLimits())
		require.NoError(t, err)
	}
	assert.Equal(t, connections[0].ID, final.ConnectionID)
	rec, err := s.cfg.Store.GetConnection(ctx, 1, final.ConnectionID)
	require.NoError(t, err)
	_, credential, err := s.readCredential(rec)
	require.NoError(t, err)
	assert.Contains(t, []string{"normal-key", "proposal-key"}, credential.Value)
}

func TestAPIProposalRemovedConnectionIsNotReportedReady(t *testing.T) {
	s, _ := testService(t)
	ctx := context.Background()
	p, err := s.ProposeAPI(ctx, 1, "app", proposalSpec())
	require.NoError(t, err)
	p, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, true, p.Spec.Origin, "fake-private-key", p.Review, UnlimitedLimits())
	require.NoError(t, err)
	require.NoError(t, s.Revoke(ctx, 1, p.ConnectionID))
	p, err = s.ProposeAPI(ctx, 1, "app", proposalSpec())
	require.NoError(t, err)
	require.Equal(t, "disconnected", p.State)
	require.Empty(t, p.ConnectionID)
	p, err = s.ResolveAPIProposal(ctx, 1, "app", p.ID, false, "", "", "", UnlimitedLimits())
	require.NoError(t, err)
	require.Equal(t, "disconnected", p.State)
	connections, err := s.List(ctx, 1)
	require.NoError(t, err)
	require.Empty(t, connections)
	for _, field := range []string{"name", "reason"} {
		spec := proposalSpec()
		if field == "name" {
			spec.Name = "Trusted\u202eAPI"
		} else {
			spec.Reason = "Trust\u200bme"
		}
		_, err = ValidateAPIProposal(spec)
		require.ErrorIs(t, err, ErrInvalid)
	}
}
