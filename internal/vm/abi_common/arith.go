package abi_common

import (
	"math/big"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

func defaultArithErr(err error) error {
	if err != nil {
		return err
	}
	return vmerr.ErrInvalidTokenOrAmount
}

// -----------------------------------------------------------------------------
// Spork-Gated Consensus Hardening Helpers (go-zenon PR #359 / #160 / #167)
//
// Used by the four embedded-contract arithmetic sites hardened post-
// DynamicPlasmaSpork in both go-zenon and go-zenon-v1:
//   - abi_common.AddReward (plus Liquidity.Update share conversion passed to AddReward)
//   - abi_common.DepositQsr
//   - token.Burn
//   - plasma.CancelFuse
// -----------------------------------------------------------------------------

// AddUint256 adds a + b under the active embedded-contract hardening policy:
//   - Pre-DynamicPlasmaSpork (legacy go-zenon math.U256 ABI packing):
//     wraps modulo 2^256 and returns nil.
//   - Post-DynamicPlasmaSpork (IsConsensusHardeningEnforced(ctx)):
//     returns overflowErr (defaulting to vmerr.ErrInvalidTokenOrAmount) on overflow.
func AddUint256(ctx VmContext, a, b common.Uint256, overflowErr error) (common.Uint256, error) {
	sum, ov := a.Add(b)
	if ov && IsConsensusHardeningEnforced(ctx) {
		return common.ZeroUint256(), defaultArithErr(overflowErr)
	}
	return sum, nil
}

// SubUint256 subtracts a - b under the active embedded-contract hardening policy:
//   - Pre-DynamicPlasmaSpork (legacy go-zenon math.U256 ABI packing):
//     wraps modulo 2^256 (two's complement) and returns nil.
//   - Post-DynamicPlasmaSpork (IsConsensusHardeningEnforced(ctx)):
//     returns underflowErr (defaulting to vmerr.ErrInvalidTokenOrAmount) on underflow.
func SubUint256(ctx VmContext, a, b common.Uint256, underflowErr error) (common.Uint256, error) {
	diff, uf := a.Sub(b)
	if uf && IsConsensusHardeningEnforced(ctx) {
		return common.ZeroUint256(), defaultArithErr(underflowErr)
	}
	return diff, nil
}

// FromBigIntUint256 converts an arbitrary-precision *big.Int to Uint256 under
// the active embedded-contract hardening policy:
//   - Always returns common.ErrNilBigInt if v == nil.
//   - Pre-DynamicPlasmaSpork: masks two's-complement modulo 2^256 (math.U256).
//   - Post-DynamicPlasmaSpork: returns boundsErr if v < 0 or v >= 2^256.
func FromBigIntUint256(ctx VmContext, v *big.Int, boundsErr error) (common.Uint256, error) {
	if v == nil {
		return common.ZeroUint256(), common.ErrNilBigInt
	}
	val, outOfRange := common.FromBigIntWrap(v)
	if outOfRange && IsConsensusHardeningEnforced(ctx) {
		return common.ZeroUint256(), defaultArithErr(boundsErr)
	}
	return val, nil
}

// -----------------------------------------------------------------------------
// Legacy math.U256 ABI-Pack Wrapping Helpers
//
// Used by embedded-contract storage/ABI-pack paths that wrap modulo 2^256 in
// go-zenon both pre- and post-DynamicPlasmaSpork (not hardened in go-zenon
// PR #359): Plasma.Fuse, Bridge.WrapToken, Liquidity.LiquidityStake,
// Stake.Stake, and Liquidity.Update remainder mints. Kept centralized here so a
// future coordinated spork can harden them across both clients in one place.
// -----------------------------------------------------------------------------

// WrapAddUint256 returns (a + b) mod 2^256 matching go-zenon math.U256 ABI packing.
func WrapAddUint256(a, b common.Uint256) common.Uint256 {
	sum, _ := a.Add(b)
	return sum
}

// WrapMulUint256 returns (a * b) mod 2^256 matching go-zenon math.U256 ABI packing.
func WrapMulUint256(a, b common.Uint256) common.Uint256 {
	prod, _ := a.Mul(b)
	return prod
}

// WrapMulDivUint256 returns floor((a * b) / d) mod 2^256 using exact 512-bit
// intermediate arithmetic, matching go-zenon *big.Int division + math.U256 ABI
// packing. Returns common.ErrDivisionByZero if d == 0.
func WrapMulDivUint256(a, b, d common.Uint256) (common.Uint256, error) {
	q, _, err := a.MulDivWrap(b, d)
	return q, err
}

// WrapFromBigIntUint256 returns (v mod 2^256) using two's-complement masking
// matching go-zenon math.U256 ABI packing. Returns common.ErrNilBigInt if v == nil.
func WrapFromBigIntUint256(v *big.Int) (common.Uint256, error) {
	if v == nil {
		return common.ZeroUint256(), common.ErrNilBigInt
	}
	val, _ := common.FromBigIntWrap(v)
	return val, nil
}
