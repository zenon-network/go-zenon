package stake

import (
	"errors"
	"math"
	"math/big"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// UpdateMethod implements Stake.Update() (0x20093ea6).
type UpdateMethod struct {
	params *common.ProtocolParams
}

func (*UpdateMethod) Name() string      { return "Update" }
func (*UpdateMethod) Selector() [4]byte { return SelectorUpdate }
func (*UpdateMethod) ABI() *abi.Method {
	m := ABI().Methods["Update"]
	return &m
}

func (*UpdateMethod) validateSend(block *nom.AccountBlock, repack bool) error {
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

func (m *UpdateMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m *UpdateMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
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
	isDP := ctx.IsSporkActive(types.Hash(resolved.Config().DynamicPlasmaSporkID))
	maxEpochs := math.MaxInt32
	if isDP {
		maxEpochs = resolved.Config().MaxRewardEpochsPerCall
	}

	ticker, err := abi_common.EpochTickerFromContext(ctx)
	if err != nil {
		return nil, err
	}
	lastEpoch, err := abi_common.GetLastEpochUpdate(ctx)
	if err != nil {
		return nil, err
	}

	for count := 0; count < maxEpochs; count++ {
		if err := abi_common.CheckAndPerformUpdateEpochRecord(ctx, lastEpoch); err != nil {
			if errors.Is(err, vmerr.ErrEpochUpdateTooRecent) {
				break
			}
			return nil, err
		}
		epoch := uint64(lastEpoch.LastEpoch)
		if err := settleStakeEpoch(ctx, epoch, ticker, resolved, isDP); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func settleStakeEpoch(ctx abi_common.VmContext, epoch uint64, ticker election.Ticker, params *common.ProtocolParams, isDP bool) error {
	entries, err := ListStakeEntries(ctx)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}

	epochStart, epochEnd := ticker.EpochBoundsInt64(epoch)
	weights := make([]*big.Int, len(entries))
	sumW := new(big.Int)

	for i, e := range entries {
		s := epochStart
		if e.StartTime > s {
			s = e.StartTime
		}
		t := epochEnd
		if e.RevokeTime != 0 && e.RevokeTime < t {
			t = e.RevokeTime
		}
		if t > s {
			dur := new(big.Int).SetUint64(uint64(t - s))
			w := new(big.Int).Mul(dur, e.WeightedAmount.ToBigInt())
			weights[i] = w
			sumW.Add(sumW, w)
		} else {
			weights[i] = new(big.Int)
		}
	}

	if sumW.Sign() == 0 {
		// Post-DP deletes expired revoked entries even when sum_w == 0; pre-DP is a no-op (spec/06 §6).
		if isDP {
			for _, e := range entries {
				if e.RevokeTime != 0 && e.RevokeTime < epochEnd {
					if err := DeleteStakeInfo(ctx, e.StakeAddress, e.Id); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}

	qTotBig := abi_common.ResolveParams(params).StakeQsrRewardForEpoch(epoch).ToBigInt()
	for i, e := range entries {
		shareBig := new(big.Int).Mul(qTotBig, weights[i])
		shareBig.Quo(shareBig, sumW)
		share, err := common.FromBigInt(shareBig)
		if err != nil {
			return err
		}
		// CONSENSUS QUIRK (spec/06 §6): calls AddReward for EVERY entry (even when share == 0!).
		if err := abi_common.AddReward(ctx, epoch, e.StakeAddress, common.ZeroUint256(), share); err != nil {
			return err
		}
		if e.RevokeTime != 0 && e.RevokeTime < epochEnd {
			if err := DeleteStakeInfo(ctx, e.StakeAddress, e.Id); err != nil {
				return err
			}
		}
	}
	return nil
}
