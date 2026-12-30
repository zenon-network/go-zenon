package abi

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// maxArr is the largest N NewType accepts for T[N]: its own head, N*32 bytes,
// is math.MaxInt-31 on every platform, so one more 32-byte word overflows int.
const maxArr = math.MaxInt / 32

// LUP-143 (#11): every case below previously either panicked in Pack
// (makeslice: cap out of range) or was silently accepted by ParseJSON with a
// head size that wrapped negative or back to a plausible positive value.

func mustNotPanic(t *testing.T, name string, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s panicked: %v", name, r)
		}
	}()
	f()
}

func mustType(t *testing.T, s string) Type {
	t.Helper()
	typ, err := NewType(s)
	if err != nil {
		t.Fatalf("NewType(%q): %v", s, err)
	}
	return typ
}

func argsOf(t *testing.T, typeNames ...string) Arguments {
	t.Helper()
	args := make(Arguments, len(typeNames))
	for i, s := range typeNames {
		args[i] = Argument{Name: fmt.Sprintf("a%d", i), Type: mustType(t, s)}
	}
	return args
}

func entryJSON(kind, name string, typeNames ...string) string {
	inputs := make([]string, len(typeNames))
	for i, s := range typeNames {
		inputs[i] = fmt.Sprintf(`{"name":"a%d","type":%q}`, i, s)
	}
	return fmt.Sprintf(`{"type":%q,"name":%q,"inputs":[%s]}`, kind, name, strings.Join(inputs, ","))
}

func requireHeadOverflow(t *testing.T, name string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected head size overflow error, got nil", name)
	}
	if !errors.Is(err, ErrHeadSizeOverflow) {
		t.Fatalf("%s: expected ErrHeadSizeOverflow, got %v", name, err)
	}
	if !errors.Is(err, ErrInvalidType) {
		t.Fatalf("%s: ErrHeadSizeOverflow must wrap ErrInvalidType, got %v", name, err)
	}
}

var (
	u8Max     = fmt.Sprintf("uint8[%d]", maxArr)
	u8MaxLess = func(k int) string { return fmt.Sprintf("uint8[%d]", maxArr-k) }
	// 3*u8Third*32 > math.MaxInt while 2*u8Third*32 still fits, so only the
	// third addition overflows.
	u8Third = fmt.Sprintf("uint8[%d]", maxArr/3+1)
)

// overflowingHeads are argument lists whose aggregate head exceeds math.MaxInt
// although NewType accepts every element type individually.
var overflowingHeads = []struct {
	name  string
	types []string
}{
	{"2x uint8[max]", []string{u8Max, u8Max}},
	{"3x uint8[max] wraps back positive", []string{u8Max, u8Max, u8Max}},
	{"uint8[max] then address", []string{u8Max, "address"}},
	{"address then uint8[max]", []string{"address", u8Max}},
	{"string then uint8[max]", []string{"string", u8Max}},
	{"uint8[max] then bytes[]", []string{u8Max, "bytes[]"}},
	{"3x uint8[max/3+1]", []string{u8Third, u8Third, u8Third}},
	{"string[max] then bytes[max]", []string{fmt.Sprintf("string[%d]", maxArr), fmt.Sprintf("bytes[%d]", maxArr)}},
	{"hash[max-1] then two words", []string{fmt.Sprintf("hash[%d]", maxArr-1), "bool", "uint256"}},
}

func TestABIHeadSizeOverflowParseJSONRejected(t *testing.T) {
	t.Parallel()

	valid := entryJSON("function", "Ok", "address", "uint256")
	for _, kind := range []string{"function", "variable"} {
		for _, tc := range overflowingHeads {
			name := kind + "/" + tc.name
			bad := entryJSON(kind, "Bad", tc.types...)
			for _, schema := range []string{
				"[" + bad + "]",
				"[" + valid + "," + bad + "]",
				"[" + bad + "," + valid + "]",
			} {
				var err error
				mustNotPanic(t, name, func() { _, err = ParseJSON([]byte(schema)) })
				requireHeadOverflow(t, name, err)
				if !strings.Contains(err.Error(), `"Bad"`) {
					t.Fatalf("%s: error should name the entry: %v", name, err)
				}
			}
		}
	}
}

