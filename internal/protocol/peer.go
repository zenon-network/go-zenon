package protocol

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// ProtocolPeer wraps a live p2p.Peer + p2p.MsgReadWriter with its per-peer
// RequestBudget, BroadcastQueue, head tracking, and TaskGroup-owned writer.
type ProtocolPeer struct {
	peer   p2p.Peer
	rw     p2p.MsgReadWriter
	budget *RequestBudget
	queue  *BroadcastQueue

	headMu sync.RWMutex
	// headHash and headHeight name the highest momentum the peer is known to
	// hold. relayed is the highest momentum it passed on, which it may not hold.
	headHash   types.Hash
	headHeight uint64
	relayed    RelayedMomentum

	writeMu sync.Mutex

	// deferredTxs hands TxMsg blocks that met an open momentum reorg window
	// off the read loop to this peer's deferred admission worker (LUP-196);
	// nil when no worker runs (blocks are then dropped). deferredPending
	// counts batches queued or being admitted, so later TxMsg blocks queue
	// behind them and per-peer gossip order is preserved.
	deferredTxs     chan deferredTxBatch
	deferredPending atomic.Int64
}

// deferredTxBatch is a TxMsg tail awaiting deferred admission; charge is the
// wire size accounted against ProtocolManager.deferredTxBytes.
type deferredTxBatch struct {
	blocks []*nom.AccountBlock
	charge int64
}

// NewProtocolPeer constructs a ProtocolPeer with fresh RequestBudget & BroadcastQueue.
func NewProtocolPeer(peer p2p.Peer, rw p2p.MsgReadWriter, clk common.Clock) *ProtocolPeer {
	return newProtocolPeerWithBudget(peer, rw, NewRequestBudget(BudgetConfig{Clock: clk}))
}

func newProtocolPeerWithBudget(peer p2p.Peer, rw p2p.MsgReadWriter, budget *RequestBudget) *ProtocolPeer {
	if budget == nil {
		budget = NewRequestBudget(BudgetConfig{})
	}
	return &ProtocolPeer{
		peer:   peer,
		rw:     rw,
		budget: budget,
		queue:  NewBroadcastQueue(BroadcastQueueMaxMsgs, BroadcastQueueMaxBytes),
	}
}

// ID returns the remote peer's NodeID.
func (pp *ProtocolPeer) ID() p2p.NodeID { return pp.peer.ID() }

// RemoteAddr returns the remote peer's network address string.
func (pp *ProtocolPeer) RemoteAddr() string {
	if pp == nil || pp.peer == nil {
		return ""
	}
	return pp.peer.RemoteAddr()
}

// RelayedMomentum identifies a momentum a peer passed on in a NewBlockMsg.
type RelayedMomentum struct {
	Hash   types.Hash
	Height uint64
	// Unimported reports that the Fetcher did not import it, or another one the
	// peer passed on at this Height, so that only a sync session can still get
	// the momentum the peer holds there.
	Unimported bool
}

// Head returns the highest (Hash, Height) the peer is known to hold.
func (pp *ProtocolPeer) Head() (types.Hash, uint64) {
	pp.headMu.RLock()
	h, ht := pp.headHash, pp.headHeight
	pp.headMu.RUnlock()
	return h, ht
}

// SetHead updates the peer's advertised head when height >= current headHeight.
func (pp *ProtocolPeer) SetHead(hash types.Hash, height uint64) {
	pp.headMu.Lock()
	if height >= pp.headHeight {
		pp.headHash = hash
		pp.headHeight = height
	}
	pp.headMu.Unlock()
}

