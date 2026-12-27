package types

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/crypto"
)

const (
	// ZTSSize is the fixed byte length of a Zenon Token Standard identifier.
	ZTSSize = 10
	// ZTSHRP is the Bech32 human-readable part for Zenon Token Standards.
	ZTSHRP = "zts"
)

var (
	ErrInvalidZTSLength = errors.New("types: invalid token standard byte length")
	ErrInvalidZTSHRP    = errors.New("types: invalid token standard Bech32 HRP")
)

// ZenonTokenStandard is a 10-byte token identifier encoded in BIP-173 Bech32 with HRP "zts" (26 chars).
type ZenonTokenStandard [ZTSSize]byte

var (
	// ZeroTokenStandard = zts1qqqqqqqqqqqqqqqqtq587y
	ZeroTokenStandard ZenonTokenStandard
	// ZnnTokenStandard = zts1znnxxxxxxxxxxxxx9z4ulx
	ZnnTokenStandard = ZenonTokenStandard{0x14, 0xe6, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6}
	// QsrTokenStandard = zts1qsrxxxxxxxxxxxxxmrhjll
	QsrTokenStandard = ZenonTokenStandard{0x04, 0x06, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6}
)

// BytesToZTS converts a 10-byte slice into a ZenonTokenStandard.
func BytesToZTS(b []byte) (ZenonTokenStandard, error) {
	if len(b) != ZTSSize {
		return ZeroTokenStandard, ErrInvalidZTSLength
	}
	var z ZenonTokenStandard
	copy(z[:], b)
	return z, nil
}

// NewZenonTokenStandard derives a ZTS identifier from SHA3-256(parts...)[0:10].
func NewZenonTokenStandard(parts ...[]byte) ZenonTokenStandard {
	sum := crypto.SHA3256(parts...)
	var z ZenonTokenStandard
	copy(z[:], sum[:ZTSSize])
	return z
}

// ParseZTS decodes a Bech32 or Bech32m Zenon Token Standard ("zts1...") using pad=true
// 5-to-8 bit conversion followed by exact 10-byte length verification (spec/03 §1.5.1).
func ParseZTS(s string) (ZenonTokenStandard, error) {
	hrp, payload, err := crypto.DecodeBech32Bytes(s)
	if err != nil {
		return ZeroTokenStandard, err
	}
	if hrp != ZTSHRP {
		return ZeroTokenStandard, ErrInvalidZTSHRP
	}
	return BytesToZTS(payload)
}

// Bytes returns a fresh 10-byte slice copy of z.
func (z ZenonTokenStandard) Bytes() []byte {
	out := make([]byte, ZTSSize)
	copy(out, z[:])
	return out
}

// IsZero reports whether z equals ZeroTokenStandard.
func (z ZenonTokenStandard) IsZero() bool {
	return z == ZeroTokenStandard
}

// Cmp compares z and other lexicographically by raw 10-byte order.
func (z ZenonTokenStandard) Cmp(other ZenonTokenStandard) int {
	return bytes.Compare(z[:], other[:])
}

// String encodes z as a 26-character lowercase BIP-173 Bech32 string with HRP "zts".
func (z ZenonTokenStandard) String() string {
	s, err := crypto.EncodeBech32Bytes(ZTSHRP, z[:])
	if err != nil {
		return ""
	}
	return s
}

// MarshalText implements encoding.TextMarshaler.
func (z ZenonTokenStandard) MarshalText() ([]byte, error) {
	s, err := crypto.EncodeBech32Bytes(ZTSHRP, z[:])
	if err != nil {
		return nil, err
	}
	return []byte(s), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (z *ZenonTokenStandard) UnmarshalText(text []byte) error {
	parsed, err := ParseZTS(string(text))
	if err != nil {
		return err
	}
	*z = parsed
	return nil
}

// MarshalJSON implements json.Marshaler as a BIP-173 Bech32 JSON string.
func (z ZenonTokenStandard) MarshalJSON() ([]byte, error) {
	s, err := crypto.EncodeBech32Bytes(ZTSHRP, z[:])
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(s)+2)
	out[0] = '"'
	copy(out[1:], s)
	out[len(out)-1] = '"'
	return out, nil
}

// UnmarshalJSON implements json.Unmarshaler.
func (z *ZenonTokenStandard) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	parsed, err := ParseZTS(s)
	if err != nil {
		return err
	}
	*z = parsed
	return nil
}
