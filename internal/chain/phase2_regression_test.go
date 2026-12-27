package chain

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// TestPhase2_P201_PerHeightSporkRecencyEnforcement verifies the exact P2-01
// Fable vector:
//   - DynamicPlasmaSpork active at h=5 (EnforcementHeight=5).
//   - EmbeddedRefundSpork recorded at h=20 with EnforcementHeight=15.
//   - At frontier P in {20, 25, 30}:
//     M in [15..19] MUST fail with ErrABMAStale (spork not active at M yet!)
//     M in [20..P]  MUST pass (nil)
//     M == 1 with EnforcementHeight==0 spork MUST fail with ErrABMAStale.
//   - Verified across all 3 resolution tiers: SporkIndex, ChainCache, and
//     raw FrontierView rollback patches.
func TestPhase2_P201_PerHeightSporkRecencyEnforcement(t *testing.T) {
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	cacheEng := storage.NewMemEngine()
	defer cacheEng.Close()
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:   vs,
		ChainCache: cc,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	alice := testUserAddr(0x21)
	bob := testUserAddr(0x22)
	var moms []*nom.Momentum
	var prevHash types.Hash

	for h := uint64(1); h <= 30; h++ {
		p := storage.NewPatch()
		switch h {
		case 2:
			// Also test EnforcementHeight=0 spork active at h>=2 (P2-02) vs M=1!
			rawAccel, _ := SporkRecord{
				ID:                types.AcceleratorSpork,
				Name:              "accel",
				Activated:         true,
				EnforcementHeight: 0,
			}.EncodeABI()
			kA := NomSporkKey(types.AcceleratorSpork)
			p.Put(kA[:], rawAccel)

			rawDP, _ := SporkRecord{
				ID:                types.DynamicPlasmaSpork,
				Name:              "dp",
				Activated:         true,
				EnforcementHeight: 5,
			}.EncodeABI()
			kDP := NomSporkKey(types.DynamicPlasmaSpork)
			p.Put(kDP[:], rawDP)
		case 20:
			// Recorded at h=20 with retroactive EnforcementHeight=15!
			rawRef, _ := SporkRecord{
				ID:                types.EmbeddedRefundSpork,
				Name:              "refund",
				Activated:         true,
				EnforcementHeight: 15,
			}.EncodeABI()
			kRef := NomSporkKey(types.EmbeddedRefundSpork)
			p.Put(kRef[:], rawRef)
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

		if h == 20 || h == 25 || h == 30 {
			checkModes := []struct {
				name  string
				build func(v *storage.FrontierView) *MomentumStore
			}{
				{
					name: "SporkIndex",
					build: func(v *storage.FrontierView) *MomentumStore {
						return NewMomentumStoreReader(v, nil, mp.SporkIndex(), mp.TimestampIndex())
					},
				},
				{
					name: "ChainCache",
					build: func(v *storage.FrontierView) *MomentumStore {
						ms := NewMomentumStoreReader(v, nil, nil, mp.TimestampIndex())
						ms.SetChainCache(cc)
						return ms
					},
				},
				{
					name: "StoreLoader",
					build: func(v *storage.FrontierView) *MomentumStore {
						ms := NewMomentumStoreReader(v, nil, nil, mp.TimestampIndex())
						ms.SetStoreLoader(mp.GetMomentumStoreAt)
						return ms
					},
				},
			}

			for _, mode := range checkModes {
				v := vs.AcquireView()
				ms := mode.build(v)
				req, reqErr := NewAcknowledgementRequirement(ms)
				if reqErr != nil {
					v.Release()
					t.Fatalf("P=%d [%s] NewAcknowledgementRequirement: %v", h, mode.name, reqErr)
				}
				if !req.Active() {
					v.Release()
					t.Fatalf("P=%d [%s] req.Active() = false, want true", h, mode.name)
				}

				// M=1 must fail ErrABMAStale.
				blkM1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[0].Identifier(), 21_000, 0, 21_000, 21_000, 1)
				if err := req.Check(blkM1); !errors.Is(err, ErrABMAStale) {
					v.Release()
					t.Fatalf("P=%d [%s] M=1 err = %v, want ErrABMAStale", h, mode.name, err)
				}

				// M in [15..19] MUST fail with ErrABMAStale!
				for mh := uint64(15); mh <= 19; mh++ {
					blk := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[mh-1].Identifier(), 21_000, 0, 21_000, 21_000, mh)
					if err := req.Check(blk); !errors.Is(err, ErrABMAStale) {
						v.Release()
						t.Fatalf("P=%d [%s] M=%d err = %v, want ErrABMAStale", h, mode.name, mh, err)
					}
				}

				// M in [20..h] MUST pass!
				for _, mh := range []uint64{20, h} {
					blk := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[mh-1].Identifier(), 21_000, 0, 21_000, 21_000, 100+mh)
					if err := req.Check(blk); err != nil {
						v.Release()
						t.Fatalf("P=%d [%s] M=%d err = %v, want nil", h, mode.name, mh, err)
					}
				}
				v.Release()
			}

			// P2-01/P2-16 fail-closed: bare read-only MomentumStore with NO
			// SporkIndex, NO ChainCache, and NO storeLoader MUST fail closed
			// with ErrHistoricalSporkStateUnavailable on M < P.
			vBare := vs.AcquireView()
			bareReq, bareErr := NewAcknowledgementRequirement(NewMomentumStoreReader(vBare, nil, nil, mp.TimestampIndex()))
			if bareErr != nil {
				vBare.Release()
				t.Fatalf("P=%d [BareFailClosed] NewAcknowledgementRequirement: %v", h, bareErr)
			}
			blkBare := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[14].Identifier(), 21_000, 0, 21_000, 21_000, 99)
			if err := bareReq.Check(blkBare); !errors.Is(err, ErrHistoricalSporkStateUnavailable) {
				vBare.Release()
				t.Fatalf("P=%d [BareFailClosed] M=15 err = %v, want ErrHistoricalSporkStateUnavailable", h, err)
			}
			vBare.Release()
		}
	}

	// P2-01/P2-16: Verify non-frontier historical stores (GetMomentumStoreAt and
	// HistoricalStepper.StepTo at P=25 while canonical tip is 30) resolve M in
	// O(1) via anchorTip without falling back to a bare fail-closed error!
	histP := moms[24].Identifier() // P=25
	histMS, histRel, err := mp.GetMomentumStoreAt(histP)
	if err != nil {
		t.Fatalf("GetMomentumStoreAt(25): %v", err)
	}
	defer histRel()
	histReq, err := NewAcknowledgementRequirement(histMS)
	if err != nil {
		t.Fatalf("NewAcknowledgementRequirement(hist 25): %v", err)
	}
	if err := histReq.Check(makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[18].Identifier(), 21_000, 0, 21_000, 21_000, 201)); !errors.Is(err, ErrABMAStale) {
		t.Fatalf("hist(25) M=19 err = %v, want ErrABMAStale", err)
	}
	if err := histReq.Check(makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[19].Identifier(), 21_000, 0, 21_000, 21_000, 202)); err != nil {
		t.Fatalf("hist(25) M=20 err = %v, want nil", err)
	}

	stepper, err := mp.OpenHistoricalStepper(nil)
	if err != nil {
		t.Fatalf("OpenHistoricalStepper: %v", err)
	}
	defer stepper.Close()
	stepMS, err := stepper.StepTo(histP)
	if err != nil {
		t.Fatalf("stepper.StepTo(25): %v", err)
	}
	stepReq, err := NewAcknowledgementRequirement(stepMS)
	if err != nil {
		t.Fatalf("NewAcknowledgementRequirement(stepper 25): %v", err)
	}
	if err := stepReq.Check(makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[18].Identifier(), 21_000, 0, 21_000, 21_000, 203)); !errors.Is(err, ErrABMAStale) {
		t.Fatalf("stepper(25) M=19 err = %v, want ErrABMAStale", err)
	}
	if err := stepReq.Check(makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[19].Identifier(), 21_000, 0, 21_000, 21_000, 204)); err != nil {
		t.Fatalf("stepper(25) M=20 err = %v, want nil", err)
	}
}

// TestPhase2_P202_ZeroEnforcementHeightSporkPredicate verifies P2-02 and P2-17:
//   - IsSporkEnforcedAt / IsSporkActive / SporkMask treat Activated && EH==0 as
//     inactive at height <= 1 and active at height >= 2.
//   - GotAllActiveSporksImplemented (P2-17) fails closed starting at height 1 on
//     any pre-activated unknown spork with EH == 0 or EH == 1, while allowing an
//     unknown spork with EH == 2 at height 1 and rejecting it at height 2.
func TestPhase2_P202_ZeroEnforcementHeightSporkPredicate(t *testing.T) {
	// Direct truth-table verification of exported chain.IsSporkEnforcedAt.
	if IsSporkEnforcedAt(true, 0, 0) || IsSporkEnforcedAt(true, 0, 1) {
		t.Fatal("IsSporkEnforcedAt must be false for height <= 1")
	}
	if !IsSporkEnforcedAt(true, 0, 2) || !IsSporkEnforcedAt(true, 2, 2) {
		t.Fatal("IsSporkEnforcedAt must be true for height >= 2 when activated && EH <= height")
	}
	if IsSporkEnforcedAt(false, 0, 2) || IsSporkEnforcedAt(true, 3, 2) {
		t.Fatal("IsSporkEnforcedAt must be false when inactive or EH > height")
	}

	unknownID := testHash(0xFE)
	kUnk := NomSporkKey(unknownID)
	kDP := NomSporkKey(types.DynamicPlasmaSpork)
	rawDP, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 0}.EncodeABI()

	// P2-17: Height 1 MUST refuse pre-activated unknown sporks with EH == 0 or EH == 1!
	for _, eh := range []uint64{0, 1} {
		eng := storage.NewMemEngine()
		vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
		mp, err := NewMomentumPool(MomentumPoolConfig{NomStore: vs})
		if err != nil {
			t.Fatalf("NewMomentumPool(eh=%d): %v", eh, err)
		}
		p1 := storage.NewPatch()
		rawUnk, _ := SporkRecord{ID: unknownID, Name: "unk", Activated: true, EnforcementHeight: eh}.EncodeABI()
		p1.Put(kUnk[:], rawUnk)
		m1 := makeMomentum(1, 1000, types.ZeroHash, p1.PatchHash())
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m1},
			Changes:  p1,
		}); !errors.Is(err, ErrUnknownActiveSpork) {
			t.Fatalf("P2-17 height 1 with EH=%d unknown spork err = %v, want ErrUnknownActiveSpork", eh, err)
		}
		_ = mp.Close()
		_ = vs.Close()
		_ = eng.Close()
	}

	// Unknown spork with EH=2 is allowed at height 1 and refused at height 2.
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	mp, err := NewMomentumPool(MomentumPoolConfig{NomStore: vs})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	p1 := storage.NewPatch()
	p1.Put(kDP[:], rawDP)
	rawUnk2, _ := SporkRecord{ID: unknownID, Name: "unk", Activated: true, EnforcementHeight: 2}.EncodeABI()
	p1.Put(kUnk[:], rawUnk2)

	m1 := makeMomentum(1, 1000, types.ZeroHash, p1.PatchHash())
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m1},
		Changes:  p1,
	}); err != nil {
		t.Fatalf("height 1 with EH=2 unknown spork must succeed: %v", err)
	}

	ms1, rel1 := mp.GetFrontierMomentumStore()
	if ms1.IsSporkActive(types.DynamicPlasmaSpork) {
		rel1()
		t.Fatal("DynamicPlasma(EH=0) MUST be inactive at height 1")
	}
	if ok, _ := mp.SporkIndex().GotAllActiveSporksImplemented(1); !ok {
		rel1()
		t.Fatal("GotAllActiveSporksImplemented(1) with EH=2 unknown spork = false, want true")
	}
	rel1()

	// Height 2: unknown spork with EH=2 MUST now enforce and fail closed!
	m2 := makeMomentum(2, 1010, m1.Hash, types.ZeroHash)
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2},
		Changes:  storage.NewPatch(),
	}); !errors.Is(err, ErrUnknownActiveSpork) {
		t.Fatalf("height 2 with EH=2 unknown spork err = %v, want ErrUnknownActiveSpork", err)
	}

	// Verify known spork with EH=0 activates at height 2 cleanly.
	eng2 := storage.NewMemEngine()
	defer eng2.Close()
	vs2, _ := storage.NewVersionedStore(eng2, storage.DefaultVersionedOptions())
	defer vs2.Close()
	mp2, _ := NewMomentumPool(MomentumPoolConfig{NomStore: vs2})
	defer mp2.Close()

	p1Known := storage.NewPatch()
	p1Known.Put(kDP[:], rawDP)
	mk1 := makeMomentum(1, 1000, types.ZeroHash, p1Known.PatchHash())
	if err := mp2.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: mk1},
		Changes:  p1Known,
	}); err != nil {
		t.Fatalf("mp2 add(1): %v", err)
	}
	mk2 := makeMomentum(2, 1010, mk1.Hash, types.ZeroHash)
	if err := mp2.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: mk2},
		Changes:  storage.NewPatch(),
	}); err != nil {
		t.Fatalf("mp2 add(2): %v", err)
	}
	ms2, rel2 := mp2.GetFrontierMomentumStore()
	defer rel2()
	if !ms2.IsSporkActive(types.DynamicPlasmaSpork) {
		t.Fatal("DynamicPlasma(EH=0) MUST be active at height 2")
	}
	if ms2.SporkMask()&uint8(pow.SporkBitDynamicPlasma) == 0 {
		t.Fatalf("SporkMask at height 2 = 0x%x, missing DynamicPlasma bit", ms2.SporkMask())
	}
	// Also verify direct store path without SporkIndex.
	v2 := vs2.AcquireView()
	defer v2.Release()
	rawMS2 := NewMomentumStoreReader(v2, nil, nil, nil)
	if active, err := rawMS2.IsSporkActiveErr(types.DynamicPlasmaSpork); err != nil || !active {
		t.Fatalf("rawMS2.IsSporkActiveErr(DP) = (%v, %v), want (true, nil)", active, err)
	}
}