func TestABIHeadSizeBoundaryAccepted(t *testing.T) {
	t.Parallel()

	maxHead := maxArr * 32 // math.MaxInt-31
	cases := []struct {
		name  string
		kind  string
		types []string
		head  int
	}{
		{"single uint8[max]", "function", []string{u8Max}, maxHead},
		{"uint8[max-1] then address", "function", []string{u8MaxLess(1), "address"}, maxHead},
		{"address then uint8[max-1]", "variable", []string{"address", u8MaxLess(1)}, maxHead},
		{"2x uint8[max/3+1]", "variable", []string{u8Third, u8Third}, 2 * (maxArr/3 + 1) * 32},
	}
	for _, tc := range cases {
		schema := "[" + entryJSON(tc.kind, "Edge", tc.types...) + "]"
		parsed, err := ParseJSON([]byte(schema))
		if err != nil {
			t.Fatalf("%s: ParseJSON rejected an in-range head: %v", tc.name, err)
		}
		var inputs Arguments
		if tc.kind == "function" {
			inputs = parsed.Methods["Edge"].Inputs
		} else {
			inputs = parsed.Variables["Edge"].Inputs
		}
		got, err := inputs.headSize()
		if err != nil || got != tc.head {
			t.Fatalf("%s: headSize = %d, %v; want %d", tc.name, got, err, tc.head)
		}

		// Such a schema can never be satisfied by a real value, but Pack and
		// UnpackValues must fail cleanly rather than pre-allocate the head.
		vals := make([]any, len(inputs))
		for i := range vals {
			vals[i] = [1]uint8{}
		}
		mustNotPanic(t, tc.name+" Pack", func() { _, err = inputs.Pack(vals...) })
		if err == nil {
			t.Fatalf("%s: Pack accepted a value that cannot fill the fixed array", tc.name)
		}
		if errors.Is(err, ErrHeadSizeOverflow) {
			t.Fatalf("%s: in-range head misreported as overflow: %v", tc.name, err)
		}
		mustNotPanic(t, tc.name+" UnpackValues", func() { _, err = inputs.UnpackValues(make([]byte, 256)) })
		if err == nil || errors.Is(err, ErrHeadSizeOverflow) {
			t.Fatalf("%s: UnpackValues = %v; want a short-data error", tc.name, err)
		}
	}
}

func TestABIHeadSizeOverflowPackRejected(t *testing.T) {
	t.Parallel()

	for _, tc := range overflowingHeads {
		args := argsOf(t, tc.types...)
		vals := make([]any, len(args))
		for i := range vals {
			vals[i] = [1]uint8{}
		}
		var err error
		mustNotPanic(t, tc.name, func() { _, err = args.Pack(vals...) })
		requireHeadOverflow(t, tc.name, err)

		// Through the ABI entry points too (bypassing ParseJSON's own check).
		a := ABI{
			Methods:   map[string]Method{"M": {Name: "M", Inputs: args}},
			Variables: map[string]Variable{"V": {Name: "V", Inputs: args}},
		}
		mustNotPanic(t, tc.name+" PackMethod", func() { _, err = a.PackMethod("M", vals...) })
		requireHeadOverflow(t, tc.name+" PackMethod", err)
		mustNotPanic(t, tc.name+" PackVariable", func() { _, err = a.PackVariable("V", vals...) })
		requireHeadOverflow(t, tc.name+" PackVariable", err)
	}
}

// TestABIPackDynamicOffsetOverflowRejected checks the headSize+len(tail)
// offset for length-prefixed arguments: an empty string packs to one 32-byte
// length word, so with headSize == math.MaxInt-31 the first offset is exactly
// headSize and the second is math.MaxInt+1.
func TestABIPackDynamicOffsetOverflowRejected(t *testing.T) {
	t.Parallel()

	args := argsOf(t, "string", "string", u8MaxLess(2))
	if hs, err := args.headSize(); err != nil || hs != math.MaxInt-31 {
		t.Fatalf("headSize = %d, %v; want %d", hs, err, math.MaxInt-31)
	}

	var err error
	mustNotPanic(t, "offset overflow", func() { _, err = args.Pack("", "", [1]uint8{}) })
	requireHeadOverflow(t, "offset overflow", err)
	if !strings.Contains(err.Error(), "packing arg 1") {
		t.Fatalf("overflow must be caught at the second string's offset: %v", err)
	}

	// One string only: its offset is exactly headSize, which still fits, so
	// packing proceeds and fails on the unsatisfiable array instead.
	args = argsOf(t, "string", u8MaxLess(1))
	mustNotPanic(t, "offset at boundary", func() { _, err = args.Pack("", [1]uint8{}) })
	if err == nil || errors.Is(err, ErrHeadSizeOverflow) {
		t.Fatalf("offset == headSize must not be reported as overflow: %v", err)
	}
	if !strings.Contains(err.Error(), "packing arg 1") || !strings.Contains(err.Error(), "length mismatch") {
		t.Fatalf("want array length mismatch at arg 1, got %v", err)
	}
}

