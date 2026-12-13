// Package vm executes account blocks and momentums against the
// ledger state. The Supervisor is the entry point: it builds a
// vm_context for the block or momentum being processed, runs the
// verifier, lets the VM (account blocks) or MomentumVM (momentums)
// apply the state changes, and packs the result into a
// nom.AccountBlockTransaction or nom.MomentumTransaction carrying the
// Changes patch. For momentums and for blocks the node generates
// itself the ChangesHash field is set from that patch; a user block
// received from outside keeps whatever ChangesHash it was supplied
// with — the field is outside the block hash and therefore outside the
// signature (see Supervisor.ApplyBlock).
//
// For account blocks the VM checks plasma (see
// GetBasePlasmaForAccountBlock and AvailablePlasma; once Dynamic
// Plasma is enforced the price rules in package dp apply on top),
// adjusts balances, and — for sends addressed to an embedded contract —
// dispatches to the contract method selected by the block's Data via
// embedded.GetEmbeddedMethod. Receives addressed to embedded
// contracts are not signed by users: the VM auto-generates the
// ContractReceive block, executing the method inside a
// snapshot/rollback window so a failing method refunds the sent
// tokens instead of mutating contract state.
//
// For momentums the MomentumVM folds the patch of every confirmed
// account block into the momentum store, producing the momentum-level
// patch committed by the chain.
package vm

import (
	"fmt"
	"math/big"

	"github.com/zenon-network/go-zenon/chain"
	"github.com/zenon-network/go-zenon/chain/nom"
	"github.com/zenon-network/go-zenon/chain/store"
	"github.com/zenon-network/go-zenon/common"
	"github.com/zenon-network/go-zenon/common/db"
	"github.com/zenon-network/go-zenon/common/types"
	"github.com/zenon-network/go-zenon/dp"
	"github.com/zenon-network/go-zenon/vm/constants"
	"github.com/zenon-network/go-zenon/vm/embedded"
	"github.com/zenon-network/go-zenon/vm/embedded/definition"
	"github.com/zenon-network/go-zenon/vm/embedded/implementation"
	"github.com/zenon-network/go-zenon/vm/vm_context"
)

var (
	log = common.VmLogger
)

// Execution status codes stored (big-endian, 8 bytes) in the Data
// field of a generated ContractReceive block: resultSuccess when the
// embedded method executed, resultFail when it returned an error and
// was rolled back. resultInvalid (0) is never produced by errToStatus.
const (
	resultInvalid uint64 = iota
	resultSuccess
	resultFail
)

func errToStatus(err error) uint64 {
	switch err {
	case nil:
		return resultSuccess
	default:
		return resultFail
	}
}

// VM applies a single account block on top of an account VM context.
// It is single-use: the supervisor creates one per block and reads
// the accumulated state changes from the context afterwards.
type VM struct {
	context       vm_context.AccountVmContext
	frontierStore store.Momentum
}

// NewVM returns a VM that applies one account block on top of
// context.
func NewVM(context vm_context.AccountVmContext, frontierStore store.Momentum) *VM {
	return &VM{
		context:       context,
		frontierStore: frontierStore,
	}
}