// SetRelayed records a momentum the peer passed on in a NewBlockMsg.
//
// go-zenon up to v0.0.10 forwards a momentum before importing it, checking only
// that it holds the parent. So the message shows that the peer holds the parent,
// not that it holds, or will ever accept, the momentum itself: the parent
// becomes its head, and the momentum is only remembered as relayed.
func (pp *ProtocolPeer) SetRelayed(m *nom.Momentum) {
	if m == nil || m.Height == 0 {
		return
	}
	pp.headMu.Lock()
	if m.Height >= pp.relayed.Height {
		pp.relayed = RelayedMomentum{
			Hash:       m.Hash,
			Height:     m.Height,
			Unimported: pp.relayed.Unimported && m.Height == pp.relayed.Height,
		}
	}
	if m.Height-1 > pp.headHeight {
		pp.headHash = m.PreviousHash
		pp.headHeight = m.Height - 1
	}
	pp.headMu.Unlock()
}

// SetRelayedUnimported records that the Fetcher did not import a momentum of
// this height that the peer passed on (no-op when a higher one replaced it).
func (pp *ProtocolPeer) SetRelayedUnimported(height uint64) {
	pp.headMu.Lock()
	if pp.relayed.Height == height {
		pp.relayed.Unimported = true
	}
	pp.headMu.Unlock()
}

// HeadAndRelayed returns the highest height the peer is known to hold together
// with the highest momentum it passed on (zero if none). The latter is at most
// one above the former.
func (pp *ProtocolPeer) HeadAndRelayed() (uint64, RelayedMomentum) {
	pp.headMu.RLock()
	defer pp.headMu.RUnlock()
	return pp.headHeight, pp.relayed
}

// Budget returns the peer's RequestBudget.
func (pp *ProtocolPeer) Budget() *RequestBudget { return pp.budget }

// Queue returns the peer's BroadcastQueue.
func (pp *ProtocolPeer) Queue() *BroadcastQueue { return pp.queue }

// Disconnect disconnects the underlying p2p.Peer with reason.
func (pp *ProtocolPeer) Disconnect(reason p2p.DiscReason) {
	pp.queue.Close()
	pp.peer.Disconnect(reason)
}

func (pp *ProtocolPeer) writeMsg(code uint64, payload []byte) error {
	if len(payload) > MaxMessageSize {
		return ErrMsgTooLarge
	}
	pp.writeMu.Lock()
	defer pp.writeMu.Unlock()
	return pp.rw.WriteMsg(p2p.Msg{
		Code:    code,
		Size:    uint32(len(payload)),
		Payload: payload,
	})
}

// RequestHashesFromNumber sends GetBlockHashesFromNumberMsg (0x18).
func (pp *ProtocolPeer) RequestHashesFromNumber(from uint64, count uint64) error {
	if count > MaxHashFetch {
		count = MaxHashFetch
	}
	return pp.writeMsg(GetBlockHashesFromNumberMsg, EncodeGetBlockHashesFromNumberMsg(GetBlockHashesFromNumberData{
		Number: from,
		Amount: count,
	}))
}

// RequestHashes sends GetBlockHashesMsg (0x13).
func (pp *ProtocolPeer) RequestHashes(origin types.Hash, count uint64) error {
	if count > MaxHashFetch {
		count = MaxHashFetch
	}
	return pp.writeMsg(GetBlockHashesMsg, EncodeGetBlockHashesMsg(GetBlockHashesData{
		Origin: origin,
		Amount: count,
	}))
}

// RequestBlocks sends GetBlocksMsg (0x15).
func (pp *ProtocolPeer) RequestBlocks(hashes []types.Hash) error {
	if len(hashes) > MaxBlockFetch {
		hashes = hashes[:MaxBlockFetch]
	}
	payload, err := EncodeHashListMsg(hashes)
	if err != nil {
		return err
	}
	return pp.writeMsg(GetBlocksMsg, payload)
}

func (pp *ProtocolPeer) runWriter(ctx context.Context) {
	for {
		for {
			msg, ok := pp.queue.Pop()
			if !ok {
				break
			}
			if ctx.Err() != nil {
				return
			}
			if err := pp.writeMsg(msg.Code, msg.Payload); err != nil {
				return
			}
		}
		if pp.queue.IsClosed() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-pp.queue.Notify():
		}
	}
}

// Compile-time check that *ProtocolPeer implements SyncPeer.
var _ SyncPeer = (*ProtocolPeer)(nil)
