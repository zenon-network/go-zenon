package verifier

import (
	"fmt"
	"time"

	"github.com/inconshreveable/log15"
	"github.com/pkg/errors"

	"github.com/zenon-network/go-zenon/chain"
	"github.com/zenon-network/go-zenon/chain/nom"
	"github.com/zenon-network/go-zenon/chain/store"
	"github.com/zenon-network/go-zenon/common"
	"github.com/zenon-network/go-zenon/common/db"
	"github.com/zenon-network/go-zenon/common/types"
	"github.com/zenon-network/go-zenon/consensus"
	"github.com/zenon-network/go-zenon/dp"
	"github.com/zenon-network/go-zenon/vm/constants"
	"github.com/zenon-network/go-zenon/vm/embedded/definition"
	"github.com/zenon-network/go-zenon/wallet"
)

// MomentumVerifier validates momentums. Momentum checks the momentum's
// fields and the account-blocks it contains; MomentumTransaction validates
// the changes-hash, hash, signature and elected producer once the momentum
// has been embedded in a transaction. Genesis momentums (height 1) are
// rejected here, as they are produced only during chain bootstrap.
type MomentumVerifier interface {
	Momentum(momentum *nom.DetailedMomentum) error
	MomentumTransaction(transaction *nom.MomentumTransaction) error
}

type momentumVerifier struct {
	log                 log15.Logger
	chain               chain.Chain
	consensus           consensus.Consensus
	canonicalBasePlasma CanonicalBasePlasmaFunc
}

func (mv *momentumVerifier) getContext(momentum *nom.Momentum) (store.Momentum, error) {
	if momentum.Height == 1 {
		return nil, ErrMNotGenesis
	}
	if momentum.PreviousHash.IsZero() {
		return nil, ErrMPrevHashMissing
	}

	momentumStore := mv.chain.GetMomentumStore(momentum.Previous())
	if momentumStore == nil {
		return nil, ErrMPreviousMissing
	}
	return momentumStore, nil
}
func (mv *momentumVerifier) Momentum(detailed *nom.DetailedMomentum) error {
	momentumStore, err := mv.getContext(detailed.Momentum)
	if err != nil {
		return err
	}

	return (&rawMomentumVerifier{
		momentum:            detailed.Momentum,
		accountBlocks:       detailed.AccountBlocks,
		momentumStore:       momentumStore,
		chain:               mv.chain,
		canonicalBasePlasma: mv.canonicalBasePlasma,
	}).all()
}
func (mv *momentumVerifier) MomentumTransaction(transaction *nom.MomentumTransaction) error {
	return (&momentumTransactionVerifier{
		transaction: transaction,
		consensus:   mv.consensus,
	}).all()
}

// NewMomentumVerifier returns a MomentumVerifier that resolves momentum
// stores from chain and uses consensus to confirm the elected producer of
// each momentum transaction.
func NewMomentumVerifier(chain chain.Chain, consensus consensus.Consensus, canonicalBasePlasma CanonicalBasePlasmaFunc) MomentumVerifier {
	return &momentumVerifier{
		log:                 common.VerifierLogger.New("type", "momentum"),
		chain:               chain,
		consensus:           consensus,
		canonicalBasePlasma: canonicalBasePlasma,
	}
}

// MaxMomentumContentBytes is the cumulative protobuf-serialized size limit
// for all account blocks listed in a momentum's content. The pillar content
// selector enforces the same budget so the producer never emits a momentum
// the verifier would reject. It is well under ProtocolMaxMsgSize (10 MiB)
// so that a DetailedMomentum carrying these blocks always fits in a single
// protocol message.
const MaxMomentumContentBytes = 8 * 1024 * 1024 // 8 MiB

type rawMomentumVerifier struct {
	momentum            *nom.Momentum
	accountBlocks       []*nom.AccountBlock
	momentumStore       store.Momentum
	chain               chain.Chain
	canonicalBasePlasma CanonicalBasePlasmaFunc
}

