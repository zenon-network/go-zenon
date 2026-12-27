package verifier

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

func sortBlocksForContent(blocks []*nom.AccountBlock) []*nom.AccountBlock {
	out := make([]*nom.AccountBlock, len(blocks))
	copy(out, blocks)
	slices.SortFunc(out, func(a, b *nom.AccountBlock) int {
		return a.Header().Cmp(b.Header())
	})
	return out
}

// TestP4_03_PostDPMaxContentLimit verifies P4-03: post-DynamicPlasmaSpork
// momentum Content length cap is MaxBasePlasmaInMomentum/AccountBlockBasePlasma
// + MaxBasePlasmaInMomentum/EmbeddedSimplePlasma (280 at default 4,200,000,
// allowing 200 user blocks + 80 contract blocks in a single momentum, while
// rejecting 281 with ErrMContentTooBig).
func TestP4_03_PostDPMaxContentLimit(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)

	// Activate DynamicPlasmaSpork with EnforcementHeight=0 (active at h >= 2).
	// Use default PlasmaVariables (MaxBasePlasmaInMomentum = 4,200,000 -> 200 user + 80 contract = 280).
	h.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasma", true, 0)
	})
	// Height 3: first v2 momentum with prices 1000/1000.
	m3 := h.commitNextMomentum(1_700_000_020, 2, pow.MinResourcePrice, pow.MinResourcePrice, nil, nil)

	alice := makeKeypair(0xa1)
	bob := makeKeypair(0xa2)

	var blocks []*nom.AccountBlock
	// 200 contiguous user blocks (200 * 21,000 = 4,200,000 base plasma, exact cap).
	prevU := types.ZeroHash
	for i := uint64(1); i <= 200; i++ {
		ub := makeUserSend(alice, bob.addr, i, prevU, m3.Identifier(), 1, types.ZnnTokenStandard, nil)
		ub.FusedPlasma = pow.AccountBlockBasePlasma
		signAccountBlock(ub, alice)
		prevU = ub.Hash
		blocks = append(blocks, ub)
	}
	// 80 contiguous contract blocks (80 == 4,200,000 / 52,500, exact cap).
	prevC := types.ZeroHash
	for i := uint64(1); i <= 80; i++ {
		cb := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      1,
			BlockType:            nom.BlockTypeContractReceive,
			Height:               i,
			PreviousHash:         prevC,
			MomentumAcknowledged: m3.Identifier(),
			Address:              types.PlasmaContract,
			FromBlockHash:        types.Hash{0x11, byte(i)},
		}
		cb.Hash = cb.ComputeHash()
		prevC = cb.Hash
		blocks = append(blocks, cb)
	}

	ordered280 := sortBlocksForContent(blocks)
	vars := pow.DefaultPlasmaVariables()
	usedFused := uint64(200) * pow.AccountBlockBasePlasma
	wantNextF := pow.NextResourcePrice(pow.MinResourcePrice, usedFused, vars.FusedPlasmaTarget, vars)
	wantNextW := pow.NextResourcePrice(pow.MinResourcePrice, 0, vars.PowPlasmaTarget, vars)

	m280 := &nom.Momentum{
		Version:         2,
		ChainIdentifier: 1,
		PreviousHash:    m3.Hash,
		Height:          4,
		TimestampUnix:   1_700_000_030,
		Content:         nom.NewMomentumContent(ordered280),
		ChangesHash:     storage.NewPatch().PatchHash(),
		NextFusionPrice: wantNextF,
		NextWorkPrice:   wantNextW,
	}
	signMomentum(m280, h.producer)

	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: m280, AccountBlocks: ordered280}, 1_700_000_035); err != nil {
		t.Fatalf("post-DP momentum with 280 blocks (200 user + 80 contract) must pass, got: %v", err)
	}

	// 281st block MUST fail with ErrMContentTooBig before body iteration.
	extra := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractReceive,
		Height:               81,
		PreviousHash:         prevC,
		MomentumAcknowledged: m3.Identifier(),
		Address:              types.PlasmaContract,
		FromBlockHash:        types.Hash{0x11, 81},
	}
	extra.Hash = extra.ComputeHash()
	ordered281 := sortBlocksForContent(append(blocks, extra))
	m281 := m280.Copy()
	m281.Content = nom.NewMomentumContent(ordered281)
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: m281, AccountBlocks: ordered281}, 1_700_000_035); !errors.Is(err, vmerr.ErrMContentTooBig) {
		t.Fatalf("post-DP momentum with 281 blocks: got %v, want ErrMContentTooBig", err)
	}
}

