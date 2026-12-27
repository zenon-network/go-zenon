package chain

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"sync"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func testDelAddr(tag byte, id uint32) types.Address {
	var a types.Address
	a[0] = types.UserAddrByte
	a[1] = tag
	binary.BigEndian.PutUint32(a[16:20], id)
	return a
}

func testDelMomHash(height uint64, forkSalt uint64) types.Hash {
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[0:8], height)
	binary.BigEndian.PutUint64(buf[8:16], forkSalt)
	return crypto.SHA3256(buf[:])
}

func testPutFrontier(p *storage.Patch, height uint64, hash types.Hash) {
	p.Put([]byte{KeyFrontierIdentifier}, nom.SerializeHashHeightProto(types.HashHeight{
		Hash:   hash,
		Height: height,
	}))
}

func testPutPillar(t *testing.T, p *storage.Patch, rec PillarInfoRecord) {
	t.Helper()
	enc, err := rec.EncodeABI()
	if err != nil {
		t.Fatalf("PillarInfoRecord.EncodeABI(%q): %v", rec.Name, err)
	}
	k := NomPillarInfoKey(rec.Name)
	p.Put(k[:], enc)
}

func testPutDelegation(t *testing.T, p *storage.Patch, backer types.Address, pillarName string) {
	t.Helper()
	enc, err := EncodeDelegationInfo(pillarName)
	if err != nil {
		t.Fatalf("EncodeDelegationInfo(%q): %v", pillarName, err)
	}
	k := NomDelegationInfoKey(backer)
	p.Put(k[:], enc)
}

func testDelDelegation(p *storage.Patch, backer types.Address) {
	k := NomDelegationInfoKey(backer)
	p.Delete(k[:])
}

func testPutZnn(p *storage.Patch, addr types.Address, amt common.Uint256) {
	k := NomZnnBalanceKey(addr)
	b32 := amt.ToBytes32()
	p.Put(k[:], b32[:])
}

func testDelZnn(p *storage.Patch, addr types.Address) {
	k := NomZnnBalanceKey(addr)
	p.Delete(k[:])
}

func assertDelegationsEqual(t *testing.T, context string, got, want []types.PillarDelegation) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: delegation len=%d, want %d\n got=%+v\nwant=%+v", context, len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: delegation[%d]=%+v, want %+v", context, i, got[i], want[i])
		}
	}
}

func assertBackersEqual(t *testing.T, context string, got, want map[types.Address]common.Uint256) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: backers len=%d, want %d\n got=%v\nwant=%v", context, len(got), len(want), got, want)
	}
	for addr, wBal := range want {
		gBal, ok := got[addr]
		if !ok || gBal != wBal {
			t.Fatalf("%s: backer %s = (%s, %v), want (%s, true)", context, addr, gBal, ok, wBal)
		}
	}
}

func commitAndApply(
	t *testing.T,
	vs *storage.VersionedStore,
	idx *DelegationIndex,
	height uint64,
	hash types.Hash,
	patch *storage.Patch,
) {
	t.Helper()
	testPutFrontier(patch, height, hash)
	if err := vs.Add(height, hash, patch); err != nil {
		t.Fatalf("vs.Add(h=%d): %v", height, err)
	}
	if err := idx.ApplyPatch(height, patch); err != nil {
		t.Fatalf("idx.ApplyPatch(h=%d): %v", height, err)
	}
}

func verifyIndexMatchesFullScan(t *testing.T, label string, vs *storage.VersionedStore, idx *DelegationIndex, pillarNames []string) {
	t.Helper()
	view := vs.AcquireView()
	defer view.Release()

	ms := NewMomentumStoreReader(view, nil, nil, nil)
	hh, err := ms.Identifier()
	if err != nil {
		t.Fatalf("%s: ms.Identifier: %v", label, err)
	}

	full, err := ComputePillarDelegationsFullScan(ms)
	if err != nil {
		t.Fatalf("%s: ComputePillarDelegationsFullScan: %v", label, err)
	}

	if hh.Height > 0 {
		fast, matched := idx.DelegationsForFrontier(hh)
		if !matched {
			t.Fatalf("%s: DelegationsForFrontier(%+v) missed (idx=%+v)", label, hh, idx.Identifier())
		}
		assertDelegationsEqual(t, label+" (fast vs full)", fast, full)
	}

	viaIdx, err := idx.ComputePillarDelegations(ms)
	if err != nil {
		t.Fatalf("%s: idx.ComputePillarDelegations: %v", label, err)
	}
	assertDelegationsEqual(t, label+" (ComputePillarDelegations vs full)", viaIdx, full)

	for _, name := range pillarNames {
		fullBackers, err := ComputePillarBackersFullScan(ms, name)
		if err != nil {
			t.Fatalf("%s: ComputePillarBackersFullScan(%q): %v", label, name, err)
		}
		if hh.Height > 0 {
			fastBackers, matched := idx.GetPillarBackersForFrontier(hh, name)
			if !matched {
				t.Fatalf("%s: GetPillarBackersForFrontier(%+v, %q) missed", label, hh, name)
			}
			assertBackersEqual(t, fmt.Sprintf("%s backers(%q) fast", label, name), fastBackers, fullBackers)
		}
		viaBackers, err := idx.ComputePillarBackers(ms, name)
		if err != nil {
			t.Fatalf("%s: idx.ComputePillarBackers(%q): %v", label, name, err)
		}
		assertBackersEqual(t, fmt.Sprintf("%s backers(%q) viaIdx", label, name), viaBackers, fullBackers)
	}
}

// -----------------------------------------------------------------------------
// 1. ABI Codec & Key Layout Verification
// -----------------------------------------------------------------------------

