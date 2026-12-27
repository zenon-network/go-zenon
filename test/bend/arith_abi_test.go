//go:build bendrules

package bend_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
)

const (
	defaultBendImage   = "go-zenon-bend:2.0.40"
	defaultRandomCount = 40
	defaultRandomSeed  = int64(20260401)
	traceRelPath       = "test/bend/arith_abi/trace.bend"
	maxBatchCommands   = 400
)

// traceCmd represents a single Phase 0 differential step executable by both
// the real Go implementation and test/bend/arith_abi/trace.bend.
type traceCmd interface {
	cmdLine() string
	evalNode(ctx *arithABIContext) (traceLine string, checkErr string, unreadableErr string)
}

// arithABIContext caches pre-parsed ABI schemas reused across differential steps.
type arithABIContext struct {
	boolArgs        abi.Arguments
	bytes2Args      abi.Arguments
	parsedABI       abi.ABI
	checkBoolMethod abi.Method
}

func newArithABIContext() (*arithABIContext, error) {
	boolTy, err := abi.NewType("bool")
	if err != nil {
		return nil, fmt.Errorf("new bool type: %w", err)
	}
	bytes2Ty, err := abi.NewType("bytes[2]")
	if err != nil {
		return nil, fmt.Errorf("new bytes[2] type: %w", err)
	}
	const schemaJSON = `[{"type":"function","name":"CheckBool","inputs":[{"name":"flag","type":"bool"}]}]`
	parsed, err := abi.ParseJSON([]byte(schemaJSON))
	if err != nil {
		return nil, fmt.Errorf("parse CheckBool ABI: %w", err)
	}
	m, ok := parsed.Methods["CheckBool"]
	if !ok {
		return nil, fmt.Errorf("CheckBool method missing from parsed ABI")
	}
	return &arithABIContext{
		boolArgs:        abi.Arguments{{Name: "flag", Type: boolTy}},
		bytes2Args:      abi.Arguments{{Name: "items", Type: bytes2Ty}},
		parsedABI:       parsed,
		checkBoolMethod: m,
	}, nil
}

