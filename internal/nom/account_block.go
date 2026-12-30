package nom

import (
	"bytes"
	"encoding/binary"
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// AccountBlock block type constants (spec/03 §3.1.2, spec/05 §3.1).
const (
	BlockTypeGenesisReceive  uint64 = 1
	BlockTypeUserSend        uint64 = 2
	BlockTypeUserReceive     uint64 = 3
	BlockTypeContractSend    uint64 = 4
	BlockTypeContractReceive uint64 = 5

	// MaxDescendantDepth is the maximum allowed nesting depth of DescendantBlocks (spec/02 §7, spec/03 §3.1.2).
	MaxDescendantDepth = 10_000

	accountBlockHashPreimageSize = 306
)

// AccountBlock codec sentinel errors.
var (
	ErrNilAccountBlock        = errors.New("nom: nil account block")
	ErrMaxDescendantDepth     = errors.New("nom: descendant block depth exceeds 10000")
	ErrInvalidAccountBlock    = errors.New("nom: invalid account block encoding")
	ErrInvalidAccountBlockRLP = errors.New("nom: invalid account block RLP list")
)

// AccountBlock represents a transaction on an account chain.
type AccountBlock struct {
	Version              uint64
	ChainIdentifier      uint64
	BlockType            uint64
	Hash                 types.Hash
	PreviousHash         types.Hash
	Height               uint64
	MomentumAcknowledged types.HashHeight
	Address              types.Address
	ToAddress            types.Address
	Amount               common.Uint256
	TokenStandard        types.ZenonTokenStandard
	FromBlockHash        types.Hash
	DescendantBlocks     []*AccountBlock
	Data                 []byte
	FusedPlasma          uint64
	Difficulty           uint64
	Nonce                Nonce
	BasePlasma           uint64
	TotalPlasma          uint64
	ChangesHash          types.Hash
	PublicKey            []byte
	Signature            []byte
}

// IsSendBlockType reports whether blockType is UserSend (2) or ContractSend (4).
func IsSendBlockType(blockType uint64) bool {
	return blockType == BlockTypeUserSend || blockType == BlockTypeContractSend
}

// IsReceiveBlockType reports whether blockType is GenesisReceive (1), UserReceive (3), or ContractReceive (5).
func IsReceiveBlockType(blockType uint64) bool {
	return blockType == BlockTypeGenesisReceive || blockType == BlockTypeUserReceive || blockType == BlockTypeContractReceive
}

// IsSendBlock reports whether ab is a send block (UserSend or ContractSend).
func (ab *AccountBlock) IsSendBlock() bool {
	return ab != nil && IsSendBlockType(ab.BlockType)
}

// IsReceiveBlock reports whether ab is a receive block (GenesisReceive, UserReceive, or ContractReceive).
func (ab *AccountBlock) IsReceiveBlock() bool {
	return ab != nil && IsReceiveBlockType(ab.BlockType)
}

// Header returns the AccountHeader (Address, Height, Hash) for ab.
func (ab *AccountBlock) Header() types.AccountHeader {
	if ab == nil {
		return types.AccountHeader{}
	}
	return types.AccountHeader{
		Address: ab.Address,
		HashHeight: types.HashHeight{
			Hash:   ab.Hash,
			Height: ab.Height,
		},
	}
}

// Identifier returns the (Hash, Height) identifier of ab.
func (ab *AccountBlock) Identifier() types.HashHeight {
	if ab == nil {
		return types.ZeroHashHeight
	}
	return types.HashHeight{Hash: ab.Hash, Height: ab.Height}
}

// Previous returns the (PreviousHash, Height-1) identifier of ab's parent (clamped at 0 if Height == 0).
func (ab *AccountBlock) Previous() types.HashHeight {
	if ab == nil {
		return types.ZeroHashHeight
	}
	if ab.Height == 0 {
		return types.HashHeight{Hash: ab.PreviousHash, Height: 0}
	}
	return types.HashHeight{Hash: ab.PreviousHash, Height: ab.Height - 1}
}

// ComputeHash computes the canonical FIPS-202 SHA3-256 hash over the exact
// 306-byte fixed preimage (spec/03 §2.3) directly on the stack with 0 allocs/op.
// When DescendantBlocks is empty, the descendant digest is SHA3-256("") = a7ffc6f8...,
// NOT ZeroHash. BasePlasma, TotalPlasma, ChangesHash, PublicKey, and Signature are excluded.
func (ab *AccountBlock) ComputeHash() types.Hash {
	if ab == nil {
		return types.ZeroHash
	}
	var descSponge crypto.KeccakSponge
	for _, d := range ab.DescendantBlocks {
		if d != nil {
			_, _ = descSponge.Write(d.Hash[:])
		} else {
			_, _ = descSponge.Write(types.ZeroHash[:])
		}
	}
	descHash := descSponge.CloneSum()

	var dataSponge crypto.KeccakSponge
	_, _ = dataSponge.Write(ab.Data)
	dataHash := dataSponge.CloneSum()

	amt32 := ab.Amount.ToBytes32()
	maBytes := ab.MomentumAcknowledged.Bytes()

	var preimage [accountBlockHashPreimageSize]byte
	binary.BigEndian.PutUint64(preimage[0:8], ab.Version)
	binary.BigEndian.PutUint64(preimage[8:16], ab.ChainIdentifier)
	binary.BigEndian.PutUint64(preimage[16:24], ab.BlockType)
	copy(preimage[24:56], ab.PreviousHash[:])
	binary.BigEndian.PutUint64(preimage[56:64], ab.Height)
	copy(preimage[64:104], maBytes[:])
	copy(preimage[104:124], ab.Address[:])
	copy(preimage[124:144], ab.ToAddress[:])
	copy(preimage[144:176], amt32[:])
	copy(preimage[176:186], ab.TokenStandard[:])
	copy(preimage[186:218], ab.FromBlockHash[:])
	copy(preimage[218:250], descHash[:])
	copy(preimage[250:282], dataHash[:])
	binary.BigEndian.PutUint64(preimage[282:290], ab.FusedPlasma)
	binary.BigEndian.PutUint64(preimage[290:298], ab.Difficulty)
	copy(preimage[298:306], ab.Nonce.Data[:])

	var s crypto.KeccakSponge
	_, _ = s.Write(preimage[:])
	return types.Hash(s.CloneSum())
}

func cloneBytesPreserveNil(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

// cloneRLPBytes copies RLP byte-string payloads into a fresh non-nil slice
// (preserving canonical RLP decode semantics where 0x80 decodes to []byte{}).
func cloneRLPBytes(b []byte) []byte {
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

// Copy returns a deep copy of ab using an iterative explicit heap stack (zero
// recursion, safe up to arbitrary depth including MaxDescendantDepth = 10,000).
func (ab *AccountBlock) Copy() *AccountBlock {
	if ab == nil {
		return nil
	}
	type copyPair struct {
		src *AccountBlock
		dst *AccountBlock
	}
	cloneShallow := func(src *AccountBlock) *AccountBlock {
		c := *src
		c.Data = cloneBytesPreserveNil(src.Data)
		c.PublicKey = cloneBytesPreserveNil(src.PublicKey)
		c.Signature = cloneBytesPreserveNil(src.Signature)
		if src.DescendantBlocks != nil {
			c.DescendantBlocks = make([]*AccountBlock, len(src.DescendantBlocks))
		} else {
			c.DescendantBlocks = nil
		}
		return &c
	}

	root := cloneShallow(ab)
	stack := []copyPair{{src: ab, dst: root}}
	for len(stack) > 0 {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for i, child := range top.src.DescendantBlocks {
			if child == nil {
				continue
			}
			childCopy := cloneShallow(child)
			top.dst.DescendantBlocks[i] = childCopy
			if len(child.DescendantBlocks) > 0 {
				stack = append(stack, copyPair{src: child, dst: childCopy})
			}
		}
	}
	return root
}

// EqualBytes compares all 22 serialized fields of ab and other iteratively
// (zero recursion, safe at depth 10,000).
func (ab *AccountBlock) EqualBytes(other *AccountBlock) bool {
	type eqPair struct {
		a *AccountBlock
		b *AccountBlock
	}
	stack := []eqPair{{a: ab, b: other}}
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if p.a == p.b {
			continue
		}
		if p.a == nil || p.b == nil {
			return false
		}
		a, b := p.a, p.b
		if a.Version != b.Version ||
			a.ChainIdentifier != b.ChainIdentifier ||
			a.BlockType != b.BlockType ||
			a.Hash != b.Hash ||
			a.PreviousHash != b.PreviousHash ||
			a.Height != b.Height ||
			a.MomentumAcknowledged != b.MomentumAcknowledged ||
			a.Address != b.Address ||
			a.ToAddress != b.ToAddress ||
			a.Amount != b.Amount ||
			a.TokenStandard != b.TokenStandard ||
			a.FromBlockHash != b.FromBlockHash ||
			!bytes.Equal(a.Data, b.Data) ||
			a.FusedPlasma != b.FusedPlasma ||
			a.Difficulty != b.Difficulty ||
			a.Nonce != b.Nonce ||
			a.BasePlasma != b.BasePlasma ||
			a.TotalPlasma != b.TotalPlasma ||
			a.ChangesHash != b.ChangesHash ||
			!bytes.Equal(a.PublicKey, b.PublicKey) ||
			!bytes.Equal(a.Signature, b.Signature) ||
			len(a.DescendantBlocks) != len(b.DescendantBlocks) {
			return false
		}
		for i := range a.DescendantBlocks {
			stack = append(stack, eqPair{a: a.DescendantBlocks[i], b: b.DescendantBlocks[i]})
		}
	}
	return true
}

// bfsNode stores a flattened tree node for iterative bottom-up serialization.
type bfsNode struct {
	blk        *AccountBlock
	depth      int
	firstChild int
	numChild   int
}

func flattenAccountBlockBFS(root *AccountBlock) ([]bfsNode, error) {
	if root == nil {
		return nil, ErrNilAccountBlock
	}
	nodes := []bfsNode{{blk: root, depth: 0}}
	for q := 0; q < len(nodes); q++ {
		cur := nodes[q]
		if len(cur.blk.DescendantBlocks) == 0 {
			continue
		}
		if cur.depth >= MaxDescendantDepth {
			return nil, ErrMaxDescendantDepth
		}
		nodes[q].firstChild = len(nodes)
		count := 0
		for _, child := range cur.blk.DescendantBlocks {
			if child == nil {
				return nil, ErrNilAccountBlock
			}
			nodes = append(nodes, bfsNode{blk: child, depth: cur.depth + 1})
			count++
		}
		nodes[q].numChild = count
	}
	return nodes, nil
}
