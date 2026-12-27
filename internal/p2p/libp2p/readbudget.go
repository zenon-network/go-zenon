package libp2p

import (
	"context"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

// libp2pReadQueueByteCap bounds the frame payload bytes one libp2p peer may hold
// in its read path at once: the subprotocol frame readLoop is currently reading
// plus every frame queued in readCh and not yet taken by ReadMsg (LUP-178).
// Base-protocol control frames (Disc, Ping, Pong) are not counted: readLoop
// consumes them inline in a few bytes of scratch space, so it can always answer
// a Ping and honor a Disc even while this cap is full.
//
// readCh alone is bounded only by message count, and each frame may carry up to
// p2p.MaxMsgSize, so without this cap a slow consumer let a single peer park
// libp2pReadQueueSize x 10 MiB = 640 MiB. Once the cap is reached readLoop stops
// reading the stream, and yamux/TCP flow control pushes back on the sender. This
// restores the backpressure upstream go-zenon gets from its unbuffered handoff.
const libp2pReadQueueByteCap = 16 << 20

// A single legal frame must always fit under the cap, otherwise a max-size frame
// could only ever be admitted through the empty-budget escape hatch. The
// conversion fails to compile if the cap drops below p2p.MaxMsgSize.
const _ = uint32(libp2pReadQueueByteCap - p2p.MaxMsgSize)

// readByteBudget is a byte-weighted admission gate between one peer's readLoop
// (the only acquirer) and its ReadMsg consumers plus the teardown drain (the
// releasers).
//
// The payload size of a subprotocol frame is reserved after its 8-byte header
// is read and before its payload is allocated or read. The reservation stays
// held while the message waits in readCh and is returned, to the byte, when the
// message leaves the queue (ReadMsg or the teardown drain) or when readLoop
// drops the frame itself (payload read error, shutdown before enqueue). So
// used, the bytes held, is never more than limit.
type readByteBudget struct {
	limit int64

	mu      sync.Mutex
	used    int64
	waiting bool // readLoop is parked in acquire

	// freed carries one wake-up for the parked acquirer. Its buffer of 1 means
	// a release that happens between acquire's check and its select is never
	// lost.
	freed chan struct{}
}

func newReadByteBudget(limit int64) *readByteBudget {
	return &readByteBudget{limit: limit, freed: make(chan struct{}, 1)}
}

// acquire reserves n bytes, waiting until they fit under the limit or ctx is
// done. A reservation is always admitted when nothing is held, so a frame that
// could never fit (n > limit) is still read alone and never deadlocks the
// peer.
//
// waited is how long acquire was parked, measured from the moment it first
// found the budget full (before it is marked waiting) to the moment it was
// admitted or gave up; it is 0 when the bytes were admitted at once. readLoop
// pushes the frame's read deadline back by exactly this much, because the
// stall was local and must not count against the remote.
//
// acquire must be called by a single goroutine at a time (the peer's readLoop).
func (b *readByteBudget) acquire(ctx context.Context, n int64) (waited time.Duration, err error) {
	if n <= 0 {
		return 0, nil
	}
	var parkedAt time.Time
	for {
		b.mu.Lock()
		if b.used == 0 || b.used+n <= b.limit {
			b.used += n
			b.waiting = false
			b.mu.Unlock()
			if !parkedAt.IsZero() {
				waited = time.Since(parkedAt)
			}
			return waited, nil
		}
		if parkedAt.IsZero() {
			// Stamped under the lock, before waiting becomes visible, so
			// waited covers every instant an observer can see us parked.
			parkedAt = time.Now()
		}
		b.waiting = true
		b.mu.Unlock()

		select {
		case <-b.freed:
		case <-ctx.Done():
			b.mu.Lock()
			b.waiting = false
			b.mu.Unlock()
			return time.Since(parkedAt), ctx.Err()
		}
	}
}

// release returns n bytes reserved by acquire and wakes a parked acquirer.
func (b *readByteBudget) release(n int64) {
	if n <= 0 {
		return
	}
	b.mu.Lock()
	b.used -= n
	if b.used < 0 {
		// Unreachable: every reservation is released exactly once. Clamp so
		// a bookkeeping bug cannot leave used negative, which would admit more
		// than limit for the rest of the peer's life.
		b.used = 0
	}
	b.mu.Unlock()
	select {
	case b.freed <- struct{}{}:
	default:
	}
}

// snapshot returns the bytes currently held and whether readLoop is parked
// waiting for some of them to be released.
func (b *readByteBudget) snapshot() (used int64, waiting bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used, b.waiting
}

// queuedReadMsg is a readCh element: a message and the exact byte reservation
// that its dequeuer must hand back to the peer's readByteBudget.
type queuedReadMsg struct {
	msg      p2p.Msg
	reserved int64
}
