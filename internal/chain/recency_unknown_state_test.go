package chain

import (
	"errors"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// lup142Fixture is a committed chain where DynamicPlasmaSpork lands at h=2
// (EnforcementHeight 5) and EmbeddedRefundSpork lands at h=20 with a
// retroactive EnforcementHeight of 15, so at frontier P=25 every M in [15, 19]
// is stale by Rule 5b (the record had not landed at M) although
// M.Height >= MinAcknowledgedHeight.
type lup142Fixture struct {
	vs         *storage.VersionedStore
	cc         *cache.ChainCache
	mp         *MomentumPool
	view       *storage.FrontierView
	moms       []*nom.Momentum
	frontierHH types.HashHeight
	alice, bob types.Address
}

const lup142FrontierH = 25

func newLUP142Fixture(t *testing.T) *lup142Fixture {
	t.Helper()
	nomEng := storage.NewMemEngine()
	t.Cleanup(func() { _ = nomEng.Close() })
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	t.Cleanup(func() { _ = vs.Close() })

	cacheEng := storage.NewMemEngine()
	t.Cleanup(func() { _ = cacheEng.Close() })
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	t.Cleanup(func() { _ = cc.Close() })

	mp, err := NewMomentumPool(MomentumPoolConfig{NomStore: vs, ChainCache: cc})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	t.Cleanup(func() { _ = mp.Close() })

	var moms []*nom.Momentum
	var prevHash types.Hash
	for h := uint64(1); h <= lup142FrontierH; h++ {
		p := storage.NewPatch()
		switch h {
		case 2:
			raw, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 5}.EncodeABI()
			k := NomSporkKey(types.DynamicPlasmaSpork)
			p.Put(k[:], raw)
		case 20:
			raw, _ := SporkRecord{ID: types.EmbeddedRefundSpork, Name: "refund", Activated: true, EnforcementHeight: 15}.EncodeABI()
			k := NomSporkKey(types.EmbeddedRefundSpork)
			p.Put(k[:], raw)
		}
		m := makeMomentum(h, 1000+h*10, prevHash, p.PatchHash())
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			t.Fatalf("AddMomentumTransaction(%d): %v", h, err)
		}
		moms = append(moms, m)
		prevHash = m.Hash
	}

	view := vs.AcquireView()
	t.Cleanup(view.Release)
	return &lup142Fixture{
		vs:         vs,
		cc:         cc,
		mp:         mp,
		view:       view,
		moms:       moms,
		frontierHH: moms[lup142FrontierH-1].Identifier(),
		alice:      testUserAddr(0x31),
		bob:        testUserAddr(0x32),
	}
}

// userBlock is a user send at account height h acknowledging momentum mh.
func (f *lup142Fixture) userBlock(h, mh uint64, prev types.Hash) *nom.AccountBlock {
	return makePricedSendBlock(f.alice, f.bob, h, prev, f.moms[mh-1].Identifier(), 21_000, 0, 21_000, 21_000, h*100+mh)
}

func (f *lup142Fixture) requirement(t *testing.T, ms *MomentumStore) *AcknowledgementRequirement {
	t.Helper()
	req, err := NewAcknowledgementRequirement(ms)
	if err != nil {
		t.Fatalf("NewAcknowledgementRequirement: %v", err)
	}
	if !req.Active() || req.Frontier() != f.frontierHH || req.MinAcknowledgedHeight() != 15 {
		t.Fatalf("req = (active=%v, frontier=%v, minAck=%d), want (true, %v, 15)",
			req.Active(), req.Frontier(), req.MinAcknowledgedHeight(), f.frontierHH)
	}
	return req
}

// isolatedOverlayStore copies the frontier state into a FlatOverlay with no
// backing reader: a synthetic single-snapshot store (Path 5).
func (f *lup142Fixture) isolatedOverlayStore(t *testing.T) *MomentumStore {
	t.Helper()
	isolated := storage.NewFlatOverlay(nil, nil, nil)
	it, err := f.view.NewIter(nil, nil)
	if err != nil {
		t.Fatalf("view.NewIter: %v", err)
	}
	for ok := it.First(); ok; ok = it.Next() {
		isolated.Put(append([]byte(nil), it.Key()...), append([]byte(nil), it.Value()...))
	}
	if err := it.Error(); err != nil {
		t.Fatalf("iterate frontier view: %v", err)
	}
	if err := it.Close(); err != nil {
		t.Fatalf("close iterator: %v", err)
	}
	return NewMomentumStoreOverlay(isolated, nil, nil)
}

// lup142HiddenPinnedView exposes a FrontierView only as a plain KVReader, so
// resolvePinnedView finds no pinned view and Path 4 (pinned rollback) cannot
// answer: a verdict from a store over it must come from an earlier path.
type lup142HiddenPinnedView struct{ storage.KVReader }

