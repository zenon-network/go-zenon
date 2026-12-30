package liquidity

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// Minimal In-Memory VmContext Harness for LiquidityContract Tests
// -----------------------------------------------------------------------------

type liqVmCtx struct {
	as       *chain.AccountStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
}

func newLiqVmCtx(height, ts uint64, params *common.ProtocolParams) *liqVmCtx {
	if params == nil {
		params = common.AlphanetParams().WithGenesis(1_700_000_000, types.DefaultSporkAddress)
	}
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &liqVmCtx{
		as:       chain.NewAccountStoreOverlay(types.LiquidityContract, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: ts},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *liqVmCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *liqVmCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *liqVmCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *liqVmCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *liqVmCtx) Params() *common.ProtocolParams                { return c.params }
func (c *liqVmCtx) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (c *liqVmCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *liqVmCtx) SporkMask() uint8                              { return 0 }
func (c *liqVmCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *liqVmCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *liqVmCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *liqVmCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *liqVmCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *liqVmCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *liqVmCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *liqVmCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.LiquidityContract, to, zts, amount, data)
}

func liqAddr(n uint64) types.Address {
	var a types.Address
	a[0] = 0x00
	binary.BigEndian.PutUint64(a[12:20], n)
	return a
}

func liqHash(n uint64) types.Hash {
	var h types.Hash
	h[0] = 0xcd
	binary.BigEndian.PutUint64(h[24:32], n)
	return h
}

func liqZTS(n byte) types.ZenonTokenStandard {
	var z types.ZenonTokenStandard
	z[0] = 0x02
	z[9] = n
	return z
}

func execLiq(t *testing.T, c *Contract, ctx *liqVmCtx, sel [4]byte, blk *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	t.Helper()
	m, ok := c.GetMethod(sel)
	if !ok {
		t.Fatalf("selector %x not registered", sel)
	}
	return m.ReceiveBlock(ctx, blk)
}

func seedGuardians(t *testing.T, ctx *liqVmCtx) []types.Address {
	t.Helper()
	gs := []types.Address{liqAddr(1), liqAddr(2), liqAddr(3), liqAddr(4), liqAddr(5)}
	si := abi_common.DefaultSecurityInfo(ctx.Params())
	si.Guardians = gs
	si.GuardiansVotes = make([]types.Address, 5)
	if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
		t.Fatalf("SaveSecurityInfo: %v", err)
	}
	return gs
}

// -----------------------------------------------------------------------------
// 1. All 15 Selectors Verified Against SHA3-256 & Spork Variant Registration
// -----------------------------------------------------------------------------

func TestLiquiditySelectorsAndVariants(t *testing.T) {
	cases := []struct {
		sig string
		sel [4]byte
	}{
		{"Update()", SelectorUpdate},
		{"Donate()", SelectorDonate},
		{"Fund(uint256,uint256)", SelectorFund},
		{"BurnZnn(uint256)", SelectorBurnZnn},
		{"SetTokenTuple(string[],uint32[],uint32[],uint256[])", SelectorSetTokenTuple},
		{"LiquidityStake(int64)", SelectorLiquidityStake},
		{"CancelLiquidityStake(hash)", SelectorCancelLiquidityStake},
		{"UnlockLiquidityStakeEntries()", SelectorUnlockLiquidityStakeEntries},
		{"SetAdditionalReward(uint256,uint256)", SelectorSetAdditionalReward},
		{"CollectReward()", SelectorCollectReward},
		{"SetIsHalted(bool)", SelectorSetIsHalted},
		{"ChangeAdministrator(address)", SelectorChangeAdministrator},
		{"ProposeAdministrator(address)", SelectorProposeAdministrator},
		{"NominateGuardians(address[])", SelectorNominateGuardians},
		{"Emergency()", SelectorEmergency},
	}

	full := NewFullContract(nil)
	if len(full.methods) != 15 {
		t.Fatalf("full LiquidityContract methods = %d, want 15", len(full.methods))
	}
	for _, tc := range cases {
		h := crypto.SHA3256([]byte(tc.sig))
		var got [4]byte
		copy(got[:], h[:4])
		if got != tc.sel {
			t.Fatalf("selector(%s) = %x, want %x", tc.sig, got, tc.sel)
		}
		if _, ok := full.GetMethod(tc.sel); !ok {
			t.Fatalf("selector %x (%s) missing", tc.sel, tc.sig)
		}
	}

	// Origin variant: only Donate + LegacyUpdateMethod (2 methods).
	origin := NewContract(nil, false, false)
	if len(origin.methods) != 2 {
		t.Fatalf("origin LiquidityContract methods = %d, want 2", len(origin.methods))
	}
	if _, ok := origin.methods[SelectorUpdate].(*LegacyUpdateMethod); !ok {
		t.Fatalf("origin Update must be *LegacyUpdateMethod")
	}

	// +Accelerator variant: 4 methods (+Fund, +BurnZnn, still LegacyUpdateMethod).
	accel := NewContract(nil, true, false)
	if len(accel.methods) != 4 {
		t.Fatalf("accel LiquidityContract methods = %d, want 4", len(accel.methods))
	}
	if _, ok := accel.methods[SelectorUpdate].(*LegacyUpdateMethod); !ok {
		t.Fatalf("accel Update must be *LegacyUpdateMethod")
	}

	// +BridgeAndLiquidity variant: 15 methods + post-spork *UpdateMethod.
	if _, ok := full.methods[SelectorUpdate].(*UpdateMethod); !ok {
		t.Fatalf("post-spork Update must be *UpdateMethod")
	}
}

// -----------------------------------------------------------------------------
// 2. Legacy Update() 11th-Epoch Skip & ZeroTokenStandard Outer ContractSend Quirk
// -----------------------------------------------------------------------------

func TestLiquidityLegacyUpdate11thEpochSkip(t *testing.T) {
	origin := NewContract(nil, false, false)
	const t0 uint64 = 1_700_000_000
	// Advance 12 full epochs past genesis + grace period!
	ctx := newLiqVmCtx(300, t0+12*abi_common.SecsInDay+uint64(abi_common.EpochUpdateGracePeriodSec), nil)

	blocks, err := execLiq(t, origin, ctx, SelectorUpdate, &nom.AccountBlock{
		Address: liqAddr(1),
		Data:    abi_common.PackUpdate(),
	})
	if err != nil {
		t.Fatalf("LegacyUpdate: %v", err)
	}
	// Epochs 0..9 emit 20 blocks (ZNN + QSR per epoch).
	// Epoch 10 (the 11th due epoch!) increments [0x83] to 10 BEFORE breaking on len(result) >= 20!
	if len(blocks) != 20 {
		t.Fatalf("LegacyUpdate emitted %d blocks, want 20", len(blocks))
	}
	for i, blk := range blocks {
		if blk.ToAddress != types.TokenContract {
			t.Fatalf("block[%d].ToAddress = %s, want TokenContract", i, blk.ToAddress)
		}
		if blk.TokenStandard != types.ZeroTokenStandard {
			t.Fatalf("block[%d].TokenStandard = %s, want ZeroTokenStandard (legacy quirk)", i, blk.TokenStandard)
		}
	}
	le, err := abi_common.GetLastEpochUpdate(ctx)
	if err != nil {
		t.Fatalf("GetLastEpochUpdate: %v", err)
	}
	if le.LastEpoch != 10 {
		t.Fatalf("LegacyUpdate LastEpoch = %d, want 10 (11th epoch permanently skipped!)", le.LastEpoch)
	}
}

// -----------------------------------------------------------------------------
// 3. Fund & BurnZnn (*SporkAddress Check BEFORE Unpack, No-Op Pre-Accel, Zero Rollback)
// -----------------------------------------------------------------------------

func TestLiquidityFundAndBurnZnn(t *testing.T) {
	full := NewFullContract(nil)
	ctx := newLiqVmCtx(500, 1_700_050_000, nil)
	sporkAddr := types.DefaultSporkAddress

	// Non-SporkAddress with GARBAGE payload MUST return ErrPermissionDenied BEFORE unpack!
	badFund := append([]byte(nil), SelectorFund[:]...)
	badFund = append(badFund, 0xff, 0xee)
	if _, err := execLiq(t, full, ctx, SelectorFund, &nom.AccountBlock{Address: liqAddr(9), Data: badFund}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("Fund(non-spork, garbage) err = %v, want ErrPermissionDenied", err)
	}
	badBurn := append([]byte(nil), SelectorBurnZnn[:]...)
	badBurn = append(badBurn, 0xff)
	if _, err := execLiq(t, full, ctx, SelectorBurnZnn, &nom.AccountBlock{Address: liqAddr(9), Data: badBurn}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("BurnZnn(non-spork, garbage) err = %v, want ErrPermissionDenied", err)
	}

	// Pre-AcceleratorSpork: Fund and BurnZnn are silent no-ops returning []!
	fundZero, _ := ABI().PackMethod("Fund", common.ZeroUint256(), common.ZeroUint256())
	if blks, err := execLiq(t, full, ctx, SelectorFund, &nom.AccountBlock{Address: sporkAddr, Data: fundZero}); err != nil || len(blks) != 0 {
		t.Fatalf("Fund(pre-accel) = (%d, %v), want (0, nil)", len(blks), err)
	}
	burnZero, _ := ABI().PackMethod("BurnZnn", common.ZeroUint256())
	if blks, err := execLiq(t, full, ctx, SelectorBurnZnn, &nom.AccountBlock{Address: sporkAddr, Data: burnZero}); err != nil || len(blks) != 0 {
		t.Fatalf("BurnZnn(pre-accel) = (%d, %v), want (0, nil)", len(blks), err)
	}

	// Post-AcceleratorSpork: Fund emits BOTH Donate blocks unconditionally (even
	// when either or both components are 0 -> zero-amount Donate fails VM Step 5
	// with ErrInvalidTokenOrAmount and rolls back; P5-08)!
	ctx.sporks[types.AcceleratorSpork] = true
	zeroFundBlks, err := execLiq(t, full, ctx, SelectorFund, &nom.AccountBlock{Address: sporkAddr, Data: fundZero})
	if err != nil || len(zeroFundBlks) != 2 || !zeroFundBlks[0].Amount.IsZero() || !zeroFundBlks[1].Amount.IsZero() {
		t.Fatalf("Fund(0,0 post-accel) = (%+v, %v), want 2 zero-amount Donate descendants", zeroFundBlks, err)
	}
	// BurnZnn(0) post-AcceleratorSpork emits a 0-amount Token.Burn ContractSend
	// (matching go-zenon liquidity.go:274-294; VM Step 5 rolls back on Token.Burn.ValidateSendBlock).
	zeroBlks, err := execLiq(t, full, ctx, SelectorBurnZnn, &nom.AccountBlock{Address: sporkAddr, Data: burnZero})
	if err != nil || len(zeroBlks) != 1 || !zeroBlks[0].Amount.IsZero() {
		t.Fatalf("BurnZnn(0 post-accel) = (%+v, %v), want 1 zero-amount burn descendant", zeroBlks, err)
	}

	// Funded balance emits Donate to AcceleratorContract & Burn to TokenContract!
	_ = ctx.AddBalance(types.ZnnTokenStandard, common.FromUint64(5000))
	_ = ctx.AddBalance(types.QsrTokenStandard, common.FromUint64(3000))
	fundData, _ := ABI().PackMethod("Fund", common.FromUint64(1000), common.FromUint64(2000))
	fBlks, err := execLiq(t, full, ctx, SelectorFund, &nom.AccountBlock{Address: sporkAddr, Data: fundData})
	if err != nil || len(fBlks) != 2 ||
		fBlks[0].ToAddress != types.AcceleratorContract || fBlks[0].Amount != common.FromUint64(1000) ||
		!bytes.Equal(fBlks[0].Data, abi_common.PackDonate()) ||
		fBlks[1].ToAddress != types.AcceleratorContract || fBlks[1].Amount != common.FromUint64(2000) {
		t.Fatalf("Fund emitted unexpected blocks: %+v (err=%v)", fBlks, err)
	}
	burnData, _ := ABI().PackMethod("BurnZnn", common.FromUint64(750))
	bBlks, err := execLiq(t, full, ctx, SelectorBurnZnn, &nom.AccountBlock{Address: sporkAddr, Data: burnData})
	if err != nil || len(bBlks) != 1 || bBlks[0].ToAddress != types.TokenContract ||
		bBlks[0].Amount != common.FromUint64(750) || !bytes.Equal(bBlks[0].Data, abi_common.PackTokenBurn()) {
		t.Fatalf("BurnZnn emitted unexpected blocks: %+v (err=%v)", bBlks, err)
	}
}

