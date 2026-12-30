package abi_common

import (
	"math"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// CheckAndPerformUpdate enforces lastUpdate.Height + minHeightGap <= frontier.Height
// (returning vmerr.ErrUpdateTooRecent otherwise) and records frontier.Height at [0x81].
// If minHeightGap is 0, defaults to UpdateMinMomentumHeightDiff (300) (spec/06 §1.3).
func CheckAndPerformUpdate(ctx VmContext, minHeightGap uint64) error {
	if minHeightGap == 0 {
		minHeightGap = UpdateMinMomentumHeightDiff
		if params := ctx.Params(); params != nil && params.Config().UpdateMinMomentumHeightDiff > 0 {
			minHeightGap = params.Config().UpdateMinMomentumHeightDiff
		}
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return vmerr.ErrUpdateTooRecent
	}
	lu, err := GetLastUpdate(ctx)
	if err != nil {
		return vmerr.InternalError(err)
	}
	if frontier.Height < lu.Height || frontier.Height-lu.Height < minHeightGap {
		return vmerr.ErrUpdateTooRecent
	}
	if err := SaveLastUpdate(ctx, frontier.Height); err != nil {
		return vmerr.InternalError(err)
	}
	return nil
}

// CheckAndPerformUpdateEpoch loads [0x83], verifies the next epoch's end time
// plus grace period (3600s) has elapsed at the frontier momentum, increments
// LastEpoch (-1 -> 0 on the first epoch), persists [0x83], and returns the
// newly settled epoch index (spec/06 §1.3).
func CheckAndPerformUpdateEpoch(ctx VmContext) (uint64, error) {
	le, err := GetLastEpochUpdate(ctx)
	if err != nil {
		return 0, vmerr.InternalError(err)
	}
	if err := CheckAndPerformUpdateEpochRecord(ctx, le); err != nil {
		return 0, err
	}
	return uint64(le.LastEpoch), nil
}

// CheckAndPerformUpdateEpochRecord checks whether epoch (lastEpoch.LastEpoch + 1)
// is eligible for settlement (frontier.TimestampUnix >= endTime + 3600),
// increments lastEpoch.LastEpoch in place, and writes [0x83] (spec/06 §1.3).
func CheckAndPerformUpdateEpochRecord(ctx VmContext, lastEpoch *LastEpochUpdate) error {
	if lastEpoch == nil || lastEpoch.LastEpoch < -1 {
		return vmerr.ErrInvalidArguments
	}
	if lastEpoch.LastEpoch == math.MaxInt64 {
		return vmerr.ErrEpochUpdateTooRecent
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return vmerr.ErrEpochUpdateTooRecent
	}
	ticker, err := EpochTickerFromContext(ctx)
	if err != nil {
		return vmerr.InternalError(err)
	}
	grace := uint64(EpochUpdateGracePeriodSec)
	if params := ctx.Params(); params != nil && params.Config().EpochUpdateGracePeriodSec > 0 {
		grace = uint64(params.Config().EpochUpdateGracePeriodSec)
	}
	nextEpoch := uint64(lastEpoch.LastEpoch + 1)
	if !ticker.IsEpochDue(nextEpoch, grace, frontier.TimestampUnix) {
		return vmerr.ErrEpochUpdateTooRecent
	}
	lastEpoch.LastEpoch++
	if err := SaveLastEpochUpdate(ctx, lastEpoch.LastEpoch); err != nil {
		return vmerr.InternalError(err)
	}
	return nil
}

// AddReward adds (znn, qsr) to [0x80] || addr and [0x84] || addr || le_u64(epoch).
// CONSENSUS QUIRK (spec/06 §1.3): BOTH [0x80] and [0x84] are ALWAYS written,
// even when znn == 0 && qsr == 0, because the writes enter AccountBlock.ChangesHash.
func AddReward(ctx VmContext, epoch uint64, addr types.Address, znn, qsr common.Uint256) error {
	dep, err := GetRewardDeposit(ctx, addr)
	if err != nil {
		return vmerr.InternalError(err)
	}
	hist, err := GetRewardDepositHistory(ctx, addr, epoch)
	if err != nil {
		return vmerr.InternalError(err)
	}
	// Compute all four sums before writing either record so post-spork overflow
	// leaves both records untouched.
	nextDepZnn, err := AddUint256(ctx, dep.Znn, znn, vmerr.ErrInvalidTokenOrAmount)
	if err != nil {
		return err
	}
	nextDepQsr, err := AddUint256(ctx, dep.Qsr, qsr, vmerr.ErrInvalidTokenOrAmount)
	if err != nil {
		return err
	}
	nextHistZnn, err := AddUint256(ctx, hist.Znn, znn, vmerr.ErrInvalidTokenOrAmount)
	if err != nil {
		return err
	}
	nextHistQsr, err := AddUint256(ctx, hist.Qsr, qsr, vmerr.ErrInvalidTokenOrAmount)
	if err != nil {
		return err
	}
	dep.Znn = nextDepZnn
	dep.Qsr = nextDepQsr
	if err := SaveRewardDeposit(ctx, dep); err != nil {
		return vmerr.InternalError(err)
	}
	hist.Znn = nextHistZnn
	hist.Qsr = nextHistQsr
	if err := SaveRewardDepositHistory(ctx, hist); err != nil {
		return vmerr.InternalError(err)
	}
	return nil
}

// CheckAndConsumeQsr verifies [0x82] || owner holds at least cost QSR
// (returning vmerr.ErrNotEnoughDepositedQsr otherwise), subtracts cost, and
// DELETES [0x82] || owner when the remaining balance reaches 0 (spec/06 §1.3).
func CheckAndConsumeQsr(ctx VmContext, owner types.Address, cost common.Uint256) error {
	dep, err := GetQsrDeposit(ctx, owner)
	if err != nil {
		return vmerr.InternalError(err)
	}
	rem, underflow := dep.Qsr.Sub(cost)
	if underflow {
		return vmerr.ErrNotEnoughDepositedQsr
	}
	if rem.IsZero() {
		if err := DeleteQsrDeposit(ctx, owner); err != nil {
			return vmerr.InternalError(err)
		}
		return nil
	}
	if err := SaveQsrDeposit(ctx, owner, rem); err != nil {
		return vmerr.InternalError(err)
	}
	return nil
}

// CheckSecurityInitialized verifies that at least MinGuardians (5) guardians
// are configured in [0x88] SecurityInfo (spec/07 §5.2).
func CheckSecurityInitialized(ctx VmContext) (*SecurityInfo, error) {
	si, err := GetSecurityInfo(ctx)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	minGuardians := 5
	if params := ctx.Params(); params != nil && params.Config().MinGuardians > 0 {
		minGuardians = params.Config().MinGuardians
	}
	if len(si.Guardians) < minGuardians {
		return nil, vmerr.ErrSecurityNotInitialized
	}
	return si, nil
}

// TimeChallenge implements the two-step governance time-challenge gate over
// [0x87] || SHA3_256(methodName) (spec/07 §5.2):
//   - If no active challenge matches paramsHash, records (paramsHash, frontierHeight)
//     and returns (started=true, err=nil); caller should return nil without executing.
//   - If paramsHash matches and ChallengeStartHeight + delay >= frontierHeight,
//     returns (false, vmerr.ErrTimeChallengeNotDue).
//   - If ChallengeStartHeight + delay < frontierHeight (strict '<'), clears ParamsHash,
//     saves [0x87], and returns (started=false, err=nil); caller proceeds to execute.
func TimeChallenge(ctx VmContext, methodName string, paramsHash types.Hash, delay uint64) (started bool, err error) {
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return false, vmerr.ErrTimeChallengeNotDue
	}
	info, err := GetTimeChallengeInfo(ctx, methodName)
	if err != nil {
		return false, vmerr.InternalError(err)
	}
	if info == nil || info.ParamsHash != paramsHash {
		next := &TimeChallengeInfo{
			MethodName:           methodName,
			ParamsHash:           paramsHash,
			ChallengeStartHeight: frontier.Height,
		}
		if err := SaveTimeChallengeInfo(ctx, next); err != nil {
			return false, vmerr.InternalError(err)
		}
		return true, nil
	}
	if IsConsensusHardeningEnforced(ctx) {
		if frontier.Height <= info.ChallengeStartHeight || frontier.Height-info.ChallengeStartHeight <= delay {
			return false, vmerr.ErrTimeChallengeNotDue
		}
	} else if info.ChallengeStartHeight+delay >= frontier.Height {
		return false, vmerr.ErrTimeChallengeNotDue
	}
	info.ParamsHash = types.ZeroHash
	if err := SaveTimeChallengeInfo(ctx, info); err != nil {
		return false, vmerr.InternalError(err)
	}
	return false, nil
}

