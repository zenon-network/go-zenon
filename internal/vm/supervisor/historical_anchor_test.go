package supervisor

import (
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// identifierFaultReader fails only the momentum frontier identifier lookup so
// MomentumStore.Identifier() errors while every other read succeeds.
type identifierFaultReader struct {
	inner storage.KVReader
	err   error
}

func (r *identifierFaultReader) Get(key []byte) ([]byte, io.Closer, error) {
	if len(key) == 1 && key[0] == chain.KeyFrontierIdentifier {
		return nil, nopCloser{}, r.err
	}
	return r.inner.Get(key)
}

func (r *identifierFaultReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	return r.inner.NewIter(lower, upper)
}

// errIdentifierPanic is the sentinel panic value raised by identifierPanicReader.
var errIdentifierPanic = errors.New("historical snapshot reader panicked in Identifier()")

// identifierPanicReader panics on the momentum frontier identifier lookup so
// MomentumStore.Identifier() panics while every other read succeeds.
type identifierPanicReader struct {
	inner storage.KVReader
}

func (r *identifierPanicReader) Get(key []byte) ([]byte, io.Closer, error) {
	if len(key) == 1 && key[0] == chain.KeyFrontierIdentifier {
		panic(errIdentifierPanic)
	}
	return r.inner.Get(key)
}

func (r *identifierPanicReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	return r.inner.NewIter(lower, upper)
}

// delayedReceiveFixture commits m1 (genesis, funded alice), m2 (confirms
// alice's Plasma.Fuse send => the receive's acknowledged momentum) and m3
// (empty), so the frontier MomentumStore is strictly ahead of the receive's MA.
type delayedReceiveFixture struct {
	h      *supHarness
	sup    *Supervisor
	send   *nom.AccountBlock
	m2, m3 *nom.Momentum
}

func newDelayedReceiveFixture(t *testing.T) *delayedReceiveFixture {
	t.Helper()
	h := newSupHarness(t, nil)
	alice := newKP(0x8a)
	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.QsrTokenStandard, common.FromUint64(5_000_000_000))
	})
	fuseData, err := plasma.ABI().PackMethod("Fuse", alice.addr)
	if err != nil {
		t.Fatalf("PackMethod Fuse: %v", err)
	}
	send := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: types.PlasmaContract,
		Amount: common.FromUint64(1_000_000_000), TokenStandard: types.QsrTokenStandard,
		Data: fuseData,
	}
	signAB(send, alice)
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		if err := ms.GetAccountStore(alice.addr).SetFrontier(send); err != nil {
			t.Fatalf("SetFrontier: %v", err)
		}
		if err := ms.ApplyAccountBlockCommit(send, nil, 2); err != nil {
			t.Fatalf("ApplyAccountBlockCommit: %v", err)
		}
	})
	m3 := h.commitCustomMomentum(1_700_000_020, 1, 0, 0, nil)
	return &delayedReceiveFixture{
		h: h,
		sup: NewSupervisor(SupervisorConfig{
			Registry: NewDefaultRegistry(h.params),
			Params:   h.params,
		}),
		send: send,
		m2:   m2,
		m3:   m3,
	}
}

// vmCtx builds the executing context. SporkHeight is the executing (frontier,
// m3) height, deliberately distinct from the receive's MA (m2), so any premature
// rebind of the context to the MA on a fail-closed path is observable.
func (f *delayedReceiveFixture) vmCtx(ms *chain.MomentumStore, loader verifier.MomentumStoreLoader) *AccountVmContext {
	return NewAccountVmContext(AccountVmContextConfig{
		Address:       types.PlasmaContract,
		MomentumStore: ms,
		SporkHeight:   f.m3.Height,
		Params:        f.h.params,
		StoreLoader:   loader,
	})
}

// countingLoader wraps load and counts loads and releases.
func countingLoader(load verifier.MomentumStoreLoader, loads, releases *int) verifier.MomentumStoreLoader {
	return func(hh types.HashHeight) (*chain.MomentumStore, func(), error) {
		*loads++
		ms, rel, err := load(hh)
		return ms, func() {
			*releases++
			if rel != nil {
				rel()
			}
		}, err
	}
}