// TestP4_04_DetailedContentPositionalMatchAndNonVerdictErrors verifies P4-04:
// VerifyDetailedContentMatch and VerifyMomentum enforce strict positional
// equality AccountBlocks[i].Header() == Content[i], returning plain non-verdict
// errors (IsValidationError == false, never ErrMHashInvalid / ErrMChangesHashInvalid)
// on permuted order, length mismatch, nil block, or header mismatch.
func TestP4_04_DetailedContentPositionalMatchAndNonVerdictErrors(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	m1, err := h.mp.Frontier()
	if err != nil {
		t.Fatalf("Frontier: %v", err)
	}

	alice := makeKeypair(0xb1)
	bob := makeKeypair(0xb2)
	b1 := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m1.Identifier(), 10, types.ZnnTokenStandard, nil)
	signAccountBlock(b1, alice)
	b2 := makeUserSend(bob, alice.addr, 1, types.ZeroHash, m1.Identifier(), 20, types.ZnnTokenStandard, nil)
	signAccountBlock(b2, bob)

	sorted := sortBlocksForContent([]*nom.AccountBlock{b1, b2})
	permuted := []*nom.AccountBlock{sorted[1], sorted[0]}

	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    m1.Hash,
		Height:          2,
		TimestampUnix:   1_700_000_010,
		Content:         nom.NewMomentumContent(sorted),
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	signMomentum(m, h.producer)

	// Sanity: sorted order passes.
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: m, AccountBlocks: sorted}, 1_700_000_015); err != nil {
		t.Fatalf("sorted detailed momentum failed: %v", err)
	}

	cases := []struct {
		name   string
		blocks []*nom.AccountBlock
	}{
		{"permuted_order", permuted},
		{"length_mismatch_short", []*nom.AccountBlock{sorted[0]}},
		{"length_mismatch_long", []*nom.AccountBlock{sorted[0], sorted[1], sorted[1]}},
		{"nil_block", []*nom.AccountBlock{sorted[0], nil}},
		{"wrong_header", func() []*nom.AccountBlock {
			wrong := sorted[1].Copy()
			wrong.Amount = common.FromUint64(999)
			signAccountBlock(wrong, bob)
			return []*nom.AccountBlock{sorted[0], wrong}
		}()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dm := &nom.DetailedMomentum{Momentum: m, AccountBlocks: tc.blocks}
			err := VerifyMomentum(h.ctx(), dm, 1_700_000_015)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if vmerr.IsValidationError(err) {
				t.Fatalf("%s returned validation verdict %v; want plain non-verdict error", tc.name, err)
			}
			if errors.Is(err, vmerr.ErrMHashInvalid) || errors.Is(err, vmerr.ErrMChangesHashInvalid) {
				t.Fatalf("%s must never wrap ErrMHashInvalid/ErrMChangesHashInvalid, got %v", tc.name, err)
			}
			if directErr := VerifyDetailedContentMatch(dm); directErr == nil || vmerr.IsValidationError(directErr) {
				t.Fatalf("VerifyDetailedContentMatch(%s) = %v; want non-nil non-verdict error", tc.name, directErr)
			}
		})
	}
}

// TestP4_05_SporkEnforcementHeightZeroActivation verifies P4-05 / P2-02:
// a spork with Activated=true and EnforcementHeight=0 is inactive at height 1
// and active at height >= 2 (matching chain.IsSporkEnforcedAt).
func TestP4_05_SporkEnforcementHeightZeroActivation(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)

	// Commit height 2 activating DynamicPlasmaSpork & EmbeddedRefundSpork with EnforcementHeight=0,
	// plus an inactive spork with Activated=false, EnforcementHeight=0.
	inactiveID := types.Hash{0xde, 0xad}
	m2 := h.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasma", true, 0)
		writeSpork(t, ms, types.EmbeddedRefundSpork, "EmbeddedRefund", true, 0)
		writeSpork(t, ms, inactiveID, "Inactive", false, 0)
	})

	ms, rel := h.mp.GetFrontierMomentumStore()
	defer rel()

	for _, sporkID := range []types.Hash{types.DynamicPlasmaSpork, types.EmbeddedRefundSpork} {
		active1, err := isSporkActiveAtHeight(ms, 1, sporkID)
		if err != nil || active1 {
			t.Fatalf("spork %s at height 1 (enf=0): got (%v, %v), want (false, nil)", sporkID, active1, err)
		}
		active2, err := isSporkActiveAtHeight(ms, 2, sporkID)
		if err != nil || !active2 {
			t.Fatalf("spork %s at height 2 (enf=0): got (%v, %v), want (true, nil)", sporkID, active2, err)
		}
	}
	activeInactive, err := isSporkActiveAtHeight(ms, 2, inactiveID)
	if err != nil || activeInactive {
		t.Fatalf("inactive spork (enf=0) at height 2: got (%v, %v), want (false, nil)", activeInactive, err)
	}

	// Recovery height for EmbeddedRefundSpork with Activated=true, EnforcementHeight=0 is 2!
	recH, found, err := EmbeddedRefundRecoveryHeightWithParams(ms, 1, h.params)
	if err != nil || !found || recH != 2 {
		t.Fatalf("EmbeddedRefundRecoveryHeightWithParams(enf=0, sendH=1) = (%d, %v, %v), want (2, true, nil)", recH, found, err)
	}

	// VerifyMomentum at height 3 (prev=m2 at height 2, where DP with enf=0 is active) MUST require v2!
	m3v1 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    m2.Hash,
		Height:          3,
		TimestampUnix:   1_700_000_020,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: m3v1}, 1_700_000_025); !errors.Is(err, vmerr.ErrMVersionInvalid) {
		t.Fatalf("height 3 with DP enf=0 and Version=1: got %v, want ErrMVersionInvalid", err)
	}
}

