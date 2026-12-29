package protocol_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

func newReorgModeHarness(t *testing.T, usePipeline bool, maxBatch int, extraKeys []pKey) (*protoTestEnv, *protocol.ReorgManager, *reorgLockProbeListener) {
	t.Helper()
	env := newProtoTestEnv(t, extraKeys)
	listener := &reorgLockProbeListener{mp: env.mp}
	env.mp.RegisterListener(listener)

	var pipe *pipeline.Pipeline
	if usePipeline {
		var err error
		pipe, err = pipeline.New(pipeline.Config{
			MomentumPool:     env.mp,
			NomStore:         env.nomStore,
			HotCache:         env.hotCache,
			MomentumVM:       env.mvm,
			Params:           env.params,
			Clock:            env.clock,
			MaxBatchSize:     maxBatch,
			PreverifyWorkers: 2,
			PrefetchWorkers:  2,
			SealVerifier:     nopSealVerifier{},
		})
		if err != nil {
			env.close()
			t.Fatalf("pipeline.New: %v", err)
		}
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
		env.close()
		t.Fatalf("NewReorgManager: %v", err)
	}
	return env, rm, listener
}

// TestReorgSideChainKeepsWinningPrefixOnLateFailure covers A4 Case A:
// canonical chain 1..7, fork at 5; side chain [6', 7', 8', 9'] has a valid
// prefix [6', 7', 8'] that strictly surpasses old height 7, while 9' fails
// (future timestamp, bad ChangesHash, or bad Ed25519 signature).
// The winning prefix 6'..8' MUST stay committed (with callbacks delivered
// outside L1, finality updated, stale AccountPool blocks pruned), while the
// error for 9' is still returned and attributed to the deliverer of 9'.
func TestReorgSideChainKeepsWinningPrefixOnLateFailure(t *testing.T) {
	type failKind int
	const (
		failFutureTimestamp failKind = iota
		failBadChangesHash
		failBadStaticSignature
	)
	modes := []struct {
		name        string
		usePipeline bool
		maxBatch    int
	}{
		{name: "direct", usePipeline: false},
		{name: "pipeline_single_chunk", usePipeline: true, maxBatch: 16},
		{name: "pipeline_multi_chunk", usePipeline: true, maxBatch: 2},
	}
	kinds := []struct {
		name string
		kind failKind
	}{
		{name: "future_timestamp", kind: failFutureTimestamp},
		{name: "bad_changes_hash", kind: failBadChangesHash},
		{name: "bad_static_sig", kind: failBadStaticSignature},
	}

	for _, mode := range modes {
		for _, tc := range kinds {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				alice := makePKey(81)
				bob := makePKey(82)
				env, rm, listener := newReorgModeHarness(t, mode.usePipeline, mode.maxBatch, []pKey{alice, bob})
				defer env.close()

				// Canonical heights 1..7.
				moms := []*nom.Momentum{env.genesis}
				for i := 0; i < 6; i++ {
					moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
				}
				// Advance clock slightly past height 7 so timestamps up to 8' are
				// valid while a far-future 9' triggers ErrMTimestampInTheFuture.
				env.clock.Advance(60 * time.Second)

				// Place an uncommitted block acknowledging height 7 (non-canonical
				// after reorg) to verify post-reorg AccountPool pruning runs.
				ms, rel := env.mp.GetFrontierMomentumStore()
				staleBlk := signPUserBlock(t, alice, &nom.AccountBlock{
					Version:              1,
					ChainIdentifier:      env.params.ChainIdentifier(),
					BlockType:            nom.BlockTypeUserSend,
					Height:               1,
					MomentumAcknowledged: moms[6].Identifier(),
					Address:              alice.addr,
					ToAddress:            bob.addr,
					Amount:               common.FromUint64(5),
					TokenStandard:        types.ZnnTokenStandard,
					FusedPlasma:          21_000,
				})
				vctx := verifier.NewPoolContext(env.mp, env.ap, env.params)
				abTx, err := env.sup.ApplyBlock(vctx, staleBlk, supervisor.ApplyOptions{
					StrictPoW:     true,
					External:      true,
					MomentumStore: ms,
					StoreLoader:   env.mp.GetMomentumStoreAt,
				})
				rel()
				if err != nil {
					t.Fatalf("ApplyBlock staleBlk: %v", err)
				}
				if err := env.ap.AddAccountBlockTransaction(abTx, false, pow.MinResourcePrice, pow.MinResourcePrice); err != nil {
					t.Fatalf("AddAccountBlockTransaction: %v", err)
				}

				// Install a finality hook that tracks height - 3 so we also
				// confirm finality advances to the winning prefix (8 - 3 = 5).
				env.mp.SetFinalityHook(func(h uint64) uint64 {
					if h > 3 {
						return h - 3
					}
					return 0
				})

				// Fork at height 5 (moms[4]): sideChain = [6', 7', 8', 9'].
				side := buildForkChain(t, env.producer, env.params.ChainIdentifier(), moms[4], 4, 11)
				switch tc.kind {
				case failFutureTimestamp:
					side[3].Momentum.TimestampUnix = uint64(env.clock.Now().Unix()) + 600
					side[3].Momentum.Hash = side[3].Momentum.ComputeHash()
					side[3].Momentum.Signature = ed25519.Sign(env.producer.priv, side[3].Momentum.Hash[:])
				case failBadChangesHash:
					side[3].Momentum.ChangesHash[0] ^= 0xff
					side[3].Momentum.Hash = side[3].Momentum.ComputeHash()
					side[3].Momentum.Signature = ed25519.Sign(env.producer.priv, side[3].Momentum.Hash[:])
				case failBadStaticSignature:
					side[3].Momentum.Signature[0] ^= 0xff
				}

				listener.mu.Lock()
				listener.inserted = nil
				listener.deleted = nil
				listener.mu.Unlock()

				session := makeNodeID(8100)
				deliverers := []p2p.NodeID{makeNodeID(8101), makeNodeID(8102), makeNodeID(8103), makeNodeID(8104)}
				outcome, err := rm.ApplyAttributedBatch(context.Background(), protocol.BatchAttribution{
					Session:    session,
					Deliverers: deliverers,
				}, side)

				// A future timestamp depends on the local clock and rejects nobody.
				rej, ok := protocol.IsSideChainRejected(err)
				if ok != (tc.kind != failFutureTimestamp) {
					t.Fatalf("SideChainRejected = %v for failing tail 9', got %v", ok, err)
				}
				if outcome.Imported != 3 || !outcome.Reorged || outcome.RolledBack != 2 ||
					outcome.NewHeight != 8 || outcome.NewHash != side[2].Momentum.Hash {
					t.Fatalf("outcome = %+v, want Imported=3 Reorged=true RolledBack=2 NewHeight=8 NewHash=%s",
						outcome, side[2].Momentum.Hash)
				}
				if env.mp.Height() != 8 || env.mp.Hash() != side[2].Momentum.Hash {
					t.Fatalf("frontier = (%d,%s), want (8,%s)", env.mp.Height(), env.mp.Hash(), side[2].Momentum.Hash)
				}
				if env.mp.FinalizedHeight() != 5 {
					t.Fatalf("FinalizedHeight = %d, want 5 (8 - 3)", env.mp.FinalizedHeight())
				}
				if env.ap.HasUncommittedBlocks(alice.addr) {
					t.Fatalf("stale AccountPool block acknowledging rolled-back height 7 must be pruned")
				}

				// Attribution: honest deliverers of 6'..8' must NOT be quarantined.
				for i := 0; i < 3; i++ {
					if rm.Quarantine().IsQuarantined(deliverers[i]) {
						t.Fatalf("honest deliverer %d was wrongly quarantined", i)
					}
				}
				switch tc.kind {
				case failFutureTimestamp:
					if !errors.Is(err, vmerr.ErrMTimestampInTheFuture) {
						t.Fatalf("err = %v, want ErrMTimestampInTheFuture", err)
					}
					if rm.Rejected().Contains(side[3].Momentum.Hash) {
						t.Fatalf("clock-dependent future timestamp must NOT blacklist hash of 9'")
					}
					if rm.Quarantine().IsQuarantined(deliverers[3]) || rm.Quarantine().IsQuarantined(session) {
						t.Fatalf("clock-dependent future timestamp must NOT quarantine anyone")
					}
					// Once the clock catches up, 9' imports cleanly on top of 8'.
					env.clock.Advance(600 * time.Second)
					extOut, extErr := rm.ApplyBatch(context.Background(), makeNodeID(8199), side[3:4])
					if extErr != nil || extOut.Imported != 1 || env.mp.Height() != 9 {
						t.Fatalf("follow-up import of 9' after clock catch-up = (%+v, %v) height=%d", extOut, extErr, env.mp.Height())
					}
				case failBadChangesHash:
					if !rm.Rejected().Contains(side[3].Momentum.Hash) {
						t.Fatalf("bad ChangesHash must blacklist hash of 9'")
					}
					if rej.OriginPeer != session {
						t.Fatalf("pure header verdict culprit = %s, want session=%s", rej.OriginPeer, session)
					}
				case failBadStaticSignature:
					if rej.OriginPeer != deliverers[3] {
						t.Fatalf("bad signature culprit = %s, want deliverers[3]=%s", rej.OriginPeer, deliverers[3])
					}
				}

				// Listeners must have observed deleted [7, 6] and inserted [6', 7', 8'].
				listener.mu.Lock()
				delCount := len(listener.deleted)
				insCount := len(listener.inserted)
				listener.mu.Unlock()
				wantIns := 3
				if tc.kind == failFutureTimestamp {
					wantIns = 4 // includes follow-up 9'
				}
				if delCount != 2 || insCount != wantIns {
					t.Fatalf("listener counts del=%d ins=%d, want del=2 ins=%d", delCount, insCount, wantIns)
				}
			})
		}
	}
}

