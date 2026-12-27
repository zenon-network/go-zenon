package chain

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func testUserAddr(tag byte) types.Address {
	var a types.Address
	a[0] = types.UserAddrByte
	a[19] = tag
	return a
}

func testHash(tag byte) types.Hash {
	var h types.Hash
	h[0] = tag
	h[31] = tag ^ 0x5a
	return h
}

func makeSporkPatch(recs ...SporkRecord) (*storage.Patch, error) {
	p := storage.NewPatch()
	for _, rec := range recs {
		raw, err := rec.EncodeABI()
		if err != nil {
			return nil, err
		}
		k := NomSporkKey(rec.ID)
		p.Put(k[:], raw)
	}
	return p, nil
}

func makeMomentum(height, ts uint64, prev types.Hash, changesHash types.Hash) *nom.Momentum {
	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    prev,
		Height:          height,
		TimestampUnix:   ts,
		ChangesHash:     changesHash,
	}
	m.Hash = m.ComputeHash()
	return m
}

func makeSendBlock(from, to types.Address, height uint64, prev types.Hash, ma types.HashHeight, zts types.ZenonTokenStandard, amt uint64) *nom.AccountBlock {
	bt := nom.BlockTypeUserSend
	if types.IsEmbeddedAddress(from) {
		bt = nom.BlockTypeContractSend
	}
	b := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            bt,
		PreviousHash:         prev,
		Height:               height,
		MomentumAcknowledged: ma,
		Address:              from,
		ToAddress:            to,
		Amount:               common.FromUint64(amt),
		TokenStandard:        zts,
	}
	b.Hash = b.ComputeHash()
	return b
}

func makeReceiveBlock(addr types.Address, height uint64, prev types.Hash, ma types.HashHeight, fromHash types.Hash) *nom.AccountBlock {
	bt := nom.BlockTypeUserReceive
	if types.IsEmbeddedAddress(addr) {
		bt = nom.BlockTypeContractReceive
	}
	b := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            bt,
		PreviousHash:         prev,
		Height:               height,
		MomentumAcknowledged: ma,
		Address:              addr,
		FromBlockHash:        fromHash,
	}
	b.Hash = b.ComputeHash()
	return b
}

// -----------------------------------------------------------------------------
// 1. SporkIndex Tests
// -----------------------------------------------------------------------------

func TestSporkIndexImplementedRegistryAndABI(t *testing.T) {
	list := ImplementedSporks()
	if len(list) != 8 {
		t.Fatalf("ImplementedSporks len = %d, want 8", len(list))
	}
	m := ImplementedSporksMap()
	if len(m) != 8 {
		t.Fatalf("ImplementedSporksMap len = %d, want 8", len(m))
	}
	for _, id := range list {
		if !m[id] {
			t.Fatalf("missing spork %s from ImplementedSporksMap", id)
		}
	}
	// Mutating returned slice/map must not mutate package state.
	list[0] = types.ZeroHash
	delete(m, types.DynamicPlasmaSpork)
	if !ImplementedSporksMap()[types.DynamicPlasmaSpork] {
		t.Fatal("mutating returned ImplementedSporksMap affected subsequent call")
	}

	params := common.AlphanetParams()
	pm := ImplementedSporksMapFromParams(params)
	if len(pm) != 8 || !pm[types.EpochRewardTermsSpork] {
		t.Fatalf("ImplementedSporksMapFromParams incomplete: len=%d", len(pm))
	}

	// ABI encode/decode round-trip (including raw non-UTF8 bytes per Quirk 4).
	rec := SporkRecord{
		ID:                types.DynamicPlasmaSpork,
		Name:              "dynamic-plasma",
		Description:       "enables dynamic plasma\xff\xfe",
		Activated:         true,
		EnforcementHeight: 42,
	}
	raw, err := rec.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI: %v", err)
	}
	got, err := DecodeSporkRecord(raw)
	if err != nil {
		t.Fatalf("DecodeSporkRecord: %v", err)
	}
	if got != rec {
		t.Fatalf("DecodeSporkRecord = %+v, want %+v", got, rec)
	}
	if _, err := DecodeSporkRecord(nil); !errors.Is(err, ErrInvalidSporkRecord) {
		t.Fatalf("DecodeSporkRecord(nil) err = %v, want ErrInvalidSporkRecord", err)
	}
	if _, err := DecodeSporkRecord([]byte{1, 2, 3}); !errors.Is(err, ErrInvalidSporkRecord) {
		t.Fatalf("DecodeSporkRecord(short) err = %v, want ErrInvalidSporkRecord", err)
	}
}

func TestSporkIndexHeightOneFalseDownwardClosureRollbackAndUnknown(t *testing.T) {
	idx := NewSporkIndex(common.AlphanetParams())

	// Even if a record had EnforcementHeight == 1, height <= 1 MUST return false/0!
	p1, err := makeSporkPatch(SporkRecord{
		ID:                types.HtlcSpork,
		Name:              "htlc-spork",
		Description:       "htlc",
		Activated:         true,
		EnforcementHeight: 1,
	})
	if err != nil {
		t.Fatalf("makeSporkPatch: %v", err)
	}
	if err := idx.ApplyPatch(1, p1); err != nil {
		t.Fatalf("ApplyPatch(1): %v", err)
	}
	if idx.IsSporkActiveAt(0, types.HtlcSpork) || idx.IsSporkActiveAt(1, types.HtlcSpork) {
		t.Fatal("spork MUST NEVER be active at height <= 1")
	}
	if mask := idx.SporkMaskAt(1); mask != 0 {
		t.Fatalf("SporkMaskAt(1) = %d, want 0", mask)
	}
	if enforced := idx.EnforcedSporksAt(1); len(enforced) != 0 {
		t.Fatalf("EnforcedSporksAt(1) = %v, want empty", enforced)
	}

	// At height 2, HtlcSpork (bit 2 = 4) enforces downward closure: 4 -> |=2 -> |=1 => 7!
	if !idx.IsSporkActiveAt(2, types.HtlcSpork) {
		t.Fatal("HtlcSpork should be active at height 2")
	}
	if mask := idx.SporkMaskAt(2); mask != 7 {
		t.Fatalf("SporkMaskAt(2) with only HtlcSpork = %d, want 7 (downward closure)", mask)
	}

	// Verify downward closure of BridgeAndLiquiditySpork (2 -> 3) and independence of DP (8) and PTLC (16).
	idx2 := NewSporkIndex(nil)
	pBridge, _ := makeSporkPatch(SporkRecord{
		ID: types.BridgeAndLiquiditySpork, Name: "bridge", Activated: true, EnforcementHeight: 10,
	})
	if err := idx2.ApplyPatch(4, pBridge); err != nil {
		t.Fatalf("ApplyPatch bridge: %v", err)
	}
	if got := idx2.SporkMaskAt(9); got != 0 {
		t.Fatalf("mask at 9 = %d, want 0", got)
	}
	if got := idx2.SporkMaskAt(10); got != 3 {
		t.Fatalf("mask at 10 (BridgeAndLiquidity only) = %d, want 3", got)
	}

	idx3 := NewSporkIndex(nil)
	pDP, _ := makeSporkPatch(
		SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 5},
		SporkRecord{ID: types.PtlcSpork, Name: "ptlc", Activated: true, EnforcementHeight: 8},
	)
	if err := idx3.ApplyPatch(2, pDP); err != nil {
		t.Fatalf("ApplyPatch dp/ptlc: %v", err)
	}
	if got := idx3.SporkMaskAt(5); got != 8 {
		t.Fatalf("mask at 5 (DP only) = %d, want 8", got)
	}
	if got := idx3.SporkMaskAt(8); got != 24 {
		t.Fatalf("mask at 8 (DP+PTLC) = %d, want 24", got)
	}

	// Unknown spork handling & rollback.
	unknownID := testHash(0xee)
	pCreateUnknown, _ := makeSporkPatch(SporkRecord{
		ID: unknownID, Name: "future", Description: "unknown", Activated: false, EnforcementHeight: 0,
	})
	if err := idx.ApplyPatch(5, pCreateUnknown); err != nil {
		t.Fatalf("ApplyPatch(5): %v", err)
	}
	if ok, bad := idx.GotAllActiveSporksImplemented(100); !ok || bad != types.ZeroHash {
		t.Fatalf("unactivated unknown spork should pass: ok=%v bad=%s", ok, bad)
	}

	pActivateUnknown, _ := makeSporkPatch(SporkRecord{
		ID: unknownID, Name: "future", Description: "unknown", Activated: true, EnforcementHeight: 16,
	})
	if err := idx.ApplyPatch(10, pActivateUnknown); err != nil {
		t.Fatalf("ApplyPatch(10): %v", err)
	}
	if ok, _ := idx.GotAllActiveSporksImplemented(15); !ok {
		t.Fatal("unknown spork should not fail before enforcement height 16")
	}
	if ok, bad := idx.GotAllActiveSporksImplemented(16); ok || bad != unknownID {
		t.Fatalf("GotAllActiveSporksImplemented(16) = (%v, %s), want (false, %s)", ok, bad, unknownID)
	}

	// Custom injected implemented map accepts unknownID without touching global state!
	customImpl := ImplementedSporksMap()
	customImpl[unknownID] = true
	customIdx := NewSporkIndexWithImplemented(customImpl)
	if err := customIdx.ApplyPatch(10, pActivateUnknown); err != nil {
		t.Fatalf("customIdx.ApplyPatch: %v", err)
	}
	if ok, bad := customIdx.GotAllActiveSporksImplemented(16); !ok || bad != types.ZeroHash {
		t.Fatalf("custom implemented spork rejected: ok=%v bad=%s", ok, bad)
	}

	// Corrupt patch with mismatched ID leaves index strictly unchanged.
	badPatch := storage.NewPatch()
	rawWrong, _ := SporkRecord{ID: types.AcceleratorSpork, Name: "wrong"}.EncodeABI()
	kMismatch := NomSporkKey(types.DynamicPlasmaSpork)
	badPatch.Put(kMismatch[:], rawWrong)
	if err := idx.ApplyPatch(11, badPatch); !errors.Is(err, ErrInvalidSporkRecord) {
		t.Fatalf("mismatched key/payload err = %v, want ErrInvalidSporkRecord", err)
	}
	if idx.Height() != 10 {
		t.Fatalf("index height mutated on error: got %d, want 10", idx.Height())
	}

	// RollbackTo(7) unwinds activation at height 10 while keeping creation at height 5!
	if err := idx.RollbackTo(7); err != nil {
		t.Fatalf("RollbackTo(7): %v", err)
	}
	if idx.Height() != 7 {
		t.Fatalf("Height after RollbackTo(7) = %d, want 7", idx.Height())
	}
	rec, found := idx.GetSpork(unknownID)
	if !found || rec.Activated || rec.EnforcementHeight != 0 {
		t.Fatalf("after RollbackTo(7), unknown spork = (%+v, %v), want unactivated", rec, found)
	}
	if ok, _ := idx.GotAllActiveSporksImplemented(16); !ok {
		t.Fatal("after RollbackTo(7), unknown spork should no longer fail check")
	}

	// RollbackTo(3) unwinds creation at height 5 completely.
	if err := idx.RollbackTo(3); err != nil {
		t.Fatalf("RollbackTo(3): %v", err)
	}
	if _, found := idx.GetSpork(unknownID); found {
		t.Fatal("unknown spork should be removed after RollbackTo(3)")
	}
}

func TestSporkIndexRebuildFromStoreAndConcurrency(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	p1, err := makeSporkPatch(
		SporkRecord{ID: types.AcceleratorSpork, Name: "accel", Activated: true, EnforcementHeight: 2},
		SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 5},
	)
	if err != nil {
		t.Fatalf("makeSporkPatch: %v", err)
	}
	if err := vs.Add(1, testHash(1), p1); err != nil {
		t.Fatalf("vs.Add(1): %v", err)
	}
	for h := uint64(2); h <= 5; h++ {
		if err := vs.Add(h, testHash(byte(h)), storage.NewPatch()); err != nil {
			t.Fatalf("vs.Add(%d): %v", h, err)
		}
	}

	view := vs.AcquireView()
	defer view.Release()

	idx := NewSporkIndex(nil)
	if err := idx.RebuildFromStore(view); err != nil {
		t.Fatalf("RebuildFromStore: %v", err)
	}
	if idx.Height() != 5 {
		t.Fatalf("rebuilt height = %d, want 5", idx.Height())
	}
	if idx.SporkMaskAt(5) != (1 | 8) {
		t.Fatalf("rebuilt mask at 5 = %d, want 9", idx.SporkMaskAt(5))
	}

	// Concurrent lock-free readers vs writer ApplyPatch/RollbackTo under -race.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = idx.IsSporkActiveAt(10, types.DynamicPlasmaSpork)
					_ = idx.SporkMaskAt(10)
					_ = idx.EnforcedSporksAt(10)
					_, _ = idx.GotAllActiveSporksImplemented(10)
					_ = idx.AllSporks()
				}
			}
		}()
	}

	for iter := uint64(0); iter < 50; iter++ {
		h := 6 + iter
		p, _ := makeSporkPatch(SporkRecord{
			ID:                types.PtlcSpork,
			Name:              "ptlc",
			Activated:         true,
			EnforcementHeight: h + 6,
		})
		if err := idx.ApplyPatch(h, p); err != nil {
			t.Fatalf("concurrent ApplyPatch(%d): %v", h, err)
		}
		if err := idx.RollbackTo(5); err != nil {
			t.Fatalf("concurrent RollbackTo(5): %v", err)
		}
	}
	close(stop)
	wg.Wait()
}

// -----------------------------------------------------------------------------
// 2. TimestampIndex Tests
// -----------------------------------------------------------------------------