func bendBool(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

func signStr(neg bool) string {
	if neg {
		return "neg"
	}
	return "pos"
}

func pad32Len(n int) int {
	if n == 0 {
		return 0
	}
	return ((n + 31) / 32) * 32
}

func absDiffU64(a, b uint64) uint64 {
	if a >= b {
		return a - b
	}
	return b - a
}

// 1. divmod <a> <b>
type cmdDivMod struct {
	a, b uint64
}

func (c cmdDivMod) cmdLine() string {
	return fmt.Sprintf("divmod %d %d", c.a, c.b)
}

func (c cmdDivMod) evalNode(_ *arithABIContext) (string, string, string) {
	if c.b == 0 {
		return "", "", "divmod requires b > 0"
	}
	ua := common.FromUint64(c.a)
	ub := common.FromUint64(c.b)
	q, r, err := ua.DivMod(ub)
	if err != nil {
		return "", "", fmt.Sprintf("Uint256.DivMod(%d, %d): %v", c.a, c.b, err)
	}
	var checkErr string
	qb, ov1 := q.Mul(ub)
	sum, ov2 := qb.Add(r)
	if ov1 || ov2 || sum != ua || r.Cmp(ub) >= 0 {
		checkErr = fmt.Sprintf("divmod euclid invariant violated: %s*%s+%s != %s (r < %s)", q.String(), ub.String(), r.String(), ua.String(), ub.String())
	}
	return fmt.Sprintf("divmod q=%s r=%s", q.String(), r.String()), checkErr, ""
}

// 2. fdiv <pos|neg> <mag> <b>
type cmdFloorDiv struct {
	neg bool
	mag uint64
	b   uint64
}

func (c cmdFloorDiv) cmdLine() string {
	return fmt.Sprintf("fdiv %s %d %d", signStr(c.neg), c.mag, c.b)
}

func (c cmdFloorDiv) evalNode(_ *arithABIContext) (string, string, string) {
	if c.b == 0 || c.b > math.MaxInt64 || c.mag > math.MaxInt64 {
		return "", "", fmt.Sprintf("fdiv invalid operands mag=%d b=%d", c.mag, c.b)
	}
	a := int64(c.mag)
	if c.neg {
		a = -a
	}
	b := int64(c.b)
	q64, err := common.FloorDivInt64(a, b)
	if err != nil {
		return "", "", fmt.Sprintf("FloorDivInt64(%d, %d): %v", a, b, err)
	}
	aBig := big.NewInt(a)
	bBig := big.NewInt(b)
	qBig, err := common.FloorDivBig(aBig, bBig)
	if err != nil {
		return "", "", fmt.Sprintf("FloorDivBig(%d, %d): %v", a, b, err)
	}
	var checkErr string
	if !qBig.IsInt64() || qBig.Int64() != q64 {
		checkErr = fmt.Sprintf("FloorDivInt64=%d disagrees with FloorDivBig=%s", q64, qBig.String())
	} else {
		lo := new(big.Int).Mul(qBig, bBig)
		hi := new(big.Int).Add(lo, bBig)
		if lo.Cmp(aBig) > 0 || aBig.Cmp(hi) >= 0 {
			checkErr = fmt.Sprintf("FloorDiv(%d, %d)=%d violates q*b <= a < (q+1)*b", a, b, q64)
		}
	}
	return fmt.Sprintf("fdiv %d", q64), checkErr, ""
}

// 3. tdiv <pos|neg> <mag> <b>
type cmdTruncDiv struct {
	neg bool
	mag uint64
	b   uint64
}

func (c cmdTruncDiv) cmdLine() string {
	return fmt.Sprintf("tdiv %s %d %d", signStr(c.neg), c.mag, c.b)
}

func (c cmdTruncDiv) evalNode(_ *arithABIContext) (string, string, string) {
	if c.b == 0 || c.b > math.MaxInt64 || c.mag > math.MaxInt64 {
		return "", "", fmt.Sprintf("tdiv invalid operands mag=%d b=%d", c.mag, c.b)
	}
	a := int64(c.mag)
	if c.neg {
		a = -a
	}
	b := int64(c.b)
	q64, err := common.TruncDivInt64(a, b)
	if err != nil {
		return "", "", fmt.Sprintf("TruncDivInt64(%d, %d): %v", a, b, err)
	}
	aBig := big.NewInt(a)
	bBig := big.NewInt(b)
	qBig, err := common.TruncDivBig(aBig, bBig)
	if err != nil {
		return "", "", fmt.Sprintf("TruncDivBig(%d, %d): %v", a, b, err)
	}
	var checkErr string
	if !qBig.IsInt64() || qBig.Int64() != q64 {
		checkErr = fmt.Sprintf("TruncDivInt64=%d disagrees with TruncDivBig=%s", q64, qBig.String())
	} else {
		rem := new(big.Int).Sub(aBig, new(big.Int).Mul(qBig, bBig))
		negB := new(big.Int).Neg(bBig)
		if a >= 0 && (rem.Sign() < 0 || rem.Cmp(bBig) >= 0) {
			checkErr = fmt.Sprintf("TruncDiv(%d, %d)=%d bad non-negative remainder %s", a, b, q64, rem.String())
		} else if a < 0 && (rem.Sign() > 0 || rem.Cmp(negB) <= 0) {
			checkErr = fmt.Sprintf("TruncDiv(%d, %d)=%d bad negative remainder %s", a, b, q64, rem.String())
		}
	}
	return fmt.Sprintf("tdiv %d", q64), checkErr, ""
}

// 4. uadd <base> <a0..a3> <b0..b3>
// Uses the exact per-limb embedding u[i] = (2^64 - base) + a[i], v[i] = b[i]
// so real common.Uint256.Add (radix 2^64) mirrors the 4-limb carry propagation
// and final overflow of Bend's parameterized base-B u256_add bijectively.
type cmdUAdd struct {
	base uint64
	a    [4]uint64
	b    [4]uint64
}

func (c cmdUAdd) cmdLine() string {
	return fmt.Sprintf("uadd %d %d %d %d %d %d %d %d %d",
		c.base, c.a[0], c.a[1], c.a[2], c.a[3], c.b[0], c.b[1], c.b[2], c.b[3])
}

func (c cmdUAdd) evalNode(_ *arithABIContext) (string, string, string) {
	if c.base < 2 || c.base > (uint64(1)<<60) {
		return "", "", fmt.Sprintf("uadd invalid base %d", c.base)
	}
	for i := 0; i < 4; i++ {
		if c.a[i] >= c.base || c.b[i] >= c.base {
			return "", "", fmt.Sprintf("uadd limb out of range for base %d", c.base)
		}
	}
	pad := ^uint64(0) - c.base + 1
	u := common.Uint256{pad + c.a[0], pad + c.a[1], pad + c.a[2], pad + c.a[3]}
	v := common.Uint256{c.b[0], c.b[1], c.b[2], c.b[3]}
	sum, ov := u.Add(v)

	var r [4]uint64
	var checkErr string
	for i := 0; i < 4; i++ {
		if sum[i] >= pad {
			r[i] = sum[i] - pad
		} else {
			r[i] = sum[i]
		}
		if r[i] >= c.base && checkErr == "" {
			checkErr = fmt.Sprintf("uadd recovered limb %d (%d) >= base (%d)", i, r[i], c.base)
		}
	}
	back, underflow := sum.Sub(v)
	if checkErr == "" && (back != u || underflow != ov) {
		checkErr = fmt.Sprintf("uadd/sub cancellation failed: sum.Sub(v)=%v underflow=%v want u=%v ov=%v", back, underflow, u, ov)
	}
	carry := uint64(0)
	if ov {
		carry = 1
	}
	return fmt.Sprintf("uadd %d,%d,%d,%d c=%d", r[0], r[1], r[2], r[3], carry), checkErr, ""
}

// 5. usub <base> <a0..a3> <b0..b3>
// Uses u[i] = a[i], v[i] = b[i] directly in real common.Uint256.Sub: any limb
// borrow wraps into [2^64 - base, 2^64 - 1], which decodes back to [0, base-1]
// by subtracting (2^64 - base), matching Bend's 4-limb u256_sub bijectively.
type cmdUSub struct {
	base uint64
	a    [4]uint64
	b    [4]uint64
}

func (c cmdUSub) cmdLine() string {
	return fmt.Sprintf("usub %d %d %d %d %d %d %d %d %d",
		c.base, c.a[0], c.a[1], c.a[2], c.a[3], c.b[0], c.b[1], c.b[2], c.b[3])
}

func (c cmdUSub) evalNode(_ *arithABIContext) (string, string, string) {
	if c.base < 2 || c.base > (uint64(1)<<60) {
		return "", "", fmt.Sprintf("usub invalid base %d", c.base)
	}
	for i := 0; i < 4; i++ {
		if c.a[i] >= c.base || c.b[i] >= c.base {
			return "", "", fmt.Sprintf("usub limb out of range for base %d", c.base)
		}
	}
	pad := ^uint64(0) - c.base + 1
	u := common.Uint256{c.a[0], c.a[1], c.a[2], c.a[3]}
	v := common.Uint256{c.b[0], c.b[1], c.b[2], c.b[3]}
	diff, underflow := u.Sub(v)

	var r [4]uint64
	var checkErr string
	for i := 0; i < 4; i++ {
		if diff[i] >= pad {
			r[i] = diff[i] - pad
		} else {
			r[i] = diff[i]
		}
		if r[i] >= c.base && checkErr == "" {
			checkErr = fmt.Sprintf("usub recovered limb %d (%d) >= base (%d)", i, r[i], c.base)
		}
	}
	back, ov := diff.Add(v)
	if checkErr == "" && (back != u || ov != underflow) {
		checkErr = fmt.Sprintf("usub/add cancellation failed: diff.Add(v)=%v ov=%v want u=%v underflow=%v", back, ov, u, underflow)
	}
	borrow := uint64(0)
	if underflow {
		borrow = 1
	}
	return fmt.Sprintf("usub %d,%d,%d,%d b=%d", r[0], r[1], r[2], r[3], borrow), checkErr, ""
}

// 6. umul <base> <a0..a3> <b0..b3>
type cmdUMul struct {
	base uint64
	a    [4]uint64
	b    [4]uint64
}

func (c cmdUMul) cmdLine() string {
	return fmt.Sprintf("umul %d %d %d %d %d %d %d %d %d",
		c.base, c.a[0], c.a[1], c.a[2], c.a[3], c.b[0], c.b[1], c.b[2], c.b[3])
}

func encodeBase4Uint256(base uint64, limbs [4]uint64) (common.Uint256, bool) {
	B := common.FromUint64(base)
	var acc common.Uint256
	for i := 3; i >= 0; i-- {
		var ov1, ov2 bool
		acc, ov1 = acc.Mul(B)
		acc, ov2 = acc.Add(common.FromUint64(limbs[i]))
		if ov1 || ov2 {
			return common.Uint256{}, false
		}
	}
	return acc, true
}

func (c cmdUMul) evalNode(_ *arithABIContext) (string, string, string) {
	if c.base < 2 {
		return "", "", fmt.Sprintf("umul invalid base %d", c.base)
	}
	for i := 0; i < 4; i++ {
		if c.a[i] >= c.base || c.b[i] >= c.base {
			return "", "", fmt.Sprintf("umul limb out of range for base %d", c.base)
		}
	}
	ua, okA := encodeBase4Uint256(c.base, c.a)
	ub, okB := encodeBase4Uint256(c.base, c.b)
	if !okA || !okB {
		return "", "", "umul operand encoding overflowed Uint256"
	}
	prod, ov256 := ua.Mul(ub)
	B := common.FromUint64(c.base)
	cur := prod
	var r [4]uint64
	for i := 0; i < 4; i++ {
		q, rem, err := cur.DivMod(B)
		if err != nil {
			return "", "", fmt.Sprintf("umul DivMod(%d): %v", c.base, err)
		}
		r[i] = rem[0]
		cur = q
	}
	ov := ov256 || !cur.IsZero()
	var checkErr string
	if !ub.IsZero() && !ov256 {
		md, err := ua.MulDiv(ub, ub)
		if err != nil || md != ua {
			checkErr = fmt.Sprintf("Uint256.MulDiv(%s, %s, %s) = (%s, %v), want %s", ua.String(), ub.String(), ub.String(), md.String(), err, ua.String())
		}
	}
	return fmt.Sprintf("umul %d,%d,%d,%d ov=%s", r[0], r[1], r[2], r[3], bendBool(ov)), checkErr, ""
}

// 7. bytes 32 256 <n>
type cmdBytes struct {
	n uint64
}

func (c cmdBytes) cmdLine() string {
	return fmt.Sprintf("bytes 32 256 %d", c.n)
}

func (c cmdBytes) evalNode(_ *arithABIContext) (string, string, string) {
	u := common.FromUint64(c.n)
	b32 := u.ToBytes32()
	minB := u.ToMinimalBytes()
	rt := common.FromBytes32(b32)
	rtMin, err := common.FromBytes(minB)
	if err != nil {
		return "", "", fmt.Sprintf("FromBytes(ToMinimalBytes(%d)): %v", c.n, err)
	}
	var checkErr string
	if rt != u {
		checkErr = fmt.Sprintf("FromBytes32(ToBytes32(%d)) = %s != %s", c.n, rt.String(), u.String())
	} else if rtMin != u {
		checkErr = fmt.Sprintf("FromBytes(ToMinimalBytes(%d)) = %s != %s", c.n, rtMin.String(), u.String())
	} else if c.n == 0 && len(minB) != 0 {
		checkErr = fmt.Sprintf("ToMinimalBytes(0) has len %d, want 0", len(minB))
	} else if c.n > 0 && (len(minB) == 0 || minB[0] == 0) {
		checkErr = fmt.Sprintf("ToMinimalBytes(%d) has invalid leading zero or empty slice", c.n)
	}
	return fmt.Sprintf("bytes fixed=%d min=%d rt=%s", len(b32), len(minB), rt.String()), checkErr, ""
}

// 8. bech10 <b0..b9> <extra>
type cmdBech10 struct {
	b     [10]byte
	extra byte
}

func (c cmdBech10) cmdLine() string {
	return fmt.Sprintf("bech10 %d %d %d %d %d %d %d %d %d %d %d",
		c.b[0], c.b[1], c.b[2], c.b[3], c.b[4],
		c.b[5], c.b[6], c.b[7], c.b[8], c.b[9], c.extra)
}

func (c cmdBech10) evalNode(_ *arithABIContext) (string, string, string) {
	if c.extra >= 32 {
		return "", "", fmt.Sprintf("bech10 extra group %d >= 32", c.extra)
	}
	bs := c.b[:]
	gs, err := crypto.ConvertBits(bs, 8, 5, true)
	if err != nil {
		return "", "", fmt.Sprintf("ConvertBits(8->5): %v", err)
	}
	dec, err := crypto.ConvertBits(gs, 5, 8, true)
	if err != nil {
		return "", "", fmt.Sprintf("ConvertBits(5->8): %v", err)
	}
	rt := bytes.Equal(dec, bs)

	gsExtra := make([]byte, len(gs)+1)
	copy(gsExtra, gs)
	gsExtra[len(gs)] = c.extra
	decExtra, err := crypto.ConvertBits(gsExtra, 5, 8, true)
	if err != nil {
		return "", "", fmt.Sprintf("ConvertBits(5->8 extra): %v", err)
	}

	var checkErr string
	encStr, err := crypto.EncodeBech32Bytes("zts", bs)
	if err != nil {
		checkErr = fmt.Sprintf("EncodeBech32Bytes(zts): %v", err)
	} else {
		hrp, decFull, err := crypto.DecodeBech32Bytes(encStr)
		if err != nil || hrp != "zts" || !bytes.Equal(decFull, bs) {
			checkErr = fmt.Sprintf("DecodeBech32Bytes roundtrip failed: hrp=%q err=%v", hrp, err)
		}
	}
	return fmt.Sprintf("bech10 rt=%s len=%d", bendBool(rt), len(decExtra)), checkErr, ""
}

// 9. alias2 <buf> <o0> <l0> <o1> <l1>
// Encodes a real ABI bytes[2] buffer of exact length buf (multiple of 32, >= 96)
// where element j has dataStart = o_j (so length word sits at elemOff_j = o_j - 32)
// and payload length l_j, and unpacks via abi.Arguments.UnpackValues.
type cmdAlias2 struct {
	buf uint64
	o0  uint64
	l0  uint64
	o1  uint64
	l1  uint64
}

func (c cmdAlias2) cmdLine() string {
	return fmt.Sprintf("alias2 %d %d %d %d %d", c.buf, c.o0, c.l0, c.o1, c.l1)
}

func (c cmdAlias2) evalNode(ctx *arithABIContext) (string, string, string) {
	if c.buf < 96 || c.buf%32 != 0 || c.o0 < 96 || c.o1 < 96 {
		return "", "", fmt.Sprintf("alias2 invalid ABI layout buf=%d o0=%d o1=%d", c.buf, c.o0, c.o1)
	}
	if c.o0 == c.o1 && c.l0 != c.l1 {
		return "", "", fmt.Sprintf("alias2 aliased offsets o0=o1=%d require equal lengths (%d != %d)", c.o0, c.l0, c.l1)
	}
	if c.o0 != c.o1 && absDiffU64(c.o0, c.o1) < 32 {
		return "", "", fmt.Sprintf("alias2 distinct length words o0=%d o1=%d overlap (< 32 bytes apart)", c.o0, c.o1)
	}

	raw := make([]byte, c.buf)
	elemOff0 := c.o0 - 32
	elemOff1 := c.o1 - 32
	binary.BigEndian.PutUint64(raw[24:32], elemOff0)
	binary.BigEndian.PutUint64(raw[56:64], elemOff1)
	if elemOff0+32 <= c.buf {
		binary.BigEndian.PutUint64(raw[elemOff0+24:elemOff0+32], c.l0)
	}
	if elemOff1+32 <= c.buf {
		binary.BigEndian.PutUint64(raw[elemOff1+24:elemOff1+32], c.l1)
	}

	vals, err := ctx.bytes2Args.UnpackValues(raw)
	ok := err == nil
	var checkErr string
	if ok {
		arr, typeOK := vals[0].([2][]byte)
		if !typeOK {
			checkErr = fmt.Sprintf("alias2 unpacked unexpected type %T", vals[0])
		} else if uint64(len(arr[0])) != c.l0 || uint64(len(arr[1])) != c.l1 {
			checkErr = fmt.Sprintf("alias2 unpacked lengths (%d,%d) != (%d,%d)", len(arr[0]), len(arr[1]), c.l0, c.l1)
		} else if uint64(len(arr[0])+len(arr[1])) > c.buf {
			checkErr = fmt.Sprintf("alias2 decoded bytes %d exceeded buffer size %d (Issue #269)", len(arr[0])+len(arr[1]), c.buf)
		}
	}
	return fmt.Sprintf("alias2 ok=%s", bendBool(ok)), checkErr, ""
}

// 10. bool <nz> <lo>
type cmdBool struct {
	nz byte
	lo byte
}

func (c cmdBool) cmdLine() string {
	return fmt.Sprintf("bool %d %d", c.nz, c.lo)
}

func (c cmdBool) evalNode(ctx *arithABIContext) (string, string, string) {
	var word [32]byte
	word[30] = c.nz
	word[31] = c.lo
	vals, err := ctx.boolArgs.UnpackValues(word[:])
	if err != nil {
		return "bool None", "", ""
	}
	b, ok := vals[0].(bool)
	if !ok {
		return "", "", fmt.Sprintf("bool unpacked unexpected type %T", vals[0])
	}
	var checkErr string
	if c.nz != 0 || (c.lo != 0 && c.lo != 1) {
		checkErr = fmt.Sprintf("strict bool accepted non-canonical word nz=%d lo=%d as %v", c.nz, c.lo, b)
	}
	return fmt.Sprintf("bool %s", bendBool(b)), checkErr, ""
}

// 11. trail <extra_n>
type cmdTrail struct {
	extra uint64
}

func (c cmdTrail) cmdLine() string {
	return fmt.Sprintf("trail %d", c.extra)
}

func (c cmdTrail) evalNode(ctx *arithABIContext) (string, string, string) {
	raw, err := ctx.parsedABI.PackMethod("CheckBool", true)
	if err != nil {
		return "", "", fmt.Sprintf("PackMethod(CheckBool): %v", err)
	}
	if c.extra > 0 {
		raw = append(raw, make([]byte, c.extra)...)
	}
	hasTrailing, err := abi.HasTrailingBytes(&ctx.checkBoolMethod, raw)
	ok := err == nil && !hasTrailing
	var checkErr string
	if ok != (c.extra == 0) {
		checkErr = fmt.Sprintf("HasTrailingBytes(extra=%d) yielded ok=%v (hasTrailing=%v err=%v)", c.extra, ok, hasTrailing, err)
	}
	return fmt.Sprintf("trail ok=%s", bendBool(ok)), checkErr, ""
}

// 12. arr2 <l0> <l1>
type cmdArr2 struct {
	l0 uint64
	l1 uint64
}

func (c cmdArr2) cmdLine() string {
	return fmt.Sprintf("arr2 %d %d", c.l0, c.l1)
}

func (c cmdArr2) evalNode(ctx *arithABIContext) (string, string, string) {
	in := [2][]byte{make([]byte, c.l0), make([]byte, c.l1)}
	for i := range in[0] {
		in[0][i] = byte((i + 1) & 0xff)
	}
	for i := range in[1] {
		in[1][i] = byte((i + 17) & 0xff)
	}
	packed, err := ctx.bytes2Args.Pack(in)
	if err != nil {
		return "", "", fmt.Sprintf("Pack(bytes[2] lens=%d,%d): %v", c.l0, c.l1, err)
	}
	tailBytes := (32 + pad32Len(int(c.l0))) + (32 + pad32Len(int(c.l1)))
	if len(packed) < tailBytes+32 || (len(packed)-tailBytes)%32 != 0 {
		return "", "", fmt.Sprintf("Pack(bytes[2]) unexpected length %d (tail=%d)", len(packed), tailBytes)
	}
	headWords := (len(packed) - tailBytes) / 32
	first := binary.BigEndian.Uint64(packed[24:32])

	var checkErr string
	vals, err := ctx.bytes2Args.UnpackValues(packed)
	if err != nil {
		checkErr = fmt.Sprintf("bytes[2] unpack roundtrip failed: %v", err)
	} else {
		out, typeOK := vals[0].([2][]byte)
		if !typeOK || !bytes.Equal(out[0], in[0]) || !bytes.Equal(out[1], in[1]) {
			checkErr = "bytes[2] unpack roundtrip payload mismatch"
		}
		if checkErr == "" && headWords >= 2 {
			second := binary.BigEndian.Uint64(packed[56:64])
			wantSecond := uint64(64 + 32 + pad32Len(int(c.l0)))
			if second != wantSecond {
				checkErr = fmt.Sprintf("bytes[2] second head offset=%d, want %d", second, wantSecond)
			}
		}
	}
	return fmt.Sprintf("arr2 head=%d first=%d", headWords, first), checkErr, ""
}

// 13. amt <digits>
type cmdAmt struct {
	digits uint64
}

func (c cmdAmt) cmdLine() string {
	return fmt.Sprintf("amt %d", c.digits)
}

func (c cmdAmt) evalNode(_ *arithABIContext) (string, string, string) {
	s := strings.Repeat("9", int(c.digits))
	_, errCommon := common.ParseDecimal(s, common.MaxAmountDigits)
	errJSONCheck := jsonx.CheckAmountDigits(s)
	_, errJSONParse := jsonx.ParseAmountUint256(s)

	okCommon := errCommon == nil
	okJSONCheck := errJSONCheck == nil
	okJSONParse := errJSONParse == nil

	var checkErr string
	if okCommon != okJSONCheck || okCommon != okJSONParse {
		checkErr = fmt.Sprintf("amount digit cap mismatch for %d digits: common=%v jsonCheck=%v jsonParse=%v",
			c.digits, errCommon, errJSONCheck, errJSONParse)
	}
	return fmt.Sprintf("amt ok=%s", bendBool(okCommon)), checkErr, ""
}

// -----------------------------------------------------------------------------
// Bend 2.0.40 trace runner (native or read-only offline Docker)
// -----------------------------------------------------------------------------

type bendRunner struct {
	repoRoot string
	mode     string
	bendBin  string
	image    string
}

func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err1 := os.Stat(filepath.Join(dir, "go.mod")); err1 == nil {
			if _, err2 := os.Stat(filepath.Join(dir, traceRelPath)); err2 == nil {
				return dir, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("could not locate repository root containing go.mod and %s", traceRelPath)
		}
		dir = parent
	}
}

