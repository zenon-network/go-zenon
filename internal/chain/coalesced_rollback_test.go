package chain

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Regression tests for #76 (LUP-140). CommitCoalescedBatch must resolve every
// deterministic DelegationIndex, TimestampIndex, and ChainCache failure before
// bc.Commit() publishes the batch. A batch rejected by any of them must never
// write NomStore frontier metadata, publish a FrontierView, move an index
// identifier, advance finality, write anything to the ChainCache store, or let
// AccountPool admission act on its tentative confirmations. Only a failure
// after bc.Commit() (a broken index invariant, or the ChainCache engine write)
// may expose a rejected batch, and that is always reported as
// ErrCanonicalStateUncertain.

var (
	errInjectedRollbackRead = errors.New("test: injected rollback patch read failure")
	errInjectedCommit       = errors.New("test: injected NomStore batch commit failure")
	errInjectedCacheCommit  = errors.New("test: injected ChainCache batch commit failure")
)

// coalescedFaultEngine wraps a NomStore or ChainCache KVEngine. It counts
// batch commit attempts and successes and the DeleteRange calls staged into
// batches (only VersionedStore.ResetAll, a full wipe, issues those), fails
// batch commits while failCommits is set, and fails every Get of a
// VersionedStore rollback patch key ([PrefixRollback] || be_u64(height)) while
// failRollbackReads is set. Only Pop/PopTo (and historical rollback-patch
// readers, which commits never use) read those keys.
type coalescedFaultEngine struct {
	storage.KVEngine
	failRollbackReads atomic.Bool
	rollbackReadHits  atomic.Int64
	failCommits       atomic.Bool
	commitErr         error // returned by a failed commit (default errInjectedCommit)
	commitAttempts    atomic.Int64
	commits           atomic.Int64
	deleteRanges      atomic.Int64
}

func (e *coalescedFaultEngine) Get(key []byte) ([]byte, io.Closer, error) {
	if e.failRollbackReads.Load() && len(key) == 9 && key[0] == storage.PrefixRollback {
		e.rollbackReadHits.Add(1)
		return nil, nil, errInjectedRollbackRead
	}
	return e.KVEngine.Get(key)
}

func (e *coalescedFaultEngine) NewBatch() storage.KVBatch {
	return &coalescedFaultBatch{KVBatch: e.KVEngine.NewBatch(), eng: e}
}

type coalescedFaultBatch struct {
	storage.KVBatch
	eng *coalescedFaultEngine
}

func (b *coalescedFaultBatch) DeleteRange(start, end []byte) error {
	b.eng.deleteRanges.Add(1)
	return b.KVBatch.DeleteRange(start, end)
}

func (b *coalescedFaultBatch) Commit(sync bool) error {
	b.eng.commitAttempts.Add(1)
	if b.eng.failCommits.Load() {
		if b.eng.commitErr != nil {
			return b.eng.commitErr
		}
		return errInjectedCommit
	}
	if err := b.KVBatch.Commit(sync); err != nil {
		return err
	}
	b.eng.commits.Add(1)
	return nil
}

type coalescedFault int

const (
	coalescedFaultNone coalescedFault = iota
	coalescedFaultDelegIndex
	coalescedFaultTimeIndex
	coalescedFaultChainCache
	coalescedFaultNomCommit // bc.Commit() fails after the ChainCache batch was prepared
)

// coalescedRejectFaults are the faults that reject a batch before publication.
var coalescedRejectFaults = []coalescedFault{
	coalescedFaultDelegIndex, coalescedFaultTimeIndex, coalescedFaultChainCache, coalescedFaultNomCommit,
}

func (f coalescedFault) String() string {
	switch f {
	case coalescedFaultNone:
		return "none"
	case coalescedFaultDelegIndex:
		return "delegation-index"
	case coalescedFaultTimeIndex:
		return "timestamp-index"
	case coalescedFaultChainCache:
		return "chain-cache"
	case coalescedFaultNomCommit:
		return "nom-commit"
	}
	return fmt.Sprintf("fault(%d)", int(f))
}

// wantCause is the sentinel each injected fault must surface.
func (f coalescedFault) wantCause() error {
	switch f {
	case coalescedFaultDelegIndex:
		return ErrInvalidPillarRecord
	case coalescedFaultTimeIndex:
		return ErrTimestampNotMonotonic
	case coalescedFaultChainCache:
		return cache.ErrInvalidNomValue
	case coalescedFaultNomCommit:
		return errInjectedCommit
	}
	return nil
}

// wantHookPoints lists the CommitCoalescedBatch steps a batch rejected by f
// reaches, in order.
func (f coalescedFault) wantHookPoints() []coalescedHookPoint {
	switch f {
	case coalescedFaultDelegIndex, coalescedFaultTimeIndex:
		return []coalescedHookPoint{coalescedHookRejected}
	case coalescedFaultChainCache:
		return []coalescedHookPoint{coalescedHookStaged, coalescedHookRejected}
	case coalescedFaultNomCommit:
		return []coalescedHookPoint{coalescedHookStaged, coalescedHookCachePrepared, coalescedHookRejected}
	}
	return []coalescedHookPoint{coalescedHookStaged, coalescedHookCachePrepared, coalescedHookCommitted}
}

const (
	coalescedBatchLen   = 4
	coalescedFaultIndex = 2 // items 0..1 stage cleanly into every index before the fault
)

var (
	crAlice   = testUserAddr(0x41)
	crBob     = testUserAddr(0x42)
	crBacker1 = testDelAddr(0x0b, 1)
	crBacker2 = testDelAddr(0x0b, 2)
	crBacker3 = testDelAddr(0x0b, 3)
	crPillars = []string{"Alpha", "Beta"}
)

type coalescedRollbackFixture struct {
	eng      *coalescedFaultEngine
	cacheEng *coalescedFaultEngine
	nomStore *storage.VersionedStore
	cc       *cache.ChainCache
	ap       *AccountPool
	mp       *MomentumPool
	listener *detailedEventProbeListener

	base            *nom.Momentum
	pending         *nom.AccountBlock
	pendingPatch    *storage.Patch // pending's stored AccountPool patch (with SetFrontier keys)
	baseDelegations []types.PillarDelegation
	baseChainPlasma common.Uint256
	baseFinalized   uint64
	baseInserted    int
}

func crPutChainPlasma(p *storage.Patch, addr types.Address, val []byte) {
	acctPref := AccountStorePrefix(addr)
	var key [1 + types.AddressSize + 1]byte
	copy(key[:21], acctPref[:])
	key[21] = KeyAccountChainPlasma
	p.Put(key[:], val)
}

func crChainPlasma32(v uint64) []byte {
	b32 := common.FromUint64(v).ToBytes32()
	return b32[:]
}

func crPillar(name string, prod types.Address) PillarInfoRecord {
	return PillarInfoRecord{
		Name:                  name,
		BlockProducingAddress: prod,
		StakeAddress:          testDelAddr(0x0c, uint32(len(name))),
		Amount:                common.FromUint64(15_000 * 100_000_000),
		RegistrationTime:      100,
		PillarType:            2,
	}
}

