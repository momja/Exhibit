package api

import (
	"context"
	"encoding/hex"
	"testing"

	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Open pages and frames hold values derived from the server secret, so the
// rename must not change how they are derived (Exh-i55c). The expected values
// were produced by the code from before it. Never regenerate them with the
// current code.
func TestDerivedValuesSurviveTheRename(t *testing.T) {
	ctx := context.Background()
	box, err := secrets.Load("fixed-server-secret", "")
	require.NoError(t, err)
	cfg := newTestRouter(t).cfg
	cfg.Secrets, cfg.Connections, cfg.ConnectionPolicy = box, nil, nil
	ro := NewRouter(cfg)

	connections := cfg.Store.(*store.SQLiteStore)

	// A granted connection gives the artifact a render policy.
	rec := &store.ConnectionRecord{
		ID: "5e11ae75-7aec-4918-ac5f-6eca7723c875", OwnerID: 1, Name: "Saved before the rename", Provider: "api-key", Kind: "native",
		RecipeJSON:      `{"origins":["https://api.example.test"],"header":"X-Api-Key","scheme":"","sensitivity":"personal","daily_limit":0,"cache_seconds":0}`,
		EncryptedSecret: "exhibit-connection-v1:iD4P3rqyVQE8QnS58oNns0qyYVzKOXYUvoOFAH0SaxIJi3ZdPeMWbB2c7Zwqemi/PCDWf2HQvKay7CbYpvPdUZ2xStK5Qg==",
	}
	require.NoError(t, connections.CreateConnection(ctx, rec, -1))
	require.NoError(t, cfg.Store.PutArtifact(ctx, &store.Artifact{ID: "fixed-artifact", OwnerID: 1, Title: "Fixed", SourceBlobID: "fixed-blob", Tier: store.Tier1}))
	require.NoError(t, connections.PutConnectionGrant(ctx, store.ConnectionGrantRecord{ArtifactID: "fixed-artifact", ConnectionID: rec.ID, ViewerID: 1}))

	fingerprint, protected, err := ro.renderDocumentPolicy(ctx, 1, "fixed-artifact")
	require.NoError(t, err)
	require.True(t, protected)
	key := ro.relayRuntime.policyKey
	assert.Equal(t, "zGyuNvYbsMdpbbrq8J_jInIeFiJWL3v-C26m-FHoCzE", ro.tokens.ArtifactChannel("fixed-artifact", 1), "artifact channel")
	assert.Equal(t, "9ed85338203763ce619f73a287abf80a4c958d087be22de11dec1d6e330483eb", hex.EncodeToString(key[:]), "relay policy key")
	assert.Equal(t, "c373f3cfef630728e9e6d3263c508ebc9cbe686966d593bc5b5205f806b7f0ef", fingerprint, "render policy fingerprint")
}
