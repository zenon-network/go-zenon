package chain

import (
	"cmp"
	"errors"
	"slices"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Exact consensus verifier sentinel errors for acknowledgement recency and
// block confirmation checks (spec/05 §2.2).
var (
	ErrABMAMissing        = errors.New("account-block momentum-acknowledged points to missing momentum")
	ErrABMAStale          = errors.New("account-block momentum-acknowledged predates a spork enforced at the frontier momentum")
	ErrABFromBlockMissing = errors.New("account-block from-block doesn't exist")
)

// IsAcknowledgementRejection reports whether err, as returned by
// AcknowledgementRequirement.Check, is a definitive acknowledgement-recency
// rejection of the block itself: ErrABMAMissing (MomentumAcknowledged is not
// canonical at the frontier: unknown hash, hash/height mismatch, or above the
// frontier) or ErrABMAStale (it predates a spork enforced at the frontier).
//
// Any other error (storage I/O, a closed snapshot, corrupt encoding, missing
// historical spork state) is indeterminate: it says nothing about the block,
// so callers that only do housekeeping, such as AccountPool pruning, must keep
// the block rather than evict it (matching go-zenon's
// accountPool.evictFailingAcknowledgements). Admission and momentum
// verification still fail closed on such errors.
func IsAcknowledgementRejection(err error) bool {
	return errors.Is(err, ErrABMAMissing) || errors.Is(err, ErrABMAStale)
}

// AcknowledgementRequirement enforces Issue #227 acknowledgement recency rules
// against a frontier MomentumStore snapshot (spec/05 §3.1, spec/09 §3.3):
//  1. Inactive before DynamicPlasmaSpork activates at frontier (height > 1).
//  2. Exempts embedded contract blocks (types.IsEmbeddedAddress(block.Address)).
//  3. Blocks acknowledging the frontier/parent momentum itself always pass.
//  4. Non-canonical MomentumAcknowledged is rejected with ErrABMAMissing.
//  5. MomentumAcknowledged.Height < MinAcknowledgedHeight() (predating any
//     spork enforced at frontier) is rejected with ErrABMAStale.
//     5b. Every spork enforced at frontier must also be enforced in
//     MomentumAcknowledged's own state, else ErrABMAStale. When that state
//     cannot be read, Check fails closed with ErrHistoricalSporkStateUnavailable,
//     a local error that is not a validation verdict.
type AcknowledgementRequirement struct {
	store        *MomentumStore
	frontierHH   types.HashHeight
	active       bool
	minAckHeight uint64
	enforcedIDs  []types.Hash
}

// NewAcknowledgementRequirement builds an AcknowledgementRequirement anchored
// to store's current frontier height and enforced spork set.
func NewAcknowledgementRequirement(store *MomentumStore) (*AcknowledgementRequirement, error) {
	if store == nil {
		return nil, ErrNilStore
	}
	frontierHH, err := store.Identifier()
	if err != nil {
		return nil, err
	}

	var active bool
	if frontierHH.Height > 1 {
		active, err = store.IsSporkActiveErr(types.DynamicPlasmaSpork)
		if err != nil {
			return nil, err
		}
	}
	var minAckHeight uint64
	var enforcedIDs []types.Hash
	if active {
		enforced, err := store.EnforcedSporks()
		if err != nil {
			return nil, err
		}
		enforcedIDs = make([]types.Hash, len(enforced))
		for i, rec := range enforced {
			enforcedIDs[i] = rec.ID
			if rec.EnforcementHeight > minAckHeight {
				minAckHeight = rec.EnforcementHeight
			}
		}
	}

	return &AcknowledgementRequirement{
		store:        store,
		frontierHH:   frontierHH,
		active:       active,
		minAckHeight: minAckHeight,
		enforcedIDs:  enforcedIDs,
	}, nil
}

// Active reports whether Issue #227 recency enforcement is active (true iff
// DynamicPlasmaSpork is active at the frontier momentum with height > 1).
func (r *AcknowledgementRequirement) Active() bool {
	return r != nil && r.active
}

// Frontier returns the frontier momentum (Hash, Height) to which r is anchored.
func (r *AcknowledgementRequirement) Frontier() types.HashHeight {
	if r == nil {
		return types.ZeroHashHeight
	}
	return r.frontierHH
}

// MinAcknowledgedHeight returns the maximum EnforcementHeight among all sporks
// enforced at the frontier momentum (or 0 when inactive / none enforced).
func (r *AcknowledgementRequirement) MinAcknowledgedHeight() uint64 {
	if r == nil {
		return 0
	}
	return r.minAckHeight
}

// Check validates block against all Issue #227 acknowledgement recency rules.
func (r *AcknowledgementRequirement) Check(block *nom.AccountBlock) error {
	if block == nil {
		return nom.ErrNilAccountBlock
	}
	return r.CheckAcknowledgement(block.Address, block.MomentumAcknowledged)
}

// CheckAcknowledgement validates (addr, ma) against all Issue #227
// acknowledgement recency rules without requiring a copied AccountBlock.
func (r *AcknowledgementRequirement) CheckAcknowledgement(addr types.Address, ma types.HashHeight) error {
	// Rule 1: Inactive before DynamicPlasmaSpork.
	if r == nil || !r.active {
		return nil
	}
	// Rule 2: Embedded contract blocks are always exempt.
	if types.IsEmbeddedAddress(addr) {
		return nil
	}
	// Rule 3: Acknowledging the frontier/parent momentum itself always passes.
	if ma == r.frontierHH {
		return nil
	}
	// Rule 4: MomentumAcknowledged must be canonical in store.
	canonical, err := r.store.IsCanonical(ma)
	if err != nil {
		return err
	}
	if !canonical {
		return ErrABMAMissing
	}
	// Rule 5: MomentumAcknowledged must not predate any spork enforced at frontier.
	if ma.Height < r.minAckHeight {
		return ErrABMAStale
	}
	// Rule 5b: Every spork enforced at frontier must also be active/enforced as of
	// MomentumAcknowledged's own state (handles sporks with EnforcementHeight == 0
	// against M.Height <= 1, and spork records landing at a height h > M.Height
	// whose EnforcementHeight <= M.Height).
	if len(r.enforcedIDs) > 0 {
		if ma.Height <= 1 {
			return ErrABMAStale
		}
		allActive, known, err := r.store.areAllSporksActiveAtHistoricalHeight(
			r.frontierHH,
			ma,
			r.enforcedIDs,
		)
		if err != nil {
			return err
		}
		// Fail closed when M's historical spork state cannot be determined
		// (isolated synthetic overlay with no SporkIndex, storeLoader,
		// ChainCache, or canonical store): the block must not pass, but the
		// refusal is local (not ErrABMAStale, never a validation verdict), so
		// peers are not penalized for this node's inability to read state.
		// Evaluating the snapshot's own spork records instead would miss a
		// record that landed after M with EnforcementHeight <= M.Height, the
		// exact case Rule 5b exists to catch.
		if !known {
			return ErrHistoricalSporkStateUnavailable
		}
		if !allActive {
			return ErrABMAStale
		}
	}
	return nil
}

// FilterUncommittedChain sorts blocks in ascending Height order without mutating
// the input slice and evaluates Check on each block sequentially. At the first
// block Check definitively rejects (IsAcknowledgementRejection), that block AND
// every higher-height descendant are evicted cleanly (preserving contiguous
// per-account chains; spec/09 §3.3).
//
// A block whose Check fails with an indeterminate error (storage I/O, a closed
// snapshot, ErrHistoricalSporkStateUnavailable) is kept, not evicted: this node
// could not read the state needed to judge it, which says nothing about the
// block (upstream go-zenon keeps blocks whose acknowledgement cannot be
// checked), and a transient read failure must never evict a valid pending
// suffix. Scanning continues past it, so a higher block that is definitely
// stale still evicts itself and its descendants. Check keeps failing closed on
// the kept block, so it is neither selected nor confirmed until its state is
// readable again. AccountPool pruning re-arms itself whenever it keeps a block
// this way, so the next momentum commit re-evaluates it.
func (r *AcknowledgementRequirement) FilterUncommittedChain(blocks []*nom.AccountBlock) (kept []*nom.AccountBlock, evicted []*nom.AccountBlock) {
	kept, evicted, _ = r.filterUncommittedChain(blocks)
	return kept, evicted
}

// filterUncommittedChain is FilterUncommittedChain plus indeterminate, which
// reports whether at least one kept block was kept only because its Check
// failed with an indeterminate error, so the verdict on it is still owed.
func (r *AcknowledgementRequirement) filterUncommittedChain(blocks []*nom.AccountBlock) (kept []*nom.AccountBlock, evicted []*nom.AccountBlock, indeterminate bool) {
	if len(blocks) == 0 {
		return nil, nil, false
	}

	sorted := make([]*nom.AccountBlock, len(blocks))
	copy(sorted, blocks)
	slices.SortStableFunc(sorted, func(a, b *nom.AccountBlock) int {
		var ha, hb uint64
		if a != nil {
			ha = a.Height
		}
		if b != nil {
			hb = b.Height
		}
		return cmp.Compare(ha, hb)
	})

	for i, blk := range sorted {
		var err error
		if blk != nil {
			err = r.Check(blk)
		}
		if blk == nil || IsAcknowledgementRejection(err) {
			evicted = make([]*nom.AccountBlock, len(sorted)-i)
			copy(evicted, sorted[i:])
			break
		}
		if err != nil {
			indeterminate = true
		}
		kept = append(kept, blk)
	}
	return kept, evicted, indeterminate
}
