package rlp

import (
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// Kind identifies the RLP item category returned by Split.
type Kind uint8

const (
	KindByte   Kind = 0 // single byte in [0x00, 0x7f]
	KindString Kind = 1 // byte string (length 0 or >= 2, or 1 byte >= 0x80)
	KindList   Kind = 2 // RLP list
)

// MaxDefaultDepth is the default maximum nested list depth validated iteratively.
const MaxDefaultDepth = 10_000

// Canonical RLP decoding and validation sentinel errors.
var (
	ErrTruncated         = errors.New("rlp: truncated input")
	ErrNonCanonicalSize  = errors.New("rlp: non-canonical size encoding")
	ErrNonCanonicalInt   = errors.New("rlp: non-canonical integer encoding (leading zero)")
	ErrExpectedString    = errors.New("rlp: expected string, got list")
	ErrExpectedList      = errors.New("rlp: expected list, got string")
	ErrUintOverflow      = errors.New("rlp: integer overflow")
	ErrTrailingBytes     = errors.New("rlp: trailing garbage bytes")
	ErrMaxDepthExceeded  = errors.New("rlp: maximum nesting depth exceeded")
	ErrInvalidDepthLimit = errors.New("rlp: invalid nesting depth limit")
	ErrInvalidBound      = errors.New("rlp: invalid bit bound")
)

func uintSize(v uint64) int {
	n := 1
	for v >>= 8; v != 0; v >>= 8 {
		n++
	}
	return n
}

func appendHead(b []byte, base byte, size uint64) []byte {
	if size < 56 {
		return append(b, base+byte(size))
	}
	lenBytes := uintSize(size)
	b = append(b, base+55+byte(lenBytes))
	for shift := (lenBytes - 1) * 8; shift >= 0; shift -= 8 {
		b = append(b, byte(size>>uint(shift)))
	}
	return b
}

// HeaderSize returns the byte length of the RLP prefix header for a string
// (with length != 1 or byte >= 0x80) or list whose payload has length payloadLen.
func HeaderSize(payloadLen uint64) int {
	if payloadLen < 56 {
		return 1
	}
	return 1 + uintSize(payloadLen)
}

// ListSize returns the total RLP encoded size of a list whose concatenated
// encoded elements occupy payloadLen bytes.
func ListSize(payloadLen uint64) uint64 {
	return uint64(HeaderSize(payloadLen)) + payloadLen
}

// BytesSize returns the total RLP encoded size of byte string s.
func BytesSize(s []byte) int {
	if len(s) == 1 && s[0] < 0x80 {
		return 1
	}
	return HeaderSize(uint64(len(s))) + len(s)
}

// AppendBytes appends s as a canonical RLP byte string.
func AppendBytes(b []byte, s []byte) []byte {
	if len(s) == 1 && s[0] < 0x80 {
		return append(b, s[0])
	}
	b = appendHead(b, 0x80, uint64(len(s)))
	return append(b, s...)
}

// AppendUint64 appends v as a canonical minimal big-endian RLP integer
// (0 encodes as 0x80; 1..127 encode as a single byte; >= 128 use minimal BE bytes).
func AppendUint64(b []byte, v uint64) []byte {
	if v == 0 {
		return append(b, 0x80)
	}
	if v < 0x80 {
		return append(b, byte(v))
	}
	n := uintSize(v)
	b = append(b, 0x80+byte(n))
	for shift := (n - 1) * 8; shift >= 0; shift -= 8 {
		b = append(b, byte(v>>uint(shift)))
	}
	return b
}

// AppendUint256 appends v as a canonical minimal big-endian RLP integer
// (0 encodes as 0x80; zero heap allocations).
func AppendUint256(b []byte, v common.Uint256) []byte {
	if v.IsZero() {
		return append(b, 0x80)
	}
	raw := v.ToBytes32()
	i := 0
	for i < 32 && raw[i] == 0 {
		i++
	}
	minimal := raw[i:]
	if len(minimal) == 1 && minimal[0] < 0x80 {
		return append(b, minimal[0])
	}
	b = append(b, 0x80+byte(len(minimal)))
	return append(b, minimal...)
}

// AppendListHeader appends the canonical RLP list prefix for a payload of
// length payloadLen bytes.
func AppendListHeader(b []byte, payloadLen uint64) []byte {
	return appendHead(b, 0xc0, payloadLen)
}

// AppendList appends the canonical RLP list header followed by payload.
func AppendList(b []byte, payload []byte) []byte {
	b = AppendListHeader(b, uint64(len(payload)))
	return append(b, payload...)
}

// readKind parses the canonical RLP header at b[0..] without allocating.
func readKind(b []byte) (kind Kind, tagSize int, contentSize uint64, err error) {
	if len(b) == 0 {
		return 0, 0, 0, ErrTruncated
	}
	prefix := b[0]
	switch {
	case prefix < 0x80:
		return KindByte, 0, 1, nil
	case prefix < 0xb8:
		size := uint64(prefix - 0x80)
		if size > uint64(len(b)-1) {
			return 0, 0, 0, ErrTruncated
		}
		if size == 1 && b[1] < 0x80 {
			return 0, 0, 0, ErrNonCanonicalSize
		}
		return KindString, 1, size, nil
	case prefix < 0xc0:
		lenOfLen := int(prefix - 0xb7)
		if len(b)-1 < lenOfLen {
			return 0, 0, 0, ErrTruncated
		}
		size, err := readCanonicalLen(b[1 : 1+lenOfLen])
		if err != nil {
			return 0, 0, 0, err
		}
		tag := 1 + lenOfLen
		if size > uint64(len(b)-tag) {
			return 0, 0, 0, ErrTruncated
		}
		return KindString, tag, size, nil
	case prefix < 0xf8:
		size := uint64(prefix - 0xc0)
		if size > uint64(len(b)-1) {
			return 0, 0, 0, ErrTruncated
		}
		return KindList, 1, size, nil
	default:
		lenOfLen := int(prefix - 0xf7)
		if len(b)-1 < lenOfLen {
			return 0, 0, 0, ErrTruncated
		}
		size, err := readCanonicalLen(b[1 : 1+lenOfLen])
		if err != nil {
			return 0, 0, 0, err
		}
		tag := 1 + lenOfLen
		if size > uint64(len(b)-tag) {
			return 0, 0, 0, ErrTruncated
		}
		return KindList, tag, size, nil
	}
}

func readCanonicalLen(b []byte) (uint64, error) {
	if len(b) == 0 || b[0] == 0 {
		return 0, ErrNonCanonicalSize
	}
	var size uint64
	for _, c := range b {
		size = (size << 8) | uint64(c)
	}
	if size < 56 {
		return 0, ErrNonCanonicalSize
	}
	return size, nil
}

// Split parses the next canonical RLP item from b, returning its kind,
// payload slice, and remaining trailing bytes.
func Split(b []byte) (kind Kind, content, rest []byte, err error) {
	kind, tagSize, contentSize, err := readKind(b)
	if err != nil {
		return 0, nil, nil, err
	}
	end := tagSize + int(contentSize)
	return kind, b[tagSize:end], b[end:], nil
}

// SplitString parses the next canonical RLP byte string (or single byte) from b.
// Returns ErrExpectedString if the next item is a list.
func SplitString(b []byte) (content, rest []byte, err error) {
	kind, content, rest, err := Split(b)
	if err != nil {
		return nil, nil, err
	}
	if kind == KindList {
		return nil, nil, ErrExpectedString
	}
	return content, rest, nil
}

// SplitList parses the next canonical RLP list from b, returning its raw
// concatenated element bytes and remaining trailing bytes.
// Returns ErrExpectedList if the next item is not a list.
func SplitList(b []byte) (content, rest []byte, err error) {
	kind, content, rest, err := Split(b)
	if err != nil {
		return nil, nil, err
	}
	if kind != KindList {
		return nil, nil, ErrExpectedList
	}
	return content, rest, nil
}

// DecodeUint64 decodes a canonical RLP unsigned 64-bit integer from b.
// Rejects leading zero bytes (including 0x00 for zero; zero must be 0x80) and > 8 bytes.
func DecodeUint64(b []byte) (v uint64, rest []byte, err error) {
	content, rest, err := SplitString(b)
	if err != nil {
		return 0, nil, err
	}
	if len(content) == 0 {
		return 0, rest, nil
	}
	if len(content) > 8 {
		return 0, nil, ErrUintOverflow
	}
	if content[0] == 0 {
		return 0, nil, ErrNonCanonicalInt
	}
	for _, c := range content {
		v = (v << 8) | uint64(c)
	}
	return v, rest, nil
}

// DecodeUint256 decodes a canonical RLP unsigned 256-bit integer from b.
// Rejects leading zero bytes (including 0x00 for zero; zero must be 0x80) and > 32 bytes.
func DecodeUint256(b []byte) (v common.Uint256, rest []byte, err error) {
	content, rest, err := SplitString(b)
	if err != nil {
		return common.ZeroUint256(), nil, err
	}
	if len(content) == 0 {
		return common.ZeroUint256(), rest, nil
	}
	if len(content) > 32 {
		return common.ZeroUint256(), nil, ErrUintOverflow
	}
	if content[0] == 0 {
		return common.ZeroUint256(), nil, ErrNonCanonicalInt
	}
	u, err := common.FromBytes(content)
	if err != nil {
		return common.ZeroUint256(), nil, err
	}
	return u, rest, nil
}

// DecodeUint256Bounded decodes a canonical RLP Uint256 and additionally rejects
// values whose BitLen exceeds maxBits (e.g. maxBits = 255 rejects values >= 2^255,
// as required for Zenon AccountBlock.Amount in spec/03 §3.2).
func DecodeUint256Bounded(b []byte, maxBits int) (v common.Uint256, rest []byte, err error) {
	if maxBits < 0 || maxBits > 256 {
		return common.ZeroUint256(), nil, ErrInvalidBound
	}
	v, rest, err = DecodeUint256(b)
	if err != nil {
		return common.ZeroUint256(), nil, err
	}
	if v.BitLen() > maxBits {
		return common.ZeroUint256(), nil, ErrUintOverflow
	}
	return v, rest, nil
}

// Validate validates that b contains exactly one canonical RLP item with zero
// trailing bytes and nesting depth <= MaxDefaultDepth (10,000), using an
// explicit heap stack with zero recursion.
func Validate(b []byte) error {
	return ValidateWithLimit(b, MaxDefaultDepth)
}

// ValidateWithLimit validates that b contains exactly one canonical RLP item
// with zero trailing bytes and list nesting depth <= maxDepth iteratively.
func ValidateWithLimit(b []byte, maxDepth int) error {
	if maxDepth < 0 {
		return ErrInvalidDepthLimit
	}
	if len(b) == 0 {
		return ErrTruncated
	}
	kind, content, rest, err := Split(b)
	if err != nil {
		return err
	}
	if len(rest) != 0 {
		return ErrTrailingBytes
	}
	if kind != KindList {
		return nil
	}
	if maxDepth == 0 {
		return ErrMaxDepthExceeded
	}

	stack := [][]byte{content}
	for len(stack) > 0 {
		topIdx := len(stack) - 1
		cur := stack[topIdx]
		if len(cur) == 0 {
			stack = stack[:topIdx]
			continue
		}
		k, elem, next, err := Split(cur)
		if err != nil {
			return err
		}
		stack[topIdx] = next
		if k == KindList {
			if len(stack) >= maxDepth {
				return ErrMaxDepthExceeded
			}
			stack = append(stack, elem)
		}
	}
	return nil
}
