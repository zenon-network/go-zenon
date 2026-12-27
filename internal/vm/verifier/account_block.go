package verifier

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// VerifyAccountBlock verifies an AccountBlock following the exact spec/05 §3.1
// check order:
//   - strictPoW=true: standalone mempool admission (AccountBlock)
//   - strictPoW=false: in-momentum verification (AccountBlockInMomentum, PR #346)
func VerifyAccountBlock(ctx *Context, block *nom.AccountBlock, strictPoW bool) error {
	if block == nil {
		return vmerr.InternalError(nom.ErrNilAccountBlock)
	}
	if block.BlockType == nom.BlockTypeContractSend {
		return vmerr.ErrABTypeInvalidExternal
	}

	ac, err := getAccountBlockContext(ctx, block)
	if err != nil {
		return err
	}
	defer ac.release()

	v := accountBlockVerifier{
		ctx:       ctx,
		ac:        ac,
		params:    ctx.Params(),
		strictPoW: strictPoW,
	}
	return v.all(block)
}

// VerifyAccountBlockInMomentum verifies an AccountBlock inside a momentum
// (strictPoW = false, enabling PR #346 legacy PoW rules pre-DynamicPlasmaSpork).
func VerifyAccountBlockInMomentum(ctx *Context, block *nom.AccountBlock) error {
	return VerifyAccountBlock(ctx, block, false)
}

// VerifyAccountBlockTransaction verifies an executed AccountBlockTransaction
// following the exact spec/05 §3.2 check order:
//  1. Reject external BlockTypeContractSend (ErrABTypeInvalidExternal).
//  2. getContext(tx.Block).
//  3. hash().
//  4. signature() (non-panicking len(PublicKey)==32 && crypto.VerifyEd25519).
//  5. producer().
//  6. plasmaFields() (when contractReceiveRules == true).
//  7. descendantBlocks() (wrapping any descendant failure in DescendantVerifyError).
func VerifyAccountBlockTransaction(
	ctx *Context,
	tx *chain.AccountBlockTransaction,
	contractReceiveRules bool,
	strictPoW bool,
) error {
	if tx == nil || tx.Block == nil {
		return vmerr.InternalError(chain.ErrNilAccountTransaction)
	}
	block := tx.Block
	if block.BlockType == nom.BlockTypeContractSend {
		return vmerr.ErrABTypeInvalidExternal
	}

	ac, err := getAccountBlockContext(ctx, block)
	if err != nil {
		return err
	}
	defer ac.release()

	v := accountBlockVerifier{
		ctx:                  ctx,
		ac:                   ac,
		params:               ctx.Params(),
		strictPoW:            strictPoW,
		contractReceiveRules: contractReceiveRules,
	}

	if err := v.hash(block); err != nil {
		return err
	}
	if err := v.signature(block); err != nil {
		return err
	}
	if err := v.producer(block); err != nil {
		return err
	}
	if err := v.plasmaFields(block); err != nil {
		return err
	}
	return v.descendantBlocks(block)
}

// VerifyAccountBlockTransactionInMomentum verifies an executed
// AccountBlockTransaction inside a momentum at momentumHeight, enabling
// contractReceiveRules iff momentumHeight >= 14,567,887 (spec/05 §1.3, §3.2).
func VerifyAccountBlockTransactionInMomentum(
	ctx *Context,
	tx *chain.AccountBlockTransaction,
	momentumHeight uint64,
) error {
	var params *common.ProtocolParams
	if ctx != nil {
		params = ctx.Params()
	}
	return VerifyAccountBlockTransaction(
		ctx,
		tx,
		vmerr.ContractReceiveRulesActiveWithParams(params, momentumHeight),
		false,
	)
}

type accountBlockVerifier struct {
	ctx                  *Context
	ac                   *accountBlockContext
	params               *common.ProtocolParams
	strictPoW            bool
	contractReceiveRules bool
}

