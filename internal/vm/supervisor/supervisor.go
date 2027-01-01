package supervisor

import (
	"fmt"

	"github.com/zenon-network/go-zenon/internal/chain"
	"github.com/zenon-network/go-zenon/internal/chain/cache"
	"github.com/zenon-network/go-zenon/internal/common"
	"github.com/zenon-network/go-zenon/internal/consensus/engine"
	"github.com/zenon-network/go-zenon/internal/nom"
	"github.com/zenon-network/go-zenon/internal/types"
	"github.com/zenon-network/go-zenon/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon/internal/vm/verifier"
	"github.com/zenon-network/go-zenon/internal/vm/vmerr"
)

// SupervisorConfig configures a stateless Supervisor instance (OWNERSHIP.tsv line 18).
type SupervisorConfig struct {
	Registry   *ContractRegistry
	Params     *common.ProtocolParams
	EpochStats engine.EpochStatsProvider
	ChainCache *cache.ChainCache
}

// ApplyOptions controls verification and execution flags for Supervisor.ApplyBlock
// and Supervisor.VerifyAndApplyContractReceive.
type ApplyOptions struct {
	// StrictPoW enforces mempool PoW caps (true for external mempool admission,
	// false for in-momentum verification with PR #346 legacy PoW support).
	StrictPoW bool
	// ContractReceiveRules enforces post-14,567,887 ContractReceive plasma and
	// descendant verification rules (spec/05 §1.3, §3.2).
	ContractReceiveRules bool
	// External enforces post-execution hash re-check (postExecHash == preExecHash,
	// rejecting dirty ABI padding / mutated block.Data with ErrABHashInvalid)
	// and full AccountBlockTransaction verification.
	External bool
	// SkipVerify skips verifier.VerifyAccountBlock and VerifyAccountBlockTransaction
	// when the caller has already run verification or is locally authoring blocks.
	SkipVerify bool
	// StoreLoader optionally supplies historical MomentumStore snapshots for
	// plasma lookup when ChainCache is nil.
	StoreLoader verifier.MomentumStoreLoader
	// MomentumStore optionally pins the immutable parent MomentumStore snapshot
	// used for global VM reads (baseline ChainPlasma, fused QSR, mailboxes,
	// confirmations, sporks) independently of vctx's per-account staging overlay.
	MomentumStore *chain.MomentumStore
}

// DefaultApplyOptions returns the strict standalone admission options for an
// external account block (StrictPoW=true, ContractReceiveRules=true, External=true).
func DefaultApplyOptions() ApplyOptions {
	return ApplyOptions{
		StrictPoW:            true,
		ContractReceiveRules: true,
		External:             true,
	}
}

// Supervisor is the stateless Layer 6 VM dispatcher (OWNERSHIP.tsv line 18).
// It owns no mutable state, recovers any VM/contract panic into vmerr.ErrVmRunPanic,
// enforces canonical ABI repacking hash checks (PR #339), and classifies
// external ContractReceive mismatches per Issue #239.
type Supervisor struct {
	vm         *VM
	params     *common.ProtocolParams
	epochStats engine.EpochStatsProvider
	chainCache *cache.ChainCache
}

// NewSupervisor constructs a stateless Supervisor from cfg.
func NewSupervisor(cfg SupervisorConfig) *Supervisor {
	params := abi_common.ResolveParams(cfg.Params)
	reg := cfg.Registry
	if reg == nil {
		reg = NewDefaultRegistry(params)
	}
	return &Supervisor{
		vm:         NewVM(reg),
		params:     params,
		epochStats: cfg.EpochStats,
		chainCache: cfg.ChainCache,
	}
}

// VM returns the underlying stateless VM instance.
func (s *Supervisor) VM() *VM { return s.vm }

// Registry returns the immutable ContractRegistry.
func (s *Supervisor) Registry() *ContractRegistry { return s.vm.Registry() }

// Params returns the immutable ProtocolParams.
func (s *Supervisor) Params() *common.ProtocolParams { return s.params }

// runSafe executes fn and converts any panic into an error wrapping vmerr.ErrVmRunPanic.
func runSafe(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", vmerr.ErrVmRunPanic, r)
		}
	}()
	return fn()
}

