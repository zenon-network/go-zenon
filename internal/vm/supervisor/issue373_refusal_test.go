package supervisor

import (
	"errors"
	"testing"

	abi_common "github.com/zenon-network/go-zenon/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon/internal/vm/verifier"
	"github.com/zenon-network/go-zenon/internal/vm/vmerr"

	"github.com/zenon-network/go-zenon/internal/chain"
	"github.com/zenon-network/go-zenon/internal/common"
	"github.com/zenon-network/go-zenon/internal/nom"
	"github.com/zenon-network/go-zenon/internal/types"
)

// TestContractReceiveRefusalMismatchClassificationIssue373 pins the issue #373
// classification boundary at the VerifyAndApplyContractReceive mismatch arms:
//
//   - a hash-authentic block whose local deterministic re-execution refused
//     with an allowlisted sentinel is a validation AutoReceiveMismatchError
//     with Refusal set (remember + quarantine downstream);
//   - an UNKNOWN rollback cause (not on the deterministic refusal list) on the
//     same Hash arm stays the soft failed-generation error (fail closed);
//   - the ChangesHash arm never classifies: ChangesHash is not in the
//     AccountBlock hash preimage (spec/03 §2.3), so a wire-mutated ChangesHash
//     field on an honest block is indistinguishable and must stay soft.
//
// Each case runs on its own harness: GenerateEmbeddedReceive advances the
// persisted embedded sequencer cursor even on rollback (spec/05 §4 #6 step 1),
// so two generations on one harness are not independent.
func TestContractReceiveRefusalMismatchClassificationIssue373(t *testing.T) {
	t.Parallel()

	t.Run("allowlisted refusal is a validation mismatch", func(t *testing.T) {
		t.Parallel()
		_, sup, vctx, _, tx := issue373Harness(t, vmerr.ErrPermissionDenied)

		lying := tx.Block.Copy()
		lying.Data = []byte{0, 0, 0, 0, 0, 0, 0, 1} // claim success
		lying.Hash = lying.ComputeHash()
		err := func() error { _, e := sup.VerifyAndApplyContractReceive(vctx, lying, DefaultApplyOptions()); return e }()
		var refusalMismatch *vmerr.AutoReceiveMismatchError
		if !errors.As(err, &refusalMismatch) || !vmerr.IsValidationError(err) ||
			!errors.Is(refusalMismatch.Refusal, vmerr.ErrPermissionDenied) || !vmerr.IsDeterministicRefusalMismatch(err) {
			t.Fatalf("hash-authentic denial: got %v, want validation refusal mismatch (issue #373)", err)
		}

		// Same lie, but the claimed ChangesHash ALSO differs from the local
		// rollback changes. The refusal verdict must fire before the
		// ChangesHash comparison — otherwise the unauthenticated field alone
		// would decide, which an honest block with a wire-mutated field could also produce.
		lyingCH := tx.Block.Copy()
		lyingCH.Data = []byte{0, 0, 0, 0, 0, 0, 0, 1}
		lyingCH.ChangesHash[0] ^= 0xff
		lyingCH.Hash = lyingCH.ComputeHash()
		err = func() error {
			_, e := sup.VerifyAndApplyContractReceive(vctx, lyingCH, DefaultApplyOptions())
			return e
		}()
		if !errors.As(err, &refusalMismatch) || !vmerr.IsValidationError(err) ||
			!errors.Is(refusalMismatch.Refusal, vmerr.ErrPermissionDenied) || !vmerr.IsDeterministicRefusalMismatch(err) {
			t.Fatalf("hash-authentic denial with differing ChangesHash: got %v, want validation refusal mismatch before the ChangesHash arm", err)
		}

		// ChangesHash arm: mutating the (unauthenticated) ChangesHash field
		// keeps the block hash-authentic but must NEVER classify, even with a
		// refusal cause — a wire-mutated honest block is indistinguishable here.
		tamperedCH := tx.Block.Copy()
		tamperedCH.ChangesHash[0] ^= 0xff
		err = func() error {
			_, e := sup.VerifyAndApplyContractReceive(vctx, tamperedCH, DefaultApplyOptions())
			return e
		}()
		var failedGen *vmerr.AutoReceiveFailedGenerationMismatchError
		if !errors.As(err, &failedGen) || !errors.Is(err, vmerr.ErrPermissionDenied) || vmerr.IsValidationError(err) || vmerr.IsDeterministicRefusalMismatch(err) {
			t.Fatalf("ChangesHash-arm mismatch: got %v, want soft failed-generation (ChangesHash not hash-committed)", err)
		}
	})

	t.Run("unknown rollback cause fails closed to soft", func(t *testing.T) {
		t.Parallel()
		weirdErr := errors.New("weird transient contract failure")
		_, sup, vctx, _, tx := issue373Harness(t, weirdErr)

		lying := tx.Block.Copy()
		lying.Data = []byte{0, 0, 0, 0, 0, 0, 0, 1}
		lying.Hash = lying.ComputeHash()
		err := func() error { _, e := sup.VerifyAndApplyContractReceive(vctx, lying, DefaultApplyOptions()); return e }()
		var failedGen *vmerr.AutoReceiveFailedGenerationMismatchError
		if !errors.As(err, &failedGen) || !errors.Is(err, weirdErr) || vmerr.IsValidationError(err) || vmerr.IsDeterministicRefusalMismatch(err) {
			t.Fatalf("unknown rollback cause on Hash arm: got %v, want soft failed-generation (fail closed)", err)
		}
	})
}

// issue373Harness builds a committed send to SentinelContract whose method
// refuses with receiveErr, and returns the honest (rolled-back) receive
// generation for it.
func issue373Harness(t *testing.T, receiveErr error) (*supHarness, *Supervisor, *verifier.Context, *nom.Momentum, *chain.AccountBlockTransaction) {
	t.Helper()
	h := newSupHarness(t, nil)
	alice := newKP(0x41)
	selector := [4]byte{0xd4, 0x01, 0x02, 0x03}

	rb := NewDefaultRegistryBuilder(h.params)
	rb.RegisterMethod(types.SentinelContract, 0, &mockMethod{
		name: "Refuse", selector: selector,
		receive: func(abi_common.VmContext, *nom.AccountBlock) ([]*nom.AccountBlock, error) {
			return nil, receiveErr
		},
	})
	sup := NewSupervisor(SupervisorConfig{
		Registry:   rb.Build(),
		Params:     h.params,
		ChainCache: h.chainCache,
	})

	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.ZnnTokenStandard, common.FromUint64(100_000_000))
	})
	send := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend, Height: 1,
		MomentumAcknowledged: m1.Identifier(), Address: alice.addr, ToAddress: types.SentinelContract,
		Amount: common.FromUint64(500), TokenStandard: types.ZnnTokenStandard, Data: selector[:],
	}
	signAB(send, alice)
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		if err := ms.GetAccountStore(send.Address).SetFrontier(send); err != nil {
			t.Fatalf("SetFrontier: %v", err)
		}
		if err := ms.ApplyAccountBlockCommit(send, nil, 2); err != nil {
			t.Fatalf("ApplyAccountBlockCommit: %v", err)
		}
	})

	vctx := verifier.NewPoolContext(h.mp, h.ap, h.params)
	tx, rbCause, fatalErr := sup.GenerateContractReceive(vctx, types.SentinelContract, send.Hash, m2.Identifier(), nil)
	if fatalErr != nil || !errors.Is(rbCause, receiveErr) || tx == nil {
		t.Fatalf("generation: tx=%v rbCause=%v fatal=%v", tx, rbCause, fatalErr)
	}
	return h, sup, vctx, m2, tx
}
