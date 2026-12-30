package liquidity

import (
	"errors"
	"math/big"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

func validateUpdateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("Update", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		block.Data = abi_common.PackUpdate()
	}
	return nil
}

// -----------------------------------------------------------------------------
// Legacy Update() (pre-BridgeAndLiquiditySpork) — preserves 11th-epoch skip &
// ZeroTokenStandard outer ContractSend quirk (spec/07 §6).
// -----------------------------------------------------------------------------

// LegacyUpdateMethod implements pre-BridgeAndLiquiditySpork Liquidity.Update()
// (0x20093ea6).
type LegacyUpdateMethod struct {
	params *common.ProtocolParams
}

func (*LegacyUpdateMethod) Name() string      { return "Update" }
func (*LegacyUpdateMethod) Selector() [4]byte { return SelectorUpdate }
func (*LegacyUpdateMethod) ABI() *abi.Method {
	m := ABI().Methods["Update"]
	return &m
}

func (m *LegacyUpdateMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return validateUpdateSend(block, true)
}

func (m *LegacyUpdateMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := validateUpdateSend(sendBlock, false); err != nil {
		return nil, err
	}
	if err := abi_common.CheckAndPerformUpdate(ctx, 0); err != nil {
		return nil, err
	}
	lastEpoch, err := abi_common.GetLastEpochUpdate(ctx)
	if err != nil {
		return nil, err
	}

	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	resolved := abi_common.ResolveParams(params)

	var result []*nom.AccountBlock
	for {
		if err := abi_common.CheckAndPerformUpdateEpochRecord(ctx, lastEpoch); err != nil {
			if errors.Is(err, vmerr.ErrEpochUpdateTooRecent) {
				break
			}
			return nil, err
		}
		// CONSENSUS QUIRK (spec/07 §6): check len(result) >= 20 AFTER
		// CheckAndPerformUpdateEpochRecord already incremented & persisted [0x83],
		// permanently skipping the 11th due epoch!
		if len(result) >= 20 {
			break
		}
		epoch := uint64(lastEpoch.LastEpoch)
		znnAmt, qsrAmt := resolved.LiquidityRewardForEpoch(epoch)
		mintZnn, err := abi_common.PackTokenMint(types.ZnnTokenStandard, znnAmt, types.LiquidityContract)
		if err != nil {
			return nil, err
		}
		result = append(result, ctx.EmitContractSend(
			types.TokenContract,
			types.ZeroTokenStandard,
			common.ZeroUint256(),
			mintZnn,
		))
		mintQsr, err := abi_common.PackTokenMint(types.QsrTokenStandard, qsrAmt, types.LiquidityContract)
		if err != nil {
			return nil, err
		}
		result = append(result, ctx.EmitContractSend(
			types.TokenContract,
			types.ZeroTokenStandard,
			common.ZeroUint256(),
			mintQsr,
		))
	}
	return result, nil
}

// -----------------------------------------------------------------------------
// Post-Spork Update() (BridgeAndLiquiditySpork active) — UpdateRewardEmbeddedLiquidityMethod
// -----------------------------------------------------------------------------

// UpdateMethod implements post-BridgeAndLiquiditySpork Liquidity.Update()
// (0x20093ea6), settling at most 1 epoch per call (spec/07 §6).
type UpdateMethod struct {
	params *common.ProtocolParams
}

func (*UpdateMethod) Name() string      { return "Update" }
func (*UpdateMethod) Selector() [4]byte { return SelectorUpdate }
func (*UpdateMethod) ABI() *abi.Method {
	m := ABI().Methods["Update"]
	return &m
}

func (m *UpdateMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return validateUpdateSend(block, true)
}