// TestReorgSideChainCanonicalLeadPartialWinAttribution verifies Case A
// attribution offset when a batch combines a canonical lead (divIdx > 0), a
// rollback, a winning side-chain prefix, and a failing tail.
func TestReorgSideChainCanonicalLeadPartialWinAttribution(t *testing.T) {
	env, rm, _ := newReorgModeHarness(t, true, 16, nil)
	defer env.close()

	moms := []*nom.DetailedMomentum{{Momentum: env.genesis}}
	for i := 0; i < 6; i++ {
		moms = append(moms, env.appendEmptyMomentum(t, 10))
	}
	env.clock.Advance(60 * time.Second)

	// Fork at height 5 (moms[4]): batch carries canonical lead [4, 5] (divIdx=2)
	// plus side chain [6', 7', 8', 9'(bad sig)].
	side := buildForkChain(t, env.producer, env.params.ChainIdentifier(), moms[4].Momentum, 4, 11)
	side[3].Momentum.Signature[0] ^= 0xff

	batch := []*nom.DetailedMomentum{moms[3], moms[4], side[0], side[1], side[2], side[3]}
	session := makeNodeID(8150)
	deliverers := []p2p.NodeID{
		makeNodeID(8151), makeNodeID(8152), // canonical lead [4, 5]
		makeNodeID(8153), makeNodeID(8154), makeNodeID(8155), // winning prefix [6', 7', 8']
		makeNodeID(8156), // bad tail [9']
	}

	outcome, err := rm.ApplyAttributedBatch(context.Background(), protocol.BatchAttribution{
		Session:    session,
		Deliverers: deliverers,
	}, batch)
	rej, ok := protocol.IsSideChainRejected(err)
	if !ok {
		t.Fatalf("expected *SideChainRejected, got %v", err)
	}
	if outcome.Imported != 3 || !outcome.Reorged || outcome.RolledBack != 2 || outcome.NewHeight != 8 {
		t.Fatalf("outcome = %+v, want Imported=3 Reorged=true RolledBack=2 NewHeight=8", outcome)
	}
	// Must attribute to deliverers[5] (offset by divIdx=2), NOT deliverers[3].
	if rej.OriginPeer != deliverers[5] {
		t.Fatalf("culprit = %s, want deliverers[5]=%s (attr.from(divIdx) offset broken)", rej.OriginPeer, deliverers[5])
	}
	for i := 0; i < 5; i++ {
		if rm.Quarantine().IsQuarantined(deliverers[i]) {
			t.Fatalf("honest deliverer %d was wrongly quarantined", i)
		}
	}
	if !rm.Quarantine().IsQuarantined(deliverers[5]) {
		t.Fatalf("deliverers[5] must be quarantined")
	}
}