// all executes the exact 12-step spec/05 §3.1 #3 verification sequence.
func (v *accountBlockVerifier) all(block *nom.AccountBlock) error {
	if err := v.version(block); err != nil {
		return err
	}
	if err := v.chainIdentifier(block); err != nil {
		return err
	}
	if err := v.blockType(block); err != nil {
		return err
	}
	if err := v.amounts(block); err != nil {
		return err
	}
	if err := v.pow(block); err != nil {
		return err
	}
	if err := v.previous(block); err != nil {
		return err
	}
	if err := v.momentumAcknowledged(block); err != nil {
		return err
	}
	if err := v.powSporkRules(block); err != nil {
		return err
	}
	if err := v.acknowledgementRecency(block); err != nil {
		return err
	}
	sendBlock, err := v.fromHash(block)
	if err != nil {
		return err
	}
	if err := v.sequencer(block, sendBlock); err != nil {
		return err
	}
	return v.receiveData(block)
}

// Step 1: version.
func (v *accountBlockVerifier) version(block *nom.AccountBlock) error {
	if block.Version == 0 {
		return vmerr.ErrABVersionMissing
	}
	if block.Version != v.params.Config().AccountBlockVersion {
		return vmerr.ErrABVersionInvalid
	}
	return nil
}

// Step 2: chainIdentifier (preserves historical swap: emits ErrMChainIdentifier*).
func (v *accountBlockVerifier) chainIdentifier(block *nom.AccountBlock) error {
	if block.ChainIdentifier == 0 {
		return vmerr.ErrMChainIdentifierMissing
	}
	expected := v.ac.expectedChainID(v.params)
	if block.ChainIdentifier != expected {
		return fmt.Errorf("%w - expected %d but received %d", vmerr.ErrMChainIdentifierMismatch, expected, block.ChainIdentifier)
	}
	return nil
}

// Step 3: blockType.
func (v *accountBlockVerifier) blockType(block *nom.AccountBlock) error {
	switch block.BlockType {
	case 0:
		return vmerr.ErrABTypeMissing
	case nom.BlockTypeGenesisReceive:
		return vmerr.ErrABTypeMustNotBeGenesis
	case nom.BlockTypeUserSend, nom.BlockTypeUserReceive, nom.BlockTypeContractSend, nom.BlockTypeContractReceive:
	default:
		return vmerr.ErrABTypeUnsupported
	}

	if types.IsEmbeddedAddress(block.Address) {
		if block.BlockType != nom.BlockTypeContractSend && block.BlockType != nom.BlockTypeContractReceive {
			return vmerr.ErrABTypeMustBeContract
		}
		return nil
	}
	if block.BlockType != nom.BlockTypeUserSend && block.BlockType != nom.BlockTypeUserReceive {
		return vmerr.ErrABTypeMustBeUser
	}
	return nil
}

// Step 4: amounts.
func (v *accountBlockVerifier) amounts(block *nom.AccountBlock) error {
	if block.IsSendBlock() {
		// Uint256 is unsigned; reject Amount >= 2^255 (MSB bit 255 set).
		if block.Amount[3]&(uint64(1)<<63) != 0 {
			return vmerr.ErrABAmountTooBig
		}
		if !block.Amount.IsZero() && block.TokenStandard == types.ZeroTokenStandard {
			return vmerr.ErrABZtsMissing
		}
		if block.FromBlockHash != types.ZeroHash {
			return vmerr.ErrABFromBlockHashMustBeZero
		}
		return nil
	}

	// Receive block (UserReceive / ContractReceive).
	if !block.Amount.IsZero() {
		return vmerr.ErrABAmountMustBeZero
	}
	if block.TokenStandard != types.ZeroTokenStandard {
		return vmerr.ErrABZtsMustBeZero
	}
	if block.ToAddress != types.ZeroAddress {
		return vmerr.ErrABToAddressMustBeZero
	}
	if block.FromBlockHash == types.ZeroHash {
		return vmerr.ErrABFromBlockHashMissing
	}
	return nil
}