// TestP4_07_CanonicalErrorMessagesAndWrapping verifies P4-07 exact error wording
// and sentinel wrapping across AccountBlock and Momentum verifiers.
func TestP4_07_CanonicalErrorMessagesAndWrapping(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	m1, err := h.mp.Frontier()
	if err != nil {
		t.Fatalf("Frontier: %v", err)
	}

	alice := makeKeypair(0xc1)
	bob := makeKeypair(0xc2)

	// 1. AccountBlock chain-id mismatch formatting: "%w - expected %d but received %d" (historical swap: ErrMChainIdentifierMismatch).
	badChainBlk := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m1.Identifier(), 10, types.ZnnTokenStandard, nil)
	badChainBlk.ChainIdentifier = 99
	signAccountBlock(badChainBlk, alice)
	if err := VerifyAccountBlock(h.ctx(), badChainBlk, false); !errors.Is(err, vmerr.ErrMChainIdentifierMismatch) || !strings.Contains(err.Error(), "- expected 1 but received 99") {
		t.Fatalf("AccountBlock chain-id mismatch: got %v, want ErrMChainIdentifierMismatch with '- expected 1 but received 99'", err)
	}

	// 2. Momentum chain-id mismatch formatting: "%w - expected %d but received %d".
	badChainMom := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 99,
		PreviousHash:    m1.Hash,
		Height:          2,
		TimestampUnix:   1_700_000_010,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: badChainMom}, 1_700_000_015); !errors.Is(err, vmerr.ErrABChainIdentifierMismatch) || !strings.Contains(err.Error(), "- expected 1 but received 99") {
		t.Fatalf("Momentum chain-id mismatch: got %v, want ErrABChainIdentifierMismatch with '- expected 1 but received 99'", err)
	}

	// 3. ContractReceive referencing an unconfirmed FromBlockHash -> ErrABMAInvalidForAutoGenerated.
	unconfirmedSend := makeUserSend(alice, types.PlasmaContract, 1, types.ZeroHash, m1.Identifier(), 10, types.QsrTokenStandard, nil)
	signAccountBlock(unconfirmedSend, alice)
	if err := h.ap.AddAccountBlockTransaction(&chain.AccountBlockTransaction{
		Block:   unconfirmedSend,
		Changes: storage.NewPatch(),
	}, false, 0, 0); err != nil {
		t.Fatalf("AddAccountBlockTransaction unconfirmed: %v", err)
	}
	crUnconf := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractReceive,
		Height:               1,
		MomentumAcknowledged: m1.Identifier(),
		Address:              types.PlasmaContract,
		FromBlockHash:        unconfirmedSend.Hash,
	}
	crUnconf.Hash = crUnconf.ComputeHash()
	if err := VerifyAccountBlock(h.ctx(), crUnconf, false); !errors.Is(err, vmerr.ErrABMAInvalidForAutoGenerated) {
		t.Fatalf("ContractReceive unconfirmed FromBlockHash: got %v, want ErrABMAInvalidForAutoGenerated", err)
	}

	// 4. Descendant non-zero ChangesHash -> DescendantVerifyError("account-block changes-hash must be zero").
	confirmedSend := makeUserSend(bob, types.PlasmaContract, 1, types.ZeroHash, m1.Identifier(), 10, types.QsrTokenStandard, nil)
	signAccountBlock(confirmedSend, bob)
	m2 := h.commitNextMomentum(1_700_000_010, 1, 0, 0, []*nom.AccountBlock{confirmedSend}, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasma", true, 0)
	})

	badDesc := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractSend,
		Height:               1,
		MomentumAcknowledged: m2.Identifier(),
		Address:              types.PlasmaContract,
		ToAddress:            bob.addr,
		TokenStandard:        types.QsrTokenStandard,
		Amount:               common.FromUint64(10),
		ChangesHash:          types.Hash{0x42}, // non-zero!
	}
	badDesc.Hash = badDesc.ComputeHash()
	parentCR := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractReceive,
		Height:               2,
		PreviousHash:         badDesc.Hash,
		MomentumAcknowledged: m2.Identifier(),
		Address:              types.PlasmaContract,
		FromBlockHash:        confirmedSend.Hash,
		DescendantBlocks:     []*nom.AccountBlock{badDesc},
	}
	parentCR.Hash = parentCR.ComputeHash()
	if err := VerifyAccountBlockTransaction(h.ctx(), &chain.AccountBlockTransaction{Block: parentCR}, true, false); !errors.Is(err, vmerr.ErrABDescendantVerify) || !strings.Contains(err.Error(), "account-block changes-hash must be zero") {
		t.Fatalf("descendant non-zero ChangesHash: got %v, want DescendantVerifyError with 'account-block changes-hash must be zero'", err)
	}

	// 5. Post-DP fusion/work price mismatch formatting: "have <locallyComputed>, want <momentumCarried>: %w" (P4-07).
	m3 := h.commitNextMomentum(1_700_000_020, 2, 2_000, 1_500, nil, nil)
	vars := pow.DefaultPlasmaVariables()
	wantF := pow.NextResourcePrice(2_000, 0, vars.FusedPlasmaTarget, vars)
	wantW := pow.NextResourcePrice(1_500, 0, vars.PowPlasmaTarget, vars)

	mBadF := &nom.Momentum{
		Version:         2,
		ChainIdentifier: 1,
		PreviousHash:    m3.Hash,
		Height:          4,
		TimestampUnix:   1_700_000_030,
		ChangesHash:     storage.NewPatch().PatchHash(),
		NextFusionPrice: wantF + 7,
		NextWorkPrice:   wantW,
	}
	wantFPrefix := fmt.Sprintf("have %d, want %d: %s", wantF, wantF+7, vmerr.ErrMFusionPriceMismatch.Error())
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: mBadF}, 1_700_000_035); !errors.Is(err, vmerr.ErrMFusionPriceMismatch) || err.Error() != wantFPrefix {
		t.Fatalf("post-DP fusion price mismatch: got %q, want %q", err, wantFPrefix)
	}
	mBadW := mBadF.Copy()
	mBadW.NextFusionPrice = wantF
	mBadW.NextWorkPrice = wantW + 9
	wantWPrefix := fmt.Sprintf("have %d, want %d: %s", wantW, wantW+9, vmerr.ErrMWorkPriceMismatch.Error())
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: mBadW}, 1_700_000_035); !errors.Is(err, vmerr.ErrMWorkPriceMismatch) || err.Error() != wantWPrefix {
		t.Fatalf("post-DP work price mismatch: got %q, want %q", err, wantWPrefix)
	}

	// 6. Non-canonical acknowledgement in post-DP VerifyMomentum wraps BOTH
	// ErrMStaleAcknowledgement and ErrABMAMissing.
	bogusMA := types.HashHeight{Hash: types.Hash{0xfe, 0xed}, Height: 3}
	blkNonCanon := makeUserSend(alice, bob.addr, 1, types.ZeroHash, bogusMA, 10, types.ZnnTokenStandard, nil)
	blkNonCanon.FusedPlasma = 42_000
	signAccountBlock(blkNonCanon, alice)
	mNonCanon := &nom.Momentum{
		Version:         2,
		ChainIdentifier: 1,
		PreviousHash:    m3.Hash,
		Height:          4,
		TimestampUnix:   1_700_000_030,
		Content:         nom.NewMomentumContent([]*nom.AccountBlock{blkNonCanon}),
		ChangesHash:     storage.NewPatch().PatchHash(),
		NextFusionPrice: wantF,
		NextWorkPrice:   wantW,
	}
	errNonCanon := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: mNonCanon, AccountBlocks: []*nom.AccountBlock{blkNonCanon}}, 1_700_000_035)
	if !errors.Is(errNonCanon, vmerr.ErrMStaleAcknowledgement) || !errors.Is(errNonCanon, vmerr.ErrABMAMissing) {
		t.Fatalf("non-canonical ack in VerifyMomentum: got %v, want wrapped ErrMStaleAcknowledgement + ErrABMAMissing", errNonCanon)
	}
}

