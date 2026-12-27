// Package plasma implements the PlasmaContract embedded contract
// (z1qxemdeddedxplasmaxxxxxxxxxxxxxxxxsctrp) per spec/06 §2.
package plasma

import (
	"errors"
	"fmt"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// PlasmaContract storage key prefixes inside [0x04] (spec/06 §2.1).
const (
	PrefixFusionInfo      byte = 0x01 // [0x01] || owner[20] || id[32] (53B)
	PrefixFusedAmount     byte = 0x02 // [0x02] || beneficiary[20] (21B, deleted when 0)
	PrefixPlasmaVariables byte = 0x03 // [0x03] (1B singleton)
)

// Canonical 4-byte FIPS-202 SHA3-256 method selectors for PlasmaContract (spec/06 §2.1).
var (
	SelectorFuse         = [4]byte{0x5a, 0xc9, 0x42, 0xe8} // Fuse(address)
	SelectorCancelFuse   = [4]byte{0xf9, 0xca, 0x9d, 0xc3} // CancelFuse(hash)
	SelectorSetVariables = [4]byte{0x15, 0xdb, 0x38, 0x94} // SetVariables(uint64,uint64,uint64,uint8,uint8)
)

const plasmaABISchemaJSON = `[
	{"type":"function","name":"Fuse","inputs":[
		{"name":"address","type":"address"}
	]},
	{"type":"function","name":"CancelFuse","inputs":[
		{"name":"id","type":"hash"}
	]},
	{"type":"function","name":"SetVariables","inputs":[
		{"name":"maxBasePlasmaInMomentum","type":"uint64"},
		{"name":"fusedPlasmaTarget","type":"uint64"},
		{"name":"powPlasmaTarget","type":"uint64"},
		{"name":"maxPriceChangePercent","type":"uint8"},
		{"name":"priceChangeDenominator","type":"uint8"}
	]},
	{"type":"variable","name":"fusionInfo","inputs":[
		{"name":"amount","type":"uint256"},
		{"name":"expirationHeight","type":"uint64"},
		{"name":"beneficiary","type":"address"}
	]},
	{"type":"variable","name":"fusedAmount","inputs":[
		{"name":"amount","type":"uint256"}
	]},
	{"type":"variable","name":"plasmaVariables","inputs":[
		{"name":"maxBasePlasmaInMomentum","type":"uint64"},
		{"name":"fusedPlasmaTarget","type":"uint64"},
		{"name":"powPlasmaTarget","type":"uint64"},
		{"name":"maxPriceChangePercent","type":"uint8"},
		{"name":"priceChangeDenominator","type":"uint8"}
	]}
]`

var plasmaABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(plasmaABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("plasma: invalid static ABI schema: %v", err))
	}
	return parsed
})

// ABI returns the immutable parsed ABI for PlasmaContract.
func ABI() abi.ABI {
	return plasmaABIOnce()
}

// -----------------------------------------------------------------------------
// Storage Key Builders & CRUD Helpers (spec/06 §2.1)
// -----------------------------------------------------------------------------

// FusionInfoKey builds [0x01] || owner[20] || id[32] (53 bytes).
func FusionInfoKey(owner types.Address, id types.Hash) [1 + types.AddressSize + types.HashSize]byte {
	var k [1 + types.AddressSize + types.HashSize]byte
	k[0] = PrefixFusionInfo
	copy(k[1:1+types.AddressSize], owner[:])
	copy(k[1+types.AddressSize:], id[:])
	return k
}

// FusionInfoOwnerPrefix builds [0x01] || owner[20] (21 bytes).
func FusionInfoOwnerPrefix(owner types.Address) [1 + types.AddressSize]byte {
	var k [1 + types.AddressSize]byte
	k[0] = PrefixFusionInfo
	copy(k[1:], owner[:])
	return k
}

// FusedAmountKey builds [0x02] || beneficiary[20] (21 bytes).
func FusedAmountKey(beneficiary types.Address) [1 + types.AddressSize]byte {
	var k [1 + types.AddressSize]byte
	k[0] = PrefixFusedAmount
	copy(k[1:], beneficiary[:])
	return k
}

// PlasmaVariablesKey returns the 1-byte singleton key [0x03].
func PlasmaVariablesKey() [1]byte {
	return [1]byte{PrefixPlasmaVariables}
}

