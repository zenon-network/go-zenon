package legacy

import (
	"context"
	"sync"
)

// readByteBudget is a context-aware, byte-weighted semaphore. A legacyPeer uses
// one to bound the decoded subprotocol payload bytes it holds for its
// consumers: the messages queued in readCh plus the frame readLoop is reading
// off the socket (LUP-171).
//
// acquire admits n bytes when they fit within limit. It also admits them when
// nothing is held, so a request larger than limit waits for an empty budget
// instead of deadlocking. release refunds bytes and wakes every waiter.
type readByteBudget struct {
	limit uint64

	mu   sync.Mutex
	used uint64
	peak uint64
	// wake is created by a blocked acquire and closed by the next release, so
	// waiters never miss a refund that lands between their check and their wait.
	wake chan struct{}
}

func newReadByteBudget(limit uint64) *readByteBudget {
	return &readByteBudget{limit: limit}
}

// acquire blocks until n bytes are admitted or ctx is done. It returns ctx.Err()
// without admitting anything when ctx is done.
func (b *readByteBudget) acquire(ctx context.Context, n uint64) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		b.mu.Lock()
		if b.used == 0 || (b.used <= b.limit && n <= b.limit-b.used) {
			b.used += n
			if b.used > b.peak {
				b.peak = b.used
			}
			b.mu.Unlock()
			return nil
		}
		if b.wake == nil {
			b.wake = make(chan struct{})
		}
		wake := b.wake
		b.mu.Unlock()

		select {
		case <-wake:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// release refunds n bytes previously admitted by acquire.
func (b *readByteBudget) release(n uint64) {
	if n == 0 {
		return
	}
	b.mu.Lock()
	// Every release is paired with an earlier acquire, so n <= used. Clamp rather
	// than panic: a bookkeeping bug must not crash the node, and the readCh
	// message-count cap still bounds the queue.
	if n > b.used {
		n = b.used
	}
	b.used -= n
	if b.wake != nil {
		close(b.wake)
		b.wake = nil
	}
	b.mu.Unlock()
}

// inUse returns the number of bytes currently admitted.
func (b *readByteBudget) inUse() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// peakUse returns the highest number of bytes ever admitted at once.
func (b *readByteBudget) peakUse() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.peak
}
