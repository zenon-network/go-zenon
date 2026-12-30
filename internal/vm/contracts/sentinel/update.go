package sentinel

import (
	"errors"
	"math"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// UpdateMethod implements Sentinel.Update() (0x20093ea6).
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
	cfg := resolved.Config()
	maxEpochs := math.MaxInt32
	if ctx.IsSporkActive(types.Hash(cfg.DynamicPlasmaSporkID)) {
		maxEpochs = cfg.MaxRewardEpochsPerCall
	}

	ticker, err := abi_common.EpochTickerFromContext(ctx)
	if err != nil {
		return nil, err
	}
	sentinels, err := ListSentinels(ctx)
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
		epochStart, epochEnd := ticker.EpochBoundsInt64(epoch)

		eligible := make([]types.Address, 0, len(sentinels))
		for _, s := range sentinels {
			if IsEligibleForEpoch(s, epochStart, epochEnd, cfg.SentinelMinUptimePct) {
				eligible = append(eligible, s.Owner)
			}
		}
		if len(eligible) == 0 {
			continue
		}

		zTot, qTot := resolved.SentinelRewardForEpoch(epoch)
		c := common.FromUint64(uint64(len(eligible)))
		zEach, _, err := zTot.DivMod(c)
		if err != nil {
			return nil, err
		}
		qEach, _, err := qTot.DivMod(c)
		if err != nil {
			return nil, err
		}
		for _, owner := range eligible {
			if err := abi_common.AddReward(ctx, epoch, owner, zEach, qEach); err != nil {
				return nil, err
			}
		}
	}
	return nil, nil
}
