package protocol_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Regression tests for #76 (LUP-140) at the protocol layer: a batch rejected
// for a local index/cache/storage reason must not cost the honest origin peer
// anything, and ErrCanonicalStateUncertain must stop all canonical writes.

var (
	errProtoInjectedCommit       = errors.New("test: injected batch commit failure")
	errProtoInjectedRollbackRead = errors.New("test: injected rollback patch read failure")
)

// protoFaultEngine wraps a KVEngine. While failCommitHeight is non-zero it
// fails every batch commit that writes the VersionedStore rollback patch of
// that height (that is, commits the height) and runs onCommitFailed. While
// failRollbackReads is set it fails every Get of a rollback patch key.
type protoFaultEngine struct {
	storage.KVEngine
	failCommitHeight  atomic.Uint64
	failRollbackReads atomic.Bool
	onCommitFailed    func()
	commitAttempts    atomic.Int64
}

func protoRollbackPatchKey(h uint64) []byte {
	k := make([]byte, 9)
	k[0] = storage.PrefixRollback
	binary.BigEndian.PutUint64(k[1:], h)
	return k
}

func (e *protoFaultEngine) Get(key []byte) ([]byte, io.Closer, error) {
	if e.failRollbackReads.Load() && len(key) == 9 && key[0] == storage.PrefixRollback {
		return nil, nil, errProtoInjectedRollbackRead
	}
	return e.KVEngine.Get(key)
}

func (e *protoFaultEngine) NewBatch() storage.KVBatch {
	return &protoFaultBatch{KVBatch: e.KVEngine.NewBatch(), eng: e}
}

type protoFaultBatch struct {
	storage.KVBatch
	eng  *protoFaultEngine
	fail bool
}

func (b *protoFaultBatch) Set(key, value []byte) error {
	if h := b.eng.failCommitHeight.Load(); h != 0 && bytes.Equal(key, protoRollbackPatchKey(h)) {
		b.fail = true
	}
	return b.KVBatch.Set(key, value)
}

func (b *protoFaultBatch) Commit(sync bool) error {
	b.eng.commitAttempts.Add(1)
	if b.fail {
		if f := b.eng.onCommitFailed; f != nil {
			f()
		}
		return errProtoInjectedCommit
	}
	return b.KVBatch.Commit(sync)
}

func newProtoPipelineAndReorg(t *testing.T, env *protoTestEnv) *protocol.ReorgManager {
	t.Helper()
	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		HotCache:     env.hotCache,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("pipeline.New: %v", err)
	}
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		AccountPool:  env.ap,
		MomentumVM:   env.mvm,
		Pipeline:     pipe,
		Params:       env.params,
		Clock:        env.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}
	return rm
}

// servingSyncPeer serves a fixed chain (heights 2..) to a Downloader, replying
// to hash requests newest-first like GetBlockHashesFromNumberMsg.
func servingSyncPeer(dl **protocol.Downloader, id p2p.NodeID, chainMoms []*nom.DetailedMomentum) *trackingSyncPeer {
	byHash := make(map[types.Hash]*nom.DetailedMomentum, len(chainMoms))
	for _, dm := range chainMoms {
		byHash[dm.Momentum.Hash] = dm
	}
	tip := chainMoms[len(chainMoms)-1].Momentum
	peer := &trackingSyncPeer{id: id, headHash: tip.Hash, headHeight: tip.Height}
	peer.onReqHashes = func(from, count uint64) error {
		var hashes []types.Hash
		for i := len(chainMoms) - 1; i >= 0; i-- {
			if h := chainMoms[i].Momentum.Height; h >= from && h < from+count {
				hashes = append(hashes, chainMoms[i].Momentum.Hash)
			}
		}
		(*dl).DeliverHashes(id, hashes)
		return nil
	}
	peer.onReqBlocks = func(hashes []types.Hash) error {
		var blocks []*nom.DetailedMomentum
		for _, h := range hashes {
			if dm, ok := byHash[h]; ok {
				blocks = append(blocks, dm)
			}
		}
		(*dl).DeliverBlocks(id, blocks)
		return nil
	}
	return peer
}

