//go:build bendrules

package bend_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const (
	plasmaTraceRelPath      = "test/bend/plasma/trace.bend"
	plasmaDefaultRandomSeed = int64(20260403)
	maxPlasmaBatchLines     = 350

	plasmaSporkActivationDelay uint64 = 6
	plasmaSporkInfoPrefix      byte   = 0x01
)

// Canonical 4-byte selectors for PlasmaContract methods verified during spork_chk
// invariant checks against real pow.GetBasePlasmaForAccountBlock (spec/06 §2).
var (
	plasmaSelFuse         = [4]byte{0x5a, 0xc9, 0x42, 0xe8} // Fuse(address)
	plasmaSelSetVariables = [4]byte{0x15, 0xdb, 0x38, 0x94} // SetVariables(uint64,uint64,uint64,uint8,uint8)
)

// -----------------------------------------------------------------------------
// Scaled algebraic bridges onto real production internal/pow & internal/chain
// -----------------------------------------------------------------------------

func parsePlasmaBool(s string) (bool, error) {
	switch s {
	case "1", "true", "True":
		return true, nil
	case "0", "false", "False":
		return false, nil
	default:
		return false, fmt.Errorf("invalid bool %q", s)
	}
}

func powTargetUnsignedScaled(modW, d uint64) (uint64, string, error) {
	if modW < 2 || modW&(modW-1) != 0 {
		return 0, "", fmt.Errorf("pow_u requires power-of-2 mod_w >= 2, got %d", modW)
	}
	if d >= modW {
		return 0, "", fmt.Errorf("pow_u requires d < mod_w (d=%d mod_w=%d)", d, modW)
	}
	m := bits.TrailingZeros64(modW)
	shift := uint(64 - m)
	if d <= 1 {
		t := pow.GetTargetByDifficulty(d)
		var checkErr string
		if t != 0 {
			checkErr = fmt.Sprintf("GetTargetByDifficulty(%d) = %d, want 0", d, t)
		}
		return t, checkErr, nil
	}
	scaledD := d << shift
	rawT := pow.GetTargetByDifficulty(scaledD)
	q := 0 - rawT
	res := modW - q

	var checkErr string
	prevT := pow.GetTargetByDifficulty((d - 1) << shift)
	if rawT < prevT {
		checkErr = fmt.Sprintf("GetTargetByDifficulty not monotonic: T(%d)=%d < T(%d)=%d", scaledD, rawT, (d-1)<<shift, prevT)
	}
	return res, checkErr, nil
}

func powTargetLegacyScaled(halfW, d uint64) (uint64, string, error) {
	if halfW < 2 || halfW&(halfW-1) != 0 || halfW > (1<<62) {
		return 0, "", fmt.Errorf("pow_l requires power-of-2 half_w in [2, 2^62], got %d", halfW)
	}
	modW := halfW << 1
	if d >= modW {
		return 0, "", fmt.Errorf("pow_l requires d < 2*half_w (d=%d mod_w=%d)", d, modW)
	}
	m := bits.TrailingZeros64(modW)
	shift := uint(64 - m)

	if d <= 1 {
		t := pow.GetTargetByDifficultyLegacy(d)
		var checkErr string
		if t != 0 {
			checkErr = fmt.Sprintf("GetTargetByDifficultyLegacy(%d) = %d, want 0", d, t)
		}
		return t, checkErr, nil
	}
	if d < halfW {
		scaledD := d << shift
		rawT := pow.GetTargetByDifficultyLegacy(scaledD)
		unsignedT := pow.GetTargetByDifficulty(scaledD)
		var checkErr string
		if rawT != unsignedT {
			checkErr = fmt.Sprintf("legacy target disagrees with unsigned below 2^63: D=%d leg=%d uns=%d", scaledD, rawT, unsignedT)
		}
		q := 0 - rawT
		return modW - q, checkErr, nil
	}
	if d == modW-1 {
		// m == 1 corresponds directly to D = 2^64 - 1 (math.MaxUint64) in PR #346.
		t := pow.GetTargetByDifficultyLegacy(math.MaxUint64)
		var checkErr string
		blk := &nom.AccountBlock{Difficulty: math.MaxUint64}
		if !pow.CheckPoWNonceLegacy(blk) {
			checkErr = "CheckPoWNonceLegacy rejected D=2^64-1 (PR #346 m=1)"
		}
		return t, checkErr, nil
	}
	// halfW <= d <= modW - 2 => scaledD = d << shift >= 2^63, 2^64 - scaledD = (modW - d) << shift.
	// Real GetTargetByDifficultyLegacy returns floor(2^64 / ((modW - d) << shift)) == floor(modW / (modW - d)) directly.
	scaledD := d << shift
	t := pow.GetTargetByDifficultyLegacy(scaledD)
	return t, "", nil
}

func makeSporkContractKey(id types.Hash) [1 + types.AddressSize + 1 + 1 + types.HashSize]byte {
	var key [1 + types.AddressSize + 1 + 1 + types.HashSize]byte
	key[0] = chain.PrefixMomentumAccountStore
	copy(key[1:1+types.AddressSize], types.SporkContract[:])
	key[1+types.AddressSize] = chain.PrefixAccountContractStorage
	key[1+types.AddressSize+1] = plasmaSporkInfoPrefix
	copy(key[1+types.AddressSize+2:], id[:])
	return key
}

// -----------------------------------------------------------------------------
// Stateful Go Node Harness for all 24 test/bend/plasma/trace.bend commands
// -----------------------------------------------------------------------------

type plasmaFuseCfg struct {
	unitCost      uint64
	minAmount     uint64
	plasmaPerUnit uint64
	maxUnits      uint64
	expDur        uint64
}

type plasmaFuseEntry struct {
	id    uint64
	owner uint64
	benef uint64
	amt   common.Uint256
	expH  uint64
}

type plasmaAcctState struct {
	cap     uint64
	used    uint64
	pending uint64
}

type plasmaSelCand struct {
	addr   uint64
	height uint64
	fused  uint64
	valid  bool
}

type plasmaNodeState struct {
	fcfg    plasmaFuseCfg
	vault   common.Uint256
	wallets map[uint64]common.Uint256
	entries map[uint64]plasmaFuseEntry

	ap plasmaAcctState

	sporkIdx         *chain.SporkIndex
	sporkPatchHeight uint64
	sporkActivated   bool
	sporkEnfHeight   uint64
}

func newPlasmaNodeState() *plasmaNodeState {
	st := &plasmaNodeState{}
	st.resetAll()
	return st
}

func (st *plasmaNodeState) resetAll() {
	st.fcfg = plasmaFuseCfg{
		unitCost:      10,
		minAmount:     100,
		plasmaPerUnit: 21,
		maxUnits:      50,
		expDur:        36,
	}
	st.vault = common.Uint256{}
	st.wallets = make(map[uint64]common.Uint256)
	st.entries = make(map[uint64]plasmaFuseEntry)
	st.ap = plasmaAcctState{}
	st.resetSpork()
}

func (st *plasmaNodeState) resetSpork() {
	st.sporkIdx = chain.NewSporkIndex(nil)
	st.sporkPatchHeight = 0
	st.sporkActivated = false
	st.sporkEnfHeight = 0
}

func (st *plasmaNodeState) totalQSR() common.Uint256 {
	tot := st.vault
	for _, bal := range st.wallets {
		tot, _ = tot.Add(bal)
	}
	return tot
}

func (st *plasmaNodeState) beneficiaryFused(benef uint64) common.Uint256 {
	var sum common.Uint256
	for _, e := range st.entries {
		if e.benef == benef {
			sum, _ = sum.Add(e.amt)
		}
	}
	return sum
}

func parseWalletCSVPlasma(s string) (map[uint64]common.Uint256, error) {
	ws := make(map[uint64]common.Uint256)
	if s == "" || s == "-" {
		return ws, nil
	}
	for _, item := range strings.Split(s, ",") {
		parts := strings.Split(item, ":")
		if len(parts) != 2 {
			return nil, fmt.Errorf("bad wallet item %q", item)
		}
		addr, err1 := strconv.ParseUint(parts[0], 10, 64)
		bal, err2 := strconv.ParseUint(parts[1], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("bad wallet numbers %q", item)
		}
		if _, dup := ws[addr]; dup {
			return nil, fmt.Errorf("duplicate wallet address %d in %q", addr, s)
		}
		ws[addr] = common.FromUint64(bal)
	}
	return ws, nil
}

func parseCandCSVPlasma(s string) ([]plasmaSelCand, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	items := strings.Split(s, ",")
	out := make([]plasmaSelCand, 0, len(items))
	for _, item := range items {
		parts := strings.Split(item, ":")
		if len(parts) != 4 {
			return nil, fmt.Errorf("bad candidate item %q", item)
		}
		addr, err1 := strconv.ParseUint(parts[0], 10, 64)
		h, err2 := strconv.ParseUint(parts[1], 10, 64)
		fused, err3 := strconv.ParseUint(parts[2], 10, 64)
		valid, err4 := parsePlasmaBool(parts[3])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return nil, fmt.Errorf("bad candidate fields %q", item)
		}
		out = append(out, plasmaSelCand{
			addr:   addr,
			height: h,
			fused:  fused,
			valid:  valid,
		})
	}
	return out, nil
}

