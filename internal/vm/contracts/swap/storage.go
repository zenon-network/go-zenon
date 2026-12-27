// Package swap implements the SwapContract embedded contract
// (z1qxemdeddedxswapxxxxxxxxxxxxxxxxxxl4yww) per spec/07 §2.
package swap

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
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

// Swap message type codes (spec/07 §2, spec/06 §3.2).
const (
	SwapCodeRetrieveAssets       uint8 = 1
	SwapCodeRetrieveLegacyPillar uint8 = 2
)

const (
	swapSigHeader              = "Zenon secp256k1 signature:" // 26 bytes = 0x1a
	swapRetrieveAssetsMsgPref  = "ZNN swap retrieve assets "
	swapRetrieveLegacyMsgPref  = "ZNN swap retrieve legacy pillar "
	swapSigRecoveryHeaderStart = 31
	swapSigRecoveryHeaderEnd   = 34
)

// Canonical 4-byte FIPS-202 SHA3-256 method selector for SwapContract (spec/07 §2).
var (
	SelectorRetrieveAssets = [4]byte{0x47, 0xf1, 0x2c, 0x81} // RetrieveAssets(string,string)
)

const swapABISchemaJSON = `[
	{"type":"function","name":"RetrieveAssets","inputs":[
		{"name":"publicKey","type":"string"},
		{"name":"signature","type":"string"}
	]},
	{"type":"variable","name":"swapEntry","inputs":[
		{"name":"znn","type":"uint256"},
		{"name":"qsr","type":"uint256"}
	]}
]`

var swapABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(swapABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("swap: invalid static ABI schema: %v", err))
	}
	return parsed
})

// ABI returns the immutable parsed ABI for SwapContract.
func ABI() abi.ABI {
	return swapABIOnce()
}

// -----------------------------------------------------------------------------
// Storage Key & CRUD Helpers (spec/07 §2)
// -----------------------------------------------------------------------------

// SwapEntryKey returns the BARE 32-byte keyIdHash key inside [0x04] with ZERO
// prefix byte (spec/07 §2).
func SwapEntryKey(keyIdHash types.Hash) [types.HashSize]byte {
	return [types.HashSize]byte(keyIdHash)
}

// SwapEntry represents bare keyIdHash[32] -> swapEntry(uint256 znn, uint256 qsr).
// Claimed entries are overwritten with (0, 0) and never deleted (spec/07 §2).
type SwapEntry struct {
	KeyIdHash types.Hash
	Znn       common.Uint256
	Qsr       common.Uint256
}

