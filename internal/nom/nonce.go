package nom

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
)

// NonceSize is the fixed byte length of an AccountBlock PoW nonce.
const NonceSize = 8

// Nonce sentinel errors.
var (
	ErrInvalidNonceLength = errors.New("nom: invalid nonce byte length (want 8)")
	ErrInvalidNonceHex    = errors.New("nom: invalid 16-character hex nonce")
	ErrInvalidNonceRLP    = errors.New("nom: invalid nonce RLP encoding")
)

// Nonce holds the 8-byte PoW nonce for an AccountBlock.
// In RLP it encodes as a 1-element list wrapping an 8-byte string:
// [[Data(8B)]] == 0xc9 0x88 || Data[0..8] (10 bytes total, spec/03 §3.2).
type Nonce struct {
	Data [NonceSize]byte
}

// Copy returns a value copy of n.
func (n Nonce) Copy() Nonce {
	return n
}

// Bytes returns a fresh 8-byte slice copy of n.Data.
func (n Nonce) Bytes() []byte {
	out := make([]byte, NonceSize)
	copy(out, n.Data[:])
	return out
}

// Serialize returns the exact 8-byte raw nonce representation.
func (n Nonce) Serialize() []byte {
	return n.Bytes()
}

// DeserializeNonce decodes an exact 8-byte slice into a Nonce.
func DeserializeNonce(b []byte) (Nonce, error) {
	if len(b) != NonceSize {
		return Nonce{}, ErrInvalidNonceLength
	}
	var n Nonce
	copy(n.Data[:], b)
	return n, nil
}

// String formats n as a 16-character lowercase hex string without 0x prefix.
func (n Nonce) String() string {
	var buf [NonceSize * 2]byte
	hex.Encode(buf[:], n.Data[:])
	return string(buf[:])
}

// ParseNonce parses a 16-character hex string (without 0x prefix) into a Nonce.
func ParseNonce(s string) (Nonce, error) {
	if len(s) != NonceSize*2 {
		return Nonce{}, ErrInvalidNonceHex
	}
	var n Nonce
	if _, err := hex.Decode(n.Data[:], []byte(s)); err != nil {
		return Nonce{}, ErrInvalidNonceHex
	}
	return n, nil
}

// MarshalText implements encoding.TextMarshaler (16 lowercase hex chars, no 0x).
func (n Nonce) MarshalText() ([]byte, error) {
	out := make([]byte, NonceSize*2)
	hex.Encode(out, n.Data[:])
	return out, nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (n *Nonce) UnmarshalText(text []byte) error {
	if len(text) != NonceSize*2 {
		return ErrInvalidNonceHex
	}
	var tmp Nonce
	if _, err := hex.Decode(tmp.Data[:], text); err != nil {
		return ErrInvalidNonceHex
	}
	*n = tmp
	return nil
}

// MarshalJSON implements json.Marshaler as a 16-character lowercase hex JSON string.
func (n Nonce) MarshalJSON() ([]byte, error) {
	var buf [NonceSize*2 + 2]byte
	buf[0] = '"'
	hex.Encode(buf[1:NonceSize*2+1], n.Data[:])
	buf[NonceSize*2+1] = '"'
	return buf[:], nil
}

// UnmarshalJSON implements json.Unmarshaler.
func (n *Nonce) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	parsed, err := ParseNonce(s)
	if err != nil {
		return err
	}
	*n = parsed
	return nil
}

// AppendRLP appends the canonical Zenon RLP encoding of Nonce:
// a 1-element list containing the 8-byte string (0xc9 0x88 || Data[0..8], 10 bytes).
func (n Nonce) AppendRLP(b []byte) []byte {
	b = append(b, 0xc9, 0x88)
	return append(b, n.Data[:]...)
}

// EncodeRLP returns the canonical 10-byte RLP encoding of n.
func (n Nonce) EncodeRLP() []byte {
	return n.AppendRLP(make([]byte, 0, 10))
}

// DecodeNonceRLP decodes a Zenon RLP Nonce ([[8B]]) from b, returning the
// decoded Nonce and any remaining bytes.
func DecodeNonceRLP(b []byte) (Nonce, []byte, error) {
	inner, rest, err := rlp.SplitList(b)
	if err != nil {
		return Nonce{}, nil, err
	}
	raw, innerRest, err := rlp.SplitString(inner)
	if err != nil {
		return Nonce{}, nil, err
	}
	if len(innerRest) != 0 {
		return Nonce{}, nil, ErrInvalidNonceRLP
	}
	n, err := DeserializeNonce(raw)
	if err != nil {
		return Nonce{}, nil, err
	}
	return n, rest, nil
}
