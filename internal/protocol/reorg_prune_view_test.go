package protocol_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
)

// LUP-200 (#63): after a winning reorg, ReorgManager.ApplyBatch prunes stale
// uncommitted AccountPool blocks against the post-reorg frontier. That prune
// must run under L1 with the post-reorg frontier view pinned, and only its
// deletion notifications may be deferred until after L1 is released:
//
//   - Run after L1 release, the pinned view could be retired and closed by a
//     concurrent commit, every Check failed with storage.ErrClosed, and valid
//     pending blocks were evicted with all their descendants.
//   - Even with the view retained, a requirement anchored at the post-reorg
//     tip H sees a momentum committed after L1 release (H+1) as non-canonical,
//     so a valid block acknowledging H+1, admitted in that window, was evicted.

// withGenesisDynamicPlasma records DynamicPlasmaSpork in the genesis patch
// with EnforcementHeight 0, so it is active at every frontier height >= 2 and
// account-pool recency enforcement (Issue #227) is on after the reorg.
func withGenesisDynamicPlasma(t *testing.T) func(*storage.Patch) {
	t.Helper()
	raw, err := chain.SporkRecord{
		ID:                types.DynamicPlasmaSpork,
		Name:              "DynamicPlasma",
		Description:       "LUP-200 regression",
		Activated:         true,
		EnforcementHeight: 0,
	}.EncodeABI()
	if err != nil {
		t.Fatalf("encode DynamicPlasmaSpork record: %v", err)
	}
	key := chain.NomSporkKey(types.DynamicPlasmaSpork)
	return func(p *storage.Patch) { p.Put(key[:], raw) }
}

// emptyDPMomentumHeader returns an unsigned empty momentum extending parent.
// With DynamicPlasmaSpork enforced from height 0 it is active at any parent
// above genesis, so children of such parents are V2 momentums carrying the
// next resource prices for zero used plasma.
func emptyDPMomentumHeader(env *protoTestEnv, parent *nom.Momentum, tsStep uint64) *nom.Momentum {
	m := &nom.Momentum{
		Version:         env.params.Config().MomentumVersionV1,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    parent.Hash,
		Height:          parent.Height + 1,
		TimestampUnix:   parent.TimestampUnix + tsStep,
		PublicKey:       append([]byte(nil), env.producer.pub...),
	}
	if parent.Height > 1 {
		vars := pow.DefaultPlasmaVariables()
		pF, pW := pow.ActivePrices(parent.Version, parent.NextFusionPrice, parent.NextWorkPrice)
		m.Version = env.params.Config().MomentumVersionV2
		m.NextFusionPrice = pow.NextResourcePrice(pF, 0, vars.FusedPlasmaTarget, vars)
		m.NextWorkPrice = pow.NextResourcePrice(pW, 0, vars.PowPlasmaTarget, vars)
	}
	return m
}

// buildDPMomentumOnFrontier executes and signs the next empty momentum on top
// of env's current frontier. The caller must hold L1 when it will commit the
// result.
func buildDPMomentumOnFrontier(env *protoTestEnv, tsStep uint64) (*chain.MomentumTransaction, error) {
	ms, rel := env.mp.GetFrontierMomentumStore()
	if ms == nil {
		return nil, chain.ErrMomentumPoolClosed
	}
	defer rel()
	prev, err := ms.Frontier()
	if err != nil {
		return nil, err
	}
	cand := emptyDPMomentumHeader(env, prev, tsStep)
	tx, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{Momentum: cand}, supervisor.ApplyMomentumOptions{
		NowUnix:          uint64(env.clock.Now().Unix()),
		BuildChangesHash: true,
		StoreLoader:      env.mp.GetMomentumStoreAt,
	})
	if err != nil {
		return nil, fmt.Errorf("apply momentum %d: %w", cand.Height, err)
	}
	m := tx.Detailed.Momentum
	m.Hash = m.ComputeHash()
	m.Signature = ed25519.Sign(env.producer.priv, m.Hash[:])
	return tx, nil
}

