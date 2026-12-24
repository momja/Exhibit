package api

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// Exh-3qkq: the page names each edit and keeps the name when it resends one
// whose response it lost. The same name is accepted again; another edit with
// the same value and the same, now stale, predecessor is still a conflict.
func TestStateEditResentByName(t *testing.T) {
	r := newTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Water", "body": "<p>water</p>"})
	put := func(write string, expected *string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]any{
			"key": "count", "value": "4", "write": write,
			"expected": store.StateMatch{Value: expected},
		})
		require.NoError(t, err)
		req := httptest.NewRequest("PUT", "/api/artifacts/"+id+"/state", bytes.NewReader(body))
		req.Header.Set("Authorization", authHeader())
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Jigsmith-State-Match", "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	require.Equal(t, 204, doJSON(t, r, "PUT", "/api/artifacts/"+id+"/state", map[string]string{"key": "count", "value": "3"}).Code)
	three := "3"
	require.Equal(t, 204, put("phone-1", &three).Code)
	require.Equal(t, 204, put("phone-1", &three).Code, "a resend of the same edit")
	w := put("laptop-1", &three)
	require.Equal(t, 409, w.Code, "another edit that saves the same value")
	require.Contains(t, w.Body.String(), "state_changed")

	require.Equal(t, 400, put(strings.Repeat("x", 65), &three).Code)
}