// newCoalescedRollbackFixture commits heights 1..2 (pillars, delegations, ZNN
// balances, ChainPlasma) through AddMomentumTransaction with a real finality
// hook (every committed height is final), and seeds one uncommitted
// AccountPool block that batch item 0 confirms.
func newCoalescedRollbackFixture(t *testing.T) *coalescedRollbackFixture {
	t.Helper()
	mem := storage.NewMemEngine()
	t.Cleanup(func() { _ = mem.Close() })
	eng := &coalescedFaultEngine{KVEngine: mem}

	nomStore, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	cacheMem := storage.NewMemEngine()
	t.Cleanup(func() { _ = cacheMem.Close() })
	cacheEng := &coalescedFaultEngine{KVEngine: cacheMem, commitErr: errInjectedCacheCommit}
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	ap := NewAccountPool(nomStore)
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:     nomStore,
		ChainCache:   cc,
		AccountPool:  ap,
		FinalityHook: func(frontierHeight uint64) uint64 { return frontierHeight },
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	t.Cleanup(func() { _ = mp.Close() })

	listener := &detailedEventProbeListener{}
	mp.RegisterListener(listener)

	p1 := storage.NewPatch()
	testPutPillar(t, p1, crPillar("Alpha", testDelAddr(0x0a, 1)))
	testPutPillar(t, p1, crPillar("Beta", testDelAddr(0x0a, 2)))
	testPutZnn(p1, types.PillarContract, common.FromUint64(30_000*100_000_000))
	testPutZnn(p1, crBacker1, common.FromUint64(1_000))
	testPutZnn(p1, crBacker2, common.FromUint64(2_000))
	testPutDelegation(t, p1, crBacker1, "Alpha")
	crPutChainPlasma(p1, crAlice, crChainPlasma32(10_000))
	m1 := makeMomentum(1, 1000, types.ZeroHash, types.ZeroHash)
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m1},
		Changes:  p1,
	}); err != nil {
		t.Fatalf("AddMomentumTransaction(1): %v", err)
	}

	p2 := storage.NewPatch()
	testPutDelegation(t, p2, crBacker2, "Beta")
	testPutZnn(p2, crBacker1, common.FromUint64(1_500))
	crPutChainPlasma(p2, crAlice, crChainPlasma32(20_000))
	m2 := makeMomentum(2, 1010, m1.Hash, types.ZeroHash)
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2},
		Changes:  p2,
	}); err != nil {
		t.Fatalf("AddMomentumTransaction(2): %v", err)
	}

	pending := makePricedSendBlock(crAlice, crBob, 1, types.ZeroHash, m1.Identifier(), 21_000, 0, 21_000, 21_000, 7)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: pending}, true, 1000, 1000); err != nil {
		t.Fatalf("AddAccountBlockTransaction: %v", err)
	}
	if !ap.HasUncommittedBlocks(crAlice) {
		t.Fatalf("seeded AccountPool block is not uncommitted")
	}
	pendingPatch, ok := ap.GetPatch(crAlice, pending.Identifier())
	if !ok {
		t.Fatalf("seeded AccountPool block has no stored patch")
	}

	fx := &coalescedRollbackFixture{
		eng:          eng,
		cacheEng:     cacheEng,
		nomStore:     nomStore,
		cc:           cc,
		ap:           ap,
		mp:           mp,
		listener:     listener,
		base:         m2,
		pending:      pending,
		pendingPatch: pendingPatch,
	}
	dels, ok := mp.DelegationIndex().DelegationsForFrontier(m2.Identifier())
	if !ok || len(dels) != len(crPillars) {
		t.Fatalf("base DelegationsForFrontier = (%+v, %v)", dels, ok)
	}
	fx.baseDelegations = dels
	fx.baseChainPlasma, err = cc.GetChainPlasma(crAlice, m2.Height)
	if err != nil || fx.baseChainPlasma != common.FromUint64(20_000) {
		t.Fatalf("base ChainPlasma = (%s, %v), want 20000", fx.baseChainPlasma.String(), err)
	}
	fx.baseFinalized = mp.FinalizedHeight()
	if fx.baseFinalized != m2.Height {
		t.Fatalf("base FinalizedHeight = %d, want %d (finality hook not installed)", fx.baseFinalized, m2.Height)
	}
	listener.mu.Lock()
	fx.baseInserted = len(listener.inserted)
	listener.mu.Unlock()
	verifyIndexMatchesFullScan(t, "fixture-base", nomStore, mp.DelegationIndex(), crPillars)
	return fx
}

// buildBatch stages heights base+1..base+coalescedBatchLen with delegation, ZNN,
// pillar, ChainPlasma, and (item 0) account-chain mutations, injecting fault at
// coalescedFaultIndex.
func (fx *coalescedRollbackFixture) buildBatch(t *testing.T, fault coalescedFault) (*storage.BatchCommitter, []CoalescedMomentumItem) {
	t.Helper()
	return fx.buildBatchN(t, coalescedBatchLen, coalescedFaultIndex, fault)
}

// buildBatchN stages n heights on top of the fixture base. Item 0 commits the
// pending AccountPool block (its account frontier keys) and items 0..3 carry
// delegation and pillar changes. fault is injected at item faultIdx.
func (fx *coalescedRollbackFixture) buildBatchN(t *testing.T, n, faultIdx int, fault coalescedFault) (*storage.BatchCommitter, []CoalescedMomentumItem) {
	t.Helper()
	bc, err := fx.nomStore.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	items := make([]CoalescedMomentumItem, 0, n)
	prev := fx.base
	for i := 0; i < n; i++ {
		h := fx.base.Height + uint64(i) + 1
		ts := prev.TimestampUnix + 10
		p := storage.NewPatch()
		switch i {
		case 0:
			testPutDelegation(t, p, crBacker1, "Beta") // re-delegate Alpha -> Beta
			testPutZnn(p, crBacker1, common.FromUint64(1_700))
			acctPref := AccountStorePrefix(crAlice)
			for _, e := range fx.pendingPatch.Entries() {
				key := append(append([]byte(nil), acctPref[:]...), e.Key...)
				if e.Deleted {
					p.Delete(key)
				} else {
					p.Put(key, e.Value)
				}
			}
		case 1:
			testPutDelegation(t, p, crBacker3, "Alpha") // new backer, funded in the same momentum
			testPutZnn(p, crBacker3, common.FromUint64(3_000))
		case 2:
			testDelDelegation(p, crBacker2) // undelegate
			testPutZnn(p, crBacker2, common.FromUint64(2_500))
		case 3:
			testPutPillar(t, p, crPillar("Beta", testDelAddr(0x0a, 9))) // update pillar producer
		}
		plasma := crChainPlasma32(20_000 + uint64(i+1)*1_000)
		if i == faultIdx {
			switch fault {
			case coalescedFaultDelegIndex:
				k := NomPillarInfoKey("Alpha")
				p.Put(k[:], []byte{0xde, 0xad, 0xbe, 0xef}) // undecodable pillarInfo ABI
			case coalescedFaultTimeIndex:
				ts = prev.TimestampUnix - 1 // non-monotonic momentum timestamp
			case coalescedFaultChainCache:
				plasma = plasma[:31] // ChainPlasma must be exactly 32 bytes
			}
		}
		crPutChainPlasma(p, crAlice, plasma)

		m := makeMomentum(h, ts, prev.Hash, types.ZeroHash)
		fp, err := ensureMomentumFrontierPatch(m, p)
		if err != nil {
			bc.Abort()
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", h, err)
		}
		if err := bc.Stage(h, m.Hash, fp); err != nil {
			bc.Abort()
			t.Fatalf("bc.Stage(%d): %v", h, err)
		}
		var blocks []*nom.AccountBlock
		if i == 0 {
			blocks = []*nom.AccountBlock{fx.pending}
		}
		items = append(items, CoalescedMomentumItem{
			Detailed:  &nom.DetailedMomentum{Momentum: m, AccountBlocks: blocks},
			FullPatch: fp,
		})
		prev = m
	}
	return bc, items
}

// coalescedAttempt is the outcome of one CommitCoalescedBatch call.
type coalescedAttempt struct {
	ev             *DeferredChainEvents
	err            error
	commitAttempts int64 // NomStore engine batch commits attempted during the call
	commits        int64 // NomStore engine batch commits that succeeded during the call

	cacheCommitAttempts int64 // ChainCache engine batch commits attempted during the call
	cacheCommits        int64 // ChainCache engine batch commits that succeeded during the call
	cacheDeleteRanges   int64 // ChainCache engine DeleteRange calls (a ResetAll wipe) during the call
}