// -----------------------------------------------------------------------------
// Reusable Embedded Methods: CollectReward, DepositQsr, WithdrawQsr (spec/06 §1.3)
// -----------------------------------------------------------------------------

// CollectRewardMethod implements the shared CollectReward() (0xaf43d3f0) method
// used by Pillar, Sentinel, Stake, and Liquidity contracts (spec/06 §1.3).
type CollectRewardMethod struct{}

func (CollectRewardMethod) Name() string      { return "CollectReward" }
func (CollectRewardMethod) Selector() [4]byte { return SelectorCollectReward }
func (CollectRewardMethod) ABI() *abi.Method {
	m := CommonABI().Methods["CollectReward"]
	return &m
}

func (CollectRewardMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := CommonABI().UnpackEmptyMethod("CollectReward", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		block.Data = PackCollectReward()
	}
	return nil
}

func (m CollectRewardMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

// ReceiveBlock claims [0x80] || sender, deletes it, and emits up to 2
// ContractSend blocks to TokenContract calling Mint — with TokenStandard set to
// ZnnTokenStandard and Amount == 0 on BOTH outer blocks (spec/06 §1.3).
func (m CollectRewardMethod) ReceiveBlock(ctx VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	dep, err := GetRewardDeposit(ctx, sendBlock.Address)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	if dep.Znn.IsZero() && dep.Qsr.IsZero() {
		return nil, vmerr.ErrNothingToWithdraw
	}
	if err := DeleteRewardDeposit(ctx, sendBlock.Address); err != nil {
		return nil, vmerr.InternalError(err)
	}

	var blocks []*nom.AccountBlock
	if !dep.Znn.IsZero() {
		mintData, err := PackTokenMint(types.ZnnTokenStandard, dep.Znn, sendBlock.Address)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, ctx.EmitContractSend(
			types.TokenContract,
			types.ZnnTokenStandard,
			common.ZeroUint256(),
			mintData,
		))
	}
	if !dep.Qsr.IsZero() {
		mintData, err := PackTokenMint(types.QsrTokenStandard, dep.Qsr, sendBlock.Address)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, ctx.EmitContractSend(
			types.TokenContract,
			types.ZnnTokenStandard,
			common.ZeroUint256(),
			mintData,
		))
	}
	return blocks, nil
}

