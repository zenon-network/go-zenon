package verifier

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// plasmaVariablesStorageKey is the 1-byte PlasmaContract storage key [0x03]
// storing ABI-encoded plasmaVariables(uint64,uint64,uint64,uint8,uint8) (spec/04 §1.2.2).
var plasmaVariablesStorageKey = []byte{0x03}

// PreverifiedMomentum caches Stage-2 stateless cryptographic verdicts bound to
// an exact *nom.Momentum pointer and immutable snapshots of every input those
// verdicts were computed from, plus optional pointer-bound PreverifiedBlock
// entries (spec/02 §4.2).
//
// HashOK is reused only while the momentum still carries the exact Hash and
// every nom.Momentum.ComputeHash preimage field observed by PreverifyMomentum
// (deep copies of Data and Content included). SigOK is reused only while Hash,
// PublicKey and Signature are byte-identical to their snapshots. Any in-place
// mutation of those fields after PreverifyMomentum therefore misses the cache
// and falls back to full recomputation, so cached and uncached verification
// always return the same verdict (LUP-224).
type PreverifiedMomentum struct {
	Momentum     *nom.Momentum
	MomentumHash types.Hash
	ValidMask    PreverifyFlags
	HashOK       bool
	SigOK        bool
	Blocks       map[*nom.AccountBlock]*PreverifiedBlock

	// preimageSnap holds deep copies of the ComputeHash preimage fields of
	// Momentum (Hash, PublicKey and Signature are left zero). It is nil unless
	// built by PreverifyMomentum, so a hand-built PreverifiedMomentum never
	// hits the HashOK fast path.
	preimageSnap *nom.Momentum
	pubKeySnap   []byte
	sigSnap      []byte
}

// snapshotHashPreimage deep-copies every field read by nom.Momentum.ComputeHash
// (spec/03 §2.3). Keep in sync with ComputeHash and hashPreimageEqual.
func snapshotHashPreimage(m *nom.Momentum) *nom.Momentum {
	return &nom.Momentum{
		Version:         m.Version,
		ChainIdentifier: m.ChainIdentifier,
		PreviousHash:    m.PreviousHash,
		Height:          m.Height,
		TimestampUnix:   m.TimestampUnix,
		Data:            append([]byte(nil), m.Data...),
		Content:         m.Content.Copy(),
		ChangesHash:     m.ChangesHash,
		NextFusionPrice: m.NextFusionPrice,
		NextWorkPrice:   m.NextWorkPrice,
	}
}

// hashPreimageEqual reports whether m's ComputeHash preimage fields equal the
// snapshot. NextFusionPrice and NextWorkPrice are compared for every Version:
// a mismatch only forces a recomputation, never a different verdict.
func hashPreimageEqual(snap, m *nom.Momentum) bool {
	return snap.Version == m.Version &&
		snap.ChainIdentifier == m.ChainIdentifier &&
		snap.PreviousHash == m.PreviousHash &&
		snap.Height == m.Height &&
		snap.TimestampUnix == m.TimestampUnix &&
		snap.ChangesHash == m.ChangesHash &&
		snap.NextFusionPrice == m.NextFusionPrice &&
		snap.NextWorkPrice == m.NextWorkPrice &&
		bytes.Equal(snap.Data, m.Data) &&
		slices.Equal(snap.Content, m.Content)
}

func (pm *PreverifiedMomentum) matchesHash(m *nom.Momentum) bool {
	return pm != nil && m != nil &&
		pm.Momentum == m &&
		pm.MomentumHash == m.Hash &&
		pm.ValidMask&PreverifyHash != 0 &&
		pm.preimageSnap != nil &&
		hashPreimageEqual(pm.preimageSnap, m)
}