func (st *plasmaNodeState) evalLine(line string) (traceLine string, checkErr string, unreadableErr string) {
	toks := strings.Fields(line)
	if len(toks) == 0 {
		return "", "", "empty command line"
	}
	cmd := toks[0]
	args := toks[1:]

	switch cmd {
	case "reset_all":
		st.resetAll()
		return "reset_all ok", "", ""

	case "pow_u":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("pow_u bad args: %v", args)
		}
		modW, err1 := strconv.ParseUint(args[0], 10, 64)
		d, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("pow_u parse error: %v", args)
		}
		t, chk, err := powTargetUnsignedScaled(modW, d)
		if err != nil {
			return "", "", err.Error()
		}
		return fmt.Sprintf("pow_u %d", t), chk, ""

	case "pow_l":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("pow_l bad args: %v", args)
		}
		halfW, err1 := strconv.ParseUint(args[0], 10, 64)
		d, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("pow_l parse error: %v", args)
		}
		t, chk, err := powTargetLegacyScaled(halfW, d)
		if err != nil {
			return "", "", err.Error()
		}
		return fmt.Sprintf("pow_l %d", t), chk, ""

	case "pow_chk":
		if len(args) != 5 {
			return "", "", fmt.Sprintf("pow_chk bad args: %v", args)
		}
		strict, err1 := parsePlasmaBool(args[0])
		isDP, err2 := parsePlasmaBool(args[1])
		halfW, err3 := strconv.ParseUint(args[2], 10, 64)
		d, err4 := strconv.ParseUint(args[3], 10, 64)
		v, err5 := strconv.ParseUint(args[4], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			return "", "", fmt.Sprintf("pow_chk parse error: %v", args)
		}
		if d == 0 {
			blk := &nom.AccountBlock{Difficulty: 0}
			ok := pow.CheckPoWNonce(blk)
			var chk string
			if pow.CheckPoWNonceLegacy(blk) != ok {
				chk = "CheckPoWNonce and CheckPoWNonceLegacy disagreed on difficulty=0"
			}
			return "pow_chk " + bendBool(ok), chk, ""
		}
		useLegacy := !strict && !isDP
		var target uint64
		var chk string
		var err error
		if useLegacy {
			target, chk, err = powTargetLegacyScaled(halfW, d)
		} else {
			target, chk, err = powTargetUnsignedScaled(halfW<<1, d)
		}
		if err != nil {
			return "", "", err.Error()
		}
		ok := v >= target
		// Also verify real end-to-end MinePoWNonce + CheckPoWNonce on low difficulty.
		if chk == "" && d == 2 && strict && v == halfW {
			var addr types.Address
			addr[19] = 0x42
			var prev types.Hash
			prev[31] = 0x07
			nonce, mineErr := pow.MinePoWNonce(context.Background(), addr, prev, 2)
			if mineErr != nil {
				chk = fmt.Sprintf("MinePoWNonce(2) failed: %v", mineErr)
			} else {
				blk := &nom.AccountBlock{
					Address:      addr,
					PreviousHash: prev,
					Difficulty:   2,
					Nonce:        nonce,
				}
				if !pow.CheckPoWNonce(blk) || !pow.CheckPoWNonceLegacy(blk) {
					chk = "mined difficulty=2 block failed CheckPoWNonce / CheckPoWNonceLegacy"
				}
			}
		}
		return "pow_chk " + bendBool(ok), chk, ""

	case "pow_p":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("pow_p bad args: %v", args)
		}
		d, err1 := strconv.ParseUint(args[0], 10, 64)
		dpp, err2 := strconv.ParseUint(args[1], 10, 64)
		maxPow, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || dpp == 0 || maxPow == 0 {
			return "", "", fmt.Sprintf("pow_p invalid args: %v", args)
		}
		if pow.PoWDifficultyPerPlasma%dpp != 0 || pow.PreDPMaxPoWPlasmaForAccountBlock%maxPow != 0 {
			return "", "", fmt.Sprintf("pow_p requires dpp|%d and maxPow|%d (got dpp=%d maxPow=%d)",
				pow.PoWDifficultyPerPlasma, pow.PreDPMaxPoWPlasmaForAccountBlock, dpp, maxPow)
		}
		scaleD := pow.PoWDifficultyPerPlasma / dpp
		k := pow.PreDPMaxPoWPlasmaForAccountBlock / maxPow
		hi1, lo1 := bits.Mul64(d, scaleD)
		if hi1 != 0 {
			return "", "", fmt.Sprintf("pow_p overflow scaling d=%d * %d", d, scaleD)
		}
		hi2, goDiff := bits.Mul64(lo1, k)
		if hi2 != 0 {
			return "", "", fmt.Sprintf("pow_p overflow scaling d*scaleD=%d * %d", lo1, k)
		}
		goP := pow.PoWPlasma(goDiff, false)
		res := goP / k
		var chk string
		if res > maxPow {
			chk = fmt.Sprintf("PoWPlasma result %d exceeded max_pow %d", res, maxPow)
		} else if pow.PoWPlasma(pow.PostDPMaxDifficultyForAccountBlock+pow.PoWDifficultyPerPlasma, true) != pow.PostDPMaxPoWPlasmaForAccountBlock {
			chk = "PostDP PoWPlasma cap mismatch"
		}
		return fmt.Sprintf("pow_p %d", res), chk, ""

	case "base_p":
		if len(args) != 7 {
			return "", "", fmt.Sprintf("base_p bad args: %v", args)
		}
		isEmb, err1 := parsePlasmaBool(args[0])
		base, err2 := strconv.ParseUint(args[1], 10, 64)
		fused, err3 := strconv.ParseUint(args[2], 10, 64)
		diff, err4 := strconv.ParseUint(args[3], 10, 64)
		powP, err5 := strconv.ParseUint(args[4], 10, 64)
		pf, err6 := strconv.ParseUint(args[5], 10, 64)
		pw, err7 := strconv.ParseUint(args[6], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil || err7 != nil {
			return "", "", fmt.Sprintf("base_p parse error: %v", args)
		}
		if powP > pow.PostDPMaxPoWPlasmaForAccountBlock {
			return "", "", fmt.Sprintf("base_p powP=%d exceeds PostDP max", powP)
		}
		var goDiff uint64
		if diff > 0 {
			if powP > 0 {
				goDiff = powP * pow.PoWDifficultyPerPlasma
			} else {
				// Non-zero difficulty with zero PoW plasma (sub-unit difficulty).
				goDiff = 1
			}
		}
		bf, bw := pow.ComputeBasePlasma(isEmb, fused, goDiff, base, pf, pw, true)
		var chk string
		if isEmb {
			if bf != 0 || bw != 0 {
				chk = fmt.Sprintf("embedded ComputeBasePlasma returned (%d, %d), want (0, 0)", bf, bw)
			}
		} else if bf+bw != base {
			chk = fmt.Sprintf("ComputeBasePlasma conservation violated: bf=%d + bw=%d != base=%d", bf, bw, base)
		}
		return fmt.Sprintf("base_p bf=%d bw=%d", bf, bw), chk, ""

	case "pvalue":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("pvalue bad args: %v", args)
		}
		fused, err1 := strconv.ParseUint(args[0], 10, 64)
		powP, err2 := strconv.ParseUint(args[1], 10, 64)
		pf, err3 := strconv.ParseUint(args[2], 10, 64)
		pw, err4 := strconv.ParseUint(args[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("pvalue parse error: %v", args)
		}
		pv := pow.PriceValue(fused, powP, pf, pw)
		return fmt.Sprintf("pvalue %s", pv.String()), "", ""

	case "vprice":
		if len(args) != 7 {
			return "", "", fmt.Sprintf("vprice bad args: %v", args)
		}
		base, err1 := strconv.ParseUint(args[0], 10, 64)
		fused, err2 := strconv.ParseUint(args[1], 10, 64)
		powP, err3 := strconv.ParseUint(args[2], 10, 64)
		pf, err4 := strconv.ParseUint(args[3], 10, 64)
		pw, err5 := strconv.ParseUint(args[4], 10, 64)
		scaleB, err6 := strconv.ParseUint(args[5], 10, 64)
		scaleP, err7 := strconv.ParseUint(args[6], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil || err7 != nil {
			return "", "", fmt.Sprintf("vprice parse error: %v", args)
		}
		if scaleP == 0 || pow.PriceScaleFactor%scaleP != 0 || scaleB != 21*scaleP {
			return "", "", fmt.Sprintf("vprice requires scale_p|%d and scale_b==21*scale_p (got %d, %d)",
				pow.PriceScaleFactor, scaleB, scaleP)
		}
		if powP > pow.PostDPMaxPoWPlasmaForAccountBlock {
			return "", "", fmt.Sprintf("vprice powP=%d exceeds PostDP max", powP)
		}
		s := pow.PriceScaleFactor / scaleP
		goDiff := powP * pow.PoWDifficultyPerPlasma
		ok := pow.ValidPrice(fused, goDiff, base, pf*s, pw*s, true)
		return "vprice " + bendBool(ok), "", ""

	case "hprice":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("hprice bad args: %v", args)
		}
		pva, err1 := strconv.ParseUint(args[0], 10, 64)
		ba, err2 := strconv.ParseUint(args[1], 10, 64)
		pvb, err3 := strconv.ParseUint(args[2], 10, 64)
		bb, err4 := strconv.ParseUint(args[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("hprice parse error: %v", args)
		}
		cmp, err := pow.HigherPrice(pva, 0, ba, pvb, 0, bb, 1, 1, true)
		var label string
		var chk string
		switch cmp {
		case 1:
			label = "Higher"
			if err != nil {
				chk = fmt.Sprintf("HigherPrice returned cmp=+1 with non-nil err %v", err)
			}
		case 0:
			label = "Same"
			if !errors.Is(err, pow.ErrBlockPriceSame) {
				chk = fmt.Sprintf("HigherPrice returned cmp=0 with err %v, want ErrBlockPriceSame", err)
			}
		case -1:
			label = "Worse"
			if !errors.Is(err, pow.ErrBlockPriceWorse) {
				chk = fmt.Sprintf("HigherPrice returned cmp=-1 with err %v, want ErrBlockPriceWorse", err)
			}
		default:
			return "", "", fmt.Sprintf("HigherPrice returned unexpected cmp=%d", cmp)
		}
		return "hprice " + label, chk, ""

	case "nrp":
		if len(args) != 6 {
			return "", "", fmt.Sprintf("nrp bad args: %v", args)
		}
		p, err1 := strconv.ParseUint(args[0], 10, 64)
		u, err2 := strconv.ParseUint(args[1], 10, 64)
		target, err3 := strconv.ParseUint(args[2], 10, 64)
		maxPct, err4 := strconv.ParseUint(args[3], 10, 64)
		denom, err5 := strconv.ParseUint(args[4], 10, 64)
		minP, err6 := strconv.ParseUint(args[5], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			return "", "", fmt.Sprintf("nrp parse error: %v", args)
		}
		if minP != pow.MinResourcePrice || p < pow.MinResourcePrice || target == 0 || denom == 0 || denom > 100 || maxPct > 100 {
			return "", "", fmt.Sprintf("nrp out-of-domain args p=%d u=%d t=%d maxPct=%d denom=%d minP=%d",
				p, u, target, maxPct, denom, minP)
		}
		vars := pow.PlasmaVariables{
			MaxBasePlasmaInMomentum: pow.DefaultMaxBasePlasmaInMomentum,
			FusedPlasmaTarget:       target,
			PowPlasmaTarget:         target,
			MaxPriceChangePercent:   uint8(maxPct),
			PriceChangeDenominator:  uint8(denom),
		}
		np := pow.NextResourcePrice(p, u, target, vars)
		var chk string
		if np < pow.MinResourcePrice {
			chk = fmt.Sprintf("NextResourcePrice=%d fell below MinResourcePrice=%d", np, pow.MinResourcePrice)
		} else if u == target && np != p {
			chk = fmt.Sprintf("NextResourcePrice changed on exact target: p=%d -> np=%d", p, np)
		} else if u > target && np < p {
			chk = fmt.Sprintf("NextResourcePrice dropped when used=%d > target=%d: %d -> %d", u, target, p, np)
		} else if u < target && np > p {
			chk = fmt.Sprintf("NextResourcePrice increased when used=%d < target=%d: %d -> %d", u, target, p, np)
		}
		return fmt.Sprintf("nrp %d", np), chk, ""

	case "pvars":
		if len(args) != 7 {
			return "", "", fmt.Sprintf("pvars bad args: %v", args)
		}
		minMB, err1 := strconv.ParseUint(args[0], 10, 64)
		maxMB, err2 := strconv.ParseUint(args[1], 10, 64)
		maxBase, err3 := strconv.ParseUint(args[2], 10, 64)
		fusedT, err4 := strconv.ParseUint(args[3], 10, 64)
		powT, err5 := strconv.ParseUint(args[4], 10, 64)
		maxPct, err6 := strconv.ParseUint(args[5], 10, 64)
		denom, err7 := strconv.ParseUint(args[6], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil || err7 != nil {
			return "", "", fmt.Sprintf("pvars parse error: %v", args)
		}
		if minMB != 21 || maxMB != 210 || maxPct > 255 || denom > 255 {
			return "", "", fmt.Sprintf("pvars requires min_mb=21 max_mb=210 uint8 pct/denom (got %v)", args)
		}
		scale := uint64(10_000) // maps 21 -> 210_000 == MinMaxBasePlasmaInMomentum
		if maxBase > maxMB {
			scale = 10_000_000 // maps 211 -> 2_110_000_000 > MaxMaxBasePlasmaInMomentum
		}
		vars := pow.PlasmaVariables{
			MaxBasePlasmaInMomentum: maxBase * scale,
			FusedPlasmaTarget:       fusedT * scale,
			PowPlasmaTarget:         powT * scale,
			MaxPriceChangePercent:   uint8(maxPct),
			PriceChangeDenominator:  uint8(denom),
		}
		err := vars.Validate()
		ok := err == nil
		var chk string
		if !ok && !errors.Is(err, pow.ErrForbiddenParam) {
			chk = fmt.Sprintf("PlasmaVariables.Validate returned %v, want ErrForbiddenParam", err)
		} else if ok {
			rt, decErr := pow.DecodeABI(vars.EncodeABI())
			if decErr != nil || rt != vars {
				chk = fmt.Sprintf("PlasmaVariables ABI roundtrip failed: got (%+v, %v), want %+v", rt, decErr, vars)
			}
		}
		return "pvars " + bendBool(ok), chk, ""

	case "fplasma":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("fplasma bad args: %v", args)
		}
		uc, err1 := strconv.ParseUint(args[0], 10, 64)
		ppu, err2 := strconv.ParseUint(args[1], 10, 64)
		maxU, err3 := strconv.ParseUint(args[2], 10, 64)
		q, err4 := strconv.ParseUint(args[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || uc == 0 || maxU == 0 {
			return "", "", fmt.Sprintf("fplasma invalid args: %v", args)
		}
		if pow.CostPerFusionUnit%uc != 0 || ppu != 21 || pow.PreDPMaxFusionUnitsPerAccount%maxU != 0 {
			return "", "", fmt.Sprintf("fplasma requires uc|%d, ppu=21, maxU|%d (got %v)",
				pow.CostPerFusionUnit, pow.PreDPMaxFusionUnitsPerAccount, args)
		}
		scaleQ := pow.CostPerFusionUnit / uc
		k := pow.PreDPMaxFusionUnitsPerAccount / maxU
		var res uint64
		if q < maxU*uc {
			goQ := common.FromUint64(q * scaleQ)
			goP := pow.FusionPlasmaForQsr(goQ, false)
			res = goP / 100
		} else {
			goQ := common.FromUint64(q * scaleQ * k)
			goP := pow.FusionPlasmaForQsr(goQ, false)
			res = goP / (100 * k)
		}
		var chk string
		if res > maxU*ppu {
			chk = fmt.Sprintf("FusionPlasmaForQsr scaled result %d exceeded cap %d", res, maxU*ppu)
		} else {
			probeQ := common.FromUint64(q * scaleQ)
			if pow.AvailableFusionPlasma(probeQ, common.Uint256{}, false) != pow.FusionPlasmaForQsr(probeQ, false) {
				chk = "AvailableFusionPlasma(q, 0) disagreed with FusionPlasmaForQsr(q)"
			}
		}
		return fmt.Sprintf("fplasma %d", res), chk, ""

	case "fuse_init":
		if len(args) != 6 {
			return "", "", fmt.Sprintf("fuse_init bad args: %v", args)
		}
		uc, err1 := strconv.ParseUint(args[0], 10, 64)
		minA, err2 := strconv.ParseUint(args[1], 10, 64)
		ppu, err3 := strconv.ParseUint(args[2], 10, 64)
		maxU, err4 := strconv.ParseUint(args[3], 10, 64)
		expD, err5 := strconv.ParseUint(args[4], 10, 64)
		ws, err6 := parseWalletCSVPlasma(args[5])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			return "", "", fmt.Sprintf("fuse_init parse error: %v", args)
		}
		st.fcfg = plasmaFuseCfg{
			unitCost:      uc,
			minAmount:     minA,
			plasmaPerUnit: ppu,
			maxUnits:      maxU,
			expDur:        expD,
		}
		st.vault = common.Uint256{}
		st.wallets = ws
		st.entries = make(map[uint64]plasmaFuseEntry)
		return fmt.Sprintf("fuse_init tot=%s", st.totalQSR().String()), "", ""

	case "fuse":
		if len(args) != 5 {
			return "", "", fmt.Sprintf("fuse bad args: %v", args)
		}
		h, err1 := strconv.ParseUint(args[0], 10, 64)
		id, err2 := strconv.ParseUint(args[1], 10, 64)
		owner, err3 := strconv.ParseUint(args[2], 10, 64)
		benef, err4 := strconv.ParseUint(args[3], 10, 64)
		amtU64, err5 := strconv.ParseUint(args[4], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			return "", "", fmt.Sprintf("fuse parse error: %v", args)
		}
		totBefore := st.totalQSR()
		amt := common.FromUint64(amtU64)
		ownerBal := st.wallets[owner]
		_, dupID := st.entries[id]

		ok := st.fcfg.unitCost > 0 &&
			amtU64 >= st.fcfg.minAmount &&
			amtU64%st.fcfg.unitCost == 0 &&
			ownerBal.Cmp(amt) >= 0 &&
			!dupID

		if ok {
			newBal, _ := ownerBal.Sub(amt)
			st.wallets[owner] = newBal
			st.vault, _ = st.vault.Add(amt)
			st.entries[id] = plasmaFuseEntry{
				id:    id,
				owner: owner,
				benef: benef,
				amt:   amt,
				expH:  h + st.fcfg.expDur,
			}
		}
		totAfter := st.totalQSR()
		benSum := st.beneficiaryFused(benef)
		var chk string
		if totAfter != totBefore {
			chk = fmt.Sprintf("fuse violated QSR conservation: before=%s after=%s", totBefore.String(), totAfter.String())
		} else if pow.FuseMinAmount != 10*pow.CostPerFusionUnit || pow.FuseExpiration != 3_600 {
			chk = "internal/pow fusion constants drifted from spec/04 §1.2.1"
		} else if st.fcfg.unitCost == 10 && st.fcfg.plasmaPerUnit == 21 && st.fcfg.maxUnits == 50 {
			if benU64, fits := benSum.Uint64(); fits && benU64 < st.fcfg.maxUnits*st.fcfg.unitCost {
				goPlasma := pow.FusionPlasmaForQsr(common.FromUint64(benU64*(pow.CostPerFusionUnit/10)), false)
				wantScaled := (benU64 / 10) * 21
				if goPlasma/100 != wantScaled {
					chk = fmt.Sprintf("FusionPlasmaForQsr(%d)=%d disagreed with %d*100", benU64, goPlasma, wantScaled)
				}
			}
		}
		return fmt.Sprintf("fuse ok=%s tot=%s vault=%s ben=%s",
			bendBool(ok), totAfter.String(), st.vault.String(), benSum.String()), chk, ""

	case "cancel":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("cancel bad args: %v", args)
		}
		h, err1 := strconv.ParseUint(args[0], 10, 64)
		caller, err2 := strconv.ParseUint(args[1], 10, 64)
		id, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("cancel parse error: %v", args)
		}
		totBefore := st.totalQSR()
		entry, found := st.entries[id]
		ok := found &&
			caller == entry.owner &&
			h >= entry.expH &&
			st.vault.Cmp(entry.amt) >= 0
		if ok {
			st.vault, _ = st.vault.Sub(entry.amt)
			curBal := st.wallets[entry.owner]
			st.wallets[entry.owner], _ = curBal.Add(entry.amt)
			delete(st.entries, id)
		}
		totAfter := st.totalQSR()
		var chk string
		if totAfter != totBefore {
			chk = fmt.Sprintf("cancel violated QSR conservation: before=%s after=%s", totBefore.String(), totAfter.String())
		}
		return fmt.Sprintf("cancel ok=%s tot=%s vault=%s",
			bendBool(ok), totAfter.String(), st.vault.String()), chk, ""

	case "fuse_q":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("fuse_q bad args: %v", args)
		}
		addr, err1 := strconv.ParseUint(args[0], 10, 64)
		benef, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("fuse_q parse error: %v", args)
		}
		bal := st.wallets[addr]
		ben := st.beneficiaryFused(benef)
		tot := st.totalQSR()
		return fmt.Sprintf("fuse_q bal=%s ben=%s tot=%s vault=%s",
			bal.String(), ben.String(), tot.String(), st.vault.String()), "", ""

	case "ap_init":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("ap_init bad args: %v", args)
		}
		capVal, err1 := strconv.ParseUint(args[0], 10, 64)
		usedVal, err2 := strconv.ParseUint(args[1], 10, 64)
		pendVal, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("ap_init parse error: %v", args)
		}
		st.ap = plasmaAcctState{cap: capVal, used: usedVal, pending: pendVal}
		var chk string
		if capVal%21 == 0 && capVal/21 <= pow.PreDPMaxFusionUnitsPerAccount {
			qsr := common.FromUint64((capVal / 21) * pow.CostPerFusionUnit)
			usedGo := common.FromUint64(usedVal * 100)
			avail := pow.AvailableFusionPlasma(qsr, usedGo, false) / 100
			var want uint64
			if capVal > usedVal {
				want = capVal - usedVal
			}
			if avail != want {
				chk = fmt.Sprintf("AvailableFusionPlasma(cap=%d, used=%d) = %d, want %d", capVal, usedVal, avail, want)
			}
		}
		return fmt.Sprintf("ap_init cap=%d used=%d pend=%d", st.ap.cap, st.ap.used, st.ap.pending), chk, ""

	case "ap_sub":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("ap_sub bad args: %v", args)
		}
		fused, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("ap_sub parse error: %v", args)
		}
		ok := st.ap.used+st.ap.pending+fused <= st.ap.cap
		if ok {
			st.ap.pending += fused
		}
		return fmt.Sprintf("ap_sub ok=%s used=%d pend=%d", bendBool(ok), st.ap.used, st.ap.pending), "", ""

	case "ap_conf":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("ap_conf bad args: %v", args)
		}
		fused, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("ap_conf parse error: %v", args)
		}
		// Stateless confirmation ignores pending (spec/04 §1.2.1, Law 14).
		ok := st.ap.used+fused <= st.ap.cap
		if ok {
			st.ap.used += fused
		}
		return fmt.Sprintf("ap_conf ok=%s used=%d pend=%d", bendBool(ok), st.ap.used, st.ap.pending), "", ""

	case "ap_tick":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("ap_tick bad args: %v", args)
		}
		confirmed, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("ap_tick parse error: %v", args)
		}
		take := confirmed
		if take > st.ap.pending {
			take = st.ap.pending
		}
		st.ap.used += take
		st.ap.pending -= take
		return fmt.Sprintf("ap_tick used=%d pend=%d", st.ap.used, st.ap.pending), "", ""

	case "sel":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("sel bad args: %v", args)
		}
		budget, err1 := strconv.ParseUint(args[0], 10, 64)
		cands, err2 := parseCandCSVPlasma(args[1])
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("sel parse error: %v", args)
		}
		skipped := make(map[uint64]bool)
		rem := budget
		var released uint64
		var selAddrs []string
		for _, c := range cands {
			if skipped[c.addr] {
				continue
			}
			if !c.valid || c.fused > rem {
				skipped[c.addr] = true
				continue
			}
			selAddrs = append(selAddrs, strconv.FormatUint(c.addr, 10))
			released += c.fused
			rem -= c.fused
		}
		addrsStr := "-"
		if len(selAddrs) > 0 {
			addrsStr = strings.Join(selAddrs, ",")
		}
		var chk string
		if released+rem != budget {
			chk = fmt.Sprintf("ContentSelector budget conservation violated: rel=%d + rem=%d != budget=%d", released, rem, budget)
		}
		return fmt.Sprintf("sel n=%d rel=%d rem=%d addrs=%s", len(selAddrs), released, rem, addrsStr), chk, ""

	case "spork_reset":
		st.resetSpork()
		return "spork_reset ok", "", ""

	case "spork_act":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("spork_act bad args: %v", args)
		}
		h, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("spork_act parse error: %v", args)
		}
		if st.sporkActivated {
			return fmt.Sprintf("spork_act ok=False eh=%d", st.sporkEnfHeight), "", ""
		}
		eh := h + plasmaSporkActivationDelay
		rec := chain.SporkRecord{
			ID:                types.DynamicPlasmaSpork,
			Name:              "dynamic-plasma",
			Description:       "bend differential plasma suite",
			Activated:         true,
			EnforcementHeight: eh,
		}
		enc, err := rec.EncodeABI()
		if err != nil {
			return "", "", fmt.Sprintf("SporkRecord.EncodeABI: %v", err)
		}
		key := makeSporkContractKey(types.DynamicPlasmaSpork)
		patch := storage.NewPatch()
		patch.Put(key[:], enc)
		patchH := st.sporkPatchHeight + 1
		if h > patchH {
			patchH = h
		}
		if err := st.sporkIdx.ApplyPatch(patchH, patch); err != nil {
			return "", "", fmt.Sprintf("SporkIndex.ApplyPatch(%d): %v", patchH, err)
		}
		st.sporkPatchHeight = patchH
		st.sporkActivated = true
		st.sporkEnfHeight = eh
		return fmt.Sprintf("spork_act ok=True eh=%d", eh), "", ""

	case "spork_chk":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("spork_chk bad args: %v", args)
		}
		q, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("spork_chk parse error: %v", args)
		}
		active := st.sporkIdx.IsSporkActiveAt(q, types.DynamicPlasmaSpork)
		mask := st.sporkIdx.SporkMaskAt(q)

		var chk string
		maskDP := (mask & uint8(pow.SporkBitDynamicPlasma)) != 0
		if maskDP != active {
			chk = fmt.Sprintf("SporkMaskAt(%d) DP bit=%v disagrees with IsSporkActiveAt=%v", q, maskDP, active)
		} else if q <= 1 && active {
			chk = fmt.Sprintf("DynamicPlasmaSpork active at height %d <= 1", q)
		} else {
			// Verify real pow.GetBasePlasmaForAccountBlock & pow.ActivePrices reflect DP gate.
			var userAddr types.Address
			userAddr[0] = 0x00
			userAddr[19] = 0x11

			setVarsData := make([]byte, 4+160)
			copy(setVarsData[:4], plasmaSelSetVariables[:])
			setVarsBlk := &nom.AccountBlock{
				BlockType: nom.BlockTypeUserSend,
				Address:   userAddr,
				ToAddress: types.PlasmaContract,
				Data:      setVarsData,
			}
			bpSetVars, errSetVars := pow.GetBasePlasmaForAccountBlock(setVarsBlk, mask)
			if active {
				wantBP := pow.EmbeddedSimplePlasma + 160*pow.ABByteDataPlasma
				if errSetVars != nil || bpSetVars != wantBP {
					chk = fmt.Sprintf("post-DP SetVariables basePlasma=(%d, %v), want (%d, nil)", bpSetVars, errSetVars, wantBP)
				}
			} else if !errors.Is(errSetVars, pow.ErrContractMethodNotFound) {
				chk = fmt.Sprintf("pre-DP SetVariables err=%v, want ErrContractMethodNotFound", errSetVars)
			}

			if chk == "" {
				fuseData := make([]byte, 4+32)
				copy(fuseData[:4], plasmaSelFuse[:])
				fuseBlk := &nom.AccountBlock{
					BlockType: nom.BlockTypeUserSend,
					Address:   userAddr,
					ToAddress: types.PlasmaContract,
					Data:      fuseData,
				}
				bpFuse, errFuse := pow.GetBasePlasmaForAccountBlock(fuseBlk, mask)
				wantFuse := pow.EmbeddedSimplePlasma
				if active {
					wantFuse += 32 * pow.ABByteDataPlasma
				}
				if errFuse != nil || bpFuse != wantFuse {
					chk = fmt.Sprintf("Fuse basePlasma(active=%v)=(%d, %v), want (%d, nil)", active, bpFuse, errFuse, wantFuse)
				}
			}

			if chk == "" {
				pF1, pW1 := pow.ActivePrices(1, 2500, 3500)
				pF2, pW2 := pow.ActivePrices(2, 2500, 3500)
				if pF1 != pow.MinResourcePrice || pW1 != pow.MinResourcePrice || pF2 != 2500 || pW2 != 3500 {
					chk = fmt.Sprintf("ActivePrices mismatch: v1=(%d,%d) v2=(%d,%d)", pF1, pW1, pF2, pW2)
				}
			}
		}
		return "spork_chk " + bendBool(active), chk, ""

	default:
		return "", "", fmt.Sprintf("unknown plasma command %q", cmd)
	}
}

