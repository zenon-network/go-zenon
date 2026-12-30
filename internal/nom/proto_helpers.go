package nom

import (
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/codec/proto"
	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Primitive Protobuf and RLP codec errors.
var (
	ErrInvalidAddressProto       = errors.New("nom: invalid AddressProto")
	ErrInvalidHashProto          = errors.New("nom: invalid HashProto")
	ErrInvalidHashHeightProto    = errors.New("nom: invalid HashHeightProto")
	ErrInvalidAccountHeaderProto = errors.New("nom: invalid AccountHeaderProto")
	ErrInvalidHashHeightRLP      = errors.New("nom: invalid HashHeight RLP")
	ErrInvalidAccountHeaderRLP   = errors.New("nom: invalid AccountHeader RLP")
	ErrInvalidWireType           = errors.New("nom: unexpected protobuf wire type")
)

// AppendAddressProto encodes types.Address as AddressProto (bytes address = 1; always 20 bytes).
func AppendAddressProto(b []byte, a types.Address) []byte {
	return proto.AppendTagBytes(b, 1, a[:])
}

// DecodeAddressProto decodes an AddressProto payload requiring an exact 20-byte tag 1 field.
func DecodeAddressProto(b []byte) (types.Address, error) {
	var addr types.Address
	var hasAddr bool
	pos := 0
	for pos < len(b) {
		num, typ, tn, err := proto.ConsumeTag(b[pos:])
		if err != nil {
			return types.ZeroAddress, err
		}
		pos += tn
		if num == 1 {
			if typ != proto.WireBytes {
				return types.ZeroAddress, ErrInvalidAddressProto
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return types.ZeroAddress, err
			}
			pos += vn
			parsed, err := types.BytesToAddress(raw)
			if err != nil {
				return types.ZeroAddress, ErrInvalidAddressProto
			}
			addr = parsed
			hasAddr = true
			continue
		}
		sn, err := proto.SkipField(b[pos:], num, typ)
		if err != nil {
			return types.ZeroAddress, err
		}
		pos += sn
	}
	if !hasAddr {
		return types.ZeroAddress, ErrInvalidAddressProto
	}
	return addr, nil
}

// AppendHashProto encodes types.Hash as HashProto (bytes hash = 1; always 32 bytes).
func AppendHashProto(b []byte, h types.Hash) []byte {
	return proto.AppendTagBytes(b, 1, h[:])
}

// DecodeHashProto decodes a HashProto payload requiring an exact 32-byte tag 1 field.
func DecodeHashProto(b []byte) (types.Hash, error) {
	var hash types.Hash
	var hasHash bool
	pos := 0
	for pos < len(b) {
		num, typ, tn, err := proto.ConsumeTag(b[pos:])
		if err != nil {
			return types.ZeroHash, err
		}
		pos += tn
		if num == 1 {
			if typ != proto.WireBytes {
				return types.ZeroHash, ErrInvalidHashProto
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return types.ZeroHash, err
			}
			pos += vn
			parsed, err := types.BytesToHash(raw)
			if err != nil {
				return types.ZeroHash, ErrInvalidHashProto
			}
			hash = parsed
			hasHash = true
			continue
		}
		sn, err := proto.SkipField(b[pos:], num, typ)
		if err != nil {
			return types.ZeroHash, err
		}
		pos += sn
	}
	if !hasHash {
		return types.ZeroHash, ErrInvalidHashProto
	}
	return hash, nil
}

// AppendHashHeightProto encodes types.HashHeight as HashHeightProto:
// HashProto hash = 1; uint64 height = 2 (height omitted when 0; hash always present).
func AppendHashHeightProto(b []byte, hh types.HashHeight) []byte {
	var hashBuf [34]byte
	hp := AppendHashProto(hashBuf[:0], hh.Hash)
	b = proto.AppendTagBytes(b, 1, hp)
	if hh.Height != 0 {
		b = proto.AppendTagVarint(b, 2, hh.Height)
	}
	return b
}

// SerializeHashHeightProto returns the Protobuf v3 serialization of hh.
func SerializeHashHeightProto(hh types.HashHeight) []byte {
	return AppendHashHeightProto(make([]byte, 0, 48), hh)
}

// DecodeHashHeightProto decodes a HashHeightProto payload requiring a valid 32-byte HashProto at tag 1.
func DecodeHashHeightProto(b []byte) (types.HashHeight, error) {
	var hh types.HashHeight
	var hasHash bool
	pos := 0
	for pos < len(b) {
		num, typ, tn, err := proto.ConsumeTag(b[pos:])
		if err != nil {
			return types.ZeroHashHeight, err
		}
		pos += tn
		switch num {
		case 1:
			if typ != proto.WireBytes {
				return types.ZeroHashHeight, ErrInvalidHashHeightProto
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return types.ZeroHashHeight, err
			}
			pos += vn
			h, err := DecodeHashProto(raw)
			if err != nil {
				return types.ZeroHashHeight, ErrInvalidHashHeightProto
			}
			hh.Hash = h
			hasHash = true
		case 2:
			if typ != proto.WireVarint {
				return types.ZeroHashHeight, ErrInvalidHashHeightProto
			}
			v, vn, err := proto.ConsumeVarint(b[pos:])
			if err != nil {
				return types.ZeroHashHeight, err
			}
			pos += vn
			hh.Height = v
		default:
			sn, err := proto.SkipField(b[pos:], num, typ)
			if err != nil {
				return types.ZeroHashHeight, err
			}
			pos += sn
		}
	}
	if !hasHash {
		return types.ZeroHashHeight, ErrInvalidHashHeightProto
	}
	return hh, nil
}

// DeserializeHashHeightProto decodes a standalone serialized HashHeightProto.
func DeserializeHashHeightProto(b []byte) (types.HashHeight, error) {
	return DecodeHashHeightProto(b)
}

// AppendAccountHeaderProto encodes types.AccountHeader as AccountHeaderProto:
// AddressProto address = 1; HashHeightProto hashHeight = 2.
func AppendAccountHeaderProto(b []byte, ah types.AccountHeader) []byte {
	var addrBuf [22]byte
	ap := AppendAddressProto(addrBuf[:0], ah.Address)
	b = proto.AppendTagBytes(b, 1, ap)

	var hhBuf [48]byte
	hhp := AppendHashHeightProto(hhBuf[:0], ah.HashHeight)
	b = proto.AppendTagBytes(b, 2, hhp)
	return b
}

// SerializeAccountHeaderProto returns the Protobuf v3 serialization of ah.
func SerializeAccountHeaderProto(ah types.AccountHeader) []byte {
	return AppendAccountHeaderProto(make([]byte, 0, 80), ah)
}

// DecodeAccountHeaderProto decodes an AccountHeaderProto payload requiring
// both valid AddressProto (tag 1) and HashHeightProto (tag 2).
func DecodeAccountHeaderProto(b []byte) (types.AccountHeader, error) {
	var ah types.AccountHeader
	var hasAddr, hasHH bool
	pos := 0
	for pos < len(b) {
		num, typ, tn, err := proto.ConsumeTag(b[pos:])
		if err != nil {
			return types.AccountHeader{}, err
		}
		pos += tn
		switch num {
		case 1:
			if typ != proto.WireBytes {
				return types.AccountHeader{}, ErrInvalidAccountHeaderProto
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return types.AccountHeader{}, err
			}
			pos += vn
			a, err := DecodeAddressProto(raw)
			if err != nil {
				return types.AccountHeader{}, ErrInvalidAccountHeaderProto
			}
			ah.Address = a
			hasAddr = true
		case 2:
			if typ != proto.WireBytes {
				return types.AccountHeader{}, ErrInvalidAccountHeaderProto
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return types.AccountHeader{}, err
			}
			pos += vn
			hh, err := DecodeHashHeightProto(raw)
			if err != nil {
				return types.AccountHeader{}, ErrInvalidAccountHeaderProto
			}
			ah.HashHeight = hh
			hasHH = true
		default:
			sn, err := proto.SkipField(b[pos:], num, typ)
			if err != nil {
				return types.AccountHeader{}, err
			}
			pos += sn
		}
	}
	if !hasAddr || !hasHH {
		return types.AccountHeader{}, ErrInvalidAccountHeaderProto
	}
	return ah, nil
}

// DeserializeAccountHeaderProto decodes a standalone serialized AccountHeaderProto.
func DeserializeAccountHeaderProto(b []byte) (types.AccountHeader, error) {
	return DecodeAccountHeaderProto(b)
}

// AppendHashHeightRLP encodes types.HashHeight as a 2-element RLP list:
// [Hash(32B), Height(uint64)].
func AppendHashHeightRLP(b []byte, hh types.HashHeight) []byte {
	var payload [44]byte
	p := rlp.AppendBytes(payload[:0], hh.Hash[:])
	p = rlp.AppendUint64(p, hh.Height)
	return rlp.AppendList(b, p)
}

// DecodeHashHeightRLP decodes a 2-element RLP list [Hash(32B), Height(uint64)].
func DecodeHashHeightRLP(b []byte) (types.HashHeight, []byte, error) {
	inner, rest, err := rlp.SplitList(b)
	if err != nil {
		return types.ZeroHashHeight, nil, err
	}
	hashRaw, rem, err := rlp.SplitString(inner)
	if err != nil {
		return types.ZeroHashHeight, nil, err
	}
	h, err := types.BytesToHash(hashRaw)
	if err != nil {
		return types.ZeroHashHeight, nil, ErrInvalidHashHeightRLP
	}
	height, rem, err := rlp.DecodeUint64(rem)
	if err != nil {
		return types.ZeroHashHeight, nil, err
	}
	if len(rem) != 0 {
		return types.ZeroHashHeight, nil, ErrInvalidHashHeightRLP
	}
	return types.HashHeight{Hash: h, Height: height}, rest, nil
}

// AppendAccountHeaderRLP encodes types.AccountHeader using Zenon's exact
// NESTED 2-element RLP list layout (spec/03 §3.2):
// [Address(20B), [Hash(32B), Height(uint64)]].
func AppendAccountHeaderRLP(b []byte, ah types.AccountHeader) []byte {
	var payload [72]byte
	p := rlp.AppendBytes(payload[:0], ah.Address[:])
	p = AppendHashHeightRLP(p, ah.HashHeight)
	return rlp.AppendList(b, p)
}

// DecodeAccountHeaderRLP decodes Zenon's nested 2-element RLP list:
// [Address(20B), [Hash(32B), Height(uint64)]].
func DecodeAccountHeaderRLP(b []byte) (types.AccountHeader, []byte, error) {
	inner, rest, err := rlp.SplitList(b)
	if err != nil {
		return types.AccountHeader{}, nil, err
	}
	addrRaw, rem, err := rlp.SplitString(inner)
	if err != nil {
		return types.AccountHeader{}, nil, err
	}
	addr, err := types.BytesToAddress(addrRaw)
	if err != nil {
		return types.AccountHeader{}, nil, ErrInvalidAccountHeaderRLP
	}
	hh, rem, err := DecodeHashHeightRLP(rem)
	if err != nil {
		return types.AccountHeader{}, nil, err
	}
	if len(rem) != 0 {
		return types.AccountHeader{}, nil, ErrInvalidAccountHeaderRLP
	}
	return types.AccountHeader{Address: addr, HashHeight: hh}, rest, nil
}
