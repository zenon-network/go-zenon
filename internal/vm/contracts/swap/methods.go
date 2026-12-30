package swap

import (
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// SwapContract & RetrieveAssets Method (spec/07 §2)
// -----------------------------------------------------------------------------

// Contract is an immutable instance of SwapContract exposing RetrieveAssets.
type Contract struct {
	methods map[[4]byte]abi_common.EmbeddedMethod
}

// NewContract constructs an immutable SwapContract instance configured with params.
func NewContract(params *common.ProtocolParams) *Contract {
	p := abi_common.ResolveParams(params)
	m := &RetrieveAssetsMethod{params: p}
	return &Contract{
		methods: map[[4]byte]abi_common.EmbeddedMethod{
			m.Selector(): m,
		},
	}
}

func (*Contract) Address() types.Address {
	return types.SwapContract
}

func (c *Contract) GetMethod(selector [4]byte) (abi_common.EmbeddedMethod, bool) {
	m, ok := c.methods[selector]
	return m, ok
}

// RetrieveAssetsMethod implements Swap.RetrieveAssets(string,string) (0x47f12c81).
type RetrieveAssetsMethod struct {
	params *common.ProtocolParams
}

func (*RetrieveAssetsMethod) Name() string      { return "RetrieveAssets" }
func (*RetrieveAssetsMethod) Selector() [4]byte { return SelectorRetrieveAssets }
func (*RetrieveAssetsMethod) ABI() *abi.Method {
	m := ABI().Methods["RetrieveAssets"]
	return &m
}

func (m *RetrieveAssetsMethod) validateSend(block *nom.AccountBlock, repack bool) (*RetrieveAssetsParam, types.Hash, error) {
	if block == nil {
		return nil, types.ZeroHash, vmerr.ErrInvalidArguments
	}
	param := &RetrieveAssetsParam{}
	if err := ABI().UnpackMethod(param, "RetrieveAssets", block.Data); err != nil {
		return nil, types.ZeroHash, vmerr.ErrUnpackError
	}
	keyIdHash, err := CheckSwapSignature(SwapCodeRetrieveAssets, block.Address, param.PublicKey, param.Signature)
	if err != nil {
		return nil, types.ZeroHash, err
	}
	if !block.Amount.IsZero() {
		return nil, types.ZeroHash, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("RetrieveAssets", param.PublicKey, param.Signature)
		if err != nil {
			return nil, types.ZeroHash, err
		}
		block.Data = packed
	}
	return param, keyIdHash, nil
}

func (m *RetrieveAssetsMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, _, err := m.validateSend(block, true)
	return err
}

func (m *RetrieveAssetsMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	_, keyIdHash, err := m.validateSend(sendBlock, false)
	if err != nil {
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

	deposit, err := GetSwapEntry(ctx, keyIdHash)
	if err != nil {
		return nil, err
	}
	// Pre-decay check: already-claimed (0, 0) entries return ErrDataNonExistent (spec/07 §2).
	if deposit.Znn.IsZero() && deposit.Qsr.IsZero() {
		return nil, vmerr.ErrDataNonExistent
	}

	ticker, err := abi_common.EpochTickerFromContext(ctx)
	if err != nil {
		return nil, err
	}
	epoch := ticker.ToEpochClamped(frontier.TimestampUnix)
	znnOut, qsrOut := ApplyDecay(epoch, deposit.Znn, deposit.Qsr, params)

	var blocks []*nom.AccountBlock
	if !znnOut.IsZero() {
		mintData, err := abi_common.PackTokenMint(types.ZnnTokenStandard, znnOut, sendBlock.Address)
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
	if !qsrOut.IsZero() {
		mintData, err := abi_common.PackTokenMint(types.QsrTokenStandard, qsrOut, sendBlock.Address)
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

	// Zero deposit in place and save (NEVER delete; spec/07 §2).
	deposit.Znn = common.ZeroUint256()
	deposit.Qsr = common.ZeroUint256()
	if err := SaveSwapEntry(ctx, deposit); err != nil {
		return nil, err
	}
	return blocks, nil
}
