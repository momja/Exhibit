package store

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// av-4wyq. Deleting an account has to erase everything this instance holds for
// the person, and "everything" is a property of the schema rather than of
// anybody's memory of it. So the tests here are written against the schema as
// it actually is at runtime: one walks every table SQLite reports and refuses
// to pass until each has been accounted for, and the other seeds a row in each
// of those tables and requires it to be gone afterwards.
//
// The two halves matter separately. The walk is what fails when the schema
// grows a table nobody thought about — the failure mode this operation cannot
// afford, because leftover rows are invisible and the person who asked is gone.
// The seeding is what stops the walk's emptiness assertions from passing
// vacuously: a table nothing was ever written to is empty for the wrong reason.

// deletedArtifact is the id of the artifact seeded for the account under test.
//
// The residue queries below name it literally rather than joining through
// `artifacts`, and that is the whole trick of this file. `SELECT … WHERE
// artifact_id IN (SELECT id FROM artifacts WHERE owner_id = ?)` reports zero
// after deletion no matter what is in the table, because the artifact row it
// joins through is gone too — it would assert nothing at all.
const deletedArtifact = "member-artifact"

// accountTable declares, for one table in the schema, how DeleteAccount
// reaches the rows an account owns in it.
//
// Every table needs a row here, including the ones that hold nothing personal:
// the point is that somebody states the answer once, in public, rather than
// that the answer is usually "nothing to do".
type accountTable struct {
	// reach is how the rows go: deleted by DeleteAccount's own statements, by
	// an ON DELETE CASCADE it relies on, by a trigger, or not at all.
	reach string
	// why is the sentence a reviewer needs — in particular for `none`, where
	// the claim is that the table holds nothing belonging to a person.
	why string
	// residue counts the rows still belonging to the deleted account. ?1 is
	// its user id. Empty only for `none`, where there is nothing to count.
	residue string
}

const (
	reachExplicit = "deleted by DeleteAccount"
	reachCascade  = "ON DELETE CASCADE from a row DeleteAccount deletes"
	reachTrigger  = "an AFTER DELETE trigger on the row DeleteAccount deletes"
	reachNone     = "holds nothing belonging to an account"
	reachRetained = "retained until external account cleanup is complete"
)