// TestP4_09_CustomProtocolParamsSporkIDsInVerifier verifies P4-09:
// verifier spork lookups route through ProtocolParams.Config() spork IDs
// instead of mutable package-level types.*Spork globals.
func TestP4_09_CustomProtocolParamsSporkIDsInVerifier(t *testing.T) {
	t.Parallel()
	customDP := types.Hash{0xaa, 0x01}
	customRefund := types.Hash{0xaa, 0x02}
	customAccel := types.Hash{0xaa, 0x03}
	customEpoch := types.Hash{0xaa, 0x04}

	cfg := common.AlphanetParams().Config()
	cfg.DynamicPlasmaSporkID = customDP
	cfg.EmbeddedRefundSporkID = customRefund
	cfg.AcceleratorSporkID = customAccel
	cfg.EpochRewardTermsSporkID = customEpoch
	cfg.ImplementedSporks[0].ID = customAccel
	cfg.ImplementedSporks[5].ID = customDP
	cfg.ImplementedSporks[6].ID = customRefund
	cfg.ImplementedSporks[7].ID = customEpoch
	params, err := common.NewProtocolParams(cfg)
	if err != nil {
		t.Fatalf("NewProtocolParams: %v", err)
	}

	h := newHarness(t, params)

	// Height 2: default Alphanet spork IDs are NOT active (and not even needed);
	// commit height 2 with customDP inactive to verify Version=1 passes.
	m2 := h.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, customDP, "CustomDP", false, 0)
	})
	m3v1 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    m2.Hash,
		Height:          3,
		TimestampUnix:   1_700_000_020,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: m3v1}, 1_700_000_025); err != nil {
		t.Fatalf("custom params before customDP activation should accept Version=1, got: %v", err)
	}

	// Also prove directly on a MomentumStore overlay that activating ONLY the default
	// global types.DynamicPlasmaSpork does NOT trigger DP under custom params!
	ov := storage.NewFlatOverlay(nil, nil, nil)
	msDefaultOnly := chain.NewMomentumStoreOverlay(ov, nil, nil)
	if err := msDefaultOnly.SetFrontier(m2); err != nil {
		t.Fatalf("SetFrontier: %v", err)
	}
	writeSpork(t, msDefaultOnly, types.DynamicPlasmaSpork, "DefaultDP", true, 0)
	if err := VerifyMomentum(NewStoreContext(msDefaultOnly, nil, nil, params), &nom.DetailedMomentum{Momentum: m3v1}, 1_700_000_025); err != nil {
		t.Fatalf("custom params must ignore default DynamicPlasmaSpork global, got: %v", err)
	}

	// Now activate customDP and customRefund at height 3 with EnforcementHeight=3 (active at h >= 3).
	m3 := h.commitNextMomentum(1_700_000_020, 1, 0, 0, nil, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, customDP, "CustomDP", true, 3)
		writeSpork(t, ms, customRefund, "CustomRefund", true, 3)
	})

	ms, rel := h.mp.GetFrontierMomentumStore()
	defer rel()

	recH, found, err := EmbeddedRefundRecoveryHeightWithParams(ms, 1, params)
	if err != nil || !found || recH != 3 {
		t.Fatalf("EmbeddedRefundRecoveryHeightWithParams(customRefund, enf=3) = (%d, %v, %v), want (3, true, nil)", recH, found, err)
	}

	// Height 4 with Version=1 MUST now fail ErrMVersionInvalid because customDP is active at h=3!
	m4v1 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    m3.Hash,
		Height:          4,
		TimestampUnix:   1_700_000_030,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: m4v1}, 1_700_000_035); !errors.Is(err, vmerr.ErrMVersionInvalid) {
		t.Fatalf("height 4 with customDP active and Version=1: got %v, want ErrMVersionInvalid", err)
	}
}

// TestP4_04_VerifyMomentumBodyTamperMarkedBodyDeliveryError verifies P4-04
// residual in VerifyMomentum: tampering with uncommitted AccountBlock fields
// (while preserving Momentum.Header & Content headers) marks Step 9/10 errors
// with UncommittedBodyError (IsBodyDeliveryError == true), whereas genuine
// header-committed failures stay unmarked (IsBodyDeliveryError == false).
func TestP4_04_VerifyMomentumBodyTamperMarkedBodyDeliveryError(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	h.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasma", true, 0)
	})
	m3 := h.commitNextMomentum(1_700_000_020, 2, pow.MinResourcePrice, pow.MinResourcePrice, nil, nil)

	alice := makeKeypair(0xd1)
	bob := makeKeypair(0xd2)
	blk := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m3.Identifier(), 10, types.ZnnTokenStandard, nil)
	blk.FusedPlasma = pow.AccountBlockBasePlasma
	signAccountBlock(blk, alice)

	vars := pow.DefaultPlasmaVariables()
	wantF := pow.NextResourcePrice(pow.MinResourcePrice, pow.AccountBlockBasePlasma, vars.FusedPlasmaTarget, vars)
	wantW := pow.NextResourcePrice(pow.MinResourcePrice, 0, vars.PowPlasmaTarget, vars)

	m4 := &nom.Momentum{
		Version:         2,
		ChainIdentifier: 1,
		PreviousHash:    m3.Hash,
		Height:          4,
		TimestampUnix:   1_700_000_030,
		Content:         nom.NewMomentumContent([]*nom.AccountBlock{blk}),
		ChangesHash:     storage.NewPatch().PatchHash(),
		NextFusionPrice: wantF,
		NextWorkPrice:   wantW,
	}
	signMomentum(m4, h.producer)

	// Tamper with blk.FusedPlasma WITHOUT re-computing blk.Hash (keeps Header() == Content[0]!).
	tampered := blk.Copy()
	tampered.FusedPlasma = 1 // triggers ErrMBlockPriceTooSmall inside Step 9!
	err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: m4, AccountBlocks: []*nom.AccountBlock{tampered}}, 1_700_000_035)
	if !errors.Is(err, vmerr.ErrMBlockPriceTooSmall) || !vmerr.IsBodyDeliveryError(err) {
		t.Fatalf("tampered wire FusedPlasma: got err=%v body=%v, want ErrMBlockPriceTooSmall + IsBodyDeliveryError=true",
			err, vmerr.IsBodyDeliveryError(err))
	}

	// Contrast: genuinely invalid Momentum.NextFusionPrice with honest committed block body -> NOT body delivery!
	badHdr := m4.Copy()
	badHdr.NextFusionPrice = wantF + 1
	errHdr := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: badHdr, AccountBlocks: []*nom.AccountBlock{blk}}, 1_700_000_035)
	if !errors.Is(errHdr, vmerr.ErrMFusionPriceMismatch) || vmerr.IsBodyDeliveryError(errHdr) {
		t.Fatalf("honest invalid NextFusionPrice: got err=%v body=%v, want ErrMFusionPriceMismatch + IsBodyDeliveryError=false",
			errHdr, vmerr.IsBodyDeliveryError(errHdr))
	}
}

