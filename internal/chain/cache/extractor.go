package cache

import (
	"bytes"
	"encoding/binary"
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const (
	// RollbackCacheSize is the number of trailing momentum heights whose
	// rollback patches are retained by ChainCache (spec/03 §4.2, spec/04 §3.2).
	RollbackCacheSize uint64 = 100

	// MomentumStore / AccountStore / Embedded contract key prefixes (spec/03 §4.2).
	nomPrefixAccountState   byte = 0x03 // [0x03] || addr[20] || acctKey
	acctPrefixContractStore byte = 0x04 // [0x04] || contractKey
	acctKeyChainPlasma      byte = 0x05 // [0x05]
	plasmaPrefixFusedAmount byte = 0x02 // [0x02] || beneficiary[20]
	sporkPrefixInfo         byte = 0x01 // [0x01] || sporkId[32]

	// Exact logical nom key lengths for cache-mirrored state:
	//   Beneficiary Fused QSR: [0x03] || PlasmaContract[20] || [0x04] || [0x02] || beneficiary[20] = 43B
	//   Account ChainPlasma:   [0x03] || addr[20] || [0x05]                                        = 22B
	//   Spork Info:            [0x03] || SporkContract[20]  || [0x04] || [0x01] || sporkId[32]     = 55B
	nomKeyLenBeneficiaryQsr = 1 + types.AddressSize + 1 + 1 + types.AddressSize
	nomKeyLenChainPlasma    = 1 + types.AddressSize + 1
	nomKeyLenSpork          = 1 + types.AddressSize + 1 + 1 + types.HashSize

	cacheKeyLenAccountHeight = 2 + types.AddressSize + 8 // 30B
	cacheKeyLenSporkHeight   = 2 + types.HashSize + 8    // 42B
)

// Exact ChainCache logical key prefixes (spec/03 §4.2).
var (
	// PrefixBeneficiaryFusedQsr stores minimal BE fused QSR per beneficiary & height:
	// [0x03, 0x00] || beneficiary[20] || be_u64(height) (30B).
	PrefixBeneficiaryFusedQsr = [2]byte{0x03, 0x00}

	// PrefixChainPlasma stores minimal BE cumulative ChainPlasma per account & height:
	// [0x03, 0x01] || addr[20] || be_u64(height) (30B).
	PrefixChainPlasma = [2]byte{0x03, 0x01}

	// PrefixSpork stores ABI-packed SporkInfo bytes per sporkId & height:
	// [0x04, 0x00] || sporkId[32] || be_u64(height) (42B).
	PrefixSpork = [2]byte{0x04, 0x00}
)

// ChainCache sentinel errors.
var (
	ErrNilEngine       = errors.New("cache: nil storage engine")
	ErrNilSource       = errors.New("cache: nil momentum source")
	ErrInvalidNomValue = errors.New("cache: invalid 32-byte nom amount value")
)

// BeneficiaryQsrPrefix builds the 22-byte prefix [0x03, 0x00] || addr[20].
func BeneficiaryQsrPrefix(addr types.Address) [22]byte {
	var out [22]byte
	out[0] = PrefixBeneficiaryFusedQsr[0]
	out[1] = PrefixBeneficiaryFusedQsr[1]
	copy(out[2:22], addr[:])
	return out
}

// BeneficiaryQsrKey builds the 30-byte key [0x03, 0x00] || addr[20] || be_u64(height).
func BeneficiaryQsrKey(addr types.Address, height uint64) [30]byte {
	var out [30]byte
	out[0] = PrefixBeneficiaryFusedQsr[0]
	out[1] = PrefixBeneficiaryFusedQsr[1]
	copy(out[2:22], addr[:])
	binary.BigEndian.PutUint64(out[22:30], height)
	return out
}

// ChainPlasmaPrefix builds the 22-byte prefix [0x03, 0x01] || addr[20].
func ChainPlasmaPrefix(addr types.Address) [22]byte {
	var out [22]byte
	out[0] = PrefixChainPlasma[0]
	out[1] = PrefixChainPlasma[1]
	copy(out[2:22], addr[:])
	return out
}

// ChainPlasmaKey builds the 30-byte key [0x03, 0x01] || addr[20] || be_u64(height).
func ChainPlasmaKey(addr types.Address, height uint64) [30]byte {
	var out [30]byte
	out[0] = PrefixChainPlasma[0]
	out[1] = PrefixChainPlasma[1]
	copy(out[2:22], addr[:])
	binary.BigEndian.PutUint64(out[22:30], height)
	return out
}

// SporkPrefix builds the 34-byte prefix [0x04, 0x00] || sporkId[32].
func SporkPrefix(id types.Hash) [34]byte {
	var out [34]byte
	out[0] = PrefixSpork[0]
	out[1] = PrefixSpork[1]
	copy(out[2:34], id[:])
	return out
}

// SporkKey builds the 42-byte key [0x04, 0x00] || sporkId[32] || be_u64(height).
func SporkKey(id types.Hash, height uint64) [42]byte {
	var out [42]byte
	out[0] = PrefixSpork[0]
	out[1] = PrefixSpork[1]
	copy(out[2:34], id[:])
	binary.BigEndian.PutUint64(out[34:42], height)
	return out
}

// NomBeneficiaryQsrKey builds the 43-byte nom MomentumStore key for a
// beneficiary's PlasmaContract fusedAmount(uint256) entry.
func NomBeneficiaryQsrKey(beneficiary types.Address) [nomKeyLenBeneficiaryQsr]byte {
	var out [nomKeyLenBeneficiaryQsr]byte
	out[0] = nomPrefixAccountState
	copy(out[1:21], types.PlasmaContract[:])
	out[21] = acctPrefixContractStore
	out[22] = plasmaPrefixFusedAmount
	copy(out[23:43], beneficiary[:])
	return out
}

// NomChainPlasmaKey builds the 22-byte nom MomentumStore key for an account's
// cumulative ChainPlasma ([0x03] || addr[20] || [0x05]).
func NomChainPlasmaKey(addr types.Address) [nomKeyLenChainPlasma]byte {
	var out [nomKeyLenChainPlasma]byte
	out[0] = nomPrefixAccountState
	copy(out[1:21], addr[:])
	out[21] = acctKeyChainPlasma
	return out
}

// NomSporkKey builds the 55-byte nom MomentumStore key for a SporkContract
// sporkInfo entry ([0x03] || SporkContract[20] || [0x04] || [0x01] || id[32]).
func NomSporkKey(id types.Hash) [nomKeyLenSpork]byte {
	var out [nomKeyLenSpork]byte
	out[0] = nomPrefixAccountState
	copy(out[1:21], types.SporkContract[:])
	out[21] = acctPrefixContractStore
	out[22] = sporkPrefixInfo
	copy(out[23:55], id[:])
	return out
}

type nomKeyKind uint8

const (
	nomKindNone nomKeyKind = iota
	nomKindBeneficiaryQsr
	nomKindChainPlasma
	nomKindSpork
)

// cacheExtractor translates a nom MomentumStore Patch at a given height into
// the corresponding height-versioned ChainCache Patch.
type cacheExtractor struct {
	height       uint64
	out          *storage.Patch
	lookupPlasma func(addr types.Address) ([]byte, bool, error)
	onPlasma     func(addr types.Address, minimal []byte)
	onPrefixPut  func(pref [22]byte, height uint64)
}

// classifyNomKeyInto writes the translated cache key into caller-owned dst
// without heap-escaping a local array.
func (e *cacheExtractor) classifyNomKeyInto(nomKey []byte, dst *[cacheKeyLenSporkHeight]byte) (n int, addr types.Address, kind nomKeyKind) {
	if len(nomKey) == 0 || nomKey[0] != nomPrefixAccountState {
		return 0, types.ZeroAddress, nomKindNone
	}

	switch len(nomKey) {
	case nomKeyLenBeneficiaryQsr:
		if nomKey[21] == acctPrefixContractStore &&
			nomKey[22] == plasmaPrefixFusedAmount &&
			bytes.Equal(nomKey[1:21], types.PlasmaContract[:]) {
			copy(addr[:], nomKey[23:43])
			dst[0] = PrefixBeneficiaryFusedQsr[0]
			dst[1] = PrefixBeneficiaryFusedQsr[1]
			copy(dst[2:22], addr[:])
			binary.BigEndian.PutUint64(dst[22:30], e.height)
			return cacheKeyLenAccountHeight, addr, nomKindBeneficiaryQsr
		}

	case nomKeyLenChainPlasma:
		if nomKey[21] == acctKeyChainPlasma {
			copy(addr[:], nomKey[1:21])
			dst[0] = PrefixChainPlasma[0]
			dst[1] = PrefixChainPlasma[1]
			copy(dst[2:22], addr[:])
			binary.BigEndian.PutUint64(dst[22:30], e.height)
			return cacheKeyLenAccountHeight, addr, nomKindChainPlasma
		}

	case nomKeyLenSpork:
		if nomKey[21] == acctPrefixContractStore &&
			nomKey[22] == sporkPrefixInfo &&
			bytes.Equal(nomKey[1:21], types.SporkContract[:]) {
			dst[0] = PrefixSpork[0]
			dst[1] = PrefixSpork[1]
			copy(dst[2:34], nomKey[23:55])
			binary.BigEndian.PutUint64(dst[34:42], e.height)
			return cacheKeyLenSporkHeight, types.ZeroAddress, nomKindSpork
		}
	}

	return 0, types.ZeroAddress, nomKindNone
}

// Put translates a nom Put mutation into a height-versioned ChainCache Put.
// Amount entries (BeneficiaryFusedQsr and ChainPlasma) are decoded from exact
// 32-byte big-endian encodings and stored as minimal big-endian bytes (0 -> []).
// When lookupPlasma is set, unchanged ChainPlasma rows are skipped cleanly.
func (e *cacheExtractor) Put(nomKey, nomVal []byte) error {
	var keyBuf [cacheKeyLenSporkHeight]byte
	n, addr, kind := e.classifyNomKeyInto(nomKey, &keyBuf)
	if kind == nomKindNone {
		return nil
	}
	cacheKey := keyBuf[:n]
	if kind == nomKindSpork {
		e.out.Put(cacheKey, nomVal)
		return nil
	}
	if len(nomVal) != 32 {
		return ErrInvalidNomValue
	}
	var b32 [32]byte
	copy(b32[:], nomVal)
	minimal := common.FromBytes32(b32).ToMinimalBytes()

	if kind == nomKindChainPlasma && e.lookupPlasma != nil {
		curVal, hasCur, err := e.lookupPlasma(addr)
		if err != nil {
			return err
		}
		if len(minimal) == 0 {
			if !hasCur || len(curVal) == 0 {
				return nil
			}
		} else if hasCur && bytes.Equal(curVal, minimal) {
			return nil
		}
		if e.onPlasma != nil {
			e.onPlasma(addr, minimal)
		}
	}

	e.out.Put(cacheKey, minimal)
	if e.onPrefixPut != nil && (kind == nomKindBeneficiaryQsr || kind == nomKindChainPlasma) {
		var pref [22]byte
		copy(pref[:], cacheKey[:22])
		e.onPrefixPut(pref, e.height)
	}
	return nil
}

// Delete translates a nom Delete mutation into a present empty-slice zero-marker
// at the current height (NEVER a tombstone deletion!). Because ChainCache uses
// PreserveEmptyValues=true, findValue at heights >= h hits this empty marker
// and stops with 0/deleted instead of falling back to stale pre-delete history.
func (e *cacheExtractor) Delete(nomKey []byte) error {
	var keyBuf [cacheKeyLenSporkHeight]byte
	n, addr, kind := e.classifyNomKeyInto(nomKey, &keyBuf)
	if kind == nomKindNone {
		return nil
	}
	cacheKey := keyBuf[:n]
	if kind == nomKindChainPlasma && e.lookupPlasma != nil {
		curVal, hasCur, err := e.lookupPlasma(addr)
		if err != nil {
			return err
		}
		if !hasCur || len(curVal) == 0 {
			return nil
		}
		if e.onPlasma != nil {
			e.onPlasma(addr, []byte{})
		}
	}
	e.out.Put(cacheKey, []byte{})
	if e.onPrefixPut != nil && (kind == nomKindBeneficiaryQsr || kind == nomKindChainPlasma) {
		var pref [22]byte
		copy(pref[:], cacheKey[:22])
		e.onPrefixPut(pref, e.height)
	}
	return nil
}

// ExtractPatch extracts all ChainCache-tracked mutations from a nom momentum
// Patch at height without deep-cloning nomPatch entries.
func ExtractPatch(height uint64, nomPatch *storage.Patch) (*storage.Patch, error) {
	return extractPatch(height, nomPatch, nil, nil, nil)
}

func extractPatch(
	height uint64,
	nomPatch *storage.Patch,
	lookupPlasma func(addr types.Address) ([]byte, bool, error),
	onPlasma func(addr types.Address, minimal []byte),
	onPrefixPut func(pref [22]byte, height uint64),
) (*storage.Patch, error) {
	ex := &cacheExtractor{
		height:       height,
		out:          storage.NewPatch(),
		lookupPlasma: lookupPlasma,
		onPlasma:     onPlasma,
		onPrefixPut:  onPrefixPut,
	}
	if nomPatch == nil || nomPatch.Len() == 0 {
		return ex.out, nil
	}
	err := nomPatch.ForEach(func(key, value []byte, deleted bool) error {
		if deleted {
			return ex.Delete(key)
		}
		return ex.Put(key, value)
	})
	if err != nil {
		return nil, err
	}
	return ex.out, nil
}