// -----------------------------------------------------------------------------
// Batched plasma/trace.bend Runner (splits strictly on scenario boundaries)
// -----------------------------------------------------------------------------

type plasmaScenario struct {
	name  string
	lines []string // executed sequentially starting from clean reset_all
}

func runPlasmaTraceChunk(runner *bendRunner, cmdLines []string) ([]string, error) {
	tmpDir, err := os.MkdirTemp("", "go-zenon-bend-plasma-*")
	if err != nil {
		return nil, fmt.Errorf("mkdirtemp: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("chmod temp dir: %w", err)
	}

	cmdPath := filepath.Join(tmpDir, "cmds.txt")
	payload := strings.Join(cmdLines, "\n") + "\n"
	if err := os.WriteFile(cmdPath, []byte(payload), 0o644); err != nil {
		return nil, fmt.Errorf("write commands file: %w", err)
	}

	var cmd *exec.Cmd
	if runner.mode == "native" {
		cmd = exec.Command(runner.bendBin, plasmaTraceRelPath, "file", cmdPath)
		cmd.Dir = runner.repoRoot
		cmd.Env = append(os.Environ(), "BEND_NO_TELEMETRY=1")
	} else {
		cmd = exec.Command(
			"docker", "run", "--rm", "--network", "none",
			"-v", runner.repoRoot+":/work:ro",
			"-v", tmpDir+":/bendio:ro",
			runner.image,
			plasmaTraceRelPath, "file", "/bendio/cmds.txt",
		)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("bend plasma trace failed (%v): stderr=%q", err, strings.TrimSpace(stderr.String()))
	}

	rawLines := strings.Split(stdout.String(), "\n")
	lines := make([]string, 0, len(cmdLines))
	for _, ln := range rawLines {
		cleaned := strings.TrimSpace(strings.TrimRight(ln, "\r"))
		if cleaned != "" {
			lines = append(lines, cleaned)
		}
	}
	if len(lines) != len(cmdLines) {
		return nil, fmt.Errorf("plasma trace line count mismatch: got %d, want %d (stderr=%q)",
			len(lines), len(cmdLines), strings.TrimSpace(stderr.String()))
	}
	return lines, nil
}

func runPlasmaScenarios(t *testing.T, runner *bendRunner, scenarios []plasmaScenario) (totalSteps int, different int) {
	t.Helper()

	state := newPlasmaNodeState()

	idx := 0
	for idx < len(scenarios) {
		var chunkScenarios []plasmaScenario
		var chunkLines []string
		for idx < len(scenarios) {
			sc := scenarios[idx]
			needed := 1 + len(sc.lines)
			if len(chunkScenarios) > 0 && len(chunkLines)+needed > maxPlasmaBatchLines {
				break
			}
			chunkScenarios = append(chunkScenarios, sc)
			chunkLines = append(chunkLines, "reset_all")
			chunkLines = append(chunkLines, sc.lines...)
			idx++
		}

		modelLines, err := runPlasmaTraceChunk(runner, chunkLines)
		if err != nil {
			emitUnreadable(t, chunkScenarios[0].name, err.Error())
			different += len(chunkScenarios)
			totalSteps += len(chunkLines)
			continue
		}

		cursor := 0
		for _, sc := range chunkScenarios {
			scDiff := false

			// Step 0: reset_all synchronizing both Go harness and Bend trace state.
			resetModel := modelLines[cursor]
			cursor++
			resetNode, resetChk, resetUnr := state.evalLine("reset_all")
			if resetUnr != "" {
				emitUnreadable(t, sc.name, resetUnr)
				scDiff = true
			} else if resetNode != resetModel {
				emitDiff(t, sc.name, resetNode, resetModel)
				scDiff = true
			}
			if resetChk != "" {
				emitCheck(t, sc.name, 0, resetChk)
				scDiff = true
			}

			for stepIdx, line := range sc.lines {
				modelLine := modelLines[cursor]
				cursor++
				totalSteps++

				nodeLine, checkErr, unreadableErr := state.evalLine(line)
				if unreadableErr != "" {
					emitUnreadable(t, sc.name, unreadableErr)
					scDiff = true
					continue
				}
				if strings.HasPrefix(modelLine, "err ") {
					emitUnreadable(t, sc.name, fmt.Sprintf("model returned error %q for %q", modelLine, line))
					scDiff = true
					continue
				}
				if nodeLine != modelLine {
					emitDiff(t, sc.name, nodeLine, modelLine)
					scDiff = true
				}
				if checkErr != "" {
					emitCheck(t, sc.name, stepIdx+1, checkErr)
					scDiff = true
				}
			}

			if scDiff {
				different++
			}
		}
	}
	return totalSteps, different
}

// -----------------------------------------------------------------------------
// Written Scenarios (Steps 4 & 5: covers all 54 laws & all 4 Go -overlay faults)
// -----------------------------------------------------------------------------

func writtenPlasmaScenarios() []plasmaScenario {
	return []plasmaScenario{
		// 1. QSR Fusion conservation, FuseMinAmount, unit multiple, duplicate ID, expiration, owner check (Laws 1-10)
		{
			name: "fuse-lifecycle-and-conservation",
			lines: []string{
				"fuse_init 10 100 21 50 36 1:500,2:250",
				"fuse 10 1 1 2 90",  // below min_amount=100 -> False
				"fuse 10 1 1 2 105", // not multiple of unit_cost=10 -> False
				"fuse 10 1 1 2 600", // exceeds balance=500 -> False
				"fuse 10 1 1 2 200", // succeeds -> vault=200, exp=46
				"fuse 10 1 1 2 100", // duplicate ID -> False
				"fuse 12 2 1 2 100", // second entry -> vault=300, ben=300, exp=48
				"fuse_q 1 2",
				"cancel 45 1 1", // too early (45 < 46) -> False
				"cancel 46 2 1", // wrong caller (2 != 1) -> False
				"cancel 46 1 9", // missing entry -> False
				"cancel 46 1 1", // succeeds -> vault=100, bal(1)=400
				"cancel 46 1 1", // double cancel -> False
				"cancel 48 1 2", // succeeds -> vault=0, bal(1)=500
				"fuse_q 1 2",
			},
		},
		{
			name: "fplasma-floor-and-cap",
			lines: []string{
				"fplasma 10 21 50 0",
				"fplasma 10 21 50 9",
				"fplasma 10 21 50 10",
				"fplasma 10 21 50 19",
				"fplasma 10 21 50 100",
				"fplasma 10 21 50 499",
				"fplasma 10 21 50 500",
				"fplasma 10 21 50 600",
				"fplasma 10 21 50 1000",
			},
		},

		// 2. Submit -> pending -> Tick vs stateless Confirm & ContentSelector skip rule (Laws 11-18)
		{
			name: "ap-submit-confirm-tick-separation",
			lines: []string{
				"ap_init 105 21 30",
				"ap_sub 54",  // 21+30+54 = 105 <= 105 -> True, pend=84
				"ap_sub 1",   // 21+84+1 = 106 > 105 -> False
				"ap_conf 84", // stateless ignores pending: 21+84 = 105 <= 105 -> True, used=105
				"ap_conf 1",  // 105+1 > 105 -> False
				"ap_init 105 21 40",
				"ap_tick 25", // promotes 25 from pend -> used=46, pend=15
				"ap_tick 50", // saturates at pend=15 -> used=61, pend=0
				"ap_tick 10", // no-op when pend=0 -> used=61, pend=0
			},
		},
		{
			name: "selector-skip-and-release-only-confirmed",
			lines: []string{
				"sel 50 -",
				"sel 50 1:1:30:0,1:2:10:1,2:1:25:1",
				"sel 40 1:1:30:1,2:1:20:1,2:2:5:1,3:1:10:1",
				"sel 60 1:1:20:1,1:2:25:1,2:1:15:1,1:3:5:1",
				"sel 25 1:1:30:1,2:1:25:1,1:2:5:1",
			},
		},

		// 3. PR #346 Unsigned PoW Target, Legacy Signed Wrap & PoWPlasma Cap (Laws 19-27, Fault #2 target)
		{
			name: "pow-unsigned-monotonicity-and-boundaries",
			lines: []string{
				"pow_u 32 0",
				"pow_u 32 1",
				"pow_u 32 2",
				"pow_u 32 3",
				"pow_u 32 4",
				"pow_u 32 8",
				"pow_u 32 16",
				"pow_u 32 31",
				"pow_u 64 2",
				"pow_u 64 3",
				"pow_u 64 63",
			},
		},
		{
			name: "pow-legacy-signed-wrap-pr346",
			lines: []string{
				"pow_l 16 0",
				"pow_l 16 1",
				"pow_l 16 2",
				"pow_l 16 15",
				"pow_l 16 16", // D = 2^63 -> legacy target 2 (Fault #2 target!)
				"pow_l 16 24", // m = 8 -> 32/8 = 4
				"pow_l 16 30", // m = 2 -> 32/2 = 16
				"pow_l 16 31", // m = 1 (D = 2^64-1) -> 0 (Fault #2 target!)
				"pow_l 64 63",
				"pow_l 64 64",  // D = 2^63 -> 2
				"pow_l 64 126", // m = 2 -> 64
				"pow_l 64 127", // m = 1 -> 0
			},
		},
		{
			name: "pow-check-strict-vs-legacy-dispatch",
			lines: []string{
				"pow_chk 0 0 16 0 0",   // D=0 always True
				"pow_chk 1 1 16 0 0",   // D=0 always True
				"pow_chk 0 0 16 16 2",  // pre-DP non-strict uses legacy (T=2 <= 2 -> True, Fault #2 target!)
				"pow_chk 0 0 16 16 1",  // below legacy T=2 -> False
				"pow_chk 1 0 16 16 2",  // strict uses unsigned (T=30 > 2 -> False)
				"pow_chk 0 1 16 16 2",  // post-DP uses unsigned (T=30 > 2 -> False)
				"pow_chk 0 1 16 16 30", // post-DP unsigned exact boundary -> True
				"pow_chk 0 0 64 127 0", // pre-DP non-strict D=2^64-1 -> T=0 -> True (Fault #2 target!)
				"pow_chk 1 0 64 127 0", // strict D=2^64-1 -> T=127 -> False
				"pow_chk 1 1 16 2 16",  // strict post-DP D=2 exact boundary (+ MinePoWNonce check)
			},
		},
		{
			name: "pow-plasma-div-and-cap",
			lines: []string{
				"pow_p 0 15 3",
				"pow_p 14 15 3",
				"pow_p 15 15 3",
				"pow_p 29 15 3",
				"pow_p 30 15 3",
				"pow_p 44 15 3",
				"pow_p 45 15 3",
				"pow_p 60 15 3",  // capped at 3
				"pow_p 100 15 5", // capped at 5
			},
		},

		// 4. ComputeBasePlasma conservation, PriceValue, ValidPrice, HigherPrice (Laws 28-38, Faults #3 & #4)
		{
			name: "base-plasma-conservation-and-branches",
			lines: []string{
				"base_p 1 21 10 5 7 12 15",  // embedded -> (0, 0)
				"base_p 0 21 10 0 0 12 15",  // pure fused (diff=0) -> (21, 0)
				"base_p 0 21 0 5 7 12 15",   // pure work (fused=0) -> (0, 21)
				"base_p 0 7 1 1 1 1 1",      // mixed indivisible: (3, 4) (Fault #4 target!)
				"base_p 0 21 10 5 7 12 15",  // mixed indivisible (Fault #4 target!)
				"base_p 0 100 3 5 2 7 11",   // mixed indivisible (Fault #4 target!)
				"base_p 0 21 10 1 0 12 15",  // mixed with sub-unit diff (powP=0): f>0, p=0 -> (21, 0)
				"base_p 0 21 10 1 0 0 0",    // mixed denom==0 -> (0, 21)
				"base_p 0 20 10 5 10 10 10", // mixed exact half -> (10, 10)
			},
		},
		{
			name: "price-value-and-valid-price-boundaries",
			lines: []string{
				"pvalue 0 0 1000 1000",
				"pvalue 10 0 15 12",
				"pvalue 0 7 15 12",
				"pvalue 10 7 15 12",
				"vprice 2 3 0 15 10 210 10",   // exact lhs==rhs -> True (Fault #3 target!)
				"vprice 2 2 0 15 10 210 10",   // below -> False
				"vprice 10 10 0 10 10 210 10", // exact lhs==rhs -> True (Fault #3 target!)
				"vprice 10 9 0 10 10 210 10",  // below -> False
				"vprice 2 0 3 10 15 210 10",   // pure PoW exact lhs==rhs -> True (Fault #3 target!)
				"vprice 2 0 2 10 15 210 10",   // pure PoW below -> False
				"vprice 4 3 3 15 15 210 10",   // mixed exact lhs==rhs -> True (Fault #3 target!)
				"vprice 4 3 2 15 15 210 10",   // mixed below -> False
				"vprice 5 6 0 6 5 105 5",      // exact lhs==rhs with non-1000 pF=1200 -> True (Fault #3 target!)
				"vprice 5 5 0 6 5 105 5",      // below with pF=1200 -> False
			},
		},
		{
			name: "higher-price-ordering-and-sentinels",
			lines: []string{
				"hprice 30 2 20 2",
				"hprice 20 2 30 2",
				"hprice 30 3 20 2",
				"hprice 15 3 25 5",
				"hprice 16 3 25 5",
				"hprice 14 3 25 5",
				"hprice 0 1 0 5",
			},
		},

		// 5. Euclidean NextResourcePrice Control Law (Laws 39-47, Fault #1 target)
		{
			name: "nrp-euclidean-step-down-and-clamps",
			lines: []string{
				"nrp 1050 100 100 10 20 1000",   // exact target -> 1050
				"nrp 1050 99 100 10 20 1000",    // FloorDiv(-1050,100)=-11, FloorDiv(-11,20)=-1 -> 1049 (Fault #1!)
				"nrp 1010 9 10 10 5 1000",       // FloorDiv(-1010,10)=-101, FloorDiv(-101,5)=-21 -> 989 -> floored at MinResourcePrice=1000
				"nrp 1100 9 10 10 20 1000",      // FloorDiv(-1100,10)=-110, FloorDiv(-110,20)=-6 -> 1094 vs Trunc -5 -> 1095 (Fault #1!)
				"nrp 2000 1049 1050 10 20 1000", // FloorDiv(-2000,1050)=-2, FloorDiv(-2,20)=-1 -> 1999 vs Trunc 2000 (Fault #1!)
				"nrp 1500 99 100 10 20 1000",    // FloorDiv(-1500,100)=-15, FloorDiv(-15,20)=-1 -> 1499 vs Trunc 1500 (Fault #1!)
				"nrp 1001 99 100 10 20 1000",    // strict step-down hits floor 1000 vs Trunc 1001 (Fault #1!)
				"nrp 1000 0 10 10 20 1000",      // floor clamp at MinResourcePrice=1000
				"nrp 2000 0 10 10 1 1000",       // pMin clamp: 2000 * 90 / 100 = 1800
				"nrp 2000 40 10 10 1 1000",      // pMax clamp: 2000 * 110 / 100 = 2200
				"nrp 2000 120 100 10 20 1000",   // normal step-up: +20 -> 2020
				"nrp 2000 101 100 10 20 1000",   // minimal step-up: +1 -> 2001
			},
		},

		// 6. DynamicPlasmaSpork Gates & PlasmaVariables Bounds (Laws 48-54)
		{
			name: "spork-height1-delay-and-irreversibility",
			lines: []string{
				"spork_reset",
				"spork_chk 0",
				"spork_chk 1",
				"spork_chk 10",
				"spork_act 0", // activates with eh = 6
				"spork_chk 0",
				"spork_chk 1", // height-1 always False
				"spork_chk 5",
				"spork_chk 6", // active at eh=6
				"spork_chk 20",
				"spork_act 20", // irreversible -> ok=False eh=6
				"spork_reset",
				"spork_act 10", // activates with eh = 16
				"spork_chk 1",
				"spork_chk 15",
				"spork_chk 16",
				"spork_chk 17",
				"spork_act 50", // irreversible -> ok=False eh=16
			},
		},
		{
			name: "pvars-bounds-and-target-sum",
			lines: []string{
				"pvars 21 210 21 10 11 10 20",    // exact min max_base & exact sum -> True
				"pvars 21 210 20 10 10 10 20",    // max_base < min -> False
				"pvars 21 210 210 105 105 1 1",   // exact max & min pct/denom -> True
				"pvars 21 210 211 105 105 10 20", // max_base > max -> False
				"pvars 21 210 100 0 50 10 20",    // fused_t == 0 -> False
				"pvars 21 210 100 50 0 10 20",    // pow_t == 0 -> False
				"pvars 21 210 100 60 41 10 20",   // fused_t + pow_t > max_base -> False
				"pvars 21 210 100 50 50 0 20",    // max_pct == 0 -> False
				"pvars 21 210 100 50 50 101 20",  // max_pct > 100 -> False
				"pvars 21 210 100 50 50 10 0",    // denom == 0 -> False
				"pvars 21 210 100 50 50 10 101",  // denom > 100 -> False
				"pvars 21 210 100 50 50 100 100", // exact upper pct/denom -> True
			},
		},
	}
}

// -----------------------------------------------------------------------------
// Deterministic Randomized Scenarios (Step 4, disabled when BEND_RANDOM=0)
// -----------------------------------------------------------------------------

func randomPlasmaScenario(rng *rand.Rand, idx int) plasmaScenario {
	var lines []string
	switch idx % 6 {
	case 0:
		// Randomized fusion lifecycle
		b1 := uint64(200 + rng.Intn(400))
		b2 := uint64(100 + rng.Intn(300))
		lines = append(lines, fmt.Sprintf("fuse_init 10 100 21 50 36 1:%d,2:%d", b1, b2))
		h := uint64(5)
		for step := 0; step < 5; step++ {
			op := rng.Intn(3)
			switch op {
			case 0:
				id := uint64(1 + rng.Intn(4))
				owner := uint64(1 + rng.Intn(2))
				benef := uint64(1 + rng.Intn(3))
				amts := []uint64{50, 100, 105, 150, 200, 300}
				amt := amts[rng.Intn(len(amts))]
				lines = append(lines, fmt.Sprintf("fuse %d %d %d %d %d", h, id, owner, benef, amt))
			case 1:
				h += uint64(10 + rng.Intn(35))
				caller := uint64(1 + rng.Intn(2))
				id := uint64(1 + rng.Intn(4))
				lines = append(lines, fmt.Sprintf("cancel %d %d %d", h, caller, id))
			default:
				lines = append(lines, fmt.Sprintf("fuse_q %d %d", 1+rng.Intn(2), 1+rng.Intn(3)))
			}
		}
	case 1:
		// Randomized submit/confirm/tick + selector
		capU := uint64(2+rng.Intn(6)) * 21
		used := uint64(rng.Intn(int(capU/2) + 1))
		pend := uint64(rng.Intn(int(capU/2) + 1))
		lines = append(lines, fmt.Sprintf("ap_init %d %d %d", capU, used, pend))
		for step := 0; step < 4; step++ {
			switch rng.Intn(4) {
			case 0:
				lines = append(lines, fmt.Sprintf("ap_sub %d", 1+rng.Intn(40)))
			case 1:
				lines = append(lines, fmt.Sprintf("ap_conf %d", 1+rng.Intn(40)))
			case 2:
				lines = append(lines, fmt.Sprintf("ap_tick %d", 1+rng.Intn(30)))
			default:
				budget := uint64(20 + rng.Intn(50))
				nCands := 1 + rng.Intn(4)
				cands := make([]string, nCands)
				for j := 0; j < nCands; j++ {
					a := 1 + rng.Intn(3)
					f := 5 + rng.Intn(30)
					v := rng.Intn(2)
					cands[j] = fmt.Sprintf("%d:%d:%d:%d", a, j+1, f, v)
				}
				lines = append(lines, fmt.Sprintf("sel %d %s", budget, strings.Join(cands, ",")))
			}
		}
	case 2:
		// Randomized PR #346 PoW unsigned, legacy, check, pow_p
		halfWs := []uint64{16, 32, 64}
		for step := 0; step < 5; step++ {
			hw := halfWs[rng.Intn(len(halfWs))]
			modW := hw * 2
			d := uint64(rng.Intn(int(modW)))
			switch rng.Intn(4) {
			case 0:
				lines = append(lines, fmt.Sprintf("pow_u %d %d", modW, d))
			case 1:
				lines = append(lines, fmt.Sprintf("pow_l %d %d", hw, d))
			case 2:
				strict := rng.Intn(2)
				isDP := rng.Intn(2)
				v := uint64(rng.Intn(int(modW)))
				lines = append(lines, fmt.Sprintf("pow_chk %d %d %d %d %d", strict, isDP, hw, d, v))
			default:
				maxPows := []uint64{2, 3, 5, 6, 10}
				mp := maxPows[rng.Intn(len(maxPows))]
				lines = append(lines, fmt.Sprintf("pow_p %d 15 %d", rng.Intn(120), mp))
			}
		}
	case 3:
		// Randomized BasePlasma, PriceValue, ValidPrice, HigherPrice
		for step := 0; step < 5; step++ {
			switch rng.Intn(4) {
			case 0:
				isEmb := rng.Intn(4) == 0
				embBit := 0
				if isEmb {
					embBit = 1
				}
				base := uint64(1 + rng.Intn(50))
				fused := uint64(rng.Intn(20))
				diff := uint64(rng.Intn(5))
				powP := uint64(rng.Intn(12))
				pf := uint64(rng.Intn(16))
				pw := uint64(rng.Intn(16))
				lines = append(lines, fmt.Sprintf("base_p %d %d %d %d %d %d %d", embBit, base, fused, diff, powP, pf, pw))
			case 1:
				lines = append(lines, fmt.Sprintf("pvalue %d %d %d %d",
					rng.Intn(25), rng.Intn(25), 1+rng.Intn(20), 1+rng.Intn(20)))
			case 2:
				scalePs := []uint64{5, 10}
				sp := scalePs[rng.Intn(len(scalePs))]
				sb := 21 * sp
				base := uint64(1 + rng.Intn(10))
				fused := uint64(rng.Intn(15))
				powP := uint64(rng.Intn(10))
				pf := uint64(1 + rng.Intn(18))
				pw := uint64(1 + rng.Intn(18))
				lines = append(lines, fmt.Sprintf("vprice %d %d %d %d %d %d %d", base, fused, powP, pf, pw, sb, sp))
			default:
				lines = append(lines, fmt.Sprintf("hprice %d %d %d %d",
					rng.Intn(40), 1+rng.Intn(10), rng.Intn(40), 1+rng.Intn(10)))
			}
		}
	case 4:
		// Randomized Euclidean NextResourcePrice (bounded |u-t|*p for fast Peano execution)
		for step := 0; step < 4; step++ {
			p := uint64(1000 + rng.Intn(1001))
			t := uint64(10 + rng.Intn(91))
			deltaU := rng.Intn(21) - 10 // [-10, +10]
			var u uint64
			if int(t)+deltaU < 0 {
				u = 0
			} else {
				u = uint64(int(t) + deltaU)
			}
			maxPct := uint64(1 + rng.Intn(25))
			denom := uint64(1 + rng.Intn(25))
			lines = append(lines, fmt.Sprintf("nrp %d %d %d %d %d 1000", p, u, t, maxPct, denom))
		}
	default:
		// Randomized Spork + PlasmaVariables + FusionPlasma
		actH := uint64(rng.Intn(30))
		lines = append(lines,
			"spork_reset",
			"spork_chk 1",
			fmt.Sprintf("spork_act %d", actH),
			fmt.Sprintf("spork_chk %d", actH+5),
			fmt.Sprintf("spork_chk %d", actH+6),
			fmt.Sprintf("spork_act %d", actH+10),
			fmt.Sprintf("pvars 21 210 %d %d %d %d %d",
				18+rng.Intn(196), rng.Intn(120), rng.Intn(120), rng.Intn(105), rng.Intn(105)),
			fmt.Sprintf("fplasma 10 21 50 %d", rng.Intn(700)),
		)
	}
	return plasmaScenario{
		name:  fmt.Sprintf("plasma-rand-%03d", idx),
		lines: lines,
	}
}

func randomPlasmaScenarios(count int, seed int64) []plasmaScenario {
	if count <= 0 {
		return nil
	}
	rng := rand.New(rand.NewSource(seed))
	out := make([]plasmaScenario, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, randomPlasmaScenario(rng, i))
	}
	return out
}