// TestReorgSideChainStaticFailureAtFrontierPlusOneRejectsBeforeRollback verifies
// the exact static-failure boundary: when sideChain[i] fails VerifyMomentumStatic
// at height ourHeight+1 (so sideChain[i-1].Height == ourHeight <= ourHeight),
// prevalidateSideChainLocked MUST reject before touching canonical state.
func TestReorgSideChainStaticFailureAtFrontierPlusOneRejectsBeforeRollback(t *testing.T) {
	env, rm, listener := newReorgModeHarness(t, false, 0, nil)
	defer env.close()

	// Canonical heights 1..7.
	moms := []*nom.Momentum{env.genesis}
	for i := 0; i < 6; i++ {
		moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
	}
	preHash := env.mp.Hash()

	// Fork at height 5: side = [6', 7', 8'(bad static sig), 9'].
	// Valid static prefix ends at height 7 == ourHeight (NOT > ourHeight).
	side := buildForkChain(t, env.producer, env.params.ChainIdentifier(), moms[4], 4, 11)
	side[2].Momentum.Signature[0] ^= 0xff

	listener.mu.Lock()
	listener.inserted = nil
	listener.deleted = nil
	listener.mu.Unlock()

	unchanged, release := nomMutationProbe(t, env.nomStore)
	defer release()

	outcome, err := rm.ApplyBatch(context.Background(), makeNodeID(8160), side)
	if _, ok := protocol.IsSideChainRejected(err); !ok {
		t.Fatalf("expected *SideChainRejected, got %v", err)
	}
	if outcome != (protocol.ReorgOutcome{}) {
		t.Fatalf("outcome = %+v, want zero", outcome)
	}
	if !unchanged() {
		t.Fatalf("static failure at ourHeight+1 mutated nomStore (rolled back unnecessarily)")
	}
	if env.mp.Height() != 7 || env.mp.Hash() != preHash {
		t.Fatalf("frontier moved: (%d,%s), want (7,%s)", env.mp.Height(), env.mp.Hash(), preHash)
	}
}