func TestTimestampIndexStrictLessAndRebuild(t *testing.T) {
	ti := NewTimestampIndex()
	if _, ok := ti.GetHeightBeforeTime(1000, 10); ok {
		t.Fatal("empty TimestampIndex must return (_, false)")
	}

	// Non-contiguous append rejected.
	if err := ti.Append(2, 100); !errors.Is(err, ErrInvalidHeight) {
		t.Fatalf("Append(2) on empty err = %v, want ErrInvalidHeight", err)
	}

	times := []uint64{100, 110, 120, 130, 140}
	for i, ts := range times {
		if err := ti.Append(uint64(i+1), ts); err != nil {
			t.Fatalf("Append(%d, %d): %v", i+1, ts, err)
		}
	}
	if err := ti.Append(6, 135); !errors.Is(err, ErrTimestampNotMonotonic) {
		t.Fatalf("decreasing timestamp err = %v, want ErrTimestampNotMonotonic", err)
	}

	cases := []struct {
		target uint64
		maxH   uint64
		wantH  uint64
		wantOK bool
	}{
		{99, 5, 0, false},
		{100, 5, 0, false}, // STRICT < 100, NOT <=!
		{101, 5, 1, true},
		{110, 5, 1, true}, // STRICT < 110 -> height 1 (ts=100), NOT height 2 (ts=110)!
		{111, 5, 2, true},
		{140, 5, 4, true}, // STRICT < 140 -> height 4 (ts=130)
		{141, 5, 5, true},
		{141, 3, 3, true}, // clamped by maxHeight=3
		{141, 0, 0, false},
		{1000, 99, 5, true},
	}
	for _, tc := range cases {
		gotH, gotOK := ti.GetHeightBeforeTime(tc.target, tc.maxH)
		if gotH != tc.wantH || gotOK != tc.wantOK {
			t.Fatalf("GetHeightBeforeTime(%d, %d) = (%d, %v), want (%d, %v)",
				tc.target, tc.maxH, gotH, gotOK, tc.wantH, tc.wantOK)
		}
	}

	ti.TruncateTo(3)
	if ti.Height() != 3 {
		t.Fatalf("Height after TruncateTo(3) = %d, want 3", ti.Height())
	}
	if h, ok := ti.GetHeightBeforeTime(1000, 5); !ok || h != 3 {
		t.Fatalf("after truncate, GetHeightBeforeTime = (%d, %v), want (3, true)", h, ok)
	}

	// RebuildFromReader + concurrent reads under -race.
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	prev := types.ZeroHash
	for h := uint64(1); h <= 5; h++ {
		m := makeMomentum(h, 1000+h*10, prev, types.ZeroHash)
		prev = m.Hash
		ov := storage.NewFlatOverlay(nil, nil, nil)
		ms := NewMomentumStoreOverlay(ov, nil, nil)
		if err := ms.SetFrontier(m); err != nil {
			t.Fatalf("SetFrontier(%d): %v", h, err)
		}
		if err := vs.Add(h, m.Hash, ms.FullChanges()); err != nil {
			t.Fatalf("vs.Add(%d): %v", h, err)
		}
	}

	view := vs.AcquireView()
	defer view.Release()
	rebuilt := NewTimestampIndex()
	if err := rebuilt.RebuildFromReader(view, 5); err != nil {
		t.Fatalf("RebuildFromReader: %v", err)
	}
	if rebuilt.Height() != 5 {
		t.Fatalf("rebuilt height = %d, want 5", rebuilt.Height())
	}

	// Compare MomentumStore.GetMomentumBeforeTime WITH TimestampIndex vs WITHOUT TimestampIndex!
	msRAM := NewMomentumStoreReader(view, nil, nil, rebuilt)
	msDisk := NewMomentumStoreReader(view, nil, nil, nil)
	for _, queryTs := range []uint64{1000, 1010, 1011, 1020, 1030, 1049, 1050, 1051, 2000} {
		mRAM, err1 := msRAM.GetMomentumBeforeTime(queryTs)
		mDisk, err2 := msDisk.GetMomentumBeforeTime(queryTs)
		if err1 != nil || err2 != nil {
			t.Fatalf("queryTs=%d errs: ram=%v disk=%v", queryTs, err1, err2)
		}
		if (mRAM == nil) != (mDisk == nil) || (mRAM != nil && mRAM.Hash != mDisk.Hash) {
			t.Fatalf("queryTs=%d RAM=%v != Disk=%v", queryTs, mRAM, mDisk)
		}
		if mRAM != nil && mRAM.TimestampUnix >= queryTs {
			t.Fatalf("queryTs=%d returned non-strict momentum ts=%d", queryTs, mRAM.TimestampUnix)
		}
	}
}

// -----------------------------------------------------------------------------
// 3. AccountStore Tests (Exact Prefixes, 32B Zero Padding, 8B Markers, ChangesHash)
// -----------------------------------------------------------------------------

func TestAccountStoreEncodingsAndChangesHash(t *testing.T) {
	alice := testUserAddr(1)
	bob := testUserAddr(2)
	ov := storage.NewFlatOverlay(nil, nil, nil)
	as := NewAccountStoreOverlay(alice, ov)

	// 1. Balance encoding: 32B BE left-padded; zero writes 32 zero bytes, NEVER deletes!
	if err := as.AddBalance(types.ZnnTokenStandard, common.FromUint64(500)); err != nil {
		t.Fatalf("AddBalance: %v", err)
	}
	if err := as.SubBalance(types.ZnnTokenStandard, common.FromUint64(501)); !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("overspend err = %v, want ErrInsufficientBalance", err)
	}
	if err := as.SubBalance(types.ZnnTokenStandard, common.FromUint64(500)); err != nil {
		t.Fatalf("SubBalance to 0: %v", err)
	}
	var znnKey [1 + types.ZTSSize]byte
	znnKey[0] = PrefixAccountBalance
	copy(znnKey[1:], types.ZnnTokenStandard[:])
	rawBal, ok, err := ov.Get(znnKey[:])
	if err != nil || !ok {
		t.Fatalf("zero balance key MUST remain present (not deleted!): ok=%v err=%v", ok, err)
	}
	if len(rawBal) != 32 || !bytes.Equal(rawBal, make([]byte, 32)) {
		t.Fatalf("zero balance raw bytes = len %d (%x), want 32 zero bytes", len(rawBal), rawBal)
	}
	if err := as.AddBalance(types.QsrTokenStandard, common.FromUint64(1234)); err != nil {
		t.Fatalf("AddBalance QSR: %v", err)
	}
	balMap, err := as.GetBalanceMap()
	if err != nil {
		t.Fatalf("GetBalanceMap: %v", err)
	}
	if !balMap[types.ZnnTokenStandard].IsZero() || balMap[types.QsrTokenStandard] != common.FromUint64(1234) {
		t.Fatalf("GetBalanceMap mismatch: %+v", balMap)
	}

	// 2. ChainPlasma: [0x05] -> 32B BE padded.
	if err := as.AddChainPlasma(21_000); err != nil {
		t.Fatalf("AddChainPlasma: %v", err)
	}
	if err := as.AddChainPlasma(52_500); err != nil {
		t.Fatalf("AddChainPlasma 2: %v", err)
	}
	cp, err := as.ChainPlasma()
	if err != nil || cp != common.FromUint64(73_500) {
		t.Fatalf("ChainPlasma = %s (%v), want 73500", cp.String(), err)
	}
	rawCP, ok, _ := ov.Get([]byte{KeyAccountChainPlasma})
	if !ok || len(rawCP) != 32 {
		t.Fatalf("raw ChainPlasma len = %d (ok=%v), want 32", len(rawCP), ok)
	}

	// 3. MarkAsReceived: [0x06] || sendHash -> exact 8B be_u64(1).
	sendH := testHash(0xaa)
	if rec, _ := as.IsReceived(sendH); rec {
		t.Fatal("IsReceived should be false before MarkAsReceived")
	}
	if err := as.MarkAsReceived(sendH); err != nil {
		t.Fatalf("MarkAsReceived: %v", err)
	}
	if rec, err := as.IsReceived(sendH); err != nil || !rec {
		t.Fatalf("IsReceived after mark = (%v, %v), want (true, nil)", rec, err)
	}
	var recKey [1 + types.HashSize]byte
	recKey[0] = PrefixAccountReceivedBlock
	copy(recKey[1:], sendH[:])
	rawRec, ok, _ := ov.Get(recKey[:])
	if !ok || !bytes.Equal(rawRec, []byte{0, 0, 0, 0, 0, 0, 0, 1}) {
		t.Fatalf("MarkAsReceived raw = %x (ok=%v), want 8B be_u64(1)", rawRec, ok)
	}

	// 4. Contract storage [0x04] || key + NewStorageIter prefix stripping.
	if err := as.SetStorage([]byte{0x01, 0x0a}, []byte("alpha")); err != nil {
		t.Fatalf("SetStorage: %v", err)
	}
	if err := as.SetStorage([]byte{0x01, 0x0b}, []byte("beta")); err != nil {
		t.Fatalf("SetStorage: %v", err)
	}
	if err := as.SetStorage([]byte{0x02, 0x01}, []byte("gamma")); err != nil {
		t.Fatalf("SetStorage: %v", err)
	}
	if err := as.DeleteStorage([]byte{0x01, 0x0b}); err != nil {
		t.Fatalf("DeleteStorage: %v", err)
	}
	it, err := as.NewStorageIter([]byte{0x01})
	if err != nil {
		t.Fatalf("NewStorageIter: %v", err)
	}
	var keys [][]byte
	for ok := it.First(); ok; ok = it.Next() {
		keys = append(keys, append([]byte(nil), it.Key()...))
	}
	_ = it.Close()
	if len(keys) != 1 || !bytes.Equal(keys[0], []byte{0x01, 0x0a}) {
		t.Fatalf("NewStorageIter([0x01]) keys = %x, want [[010a]]", keys)
	}

	// 5. AccountChangesHash MUST be identical before & after SetFrontier (excluding [0x00]/[0x01]/[0x02])!
	hashBefore := AccountChangesHash(ov)
	b1 := makeSendBlock(alice, bob, 1, types.ZeroHash, types.HashHeight{Hash: testHash(1), Height: 1}, types.ZnnTokenStandard, 500)
	b1.ChangesHash = hashBefore
	if err := as.SetFrontier(b1); err != nil {
		t.Fatalf("SetFrontier(b1): %v", err)
	}
	hashAfter := AccountChangesHash(ov)
	if hashBefore != hashAfter {
		t.Fatalf("AccountChangesHash changed after SetFrontier: before=%s after=%s", hashBefore, hashAfter)
	}
	// Full ov.Changes() DOES include [0x00], [0x01]||hash, [0x02]||height.
	if ov.Changes().Len() != AccountChanges(ov).Len()+3 {
		t.Fatalf("full changes len=%d, want AccountChanges(%d)+3", ov.Changes().Len(), AccountChanges(ov).Len())
	}

	b2 := makeSendBlock(alice, bob, 2, b1.Hash, types.HashHeight{Hash: testHash(2), Height: 2}, types.QsrTokenStandard, 10)
	if err := as.SetFrontier(b2); err != nil {
		t.Fatalf("SetFrontier(b2): %v", err)
	}
	fr, err := as.Frontier()
	if err != nil || fr == nil || fr.Hash != b2.Hash || fr.Height != 2 {
		t.Fatalf("Frontier = %+v (%v), want b2", fr, err)
	}
	gotB1, err := as.ByHash(b1.Hash)
	if err != nil || gotB1 == nil || gotB1.Height != 1 {
		t.Fatalf("ByHash(b1) = %+v (%v)", gotB1, err)
	}
	more, err := as.MoreByHeight(1, 5)
	if err != nil || len(more) != 2 || more[0].Height != 1 || more[1].Height != 2 {
		t.Fatalf("MoreByHeight(1, 5) = len %d (%v)", len(more), err)
	}

	// Read-only enforcement.
	ro := NewAccountStoreReader(alice, nil, nil, nil)
	if err := ro.SetBalance(types.ZnnTokenStandard, common.FromUint64(1)); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only SetBalance err = %v, want ErrReadOnly", err)
	}
}

// -----------------------------------------------------------------------------
// 4. Mailbox & Embedded FIFO Sequencer Tests
// -----------------------------------------------------------------------------

