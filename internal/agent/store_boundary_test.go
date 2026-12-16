package agent

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"
)

// The manager needs transcript and usage persistence only. Embedding a wider
// store interface would silently give it access to unrelated operations.
func TestAgentStoreMethodSet(t *testing.T) {
	typ := reflect.TypeFor[agentStore]()
	names := make([]string, typ.NumMethod())
	for i := range names {
		names[i] = typ.Method(i).Name
	}
	require.ElementsMatch(t, []string{
		"SaveTranscript", "GetTranscript", "RecordAgentUsage",
		"OwnerAgentSpend", "SessionAgentSpend", "InstanceAgentSpend",
	}, names)
}
