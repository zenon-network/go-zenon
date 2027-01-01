package protocol

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zenon-network/go-zenon/internal/chain"
	"github.com/zenon-network/go-zenon/internal/common"
	"github.com/zenon-network/go-zenon/internal/consensus/engine"
	"github.com/zenon-network/go-zenon/internal/nom"
	"github.com/zenon-network/go-zenon/internal/p2p"
	"github.com/zenon-network/go-zenon/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon/internal/storage"
	"github.com/zenon-network/go-zenon/internal/types"
	"github.com/zenon-network/go-zenon/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon/internal/vm/verifier"
	"github.com/zenon-network/go-zenon/internal/vm/vmerr"
)

// Reorg depth bound (spec/08 §2.2, spec/02 §5.3, spec/09 §3.7).
const MaxSideChainRollback = engine.LegacyMaxReorgDepth // 30

// Reorg and batch-admission sentinel errors (spec/08 §2.2, spec/09 §3.7).
var (
	ErrEmptyBatch             = errors.New("protocol: empty momentum batch")
	ErrBatchMisplaced         = errors.New("protocol: side-chain rollback depth exceeds allowed reorg bound or unknown ancestor")
	ErrBatchInconclusive      = errors.New("protocol: candidate side-chain does not strictly surpass canonical frontier height")
	ErrBatchNonContiguous     = errors.New("protocol: candidate momentum batch is not contiguous")
	ErrBatchRejectedCandidate = errors.New("protocol: candidate momentum batch contains previously rejected momentum")
	// ErrBatchAlreadyCanonical reports a batch every momentum of which is
	// already canonical (imported meanwhile, e.g. from gossip): there is
	// nothing to import and nothing to hold against any peer. It wraps
	// ErrBatchInconclusive for callers that only tell import from no import.
	ErrBatchAlreadyCanonical = fmt.Errorf("%w: every momentum is already canonical", ErrBatchInconclusive)

	// ErrPipelineSealVerifierMismatch is returned (wrapped) by NewReorgManager
	// when ReorgConfig.Pipeline does not enforce the same momentum seal
	// verification policy as ReorgConfig.SealVerifier (see
	// engine.SameSealVerifier). Frontier extensions are committed through the
	// Pipeline while side-chain pre-rollback checks and MaxReorgDepth come from
	// the ReorgManager's verifier, so any disagreement lets one path accept
	// what the other would reject.
	ErrPipelineSealVerifierMismatch = errors.New("protocol: ReorgConfig.Pipeline must enforce the same momentum seal verification policy as ReorgConfig.SealVerifier")
)

// SideChainRejected is returned whenever a candidate batch or side-chain fails
// consensus/validation rules, attributing the rejection strictly to OriginPeer
// so ONLY OriginPeer is quarantined (spec/08 §2.2, spec/09 §3.7). OriginPeer is
// the peer the failure belongs to (BatchAttribution.culprit): the deliverer of
// the failing momentum, or the session peer for a verdict its hash list decides.
type SideChainRejected struct {
	OriginPeer   p2p.NodeID
	MomentumHash types.Hash
	Height       uint64
	Cause        error
}

func (e *SideChainRejected) Error() string {
	if e == nil {
		return "protocol: side-chain rejected"
	}
	return fmt.Sprintf("protocol: side-chain rejected from peer %s at height %d (%s): %v",
		e.OriginPeer.ShortHex(), e.Height, e.MomentumHash, e.Cause)
}

func (e *SideChainRejected) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// IsSideChainRejected extracts *SideChainRejected from err when present.
func IsSideChainRejected(err error) (*SideChainRejected, bool) {
	var target *SideChainRejected
	if errors.As(err, &target) {
		return target, true
	}
	return nil, false
}

// BatchAttribution names the peers an import batch is held against (spec/08
// §2.2, LUP-184). A sync batch is ordered by one peer's hash list (Session) but
// its momentums may be delivered by several peers, each answering only for the
// bytes it served.
type BatchAttribution struct {
	// Session is the peer whose hash list ordered the batch.
	Session p2p.NodeID
	// Deliverers[i] is the peer that delivered batch[i]. A missing or zero
	// entry means Session delivered it.
	Deliverers []p2p.NodeID
}

// DelivererAt returns the peer that delivered batch[i].
func (a BatchAttribution) DelivererAt(i int) p2p.NodeID {
	if i >= 0 && i < len(a.Deliverers) && !a.Deliverers[i].IsZero() {
		return a.Deliverers[i]
	}
	return a.Session
}

// from returns the attribution of batch[off:].
func (a BatchAttribution) from(off int) BatchAttribution {
	if off <= 0 {
		return a
	}
	if off >= len(a.Deliverers) {
		return BatchAttribution{Session: a.Session}
	}
	return BatchAttribution{Session: a.Session, Deliverers: a.Deliverers[off:]}
}

// culprit returns the peer a rejection of batch[idx] for cause belongs to.
//
// A momentum that is not what its hash names (nil, or ComputeHash() != Hash)
// was forged by whoever delivered it. A verdict the hash list alone decides
// on momentums that are what their hashes name belongs to Session, which
// listed them: the batch does not chain, it names a hash remembered as
// rejected, a pure hash-committed header verdict (shouldBlacklistMomentumHash)
// or an authenticated deterministic-refusal mismatch (issue #373) — the
// listed hash names bytes that refuse execution on every honest node, so the
// session that vouched for the hash, not whichever peer relayed the bytes,
// is answerable.
//
// Every other failure (uncommitted body bytes, signature, public key or
// producer verdicts, account-block verdicts on unauthenticated bytes)
// concerns bytes the hash does not fix and belongs to the deliverer of
// batch[idx], so a helper serving altered bytes under a listed hash never
// gets an honest session peer quarantined.
func (a BatchAttribution) culprit(batch []*nom.DetailedMomentum, idx int, cause error) p2p.NodeID {
	if errors.Is(cause, ErrBatchNonContiguous) {
		for i, dm := range batch {
			if dm == nil || dm.Momentum == nil || dm.Momentum.ComputeHash() != dm.Momentum.Hash {
				return a.DelivererAt(i)
			}
		}
		return a.Session
	}
	if idx < 0 || idx >= len(batch) {
		return a.Session
	}
	dm := batch[idx]
	if dm == nil || dm.Momentum == nil || dm.Momentum.ComputeHash() != dm.Momentum.Hash {
		return a.DelivererAt(idx)
	}
	if errors.Is(cause, ErrBatchRejectedCandidate) || shouldBlacklistMomentumHash(dm.Momentum, cause) {
		return a.Session
	}
	return a.DelivererAt(idx)
}