// TestLUP142_RecencyFailsClosedOnUnknownHistoricalSporkState covers issue #78
// (LUP-142): when a MomentumStore has no source for the acknowledged
// momentum's own spork state, AcknowledgementRequirement.Check must refuse the
// block with the local ErrHistoricalSporkStateUnavailable instead of passing it.
// That the verifiers surface it as an internal error and never as a validation
// verdict is covered in internal/vm/verifier (chain may not import vmerr).
func TestLUP142_RecencyFailsClosedOnUnknownHistoricalSporkState(t *testing.T) {
	f := newLUP142Fixture(t)
	view, mp, cc := f.view, f.mp, f.cc
	userBlock := func(mh uint64) *nom.AccountBlock { return f.userBlock(1, mh, types.ZeroHash) }

	// Stores that can resolve M's spork state keep their verdicts: nil or
	// ErrABMAStale, never ErrHistoricalSporkStateUnavailable.
	resolved := []struct {
		mh   uint64
		want error
	}{
		{1, ErrABMAStale},  // Rule 5b: nothing is enforced at M <= 1
		{10, ErrABMAStale}, // Rule 5: 10 < MinAcknowledgedHeight 15
		{15, ErrABMAStale}, // Rule 5b: refund record lands at 20 > 15
		{19, ErrABMAStale},
		{20, nil},
		{24, nil},
		{25, nil}, // Rule 3: the frontier itself
	}
	checkResolved := func(t *testing.T, req *AcknowledgementRequirement) {
		t.Helper()
		for _, c := range resolved {
			err := req.Check(userBlock(c.mh))
			if c.want == nil && err != nil {
				t.Fatalf("M=%d err = %v, want nil", c.mh, err)
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("M=%d err = %v, want %v", c.mh, err, c.want)
			}
		}
	}
	resolvers := []struct {
		name  string
		build func() *MomentumStore
	}{
		// Path 1: SporkIndex landing heights.
		{"SporkIndex", func() *MomentumStore {
			return NewMomentumStoreReader(view, nil, mp.SporkIndex(), mp.TimestampIndex())
		}},
		// Path 3b: a ChainCache-backed store wired like the pool's own stores
		// (and phase2's cacheOnlyMS): rollbackSeq makes the shared ChainCache
		// safe to consult although the reader is a pinned FrontierView.
		{"ChainCache", func() *MomentumStore {
			ms := NewMomentumStoreReader(view, nil, nil, mp.TimestampIndex())
			ms.SetChainCache(cc)
			ms.SetRollbackSeq(&mp.rollbackSeq)
			return ms
		}},
		// Path 4, pinned-rollback coverage: the store carries a ChainCache but
		// no rollbackSeq and reads a pinned FrontierView, so Path 3 must not
		// consult the shared cache (canUseChainCache is false) and M's state
		// is rebuilt from the pinned view's rollback patches.
		{"PinnedRollback", func() *MomentumStore {
			ms := NewMomentumStoreReader(view, nil, nil, mp.TimestampIndex())
			ms.SetChainCache(cc)
			return ms
		}},
		// Path 2: attached historical store loader.
		{"StoreLoader", func() *MomentumStore {
			ms := NewMomentumStoreReader(view, nil, nil, mp.TimestampIndex())
			ms.SetStoreLoader(mp.GetMomentumStoreAt)
			return ms
		}},
	}
	for _, r := range resolvers {
		t.Run("resolved/"+r.name, func(t *testing.T) {
			checkResolved(t, f.requirement(t, r.build()))
		})
	}

	// The "resolved/ChainCache" store above still has Path 4 as a fallback,
	// so its verdicts alone do not prove the cache answered. Hide the pinned
	// view: now only the ChainCache (Path 3b) can resolve M's state, and
	// detaching it must fall through to the Path 6 fail-closed error.
	t.Run("resolved/ChainCache-without-pinned-fallback", func(t *testing.T) {
		ms := NewMomentumStoreReader(lup142HiddenPinnedView{view}, nil, nil, mp.TimestampIndex())
		ms.SetChainCache(cc)
		ms.SetRollbackSeq(&mp.rollbackSeq)
		if ms.resolvePinnedView() != nil {
			t.Fatalf("hidden reader still exposes a pinned FrontierView")
		}
		checkResolved(t, f.requirement(t, ms))

		ms.SetChainCache(nil)
		req := f.requirement(t, ms)
		for mh := uint64(15); mh < lup142FrontierH; mh++ {
			if err := req.Check(userBlock(mh)); !errors.Is(err, ErrHistoricalSporkStateUnavailable) {
				t.Fatalf("without ChainCache M=%d err = %v, want ErrHistoricalSporkStateUnavailable", mh, err)
			}
		}
	})

	// Overlay-only stores carry no SporkIndex, storeLoader, ChainCache, or
	// canonical store, so M's own spork state is unknown (Path 5).
	unknownStores := []struct {
		name string
		ms   *MomentumStore
	}{
		// A synthetic single-snapshot copy of the frontier state.
		{"isolated-overlay", f.isolatedOverlayStore(t)},
		// A staging overlay over the frontier view with no historical
		// sources (the shape of MomentumVM's per-momentum staging store).
		{"overlay-over-view", NewMomentumStoreOverlay(storage.NewFlatOverlay(view, nil, nil), nil, nil)},
	}
	for _, u := range unknownStores {
		t.Run("unknown/"+u.name, func(t *testing.T) {
			req := f.requirement(t, u.ms)

			allActive, known, err := u.ms.areAllSporksActiveAtHistoricalHeight(f.frontierHH, f.moms[16].Identifier(), req.enforcedIDs)
			if err != nil || known || allActive {
				t.Fatalf("areAllSporksActiveAtHistoricalHeight(M=17) = (allActive=%v, known=%v, err=%v), want (false, false, nil)",
					allActive, known, err)
			}

			// The snapshot's own records call the refund spork enforced at
			// M=17 although its record only landed at 20: evaluating overlay
			// records (the sibling helpers' fallback) would pass the stale
			// acknowledgement, so Check must not use it.
			if active, err := u.ms.isSporkActiveFromStoreErr(17, types.EmbeddedRefundSpork); err != nil || !active {
				t.Fatalf("overlay record view of refund spork at 17 = (%v, %v), want (true, nil)", active, err)
			}

			// Verdicts that need no history are unchanged.
			if err := req.Check(userBlock(1)); !errors.Is(err, ErrABMAStale) {
				t.Fatalf("M=1 err = %v, want ErrABMAStale", err)
			}
			if err := req.Check(userBlock(10)); !errors.Is(err, ErrABMAStale) {
				t.Fatalf("M=10 err = %v, want ErrABMAStale", err)
			}
			if err := req.Check(userBlock(lup142FrontierH)); err != nil {
				t.Fatalf("frontier M err = %v, want nil", err)
			}
			nonCanon := makePricedSendBlock(f.alice, f.bob, 1, types.ZeroHash,
				types.HashHeight{Hash: testHash(0xEE), Height: 17}, 21_000, 0, 21_000, 21_000, 99)
			if err := req.Check(nonCanon); !errors.Is(err, ErrABMAMissing) {
				t.Fatalf("non-canonical M err = %v, want ErrABMAMissing", err)
			}
			embedded := makeReceiveBlock(types.PlasmaContract, 1, types.ZeroHash, f.moms[16].Identifier(), testHash(0x41))
			if err := req.Check(embedded); err != nil {
				t.Fatalf("embedded M=17 err = %v, want nil", err)
			}

			// Everything that needs M's spork state fails closed with the
			// local error: stale (15..19) and valid (20..24) alike.
			for mh := uint64(15); mh < lup142FrontierH; mh++ {
				err := req.Check(userBlock(mh))
				if !errors.Is(err, ErrHistoricalSporkStateUnavailable) {
					t.Fatalf("M=%d err = %v, want ErrHistoricalSporkStateUnavailable", mh, err)
				}
				if errors.Is(err, ErrABMAStale) || errors.Is(err, ErrABMAMissing) {
					t.Fatalf("M=%d err = %v is a recency verdict, want a local error", mh, err)
				}
			}
		})
	}
}