// ApplyBlock verifies and executes a user or contract account block against vctx,
// returning the executed AccountBlockTransaction (with canonical Changes and
// ChangesHash) without mutating caller-owned stores.
//
// For external user blocks (opts.External == true):
//  1. Runs verifier.VerifyAccountBlock (unless opts.SkipVerify).
//  2. Executes EnoughPlasma + ApplySend / ApplyReceive inside panic recovery.
//  3. Verifies postExecHash == preExecHash (rejecting dirty ABI scalar padding
//     or pre-DP trailing bytes mutated by canonical repacking with ErrABHashInvalid).
//  4. Runs verifier.VerifyAccountBlockTransaction (unless opts.SkipVerify).
//
// For ContractReceive blocks, delegates to VerifyAndApplyContractReceive.
func (s *Supervisor) ApplyBlock(
	vctx *verifier.Context,
	block *nom.AccountBlock,
	opts ApplyOptions,
) (*chain.AccountBlockTransaction, error) {
	if block == nil {
		return nil, vmerr.InternalError(nom.ErrNilAccountBlock)
	}
	if vctx == nil {
		return nil, vmerr.InternalError(chain.ErrNilStore)
	}

	if block.BlockType == nom.BlockTypeContractReceive {
		return s.VerifyAndApplyContractReceive(vctx, block, opts)
	}

	work := block.Copy()
	preExecHash := work.Hash

	if !opts.SkipVerify {
		if err := verifier.VerifyAccountBlock(vctx, block, opts.StrictPoW); err != nil {
			return nil, err
		}
		if opts.External {
			// Run transaction-level verification (hash, signature, producer,
			// plasmaFields, descendants) BEFORE building the VM context and
			// executing contract send validation (P4-06).
			verifyTx := &chain.AccountBlockTransaction{Block: block}
			if err := verifier.VerifyAccountBlockTransaction(vctx, verifyTx, opts.ContractReceiveRules, opts.StrictPoW); err != nil {
				return nil, err
			}
		}
	}

	frontierStore, releaseFrontier, err := vctx.FrontierStore()
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	defer releaseFrontier()

	baseAS, releaseAS, err := vctx.AccountStoreAt(frontierStore, work.Address, work.Previous())
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	if baseAS == nil {
		releaseAS()
		return nil, vmerr.ErrABPreviousMissing
	}
	defer releaseAS()

	vmMomStore := frontierStore
	if opts.MomentumStore != nil {
		vmMomStore = opts.MomentumStore
	}
	vmCtx := NewAccountVmContext(AccountVmContextConfig{
		Address:          work.Address,
		BaseAccountStore: baseAS,
		MomentumStore:    vmMomStore,
		Block:            work,
		SporkHeight:      work.MomentumAcknowledged.Height,
		Params:           s.effectiveParams(vctx),
		EpochStats:       s.epochStats,
		ChainCache:       s.chainCache,
		StoreLoader:      s.effectiveStoreLoader(vctx, opts.StoreLoader),
	})
	defer vmCtx.Release()

	execErr := runSafe(func() error {
		if err := s.vm.EnoughPlasma(vmCtx, work); err != nil {
			return err
		}
		switch work.BlockType {
		case nom.BlockTypeUserSend:
			return s.vm.ApplySend(vmCtx, work)
		case nom.BlockTypeUserReceive:
			return s.vm.ApplyReceive(vmCtx, work)
		default:
			return vmerr.ErrABTypeUnsupported
		}
	})
	if execErr != nil {
		return nil, execErr
	}
	if sporkErr := vmCtx.SporkErr(); sporkErr != nil {
		return nil, vmerr.InternalError(sporkErr)
	}

	changes := vmCtx.Changes()
	if !opts.External {
		work.ChangesHash = changes.PatchHash()
	}
	tx := &chain.AccountBlockTransaction{
		Block:   work,
		Changes: changes,
	}

	if opts.External {
		// External block hash re-check (spec/05 §4 #2, PR #339, P4-06):
		// preserve ErrABHashMissing when Hash == ZeroHash, and re-run
		// transaction verification ONLY when execution mutated the block hash
		// (e.g. canonical ABI repacking stripping dirty scalar padding or
		// pre-DP trailing bytes), rejecting with ErrABHashInvalid.
		if preExecHash == types.ZeroHash {
			return nil, vmerr.ErrABHashMissing
		}
		if work.ComputeHash() != preExecHash {
			if !opts.SkipVerify {
				if err := verifier.VerifyAccountBlockTransaction(vctx, tx, opts.ContractReceiveRules, opts.StrictPoW); err != nil {
					return nil, err
				}
			}
			return nil, vmerr.ErrABHashInvalid
		}
	}

	return tx, nil
}

