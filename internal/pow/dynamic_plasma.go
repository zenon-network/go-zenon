package pow

import (
	"encoding/binary"
	"errors"
	"math"
	"math/bits"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// Dynamic Plasma pricing and variable constants (spec/04 §1.2.2, spec/06 §2.1-2.2).
const (
	MinResourcePrice uint64 = 1_000
	PriceScaleFactor uint64 = 1_000

	DefaultMaxBasePlasmaInMomentum uint64 = 4_200_000
	MinMaxBasePlasmaInMomentum     uint64 = 210_000
	MaxMaxBasePlasmaInMomentum     uint64 = 2_100_000_000

	DefaultFusedPlasmaTarget uint64 = 1_050_000
	DefaultPowPlasmaTarget   uint64 = 1_050_000

	DefaultMaxPriceChangePercent  uint8 = 10
	MinPriceChangePercent         uint8 = 1
	MaxPriceChangePercentLimit    uint8 = 100
	DefaultPriceChangeDenominator uint8 = 20
	MinPriceChangeDenominator     uint8 = 1
	MaxPriceChangeDenominator     uint8 = 100

	plasmaVariablesABISize = 5 * 32 // 5 packed 32-byte ABI words = 160 bytes
)

// Dynamic Plasma sentinel errors (spec/04 §1.2.2, spec/05 §2.1).
var (
	ErrForbiddenParam     = errors.New("forbidden parameter")
	ErrUnpackError        = errors.New("invalid unpack method data")
	ErrBlockPriceSame     = errors.New("block has the same price")
	ErrBlockPriceWorse    = errors.New("block has a worse price")
	ErrBlockPriceTooSmall = errors.New("block price is too small")
)

// PlasmaVariables holds the Dynamic Plasma controller parameters stored at [0x03]
// in PlasmaContract as ABI variable plasmaVariables(uint64,uint64,uint64,uint8,uint8).
type PlasmaVariables struct {
	MaxBasePlasmaInMomentum uint64
	FusedPlasmaTarget       uint64
	PowPlasmaTarget         uint64
	MaxPriceChangePercent   uint8
	PriceChangeDenominator  uint8
}

// DefaultPlasmaVariables returns the canonical spec/04 §1.2.2 default controller variables.
func DefaultPlasmaVariables() PlasmaVariables {
	return PlasmaVariables{
		MaxBasePlasmaInMomentum: DefaultMaxBasePlasmaInMomentum,
		FusedPlasmaTarget:       DefaultFusedPlasmaTarget,
		PowPlasmaTarget:         DefaultPowPlasmaTarget,
		MaxPriceChangePercent:   DefaultMaxPriceChangePercent,
		PriceChangeDenominator:  DefaultPriceChangeDenominator,
	}
}

// DefaultPlasmaVariablesFromParams returns the default Dynamic Plasma controller
// variables configured in params (or canonical spec/04 §1.2.2 defaults when
// params is nil).
func DefaultPlasmaVariablesFromParams(params *common.ProtocolParams) PlasmaVariables {
	if params == nil {
		return DefaultPlasmaVariables()
	}
	cfg := params.Config()
	return PlasmaVariables{
		MaxBasePlasmaInMomentum: cfg.DefaultMaxBasePlasmaInMomentum,
		FusedPlasmaTarget:       cfg.DefaultFusedPlasmaTarget,
		PowPlasmaTarget:         cfg.DefaultPowPlasmaTarget,
		MaxPriceChangePercent:   cfg.DefaultMaxPriceChangePercent,
		PriceChangeDenominator:  cfg.DefaultPriceChangeDenominator,
	}
}

// Named Dynamic Plasma throughput profiles (spec/04 §1.2.2 bounds).
const (
	PlasmaProfileDefault = "default" // 20 TPS cap (4.2M), 5 TPS fused target (1.05M)
	PlasmaProfileFlat    = "flat"    // 120 TPS cap (25.2M), 100 TPS fused target (21.0M)
	PlasmaProfileStress  = "stress"  // 120 TPS cap (25.2M), 50 TPS fused target (10.5M)
	PlasmaProfileHigh    = "high"    // 150 TPS cap (31.5M), 120 TPS fused target (25.2M)
)

// PlasmaVariablesForProfile resolves a named throughput profile ("default",
// "flat", "stress", or "high") case-insensitively.
func PlasmaVariablesForProfile(name string) (PlasmaVariables, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case PlasmaProfileDefault:
		return DefaultPlasmaVariables(), true
	case PlasmaProfileFlat:
		return PlasmaVariables{
			MaxBasePlasmaInMomentum: 25_200_000, // 1,200 simple sends / 10s = 120 TPS hard cap
			FusedPlasmaTarget:       21_000_000, // 1,000 simple sends / 10s = 100 TPS target (floor price at 100 TPS)
			PowPlasmaTarget:         1_050_000,  // 50 sends / 10s = 5 TPS target
			MaxPriceChangePercent:   DefaultMaxPriceChangePercent,
			PriceChangeDenominator:  DefaultPriceChangeDenominator,
		}, true
	case PlasmaProfileStress:
		return PlasmaVariables{
			MaxBasePlasmaInMomentum: 25_200_000, // 1,200 simple sends / 10s = 120 TPS hard cap
			FusedPlasmaTarget:       10_500_000, // 500 sends / 10s = 50 TPS target (100 TPS triggers DP surges)
			PowPlasmaTarget:         1_050_000,  // 50 sends / 10s = 5 TPS target
			MaxPriceChangePercent:   DefaultMaxPriceChangePercent,
			PriceChangeDenominator:  DefaultPriceChangeDenominator,
		}, true
	case PlasmaProfileHigh:
		return PlasmaVariables{
			MaxBasePlasmaInMomentum: 31_500_000, // 1,500 simple sends / 10s = 150 TPS hard cap
			FusedPlasmaTarget:       25_200_000, // 1,200 simple sends / 10s = 120 TPS target
			PowPlasmaTarget:         1_050_000,  // 50 sends / 10s = 5 TPS target
			MaxPriceChangePercent:   DefaultMaxPriceChangePercent,
			PriceChangeDenominator:  DefaultPriceChangeDenominator,
		}, true
	default:
		return PlasmaVariables{}, false
	}
}