// importNextDPMomentum mirrors a fetcher/downloader import: build and commit
// the next momentum under L1, then fire listeners after releasing it.
func importNextDPMomentum(env *protoTestEnv, tsStep uint64) (*nom.Momentum, error) {
	env.mp.AcquireInsert()
	tx, err := buildDPMomentumOnFrontier(env, tsStep)
	if err != nil {
		env.mp.ReleaseInsert()
		return nil, err
	}
	ev, err := env.mp.AddMomentumTransactionDeferred(tx)
	env.mp.ReleaseInsert()
	if err != nil {
		return nil, fmt.Errorf("commit momentum %d: %w", tx.Detailed.Momentum.Height, err)
	}
	ev.Notify()
	return tx.Detailed.Momentum.Copy(), nil
}

// buildDPForkChain builds count valid empty momentums on top of forkParent.
func buildDPForkChain(env *protoTestEnv, forkParent *nom.Momentum, count int, tsStep uint64) []*nom.DetailedMomentum {
	emptyChangesHash := storage.NewPatch().PatchHash()
	out := make([]*nom.DetailedMomentum, 0, count)
	parent := forkParent
	for i := 0; i < count; i++ {
		m := emptyDPMomentumHeader(env, parent, tsStep)
		m.ChangesHash = emptyChangesHash
		m.Hash = m.ComputeHash()
		m.Signature = ed25519.Sign(env.producer.priv, m.Hash[:])
		out = append(out, &nom.DetailedMomentum{Momentum: m})
		parent = m
	}
	return out
}

// dpUserSend is a verified user send together with the Dynamic Plasma prices
// of the frontier it was executed against.
type dpUserSend struct {
	tx     *chain.AccountBlockTransaction
	pF, pW uint64
}

// buildDPUserSend executes a user send from k acknowledging ma against the
// current frontier without admitting it. Safe to call off the test goroutine.
func buildDPUserSend(env *protoTestEnv, k pKey, to types.Address, ma types.HashHeight) (dpUserSend, error) {
	as, releaseAS := env.ap.GetFrontierAccountStore(k.addr)
	prevHH, err := as.Identifier()
	releaseAS()
	if err != nil {
		return dpUserSend{}, fmt.Errorf("account frontier %s: %w", k.addr, err)
	}

	ms, rel := env.mp.GetFrontierMomentumStore()
	if ms == nil {
		return dpUserSend{}, chain.ErrMomentumPoolClosed
	}
	defer rel()
	frontier, err := ms.Frontier()
	if err != nil {
		return dpUserSend{}, fmt.Errorf("frontier: %w", err)
	}
	if frontier.Height <= 1 || !ms.IsSporkActive(types.DynamicPlasmaSpork) {
		return dpUserSend{}, fmt.Errorf("DynamicPlasmaSpork must be active at frontier %d", frontier.Height)
	}
	pF, pW := pow.ActivePrices(frontier.Version, frontier.NextFusionPrice, frontier.NextWorkPrice)

	blk := &nom.AccountBlock{
		Version:              env.params.Config().AccountBlockVersion,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         prevHH.Hash,
		Height:               prevHH.Height + 1,
		MomentumAcknowledged: ma,
		Address:              k.addr,
		ToAddress:            to,
		Amount:               common.FromUint64(1),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          pow.AccountBlockBasePlasma,
		PublicKey:            append([]byte(nil), k.pub...),
	}
	blk.Hash = blk.ComputeHash()
	blk.Signature = ed25519.Sign(k.priv, blk.Hash[:])

	vctx := verifier.NewStoreContext(ms, env.mp, env.ap, env.params)
	tx, err := env.sup.ApplyBlock(vctx, blk, supervisor.ApplyOptions{
		StrictPoW:     true,
		External:      true,
		MomentumStore: ms,
		StoreLoader:   env.mp.GetMomentumStoreAt,
	})
	if err != nil {
		return dpUserSend{}, fmt.Errorf("ApplyBlock %s@%d: %w", k.addr, blk.Height, err)
	}
	return dpUserSend{tx: tx, pF: pF, pW: pW}, nil
}

// admitDPUserSend builds a user send from k acknowledging ma and admits it to
// the AccountPool through the regular (non-forced) Dynamic Plasma admission
// path, which checks acknowledgement recency at the current frontier. Safe to
// call off the test goroutine.
func admitDPUserSend(env *protoTestEnv, k pKey, to types.Address, ma types.HashHeight) (*nom.AccountBlock, error) {
	send, err := buildDPUserSend(env, k, to, ma)
	if err != nil {
		return nil, err
	}
	if err := env.ap.AddAccountBlockTransaction(send.tx, true, send.pF, send.pW); err != nil {
		return nil, fmt.Errorf("AddAccountBlockTransaction %s@%d: %w", k.addr, send.tx.Block.Height, err)
	}
	return send.tx.Block, nil
}