var accountTables = map[string]accountTable{
	"artifact_setup_sites":     {reachCascade, "declared sites belong to the current artifact setup", "SELECT COUNT(*) FROM artifact_setup_sites WHERE artifact_id = '" + deletedArtifact + "'"},
	"artifact_setups":          {reachCascade, "current declaration belongs to the artifact", "SELECT COUNT(*) FROM artifact_setups WHERE artifact_id = '" + deletedArtifact + "'"},
	"artifact_setup_decisions": {reachCascade, "owner review decisions belong to the artifact", "SELECT COUNT(*) FROM artifact_setup_decisions WHERE artifact_id = '" + deletedArtifact + "'"},
	"artifact_action_policy":   {reachCascade, "cascades from the owner's artifact", "SELECT COUNT(*) FROM artifact_action_policy WHERE artifact_id = '" + deletedArtifact + "'"},
	"artifact_action_heads":    {reachTrigger, "user deletion removes private heads and artifact deletion cascades", "SELECT COUNT(*) FROM artifact_action_heads WHERE user_id = ?1 OR artifact_id = '" + deletedArtifact + "'"},
	"artifact_action_receipts": {reachCascade, "receipts cascade from the principal's revision row", "SELECT COUNT(*) FROM artifact_action_receipts WHERE user_id = ?1 OR artifact_id = '" + deletedArtifact + "'"},
	"connector_proposals":      {reachCascade, "public API setup proposals and decisions cascade from the owner's artifacts", "SELECT COUNT(*) FROM connector_proposals WHERE artifact_id = '" + deletedArtifact + "' OR owner_id = ?1"},
	"artifact_preferences":     {reachTrigger, "the user-delete trigger erases viewer preferences, including on received files; preferences for a deleted artifact also cascade from artifacts(id)", "SELECT COUNT(*) FROM artifact_preferences WHERE viewer_id = ?1 OR artifact_id = '" + deletedArtifact + "'"},
	"mobile_devices":           {reachTrigger, "mobile_account_delete revokes every device", "SELECT count(*) FROM mobile_devices WHERE owner_id=?1"},
	"mobile_tokens":            {reachCascade, "each credential belongs to a device", "SELECT count(*) FROM mobile_tokens WHERE device_id='deleted-device' AND ?1>0"},
	"mobile_pairing":           {reachNone, "operator-only digest for an unclaimed legacy instance, cleared at first account creation", ""},
	"state_generations":        {reachTrigger, "state_account_deleted removes progress on shared tools as well", "SELECT COUNT(*) FROM state_generations WHERE user_id=?1 OR artifact_id='" + deletedArtifact + "'"},
	"home_bindings":            {reachCascade, "deleted with either the device or artifact", "SELECT count(*) FROM home_bindings WHERE device_id='deleted-device' AND ?1>0"},
	"home_receipts":            {reachCascade, "deleted with the device binding", "SELECT count(*) FROM home_receipts WHERE binding_id='gone' AND ?1>0"},
	"pending_vendor_connections": {reachRetained,
		"durable remote revocation work survives unexpected erasure; API deletion drains it first, and maintenance retries without retaining library payloads", ""},
	"hosted_account_deletions": {reachRetained,
		"identity fences and durable provider-deletion work survive erasure; no library payload is retained", ""},
	"artifact_relay_grants":       {reachTrigger, "relay_account_delete erases viewer consent, including on another owner's artifact", "SELECT COUNT(*) FROM artifact_relay_grants WHERE viewer_id = ?1"},
	"artifact_inference_consents": {reachTrigger, "artifact_inference_consents_account_delete erases the viewer's AI spend consents, including on another owner's artifact; the artifact's own rows cascade", "SELECT COUNT(*) FROM artifact_inference_consents WHERE viewer_id = ?1"},
	"relay_activity":              {reachTrigger, "relay_account_delete erases the viewer's request metadata", "SELECT COUNT(*) FROM relay_activity WHERE viewer_id = ?1"},
	"relay_schedules":             {reachTrigger, "relay_account_delete erases the viewer's scheduled fetches", "SELECT COUNT(*) FROM relay_schedules WHERE viewer_id = ?1"},
	"users": {reachExplicit, "the account itself, and the guard that may refuse the whole operation",
		"SELECT COUNT(*) FROM users WHERE id = ?1"},
	"artifacts": {reachExplicit, "the library, by owner_id — and the row every cascade below hangs from",
		"SELECT COUNT(*) FROM artifacts WHERE owner_id = ?1"},
	"tags": {reachExplicit, "owner-scoped and reached by no cascade; nothing about an artifact owns a tag",
		"SELECT COUNT(*) FROM tags WHERE owner_id = ?1"},
	"collections": {reachExplicit, "owner-scoped and reached by no cascade, for the same reason as tags",
		"SELECT COUNT(*) FROM collections WHERE owner_id = ?1"},
	"agent_grants": {reachExplicit, "owner-issued library credentials, removed explicitly because no users FK exists on no-login instances",
		"SELECT COUNT(*) FROM agent_grants WHERE owner_id = ?1"},
	"owner_library_look": {reachExplicit, "the owner's library-default look, removed explicitly because no-login owners have no users row to cascade from",
		"SELECT COUNT(*) FROM owner_library_look WHERE owner_id = ?1"},
	"agent_keys": {reachExplicit, "the sealed BYO provider key, owner-scoped and reached by no cascade",
		"SELECT COUNT(*) FROM agent_keys WHERE owner_id = ?1"},
	"connections": {reachExplicit, "encrypted external account credentials belong to their viewer, independently of artifacts",
		"SELECT COUNT(*) FROM connections WHERE owner_id = ?1"},
	"artifact_connection_grants": {reachExplicit, "viewer grants are deleted explicitly; artifact and connection cascades revoke remaining grants",
		"SELECT COUNT(*) FROM artifact_connection_grants WHERE viewer_id = ?1 OR artifact_id = '" + deletedArtifact + "'"},
	"artifact_connection_data_policies": {reachExplicit, "retained data restrictions survive credential deletion but are erased with their viewer account or artifact",
		"SELECT COUNT(*) FROM artifact_connection_data_policies WHERE viewer_id = ?1 OR artifact_id = '" + deletedArtifact + "'"},
	"vendor_usage": {reachNone, "anonymous per-engine/provider/day cost totals hold no user or connection identity and retain spent usage after account deletion", ""},
	"connection_usage": {reachCascade, "connection deletion erases its durable provider quota accounting",
		"SELECT COUNT(*) FROM connection_usage WHERE connection_id = 'member-connection'"},
	"connection_cache": {reachCascade, "connection deletion erases cached encrypted provider data",
		"SELECT COUNT(*) FROM connection_cache WHERE connection_id = 'member-connection'"},
	"artifact_connection_requests": {reachCascade, "pending trusted UI connection prompts cascade from their owner's artifacts",
		"SELECT COUNT(*) FROM artifact_connection_requests WHERE artifact_id = '" + deletedArtifact + "' OR owner_id = ?1"},
	// Not owner-scoped, and deliberately so (av-fw1b): a recorded length is a
	// fact about bytes, and one blob id can be named by rows belonging to
	// several owners once assets are shared (av-20fk). DeleteAccount collects
	// the account's blob ids inside its transaction and drops the lengths of
	// those that nothing references any more — which is why the residue is
	// counted by blob id here rather than by user.
	"blob_sizes": {reachExplicit,
		"the recorded length of each blob the account's rows named, dropped for the ids left unreferenced",
		"SELECT COUNT(*) FROM blob_sizes WHERE blob_id IN ('member-body', 'member-widget', 'member-asset-blob', 'member-attachment-blob')"},

	"artifact_tags": {reachCascade, "cascades from artifacts(id)",
		"SELECT COUNT(*) FROM artifact_tags WHERE artifact_id = '" + deletedArtifact + "'"},
	"artifact_collections": {reachCascade, "cascades from artifacts(id)",
		"SELECT COUNT(*) FROM artifact_collections WHERE artifact_id = '" + deletedArtifact + "'"},
	"artifact_network_origins": {reachCascade, "cascades from artifacts(id)",
		"SELECT COUNT(*) FROM artifact_network_origins WHERE artifact_id = '" + deletedArtifact + "'"},
	"agent_transcripts": {reachCascade, "cascades from artifacts(id)",
		"SELECT COUNT(*) FROM agent_transcripts WHERE artifact_id = '" + deletedArtifact + "'"},
	"agent_transcript_theme_choices": {reachCascade, "cascades from artifacts(id)",
		"SELECT COUNT(*) FROM agent_transcript_theme_choices WHERE artifact_id = '" + deletedArtifact + "'"},
	"agent_attachments": {reachCascade,
		"private conversation uploads cascade from artifacts(id); DeleteAccount collects their blob ids from blob_references before deleting",
		"SELECT COUNT(*) FROM agent_attachments WHERE artifact_id = '" + deletedArtifact + "'"},
	"agent_attachment_turns": {reachCascade,
		"ordered attachment turn records cascade from artifacts(id)",
		"SELECT COUNT(*) FROM agent_attachment_turns WHERE artifact_id = '" + deletedArtifact + "'"},
	"agent_attachment_bindings": {reachCascade,
		"attachment bindings cascade from their turn and artifact rows",
		"SELECT COUNT(*) FROM agent_attachment_bindings WHERE artifact_id = '" + deletedArtifact + "'"},
	"artifact_version_assets": {reachCascade, "cascades from artifact_versions; retained payloads are included in blob_references",
		"SELECT COUNT(*) FROM artifact_version_assets WHERE artifact_id = '" + deletedArtifact + "'"},
	"artifact_versions": {reachCascade,
		"cascades from artifacts(id) — and DeleteArtifact and DeleteAccount read every version's blob ids " +
			"out first, since an older version's body is named by no other row",
		"SELECT COUNT(*) FROM artifact_versions WHERE artifact_id = '" + deletedArtifact + "'"},
	"artifact_assets": {reachCascade,
		"cascades from artifacts(id) — and DeleteArtifact reads the blob ids out first, " +
			"because once these rows are gone nothing names those bytes (av-20fk)",
		"SELECT COUNT(*) FROM artifact_assets WHERE artifact_id = '" + deletedArtifact + "'"},
	// Two cascades reach this table, and the second one is the reason a grant
	// carries a real foreign key (av-lrae). artifacts(id) revokes every share
	// *of* the deleted account's library at once — the capability URLs and the
	// grants alike. users(id) revokes every grant *held by* the deleted
	// account, which is a row on somebody else's artifact and therefore the
	// second place a person's data lives outside their own library. Only
	// artifact_state's trigger otherwise reaches that far.
	"share_links": {reachCascade, "cascades from artifacts(id) for the links of this library",
		"SELECT COUNT(*) FROM share_links WHERE artifact_id = '" + deletedArtifact + "'"},
	"share_grants": {reachCascade,
		"cascades from artifacts(id) for the shares of this library, and from users(id) for the " +
			"grants this person held on somebody else's artifact",
		"SELECT COUNT(*) FROM share_grants WHERE artifact_id = '" + deletedArtifact + "' OR recipient_id = ?1"},
	"sessions": {reachCascade,
		"cascades from users(id), which is what signs the account out everywhere rather than in one browser",
		"SELECT COUNT(*) FROM sessions WHERE user_id = ?1"},
	"artifact_state_writes": {reachTrigger,
		"migration 076's artifact_state_writes_user_delete on users, like artifact_state, including receipts on another owner's artifact; " +
			"receipts for a deleted artifact also cascade from artifacts(id)",
		"SELECT COUNT(*) FROM artifact_state_writes WHERE user_id = ?1 OR artifact_id = '" + deletedArtifact + "'"},
	"artifact_state": {reachTrigger,
		"migration 014's artifact_state_user_delete on users — and it is the only thing that reaches " +
			"the rows this person wrote as a *viewer* of somebody else's artifact",
		"SELECT COUNT(*) FROM artifact_state WHERE user_id = ?1"},

	"artifacts_fts": {reachCascade,
		"the search index is kept in step by migration 010's artifacts_fts_delete trigger on artifacts",
		"SELECT COUNT(*) FROM artifacts_fts WHERE artifacts_fts MATCH 'membersearchtoken'"},
	// FTS5's own storage for the table above. It has no schema of ours and no
	// rows of anyone's; emptying it is what the index does when its entry goes.
	"artifacts_fts_data":    {reachNone, "fts5 internal storage for artifacts_fts", ""},
	"artifacts_fts_idx":     {reachNone, "fts5 internal storage for artifacts_fts", ""},
	"artifacts_fts_docsize": {reachNone, "fts5 internal storage for artifacts_fts", ""},
	"artifacts_fts_config":  {reachNone, "fts5 internal storage for artifacts_fts", ""},

	"goose_db_version": {reachNone, "the migration ledger — a property of the database, not of a person", ""},

	// A deleted public URL must never be rebound, even if an account/artifact
	// ID is reused later. This security ledger retains only opaque identities,
	// content addresses and MIME, not payloads, state, titles or source URLs.
	"asset_identities": {reachNone,
		"immutable public URL bindings survive deletion as security records; they retain no payload references", ""},

	// DeleteAccount writes here, and the reach is still `none`: a blob id
	// reaches this table only in the transaction that deleted the last row
	// naming it, which was also the last record of whose it was. What survives
	// the deletion is an id belonging to nobody, condemned in writing — and it
	// survives only until the caller's drain, or failing that the next
	// startup's, removes the bytes and the row (av-8gyd, blobqueue.go). An
	// account deletion that left this table empty would be the actual leak.
	"pending_blob_deletions": {reachNone,
		"ids of bytes already condemned, written as the rows naming them were deleted; the drain retires them", ""},

	// The usage ledger (av-2yws). It is accounting, and accounting that
	// self-shredded when the account left would not be accounting: the money
	// was spent whether or not the person is still here, and the operator's
	// own bills do not stop referencing it. Deliberately no owner cascade —
	// rows name the owner id they were attributed to and keep naming it.
	"agent_usage": {reachNone,
		"the spend ledger; the money was spent and the rows are accounting, not the person's data", ""},
}

