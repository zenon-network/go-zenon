package bridge

import (
	"errors"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

const maxECDSASigBase64Len = 88

// -----------------------------------------------------------------------------
// 1. WrapToken(uint32,uint32,string) — 0x61d224bc
// -----------------------------------------------------------------------------

// WrapTokenParam holds the decoded arguments of Bridge.WrapToken.
type WrapTokenParam struct {
	NetworkClass uint32
	ChainId      uint32
	ToAddress    string
}

// WrapTokenMethod implements Bridge.WrapToken (spec/07 §5.2 #1).
type WrapTokenMethod struct {
	params *common.ProtocolParams
}

func (*WrapTokenMethod) Name() string      { return "WrapToken" }
func (*WrapTokenMethod) Selector() [4]byte { return SelectorWrapToken }
func (*WrapTokenMethod) ABI() *abi.Method {
	m := ABI().Methods["WrapToken"]
	return &m
}

func (*WrapTokenMethod) validateSend(block *nom.AccountBlock, repack bool) (WrapTokenParam, error) {
	var p WrapTokenParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "WrapToken", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if !IsHexAddress(p.ToAddress) {
		return p, vmerr.ErrForbiddenParam
	}
	if block.Amount.IsZero() {
		return p, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("WrapToken", p.NetworkClass, p.ChainId, p.ToAddress)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *WrapTokenMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *WrapTokenMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	if _, err := CanPerformAction(ctx); err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrBridgeHalted
	}

	net, err := GetNetworkInfo(ctx, p.NetworkClass, p.ChainId)
	if err != nil {
		return nil, err
	}

	var pair *TokenPair
	for i := range net.TokenPairs {
		if net.TokenPairs[i].TokenStandard == sendBlock.TokenStandard {
			pair = &net.TokenPairs[i]
			break
		}
	}
	if pair == nil {
		return nil, vmerr.ErrTokenNotFound
	}
	if !pair.Bridgeable {
		return nil, vmerr.ErrTokenNotBridgeable
	}
	if sendBlock.Amount.Cmp(pair.MinAmount) < 0 {
		return nil, vmerr.ErrInvalidMinAmount
	}

	resolved := abi_common.ResolveParams(ctx.Params())
	if ctx.Params() == nil {
		resolved = abi_common.ResolveParams(m.params)
	}
	bpsDenom := resolved.Config().BasisPointsDenominator
	fee, err := sendBlock.Amount.MulDiv(common.FromUint64(uint64(pair.FeePercentage)), common.FromUint64(bpsDenom))
	if err != nil {
		return nil, err
	}

	fp, err := GetFeeTokenPair(ctx, sendBlock.TokenStandard)
	if err != nil {
		return nil, err
	}
	fp.AccumulatedFee = abi_common.WrapAddUint256(fp.AccumulatedFee, fee)
	if err := SaveFeeTokenPair(ctx, fp); err != nil {
		return nil, err
	}

	req := &WrapTokenRequest{
		Id:                     sendBlock.Hash,
		NetworkClass:           p.NetworkClass,
		ChainId:                p.ChainId,
		ToAddress:              strings.ToLower(p.ToAddress),
		TokenStandard:          sendBlock.TokenStandard,
		TokenAddress:           pair.TokenAddress,
		Amount:                 sendBlock.Amount,
		Fee:                    fee,
		Signature:              "",
		CreationMomentumHeight: frontier.Height,
	}
	if err := SaveWrapTokenRequest(ctx, req); err != nil {
		return nil, err
	}

	if pair.Owned {
		netAmt, underflow := sendBlock.Amount.Sub(fee)
		if underflow {
			return nil, vmerr.ErrInvalidTokenOrAmount
		}
		// Always emit burn descendant even when netAmt == 0 (100% fee -> zero-amount
		// Token.Burn fails in VM Step 5 and rolls back with refund; P5-07).
		burnBlk := ctx.EmitContractSend(
			types.TokenContract,
			sendBlock.TokenStandard,
			netAmt,
			abi_common.PackTokenBurn(),
		)
		return []*nom.AccountBlock{burnBlk}, nil
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 2. UpdateWrapRequest(hash,string) — 0xd4bb11c0
// -----------------------------------------------------------------------------

// UpdateWrapRequestParam holds the decoded arguments of Bridge.UpdateWrapRequest.
type UpdateWrapRequestParam struct {
	Id        types.Hash
	Signature string
}

// UpdateWrapRequestMethod implements Bridge.UpdateWrapRequest (spec/07 §5.2 #2).
type UpdateWrapRequestMethod struct {
	params *common.ProtocolParams
}

func (*UpdateWrapRequestMethod) Name() string      { return "UpdateWrapRequest" }
func (*UpdateWrapRequestMethod) Selector() [4]byte { return SelectorUpdateWrapRequest }
func (*UpdateWrapRequestMethod) ABI() *abi.Method {
	m := ABI().Methods["UpdateWrapRequest"]
	return &m
}

func (*UpdateWrapRequestMethod) validateSend(block *nom.AccountBlock, repack bool) (UpdateWrapRequestParam, error) {
	var p UpdateWrapRequestParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "UpdateWrapRequest", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	// Exact spec/07 §5.2 #2 quirk: non-zero amount returns ErrTokenInvalidAmount!
	if !block.Amount.IsZero() {
		return p, vmerr.ErrTokenInvalidAmount
	}
	if repack {
		packed, err := ABI().PackMethod("UpdateWrapRequest", p.Id, p.Signature)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *UpdateWrapRequestMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *UpdateWrapRequestMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	if abi_common.IsConsensusHardeningEnforced(ctx) && len(p.Signature) > maxECDSASigBase64Len {
		return nil, vmerr.ErrInvalidECDSASignature
	}
	bi, err := CanPerformAction(ctx)
	if err != nil {
		return nil, err
	}

	req, err := GetWrapTokenRequestById(ctx, p.Id)
	if err != nil {
		return nil, err
	}
	net, err := GetNetworkInfo(ctx, req.NetworkClass, req.ChainId)
	if err != nil {
		return nil, err
	}

	pairExists := false
	for i := range net.TokenPairs {
		if net.TokenPairs[i].TokenStandard == req.TokenStandard && net.TokenPairs[i].TokenAddress == req.TokenAddress {
			pairExists = true
			break
		}
	}
	if !pairExists {
		return nil, vmerr.ErrInvalidToken
	}

	msgHash, err := WrapMessageHash(net, req)
	if err != nil {
		return nil, err
	}
	if err := verifyTSSSignatureDecompressedB64(bi.DecompressedTssECDSAPubKey, p.Signature, msgHash); err != nil {
		return nil, err
	}

	req.Signature = p.Signature
	if err := SaveWrapTokenRequest(ctx, req); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 3. UnwrapToken(uint32,uint32,hash,uint32,address,string,uint256,string) — 0xb6069401
// -----------------------------------------------------------------------------

// UnwrapTokenParam holds the decoded arguments of Bridge.UnwrapToken.
type UnwrapTokenParam struct {
	NetworkClass    uint32
	ChainId         uint32
	TransactionHash types.Hash
	LogIndex        uint32
	ToAddress       types.Address
	TokenAddress    string
	Amount          common.Uint256
	Signature       string
}

// UnwrapTokenMethod implements Bridge.UnwrapToken (spec/07 §5.2 #3).
type UnwrapTokenMethod struct {
	params *common.ProtocolParams
}

func (*UnwrapTokenMethod) Name() string      { return "UnwrapToken" }
func (*UnwrapTokenMethod) Selector() [4]byte { return SelectorUnwrapToken }
func (*UnwrapTokenMethod) ABI() *abi.Method {
	m := ABI().Methods["UnwrapToken"]
	return &m
}

func (*UnwrapTokenMethod) validateSend(block *nom.AccountBlock, repack bool) (UnwrapTokenParam, error) {
	var p UnwrapTokenParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "UnwrapToken", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if !IsHexAddress(p.TokenAddress) {
		return p, vmerr.ErrInvalidToAddress
	}
	if p.Amount.IsZero() || !block.Amount.IsZero() {
		return p, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod(
			"UnwrapToken",
			p.NetworkClass,
			p.ChainId,
			p.TransactionHash,
			p.LogIndex,
			p.ToAddress,
			p.TokenAddress,
			p.Amount,
			p.Signature,
		)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *UnwrapTokenMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *UnwrapTokenMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	if abi_common.IsConsensusHardeningEnforced(ctx) && len(p.Signature) > maxECDSASigBase64Len {
		return nil, vmerr.ErrInvalidECDSASignature
	}
	bi, err := CanPerformAction(ctx)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrBridgeHalted
	}

	if _, getErr := GetUnwrapTokenRequest(ctx, p.TransactionHash, p.LogIndex); getErr == nil {
		return nil, vmerr.ErrInvalidTransactionHash
	} else if !errors.Is(getErr, vmerr.ErrDataNonExistent) {
		return nil, getErr
	}

	net, err := GetNetworkInfo(ctx, p.NetworkClass, p.ChainId)
	if err != nil {
		return nil, err
	}

	lowerTok := strings.ToLower(p.TokenAddress)
	var pair *TokenPair
	for i := range net.TokenPairs {
		if net.TokenPairs[i].TokenAddress == lowerTok {
			pair = &net.TokenPairs[i]
			break
		}
	}
	if pair == nil {
		return nil, vmerr.ErrTokenNotFound
	}
	if !pair.Redeemable {
		return nil, vmerr.ErrTokenNotRedeemable
	}

	msgHash, err := UnwrapMessageHash(
		p.NetworkClass,
		p.ChainId,
		p.TransactionHash,
		p.LogIndex,
		p.ToAddress,
		p.TokenAddress,
		p.Amount,
	)
	if err != nil {
		return nil, err
	}
	if err := verifyTSSSignatureDecompressedB64(bi.DecompressedTssECDSAPubKey, p.Signature, msgHash); err != nil {
		return nil, err
	}

	req := &UnwrapTokenRequest{
		TransactionHash:            p.TransactionHash,
		LogIndex:                   p.LogIndex,
		RegistrationMomentumHeight: frontier.Height,
		NetworkClass:               p.NetworkClass,
		ChainId:                    p.ChainId,
		ToAddress:                  p.ToAddress,
		TokenAddress:               pair.TokenAddress,
		TokenStandard:              pair.TokenStandard,
		Amount:                     p.Amount,
		Signature:                  p.Signature,
		Redeemed:                   0,
		Revoked:                    0,
	}
	if err := SaveUnwrapTokenRequest(ctx, req); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 4. RevokeUnwrapRequest(hash,uint32) — 0xfa7c7f3d
// -----------------------------------------------------------------------------

// UnwrapIdParam holds (transactionHash, logIndex) for RevokeUnwrapRequest & Redeem.
type UnwrapIdParam struct {
	TransactionHash types.Hash
	LogIndex        uint32
}

// RevokeUnwrapRequestMethod implements Bridge.RevokeUnwrapRequest (spec/07 §5.2 #4).
type RevokeUnwrapRequestMethod struct {
	params *common.ProtocolParams
}

func (*RevokeUnwrapRequestMethod) Name() string      { return "RevokeUnwrapRequest" }
func (*RevokeUnwrapRequestMethod) Selector() [4]byte { return SelectorRevokeUnwrapRequest }
func (*RevokeUnwrapRequestMethod) ABI() *abi.Method {
	m := ABI().Methods["RevokeUnwrapRequest"]
	return &m
}

func (*RevokeUnwrapRequestMethod) validateSend(block *nom.AccountBlock, repack bool) (UnwrapIdParam, error) {
	var p UnwrapIdParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "RevokeUnwrapRequest", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return p, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("RevokeUnwrapRequest", p.TransactionHash, p.LogIndex)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *RevokeUnwrapRequestMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *RevokeUnwrapRequestMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	// Exact spec/07 §5.2 #4 order: load [0x02] (ErrDataNonExistent) BEFORE admin check!
	req, err := GetUnwrapTokenRequest(ctx, p.TransactionHash, p.LogIndex)
	if err != nil {
		return nil, err
	}
	bi, err := GetBridgeInfo(ctx)
	if err != nil {
		return nil, err
	}
	if bi.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	req.Revoked = 1
	if err := SaveUnwrapTokenRequest(ctx, req); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 5. Redeem(hash,uint32) — 0xd4e06c79
// -----------------------------------------------------------------------------

// RedeemMethod implements Bridge.Redeem (spec/07 §5.2 #5).
type RedeemMethod struct {
	params *common.ProtocolParams
}

func (*RedeemMethod) Name() string      { return "Redeem" }
func (*RedeemMethod) Selector() [4]byte { return SelectorRedeem }
func (*RedeemMethod) ABI() *abi.Method {
	m := ABI().Methods["Redeem"]
	return &m
}

func (*RedeemMethod) validateSend(block *nom.AccountBlock, repack bool) (UnwrapIdParam, error) {
	var p UnwrapIdParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "Redeem", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return p, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("Redeem", p.TransactionHash, p.LogIndex)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *RedeemMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *RedeemMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	if _, err := CanPerformAction(ctx); err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrBridgeHalted
	}

	req, err := GetUnwrapTokenRequest(ctx, p.TransactionHash, p.LogIndex)
	if err != nil {
		return nil, err
	}
	if req.Redeemed != 0 || req.Revoked != 0 {
		return nil, vmerr.ErrInvalidRedeemRequest
	}

	net, err := GetNetworkInfo(ctx, req.NetworkClass, req.ChainId)
	if err != nil {
		return nil, err
	}
	hardened := abi_common.IsConsensusHardeningEnforced(ctx)
	var pair *TokenPair
	for i := range net.TokenPairs {
		if hardened {
			if net.TokenPairs[i].TokenStandard == req.TokenStandard &&
				net.TokenPairs[i].TokenAddress == req.TokenAddress {
				pair = &net.TokenPairs[i]
				break
			}
		} else if net.TokenPairs[i].TokenStandard == req.TokenStandard ||
			net.TokenPairs[i].TokenAddress == req.TokenAddress {
			pair = &net.TokenPairs[i]
			break
		}
	}
	if pair == nil {
		return nil, vmerr.ErrTokenNotFound
	}
	if hardened && !pair.Redeemable {
		return nil, vmerr.ErrTokenNotRedeemable
	}
	if hardened && frontier.Height < req.RegistrationMomentumHeight {
		return nil, vmerr.ErrInvalidRedeemPeriod
	}
	if frontier.Height-req.RegistrationMomentumHeight < uint64(pair.RedeemDelay) {
		return nil, vmerr.ErrInvalidRedeemPeriod
	}

	payoutZTS := pair.TokenStandard
	if hardened {
		payoutZTS = req.TokenStandard
	}
	if !pair.Owned {
		bal, err := ctx.Balance(payoutZTS)
		if err != nil {
			return nil, err
		}
		if bal.Cmp(req.Amount) < 0 {
			return nil, vmerr.ErrInsufficientBalance
		}
	}

	req.Redeemed = 1
	if err := SaveUnwrapTokenRequest(ctx, req); err != nil {
		return nil, err
	}

	if pair.Owned {
		mintData, err := abi_common.PackTokenMint(payoutZTS, req.Amount, req.ToAddress)
		if err != nil {
			return nil, err
		}
		mintBlk := ctx.EmitContractSend(
			types.TokenContract,
			payoutZTS,
			common.ZeroUint256(),
			mintData,
		)
		return []*nom.AccountBlock{mintBlk}, nil
	}

	sendBlk := ctx.EmitContractSend(req.ToAddress, payoutZTS, req.Amount, nil)
	return []*nom.AccountBlock{sendBlk}, nil
}

// -----------------------------------------------------------------------------
// Contract Definition (All 20 Active Methods; SetRedeemDelay Unwired)
// -----------------------------------------------------------------------------

// Contract implements abi_common.EmbeddedContract for BridgeContract.
type Contract struct {
	params  *common.ProtocolParams
	methods map[[4]byte]abi_common.EmbeddedMethod
}

var _ abi_common.EmbeddedContract = (*Contract)(nil)

// NewContract constructs a BridgeContract with all 20 active methods registered
// (SetRedeemDelay 0xfd2411ec is intentionally omitted per spec/07 §5.1).
func NewContract(params *common.ProtocolParams) *Contract {
	resolved := abi_common.ResolveParams(params)
	list := []abi_common.EmbeddedMethod{
		&WrapTokenMethod{params: resolved},
		&UpdateWrapRequestMethod{params: resolved},
		&UnwrapTokenMethod{params: resolved},
		&RevokeUnwrapRequestMethod{params: resolved},
		&RedeemMethod{params: resolved},
		&SetNetworkMethod{params: resolved},
		&RemoveNetworkMethod{params: resolved},
		&SetNetworkMetadataMethod{params: resolved},
		&SetTokenPairMethod{params: resolved},
		&RemoveTokenPairMethod{params: resolved},
		&HaltMethod{params: resolved},
		&UnhaltMethod{params: resolved},
		&EmergencyMethod{params: resolved},
		&ChangeTssECDSAPubKeyMethod{params: resolved},
		&SetAllowKeyGenMethod{params: resolved},
		&SetOrchestratorInfoMethod{params: resolved},
		&SetBridgeMetadataMethod{params: resolved},
		&ChangeAdministratorMethod{params: resolved},
		&NominateGuardiansMethod{params: resolved},
		&ProposeAdministratorMethod{params: resolved},
	}
	methods := make(map[[4]byte]abi_common.EmbeddedMethod, len(list))
	for _, m := range list {
		methods[m.Selector()] = m
	}
	return &Contract{
		params:  resolved,
		methods: methods,
	}
}

func (*Contract) Address() types.Address { return types.BridgeContract }
func (*Contract) Name() string           { return "Bridge" }

func (c *Contract) GetMethod(selector [4]byte) (abi_common.EmbeddedMethod, bool) {
	m, ok := c.methods[selector]
	return m, ok
}