// commit runs CommitCoalescedBatch, failing the NomStore batch commit when
// fault is coalescedFaultNomCommit, and counts NomStore engine batch commits.
func (fx *coalescedRollbackFixture) commit(bc *storage.BatchCommitter, items []CoalescedMomentumItem, fault coalescedFault) coalescedAttempt {
	attempts0, commits0 := fx.eng.commitAttempts.Load(), fx.eng.commits.Load()
	cAttempts0, cCommits0, cRanges0 := fx.cacheEng.commitAttempts.Load(), fx.cacheEng.commits.Load(), fx.cacheEng.deleteRanges.Load()
	if fault == coalescedFaultNomCommit {
		fx.eng.failCommits.Store(true)
		defer fx.eng.failCommits.Store(false)
	}
	ev, err := fx.mp.CommitCoalescedBatch(bc, items)
	return coalescedAttempt{
		ev:             ev,
		err:            err,
		commitAttempts: fx.eng.commitAttempts.Load() - attempts0,
		commits:        fx.eng.commits.Load() - commits0,

		cacheCommitAttempts: fx.cacheEng.commitAttempts.Load() - cAttempts0,
		cacheCommits:        fx.cacheEng.commits.Load() - cCommits0,
		cacheDeleteRanges:   fx.cacheEng.deleteRanges.Load() - cRanges0,
	}
}

// assertCleanRejection checks the error and the absence of any NomStore or
// ChainCache write for a batch rejected before publication by fault.
func (fx *coalescedRollbackFixture) assertCleanRejection(t *testing.T, label string, fault coalescedFault, a coalescedAttempt) {
	t.Helper()
	if a.err == nil {
		t.Fatalf("%s: CommitCoalescedBatch succeeded despite injected %s fault", label, fault)
	}
	if !errors.Is(a.err, fault.wantCause()) {
		t.Fatalf("%s: err = %v, want cause %v", label, a.err, fault.wantCause())
	}
	if !errors.Is(a.err, ErrLocalStateFailure) {
		t.Fatalf("%s: err = %v, want ErrLocalStateFailure classification", label, a.err)
	}
	if errors.Is(a.err, ErrCanonicalStateUncertain) {
		t.Fatalf("%s: err = %v: reported ErrCanonicalStateUncertain for a batch that was never published", label, a.err)
	}
	if a.ev != nil {
		t.Fatalf("%s: CommitCoalescedBatch returned events for a rejected batch: %+v", label, a.ev)
	}
	wantAttempts := int64(0)
	if fault == coalescedFaultNomCommit {
		wantAttempts = 1 // the failing bc.Commit() itself
	}
	if a.commitAttempts != wantAttempts || a.commits != 0 {
		t.Fatalf("%s: NomStore engine batch commits attempted=%d succeeded=%d, want %d and 0",
			label, a.commitAttempts, a.commits, wantAttempts)
	}
	// The ChainCache batch is only prepared in memory before bc.Commit(): a
	// rejected batch must not have written, popped, or wiped the cache store.
	if a.cacheCommitAttempts != 0 || a.cacheDeleteRanges != 0 {
		t.Fatalf("%s: ChainCache engine batch commits attempted=%d DeleteRange=%d for a batch rejected before publication, want 0 and 0",
			label, a.cacheCommitAttempts, a.cacheDeleteRanges)
	}
	fx.assertDiskFrontier(t, label, fx.base.Identifier())
}

// assertDiskFrontier reopens a VersionedStore over the NomStore engine and
// checks the frontier metadata persisted on disk.
func (fx *coalescedRollbackFixture) assertDiskFrontier(t *testing.T, label string, want types.HashHeight) {
	t.Helper()
	reopened, err := storage.NewVersionedStore(fx.eng.KVEngine, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("%s: reopen NomStore: %v", label, err)
	}
	got := reopened.Frontier()
	_ = reopened.Close()
	if got != want {
		t.Fatalf("%s: on-disk NomStore frontier metadata = %+v, want %+v", label, got, want)
	}
}

func (fx *coalescedRollbackFixture) insertedSinceBase() []uint64 {
	fx.listener.mu.Lock()
	defer fx.listener.mu.Unlock()
	return append([]uint64(nil), fx.listener.inserted[fx.baseInserted:]...)
}

// committedAccountFrontier returns addr's committed account frontier as
// AccountPool admission reads it (from the live NomStore FrontierView).
func (fx *coalescedRollbackFixture) committedAccountFrontier(t *testing.T, addr types.Address) types.HashHeight {
	t.Helper()
	view := fx.nomStore.AcquireView()
	if view == nil {
		t.Fatalf("AcquireView: store closed")
	}
	defer view.Release()
	hh, err := readCommittedFrontier(addr, view)
	if err != nil {
		t.Fatalf("readCommittedFrontier: %v", err)
	}
	return hh
}

// assertNoBatchSideEffects checks the effects that must be absent for any
// rejected batch: no listener events, no finality advance, and no AccountPool
// reconciliation.
func (fx *coalescedRollbackFixture) assertNoBatchSideEffects(t *testing.T, label string) {
	t.Helper()
	if got := fx.insertedSinceBase(); len(got) != 0 {
		t.Fatalf("%s: InsertMomentum fired for rejected batch: %v", label, got)
	}
	if got := fx.mp.FinalizedHeight(); got != fx.baseFinalized {
		t.Fatalf("%s: FinalizedHeight = %d, want %d", label, got, fx.baseFinalized)
	}
	if !fx.ap.HasUncommittedBlocks(crAlice) {
		t.Fatalf("%s: AccountPool reconciled a block confirmed only by the rejected batch", label)
	}
}

// assertAtBase checks that the canonical store and every in-memory index and
// cache are at the pre-batch frontier with pre-batch contents.
func (fx *coalescedRollbackFixture) assertAtBase(t *testing.T, label string, items []CoalescedMomentumItem) {
	t.Helper()
	baseHH := fx.base.Identifier()

	if fx.mp.Height() != baseHH.Height || fx.mp.Hash() != baseHH.Hash {
		t.Fatalf("%s: store frontier = (%d,%s), want (%d,%s)", label, fx.mp.Height(), fx.mp.Hash(), baseHH.Height, baseHH.Hash)
	}
	front, err := fx.mp.Frontier()
	if err != nil || front == nil || front.Hash != baseHH.Hash {
		t.Fatalf("%s: Frontier() = (%v, %v), want hash %s", label, front, err, baseHH.Hash)
	}
	if got := fx.mp.SporkIndex().Identifier(); got != baseHH {
		t.Fatalf("%s: SporkIndex identifier = %+v, want %+v", label, got, baseHH)
	}
	if got := fx.mp.DelegationIndex().Identifier(); got != baseHH {
		t.Fatalf("%s: DelegationIndex identifier = %+v, want %+v", label, got, baseHH)
	}
	if got := fx.mp.TimestampIndex().Identifier(); got != baseHH {
		t.Fatalf("%s: TimestampIndex identifier = %+v, want %+v", label, got, baseHH)
	}
	if _, ok := fx.mp.TimestampIndex().TimestampAt(baseHH.Height + 1); ok {
		t.Fatalf("%s: TimestampIndex holds height %d", label, baseHH.Height+1)
	}
	if _, _, matched := fx.mp.TimestampIndex().GetHeightBeforeTimeForFrontier(1<<40, baseHH); !matched {
		t.Fatalf("%s: TimestampIndex snapshot does not match the base frontier", label)
	}

	// DelegationIndex contents equal both a full store scan and the pre-batch snapshot.
	verifyIndexMatchesFullScan(t, label, fx.nomStore, fx.mp.DelegationIndex(), crPillars)
	dels, ok := fx.mp.DelegationIndex().DelegationsForFrontier(baseHH)
	if !ok {
		t.Fatalf("%s: DelegationsForFrontier(base) missed", label)
	}
	assertDelegationsEqual(t, label+" (delegations vs pre-batch)", dels, fx.baseDelegations)

	if fx.cc.Height() != baseHH.Height || fx.cc.Hash() != baseHH.Hash {
		t.Fatalf("%s: ChainCache frontier = (%d,%s), want (%d,%s)", label, fx.cc.Height(), fx.cc.Hash(), baseHH.Height, baseHH.Hash)
	}
	tip := items[len(items)-1].Detailed.Momentum.Height
	if got, err := fx.cc.GetChainPlasma(crAlice, tip); err != nil || got != fx.baseChainPlasma {
		t.Fatalf("%s: ChainCache ChainPlasma(alice,%d) = (%s, %v), want pre-batch %s", label, tip, got.String(), err, fx.baseChainPlasma.String())
	}

	// Batch heights are not canonical.
	for _, it := range items {
		hh := it.Detailed.Momentum.Identifier()
		if ms, rel, err := fx.mp.GetMomentumStoreAt(hh); err == nil {
			rel()
			t.Fatalf("%s: GetMomentumStoreAt(%d) = (%v, nil) for a rejected batch, want error", label, hh.Height, ms)
		}
	}
	if hh := fx.committedAccountFrontier(t, crAlice); !hh.IsZero() {
		t.Fatalf("%s: committed account frontier of alice = %+v, want none", label, hh)
	}

	fx.assertNoBatchSideEffects(t, label)
}