// vmCtxAnchor captures every AccountVmContext field GenerateEmbeddedReceive may
// rebind to the receive's MA.
type vmCtxAnchor struct {
	momentumStore    *chain.MomentumStore
	sporkHeight      uint64
	frontierMomentum *nom.Momentum
	frontierResolved bool
}

func snapshotVmCtxAnchor(ctx *AccountVmContext) vmCtxAnchor {
	return vmCtxAnchor{
		momentumStore:    ctx.GetMomentumStore(),
		sporkHeight:      ctx.SporkHeight(),
		frontierMomentum: ctx.frontierMomentum,
		frontierResolved: ctx.frontierResolved,
	}
}

// assertVmCtxUnchanged checks that a failed (or panicking) historical snapshot
// resolution left the VM context exactly as the caller built it: the executing
// MomentumStore, spork height and lazily resolved frontier momentum.
func assertVmCtxUnchanged(t *testing.T, label string, ctx *AccountVmContext, before vmCtxAnchor) {
	t.Helper()
	if after := snapshotVmCtxAnchor(ctx); after != before {
		t.Fatalf("%s: VM context mutated on failure: before=%+v after=%+v", label, before, after)
	}
}

func assertFailClosed(t *testing.T, label string, tx *chain.AccountBlockTransaction, err error, ctx *AccountVmContext, before vmCtxAnchor, wantIs ...error) {
	t.Helper()
	if err == nil || tx != nil {
		t.Fatalf("%s: got tx=%v err=%v, want fail-closed error and no tx", label, tx, err)
	}
	if !vmerr.IsInternalError(err) || vmerr.IsValidationError(err) {
		t.Fatalf("%s: err %v must be a non-validation internal error", label, err)
	}
	for _, want := range wantIs {
		if !errors.Is(err, want) {
			t.Fatalf("%s: err %v does not wrap %v", label, err, want)
		}
	}
	// Fail closed BEFORE mutating state: the contract's FIFO sequencer is untouched.
	if n := len(ctx.Changes().Entries()); n != 0 {
		t.Fatalf("%s: fail-closed path mutated %d state entries", label, n)
	}
	// ...and BEFORE rebinding the context: GetMomentumStore(), SporkHeight() and
	// the (still unresolved) frontier momentum are exactly as constructed.
	assertVmCtxUnchanged(t, label, ctx, before)
	if fm := ctx.FrontierMomentum(); fm == nil || fm.Height != before.sporkHeight {
		t.Fatalf("%s: FrontierMomentum() = %v, want the executing context's momentum at height %d, not the receive's MA",
			label, fm, before.sporkHeight)
	}
}

