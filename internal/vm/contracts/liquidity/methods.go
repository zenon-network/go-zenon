package liquidity

import (
	"slices"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 1. Donate() — 0xcb7f8b2a
// -----------------------------------------------------------------------------

// DonateMethod implements Liquidity.Donate() (0xcb7f8b2a).
type DonateMethod struct {
	params *common.ProtocolParams
}

func (*DonateMethod) Name() string      { return "Donate" }
func (*DonateMethod) Selector() [4]byte { return SelectorDonate }
func (*DonateMethod) ABI() *abi.Method {
	m := ABI().Methods["Donate"]
	return &m
}

func (*DonateMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("Donate", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		block.Data = abi_common.PackDonate()
	}
	return nil
}

func (m *DonateMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m *DonateMethod) ReceiveBlock(_ abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 2. Fund(uint256,uint256) — 0x912f3c3f (*SporkAddress BEFORE unpack!)
// -----------------------------------------------------------------------------

// FundParam holds arguments for Liquidity.Fund.
type FundParam struct {
	ZnnReward common.Uint256
	QsrReward common.Uint256
}

// FundMethod implements Liquidity.Fund (spec/07 §6).
type FundMethod struct {
	params *common.ProtocolParams
}

func (*FundMethod) Name() string      { return "Fund" }
func (*FundMethod) Selector() [4]byte { return SelectorFund }
func (*FundMethod) ABI() *abi.Method {
	m := ABI().Methods["Fund"]
	return &m
}

func (m *FundMethod) validateSend(params *common.ProtocolParams, block *nom.AccountBlock, repack bool) (FundParam, error) {
	var p FundParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	// Exact spec/07 §6 order: *SporkAddress check BEFORE unpack!
	if block.Address != abi_common.ResolveSporkAddress(params) {
		return p, vmerr.ErrPermissionDenied
	}
	if err := ABI().UnpackMethod(&p, "Fund", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if repack {
		packed, err := ABI().PackMethod("Fund", p.ZnnReward, p.QsrReward)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *FundMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(m.params, block, true)
	return err
}

func (m *FundMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	p, err := m.validateSend(params, sendBlock, false)
	if err != nil {
		return nil, err
	}
	if !ctx.IsSporkActive(abi_common.AcceleratorSporkID(ctx, params)) {
		return nil, nil
	}

	znnBal, err := ctx.Balance(types.ZnnTokenStandard)
	if err != nil {
		return nil, err
	}
	if znnBal.Cmp(p.ZnnReward) < 0 {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	qsrBal, err := ctx.Balance(types.QsrTokenStandard)
	if err != nil {
		return nil, err
	}
	if qsrBal.Cmp(p.QsrReward) < 0 {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}

	// Unconditionally emit BOTH Donate descendants (even when a component is 0
	// so zero-amount Accelerator.Donate triggers rollback in VM Step 5; P5-08).
	return []*nom.AccountBlock{
		ctx.EmitContractSend(
			types.AcceleratorContract,
			types.ZnnTokenStandard,
			p.ZnnReward,
			abi_common.PackDonate(),
		),
		ctx.EmitContractSend(
			types.AcceleratorContract,
			types.QsrTokenStandard,
			p.QsrReward,
			abi_common.PackDonate(),
		),
	}, nil
}

// -----------------------------------------------------------------------------
// 3. BurnZnn(uint256) — 0x096b75a4 (*SporkAddress BEFORE unpack!)
// -----------------------------------------------------------------------------

// BurnZnnMethod implements Liquidity.BurnZnn (spec/07 §6).
type BurnZnnMethod struct {
	params *common.ProtocolParams
}

func (*BurnZnnMethod) Name() string      { return "BurnZnn" }
func (*BurnZnnMethod) Selector() [4]byte { return SelectorBurnZnn }
func (*BurnZnnMethod) ABI() *abi.Method {
	m := ABI().Methods["BurnZnn"]
	return &m
}

func (m *BurnZnnMethod) validateSend(params *common.ProtocolParams, block *nom.AccountBlock, repack bool) (common.Uint256, error) {
	if block == nil {
		return common.ZeroUint256(), vmerr.ErrInvalidArguments
	}
	// Exact spec/07 §6 order: *SporkAddress check BEFORE unpack!
	if block.Address != abi_common.ResolveSporkAddress(params) {
		return common.ZeroUint256(), vmerr.ErrPermissionDenied
	}
	var burnAmt common.Uint256
	if err := ABI().UnpackMethod(&burnAmt, "BurnZnn", block.Data); err != nil {
		return common.ZeroUint256(), vmerr.ErrUnpackError
	}
	if repack {
		packed, err := ABI().PackMethod("BurnZnn", burnAmt)
		if err != nil {
			return common.ZeroUint256(), err
		}
		block.Data = packed
	}
	return burnAmt, nil
}

func (m *BurnZnnMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(m.params, block, true)
	return err
}

func (m *BurnZnnMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	burnAmt, err := m.validateSend(params, sendBlock, false)
	if err != nil {
		return nil, err
	}
	if !ctx.IsSporkActive(abi_common.AcceleratorSporkID(ctx, params)) {
		return nil, nil
	}
	bal, err := ctx.Balance(types.ZnnTokenStandard)
	if err != nil {
		return nil, err
	}
	if bal.Cmp(burnAmt) < 0 {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	burnBlk := ctx.EmitContractSend(
		types.TokenContract,
		types.ZnnTokenStandard,
		burnAmt,
		abi_common.PackTokenBurn(),
	)
	return []*nom.AccountBlock{burnBlk}, nil
}

// -----------------------------------------------------------------------------
// 4. SetTokenTuple(string[],uint32[],uint32[],uint256[]) — 0xf0ad68db
// -----------------------------------------------------------------------------

// SetTokenTupleParam holds arguments for Liquidity.SetTokenTuple.
type SetTokenTupleParam struct {
	TokenStandards []string
	ZnnPercentages []uint32
	QsrPercentages []uint32
	MinAmounts     []common.Uint256
}

// SetTokenTupleMethod implements Liquidity.SetTokenTuple (spec/07 §6).
type SetTokenTupleMethod struct {
	params *common.ProtocolParams
}

func (*SetTokenTupleMethod) Name() string      { return "SetTokenTuple" }
func (*SetTokenTupleMethod) Selector() [4]byte { return SelectorSetTokenTuple }
func (*SetTokenTupleMethod) ABI() *abi.Method {
	m := ABI().Methods["SetTokenTuple"]
	return &m
}

func (m *SetTokenTupleMethod) validateSend(params *common.ProtocolParams, block *nom.AccountBlock, repack bool) (SetTokenTupleParam, []TokenTuple, error) {
	var p SetTokenTupleParam
	if block == nil {
		return p, nil, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "SetTokenTuple", block.Data); err != nil {
		return p, nil, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return p, nil, vmerr.ErrInvalidTokenOrAmount
	}
	n := len(p.TokenStandards)
	if len(p.ZnnPercentages) != n || len(p.QsrPercentages) != n || len(p.MinAmounts) != n {
		return p, nil, vmerr.ErrForbiddenParam
	}

	bpsDenom := uint32(abi_common.ResolveParams(params).Config().BasisPointsDenominator)
	tuples := make([]TokenTuple, n)
	if n > 0 {
		seen := make(map[types.ZenonTokenStandard]struct{}, n)
		var sumZ32, sumQ32 uint32
		for i := 0; i < n; i++ {
			zts, err := types.ParseZTS(p.TokenStandards[i])
			if err != nil {
				return p, nil, err
			}
			if zts == types.ZeroTokenStandard {
				return p, nil, vmerr.ErrForbiddenParam
			}
			if _, dup := seen[zts]; dup {
				return p, nil, vmerr.ErrForbiddenParam
			}
			seen[zts] = struct{}{}
			sumZ32 += p.ZnnPercentages[i]
			sumQ32 += p.QsrPercentages[i]
			// Preserve the exact incoming as-sent TokenStandard string for both
			// TimeChallenge ParamsHash and stored LiquidityInfo (P5-20).
			tuples[i] = TokenTuple{
				TokenStandard: p.TokenStandards[i],
				ZnnPercentage: p.ZnnPercentages[i],
				QsrPercentage: p.QsrPercentages[i],
				MinAmount:     p.MinAmounts[i],
			}
		}
		// Pre-DP check uses wrapping uint32 sums == 10_000 (spec/07 §6).
		if sumZ32 != bpsDenom || sumQ32 != bpsDenom {
			return p, nil, vmerr.ErrInvalidPercentages
		}
	}

	if repack {
		packed, err := ABI().PackMethod("SetTokenTuple", p.TokenStandards, p.ZnnPercentages, p.QsrPercentages, p.MinAmounts)
		if err != nil {
			return p, nil, err
		}
		block.Data = packed
	}
	return p, tuples, nil
}

func (m *SetTokenTupleMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, _, err := m.validateSend(m.params, block, true)
	return err
}

func (m *SetTokenTupleMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	p, tuples, err := m.validateSend(params, sendBlock, false)
	if err != nil {
		return nil, err
	}

	// Post-DP strict check: each percentage <= 10_000 and uint64 sums == 10_000!
	if ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, params)) && len(tuples) > 0 {
		bpsDenom := abi_common.ResolveParams(params).Config().BasisPointsDenominator
		var sumZ64, sumQ64 uint64
		for i := range p.TokenStandards {
			if uint64(p.ZnnPercentages[i]) > bpsDenom || uint64(p.QsrPercentages[i]) > bpsDenom {
				return nil, vmerr.ErrInvalidPercentages
			}
			sumZ64 += uint64(p.ZnnPercentages[i])
			sumQ64 += uint64(p.QsrPercentages[i])
		}
		if sumZ64 != bpsDenom || sumQ64 != bpsDenom {
			return nil, vmerr.ErrInvalidPercentages
		}
	}

	// Exact spec/07 §6 order: CheckSecurityInitialized BEFORE admin check!
	si, err := abi_common.CheckSecurityInitialized(ctx)
	if err != nil {
		return nil, err
	}
	li, err := GetLiquidityInfo(ctx)
	if err != nil {
		return nil, err
	}
	if li.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}

	// paramsHash = SHA3-256(packed_0 || packed_1 || ...)
	parts := make([][]byte, len(tuples))
	for i, t := range tuples {
		enc, err := EncodeTokenTuple(t)
		if err != nil {
			return nil, err
		}
		parts[i] = enc
	}
	paramsHash := types.Hash(crypto.SHA3256(parts...))
	started, err := abi_common.TimeChallenge(ctx, "SetTokenTuple", paramsHash, si.SoftDelay)
	if err != nil {
		return nil, err
	}
	if started {
		return nil, nil
	}

	li.TokenTuples = tuples
	if err := SaveLiquidityInfo(ctx, li); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 5. LiquidityStake(int64) — 0x071fa116
// -----------------------------------------------------------------------------

// LiquidityStakeMethod implements Liquidity.LiquidityStake (spec/07 §6).
type LiquidityStakeMethod struct {
	params *common.ProtocolParams
}

func (*LiquidityStakeMethod) Name() string      { return "LiquidityStake" }
func (*LiquidityStakeMethod) Selector() [4]byte { return SelectorLiquidityStake }
func (*LiquidityStakeMethod) ABI() *abi.Method {
	m := ABI().Methods["LiquidityStake"]
	return &m
}

func (m *LiquidityStakeMethod) validateSend(params *common.ProtocolParams, block *nom.AccountBlock, repack bool) (int64, error) {
	if block == nil {
		return 0, vmerr.ErrInvalidArguments
	}
	var dur int64
	if err := ABI().UnpackMethod(&dur, "LiquidityStake", block.Data); err != nil {
		return 0, vmerr.ErrUnpackError
	}
	cfg := abi_common.ResolveParams(params).Config()
	if dur < cfg.StakeTimeMinSec || dur > cfg.StakeTimeMaxSec || dur%cfg.StakeTimeUnitSec != 0 {
		return 0, vmerr.ErrInvalidStakingPeriod
	}
	if repack {
		packed, err := ABI().PackMethod("LiquidityStake", dur)
		if err != nil {
			return 0, err
		}
		block.Data = packed
	}
	return dur, nil
}

func (m *LiquidityStakeMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(m.params, block, true)
	return err
}

func (m *LiquidityStakeMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	dur, err := m.validateSend(params, sendBlock, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}

	li, err := GetLiquidityInfo(ctx)
	if err != nil {
		return nil, err
	}
	ztsStr := sendBlock.TokenStandard.String()
	var matched *TokenTuple
	for i := range li.TokenTuples {
		if li.TokenTuples[i].TokenStandard == ztsStr {
			matched = &li.TokenTuples[i]
			break
		}
	}
	if matched == nil {
		return nil, vmerr.ErrInvalidToken
	}
	if sendBlock.Amount.Cmp(matched.MinAmount) < 0 {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}

	cfg := abi_common.ResolveParams(params).Config()
	units := uint64(dur / cfg.StakeTimeUnitSec) // 1..12 linear multiplier
	weighted := abi_common.WrapMulUint256(sendBlock.Amount, common.FromUint64(units))

	now := int64(frontier.TimestampUnix)
	entry := &LiquidityStakeEntry{
		StakeAddress:   sendBlock.Address,
		Id:             sendBlock.Hash,
		Amount:         sendBlock.Amount,
		TokenStandard:  sendBlock.TokenStandard,
		WeightedAmount: weighted,
		StartTime:      now,
		RevokeTime:     0,
		ExpirationTime: now + dur,
	}
	if err := SaveLiquidityStakeEntry(ctx, entry); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 6. CancelLiquidityStake(hash) — 0xb8efc37c
// -----------------------------------------------------------------------------

// CancelLiquidityStakeMethod implements Liquidity.CancelLiquidityStake (spec/07 §6).
type CancelLiquidityStakeMethod struct {
	params *common.ProtocolParams
}

func (*CancelLiquidityStakeMethod) Name() string      { return "CancelLiquidityStake" }
func (*CancelLiquidityStakeMethod) Selector() [4]byte { return SelectorCancelLiquidityStake }
func (*CancelLiquidityStakeMethod) ABI() *abi.Method {
	m := ABI().Methods["CancelLiquidityStake"]
	return &m
}

func (*CancelLiquidityStakeMethod) validateSend(block *nom.AccountBlock, repack bool) (types.Hash, error) {
	if block == nil {
		return types.ZeroHash, vmerr.ErrInvalidArguments
	}
	var id types.Hash
	if err := ABI().UnpackMethod(&id, "CancelLiquidityStake", block.Data); err != nil {
		return types.ZeroHash, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return types.ZeroHash, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("CancelLiquidityStake", id)
		if err != nil {
			return types.ZeroHash, err
		}
		block.Data = packed
	}
	return id, nil
}

func (m *CancelLiquidityStakeMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *CancelLiquidityStakeMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	id, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}

	entry, err := GetLiquidityStakeEntry(ctx, sendBlock.Address, id)
	if err != nil {
		return nil, err
	}
	if ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, m.params)) && entry.RevokeTime != 0 {
		return nil, vmerr.ErrStakeAlreadyRevoked
	}
	now := int64(frontier.TimestampUnix)
	if now < entry.ExpirationTime {
		return nil, vmerr.ErrRevokeNotDue
	}

	refundAmt := entry.Amount
	entry.RevokeTime = now
	entry.Amount = common.ZeroUint256()
	if err := SaveLiquidityStakeEntry(ctx, entry); err != nil {
		return nil, err
	}
	blk := ctx.EmitContractSend(sendBlock.Address, entry.TokenStandard, refundAmt, nil)
	return []*nom.AccountBlock{blk}, nil
}

// -----------------------------------------------------------------------------
// 7. UnlockLiquidityStakeEntries() — 0x616643ca
// -----------------------------------------------------------------------------

// UnlockLiquidityStakeEntriesMethod implements Liquidity.UnlockLiquidityStakeEntries (spec/07 §6).
type UnlockLiquidityStakeEntriesMethod struct {
	params *common.ProtocolParams
}

func (*UnlockLiquidityStakeEntriesMethod) Name() string { return "UnlockLiquidityStakeEntries" }
func (*UnlockLiquidityStakeEntriesMethod) Selector() [4]byte {
	return SelectorUnlockLiquidityStakeEntries
}
func (*UnlockLiquidityStakeEntriesMethod) ABI() *abi.Method {
	m := ABI().Methods["UnlockLiquidityStakeEntries"]
	return &m
}

func (*UnlockLiquidityStakeEntriesMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("UnlockLiquidityStakeEntries", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		sel := SelectorUnlockLiquidityStakeEntries
		block.Data = sel[:]
	}
	return nil
}

func (m *UnlockLiquidityStakeEntriesMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m *UnlockLiquidityStakeEntriesMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	li, err := GetLiquidityInfo(ctx)
	if err != nil {
		return nil, err
	}
	if li.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}

	entries, err := ListLiquidityStakeEntries(ctx)
	if err != nil {
		return nil, err
	}
	now := int64(frontier.TimestampUnix)
	targetZTS := sendBlock.TokenStandard
	for _, e := range entries {
		if e.TokenStandard == targetZTS && e.ExpirationTime > now {
			e.ExpirationTime = now
			if err := SaveLiquidityStakeEntry(ctx, e); err != nil {
				return nil, err
			}
		}
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 8. SetAdditionalReward / 9. SetIsHalted / 10-13. Governance (spec/07 §6)
// -----------------------------------------------------------------------------

// SetAdditionalRewardMethod implements Liquidity.SetAdditionalReward (0xa8fbfe56).
type SetAdditionalRewardMethod struct {
	params *common.ProtocolParams
}

func (*SetAdditionalRewardMethod) Name() string      { return "SetAdditionalReward" }
func (*SetAdditionalRewardMethod) Selector() [4]byte { return SelectorSetAdditionalReward }
func (*SetAdditionalRewardMethod) ABI() *abi.Method {
	m := ABI().Methods["SetAdditionalReward"]
	return &m
}

func (*SetAdditionalRewardMethod) validateSend(block *nom.AccountBlock, repack bool) (FundParam, error) {
	var p FundParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "SetAdditionalReward", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return p, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("SetAdditionalReward", p.ZnnReward, p.QsrReward)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *SetAdditionalRewardMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *SetAdditionalRewardMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	li, err := GetLiquidityInfo(ctx)
	if err != nil {
		return nil, err
	}
	if li.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	si, err := abi_common.GetSecurityInfo(ctx)
	if err != nil {
		return nil, err
	}
	z32 := p.ZnnReward.ToBytes32()
	q32 := p.QsrReward.ToBytes32()
	paramsHash := types.Hash(crypto.SHA3256(z32[:], q32[:]))
	started, err := abi_common.TimeChallenge(ctx, "SetAdditionalReward", paramsHash, si.SoftDelay)
	if err != nil {
		return nil, err
	}
	if started {
		return nil, nil
	}
	li.ZnnReward = p.ZnnReward
	li.QsrReward = p.QsrReward
	if err := SaveLiquidityInfo(ctx, li); err != nil {
		return nil, err
	}
	return nil, nil
}

// SetIsHaltedMethod implements Liquidity.SetIsHalted (0x4649fe91).
type SetIsHaltedMethod struct {
	params *common.ProtocolParams
}

func (*SetIsHaltedMethod) Name() string      { return "SetIsHalted" }
func (*SetIsHaltedMethod) Selector() [4]byte { return SelectorSetIsHalted }
func (*SetIsHaltedMethod) ABI() *abi.Method {
	m := ABI().Methods["SetIsHalted"]
	return &m
}

func (*SetIsHaltedMethod) validateSend(block *nom.AccountBlock, repack bool) (bool, error) {
	if block == nil {
		return false, vmerr.ErrInvalidArguments
	}
	var isHalted bool
	if err := ABI().UnpackMethod(&isHalted, "SetIsHalted", block.Data); err != nil {
		return false, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return false, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("SetIsHalted", isHalted)
		if err != nil {
			return false, err
		}
		block.Data = packed
	}
	return isHalted, nil
}

func (m *SetIsHaltedMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *SetIsHaltedMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	isHalted, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	li, err := GetLiquidityInfo(ctx)
	if err != nil {
		return nil, err
	}
	if li.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	li.IsHalted = isHalted
	if err := SaveLiquidityInfo(ctx, li); err != nil {
		return nil, err
	}
	return nil, nil
}

// ChangeAdministratorMethod implements Liquidity.ChangeAdministrator (0x4f6bef7c).
type ChangeAdministratorMethod struct {
	params *common.ProtocolParams
}

func (*ChangeAdministratorMethod) Name() string      { return "ChangeAdministrator" }
func (*ChangeAdministratorMethod) Selector() [4]byte { return SelectorChangeAdministrator }
func (*ChangeAdministratorMethod) ABI() *abi.Method {
	m := ABI().Methods["ChangeAdministrator"]
	return &m
}

func (*ChangeAdministratorMethod) validateSend(block *nom.AccountBlock, repack bool) (types.Address, error) {
	if block == nil {
		return types.ZeroAddress, vmerr.ErrInvalidArguments
	}
	var admin types.Address
	if err := ABI().UnpackMethod(&admin, "ChangeAdministrator", block.Data); err != nil {
		return types.ZeroAddress, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return types.ZeroAddress, vmerr.ErrInvalidTokenOrAmount
	}
	if admin == types.ZeroAddress {
		return types.ZeroAddress, vmerr.ErrForbiddenParam
	}
	if repack {
		packed, err := ABI().PackMethod("ChangeAdministrator", admin)
		if err != nil {
			return types.ZeroAddress, err
		}
		block.Data = packed
	}
	return admin, nil
}

func (m *ChangeAdministratorMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *ChangeAdministratorMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	admin, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	// Exact spec/07 §6 order: CheckSecurityInitialized BEFORE admin check!
	si, err := abi_common.CheckSecurityInitialized(ctx)
	if err != nil {
		return nil, err
	}
	li, err := GetLiquidityInfo(ctx)
	if err != nil {
		return nil, err
	}
	if li.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	paramsHash := types.Hash(crypto.SHA3256(admin[:]))
	started, err := abi_common.TimeChallenge(ctx, "ChangeAdministrator", paramsHash, si.AdministratorDelay)
	if err != nil {
		return nil, err
	}
	if started {
		return nil, nil
	}
	li.Administrator = admin
	if err := SaveLiquidityInfo(ctx, li); err != nil {
		return nil, err
	}
	return nil, nil
}

// EmergencyMethod implements Liquidity.Emergency (0xfa4ba15f).
type EmergencyMethod struct {
	params *common.ProtocolParams
}

func (*EmergencyMethod) Name() string      { return "Emergency" }
func (*EmergencyMethod) Selector() [4]byte { return SelectorEmergency }
func (*EmergencyMethod) ABI() *abi.Method {
	m := ABI().Methods["Emergency"]
	return &m
}

func (*EmergencyMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("Emergency", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		sel := SelectorEmergency
		block.Data = sel[:]
	}
	return nil
}

func (m *EmergencyMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m *EmergencyMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	// Exact spec/07 §6 order: CheckSecurityInitialized BEFORE admin check!
	if _, err := abi_common.CheckSecurityInitialized(ctx); err != nil {
		return nil, err
	}
	li, err := GetLiquidityInfo(ctx)
	if err != nil {
		return nil, err
	}
	if li.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	li.Administrator = types.ZeroAddress
	li.IsHalted = true
	if err := SaveLiquidityInfo(ctx, li); err != nil {
		return nil, err
	}
	return nil, nil
}

// NominateGuardiansMethod implements Liquidity.NominateGuardians (0x688ac608).
type NominateGuardiansMethod struct {
	params *common.ProtocolParams
}

func (*NominateGuardiansMethod) Name() string      { return "NominateGuardians" }
func (*NominateGuardiansMethod) Selector() [4]byte { return SelectorNominateGuardians }
func (*NominateGuardiansMethod) ABI() *abi.Method {
	m := ABI().Methods["NominateGuardians"]
	return &m
}

func (m *NominateGuardiansMethod) validateSend(params *common.ProtocolParams, block *nom.AccountBlock, repack bool) ([]types.Address, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	var guardians []types.Address
	if err := ABI().UnpackMethod(&guardians, "NominateGuardians", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	minG := abi_common.ResolveParams(params).Config().MinGuardians
	if len(guardians) < minG {
		return nil, vmerr.ErrInvalidGuardians
	}
	for _, g := range guardians {
		if g == types.ZeroAddress {
			return nil, vmerr.ErrForbiddenParam
		}
	}
	if repack {
		packed, err := ABI().PackMethod("NominateGuardians", guardians)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return guardians, nil
}

func (m *NominateGuardiansMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(m.params, block, true)
	return err
}

func (m *NominateGuardiansMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	guardians, err := m.validateSend(params, sendBlock, false)
	if err != nil {
		return nil, err
	}
	if ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, params)) {
		cfg := abi_common.ResolveParams(params).Config()
		if len(guardians) < cfg.MinGuardians || len(guardians) > cfg.MaxGuardiansPostDP {
			return nil, vmerr.ErrInvalidGuardians
		}
		seen := make(map[types.Address]struct{}, len(guardians))
		for _, g := range guardians {
			if _, dup := seen[g]; dup {
				return nil, vmerr.ErrInvalidGuardians
			}
			seen[g] = struct{}{}
		}
	}
	li, err := GetLiquidityInfo(ctx)
	if err != nil {
		return nil, err
	}
	if li.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}

	sorted := append([]types.Address(nil), guardians...)
	slices.SortFunc(sorted, func(a, b types.Address) int {
		return strings.Compare(a.String(), b.String())
	})
	concat := make([]byte, 0, len(sorted)*types.AddressSize)
	for _, g := range sorted {
		concat = append(concat, g[:]...)
	}
	paramsHash := types.Hash(crypto.SHA3256(concat))

	si, err := abi_common.GetSecurityInfo(ctx)
	if err != nil {
		return nil, err
	}
	started, err := abi_common.TimeChallenge(ctx, "NominateGuardians", paramsHash, si.AdministratorDelay)
	if err != nil {
		return nil, err
	}
	if started {
		return nil, nil
	}
	si.Guardians = sorted
	si.GuardiansVotes = make([]types.Address, len(sorted))
	if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
		return nil, err
	}
	return nil, nil
}

// ProposeAdministratorMethod implements Liquidity.ProposeAdministrator (0x1ca313bd).
type ProposeAdministratorMethod struct {
	params *common.ProtocolParams
}

func (*ProposeAdministratorMethod) Name() string      { return "ProposeAdministrator" }
func (*ProposeAdministratorMethod) Selector() [4]byte { return SelectorProposeAdministrator }
func (*ProposeAdministratorMethod) ABI() *abi.Method {
	m := ABI().Methods["ProposeAdministrator"]
	return &m
}

func (*ProposeAdministratorMethod) validateSend(block *nom.AccountBlock, repack bool) (types.Address, error) {
	if block == nil {
		return types.ZeroAddress, vmerr.ErrInvalidArguments
	}
	var proposed types.Address
	if err := ABI().UnpackMethod(&proposed, "ProposeAdministrator", block.Data); err != nil {
		return types.ZeroAddress, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return types.ZeroAddress, vmerr.ErrInvalidTokenOrAmount
	}
	if proposed == types.ZeroAddress {
		return types.ZeroAddress, vmerr.ErrForbiddenParam
	}
	if repack {
		packed, err := ABI().PackMethod("ProposeAdministrator", proposed)
		if err != nil {
			return types.ZeroAddress, err
		}
		block.Data = packed
	}
	return proposed, nil
}

func (m *ProposeAdministratorMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *ProposeAdministratorMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	proposed, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	li, err := GetLiquidityInfo(ctx)
	if err != nil {
		return nil, err
	}
	if li.Administrator != types.ZeroAddress {
		return nil, vmerr.ErrNotEmergency
	}
	si, err := abi_common.GetSecurityInfo(ctx)
	if err != nil {
		return nil, err
	}
	slot := -1
	for i, g := range si.Guardians {
		if g == sendBlock.Address {
			slot = i
			break
		}
	}
	if slot < 0 {
		return nil, vmerr.ErrNotGuardian
	}
	if len(si.GuardiansVotes) < len(si.Guardians) {
		grown := make([]types.Address, len(si.Guardians))
		copy(grown, si.GuardiansVotes)
		si.GuardiansVotes = grown
	}
	si.GuardiansVotes[slot] = proposed

	var elected *types.Address
	if ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, m.params)) {
		votes := make(map[types.Address]int, len(si.GuardiansVotes))
		threshold := len(si.Guardians) / 2
		for _, vote := range si.GuardiansVotes {
			if !vote.IsZero() {
				votes[vote]++
				if votes[vote] > threshold {
					v := vote
					elected = &v
					break
				}
			}
		}
	} else {
		votes := make(map[types.Address]uint8, len(si.GuardiansVotes))
		threshold := uint8(len(si.Guardians) / 2)
		for _, vote := range si.GuardiansVotes {
			if !vote.IsZero() {
				votes[vote]++
				if votes[vote] > threshold {
					v := vote
					elected = &v
					break
				}
			}
		}
	}

	if elected != nil {
		li.Administrator = *elected
		if err := SaveLiquidityInfo(ctx, li); err != nil {
			return nil, err
		}
		si.GuardiansVotes = make([]types.Address, len(si.Guardians))
	}
	if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// Contract Definition (Spork-Variant Aware: 2 / 4 / 15 Active Methods, 16 Impls)
