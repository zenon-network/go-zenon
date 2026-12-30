package pillar

import (
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// Parameter Structs & Contract Registry (All 10 Methods)
// -----------------------------------------------------------------------------

// PillarParam holds decoded arguments for Register and UpdatePillar.
type PillarParam struct {
	Name                         string
	ProducerAddress              types.Address
	RewardAddress                types.Address
	GiveBlockRewardPercentage    uint8
	GiveDelegateRewardPercentage uint8
}

// LegacyRegisterParam holds decoded arguments for RegisterLegacy.
type LegacyRegisterParam struct {
	Name                         string
	ProducerAddress              types.Address
	RewardAddress                types.Address
	GiveBlockRewardPercentage    uint8
	GiveDelegateRewardPercentage uint8
	PublicKey                    string
	Signature                    string
}

// Contract is an immutable instance of PillarContract exposing all 10 methods.
type Contract struct {
	methods map[[4]byte]abi_common.EmbeddedMethod
}

// NewContract constructs an immutable PillarContract instance configured with params.
func NewContract(params *common.ProtocolParams) *Contract {
	p := abi_common.ResolveParams(params)
	list := []abi_common.EmbeddedMethod{
		&RegisterMethod{params: p},
		&RegisterLegacyMethod{params: p},
		&UpdatePillarMethod{params: p},
		&RevokeMethod{params: p},
		&DelegateMethod{params: p},
		&UndelegateMethod{},
		abi_common.DepositQsrMethod{},
		abi_common.WithdrawQsrMethod{},
		abi_common.CollectRewardMethod{},
		&UpdateMethod{params: p},
	}
	methods := make(map[[4]byte]abi_common.EmbeddedMethod, len(list))
	for _, m := range list {
		methods[m.Selector()] = m
	}
	return &Contract{methods: methods}
}

func (*Contract) Address() types.Address {
	return types.PillarContract
}

func (c *Contract) GetMethod(selector [4]byte) (abi_common.EmbeddedMethod, bool) {
	m, ok := c.methods[selector]
	return m, ok
}

// -----------------------------------------------------------------------------
// Register (0x644de927)
// -----------------------------------------------------------------------------

type RegisterMethod struct {
	params *common.ProtocolParams
}

func (*RegisterMethod) Name() string      { return "Register" }
func (*RegisterMethod) Selector() [4]byte { return SelectorRegister }
func (*RegisterMethod) ABI() *abi.Method {
	m := ABI().Methods["Register"]
	return &m
}

func (m *RegisterMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (*PillarParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &PillarParam{}
	if err := ABI().UnpackMethod(param, "Register", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if err := CheckPillarName(param.Name, params); err != nil {
		return nil, err
	}
	if err := CheckRewardPercentages(param.GiveBlockRewardPercentage, param.GiveDelegateRewardPercentage); err != nil {
		return nil, err
	}
	cfg := abi_common.ResolveParams(params).Config()
	if block.TokenStandard != types.ZnnTokenStandard || block.Amount != cfg.PillarRegisterZnnAmount {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod(
			"Register",
			param.Name,
			param.ProducerAddress,
			param.RewardAddress,
			param.GiveBlockRewardPercentage,
			param.GiveDelegateRewardPercentage,
		)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *RegisterMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *RegisterMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	param, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}

	// Compute dynamic QSR cost BEFORE saving the new pillar (spec/06 §3.2 #1).
	qsrCost, err := GetPillarQsrCost(ctx, params)
	if err != nil {
		return nil, err
	}
	kInfo := PillarInfoKey(param.Name)
	if _, exists, err := getRaw(ctx, kInfo[:]); err != nil {
		return nil, err
	} else if exists {
		return nil, vmerr.ErrNotUnique
	}
	if prevName, exists, err := GetProducingPillarName(ctx, param.ProducerAddress); err != nil {
		return nil, err
	} else if exists && prevName != param.Name {
		return nil, vmerr.ErrNotUnique
	}
	if err := abi_common.CheckAndConsumeQsr(ctx, sendBlock.Address, qsrCost); err != nil {
		return nil, err
	}

	info := &PillarInfo{
		Name:                         param.Name,
		BlockProducingAddress:        param.ProducerAddress,
		RewardWithdrawAddress:        param.RewardAddress,
		StakeAddress:                 sendBlock.Address,
		Amount:                       sendBlock.Amount,
		RegistrationTime:             int64(frontier.TimestampUnix),
		RevokeTime:                   0,
		GiveBlockRewardPercentage:    param.GiveBlockRewardPercentage,
		GiveDelegateRewardPercentage: param.GiveDelegateRewardPercentage,
		PillarType:                   PillarTypeNormal,
	}
	if err := SavePillarInfo(ctx, info); err != nil {
		return nil, err
	}
	if err := SaveProducingPillarName(ctx, param.ProducerAddress, param.Name); err != nil {
		return nil, err
	}
	burnBlk := ctx.EmitContractSend(types.TokenContract, types.QsrTokenStandard, qsrCost, abi_common.PackTokenBurn())
	return []*nom.AccountBlock{burnBlk}, nil
}

// -----------------------------------------------------------------------------
// RegisterLegacy (0xe4588207)
// -----------------------------------------------------------------------------

type RegisterLegacyMethod struct {
	params *common.ProtocolParams
}

func (*RegisterLegacyMethod) Name() string      { return "RegisterLegacy" }
func (*RegisterLegacyMethod) Selector() [4]byte { return SelectorRegisterLegacy }
func (*RegisterLegacyMethod) ABI() *abi.Method {
	m := ABI().Methods["RegisterLegacy"]
	return &m
}

func (m *RegisterLegacyMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (*LegacyRegisterParam, types.Hash, error) {
	if block == nil {
		return nil, types.ZeroHash, vmerr.ErrInvalidArguments
	}
	param := &LegacyRegisterParam{}
	if err := ABI().UnpackMethod(param, "RegisterLegacy", block.Data); err != nil {
		return nil, types.ZeroHash, vmerr.ErrUnpackError
	}
	if err := CheckPillarName(param.Name, params); err != nil {
		return nil, types.ZeroHash, err
	}
	if err := CheckRewardPercentages(param.GiveBlockRewardPercentage, param.GiveDelegateRewardPercentage); err != nil {
		return nil, types.ZeroHash, err
	}
	keyIdHash, err := CheckSwapSignatureLegacyPillar(block.Address, param.PublicKey, param.Signature)
	if err != nil {
		return nil, types.ZeroHash, err
	}
	cfg := abi_common.ResolveParams(params).Config()
	if block.TokenStandard != types.ZnnTokenStandard || block.Amount != cfg.PillarRegisterZnnAmount {
		return nil, types.ZeroHash, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod(
			"RegisterLegacy",
			param.Name,
			param.ProducerAddress,
			param.RewardAddress,
			param.GiveBlockRewardPercentage,
			param.GiveDelegateRewardPercentage,
			param.PublicKey,
			param.Signature,
		)
		if err != nil {
			return nil, types.ZeroHash, err
		}
		block.Data = packed
	}
	return param, keyIdHash, nil
}

func (m *RegisterLegacyMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, _, err := m.validateSend(block, m.params, true)
	return err
}

func (m *RegisterLegacyMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	param, keyIdHash, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}

	legacyEntry, err := GetLegacyPillarEntry(ctx, keyIdHash)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	if legacyEntry == nil || (abi_common.IsConsensusHardeningEnforced(ctx) && legacyEntry.PillarCount == 0) {
		return nil, vmerr.ErrNotEnoughSlots
	}

	kInfo := PillarInfoKey(param.Name)
	if _, exists, err := getRaw(ctx, kInfo[:]); err != nil {
		return nil, vmerr.InternalError(err)
	} else if exists {
		return nil, vmerr.ErrNotUnique
	}
	if prevName, exists, err := GetProducingPillarName(ctx, param.ProducerAddress); err != nil {
		return nil, vmerr.InternalError(err)
	} else if exists && prevName != param.Name {
		return nil, vmerr.ErrNotUnique
	}

	flatQsrCost := abi_common.ResolveParams(params).Config().PillarRegisterQsrBaseAmount
	if err := abi_common.CheckAndConsumeQsr(ctx, sendBlock.Address, flatQsrCost); err != nil {
		return nil, err
	}
	if err := SaveLegacyPillarEntry(ctx, keyIdHash, legacyEntry.PillarCount-1); err != nil {
		return nil, vmerr.InternalError(err)
	}

	info := &PillarInfo{
		Name:                         param.Name,
		BlockProducingAddress:        param.ProducerAddress,
		RewardWithdrawAddress:        param.RewardAddress,
		StakeAddress:                 sendBlock.Address,
		Amount:                       sendBlock.Amount,
		RegistrationTime:             int64(frontier.TimestampUnix),
		RevokeTime:                   0,
		GiveBlockRewardPercentage:    param.GiveBlockRewardPercentage,
		GiveDelegateRewardPercentage: param.GiveDelegateRewardPercentage,
		PillarType:                   PillarTypeLegacy,
	}
	if err := SavePillarInfo(ctx, info); err != nil {
		return nil, vmerr.InternalError(err)
	}
	if err := SaveProducingPillarName(ctx, param.ProducerAddress, param.Name); err != nil {
		return nil, vmerr.InternalError(err)
	}
	burnBlk := ctx.EmitContractSend(types.TokenContract, types.QsrTokenStandard, flatQsrCost, abi_common.PackTokenBurn())
	return []*nom.AccountBlock{burnBlk}, nil
}

// -----------------------------------------------------------------------------
// Revoke (0x95631306)
// -----------------------------------------------------------------------------

type RevokeMethod struct {
	params *common.ProtocolParams
}

func (*RevokeMethod) Name() string      { return "Revoke" }
func (*RevokeMethod) Selector() [4]byte { return SelectorRevoke }
func (*RevokeMethod) ABI() *abi.Method {
	m := ABI().Methods["Revoke"]
	return &m
}

func (m *RevokeMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (string, error) {
	if block == nil {
		return "", vmerr.ErrInvalidArguments
	}
	var name string
	if err := ABI().UnpackMethod(&name, "Revoke", block.Data); err != nil {
		return "", vmerr.ErrUnpackError
	}
	if err := CheckPillarName(name, params); err != nil {
		return "", err
	}
	if !block.Amount.IsZero() {
		return "", vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("Revoke", name)
		if err != nil {
			return "", err
		}
		block.Data = packed
	}
	return name, nil
}

func (m *RevokeMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *RevokeMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	name, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	info, err := GetPillarInfo(ctx, name)
	if err != nil {
		return nil, err
	}
	if info.RevokeTime != 0 {
		return nil, vmerr.ErrNotActive
	}
	if info.StakeAddress != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	now := int64(frontier.TimestampUnix)
	if !PillarCanRevoke(info.RegistrationTime, now, params) {
		return nil, vmerr.ErrRevokeNotDue
	}

	refundAmt := abi_common.ResolveParams(params).Config().PillarRegisterZnnAmount
	info.RevokeTime = now
	info.Amount = common.ZeroUint256()
	// Leaves [0x02] producingPillarName and [0x04] delegationInfo untouched (spec/06 §3.2 #3).
	if err := SavePillarInfo(ctx, info); err != nil {
		return nil, err
	}
	blk := ctx.EmitContractSend(info.StakeAddress, types.ZnnTokenStandard, refundAmt, nil)
	return []*nom.AccountBlock{blk}, nil
}

// -----------------------------------------------------------------------------
// UpdatePillar (0xde0ae34b)
// -----------------------------------------------------------------------------

type UpdatePillarMethod struct {
	params *common.ProtocolParams
}

func (*UpdatePillarMethod) Name() string      { return "UpdatePillar" }
func (*UpdatePillarMethod) Selector() [4]byte { return SelectorUpdatePillar }
func (*UpdatePillarMethod) ABI() *abi.Method {
	m := ABI().Methods["UpdatePillar"]
	return &m
}

func (m *UpdatePillarMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (*PillarParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &PillarParam{}
	if err := ABI().UnpackMethod(param, "UpdatePillar", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if err := CheckPillarName(param.Name, params); err != nil {
		return nil, err
	}
	if err := CheckRewardPercentages(param.GiveBlockRewardPercentage, param.GiveDelegateRewardPercentage); err != nil {
		return nil, err
	}
	if !block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod(
			"UpdatePillar",
			param.Name,
			param.ProducerAddress,
			param.RewardAddress,
			param.GiveBlockRewardPercentage,
			param.GiveDelegateRewardPercentage,
		)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *UpdatePillarMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *UpdatePillarMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	param, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}

	info, err := GetPillarInfo(ctx, param.Name)
	if err != nil {
		return nil, err
	}
	if info.StakeAddress != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	if info.RevokeTime != 0 {
		return nil, vmerr.ErrNotActive
	}

	if param.ProducerAddress != info.BlockProducingAddress {
		if prevName, exists, err := GetProducingPillarName(ctx, param.ProducerAddress); err != nil {
			return nil, err
		} else if exists && prevName != info.Name {
			return nil, vmerr.ErrNotUnique
		}
		// Keep old [0x02] entry intact and write new [0x02] entry (spec/06 §3.2 #4).
		if err := SaveProducingPillarName(ctx, param.ProducerAddress, info.Name); err != nil {
			return nil, err
		}
	}

	pctChanged := param.GiveBlockRewardPercentage != info.GiveBlockRewardPercentage ||
		param.GiveDelegateRewardPercentage != info.GiveDelegateRewardPercentage
	if pctChanged && ctx.IsSporkActive(abi_common.EpochRewardTermsSporkID(ctx, m.params)) {
		if err := recordUpdatedEpochTerms(ctx, info, param.GiveBlockRewardPercentage, param.GiveDelegateRewardPercentage); err != nil {
			return nil, err
		}
	}

	info.BlockProducingAddress = param.ProducerAddress
	info.RewardWithdrawAddress = param.RewardAddress
	info.GiveBlockRewardPercentage = param.GiveBlockRewardPercentage
	info.GiveDelegateRewardPercentage = param.GiveDelegateRewardPercentage
	if err := SavePillarInfo(ctx, info); err != nil {
		return nil, err
	}
	return nil, nil
}

// recordUpdatedEpochTerms implements EpochRewardTermsSpork unsettled-epoch
// protection (spec/06 §3.2 #4):
//   - If no [0x06] records exist for info.Name, writes old terms at EffectiveEpoch = 0.
//   - Otherwise prunes records strictly older than the governing record for lastEpoch + 1.
//   - Writes new terms at EffectiveEpoch = currentEpoch + 1.
func recordUpdatedEpochTerms(ctx abi_common.VmContext, info *PillarInfo, newGiveBlock, newGiveDelegate uint8) error {
	ticker, err := abi_common.EpochTickerFromContext(ctx)
	if err != nil {
		return err
	}
	frontier := ctx.FrontierMomentum()
	currentEpoch := ticker.ToEpochClamped(frontier.TimestampUnix)

	existing, err := ListPillarEpochTerms(ctx, info.Name)
	if err != nil {
		return err
	}
	if len(existing) == 0 {
		if err := SavePillarEpochTerms(ctx, &PillarEpochTerms{
			Name:                         info.Name,
			EffectiveEpoch:               0,
			GiveBlockRewardPercentage:    info.GiveBlockRewardPercentage,
			GiveDelegateRewardPercentage: info.GiveDelegateRewardPercentage,
		}); err != nil {
			return err
		}
	} else {
		lastEpoch, err := abi_common.GetLastEpochUpdate(ctx)
		if err != nil {
			return err
		}
		var nextUnsettled uint64
		if lastEpoch.LastEpoch >= 0 {
			nextUnsettled = uint64(lastEpoch.LastEpoch + 1)
		}
		if err := pruneEpochTermsBeforeGoverning(ctx, info.Name, existing, nextUnsettled); err != nil {
			return err
		}
	}

	return SavePillarEpochTerms(ctx, &PillarEpochTerms{
		Name:                         info.Name,
		EffectiveEpoch:               currentEpoch + 1,
		GiveBlockRewardPercentage:    newGiveBlock,
		GiveDelegateRewardPercentage: newGiveDelegate,
	})
}

// pruneEpochTermsBeforeGoverning deletes all records in sorted ascending existing
// whose EffectiveEpoch is strictly less than the governing record for targetEpoch
// (the record with the largest EffectiveEpoch <= targetEpoch).
func pruneEpochTermsBeforeGoverning(ctx abi_common.VmContext, name string, existing []*PillarEpochTerms, targetEpoch uint64) error {
	govIdx := -1
	for i, rec := range existing {
		if rec.EffectiveEpoch <= targetEpoch {
			govIdx = i
		} else {
			break
		}
	}
	if govIdx <= 0 {
		return nil
	}
	for i := 0; i < govIdx; i++ {
		if err := DeletePillarEpochTerms(ctx, name, existing[i].EffectiveEpoch); err != nil {
			return err
		}
	}
	return nil
}

// -----------------------------------------------------------------------------
// Delegate (0x7c2d5d6e) & Undelegate (0x7e8952c8)
// -----------------------------------------------------------------------------

type DelegateMethod struct {
	params *common.ProtocolParams
}

func (*DelegateMethod) Name() string      { return "Delegate" }
func (*DelegateMethod) Selector() [4]byte { return SelectorDelegate }
func (*DelegateMethod) ABI() *abi.Method {
	m := ABI().Methods["Delegate"]
	return &m
}

func (m *DelegateMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (string, error) {
	if block == nil {
		return "", vmerr.ErrInvalidArguments
	}
	var name string
	if err := ABI().UnpackMethod(&name, "Delegate", block.Data); err != nil {
		return "", vmerr.ErrUnpackError
	}
	if err := CheckPillarName(name, params); err != nil {
		return "", err
	}
	if !block.Amount.IsZero() {
		return "", vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("Delegate", name)
		if err != nil {
			return "", err
		}
		block.Data = packed
	}
	return name, nil
}

func (m *DelegateMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *DelegateMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	name, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	info, err := GetPillarInfo(ctx, name)
	if err != nil {
		return nil, err
	}
	if info.RevokeTime != 0 {
		return nil, vmerr.ErrNotActive
	}
	if err := SaveDelegationInfo(ctx, sendBlock.Address, name); err != nil {
		return nil, err
	}
	return nil, nil
}

type UndelegateMethod struct{}

func (*UndelegateMethod) Name() string      { return "Undelegate" }
func (*UndelegateMethod) Selector() [4]byte { return SelectorUndelegate }
func (*UndelegateMethod) ABI() *abi.Method {
	m := ABI().Methods["Undelegate"]
	return &m
}

func (*UndelegateMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("Undelegate", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		b := SelectorUndelegate
		block.Data = b[:]
	}
	return nil
}

func (m *UndelegateMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m *UndelegateMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	if _, err := GetDelegationInfo(ctx, sendBlock.Address); err != nil {
		return nil, err
	}
	if err := DeleteDelegationInfo(ctx, sendBlock.Address); err != nil {
		return nil, err
	}
	return nil, nil
}