func TestMailboxAndEmbeddedFIFOSequencer(t *testing.T) {
	alice := testUserAddr(1)
	bob := testUserAddr(2)
	contract := types.PlasmaContract
	ma1 := types.HashHeight{Hash: testHash(1), Height: 1}

	ov := storage.NewFlatOverlay(nil, nil, nil)
	ms := NewMomentumStoreOverlay(ov, nil, nil)

	// User-to-user send: [0x04] and [0x05] written with 8B be_u64(1), NO sequencer entries.
	s1 := makeSendBlock(alice, bob, 1, types.ZeroHash, ma1, types.ZnnTokenStandard, 10)
	s2 := makeSendBlock(alice, bob, 2, s1.Hash, ma1, types.ZnnTokenStandard, 20)
	bobMbox := ms.GetAccountMailbox(bob)
	aliceMbox := ms.GetAccountMailbox(alice)

	if err := bobMbox.ConfirmSend(s1); err != nil {
		t.Fatalf("ConfirmSend(s1): %v", err)
	}
	if err := bobMbox.ConfirmSend(s2); err != nil {
		t.Fatalf("ConfirmSend(s2): %v", err)
	}

	// Check raw 8-byte be_u64(1) encoding directly in overlay!
	mboxPref := AccountMailboxPrefix(bob)
	var k04, k05 [1 + types.AddressSize + 1 + types.HashSize]byte
	copy(k04[:], mboxPref[:])
	k04[21] = PrefixMailboxUnreceived
	copy(k04[22:], s1.Hash[:])
	copy(k05[:], mboxPref[:])
	k05[21] = PrefixMailboxPending
	copy(k05[22:], s1.Hash[:])

	v04, ok04, _ := ov.Get(k04[:])
	v05, ok05, _ := ov.Get(k05[:])
	if !ok04 || !bytes.Equal(v04, beOne[:]) || !ok05 || !bytes.Equal(v05, beOne[:]) {
		t.Fatalf("mailbox [0x04]/[0x05] raw encodings: (%v,%x) (%v,%x), want 8B be_u64(1)", ok04, v04, ok05, v05)
	}
	if n, err := bobMbox.SequencerNumInserted(); err != nil || n != 0 {
		t.Fatalf("user mailbox should not populate embedded sequencer: n=%d err=%v", n, err)
	}

	// ConfirmReceive for s1: writes sender [0x06], deletes recipient [0x05], keeps [0x04] and s2 [0x05].
	r1 := makeReceiveBlock(bob, 1, types.ZeroHash, ma1, s1.Hash)
	if err := bobMbox.ConfirmReceive(aliceMbox, s1.Hash, r1.Header()); err != nil {
		t.Fatalf("ConfirmReceive(s1): %v", err)
	}
	if pend, _ := bobMbox.IsPending(s1.Hash); pend {
		t.Fatal("s1 must no longer be pending after ConfirmReceive")
	}
	if sent, _ := bobMbox.WasSentTo(s1.Hash); !sent {
		t.Fatal("s1 permanent [0x04] record must be preserved after ConfirmReceive")
	}
	if pend2, _ := bobMbox.IsPending(s2.Hash); !pend2 {
		t.Fatal("unreceived s2 must remain pending")
	}
	recvHdr, err := aliceMbox.GetReceivingBlock(s1.Hash)
	if err != nil || recvHdr == nil || *recvHdr != r1.Header() {
		t.Fatalf("sender [0x06] receiving header = %+v (%v), want %+v", recvHdr, err, r1.Header())
	}
	pendingPage, total, err := bobMbox.GetPendingHashes(0, 10)
	if err != nil || total != 1 || len(pendingPage) != 1 || pendingPage[0] != s2.Hash {
		t.Fatalf("GetPendingHashes = (%v, %d, %v), want [%s]", pendingPage, total, err, s2.Hash)
	}

	// Embedded contract FIFO sequencer: strict order + PopFront survives Save/Reset!
	cMbox := ms.GetAccountMailbox(contract)
	cStore := ms.GetAccountStore(contract)

	cs1 := makeSendBlock(alice, contract, 3, s2.Hash, ma1, types.QsrTokenStandard, 100)
	cs2 := makeSendBlock(bob, contract, 2, r1.Hash, ma1, types.QsrTokenStandard, 200)
	cs3 := makeSendBlock(alice, contract, 4, cs1.Hash, ma1, types.QsrTokenStandard, 300)
	for _, sb := range []*nom.AccountBlock{cs1, cs2, cs3} {
		if err := cMbox.ConfirmSend(sb); err != nil {
			t.Fatalf("ConfirmSend(contract): %v", err)
		}
	}
	if n, err := cMbox.SequencerNumInserted(); err != nil || n != 3 {
		t.Fatalf("SequencerNumInserted = %d (%v), want 3", n, err)
	}
	// Canonical embedded sequencer slots are strictly 1-indexed ([0x08] || be_u64(1..3)).
	if h0, err := cMbox.SequencerHeaderAt(0); err != nil || h0 != nil {
		t.Fatalf("SequencerHeaderAt(0) = (%+v, %v), want (nil, nil) for 1-indexed sequencer", h0, err)
	}
	for idx, want := range []types.AccountHeader{cs1.Header(), cs2.Header(), cs3.Header()} {
		got, err := cMbox.SequencerHeaderAt(uint64(idx + 1))
		if err != nil || got == nil || *got != want {
			t.Fatalf("SequencerHeaderAt(%d) = (%+v, %v), want %+v", idx+1, got, err, want)
		}
	}

	// Pop #0 BEFORE Save(), write state, Reset() -> cursor MUST stay at 1!
	pop0, err := cStore.SequencerPopFront(cMbox)
	if err != nil || pop0 == nil || *pop0 != cs1.Header() {
		t.Fatalf("pop0 = %+v (%v), want %+v", pop0, err, cs1.Header())
	}
	ov.Save()
	if err := cStore.SetStorage([]byte("temp"), []byte("rolled-back")); err != nil {
		t.Fatalf("SetStorage: %v", err)
	}
	ov.Reset()
	if _, exists, _ := cStore.GetStorage([]byte("temp")); exists {
		t.Fatal("post-Save storage write must be rolled back by Reset")
	}
	if cur, _ := cStore.SequencerCursor(); cur != 1 {
		t.Fatalf("SequencerCursor after Reset = %d, want 1 (pre-Save pop preserved)", cur)
	}

	// Pop #1 and #2 in strict FIFO order, then empty returns (nil, nil) without advancing cursor.
	pop1, err := cStore.SequencerPopFront(cMbox)
	if err != nil || pop1 == nil || *pop1 != cs2.Header() {
		t.Fatalf("pop1 = %+v (%v), want %+v", pop1, err, cs2.Header())
	}
	pop2, err := cStore.SequencerPopFront(cMbox)
	if err != nil || pop2 == nil || *pop2 != cs3.Header() {
		t.Fatalf("pop2 = %+v (%v), want %+v", pop2, err, cs3.Header())
	}
	pop3, err := cStore.SequencerPopFront(cMbox)
	if err != nil || pop3 != nil {
		t.Fatalf("empty pop3 = (%+v, %v), want (nil, nil)", pop3, err)
	}
	if cur, _ := cStore.SequencerCursor(); cur != 3 {
		t.Fatalf("SequencerCursor after empty pop = %d, want 3", cur)
	}
}

// -----------------------------------------------------------------------------
// 5. MomentumStore, ChangesHash Boundaries & End-to-End Commit/Rollback Tests
// -----------------------------------------------------------------------------

