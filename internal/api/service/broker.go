package service

import (
	"sync"

	"github.com/google/uuid"
)

// Broker fans out "head_seq advanced" notifications to watch streams
// (GET /sync/watch) in this process. Writes publish here directly, and
// ListenHeads relays those made on other server instances.
type Broker struct {
	mu     sync.Mutex
	subs   map[uuid.UUID]map[*Subscription]struct{}
	done   chan struct{}
	closed bool
}

func NewBroker() *Broker {
	return &Broker{subs: map[uuid.UUID]map[*Subscription]struct{}{}, done: make(chan struct{})}
}

// Subscription receives a library's head_seq. Notifications coalesce:
// a slow reader sees the latest value, not every one.
type Subscription struct {
	C         <-chan int64
	c         chan int64
	libraryID uuid.UUID
}

// Subscribe starts receiving libraryID's head_seq. Call Unsubscribe when
// done.
func (b *Broker) Subscribe(libraryID uuid.UUID) *Subscription {
	c := make(chan int64, 1)
	sub := &Subscription{C: c, c: c, libraryID: libraryID}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subs[libraryID] == nil {
		b.subs[libraryID] = map[*Subscription]struct{}{}
	}
	b.subs[libraryID][sub] = struct{}{}
	return sub
}

func (b *Broker) Unsubscribe(sub *Subscription) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.subs[sub.libraryID], sub)
	if len(b.subs[sub.libraryID]) == 0 {
		delete(b.subs, sub.libraryID)
	}
}

// Publish tells libraryID's subscribers its head_seq is now headSeq.
// It never blocks.
func (b *Broker) Publish(libraryID uuid.UUID, headSeq int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for sub := range b.subs[libraryID] {
		select {
		case sub.c <- headSeq:
		default:
			// Replace the unread value with the newer one.
			select {
			case <-sub.c:
			default:
			}
			select {
			case sub.c <- headSeq:
			default:
			}
		}
	}
}

// Libraries lists the libraries someone here is watching.
func (b *Broker) Libraries() []uuid.UUID {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]uuid.UUID, 0, len(b.subs))
	for id := range b.subs {
		out = append(out, id)
	}
	return out
}

// Done is closed by Close; watch streams end when it is.
func (b *Broker) Done() <-chan struct{} { return b.done }

// Close ends every watch stream. The server calls it on shutdown, since
// http.Server.Shutdown doesn't interrupt streaming handlers.
func (b *Broker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		b.closed = true
		close(b.done)
	}
}