// targetedErrSealVerifier returns a configured error for a single target
// momentum hash and accepts all others.
type targetedErrSealVerifier struct {
	target types.Hash
	err    error
}

func (v targetedErrSealVerifier) VerifySeal(_ *chain.MomentumStore, m *nom.Momentum) error {
	if m != nil && m.Hash == v.target {
		return v.err
	}
	return nil
}

func (targetedErrSealVerifier) MaxReorgDepth(frontier, finalized uint64) uint64 {
	if frontier <= finalized {
		return 0
	}
	avail := frontier - finalized
	if avail < protocol.MaxSideChainRollback {
		return avail
	}
	return protocol.MaxSideChainRollback
}

// TestReorgSideChainPartialWinPreservesLocalErrors verifies that after a side
// chain's valid prefix strictly surpasses ourHeight, local / non-validation
// errors on the failing tail (context.Canceled, ErrVerifierInternal,
// ErrLocalStateFailure) are returned (never swallowed) without quarantining
// any peer, while keeping the winning prefix committed.
func TestReorgSideChainPartialWinPreservesLocalErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{name: "context_canceled", err: context.Canceled},
		{name: "verifier_internal", err: vmerr.InternalError(errors.New("simulated store I/O fault"))},
		{name: "local_state_failure", err: chain.ErrLocalStateFailure},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newProtoTestEnv(t, nil)
			defer env.close()

			moms := []*nom.Momentum{env.genesis}
			for i := 0; i < 6; i++ {
				moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
			}
			env.clock.Advance(60 * time.Second)

			side := buildForkChain(t, env.producer, env.params.ChainIdentifier(), moms[4], 4, 11)
			seal := targetedErrSealVerifier{target: side[3].Momentum.Hash, err: tc.err}
			rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
				MomentumPool: env.mp,
				NomStore:     env.nomStore,
				AccountPool:  env.ap,
				MomentumVM:   env.mvm,
				Params:       env.params,
				Clock:        env.clock,
				SealVerifier: seal,
			})
			if err != nil {
				t.Fatalf("NewReorgManager: %v", err)
			}

			peer := makeNodeID(8170)
			outcome, err := rm.ApplyBatch(context.Background(), peer, side)
			if !errors.Is(err, tc.err) {
				t.Fatalf("ApplyBatch err = %v, want wrapping %v", err, tc.err)
			}
			if _, isRej := protocol.IsSideChainRejected(err); isRej {
				t.Fatalf("local error must not be wrapped as SideChainRejected: %v", err)
			}
			if rm.Quarantine().IsQuarantined(peer) {
				t.Fatalf("peer must not be quarantined on local error")
			}
			if outcome.Imported != 3 || !outcome.Reorged || outcome.NewHeight != 8 || env.mp.Height() != 8 {
				t.Fatalf("winning prefix not preserved: outcome=%+v height=%d", outcome, env.mp.Height())
			}
		})
	}
}

