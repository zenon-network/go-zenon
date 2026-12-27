package abi

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"reflect"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// maxPackHeadPrealloc caps the capacity hint Pack reserves for the tuple head,
// and packSequenceElements for a T[] or T[N] body. Real embedded-contract
// heads are a few hundred bytes.
const maxPackHeadPrealloc = 4 << 10

// sumLen returns a+b for two non-negative encoding lengths, or an error
// wrapping ErrHeadSizeOverflow instead of wrapping past math.MaxInt (where an
// offset word would be corrupted, or append would panic with "len out of
// range"). Pack and packSequenceElements check every buffer they grow or join.
func sumLen(a, b int) (int, error) {
	if b > math.MaxInt-a {
		return 0, fmt.Errorf("%w: %d+%d bytes", ErrHeadSizeOverflow, a, b)
	}
	return a + b, nil
}

var (
	twoTo256 = new(big.Int).Lsh(big.NewInt(1), 256)
	maxU256  = new(big.Int).Sub(twoTo256, big.NewInt(1))
)

// packWordUint64 encodes a uint64 left-padded into 32 big-endian bytes.
func packWordUint64(v uint64) [32]byte {
	var word [32]byte
	binary.BigEndian.PutUint64(word[24:32], v)
	return word
}

// packWordInt64 encodes a signed int64 as 32-byte two's complement mod 2^256.
func packWordInt64(v int64) [32]byte {
	var word [32]byte
	if v < 0 {
		for i := 0; i < 24; i++ {
			word[i] = 0xff
		}
	}
	binary.BigEndian.PutUint64(word[24:32], uint64(v))
	return word
}

// packBigInt encodes a *big.Int as a 32-byte big-endian word wrapped mod 2^256
// (two's complement mod 2^256 for negative values, low 256 bits for values >= 2^256),
// matching canonical ABI packing (e.g. uint256(-1) -> 32 bytes of 0xff).
func packBigInt(v *big.Int) [32]byte {
	var word [32]byte
	if v == nil {
		return word
	}
	if v.Sign() >= 0 && v.BitLen() <= 256 {
		v.FillBytes(word[:])
		return word
	}
	mod := new(big.Int).And(v, maxU256)
	mod.FillBytes(word[:])
	return word
}

func padRight32(src []byte) []byte {
	if len(src) == 0 {
		return nil
	}
	paddedLen := ((len(src) + 31) / 32) * 32
	out := make([]byte, paddedLen)
	copy(out, src)
	return out
}

// Pack encodes args according to this Arguments schema.
func (args Arguments) Pack(values ...any) ([]byte, error) {
	if len(values) != len(args) {
		return nil, fmt.Errorf("abi: argument count mismatch: got %d, want %d", len(values), len(args))
	}

	headSize, err := args.headSize()
	if err != nil {
		return nil, err
	}

	// headSize bounds the schema, not the values: one in-range T[N] can still
	// claim up to ~math.MaxInt head bytes, and pre-allocating that would panic
	// (makeslice: cap out of range) or attempt a huge allocation before packValue
	// rejects the value. Cap the hint; append grows head as packed bytes arrive.
	head := make([]byte, 0, min(headSize, maxPackHeadPrealloc))
	var tail []byte

	for i, arg := range args {
		v := reflect.ValueOf(values[i])
		// Quirk 1 (spec/03 §3.4): ArrayTy has requiresLengthPrefix() == false even for
		// dynamic element types (string[N], bytes[N]). Its packed bytes (N array-relative
		// offsets starting at 32*N followed inline by the N element payloads) are appended
		// directly to head, while headSize treats ArrayTy as occupying 32*N bytes when
		// computing offsets for subsequent length-prefixed arguments.
		p, err := packValue(arg.Type, v)
		if err != nil {
			return nil, fmt.Errorf("abi: packing arg %d (%s): %w", i, arg.Type.String(), err)
		}
		if arg.Type.requiresLengthPrefix() {
			off, err := sumLen(headSize, len(tail))
			if err != nil {
				return nil, fmt.Errorf("abi: packing arg %d (%s): offset: %w", i, arg.Type.String(), err)
			}
			if _, err := sumLen(len(head), 32); err != nil {
				return nil, fmt.Errorf("abi: packing arg %d (%s): head: %w", i, arg.Type.String(), err)
			}
			if _, err := sumLen(len(tail), len(p)); err != nil {
				return nil, fmt.Errorf("abi: packing arg %d (%s): tail: %w", i, arg.Type.String(), err)
			}
			word := packWordUint64(uint64(off))
			head = append(head, word[:]...)
			tail = append(tail, p...)
		} else {
			if _, err := sumLen(len(head), len(p)); err != nil {
				return nil, fmt.Errorf("abi: packing arg %d (%s): head: %w", i, arg.Type.String(), err)
			}
			head = append(head, p...)
		}
	}

	if _, err := sumLen(len(head), len(tail)); err != nil {
		return nil, fmt.Errorf("abi: joining head and tail: %w", err)
	}
	return append(head, tail...), nil
}