// Step 5: pow.
func (v *accountBlockVerifier) pow(block *nom.AccountBlock) error {
	if block.Difficulty == 0 {
		return nil
	}
	if types.IsEmbeddedAddress(block.Address) {
		return vmerr.ErrABPoWInvalid
	}
	if v.strictPoW && block.Difficulty > v.params.Config().PostDPMaxDifficultyForAccountBlock {
		return vmerr.ErrABPoWInvalid
	}
	if block.Difficulty < (uint64(1) << 63) {
		if pv := v.ctx.preverifiedBlock(block); pv.matchesPoW(block) {
			if !pv.PoWOK {
				return vmerr.ErrABPoWInvalid
			}
			return nil
		}
		if !pow.CheckPoWNonce(block) {
			return vmerr.ErrABPoWInvalid
		}
	}
	return nil
}

// verifyDescendantContiguity enforces gap-free linkage
// accountStore.Identifier() -> d_0 -> ... -> d_{k-1} -> block
// for any ContractReceive carrying DescendantBlocks (spec/05 §4 #6).
func (v *accountBlockVerifier) verifyDescendantContiguity(block *nom.AccountBlock) error {
	if block.BlockType != nom.BlockTypeContractReceive || len(block.DescendantBlocks) == 0 {
		return nil
	}
	expectedPrev, err := v.ac.accountStore.Identifier()
	if err != nil {
		return vmerr.InternalError(err)
	}
	for _, desc := range block.DescendantBlocks {
		if desc == nil || desc.Height == 0 {
			return vmerr.DescendantVerifyError(vmerr.ErrABMHeightMissing)
		}
		if desc.Address != block.Address {
			return vmerr.DescendantVerifyError(vmerr.ErrABPreviousMissing)
		}
		if desc.Previous() != expectedPrev {
			return vmerr.DescendantVerifyError(vmerr.ErrABPreviousMissing)
		}
		expectedPrev = desc.Identifier()
	}
	if block.Previous() != expectedPrev {
		return vmerr.ErrABPreviousMissing
	}
	return nil
}

// Step 6: previous.
func (v *accountBlockVerifier) previous(block *nom.AccountBlock) error {
	if block.Height == 0 {
		return vmerr.ErrABMHeightMissing
	}
	if block.Height == 1 && block.PreviousHash != types.ZeroHash {
		return vmerr.ErrABPrevHashMustBeZero
	}
	if block.Height != 1 && block.PreviousHash == types.ZeroHash {
		return vmerr.ErrABPrevHashMissing
	}
	if !types.IsEmbeddedAddress(block.Address) {
		link := block
		if len(block.DescendantBlocks) > 0 {
			if block.DescendantBlocks[0] == nil || block.DescendantBlocks[0].Height == 0 {
				return vmerr.ErrABPreviousMissing
			}
			link = block.DescendantBlocks[0]
		}
		if link.Height > 1 {
			prevBlock, err := v.ac.accountStore.Frontier()
			if err != nil {
				return vmerr.InternalError(err)
			}
			if prevBlock == nil || prevBlock.Identifier() != link.Previous() {
				return vmerr.ErrABPreviousMissing
			}
		}
	}
	if v.contractReceiveRules {
		return v.verifyDescendantContiguity(block)
	}
	return nil
}

