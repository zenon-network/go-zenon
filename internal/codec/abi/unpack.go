package abi

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// readOffsetOrLen decodes a non-negative int from a 32-byte big-endian ABI word,
// rejecting values that overflow int (high 24 bytes must be 0 and uint64 <= MaxInt).
func readOffsetOrLen(word []byte) (int, error) {
	if len(word) < 32 {
		return 0, fmt.Errorf("abi: short word (%d bytes)", len(word))
	}
	for i := 0; i < 24; i++ {
		if word[i] != 0 {
			return 0, fmt.Errorf("abi: length/offset overflows int")
		}
	}
	u := binary.BigEndian.Uint64(word[24:32])
	if u > uint64(math.MaxInt) {
		return 0, fmt.Errorf("abi: length/offset %d overflows int", u)
	}
	return int(u), nil
}

// readBool enforces Quirk 3: word[0..30] == 0 and word[31] in {0, 1}.
func readBool(word []byte) (bool, error) {
	for i := 0; i < 31; i++ {
		if word[i] != 0 {
			return false, ErrInvalidBool
		}
	}
	switch word[31] {
	case 0:
		return false, nil
	case 1:
		return true, nil
	default:
		return false, ErrInvalidBool
	}
}

// readInteger enforces Quirk 2 and Quirk 3:
// - widths {8, 16, 32, 64} decode from low bytes, ignoring dirty high padding bytes
// - ALL other widths (including int256 and uint256) decode strictly unsigned via SetBytes(word).
func readInteger(t Type, word []byte) any {
	if t.T == UintTy {
		switch t.Size {
		case 8:
			return word[31]
		case 16:
			return binary.BigEndian.Uint16(word[30:32])
		case 32:
			return binary.BigEndian.Uint32(word[28:32])
		case 64:
			return binary.BigEndian.Uint64(word[24:32])
		default:
			return new(big.Int).SetBytes(word[0:32])
		}
	}
	// IntTy
	switch t.Size {
	case 8:
		return int8(word[31])
	case 16:
		return int16(binary.BigEndian.Uint16(word[30:32]))
	case 32:
		return int32(binary.BigEndian.Uint32(word[28:32]))
	case 64:
		return int64(binary.BigEndian.Uint64(word[24:32]))
	default:
		// Quirk 2: intM outside {8,16,32,64} (including int256) unpacks strictly unsigned!
		return new(big.Int).SetBytes(word[0:32])
	}
}

func readFixedBytes(t Type, word []byte) any {
	arr := reflect.New(t.goType).Elem()
	for i := 0; i < t.Size; i++ {
		arr.Index(i).SetUint(uint64(word[i]))
	}
	return arr.Interface()
}

// UnpackValues decodes raw ABI-encoded bytes into a slice of Go values matching args.
// Per canonical Zenon ABI behavior, non-32-byte-aligned inputs are not rejected
// up front; each word and dynamic payload read is individually bounds-checked so
// decoding succeeds whenever every actually-read word/payload is present and
// Quirk 6 HasTrailingBytes can detect 1-31 stray bytes or truncated tail padding.
func (args Arguments) UnpackValues(data []byte) ([]any, error) {
	if len(args) == 0 {
		return nil, nil
	}
	// Reject an unaddressable head before decoding anything, so index below can
	// never wrap past math.MaxInt into a negative or aliased head offset.
	if _, err := args.headSize(); err != nil {
		return nil, err
	}

	out := make([]any, len(args))
	index := 0
	for i, arg := range args {
		val, err := unpackElement(arg.Type, index, data)
		if err != nil {
			return nil, fmt.Errorf("abi: unpacking arg %d (%s): %w", i, arg.Type.String(), err)
		}
		out[i] = val
		// Already bounded by headSize above; re-checked so the index arithmetic
		// stays locally safe if that up-front check is ever moved.
		hb, err := arg.Type.headBytes()
		if err != nil {
			return nil, fmt.Errorf("abi: unpacking arg %d (%s): %w", i, arg.Type.String(), err)
		}
		if hb > math.MaxInt-index {
			return nil, fmt.Errorf("abi: unpacking arg %d (%s): %w: index %d+%d", i, arg.Type.String(), ErrHeadSizeOverflow, index, hb)
		}
		index += hb
	}
	return out, nil
}

// Unpack decodes raw ABI-encoded bytes into dst (a pointer to a single value, *[]any, or *struct).
func (args Arguments) Unpack(dst any, data []byte) error {
	vals, err := args.UnpackValues(data)
	if err != nil {
		return err
	}
	return args.copyToDestination(dst, vals)
}

