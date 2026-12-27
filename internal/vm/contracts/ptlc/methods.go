package ptlc

import (
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// PtlcContract & All 6 Methods (spec/07 §4)
// -----------------------------------------------------------------------------

// Contract is an immutable instance of PtlcContract exposing all 6 methods.
type Contract struct {
	methods map[[4]byte]abi_common.EmbeddedMethod
}

// NewContract constructs an immutable PtlcContract instance configured with params.
func NewContract(params *common.ProtocolParams) *Contract {
	p := abi_common.ResolveParams(params)
	list := []abi_common.EmbeddedMethod{
		&CreateMethod{},
		&CreateWithReclaimLockMethod{},
		&UnlockMethod{params: p},
		&ProxyUnlockMethod{params: p},
		&ReclaimMethod{},
		&ReclaimWithSignatureMethod{params: p},
	}
	methods := make(map[[4]byte]abi_common.EmbeddedMethod, len(list))
	for _, m := range list {
		methods[m.Selector()] = m
	}
	return &Contract{methods: methods}
}

func (*Contract) Address() types.Address {
	return types.PtlcContract
}

func (c *Contract) GetMethod(selector [4]byte) (abi_common.EmbeddedMethod, bool) {
	m, ok := c.methods[selector]
	return m, ok
}

// CreateMethod implements Ptlc.Create(int64,uint8,bytes,address) (0x22cec8ee).
type CreateMethod struct{}

func (*CreateMethod) Name() string      { return "Create" }
func (*CreateMethod) Selector() [4]byte { return SelectorCreate }
func (*CreateMethod) ABI() *abi.Method {
	m := ABI().Methods["Create"]
	return &m
}

func (*CreateMethod) validateSend(block *nom.AccountBlock, repack bool) (*CreateParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &CreateParam{}
	if err := ABI().UnpackMethod(param, "Create", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if err := ValidatePointLock(param.PointType, param.PointLock, true); err != nil {
		return nil, err
	}
	if err := validateCreateDestination(param.PointType, param.Destination); err != nil {
		return nil, err
	}
	if block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod(
			"Create",
			param.ExpirationTime,
			param.PointType,
			param.PointLock,
			param.Destination,
		)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *CreateMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *CreateMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	param, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	now := int64(frontier.TimestampUnix)
	if now >= param.ExpirationTime {
		return nil, vmerr.ErrInvalidExpirationTime
	}

	info := &PtlcInfo{
		Id:             sendBlock.Hash,
		TimeLocked:     sendBlock.Address,
		TokenStandard:  sendBlock.TokenStandard,
		Amount:         sendBlock.Amount,
		ExpirationTime: param.ExpirationTime,
		PointType:      param.PointType,
		PointLock:      append([]byte(nil), param.PointLock...),
		Destination:    param.Destination,
	}
	if err := SavePtlcInfo(ctx, info); err != nil {
		return nil, err
	}
	return nil, nil
}

// CreateWithReclaimLockMethod implements Ptlc.CreateWithReclaimLock(...) (0x589d760a).
type CreateWithReclaimLockMethod struct{}

func (*CreateWithReclaimLockMethod) Name() string      { return "CreateWithReclaimLock" }
func (*CreateWithReclaimLockMethod) Selector() [4]byte { return SelectorCreateWithReclaimLock }
func (*CreateWithReclaimLockMethod) ABI() *abi.Method {
	m := ABI().Methods["CreateWithReclaimLock"]
	return &m
}

func (*CreateWithReclaimLockMethod) validateSend(block *nom.AccountBlock, repack bool) (*CreateWithReclaimLockParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &CreateWithReclaimLockParam{}
	if err := ABI().UnpackMethod(param, "CreateWithReclaimLock", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if err := ValidatePointLock(param.PointType, param.PointLock, true); err != nil {
		return nil, err
	}
	if err := validateCreateDestination(param.PointType, param.Destination); err != nil {
		return nil, err
	}
	// Secp256k1Point is FORBIDDEN as a reclaim lock (allowSecp256k1 = false -> ErrInvalidPointType).
	if err := ValidatePointLock(param.ReclaimPointType, param.ReclaimPointLock, false); err != nil {
		return nil, err
	}
	if block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod(
			"CreateWithReclaimLock",
			param.ExpirationTime,
			param.PointType,
			param.PointLock,
			param.Destination,
			param.ReclaimPointType,
			param.ReclaimPointLock,
		)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *CreateWithReclaimLockMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *CreateWithReclaimLockMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	param, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	now := int64(frontier.TimestampUnix)
	if now >= param.ExpirationTime {
		return nil, vmerr.ErrInvalidExpirationTime
	}

	info := &PtlcInfo{
		Id:             sendBlock.Hash,
		TimeLocked:     sendBlock.Address,
		TokenStandard:  sendBlock.TokenStandard,
		Amount:         sendBlock.Amount,
		ExpirationTime: param.ExpirationTime,
		PointType:      param.PointType,
		PointLock:      append([]byte(nil), param.PointLock...),
		Destination:    param.Destination,
	}
	if err := SavePtlcInfo(ctx, info); err != nil {
		return nil, err
	}
	rl := &PtlcReclaimLock{
		Id:        sendBlock.Hash,
		PointType: param.ReclaimPointType,
		PointLock: append([]byte(nil), param.ReclaimPointLock...),
	}
	if err := SavePtlcReclaimLock(ctx, rl); err != nil {
		return nil, err
	}
	return nil, nil
}

// receiveUnlock executes the shared Unlock / ProxyUnlock receive path (spec/07 §4).
func receiveUnlock(
	ctx abi_common.VmContext,
	fallbackParams *common.ProtocolParams,
	sendBlock *nom.AccountBlock,
	id types.Hash,
	dest types.Address,
	signature []byte,
) ([]*nom.AccountBlock, error) {
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}

	entry, err := GetPtlcInfo(ctx, id)
	if err != nil {
		return nil, err
	}
	if !IsPayableDestination(dest) {
		return nil, vmerr.ErrInvalidDestination
	}
	if entry.Destination != types.ZeroAddress && dest != entry.Destination {
		return nil, vmerr.ErrPermissionDenied
	}
	now := int64(frontier.TimestampUnix)
	if now >= entry.ExpirationTime {
		return nil, vmerr.ErrExpired
	}

	chainID := resolveChainID(ctx, fallbackParams, sendBlock)
	msg32 := UnlockMessageHash(chainID, entry.PointType, id, dest)
	if err := VerifyWitnessWithMode(entry.PointType, entry.PointLock, msg32, signature, abi_common.IsConsensusHardeningEnforced(ctx)); err != nil {
		return nil, err
	}

	if err := DeletePtlcInfo(ctx, id); err != nil {
		return nil, err
	}
	// Delete [0x02] || id ONLY if present so absent reclaim locks do not emit spurious tombstones.
	if _, hasReclaim, err := GetPtlcReclaimLock(ctx, id); err != nil {
		return nil, err
	} else if hasReclaim {
		if err := DeletePtlcReclaimLock(ctx, id); err != nil {
			return nil, err
		}
	}

	blk := ctx.EmitContractSend(dest, entry.TokenStandard, entry.Amount, nil)
	return []*nom.AccountBlock{blk}, nil
}

// UnlockMethod implements Ptlc.Unlock(hash,bytes) (0xd33791d3).
type UnlockMethod struct {
	params *common.ProtocolParams
}

func (*UnlockMethod) Name() string      { return "Unlock" }
func (*UnlockMethod) Selector() [4]byte { return SelectorUnlock }
func (*UnlockMethod) ABI() *abi.Method {
	m := ABI().Methods["Unlock"]
	return &m
}

func (*UnlockMethod) validateSend(block *nom.AccountBlock, repack bool) (*UnlockParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &UnlockParam{}
	if err := ABI().UnpackMethod(param, "Unlock", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if len(param.Signature) != 32 && len(param.Signature) != 64 {
		return nil, vmerr.ErrInvalidPointSignature
	}
	if repack {
		packed, err := ABI().PackMethod("Unlock", param.Id, param.Signature)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *UnlockMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *UnlockMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	param, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	return receiveUnlock(ctx, m.params, sendBlock, param.Id, sendBlock.Address, param.Signature)
}

// ProxyUnlockMethod implements Ptlc.ProxyUnlock(hash,address,bytes) (0x8bffc216).
type ProxyUnlockMethod struct {
	params *common.ProtocolParams
}

func (*ProxyUnlockMethod) Name() string      { return "ProxyUnlock" }
func (*ProxyUnlockMethod) Selector() [4]byte { return SelectorProxyUnlock }
func (*ProxyUnlockMethod) ABI() *abi.Method {
	m := ABI().Methods["ProxyUnlock"]
	return &m
}

func (*ProxyUnlockMethod) validateSend(block *nom.AccountBlock, repack bool) (*ProxyUnlockParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &ProxyUnlockParam{}
	if err := ABI().UnpackMethod(param, "ProxyUnlock", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if !IsPayableDestination(param.Destination) {
		return nil, vmerr.ErrInvalidDestination
	}
	if len(param.Signature) != 32 && len(param.Signature) != 64 {
		return nil, vmerr.ErrInvalidPointSignature
	}
	if repack {
		packed, err := ABI().PackMethod("ProxyUnlock", param.Id, param.Destination, param.Signature)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *ProxyUnlockMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *ProxyUnlockMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	param, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	return receiveUnlock(ctx, m.params, sendBlock, param.Id, param.Destination, param.Signature)
}

// ReclaimMethod implements Ptlc.Reclaim(hash) (0x7e003c8d).
type ReclaimMethod struct{}

func (*ReclaimMethod) Name() string      { return "Reclaim" }
func (*ReclaimMethod) Selector() [4]byte { return SelectorReclaim }
func (*ReclaimMethod) ABI() *abi.Method {
	m := ABI().Methods["Reclaim"]
	return &m
}

func (*ReclaimMethod) validateSend(block *nom.AccountBlock, repack bool) (types.Hash, error) {
	if block == nil {
		return types.ZeroHash, vmerr.ErrInvalidArguments
	}
	var id types.Hash
	if err := ABI().UnpackMethod(&id, "Reclaim", block.Data); err != nil {
		return types.ZeroHash, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return types.ZeroHash, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("Reclaim", id)
		if err != nil {
			return types.ZeroHash, err
		}
		block.Data = packed
	}
	return id, nil
}

func (m *ReclaimMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *ReclaimMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	id, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}

	entry, err := GetPtlcInfo(ctx, id)
	if err != nil {
		return nil, err
	}
	if entry.TimeLocked != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	if _, hasReclaim, err := GetPtlcReclaimLock(ctx, id); err != nil {
		return nil, err
	} else if hasReclaim {
		return nil, vmerr.ErrReclaimSignatureRequired
	}
	now := int64(frontier.TimestampUnix)
	if now < entry.ExpirationTime {
		return nil, vmerr.ErrReclaimNotDue
	}

	if err := DeletePtlcInfo(ctx, id); err != nil {
		return nil, err
	}
	blk := ctx.EmitContractSend(entry.TimeLocked, entry.TokenStandard, entry.Amount, nil)
	return []*nom.AccountBlock{blk}, nil
}

// ReclaimWithSignatureMethod implements Ptlc.ReclaimWithSignature(hash,bytes) (0x985e594e).
type ReclaimWithSignatureMethod struct {
	params *common.ProtocolParams
}

func (*ReclaimWithSignatureMethod) Name() string      { return "ReclaimWithSignature" }
func (*ReclaimWithSignatureMethod) Selector() [4]byte { return SelectorReclaimWithSignature }
func (*ReclaimWithSignatureMethod) ABI() *abi.Method {
	m := ABI().Methods["ReclaimWithSignature"]
	return &m
}

func (*ReclaimWithSignatureMethod) validateSend(block *nom.AccountBlock, repack bool) (*UnlockParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &UnlockParam{}
	if err := ABI().UnpackMethod(param, "ReclaimWithSignature", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if len(param.Signature) != 64 {
		return nil, vmerr.ErrInvalidPointSignature
	}
	if repack {
		packed, err := ABI().PackMethod("ReclaimWithSignature", param.Id, param.Signature)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *ReclaimWithSignatureMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *ReclaimWithSignatureMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	param, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}

	entry, err := GetPtlcInfo(ctx, param.Id)
	if err != nil {
		return nil, err
	}
	if entry.TimeLocked != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	reclaimLock, hasReclaim, err := GetPtlcReclaimLock(ctx, param.Id)
	if err != nil {
		return nil, err
	}
	if !hasReclaim {
		return nil, vmerr.ErrNoReclaimLock
	}
	now := int64(frontier.TimestampUnix)
	if now < entry.ExpirationTime {
		return nil, vmerr.ErrReclaimNotDue
	}
	if reclaimLock.PointType == PointTypeSecp256k1Point {
		return nil, vmerr.ErrInvalidPointType
	}

	chainID := resolveChainID(ctx, m.params, sendBlock)
	msg32 := ReclaimMessageHash(chainID, reclaimLock.PointType, entry)
	if err := VerifyWitnessWithMode(reclaimLock.PointType, reclaimLock.PointLock, msg32, param.Signature, abi_common.IsConsensusHardeningEnforced(ctx)); err != nil {
		return nil, err
	}

	if err := DeletePtlcInfo(ctx, param.Id); err != nil {
		return nil, err
	}
	if err := DeletePtlcReclaimLock(ctx, param.Id); err != nil {
		return nil, err
	}
	blk := ctx.EmitContractSend(entry.TimeLocked, entry.TokenStandard, entry.Amount, nil)
	return []*nom.AccountBlock{blk}, nil
}
