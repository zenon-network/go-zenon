package verifier

import (
	"errors"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// TestLUP142_UnknownHistoricalSporkStateIsInternalNotVerdict covers issue #78
// (LUP-142) at the verifier boundary: an acknowledgement recency check that
// cannot read the acknowledged momentum's spork state refuses the block with
// an internal error wrapping chain.ErrHistoricalSporkStateUnavailable, never a
// validation verdict, so the sender is not penalized for the verifying node's
// missing history. The same block passes on a store that can resolve history.
func TestLUP142_UnknownHistoricalSporkStateIsInternalNotVerdict(t *testing.T) {
	t.Parallel()

	if vmerr.IsValidationError(chain.ErrHistoricalSporkStateUnavailable) {
		t.Fatal("vmerr.IsValidationError(chain.ErrHistoricalSporkStateUnavailable) = true, want false")
	}

	h := newHarness(t, nil)
	alice := makeKeypair(0x61)
	bob := makeKeypair(0x62)

	// h=2: alice's send to bob lands together with DynamicPlasmaSpork
	// (EnforcementHeight 3). h=3..5: empty. At frontier 5 the enforced set is
	// {DynamicPlasmaSpork} and MinAcknowledgedHeight is 3.
	m1, _ := h.mp.Frontier()
	send := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m1.Identifier(), 500, types.ZnnTokenStandard, nil)
	h.commitNextMomentum(1_700_000_010, 1, 0, 0, []*nom.AccountBlock{send}, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 3)
	})
	h.commitNextMomentum(1_700_000_020, 1, 0, 0, nil, nil)
	m4 := h.commitNextMomentum(1_700_000_030, 1, 0, 0, nil, nil)
	h.commitNextMomentum(1_700_000_040, 1, 0, 0, nil, nil)

	// bob receives acknowledging M=4 < frontier 5 with M >= MinAcknowledgedHeight,
	// so only Rule 5b (M's own spork state) can decide it.
	recv := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserReceive,
		Height:               1,
		MomentumAcknowledged: m4.Identifier(),
		Address:              bob.addr,
		FromBlockHash:        send.Hash,
	}
	signAccountBlock(recv, bob)

	// Resolved history (live pool frontier store: SporkIndex, ChainCache,
	// canonical store): the block passes.
	if err := VerifyAccountBlock(h.ctx(), recv, true); err != nil {
		t.Fatalf("pool context: got %v, want nil", err)
	}

	view := h.nomStore.AcquireView()
	defer view.Release()
	// Overlay-only frontier store with no historical spork source.
	unknown := chain.NewMomentumStoreOverlay(storage.NewFlatOverlay(view, nil, nil), nil, nil)
	err := VerifyAccountBlock(NewStoreContext(unknown, nil, nil, h.params), recv, true)
	if !errors.Is(err, chain.ErrHistoricalSporkStateUnavailable) {
		t.Fatalf("overlay-only context: got %v, want ErrHistoricalSporkStateUnavailable", err)
	}
	if !vmerr.IsInternalError(err) {
		t.Fatalf("overlay-only context: got %v, want an internal (ErrVerifierInternal) error", err)
	}
	if vmerr.IsValidationError(err) {
		t.Fatalf("overlay-only context: vmerr.IsValidationError(%v) = true, want false", err)
	}
	if errors.Is(err, vmerr.ErrABMAStale) || errors.Is(err, vmerr.ErrABMAMissing) || errors.Is(err, chain.ErrABMAStale) {
		t.Fatalf("overlay-only context: got recency verdict %v, want a local error", err)
	}
}