// GenerateContractReceive deterministically executes an embedded contract's
// receive of fromBlockHash (at targetMA, defaulting to sendBlock's confirmation
// momentum) inside panic recovery and returns the generated AccountBlockTransaction
// plus any business-logic rollback cause.
func (s *Supervisor) GenerateContractReceive(
	vctx *verifier.Context,
	contractAddr types.Address,
	fromBlockHash types.Hash,
	targetMA types.HashHeight,
	storeLoader verifier.MomentumStoreLoader,
) (tx *chain.AccountBlockTransaction, rollbackCause error, fatalErr error) {
	if vctx == nil {
		return nil, nil, vmerr.InternalError(chain.ErrNilStore)
	}
	if !types.IsEmbeddedAddress(contractAddr) {
		return nil, nil, vmerr.ErrNotContractAddress
	}

	frontierStore, releaseFrontier, err := vctx.FrontierStore()
	if err != nil {
		return nil, nil, vmerr.InternalError(err)
	}
	defer releaseFrontier()

	var baseAS *chain.AccountStore
	if ap := vctx.AccountPool(); ap != nil {
		poolAS, releaseAS := ap.GetFrontierAccountStore(contractAddr)
		if releaseAS != nil {
			defer releaseAS()
		}
		baseAS = poolAS
	}
	if baseAS == nil {
		baseAS = frontierStore.GetAccountStore(contractAddr)
	}
	vmCtx := NewAccountVmContext(AccountVmContextConfig{
		Address:          contractAddr,
		BaseAccountStore: baseAS,
		MomentumStore:    frontierStore,
		SporkHeight:      targetMA.Height,
		Params:           s.effectiveParams(vctx),
		EpochStats:       s.epochStats,
		ChainCache:       s.chainCache,
		StoreLoader:      s.effectiveStoreLoader(vctx, storeLoader),
	})
	defer vmCtx.Release()

	var genTx *chain.AccountBlockTransaction
	var rbCause error
	execErr := runSafe(func() error {
		var fErr error
		genTx, rbCause, fErr = s.vm.GenerateEmbeddedReceive(vmCtx, fromBlockHash, targetMA)
		return fErr
	})
	if execErr != nil {
		return nil, rbCause, execErr
	}
	return genTx, rbCause, nil
}