// ReorgConfig configures a ReorgManager.
type ReorgConfig struct {
	MomentumPool *chain.MomentumPool
	NomStore     *storage.VersionedStore // optional: enables zero-reexecution canonical snapshot restore
	AccountPool  *chain.AccountPool      // optional: defaults to MomentumPool.AccountPool()
	MomentumVM   *supervisor.MomentumVM

	// SealVerifier is REQUIRED: it authenticates every imported momentum's
	// producer / consensus seal (on the serial import path and on the
	// side-chain head before any rollback) and supplies MaxReorgDepth.
	// NewReorgManager unconditionally rejects a nil or typed-nil SealVerifier
	// with engine.ErrSealVerifierRequired.
	SealVerifier engine.SealVerifier
	// Pipeline is optional and used for Stage-2/3/4 batch import. It must be
	// built with the very same SealVerifier as the ReorgManager
	// (pipeline.Pipeline.SealVerifier); NewReorgManager otherwise returns an
	// error wrapping ErrPipelineSealVerifierMismatch.
	Pipeline *pipeline.Pipeline

	Quarantine           *PeerQuarantine
	Rejected             *RejectedCandidates
	EmbeddedReceiveCache *EmbeddedReceiveCache
	PeerAddr             func(p2p.NodeID) string // optional: resolves remoteAddr for subnet-bounded PeerQuarantine
	Params               *common.ProtocolParams
	Clock                common.Clock
	Logger               common.Logger
}

// ReorgOutcome reports the result of an ApplyBatch call.
type ReorgOutcome struct {
	Imported   int
	Reorged    bool
	RolledBack uint64
	NewHeight  uint64
	NewHash    types.Hash
}

// ReorgManager enforces Zenon's 30-block FinalityWatermark-clamped strict `>`
// longest-chain reorg protocol, pre-rollback validation, atomic canonical +
// AccountPool bit-for-bit restoration on mid-batch failure, and OriginPeer-only
// quarantine (spec/08 §2.2, spec/09 §3.7).
type ReorgManager struct {
	mp         *chain.MomentumPool
	nomStore   *storage.VersionedStore
	ap         *chain.AccountPool
	mvm        *supervisor.MomentumVM
	seal       engine.SealVerifier
	pipe       *pipeline.Pipeline
	quarantine *PeerQuarantine
	rejected   *RejectedCandidates
	embCache   *EmbeddedReceiveCache
	peerAddr   func(p2p.NodeID) string
	params     *common.ProtocolParams
	clock      common.Clock
	logger     common.Logger

	// testHookBeforeInsertLock, when non-nil, runs after the pre-L1 cooldown
	// scan and Stage-2/3 work and immediately before L1 AcquireInsert(). Tests
	// only (export_test.go); always nil in production.
	testHookBeforeInsertLock func()

	// beforeReorgPrune, when set (tests only), runs under L1 immediately
	// before the post-reorg AccountPool prune pass.
	beforeReorgPrune func()
}

// NewReorgManager constructs a ReorgManager with spec/08 §2.2 defaults.
//
// It unconditionally fails closed with engine.ErrSealVerifierRequired when
// cfg.SealVerifier is nil or typed-nil, and with an error wrapping
// ErrPipelineSealVerifierMismatch when cfg.Pipeline does not enforce the same
// seal verification policy.
func NewReorgManager(cfg ReorgConfig) (*ReorgManager, error) {
	if cfg.MomentumPool == nil || cfg.MomentumVM == nil {
		return nil, fmt.Errorf("protocol: MomentumPool and MomentumVM are required for ReorgManager")
	}
	seal, err := engine.RequireSealVerifier(cfg.SealVerifier)
	if err != nil {
		return nil, fmt.Errorf("protocol: ReorgManager: %w", err)
	}
	if cfg.Pipeline != nil {
		if err := checkPipelineSealPolicy(seal, cfg.Pipeline.SealVerifier()); err != nil {
			return nil, err
		}
	}
	ap := cfg.AccountPool
	if ap == nil {
		ap = cfg.MomentumPool.AccountPool()
	}
	params := cfg.Params
	if params == nil {
		params = cfg.MomentumVM.Supervisor().Params()
	}
	if params == nil {
		params = common.AlphanetParams()
	}
	clk := cfg.Clock
	if clk == nil {
		clk = common.RealClock{}
	}
	q := cfg.Quarantine
	if q == nil {
		q = NewPeerQuarantine(PeerQuarantineTTL, PeerQuarantineCap, clk)
	}
	rej := cfg.Rejected
	if rej == nil {
		rej = NewRejectedCandidates(RejectedCandidatesTTL, RejectedCandidatesCap, clk)
	}
	emb := cfg.EmbeddedReceiveCache
	if emb == nil {
		emb = NewEmbeddedReceiveCache(EmbeddedReceiveCacheCap, EmbeddedReceiveCacheMaxBytes, ImportDeferredCooldown, clk)
	}
	return &ReorgManager{
		mp:         cfg.MomentumPool,
		nomStore:   cfg.NomStore,
		ap:         ap,
		mvm:        cfg.MomentumVM,
		seal:       seal,
		pipe:       cfg.Pipeline,
		quarantine: q,
		rejected:   rej,
		embCache:   emb,
		peerAddr:   cfg.PeerAddr,
		params:     params,
		clock:      clk,
		logger:     cfg.Logger,
	}, nil
}

// checkPipelineSealPolicy requires the ReorgManager's verifier (seal) and its
// Pipeline's verifier (pipeSeal) to be non-nil and provably identical.
func checkPipelineSealPolicy(seal, pipeSeal engine.SealVerifier) error {
	if !engine.IsNilSealVerifier(seal) && !engine.IsNilSealVerifier(pipeSeal) && engine.SameSealVerifier(seal, pipeSeal) {
		return nil
	}
	return fmt.Errorf("%w: ReorgConfig.SealVerifier (%T) is not the Pipeline's SealVerifier (%T)", ErrPipelineSealVerifierMismatch, seal, pipeSeal)
}

// Quarantine returns the ReorgManager's PeerQuarantine table.
func (rm *ReorgManager) Quarantine() *PeerQuarantine { return rm.quarantine }

// Rejected returns the ReorgManager's RejectedCandidates table.
func (rm *ReorgManager) Rejected() *RejectedCandidates { return rm.rejected }

// EmbeddedReceiveCache returns the ReorgManager's EmbeddedReceiveCache.
func (rm *ReorgManager) EmbeddedReceiveCache() *EmbeddedReceiveCache { return rm.embCache }

// EffectiveMaxReorgDepth returns the current FinalityWatermark-clamped max
// rollback depth at (frontierHeight, finalizedHeight).
func (rm *ReorgManager) EffectiveMaxReorgDepth(frontierHeight, finalizedHeight uint64) uint64 {
	if rm.seal != nil {
		return rm.seal.MaxReorgDepth(frontierHeight, finalizedHeight)
	}
	return engine.EffectiveMaxReorgDepth(frontierHeight, finalizedHeight)
}

// ErrMomentumEarly marks an ErrMTimestampInTheFuture verdict over a momentum
// that the producer elected for its slot signed. The verdict depends on the
// local clock: the momentum can be valid moments later or on another node, so it
// says nothing about who served it.
var ErrMomentumEarly = errors.New("protocol: momentum is ahead of the local clock")

// RelayedMaxAhead is how far ahead of the local clock the timestamp of a relayed
// momentum may be for its producer to be looked up. The schedule of a later slot
// may not be settled yet, and each lookup of one is stored.
const RelayedMaxAhead = time.Minute