func unpackElement(t Type, index int, output []byte) (any, error) {
	if index < 0 || index > len(output) || len(output)-index < 32 {
		return nil, fmt.Errorf("abi: cannot marshal in to go type: length insufficient %d require %d", len(output), index+32)
	}

	if t.requiresLengthPrefix() {
		off, err := readOffsetOrLen(output[index : index+32])
		if err != nil {
			return nil, err
		}
		if off < 0 || off > len(output)-32 {
			return nil, fmt.Errorf("abi: offset %d exceeds output length %d", off, len(output))
		}
		length, err := readOffsetOrLen(output[off : off+32])
		if err != nil {
			return nil, err
		}
		begin := off + 32

		switch t.T {
		case SliceTy:
			return forEachUnpack(t, output[begin:], 0, length)
		case BytesTy:
			if length > len(output)-begin {
				return nil, fmt.Errorf("abi: bytes length %d exceeds remaining output %d", length, len(output)-begin)
			}
			res := make([]byte, length)
			copy(res, output[begin:begin+length])
			return res, nil
		case StringTy:
			if length > len(output)-begin {
				return nil, fmt.Errorf("abi: string length %d exceeds remaining output %d", length, len(output)-begin)
			}
			// Quirk 4: arbitrary raw bytes preserved without UTF-8 validation.
			return string(output[begin : begin+length]), nil
		}
	}

	switch t.T {
	case ArrayTy:
		// Quirk 1: ArrayTy has no outer offset word; forEachUnpack resolves dynamic element offsets
		// relative to byte 0 of root output!
		return forEachUnpack(t, output, index, t.Size)
	case BoolTy:
		return readBool(output[index : index+32])
	case UintTy, IntTy:
		return readInteger(t, output[index:index+32]), nil
	case AddressTy:
		// Quirk 3: ignores dirty high 12 padding bytes.
		var a types.Address
		copy(a[:], output[index+12:index+32])
		return a, nil
	case TokenStandardTy:
		// Quirk 3: ignores dirty high 22 padding bytes.
		var z types.ZenonTokenStandard
		copy(z[:], output[index+22:index+32])
		return z, nil
	case HashTy:
		var h types.Hash
		copy(h[:], output[index:index+32])
		return h, nil
	case FixedBytesTy:
		// Quirk 3: ignores dirty trailing padding bytes.
		return readFixedBytes(t, output[index:index+32]), nil
	default:
		return nil, fmt.Errorf("abi: unknown type kind %d", t.T)
	}
}

// forEachUnpack decodes a slice (T[]) or fixed array (T[N]) enforcing Quirk 1 and Quirk 5 (Issue #269).
func forEachUnpack(t Type, output []byte, start, size int) (any, error) {
	// The size check below bounds t.Size (or the decoded slice length), but the
	// allocation uses t.goType and the loops use t.Elem: they must agree first.
	if err := t.checkSequence(); err != nil {
		return nil, err
	}
	if size < 0 || start < 0 || start > len(output) {
		return nil, fmt.Errorf("abi: invalid slice/array bounds start=%d size=%d len=%d", start, size, len(output))
	}
	// Guard before allocation: each element requires at least one 32-byte word (offset or static slot).
	if size > (len(output)-start)/32 {
		return nil, fmt.Errorf("abi: slice/array size %d exceeds output length %d", size, len(output)-start)
	}

	var refSlice reflect.Value
	if t.T == SliceTy {
		refSlice = reflect.MakeSlice(t.goType, size, size)
	} else {
		refSlice = reflect.New(t.goType).Elem()
	}

	elem := *t.Elem
	if elem.isDynamicElem() {
		// Quirk 5 (Issue #269): cumulative decoded byte budget across output prevents aliasing memory bombs.
		decoded := 0
		for j := 0; j < size; j++ {
			slotOff := start + j*32
			elemOff, err := readOffsetOrLen(output[slotOff : slotOff+32])
			if err != nil {
				return nil, err
			}
			if elemOff < 0 || elemOff > len(output)-32 {
				return nil, fmt.Errorf("abi: dynamic element %d offset %d out of bounds (%d)", j, elemOff, len(output))
			}
			elemLen, err := readOffsetOrLen(output[elemOff : elemOff+32])
			if err != nil {
				return nil, err
			}
			if elemLen > len(output)-decoded {
				return nil, ErrAliasedDynamicElements
			}
			decoded += elemLen

			dataStart := elemOff + 32
			if elemLen > len(output)-dataStart {
				return nil, fmt.Errorf("abi: dynamic element %d length %d exceeds remaining output %d", j, elemLen, len(output)-dataStart)
			}

			switch elem.T {
			case BytesTy:
				buf := make([]byte, elemLen)
				copy(buf, output[dataStart:dataStart+elemLen])
				refSlice.Index(j).Set(reflect.ValueOf(buf))
			case StringTy:
				refSlice.Index(j).SetString(string(output[dataStart : dataStart+elemLen]))
			default:
				return nil, fmt.Errorf("abi: unsupported nested dynamic element %s", elem.String())
			}
		}
		return refSlice.Interface(), nil
	}

	for j := 0; j < size; j++ {
		val, err := unpackElement(elem, start+j*32, output)
		if err != nil {
			return nil, err
		}
		refSlice.Index(j).Set(reflect.ValueOf(val))
	}
	return refSlice.Interface(), nil
}

