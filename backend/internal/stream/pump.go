package stream

import (
	"context"
	"time"
)

// resyncMinInterval bounds how often one connection is told to reload: a reload is a list of everything, and a
// cluster that changes faster than a browser can follow must not turn into a list per event.
const resyncMinInterval = 10 * time.Second

// pump writes one connection's events until ctx ends, the peer goes, or a write fails. allow decides each event
// (nil: everything is allowed). When something was lost for this connection it discards what is still queued (the
// reload covers it, and an older diff applied after the reload would undo it) and writes one "resync" message, at
// most one per minInterval.
func pump(ctx context.Context, sub *subscriber, gone <-chan struct{}, minInterval time.Duration,
	allow func(context.Context, Event) bool, write func(Event) error) {
	var (
		timer <-chan time.Time
		last  time.Time
		lost  = sub.lost
	)
	for {
		select {
		case evt, ok := <-sub.events:
			if !ok {
				return
			}
			if allow != nil && !allow(ctx, evt) {
				figures.refused.Add(1)
				continue
			}
			if err := write(evt); err != nil {
				figures.sendFailed.Add(1)
				return
			}
			figures.sent.Add(1)
		case <-lost:
			lost = nil // the reload is scheduled; a later loss waits in the channel
			timer = time.After(time.Until(last.Add(minInterval)))
		case <-timer:
			timer, lost = nil, sub.lost
			// the signal first, then the queue: a loss that happens from here on raises the next reload
			select {
			case <-sub.lost:
			default:
			}
			for n := len(sub.events); n > 0; n-- {
				<-sub.events
				figures.discarded.Add(1)
			}
			if err := write(Event{Type: "resync"}); err != nil {
				figures.sendFailed.Add(1)
				return
			}
			figures.resyncs.Add(1)
			last = time.Now()
		case <-gone:
			return
		case <-ctx.Done():
			return
		}
	}
}