// schemaTables is every table the live database reports, which is the only
// authority worth walking: a table added by a migration nobody re-read is
// exactly the case this file exists to catch.
func schemaTables(t *testing.T, s *SQLiteStore) []string {
	t.Helper()
	rows, err := s.db.QueryContext(context.Background(),
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	require.NoError(t, err)
	defer rows.Close()

	var names []string
	for rows.Next() {
		var n string
		require.NoError(t, rows.Scan(&n))
		names = append(names, n)
	}
	require.NoError(t, rows.Err())
	return names
}

// TestEveryTableIsAccountedForInAccountDeletion is av-4wyq's tripwire, and it
// is deliberately a walk of the whole schema rather than of the tables that
// happen to carry an `owner_id` column today. A column-name heuristic would
// wave through the next table that spells the same idea `account_id`, and
// waving one through is the failure this operation cannot afford: the rows are
// invisible, and the person who asked for them to go is no longer here to
// notice they did not.
//
// Adding a table therefore fails this test until someone writes down what
// deleting an account does about it — including "nothing, and here is why".
func TestEveryTableIsAccountedForInAccountDeletion(t *testing.T) {
	s := newTestStore(t)

	var undeclared []string
	for _, name := range schemaTables(t, s) {
		if _, ok := accountTables[name]; !ok {
			undeclared = append(undeclared, name)
		}
	}
	assert.Empty(t, undeclared,
		"a table with no row in accountTables (internal/store/sqlite_account_test.go) is a table "+
			"nobody has said what account deletion does about. Add one — reachExplicit if "+
			"DeleteAccount must delete it, reachCascade/reachTrigger if the schema already "+
			"does, reachRetained for durable external cleanup, or reachNone with the reason it holds nothing belonging to a person.")

	// And the reverse: a row for a table that no longer exists is a stale
	// claim, which is how a list stops describing the thing it walks.
	live := map[string]bool{}
	for _, name := range schemaTables(t, s) {
		live[name] = true
	}
	var stale []string
	for name := range accountTables {
		if !live[name] {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	assert.Empty(t, stale, "accountTables names a table the schema no longer has")
}

// accountFixture is an instance with two accounts: an admin (the instance's,
// so the account under test is never the last one that can administer it) and
// the member being deleted, holding one row in every table that can hold one.
type accountFixture struct {
	s      *SQLiteStore
	admin  *User
	member *User
}

// seedEverything writes one row for the member into every table accountTables
// gives a residue query for. Anything it misses is caught below, where each
// residue is required to be non-zero *before* the deletion — an emptiness
// assertion over a table nothing was written to proves nothing.
func seedEverything(t *testing.T, s *SQLiteStore) accountFixture {
	t.Helper()
	ctx := context.Background()

	admin, err := s.UpsertUser(ctx, "sub-admin", "admin@example.test")
	require.NoError(t, err)
	require.True(t, admin.IsAdmin, "the first account is the instance's admin")
	member, err := s.UpsertUser(ctx, "sub-member", "member@example.test")
	require.NoError(t, err)

	require.NoError(t, s.CreateSession(ctx, &Session{
		ID: "session-member", UserID: member.ID, ExpiresAt: time.Now().Add(time.Hour)}))

	// The title carries the token the artifacts_fts residue query matches on,
	// so the search index is asserted through the interface it is read by.
	require.NoError(t, s.PutArtifact(ctx, &Artifact{
		ID: deletedArtifact, OwnerID: member.ID, Title: "membersearchtoken tracker",
		SourceBlobID: "member-body", WidgetBlobID: "member-widget", Tier: Tier1,
		InitialSetup: &ArtifactSetup{Agent: "Builder", AI: &SetupAI{Reason: "Summarize."}, Sites: []string{"https://example.test"}},
	}))
	setup, err := s.GetArtifactSetup(ctx, member.ID, deletedArtifact)
	require.NoError(t, err)
	require.NotNil(t, setup)
	require.NoError(t, s.ApplyArtifactSetup(ctx, member.ID, deletedArtifact, setup.ID, SetupChoice{
		ExpectedAccessRevision: setup.AccessRevision, Decisions: map[string]string{"ai": "deferred"},
	}))

	require.NoError(t, s.SetArtifactStarred(ctx, ViewerID(member.ID), deletedArtifact, true))
	require.NoError(t, s.RecordArtifactOpened(ctx, ViewerID(member.ID), deletedArtifact))

	_, err = s.CreateAgentGrant(ctx, member.ID, "External agent", "", "member-token-digest")
	require.NoError(t, err)
	require.NoError(t, s.SetLibraryLook(ctx, OwnerID(member.ID), LookStudio))

	tag := &Tag{ID: "member-tag", OwnerID: member.ID, Name: "fitness"}
	require.NoError(t, s.CreateTag(ctx, tag))
	require.NoError(t, s.AddArtifactTag(ctx, member.ID, deletedArtifact, tag.ID))

	col := &Collection{ID: "member-collection", OwnerID: member.ID, Name: "Health"}
	require.NoError(t, s.CreateCollection(ctx, col))
	require.NoError(t, s.AddArtifactToCollection(ctx, member.ID, deletedArtifact, col.ID))

	require.NoError(t, s.SetOriginDecision(ctx, member.ID, deletedArtifact,
		"https://api.example.test", "allow", "user"))
	_, createdLinkErr := s.CreateAnonymousLink(ctx, member.ID, deletedArtifact)
	require.NoError(t, createdLinkErr)
	// A grant held on another owner's artifact must disappear with the user,
	// even though that artifact survives account deletion (Exh-grj9).
	require.NoError(t, s.PutArtifact(ctx, &Artifact{
		ID: "grant-source", OwnerID: admin.ID, Title: "Granted", SourceBlobID: "grant-source-body", Tier: Tier1,
	}))
	_, grantErr := s.CreateGrant(ctx, admin.ID, "grant-source", member.ID)
	require.NoError(t, grantErr)
	require.NoError(t, s.SetRelayGrant(ctx, member.ID, deletedArtifact, RelayGrant{Allowed: true}))
	require.NoError(t, s.SetInferenceConsent(ctx, ViewerID(member.ID), "grant-source", true))
	require.NoError(t, s.RecordRelayActivity(ctx, member.ID, deletedArtifact, RelayActivity{Origin: "https://api.example.test", Method: "GET", Status: 200, Bytes: 10}))
	require.NoError(t, s.PutRelaySchedule(ctx, RelaySchedule{ID: "member-refresh", ViewerID: member.ID, ArtifactID: deletedArtifact, URL: "https://api.example.test/accounts", StateKey: "accounts", IntervalSeconds: 86400, NextRunAt: time.Now().Unix(), Enabled: true}, 10))
	require.NoError(t, s.SetState(ctx, OwnerID(member.ID), deletedArtifact, ViewerID(member.ID), "runs", "12"))
	runs, twelve, thirteen := "runs", "12", "13"
	require.NoError(t, s.CompareStateAsViewer(ctx, ViewerID(member.ID), deletedArtifact,
		StateEdit{Key: &runs, Value: &thirteen, Expected: &StateMatch{Value: &twelve}, Write: "member-edit"}))
	// And one on a surviving artifact, which only the trigger on users reaches.
	require.NoError(t, s.CompareStateAsViewer(ctx, ViewerID(member.ID), "grant-source",
		StateEdit{Key: &runs, Value: &twelve, Expected: &StateMatch{}, Write: "member-shared-edit"}))
	// Exercise both cascades, including a private row on a surviving artifact.
	for _, entry := range []struct {
		id, blob string
		owner    int64
	}{
		{deletedArtifact, "member-body", member.ID}, {"grant-source", "grant-source-body", admin.ID},
	} {
		target := ActionTarget{ArtifactID: entry.id, SourceRevision: ContentRevision(entry.blob), Version: 1, Viewer: ViewerID(member.ID), Key: "checked"}
		require.NoError(t, s.SetActionPolicy(ctx, entry.owner, entry.id, target.SourceRevision, ActionPolicy{SourceRevision: target.SourceRevision}))
		snap, err := s.ReadAction(ctx, target, "op")
		require.NoError(t, err)
		_, err = s.CommitAction(ctx, target, ActionCommit{Version: snap.Version, OperationID: "op", Fingerprint: "hash", RecordID: "test", Value: "[]"})
		require.NoError(t, err)
	}
	require.NoError(t, s.SetAgentKey(ctx, &AgentKey{OwnerID: member.ID, Provider: "anthropic", KeyCiphertext: "sealed"}))
	require.NoError(t, s.CreateConnection(ctx, &ConnectionRecord{ID: "member-connection", OwnerID: member.ID, Name: "member account", Provider: "bearer", Kind: "native", RecipeJSON: `{"origins":["https://api.example.test"]}`, EncryptedSecret: "sealed"}, -1))
	require.NoError(t, s.PutConnectionGrant(ctx, ConnectionGrantRecord{ArtifactID: deletedArtifact, ConnectionID: "member-connection", ViewerID: member.ID}))
	require.NoError(t, s.ReserveConnectionRequest(ctx, "member-connection", 24, time.Now()))
	require.NoError(t, s.PutConnectionCache(ctx, "member-connection", "hash", "sealed", time.Now(), time.Now().Add(time.Hour)))
	_, err = s.CreateConnectorProposal(ctx, &ConnectorProposalRecord{ID: "member-proposal", OwnerID: member.ID, ArtifactID: deletedArtifact, Name: "Weather", Origin: "https://api.weather.com", Auth: "api-key", Header: "X-Api-Key", Reason: "Show weather"}, verifyProposalFixture)
	require.NoError(t, err)
	_, err = s.RequestArtifactConnection(ctx, member.ID, deletedArtifact, "basic", "Read my accounts")
	require.NoError(t, err)
	require.NoError(t, s.SetTranscriptThemeChoices(ctx, member.ID, deletedArtifact, "sess-1", "Theme", `[{"token":"token-1","look":"grove"}]`))
	require.NoError(t, s.StageAttachments(ctx, member.ID, deletedArtifact, "sess-1", []NewAttachment{{
		ID: "member-attachment", Name: "member-note.txt", MIMEType: "text/plain", Size: 17, BlobID: "member-attachment-blob",
	}}, time.Now().Add(time.Hour)))
	attachmentFile := `{"type":"message","id":"u-member","message":{"role":"user","content":"read this"}}
{"type":"custom","customType":"exhibit_attachments","data":{"anchor":"u-member","turn_id":"turn-member","attachments":[{"id":"member-attachment","name":"member-note.txt","mime_type":"text/plain","size":17}],"inherited":false}}
`
	require.NoError(t, s.SaveTranscript(ctx, member.ID, Transcript{ArtifactID: deletedArtifact, SessionID: "sess-1", SessionFile: attachmentFile}))
	// The recorded lengths of the two blobs the artifact above names, so the
	// blob_sizes residue is asserted against rows that were really there.
	require.NoError(t, s.RecordBlobSize(ctx, "member-body", 4096))
	require.NoError(t, s.RecordBlobSize(ctx, "member-widget", 512))
	require.NoError(t, s.RecordBlobSize(ctx, "member-asset-blob", 1048576))
	require.NoError(t, s.RecordBlobSize(ctx, "member-attachment-blob", 17))

	// One out-of-line asset (av-20fk), so deleting the account is proved to
	// take the rows that name this person's vendored payloads with it.
	_, err = s.ReplaceArtifactAssets(ctx, member.ID, deletedArtifact, "member-generation",
		[]ArtifactAsset{{
			ID:          "member-asset",
			SourceURL:   "https://cdn.example.test/app.wasm",
			BlobID:      "member-asset-blob",
			ContentType: "application/wasm",
			SizeBytes:   4,
		}})
	require.NoError(t, err)

	_, err = s.CommitVersion(ctx, member.ID, deletedArtifact, VersionChange{})
	require.NoError(t, err)

	_, err = s.db.ExecContext(ctx, `INSERT INTO mobile_devices VALUES ('deleted-device',?, 'https://test',0,'iPhone',0,0,100,1);
 INSERT INTO home_bindings VALUES ('gone','deleted-device','member-artifact',1,'scope',1);
 INSERT INTO home_receipts VALUES ('gone',1,'operation',X'02',1,100);
 INSERT INTO mobile_tokens VALUES (X'01',X'02','deleted-device','app',10,20)`, member.ID)
	require.NoError(t, err)
	return accountFixture{s: s, admin: admin, member: member}
}

func countRows(t *testing.T, s *SQLiteStore, query string, userID int64) int {
	t.Helper()
	var n int
	require.NoError(t, s.db.QueryRowContext(context.Background(), query, userID).Scan(&n))
	return n
}

// TestDeleteAccountLeavesNoRowOfTheAccountBehind is the tripwire's other half:
// the declarations above are executable, and this runs them. Every table that
// claims to hold rows for an account is required to hold one before the
// deletion and none after, so neither half of the pair can be satisfied by an
// accident.
func TestDeleteAccountLeavesNoRowOfTheAccountBehind(t *testing.T) {
	fx := seedEverything(t, newTestStore(t))
	ctx := context.Background()

	for name, tbl := range accountTables {
		if tbl.residue == "" {
			continue
		}
		require.NotZero(t, countRows(t, fx.s, tbl.residue, fx.member.ID),
			"%s was never seeded, so finding it empty afterwards would prove nothing "+
				"(seedEverything must write a row for every table with a residue query)", name)
	}

	blobIDs, err := fx.s.DeleteAccount(ctx, fx.member.ID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"member-body", "member-widget", "member-asset-blob", "member-attachment-blob"}, blobIDs,
		"the caller is handed every blob id it must now delete, collected before the rows naming them went — "+
			"including the vendored payloads (av-20fk) and private conversation attachments, which are the "+
			"bytes nothing could name afterwards")

	for name, tbl := range accountTables {
		if tbl.residue == "" {
			continue
		}
		assert.Zero(t, countRows(t, fx.s, tbl.residue, fx.member.ID),
			"%s still holds rows for the deleted account — reach: %s (%s)", name, tbl.reach, tbl.why)
	}
}

// The one place a person's data lives outside their own library (av-q0ub):
// state they wrote as a *viewer* of somebody else's artifact. Nothing about
// deleting their artifacts reaches it; migration 014's AFTER DELETE trigger on
// users is what does, which is why it is asserted here rather than assumed.
func TestDeleteAccountTakesStateWrittenOnAnotherAccountsArtifact(t *testing.T) {
	fx := seedEverything(t, newTestStore(t))
	ctx := context.Background()

	require.NoError(t, fx.s.PutArtifact(ctx, &Artifact{
		ID: "admin-artifact", OwnerID: fx.admin.ID, Title: "Shared", SourceBlobID: "admin-body", Tier: Tier1}))
	owner := OwnerID(fx.admin.ID)
	require.NoError(t, fx.s.SetState(ctx, owner, "admin-artifact", ViewerID(fx.member.ID), "k", "the member's"))
	require.NoError(t, fx.s.SetState(ctx, owner, "admin-artifact", ViewerID(fx.admin.ID), "k", "the admin's"))

	_, err := fx.s.DeleteAccount(ctx, fx.member.ID)
	require.NoError(t, err)

	theirs, err := fx.s.GetState(ctx, owner, "admin-artifact", ViewerID(fx.member.ID))
	require.NoError(t, err)
	assert.Empty(t, theirs, "the deleted viewer's rows go, even on an artifact they did not own")

	survived, err := fx.s.GetState(ctx, owner, "admin-artifact", ViewerID(fx.admin.ID))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"k": "the admin's"}, survived,
		"and the artifact owner's own state on the same artifact is untouched")
}