func findNativeBendBin() string {
	if explicit := strings.TrimSpace(os.Getenv("BEND_BIN")); explicit != "" {
		if st, err := os.Stat(explicit); err == nil && !st.IsDir() {
			return explicit
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		cand := filepath.Join(home, ".bend", "bin", "bend")
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand
		}
	}
	if p, err := exec.LookPath("bend"); err == nil {
		return p
	}
	return ""
}

func newBendRunner() (*bendRunner, error) {
	root, err := findRepoRoot()
	if err != nil {
		return nil, err
	}
	mode := strings.TrimSpace(os.Getenv("BEND_MODE"))
	if mode == "" {
		mode = "auto"
	}
	image := strings.TrimSpace(os.Getenv("BEND_IMAGE"))
	if image == "" {
		image = defaultBendImage
	}

	switch mode {
	case "native":
		bin := findNativeBendBin()
		if bin == "" {
			return nil, fmt.Errorf("BEND_MODE=native but no bend binary found")
		}
		return &bendRunner{repoRoot: root, mode: "native", bendBin: bin, image: image}, nil
	case "docker":
		if _, err := exec.LookPath("docker"); err != nil {
			return nil, fmt.Errorf("BEND_MODE=docker but docker is unavailable: %w", err)
		}
		return &bendRunner{repoRoot: root, mode: "docker", image: image}, nil
	case "auto":
		if bin := findNativeBendBin(); bin != "" {
			return &bendRunner{repoRoot: root, mode: "native", bendBin: bin, image: image}, nil
		}
		if _, err := exec.LookPath("docker"); err != nil {
			return nil, fmt.Errorf("no native bend binary found and docker is unavailable: %w", err)
		}
		return &bendRunner{repoRoot: root, mode: "docker", image: image}, nil
	default:
		return nil, fmt.Errorf("unsupported BEND_MODE=%q", mode)
	}
}