func TestABIHeadSizeOverflowUnpackRejected(t *testing.T) {
	t.Parallel()

	for _, tc := range overflowingHeads {
		args := argsOf(t, tc.types...)
		for _, n := range []int{0, 32, 64, 96, 4096} {
			name := fmt.Sprintf("%s/%dB", tc.name, n)
			data := make([]byte, n)
			var err error
			mustNotPanic(t, name, func() { _, err = args.UnpackValues(data) })
			requireHeadOverflow(t, name, err)

			var dst []any
			mustNotPanic(t, name+" Unpack", func() { err = args.Unpack(&dst, data) })
			requireHeadOverflow(t, name+" Unpack", err)
		}

		// Method/variable entry points built without ParseJSON.
		m := Method{Name: "M", Inputs: args}
		a := ABI{
			Methods:   map[string]Method{"M": m},
			Variables: map[string]Variable{"V": {Name: "V", Inputs: args}},
		}
		call := make([]byte, 4+96) // zero selector matches the zero m.id
		var err error
		var dst []any
		mustNotPanic(t, tc.name+" UnpackMethod", func() { err = a.UnpackMethod(&dst, "M", call) })
		requireHeadOverflow(t, tc.name+" UnpackMethod", err)
		mustNotPanic(t, tc.name+" UnpackVariable", func() { err = a.UnpackVariable(&dst, "V", call[4:]) })
		requireHeadOverflow(t, tc.name+" UnpackVariable", err)
		mustNotPanic(t, tc.name+" HasTrailingBytes", func() { _, err = HasTrailingBytes(&m, call) })
		requireHeadOverflow(t, tc.name+" HasTrailingBytes", err)
	}
}

// TestABIProgrammaticArrayHeadBytesChecked covers Type values built from the
// exported fields, bypassing NewType's per-array bound: t.Size*32 itself must
// not wrap.
func TestABIProgrammaticArrayHeadBytesChecked(t *testing.T) {
	t.Parallel()

	u8 := mustType(t, "uint8")
	cases := []struct {
		name     string
		size     int
		overflow bool
	}{
		{"MaxInt", math.MaxInt, true},
		{"max+1", maxArr + 1, true},
		{"zero", 0, false},
		{"negative", -1, false},
		{"MinInt", math.MinInt, false},
	}
	for _, tc := range cases {
		arr := Type{T: ArrayTy, Size: tc.size, Elem: &u8, stringKind: "uint8[?]"}
		_, hbErr := arr.headBytes()
		args := Arguments{{Name: "x", Type: arr}}
		var packErr, unpackErr error
		mustNotPanic(t, tc.name+" Pack", func() { _, packErr = args.Pack([1]uint8{}) })
		mustNotPanic(t, tc.name+" UnpackValues", func() { _, unpackErr = args.UnpackValues(make([]byte, 64)) })
		for what, err := range map[string]error{"headBytes": hbErr, "Pack": packErr, "UnpackValues": unpackErr} {
			if !errors.Is(err, ErrInvalidType) {
				t.Fatalf("%s %s: want ErrInvalidType, got %v", tc.name, what, err)
			}
			if errors.Is(err, ErrHeadSizeOverflow) != tc.overflow {
				t.Fatalf("%s %s: ErrHeadSizeOverflow = %v, want %v (%v)", tc.name, what, !tc.overflow, tc.overflow, err)
			}
		}
	}

	// In range: identical to the previous unchecked t.Size*32.
	for _, size := range []int{1, 2, 7, 1 << 20, maxArr} {
		arr := Type{T: ArrayTy, Size: size, Elem: &u8}
		if hb, err := arr.headBytes(); err != nil || hb != size*32 {
			t.Fatalf("headBytes(size %d) = %d, %v; want %d", size, hb, err, size*32)
		}
	}
	for _, s := range []string{"bool", "uint8", "int256", "address", "tokenStandard", "hash", "bytes32", "string", "bytes", "uint64[]"} {
		if hb, err := mustType(t, s).headBytes(); err != nil || hb != 32 {
			t.Fatalf("headBytes(%s) = %d, %v; want 32", s, hb, err)
		}
	}
}