// The non-vacuity control for every emptiness assertion above: another
// account's rows are in the same tables, and none of them moved.
func TestDeleteAccountTouchesNoOtherAccount(t *testing.T) {
	fx := seedEverything(t, newTestStore(t))
	ctx := context.Background()

	require.NoError(t, fx.s.PutArtifact(ctx, &Artifact{
		ID: "admin-artifact", OwnerID: fx.admin.ID, Title: "Theirs", SourceBlobID: "admin-body", Tier: Tier1}))
	require.NoError(t, fx.s.CreateTag(ctx, &Tag{ID: "admin-tag", OwnerID: fx.admin.ID, Name: "theirs"}))
	createdLink, createdLinkErr := fx.s.CreateAnonymousLink(ctx, fx.admin.ID, "admin-artifact")
	require.NoError(t, createdLinkErr)
	require.NoError(t, fx.s.CreateSession(ctx, &Session{
		ID: "session-admin", UserID: fx.admin.ID, ExpiresAt: time.Now().Add(time.Hour)}))

	_, err := fx.s.DeleteAccount(ctx, fx.member.ID)
	require.NoError(t, err)

	a, err := fx.s.GetArtifact(ctx, fx.admin.ID, "admin-artifact")
	require.NoError(t, err)
	assert.NotNil(t, a)
	tags, err := fx.s.ListTags(ctx, fx.admin.ID)
	require.NoError(t, err)
	assert.Len(t, tags, 1)
	sh, err := fx.s.GetShare(ctx, fx.admin.ID, createdLink.ID)
	require.NoError(t, err)
	assert.NotNil(t, sh, "somebody else's share link still resolves")
	_, err = fx.s.GetSession(ctx, "session-admin")
	assert.NoError(t, err, "and their browser is still signed in")
}

