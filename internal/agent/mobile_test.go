package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestMobileObserverDoesNotStreamRawPiData(t *testing.T) {
	o := newMobileObserver("phone", nil)
	send := func(line string) { o.observe([]byte(line)) }
	send(`{"type":"agent_start"}`)
	send(`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"private note"}}`)
	send(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Hello "}}`)
	send(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"world"}}`)
	require.Equal(t, "Hello world", o.chat.Partial)
	send(`{"type":"message_end","message":{"role":"assistant","provider":"private key","content":[{"type":"text","text":"Hello world"},{"type":"toolCall","name":"set_home_widget","arguments":{"body":"private body"}}]}}`)
	send(`{"type":"tool_execution_end","isError":true,"result":{"errorMessage":"private diagnostic","renderUrl":"private location"}}`)
	send(`{"type":"message_end","message":{"role":"toolResult","content":[{"type":"text","text":"private result"}]}}`)
	send(`{"type":"jigsmith_guard_blocked","message":"private reason"}`)
	send(`{"type":"agent_settled"}`)
	require.Equal(t, "blocked", o.chat.Phase)
	require.Equal(t, "", o.chat.Partial)
	require.Len(t, o.chat.Messages, 2)
	require.True(t, o.chat.Messages[1].Failed)
	data, err := json.Marshal(o.chat)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private")
	require.NotContains(t, string(data), "tool_execution")
	require.Nil(t, newMobileObserver("", nil))
}

func TestMobileObserverBoundsAndReplaces(t *testing.T) {
	o := newMobileObserver("app", nil)
	for range 500 {
		o.add(TranscriptMessage{Role: "assistant", Text: strings.Repeat("水🍏", 3000)})
	}
	require.True(t, o.chat.Omitted)
	require.Less(t, len(o.chat.Messages), 7)
	for _, m := range o.chat.Messages {
		require.True(t, utf8.ValidString(m.Text))
	}
	before := o.chat.Revision
	o.wake = make(chan struct{})
	wake := o.wake
	o.observe([]byte(`{"type":"jigsmith_home_widget_saved","artifactId":"untrusted"}`))
	require.Greater(t, o.chat.Revision, before)
	require.Empty(t, o.chat.ArtifactID)
	require.Equal(t, uint64(1), o.chat.HomeSaved)
	select {
	case <-wake:
	default:
		t.Fatal("snapshot reader did not wake")
	}
}