// Step 7: momentumAcknowledged.
func (v *accountBlockVerifier) momentumAcknowledged(block *nom.AccountBlock) error {
	canonical, err := v.ac.frontierStore.IsCanonical(block.MomentumAcknowledged)
	if err != nil {
		return vmerr.InternalError(err)
	}
	if !canonical {
		return vmerr.ErrABMAMissing
	}

	if block.BlockType == nom.BlockTypeContractReceive {
		for _, desc := range block.DescendantBlocks {
			if desc == nil || desc.MomentumAcknowledged != block.MomentumAcknowledged {
				return vmerr.ErrABMAMustBeTheSame
			}
		}

		confHeight, ok, err := v.ac.frontierStore.GetBlockConfirmationHeight(block.FromBlockHash)
		if err != nil {
			return vmerr.InternalError(err)
		}
		if !ok {
			return vmerr.ErrABMAInvalidForAutoGenerated
		}
		if confHeight != block.MomentumAcknowledged.Height {
			recovered, err := v.matchesEmbeddedRefundRecovery(block, confHeight)
			if err != nil {
				return vmerr.InternalError(err)
			}
			if !recovered {
				return vmerr.ErrABMAInvalidForAutoGenerated
			}
		}
		return nil
	}

	if !types.IsEmbeddedAddress(block.Address) {
		link := block
		if len(block.DescendantBlocks) > 0 && block.DescendantBlocks[0] != nil {
			link = block.DescendantBlocks[0]
		}
		if link.Height > 1 {
			prevBlock, err := v.ac.accountStore.Frontier()
			if err != nil {
				return vmerr.InternalError(err)
			}
			if prevBlock == nil {
				return vmerr.ErrABPreviousMissing
			}
			if prevBlock.MomentumAcknowledged.Height > block.MomentumAcknowledged.Height {
				return vmerr.ErrABMAGap
			}
		}
	}
	return nil
}

// matchesEmbeddedRefundRecovery checks whether block is a TokenContract
// ContractReceive recovering a pre-EmbeddedRefundSpork embedded Token.Burn()
// (0x3395ab94) call at exact EmbeddedRefundRecoveryHeight (spec/05 §3.1 #7).
func (v *accountBlockVerifier) matchesEmbeddedRefundRecovery(
	block *nom.AccountBlock,
	sendConfHeight uint64,
) (bool, error) {
	if block.Address != types.TokenContract {
		return false, nil
	}
	sendBlock, err := v.ac.frontierStore.GetAccountBlockByHash(block.FromBlockHash)
	if err != nil || sendBlock == nil {
		return false, err
	}
	if !types.IsEmbeddedAddress(sendBlock.Address) ||
		sendBlock.ToAddress != types.TokenContract ||
		sendBlock.Amount.IsZero() ||
		!bytes.Equal(sendBlock.Data, vmerr.TokenBurnSelector[:]) {
		return false, nil
	}
	activeAtSend, err := isSporkActiveAtHeight(v.ac.frontierStore, sendConfHeight, types.Hash(v.params.Config().EmbeddedRefundSporkID))
	if err != nil {
		return false, err
	}
	if activeAtSend {
		return false, nil
	}
	recHeight, found, err := EmbeddedRefundRecoveryHeightWithParams(v.ac.frontierStore, sendConfHeight, v.params)
	if err != nil {
		return false, err
	}
	return found && block.MomentumAcknowledged.Height == recHeight, nil
}

// Step 8: powSporkRules (PR #346).
func (v *accountBlockVerifier) powSporkRules(block *nom.AccountBlock) error {
	if block.Difficulty <= v.params.Config().PostDPMaxDifficultyForAccountBlock {
		return nil
	}
	if v.strictPoW {
		return vmerr.ErrABPoWInvalid
	}
	dpAtMA, err := isSporkActiveAtHeight(v.ac.frontierStore, block.MomentumAcknowledged.Height, types.Hash(v.params.Config().DynamicPlasmaSporkID))
	if err != nil {
		return vmerr.InternalError(err)
	}
	if dpAtMA {
		return vmerr.ErrABPoWInvalid
	}
	if block.Difficulty >= (uint64(1) << 63) {
		if !pow.CheckPoWNonceLegacy(block) {
			return vmerr.ErrABPoWInvalid
		}
	}
	return nil
}

// Step 9: acknowledgementRecency (Issue #227).
func (v *accountBlockVerifier) acknowledgementRecency(block *nom.AccountBlock) error {
	if types.IsEmbeddedAddress(block.Address) {
		return nil
	}
	req, err := chain.NewAcknowledgementRequirement(v.ac.frontierStore)
	if err != nil {
		return vmerr.InternalError(err)
	}
	if err := req.Check(block); err != nil {
		if errors.Is(err, chain.ErrABMAMissing) {
			return vmerr.ErrABMAMissing
		}
		if errors.Is(err, chain.ErrABMAStale) {
			return vmerr.ErrABMAStale
		}
		return vmerr.InternalError(err)
	}
	return nil
}