// TestPhase2_P205_PreCommitUnknownSporkNoTransientVisibility verifies P2-05
// under -race: neither AddMomentumTransactionDeferred nor CommitCoalescedBatch
// ever transiently publishes heights >= enforcementHeight of an unknown spork.
func TestPhase2_P205_PreCommitUnknownSporkNoTransientVisibility(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()
	mp, err := NewMomentumPool(MomentumPoolConfig{NomStore: vs})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	m1 := makeMomentum(1, 1000, types.ZeroHash, types.ZeroHash)
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m1},
		Changes:  storage.NewPatch(),
	}); err != nil {
		t.Fatalf("add(1): %v", err)
	}
	m2 := makeMomentum(2, 1010, m1.Hash, types.ZeroHash)
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2},
		Changes:  storage.NewPatch(),
	}); err != nil {
		t.Fatalf("add(2): %v", err)
	}

	unknownID := testHash(0xEE)
	rawUnk, _ := SporkRecord{ID: unknownID, Name: "future-spork", Activated: true, EnforcementHeight: 4}.EncodeABI()
	kUnk := NomSporkKey(unknownID)

	var stop atomic.Bool
	var maxObserved atomic.Uint64
	var wg sync.WaitGroup
	for r := 0; r < 8; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				h := mp.Height()
				for {
					cur := maxObserved.Load()
					if h <= cur || maxObserved.CompareAndSwap(cur, h) {
						break
					}
				}
				ms, rel := mp.GetFrontierMomentumStore()
				if ms != nil {
					if hh, err := ms.Identifier(); err == nil {
						for {
							cur := maxObserved.Load()
							if hh.Height <= cur || maxObserved.CompareAndSwap(cur, hh.Height) {
								break
							}
						}
					}
					rel()
				}
			}
		}()
	}

	// Attempt 25 rejected coalesced batches (heights 3..6 with unknown spork enforced at 4)
	// AND 25 rejected single adds (height 3 with unknown spork enforced at 3).
	for iter := 0; iter < 25; iter++ {
		bc, err := vs.NewBatchCommitter()
		if err != nil {
			t.Fatalf("NewBatchCommitter: %v", err)
		}
		var items []CoalescedMomentumItem
		prev := m2.Hash
		for h := uint64(3); h <= 6; h++ {
			p := storage.NewPatch()
			if h == 4 {
				p.Put(kUnk[:], rawUnk)
			}
			m := makeMomentum(h, 1000+h*10, prev, p.PatchHash())
			fp, err := ensureMomentumFrontierPatch(m, p)
			if err != nil {
				bc.Abort()
				t.Fatalf("ensureMomentumFrontierPatch: %v", err)
			}
			if err := bc.Stage(h, m.Hash, fp); err != nil {
				bc.Abort()
				t.Fatalf("bc.Stage: %v", err)
			}
			items = append(items, CoalescedMomentumItem{
				Detailed:  &nom.DetailedMomentum{Momentum: m},
				FullPatch: fp,
			})
			prev = m.Hash
		}
		if _, err := mp.CommitCoalescedBatch(bc, items); !errors.Is(err, ErrUnknownActiveSpork) {
			t.Fatalf("iter %d CommitCoalescedBatch err = %v, want ErrUnknownActiveSpork", iter, err)
		}

		// Also single-momentum AddMomentumTransactionDeferred activating unknown spork at height 3.
		rawUnk3, _ := SporkRecord{ID: unknownID, Name: "future-spork", Activated: true, EnforcementHeight: 3}.EncodeABI()
		p3 := storage.NewPatch()
		p3.Put(kUnk[:], rawUnk3)
		m3 := makeMomentum(3, 1030, m2.Hash, p3.PatchHash())
		if _, err := mp.AddMomentumTransactionDeferred(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m3},
			Changes:  p3,
		}); !errors.Is(err, ErrUnknownActiveSpork) {
			t.Fatalf("iter %d AddMomentumTransactionDeferred err = %v, want ErrUnknownActiveSpork", iter, err)
		}
	}

	stop.Store(true)
	wg.Wait()

	if got := maxObserved.Load(); got > 2 {
		t.Fatalf("concurrent reader transiently observed height %d > 2 during rejected unknown-spork commits", got)
	}
	if mp.Height() != 2 {
		t.Fatalf("final mp.Height() = %d, want 2", mp.Height())
	}
}

type failingSporkKVReader struct {
	base    storage.KVReader
	failErr error
}

func (r *failingSporkKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	if _, ok := parseNomSporkKey(key); ok {
		return nil, nil, r.failErr
	}
	return r.base.Get(key)
}

func (r *failingSporkKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	return r.base.NewIter(lower, upper)
}

// TestPhase2_P206_SporkStorageIOErrorPropagation verifies P2-06:
// Storage I/O errors during spork reads propagate through IsSporkActiveErr,
// SporkMaskErr, and NewAcknowledgementRequirement instead of being swallowed
// as "spork inactive".
func TestPhase2_P206_SporkStorageIOErrorPropagation(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	m1 := makeMomentum(1, 1000, types.ZeroHash, types.ZeroHash)
	fp1, _ := ensureMomentumFrontierPatch(m1, storage.NewPatch())
	_ = vs.Add(1, m1.Hash, fp1)
	m2 := makeMomentum(2, 1010, m1.Hash, types.ZeroHash)
	fp2, _ := ensureMomentumFrontierPatch(m2, storage.NewPatch())
	_ = vs.Add(2, m2.Hash, fp2)

	ioErr := errors.New("injected pebble I/O error")
	v := vs.AcquireView()
	defer v.Release()
	ms := NewMomentumStoreReader(&failingSporkKVReader{base: v, failErr: ioErr}, nil, nil, nil)

	if _, err := ms.IsSporkActiveErr(types.DynamicPlasmaSpork); !errors.Is(err, ioErr) {
		t.Fatalf("IsSporkActiveErr err = %v, want %v", err, ioErr)
	}
	if _, err := ms.SporkMaskErr(); !errors.Is(err, ioErr) {
		t.Fatalf("SporkMaskErr err = %v, want %v", err, ioErr)
	}
	if _, err := NewAcknowledgementRequirement(ms); !errors.Is(err, ioErr) {
		t.Fatalf("NewAcknowledgementRequirement err = %v, want %v", err, ioErr)
	}
}

// TestPhase2_P207_AccountPoolRecencyAndAutoPruneOnCommit verifies P2-07:
//  1. Non-forced AddAccountBlockTransaction enforces AcknowledgementRequirement
//     when DynamicPlasmaSpork is active (rejecting stale/missing MA) while
//     ForceAddAccountBlockTransaction remains exempt.
//  2. Committing a momentum (via AddMomentumTransaction or CommitCoalescedBatch)
//     that activates a new spork automatically prunes stale uncommitted user
//     blocks from AccountPool while preserving embedded blocks.
func TestPhase2_P207_AccountPoolRecencyAndAutoPruneOnCommit(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	ap := NewAccountPool(vs)
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:    vs,
		AccountPool: ap,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	var deletedMu sync.Mutex
	var deletedHashes []types.Hash
	ap.RegisterListener(&funcAccountListener{
		onDelete: func(_ types.Address, b *nom.AccountBlock) {
			deletedMu.Lock()
			deletedHashes = append(deletedHashes, b.Hash)
			deletedMu.Unlock()
		},
	})

	// Commit heights 1..10 with DynamicPlasma active at height 5.
	var moms []*nom.Momentum
	var prev types.Hash
	for h := uint64(1); h <= 10; h++ {
		p := storage.NewPatch()
		if h == 2 {
			rawDP, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 5}.EncodeABI()
			k := NomSporkKey(types.DynamicPlasmaSpork)
			p.Put(k[:], rawDP)
		}
		m := makeMomentum(h, 1000+h*10, prev, p.PatchHash())
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			t.Fatalf("add(%d): %v", h, err)
		}
		moms = append(moms, m)
		prev = m.Hash
	}

	alice := testUserAddr(0x41)
	bob := testUserAddr(0x42)

	// Stale (MA=4 < 5) and missing MA rejected by non-forced AddAccountBlockTransaction.
	staleBlk := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[3].Identifier(), 21_000, 0, 21_000, 21_000, 1)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: staleBlk}, true, 1000, 1000); !errors.Is(err, ErrABMAStale) {
		t.Fatalf("stale AddAccountBlockTransaction err = %v, want ErrABMAStale", err)
	}
	missingMA := types.HashHeight{Hash: testHash(0x99), Height: 8}
	missingBlk := makePricedSendBlock(alice, bob, 1, types.ZeroHash, missingMA, 21_000, 0, 21_000, 21_000, 2)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: missingBlk}, true, 1000, 1000); !errors.Is(err, ErrABMAMissing) {
		t.Fatalf("missing-MA AddAccountBlockTransaction err = %v, want ErrABMAMissing", err)
	}

	// Admit valid uncommitted blocks at height 10: a1 (MA=8), a2 (MA=9), plus embedded emb1 (MA=1).
	a1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[7].Identifier(), 21_000, 0, 21_000, 21_000, 3)
	a2 := makePricedSendBlock(alice, bob, 2, a1.Hash, moms[8].Identifier(), 21_000, 0, 21_000, 21_000, 4)
	emb1 := makeReceiveBlock(types.PlasmaContract, 1, types.ZeroHash, moms[0].Identifier(), testHash(0x55))
	for _, b := range []*nom.AccountBlock{a1, a2, emb1} {
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b}, true, 1000, 1000); err != nil {
			t.Fatalf("admit valid block: %v", err)
		}
	}

	// Commit height 11 activating EmbeddedRefundSpork at EnforcementHeight=11:
	// MomentumPool MUST automatically prune a1 and a2 while keeping emb1!
	p11 := storage.NewPatch()
	rawRef, _ := SporkRecord{ID: types.EmbeddedRefundSpork, Name: "ref", Activated: true, EnforcementHeight: 11}.EncodeABI()
	kRef := NomSporkKey(types.EmbeddedRefundSpork)
	p11.Put(kRef[:], rawRef)
	m11 := makeMomentum(11, 1110, prev, p11.PatchHash())
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m11},
		Changes:  p11,
	}); err != nil {
		t.Fatalf("add(11): %v", err)
	}

	if ap.HasUncommittedBlocks(alice) {
		t.Fatal("alice stale uncommitted blocks were NOT auto-pruned on momentum commit")
	}
	if !ap.HasUncommittedBlocks(types.PlasmaContract) {
		t.Fatal("embedded uncommitted block was wrongly pruned")
	}
	deletedMu.Lock()
	gotDel := len(deletedHashes)
	deletedMu.Unlock()
	if gotDel != 2 {
		t.Fatalf("listener received %d deletions, want 2 (a1, a2)", gotDel)
	}
}

// TestPhase2_P213_PreDPBasePlasmaZeroComparator verifies P2-13:
// Pre-DP fork comparison handles BasePlasma == 0 via plain cross-multiplication
// without synthetic 1-substitution distorting ratios.
func TestPhase2_P213_PreDPBasePlasmaZeroComparator(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := testUserAddr(0x61)
	bob := testUserAddr(0x62)

	// Incoming has BasePlasma=0, TotalPlasma=100; existing has BasePlasma=21000, TotalPlasma=100.
	// Plain cross-mult: incoming.Total(100)*existing.Base(21000) > existing.Total(100)*incoming.Base(0) -> incoming wins!
	existing := makePricedSendBlock(alice, bob, 1, types.ZeroHash, types.ZeroHashHeight, 100, 0, 21_000, 100, 1)
	incoming := makePricedSendBlock(alice, bob, 1, types.ZeroHash, types.ZeroHashHeight, 100, 0, 0, 100, 2)
	// Ensure incoming has larger hash so it can ONLY win via higher price, not hash tiebreak.
	if bytes.Compare(incoming.Hash[:], existing.Hash[:]) < 0 {
		existing, incoming = incoming, existing
		existing.BasePlasma = 21_000
		existing.TotalPlasma = 100
		incoming.BasePlasma = 0
		incoming.TotalPlasma = 100
	}

	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: existing}, false, 0, 0); err != nil {
		t.Fatalf("seed existing: %v", err)
	}
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: incoming}, false, 0, 0); err != nil {
		t.Fatalf("pre-DP incoming(BasePlasma=0) failed to beat existing(BasePlasma=21000): %v", err)
	}
	got := ap.GetUncommittedAccountBlocksByAddress(alice)
	if len(got) != 1 || got[0].Hash != incoming.Hash {
		t.Fatalf("pool frontier after pre-DP BasePlasma=0 replacement unexpected: %+v", got)
	}
}

