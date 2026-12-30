package nom

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/codec/proto"
	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Momentum and DetailedMomentum codec sentinel errors.
var (
	ErrNilMomentum             = errors.New("nom: nil momentum")
	ErrNilDetailedMomentum     = errors.New("nom: nil detailed momentum")
	ErrInvalidMomentumProto    = errors.New("nom: invalid momentum protobuf")
	ErrInvalidMomentumRLP      = errors.New("nom: invalid momentum RLP list")
	ErrInvalidDetailedMomentum = errors.New("nom: invalid detailed momentum RLP")
)

const (
	momentumHashPreimageV1Size = 160
	momentumHashPreimageV2Size = 176
)

// MomentumContent is the deterministically sorted list of confirmed AccountHeaders
// carried by a Momentum.
type MomentumContent []types.AccountHeader

// NewMomentumContent extracts each non-nil block's AccountHeader and sorts them
// strictly ascending by 60-byte canonical AccountHeader.Bytes() order (spec/03 §2.3).
func NewMomentumContent(blocks []*AccountBlock) MomentumContent {
	content := make(MomentumContent, 0, len(blocks))
	for _, b := range blocks {
		if b != nil {
			content = append(content, b.Header())
		}
	}
	slices.SortFunc(content, func(a, b types.AccountHeader) int {
		return a.Cmp(b)
	})
	return content
}

// Bytes returns the concatenated 60-byte encodings of all headers in mc.
func (mc MomentumContent) Bytes() []byte {
	out := make([]byte, len(mc)*types.AccountHeaderSize)
	for i, hdr := range mc {
		hb := hdr.Bytes()
		copy(out[i*types.AccountHeaderSize:], hb[:])
	}
	return out
}

// Copy returns a fresh slice copy of mc.
func (mc MomentumContent) Copy() MomentumContent {
	if mc == nil {
		return nil
	}
	out := make(MomentumContent, len(mc))
	copy(out, mc)
	return out
}

// Momentum represents a Zenon global ordering and state-root block.
type Momentum struct {
	Version         uint64
	ChainIdentifier uint64
	Hash            types.Hash
	PreviousHash    types.Hash
	Height          uint64
	TimestampUnix   uint64
	Data            []byte
	Content         MomentumContent
	ChangesHash     types.Hash
	PublicKey       []byte
	Signature       []byte
	NextFusionPrice uint64
	NextWorkPrice   uint64
}

// Identifier returns the (Hash, Height) identifier of m.
func (m *Momentum) Identifier() types.HashHeight {
	if m == nil {
		return types.ZeroHashHeight
	}
	return types.HashHeight{Hash: m.Hash, Height: m.Height}
}

// Previous returns the (PreviousHash, Height-1) identifier of m's parent (clamped at 0 if Height == 0).
func (m *Momentum) Previous() types.HashHeight {
	if m == nil {
		return types.ZeroHashHeight
	}
	if m.Height == 0 {
		return types.HashHeight{Hash: m.PreviousHash, Height: 0}
	}
	return types.HashHeight{Hash: m.PreviousHash, Height: m.Height - 1}
}

// Timestamp returns m.TimestampUnix as a UTC time.Time.
func (m *Momentum) Timestamp() time.Time {
	if m == nil {
		return time.Time{}
	}
	return time.Unix(int64(m.TimestampUnix), 0).UTC()
}

// Copy returns a deep copy of m.
func (m *Momentum) Copy() *Momentum {
	if m == nil {
		return nil
	}
	c := *m
	c.Data = cloneBytesPreserveNil(m.Data)
	c.Content = m.Content.Copy()
	c.PublicKey = cloneBytesPreserveNil(m.PublicKey)
	c.Signature = cloneBytesPreserveNil(m.Signature)
	return &c
}