// -----------------------------------------------------------------------------
// 4. SetTokenTuple (Pre-DP uint32 Wrap vs Post-DP uint64 10,000 bps, Security-First)
// -----------------------------------------------------------------------------

func TestLiquiditySetTokenTuplePreVsPostDPAndSecurityOrder(t *testing.T) {
	full := NewFullContract(nil)
	ctx := newLiqVmCtx(10_000, 1_700_100_000, nil)
	admin := types.InitialBridgeAdministrator
	lp1 := liqZTS(0x11)
	lp2 := liqZTS(0x22)

	// Security-before-admin check on SetTokenTuple, ChangeAdministrator, Emergency!
	emptyTuple, _ := ABI().PackMethod("SetTokenTuple", []string{}, []uint32{}, []uint32{}, []common.Uint256{})
	if _, err := execLiq(t, full, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: liqAddr(99), Data: emptyTuple}); !errors.Is(err, vmerr.ErrSecurityNotInitialized) {
		t.Fatalf("SetTokenTuple(no security, non-admin) err = %v, want ErrSecurityNotInitialized", err)
	}
	chgData, _ := ABI().PackMethod("ChangeAdministrator", liqAddr(88))
	if _, err := execLiq(t, full, ctx, SelectorChangeAdministrator, &nom.AccountBlock{Address: liqAddr(99), Data: chgData}); !errors.Is(err, vmerr.ErrSecurityNotInitialized) {
		t.Fatalf("ChangeAdministrator(no security, non-admin) err = %v, want ErrSecurityNotInitialized", err)
	}
	if _, err := execLiq(t, full, ctx, SelectorEmergency, &nom.AccountBlock{Address: liqAddr(99), Data: SelectorEmergency[:]}); !errors.Is(err, vmerr.ErrSecurityNotInitialized) {
		t.Fatalf("Emergency(no security, non-admin) err = %v, want ErrSecurityNotInitialized", err)
	}

	seedGuardians(t, ctx)

	// Pre-DP uint32 wrapping attack: 0xffffffff + 10_001 == 10_000 (mod 2^32)!
	wrapData, _ := ABI().PackMethod(
		"SetTokenTuple",
		[]string{lp1.String(), lp2.String()},
		[]uint32{0xffffffff, 10_001},
		[]uint32{5_000, 5_000},
		[]common.Uint256{common.FromUint64(10), common.FromUint64(10)},
	)
	// Pre-DP: accepted on start & finalize (demonstrating historical wrap quirk)!
	if _, err := execLiq(t, full, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: wrapData}); err != nil {
		t.Fatalf("pre-DP wrapped SetTokenTuple start: %v", err)
	}
	ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
	if _, err := execLiq(t, full, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: wrapData}); err != nil {
		t.Fatalf("pre-DP wrapped SetTokenTuple finalize: %v", err)
	}

	// Post-DP: rejected with ErrInvalidPercentages!
	ctx.sporks[types.DynamicPlasmaSpork] = true
	if _, err := execLiq(t, full, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: wrapData}); !errors.Is(err, vmerr.ErrInvalidPercentages) {
		t.Fatalf("post-DP wrapped SetTokenTuple err = %v, want ErrInvalidPercentages", err)
	}

	// L == 0 clears TokenTuples after SoftDelay!
	if _, err := execLiq(t, full, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: emptyTuple}); err != nil {
		t.Fatalf("SetTokenTuple(L=0) start: %v", err)
	}
	ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
	if _, err := execLiq(t, full, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: emptyTuple}); err != nil {
		t.Fatalf("SetTokenTuple(L=0) finalize: %v", err)
	}
	li, _ := GetLiquidityInfo(ctx)
	if len(li.TokenTuples) != 0 {
		t.Fatalf("L=0 did not clear TokenTuples: len=%d", len(li.TokenTuples))
	}
}

// -----------------------------------------------------------------------------
// 5. Post-Spork Update(), Linear 1x..12x Weights, Additional Reward Burn,
//    Halt Mint, UnlockLiquidityStakeEntries, Cancel & CollectReward
// -----------------------------------------------------------------------------

func TestLiquidityPostSporkStakeUpdateAndCancelLifecycle(t *testing.T) {
	const t0 uint64 = 1_700_000_000
	full := NewFullContract(nil)
	ctx := newLiqVmCtx(10_000, t0, nil)
	ctx.sporks[types.DynamicPlasmaSpork] = true
	admin := types.InitialBridgeAdministrator
	seedGuardians(t, ctx)

	lp1 := liqZTS(0x31)
	lp2 := liqZTS(0x32)

	// Configure tuples: lp1 gets 60% ZNN / 40% QSR, lp2 gets 40% ZNN / 60% QSR.
	tupleData, _ := ABI().PackMethod(
		"SetTokenTuple",
		[]string{lp1.String(), lp2.String()},
		[]uint32{6_000, 4_000},
		[]uint32{4_000, 6_000},
		[]common.Uint256{common.FromUint64(100), common.FromUint64(100)},
	)
	_, _ = execLiq(t, full, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: tupleData})
	ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
	if _, err := execLiq(t, full, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: tupleData}); err != nil {
		t.Fatalf("SetTokenTuple: %v", err)
	}

	// SetAdditionalReward(1000 ZNN, 2000 QSR) via SoftDelay TimeChallenge
	addRewData, _ := ABI().PackMethod("SetAdditionalReward", common.FromUint64(1_000), common.FromUint64(2_000))
	_, _ = execLiq(t, full, ctx, SelectorSetAdditionalReward, &nom.AccountBlock{Address: admin, Data: addRewData})
	ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
	if _, err := execLiq(t, full, ctx, SelectorSetAdditionalReward, &nom.AccountBlock{Address: admin, Data: addRewData}); err != nil {
		t.Fatalf("SetAdditionalReward: %v", err)
	}
	// Fund contract so it covers BOTH additional rewards!
	_ = ctx.AddBalance(types.ZnnTokenStandard, common.FromUint64(1_000))
	_ = ctx.AddBalance(types.QsrTokenStandard, common.FromUint64(2_000))

	// Stake Alice: 100 lp1 for 1 month (weight = 100 * 1 = 100)
	// Stake Bob:   100 lp1 for 3 months (weight = 100 * 3 = 300)
	// Notice lp2 has ZERO stakers -> its 40% ZNN / 60% QSR must be minted as remainder!
	alice := liqAddr(101)
	bob := liqAddr(102)
	const monthSec = int64(2_592_000)
	stk1Data, _ := ABI().PackMethod("LiquidityStake", monthSec)
	stk3Data, _ := ABI().PackMethod("LiquidityStake", 3*monthSec)
	if _, err := execLiq(t, full, ctx, SelectorLiquidityStake, &nom.AccountBlock{
		Hash: liqHash(1), Address: alice, TokenStandard: lp1, Amount: common.FromUint64(100), Data: stk1Data,
	}); err != nil {
		t.Fatalf("Alice LiquidityStake: %v", err)
	}
	if _, err := execLiq(t, full, ctx, SelectorLiquidityStake, &nom.AccountBlock{
		Hash: liqHash(2), Address: bob, TokenStandard: lp1, Amount: common.FromUint64(100), Data: stk3Data,
	}); err != nil {
		t.Fatalf("Bob LiquidityStake: %v", err)
	}
	eBob, _ := GetLiquidityStakeEntry(ctx, bob, liqHash(2))
	if eBob.WeightedAmount != common.FromUint64(300) {
		t.Fatalf("Bob WeightedAmount = %s, want 300 (3x linear)", eBob.WeightedAmount)
	}

	// Advance 3 epochs past genesis -> post-spork Update() settles ONLY 1 epoch (epoch 0)!
	ctx.frontier.Height += 300
	ctx.frontier.TimestampUnix = t0 + 3*abi_common.SecsInDay + uint64(abi_common.EpochUpdateGracePeriodSec)
	emitted, err := execLiq(t, full, ctx, SelectorUpdate, &nom.AccountBlock{Address: alice, Data: abi_common.PackUpdate()})
	if err != nil {
		t.Fatalf("post-spork Update: %v", err)
	}
	le, _ := abi_common.GetLastEpochUpdate(ctx)
	if le.LastEpoch != 0 {
		t.Fatalf("post-spork Update settled LastEpoch = %d, want 0 (at most 1 epoch!)", le.LastEpoch)
	}

	// Expected totals: epoch 0 base (1872 ZNN, 5000 QSR) + additional (1000, 2000)
	baseZnn, baseQsr := ctx.params.LiquidityRewardForEpoch(0)
	totZnn, _ := baseZnn.Add(common.FromUint64(1_000))
	totQsr, _ := baseQsr.Add(common.FromUint64(2_000))
	lp1Znn, _ := totZnn.MulDiv(common.FromUint64(6_000), common.FromUint64(10_000))
	lp1Qsr, _ := totQsr.MulDiv(common.FromUint64(4_000), common.FromUint64(10_000))
	wantAliceZ, _, _ := lp1Znn.DivMod(common.FromUint64(4))
	wantAliceQ, _, _ := lp1Qsr.DivMod(common.FromUint64(4))
	wantBobZ, _ := lp1Znn.MulDiv(common.FromUint64(3), common.FromUint64(4))
	wantBobQ, _ := lp1Qsr.MulDiv(common.FromUint64(3), common.FromUint64(4))

	depA, _ := abi_common.GetRewardDeposit(ctx, alice)
	depB, _ := abi_common.GetRewardDeposit(ctx, bob)
	if depA.Znn != wantAliceZ || depA.Qsr != wantAliceQ {
		t.Fatalf("Alice rewards = (%s, %s), want (%s, %s)", depA.Znn, depA.Qsr, wantAliceZ, wantAliceQ)
	}
	if depB.Znn != wantBobZ || depB.Qsr != wantBobQ {
		t.Fatalf("Bob rewards = (%s, %s), want (%s, %s)", depB.Znn, depB.Qsr, wantBobZ, wantBobQ)
	}

	// Emitted blocks: 2 additional-reward burns + 2 remainder mints to LiquidityContract!
	if len(emitted) != 4 {
		t.Fatalf("emitted %d blocks, want 4 (2 burns + 2 remainder mints)", len(emitted))
	}
	if !bytes.Equal(emitted[0].Data, abi_common.PackTokenBurn()) || emitted[0].Amount != common.FromUint64(1_000) {
		t.Fatalf("emitted[0] not ZNN additional burn: %+v", emitted[0])
	}
	if !bytes.Equal(emitted[1].Data, abi_common.PackTokenBurn()) || emitted[1].Amount != common.FromUint64(2_000) {
		t.Fatalf("emitted[1] not QSR additional burn: %+v", emitted[1])
	}
	var mintZ token.MintParam
	if err := token.ABI().UnpackMethod(&mintZ, "Mint", emitted[2].Data); err != nil {
		t.Fatalf("unpack remainder ZNN mint: %v", err)
	}
	distZ, _ := wantAliceZ.Add(wantBobZ)
	wantRemZ, _ := totZnn.Sub(distZ)
	if mintZ.Amount != wantRemZ || mintZ.ReceiveAddress != types.LiquidityContract {
		t.Fatalf("remainder ZNN mint = %+v, want amt=%s", mintZ, wantRemZ)
	}

	// UnlockLiquidityStakeEntries unlocks lp1 early so Alice can cancel immediately!
	cancelData, _ := ABI().PackMethod("CancelLiquidityStake", liqHash(1))
	if _, err := execLiq(t, full, ctx, SelectorCancelLiquidityStake, &nom.AccountBlock{Address: alice, Data: cancelData}); !errors.Is(err, vmerr.ErrRevokeNotDue) {
		t.Fatalf("Cancel before unlock err = %v, want ErrRevokeNotDue", err)
	}
	if _, err := execLiq(t, full, ctx, SelectorUnlockLiquidityStakeEntries, &nom.AccountBlock{
		Address:       admin,
		TokenStandard: lp1,
		Data:          SelectorUnlockLiquidityStakeEntries[:],
	}); err != nil {
		t.Fatalf("UnlockLiquidityStakeEntries: %v", err)
	}
	cBlks, err := execLiq(t, full, ctx, SelectorCancelLiquidityStake, &nom.AccountBlock{Address: alice, Data: cancelData})
	if err != nil || len(cBlks) != 1 || cBlks[0].ToAddress != alice || cBlks[0].TokenStandard != lp1 || cBlks[0].Amount != common.FromUint64(100) {
		t.Fatalf("CancelLiquidityStake after unlock = (%+v, %v)", cBlks, err)
	}
	// Second cancel post-DP -> ErrStakeAlreadyRevoked
	if _, err := execLiq(t, full, ctx, SelectorCancelLiquidityStake, &nom.AccountBlock{Address: alice, Data: cancelData}); !errors.Is(err, vmerr.ErrStakeAlreadyRevoked) {
		t.Fatalf("second cancel post-DP err = %v, want ErrStakeAlreadyRevoked", err)
	}

	// SetIsHalted(true): next epoch Update() mints 100% directly to LiquidityContract!
	haltData, _ := ABI().PackMethod("SetIsHalted", true)
	if _, err := execLiq(t, full, ctx, SelectorSetIsHalted, &nom.AccountBlock{Address: admin, Data: haltData}); err != nil {
		t.Fatalf("SetIsHalted: %v", err)
	}
	ctx.frontier.Height += 300
	hBlks, err := execLiq(t, full, ctx, SelectorUpdate, &nom.AccountBlock{Address: alice, Data: abi_common.PackUpdate()})
	if err != nil || len(hBlks) != 2 {
		t.Fatalf("halted Update = (%d blocks, %v), want (2, nil)", len(hBlks), err)
	}
	var haltedZ token.MintParam
	_ = token.ABI().UnpackMethod(&haltedZ, "Mint", hBlks[0].Data)
	e1Z, _ := ctx.params.LiquidityRewardForEpoch(1)
	if haltedZ.Amount != e1Z || haltedZ.ReceiveAddress != types.LiquidityContract {
		t.Fatalf("halted ZNN mint = %+v, want %s to LiquidityContract", haltedZ, e1Z)
	}
}