// Validate checks all PlasmaVariables bounds in the exact spec/06 §2.2 SetVariables order.
func (v PlasmaVariables) Validate() error {
	if v.MaxBasePlasmaInMomentum < MinMaxBasePlasmaInMomentum ||
		v.MaxBasePlasmaInMomentum > MaxMaxBasePlasmaInMomentum {
		return ErrForbiddenParam
	}
	if v.FusedPlasmaTarget > v.MaxBasePlasmaInMomentum ||
		v.PowPlasmaTarget > v.MaxBasePlasmaInMomentum-v.FusedPlasmaTarget {
		return ErrForbiddenParam
	}
	if v.FusedPlasmaTarget < 1 || v.PowPlasmaTarget < 1 {
		return ErrForbiddenParam
	}
	if v.MaxPriceChangePercent < MinPriceChangePercent ||
		v.MaxPriceChangePercent > MaxPriceChangePercentLimit {
		return ErrForbiddenParam
	}
	if v.PriceChangeDenominator < MinPriceChangeDenominator ||
		v.PriceChangeDenominator > MaxPriceChangeDenominator {
		return ErrForbiddenParam
	}
	return nil
}

// EncodeABI encodes v into its canonical 160-byte ABI representation matching
// plasmaVariables(uint64,uint64,uint64,uint8,uint8).
func (v PlasmaVariables) EncodeABI() []byte {
	out := make([]byte, plasmaVariablesABISize)
	binary.BigEndian.PutUint64(out[24:32], v.MaxBasePlasmaInMomentum)
	binary.BigEndian.PutUint64(out[56:64], v.FusedPlasmaTarget)
	binary.BigEndian.PutUint64(out[88:96], v.PowPlasmaTarget)
	out[127] = v.MaxPriceChangePercent
	out[159] = v.PriceChangeDenominator
	return out
}

// DecodeABI decodes a 160-byte ABI-encoded plasmaVariables(uint64,uint64,uint64,uint8,uint8)
// value, following Zenon ABI Quirk 3 (reading the low bytes of each 32-byte word).
func DecodeABI(data []byte) (PlasmaVariables, error) {
	if len(data) != plasmaVariablesABISize {
		return PlasmaVariables{}, ErrUnpackError
	}
	return PlasmaVariables{
		MaxBasePlasmaInMomentum: binary.BigEndian.Uint64(data[24:32]),
		FusedPlasmaTarget:       binary.BigEndian.Uint64(data[56:64]),
		PowPlasmaTarget:         binary.BigEndian.Uint64(data[88:96]),
		MaxPriceChangePercent:   data[127],
		PriceChangeDenominator:  data[159],
	}, nil
}