func (r *bendRunner) runBatch(cmdLines []string) ([]string, error) {
	if len(cmdLines) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(cmdLines))
	for start := 0; start < len(cmdLines); start += maxBatchCommands {
		end := start + maxBatchCommands
		if end > len(cmdLines) {
			end = len(cmdLines)
		}
		chunkOut, err := r.runChunk(cmdLines[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, chunkOut...)
	}
	return out, nil
}

func (r *bendRunner) runChunk(cmdLines []string) ([]string, error) {
	tmpDir, err := os.MkdirTemp("", "go-zenon-bend-trace-*")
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
	if r.mode == "native" {
		cmd = exec.Command(r.bendBin, traceRelPath, "file", cmdPath)
		cmd.Dir = r.repoRoot
		cmd.Env = append(os.Environ(), "BEND_NO_TELEMETRY=1")
	} else {
		cmd = exec.Command(
			"docker", "run", "--rm", "--network", "none",
			"-v", r.repoRoot+":/work:ro",
			"-v", tmpDir+":/bendio:ro",
			r.image,
			traceRelPath, "file", "/bendio/cmds.txt",
		)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("bend trace execution failed (%v): stderr=%q", err, strings.TrimSpace(stderr.String()))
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
		return nil, fmt.Errorf("bend trace line count mismatch: got %d lines, want %d (stderr=%q)",
			len(lines), len(cmdLines), strings.TrimSpace(stderr.String()))
	}
	return lines, nil
}