// -----------------------------------------------------------------------------
// 6. ErrInvalidRewards on Pre-DP Wrapped Tuples, Post-DP Pruning of Removed &
//    Zero-Weight Tuples, Donate, CollectReward, and Guardian Emergency Recovery
// -----------------------------------------------------------------------------

func TestLiquidityErrInvalidRewardsPruningAndGovernance(t *testing.T) {
	const t0 uint64 = 1_700_000_000
	full := NewFullContract(nil)
	ctx := newLiqVmCtx(10_000, t0, nil)
	admin := types.InitialBridgeAdministrator
	gs := seedGuardians(t, ctx)

	// 1. Donate accepts any non-zero ZTS with Amount > 0 (P5-12) and rejects Amount == 0 or ZeroTokenStandard.
	if _, err := execLiq(t, full, ctx, SelectorDonate, &nom.AccountBlock{
		Address: liqAddr(50), TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(500), Data: abi_common.PackDonate(),
	}); err != nil {
		t.Fatalf("Donate(ZNN): %v", err)
	}
	if _, err := execLiq(t, full, ctx, SelectorDonate, &nom.AccountBlock{
		Address: liqAddr(50), TokenStandard: liqZTS(0x44), Amount: common.FromUint64(500), Data: abi_common.PackDonate(),
	}); err != nil {
		t.Fatalf("Donate(custom non-zero ZTS) err = %v, want nil (P5-12)", err)
	}
	if _, err := execLiq(t, full, ctx, SelectorDonate, &nom.AccountBlock{
		Address: liqAddr(50), TokenStandard: types.ZeroTokenStandard, Amount: common.ZeroUint256(), Data: abi_common.PackDonate(),
	}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("Donate(Amount==0) err = %v, want ErrInvalidTokenOrAmount", err)
	}

	// 2. Pre-DP wrapped percentages summing > 100% cause Update() to fail with ErrInvalidRewards!
	lp1 := liqZTS(0x51)
	lp2 := liqZTS(0x52)
	_ = SaveLiquidityInfo(ctx, &LiquidityInfo{
		Administrator: admin,
		TokenTuples: []TokenTuple{
			{TokenStandard: lp1.String(), ZnnPercentage: 8_000, QsrPercentage: 5_000, MinAmount: common.FromUint64(1)},
			{TokenStandard: lp2.String(), ZnnPercentage: 8_000, QsrPercentage: 5_000, MinAmount: common.FromUint64(1)},
		},
	})
	_ = SaveLiquidityStakeEntry(ctx, &LiquidityStakeEntry{
		StakeAddress: liqAddr(1), Id: liqHash(10), Amount: common.FromUint64(100), TokenStandard: lp1,
		WeightedAmount: common.FromUint64(100), StartTime: int64(t0), ExpirationTime: int64(t0 + 2_592_000),
	})
	_ = SaveLiquidityStakeEntry(ctx, &LiquidityStakeEntry{
		StakeAddress: liqAddr(2), Id: liqHash(11), Amount: common.FromUint64(100), TokenStandard: lp2,
		WeightedAmount: common.FromUint64(100), StartTime: int64(t0), ExpirationTime: int64(t0 + 2_592_000),
	})
	ctx.frontier.Height += 300
	ctx.frontier.TimestampUnix = t0 + abi_common.SecsInDay + uint64(abi_common.EpochUpdateGracePeriodSec)
	if _, err := execLiq(t, full, ctx, SelectorUpdate, &nom.AccountBlock{Address: admin, Data: abi_common.PackUpdate()}); !errors.Is(err, vmerr.ErrInvalidRewards) {
		t.Fatalf("Update(exceeding 100%%) err = %v, want ErrInvalidRewards", err)
	}

	// 3. Post-DP prunes expired revoked entries on BOTH zero-weight tuples AND removed tuples!
	ctxDP := newLiqVmCtx(10_000, t0+abi_common.SecsInDay+uint64(abi_common.EpochUpdateGracePeriodSec), nil)
	ctxDP.sporks[types.DynamicPlasmaSpork] = true
	removedLP := liqZTS(0x53)
	_ = SaveLiquidityInfo(ctxDP, &LiquidityInfo{
		Administrator: admin,
		TokenTuples: []TokenTuple{
			{TokenStandard: lp1.String(), ZnnPercentage: 10_000, QsrPercentage: 10_000, MinAmount: common.FromUint64(1)},
		},
	})
	// Zero-weight revoked entry on active tuple lp1 (RevokeTime == t0 -> dur 0, RevokeTime < epochEnd)
	_ = SaveLiquidityStakeEntry(ctxDP, &LiquidityStakeEntry{
		StakeAddress: liqAddr(1), Id: liqHash(20), Amount: common.ZeroUint256(), TokenStandard: lp1,
		WeightedAmount: common.ZeroUint256(), StartTime: int64(t0), RevokeTime: int64(t0 + 10), ExpirationTime: int64(t0),
	})
	// Expired revoked entry on REMOVED tuple removedLP
	_ = SaveLiquidityStakeEntry(ctxDP, &LiquidityStakeEntry{
		StakeAddress: liqAddr(2), Id: liqHash(21), Amount: common.ZeroUint256(), TokenStandard: removedLP,
		WeightedAmount: common.FromUint64(100), StartTime: int64(t0), RevokeTime: int64(t0 + 10), ExpirationTime: int64(t0),
	})
	if _, err := execLiq(t, full, ctxDP, SelectorUpdate, &nom.AccountBlock{Address: admin, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("Update(post-DP prune): %v", err)
	}
	if _, err := GetLiquidityStakeEntry(ctxDP, liqAddr(1), liqHash(20)); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("zero-weight revoked entry not pruned post-DP: err=%v", err)
	}
	if _, err := GetLiquidityStakeEntry(ctxDP, liqAddr(2), liqHash(21)); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("removed-tuple revoked entry not pruned post-DP: err=%v", err)
	}

	// 4. Emergency + strict majority ProposeAdministrator + CollectReward
	ctxGov := newLiqVmCtx(10_000, t0, nil)
	ctxGov.sporks[types.DynamicPlasmaSpork] = true
	_ = seedGuardians(t, ctxGov)
	if _, err := execLiq(t, full, ctxGov, SelectorEmergency, &nom.AccountBlock{Address: admin, Data: SelectorEmergency[:]}); err != nil {
		t.Fatalf("Liquidity.Emergency: %v", err)
	}
	liEm, _ := GetLiquidityInfo(ctxGov)
	if liEm.Administrator != types.ZeroAddress || !liEm.IsHalted {
		t.Fatalf("post-Emergency LiquidityInfo wrong: %+v", liEm)
	}
	newAdmin := liqAddr(900)
	propData, _ := ABI().PackMethod("ProposeAdministrator", newAdmin)
	for i := 0; i < 3; i++ {
		if _, err := execLiq(t, full, ctxGov, SelectorProposeAdministrator, &nom.AccountBlock{Address: gs[i], Data: propData}); err != nil {
			t.Fatalf("ProposeAdministrator vote %d: %v", i, err)
		}
	}
	liAfter, _ := GetLiquidityInfo(ctxGov)
	if liAfter.Administrator != newAdmin {
		t.Fatalf("3/5 guardian votes did not elect newAdmin: got %s", liAfter.Administrator)
	}

	// CollectReward delegates cleanly to abi_common.CollectRewardMethod
	_ = abi_common.AddReward(ctxGov, 0, liqAddr(77), common.FromUint64(50), common.FromUint64(25))
	colBlks, err := execLiq(t, full, ctxGov, SelectorCollectReward, &nom.AccountBlock{
		Address: liqAddr(77), Data: abi_common.PackCollectReward(),
	})
	if err != nil || len(colBlks) != 2 {
		t.Fatalf("CollectReward = (%d blocks, %v), want (2, nil)", len(colBlks), err)
	}
}

