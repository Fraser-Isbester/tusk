package refresh

import (
	"context"
	"sync"

	"github.com/fraser-isbester/tusk/internal/snapshot"
)

// Display is the snapshot feed the views read. It relays a source feed but
// freezes while the Refresher is paused.
//
// Pausing the screen must not pause enforcement, so the source poller keeps
// running and the rules engine and query history subscribe to it directly.
// Only what the views are shown stops. A one-shot refresh while paused lets
// exactly one fresh snapshot through.
type Display struct {
	src snapshot.Feed
	r   *Refresher
	hub snapshot.Hub

	mu      sync.Mutex
	oneShot bool
}

var _ snapshot.Feed = (*Display)(nil)

// NewDisplay returns a Display over src and joins r's refresh hooks.
func NewDisplay(src snapshot.Feed, r *Refresher) *Display {
	d := &Display{src: src, r: r}
	r.OnRefresh(d.Refresh)
	return d
}

// Run relays snapshots until ctx is canceled or src closes, then closes every
// subscriber channel.
func (d *Display) Run(ctx context.Context) {
	snaps, unsubscribe := d.src.Subscribe()
	defer unsubscribe()
	defer d.hub.Close()
	for {
		select {
		case snap, ok := <-snaps:
			if !ok {
				return
			}
			if d.admit() {
				d.hub.Publish(snap)
			}
		case <-ctx.Done():
			return
		}
	}
}

func (d *Display) admit() bool {
	if !d.r.Paused() {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	was := d.oneShot
	d.oneShot = false
	return was
}

// Subscribe implements snapshot.Feed. A subscriber opened while paused gets
// the frozen snapshot, not a fresher one.
func (d *Display) Subscribe() (<-chan snapshot.Snapshot, func()) { return d.hub.Subscribe() }

// Latest implements snapshot.Feed.
func (d *Display) Latest() (snapshot.Snapshot, bool) { return d.hub.Latest() }

// Refresh fetches now and shows the result even while paused.
func (d *Display) Refresh() {
	d.mu.Lock()
	d.oneShot = d.r.Paused()
	d.mu.Unlock()
	d.src.Refresh()
}
