// Package liquidity implements the LiquidityContract embedded contract
// (z1qxemdeddedxlyquydytyxxxxxxxxxxxxflaaae) per spec/07 §6.
package liquidity

import (
	"errors"
	"fmt"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// LiquidityContract storage key prefixes inside [0x04] (spec/07 §6).
const (
	PrefixLiquidityInfo       byte = 0x01 // [0x01] (1B singleton)
	PrefixLiquidityStakeEntry byte = 0x02 // [0x02] || stakeAddress[20] || id[32] (53B)
)

// Canonical 4-byte FIPS-202 SHA3-256 method selectors for all 15 active
// LiquidityContract methods (spec/07 §6).
var (
	SelectorUpdate                      = abi_common.SelectorUpdate        // 0x20093ea6
	SelectorDonate                      = abi_common.SelectorDonate        // 0xcb7f8b2a
	SelectorFund                        = [4]byte{0x91, 0x2f, 0x3c, 0x3f}  // Fund(uint256,uint256)
	SelectorBurnZnn                     = [4]byte{0x09, 0x6b, 0x75, 0xa4}  // BurnZnn(uint256)
	SelectorSetTokenTuple               = [4]byte{0xf0, 0xad, 0x68, 0xdb}  // SetTokenTuple(string[],uint32[],uint32[],uint256[])
	SelectorLiquidityStake              = [4]byte{0x07, 0x1f, 0xa1, 0x16}  // LiquidityStake(int64)
	SelectorCancelLiquidityStake        = [4]byte{0xb8, 0xef, 0xc3, 0x7c}  // CancelLiquidityStake(hash)
	SelectorUnlockLiquidityStakeEntries = [4]byte{0x61, 0x66, 0x43, 0xca}  // UnlockLiquidityStakeEntries()
	SelectorSetAdditionalReward         = [4]byte{0xa8, 0xfb, 0xfe, 0x56}  // SetAdditionalReward(uint256,uint256)
	SelectorCollectReward               = abi_common.SelectorCollectReward // 0xaf43d3f0
	SelectorSetIsHalted                 = [4]byte{0x46, 0x49, 0xfe, 0x91}  // SetIsHalted(bool)
	SelectorChangeAdministrator         = [4]byte{0x4f, 0x6b, 0xef, 0x7c}  // ChangeAdministrator(address)
	SelectorProposeAdministrator        = [4]byte{0x1c, 0xa3, 0x13, 0xbd}  // ProposeAdministrator(address)
	SelectorNominateGuardians           = [4]byte{0x68, 0x8a, 0xc6, 0x08}  // NominateGuardians(address[])
	SelectorEmergency                   = [4]byte{0xfa, 0x4b, 0xa1, 0x5f}  // Emergency()
)

const liquidityABISchemaJSON = `[
	{"type":"function","name":"Update","inputs":[]},
	{"type":"function","name":"Donate","inputs":[]},
	{"type":"function","name":"Fund","inputs":[
		{"name":"znnReward","type":"uint256"},
		{"name":"qsrReward","type":"uint256"}
	]},
	{"type":"function","name":"BurnZnn","inputs":[
		{"name":"burnAmount","type":"uint256"}
	]},
	{"type":"function","name":"SetTokenTuple","inputs":[
		{"name":"tokenStandards","type":"string[]"},
		{"name":"znnPercentages","type":"uint32[]"},
		{"name":"qsrPercentages","type":"uint32[]"},
		{"name":"minAmounts","type":"uint256[]"}
	]},
	{"type":"function","name":"LiquidityStake","inputs":[
		{"name":"durationInSec","type":"int64"}
	]},
	{"type":"function","name":"CancelLiquidityStake","inputs":[
		{"name":"id","type":"hash"}
	]},
	{"type":"function","name":"UnlockLiquidityStakeEntries","inputs":[]},
	{"type":"function","name":"SetAdditionalReward","inputs":[
		{"name":"znnReward","type":"uint256"},
		{"name":"qsrReward","type":"uint256"}
	]},
	{"type":"function","name":"CollectReward","inputs":[]},
	{"type":"function","name":"SetIsHalted","inputs":[
		{"name":"isHalted","type":"bool"}
	]},
	{"type":"function","name":"ChangeAdministrator","inputs":[
		{"name":"administrator","type":"address"}
	]},
	{"type":"function","name":"ProposeAdministrator","inputs":[
		{"name":"address","type":"address"}
	]},
	{"type":"function","name":"NominateGuardians","inputs":[
		{"name":"guardiansAddress","type":"address[]"}
	]},
	{"type":"function","name":"Emergency","inputs":[]},
	{"type":"variable","name":"liquidityInfo","inputs":[
		{"name":"administrator","type":"address"},
		{"name":"isHalted","type":"bool"},
		{"name":"znnReward","type":"uint256"},
		{"name":"qsrReward","type":"uint256"},
		{"name":"tokenTuples","type":"bytes[]"}
	]},
	{"type":"variable","name":"tokenTuple","inputs":[
		{"name":"tokenStandard","type":"string"},
		{"name":"znnPercentage","type":"uint32"},
		{"name":"qsrPercentage","type":"uint32"},
		{"name":"minAmount","type":"uint256"}
	]},
	{"type":"variable","name":"liquidityStakeEntry","inputs":[
		{"name":"amount","type":"uint256"},
		{"name":"tokenStandard","type":"tokenStandard"},
		{"name":"weightedAmount","type":"uint256"},
		{"name":"startTime","type":"int64"},
		{"name":"revokeTime","type":"int64"},
		{"name":"expirationTime","type":"int64"}
	]}
]`

var liquidityABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(liquidityABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("liquidity: invalid static ABI schema: %v", err))
	}
	return parsed
})