// ActivePrices resolves the active (P_F, P_W) resource prices supplied by a parent momentum:
// (1000, 1000) when parentVersion < 2, else (parentNextFusion, parentNextWork) (spec/04 §1.2.2).
func ActivePrices(parentVersion, parentNextFusion, parentNextWork uint64) (pF, pW uint64) {
	if parentVersion < 2 {
		return MinResourcePrice, MinResourcePrice
	}
	return parentNextFusion, parentNextWork
}

// PriceValue computes exact F * P_W + W * P_F in Uint256 arithmetic (at most 129 bits,
// zero overflow, 0 allocs/op, spec/04 §1.2.2 equation #1).
func PriceValue(fusedPlasma, powPlasma, pF, pW uint64) common.Uint256 {
	fTerm, _ := common.FromUint64(fusedPlasma).Mul(common.FromUint64(pW))
	wTerm, _ := common.FromUint64(powPlasma).Mul(common.FromUint64(pF))
	sum, _ := fTerm.Add(wTerm)
	return sum
}

// ValidPrice checks the Dynamic Plasma minimum-price inequality (spec/04 §1.2.2 equation #2):
//
//	priceValue(b) * 21_000 >= floor(21_000 * pF / 1_000) * pW * basePlasma
//
// All intermediates fit in at most 197 bits (exact Uint256, zero overflow, 0 allocs/op).
func ValidPrice(fusedPlasma, difficulty, basePlasma, pF, pW uint64, isDP bool) bool {
	w := PoWPlasma(difficulty, isDP)
	pv := PriceValue(fusedPlasma, w, pF, pW)

	lhs, _ := pv.Mul(common.FromUint64(AccountBlockBasePlasma))

	numPF, _ := common.FromUint64(AccountBlockBasePlasma).Mul(common.FromUint64(pF))
	scaledPF, _, _ := numPF.DivMod(common.FromUint64(PriceScaleFactor))
	rhs1, _ := scaledPF.Mul(common.FromUint64(pW))
	rhs, _ := rhs1.Mul(common.FromUint64(basePlasma))

	return lhs.Cmp(rhs) >= 0
}

// HigherPrice compares the effective unit price of block a against block b via exact
// cross-multiplication R_a = priceValue(a) * bBase vs R_b = priceValue(b) * aBase
// (at most 193 bits, exact Uint256, zero overflow, 0 allocs/op, spec/04 §1.2.2 equation #3).
//
// Returns (+1, nil) if a > b, (0, ErrBlockPriceSame) if a == b, or (-1, ErrBlockPriceWorse) if a < b.
func HigherPrice(aFused, aDiff, aBase, bFused, bDiff, bBase, pF, pW uint64, isDP bool) (int, error) {
	pvA := PriceValue(aFused, PoWPlasma(aDiff, isDP), pF, pW)
	pvB := PriceValue(bFused, PoWPlasma(bDiff, isDP), pF, pW)

	rA, _ := pvA.Mul(common.FromUint64(bBase))
	rB, _ := pvB.Mul(common.FromUint64(aBase))

	switch rA.Cmp(rB) {
	case 1:
		return 1, nil
	case 0:
		return 0, ErrBlockPriceSame
	default:
		return -1, ErrBlockPriceWorse
	}
}

// ComputeBasePlasma attributes a block's basePlasma into (baseFused, baseWork)
// conserving baseFused + baseWork == basePlasma for all user blocks and (0, 0)
// for embedded blocks (spec/04 §1.2.2 equation #4):
//   - isEmbedded:       (0, 0)
//   - difficulty == 0:  (basePlasma, 0)
//   - fusedPlasma == 0: (0, basePlasma)
//   - mixed:            f = F*P_W, p = W*P_F, B_F = floor(f*B / (f+p)), B_W = B - B_F.
func ComputeBasePlasma(isEmbedded bool, fusedPlasma, difficulty, basePlasma, pF, pW uint64, isDP bool) (baseFused, baseWork uint64) {
	if isEmbedded {
		return 0, 0
	}
	if difficulty == 0 {
		return basePlasma, 0
	}
	if fusedPlasma == 0 {
		return 0, basePlasma
	}

	w := PoWPlasma(difficulty, isDP)
	f, _ := common.FromUint64(fusedPlasma).Mul(common.FromUint64(pW))
	p, _ := common.FromUint64(w).Mul(common.FromUint64(pF))
	denom, _ := f.Add(p)
	if denom.IsZero() {
		return 0, basePlasma
	}

	num, _ := f.Mul(common.FromUint64(basePlasma))
	bfU256, _, _ := num.DivMod(denom)
	bf, _ := bfU256.Uint64()
	return bf, basePlasma - bf
}