func (pm *PreverifiedMomentum) matchesSig(m *nom.Momentum) bool {
	return pm != nil && m != nil &&
		pm.Momentum == m &&
		pm.MomentumHash == m.Hash &&
		pm.ValidMask&PreverifySig != 0 &&
		bytes.Equal(pm.pubKeySnap, m.PublicKey) &&
		bytes.Equal(pm.sigSnap, m.Signature)
}

// PreverifyMomentum computes stateless hash and Ed25519 signature verdicts for
// m completely outside DB locks (spec/02 §4.2). Both verdicts are computed from
// the snapshots stored in the result, never from m directly, so each cached
// verdict describes exactly the field values matchesHash/matchesSig compare
// against.
func PreverifyMomentum(m *nom.Momentum) *PreverifiedMomentum {
	if m == nil {
		return nil
	}
	pm := &PreverifiedMomentum{
		Momentum:     m,
		MomentumHash: m.Hash,
		preimageSnap: snapshotHashPreimage(m),
		pubKeySnap:   append([]byte(nil), m.PublicKey...),
		sigSnap:      append([]byte(nil), m.Signature...),
	}
	pm.HashOK = pm.preimageSnap.ComputeHash() == pm.MomentumHash
	pm.ValidMask |= PreverifyHash
	if len(pm.sigSnap) > 0 && len(pm.pubKeySnap) > 0 {
		pm.SigOK = len(pm.pubKeySnap) == 32 && crypto.VerifyEd25519(pm.pubKeySnap, pm.MomentumHash[:], pm.sigSnap)
		pm.ValidMask |= PreverifySig
	}
	return pm
}

// VerifyMomentumStatic validates the stateless cryptographic invariants of m
// in exact spec/05 §3.3 order (including PR #350: non-32-byte Ed25519 public
// keys ALWAYS map to validation verdict ErrMSignatureInvalid, NEVER
// ErrVerifierInternal and NEVER panic).
func VerifyMomentumStatic(m *nom.Momentum) error {
	return VerifyMomentumStaticWithPreverified(m, nil)
}

// VerifyMomentumStaticWithPreverified validates MomentumStatic consulting an
// optional Stage-2 PreverifiedMomentum while preserving exact error precedence.
func VerifyMomentumStaticWithPreverified(m *nom.Momentum, pv *PreverifiedMomentum) error {
	if m == nil {
		return vmerr.ErrMMissing
	}
	if pv.matchesHash(m) {
		if !pv.HashOK {
			return vmerr.ErrMHashInvalid
		}
	} else if m.ComputeHash() != m.Hash {
		return vmerr.ErrMHashInvalid
	}
	if len(m.Signature) == 0 {
		return vmerr.ErrMSignatureMissing
	}
	if len(m.PublicKey) == 0 {
		return vmerr.ErrMPublicKeyMissing
	}
	if pv.matchesSig(m) {
		if !pv.SigOK {
			return vmerr.ErrMSignatureInvalid
		}
		return nil
	}
	if len(m.PublicKey) != 32 || !crypto.VerifyEd25519(m.PublicKey, m.Hash[:], m.Signature) {
		return vmerr.ErrMSignatureInvalid
	}
	return nil
}