func TestCommitCoalescedBatchFailureRejectsBeforePublication(t *testing.T) {
	// Reference: a pool that commits the clean batch with no failed attempt.
	control := newCoalescedRollbackFixture(t)
	cbc, citems := control.buildBatch(t, coalescedFaultNone)
	ca := control.commit(cbc, citems, coalescedFaultNone)
	if ca.err != nil {
		t.Fatalf("control CommitCoalescedBatch: %v", ca.err)
	}
	if ca.commits != 1 {
		t.Fatalf("control: NomStore batch commits = %d, want exactly 1", ca.commits)
	}
	ca.ev.Notify()

	for _, fault := range coalescedRejectFaults {
		t.Run(fault.String(), func(t *testing.T) {
			fx := newCoalescedRollbackFixture(t)
			bc, items := fx.buildBatch(t, fault)

			var points []coalescedHookPoint
			fx.mp.coalescedHook = func(p coalescedHookPoint) { points = append(points, p) }
			a := fx.commit(bc, items, fault)
			fx.mp.coalescedHook = nil

			fx.assertCleanRejection(t, "rejected", fault, a)
			if fmt.Sprint(points) != fmt.Sprint(fault.wantHookPoints()) {
				t.Fatalf("steps reached = %v, want %v", points, fault.wantHookPoints())
			}
			fx.assertAtBase(t, "rejected", items)

			// The pool stays fully usable: the clean batch commits on top of the
			// base and ends bit-for-bit equal to the control pool.
			bc2, items2 := fx.buildBatch(t, coalescedFaultNone)
			a2 := fx.commit(bc2, items2, coalescedFaultNone)
			if a2.err != nil {
				t.Fatalf("re-commit clean batch: %v", a2.err)
			}
			a2.ev.Notify()
			assertCoalescedPoolsEqual(t, fx, control, items2)
			fx.assertDiskFrontier(t, "recommitted", items2[len(items2)-1].Detailed.Momentum.Identifier())
		})
	}
}

func assertCoalescedPoolsEqual(t *testing.T, got, want *coalescedRollbackFixture, items []CoalescedMomentumItem) {
	t.Helper()
	tip := items[len(items)-1].Detailed.Momentum.Identifier()
	if got.mp.Height() != tip.Height || got.mp.Hash() != tip.Hash ||
		want.mp.Height() != tip.Height || want.mp.Hash() != tip.Hash {
		t.Fatalf("frontiers: got (%d,%s) control (%d,%s), want (%d,%s)",
			got.mp.Height(), got.mp.Hash(), want.mp.Height(), want.mp.Hash(), tip.Height, tip.Hash)
	}
	for name, pair := range map[string][2]types.HashHeight{
		"SporkIndex":      {got.mp.SporkIndex().Identifier(), want.mp.SporkIndex().Identifier()},
		"DelegationIndex": {got.mp.DelegationIndex().Identifier(), want.mp.DelegationIndex().Identifier()},
		"TimestampIndex":  {got.mp.TimestampIndex().Identifier(), want.mp.TimestampIndex().Identifier()},
	} {
		if pair[0] != tip || pair[1] != tip {
			t.Fatalf("%s identifier: got %+v control %+v, want %+v", name, pair[0], pair[1], tip)
		}
	}
	verifyIndexMatchesFullScan(t, "recovered", got.nomStore, got.mp.DelegationIndex(), crPillars)
	gotDels, ok1 := got.mp.DelegationIndex().DelegationsForFrontier(tip)
	wantDels, ok2 := want.mp.DelegationIndex().DelegationsForFrontier(tip)
	if !ok1 || !ok2 {
		t.Fatalf("DelegationsForFrontier(tip) matched = (%v, %v)", ok1, ok2)
	}
	assertDelegationsEqual(t, "recovered vs control delegations", gotDels, wantDels)

	for h := uint64(1); h <= tip.Height; h++ {
		gts, gok := got.mp.TimestampIndex().TimestampAt(h)
		wts, wok := want.mp.TimestampIndex().TimestampAt(h)
		if gts != wts || gok != wok {
			t.Fatalf("TimestampAt(%d): got (%d,%v) control (%d,%v)", h, gts, gok, wts, wok)
		}
		gcp, gerr := got.cc.GetChainPlasma(crAlice, h)
		wcp, werr := want.cc.GetChainPlasma(crAlice, h)
		if gerr != nil || werr != nil || gcp != wcp {
			t.Fatalf("ChainPlasma(alice,%d): got (%s,%v) control (%s,%v)", h, gcp.String(), gerr, wcp.String(), werr)
		}
	}
	if got.cc.Height() != tip.Height || got.cc.Hash() != tip.Hash {
		t.Fatalf("ChainCache frontier = (%d,%s), want (%d,%s)", got.cc.Height(), got.cc.Hash(), tip.Height, tip.Hash)
	}
	if got.mp.FinalizedHeight() != tip.Height || want.mp.FinalizedHeight() != tip.Height {
		t.Fatalf("FinalizedHeight: got %d control %d, want %d", got.mp.FinalizedHeight(), want.mp.FinalizedHeight(), tip.Height)
	}
	if got.ap.HasUncommittedBlocks(crAlice) || want.ap.HasUncommittedBlocks(crAlice) {
		t.Fatalf("AccountPool not reconciled after clean batch: got=%v control=%v",
			got.ap.HasUncommittedBlocks(crAlice), want.ap.HasUncommittedBlocks(crAlice))
	}
	gotIns := got.insertedSinceBase()
	if len(gotIns) != len(items) {
		t.Fatalf("recovered pool inserted %v, want exactly the %d clean heights", gotIns, len(items))
	}
	for i, h := range gotIns {
		if h != items[i].Detailed.Momentum.Height {
			t.Fatalf("recovered pool inserted %v, want heights of the clean batch", gotIns)
		}
	}
}

