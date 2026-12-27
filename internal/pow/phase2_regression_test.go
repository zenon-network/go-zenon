package pow

import (
	"errors"
	"math"
	"math/big"
	"math/rand"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// TestPhase2_P211_BasePlasmaLookupOrderAndBlockTypeClassification verifies P2-11:
//  1. Embedded contract & method resolution occurs BEFORE the post-DP MaxDataLength check.
//  2. Canonical receive block types (1, 3, 5) return AccountBlockBasePlasma, while
//     other non-receive block types (0, 2, 4, 6+) follow the send path.
func TestPhase2_P211_BasePlasmaLookupOrderAndBlockTypeClassification(t *testing.T) {
	user := types.Address{0x00, 0xaa, 0xbb, 0xcc}
	peer := types.Address{0x00, 0xdd, 0xee, 0xff}
	dpMask := uint8(SporkBitDynamicPlasma)

	// 1. Oversized data (>16,384B) to an UNDEPLOYED contract (HTLC without HtlcSpork)
	//    MUST fail with ErrContractDoesntExist (NOT ErrABDataTooBig).
	oversized := make([]byte, MaxDataLength+64)
	copy(oversized[:4], selHtlcCreate[:])
	_, err := GetBasePlasmaForAccountBlock(&nom.AccountBlock{
		BlockType: nom.BlockTypeUserSend,
		Address:   user,
		ToAddress: types.HtlcContract,
		Data:      oversized,
	}, dpMask)
	if !errors.Is(err, ErrContractDoesntExist) {
		t.Fatalf("oversized call to undeployed contract err = %v, want ErrContractDoesntExist", err)
	}

	// 2. Oversized data (>16,384B) with an UNKNOWN method selector on a deployed
	//    contract MUST fail with ErrContractMethodNotFound (NOT ErrABDataTooBig).
	oversizedBadMethod := make([]byte, MaxDataLength+64)
	copy(oversizedBadMethod[:4], []byte{0xde, 0xad, 0xbe, 0xef})
	_, err = GetBasePlasmaForAccountBlock(&nom.AccountBlock{
		BlockType: nom.BlockTypeUserSend,
		Address:   user,
		ToAddress: types.PlasmaContract,
		Data:      oversizedBadMethod,
	}, dpMask)
	if !errors.Is(err, ErrContractMethodNotFound) {
		t.Fatalf("oversized call with unknown selector err = %v, want ErrContractMethodNotFound", err)
	}

	// 3. Oversized data (>16,384B) with a VALID method selector on a deployed
	//    contract MUST fail with ErrABDataTooBig under DynamicPlasma.
	oversizedValid := make([]byte, MaxDataLength+1)
	copy(oversizedValid[:4], selPlasmaFuse[:])
	_, err = GetBasePlasmaForAccountBlock(&nom.AccountBlock{
		BlockType: nom.BlockTypeUserSend,
		Address:   user,
		ToAddress: types.PlasmaContract,
		Data:      oversizedValid,
	}, dpMask)
	if !errors.Is(err, ErrABDataTooBig) {
		t.Fatalf("oversized call with valid selector err = %v, want ErrABDataTooBig", err)
	}

	// 4. Canonical receive classification (types 1, 3, 5) vs non-receive (0, 2, 4, 6, 99).
	for _, bt := range []uint64{nom.BlockTypeGenesisReceive, nom.BlockTypeUserReceive, nom.BlockTypeContractReceive} {
		p, err := GetBasePlasmaForAccountBlock(&nom.AccountBlock{
			BlockType: bt,
			Address:   user,
			ToAddress: peer,
			Data:      make([]byte, 100),
		}, dpMask)
		if err != nil || p != AccountBlockBasePlasma {
			t.Fatalf("receive blockType %d = (%d, %v), want (%d, nil)", bt, p, err, AccountBlockBasePlasma)
		}
	}
	for _, bt := range []uint64{0, nom.BlockTypeUserSend, nom.BlockTypeContractSend, 6, 99} {
		p, err := GetBasePlasmaForAccountBlock(&nom.AccountBlock{
			BlockType: bt,
			Address:   user,
			ToAddress: peer,
			Data:      make([]byte, 10),
		}, dpMask)
		want := AccountBlockBasePlasma + 10*ABByteDataPlasma
		if err != nil || p != want {
			t.Fatalf("send-path blockType %d = (%d, %v), want (%d, nil)", bt, p, err, want)
		}
	}
}

func refNextResourcePriceBig(price, used, target uint64, vars PlasmaVariables) uint64 {
	if used == target || target == 0 || vars.PriceChangeDenominator == 0 {
		return price
	}
	pBig := new(big.Int).SetUint64(price)
	uBig := new(big.Int).SetUint64(used)
	tBig := new(big.Int).SetUint64(target)

	diff := new(big.Int).Sub(uBig, tBig)
	num := new(big.Int).Mul(diff, pBig)
	n1, _ := common.FloorDivBig(num, tBig)
	delta, _ := common.FloorDivBig(n1, new(big.Int).SetUint64(uint64(vars.PriceChangeDenominator)))
	p1 := new(big.Int).Add(pBig, delta)

	hundred := big.NewInt(100)
	pct := big.NewInt(int64(vars.MaxPriceChangePercent))

	// pMin = floor(price * (100 - pct) / 100), preserving signed floor when pct > 100.
	pMinNum := new(big.Int).Mul(pBig, new(big.Int).Sub(hundred, pct))
	pMin, _ := common.FloorDivBig(pMinNum, hundred)

	pMaxNum := new(big.Int).Mul(pBig, new(big.Int).Add(hundred, pct))
	pMax := new(big.Int).Div(pMaxNum, hundred)

	if p1.Cmp(pMin) < 0 {
		p1 = pMin
	}
	if p1.Cmp(pMax) > 0 {
		p1 = pMax
	}
	minRes := new(big.Int).SetUint64(MinResourcePrice)
	if p1.Cmp(minRes) < 0 {
		p1 = minRes
	}
	if !p1.IsUint64() {
		return math.MaxUint64
	}
	return p1.Uint64()
}

// TestPhase2_P212_P214_NextResourcePriceExactDifferentialAndEdgeCases verifies:
//   - P2-12: used == target returns price directly (even < MinResourcePrice);
//     unclamped MaxPriceChangePercent > 100; clean uint64 overflow saturation.
//   - P2-14: fixed-width math/bits implementation matches exact math/big oracle
//     across 10,000 edge & randomized tuples with 0 heap allocations.
func TestPhase2_P212_P214_NextResourcePriceExactDifferentialAndEdgeCases(t *testing.T) {
	vars := DefaultPlasmaVariables()

	// 1. used == target returns price unchanged even when price < MinResourcePrice.
	for _, price := range []uint64{0, 1, 500, 999, MinResourcePrice, 12_345, math.MaxUint64} {
		if got := NextResourcePrice(price, vars.FusedPlasmaTarget, vars.FusedPlasmaTarget, vars); got != price {
			t.Fatalf("NextResourcePrice(price=%d, used==target) = %d, want %d", price, got, price)
		}
	}

	// 2. MaxPriceChangePercent > 100 is not clamped to 100.
	varsHighPct := PlasmaVariables{
		MaxBasePlasmaInMomentum: DefaultMaxBasePlasmaInMomentum,
		FusedPlasmaTarget:       100,
		PowPlasmaTarget:         100,
		MaxPriceChangePercent:   250,
		PriceChangeDenominator:  1,
	}
	// Step-up: used=400, target=100 -> delta = 3*price -> p1 = 4*price; pMax = floor(price * 350 / 100) = 3500.
	if got, want := NextResourcePrice(1000, 400, 100, varsHighPct), uint64(3500); got != want {
		t.Fatalf("pct=250 step-up = %d, want %d", got, want)
	}
	// Step-down: used=0, target=100 -> delta = -price -> p1 = 0 -> clamped to MinResourcePrice (1000).
	if got, want := NextResourcePrice(5000, 0, 100, varsHighPct), MinResourcePrice; got != want {
		t.Fatalf("pct=250 step-down = %d, want %d", got, want)
	}

	// 3. uint64 overflow matches go-zenon dp.NextResourcePrice ((*big.Int).Uint64() low-64-bit truncation).
	if got, want := NextResourcePrice(math.MaxUint64, 200, 100, vars), refNextResourcePriceBig(math.MaxUint64, 200, 100, vars); got != want {
		t.Fatalf("overflow step-up = %d, want %d", got, want)
	}
	if got, want := NextResourcePrice(math.MaxUint64, math.MaxUint64, 1, varsHighPct), refNextResourcePriceBig(math.MaxUint64, math.MaxUint64, 1, varsHighPct); got != want {
		t.Fatalf("extreme overflow step-up = %d, want %d", got, want)
	}

	// 4. Exhaustive edge + randomized differential parity vs exact math/big oracle.
	edgePrices := []uint64{0, 1, 500, 999, 1000, 1001, 1050, 1<<32 - 1, 1 << 62, math.MaxUint64 - 1, math.MaxUint64}
	edgeTargets := []uint64{1, 2, 3, 7, 100, DefaultFusedPlasmaTarget, 1 << 62, math.MaxUint64}
	edgePcts := []uint8{0, 1, 10, 99, 100, 101, 150, 255}
	edgeDenoms := []uint8{1, 2, 20, 100, 255}

	for _, price := range edgePrices {
		for _, target := range edgeTargets {
			useds := []uint64{0, 1, target - 1, target, target + 1, math.MaxUint64}
			if target == math.MaxUint64 {
				useds = []uint64{0, 1, target - 1, target}
			}
			for _, used := range useds {
				for _, pct := range edgePcts {
					for _, denom := range edgeDenoms {
						v := PlasmaVariables{
							MaxPriceChangePercent:  pct,
							PriceChangeDenominator: denom,
						}
						got := NextResourcePrice(price, used, target, v)
						want := refNextResourcePriceBig(price, used, target, v)
						if got != want {
							t.Fatalf("NextResourcePrice(price=%d, used=%d, target=%d, pct=%d, denom=%d) = %d, want %d",
								price, used, target, pct, denom, got, want)
						}
					}
				}
			}
		}
	}

	rng := rand.New(rand.NewSource(20261202))
	for i := 0; i < 10_000; i++ {
		price := rng.Uint64()
		used := rng.Uint64()
		target := rng.Uint64()
		if target == 0 {
			target = 1
		}
		v := PlasmaVariables{
			MaxPriceChangePercent:  uint8(rng.Intn(256)),
			PriceChangeDenominator: uint8(1 + rng.Intn(255)),
		}
		got := NextResourcePrice(price, used, target, v)
		want := refNextResourcePriceBig(price, used, target, v)
		if got != want {
			t.Fatalf("iter %d: NextResourcePrice(price=%d, used=%d, target=%d, pct=%d, denom=%d) = %d, want %d",
				i, price, used, target, v.MaxPriceChangePercent, v.PriceChangeDenominator, got, want)
		}
	}
}

func TestPhase2_P214_NextResourcePriceZeroAllocs(t *testing.T) {
	vars := DefaultPlasmaVariables()
	var sink uint64
	allocsDown := testing.AllocsPerRun(500, func() {
		sink ^= NextResourcePrice(25_000, 0, vars.FusedPlasmaTarget, vars)
	})
	allocsUp := testing.AllocsPerRun(500, func() {
		sink ^= NextResourcePrice(25_000, vars.MaxBasePlasmaInMomentum, vars.FusedPlasmaTarget, vars)
	})
	allocsEq := testing.AllocsPerRun(500, func() {
		sink ^= NextResourcePrice(25_000, vars.FusedPlasmaTarget, vars.FusedPlasmaTarget, vars)
	})
	_ = sink
	if allocsDown != 0 || allocsUp != 0 || allocsEq != 0 {
		t.Fatalf("NextResourcePrice allocs/op: down=%.1f up=%.1f eq=%.1f, want 0/0/0", allocsDown, allocsUp, allocsEq)
	}
}