// VerifyAndApplyContractReceive verifies an external ContractReceive block by
// running local GenerateEmbeddedReceive and comparing ChangesHash and Hash
// against external (spec/05 §4 #6, Issue #239, issue #373):
//   - If local execution returns a fatal error (executionErr != nil, e.g. local
//     DB fault, pre-spork stall, or VM panic): returns
//     vmerr.AutoReceiveFailedGenerationMismatchError (IsValidationError == false).
//   - If local execution rolls back (rbCause != nil), the external block is
//     hash-authentic (external.Hash == external.ComputeHash()) and its Hash
//     differs from the deterministic local result: when the rollback cause
//     is a deterministic contract refusal (vmerr.IsDeterministicContractRefusal),
//     returns vmerr.AutoReceiveMismatchError with Refusal set (IsValidationError
//     == true), so the momentum is remembered and the serving peer quarantined
//     (issue #373). This verdict is decided BEFORE the ChangesHash comparison:
//     every field a forged block must alter to lie about success (Data,
//     descendants, ...) is in the hash preimage, so the authentic block the
//     momentum Content names is provably invalid, while the unauthenticated
//     ChangesHash field (spec/03 §2.3) can never safely decide blame on its
//     own.
//   - Any other failed-generation mismatch (storage, ABI/corruption, or
//     unknown errors): AutoReceiveFailedGenerationMismatchError
//     (IsValidationError == false), so local faults never blame an honest
//     peer. Non-authentic bytes never reach this comparison: they are
//     rejected with ErrABHashInvalid before execution.
//   - If local execution succeeds (executionErr == nil) and ChangesHash differs:
//     returns vmerr.AutoReceiveMismatchError wrapping ErrAutoReceiveChangesHashMismatch
//     (IsValidationError == true).
//   - If local execution succeeds and Hash differs: returns
//     vmerr.AutoReceiveMismatchError wrapping ErrAutoReceiveHashMismatch
//     (IsValidationError == true).
func (s *Supervisor) VerifyAndApplyContractReceive(
	vctx *verifier.Context,
	external *nom.AccountBlock,
	opts ApplyOptions,
) (*chain.AccountBlockTransaction, error) {
	if external == nil {
		return nil, vmerr.InternalError(nom.ErrNilAccountBlock)
	}
	if vctx == nil {
		return nil, vmerr.InternalError(chain.ErrNilStore)
	}
	if external.BlockType == nom.BlockTypeContractSend {
		return nil, vmerr.ErrABTypeInvalidExternal
	}
	if external.BlockType != nom.BlockTypeContractReceive {
		return nil, vmerr.ErrABTypeMustBeContract
	}

	if !opts.SkipVerify {
		if err := verifier.VerifyAccountBlock(vctx, external, opts.StrictPoW); err != nil {
			return nil, err
		}
	}

	// Cheap O(1) static pre-checks on external BEFORE running VM execution so
	// forged ContractReceive spam cannot trigger expensive contract methods
	// (e.g. Pillar.Update()).
	if !types.IsEmbeddedAddress(external.Address) {
		return nil, vmerr.ErrABTypeMustBeUser
	}
	if external.Hash == types.ZeroHash {
		return nil, vmerr.ErrABHashMissing
	}
	if external.ComputeHash() != external.Hash {
		return nil, vmerr.ErrABHashInvalid
	}
	if len(external.PublicKey) != 0 {
		return nil, vmerr.ErrABPublicKeyMustBeZero
	}
	if len(external.Signature) != 0 {
		return nil, vmerr.ErrABSignatureMustBeZero
	}
	if opts.ContractReceiveRules && (external.BasePlasma != 0 || external.TotalPlasma != 0) {
		return nil, vmerr.ErrABPlasmaMustBeZero
	}

	frontierStore, releaseFrontier, err := vctx.FrontierStore()
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	defer releaseFrontier()

	// Anchor contract AccountStore strictly at d_0.Previous() when descendants
	// are attached, else external.Previous() (matching verifier/context.go).
	linkPrevHH := external.Previous()
	if len(external.DescendantBlocks) > 0 {
		first := external.DescendantBlocks[0]
		if first == nil || first.Height == 0 {
			return nil, vmerr.DescendantVerifyError(vmerr.ErrABMHeightMissing)
		}
		linkPrevHH = first.Previous()
	}

	baseAS, releaseAS, err := vctx.AccountStoreAt(frontierStore, external.Address, linkPrevHH)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	if baseAS == nil {
		releaseAS()
		return nil, vmerr.ErrABPreviousMissing
	}
	defer releaseAS()

	vmMomStore := frontierStore
	if opts.MomentumStore != nil {
		vmMomStore = opts.MomentumStore
	}
	vmCtx := NewAccountVmContext(AccountVmContextConfig{
		Address:          external.Address,
		BaseAccountStore: baseAS,
		MomentumStore:    vmMomStore,
		Block:            external.Copy(),
		SporkHeight:      external.MomentumAcknowledged.Height,
		Params:           s.effectiveParams(vctx),
		EpochStats:       s.epochStats,
		ChainCache:       s.chainCache,
		StoreLoader:      s.effectiveStoreLoader(vctx, opts.StoreLoader),
	})
	defer vmCtx.Release()

	var generated *chain.AccountBlockTransaction
	var rbCause error
	execErr := runSafe(func() error {
		var fErr error
		generated, rbCause, fErr = s.vm.GenerateEmbeddedReceive(vmCtx, external.FromBlockHash, external.MomentumAcknowledged)
		return fErr
	})
	if execErr != nil {
		// Issue #239: local generation failure MUST NOT be classified as a
		// peer validation error so honest peers are never falsely penalized.
		return nil, vmerr.NewAutoReceiveFailedGenerationMismatchError(vmerr.ErrAutoReceiveHashMismatch, execErr)
	}
	if generated == nil || generated.Block == nil {
		return nil, vmerr.NewAutoReceiveFailedGenerationMismatchError(vmerr.ErrAutoReceiveHashMismatch, vmerr.ErrVerifierInternal)
	}

	// Issue #373 runs BEFORE the ChangesHash comparison: any hash-authentic
	// block whose committed preimage fields differ from the deterministic local
	// result (Hash mismatch) and whose local re-execution refused with a
	// deterministic contract refusal is a validation mismatch — regardless of
	// the claimed ChangesHash value, which is NOT authenticated by the block
	// hash (spec/03 §2.3) and could equally have been mutated on an honest
	// block. An honest block mutated only in ChangesHash keeps identical
	// preimage fields, hence an identical Hash, and never reaches this verdict.
	if rbCause != nil && external.Hash != generated.Block.Hash && refusalMismatch(external, rbCause) {
		return nil, refusalAutoReceiveMismatch(vmerr.ErrAutoReceiveHashMismatch, rbCause)
	}

	if external.ChangesHash != generated.Block.ChangesHash {
		if rbCause != nil {
			// Never a verdict on this arm: ChangesHash is NOT in the
			// AccountBlock hash preimage (spec/03 §2.3), so a mismatch here
			// can be a wire-mutated ChangesHash field on an honest block —
			// remembering the momentum hash could stall a canonical reorg.
			return nil, vmerr.NewAutoReceiveFailedGenerationMismatchError(vmerr.ErrAutoReceiveChangesHashMismatch, rbCause)
		}
		return nil, vmerr.NewAutoReceiveMismatchError(
			vmerr.ErrAutoReceiveChangesHashMismatch,
			fmt.Sprintf("external=%s generated=%s", external.ChangesHash, generated.Block.ChangesHash),
		)
	}
	if external.Hash != generated.Block.Hash {
		if rbCause != nil {
			// Known deterministic refusals were handled above (issue #373);
			// anything else stays soft so local faults are never blamed.
			return nil, vmerr.NewAutoReceiveFailedGenerationMismatchError(vmerr.ErrAutoReceiveHashMismatch, rbCause)
		}
		return nil, vmerr.NewAutoReceiveMismatchError(
			vmerr.ErrAutoReceiveHashMismatch,
			fmt.Sprintf("external=%s generated=%s", external.Hash, generated.Block.Hash),
		)
	}

	if !opts.SkipVerify {
		verifyTx := &chain.AccountBlockTransaction{
			Block:   external,
			Changes: generated.Changes,
		}
		if err := verifier.VerifyAccountBlockTransaction(vctx, verifyTx, opts.ContractReceiveRules, opts.StrictPoW); err != nil {
			return nil, err
		}
	}

	outBlock := external.Copy()
	if opts.ContractReceiveRules {
		outBlock = generated.Block.Copy()
	}
	tx := &chain.AccountBlockTransaction{
		Block:   outBlock,
		Changes: generated.Changes,
	}

	return tx, nil
}