func enoughPlasma(context vm_context.AccountVmContext, block *nom.AccountBlock) error {
	// embedded address have unlimited plasma
	if types.IsEmbeddedAddress(block.Address) {
		return nil
	}

	// Prevent potentially expensive database read operations by only
	// checking available plasma for blocks with fused plasma
	if block.FusedPlasma > 0 {
		var available uint64
		var err error
		if context.IsDynamicPlasmaSporkEnforced() {
			available, err = AvailablePlasmaV2(context.CacheStore(), context)
		} else {
			available, err = AvailablePlasma(context.CacheStore(), context)
		}
		if err != nil {
			return err
		}
		if available < block.FusedPlasma {
			return constants.ErrNotEnoughPlasma
		}
	}

	var powPlasma uint64
	maxPlasmaForAccountBlock := uint64(constants.MaxPlasmaForAccountBlock)
	if context.IsDynamicPlasmaSporkEnforced() {
		powPlasma = dp.DifficultyToPlasma(block.Difficulty)
		maxPlasmaForAccountBlock = dp.MaxPoWPlasmaForAccountBlock
	} else {
		powPlasma = DifficultyToPlasma(block.Difficulty)
	}
	block.TotalPlasma = powPlasma + block.FusedPlasma
	if block.TotalPlasma > maxPlasmaForAccountBlock {
		return constants.ErrBlockPlasmaLimitReached
	}

	basePlasma, err := GetBasePlasmaForAccountBlock(context, block)
	if err != nil {
		return err
	}

	block.BasePlasma = basePlasma

	if block.TotalPlasma < block.BasePlasma {
		return constants.ErrNotEnoughTotalPlasma
	}

	return context.AddChainPlasma(block.FusedPlasma)
}
func enoughFunds(context vm_context.AccountVmContext, block *nom.AccountBlock) bool {
	if block.TokenStandard == types.ZeroTokenStandard {
		return true
	}

	balance, err := context.GetBalance(block.TokenStandard)
	common.DealWithErr(err)
	if balance.Cmp(block.Amount) == -1 {
		return false
	}

	return true
}

// AutoReceiveMismatchError reports that an externally supplied ContractReceive
// block disagreed with a deterministic local embedded execution
// (executionErr == nil). It unwraps to Cause
// (constants.ErrAutoReceiveChangesHashMismatch or
// constants.ErrAutoReceiveHashMismatch) while carrying the unique expected
// hashes produced for that canonical state.
type AutoReceiveMismatchError struct {
	Cause               error
	ExpectedChangesHash types.Hash
	ExpectedHash        types.Hash
	GotChangesHash      types.Hash
	GotHash             types.Hash
}

func (e *AutoReceiveMismatchError) Error() string {
	if e.Cause == constants.ErrAutoReceiveChangesHashMismatch {
		return fmt.Sprintf("expected %v but got %v: %v", e.ExpectedChangesHash, e.GotChangesHash, e.Cause)
	}
	return fmt.Sprintf("expected %v but got %v: %v", e.ExpectedHash, e.GotHash, e.Cause)
}

func (e *AutoReceiveMismatchError) Unwrap() error {
	return e.Cause
}

// AutoReceiveFailedGenerationMismatchError reports that an externally supplied
// ContractReceive block disagreed with a local embedded execution that itself
// returned a non-nil contract error (executionErr != nil). It intentionally
// does NOT unwrap to ErrAutoReceiveChangesHashMismatch or
// ErrAutoReceiveHashMismatch so callers treat it as an unclassified import
// failure rather than a permanent consensus verdict (see issue #239), while
// still exposing the locally produced hashes so the bridge can bound repeated
// historical reconstructions without blocking the matching receipt or later
// retries after transient storage failures.
type AutoReceiveFailedGenerationMismatchError struct {
	ChangesHashMismatch bool
	ExpectedChangesHash types.Hash
	ExpectedHash        types.Hash
	GotChangesHash      types.Hash
	GotHash             types.Hash
	ExecutionErr        error
}

func (e *AutoReceiveFailedGenerationMismatchError) Error() string {
	if e.ChangesHashMismatch {
		return fmt.Sprintf("auto-received block has different changes-hash expected %v but got %v (local generation failed: %v)", e.ExpectedChangesHash, e.GotChangesHash, e.ExecutionErr)
	}
	return fmt.Sprintf("auto-received block has different hash expected %v but got %v (local generation failed: %v)", e.ExpectedHash, e.GotHash, e.ExecutionErr)
}

// applyBlock is used to apply the block on top of the vm.context
// After calling applyBlock vm.context.Changes() has all the changes necessary to create a nom.AccountBlockTransaction
func (vm *VM) applyBlock(block *nom.AccountBlock) error {
	_, err := vm.applyBlockOutcome(block)
	return err
}