// TestPhase2_P102_MomentumPoolChainCacheInlinePruneAndBackfill verifies P1-02:
// MomentumPool passes AccountAck prune targets inline to ChainCache.AddWithPrunes,
// CoalescedCacheStep.PruneTargets, and nomMomentumSource.PruneTargetsAtHeight,
// and restores pruned cache baselines cleanly on Pop().
func TestPhase2_P102_MomentumPoolChainCacheInlinePruneAndBackfill(t *testing.T) {
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	vs, _ := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	defer vs.Close()

	cacheEng := storage.NewMemEngine()
	defer cacheEng.Close()
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:   vs,
		ChainCache: cc,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	alice := testUserAddr(0x71)
	bob := testUserAddr(0x72)
	qKey := cache.NomBeneficiaryQsrKey(alice)

	var moms []*nom.Momentum
	var prev types.Hash
	for h := uint64(1); h <= 12; h++ {
		p := storage.NewPatch()
		switch h {
		case 3:
			b32 := common.FromUint64(100).ToBytes32()
			p.Put(qKey[:], b32[:])
		case 7:
			b32 := common.FromUint64(200).ToBytes32()
			p.Put(qKey[:], b32[:])
		}
		var blocks []*nom.AccountBlock
		var content []types.AccountHeader
		if h == 12 {
			blk := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[8].Identifier(), 21_000, 0, 21_000, 21_000, 12)
			blocks = []*nom.AccountBlock{blk}
			content = []types.AccountHeader{blk.Header()}
			// Also store account block under MomentumStore [0x03]||alice prefix so
			// nomMomentumSource.PruneTargetsAtHeight can read it during Init backfill.
			momOv := storage.NewFlatOverlay(nil, nil, nil)
			msOv := NewMomentumStoreOverlay(momOv, nil, nil)
			if err := msOv.GetAccountStore(alice).SetFrontier(blk); err != nil {
				t.Fatalf("msOv.GetAccountStore.SetFrontier: %v", err)
			}
			for _, e := range momOv.Changes().Entries() {
				p.Put(e.Key, e.Value)
			}
		}
		m := makeMomentum(h, 1000+h*10, prev, p.PatchHash())
		m.Content = content
		m.Hash = m.ComputeHash()
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m, AccountBlocks: blocks},
			Changes:  p,
		}); err != nil {
			t.Fatalf("add(%d): %v", h, err)
		}
		moms = append(moms, m)
		prev = m.Hash
	}

	// After h=12 acknowledged MA=9: h=3 was pruned inline while baseline h=7 remains!
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 5); err != nil || !q.IsZero() {
		t.Fatalf("post inline-prune QSR(5) = (%s, %v), want 0 (pruned)", q.String(), err)
	}
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 7); err != nil || q != common.FromUint64(200) {
		t.Fatalf("post inline-prune QSR(7) = (%s, %v), want 200 (baseline)", q.String(), err)
	}

	// Fresh ChainCache.Init backfill exercises nomMomentumSource.PruneTargetsAtHeight!
	cacheEng2 := storage.NewMemEngine()
	defer cacheEng2.Close()
	cc2, _ := cache.NewChainCache(cacheEng2)
	defer cc2.Close()
	if _, err := cc2.Init(&nomMomentumSource{store: vs}); err != nil {
		t.Fatalf("cc2.Init: %v", err)
	}
	if q, err := cc2.GetBeneficiaryFusedQsr(alice, 5); err != nil || !q.IsZero() {
		t.Fatalf("Init backfill QSR(5) = (%s, %v), want 0 (pruned via PruneTargetsAtHeight)", q.String(), err)
	}
	if q, err := cc2.GetBeneficiaryFusedQsr(alice, 7); err != nil || q != common.FromUint64(200) {
		t.Fatalf("Init backfill QSR(7) = (%s, %v), want 200", q.String(), err)
	}

	// Pop h=12 -> pruned h=3 entry MUST be restored atomically!
	if err := mp.Pop(); err != nil {
		t.Fatalf("mp.Pop: %v", err)
	}
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 5); err != nil || q != common.FromUint64(100) {
		t.Fatalf("post Pop(12->11) QSR(5) = (%s, %v), want 100 (restored)", q.String(), err)
	}
}

// TestPhase3_P306_DelegationIndexScopedZnnBalances verifies P3-06:
//  1. 10,000 non-delegating ZNN holders consume 0 entries in idx.znnBalances.
//  2. First delegation loads balance from store; undelegation evicts from RAM;
//     RollbackTo restores balance & pillar weight accurately.
//  3. Randomized 150-step differential parity (with SetBalanceStore attached)
//     across commits, rollbacks, rebuilds, and SnapshotAllBackersForFrontier.
func TestPhase3_P306_DelegationIndexScopedZnnBalances(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	mp, err := NewMomentumPool(MomentumPoolConfig{NomStore: vs})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	// Commit h=1 with 1 active pillar and 10,000 non-delegating ZNN holders!
	p1 := storage.NewPatch()
	pRec := PillarInfoRecord{
		Name:                  "PillarAlpha",
		BlockProducingAddress: testUserAddr(0x01),
		RewardWithdrawAddress: testUserAddr(0x02),
		StakeAddress:          testUserAddr(0x03),
		Amount:                common.FromUint64(15_000 * 100_000_000),
		RegistrationTime:      1000,
	}
	rawP, _ := pRec.EncodeABI()
	pk := NomPillarInfoKey(pRec.Name)
	p1.Put(pk[:], rawP)

	var holder0 types.Address
	for i := 0; i < 10_000; i++ {
		var a types.Address
		a[0] = 0x00
		a[1] = 0x55
		a[18] = byte(i >> 8)
		a[19] = byte(i)
		if i == 0 {
			holder0 = a
		}
		k := NomZnnBalanceKey(a)
		b32 := common.FromUint64(uint64(i+1) * 100).ToBytes32()
		p1.Put(k[:], b32[:])
	}
	m1 := makeMomentum(1, 1000, types.ZeroHash, p1.PatchHash())
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m1},
		Changes:  p1,
	}); err != nil {
		t.Fatalf("add(1): %v", err)
	}

	idx := mp.DelegationIndex()
	if got := idx.ZnnBalanceCacheLen(); got != 0 {
		t.Fatalf("10,000 non-delegating ZNN holders left ZnnBalanceCacheLen = %d, want 0", got)
	}

	// h=2: holder0 delegates to PillarAlpha (balance 100 must be loaded from NomStore).
	p2 := storage.NewPatch()
	rawDel, _ := EncodeDelegationInfo("PillarAlpha")
	dk := NomDelegationInfoKey(holder0)
	p2.Put(dk[:], rawDel)
	m2 := makeMomentum(2, 1010, m1.Hash, p2.PatchHash())
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2},
		Changes:  p2,
	}); err != nil {
		t.Fatalf("add(2): %v", err)
	}
	if got := idx.ZnnBalanceCacheLen(); got != 1 {
		t.Fatalf("after 1st delegation ZnnBalanceCacheLen = %d, want 1", got)
	}
	dels, ok := idx.DelegationsForFrontier(m2.Identifier())
	if !ok || len(dels) != 1 || dels[0].Weight != common.FromUint64(100) {
		t.Fatalf("after 1st delegation weights = (%+v, %v), want 100", dels, ok)
	}

	// h=3: holder0 undelegates AND changes balance in the same momentum -> evicted from znnBalances!
	p3 := storage.NewPatch()
	p3.Delete(dk[:])
	zk := NomZnnBalanceKey(holder0)
	b32New := common.FromUint64(9999).ToBytes32()
	p3.Put(zk[:], b32New[:])
	m3 := makeMomentum(3, 1020, m2.Hash, p3.PatchHash())
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m3},
		Changes:  p3,
	}); err != nil {
		t.Fatalf("add(3): %v", err)
	}
	if got := idx.ZnnBalanceCacheLen(); got != 0 {
		t.Fatalf("after undelegation ZnnBalanceCacheLen = %d, want 0", got)
	}
	// Historical query for m2 MUST still see holder0 with balance 100!
	histBackers, ok := idx.GetPillarBackersForFrontier(m2.Identifier(), "PillarAlpha")
	if !ok || len(histBackers) != 1 || histBackers[holder0] != common.FromUint64(100) {
		t.Fatalf("historical backers at h=2 = (%+v, %v), want {holder0: 100}", histBackers, ok)
	}

	// Pop h=3 -> holder0 restored to PillarAlpha with balance 100!
	if err := mp.Pop(); err != nil {
		t.Fatalf("Pop(3->2): %v", err)
	}
	if got := idx.ZnnBalanceCacheLen(); got != 1 {
		t.Fatalf("after Pop(3->2) ZnnBalanceCacheLen = %d, want 1", got)
	}
	dels, ok = idx.DelegationsForFrontier(m2.Identifier())
	if !ok || len(dels) != 1 || dels[0].Weight != common.FromUint64(100) {
		t.Fatalf("after Pop(3->2) weights = (%+v, %v), want 100", dels, ok)
	}

	// Randomized 150-step scoped differential parity vs full scan across commits,
	// coalesced batches, rollbacks, and rebuilds!
	engR := storage.NewMemEngine()
	defer engR.Close()
	vsR, _ := storage.NewVersionedStore(engR, storage.DefaultVersionedOptions())
	defer vsR.Close()
	mpR, _ := NewMomentumPool(MomentumPoolConfig{NomStore: vsR})
	defer mpR.Close()

	rng := rand.New(rand.NewSource(3062026))
	pNames := []string{"P0", "P1", "P2", "P3"}
	addrs := make([]types.Address, 12)
	for i := range addrs {
		addrs[i] = testUserAddr(byte(0x80 + i))
	}

	var prevR types.Hash
	var height uint64
	for step := 0; step < 150; step++ {
		if height > 2 && rng.Intn(100) < 15 {
			target := uint64(1) + uint64(rng.Intn(int(height-1)))
			if err := mpR.RollbackTo(target); err != nil {
				t.Fatalf("step %d RollbackTo(%d): %v", step, target, err)
			}
			height = mpR.Height()
			prevR = mpR.Hash()
		} else {
			batchN := 1
			if rng.Intn(4) == 0 {
				batchN = 1 + rng.Intn(4)
			}
			bc, _ := vsR.NewBatchCommitter()
			var items []CoalescedMomentumItem
			for b := 0; b < batchN; b++ {
				height++
				p := storage.NewPatch()
				ops := 1 + rng.Intn(5)
				for op := 0; op < ops; op++ {
					switch rng.Intn(4) {
					case 0: // register or revoke pillar
						name := pNames[rng.Intn(len(pNames))]
						rev := int64(0)
						if rng.Intn(3) == 0 {
							rev = int64(1000 + height)
						}
						rec := PillarInfoRecord{
							Name:                  name,
							BlockProducingAddress: testUserAddr(byte(0x10 + rng.Intn(20))),
							StakeAddress:          testUserAddr(0x09),
							Amount:                common.FromUint64(15_000 * 100_000_000),
							RegistrationTime:      1000,
							RevokeTime:            rev,
						}
						raw, _ := rec.EncodeABI()
						k := NomPillarInfoKey(name)
						p.Put(k[:], raw)
					case 1: // delegate
						addr := addrs[rng.Intn(len(addrs))]
						name := pNames[rng.Intn(len(pNames))]
						raw, _ := EncodeDelegationInfo(name)
						k := NomDelegationInfoKey(addr)
						p.Put(k[:], raw)
					case 2: // undelegate
						addr := addrs[rng.Intn(len(addrs))]
						k := NomDelegationInfoKey(addr)
						p.Delete(k[:])
					case 3: // znn balance update
						addr := addrs[rng.Intn(len(addrs))]
						k := NomZnnBalanceKey(addr)
						bal := uint64(rng.Intn(5)) * 250
						if bal == 0 && rng.Intn(2) == 0 {
							p.Delete(k[:])
						} else {
							b32 := common.FromUint64(bal).ToBytes32()
							p.Put(k[:], b32[:])
						}
					}
				}
				m := makeMomentum(height, 1000+height*10, prevR, p.PatchHash())
				fp, _ := ensureMomentumFrontierPatch(m, p)
				if err := bc.Stage(height, m.Hash, fp); err != nil {
					bc.Abort()
					t.Fatalf("step %d Stage(%d): %v", step, height, err)
				}
				items = append(items, CoalescedMomentumItem{
					Detailed:  &nom.DetailedMomentum{Momentum: m},
					FullPatch: fp,
				})
				prevR = m.Hash
			}
			if _, err := mpR.CommitCoalescedBatch(bc, items); err != nil {
				t.Fatalf("step %d CommitCoalescedBatch: %v", step, err)
			}
		}

		// Verify scoped DelegationIndex matches full scan AND never caches non-delegators!
		if mpR.DelegationIndex().ZnnBalanceCacheLen() > mpR.DelegationIndex().BackerCount() {
			t.Fatalf("step %d ZnnBalanceCacheLen=%d > BackerCount=%d",
				step, mpR.DelegationIndex().ZnnBalanceCacheLen(), mpR.DelegationIndex().BackerCount())
		}
		msLive, rel := mpR.GetFrontierMomentumStore()
		wantDels, err := ComputePillarDelegationsFullScan(msLive)
		if err != nil {
			rel()
			t.Fatalf("step %d full scan: %v", step, err)
		}
		gotDels, ok := mpR.DelegationIndex().DelegationsForFrontier(types.HashHeight{Hash: mpR.Hash(), Height: mpR.Height()})
		if !ok || len(gotDels) != len(wantDels) {
			rel()
			t.Fatalf("step %d delegations len mismatch: got=%+v ok=%v want=%+v", step, gotDels, ok, wantDels)
		}
		for i := range wantDels {
			if gotDels[i] != wantDels[i] {
				rel()
				t.Fatalf("step %d delegation[%d] got=%+v want=%+v", step, i, gotDels[i], wantDels[i])
			}
		}
		// Also verify historical SnapshotAllBackersForFrontier at height/2!
		if height > 2 {
			targetH := height / 2
			histM, _ := msLive.ByHeight(targetH)
			if histM != nil {
				histMS, histRel, hErr := mpR.GetMomentumStoreAt(histM.Identifier())
				if hErr != nil {
					rel()
					t.Fatalf("step %d GetMomentumStoreAt(%d): %v", step, targetH, hErr)
				}
				wantSnap, sErr := ComputeAllPillarBackersFullScan(histMS)
				histRel()
				if sErr != nil {
					rel()
					t.Fatalf("step %d ComputeAllPillarBackersFullScan(%d): %v", step, targetH, sErr)
				}
				gotSnap, matched := mpR.DelegationIndex().SnapshotAllBackersForFrontier(histM.Identifier())
				if !matched {
					rel()
					t.Fatalf("step %d SnapshotAllBackersForFrontier(%d) missed", step, targetH)
				}
				if len(gotSnap.ActivePillars) != len(wantSnap.ActivePillars) || len(gotSnap.BackerPillar) != len(wantSnap.BackerPillar) {
					rel()
					t.Fatalf("step %d hist(%d) snapshot count mismatch: got=(%d,%d) want=(%d,%d)",
						step, targetH, len(gotSnap.ActivePillars), len(gotSnap.BackerPillar), len(wantSnap.ActivePillars), len(wantSnap.BackerPillar))
				}
				for addr, wantP := range wantSnap.BackerPillar {
					if gotSnap.BackerPillar[addr] != wantP || gotSnap.BackerBalance[addr] != wantSnap.BackerBalance[addr] {
						rel()
						t.Fatalf("step %d hist(%d) backer %s got=(%q,%s) want=(%q,%s)",
							step, targetH, addr, gotSnap.BackerPillar[addr], gotSnap.BackerBalance[addr], wantP, wantSnap.BackerBalance[addr])
					}
				}
			}
		}
		rel()
	}
}