// refusalMismatch decides whether a failed-generation rollback cause may be
// surfaced as a consensus mismatch for this external block (issue #373): the
// cause must be a deterministic contract refusal and the served block must be
// hash-authentic. Only then do the momentum Content (which commits the block
// header hashes) and Momentum.ComputeHash (which commits Content and
// ChangesHash) name bytes that deterministically produce this refusal on every
// honest node, so remembering the momentum hash as rejected can never stall a
// canonical reorg.
//
// The hash-authenticity check is defensive: VerifyAccountBlock and the static
// pre-checks above already reject a body whose ComputeHash differs from its
// Hash with ErrABHashInvalid, before any execution, so this function never
// sees unauthentic bytes today. It is kept so a relaxation of those earlier
// gates cannot silently turn a wire mutation into a remembered momentum.
func refusalMismatch(external *nom.AccountBlock, rbCause error) bool {
	return external != nil && rbCause != nil &&
		vmerr.IsDeterministicContractRefusal(rbCause) &&
		external.Hash == external.ComputeHash() // unreachable today; see above
}

// refusalAutoReceiveMismatch builds the issue #373 verdict: the normal
// validation mismatch with Refusal set, so protocol can remember the momentum
// hash and quarantine the serving peer.
func refusalAutoReceiveMismatch(cause error, refusal error) *vmerr.AutoReceiveMismatchError {
	return &vmerr.AutoReceiveMismatchError{
		Cause:   cause,
		Detail:  fmt.Sprintf("local contract refused hash-authentic block: %s", refusal),
		Refusal: refusal,
	}
}

func (s *Supervisor) effectiveParams(vctx *verifier.Context) *common.ProtocolParams {
	if vctx != nil && vctx.Params() != nil {
		return vctx.Params()
	}
	return s.params
}

func (s *Supervisor) effectiveStoreLoader(vctx *verifier.Context, explicit verifier.MomentumStoreLoader) verifier.MomentumStoreLoader {
	if explicit != nil {
		return explicit
	}
	if vctx != nil && vctx.HasStoreLoader() {
		return vctx.MomentumStoreAt
	}
	return nil
}