// applyBlockOutcome applies block like applyBlock and also reports whether a
// matching ContractReceive came from a local embedded execution whose contract
// method returned a non-nil error (executionErr != nil).
func (vm *VM) applyBlockOutcome(block *nom.AccountBlock) (bool, error) {
	if err := enoughPlasma(vm.context, block); err != nil {
		return false, err
	}

	switch block.BlockType {
	case nom.BlockTypeUserSend, nom.BlockTypeContractSend:
		return false, vm.applySend(block)
	case nom.BlockTypeUserReceive:
		return false, vm.applyReceive(block)
	case nom.BlockTypeContractReceive:
		generated, executionErr, err := vm.generateEmbeddedReceive(block.FromBlockHash)
		if err != nil {
			return false, err
		}
		computed := generated.ComputeHash()
		if generated.ChangesHash != block.ChangesHash {
			if executionErr != nil {
				// The local generation failed inside the contract method. A
				// storage failure there is indistinguishable from a
				// deterministic contract failure at this point, so the
				// mismatch is not a verdict on the block and carries no
				// sentinel; callers treat it as an ordinary import failure.
				// This also leaves a deterministic refusal the foreign
				// branch accepted (a method returning ErrPermissionDenied
				// here, say) unremembered: telling the two apart needs
				// the embedded methods to report provenance, which they
				// do not yet. Unremembered fails safe; see issue #239.
				return true, &AutoReceiveFailedGenerationMismatchError{
					ChangesHashMismatch: true,
					ExpectedChangesHash: generated.ChangesHash,
					ExpectedHash:        computed,
					GotChangesHash:      block.ChangesHash,
					GotHash:             block.Hash,
					ExecutionErr:        executionErr,
				}
			}
			return false, &AutoReceiveMismatchError{
				Cause:               constants.ErrAutoReceiveChangesHashMismatch,
				ExpectedChangesHash: generated.ChangesHash,
				ExpectedHash:        computed,
				GotChangesHash:      block.ChangesHash,
				GotHash:             block.Hash,
			}
		}
		if computed != block.Hash {
			if executionErr != nil {
				// Same reasoning as the changes-hash branch: a failed
				// local generation is not a verdict on the block. A
				// zero-amount send whose successful execution writes
				// nothing produces a rollback patch byte-identical to
				// the success patch, so the changes-hash can match even
				// though the local read failed.
				return true, &AutoReceiveFailedGenerationMismatchError{
					ChangesHashMismatch: false,
					ExpectedChangesHash: generated.ChangesHash,
					ExpectedHash:        computed,
					GotChangesHash:      block.ChangesHash,
					GotHash:             block.Hash,
					ExecutionErr:        executionErr,
				}
			}
			return false, &AutoReceiveMismatchError{
				Cause:               constants.ErrAutoReceiveHashMismatch,
				ExpectedChangesHash: generated.ChangesHash,
				ExpectedHash:        computed,
				GotChangesHash:      block.ChangesHash,
				GotHash:             block.Hash,
			}
		}
		return executionErr != nil, nil
	default:
		panic("unknown block type")
	}
}
func (vm *VM) applySend(block *nom.AccountBlock) error {
	// check can make transaction
	if method, err := embedded.GetEmbeddedMethod(vm.context, block.ToAddress, block.Data); err != constants.ErrNotContractAddress {
		if err != nil {
			return err
		}

		// reject trailing bytes past the ABI-encoded arguments
		if vm.context.IsDynamicPlasmaSporkEnforced() {
			if err := embedded.CheckNoTrailingBytes(vm.context, block.ToAddress, block.Data); err != nil {
				return err
			}
		}

		// validate block
		err = method.ValidateSendBlock(block)
		if err != nil {
			return err
		}

		// method-specific rules that need spork context
		if vm.context.IsDynamicPlasmaSporkEnforced() {
			if err := checkSporkGatedSendRules(method, block); err != nil {
				return err
			}
		}
	}

	return vm.applyTransfer(block)
}

// applyTransfer debits the send's amount from the sending account. It
// is the balance half of applySend, without the embedded-method checks.
func (vm *VM) applyTransfer(block *nom.AccountBlock) error {
	// affect balance
	if !enoughFunds(vm.context, block) {
		return constants.ErrInsufficientBalance
	}

	vm.context.SubBalance(&block.TokenStandard, block.Amount)

	return nil
}

