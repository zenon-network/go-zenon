package stake

import (
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// StakeContract & All 4 Methods (spec/06 §6)
// -----------------------------------------------------------------------------

// Contract is an immutable instance of StakeContract exposing all 4 methods.
type Contract struct {
	methods map[[4]byte]abi_common.EmbeddedMethod
}

// NewContract constructs an immutable StakeContract instance configured with params.
func NewContract(params *common.ProtocolParams) *Contract {
	p := abi_common.ResolveParams(params)
	list := []abi_common.EmbeddedMethod{
		&StakeMethod{params: p},
		&CancelMethod{params: p},
		&UpdateMethod{params: p},
		abi_common.CollectRewardMethod{},
	}
	methods := make(map[[4]byte]abi_common.EmbeddedMethod, len(list))
	for _, m := range list {
		methods[m.Selector()] = m
	}
	return &Contract{methods: methods}
}

func (*Contract) Address() types.Address {
	return types.StakeContract
}

func (c *Contract) GetMethod(selector [4]byte) (abi_common.EmbeddedMethod, bool) {
	m, ok := c.methods[selector]
	return m, ok
}

// StakeMethod implements Stake.Stake(int64 durationInSec) (0xd802845a).
type StakeMethod struct {
	params *common.ProtocolParams
}

func (*StakeMethod) Name() string      { return "Stake" }
func (*StakeMethod) Selector() [4]byte { return SelectorStake }
func (*StakeMethod) ABI() *abi.Method {
	m := ABI().Methods["Stake"]
	return &m
}

func (m *StakeMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (int64, error) {
	if block == nil {
		return 0, vmerr.ErrInvalidArguments
	}
	var durationInSec int64
	if err := ABI().UnpackMethod(&durationInSec, "Stake", block.Data); err != nil {
		return 0, vmerr.ErrUnpackError
	}
	cfg := abi_common.ResolveParams(params).Config()
	if block.TokenStandard != types.ZnnTokenStandard || block.Amount.Cmp(cfg.StakeMinZnnAmount) < 0 {
		return 0, vmerr.ErrInvalidTokenOrAmount
	}
	if durationInSec < cfg.StakeTimeMinSec ||
		durationInSec > cfg.StakeTimeMaxSec ||
		durationInSec%cfg.StakeTimeUnitSec != 0 {
		return 0, vmerr.ErrInvalidStakingPeriod
	}
	if repack {
		packed, err := ABI().PackMethod("Stake", durationInSec)
		if err != nil {
			return 0, err
		}
		block.Data = packed
	}
	return durationInSec, nil
}

func (m *StakeMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *StakeMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	durationInSec, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}

	cfg := abi_common.ResolveParams(params).Config()
	months := uint64(durationInSec / cfg.StakeTimeUnitSec)
	weighted, err := ComputeWeightedAmount(sendBlock.Amount, months)
	if err != nil {
		return nil, err
	}

	now := int64(frontier.TimestampUnix)
	info := &StakeInfo{
		StakeAddress:   sendBlock.Address,
		Id:             sendBlock.Hash,
		Amount:         sendBlock.Amount,
		WeightedAmount: weighted,
		StartTime:      now,
		RevokeTime:     0,
		ExpirationTime: now + durationInSec,
	}
	if err := SaveStakeInfo(ctx, info); err != nil {
		return nil, err
	}
	return nil, nil
}

// CancelMethod implements Stake.Cancel(hash id) (0x5a92fe32).
type CancelMethod struct {
	params *common.ProtocolParams
}

func (*CancelMethod) Name() string      { return "Cancel" }
func (*CancelMethod) Selector() [4]byte { return SelectorCancel }
func (*CancelMethod) ABI() *abi.Method {
	m := ABI().Methods["Cancel"]
	return &m
}

func (*CancelMethod) validateSend(block *nom.AccountBlock, repack bool) (types.Hash, error) {
	if block == nil {
		return types.ZeroHash, vmerr.ErrInvalidArguments
	}
	var id types.Hash
	if err := ABI().UnpackMethod(&id, "Cancel", block.Data); err != nil {
		return types.ZeroHash, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return types.ZeroHash, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("Cancel", id)
		if err != nil {
			return types.ZeroHash, err
		}
		block.Data = packed
	}
	return id, nil
}

func (m *CancelMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *CancelMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	id, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}

	info, err := GetStakeInfo(ctx, sendBlock.Address, id)
	if err != nil {
		return nil, err
	}
	// Post-DynamicPlasmaSpork: already-revoked entry returns ErrStakeAlreadyRevoked.
	// Pre-DP: overwrites RevokeTime and emits a 0 ZNN ContractSend block (spec/06 §6).
	if ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, m.params)) && info.RevokeTime != 0 {
		return nil, vmerr.ErrStakeAlreadyRevoked
	}
	now := int64(frontier.TimestampUnix)
	if now < info.ExpirationTime {
		return nil, vmerr.ErrRevokeNotDue
	}

	refundAmt := info.Amount
	info.RevokeTime = now
	info.Amount = common.ZeroUint256()
	if err := SaveStakeInfo(ctx, info); err != nil {
		return nil, err
	}
	blk := ctx.EmitContractSend(sendBlock.Address, types.ZnnTokenStandard, refundAmt, nil)
	return []*nom.AccountBlock{blk}, nil
}