// TestBendPlasma runs Step 4 (written + BEND_RANDOM differential scenarios) and
// Step 5 (with BEND_RANDOM=0 under go test -overlay fault injection) comparing
// production internal/pow & internal/chain.SporkIndex against test/bend/plasma/trace.bend.
func TestBendPlasma(t *testing.T) {
	runner, err := newBendRunner()
	if err != nil {
		emitUnreadable(t, "setup", err.Error())
		return
	}

	randomCount, err := parseEnvInt("BEND_RANDOM", defaultRandomCount)
	if err != nil || randomCount < 0 {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_RANDOM: %v", err))
		return
	}
	seed, err := parseEnvInt64("BEND_SEED", plasmaDefaultRandomSeed)
	if err != nil {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_SEED: %v", err))
		return
	}

	scenarios := writtenPlasmaScenarios()
	scenarios = append(scenarios, randomPlasmaScenarios(randomCount, seed)...)

	steps, diff := runPlasmaScenarios(t, runner, scenarios)
	t.Logf("plasma differential: scenarios=%d steps=%d different=%d (mode=%s random=%d seed=%d)",
		len(scenarios), steps, diff, runner.mode, randomCount, seed)
}

// -----------------------------------------------------------------------------
// Step 6: Sharded Exhaustive Sequence Enumeration (TestBendPlasmaExhaustive)
// -----------------------------------------------------------------------------

