package node

import (
	"context"
	"net"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
)

// nodeNetworkProvider adapts Node's P2P SwitcherServer to rpc.NetworkProvider
// for stats.networkInfo (spec/08 §3.2).
type nodeNetworkProvider struct {
	node *Node
}

func (p *nodeNetworkProvider) NetworkInfo() rpc.NetworkInfoResponse {
	if p == nil || p.node == nil {
		return rpc.NetworkInfoResponse{
			Peers: []rpc.PeerNetworkInfo{},
			Self: rpc.PeerNetworkInfo{
				IP:   "127.0.0.1",
				Name: "*self*",
			},
		}
	}

	p.node.stateMu.RLock()
	srv := p.node.p2pServer
	selfID := p.node.selfNodeID
	p.node.stateMu.RUnlock()

	var selfPub string
	if srv != nil {
		selfPub = srv.SelfID().Hex()
	} else if !selfID.IsZero() {
		selfPub = selfID.Hex()
	}

	var peerInfos []p2p.PeerInfo
	if srv != nil {
		peerInfos = srv.Peers()
	}
	peers := make([]rpc.PeerNetworkInfo, 0, len(peerInfos))
	for _, pi := range peerInfos {
		peers = append(peers, rpc.PeerNetworkInfo{
			PublicKey: pi.ID.Hex(),
			IP:        extractPeerIP(pi.RemoteAddr),
			Name:      pi.Name,
		})
	}

	return rpc.NetworkInfoResponse{
		NumPeers: len(peers),
		Peers:    peers,
		Self: rpc.PeerNetworkInfo{
			PublicKey: selfPub,
			IP:        "127.0.0.1",
			Name:      "*self*",
		},
	}
}

func extractPeerIP(remoteAddr string) string {
	if remoteAddr == "" {
		return ""
	}
	if strings.HasPrefix(remoteAddr, "/") {
		parts := strings.Split(remoteAddr, "/")
		for i := 1; i+1 < len(parts); i++ {
			switch parts[i] {
			case "ip4", "ip6", "dns", "dns4", "dns6", "dnsaddr":
				return parts[i+1]
			}
		}
	}
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return host
	}
	return remoteAddr
}

// nodeSyncProvider adapts Node's ProtocolManager to rpc.SyncProvider for
// stats.syncInfo (spec/08 §3.2).
type nodeSyncProvider struct {
	node *Node
}

func (p *nodeSyncProvider) SyncInfo() protocol.SyncInfo {
	if p == nil || p.node == nil {
		return protocol.SyncInfo{State: protocol.SyncStateNotEnoughPeers}
	}
	p.node.stateMu.RLock()
	pm := p.node.protoMgr
	mp := p.node.momentumPool
	p.node.stateMu.RUnlock()

	if pm != nil {
		return pm.SyncInfo()
	}
	var curH uint64
	if mp != nil {
		curH = mp.Height()
	}
	return protocol.SyncInfo{
		State:         protocol.SyncStateSyncDone,
		CurrentHeight: curH,
		TargetHeight:  curH,
	}
}

// buildRPCBackend constructs the complete rpc.Backend wired to all live
// subsystems of n.
func (n *Node) buildRPCBackend() rpc.Backend {
	return rpc.Backend{
		MomentumPool: n.momentumPool,
		AccountPool:  n.accountPool,
		ChainCache:   n.chainCache,
		Consensus:    n.consensus,
		Supervisor:   n.supervisor,
		Params:       n.params,
		Network:      &nodeNetworkProvider{node: n},
		Sync:         &nodeSyncProvider{node: n},
		SubmitTx:     n.submitExternalTx,
		Process: rpc.ProcessInfo{
			Version: n.version,
			Commit:  n.commit,
		},
		Clock: n.clock,
	}
}

func (n *Node) submitExternalTx(ctx context.Context, blk *nom.AccountBlock) error {
	n.stateMu.RLock()
	pm := n.protoMgr
	n.stateMu.RUnlock()
	if pm == nil {
		return ErrNodeStopped
	}
	return pm.Mempool().DisseminateBlock(ctx, blk)
}
