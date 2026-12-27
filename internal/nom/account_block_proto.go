package nom

import (
	"github.com/zenon-network/go-zenon-v1/internal/codec/proto"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func computeAccountBlockProtoSizes(nodes []bfsNode, includeDerivedPlasma bool) []int {
	msgLen := make([]int, len(nodes))
	for i := len(nodes) - 1; i >= 0; i-- {
		node := nodes[i]
		b := node.blk
		// Fixed-size always-present fields:
		// hash(36) + previousHash(36) + address(24) + toAddress(24) +
		// amount(34) + tokenStandard(12) + fromBlockHash(36) + nonce(11) + changesHash(37) = 250.
		sz := 250
		if b.Version != 0 {
			sz += 1 + proto.SizeVarint(b.Version)
		}
		if b.ChainIdentifier != 0 {
			sz += 1 + proto.SizeVarint(b.ChainIdentifier)
		}
		if b.BlockType != 0 {
			sz += 1 + proto.SizeVarint(b.BlockType)
		}
		if b.Height != 0 {
			sz += 1 + proto.SizeVarint(b.Height)
		}
		hhLen := 36
		if b.MomentumAcknowledged.Height != 0 {
			hhLen += 1 + proto.SizeVarint(b.MomentumAcknowledged.Height)
		}
		sz += 1 + proto.SizeVarint(uint64(hhLen)) + hhLen

		for c := 0; c < node.numChild; c++ {
			cLen := msgLen[node.firstChild+c]
			sz += 1 + proto.SizeVarint(uint64(cLen)) + cLen
		}
		if len(b.Data) > 0 {
			sz += 1 + proto.SizeBytes(len(b.Data))
		}
		if b.FusedPlasma != 0 {
			sz += 1 + proto.SizeVarint(b.FusedPlasma)
		}
		// Tag 16 is intentionally skipped; tags >= 16 occupy 2 bytes.
		if b.Difficulty != 0 {
			sz += 2 + proto.SizeVarint(b.Difficulty)
		}
		if includeDerivedPlasma {
			if b.BasePlasma != 0 {
				sz += 2 + proto.SizeVarint(b.BasePlasma)
			}
			if b.TotalPlasma != 0 {
				sz += 2 + proto.SizeVarint(b.TotalPlasma)
			}
		}
		if len(b.PublicKey) > 0 {
			sz += 2 + proto.SizeBytes(len(b.PublicKey))
		}
		if len(b.Signature) > 0 {
			sz += 2 + proto.SizeBytes(len(b.Signature))
		}
		msgLen[i] = sz
	}
	return msgLen
}

// ProtoSizeMinExecuted computes a conservative lower bound on the canonical
// post-execution AccountBlockProto byte length by omitting execution-derived
// plasma fields (BasePlasma, TotalPlasma), which are excluded from ComputeHash
// and overwritten during VM execution.
func (ab *AccountBlock) ProtoSizeMinExecuted() (int, error) {
	nodes, err := flattenAccountBlockBFS(ab)
	if err != nil {
		return 0, err
	}
	msgLen := computeAccountBlockProtoSizes(nodes, false)
	return msgLen[0], nil
}

// SerializeProto serializes ab into canonical Zenon AccountBlockProto wire bytes
// (tags 1..15, skipping tag 16, 17..23; spec/03 §3.1.2) in O(N) linear time
// using 2-pass sizing + single-buffer iterative streaming up to MaxDescendantDepth (10,000).
func (ab *AccountBlock) SerializeProto() ([]byte, error) {
	nodes, err := flattenAccountBlockBFS(ab)
	if err != nil {
		return nil, err
	}

	// Pass 1 (bottom-up): compute exact serialized byte length of each node.
	msgLen := computeAccountBlockProtoSizes(nodes, true)

	// Pass 2 (top-down pre-order): stream directly into one pre-allocated buffer.
	type emitFrame struct {
		nodeIdx   int
		nextChild int
	}
	out := make([]byte, 0, msgLen[0])
	stack := []emitFrame{{nodeIdx: 0, nextChild: 0}}
	var hashBuf [34]byte
	var addrBuf [22]byte
	var hhBuf [48]byte

	for len(stack) > 0 {
		topIdx := len(stack) - 1
		f := &stack[topIdx]
		node := nodes[f.nodeIdx]
		b := node.blk

		if f.nextChild == 0 {
			if b.Version != 0 {
				out = proto.AppendTagVarint(out, 1, b.Version)
			}
			if b.ChainIdentifier != 0 {
				out = proto.AppendTagVarint(out, 2, b.ChainIdentifier)
			}
			if b.BlockType != 0 {
				out = proto.AppendTagVarint(out, 3, b.BlockType)
			}
			out = proto.AppendTagBytes(out, 4, AppendHashProto(hashBuf[:0], b.Hash))
			out = proto.AppendTagBytes(out, 5, AppendHashProto(hashBuf[:0], b.PreviousHash))
			if b.Height != 0 {
				out = proto.AppendTagVarint(out, 6, b.Height)
			}
			out = proto.AppendTagBytes(out, 7, AppendHashHeightProto(hhBuf[:0], b.MomentumAcknowledged))
			out = proto.AppendTagBytes(out, 8, AppendAddressProto(addrBuf[:0], b.Address))
			out = proto.AppendTagBytes(out, 9, AppendAddressProto(addrBuf[:0], b.ToAddress))
			amt32 := b.Amount.ToBytes32()
			out = proto.AppendTagBytes(out, 10, amt32[:])
			out = proto.AppendTagBytes(out, 11, b.TokenStandard[:])
			out = proto.AppendTagBytes(out, 12, AppendHashProto(hashBuf[:0], b.FromBlockHash))
		}

		if f.nextChild < node.numChild {
			childIdx := node.firstChild + f.nextChild
			f.nextChild++
			out = proto.AppendTag(out, 13, proto.WireBytes)
			out = proto.AppendVarint(out, uint64(msgLen[childIdx]))
			stack = append(stack, emitFrame{nodeIdx: childIdx, nextChild: 0})
			continue
		}

		if len(b.Data) > 0 {
			out = proto.AppendTagBytes(out, 14, b.Data)
		}
		if b.FusedPlasma != 0 {
			out = proto.AppendTagVarint(out, 15, b.FusedPlasma)
		}
		// Tag 16 is intentionally skipped per spec/03 §3.1.2.
		if b.Difficulty != 0 {
			out = proto.AppendTagVarint(out, 17, b.Difficulty)
		}
		out = proto.AppendTagBytes(out, 18, b.Nonce.Data[:])
		if b.BasePlasma != 0 {
			out = proto.AppendTagVarint(out, 19, b.BasePlasma)
		}
		if b.TotalPlasma != 0 {
			out = proto.AppendTagVarint(out, 20, b.TotalPlasma)
		}
		out = proto.AppendTagBytes(out, 21, AppendHashProto(hashBuf[:0], b.ChangesHash))
		if len(b.PublicKey) > 0 {
			out = proto.AppendTagBytes(out, 22, b.PublicKey)
		}
		if len(b.Signature) > 0 {
			out = proto.AppendTagBytes(out, 23, b.Signature)
		}
		stack = stack[:topIdx]
	}

	return out, nil
}

// DeserializeAccountBlockProto decodes canonical AccountBlockProto wire bytes
// iteratively using an explicit heap stack up to MaxDescendantDepth (10,000).
// Unknown tags (including tag 16) are skipped cleanly.
func DeserializeAccountBlockProto(data []byte) (*AccountBlock, error) {
	type decTask struct {
		raw      []byte
		depth    int
		parent   *AccountBlock
		childIdx int
	}

	var root *AccountBlock
	stack := []decTask{{raw: data, depth: 0}}

	for len(stack) > 0 {
		task := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		blk := &AccountBlock{}
		var hasHash, hasPrev, hasMA, hasAddr, hasTo, hasZTS, hasFrom, hasNonce, hasChanges bool
		var childRaws [][]byte

		b := task.raw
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
				blk.Version = v
			case 2:
				if typ != proto.WireVarint {
					return nil, ErrInvalidWireType
				}
				v, vn, err := proto.ConsumeVarint(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				blk.ChainIdentifier = v
			case 3:
				if typ != proto.WireVarint {
					return nil, ErrInvalidWireType
				}
				v, vn, err := proto.ConsumeVarint(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				blk.BlockType = v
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
				blk.Hash = h
				hasHash = true
			case 5:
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
				blk.PreviousHash = h
				hasPrev = true
			case 6:
				if typ != proto.WireVarint {
					return nil, ErrInvalidWireType
				}
				v, vn, err := proto.ConsumeVarint(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				blk.Height = v
			case 7:
				if typ != proto.WireBytes {
					return nil, ErrInvalidWireType
				}
				raw, vn, err := proto.ConsumeBytes(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				hh, err := DecodeHashHeightProto(raw)
				if err != nil {
					return nil, err
				}
				blk.MomentumAcknowledged = hh
				hasMA = true
			case 8:
				if typ != proto.WireBytes {
					return nil, ErrInvalidWireType
				}
				raw, vn, err := proto.ConsumeBytes(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				a, err := DecodeAddressProto(raw)
				if err != nil {
					return nil, err
				}
				blk.Address = a
				hasAddr = true
			case 9:
				if typ != proto.WireBytes {
					return nil, ErrInvalidWireType
				}
				raw, vn, err := proto.ConsumeBytes(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				a, err := DecodeAddressProto(raw)
				if err != nil {
					return nil, err
				}
				blk.ToAddress = a
				hasTo = true
			case 10:
				if typ != proto.WireBytes {
					return nil, ErrInvalidWireType
				}
				raw, vn, err := proto.ConsumeBytes(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				amt, err := common.FromBytes(raw)
				if err != nil {
					return nil, err
				}
				blk.Amount = amt
			case 11:
				if typ != proto.WireBytes {
					return nil, ErrInvalidWireType
				}
				raw, vn, err := proto.ConsumeBytes(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				zts, err := types.BytesToZTS(raw)
				if err != nil {
					return nil, err
				}
				blk.TokenStandard = zts
				hasZTS = true
			case 12:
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
				blk.FromBlockHash = h
				hasFrom = true
			case 13:
				if typ != proto.WireBytes {
					return nil, ErrInvalidWireType
				}
				raw, vn, err := proto.ConsumeBytes(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				if task.depth >= MaxDescendantDepth {
					return nil, ErrMaxDescendantDepth
				}
				childRaws = append(childRaws, raw)
			case 14:
				if typ != proto.WireBytes {
					return nil, ErrInvalidWireType
				}
				raw, vn, err := proto.ConsumeBytes(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				blk.Data = append([]byte(nil), raw...)
			case 15:
				if typ != proto.WireVarint {
					return nil, ErrInvalidWireType
				}
				v, vn, err := proto.ConsumeVarint(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				blk.FusedPlasma = v
			case 17:
				if typ != proto.WireVarint {
					return nil, ErrInvalidWireType
				}
				v, vn, err := proto.ConsumeVarint(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				blk.Difficulty = v
			case 18:
				if typ != proto.WireBytes {
					return nil, ErrInvalidWireType
				}
				raw, vn, err := proto.ConsumeBytes(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				nonce, err := DeserializeNonce(raw)
				if err != nil {
					return nil, err
				}
				blk.Nonce = nonce
				hasNonce = true
			case 19:
				if typ != proto.WireVarint {
					return nil, ErrInvalidWireType
				}
				v, vn, err := proto.ConsumeVarint(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				blk.BasePlasma = v
			case 20:
				if typ != proto.WireVarint {
					return nil, ErrInvalidWireType
				}
				v, vn, err := proto.ConsumeVarint(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				blk.TotalPlasma = v
			case 21:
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
				blk.ChangesHash = h
				hasChanges = true
			case 22:
				if typ != proto.WireBytes {
					return nil, ErrInvalidWireType
				}
				raw, vn, err := proto.ConsumeBytes(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				blk.PublicKey = append([]byte(nil), raw...)
			case 23:
				if typ != proto.WireBytes {
					return nil, ErrInvalidWireType
				}
				raw, vn, err := proto.ConsumeBytes(b[pos:])
				if err != nil {
					return nil, err
				}
				pos += vn
				blk.Signature = append([]byte(nil), raw...)
			default:
				sn, err := proto.SkipField(b[pos:], num, typ)
				if err != nil {
					return nil, err
				}
				pos += sn
			}
		}

		if !hasHash || !hasPrev || !hasMA || !hasAddr || !hasTo || !hasZTS || !hasFrom || !hasNonce || !hasChanges {
			return nil, ErrInvalidAccountBlock
		}

		if len(childRaws) > 0 {
			blk.DescendantBlocks = make([]*AccountBlock, len(childRaws))
			for i := len(childRaws) - 1; i >= 0; i-- {
				stack = append(stack, decTask{
					raw:      childRaws[i],
					depth:    task.depth + 1,
					parent:   blk,
					childIdx: i,
				})
			}
		}

		if task.parent == nil {
			root = blk
		} else {
			task.parent.DescendantBlocks[task.childIdx] = blk
		}
	}

	return root, nil
}
