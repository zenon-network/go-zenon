package protocol

import (
	"container/list"
	"errors"
	"math"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Gossip and broadcast queue bounds (spec/08 §2.2, OWNERSHIP.tsv).
const (
	BroadcastQueueMaxMsgs  = 1024
	BroadcastQueueMaxBytes = 16 * 1024 * 1024 // 16 MiB
	MaxKnownTxs            = 32_768
	MaxKnownBlocks         = 1024
	MinFullBroadcastPeers  = 10
)

// ErrTxQueueOverflow is returned when a peer's outbound BroadcastQueue cannot
// accept a TxMsg; the caller disconnects the peer with p2p.DiscUselessPeer
// (spec/08 §2.2, OWNERSHIP.tsv).
var (
	ErrTxQueueOverflow = errors.New("protocol: tx broadcast queue overflow")
	ErrQueueClosed     = errors.New("protocol: broadcast queue closed")
)

// KnownSet is a bounded, thread-safe FIFO/LRU hash set used for per-peer
// knownTxs (32,768) and knownBlocks (1,024) deduplication.
type KnownSet struct {
	mu    sync.Mutex
	cap   int
	ll    *list.List
	items map[types.Hash]*list.Element
}

// NewKnownSet constructs a bounded KnownSet holding at most capacity hashes.
func NewKnownSet(capacity int) *KnownSet {
	if capacity <= 0 {
		capacity = MaxKnownBlocks
	}
	return &KnownSet{
		cap:   capacity,
		ll:    list.New(),
		items: make(map[types.Hash]*list.Element, min(capacity, 256)),
	}
}

// Has reports whether h is currently tracked in the set.
func (s *KnownSet) Has(h types.Hash) bool {
	s.mu.Lock()
	_, ok := s.items[h]
	s.mu.Unlock()
	return ok
}

// Add inserts h (or refreshes its recency if already present), evicting the
// oldest entry when at capacity. Returns true if h was newly inserted.
func (s *KnownSet) Add(h types.Hash) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if elem, ok := s.items[h]; ok {
		s.ll.MoveToFront(elem)
		return false
	}
	elem := s.ll.PushFront(h)
	s.items[h] = elem
	if s.ll.Len() > s.cap {
		oldest := s.ll.Back()
		if oldest != nil {
			s.ll.Remove(oldest)
			delete(s.items, oldest.Value.(types.Hash))
		}
	}
	return true
}

// Delete removes h from the set if present, returning true if it was removed.
func (s *KnownSet) Delete(h types.Hash) bool {
	s.mu.Lock()
	elem, ok := s.items[h]
	if ok {
		s.ll.Remove(elem)
		delete(s.items, h)
	}
	s.mu.Unlock()
	return ok
}

// Len returns the current number of tracked hashes.
func (s *KnownSet) Len() int {
	s.mu.Lock()
	n := s.ll.Len()
	s.mu.Unlock()
	return n
}

type queuedMsg struct {
	msg  p2p.Msg
	size int
}

// BroadcastQueue is a per-peer bounded outbound gossip queue enforcing BOTH
// maxMsgs (1,024) and maxBytes (16 MiB) (spec/08 §2.2, OWNERSHIP.tsv):
//   - TxMsg overflow returns ErrTxQueueOverflow (disconnect DiscUselessPeer).
//   - Momentum overflow drops silently WITHOUT marking the hash known.
type BroadcastQueue struct {
	mu       sync.Mutex
	maxMsgs  int
	maxBytes int
	queue    []queuedMsg
	bytes    int
	closed   bool
	notify   chan struct{}

	knownTxs    *KnownSet
	knownBlocks *KnownSet
}

// NewBroadcastQueue constructs a BroadcastQueue with spec/08 §2.2 defaults when
// maxMsgs or maxBytes <= 0.
func NewBroadcastQueue(maxMsgs, maxBytes int) *BroadcastQueue {
	if maxMsgs <= 0 {
		maxMsgs = BroadcastQueueMaxMsgs
	}
	if maxBytes <= 0 {
		maxBytes = BroadcastQueueMaxBytes
	}
	return &BroadcastQueue{
		maxMsgs:     maxMsgs,
		maxBytes:    maxBytes,
		notify:      make(chan struct{}, 1),
		knownTxs:    NewKnownSet(MaxKnownTxs),
		knownBlocks: NewKnownSet(MaxKnownBlocks),
	}
}