// verifySigned checks that dm, a child of the frontier momentum of parent, is
// what the producer elected for its slot signed. It covers the header, including
// the fields its hash does not fix, and that the account blocks are the ones it
// lists. The contents of the account blocks are not looked at: that is most of
// the work of an import. An error that is not isValidationRejection is a local
// failure.
func (rm *ReorgManager) verifySigned(parent *chain.MomentumStore, dm *nom.DetailedMomentum) error {
	m := dm.Momentum
	if err := verifier.VerifyMomentumStatic(m); err != nil {
		return err
	}
	if m.Version < 2 && (m.NextFusionPrice != 0 || m.NextWorkPrice != 0) {
		return vmerr.UncommittedBodyError(vmerr.ErrMDataMustBeZero)
	}
	if err := verifier.VerifyDetailedContentMatch(dm); err != nil {
		return err
	}
	if parent == nil {
		return vmerr.InternalError(chain.ErrNilStore)
	}
	prev, err := parent.FrontierHeader()
	if err != nil {
		return vmerr.InternalError(err)
	}
	if prev == nil || prev.Identifier() != m.Previous() {
		return ErrBatchMisplaced
	}
	if m.TimestampUnix <= prev.TimestampUnix {
		return vmerr.ErrMTimestampNotIncreasing
	}
	return rm.seal.VerifySeal(parent, m)
}

// markEarly marks err with ErrMomentumEarly when it applies to dm, a child of the
// frontier momentum of parent. The verifier checks the timestamp before anything
// that proves who made dm, so that is checked here: a forgery is one on any
// clock, and err is returned as it is. Account blocks with altered contents are
// found once dm is imported.
func (rm *ReorgManager) markEarly(parent *chain.MomentumStore, dm *nom.DetailedMomentum, err error) error {
	if !errors.Is(err, vmerr.ErrMTimestampInTheFuture) {
		return err
	}
	if signErr := rm.verifySigned(parent, dm); signErr != nil {
		if isValidationRejection(signErr) {
			return err
		}
		return signErr
	}
	return fmt.Errorf("%w: %w", ErrMomentumEarly, err)
}

// markEarlyLocked is markEarly for the momentum of batch that failed to import
// with err. Every momentum before it was imported, so its parent is the current
// frontier. Caller holds L1.
func (rm *ReorgManager) markEarlyLocked(batch []*nom.DetailedMomentum, failedIdx int, err error) error {
	if !errors.Is(err, vmerr.ErrMTimestampInTheFuture) || failedIdx < 0 || failedIdx >= len(batch) {
		return err
	}
	parent, release := rm.mp.GetFrontierMomentumStore()
	defer release()
	return rm.markEarly(parent, batch[failedIdx], err)
}

// checkRelayed is verifySigned for a child of the frontier that a peer merely
// relayed. Nobody answers for a relayed momentum, so this comes before any work
// on its account blocks: otherwise anyone could have this node verify the blocks
// of worthless momentums for free.
func (rm *ReorgManager) checkRelayed(dm *nom.DetailedMomentum) error {
	err := vmerr.ErrMTimestampInTheFuture
	if dm.Momentum.TimestampUnix <= uint64(rm.clock.Now().Add(RelayedMaxAhead).Unix()) {
		parent, release := rm.mp.GetFrontierMomentumStore()
		defer release()
		err = rm.verifySigned(parent, dm)
	}
	if isValidationRejection(err) {
		return rm.rejectOrigin(p2p.NodeID{}, dm.Momentum, err)
	}
	return err
}

// isValidationRejection reports whether err is a consensus/validation rejection
// that warrants recording the candidate hash and quarantining OriginPeer
// (strictly excluding ErrVerifierInternal, ImportDeferredError, context errors,
// unknown-spork fail-closed halts, uncertain canonical state, local
// index/cache/storage failures, and ErrMomentumEarly).
func isValidationRejection(err error) bool {
	if err == nil {
		return false
	}
	if IsImportDeferred(err) || errors.Is(err, vmerr.ErrVerifierInternal) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, chain.ErrUnknownActiveSpork) || errors.Is(err, chain.ErrCanonicalStateUncertain) ||
		errors.Is(err, chain.ErrLocalStateFailure) || errors.Is(err, ErrMomentumEarly) {
		return false
	}
	if vmerr.IsValidationError(err) ||
		vmerr.IsBodyDeliveryError(err) ||
		errors.Is(err, engine.ErrMProducerInvalid) ||
		errors.Is(err, ErrBatchNonContiguous) ||
		errors.Is(err, ErrBatchRejectedCandidate) {
		return true
	}
	return false
}

// isPureHashCommittedHeaderVerdict reports whether err is on the strict
// explicit allow-list of pure, timeless header verdicts committed to by
// Momentum.ComputeHash() == Momentum.Hash (Phase 4 P4-04 final allow-list).
// Clock-dependent verdicts (ErrMTimestampInTheFuture), fields outside the
// version's hash preimage (e.g. V1 NextFusionPrice/NextWorkPrice wrapped via
// UncommittedBodyError), hash/signature/pubkey/producer verdicts, batch-shape
// errors, already-rejected hits, and uncommitted body-delivery errors are
// strictly excluded.
func isPureHashCommittedHeaderVerdict(err error) bool {
	return errors.Is(err, vmerr.ErrMVersionMissing) ||
		errors.Is(err, vmerr.ErrMVersionInvalid) ||
		errors.Is(err, vmerr.ErrMChainIdentifierMissing) ||
		errors.Is(err, vmerr.ErrMChainIdentifierMismatch) ||
		errors.Is(err, vmerr.ErrABChainIdentifierMissing) ||
		errors.Is(err, vmerr.ErrABChainIdentifierMismatch) ||
		errors.Is(err, vmerr.ErrMDataMustBeZero) ||
		errors.Is(err, vmerr.ErrMContentTooBig) ||
		errors.Is(err, vmerr.ErrMTimestampMissing) ||
		errors.Is(err, vmerr.ErrMTimestampNotIncreasing) ||
		errors.Is(err, vmerr.ErrMPrevHashMissing) ||
		errors.Is(err, vmerr.ErrMNotGenesis) ||
		errors.Is(err, vmerr.ErrMPreviousMissing) ||
		errors.Is(err, vmerr.ErrMMinimumValueInvalid) ||
		errors.Is(err, vmerr.ErrMFusionPriceMismatch) ||
		errors.Is(err, vmerr.ErrMWorkPriceMismatch) ||
		errors.Is(err, vmerr.ErrMChangesHashInvalid) ||
		errors.Is(err, vmerr.ErrMStaleAcknowledgement)
}

// shouldBlacklistMomentumHash enforces the strict three-part invariant before
// recording a momentum hash in rm.rejected:
//  1. !vmerr.IsBodyDeliveryError(err), unless the body error wraps an
//     authenticated deterministic-refusal mismatch (issue #373, see below)
//  2. isPureHashCommittedHeaderVerdict(err), or the error is a deterministic
//     contract-refusal auto-receive mismatch (issue #373)
//  3. m.ComputeHash() == m.Hash
//
// The issue #373 arm extends the P4-04 invariant without weakening it: the
// supervisor only sets AutoReceiveMismatchError.Refusal after verifying the
// served block is hash-authentic, and ValidateStructuralCorrespondence plus
// the verifier bind the delivered body to the Content the momentum hash
// commits (a body mutated in flight is rejected outright with
// ErrABHashInvalid before execution, so it never reaches this verdict). Bytes
// the hash names that deterministically refuse execution produce the same
// verdict on every honest node, so remembering the hash can never stall a
// canonical reorg.
func shouldBlacklistMomentumHash(m *nom.Momentum, err error) bool {
	if m == nil || m.Hash == types.ZeroHash || err == nil {
		return false
	}
	if vmerr.IsDeterministicRefusalMismatch(err) {
		return m.ComputeHash() == m.Hash
	}
	if vmerr.IsBodyDeliveryError(err) {
		return false
	}
	if !isPureHashCommittedHeaderVerdict(err) {
		return false
	}
	return m.ComputeHash() == m.Hash
}