// Step 10: fromHash. Returns the resolved sendBlock for receive blocks.
func (v *accountBlockVerifier) fromHash(block *nom.AccountBlock) (*nom.AccountBlock, error) {
	if block.BlockType != nom.BlockTypeUserReceive && block.BlockType != nom.BlockTypeContractReceive {
		return nil, nil
	}

	sendBlock, err := v.ac.frontierStore.GetAccountBlockByHash(block.FromBlockHash)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	if sendBlock == nil {
		return nil, vmerr.ErrABFromBlockMissing
	}

	confHeight, ok, err := v.ac.frontierStore.GetBlockConfirmationHeight(block.FromBlockHash)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	if !ok || confHeight > block.MomentumAcknowledged.Height {
		return nil, vmerr.ErrABFromBlockMissing
	}

	if block.Address != sendBlock.ToAddress {
		expectedChainID := v.ac.expectedChainID(v.params)
		allowMismatch := expectedChainID == 1 && vmerr.AllowReceiverMismatchWithParams(v.params, v.ac.frontierHH.Height)
		if !allowMismatch {
			return nil, vmerr.ErrABFromBlockReceiverMismatch
		}
	}

	received, err := v.ac.accountStore.IsReceived(block.FromBlockHash)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	if received {
		return nil, vmerr.ErrABFromBlockAlreadyReceived
	}

	return sendBlock, nil
}

// Step 11: sequencer (ContractReceive FIFO ordering).
func (v *accountBlockVerifier) sequencer(block, sendBlock *nom.AccountBlock) error {
	if block.BlockType != nom.BlockTypeContractReceive {
		return nil
	}
	cursor, err := v.ac.accountStore.SequencerCursor()
	if err != nil {
		return vmerr.InternalError(err)
	}
	frontHdr, err := v.ac.frontierStore.GetAccountMailbox(block.Address).SequencerFront(cursor)
	if err != nil {
		return vmerr.InternalError(err)
	}
	if frontHdr == nil {
		return vmerr.ErrABSequencerNothing
	}
	frontConfHeight, ok, err := v.ac.frontierStore.GetBlockConfirmationHeight(frontHdr.Hash)
	if err != nil {
		return vmerr.InternalError(err)
	}
	if !ok || frontConfHeight > block.MomentumAcknowledged.Height {
		return vmerr.ErrABSequencerNothing
	}
	if sendBlock == nil || *frontHdr != sendBlock.Header() {
		return vmerr.ErrABSequencerNotNext
	}
	return nil
}

// Step 12: receiveData (post-DynamicPlasmaSpork empty Data on UserReceive).
func (v *accountBlockVerifier) receiveData(block *nom.AccountBlock) error {
	if block.BlockType != nom.BlockTypeUserReceive || len(block.Data) == 0 {
		return nil
	}
	dpAtMA, err := isSporkActiveAtHeight(v.ac.frontierStore, block.MomentumAcknowledged.Height, types.Hash(v.params.Config().DynamicPlasmaSporkID))
	if err != nil {
		return vmerr.InternalError(err)
	}
	if dpAtMA {
		return vmerr.ErrABDataMustBeEmpty
	}
	return nil
}

// §3.2 Step 3: hash.
func (v *accountBlockVerifier) hash(block *nom.AccountBlock) error {
	if block.Hash == types.ZeroHash {
		return vmerr.ErrABHashMissing
	}
	if pv := v.ctx.preverifiedBlock(block); pv.matchesHash(block) {
		if !pv.HashOK {
			return vmerr.ErrABHashInvalid
		}
		return nil
	}
	if block.ComputeHash() != block.Hash {
		return vmerr.ErrABHashInvalid
	}
	return nil
}