func TestLiquidityCustomCtxParamsOverrides(t *testing.T) {
	// Contract constructed with default Alphanet params, while ctx.Params()
	// overrides MinGuardians=3, MaxGuardiansPostDP=4, BasisPointsDenominator=1_000!
	full := NewFullContract(nil)
	custom, err := common.AlphanetParams().With(func(cfg *common.ProtocolParamsConfig) {
		cfg.MinGuardians = 3
		cfg.MaxGuardiansPostDP = 4
		cfg.BasisPointsDenominator = 1_000
	})
	if err != nil {
		t.Fatalf("custom params: %v", err)
	}
	ctx := newLiqVmCtx(10_000, 1_700_100_000, custom)
	ctx.sporks[types.DynamicPlasmaSpork] = true
	admin := types.InitialBridgeAdministrator

	threeGs := []types.Address{liqAddr(1), liqAddr(2), liqAddr(3)}
	nom3, _ := ABI().PackMethod("NominateGuardians", threeGs)
	if _, err := execLiq(t, full, ctx, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nom3}); err != nil {
		t.Fatalf("Liquidity.NominateGuardians(3, custom Min=3) start: %v", err)
	}
	ctx.frontier.Height += abi_common.DefaultAdministratorDelay + 1
	if _, err := execLiq(t, full, ctx, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nom3}); err != nil {
		t.Fatalf("Liquidity.NominateGuardians(3, custom Min=3) finalize: %v", err)
	}

	fiveGs := []types.Address{liqAddr(1), liqAddr(2), liqAddr(3), liqAddr(4), liqAddr(5)}
	nom5, _ := ABI().PackMethod("NominateGuardians", fiveGs)
	if _, err := execLiq(t, full, ctx, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nom5}); !errors.Is(err, vmerr.ErrInvalidGuardians) {
		t.Fatalf("Liquidity.NominateGuardians(5, custom Max=4) err = %v, want ErrInvalidGuardians", err)
	}

	// SetTokenTuple honors custom BasisPointsDenominator=1_000 (accepting sum==1_000, rejecting sum==10_000)!
	lp1 := liqZTS(0x61)
	okCustom, _ := ABI().PackMethod("SetTokenTuple", []string{lp1.String()}, []uint32{1_000}, []uint32{1_000}, []common.Uint256{common.FromUint64(1)})
	if _, err := execLiq(t, full, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: okCustom}); err != nil {
		t.Fatalf("SetTokenTuple(1000, custom denom=1000) start: %v", err)
	}
	ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
	if _, err := execLiq(t, full, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: okCustom}); err != nil {
		t.Fatalf("SetTokenTuple(1000, custom denom=1000) finalize: %v", err)
	}

	badDefault, _ := ABI().PackMethod("SetTokenTuple", []string{lp1.String()}, []uint32{10_000}, []uint32{10_000}, []common.Uint256{common.FromUint64(1)})
	if _, err := execLiq(t, full, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: badDefault}); !errors.Is(err, vmerr.ErrInvalidPercentages) {
		t.Fatalf("SetTokenTuple(10000, custom denom=1000) err = %v, want ErrInvalidPercentages", err)
	}

	// Fallback to m.params when ctx.Params() == nil!
	fullCustom := NewFullContract(custom)
	ctxNil := newLiqVmCtx(10_000, 1_700_100_000, custom)
	ctxNil.params = nil
	ctxNil.sporks[types.DynamicPlasmaSpork] = true
	if _, err := execLiq(t, fullCustom, ctxNil, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: badDefault}); !errors.Is(err, vmerr.ErrInvalidPercentages) {
		t.Fatalf("SetTokenTuple(ctx.Params()==nil, m.params denom=1000) err = %v, want ErrInvalidPercentages", err)
	}
}

type liqIterSpyCtx struct {
	*liqVmCtx
	lastPrefix  []byte
	visitedKeys [][]byte
}

type liqSpyIter struct {
	storage.KVIterator
	spy *liqIterSpyCtx
}

func (it *liqSpyIter) First() bool {
	ok := it.KVIterator.First()
	if ok {
		it.spy.visitedKeys = append(it.spy.visitedKeys, append([]byte(nil), it.Key()...))
	}
	return ok
}

func (it *liqSpyIter) Next() bool {
	ok := it.KVIterator.Next()
	if ok {
		it.spy.visitedKeys = append(it.spy.visitedKeys, append([]byte(nil), it.Key()...))
	}
	return ok
}

func (c *liqIterSpyCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	c.lastPrefix = append([]byte(nil), prefix...)
	c.visitedKeys = nil
	it, err := c.liqVmCtx.NewStorageIter(prefix)
	if err != nil {
		return nil, err
	}
	return &liqSpyIter{KVIterator: it, spy: c}, nil
}

func TestListLiquidityStakeEntriesByAddressBoundedPrefix(t *testing.T) {
	t.Parallel()
	ctx := newLiqVmCtx(10, 1_700_000_000, nil)

	var addrBefore, targetAddr, addrAfter, unseenAddr types.Address
	addrBefore[19] = 0x29
	targetAddr[19] = 0x2a
	addrAfter[19] = 0x2b
	unseenAddr[19] = 0x88

	zts := liqZTS(0x71)
	idB := liqHash(2)
	idA := liqHash(1)
	if err := SaveLiquidityStakeEntry(ctx, &LiquidityStakeEntry{
		StakeAddress: targetAddr, Id: idB, Amount: common.FromUint64(500), TokenStandard: zts, WeightedAmount: common.FromUint64(750), StartTime: 10, ExpirationTime: 20,
	}); err != nil {
		t.Fatalf("SaveLiquidityStakeEntry B: %v", err)
	}
	if err := SaveLiquidityStakeEntry(ctx, &LiquidityStakeEntry{
		StakeAddress: targetAddr, Id: idA, Amount: common.FromUint64(300), TokenStandard: zts, WeightedAmount: common.FromUint64(300), StartTime: 10, ExpirationTime: 20,
	}); err != nil {
		t.Fatalf("SaveLiquidityStakeEntry A: %v", err)
	}

	// Seed corrupt non-ABI values on immediately adjacent addresses addrBefore and addrAfter:
	// global ListLiquidityStakeEntries MUST fail decoding them, while ListLiquidityStakeEntriesByAddress(targetAddr) MUST NOT touch them!
	kBefore := LiquidityStakeEntryKey(addrBefore, liqHash(99))
	kAfter := LiquidityStakeEntryKey(addrAfter, liqHash(0))
	if err := ctx.SetStorage(kBefore[:], []byte("corrupt-before")); err != nil {
		t.Fatalf("SetStorage before: %v", err)
	}
	if err := ctx.SetStorage(kAfter[:], []byte("corrupt-after")); err != nil {
		t.Fatalf("SetStorage after: %v", err)
	}
	if _, err := ListLiquidityStakeEntries(ctx); err == nil {
		t.Fatalf("expected global ListLiquidityStakeEntries to fail on corrupt neighbor entries")
	}

	spy := &liqIterSpyCtx{liqVmCtx: ctx}
	got, err := ListLiquidityStakeEntriesByAddress(spy, targetAddr)
	if err != nil {
		t.Fatalf("ListLiquidityStakeEntriesByAddress(targetAddr) unexpectedly touched neighbor entry: %v", err)
	}
	wantPrefix := append([]byte{PrefixLiquidityStakeEntry}, targetAddr[:]...)
	if !bytes.Equal(spy.lastPrefix, wantPrefix) {
		t.Fatalf("iterator prefix = %x, want %x", spy.lastPrefix, wantPrefix)
	}
	if len(spy.visitedKeys) != 2 || len(got) != 2 {
		t.Fatalf("visited=%d got=%d, want 2 exact matches", len(spy.visitedKeys), len(got))
	}
	if got[0].StakeAddress != targetAddr || got[0].Id != idA || got[0].Amount != common.FromUint64(300) ||
		got[1].StakeAddress != targetAddr || got[1].Id != idB || got[1].Amount != common.FromUint64(500) {
		t.Fatalf("unexpected entries: %+v, %+v", got[0], got[1])
	}

	empty, err := ListLiquidityStakeEntriesByAddress(spy, unseenAddr)
	if err != nil || len(empty) != 0 || len(spy.visitedKeys) != 0 {
		t.Fatalf("unseenAddr: empty=%d visited=%d err=%v, want 0/0/nil", len(empty), len(spy.visitedKeys), err)
	}
}

