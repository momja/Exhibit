package statefeed

import (
	"testing"
)

func pending(s *Subscription) bool {
	select {
	case <-s.C:
		return true
	default:
		return false
	}
}

func TestPublishReachesOnlyTheMatchingPrincipalAndArtifact(t *testing.T) {
	b := New()
	owner := b.Subscribe("a1", 1)
	defer owner.Close()
	recipient := b.Subscribe("a1", 2)
	defer recipient.Close()
	other := b.Subscribe("a2", 1)
	defer other.Close()

	b.Publish("a1", 1)

	if !pending(owner) {
		t.Fatal("owner subscription missed a change to its own rows")
	}
	if pending(recipient) {
		t.Fatal("a recipient on their own rows learned about the owner's write")
	}
	if pending(other) {
		t.Fatal("a subscription on another artifact was notified")
	}
}

func TestNotificationsCoalesceWithoutBlocking(t *testing.T) {
	b := New()
	s := b.Subscribe("a1", 1)
	defer s.Close()
	for range 100 {
		b.Publish("a1", 1) // would deadlock if Publish blocked on a full channel
	}
	if !pending(s) {
		t.Fatal("expected one pending notification")
	}
	if pending(s) {
		t.Fatal("notifications did not coalesce into one")
	}
}

func TestSetPrincipalFollowsAModeChange(t *testing.T) {
	b := New()
	s := b.Subscribe("a1", 2)
	defer s.Close()
	s.SetPrincipal(1) // the owner switched the artifact to shared data
	b.Publish("a1", 2)
	if pending(s) {
		t.Fatal("still following the old principal")
	}
	b.Publish("a1", 1)
	if !pending(s) {
		t.Fatal("not following the new principal")
	}
}

func TestCloseDetachesAndIsIdempotent(t *testing.T) {
	b := New()
	s := b.Subscribe("a1", 1)
	if got := b.Subscribers("a1"); got != 1 {
		t.Fatalf("subscribers = %d, want 1", got)
	}
	s.Close()
	s.Close()
	if got := b.Subscribers("a1"); got != 0 {
		t.Fatalf("subscribers after close = %d, want 0", got)
	}
	b.Publish("a1", 1)
	if pending(s) {
		t.Fatal("a closed subscription was notified")
	}
}