func TestMomentumStoreChangesHashBoundariesAndCommit(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	hot := storage.NewHotStateCache(256 << 10)
	opts := storage.DefaultVersionedOptions()
	opts.HotCache = hot
	vs, err := storage.NewVersionedStore(eng, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	sporkIdx := NewSporkIndex(nil)
	timeIdx := NewTimestampIndex()

	alice := testUserAddr(1)
	bob := testUserAddr(2)

	// Height 1 (genesis): give Alice 100 ZNN via GenesisReceive.
	acctPref := AccountStorePrefix(alice)
	view0 := vs.AcquireView()
	acctOv1 := storage.NewFlatOverlay(view0, hot, acctPref[:])
	aliceAcct1 := NewAccountStoreOverlay(alice, acctOv1)
	if err := aliceAcct1.AddBalance(types.ZnnTokenStandard, common.FromUint64(100)); err != nil {
		t.Fatalf("AddBalance: %v", err)
	}
	genBlk := &nom.AccountBlock{
		Version:         1,
		ChainIdentifier: 1,
		BlockType:       nom.BlockTypeGenesisReceive,
		Height:          1,
		Address:         alice,
		ChangesHash:     AccountChangesHash(acctOv1),
	}
	genBlk.Hash = genBlk.ComputeHash()
	if err := aliceAcct1.SetFrontier(genBlk); err != nil {
		t.Fatalf("SetFrontier(genBlk): %v", err)
	}
	acctPatch1 := acctOv1.Changes()

	momOv1 := storage.NewFlatOverlay(view0, hot, nil)
	ms1 := NewMomentumStoreOverlay(momOv1, sporkIdx, timeIdx)
	if err := ms1.ApplyAccountBlockCommit(genBlk, acctPatch1, 1); err != nil {
		t.Fatalf("ApplyAccountBlockCommit(1): %v", err)
	}

	// Momentum.ChangesHash MUST include account SetFrontier keys ([0x03]||alice||[0x00/0x01/0x02])
	// and cached ZNN balance ([0x08]||alice), while EXCLUDING momentum's own [0x00/0x01/0x02]!
	momChanges1 := ms1.MomentumChanges()
	if !momChanges1.Has(storage.AppendPrefixedKey(nil, acctPref[:], []byte{KeyFrontierIdentifier})) {
		t.Fatal("MomentumChanges MUST include confirmed account's [0x03]||addr||[0x00] frontier key")
	}
	var acctH1Key [9]byte
	acctH1Key[0] = PrefixEntryByHeight
	binary.BigEndian.PutUint64(acctH1Key[1:9], 1)
	if !momChanges1.Has(storage.AppendPrefixedKey(nil, acctPref[:], acctH1Key[:])) {
		t.Fatal("MomentumChanges MUST include confirmed account's [0x03]||addr||[0x02]||1 key")
	}
	var znnMirrorKey [1 + types.AddressSize]byte
	znnMirrorKey[0] = PrefixMomentumZnnBalance
	copy(znnMirrorKey[1:], alice[:])
	znnEntry, hasZnn := momChanges1.Get(znnMirrorKey[:])
	if !hasZnn || len(znnEntry.Value) != 32 {
		t.Fatalf("MomentumChanges missing 32B ZNN mirror [0x08]||alice: has=%v len=%d", hasZnn, len(znnEntry.Value))
	}

	momHashBefore := ms1.MomentumChangesHash()
	m1 := makeMomentum(1, 1000, types.ZeroHash, momHashBefore)
	if err := ms1.SetFrontier(m1); err != nil {
		t.Fatalf("SetFrontier(m1): %v", err)
	}
	if ms1.MomentumChangesHash() != momHashBefore {
		t.Fatal("MomentumChangesHash MUST exclude momentum's own SetFrontier keys")
	}
	if ms1.MomentumChanges().Has([]byte{KeyFrontierIdentifier}) {
		t.Fatal("MomentumChanges must NOT contain top-level [0x00]")
	}
	if !ms1.FullChanges().Has([]byte{KeyFrontierIdentifier}) {
		t.Fatal("FullChanges MUST contain top-level [0x00]")
	}
	view0.Release()

	full1 := ms1.FullChanges()
	if err := vs.Add(1, m1.Hash, full1); err != nil {
		t.Fatalf("vs.Add(1): %v", err)
	}
	if err := sporkIdx.ApplyPatch(1, full1); err != nil {
		t.Fatalf("sporkIdx.ApplyPatch(1): %v", err)
	}
	if err := timeIdx.Append(1, m1.TimestampUnix); err != nil {
		t.Fatalf("timeIdx.Append(1): %v", err)
	}

	// Height 2: Alice sends ALL 100 ZNN to Bob -> Alice's [0x08]||alice MUST become 32 zero bytes!
	view1 := vs.AcquireView()
	acctOv2 := storage.NewFlatOverlay(view1, hot, acctPref[:])
	aliceAcct2 := NewAccountStoreOverlay(alice, acctOv2)
	if err := aliceAcct2.SubBalance(types.ZnnTokenStandard, common.FromUint64(100)); err != nil {
		t.Fatalf("SubBalance(100): %v", err)
	}
	sendBlk := makeSendBlock(alice, bob, 2, genBlk.Hash, m1.Identifier(), types.ZnnTokenStandard, 100)
	sendBlk.ChangesHash = AccountChangesHash(acctOv2)
	sendBlk.Hash = sendBlk.ComputeHash()
	if err := aliceAcct2.SetFrontier(sendBlk); err != nil {
		t.Fatalf("SetFrontier(sendBlk): %v", err)
	}

	momOv2 := storage.NewFlatOverlay(view1, hot, nil)
	ms2 := NewMomentumStoreOverlay(momOv2, sporkIdx, timeIdx)
	if err := ms2.ApplyAccountBlockCommit(sendBlk, acctOv2.Changes(), 2); err != nil {
		t.Fatalf("ApplyAccountBlockCommit(2): %v", err)
	}
	m2 := makeMomentum(2, 1010, m1.Hash, ms2.MomentumChangesHash())
	if err := ms2.SetFrontier(m2); err != nil {
		t.Fatalf("SetFrontier(m2): %v", err)
	}
	view1.Release()

	full2 := ms2.FullChanges()
	if err := vs.Add(2, m2.Hash, full2); err != nil {
		t.Fatalf("vs.Add(2): %v", err)
	}
	if err := sporkIdx.ApplyPatch(2, full2); err != nil {
		t.Fatalf("sporkIdx.ApplyPatch(2): %v", err)
	}
	if err := timeIdx.Append(2, m2.TimestampUnix); err != nil {
		t.Fatalf("timeIdx.Append(2): %v", err)
	}

	// Verify committed read-only MomentumStore view at height 2.
	view2 := vs.AcquireView()
	readMS := NewMomentumStoreReader(view2, hot, sporkIdx, timeIdx)

	// Alice's ZNN balance in [0x08]||alice must be present 32 zero bytes!
	rawZnn, foundZnn, err := view2.GetBytes(znnMirrorKey[:])
	if err != nil || !foundZnn || len(rawZnn) != 32 || !bytes.Equal(rawZnn, make([]byte, 32)) {
		t.Fatalf("[0x08]||alice after zeroing = (%v, len=%d, err=%v), want 32 zero bytes", foundZnn, len(rawZnn), err)
	}
	if znn, err := readMS.GetZnnBalance(alice); err != nil || !znn.IsZero() {
		t.Fatalf("GetZnnBalance(alice) = (%s, %v), want 0", znn.String(), err)
	}
	if ch, ok, err := readMS.GetBlockConfirmationHeight(sendBlk.Hash); err != nil || !ok || ch != 2 {
		t.Fatalf("GetBlockConfirmationHeight(sendBlk) = (%d, %v, %v), want (2, true, nil)", ch, ok, err)
	}
	if gotBlk, err := readMS.GetAccountBlockByHash(sendBlk.Hash); err != nil || gotBlk == nil || gotBlk.Hash != sendBlk.Hash {
		t.Fatalf("GetAccountBlockByHash(sendBlk) = (%+v, %v)", gotBlk, err)
	}
	if pend, err := readMS.GetAccountMailbox(bob).IsPending(sendBlk.Hash); err != nil || !pend {
		t.Fatalf("bob pending sendBlk = (%v, %v), want (true, nil)", pend, err)
	}
	if canon, err := readMS.IsCanonical(m2.Identifier()); err != nil || !canon {
		t.Fatalf("IsCanonical(m2) = (%v, %v), want (true, nil)", canon, err)
	}
	if canon, err := readMS.IsCanonical(types.HashHeight{Hash: m2.Hash, Height: 1}); err != nil || canon {
		t.Fatalf("IsCanonical(wrong height) = (%v, %v), want (false, nil)", canon, err)
	}
	view2.Release()

	// Pop height 2 -> m2 is no longer canonical and Alice's ZNN balance reverts to 100!
	if err := vs.Pop(); err != nil {
		t.Fatalf("vs.Pop(): %v", err)
	}
	if err := sporkIdx.RollbackTo(1); err != nil {
		t.Fatalf("sporkIdx.RollbackTo(1): %v", err)
	}
	timeIdx.TruncateTo(1)

	viewAfterPop := vs.AcquireView()
	defer viewAfterPop.Release()
	msPop := NewMomentumStoreReader(viewAfterPop, hot, sporkIdx, timeIdx)
	if canon, _ := msPop.IsCanonical(m2.Identifier()); canon {
		t.Fatal("popped m2 must no longer be canonical")
	}
	if znn, err := msPop.GetZnnBalance(alice); err != nil || znn != common.FromUint64(100) {
		t.Fatalf("GetZnnBalance(alice) after Pop = (%s, %v), want 100", znn.String(), err)
	}
}

// -----------------------------------------------------------------------------
// 6. AcknowledgementRequirement Tests (Issue #227 — All 6 Rules)
// -----------------------------------------------------------------------------

func TestAcknowledgementRequirementIssue227AllRules(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	sporkIdx := NewSporkIndex(nil)
	timeIdx := NewTimestampIndex()

	var moms []*nom.Momentum
	commitHeight := func(h uint64, extraSporks ...SporkRecord) *nom.Momentum {
		t.Helper()
		view := vs.AcquireView()
		ov := storage.NewFlatOverlay(view, nil, nil)
		ms := NewMomentumStoreOverlay(ov, sporkIdx, timeIdx)
		for _, rec := range extraSporks {
			raw, encErr := rec.EncodeABI()
			if encErr != nil {
				t.Fatalf("EncodeABI: %v", encErr)
			}
			k := NomSporkKey(rec.ID)
			ov.Put(k[:], raw)
		}
		var prev types.Hash
		if len(moms) > 0 {
			prev = moms[len(moms)-1].Hash
		}
		m := makeMomentum(h, 1000+h*10, prev, ms.MomentumChangesHash())
		if err := ms.SetFrontier(m); err != nil {
			t.Fatalf("SetFrontier(%d): %v", h, err)
		}
		view.Release()

		full := ms.FullChanges()
		if err := vs.Add(h, m.Hash, full); err != nil {
			t.Fatalf("vs.Add(%d): %v", h, err)
		}
		if err := sporkIdx.ApplyPatch(h, full); err != nil {
			t.Fatalf("sporkIdx.ApplyPatch(%d): %v", h, err)
		}
		if err := timeIdx.Append(h, m.TimestampUnix); err != nil {
			t.Fatalf("timeIdx.Append(%d): %v", h, err)
		}
		moms = append(moms, m)
		return m
	}

	// Build chain 1..15:
	// - Height 2 activates DynamicPlasmaSpork with EnforcementHeight = 8.
	// - Height 6 activates EmbeddedRefundSpork with EnforcementHeight = 12.
	// - Height 14 activates PtlcSpork with EnforcementHeight = 20 (NOT yet enforced at 15!).
	for h := uint64(1); h <= 15; h++ {
		switch h {
		case 2:
			commitHeight(h, SporkRecord{
				ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 8,
			})
		case 6:
			commitHeight(h, SporkRecord{
				ID: types.EmbeddedRefundSpork, Name: "refund", Activated: true, EnforcementHeight: 12,
			})
		case 14:
			commitHeight(h, SporkRecord{
				ID: types.PtlcSpork, Name: "ptlc", Activated: true, EnforcementHeight: 20,
			})
		default:
			commitHeight(h)
		}
	}

	alice := testUserAddr(1)
	bob := testUserAddr(2)
	nonCanonMA := types.HashHeight{Hash: testHash(0xff), Height: 10}

	// Rule 1: Before DynamicPlasmaSpork enforces (e.g. standalone view at height 7), Active() == false.
	{
		engPre := storage.NewMemEngine()
		defer engPre.Close()
		vsPre, _ := storage.NewVersionedStore(engPre, storage.DefaultVersionedOptions())
		defer vsPre.Close()
		prev := types.ZeroHash
		for h := uint64(1); h <= 7; h++ {
			ov := storage.NewFlatOverlay(nil, nil, nil)
			ms := NewMomentumStoreOverlay(ov, nil, nil)
			if h == 2 {
				raw, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 8}.EncodeABI()
				k := NomSporkKey(types.DynamicPlasmaSpork)
				ov.Put(k[:], raw)
			}
			m := makeMomentum(h, 1000+h*10, prev, ms.MomentumChangesHash())
			prev = m.Hash
			_ = ms.SetFrontier(m)
			_ = vsPre.Add(h, m.Hash, ms.FullChanges())
		}
		vPre := vsPre.AcquireView()
		defer vPre.Release()
		reqPre, err := NewAcknowledgementRequirement(NewMomentumStoreReader(vPre, nil, nil, nil))
		if err != nil {
			t.Fatalf("NewAcknowledgementRequirement(pre-DP): %v", err)
		}
		if reqPre.Active() || reqPre.MinAcknowledgedHeight() != 0 {
			t.Fatalf("pre-DP req: active=%v minAck=%d, want (false, 0)", reqPre.Active(), reqPre.MinAcknowledgedHeight())
		}
		// Even a non-canonical MA passes when recency is inactive!
		blk := makeSendBlock(alice, bob, 1, types.ZeroHash, nonCanonMA, types.ZnnTokenStandard, 1)
		if err := reqPre.Check(blk); err != nil {
			t.Fatalf("pre-DP Check returned %v, want nil", err)
		}
	}

	// At frontier height 15: both DP (enf=8) and EmbeddedRefund (enf=12) are enforced => MinAcknowledgedHeight = 12!
	// Verify BOTH SporkIndex AND ChainCache (without SporkIndex), plus fail-closed on a bare store.
	ccEng := storage.NewMemEngine()
	defer ccEng.Close()
	cc, err := cache.NewChainCache(ccEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()
	if _, err := cc.Init(&nomMomentumSource{store: vs}); err != nil {
		t.Fatalf("ChainCache.Init: %v", err)
	}

	view15 := vs.AcquireView()
	defer view15.Release()

	for _, withIndex := range []bool{true, false} {
		var si *SporkIndex
		if withIndex {
			si = sporkIdx
		}
		ms15 := NewMomentumStoreReader(view15, nil, si, timeIdx)
		if !withIndex {
			ms15.SetChainCache(cc)
		}
		req, err := NewAcknowledgementRequirement(ms15)
		if err != nil {
			t.Fatalf("NewAcknowledgementRequirement(withIndex=%v): %v", withIndex, err)
		}
		if !req.Active() {
			t.Fatalf("withIndex=%v: Active() = false, want true", withIndex)
		}
		if req.MinAcknowledgedHeight() != 12 {
			t.Fatalf("withIndex=%v: MinAcknowledgedHeight() = %d, want 12", withIndex, req.MinAcknowledgedHeight())
		}

		// Rule 2: Embedded contract blocks are ALWAYS exempt (even stale or non-canonical MA).
		embStale := makeReceiveBlock(types.PlasmaContract, 1, types.ZeroHash, moms[0].Identifier(), testHash(0x11))
		embNonCanon := makeReceiveBlock(types.PlasmaContract, 2, embStale.Hash, nonCanonMA, testHash(0x12))
		if err := req.Check(embStale); err != nil {
			t.Fatalf("embedded stale block rejected: %v", err)
		}
		if err := req.Check(embNonCanon); err != nil {
			t.Fatalf("embedded non-canonical block rejected: %v", err)
		}

		// Rule 3: Parent/frontier momentum (height 15) ALWAYS passes.
		blkFrontier := makeSendBlock(alice, bob, 1, types.ZeroHash, moms[14].Identifier(), types.ZnnTokenStandard, 1)
		if err := req.Check(blkFrontier); err != nil {
			t.Fatalf("frontier MA block rejected: %v", err)
		}

		// Canonical MA at exact MinAcknowledgedHeight (12) passes!
		blkExact := makeSendBlock(alice, bob, 1, types.ZeroHash, moms[11].Identifier(), types.ZnnTokenStandard, 1)
		if err := req.Check(blkExact); err != nil {
			t.Fatalf("exact MinAcknowledgedHeight (12) rejected: %v", err)
		}

		// Rule 4: Non-canonical MA rejected with ErrABMAMissing (even if height < minAckHeight or == 15!).
		blkBadHash := makeSendBlock(alice, bob, 1, types.ZeroHash, nonCanonMA, types.ZnnTokenStandard, 1)
		if err := req.Check(blkBadHash); !errors.Is(err, ErrABMAMissing) {
			t.Fatalf("non-canonical MA err = %v, want ErrABMAMissing", err)
		}
		blkZeroMA := makeSendBlock(alice, bob, 1, types.ZeroHash, types.ZeroHashHeight, types.ZnnTokenStandard, 1)
		if err := req.Check(blkZeroMA); !errors.Is(err, ErrABMAMissing) {
			t.Fatalf("zero MA err = %v, want ErrABMAMissing", err)
		}

		// Rule 5: Canonical MA predating enforced spork (height 11 < 12) rejected with ErrABMAStale!
		blkStale := makeSendBlock(alice, bob, 1, types.ZeroHash, moms[10].Identifier(), types.ZnnTokenStandard, 1)
		if err := req.Check(blkStale); !errors.Is(err, ErrABMAStale) {
			t.Fatalf("stale MA (height 11 < 12) err = %v, want ErrABMAStale", err)
		}

		// Rule 6: FilterUncommittedChain walks ascending height order without mutating input,
		// evicting failing block AND all higher-height descendants (even if descendant has fresh MA!).
		u5 := makeSendBlock(alice, bob, 5, testHash(4), moms[11].Identifier(), types.ZnnTokenStandard, 1) // MA=12 (ok)
		u6 := makeSendBlock(alice, bob, 6, u5.Hash, moms[10].Identifier(), types.ZnnTokenStandard, 1)     // MA=11 (stale -> fail!)
		u7 := makeSendBlock(alice, bob, 7, u6.Hash, moms[14].Identifier(), types.ZnnTokenStandard, 1)     // MA=15 (fresh, but descends from u6 -> evicted!)
		u8 := makeSendBlock(alice, bob, 8, u7.Hash, moms[14].Identifier(), types.ZnnTokenStandard, 1)     // MA=15 (evicted!)

		unsorted := []*nom.AccountBlock{u8, u6, u5, u7}
		kept, evicted := req.FilterUncommittedChain(unsorted)
		if unsorted[0] != u8 || unsorted[1] != u6 || unsorted[2] != u5 || unsorted[3] != u7 {
			t.Fatal("FilterUncommittedChain mutated caller input slice")
		}
		if len(kept) != 1 || kept[0] != u5 {
			t.Fatalf("kept = %v, want [u5]", kept)
		}
		if len(evicted) != 3 || evicted[0] != u6 || evicted[1] != u7 || evicted[2] != u8 {
			t.Fatalf("evicted = %v, want [u6, u7, u8]", evicted)
		}
	}

	// P2-01/P2-16 fail-closed: bare read-only MomentumStore with NO SporkIndex,
	// NO ChainCache, and NO storeLoader MUST fail closed on M < P instead of
	// silently passing or doing an O(P-M) rollback scan.
	bareReq, err := NewAcknowledgementRequirement(NewMomentumStoreReader(view15, nil, nil, timeIdx))
	if err != nil {
		t.Fatalf("NewAcknowledgementRequirement(bare): %v", err)
	}
	blkExactBare := makeSendBlock(alice, bob, 1, types.ZeroHash, moms[11].Identifier(), types.ZnnTokenStandard, 1)
	if err := bareReq.Check(blkExactBare); !errors.Is(err, ErrHistoricalSporkStateUnavailable) {
		t.Fatalf("bare reader M=12 err = %v, want ErrHistoricalSporkStateUnavailable", err)
	}
}

func TestSporkIndexABICrossCheckAndDeleteRollback(t *testing.T) {
	const jsonABI = `[{"type":"variable","name":"sporkInfo","inputs":[
		{"name":"id","type":"hash"},
		{"name":"name","type":"string"},
		{"name":"description","type":"string"},
		{"name":"activated","type":"bool"},
		{"name":"enforcementHeight","type":"uint64"}
	]}]`
	parsed, err := abi.ParseJSON([]byte(jsonABI))
	if err != nil {
		t.Fatalf("abi.ParseJSON: %v", err)
	}
	rec := SporkRecord{
		ID:                types.AcceleratorSpork,
		Name:              "accelerator-z",
		Description:       "Zenon Accelerator-Z funding spork",
		Activated:         true,
		EnforcementHeight: 123456,
	}
	wantBytes, err := parsed.PackVariable("sporkInfo", rec.ID, rec.Name, rec.Description, rec.Activated, rec.EnforcementHeight)
	if err != nil {
		t.Fatalf("PackVariable: %v", err)
	}
	gotBytes, err := rec.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI: %v", err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("EncodeABI bytes mismatch:\ngot:  %x\nwant: %x", gotBytes, wantBytes)
	}

	// Verify Delete mutation in ApplyPatch + RollbackTo restores deleted spork.
	idx := NewSporkIndex(nil)
	pAdd, err := makeSporkPatch(rec)
	if err != nil {
		t.Fatalf("makeSporkPatch: %v", err)
	}
	if err := idx.ApplyPatch(2, pAdd); err != nil {
		t.Fatalf("ApplyPatch(2): %v", err)
	}
	pDel := storage.NewPatch()
	k := NomSporkKey(rec.ID)
	pDel.Delete(k[:])
	if err := idx.ApplyPatch(3, pDel); err != nil {
		t.Fatalf("ApplyPatch(3, del): %v", err)
	}
	if _, ok := idx.GetSpork(rec.ID); ok {
		t.Fatal("deleted spork should be absent at height 3")
	}
	if err := idx.RollbackTo(2); err != nil {
		t.Fatalf("RollbackTo(2): %v", err)
	}
	restored, ok := idx.GetSpork(rec.ID)
	if !ok || restored != rec {
		t.Fatalf("after RollbackTo(2), got (%+v, %v), want (%+v, true)", restored, ok, rec)
	}
}

func TestTimestampIndexConcurrentRace(t *testing.T) {
	ti := NewTimestampIndexWithCap(128)
	for h := uint64(1); h <= 10; h++ {
		if err := ti.Append(h, 1000+h*10); err != nil {
			t.Fatalf("Append(%d): %v", h, err)
		}
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					h := ti.Height()
					_, _ = ti.TimestampAt(h)
					_, _ = ti.GetHeightBeforeTime(1055, h)
				}
			}
		}()
	}

	for iter := 0; iter < 40; iter++ {
		for h := uint64(11); h <= 20; h++ {
			if err := ti.Append(h, 1000+h*10); err != nil {
				t.Fatalf("Append(%d): %v", h, err)
			}
		}
		ti.TruncateTo(10)
	}
	close(stop)
	wg.Wait()
}