// TestP5_08_P5_09_FundAndBurnZnnParity verifies P5-08 & P5-09:
//   - Liquidity.Fund unconditionally emits BOTH ZNN and QSR Donate descendants
//     even when one component is 0 (leaving zero-amount rejection to VM Step 5).
//   - Liquidity.Fund and Liquidity.BurnZnn accept non-zero block.Amount on both
//     ValidateSendBlock and ReceiveBlock.
func TestP5_08_P5_09_FundAndBurnZnnParity(t *testing.T) {
	t.Parallel()
	c := NewFullContract(nil)
	ctx := newLiqVmCtx(100, 1_700_000_000, nil)
	ctx.sporks[types.AcceleratorSpork] = true
	sporkAddr := types.DefaultSporkAddress

	_ = ctx.AddBalance(types.ZnnTokenStandard, common.FromUint64(1_000))
	_ = ctx.AddBalance(types.QsrTokenStandard, common.FromUint64(1_000))

	// P5-08: Fund(100, 0) and Fund(0, 100) BOTH emit 2 Donate descendants (one with Amount == 0).
	for _, tc := range []struct {
		name     string
		znn, qsr uint64
	}{
		{"znn_only", 100, 0},
		{"qsr_only", 0, 100},
	} {
		data, _ := ABI().PackMethod("Fund", common.FromUint64(tc.znn), common.FromUint64(tc.qsr))
		blk := &nom.AccountBlock{
			Address: sporkAddr, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(7), Data: data,
		}
		// P5-09: Fund ValidateSendBlock accepts Amount > 0!
		fundM, _ := c.GetMethod(SelectorFund)
		if err := fundM.ValidateSendBlock(blk); err != nil {
			t.Fatalf("P5-09 Fund(%s) ValidateSendBlock(Amount>0): %v", tc.name, err)
		}
		descs, err := execLiq(t, c, ctx, SelectorFund, blk)
		if err != nil {
			t.Fatalf("P5-08 Fund(%s) ReceiveBlock: %v", tc.name, err)
		}
		if len(descs) != 2 {
			t.Fatalf("P5-08 Fund(%s) emitted %d descendants, want 2", tc.name, len(descs))
		}
		if descs[0].ToAddress != types.AcceleratorContract || descs[0].TokenStandard != types.ZnnTokenStandard || descs[0].Amount != common.FromUint64(tc.znn) {
			t.Fatalf("P5-08 Fund(%s) desc[0] = (%s, %s, %s)", tc.name, descs[0].ToAddress, descs[0].TokenStandard, descs[0].Amount)
		}
		if descs[1].ToAddress != types.AcceleratorContract || descs[1].TokenStandard != types.QsrTokenStandard || descs[1].Amount != common.FromUint64(tc.qsr) {
			t.Fatalf("P5-08 Fund(%s) desc[1] = (%s, %s, %s)", tc.name, descs[1].ToAddress, descs[1].TokenStandard, descs[1].Amount)
		}
	}

	// P5-09: BurnZnn ValidateSendBlock and ReceiveBlock accept Amount > 0!
	burnData, _ := ABI().PackMethod("BurnZnn", common.FromUint64(50))
	burnBlk := &nom.AccountBlock{
		Address: sporkAddr, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(9), Data: burnData,
	}
	burnM, _ := c.GetMethod(SelectorBurnZnn)
	if err := burnM.ValidateSendBlock(burnBlk); err != nil {
		t.Fatalf("P5-09 BurnZnn ValidateSendBlock(Amount>0): %v", err)
	}
	descs, err := execLiq(t, c, ctx, SelectorBurnZnn, burnBlk)
	if err != nil {
		t.Fatalf("P5-09 BurnZnn ReceiveBlock(Amount>0): %v", err)
	}
	if len(descs) != 1 || descs[0].ToAddress != types.TokenContract || descs[0].Amount != common.FromUint64(50) {
		t.Fatalf("BurnZnn descendants = %+v", descs)
	}
}

// TestP5_10_LiquidityStakeSendAndReceivePrecedence verifies P5-10:
//   - LiquidityStake ValidateSendBlock validates ONLY duration (accepting Amount == 0
//     and TokenStandard == ZeroTokenStandard).
//   - LiquidityStake ReceiveBlock checks token tuple membership (ErrInvalidToken)
//     BEFORE MinAmount (ErrInvalidTokenOrAmount).
func TestP5_10_LiquidityStakeSendAndReceivePrecedence(t *testing.T) {
	t.Parallel()
	c := NewFullContract(nil)
	ctx := newLiqVmCtx(100, 1_700_000_000, nil)
	seedGuardians(t, ctx)
	li, _ := GetLiquidityInfo(ctx)
	li.TokenTuples = []TokenTuple{
		{TokenStandard: liqZTS(0x55).String(), ZnnPercentage: 10_000, QsrPercentage: 10_000, MinAmount: common.FromUint64(500)},
	}
	_ = SaveLiquidityInfo(ctx, li)

	stakeM, _ := c.GetMethod(SelectorLiquidityStake)
	dur := ctx.Params().Config().StakeTimeMinSec
	validData, _ := ABI().PackMethod("LiquidityStake", dur)

	// Send with Amount == 0 and TokenStandard == ZeroTokenStandard MUST pass ValidateSendBlock!
	zeroBlk := &nom.AccountBlock{
		Address: liqAddr(9), TokenStandard: types.ZeroTokenStandard, Amount: common.ZeroUint256(), Data: validData,
	}
	if err := stakeM.ValidateSendBlock(zeroBlk); err != nil {
		t.Fatalf("P5-10 LiquidityStake ValidateSendBlock(Amount=0, ZeroZTS): %v", err)
	}
	// Send with invalid duration STILL fails ValidateSendBlock!
	badDurData, _ := ABI().PackMethod("LiquidityStake", int64(1))
	if err := stakeM.ValidateSendBlock(&nom.AccountBlock{Address: liqAddr(9), Data: badDurData}); !errors.Is(err, vmerr.ErrInvalidStakingPeriod) {
		t.Fatalf("LiquidityStake invalid duration: got %v, want ErrInvalidStakingPeriod", err)
	}

	// Receive with disallowed token AND Amount == 0 (< MinAmount) MUST return ErrInvalidToken (not ErrInvalidTokenOrAmount)!
	if _, err := execLiq(t, c, ctx, SelectorLiquidityStake, zeroBlk); !errors.Is(err, vmerr.ErrInvalidToken) {
		t.Fatalf("P5-10 ReceiveBlock(disallowed ZTS, Amount=0): got %v, want ErrInvalidToken", err)
	}
	// Receive with allowed token AND Amount < MinAmount returns ErrInvalidTokenOrAmount!
	lowAmtBlk := &nom.AccountBlock{
		Address: liqAddr(9), TokenStandard: liqZTS(0x55), Amount: common.FromUint64(10), Data: validData,
	}
	if _, err := execLiq(t, c, ctx, SelectorLiquidityStake, lowAmtBlk); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("ReceiveBlock(allowed ZTS, Amount<MinAmount): got %v, want ErrInvalidTokenOrAmount", err)
	}
}

// TestP5_11_SetTokenTupleRawParseZTSErrorAndP4_09CustomSpork verifies P5-11 and P4-09:
// - SetTokenTuple returns types.ParseZTS's raw error (not ErrForbiddenParam) on malformed ZTS.
// - SetTokenTuple returns ErrForbiddenParam on ZeroTokenStandard or duplicate ZTS.
// - SetTokenTuple honors custom ProtocolParams.DynamicPlasmaSporkID for the 10,000 bps guard.
func TestP5_11_SetTokenTupleRawParseZTSErrorAndP4_09CustomSpork(t *testing.T) {
	t.Parallel()
	customDP := types.Hash{0xcc, 0x05}
	cfg := common.AlphanetParams().WithGenesis(1_700_000_000, types.DefaultSporkAddress).Config()
	cfg.DynamicPlasmaSporkID = customDP
	cfg.ImplementedSporks[5].ID = customDP
	params, err := common.NewProtocolParams(cfg)
	if err != nil {
		t.Fatalf("NewProtocolParams: %v", err)
	}

	c := NewFullContract(params)
	ctx := newLiqVmCtx(100, 1_700_000_000, params)
	seedGuardians(t, ctx)
	li, _ := GetLiquidityInfo(ctx)
	admin := li.Administrator

	// 1. Malformed ZTS string -> raw ParseZTS error (NOT ErrForbiddenParam!).
	badZtsData, _ := ABI().PackMethod("SetTokenTuple", []string{"not-a-valid-zts"}, []uint32{10_000}, []uint32{10_000}, []common.Uint256{common.FromUint64(1)})
	_, err = execLiq(t, c, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: badZtsData})
	if err == nil || errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("P5-11 malformed ZTS: got %v, want raw types.ParseZTS error (not ErrForbiddenParam)", err)
	}

	// 2. ZeroTokenStandard -> ErrForbiddenParam.
	zeroZtsData, _ := ABI().PackMethod("SetTokenTuple", []string{types.ZeroTokenStandard.String()}, []uint32{10_000}, []uint32{10_000}, []common.Uint256{common.FromUint64(1)})
	if _, err := execLiq(t, c, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: zeroZtsData}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("ZeroTokenStandard: got %v, want ErrForbiddenParam", err)
	}

	// 3. Duplicate ZTS -> ErrForbiddenParam.
	z := types.ZnnTokenStandard.String()
	dupZtsData, _ := ABI().PackMethod("SetTokenTuple", []string{z, z}, []uint32{5_000, 5_000}, []uint32{5_000, 5_000}, []common.Uint256{common.FromUint64(1), common.FromUint64(1)})
	if _, err := execLiq(t, c, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: dupZtsData}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("duplicate ZTS: got %v, want ErrForbiddenParam", err)
	}

	// 4. P4-09: custom DynamicPlasmaSporkID activates post-DP uint64 10,000 bps check (ignoring default global).
	// 10_001 + 0xFFFFFFFF wraps to 10_000 in uint32 (passes pre-DP!) but fails post-DP uint64 check (> 10_000)!
	q := types.QsrTokenStandard.String()
	wrapSumData, _ := ABI().PackMethod("SetTokenTuple", []string{z, q}, []uint32{10_001, 0xFFFFFFFF}, []uint32{10_001, 0xFFFFFFFF}, []common.Uint256{common.FromUint64(1), common.FromUint64(1)})
	ctx.sporks[types.DynamicPlasmaSpork] = true // default global ONLY -> must be ignored!
	if _, err := execLiq(t, c, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: wrapSumData}); err != nil {
		t.Fatalf("P4-09 custom params should ignore default DynamicPlasmaSpork global, got %v", err)
	}
	ctx.sporks[types.DynamicPlasmaSpork] = false
	ctx.sporks[customDP] = true // custom ID active -> must enforce strict post-DP 10,000 bps check!
	if _, err := execLiq(t, c, ctx, SelectorSetTokenTuple, &nom.AccountBlock{Address: admin, Data: wrapSumData}); !errors.Is(err, vmerr.ErrInvalidPercentages) {
		t.Fatalf("P4-09 custom DP spork active: got %v, want ErrInvalidPercentages", err)
	}
}

