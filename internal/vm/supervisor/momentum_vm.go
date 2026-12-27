package supervisor

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// ApplyMomentumOptions controls header, block, ChangesHash, and consensus seal
// verification during MomentumVM.ApplyMomentum.
type ApplyMomentumOptions struct {
	// NowUnix is the local wall-clock Unix timestamp (seconds) passed to
	// verifier.VerifyMomentum when !SkipHeaderVerify and NowUnix > 0.
	NowUnix uint64
	// SealVerifier validates the momentum hash, Ed25519 signature and producer
	// / consensus seal via verifier.VerifyMomentumTransaction after ChangesHash
	// matches. When nil, ApplyMomentum performs NONE of those checks: that is
	// correct only for callers that build or re-execute momentums they already
	// trust (Pillar candidate synthesis with BuildChangesHash, ReorgManager
	// canonical restore). Every import of peer-supplied momentums goes through
	// pipeline.New / protocol.NewReorgManager, which unconditionally refuse a
	// nil or typed-nil SealVerifier.
	SealVerifier engine.SealVerifier
	// StoreLoader resolves historical canonical MomentumStores when ChainCache is nil.
	StoreLoader verifier.MomentumStoreLoader
	// Preverified carries optional Stage-2 stateless crypto verdicts.
	Preverified *verifier.PreverifiedMomentum
	// SkipHeaderVerify skips verifier.VerifyMomentum (e.g. caller already ran it).
	SkipHeaderVerify bool
	// SkipBlockVerify skips verifier.VerifyAccountBlock / VerifyAccountBlockTransaction
	// for individual blocks in detailed.AccountBlocks.
	SkipBlockVerify bool
	// BuildChangesHash writes the computed Momentum.ChangesHash onto the returned
	// transaction's Momentum copy instead of rejecting a mismatch against
	// detailed.Momentum.ChangesHash (used by Pillar candidate synthesis).
	BuildChangesHash bool
}

// MomentumVM executes a DetailedMomentum deterministically on top of its parent
// MomentumStore, replaying every confirmed AccountBlock's stored patch (INCLUDING
// per-account SetFrontier keys [0x00/0x01/0x02]) under [0x03]||addr||...,
// updating [0x04] mailboxes & embedded FIFO sequencers, [0x05] confirmation
// heights, [0x08] 32-byte ZNN balance mirrors, and [0x09] AccountHeaderProto,
// and computing/verifying canonical Momentum.ChangesHash (EXCLUDING the
// momentum's own top-level [0x00/0x01/0x02]; spec/03 §4.1–4.2, spec/04 §3.1).
type MomentumVM struct {
	supervisor *Supervisor
}

// NewMomentumVM constructs a stateless MomentumVM backed by sup (defaulting to
// NewSupervisor(SupervisorConfig{}) if sup is nil).
func NewMomentumVM(sup *Supervisor) *MomentumVM {
	if sup == nil {
		sup = NewSupervisor(SupervisorConfig{})
	}
	return &MomentumVM{supervisor: sup}
}

// Supervisor returns the underlying Supervisor.
func (mvm *MomentumVM) Supervisor() *Supervisor { return mvm.supervisor }

