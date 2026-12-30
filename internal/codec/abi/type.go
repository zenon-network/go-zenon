package abi

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Kind identifies the canonical Zenon ABI type category.
type Kind byte

const (
	IntTy Kind = iota
	UintTy
	BoolTy
	StringTy
	SliceTy
	ArrayTy
	AddressTy
	TokenStandardTy
	FixedBytesTy
	BytesTy
	HashTy
)

var (
	ErrInvalidType            = errors.New("abi: invalid type specification")
	ErrUnsupportedDimension   = errors.New("abi: multi-dimensional arrays/slices are not supported")
	ErrInvalidBool            = errors.New("abi: improperly encoded boolean value")
	ErrAliasedDynamicElements = errors.New("abi: aliased dynamic elements exceed the input byte budget")
	ErrEmptyVariableInputs    = errors.New("abi: variable inputs should not be empty")
	ErrInvalidMethodData      = errors.New("abi: invalid method data")
	ErrInvalidVariableData    = errors.New("abi: invalid variable data")
	ErrMethodNotFound         = errors.New("abi: method not found")
	ErrVariableNotFound       = errors.New("abi: variable not found")

	// ErrHeadSizeOverflow reports an encoding whose byte size does not fit in
	// int: a fixed array's own head (N*32), a tuple head (the sum of every
	// argument's head footprint), a head offset into the tail, or a packed
	// buffer. It wraps ErrInvalidType because such an encoding is unaddressable.
	ErrHeadSizeOverflow = fmt.Errorf("%w: tuple head size overflows int", ErrInvalidType)
)

var (
	reflectBool          = reflect.TypeOf(false)
	reflectUint8         = reflect.TypeOf(uint8(0))
	reflectUint16        = reflect.TypeOf(uint16(0))
	reflectUint32        = reflect.TypeOf(uint32(0))
	reflectUint64        = reflect.TypeOf(uint64(0))
	reflectInt8          = reflect.TypeOf(int8(0))
	reflectInt16         = reflect.TypeOf(int16(0))
	reflectInt32         = reflect.TypeOf(int32(0))
	reflectInt64         = reflect.TypeOf(int64(0))
	reflectBigIntPtr     = reflect.TypeOf((*big.Int)(nil))
	reflectUint256       = reflect.TypeOf(common.Uint256{})
	reflectAddress       = reflect.TypeOf(types.Address{})
	reflectTokenStandard = reflect.TypeOf(types.ZenonTokenStandard{})
	reflectHash          = reflect.TypeOf(types.Hash{})
	reflectBytes         = reflect.TypeOf([]byte(nil))
	reflectString        = reflect.TypeOf("")
	reflectByte          = reflect.TypeOf(byte(0))
)

// Type represents a parsed Zenon ABI parameter type.
type Type struct {
	Elem *Type
	Size int
	T    Kind

	stringKind string
	goType     reflect.Type
}