// §3.2 Step 4: signature (non-panicking Ed25519 verification).
func (v *accountBlockVerifier) signature(block *nom.AccountBlock) error {
	if types.IsEmbeddedAddress(block.Address) {
		if len(block.PublicKey) != 0 {
			return vmerr.ErrABPublicKeyMustBeZero
		}
		if len(block.Signature) != 0 {
			return vmerr.ErrABSignatureMustBeZero
		}
		return nil
	}
	if len(block.Signature) == 0 {
		return vmerr.ErrABSignatureMissing
	}
	if len(block.PublicKey) == 0 {
		return vmerr.ErrABPublicKeyMissing
	}
	if pv := v.ctx.preverifiedBlock(block); pv.matchesSig(block) {
		if !pv.SigOK {
			return vmerr.ErrABSignatureInvalid
		}
		return nil
	}
	if len(block.PublicKey) != 32 || !crypto.VerifyEd25519(block.PublicKey, block.Hash[:], block.Signature) {
		return vmerr.ErrABSignatureInvalid
	}
	return nil
}

// §3.2 Step 5: producer.
func (v *accountBlockVerifier) producer(block *nom.AccountBlock) error {
	if types.IsEmbeddedAddress(block.Address) {
		return nil
	}
	if types.PubKeyToAddress(block.PublicKey) != block.Address {
		return vmerr.ErrABPublicKeyWrongAddress
	}
	return nil
}

// §3.2 Step 6: plasmaFields (enforced when contractReceiveRules == true).
func (v *accountBlockVerifier) plasmaFields(block *nom.AccountBlock) error {
	if v.contractReceiveRules && block.BlockType == nom.BlockTypeContractReceive {
		if block.BasePlasma != 0 || block.TotalPlasma != 0 {
			return vmerr.ErrABPlasmaMustBeZero
		}
	}
	return nil
}

// §3.2 Step 7: descendantBlocks.
func (v *accountBlockVerifier) descendantBlocks(block *nom.AccountBlock) error {
	if block.BlockType != nom.BlockTypeContractReceive {
		if len(block.DescendantBlocks) > 0 {
			return vmerr.ErrABDescendantMustBeZero
		}
		return nil
	}
	if v.contractReceiveRules {
		if err := v.verifyDescendantContiguity(block); err != nil {
			return err
		}
	}

	for _, desc := range block.DescendantBlocks {
		if desc == nil {
			return vmerr.DescendantVerifyError(vmerr.ErrABMHeightMissing)
		}
		if v.contractReceiveRules && desc.Address != block.Address {
			return vmerr.DescendantVerifyError(vmerr.ErrABPreviousMissing)
		}
		if desc.MomentumAcknowledged != block.MomentumAcknowledged {
			return vmerr.DescendantVerifyError(vmerr.ErrABMAMustBeTheSame)
		}
		if err := v.all(desc); err != nil {
			return vmerr.DescendantVerifyError(err)
		}
		if v.contractReceiveRules {
			if desc.BlockType != nom.BlockTypeContractSend {
				return vmerr.DescendantVerifyError(vmerr.ErrABTypeMustBeContract)
			}
			if err := v.hash(desc); err != nil {
				return vmerr.DescendantVerifyError(err)
			}
			if err := v.signature(desc); err != nil {
				return vmerr.DescendantVerifyError(err)
			}
			if err := v.producer(desc); err != nil {
				return vmerr.DescendantVerifyError(err)
			}
			if desc.ChangesHash != types.ZeroHash {
				return vmerr.DescendantVerifyError(errors.New("account-block changes-hash must be zero"))
			}
			if desc.BasePlasma != 0 || desc.TotalPlasma != 0 {
				return vmerr.DescendantVerifyError(vmerr.ErrABPlasmaMustBeZero)
			}
			if len(desc.DescendantBlocks) > 0 {
				return vmerr.DescendantVerifyError(vmerr.ErrABDescendantMustBeZero)
			}
		}
	}
	return nil
}