func TestMailboxSelfSendAndPagination(t *testing.T) {
	alice := testUserAddr(1)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}
	ov := storage.NewFlatOverlay(nil, nil, nil)
	ms := NewMomentumStoreOverlay(ov, nil, nil)
	mbox := ms.GetAccountMailbox(alice)

	var sends []*nom.AccountBlock
	prev := types.ZeroHash
	for i := uint64(1); i <= 5; i++ {
		sb := makeSendBlock(alice, alice, i, prev, ma, types.ZnnTokenStandard, i)
		prev = sb.Hash
		if err := mbox.ConfirmSend(sb); err != nil {
			t.Fatalf("ConfirmSend(%d): %v", i, err)
		}
		sends = append(sends, sb)
	}

	// Self-receive sends[0]: senderMailbox == recipientMailbox.
	rb := makeReceiveBlock(alice, 6, prev, ma, sends[0].Hash)
	if err := mbox.ConfirmReceive(mbox, sends[0].Hash, rb.Header()); err != nil {
		t.Fatalf("self ConfirmReceive: %v", err)
	}
	if pend, _ := mbox.IsPending(sends[0].Hash); pend {
		t.Fatal("self-received send must no longer be pending")
	}
	if sent, _ := mbox.WasSentTo(sends[0].Hash); !sent {
		t.Fatal("self-received send permanent [0x04] must remain present")
	}
	if hdr, err := mbox.GetReceivingBlock(sends[0].Hash); err != nil || hdr == nil || *hdr != rb.Header() {
		t.Fatalf("self-receive [0x06] header = (%+v, %v), want %+v", hdr, err, rb.Header())
	}

	// Paginate remaining 4 pending sends across pages of size 2 + pageSize=0.
	p0, total0, err := mbox.GetPendingHashes(0, 2)
	if err != nil || total0 != 4 || len(p0) != 2 {
		t.Fatalf("page 0: (%d, %d, %v)", len(p0), total0, err)
	}
	p1, total1, err := mbox.GetPendingHashes(1, 2)
	if err != nil || total1 != 4 || len(p1) != 2 {
		t.Fatalf("page 1: (%d, %d, %v)", len(p1), total1, err)
	}
	pEmpty, totalEmpty, err := mbox.GetPendingHashes(0, 0)
	if err != nil || totalEmpty != 4 || len(pEmpty) != 0 {
		t.Fatalf("pageSize=0: (%d, %d, %v)", len(pEmpty), totalEmpty, err)
	}
}

func TestMomentumStoreContractReceiveWithDescendant(t *testing.T) {
	alice := testUserAddr(1)
	ma1 := types.HashHeight{Hash: testHash(1), Height: 1}
	ov := storage.NewFlatOverlay(nil, nil, nil)
	ms := NewMomentumStoreOverlay(ov, nil, nil)

	// Step 1: Confirm Alice -> TokenContract send in momentum 1.
	sendToToken := makeSendBlock(alice, types.TokenContract, 1, types.ZeroHash, ma1, types.ZnnTokenStandard, 10)
	if err := ms.ApplyAccountBlockCommit(sendToToken, nil, 1); err != nil {
		t.Fatalf("ApplyAccountBlockCommit(sendToToken): %v", err)
	}

	// Step 2: Confirm TokenContract ContractReceive + ContractSend descendant -> LiquidityContract in momentum 2.
	desc := makeSendBlock(types.TokenContract, types.LiquidityContract, 1, types.ZeroHash, ma1, types.QsrTokenStandard, 50)
	recv := makeReceiveBlock(types.TokenContract, 2, desc.Hash, ma1, sendToToken.Hash)
	recv.DescendantBlocks = []*nom.AccountBlock{desc}
	recv.Hash = recv.ComputeHash()

	acctOv := storage.NewFlatOverlay(nil, nil, nil)
	tokStore := NewAccountStoreOverlay(types.TokenContract, acctOv)
	if err := tokStore.SetFrontier(desc); err != nil {
		t.Fatalf("SetFrontier(desc): %v", err)
	}
	if err := tokStore.SetFrontier(recv); err != nil {
		t.Fatalf("SetFrontier(recv): %v", err)
	}
	if err := ms.ApplyAccountBlockCommit(recv, acctOv.Changes(), 2); err != nil {
		t.Fatalf("ApplyAccountBlockCommit(recv): %v", err)
	}

	// Verify descendant & parent confirmation heights and headers.
	if ch, ok, _ := ms.GetBlockConfirmationHeight(desc.Hash); !ok || ch != 2 {
		t.Fatalf("desc confirmation height = (%d, %v), want (2, true)", ch, ok)
	}
	if ch, ok, _ := ms.GetBlockConfirmationHeight(recv.Hash); !ok || ch != 2 {
		t.Fatalf("recv confirmation height = (%d, %v), want (2, true)", ch, ok)
	}
	// Alice's mailbox [0x06] records recv.Header(); TokenContract [0x05] deleted while [0x04] kept!
	if rh, err := ms.GetAccountMailbox(alice).GetReceivingBlock(sendToToken.Hash); err != nil || rh == nil || *rh != recv.Header() {
		t.Fatalf("alice receiving header = (%+v, %v), want %+v", rh, err, recv.Header())
	}
	if pend, _ := ms.GetAccountMailbox(types.TokenContract).IsPending(sendToToken.Hash); pend {
		t.Fatal("TokenContract pending sendToToken should be deleted after ContractReceive")
	}
	if sent, _ := ms.GetAccountMailbox(types.TokenContract).WasSentTo(sendToToken.Hash); !sent {
		t.Fatal("TokenContract permanent [0x04] sendToToken should remain")
	}
	// LiquidityContract embedded FIFO received desc at slot 0!
	liqMbox := ms.GetAccountMailbox(types.LiquidityContract)
	if n, _ := liqMbox.SequencerNumInserted(); n != 1 {
		t.Fatalf("LiquidityContract sequencer numInserted = %d, want 1", n)
	}
	if front, err := liqMbox.SequencerFront(0); err != nil || front == nil || *front != desc.Header() {
		t.Fatalf("LiquidityContract sequencer front = (%+v, %v), want %+v", front, err, desc.Header())
	}
}

// -----------------------------------------------------------------------------
// 7. Regression Tests for Restart/Rollback Base Floor & MVCC Reorg Isolation
// -----------------------------------------------------------------------------

func TestSporkIndexRebuildAndRollbackBelowBase(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	unknownSpork := testHash(0xde)
	commit := func(h uint64, prev types.Hash, recs ...SporkRecord) *nom.Momentum {
		t.Helper()
		view := vs.AcquireView()
		ov := storage.NewFlatOverlay(view, nil, nil)
		ms := NewMomentumStoreOverlay(ov, nil, nil)
		for _, rec := range recs {
			raw, encErr := rec.EncodeABI()
			if encErr != nil {
				t.Fatalf("EncodeABI: %v", encErr)
			}
			k := NomSporkKey(rec.ID)
			ov.Put(k[:], raw)
		}
		m := makeMomentum(h, 1000+h*10, prev, ms.MomentumChangesHash())
		if err := ms.SetFrontier(m); err != nil {
			t.Fatalf("SetFrontier(%d): %v", h, err)
		}
		view.Release()
		if err := vs.Add(h, m.Hash, ms.FullChanges()); err != nil {
			t.Fatalf("vs.Add(%d): %v", h, err)
		}
		return m
	}

	// Build chain 1..10 where height 8 activates an unknown spork with EnforcementHeight=14.
	var prev types.Hash
	var m10 *nom.Momentum
	for h := uint64(1); h <= 10; h++ {
		if h == 8 {
			m10 = commit(h, prev, SporkRecord{
				ID: unknownSpork, Name: "orphaned-fork-spork", Activated: true, EnforcementHeight: 14,
			})
		} else {
			m10 = commit(h, prev)
		}
		prev = m10.Hash
	}

	// Simulate node restart at height 10: RebuildFromStore anchors baseHeight=10 & baseHash=m10.Hash.
	view10 := vs.AcquireView()
	idx := NewSporkIndex(nil)
	if err := idx.RebuildFromStore(view10); err != nil {
		view10.Release()
		t.Fatalf("RebuildFromStore(10): %v", err)
	}
	view10.Release()

	if idx.BaseHeight() != 10 {
		t.Fatalf("BaseHeight = %d, want 10", idx.BaseHeight())
	}
	if idx.Identifier() != m10.Identifier() {
		t.Fatalf("Identifier = %+v, want %+v", idx.Identifier(), m10.Identifier())
	}

	// Advance height 11 with AcceleratorSpork -> RollbackTo(10) succeeds via undo log!
	m11 := commit(11, m10.Hash, SporkRecord{
		ID: types.AcceleratorSpork, Name: "accel", Activated: true, EnforcementHeight: 17,
	})
	p11, err := vs.GetForwardPatch(11)
	if err != nil {
		t.Fatalf("GetForwardPatch(11): %v", err)
	}
	if err := idx.ApplyPatch(11, p11); err != nil {
		t.Fatalf("ApplyPatch(11): %v", err)
	}
	if idx.Identifier() != m11.Identifier() {
		t.Fatalf("Identifier at 11 = %+v, want %+v", idx.Identifier(), m11.Identifier())
	}
	if err := idx.RollbackTo(10); err != nil {
		t.Fatalf("RollbackTo(10) at baseHeight=10 failed: %v", err)
	}
	if idx.Identifier() != m10.Identifier() {
		t.Fatalf("Identifier after RollbackTo(10) = %+v, want %+v", idx.Identifier(), m10.Identifier())
	}
	if _, ok := idx.GetSpork(types.AcceleratorSpork); ok {
		t.Fatal("AcceleratorSpork from height 11 should be unwound at height 10")
	}

	// RollbackTo(7) < BaseHeight(10) MUST fail with ErrSporkRollbackBelowBase WITHOUT mutating state!
	if err := idx.RollbackTo(7); !errors.Is(err, ErrSporkRollbackBelowBase) {
		t.Fatalf("RollbackTo(7) err = %v, want ErrSporkRollbackBelowBase", err)
	}
	if idx.Height() != 10 || idx.Identifier() != m10.Identifier() {
		t.Fatalf("RollbackTo(7) mutated state on error: id=%+v", idx.Identifier())
	}
	if _, ok := idx.GetSpork(unknownSpork); !ok {
		t.Fatal("failed RollbackTo(7) must preserve existing snapshot")
	}

	// Pop VersionedStore back to height 5 (dropping height 8's orphaned unknownSpork) and call RollbackToView(view5).
	for h := 11; h > 5; h-- {
		if err := vs.Pop(); err != nil {
			t.Fatalf("vs.Pop() from %d: %v", h, err)
		}
	}
	view5 := vs.AcquireView()
	defer view5.Release()
	if err := idx.RollbackToView(view5); err != nil {
		t.Fatalf("RollbackToView(5): %v", err)
	}
	if idx.BaseHeight() != 5 || idx.Height() != 5 || idx.Identifier().Hash != view5.Hash {
		t.Fatalf("after RollbackToView(5): base=%d id=%+v want hash=%s", idx.BaseHeight(), idx.Identifier(), view5.Hash)
	}
	// Orphaned unknownSpork from height 8 MUST be completely gone!
	if _, ok := idx.GetSpork(unknownSpork); ok {
		t.Fatal("orphaned unknownSpork survived RollbackToView below baseHeight!")
	}
	if ok, bad := idx.GotAllActiveSporksImplemented(20); !ok || bad != types.ZeroHash {
		t.Fatalf("GotAllActiveSporksImplemented(20) after reorg = (%v, %s), want (true, ZeroHash)", ok, bad)
	}

	// Verify RollbackToView falls back to RebuildFromStore whenever knownHash == ZeroHash
	// (unverified ancestry) OR knownHash != view.Hash (divergent fork at height >= baseHeight)!
	idxUnverified := NewSporkIndex(nil)
	pOnlySpork, err := makeSporkPatch(SporkRecord{
		ID: unknownSpork, Name: "unverified-fork", Activated: true, EnforcementHeight: 12,
	})
	if err != nil {
		t.Fatalf("makeSporkPatch: %v", err)
	}
	// Apply height 5 WITHOUT [0x00] frontier hash (so knownHash(5) == ZeroHash), then height 6.
	if err := idxUnverified.ApplyPatch(5, pOnlySpork); err != nil {
		t.Fatalf("ApplyPatch(5, no-frontier): %v", err)
	}
	if err := idxUnverified.ApplyPatch(6, storage.NewPatch()); err != nil {
		t.Fatalf("ApplyPatch(6): %v", err)
	}
	// RollbackToView(view5) MUST rebuild from view5 (which does NOT have unknownSpork) instead of
	// trusting the unverified unwound state!
	if err := idxUnverified.RollbackToView(view5); err != nil {
		t.Fatalf("RollbackToView(view5) on unverified hash: %v", err)
	}
	if _, ok := idxUnverified.GetSpork(unknownSpork); ok {
		t.Fatal("RollbackToView with knownHash==ZeroHash kept stale spork instead of rebuilding from view")
	}
	if idxUnverified.Identifier().Hash != view5.Hash || idxUnverified.BaseHeight() != 5 {
		t.Fatalf("after unverified RollbackToView: id=%+v base=%d", idxUnverified.Identifier(), idxUnverified.BaseHeight())
	}

	// Divergent fork at height >= baseHeight: knownHash(5) == differentHash != view5.Hash -> rebuilds!
	idxDiv := NewSporkIndex(nil)
	pDiv5 := pOnlySpork.Clone()
	pDiv5.Put([]byte{KeyFrontierIdentifier}, nom.SerializeHashHeightProto(types.HashHeight{Hash: testHash(0xab), Height: 5}))
	if err := idxDiv.ApplyPatch(5, pDiv5); err != nil {
		t.Fatalf("idxDiv.ApplyPatch(5): %v", err)
	}
	pDiv6 := storage.NewPatch()
	pDiv6.Put([]byte{KeyFrontierIdentifier}, nom.SerializeHashHeightProto(types.HashHeight{Hash: testHash(0xac), Height: 6}))
	if err := idxDiv.ApplyPatch(6, pDiv6); err != nil {
		t.Fatalf("idxDiv.ApplyPatch(6): %v", err)
	}
	if err := idxDiv.RollbackToView(view5); err != nil {
		t.Fatalf("idxDiv.RollbackToView(view5): %v", err)
	}
	if _, ok := idxDiv.GetSpork(unknownSpork); ok {
		t.Fatal("RollbackToView on divergent fork at height >= baseHeight kept wrong-fork spork")
	}
	if idxDiv.Identifier().Hash != view5.Hash || idxDiv.BaseHeight() != 5 {
		t.Fatalf("after divergent RollbackToView: id=%+v base=%d", idxDiv.Identifier(), idxDiv.BaseHeight())
	}
}