// ABI returns the immutable parsed ABI for LiquidityContract.
func ABI() abi.ABI {
	return liquidityABIOnce()
}

// -----------------------------------------------------------------------------
// Storage Key Builders & CRUD Helpers (spec/07 §6)
// -----------------------------------------------------------------------------

// LiquidityInfoKey returns the 1-byte singleton key [0x01].
func LiquidityInfoKey() [1]byte { return [1]byte{PrefixLiquidityInfo} }

// LiquidityStakeEntryKey builds [0x02] || stakeAddress[20] || id[32] (53 bytes).
func LiquidityStakeEntryKey(stakeAddress types.Address, id types.Hash) [1 + types.AddressSize + types.HashSize]byte {
	var k [1 + types.AddressSize + types.HashSize]byte
	k[0] = PrefixLiquidityStakeEntry
	copy(k[1:1+types.AddressSize], stakeAddress[:])
	copy(k[1+types.AddressSize:], id[:])
	return k
}

// TokenTuple represents an inner packed tokenTuple inside liquidityInfo.tokenTuples.
type TokenTuple struct {
	TokenStandard string
	ZnnPercentage uint32
	QsrPercentage uint32
	MinAmount     common.Uint256
}

// LiquidityInfo represents the [0x01] liquidityInfo singleton.
type LiquidityInfo struct {
	Administrator types.Address
	IsHalted      bool
	ZnnReward     common.Uint256
	QsrReward     common.Uint256
	TokenTuples   []TokenTuple
}

type liquidityInfoRaw struct {
	Administrator types.Address
	IsHalted      bool
	ZnnReward     common.Uint256
	QsrReward     common.Uint256
	TokenTuples   [][]byte
}

// LiquidityStakeEntry represents [0x02] || stakeAddress || id.
type LiquidityStakeEntry struct {
	StakeAddress   types.Address
	Id             types.Hash
	Amount         common.Uint256
	TokenStandard  types.ZenonTokenStandard
	WeightedAmount common.Uint256
	StartTime      int64
	RevokeTime     int64
	ExpirationTime int64
}

func getRaw(ctx abi_common.VmContext, key []byte) ([]byte, bool, error) {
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

// DefaultLiquidityInfo returns the canonical default LiquidityInfo when [0x01] is absent.
func DefaultLiquidityInfo(params *common.ProtocolParams) *LiquidityInfo {
	cfg := abi_common.ResolveParams(params).Config()
	return &LiquidityInfo{
		Administrator: types.Address(cfg.InitialBridgeAdministrator),
		TokenTuples:   []TokenTuple{},
	}
}

// GetLiquidityInfo loads [0x01], returning DefaultLiquidityInfo when absent.
func GetLiquidityInfo(ctx abi_common.VmContext) (*LiquidityInfo, error) {
	k := LiquidityInfoKey()
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return DefaultLiquidityInfo(ctx.Params()), nil
	}
	var lr liquidityInfoRaw
	if err := ABI().UnpackVariable(&lr, "liquidityInfo", raw); err != nil {
		return nil, err
	}
	tuples := make([]TokenTuple, len(lr.TokenTuples))
	for i, tb := range lr.TokenTuples {
		if err := ABI().UnpackVariable(&tuples[i], "tokenTuple", tb); err != nil {
			return nil, err
		}
	}
	return &LiquidityInfo{
		Administrator: lr.Administrator,
		IsHalted:      lr.IsHalted,
		ZnnReward:     lr.ZnnReward,
		QsrReward:     lr.QsrReward,
		TokenTuples:   tuples,
	}, nil
}