// TestReorgSideChainPartialWinFarAckUsesNewHeight verifies that on a winning
// partial side-chain reorg, classifyImportError uses the new winning frontier
// height (newHeight) rather than pre-reorg ourHeight for FarEmbeddedAckGap:
// when ourHeight - ackHeight == 359 (< 360) and newHeight - ackHeight == 360,
// ErrVerifierInternal on the tail carrying that embedded block MUST classify
// as *ImportDeferredError.
func TestReorgSideChainPartialWinFarAckUsesNewHeight(t *testing.T) {
	alice := makePKey(85)
	env := newProtoTestEnv(t, []pKey{alice})
	defer env.close()

	// Commit height 2 with a valid user send to PlasmaContract (CancelFuse of a
	// non-existent id -> passes ValidateSendBlock and produces a clean status-2
	// rollback ContractReceive executable at any height).
	cancelData, err := plasma.ABI().PackMethod("CancelFuse", types.Hash{0x01})
	if err != nil {
		t.Fatalf("PackMethod(CancelFuse): %v", err)
	}
	sendBlk := signPUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.PlasmaContract,
		Amount:               common.ZeroUint256(),
		TokenStandard:        types.ZeroTokenStandard,
		Data:                 cancelData,
		FusedPlasma:          150_000,
	})
	ms1, rel1 := env.mp.GetFrontierMomentumStore()
	m2Cand := &nom.Momentum{
		Version:         1,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    env.genesis.Hash,
		Height:          2,
		TimestampUnix:   env.genesis.TimestampUnix + 10,
		Content:         nom.MomentumContent{sendBlk.Header()},
	}
	m2Tx, err := env.mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{
		Momentum:      m2Cand,
		AccountBlocks: []*nom.AccountBlock{sendBlk},
	}, supervisor.ApplyMomentumOptions{
		BuildChangesHash: true,
		StoreLoader:      env.mp.GetMomentumStoreAt,
	})
	rel1()
	if err != nil {
		t.Fatalf("ApplyMomentum height 2: %v", err)
	}
	m2 := m2Tx.Detailed.Momentum
	m2.PublicKey = append([]byte(nil), env.producer.pub...)
	m2.Hash = m2.ComputeHash()
	m2.Signature = ed25519.Sign(env.producer.priv, m2.Hash[:])
	if err := env.mp.AddMomentumTransaction(m2Tx); err != nil {
		t.Fatalf("commit height 2: %v", err)
	}

	// Generate the embedded ContractReceive for sendBlk right at height 2 so its
	// MomentumAcknowledged is m2 (ackHeight = 2). Do NOT commit it yet.
	vctx2 := verifier.NewPoolContext(env.mp, env.ap, env.params)
	recTx, _, err := env.sup.GenerateContractReceive(vctx2, types.PlasmaContract, sendBlk.Hash, m2.Identifier(), env.mp.GetMomentumStoreAt)
	if err != nil {
		t.Fatalf("GenerateContractReceive: %v", err)
	}
	embRecv := recTx.Block
	if embRecv.MomentumAcknowledged.Height != 2 {
		t.Fatalf("embRecv.MA.Height = %d, want 2", embRecv.MomentumAcknowledged.Height)
	}

	// Advance canonical empty momentums to ourHeight = 361:
	//   ourHeight - ackHeight = 361 - 2 = 359 (< FarEmbeddedAckGap = 360)
	//   newHeight - ackHeight = 362 - 2 = 360 (>= FarEmbeddedAckGap = 360)
	var forkMom *nom.Momentum
	for h := uint64(3); h <= 361; h++ {
		dm := env.appendEmptyMomentum(t, 10)
		if h == 359 {
			forkMom = dm.Momentum
		}
	}
	if env.mp.Height() != 361 || forkMom == nil {
		t.Fatalf("setup height = %d, forkMom=%v", env.mp.Height(), forkMom)
	}

	// Build winning side-chain prefix [360', 361', 362'] off forkMom (359).
	prefix := buildForkChain(t, env.producer, env.params.ChainIdentifier(), forkMom, 3, 11)
	// Build tail 363' carrying embRecv (ackHeight = 2).
	msCur, relCur := env.mp.GetFrontierMomentumStore()
	m363Cand := &nom.Momentum{
		Version:         1,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    prefix[2].Momentum.Hash,
		Height:          363,
		TimestampUnix:   prefix[2].Momentum.TimestampUnix + 11,
		Content:         nom.MomentumContent{embRecv.Header()},
	}
	// Apply against a lightweight overlay whose frontier matches prefix[2]:
	// since 360..362 are empty momentums, PlasmaContract state at 362' matches
	// msCur, so recTx.Changes matches embRecv's patch.
	m363Tx, err := env.mvm.ApplyMomentum(msCur, &nom.DetailedMomentum{
		Momentum:      m363Cand,
		AccountBlocks: []*nom.AccountBlock{embRecv},
	}, supervisor.ApplyMomentumOptions{
		SkipHeaderVerify: true,
		BuildChangesHash: true,
		StoreLoader:      env.mp.GetMomentumStoreAt,
	})
	relCur()
	if err != nil {
		t.Fatalf("build 363': %v", err)
	}
	m363 := m363Tx.Detailed.Momentum
	m363.PublicKey = append([]byte(nil), env.producer.pub...)
	m363.Hash = m363.ComputeHash()
	m363.Signature = ed25519.Sign(env.producer.priv, m363.Hash[:])

	side := append(prefix, &nom.DetailedMomentum{
		Momentum:      m363,
		AccountBlocks: []*nom.AccountBlock{embRecv},
	})
	env.clock.Advance(4000 * time.Second)

	seal := targetedErrSealVerifier{
		target: m363.Hash,
		err:    vmerr.InternalError(errors.New("historical store temporarily unavailable")),
	}
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		AccountPool:  env.ap,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,
		SealVerifier: seal,
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	peer := makeNodeID(8180)
	outcome, err := rm.ApplyBatch(context.Background(), peer, side)
	if !protocol.IsImportDeferred(err) {
		t.Fatalf("expected *ImportDeferredError using newHeight=362 (gap=360), got %v", err)
	}
	if rm.Quarantine().IsQuarantined(peer) {
		t.Fatalf("peer must not be quarantined on deferred far-ack error")
	}
	if outcome.Imported != 3 || !outcome.Reorged || outcome.NewHeight != 362 || env.mp.Height() != 362 {
		t.Fatalf("outcome = %+v height=%d, want Imported=3 Reorged=true height=362", outcome, env.mp.Height())
	}
}