func (rmv *rawMomentumVerifier) all() error {
	isDynamicPlasmaActive, err := rmv.momentumStore.IsSporkActive(types.DynamicPlasmaSpork)
	if err != nil {
		return err
	}
	if err := rmv.chainIdentifier(); err != nil {
		return err
	}
	if err := rmv.version(isDynamicPlasmaActive); err != nil {
		return err
	}
	if err := rmv.timestamp(); err != nil {
		return err
	}
	if err := rmv.previous(); err != nil {
		return err
	}
	if err := rmv.data(); err != nil {
		return err
	}
	if err := rmv.nextFusionPrice(); err != nil {
		return err
	}
	if err := rmv.nextWorkPrice(); err != nil {
		return err
	}
	if err := rmv.content(isDynamicPlasmaActive); err != nil {
		return err
	}
	if err := rmv.acknowledgementRecency(rmv.accountBlocks); err != nil {
		return err
	}
	return nil
}
func (rmv *rawMomentumVerifier) chainIdentifier() error {
	if rmv.momentum.ChainIdentifier == 0 {
		return ErrABChainIdentifierMissing
	}
	if rmv.momentum.ChainIdentifier != rmv.momentumStore.ChainIdentifier() {
		return fmt.Errorf("%w - expected %v but received %v", ErrABChainIdentifierMismatch, rmv.momentumStore.ChainIdentifier(), rmv.momentum.ChainIdentifier)
	}
	return nil
}
func (rmv *rawMomentumVerifier) version(isDynamicPlasmaActive bool) error {
	if rmv.momentum.Version == 0 {
		return ErrMVersionMissing
	}
	if isDynamicPlasmaActive {
		if rmv.momentum.Version != 2 {
			return ErrMVersionInvalid
		}
	} else {
		if rmv.momentum.Version != 1 {
			return ErrMVersionInvalid
		}
	}
	return nil
}

// MomentumTimestamp verifies a candidate momentum's timestamp against the
// local clock (+10s allowance) and strictly increasing relative to the
// frontier momentum in previousStore. Callers must ensure momentum.Timestamp
// is initialized (e.g. via EnsureCache).
func MomentumTimestamp(momentum *nom.Momentum, previousStore store.Momentum) error {
	if momentum.Timestamp.Unix() == 0 {
		return ErrMTimestampMissing
	}
	if momentum.Timestamp.After(time.Now().Add(time.Second * 10)) {
		return ErrMTimestampInTheFuture
	}

	previous, err := previousStore.GetFrontierMomentum()
	if err != nil {
		return InternalError(err)
	}
	if previous.TimestampUnix >= momentum.TimestampUnix {
		return ErrMTimestampNotIncreasing
	}
	return nil
}

func (rmv *rawMomentumVerifier) timestamp() error {
	return MomentumTimestamp(rmv.momentum, rmv.momentumStore)
}
func (rmv *rawMomentumVerifier) previous() error {
	// for consistency, check again
	if rmv.momentum.Height == 1 {
		return ErrMNotGenesis
	}
	if rmv.momentum.PreviousHash.IsZero() {
		return ErrMPrevHashMissing
	}

	previous, err := rmv.momentumStore.GetFrontierMomentum()
	if err != nil {
		return InternalError(err)
	}
	if rmv.momentum.Previous() != previous.Identifier() {
		return ErrMPreviousMissing
	}
	return nil
}
func (rmv *rawMomentumVerifier) data() error {
	if len(rmv.momentum.Data) != 0 {
		return ErrMDataMustBeZero
	}
	return nil
}
func (rmv *rawMomentumVerifier) nextFusionPrice() error {
	if rmv.momentum.Version == 1 && rmv.momentum.NextFusionPrice != 0 {
		return ErrMDataMustBeZero
	} else if rmv.momentum.Version >= 2 && rmv.momentum.NextFusionPrice < dp.MinResourcePrice {
		return ErrMMinimumValueInvalid
	}
	return nil
}
func (rmv *rawMomentumVerifier) nextWorkPrice() error {
	if rmv.momentum.Version == 1 && rmv.momentum.NextWorkPrice != 0 {
		return ErrMDataMustBeZero
	} else if rmv.momentum.Version >= 2 && rmv.momentum.NextWorkPrice < dp.MinResourcePrice {
		return ErrMMinimumValueInvalid
	}
	return nil
}

