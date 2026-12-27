package sentinel

import (
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// SentinelContract & All 6 Methods (spec/06 §5)
// -----------------------------------------------------------------------------

// Contract is an immutable instance of SentinelContract exposing all 6 methods.
type Contract struct {
	methods map[[4]byte]abi_common.EmbeddedMethod
}

// NewContract constructs an immutable SentinelContract instance configured with params.
func NewContract(params *common.ProtocolParams) *Contract {
	p := abi_common.ResolveParams(params)
	list := []abi_common.EmbeddedMethod{
		&RegisterMethod{params: p},
		&RevokeMethod{params: p},
		&UpdateMethod{params: p},
		abi_common.DepositQsrMethod{},
		abi_common.WithdrawQsrMethod{},
		abi_common.CollectRewardMethod{},
	}
	methods := make(map[[4]byte]abi_common.EmbeddedMethod, len(list))
	for _, m := range list {
		methods[m.Selector()] = m
	}
	return &Contract{methods: methods}
}

func (*Contract) Address() types.Address {
	return types.SentinelContract
}

func (c *Contract) GetMethod(selector [4]byte) (abi_common.EmbeddedMethod, bool) {
	m, ok := c.methods[selector]
	return m, ok
}

// RegisterMethod implements Sentinel.Register() (0x4dd23517).
type RegisterMethod struct {
	params *common.ProtocolParams
}

func (*RegisterMethod) Name() string      { return "Register" }
func (*RegisterMethod) Selector() [4]byte { return SelectorRegister }
func (*RegisterMethod) ABI() *abi.Method {
	m := ABI().Methods["Register"]
	return &m
}

func (m *RegisterMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("Register", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	cfg := abi_common.ResolveParams(params).Config()
	if block.TokenStandard != types.ZnnTokenStandard || block.Amount != cfg.SentinelRegisterZnnAmount {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		b := SelectorRegister
		block.Data = b[:]
	}
	return nil
}

func (m *RegisterMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, m.params, true)
}

func (m *RegisterMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	if err := m.validateSend(sendBlock, params, false); err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}

	// Rejects if [0x01] || owner exists EVEN IF REVOKED (spec/06 §5).
	k := SentinelInfoKey(sendBlock.Address)
	if _, exists, err := getRaw(ctx, k[:]); err != nil {
		return nil, err
	} else if exists {
		return nil, vmerr.ErrAlreadyRegistered
	}

	cfg := abi_common.ResolveParams(params).Config()
	// Consumes 50,000 QSR from [0x82] deposit and keeps it in SentinelContract (NOT burned!).
	if err := abi_common.CheckAndConsumeQsr(ctx, sendBlock.Address, cfg.SentinelRegisterQsrAmount); err != nil {
		return nil, err
	}

	info := &SentinelInfo{
		Owner:                 sendBlock.Address,
		RegistrationTimestamp: int64(frontier.TimestampUnix),
		RevokeTimestamp:       0,
		ZnnAmount:             cfg.SentinelRegisterZnnAmount,
		QsrAmount:             cfg.SentinelRegisterQsrAmount,
	}
	if err := SaveSentinelInfo(ctx, info); err != nil {
		return nil, err
	}
	return nil, nil
}

// RevokeMethod implements Sentinel.Revoke() (0x58363e24).
type RevokeMethod struct {
	params *common.ProtocolParams
}

func (*RevokeMethod) Name() string      { return "Revoke" }
func (*RevokeMethod) Selector() [4]byte { return SelectorRevoke }
func (*RevokeMethod) ABI() *abi.Method {
	m := ABI().Methods["Revoke"]
	return &m
}

func (*RevokeMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("Revoke", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		b := SelectorRevoke
		block.Data = b[:]
	}
	return nil
}

func (m *RevokeMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m *RevokeMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}

	info, err := GetSentinelInfo(ctx, sendBlock.Address)
	if err != nil {
		return nil, err
	}
	if info.RevokeTimestamp != 0 {
		return nil, vmerr.ErrAlreadyRevoked
	}
	now := int64(frontier.TimestampUnix)
	if !SentinelCanRevoke(info.RegistrationTimestamp, now, params) {
		return nil, vmerr.ErrRevokeNotDue
	}

	znnRefund := info.ZnnAmount
	qsrRefund := info.QsrAmount
	info.RevokeTimestamp = now
	info.ZnnAmount = common.ZeroUint256()
	info.QsrAmount = common.ZeroUint256()
	if err := SaveSentinelInfo(ctx, info); err != nil {
		return nil, err
	}

	znnBlk := ctx.EmitContractSend(sendBlock.Address, types.ZnnTokenStandard, znnRefund, nil)
	qsrBlk := ctx.EmitContractSend(sendBlock.Address, types.QsrTokenStandard, qsrRefund, nil)
	return []*nom.AccountBlock{znnBlk, qsrBlk}, nil
}