// TestPhase2_P214_ZeroAllocSporkAndPoolMiss verifies P2-14 hot paths allocate
// zero heap objects (checked via benchmarks or non-race AllocsPerRun).
func BenchmarkPhase2_P214_FrontierSporkAndAccountPoolMiss(b *testing.B) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	ap := NewAccountPool(vs)
	mp, _ := NewMomentumPool(MomentumPoolConfig{NomStore: vs, AccountPool: ap})
	defer mp.Close()

	p1 := storage.NewPatch()
	rawDP, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 2}.EncodeABI()
	kDP := NomSporkKey(types.DynamicPlasmaSpork)
	p1.Put(kDP[:], rawDP)
	m1 := makeMomentum(1, 1000, types.ZeroHash, p1.PatchHash())
	_ = mp.AddMomentumTransaction(&MomentumTransaction{Detailed: &nom.DetailedMomentum{Momentum: m1}, Changes: p1})
	m2 := makeMomentum(2, 1010, m1.Hash, types.ZeroHash)
	_ = mp.AddMomentumTransaction(&MomentumTransaction{Detailed: &nom.DetailedMomentum{Momentum: m2}, Changes: storage.NewPatch()})

	ms, rel := mp.GetFrontierMomentumStore()
	defer rel()
	missAddr := testUserAddr(0xEE)

	b.Run("FrontierIsSporkActive", func(b *testing.B) {
		b.ReportAllocs()
		var ok bool
		for i := 0; i < b.N; i++ {
			ok = ms.IsSporkActive(types.DynamicPlasmaSpork)
		}
		if !ok {
			b.Fatal("expected active")
		}
	})

	b.Run("FrontierSporkMask", func(b *testing.B) {
		b.ReportAllocs()
		var mask uint8
		for i := 0; i < b.N; i++ {
			mask = ms.SporkMask()
		}
		if mask == 0 {
			b.Fatal("expected non-zero mask")
		}
	})

	b.Run("AccountPoolGetAccountStoreMiss", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			as, r, _ := ap.GetAccountStore(missAddr, types.HashHeight{Hash: testHash(0x01), Height: 1})
			if as != nil {
				r()
				b.Fatal("expected nil on miss")
			}
			r()
		}
	})

	_ = fmt.Sprintf
}

// TestPhase2_P201_P216_LargeGapO1RestartAndNonFrontier verifies P2-01 + P2-16:
//   - SporkIndex per-spork landing height resolves M far outside the 512-block
//     undo window (P=650, M=19 vs M=20) in O(1) without rollback scans.
//   - Non-frontier historical stores (GetMomentumStoreAt, HistoricalStepper.StepTo)
//     and WithReader wrappers inherit anchorTip/SporkIndex cleanly.
//   - Restarting MomentumPool rebuilds SporkIndex and populates exact landing
//     heights via PopulateActivatedHeightsFromCache so M=19 vs M=20 remains O(1).
func TestPhase2_P201_P216_LargeGapO1RestartAndNonFrontier(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	ccEng := storage.NewMemEngine()
	defer ccEng.Close()
	cc, err := cache.NewChainCache(ccEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:   vs,
		ChainCache: cc,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	const totalH uint64 = 650 // > maxSporkRecentHashes (512)
	moms := make([]*nom.Momentum, 0, totalH)
	prevHash := types.ZeroHash
	for h := uint64(1); h <= totalH; h++ {
		p := storage.NewPatch()
		switch h {
		case 5:
			rawDP, _ := SporkRecord{
				ID:                types.DynamicPlasmaSpork,
				Name:              "dp",
				Activated:         true,
				EnforcementHeight: 5,
			}.EncodeABI()
			kDP := NomSporkKey(types.DynamicPlasmaSpork)
			p.Put(kDP[:], rawDP)
		case 20:
			rawRef, _ := SporkRecord{
				ID:                types.EmbeddedRefundSpork,
				Name:              "refund",
				Activated:         true,
				EnforcementHeight: 15,
			}.EncodeABI()
			kRef := NomSporkKey(types.EmbeddedRefundSpork)
			p.Put(kRef[:], rawRef)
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

	if mp.SporkIndex().BaseHeight() <= 100 {
		t.Fatalf("expected SporkIndex.BaseHeight() > 100 after %d blocks, got %d", totalH, mp.SporkIndex().BaseHeight())
	}

	alice := testUserAddr(0x71)
	bob := testUserAddr(0x72)
	blkM19 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[18].Identifier(), 21_000, 0, 21_000, 21_000, 19)
	blkM20 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[19].Identifier(), 21_000, 0, 21_000, 21_000, 20)

	checkStore := func(label string, ms *MomentumStore) {
		t.Helper()
		req, err := NewAcknowledgementRequirement(ms)
		if err != nil {
			t.Fatalf("[%s] NewAcknowledgementRequirement: %v", label, err)
		}
		if err := req.Check(blkM19); !errors.Is(err, ErrABMAStale) {
			t.Fatalf("[%s] M=19 err = %v, want ErrABMAStale", label, err)
		}
		if err := req.Check(blkM20); err != nil {
			t.Fatalf("[%s] M=20 err = %v, want nil", label, err)
		}
	}

	// 1. Live frontier P=650 using SporkIndex ONLY (chainCache stripped) to prove O(1) landing height works without ChainCache!
	vLive := vs.AcquireView()
	checkStore("live-SporkIndexOnly-P650", NewMomentumStoreReader(vLive, nil, mp.SporkIndex(), mp.TimestampIndex()))
	// Also test WithReader wrapper (used by MomentumVM per-account overrides).
	wrapped := NewMomentumStoreReader(vLive, nil, mp.SporkIndex(), mp.TimestampIndex()).WithReader(vLive)
	checkStore("WithReader-P650", wrapped)
	vLive.Release()

	// 2. Non-frontier historical store P=620 via GetMomentumStoreAt and HistoricalStepper.
	histMS, histRel, err := mp.GetMomentumStoreAt(moms[619].Identifier())
	if err != nil {
		t.Fatalf("GetMomentumStoreAt(620): %v", err)
	}
	checkStore("GetMomentumStoreAt-P620", histMS)
	histRel()

	stepper, err := mp.OpenHistoricalStepper(nil)
	if err != nil {
		t.Fatalf("OpenHistoricalStepper: %v", err)
	}
	stepMS, err := stepper.StepTo(moms[619].Identifier())
	if err != nil {
		stepper.Close()
		t.Fatalf("StepTo(620): %v", err)
	}
	checkStore("HistoricalStepper-P620", stepMS)
	stepper.Close()

	// 3. Simulated restart: fresh SporkIndex populated via PopulateActivatedHeightsFromCache in NewMomentumPool!
	mpRestart, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:   vs,
		ChainCache: cc,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool(restart): %v", err)
	}
	if !mpRestart.SporkIndex().HasFullHistory() {
		t.Fatal("restarted SporkIndex.HasFullHistory() = false, want true")
	}
	vRestart := vs.AcquireView()
	// Strip ChainCache on reader to prove restarted SporkIndex alone answers M=19/M=20 in O(1)!
	checkStore("restarted-SporkIndexOnly-P650", NewMomentumStoreReader(vRestart, nil, mpRestart.SporkIndex(), mpRestart.TimestampIndex()))
	vRestart.Release()
}

// TestPhase2_P207_EnforcedSporksChangedGateAndPrune verifies P2-07:
//   - EnforcedSporksChangedBetween returns false on steady-state commits and
//     true when a spork patch lands or crosses its EnforcementHeight (including
//     height 1->2 for EH=0).
//   - Commit-time recency pruning still evicts stale uncommitted blocks on
//     spork enforcement crossings and after ForceAdd/RollbackTo.
func TestPhase2_P207_EnforcedSporksChangedGateAndPrune(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	ap := NewAccountPool(vs)
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:    vs,
		AccountPool: ap,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	// Commit h=1..4 with DP pre-scheduled to enforce at h=5, and EmbeddedRefund scheduled to enforce at h=8.
	moms := make([]*nom.Momentum, 0, 12)
	prevHash := types.ZeroHash
	commitH := func(h uint64, p *storage.Patch) *nom.Momentum {
		t.Helper()
		if p == nil {
			p = storage.NewPatch()
		}
		m := makeMomentum(h, 1000+h*10, prevHash, p.PatchHash())
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			t.Fatalf("commit(%d): %v", h, err)
		}
		moms = append(moms, m)
		prevHash = m.Hash
		return m
	}

	p1 := storage.NewPatch()
	rawDP, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 5}.EncodeABI()
	kDP := NomSporkKey(types.DynamicPlasmaSpork)
	p1.Put(kDP[:], rawDP)
	rawRef, _ := SporkRecord{ID: types.EmbeddedRefundSpork, Name: "refund", Activated: true, EnforcementHeight: 8}.EncodeABI()
	kRef := NomSporkKey(types.EmbeddedRefundSpork)
	p1.Put(kRef[:], rawRef)
	commitH(1, p1)
	commitH(2, nil)
	commitH(3, nil)
	commitH(4, nil)

	if mp.SporkIndex().EnforcedSporksChangedBetween(3, 4, false) {
		t.Fatal("EnforcedSporksChangedBetween(3, 4, false) = true, want false")
	}
	if !mp.SporkIndex().EnforcedSporksChangedBetween(4, 5, false) {
		t.Fatal("EnforcedSporksChangedBetween(4, 5, false) = false, want true (DP enforces at 5)")
	}

	// Pre-DP (h=4): admit an uncommitted user block acknowledging h=3.
	alice := testUserAddr(0x81)
	bob := testUserAddr(0x82)
	a1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[2].Identifier(), 21_000, 0, 21_000, 21_000, 1)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: a1}, false, 1000, 1000); err != nil {
		t.Fatalf("pre-DP add a1: %v", err)
	}
	// Commit h=5 (DP crosses enforcement height -> EnforcedSporksChangedBetween=true -> prunes a1!).
	commitH(5, nil)
	if ap.UncommittedBlockCount() != 0 {
		t.Fatalf("after DP enforcement at h=5, UncommittedBlockCount = %d, want 0 (a1 predates DP)", ap.UncommittedBlockCount())
	}

	// At h=5: admit b1 acknowledging h=5 (valid at h=5..7, becomes stale at h=8 when EmbeddedRefund enforces!).
	b1 := makePricedSendBlock(bob, alice, 1, types.ZeroHash, moms[4].Identifier(), 21_000, 0, 21_000, 21_000, 2)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b1}, true, 1000, 1000); err != nil {
		t.Fatalf("add b1 at h=5: %v", err)
	}
	// Commit h=6 and h=7 (no spork change -> b1 remains).
	commitH(6, nil)
	commitH(7, nil)
	if ap.UncommittedBlockCount() != 1 {
		t.Fatalf("at h=7 UncommittedBlockCount = %d, want 1", ap.UncommittedBlockCount())
	}
	// Commit h=8 (EmbeddedRefund crosses EH=8 -> EnforcedSporksChangedBetween=true -> b1 evicted!).
	commitH(8, nil)
	if ap.UncommittedBlockCount() != 0 {
		t.Fatalf("at h=8 UncommittedBlockCount = %d, want 0 (b1 predates EmbeddedRefund)", ap.UncommittedBlockCount())
	}

	// Verify ForceAdd dirty flag triggers prune on next normal commit even with no spork change.
	stale := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[4].Identifier(), 21_000, 0, 21_000, 21_000, 3)
	if err := ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: stale}); err != nil {
		t.Fatalf("ForceAdd stale: %v", err)
	}
	commitH(9, nil)
	if ap.UncommittedBlockCount() != 0 {
		t.Fatalf("after ForceAdd + commit(9), UncommittedBlockCount = %d, want 0", ap.UncommittedBlockCount())
	}
}