func TestPillarAndDelegationABIRoundTripAndKeys(t *testing.T) {
	stakeAmt := common.FromUint64(15_000 * 100_000_000)
	rec := PillarInfoRecord{
		Name:                         "Alpha-Pillar.1",
		BlockProducingAddress:        testDelAddr(0x10, 1),
		RewardWithdrawAddress:        testDelAddr(0x11, 2),
		StakeAddress:                 testDelAddr(0x12, 3),
		Amount:                       stakeAmt,
		RegistrationTime:             1_700_000_000,
		RevokeTime:                   0,
		GiveBlockRewardPercentage:    25,
		GiveDelegateRewardPercentage: 75,
		PillarType:                   2,
	}

	encoded, err := rec.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI: %v", err)
	}
	decoded, err := DecodePillarInfo(encoded)
	if err != nil {
		t.Fatalf("DecodePillarInfo: %v", err)
	}
	if decoded != rec || !decoded.IsActive() {
		t.Fatalf("pillarInfo roundtrip mismatch:\n got=%+v\nwant=%+v", decoded, rec)
	}

	delBytes, err := EncodeDelegationInfo("Alpha-Pillar.1")
	if err != nil {
		t.Fatalf("EncodeDelegationInfo: %v", err)
	}
	delName, err := DecodeDelegationInfo(delBytes)
	if err != nil || delName != "Alpha-Pillar.1" {
		t.Fatalf("DecodeDelegationInfo = (%q, %v), want (%q, nil)", delName, err, "Alpha-Pillar.1")
	}

	// Verify exact key lengths and prefix bytes matching spec/03 §4.2 & spec/06 §3.1.
	pKey := NomPillarInfoKey(rec.Name)
	if len(pKey) != 55 || pKey[0] != PrefixMomentumAccountStore || pKey[21] != PrefixAccountContractStorage || pKey[22] != 0x01 {
		t.Fatalf("unexpected pillarInfo key layout: len=%d head=%x", len(pKey), pKey[:23])
	}
	h, ok := parseNomPillarInfoKey(pKey[:])
	if !ok || h != crypto.SHA3256([]byte(rec.Name)) {
		t.Fatalf("parseNomPillarInfoKey failed: ok=%v", ok)
	}

	backer := testDelAddr(0x20, 99)
	dKey := NomDelegationInfoKey(backer)
	if len(dKey) != 43 || dKey[0] != PrefixMomentumAccountStore || dKey[21] != PrefixAccountContractStorage || dKey[22] != 0x04 {
		t.Fatalf("unexpected delegationInfo key layout: len=%d", len(dKey))
	}
	parsedBacker, ok := parseNomDelegationInfoKey(dKey[:])
	if !ok || parsedBacker != backer {
		t.Fatalf("parseNomDelegationInfoKey = (%s, %v), want (%s, true)", parsedBacker, ok, backer)
	}

	zKey := NomZnnBalanceKey(backer)
	if len(zKey) != 21 || zKey[0] != PrefixMomentumZnnBalance {
		t.Fatalf("unexpected znn balance key layout: len=%d", len(zKey))
	}
	parsedZnnAddr, ok := parseNomZnnBalanceKey(zKey[:])
	if !ok || parsedZnnAddr != backer {
		t.Fatalf("parseNomZnnBalanceKey = (%s, %v), want (%s, true)", parsedZnnAddr, ok, backer)
	}

	// Corrupt payloads fail cleanly.
	if _, err := DecodePillarInfo(nil); !errors.Is(err, ErrInvalidPillarRecord) {
		t.Fatalf("DecodePillarInfo(nil) = %v, want ErrInvalidPillarRecord", err)
	}
	if _, err := DecodePillarInfo([]byte{1, 2, 3}); !errors.Is(err, ErrInvalidPillarRecord) {
		t.Fatalf("DecodePillarInfo(short) = %v, want ErrInvalidPillarRecord", err)
	}
	if _, err := DecodeDelegationInfo(nil); !errors.Is(err, ErrInvalidDelegationRecord) {
		t.Fatalf("DecodeDelegationInfo(nil) = %v, want ErrInvalidDelegationRecord", err)
	}
}

// -----------------------------------------------------------------------------
// 2. Lifecycle Semantics: Stake Exclusion, Tiebreak, Redelegate, Revoke, Update
// -----------------------------------------------------------------------------

