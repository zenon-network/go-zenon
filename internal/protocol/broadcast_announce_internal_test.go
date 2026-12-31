package protocol

import (
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

type legacyTestPeer struct{ p2p.Peer }

func (legacyTestPeer) ID() p2p.NodeID { return p2p.NodeID{1} }
func (legacyTestPeer) Legacy() bool   { return true }

// A legacy peer whose queue has no room for the full momentum is still sent the
// announcement.
func TestBroadcastMomentumAnnouncesWhenFullMomentumDoesNotFit(t *testing.T) {
	p := NewProtocolPeer(legacyTestPeer{}, nil, nil)
	pm := &ProtocolManager{peers: map[p2p.NodeID]*ProtocolPeer{p.ID(): p}}
	if err := p.queue.EnqueueTx(nil, make([]byte, BroadcastQueueMaxBytes-100)); err != nil {
		t.Fatalf("EnqueueTx: %v", err)
	}

	hash := types.Hash{2}
	pm.BroadcastMomentum(&nom.DetailedMomentum{Momentum: &nom.Momentum{Height: 2, Hash: hash}}, true)

	p.queue.Pop() // the filler
	msg, ok := p.queue.Pop()
	if !ok || msg.Code != NewBlockHashesMsg {
		t.Fatalf("queued message = (%#x, %v), want the announcement", msg.Code, ok)
	}
	if msgs, _ := p.queue.Stats(); msgs != 0 {
		t.Fatalf("%d more messages queued, want none", msgs)
	}
	if !p.queue.KnownBlocks().Has(hash) {
		t.Fatal("the announced momentum is not marked as known to the peer")
	}
}