func (m *UpdateMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := validateUpdateSend(sendBlock, false); err != nil {
		return nil, err
	}
	if err := abi_common.CheckAndPerformUpdate(ctx, 0); err != nil {
		return nil, err
	}

	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	resolved := abi_common.ResolveParams(params)
	bpsDenom := resolved.Config().BasisPointsDenominator

	ticker, err := abi_common.EpochTickerFromContext(ctx)
	if err != nil {
		return nil, err
	}
	lastEpoch, err := abi_common.GetLastEpochUpdate(ctx)
	if err != nil {
		return nil, err
	}
	// Post-spork settles AT MOST 1 epoch per Update() call!
	if err := abi_common.CheckAndPerformUpdateEpochRecord(ctx, lastEpoch); err != nil {
		if errors.Is(err, vmerr.ErrEpochUpdateTooRecent) {
			return nil, nil
		}
		return nil, err
	}

	epoch := uint64(lastEpoch.LastEpoch)
	epochStart, epochEnd := ticker.EpochBoundsInt64(epoch)
	totalZnn, totalQsr := resolved.LiquidityRewardForEpoch(epoch)

	li, err := GetLiquidityInfo(ctx)
	if err != nil {
		return nil, err
	}

	// If halted, mint 100% of epoch ZNN & QSR emission directly to LiquidityContract
	// unconditionally (matching go-zenon liquidity.go:728-752).
	if li.IsHalted {
		mintZnn, err := abi_common.PackTokenMint(types.ZnnTokenStandard, totalZnn, types.LiquidityContract)
		if err != nil {
			return nil, err
		}
		mintQsr, err := abi_common.PackTokenMint(types.QsrTokenStandard, totalQsr, types.LiquidityContract)
		if err != nil {
			return nil, err
		}
		return []*nom.AccountBlock{
			ctx.EmitContractSend(types.TokenContract, types.ZeroTokenStandard, common.ZeroUint256(), mintZnn),
			ctx.EmitContractSend(types.TokenContract, types.ZeroTokenStandard, common.ZeroUint256(), mintQsr),
		}, nil
	}

	var blocks []*nom.AccountBlock

	// If contract holds BOTH >= ZnnReward and >= QsrReward, add and burn them.
	balZnn, err := ctx.Balance(types.ZnnTokenStandard)
	if err != nil {
		return nil, err
	}
	balQsr, err := ctx.Balance(types.QsrTokenStandard)
	if err != nil {
		return nil, err
	}
	totalZnnBig := totalZnn.ToBigInt()
	totalQsrBig := totalQsr.ToBigInt()
	if balZnn.Cmp(li.ZnnReward) >= 0 && balQsr.Cmp(li.QsrReward) >= 0 {
		totalZnnBig.Add(totalZnnBig, li.ZnnReward.ToBigInt())
		totalQsrBig.Add(totalQsrBig, li.QsrReward.ToBigInt())
		if !li.ZnnReward.IsZero() {
			blocks = append(blocks, ctx.EmitContractSend(
				types.TokenContract,
				types.ZnnTokenStandard,
				li.ZnnReward,
				abi_common.PackTokenBurn(),
			))
		}
		if !li.QsrReward.IsZero() {
			blocks = append(blocks, ctx.EmitContractSend(
				types.TokenContract,
				types.QsrTokenStandard,
				li.QsrReward,
				abi_common.PackTokenBurn(),
			))
		}
	}

	// Compute per-tuple ZNN and QSR reward pools using arbitrary-precision
	// arithmetic matching legacy go-zenon (pre-spork percentages are uncapped).
	// Match stake entries to configured tuples by exact byte-for-byte string
	// equality against the stored as-sent TokenStandard string (P5-20).
	type tuplePool struct {
		ztsStr  string
		znnPool *big.Int
		qsrPool *big.Int
	}
	pools := make([]tuplePool, 0, len(li.TokenTuples))
	configuredZTS := make(map[string]struct{}, len(li.TokenTuples))
	denomBig := new(big.Int).SetUint64(bpsDenom)

	for _, t := range li.TokenTuples {
		zp := new(big.Int).Mul(totalZnnBig, new(big.Int).SetUint64(uint64(t.ZnnPercentage)))
		zp.Quo(zp, denomBig)
		qp := new(big.Int).Mul(totalQsrBig, new(big.Int).SetUint64(uint64(t.QsrPercentage)))
		qp.Quo(qp, denomBig)
		pools = append(pools, tuplePool{ztsStr: t.TokenStandard, znnPool: zp, qsrPool: qp})
		configuredZTS[t.TokenStandard] = struct{}{}
	}

	entries, err := ListLiquidityStakeEntries(ctx)
	if err != nil {
		return nil, err
	}

	type weightedEntry struct {
		entry  *LiquidityStakeEntry
		weight *big.Int
	}
	byZTS := make(map[string][]weightedEntry)
	sumWByZTS := make(map[string]*big.Int)

	for _, e := range entries {
		s := epochStart
		if e.StartTime > s {
			s = e.StartTime
		}
		end := epochEnd
		if e.RevokeTime != 0 && e.RevokeTime < end {
			end = e.RevokeTime
		}
		w := new(big.Int)
		if end > s {
			dur := new(big.Int).SetUint64(uint64(end - s))
			w.Mul(dur, e.WeightedAmount.ToBigInt())
		}
		ztsKey := e.TokenStandard.String()
		byZTS[ztsKey] = append(byZTS[ztsKey], weightedEntry{entry: e, weight: w})
		if sumWByZTS[ztsKey] == nil {
			sumWByZTS[ztsKey] = new(big.Int)
		}
		sumWByZTS[ztsKey].Add(sumWByZTS[ztsKey], w)
	}

	isDP := ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, m.params))
	distributedZnn := new(big.Int)
	distributedQsr := new(big.Int)

	for _, tp := range pools {
		list := byZTS[tp.ztsStr]
		sumW := sumWByZTS[tp.ztsStr]
		if sumW == nil || sumW.Sign() == 0 {
			if isDP {
				for _, we := range list {
					if we.entry.RevokeTime != 0 && we.entry.RevokeTime < epochEnd {
						if err := DeleteLiquidityStakeEntry(ctx, we.entry.StakeAddress, we.entry.Id); err != nil {
							return nil, err
						}
					}
				}
			}
			continue
		}

		zPoolBig := tp.znnPool
		qPoolBig := tp.qsrPool
		for _, we := range list {
			zShareBig := new(big.Int).Mul(zPoolBig, we.weight)
			zShareBig.Quo(zShareBig, sumW)
			qShareBig := new(big.Int).Mul(qPoolBig, we.weight)
			qShareBig.Quo(qShareBig, sumW)

			distributedZnn.Add(distributedZnn, zShareBig)
			distributedQsr.Add(distributedQsr, qShareBig)

			// Passed to AddReward, which wraps pre-spork and rejects >= 2^256
			// with ErrInvalidTokenOrAmount post-spork (matching go-zenon PR #359).
			zShare, err := abi_common.FromBigIntUint256(ctx, zShareBig, vmerr.ErrInvalidTokenOrAmount)
			if err != nil {
				return nil, err
			}
			qShare, err := abi_common.FromBigIntUint256(ctx, qShareBig, vmerr.ErrInvalidTokenOrAmount)
			if err != nil {
				return nil, err
			}
			// Always invoke AddReward for every entry of a non-zero-weight tuple,
			// even when both shares floor to 0 (P5-19).
			if err := abi_common.AddReward(ctx, epoch, we.entry.StakeAddress, zShare, qShare); err != nil {
				return nil, err
			}
			if we.entry.RevokeTime != 0 && we.entry.RevokeTime < epochEnd {
				if err := DeleteLiquidityStakeEntry(ctx, we.entry.StakeAddress, we.entry.Id); err != nil {
					return nil, err
				}
			}
		}
	}

	// Post-DP: also prune expired revoked entries belonging to removed token tuples.
	if isDP {
		for _, e := range entries {
			if _, ok := configuredZTS[e.TokenStandard.String()]; ok {
				continue
			}
			if e.RevokeTime != 0 && e.RevokeTime < epochEnd {
				if err := DeleteLiquidityStakeEntry(ctx, e.StakeAddress, e.Id); err != nil {
					return nil, err
				}
			}
		}
	}

	// Conservation check: totalFunds <= totalAmount (ErrInvalidRewards).
	if distributedZnn.Cmp(totalZnnBig) > 0 || distributedQsr.Cmp(totalQsrBig) > 0 {
		return nil, vmerr.ErrInvalidRewards
	}

	// Remainder mints ABI-pack via math.U256 in go-zenon (both pre- and
	// post-DynamicPlasmaSpork), while emission still gates on Sign() > 0.
	remZnnBig := new(big.Int).Sub(totalZnnBig, distributedZnn)
	remQsrBig := new(big.Int).Sub(totalQsrBig, distributedQsr)
	remZnn, err := abi_common.WrapFromBigIntUint256(remZnnBig)
	if err != nil {
		return nil, err
	}
	remQsr, err := abi_common.WrapFromBigIntUint256(remQsrBig)
	if err != nil {
		return nil, err
	}

	remBlocks, err := emitLiquidityRemainderMints(ctx, remZnn, remZnnBig.Sign() > 0, remQsr, remQsrBig.Sign() > 0)
	if err != nil {
		return nil, err
	}
	blocks = append(blocks, remBlocks...)
	return blocks, nil
}

func emitLiquidityRemainderMints(ctx abi_common.VmContext, znn common.Uint256, emitZnn bool, qsr common.Uint256, emitQsr bool) ([]*nom.AccountBlock, error) {
	var blocks []*nom.AccountBlock
	if emitZnn {
		mintData, err := abi_common.PackTokenMint(types.ZnnTokenStandard, znn, types.LiquidityContract)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, ctx.EmitContractSend(
			types.TokenContract,
			types.ZeroTokenStandard,
			common.ZeroUint256(),
			mintData,
		))
	}
	if emitQsr {
		mintData, err := abi_common.PackTokenMint(types.QsrTokenStandard, qsr, types.LiquidityContract)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, ctx.EmitContractSend(
			types.TokenContract,
			types.ZeroTokenStandard,
			common.ZeroUint256(),
			mintData,
		))
	}
	return blocks, nil
}