// MaxMomentumContent is the most account blocks a momentum extending the
// store's frontier may list. Before dynamic plasma it is a fixed count; once
// the spork is active it is derived from the per-momentum plasma budget plus
// the contract-block cap, since there is no fixed block count there. The
// verifier applies it to the momentum's content; the chain bridge applies it
// to a momentum's prefetched blocks before any of them reaches the pool.
func MaxMomentumContent(momentumStore store.Momentum) (uint64, error) {
	isDynamicPlasmaActive, err := momentumStore.IsSporkActive(types.DynamicPlasmaSpork)
	if err != nil {
		return 0, err
	}
	if !isDynamicPlasmaActive {
		return uint64(chain.MaxAccountBlocksInMomentum), nil
	}
	config, err := momentumStore.GetPlasmaVariables()
	if err != nil {
		return 0, err
	}
	return maxContentUnderPlasma(config), nil
}

// maxContentUnderPlasma is the block count the plasma budget allows: the
// user blocks the base-plasma budget pays for plus the contract-block cap.
func maxContentUnderPlasma(config *definition.PlasmaVariables) uint64 {
	return config.MaxBasePlasmaInMomentum/constants.AccountBlockBasePlasma + dp.MaxContractBlocks(config)
}

// contentByteBound rejects a momentum whose prefetched account blocks
// exceed MaxMomentumContentBytes in cumulative protobuf-serialized size.
// It runs before any per-block matching or price work so an oversized
// momentum is caught early. Note that on the sync path the account blocks
// have already been applied to the pool by the time content() runs; the
// early placement saves matching and price work, not the pool application.
func (rmv *rawMomentumVerifier) contentByteBound() error {
	var total int
	for _, block := range rmv.accountBlocks {
		if block == nil {
			continue
		}
		size, err := block.Serialize()
		if err != nil {
			return InternalError(err)
		}
		total += len(size)
		if total > MaxMomentumContentBytes {
			return ErrMContentTooBig
		}
	}
	return nil
}