// TestGenerateEmbeddedReceiveFailsClosedWithoutHistoricalSnapshot is the
// LUP-225 unit regression: when the executing MomentumStore is ahead of the
// receive's acknowledged momentum, GenerateEmbeddedReceive MUST obtain the
// exact historical snapshot and never fall back to the frontier.
func TestGenerateEmbeddedReceiveFailsClosedWithoutHistoricalSnapshot(t *testing.T) {
	t.Parallel()
	f := newDelayedReceiveFixture(t)
	vm := f.sup.VM()

	frontier, relFrontier := f.h.mp.GetFrontierMomentumStore()
	defer relFrontier()
	if id, err := frontier.Identifier(); err != nil || id != f.m3.Identifier() {
		t.Fatalf("frontier = %v (err=%v), want m3", id, err)
	}

	t.Run("nil_loader", func(t *testing.T) {
		ctx := f.vmCtx(frontier, nil)
		defer ctx.Release()
		before := snapshotVmCtxAnchor(ctx)
		tx, _, err := vm.GenerateEmbeddedReceive(ctx, f.send.Hash, types.ZeroHashHeight)
		assertFailClosed(t, "nil loader", tx, err, ctx, before, ErrHistoricalMomentumStoreUnavailable, chain.ErrMomentumNotFound)
	})

	t.Run("nil_loader_explicit_targetMA", func(t *testing.T) {
		ctx := f.vmCtx(frontier, nil)
		defer ctx.Release()
		before := snapshotVmCtxAnchor(ctx)
		tx, _, err := vm.GenerateEmbeddedReceive(ctx, f.send.Hash, f.m2.Identifier())
		assertFailClosed(t, "nil loader (explicit MA)", tx, err, ctx, before, ErrHistoricalMomentumStoreUnavailable, chain.ErrMomentumNotFound)
	})

	t.Run("loader_returns_nil_store", func(t *testing.T) {
		var loads, releases int
		loader := countingLoader(func(types.HashHeight) (*chain.MomentumStore, func(), error) {
			return nil, func() {}, nil
		}, &loads, &releases)
		ctx := f.vmCtx(frontier, loader)
		defer ctx.Release()
		before := snapshotVmCtxAnchor(ctx)
		tx, _, err := vm.GenerateEmbeddedReceive(ctx, f.send.Hash, types.ZeroHashHeight)
		assertFailClosed(t, "nil store", tx, err, ctx, before, ErrHistoricalMomentumStoreUnavailable, chain.ErrMomentumNotFound)
		if loads != 1 || releases != 1 {
			t.Fatalf("loads=%d releases=%d, want 1/1", loads, releases)
		}
	})

	t.Run("loader_returns_nil_store_and_nil_release", func(t *testing.T) {
		ctx := f.vmCtx(frontier, func(types.HashHeight) (*chain.MomentumStore, func(), error) {
			return nil, nil, nil
		})
		defer ctx.Release()
		before := snapshotVmCtxAnchor(ctx)
		tx, _, err := vm.GenerateEmbeddedReceive(ctx, f.send.Hash, types.ZeroHashHeight)
		assertFailClosed(t, "nil store/nil release", tx, err, ctx, before, ErrHistoricalMomentumStoreUnavailable, chain.ErrMomentumNotFound)
	})

	t.Run("loader_error", func(t *testing.T) {
		loaderErr := errors.New("rollback patch unreadable")
		var loads, releases int
		loader := countingLoader(func(types.HashHeight) (*chain.MomentumStore, func(), error) {
			return nil, func() {}, loaderErr
		}, &loads, &releases)
		ctx := f.vmCtx(frontier, loader)
		defer ctx.Release()
		before := snapshotVmCtxAnchor(ctx)
		tx, _, err := vm.GenerateEmbeddedReceive(ctx, f.send.Hash, types.ZeroHashHeight)
		assertFailClosed(t, "loader error", tx, err, ctx, before, ErrHistoricalMomentumStoreUnavailable, loaderErr)
		if loads != 1 || releases != 1 {
			t.Fatalf("loads=%d releases=%d, want 1/1", loads, releases)
		}
	})

	t.Run("loader_returns_wrong_momentum", func(t *testing.T) {
		// A loader handing back the frontier (m3) instead of the MA (m2) is
		// exactly the silent fallback LUP-225 forbids.
		var loads, releases int
		loader := countingLoader(func(types.HashHeight) (*chain.MomentumStore, func(), error) {
			ms, rel := f.h.mp.GetFrontierMomentumStore()
			return ms, rel, nil
		}, &loads, &releases)
		ctx := f.vmCtx(frontier, loader)
		defer ctx.Release()
		before := snapshotVmCtxAnchor(ctx)
		tx, _, err := vm.GenerateEmbeddedReceive(ctx, f.send.Hash, types.ZeroHashHeight)
		assertFailClosed(t, "wrong momentum", tx, err, ctx, before, ErrHistoricalMomentumStoreUnavailable, chain.ErrMomentumNotFound)
		if loads != 1 || releases != 1 {
			t.Fatalf("loads=%d releases=%d, want 1/1", loads, releases)
		}
	})

	t.Run("identifier_error", func(t *testing.T) {
		idErr := errors.New("frontier identifier unreadable")
		faulty := frontier.WithReader(&identifierFaultReader{inner: &momentumStoreKVReader{ms: frontier}, err: idErr})
		loaderCalled := false
		ctx := f.vmCtx(faulty, func(hh types.HashHeight) (*chain.MomentumStore, func(), error) {
			loaderCalled = true
			return f.h.mp.GetMomentumStoreAt(hh)
		})
		defer ctx.Release()
		before := snapshotVmCtxAnchor(ctx)
		tx, _, err := vm.GenerateEmbeddedReceive(ctx, f.send.Hash, f.m2.Identifier())
		assertFailClosed(t, "identifier error", tx, err, ctx, before, idErr)
		if loaderCalled {
			t.Fatalf("loader must not be consulted when the executing store's identifier is unknown")
		}
	})

	t.Run("anchored_success_restores_store", func(t *testing.T) {
		var loads, releases int
		loader := countingLoader(f.h.mp.GetMomentumStoreAt, &loads, &releases)
		ctx := f.vmCtx(frontier, loader)
		defer ctx.Release()
		tx, rb, err := vm.GenerateEmbeddedReceive(ctx, f.send.Hash, types.ZeroHashHeight)
		if err != nil || rb != nil || tx == nil {
			t.Fatalf("anchored generation: rb=%v err=%v", rb, err)
		}
		if tx.Block.MomentumAcknowledged != f.m2.Identifier() || binary.BigEndian.Uint64(tx.Block.Data) != 1 {
			t.Fatalf("anchored receive MA=%v data=%x, want m2 / success", tx.Block.MomentumAcknowledged, tx.Block.Data)
		}
		if loads != 1 || releases != 1 {
			t.Fatalf("loads=%d releases=%d, want 1/1", loads, releases)
		}
		if ctx.GetMomentumStore() != frontier {
			t.Fatalf("GenerateEmbeddedReceive must restore the executing MomentumStore after anchoring")
		}

		// Byte-identical to the Supervisor's pool-anchored generation path.
		vctx := verifier.NewPoolContext(f.h.mp, f.h.ap, f.h.params)
		ref, _, refErr := f.sup.GenerateContractReceive(vctx, types.PlasmaContract, f.send.Hash, types.ZeroHashHeight, nil)
		if refErr != nil || ref == nil {
			t.Fatalf("GenerateContractReceive reference: %v", refErr)
		}
		if ref.Block.Hash != tx.Block.Hash || ref.Block.ChangesHash != tx.Block.ChangesHash {
			t.Fatalf("anchored VM receive %s/%s != supervisor reference %s/%s",
				tx.Block.Hash, tx.Block.ChangesHash, ref.Block.Hash, ref.Block.ChangesHash)
		}
	})

	t.Run("store_at_targetMA_needs_no_loader", func(t *testing.T) {
		atMA, rel, err := f.h.mp.GetMomentumStoreAt(f.m2.Identifier())
		if err != nil || atMA == nil {
			t.Fatalf("GetMomentumStoreAt(m2): %v", err)
		}
		defer rel()
		ctx := f.vmCtx(atMA, nil)
		defer ctx.Release()
		tx, rb, err := vm.GenerateEmbeddedReceive(ctx, f.send.Hash, types.ZeroHashHeight)
		if err != nil || rb != nil || tx == nil || binary.BigEndian.Uint64(tx.Block.Data) != 1 {
			t.Fatalf("receive executed at its own MA without a loader: tx=%v rb=%v err=%v", tx, rb, err)
		}
	})
}

