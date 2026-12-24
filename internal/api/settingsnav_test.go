package api

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The permissions row value, most important first: open access, then
// awaiting sites, then whatever is actually allowed, and "Asks first" only
// when nothing at all is allowed. The cases live in one shared table
// (testdata/permissions-cases.json) that the page script's mirror test
// (edit.permissions.test.mjs) also reads, so the server-rendered value
// and the live draft value cannot drift into different answers.
func TestPermissionsValueComposesAllowedEverything(t *testing.T) {
	data, err := os.ReadFile("testdata/permissions-cases.json")
	require.NoError(t, err)
	var cases []struct {
		Name         string   `json:"name"`
		Unrestricted bool     `json:"unrestricted"`
		Sites        int      `json:"sites"`
		Awaiting     int      `json:"awaiting"`
		Features     []string `json:"features"`
		AI           bool     `json:"ai"`
		Private      bool     `json:"private"`
		Value        string   `json:"value"`
		Attention    bool     `json:"attention"`
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	require.NotEmpty(t, cases)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			value, attention := permissionsValue(messages.EnglishUS, tc.Unrestricted, tc.Sites, tc.Awaiting, len(tc.Features), tc.AI, tc.Private)
			assert.Equal(t, tc.Value, value)
			assert.Equal(t, tc.Attention, attention)
		})
	}
}
