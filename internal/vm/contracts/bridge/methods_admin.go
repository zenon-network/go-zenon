package bridge

import (
	"encoding/base64"
	"slices"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 6. SetNetwork / 7. RemoveNetwork / 8. SetNetworkMetadata (spec/07 §5.2 #6)
// -----------------------------------------------------------------------------

// SetNetworkParam holds the decoded arguments of Bridge.SetNetwork.
type SetNetworkParam struct {
	NetworkClass    uint32
	ChainId         uint32
	Name            string
	ContractAddress string
	Metadata        string
}

// SetNetworkMethod implements Bridge.SetNetwork (0xe4f0c639).
type SetNetworkMethod struct {
	params *common.ProtocolParams
}

func (*SetNetworkMethod) Name() string      { return "SetNetwork" }
func (*SetNetworkMethod) Selector() [4]byte { return SelectorSetNetwork }
func (*SetNetworkMethod) ABI() *abi.Method {
	m := ABI().Methods["SetNetwork"]
	return &m
}

func (*SetNetworkMethod) validateSend(block *nom.AccountBlock, repack bool) (SetNetworkParam, error) {
	var p SetNetworkParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "SetNetwork", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return p, vmerr.ErrInvalidTokenOrAmount
	}
	if len(p.Name) < 3 || len(p.Name) > 32 {
		return p, vmerr.ErrInvalidNetworkName
	}
	if p.NetworkClass < 1 || p.ChainId < 1 {
		return p, vmerr.ErrForbiddenParam
	}
	if !IsHexAddress(p.ContractAddress) {
		return p, vmerr.ErrInvalidContractAddress
	}
	if !IsJSON(p.Metadata) {
		return p, vmerr.ErrInvalidJsonContent
	}
	if repack {
		packed, err := ABI().PackMethod("SetNetwork", p.NetworkClass, p.ChainId, p.Name, p.ContractAddress, p.Metadata)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *SetNetworkMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *SetNetworkMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, err := m.validateSend(sendBlock, false)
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
	// Exact spec/07 §5.2 #6: SetNetwork resets TokenPairs = []!
	ni := &NetworkInfo{
		NetworkClass:    p.NetworkClass,
		Id:              p.ChainId,
		Name:            p.Name,
		ContractAddress: p.ContractAddress,
		Metadata:        p.Metadata,
		TokenPairs:      []TokenPair{},
	}
	if err := SaveNetworkInfo(ctx, ni); err != nil {
		return nil, err
	}
	return nil, nil
}

// NetworkIdParam holds (networkClass, chainId) for RemoveNetwork.
type NetworkIdParam struct {
	NetworkClass uint32
	ChainId      uint32
}

// RemoveNetworkMethod implements Bridge.RemoveNetwork (0x3d36aac1).
type RemoveNetworkMethod struct {
	params *common.ProtocolParams
}

func (*RemoveNetworkMethod) Name() string      { return "RemoveNetwork" }
func (*RemoveNetworkMethod) Selector() [4]byte { return SelectorRemoveNetwork }
func (*RemoveNetworkMethod) ABI() *abi.Method {
	m := ABI().Methods["RemoveNetwork"]
	return &m
}

func (*RemoveNetworkMethod) validateSend(block *nom.AccountBlock, repack bool) (NetworkIdParam, error) {
	var p NetworkIdParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "RemoveNetwork", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return p, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("RemoveNetwork", p.NetworkClass, p.ChainId)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *RemoveNetworkMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *RemoveNetworkMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, err := m.validateSend(sendBlock, false)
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
	if _, err := GetNetworkInfo(ctx, p.NetworkClass, p.ChainId); err != nil {
		return nil, err
	}
	if err := DeleteNetworkInfo(ctx, p.NetworkClass, p.ChainId); err != nil {
		return nil, err
	}
	return nil, nil
}

// SetNetworkMetadataParam holds arguments for Bridge.SetNetworkMetadata.
type SetNetworkMetadataParam struct {
	NetworkClass uint32
	ChainId      uint32
	Metadata     string
}

// SetNetworkMetadataMethod implements Bridge.SetNetworkMetadata (0xebea4402).
type SetNetworkMetadataMethod struct {
	params *common.ProtocolParams
}

func (*SetNetworkMetadataMethod) Name() string      { return "SetNetworkMetadata" }
func (*SetNetworkMetadataMethod) Selector() [4]byte { return SelectorSetNetworkMetadata }
func (*SetNetworkMetadataMethod) ABI() *abi.Method {
	m := ABI().Methods["SetNetworkMetadata"]
	return &m
}

func (*SetNetworkMetadataMethod) validateSend(block *nom.AccountBlock, repack bool) (SetNetworkMetadataParam, error) {
	var p SetNetworkMetadataParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "SetNetworkMetadata", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return p, vmerr.ErrInvalidTokenOrAmount
	}
	if !IsJSON(p.Metadata) {
		return p, vmerr.ErrInvalidJsonContent
	}
	if repack {
		packed, err := ABI().PackMethod("SetNetworkMetadata", p.NetworkClass, p.ChainId, p.Metadata)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *SetNetworkMetadataMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *SetNetworkMetadataMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, err := m.validateSend(sendBlock, false)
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
	ni, err := GetNetworkInfo(ctx, p.NetworkClass, p.ChainId)
	if err != nil {
		return nil, err
	}
	ni.Metadata = p.Metadata
	if err := SaveNetworkInfo(ctx, ni); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 9. SetTokenPair / 10. RemoveTokenPair (spec/07 §5.2 #7)
// -----------------------------------------------------------------------------

// SetTokenPairMethod implements Bridge.SetTokenPair (0xd5292476).
type SetTokenPairMethod struct {
	params *common.ProtocolParams
}

func (*SetTokenPairMethod) Name() string      { return "SetTokenPair" }
func (*SetTokenPairMethod) Selector() [4]byte { return SelectorSetTokenPair }
func (*SetTokenPairMethod) ABI() *abi.Method {
	m := ABI().Methods["SetTokenPair"]
	return &m
}

func (m *SetTokenPairMethod) validateSend(params *common.ProtocolParams, block *nom.AccountBlock, repack bool) (SetTokenPairParam, error) {
	var p SetTokenPairParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "SetTokenPair", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return p, vmerr.ErrInvalidTokenOrAmount
	}
	if p.Owned && (p.TokenStandard == types.ZnnTokenStandard || p.TokenStandard == types.QsrTokenStandard) {
		return p, vmerr.ErrForbiddenParam
	}
	if !IsHexAddress(p.TokenAddress) {
		return p, vmerr.ErrForbiddenParam
	}
	if p.TokenStandard == types.ZeroTokenStandard {
		return p, vmerr.ErrForbiddenParam
	}
	bpsDenom := abi_common.ResolveParams(params).Config().BasisPointsDenominator
	if uint64(p.FeePercentage) > bpsDenom || p.RedeemDelay == 0 {
		return p, vmerr.ErrForbiddenParam
	}
	if !IsJSON(p.Metadata) {
		return p, vmerr.ErrInvalidJsonContent
	}
	if repack {
		packed, err := ABI().PackMethod(
			"SetTokenPair",
			p.NetworkClass,
			p.ChainId,
			p.TokenStandard,
			p.TokenAddress,
			p.Bridgeable,
			p.Redeemable,
			p.Owned,
			p.MinAmount,
			p.FeePercentage,
			p.RedeemDelay,
			p.Metadata,
		)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *SetTokenPairMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(m.params, block, true)
	return err
}

func (m *SetTokenPairMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	p, err := m.validateSend(params, sendBlock, false)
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
	// Verify network existence BEFORE starting/writing [0x87] time challenge (P5-05).
	ni, err := GetNetworkInfo(ctx, p.NetworkClass, p.ChainId)
	if err != nil {
		return nil, err
	}
	si, err := abi_common.GetSecurityInfo(ctx)
	if err != nil {
		return nil, err
	}
	started, err := abi_common.TimeChallenge(ctx, "SetTokenPair", p.Hash(), si.SoftDelay)
	if err != nil {
		return nil, err
	}
	if started {
		return nil, nil
	}
	lowerAddr := strings.ToLower(p.TokenAddress)
	ztsIdx := -1
	addrIdx := -1
	for i := range ni.TokenPairs {
		if ni.TokenPairs[i].TokenStandard == p.TokenStandard {
			ztsIdx = i
		}
		if ni.TokenPairs[i].TokenAddress == lowerAddr {
			addrIdx = i
		}
	}
	// Exact spec/07 §5.2 #7: forbid bridging two distinct existing token pairs!
	if ztsIdx >= 0 && addrIdx >= 0 && ztsIdx != addrIdx {
		return nil, vmerr.ErrForbiddenParam
	}

	updated := TokenPair{
		TokenStandard: p.TokenStandard,
		TokenAddress:  lowerAddr,
		Bridgeable:    p.Bridgeable,
		Redeemable:    p.Redeemable,
		Owned:         p.Owned,
		MinAmount:     p.MinAmount,
		FeePercentage: p.FeePercentage,
		RedeemDelay:   p.RedeemDelay,
		Metadata:      p.Metadata,
	}
	switch {
	case ztsIdx >= 0:
		ni.TokenPairs[ztsIdx] = updated
	case addrIdx >= 0:
		ni.TokenPairs[addrIdx] = updated
	default:
		ni.TokenPairs = append(ni.TokenPairs, updated)
	}
	if err := SaveNetworkInfo(ctx, ni); err != nil {
		return nil, err
	}
	return nil, nil
}

// RemoveTokenPairParam holds arguments for Bridge.RemoveTokenPair.
type RemoveTokenPairParam struct {
	NetworkClass  uint32
	ChainId       uint32
	TokenStandard types.ZenonTokenStandard
	TokenAddress  string
}

// RemoveTokenPairMethod implements Bridge.RemoveTokenPair (0xb497bf39).
type RemoveTokenPairMethod struct {
	params *common.ProtocolParams
}

func (*RemoveTokenPairMethod) Name() string      { return "RemoveTokenPair" }
func (*RemoveTokenPairMethod) Selector() [4]byte { return SelectorRemoveTokenPair }
func (*RemoveTokenPairMethod) ABI() *abi.Method {
	m := ABI().Methods["RemoveTokenPair"]
	return &m
}

func (*RemoveTokenPairMethod) validateSend(block *nom.AccountBlock, repack bool) (RemoveTokenPairParam, error) {
	var p RemoveTokenPairParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "RemoveTokenPair", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return p, vmerr.ErrInvalidTokenOrAmount
	}
	// Match go-zenon RemoveTokenPairMethod.ValidateSendBlock: only TokenAddress
	// hex format is checked on send admission; ZeroTokenStandard is accepted on
	// send (unlike SetTokenPair) and handled on the receive path (issue #151).
	if !IsHexAddress(p.TokenAddress) {
		return p, vmerr.ErrForbiddenParam
	}
	if repack {
		packed, err := ABI().PackMethod("RemoveTokenPair", p.NetworkClass, p.ChainId, p.TokenStandard, p.TokenAddress)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *RemoveTokenPairMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *RemoveTokenPairMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	if abi_common.IsConsensusHardeningEnforced(ctx) && p.TokenStandard == types.ZeroTokenStandard {
		return nil, vmerr.ErrForbiddenParam
	}
	bi, err := GetBridgeInfo(ctx)
	if err != nil {
		return nil, err
	}
	if bi.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	ni, err := GetNetworkInfo(ctx, p.NetworkClass, p.ChainId)
	if err != nil {
		return nil, err
	}
	// Exact spec/07 §5.2 #7: case-sensitive match against stored lowercased hex!
	found := -1
	for i := range ni.TokenPairs {
		if ni.TokenPairs[i].TokenStandard == p.TokenStandard &&
			ni.TokenPairs[i].TokenAddress == p.TokenAddress {
			found = i
			break
		}
	}
	if found < 0 {
		return nil, vmerr.ErrTokenNotFound
	}
	ni.TokenPairs = append(ni.TokenPairs[:found], ni.TokenPairs[found+1:]...)
	if err := SaveNetworkInfo(ctx, ni); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 11. Halt / 12. Unhalt / 13. Emergency (spec/07 §5.2 #8)
// -----------------------------------------------------------------------------

// HaltMethod implements Bridge.Halt (0x72334d21).
type HaltMethod struct {
	params *common.ProtocolParams
}

func (*HaltMethod) Name() string      { return "Halt" }
func (*HaltMethod) Selector() [4]byte { return SelectorHalt }
func (*HaltMethod) ABI() *abi.Method {
	m := ABI().Methods["Halt"]
	return &m
}

func (*HaltMethod) validateSend(block *nom.AccountBlock, repack bool) (string, error) {
	if block == nil {
		return "", vmerr.ErrInvalidArguments
	}
	var sig string
	if err := ABI().UnpackMethod(&sig, "Halt", block.Data); err != nil {
		return "", vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return "", vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("Halt", sig)
		if err != nil {
			return "", err
		}
		block.Data = packed
	}
	return sig, nil
}

func (m *HaltMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *HaltMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	sig, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	bi, err := GetBridgeInfo(ctx)
	if err != nil {
		return nil, err
	}
	if bi.Halted {
		return nil, vmerr.ErrBridgeHalted
	}
	if sendBlock.Address != bi.Administrator {
		msgHash, err := HaltMessageHash(resolveChainID(ctx, m.params), bi.TssNonce)
		if err != nil {
			return nil, err
		}
		if err := verifyTSSSignatureDecompressedB64(bi.DecompressedTssECDSAPubKey, sig, msgHash); err != nil {
			return nil, err
		}
		bi.TssNonce++
	}
	bi.Halted = true
	if err := SaveBridgeInfo(ctx, bi); err != nil {
		return nil, err
	}
	return nil, nil
}

// UnhaltMethod implements Bridge.Unhalt (0x3a16f20e).
type UnhaltMethod struct {
	params *common.ProtocolParams
}

func (*UnhaltMethod) Name() string      { return "Unhalt" }
func (*UnhaltMethod) Selector() [4]byte { return SelectorUnhalt }
func (*UnhaltMethod) ABI() *abi.Method {
	m := ABI().Methods["Unhalt"]
	return &m
}

func (*UnhaltMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("Unhalt", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		sel := SelectorUnhalt
		block.Data = sel[:]
	}
	return nil
}

func (m *UnhaltMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m *UnhaltMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	bi, err := GetBridgeInfo(ctx)
	if err != nil {
		return nil, err
	}
	if !bi.Halted {
		return nil, vmerr.ErrBridgeNotHalted
	}
	if bi.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	bi.Halted = false
	bi.UnhaltedAt = frontier.Height
	if err := SaveBridgeInfo(ctx, bi); err != nil {
		return nil, err
	}
	return nil, nil
}

// EmergencyMethod implements Bridge.Emergency (0xfa4ba15f).
type EmergencyMethod struct {
	params *common.ProtocolParams
}

func (*EmergencyMethod) Name() string      { return "Emergency" }
func (*EmergencyMethod) Selector() [4]byte { return SelectorEmergency }
func (*EmergencyMethod) ABI() *abi.Method {
	m := ABI().Methods["Emergency"]
	return &m
}

func (*EmergencyMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("Emergency", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		sel := SelectorEmergency
		block.Data = sel[:]
	}
	return nil
}

func (m *EmergencyMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m *EmergencyMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	if _, err := abi_common.CheckSecurityInitialized(ctx); err != nil {
		return nil, err
	}
	bi, err := GetBridgeInfo(ctx)
	if err != nil {
		return nil, err
	}
	if bi.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	bi.Administrator = types.ZeroAddress
	bi.CompressedTssECDSAPubKey = ""
	bi.DecompressedTssECDSAPubKey = ""
	bi.Halted = true
	if err := SaveBridgeInfo(ctx, bi); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 14. ChangeTssECDSAPubKey (0x15a0c641, PR #347, spec/07 §5.2 #9)
// -----------------------------------------------------------------------------

// ChangeTssParam holds the decoded arguments of Bridge.ChangeTssECDSAPubKey.
type ChangeTssParam struct {
	PubKey             string
	OldPubKeySignature string
	NewPubKeySignature string
}

// ChangeTssECDSAPubKeyMethod implements Bridge.ChangeTssECDSAPubKey (0x15a0c641).
type ChangeTssECDSAPubKeyMethod struct {
	params *common.ProtocolParams
}

func (*ChangeTssECDSAPubKeyMethod) Name() string      { return "ChangeTssECDSAPubKey" }
func (*ChangeTssECDSAPubKeyMethod) Selector() [4]byte { return SelectorChangeTssECDSAPubKey }
func (*ChangeTssECDSAPubKeyMethod) ABI() *abi.Method {
	m := ABI().Methods["ChangeTssECDSAPubKey"]
	return &m
}

func (*ChangeTssECDSAPubKeyMethod) validateSend(block *nom.AccountBlock, repack bool) (ChangeTssParam, []byte, error) {
	var p ChangeTssParam
	if block == nil {
		return p, nil, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "ChangeTssECDSAPubKey", block.Data); err != nil {
		return p, nil, vmerr.ErrUnpackError
	}
	pubBytes, err := base64.StdEncoding.DecodeString(p.PubKey)
	if err != nil {
		return p, nil, vmerr.ErrInvalidB64Decode
	}
	if len(pubBytes) != 33 {
		return p, nil, vmerr.ErrInvalidCompressedECDSAPubKeyLength
	}
	if !block.Amount.IsZero() {
		return p, nil, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("ChangeTssECDSAPubKey", p.PubKey, p.OldPubKeySignature, p.NewPubKeySignature)
		if err != nil {
			return p, nil, err
		}
		block.Data = packed
	}
	return p, pubBytes, nil
}

func (m *ChangeTssECDSAPubKeyMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, _, err := m.validateSend(block, true)
	return err
}

func (m *ChangeTssECDSAPubKeyMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, pubBytes, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	// Exact spec/07 §5.2 #9 (PR #347): curve validation BEFORE security & orchestrator checks!
	d65, err := crypto.DecompressPubkey(pubBytes)
	if err != nil {
		return nil, vmerr.ErrInvalidCompressedECDSAPubKey
	}
	si, err := abi_common.CheckSecurityInitialized(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := CheckOrchestratorInfoInitialized(ctx); err != nil {
		return nil, err
	}

	var dPubKeyBytes []byte
	if ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, m.params)) {
		// Post-DP: 65-byte zero-padded [0x04] || LeftPad32(X) || LeftPad32(Y).
		dPubKeyBytes = d65[:]
	} else {
		// Pre-DP: minimal big-endian [0x04] || MinimalBE(X) || MinimalBE(Y).
		dPubKeyBytes, err = crypto.DecompressPubkeyLegacyMinimal(pubBytes)
		if err != nil {
			return nil, vmerr.ErrInvalidCompressedECDSAPubKey
		}
	}

	bi, err := GetBridgeInfo(ctx)
	if err != nil {
		return nil, err
	}
	if sendBlock.Address == bi.Administrator {
		paramsHash := types.Hash(crypto.SHA3256(dPubKeyBytes))
		started, err := abi_common.TimeChallenge(ctx, "ChangeTssECDSAPubKey", paramsHash, si.SoftDelay)
		if err != nil {
			return nil, err
		}
		if started {
			return nil, nil
		}
	} else {
		if !bi.AllowKeyGen {
			return nil, vmerr.ErrNotAllowedToChangeTss
		}
		msgHash, err := ChangeTssMessageHash(resolveChainID(ctx, m.params), bi.TssNonce, pubBytes)
		if err != nil {
			return nil, err
		}
		// Never skip old-key check even when no TSS key is installed; verify
		// strictly against stored 65-byte DecompressedTssECDSAPubKey and
		// strict 65-byte dPubKeyBytes (P5-03).
		if err := verifyTSSSignatureDecompressedB64(bi.DecompressedTssECDSAPubKey, p.OldPubKeySignature, msgHash); err != nil {
			return nil, err
		}
		if err := verifyTSSSignatureDecompressed(dPubKeyBytes, p.NewPubKeySignature, msgHash); err != nil {
			return nil, err
		}
		bi.TssNonce++
	}

	bi.CompressedTssECDSAPubKey = p.PubKey
	bi.DecompressedTssECDSAPubKey = base64.StdEncoding.EncodeToString(dPubKeyBytes)
	bi.AllowKeyGen = false
	if err := SaveBridgeInfo(ctx, bi); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 15. SetAllowKeyGen / 16. SetOrchestratorInfo / 17. SetBridgeMetadata (#10)
// -----------------------------------------------------------------------------

// SetAllowKeyGenMethod implements Bridge.SetAllowKeyGen (0x4b9b3ecb).
type SetAllowKeyGenMethod struct {
	params *common.ProtocolParams
}

func (*SetAllowKeyGenMethod) Name() string      { return "SetAllowKeyGen" }
func (*SetAllowKeyGenMethod) Selector() [4]byte { return SelectorSetAllowKeyGen }
func (*SetAllowKeyGenMethod) ABI() *abi.Method {
	m := ABI().Methods["SetAllowKeyGen"]
	return &m
}

func (*SetAllowKeyGenMethod) validateSend(block *nom.AccountBlock, repack bool) (bool, error) {
	if block == nil {
		return false, vmerr.ErrInvalidArguments
	}
	var allow bool
	if err := ABI().UnpackMethod(&allow, "SetAllowKeyGen", block.Data); err != nil {
		return false, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return false, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("SetAllowKeyGen", allow)
		if err != nil {
			return false, err
		}
		block.Data = packed
	}
	return allow, nil
}

func (m *SetAllowKeyGenMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *SetAllowKeyGenMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	allow, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrBridgeHalted
	}
	bi, err := GetBridgeInfo(ctx)
	if err != nil {
		return nil, err
	}
	// Exact check order (P5-11, P5-14): security initialized -> halt/unhalt window ->
	// orchestrator info initialized -> administrator.
	if _, err := abi_common.CheckSecurityInitialized(ctx); err != nil {
		return nil, err
	}
	if bi.Halted ||
		frontier.Height <= bi.UnhaltedAt ||
		frontier.Height-bi.UnhaltedAt <= bi.UnhaltDurationInMomentums {
		return nil, vmerr.ErrBridgeHalted
	}
	oi, err := CheckOrchestratorInfoInitialized(ctx)
	if err != nil {
		return nil, err
	}
	if bi.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}

	bi.AllowKeyGen = allow
	if err := SaveBridgeInfo(ctx, bi); err != nil {
		return nil, err
	}
	if allow {
		oi.AllowKeyGenHeight = frontier.Height
		if err := SaveOrchestratorInfo(ctx, oi); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// SetOrchestratorInfoParam holds arguments for Bridge.SetOrchestratorInfo.
type SetOrchestratorInfoParam struct {
	WindowSize              uint64
	KeyGenThreshold         uint32
	ConfirmationsToFinality uint32
	EstimatedMomentumTime   uint32
}

// SetOrchestratorInfoMethod implements Bridge.SetOrchestratorInfo (0xeed69856).
type SetOrchestratorInfoMethod struct {
	params *common.ProtocolParams
}

func (*SetOrchestratorInfoMethod) Name() string      { return "SetOrchestratorInfo" }
func (*SetOrchestratorInfoMethod) Selector() [4]byte { return SelectorSetOrchestratorInfo }
func (*SetOrchestratorInfoMethod) ABI() *abi.Method {
	m := ABI().Methods["SetOrchestratorInfo"]
	return &m
}

func (*SetOrchestratorInfoMethod) validateSend(block *nom.AccountBlock, repack bool) (SetOrchestratorInfoParam, error) {
	var p SetOrchestratorInfoParam
	if block == nil {
		return p, vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackMethod(&p, "SetOrchestratorInfo", block.Data); err != nil {
		return p, vmerr.ErrUnpackError
	}
	if p.WindowSize == 0 ||
		p.KeyGenThreshold == 0 ||
		p.ConfirmationsToFinality == 0 ||
		p.EstimatedMomentumTime == 0 {
		return p, vmerr.ErrForbiddenParam
	}
	if !block.Amount.IsZero() {
		return p, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod(
			"SetOrchestratorInfo",
			p.WindowSize,
			p.KeyGenThreshold,
			p.ConfirmationsToFinality,
			p.EstimatedMomentumTime,
		)
		if err != nil {
			return p, err
		}
		block.Data = packed
	}
	return p, nil
}

func (m *SetOrchestratorInfoMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *SetOrchestratorInfoMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	p, err := m.validateSend(sendBlock, false)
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
	oi, err := GetOrchestratorInfo(ctx)
	if err != nil {
		return nil, err
	}
	oi.WindowSize = p.WindowSize
	oi.KeyGenThreshold = p.KeyGenThreshold
	oi.ConfirmationsToFinality = p.ConfirmationsToFinality
	oi.EstimatedMomentumTime = p.EstimatedMomentumTime
	if err := SaveOrchestratorInfo(ctx, oi); err != nil {
		return nil, err
	}
	return nil, nil
}

// SetBridgeMetadataMethod implements Bridge.SetBridgeMetadata (0x96be29e3).
type SetBridgeMetadataMethod struct {
	params *common.ProtocolParams
}

func (*SetBridgeMetadataMethod) Name() string      { return "SetBridgeMetadata" }
func (*SetBridgeMetadataMethod) Selector() [4]byte { return SelectorSetBridgeMetadata }
func (*SetBridgeMetadataMethod) ABI() *abi.Method {
	m := ABI().Methods["SetBridgeMetadata"]
	return &m
}

func (*SetBridgeMetadataMethod) validateSend(block *nom.AccountBlock, repack bool) (string, error) {
	if block == nil {
		return "", vmerr.ErrInvalidArguments
	}
	var metadata string
	if err := ABI().UnpackMethod(&metadata, "SetBridgeMetadata", block.Data); err != nil {
		return "", vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return "", vmerr.ErrInvalidTokenOrAmount
	}
	if !IsJSON(metadata) {
		return "", vmerr.ErrInvalidJsonContent
	}
	if repack {
		packed, err := ABI().PackMethod("SetBridgeMetadata", metadata)
		if err != nil {
			return "", err
		}
		block.Data = packed
	}
	return metadata, nil
}

func (m *SetBridgeMetadataMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *SetBridgeMetadataMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	metadata, err := m.validateSend(sendBlock, false)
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
	bi.Metadata = metadata
	if err := SaveBridgeInfo(ctx, bi); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 18. ChangeAdministrator / 19. NominateGuardians / 20. ProposeAdministrator
// -----------------------------------------------------------------------------

// ChangeAdministratorMethod implements Bridge.ChangeAdministrator (0x4f6bef7c).
type ChangeAdministratorMethod struct {
	params *common.ProtocolParams
}

func (*ChangeAdministratorMethod) Name() string      { return "ChangeAdministrator" }
func (*ChangeAdministratorMethod) Selector() [4]byte { return SelectorChangeAdministrator }
func (*ChangeAdministratorMethod) ABI() *abi.Method {
	m := ABI().Methods["ChangeAdministrator"]
	return &m
}

func (*ChangeAdministratorMethod) validateSend(block *nom.AccountBlock, repack bool) (types.Address, error) {
	if block == nil {
		return types.ZeroAddress, vmerr.ErrInvalidArguments
	}
	var admin types.Address
	if err := ABI().UnpackMethod(&admin, "ChangeAdministrator", block.Data); err != nil {
		return types.ZeroAddress, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return types.ZeroAddress, vmerr.ErrInvalidTokenOrAmount
	}
	if admin == types.ZeroAddress {
		return types.ZeroAddress, vmerr.ErrForbiddenParam
	}
	if repack {
		packed, err := ABI().PackMethod("ChangeAdministrator", admin)
		if err != nil {
			return types.ZeroAddress, err
		}
		block.Data = packed
	}
	return admin, nil
}

func (m *ChangeAdministratorMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *ChangeAdministratorMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	admin, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	// Exact spec/07 §5.2 #11: admin check BEFORE CheckSecurityInitialized!
	bi, err := GetBridgeInfo(ctx)
	if err != nil {
		return nil, err
	}
	if bi.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	si, err := abi_common.CheckSecurityInitialized(ctx)
	if err != nil {
		return nil, err
	}
	paramsHash := types.Hash(crypto.SHA3256(admin[:]))
	started, err := abi_common.TimeChallenge(ctx, "ChangeAdministrator", paramsHash, si.AdministratorDelay)
	if err != nil {
		return nil, err
	}
	if started {
		return nil, nil
	}
	bi.Administrator = admin
	if err := SaveBridgeInfo(ctx, bi); err != nil {
		return nil, err
	}
	return nil, nil
}

// NominateGuardiansMethod implements Bridge.NominateGuardians (0x688ac608).
type NominateGuardiansMethod struct {
	params *common.ProtocolParams
}

func (*NominateGuardiansMethod) Name() string      { return "NominateGuardians" }
func (*NominateGuardiansMethod) Selector() [4]byte { return SelectorNominateGuardians }
func (*NominateGuardiansMethod) ABI() *abi.Method {
	m := ABI().Methods["NominateGuardians"]
	return &m
}

func (m *NominateGuardiansMethod) validateSend(params *common.ProtocolParams, block *nom.AccountBlock, repack bool) ([]types.Address, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	var guardians []types.Address
	if err := ABI().UnpackMethod(&guardians, "NominateGuardians", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	minG := abi_common.ResolveParams(params).Config().MinGuardians
	if len(guardians) < minG {
		return nil, vmerr.ErrInvalidGuardians
	}
	for _, g := range guardians {
		if g == types.ZeroAddress {
			return nil, vmerr.ErrForbiddenParam
		}
	}
	if repack {
		packed, err := ABI().PackMethod("NominateGuardians", guardians)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return guardians, nil
}

func (m *NominateGuardiansMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(m.params, block, true)
	return err
}

func (m *NominateGuardiansMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	guardians, err := m.validateSend(params, sendBlock, false)
	if err != nil {
		return nil, err
	}
	if ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, params)) {
		cfg := abi_common.ResolveParams(params).Config()
		if len(guardians) < cfg.MinGuardians || len(guardians) > cfg.MaxGuardiansPostDP {
			return nil, vmerr.ErrInvalidGuardians
		}
		seen := make(map[types.Address]struct{}, len(guardians))
		for _, g := range guardians {
			if _, dup := seen[g]; dup {
				return nil, vmerr.ErrInvalidGuardians
			}
			seen[g] = struct{}{}
		}
	}
	bi, err := GetBridgeInfo(ctx)
	if err != nil {
		return nil, err
	}
	if bi.Administrator != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}

	// Exact spec/07 §5.2 #12: sort ascending by Bech32 addr.String().
	sorted := append([]types.Address(nil), guardians...)
	slices.SortFunc(sorted, func(a, b types.Address) int {
		return strings.Compare(a.String(), b.String())
	})
	concat := make([]byte, 0, len(sorted)*types.AddressSize)
	for _, g := range sorted {
		concat = append(concat, g[:]...)
	}
	paramsHash := types.Hash(crypto.SHA3256(concat))

	si, err := abi_common.GetSecurityInfo(ctx)
	if err != nil {
		return nil, err
	}
	started, err := abi_common.TimeChallenge(ctx, "NominateGuardians", paramsHash, si.AdministratorDelay)
	if err != nil {
		return nil, err
	}
	if started {
		return nil, nil
	}

	si.Guardians = sorted
	si.GuardiansVotes = make([]types.Address, len(sorted))
	if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
		return nil, err
	}
	return nil, nil
}

// ProposeAdministratorMethod implements Bridge.ProposeAdministrator (0x1ca313bd).
type ProposeAdministratorMethod struct {
	params *common.ProtocolParams
}

func (*ProposeAdministratorMethod) Name() string      { return "ProposeAdministrator" }
func (*ProposeAdministratorMethod) Selector() [4]byte { return SelectorProposeAdministrator }
func (*ProposeAdministratorMethod) ABI() *abi.Method {
	m := ABI().Methods["ProposeAdministrator"]
	return &m
}

func (*ProposeAdministratorMethod) validateSend(block *nom.AccountBlock, repack bool) (types.Address, error) {
	if block == nil {
		return types.ZeroAddress, vmerr.ErrInvalidArguments
	}
	var proposed types.Address
	if err := ABI().UnpackMethod(&proposed, "ProposeAdministrator", block.Data); err != nil {
		return types.ZeroAddress, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return types.ZeroAddress, vmerr.ErrInvalidTokenOrAmount
	}
	if proposed == types.ZeroAddress {
		return types.ZeroAddress, vmerr.ErrForbiddenParam
	}
	if repack {
		packed, err := ABI().PackMethod("ProposeAdministrator", proposed)
		if err != nil {
			return types.ZeroAddress, err
		}
		block.Data = packed
	}
	return proposed, nil
}

func (m *ProposeAdministratorMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *ProposeAdministratorMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	proposed, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	bi, err := GetBridgeInfo(ctx)
	if err != nil {
		return nil, err
	}
	if bi.Administrator != types.ZeroAddress {
		return nil, vmerr.ErrNotEmergency
	}
	si, err := abi_common.GetSecurityInfo(ctx)
	if err != nil {
		return nil, err
	}
	// First matching guardian slot (spec/07 §5.2 #13).
	slot := -1
	for i, g := range si.Guardians {
		if g == sendBlock.Address {
			slot = i
			break
		}
	}
	if slot < 0 {
		return nil, vmerr.ErrNotGuardian
	}
	if len(si.GuardiansVotes) < len(si.Guardians) {
		grown := make([]types.Address, len(si.Guardians))
		copy(grown, si.GuardiansVotes)
		si.GuardiansVotes = grown
	}
	si.GuardiansVotes[slot] = proposed

	// Strict majority votes > len(Guardians)/2: uint8 threshold & counter pre-DP, int post-DP!
	var elected *types.Address
	if ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, m.params)) {
		votes := make(map[types.Address]int, len(si.GuardiansVotes))
		threshold := len(si.Guardians) / 2
		for _, vote := range si.GuardiansVotes {
			if !vote.IsZero() {
				votes[vote]++
				if votes[vote] > threshold {
					v := vote
					elected = &v
					break
				}
			}
		}
	} else {
		votes := make(map[types.Address]uint8, len(si.GuardiansVotes))
		threshold := uint8(len(si.Guardians) / 2)
		for _, vote := range si.GuardiansVotes {
			if !vote.IsZero() {
				votes[vote]++
				if votes[vote] > threshold {
					v := vote
					elected = &v
					break
				}
			}
		}
	}

	if elected != nil {
		bi.Administrator = *elected
		if err := SaveBridgeInfo(ctx, bi); err != nil {
			return nil, err
		}
		si.GuardiansVotes = make([]types.Address, len(si.Guardians))
	}
	if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
		return nil, err
	}
	return nil, nil
}