// VerifyMomentum verifies a DetailedMomentum extending its parent momentum in
// exact spec/05 §3.3 order (steps 1..10):
//  1. getContext (ErrMNotGenesis, ErrMPrevHashMissing, ErrMPreviousMissing)
//  2. isDP = DynamicPlasmaSpork active at parent momentumStore
//  3. chainIdentifier (historical swap: ErrABChainIdentifierMissing / ErrABChainIdentifierMismatch)
//  4. version (ErrMVersionMissing, ErrMVersionInvalid)
//  5. timestamp (ErrMTimestampMissing, ErrMTimestampInTheFuture, ErrMTimestampNotIncreasing)
//  6. previous (ErrMPreviousMissing)
//  7. data (ErrMDataMustBeZero)
//  8. nextFusionPrice & nextWorkPrice (ErrMDataMustBeZero for v1, ErrMMinimumValueInvalid for v2+)
//  9. content (maxContent, 8_388_608 Protobuf cap, 1:1 headers, maxContractBlocks,
//     ValidPrice using recomputed CanonicalBasePlasma, total attributed user base
//     plasma <= MaxBasePlasmaInMomentum, NextFusionPrice/NextWorkPrice, and
//     per-address gap-free Previous() contiguity)
//  10. acknowledgementRecency (ErrMStaleAcknowledgement)
func VerifyMomentum(ctx *Context, detailed *nom.DetailedMomentum, nowUnix uint64) error {
	if detailed == nil || detailed.Momentum == nil {
		return vmerr.ErrMMissing
	}
	if ctx == nil {
		return vmerr.InternalError(chain.ErrNilStore)
	}

	m := detailed.Momentum
	params := ctx.Params()

	// Step 1: getContext.
	if m.Height == 1 {
		return vmerr.ErrMNotGenesis
	}
	if m.PreviousHash == types.ZeroHash {
		return vmerr.ErrMPrevHashMissing
	}

	momentumStore, release, err := ctx.MomentumStoreAt(m.Previous())
	if err != nil {
		if errors.Is(err, chain.ErrMomentumNotFound) {
			return vmerr.ErrMPreviousMissing
		}
		return vmerr.InternalError(err)
	}
	if momentumStore == nil {
		return vmerr.ErrMPreviousMissing
	}
	defer release()

	prevM, err := momentumStore.FrontierHeader()
	if err != nil {
		return vmerr.InternalError(err)
	}
	if prevM == nil || prevM.Identifier() != m.Previous() {
		return vmerr.ErrMPreviousMissing
	}

	// Step 2: DynamicPlasmaSpork status at parent momentum.
	isDP, err := isSporkActiveAtHeight(momentumStore, prevM.Height, types.Hash(params.Config().DynamicPlasmaSporkID))
	if err != nil {
		return vmerr.InternalError(err)
	}

	// Step 3: chainIdentifier (preserves historical swap: emits ErrABChainIdentifier*).
	if m.ChainIdentifier == 0 {
		return vmerr.ErrABChainIdentifierMissing
	}
	expectedChainID := prevM.ChainIdentifier
	if expectedChainID == 0 {
		expectedChainID = params.ChainIdentifier()
	}
	if m.ChainIdentifier != expectedChainID {
		return fmt.Errorf("%w - expected %d but received %d", vmerr.ErrABChainIdentifierMismatch, expectedChainID, m.ChainIdentifier)
	}

	// Step 4: version.
	if m.Version == 0 {
		return vmerr.ErrMVersionMissing
	}
	expectedVersion := params.Config().MomentumVersionV1
	if isDP {
		expectedVersion = params.Config().MomentumVersionV2
	}
	if m.Version != expectedVersion {
		return vmerr.ErrMVersionInvalid
	}

	// Step 5: timestamp.
	if m.TimestampUnix == 0 {
		return vmerr.ErrMTimestampMissing
	}
	maxFuture := uint64(params.Config().MaxFutureTimestampSec)
	if m.TimestampUnix > nowUnix && m.TimestampUnix-nowUnix > maxFuture {
		return vmerr.ErrMTimestampInTheFuture
	}
	if m.TimestampUnix <= prevM.TimestampUnix {
		return vmerr.ErrMTimestampNotIncreasing
	}

	// Step 6: previous.
	if prevM.Identifier() != m.Previous() {
		return vmerr.ErrMPreviousMissing
	}

	// Step 7: data.
	if len(m.Data) != 0 {
		return vmerr.ErrMDataMustBeZero
	}

	// Step 8: nextFusionPrice & nextWorkPrice.
	if m.Version < 2 {
		if m.NextFusionPrice != 0 || m.NextWorkPrice != 0 {
			// For V1 momentums, NextFusionPrice and NextWorkPrice are outside
			// Momentum.ComputeHash(), so mark as UncommittedBodyError to prevent
			// peers from blacklisting a canonical V1 momentum hash.
			return vmerr.UncommittedBodyError(vmerr.ErrMDataMustBeZero)
		}
	} else {
		if m.NextFusionPrice < pow.MinResourcePrice || m.NextWorkPrice < pow.MinResourcePrice {
			return vmerr.ErrMMinimumValueInvalid
		}
	}

	// Step 9: content.
	if err := verifyMomentumContent(momentumStore, prevM, detailed, isDP, params); err != nil {
		return wrapIfBodyTampered(detailed.AccountBlocks, err)
	}

	// Step 10: acknowledgementRecency.
	req, err := chain.NewAcknowledgementRequirement(momentumStore)
	if err != nil {
		return vmerr.InternalError(err)
	}
	if req.Active() {
		for _, blk := range detailed.AccountBlocks {
			if err := req.Check(blk); err != nil {
				if errors.Is(err, chain.ErrABMAStale) {
					return wrapIfBodyTampered(detailed.AccountBlocks, vmerr.ErrMStaleAcknowledgement)
				}
				if errors.Is(err, chain.ErrABMAMissing) {
					return wrapIfBodyTampered(detailed.AccountBlocks, fmt.Errorf("%w: %w", vmerr.ErrMStaleAcknowledgement, vmerr.ErrABMAMissing))
				}
				return vmerr.InternalError(err)
			}
		}
	}

	return nil
}