// KnownTxs returns the peer's bounded known transaction hash set (32,768 cap).
func (q *BroadcastQueue) KnownTxs() *KnownSet { return q.knownTxs }

// KnownBlocks returns the peer's bounded known momentum hash set (1,024 cap).
func (q *BroadcastQueue) KnownBlocks() *KnownSet { return q.knownBlocks }

// MarkKnownTx records h as known to the peer.
func (q *BroadcastQueue) MarkKnownTx(h types.Hash) { q.knownTxs.Add(h) }

// MarkKnownBlock records h as known to the peer.
func (q *BroadcastQueue) MarkKnownBlock(h types.Hash) { q.knownBlocks.Add(h) }

func (q *BroadcastQueue) signalLocked() {
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

// enqueueLocked is the single admission path shared by EnqueueTx and
// EnqueueMomentum. It returns ErrQueueClosed if the queue is closed,
// ErrTxQueueOverflow if one more message of len(payload) bytes would exceed
// maxMsgs or maxBytes, and nil once the message is queued. The caller must
// hold q.mu.
//
// Closure and BOTH caps are checked before payload is touched, so a rejected
// enqueue allocates nothing: a closed or saturated peer must not cost a
// payload-sized clone (multi-MiB for a NewBlockMsg) per broadcast (LUP-183,
// #46).
//
// Only an admitted payload is copied, and the copy is taken under q.mu, so:
//   - the queue owns a private copy and callers may reuse or mutate payload
//     as soon as Enqueue* returns;
//   - admission, insertion, byte accounting and the wake-up are one atomic
//     step, so there is no reserved capacity to roll back if Close runs
//     concurrently, and FIFO order is the order of admission.
//
// q.mu is per peer and contended only by that peer's writer (Pop), Close and
// other broadcasters to the same peer, so holding it across a bounded copy is
// cheaper than a reserve/copy/commit protocol.
//
// Under q.mu, 0 <= q.bytes <= q.maxBytes and len(q.queue) <= q.maxMsgs always
// hold, so q.maxBytes-q.bytes cannot overflow, unlike q.bytes+size.
func (q *BroadcastQueue) enqueueLocked(code uint64, payload []byte) error {
	return q.enqueueWithLimitsLocked(code, payload, q.maxMsgs, q.maxBytes)
}

func (q *BroadcastQueue) enqueueWithLimitsLocked(code uint64, payload []byte, limitMsgs, limitBytes int) error {
	if q.closed {
		return ErrQueueClosed
	}
	size := len(payload)
	if len(q.queue) >= limitMsgs || q.bytes > limitBytes || size > limitBytes-q.bytes {
		return ErrTxQueueOverflow
	}
	q.queue = append(q.queue, queuedMsg{
		msg: p2p.Msg{
			Code: code,
			Size: uint32(size),
			// Private copy; nil for a nil or empty payload, as before.
			Payload: append([]byte(nil), payload...),
		},
		size: size,
	})
	q.bytes += size
	q.signalLocked()
	return nil
}

// EnqueueTx attempts to enqueue a TxMsg payload. It returns ErrQueueClosed if
// the queue is closed, and ErrTxQueueOverflow if adding the message would
// exceed maxMsgs (1,024) or maxBytes (16 MiB); in both cases no hash is marked
// known and payload is not copied (spec/08 §2.2). On success the queue holds
// its own copy of payload, which the caller may reuse.
func (q *BroadcastQueue) EnqueueTx(txHashes []types.Hash, payload []byte) error {
	q.mu.Lock()
	err := q.enqueueLocked(TxMsg, payload)
	q.mu.Unlock()
	if err != nil {
		return err
	}

	for _, h := range txHashes {
		q.knownTxs.Add(h)
	}
	return nil
}

// EnqueueTxBestEffort attempts to enqueue a TxMsg payload only when the queue
// is open and stays within BOTH softMaxMsgs and softMaxBytes (each clamped to
// the queue's hard maxMsgs/maxBytes caps). On refusal it allocates nothing,
// leaves knownTxs unchanged, and returns false without signaling an overflow
// disconnect. Used by background re-broadcast of stuck uncommitted user blocks
// so best-effort liveness recovery never disconnects peers or starves live
// gossip/momentum headroom.
func (q *BroadcastQueue) EnqueueTxBestEffort(txHashes []types.Hash, payload []byte, softMaxMsgs, softMaxBytes int) bool {
	q.mu.Lock()
	limitMsgs := q.maxMsgs
	if softMaxMsgs > 0 && softMaxMsgs < limitMsgs {
		limitMsgs = softMaxMsgs
	}
	limitBytes := q.maxBytes
	if softMaxBytes > 0 && softMaxBytes < limitBytes {
		limitBytes = softMaxBytes
	}
	err := q.enqueueWithLimitsLocked(TxMsg, payload, limitMsgs, limitBytes)
	q.mu.Unlock()
	if err != nil {
		return false
	}

	for _, h := range txHashes {
		q.knownTxs.Add(h)
	}
	return true
}

// EnqueueMomentum attempts to enqueue a NewBlockMsg (0x17) or NewBlockHashesMsg
// (0x11) for momentumHash. On queue overflow, or if the queue is closed, drops
// the message WITHOUT marking momentumHash known or copying payload, and
// returns false (spec/08 §2.2, OWNERSHIP.tsv). On success the queue holds its
// own copy of payload, which the caller may reuse.
func (q *BroadcastQueue) EnqueueMomentum(code uint64, momentumHash types.Hash, payload []byte) bool {
	q.mu.Lock()
	err := q.enqueueLocked(code, payload)
	q.mu.Unlock()
	if err != nil {
		return false
	}

	if momentumHash != types.ZeroHash {
		q.knownBlocks.Add(momentumHash)
	}
	return true
}

// Pop removes and returns the oldest queued message, or (Msg{}, false) if empty.
func (q *BroadcastQueue) Pop() (p2p.Msg, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.queue) == 0 {
		return p2p.Msg{}, false
	}
	item := q.queue[0]
	q.queue[0] = queuedMsg{}
	q.queue = q.queue[1:]
	if len(q.queue) == 0 {
		q.queue = nil
	}
	q.bytes -= item.size
	return item.msg, true
}

