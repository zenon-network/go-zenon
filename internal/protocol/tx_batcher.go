package protocol

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Outbound TxMsg coalescing parameters for sustained 100–200+ TPS bursts.
//
// Individual RPC admissions and inbound gossip arrive 1-by-1; without batching,
// a 100–200 TPS burst queues 100–200 separate TxMsg frames/sec per peer and can
// hit BroadcastQueueMaxMsgs (1,024) on a briefly stalled peer even while using
// <3% of BroadcastQueueMaxBytes (16 MiB), disconnecting healthy peers with
// DiscUselessPeer. Coalescing outbound blocks over a short 25ms window (flushing
// immediately at 64 blocks or 512 KiB) collapses 1,200-block bursts into ~19
// frames and pre-encodes each block's RLP once across all connected peers.
const (
	// DefaultTxBroadcastFlushWindow bounds how long a partial outbound TxMsg
	// batch waits to coalesce additional transactions before flushing.
	DefaultTxBroadcastFlushWindow = 25 * time.Millisecond

	// TxBroadcastMaxBatchBlocks triggers an immediate outbound flush once this
	// many blocks are queued and caps each coalesced TxMsg frame.
	TxBroadcastMaxBatchBlocks = 64

	// TxBroadcastMaxBatchBytes triggers an immediate outbound flush once the
	// estimated RLP byte size reaches 512 KiB and caps multi-block TxMsg frames.
	TxBroadcastMaxBatchBytes = 512 * 1024

	// TxBroadcastMaxPendingBlocks bounds the coalescer buffer; excess bursts
	// flush inline so memory stays bounded without dropping transactions.
	TxBroadcastMaxPendingBlocks = 16_384

	// estimatedEmptyBlockRLPBytes approximates a zero-data AccountBlock's RLP
	// size for cheap byte-threshold accounting before encoding.
	estimatedEmptyBlockRLPBytes = 400
)

type encodedTxItem struct {
	hash types.Hash
	raw  []byte
}

// txBroadcaster coalesces outbound TxMsg blocks across a bounded flush window.
//
// Lock ordering:
//   - sendMu serializes dequeue+transmission across runTxBroadcaster and inline
//     overflow flushes in enqueueTxBatch so outbound TxMsg frames preserve
//     strict FIFO ordering (preventing account-chain reordering under bursts).
//   - mu is a strict leaf lock (acquired after sendMu when both are needed) and
//     is NEVER held across sendMu, peerSetMu, BroadcastQueue, or AccountPool.
type txBroadcaster struct {
	sendMu        sync.Mutex
	mu            sync.Mutex
	pending       []*nom.AccountBlock
	pendingSeen   map[types.Hash]struct{}
	pendingBytes  int
	overflowCount int
	maxPending    int
	wake          chan struct{}
}

func newTxBroadcaster() *txBroadcaster {
	return &txBroadcaster{
		pendingSeen: make(map[types.Hash]struct{}, TxBroadcastMaxBatchBlocks),
		maxPending:  TxBroadcastMaxPendingBlocks,
		wake:        make(chan struct{}, 1),
	}
}

func (tb *txBroadcaster) limit() int {
	if tb.maxPending > 0 {
		return tb.maxPending
	}
	return TxBroadcastMaxPendingBlocks
}

func (tb *txBroadcaster) signalWake() {
	select {
	case tb.wake <- struct{}{}:
	default:
	}
}

func (tb *txBroadcaster) pendingLen() int {
	tb.mu.Lock()
	n := len(tb.pending)
	tb.mu.Unlock()
	return n
}

func estimateBlockWireBytes(blk *nom.AccountBlock) int {
	if blk == nil {
		return 0
	}
	return estimatedEmptyBlockRLPBytes + len(blk.Data)
}