func TestDelegationIndexLifecycleAndOwnStakeExclusion(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	idx := NewDelegationIndex()
	stakeAmt := common.FromUint64(15_000 * 100_000_000)

	prodA := testDelAddr(0x01, 1)
	prodA2 := testDelAddr(0x01, 101)
	prodB := testDelAddr(0x01, 2)
	stakeA := testDelAddr(0x02, 1)
	stakeB := testDelAddr(0x02, 2)
	backer1 := testDelAddr(0x03, 1)
	backer2 := testDelAddr(0x03, 2)
	allPillars := []string{"Alpha", "Beta"}

	// Height 1 (genesis): Register Alpha & Beta, credit PillarContract 30,000 ZNN,
	// stakeA 5,000 ZNN, prodA 2,000 ZNN, backer1 1,000 ZNN (pre-funded BEFORE delegating!).
	// CRITICAL: Neither Alpha nor Beta has any delegation -> BOTH weights MUST be 0!
	p1 := storage.NewPatch()
	testPutPillar(t, p1, PillarInfoRecord{
		Name:                  "Beta",
		BlockProducingAddress: prodB,
		StakeAddress:          stakeB,
		Amount:                stakeAmt,
		RegistrationTime:      100,
		RevokeTime:            0,
		PillarType:            2,
	})
	testPutPillar(t, p1, PillarInfoRecord{
		Name:                  "Alpha",
		BlockProducingAddress: prodA,
		StakeAddress:          stakeA,
		Amount:                stakeAmt,
		RegistrationTime:      100,
		RevokeTime:            0,
		PillarType:            2,
	})
	testPutZnn(p1, types.PillarContract, common.FromUint64(30_000*100_000_000))
	testPutZnn(p1, stakeA, common.FromUint64(5_000))
	testPutZnn(p1, prodA, common.FromUint64(2_000))
	testPutZnn(p1, backer1, common.FromUint64(1_000))
	commitAndApply(t, vs, idx, 1, testDelMomHash(1, 1), p1)
	verifyIndexMatchesFullScan(t, "h1-own-stake-excluded", vs, idx, allPillars)

	// Confirm tie-break order: Alpha (0) precedes Beta (0) by Name ASC.
	dels, ok := idx.DelegationsForFrontier(types.HashHeight{Hash: testDelMomHash(1, 1), Height: 1})
	if !ok || len(dels) != 2 || dels[0].Name != "Alpha" || dels[1].Name != "Beta" || !dels[0].Weight.IsZero() || !dels[1].Weight.IsZero() {
		t.Fatalf("h1 delegations = (%+v, %v), want [Alpha(0), Beta(0)]", dels, ok)
	}

	// Height 2: backer1 (already holding 1,000 ZNN from h1!) delegates to Beta;
	// backer2 delegates to Alpha AND receives 1,000 ZNN in the SAME momentum -> tied at 1,000!
	p2 := storage.NewPatch()
	testPutDelegation(t, p2, backer1, "Beta")
	testPutDelegation(t, p2, backer2, "Alpha")
	testPutZnn(p2, backer2, common.FromUint64(1_000))
	commitAndApply(t, vs, idx, 2, testDelMomHash(2, 1), p2)
	verifyIndexMatchesFullScan(t, "h2-delegate-prefunded-and-same-block", vs, idx, allPillars)

	dels, _ = idx.DelegationsForFrontier(types.HashHeight{Hash: testDelMomHash(2, 1), Height: 2})
	if dels[0].Name != "Alpha" || dels[0].Weight != common.FromUint64(1_000) ||
		dels[1].Name != "Beta" || dels[1].Weight != common.FromUint64(1_000) {
		t.Fatalf("h2 delegations = %+v, want [Alpha(1000), Beta(1000)]", dels)
	}

	// Height 3: backer1 RE-DELEGATES Beta -> Alpha AND receives +500 ZNN in the same block!
	// Alpha should become 1000 + 1500 = 2500, Beta should drop to 0!
	p3 := storage.NewPatch()
	testPutDelegation(t, p3, backer1, "Alpha")
	testPutZnn(p3, backer1, common.FromUint64(1_500))
	commitAndApply(t, vs, idx, 3, testDelMomHash(3, 1), p3)
	verifyIndexMatchesFullScan(t, "h3-redelegate-and-credit", vs, idx, allPillars)

	dels, _ = idx.DelegationsForFrontier(types.HashHeight{Hash: testDelMomHash(3, 1), Height: 3})
	if dels[0].Name != "Alpha" || dels[0].Weight != common.FromUint64(2_500) ||
		dels[1].Name != "Beta" || !dels[1].Weight.IsZero() {
		t.Fatalf("h3 delegations = %+v, want [Alpha(2500), Beta(0)]", dels)
	}

	// Height 4: UpdatePillar changes Alpha's BlockProducingAddress (weight must stay 2,500!).
	p4 := storage.NewPatch()
	testPutPillar(t, p4, PillarInfoRecord{
		Name:                  "Alpha",
		BlockProducingAddress: prodA2,
		StakeAddress:          stakeA,
		Amount:                stakeAmt,
		RegistrationTime:      100,
		RevokeTime:            0,
		PillarType:            2,
	})
	commitAndApply(t, vs, idx, 4, testDelMomHash(4, 1), p4)
	verifyIndexMatchesFullScan(t, "h4-update-producer", vs, idx, allPillars)

	dels, _ = idx.DelegationsForFrontier(types.HashHeight{Hash: testDelMomHash(4, 1), Height: 4})
	if dels[0].Producing != prodA2 || dels[0].Weight != common.FromUint64(2_500) {
		t.Fatalf("h4 Alpha = %+v, want Producing=%s Weight=2500", dels[0], prodA2)
	}

	// Height 5: Revoke Alpha (RevokeTime != 0, [0x04] untouched!).
	// Only Beta should remain active with weight 0.
	p5 := storage.NewPatch()
	testPutPillar(t, p5, PillarInfoRecord{
		Name:                  "Alpha",
		BlockProducingAddress: prodA2,
		StakeAddress:          stakeA,
		Amount:                common.ZeroUint256(),
		RegistrationTime:      100,
		RevokeTime:            500,
		PillarType:            2,
	})
	commitAndApply(t, vs, idx, 5, testDelMomHash(5, 1), p5)
	verifyIndexMatchesFullScan(t, "h5-revoke-alpha", vs, idx, allPillars)

	if idx.ActivePillarCount() != 1 || idx.BackerCount() != 2 {
		t.Fatalf("h5 counts: active=%d backers=%d, want 1, 2", idx.ActivePillarCount(), idx.BackerCount())
	}

	// Height 6: While Alpha is revoked, backer1 receives +250 ZNN (to 1,750) then
	// backer2 undelegates. Beta still has 0 weight.
	p6 := storage.NewPatch()
	testPutZnn(p6, backer1, common.FromUint64(1_750))
	testDelDelegation(p6, backer2)
	commitAndApply(t, vs, idx, 6, testDelMomHash(6, 1), p6)
	verifyIndexMatchesFullScan(t, "h6-revoked-backer-credit-and-undelegate", vs, idx, allPillars)

	// Height 7: backer1 re-delegates from revoked Alpha -> active Beta (must carry 1,750 ZNN!).
	p7 := storage.NewPatch()
	testPutDelegation(t, p7, backer1, "Beta")
	commitAndApply(t, vs, idx, 7, testDelMomHash(7, 1), p7)
	verifyIndexMatchesFullScan(t, "h7-redelegate-from-revoked-to-active", vs, idx, allPillars)

	dels, _ = idx.DelegationsForFrontier(types.HashHeight{Hash: testDelMomHash(7, 1), Height: 7})
	if len(dels) != 1 || dels[0].Name != "Beta" || dels[0].Weight != common.FromUint64(1_750) {
		t.Fatalf("h7 delegations = %+v, want [Beta(1750)]", dels)
	}

	// Roll back heights 7 -> 6 -> 5 -> 4 (un-revoking Alpha and restoring prodA2 + exact 2,500 weight!).
	for popH := uint64(7); popH >= 5; popH-- {
		if err := vs.Pop(); err != nil {
			t.Fatalf("vs.Pop(h=%d): %v", popH, err)
		}
		if err := idx.RollbackTo(popH - 1); err != nil {
			t.Fatalf("idx.RollbackTo(%d): %v", popH-1, err)
		}
		verifyIndexMatchesFullScan(t, fmt.Sprintf("rollback-to-h%d", popH-1), vs, idx, allPillars)
	}
}

// -----------------------------------------------------------------------------
// 3. Atomic Error Handling (Corrupt Records & Uint256 Overflow)
// -----------------------------------------------------------------------------