func (rmv *rawMomentumVerifier) content(isDynamicPlasmaActive bool) error {
	// Cheap upper bound on content size before any allocation sized from
	// attacker-supplied content. On the legacy path this is a fixed
	// constant; on the dynamic-plasma path it's derived from the
	// per-momentum plasma cap plus the contract-block count cap, since
	// there's no fixed block count there. The same rule is exported as
	// MaxMomentumContent for callers that apply it before the verifier.
	var config *definition.PlasmaVariables
	maxContent := uint64(chain.MaxAccountBlocksInMomentum)
	if isDynamicPlasmaActive {
		var err error
		config, err = rmv.momentumStore.GetPlasmaVariables()
		if err != nil {
			return err
		}
		maxContent = maxContentUnderPlasma(config)
	}
	if uint64(len(rmv.momentum.Content)) > maxContent {
		return ErrMContentTooBig
	}

	if isDynamicPlasmaActive {
		if err := rmv.contentByteBound(); err != nil {
			return err
		}
	}

	blocksLookup := make(map[types.HashHeight]*nom.AccountBlock, len(rmv.accountBlocks))

	// insert all account-blocks in lookup map, rejecting duplicates so a repeated block can't be
	// counted twice for dynamic-plasma price accounting while collapsing back to one entry here
	for _, block := range rmv.accountBlocks {
		if block == nil {
			return errors.Errorf("prefetched account-block is nil")
		}
		identifier := block.Identifier()
		if _, ok := blocksLookup[identifier]; ok {
			return errors.Errorf("duplicate prefetched account-block: %v", identifier)
		}
		blocksLookup[identifier] = block
	}

	// Multisig authorisation is verified LIVE against the policy active at this momentum's inclusion
	// height. momentumStore is the committed state as of the previous momentum, so the read is
	// deterministic and identical on every node. This is the single authoritative authorisation gate
	// for multisig account blocks.
	var registry db.DB
	policyCache := make(map[types.Address]*definition.MultisigPolicy)
	for _, block := range rmv.accountBlocks {
		if types.IsMultisigAddress(block.Address) {
			if registry == nil {
				registry = rmv.momentumStore.GetAccountStore(types.MultisigContract).Storage()
			}
			var sigs [][]byte
			if block.MultisigAuth != nil {
				sigs = block.MultisigAuth.Signatures
			}
			policy, ok := policyCache[block.Address]
			if !ok {
				rec, err := definition.GetMultisigRecord(registry, block.Address)
				common.DealWithErr(err)
				policy = definition.ActivePolicyAtHeight(rec, rmv.momentum.Height)
				policyCache[block.Address] = policy
			}
			if !definition.VerifyThresholdSignatures(policy, block.Hash.Bytes(), sigs) {
				return errors.Errorf("multisig block authorization does not satisfy policy active at inclusion height")
			}
		}
	}

	// sizes are the same
	if len(blocksLookup) != len(rmv.momentum.Content) {
		return errors.Errorf("momentum content size is different than the size of the prefetched account-blocks")
	}

	// resolve each content header to its account-block once, in content order, consuming the lookup
	// entry as it's matched so a duplicate content header can't resolve to the same block twice
	orderedBlocks := make([]*nom.AccountBlock, len(rmv.momentum.Content))
	for index, header := range rmv.momentum.Content {
		identifier := header.Identifier()
		block, ok := blocksLookup[identifier]
		if !ok || block.Address != header.Address {
			return errors.Errorf("content header has no matching account-block")
		}
		delete(blocksLookup, identifier)
		orderedBlocks[index] = block
	}
	if len(blocksLookup) != 0 {
		return errors.Errorf("prefetched account-blocks contain entries not referenced by momentum content")
	}

	if isDynamicPlasmaActive {
		previousMomentum, err := rmv.momentumStore.GetMomentumByHash(rmv.momentum.PreviousHash)
		if err != nil {
			return err
		}

		plasma := dp.NewDynamicPlasma(previousMomentum, config)
		contractBlockCount := uint64(0)
		basePlasma := types.BasePlasma{Fusion: 0, Pow: 0}
		for _, block := range orderedBlocks {
			if types.IsEmbeddedAddress(block.Address) {
				contractBlockCount++
				if contractBlockCount > plasma.MaxContractBlocksInMomentum() {
					return errors.Wrapf(ErrMContractBlocksTooMany, "%d exceeds %d", contractBlockCount, plasma.MaxContractBlocksInMomentum())
				}
			} else {
				canonical, err := rmv.canonicalBasePlasma(rmv.chain, block)
				if err != nil {
					return err
				}
				// Verify using a local copy priced at the canonical
				// BasePlasma rather than mutating the caller's block: the
				// caller owns detailed.AccountBlocks, and nothing here
				// needs the field to persist past this check (the VM
				// already set it to this same canonical value earlier,
				// when the block was applied).
				priced := *block
				priced.BasePlasma = canonical
				if !plasma.ValidPrice(&priced) {
					return ErrMBlockPriceTooSmall
				}
				basePlasma.Add(plasma.ComputeBasePlasma(&priced))
				if basePlasma.Total() > config.MaxBasePlasmaInMomentum {
					return ErrMContentTooBig
				}
			}
		}

		nextFusionPrice := plasma.NextFusionPrice(basePlasma.Fusion)
		if nextFusionPrice != rmv.momentum.NextFusionPrice {
			return errors.Wrapf(ErrMFusionPriceMismatch, "have %d, want %d", nextFusionPrice, rmv.momentum.NextFusionPrice)
		}

		nextWorkPrice := plasma.NextWorkPrice(basePlasma.Pow)
		if nextWorkPrice != rmv.momentum.NextWorkPrice {
			return errors.Wrapf(ErrMWorkPriceMismatch, "have %d, want %d", nextWorkPrice, rmv.momentum.NextWorkPrice)
		}
	}

	// account identifiers make sense when 'applying' blocks; i.e: all pairs of (previous, identifier) match
	// Note: use prefetched blocks to get block.previous
	// Note: at this point, we don't care if account-blocks are valid or not, just that the momentum contains all the
	// blocks and the headers are put in a valid order, since the pillar selects which blocks and in which order
	// are inserted in the momentum
	heads := make(map[types.Address]types.HashHeight)
	for index, header := range rmv.momentum.Content {
		previous, ok := heads[header.Address]
		if !ok {
			pastFrontier, err := rmv.momentumStore.GetFrontierAccountBlock(header.Address)
			if err != nil {
				return InternalError(err)
			}
			if pastFrontier == nil {
				previous = types.ZeroHashHeight
			} else {
				previous = pastFrontier.Identifier()
			}
		}

		block := orderedBlocks[index]
		if isBatched(block) {
			continue
		}

		if block.Previous() != previous {
			return errors.Errorf("gap in previous Expected %v but got %v", previous, block.Previous())
		}

		heads[header.Address] = block.Identifier()
	}

	return nil
}