// TestLoadHistoricalMomentumStoreReleasesOnIdentifierPanic pins the ownership
// contract of the acquired snapshot handle: when the historical store's reader
// panics inside Identifier() (after the loader acquired the snapshot but before
// ownership transfers to the caller) the loader's release still runs exactly
// once, and the panic propagates unchanged with the VM context untouched.
func TestLoadHistoricalMomentumStoreReleasesOnIdentifierPanic(t *testing.T) {
	t.Parallel()
	f := newDelayedReceiveFixture(t)
	vm := f.sup.VM()

	frontier, relFrontier := f.h.mp.GetFrontierMomentumStore()
	defer relFrontier()

	// panickingLoader acquires the real snapshot at hh, then hands back a view
	// whose frontier-identifier read panics.
	panickingLoader := func(hh types.HashHeight) (*chain.MomentumStore, func(), error) {
		ms, rel, err := f.h.mp.GetMomentumStoreAt(hh)
		if err != nil || ms == nil {
			return ms, rel, err
		}
		return ms.WithReader(&identifierPanicReader{inner: &momentumStoreKVReader{ms: ms}}), rel, nil
	}

	recoverPanic := func(fn func()) (recovered any) {
		defer func() { recovered = recover() }()
		fn()
		return nil
	}

	t.Run("loadHistoricalMomentumStore", func(t *testing.T) {
		var loads, releases int
		ctx := f.vmCtx(frontier, countingLoader(panickingLoader, &loads, &releases))
		defer ctx.Release()
		got := recoverPanic(func() {
			_, _, _ = loadHistoricalMomentumStore(ctx, f.m2.Identifier())
		})
		if got != errIdentifierPanic {
			t.Fatalf("recovered %v, want the Identifier() panic to propagate", got)
		}
		if loads != 1 || releases != 1 {
			t.Fatalf("loads=%d releases=%d, want 1/1 (snapshot handle leaked or double-released on panic)", loads, releases)
		}
	})

	t.Run("GenerateEmbeddedReceive", func(t *testing.T) {
		var loads, releases int
		ctx := f.vmCtx(frontier, countingLoader(panickingLoader, &loads, &releases))
		defer ctx.Release()
		before := snapshotVmCtxAnchor(ctx)
		got := recoverPanic(func() {
			_, _, _ = vm.GenerateEmbeddedReceive(ctx, f.send.Hash, types.ZeroHashHeight)
		})
		if got != errIdentifierPanic {
			t.Fatalf("recovered %v, want the Identifier() panic to propagate", got)
		}
		if loads != 1 || releases != 1 {
			t.Fatalf("loads=%d releases=%d, want 1/1 (snapshot handle leaked or double-released on panic)", loads, releases)
		}
		assertVmCtxUnchanged(t, "Identifier() panic", ctx, before)
		if n := len(ctx.Changes().Entries()); n != 0 {
			t.Fatalf("Identifier() panic mutated %d state entries", n)
		}
	})
}