// div128By64 computes floor((hi*2^64 + lo) / d) as a 128-bit unsigned quotient
// (qHi, qLo) without overflow or heap allocation (requires d > 0).
func div128By64(hi, lo, d uint64) (qHi, qLo uint64) {
	qHi, rem := bits.Div64(0, hi, d)
	qLo, _ = bits.Div64(rem, lo, d)
	return qHi, qLo
}

// negFloorDivMag128 computes |FloorDiv(-(hi*2^64 + lo), d)| = ceil((hi*2^64 + lo) / d)
// for a 128-bit magnitude whose quotient fits in uint64 (requires hi < d).
func negFloorDivMag128(hi, lo, d uint64) uint64 {
	q, r := bits.Div64(hi, lo, d)
	if r != 0 {
		q++
	}
	return q
}

// negFloorDivMag64 computes |FloorDiv(-a, d)| = ceil(a / d) for unsigned a, d > 0.
func negFloorDivMag64(a, d uint64) uint64 {
	q := a / d
	if a%d != 0 {
		q++
	}
	return q
}

// NextResourcePrice computes the next momentum's fusion or work resource price
// using exact Euclidean FloorDiv toward -infinity in fixed-width 128-bit
// arithmetic (0 allocs/op, spec/04 §1.2.2 equation #5, spec/10 §3 #1, P2-12, P2-14):
//
//	n1    = FloorDiv((used - target) * price, target)
//	delta = FloorDiv(n1, vars.PriceChangeDenominator)
//	p1    = price + delta
//	pMin  = floor(price * (100 - maxPct) / 100)
//	pMax  = floor(price * (100 + maxPct) / 100)
//	out   = max(MinResourcePrice, min(max(p1, pMin), pMax))
//
// When used == target (or target == 0 / denominator == 0), returns price unchanged.
func NextResourcePrice(price, used, target uint64, vars PlasmaVariables) uint64 {
	if used == target || target == 0 || vars.PriceChangeDenominator == 0 {
		return price
	}

	pct := uint64(vars.MaxPriceChangePercent)
	denom := uint64(vars.PriceChangeDenominator)

	if used < target {
		// Step-down: diff = target - used in [1, target], so diff*price < target*2^64
		// (numHi < target) and m1 = ceil(diff*price / target) <= price <= MaxUint64.
		diff := target - used
		numHi, numLo := bits.Mul64(diff, price)
		m1 := negFloorDivMag128(numHi, numLo, target)
		deltaMag := negFloorDivMag64(m1, denom)
		p1 := price - deltaMag

		if pct < 100 {
			pMinHi, pMinLo := bits.Mul64(price, 100-pct)
			pMin, _ := bits.Div64(pMinHi, pMinLo, 100)
			if p1 < pMin {
				p1 = pMin
			}
		}
		if p1 < MinResourcePrice {
			return MinResourcePrice
		}
		return p1
	}

	// Step-up: diff = used - target >= 1; full 128-bit exact division & upper-bound clamp.
	diff := used - target
	numHi, numLo := bits.Mul64(diff, price)
	n1Hi, n1Lo := div128By64(numHi, numLo, target)
	deltaHi, deltaLo := div128By64(n1Hi, n1Lo, denom)

	p1Lo, carry := bits.Add64(price, deltaLo, 0)
	p1Hi := deltaHi + carry

	pmHi, pmLo := bits.Mul64(price, 100+pct)
	pMaxHi, pMaxLo := div128By64(pmHi, pmLo, 100)

	outHi, outLo := p1Hi, p1Lo
	if p1Hi > pMaxHi || (p1Hi == pMaxHi && p1Lo > pMaxLo) {
		outHi, outLo = pMaxHi, pMaxLo
	}
	// Saturate at math.MaxUint64 when nextPrice exceeds uint64 (#159, matching
	// go-zenon dp.nextResourcePrice !nextPriceBig.IsUint64()).
	if outHi != 0 {
		return math.MaxUint64
	}
	if outLo < MinResourcePrice {
		return MinResourcePrice
	}
	return outLo
}