func poolDPUserSend(t *testing.T, env *protoTestEnv, k pKey, to types.Address, ma types.HashHeight) *nom.AccountBlock {
	t.Helper()
	blk, err := admitDPUserSend(env, k, to, ma)
	if err != nil {
		t.Fatal(err)
	}
	return blk
}

// advanceOnSideTipListener acts as a concurrent importer plus a wallet as soon
// as the reorg announces the side-chain tip H: it commits H+1 and then admits
// a valid user send acknowledging H+1. ApplyBatch fires InsertMomentum after
// releasing L1, so both land after the reorg's commit and before ApplyBatch
// returns. A reorg prune running in that window against a requirement anchored
// at H would see H+1 as non-canonical and evict the new block.
type advanceOnSideTipListener struct {
	env     *protoTestEnv
	tipHash types.Hash
	sender  pKey
	to      types.Address
	// atTip, when set, runs on the notifying goroutine as soon as the tip is
	// announced, before the importer starts.
	atTip func()

	once sync.Once
	wg   sync.WaitGroup // joins the importer goroutine

	mu        sync.Mutex
	committed *nom.Momentum
	admitted  *nom.AccountBlock
	err       error
}

func (l *advanceOnSideTipListener) InsertMomentum(m *nom.Momentum) {
	if m == nil || m.Hash != l.tipHash {
		return
	}
	l.once.Do(func() {
		if l.atTip != nil {
			l.atTip()
		}
		// A separate goroutine models the concurrent importer and wallet.
		// Waiting for it guarantees both finish before ApplyBatch returns.
		done := make(chan struct{})
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			defer close(done)
			committed, err := importNextDPMomentum(l.env, 7)
			var admitted *nom.AccountBlock
			if err == nil {
				admitted, err = admitDPUserSend(l.env, l.sender, l.to, committed.Identifier())
			}
			l.mu.Lock()
			l.committed, l.admitted = committed, admitted
			if err != nil {
				l.err = errors.Join(l.err, err)
			}
			l.mu.Unlock()
		}()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			l.mu.Lock()
			l.err = errors.Join(l.err, errors.New("concurrent import did not finish: L1 still held during reorg notification?"))
			l.mu.Unlock()
		}
	})
}

func (*advanceOnSideTipListener) DeleteMomentum(*nom.Momentum) {}

// join waits for the importer goroutine to exit. Idempotent.
func (l *advanceOnSideTipListener) join() { l.wg.Wait() }

func (l *advanceOnSideTipListener) result() (committed *nom.Momentum, admitted *nom.AccountBlock, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.committed, l.admitted, l.err
}

// deletionRecorder records AccountPool deletion events per address. When mp is
// set it also checks that every event is delivered with L1 free.
type deletionRecorder struct {
	mp *chain.MomentumPool

	probes sync.WaitGroup // joins L1 probe goroutines

	mu      sync.Mutex
	deleted map[types.Address][]types.Hash
	underL1 []types.Hash
}

func (r *deletionRecorder) InsertAccountBlock(types.Address, *nom.AccountBlock) {}

func (r *deletionRecorder) DeleteAccountBlock(addr types.Address, b *nom.AccountBlock) {
	heldL1 := r.mp != nil && !r.l1Free(5*time.Second)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted == nil {
		r.deleted = make(map[types.Address][]types.Hash)
	}
	r.deleted[addr] = append(r.deleted[addr], b.Hash)
	if heldL1 {
		r.underL1 = append(r.underL1, b.Hash)
	}
}

// l1Free reports whether another goroutine can take L1 within timeout. While
// a listener's caller holds L1 it cannot: the probe stays blocked until the
// caller releases L1, after the listener has returned.
func (r *deletionRecorder) l1Free(timeout time.Duration) bool {
	acquired := make(chan struct{})
	r.probes.Add(1)
	go func() {
		defer r.probes.Done()
		r.mp.AcquireInsert()
		close(acquired)
		r.mp.ReleaseInsert()
	}()
	select {
	case <-acquired:
		return true
	case <-time.After(timeout):
		return false
	}
}

// join waits for every L1 probe goroutine to exit. Idempotent.
func (r *deletionRecorder) join() { r.probes.Wait() }

func (r *deletionRecorder) get(addr types.Address) []types.Hash {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]types.Hash(nil), r.deleted[addr]...)
}