// rejectOrigin records a rejection of m for cause and quarantines origin, the
// peer the failure belongs to (see BatchAttribution.culprit). A zero origin
// means nobody is at fault (an unsolicited relay, see Fetcher.importOne): m is
// still rejected and remembered, and no peer is penalized.
func (rm *ReorgManager) rejectOrigin(origin p2p.NodeID, m *nom.Momentum, cause error) error {
	var hash types.Hash
	var height uint64
	if m != nil {
		hash = m.Hash
		height = m.Height
	}
	if shouldBlacklistMomentumHash(m, cause) {
		rm.rejected.Add(hash)
	}
	if !origin.IsZero() {
		var remoteAddr string
		if rm.peerAddr != nil {
			remoteAddr = rm.peerAddr(origin)
		}
		rm.quarantine.QuarantinePeer(origin, remoteAddr, cause.Error())
		if rm.logger != nil {
			rm.logger.Warn("momentum batch rejected",
				"peer", origin.ShortHex(),
				"addr", remoteAddr,
				"height", height,
				"hash", hash.String(),
				"err", cause.Error(),
			)
		}
	}
	return &SideChainRejected{
		OriginPeer:   origin,
		MomentumHash: hash,
		Height:       height,
		Cause:        cause,
	}
}

// validateBatchContiguity ensures batch is non-empty, every item has a non-nil
// Momentum with Height > 0, and adjacent items satisfy contiguous Height+1 and
// PreviousHash == prev.Hash links.
func validateBatchContiguity(batch []*nom.DetailedMomentum) (badIdx int, err error) {
	if len(batch) == 0 {
		return -1, ErrEmptyBatch
	}
	for i, dm := range batch {
		if dm == nil || dm.Momentum == nil || dm.Momentum.Height == 0 {
			return i, fmt.Errorf("%w: nil or height-0 momentum at index %d", ErrBatchNonContiguous, i)
		}
		if i > 0 {
			prev := batch[i-1].Momentum
			cur := dm.Momentum
			if cur.Height != prev.Height+1 || cur.PreviousHash != prev.Hash {
				return i, fmt.Errorf("%w: index %d (h=%d prev=%s) does not extend index %d (h=%d hash=%s)",
					ErrBatchNonContiguous, i, cur.Height, cur.PreviousHash, i-1, prev.Height, prev.Hash)
			}
		}
	}
	return -1, nil
}

// ApplyBatch validates and imports a contiguous batch of DetailedMomentums
// attributed to originPeer, executing either a direct frontier extension or a
// 30-block FinalityWatermark-clamped strict `>` longest-chain reorg.
func (rm *ReorgManager) ApplyBatch(
	ctx context.Context,
	originPeer p2p.NodeID,
	batch []*nom.DetailedMomentum,
) (ReorgOutcome, error) {
	return rm.applyBatchInternal(ctx, BatchAttribution{Session: originPeer}, batch, nil)
}

// ApplyAttributedBatch is ApplyBatch for a batch whose momentums were
// delivered by several peers: a rejection is held against attr.culprit, the
// peer the failure belongs to, rather than the session peer (LUP-184).
func (rm *ReorgManager) ApplyAttributedBatch(
	ctx context.Context,
	attr BatchAttribution,
	batch []*nom.DetailedMomentum,
) (ReorgOutcome, error) {
	return rm.applyBatchInternal(ctx, attr, batch, nil)
}

// ApplyBatchPreverified validates and imports a contiguous batch whose Stage-2
// stateless cryptographic verdicts have already been computed outside L1
// AcquireInsert() (P6-08).
func (rm *ReorgManager) ApplyBatchPreverified(
	ctx context.Context,
	originPeer p2p.NodeID,
	pre []*pipeline.PreverifiedDetailed,
) (ReorgOutcome, error) {
	return rm.ApplyAttributedBatchPreverified(ctx, BatchAttribution{Session: originPeer}, pre)
}

// ApplyAttributedBatchPreverified is ApplyBatchPreverified with per-momentum
// deliverer attribution (see ApplyAttributedBatch).
func (rm *ReorgManager) ApplyAttributedBatchPreverified(
	ctx context.Context,
	attr BatchAttribution,
	pre []*pipeline.PreverifiedDetailed,
) (ReorgOutcome, error) {
	if len(pre) == 0 {
		return ReorgOutcome{}, ErrEmptyBatch
	}
	batch := make([]*nom.DetailedMomentum, len(pre))
	for i, it := range pre {
		if it != nil {
			batch[i] = it.Detailed
		}
	}
	return rm.applyBatchInternal(ctx, attr, batch, pre)
}

