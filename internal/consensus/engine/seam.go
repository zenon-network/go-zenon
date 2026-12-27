package engine

import (
	"context"
	"errors"
	"reflect"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Consensus seam constants (spec/02 §5.3, spec/04 §2.5).
const (
	// LegacyMaxReorgDepth is the maximum side-chain reorg depth permitted under
	// LegacyDposV1 (spec/02 §5.3, spec/09 §3.4).
	LegacyMaxReorgDepth uint64 = 30

	// DefaultFinalityRollbackWindow is the canonical legacy finality rollback
	// window (360 momentums = 1 hour, matching common.FinalityRollbackWindow,
	// spec/02 §7, P3-04).
	DefaultFinalityRollbackWindow uint64 = 360

	// MomentumVersionV3 identifies post-ConsensusV2Spork DAG-BFT certified momentums.
	MomentumVersionV3 uint64 = 3

	// Reserved libp2p stream protocol IDs for a future Narwhal & Tusk deployment.
	NarwhalWorkerProtocolID  = "/znn/narwhal/worker/1"
	NarwhalPrimaryProtocolID = "/znn/narwhal/primary/1"
)

// Consensus sentinel errors.
var (
	ErrMProducerInvalid           = errors.New("momentum producer is invalid")
	ErrConsensusEngineUnavailable = errors.New("consensus: engine unavailable")
	ErrConsensusV2NotConfigured   = errors.New("consensus: ConsensusV2Spork active but v2 engine is not configured")
	ErrConsensusV2StartAborted    = errors.New("consensus: switcher stopped while v2 engine was starting")
	ErrInvalidMomentum            = errors.New("consensus: nil or invalid momentum")
	ErrNilMomentumStore           = errors.New("consensus: nil momentum store")
	ErrWeightOverflow             = errors.New("consensus: delegation weight uint256 overflow")
)

// EffectiveMaxReorgDepth computes the FinalityWatermark-clamped maximum reorg
// depth for LegacyDposV1 (spec/02 §5.3 Seam 4, spec/09 §3.4):
//
//	effectiveMaxReorg(frontier, finalized) = min(30, frontier - finalized) if frontier > finalized, else 0.
func EffectiveMaxReorgDepth(frontierHeight, finalizedHeight uint64) uint64 {
	if frontierHeight <= finalizedHeight {
		return 0
	}
	gap := frontierHeight - finalizedHeight
	if gap < LegacyMaxReorgDepth {
		return gap
	}
	return LegacyMaxReorgDepth
}

// LegacyFinalizedHeight computes the monotonic LegacyDposV1 FinalityWatermark
// for frontierHeight given rollbackWindow (defaulting to
// DefaultFinalityRollbackWindow = 360 when 0):
//
//	finalizedHeight = 0 if frontierHeight == 0, else max(1, frontierHeight - rollbackWindow).
func LegacyFinalizedHeight(frontierHeight, rollbackWindow uint64) uint64 {
	if frontierHeight == 0 {
		return 0
	}
	if rollbackWindow == 0 {
		rollbackWindow = DefaultFinalityRollbackWindow
	}
	if frontierHeight <= rollbackWindow {
		return 1
	}
	return frontierHeight - rollbackWindow
}

// FinalityCalculator computes the monotonic FinalityWatermark height for a
// committed frontier momentum height (P3-04).
type FinalityCalculator interface {
	FinalizedHeightFor(frontierHeight uint64) uint64
}

// -----------------------------------------------------------------------------
// Seam 1: SealVerifier, EpochStatsProvider & ConsensusEngine (spec/02 §5.3)
// -----------------------------------------------------------------------------

// SealVerifier validates the consensus-layer authority of a Momentum extending
// parent and reports the maximum permitted rollback depth at the current frontier.
type SealVerifier interface {
	// VerifySeal validates producer eligibility (LegacyDposV1 10s on-grid slot)
	// or a 2f+1 stake-weighted Quorum Certificate (future Narwhal & Tusk v2).
	VerifySeal(parent *chain.MomentumStore, m *nom.Momentum) error

	// MaxReorgDepth returns the maximum side-chain rollback depth allowed at
	// (frontierHeight, finalizedHeight). LegacyDposV1 clamps at
	// EffectiveMaxReorgDepth; BFT v2 engines return 0 (instant finality).
	MaxReorgDepth(frontierHeight, finalizedHeight uint64) uint64
}

// IsNilSealVerifier reports whether v carries no usable SealVerifier: either a
// nil interface or a typed-nil value (e.g. a (*ConsensusSwitcher)(nil) stored
// in a SealVerifier), whose `v != nil` check passes but whose methods would
// dereference a nil receiver. Constructors that require momentum seal
// authentication (pipeline.New, protocol.NewReorgManager,
// protocol.NewProtocolManager) treat both forms as absent so they fail closed
// rather than silently skipping, or panicking during, Stage-4 seal checks.
func IsNilSealVerifier(v SealVerifier) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func,
		reflect.Chan, reflect.Interface, reflect.UnsafePointer:
		return rv.IsNil()
	default:
		return false
	}
}