func loadPlasmaVariables(ms *chain.MomentumStore, params *common.ProtocolParams) (pow.PlasmaVariables, error) {
	raw, ok, err := ms.GetAccountStore(types.PlasmaContract).GetStorage(plasmaVariablesStorageKey)
	if err != nil {
		return pow.PlasmaVariables{}, err
	}
	if !ok {
		return pow.DefaultPlasmaVariablesFromParams(params), nil
	}
	return pow.DecodeABI(raw)
}

func mapPowBasePlasmaErr(err error) error {
	switch {
	case errors.Is(err, pow.ErrABDataTooBig):
		return vmerr.ErrABDataTooBig
	case errors.Is(err, pow.ErrABTypeUnsupported):
		return vmerr.ErrABTypeUnsupported
	case errors.Is(err, pow.ErrContractDoesntExist):
		return vmerr.ErrContractDoesntExist
	case errors.Is(err, pow.ErrContractMethodNotFound):
		return vmerr.ErrContractMethodNotFound
	default:
		return vmerr.InternalError(err)
	}
}

// VerifyDetailedContentMatch verifies positional 1:1 equality between
// detailed.Momentum.Content and detailed.AccountBlocks (same length, non-nil
// blocks, AccountBlocks[i].Header() == Content[i]).
//
// Any mismatch returns a non-verdict body-delivery error
// (IsValidationError == false, IsBodyDeliveryError == true, never wrapping
// ErrMHashInvalid or ErrMChangesHashInvalid) so a peer sending a permuted or
// mismatched body cannot poison a canonical momentum hash.
func VerifyDetailedContentMatch(detailed *nom.DetailedMomentum) error {
	if detailed == nil || detailed.Momentum == nil {
		return vmerr.ErrMMissing
	}
	m := detailed.Momentum
	if len(m.Content) != len(detailed.AccountBlocks) {
		return vmerr.UncommittedBodyError(fmt.Errorf("detailed momentum content size mismatch: headers=%d blocks=%d", len(m.Content), len(detailed.AccountBlocks)))
	}
	for i, hdr := range m.Content {
		blk := detailed.AccountBlocks[i]
		if blk == nil {
			return vmerr.UncommittedBodyError(fmt.Errorf("detailed momentum content block %d is nil", i))
		}
		if blk.Header() != hdr {
			return vmerr.UncommittedBodyError(fmt.Errorf("detailed momentum content mismatch at index %d: block=%s height=%d hash=%s, header=%s height=%d hash=%s",
				i, blk.Address, blk.Height, blk.Hash, hdr.Address, hdr.Height, hdr.Hash))
		}
	}
	return nil
}