func TestMomentumStoreMVCCSnapshotIsolationAcrossReorg(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	sporkIdx := NewSporkIndex(nil)
	timeIdx := NewTimestampIndex()

	commitForkBlock := func(h, ts uint64, prev types.Hash, recs ...SporkRecord) *nom.Momentum {
		t.Helper()
		view := vs.AcquireView()
		ov := storage.NewFlatOverlay(view, nil, nil)
		ms := NewMomentumStoreOverlay(ov, nil, nil)
		for _, rec := range recs {
			raw, encErr := rec.EncodeABI()
			if encErr != nil {
				t.Fatalf("EncodeABI: %v", encErr)
			}
			k := NomSporkKey(rec.ID)
			ov.Put(k[:], raw)
		}
		m := makeMomentum(h, ts, prev, ms.MomentumChangesHash())
		if err := ms.SetFrontier(m); err != nil {
			t.Fatalf("SetFrontier(%d): %v", h, err)
		}
		view.Release()
		full := ms.FullChanges()
		if err := vs.Add(h, m.Hash, full); err != nil {
			t.Fatalf("vs.Add(%d): %v", h, err)
		}
		if err := sporkIdx.ApplyPatch(h, full); err != nil {
			t.Fatalf("sporkIdx.ApplyPatch(%d): %v", h, err)
		}
		if err := timeIdx.Append(h, ts); err != nil {
			t.Fatalf("timeIdx.Append(%d): %v", h, err)
		}
		return m
	}

	// Build Fork A (heights 1..10, timestamps 1000, 1010, ..., 1090).
	// Height 6 activates AcceleratorSpork with EnforcementHeight=8 (so active at height 10!).
	var forkA []*nom.Momentum
	prev := types.ZeroHash
	for h := uint64(1); h <= 10; h++ {
		var m *nom.Momentum
		if h == 6 {
			m = commitForkBlock(h, 990+h*10, prev, SporkRecord{
				ID: types.AcceleratorSpork, Name: "accel", Activated: true, EnforcementHeight: 8,
			})
		} else {
			m = commitForkBlock(h, 990+h*10, prev)
		}
		forkA = append(forkA, m)
		prev = m.Hash
	}

	// Pin Fork A's MVCC snapshot at height 10 BEFORE the reorg!
	viewA := vs.AcquireView()
	defer viewA.Release()
	msA := NewMomentumStoreReader(viewA, nil, sporkIdx, timeIdx)
	msAStandalone := NewMomentumStoreReader(viewA, nil, nil, nil)

	// Confirm live fast path matches Fork A before reorg.
	if sporkIdx.Identifier() != forkA[9].Identifier() {
		t.Fatalf("sporkIdx frontier mismatch before reorg: got %+v, want %+v", sporkIdx.Identifier(), forkA[9].Identifier())
	}
	if !msA.IsSporkActive(types.AcceleratorSpork) || msA.IsSporkActive(types.DynamicPlasmaSpork) {
		t.Fatal("Fork A spork state wrong before reorg")
	}

	// Reorg back to height 5 and build Fork B (heights 6..11) with:
	// - Later timestamps (1100, 1110, ..., 1150) so timeIdx misses Fork A's 1050..1090 momentums!
	// - DynamicPlasmaSpork enforced at height 9 (and NO AcceleratorSpork!).
	for h := 10; h > 5; h-- {
		if err := vs.Pop(); err != nil {
			t.Fatalf("vs.Pop(%d): %v", h, err)
		}
	}
	if err := sporkIdx.RollbackTo(5); err != nil {
		t.Fatalf("sporkIdx.RollbackTo(5): %v", err)
	}
	timeIdx.TruncateTo(5)

	prev = forkA[4].Hash
	for h := uint64(6); h <= 11; h++ {
		ts := 1100 + (h-6)*10
		var m *nom.Momentum
		if h == 6 {
			m = commitForkBlock(h, ts, prev, SporkRecord{
				ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 9,
			})
		} else {
			m = commitForkBlock(h, ts, prev)
		}
		prev = m.Hash
	}

	// Verify pinned Fork A reader (msA) is 100% isolated from Fork B's diverged sporkIdx & timeIdx!
	if !msA.IsSporkActive(types.AcceleratorSpork) {
		t.Fatal("pinned Fork A view lost AcceleratorSpork after Fork B reorg!")
	}
	if msA.IsSporkActive(types.DynamicPlasmaSpork) {
		t.Fatal("pinned Fork A view leaked Fork B's DynamicPlasmaSpork!")
	}
	if mask := msA.SporkMask(); mask != 1 {
		t.Fatalf("pinned Fork A SporkMask = %d, want 1 (Fork A only)", mask)
	}
	enforcedA, err := msA.EnforcedSporks()
	if err != nil || len(enforcedA) != 1 || enforcedA[0].ID != types.AcceleratorSpork {
		t.Fatalf("pinned Fork A EnforcedSporks = (%+v, %v), want [AcceleratorSpork]", enforcedA, err)
	}
	reqA, err := NewAcknowledgementRequirement(msA)
	if err != nil || reqA.Active() {
		t.Fatalf("pinned Fork A recency Active = (%v, %v), want (false, nil)", reqA.Active(), err)
	}

	// Verify pinned Fork A GetMomentumBeforeTime matches standalone store across EVERY boundary timestamp!
	queryTimes := []uint64{999, 1000, 1001, 1040, 1041, 1050, 1051, 1075, 1080, 1090, 1091, 1105, 1200}
	for _, qt := range queryTimes {
		got, err1 := msA.GetMomentumBeforeTime(qt)
		want, err2 := msAStandalone.GetMomentumBeforeTime(qt)
		if err1 != nil || err2 != nil {
			t.Fatalf("qt=%d errs: msA=%v standalone=%v", qt, err1, err2)
		}
		if (got == nil) != (want == nil) || (got != nil && got.Hash != want.Hash) {
			t.Fatalf("qt=%d (Fork B later ts): msA=%+v != standalone=%+v", qt, got, want)
		}
		if got != nil && got.TimestampUnix >= qt {
			t.Fatalf("qt=%d violated strict <: got ts=%d", qt, got.TimestampUnix)
		}
	}

	// Also test the opposite divergence direction: Fork B timestamps shifted EARLIER than Fork A
	// (so timeIdx returns a candidate height h whose Fork A timestamp is >= qt!) AND genesis shifted later (ok==false)!
	timeIdxEarlier := NewTimestampIndex()
	for h := uint64(1); h <= 11; h++ {
		_ = timeIdxEarlier.Append(h, 500+h*5)
	}
	msAEarlier := NewMomentumStoreReader(viewA, nil, sporkIdx, timeIdxEarlier)
	for _, qt := range queryTimes {
		got, err1 := msAEarlier.GetMomentumBeforeTime(qt)
		want, err2 := msAStandalone.GetMomentumBeforeTime(qt)
		if err1 != nil || err2 != nil {
			t.Fatalf("earlier qt=%d errs: %v / %v", qt, err1, err2)
		}
		if (got == nil) != (want == nil) || (got != nil && got.Hash != want.Hash) {
			t.Fatalf("earlier qt=%d: got=%+v != want=%+v", qt, got, want)
		}
	}

	timeIdxLaterGenesis := NewTimestampIndex()
	for h := uint64(1); h <= 11; h++ {
		_ = timeIdxLaterGenesis.Append(h, 5000+h*10)
	}
	msALaterGen := NewMomentumStoreReader(viewA, nil, sporkIdx, timeIdxLaterGenesis)
	for _, qt := range queryTimes {
		got, err1 := msALaterGen.GetMomentumBeforeTime(qt)
		want, err2 := msAStandalone.GetMomentumBeforeTime(qt)
		if err1 != nil || err2 != nil {
			t.Fatalf("laterGenesis qt=%d errs: %v / %v", qt, err1, err2)
		}
		if (got == nil) != (want == nil) || (got != nil && got.Hash != want.Hash) {
			t.Fatalf("laterGenesis qt=%d: got=%+v != want=%+v", qt, got, want)
		}
	}

	// Meanwhile, live Fork B view uses SporkIndex fast path cleanly and sees DynamicPlasmaSpork!
	viewB := vs.AcquireView()
	defer viewB.Release()
	msB := NewMomentumStoreReader(viewB, nil, sporkIdx, timeIdx)
	if !msB.IsSporkActive(types.DynamicPlasmaSpork) || msB.IsSporkActive(types.AcceleratorSpork) {
		t.Fatal("Fork B live view spork state incorrect")
	}
	reqB, err := NewAcknowledgementRequirement(msB)
	if err != nil || !reqB.Active() || reqB.MinAcknowledgedHeight() != 9 {
		t.Fatalf("Fork B recency = (active=%v, minAck=%d, err=%v), want (true, 9, nil)", reqB.Active(), reqB.MinAcknowledgedHeight(), err)
	}
}

type countingKVReader struct {
	inner storage.KVReader
	gets  int
}

func (r *countingKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	r.gets++
	return r.inner.Get(key)
}

func (r *countingKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	return r.inner.NewIter(lower, upper)
}

func TestMomentumStoreLoaderAndAtomicTimestampFastPath(t *testing.T) {
	// 1. SetStoreLoader / LoadStoreAt behavior on nil, unset, and custom loader.
	var nilMS *MomentumStore
	nilMS.SetStoreLoader(func(types.HashHeight) (*MomentumStore, func(), error) { return nil, nil, nil })
	if nilMS.HasStoreLoader() {
		t.Fatal("nil MomentumStore must report HasStoreLoader() == false")
	}
	if s, rel, ok, err := nilMS.LoadStoreAt(types.ZeroHashHeight); s != nil || rel != nil || ok || err != nil {
		t.Fatalf("nil LoadStoreAt = (%v, %v, %v, %v), want (nil, nil, false, nil)", s, rel != nil, ok, err)
	}

	plainMS := NewMomentumStoreReader(nil, nil, nil, nil)
	if plainMS.HasStoreLoader() {
		t.Fatal("unset MomentumStore must report HasStoreLoader() == false")
	}
	if s, rel, ok, err := plainMS.LoadStoreAt(types.HashHeight{Hash: testHash(1), Height: 1}); s != nil || rel != nil || ok || err != nil {
		t.Fatalf("unset LoadStoreAt = (%v, %v, %v, %v), want (nil, nil, false, nil)", s, rel != nil, ok, err)
	}

	released := false
	wantHH := types.HashHeight{Hash: testHash(7), Height: 7}
	plainMS.SetStoreLoader(func(hh types.HashHeight) (*MomentumStore, func(), error) {
		if hh != wantHH {
			return nil, func() {}, ErrMomentumNotFound
		}
		return plainMS, func() { released = true }, nil
	})
	if !plainMS.HasStoreLoader() {
		t.Fatal("SetStoreLoader did not enable HasStoreLoader()")
	}
	loaded, rel, ok, err := plainMS.LoadStoreAt(wantHH)
	if !ok || err != nil || loaded != plainMS || rel == nil {
		t.Fatalf("LoadStoreAt(wantHH) = (%v, %v, %v, %v)", loaded, rel != nil, ok, err)
	}
	rel()
	if !released {
		t.Fatal("LoadStoreAt release callback was not invoked")
	}

	// 2. Atomic TimestampIndex frontier match eliminates redundant second ByHeight(h+1) DB read!
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	tiMatched := NewTimestampIndex()
	tiUnhashed := NewTimestampIndex()
	prev := types.ZeroHash
	for h := uint64(1); h <= 5; h++ {
		m := makeMomentum(h, 1000+h*10, prev, types.ZeroHash)
		prev = m.Hash
		ov := storage.NewFlatOverlay(nil, nil, nil)
		ms := NewMomentumStoreOverlay(ov, nil, nil)
		if err := ms.SetFrontier(m); err != nil {
			t.Fatalf("SetFrontier(%d): %v", h, err)
		}
		if err := vs.Add(h, m.Hash, ms.FullChanges()); err != nil {
			t.Fatalf("vs.Add(%d): %v", h, err)
		}
		if err := tiMatched.AppendWithHash(h, m.TimestampUnix, m.Hash); err != nil {
			t.Fatalf("AppendWithHash(%d): %v", h, err)
		}
		if err := tiUnhashed.Append(h, m.TimestampUnix); err != nil {
			t.Fatalf("Append(%d): %v", h, err)
		}
	}

	view := vs.AcquireView()
	defer view.Release()

	// Matched frontier: only 2 Get calls ([0x00] Identifier + [0x02]||2 ByHeight(2); NO ByHeight(3)!).
	crMatched := &countingKVReader{inner: view}
	msMatched := NewMomentumStoreReader(crMatched, nil, nil, tiMatched)
	m2, err := msMatched.GetMomentumBeforeTime(1025)
	if err != nil || m2 == nil || m2.Height != 2 {
		t.Fatalf("msMatched.GetMomentumBeforeTime(1025) = (%v, %v), want h=2", m2, err)
	}
	if crMatched.gets != 2 {
		t.Fatalf("frontier-matched GetMomentumBeforeTime DB gets = %d, want 2 (no ByHeight(h+1) read)", crMatched.gets)
	}

	// Pre-genesis timestamp on matched frontier: only 1 Get call ([0x00] Identifier; NO ByHeight(1)!).
	crBeforeGen := &countingKVReader{inner: view}
	msBeforeGen := NewMomentumStoreReader(crBeforeGen, nil, nil, tiMatched)
	mNil, err := msBeforeGen.GetMomentumBeforeTime(1010)
	if err != nil || mNil != nil {
		t.Fatalf("msBeforeGen.GetMomentumBeforeTime(1010) = (%v, %v), want (nil, nil)", mNil, err)
	}
	if crBeforeGen.gets != 1 {
		t.Fatalf("frontier-matched pre-genesis GetMomentumBeforeTime DB gets = %d, want 1", crBeforeGen.gets)
	}

	// Unhashed/historical fallback still performs ByHeight(h+1) verification (3 Get calls).
	crFallback := &countingKVReader{inner: view}
	msFallback := NewMomentumStoreReader(crFallback, nil, nil, tiUnhashed)
	m2Fb, err := msFallback.GetMomentumBeforeTime(1025)
	if err != nil || m2Fb == nil || m2Fb.Height != 2 {
		t.Fatalf("msFallback.GetMomentumBeforeTime(1025) = (%v, %v), want h=2", m2Fb, err)
	}
	if crFallback.gets != 3 {
		t.Fatalf("unmatched fallback DB gets = %d, want 3 (includes ByHeight(h+1))", crFallback.gets)
	}
}