// DepositQsrMethod implements the shared DepositQsr() (0xd49577f4) method
// used by Pillar and Sentinel contracts (spec/06 §1.3).
type DepositQsrMethod struct{}

func (DepositQsrMethod) Name() string      { return "DepositQsr" }
func (DepositQsrMethod) Selector() [4]byte { return SelectorDepositQsr }
func (DepositQsrMethod) ABI() *abi.Method {
	m := CommonABI().Methods["DepositQsr"]
	return &m
}

func (DepositQsrMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := CommonABI().UnpackEmptyMethod("DepositQsr", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if block.TokenStandard != types.QsrTokenStandard || block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		block.Data = PackDepositQsr()
	}
	return nil
}

func (m DepositQsrMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m DepositQsrMethod) ReceiveBlock(ctx VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	dep, err := GetQsrDeposit(ctx, sendBlock.Address)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	next, err := AddUint256(ctx, dep.Qsr, sendBlock.Amount, vmerr.ErrInvalidTokenOrAmount)
	if err != nil {
		return nil, err
	}
	if err := SaveQsrDeposit(ctx, sendBlock.Address, next); err != nil {
		return nil, vmerr.InternalError(err)
	}
	return nil, nil
}

// WithdrawQsrMethod implements the shared WithdrawQsr() (0xb3d658fd) method
// used by Pillar and Sentinel contracts (spec/06 §1.3).
type WithdrawQsrMethod struct{}

func (WithdrawQsrMethod) Name() string      { return "WithdrawQsr" }
func (WithdrawQsrMethod) Selector() [4]byte { return SelectorWithdrawQsr }
func (WithdrawQsrMethod) ABI() *abi.Method {
	m := CommonABI().Methods["WithdrawQsr"]
	return &m
}

func (WithdrawQsrMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := CommonABI().UnpackEmptyMethod("WithdrawQsr", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		block.Data = PackWithdrawQsr()
	}
	return nil
}

func (m WithdrawQsrMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m WithdrawQsrMethod) ReceiveBlock(ctx VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	dep, err := GetQsrDeposit(ctx, sendBlock.Address)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	if dep.Qsr.IsZero() {
		return nil, vmerr.ErrNothingToWithdraw
	}
	if err := DeleteQsrDeposit(ctx, sendBlock.Address); err != nil {
		return nil, vmerr.InternalError(err)
	}
	blk := ctx.EmitContractSend(sendBlock.Address, types.QsrTokenStandard, dep.Qsr, nil)
	return []*nom.AccountBlock{blk}, nil
}