// TestPhase2_Finding3_VerifierSporkAtAcknowledgedHeight verifies Phase 2
// Finding 3 in verifier: when a spork activation lands at height 5 with
// EnforcementHeight = 3, verifier lookups at acknowledged heights 3 and 4
// treat the spork as INACTIVE (not retroactively active), and ACTIVE at >= 5.
func TestPhase2_Finding3_VerifierSporkAtAcknowledgedHeight(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)

	h.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, nil) // h=2
	m3 := h.commitNextMomentum(1_700_000_020, 1, 0, 0, nil, nil)
	m4 := h.commitNextMomentum(1_700_000_030, 1, 0, 0, nil, nil)
	// Height 5: activate DynamicPlasmaSpork & EmbeddedRefundSpork with EnforcementHeight=3 (landed at 5!).
	h.commitNextMomentum(1_700_000_040, 1, 0, 0, nil, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasma", true, 3)
		writeSpork(t, ms, types.EmbeddedRefundSpork, "EmbeddedRefund", true, 3)
	})
	_ = m3

	ms5, rel := h.mp.GetFrontierMomentumStore()
	defer rel()

	for _, ht := range []uint64{2, 3, 4} {
		active, err := isSporkActiveAtHeight(ms5, ht, types.DynamicPlasmaSpork)
		if err != nil || active {
			t.Fatalf("DP landed at 5 (enf=3) at h=%d: got (%v, %v), want (false, nil)", ht, active, err)
		}
		mask, err := sporkMaskAtHeight(ms5, ht, h.params)
		if err != nil || mask != 0 {
			t.Fatalf("sporkMask at h=%d (landed at 5): got (%d, %v), want (0, nil)", ht, mask, err)
		}
	}
	if active5, err := isSporkActiveAtHeight(ms5, 5, types.DynamicPlasmaSpork); err != nil || !active5 {
		t.Fatalf("DP landed at 5 (enf=3) at h=5: got (%v, %v), want (true, nil)", active5, err)
	}
	// EmbeddedRefundRecoveryHeight for send confirmed at h=2 must be 5 (NOT 3)!
	recH, found, err := EmbeddedRefundRecoveryHeightWithParams(ms5, 2, h.params)
	if err != nil || !found || recH != 5 {
		t.Fatalf("EmbeddedRefundRecoveryHeightWithParams(landed=5, enf=3) = (%d, %v, %v), want (5, true, nil)", recH, found, err)
	}

	// VerifyAccountBlock receiveData (Step 12): UserReceive with non-empty Data acknowledging m4 (h=4 < 5)
	// MUST NOT fail ErrABDataMustBeEmpty because DP had not landed yet at h=4!
	alice := makeKeypair(0xe1)
	bob := makeKeypair(0xe2)
	sendBlk := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m3.Identifier(), 10, types.ZnnTokenStandard, nil)
	signAccountBlock(sendBlk, alice)
	// Put confirmed send in h=6? Instead test Step 12 directly via accountBlockVerifier.receiveData!
	abv := &accountBlockVerifier{
		ac:     &accountBlockContext{frontierStore: ms5},
		params: h.params,
	}
	recvAt4 := &nom.AccountBlock{
		BlockType:            nom.BlockTypeUserReceive,
		MomentumAcknowledged: m4.Identifier(),
		Data:                 []byte{0x01, 0x02},
	}
	if err := abv.receiveData(recvAt4); err != nil {
		t.Fatalf("UserReceive with Data acknowledging h=4 (before DP landed at 5) must pass, got: %v", err)
	}
	m5, _ := ms5.Frontier()
	recvAt5 := &nom.AccountBlock{
		BlockType:            nom.BlockTypeUserReceive,
		MomentumAcknowledged: m5.Identifier(),
		Data:                 []byte{0x01, 0x02},
	}
	if err := abv.receiveData(recvAt5); !errors.Is(err, vmerr.ErrABDataMustBeEmpty) {
		t.Fatalf("UserReceive with Data acknowledging h=5 (after DP landed at 5): got %v, want ErrABDataMustBeEmpty", err)
	}
}