// The same refusal SetUserAdmin and SetUserDisabled give, applied to the
// stronger act: demoting the last enabled admin leaves an instance nobody can
// administer, and deleting them leaves that plus no row to promote back.
func TestDeleteAccountRefusesTheLastEnabledAdmin(t *testing.T) {
	fx := seedEverything(t, newTestStore(t))
	ctx := context.Background()

	_, err := fx.s.DeleteAccount(ctx, fx.admin.ID)
	require.ErrorIs(t, err, ErrLastAdmin)

	// A refusal writes nothing — not the users row, and not the member's
	// library, which the same transaction would otherwise have taken with it.
	still, err := fx.s.GetUser(ctx, fx.admin.ID)
	require.NoError(t, err)
	assert.NotNil(t, still)
	a, err := fx.s.GetArtifact(ctx, fx.member.ID, deletedArtifact)
	require.NoError(t, err)
	assert.NotNil(t, a)

	// A second enabled admin is the whole difference: with one, the same call
	// succeeds.
	require.NoError(t, fx.s.SetUserAdmin(ctx, fx.member.ID, true))
	_, err = fx.s.DeleteAccount(ctx, fx.admin.ID)
	require.NoError(t, err)

	// And a disabled admin is not a way back in, so it does not satisfy the
	// guard either.
	last, err := fx.s.GetUser(ctx, fx.member.ID)
	require.NoError(t, err)
	require.True(t, last.IsAdmin)
	_, err = fx.s.DeleteAccount(ctx, last.ID)
	require.ErrorIs(t, err, ErrLastAdmin, "the instance would be left with nobody able to sign in and administer it")
}