func (r *deletionRecorder) deliveredUnderL1() []types.Hash {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]types.Hash(nil), r.underL1...)
}

// reorgPruneFixture is a DP-active chain 1..6 with pending AccountPool blocks
// and a winning side chain 5', 6', 7' forking at height 4.
type reorgPruneFixture struct {
	env        *protoTestEnv
	rm         *protocol.ReorgManager
	forkParent *nom.Momentum // height 4: canonical before and after the reorg
	orphaned   *nom.Momentum // height 5: rolled back by the reorg
	side       []*nom.DetailedMomentum
	sideTip    *nom.Momentum

	alice, bob, carol, dave pKey
	// aliceChain is a valid 3-block pending chain acknowledging forkParent,
	// which is canonical on the side chain but is not its frontier, so every
	// Check must read the pinned view (IsCanonical + historical spork state).
	aliceChain []*nom.AccountBlock
	// carolStale acknowledges the orphaned height-5 momentum. It is valid when
	// built and definitively stale after the reorg. It is not pooled by the
	// fixture: tests stage it right before the reorg prune pass so that pass,
	// not an earlier per-commit prune, is the one that has to evict it.
	carolStale *chain.AccountBlockTransaction
}

type reorgPruneOptions struct {
	usePipeline bool
	nomEngine   storage.KVEngine
	seal        engine.SealVerifier
}