// TestCommitCoalescedBatchPostCommitPublishFailureIsFatal covers the only path
// on which a rejected batch can have been visible: bc.Commit() succeeded and
// then publishing a staged index fails (an invariant broken under opMu) or the
// prepared ChainCache batch cannot be written. The batch is rolled back, and
// the result is always ErrCanonicalStateUncertain.
func TestCommitCoalescedBatchPostCommitPublishFailureIsFatal(t *testing.T) {
	for _, rollbackFails := range []bool{false, true} {
		name := "rollback-succeeds"
		if rollbackFails {
			name = "rollback-fails"
		}
		t.Run(name, func(t *testing.T) {
			fx := newCoalescedRollbackFixture(t)
			bc, items := fx.buildBatch(t, coalescedFaultNone)
			tip := items[len(items)-1].Detailed.Momentum.Identifier()

			fx.mp.coalescedHook = func(p coalescedHookPoint) {
				if p != coalescedHookCommitted {
					return
				}
				// Move TimestampIndex off the batch base behind the pool's back.
				if err := fx.mp.TimestampIndex().AppendWithHash(fx.base.Height+1, fx.base.TimestampUnix+1, types.Hash{0x5a}); err != nil {
					t.Errorf("break TimestampIndex invariant: %v", err)
				}
				fx.eng.failRollbackReads.Store(rollbackFails)
			}
			a := fx.commit(bc, items, coalescedFaultNone)
			fx.mp.coalescedHook = nil
			fx.eng.failRollbackReads.Store(false)

			if a.err == nil {
				t.Fatalf("CommitCoalescedBatch succeeded although publishing the TimestampIndex failed")
			}
			if !errors.Is(a.err, ErrCanonicalStateUncertain) || !errors.Is(a.err, ErrIndexOutOfSync) {
				t.Fatalf("err = %v, want ErrCanonicalStateUncertain joined with ErrIndexOutOfSync", a.err)
			}
			if a.ev != nil {
				t.Fatalf("CommitCoalescedBatch returned events for a rejected batch: %+v", a.ev)
			}
			if a.commits < 1 {
				t.Fatalf("bc.Commit() never wrote the batch (commits=%d)", a.commits)
			}
			fx.assertNoBatchSideEffects(t, name)

			if rollbackFails {
				if fx.eng.rollbackReadHits.Load() == 0 {
					t.Fatalf("rollback was never attempted (no rollback-patch reads)")
				}
				if !errors.Is(a.err, errInjectedRollbackRead) {
					t.Fatalf("err = %v, want the rollback failure joined in", a.err)
				}
				if fx.mp.Height() != tip.Height || fx.mp.Hash() != tip.Hash {
					t.Fatalf("store frontier = (%d,%s), want unpopped batch tip %+v", fx.mp.Height(), fx.mp.Hash(), tip)
				}
				return
			}
			// The rollback restored every view to the base, including the
			// TimestampIndex the hook corrupted.
			fx.assertAtBase(t, name, items)
			fx.assertDiskFrontier(t, name, fx.base.Identifier())
		})
	}

	// The ChainCache batch is prepared before bc.Commit() and written after
	// it, so its engine write can only fail once the batch is published. Like a
	// failed index publish, that rolls the batch back and is always fatal.
	t.Run("chain-cache-write-fails", func(t *testing.T) {
		fx := newCoalescedRollbackFixture(t)
		bc, items := fx.buildBatch(t, coalescedFaultNone)

		var points []coalescedHookPoint
		fx.mp.coalescedHook = func(p coalescedHookPoint) { points = append(points, p) }
		fx.cacheEng.failCommits.Store(true) // armed for the whole call
		a := fx.commit(bc, items, coalescedFaultNone)
		fx.cacheEng.failCommits.Store(false)
		fx.mp.coalescedHook = nil

		if !errors.Is(a.err, ErrCanonicalStateUncertain) || !errors.Is(a.err, errInjectedCacheCommit) {
			t.Fatalf("err = %v, want ErrCanonicalStateUncertain joined with the ChainCache write failure", a.err)
		}
		if errors.Is(a.err, ErrLocalStateFailure) {
			t.Fatalf("err = %v: a failure after bc.Commit() reported as a clean local rejection", a.err)
		}
		if a.ev != nil {
			t.Fatalf("CommitCoalescedBatch returned events for a rejected batch: %+v", a.ev)
		}
		if want := coalescedFaultNone.wantHookPoints(); fmt.Sprint(points) != fmt.Sprint(want) {
			t.Fatalf("steps reached = %v, want %v (the cache write comes after bc.Commit())", points, want)
		}
		if a.commits != 2 {
			t.Fatalf("NomStore engine batch commits = %d, want 2 (the published batch and its rollback)", a.commits)
		}
		if a.cacheCommitAttempts != 1 || a.cacheCommits != 0 || a.cacheDeleteRanges != 0 {
			t.Fatalf("ChainCache engine commits attempted=%d succeeded=%d DeleteRange=%d, want exactly the one failed write",
				a.cacheCommitAttempts, a.cacheCommits, a.cacheDeleteRanges)
		}
		fx.assertAtBase(t, "cache-write-failed", items)
		fx.assertDiskFrontier(t, "cache-write-failed", fx.base.Identifier())
	})

	// A rejection that finds the ChainCache unusable cannot resync it: the
	// derived state is uncertain even though NomStore was never written.
	t.Run("chain-cache-closed", func(t *testing.T) {
		fx := newCoalescedRollbackFixture(t)
		bc, items := fx.buildBatch(t, coalescedFaultNone)
		if err := fx.cc.Close(); err != nil {
			t.Fatalf("ChainCache.Close: %v", err)
		}
		a := fx.commit(bc, items, coalescedFaultNone)
		if a.err == nil {
			t.Fatalf("CommitCoalescedBatch succeeded with a closed ChainCache")
		}
		if !errors.Is(a.err, ErrCanonicalStateUncertain) || !errors.Is(a.err, storage.ErrClosed) {
			t.Fatalf("err = %v, want ErrCanonicalStateUncertain joined with storage.ErrClosed", a.err)
		}
		if a.ev != nil {
			t.Fatalf("CommitCoalescedBatch returned events for a rejected batch: %+v", a.ev)
		}
		if a.commitAttempts != 0 {
			t.Fatalf("NomStore engine batch commits attempted = %d, want 0", a.commitAttempts)
		}
		if fx.mp.Height() != fx.base.Height || fx.mp.Hash() != fx.base.Hash {
			t.Fatalf("store frontier = (%d,%s), want base (%d,%s)", fx.mp.Height(), fx.mp.Hash(), fx.base.Height, fx.base.Hash)
		}
		fx.assertDiskFrontier(t, "cache-closed", fx.base.Identifier())
		fx.assertNoBatchSideEffects(t, "cache-closed")
		_ = items
	})
}

