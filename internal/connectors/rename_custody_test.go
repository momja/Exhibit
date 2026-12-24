package connectors

import (
	"testing"

	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The rename must not change anything that stored data depends on (Exh-i55c).
// These values were produced by the code from before it, with the server
// secret below. Never regenerate them with the current code.
func TestDataSealedBeforeTheRenameStillOpens(t *testing.T) {
	box, err := secrets.Load("fixed-server-secret", "")
	require.NoError(t, err)
	s := New(Config{Box: box})
	rec := &store.ConnectionRecord{
		ID: "5e11ae75-7aec-4918-ac5f-6eca7723c875", OwnerID: 1, Provider: "api-key", Kind: "native",
		RecipeJSON:      `{"origins":["https://api.example.test"],"header":"X-Api-Key","scheme":"","sensitivity":"personal","daily_limit":0,"cache_seconds":0}`,
		EncryptedSecret: "exhibit-connection-v1:iD4P3rqyVQE8QnS58oNns0qyYVzKOXYUvoOFAH0SaxIJi3ZdPeMWbB2c7Zwqemi/PCDWf2HQvKay7CbYpvPdUZ2xStK5Qg==",
	}

	_, saved, err := s.readCredential(rec)
	require.NoError(t, err)
	assert.Equal(t, "token-sealed-before-the-rename", saved.Value)

	plain, err := s.openCache(rec, "request-hash", "exhibit-connection-cache-v1:RfWPy84IIgvJ7UFeG9vFL2TiI46OQcmMM1TfYqCZnAn/GOMzKAIWEpEUMTNRfkUPnZFoxgZ+tysyw91pYqj/pFpyZwoOfikt/yDOY2OZV3uGuot9EbPUI6ahvKxZRyTpTyJslhTlhcaINEn9V6zIFC0SWXbI1NE6b7K0rwQNEodcTrDrW1wz9ed5z7wBcyUi31gTu5LbFvLNL3+yUq9UVp4Fmtg6DU1qQ37kQleSChUOPVPOA2pi4vV2tbcDokIzCtCmaLYJTutWSFlBxakFIZ4fiFb2nJVUp3E=")
	require.NoError(t, err)
	cached, err := decodeCachedResponse(plain)
	require.NoError(t, err)
	assert.Equal(t, "cached before the rename", string(cached.Body))
}