func (rm *ReorgManager) applyBatchInternal(
	ctx context.Context,
	attr BatchAttribution,
	batch []*nom.DetailedMomentum,
	pre []*pipeline.PreverifiedDetailed,
) (ReorgOutcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if badIdx, err := validateBatchContiguity(batch); err != nil {
		if errors.Is(err, ErrEmptyBatch) {
			return ReorgOutcome{}, err
		}
		var badMom *nom.Momentum
		if badIdx >= 0 && badIdx < len(batch) && batch[badIdx] != nil {
			badMom = batch[badIdx].Momentum
		}
		return ReorgOutcome{}, rm.rejectOrigin(attr.culprit(batch, badIdx, err), badMom, err)
	}

	// Fast O(1) check against previously rejected candidate hashes.
	for i, dm := range batch {
		if rm.rejected.Contains(dm.Momentum.Hash) {
			return ReorgOutcome{}, rm.rejectOrigin(attr.culprit(batch, i, ErrBatchRejectedCandidate), dm.Momentum, ErrBatchRejectedCandidate)
		}
	}

	// Pre-L1 deferred-import cooldown scan (30s ImportDeferredError without
	// quarantining the peer; spec/08 §2.2) over EVERY candidate, not only
	// batch[0] (LUP-193). It is scoped to direct frontier extensions: there
	// batch[0] cannot already be canonical, so a cooled-down batch[0] safely
	// defers the whole batch before any Stage-2/3 work, and a cooled-down
	// batch[k > 0] bounds Stage-2/3 to the importable prefix batch[:k]. Any
	// other shape (canonical lead, side chain) goes straight to applyLocked,
	// which trims the already-canonical lead BEFORE consulting cooldowns, so a
	// cooled-down hash that is already canonical never defers a valid reorg.
	//
	// This scan is only an optimisation: cooldowns can start or expire before
	// L1 is acquired (a concurrent Fetcher/Downloader import may defer a
	// candidate in between), so applyLocked re-checks them authoritatively.
	fastBatch, fastPre := batch, pre
	mustCheck := attr.Session.IsZero() && len(attr.Deliverers) == 0 // see checkRelayed
	if batch[0].Momentum.Height == rm.mp.Height()+1 && batch[0].Momentum.PreviousHash == rm.mp.Hash() {
		deferIdx, deferErr := rm.firstDeferredCandidate(batch)
		if deferIdx == 0 {
			return ReorgOutcome{}, deferErr
		}
		if deferIdx > 0 {
			fastBatch = batch[:deferIdx]
			if pre != nil {
				fastPre = pre[:deferIdx]
			}
		}
		if mustCheck {
			err := rm.checkRelayed(batch[0])
			mustCheck = errors.Is(err, ErrBatchMisplaced) // the frontier moved just now: decide under L1
			if err != nil && !mustCheck {
				return ReorgOutcome{}, err
			}
		}
	}

	// P6-08: Run Stage-2 parallel stateless pre-verification and Stage-3 MVCC
	// prefetch strictly OUTSIDE L1 AcquireInsert() on the fast frontier-extension
	// path, over the importable prefix only (never the cooled-down candidate).
	var readAhead *pipeline.ReadAheadCache
	if rm.pipe != nil && !mustCheck &&
		fastBatch[0].Momentum.Height == rm.mp.Height()+1 &&
		fastBatch[0].Momentum.PreviousHash == rm.mp.Hash() {
		if fastPre == nil {
			var preErr error
			fastPre, preErr = rm.pipe.Preverify(ctx, fastBatch)
			if preErr != nil {
				return ReorgOutcome{}, preErr
			}
		}
		if len(fastBatch) <= pipeline.DefaultMaxBatchSize {
			if ra, raErr := rm.pipe.PrefetchPreverified(ctx, fastPre); raErr == nil {
				readAhead = ra
			}
		}
	}

	nowUnix := uint64(rm.clock.Now().Unix())

	applyLocked := func() (ReorgOutcome, func(), error) {
		if rm.testHookBeforeInsertLock != nil {
			rm.testHookBeforeInsertLock()
		}
		rm.mp.AcquireInsert()
		defer rm.mp.ReleaseInsert()

		ourHeight := rm.mp.Height()
		ourHash := rm.mp.Hash()
		finalizedHeight := rm.mp.FinalizedHeight()

		// Fast path: batch directly extends the live canonical frontier. The
		// non-atomic fast path commits every importable segment and stops at
		// the first candidate still inside its cooldown, re-checked under L1
		// (LUP-193).
		if batch[0].Momentum.Height == ourHeight+1 && batch[0].Momentum.PreviousHash == ourHash {
			if mustCheck { // the frontier moved to the parent just now
				if err := rm.checkRelayed(batch[0]); err != nil {
					return ReorgOutcome{}, nil, err
				}
			}
			return rm.applyFastPathLocked(ctx, attr, batch, fastPre, readAhead, ourHeight, nowUnix)
		}

		// Side-chain / reorg path.
		if batch[0].Momentum.Height > ourHeight+1 {
			return ReorgOutcome{}, nil, ErrBatchMisplaced
		}

		// Trim any leading prefix already present on our canonical chain.
		divIdx, err := rm.canonicalPrefixLenLocked(batch)
		if err != nil {
			return ReorgOutcome{}, nil, err
		}
		if divIdx == len(batch) {
			// Entire batch is already canonical: nothing to import, and no
			// fault of whoever listed or delivered it.
			return ReorgOutcome{NewHeight: ourHeight, NewHash: ourHash}, nil, ErrBatchAlreadyCanonical
		}

		sideChain := batch[divIdx:]
		sideHead := sideChain[0]
		forkHH := sideHead.Momentum.Previous()

		// After trimming an already-canonical lead, if the remaining suffix
		// directly extends the live canonical frontier (rollbackDepth == 0),
		// route it through the non-atomic frontier-extension path rather than
		// the atomic side-chain reorg path so valid leading blocks are kept
		// even if a later momentum in the batch fails or defers.
		if sideHead.Momentum.Height == ourHeight+1 && sideHead.Momentum.PreviousHash == ourHash {
			var sidePre []*pipeline.PreverifiedDetailed
			if len(pre) == len(batch) {
				sidePre = pre[divIdx:]
			}
			return rm.applyFastPathLocked(ctx, attr.from(divIdx), sideChain, sidePre, nil, ourHeight, nowUnix)
		}

		if forkHH.Height > ourHeight {
			return ReorgOutcome{}, nil, ErrBatchMisplaced
		}

		// Enforce 30-block reorg bound clamped dynamically by FinalityWatermark!
		rollbackDepth := ourHeight - forkHH.Height
		effectiveMax := rm.EffectiveMaxReorgDepth(ourHeight, finalizedHeight)
		if rollbackDepth > effectiveMax {
			return ReorgOutcome{}, nil, fmt.Errorf("%w: depth=%d > max=%d (frontier=%d finalized=%d)",
				ErrBatchMisplaced, rollbackDepth, effectiveMax, ourHeight, finalizedHeight)
		}

		// Verify the fork ancestor is canonical, enforce the strict longest-chain
		// rule, and pre-validate the side chain against the fork ancestor BEFORE
		// rolling back any canonical state!
		if err := rm.prevalidateSideChainLocked(attr.from(divIdx), sideChain, forkHH, ourHeight, nowUnix); err != nil {
			return ReorgOutcome{}, nil, err
		}

		// Snapshot canonical momentums (forkHH.Height+1 .. ourHeight) AND full
		// AccountPool uncommitted state BEFORE mutating canonical storage!
		canonicalSnap, err := rm.snapshotCanonicalRangeLocked(forkHH.Height+1, ourHeight)
		if err != nil {
			return ReorgOutcome{}, nil, err
		}

		// LUP-196: open the AccountPool reorg admission fence atomically with
		// the AccountPool snapshot. Until endWindow, no external admission
		// (RPC/P2P/AutoReceiver/ContractUpdater) can insert, and none whose
		// validation reads overlap this window can insert afterwards, so the
		// restore below never silently discards a block that reported success
		// and nothing is ever admitted against transient side-chain state.
		// Lock order: L1 (held) -> AccountPool.mu; admitters park on the fence
		// holding no locks, and this window never waits on them.
		var apSnap *chain.AccountPoolSnapshot
		windowOpen := false
		// endWindow lifts the fence once canonical state is settled (side
		// chain won, or canonical chain + AccountPool restored). windowOpen
		// is cleared only AFTER EndReorgWindow returns, so a panic inside the
		// AccountPool restore still poisons the fence below.
		endWindow := func(restore *chain.AccountPoolSnapshot) {
			if windowOpen {
				rm.ap.EndReorgWindow(restore)
				windowOpen = false
			}
		}
		// failWindow leaves the window WITHOUT reopening admission: canonical
		// state could not be restored, so the fence is poisoned and every
		// parked or later admission fails with fatalErr instead of being
		// validated against / inserted on top of a partially restored chain.
		failWindow := func(fatalErr error) {
			if windowOpen {
				windowOpen = false
				rm.ap.FailReorgWindow(fatalErr)
			}
		}
		if rm.ap != nil {
			apSnap = rm.ap.BeginReorgWindow()
			windowOpen = true
		}

		// Defer finality watermark advancement across the speculative
		// side-chain import so a failed batch that temporarily exceeds the
		// finality rollback window can always roll back to forkHH.Height.
		rm.mp.BeginTentativeImport()
		tentativeOpen := true
		endTentative := func(commit bool) {
			if tentativeOpen {
				tentativeOpen = false
				rm.mp.EndTentativeImport(commit)
			}
		}

		// Safety net: runs BEFORE the deferred ReleaseInsert (LIFO), so the
		// window is always strictly nested in L1. A panic inside the window
		// (after the canonical chain may already be rolled back) poisons the
		// fence and re-panics; an early error return before any rollback
		// simply closes it (nothing was mutated).
		defer func() {
			if r := recover(); r != nil {
				failWindow(fmt.Errorf("%w: panic inside momentum reorg window: %v", chain.ErrCanonicalStateUncertain, r))
				endTentative(false)
				panic(r)
			}
			endTentative(false)
			endWindow(nil)
		}()

		// Roll back canonical chain to forkHH.Height (deferring DeleteMomentum
		// notifications until AFTER L1 is released and the side-chain wins).
		delEv, err := rm.mp.RollbackToDeferred(forkHH.Height)
		if err != nil {
			if errors.Is(err, chain.ErrCanonicalStateUncertain) {
				failWindow(err)
			}
			return ReorgOutcome{}, nil, err
		}

		// Import candidate side-chain sequentially (Stage 2/3/4 or direct),
		// deferring InsertMomentum/OnMomentumCommitted callbacks until after L1!
		// Non-atomic chunking preserves any valid side-chain prefix that
		// strictly surpasses ourHeight even if a later momentum fails; if the
		// imported prefix does not surpass ourHeight, the rollback below
		// restores canonical state and AccountPool bit-for-bit.
		imported, failedIdx, insNotify, importErr := rm.importContiguousLocked(ctx, sideChain, nowUnix, false)
		importErr = rm.markEarlyLocked(sideChain, failedIdx, importErr)
		if errors.Is(importErr, chain.ErrCanonicalStateUncertain) {
			// Fail-stop (spec/02 §7): canonical state is uncertain, so perform
			// zero further canonical writes. Do NOT restore the old canonical
			// branch on top of possibly corrupt indexes; the caller halts the node.
			// Poison the admission fence rather than letting the deferred
			// endWindow reopen it: nothing may be admitted on top of
			// uncertain state (LUP-196).
			endTentative(false)
			failWindow(importErr)
			return ReorgOutcome{}, nil, importErr
		}
		if rm.mp.Height() <= ourHeight {
			if importErr == nil {
				importErr = ErrBatchInconclusive
			}

			// Restore canonical chain AND AccountPool bit-for-bit, discarding all
			// tentative delEv / insNotify callbacks so failed reorgs emit zero events!
			// The AccountPool restore and fence close are one critical section
			// (EndReorgWindow), taken before classifyImportError so quarantine
			// bookkeeping never runs with admitters parked on the fence. If the
			// canonical restore fails the chain is partially restored: poison
			// the fence (never reopen admission) and fail-stop upstream.
			if restoreErr := rm.restoreCanonicalLocked(forkHH.Height, canonicalSnap, nowUnix); restoreErr != nil {
				endTentative(false)
				fatalErr := errors.Join(chain.ErrCanonicalStateUncertain, restoreErr, importErr)
				failWindow(fatalErr)
				return ReorgOutcome{}, nil, fatalErr
			}
			endTentative(false)
			endWindow(apSnap)
			return ReorgOutcome{}, nil, rm.classifyImportError(attr.from(divIdx), sideChain, failedIdx, ourHeight, importErr)
		}

		// Side-chain (or its valid prefix) strictly surpassed old frontier
		// height: the new canonical state is final, so advance finality and
		// lift the admission fence.
		newHeight := rm.mp.Height()
		newHash := rm.mp.Hash()
		endTentative(true)
		endWindow(nil)

		// Evict stale uncommitted AccountPool blocks NOW, while L1 still pins
		// the post-reorg frontier, and defer only their notifications (LUP-200).
		// The fence is already lifted: it guards only the transient side-chain
		// state, and a block admitted from here on was validated against this
		// same frontier, so the prune keeps it.
		pruneNotify := rm.pruneStaleAccountPoolLocked()
		notifyFn := func() {
			delEv.Notify()
			if insNotify != nil {
				insNotify()
			}
			pruneNotify()
		}
		var retErr error
		if importErr != nil {
			retErr = rm.classifyImportError(attr.from(divIdx), sideChain, failedIdx, newHeight, importErr)
		}
		return ReorgOutcome{
			Imported:   imported,
			Reorged:    rollbackDepth > 0,
			RolledBack: rollbackDepth,
			NewHeight:  newHeight,
			NewHash:    newHash,
		}, notifyFn, retErr
	}

	outcome, notifyFn, err := applyLocked()

	// Unlock-Before-Callback Law (spec/02 §6): invoke ALL MomentumPool,
	// AccountPool, and OnMomentumCommitted callbacks strictly AFTER L1
	// AcquireInsert() has been released!
	if notifyFn != nil {
		notifyFn()
	}
	return outcome, err
}