// TestCommitCoalescedBatchRejectedBatchInvisibleToConcurrentReaders gates every
// step a rejected batch reaches and, while it is held there, requires
// concurrent lock-free readers to observe exactly the base (Height, Hash) on
// the FrontierView, Frontier(), and every index view.
func TestCommitCoalescedBatchRejectedBatchInvisibleToConcurrentReaders(t *testing.T) {
	fx := newCoalescedRollbackFixture(t)
	baseHH := fx.base.Identifier()

	// sporkLeadSeq is odd while SporkIndex may lead the published frontier by
	// design (from its advance for a batch whose bc.Commit() then fails, until
	// the rejection is undone), and even otherwise. A reader samples it before
	// and after looking at SporkIndex and is strict unless a lead window
	// overlapped the look (seqlock), so a flag read just before the window
	// opened can never excuse or condemn the wrong observation. ChainCache is
	// only prepared in memory before bc.Commit(), so it must never lead.
	var sporkLeadSeq atomic.Uint64
	sporkLedSince := func(seq uint64) bool { return seq%2 == 1 || sporkLeadSeq.Load() != seq }
	var reads atomic.Int64
	var readerErr atomic.Pointer[error]
	fail := func(format string, args ...any) {
		e := fmt.Errorf(format, args...)
		readerErr.CompareAndSwap(nil, &e)
	}

	stop := make(chan struct{})
	var stopOnce sync.Once
	var wg sync.WaitGroup
	// Registered after the fixture (and its mp.Close cleanup), so it runs first
	// and no reader goroutine outlives the pool, even after t.Fatalf.
	t.Cleanup(func() {
		stopOnce.Do(func() { close(stop) })
		wg.Wait()
	})
	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ms, rel := fx.mp.GetFrontierMomentumStore()
				if ms == nil {
					fail("GetFrontierMomentumStore returned nil")
					return
				}
				hh, err := ms.Identifier()
				rel()
				if err != nil || hh != baseHH {
					fail("FrontierView = (%+v, %v), want base %+v", hh, err, baseHH)
					return
				}
				if front, err := fx.mp.Frontier(); err != nil || front == nil || front.Identifier() != baseHH {
					fail("Frontier() = (%v, %v), want base %+v", front, err, baseHH)
					return
				}
				if got := (types.HashHeight{Hash: fx.mp.Hash(), Height: fx.mp.Height()}); got != baseHH {
					fail("Height/Hash = %+v, want base %+v", got, baseHH)
					return
				}
				if got := fx.mp.DelegationIndex().Identifier(); got != baseHH {
					fail("DelegationIndex identifier = %+v, want base %+v", got, baseHH)
					return
				}
				if got := fx.mp.TimestampIndex().Identifier(); got != baseHH {
					fail("TimestampIndex identifier = %+v, want base %+v", got, baseHH)
					return
				}
				seq := sporkLeadSeq.Load()
				if got := fx.mp.SporkIndex().Identifier(); got != baseHH && !sporkLedSince(seq) {
					fail("SporkIndex identifier = %+v, want base %+v", got, baseHH)
					return
				}
				if got := (types.HashHeight{Hash: fx.cc.Hash(), Height: fx.cc.Height()}); got != baseHH {
					fail("ChainCache frontier = %+v, want base %+v", got, baseHH)
					return
				}
				if _, ok := fx.mp.DelegationIndex().DelegationsForFrontier(baseHH); !ok {
					fail("DelegationsForFrontier(base) missed")
					return
				}
				if _, _, matched := fx.mp.TimestampIndex().GetHeightBeforeTimeForFrontier(1<<40, baseHH); !matched {
					fail("TimestampIndex does not match base")
					return
				}
				// SporkMaskForFrontier serves only the live SporkIndex tip; while
				// it leads, base readers fall back to the store by design.
				if _, ok := fx.mp.SporkIndex().SporkMaskForFrontier(baseHH); !ok && !sporkLedSince(seq) {
					fail("SporkMaskForFrontier(base) missed")
					return
				}
				if cp, err := fx.cc.GetChainPlasma(crAlice, baseHH.Height); err != nil || cp != fx.baseChainPlasma {
					fail("ChainPlasma(alice, base) = (%s, %v), want %s", cp.String(), err, fx.baseChainPlasma.String())
					return
				}
				if got := fx.mp.FinalizedHeight(); got != fx.baseFinalized {
					fail("FinalizedHeight = %d, want %d", got, fx.baseFinalized)
					return
				}
				reads.Add(1)
			}
		}()
	}

	// gate holds CommitCoalescedBatch at a step until the readers have
	// completed at least 30 more full passes.
	gate := func(p coalescedHookPoint) {
		start := reads.Load()
		deadline := time.Now().Add(10 * time.Second)
		for reads.Load() < start+30 && readerErr.Load() == nil {
			if time.Now().After(deadline) {
				fail("readers made no progress while CommitCoalescedBatch was held at step %d", p)
				return
			}
			time.Sleep(50 * time.Microsecond)
		}
	}

	for iter := 0; iter < 2*len(coalescedRejectFaults); iter++ {
		fault := coalescedRejectFaults[iter%len(coalescedRejectFaults)]
		bc, items := fx.buildBatch(t, fault)
		var points []coalescedHookPoint
		fx.mp.coalescedHook = func(p coalescedHookPoint) {
			points = append(points, p)
			gate(p)
			if p == coalescedHookCachePrepared && fault == coalescedFaultNomCommit {
				// The SporkIndex advance comes next: open the lead window.
				sporkLeadSeq.Add(1)
			}
		}
		a := fx.commit(bc, items, fault)
		fx.mp.coalescedHook = nil
		if sporkLeadSeq.Load()%2 == 1 {
			sporkLeadSeq.Add(1) // rejection undone: SporkIndex is back at the base
		}

		if p := readerErr.Load(); p != nil {
			t.Fatalf("iter %d (%s): concurrent reader: %v", iter, fault, *p)
		}
		fx.assertCleanRejection(t, fmt.Sprintf("iter %d (%s)", iter, fault), fault, a)
		if fmt.Sprint(points) != fmt.Sprint(fault.wantHookPoints()) {
			t.Fatalf("iter %d (%s): steps reached = %v, want %v", iter, fault, points, fault.wantHookPoints())
		}
		fx.assertAtBase(t, fmt.Sprintf("iter %d (%s)", iter, fault), items)
	}

	stopOnce.Do(func() { close(stop) })
	wg.Wait()
	if p := readerErr.Load(); p != nil {
		t.Fatalf("concurrent reader: %v", *p)
	}
	if reads.Load() == 0 {
		t.Fatalf("readers never completed a pass")
	}
}

type accountDeletionProbe struct {
	mu      sync.Mutex
	deleted []types.Hash
}

func (p *accountDeletionProbe) InsertAccountBlock(types.Address, *nom.AccountBlock) {}
func (p *accountDeletionProbe) DeleteAccountBlock(_ types.Address, b *nom.AccountBlock) {
	p.mu.Lock()
	p.deleted = append(p.deleted, b.Hash)
	p.mu.Unlock()
}

// TestCommitCoalescedBatchRejectionKeepsPendingBlockUnderConcurrentAdmission
// covers the AccountPool interleaving: pending block A, a failing batch that
// would confirm A, and concurrent admission of A's successor B while the batch
// is in flight. Admission must keep evaluating against the base (A pending),
// so A is never pruned as confirmed and B is admitted on top of A.
func TestCommitCoalescedBatchRejectionKeepsPendingBlockUnderConcurrentAdmission(t *testing.T) {
	for _, fault := range coalescedRejectFaults {
		t.Run(fault.String(), func(t *testing.T) {
			fx := newCoalescedRollbackFixture(t)
			probe := &accountDeletionProbe{}
			fx.ap.RegisterListener(probe)
			a := fx.pending
			b := makePricedSendBlock(crAlice, crBob, 2, a.Hash, a.MomentumAcknowledged, 21_000, 0, 21_000, 21_000, 8)

			bc, items := fx.buildBatch(t, fault)
			var admitErr error
			admitted := false
			fx.mp.coalescedHook = func(p coalescedHookPoint) {
				// At every step admission must read alice's base account frontier.
				if hh := fx.committedAccountFrontier(t, crAlice); !hh.IsZero() {
					t.Errorf("step %d: admission sees committed alice frontier %+v of an unpublished batch", p, hh)
				}
				if p != coalescedHookRejected || admitted {
					return
				}
				// Admit B on another goroutine while CommitCoalescedBatch holds
				// opMu at the last step before the rejection is cleaned up.
				admitted = true
				done := make(chan error, 1)
				go func() {
					done <- fx.ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b}, true, 1000, 1000)
				}()
				select {
				case admitErr = <-done:
				case <-time.After(10 * time.Second):
					admitErr = errors.New("admission blocked behind CommitCoalescedBatch")
				}
			}
			res := fx.commit(bc, items, fault)
			fx.mp.coalescedHook = nil

			fx.assertCleanRejection(t, "rejected", fault, res)
			if !admitted {
				t.Fatalf("successor admission never ran during the rejected batch")
			}
			if admitErr != nil {
				t.Fatalf("admission of successor B on top of pending A: %v", admitErr)
			}
			assertUncommittedChain(t, "after rejection", fx.ap, crAlice, a.Hash, b.Hash)
			probe.mu.Lock()
			deleted := append([]types.Hash(nil), probe.deleted...)
			probe.mu.Unlock()
			if len(deleted) != 0 {
				t.Fatalf("AccountPool deleted %v while the rejected batch was in flight", deleted)
			}
			fx.assertAtBase(t, "after rejection", items)

			// The clean batch confirms A; B stays pending on top of it.
			bc2, items2 := fx.buildBatch(t, coalescedFaultNone)
			a2 := fx.commit(bc2, items2, coalescedFaultNone)
			if a2.err != nil {
				t.Fatalf("re-commit clean batch: %v", a2.err)
			}
			a2.ev.Notify()
			if hh := fx.committedAccountFrontier(t, crAlice); hh != a.Identifier() {
				t.Fatalf("committed alice frontier = %+v, want A %+v", hh, a.Identifier())
			}
			assertUncommittedChain(t, "after clean batch", fx.ap, crAlice, b.Hash)
		})
	}
}