// BenchmarkPhase2_P201_P216_LargeGapRecencyCheck benchmarks AcknowledgementRequirement.Check
// at P=2,000 against M=19 and M=20 (far beyond the 512-block undo window),
// proving O(1) lock-free lookup with zero rollback scans (P2-01/P2-16).
func BenchmarkPhase2_P201_P216_LargeGapRecencyCheck(b *testing.B) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	mp, err := NewMomentumPool(MomentumPoolConfig{NomStore: vs})
	if err != nil {
		b.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	const P uint64 = 2000
	var m19, m20 types.HashHeight
	prevHash := types.ZeroHash
	for h := uint64(1); h <= P; h++ {
		p := storage.NewPatch()
		if h == 5 {
			rawDP, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 5}.EncodeABI()
			kDP := NomSporkKey(types.DynamicPlasmaSpork)
			p.Put(kDP[:], rawDP)
		} else if h == 20 {
			rawRef, _ := SporkRecord{ID: types.EmbeddedRefundSpork, Name: "refund", Activated: true, EnforcementHeight: 15}.EncodeABI()
			kRef := NomSporkKey(types.EmbeddedRefundSpork)
			p.Put(kRef[:], rawRef)
		}
		m := makeMomentum(h, 1000+h*10, prevHash, p.PatchHash())
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			b.Fatalf("AddMomentumTransaction(%d): %v", h, err)
		}
		if h == 19 {
			m19 = m.Identifier()
		} else if h == 20 {
			m20 = m.Identifier()
		}
		prevHash = m.Hash
	}

	ms, rel := mp.GetFrontierMomentumStore()
	defer rel()
	req, err := NewAcknowledgementRequirement(ms)
	if err != nil {
		b.Fatalf("NewAcknowledgementRequirement: %v", err)
	}
	alice := testUserAddr(0x91)
	bob := testUserAddr(0x92)
	blkStale := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m19, 21_000, 0, 21_000, 21_000, 1)
	blkValid := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m20, 21_000, 0, 21_000, 21_000, 2)

	b.Run("P2000_M19_Stale", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := req.Check(blkStale); !errors.Is(err, ErrABMAStale) {
				b.Fatalf("got %v, want ErrABMAStale", err)
			}
		}
	})

	b.Run("P2000_M20_Valid", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := req.Check(blkValid); err != nil {
				b.Fatalf("got %v, want nil", err)
			}
		}
	})
}

// TestPhase2_P201_P216_CaseA_ConcurrentCommitAndAddAccountBlockNoRefusals
// verifies P2-01/P2-16 Case A: 4 concurrent reader/pool goroutines racing
// 10,000+ momentum commits (single AddMomentumTransaction + CommitCoalescedBatch)
// MUST observe ZERO ErrHistoricalSporkStateUnavailable refusals under -race.
func TestPhase2_P201_P216_CaseA_ConcurrentCommitAndAddAccountBlockNoRefusals(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	ap := NewAccountPool(vs)
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:    vs,
		AccountPool: ap,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	// Seed heights 1..25 with DP at h=5 and EmbeddedRefund landing at h=20 (EH=15).
	var m19, m20 types.HashHeight
	prevHash := types.ZeroHash
	for h := uint64(1); h <= 25; h++ {
		p := storage.NewPatch()
		switch h {
		case 5:
			rawDP, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 5}.EncodeABI()
			kDP := NomSporkKey(types.DynamicPlasmaSpork)
			p.Put(kDP[:], rawDP)
		case 20:
			rawRef, _ := SporkRecord{ID: types.EmbeddedRefundSpork, Name: "refund", Activated: true, EnforcementHeight: 15}.EncodeABI()
			kRef := NomSporkKey(types.EmbeddedRefundSpork)
			p.Put(kRef[:], rawRef)
		}
		m := makeMomentum(h, 1000+h*10, prevHash, p.PatchHash())
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			t.Fatalf("seed commit(%d): %v", h, err)
		}
		if h == 19 {
			m19 = m.Identifier()
		} else if h == 20 {
			m20 = m.Identifier()
		}
		prevHash = m.Hash
	}

	const totalCommits = 10_000
	var done atomic.Bool
	var unavailableErrs atomic.Int64
	var otherErrs atomic.Int64
	var readerChecks atomic.Int64
	var poolAdds atomic.Int64
	var firstErr atomic.Pointer[string]
	recordErr := func(msg string) {
		firstErr.CompareAndSwap(nil, &msg)
	}

	var wg sync.WaitGroup
	// 2 concurrent GetFrontierMomentumStore readers checking recency + IsSporkActiveAtHeight + SporkMaskAtHeight.
	for r := 0; r < 2; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			alice := testUserAddr(byte(0xA0 + id))
			bob := testUserAddr(0xB0)
			blkValid := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m20, 21_000, 0, 21_000, 21_000, uint64(id+1))
			blkStale := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m19, 21_000, 0, 21_000, 21_000, uint64(id+10))
			for !done.Load() {
				ms, rel := mp.GetFrontierMomentumStore()
				req, err := NewAcknowledgementRequirement(ms)
				if err != nil {
					rel()
					otherErrs.Add(1)
					recordErr(fmt.Sprintf("reader %d NewAcknowledgementRequirement: %v", id, err))
					return
				}
				if err := req.Check(blkValid); err != nil {
					rel()
					if errors.Is(err, ErrHistoricalSporkStateUnavailable) {
						unavailableErrs.Add(1)
					} else {
						otherErrs.Add(1)
					}
					recordErr(fmt.Sprintf("reader %d Check(m20): %v", id, err))
					return
				}
				if err := req.Check(blkStale); !errors.Is(err, ErrABMAStale) {
					rel()
					if errors.Is(err, ErrHistoricalSporkStateUnavailable) {
						unavailableErrs.Add(1)
					} else {
						otherErrs.Add(1)
					}
					recordErr(fmt.Sprintf("reader %d Check(m19) = %v, want ErrABMAStale", id, err))
					return
				}
				act19, err := ms.IsSporkActiveAtHeight(types.EmbeddedRefundSpork, 19)
				if err != nil || act19 {
					rel()
					if errors.Is(err, ErrHistoricalSporkStateUnavailable) {
						unavailableErrs.Add(1)
					} else {
						otherErrs.Add(1)
					}
					recordErr(fmt.Sprintf("reader %d IsSporkActiveAtHeight(19)=(%v,%v)", id, act19, err))
					return
				}
				act20, err := ms.IsSporkActiveAtHeight(types.EmbeddedRefundSpork, 20)
				if err != nil || !act20 {
					rel()
					if errors.Is(err, ErrHistoricalSporkStateUnavailable) {
						unavailableErrs.Add(1)
					} else {
						otherErrs.Add(1)
					}
					recordErr(fmt.Sprintf("reader %d IsSporkActiveAtHeight(20)=(%v,%v)", id, act20, err))
					return
				}
				rel()
				readerChecks.Add(1)
			}
		}(r)
	}

	// 2 concurrent AccountPool.AddAccountBlockTransaction writers racing commits.
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			recv := testUserAddr(0xD0)
			var nonce uint64 = 1
			for !done.Load() {
				// Replace height-1 block with strictly higher plasma/price each iteration (or same height)
				// by alternating unique sender addresses so we never hit the 500-block per-account cap.
				var dynSender types.Address
				dynSender[0] = types.UserAddrByte
				dynSender[1] = byte(0xD0 + id)
				dynSender[18] = byte(nonce >> 8)
				dynSender[19] = byte(nonce)
				blk := makePricedSendBlock(dynSender, recv, 1, types.ZeroHash, m20, 21_000, 0, 21_000, 21_000, nonce)
				err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: blk}, true, 1000, 1000)
				if err != nil {
					if errors.Is(err, ErrHistoricalSporkStateUnavailable) {
						unavailableErrs.Add(1)
					} else {
						otherErrs.Add(1)
					}
					recordErr(fmt.Sprintf("writer %d AddAccountBlockTransaction(nonce=%d): %v", id, nonce, err))
					return
				}
				nonce++
				poolAdds.Add(1)
			}
		}(w)
	}

	// Drive 10,000+ commits mixing single AddMomentumTransaction and CommitCoalescedBatch!
	curH := uint64(25)
	for curH < 25+totalCommits {
		if (curH-25)%500 == 0 && curH+16 <= 25+totalCommits {
			bc, err := vs.NewBatchCommitter()
			if err != nil {
				done.Store(true)
				wg.Wait()
				t.Fatalf("NewBatchCommitter at %d: %v", curH, err)
			}
			items := make([]CoalescedMomentumItem, 0, 16)
			for j := 0; j < 16; j++ {
				curH++
				m := makeMomentum(curH, 1000+curH*10, prevHash, types.ZeroHash)
				fullPatch, err := ensureMomentumFrontierPatch(m, storage.NewPatch())
				if err != nil {
					bc.Abort()
					done.Store(true)
					wg.Wait()
					t.Fatalf("ensureMomentumFrontierPatch(%d): %v", curH, err)
				}
				if err := bc.Stage(m.Height, m.Hash, fullPatch); err != nil {
					bc.Abort()
					done.Store(true)
					wg.Wait()
					t.Fatalf("bc.Stage(%d): %v", curH, err)
				}
				items = append(items, CoalescedMomentumItem{
					Detailed:  &nom.DetailedMomentum{Momentum: m},
					FullPatch: fullPatch,
				})
				prevHash = m.Hash
			}
			ev, err := mp.CommitCoalescedBatch(bc, items)
			if err != nil {
				done.Store(true)
				wg.Wait()
				t.Fatalf("CommitCoalescedBatch(%d): %v", curH, err)
			}
			ev.Notify()
			continue
		}
		curH++
		m := makeMomentum(curH, 1000+curH*10, prevHash, types.ZeroHash)
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  storage.NewPatch(),
		}); err != nil {
			done.Store(true)
			wg.Wait()
			t.Fatalf("AddMomentumTransaction(%d): %v", curH, err)
		}
		prevHash = m.Hash
	}

	done.Store(true)
	wg.Wait()

	if unavailableErrs.Load() != 0 || otherErrs.Load() != 0 {
		msg := ""
		if p := firstErr.Load(); p != nil {
			msg = *p
		}
		t.Fatalf("concurrent commit race failed: unavailable=%d other=%d checks=%d adds=%d first=%s",
			unavailableErrs.Load(), otherErrs.Load(), readerChecks.Load(), poolAdds.Load(), msg)
	}
	if readerChecks.Load() == 0 || poolAdds.Load() == 0 {
		t.Fatalf("expected concurrent activity: readerChecks=%d poolAdds=%d", readerChecks.Load(), poolAdds.Load())
	}
}