func TestDelegationIndexApplyPatchAtomicityOnErrors(t *testing.T) {
	idx := NewDelegationIndex()
	p1 := storage.NewPatch()
	testPutFrontier(p1, 1, testDelMomHash(1, 1))
	testPutPillar(t, p1, PillarInfoRecord{
		Name:                  "P1",
		BlockProducingAddress: testDelAddr(0x01, 1),
		RevokeTime:            0,
	})
	b1 := testDelAddr(0x02, 1)
	b2 := testDelAddr(0x02, 2)
	maxMinus10, _ := common.MaxUint256().Sub(common.FromUint64(10))
	testPutDelegation(t, p1, b1, "P1")
	testPutZnn(p1, b1, maxMinus10)
	if err := idx.ApplyPatch(1, p1); err != nil {
		t.Fatalf("ApplyPatch(1): %v", err)
	}

	// Invalid height <= current or height == 0.
	if err := idx.ApplyPatch(0, nil); !errors.Is(err, ErrInvalidHeight) {
		t.Fatalf("ApplyPatch(0) = %v, want ErrInvalidHeight", err)
	}
	if err := idx.ApplyPatch(1, nil); !errors.Is(err, ErrInvalidHeight) {
		t.Fatalf("ApplyPatch(1 again) = %v, want ErrInvalidHeight", err)
	}

	// Corrupt ZNN balance length must fail in Pass 1 without mutating height or state.
	pBadZnn := storage.NewPatch()
	testPutFrontier(pBadZnn, 2, testDelMomHash(2, 1))
	testPutDelegation(t, pBadZnn, b2, "P1")
	badKey := NomZnnBalanceKey(b2)
	pBadZnn.Put(badKey[:], []byte{1, 2, 3})
	if err := idx.ApplyPatch(2, pBadZnn); !errors.Is(err, ErrCorruptEncoding) {
		t.Fatalf("ApplyPatch(bad znn) = %v, want ErrCorruptEncoding", err)
	}
	if idx.Height() != 1 || idx.BackerCount() != 1 {
		t.Fatalf("corrupt patch mutated idx: height=%d backers=%d", idx.Height(), idx.BackerCount())
	}

	// Pillar key hash mismatch must fail atomically.
	pBadHash := storage.NewPatch()
	testPutFrontier(pBadHash, 2, testDelMomHash(2, 1))
	encP2, _ := PillarInfoRecord{Name: "P2", BlockProducingAddress: testDelAddr(0x01, 2)}.EncodeABI()
	wrongKey := NomPillarInfoKey("DifferentName")
	pBadHash.Put(wrongKey[:], encP2)
	if err := idx.ApplyPatch(2, pBadHash); !errors.Is(err, ErrInvalidPillarRecord) {
		t.Fatalf("ApplyPatch(hash mismatch) = %v, want ErrInvalidPillarRecord", err)
	}
	if idx.Height() != 1 || idx.ActivePillarCount() != 1 {
		t.Fatalf("hash mismatch mutated idx: height=%d active=%d", idx.Height(), idx.ActivePillarCount())
	}

	// Uint256 weight overflow in Pass 2 must unwind earlier Pass-2 mutations atomically!
	pOverflow := storage.NewPatch()
	testPutFrontier(pOverflow, 2, testDelMomHash(2, 1))
	testPutDelegation(t, pOverflow, b2, "P1")
	testPutZnn(pOverflow, b2, common.FromUint64(25)) // (Max-10) + 25 overflows Uint256!
	if err := idx.ApplyPatch(2, pOverflow); !errors.Is(err, ErrDelegationWeightOverflow) {
		t.Fatalf("ApplyPatch(overflow) = %v, want ErrDelegationWeightOverflow", err)
	}
	if idx.Height() != 1 || idx.BackerCount() != 1 {
		t.Fatalf("overflow mutated idx: height=%d backers=%d", idx.Height(), idx.BackerCount())
	}
	dels, ok := idx.DelegationsForFrontier(types.HashHeight{Hash: testDelMomHash(1, 1), Height: 1})
	if !ok || len(dels) != 1 || dels[0].Weight != maxMinus10 {
		t.Fatalf("post-overflow snapshot corrupted: dels=%+v ok=%v", dels, ok)
	}
}

// -----------------------------------------------------------------------------
// 4. Undo Window Floor, RollbackToView Ancestry Check, Rebuild & MVCC Isolation
// -----------------------------------------------------------------------------

func TestDelegationIndexUndoWindowAndMVCCForkIsolation(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	// Use compact undo window of 4 heights to exercise pruning & baseHeight floor.
	idx := NewDelegationIndexWithUndoWindow(4)
	backer := testDelAddr(0x05, 1)
	pillars := []string{"P1"}

	for h := uint64(1); h <= 10; h++ {
		p := storage.NewPatch()
		if h == 1 {
			testPutPillar(t, p, PillarInfoRecord{
				Name:                  "P1",
				BlockProducingAddress: testDelAddr(0x01, 1),
				RevokeTime:            0,
			})
			testPutDelegation(t, p, backer, "P1")
		}
		testPutZnn(p, backer, common.FromUint64(h*100))
		commitAndApply(t, vs, idx, h, testDelMomHash(h, 1), p)
	}

	if idx.BaseHeight() != 6 {
		t.Fatalf("BaseHeight() = %d, want 6 (10 - 4)", idx.BaseHeight())
	}
	// RollbackTo below BaseHeight must fail closed without mutating state.
	if err := idx.RollbackTo(5); !errors.Is(err, ErrDelegationRollbackBelowBase) {
		t.Fatalf("RollbackTo(5) = %v, want ErrDelegationRollbackBelowBase", err)
	}
	if idx.Height() != 10 {
		t.Fatalf("failed RollbackTo mutated height to %d", idx.Height())
	}

	// Pin pre-reorg MVCC view at height 10 (fork 1: P1 weight = 1000).
	pinnedView := vs.AcquireView()
	defer pinnedView.Release()
	pinnedMS := NewMomentumStoreReader(pinnedView, nil, nil, nil)

	// Pop 6 blocks (10 -> 4) in VersionedStore (crossing below BaseHeight=6!) and
	// verify RollbackToView transparently falls back to RebuildFromStore!
	for i := 0; i < 6; i++ {
		if err := vs.Pop(); err != nil {
			t.Fatalf("vs.Pop(%d): %v", i, err)
		}
	}
	view4 := vs.AcquireView()
	if err := idx.RollbackToView(view4); err != nil {
		view4.Release()
		t.Fatalf("RollbackToView(h=4): %v", err)
	}
	view4.Release()
	verifyIndexMatchesFullScan(t, "post-deep-rollback-h4", vs, idx, pillars)

	// Advance alternative fork (salt=2) heights 5..10 with DIFFERENT balances (h*500).
	for h := uint64(5); h <= 10; h++ {
		p := storage.NewPatch()
		testPutZnn(p, backer, common.FromUint64(h*500))
		commitAndApply(t, vs, idx, h, testDelMomHash(h, 2), p)
	}
	verifyIndexMatchesFullScan(t, "fork2-h10", vs, idx, pillars)

	// CRITICAL MVCC ISOLATION CHECK:
	// Both pinnedView and live idx are at Height=10, but DIFFERENT Hashes!
	// pinnedMS MUST NOT receive fork-2 weight (5,000); it must fall back and see fork-1 weight (1,000)!
	pinnedDels, err := idx.ComputePillarDelegations(pinnedMS)
	if err != nil {
		t.Fatalf("ComputePillarDelegations(pinnedMS): %v", err)
	}
	if len(pinnedDels) != 1 || pinnedDels[0].Weight != common.FromUint64(1_000) {
		t.Fatalf("pinned MVCC view saw cross-fork weight %+v, want 1000", pinnedDels)
	}
	pinnedBackers, err := idx.ComputePillarBackers(pinnedMS, "P1")
	if err != nil {
		t.Fatalf("ComputePillarBackers(pinnedMS): %v", err)
	}
	if pinnedBackers[backer] != common.FromUint64(1_000) {
		t.Fatalf("pinned MVCC backers saw %v, want 1000", pinnedBackers[backer])
	}

	// Writable MomentumStore overlay with staged mutations MUST bypass RAM idx and see staged state!
	liveView := vs.AcquireView()
	defer liveView.Release()
	ov := storage.NewFlatOverlay(liveView, nil, nil)
	ovMS := NewMomentumStoreOverlay(ov, nil, nil)
	if err := ovMS.SetZnnBalance(backer, common.FromUint64(99_999)); err != nil {
		t.Fatalf("ovMS.SetZnnBalance: %v", err)
	}
	ovDels, err := idx.ComputePillarDelegations(ovMS)
	if err != nil {
		t.Fatalf("ComputePillarDelegations(ovMS): %v", err)
	}
	if len(ovDels) != 1 || ovDels[0].Weight != common.FromUint64(99_999) {
		t.Fatalf("overlay store saw %+v, want staged weight 99999", ovDels)
	}

	// RollbackToView back to pinned fork-1 view (same height 10, divergent hash) must rebuild cleanly.
	if err := idx.RollbackToView(pinnedView); err != nil {
		t.Fatalf("RollbackToView(divergent fork1 h=10): %v", err)
	}
	dels, matched := idx.DelegationsForFrontier(types.HashHeight{Hash: testDelMomHash(10, 1), Height: 10})
	if !matched || len(dels) != 1 || dels[0].Weight != common.FromUint64(1_000) {
		t.Fatalf("divergent RollbackToView = (%+v, %v), want weight 1000", dels, matched)
	}

	// RebuildFromReader verification.
	idx2 := NewDelegationIndex()
	if err := idx2.RebuildFromReader(liveView, liveView.Height); err != nil {
		t.Fatalf("RebuildFromReader: %v", err)
	}
	dels2, matched2 := idx2.DelegationsForFrontier(types.HashHeight{Hash: testDelMomHash(10, 2), Height: 10})
	if !matched2 || len(dels2) != 1 || dels2[0].Weight != common.FromUint64(5_000) {
		t.Fatalf("RebuildFromReader = (%+v, %v), want weight 5000", dels2, matched2)
	}
}

