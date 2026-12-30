package protocol_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// gossipPeer is a remote peer whose incoming messages the test reads itself.
type gossipPeer struct {
	t  *testing.T
	rw *memMsgRW
}

// connectGossipPeer adds a peer at genesis, over legacy DevP2P or libp2p.
func (n *relayNet) connectGossipPeer(t *testing.T, legacy bool) *gossipPeer {
	t.Helper()
	n.next++
	_, rwNode, remote, rwPeer, _ := newMemPipe(makeNodeID(1), makeNodeID(n.next))
	remote.remote = fmt.Sprintf("%d.%d.1.1:35995", 11+n.next%200, n.next%250)
	remote.legacy = legacy
	want := n.pm.PeerCount() + 1
	go func() { _ = n.pm.HandlePeer(remote, rwNode) }()
	p := &gossipPeer{t: t, rw: rwPeer}
	p.send(protocol.StatusMsg, protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: 61,
		NetworkID:       uint32(n.env.params.ChainIdentifier()),
		TD:              n.env.genesis.Height,
		CurrentBlock:    n.env.genesis.Hash,
		GenesisBlock:    n.env.genesis.Hash,
	}))
	waitFor(t, "peer to connect", func() bool { return n.pm.PeerCount() == want })
	return p
}

func (p *gossipPeer) send(code uint64, payload []byte) {
	p.t.Helper()
	if err := p.rw.WriteMsg(p2p.Msg{Code: code, Size: uint32(len(payload)), Payload: payload}); err != nil {
		p.t.Fatalf("send %#x: %v", code, err)
	}
}

// next returns the next message with one of codes.
func (p *gossipPeer) next(codes ...uint64) p2p.Msg {
	p.t.Helper()
	for {
		msg := receive(p.t, fmt.Sprintf("message %#x", codes), p.rw.in)
		if slices.Contains(codes, msg.Code) {
			return msg
		}
	}
}

// gossip is a momentum as a peer was told of it.
type gossip struct {
	full bool // NewBlockMsg, otherwise NewBlockHashesMsg
	hash types.Hash
}

func (p *gossipPeer) nextGossip() gossip {
	p.t.Helper()
	msg := p.next(protocol.NewBlockMsg, protocol.NewBlockHashesMsg)
	if msg.Code == protocol.NewBlockMsg {
		nb, err := protocol.DecodeNewBlockMsg(msg.Payload)
		if err != nil {
			p.t.Fatalf("DecodeNewBlockMsg: %v", err)
		}
		return gossip{full: true, hash: nb.Momentum.Hash}
	}
	hashes, err := protocol.DecodeHashListMsg(msg.Payload, protocol.MaxHashFetch)
	if err != nil || len(hashes) != 1 {
		p.t.Fatalf("announcement = %v, %v, want one hash", hashes, err)
	}
	return gossip{hash: hashes[0]}
}

// produce imports count momentums on top of the local head and broadcasts each.
func (n *relayNet) produce(t *testing.T, count int) []*nom.DetailedMomentum {
	t.Helper()
	dms := n.extend(n.env.genesis, count, 10)
	if _, err := n.pm.ReorgManager().ApplyBatch(context.Background(), p2p.NodeID{}, dms); err != nil {
		t.Fatalf("import own momentums: %v", err)
	}
	for _, dm := range dms {
		n.pm.BroadcastMomentum(dm, true)
	}
	return dms
}

// A legacy peer is sent the announcement after the full momentum, a libp2p peer
// only the full momentum. The second momentum shows that nothing else follows.
func TestBroadcastMomentumAnnouncesToLegacyPeersToo(t *testing.T) {
	n := newRelayNet(t, 0, nil)
	legacy, modern := n.connectGossipPeer(t, true), n.connectGossipPeer(t, false)
	dms := n.produce(t, 2)
	for i, dm := range dms {
		h := dm.Momentum.Hash
		for _, want := range []gossip{{true, h}, {false, h}} {
			if got := legacy.nextGossip(); got != want {
				t.Fatalf("legacy peer, momentum %d: got %+v, want %+v", i, got, want)
			}
		}
		if got, want := modern.nextGossip(), (gossip{true, h}); got != want {
			t.Fatalf("libp2p peer, momentum %d: got %+v, want %+v", i, got, want)
		}
	}
}

