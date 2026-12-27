package spork

import (
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// SporkContract & Methods (spec/06 §7)
// -----------------------------------------------------------------------------

// Contract is an immutable instance of SporkContract exposing CreateSpork and
// ActivateSpork across all spork variants (spec/05 §1.2, spec/06 §7).
type Contract struct {
	methods map[[4]byte]abi_common.EmbeddedMethod
}

// NewContract constructs an immutable SporkContract instance configured with params.
func NewContract(params *common.ProtocolParams) *Contract {
	p := abi_common.ResolveParams(params)
	create := &CreateSporkMethod{params: p}
	activate := &ActivateSporkMethod{params: p}
	return &Contract{
		methods: map[[4]byte]abi_common.EmbeddedMethod{
			create.Selector():   create,
			activate.Selector(): activate,
		},
	}
}

func (*Contract) Address() types.Address {
	return types.SporkContract
}

func (c *Contract) GetMethod(selector [4]byte) (abi_common.EmbeddedMethod, bool) {
	m, ok := c.methods[selector]
	return m, ok
}

// CreateSporkMethod implements Spork.CreateSpork(string,string) (0xb602e311).
type CreateSporkMethod struct {
	params *common.ProtocolParams
}

func (*CreateSporkMethod) Name() string      { return "CreateSpork" }
func (*CreateSporkMethod) Selector() [4]byte { return SelectorCreateSpork }
func (*CreateSporkMethod) ABI() *abi.Method {
	m := ABI().Methods["CreateSpork"]
	return &m
}

// validateSend enforces the exact CreateSpork send check order (spec/06 §7):
//  1. sender in {*SporkAddress, CommunitySporkAddress} -> ErrPermissionDenied
//  2. Amount != 0 -> ErrInvalidTokenOrAmount (BEFORE unpack!)
//  3. ABI unpack -> ErrForbiddenParam (NOT ErrUnpackError!)
//  4. canonical repack
//  5. len(name) < 5 || len(name) > 40 || len(description) > 400 -> ErrForbiddenParam
func (m *CreateSporkMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (*CreateSporkParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	if err := abi_common.CheckSporkAuthoritySend(params, block.Address); err != nil {
		return nil, err
	}
	if !block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	param := &CreateSporkParam{}
	if err := ABI().UnpackMethod(param, "CreateSpork", block.Data); err != nil {
		return nil, vmerr.ErrForbiddenParam
	}
	if repack {
		packed, err := ABI().PackMethod("CreateSpork", param.Name, param.Description)
		if err != nil {
			return nil, vmerr.ErrForbiddenParam
		}
		block.Data = packed
	}
	cfg := abi_common.ResolveParams(params).Config()
	if len(param.Name) < cfg.SporkNameMinLength ||
		len(param.Name) > cfg.SporkNameMaxLength ||
		len(param.Description) > cfg.SporkDescriptionMaxLength {
		return nil, vmerr.ErrForbiddenParam
	}
	return param, nil
}

func (m *CreateSporkMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *CreateSporkMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	param, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	if err := abi_common.CheckSporkAuthorityReceive(params, ctx.FrontierMomentum(), sendBlock.Address); err != nil {
		return nil, err
	}
	info := &SporkInfo{
		Id:                sendBlock.Hash,
		Name:              param.Name,
		Description:       param.Description,
		Activated:         false,
		EnforcementHeight: 0,
	}
	if err := SaveSporkInfo(ctx, info); err != nil {
		return nil, err
	}
	return nil, nil
}

// ActivateSporkMethod implements Spork.ActivateSpork(hash) (0x25c54e96).
type ActivateSporkMethod struct {
	params *common.ProtocolParams
}

func (*ActivateSporkMethod) Name() string      { return "ActivateSpork" }
func (*ActivateSporkMethod) Selector() [4]byte { return SelectorActivateSpork }
func (*ActivateSporkMethod) ABI() *abi.Method {
	m := ABI().Methods["ActivateSpork"]
	return &m
}

// validateSend enforces the exact ActivateSpork send check order (spec/06 §7):
//  1. sender in {*SporkAddress, CommunitySporkAddress} -> ErrPermissionDenied
//  2. ABI unpack -> ErrUnpackError (BEFORE amount check!)
//  3. Amount != 0 -> ErrInvalidTokenOrAmount
//  4. canonical repack
func (m *ActivateSporkMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (types.Hash, error) {
	if block == nil {
		return types.ZeroHash, vmerr.ErrInvalidArguments
	}
	if err := abi_common.CheckSporkAuthoritySend(params, block.Address); err != nil {
		return types.ZeroHash, err
	}
	var id types.Hash
	if err := ABI().UnpackMethod(&id, "ActivateSpork", block.Data); err != nil {
		return types.ZeroHash, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return types.ZeroHash, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("ActivateSpork", id)
		if err != nil {
			return types.ZeroHash, err
		}
		block.Data = packed
	}
	return id, nil
}

func (m *ActivateSporkMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *ActivateSporkMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	id, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if err := abi_common.CheckSporkAuthorityReceive(params, frontier, sendBlock.Address); err != nil {
		return nil, err
	}
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	info, err := GetSporkInfo(ctx, id)
	if err != nil {
		return nil, err
	}
	if info.Activated {
		return nil, vmerr.ErrAlreadyActivated
	}
	delay := abi_common.ResolveParams(params).Config().SporkEnforcementDelay
	info.Activated = true
	info.EnforcementHeight = frontier.Height + delay
	if err := SaveSporkInfo(ctx, info); err != nil {
		return nil, err
	}
	return nil, nil
}