// acknowledgementRecency applies the acknowledgement recency rule
// (chain.AcknowledgementRequirement) to the momentum's user blocks, which
// content has already matched one to one against the momentum's content
// headers: once
// DynamicPlasmaSpork is enforced at the parent, each must
// acknowledge a momentum at which every spork enforced at the parent is
// already enforced. Both the parent and every acknowledgement are fixed by
// canonical identifiers, so the answer does not depend on the verifying
// node's own frontier. Embedded blocks are exempt. A store that cannot be
// read fails the momentum.
func (rmv *rawMomentumVerifier) acknowledgementRecency(blocks []*nom.AccountBlock) error {
	var cacheAt chain.CacheStoreAt
	if rmv.chain != nil {
		cacheAt = rmv.chain.GetCacheStore
	}
	requirement, err := chain.NewAcknowledgementRequirement(rmv.momentumStore, cacheAt)
	if err != nil {
		return InternalError(err)
	}
	for _, block := range blocks {
		if err := requirement.Check(block); err != nil {
			if chain.IsAcknowledgementRejection(err) {
				return fmt.Errorf("%w - account-block %v: %v", ErrMStaleAcknowledgement, block.Header(), err)
			}
			return InternalError(err)
		}
	}
	return nil
}

type momentumTransactionVerifier struct {
	transaction *nom.MomentumTransaction
	consensus   consensus.Consensus
}

func (mv *momentumTransactionVerifier) all() error {
	if err := mv.changesHash(mv.transaction); err != nil {
		return err
	}
	if err := MomentumStatic(mv.transaction.Momentum); err != nil {
		return err
	}
	if err := mv.producer(mv.transaction); err != nil {
		return err
	}
	return nil
}

// MomentumStatic runs the checks that need no chain state: the advertised
// hash matches the content, and the signature verifies under the public key
// the momentum carries. Whether that key belongs to the producer elected for
// the momentum's slot depends on chain state and is checked separately.
func MomentumStatic(momentum *nom.Momentum) error {
	if momentum == nil {
		return errors.Errorf("missing momentum")
	}
	if momentum.ComputeHash() != momentum.Hash {
		return ErrMHashInvalid
	}
	if len(momentum.Signature) == 0 {
		return ErrMSignatureMissing
	}
	if len(momentum.PublicKey) == 0 {
		return ErrMPublicKeyMissing
	}
	isVerified, err := wallet.VerifySignature(momentum.PublicKey, momentum.Hash.Bytes(), momentum.Signature)
	if err != nil {
		// VerifySignature errors only on a public key that is not the
		// ed25519 size, a deterministic property of the momentum's bytes,
		// so it is a validation verdict like a signature that does not
		// verify (matching the account-block verifier), not an internal
		// failure.
		return ErrMSignatureInvalid
	}
	if !isVerified {
		return ErrMSignatureInvalid
	}
	return nil
}
func (mv *momentumTransactionVerifier) changesHash(transaction *nom.MomentumTransaction) error {
	computedHash := db.PatchHash(transaction.Changes)
	if computedHash != transaction.Momentum.ChangesHash {
		log.Info("changes-hash differ", "expected", computedHash, "got-instead", transaction.Momentum.ChangesHash)
		return ErrMChangesHashInvalid
	}
	return nil
}
func (mv *momentumTransactionVerifier) producer(transaction *nom.MomentumTransaction) error {
	// MomentumTransaction producer
	result, err := mv.consensus.VerifyMomentumProducer(transaction.Momentum)
	if err != nil {
		return InternalError(err)
	} else if !result {
		return ErrMProducerInvalid
	}
	return nil
}