func packValue(t Type, v reflect.Value) ([]byte, error) {
	if !v.IsValid() {
		// Allow nil *big.Int, nil []byte, or nil slices.
		switch t.T {
		case IntTy, UintTy:
			if t.Size != 8 && t.Size != 16 && t.Size != 32 && t.Size != 64 {
				var zero [32]byte
				return zero[:], nil
			}
		case BytesTy:
			w := packWordUint64(0)
			return w[:], nil
		case SliceTy:
			w := packWordUint64(0)
			return w[:], nil
		}
		return nil, fmt.Errorf("nil value for type %s", t.String())
	}

	switch t.T {
	case BoolTy:
		if v.Kind() != reflect.Bool {
			return nil, fmt.Errorf("cannot pack %s as bool", v.Type())
		}
		var w [32]byte
		if v.Bool() {
			w[31] = 1
		}
		return w[:], nil

	case UintTy:
		return packUintValue(t, v)

	case IntTy:
		return packIntValue(t, v)

	case AddressTy:
		var addr types.Address
		switch val := v.Interface().(type) {
		case types.Address:
			addr = val
		case *types.Address:
			if val != nil {
				addr = *val
			}
		case [types.AddressSize]byte:
			addr = types.Address(val)
		default:
			return nil, fmt.Errorf("cannot pack %s as address", v.Type())
		}
		var w [32]byte
		copy(w[12:32], addr[:])
		return w[:], nil

	case TokenStandardTy:
		var zts types.ZenonTokenStandard
		switch val := v.Interface().(type) {
		case types.ZenonTokenStandard:
			zts = val
		case *types.ZenonTokenStandard:
			if val != nil {
				zts = *val
			}
		case [types.ZTSSize]byte:
			zts = types.ZenonTokenStandard(val)
		default:
			return nil, fmt.Errorf("cannot pack %s as tokenStandard", v.Type())
		}
		var w [32]byte
		copy(w[22:32], zts[:])
		return w[:], nil

	case HashTy:
		var h types.Hash
		switch val := v.Interface().(type) {
		case types.Hash:
			h = val
		case *types.Hash:
			if val != nil {
				h = *val
			}
		case [types.HashSize]byte:
			h = types.Hash(val)
		default:
			return nil, fmt.Errorf("cannot pack %s as hash", v.Type())
		}
		var w [32]byte
		copy(w[:], h[:])
		return w[:], nil

	case FixedBytesTy:
		var w [32]byte
		if v.Kind() == reflect.Array && v.Type().Elem().Kind() == reflect.Uint8 && v.Len() == t.Size {
			for i := 0; i < t.Size; i++ {
				w[i] = byte(v.Index(i).Uint())
			}
			return w[:], nil
		}
		if v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
			if v.Len() != t.Size {
				return nil, fmt.Errorf("bytes%d length mismatch: got %d", t.Size, v.Len())
			}
			copy(w[:t.Size], v.Bytes())
			return w[:], nil
		}
		return nil, fmt.Errorf("cannot pack %s as %s", v.Type(), t.String())

	case BytesTy:
		if v.Kind() != reflect.Slice || v.Type().Elem().Kind() != reflect.Uint8 {
			return nil, fmt.Errorf("cannot pack %s as bytes", v.Type())
		}
		raw := v.Bytes()
		lenWord := packWordUint64(uint64(len(raw)))
		out := make([]byte, 32, 32+((len(raw)+31)/32)*32)
		copy(out, lenWord[:])
		out = append(out, padRight32(raw)...)
		return out, nil

	case StringTy:
		if v.Kind() != reflect.String {
			return nil, fmt.Errorf("cannot pack %s as string", v.Type())
		}
		// Quirk 4: raw bytes without UTF-8 validation or replacement.
		raw := []byte(v.String())
		lenWord := packWordUint64(uint64(len(raw)))
		out := make([]byte, 32, 32+((len(raw)+31)/32)*32)
		copy(out, lenWord[:])
		out = append(out, padRight32(raw)...)
		return out, nil

	case SliceTy:
		if t.Elem == nil {
			return nil, fmt.Errorf("%w: %q has no element type", ErrInvalidType, t.String())
		}
		if v.Kind() != reflect.Slice {
			return nil, fmt.Errorf("cannot pack %s as %s", v.Type(), t.String())
		}
		n := v.Len()
		lenWord := packWordUint64(uint64(n))
		body, err := packSequenceElements(*t.Elem, v, n)
		if err != nil {
			return nil, err
		}
		outLen, err := sumLen(32, len(body))
		if err != nil {
			return nil, err
		}
		out := make([]byte, 0, outLen)
		out = append(out, lenWord[:]...)
		out = append(out, body...)
		return out, nil

	case ArrayTy:
		if t.Elem == nil {
			return nil, fmt.Errorf("%w: %q has no element type", ErrInvalidType, t.String())
		}
		if v.Kind() != reflect.Array && v.Kind() != reflect.Slice {
			return nil, fmt.Errorf("cannot pack %s as %s", v.Type(), t.String())
		}
		if v.Len() != t.Size {
			return nil, fmt.Errorf("array %s length mismatch: got %d, want %d", t.String(), v.Len(), t.Size)
		}
		// Quirk 1: ArrayTy has no length prefix; dynamic elements write N offsets starting at 32*N followed inline by elements.
		return packSequenceElements(*t.Elem, v, t.Size)

	default:
		return nil, fmt.Errorf("unsupported ABI kind %d", t.T)
	}
}