func newReorgPruneFixture(t *testing.T, opts reorgPruneOptions) *reorgPruneFixture {
	t.Helper()
	f := &reorgPruneFixture{
		alice: makePKey(70), // valid pending chain that must survive the prune
		bob:   makePKey(71), // recipient
		carol: makePKey(72), // acknowledges an orphaned momentum: genuinely stale
		dave:  makePKey(73), // admitted after a concurrent commit: must survive
	}
	env := newProtoTestEnvWith(t, []pKey{f.alice, f.bob, f.carol, f.dave}, protoTestEnvOptions{
		nomEngine:    opts.nomEngine,
		extraGenesis: withGenesisDynamicPlasma(t),
	})
	t.Cleanup(env.close)
	f.env = env

	// Canonical chain 1..6 (moms[i] is height i+1).
	moms := []*nom.Momentum{env.genesis}
	for i := 0; i < 5; i++ {
		tx, err := buildDPMomentumOnFrontier(env, 10)
		if err != nil {
			t.Fatalf("build canonical momentum: %v", err)
		}
		if err := env.mp.AddMomentumTransaction(tx); err != nil {
			t.Fatalf("commit canonical momentum %d: %v", tx.Detailed.Momentum.Height, err)
		}
		moms = append(moms, tx.Detailed.Momentum.Copy())
	}
	if env.mp.Height() != 6 {
		t.Fatalf("canonical height = %d, want 6", env.mp.Height())
	}
	f.forkParent = moms[3]
	f.orphaned = moms[4]

	for i := 0; i < 3; i++ {
		f.aliceChain = append(f.aliceChain, poolDPUserSend(t, env, f.alice, f.bob.addr, f.forkParent.Identifier()))
	}
	carol, err := buildDPUserSend(env, f.carol, f.bob.addr, f.orphaned.Identifier())
	if err != nil {
		t.Fatalf("build carol's send: %v", err)
	}
	f.carolStale = carol.tx

	seal := opts.seal
	if seal == nil {
		seal = nopSealVerifier{}
	}
	var pipe *pipeline.Pipeline
	if opts.usePipeline {
		pipe, err = pipeline.New(pipeline.Config{
			MomentumPool: env.mp,
			NomStore:     env.nomStore,
			HotCache:     env.hotCache,
			MomentumVM:   env.mvm,
			Params:       env.params,
			Clock:        env.clock,
			SealVerifier: seal,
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
		SealVerifier: seal,
		Pipeline:     pipe,
		Params:       env.params,
		Clock:        env.clock,
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}
	f.rm = rm

	// Rollback depth 2, tail height 7 > 6.
	f.side = buildDPForkChain(env, f.forkParent, 3, 13)
	f.sideTip = f.side[len(f.side)-1].Momentum
	return f
}

// stageCarolBeforeReorgPrune force-adds carol's stale block under L1
// immediately before the reorg prune pass. The returned func reports whether
// the hook ran exactly once and carol was pending when the pass started.
func (f *reorgPruneFixture) stageCarolBeforeReorgPrune(t *testing.T) func() error {
	t.Helper()
	calls := 0
	var stageErr error
	protocol.SetBeforeReorgPruneHook(f.rm, func() {
		calls++
		if f.env.ap.HasUncommittedBlocks(f.carol.addr) {
			stageErr = errors.New("carol already pending before staging")
			return
		}
		if err := f.env.ap.ForceAddAccountBlockTransaction(f.carolStale); err != nil {
			stageErr = fmt.Errorf("stage carol: %w", err)
			return
		}
		if !f.env.ap.HasUncommittedBlocks(f.carol.addr) {
			stageErr = errors.New("carol not pending after staging")
		}
	})
	return func() error {
		if calls != 1 {
			return fmt.Errorf("reorg prune hook ran %d times, want 1", calls)
		}
		return stageErr
	}
}

func TestReorgPruneRetainsFrontierViewAcrossConcurrentCommit(t *testing.T) {
	for _, tc := range []struct {
		name        string
		usePipeline bool
	}{
		{name: "direct", usePipeline: false},
		{name: "pipeline", usePipeline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReorgPruneFixture(t, reorgPruneOptions{usePipeline: tc.usePipeline})
			env := f.env

			staged := f.stageCarolBeforeReorgPrune(t)
			var carolPendingAtTip atomic.Bool
			carolPendingAtTip.Store(true)
			advance := &advanceOnSideTipListener{
				env:     env,
				tipHash: f.sideTip.Hash,
				sender:  f.dave,
				to:      f.bob.addr,
				atTip: func() {
					carolPendingAtTip.Store(env.ap.HasUncommittedBlocks(f.carol.addr))
				},
			}
			env.mp.RegisterListener(advance)
			deletions := &deletionRecorder{mp: env.mp}
			env.ap.RegisterListener(deletions)
			// Cleanups run LIFO, so these joins run before the fixture's
			// env.close even when the test fails or a wait times out.
			t.Cleanup(advance.join)
			t.Cleanup(deletions.join)

			outcome, err := f.rm.ApplyBatch(context.Background(), makeNodeID(200), f.side)
			advance.join()
			deletions.join()
			if err != nil {
				t.Fatalf("ApplyBatch side chain: %v", err)
			}
			if !outcome.Reorged || outcome.RolledBack != 2 || outcome.NewHash != f.sideTip.Hash {
				t.Fatalf("unexpected reorg outcome: %+v", outcome)
			}

			// The concurrent import advanced the frontier past the side-chain tip,
			// then a block acknowledging that new momentum was admitted.
			committed, daveBlock, advErr := advance.result()
			if advErr != nil {
				t.Fatalf("concurrent import/admission: %v", advErr)
			}
			if committed == nil || committed.PreviousHash != f.sideTip.Hash {
				t.Fatalf("concurrent import did not extend the side-chain tip")
			}
			if env.mp.Height() != f.sideTip.Height+1 || env.mp.Hash() != committed.Hash {
				t.Fatalf("frontier = (%d, %s), want concurrent import (%d, %s)",
					env.mp.Height(), env.mp.Hash(), f.sideTip.Height+1, committed.Hash)
			}
			if daveBlock == nil || daveBlock.MomentumAcknowledged != committed.Identifier() {
				t.Fatalf("dave's block must acknowledge the concurrently committed momentum %d", committed.Height)
			}

			// The block admitted after the concurrent commit survives: the reorg
			// prune had already run under L1 against the post-reorg frontier.
			gotDave := env.ap.GetUncommittedAccountBlocksByAddress(f.dave.addr)
			if len(gotDave) != 1 || gotDave[0].Hash != daveBlock.Hash {
				t.Fatalf("dave pending blocks = %d (deletion events: %d), want his block acknowledging height %d",
					len(gotDave), len(deletions.get(f.dave.addr)), committed.Height)
			}
			if n := len(deletions.get(f.dave.addr)); n != 0 {
				t.Fatalf("dave received %d deletion events, want 0", n)
			}

			// Alice's valid chain and every descendant must survive the reorg prune.
			got := env.ap.GetUncommittedAccountBlocksByAddress(f.alice.addr)
			if len(got) != len(f.aliceChain) {
				t.Fatalf("alice pending blocks = %d, want %d (deletion events: %d): valid blocks were evicted by the reorg prune",
					len(got), len(f.aliceChain), len(deletions.get(f.alice.addr)))
			}
			for i := range f.aliceChain {
				if got[i].Hash != f.aliceChain[i].Hash {
					t.Fatalf("alice pending block %d = %s, want %s", i, got[i].Hash, f.aliceChain[i].Hash)
				}
			}
			if n := len(deletions.get(f.alice.addr)); n != 0 {
				t.Fatalf("alice received %d deletion events, want 0", n)
			}

			// Those blocks are valid at the new frontier, and recency enforcement
			// is active there, so the prune was not a no-op.
			ms, rel := env.mp.GetFrontierMomentumStore()
			defer rel()
			req, err := chain.NewAcknowledgementRequirement(ms)
			if err != nil {
				t.Fatalf("NewAcknowledgementRequirement: %v", err)
			}
			if !req.Active() {
				t.Fatalf("acknowledgement recency must be active at the post-reorg frontier")
			}
			for _, b := range append(got, gotDave...) {
				if err := req.Check(b); err != nil {
					t.Fatalf("%s block %d fails recency at the new frontier: %v", b.Address, b.Height, err)
				}
			}

			// Control: carol's stale block was pending when the reorg prune pass
			// started, and that pass (under L1, before any notification fired)
			// evicted it.
			if err := staged(); err != nil {
				t.Fatal(err)
			}
			if carolPendingAtTip.Load() {
				t.Fatalf("carol's stale block was still pending when the side-chain tip was announced: the reorg prune pass did not evict it under L1")
			}
			if env.ap.HasUncommittedBlocks(f.carol.addr) {
				t.Fatalf("carol's block acknowledging orphaned momentum %d must be evicted", f.orphaned.Height)
			}
			if got := deletions.get(f.carol.addr); len(got) != 1 || got[0] != f.carolStale.Block.Hash {
				t.Fatalf("carol deletion events = %v, want exactly her stale block %s", got, f.carolStale.Block.Hash)
			}
			if under := deletions.deliveredUnderL1(); len(under) != 0 {
				t.Fatalf("%d AccountPool deletion events were delivered while L1 was held: %v", len(under), under)
			}
		})
	}
}

// snapshotCountingEngine counts open nom-store snapshots, so a FrontierView
// that is never released shows up as a snapshot that stays open after the view
// is retired.
type snapshotCountingEngine struct {
	*storage.MemEngine
	open atomic.Int64
}

func (e *snapshotCountingEngine) NewSnapshot() storage.KVSnapshot {
	e.open.Add(1)
	return &countedSnapshot{KVSnapshot: e.MemEngine.NewSnapshot(), engine: e}
}

type countedSnapshot struct {
	storage.KVSnapshot
	engine *snapshotCountingEngine
	closed atomic.Bool
}

func (s *countedSnapshot) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		s.engine.open.Add(-1)
	}
	return s.KVSnapshot.Close()
}