// -----------------------------------------------------------------------------
// Scenario execution & strict spec/09 §4.2 reporting
// -----------------------------------------------------------------------------

type diffScenario struct {
	name  string
	steps []traceCmd
}

func emitUnreadable(t *testing.T, scenario, reason string) {
	t.Helper()
	fmt.Printf("bend-unreadable: %s: the call could not be read back: %s\n", scenario, reason)
	t.Errorf("bend-unreadable in %s: %s", scenario, reason)
}

func emitDiff(t *testing.T, scenario, nodeLine, modelLine string) {
	t.Helper()
	fmt.Printf("bend-diff: %s: the node and the model disagree\n", scenario)
	fmt.Printf("  node:  %s\n", nodeLine)
	fmt.Printf("  model: %s\n", modelLine)
	t.Errorf("bend-diff in %s: node=%q vs model=%q", scenario, nodeLine, modelLine)
}

func emitCheck(t *testing.T, scenario string, stepIdx int, details string) {
	t.Helper()
	fmt.Printf("bend-check: %s step %d: %s\n", scenario, stepIdx, details)
	t.Errorf("bend-check in %s step %d: %s", scenario, stepIdx, details)
}

func runScenarios(t *testing.T, runner *bendRunner, ctx *arithABIContext, scenarios []diffScenario) (totalSteps int, different int) {
	t.Helper()

	allCmdLines := make([]string, 0, len(scenarios)*2)
	for _, sc := range scenarios {
		for _, step := range sc.steps {
			allCmdLines = append(allCmdLines, step.cmdLine())
		}
	}

	modelLines, err := runner.runBatch(allCmdLines)
	if err != nil {
		name := "batch"
		if len(scenarios) > 0 {
			name = scenarios[0].name
		}
		emitUnreadable(t, name, err.Error())
		return len(allCmdLines), len(scenarios)
	}

	cursor := 0
	for _, sc := range scenarios {
		scDiff := false
		for stepIdx, step := range sc.steps {
			modelLine := modelLines[cursor]
			cursor++
			totalSteps++

			nodeLine, checkErr, unreadableErr := step.evalNode(ctx)
			if unreadableErr != "" {
				emitUnreadable(t, sc.name, unreadableErr)
				scDiff = true
				continue
			}
			if strings.HasPrefix(modelLine, "err ") {
				emitUnreadable(t, sc.name, fmt.Sprintf("model returned error line %q for %q", modelLine, step.cmdLine()))
				scDiff = true
				continue
			}
			if nodeLine != modelLine {
				emitDiff(t, sc.name, nodeLine, modelLine)
				scDiff = true
			}
			if checkErr != "" {
				emitCheck(t, sc.name, stepIdx, checkErr)
				scDiff = true
			}
		}
		if scDiff {
			different++
		}
	}
	return totalSteps, different
}

// -----------------------------------------------------------------------------
// Written + randomized scenarios for Step 4 & Step 5
// -----------------------------------------------------------------------------