// TestDownloaderLocalImportFailureKeepsHonestOrigin covers a valid batch from
// an honest peer that is rejected because a local index is out of sync. The
// failure is recovered locally, so the session ends without dropping,
// disconnecting, quarantining, or marking the origin unproductive, without
// OnFatalError, and the next session imports the same batch.
func TestDownloaderLocalImportFailureKeepsHonestOrigin(t *testing.T) {
	t.Run("classification", func(t *testing.T) {
		clk := common.NewMockClock(time.Unix(int64(protoTestGenesisTs), 0).UTC())
		genHash := makeHash(1)
		dm2 := authenticHeader(2, genHash)
		localErr := fmt.Errorf("import: %w", fmt.Errorf("%w: disk full", chain.ErrLocalStateFailure))

		var fatal error
		var dropped bool
		dl := protocol.NewDownloader(protocol.DownloaderConfig{
			CurrentHead: func() (types.Hash, uint64) { return genHash, 1 },
			HasMomentum: func(h types.Hash) bool { return h == genHash },
			ImportBatch: func(context.Context, protocol.BatchAttribution, []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
				return protocol.ReorgOutcome{}, localErr
			},
			OnDropPeer:   func(p2p.NodeID, p2p.DiscReason) { dropped = true },
			OnFatalError: func(err error) { fatal = err },
			Clock:        clk,
		})
		peer := servingSyncPeer(&dl, makeNodeID(1276), []*nom.DetailedMomentum{dm2})
		dl.RegisterPeer(peer)

		err := dl.SynchroniseWith(context.Background(), peer)
		if !errors.Is(err, protocol.ErrSyncLocalImportFailure) || !errors.Is(err, chain.ErrLocalStateFailure) {
			t.Fatalf("SynchroniseWith err = %v, want ErrSyncLocalImportFailure wrapping the local failure", err)
		}
		if errors.Is(err, protocol.ErrSyncOriginRejected) {
			t.Fatalf("SynchroniseWith err = %v: honest origin reported as rejected", err)
		}
		if disc, _ := peer.isDisconnected(); disc || dropped || dl.IsUnproductive(peer.id) {
			t.Fatalf("honest origin penalized for a local failure (disc=%v dropped=%v unproductive=%v)",
				disc, dropped, dl.IsUnproductive(peer.id))
		}
		if fatal != nil {
			t.Fatalf("OnFatalError(%v) for a recovered local failure", fatal)
		}
	})

	t.Run("recovered-local-index-error", func(t *testing.T) {
		env := newProtoTestEnv(t, nil)
		defer env.close()
		rm := newProtoPipelineAndReorg(t, env)
		chainMoms := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 3, 10)

		// A stray local TimestampIndex entry makes the coalesced commit of the
		// peer's valid batch fail locally. CommitCoalescedBatch rejects the
		// batch before publishing it and rebuilds the index from NomStore.
		if err := env.mp.TimestampIndex().AppendWithHash(2, env.genesis.TimestampUnix+5, types.Hash{0x7e}); err != nil {
			t.Fatalf("inject stray TimestampIndex entry: %v", err)
		}

		var fatal error
		var dropped bool
		dl := protocol.NewDownloader(protocol.DownloaderConfig{
			CurrentHead:  func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
			HasMomentum:  func(h types.Hash) bool { return h == env.genesis.Hash },
			ImportBatch:  rm.ApplyAttributedBatch,
			OnDropPeer:   func(p2p.NodeID, p2p.DiscReason) { dropped = true },
			OnFatalError: func(err error) { fatal = err },
			Clock:        env.clock,
		})
		peer := servingSyncPeer(&dl, makeNodeID(1277), chainMoms)
		dl.RegisterPeer(peer)

		err := dl.SynchroniseWith(context.Background(), peer)
		if !errors.Is(err, protocol.ErrSyncLocalImportFailure) || !errors.Is(err, chain.ErrIndexOutOfSync) {
			t.Fatalf("SynchroniseWith err = %v, want ErrSyncLocalImportFailure wrapping the local index failure", err)
		}
		if errors.Is(err, protocol.ErrSyncOriginRejected) || errors.Is(err, chain.ErrCanonicalStateUncertain) {
			t.Fatalf("SynchroniseWith err = %v: want a non-fatal local failure that does not reject the origin", err)
		}
		if _, rejected := protocol.IsSideChainRejected(err); rejected {
			t.Fatalf("SynchroniseWith err = %v: local failure attributed to the origin", err)
		}
		if disc, _ := peer.isDisconnected(); disc || dropped || dl.IsUnproductive(peer.id) || rm.Quarantine().IsQuarantined(peer.id) {
			t.Fatalf("honest origin penalized (disc=%v dropped=%v unproductive=%v quarantined=%v)",
				disc, dropped, dl.IsUnproductive(peer.id), rm.Quarantine().IsQuarantined(peer.id))
		}
		if fatal != nil {
			t.Fatalf("OnFatalError(%v) for a recovered local failure", fatal)
		}
		if env.mp.Height() != 1 {
			t.Fatalf("frontier height = %d, want 1 (rejected batch never published)", env.mp.Height())
		}
		if got := env.mp.TimestampIndex().Identifier(); got != env.genesis.Identifier() {
			t.Fatalf("TimestampIndex identifier = %+v, want resynced %+v", got, env.genesis.Identifier())
		}

		// The next session imports the same batch from the same origin.
		if err := dl.SynchroniseWith(context.Background(), peer); err != nil {
			t.Fatalf("second SynchroniseWith: %v", err)
		}
		tip := chainMoms[len(chainMoms)-1].Momentum
		if env.mp.Height() != tip.Height || env.mp.Hash() != tip.Hash {
			t.Fatalf("frontier = (%d,%s), want (%d,%s)", env.mp.Height(), env.mp.Hash(), tip.Height, tip.Hash)
		}
	})
}