// TestP5_12_P5_13_DonateAnyNonZeroZTSAndUnlockZeroZTS verifies P5-12 & P5-13:
//   - Liquidity.Donate accepts any valid non-zero ZTS with Amount > 0 (rejecting
//     Amount == 0 or ZeroTokenStandard).
//   - Liquidity.UnlockLiquidityStakeEntries accepts ZeroTokenStandard with
//     Amount == 0 on send (only requiring Amount == 0).
func TestP5_12_P5_13_DonateAnyNonZeroZTSAndUnlockZeroZTS(t *testing.T) {
	t.Parallel()
	c := NewFullContract(nil)
	ctx := newLiqVmCtx(100, 1_700_000_000, nil)
	seedGuardians(t, ctx)
	li, _ := GetLiquidityInfo(ctx)
	admin := li.Administrator

	donateM, _ := c.GetMethod(SelectorDonate)
	customZTS := liqZTS(0xab)

	// P5-12: Donate accepts custom non-zero ZTS > 0 on both ValidateSendBlock and ReceiveBlock.
	customDonate := &nom.AccountBlock{
		Address: liqAddr(9), TokenStandard: customZTS, Amount: common.FromUint64(1), Data: abi_common.PackDonate(),
	}
	if err := donateM.ValidateSendBlock(customDonate); err != nil {
		t.Fatalf("P5-12 Donate ValidateSendBlock(custom ZTS): %v", err)
	}
	if _, err := donateM.ReceiveBlock(ctx, customDonate); err != nil {
		t.Fatalf("P5-12 Donate ReceiveBlock(custom ZTS): %v", err)
	}
	// Donate checks Amount == 0 only in ValidateSendBlock (matching go-zenon common.go:368;
	// ZeroTokenStandard with Amount > 0 is rejected earlier by the AccountBlock verifier).
	if err := donateM.ValidateSendBlock(&nom.AccountBlock{
		Address: liqAddr(9), TokenStandard: customZTS, Amount: common.ZeroUint256(), Data: abi_common.PackDonate(),
	}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("Donate(Amount==0): got %v, want ErrInvalidTokenOrAmount", err)
	}
	if err := donateM.ValidateSendBlock(&nom.AccountBlock{
		Address: liqAddr(9), TokenStandard: types.ZeroTokenStandard, Amount: common.FromUint64(1), Data: abi_common.PackDonate(),
	}); err != nil {
		t.Fatalf("Donate(ZeroZTS, Amount>0) direct ValidateSendBlock: got %v, want nil (matching go-zenon)", err)
	}

	// P5-13: UnlockLiquidityStakeEntries accepts ZeroTokenStandard with Amount == 0 on send & receive!
	unlockM, _ := c.GetMethod(SelectorUnlockLiquidityStakeEntries)
	unlockData := SelectorUnlockLiquidityStakeEntries[:]
	zeroZtsUnlock := &nom.AccountBlock{
		Address: admin, TokenStandard: types.ZeroTokenStandard, Amount: common.ZeroUint256(), Data: unlockData,
	}
	if err := unlockM.ValidateSendBlock(zeroZtsUnlock); err != nil {
		t.Fatalf("P5-13 UnlockLiquidityStakeEntries ValidateSendBlock(ZeroZTS, Amount=0): %v", err)
	}
	if _, err := unlockM.ReceiveBlock(ctx, zeroZtsUnlock); err != nil {
		t.Fatalf("P5-13 UnlockLiquidityStakeEntries ReceiveBlock(ZeroZTS, Amount=0): %v", err)
	}
	// Non-zero Amount still fails ErrInvalidTokenOrAmount.
	if err := unlockM.ValidateSendBlock(&nom.AccountBlock{
		Address: admin, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(1), Data: unlockData,
	}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("UnlockLiquidityStakeEntries(Amount>0): got %v, want ErrInvalidTokenOrAmount", err)
	}
}

// TestP5_19_UpdateWritesZeroRewardRecordsWhenTupleWeightNonZero verifies P5-19:
// When a configured token tuple has total weight > 0 in an epoch, Liquidity.Update
// MUST unconditionally invoke abi_common.AddReward for every stake entry in that
// tuple — writing both [0x80] and [0x84] even when both zShare and qShare floor to 0
// (whale-diluted tiny staker, post-epoch zero-weight staker, 0%-pool tuple staker,
// and preserving any prior [0x80] deposit). When a tuple's total weight is 0,
// Update MUST still skip AddReward for its entries.
func TestP5_19_UpdateWritesZeroRewardRecordsWhenTupleWeightNonZero(t *testing.T) {
	t.Parallel()
	const t0 uint64 = 1_700_000_000
	full := NewFullContract(nil)
	epochEnd := int64(t0 + abi_common.SecsInDay)
	ctx := newLiqVmCtx(10_000, t0+abi_common.SecsInDay+uint64(abi_common.EpochUpdateGracePeriodSec), nil)
	ctx.sporks[types.DynamicPlasmaSpork] = true
	admin := types.InitialBridgeAdministrator

	lpActive := liqZTS(0x91)
	lpZeroPct := liqZTS(0x92)
	lpZeroWeight := liqZTS(0x93)
	if err := SaveLiquidityInfo(ctx, &LiquidityInfo{
		Administrator: admin,
		TokenTuples: []TokenTuple{
			{TokenStandard: lpActive.String(), ZnnPercentage: 5_000, QsrPercentage: 5_000, MinAmount: common.FromUint64(1)},
			{TokenStandard: lpZeroPct.String(), ZnnPercentage: 0, QsrPercentage: 0, MinAmount: common.FromUint64(1)},
			{TokenStandard: lpZeroWeight.String(), ZnnPercentage: 5_000, QsrPercentage: 5_000, MinAmount: common.FromUint64(1)},
		},
	}); err != nil {
		t.Fatalf("SaveLiquidityInfo: %v", err)
	}

	whale := liqAddr(101)
	tiny := liqAddr(102)
	postEpoch := liqAddr(103)
	priorHolder := liqAddr(104)
	zeroPctStaker := liqAddr(105)
	unweightedStaker := liqAddr(106)

	// Pre-seed priorHolder with an existing [0x80] deposit (42, 7) to ensure AddReward(0, 0) preserves it.
	if err := abi_common.SaveRewardDeposit(ctx, &abi_common.RewardDeposit{
		Address: priorHolder,
		Znn:     common.FromUint64(42),
		Qsr:     common.FromUint64(7),
	}); err != nil {
		t.Fatalf("SaveRewardDeposit(priorHolder): %v", err)
	}

	// Tuple 1 (lpActive, 50%/50%, sumW > 0): whale + tiny (floors to 0) + postEpoch (w=0) + priorHolder (w=0).
	entries := []*LiquidityStakeEntry{
		{
			StakeAddress: whale, Id: liqHash(101), Amount: common.FromUint64(1_000_000_000_000_000_000),
			TokenStandard: lpActive, WeightedAmount: common.FromUint64(1_000_000_000_000_000_000),
			StartTime: int64(t0), ExpirationTime: epochEnd + 86400,
		},
		{
			StakeAddress: tiny, Id: liqHash(102), Amount: common.FromUint64(1),
			TokenStandard: lpActive, WeightedAmount: common.FromUint64(1),
			StartTime: epochEnd - 1, ExpirationTime: epochEnd + 86400,
		},
		{
			StakeAddress: postEpoch, Id: liqHash(103), Amount: common.FromUint64(100),
			TokenStandard: lpActive, WeightedAmount: common.FromUint64(100),
			StartTime: epochEnd + 10, ExpirationTime: epochEnd + 86400,
		},
		{
			StakeAddress: priorHolder, Id: liqHash(104), Amount: common.FromUint64(100),
			TokenStandard: lpActive, WeightedAmount: common.FromUint64(100),
			StartTime: epochEnd + 10, ExpirationTime: epochEnd + 86400,
		},
		// Tuple 2 (lpZeroPct, 0%/0%, sumW > 0): positive weight, zero pool -> shares (0, 0).
		{
			StakeAddress: zeroPctStaker, Id: liqHash(105), Amount: common.FromUint64(100),
			TokenStandard: lpZeroPct, WeightedAmount: common.FromUint64(100),
			StartTime: int64(t0), ExpirationTime: epochEnd + 86400,
		},
		// Tuple 3 (lpZeroWeight, 50%/50%, sumW == 0): only post-epoch staker -> skipped!
		{
			StakeAddress: unweightedStaker, Id: liqHash(106), Amount: common.FromUint64(100),
			TokenStandard: lpZeroWeight, WeightedAmount: common.FromUint64(100),
			StartTime: epochEnd + 10, ExpirationTime: epochEnd + 86400,
		},
	}
	for _, e := range entries {
		if err := SaveLiquidityStakeEntry(ctx, e); err != nil {
			t.Fatalf("SaveLiquidityStakeEntry(%s): %v", e.StakeAddress, err)
		}
	}

	if _, err := execLiq(t, full, ctx, SelectorUpdate, &nom.AccountBlock{
		Address: admin, Data: abi_common.PackUpdate(),
	}); err != nil {
		t.Fatalf("Liquidity.Update: %v", err)
	}

	zero64 := make([]byte, 64)
	assertZeroWritten := func(label string, addr types.Address) {
		t.Helper()
		dk := abi_common.RewardDepositKey(addr)
		rawDep, okDep, err := ctx.as.GetStorage(dk[:])
		if err != nil || !okDep || !bytes.Equal(rawDep, zero64) {
			t.Fatalf("%s [0x80] = (ok=%v len=%d raw=%x err=%v), want 64 zero bytes written", label, okDep, len(rawDep), rawDep, err)
		}
		hk := abi_common.RewardDepositHistoryKey(addr, 0)
		rawHist, okHist, err := ctx.as.GetStorage(hk[:])
		if err != nil || !okHist || !bytes.Equal(rawHist, zero64) {
			t.Fatalf("%s [0x84] = (ok=%v len=%d raw=%x err=%v), want 64 zero bytes written", label, okHist, len(rawHist), rawHist, err)
		}
	}

	// tiny, postEpoch, and zeroPctStaker MUST all have 64 zero bytes written at [0x80] & [0x84]!
	assertZeroWritten("tiny", tiny)
	assertZeroWritten("postEpoch", postEpoch)
	assertZeroWritten("zeroPctStaker", zeroPctStaker)

	// priorHolder MUST preserve (42, 7) in [0x80] AND write 64 zero bytes to [0x84] epoch 0!
	depPrior, err := abi_common.GetRewardDeposit(ctx, priorHolder)
	if err != nil || depPrior.Znn != common.FromUint64(42) || depPrior.Qsr != common.FromUint64(7) {
		t.Fatalf("priorHolder [0x80] = (%+v, %v), want (42, 7)", depPrior, err)
	}
	hkPrior := abi_common.RewardDepositHistoryKey(priorHolder, 0)
	if rawHist, okHist, err := ctx.as.GetStorage(hkPrior[:]); err != nil || !okHist || !bytes.Equal(rawHist, zero64) {
		t.Fatalf("priorHolder [0x84] = (ok=%v raw=%x err=%v), want 64 zero bytes written", okHist, rawHist, err)
	}

	// whale MUST have received the non-zero tuple pool rewards!
	depWhale, err := abi_common.GetRewardDeposit(ctx, whale)
	if err != nil || depWhale.Znn.IsZero() || depWhale.Qsr.IsZero() {
		t.Fatalf("whale [0x80] = (%+v, %v), want non-zero rewards", depWhale, err)
	}

	// unweightedStaker (tuple sumW == 0) MUST have NEITHER [0x80] NOR [0x84] written!
	dkUnw := abi_common.RewardDepositKey(unweightedStaker)
	if _, okDep, err := ctx.as.GetStorage(dkUnw[:]); err != nil || okDep {
		t.Fatalf("unweightedStaker [0x80] = (ok=%v err=%v), want absent (ok=false)", okDep, err)
	}
	hkUnw := abi_common.RewardDepositHistoryKey(unweightedStaker, 0)
	if _, okHist, err := ctx.as.GetStorage(hkUnw[:]); err != nil || okHist {
		t.Fatalf("unweightedStaker [0x84] = (ok=%v err=%v), want absent (ok=false)", okHist, err)
	}
}