// TestLUP142_PruneKeepsBlocksWithUnreadableHistory covers the Codex review
// finding on issue #78: FilterUncommittedChain used to evict a pending block
// (and its descendants) on any Check error, including this node's own
// inability to read historical spork state. Upstream go-zenon keeps blocks
// whose acknowledgement cannot be checked (accountPool.evictFailingAcknowledgements)
// and evicts only from the lowest definite rejection. Check itself still fails
// closed, so a kept block is never admitted or confirmed while its state is
// unreadable.
func TestLUP142_PruneKeepsBlocksWithUnreadableHistory(t *testing.T) {
	f := newLUP142Fixture(t)
	unknown := f.requirement(t, f.isolatedOverlayStore(t))
	readable := f.requirement(t, NewMomentumStoreReader(f.view, nil, f.mp.SporkIndex(), f.mp.TimestampIndex()))

	// chain builds a linked account chain for alice, one block per entry of
	// acks (the acknowledged momentum heights, account heights 1..n).
	chain := func(acks ...uint64) []*nom.AccountBlock {
		out := make([]*nom.AccountBlock, len(acks))
		prev := types.ZeroHash
		for i, mh := range acks {
			out[i] = f.userBlock(uint64(i+1), mh, prev)
			prev = out[i].Hash
		}
		return out
	}
	heights := func(blocks []*nom.AccountBlock) []uint64 {
		out := make([]uint64, len(blocks))
		for i, b := range blocks {
			if b == nil {
				out[i] = 0
				continue
			}
			out[i] = b.Height
		}
		return out
	}
	equalHeights := func(a []*nom.AccountBlock, want []uint64) bool {
		got := heights(a)
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}

	cases := []struct {
		name        string
		req         *AcknowledgementRequirement
		blocks      []*nom.AccountBlock
		wantKept    []uint64
		wantEvicted []uint64
	}{
		{
			// 17 and 22 need history this store cannot read; 25 is the
			// frontier. Nothing is a definite rejection, so all stay.
			name:     "unknown-only-is-kept",
			req:      unknown,
			blocks:   chain(17, 22, lup142FrontierH),
			wantKept: []uint64{1, 2, 3},
		},
		{
			// Height 3 is definitely stale by Rule 5 (M=10 < 15) whatever the
			// history says: the scan continues past the unknown blocks and
			// evicts from 3 upward, as upstream's cutoff does.
			name:        "definite-rejection-above-unknown-still-evicts",
			req:         unknown,
			blocks:      chain(20, lup142FrontierH, 10, lup142FrontierH),
			wantKept:    []uint64{1, 2},
			wantEvicted: []uint64{3, 4},
		},
		{
			// Rule 4 (non-canonical M) is also a definite rejection.
			name: "non-canonical-above-unknown-still-evicts",
			req:  unknown,
			blocks: func() []*nom.AccountBlock {
				b := chain(20, 21)
				nc := makePricedSendBlock(f.alice, f.bob, 3, b[1].Hash,
					types.HashHeight{Hash: testHash(0xEE), Height: 22}, 21_000, 0, 21_000, 21_000, 77)
				return append(b, nc)
			}(),
			wantKept:    []uint64{1, 2},
			wantEvicted: []uint64{3},
		},
		{
			// With readable history the same acknowledgements are judged:
			// M=17 is stale by Rule 5b, so it and its descendants go.
			name:        "readable-history-evicts-stale",
			req:         readable,
			blocks:      chain(17, 22, lup142FrontierH),
			wantEvicted: []uint64{1, 2, 3},
		},
		{
			name:        "readable-history-keeps-valid-prefix",
			req:         readable,
			blocks:      chain(20, 17, lup142FrontierH),
			wantKept:    []uint64{1},
			wantEvicted: []uint64{2, 3},
		},
		{
			// A nil entry sorts as height 0 and is still evicted with every
			// block above it, even when those are only unknown (unchanged).
			name: "nil-block-still-evicts",
			req:  unknown,
			blocks: func() []*nom.AccountBlock {
				b := chain(20)
				return append(b, nil)
			}(),
			wantEvicted: []uint64{0, 1},
		},
	}
	for _, c := range cases {
		t.Run("filter/"+c.name, func(t *testing.T) {
			kept, evicted := c.req.FilterUncommittedChain(c.blocks)
			if !equalHeights(kept, c.wantKept) || !equalHeights(evicted, c.wantEvicted) {
				t.Fatalf("FilterUncommittedChain = (kept %v, evicted %v), want (kept %v, evicted %v)",
					heights(kept), heights(evicted), c.wantKept, c.wantEvicted)
			}
		})
	}

	// The same retention holds through AccountPool.PruneStaleUncommitted,
	// and the kept blocks are still judged once history is readable.
	t.Run("pool", func(t *testing.T) {
		ap := NewAccountPool(f.vs)
		blocks := chain(17, 22, lup142FrontierH)
		for _, b := range blocks {
			if err := ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: b}); err != nil {
				t.Fatalf("force-add alice %d: %v", b.Height, err)
			}
		}
		if n := ap.PruneStaleUncommitted(unknown); n != 0 {
			t.Fatalf("PruneStaleUncommitted(unknown history) evicted %d, want 0", n)
		}
		if got := ap.GetUncommittedAccountBlocksByAddress(f.alice); len(got) != len(blocks) {
			t.Fatalf("alice keeps %d blocks after unknown-history prune, want %d", len(got), len(blocks))
		}
		for _, b := range blocks[:2] {
			if err := unknown.Check(b); !errors.Is(err, ErrHistoricalSporkStateUnavailable) {
				t.Fatalf("kept block %d Check = %v, want ErrHistoricalSporkStateUnavailable (still fails closed)", b.Height, err)
			}
		}
		if n := ap.PruneStaleUncommitted(readable); n != len(blocks) {
			t.Fatalf("PruneStaleUncommitted(readable history) evicted %d, want %d", n, len(blocks))
		}
		if ap.HasUncommittedBlocks(f.alice) {
			t.Fatalf("alice still has uncommitted blocks after the readable-history prune")
		}
	})
}