func packSequenceElements(elem Type, v reflect.Value, n int) ([]byte, error) {
	// Every element occupies at least one 32-byte slot (its value, or the
	// offset of a dynamic element), so no encoding exists unless n*32 fits.
	// n is the declared T[N] size or the value's own length: a slice of
	// zero-sized values (make([]struct{}, math.MaxInt)) is free to build.
	if n > math.MaxInt/32 {
		return nil, fmt.Errorf("%w: %d elements need more than %d bytes of slots", ErrHeadSizeOverflow, n, math.MaxInt)
	}
	slotBytes := n * 32

	if elem.isDynamicElem() {
		var offsets []byte
		var tails []byte
		for i := 0; i < n; i++ {
			off, err := sumLen(slotBytes, len(tails))
			if err != nil {
				return nil, fmt.Errorf("element %d: offset: %w", i, err)
			}
			word := packWordUint64(uint64(off))
			offsets = append(offsets, word[:]...)
			p, err := packValue(elem, v.Index(i))
			if err != nil {
				return nil, fmt.Errorf("element %d: %w", i, err)
			}
			if _, err := sumLen(len(tails), len(p)); err != nil {
				return nil, fmt.Errorf("element %d: %w", i, err)
			}
			tails = append(tails, p...)
		}
		if _, err := sumLen(len(offsets), len(tails)); err != nil {
			return nil, fmt.Errorf("joining offsets and elements: %w", err)
		}
		return append(offsets, tails...), nil
	}

	// slotBytes is what the elements should pack to, not what they have
	// proven to: a length-matched make([]struct{}, n) fails on element 0, so
	// reserving n*32 up front would attempt a multi-GiB allocation (or panic)
	// before that error. Cap the hint; append grows out as elements pack.
	out := make([]byte, 0, min(slotBytes, maxPackHeadPrealloc))
	for i := 0; i < n; i++ {
		p, err := packValue(elem, v.Index(i))
		if err != nil {
			return nil, fmt.Errorf("element %d: %w", i, err)
		}
		if _, err := sumLen(len(out), len(p)); err != nil {
			return nil, fmt.Errorf("element %d: %w", i, err)
		}
		out = append(out, p...)
	}
	return out, nil
}