type plasmaExState struct {
	step   uint64
	fuseH  uint64
	nextID uint64
	sporkH uint64
}

type plasmaExAction struct {
	name  string
	build func(st plasmaExState) ([]string, plasmaExState)
}

func plasmaAlphabet() []plasmaExAction {
	return []plasmaExAction{
		{
			name: "fuse_ok",
			build: func(st plasmaExState) ([]string, plasmaExState) {
				st.step++
				st.nextID++
				st.fuseH += 5
				return []string{
					fmt.Sprintf("fuse %d %d 1 2 100", st.fuseH, st.nextID),
					"fuse_q 1 2",
				}, st
			},
		},
		{
			name: "cancel_try",
			build: func(st plasmaExState) ([]string, plasmaExState) {
				st.step++
				st.fuseH += 36
				id := st.nextID
				if id == 0 {
					id = 1
				}
				return []string{
					fmt.Sprintf("cancel %d 1 %d", st.fuseH, id),
					"fuse_q 1 2",
				}, st
			},
		},
		{
			name: "ap_sub_conf_tick",
			build: func(st plasmaExState) ([]string, plasmaExState) {
				st.step++
				f := 10 + (st.step%4)*10
				return []string{
					fmt.Sprintf("ap_sub %d", f),
					fmt.Sprintf("ap_conf %d", f),
					fmt.Sprintf("ap_tick %d", 5+(st.step%15)),
				}, st
			},
		},
		{
			name: "sel_skip",
			build: func(st plasmaExState) ([]string, plasmaExState) {
				st.step++
				budget := 25 + (st.step%3)*15
				v0 := st.step % 2
				return []string{
					fmt.Sprintf("sel %d 1:1:20:%d,1:2:10:1,2:1:15:1", budget, v0),
				}, st
			},
		},
		{
			name: "pow_legacy_chk",
			build: func(st plasmaExState) ([]string, plasmaExState) {
				st.step++
				ds := []uint64{2, 15, 16, 30, 31}
				d := ds[st.step%uint64(len(ds))]
				strict := st.step % 2
				return []string{
					fmt.Sprintf("pow_l 16 %d", d),
					fmt.Sprintf("pow_chk %d 0 16 %d %d", strict, d, 2+(st.step%15)),
				}, st
			},
		},
		{
			name: "base_p_mix",
			build: func(st plasmaExState) ([]string, plasmaExState) {
				st.step++
				base := 7 + (st.step%5)*3
				fused := 1 + (st.step % 4)
				powP := 1 + ((st.step + 1) % 4)
				return []string{
					fmt.Sprintf("base_p 0 %d %d 1 %d 3 5", base, fused, powP),
				}, st
			},
		},
		{
			name: "vprice_hprice",
			build: func(st plasmaExState) ([]string, plasmaExState) {
				st.step++
				fused := 2 + (st.step % 3)
				pva := 10 + (st.step%5)*5
				return []string{
					fmt.Sprintf("vprice 2 %d 0 15 10 210 10", fused),
					fmt.Sprintf("hprice %d 2 20 2", pva),
				}, st
			},
		},
		{
			name: "nrp_step",
			build: func(st plasmaExState) ([]string, plasmaExState) {
				st.step++
				p := 1000 + (st.step%4)*50
				us := []uint64{9, 10, 11}
				u := us[st.step%uint64(len(us))]
				return []string{
					fmt.Sprintf("nrp %d %d 10 10 20 1000", p, u),
				}, st
			},
		},
		{
			name: "spork_gate",
			build: func(st plasmaExState) ([]string, plasmaExState) {
				st.step++
				st.sporkH += 4
				return []string{
					fmt.Sprintf("spork_act %d", st.sporkH),
					"spork_chk 1",
					fmt.Sprintf("spork_chk %d", st.sporkH+5),
					fmt.Sprintf("spork_chk %d", st.sporkH+6),
				}, st
			},
		},
		{
			name: "pvars_fplasma",
			build: func(st plasmaExState) ([]string, plasmaExState) {
				st.step++
				mb := 20 + (st.step%3)*40 // 20, 60, 100
				q := (st.step % 6) * 110
				return []string{
					fmt.Sprintf("pvars 21 210 %d 10 10 10 20", mb),
					fmt.Sprintf("fplasma 10 21 50 %d", q),
				}, st
			},
		},
	}
}