// NewType parses a Zenon ABI type string (e.g. "uint256", "address[]", "bytes32", "string[2]").
func NewType(t string) (Type, error) {
	if t == "" {
		return Type{}, fmt.Errorf("%w: empty type", ErrInvalidType)
	}

	openCount := strings.Count(t, "[")
	closeCount := strings.Count(t, "]")
	if openCount != closeCount {
		return Type{}, fmt.Errorf("%w: mismatched brackets in %q", ErrInvalidType, t)
	}
	if openCount > 1 {
		return Type{}, fmt.Errorf("%w: %q", ErrUnsupportedDimension, t)
	}

	if openCount == 1 {
		openIdx := strings.IndexByte(t, '[')
		if openIdx == 0 || !strings.HasSuffix(t, "]") {
			return Type{}, fmt.Errorf("%w: malformed array/slice syntax in %q", ErrInvalidType, t)
		}
		elemStr := t[:openIdx]
		sizeStr := t[openIdx+1 : len(t)-1]

		elem, err := NewType(elemStr)
		if err != nil {
			return Type{}, err
		}

		if sizeStr == "" {
			return Type{
				Elem:       &elem,
				T:          SliceTy,
				stringKind: elem.stringKind + "[]",
				goType:     reflect.SliceOf(elem.goType),
			}, nil
		}

		if len(sizeStr) > 1 && sizeStr[0] == '0' {
			return Type{}, fmt.Errorf("%w: leading zero array length in %q", ErrInvalidType, t)
		}
		for i := 0; i < len(sizeStr); i++ {
			if sizeStr[i] < '0' || sizeStr[i] > '9' {
				return Type{}, fmt.Errorf("%w: invalid array length in %q", ErrInvalidType, t)
			}
		}
		sz, err := strconv.Atoi(sizeStr)
		if err != nil {
			// sizeStr is a non-empty run of digits, so Atoi only fails with
			// strconv.ErrRange: the size cannot even be represented as an int.
			return Type{}, fmt.Errorf("%w: array size overflow in %q", ErrHeadSizeOverflow, t)
		}
		if sz <= 0 {
			return Type{}, fmt.Errorf("%w: invalid array size in %q", ErrInvalidType, t)
		}
		elemWordBytes, err := elem.headBytes()
		if err != nil {
			return Type{}, err
		}
		if elemWordBytes <= 0 {
			elemWordBytes = 32
		}
		if sz > math.MaxInt/elemWordBytes || sz > math.MaxInt/32 {
			// Same sentinel headBytes and Arguments.headSize use, so callers can
			// match one error for "this head cannot be addressed".
			return Type{}, fmt.Errorf("%w: array size overflow in %q", ErrHeadSizeOverflow, t)
		}

		return Type{
			Elem:       &elem,
			Size:       sz,
			T:          ArrayTy,
			stringKind: fmt.Sprintf("%s[%d]", elem.stringKind, sz),
			goType:     reflect.ArrayOf(sz, elem.goType),
		}, nil
	}

	switch t {
	case "bool":
		return Type{T: BoolTy, stringKind: "bool", goType: reflectBool}, nil
	case "address":
		return Type{T: AddressTy, Size: types.AddressSize, stringKind: "address", goType: reflectAddress}, nil
	case "tokenStandard":
		return Type{T: TokenStandardTy, Size: types.ZTSSize, stringKind: "tokenStandard", goType: reflectTokenStandard}, nil
	case "hash":
		return Type{T: HashTy, Size: types.HashSize, stringKind: "hash", goType: reflectHash}, nil
	case "string":
		return Type{T: StringTy, stringKind: "string", goType: reflectString}, nil
	case "bytes":
		return Type{T: BytesTy, stringKind: "bytes", goType: reflectBytes}, nil
	}

	if strings.HasPrefix(t, "uint") {
		bits, err := parseBitSize(t[4:])
		if err != nil {
			return Type{}, fmt.Errorf("%w: %q", ErrInvalidType, t)
		}
		return Type{
			T:          UintTy,
			Size:       bits,
			stringKind: t,
			goType:     reflectUintType(bits),
		}, nil
	}

	if strings.HasPrefix(t, "int") {
		bits, err := parseBitSize(t[3:])
		if err != nil {
			return Type{}, fmt.Errorf("%w: %q", ErrInvalidType, t)
		}
		return Type{
			T:          IntTy,
			Size:       bits,
			stringKind: t,
			goType:     reflectIntType(bits),
		}, nil
	}

	if strings.HasPrefix(t, "bytes") {
		n, err := parseFixedBytesSize(t[5:])
		if err != nil {
			return Type{}, fmt.Errorf("%w: %q", ErrInvalidType, t)
		}
		return Type{
			T:          FixedBytesTy,
			Size:       n,
			stringKind: t,
			goType:     reflect.ArrayOf(n, reflectByte),
		}, nil
	}

	return Type{}, fmt.Errorf("%w: unknown type %q", ErrInvalidType, t)
}

func parseBitSize(s string) (int, error) {
	if s == "" {
		return 0, ErrInvalidType
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, ErrInvalidType
		}
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, ErrInvalidType
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, ErrInvalidType
	}
	return n, nil
}