// TestVerifyAndApplyContractReceiveWithoutHistoricalSnapshotIsLocalFailure
// checks the external-verification path: a verifier lacking the historical
// snapshot must report a local generation failure (never a peer validation
// verdict) instead of judging the block against frontier state.
func TestVerifyAndApplyContractReceiveWithoutHistoricalSnapshotIsLocalFailure(t *testing.T) {
	t.Parallel()
	f := newDelayedReceiveFixture(t)

	anchored := verifier.NewPoolContext(f.h.mp, f.h.ap, f.h.params)
	gen, _, err := f.sup.GenerateContractReceive(anchored, types.PlasmaContract, f.send.Hash, types.ZeroHashHeight, nil)
	if err != nil || gen == nil {
		t.Fatalf("GenerateContractReceive: %v", err)
	}
	if gen.Block.MomentumAcknowledged != f.m2.Identifier() {
		t.Fatalf("receive MA = %v, want m2", gen.Block.MomentumAcknowledged)
	}

	frontier, rel := f.h.mp.GetFrontierMomentumStore()
	defer rel()
	unanchored := verifier.NewStoreContext(frontier, nil, nil, f.h.params)
	if unanchored.HasStoreLoader() {
		t.Fatalf("fixture error: store-only context must not carry a loader")
	}
	_, err = f.sup.VerifyAndApplyContractReceive(unanchored, gen.Block, ApplyOptions{
		ContractReceiveRules: true,
		External:             true,
		MomentumStore:        frontier,
	})
	var genFail *vmerr.AutoReceiveFailedGenerationMismatchError
	if !errors.As(err, &genFail) || vmerr.IsValidationError(err) {
		t.Fatalf("unanchored verification: got %v, want non-validation AutoReceiveFailedGenerationMismatchError", err)
	}
	if !errors.Is(err, ErrHistoricalMomentumStoreUnavailable) {
		t.Fatalf("unanchored verification error %v does not report the missing snapshot", err)
	}

	// The same block verifies once the historical snapshot is reachable.
	withLoader := unanchored.WithMomentumStoreLoader(f.h.mp.GetMomentumStoreAt)
	if _, err := f.sup.VerifyAndApplyContractReceive(withLoader, gen.Block, ApplyOptions{
		ContractReceiveRules: true,
		External:             true,
		MomentumStore:        frontier,
	}); err != nil {
		t.Fatalf("anchored verification: %v", err)
	}
}