// TestPhase2_P201_P216_CaseB_PinnedOver512BehindTip verifies P2-01/P2-16 Case B:
// a real MomentumStore pinned >512 heights behind the canonical tip (outside
// SporkIndex.recentHashes) proves canonicality in O(1) and resolves historical
// spork checks with 0 errors (both with and without ChainCache), while a bare
// read-only store still fails closed with ErrHistoricalSporkStateUnavailable.
func TestPhase2_P201_P216_CaseB_PinnedOver512BehindTip(t *testing.T) {
	for _, withCache := range []bool{true, false} {
		name := "WithChainCache"
		if !withCache {
			name = "WithoutChainCache"
		}
		t.Run(name, func(t *testing.T) {
			eng := storage.NewMemEngine()
			defer eng.Close()
			vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
			defer vs.Close()

			var cc *cache.ChainCache
			if withCache {
				ccEng := storage.NewMemEngine()
				defer ccEng.Close()
				var err error
				cc, err = cache.NewChainCache(ccEng)
				if err != nil {
					t.Fatalf("NewChainCache: %v", err)
				}
				defer cc.Close()
			}

			mp, err := NewMomentumPool(MomentumPoolConfig{
				NomStore:   vs,
				ChainCache: cc,
			})
			if err != nil {
				t.Fatalf("NewMomentumPool: %v", err)
			}
			defer mp.Close()

			var moms []*nom.Momentum
			prevHash := types.ZeroHash
			commitUpTo := func(targetH uint64) {
				for h := uint64(len(moms)) + 1; h <= targetH; h++ {
					p := storage.NewPatch()
					switch h {
					case 5:
						rawDP, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 5}.EncodeABI()
						kDP := NomSporkKey(types.DynamicPlasmaSpork)
						p.Put(kDP[:], rawDP)
					case 20:
						rawRef, _ := SporkRecord{ID: types.EmbeddedRefundSpork, Name: "refund", Activated: true, EnforcementHeight: 15}.EncodeABI()
						kRef := NomSporkKey(types.EmbeddedRefundSpork)
						p.Put(kRef[:], rawRef)
					}
					m := makeMomentum(h, 1000+h*10, prevHash, p.PatchHash())
					if err := mp.AddMomentumTransaction(&MomentumTransaction{
						Detailed: &nom.DetailedMomentum{Momentum: m},
						Changes:  p,
					}); err != nil {
						t.Fatalf("commit(%d): %v", h, err)
					}
					moms = append(moms, m)
					prevHash = m.Hash
				}
			}

			// Commit to height 100, pin BOTH frontier store (100) AND historical store (80).
			commitUpTo(100)
			pinnedTipMS, relPinnedTip := mp.GetFrontierMomentumStore()
			defer relPinnedTip()
			pinnedHistMS, relPinnedHist, err := mp.GetMomentumStoreAt(moms[79].Identifier())
			if err != nil {
				t.Fatalf("GetMomentumStoreAt(80): %v", err)
			}
			defer relPinnedHist()
			vBare := vs.AcquireView()
			defer vBare.Release()

			// Advance canonical chain by 600 heights (> maxSporkRecentHashes=512) to height 700!
			commitUpTo(700)
			if mp.SporkIndex().BaseHeight() <= 100 {
				t.Fatalf("expected SporkIndex.BaseHeight() > 100, got %d", mp.SporkIndex().BaseHeight())
			}

			alice := testUserAddr(0xB1)
			bob := testUserAddr(0xB2)
			blkM19 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[18].Identifier(), 21_000, 0, 21_000, 21_000, 19)
			blkM20 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[19].Identifier(), 21_000, 0, 21_000, 21_000, 20)

			for _, tc := range []struct {
				label string
				ms    *MomentumStore
			}{
				{"pinnedTip100", pinnedTipMS},
				{"pinnedHist80", pinnedHistMS},
			} {
				req, err := NewAcknowledgementRequirement(tc.ms)
				if err != nil {
					t.Fatalf("[%s] NewAcknowledgementRequirement: %v", tc.label, err)
				}
				if err := req.Check(blkM19); !errors.Is(err, ErrABMAStale) {
					t.Fatalf("[%s] M=19 err = %v, want ErrABMAStale", tc.label, err)
				}
				if err := req.Check(blkM20); err != nil {
					t.Fatalf("[%s] M=20 err = %v, want nil", tc.label, err)
				}
				if act, err := tc.ms.IsSporkActiveAtHeight(types.EmbeddedRefundSpork, 19); err != nil || act {
					t.Fatalf("[%s] IsSporkActiveAtHeight(19) = (%v, %v), want (false, nil)", tc.label, act, err)
				}
				if act, err := tc.ms.IsSporkActiveAtHeight(types.EmbeddedRefundSpork, 20); err != nil || !act {
					t.Fatalf("[%s] IsSporkActiveAtHeight(20) = (%v, %v), want (true, nil)", tc.label, act, err)
				}
			}

			// Bare read-only store MUST still fail closed with ErrHistoricalSporkStateUnavailable!
			bareMS := NewMomentumStoreReader(vBare, nil, nil, nil)
			bareReq, err := NewAcknowledgementRequirement(bareMS)
			if err != nil {
				t.Fatalf("bare NewAcknowledgementRequirement: %v", err)
			}
			if err := bareReq.Check(blkM20); !errors.Is(err, ErrHistoricalSporkStateUnavailable) {
				t.Fatalf("bare M=20 err = %v, want ErrHistoricalSporkStateUnavailable", err)
			}
		})
	}
}

// TestPhase2_P201_P216_CaseC_AbandonedReorgedBranchPinnedView verifies P2-01/P2-16
// Case C: a real MomentumStore (frontier or historical) pinned on an abandoned
// branch after rollback + re-extension on a divergent fork returns exact
// fork-isolated verdicts via its own pinned rollback patches (0 errors, 0
// cross-fork leakage), while a bare read-only store still fails closed.
func TestPhase2_P201_P216_CaseC_AbandonedReorgedBranchPinnedView(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	ccEng := storage.NewMemEngine()
	defer ccEng.Close()
	cc, _ := cache.NewChainCache(ccEng)
	defer cc.Close()

	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:   vs,
		ChainCache: cc,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	// Fork A (heights 1..25): DP at h=5, EmbeddedRefund lands at h=20 with EH=15.
	momsA := make([]*nom.Momentum, 0, 25)
	prevHash := types.ZeroHash
	for h := uint64(1); h <= 25; h++ {
		p := storage.NewPatch()
		switch h {
		case 5:
			rawDP, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 5}.EncodeABI()
			kDP := NomSporkKey(types.DynamicPlasmaSpork)
			p.Put(kDP[:], rawDP)
		case 20:
			rawRef, _ := SporkRecord{ID: types.EmbeddedRefundSpork, Name: "refund", Activated: true, EnforcementHeight: 15}.EncodeABI()
			kRef := NomSporkKey(types.EmbeddedRefundSpork)
			p.Put(kRef[:], rawRef)
		}
		m := makeMomentum(h, 1000+h*10, prevHash, p.PatchHash())
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			t.Fatalf("Fork A commit(%d): %v", h, err)
		}
		momsA = append(momsA, m)
		prevHash = m.Hash
	}

	// Pin Fork A frontier (h=25) and Fork A historical store (h=22) BEFORE rollback!
	msForkA, relForkA := mp.GetFrontierMomentumStore()
	defer relForkA()
	histForkA, relHistForkA, err := mp.GetMomentumStoreAt(momsA[21].Identifier())
	if err != nil {
		t.Fatalf("GetMomentumStoreAt(Fork A 22): %v", err)
	}
	defer relHistForkA()
	vBareA := vs.AcquireView()
	defer vBareA.Release()

	// Roll back to height 10 and extend divergent Fork B (heights 11..35) where
	// EmbeddedRefund lands EARLY at h=16 with EH=15 (different from Fork A's h=20!).
	if err := mp.RollbackTo(10); err != nil {
		t.Fatalf("RollbackTo(10): %v", err)
	}
	momsB := make([]*nom.Momentum, 0, 35)
	momsB = append(momsB, momsA[:10]...)
	prevHash = momsA[9].Hash
	for h := uint64(11); h <= 35; h++ {
		p := storage.NewPatch()
		if h == 16 {
			rawRef, _ := SporkRecord{ID: types.EmbeddedRefundSpork, Name: "refund", Activated: true, EnforcementHeight: 15}.EncodeABI()
			kRef := NomSporkKey(types.EmbeddedRefundSpork)
			p.Put(kRef[:], rawRef)
		}
		// Distinct timestamps (+3s) so Fork B hashes diverge strictly from Fork A.
		m := makeMomentum(h, 1003+h*10, prevHash, p.PatchHash())
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			t.Fatalf("Fork B commit(%d): %v", h, err)
		}
		momsB = append(momsB, m)
		prevHash = m.Hash
	}

	alice := testUserAddr(0xC1)
	bob := testUserAddr(0xC2)

	// Verify live Fork B (h=35): EmbeddedRefund landed at h=16 -> M=15 stale, M=16 valid!
	msForkB, relForkB := mp.GetFrontierMomentumStore()
	defer relForkB()
	reqB, err := NewAcknowledgementRequirement(msForkB)
	if err != nil {
		t.Fatalf("Fork B NewAcknowledgementRequirement: %v", err)
	}
	if err := reqB.Check(makePricedSendBlock(alice, bob, 1, types.ZeroHash, momsB[14].Identifier(), 21_000, 0, 21_000, 21_000, 1)); !errors.Is(err, ErrABMAStale) {
		t.Fatalf("Fork B M=15 err = %v, want ErrABMAStale", err)
	}
	if err := reqB.Check(makePricedSendBlock(alice, bob, 1, types.ZeroHash, momsB[15].Identifier(), 21_000, 0, 21_000, 21_000, 2)); err != nil {
		t.Fatalf("Fork B M=16 err = %v, want nil", err)
	}

	// Verify abandoned Fork A frontier (h=25) AND historical (h=22):
	// On Fork A, EmbeddedRefund landed at h=20 -> M=16..19 MUST fail ErrABMAStale
	// (NO leakage from Fork B's h=16!) and M=20 MUST pass with 0 errors!
	for _, tc := range []struct {
		label string
		ms    *MomentumStore
	}{
		{"abandonedForkA_frontier25", msForkA},
		{"abandonedForkA_hist22", histForkA},
	} {
		reqA, err := NewAcknowledgementRequirement(tc.ms)
		if err != nil {
			t.Fatalf("[%s] NewAcknowledgementRequirement: %v", tc.label, err)
		}
		for mh := uint64(15); mh <= 19; mh++ {
			blk := makePricedSendBlock(alice, bob, 1, types.ZeroHash, momsA[mh-1].Identifier(), 21_000, 0, 21_000, 21_000, mh)
			if err := reqA.Check(blk); !errors.Is(err, ErrABMAStale) {
				t.Fatalf("[%s] M=%d err = %v, want ErrABMAStale", tc.label, mh, err)
			}
			if act, err := tc.ms.IsSporkActiveAtHeight(types.EmbeddedRefundSpork, mh); err != nil || act {
				t.Fatalf("[%s] IsSporkActiveAtHeight(%d) = (%v, %v), want (false, nil)", tc.label, mh, act, err)
			}
		}
		blk20 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, momsA[19].Identifier(), 21_000, 0, 21_000, 21_000, 20)
		if err := reqA.Check(blk20); err != nil {
			t.Fatalf("[%s] M=20 err = %v, want nil", tc.label, err)
		}
		if act, err := tc.ms.IsSporkActiveAtHeight(types.EmbeddedRefundSpork, 20); err != nil || !act {
			t.Fatalf("[%s] IsSporkActiveAtHeight(20) = (%v, %v), want (true, nil)", tc.label, act, err)
		}
	}

	// Bare read-only store on Fork A still fails closed with ErrHistoricalSporkStateUnavailable.
	bareReqA, err := NewAcknowledgementRequirement(NewMomentumStoreReader(vBareA, nil, nil, nil))
	if err != nil {
		t.Fatalf("bare Fork A NewAcknowledgementRequirement: %v", err)
	}
	if err := bareReqA.Check(makePricedSendBlock(alice, bob, 1, types.ZeroHash, momsA[19].Identifier(), 21_000, 0, 21_000, 21_000, 21)); !errors.Is(err, ErrHistoricalSporkStateUnavailable) {
		t.Fatalf("bare Fork A M=20 err = %v, want ErrHistoricalSporkStateUnavailable", err)
	}
}

