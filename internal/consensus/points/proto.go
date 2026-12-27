package points

import (
	"fmt"
	"slices"

	"github.com/zenon-network/go-zenon-v1/internal/codec/proto"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// ProducerDetail holds a single pillar's factual/expected momentum counts and
// weight within a period or compound (epoch) ConsensusPoint (spec/03 §3.1.4).
type ProducerDetail struct {
	Name        string
	FactualNum  uint32
	ExpectedNum uint32
	Weight      common.Uint256
}

// Clone returns a fresh copy of d.
func (d *ProducerDetail) Clone() *ProducerDetail {
	if d == nil {
		return nil
	}
	c := *d
	return &c
}

// ConsensusPoint aggregates pillar participation and weights over a period
// tick (300s) or compound epoch (86,400s), linked into the momentum hash chain
// via [PrevHash -> EndHash] (spec/03 §3.1.4, spec/04 §2.4).
type ConsensusPoint struct {
	PrevHash    types.Hash
	EndHash     types.Hash
	TotalWeight common.Uint256
	Content     map[string]*ProducerDetail
}

// Clone returns a deep copy of p so caller mutations cannot poison cached points.
func (p *ConsensusPoint) Clone() *ConsensusPoint {
	if p == nil {
		return nil
	}
	out := &ConsensusPoint{
		PrevHash:    p.PrevHash,
		EndHash:     p.EndHash,
		TotalWeight: p.TotalWeight,
		Content:     make(map[string]*ProducerDetail, len(p.Content)),
	}
	for k, v := range p.Content {
		if v != nil {
			out.Content[k] = v.Clone()
		}
	}
	return out
}

// EncodeProducerDetailProto encodes d using the exact ProducerDetailProto schema
// (spec/03 §3.1.4):
//   - tag 1 (WireBytes):   string name (omitted if empty)
//   - tag 2 (WireFixed32): fixed32 factualNum (wire type 5, 4-byte LE, tag byte 0x15; omitted if 0)
//   - tag 3 (WireFixed32): fixed32 expectedNum (wire type 5, 4-byte LE, tag byte 0x1d; omitted if 0)
//   - tag 4 (WireBytes):   bytes weight (ToMinimalBytes(), omitted if zero)
func EncodeProducerDetailProto(d ProducerDetail) []byte {
	var weightBytes []byte
	if !d.Weight.IsZero() {
		weightBytes = d.Weight.ToMinimalBytes()
	}
	size := 0
	if len(d.Name) > 0 {
		size += 1 + proto.SizeBytes(len(d.Name))
	}
	if d.FactualNum != 0 {
		size += 1 + 4
	}
	if d.ExpectedNum != 0 {
		size += 1 + 4
	}
	if len(weightBytes) > 0 {
		size += 1 + proto.SizeBytes(len(weightBytes))
	}
	out := make([]byte, 0, size)
	if len(d.Name) > 0 {
		out = proto.AppendTagString(out, 1, d.Name)
	}
	if d.FactualNum != 0 {
		out = proto.AppendTagFixed32(out, 2, d.FactualNum)
	}
	if d.ExpectedNum != 0 {
		out = proto.AppendTagFixed32(out, 3, d.ExpectedNum)
	}
	if len(weightBytes) > 0 {
		out = proto.AppendTagBytes(out, 4, weightBytes)
	}
	return out
}

// DecodeProducerDetailProto decodes ProducerDetailProto wire bytes, enforcing
// WireFixed32 (wire type 5) on factualNum (tag 2) and expectedNum (tag 3).
func DecodeProducerDetailProto(raw []byte) (ProducerDetail, error) {
	var d ProducerDetail
	pos := 0
	for pos < len(raw) {
		num, typ, tn, err := proto.ConsumeTag(raw[pos:])
		if err != nil {
			return ProducerDetail{}, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
		}
		pos += tn
		switch num {
		case 1:
			if typ != proto.WireBytes {
				return ProducerDetail{}, fmt.Errorf("%w: producer name wrong wire type %d", ErrCorruptConsensusPoint, typ)
			}
			s, n, err := proto.ConsumeString(raw[pos:])
			if err != nil {
				return ProducerDetail{}, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
			}
			d.Name = s
			pos += n
		case 2:
			if typ != proto.WireFixed32 {
				return ProducerDetail{}, fmt.Errorf("%w: factualNum requires fixed32 (wire type 5), got %d", ErrCorruptConsensusPoint, typ)
			}
			v, n, err := proto.ConsumeFixed32(raw[pos:])
			if err != nil {
				return ProducerDetail{}, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
			}
			d.FactualNum = v
			pos += n
		case 3:
			if typ != proto.WireFixed32 {
				return ProducerDetail{}, fmt.Errorf("%w: expectedNum requires fixed32 (wire type 5), got %d", ErrCorruptConsensusPoint, typ)
			}
			v, n, err := proto.ConsumeFixed32(raw[pos:])
			if err != nil {
				return ProducerDetail{}, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
			}
			d.ExpectedNum = v
			pos += n
		case 4:
			if typ != proto.WireBytes {
				return ProducerDetail{}, fmt.Errorf("%w: producer weight wrong wire type %d", ErrCorruptConsensusPoint, typ)
			}
			b, n, err := proto.ConsumeBytes(raw[pos:])
			if err != nil {
				return ProducerDetail{}, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
			}
			w, err := common.FromBytes(b)
			if err != nil {
				return ProducerDetail{}, fmt.Errorf("%w: producer weight: %v", ErrCorruptConsensusPoint, err)
			}
			d.Weight = w
			pos += n
		default:
			n, err := proto.SkipField(raw[pos:], num, typ)
			if err != nil {
				return ProducerDetail{}, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
			}
			pos += n
		}
	}
	return d, nil
}

// EncodeConsensusPointProto encodes p deterministically into ConsensusPointProto
// wire bytes (spec/03 §3.1.4):
//   - tag 1 (WireBytes): 32-byte prevHash
//   - tag 2 (WireBytes): 32-byte endHash
//   - tag 3 (WireBytes): totalWeight (ToMinimalBytes(), omitted if zero)
//   - tag 4 (WireBytes): repeated ProducerDetailProto (sorted ascending by Name)
func EncodeConsensusPointProto(p *ConsensusPoint) []byte {
	if p == nil {
		return nil
	}
	var totalBytes []byte
	if !p.TotalWeight.IsZero() {
		totalBytes = p.TotalWeight.ToMinimalBytes()
	}

	names := make([]string, 0, len(p.Content))
	for name, det := range p.Content {
		if det != nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	out := make([]byte, 0, 2*(1+proto.SizeBytes(types.HashSize))+1+proto.SizeBytes(len(totalBytes))+len(names)*32)
	out = proto.AppendTagBytes(out, 1, p.PrevHash[:])
	out = proto.AppendTagBytes(out, 2, p.EndHash[:])
	if len(totalBytes) > 0 {
		out = proto.AppendTagBytes(out, 3, totalBytes)
	}
	for _, name := range names {
		det := *p.Content[name]
		if det.Name == "" {
			det.Name = name
		}
		sub := EncodeProducerDetailProto(det)
		out = proto.AppendTagBytes(out, 4, sub)
	}
	return out
}

// DecodeConsensusPointProto decodes ConsensusPointProto wire bytes into a fresh ConsensusPoint.
func DecodeConsensusPointProto(raw []byte) (*ConsensusPoint, error) {
	out := &ConsensusPoint{
		Content: make(map[string]*ProducerDetail),
	}
	pos := 0
	for pos < len(raw) {
		num, typ, tn, err := proto.ConsumeTag(raw[pos:])
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
		}
		pos += tn
		switch num {
		case 1:
			if typ != proto.WireBytes {
				return nil, fmt.Errorf("%w: prevHash wrong wire type %d", ErrCorruptConsensusPoint, typ)
			}
			b, n, err := proto.ConsumeBytes(raw[pos:])
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
			}
			if len(b) != types.HashSize {
				return nil, fmt.Errorf("%w: prevHash len %d != %d", ErrCorruptConsensusPoint, len(b), types.HashSize)
			}
			copy(out.PrevHash[:], b)
			pos += n
		case 2:
			if typ != proto.WireBytes {
				return nil, fmt.Errorf("%w: endHash wrong wire type %d", ErrCorruptConsensusPoint, typ)
			}
			b, n, err := proto.ConsumeBytes(raw[pos:])
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
			}
			if len(b) != types.HashSize {
				return nil, fmt.Errorf("%w: endHash len %d != %d", ErrCorruptConsensusPoint, len(b), types.HashSize)
			}
			copy(out.EndHash[:], b)
			pos += n
		case 3:
			if typ != proto.WireBytes {
				return nil, fmt.Errorf("%w: totalWeight wrong wire type %d", ErrCorruptConsensusPoint, typ)
			}
			b, n, err := proto.ConsumeBytes(raw[pos:])
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
			}
			w, err := common.FromBytes(b)
			if err != nil {
				return nil, fmt.Errorf("%w: totalWeight: %v", ErrCorruptConsensusPoint, err)
			}
			out.TotalWeight = w
			pos += n
		case 4:
			if typ != proto.WireBytes {
				return nil, fmt.Errorf("%w: content entry wrong wire type %d", ErrCorruptConsensusPoint, typ)
			}
			sub, n, err := proto.ConsumeBytes(raw[pos:])
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
			}
			det, err := DecodeProducerDetailProto(sub)
			if err != nil {
				return nil, err
			}
			out.Content[det.Name] = &det
			pos += n
		default:
			n, err := proto.SkipField(raw[pos:], num, typ)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrCorruptConsensusPoint, err)
			}
			pos += n
		}
	}
	return out, nil
}
