// Package abi_common provides the shared Layer 6 embedded contract execution
// interfaces, epoch emission schedule, common ABI storage schema (prefixes
// 0x80..0x88), and reusable reward/QSR/update methods specified in spec/06 §1.
package abi_common

import (
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

var defaultAlphanetParams = common.AlphanetParams()

// VmContext exposes the sandboxed per-transaction account state, read-only
// momentum context, spork state, protocol parameters, and ContractSend emitter
// used by all embedded contract ReceiveBlock implementations (spec/05 §4, spec/06).
type VmContext interface {
	GetAccountStore() *chain.AccountStore
	GetMomentumStore() *chain.MomentumStore
	FrontierMomentum() *nom.Momentum
	GetBlock() *nom.AccountBlock
	Params() *common.ProtocolParams
	EpochStatsProvider() engine.EpochStatsProvider
	IsSporkActive(id types.Hash) bool
	SporkMask() uint8

	// GetStorage reads the embedded contract's [0x04] || key storage value.
	// Returns (nil, nil) (or storage.ErrNotFound) when the key is absent.
	GetStorage(key []byte) ([]byte, error)
	SetStorage(key, val []byte) error
	DeleteStorage(key []byte) error
	NewStorageIter(prefix []byte) (storage.KVIterator, error)

	Balance(zts types.ZenonTokenStandard) (common.Uint256, error)
	AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error
	SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error

	// EmitContractSend constructs a descendant BlockTypeContractSend block
	// originating from the executing contract address.
	EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock
}

// NewContractSendBlock constructs a canonical BlockTypeContractSend descendant
// block from contract address from to address to with a defensive copy of data.
func NewContractSendBlock(
	from, to types.Address,
	zts types.ZenonTokenStandard,
	amount common.Uint256,
	data []byte,
) *nom.AccountBlock {
	var dataCopy []byte
	if len(data) > 0 {
		dataCopy = make([]byte, len(data))
		copy(dataCopy, data)
	} else {
		dataCopy = []byte{}
	}
	return &nom.AccountBlock{
		BlockType:     nom.BlockTypeContractSend,
		Address:       from,
		ToAddress:     to,
		Amount:        amount,
		TokenStandard: zts,
		Data:          dataCopy,
	}
}

// ResolveParams returns params if non-nil, otherwise the immutable AlphanetParams.
func ResolveParams(params *common.ProtocolParams) *common.ProtocolParams {
	if params != nil {
		return params
	}
	return defaultAlphanetParams
}

func resolveContextParams(ctx VmContext, fallback *common.ProtocolParams) *common.ProtocolParams {
	if ctx != nil {
		if p := ctx.Params(); p != nil {
			return p
		}
	}
	return ResolveParams(fallback)
}

// AcceleratorSporkID returns the configured AcceleratorSpork ID from ctx/fallback params.
func AcceleratorSporkID(ctx VmContext, fallback *common.ProtocolParams) types.Hash {
	return types.Hash(resolveContextParams(ctx, fallback).Config().AcceleratorSporkID)
}

// DynamicPlasmaSporkID returns the configured DynamicPlasmaSpork ID from ctx/fallback params.
func DynamicPlasmaSporkID(ctx VmContext, fallback *common.ProtocolParams) types.Hash {
	return types.Hash(resolveContextParams(ctx, fallback).Config().DynamicPlasmaSporkID)
}

// IsConsensusHardeningEnforced reports whether the 0.0.11 consensus-hardening
// validation rules are active at ctx's momentum (backed on-chain by
// DynamicPlasmaSpork; see zenon-network/go-zenon-v1#167 and zenon-network/go-zenon#358).
func IsConsensusHardeningEnforced(ctx VmContext) bool {
	return ctx != nil && ctx.IsSporkActive(DynamicPlasmaSporkID(ctx, nil))
}

// EmbeddedRefundSporkID returns the configured EmbeddedRefundSpork ID from ctx/fallback params.
func EmbeddedRefundSporkID(ctx VmContext, fallback *common.ProtocolParams) types.Hash {
	return types.Hash(resolveContextParams(ctx, fallback).Config().EmbeddedRefundSporkID)
}

// EpochRewardTermsSporkID returns the configured EpochRewardTermsSpork ID from ctx/fallback params.
func EpochRewardTermsSporkID(ctx VmContext, fallback *common.ProtocolParams) types.Hash {
	return types.Hash(resolveContextParams(ctx, fallback).Config().EpochRewardTermsSporkID)
}

// ResolveSporkAddress returns the genesis spork authority address from params,
// falling back to types.DefaultSporkAddress only when params is nil or has not
// yet bound a genesis SporkAddress (preserving explicit ZeroAddress bindings).
func ResolveSporkAddress(params *common.ProtocolParams) types.Address {
	if params != nil {
		if params.HasBoundSporkAddress() {
			return types.Address(params.SporkAddress())
		}
		if addr := types.Address(params.SporkAddress()); !addr.IsZero() {
			return addr
		}
	}
	return types.DefaultSporkAddress
}

// ResolveCommunitySporkAddress returns the community spork authority address
// from params, falling back to vmerr.CommunitySporkAddress only when params is nil
// or constructed without NewProtocolParams.
func ResolveCommunitySporkAddress(params *common.ProtocolParams) types.Address {
	if params != nil {
		if params.HasBoundCommunitySporkAddress() {
			return types.Address(params.CommunitySporkAddress())
		}
		if addr := types.Address(params.CommunitySporkAddress()); !addr.IsZero() {
			return addr
		}
	}
	return vmerr.CommunitySporkAddress
}

// CheckSporkAuthoritySend statically verifies that sender is either the genesis
// SporkAddress or CommunitySporkAddress (spec/06 §2.2, §7).
func CheckSporkAuthoritySend(params *common.ProtocolParams, sender types.Address) error {
	if sender == ResolveSporkAddress(params) || sender == ResolveCommunitySporkAddress(params) {
		return nil
	}
	return vmerr.ErrPermissionDenied
}

// CheckSporkAuthorityReceive verifies spork authority at receive time:
// genesis SporkAddress is always authorized; CommunitySporkAddress requires an
// active height window at frontier.Height (regardless of chain ID; spec/05 §1.3,
// spec/06 §2.2, §7).
func CheckSporkAuthorityReceive(params *common.ProtocolParams, frontier *nom.Momentum, sender types.Address) error {
	if sender == ResolveSporkAddress(params) {
		return nil
	}
	if sender != ResolveCommunitySporkAddress(params) {
		return vmerr.ErrPermissionDenied
	}
	if frontier == nil {
		return vmerr.ErrPermissionDenied
	}
	if !vmerr.IsCommunitySporkWindowActiveWithParams(params, frontier.Height) {
		return vmerr.ErrPermissionDenied
	}
	return nil
}

// EpochTickerFromContext resolves the canonical election.Ticker from ctx,
// checking EpochStatsProvider, ProtocolParams, and genesis momentum (height 1)
// in order.
func EpochTickerFromContext(ctx VmContext) (election.Ticker, error) {
	if ctx == nil {
		return election.Ticker{}, vmerr.InternalError(errors.New("abi_common: nil vm context"))
	}
	if provider := ctx.EpochStatsProvider(); provider != nil {
		tk := provider.EpochTicker()
		if tk.EpochDuration == 0 {
			tk.EpochDuration = SecsInDay
		}
		return tk, nil
	}
	if params := ctx.Params(); params != nil && params.GenesisTimestampSec() > 0 {
		return election.NewTickerFromParams(params), nil
	}
	if ms := ctx.GetMomentumStore(); ms != nil {
		gen, err := ms.ByHeight(1)
		if err != nil {
			return election.Ticker{}, vmerr.InternalError(err)
		}
		if gen != nil {
			tk := election.NewTickerFromParams(ctx.Params())
			tk.GenesisTs = gen.TimestampUnix
			return tk, nil
		}
	}
	if params := ctx.Params(); params != nil {
		return election.NewTickerFromParams(params), nil
	}
	return election.NewTicker(0), nil
}

// getStorageRaw reads key from ctx and normalizes absent / storage.ErrNotFound
// / empty values into (nil, false, nil).
func getStorageRaw(ctx VmContext, key []byte) ([]byte, bool, error) {
	raw, err := ctx.GetStorage(key)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if len(raw) == 0 {
		return nil, false, nil
	}
	return raw, true, nil
}