// TestReorgCanonicalLeadFrontierExtensionKeepsValidPrefix covers A4 Case B:
// frontier at 5; batch [4 (canonical), 5 (canonical), 6 (valid), 7 (valid),
// 8 (invalid/future-ts)] trims the canonical lead and routes [6, 7, 8] through
// the non-atomic frontier-extension path, keeping 6 and 7 committed and
// attributing the failure at 8 to batch[4]'s deliverer.
func TestReorgCanonicalLeadFrontierExtensionKeepsValidPrefix(t *testing.T) {
	modes := []struct {
		name        string
		usePipeline bool
		preverified bool
		early       bool // height 8 is only ahead of the local clock, otherwise its signature is altered too
	}{
		{name: "direct"},
		{name: "pipeline", usePipeline: true},
		{name: "preverified", usePipeline: true, preverified: true},
		{name: "direct early", early: true},
		{name: "pipeline early", usePipeline: true, early: true},
		{name: "preverified early", usePipeline: true, preverified: true, early: true},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			env, rm, listener := newReorgModeHarness(t, mode.usePipeline, 16, nil)
			defer env.close()

			moms := []*nom.DetailedMomentum{{Momentum: env.genesis}}
			for i := 0; i < 4; i++ {
				moms = append(moms, env.appendEmptyMomentum(t, 10))
			}
			// Frontier is height 5 (moms[4]).
			env.clock.Advance(40 * time.Second)

			ext := buildForkChain(t, env.producer, env.params.ChainIdentifier(), moms[4].Momentum, 3, 10)
			// Make height 8 (ext[2]) fail with a future timestamp.
			ext[2].Momentum.TimestampUnix = uint64(env.clock.Now().Unix()) + 600
			ext[2].Momentum.Hash = ext[2].Momentum.ComputeHash()
			ext[2].Momentum.Signature = ed25519.Sign(env.producer.priv, ext[2].Momentum.Hash[:])
			if !mode.early {
				ext[2].Momentum.Signature[0] ^= 1
			}

			// Batch starts with canonical lead [4, 5], followed by [6, 7, 8].
			batch := []*nom.DetailedMomentum{moms[3], moms[4], ext[0], ext[1], ext[2]}
			session := makeNodeID(8200)
			deliverers := []p2p.NodeID{
				makeNodeID(8201), makeNodeID(8202),
				makeNodeID(8203), makeNodeID(8204), makeNodeID(8205),
			}
			attr := protocol.BatchAttribution{Session: session, Deliverers: deliverers}

			listener.mu.Lock()
			listener.inserted = nil
			listener.deleted = nil
			listener.mu.Unlock()

			var (
				outcome protocol.ReorgOutcome
				err     error
			)
			if mode.preverified {
				pre, pErr := pipeline.PreverifyBatch(context.Background(), batch, 2, env.params)
				if pErr != nil {
					t.Fatalf("PreverifyBatch: %v", pErr)
				}
				outcome, err = rm.ApplyAttributedBatchPreverified(context.Background(), attr, pre)
			} else {
				outcome, err = rm.ApplyAttributedBatch(context.Background(), attr, batch)
			}

			rej, rejected := protocol.IsSideChainRejected(err)
			if rejected == mode.early || (mode.early && !errors.Is(err, protocol.ErrMomentumEarly)) {
				t.Fatalf("SideChainRejected = %v, err = %v", rejected, err)
			}
			if rejected && rej.OriginPeer != deliverers[4] {
				t.Fatalf("culprit = %s, want deliverers[4]=%s", rej.OriginPeer, deliverers[4])
			}
			if rm.Quarantine().IsQuarantined(deliverers[4]) == mode.early || rm.Quarantine().IsQuarantined(session) {
				t.Fatal("only the deliverer of an altered momentum must be quarantined")
			}
			if outcome.Imported != 2 || outcome.Reorged || outcome.RolledBack != 0 ||
				outcome.NewHeight != 7 || outcome.NewHash != ext[1].Momentum.Hash {
				t.Fatalf("outcome = %+v, want Imported=2 Reorged=false RolledBack=0 NewHeight=7 NewHash=%s",
					outcome, ext[1].Momentum.Hash)
			}
			if env.mp.Height() != 7 || env.mp.Hash() != ext[1].Momentum.Hash {
				t.Fatalf("frontier = (%d,%s), want (7,%s)", env.mp.Height(), env.mp.Hash(), ext[1].Momentum.Hash)
			}
			listener.mu.Lock()
			delCount, insCount := len(listener.deleted), len(listener.inserted)
			listener.mu.Unlock()
			if delCount != 0 || insCount != 2 {
				t.Fatalf("listener counts del=%d ins=%d, want del=0 ins=2", delCount, insCount)
			}
		})
	}
}

// customDepthSealVerifier lets tests exercise tentative imports longer than a
// tight finality rollback window without hitting the 30-block reorg cap.
type customDepthSealVerifier struct {
	maxDepth uint64
}