// TestReorgCanonicalStateUncertainSkipsCanonicalRestore covers the fail-stop
// contract on the side-chain path. When importing the side chain returns
// ErrCanonicalStateUncertain, ApplyBatch must return it at once, without
// restoreCanonicalLocked re-inserting the old canonical branch (or any other
// canonical write) and without blaming the origin.
func TestReorgCanonicalStateUncertainSkipsCanonicalRestore(t *testing.T) {
	nomEng := &protoFaultEngine{KVEngine: storage.NewMemEngine()}
	cacheEng := &protoFaultEngine{KVEngine: storage.NewMemEngine()}
	env := newProtoTestEnvWithEngines(t, nil, nomEng, cacheEng)
	defer env.close()

	env.appendEmptyMomentum(t, 10)
	env.appendEmptyMomentum(t, 10)
	if env.mp.Height() != 3 {
		t.Fatalf("canonical height = %d, want 3", env.mp.Height())
	}
	rm := newProtoPipelineAndReorg(t, env)
	side := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 3, 7) // 2'..4'

	// The side chain's NomStore commit succeeds, and the ChainCache engine write
	// for it (prepared before, written after the NomStore commit; it writes the
	// height-2 rollback patch) then fails. CommitCoalescedBatch rolls its own
	// batch back to the fork point and the import returns
	// ErrCanonicalStateUncertain.
	var nomAttemptsAtFailure atomic.Int64
	cacheEng.onCommitFailed = func() {
		nomAttemptsAtFailure.CompareAndSwap(0, nomEng.commitAttempts.Load()) // first failure only
	}
	cacheEng.failCommitHeight.Store(2)
	origin := makeNodeID(1278)
	_, err := rm.ApplyBatch(context.Background(), origin, side)
	extraWrites := nomEng.commitAttempts.Load() - nomAttemptsAtFailure.Load()
	cacheEng.failCommitHeight.Store(0)

	if !errors.Is(err, chain.ErrCanonicalStateUncertain) || !errors.Is(err, errProtoInjectedCommit) {
		t.Fatalf("ApplyBatch err = %v, want ErrCanonicalStateUncertain from the side-chain ChainCache write", err)
	}
	if nomAttemptsAtFailure.Load() == 0 {
		t.Fatalf("the side-chain ChainCache write was never attempted")
	}
	// Exactly one NomStore write follows the failure: CommitCoalescedBatch
	// rolling back the side-chain batch it had just published. Restoring the
	// old canonical branch would add more and move the frontier off the fork
	// point.
	if extraWrites != 1 {
		t.Fatalf("%d NomStore writes after the ChainCache write failed, want 1 (the rejected batch's own rollback, no canonical restore)", extraWrites)
	}
	if env.mp.Height() != 1 || env.mp.Hash() != env.genesis.Hash {
		t.Fatalf("frontier = (%d,%s), want left at the fork point (1,%s)", env.mp.Height(), env.mp.Hash(), env.genesis.Hash)
	}
	if _, rejected := protocol.IsSideChainRejected(err); rejected || rm.Quarantine().IsQuarantined(origin) {
		t.Fatalf("ApplyBatch err = %v: uncertain local state blamed on the origin", err)
	}
	// The AccountPool reorg admission fence (LUP-196) is poisoned, not
	// reopened: nothing may be admitted on top of uncertain state.
	halted := env.ap.AdmissionHaltedError()
	if !errors.Is(halted, chain.ErrAccountPoolAdmissionHalted) || !errors.Is(halted, chain.ErrCanonicalStateUncertain) {
		t.Fatalf("AdmissionHaltedError = %v after the fail-stop, want ErrAccountPoolAdmissionHalted + ErrCanonicalStateUncertain", halted)
	}
	if env.ap.ReorgWindowOpen() {
		t.Fatalf("reorg window still open after the fail-stop")
	}
}