// isEmbeddedRefundSporkEnforced reports whether EmbeddedRefundSpork is
// active at the context's momentum. It reads the cache store directly,
// like the vm_context Is*SporkEnforced methods do, so that the
// AccountVmContext interface and its test doubles stay unchanged.
func isEmbeddedRefundSporkEnforced(context vm_context.AccountVmContext) bool {
	active, err := context.CacheStore().IsSporkActive(types.EmbeddedRefundSpork)
	common.DealWithErr(err)
	return active
}

// isEmbeddedDeposit reports whether sendBlock is a data-less send from
// one embedded contract to another. Such a send can only be cemented as
// the refund rollbackEmbedded builds when a contract-to-contract send
// fails (issue #271): a method may build a data-less descendant towards
// a caller-chosen embedded address (an HTLC unlock, say), but applySend
// rejects it on the method lookup, so that receive fails instead.
func isEmbeddedDeposit(sendBlock *nom.AccountBlock) bool {
	return types.IsEmbeddedAddress(sendBlock.Address) &&
		types.IsEmbeddedAddress(sendBlock.ToAddress) &&
		len(sendBlock.Data) == 0
}

// checkSporkGatedSendRules applies the per-method send rules that are
// enforced once the Dynamic Plasma spork is active. ValidateSendBlock
// has no spork context, so these rules live here, after it has
// unpacked and canonically re-packed block.Data; a failure to unpack
// again is therefore an invariant violation (constants.ErrUnpackError).
//
//   - SetTokenTuple: per-token percentages above their denominator are
//     rejected (issue #198).
//   - HTLC Unlock: a preimage longer than any entry can accept is
//     rejected (implementation.CheckUnlockPreimageLength).
//   - Bridge UpdateWrapRequest and UnwrapToken: a signature string
//     longer than the base64 form of a signature is rejected, a length
//     policy only (implementation.CheckSignatureStringLength).
//   - Bridge and Liquidity NominateGuardians: guardian sets exceeding
//     MaxGuardians or containing duplicate addresses are rejected (issue #229).
//   - Bridge ChangeTssECDSAPubKey: a 33-byte payload that does not
//     decompress to a point on secp256k1 is rejected
//     (implementation.CheckCompressedECDSAPubKey, issue #78).
func checkSporkGatedSendRules(method embedded.Method, block *nom.AccountBlock) error {
	switch method.(type) {
	case *implementation.SetTokenTupleMethod:
		param := new(definition.TokenTuplesParam)
		if err := definition.ABILiquidity.UnpackMethod(param, definition.SetTokenTupleMethodName, block.Data); err != nil {
			return constants.ErrUnpackError
		}
		return implementation.CheckTokenTuplePercentages(param)
	case *implementation.UnlockHtlcMethod:
		param := new(definition.UnlockHtlcParam)
		if err := definition.ABIHtlc.UnpackMethod(param, definition.UnlockHtlcMethodName, block.Data); err != nil {
			return constants.ErrUnpackError
		}
		return implementation.CheckUnlockPreimageLength(param)
	case *implementation.UpdateWrapRequestMethod:
		param := new(definition.UpdateWrapRequestParam)
		if err := definition.ABIBridge.UnpackMethod(param, definition.UpdateWrapRequestMethodName, block.Data); err != nil {
			return constants.ErrUnpackError
		}
		return implementation.CheckSignatureStringLength(param.Signature)
	case *implementation.UnwrapTokenMethod:
		param := new(definition.UnwrapTokenParam)
		if err := definition.ABIBridge.UnpackMethod(param, definition.UnwrapTokenMethodName, block.Data); err != nil {
			return constants.ErrUnpackError
		}
		return implementation.CheckSignatureStringLength(param.Signature)
	case *implementation.NominateGuardiansMethod:
		guardians := new([]types.Address)
		if err := definition.ABIBridge.UnpackMethod(guardians, definition.NominateGuardiansMethodName, block.Data); err != nil {
			return constants.ErrUnpackError
		}
		return implementation.CheckNominatedGuardians(*guardians)
	case *implementation.NominateGuardiansLiquidity:
		guardians := new([]types.Address)
		if err := definition.ABILiquidity.UnpackMethod(guardians, definition.NominateGuardiansMethodName, block.Data); err != nil {
			return constants.ErrUnpackError
		}
		return implementation.CheckNominatedGuardians(*guardians)
	case *implementation.ChangeTssECDSAPubKeyMethod:
		param := new(definition.ChangeECDSAPubKeyParam)
		if err := definition.ABIBridge.UnpackMethod(param, definition.ChangeTssECDSAPubKeyMethodName, block.Data); err != nil {
			return constants.ErrUnpackError
		}
		return implementation.CheckCompressedECDSAPubKey(param.PubKey)
	case *implementation.RemoveTokenPairMethod:
		param := new(definition.TokenPairParam)
		if err := definition.ABIBridge.UnpackMethod(param, definition.RemoveTokenPairMethodName, block.Data); err != nil {
			return constants.ErrUnpackError
		}
		return implementation.CheckRemoveTokenPair(param)
	}
	return nil
}
func (vm *VM) applyReceive(block *nom.AccountBlock) error {
	fromBlock, err := vm.frontierStore.GetAccountBlockByHash(block.FromBlockHash)
	if err != nil {
		return err
	}

	err = vm.context.MarkAsReceived(block.FromBlockHash)
	if err != nil {
		return err
	}

	vm.context.AddBalance(&fromBlock.TokenStandard, fromBlock.Amount)
	return nil
}