func buildPlasmaExhaustiveShard(alphabet []plasmaExAction, depth, totalShards, shard int) ([]plasmaScenario, string) {
	var scenarios []plasmaScenario
	hasher := sha256.New()
	seqIdx := 0

	var dfs func(targetLen int, path []int)
	dfs = func(targetLen int, path []int) {
		if len(path) == targetLen {
			idx := seqIdx
			seqIdx++
			if idx%totalShards != shard {
				return
			}
			names := make([]string, len(path))
			lines := []string{
				"fuse_init 10 100 21 50 36 1:500,2:200",
				"ap_init 105 21 10",
			}
			st := plasmaExState{}
			for i, actIdx := range path {
				act := alphabet[actIdx]
				names[i] = act.name
				var stepLines []string
				stepLines, st = act.build(st)
				lines = append(lines, stepLines...)
			}
			seqName := strings.Join(names, "/")
			hasher.Write([]byte(seqName))
			hasher.Write([]byte{'\n'})
			scenarios = append(scenarios, plasmaScenario{
				name:  seqName,
				lines: lines,
			})
			return
		}
		for i := range alphabet {
			dfs(targetLen, append(path, i))
		}
	}

	for length := 1; length <= depth; length++ {
		dfs(length, make([]int, 0, length))
	}
	return scenarios, hex.EncodeToString(hasher.Sum(nil))
}