// SameSealVerifier reports whether a and b are provably the same seal
// verification policy, so two components holding them (a Pipeline and the
// ReorgManager that routes batch imports through it) cannot disagree about
// which momentums are authentic. It never panics, whatever the verifiers'
// dynamic types are.
//
//   - Both nil or typed-nil (no seal verification): true.
//   - Exactly one nil or typed-nil: false.
//   - Different dynamic types: false.
//   - Same dynamic type whose values are comparable (pointers such as
//     *ConsensusSwitcher, channels, structs/arrays of comparable values):
//     Go equality, i.e. pointer identity or field-wise equality.
//   - Maps: the same map (identical map pointer).
//   - Slices: the same backing array, length and capacity.
//   - Anything else (funcs, structs/arrays holding a func, map or slice):
//     false. reflect exposes only a func's code pointer, which two closures
//     with different captured state share, so their identity cannot be
//     proven; callers must fail closed and share a comparable (e.g. pointer)
//     verifier instead.
func SameSealVerifier(a, b SealVerifier) bool {
	aNil, bNil := IsNilSealVerifier(a), IsNilSealVerifier(b)
	if aNil || bNil {
		return aNil && bNil
	}
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	if va.Type() != vb.Type() {
		return false
	}
	// Value.Comparable inspects interface-typed fields dynamically, so `==`
	// cannot hit the "comparing uncomparable type" runtime panic below.
	if va.Comparable() && vb.Comparable() {
		return a == b
	}
	switch va.Kind() {
	case reflect.Map:
		return va.UnsafePointer() == vb.UnsafePointer()
	case reflect.Slice:
		return va.UnsafePointer() == vb.UnsafePointer() &&
			va.Len() == vb.Len() && va.Cap() == vb.Cap()
	default:
		return false
	}
}

// Seal-authentication configuration errors returned (wrapped) by
// RequireSealVerifier and therefore by pipeline.New,
// protocol.NewReorgManager and protocol.NewProtocolManager.
var (
	// ErrSealVerifierRequired reports a nil or typed-nil SealVerifier. Without
	// a SealVerifier, momentum import would skip
	// verifier.VerifyMomentumTransaction and so never check that a momentum's
	// producer was elected for its slot.
	ErrSealVerifierRequired = errors.New("consensus: SealVerifier is required to authenticate momentum producers")
)

// RequireSealVerifier validates that a constructor's SealVerifier is neither
// untyped nil nor a typed-nil value (pointer, map, slice, func, chan,
// interface, or unsafe.Pointer) and returns v unchanged, or
// ErrSealVerifierRequired when absent.
func RequireSealVerifier(v SealVerifier) (SealVerifier, error) {
	if IsNilSealVerifier(v) {
		return nil, ErrSealVerifierRequired
	}
	return v, nil
}

// PillarEpochStat summarizes a single pillar's momentum participation and
// epoch-averaged delegation weight consumed by embedded reward contracts.
type PillarEpochStat struct {
	Name             string
	ProducedBlockNum uint32
	ExpectedBlockNum uint32
	Weight           common.Uint256
}

// EpochStats aggregates epoch-wide momentum production and stake weight metrics
// across all participating pillars (spec/02 §5.3 Seam 1 & Seam 4).
type EpochStats struct {
	Epoch       uint64
	PrevHash    types.Hash
	EndHash     types.Hash
	TotalWeight common.Uint256
	Pillars     map[string]*PillarEpochStat
}

// PillarDelegationDetail records a pillar's epoch-averaged delegation weight
// together with each delegating backer's epoch-averaged weight.
type PillarDelegationDetail struct {
	Name    string
	Weight  common.Uint256
	Backers map[types.Address]common.Uint256
}

// BackerResolver computes a pillar's delegated backers and their ZNN balances
// at a MomentumStore. Implemented natively by *chain.DelegationIndex; falls
// back to chain.ComputePillarBackersFullScan when nil.
type BackerResolver interface {
	ComputePillarBackers(ms *chain.MomentumStore, pillarName string) (map[types.Address]common.Uint256, error)
}