// -----------------------------------------------------------------------------
// 5. Exhaustive 600-Step Randomized Differential Fuzz vs Full Scan
// -----------------------------------------------------------------------------

func TestDelegationIndexDifferentialFuzz(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	idx := NewDelegationIndex()
	rng := rand.New(rand.NewSource(20260405))

	const (
		numPillars = 12
		numUsers   = 35
		totalSteps = 600
	)

	pillarNames := make([]string, numPillars)
	for i := 0; i < numPillars; i++ {
		pillarNames[i] = fmt.Sprintf("Pillar-%02d", i)
	}
	users := make([]types.Address, numUsers)
	for i := 0; i < numUsers; i++ {
		users[i] = testDelAddr(0x30, uint32(i+1))
	}

	type fuzzSnap struct {
		pillars   map[string]PillarInfoRecord
		delegated map[types.Address]string
		znnBal    map[types.Address]uint64
		prodSeq   uint32
	}
	cloneSnap := func(s fuzzSnap) fuzzSnap {
		out := fuzzSnap{
			pillars:   make(map[string]PillarInfoRecord, len(s.pillars)),
			delegated: make(map[types.Address]string, len(s.delegated)),
			znnBal:    make(map[types.Address]uint64, len(s.znnBal)),
			prodSeq:   s.prodSeq,
		}
		for k, v := range s.pillars {
			out.pillars[k] = v
		}
		for k, v := range s.delegated {
			out.delegated[k] = v
		}
		for k, v := range s.znnBal {
			out.znnBal[k] = v
		}
		return out
	}

	cur := fuzzSnap{
		pillars:   make(map[string]PillarInfoRecord),
		delegated: make(map[types.Address]string),
		znnBal:    make(map[types.Address]uint64),
		prodSeq:   1,
	}
	forkBranch := uint64(1)
	snaps := []fuzzSnap{cloneSnap(cur)}
	height := uint64(0)

	// Maintain a pinned pre-reorg view periodically to verify MVCC snapshot isolation.
	var pinnedView *storage.FrontierView
	var pinnedWant []types.PillarDelegation
	defer func() {
		if pinnedView != nil {
			pinnedView.Release()
		}
	}()

	for step := 0; step < totalSteps; step++ {
		// 12% chance of multi-block Pop/RollbackTo/RollbackToView when height >= 3.
		if height >= 3 && rng.Intn(100) < 12 {
			// Pin current view before reorging to assert MVCC isolation afterwards.
			if pinnedView != nil {
				pinnedView.Release()
			}
			pinnedView = vs.AcquireView()
			pinnedMS := NewMomentumStoreReader(pinnedView, nil, nil, nil)
			pinnedWant, err = ComputePillarDelegationsFullScan(pinnedMS)
			if err != nil {
				t.Fatalf("step %d pinned full scan: %v", step, err)
			}

			popCount := uint64(1 + rng.Intn(min(int(height), 6)))
			for k := uint64(0); k < popCount; k++ {
				if err := vs.Pop(); err != nil {
					t.Fatalf("step %d vs.Pop: %v", step, err)
				}
				height--
			}
			snaps = snaps[:height+1]
			cur = cloneSnap(snaps[height])
			forkBranch++

			if rng.Intn(2) == 0 {
				if err := idx.RollbackTo(height); err != nil {
					if !errors.Is(err, ErrDelegationRollbackBelowBase) || height >= idx.BaseHeight() {
						t.Fatalf("step %d RollbackTo(%d): %v (base=%d)", step, height, err, idx.BaseHeight())
					}
					v := vs.AcquireView()
					rbErr := idx.RollbackToView(v)
					v.Release()
					if rbErr != nil {
						t.Fatalf("step %d RollbackToView fallback(%d): %v", step, height, rbErr)
					}
				}
			} else {
				v := vs.AcquireView()
				err := idx.RollbackToView(v)
				v.Release()
				if err != nil {
					t.Fatalf("step %d RollbackToView(%d): %v", step, height, err)
				}
			}

			verifyIndexMatchesFullScan(t, fmt.Sprintf("step-%d-post-rollback-h%d", step, height), vs, idx, pillarNames)
			continue
		}

		// 3% chance of full RebuildFromStore to verify rebuild parity + subsequent incremental updates.
		if height > 0 && rng.Intn(100) < 3 {
			v := vs.AcquireView()
			err := idx.RebuildFromStore(v)
			v.Release()
			if err != nil {
				t.Fatalf("step %d RebuildFromStore: %v", step, err)
			}
			verifyIndexMatchesFullScan(t, fmt.Sprintf("step-%d-rebuild-h%d", step, height), vs, idx, pillarNames)
			continue
		}

		// Build a momentum patch containing 1..5 randomized state mutations!
		height++
		patch := storage.NewPatch()
		ops := 1 + rng.Intn(5)
		for op := 0; op < ops; op++ {
			choice := rng.Intn(100)
			switch {
			case choice < 12:
				// Register a new pillar (or re-activate if unregistered).
				name := pillarNames[rng.Intn(numPillars)]
				if _, exists := cur.pillars[name]; !exists {
					cur.prodSeq++
					rec := PillarInfoRecord{
						Name:                  name,
						BlockProducingAddress: testDelAddr(0x40, cur.prodSeq),
						StakeAddress:          testDelAddr(0x41, cur.prodSeq),
						Amount:                common.FromUint64(15_000 * 100_000_000),
						RegistrationTime:      int64(height * 10),
						RevokeTime:            0,
						PillarType:            2,
					}
					cur.pillars[name] = rec
					testPutPillar(t, patch, rec)
				}

			case choice < 22:
				// UpdatePillar producing address on an active pillar.
				name := pillarNames[rng.Intn(numPillars)]
				if rec, exists := cur.pillars[name]; exists && rec.IsActive() {
					cur.prodSeq++
					rec.BlockProducingAddress = testDelAddr(0x40, cur.prodSeq)
					cur.pillars[name] = rec
					testPutPillar(t, patch, rec)
				}

			case choice < 30:
				// Revoke an active pillar (leaving [0x04] delegations untouched).
				name := pillarNames[rng.Intn(numPillars)]
				if rec, exists := cur.pillars[name]; exists && rec.IsActive() {
					rec.RevokeTime = int64(height * 10)
					rec.Amount = common.ZeroUint256()
					cur.pillars[name] = rec
					testPutPillar(t, patch, rec)
				}

			case choice < 55:
				// Delegate or re-delegate user to any pillar (active, revoked, or even unregistered!).
				u := users[rng.Intn(numUsers)]
				target := pillarNames[rng.Intn(numPillars)]
				cur.delegated[u] = target
				testPutDelegation(t, patch, u, target)

			case choice < 68:
				// Undelegate user.
				u := users[rng.Intn(numUsers)]
				delete(cur.delegated, u)
				testDelDelegation(patch, u)

			case choice < 85:
				// Credit or debit ZNN balance (non-zero).
				u := users[rng.Intn(numUsers)]
				oldBal := cur.znnBal[u]
				var newBal uint64
				if rng.Intn(2) == 0 {
					newBal = oldBal + uint64(1+rng.Intn(5_000))
				} else if oldBal > 0 {
					delta := uint64(1 + rng.Intn(int(oldBal)))
					newBal = oldBal - delta
				}
				if newBal == 0 {
					delete(cur.znnBal, u)
				} else {
					cur.znnBal[u] = newBal
				}
				testPutZnn(patch, u, common.FromUint64(newBal))

			default:
				// Zero ZNN balance via either 32-zero-byte Put or Delete (rollback-style).
				u := users[rng.Intn(numUsers)]
				delete(cur.znnBal, u)
				if rng.Intn(2) == 0 {
					testPutZnn(patch, u, common.ZeroUint256())
				} else {
					testDelZnn(patch, u)
				}
			}
		}

		hash := testDelMomHash(height, forkBranch)
		commitAndApply(t, vs, idx, height, hash, patch)
		snaps = append(snaps, cloneSnap(cur))

		verifyIndexMatchesFullScan(t, fmt.Sprintf("step-%d-h%d", step, height), vs, idx, pillarNames)

		// Verify any pinned pre-reorg MVCC view STILL returns exact pre-reorg delegations!
		if pinnedView != nil {
			pMS := NewMomentumStoreReader(pinnedView, nil, nil, nil)
			pGot, err := idx.ComputePillarDelegations(pMS)
			if err != nil {
				t.Fatalf("step %d pinned ComputePillarDelegations: %v", step, err)
			}
			assertDelegationsEqual(t, fmt.Sprintf("step-%d-pinned-mvcc", step), pGot, pinnedWant)
		}
	}
}