// TestP4_Finding3_PostDPMaxContentBytesMarkedBodyDeliveryError verifies Phase 4
// Finding 3 (anti-poisoning): post-DynamicPlasmaSpork encoded AccountBlock
// content-size overflow (and ErrMaxDescendantDepth during SerializeProto) is
// wrapped with vmerr.UncommittedBodyError so peers bloating uncommitted wire
// body fields (e.g. Signature / DescendantBlocks) cannot blacklist a canonical
// momentum hash, while header-committed Content-length overflow remains unmarked.
func TestP4_Finding3_PostDPMaxContentBytesMarkedBodyDeliveryError(t *testing.T) {
	t.Parallel()
	alice := makeKeypair(0xf1)
	bob := makeKeypair(0xf2)

	// Measure the exact protobuf size of an honest signed user block.
	probeH := newHarness(t, nil)
	probeH.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasma", true, 0)
	})
	probeM3 := probeH.commitNextMomentum(1_700_000_020, 2, pow.MinResourcePrice, pow.MinResourcePrice, nil, nil)
	probeBlk := makeUserSend(alice, bob.addr, 1, types.ZeroHash, probeM3.Identifier(), 10, types.ZnnTokenStandard, nil)
	probeBlk.FusedPlasma = pow.AccountBlockBasePlasma
	signAccountBlock(probeBlk, alice)
	rawProbe, err := probeBlk.SerializeProto()
	if err != nil {
		t.Fatalf("SerializeProto(honest): %v", err)
	}

	// Configure a tight MaxMomentumContentBytes equal to len(rawProbe).
	cfg := common.AlphanetParams().WithGenesis(1_700_000_000, types.DefaultSporkAddress).Config()
	cfg.MaxMomentumContentBytes = len(rawProbe)
	params, err := common.NewProtocolParams(cfg)
	if err != nil {
		t.Fatalf("NewProtocolParams: %v", err)
	}

	h := newHarness(t, params)
	h.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasma", true, 0)
	})
	m3 := h.commitNextMomentum(1_700_000_020, 2, pow.MinResourcePrice, pow.MinResourcePrice, nil, nil)

	blk := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m3.Identifier(), 10, types.ZnnTokenStandard, nil)
	blk.FusedPlasma = pow.AccountBlockBasePlasma
	signAccountBlock(blk, alice)

	vars := pow.DefaultPlasmaVariables()
	wantF := pow.NextResourcePrice(pow.MinResourcePrice, pow.AccountBlockBasePlasma, vars.FusedPlasmaTarget, vars)
	wantW := pow.NextResourcePrice(pow.MinResourcePrice, 0, vars.PowPlasmaTarget, vars)

	m4 := &nom.Momentum{
		Version:         2,
		ChainIdentifier: 1,
		PreviousHash:    m3.Hash,
		Height:          4,
		TimestampUnix:   1_700_000_030,
		Content:         nom.NewMomentumContent([]*nom.AccountBlock{blk}),
		ChangesHash:     storage.NewPatch().PatchHash(),
		NextFusionPrice: wantF,
		NextWorkPrice:   wantW,
	}
	signMomentum(m4, h.producer)

	// 1. Honest block fits exactly within MaxMomentumContentBytes and passes.
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: m4, AccountBlocks: []*nom.AccountBlock{blk}}, 1_700_000_035); err != nil {
		t.Fatalf("honest block at exact MaxMomentumContentBytes failed: %v", err)
	}

	// 2. Bloated uncommitted Signature (same Hash/Header!) exceeds MaxMomentumContentBytes ->
	//    ErrMContentTooBig + IsValidationError + IsBodyDeliveryError!
	bloatedSig := blk.Copy()
	bloatedSig.Signature = make([]byte, 512)
	errBloated := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: m4, AccountBlocks: []*nom.AccountBlock{bloatedSig}}, 1_700_000_035)
	if !errors.Is(errBloated, vmerr.ErrMContentTooBig) || !vmerr.IsValidationError(errBloated) || !vmerr.IsBodyDeliveryError(errBloated) {
		t.Fatalf("bloated wire Signature: err=%v validation=%v body=%v, want ErrMContentTooBig + validation=true + body=true",
			errBloated, vmerr.IsValidationError(errBloated), vmerr.IsBodyDeliveryError(errBloated))
	}

	// 3. Descendant chain exceeding nom.MaxDescendantDepth (same Hash/Header!) ->
	//    ErrMContentTooBig + IsValidationError + IsBodyDeliveryError!
	deep := &nom.AccountBlock{Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeContractSend}
	for i := 0; i < nom.MaxDescendantDepth; i++ {
		deep = &nom.AccountBlock{
			Version:          1,
			ChainIdentifier:  1,
			BlockType:        nom.BlockTypeContractSend,
			DescendantBlocks: []*nom.AccountBlock{deep},
		}
	}
	tooDeep := blk.Copy()
	tooDeep.DescendantBlocks = []*nom.AccountBlock{deep}
	errDeep := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: m4, AccountBlocks: []*nom.AccountBlock{tooDeep}}, 1_700_000_035)
	if !errors.Is(errDeep, vmerr.ErrMContentTooBig) || !vmerr.IsValidationError(errDeep) || !vmerr.IsBodyDeliveryError(errDeep) {
		t.Fatalf("over-deep wire DescendantBlocks: err=%v validation=%v body=%v, want ErrMContentTooBig + validation=true + body=true",
			errDeep, vmerr.IsValidationError(errDeep), vmerr.IsBodyDeliveryError(errDeep))
	}

	// 4. Contrast: header-committed Content length exceeding maxContentLen (281) stays unmarked (IsBodyDeliveryError == false).
	oversizedContent := make(nom.MomentumContent, 281)
	for i := range oversizedContent {
		oversizedContent[i] = types.AccountHeader{
			Address: types.PlasmaContract,
			HashHeight: types.HashHeight{
				Height: uint64(i + 1),
				Hash:   types.Hash{0xaa, byte(i >> 8), byte(i)},
			},
		}
	}
	m281 := m4.Copy()
	m281.Content = oversizedContent
	signMomentum(m281, h.producer)
	errHdr := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: m281}, 1_700_000_035)
	if !errors.Is(errHdr, vmerr.ErrMContentTooBig) || vmerr.IsBodyDeliveryError(errHdr) {
		t.Fatalf("header-committed 281-entry Content: err=%v body=%v, want ErrMContentTooBig + body=false",
			errHdr, vmerr.IsBodyDeliveryError(errHdr))
	}
}