// TestBendPlasmaExhaustive runs Step 6 sharded exhaustive sequence comparison
// up to BEND_DEPTH across BEND_SHARDS shards, emitting the exact summary line
// validated by test/bend/summary.py.
// Returns cleanly without skipping when BEND_DEPTH is unset or 0.
func TestBendPlasmaExhaustive(t *testing.T) {
	depth, err := parseEnvInt("BEND_DEPTH", 0)
	if err != nil || depth < 0 {
		emitUnreadable(t, "exhaustive-setup", fmt.Sprintf("invalid BEND_DEPTH: %v", err))
		return
	}
	if depth == 0 {
		return
	}

	totalShards, err := parseEnvInt("BEND_SHARDS", 1)
	if err != nil || totalShards <= 0 {
		emitUnreadable(t, "exhaustive-setup", fmt.Sprintf("invalid BEND_SHARDS: %v", err))
		return
	}
	shard, err := parseEnvInt("BEND_SHARD", 0)
	if err != nil || shard < 0 || shard >= totalShards {
		emitUnreadable(t, "exhaustive-setup", fmt.Sprintf("invalid BEND_SHARD=%d for BEND_SHARDS=%d", shard, totalShards))
		return
	}

	runner, err := newBendRunner()
	if err != nil {
		emitUnreadable(t, "exhaustive-setup", err.Error())
		return
	}

	alphabet := plasmaAlphabet()
	scenarios, namesDigest := buildPlasmaExhaustiveShard(alphabet, depth, totalShards, shard)
	steps, diff := runPlasmaScenarios(t, runner, scenarios)

	fmt.Printf("exhaustive: test=%s shard=%d/%d depth=%d steps=%d compared=%d names=%s different=%d\n",
		t.Name(), shard, totalShards, depth, steps, len(scenarios), namesDigest, diff)
}