// TestP5_20_SetTokenTuplePreservesRawZTSAndUpdateExactStringMatch verifies P5-20:
//   - SetTokenTuple validates via types.ParseZTS and rejects ZeroTokenStandard and
//     duplicates by parsed ZenonTokenStandard value, while preserving the exact
//     as-sent tokenStandard string in repacked Data, TimeChallenge ParamsHash, and
//     persisted LiquidityInfo.TokenTuples.
//   - LiquidityStake and Liquidity.Update match configured tuples strictly by exact
//     byte-for-byte string equality against entry.TokenStandard.String(), so a
//     non-canonically cased tuple matches zero canonical stake entries (routing 100%
//     of epoch rewards to remainder mints and treating expired revoked entries like
//     unconfigured/removed tuples: kept pre-DP, pruned post-DP).
func TestP5_20_SetTokenTuplePreservesRawZTSAndUpdateExactStringMatch(t *testing.T) {
	t.Parallel()
	const t0 uint64 = 1_700_000_000
	full := NewFullContract(nil)
	ctx := newLiqVmCtx(100, t0, nil)
	seedGuardians(t, ctx)
	admin := types.InitialBridgeAdministrator

	lowerZNN := types.ZnnTokenStandard.String()
	upperZNN := strings.ToUpper(lowerZNN)
	if upperZNN == lowerZNN {
		t.Fatalf("expected uppercase ZTS %q to differ from canonical %q", upperZNN, lowerZNN)
	}
	parsedUpper, err := types.ParseZTS(upperZNN)
	if err != nil || parsedUpper != types.ZnnTokenStandard {
		t.Fatalf("types.ParseZTS(%q) = (%s, %v), want ZnnTokenStandard", upperZNN, parsedUpper, err)
	}

	setM, _ := full.GetMethod(SelectorSetTokenTuple)

	// 1. Duplicate check still compares parsed ZenonTokenStandard values: [upperZNN, lowerZNN] -> ErrForbiddenParam.
	dupMixedData, _ := ABI().PackMethod(
		"SetTokenTuple",
		[]string{upperZNN, lowerZNN},
		[]uint32{5_000, 5_000},
		[]uint32{5_000, 5_000},
		[]common.Uint256{common.FromUint64(1), common.FromUint64(1)},
	)
	dupBlk := &nom.AccountBlock{Address: admin, Data: dupMixedData}
	if err := setM.ValidateSendBlock(dupBlk); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("SetTokenTuple([upper, lower]) ValidateSendBlock = %v, want ErrForbiddenParam", err)
	}
	if _, err := setM.ReceiveBlock(ctx, dupBlk); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("SetTokenTuple([upper, lower]) ReceiveBlock = %v, want ErrForbiddenParam", err)
	}

	// 2. SetTokenTuple([upperZNN]) preserves exact raw string in ValidateSendBlock repack and TimeChallenge ParamsHash!
	upperData, _ := ABI().PackMethod(
		"SetTokenTuple",
		[]string{upperZNN},
		[]uint32{10_000},
		[]uint32{10_000},
		[]common.Uint256{common.FromUint64(1)},
	)
	startBlk := &nom.AccountBlock{Address: admin, Data: append([]byte(nil), upperData...)}
	if err := setM.ValidateSendBlock(startBlk); err != nil {
		t.Fatalf("SetTokenTuple([upperZNN]) ValidateSendBlock: %v", err)
	}
	var repacked SetTokenTupleParam
	if err := ABI().UnpackMethod(&repacked, "SetTokenTuple", startBlk.Data); err != nil || len(repacked.TokenStandards) != 1 || repacked.TokenStandards[0] != upperZNN {
		t.Fatalf("repacked SetTokenTuple = (%+v, %v), want raw %q", repacked, err, upperZNN)
	}

	if _, err := setM.ReceiveBlock(ctx, startBlk); err != nil {
		t.Fatalf("SetTokenTuple([upperZNN]) start challenge: %v", err)
	}
	tc, err := abi_common.GetTimeChallengeInfo(ctx, "SetTokenTuple")
	if err != nil || tc == nil {
		t.Fatalf("GetTimeChallengeInfo: (%+v, %v)", tc, err)
	}
	rawEnc, _ := EncodeTokenTuple(TokenTuple{
		TokenStandard: upperZNN, ZnnPercentage: 10_000, QsrPercentage: 10_000, MinAmount: common.FromUint64(1),
	})
	lowerEnc, _ := EncodeTokenTuple(TokenTuple{
		TokenStandard: lowerZNN, ZnnPercentage: 10_000, QsrPercentage: 10_000, MinAmount: common.FromUint64(1),
	})
	wantRawHash := types.Hash(crypto.SHA3256(rawEnc))
	lowerHash := types.Hash(crypto.SHA3256(lowerEnc))
	if tc.ParamsHash != wantRawHash || tc.ParamsHash == lowerHash {
		t.Fatalf("TimeChallenge ParamsHash = %s, want raw %s (must differ from canonical %s)", tc.ParamsHash, wantRawHash, lowerHash)
	}

	// 3. Finalize after SoftDelay: stored LiquidityInfo preserves exact upperZNN!
	ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
	if _, err := setM.ReceiveBlock(ctx, startBlk); err != nil {
		t.Fatalf("SetTokenTuple([upperZNN]) finalize: %v", err)
	}
	li, err := GetLiquidityInfo(ctx)
	if err != nil || len(li.TokenTuples) != 1 || li.TokenTuples[0].TokenStandard != upperZNN {
		t.Fatalf("stored TokenTuples = (%+v, %v), want exact %q", li, err, upperZNN)
	}

	// 4. LiquidityStake with canonical types.ZnnTokenStandard fails ErrInvalidToken (exact string comparison).
	stakeData, _ := ABI().PackMethod("LiquidityStake", ctx.Params().Config().StakeTimeMinSec)
	if _, err := execLiq(t, full, ctx, SelectorLiquidityStake, &nom.AccountBlock{
		Address: liqAddr(200), TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(10), Data: stakeData,
	}); !errors.Is(err, vmerr.ErrInvalidToken) {
		t.Fatalf("LiquidityStake against uppercase tuple = %v, want ErrInvalidToken", err)
	}

	// 5. Seed canonical ZNN stake entries (one active, one expired revoked) and run Liquidity.Update:
	//    Pre-DP: active earns NO rewards, 100% remainder minted to LiquidityContract, expired revoked KEPT!
	activeAddr := liqAddr(201)
	revokedAddr := liqAddr(202)
	revokedID := liqHash(202)
	if err := SaveLiquidityStakeEntry(ctx, &LiquidityStakeEntry{
		StakeAddress: activeAddr, Id: liqHash(201), Amount: common.FromUint64(1_000),
		TokenStandard: types.ZnnTokenStandard, WeightedAmount: common.FromUint64(1_000),
		StartTime: int64(t0), ExpirationTime: int64(t0 + 2_592_000),
	}); err != nil {
		t.Fatalf("SaveLiquidityStakeEntry(active): %v", err)
	}
	if err := SaveLiquidityStakeEntry(ctx, &LiquidityStakeEntry{
		StakeAddress: revokedAddr, Id: revokedID, Amount: common.ZeroUint256(),
		TokenStandard: types.ZnnTokenStandard, WeightedAmount: common.FromUint64(1_000),
		StartTime: int64(t0), RevokeTime: int64(t0 + 10), ExpirationTime: int64(t0),
	}); err != nil {
		t.Fatalf("SaveLiquidityStakeEntry(revoked): %v", err)
	}

	ctx.frontier.Height += 300
	ctx.frontier.TimestampUnix = t0 + abi_common.SecsInDay + uint64(abi_common.EpochUpdateGracePeriodSec)
	emittedPre, err := execLiq(t, full, ctx, SelectorUpdate, &nom.AccountBlock{
		Address: admin, Data: abi_common.PackUpdate(),
	})
	if err != nil {
		t.Fatalf("Liquidity.Update(pre-DP): %v", err)
	}
	// Active staker received NO reward records (neither [0x80] nor [0x84]).
	dkAct := abi_common.RewardDepositKey(activeAddr)
	if _, ok, err := ctx.as.GetStorage(dkAct[:]); err != nil || ok {
		t.Fatalf("pre-DP activeAddr [0x80] = (ok=%v err=%v), want absent", ok, err)
	}
	hkAct0 := abi_common.RewardDepositHistoryKey(activeAddr, 0)
	if _, ok, err := ctx.as.GetStorage(hkAct0[:]); err != nil || ok {
		t.Fatalf("pre-DP activeAddr [0x84] = (ok=%v err=%v), want absent", ok, err)
	}
	// 100% of Epoch 0 rewards emitted as remainder mints to LiquidityContract.
	if len(emittedPre) != 2 {
		t.Fatalf("pre-DP emitted = %d blocks, want 2 remainder mints", len(emittedPre))
	}
	e0Z, e0Q := ctx.params.LiquidityRewardForEpoch(0)
	var mintZ0, mintQ0 token.MintParam
	if err := token.ABI().UnpackMethod(&mintZ0, "Mint", emittedPre[0].Data); err != nil || mintZ0.Amount != e0Z || mintZ0.ReceiveAddress != types.LiquidityContract {
		t.Fatalf("pre-DP ZNN remainder mint = (%+v, %v), want %s to LiquidityContract", mintZ0, err, e0Z)
	}
	if err := token.ABI().UnpackMethod(&mintQ0, "Mint", emittedPre[1].Data); err != nil || mintQ0.Amount != e0Q || mintQ0.ReceiveAddress != types.LiquidityContract {
		t.Fatalf("pre-DP QSR remainder mint = (%+v, %v), want %s to LiquidityContract", mintQ0, err, e0Q)
	}
	// Expired revoked entry is KEPT pre-DP because upperZNN != lowerZNN (behaves as unconfigured tuple).
	if _, err := GetLiquidityStakeEntry(ctx, revokedAddr, revokedID); err != nil {
		t.Fatalf("pre-DP revoked entry should be kept, got err=%v", err)
	}

	// 6. Post-DP Epoch 1: active still unmatched (0 rewards, 100% remainder minted), expired revoked IS PRUNED!
	ctx.sporks[types.DynamicPlasmaSpork] = true
	ctx.frontier.Height += 300
	ctx.frontier.TimestampUnix += abi_common.SecsInDay
	emittedPost, err := execLiq(t, full, ctx, SelectorUpdate, &nom.AccountBlock{
		Address: admin, Data: abi_common.PackUpdate(),
	})
	if err != nil {
		t.Fatalf("Liquidity.Update(post-DP): %v", err)
	}
	if _, ok, err := ctx.as.GetStorage(dkAct[:]); err != nil || ok {
		t.Fatalf("post-DP activeAddr [0x80] = (ok=%v err=%v), want absent", ok, err)
	}
	if len(emittedPost) != 2 {
		t.Fatalf("post-DP emitted = %d blocks, want 2 remainder mints", len(emittedPost))
	}
	e1Z, e1Q := ctx.params.LiquidityRewardForEpoch(1)
	var mintZ1, mintQ1 token.MintParam
	if err := token.ABI().UnpackMethod(&mintZ1, "Mint", emittedPost[0].Data); err != nil || mintZ1.Amount != e1Z || mintZ1.ReceiveAddress != types.LiquidityContract {
		t.Fatalf("post-DP ZNN remainder mint = (%+v, %v), want %s to LiquidityContract", mintZ1, err, e1Z)
	}
	if err := token.ABI().UnpackMethod(&mintQ1, "Mint", emittedPost[1].Data); err != nil || mintQ1.Amount != e1Q || mintQ1.ReceiveAddress != types.LiquidityContract {
		t.Fatalf("post-DP QSR remainder mint = (%+v, %v), want %s to LiquidityContract", mintQ1, err, e1Q)
	}
	if _, err := GetLiquidityStakeEntry(ctx, revokedAddr, revokedID); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("post-DP revoked entry on mismatched-case tuple should be pruned, got err=%v", err)
	}
}