func assertUncommittedChain(t *testing.T, label string, ap *AccountPool, addr types.Address, want ...types.Hash) {
	t.Helper()
	blocks := ap.GetUncommittedAccountBlocksByAddress(addr)
	got := make([]types.Hash, len(blocks))
	for i, blk := range blocks {
		got[i] = blk.Hash
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: uncommitted chain of %s = %v, want %v", label, addr, got, want)
	}
}

// TestCommitCoalescedBatchBehindTimestampIndexResyncs covers a TimestampIndex
// behind NomStore. The batch is rejected as a local failure, the index is
// rebuilt to the exact base (Height, Hash), and the same valid batch commits on
// retry.
func TestCommitCoalescedBatchBehindTimestampIndexResyncs(t *testing.T) {
	control := newCoalescedRollbackFixture(t)
	cbc, citems := control.buildBatch(t, coalescedFaultNone)
	ca := control.commit(cbc, citems, coalescedFaultNone)
	if ca.err != nil {
		t.Fatalf("control CommitCoalescedBatch: %v", ca.err)
	}
	ca.ev.Notify()

	fx := newCoalescedRollbackFixture(t)
	fx.mp.TimestampIndex().TruncateTo(fx.base.Height - 1)

	bc, items := fx.buildBatch(t, coalescedFaultNone)
	a := fx.commit(bc, items, coalescedFaultNone)
	if a.err == nil || !errors.Is(a.err, ErrIndexOutOfSync) || !errors.Is(a.err, ErrLocalStateFailure) ||
		errors.Is(a.err, ErrCanonicalStateUncertain) {
		t.Fatalf("err = %v, want a local ErrIndexOutOfSync rejection", a.err)
	}
	if a.commitAttempts != 0 {
		t.Fatalf("NomStore engine batch commits attempted = %d, want 0", a.commitAttempts)
	}
	fx.assertAtBase(t, "behind-resynced", items)

	bc2, items2 := fx.buildBatch(t, coalescedFaultNone)
	a2 := fx.commit(bc2, items2, coalescedFaultNone)
	if a2.err != nil {
		t.Fatalf("retry after resync: %v", a2.err)
	}
	a2.ev.Notify()
	assertCoalescedPoolsEqual(t, fx, control, items2)
}

// TestRollbackToResyncsBehindTimestampIndex covers popAndSyncLocked with a
// TimestampIndex behind the rollback target: the old TruncateTo was a no-op
// that left the index behind while reporting success.
func TestRollbackToResyncsBehindTimestampIndex(t *testing.T) {
	fx := newCoalescedRollbackFixture(t)
	fx.mp.SetFinalityHook(nil)
	bc, items := fx.buildBatch(t, coalescedFaultNone)
	a := fx.commit(bc, items, coalescedFaultNone)
	if a.err != nil {
		t.Fatalf("CommitCoalescedBatch: %v", a.err)
	}
	a.ev.Notify()

	target := items[1].Detailed.Momentum.Identifier()
	fx.mp.TimestampIndex().TruncateTo(target.Height - 1) // behind the rollback target
	if err := fx.mp.RollbackTo(target.Height); err != nil {
		t.Fatalf("RollbackTo(%d): %v", target.Height, err)
	}
	if got := fx.mp.TimestampIndex().Identifier(); got != target {
		t.Fatalf("TimestampIndex identifier = %+v, want %+v", got, target)
	}
	if ts, ok := fx.mp.TimestampIndex().TimestampAt(target.Height); !ok || ts != items[1].Detailed.Momentum.TimestampUnix {
		t.Fatalf("TimestampAt(%d) = (%d,%v), want %d", target.Height, ts, ok, items[1].Detailed.Momentum.TimestampUnix)
	}
}

// buildLongBatch stages n heights; when fault is coalescedFaultTimeIndex the
// last item's timestamp regresses.
func (fx *coalescedRollbackFixture) buildLongBatch(t *testing.T, n int, fault coalescedFault) (*storage.BatchCommitter, []CoalescedMomentumItem) {
	t.Helper()
	return fx.buildBatchN(t, n, n-1, fault)
}

// longBatchLen exceeds the TimestampIndex and DelegationIndex hash histories
// (512) and the ChainCache rollback limit (100).
const longBatchLen = maxTimestampRecentHashes + 8

// TestCommitCoalescedBatchLongRejectedBatchKeepsTimestampHistory covers a
// rejected batch longer than the TimestampIndex hash history. Staging is
// private, so the base hash is never evicted and the index stays at the exact
// base (Height, Hash).
func TestCommitCoalescedBatchLongRejectedBatchKeepsTimestampHistory(t *testing.T) {
	fx := newCoalescedRollbackFixture(t)
	bc, items := fx.buildLongBatch(t, longBatchLen, coalescedFaultTimeIndex)
	a := fx.commit(bc, items, coalescedFaultTimeIndex)
	fx.assertCleanRejection(t, "long-rejected", coalescedFaultTimeIndex, a)
	fx.assertAtBase(t, "long-rejected", items)

	bc2, items2 := fx.buildLongBatch(t, longBatchLen, coalescedFaultNone)
	a2 := fx.commit(bc2, items2, coalescedFaultNone)
	if a2.err != nil {
		t.Fatalf("commit clean long batch: %v", a2.err)
	}
	a2.ev.Notify()
	tip := items2[len(items2)-1].Detailed.Momentum.Identifier()
	if got := fx.mp.TimestampIndex().Identifier(); got != tip {
		t.Fatalf("TimestampIndex identifier = %+v, want %+v", got, tip)
	}
}