// FusionInfo represents [0x01] || owner || id ->
// fusionInfo(uint256 amount, uint64 expirationHeight, address beneficiary).
type FusionInfo struct {
	Owner            types.Address
	Id               types.Hash
	Amount           common.Uint256
	ExpirationHeight uint64
	Beneficiary      types.Address
}

// FusedAmount represents [0x02] || beneficiary -> fusedAmount(uint256 amount).
type FusedAmount struct {
	Beneficiary types.Address
	Amount      common.Uint256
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

// GetFusionInfo loads [0x01] || owner || id, returning vmerr.ErrDataNonExistent if absent.
func GetFusionInfo(ctx abi_common.VmContext, owner types.Address, id types.Hash) (*FusionInfo, error) {
	k := FusionInfoKey(owner, id)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	info := &FusionInfo{Owner: owner, Id: id}
	if err := ABI().UnpackVariable(info, "fusionInfo", raw); err != nil {
		return nil, err
	}
	return info, nil
}

// SaveFusionInfo encodes and writes [0x01] || info.Owner || info.Id.
func SaveFusionInfo(ctx abi_common.VmContext, info *FusionInfo) error {
	packed, err := ABI().PackVariable("fusionInfo", info.Amount, info.ExpirationHeight, info.Beneficiary)
	if err != nil {
		return err
	}
	k := FusionInfoKey(info.Owner, info.Id)
	return ctx.SetStorage(k[:], packed)
}

// DeleteFusionInfo deletes [0x01] || owner || id.
func DeleteFusionInfo(ctx abi_common.VmContext, owner types.Address, id types.Hash) error {
	k := FusionInfoKey(owner, id)
	return ctx.DeleteStorage(k[:])
}

// GetFusedAmount loads [0x02] || beneficiary, returning 0 when absent.
func GetFusedAmount(ctx abi_common.VmContext, beneficiary types.Address) (common.Uint256, error) {
	k := FusedAmountKey(beneficiary)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil || !ok {
		return common.ZeroUint256(), err
	}
	var fa FusedAmount
	if err := ABI().UnpackVariable(&fa, "fusedAmount", raw); err != nil {
		return common.ZeroUint256(), err
	}
	return fa.Amount, nil
}

// putFusedAmount encodes and unconditionally writes [0x02] || beneficiary
// (32-byte BE ABI uint256), even when amount == 0, matching go-zenon Fuse.
func putFusedAmount(ctx abi_common.VmContext, beneficiary types.Address, amount common.Uint256) error {
	k := FusedAmountKey(beneficiary)
	packed, err := ABI().PackVariable("fusedAmount", amount)
	if err != nil {
		return err
	}
	return ctx.SetStorage(k[:], packed)
}

// SaveFusedAmount encodes and writes [0x02] || beneficiary (32-byte BE ABI uint256),
// or deletes [0x02] || beneficiary when amount == 0 (spec/06 §2.1, §2.2).
func SaveFusedAmount(ctx abi_common.VmContext, beneficiary types.Address, amount common.Uint256) error {
	if amount.IsZero() {
		k := FusedAmountKey(beneficiary)
		return ctx.DeleteStorage(k[:])
	}
	return putFusedAmount(ctx, beneficiary, amount)
}

// GetPlasmaVariables loads [0x03] plasmaVariables, returning the configured
// ProtocolParams defaults (4_200_000, 1_050_000, 1_050_000, 10, 20 on Alphanet)
// when absent (spec/06 §2.1).
func GetPlasmaVariables(ctx abi_common.VmContext) (pow.PlasmaVariables, error) {
	k := PlasmaVariablesKey()
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return pow.PlasmaVariables{}, err
	}
	if !ok {
		return pow.DefaultPlasmaVariablesFromParams(ctx.Params()), nil
	}
	var vars pow.PlasmaVariables
	if err := ABI().UnpackVariable(&vars, "plasmaVariables", raw); err != nil {
		return pow.PlasmaVariables{}, err
	}
	return vars, nil
}

// SavePlasmaVariables encodes and writes [0x03] plasmaVariables (160B ABI).
func SavePlasmaVariables(ctx abi_common.VmContext, vars pow.PlasmaVariables) error {
	packed, err := ABI().PackVariable(
		"plasmaVariables",
		vars.MaxBasePlasmaInMomentum,
		vars.FusedPlasmaTarget,
		vars.PowPlasmaTarget,
		vars.MaxPriceChangePercent,
		vars.PriceChangeDenominator,
	)
	if err != nil {
		return err
	}
	k := PlasmaVariablesKey()
	return ctx.SetStorage(k[:], packed)
}