// -----------------------------------------------------------------------------

// Contract implements abi_common.EmbeddedContract for LiquidityContract.
type Contract struct {
	params  *common.ProtocolParams
	methods map[[4]byte]abi_common.EmbeddedMethod
}

var _ abi_common.EmbeddedContract = (*Contract)(nil)

// NewContract constructs LiquidityContract for the given spork flags (spec/05 §1.2):
//   - Origin (false, false): Donate + LegacyUpdateMethod (2 methods)
//   - +AcceleratorSpork (true, false): adds Fund + BurnZnn (4 methods)
//   - +BridgeAndLiquiditySpork (_, true): implies AcceleratorSpork, swaps Update
//     to post-spork UpdateMethod, and adds all 11 staking/governance methods (15 methods)
func NewContract(params *common.ProtocolParams, accelActive, bridgeAndLiqActive bool) *Contract {
	resolved := abi_common.ResolveParams(params)
	if bridgeAndLiqActive {
		accelActive = true
	}

	methods := make(map[[4]byte]abi_common.EmbeddedMethod, 15)
	register := func(m abi_common.EmbeddedMethod) {
		methods[m.Selector()] = m
	}

	register(&DonateMethod{params: resolved})
	if bridgeAndLiqActive {
		register(&UpdateMethod{params: resolved})
	} else {
		register(&LegacyUpdateMethod{params: resolved})
	}
	if accelActive {
		register(&FundMethod{params: resolved})
		register(&BurnZnnMethod{params: resolved})
	}
	if bridgeAndLiqActive {
		register(&SetTokenTupleMethod{params: resolved})
		register(&LiquidityStakeMethod{params: resolved})
		register(&CancelLiquidityStakeMethod{params: resolved})
		register(&UnlockLiquidityStakeEntriesMethod{params: resolved})
		register(&SetAdditionalRewardMethod{params: resolved})
		register(abi_common.CollectRewardMethod{})
		register(&SetIsHaltedMethod{params: resolved})
		register(&ChangeAdministratorMethod{params: resolved})
		register(&ProposeAdministratorMethod{params: resolved})
		register(&NominateGuardiansMethod{params: resolved})
		register(&EmergencyMethod{params: resolved})
	}

	return &Contract{
		params:  resolved,
		methods: methods,
	}
}

// NewFullContract returns LiquidityContract with all 15 post-BridgeAndLiquiditySpork
// active methods registered.
func NewFullContract(params *common.ProtocolParams) *Contract {
	return NewContract(params, true, true)
}

func (*Contract) Address() types.Address { return types.LiquidityContract }
func (*Contract) Name() string           { return "Liquidity" }

func (c *Contract) GetMethod(selector [4]byte) (abi_common.EmbeddedMethod, bool) {
	m, ok := c.methods[selector]
	return m, ok
}
