package types

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/crypto"
)

const (
	// AddressSize is the fixed byte length of a Zenon address.
	AddressSize = 20
	// AddressHRP is the Bech32 human-readable part for Zenon addresses.
	AddressHRP = "z"
	// UserAddrByte is the class byte (addr[0]) for user Ed25519 addresses.
	UserAddrByte byte = 0x00
	// ContractAddrByte is the class byte (addr[0]) for embedded contract addresses.
	ContractAddrByte byte = 0x01
)

var (
	ErrInvalidAddressLength = errors.New("types: invalid address byte length")
	ErrInvalidAddressHRP    = errors.New("types: invalid address Bech32 HRP")
)

// Address is a 20-byte Zenon address encoded in BIP-173 Bech32 with HRP "z" (40 chars).
type Address [AddressSize]byte

// ZeroAddress is the all-zero 20-byte address (z1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqsggv2f).
var ZeroAddress Address

// All 12 Embedded Contract addresses and governance addresses (spec/03 §2.3).
var (
	// PlasmaContract = z1qxemdeddedxplasmaxxxxxxxxxxxxxxxxsctrp
	PlasmaContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4c, 0x1f, 0xf6, 0x1b,
		0xe9, 0x8c, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}
	// PillarContract = z1qxemdeddedxpyllarxxxxxxxxxxxxxxxsy3fmg
	PillarContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4c, 0x12, 0x7f, 0xfd,
		0x19, 0x8c, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}
	// TokenContract = z1qxemdeddedxt0kenxxxxxxxxxxxxxxxxh9amk0
	TokenContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4c, 0xb7, 0xdb, 0x33,
		0x31, 0x8c, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}
	// SentinelContract = z1qxemdeddedxsentynelxxxxxxxxxxxxxwy0r2r
	SentinelContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4d, 0x0c, 0xcd, 0x64,
		0x9e, 0x7e, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}
	// SwapContract = z1qxemdeddedxswapxxxxxxxxxxxxxxxxxxl4yww
	SwapContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4d, 0x07, 0x74, 0x26,
		0x31, 0x8c, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}
	// StakeContract = z1qxemdeddedxstakexxxxxxxxxxxxxxxxjv8v62
	StakeContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4d, 0x05, 0xf6, 0xd9,
		0x31, 0x8c, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}
	// SporkContract = z1qxemdeddedxsp0rkxxxxxxxxxxxxxxxx956u48
	SporkContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4d, 0x00, 0xbc, 0x76,
		0x31, 0x8c, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}
	// LiquidityContract = z1qxemdeddedxlyquydytyxxxxxxxxxxxxflaaae
	LiquidityContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4d, 0xf2, 0x03, 0x84,
		0x69, 0x16, 0x43, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}
	// AcceleratorContract = z1qxemdeddedxaccelerat0rxxxxxxxxxxp4tk22
	AcceleratorContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4d, 0xdc, 0x63, 0x3f,
		0xc8, 0xfa, 0xb7, 0x8c, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}
	// HtlcContract = z1qxemdeddedxhtlcxxxxxxxxxxxxxxxxxygecvw
	HtlcContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4d, 0x75, 0xff, 0x06,
		0x31, 0x8c, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}
	// PtlcContract = z1qxemdeddedxptlcxxxxxxxxxxxxxxxxx6lqady
	PtlcContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4c, 0x15, 0xff, 0x06,
		0x31, 0x8c, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}
	// BridgeContract = z1qxemdeddedxdrydgexxxxxxxxxxxxxxxmqgr0d
	BridgeContract = Address{
		0x01, 0xb3, 0xb6, 0xe5, 0xad, 0xcb, 0x4c, 0xd1, 0x91, 0xa8,
		0xc9, 0x8c, 0x63, 0x18, 0xc6, 0x31, 0x8c, 0x63, 0x18, 0xc6,
	}

	// InitialBridgeAdministrator = z1qr9vtwsfr2n0nsxl2nfh6l5esqjh2wfj85cfq9
	InitialBridgeAdministrator = Address{
		0x00, 0xca, 0xc5, 0xba, 0x09, 0x1a, 0xa6, 0xf9, 0xc0, 0xdf,
		0x54, 0xd3, 0x7d, 0x7e, 0x99, 0x80, 0x25, 0x75, 0x39, 0x32,
	}
	// CommunitySporkAddress = z1qqvwzz2xq7q5gwk6uhcddgrpxlfcyzc8rsu82s
	CommunitySporkAddress = Address{
		0x00, 0x18, 0xe1, 0x09, 0x46, 0x07, 0x81, 0x44, 0x3a, 0xda,
		0xe5, 0xf0, 0xd6, 0xa0, 0x61, 0x37, 0xd3, 0x82, 0x0b, 0x07,
	}
	// DefaultSporkAddress = z1qpxswrfnlll355wrx868xh58j7e2gu2n2u5czv (Alphanet genesis spork authority)
	DefaultSporkAddress = Address{
		0x00, 0x4d, 0x07, 0x0d, 0x33, 0xff, 0xff, 0x1a, 0x51, 0xc3,
		0x31, 0xf4, 0x73, 0x5e, 0x87, 0x97, 0xb2, 0xa4, 0x71, 0x53,
	}

	// embeddedContracts lists all 12 embedded contract addresses in canonical spec/03 §2.3 order.
	embeddedContracts = [...]Address{
		PlasmaContract,
		PillarContract,
		TokenContract,
		SentinelContract,
		SwapContract,
		StakeContract,
		SporkContract,
		LiquidityContract,
		AcceleratorContract,
		HtlcContract,
		PtlcContract,
		BridgeContract,
	}

	// embeddedWUpdate lists the 5 embedded contracts supporting Update() in canonical Pillar
	// updater scheduling order (spec/08 §2.3).
	embeddedWUpdate = [...]Address{
		PillarContract,
		StakeContract,
		SentinelContract,
		LiquidityContract,
		AcceleratorContract,
	}
)