func (tb *txBroadcaster) appendUpToLimitLocked(blocks []*nom.AccountBlock, start int, limit int) int {
	idx := start
	for idx < len(blocks) {
		blk := blocks[idx]
		if blk == nil {
			idx++
			continue
		}
		if blk.Hash != types.ZeroHash {
			if _, dup := tb.pendingSeen[blk.Hash]; dup {
				idx++
				continue
			}
		}
		if len(tb.pending) >= limit {
			break
		}
		if blk.Hash != types.ZeroHash {
			tb.pendingSeen[blk.Hash] = struct{}{}
		}
		tb.pending = append(tb.pending, blk)
		tb.pendingBytes += estimateBlockWireBytes(blk)
		idx++
	}
	return idx
}

// enqueueTxBatch admits blocks into the outbound coalescer while enforcing
// len(pending) <= maxPending at every point during admission. When a burst or
// bulk call exceeds the pending cap, oldest chunks are drained and transmitted
// inline under sendMu so strict FIFO ordering is preserved against both
// runTxBroadcaster and concurrent BroadcastTxs callers.
func (pm *ProtocolManager) enqueueTxBatch(blocks []*nom.AccountBlock) {
	tb := pm.txBatch
	limit := tb.limit()

	tb.mu.Lock()
	if tb.overflowCount == 0 && len(tb.pending)+len(blocks) <= limit {
		tb.appendUpToLimitLocked(blocks, 0, limit)
		hasPending := len(tb.pending) > 0
		tb.mu.Unlock()
		if hasPending {
			tb.signalWake()
		}
		return
	}
	tb.overflowCount++
	tb.mu.Unlock()

	tb.sendMu.Lock()
	defer func() {
		tb.mu.Lock()
		tb.overflowCount--
		hasPending := len(tb.pending) > 0
		tb.mu.Unlock()
		tb.sendMu.Unlock()
		if hasPending {
			tb.signalWake()
		}
	}()

	idx := 0
	for idx < len(blocks) {
		tb.mu.Lock()
		idx = tb.appendUpToLimitLocked(blocks, idx, limit)
		var chunk []*nom.AccountBlock
		if idx < len(blocks) {
			chunk = tb.popChunkLocked()
		}
		tb.mu.Unlock()

		if len(chunk) > 0 {
			if !pm.isDynamicPlasmaActiveAtFrontier() {
				pm.broadcastTxsSingleFrames(chunk)
			} else {
				pm.broadcastTxsNow(chunk)
			}
		}
	}
}

func (pm *ProtocolManager) flushOneTxBatchChunk() {
	pm.txBatch.sendMu.Lock()
	defer pm.txBatch.sendMu.Unlock()
	if chunk := pm.txBatch.popChunk(); len(chunk) > 0 {
		if !pm.isDynamicPlasmaActiveAtFrontier() {
			pm.broadcastTxsSingleFrames(chunk)
			return
		}
		pm.broadcastTxsNow(chunk)
	}
}

func (pm *ProtocolManager) broadcastPreDPSerialized(blocks []*nom.AccountBlock) {
	pm.txBatch.sendMu.Lock()
	defer pm.txBatch.sendMu.Unlock()
	for {
		chunk := pm.txBatch.popChunk()
		if len(chunk) == 0 {
			break
		}
		pm.broadcastTxsSingleFrames(chunk)
	}
	pm.broadcastTxsSingleFrames(blocks)
}

func (tb *txBroadcaster) readyToFlushNow() (hasPending bool, flushNow bool) {
	tb.mu.Lock()
	hasPending = len(tb.pending) > 0
	flushNow = len(tb.pending) >= TxBroadcastMaxBatchBlocks || tb.pendingBytes >= TxBroadcastMaxBatchBytes
	tb.mu.Unlock()
	return hasPending, flushNow
}

func (tb *txBroadcaster) popChunk() []*nom.AccountBlock {
	tb.mu.Lock()
	chunk := tb.popChunkLocked()
	tb.mu.Unlock()
	return chunk
}