func writtenArithABIScenarios() []diffScenario {
	return []diffScenario{
		// 1. Unsigned DivMod
		{name: "divmod-exact", steps: []traceCmd{cmdDivMod{a: 100, b: 20}}},
		{name: "divmod-remainder", steps: []traceCmd{cmdDivMod{a: 103, b: 7}}},
		{name: "divmod-zero-dividend", steps: []traceCmd{cmdDivMod{a: 0, b: 19}}},
		{name: "divmod-lt-divisor", steps: []traceCmd{cmdDivMod{a: 5, b: 17}}},

		// 2. Signed FloorDiv (Dynamic Plasma step-down, Fault #2 target)
		{name: "floor-div-neg-1-20", steps: []traceCmd{cmdFloorDiv{neg: true, mag: 1, b: 20}}},
		{name: "floor-div-neg-20-20", steps: []traceCmd{cmdFloorDiv{neg: true, mag: 20, b: 20}}},
		{name: "floor-div-neg-21-20", steps: []traceCmd{cmdFloorDiv{neg: true, mag: 21, b: 20}}},
		{name: "floor-div-neg-zero", steps: []traceCmd{cmdFloorDiv{neg: true, mag: 0, b: 20}}},
		{name: "floor-div-pos-41-20", steps: []traceCmd{cmdFloorDiv{neg: false, mag: 41, b: 20}}},

		// 3. Signed TruncDiv
		{name: "trunc-div-neg-1-20", steps: []traceCmd{cmdTruncDiv{neg: true, mag: 1, b: 20}}},
		{name: "trunc-div-neg-20-20", steps: []traceCmd{cmdTruncDiv{neg: true, mag: 20, b: 20}}},
		{name: "trunc-div-neg-21-20", steps: []traceCmd{cmdTruncDiv{neg: true, mag: 21, b: 20}}},
		{name: "trunc-div-pos-41-20", steps: []traceCmd{cmdTruncDiv{neg: false, mag: 41, b: 20}}},

		// 4. 4-Limb Uint256 Add (Fault #1 target)
		{name: "u256-add-carry-limb0", steps: []traceCmd{cmdUAdd{base: 8, a: [4]uint64{7, 0, 0, 0}, b: [4]uint64{1, 0, 0, 0}}}},
		{name: "u256-add-cascade-overflow", steps: []traceCmd{cmdUAdd{base: 8, a: [4]uint64{7, 7, 7, 7}, b: [4]uint64{1, 0, 0, 0}}}},
		{name: "u256-add-mid-carry", steps: []traceCmd{cmdUAdd{base: 16, a: [4]uint64{15, 15, 0, 0}, b: [4]uint64{1, 0, 0, 0}}}},

		// 5. 4-Limb Uint256 Sub
		{name: "u256-sub-borrow-limb0", steps: []traceCmd{cmdUSub{base: 8, a: [4]uint64{0, 1, 0, 0}, b: [4]uint64{1, 0, 0, 0}}}},
		{name: "u256-sub-cascade-underflow", steps: []traceCmd{cmdUSub{base: 8, a: [4]uint64{0, 0, 0, 0}, b: [4]uint64{1, 0, 0, 0}}}},

		// 6. 4-Limb Uint256 Mul
		{name: "u256-mul-exact", steps: []traceCmd{cmdUMul{base: 8, a: [4]uint64{3, 0, 0, 0}, b: [4]uint64{2, 0, 0, 0}}}},
		{name: "u256-mul-cross-limb", steps: []traceCmd{cmdUMul{base: 8, a: [4]uint64{7, 1, 0, 0}, b: [4]uint64{5, 2, 0, 0}}}},
		{name: "u256-mul-high-overflow", steps: []traceCmd{cmdUMul{base: 8, a: [4]uint64{0, 0, 1, 0}, b: [4]uint64{0, 0, 1, 0}}}},

		// 7. ToBytes32 vs ToMinimalBytes
		{name: "bytes-zero", steps: []traceCmd{cmdBytes{n: 0}}},
		{name: "bytes-one", steps: []traceCmd{cmdBytes{n: 1}}},
		{name: "bytes-255", steps: []traceCmd{cmdBytes{n: 255}}},
		{name: "bytes-256", steps: []traceCmd{cmdBytes{n: 256}}},
		{name: "bytes-1024", steps: []traceCmd{cmdBytes{n: 1024}}},

		// 8. Bech32 ConvertBits 10B ZTS (pad=true)
		{name: "bech10-zts-znn", steps: []traceCmd{cmdBech10{b: [10]byte{0, 0, 0, 0, 1, 0, 0, 0, 0, 2}, extra: 0}}},
		{name: "bech10-zts-mixed", steps: []traceCmd{cmdBech10{b: [10]byte{255, 128, 64, 32, 16, 8, 4, 2, 1, 0}, extra: 17}}},

		// 9. ABI Dynamic Aliasing Budget Guard (Issue #269, Fault #3 target)
		{name: "abi-alias2-over-budget", steps: []traceCmd{cmdAlias2{buf: 256, o0: 96, l0: 160, o1: 96, l1: 160}}},
		{name: "abi-alias2-tight-over-budget", steps: []traceCmd{cmdAlias2{buf: 256, o0: 96, l0: 129, o1: 96, l1: 129}}},
		{name: "abi-alias2-asym-over-budget", steps: []traceCmd{cmdAlias2{buf: 256, o0: 96, l0: 160, o1: 128, l1: 128}}},
		{name: "abi-alias2-tight-exact-budget", steps: []traceCmd{cmdAlias2{buf: 256, o0: 96, l0: 128, o1: 96, l1: 128}}},
		{name: "abi-alias2-disjoint-ok", steps: []traceCmd{cmdAlias2{buf: 256, o0: 96, l0: 32, o1: 160, l1: 64}}},
		{name: "abi-alias2-oob-len", steps: []traceCmd{cmdAlias2{buf: 256, o0: 224, l0: 64, o1: 96, l1: 32}}},
		{name: "abi-alias2-oob-offset", steps: []traceCmd{cmdAlias2{buf: 128, o0: 160, l0: 0, o1: 96, l1: 0}}},

		// 10. ABI Strict Bool Padding (Quirk 3, Fault #4 target)
		{name: "abi-bool-dirty-hi-one", steps: []traceCmd{cmdBool{nz: 1, lo: 1}}},
		{name: "abi-bool-dirty-hi-zero", steps: []traceCmd{cmdBool{nz: 1, lo: 0}}},
		{name: "abi-bool-dirty-hi-ff", steps: []traceCmd{cmdBool{nz: 255, lo: 1}}},
		{name: "abi-bool-clean-false", steps: []traceCmd{cmdBool{nz: 0, lo: 0}}},
		{name: "abi-bool-clean-true", steps: []traceCmd{cmdBool{nz: 0, lo: 1}}},
		{name: "abi-bool-invalid-two", steps: []traceCmd{cmdBool{nz: 0, lo: 2}}},

		// 11. ABI Canonical Repack / Trailing-Bytes Check (Quirk 6 / PL-8)
		{name: "abi-trail-exact", steps: []traceCmd{cmdTrail{extra: 0}}},
		{name: "abi-trail-1byte", steps: []traceCmd{cmdTrail{extra: 1}}},
		{name: "abi-trail-4bytes", steps: []traceCmd{cmdTrail{extra: 4}}},
		{name: "abi-trail-32bytes", steps: []traceCmd{cmdTrail{extra: 32}}},
		{name: "abi-trail-64bytes", steps: []traceCmd{cmdTrail{extra: 64}}},

		// 12. ABI Fixed Array T[2] of Dynamic Elements (Quirk 1: no outer offset)
		{name: "abi-arr2-empty-empty", steps: []traceCmd{cmdArr2{l0: 0, l1: 0}}},
		{name: "abi-arr2-5-33", steps: []traceCmd{cmdArr2{l0: 5, l1: 33}}},
		{name: "abi-arr2-32-64", steps: []traceCmd{cmdArr2{l0: 32, l1: 64}}},

		// 13. JSON / Decimal MaxAmountDigits = 77 Cap
		{name: "amt-0-digits", steps: []traceCmd{cmdAmt{digits: 0}}},
		{name: "amt-1-digit", steps: []traceCmd{cmdAmt{digits: 1}}},
		{name: "amt-77-digits", steps: []traceCmd{cmdAmt{digits: 77}}},
		{name: "amt-78-digits", steps: []traceCmd{cmdAmt{digits: 78}}},
		{name: "amt-100-digits", steps: []traceCmd{cmdAmt{digits: 100}}},
	}
}