// wrapIfBodyTampered marks a content/recency error with UncommittedBodyError
// whenever any wire-delivered AccountBlock (or descendant) in blocks fails to
// match its Content-committed Hash or carries oversized uncommitted signature /
// public-key bytes, preventing peers from blacklisting a canonical momentum hash
// by tampering with uncommitted body bytes (P4-04).
func wrapIfBodyTampered(blocks []*nom.AccountBlock, err error) error {
	if err == nil || vmerr.IsInternalError(err) || vmerr.IsBodyDeliveryError(err) {
		return err
	}
	for _, blk := range blocks {
		if blk == nil {
			return vmerr.UncommittedBodyError(err)
		}
		if blk.ComputeHash() != blk.Hash || len(blk.PublicKey) > 32 || len(blk.Signature) > 64 {
			return vmerr.UncommittedBodyError(err)
		}
		for _, d := range blk.DescendantBlocks {
			if d == nil || d.ComputeHash() != d.Hash || len(d.PublicKey) > 32 || len(d.Signature) > 64 {
				return vmerr.UncommittedBodyError(err)
			}
		}
	}
	return err
}

func verifyMomentumContent(
	momentumStore *chain.MomentumStore,
	prevM *nom.Momentum,
	detailed *nom.DetailedMomentum,
	isDP bool,
	params *common.ProtocolParams,
) error {
	m := detailed.Momentum

	var vars pow.PlasmaVariables
	maxContent := uint64(params.Config().MaxMomentumContentPreDP)
	if isDP {
		var err error
		vars, err = loadPlasmaVariables(momentumStore, params)
		if err != nil {
			return vmerr.InternalError(err)
		}
		maxContent = vars.MaxBasePlasmaInMomentum/pow.AccountBlockBasePlasma + vars.MaxBasePlasmaInMomentum/pow.EmbeddedSimplePlasma
	}

	if uint64(len(m.Content)) > maxContent {
		return vmerr.ErrMContentTooBig
	}

	// Verify exact positional equality AccountBlocks[i].Header() == Content[i]
	// BEFORE any other content work, returning a plain non-verdict error on any
	// body/content size or order mismatch (P4-04).
	if err := VerifyDetailedContentMatch(detailed); err != nil {
		return err
	}

	contractReceiveRules := vmerr.ContractReceiveRulesActiveWithParams(params, m.Height)

	if isDP {
		maxContentBytes := uint64(params.Config().MaxMomentumContentBytes)
		maxContractBlocks := vars.MaxBasePlasmaInMomentum / pow.EmbeddedSimplePlasma
		pF, pW := pow.ActivePrices(prevM.Version, prevM.NextFusionPrice, prevM.NextWorkPrice)

		// Pass 1: upfront lower-bound contentByteBound check across all blocks.
		// Excludes wire BasePlasma/TotalPlasma (which are not hash-committed and
		// are recomputed during execution) so inflated wire plasma varints cannot
		// reject a body whose canonical executed proto fits, while MomentumVM.ApplyMomentum
		// enforces the exact post-execution MaxMomentumContentBytes cap.
		var totalMinProtoBytes uint64
		for _, blk := range detailed.AccountBlocks {
			blkSz, err := blk.ProtoSizeMinExecuted()
			if err != nil {
				if errors.Is(err, nom.ErrMaxDescendantDepth) {
					return vmerr.UncommittedBodyError(vmerr.ErrMContentTooBig)
				}
				return vmerr.InternalError(err)
			}
			totalMinProtoBytes += uint64(blkSz)
			if totalMinProtoBytes > maxContentBytes {
				return vmerr.UncommittedBodyError(vmerr.ErrMContentTooBig)
			}
		}

		var contractBlockCount uint64
		var totalBasePlasma uint64
		var usedFused uint64
		var usedWork uint64

		for _, blk := range detailed.AccountBlocks {
			if types.IsEmbeddedAddress(blk.Address) {
				contractBlockCount++
				if contractBlockCount > maxContractBlocks {
					return vmerr.ErrMContractBlocksTooMany
				}
				continue
			}

			// Never trust wire blk.BasePlasma: recompute canonical base plasma
			// at blk.MomentumAcknowledged (spec/05 §3.3 #9).
			canonicalMA, err := momentumStore.IsCanonical(blk.MomentumAcknowledged)
			if err != nil {
				return vmerr.InternalError(err)
			}
			if !canonicalMA {
				return fmt.Errorf("%w: %w", vmerr.ErrMStaleAcknowledgement, vmerr.ErrABMAMissing)
			}
			mask, err := sporkMaskAtHeight(momentumStore, blk.MomentumAcknowledged.Height, params)
			if err != nil {
				return vmerr.InternalError(err)
			}
			canonicalBase, err := pow.GetBasePlasmaForAccountBlock(blk, mask)
			if err != nil {
				return mapPowBasePlasmaErr(err)
			}

			if !pow.ValidPrice(blk.FusedPlasma, blk.Difficulty, canonicalBase, pF, pW, true) {
				return vmerr.ErrMBlockPriceTooSmall
			}

			bf, bw := pow.ComputeBasePlasma(false, blk.FusedPlasma, blk.Difficulty, canonicalBase, pF, pW, true)
			if totalBasePlasma > math.MaxUint64-canonicalBase || totalBasePlasma+canonicalBase > vars.MaxBasePlasmaInMomentum {
				return vmerr.ErrMContentTooBig
			}
			totalBasePlasma += canonicalBase
			usedFused += bf
			usedWork += bw
		}

		computedFusion := pow.NextResourcePrice(pF, usedFused, vars.FusedPlasmaTarget, vars)
		if m.NextFusionPrice != computedFusion {
			return fmt.Errorf("have %d, want %d: %w", computedFusion, m.NextFusionPrice, vmerr.ErrMFusionPriceMismatch)
		}
		computedWork := pow.NextResourcePrice(pW, usedWork, vars.PowPlasmaTarget, vars)
		if m.NextWorkPrice != computedWork {
			return fmt.Errorf("have %d, want %d: %w", computedWork, m.NextWorkPrice, vmerr.ErrMWorkPriceMismatch)
		}
	}

	// Verify per-address gap-free Previous() contiguity strictly in Content order
	// (guaranteed equal to AccountBlocks order by VerifyDetailedContentMatch).
	return verifyPerAddressContiguity(momentumStore, detailed.AccountBlocks, contractReceiveRules)
}