func (args Arguments) copyToDestination(dst any, vals []any) error {
	if dst == nil {
		return fmt.Errorf("abi: cannot unpack into nil destination")
	}
	v := reflect.ValueOf(dst)
	if v.Kind() != reflect.Ptr || v.IsNil() {
		return fmt.Errorf("abi: unpack destination must be a non-nil pointer")
	}
	elem := v.Elem()

	// Support *[]any directly (only empty interface elements, never e.g. *[]error or *[]fmt.Stringer).
	if elem.Kind() == reflect.Slice && elem.Type().Elem().Kind() == reflect.Interface && elem.Type().Elem().NumMethod() == 0 {
		cp := make([]any, len(vals))
		copy(cp, vals)
		elem.Set(reflect.ValueOf(cp))
		return nil
	}

	// Single-argument direct pointer unpack (unless dst is a *struct that isn't a known value type like Uint256)
	if len(args) == 1 && !isUserStruct(elem.Type()) {
		return assignValue(elem, vals[0])
	}

	if elem.Kind() != reflect.Struct {
		return fmt.Errorf("abi: cannot unpack %d arguments into %s", len(args), elem.Type())
	}

	return assignStructFields(args, elem, vals)
}

func isUserStruct(rt reflect.Type) bool {
	if rt.Kind() != reflect.Struct {
		return false
	}
	if rt == reflectBigIntPtr.Elem() {
		return false
	}
	return true
}

func normalizeFieldName(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "_", ""))
}

func assignStructFields(args Arguments, structVal reflect.Value, vals []any) error {
	st := structVal.Type()
	numFields := st.NumField()

	// Collect exported fields
	type fieldInfo struct {
		index int
		name  string
		tag   string
	}
	exported := make([]fieldInfo, 0, numFields)
	for i := 0; i < numFields; i++ {
		sf := st.Field(i)
		if !sf.IsExported() {
			continue
		}
		exported = append(exported, fieldInfo{
			index: i,
			name:  normalizeFieldName(sf.Name),
			tag:   sf.Tag.Get("abi"),
		})
	}

	used := make([]bool, numFields)
	for i, arg := range args {
		targetIdx := -1
		if arg.Name != "" {
			wantNorm := normalizeFieldName(arg.Name)
			// Exact abi tag match first
			for _, f := range exported {
				if f.tag != "" && f.tag == arg.Name && !used[f.index] {
					targetIdx = f.index
					break
				}
			}
			// Normalized case-insensitive match next
			if targetIdx == -1 {
				for _, f := range exported {
					if f.name == wantNorm && !used[f.index] {
						targetIdx = f.index
						break
					}
				}
			}
		} else if i < len(exported) && !used[exported[i].index] {
			targetIdx = exported[i].index
		}
		if targetIdx == -1 {
			return fmt.Errorf("abi: struct %s has no matching exported field for input %d (%q)", st.Name(), i, arg.Name)
		}
		used[targetIdx] = true
		if err := assignValue(structVal.Field(targetIdx), vals[i]); err != nil {
			return fmt.Errorf("abi: setting field %s: %w", st.Field(targetIdx).Name, err)
		}
	}
	return nil
}

func assignValue(dst reflect.Value, src any) error {
	if !dst.CanSet() {
		return fmt.Errorf("cannot set destination of type %s", dst.Type())
	}

	// Support unpacking *big.Int into common.Uint256 (or *common.Uint256)
	if bi, ok := src.(*big.Int); ok {
		if dst.Type() == reflectUint256 {
			u, err := common.FromBigInt(bi)
			if err != nil {
				return err
			}
			dst.Set(reflect.ValueOf(u))
			return nil
		}
		if dst.Type() == reflect.PointerTo(reflectUint256) {
			u, err := common.FromBigInt(bi)
			if err != nil {
				return err
			}
			dst.Set(reflect.ValueOf(&u))
			return nil
		}
		if dst.Type() == reflectBigIntPtr.Elem() {
			dst.Addr().Interface().(*big.Int).Set(bi)
			return nil
		}
	}

	sv := reflect.ValueOf(src)
	if sv.Type().AssignableTo(dst.Type()) {
		dst.Set(sv)
		return nil
	}

	// Handle []*big.Int -> []common.Uint256 and [N]*big.Int -> [N]common.Uint256
	if sv.Kind() == reflect.Slice && dst.Kind() == reflect.Slice {
		n := sv.Len()
		out := reflect.MakeSlice(dst.Type(), n, n)
		for i := 0; i < n; i++ {
			if err := assignValue(out.Index(i), sv.Index(i).Interface()); err != nil {
				return err
			}
		}
		dst.Set(out)
		return nil
	}
	if sv.Kind() == reflect.Array && dst.Kind() == reflect.Array && sv.Len() == dst.Len() {
		out := reflect.New(dst.Type()).Elem()
		for i := 0; i < sv.Len(); i++ {
			if err := assignValue(out.Index(i), sv.Index(i).Interface()); err != nil {
				return err
			}
		}
		dst.Set(out)
		return nil
	}

	return fmt.Errorf("cannot assign %s to %s", sv.Type(), dst.Type())
}