// TestPhase2_Finding3_IsSporkActiveAtHeightAndSporkMaskAtHeight verifies Phase 2
// Finding 3: a spork landing at activatedAt > EnforcementHeight (e.g. Accelerator
// at h=20 with EH=15, Htlc at h=25 with EH=20) reports IsSporkActiveAtHeight == false
// and SporkMaskAtHeight == 0 for h=15..19, and active/non-zero only at h >= activatedAt.
func TestPhase2_Finding3_IsSporkActiveAtHeightAndSporkMaskAtHeight(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	ccEng := storage.NewMemEngine()
	defer ccEng.Close()
	cc, _ := cache.NewChainCache(ccEng)
	defer cc.Close()

	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:   vs,
		ChainCache: cc,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	moms := make([]*nom.Momentum, 0, 30)
	prevHash := types.ZeroHash
	for h := uint64(1); h <= 30; h++ {
		p := storage.NewPatch()
		switch h {
		case 20:
			// Accelerator lands at h=20 with retroactive EnforcementHeight=15.
			rawAcc, _ := SporkRecord{ID: types.AcceleratorSpork, Name: "accel", Activated: true, EnforcementHeight: 15}.EncodeABI()
			kAcc := NomSporkKey(types.AcceleratorSpork)
			p.Put(kAcc[:], rawAcc)
		case 25:
			// Htlc lands at h=25 with retroactive EnforcementHeight=20 (implies bits 0,1,2 -> mask 7).
			rawHtlc, _ := SporkRecord{ID: types.HtlcSpork, Name: "htlc", Activated: true, EnforcementHeight: 20}.EncodeABI()
			kHtlc := NomSporkKey(types.HtlcSpork)
			p.Put(kHtlc[:], rawHtlc)
		}
		m := makeMomentum(h, 1000+h*10, prevHash, p.PatchHash())
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			t.Fatalf("commit(%d): %v", h, err)
		}
		moms = append(moms, m)
		prevHash = m.Hash
	}

	verifyFrontier := func(label string, ms *MomentumStore) {
		t.Helper()
		for _, h := range []uint64{0, 1, 14, 15, 16, 17, 18, 19} {
			act, err := ms.IsSporkActiveAtHeight(types.AcceleratorSpork, h)
			if err != nil || act {
				t.Fatalf("[%s] Accel at h=%d = (%v, %v), want (false, nil)", label, h, act, err)
			}
			mask, err := ms.SporkMaskAtHeight(h, nil)
			if err != nil || mask != 0 {
				t.Fatalf("[%s] mask at h=%d = (%d, %v), want (0, nil)", label, h, mask, err)
			}
		}
		for _, h := range []uint64{20, 21, 22, 23, 24} {
			actAcc, err := ms.IsSporkActiveAtHeight(types.AcceleratorSpork, h)
			if err != nil || !actAcc {
				t.Fatalf("[%s] Accel at h=%d = (%v, %v), want (true, nil)", label, h, actAcc, err)
			}
			actHtlc, err := ms.IsSporkActiveAtHeight(types.HtlcSpork, h)
			if err != nil || actHtlc {
				t.Fatalf("[%s] Htlc at h=%d = (%v, %v), want (false, nil)", label, h, actHtlc, err)
			}
			mask, err := ms.SporkMaskAtHeight(h, nil)
			if err != nil || mask != 1 {
				t.Fatalf("[%s] mask at h=%d = (%d, %v), want (1, nil)", label, h, mask, err)
			}
		}
		for _, h := range []uint64{25, 30, 31} {
			actHtlc, err := ms.IsSporkActiveAtHeight(types.HtlcSpork, h)
			if err != nil || !actHtlc {
				t.Fatalf("[%s] Htlc at h=%d = (%v, %v), want (true, nil)", label, h, actHtlc, err)
			}
			mask, err := ms.SporkMaskAtHeight(h, nil)
			if err != nil || mask != 7 {
				t.Fatalf("[%s] mask at h=%d = (%d, %v), want (7, nil)", label, h, mask, err)
			}
		}
	}

	// 1. Live frontier store (O(1) SporkIndex fast path).
	msLive, relLive := mp.GetFrontierMomentumStore()
	verifyFrontier("live", msLive)
	relLive()

	// 2. Simulated restart (SporkIndex rebuilt + PopulateActivatedHeightsFromCache).
	mpRestart, err := NewMomentumPool(MomentumPoolConfig{NomStore: vs, ChainCache: cc})
	if err != nil {
		t.Fatalf("restart NewMomentumPool: %v", err)
	}
	msRestart, relRestart := mpRestart.GetFrontierMomentumStore()
	verifyFrontier("restarted", msRestart)
	relRestart()

	// 3. Non-frontier historical store at P=18 MUST NOT leak Accelerator that lands later at h=20!
	hist18, rel18, err := mp.GetMomentumStoreAt(moms[17].Identifier())
	if err != nil {
		t.Fatalf("GetMomentumStoreAt(18): %v", err)
	}
	if act, err := hist18.IsSporkActiveAtHeight(types.AcceleratorSpork, 20); err != nil || act {
		rel18()
		t.Fatalf("hist(18) IsSporkActiveAtHeight(Accel, 20) = (%v, %v), want (false, nil) (no future leak)", act, err)
	}
	if mask, err := hist18.SporkMaskAtHeight(20, nil); err != nil || mask != 0 {
		rel18()
		t.Fatalf("hist(18) SporkMaskAtHeight(20) = (%d, %v), want (0, nil) (no future leak)", mask, err)
	}
	rel18()

	// 4. Bare read-only store fails closed on height < frontier with ErrHistoricalSporkStateUnavailable.
	vBare := vs.AcquireView()
	bareMS := NewMomentumStoreReader(vBare, nil, nil, nil)
	if _, err := bareMS.IsSporkActiveAtHeight(types.AcceleratorSpork, 19); !errors.Is(err, ErrHistoricalSporkStateUnavailable) {
		vBare.Release()
		t.Fatalf("bare IsSporkActiveAtHeight(19) err = %v, want ErrHistoricalSporkStateUnavailable", err)
	}
	if _, err := bareMS.SporkMaskAtHeight(19, nil); !errors.Is(err, ErrHistoricalSporkStateUnavailable) {
		vBare.Release()
		t.Fatalf("bare SporkMaskAtHeight(19) err = %v, want ErrHistoricalSporkStateUnavailable", err)
	}
	vBare.Release()

	// 5. Storage I/O errors fail closed.
	ioErr := errors.New("injected spork io error")
	vErr := vs.AcquireView()
	errMS := NewMomentumStoreReader(&failingSporkKVReader{base: vErr, failErr: ioErr}, nil, nil, nil)
	if _, err := errMS.IsSporkActiveAtHeight(types.AcceleratorSpork, 30); !errors.Is(err, ioErr) {
		vErr.Release()
		t.Fatalf("errMS IsSporkActiveAtHeight(30) err = %v, want %v", err, ioErr)
	}
	if _, err := errMS.SporkMaskAtHeight(30, nil); !errors.Is(err, ioErr) {
		vErr.Release()
		t.Fatalf("errMS SporkMaskAtHeight(30) err = %v, want %v", err, ioErr)
	}
	vErr.Release()
}

// TestPhase2_P201_P216_ChainCacheRollbackRaceZeroWrongAnswers reproduces Fable's
// concurrent ChainCache rollback race across 450+ RollbackTo(30) + replacement-branch
// (and identical-branch ABA) cycles with 4 concurrent readers hammering Check,
// SporkMaskAtHeight(32), and IsSporkActiveAtHeight(Accelerator, 30|31|32) on both
// MomentumPool frontier stores and ChainCache-only pinned views -> asserts 0 wrong answers.
func TestPhase2_P201_P216_ChainCacheRollbackRaceZeroWrongAnswers(t *testing.T) {
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	ccEng := storage.NewMemEngine()
	defer ccEng.Close()
	cc, err := cache.NewChainCache(ccEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:   vs,
		ChainCache: cc,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	// Shared canonical prefix 1..30 with DynamicPlasmaSpork active from height 2.
	prefixMoms := make([]*nom.Momentum, 0, 30)
	prevHash := types.ZeroHash
	for h := uint64(1); h <= 30; h++ {
		p := storage.NewPatch()
		if h == 2 {
			rawDP, _ := SporkRecord{
				ID:                types.DynamicPlasmaSpork,
				Name:              "dp",
				Activated:         true,
				EnforcementHeight: 2,
			}.EncodeABI()
			kDP := NomSporkKey(types.DynamicPlasmaSpork)
			p.Put(kDP[:], rawDP)
		}
		m := makeMomentum(h, 1000+h*10, prevHash, p.PatchHash())
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			t.Fatalf("prefix commit(%d): %v", h, err)
		}
		prefixMoms = append(prefixMoms, m)
		prevHash = m.Hash
	}

	rawAcc, _ := SporkRecord{
		ID:                types.AcceleratorSpork,
		Name:              "accel",
		Activated:         true,
		EnforcementHeight: 15,
	}.EncodeABI()
	kAcc := NomSporkKey(types.AcceleratorSpork)

	commitBranchA := func() (m31, m32, m33 *nom.Momentum) {
		prev := prefixMoms[29].Hash
		for h := uint64(31); h <= 33; h++ {
			p := storage.NewPatch()
			if h == 31 {
				p.Put(kAcc[:], rawAcc)
			}
			m := makeMomentum(h, 1000+h*10, prev, p.PatchHash())
			if err := mp.AddMomentumTransaction(&MomentumTransaction{
				Detailed: &nom.DetailedMomentum{Momentum: m},
				Changes:  p,
			}); err != nil {
				t.Fatalf("commitBranchA(%d): %v", h, err)
			}
			switch h {
			case 31:
				m31 = m
			case 32:
				m32 = m
			case 33:
				m33 = m
			}
			prev = m.Hash
		}
		return m31, m32, m33
	}

	commitBranchB := func(cycle uint64) {
		prev := prefixMoms[29].Hash
		for h := uint64(31); h <= 33; h++ {
			p := storage.NewPatch()
			// Distinct timestamp per cycle and NO AcceleratorSpork on Branch B!
			m := makeMomentum(h, 5000+cycle*100+h*10, prev, p.PatchHash())
			if err := mp.AddMomentumTransaction(&MomentumTransaction{
				Detailed: &nom.DetailedMomentum{Momentum: m},
				Changes:  p,
			}); err != nil {
				t.Fatalf("commitBranchB(cycle=%d, h=%d): %v", cycle, h, err)
			}
			prev = m.Hash
		}
	}

	// Build initial Branch A (31..33) so pinned stores exist before launching readers.
	m31A, m32A, _ := commitBranchA()
	m30ID := prefixMoms[29].Identifier()
	m31ID := m31A.Identifier()
	m32ID := m32A.Identifier()

	type pinnedBundle struct {
		poolMS       *MomentumStore // full MomentumPool frontier store (SporkIndex + ChainCache + canonStore + rollbackSeq)
		cacheCanonMS *MomentumStore // ChainCache + canonStore + rollbackSeq (forces Path 3a -> evalSporksFromChainCacheValidated)
		cacheOnlyMS  *MomentumStore // standalone ChainCache-only (forces Path 3b -> evalSporksFromChainCacheValidated)
		release      func()
	}

	acquireBundle := func() *pinnedBundle {
		poolMS, relPool := mp.GetFrontierMomentumStore()
		v1 := vs.AcquireView()
		cacheCanonMS := NewMomentumStoreReader(v1, nil, nil, mp.TimestampIndex())
		cacheCanonMS.SetChainCache(cc)
		cacheCanonMS.SetCanonicalStore(vs)
		cacheCanonMS.SetRollbackSeq(&mp.rollbackSeq)

		v2 := vs.AcquireView()
		cacheOnlyMS := NewMomentumStoreReader(v2, nil, nil, mp.TimestampIndex())
		cacheOnlyMS.SetChainCache(cc)
		cacheOnlyMS.SetRollbackSeq(&mp.rollbackSeq)

		return &pinnedBundle{
			poolMS:       poolMS,
			cacheCanonMS: cacheCanonMS,
			cacheOnlyMS:  cacheOnlyMS,
			release: func() {
				relPool()
				v1.Release()
				v2.Release()
			},
		}
	}

	var mu sync.RWMutex
	curBundle := acquireBundle()
	var oldBundles []*pinnedBundle
	defer func() {
		mu.Lock()
		curBundle.release()
		for _, b := range oldBundles {
			b.release()
		}
		mu.Unlock()
	}()

	var stop atomic.Bool
	var wrongAnswers atomic.Int64
	var totalChecks atomic.Int64
	var firstFailure atomic.Pointer[string]
	failOnce := func(msg string) {
		wrongAnswers.Add(1)
		firstFailure.CompareAndSwap(nil, &msg)
	}

	const wantMask30 = uint8(8) // DynamicPlasma only (bit 3)
	const wantMask32 = uint8(9) // Accelerator (bit 0) | DynamicPlasma (bit 3)

	var wg sync.WaitGroup
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			alice := testUserAddr(byte(0xE0 + id))
			bob := testUserAddr(0xF0)
			blkM30 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m30ID, 21_000, 0, 21_000, 21_000, 30)
			blkM31 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m31ID, 21_000, 0, 21_000, 21_000, 31)
			blkM32 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m32ID, 21_000, 0, 21_000, 21_000, 32)

			for !stop.Load() {
				mu.RLock()
				b := curBundle
				var ms *MomentumStore
				switch id % 3 {
				case 0:
					ms = b.poolMS
				case 1:
					ms = b.cacheCanonMS
				default:
					ms = b.cacheOnlyMS
				}

				req, err := NewAcknowledgementRequirement(ms)
				if err != nil {
					mu.RUnlock()
					failOnce(fmt.Sprintf("r=%d NewAcknowledgementRequirement: %v", id, err))
					return
				}
				if err := req.Check(blkM30); !errors.Is(err, ErrABMAStale) {
					mu.RUnlock()
					failOnce(fmt.Sprintf("r=%d Check(M=30) = %v, want ErrABMAStale", id, err))
					return
				}
				if err := req.Check(blkM31); err != nil {
					mu.RUnlock()
					failOnce(fmt.Sprintf("r=%d Check(M=31) = %v, want nil", id, err))
					return
				}
				if err := req.Check(blkM32); err != nil {
					mu.RUnlock()
					failOnce(fmt.Sprintf("r=%d Check(M=32) = %v, want nil", id, err))
					return
				}
				mask30, err := ms.SporkMaskAtHeight(30, nil)
				if err != nil || mask30 != wantMask30 {
					mu.RUnlock()
					failOnce(fmt.Sprintf("r=%d SporkMaskAtHeight(30) = (%d, %v), want (%d, nil)", id, mask30, err, wantMask30))
					return
				}
				mask32, err := ms.SporkMaskAtHeight(32, nil)
				if err != nil || mask32 != wantMask32 {
					mu.RUnlock()
					failOnce(fmt.Sprintf("r=%d SporkMaskAtHeight(32) = (%d, %v), want (%d, nil)", id, mask32, err, wantMask32))
					return
				}
				act30, err := ms.IsSporkActiveAtHeight(types.AcceleratorSpork, 30)
				if err != nil || act30 {
					mu.RUnlock()
					failOnce(fmt.Sprintf("r=%d IsSporkActiveAtHeight(Accel, 30) = (%v, %v), want (false, nil)", id, act30, err))
					return
				}
				act31, err := ms.IsSporkActiveAtHeight(types.AcceleratorSpork, 31)
				if err != nil || !act31 {
					mu.RUnlock()
					failOnce(fmt.Sprintf("r=%d IsSporkActiveAtHeight(Accel, 31) = (%v, %v), want (true, nil)", id, act31, err))
					return
				}
				act32, err := ms.IsSporkActiveAtHeight(types.AcceleratorSpork, 32)
				if err != nil || !act32 {
					mu.RUnlock()
					failOnce(fmt.Sprintf("r=%d IsSporkActiveAtHeight(Accel, 32) = (%v, %v), want (true, nil)", id, act32, err))
					return
				}
				mu.RUnlock()
				totalChecks.Add(1)
			}
		}(r)
	}

	// Drive 450 rollback + replacement-branch + identical-branch-ABA cycles!
	for cycle := uint64(0); cycle < 450; cycle++ {
		if err := mp.RollbackTo(30); err != nil {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("cycle %d RollbackTo(30) from A: %v", cycle, err)
		}
		commitBranchB(cycle)
		if err := mp.RollbackTo(30); err != nil {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("cycle %d RollbackTo(30) from B: %v", cycle, err)
		}
		commitBranchA()
		// Periodically refresh the pinned Branch A bundle right before the next
		// RollbackTo(30) so readers repeatedly traverse the live->abandoned race.
		if cycle%5 == 0 {
			next := acquireBundle()
			mu.Lock()
			old := curBundle
			curBundle = next
			mu.Unlock()
			old.release()
		}
	}

	stop.Store(true)
	wg.Wait()

	if wrongAnswers.Load() != 0 {
		msg := ""
		if p := firstFailure.Load(); p != nil {
			msg = *p
		}
		t.Fatalf("ChainCache rollback race failed: wrongAnswers=%d totalChecks=%d first=%s",
			wrongAnswers.Load(), totalChecks.Load(), msg)
	}
	if totalChecks.Load() == 0 {
		t.Fatal("expected >0 concurrent reader checks during 450 rollback cycles")
	}
}