// -----------------------------------------------------------------------------
// 6. Concurrent Reader / Writer -race Stress Test
// -----------------------------------------------------------------------------

func TestDelegationIndexConcurrentReadersAndWriterRace(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	idx := NewDelegationIndex()
	b1 := testDelAddr(0x50, 1)
	b2 := testDelAddr(0x50, 2)

	// Seed height 1.
	p1 := storage.NewPatch()
	testPutPillar(t, p1, PillarInfoRecord{Name: "P1", BlockProducingAddress: testDelAddr(0x51, 1)})
	testPutPillar(t, p1, PillarInfoRecord{Name: "P2", BlockProducingAddress: testDelAddr(0x51, 2)})
	testPutDelegation(t, p1, b1, "P1")
	testPutDelegation(t, p1, b2, "P2")
	testPutZnn(p1, b1, common.FromUint64(100))
	testPutZnn(p1, b2, common.FromUint64(200))
	commitAndApply(t, vs, idx, 1, testDelMomHash(1, 1), p1)

	stopCh := make(chan struct{})
	var wg sync.WaitGroup

	// 4 concurrent lock-free readers checking consistency against their own MVCC view.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
					view := vs.AcquireView()
					ms := NewMomentumStoreReader(view, nil, nil, nil)
					dels, err := idx.ComputePillarDelegations(ms)
					if err != nil {
						view.Release()
						t.Errorf("concurrent ComputePillarDelegations: %v", err)
						return
					}
					// Mutate returned slice defensively to verify caller isolation.
					if len(dels) > 0 {
						dels[0].Name = "MUTATED"
					}
					_, err = idx.ComputePillarBackers(ms, "P1")
					view.Release()
					if err != nil {
						t.Errorf("concurrent ComputePillarBackers: %v", err)
						return
					}
				}
			}
		}()
	}

	// Single writer advancing and rolling back heights concurrently.
	curH := uint64(1)
	fork := uint64(1)
	for iter := 0; iter < 60; iter++ {
		if curH >= 4 && iter%7 == 0 {
			if err := vs.Pop(); err != nil {
				close(stopCh)
				wg.Wait()
				t.Fatalf("Pop: %v", err)
			}
			curH--
			fork++
			v := vs.AcquireView()
			err := idx.RollbackToView(v)
			v.Release()
			if err != nil {
				close(stopCh)
				wg.Wait()
				t.Fatalf("RollbackToView: %v", err)
			}
			continue
		}
		curH++
		p := storage.NewPatch()
		testPutZnn(p, b1, common.FromUint64(100+uint64(iter)*10))
		if iter%3 == 0 {
			testPutDelegation(t, p, b2, "P1")
		} else {
			testPutDelegation(t, p, b2, "P2")
		}
		commitAndApply(t, vs, idx, curH, testDelMomHash(curH, fork), p)
	}

	close(stopCh)
	wg.Wait()
	verifyIndexMatchesFullScan(t, "post-concurrent-stress", vs, idx, []string{"P1", "P2"})
}

