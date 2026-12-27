package supervisor

import (
	"bytes"
	"math/big"
	"reflect"
	"sort"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/accelerator"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/htlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/liquidity"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/ptlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/sentinel"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/swap"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
)

// This file checks the ABI codec (internal/codec/abi, L2) against the real
// embedded-contract schemas (internal/vm, L6). The layer DAG (test/dag) forbids
// codec tests from importing vm, so the check lives here: supervisor already
// depends on the codec, abi_common and all twelve contracts.

// abiLegacyHeadSize is the pre-LUP-143 unchecked sum, recomputed from the
// exported Type fields.
func abiLegacyHeadSize(args abi.Arguments) int {
	total := 0
	for _, a := range args {
		if a.Type.T == abi.ArrayTy {
			total += a.Type.Size * 32
		} else {
			total += 32
		}
	}
	return total
}

func abiZeroValues(args abi.Arguments) []any {
	vals := make([]any, len(args))
	for i, a := range args {
		vals[i] = reflect.Zero(a.Type.GoType()).Interface()
	}
	return vals
}

// abiHeadSizeOnWire returns the tuple head size the codec computes for args,
// read back from its own encoding (Arguments.headSize is unexported). A `bytes`
// probe is prepended: as the first length-prefixed argument its offset word
// leads the encoding and is written while the tail is still empty, so the word
// is exactly the head size of probe+args, 32 bytes more than that of args.
func abiHeadSizeOnWire(t *testing.T, where string, args abi.Arguments) int {
	t.Helper()
	probe, err := abi.NewType("bytes")
	if err != nil {
		t.Fatalf("%s: NewType(bytes): %v", where, err)
	}
	probed := append(abi.Arguments{{Name: "headSizeProbe", Type: probe}}, args...)
	packed, err := probed.Pack(abiZeroValues(probed)...)
	if err != nil {
		t.Fatalf("%s: headSize: Pack(probe + zero values): %v", where, err)
	}
	if len(packed) < 32 {
		t.Fatalf("%s: headSize: probe encoding is %d bytes, no offset word", where, len(packed))
	}
	off := new(big.Int).SetBytes(packed[:32])
	if !off.IsInt64() || off.Int64() < 32 {
		t.Fatalf("%s: headSize: probe offset word %x", where, packed[:32])
	}
	return int(off.Int64()) - 32
}

// TestABIHeadSizeEmbeddedContractsUnchanged checks that the LUP-143 (#11)
// head-size checks leave every real embedded-contract ABI exactly as before:
// all schemas still parse, headSize equals the old unchecked sum, and each
// method/variable still packs, unpacks and re-packs byte-identically with no
// trailing bytes.
func TestABIHeadSizeEmbeddedContractsUnchanged(t *testing.T) {
	t.Parallel()

	contracts := map[string]func() abi.ABI{
		"common":      abi_common.CommonABI,
		"accelerator": accelerator.ABI,
		"bridge":      bridge.ABI,
		"htlc":        htlc.ABI,
		"liquidity":   liquidity.ABI,
		"pillar":      pillar.ABI,
		"plasma":      plasma.ABI,
		"ptlc":        ptlc.ABI,
		"sentinel":    sentinel.ABI,
		"spork":       spork.ABI,
		"stake":       stake.ABI,
		"swap":        swap.ABI,
		"token":       token.ABI,
	}

	checkArgs := func(t *testing.T, where string, args abi.Arguments) {
		t.Helper()
		got := abiHeadSizeOnWire(t, where, args)
		if want := abiLegacyHeadSize(args); got != want {
			t.Fatalf("%s: headSize = %d, legacy sum %d", where, got, want)
		}
		if len(args) == 0 {
			return
		}
		packed, err := args.Pack(abiZeroValues(args)...)
		if err != nil {
			t.Fatalf("%s: Pack(zero values): %v", where, err)
		}
		if len(packed) < got {
			t.Fatalf("%s: packed %d bytes, shorter than %d-byte head", where, len(packed), got)
		}
		vals, err := args.UnpackValues(packed)
		if err != nil {
			t.Fatalf("%s: UnpackValues: %v", where, err)
		}
		repacked, err := args.Pack(vals...)
		if err != nil {
			t.Fatalf("%s: re-Pack: %v", where, err)
		}
		if !bytes.Equal(packed, repacked) {
			t.Fatalf("%s: re-pack differs:\n%x\n%x", where, packed, repacked)
		}
	}

	parsedAny, methods, variables := 0, 0, 0
	for name, load := range contracts {
		parsed := load()
		if len(parsed.Methods)+len(parsed.Variables) == 0 {
			t.Fatalf("%s: ABI is empty (static schema failed to parse?)", name)
		}
		parsedAny++

		methodNames := make([]string, 0, len(parsed.Methods))
		for n := range parsed.Methods {
			methodNames = append(methodNames, n)
		}
		sort.Strings(methodNames)
		for _, mn := range methodNames {
			m := parsed.Methods[mn]
			where := name + "." + mn
			checkArgs(t, where, m.Inputs)

			call, err := parsed.PackMethod(mn, abiZeroValues(m.Inputs)...)
			if err != nil {
				t.Fatalf("%s: PackMethod: %v", where, err)
			}
			trailing, err := abi.HasTrailingBytes(&m, call)
			if err != nil || trailing {
				t.Fatalf("%s: HasTrailingBytes = %v, %v", where, trailing, err)
			}
			methods++
		}
		for vn, v := range parsed.Variables {
			checkArgs(t, name+"/var "+vn, v.Inputs)
			variables++
		}
	}
	if parsedAny != len(contracts) {
		t.Fatalf("checked %d of %d contract ABIs", parsedAny, len(contracts))
	}
	t.Logf("checked %d contract ABIs: %d methods, %d variables", parsedAny, methods, variables)
}