// ApplyMomentum executes detailed extending parentStore and returns the
// verified *chain.MomentumTransaction (whose Changes patch is canonical
// MomentumStore.MomentumChanges(), ready for MomentumPool.AddMomentumTransaction).
func (mvm *MomentumVM) ApplyMomentum(
	parentStore *chain.MomentumStore,
	detailed *nom.DetailedMomentum,
	opts ApplyMomentumOptions,
) (*chain.MomentumTransaction, error) {
	if detailed == nil || detailed.Momentum == nil {
		return nil, vmerr.ErrMMissing
	}
	if parentStore == nil {
		return nil, vmerr.InternalError(chain.ErrNilStore)
	}

	params := mvm.supervisor.Params()
	m := detailed.Momentum

	parentVctx := verifier.NewStoreContext(parentStore, nil, nil, params)
	if opts.StoreLoader != nil {
		parentVctx = parentVctx.WithMomentumStoreLoader(opts.StoreLoader)
	}
	if opts.Preverified != nil {
		parentVctx = parentVctx.WithPreverifiedMomentum(opts.Preverified)
	}

	if !opts.SkipHeaderVerify {
		nowUnix := opts.NowUnix
		if nowUnix == 0 {
			nowUnix = uint64(time.Now().Unix())
		}
		if err := verifier.VerifyMomentum(parentVctx, detailed, nowUnix); err != nil {
			return nil, err
		}
	} else {
		// Enforce positional equality AccountBlocks[i].Header() == Content[i]
		// even when header verification was skipped so execution strictly runs
		// in Content order and body/content mismatches return plain non-verdict
		// errors (P4-04).
		if err := verifier.VerifyDetailedContentMatch(detailed); err != nil {
			return nil, err
		}
	}

	// Momentum-level staging overlay over immutable parentStore (pooled; P4-08).
	parentReader := parentStore.KVReader()
	momOverlay := storage.AcquireOverlay(parentReader, nil, nil)
	defer storage.ReleaseOverlay(momOverlay)
	momStore := chain.NewMomentumStoreOverlay(momOverlay, nil, nil)

	// Per-account staging overlays allow multiple contiguous blocks for the same
	// address within the same momentum while keeping global momentum state
	// (mailboxes, confirmations, other accounts, sporks) strictly pinned at parentStore.
	// Lazily acquired from OverlayPool ONLY for addresses appearing > 1 time in this
	// momentum (zero allocations on empty or single-block-per-address momentums; P4-08).
	var perAccountOverlays map[types.Address]*storage.FlatOverlay
	defer func() {
		for _, ov := range perAccountOverlays {
			storage.ReleaseOverlay(ov)
		}
	}()

	contractReceiveRules := vmerr.ContractReceiveRulesActiveWithParams(params, m.Height)
	if err := verifyDetailedAccountBlockCommitments(detailed.AccountBlocks, contractReceiveRules); err != nil {
		return nil, vmerr.UncommittedBodyError(err)
	}

	var addrRemaining map[types.Address]int
	if len(detailed.AccountBlocks) > 1 {
		for _, blk := range detailed.AccountBlocks {
			if blk == nil || blk.BlockType == nom.BlockTypeContractSend {
				continue
			}
			if addrRemaining == nil {
				addrRemaining = make(map[types.Address]int, len(detailed.AccountBlocks))
			}
			addrRemaining[blk.Address]++
		}
	}

	executedBlocks := make([]*nom.AccountBlock, len(detailed.AccountBlocks))

	for i, blk := range detailed.AccountBlocks {
		if blk == nil {
			return nil, vmerr.InternalError(nom.ErrNilAccountBlock)
		}
		if blk.BlockType == nom.BlockTypeContractSend {
			executedBlocks[i] = blk.Copy()
			continue
		}

		// Build per-block verifier context: immutable parentStore for global state,
		// with perAccountOverlays[blk.Address] overlaid ONLY for blk.Address if an
		// earlier block in this same momentum already advanced blk.Address's chain.
		evalStore := parentStore
		if acctOv, exists := perAccountOverlays[blk.Address]; exists {
			evalStore = parentStore.WithAccountOverlay(blk.Address, acctOv)
		}

		blockVctx := parentVctx
		if evalStore != parentStore {
			blockVctx = parentVctx.WithMomentumStore(evalStore)
		}

		applyOpts := ApplyOptions{
			StrictPoW:            false,
			ContractReceiveRules: contractReceiveRules,
			External:             true,
			SkipVerify:           opts.SkipBlockVerify,
			StoreLoader:          opts.StoreLoader,
			MomentumStore:        parentStore,
		}

		tx, err := mvm.supervisor.ApplyBlock(blockVctx, blk, applyOpts)
		if err != nil {
			return nil, vmerr.UncommittedBodyError(err)
		}

		storedAccountPatch, err := buildStoredAccountPatch(tx.Block, tx.Changes)
		if err != nil {
			return nil, vmerr.InternalError(err)
		}

		// Advance perAccountOverlays[blk.Address] ONLY when another block for
		// blk.Address remains in this momentum.
		if addrRemaining != nil {
			rem := addrRemaining[blk.Address] - 1
			addrRemaining[blk.Address] = rem
			if rem > 0 {
				if perAccountOverlays == nil {
					perAccountOverlays = make(map[types.Address]*storage.FlatOverlay)
				}
				acctOv, exists := perAccountOverlays[blk.Address]
				if !exists {
					acctOv = storage.AcquireOverlay(parentStore.GetAccountStore(blk.Address).KVReader(), nil, nil)
					perAccountOverlays[blk.Address] = acctOv
				}
				applyPatchToOverlay(acctOv, storedAccountPatch)
			}
		}

		// Replay storedAccountPatch (including account SetFrontier [0x00/0x01/0x02])
		// into momStore under [0x03]||addr||..., mirror [0x08] 32B ZNN balance,
		// write [0x05] confirmation heights, [0x09] AccountHeaderProto, and update
		// [0x04] mailboxes & embedded FIFO sequencers.
		if err := momStore.ApplyAccountBlockCommit(tx.Block, storedAccountPatch, m.Height); err != nil {
			if errors.Is(err, chain.ErrABFromBlockMissing) {
				return nil, vmerr.UncommittedBodyError(vmerr.ErrABFromBlockMissing)
			}
			return nil, vmerr.InternalError(err)
		}

		executedBlocks[i] = tx.Block
	}

	if m.Version >= params.Config().MomentumVersionV2 && !opts.SkipHeaderVerify {
		maxContentBytes := uint64(params.Config().MaxMomentumContentBytes)
		var totalExecProto uint64
		for _, execBlk := range executedBlocks {
			raw, err := execBlk.SerializeProto()
			if err != nil {
				return nil, vmerr.InternalError(err)
			}
			totalExecProto += uint64(len(raw))
			if totalExecProto > maxContentBytes {
				return nil, vmerr.UncommittedBodyError(vmerr.ErrMContentTooBig)
			}
		}
	}

	// Canonical Momentum.ChangesHash EXCLUDES momentum's own [0x00/0x01/0x02]
	// while INCLUDING all confirmed accounts' [0x03]||addr||[0x00/0x01/0x02] +
	// account state + [0x04] + [0x05] + [0x08] + [0x09] (spec/03 §4.1).
	momChanges := momStore.MomentumChanges()
	computedChangesHash := momChanges.PatchHash()

	outMom := m.Copy()
	if opts.BuildChangesHash {
		outMom.ChangesHash = computedChangesHash
	} else if computedChangesHash != outMom.ChangesHash {
		if len(outMom.Content) > 0 {
			return nil, vmerr.UncommittedBodyError(vmerr.ErrMChangesHashInvalid)
		}
		return nil, vmerr.ErrMChangesHashInvalid
	}

	outTx := &chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{
			Momentum:      outMom,
			AccountBlocks: executedBlocks,
		},
		Changes: momChanges,
	}

	if opts.SealVerifier != nil {
		verifyMom := outMom
		if !opts.BuildChangesHash {
			// Preserve original detailed.Momentum pointer so Stage-2
			// PreverifiedMomentum (pointer-bound to m) hits on MomentumStatic.
			verifyMom = m
		}
		verifyTx := &chain.MomentumTransaction{
			Detailed: &nom.DetailedMomentum{
				Momentum:      verifyMom,
				AccountBlocks: executedBlocks,
			},
			Changes: momChanges,
		}
		if err := verifier.VerifyMomentumTransaction(parentVctx, verifyTx, opts.SealVerifier); err != nil {
			return nil, err
		}
	}

	return outTx, nil
}