func TestDeleteAccountReportsAMissingAccount(t *testing.T) {
	s := newTestStore(t)
	_, err := s.DeleteAccount(context.Background(), 404)
	assert.ErrorIs(t, err, ErrNotFound)
}

// The confirmation's numbers. Shares are counted across the whole library
// rather than per artifact, because the sentence they appear in is about
// people holding links, not about artifacts.
func TestGetAccountSummaryCountsWhatDeletionWouldDestroy(t *testing.T) {
	fx := seedEverything(t, newTestStore(t))
	ctx := context.Background()

	sum, err := fx.s.GetAccountSummary(ctx, fx.member.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), sum.Artifacts)
	assert.Equal(t, int64(1), sum.Shares)

	// A second share of one artifact has to be a *grant* now: the anonymous
	// link is singular (av-lrae) and seedEverything already minted it. That is
	// the more interesting count anyway — the sentence this number appears in
	// is about people who will lose their access.
	_, createdGrantErr := fx.s.CreateGrant(ctx, fx.member.ID, deletedArtifact, fx.admin.ID)
	require.NoError(t, createdGrantErr)
	sum, err = fx.s.GetAccountSummary(ctx, fx.member.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(2), sum.Shares)

	// Another account's library is not in the count.
	require.NoError(t, fx.s.PutArtifact(ctx, &Artifact{
		ID: "admin-artifact", OwnerID: fx.admin.ID, Title: "Theirs", SourceBlobID: "admin-body", Tier: Tier1}))
	_, createdLinkErr := fx.s.CreateAnonymousLink(ctx, fx.admin.ID, "admin-artifact")
	require.NoError(t, createdLinkErr)
	sum, err = fx.s.GetAccountSummary(ctx, fx.member.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), sum.Artifacts)
	assert.Equal(t, int64(2), sum.Shares)

	// The admin also owns the fixture artifact granting access to the member.
	sum, err = fx.s.GetAccountSummary(ctx, fx.admin.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(2), sum.Artifacts)
	assert.Equal(t, int64(2), sum.Shares)

	// An account with nothing counts zero rather than failing, even when both
	// share tables contain rows belonging to other accounts.
	empty, err := fx.s.UpsertUser(ctx, "sub-empty", "empty@example.test")
	require.NoError(t, err)
	sum, err = fx.s.GetAccountSummary(ctx, empty.ID)
	require.NoError(t, err)
	assert.Equal(t, AccountSummary{}, sum)
}