// go-zenon v0.0.10 ignores a NewBlockMsg while it is not synced and asks for the
// announced momentum instead.
func TestLegacyPeerThatIgnoresNewBlockMsgGetsTheMomentum(t *testing.T) {
	n := newRelayNet(t, 0, nil)
	peer := n.connectGossipPeer(t, true)
	dm := n.produce(t, 1)[0]

	request, err := protocol.DecodeHashListMsg(peer.next(protocol.NewBlockHashesMsg).Payload, protocol.MaxHashFetch)
	if err != nil {
		t.Fatalf("DecodeHashListMsg: %v", err)
	}
	payload, err := protocol.EncodeHashListMsg(request)
	if err != nil {
		t.Fatalf("EncodeHashListMsg: %v", err)
	}
	peer.send(protocol.GetBlocksMsg, payload)
	blocks, err := protocol.DecodeBlocksMsg(peer.next(protocol.BlocksMsg).Payload)
	if err != nil {
		t.Fatalf("DecodeBlocksMsg: %v", err)
	}
	if len(blocks) != 1 || blocks[0].Momentum.Hash != dm.Momentum.Hash {
		t.Fatalf("served %d momentums, want the announced one", len(blocks))
	}
}

// Beyond the full-momentum fanout a legacy peer is sent the announcement once.
func TestBroadcastMomentumFanoutToLegacyPeers(t *testing.T) {
	const count = 14
	n := newRelayNet(t, 0, nil)
	peers := make([]*gossipPeer, count)
	for i := range peers {
		peers[i] = n.connectGossipPeer(t, true)
	}
	for i, dm := range n.produce(t, 2) {
		h, full := dm.Momentum.Hash, 0
		for j, p := range peers {
			got := p.nextGossip()
			if got == (gossip{true, h}) {
				full++
				got = p.nextGossip()
			}
			if got != (gossip{false, h}) {
				t.Fatalf("peer %d, momentum %d: got %+v, want its announcement", j, i, got)
			}
		}
		if want := protocol.MomentumBroadcastFanout(count); full != want {
			t.Fatalf("momentum %d sent in full to %d peers, want %d", i, full, want)
		}
	}
}

// A node that is sent a momentum and its announcement does not download the
// momentum a second time.
func TestAnnouncedMomentumIsNotDownloadedTwice(t *testing.T) {
	n := newRelayNet(t, 0, nil)
	peer := n.connectGossipPeer(t, true)
	announce := func(h types.Hash) {
		t.Helper()
		payload, err := protocol.EncodeHashListMsg([]types.Hash{h})
		if err != nil {
			t.Fatalf("EncodeHashListMsg: %v", err)
		}
		peer.send(protocol.NewBlockHashesMsg, payload)
	}
	for _, dm := range n.extend(n.env.genesis, 10, 10) {
		payload, err := protocol.EncodeNewBlockMsg(protocol.NewBlockData{Momentum: dm.Momentum, AccountBlocks: dm.AccountBlocks})
		if err != nil {
			t.Fatalf("EncodeNewBlockMsg: %v", err)
		}
		peer.send(protocol.NewBlockMsg, payload)
		announce(dm.Momentum.Hash)
		waitFor(t, "the momentum to import", func() bool { return n.atTip(dm.Momentum) })
	}

	// The first request is for a momentum that was announced only.
	unknown := makeHash(4242)
	announce(unknown)
	got, err := protocol.DecodeHashListMsg(peer.next(protocol.GetBlocksMsg).Payload, protocol.MaxHashFetch)
	if err != nil || !slices.Equal(got, []types.Hash{unknown}) {
		t.Fatalf("requested %v, %v, want only %s", got, err, unknown)
	}
}