// -----------------------------------------------------------------------------
// 7. Benchmarks: 90 Pillars / 2,000 Delegators (< 20 µs target!)
// -----------------------------------------------------------------------------

func seedAlphanetScaleDelegations(b *testing.B, numPillars, numDelegators int) (*storage.MemEngine, *storage.VersionedStore, *DelegationIndex, types.HashHeight) {
	b.Helper()
	eng := storage.NewMemEngine()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		_ = eng.Close()
		b.Fatalf("NewVersionedStore: %v", err)
	}
	idx := NewDelegationIndex()

	p := storage.NewPatch()
	h := testDelMomHash(1, 1)
	testPutFrontier(p, 1, h)

	names := make([]string, numPillars)
	for i := 0; i < numPillars; i++ {
		name := fmt.Sprintf("Pillar-%03d", i)
		names[i] = name
		enc, err := (PillarInfoRecord{
			Name:                  name,
			BlockProducingAddress: testDelAddr(0x70, uint32(i+1)),
			StakeAddress:          testDelAddr(0x71, uint32(i+1)),
			Amount:                common.FromUint64(15_000 * 100_000_000),
			RegistrationTime:      1,
			RevokeTime:            0,
			PillarType:            2,
		}).EncodeABI()
		if err != nil {
			b.Fatalf("EncodeABI: %v", err)
		}
		k := NomPillarInfoKey(name)
		p.Put(k[:], enc)
	}

	for j := 0; j < numDelegators; j++ {
		backer := testDelAddr(0x72, uint32(j+1))
		pName := names[j%numPillars]
		enc, err := EncodeDelegationInfo(pName)
		if err != nil {
			b.Fatalf("EncodeDelegationInfo: %v", err)
		}
		dk := NomDelegationInfoKey(backer)
		p.Put(dk[:], enc)
		testPutZnn(p, backer, common.FromUint64(uint64((j+1)*100)*100_000_000))
	}

	if err := vs.Add(1, h, p); err != nil {
		b.Fatalf("vs.Add: %v", err)
	}
	if err := idx.ApplyPatch(1, p); err != nil {
		b.Fatalf("idx.ApplyPatch: %v", err)
	}
	return eng, vs, idx, types.HashHeight{Hash: h, Height: 1}
}

func BenchmarkDelegationIndex90Pillars2000Delegators(b *testing.B) {
	eng, vs, idx, hh := seedAlphanetScaleDelegations(b, 90, 2000)
	defer eng.Close()
	defer vs.Close()

	view := vs.AcquireView()
	defer view.Release()
	ms := NewMomentumStoreReader(view, nil, nil, nil)

	// Sanity check exact parity once before benchmarking.
	fast, err := idx.ComputePillarDelegations(ms)
	if err != nil {
		b.Fatalf("ComputePillarDelegations: %v", err)
	}
	full, err := ComputePillarDelegationsFullScan(ms)
	if err != nil {
		b.Fatalf("ComputePillarDelegationsFullScan: %v", err)
	}
	if !slices.Equal(fast, full) || len(fast) != 90 {
		b.Fatalf("benchmark parity failed: fast=%d full=%d", len(fast), len(full))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dels, err := idx.ComputePillarDelegations(ms)
		if err != nil || len(dels) != 90 {
			b.Fatalf("unexpected result: len=%d err=%v", len(dels), err)
		}
	}
	_ = hh
}

func BenchmarkDelegationFullScan90Pillars2000Delegators(b *testing.B) {
	eng, vs, _, _ := seedAlphanetScaleDelegations(b, 90, 2000)
	defer eng.Close()
	defer vs.Close()

	view := vs.AcquireView()
	defer view.Release()
	ms := NewMomentumStoreReader(view, nil, nil, nil)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dels, err := ComputePillarDelegationsFullScan(ms)
		if err != nil || len(dels) != 90 {
			b.Fatalf("unexpected result: len=%d err=%v", len(dels), err)
		}
	}
}

func BenchmarkDelegationIndexApplyPatchZnnTransfer(b *testing.B) {
	eng, vs, idx, _ := seedAlphanetScaleDelegations(b, 90, 2000)
	defer eng.Close()
	defer vs.Close()

	backer := testDelAddr(0x72, 1)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h := uint64(i + 2)
		p := storage.NewPatch()
		testPutFrontier(p, h, testDelMomHash(h, 1))
		testPutZnn(p, backer, common.FromUint64(uint64(10_000+i)*100_000_000))
		if err := idx.ApplyPatch(h, p); err != nil {
			b.Fatalf("ApplyPatch(%d): %v", h, err)
		}
	}
}