// TestP4_Iter4_Finding1_V1PriceFieldsMarkedBodyDeliveryError verifies Phase 4
// Iter 4 Finding 1: on V1 momentums, NextFusionPrice and NextWorkPrice are
// outside Momentum.ComputeHash(), so non-zero V1 price fields MUST return
// vmerr.UncommittedBodyError(vmerr.ErrMDataMustBeZero) (IsValidationError=true,
// IsBodyDeliveryError=true), while non-empty Data (which IS inside ComputeHash)
// stays unwrapped (IsBodyDeliveryError=false).
func TestP4_Iter4_Finding1_V1PriceFieldsMarkedBodyDeliveryError(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	m1, _ := h.mp.Frontier()

	baseV1 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    m1.Hash,
		Height:          2,
		TimestampUnix:   1_700_000_010,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	signMomentum(baseV1, h.producer)

	// Baseline honest V1 momentum passes.
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: baseV1}, 1_700_000_015); err != nil {
		t.Fatalf("honest V1 momentum failed: %v", err)
	}

	// Non-zero V1 price fields keep baseV1.Hash == ComputeHash() untouched and MUST be marked body-delivery errors!
	for _, tc := range []struct {
		name string
		f, w uint64
	}{
		{"fusion_only", 1, 0},
		{"work_only", 0, 1},
		{"both", 1000, 1000},
	} {
		tampered := baseV1.Copy()
		tampered.NextFusionPrice = tc.f
		tampered.NextWorkPrice = tc.w
		if tampered.ComputeHash() != baseV1.Hash {
			t.Fatalf("%s: V1 ComputeHash unexpectedly changed on price field mutation", tc.name)
		}
		err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: tampered}, 1_700_000_015)
		if !errors.Is(err, vmerr.ErrMDataMustBeZero) || !vmerr.IsValidationError(err) || !vmerr.IsBodyDeliveryError(err) {
			t.Fatalf("%s: err=%v validation=%v body=%v, want ErrMDataMustBeZero + validation=true + body=true",
				tc.name, err, vmerr.IsValidationError(err), vmerr.IsBodyDeliveryError(err))
		}
	}

	// Contrast: V1 momentum with non-empty Data (committed to by ComputeHash) stays unmarked (IsBodyDeliveryError=false).
	badData := baseV1.Copy()
	badData.Data = []byte{0x01}
	signMomentum(badData, h.producer)
	if badData.Hash == baseV1.Hash {
		t.Fatalf("non-empty Data must change V1 ComputeHash")
	}
	errData := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: badData}, 1_700_000_015)
	if !errors.Is(errData, vmerr.ErrMDataMustBeZero) || !vmerr.IsValidationError(errData) || vmerr.IsBodyDeliveryError(errData) {
		t.Fatalf("non-empty Data: err=%v validation=%v body=%v, want ErrMDataMustBeZero + validation=true + body=false",
			errData, vmerr.IsValidationError(errData), vmerr.IsBodyDeliveryError(errData))
	}
}