// verifyDetailedAccountBlockCommitments validates account-block body
// commitments before executing any block in the momentum (spec/05 §3.2) and
// ensures every standalone BlockTypeContractSend is an embedded block committed
// as a descendant of a hash-verified ContractReceive in the same momentum.
func verifyDetailedAccountBlockCommitments(blocks []*nom.AccountBlock, contractReceiveRules bool) error {
	var parentDescendants map[types.AccountHeader]struct{}
	for _, blk := range blocks {
		if blk == nil {
			return vmerr.InternalError(nom.ErrNilAccountBlock)
		}
		if blk.BlockType == nom.BlockTypeContractSend {
			continue
		}
		if blk.Hash == types.ZeroHash {
			return vmerr.ErrABHashMissing
		}
		if blk.ComputeHash() != blk.Hash {
			return vmerr.ErrABHashInvalid
		}
		if blk.BlockType == nom.BlockTypeContractReceive && len(blk.DescendantBlocks) > 0 {
			for _, d := range blk.DescendantBlocks {
				if d != nil && d.BlockType == nom.BlockTypeContractSend && d.Address == blk.Address {
					if parentDescendants == nil {
						parentDescendants = make(map[types.AccountHeader]struct{})
					}
					parentDescendants[d.Header()] = struct{}{}
				}
			}
		}
	}
	for _, blk := range blocks {
		if blk.BlockType != nom.BlockTypeContractSend {
			continue
		}
		if blk.Hash == types.ZeroHash {
			return vmerr.ErrABHashMissing
		}
		if !types.IsEmbeddedAddress(blk.Address) {
			if blk.ComputeHash() != blk.Hash {
				return vmerr.ErrABHashInvalid
			}
			return vmerr.ErrABTypeInvalidExternal
		}
		if _, ok := parentDescendants[blk.Header()]; !ok {
			if blk.ComputeHash() != blk.Hash {
				return vmerr.ErrABHashInvalid
			}
			return vmerr.ErrABTypeInvalidExternal
		}
		delete(parentDescendants, blk.Header())
		if contractReceiveRules && blk.ComputeHash() != blk.Hash {
			return vmerr.ErrABHashInvalid
		}
	}
	return nil
}

