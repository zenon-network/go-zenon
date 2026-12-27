package pillar

import (
	"errors"
	"math"
	"math/big"
	"slices"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

var (
	bigHundred               = big.NewInt(100)
	errMissingEpochStatsProv = errors.New("pillar: missing epoch stats provider")
)

// UpdateMethod implements Pillar.Update() (0x20093ea6) per spec/06 §3.2 #6.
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

// ReceiveBlock enforces CheckAndPerformUpdate (300 momentums), settles up to
// MaxInt32 (pre-DP) or MaxRewardEpochsPerCall (50, post-DP) due epochs, writes
// [0x05] || le_u64(e) || name history records, and distributes Pillar block and
// delegation rewards with zero-backer fallback to RewardWithdrawAddress.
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

	lastEpoch, err := abi_common.GetLastEpochUpdate(ctx)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}

	useEpochTerms := ctx.IsSporkActive(types.Hash(cfg.EpochRewardTermsSporkID))
	for count := 0; count < maxEpochs; count++ {
		if err := abi_common.CheckAndPerformUpdateEpochRecord(ctx, lastEpoch); err != nil {
			if errors.Is(err, vmerr.ErrEpochUpdateTooRecent) {
				break
			}
			return nil, err
		}
		epoch := uint64(lastEpoch.LastEpoch)
		if err := settlePillarEpoch(ctx, epoch, resolved, useEpochTerms); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func settlePillarEpoch(ctx abi_common.VmContext, epoch uint64, params *common.ProtocolParams, useEpochTerms bool) error {
	provider := ctx.EpochStatsProvider()
	if provider == nil {
		return vmerr.InternalError(errMissingEpochStatsProv)
	}
	ms := ctx.GetMomentumStore()

	// Both EpochStats and GetPillarDelegationsByEpoch read local consensus/storage
	// state (momentum store, points DB, historical snapshots). Any returned error
	// is a local storage/provider fault and must abort as vmerr.InternalError rather
	// than emitting a status-2 rollback block that healthy nodes would reject (#187).
	stats, err := provider.EpochStats(ms, epoch)
	if err != nil {
		return vmerr.InternalError(err)
	}
	if stats == nil {
		if abi_common.IsConsensusHardeningEnforced(ctx) {
			return errors.New("pillar: nil epoch stats")
		}
		return vmerr.InternalError(errors.New("pillar: nil epoch stats"))
	}

	delegations, err := provider.GetPillarDelegationsByEpoch(ms, epoch)
	if err != nil {
		return vmerr.InternalError(err)
	}
	for name, detail := range delegations {
		if detail == nil {
			continue
		}
		if _, ok := stats.Pillars[name]; !ok {
			return errors.New("pillar " + name + " in delegations missing from epoch stats")
		}
	}
	if len(stats.Pillars) == 0 {
		return nil
	}

	delPerMom, prodPerMom := abi_common.ResolveParams(params).PillarRewardPerMomentum(epoch)
	dMomBig := delPerMom.ToBigInt()
	pMomBig := prodPerMom.ToBigInt()
	wTotalBig := stats.TotalWeight.ToBigInt()

	// Sort pillar names for deterministic storage & reward order (spec/10 §3 #4).
	names := make([]string, 0, len(stats.Pillars))
	var totalExpected uint64
	for name, st := range stats.Pillars {
		if st == nil {
			continue
		}
		names = append(names, name)
		totalExpected += uint64(st.ExpectedBlockNum)
	}
	slices.Sort(names)
	bExpTotalBig := new(big.Int).SetUint64(totalExpected)

	for _, name := range names {
		st := stats.Pillars[name]
		info, err := GetPillarInfo(ctx, name)
		if err != nil {
			if errors.Is(err, vmerr.ErrDataNonExistent) {
				return errors.New("pillar " + name + " missing from storage")
			}
			return vmerr.InternalError(err)
		}

		giveBlock, giveDelegate, err := resolveEpochTerms(ctx, info, epoch, useEpochTerms)
		if err != nil {
			return vmerr.InternalError(err)
		}

		// Save [0x05] || le_u64(epoch) || raw_bytes(name) history record.
		if err := SavePillarEpochHistory(ctx, &PillarEpochHistory{
			Name:                         name,
			Epoch:                        epoch,
			GiveBlockRewardPercentage:    giveBlock,
			GiveDelegateRewardPercentage: giveDelegate,
			ProducedBlockNum:             int32(st.ProducedBlockNum),
			ExpectedBlockNum:             int32(st.ExpectedBlockNum),
			Weight:                       st.Weight,
		}); err != nil {
			return vmerr.InternalError(err)
		}

		// Compute exact two-pool BlockReward_p and DelegationReward_p (spec/06 §3.2 #6):
		//   If E_p == 0 => both 0.
		//   BlockReward_p = P_mom * B_p
		//   DelegationReward_p = 0 if W_total == 0
		//     else floor(floor(D_mom * B_p * W_p * B_exp_total / E_p) / W_total)
		blockRewardBig := new(big.Int)
		delRewardBig := new(big.Int)
		if st.ExpectedBlockNum > 0 {
			bpBig := new(big.Int).SetUint64(uint64(st.ProducedBlockNum))
			epBig := new(big.Int).SetUint64(uint64(st.ExpectedBlockNum))
			blockRewardBig.Mul(pMomBig, bpBig)

			if wTotalBig.Sign() > 0 && !st.Weight.IsZero() && totalExpected > 0 {
				num := new(big.Int).Mul(dMomBig, bpBig)
				num.Mul(num, st.Weight.ToBigInt())
				num.Mul(num, bExpTotalBig)
				num.Quo(num, epBig)
				delRewardBig.Quo(num, wTotalBig)
			}
		}

		totalRewardBig := new(big.Int).Add(blockRewardBig, delRewardBig)
		// toGive_p = (giveBlock * BlockReward_p + giveDelegate * DelegationReward_p) / 100
		toGiveNum := new(big.Int).Mul(new(big.Int).SetUint64(uint64(giveBlock)), blockRewardBig)
		toGiveNum.Add(toGiveNum, new(big.Int).Mul(new(big.Int).SetUint64(uint64(giveDelegate)), delRewardBig))
		toGiveBig := new(big.Int).Quo(toGiveNum, bigHundred)
		pillarShareBig := new(big.Int).Sub(totalRewardBig, toGiveBig)

		// Compute backer total weight across GetPillarDelegationsByEpoch(e).
		detail, hasDetail := delegations[name]
		backersTotalBig := new(big.Int)
		var backerAddrs []types.Address
		if hasDetail && detail != nil && len(detail.Backers) > 0 {
			backerAddrs = make([]types.Address, 0, len(detail.Backers))
			for addr, w := range detail.Backers {
				backerAddrs = append(backerAddrs, addr)
				if !w.IsZero() {
					backersTotalBig.Add(backersTotalBig, w.ToBigInt())
				}
			}
			slices.SortFunc(backerAddrs, func(a, b types.Address) int { return a.Cmp(b) })
		}

		// Zero-backer fallback (spec/06 §3.2 #6): pre-spork only refunds toGive_p
		// when a non-nil detail entry is present in delegations; post-spork also
		// refunds toGive_p when detail is absent or nil (#165).
		if (!hasDetail || detail == nil) && !abi_common.IsConsensusHardeningEnforced(ctx) {
			pillarShare, err := common.FromBigInt(pillarShareBig)
			if err != nil {
				return err
			}
			if err := abi_common.AddReward(ctx, epoch, info.RewardWithdrawAddress, pillarShare, common.ZeroUint256()); err != nil {
				return err
			}
			continue
		}
		if backersTotalBig.Sign() == 0 {
			pillarShareBig.Add(pillarShareBig, toGiveBig)
			pillarShare, err := common.FromBigInt(pillarShareBig)
			if err != nil {
				return err
			}
			if err := abi_common.AddReward(ctx, epoch, info.RewardWithdrawAddress, pillarShare, common.ZeroUint256()); err != nil {
				return err
			}
			continue
		}

		pillarShare, err := common.FromBigInt(pillarShareBig)
		if err != nil {
			return err
		}
		if err := abi_common.AddReward(ctx, epoch, info.RewardWithdrawAddress, pillarShare, common.ZeroUint256()); err != nil {
			return err
		}

		// Always invoke AddReward for every backer returned for the epoch (even
		// when weight == 0 or toGive == 0) so [0x80] & [0x84] 64-byte records
		// are written/re-put canonically (spec/06 §1.3, P4-02).
		for _, addr := range backerAddrs {
			bw := detail.Backers[addr]
			shareBig := new(big.Int).Mul(toGiveBig, bw.ToBigInt())
			shareBig.Quo(shareBig, backersTotalBig)
			share, err := common.FromBigInt(shareBig)
			if err != nil {
				return err
			}
			if err := abi_common.AddReward(ctx, epoch, addr, share, common.ZeroUint256()); err != nil {
				return err
			}
		}
	}

	return nil
}

// resolveEpochTerms determines (giveBlock, giveDelegate) for pillar info at
// epoch e. When EpochRewardTermsSpork is active and [0x06] records exist with
// EffectiveEpoch <= e, selects the latest governing record <= e and prunes all
// records strictly older than it (spec/06 §3.2 #6).
func resolveEpochTerms(ctx abi_common.VmContext, info *PillarInfo, epoch uint64, useEpochTerms bool) (uint8, uint8, error) {
	if !useEpochTerms {
		return info.GiveBlockRewardPercentage, info.GiveDelegateRewardPercentage, nil
	}
	records, err := ListPillarEpochTerms(ctx, info.Name)
	if err != nil {
		return 0, 0, err
	}
	if len(records) == 0 {
		return info.GiveBlockRewardPercentage, info.GiveDelegateRewardPercentage, nil
	}
	govIdx := -1
	for i, rec := range records {
		if rec.EffectiveEpoch <= epoch {
			govIdx = i
		} else {
			break
		}
	}
	if govIdx < 0 {
		return info.GiveBlockRewardPercentage, info.GiveDelegateRewardPercentage, nil
	}
	for i := 0; i < govIdx; i++ {
		if err := DeletePillarEpochTerms(ctx, info.Name, records[i].EffectiveEpoch); err != nil {
			return 0, 0, err
		}
	}
	return records[govIdx].GiveBlockRewardPercentage, records[govIdx].GiveDelegateRewardPercentage, nil
}