// waitForOpenSnapshots polls until e has exactly want open snapshots or the
// timeout expires, and returns the last count. Superseded views are closed
// asynchronously (two-phase reclamation, then the store's idle closer), so
// counts only settle once the store has been quiet briefly.
func waitForOpenSnapshots(e *snapshotCountingEngine, want int64, timeout time.Duration) int64 {
	deadline := time.Now().Add(timeout)
	for {
		got := e.open.Load()
		if got == want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// supersedeAndCheckNoLeakedViews commits two more momentums on the current
// frontier so every view pinned during the reorg is retired, then checks that
// only the current frontier view still holds a snapshot.
func supersedeAndCheckNoLeakedViews(t *testing.T, env *protoTestEnv, eng *snapshotCountingEngine, what string) {
	t.Helper()
	for i := 0; i < 2; i++ {
		if _, err := importNextDPMomentum(env, 7); err != nil {
			t.Fatalf("import %d after panic: %v", i, err)
		}
	}
	if got := waitForOpenSnapshots(eng, 1, 5*time.Second); got != 1 {
		t.Fatalf("open nom snapshots = %d, want 1 (the current frontier view): %s leaked a pinned view", got, what)
	}
}

type panicOnInsertListener struct {
	hash  types.Hash
	value any
}

func (l *panicOnInsertListener) InsertMomentum(m *nom.Momentum) {
	if m != nil && m.Hash == l.hash {
		panic(l.value)
	}
}

func (*panicOnInsertListener) DeleteMomentum(*nom.Momentum) {}

// TestReorgPruneReleasesFrontierViewWhenListenerPanics checks that a listener
// panicking after L1 release neither leaks the view pinned for the reorg prune
// nor undoes the prune: eviction already happened under L1, and only its
// notifications were still pending.
func TestReorgPruneReleasesFrontierViewWhenListenerPanics(t *testing.T) {
	eng := &snapshotCountingEngine{MemEngine: storage.NewMemEngine()}
	f := newReorgPruneFixture(t, reorgPruneOptions{nomEngine: eng})
	env := f.env

	// At rest only the current frontier view holds a snapshot.
	if got := waitForOpenSnapshots(eng, 1, 5*time.Second); got != 1 {
		t.Fatalf("setup: open nom snapshots = %d, want 1", got)
	}

	staged := f.stageCarolBeforeReorgPrune(t)
	sentinel := errors.New("listener panic (LUP-200 regression)")
	bad := &panicOnInsertListener{hash: f.sideTip.Hash, value: sentinel}
	env.mp.RegisterListener(bad)

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _ = f.rm.ApplyBatch(context.Background(), makeNodeID(201), f.side)
	}()
	if recovered != sentinel {
		t.Fatalf("ApplyBatch recovered %v, want listener panic %v", recovered, sentinel)
	}
	env.mp.UnregisterListener(bad)
	if env.mp.Hash() != f.sideTip.Hash {
		t.Fatalf("frontier = %s, want side-chain tip %s", env.mp.Hash(), f.sideTip.Hash)
	}
	if err := staged(); err != nil {
		t.Fatal(err)
	}
	if env.ap.HasUncommittedBlocks(f.carol.addr) {
		t.Fatalf("carol's stale block must be evicted under L1 even though a listener panicked before notifications finished")
	}
	if n := len(env.ap.GetUncommittedAccountBlocksByAddress(f.alice.addr)); n != len(f.aliceChain) {
		t.Fatalf("alice pending blocks = %d, want %d", n, len(f.aliceChain))
	}

	supersedeAndCheckNoLeakedViews(t, env, eng, "the listener panic path")
}

// panickingSealVerifier panics on its panicOnCall-th VerifySeal call and
// accepts every other seal.
type panickingSealVerifier struct {
	panicOnCall int64
	value       any
	calls       atomic.Int64
}

func (s *panickingSealVerifier) VerifySeal(*chain.MomentumStore, *nom.Momentum) error {
	if s.calls.Add(1) == s.panicOnCall {
		panic(s.value)
	}
	return nil
}

func (*panickingSealVerifier) MaxReorgDepth(frontierHeight, finalizedHeight uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontierHeight, finalizedHeight)
}