// buildStoredAccountPatch clones changes and appends the 3 SetFrontier Put
// mutations ([0x00], [0x01]||hash, [0x02]||be_u64(h)) for each DescendantBlock
// in slice order and then for block itself (spec/03 §4.1 bullet 3).
func buildStoredAccountPatch(block *nom.AccountBlock, changes *storage.Patch) (*storage.Patch, error) {
	p := storage.NewPatch()
	if changes != nil {
		p = changes.Clone()
	}

	appendSetFrontier := func(b *nom.AccountBlock) error {
		blkBytes, err := b.SerializeProto()
		if err != nil {
			return err
		}
		hhBytes := nom.SerializeHashHeightProto(b.Identifier())

		var hashKey [1 + types.HashSize]byte
		hashKey[0] = chain.PrefixHeightByHash
		copy(hashKey[1:], b.Hash[:])

		var heightVal [8]byte
		binary.BigEndian.PutUint64(heightVal[:], b.Height)

		var heightKey [9]byte
		heightKey[0] = chain.PrefixEntryByHeight
		copy(heightKey[1:9], heightVal[:])

		p.Put([]byte{chain.KeyFrontierIdentifier}, hhBytes)
		p.Put(hashKey[:], heightVal[:])
		p.Put(heightKey[:], blkBytes)
		return nil
	}

	for _, desc := range block.DescendantBlocks {
		if desc == nil {
			return nil, nom.ErrNilAccountBlock
		}
		if err := appendSetFrontier(desc); err != nil {
			return nil, err
		}
	}
	if err := appendSetFrontier(block); err != nil {
		return nil, err
	}
	return p, nil
}

func applyPatchToOverlay(ov *storage.FlatOverlay, patch *storage.Patch) {
	if ov == nil || patch == nil {
		return
	}
	for _, e := range patch.Entries() {
		if e.Deleted {
			ov.Delete(e.Key)
		} else {
			ov.Put(e.Key, e.Value)
		}
	}
}

// -----------------------------------------------------------------------------
// Read-Only MomentumStore KVReader & Per-Account Override Adapter
// -----------------------------------------------------------------------------

// momentumStoreKVReader adapts any read-only *chain.MomentumStore into a
// storage.KVReader covering all logical momentum prefixes [0x00]..[0x09].
type momentumStoreKVReader struct {
	ms *chain.MomentumStore
}