func randomTraceCmd(rng *rand.Rand) traceCmd {
	switch rng.Intn(13) {
	case 0:
		return cmdDivMod{a: uint64(rng.Intn(500)), b: uint64(1 + rng.Intn(64))}
	case 1:
		return cmdFloorDiv{neg: rng.Intn(2) == 0, mag: uint64(rng.Intn(400)), b: uint64(1 + rng.Intn(40))}
	case 2:
		return cmdTruncDiv{neg: rng.Intn(2) == 0, mag: uint64(rng.Intn(400)), b: uint64(1 + rng.Intn(40))}
	case 3:
		bases := []uint64{2, 4, 8, 16, 32}
		base := bases[rng.Intn(len(bases))]
		return cmdUAdd{
			base: base,
			a:    [4]uint64{uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base)))},
			b:    [4]uint64{uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base)))},
		}
	case 4:
		bases := []uint64{2, 4, 8, 16, 32}
		base := bases[rng.Intn(len(bases))]
		return cmdUSub{
			base: base,
			a:    [4]uint64{uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base)))},
			b:    [4]uint64{uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base)))},
		}
	case 5:
		bases := []uint64{2, 4, 8}
		base := bases[rng.Intn(len(bases))]
		return cmdUMul{
			base: base,
			a:    [4]uint64{uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base)))},
			b:    [4]uint64{uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base))), uint64(rng.Intn(int(base)))},
		}
	case 6:
		return cmdBytes{n: uint64(rng.Intn(2049))}
	case 7:
		var bs [10]byte
		for i := range bs {
			bs[i] = byte(rng.Intn(256))
		}
		return cmdBech10{b: bs, extra: byte(rng.Intn(32))}
	case 8:
		buf := uint64(3+rng.Intn(6)) * 32 // 96..256
		slots := int((buf - 96) / 32)     // 0..5
		if rng.Intn(2) == 0 || slots == 0 {
			// Aliased elements sharing the same length word.
			o := uint64(96 + rng.Intn(slots+1)*32)
			l := uint64(rng.Intn(int(buf) + 1))
			return cmdAlias2{buf: buf, o0: o, l0: l, o1: o, l1: l}
		}
		// Distinct non-overlapping length words (at least 32 bytes apart).
		i0 := rng.Intn(slots + 1)
		i1 := rng.Intn(slots + 1)
		if i0 == i1 {
			i1 = (i1 + 1) % (slots + 1)
		}
		o0 := uint64(96 + i0*32)
		o1 := uint64(96 + i1*32)
		l0 := uint64(rng.Intn(int(buf) + 1))
		l1 := uint64(rng.Intn(int(buf) + 1))
		return cmdAlias2{buf: buf, o0: o0, l0: l0, o1: o1, l1: l1}
	case 9:
		nzVals := []byte{0, 0, 1, 2, 127, 255}
		loVals := []byte{0, 1, 2, 255}
		return cmdBool{nz: nzVals[rng.Intn(len(nzVals))], lo: loVals[rng.Intn(len(loVals))]}
	case 10:
		extras := []uint64{0, 0, 1, 3, 4, 16, 31, 32, 33, 64}
		return cmdTrail{extra: extras[rng.Intn(len(extras))]}
	case 11:
		return cmdArr2{l0: uint64(rng.Intn(97)), l1: uint64(rng.Intn(97))}
	default:
		digitChoices := []uint64{0, 1, 2, 10, 38, 76, 77, 78, 79, 95}
		return cmdAmt{digits: digitChoices[rng.Intn(len(digitChoices))]}
	}
}

func randomArithABIScenarios(count int, seed int64) []diffScenario {
	if count <= 0 {
		return nil
	}
	rng := rand.New(rand.NewSource(seed))
	out := make([]diffScenario, 0, count)
	for i := 0; i < count; i++ {
		steps := make([]traceCmd, 6)
		for s := range steps {
			steps[s] = randomTraceCmd(rng)
		}
		out = append(out, diffScenario{
			name:  fmt.Sprintf("rand-%03d", i),
			steps: steps,
		})
	}
	return out
}

func parseEnvInt(name string, def int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s=%q: %w", name, raw, err)
	}
	return v, nil
}

func parseEnvInt64(name string, def int64) (int64, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid %s=%q: %w", name, raw, err)
	}
	return v, nil
}

// TestBendArithABI runs Step 4 (written + BEND_RANDOM differential scenarios)
// and Step 5 (with BEND_RANDOM=0 under go test -overlay fault injection) against
// test/bend/arith_abi/trace.bend.
func TestBendArithABI(t *testing.T) {
	runner, err := newBendRunner()
	if err != nil {
		emitUnreadable(t, "setup", err.Error())
		return
	}
	ctx, err := newArithABIContext()
	if err != nil {
		emitUnreadable(t, "setup", err.Error())
		return
	}

	randomCount, err := parseEnvInt("BEND_RANDOM", defaultRandomCount)
	if err != nil || randomCount < 0 {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_RANDOM: %v", err))
		return
	}
	seed, err := parseEnvInt64("BEND_SEED", defaultRandomSeed)
	if err != nil {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_SEED: %v", err))
		return
	}

	scenarios := writtenArithABIScenarios()
	scenarios = append(scenarios, randomArithABIScenarios(randomCount, seed)...)

	steps, diff := runScenarios(t, runner, ctx, scenarios)
	t.Logf("arith_abi differential: scenarios=%d steps=%d different=%d (mode=%s random=%d seed=%d)",
		len(scenarios), steps, diff, runner.mode, randomCount, seed)
}

// -----------------------------------------------------------------------------
// Step 6: Sharded Exhaustive Sequence Enumeration (TestBendArithABIExhaustive)
// -----------------------------------------------------------------------------

type exhaustiveAction struct {
	name  string
	build func(state uint64) (traceCmd, uint64)
}

