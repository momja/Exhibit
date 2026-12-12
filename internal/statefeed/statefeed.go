// Package statefeed tells open artifact pages that saved data changed (Exh-1axc).
//
// The store publishes one (artifact, principal) pair after every committed
// artifact_state write. A principal is whose rows changed: the owner under
// shared-data mode, otherwise the viewer who wrote them. Subscribers are the
// app-origin event streams of open artifact pages, each listening for the one
// principal its viewer resolves to, so a recipient in own-data mode never
// learns when somebody else saved something.
//
// A notification carries no data. The page answers it with the ordinary
// authenticated state read, so authorization stays where it already is and
// nothing new has to be kept consistent with it. Notifications coalesce: a
// subscriber that has not yet consumed one does not queue another, because a
// single read catches up with any number of writes.
//
// The broker is process-local, which matches the deployment: one Go process
// answers every request (architecture.md §9).
package statefeed

import (
	"sync"
	"sync/atomic"
)

// Broker fans out state-change notifications to subscribers of one artifact.
// The zero value is not usable; call New.
type Broker struct {
	mu   sync.Mutex
	subs map[string]map[*Subscription]struct{}
}

// New returns an empty broker.
func New() *Broker {
	return &Broker{subs: make(map[string]map[*Subscription]struct{})}
}

// Subscription receives a value on C whenever the rows of its principal on
// its artifact change. C has capacity one and is never closed; stop listening
// with Close.
type Subscription struct {
	C <-chan struct{}

	c          chan struct{}
	broker     *Broker
	artifactID string
	principal  atomic.Int64
	closeOnce  sync.Once
}

// Subscribe starts listening for changes to principal's rows on artifactID.
func (b *Broker) Subscribe(artifactID string, principal int64) *Subscription {
	c := make(chan struct{}, 1)
	s := &Subscription{C: c, c: c, broker: b, artifactID: artifactID}
	s.principal.Store(principal)
	b.mu.Lock()
	defer b.mu.Unlock()
	set := b.subs[artifactID]
	if set == nil {
		set = make(map[*Subscription]struct{})
		b.subs[artifactID] = set
	}
	set[s] = struct{}{}
	return s
}

// SetPrincipal changes whose rows the subscription follows. A stream calls it
// after re-resolving its viewer, because an owner can switch the artifact
// between own- and shared-data mode while the page is open.
func (s *Subscription) SetPrincipal(principal int64) {
	s.principal.Store(principal)
}

// Close stops delivery. It is safe to call more than once.
func (s *Subscription) Close() {
	s.closeOnce.Do(func() {
		b := s.broker
		b.mu.Lock()
		defer b.mu.Unlock()
		set := b.subs[s.artifactID]
		delete(set, s)
		if len(set) == 0 {
			delete(b.subs, s.artifactID)
		}
	})
}

// Publish notifies every subscriber following principal's rows on artifactID.
// It never blocks: a subscriber with a notification already pending has
// nothing more to learn.
func (b *Broker) Publish(artifactID string, principal int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.subs[artifactID] {
		if s.principal.Load() != principal {
			continue
		}
		select {
		case s.c <- struct{}{}:
		default:
		}
	}
}

// Subscribers reports how many subscriptions are open on artifactID. Tests
// use it to wait for a stream to attach and to prove one detached.
func (b *Broker) Subscribers(artifactID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs[artifactID])
}
