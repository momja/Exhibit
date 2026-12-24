package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A script written before the rename saves the mock provider under its old
// IDs, and may later change the model while keeping the stored key (Exh-i55c).
func TestPutAgentKeyAcceptsTheOldMockIDs(t *testing.T) {
	r := newTestRouter(t)
	for _, key := range []string{"mock-key", ""} {
		w := doJSON(t, r, "PUT", "/api/agent/key", map[string]string{
			"provider": "exhibit-mock", "model": "exhibit-mock-1", "api_key": key,
		})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), `"jigsmith-mock"`)
		assert.Contains(t, w.Body.String(), `"jigsmith-mock-1"`)
	}
}