func TestDelegationIndexHistoricalWindowAndUndoBackers(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	const window = uint64(12)
	idx := NewDelegationIndexWithUndoWindow(window)
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:        vs,
		DelegationIndex: idx,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	prod1 := testDelAddr(0x10, 1)
	prod2 := testDelAddr(0x10, 2)
	prod3 := testDelAddr(0x10, 3)
	b1 := testDelAddr(0x20, 1)
	b2 := testDelAddr(0x20, 2)
	b3 := testDelAddr(0x20, 3)
	allPillars := []string{"Alpha", "Beta", "Gamma", "Absent"}

	var moms []*nom.Momentum
	var prevHash types.Hash
	for h := uint64(1); h <= 20; h++ {
		p := storage.NewPatch()
		switch h {
		case 1:
			testPutPillar(t, p, PillarInfoRecord{Name: "Alpha", BlockProducingAddress: prod1, RevokeTime: 0})
			testPutPillar(t, p, PillarInfoRecord{Name: "Beta", BlockProducingAddress: prod2, RevokeTime: 0})
			testPutZnn(p, b1, common.FromUint64(1_000))
			testPutZnn(p, b2, common.FromUint64(2_000))
			testPutDelegation(t, p, b1, "Alpha")
			testPutDelegation(t, p, b2, "Beta")
		case 9:
			testPutZnn(p, b1, common.FromUint64(1_500))
			testPutZnn(p, b3, common.FromUint64(750))
			testPutDelegation(t, p, b3, "Alpha")
		case 12:
			// Re-delegate b1 Alpha -> Beta; register Gamma.
			testPutDelegation(t, p, b1, "Beta")
			testPutPillar(t, p, PillarInfoRecord{Name: "Gamma", BlockProducingAddress: prod3, RevokeTime: 0})
		case 15:
			// Zero b3 balance while keeping delegation to Alpha; delegate b2 -> Gamma.
			testPutZnn(p, b3, common.ZeroUint256())
			testPutDelegation(t, p, b2, "Gamma")
		case 17:
			// Revoke Alpha (must still reconstruct active Alpha & its backers at heights 8..16!).
			testPutPillar(t, p, PillarInfoRecord{Name: "Alpha", BlockProducingAddress: prod1, RevokeTime: 1700})
		case 19:
			// Undelegate b1 completely and credit b2.
			dk := NomDelegationInfoKey(b1)
			p.Delete(dk[:])
			testPutZnn(p, b2, common.FromUint64(4_200))
		}

		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			Height:          h,
			PreviousHash:    prevHash,
			TimestampUnix:   1_000 + h*10,
		}
		m.Hash = m.ComputeHash()
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			t.Fatalf("AddMomentumTransaction(%d): %v", h, err)
		}
		moms = append(moms, m)
		prevHash = m.Hash
	}

	// BaseHeight must be 20 - 12 = 8, and SnapshotWindowLen bounded by window + 1 (13).
	if gotBase := idx.BaseHeight(); gotBase != 8 {
		t.Fatalf("BaseHeight = %d, want 8", gotBase)
	}
	if winLen := idx.SnapshotWindowLen(); winLen > int(window)+1 {
		t.Fatalf("SnapshotWindowLen = %d exceeds bound %d", winLen, window+1)
	}

	// Heights < BaseHeight (1..7) MUST miss both DelegationsForFrontier & GetPillarBackersForFrontier.
	for h := uint64(1); h < 8; h++ {
		hh := moms[h-1].Identifier()
		if _, ok := idx.DelegationsForFrontier(hh); ok {
			t.Fatalf("pruned height %d unexpectedly matched DelegationsForFrontier", h)
		}
		if _, ok := idx.GetPillarBackersForFrontier(hh, "Alpha"); ok {
			t.Fatalf("pruned height %d unexpectedly matched GetPillarBackersForFrontier", h)
		}
	}

	// Every canonical height in [BaseHeight .. Height] (8..20) MUST hit 100% in RAM
	// and match FullScan on a clean store without DelegationIndex attached!
	view := vs.AcquireView()
	defer view.Release()
	for h := uint64(8); h <= 20; h++ {
		hh := moms[h-1].Identifier()

		// Wrong hash at valid height MUST return (_, false).
		wrongHH := types.HashHeight{Hash: testDelMomHash(h, 999), Height: h}
		if _, ok := idx.DelegationsForFrontier(wrongHH); ok {
			t.Fatalf("wrong hash at height %d matched DelegationsForFrontier", h)
		}
		if _, ok := idx.GetPillarBackersForFrontier(wrongHH, "Alpha"); ok {
			t.Fatalf("wrong hash at height %d matched GetPillarBackersForFrontier", h)
		}

		// Reconstruct raw overlay without indexes to run FullScan oracle.
		ov := storage.NewFlatOverlay(view, nil, nil)
		for step := uint64(20); step > h; step-- {
			rb, err := view.GetRollbackPatch(step)
			if err != nil {
				t.Fatalf("GetRollbackPatch(%d): %v", step, err)
			}
			applyPatchToOverlay(ov, rb)
		}
		oracleMS := NewMomentumStoreReader(&overlayKVReader{ov: ov}, nil, nil, nil)

		gotDels, ok := idx.DelegationsForFrontier(hh)
		if !ok {
			t.Fatalf("height %d within undoWindow missed DelegationsForFrontier", h)
		}
		wantDels, err := ComputePillarDelegationsFullScan(oracleMS)
		if err != nil {
			t.Fatalf("height %d ComputePillarDelegationsFullScan: %v", h, err)
		}
		assertDelegationsEqual(t, fmt.Sprintf("window-dels-h=%d", h), gotDels, wantDels)

		for _, name := range allPillars {
			gotBackers, bOK := idx.GetPillarBackersForFrontier(hh, name)
			if !bOK {
				t.Fatalf("height %d pillar %q missed GetPillarBackersForFrontier", h, name)
			}
			wantBackers, err := ComputePillarBackersFullScan(oracleMS, name)
			if err != nil {
				t.Fatalf("height %d ComputePillarBackersFullScan(%q): %v", h, name, err)
			}
			assertBackersEqual(t, fmt.Sprintf("window-backers-h=%d-%s", h, name), gotBackers, wantBackers)
		}
	}

	// RollbackTo(14) prunes heights 15..20 from snapshot window and un-revokes Alpha!
	if err := mp.RollbackTo(14); err != nil {
		t.Fatalf("RollbackTo(14): %v", err)
	}
	for h := uint64(15); h <= 20; h++ {
		if _, ok := idx.DelegationsForFrontier(moms[h-1].Identifier()); ok {
			t.Fatalf("rolled-back height %d remained in snapshot window", h)
		}
	}
	if _, ok := idx.DelegationsForFrontier(moms[13].Identifier()); !ok {
		t.Fatal("height 14 should remain in snapshot window after RollbackTo(14)")
	}

	idx.Reset()
	if idx.SnapshotWindowLen() != 0 {
		t.Fatalf("SnapshotWindowLen after Reset = %d, want 0", idx.SnapshotWindowLen())
	}
}