// Notify returns the signaling channel fired whenever messages are enqueued or
// the queue is closed.
func (q *BroadcastQueue) Notify() <-chan struct{} {
	return q.notify
}

// Stats returns the current queued message count and total queued bytes.
func (q *BroadcastQueue) Stats() (msgs int, bytes int) {
	q.mu.Lock()
	msgs = len(q.queue)
	bytes = q.bytes
	q.mu.Unlock()
	return msgs, bytes
}

// Close closes the queue, clears any buffered messages, and wakes any waiting writer.
func (q *BroadcastQueue) Close() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		q.queue = nil
		q.bytes = 0
		q.signalLocked()
	}
	q.mu.Unlock()
}

// IsClosed reports whether Close has been called.
func (q *BroadcastQueue) IsClosed() bool {
	q.mu.Lock()
	c := q.closed
	q.mu.Unlock()
	return c
}

// MomentumBroadcastFanout computes the exact number of peers that receive full
// NewBlockMsg (0x17) propagation out of total eligible peers N (spec/08 §2.2):
//   - N <= 10: all N peers
//   - N > 10:  min(N, 10 + floor(sqrt(N - 10)))
func MomentumBroadcastFanout(n int) int {
	if n <= 0 {
		return 0
	}
	if n <= MinFullBroadcastPeers {
		return n
	}
	k := MinFullBroadcastPeers + int(math.Floor(math.Sqrt(float64(n-MinFullBroadcastPeers))))
	if k > n {
		return n
	}
	return k
}

// SelectMomentumBroadcastTargets splits peers into:
//   - fullPeers: peers receiving full NewBlockMsg (0x17), count = MomentumBroadcastFanout(len(peers))
//   - hashPeers: remaining peers receiving NewBlockHashesMsg (0x11)
func SelectMomentumBroadcastTargets[T any](peers []T) (fullPeers, hashPeers []T) {
	k := MomentumBroadcastFanout(len(peers))
	return peers[:k], peers[k:]
}