// firstDeferredCandidate returns the index of the first candidate in batch
// whose hash is inside its local deferred-import cooldown, together with the
// matching *ImportDeferredError, or (-1, nil) when no candidate is cooling down.
// It never refreshes a cooldown and never quarantines the serving peer.
func (rm *ReorgManager) firstDeferredCandidate(batch []*nom.DetailedMomentum) (int, *ImportDeferredError) {
	for i, dm := range batch {
		if inCD, rem := rm.embCache.InCooldown(dm.Momentum.Hash); inCD {
			return i, &ImportDeferredError{
				MomentumHash: dm.Momentum.Hash,
				RetryAfter:   rem,
			}
		}
	}
	return -1, nil
}

// applyFastPathLocked imports a batch that directly extends the canonical
// frontier. Callers MUST hold L1 AcquireInsert(). pre (optional) holds Stage-2
// verdicts for a prefix of batch, and readAhead (optional) is the Stage-3 cache
// anchored at the frontier batch[0] extends.
//
// Deferred-import cooldowns are re-checked here under L1 (LUP-193): a
// concurrent importer may have deferred a candidate after this call's pre-L1
// scan, and a cooldown may expire while an earlier segment commits. The batch
// is therefore imported segment by segment, re-checking cooldowns over the
// remaining candidates before each segment:
//   - a cooled-down candidate at the head of the remainder stops the import and
//     returns *ImportDeferredError with the RetryAfter computed at that moment,
//     after every earlier segment committed (never a stale pre-commit value);
//   - a cooled-down candidate later in the remainder bounds the next segment;
//   - once a cooldown has expired the remainder keeps importing in this call
//     instead of reporting a deferral that no longer holds.
//
// Committed segments stay committed (non-atomic fast path). The returned
// notifyFn fires their callbacks in commit order and MUST be invoked only after
// L1 is released.
func (rm *ReorgManager) applyFastPathLocked(
	ctx context.Context,
	attr BatchAttribution,
	batch []*nom.DetailedMomentum,
	pre []*pipeline.PreverifiedDetailed,
	readAhead *pipeline.ReadAheadCache,
	frontierHeight uint64,
	nowUnix uint64,
) (ReorgOutcome, func(), error) {
	var (
		imported int
		notifies []func()
		err      error
	)
	for start := 0; start < len(batch); {
		deferIdx, deferErr := rm.firstDeferredCandidate(batch[start:])
		if deferIdx == 0 {
			err = deferErr
			break
		}
		end := len(batch)
		if deferIdx > 0 {
			end = start + deferIdx
		}
		// Stage-2 verdicts may cover only a prefix of batch (computed outside
		// L1 for the then-importable prefix); split there so pre-verified and
		// fully verified segments never mix.
		var segPre []*pipeline.PreverifiedDetailed
		if start < len(pre) {
			end = min(end, len(pre))
			segPre = pre[start:end]
		}
		// readAhead is anchored at the pre-import frontier: valid for the first
		// segment only.
		segReadAhead := readAhead
		if start > 0 {
			segReadAhead = nil
		}
		seg := batch[start:end]
		n, failedIdx, notifyFn, segErr := rm.importFastPathLocked(ctx, seg, segPre, segReadAhead, nowUnix)
		imported += n
		if notifyFn != nil {
			notifies = append(notifies, notifyFn)
		}
		if segErr != nil {
			segErr = rm.markEarlyLocked(seg, failedIdx, segErr)
			err = rm.classifyImportError(attr.from(start), seg, failedIdx, frontierHeight, segErr)
			break
		}
		start = end
	}

	var notifyFn func()
	switch len(notifies) {
	case 0:
	case 1:
		notifyFn = notifies[0]
	default:
		notifyFn = func() {
			for _, fn := range notifies {
				fn()
			}
		}
	}
	return ReorgOutcome{
		Imported:  imported,
		Reorged:   false,
		NewHeight: rm.mp.Height(),
		NewHash:   rm.mp.Hash(),
	}, notifyFn, err
}

