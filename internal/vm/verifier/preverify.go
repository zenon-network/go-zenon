package verifier

import (
	"bytes"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// PreverifyFlags is a bitmask recording which stateless cryptographic checks
// were pre-computed in Stage 2 parallel pre-verification (spec/02 §4.2).
type PreverifyFlags uint8

const (
	// PreverifyHash indicates ComputeHash() == Hash was evaluated.
	PreverifyHash PreverifyFlags = 1 << iota
	// PreverifySig indicates Ed25519 signature verification over Hash was evaluated.
	PreverifySig
	// PreverifyPoW indicates CheckPoWNonce (for 0 < Difficulty < 2^63) was evaluated.
	PreverifyPoW
)

// PreverifiedBlock caches Stage-2 stateless cryptographic verdicts bound to an
// exact *nom.AccountBlock pointer and immutable snapshots of every input each
// verdict depends on (the full ComputeHash preimage fields, PublicKey and
// Signature, and the PoW fields), so Stage-4 sequential verification skips
// redundant SHA3-256, Ed25519, and PoW math while preserving exact
// spec/05 §3.1–§3.2 error precedence and preventing cache poisoning via
// copies or in-place mutations.
//
// The snapshots catch changes made between calls, not during one. While
// PreverifyAccountBlock runs, and while any verification call that consults
// this PreverifiedBlock runs, callers must keep the block, the slices it
// references (Data, PublicKey, Signature, DescendantBlocks), and each
// descendant block (its Hash in particular) unchanged. A concurrent write
// during either call is a data race, and the cached verdict may then
// describe bytes other than the ones being verified.
type PreverifiedBlock struct {
	Block     *nom.AccountBlock
	BlockHash types.Hash
	ValidMask PreverifyFlags
	HashOK    bool
	SigOK     bool
	PoWOK     bool

	// hashSnap is set only by PreverifyAccountBlock alongside PreverifyHash;
	// a PreverifiedBlock built any other way never reuses HashOK.
	hashSnap     *accountBlockHashSnapshot
	pubKeySnap   []byte
	sigSnap      []byte
	addrSnap     types.Address
	prevHashSnap types.Hash
	diffSnap     uint64
	nonceSnap    nom.Nonce
}

// accountBlockHashInputs holds the fixed-width AccountBlock fields that enter
// the ComputeHash preimage (spec/03 §2.3). It is comparable, so matchesHash
// checks all of them with a single ==.
type accountBlockHashInputs struct {
	version              uint64
	chainIdentifier      uint64
	blockType            uint64
	previousHash         types.Hash
	height               uint64
	momentumAcknowledged types.HashHeight
	address              types.Address
	toAddress            types.Address
	amount               common.Uint256
	tokenStandard        types.ZenonTokenStandard
	fromBlockHash        types.Hash
	fusedPlasma          uint64
	difficulty           uint64
	nonce                nom.Nonce
}

func accountBlockHashInputsOf(block *nom.AccountBlock) accountBlockHashInputs {
	return accountBlockHashInputs{
		version:              block.Version,
		chainIdentifier:      block.ChainIdentifier,
		blockType:            block.BlockType,
		previousHash:         block.PreviousHash,
		height:               block.Height,
		momentumAcknowledged: block.MomentumAcknowledged,
		address:              block.Address,
		toAddress:            block.ToAddress,
		amount:               block.Amount,
		tokenStandard:        block.TokenStandard,
		fromBlockHash:        block.FromBlockHash,
		fusedPlasma:          block.FusedPlasma,
		difficulty:           block.Difficulty,
		nonce:                block.Nonce,
	}
}

// accountBlockHashSnapshot is a deep copy of every AccountBlock field that
// enters ComputeHash, taken when HashOK was computed. If a hashed field is
// later changed in place without a matching Hash update, matchesHash misses
// and verification recomputes the hash instead of trusting a stale verdict.
//
// Hash is bound separately through PreverifiedBlock.BlockHash. BasePlasma,
// TotalPlasma, ChangesHash, PublicKey, and Signature are not in the preimage
// and cannot change the ComputeHash result, so they are not captured here.
type accountBlockHashSnapshot struct {
	fixed accountBlockHashInputs
	// descendantHashes records DescendantBlocks exactly as ComputeHash reads
	// them: one Hash per element, in order, with a nil element recorded as
	// types.ZeroHash.
	descendantHashes []types.Hash
	// data is a private copy of Data. ComputeHash hashes nil and empty Data
	// identically, and bytes.Equal treats them as equal too.
	data []byte
}

func newAccountBlockHashSnapshot(block *nom.AccountBlock) *accountBlockHashSnapshot {
	s := &accountBlockHashSnapshot{
		fixed: accountBlockHashInputsOf(block),
		data:  bytes.Clone(block.Data),
	}
	if len(block.DescendantBlocks) > 0 {
		s.descendantHashes = make([]types.Hash, len(block.DescendantBlocks))
		for i, d := range block.DescendantBlocks {
			if d != nil {
				s.descendantHashes[i] = d.Hash
			}
		}
	}
	return s
}

func (s *accountBlockHashSnapshot) matches(block *nom.AccountBlock) bool {
	if s == nil || block == nil {
		return false
	}
	if s.fixed != accountBlockHashInputsOf(block) {
		return false
	}
	if len(s.descendantHashes) != len(block.DescendantBlocks) {
		return false
	}
	for i, d := range block.DescendantBlocks {
		var h types.Hash
		if d != nil {
			h = d.Hash
		}
		if h != s.descendantHashes[i] {
			return false
		}
	}
	return bytes.Equal(s.data, block.Data)
}

func (pv *PreverifiedBlock) matchesHash(block *nom.AccountBlock) bool {
	return pv != nil && block != nil &&
		pv.Block == block &&
		pv.BlockHash == block.Hash &&
		pv.ValidMask&PreverifyHash != 0 &&
		pv.hashSnap.matches(block)
}

func (pv *PreverifiedBlock) matchesSig(block *nom.AccountBlock) bool {
	return pv != nil && block != nil &&
		pv.Block == block &&
		pv.BlockHash == block.Hash &&
		pv.ValidMask&PreverifySig != 0 &&
		bytes.Equal(pv.pubKeySnap, block.PublicKey) &&
		bytes.Equal(pv.sigSnap, block.Signature)
}

func (pv *PreverifiedBlock) matchesPoW(block *nom.AccountBlock) bool {
	return pv != nil && block != nil &&
		pv.Block == block &&
		pv.BlockHash == block.Hash &&
		pv.ValidMask&PreverifyPoW != 0 &&
		pv.addrSnap == block.Address &&
		pv.prevHashSnap == block.PreviousHash &&
		pv.diffSnap == block.Difficulty &&
		pv.nonceSnap == block.Nonce
}

// PreverifyAccountBlock computes stateless hash, Ed25519 signature, and
// standard unsigned PoW verdicts for block completely outside DB locks
// (spec/02 §4.2). Safe to run concurrently across GOMAXPROCS workers.
//
// The caller must keep block, the slices it references (Data, PublicKey,
// Signature, DescendantBlocks), and each descendant block (its Hash in
// particular) unchanged for the duration of this call, and again for the
// duration of each verification call that consults the result. The hash
// snapshot and the verdicts are read from block at slightly different times,
// so a write during this call can leave them disagreeing; a write during a
// verification call can change the block after its inputs were matched
// against the snapshot. Changes made between calls are safe: they make the
// matching check miss, and verification recomputes the affected verdict.
func PreverifyAccountBlock(block *nom.AccountBlock) *PreverifiedBlock {
	if block == nil {
		return nil
	}
	pv := &PreverifiedBlock{
		Block:        block,
		BlockHash:    block.Hash,
		pubKeySnap:   append([]byte(nil), block.PublicKey...),
		sigSnap:      append([]byte(nil), block.Signature...),
		addrSnap:     block.Address,
		prevHashSnap: block.PreviousHash,
		diffSnap:     block.Difficulty,
		nonceSnap:    block.Nonce,
	}
	if block.Hash != types.ZeroHash {
		pv.hashSnap = newAccountBlockHashSnapshot(block)
		pv.HashOK = block.ComputeHash() == block.Hash
		pv.ValidMask |= PreverifyHash
	}
	if !types.IsEmbeddedAddress(block.Address) && len(block.PublicKey) > 0 && len(block.Signature) > 0 {
		pv.SigOK = len(block.PublicKey) == 32 && crypto.VerifyEd25519(block.PublicKey, block.Hash[:], block.Signature)
		pv.ValidMask |= PreverifySig
	}
	if !types.IsEmbeddedAddress(block.Address) && block.Difficulty > 0 && block.Difficulty < (uint64(1)<<63) {
		pv.PoWOK = pow.CheckPoWNonce(block)
		pv.ValidMask |= PreverifyPoW
	}
	return pv
}
