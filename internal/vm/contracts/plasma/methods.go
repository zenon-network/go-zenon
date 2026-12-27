package plasma

import (
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// PlasmaContract & Methods (spec/06 §2.1–§2.2)
// -----------------------------------------------------------------------------

// Contract is an immutable spork-variant instance of PlasmaContract.
type Contract struct {
	methods map[[4]byte]abi_common.EmbeddedMethod
}

// NewContract constructs an immutable PlasmaContract instance configured with
// params. SetVariables is exposed only when dynamicPlasmaActive is true
// (spec/05 §1.2, spec/06 §2.1).
func NewContract(params *common.ProtocolParams, dynamicPlasmaActive bool) *Contract {
	p := abi_common.ResolveParams(params)
	fuse := &FuseMethod{params: p}
	cancel := &CancelFuseMethod{}
	methods := map[[4]byte]abi_common.EmbeddedMethod{
		fuse.Selector():   fuse,
		cancel.Selector(): cancel,
	}
	if dynamicPlasmaActive {
		setVars := &SetVariablesMethod{params: p}
		methods[setVars.Selector()] = setVars
	}
	return &Contract{methods: methods}
}

func (*Contract) Address() types.Address {
	return types.PlasmaContract
}

func (c *Contract) GetMethod(selector [4]byte) (abi_common.EmbeddedMethod, bool) {
	m, ok := c.methods[selector]
	return m, ok
}

// FuseMethod implements Plasma.Fuse(address beneficiary) (0x5ac942e8).
type FuseMethod struct {
	params *common.ProtocolParams
}

func (*FuseMethod) Name() string      { return "Fuse" }
func (*FuseMethod) Selector() [4]byte { return SelectorFuse }
func (*FuseMethod) ABI() *abi.Method {
	m := ABI().Methods["Fuse"]
	return &m
}

func (m *FuseMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (types.Address, error) {
	if block == nil {
		return types.ZeroAddress, vmerr.ErrInvalidArguments
	}
	var beneficiary types.Address
	if err := ABI().UnpackMethod(&beneficiary, "Fuse", block.Data); err != nil {
		return types.ZeroAddress, vmerr.ErrUnpackError
	}
	cfg := abi_common.ResolveParams(params).Config()
	if block.TokenStandard != types.QsrTokenStandard || block.Amount.Cmp(cfg.FuseMinAmount) < 0 {
		return types.ZeroAddress, vmerr.ErrInvalidTokenOrAmount
	}
	_, rem, err := block.Amount.DivMod(cfg.CostPerFusionUnit)
	if err != nil || !rem.IsZero() {
		return types.ZeroAddress, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("Fuse", beneficiary)
		if err != nil {
			return types.ZeroAddress, err
		}
		block.Data = packed
	}
	return beneficiary, nil
}

func (m *FuseMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *FuseMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	beneficiary, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	expOffset := abi_common.ResolveParams(params).Config().FuseExpirationMomentums

	curFused, err := GetFusedAmount(ctx, beneficiary)
	if err != nil {
		return nil, err
	}
	nextFused := abi_common.WrapAddUint256(curFused, sendBlock.Amount)

	info := &FusionInfo{
		Owner:            sendBlock.Address,
		Id:               sendBlock.Hash,
		Amount:           sendBlock.Amount,
		ExpirationHeight: frontier.Height + expOffset,
		Beneficiary:      beneficiary,
	}
	if err := SaveFusionInfo(ctx, info); err != nil {
		return nil, err
	}
	// Match go-zenon Fuse: always write the ABI-packed fusedAmount (32 zero
	// bytes if curFused+amount wraps to exactly 0 mod 2^256); only CancelFuse
	// deletes [0x02] || beneficiary when the balance reaches 0.
	if err := putFusedAmount(ctx, beneficiary, nextFused); err != nil {
		return nil, err
	}
	return nil, nil
}

// CancelFuseMethod implements Plasma.CancelFuse(hash id) (0xf9ca9dc3).
type CancelFuseMethod struct{}

func (*CancelFuseMethod) Name() string      { return "CancelFuse" }
func (*CancelFuseMethod) Selector() [4]byte { return SelectorCancelFuse }
func (*CancelFuseMethod) ABI() *abi.Method {
	m := ABI().Methods["CancelFuse"]
	return &m
}

func (*CancelFuseMethod) validateSend(block *nom.AccountBlock, repack bool) (types.Hash, error) {
	if block == nil {
		return types.ZeroHash, vmerr.ErrInvalidArguments
	}
	var id types.Hash
	if err := ABI().UnpackMethod(&id, "CancelFuse", block.Data); err != nil {
		return types.ZeroHash, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return types.ZeroHash, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("CancelFuse", id)
		if err != nil {
			return types.ZeroHash, err
		}
		block.Data = packed
	}
	return id, nil
}

func (m *CancelFuseMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *CancelFuseMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	id, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	info, err := GetFusionInfo(ctx, sendBlock.Address, id)
	if err != nil {
		if errors.Is(err, vmerr.ErrDataNonExistent) {
			return nil, err
		}
		return nil, vmerr.InternalError(err)
	}
	if frontier.Height < info.ExpirationHeight {
		return nil, vmerr.ErrRevokeNotDue
	}

	curFused, err := GetFusedAmount(ctx, info.Beneficiary)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	nextFused, err := abi_common.SubUint256(ctx, curFused, info.Amount, vmerr.ErrInsufficientBalance)
	if err != nil {
		return nil, err
	}
	// Deletes [0x02] || beneficiary when nextFused == 0 so ChainCache writes [] zero-marker.
	if err := SaveFusedAmount(ctx, info.Beneficiary, nextFused); err != nil {
		return nil, vmerr.InternalError(err)
	}
	if err := DeleteFusionInfo(ctx, sendBlock.Address, id); err != nil {
		return nil, vmerr.InternalError(err)
	}
	blk := ctx.EmitContractSend(sendBlock.Address, types.QsrTokenStandard, info.Amount, nil)
	return []*nom.AccountBlock{blk}, nil
}

// SetVariablesMethod implements post-DynamicPlasmaSpork
// Plasma.SetVariables(uint64,uint64,uint64,uint8,uint8) (0x15db3894).
type SetVariablesMethod struct {
	params *common.ProtocolParams
}

func (*SetVariablesMethod) Name() string      { return "SetVariables" }
func (*SetVariablesMethod) Selector() [4]byte { return SelectorSetVariables }
func (*SetVariablesMethod) ABI() *abi.Method {
	m := ABI().Methods["SetVariables"]
	return &m
}

// validateSend enforces the exact 9-step SetVariables send check order (spec/06 §2.2):
//  1. sender in {*SporkAddress, CommunitySporkAddress} (ErrPermissionDenied)
//  2. ABI unpack (ErrUnpackError)
//  3. Amount == 0 (ErrInvalidTokenOrAmount)
//  4. maxBase in [210_000, 2_100_000_000] (ErrForbiddenParam)
//  5. fusedTarget <= maxBase && powTarget <= maxBase - fusedTarget (ErrForbiddenParam)
//  6. fusedTarget >= 1 && powTarget >= 1 (ErrForbiddenParam)
//  7. maxPct in [1, 100] (ErrForbiddenParam)
//  8. denom in [1, 100] (ErrForbiddenParam)
//  9. canonical repack
func (m *SetVariablesMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (pow.PlasmaVariables, error) {
	if block == nil {
		return pow.PlasmaVariables{}, vmerr.ErrInvalidArguments
	}
	if err := abi_common.CheckSporkAuthoritySend(params, block.Address); err != nil {
		return pow.PlasmaVariables{}, err
	}
	var vars pow.PlasmaVariables
	if err := ABI().UnpackMethod(&vars, "SetVariables", block.Data); err != nil {
		return pow.PlasmaVariables{}, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return pow.PlasmaVariables{}, vmerr.ErrInvalidTokenOrAmount
	}
	cfg := abi_common.ResolveParams(params).Config()
	if vars.MaxBasePlasmaInMomentum < cfg.MinMaxBasePlasmaInMomentum ||
		vars.MaxBasePlasmaInMomentum > cfg.MaxMaxBasePlasmaInMomentum {
		return pow.PlasmaVariables{}, vmerr.ErrForbiddenParam
	}
	if vars.FusedPlasmaTarget > vars.MaxBasePlasmaInMomentum ||
		vars.PowPlasmaTarget > vars.MaxBasePlasmaInMomentum-vars.FusedPlasmaTarget {
		return pow.PlasmaVariables{}, vmerr.ErrForbiddenParam
	}
	if vars.FusedPlasmaTarget < 1 || vars.PowPlasmaTarget < 1 {
		return pow.PlasmaVariables{}, vmerr.ErrForbiddenParam
	}
	if vars.MaxPriceChangePercent < 1 || vars.MaxPriceChangePercent > 100 {
		return pow.PlasmaVariables{}, vmerr.ErrForbiddenParam
	}
	if vars.PriceChangeDenominator < 1 || vars.PriceChangeDenominator > 100 {
		return pow.PlasmaVariables{}, vmerr.ErrForbiddenParam
	}
	if repack {
		packed, err := ABI().PackMethod(
			"SetVariables",
			vars.MaxBasePlasmaInMomentum,
			vars.FusedPlasmaTarget,
			vars.PowPlasmaTarget,
			vars.MaxPriceChangePercent,
			vars.PriceChangeDenominator,
		)
		if err != nil {
			return pow.PlasmaVariables{}, err
		}
		block.Data = packed
	}
	return vars, nil
}

func (m *SetVariablesMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *SetVariablesMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	vars, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	if err := abi_common.CheckSporkAuthorityReceive(params, ctx.FrontierMomentum(), sendBlock.Address); err != nil {
		return nil, err
	}
	if err := SavePlasmaVariables(ctx, vars); err != nil {
		return nil, err
	}
	return nil, nil
}
