package types

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/crypto"
)

// HashSize is the fixed byte length of a Zenon SHA3-256 hash.
const HashSize = 32

var (
	ErrInvalidHashLength = errors.New("types: invalid hash byte length")
	ErrInvalidHashHex    = errors.New("types: invalid 64-character hex hash")
)

// Hash is a 32-byte value-type digest encoded as 64 lowercase hex characters (no 0x prefix).
type Hash [HashSize]byte

// ZeroHash is the all-zero 32-byte hash.
var ZeroHash Hash

// NewHash computes the FIPS-202 SHA3-256 hash over the concatenation of parts.
func NewHash(parts ...[]byte) Hash {
	return Hash(crypto.SHA3256(parts...))
}

// BytesToHash converts a 32-byte slice into a Hash.
func BytesToHash(b []byte) (Hash, error) {
	if len(b) != HashSize {
		return ZeroHash, ErrInvalidHashLength
	}
	var h Hash
	copy(h[:], b)
	return h, nil
}

// ParseHash parses a 64-character hex string (without 0x prefix) into a Hash.
func ParseHash(s string) (Hash, error) {
	if len(s) != HashSize*2 {
		return ZeroHash, ErrInvalidHashHex
	}
	var h Hash
	if _, err := hex.Decode(h[:], []byte(s)); err != nil {
		return ZeroHash, ErrInvalidHashHex
	}
	return h, nil
}

// HexToHash is an alias for ParseHash.
func HexToHash(s string) (Hash, error) {
	return ParseHash(s)
}

// Bytes returns a fresh 32-byte slice copy of h.
func (h Hash) Bytes() []byte {
	out := make([]byte, HashSize)
	copy(out, h[:])
	return out
}

// IsZero reports whether h equals ZeroHash.
func (h Hash) IsZero() bool {
	return h == ZeroHash
}

// Cmp compares h and other lexicographically by raw 32-byte big-endian order.
func (h Hash) Cmp(other Hash) int {
	return bytes.Compare(h[:], other[:])
}

// String returns the 64-character lowercase hex encoding of h (without 0x prefix).
func (h Hash) String() string {
	var buf [HashSize * 2]byte
	hex.Encode(buf[:], h[:])
	return string(buf[:])
}

// MarshalText implements encoding.TextMarshaler.
func (h Hash) MarshalText() ([]byte, error) {
	out := make([]byte, HashSize*2)
	hex.Encode(out, h[:])
	return out, nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (h *Hash) UnmarshalText(text []byte) error {
	if len(text) != HashSize*2 {
		return ErrInvalidHashHex
	}
	var tmp Hash
	if _, err := hex.Decode(tmp[:], text); err != nil {
		return ErrInvalidHashHex
	}
	*h = tmp
	return nil
}

// MarshalJSON implements json.Marshaler as a 64-character lowercase hex JSON string.
func (h Hash) MarshalJSON() ([]byte, error) {
	var buf [HashSize*2 + 2]byte
	buf[0] = '"'
	hex.Encode(buf[1:HashSize*2+1], h[:])
	buf[HashSize*2+1] = '"'
	return buf[:], nil
}

// UnmarshalJSON implements json.Unmarshaler.
func (h *Hash) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	parsed, err := ParseHash(s)
	if err != nil {
		return err
	}
	*h = parsed
	return nil
}