// EmbeddedContractsList returns a fresh defensive copy of all 12 canonical embedded contract addresses.
func EmbeddedContractsList() []Address {
	out := make([]Address, len(embeddedContracts))
	copy(out, embeddedContracts[:])
	return out
}

// EmbeddedWUpdateList returns a fresh defensive copy of the 5 embedded contracts supporting Update().
func EmbeddedWUpdateList() []Address {
	out := make([]Address, len(embeddedWUpdate))
	copy(out, embeddedWUpdate[:])
	return out
}

// BytesToAddress converts a 20-byte slice into an Address.
func BytesToAddress(b []byte) (Address, error) {
	if len(b) != AddressSize {
		return ZeroAddress, ErrInvalidAddressLength
	}
	var a Address
	copy(a[:], b)
	return a, nil
}

// PubKeyToAddress derives a Zenon user Address from an Ed25519 public key:
// [0x00] || SHA3-256(ed25519Pub)[0..19] (stack-only, 0 allocs/op).
func PubKeyToAddress(ed25519Pub []byte) Address {
	sum := crypto.SHA3256(ed25519Pub)
	var a Address
	a[0] = UserAddrByte
	copy(a[1:], sum[:AddressSize-1])
	return a
}

// ParseAddress decodes a Bech32 or Bech32m Zenon address ("z1...") using pad=true
// 5-to-8 bit conversion followed by exact 20-byte length verification (spec/03 §1.5.1).
func ParseAddress(s string) (Address, error) {
	hrp, payload, err := crypto.DecodeBech32Bytes(s)
	if err != nil {
		return ZeroAddress, err
	}
	if hrp != AddressHRP {
		return ZeroAddress, ErrInvalidAddressHRP
	}
	return BytesToAddress(payload)
}

// IsEmbeddedAddress reports whether a has the embedded contract class byte (0x01).
func IsEmbeddedAddress(a Address) bool {
	return a[0] == ContractAddrByte
}

// IsEmbeddedAddress reports whether a has the embedded contract class byte (0x01).
func (a Address) IsEmbeddedAddress() bool {
	return a[0] == ContractAddrByte
}

// IsUserAddress reports whether a has the user account class byte (0x00).
func (a Address) IsUserAddress() bool {
	return a[0] == UserAddrByte
}

// IsZero reports whether a equals ZeroAddress.
func (a Address) IsZero() bool {
	return a == ZeroAddress
}

// Bytes returns a fresh 20-byte slice copy of a.
func (a Address) Bytes() []byte {
	out := make([]byte, AddressSize)
	copy(out, a[:])
	return out
}

// Cmp compares a and other lexicographically by raw 20-byte order.
func (a Address) Cmp(other Address) int {
	return bytes.Compare(a[:], other[:])
}

// String encodes a as a 40-character lowercase BIP-173 Bech32 string with HRP "z".
func (a Address) String() string {
	s, err := crypto.EncodeBech32Bytes(AddressHRP, a[:])
	if err != nil {
		return ""
	}
	return s
}

// MarshalText implements encoding.TextMarshaler.
func (a Address) MarshalText() ([]byte, error) {
	s, err := crypto.EncodeBech32Bytes(AddressHRP, a[:])
	if err != nil {
		return nil, err
	}
	return []byte(s), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (a *Address) UnmarshalText(text []byte) error {
	parsed, err := ParseAddress(string(text))
	if err != nil {
		return err
	}
	*a = parsed
	return nil
}

// MarshalJSON implements json.Marshaler as a BIP-173 Bech32 JSON string.
func (a Address) MarshalJSON() ([]byte, error) {
	s, err := crypto.EncodeBech32Bytes(AddressHRP, a[:])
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
func (a *Address) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	parsed, err := ParseAddress(s)
	if err != nil {
		return err
	}
	*a = parsed
	return nil
}