func isBatchedContractSend(blk *nom.AccountBlock) bool {
	return blk != nil && blk.BlockType == nom.BlockTypeContractSend && types.IsEmbeddedAddress(blk.Address)
}

func leafPrevious(blk *nom.AccountBlock) (types.HashHeight, bool) {
	cur := blk
	for len(cur.DescendantBlocks) > 0 {
		if cur.DescendantBlocks[0] == nil {
			return types.ZeroHashHeight, false
		}
		cur = cur.DescendantBlocks[0]
	}
	if cur.Height == 0 {
		return types.ZeroHashHeight, false
	}
	return cur.Previous(), true
}

func verifyPerAddressContiguity(ms *chain.MomentumStore, blocks []*nom.AccountBlock, contractReceiveRules bool) error {
	if len(blocks) == 0 {
		return nil
	}
	frontiers := make(map[types.Address]types.HashHeight, len(blocks))
	for _, blk := range blocks {
		if isBatchedContractSend(blk) {
			continue
		}
		expectedPrev, ok := frontiers[blk.Address]
		if !ok {
			var err error
			expectedPrev, err = ms.GetAccountStore(blk.Address).Identifier()
			if err != nil {
				return vmerr.InternalError(err)
			}
		}

		if len(blk.DescendantBlocks) > 0 {
			if blk.BlockType != nom.BlockTypeContractReceive {
				return vmerr.ErrABDescendantMustBeZero
			}
			if contractReceiveRules {
				for _, desc := range blk.DescendantBlocks {
					if desc == nil || desc.Height == 0 {
						return vmerr.DescendantVerifyError(vmerr.ErrABMHeightMissing)
					}
					if desc.Address != blk.Address || desc.Previous() != expectedPrev {
						return vmerr.DescendantVerifyError(vmerr.ErrABPreviousMissing)
					}
					expectedPrev = desc.Identifier()
				}
			} else {
				leafPrev, valid := leafPrevious(blk)
				if !valid {
					return vmerr.DescendantVerifyError(vmerr.ErrABMHeightMissing)
				}
				if leafPrev != expectedPrev {
					return vmerr.ErrABPreviousMissing
				}
				frontiers[blk.Address] = blk.Identifier()
				continue
			}
		}

		if blk.Height == 0 {
			return vmerr.ErrABMHeightMissing
		}
		if blk.Previous() != expectedPrev {
			return vmerr.ErrABPreviousMissing
		}
		frontiers[blk.Address] = blk.Identifier()
	}
	return nil
}