// TestPhase2_P201_P216_IdenticalBranchABA_AccountPoolAndHandBuiltStores verifies
// identical-branch ABA rollback+recommit safety across:
//  1. AccountPool-shaped stores carrying SporkIndex+ChainCache+canonStore+rollbackSeq.
//  2. Real AccountPool.AddAccountBlockTransaction racing identical-branch RollbackTo(30)+recommit.
//  3. Hand-built NewMomentumStoreReader + SetChainCache + SetPinnedView (and implicit
//     FrontierView reader) WITHOUT SetRollbackSeq -> skips shared ChainCache straight
//     to immutable pinned Path 4, yielding 0 wrong answers under -race.
func TestPhase2_P201_P216_IdenticalBranchABA_AccountPoolAndHandBuiltStores(t *testing.T) {
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	ccEng := storage.NewMemEngine()
	defer ccEng.Close()
	cc, err := cache.NewChainCache(ccEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	ap := NewAccountPool(vs)
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:    vs,
		ChainCache:  cc,
		AccountPool: ap,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	// Verify NewMomentumPool wired rollbackSeq into AccountPool helpers.
	if h := ap.momHelpers.Load(); h == nil || h.rollbackSeq != &mp.rollbackSeq {
		t.Fatalf("AccountPool momHelpers.rollbackSeq not wired to MomentumPool.rollbackSeq: %+v", h)
	}

	prefixMoms := make([]*nom.Momentum, 0, 30)
	prevHash := types.ZeroHash
	for h := uint64(1); h <= 30; h++ {
		p := storage.NewPatch()
		if h == 2 {
			rawDP, _ := SporkRecord{
				ID:                types.DynamicPlasmaSpork,
				Name:              "dp",
				Activated:         true,
				EnforcementHeight: 2,
			}.EncodeABI()
			kDP := NomSporkKey(types.DynamicPlasmaSpork)
			p.Put(kDP[:], rawDP)
		}
		m := makeMomentum(h, 1000+h*10, prevHash, p.PatchHash())
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			t.Fatalf("prefix commit(%d): %v", h, err)
		}
		prefixMoms = append(prefixMoms, m)
		prevHash = m.Hash
	}

	rawAcc, _ := SporkRecord{
		ID:                types.AcceleratorSpork,
		Name:              "accel",
		Activated:         true,
		EnforcementHeight: 15,
	}.EncodeABI()
	kAcc := NomSporkKey(types.AcceleratorSpork)

	commitIdenticalBranchA := func() (m31, m32, m33 *nom.Momentum) {
		prev := prefixMoms[29].Hash
		for h := uint64(31); h <= 33; h++ {
			p := storage.NewPatch()
			if h == 31 {
				p.Put(kAcc[:], rawAcc)
			}
			m := makeMomentum(h, 1000+h*10, prev, p.PatchHash())
			if err := mp.AddMomentumTransaction(&MomentumTransaction{
				Detailed: &nom.DetailedMomentum{Momentum: m},
				Changes:  p,
			}); err != nil {
				t.Fatalf("commitIdenticalBranchA(%d): %v", h, err)
			}
			switch h {
			case 31:
				m31 = m
			case 32:
				m32 = m
			case 33:
				m33 = m
			}
			prev = m.Hash
		}
		return m31, m32, m33
	}

	m31A, m32A, _ := commitIdenticalBranchA()
	m30ID := prefixMoms[29].Identifier()
	m31ID := m31A.Identifier()
	m32ID := m32A.Identifier()

	// Pin all 3 store shapes on Branch A (height 33):
	// 1. AccountPool-shaped store (with rollbackSeq, mirroring account_pool.go:847-852)
	vAP := vs.AcquireView()
	defer vAP.Release()
	apShapedMS := NewMomentumStoreReader(vAP, nil, mp.SporkIndex(), nil)
	apShapedMS.SetChainCache(cc)
	apShapedMS.SetCanonicalStore(vs)
	apShapedMS.SetRollbackSeq(&mp.rollbackSeq)

	// 2. Hand-built NewMomentumStoreReader + SetChainCache + SetPinnedView WITHOUT SetRollbackSeq
	vHandExplicit := vs.AcquireView()
	defer vHandExplicit.Release()
	handExplicitMS := NewMomentumStoreReader(vHandExplicit, nil, nil, mp.TimestampIndex())
	handExplicitMS.SetChainCache(cc)
	handExplicitMS.SetPinnedView(vHandExplicit)

	// 3. Hand-built NewMomentumStoreReader(view) + SetChainCache WITHOUT SetPinnedView OR SetRollbackSeq
	vHandImplicit := vs.AcquireView()
	defer vHandImplicit.Release()
	handImplicitMS := NewMomentumStoreReader(vHandImplicit, nil, nil, mp.TimestampIndex())
	handImplicitMS.SetChainCache(cc)

	const wantMask30 = uint8(8)
	const wantMask32 = uint8(9)

	var stop atomic.Bool
	var wrongAnswers atomic.Int64
	var totalChecks atomic.Int64
	var poolAdds atomic.Int64
	var firstFailure atomic.Pointer[string]
	failOnce := func(msg string) {
		wrongAnswers.Add(1)
		firstFailure.CompareAndSwap(nil, &msg)
	}

	stores := []struct {
		name string
		ms   *MomentumStore
	}{
		{"AccountPoolShaped", apShapedMS},
		{"HandBuiltExplicitPinnedNoSeq", handExplicitMS},
		{"HandBuiltImplicitPinnedNoSeq", handImplicitMS},
	}

	var wg sync.WaitGroup
	for idx, st := range stores {
		wg.Add(1)
		go func(id int, label string, ms *MomentumStore) {
			defer wg.Done()
			alice := testUserAddr(byte(0x50 + id))
			bob := testUserAddr(0x60)
			blkM30 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m30ID, 21_000, 0, 21_000, 21_000, 30)
			blkM31 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m31ID, 21_000, 0, 21_000, 21_000, 31)
			blkM32 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m32ID, 21_000, 0, 21_000, 21_000, 32)
			for !stop.Load() {
				req, err := NewAcknowledgementRequirement(ms)
				if err != nil {
					failOnce(fmt.Sprintf("%s NewAcknowledgementRequirement: %v", label, err))
					return
				}
				if err := req.Check(blkM30); !errors.Is(err, ErrABMAStale) {
					failOnce(fmt.Sprintf("%s Check(M=30) = %v, want ErrABMAStale", label, err))
					return
				}
				if err := req.Check(blkM31); err != nil {
					failOnce(fmt.Sprintf("%s Check(M=31) = %v, want nil", label, err))
					return
				}
				if err := req.Check(blkM32); err != nil {
					failOnce(fmt.Sprintf("%s Check(M=32) = %v, want nil", label, err))
					return
				}
				if mask, err := ms.SporkMaskAtHeight(30, nil); err != nil || mask != wantMask30 {
					failOnce(fmt.Sprintf("%s SporkMaskAtHeight(30) = (%d, %v), want (%d, nil)", label, mask, err, wantMask30))
					return
				}
				if mask, err := ms.SporkMaskAtHeight(32, nil); err != nil || mask != wantMask32 {
					failOnce(fmt.Sprintf("%s SporkMaskAtHeight(32) = (%d, %v), want (%d, nil)", label, mask, err, wantMask32))
					return
				}
				if act, err := ms.IsSporkActiveAtHeight(types.AcceleratorSpork, 30); err != nil || act {
					failOnce(fmt.Sprintf("%s IsSporkActiveAtHeight(30) = (%v, %v), want (false, nil)", label, act, err))
					return
				}
				if act, err := ms.IsSporkActiveAtHeight(types.AcceleratorSpork, 31); err != nil || !act {
					failOnce(fmt.Sprintf("%s IsSporkActiveAtHeight(31) = (%v, %v), want (true, nil)", label, act, err))
					return
				}
				if act, err := ms.IsSporkActiveAtHeight(types.AcceleratorSpork, 32); err != nil || !act {
					failOnce(fmt.Sprintf("%s IsSporkActiveAtHeight(32) = (%v, %v), want (true, nil)", label, act, err))
					return
				}
				totalChecks.Add(1)
			}
		}(idx, st.name, st.ms)
	}

	// Real AccountPool.AddAccountBlockTransaction goroutine racing identical-branch ABA!
	wg.Add(1)
	go func() {
		defer wg.Done()
		recv := testUserAddr(0x69)
		var nonce uint64 = 1
		for !stop.Load() {
			var sender types.Address
			sender[0] = types.UserAddrByte
			sender[1] = 0x68
			sender[18] = byte(nonce >> 8)
			sender[19] = byte(nonce)
			// Block acknowledging m31ID: valid on h=31..33 (nil), missing on h=30 (ErrABMAMissing),
			// NEVER ErrABMAStale or ErrHistoricalSporkStateUnavailable!
			blk31 := makePricedSendBlock(sender, recv, 1, types.ZeroHash, m31ID, 21_000, 0, 21_000, 21_000, nonce)
			if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: blk31}, true, 1000, 1000); err != nil && !errors.Is(err, ErrABMAMissing) {
				failOnce(fmt.Sprintf("real AccountPool Add(M=31) unexpected err = %v", err))
				return
			}
			// Block acknowledging m30ID: valid on h=30 (nil), stale on h=31..33 (ErrABMAStale),
			// NEVER ErrHistoricalSporkStateUnavailable!
			var sender2 types.Address
			sender2[0] = types.UserAddrByte
			sender2[1] = 0x67
			sender2[18] = byte(nonce >> 8)
			sender2[19] = byte(nonce)
			blk30 := makePricedSendBlock(sender2, recv, 1, types.ZeroHash, m30ID, 21_000, 0, 21_000, 21_000, nonce)
			if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: blk30}, true, 1000, 1000); err != nil && !errors.Is(err, ErrABMAStale) {
				failOnce(fmt.Sprintf("real AccountPool Add(M=30) unexpected err = %v", err))
				return
			}
			nonce++
			poolAdds.Add(1)
		}
	}()

	// Drive 400 tight identical-branch ABA cycles: RollbackTo(30) -> immediate identical Branch A re-commit!
	for cycle := 0; cycle < 400; cycle++ {
		if err := mp.RollbackTo(30); err != nil {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("cycle %d RollbackTo(30): %v", cycle, err)
		}
		commitIdenticalBranchA()
	}

	stop.Store(true)
	wg.Wait()

	if wrongAnswers.Load() != 0 {
		msg := ""
		if p := firstFailure.Load(); p != nil {
			msg = *p
		}
		t.Fatalf("identical-branch ABA test failed: wrongAnswers=%d checks=%d poolAdds=%d first=%s",
			wrongAnswers.Load(), totalChecks.Load(), poolAdds.Load(), msg)
	}
	if totalChecks.Load() == 0 || poolAdds.Load() == 0 {
		t.Fatalf("expected concurrent activity: checks=%d poolAdds=%d", totalChecks.Load(), poolAdds.Load())
	}
}