func (r *momentumStoreKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	if r == nil || r.ms == nil || len(key) == 0 {
		return nil, nopCloser{}, storage.ErrNotFound
	}
	switch key[0] {
	case chain.KeyFrontierIdentifier:
		if len(key) != 1 {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		hh, err := r.ms.Identifier()
		if err != nil {
			return nil, nopCloser{}, err
		}
		if hh.Height == 0 {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		return nom.SerializeHashHeightProto(hh), nopCloser{}, nil

	case chain.PrefixHeightByHash:
		if len(key) != 1+types.HashSize {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var h types.Hash
		copy(h[:], key[1:])
		m, err := r.ms.ByHash(h)
		if err != nil {
			return nil, nopCloser{}, err
		}
		if m == nil {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var val [8]byte
		binary.BigEndian.PutUint64(val[:], m.Height)
		return val[:], nopCloser{}, nil

	case chain.PrefixEntryByHeight:
		if len(key) != 9 {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		height := binary.BigEndian.Uint64(key[1:9])
		m, err := r.ms.ByHeight(height)
		if err != nil {
			return nil, nopCloser{}, err
		}
		if m == nil {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		raw, err := m.SerializeProto()
		if err != nil {
			return nil, nopCloser{}, err
		}
		return raw, nopCloser{}, nil

	case chain.PrefixMomentumAccountStore:
		if len(key) <= 1+types.AddressSize {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var addr types.Address
		copy(addr[:], key[1:1+types.AddressSize])
		ar := &accountStoreKVReader{as: r.ms.GetAccountStore(addr)}
		return ar.Get(key[1+types.AddressSize:])

	case chain.PrefixMomentumAccountMailbox:
		if len(key) <= 1+types.AddressSize {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var addr types.Address
		copy(addr[:], key[1:1+types.AddressSize])
		return getMailboxKey(r.ms.GetAccountMailbox(addr), key[1+types.AddressSize:])

	case chain.PrefixMomentumBlockConfHeight:
		if len(key) != 1+types.HashSize {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var h types.Hash
		copy(h[:], key[1:])
		confH, ok, err := r.ms.GetBlockConfirmationHeight(h)
		if err != nil {
			return nil, nopCloser{}, err
		}
		if !ok {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var val [8]byte
		binary.BigEndian.PutUint64(val[:], confH)
		return val[:], nopCloser{}, nil

	case chain.PrefixMomentumZnnBalance:
		if len(key) != 1+types.AddressSize {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var addr types.Address
		copy(addr[:], key[1:])
		bal, err := r.ms.GetZnnBalance(addr)
		if err != nil {
			return nil, nopCloser{}, err
		}
		if bal.IsZero() {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		b32 := bal.ToBytes32()
		return b32[:], nopCloser{}, nil

	case chain.PrefixMomentumAccountHeaderByHash:
		if len(key) != 1+types.HashSize {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var h types.Hash
		copy(h[:], key[1:])
		hdr, err := r.ms.GetAccountHeaderByHash(h)
		if err != nil {
			return nil, nopCloser{}, err
		}
		if hdr == nil {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		return nom.SerializeAccountHeaderProto(*hdr), nopCloser{}, nil

	default:
		return nil, nopCloser{}, storage.ErrNotFound
	}
}

func getMailboxKey(mbox *chain.AccountMailbox, relKey []byte) ([]byte, io.Closer, error) {
	if mbox == nil || len(relKey) == 0 {
		return nil, nopCloser{}, storage.ErrNotFound
	}
	switch relKey[0] {
	case chain.PrefixMailboxUnreceived:
		if len(relKey) != 1+types.HashSize {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var h types.Hash
		copy(h[:], relKey[1:])
		ok, err := mbox.WasSentTo(h)
		if err != nil {
			return nil, nopCloser{}, err
		}
		if !ok {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		out := beOne
		return out[:], nopCloser{}, nil

	case chain.PrefixMailboxPending:
		if len(relKey) != 1+types.HashSize {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var h types.Hash
		copy(h[:], relKey[1:])
		ok, err := mbox.IsPending(h)
		if err != nil {
			return nil, nopCloser{}, err
		}
		if !ok {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		out := beOne
		return out[:], nopCloser{}, nil

	case chain.PrefixMailboxReceivingBlock:
		if len(relKey) != 1+types.HashSize {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var h types.Hash
		copy(h[:], relKey[1:])
		hdr, err := mbox.GetReceivingBlock(h)
		if err != nil {
			return nil, nopCloser{}, err
		}
		if hdr == nil {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		return nom.SerializeAccountHeaderProto(*hdr), nopCloser{}, nil

	case chain.KeyMailboxSequencerNumInserted:
		if len(relKey) != 1 {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		n, err := mbox.SequencerNumInserted()
		if err != nil {
			return nil, nopCloser{}, err
		}
		if n == 0 {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		var val [8]byte
		binary.BigEndian.PutUint64(val[:], n)
		return val[:], nopCloser{}, nil

	case chain.PrefixMailboxSequencerHeader:
		if len(relKey) != 9 {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		idx := binary.BigEndian.Uint64(relKey[1:9])
		hdr, err := mbox.SequencerHeaderAt(idx)
		if err != nil {
			return nil, nopCloser{}, err
		}
		if hdr == nil {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		return nom.SerializeAccountHeaderProto(*hdr), nopCloser{}, nil

	default:
		return nil, nopCloser{}, storage.ErrNotFound
	}
}

func (r *momentumStoreKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	if r == nil || r.ms == nil {
		return emptyKVIterator{}, nil
	}
	if len(lower) >= 1+types.AddressSize && lower[0] == chain.PrefixMomentumAccountStore {
		var addr types.Address
		copy(addr[:], lower[1:1+types.AddressSize])
		acctPref := chain.AccountStorePrefix(addr)
		relLower := lower[1+types.AddressSize:]
		var relUpper []byte
		if len(upper) >= len(acctPref) && bytes.HasPrefix(upper, acctPref[:]) {
			relUpper = upper[len(acctPref):]
		}
		ar := &accountStoreKVReader{as: r.ms.GetAccountStore(addr)}
		inner, err := ar.NewIter(relLower, relUpper)
		if err != nil {
			return nil, err
		}
		return &prefixAddIterator{
			inner:  inner,
			prefix: acctPref[:],
			lower:  append([]byte(nil), lower...),
			upper:  append([]byte(nil), upper...),
		}, nil
	}
	return emptyKVIterator{}, nil
}