// ComputeHash computes the canonical FIPS-202 SHA3-256 hash over the exact
// 160-byte (Version < 2) or 176-byte (Version >= 2) preimage directly on the
// stack with 0 allocs/op (spec/03 §2.3).
func (m *Momentum) ComputeHash() types.Hash {
	if m == nil {
		return types.ZeroHash
	}
	var dataSponge crypto.KeccakSponge
	_, _ = dataSponge.Write(m.Data)
	dataHash := dataSponge.CloneSum()

	var contentSponge crypto.KeccakSponge
	for i := range m.Content {
		hb := m.Content[i].Bytes()
		_, _ = contentSponge.Write(hb[:])
	}
	contentHash := contentSponge.CloneSum()

	var preimage [momentumHashPreimageV2Size]byte
	binary.BigEndian.PutUint64(preimage[0:8], m.Version)
	binary.BigEndian.PutUint64(preimage[8:16], m.ChainIdentifier)
	copy(preimage[16:48], m.PreviousHash[:])
	binary.BigEndian.PutUint64(preimage[48:56], m.Height)
	binary.BigEndian.PutUint64(preimage[56:64], m.TimestampUnix)
	copy(preimage[64:96], dataHash[:])
	copy(preimage[96:128], contentHash[:])
	copy(preimage[128:160], m.ChangesHash[:])

	n := momentumHashPreimageV1Size
	if m.Version >= 2 {
		binary.BigEndian.PutUint64(preimage[160:168], m.NextFusionPrice)
		binary.BigEndian.PutUint64(preimage[168:176], m.NextWorkPrice)
		n = momentumHashPreimageV2Size
	}

	var s crypto.KeccakSponge
	_, _ = s.Write(preimage[:n])
	return types.Hash(s.CloneSum())
}

// SerializeProto serializes m into canonical Zenon MomentumProto wire bytes
// (exact tags 1..13, spec/03 §3.1.3).
func (m *Momentum) SerializeProto() ([]byte, error) {
	if m == nil {
		return nil, ErrNilMomentum
	}
	var out []byte
	var hashBuf [34]byte
	var hdrBuf [80]byte

	if m.Version != 0 {
		out = proto.AppendTagVarint(out, 1, m.Version)
	}
	if m.ChainIdentifier != 0 {
		out = proto.AppendTagVarint(out, 2, m.ChainIdentifier)
	}
	out = proto.AppendTagBytes(out, 3, AppendHashProto(hashBuf[:0], m.Hash))
	out = proto.AppendTagBytes(out, 4, AppendHashProto(hashBuf[:0], m.PreviousHash))
	if m.Height != 0 {
		out = proto.AppendTagVarint(out, 5, m.Height)
	}
	if m.TimestampUnix != 0 {
		out = proto.AppendTagVarint(out, 6, m.TimestampUnix)
	}
	if len(m.Data) > 0 {
		out = proto.AppendTagBytes(out, 7, m.Data)
	}
	for i := range m.Content {
		out = proto.AppendTagBytes(out, 8, AppendAccountHeaderProto(hdrBuf[:0], m.Content[i]))
	}
	out = proto.AppendTagBytes(out, 9, AppendHashProto(hashBuf[:0], m.ChangesHash))
	if len(m.PublicKey) > 0 {
		out = proto.AppendTagBytes(out, 10, m.PublicKey)
	}
	if len(m.Signature) > 0 {
		out = proto.AppendTagBytes(out, 11, m.Signature)
	}
	if m.NextFusionPrice != 0 {
		out = proto.AppendTagVarint(out, 12, m.NextFusionPrice)
	}
	if m.NextWorkPrice != 0 {
		out = proto.AppendTagVarint(out, 13, m.NextWorkPrice)
	}
	return out, nil
}

// DeserializeMomentumProto decodes canonical MomentumProto wire bytes (tags 1..13).
func DeserializeMomentumProto(b []byte) (*Momentum, error) {
	return deserializeMomentumProto(b, true)
}

// DeserializeMomentumHeaderProto decodes canonical MomentumProto wire bytes
// while skipping field 8 (repeated AccountHeader Content), returning a
// *Momentum with all header fields populated and Content == nil.
//
// Field 8 wire framing (WireBytes + valid length prefix) is validated so
// truncated or badly framed entries fail closed; individual AccountHeader
// payloads inside field 8 are skipped rather than decoded, so corrupt
// AccountHeader contents are caught only by DeserializeMomentumProto.
//
// Callers MUST NOT call ComputeHash() or SerializeProto() on the returned
// header-only *Momentum (both depend on Content and silently produce
// mismatched hashes/bytes when Content is omitted).
func DeserializeMomentumHeaderProto(b []byte) (*Momentum, error) {
	return deserializeMomentumProto(b, false)
}

