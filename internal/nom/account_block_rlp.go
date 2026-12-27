package nom

import (
	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func rlpUint64Size(v uint64) uint64 {
	if v < 0x80 {
		return 1
	}
	n := uint64(1)
	for v >>= 8; v != 0; v >>= 8 {
		n++
	}
	return 1 + n
}

func rlpUint256Size(v common.Uint256) uint64 {
	if v.IsZero() {
		return 1
	}
	bl := v.BitLen()
	if bl < 8 {
		return 1
	}
	return 1 + uint64((bl+7)/8)
}

// EncodeRLP encodes ab into Zenon's canonical 22-element RLP list in O(N)
// linear time using 2-pass sizing + single-buffer iterative streaming up to
// MaxDescendantDepth (10,000) (spec/03 §3.2).
func (ab *AccountBlock) EncodeRLP() ([]byte, error) {
	nodes, err := flattenAccountBlockBFS(ab)
	if err != nil {
		return nil, err
	}

	// Pass 1 (bottom-up): compute exact payload, descendant-list, and total RLP sizes.
	payloadLen := make([]uint64, len(nodes))
	descLen := make([]uint64, len(nodes))
	encodedLen := make([]uint64, len(nodes))
	for i := len(nodes) - 1; i >= 0; i-- {
		node := nodes[i]
		b := node.blk
		var dLen uint64
		for c := 0; c < node.numChild; c++ {
			dLen += encodedLen[node.firstChild+c]
		}
		descLen[i] = dLen

		// Fixed-size elements: Hash(33) + PreviousHash(33) + Address(21) + ToAddress(21) +
		// TokenStandard(11) + FromBlockHash(33) + Nonce(10) + ChangesHash(33) = 195.
		p := uint64(195)
		p += rlpUint64Size(b.Version)
		p += rlpUint64Size(b.ChainIdentifier)
		p += rlpUint64Size(b.BlockType)
		p += rlpUint64Size(b.Height)
		p += rlp.ListSize(33 + rlpUint64Size(b.MomentumAcknowledged.Height))
		p += rlpUint256Size(b.Amount)
		p += rlp.ListSize(dLen)
		p += uint64(rlp.BytesSize(b.Data))
		p += rlpUint64Size(b.FusedPlasma)
		p += rlpUint64Size(b.Difficulty)
		p += rlpUint64Size(b.BasePlasma)
		p += rlpUint64Size(b.TotalPlasma)
		p += uint64(rlp.BytesSize(b.PublicKey))
		p += uint64(rlp.BytesSize(b.Signature))

		payloadLen[i] = p
		encodedLen[i] = rlp.ListSize(p)
	}

	// Pass 2 (top-down pre-order): stream directly into one pre-allocated buffer.
	type emitFrame struct {
		nodeIdx   int
		nextChild int
	}
	out := make([]byte, 0, encodedLen[0])
	stack := []emitFrame{{nodeIdx: 0, nextChild: 0}}

	for len(stack) > 0 {
		topIdx := len(stack) - 1
		f := &stack[topIdx]
		node := nodes[f.nodeIdx]
		b := node.blk

		if f.nextChild == 0 {
			out = rlp.AppendListHeader(out, payloadLen[f.nodeIdx])
			out = rlp.AppendUint64(out, b.Version)
			out = rlp.AppendUint64(out, b.ChainIdentifier)
			out = rlp.AppendUint64(out, b.BlockType)
			out = rlp.AppendBytes(out, b.Hash[:])
			out = rlp.AppendBytes(out, b.PreviousHash[:])
			out = rlp.AppendUint64(out, b.Height)
			out = AppendHashHeightRLP(out, b.MomentumAcknowledged)
			out = rlp.AppendBytes(out, b.Address[:])
			out = rlp.AppendBytes(out, b.ToAddress[:])
			out = rlp.AppendUint256(out, b.Amount)
			out = rlp.AppendBytes(out, b.TokenStandard[:])
			out = rlp.AppendBytes(out, b.FromBlockHash[:])
			out = rlp.AppendListHeader(out, descLen[f.nodeIdx])
		}

		if f.nextChild < node.numChild {
			childIdx := node.firstChild + f.nextChild
			f.nextChild++
			stack = append(stack, emitFrame{nodeIdx: childIdx, nextChild: 0})
			continue
		}

		out = rlp.AppendBytes(out, b.Data)
		out = rlp.AppendUint64(out, b.FusedPlasma)
		out = rlp.AppendUint64(out, b.Difficulty)
		out = b.Nonce.AppendRLP(out)
		out = rlp.AppendUint64(out, b.BasePlasma)
		out = rlp.AppendUint64(out, b.TotalPlasma)
		out = rlp.AppendBytes(out, b.ChangesHash[:])
		out = rlp.AppendBytes(out, b.PublicKey)
		out = rlp.AppendBytes(out, b.Signature)
		stack = stack[:topIdx]
	}

	return out, nil
}

// DecodeAccountBlockRLP decodes a standalone canonical 22-element RLP AccountBlock
// iteratively up to MaxDescendantDepth (10,000), rejecting trailing bytes,
// non-canonical RLP, and Amount >= 2^255.
func DecodeAccountBlockRLP(b []byte) (*AccountBlock, error) {
	blk, rest, err := decodeAccountBlockRLPStream(b)
	if err != nil {
		return nil, err
	}
	if len(rest) != 0 {
		return nil, rlp.ErrTrailingBytes
	}
	return blk, nil
}

// decodeAccountBlockRLPStream decodes one AccountBlock tree from the front of b
// and returns the bytes that follow it.
//
// DescendantBlocks are decoded lazily, one child at a time in depth-first wire
// order, the way go-zenon's reflect RLP decoder fills the slice (LUP-166, #32).
// Each ancestor whose descendant list is not finished keeps one descFrame
// holding the unsplit remainder of that list. A child is split off only when
// it is about to be decoded and is appended to its parent only after all 22 of
// its own fields have decoded. So:
//   - pending traversal state is bounded by tree depth, not by sibling
//     count: the stack holds at most one descFrame per unfinished level (at
//     most MaxDescendantDepth frames), and each frame's rest aliases b;
//   - a sibling that has not been reached yet costs no allocation: no slice
//     entry, frame or block exists for a child before it is decoded, so a
//     list of N malformed children (e.g. N bytes of 0xc0) fails on the first
//     one after the same allocation as a list of one;
//   - allocation is made only for blocks that decode: the AccountBlock, its
//     slot in the parent's DescendantBlocks, and copies of its Data,
//     PublicKey and Signature. The copied bytes come from disjoint regions
//     of b, so together they never exceed len(b), and each decoded block's
//     own fields take more than 200 bytes of b, so the block count is
//     bounded by the input size too;
//   - the accept set and every decoded value equal the earlier eager
//     decoder's. Only which error is reported can differ when an input has
//     several defects: a framing error in a later sibling is now found after
//     the parent's trailing fields and the earlier siblings, not before them.
func decodeAccountBlockRLPStream(b []byte) (*AccountBlock, []byte, error) {
	rootContent, topRest, err := rlp.SplitList(b)
	if err != nil {
		return nil, nil, err
	}

	type descFrame struct {
		blk   *AccountBlock // parent whose DescendantBlocks are being filled
		rest  []byte        // undecoded remainder of blk's DescendantBlocks payload
		depth int           // blk's depth (root = 0)
	}

	var (
		root    *AccountBlock
		stack   []descFrame
		content = rootContent // payload of the block decoded next
		depth   = 0           // its depth
		parent  *AccountBlock // its parent; nil for the root
	)

	for {
		blk := &AccountBlock{}
		rem := content
		var raw []byte

		if blk.Version, rem, err = rlp.DecodeUint64(rem); err != nil {
			return nil, nil, err
		}
		if blk.ChainIdentifier, rem, err = rlp.DecodeUint64(rem); err != nil {
			return nil, nil, err
		}
		if blk.BlockType, rem, err = rlp.DecodeUint64(rem); err != nil {
			return nil, nil, err
		}
		if raw, rem, err = rlp.SplitString(rem); err != nil {
			return nil, nil, err
		}
		if blk.Hash, err = types.BytesToHash(raw); err != nil {
			return nil, nil, ErrInvalidAccountBlockRLP
		}
		if raw, rem, err = rlp.SplitString(rem); err != nil {
			return nil, nil, err
		}
		if blk.PreviousHash, err = types.BytesToHash(raw); err != nil {
			return nil, nil, ErrInvalidAccountBlockRLP
		}
		if blk.Height, rem, err = rlp.DecodeUint64(rem); err != nil {
			return nil, nil, err
		}
		if blk.MomentumAcknowledged, rem, err = DecodeHashHeightRLP(rem); err != nil {
			return nil, nil, err
		}
		if raw, rem, err = rlp.SplitString(rem); err != nil {
			return nil, nil, err
		}
		if blk.Address, err = types.BytesToAddress(raw); err != nil {
			return nil, nil, ErrInvalidAccountBlockRLP
		}
		if raw, rem, err = rlp.SplitString(rem); err != nil {
			return nil, nil, err
		}
		if blk.ToAddress, err = types.BytesToAddress(raw); err != nil {
			return nil, nil, ErrInvalidAccountBlockRLP
		}
		if blk.Amount, rem, err = rlp.DecodeUint256(rem); err != nil {
			return nil, nil, err
		}
		if raw, rem, err = rlp.SplitString(rem); err != nil {
			return nil, nil, err
		}
		if blk.TokenStandard, err = types.BytesToZTS(raw); err != nil {
			return nil, nil, ErrInvalidAccountBlockRLP
		}
		if raw, rem, err = rlp.SplitString(rem); err != nil {
			return nil, nil, err
		}
		if blk.FromBlockHash, err = types.BytesToHash(raw); err != nil {
			return nil, nil, ErrInvalidAccountBlockRLP
		}

		// DescendantBlocks list.
		descList, remAfterDesc, err := rlp.SplitList(rem)
		if err != nil {
			return nil, nil, err
		}
		rem = remAfterDesc
		if len(descList) > 0 && depth >= MaxDescendantDepth {
			return nil, nil, ErrMaxDescendantDepth
		}

		if raw, rem, err = rlp.SplitString(rem); err != nil {
			return nil, nil, err
		}
		// Data, PublicKey and Signature are copied so the block does not pin
		// b. Each copy is exactly as long as the field's bytes in b, so the
		// copies are bounded by the input size, not by any declared count.
		blk.Data = cloneRLPBytes(raw)
		if blk.FusedPlasma, rem, err = rlp.DecodeUint64(rem); err != nil {
			return nil, nil, err
		}
		if blk.Difficulty, rem, err = rlp.DecodeUint64(rem); err != nil {
			return nil, nil, err
		}
		if blk.Nonce, rem, err = DecodeNonceRLP(rem); err != nil {
			return nil, nil, err
		}
		if blk.BasePlasma, rem, err = rlp.DecodeUint64(rem); err != nil {
			return nil, nil, err
		}
		if blk.TotalPlasma, rem, err = rlp.DecodeUint64(rem); err != nil {
			return nil, nil, err
		}
		if raw, rem, err = rlp.SplitString(rem); err != nil {
			return nil, nil, err
		}
		if blk.ChangesHash, err = types.BytesToHash(raw); err != nil {
			return nil, nil, ErrInvalidAccountBlockRLP
		}
		if raw, rem, err = rlp.SplitString(rem); err != nil {
			return nil, nil, err
		}
		blk.PublicKey = cloneRLPBytes(raw)
		if raw, rem, err = rlp.SplitString(rem); err != nil {
			return nil, nil, err
		}
		blk.Signature = cloneRLPBytes(raw)
		if len(rem) != 0 {
			return nil, nil, ErrInvalidAccountBlockRLP
		}

		if parent == nil {
			root = blk
		} else {
			parent.DescendantBlocks = append(parent.DescendantBlocks, blk)
		}
		if len(descList) > 0 {
			stack = append(stack, descFrame{blk: blk, rest: descList, depth: depth})
		}

		// Move to the next undecoded child of the deepest unfinished ancestor.
		for len(stack) > 0 && len(stack[len(stack)-1].rest) == 0 {
			stack = stack[:len(stack)-1]
		}
		if len(stack) == 0 {
			break
		}
		top := &stack[len(stack)-1]
		childContent, nextDesc, err := rlp.SplitList(top.rest)
		if err != nil {
			return nil, nil, err
		}
		top.rest = nextDesc
		content, depth, parent = childContent, top.depth+1, top.blk
	}

	return root, topRest, nil
}