// arithABIAlphabet defines the deterministic Step 6 action alphabet covering all
// 13 Phase 0 trace operations. Each step consumes and updates a bounded state
// value so distinct action orders exercise distinct inputs across sequences.
func arithABIAlphabet() []exhaustiveAction {
	return []exhaustiveAction{
		{
			name: "divmod",
			build: func(st uint64) (traceCmd, uint64) {
				b := uint64(2 + (st % 19))
				a := uint64(7 + (st*13)%251)
				return cmdDivMod{a: a, b: b}, (st*3 + 1) % 64
			},
		},
		{
			name: "fdiv_neg",
			build: func(st uint64) (traceCmd, uint64) {
				b := uint64(3 + (st % 20))
				mag := uint64(1 + (st*7)%127)
				return cmdFloorDiv{neg: true, mag: mag, b: b}, (st*5 + 2) % 64
			},
		},
		{
			name: "tdiv_neg",
			build: func(st uint64) (traceCmd, uint64) {
				b := uint64(3 + (st % 20))
				mag := uint64(1 + (st*11)%127)
				return cmdTruncDiv{neg: true, mag: mag, b: b}, (st*7 + 3) % 64
			},
		},
		{
			name: "uadd_carry",
			build: func(st uint64) (traceCmd, uint64) {
				a0 := uint64(7 - (st % 2))
				a1 := uint64(st % 8)
				a2 := uint64((st / 4) % 8)
				a3 := uint64((st / 8) % 8)
				b0 := uint64(1 + (st % 3))
				return cmdUAdd{base: 8, a: [4]uint64{a0, a1, a2, a3}, b: [4]uint64{b0, 0, 0, 0}}, (st + 5) % 64
			},
		},
		{
			name: "usub_borrow",
			build: func(st uint64) (traceCmd, uint64) {
				a0 := uint64(st % 4)
				a1 := uint64((st / 2) % 8)
				b0 := uint64(1 + (st % 7))
				b1 := uint64((st / 8) % 8)
				return cmdUSub{base: 8, a: [4]uint64{a0, a1, 0, 0}, b: [4]uint64{b0, b1, 0, 0}}, (st + 7) % 64
			},
		},
		{
			name: "umul_limbs",
			build: func(st uint64) (traceCmd, uint64) {
				a0 := uint64(1 + (st % 7))
				a2 := uint64((st / 8) % 2)
				b0 := uint64(1 + ((st + 2) % 7))
				b2 := uint64((st / 4) % 2)
				return cmdUMul{base: 8, a: [4]uint64{a0, 0, a2, 0}, b: [4]uint64{b0, 0, b2, 0}}, (st + 11) % 64
			},
		},
		{
			name: "bytes_canon",
			build: func(st uint64) (traceCmd, uint64) {
				vals := []uint64{0, 1, 255, 256, 513, 1024}
				n := vals[st%uint64(len(vals))]
				return cmdBytes{n: n}, (st + 13) % 64
			},
		},
		{
			name: "bech10_pad",
			build: func(st uint64) (traceCmd, uint64) {
				var bs [10]byte
				for i := range bs {
					bs[i] = byte((st*17 + uint64(i)*31) & 0xff)
				}
				return cmdBech10{b: bs, extra: byte(st % 32)}, (st + 17) % 64
			},
		},
		{
			name: "alias2_reject",
			build: func(st uint64) (traceCmd, uint64) {
				l := uint64(129 + (st % 32)) // 129..160 => 96+l<=256, 2*l>256
				return cmdAlias2{buf: 256, o0: 96, l0: l, o1: 96, l1: l}, (st + 19) % 64
			},
		},
		{
			name: "alias2_accept",
			build: func(st uint64) (traceCmd, uint64) {
				l0 := uint64(16 + (st % 32))
				l1 := uint64(16 + ((st * 3) % 48))
				return cmdAlias2{buf: 256, o0: 96, l0: l0, o1: 160, l1: l1}, (st + 23) % 64
			},
		},
		{
			name: "bool_dirty",
			build: func(st uint64) (traceCmd, uint64) {
				nz := byte(1 + (st % 255))
				lo := byte(st % 3)
				return cmdBool{nz: nz, lo: lo}, (st + 29) % 64
			},
		},
		{
			name: "bool_clean",
			build: func(st uint64) (traceCmd, uint64) {
				return cmdBool{nz: 0, lo: byte(st % 3)}, (st + 31) % 64
			},
		},
		{
			name: "trail_check",
			build: func(st uint64) (traceCmd, uint64) {
				extras := []uint64{0, 1, 4, 32, 64}
				return cmdTrail{extra: extras[st%uint64(len(extras))]}, (st + 37) % 64
			},
		},
		{
			name: "arr2_head",
			build: func(st uint64) (traceCmd, uint64) {
				l0 := uint64((st * 5) % 65)
				l1 := uint64((st * 7) % 65)
				return cmdArr2{l0: l0, l1: l1}, (st + 41) % 64
			},
		},
		{
			name: "amt_cap",
			build: func(st uint64) (traceCmd, uint64) {
				choices := []uint64{0, 1, 77, 78}
				return cmdAmt{digits: choices[st%uint64(len(choices))]}, (st + 43) % 64
			},
		},
	}
}

func buildExhaustiveShardScenarios(alphabet []exhaustiveAction, depth, totalShards, shard int) ([]diffScenario, string) {
	var scenarios []diffScenario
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
			steps := make([]traceCmd, len(path))
			st := uint64(0)
			for i, actIdx := range path {
				act := alphabet[actIdx]
				names[i] = act.name
				steps[i], st = act.build(st)
			}
			seqName := strings.Join(names, "/")
			hasher.Write([]byte(seqName))
			hasher.Write([]byte{'\n'})
			scenarios = append(scenarios, diffScenario{
				name:  seqName,
				steps: steps,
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

// TestBendArithABIExhaustive runs Step 6 sharded exhaustive sequence comparison
// up to BEND_DEPTH across BEND_SHARDS shards, emitting the exact summary line
// validated by test/bend/summary.py.
// When BEND_DEPTH is unset or 0 (e.g., during Steps 4 and 5 where -run
// TestBendArithABI matches both test functions), it returns cleanly.
func TestBendArithABIExhaustive(t *testing.T) {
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
	ctx, err := newArithABIContext()
	if err != nil {
		emitUnreadable(t, "exhaustive-setup", err.Error())
		return
	}

	alphabet := arithABIAlphabet()
	scenarios, namesDigest := buildExhaustiveShardScenarios(alphabet, depth, totalShards, shard)
	steps, diff := runScenarios(t, runner, ctx, scenarios)

	fmt.Printf("exhaustive: test=%s shard=%d/%d depth=%d steps=%d compared=%d names=%s different=%d\n",
		t.Name(), shard, totalShards, depth, steps, len(scenarios), namesDigest, diff)
}