func (tb *txBroadcaster) popChunkLocked() []*nom.AccountBlock {
	n := len(tb.pending)
	if n == 0 {
		return nil
	}
	take := 0
	chunkBytes := 0
	for take < n && take < TxBroadcastMaxBatchBlocks {
		est := estimateBlockWireBytes(tb.pending[take])
		if take > 0 && chunkBytes+est > TxBroadcastMaxBatchBytes {
			break
		}
		chunkBytes += est
		take++
	}
	chunk := make([]*nom.AccountBlock, take)
	copy(chunk, tb.pending[:take])
	for i := 0; i < take; i++ {
		if blk := tb.pending[i]; blk != nil && blk.Hash != types.ZeroHash {
			delete(tb.pendingSeen, blk.Hash)
		}
		tb.pending[i] = nil
	}
	rem := n - take
	if rem == 0 {
		tb.pending = tb.pending[:0]
		tb.pendingBytes = 0
	} else {
		copy(tb.pending, tb.pending[take:])
		clear(tb.pending[rem:])
		tb.pending = tb.pending[:rem]
		tb.pendingBytes -= chunkBytes
		if tb.pendingBytes < 0 {
			tb.pendingBytes = 0
		}
	}
	return chunk
}

func (tb *txBroadcaster) clear() {
	tb.mu.Lock()
	clear(tb.pending)
	tb.pending = tb.pending[:0]
	clear(tb.pendingSeen)
	tb.pendingBytes = 0
	tb.mu.Unlock()
}

func (pm *ProtocolManager) runTxBroadcaster(ctx context.Context) {
	flushWindow := pm.txFlushWindow
	if flushWindow <= 0 {
		flushWindow = DefaultTxBroadcastFlushWindow
	}
	timer := time.NewTimer(flushWindow)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	for {
		hasPending, flushNow := pm.txBatch.readyToFlushNow()
		if !hasPending {
			select {
			case <-ctx.Done():
				return
			case <-pm.txBatch.wake:
				continue
			}
		}
		if flushNow {
			pm.flushOneTxBatchChunk()
			continue
		}

		timer.Reset(flushWindow)
		waitDone := false
		for !waitDone {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				pm.flushOneTxBatchChunk()
				waitDone = true
			case <-pm.txBatch.wake:
				_, ready := pm.txBatch.readyToFlushNow()
				if ready {
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					pm.flushOneTxBatchChunk()
					waitDone = true
				}
			}
		}
	}
}

// broadcastTxsSingleFrames sends each unique block in its own single-block
// TxMsg (0x12) frame. Used while DynamicPlasmaSpork is inactive at the frontier
// so legacy go-zenon peers (whose AddAccountBlocks aborts a multi-block frame
// on the first failing block while marking every hash in the frame known) never
// silently drop valid trailing blocks from unrelated accounts.
//
// For single-block calls (len(encoded) == 1), hitting ErrTxQueueOverflow
// disconnects the stalled peer with DiscUselessPeer (matching rc1). For bulk
// multi-block calls (e.g., relaying a large inbound TxMsg frame), overflow
// stops sending remaining blocks to that peer in prefix order WITHOUT
// disconnecting or marking unsent tail hashes known, preventing a single large
// inbound pre-DP TxMsg from disconnecting healthy bystander peers.
func (pm *ProtocolManager) broadcastTxsSingleFrames(blocks []*nom.AccountBlock) {
	if len(blocks) == 0 {
		return
	}
	peers := pm.snapshotPeers()
	if len(peers) == 0 {
		return
	}
	encoded := make([]encodedTxItem, 0, len(blocks))
	var seen map[types.Hash]struct{}
	if len(blocks) > 1 {
		seen = make(map[types.Hash]struct{}, len(blocks))
	}
	for _, blk := range blocks {
		if blk == nil {
			continue
		}
		if seen != nil && blk.Hash != types.ZeroHash {
			if _, dup := seen[blk.Hash]; dup {
				continue
			}
			seen[blk.Hash] = struct{}{}
		}
		raw, err := blk.EncodeRLP()
		if err != nil || len(raw)+9 > MaxMessageSize {
			continue
		}
		payload := rlp.AppendList(nil, raw)
		if len(payload) > MaxMessageSize {
			continue
		}
		encoded = append(encoded, encodedTxItem{hash: blk.Hash, raw: payload})
	}
	if len(encoded) == 0 {
		return
	}

	singleBlockCall := len(encoded) == 1
	for _, p := range peers {
		known := p.queue.KnownTxs()
		for _, item := range encoded {
			if known.Has(item.hash) {
				continue
			}
			err := p.queue.EnqueueTx([]types.Hash{item.hash}, item.raw)
			if err == nil {
				continue
			}
			if errors.Is(err, ErrTxQueueOverflow) && singleBlockCall {
				p.Disconnect(p2p.DiscUselessPeer)
			}
			break
		}
	}
}