// generateEmbeddedReceive is used to generate the embedded receive nom.AccountBlock from an fromBlockHash
// Since the receive-block is auto-generated, we don't actually need the whole block (just the fromBlockHash)
// After calling applyBlock vm.context.Changes() has all the changes necessary to create a nom.AccountBlockTransaction
func (vm *VM) generateEmbeddedReceive(fromBlockHash types.Hash) (*nom.AccountBlock, error, error) {
	// mark block as received (only for contracts, using sequencer)
	vm.context.SequencerPopFront()

	sendBlock, err := vm.context.MomentumStore().GetAccountBlockByHash(fromBlockHash)
	if err != nil {
		return nil, nil, err
	}

	// A data-less send from another embedded contract is a refund of a
	// failed contract-to-contract send (see isEmbeddedDeposit). It
	// selects no method, so once
	// EmbeddedRefundSpork is enforced the contract accepts it as a
	// deposit and the receive succeeds. Before the spork such a send is
	// never created: the refund fails in rollbackEmbedded instead.
	if isEmbeddedDeposit(sendBlock) && isEmbeddedRefundSporkEnforced(vm.context) {
		vm.context.AddBalance(&sendBlock.TokenStandard, sendBlock.Amount)
		return vm.finalizeEmbedded(fromBlockHash, nil, nil)
	}

	method, err := embedded.GetEmbeddedMethod(vm.context, sendBlock.ToAddress, sendBlock.Data)

	// can happen when a method is deleted in a spork (height 100) and someone calls it before the spork (height 95)
	// and the autoReceive uses momentum height 105 for various reasons
	if err == constants.ErrContractMethodNotFound {
		return vm.rollbackEmbedded(fromBlockHash, err)
	}

	vm.context.Save()
	// balance
	vm.context.AddBalance(&sendBlock.TokenStandard, sendBlock.Amount)
	// call code
	descendantBlocks, err := method.ReceiveBlock(vm.context, sendBlock)
	if err != nil {
		return vm.rollbackEmbedded(fromBlockHash, err)
	}
	// apply send-descendant-blocks
	for _, dblock := range descendantBlocks {
		err := vm.applySend(dblock)
		if err != nil {
			return vm.rollbackEmbedded(fromBlockHash, err)
		}
	}

	// everything went right, no rollback required
	vm.context.Done()
	return vm.finalizeEmbedded(fromBlockHash, descendantBlocks, nil)
}
func (vm *VM) rollbackEmbedded(fromBlockHash types.Hash, methodErr error) (*nom.AccountBlock, error, error) {
	sendBlock, err := vm.context.MomentumStore().GetAccountBlockByHash(fromBlockHash)
	common.DealWithErr(err) // impossible to not find send-block at rollback

	vm.context.Reset()
	// If sendBlock contains amount, add current amount to embedded to be able to refund it
	// This operation was rollbacked with vm.context.Reset()
	vm.context.AddBalance(&sendBlock.TokenStandard, sendBlock.Amount)
	descendantBlocks := make([]*nom.AccountBlock, 0, 1)

	// If sendBlock contained tokens, refund them
	if sendBlock.Amount.Sign() > 0 {
		dBlock := &nom.AccountBlock{
			BlockType:     nom.BlockTypeContractSend,
			Address:       sendBlock.ToAddress,
			ToAddress:     sendBlock.Address,
			Amount:        new(big.Int).Set(sendBlock.Amount),
			TokenStandard: sendBlock.TokenStandard,
		}

		// A refund to an embedded contract carries no data, so the
		// method lookup in applySend cannot resolve it and the refund
		// fails as an internal error: the receive is never generated
		// and the send stays at the head of the queue (issue #271).
		// Once EmbeddedRefundSpork is enforced the refund only moves
		// the balance, and the sending contract takes it back as a
		// deposit (see generateEmbeddedReceive).
		var err error
		if types.IsEmbeddedAddress(dBlock.ToAddress) && isEmbeddedRefundSporkEnforced(vm.context) {
			err = vm.applyTransfer(dBlock)
		} else {
			err = vm.applySend(dBlock)
		}
		if err != nil {
			log.Error("Unable to apply descendant blocks for refund", "reason", err, "send-block-hash", sendBlock.Hash)
			return nil, nil, err
		}

		descendantBlocks = append(descendantBlocks, dBlock)
	}

	return vm.finalizeEmbedded(fromBlockHash, descendantBlocks, methodErr)
}
func (vm *VM) finalizeEmbedded(fromBlockHash types.Hash, descendantBlocks []*nom.AccountBlock, executionError error) (*nom.AccountBlock, error, error) {
	var err error

	prevFrontier, err := vm.context.Frontier()
	common.DealWithErr(err)
	prevHash := types.ZeroHash
	height := uint64(1)
	if prevFrontier != nil {
		prevHash = prevFrontier.Hash
		height = prevFrontier.Height + 1
	}

	momentum, err := vm.context.MomentumStore().GetFrontierMomentum()
	common.DealWithErr(err)

	for _, dblock := range descendantBlocks {
		dblock.Version = 1
		dblock.ChainIdentifier = vm.context.MomentumStore().ChainIdentifier()
		dblock.BlockType = nom.BlockTypeContractSend
		dblock.Address = *vm.context.Address()
		dblock.MomentumAcknowledged = momentum.Identifier()
		dblock.PreviousHash = prevHash
		dblock.Height = height
		dblock.ChangesHash = types.ZeroHash
		dblock.Hash = dblock.ComputeHash()
		prevHash = dblock.Hash
		height = height + 1
	}

	changes, err := vm.context.Changes()
	common.DealWithErr(err)
	block := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      vm.context.MomentumStore().ChainIdentifier(),
		BlockType:            nom.BlockTypeContractReceive,
		Address:              *vm.context.Address(),
		FromBlockHash:        fromBlockHash,
		MomentumAcknowledged: momentum.Identifier(),
		PreviousHash:         prevHash,
		Height:               height,
		Data:                 common.Uint64ToBytes(errToStatus(executionError)),
		DescendantBlocks:     descendantBlocks,
		ChangesHash:          db.PatchHash(changes),
	}

	block.Hash = block.ComputeHash()
	return block, executionError, nil
}

// MomentumVM applies a single momentum on top of a momentum VM
// context. Like VM it is single-use; the supervisor reads the
// momentum-level patch from the context afterwards.
type MomentumVM struct {
	context vm_context.MomentumVMContext
}

// NewMomentumVM returns a MomentumVM that applies one momentum on top
// of context.
func NewMomentumVM(context vm_context.MomentumVMContext) *MomentumVM {
	return &MomentumVM{
		context: context,
	}
}

func (vm *MomentumVM) applyMomentum(pool chain.AccountPool, momentum *nom.Momentum) error {
	momentumStore := vm.context

	for _, header := range momentum.Content {
		if err := momentumStore.AddAccountBlockTransaction(*header, pool.GetPatch(header.Address, header.Identifier())); err != nil {
			return err
		}
	}

	return nil
}