// pruneStaleAccountPoolLocked evicts uncommitted AccountPool blocks that the
// acknowledgement recency rule definitively rejects at the post-reorg frontier
// and returns their deletion notifications without dispatching them. The
// caller MUST hold L1 AcquireInsert() and MUST invoke the returned func, never
// nil, only after releasing L1 (spec/02 §6 Unlock-Before-Callback Law).
//
// Eviction runs under L1 because the requirement is anchored to the frontier
// view pinned here. Once L1 is released any import may commit a newer momentum
// and the pool may admit blocks acknowledging it; a requirement anchored at the
// older post-reorg tip would see that momentum as non-canonical and evict those
// valid blocks together with their descendants (LUP-200). Holding L1 also keeps
// the pinned view from being retired mid-prune. The view is released before
// returning on every path, including a panic.
//
// Lock order: L1 chainInsertMu -> L4 apMu (OWNERSHIP.tsv), the same order
// MomentumPool's per-commit prune and SnapshotUncommitted use under L1.
func (rm *ReorgManager) pruneStaleAccountPoolLocked() (notify func()) {
	notify = func() {}
	if rm.ap == nil {
		return notify
	}
	if rm.beforeReorgPrune != nil {
		rm.beforeReorgPrune()
	}
	ms, release := rm.mp.GetFrontierMomentumStore()
	defer release()
	if ms == nil {
		return notify
	}
	req, err := chain.NewAcknowledgementRequirement(ms)
	if err != nil {
		rm.ap.MarkRollbackPruneDirty()
		return notify
	}
	_, notify = rm.ap.PruneAfterRollbackDeferred(ms, req)
	return notify
}

// canonicalPrefixLenLocked returns the number of leading batch momentums
// already canonical at the live frontier. The pinned frontier view is released
// on every path, including a panic. Caller holds L1.
func (rm *ReorgManager) canonicalPrefixLenLocked(batch []*nom.DetailedMomentum) (int, error) {
	liveMS, releaseLive := rm.mp.GetFrontierMomentumStore()
	defer releaseLive()
	if liveMS == nil {
		return 0, chain.ErrMomentumPoolClosed
	}
	n := 0
	for n < len(batch) {
		canon, err := liveMS.IsCanonical(batch[n].Momentum.Identifier())
		if err != nil {
			return 0, err
		}
		if !canon {
			break
		}
		n++
	}
	return n, nil
}

// prevalidateSideChainLocked runs every pre-rollback check that needs the fork
// ancestor's historical store: forkHH must be canonical, the side chain must
// strictly outgrow ourHeight, no side momentum may be inside its deferred-import
// cooldown, every side momentum must pass static verification, and the side
// head must pass header and seal verification against the fork ancestor. A
// rejection is held against attr.culprit, where attr is the attribution of
// sideChain (LUP-184). The pinned fork-ancestor view is released on every
// path, including a verifier or seal-verifier panic. Caller holds L1.
func (rm *ReorgManager) prevalidateSideChainLocked(
	attr BatchAttribution,
	sideChain []*nom.DetailedMomentum,
	forkHH types.HashHeight,
	ourHeight uint64,
	nowUnix uint64,
) error {
	// Verify fork ancestor exists on our canonical chain.
	forkTarget, releaseFork, err := rm.mp.GetMomentumStoreAt(forkHH)
	defer releaseFork()
	if err != nil {
		if errors.Is(err, chain.ErrMomentumNotFound) {
			return fmt.Errorf("%w: fork ancestor %s@%d not canonical",
				ErrBatchMisplaced, forkHH.Hash, forkHH.Height)
		}
		return err
	}

	// Enforce strict longest-chain rule: batchTail.Height MUST be strictly > ourHeight!
	batchTail := sideChain[len(sideChain)-1].Momentum
	if batchTail.Height <= ourHeight {
		return fmt.Errorf("%w: candidate tail height %d <= frontier height %d",
			ErrBatchInconclusive, batchTail.Height, ourHeight)
	}

	// A cooled-down candidate anywhere in sideChain defers before rollback so a
	// redelivered side chain does not churn rollback/restore during the local
	// cooldown. Defer right after the cheap structural checks and BEFORE any
	// cryptographic pre-validation (VerifyMomentumStatic / VerifyMomentum /
	// VerifySeal), canonical snapshot or rollback (LUP-193). The
	// already-canonical lead is never re-executed and is deliberately not
	// consulted: the caller passes only the non-canonical side chain.
	if _, sideDeferErr := rm.firstDeferredCandidate(sideChain); sideDeferErr != nil {
		return sideDeferErr
	}

	// Pre-validate static hashes/Ed25519 across sideChain AND validate sideHead
	// against forkTarget (header verifier + seal verifier). If a static failure
	// occurs only AFTER a statically valid prefix has already strictly surpassed
	// ourHeight, defer that failure to execution so the winning prefix can commit.
	for i, dm := range sideChain {
		if err := verifier.VerifyMomentumStatic(dm.Momentum); err != nil {
			if i == 0 || sideChain[i-1].Momentum.Height <= ourHeight {
				return rm.rejectOrigin(attr.culprit(sideChain, i, err), dm.Momentum, err)
			}
			break
		}
	}
	sideHead := sideChain[0]
	forkVctx := verifier.NewStoreContext(forkTarget, rm.mp, nil, rm.params).
		WithMomentumStoreLoader(rm.mp.GetMomentumStoreAt)
	if err := verifier.VerifyMomentum(forkVctx, sideHead, nowUnix); err != nil {
		err = rm.markEarly(forkTarget, sideHead, err)
		if isValidationRejection(err) {
			return rm.rejectOrigin(attr.culprit(sideChain, 0, err), sideHead.Momentum, err)
		}
		return err
	}
	if rm.seal != nil {
		if err := rm.seal.VerifySeal(forkTarget, sideHead.Momentum); err != nil {
			if isValidationRejection(err) {
				return rm.rejectOrigin(attr.culprit(sideChain, 0, err), sideHead.Momentum, err)
			}
			return err
		}
	}
	return nil
}

