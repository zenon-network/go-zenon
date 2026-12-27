// Package htlc implements the HtlcContract embedded contract
// (z1qxemdeddedxhtlcxxxxxxxxxxxxxxxxxygecvw) per spec/07 §3.
package htlc

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// HtlcContract storage key prefixes inside [0x04] (spec/07 §3).
const (
	PrefixHtlcInfo            byte = 0x01 // [0x01] || id[32] (33B)
	PrefixHtlcProxyUnlockInfo byte = 0x02 // [0x02] || addr[20] (21B, missing -> true, never deleted)
)

// Supported HTLC hash types and constants (spec/07 §3).
const (
	HashTypeSHA3          uint8 = 0
	HashTypeSHA256        uint8 = 1
	HashDigestSize              = 32
	MaxPreimageSizePostDP       = 255
)

// Canonical 4-byte FIPS-202 SHA3-256 method selectors for HtlcContract (spec/07 §3).
var (
	SelectorCreate           = [4]byte{0x5c, 0x7e, 0x71, 0x10} // Create(address,int64,uint8,uint8,bytes)
	SelectorReclaim          = [4]byte{0x7e, 0x00, 0x3c, 0x8d} // Reclaim(hash)
	SelectorUnlock           = [4]byte{0xd3, 0x37, 0x91, 0xd3} // Unlock(hash,bytes)
	SelectorDenyProxyUnlock  = [4]byte{0xe1, 0x7c, 0x39, 0xed} // DenyProxyUnlock()
	SelectorAllowProxyUnlock = [4]byte{0x57, 0x75, 0x8f, 0x10} // AllowProxyUnlock()
)

const htlcABISchemaJSON = `[
	{"type":"function","name":"Create","inputs":[
		{"name":"hashLocked","type":"address"},
		{"name":"expirationTime","type":"int64"},
		{"name":"hashType","type":"uint8"},
		{"name":"keyMaxSize","type":"uint8"},
		{"name":"hashLock","type":"bytes"}
	]},
	{"type":"function","name":"Reclaim","inputs":[
		{"name":"id","type":"hash"}
	]},
	{"type":"function","name":"Unlock","inputs":[
		{"name":"id","type":"hash"},
		{"name":"preimage","type":"bytes"}
	]},
	{"type":"function","name":"DenyProxyUnlock","inputs":[]},
	{"type":"function","name":"AllowProxyUnlock","inputs":[]},
	{"type":"variable","name":"htlcInfo","inputs":[
		{"name":"timeLocked","type":"address"},
		{"name":"hashLocked","type":"address"},
		{"name":"tokenStandard","type":"tokenStandard"},
		{"name":"amount","type":"uint256"},
		{"name":"expirationTime","type":"int64"},
		{"name":"hashType","type":"uint8"},
		{"name":"keyMaxSize","type":"uint8"},
		{"name":"hashLock","type":"bytes"}
	]},
	{"type":"variable","name":"htlcProxyUnlockInfo","inputs":[
		{"name":"allowed","type":"bool"}
	]}
]`

var htlcABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(htlcABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("htlc: invalid static ABI schema: %v", err))
	}
	return parsed
})

// ABI returns the immutable parsed ABI for HtlcContract.
func ABI() abi.ABI {
	return htlcABIOnce()
}

// -----------------------------------------------------------------------------
// Storage Keys, Records & CRUD Helpers (spec/07 §3)
// -----------------------------------------------------------------------------

// HtlcInfoKey builds [0x01] || id[32] (33 bytes).
func HtlcInfoKey(id types.Hash) [1 + types.HashSize]byte {
	var k [1 + types.HashSize]byte
	k[0] = PrefixHtlcInfo
	copy(k[1:], id[:])
	return k
}

// HtlcProxyUnlockKey builds [0x02] || addr[20] (21 bytes).
func HtlcProxyUnlockKey(addr types.Address) [1 + types.AddressSize]byte {
	var k [1 + types.AddressSize]byte
	k[0] = PrefixHtlcProxyUnlockInfo
	copy(k[1:], addr[:])
	return k
}

// HtlcInfo represents [0x01] || id -> htlcInfo(...).
type HtlcInfo struct {
	Id             types.Hash
	TimeLocked     types.Address
	HashLocked     types.Address
	TokenStandard  types.ZenonTokenStandard
	Amount         common.Uint256
	ExpirationTime int64
	HashType       uint8
	KeyMaxSize     uint8
	HashLock       []byte
}

// CreateParam holds decoded arguments for Htlc.Create.
type CreateParam struct {
	HashLocked     types.Address
	ExpirationTime int64
	HashType       uint8
	KeyMaxSize     uint8
	HashLock       []byte
}

// UnlockParam holds decoded arguments for Htlc.Unlock.
type UnlockParam struct {
	Id       types.Hash
	Preimage []byte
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

// GetHtlcInfo loads [0x01] || id, returning vmerr.ErrDataNonExistent if absent.
func GetHtlcInfo(ctx abi_common.VmContext, id types.Hash) (*HtlcInfo, error) {
	k := HtlcInfoKey(id)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	info := &HtlcInfo{Id: id}
	if err := ABI().UnpackVariable(info, "htlcInfo", raw); err != nil {
		return nil, err
	}
	return info, nil
}

// SaveHtlcInfo encodes and writes [0x01] || info.Id.
func SaveHtlcInfo(ctx abi_common.VmContext, info *HtlcInfo) error {
	packed, err := ABI().PackVariable(
		"htlcInfo",
		info.TimeLocked,
		info.HashLocked,
		info.TokenStandard,
		info.Amount,
		info.ExpirationTime,
		info.HashType,
		info.KeyMaxSize,
		info.HashLock,
	)
	if err != nil {
		return err
	}
	k := HtlcInfoKey(info.Id)
	return ctx.SetStorage(k[:], packed)
}

// DeleteHtlcInfo deletes [0x01] || id.
func DeleteHtlcInfo(ctx abi_common.VmContext, id types.Hash) error {
	k := HtlcInfoKey(id)
	return ctx.DeleteStorage(k[:])
}

// GetProxyUnlockStatus loads [0x02] || addr, defaulting to true when absent
// (3-state proxy unlock: absent -> true, explicit false, explicit true; spec/07 §3).
func GetProxyUnlockStatus(ctx abi_common.VmContext, addr types.Address) (bool, error) {
	k := HtlcProxyUnlockKey(addr)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil || !ok {
		return true, err
	}
	var allowed bool
	if err := ABI().UnpackVariable(&allowed, "htlcProxyUnlockInfo", raw); err != nil {
		return false, err
	}
	return allowed, nil
}

// SaveProxyUnlockStatus writes [0x02] || addr -> htlcProxyUnlockInfo(allowed)
// (never deleted; spec/07 §3).
func SaveProxyUnlockStatus(ctx abi_common.VmContext, addr types.Address, allowed bool) error {
	packed, err := ABI().PackVariable("htlcProxyUnlockInfo", allowed)
	if err != nil {
		return err
	}
	k := HtlcProxyUnlockKey(addr)
	return ctx.SetStorage(k[:], packed)
}

// ComputeHashDigest computes the 32-byte HTLC hash lock digest for hashType
// (0 = FIPS-202 SHA3-256, 1 = SHA-256).
func ComputeHashDigest(hashType uint8, preimage []byte) ([32]byte, error) {
	switch hashType {
	case HashTypeSHA3:
		return crypto.SHA3256(preimage), nil
	case HashTypeSHA256:
		return sha256.Sum256(preimage), nil
	default:
		return [32]byte{}, vmerr.ErrInvalidHashType
	}
}
