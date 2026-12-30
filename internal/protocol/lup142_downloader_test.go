package protocol_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// historyUnavailableSealVerifier fails every seal check with a wrapped
// chain.ErrHistoricalSporkStateUnavailable while unavailable is set, standing
// in for a verifier that cannot read the historical spork state it needs.
type historyUnavailableSealVerifier struct {
	unavailable atomic.Bool
	calls       atomic.Int32
}

func (s *historyUnavailableSealVerifier) VerifySeal(_ *chain.MomentumStore, m *nom.Momentum) error {
	s.calls.Add(1)
	if s.unavailable.Load() {
		return fmt.Errorf("verify seal at %d: %w", m.Height, chain.ErrHistoricalSporkStateUnavailable)
	}
	return nil
}

func (s *historyUnavailableSealVerifier) MaxReorgDepth(frontierHeight, finalizedHeight uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontierHeight, finalizedHeight)
}

// TestLUP142_DownloaderKeepsOriginWhenHistoricalSporkStateUnavailable covers
// the Codex review finding on issue #78 (LUP-142): when importing a synced
// batch fails because this node cannot read historical spork state, the error
// is local. The downloader used to treat every non-deferred import error as a
// batch rejection and drop the session origin (disconnect + 1-minute
// unproductive backoff), punishing an honest peer for this node's fault.
//
// The error is injected at the verifier seam, so it reaches the downloader the
// way a real one would: wrapped by vmerr.InternalError in
// VerifyMomentumTransaction and passed through ReorgManager.classifyImportError.
func TestLUP142_DownloaderKeepsOriginWhenHistoricalSporkStateUnavailable(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	batch := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 12, 10)
	hashesByNum := make(map[uint64]types.Hash, len(batch))
	blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, len(batch))
	for _, dm := range batch {
		hashesByNum[dm.Momentum.Height] = dm.Momentum.Hash
		blocksByHash[dm.Momentum.Hash] = dm
	}
	tip := batch[len(batch)-1].Momentum

	seal := &historyUnavailableSealVerifier{}
	seal.unavailable.Store(true)
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		MomentumVM:   env.mvm,
		SealVerifier: seal,
		Params:       env.params,
		Clock:        env.clock,
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	var dropped, fatal atomic.Int32
	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
		HasMomentum: func(h types.Hash) bool {
			ms, rel := env.mp.GetFrontierMomentumStore()
			if ms == nil {
				return false
			}
			defer rel()
			m, err := ms.ByHash(h)
			return err == nil && m != nil
		},
		ImportBatch:  rm.ApplyAttributedBatch,
		Quarantine:   rm.Quarantine(),
		OnDropPeer:   func(p2p.NodeID, p2p.DiscReason) { dropped.Add(1) },
		OnFatalError: func(error) { fatal.Add(1) },
		Clock:        env.clock,
	})

	origin := &mockSyncPeer{
		id:           makeNodeID(1420),
		headHash:     tip.Hash,
		headHeight:   tip.Height,
		hashesByNum:  hashesByNum,
		blocksByHash: blocksByHash,
		dl:           dl,
	}
	dl.RegisterPeer(origin)

	err = dl.SynchroniseWith(context.Background(), origin)
	if err == nil {
		t.Fatalf("SynchroniseWith = nil, want the local history error")
	}
	if seal.calls.Load() == 0 {
		t.Fatalf("seal verifier never ran: the batch did not reach verification")
	}
	if !errors.Is(err, chain.ErrHistoricalSporkStateUnavailable) || !errors.Is(err, vmerr.ErrVerifierInternal) {
		t.Fatalf("SynchroniseWith err = %v, want vmerr.InternalError wrapping ErrHistoricalSporkStateUnavailable", err)
	}
	if errors.Is(err, protocol.ErrSyncOriginRejected) {
		t.Fatalf("SynchroniseWith err = %v must not report the origin as rejected", err)
	}
	if _, ok := protocol.IsSideChainRejected(err); ok {
		t.Fatalf("SynchroniseWith err = %v must not be a SideChainRejected verdict", err)
	}
	if env.mp.Height() != 1 {
		t.Fatalf("height = %d after the failed import, want 1", env.mp.Height())
	}

	// The honest origin is not penalized in any way.
	if disc, reason := origin.isDisconnected(); disc {
		t.Fatalf("origin disconnected (reason %v) for a local error", reason)
	}
	if n := dropped.Load(); n != 0 {
		t.Fatalf("OnDropPeer called %d times, want 0", n)
	}
	if dl.IsUnproductive(origin.id) {
		t.Fatalf("origin placed on unproductive backoff for a local error")
	}
	if rm.Quarantine().IsQuarantined(origin.id) {
		t.Fatalf("origin quarantined for a local error")
	}
	if n := fatal.Load(); n != 0 {
		t.Fatalf("OnFatalError called %d times, want 0 (the node is not halted)", n)
	}
	if peer, target, ok := dl.SelectSyncPeer(); !ok || peer.ID() != origin.id || target != tip.Height {
		t.Fatalf("SelectSyncPeer = (%v, %d, %v), want the origin at %d still eligible", peer, target, ok, tip.Height)
	}

	// Once this node can read its history again, the same peer syncs it.
	seal.unavailable.Store(false)
	if err := dl.SynchroniseWith(context.Background(), origin); err != nil {
		t.Fatalf("SynchroniseWith after recovery: %v", err)
	}
	if env.mp.Height() != tip.Height {
		t.Fatalf("height = %d after recovery, want %d", env.mp.Height(), tip.Height)
	}
}
