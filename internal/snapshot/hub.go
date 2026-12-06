package snapshot

import "sync"

// Feed is what consumers read snapshots from. *Poller satisfies it, as do
// wrappers that gate or relay a poller's output.
type Feed interface {
	Subscribe() (<-chan Snapshot, func())
	Latest() (Snapshot, bool)
	// Refresh requests an out-of-band fetch.
	Refresh()
}

type subscriber struct {
	ch chan Snapshot
}

// Hub fans snapshots out to subscribers. The zero value is ready to use.
type Hub struct {
	mu        sync.Mutex
	closed    bool
	latest    Snapshot
	hasLatest bool
	subs      map[*subscriber]struct{}
}

// Subscribe returns a channel of snapshots and a func that unsubscribes (and
// closes the channel). The channel holds one snapshot and is latest-wins: a
// slow subscriber loses stale snapshots rather than blocking the publisher. If
// a snapshot already exists it is delivered immediately, so a late subscriber
// (a view being opened) does not wait a full interval. The cancel func is
// idempotent. After Close, Subscribe returns an already-closed channel.
func (h *Hub) Subscribe() (<-chan Snapshot, func()) {
	s := &subscriber{ch: make(chan Snapshot, 1)}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		close(s.ch)
		return s.ch, func() {}
	}
	if h.subs == nil {
		h.subs = make(map[*subscriber]struct{})
	}
	h.subs[s] = struct{}{}
	if h.hasLatest {
		s.ch <- h.latest
	}
	h.mu.Unlock()

	cancel := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subs[s]; ok {
			delete(h.subs, s)
			close(s.ch)
		}
	}
	return s.ch, cancel
}

// Latest returns the most recently published snapshot, if any.
func (h *Hub) Latest() (Snapshot, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.latest, h.hasLatest
}

// Publish records snap as the latest and delivers it to every subscriber.
func (h *Hub) Publish(snap Snapshot) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.latest, h.hasLatest = snap, true
	for s := range h.subs {
		select {
		case s.ch <- snap:
		default:
			// Full: drop the stale snapshot. Only publishers (under h.mu)
			// send, so the slot is free after the drain.
			select {
			case <-s.ch:
			default:
			}
			s.ch <- snap
		}
	}
}

// Close closes every subscriber channel and rejects later publishes.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for s := range h.subs {
		close(s.ch)
	}
	clear(h.subs)
}