func deserializeMomentumProto(b []byte, includeContent bool) (*Momentum, error) {
	m := &Momentum{}
	var hasHash, hasPrev, hasChanges bool
	pos := 0
	for pos < len(b) {
		num, typ, tn, err := proto.ConsumeTag(b[pos:])
		if err != nil {
			return nil, err
		}
		pos += tn

		switch num {
		case 1:
			if typ != proto.WireVarint {
				return nil, ErrInvalidWireType
			}
			v, vn, err := proto.ConsumeVarint(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			m.Version = v
		case 2:
			if typ != proto.WireVarint {
				return nil, ErrInvalidWireType
			}
			v, vn, err := proto.ConsumeVarint(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			m.ChainIdentifier = v
		case 3:
			if typ != proto.WireBytes {
				return nil, ErrInvalidWireType
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			h, err := DecodeHashProto(raw)
			if err != nil {
				return nil, err
			}
			m.Hash = h
			hasHash = true
		case 4:
			if typ != proto.WireBytes {
				return nil, ErrInvalidWireType
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			h, err := DecodeHashProto(raw)
			if err != nil {
				return nil, err
			}
			m.PreviousHash = h
			hasPrev = true
		case 5:
			if typ != proto.WireVarint {
				return nil, ErrInvalidWireType
			}
			v, vn, err := proto.ConsumeVarint(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			m.Height = v
		case 6:
			if typ != proto.WireVarint {
				return nil, ErrInvalidWireType
			}
			v, vn, err := proto.ConsumeVarint(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			m.TimestampUnix = v
		case 7:
			if typ != proto.WireBytes {
				return nil, ErrInvalidWireType
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			m.Data = append([]byte(nil), raw...)
		case 8:
			if typ != proto.WireBytes {
				return nil, ErrInvalidWireType
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			if includeContent {
				hdr, err := DecodeAccountHeaderProto(raw)
				if err != nil {
					return nil, err
				}
				m.Content = append(m.Content, hdr)
			}
		case 9:
			if typ != proto.WireBytes {
				return nil, ErrInvalidWireType
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			h, err := DecodeHashProto(raw)
			if err != nil {
				return nil, err
			}
			m.ChangesHash = h
			hasChanges = true
		case 10:
			if typ != proto.WireBytes {
				return nil, ErrInvalidWireType
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			m.PublicKey = append([]byte(nil), raw...)
		case 11:
			if typ != proto.WireBytes {
				return nil, ErrInvalidWireType
			}
			raw, vn, err := proto.ConsumeBytes(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			m.Signature = append([]byte(nil), raw...)
		case 12:
			if typ != proto.WireVarint {
				return nil, ErrInvalidWireType
			}
			v, vn, err := proto.ConsumeVarint(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			m.NextFusionPrice = v
		case 13:
			if typ != proto.WireVarint {
				return nil, ErrInvalidWireType
			}
			v, vn, err := proto.ConsumeVarint(b[pos:])
			if err != nil {
				return nil, err
			}
			pos += vn
			m.NextWorkPrice = v
		default:
			sn, err := proto.SkipField(b[pos:], num, typ)
			if err != nil {
				return nil, err
			}
			pos += sn
		}
	}

	if !hasHash || !hasPrev || !hasChanges {
		return nil, ErrInvalidMomentumProto
	}
	return m, nil
}

// EncodeRLP encodes m as an 11-, 12-, or 13-element RLP list with trailing-zero
// optional trim (spec/03 §3.2):
//   - 11 elements if NextFusionPrice == 0 && NextWorkPrice == 0
//   - 12 elements if NextFusionPrice != 0 && NextWorkPrice == 0
//   - 13 elements if NextWorkPrice != 0
func (m *Momentum) EncodeRLP() ([]byte, error) {
	if m == nil {
		return nil, ErrNilMomentum
	}
	return m.appendRLP(nil), nil
}

func (m *Momentum) appendRLP(dst []byte) []byte {
	var payload []byte
	payload = rlp.AppendUint64(payload, m.Version)
	payload = rlp.AppendUint64(payload, m.ChainIdentifier)
	payload = rlp.AppendBytes(payload, m.Hash[:])
	payload = rlp.AppendBytes(payload, m.PreviousHash[:])
	payload = rlp.AppendUint64(payload, m.Height)
	payload = rlp.AppendUint64(payload, m.TimestampUnix)
	payload = rlp.AppendBytes(payload, m.Data)

	var contentPayload []byte
	for i := range m.Content {
		contentPayload = AppendAccountHeaderRLP(contentPayload, m.Content[i])
	}
	payload = rlp.AppendList(payload, contentPayload)

	payload = rlp.AppendBytes(payload, m.ChangesHash[:])
	payload = rlp.AppendBytes(payload, m.PublicKey)
	payload = rlp.AppendBytes(payload, m.Signature)

	if m.NextWorkPrice != 0 {
		payload = rlp.AppendUint64(payload, m.NextFusionPrice)
		payload = rlp.AppendUint64(payload, m.NextWorkPrice)
	} else if m.NextFusionPrice != 0 {
		payload = rlp.AppendUint64(payload, m.NextFusionPrice)
	}

	return rlp.AppendList(dst, payload)
}

// DecodeMomentumRLP decodes a standalone canonical RLP Momentum (11, 12, or 13 elements),
// rejecting fewer than 11 elements, more than 13 elements, and trailing bytes.
func DecodeMomentumRLP(b []byte) (*Momentum, error) {
	m, rest, err := decodeMomentumRLPStream(b)
	if err != nil {
		return nil, err
	}
	if len(rest) != 0 {
		return nil, rlp.ErrTrailingBytes
	}
	return m, nil
}

func decodeMomentumRLPStream(b []byte) (*Momentum, []byte, error) {
	rem, topRest, err := rlp.SplitList(b)
	if err != nil {
		return nil, nil, err
	}

	m := &Momentum{}
	var raw []byte

	if m.Version, rem, err = rlp.DecodeUint64(rem); err != nil {
		return nil, nil, err
	}
	if m.ChainIdentifier, rem, err = rlp.DecodeUint64(rem); err != nil {
		return nil, nil, err
	}
	if raw, rem, err = rlp.SplitString(rem); err != nil {
		return nil, nil, err
	}
	if m.Hash, err = types.BytesToHash(raw); err != nil {
		return nil, nil, ErrInvalidMomentumRLP
	}
	if raw, rem, err = rlp.SplitString(rem); err != nil {
		return nil, nil, err
	}
	if m.PreviousHash, err = types.BytesToHash(raw); err != nil {
		return nil, nil, ErrInvalidMomentumRLP
	}
	if m.Height, rem, err = rlp.DecodeUint64(rem); err != nil {
		return nil, nil, err
	}
	if m.TimestampUnix, rem, err = rlp.DecodeUint64(rem); err != nil {
		return nil, nil, err
	}
	if raw, rem, err = rlp.SplitString(rem); err != nil {
		return nil, nil, err
	}
	m.Data = cloneRLPBytes(raw)

	contentRaw, remAfterContent, err := rlp.SplitList(rem)
	if err != nil {
		return nil, nil, err
	}
	rem = remAfterContent
	for len(contentRaw) > 0 {
		hdr, next, err := DecodeAccountHeaderRLP(contentRaw)
		if err != nil {
			return nil, nil, err
		}
		m.Content = append(m.Content, hdr)
		contentRaw = next
	}

	if raw, rem, err = rlp.SplitString(rem); err != nil {
		return nil, nil, err
	}
	if m.ChangesHash, err = types.BytesToHash(raw); err != nil {
		return nil, nil, ErrInvalidMomentumRLP
	}
	if raw, rem, err = rlp.SplitString(rem); err != nil {
		return nil, nil, err
	}
	m.PublicKey = cloneRLPBytes(raw)
	if raw, rem, err = rlp.SplitString(rem); err != nil {
		return nil, nil, err
	}
	m.Signature = cloneRLPBytes(raw)

	// Optional elements 12 (NextFusionPrice) and 13 (NextWorkPrice).
	if len(rem) > 0 {
		if m.NextFusionPrice, rem, err = rlp.DecodeUint64(rem); err != nil {
			return nil, nil, err
		}
	}
	if len(rem) > 0 {
		if m.NextWorkPrice, rem, err = rlp.DecodeUint64(rem); err != nil {
			return nil, nil, err
		}
	}
	if len(rem) != 0 {
		return nil, nil, ErrInvalidMomentumRLP
	}

	return m, topRest, nil
}

var momentumJSONFields = []string{
	"version",         // 0
	"chainIdentifier", // 1
	"hash",            // 2
	"previousHash",    // 3
	"height",          // 4
	"timestamp",       // 5
	"data",            // 6
	"content",         // 7
	"changesHash",     // 8
	"publicKey",       // 9
	"signature",       // 10
	"nextFusionPrice", // 11
	"nextWorkPrice",   // 12
}

// MarshalJSON implements json.Marshaler matching canonical Go JSON encoding
// ("timestamp", nullable byte slices preserving nil vs []byte{}, and always
// emitting nextFusionPrice/nextWorkPrice even when 0).
func (m *Momentum) MarshalJSON() ([]byte, error) {
	if m == nil {
		return []byte("null"), nil
	}
	var out []byte
	out = append(out, `{"version":`...)
	out = strconv.AppendUint(out, m.Version, 10)
	out = append(out, `,"chainIdentifier":`...)
	out = strconv.AppendUint(out, m.ChainIdentifier, 10)
	out = append(out, `,"hash":"`...)
	out = append(out, m.Hash.String()...)
	out = append(out, `","previousHash":"`...)
	out = append(out, m.PreviousHash.String()...)
	out = append(out, `","height":`...)
	out = strconv.AppendUint(out, m.Height, 10)
	out = append(out, `,"timestamp":`...)
	out = strconv.AppendUint(out, m.TimestampUnix, 10)
	out = append(out, `,"data":`...)
	out = appendJSONBytesNullable(out, m.Data)
	out = append(out, `,"content":[`...)
	for i := range m.Content {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, `{"address":"`...)
		out = append(out, m.Content[i].Address.String()...)
		out = append(out, `","hash":"`...)
		out = append(out, m.Content[i].Hash.String()...)
		out = append(out, `","height":`...)
		out = strconv.AppendUint(out, m.Content[i].Height, 10)
		out = append(out, '}')
	}
	out = append(out, `],"changesHash":"`...)
	out = append(out, m.ChangesHash.String()...)
	out = append(out, `","publicKey":`...)
	out = appendJSONBytesNullable(out, m.PublicKey)
	out = append(out, `,"signature":`...)
	out = appendJSONBytesNullable(out, m.Signature)
	out = append(out, `,"nextFusionPrice":`...)
	out = strconv.AppendUint(out, m.NextFusionPrice, 10)
	out = append(out, `,"nextWorkPrice":`...)
	out = strconv.AppendUint(out, m.NextWorkPrice, 10)
	out = append(out, '}')
	return out, nil
}

// UnmarshalJSON implements json.Unmarshaler with Go case-folding and last-key-wins semantics.
func (m *Momentum) UnmarshalJSON(data []byte) error {
	if m == nil {
		return ErrNilMomentum
	}
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	*m = Momentum{}
	return jsonx.IterObject(trimmed, jsonx.MaxDescendantDepth, func(key string, raw []byte) error {
		isNull := bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
		switch jsonx.MatchField(key, momentumJSONFields) {
		case 0:
			if !isNull {
				return json.Unmarshal(raw, &m.Version)
			}
		case 1:
			if !isNull {
				return json.Unmarshal(raw, &m.ChainIdentifier)
			}
		case 2:
			return m.Hash.UnmarshalJSON(raw)
		case 3:
			return m.PreviousHash.UnmarshalJSON(raw)
		case 4:
			if !isNull {
				return json.Unmarshal(raw, &m.Height)
			}
		case 5:
			if !isNull {
				return json.Unmarshal(raw, &m.TimestampUnix)
			}
		case 6:
			b, err := decodeJSONBase64Nullable(raw)
			if err != nil {
				return err
			}
			m.Data = b
		case 7:
			if isNull {
				m.Content = nil
				return nil
			}
			var content MomentumContent
			if err := json.Unmarshal(raw, &content); err != nil {
				return err
			}
			m.Content = content
		case 8:
			return m.ChangesHash.UnmarshalJSON(raw)
		case 9:
			b, err := decodeJSONBase64Nullable(raw)
			if err != nil {
				return err
			}
			m.PublicKey = b
		case 10:
			b, err := decodeJSONBase64Nullable(raw)
			if err != nil {
				return err
			}
			m.Signature = b
		case 11:
			if !isNull {
				return json.Unmarshal(raw, &m.NextFusionPrice)
			}
		case 12:
			if !isNull {
				return json.Unmarshal(raw, &m.NextWorkPrice)
			}
		}
		return nil
	})
}

// DetailedMomentum pairs a Momentum with its full confirmed AccountBlocks.
// In JSON it serializes as {"blocks": [...], "momentum": {...}} (spec/08 §3.1).
type DetailedMomentum struct {
	AccountBlocks []*AccountBlock `json:"blocks"`
	Momentum      *Momentum       `json:"momentum"`
}

// EncodeRLP encodes dm as the canonical 2-element RLP list [Momentum, [AccountBlock, ...]].
func (dm *DetailedMomentum) EncodeRLP() ([]byte, error) {
	if dm == nil || dm.Momentum == nil {
		return nil, ErrNilDetailedMomentum
	}
	momRLP, err := dm.Momentum.EncodeRLP()
	if err != nil {
		return nil, err
	}
	var blocksPayload []byte
	for _, blk := range dm.AccountBlocks {
		blkRLP, err := blk.EncodeRLP()
		if err != nil {
			return nil, err
		}
		blocksPayload = append(blocksPayload, blkRLP...)
	}
	payload := append([]byte(nil), momRLP...)
	payload = rlp.AppendList(payload, blocksPayload)
	return rlp.AppendList(nil, payload), nil
}

// EncodeBlocksMsgWireRLP encodes dm for eth/61 BlocksMsg (0x16) wire transmission:
// when Momentum.Height == 1 (Genesis), Momentum.Content and AccountBlocks are
// stripped to empty lists on the wire without mutating dm (spec/03 §3.2, spec/08 §2.1).
func (dm *DetailedMomentum) EncodeBlocksMsgWireRLP() ([]byte, error) {
	if dm == nil || dm.Momentum == nil {
		return nil, ErrNilDetailedMomentum
	}
	if dm.Momentum.Height == 1 {
		wireMom := *dm.Momentum
		wireMom.Content = nil
		wireDM := &DetailedMomentum{
			Momentum:      &wireMom,
			AccountBlocks: nil,
		}
		return wireDM.EncodeRLP()
	}
	return dm.EncodeRLP()
}

// DecodeDetailedMomentumRLP decodes a canonical 2-element RLP list
// [Momentum, [AccountBlock, ...]], rejecting extra items and trailing bytes.
func DecodeDetailedMomentumRLP(b []byte) (*DetailedMomentum, error) {
	inner, topRest, err := rlp.SplitList(b)
	if err != nil {
		return nil, err
	}
	if len(topRest) != 0 {
		return nil, rlp.ErrTrailingBytes
	}

	mom, rem, err := decodeMomentumRLPStream(inner)
	if err != nil {
		return nil, err
	}
	blocksRaw, rem, err := rlp.SplitList(rem)
	if err != nil {
		return nil, err
	}
	if len(rem) != 0 {
		return nil, ErrInvalidDetailedMomentum
	}

	var blocks []*AccountBlock
	for len(blocksRaw) > 0 {
		blk, next, err := decodeAccountBlockRLPStream(blocksRaw)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, blk)
		blocksRaw = next
	}

	return &DetailedMomentum{
		Momentum:      mom,
		AccountBlocks: blocks,
	}, nil
}