func parseFixedBytesSize(s string) (int, error) {
	if s == "" {
		return 0, ErrInvalidType
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, ErrInvalidType
		}
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, ErrInvalidType
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 || n > 32 {
		return 0, ErrInvalidType
	}
	return n, nil
}

func reflectUintType(bits int) reflect.Type {
	switch bits {
	case 8:
		return reflectUint8
	case 16:
		return reflectUint16
	case 32:
		return reflectUint32
	case 64:
		return reflectUint64
	default:
		return reflectBigIntPtr
	}
}

func reflectIntType(bits int) reflect.Type {
	switch bits {
	case 8:
		return reflectInt8
	case 16:
		return reflectInt16
	case 32:
		return reflectInt32
	case 64:
		return reflectInt64
	default:
		return reflectBigIntPtr
	}
}

// String returns the canonical ABI type name used in method signatures and selectors.
func (t Type) String() string {
	return t.stringKind
}

// GoType returns the canonical Go reflect.Type for this ABI type.
func (t Type) GoType() reflect.Type {
	return t.goType
}

// requiresLengthPrefix reports whether the type uses a head offset + length prefix.
// Quirk 1 (spec/03 §3.4): ArrayTy returns false even when its element type is dynamic!
func (t Type) requiresLengthPrefix() bool {
	return t.T == StringTy || t.T == BytesTy || t.T == SliceTy
}

// isDynamicElem reports whether an element inside a slice or array is dynamically encoded.
func (t Type) isDynamicElem() bool {
	return t.T == StringTy || t.T == BytesTy || t.T == SliceTy
}

// headBytes returns the byte footprint of t in a tuple head.
// For ArrayTy (both static and dynamic elements under Quirk 1), the head contains
// t.Size 32-byte slots (values for static elements, root-relative offsets for dynamic elements).
//
// NewType already bounds T[N] to N <= math.MaxInt/32, but Type's fields are
// exported, so the bound is re-checked here for programmatically built types
// instead of letting t.Size*32 wrap. Callers summing several heads must use
// Arguments.headSize, which checks the aggregate.
func (t Type) headBytes() (int, error) {
	if t.T != ArrayTy {
		return 32, nil
	}
	if t.Size <= 0 {
		// NewType rejects T[0] too; a zero-slot array would occupy no head.
		return 0, fmt.Errorf("%w: invalid array size %d in %q", ErrInvalidType, t.Size, t.String())
	}
	if t.Size > math.MaxInt/32 {
		return 0, fmt.Errorf("%w: array %q has %d head slots", ErrHeadSizeOverflow, t.String(), t.Size)
	}
	return t.Size * 32, nil
}

// checkSequence verifies the invariants NewType establishes for T[] and T[N]
// before forEachUnpack allocates from them. Elem and Size are exported, so a
// Type can be built by hand or edited after NewType: shrinking Size on a
// NewType("uint8[1099511627776]") result keeps the 1 TiB goType, so the input
// length check against t.Size would no longer bound reflect.New(t.goType).
func (t Type) checkSequence() error {
	if t.Elem == nil {
		return fmt.Errorf("%w: %q has no element type", ErrInvalidType, t.String())
	}
	var want reflect.Kind
	switch t.T {
	case ArrayTy:
		if t.Size <= 0 {
			return fmt.Errorf("%w: invalid array size %d in %q", ErrInvalidType, t.Size, t.String())
		}
		want = reflect.Array
	case SliceTy:
		want = reflect.Slice
	default:
		return fmt.Errorf("%w: %q is not a slice or array type", ErrInvalidType, t.String())
	}
	if t.goType == nil || t.goType.Kind() != want {
		return fmt.Errorf("%w: %q has Go type %v, want a Go %v", ErrInvalidType, t.String(), t.goType, want)
	}
	if want == reflect.Array && t.goType.Len() != t.Size {
		return fmt.Errorf("%w: %q has Size %d but Go type %v", ErrInvalidType, t.String(), t.Size, t.goType)
	}
	if t.goType.Elem() != t.Elem.goType {
		return fmt.Errorf("%w: %q has Go element type %v, want %v", ErrInvalidType, t.String(), t.goType.Elem(), t.Elem.goType)
	}
	return nil
}
