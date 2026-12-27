package pow

import (
	"context"
	"encoding/binary"
	"errors"
	"math/bits"

	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const (
	// NonceSize is the fixed byte length of an AccountBlock PoW nonce (spec/04 §1.1).
	NonceSize = nom.NonceSize
	// PoWDifficultyPerPlasma is the PoW difficulty required per unit of PoW plasma.
	PoWDifficultyPerPlasma uint64 = 1_500
)

// ErrNonceExhausted is returned if MinePoWNonce exhausts the entire 64-bit nonce space.
var ErrNonceExhausted = errors.New("pow: nonce space exhausted")

// GetDataHash computes SHA3-256(address[0..20] || previousHash[0..32]) using a
// stack-allocated 52-byte buffer (0 allocs/op, spec/04 §1.1).
func GetDataHash(address types.Address, previousHash types.Hash) types.Hash {
	var buf [types.AddressSize + types.HashSize]byte
	copy(buf[:types.AddressSize], address[:])
	copy(buf[types.AddressSize:], previousHash[:])
	return types.Hash(crypto.SHA3256(buf[:]))
}

// GetPoWDigest computes SHA3-256(nonce[0..8] || dataHash[0..32]) using a
// stack-allocated 40-byte buffer (0 allocs/op, spec/04 §1.1).
func GetPoWDigest(nonce nom.Nonce, dataHash types.Hash) types.Hash {
	var buf [NonceSize + types.HashSize]byte
	copy(buf[:NonceSize], nonce.Data[:])
	copy(buf[NonceSize:], dataHash[:])
	return types.Hash(crypto.SHA3256(buf[:]))
}

// GetTargetByDifficulty computes the standard unsigned PoW acceptance threshold
// T_unsigned(D) = (2^64 - floor(2^64 / D)) mod 2^64 for D >= 1, and 0 for D == 0.
// Used for mempool admission, mining, and post-DynamicPlasmaSpork blocks (spec/04 §1.1).
func GetTargetByDifficulty(difficulty uint64) uint64 {
	if difficulty <= 1 {
		return 0
	}
	q, _ := bits.Div64(1, 0, difficulty)
	return 0 - q
}

// GetTargetByDifficultyLegacy computes the pre-DynamicPlasmaSpork signed-wrap PoW
// threshold (PR #346, spec/04 §1.1) used only when verifying in-momentum blocks
// with D >= 2^63 before DynamicPlasmaSpork activates:
//   - D < 2^63: identical to GetTargetByDifficulty(D).
//   - D == 2^64 - 1 (m == 1): 0 (every nonce passes).
//   - 2^63 <= D <= 2^64 - 2: m = 2^64 - D, returns floor(2^64 / m).
func GetTargetByDifficultyLegacy(difficulty uint64) uint64 {
	if difficulty < (1 << 63) {
		return GetTargetByDifficulty(difficulty)
	}
	m := 0 - difficulty
	if m == 1 {
		return 0
	}
	q, _ := bits.Div64(1, 0, m)
	return q
}

// CheckPoWNonce verifies block's PoW nonce against the standard unsigned target
// (le_u64(powDigest[0..8]) >= GetTargetByDifficulty(block.Difficulty), 0 allocs/op).
// Returns true immediately when block.Difficulty == 0; returns false if block is nil.
func CheckPoWNonce(block *nom.AccountBlock) bool {
	if block == nil {
		return false
	}
	if block.Difficulty == 0 {
		return true
	}
	dataHash := GetDataHash(block.Address, block.PreviousHash)
	digest := GetPoWDigest(block.Nonce, dataHash)
	val := binary.LittleEndian.Uint64(digest[:8])
	return val >= GetTargetByDifficulty(block.Difficulty)
}

// CheckPoWNonceLegacy verifies block's PoW nonce against the PR #346 legacy
// signed-wrap target (le_u64(powDigest[0..8]) >= GetTargetByDifficultyLegacy(block.Difficulty),
// 0 allocs/op). Returns true immediately when block.Difficulty == 0; false if block is nil.
func CheckPoWNonceLegacy(block *nom.AccountBlock) bool {
	if block == nil {
		return false
	}
	if block.Difficulty == 0 {
		return true
	}
	dataHash := GetDataHash(block.Address, block.PreviousHash)
	digest := GetPoWDigest(block.Nonce, dataHash)
	val := binary.LittleEndian.Uint64(digest[:8])
	return val >= GetTargetByDifficultyLegacy(block.Difficulty)
}

// MinePoWNonce searches sequentially for an 8-byte nonce satisfying
// le_u64(GetPoWDigest(nonce, GetDataHash(addr, prevHash))[0..8]) >= GetTargetByDifficulty(difficulty).
// Respects ctx cancellation.
func MinePoWNonce(ctx context.Context, addr types.Address, prevHash types.Hash, difficulty uint64) (nom.Nonce, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nom.Nonce{}, err
	}
	if difficulty <= 1 {
		return nom.Nonce{}, nil
	}

	target := GetTargetByDifficulty(difficulty)
	dataHash := GetDataHash(addr, prevHash)

	var buf [NonceSize + types.HashSize]byte
	copy(buf[NonceSize:], dataHash[:])

	for ctr := uint64(0); ; ctr++ {
		if ctr&0xfff == 0 {
			if err := ctx.Err(); err != nil {
				return nom.Nonce{}, err
			}
		}
		binary.LittleEndian.PutUint64(buf[:NonceSize], ctr)
		digest := crypto.SHA3256(buf[:])
		if binary.LittleEndian.Uint64(digest[:8]) >= target {
			var nonce nom.Nonce
			copy(nonce.Data[:], buf[:NonceSize])
			return nonce, nil
		}
		if ctr == ^uint64(0) {
			return nom.Nonce{}, ErrNonceExhausted
		}
	}
}
