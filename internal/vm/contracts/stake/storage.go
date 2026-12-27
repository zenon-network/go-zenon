// Package stake implements the StakeContract embedded contract
// (z1qxemdeddedxstakexxxxxxxxxxxxxxxxjv8v62) per spec/06 §6.
package stake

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

// StakeContract storage key prefix inside [0x04] (spec/06 §6).
const (
	PrefixStakeInfo byte = 0x01 // [0x01] || stakeAddress[20] || id[32] (53B)
)

// Canonical 4-byte FIPS-202 SHA3-256 method selectors for StakeContract (spec/06 §6).
var (
	SelectorStake         = [4]byte{0xd8, 0x02, 0x84, 0x5a} // Stake(int64)
	SelectorCancel        = [4]byte{0x5a, 0x92, 0xfe, 0x32} // Cancel(hash)
	SelectorUpdate        = abi_common.SelectorUpdate       // 0x20093ea6
	SelectorCollectReward = abi_common.SelectorCollectReward
)

const stakeABISchemaJSON = `[
	{"type":"function","name":"Stake","inputs":[
		{"name":"durationInSec","type":"int64"}
	]},
	{"type":"function","name":"Cancel","inputs":[
		{"name":"id","type":"hash"}
	]},
	{"type":"function","name":"Update","inputs":[]},
	{"type":"function","name":"CollectReward","inputs":[]},
	{"type":"variable","name":"stakeInfo","inputs":[
		{"name":"amount","type":"uint256"},
		{"name":"weightedAmount","type":"uint256"},
		{"name":"startTime","type":"int64"},
		{"name":"revokeTime","type":"int64"},
		{"name":"expirationTime","type":"int64"}
	]}
]`

var stakeABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(stakeABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("stake: invalid static ABI schema: %v", err))
	}
	return parsed
})

// ABI returns the immutable parsed ABI for StakeContract.
func ABI() abi.ABI {
	return stakeABIOnce()
}

// -----------------------------------------------------------------------------
// Storage Key Builders & CRUD Helpers (spec/06 §6)
// -----------------------------------------------------------------------------

// StakeInfoKey builds [0x01] || stakeAddress[20] || id[32] (53 bytes).
func StakeInfoKey(stakeAddress types.Address, id types.Hash) [1 + types.AddressSize + types.HashSize]byte {
	var k [1 + types.AddressSize + types.HashSize]byte
	k[0] = PrefixStakeInfo
	copy(k[1:1+types.AddressSize], stakeAddress[:])
	copy(k[1+types.AddressSize:], id[:])
	return k
}

// StakeInfo represents [0x01] || stakeAddress || id ->
// stakeInfo(uint256 amount, uint256 weightedAmount, int64 startTime, int64 revokeTime, int64 expirationTime).
type StakeInfo struct {
	StakeAddress   types.Address
	Id             types.Hash
	Amount         common.Uint256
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

// GetStakeInfo loads [0x01] || stakeAddress || id, returning vmerr.ErrDataNonExistent if absent.
func GetStakeInfo(ctx abi_common.VmContext, stakeAddress types.Address, id types.Hash) (*StakeInfo, error) {
	k := StakeInfoKey(stakeAddress, id)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	info := &StakeInfo{StakeAddress: stakeAddress, Id: id}
	if err := ABI().UnpackVariable(info, "stakeInfo", raw); err != nil {
		return nil, err
	}
	return info, nil
}

// SaveStakeInfo encodes and writes [0x01] || info.StakeAddress || info.Id.
func SaveStakeInfo(ctx abi_common.VmContext, info *StakeInfo) error {
	packed, err := ABI().PackVariable(
		"stakeInfo",
		info.Amount,
		info.WeightedAmount,
		info.StartTime,
		info.RevokeTime,
		info.ExpirationTime,
	)
	if err != nil {
		return err
	}
	k := StakeInfoKey(info.StakeAddress, info.Id)
	return ctx.SetStorage(k[:], packed)
}

// DeleteStakeInfo deletes [0x01] || stakeAddress || id.
func DeleteStakeInfo(ctx abi_common.VmContext, stakeAddress types.Address, id types.Hash) error {
	k := StakeInfoKey(stakeAddress, id)
	return ctx.DeleteStorage(k[:])
}

// ListStakeEntries returns all [0x01] || stakeAddress || id records in ascending KV key order.
func ListStakeEntries(ctx abi_common.VmContext) ([]*StakeInfo, error) {
	return listStakeEntriesWithPrefix(ctx, []byte{PrefixStakeInfo})
}

// ListStakeEntriesByAddress returns all [0x01] || addr || id records for addr
// in ascending KV key order by iterating strictly over [0x01] || addr[20].
func ListStakeEntriesByAddress(ctx abi_common.VmContext, addr types.Address) ([]*StakeInfo, error) {
	prefix := append([]byte{PrefixStakeInfo}, addr[:]...)
	return listStakeEntriesWithPrefix(ctx, prefix)
}

func listStakeEntriesWithPrefix(ctx abi_common.VmContext, prefix []byte) ([]*StakeInfo, error) {
	it, err := ctx.NewStorageIter(prefix)
	if err != nil {
		return nil, err
	}
	const keyLen = 1 + types.AddressSize + types.HashSize
	var out []*StakeInfo
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) != keyLen {
			continue
		}
		var addr types.Address
		var id types.Hash
		copy(addr[:], k[1:1+types.AddressSize])
		copy(id[:], k[1+types.AddressSize:])
		info := &StakeInfo{StakeAddress: addr, Id: id}
		if decErr := ABI().UnpackVariable(info, "stakeInfo", it.Value()); decErr != nil {
			_ = it.Close()
			return nil, decErr
		}
		out = append(out, info)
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

// ComputeWeightedAmount computes ((9 + months) * amount) / 10 mod 2^256 using
// exact 512-bit intermediate arithmetic (TruncDiv + legacy math.U256 ABI pack;
// spec/06 §6).
func ComputeWeightedAmount(amount common.Uint256, months uint64) (common.Uint256, error) {
	return abi_common.WrapMulDivUint256(amount, common.FromUint64(9+months), common.FromUint64(10))
}