func isNarrowIntWidth(bits int) bool {
	return bits == 8 || bits == 16 || bits == 32 || bits == 64
}

func checkNarrowUint64(t Type, u uint64) error {
	if t.Size < 64 && u >= (uint64(1)<<uint(t.Size)) {
		return fmt.Errorf("value %d overflows %s", u, t.String())
	}
	return nil
}

func checkNarrowInt64(t Type, sv int64) error {
	if t.Size < 64 {
		minV := -(int64(1) << uint(t.Size-1))
		maxV := (int64(1) << uint(t.Size-1)) - 1
		if sv < minV || sv > maxV {
			return fmt.Errorf("value %d overflows %s", sv, t.String())
		}
	}
	return nil
}

func packUint256Checked(t Type, u common.Uint256, signed bool) ([]byte, error) {
	if isNarrowIntWidth(t.Size) {
		if u[1] != 0 || u[2] != 0 || u[3] != 0 {
			return nil, fmt.Errorf("value %s overflows %s", u.String(), t.String())
		}
		if signed {
			maxPos := (uint64(1) << uint(t.Size-1)) - 1
			if u[0] > maxPos {
				return nil, fmt.Errorf("value %s overflows %s", u.String(), t.String())
			}
			w := packWordInt64(int64(u[0]))
			return w[:], nil
		}
		if err := checkNarrowUint64(t, u[0]); err != nil {
			return nil, err
		}
		w := packWordUint64(u[0])
		return w[:], nil
	}
	w := u.ToBytes32()
	return w[:], nil
}

func packBigIntChecked(t Type, bi *big.Int, signed bool) ([]byte, error) {
	if bi == nil {
		var zero [32]byte
		return zero[:], nil
	}
	if isNarrowIntWidth(t.Size) {
		if signed {
			minB := new(big.Int).Neg(new(big.Int).Lsh(big.NewInt(1), uint(t.Size-1)))
			maxB := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(t.Size-1)), big.NewInt(1))
			if bi.Cmp(minB) < 0 || bi.Cmp(maxB) > 0 {
				return nil, fmt.Errorf("value %s overflows %s", bi.String(), t.String())
			}
			w := packWordInt64(bi.Int64())
			return w[:], nil
		}
		if bi.Sign() < 0 || bi.BitLen() > t.Size {
			return nil, fmt.Errorf("value %s overflows %s", bi.String(), t.String())
		}
		w := packWordUint64(bi.Uint64())
		return w[:], nil
	}
	w := packBigInt(bi)
	return w[:], nil
}

func packUintValue(t Type, v reflect.Value) ([]byte, error) {
	switch val := v.Interface().(type) {
	case common.Uint256:
		return packUint256Checked(t, val, false)
	case *common.Uint256:
		if val == nil {
			var zero [32]byte
			return zero[:], nil
		}
		return packUint256Checked(t, *val, false)
	case *big.Int:
		return packBigIntChecked(t, val, false)
	case big.Int:
		return packBigIntChecked(t, &val, false)
	}

	switch v.Kind() {
	case reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uint:
		u := v.Uint()
		if isNarrowIntWidth(t.Size) {
			if err := checkNarrowUint64(t, u); err != nil {
				return nil, err
			}
		}
		w := packWordUint64(u)
		return w[:], nil
	default:
		return nil, fmt.Errorf("cannot pack %s as %s", v.Type(), t.String())
	}
}

func packIntValue(t Type, v reflect.Value) ([]byte, error) {
	switch val := v.Interface().(type) {
	case common.Uint256:
		return packUint256Checked(t, val, true)
	case *common.Uint256:
		if val == nil {
			var zero [32]byte
			return zero[:], nil
		}
		return packUint256Checked(t, *val, true)
	case *big.Int:
		return packBigIntChecked(t, val, true)
	case big.Int:
		return packBigIntChecked(t, &val, true)
	}

	switch v.Kind() {
	case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Int:
		sv := v.Int()
		if isNarrowIntWidth(t.Size) {
			if err := checkNarrowInt64(t, sv); err != nil {
				return nil, err
			}
		}
		w := packWordInt64(sv)
		return w[:], nil
	default:
		return nil, fmt.Errorf("cannot pack %s as %s", v.Type(), t.String())
	}
}