func (customDepthSealVerifier) VerifySeal(_ *chain.MomentumStore, _ *nom.Momentum) error { return nil }
func (v customDepthSealVerifier) MaxReorgDepth(frontier, finalized uint64) uint64 {
	if frontier <= finalized {
		return 0
	}
	avail := frontier - finalized
	if avail < v.maxDepth {
		return avail
	}
	return v.maxDepth
}

// TestReorgTentativeImportDoesNotAdvanceFinalityWatermark covers C34:
// a failed side-chain batch whose tentative commits temporarily cross the
// finality rollback window MUST NOT advance FinalizedHeight, so restoring
// canonical state back to forkHH.Height succeeds without ErrBelowFinalizedHeight
// or ErrCanonicalStateUncertain, and subsequent normal commits still advance
// FinalizedHeight (verifying the tentative flag never leaks).
func TestReorgTentativeImportDoesNotAdvanceFinalityWatermark(t *testing.T) {
	for _, usePipeline := range []bool{false, true} {
		name := "direct"
		if usePipeline {
			name = "pipeline"
		}
		t.Run(name, func(t *testing.T) {
			env := newProtoTestEnv(t, nil)
			defer env.close()

			// Build canonical chain 1..10.
			moms := []*nom.Momentum{env.genesis}
			for i := 0; i < 9; i++ {
				moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
			}

			seal := customDepthSealVerifier{maxDepth: 30}
			var pipe *pipeline.Pipeline
			if usePipeline {
				var err error
				pipe, err = pipeline.New(pipeline.Config{
					MomentumPool:     env.mp,
					NomStore:         env.nomStore,
					HotCache:         env.hotCache,
					MomentumVM:       env.mvm,
					Params:           env.params,
					Clock:            env.clock,
					MaxBatchSize:     2,
					PreverifyWorkers: 2,
					PrefetchWorkers:  2,
					SealVerifier:     seal,
				})
				if err != nil {
					t.Fatalf("pipeline.New: %v", err)
				}
			}
			rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
				MomentumPool: env.mp,
				NomStore:     env.nomStore,
				AccountPool:  env.ap,
				MomentumVM:   env.mvm,
				Pipeline:     pipe,
				Params:       env.params,
				Clock:        env.clock,
				SealVerifier: seal,
			})
			if err != nil {
				t.Fatalf("NewReorgManager: %v", err)
			}

			// Install a hook that keeps initial FinalizedHeight = 5 at height 10
			// and, once armed for the tentative import, returns 7 (> fork height 6)
			// for heights >= 9, simulating a tentative import temporarily crossing
			// the finality rollback window before failing and rolling back to 6.
			armed := false
			env.mp.SetFinalityHook(func(h uint64) uint64 {
				if armed && h >= 9 {
					return 7 // > fork height 6
				}
				if h > 5 {
					return h - 5
				}
				return 0
			})
			if got := env.mp.FinalizedHeight(); got != 5 {
				t.Fatalf("initial FinalizedHeight = %d, want 5", got)
			}
			armed = true

			// Side chain forking at height 6 (moms[5]): 7', 8', 9', 10' valid
			// (height 10 <= ourHeight 10), 11' has bad ChangesHash -> MUST roll
			// back to fork 6 and restore canonical 1..10 cleanly!
			badSide := buildForkChain(t, env.producer, env.params.ChainIdentifier(), moms[5], 5, 13)
			badSide[4].Momentum.ChangesHash[0] ^= 0xff
			badSide[4].Momentum.Hash = badSide[4].Momentum.ComputeHash()
			badSide[4].Momentum.Signature = ed25519.Sign(env.producer.priv, badSide[4].Momentum.Hash[:])

			_, err = rm.ApplyBatch(context.Background(), makeNodeID(8301), badSide)
			if errors.Is(err, chain.ErrCanonicalStateUncertain) {
				t.Fatalf("C34 regression: tentative finality advancement broke rollback: %v", err)
			}
			if _, ok := protocol.IsSideChainRejected(err); !ok {
				t.Fatalf("expected *SideChainRejected, got %v", err)
			}
			if env.mp.Height() != 10 || env.mp.Hash() != moms[9].Hash {
				t.Fatalf("canonical 1..10 not restored: got (%d,%s)", env.mp.Height(), env.mp.Hash())
			}
			if got := env.mp.FinalizedHeight(); got != 5 {
				t.Fatalf("FinalizedHeight mutated during failed tentative reorg: got %d, want 5", got)
			}

			// Verify tentative flag did NOT leak after the failed reorg: a normal
			// canonical commit (height 11) MUST advance FinalizedHeight to 7!
			armed = false
			env.mp.SetFinalityHook(func(h uint64) uint64 {
				if h > 5 {
					return h - 5
				}
				return 0
			})
			env.appendEmptyMomentum(t, 10) // height 11 -> fin = 6
			if got := env.mp.FinalizedHeight(); got != 6 {
				t.Fatalf("FinalizedHeight after normal commit following failed reorg = %d, want 6 (tentative flag leaked)", got)
			}

			// Now submit a valid winning fork 8'..12' off height 7 (moms[6], >= finalized 6):
			// FinalizedHeight MUST advance to 7 (12 - 5) once the winning reorg settles.
			goodSide := buildForkChain(t, env.producer, env.params.ChainIdentifier(), moms[6], 5, 15)
			out, err := rm.ApplyBatch(context.Background(), makeNodeID(8302), goodSide)
			if err != nil || !out.Reorged || out.NewHeight != 12 {
				t.Fatalf("winning reorg = (%+v, %v), want height 12", out, err)
			}
			if got := env.mp.FinalizedHeight(); got != 7 {
				t.Fatalf("FinalizedHeight after winning reorg = %d, want 7", got)
			}
		})
	}
}

