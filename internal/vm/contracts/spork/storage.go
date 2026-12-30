// Package spork implements the SporkContract embedded contract
// (z1qxemdeddedxsp0rkxxxxxxxxxxxxxxxx956u48) per spec/06 §7.
package spork

import (
	"errors"
	"fmt"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// SporkContract storage key prefix inside [0x04] (spec/06 §7).
const (
	PrefixSporkInfo byte = 0x01 // [0x01] || id[32] (33B)
)

// Canonical 4-byte FIPS-202 SHA3-256 method selectors for SporkContract (spec/06 §7).
var (
	SelectorCreateSpork   = [4]byte{0xb6, 0x02, 0xe3, 0x11} // CreateSpork(string,string)
	SelectorActivateSpork = [4]byte{0x25, 0xc5, 0x4e, 0x96} // ActivateSpork(hash)
)

const sporkABISchemaJSON = `[
	{"type":"function","name":"CreateSpork","inputs":[
		{"name":"name","type":"string"},
		{"name":"description","type":"string"}
	]},
	{"type":"function","name":"ActivateSpork","inputs":[
		{"name":"id","type":"hash"}
	]},
	{"type":"variable","name":"sporkInfo","inputs":[
		{"name":"id","type":"hash"},
		{"name":"name","type":"string"},
		{"name":"description","type":"string"},
		{"name":"activated","type":"bool"},
		{"name":"enforcementHeight","type":"uint64"}
	]}
]`

var sporkABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(sporkABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("spork: invalid static ABI schema: %v", err))
	}
	return parsed
})

// ABI returns the immutable parsed ABI for SporkContract.
func ABI() abi.ABI {
	return sporkABIOnce()
}

// -----------------------------------------------------------------------------
// Storage Key Builders & CRUD Helpers (spec/06 §7)
// -----------------------------------------------------------------------------

// SporkInfoKey builds [0x01] || id[32] (33 bytes).
func SporkInfoKey(id types.Hash) [1 + types.HashSize]byte {
	var k [1 + types.HashSize]byte
	k[0] = PrefixSporkInfo
	copy(k[1:], id[:])
	return k
}

// SporkInfo represents [0x01] || id ->
// sporkInfo(hash id, string name, string description, bool activated, uint64 enforcementHeight).
type SporkInfo struct {
	Id                types.Hash
	Name              string
	Description       string
	Activated         bool
	EnforcementHeight uint64
}

// CreateSporkParam holds the decoded arguments of Spork.CreateSpork.
type CreateSporkParam struct {
	Name        string
	Description string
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

// GetSporkInfo loads [0x01] || id, returning vmerr.ErrDataNonExistent when absent.
func GetSporkInfo(ctx abi_common.VmContext, id types.Hash) (*SporkInfo, error) {
	k := SporkInfoKey(id)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	info := &SporkInfo{}
	if err := ABI().UnpackVariable(info, "sporkInfo", raw); err != nil {
		return nil, err
	}
	return info, nil
}

// SaveSporkInfo encodes and writes [0x01] || info.Id.
func SaveSporkInfo(ctx abi_common.VmContext, info *SporkInfo) error {
	packed, err := ABI().PackVariable(
		"sporkInfo",
		info.Id,
		info.Name,
		info.Description,
		info.Activated,
		info.EnforcementHeight,
	)
	if err != nil {
		return err
	}
	k := SporkInfoKey(info.Id)
	return ctx.SetStorage(k[:], packed)
}
