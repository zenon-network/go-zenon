package token

import (
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// TokenContract & All 4 Methods (spec/06 §4)
// -----------------------------------------------------------------------------

// Contract is an immutable instance of TokenContract exposing IssueToken, Mint,
// Burn, and UpdateToken across all spork variants (spec/05 §1.2, spec/06 §4).
type Contract struct {
	methods map[[4]byte]abi_common.EmbeddedMethod
}

// NewContract constructs an immutable TokenContract instance configured with params.
func NewContract(params *common.ProtocolParams) *Contract {
	p := abi_common.ResolveParams(params)
	issue := &IssueTokenMethod{params: p}
	mint := &MintMethod{}
	burn := &BurnMethod{}
	update := &UpdateTokenMethod{}
	return &Contract{
		methods: map[[4]byte]abi_common.EmbeddedMethod{
			issue.Selector():  issue,
			mint.Selector():   mint,
			burn.Selector():   burn,
			update.Selector(): update,
		},
	}
}

func (*Contract) Address() types.Address {
	return types.TokenContract
}

func (c *Contract) GetMethod(selector [4]byte) (abi_common.EmbeddedMethod, bool) {
	m, ok := c.methods[selector]
	return m, ok
}

// IssueTokenMethod implements Token.IssueToken (0xbc410b91).
type IssueTokenMethod struct {
	params *common.ProtocolParams
}

func (*IssueTokenMethod) Name() string      { return "IssueToken" }
func (*IssueTokenMethod) Selector() [4]byte { return SelectorIssueToken }
func (*IssueTokenMethod) ABI() *abi.Method {
	m := ABI().Methods["IssueToken"]
	return &m
}

func (m *IssueTokenMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (*IssueTokenParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &IssueTokenParam{}
	if err := ABI().UnpackMethod(param, "IssueToken", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if err := CheckToken(param, params); err != nil {
		return nil, err
	}
	fee := abi_common.ResolveParams(params).Config().TokenIssueFeeZnn
	if block.TokenStandard != types.ZnnTokenStandard || block.Amount != fee {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod(
			"IssueToken",
			param.TokenName,
			param.TokenSymbol,
			param.TokenDomain,
			param.TotalSupply,
			param.MaxSupply,
			param.Decimals,
			param.IsMintable,
			param.IsBurnable,
			param.IsUtility,
		)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *IssueTokenMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *IssueTokenMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	param, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}

	zts := types.NewZenonTokenStandard(sendBlock.Hash[:])
	k := TokenInfoKey(zts)
	if _, exists, err := getRaw(ctx, k[:]); err != nil {
		return nil, err
	} else if exists {
		return nil, vmerr.ErrIDNotUnique
	}

	info := &TokenInfo{
		TokenStandard: zts,
		Owner:         sendBlock.Address,
		TokenName:     param.TokenName,
		TokenSymbol:   param.TokenSymbol,
		TokenDomain:   param.TokenDomain,
		TotalSupply:   param.TotalSupply,
		MaxSupply:     param.MaxSupply,
		Decimals:      param.Decimals,
		IsMintable:    param.IsMintable,
		IsBurnable:    param.IsBurnable,
		IsUtility:     param.IsUtility,
	}
	if err := SaveTokenInfo(ctx, info); err != nil {
		return nil, err
	}
	if err := ctx.AddBalance(zts, param.TotalSupply); err != nil {
		return nil, err
	}
	// Emitted even if TotalSupply == 0 (spec/06 §4).
	blk := ctx.EmitContractSend(sendBlock.Address, zts, param.TotalSupply, nil)
	return []*nom.AccountBlock{blk}, nil
}

// MintMethod implements Token.Mint(tokenStandard,uint256,address) (0xcd70f9bc).
type MintMethod struct{}

func (*MintMethod) Name() string      { return "Mint" }
func (*MintMethod) Selector() [4]byte { return SelectorMint }
func (*MintMethod) ABI() *abi.Method {
	m := ABI().Methods["Mint"]
	return &m
}

func (*MintMethod) validateSend(block *nom.AccountBlock, repack bool) (*MintParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &MintParam{}
	if err := ABI().UnpackMethod(param, "Mint", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if param.Amount.IsZero() || !block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("Mint", param.TokenStandard, param.Amount, param.ReceiveAddress)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *MintMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *MintMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	param, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	info, err := GetTokenInfo(ctx, param.TokenStandard)
	if err != nil {
		return nil, err
	}
	if !info.IsMintable {
		return nil, vmerr.ErrPermissionDenied
	}
	avail, underflow := info.MaxSupply.Sub(info.TotalSupply)
	if underflow || avail.Cmp(param.Amount) < 0 {
		return nil, vmerr.ErrTokenInvalidAmount
	}

	// Caller authorization: IsEmbeddedAddress for ZNN/QSR, Owner for issued ZTS (spec/06 §4).
	if param.TokenStandard == types.ZnnTokenStandard || param.TokenStandard == types.QsrTokenStandard {
		if !sendBlock.Address.IsEmbeddedAddress() {
			return nil, vmerr.ErrPermissionDenied
		}
	} else if info.Owner != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}

	nextSupply, overflow := info.TotalSupply.Add(param.Amount)
	if overflow {
		return nil, vmerr.ErrTokenInvalidAmount
	}
	info.TotalSupply = nextSupply
	if err := SaveTokenInfo(ctx, info); err != nil {
		return nil, err
	}
	if err := ctx.AddBalance(param.TokenStandard, param.Amount); err != nil {
		return nil, err
	}

	var data []byte
	if param.ReceiveAddress.IsEmbeddedAddress() {
		data = abi_common.PackDonate()
	}
	blk := ctx.EmitContractSend(param.ReceiveAddress, param.TokenStandard, param.Amount, data)
	return []*nom.AccountBlock{blk}, nil
}

// BurnMethod implements Token.Burn() (0x3395ab94).
type BurnMethod struct{}

func (*BurnMethod) Name() string      { return "Burn" }
func (*BurnMethod) Selector() [4]byte { return SelectorBurn }
func (*BurnMethod) ABI() *abi.Method {
	m := ABI().Methods["Burn"]
	return &m
}

func (*BurnMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("Burn", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		block.Data = abi_common.PackTokenBurn()
	}
	return nil
}

func (m *BurnMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m *BurnMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	info, err := GetTokenInfo(ctx, sendBlock.TokenStandard)
	if err != nil {
		if errors.Is(err, vmerr.ErrDataNonExistent) {
			return nil, err
		}
		return nil, vmerr.InternalError(err)
	}
	if !info.IsBurnable && info.Owner != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}

	nextMax := info.MaxSupply
	if !info.IsMintable {
		var subErr error
		nextMax, subErr = abi_common.SubUint256(ctx, info.MaxSupply, sendBlock.Amount, vmerr.ErrTokenInvalidAmount)
		if subErr != nil {
			return nil, subErr
		}
	}
	nextTotal, err := abi_common.SubUint256(ctx, info.TotalSupply, sendBlock.Amount, vmerr.ErrTokenInvalidAmount)
	if err != nil {
		return nil, err
	}
	info.MaxSupply = nextMax
	info.TotalSupply = nextTotal
	if err := SaveTokenInfo(ctx, info); err != nil {
		return nil, vmerr.InternalError(err)
	}
	if err := ctx.SubBalance(sendBlock.TokenStandard, sendBlock.Amount); err != nil {
		if errors.Is(err, vmerr.ErrInsufficientBalance) {
			return nil, err
		}
		return nil, vmerr.InternalError(err)
	}
	return nil, nil
}

// UpdateTokenMethod implements Token.UpdateToken(tokenStandard,address,bool,bool) (0x2a3cf32c).
type UpdateTokenMethod struct{}

func (*UpdateTokenMethod) Name() string      { return "UpdateToken" }
func (*UpdateTokenMethod) Selector() [4]byte { return SelectorUpdateToken }
func (*UpdateTokenMethod) ABI() *abi.Method {
	m := ABI().Methods["UpdateToken"]
	return &m
}

func (*UpdateTokenMethod) validateSend(block *nom.AccountBlock, repack bool) (*UpdateTokenParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &UpdateTokenParam{}
	if err := ABI().UnpackMethod(param, "UpdateToken", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("UpdateToken", param.TokenStandard, param.Owner, param.IsMintable, param.IsBurnable)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *UpdateTokenMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *UpdateTokenMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	param, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	info, err := GetTokenInfo(ctx, param.TokenStandard)
	if err != nil {
		return nil, err
	}
	if info.Owner != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	if !info.IsMintable && param.IsMintable {
		return nil, vmerr.ErrForbiddenParam
	}
	if info.IsMintable && !param.IsMintable {
		info.MaxSupply = info.TotalSupply
	}
	info.Owner = param.Owner
	info.IsMintable = param.IsMintable
	info.IsBurnable = param.IsBurnable
	if err := SaveTokenInfo(ctx, info); err != nil {
		return nil, err
	}
	return nil, nil
}