func TestLiquidityStakeAndUpdateOverflowPolicy(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	full := NewFullContract(nil)
	admin := types.InitialBridgeAdministrator
	user := liqAddr(201)
	lpToken := liqZTS(0xc1)
	cfg := common.AlphanetParams().Config()
	dur12 := 12 * cfg.StakeTimeUnitSec
	stkData, err := ABI().PackMethod("LiquidityStake", dur12)
	if err != nil {
		t.Fatalf("PackMethod LiquidityStake: %v", err)
	}

	// Valid amount < 2^255-1 whose 12x weighted product overflows 2^256 (3 * 2^256).
	amt254 := common.Uint256{0, 0, 0, uint64(1) << 62}
	wantWrapped, ov := amt254.Mul(common.FromUint64(12))
	if !ov {
		t.Fatal("expected 12 * 2^254 to overflow Uint256")
	}

	setupStakeCtx := func(hardened bool) *liqVmCtx {
		ctx := newLiqVmCtx(500, t0+1000, nil)
		if hardened {
			ctx.sporks[types.DynamicPlasmaSpork] = true
		}
		if err := SaveLiquidityInfo(ctx, &LiquidityInfo{
			Administrator: admin,
			TokenTuples: []TokenTuple{{
				TokenStandard: lpToken.String(),
				ZnnPercentage: 10_000,
				QsrPercentage: 10_000,
				MinAmount:     common.FromUint64(1),
			}},
		}); err != nil {
			t.Fatalf("SaveLiquidityInfo: %v", err)
		}
		return ctx
	}

	stakeBlk := &nom.AccountBlock{
		Hash:          liqHash(201),
		Address:       user,
		TokenStandard: lpToken,
		Amount:        amt254,
		Data:          stkData,
	}

	// 1. LiquidityStake wraps WeightedAmount mod 2^256 both pre- and post-DynamicPlasmaSpork
	//    (matching go-zenon PR #359).
	for _, hardened := range []bool{false, true} {
		ctx := setupStakeCtx(hardened)
		if _, err := execLiq(t, full, ctx, SelectorLiquidityStake, stakeBlk); err != nil {
			t.Fatalf("LiquidityStake weighted overflow (hardened=%v) = %v, want wrap nil", hardened, err)
		}
		gotEntry, err := GetLiquidityStakeEntry(ctx, user, liqHash(201))
		if err != nil || gotEntry.WeightedAmount != wantWrapped {
			t.Fatalf("WeightedAmount (hardened=%v) = (%s, %v), want %s", hardened, gotEntry.WeightedAmount, err, wantWrapped)
		}
	}

	findMint := func(emitted []*nom.AccountBlock, zts types.ZenonTokenStandard) (token.MintParam, bool) {
		for _, blk := range emitted {
			if blk.ToAddress == types.TokenContract && len(blk.Data) >= 4 {
				var mp token.MintParam
				if err := token.ABI().UnpackMethod(&mp, "Mint", blk.Data); err == nil && mp.TokenStandard == zts {
					return mp, true
				}
			}
		}
		return token.MintParam{}, false
	}

	maxU := common.MaxUint256()
	e0Z, e0Q := common.AlphanetParams().LiquidityRewardForEpoch(0)
	updateTs := t0 + abi_common.SecsInDay + uint64(abi_common.EpochUpdateGracePeriodSec)

	setupUpdateCtx := func(hardened bool, znnRew, qsrRew common.Uint256, withStaker bool) *liqVmCtx {
		ctx := newLiqVmCtx(10_000, updateTs, nil)
		if hardened {
			ctx.sporks[types.DynamicPlasmaSpork] = true
		}
		var tuples []TokenTuple
		if withStaker {
			tuples = []TokenTuple{{
				TokenStandard: lpToken.String(),
				ZnnPercentage: 10_000,
				QsrPercentage: 10_000,
				MinAmount:     common.FromUint64(1),
			}}
		}
		if err := SaveLiquidityInfo(ctx, &LiquidityInfo{
			Administrator: admin,
			ZnnReward:     znnRew,
			QsrReward:     qsrRew,
			TokenTuples:   tuples,
		}); err != nil {
			t.Fatalf("SaveLiquidityInfo: %v", err)
		}
		if !znnRew.IsZero() {
			if err := ctx.AddBalance(types.ZnnTokenStandard, znnRew); err != nil {
				t.Fatalf("AddBalance(ZNN): %v", err)
			}
		}
		if !qsrRew.IsZero() {
			if err := ctx.AddBalance(types.QsrTokenStandard, qsrRew); err != nil {
				t.Fatalf("AddBalance(QSR): %v", err)
			}
		}
		if withStaker {
			if err := SaveLiquidityStakeEntry(ctx, &LiquidityStakeEntry{
				StakeAddress:   user,
				Id:             liqHash(202),
				Amount:         common.FromUint64(100),
				TokenStandard:  lpToken,
				WeightedAmount: common.FromUint64(100),
				StartTime:      int64(t0),
				ExpirationTime: int64(t0 + 2*abi_common.SecsInDay),
			}); err != nil {
				t.Fatalf("SaveLiquidityStakeEntry: %v", err)
			}
		}
		return ctx
	}

	// 2. Staker share overflow (zShareBig >= 2^256 and qShareBig >= 2^256 independently):
	//    pre-spork wraps mod 2^256 via AddReward; post-spork rejects with ErrInvalidTokenOrAmount
	//    (matching go-zenon PR #359 addReward).
	shareCases := []struct {
		name           string
		znnRew, qsrRew common.Uint256
		wantZ, wantQ   common.Uint256
	}{
		{
			name:   "ZNN share overflow",
			znnRew: maxU, qsrRew: common.ZeroUint256(),
			wantZ: func() common.Uint256 { v, _ := e0Z.Add(maxU); return v }(),
			wantQ: e0Q,
		},
		{
			name:   "QSR share overflow",
			znnRew: common.ZeroUint256(), qsrRew: maxU,
			wantZ: e0Z,
			wantQ: func() common.Uint256 { v, _ := e0Q.Add(maxU); return v }(),
		},
	}
	for _, tc := range shareCases {
		ctxPre := setupUpdateCtx(false, tc.znnRew, tc.qsrRew, true)
		if _, err := execLiq(t, full, ctxPre, SelectorUpdate, &nom.AccountBlock{
			Address: admin, Data: abi_common.PackUpdate(),
		}); err != nil {
			t.Fatalf("pre-spork %s = %v, want wrap nil", tc.name, err)
		}
		dep, err := abi_common.GetRewardDeposit(ctxPre, user)
		if err != nil || dep.Znn != tc.wantZ || dep.Qsr != tc.wantQ {
			t.Fatalf("pre-spork %s deposit = (%+v, %v), want (%s, %s)", tc.name, dep, err, tc.wantZ, tc.wantQ)
		}

		ctxPost := setupUpdateCtx(true, tc.znnRew, tc.qsrRew, true)
		if _, err := execLiq(t, full, ctxPost, SelectorUpdate, &nom.AccountBlock{
			Address: admin, Data: abi_common.PackUpdate(),
		}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
			t.Fatalf("post-spork %s = %v, want ErrInvalidTokenOrAmount", tc.name, err)
		}
	}

	// 3. Remainder mint overflow (0 stakers, ZNN & QSR both overflow 2^256):
	//    wraps mod 2^256 BOTH pre- and post-spork (matching go-zenon PR #359).
	wantRemZnn, _ := e0Z.Add(maxU)
	wantRemQsr, _ := e0Q.Add(maxU)
	for _, hardened := range []bool{false, true} {
		updCtx := setupUpdateCtx(hardened, maxU, maxU, false)
		emitted, err := execLiq(t, full, updCtx, SelectorUpdate, &nom.AccountBlock{
			Address: admin, Data: abi_common.PackUpdate(),
		})
		if err != nil {
			t.Fatalf("Liquidity.Update remainder overflow (hardened=%v) = %v, want wrap nil", hardened, err)
		}
		if mz, ok := findMint(emitted, types.ZnnTokenStandard); !ok || mz.Amount != wantRemZnn {
			t.Fatalf("remainder ZNN mint (hardened=%v) = (ok=%v, amt=%s), want %s", hardened, ok, mz.Amount, wantRemZnn)
		}
		if mq, ok := findMint(emitted, types.QsrTokenStandard); !ok || mq.Amount != wantRemQsr {
			t.Fatalf("remainder QSR mint (hardened=%v) = (ok=%v, amt=%s), want %s", hardened, ok, mq.Amount, wantRemQsr)
		}
	}

	// 4. Exact 2^256 remainder (0 stakers, remZnnBig == 2^256 and remQsrBig == 2^256):
	//    wrapped uint256 is 0, but Sign() > 0 MUST still emit zero-amount Token.Mint descendants.
	exactCompZ, _ := common.ZeroUint256().Sub(e0Z)
	exactCompQ, _ := common.ZeroUint256().Sub(e0Q)
	for _, hardened := range []bool{false, true} {
		updCtx := setupUpdateCtx(hardened, exactCompZ, exactCompQ, false)
		emitted, err := execLiq(t, full, updCtx, SelectorUpdate, &nom.AccountBlock{
			Address: admin, Data: abi_common.PackUpdate(),
		})
		if err != nil {
			t.Fatalf("Liquidity.Update exact 2^256 remainder (hardened=%v) = %v, want nil", hardened, err)
		}
		if mz, ok := findMint(emitted, types.ZnnTokenStandard); !ok || !mz.Amount.IsZero() {
			t.Fatalf("exact 2^256 ZNN mint (hardened=%v) = (ok=%v, amt=%s), want emitted zero mint", hardened, ok, mz.Amount)
		}
		if mq, ok := findMint(emitted, types.QsrTokenStandard); !ok || !mq.Amount.IsZero() {
			t.Fatalf("exact 2^256 QSR mint (hardened=%v) = (ok=%v, amt=%s), want emitted zero mint", hardened, ok, mq.Amount)
		}
	}
}