// EncodeTokenTuple packs a single inner tokenTuple variable.
func EncodeTokenTuple(t TokenTuple) ([]byte, error) {
	return ABI().PackVariable("tokenTuple", t.TokenStandard, t.ZnnPercentage, t.QsrPercentage, t.MinAmount)
}

// SaveLiquidityInfo encodes and writes [0x01].
func SaveLiquidityInfo(ctx abi_common.VmContext, li *LiquidityInfo) error {
	tb := make([][]byte, len(li.TokenTuples))
	for i, t := range li.TokenTuples {
		enc, err := EncodeTokenTuple(t)
		if err != nil {
			return err
		}
		tb[i] = enc
	}
	packed, err := ABI().PackVariable(
		"liquidityInfo",
		li.Administrator,
		li.IsHalted,
		li.ZnnReward,
		li.QsrReward,
		tb,
	)
	if err != nil {
		return err
	}
	k := LiquidityInfoKey()
	return ctx.SetStorage(k[:], packed)
}

// GetLiquidityStakeEntry loads [0x02] || stakeAddress || id, returning
// vmerr.ErrDataNonExistent when absent.
func GetLiquidityStakeEntry(ctx abi_common.VmContext, stakeAddress types.Address, id types.Hash) (*LiquidityStakeEntry, error) {
	k := LiquidityStakeEntryKey(stakeAddress, id)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	entry := &LiquidityStakeEntry{StakeAddress: stakeAddress, Id: id}
	if err := ABI().UnpackVariable(entry, "liquidityStakeEntry", raw); err != nil {
		return nil, err
	}
	return entry, nil
}

// SaveLiquidityStakeEntry encodes and writes [0x02] || entry.StakeAddress || entry.Id.
func SaveLiquidityStakeEntry(ctx abi_common.VmContext, entry *LiquidityStakeEntry) error {
	packed, err := ABI().PackVariable(
		"liquidityStakeEntry",
		entry.Amount,
		entry.TokenStandard,
		entry.WeightedAmount,
		entry.StartTime,
		entry.RevokeTime,
		entry.ExpirationTime,
	)
	if err != nil {
		return err
	}
	k := LiquidityStakeEntryKey(entry.StakeAddress, entry.Id)
	return ctx.SetStorage(k[:], packed)
}

// DeleteLiquidityStakeEntry deletes [0x02] || stakeAddress || id.
func DeleteLiquidityStakeEntry(ctx abi_common.VmContext, stakeAddress types.Address, id types.Hash) error {
	k := LiquidityStakeEntryKey(stakeAddress, id)
	return ctx.DeleteStorage(k[:])
}

// ListLiquidityStakeEntries returns all [0x02] stake entries in ascending KV key order.
func ListLiquidityStakeEntries(ctx abi_common.VmContext) ([]*LiquidityStakeEntry, error) {
	return listLiquidityStakeEntriesWithPrefix(ctx, []byte{PrefixLiquidityStakeEntry})
}

// ListLiquidityStakeEntriesByAddress returns all [0x02] || addr || id stake entries
// for addr in ascending KV key order by iterating strictly over [0x02] || addr[20].
func ListLiquidityStakeEntriesByAddress(ctx abi_common.VmContext, addr types.Address) ([]*LiquidityStakeEntry, error) {
	prefix := append([]byte{PrefixLiquidityStakeEntry}, addr[:]...)
	return listLiquidityStakeEntriesWithPrefix(ctx, prefix)
}

func listLiquidityStakeEntriesWithPrefix(ctx abi_common.VmContext, prefix []byte) ([]*LiquidityStakeEntry, error) {
	it, err := ctx.NewStorageIter(prefix)
	if err != nil {
		return nil, err
	}
	const keyLen = 1 + types.AddressSize + types.HashSize
	var out []*LiquidityStakeEntry
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) != keyLen {
			continue
		}
		var addr types.Address
		var id types.Hash
		copy(addr[:], k[1:1+types.AddressSize])
		copy(id[:], k[1+types.AddressSize:])
		entry := &LiquidityStakeEntry{StakeAddress: addr, Id: id}
		if decErr := ABI().UnpackVariable(entry, "liquidityStakeEntry", it.Value()); decErr != nil {
			_ = it.Close()
			return nil, decErr
		}
		out = append(out, entry)
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return nil, iterErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return out, nil
}