// TestP7_41_ChainedUserSendWithDescendantPrecedence verifies P7-41:
//   - For ANY block type carrying DescendantBlocks (including BlockTypeUserSend),
//     both getAccountBlockContext and previous()/momentumAcknowledged() anchor
//     the previous-link lookup on block.DescendantBlocks[0].Previous().
//   - A chained UserSend whose first descendant links onto the account frontier
//     (both empty H=0 and non-empty H=1 accounts) passes VerifyAccountBlock and
//     fails VerifyAccountBlockTransaction with ErrABDescendantMustBeZero (thus
//     winning over downstream plasma & balance checks in Supervisor.ApplyBlock).
//   - Earlier verifier checks (chainId=0, version, blockType, negative/MSB
//     amount, missing MA, non-zero FromBlockHash, hash, pubkey, signature) STILL
//     run before ErrABDescendantMustBeZero.
//   - Unchained / zero-height / nil descendants return ErrABPreviousMissing
//     without panicking.
func TestP7_41_ChainedUserSendWithDescendantPrecedence(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	m1, _ := h.mp.Frontier()

	alice := makeKeypair(0xc1)
	bob := makeKeypair(0xc2)
	carol := makeKeypair(0xc3)

	// Commit height-1 block for Alice so Alice has frontier H=1 while Carol has empty frontier H=0.
	aliceB1 := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m1.Identifier(), 10, types.ZnnTokenStandard, nil)
	m2 := h.commitNextMomentum(1_700_000_010, 1, 0, 0, []*nom.AccountBlock{aliceB1}, nil)

	// Helper to build a chained UserSend with 1 descendant on top of prevHH (height prevH -> child prevH+1 -> head prevH+2).
	makeChainedUserSend := func(sender testKeypair, prevHH types.HashHeight) *nom.AccountBlock {
		child := makeUserSend(sender, bob.addr, prevHH.Height+1, prevHH.Hash, m2.Identifier(), 1, types.ZnnTokenStandard, nil)
		// Head sits one height above child with huge amount (above balance!) and zero plasma.
		head := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      1,
			BlockType:            nom.BlockTypeUserSend,
			Address:              sender.addr,
			ToAddress:            bob.addr,
			Height:               prevHH.Height + 2,
			PreviousHash:         child.Hash,
			MomentumAcknowledged: m2.Identifier(),
			Amount:               common.FromUint64(999_999_999_999),
			TokenStandard:        types.ZnnTokenStandard,
			DescendantBlocks:     []*nom.AccountBlock{child},
		}
		signAccountBlock(head, sender)
		return head
	}

	// Verify full external precedence pipeline: VerifyAccountBlock followed by VerifyAccountBlockTransaction
	// (matching Supervisor.ApplyBlock External=true BEFORE EnoughPlasma / ApplySend balance checks).
	verifyExternal := func(blk *nom.AccountBlock) error {
		if err := VerifyAccountBlock(h.ctx(), blk, true); err != nil {
			return err
		}
		return VerifyAccountBlockTransaction(h.ctx(), &chain.AccountBlockTransaction{Block: blk}, true, true)
	}

	// 1. Both non-empty account (Alice, H=1 -> child H=2 -> head H=3) and empty account (Carol, H=0 -> child H=1 -> head H=2)
	//    pass VerifyAccountBlock and return ErrABDescendantMustBeZero on VerifyAccountBlockTransaction!
	for _, tc := range []struct {
		name   string
		sender testKeypair
		prevHH types.HashHeight
	}{
		{"funded_H1_account", alice, aliceB1.Identifier()},
		{"empty_H0_account", carol, types.ZeroHashHeight},
	} {
		head := makeChainedUserSend(tc.sender, tc.prevHH)
		if err := VerifyAccountBlock(h.ctx(), head, true); err != nil {
			t.Fatalf("%s VerifyAccountBlock(chained user send): got %v, want nil", tc.name, err)
		}
		if err := verifyExternal(head); !errors.Is(err, vmerr.ErrABDescendantMustBeZero) {
			t.Fatalf("%s verifyExternal(chained user send): got %v, want ErrABDescendantMustBeZero", tc.name, err)
		}
	}

	// 2. Fault precedence on chained UserSend (Alice H=1): every earlier fault MUST beat ErrABDescendantMustBeZero!
	base := makeChainedUserSend(alice, aliceB1.Identifier())
	precedenceCases := []struct {
		name   string
		mutate func(b *nom.AccountBlock)
		want   error
	}{
		{"chainId_zero", func(b *nom.AccountBlock) { b.ChainIdentifier = 0; signAccountBlock(b, alice) }, vmerr.ErrMChainIdentifierMissing},
		{"version_zero", func(b *nom.AccountBlock) { b.Version = 0; signAccountBlock(b, alice) }, vmerr.ErrABVersionMissing},
		{"version_invalid", func(b *nom.AccountBlock) { b.Version = 9; signAccountBlock(b, alice) }, vmerr.ErrABVersionInvalid},
		{"type_zero", func(b *nom.AccountBlock) { b.BlockType = 0; signAccountBlock(b, alice) }, vmerr.ErrABTypeMissing},
		{"type_genesis", func(b *nom.AccountBlock) { b.BlockType = nom.BlockTypeGenesisReceive; signAccountBlock(b, alice) }, vmerr.ErrABTypeMustNotBeGenesis},
		{"type_contract_on_user", func(b *nom.AccountBlock) { b.BlockType = nom.BlockTypeContractReceive; signAccountBlock(b, alice) }, vmerr.ErrABTypeMustBeUser},
		{"amount_msb_negative_probe", func(b *nom.AccountBlock) {
			b.Amount = common.Uint256{0, 0, 0, uint64(1) << 63}
			signAccountBlock(b, alice)
		}, vmerr.ErrABAmountTooBig},
		{"missing_ma", func(b *nom.AccountBlock) {
			b.MomentumAcknowledged = types.HashHeight{Hash: types.Hash{0x99}, Height: 99}
			signAccountBlock(b, alice)
		}, vmerr.ErrABMAMissing},
		{"nonzero_from_hash", func(b *nom.AccountBlock) { b.FromBlockHash = types.Hash{0x77}; signAccountBlock(b, alice) }, vmerr.ErrABFromBlockHashMustBeZero},
		{"zero_hash", func(b *nom.AccountBlock) { b.Hash = types.ZeroHash }, vmerr.ErrABHashMissing},
		{"bad_hash", func(b *nom.AccountBlock) { b.Hash[0] ^= 0xff }, vmerr.ErrABHashInvalid},
		{"missing_sig", func(b *nom.AccountBlock) { b.Signature = nil }, vmerr.ErrABSignatureMissing},
		{"missing_pubkey", func(b *nom.AccountBlock) { b.PublicKey = nil }, vmerr.ErrABPublicKeyMissing},
		{"bad_sig", func(b *nom.AccountBlock) { b.Signature[0] ^= 0xff }, vmerr.ErrABSignatureInvalid},
		{"wrong_pubkey_owner", func(b *nom.AccountBlock) { signAccountBlock(b, bob) }, vmerr.ErrABPublicKeyWrongAddress},
	}
	for _, tc := range precedenceCases {
		cand := base.Copy()
		tc.mutate(cand)
		err := verifyExternal(cand)
		if !errors.Is(err, tc.want) {
			t.Fatalf("precedence %s: got %v, want %v", tc.name, err, tc.want)
		}
	}

	// 3. Unchained, zero-height, and nil descendants MUST return ErrABPreviousMissing without panicking!
	unchained := base.Copy()
	unchained.DescendantBlocks[0].Height = 10
	unchained.DescendantBlocks[0].PreviousHash = types.Hash{0xde, 0xad}
	signAccountBlock(unchained, alice)
	if err := verifyExternal(unchained); !errors.Is(err, vmerr.ErrABPreviousMissing) {
		t.Fatalf("unchained descendant (H=10): got %v, want ErrABPreviousMissing", err)
	}

	wrongPrevSameHeight := base.Copy()
	wrongPrevSameHeight.DescendantBlocks[0].PreviousHash = types.Hash{0xbe, 0xef}
	signAccountBlock(wrongPrevSameHeight, alice)
	if err := verifyExternal(wrongPrevSameHeight); !errors.Is(err, vmerr.ErrABPreviousMissing) {
		t.Fatalf("unchained descendant (wrong prevHash at H=2): got %v, want ErrABPreviousMissing", err)
	}

	zeroHeightOnEmpty := makeChainedUserSend(carol, types.ZeroHashHeight)
	zeroHeightOnEmpty.DescendantBlocks[0].Height = 0
	zeroHeightOnEmpty.DescendantBlocks[0].PreviousHash = types.ZeroHash
	signAccountBlock(zeroHeightOnEmpty, carol)
	if err := verifyExternal(zeroHeightOnEmpty); !errors.Is(err, vmerr.ErrABPreviousMissing) {
		t.Fatalf("zero-height descendant on empty account: got %v, want ErrABPreviousMissing", err)
	}

	nilDesc := base.Copy()
	nilDesc.DescendantBlocks = []*nom.AccountBlock{nil}
	if err := verifyExternal(nilDesc); !errors.Is(err, vmerr.ErrABPreviousMissing) {
		t.Fatalf("nil descendant element: got %v, want ErrABPreviousMissing", err)
	}
}