// TestReorgPruneReleasesViewsWhenSealVerifierPanics checks the views pinned
// earlier in a reorg are released when a seal verifier panics while using
// them: the fork-ancestor view during side-chain prevalidation (first
// VerifySeal call) and the frontier view of a direct side-chain import (second
// call, from ApplyMomentum on the first side momentum).
func TestReorgPruneReleasesViewsWhenSealVerifierPanics(t *testing.T) {
	for _, tc := range []struct {
		name        string
		panicOnCall int64
	}{
		{name: "fork-ancestor-prevalidation", panicOnCall: 1},
		{name: "direct-side-chain-import", panicOnCall: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := &snapshotCountingEngine{MemEngine: storage.NewMemEngine()}
			sentinel := fmt.Errorf("seal verifier panic (%s)", tc.name)
			seal := &panickingSealVerifier{panicOnCall: tc.panicOnCall, value: sentinel}
			f := newReorgPruneFixture(t, reorgPruneOptions{nomEngine: eng, seal: seal})
			env := f.env

			if got := waitForOpenSnapshots(eng, 1, 5*time.Second); got != 1 {
				t.Fatalf("setup: open nom snapshots = %d, want 1", got)
			}

			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_, _ = f.rm.ApplyBatch(context.Background(), makeNodeID(202), f.side)
			}()
			if recovered != sentinel {
				t.Fatalf("ApplyBatch recovered %v, want seal verifier panic %v", recovered, sentinel)
			}
			if got := seal.calls.Load(); got != tc.panicOnCall {
				t.Fatalf("VerifySeal calls = %d, want %d", got, tc.panicOnCall)
			}

			supersedeAndCheckNoLeakedViews(t, env, eng, "the seal verifier panic path")
		})
	}
}