// TestCommitCoalescedBatchLongPostCommitRollbackRebuildsTimestampIndex covers
// the post-commit rollback of a batch longer than the TimestampIndex hash
// history: the published batch evicted the base hash, so resync must rebuild
// from NomStore instead of truncating to (base, ZeroHash).
func TestCommitCoalescedBatchLongPostCommitRollbackRebuildsTimestampIndex(t *testing.T) {
	fx := newCoalescedRollbackFixture(t)
	bc, items := fx.buildLongBatch(t, longBatchLen, coalescedFaultNone)
	stray := makeMomentum(fx.base.Height+1, fx.base.TimestampUnix+1, types.Hash{0x6b}, types.ZeroHash)
	strayPatch, err := ensureMomentumFrontierPatch(stray, nil)
	if err != nil {
		t.Fatalf("ensureMomentumFrontierPatch: %v", err)
	}
	fx.mp.coalescedHook = func(p coalescedHookPoint) {
		if p != coalescedHookCommitted {
			return
		}
		// Move DelegationIndex off the batch base so its publish fails; the
		// TimestampIndex stage still publishes all heights (evicting the base
		// hash from its history) before the rollback.
		if err := fx.mp.DelegationIndex().ApplyPatch(stray.Height, strayPatch); err != nil {
			t.Errorf("break DelegationIndex invariant: %v", err)
		}
	}
	a := fx.commit(bc, items, coalescedFaultNone)
	fx.mp.coalescedHook = nil
	if a.err == nil || !errors.Is(a.err, ErrCanonicalStateUncertain) || !errors.Is(a.err, ErrIndexOutOfSync) {
		t.Fatalf("err = %v, want ErrCanonicalStateUncertain joined with ErrIndexOutOfSync", a.err)
	}
	fx.assertAtBase(t, "long-post-commit-rollback", items)
}

func TestTimestampIndexResyncToVerifiesIdentifier(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	const top = maxTimestampRecentHashes + 88
	moms := make([]*nom.Momentum, top+1)
	prev := types.ZeroHash
	for h := uint64(1); h <= top; h++ {
		m := makeMomentum(h, 1000+h*10, prev, types.ZeroHash)
		p, err := ensureMomentumFrontierPatch(m, nil)
		if err != nil {
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", h, err)
		}
		if err := vs.Add(h, m.Hash, p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
		moms[h] = m
		prev = m.Hash
	}
	view := vs.AcquireView()
	defer view.Release()

	indexTo := func(t *testing.T, h uint64) *TimestampIndex {
		t.Helper()
		idx := NewTimestampIndex()
		for i := uint64(1); i <= h; i++ {
			if err := idx.AppendWithHash(i, moms[i].TimestampUnix, moms[i].Hash); err != nil {
				t.Fatalf("AppendWithHash(%d): %v", i, err)
			}
		}
		return idx
	}
	check := func(t *testing.T, idx *TimestampIndex, want *nom.Momentum) {
		t.Helper()
		if got := idx.Identifier(); got != want.Identifier() {
			t.Fatalf("identifier = %+v, want %+v", got, want.Identifier())
		}
		if ts, ok := idx.TimestampAt(want.Height); !ok || ts != want.TimestampUnix {
			t.Fatalf("TimestampAt(%d) = (%d,%v), want %d", want.Height, ts, ok, want.TimestampUnix)
		}
		if _, ok := idx.TimestampAt(want.Height + 1); ok {
			t.Fatalf("TimestampAt(%d) present above the resynced frontier", want.Height+1)
		}
	}

	t.Run("truncate-within-history", func(t *testing.T) {
		idx := indexTo(t, top)
		if err := idx.ResyncTo(view, moms[top-5].Identifier()); err != nil {
			t.Fatalf("ResyncTo: %v", err)
		}
		check(t, idx, moms[top-5])
	})
	t.Run("hash-evicted-from-history", func(t *testing.T) {
		idx := indexTo(t, top)
		// TruncateTo alone loses the hash of a height older than the history.
		probe := indexTo(t, top)
		probe.TruncateTo(10)
		if got := probe.Identifier(); got.Hash != types.ZeroHash {
			t.Fatalf("precondition: TruncateTo(10) kept hash %s; history no longer bounded?", got.Hash)
		}
		if err := idx.ResyncTo(view, moms[10].Identifier()); err != nil {
			t.Fatalf("ResyncTo: %v", err)
		}
		check(t, idx, moms[10])
	})
	t.Run("behind", func(t *testing.T) {
		idx := indexTo(t, 300)
		if err := idx.ResyncTo(view, moms[450].Identifier()); err != nil {
			t.Fatalf("ResyncTo: %v", err)
		}
		check(t, idx, moms[450])
	})
	t.Run("diverged", func(t *testing.T) {
		idx := indexTo(t, 40)
		if err := idx.AppendWithHash(41, moms[41].TimestampUnix, types.Hash{0x99}); err != nil {
			t.Fatalf("AppendWithHash: %v", err)
		}
		if err := idx.ResyncTo(view, moms[41].Identifier()); err != nil {
			t.Fatalf("ResyncTo: %v", err)
		}
		check(t, idx, moms[41])
	})
	t.Run("unreachable-frontier", func(t *testing.T) {
		idx := indexTo(t, 40)
		err := idx.ResyncTo(view, types.HashHeight{Height: 20, Hash: types.Hash{0x42}})
		if !errors.Is(err, ErrIndexOutOfSync) {
			t.Fatalf("ResyncTo(wrong hash) = %v, want ErrIndexOutOfSync", err)
		}
	})
}

func TestTimestampStagePublishesOnlyOnPublish(t *testing.T) {
	idx := NewTimestampIndex()
	prev := types.ZeroHash
	moms := make([]*nom.Momentum, 0, 4)
	for h := uint64(1); h <= 4; h++ {
		m := makeMomentum(h, 100*h, prev, types.ZeroHash)
		moms = append(moms, m)
		prev = m.Hash
	}
	if err := idx.AppendWithHash(1, moms[0].TimestampUnix, moms[0].Hash); err != nil {
		t.Fatalf("AppendWithHash: %v", err)
	}
	base := moms[0].Identifier()

	if _, err := idx.BeginStage(types.HashHeight{Height: 1, Hash: types.Hash{0x01}}); !errors.Is(err, ErrIndexOutOfSync) {
		t.Fatalf("BeginStage(wrong hash) = %v, want ErrIndexOutOfSync", err)
	}
	st, err := idx.BeginStage(base)
	if err != nil {
		t.Fatalf("BeginStage: %v", err)
	}
	if err := st.Append(3, moms[2].TimestampUnix, moms[2].Hash); !errors.Is(err, ErrInvalidHeight) {
		t.Fatalf("Append(gap) = %v, want ErrInvalidHeight", err)
	}
	for _, m := range moms[1:] {
		if err := st.Append(m.Height, m.TimestampUnix, m.Hash); err != nil {
			t.Fatalf("Append(%d): %v", m.Height, err)
		}
	}
	if err := st.Append(5, moms[3].TimestampUnix-1, types.Hash{0x05}); !errors.Is(err, ErrTimestampNotMonotonic) {
		t.Fatalf("Append(regressing) = %v, want ErrTimestampNotMonotonic", err)
	}
	if got := idx.Identifier(); got != base {
		t.Fatalf("staged heights visible before Publish: identifier %+v, want %+v", got, base)
	}
	if err := st.Publish(); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if got := idx.Identifier(); got != moms[3].Identifier() {
		t.Fatalf("identifier after Publish = %+v, want %+v", got, moms[3].Identifier())
	}
	idx.TruncateTo(2)
	if got := idx.Identifier(); got != moms[1].Identifier() {
		t.Fatalf("published heights missing from hash history: TruncateTo(2) identifier %+v, want %+v", got, moms[1].Identifier())
	}

	st2, err := idx.BeginStage(moms[1].Identifier())
	if err != nil {
		t.Fatalf("BeginStage: %v", err)
	}
	if err := st2.Append(3, moms[2].TimestampUnix, moms[2].Hash); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := idx.AppendWithHash(3, moms[2].TimestampUnix, types.Hash{0x33}); err != nil {
		t.Fatalf("AppendWithHash: %v", err)
	}
	if err := st2.Publish(); !errors.Is(err, ErrIndexOutOfSync) {
		t.Fatalf("Publish after the index moved = %v, want ErrIndexOutOfSync", err)
	}
	if got := idx.Identifier(); got.Hash != (types.Hash{0x33}) {
		t.Fatalf("failed Publish changed the index: %+v", got)
	}
}