// TestABIMultiDimensionalArraysStillRejected pins that nested fixed arrays
// (whose head would be the product of their sizes) cannot reach headSize.
func TestABIMultiDimensionalArraysStillRejected(t *testing.T) {
	t.Parallel()

	for _, s := range []string{
		"uint8[2][3]",
		fmt.Sprintf("uint8[%d][%d]", maxArr, maxArr),
		"uint8[][2]",
		"uint8[2][]",
	} {
		if _, err := NewType(s); !errors.Is(err, ErrUnsupportedDimension) {
			t.Fatalf("NewType(%q) = %v; want ErrUnsupportedDimension", s, err)
		}
	}
}

// TestABIPackLargeFixedArrayDoesNotPreallocateHead guards the capped capacity
// hint: a schema with an in-range but enormous head must not allocate it
// before packValue rejects the value. Not parallel, so MemStats is ours.
func TestABIPackLargeFixedArrayDoesNotPreallocateHead(t *testing.T) {
	// 32 GiB head on 64-bit. maxArr-1 leaves room for the string's word on
	// 32-bit, where 1<<30 > maxArr and uint8[maxArr] alone is MaxInt-31 bytes.
	n := min(1<<30, maxArr-1)
	args := argsOf(t, fmt.Sprintf("uint8[%d]", n), "string")
	if _, err := args.headSize(); err != nil {
		t.Fatalf("headSize: %v; the schema must be in range to reach packValue", err)
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := args.Pack([1]uint8{}, "x")
	runtime.ReadMemStats(&after)

	if err == nil || !strings.Contains(err.Error(), "length mismatch") {
		t.Fatalf("Pack = %v; want array length mismatch", err)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 1<<20 {
		t.Fatalf("Pack allocated %d bytes for a value it rejected", grew)
	}
}

// TestABIHeadSizeSmallSchemasUnchanged pins headSize to the previous
// unchecked sum for ordinary argument lists, including small fixed arrays.
func TestABIHeadSizeSmallSchemasUnchanged(t *testing.T) {
	t.Parallel()

	cases := []struct {
		types []string
		want  int
	}{
		{nil, 0},
		{[]string{"address"}, 32},
		{[]string{"string", "bytes", "uint256[]"}, 96},
		{[]string{"uint8[3]", "address", "string[2]"}, 3*32 + 32 + 2*32},
		{[]string{"hash[1]", "bytes32[4]", "bool"}, 32 + 4*32 + 32},
	}
	for _, tc := range cases {
		args := argsOf(t, tc.types...)
		got, err := args.headSize()
		if err != nil || got != tc.want {
			t.Fatalf("headSize(%v) = %d, %v; want %d", tc.types, got, err, tc.want)
		}
	}

	// Round trip with a fixed array between dynamic arguments: offsets still
	// use the full array head.
	args := argsOf(t, "string", "uint64[3]", "bytes")
	packed, err := args.Pack("hi", [3]uint64{1, 2, 3}, []byte{0xaa})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	// head = 32 + 96 + 32 = 160; "hi" tail is 64 bytes, so bytes sits at 224.
	if got, _ := readOffsetOrLen(packed[0:32]); got != 160 {
		t.Fatalf("string offset = %d; want 160", got)
	}
	if got, _ := readOffsetOrLen(packed[128:160]); got != 224 {
		t.Fatalf("bytes offset = %d; want 224", got)
	}
	vals, err := args.UnpackValues(packed)
	if err != nil {
		t.Fatalf("UnpackValues: %v", err)
	}
	if vals[0] != "hi" || vals[1] != [3]uint64{1, 2, 3} || string(vals[2].([]byte)) != "\xaa" {
		t.Fatalf("round trip mismatch: %#v", vals)
	}
}

// allocDuring returns how many bytes f allocated. Callers must not be
// parallel, so the MemStats delta is theirs.
func allocDuring(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestABIPackZeroSizedElementsDoNotPreallocate: a value whose length matches
// T[N] (or sets the length of T[]) but whose elements are zero-sized costs
// nothing to build, so packSequenceElements must not reserve n*32 bytes for
// it before element 0 fails to pack. n*32 itself must not wrap either: before
// the fix, a uint8[] of math.MaxInt zero-sized elements panicked in makeslice.
// Not parallel: it reads MemStats.
func TestABIPackZeroSizedElementsDoNotPreallocate(t *testing.T) {
	n := min(1<<30, maxArr-1) // 32 GiB of slots on 64-bit
	cases := []struct {
		name     string
		typ      string
		val      any
		wantElem string // "" means the slot count itself must overflow
	}{
		{"uint8[n] length-matched", fmt.Sprintf("uint8[%d]", n), make([]struct{}, n), "element 0: cannot pack struct {} as uint8"},
		{"bytes32[n] length-matched", fmt.Sprintf("bytes32[%d]", n), make([]struct{}, n), "element 0: cannot pack struct {} as bytes32"},
		{"string[n] length-matched", fmt.Sprintf("string[%d]", n), make([]struct{}, n), "element 0: cannot pack struct {} as string"},
		{"uint8[] of n", "uint8[]", make([]struct{}, n), "element 0: cannot pack struct {} as uint8"},
		{"uint8[] of maxArr", "uint8[]", make([]struct{}, maxArr), "element 0: cannot pack struct {} as uint8"},
		{"uint8[] of maxArr+1", "uint8[]", make([]struct{}, maxArr+1), ""},
		{"uint8[] of MaxInt", "uint8[]", make([]struct{}, math.MaxInt), ""},
		{"string[] of MaxInt", "string[]", make([]struct{}, math.MaxInt), ""},
	}
	for _, tc := range cases {
		args := argsOf(t, tc.typ)
		var err error
		grew := allocDuring(func() {
			mustNotPanic(t, tc.name, func() { _, err = args.Pack(tc.val) })
		})
		if grew > 1<<20 {
			t.Fatalf("%s: Pack allocated %d bytes for a value it rejected", tc.name, grew)
		}
		if tc.wantElem == "" {
			requireHeadOverflow(t, tc.name, err)
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantElem) {
			t.Fatalf("%s: Pack = %v; want %q", tc.name, err, tc.wantElem)
		}
		if errors.Is(err, ErrInvalidType) {
			t.Fatalf("%s: a value type error must not be reported as an invalid schema: %v", tc.name, err)
		}
	}
}

// TestABIPackSequencesBeyondPreallocUnchanged checks that capping the
// sequence capacity hint does not change the encoding of sequences larger than
// it (maxPackHeadPrealloc/32 = 128 slots).
func TestABIPackSequencesBeyondPreallocUnchanged(t *testing.T) {
	t.Parallel()

	const n = 3*maxPackHeadPrealloc/32 + 5
	fixed := make([]uint64, n)
	strs := make([]string, n)
	for i := range fixed {
		fixed[i] = uint64(i) * 0x0101
		strs[i] = strings.Repeat("z", i%40)
	}
	args := argsOf(t, fmt.Sprintf("uint64[%d]", n), "uint64[]", "string[]")
	packed, err := args.Pack(fixed, fixed, strs)
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}

	// Hand-built expectation: the uint64[n] slots, then offsets for the two
	// slices, then each slice's length word and body.
	word := func(v uint64) []byte { w := packWordUint64(v); return w[:] }
	var want, u64Body, strBody []byte
	for _, v := range fixed {
		want = append(want, word(v)...)
		u64Body = append(u64Body, word(v)...)
	}
	var offs, tails []byte
	for _, s := range strs {
		offs = append(offs, word(uint64(n*32+len(tails)))...)
		tails = append(tails, word(uint64(len(s)))...)
		tails = append(tails, padRight32([]byte(s))...)
	}
	strBody = append(offs, tails...)
	headSize := n*32 + 64
	u64Tail := append(word(n), u64Body...)
	want = append(want, word(uint64(headSize))...)
	want = append(want, word(uint64(headSize+len(u64Tail)))...)
	want = append(want, u64Tail...)
	want = append(want, word(n)...)
	want = append(want, strBody...)
	if !reflect.DeepEqual(packed, want) {
		t.Fatalf("encoding changed: got %d bytes, want %d", len(packed), len(want))
	}

	vals, err := args.UnpackValues(packed)
	if err != nil {
		t.Fatalf("UnpackValues: %v", err)
	}
	var wantArr [n]uint64
	copy(wantArr[:], fixed)
	if vals[0] != wantArr || !reflect.DeepEqual(vals[1], fixed) || !reflect.DeepEqual(vals[2], strs) {
		t.Fatalf("round trip mismatch")
	}
}

// TestABIUnpackRejectsInconsistentSequenceMetadata covers T[N] and T[]
// Types whose exported Size or Elem disagree with the unexported goType that
// forEachUnpack allocates from. Each case previously either allocated far
// beyond the input (Size shrunk after NewType) or panicked in reflect.
// Not parallel: it reads MemStats.
func TestABIUnpackRejectsInconsistentSequenceMetadata(t *testing.T) {
	big := min(1<<40, maxArr) // a 1 TiB goType on 64-bit
	shrunk := mustType(t, fmt.Sprintf("uint8[%d]", big))
	shrunk.Size = 1
	grown := mustType(t, "uint8[1]")
	grown.Size = 2
	zero := mustType(t, "uint8[1]")
	zero.Size = 0

	u8, u16, str := mustType(t, "uint8"), mustType(t, "uint16"), mustType(t, "string")
	word := func(v uint64) []byte { w := packWordUint64(v); return w[:] }
	arrayData := make([]byte, 4*32)
	sliceData := append(append(word(32), word(1)...), word(7)...) // offset 32, length 1, [7]

	cases := []struct {
		name  string
		typ   Type
		data  []byte
		value any
	}{
		{"array Size 0", zero, arrayData, [0]uint8{}},
		{"programmatic array Size 0", Type{T: ArrayTy, Elem: &u8, goType: reflect.ArrayOf(0, u8.goType)}, arrayData, [0]uint8{}},
		{"array Size shrunk below goType length", shrunk, arrayData, [1]uint8{}},
		{"array Size grown past goType length", grown, arrayData, [2]uint8{}},
		{"array nil goType", Type{T: ArrayTy, Size: 1, Elem: &u8}, arrayData, [1]uint8{}},
		{"array nil Elem", Type{T: ArrayTy, Size: 1, goType: reflect.ArrayOf(1, u8.goType)}, arrayData, [1]uint8{}},
		{"array goType is a slice", Type{T: ArrayTy, Size: 1, Elem: &u8, goType: reflect.SliceOf(u8.goType)}, arrayData, [1]uint8{}},
		{"array goType element mismatch", Type{T: ArrayTy, Size: 1, Elem: &u8, goType: reflect.ArrayOf(1, u16.goType)}, arrayData, [1]uint8{}},
		{"string array goType element mismatch", Type{T: ArrayTy, Size: 1, Elem: &str, goType: reflect.ArrayOf(1, u8.goType)}, append(word(32), word(0)...), [1]string{}},
		{"slice nil goType", Type{T: SliceTy, Elem: &u8}, sliceData, []uint8{7}},
		{"slice nil Elem", Type{T: SliceTy, goType: reflect.SliceOf(u8.goType)}, sliceData, []uint8{7}},
		{"slice goType is an array", Type{T: SliceTy, Elem: &u8, goType: reflect.ArrayOf(1, u8.goType)}, sliceData, []uint8{7}},
		{"slice goType element mismatch", Type{T: SliceTy, Elem: &u8, goType: reflect.SliceOf(u16.goType)}, sliceData, []uint8{7}},
	}
	for _, tc := range cases {
		tc.typ.stringKind = tc.name
		if err := tc.typ.checkSequence(); !errors.Is(err, ErrInvalidType) {
			t.Fatalf("%s: checkSequence = %v; want ErrInvalidType", tc.name, err)
		}

		args := Arguments{{Name: "x", Type: tc.typ}}
		var err error
		grew := allocDuring(func() {
			mustNotPanic(t, tc.name+" UnpackValues", func() { _, err = args.UnpackValues(tc.data) })
		})
		if grew > 1<<20 {
			t.Fatalf("%s: UnpackValues allocated %d bytes for %d input bytes", tc.name, grew, len(tc.data))
		}
		if !errors.Is(err, ErrInvalidType) || errors.Is(err, ErrHeadSizeOverflow) {
			t.Fatalf("%s: UnpackValues = %v; want ErrInvalidType (not a head overflow)", tc.name, err)
		}

		// Pack never reads goType, but must not dereference a nil Elem or
		// accept a zero-slot array head.
		mustNotPanic(t, tc.name+" Pack", func() { _, err = args.Pack(tc.value) })
		if (tc.typ.Elem == nil || (tc.typ.T == ArrayTy && tc.typ.Size == 0)) && !errors.Is(err, ErrInvalidType) {
			t.Fatalf("%s: Pack = %v; want ErrInvalidType", tc.name, err)
		}
	}

	// Every sequence NewType builds satisfies checkSequence.
	for _, s := range []string{"uint8[3]", "int256[2]", "bool[1]", "address[]", "tokenStandard[2]", "hash[4]", "bytes32[]", "bytes1[2]", "string[2]", "bytes[]", "uint64[]"} {
		if err := mustType(t, s).checkSequence(); err != nil {
			t.Fatalf("checkSequence(%s) = %v; want nil", s, err)
		}
	}
	// And it never vouches for a non-sequence Type.
	if err := (Type{T: UintTy, Size: 8, Elem: &u8, goType: reflect.ArrayOf(1, u8.goType)}).checkSequence(); !errors.Is(err, ErrInvalidType) {
		t.Fatalf("checkSequence(uint8 with Elem) = %v; want ErrInvalidType", err)
	}
}

// TestABINewTypeArrayOverflowSentinel: NewType reports a T[N] whose head
// cannot be addressed with the same ErrHeadSizeOverflow that headBytes and
// Arguments.headSize use, while malformed sizes stay plain ErrInvalidType.
func TestABINewTypeArrayOverflowSentinel(t *testing.T) {
	t.Parallel()

	for _, s := range []string{
		fmt.Sprintf("uint8[%d]", maxArr+1),
		fmt.Sprintf("string[%d]", maxArr+1),
		fmt.Sprintf("hash[%d]", math.MaxInt),
		"address[99999999999999999999999999]", // does not fit int at all
	} {
		_, err := NewType(s)
		requireHeadOverflow(t, s, err)
	}
	for _, s := range []string{"uint8[0]", "uint8[00]", "uint8[01]", "uint8[-1]", "uint8[x]", "uint8[1x]"} {
		_, err := NewType(s)
		if !errors.Is(err, ErrInvalidType) || errors.Is(err, ErrHeadSizeOverflow) {
			t.Fatalf("NewType(%q) = %v; want ErrInvalidType without ErrHeadSizeOverflow", s, err)
		}
	}
	if typ := mustType(t, u8Max); typ.Size != maxArr {
		t.Fatalf("NewType(%s).Size = %d", u8Max, typ.Size)
	}
}

// TestABISumLenBoundary pins the checked length addition Pack and
// packSequenceElements use before growing or joining buffers.
func TestABISumLenBoundary(t *testing.T) {
	t.Parallel()

	for _, c := range [][3]int{
		{0, 0, 0},
		{1, 2, 3},
		{math.MaxInt - 1, 1, math.MaxInt},
		{1, math.MaxInt - 1, math.MaxInt},
		{0, math.MaxInt, math.MaxInt},
		{math.MaxInt, 0, math.MaxInt},
		{math.MaxInt - 31, 31, math.MaxInt},
	} {
		if got, err := sumLen(c[0], c[1]); err != nil || got != c[2] {
			t.Fatalf("sumLen(%d, %d) = %d, %v; want %d", c[0], c[1], got, err, c[2])
		}
	}
	for _, c := range [][2]int{
		{math.MaxInt, 1},
		{1, math.MaxInt},
		{math.MaxInt - 31, 32},
		{math.MaxInt/2 + 1, math.MaxInt/2 + 1},
		{math.MaxInt, math.MaxInt},
	} {
		_, err := sumLen(c[0], c[1])
		requireHeadOverflow(t, fmt.Sprintf("sumLen(%d, %d)", c[0], c[1]), err)
	}
}
