package agentscope

import (
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIssuedTokensAreDistinctAndResolveToTheirScope(t *testing.T) {
	reg := NewRegistry()

	a, err := reg.Issue(1, "artifact-a", "")
	require.NoError(t, err)
	b, err := reg.Issue(1, "artifact-b", "")
	require.NoError(t, err)

	assert.NotEqual(t, a.Token(), b.Token())
	assert.True(t, strings.HasPrefix(a.Token(), "exagent_"))
	assert.Equal(t, "artifact-a", reg.Resolve(a.Token()).Scope().ArtifactID)
	assert.Equal(t, "artifact-b", reg.Resolve(b.Token()).Scope().ArtifactID)
}

func TestUnknownAndEmptyTokensResolveToNothing(t *testing.T) {
	reg := NewRegistry()
	g, err := reg.Issue(1, "artifact-a", "")
	require.NoError(t, err)

	assert.Nil(t, reg.Resolve(""))
	assert.Nil(t, reg.Resolve("exagent_not-a-real-token"))

	// Same length as a real issued token, differing content — exercises the
	// constant-time compare path rather than the length-mismatch short-circuit.
	sameLength := "exagent_" + strings.Repeat("0", len(g.Token())-len("exagent_"))
	require.Len(t, sameLength, len(g.Token()))
	require.NotEqual(t, g.Token(), sameLength)
	assert.Nil(t, reg.Resolve(sameLength))
}

// A create-mode grant binds once. The scope only ever narrows, so a session
// cannot walk from artifact to artifact by creating more of them.
func TestBindArtifactOnlyNarrows(t *testing.T) {
	reg := NewRegistry()
	g, err := reg.Issue(1, "", "")
	require.NoError(t, err)
	require.Empty(t, g.Scope().ArtifactID)

	g.BindArtifact("")
	assert.Empty(t, g.Scope().ArtifactID, "an empty id is not a binding")

	g.BindArtifact("first")
	g.BindArtifact("second")
	assert.Equal(t, "first", g.Scope().ArtifactID)
	assert.False(t, g.Scope().Modify, "creating an artifact cannot add browser tools")
}

func TestOnlyBrowserEditsHaveModifyTools(t *testing.T) {
	reg := NewRegistry()
	for _, tc := range []struct {
		document, device string
		modify           bool
	}{
		{"", "", true},
		{Gallery, "", false},
		{Home, "", false},
		{ThemeSource, "", false},
		{"", "native", false},
	} {
		g, err := reg.IssueSession(1, "artifact-a", "session", tc.document, tc.device)
		require.NoError(t, err)
		assert.Equal(t, tc.modify, g.Scope().Modify, tc)
	}
	assert.False(t, Persisted(1, "external", "client").Scope().Modify)
}

// A grant issued for an artifact is already bound and cannot be rebound.
func TestBoundGrantIgnoresRebinding(t *testing.T) {
	reg := NewRegistry()
	g, err := reg.Issue(1, "artifact-a", "")
	require.NoError(t, err)

	g.BindArtifact("artifact-b")
	assert.Equal(t, "artifact-a", g.Scope().ArtifactID)
}

// A credential must not outlive the session it belongs to.
func TestRevokeRetiresTheToken(t *testing.T) {
	reg := NewRegistry()
	g, err := reg.Issue(1, "artifact-a", "")
	require.NoError(t, err)
	require.NotNil(t, reg.Resolve(g.Token()))

	reg.Revoke(g)
	assert.Nil(t, reg.Resolve(g.Token()))
	reg.Revoke(g)   // idempotent: kill() and finish() both call it
	reg.Revoke(nil) // and a nil grant is not a panic
}

// The API middleware resolves a scope on every request while a create handler
// may be binding one; both run concurrently under -race.
func TestGrantIsSafeForConcurrentUse(t *testing.T) {
	reg := NewRegistry()
	g, err := reg.Issue(1, "", "")
	require.NoError(t, err)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); g.BindArtifact("artifact-a") }()
		go func() { defer wg.Done(); reg.Resolve(g.Token()).Scope() }()
	}
	wg.Wait()
	assert.Equal(t, "artifact-a", g.Scope().ArtifactID)
}

func TestPersistedLibraryGrant(t *testing.T) {
	token, digest, err := NewPersistedToken()
	require.NoError(t, err)
	require.True(t, IsPersistedToken(token))
	require.Len(t, token, len("exgrant_")+64)
	require.Len(t, digest, 64)
	require.Equal(t, digest, PersistedTokenDigest(token))
	other, otherDigest, err := NewPersistedToken()
	require.NoError(t, err)
	require.NotEqual(t, token, other)
	require.NotEqual(t, digest, otherDigest)
	g := Persisted(42, "grant-id", "My agent")
	require.Equal(t, Scope{OwnerID: 42, Library: true}, g.Scope())
	require.Equal(t, "grant:grant-id", g.SessionID())
	require.Equal(t, "My agent", g.Prompt())
	g.BindArtifact("created-artifact")
	require.Equal(t, Scope{OwnerID: 42, Library: true}, g.Scope())
	require.Empty(t, g.Token(), "resolved grants never retain the bearer")
}

// A choice made while the artifact's setting is read is the rule from then on,
// whatever the setting changed to meanwhile (Exh-uf6a).
func TestAChoiceMadeWhileTheSettingIsReadWins(t *testing.T) {
	g, err := NewRegistry().Issue(1, "artifact-a", "session-1")
	require.NoError(t, err)
	private, err := g.StatePrivate(func() (bool, error) {
		g.SetStatePrivate(true) // pinned while the setting is read,
		return false, nil       // which then allowed access
	})
	require.NoError(t, err)
	assert.True(t, private)

	private, err = g.StatePrivate(func() (bool, error) { return false, nil })
	require.NoError(t, err)
	assert.True(t, private, "and holds after")
}
