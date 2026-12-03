package agent

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// settledAttachment returns the session state a settled turn leaves behind:
// retention has moved past the settlement's cursor, and the durable rows that
// cover it are paired with the settlement's sequence.
func settledAttachment(t *testing.T, session *Session, since uint64) TranscriptSnapshot {
	t.Helper()
	snapshot := TranscriptSnapshot{
		Messages: []TranscriptMessage{
			{Role: "user", Text: "Settled prompt"},
			{Role: "assistant", Text: "Settled reply"},
		},
		Since: since,
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	session.settledTranscript = snapshot
	return snapshot
}

// trimReplay publishes enough records that retention drops everything before
// oldest, which is the state in which a cursor can be unreplayable.
func trimReplay(t *testing.T, session *Session, oldest uint64) {
	t.Helper()
	// A subscription reports the first retained sequence, so publish until the
	// backlog has to shed exactly the opening records.
	for sequence := uint64(1); sequence <= maxBacklog+oldest-1; sequence++ {
		session.broadcast([]byte(`{"type":"queue_update"}`))
	}
	_, unsubscribe, got := session.Subscribe()
	unsubscribe()
	require.Equal(t, oldest, got)
}

// The attachment prefix and the replay it is paired with are decided when the
// stream is opened, not when the ticket was minted: a turn can settle, and
// retention pass the ticket's cursor, between those two requests. Whichever
// moment that is, the page must be able to resume from the pair it is given.
func TestAttachedStreamPairsPrefixWithItsReplay(t *testing.T) {
	const oldest uint64 = 5
	settled := []TranscriptMessage{
		{Role: "user", Text: "Settled prompt"},
		{Role: "assistant", Text: "Settled reply"},
	}
	tests := []struct {
		name     string
		attached bool
		since    uint64
		settleAt uint64
		want     uint64
		why      string
	}{
		{
			name: "settlement between the ticket and the stream", attached: true,
			since: 0, settleAt: 4, want: 4,
			why: "the settlement covers every record the ticket's cursor lost",
		},
		{
			name: "settlement leaves part of the hole", attached: true,
			since: 0, settleAt: 3, want: 3,
			why: "the page gets the rows that survive; the rest is still reported as a gap",
		},
		{
			name: "nothing settled since the ticket", attached: true,
			since: 0, settleAt: 0, want: 0,
			why: "a starting transcript cannot cover live records, so the gap is the honest answer",
		},
		{
			name: "settlement at the cursor adds nothing", attached: true,
			since: 3, settleAt: 3, want: 0,
			why: "the page's own prefix already reaches the settlement",
		},
		{
			name: "replay still bridges the ticket's cursor", attached: true,
			since: oldest - 1, settleAt: 4, want: 0,
			why: "no record was lost, so replay keeps the live-only rows a transcript omits",
		},
		{
			name: "an owner reconnect never replaces its rows", attached: false,
			since: 0, settleAt: 4, want: 0,
			why: "local echo and open blocks belong to the page, not to a transcript",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := newDetachedSession(t, "artifact")
			trimReplay(t, session, oldest)
			var want TranscriptSnapshot
			if test.settleAt != 0 {
				want = settledAttachment(t, session, test.settleAt)
			}

			events, unsubscribe, gotOldest, prefix := session.SubscribeFrom(test.since, test.attached)
			defer unsubscribe()
			require.Equal(t, oldest, gotOldest, "the replay boundary is reported with the prefix")
			assert.Equal(t, test.want, prefix.Since, test.why)
			if test.want == 0 {
				assert.Empty(t, prefix.Messages)
			} else {
				assert.Equal(t, want.Messages, prefix.Messages)
				assert.Equal(t, settled, prefix.Messages)
			}

			// Whatever the prefix says it covers, the first replayed record is
			// the one the caller was told about: the pair describes one moment.
			select {
			case event := <-events:
				assert.Equal(t, gotOldest, event.Sequence)
			case <-time.After(time.Second):
				t.Fatal("a subscription replays the retained records")
			}
		})
	}
}

func TestAttachedStreamRefusesAPrefixWithoutRoom(t *testing.T) {
	session := newDetachedSession(t, "artifact")
	settledAttachment(t, session, 4)
	trimReplay(t, session, 5)

	// Four subscribers is the session's limit. The refused one gets no prefix,
	// so it cannot install rows it will never be replayed into.
	for i := 0; i < maxSubscribers; i++ {
		_, unsubscribe, oldest, _ := session.SubscribeFrom(0, false)
		require.NotZero(t, oldest)
		defer unsubscribe()
	}
	events, unsubscribe, oldest, prefix := session.SubscribeFrom(0, true)
	defer unsubscribe()
	_, open := <-events
	assert.False(t, open)
	assert.Zero(t, oldest)
	assert.Zero(t, prefix.Since)
}