// broadcastTxsNow encodes blocks' RLP once and enqueues per-peer filtered,
// frame-bounded TxMsg (0x12) payloads into every connected peer's BroadcastQueue,
// disconnecting any peer hitting ErrTxQueueOverflow with DiscUselessPeer.
func (pm *ProtocolManager) broadcastTxsNow(blocks []*nom.AccountBlock) {
	if len(blocks) == 0 {
		return
	}
	peers := pm.snapshotPeers()
	if len(peers) == 0 {
		return
	}

	encoded := make([]encodedTxItem, 0, len(blocks))
	var seen map[types.Hash]struct{}
	if len(blocks) > 1 {
		seen = make(map[types.Hash]struct{}, len(blocks))
	}
	for _, blk := range blocks {
		if blk == nil {
			continue
		}
		if seen != nil && blk.Hash != types.ZeroHash {
			if _, dup := seen[blk.Hash]; dup {
				continue
			}
			seen[blk.Hash] = struct{}{}
		}
		raw, err := blk.EncodeRLP()
		if err != nil || len(raw)+9 > MaxMessageSize {
			continue
		}
		encoded = append(encoded, encodedTxItem{hash: blk.Hash, raw: raw})
	}
	if len(encoded) == 0 {
		return
	}

	// Fast path for single-block broadcasts: assemble the RLP list payload once
	// and reuse it across all peers that do not yet know the hash.
	if len(encoded) == 1 {
		item := encoded[0]
		payload := rlp.AppendList(nil, item.raw)
		if len(payload) > MaxMessageSize {
			return
		}
		hashes := []types.Hash{item.hash}
		for _, p := range peers {
			if p.queue.KnownTxs().Has(item.hash) {
				continue
			}
			if err := p.queue.EnqueueTx(hashes, payload); errors.Is(err, ErrTxQueueOverflow) {
				p.Disconnect(p2p.DiscUselessPeer)
			}
		}
		return
	}

	// Multi-block batch: filter per peer and split into bounded RLP list frames.
	const maxListHeaderBytes = 9
	for _, p := range peers {
		known := p.queue.KnownTxs()
		var body []byte
		var hashes []types.Hash

		flushPeer := func() bool {
			if len(hashes) == 0 {
				return true
			}
			payload := rlp.AppendList(nil, body)
			body = body[:0]
			if len(payload) <= MaxMessageSize {
				if err := p.queue.EnqueueTx(hashes, payload); errors.Is(err, ErrTxQueueOverflow) {
					hashes = hashes[:0]
					p.Disconnect(p2p.DiscUselessPeer)
					return false
				}
			}
			hashes = hashes[:0]
			return true
		}

		aborted := false
		for _, item := range encoded {
			if known.Has(item.hash) {
				continue
			}
			if len(hashes) > 0 && (len(hashes) >= TxBroadcastMaxBatchBlocks ||
				len(body)+len(item.raw)+maxListHeaderBytes > TxBroadcastMaxBatchBytes ||
				len(body)+len(item.raw)+maxListHeaderBytes > MaxMessageSize) {
				if !flushPeer() {
					aborted = true
					break
				}
			}
			body = append(body, item.raw...)
			hashes = append(hashes, item.hash)
		}
		if !aborted {
			_ = flushPeer()
		}
	}
}