func TestSporkIndexBaseHeightAdvancesPastRecentHashWindow(t *testing.T) {
	idx := NewSporkIndex(nil)
	const totalHeights = uint64(maxSporkRecentHashes + 88) // 600 heights

	hashes := make([]types.Hash, totalHeights+1)
	for h := uint64(1); h <= totalHeights; h++ {
		var hhHash types.Hash
		binary.BigEndian.PutUint64(hhHash[24:32], h)
		hashes[h] = hhHash

		p := storage.NewPatch()
		p.Put([]byte{KeyFrontierIdentifier}, nom.SerializeHashHeightProto(types.HashHeight{
			Hash:   hhHash,
			Height: h,
		}))
		if h == 10 {
			recBytes, err := (SporkRecord{
				ID:                types.AcceleratorSpork,
				Name:              "accel",
				Activated:         true,
				EnforcementHeight: 20,
			}).EncodeABI()
			if err != nil {
				t.Fatalf("EncodeABI: %v", err)
			}
			k := NomSporkKey(types.AcceleratorSpork)
			p.Put(k[:], recBytes)
		}
		if err := idx.ApplyPatch(h, p); err != nil {
			t.Fatalf("ApplyPatch(%d): %v", h, err)
		}
	}

	wantBase := totalHeights - maxSporkRecentHashes // 88
	if got := idx.BaseHeight(); got != wantBase {
		t.Fatalf("SporkIndex.BaseHeight() = %d, want %d", got, wantBase)
	}

	// Rollback below new baseHeight MUST fail closed with ErrSporkRollbackBelowBase!
	if err := idx.RollbackTo(wantBase - 1); !errors.Is(err, ErrSporkRollbackBelowBase) {
		t.Fatalf("RollbackTo(%d) below base=%d err = %v, want ErrSporkRollbackBelowBase", wantBase-1, wantBase, err)
	}
	if idx.Height() != totalHeights {
		t.Fatalf("failed RollbackTo mutated height to %d", idx.Height())
	}

	// Rollback to exact baseHeight succeeds and restores exact baseHash!
	if err := idx.RollbackTo(wantBase); err != nil {
		t.Fatalf("RollbackTo(%d) at baseHeight failed: %v", wantBase, err)
	}
	if idx.Identifier() != (types.HashHeight{Hash: hashes[wantBase], Height: wantBase}) {
		t.Fatalf("Identifier after RollbackTo(%d) = %+v, want hash %s", wantBase, idx.Identifier(), hashes[wantBase])
	}
}

func TestMomentumStoreFrontierHeaderAndKVReader(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.VersionedOptions{
		FullDelete:          true,
		PreserveEmptyValues: true,
		RollbackLimit:       32,
	})
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	mp, err := NewMomentumPool(MomentumPoolConfig{NomStore: vs})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	makeMom := func(height uint64, prev types.Hash, nextPF uint64, headers int) *nom.Momentum {
		content := make(nom.MomentumContent, headers)
		for i := range content {
			var h types.Hash
			binary.BigEndian.PutUint64(h[:8], height)
			binary.BigEndian.PutUint64(h[8:16], uint64(i+1))
			var addr types.Address
			addr[0] = byte(i%200 + 1)
			content[i] = types.AccountHeader{
				Address:    addr,
				HashHeight: types.HashHeight{Hash: h, Height: uint64(i + 1)},
			}
		}
		m := &nom.Momentum{
			Version:         2,
			ChainIdentifier: 73404,
			PreviousHash:    prev,
			Height:          height,
			TimestampUnix:   1_770_000_000 + height*10,
			Content:         content,
			ChangesHash:     testHash(byte(height)),
			NextFusionPrice: nextPF,
			NextWorkPrice:   1_000,
		}
		m.Hash = m.ComputeHash()
		return m
	}

	m1 := makeMom(1, types.ZeroHash, 1_000, 0)
	m2 := makeMom(2, m1.Hash, 1_070, 250)
	for _, m := range []*nom.Momentum{m1, m2} {
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  storage.NewPatch(),
		}); err != nil {
			t.Fatalf("AddMomentumTransaction h=%d: %v", m.Height, err)
		}
	}

	ms, rel := mp.GetFrontierMomentumStore()
	defer rel()

	// FrontierHeader decodes metadata without Content and populates both local and pool caches.
	hdr, err := ms.FrontierHeader()
	if err != nil {
		t.Fatalf("FrontierHeader: %v", err)
	}
	if hdr == nil || hdr.Identifier() != m2.Identifier() || hdr.NextFusionPrice != 1_070 || hdr.ChainIdentifier != 73404 {
		t.Fatalf("unexpected FrontierHeader: %+v", hdr)
	}
	if len(hdr.Content) != 0 {
		t.Fatalf("FrontierHeader populated Content len=%d, want 0", len(hdr.Content))
	}

	// Second call and WithAccountOverlay child share the cached header pointer lock-free.
	hdr2, err := ms.FrontierHeader()
	if err != nil || hdr2 != hdr {
		t.Fatalf("expected cached FrontierHeader pointer reuse, got (%p, %v) want %p", hdr2, err, hdr)
	}
	ovAddr := testUserAddr(0x55)
	acctOv := storage.AcquireOverlay(ms.GetAccountStore(ovAddr).KVReader(), nil, nil)
	defer storage.ReleaseOverlay(acctOv)
	acctOv.Put([]byte{0x04, 'a'}, []byte("val-a"))
	acctOv.Put([]byte{0x04, 'b'}, []byte("val-b"))
	acctOv.Put([]byte{0x04, 'c'}, []byte("val-c"))

	acctWrapped := ms.WithAccountOverlay(ovAddr, acctOv)
	hdr3, err := acctWrapped.FrontierHeader()
	if err != nil || hdr3 != hdr {
		t.Fatalf("expected WithAccountOverlay cached FrontierHeader pointer reuse, got (%p, %v) want %p", hdr3, err, hdr)
	}
	// Verify WithAccountOverlay point reads and bounded iteration.
	ovPref := AccountStorePrefix(ovAddr)
	kB := append(append([]byte(nil), ovPref[:]...), 0x04, 'b')
	gotB, cB, err := acctWrapped.KVReader().Get(kB)
	if err != nil || !bytes.Equal(gotB, []byte("val-b")) {
		t.Fatalf("WithAccountOverlay.Get(b) = (%q, %v), want val-b", gotB, err)
	}
	if cB != nil {
		_ = cB.Close()
	}
	kLower := append(append([]byte(nil), ovPref[:]...), 0x04, 'a')
	kUpper := append(append([]byte(nil), ovPref[:]...), 0x04, 'c') // excludes 'c'
	it, err := acctWrapped.KVReader().NewIter(kLower, kUpper)
	if err != nil {
		t.Fatalf("WithAccountOverlay.NewIter: %v", err)
	}
	var iterKeys []byte
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		iterKeys = append(iterKeys, k[len(k)-1])
	}
	if !bytes.Equal(iterKeys, []byte{'a', 'b'}) {
		t.Fatalf("WithAccountOverlay forward iter = %q, want ab", iterKeys)
	}
	if !it.Last() || it.Key()[len(it.Key())-1] != 'b' {
		t.Fatalf("WithAccountOverlay Last() = (%v, %x), want 'b'", it.Valid(), it.Key())
	}
	if !it.SeekLT(kB) || it.Key()[len(it.Key())-1] != 'a' {
		t.Fatalf("WithAccountOverlay SeekLT(b) = (%v, %x), want 'a'", it.Valid(), it.Key())
	}
	if !it.SeekGE(kB) || it.Key()[len(it.Key())-1] != 'b' {
		t.Fatalf("WithAccountOverlay SeekGE(b) = (%v, %x), want 'b'", it.Valid(), it.Key())
	}
	_ = it.Close()

	// General WithReader MUST NOT inherit cached frontier headers when a replacement
	// reader masks [0x02]||height while still delegating [0x00] (Identifier).
	masked := ms.WithReader(&maskHeightRecordReader{inner: ms.KVReader(), maskHeight: m2.Height})
	hdrMasked, err := masked.FrontierHeader()
	if err != nil || hdrMasked != nil {
		t.Fatalf("masked WithReader.FrontierHeader() = (%+v, %v), want (nil, nil) matching HeaderByHeight", hdrMasked, err)
	}
	byHMasked, err := masked.HeaderByHeight(m2.Height)
	if err != nil || byHMasked != nil {
		t.Fatalf("masked WithReader.HeaderByHeight(%d) = (%+v, %v), want (nil, nil)", m2.Height, byHMasked, err)
	}

	// KVReader returns raw [0x01]||hash height bytes directly without decoding MomentumProto.
	var hashKey [1 + types.HashSize]byte
	hashKey[0] = PrefixHeightByHash
	copy(hashKey[1:], m2.Hash[:])
	rawH, closer, err := ms.KVReader().Get(hashKey[:])
	if err != nil {
		t.Fatalf("KVReader.Get(HeightByHash): %v", err)
	}
	if closer != nil {
		_ = closer.Close()
	}
	if len(rawH) != 8 || binary.BigEndian.Uint64(rawH) != 2 {
		t.Fatalf("KVReader HeightByHash = %x, want be_u64(2)", rawH)
	}

	// Scope shared header cache by pinned view epoch: pin a reader BEFORE Pop,
	// pop M2, re-add M2 with the exact same (Hash, Height) and a DIFFERENT Signature,
	// then let the old pinned view read FrontierHeader() — a fresh view MUST observe
	// the new Signature, never the old cached header.
	m2.Signature = bytes.Repeat([]byte{0x11}, 64)
	if err := mp.Pop(); err != nil {
		t.Fatalf("Pop before sig test: %v", err)
	}
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2.Copy()},
		Changes:  storage.NewPatch(),
	}); err != nil {
		t.Fatalf("AddMomentumTransaction m2 sig1: %v", err)
	}
	oldMS, relOld := mp.GetFrontierMomentumStore()
	defer relOld()

	if err := mp.Pop(); err != nil {
		t.Fatalf("Pop sig1: %v", err)
	}
	m2Sig2 := m2.Copy()
	m2Sig2.Signature = bytes.Repeat([]byte{0x22}, 64)
	if m2Sig2.ComputeHash() != m2.Hash {
		t.Fatalf("signature change unexpectedly altered momentum hash")
	}
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2Sig2},
		Changes:  storage.NewPatch(),
	}); err != nil {
		t.Fatalf("AddMomentumTransaction m2 sig2: %v", err)
	}

	// Old pinned view decodes AFTER the Pop+re-add (attempting to publish old epoch).
	oldHdr, err := oldMS.FrontierHeader()
	if err != nil || oldHdr == nil || !bytes.Equal(oldHdr.Signature, bytes.Repeat([]byte{0x11}, 64)) {
		t.Fatalf("old pinned FrontierHeader signature = %x (err=%v), want 0x11*64", oldHdr.Signature, err)
	}

	// Fresh view MUST see sig2, never sig1!
	newMS, relNew := mp.GetFrontierMomentumStore()
	defer relNew()
	newHdr, err := newMS.FrontierHeader()
	if err != nil || newHdr == nil || !bytes.Equal(newHdr.Signature, bytes.Repeat([]byte{0x22}, 64)) {
		t.Fatalf("new FrontierHeader signature = %x (err=%v), want 0x22*64", newHdr.Signature, err)
	}

	// Pop invalidates MomentumPool's frontier header cache cleanly.
	if err := mp.Pop(); err != nil {
		t.Fatalf("Pop: %v", err)
	}
	msAfter, relAfter := mp.GetFrontierMomentumStore()
	defer relAfter()
	hdrAfter, err := msAfter.FrontierHeader()
	if err != nil || hdrAfter == nil || hdrAfter.Identifier() != m1.Identifier() || hdrAfter.NextFusionPrice != 1_000 {
		t.Fatalf("FrontierHeader after Pop = (%+v, %v), want m1", hdrAfter, err)
	}
}

type maskHeightRecordReader struct {
	inner      storage.KVReader
	maskHeight uint64
}

func (r *maskHeightRecordReader) Get(key []byte) ([]byte, io.Closer, error) {
	if len(key) == 9 && key[0] == PrefixEntryByHeight && binary.BigEndian.Uint64(key[1:9]) == r.maskHeight {
		return nil, nopCloser{}, storage.ErrNotFound
	}
	return r.inner.Get(key)
}

func (r *maskHeightRecordReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	return r.inner.NewIter(lower, upper)
}

func TestMomentumStoreFrontierParentPricesCacheAndHeaderByHash(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.VersionedOptions{
		FullDelete:          true,
		PreserveEmptyValues: true,
		RollbackLimit:       32,
	})
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	mp, err := NewMomentumPool(MomentumPoolConfig{NomStore: vs})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	makeMom := func(height uint64, prev types.Hash, nextPF, nextPW uint64) *nom.Momentum {
		m := &nom.Momentum{
			Version:         2,
			ChainIdentifier: 73404,
			PreviousHash:    prev,
			Height:          height,
			TimestampUnix:   1_770_000_000 + height*10,
			Content: nom.MomentumContent{
				{Address: testUserAddr(byte(height)), HashHeight: types.HashHeight{Hash: testHash(byte(height)), Height: 1}},
			},
			ChangesHash:     testHash(byte(height + 100)),
			NextFusionPrice: nextPF,
			NextWorkPrice:   nextPW,
		}
		m.Hash = m.ComputeHash()
		return m
	}

	m1 := makeMom(1, types.ZeroHash, 1_000, 1_000)
	m2 := makeMom(2, m1.Hash, 1_234, 2_345)
	m3 := makeMom(3, m2.Hash, 1_500, 3_000)
	for _, m := range []*nom.Momentum{m1, m2, m3} {
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  storage.NewPatch(),
		}); err != nil {
			t.Fatalf("AddMomentumTransaction h=%d: %v", m.Height, err)
		}
	}

	ms1, rel1 := mp.GetFrontierMomentumStore()
	defer rel1()

	// HeaderByHash matches ByHash metadata with Content omitted.
	hbh, err := ms1.HeaderByHash(m2.Hash)
	if err != nil || hbh == nil || hbh.Identifier() != m2.Identifier() || hbh.NextFusionPrice != 1_234 || len(hbh.Content) != 0 {
		t.Fatalf("HeaderByHash(m2) = (%+v, %v), want header-only m2", hbh, err)
	}

	// First FrontierParentPrices populates the pool-level cache with m2's prices.
	pF, pW, ok, err := ms1.FrontierParentPrices()
	if err != nil || !ok || pF != 1_234 || pW != 2_345 {
		t.Fatalf("FrontierParentPrices = (%d, %d, %v, %v), want (1234, 2345, true, nil)", pF, pW, ok, err)
	}

	// Second FrontierView-backed MomentumStore must hit the shared frontierHdrCache
	// with zero PrefixEntryByHeight reads.
	ms2, rel2 := mp.GetFrontierMomentumStore()
	defer rel2()
	pF2, pW2, ok2, err := ms2.FrontierParentPrices()
	if err != nil || !ok2 || pF2 != 1_234 || pW2 != 2_345 {
		t.Fatalf("cached FrontierParentPrices = (%d, %d, %v, %v), want (1234, 2345, true, nil)", pF2, pW2, ok2, err)
	}

	// Wrapping ms2 with WithAccountOverlay inherits the cached parent prices.
	acctOv := storage.NewFlatOverlay(ms2.GetAccountStore(testUserAddr(0x55)).KVReader(), nil, nil)
	ovMS := ms2.WithAccountOverlay(testUserAddr(0x55), acctOv)
	pFOv, pWOv, okOv, err := ovMS.FrontierParentPrices()
	if err != nil || !okOv || pFOv != 1_234 || pWOv != 2_345 {
		t.Fatalf("WithAccountOverlay FrontierParentPrices = (%d, %d, %v, %v)", pFOv, pWOv, okOv, err)
	}

	// Arbitrary WithReader masking height 2 MUST NOT inherit the cached parent prices.
	maskedMS := ms2.WithReader(&maskHeightRecordReader{inner: ms2.KVReader(), maskHeight: 2})
	if _, _, okMasked, err := maskedMS.FrontierParentPrices(); err != nil || okMasked {
		t.Fatalf("masked WithReader FrontierParentPrices = (ok=%v, err=%v), want (false, nil)", okMasked, err)
	}

	// Pop invalidates cached parent prices cleanly (new frontier is m2, parent is m1).
	if err := mp.Pop(); err != nil {
		t.Fatalf("Pop: %v", err)
	}
	ms3, rel3 := mp.GetFrontierMomentumStore()
	defer rel3()
	pF3, pW3, ok3, err := ms3.FrontierParentPrices()
	if err != nil || !ok3 || pF3 != 1_000 || pW3 != 1_000 {
		t.Fatalf("FrontierParentPrices after Pop = (%d, %d, %v, %v), want (1000, 1000, true, nil)", pF3, pW3, ok3, err)
	}
}