// EpochStatsProvider decouples PillarContract / SentinelContract reward math
// from DPoS slot mechanics so Narwhal certificate participation maps 1:1 into
// (ProducedBlockNum, ExpectedBlockNum) with zero contract storage changes.
type EpochStatsProvider interface {
	EpochTicker() election.Ticker
	GetPillarWeights(ms *chain.MomentumStore) (map[string]common.Uint256, error)
	EpochStats(ms *chain.MomentumStore, epoch uint64) (*EpochStats, error)
	GetPillarDelegationsByEpoch(ms *chain.MomentumStore, epoch uint64) (map[string]*PillarDelegationDetail, error)
}

// ConsensusEngine is the version-agnostic consensus contract implemented by
// LegacyDposV1 (v1), future Narwhal & Tusk DAG-BFT engines (v2+), and the
// spork-gated ConsensusSwitcher.
type ConsensusEngine interface {
	Name() string
	Version() uint64
	SealVerifier
	EpochStatsProvider
	Start(ctx context.Context) error
	Stop() error
}

// -----------------------------------------------------------------------------
// Seam 2: MempoolDisseminator (TxMsg v1 vs Narwhal Worker/Primary Batches)
// -----------------------------------------------------------------------------

// BatchDigest uniquely identifies a Narwhal worker transaction batch (SHA3-256).
type BatchDigest = types.Hash

// MempoolDisseminator decouples transaction data availability from consensus
// ordering (spec/02 §5.3 Seam 2, spec/04 §2.5).
type MempoolDisseminator interface {
	// ProtocolIDs returns the P2P protocol identifiers serviced by this disseminator
	// (e.g., ["/znn/eth/1"] in v1 or ["/znn/narwhal/worker/1", "/znn/narwhal/primary/1"] in v2).
	ProtocolIDs() []string

	// DisseminateBlock submits a verified AccountBlock for gossip or worker batching.
	DisseminateBlock(ctx context.Context, block *nom.AccountBlock) error

	// FetchBatch retrieves the ordered AccountBlocks corresponding to digest.
	FetchBatch(ctx context.Context, digest BatchDigest) ([]*nom.AccountBlock, error)
}

// P2pSubprotocol defines a versioned P2P subprotocol handler pluggable into
// the transport switcher for future consensus protocols such as Narwhal & Tusk
// worker/primary streams (spec/02 §5.3 Seam 2, P3-04).
type P2pSubprotocol interface {
	ProtocolID() string
	MaxMessageSize() uint64
	HandleMessage(ctx context.Context, peerID string, payload []byte) error
}

// -----------------------------------------------------------------------------
// Seam 3: Narwhal & Tusk Asynchronous DAG-BFT -> Canonical DetailedMomentum
// -----------------------------------------------------------------------------

// VertexHeader is a round-indexed Narwhal primary DAG vertex header referencing
// worker BatchDigests and >= 2f+1 Round-(Round-1) parent Certificates (spec/04 §2.5).
type VertexHeader struct {
	Author         types.Address
	Round          uint64
	Epoch          uint64
	TimestampUnix  uint64
	PayloadDigests []BatchDigest
	Parents        []types.Hash
}

// Certificate attests data availability of a VertexHeader via 2f+1 stake-weighted
// Pillar validator signatures.
type Certificate struct {
	Digest      types.Hash
	Header      VertexHeader
	Signers     []types.Address
	Signature   []byte
	StakeWeight common.Uint256
}

// OrderedSubDag is the deterministically topologically ordered causal history
// committed by a Tusk wave leader with zero extra consensus messages.
type OrderedSubDag struct {
	Wave             uint64
	LeaderCert       Certificate
	Certificates     []Certificate
	AnchorParentHash types.Hash
	MedianTimestamp  uint64
}

// OrderingFinalizer commits causal Narwhal SubDags into total order once >= f+1
// round-(2k+1) vertices reference wave leader L_k, advancing FinalityWatermark.
type OrderingFinalizer interface {
	CommitSubDag(ctx context.Context, subDag *OrderedSubDag) error
	FinalizedHeight() uint64
}

// SubDagSynthesizer deterministically deduplicates an OrderedSubDag's account
// blocks and executes them through MomentumVM + Supervisor to produce a
// canonical DetailedMomentum (Version = 3) carrying the Tusk Commit Certificate.
type SubDagSynthesizer interface {
	SynthesizeMomentum(
		ctx context.Context,
		parent *chain.MomentumStore,
		subDag *OrderedSubDag,
	) (*nom.DetailedMomentum, error)
}