// RetrieveAssetsParam holds the decoded arguments for Swap.RetrieveAssets.
type RetrieveAssetsParam struct {
	PublicKey string
	Signature string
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

// GetSwapEntry loads bare keyIdHash[32], returning vmerr.ErrDataNonExistent if absent.
func GetSwapEntry(ctx abi_common.VmContext, keyIdHash types.Hash) (*SwapEntry, error) {
	k := SwapEntryKey(keyIdHash)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	entry := &SwapEntry{KeyIdHash: keyIdHash}
	if err := ABI().UnpackVariable(entry, "swapEntry", raw); err != nil {
		return nil, err
	}
	return entry, nil
}

// SaveSwapEntry encodes and writes bare keyIdHash[32] -> swapEntry(znn, qsr).
// Never deletes zero entries (spec/07 §2).
func SaveSwapEntry(ctx abi_common.VmContext, entry *SwapEntry) error {
	packed, err := ABI().PackVariable("swapEntry", entry.Znn, entry.Qsr)
	if err != nil {
		return err
	}
	k := SwapEntryKey(entry.KeyIdHash)
	return ctx.SetStorage(k[:], packed)
}

// -----------------------------------------------------------------------------
// Swap Signature Verification & Decay Schedule (spec/07 §2)
// -----------------------------------------------------------------------------

// CheckSwapSignature executes the exact ordered Swap signature verification from
// spec/07 §2:
//  1. Decode pubKeyStr via base64.StdEncoding (strips \r/\n, tolerates non-zero pad bits);
//     decode error or len != 65 -> vmerr.ErrInvalidB64Decode.
//  2. Decode sigStr via base64.StdEncoding; decode error -> vmerr.ErrInvalidB64Decode;
//     len != 65 -> vmerr.ErrInvalidSignature.
//  3. Build Bitcoin-style double-SHA256 preimage with raw pubKeyStr and 1-byte
//     uint8(len(body) & 0xff) length prefix.
//  4. Recover 65B uncompressed secp256k1 pubkey using v = sig[0] - 31 (accepting high-S)
//     and require exact byte equality with pubKeyBytes (vmerr.ErrInvalidSignature).
//  5. Return keyIdHash = SHA256(RIPEMD160(SHA256(CompressPubkey33(pubKeyBytes)))).
func CheckSwapSignature(swapCode uint8, sender types.Address, pubKeyStr, sigStr string) (types.Hash, error) {
	pubKeyBytes, err := base64.StdEncoding.DecodeString(pubKeyStr)
	if err != nil || len(pubKeyBytes) != 65 {
		return types.ZeroHash, vmerr.ErrInvalidB64Decode
	}
	sigBytes, err := base64.StdEncoding.DecodeString(sigStr)
	if err != nil {
		return types.ZeroHash, vmerr.ErrInvalidB64Decode
	}
	if len(sigBytes) != 65 {
		return types.ZeroHash, vmerr.ErrInvalidSignature
	}

	var msgPrefix string
	switch swapCode {
	case SwapCodeRetrieveAssets:
		msgPrefix = swapRetrieveAssetsMsgPref
	case SwapCodeRetrieveLegacyPillar:
		msgPrefix = swapRetrieveLegacyMsgPref
	default:
		return types.ZeroHash, vmerr.ErrInvalidSwapCode
	}

	if sigBytes[0] < swapSigRecoveryHeaderStart || sigBytes[0] > swapSigRecoveryHeaderEnd {
		return types.ZeroHash, vmerr.ErrInvalidSignature
	}

	body := msgPrefix + pubKeyStr + " " + sender.String()
	preimage := make([]byte, 0, 1+len(swapSigHeader)+1+len(body))
	preimage = append(preimage, byte(len(swapSigHeader))) // 0x1a
	preimage = append(preimage, swapSigHeader...)
	preimage = append(preimage, uint8(len(body)&0xff))
	preimage = append(preimage, body...)

	h1 := sha256.Sum256(preimage)
	digest := sha256.Sum256(h1[:])

	var recSig [65]byte
	copy(recSig[0:64], sigBytes[1:65])
	recSig[64] = sigBytes[0] - swapSigRecoveryHeaderStart

	recovered, err := crypto.RecoverPubkey(digest[:], recSig[:])
	if err != nil || !bytes.Equal(recovered[:], pubKeyBytes) {
		return types.ZeroHash, vmerr.ErrInvalidSignature
	}

	comp33, err := crypto.CompressPubkey(pubKeyBytes)
	if err != nil {
		return types.ZeroHash, vmerr.ErrInvalidSignature
	}
	h160 := crypto.Hash160(comp33[:])
	return types.Hash(sha256.Sum256(h160[:])), nil
}

// DecayPercentage returns the remaining claimable percentage in [0, 100] at
// epoch per spec/07 §2:
//   - e < 90: 100%
//   - e >= 90: numTicks = (e - 90 + 1) / 30; pct = max(0, 100 - 10 * numTicks)
//     (90..118 -> 100%, 119..148 -> 90%, ..., 359..388 -> 10%, >= 389 -> 0%).
func DecayPercentage(epoch uint64, params *common.ProtocolParams) uint64 {
	cfg := abi_common.ResolveParams(params).Config()
	start := cfg.SwapDecayStartEpoch
	tick := cfg.SwapDecayTickEpochs
	stepPct := cfg.SwapDecayPercentPerTick
	if epoch < start || tick == 0 || stepPct == 0 {
		return 100
	}
	delta := epoch - start
	// Avoid uint64 overflow when computing (epoch - start + 1) / tick.
	numTicks := delta / tick
	if delta%tick == tick-1 {
		numTicks++
	}
	maxTicks := (100 + stepPct - 1) / stepPct
	if numTicks >= maxTicks {
		return 0
	}
	loss := numTicks * stepPct
	if loss >= 100 {
		return 0
	}
	return 100 - loss
}

// ApplyDecay scales (znn, qsr) by DecayPercentage(epoch, params) / 100 using
// exact 512-bit MulDiv (TruncDiv toward 0; spec/07 §2).
func ApplyDecay(epoch uint64, znn, qsr common.Uint256, params *common.ProtocolParams) (znnOut, qsrOut common.Uint256) {
	pct := DecayPercentage(epoch, params)
	if pct == 100 {
		return znn, qsr
	}
	if pct == 0 {
		return common.ZeroUint256(), common.ZeroUint256()
	}
	num := common.FromUint64(pct)
	den := common.FromUint64(100)
	znnOut, _ = znn.MulDiv(num, den)
	qsrOut, _ = qsr.MulDiv(num, den)
	return znnOut, qsrOut
}