func TestMomentumStoreWithAccountOverlayCrossPrefixIter(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()

	addrA := testUserAddr(0x10)
	addrB := testUserAddr(0x20)
	addrC := testUserAddr(0x30)

	fullKey := func(addr types.Address, suffix byte) []byte {
		p := AccountStorePrefix(addr)
		out := make([]byte, len(p)+1)
		copy(out, p[:])
		out[len(p)] = suffix
		return out
	}

	// Populate base engine across 3 adjacent accounts A < B < C.
	wb := eng.NewBatch()
	_ = wb.Set(fullKey(addrA, 0x01), []byte("A1"))
	_ = wb.Set(fullKey(addrB, 0x01), []byte("B1-base"))
	_ = wb.Set(fullKey(addrB, 0x02), []byte("B2-base-deleted"))
	_ = wb.Set(fullKey(addrC, 0x01), []byte("C1"))
	if err := wb.Commit(false); err != nil {
		t.Fatalf("Commit base: %v", err)
	}
	_ = wb.Close()

	baseMS := NewMomentumStoreReader(eng, nil, nil, nil)
	acctOv := storage.NewFlatOverlay(baseMS.GetAccountStore(addrB).KVReader(), nil, nil)
	acctOv.Put([]byte{0x01}, []byte("B1-overlay"))
	acctOv.Delete([]byte{0x02})
	acctOv.Put([]byte{0x03}, []byte("B3-overlay"))

	ovMS := baseMS.WithAccountOverlay(addrB, acctOv)
	kv := ovMS.KVReader()

	// Span across ALL accounts ([0x03]..[0x04]): starts BEFORE addrB and ends AFTER addrB.
	it, err := kv.NewIter([]byte{PrefixMomentumAccountStore}, []byte{PrefixMomentumAccountStore + 1})
	if err != nil {
		t.Fatalf("NewIter cross-prefix: %v", err)
	}
	defer it.Close()

	wantVals := []string{"A1", "B1-overlay", "B3-overlay", "C1"}
	var gotFwd []string
	for ok := it.First(); ok; ok = it.Next() {
		gotFwd = append(gotFwd, string(it.Value()))
	}
	if !slices.Equal(gotFwd, wantVals) {
		t.Fatalf("forward cross-prefix iter = %v, want %v", gotFwd, wantVals)
	}

	var gotRev []string
	for ok := it.Last(); ok; ok = it.Prev() {
		gotRev = append(gotRev, string(it.Value()))
	}
	wantRev := []string{"C1", "B3-overlay", "B1-overlay", "A1"}
	if !slices.Equal(gotRev, wantRev) {
		t.Fatalf("reverse cross-prefix iter = %v, want %v", gotRev, wantRev)
	}

	if !it.SeekGE(fullKey(addrB, 0x02)) || string(it.Value()) != "B3-overlay" {
		t.Fatalf("SeekGE(B2) = (valid=%v, val=%q), want B3-overlay", it.Valid(), string(it.Value()))
	}
	if !it.SeekLT(fullKey(addrC, 0x01)) || string(it.Value()) != "B3-overlay" {
		t.Fatalf("SeekLT(C1) = (valid=%v, val=%q), want B3-overlay", it.Valid(), string(it.Value()))
	}
	if !it.SeekLT(fullKey(addrB, 0x01)) || string(it.Value()) != "A1" {
		t.Fatalf("SeekLT(B1) = (valid=%v, val=%q), want A1", it.Valid(), string(it.Value()))
	}
}

func TestAccountOverrideKVReaderEmptyUpperBound(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()

	addrA := testUserAddr(0x10)
	addrB := testUserAddr(0x20)
	addrC := testUserAddr(0x30)

	fullKey := func(addr types.Address, suffix byte) []byte {
		p := AccountStorePrefix(addr)
		out := make([]byte, len(p)+1)
		copy(out, p[:])
		out[len(p)] = suffix
		return out
	}

	wb := eng.NewBatch()
	_ = wb.Set([]byte{}, []byte("EMPTY-KEY"))
	_ = wb.Set(fullKey(addrA, 0x01), []byte("A1"))
	_ = wb.Set(fullKey(addrB, 0x01), []byte("B1-base"))
	_ = wb.Set(fullKey(addrC, 0x01), []byte("C1"))
	if err := wb.Commit(false); err != nil {
		t.Fatalf("Commit base: %v", err)
	}
	_ = wb.Close()

	baseMS := NewMomentumStoreReader(eng, nil, nil, nil)
	ovParentMS := NewMomentumStoreOverlay(storage.NewFlatOverlay(eng, nil, nil), nil, nil)
	acctOv := storage.NewFlatOverlay(baseMS.GetAccountStore(addrB).KVReader(), nil, nil)
	acctOv.Put([]byte{0x01}, []byte("B1-overlay"))
	acctOv.Put([]byte{0x02}, []byte("B2-overlay"))

	emptyRanges := []struct {
		name  string
		lower []byte
		upper []byte
	}{
		{name: "nil_lower_empty_upper", lower: nil, upper: []byte{}},
		{name: "empty_lower_empty_upper", lower: []byte{}, upper: []byte{}},
		{name: "before_lower_empty_upper", lower: fullKey(addrA, 0x01), upper: []byte{}},
		{name: "mid_lower_empty_upper", lower: fullKey(addrB, 0x01), upper: []byte{}},
		{name: "after_lower_empty_upper", lower: fullKey(addrC, 0x01), upper: []byte{}},
		{name: "equal_bounds_mid", lower: fullKey(addrB, 0x01), upper: fullKey(addrB, 0x01)},
		{name: "inverted_bounds_mid", lower: fullKey(addrB, 0x02), upper: fullKey(addrB, 0x01)},
		{name: "inverted_bounds_cross", lower: fullKey(addrC, 0x01), upper: fullKey(addrA, 0x01)},
	}
	for _, parentCase := range []struct {
		name   string
		parent *MomentumStore
	}{
		{name: "mem_parent", parent: baseMS},
		{name: "flat_overlay_parent", parent: ovParentMS},
	} {
		t.Run(parentCase.name, func(t *testing.T) {
			kv := parentCase.parent.WithAccountOverlay(addrB, acctOv).KVReader()
			for _, tc := range emptyRanges {
				t.Run(tc.name, func(t *testing.T) {
					it, err := kv.NewIter(tc.lower, tc.upper)
					if err != nil {
						t.Fatalf("NewIter(%v, %v): %v", tc.lower, tc.upper, err)
					}
					defer it.Close()
					if it.First() {
						t.Fatalf("First() = true (key=%x, val=%q), want false for empty range", it.Key(), it.Value())
					}
					if it.Last() {
						t.Fatalf("Last() = true (key=%x, val=%q), want false for empty range", it.Key(), it.Value())
					}
					if it.SeekGE(nil) {
						t.Fatalf("SeekGE(nil) = true, want false for empty range")
					}
					if it.SeekGE(fullKey(addrA, 0x01)) {
						t.Fatalf("SeekGE(A1) = true, want false for empty range")
					}
					if it.SeekLT([]byte{0xff}) {
						t.Fatalf("SeekLT(0xff) = true, want false for empty range")
					}
					if it.Valid() {
						t.Fatalf("Valid() = true, want false")
					}
					if err := it.Error(); err != nil {
						t.Fatalf("Error() = %v, want nil", err)
					}
				})
			}
		})
	}

	ovMS := baseMS.WithAccountOverlay(addrB, acctOv)
	kv := ovMS.KVReader()

	// Verify nil upper remains unbounded for both nil and []byte{} lower bounds,
	// including the empty key []byte{} and overlaid addrB entries.
	wantAll := []string{"EMPTY-KEY", "A1", "B1-overlay", "B2-overlay", "C1"}
	for _, tc := range []struct {
		name  string
		lower []byte
	}{
		{name: "nil_lower_unbounded", lower: nil},
		{name: "empty_lower_unbounded", lower: []byte{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it, err := kv.NewIter(tc.lower, nil)
			if err != nil {
				t.Fatalf("NewIter(%v, nil): %v", tc.lower, err)
			}
			defer it.Close()
			var got []string
			for ok := it.First(); ok; ok = it.Next() {
				got = append(got, string(it.Value()))
			}
			if !slices.Equal(got, wantAll) {
				t.Fatalf("forward values = %v, want %v", got, wantAll)
			}
		})
	}

	// Direct newAccountIter check with non-nil empty upper and lower == upper.
	ovReader := &accountOverrideKVReader{
		parent:      baseMS.KVReader(),
		addrPrefix:  AccountStorePrefix(addrB),
		acctOverlay: acctOv,
	}
	addrEnd := storage.PrefixUpperBound(ovReader.addrPrefix[:])
	for _, upper := range [][]byte{{}, ovReader.addrPrefix[:]} {
		it, err := ovReader.newAccountIter(ovReader.addrPrefix[:], upper, addrEnd)
		if err != nil {
			t.Fatalf("newAccountIter(prefix, %x): %v", upper, err)
		}
		if it.First() || it.Last() {
			t.Fatalf("newAccountIter(prefix, %x) yielded keys, want empty", upper)
		}
		_ = it.Close()
	}
}

func TestAccountStoreAndMailboxNewIterEmptyUpperBound(t *testing.T) {
	addr := testUserAddr(0x42)

	assertEmptyIter := func(t *testing.T, it storage.KVIterator, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("NewIter: %v", err)
		}
		defer it.Close()
		if it.First() {
			t.Fatalf("First() = true (key=%x, val=%q), want false", it.Key(), it.Value())
		}
		if it.Last() {
			t.Fatalf("Last() = true (key=%x, val=%q), want false", it.Key(), it.Value())
		}
		if it.SeekGE(nil) || it.SeekLT([]byte{0xff}) {
			t.Fatalf("Seek on empty range returned true")
		}
		if err := it.Error(); err != nil {
			t.Fatalf("Error() = %v, want nil", err)
		}
	}

	for _, prefix := range [][]byte{nil, []byte("acct:")} {
		pName := "empty_prefix"
		if len(prefix) > 0 {
			pName = "prefixed"
		}
		t.Run("AccountStore_"+pName, func(t *testing.T) {
			eng := storage.NewMemEngine()
			defer eng.Close()
			wb := eng.NewBatch()
			_ = wb.Set(storage.AppendPrefixedKey(nil, prefix, []byte{0x04, 0x01}), []byte("v1"))
			_ = wb.Set(storage.AppendPrefixedKey(nil, prefix, []byte{0x04, 0x02}), []byte("v2"))
			if err := wb.Commit(false); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			_ = wb.Close()

			roStore := &AccountStore{address: addr, reader: eng}
			roStore.setPrefix(prefix)
			ov := storage.NewFlatOverlay(eng, nil, nil)
			ov.Put(storage.AppendPrefixedKey(nil, prefix, []byte{0x04, 0x03}), []byte("v3"))
			rwStore := NewAccountStorePrefixedOverlay(addr, ov, prefix)

			for _, s := range []*AccountStore{roStore, rwStore} {
				for _, tc := range []struct{ lower, upper []byte }{
					{nil, []byte{}},
					{[]byte{}, []byte{}},
					{[]byte{0x04}, []byte{}},
					{[]byte{0x04, 0x02}, []byte{0x04, 0x02}},
					{[]byte{0x04, 0x02}, []byte{0x04, 0x01}},
				} {
					it, err := s.newIter(tc.lower, tc.upper, nil)
					assertEmptyIter(t, it, err)
				}
				// Unbounded nil upper still returns keys.
				it, err := s.newIter(nil, nil, nil)
				if err != nil {
					t.Fatalf("unbounded newIter: %v", err)
				}
				if !it.First() {
					t.Fatalf("unbounded newIter returned empty")
				}
				_ = it.Close()
			}
		})

		t.Run("AccountMailbox_"+pName, func(t *testing.T) {
			eng := storage.NewMemEngine()
			defer eng.Close()
			wb := eng.NewBatch()
			_ = wb.Set(storage.AppendPrefixedKey(nil, prefix, []byte{0x05, 0x01}), []byte("m1"))
			if err := wb.Commit(false); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			_ = wb.Close()

			roMB := &AccountMailbox{address: addr, reader: eng}
			roMB.setPrefix(prefix)
			ov := storage.NewFlatOverlay(eng, nil, nil)
			ov.Put(storage.AppendPrefixedKey(nil, prefix, []byte{0x05, 0x02}), []byte("m2"))
			rwMB := NewAccountMailboxOverlay(addr, ov, prefix)

			for _, mb := range []*AccountMailbox{roMB, rwMB} {
				for _, tc := range []struct{ lower, upper []byte }{
					{nil, []byte{}},
					{[]byte{}, []byte{}},
					{[]byte{0x05}, []byte{}},
					{[]byte{0x05, 0x02}, []byte{0x05, 0x01}},
				} {
					it, err := mb.newIter(tc.lower, tc.upper)
					assertEmptyIter(t, it, err)
				}
				it, err := mb.newIter(nil, nil)
				if err != nil {
					t.Fatalf("unbounded mailbox newIter: %v", err)
				}
				if !it.First() {
					t.Fatalf("unbounded mailbox newIter returned empty")
				}
				_ = it.Close()
			}
		})
	}
}