// panicCommitEngine wraps a KVEngine and panics on Batch.Commit once armed,
// exercising a panic inside MomentumPool while opMu is held.
type panicCommitEngine struct {
	storage.KVEngine
	armed atomic.Bool
}

type panicCommitBatch struct {
	storage.KVBatch
	eng *panicCommitEngine
}

func (e *panicCommitEngine) NewBatch() storage.KVBatch {
	return &panicCommitBatch{KVBatch: e.KVEngine.NewBatch(), eng: e}
}

func (b *panicCommitBatch) Commit(sync bool) error {
	if b.eng.armed.CompareAndSwap(true, false) {
		panic("injected storage commit panic while opMu held")
	}
	return b.KVBatch.Commit(sync)
}

// TestReorgPanicInsideOpMuDoesNotDeadlock verifies that a storage panic inside
// MomentumPool while opMu is held re-panics promptly instead of deadlocking in
// EndTentativeImport, and poisons the AccountPool reorg admission fence.
func TestReorgPanicInsideOpMuDoesNotDeadlock(t *testing.T) {
	eng := &panicCommitEngine{KVEngine: storage.NewMemEngine()}
	nomStore, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	// Do not defer nomStore.Close() / mp.Close(): the injected panic inside
	// Batch.Commit deliberately unwinds while opMu / VersionedStore write lock
	// are held (simulating a fatal Pebble panic that crashes the process).

	params := common.AlphanetParams()
	producer := makePKey(91)
	ap := chain.NewAccountPool(nomStore)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    nomStore,
		AccountPool: ap,
		Params:      params,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}

	sup := supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Registry: supervisor.NewFullRegistry(params),
		Params:   params,
	})
	mvm := supervisor.NewMomentumVM(sup)

	genPatch := storage.NewPatch()
	genesis := &nom.Momentum{
		Version:         1,
		ChainIdentifier: params.ChainIdentifier(),
		Height:          1,
		TimestampUnix:   1_700_000_000,
		ChangesHash:     genPatch.PatchHash(),
		PublicKey:       append([]byte(nil), producer.pub...),
	}
	genesis.Hash = genesis.ComputeHash()
	genesis.Signature = ed25519.Sign(producer.priv, genesis.Hash[:])
	if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: genesis},
		Changes:  genPatch,
	}); err != nil {
		t.Fatalf("commit genesis: %v", err)
	}

	clk := common.NewMockClock(time.Unix(1_700_000_200, 0).UTC())
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: mp,
		NomStore:     nomStore,
		AccountPool:  ap,
		MomentumVM:   mvm,
		Params:       params,
		Clock:        clk,
		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	// Commit canonical heights 2..4.
	canon := buildForkChain(t, producer, params.ChainIdentifier(), genesis, 3, 10)
	if _, err := rm.ApplyBatch(context.Background(), makeNodeID(8401), canon); err != nil {
		t.Fatalf("commit canonical 2..4: %v", err)
	}

	// Side chain forking at height 2 (canon[0]): 3', 4', 5'.
	side := buildForkChain(t, producer, params.ChainIdentifier(), canon[0].Momentum, 3, 13)

	// Arm panic on the next KVEngine Batch.Commit (happens while opMu is held
	// inside RollbackToDeferred or AddMomentumTransactionDeferred).
	eng.armed.Store(true)

	panicked := make(chan any, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				panicked <- r
			}
		}()
		_, _ = rm.ApplyBatch(context.Background(), makeNodeID(8402), side)
		panicked <- nil
	}()

	select {
	case r := <-panicked:
		if r == nil {
			t.Fatal("expected ApplyBatch to re-panic, returned normally")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("DEADLOCK: reorg recover handler hung on opMu instead of re-panicking")
	}

	// AccountPool admission fence MUST be poisoned after panic inside reorg window.
	if _, err := ap.AwaitAdmissionTicket(context.Background()); !errors.Is(err, chain.ErrAccountPoolAdmissionHalted) {
		t.Fatalf("AwaitAdmissionTicket after reorg panic = %v, want ErrAccountPoolAdmissionHalted", err)
	}
}