// VerifyMomentumTransaction verifies a MomentumTransaction in exact spec/05 §3.3 order:
//  1. PatchHash(tx.Changes) == tx.Momentum.ChangesHash (ErrMChangesHashInvalid).
//  2. VerifyMomentumStatic(tx.Momentum) (using Stage-2 PreverifiedMomentum if attached).
//  3. sealVerifier.VerifySeal(parent, tx.Momentum) (ErrMProducerInvalid).
func VerifyMomentumTransaction(
	ctx *Context,
	tx *chain.MomentumTransaction,
	sealVerifier engine.SealVerifier,
) error {
	if tx == nil || tx.Detailed == nil || tx.Detailed.Momentum == nil {
		return vmerr.ErrMMissing
	}
	m := tx.Detailed.Momentum

	// Step 1: PatchHash(tx.Changes) == tx.Momentum.ChangesHash.
	var computedChangesHash types.Hash
	if tx.Changes != nil {
		computedChangesHash = tx.Changes.PatchHash()
	} else {
		computedChangesHash = storage.NewPatch().PatchHash()
	}
	if computedChangesHash != m.ChangesHash {
		return vmerr.ErrMChangesHashInvalid
	}

	// Step 2: MomentumStatic (with optional Stage-2 PreverifiedMomentum).
	var pm *PreverifiedMomentum
	if ctx != nil {
		pm = ctx.preverifiedMom
	}
	if err := VerifyMomentumStaticWithPreverified(m, pm); err != nil {
		return err
	}

	// Step 3: Consensus producer / seal verification against parent MomentumStore.
	if sealVerifier == nil {
		return vmerr.InternalError(engine.ErrConsensusEngineUnavailable)
	}
	if ctx == nil {
		return vmerr.InternalError(chain.ErrNilStore)
	}
	parent, release, err := ctx.MomentumStoreAt(m.Previous())
	if err != nil {
		if errors.Is(err, chain.ErrMomentumNotFound) {
			return vmerr.ErrMPreviousMissing
		}
		return vmerr.InternalError(err)
	}
	if parent == nil {
		return vmerr.ErrMPreviousMissing
	}
	defer release()

	if err := sealVerifier.VerifySeal(parent, m); err != nil {
		if errors.Is(err, engine.ErrMProducerInvalid) || errors.Is(err, vmerr.ErrMProducerInvalid) {
			return vmerr.ErrMProducerInvalid
		}
		return vmerr.InternalError(err)
	}
	return nil
}