// applyMomentumOnFrontierLocked executes dm against a pinned view of the
// current frontier and releases that view on every path, including a VM or
// verifier panic. Caller holds L1.
func (rm *ReorgManager) applyMomentumOnFrontierLocked(
	dm *nom.DetailedMomentum,
	opts supervisor.ApplyMomentumOptions,
) (*chain.MomentumTransaction, error) {
	ms, release := rm.mp.GetFrontierMomentumStore()
	defer release()
	if ms == nil {
		return nil, chain.ErrMomentumPoolClosed
	}
	return rm.mvm.ApplyMomentum(ms, dm, opts)
}

func (rm *ReorgManager) classifyImportError(
	attr BatchAttribution,
	batch []*nom.DetailedMomentum,
	failedIdx int,
	frontierHeight uint64,
	err error,
) error {
	var failMom *nom.DetailedMomentum
	if failedIdx < 0 || failedIdx >= len(batch) {
		failedIdx = 0
	}
	if failedIdx < len(batch) {
		failMom = batch[failedIdx]
	}

	// Detect far-embedded-receive deferral (frontier - MA >= 360) on local
	// transient errors: apply 30s cooldown WITHOUT quarantining OriginPeer!
	if failMom != nil && failMom.Momentum != nil && errors.Is(err, vmerr.ErrVerifierInternal) {
		for _, blk := range failMom.AccountBlocks {
			if blk != nil && types.IsEmbeddedAddress(blk.Address) &&
				IsFarEmbeddedAck(frontierHeight, blk.MomentumAcknowledged.Height) {
				return rm.embCache.MarkDeferred(failMom.Momentum.Hash, err)
			}
		}
	}

	if isValidationRejection(err) {
		var m *nom.Momentum
		if failMom != nil {
			m = failMom.Momentum
		}
		return rm.rejectOrigin(attr.culprit(batch, failedIdx, err), m, err)
	}
	return err
}

func (rm *ReorgManager) importFastPathLocked(
	ctx context.Context,
	batch []*nom.DetailedMomentum,
	pre []*pipeline.PreverifiedDetailed,
	readAhead *pipeline.ReadAheadCache,
	nowUnix uint64,
) (imported int, failedIdx int, notifyFn func(), err error) {
	if rm.pipe != nil && len(pre) == len(batch) {
		res, pErr := rm.pipe.ExecutePreverified(ctx, pre, pipeline.ImportOptions{
			NowUnix:        nowUnix,
			SkipInsertLock: true,
			AtomicChunk:    false,
			ReadAhead:      readAhead,
		})
		return res.Imported, res.FirstFailedIndex, res.DeferredNotify, pErr
	}
	return rm.importContiguousLocked(ctx, batch, nowUnix, false)
}

func (rm *ReorgManager) importContiguousLocked(
	ctx context.Context,
	batch []*nom.DetailedMomentum,
	nowUnix uint64,
	atomicChunk bool,
) (imported int, failedIdx int, notifyFn func(), err error) {
	if rm.pipe != nil {
		res, pErr := rm.pipe.ImportBatch(ctx, batch, pipeline.ImportOptions{
			NowUnix:        nowUnix,
			SkipInsertLock: true,
			AtomicChunk:    atomicChunk,
		})
		return res.Imported, res.FirstFailedIndex, res.DeferredNotify, pErr
	}

	var deferred chain.DeferredChainEvents
	for i, dm := range batch {
		if err := ctx.Err(); err != nil {
			return imported, i, deferred.Notify, err
		}
		tx, applyErr := rm.applyMomentumOnFrontierLocked(dm, supervisor.ApplyMomentumOptions{
			NowUnix:      nowUnix,
			SealVerifier: rm.seal,
			StoreLoader:  rm.mp.GetMomentumStoreAt,
		})
		if applyErr != nil {
			return imported, i, deferred.Notify, applyErr
		}
		ev, addErr := rm.mp.AddMomentumTransactionDeferred(tx)
		if addErr != nil {
			return imported, i, deferred.Notify, addErr
		}
		deferred.Append(ev)
		imported++
	}
	return imported, -1, deferred.Notify, nil
}

type canonicalMomentumSnap struct {
	detailed     *nom.DetailedMomentum
	forwardPatch *storage.Patch // nil if NomStore was not supplied
}

func (rm *ReorgManager) snapshotCanonicalRangeLocked(fromHeight, toHeight uint64) ([]canonicalMomentumSnap, error) {
	if fromHeight > toHeight {
		return nil, nil
	}
	ms, release := rm.mp.GetFrontierMomentumStore()
	if ms == nil {
		return nil, chain.ErrMomentumPoolClosed
	}
	defer release()

	snaps := make([]canonicalMomentumSnap, 0, toHeight-fromHeight+1)
	for h := fromHeight; h <= toHeight; h++ {
		m, err := ms.ByHeight(h)
		if err != nil {
			return nil, err
		}
		if m == nil {
			return nil, fmt.Errorf("protocol: missing canonical momentum at height %d during reorg snapshot", h)
		}
		blocks, err := LoadMomentumAccountBlocks(ms, m)
		if err != nil {
			return nil, err
		}
		var fwd *storage.Patch
		if rm.nomStore != nil {
			p, pErr := rm.nomStore.GetForwardPatch(h)
			if pErr == nil {
				fwd = p
			}
		}
		snaps = append(snaps, canonicalMomentumSnap{
			detailed: &nom.DetailedMomentum{
				Momentum:      m.Copy(),
				AccountBlocks: blocks,
			},
			forwardPatch: fwd,
		})
	}
	return snaps, nil
}

// restoreCanonicalLocked re-commits the snapshotted canonical range on top of
// forkHeight. The AccountPool snapshot is restored by the caller through
// AccountPool.EndReorgWindow so restore + fence close are atomic (LUP-196).
func (rm *ReorgManager) restoreCanonicalLocked(
	forkHeight uint64,
	snaps []canonicalMomentumSnap,
	nowUnix uint64,
) error {
	// Use deferred rollback/add so speculative rollback + canonical restore
	// never fires spurious DeleteMomentum/InsertMomentum callbacks.
	if _, err := rm.mp.RollbackToDeferred(forkHeight); err != nil {
		return fmt.Errorf("rollback failed side-chain to %d: %w", forkHeight, err)
	}
	for _, sc := range snaps {
		var tx *chain.MomentumTransaction
		if sc.forwardPatch != nil {
			tx = &chain.MomentumTransaction{
				Detailed: sc.detailed,
				Changes:  sc.forwardPatch,
			}
		} else {
			var err error
			tx, err = rm.applyMomentumOnFrontierLocked(sc.detailed, supervisor.ApplyMomentumOptions{
				NowUnix:          nowUnix,
				SkipHeaderVerify: true,
				SkipBlockVerify:  true,
				StoreLoader:      rm.mp.GetMomentumStoreAt,
			})
			if err != nil {
				return fmt.Errorf("re-execute canonical height %d: %w", sc.detailed.Momentum.Height, err)
			}
		}
		if _, err := rm.mp.AddMomentumTransactionDeferred(tx); err != nil {
			return fmt.Errorf("re-commit canonical height %d: %w", sc.detailed.Momentum.Height, err)
		}
	}
	return nil
}
