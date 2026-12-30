package chain

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-196 (#59): AccountPool momentum-reorg admission fence.

func fenceTestTx(from types.Address, height uint64, prev types.Hash, salt uint64) *AccountBlockTransaction {
	to := indexedUserAddr(0xfff0)
	return &AccountBlockTransaction{
		Block: makePricedSendBlock(from, to, height, prev, types.ZeroHashHeight, 21_000, 0, 21_000, 21_000, salt),
	}
}

// awaitFenceWaiters polls until at least want admitters are parked on ap's
// reorg fence. Safe to call from any goroutine.
func awaitFenceWaiters(ap *AccountPool, want int) error {
	deadline := time.Now().Add(10 * time.Second)
	for ap.AdmissionsWaitingOnReorg() < want {
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %d admitters parked on reorg fence (have %d)", want, ap.AdmissionsWaitingOnReorg())
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

func waitForFenceWaiters(t *testing.T, ap *AccountPool, want int) {
	t.Helper()
	if err := awaitFenceWaiters(ap, want); err != nil {
		t.Fatal(err)
	}
}

func uncommittedHashes(ap *AccountPool, addr types.Address) []types.Hash {
	blocks := ap.GetUncommittedAccountBlocksByAddress(addr)
	out := make([]types.Hash, len(blocks))
	for i, b := range blocks {
		out[i] = b.Hash
	}
	return out
}

func TestAccountPoolReorgFenceRefusesAdmissionsAndRestoresAtomically(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := indexedUserAddr(1)
	bob := indexedUserAddr(2)
	carol := indexedUserAddr(3)

	a1 := fenceTestTx(alice, 1, types.ZeroHash, 1)
	if err := ap.AddAccountBlockTransaction(a1, false, 0, 0); err != nil {
		t.Fatalf("pre-window add: %v", err)
	}
	preTicket, err := ap.AwaitAdmissionTicket(context.Background())
	if err != nil {
		t.Fatalf("AwaitAdmissionTicket (idle): %v", err)
	}
	if ap.ReorgWindowOpen() {
		t.Fatalf("fence must be closed at rest")
	}

	snap := ap.BeginReorgWindow()
	if !ap.ReorgWindowOpen() {
		t.Fatalf("fence must be open inside reorg window")
	}

	b1 := fenceTestTx(bob, 1, types.ZeroHash, 2)
	c1 := fenceTestTx(carol, 1, types.ZeroHash, 3)
	if err := ap.AddAccountBlockTransaction(b1, false, 0, 0); !errors.Is(err, ErrAccountPoolReorgInProgress) {
		t.Fatalf("unticketed add inside window err = %v, want ErrAccountPoolReorgInProgress", err)
	}
	if err := ap.ForceAddAccountBlockTransaction(c1); !errors.Is(err, ErrAccountPoolReorgInProgress) {
		t.Fatalf("force-add inside window err = %v, want ErrAccountPoolReorgInProgress", err)
	}
	if err := ap.AddAccountBlockTransactionWithTicket(preTicket, b1, false, 0, 0); !errors.Is(err, ErrAccountPoolReorgInProgress) {
		t.Fatalf("ticketed add inside window err = %v, want ErrAccountPoolReorgInProgress", err)
	}

	// The reorg itself still mutates the pool internally (side-chain commit
	// reconciliation is NOT fenced): simulate the side chain confirming a1.
	if batches := ap.reconcileMomentumCommitted([]*nom.AccountBlock{a1.Block}); len(batches) != 1 {
		t.Fatalf("internal side-chain reconcile must still run inside the window, batches=%d", len(batches))
	}
	if ap.HasUncommittedBlocks(alice) {
		t.Fatalf("side-chain reconcile should have removed alice transiently")
	}

	// Failed reorg: restore + fence close in one critical section.
	ap.EndReorgWindow(snap)
	if ap.ReorgWindowOpen() {
		t.Fatalf("fence must close after EndReorgWindow")
	}
	if got := uncommittedHashes(ap, alice); len(got) != 1 || got[0] != a1.Block.Hash {
		t.Fatalf("pre-window admission not restored bit-for-bit: %v", got)
	}
	if ap.HasUncommittedBlocks(bob) || ap.HasUncommittedBlocks(carol) {
		t.Fatalf("refused in-window admissions must never appear in the pool")
	}

	// A ticket issued before the window stays stale forever: its validation
	// reads may have overlapped transient reorg state.
	if err := ap.AddAccountBlockTransactionWithTicket(preTicket, b1, false, 0, 0); !errors.Is(err, ErrAccountPoolReorgInProgress) {
		t.Fatalf("stale ticket add after window err = %v, want ErrAccountPoolReorgInProgress", err)
	}
	fresh, err := ap.AwaitAdmissionTicket(context.Background())
	if err != nil {
		t.Fatalf("AwaitAdmissionTicket (after window): %v", err)
	}
	if fresh == preTicket {
		t.Fatalf("reorg window must advance the admission epoch")
	}
	if err := ap.AddAccountBlockTransactionWithTicket(fresh, b1, false, 0, 0); err != nil {
		t.Fatalf("fresh ticket add: %v", err)
	}
	if err := ap.AddAccountBlockTransaction(c1, false, 0, 0); err != nil {
		t.Fatalf("unticketed add after window: %v", err)
	}

	// Nested windows: the fence only closes when the outermost window ends.
	s1 := ap.BeginReorgWindow()
	_ = ap.BeginReorgWindow()
	ap.EndReorgWindow(nil)
	if !ap.ReorgWindowOpen() {
		t.Fatalf("inner EndReorgWindow must not close an outer window")
	}
	ap.EndReorgWindow(s1)
	if ap.ReorgWindowOpen() {
		t.Fatalf("outer EndReorgWindow must close the fence")
	}
	ap.EndReorgWindow(nil) // unbalanced End is a harmless no-op
	if ap.ReorgWindowOpen() || ap.UncommittedBlockCount() != 3 {
		t.Fatalf("unexpected state after nested windows: open=%v blocks=%d", ap.ReorgWindowOpen(), ap.UncommittedBlockCount())
	}
}

func TestAccountPoolReorgFenceAwaitParksUntilWindowEnds(t *testing.T) {
	ap := NewAccountPool(nil)

	snap := ap.BeginReorgWindow()
	type res struct {
		ticket AdmissionTicket
		err    error
	}
	got := make(chan res, 1)
	go func() {
		tk, err := ap.AwaitAdmissionTicket(context.Background())
		got <- res{tk, err}
	}()
	waitForFenceWaiters(t, ap, 1)
	select {
	case r := <-got:
		t.Fatalf("AwaitAdmissionTicket returned while window open: %+v", r)
	default:
	}
	ap.EndReorgWindow(snap)
	select {
	case r := <-got:
		if r.err != nil {
			t.Fatalf("AwaitAdmissionTicket after window: %v", r.err)
		}
		if err := ap.AddAccountBlockTransactionWithTicket(r.ticket, fenceTestTx(indexedUserAddr(9), 1, types.ZeroHash, 9), false, 0, 0); err != nil {
			t.Fatalf("ticket from parked waiter must be current: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("parked admitter was not woken by EndReorgWindow")
	}
	if n := ap.AdmissionsWaitingOnReorg(); n != 0 {
		t.Fatalf("waiters after wake = %d, want 0", n)
	}

	// Context cancellation releases a parked admitter with a retryable error.
	_ = ap.BeginReorgWindow()
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := ap.AwaitAdmissionTicket(ctx)
		errCh <- err
	}()
	waitForFenceWaiters(t, ap, 1)
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrAccountPoolReorgInProgress) || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled wait err = %v, want ErrAccountPoolReorgInProgress+context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("cancelled admitter did not return")
	}
	ap.EndReorgWindow(nil)
	if n := ap.AdmissionsWaitingOnReorg(); n != 0 {
		t.Fatalf("waiters after cancel = %d, want 0", n)
	}
}

func TestAccountPoolReorgFenceAdmitRevalidatesWhenWindowOverlapsBuild(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := indexedUserAddr(1)
	tx := fenceTestTx(alice, 1, types.ZeroHash, 1)

	// Attempt 1 validates, then a reorg window opens before the insert: the
	// insert is refused, the verdict discarded, and build re-runs only after
	// the window ends.
	var attempts int
	var firstAdmitErr error
	var windowEnded atomic.Bool
	ender := make(chan struct{})
	err := ap.AdmitAccountBlockTransaction(context.Background(), func(admit AdmitFunc) error {
		attempts++
		if attempts == 1 {
			snap := ap.BeginReorgWindow()
			go func() {
				defer close(ender)
				if err := awaitFenceWaiters(ap, 1); err != nil {
					t.Error(err)
				}
				windowEnded.Store(true)
				ap.EndReorgWindow(snap)
			}()
			firstAdmitErr = admit(tx, false, 0, 0)
			return firstAdmitErr
		}
		if !windowEnded.Load() || ap.ReorgWindowOpen() {
			t.Errorf("re-validation attempt %d ran while the reorg window was still open", attempts)
		}
		return admit(tx, false, 0, 0)
	})
	select {
	case <-ender:
	case <-time.After(10 * time.Second):
		t.Fatalf("window-ending goroutine never finished")
	}
	if err != nil {
		t.Fatalf("AdmitAccountBlockTransaction: %v", err)
	}
	if attempts != 2 || !errors.Is(firstAdmitErr, ErrAccountPoolReorgInProgress) {
		t.Fatalf("attempts=%d firstAdmitErr=%v, want 2 attempts with fenced first insert", attempts, firstAdmitErr)
	}
	if got := uncommittedHashes(ap, alice); len(got) != 1 || got[0] != tx.Block.Hash {
		t.Fatalf("admitted block missing from pool: %v", got)
	}

	// A rejection verdict reached against a stable epoch is final.
	errBad := errors.New("validation verdict")
	attempts = 0
	err = ap.AdmitAccountBlockTransaction(context.Background(), func(AdmitFunc) error {
		attempts++
		return errBad
	})
	if !errors.Is(err, errBad) || attempts != 1 {
		t.Fatalf("stable rejection: err=%v attempts=%d, want errBad after 1 attempt", err, attempts)
	}

	// A rejection (or no-op) verdict reached while a window opened is NOT
	// trusted: build re-runs until a stable verdict, bounded by
	// MaxAdmissionReorgAttempts.
	attempts = 0
	err = ap.AdmitAccountBlockTransaction(context.Background(), func(AdmitFunc) error {
		attempts++
		ap.EndReorgWindow(ap.BeginReorgWindow())
		return errBad
	})
	if !errors.Is(err, ErrAccountPoolReorgInProgress) || errors.Is(err, errBad) || attempts != MaxAdmissionReorgAttempts {
		t.Fatalf("unstable verdicts: err=%v attempts=%d, want ErrAccountPoolReorgInProgress after %d attempts",
			err, attempts, MaxAdmissionReorgAttempts)
	}

	// admit is single-shot per attempt.
	bobTx := fenceTestTx(indexedUserAddr(2), 1, types.ZeroHash, 2)
	err = ap.AdmitAccountBlockTransaction(context.Background(), func(admit AdmitFunc) error {
		if err := admit(bobTx, false, 0, 0); err != nil {
			return err
		}
		if err := admit(bobTx, false, 0, 0); !errors.Is(err, ErrBlockAlreadyInPool) {
			t.Errorf("second admit in one attempt err = %v, want ErrBlockAlreadyInPool", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("single-shot admit: %v", err)
	}
}

// TestAccountPoolReorgFenceConcurrentAdmissionsNeverLost hammers ticketed
// admissions from many goroutines while failed reorg windows repeatedly
// snapshot, transiently mutate, and restore the pool. Every admission that
// reported success MUST be present afterwards, in order (run with -race).
//
// Each window is held open until EVERY still-active admitter is parked on the
// fence (an explicit barrier, not a timing window), so every round provably
// overlaps live admissions; all workers are joined (bounded) before asserting.
func TestAccountPoolReorgFenceConcurrentAdmissionsNeverLost(t *testing.T) {
	ap := NewAccountPool(nil)
	const (
		admitters   = 8
		maxPerAddr  = 40
		reorgRounds = 60
	)

	var stop atomic.Bool
	var active atomic.Int64
	admitted := make([][]types.Hash, admitters)
	errCh := make(chan error, admitters)
	var wg sync.WaitGroup
	for i := 0; i < admitters; i++ {
		wg.Add(1)
		active.Add(1)
		go func(i int) {
			defer wg.Done()
			defer active.Add(-1)
			addr := indexedUserAddr(uint32(100 + i))
			prev := types.ZeroHash
			for h := uint64(1); h <= maxPerAddr && !stop.Load(); {
				tx := fenceTestTx(addr, h, prev, uint64(i)<<32|h)
				err := ap.AdmitAccountBlockTransaction(context.Background(), func(admit AdmitFunc) error {
					// "Validation read" of pool state, then insert. A read that
					// observed the transient (side-chain wiped) pool MUST never
					// lead to a successful insert.
					transient := uint64(len(ap.GetUncommittedAccountBlocksByAddress(addr))) != h-1
					admitErr := admit(tx, false, 0, 0)
					if transient && admitErr == nil {
						return fmt.Errorf("admitter %d height %d: admitted after validating against transient reorg state", i, h)
					}
					return admitErr
				})
				switch {
				case err == nil:
					admitted[i] = append(admitted[i], tx.Block.Hash)
					prev = tx.Block.Hash
					h++
					time.Sleep(300 * time.Microsecond) // keep admitters alive across many windows
				case errors.Is(err, ErrAccountPoolReorgInProgress):
					// Not admitted; retry the same block.
				default:
					errCh <- fmt.Errorf("admitter %d height %d: %w", i, h, err)
					return
				}
			}
		}(i)
	}
	joined := make(chan struct{})
	join := func() {
		stop.Store(true)
		go func() { wg.Wait(); close(joined) }()
		select {
		case <-joined:
		case <-time.After(30 * time.Second):
			t.Fatalf("admitters did not exit")
		}
	}
	defer func() {
		if !stop.Load() {
			join()
		}
	}()

	roundsWithParked := 0
	for r := 0; r < reorgRounds; r++ {
		select {
		case err := <-errCh:
			t.Fatal(err)
		default:
		}
		snap := ap.BeginReorgWindow()
		if r%2 == 0 {
			// Transient side-chain effect: wipe everything the "side chain"
			// confirmed. Odd rounds leave the pool untouched, so any insert
			// slipping into the window is lost purely by the restore.
			var all []*nom.AccountBlock
			for _, a := range ap.GetAllUncommittedAddresses() {
				all = append(all, ap.GetUncommittedAccountBlocksByAddress(a)...)
			}
			_ = ap.reconcileMomentumCommitted(all)
		}
		// Barrier: hold the window until every active admitter is parked (no
		// admitter can complete while the window is open, so active only
		// shrinks via admitters that finished just before it opened).
		deadline := time.Now().Add(10 * time.Second)
		for int64(ap.AdmissionsWaitingOnReorg()) < active.Load() {
			if time.Now().After(deadline) {
				ap.EndReorgWindow(snap)
				t.Fatalf("round %d: only %d of %d active admitters parked on the open window", r, ap.AdmissionsWaitingOnReorg(), active.Load())
			}
			time.Sleep(50 * time.Microsecond)
		}
		if active.Load() > 0 {
			roundsWithParked++
		}
		ap.EndReorgWindow(snap) // failed reorg: restore
		time.Sleep(200 * time.Microsecond)
	}
	join()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	for i := 0; i < admitters; i++ {
		addr := indexedUserAddr(uint32(100 + i))
		got := uncommittedHashes(ap, addr)
		if len(got) != len(admitted[i]) {
			t.Fatalf("admitter %d: pool has %d blocks, %d admissions reported success", i, len(got), len(admitted[i]))
		}
		for j := range got {
			if got[j] != admitted[i][j] {
				t.Fatalf("admitter %d: pool block %d = %s, admitted %s", i, j, got[j], admitted[i][j])
			}
		}
	}
	if roundsWithParked == 0 {
		t.Fatalf("no admission ever overlapped a reorg window; test did not exercise the fence")
	}
}

// recvErr reads one result from ch, failing the test if none arrives in time.
func recvErr(t *testing.T, name string, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not return", name)
		return nil
	}
}

// TestAccountPoolReorgFenceFailWindowPoisonsAndWakesParkedWaiters models a
// reorg whose canonical restore failed while admitters were already parked:
// FailReorgWindow must wake them with the fatal error (NOT hand out tickets
// against the partially restored chain) and refuse every later admission.
func TestAccountPoolReorgFenceFailWindowPoisonsAndWakesParkedWaiters(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := indexedUserAddr(1)
	a1 := fenceTestTx(alice, 1, types.ZeroHash, 1)
	if err := ap.AddAccountBlockTransaction(a1, false, 0, 0); err != nil {
		t.Fatalf("pre-window add: %v", err)
	}
	preTicket, err := ap.AwaitAdmissionTicket(context.Background())
	if err != nil {
		t.Fatalf("AwaitAdmissionTicket: %v", err)
	}

	snap := ap.BeginReorgWindow()

	// Waiters parked BEFORE the restore fails: a bare ticket waiter and a
	// full admission whose build must never run.
	ticketErr := make(chan error, 1)
	go func() {
		_, err := ap.AwaitAdmissionTicket(context.Background())
		ticketErr <- err
	}()
	var builds atomic.Int64
	admitErr := make(chan error, 1)
	go func() {
		admitErr <- ap.AdmitAccountBlockTransaction(context.Background(), func(admit AdmitFunc) error {
			builds.Add(1)
			return admit(fenceTestTx(indexedUserAddr(2), 1, types.ZeroHash, 2), false, 0, 0)
		})
	}()
	waitForFenceWaiters(t, ap, 2)

	restoreFailure := errors.New("re-commit canonical height 5: injected")
	fatal := errors.Join(ErrCanonicalStateUncertain, restoreFailure)
	ap.FailReorgWindow(fatal)

	isHalted := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, ErrAccountPoolAdmissionHalted) || !errors.Is(err, ErrCanonicalStateUncertain) ||
			!errors.Is(err, restoreFailure) || errors.Is(err, ErrAccountPoolReorgInProgress) {
			t.Fatalf("%s err = %v, want terminal ErrAccountPoolAdmissionHalted wrapping the restore failure", name, err)
		}
	}
	isHalted("parked AwaitAdmissionTicket", recvErr(t, "parked ticket waiter", ticketErr))
	isHalted("parked AdmitAccountBlockTransaction", recvErr(t, "parked admission", admitErr))
	if builds.Load() != 0 {
		t.Fatalf("parked admission ran its build %d times against a partially restored chain", builds.Load())
	}
	if n := ap.AdmissionsWaitingOnReorg(); n != 0 {
		t.Fatalf("waiters after FailReorgWindow = %d, want 0", n)
	}
	if ap.ReorgWindowOpen() {
		t.Fatalf("a poisoned fence must not report an open window")
	}
	isHalted("AdmissionHaltedError", ap.AdmissionHaltedError())

	// Every later admission path is refused with the terminal error.
	b1 := fenceTestTx(indexedUserAddr(3), 1, types.ZeroHash, 3)
	isHalted("unticketed add", ap.AddAccountBlockTransaction(b1, false, 0, 0))
	isHalted("force add", ap.ForceAddAccountBlockTransaction(b1))
	isHalted("pre-window ticket add", ap.AddAccountBlockTransactionWithTicket(preTicket, b1, false, 0, 0))
	isHalted("ValidateAdmissionTicket", ap.ValidateAdmissionTicket(preTicket))
	_, err = ap.AwaitAdmissionTicketWith(context.Background(), AdmissionWaitPolicy{NoWait: true})
	isHalted("AwaitAdmissionTicket after poison", err)
	isHalted("AdmitAccountBlockTransaction after poison", ap.AdmitAccountBlockTransaction(context.Background(), func(AdmitFunc) error {
		t.Errorf("build must not run on a poisoned fence")
		return nil
	}))

	// The ReorgManager safety net and later reorgs never reopen admission.
	ap.EndReorgWindow(snap)
	s2 := ap.BeginReorgWindow()
	ap.EndReorgWindow(s2)
	_, err = ap.AwaitAdmissionTicket(context.Background())
	isHalted("AwaitAdmissionTicket after later windows", err)
	if ap.HasUncommittedBlocks(indexedUserAddr(3)) || ap.HasUncommittedBlocks(indexedUserAddr(2)) {
		t.Fatalf("refused admissions entered a poisoned pool")
	}

	// Idempotent: the first fatal error wins.
	ap.FailReorgWindow(errors.New("second failure"))
	isHalted("AdmissionHaltedError after second FailReorgWindow", ap.AdmissionHaltedError())
}

// TestAccountPoolReorgFenceBeginEndOrdering covers the #8 bookkeeping rules:
// EndReorgWindow without an open window never restores, and a panic while
// BeginReorgWindow builds its snapshot never strands an open fence.
func TestAccountPoolReorgFenceBeginEndOrdering(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := indexedUserAddr(1)
	a1 := fenceTestTx(alice, 1, types.ZeroHash, 1)
	if err := ap.AddAccountBlockTransaction(a1, false, 0, 0); err != nil {
		t.Fatalf("add a1: %v", err)
	}
	stale := ap.SnapshotUncommitted()
	a2 := fenceTestTx(alice, 2, a1.Block.Hash, 2)
	if err := ap.AddAccountBlockTransaction(a2, false, 0, 0); err != nil {
		t.Fatalf("add a2: %v", err)
	}

	// No window open: End must not apply the (stale) snapshot.
	ap.EndReorgWindow(stale)
	if got := uncommittedHashes(ap, alice); len(got) != 2 || got[1] != a2.Block.Hash {
		t.Fatalf("EndReorgWindow without an open window restored a snapshot: %v", got)
	}

	// Snapshot construction panics (corrupt eviction list): the fence must
	// still be closed afterwards and admissions must not park.
	poison := ap.evictOrder.PushBack("not-an-address")
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("BeginReorgWindow did not panic on a corrupt eviction list")
			}
		}()
		_ = ap.BeginReorgWindow()
	}()
	ap.evictOrder.Remove(poison)
	if ap.ReorgWindowOpen() || ap.reorgWindows != 0 {
		t.Fatalf("panicking BeginReorgWindow stranded the fence: open=%v windows=%d", ap.ReorgWindowOpen(), ap.reorgWindows)
	}
	if _, err := ap.AwaitAdmissionTicketWith(context.Background(), AdmissionWaitPolicy{NoWait: true}); err != nil {
		t.Fatalf("admission after panicking BeginReorgWindow: %v", err)
	}
}

// TestAccountPoolReorgFenceAwaitNeverBlocksOnPoolLock proves parked
// admitters wait lock-free: while the reorg holds AccountPool.mu (as during a
// long snapshot copy or restore), a parked admitter's ctx cancellation is
// honoured immediately, and a newly arriving admitter parks without ever
// touching mu.
func TestAccountPoolReorgFenceAwaitNeverBlocksOnPoolLock(t *testing.T) {
	ap := NewAccountPool(nil)
	snap := ap.BeginReorgWindow()

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	parked := make(chan error, 1)
	go func() {
		_, err := ap.AwaitAdmissionTicket(ctx1)
		parked <- err
	}()
	waitForFenceWaiters(t, ap, 1)

	ap.mu.Lock() // reorg busy copying / restoring the pool
	locked := true
	defer func() {
		if locked {
			ap.mu.Unlock()
		}
	}()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	late := make(chan error, 1)
	go func() {
		_, err := ap.AwaitAdmissionTicket(ctx2)
		late <- err
	}()
	if err := awaitFenceWaiters(ap, 2); err != nil {
		t.Fatalf("admitter arriving while mu is held did not park lock-free: %v", err)
	}

	cancel1()
	cancel2()
	for name, ch := range map[string]chan error{"parked": parked, "late": late} {
		select {
		case err := <-ch:
			if !errors.Is(err, ErrAccountPoolReorgInProgress) || !errors.Is(err, context.Canceled) {
				t.Fatalf("%s waiter err = %v, want ErrAccountPoolReorgInProgress+context.Canceled", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s waiter blocked on AccountPool.mu instead of honouring ctx cancellation", name)
		}
	}
	ap.mu.Unlock()
	locked = false
	ap.EndReorgWindow(snap)
	if n := ap.AdmissionsWaitingOnReorg(); n != 0 {
		t.Fatalf("waiters = %d, want 0", n)
	}
}

// TestAccountPoolReorgFenceWaitBudgetAndParkSlots covers the bounded wait
// policy: NoWait never parks, MaxWait is ONE end-to-end budget shared by all
// re-validation attempts, and ParkSlots caps concurrently parked admissions.
func TestAccountPoolReorgFenceWaitBudgetAndParkSlots(t *testing.T) {
	ap := NewAccountPool(nil)

	// NoWait never parks.
	snap := ap.BeginReorgWindow()
	start := time.Now()
	if _, err := ap.AwaitAdmissionTicketWith(context.Background(), AdmissionWaitPolicy{NoWait: true}); !errors.Is(err, ErrAccountPoolReorgInProgress) {
		t.Fatalf("NoWait err = %v, want ErrAccountPoolReorgInProgress", err)
	}
	if time.Since(start) > time.Second || ap.AdmissionsWaitingOnReorg() != 0 {
		t.Fatalf("NoWait admission parked")
	}

	// A single wait expires at MaxWait, not at the 5s default.
	start = time.Now()
	if _, err := ap.AwaitAdmissionTicketWith(context.Background(), AdmissionWaitPolicy{MaxWait: 150 * time.Millisecond}); !errors.Is(err, ErrAccountPoolReorgInProgress) {
		t.Fatalf("budgeted wait err = %v, want ErrAccountPoolReorgInProgress", err)
	}
	if el := time.Since(start); el < 100*time.Millisecond || el >= MaxAdmissionReorgWait {
		t.Fatalf("budgeted wait returned after %v, want ~150ms", el)
	}

	// ParkSlots: two admissions park, the third fails fast without parking.
	slots := make(chan struct{}, 2)
	policy := AdmissionWaitPolicy{MaxWait: 30 * time.Second, ParkSlots: slots}
	type res struct {
		tk  AdmissionTicket
		err error
	}
	got := make(chan res, 2)
	for i := 0; i < 2; i++ {
		go func() {
			tk, err := ap.AwaitAdmissionTicketWith(context.Background(), policy)
			got <- res{tk, err}
		}()
	}
	waitForFenceWaiters(t, ap, 2)
	start = time.Now()
	if _, err := ap.AwaitAdmissionTicketWith(context.Background(), policy); !errors.Is(err, ErrAccountPoolReorgInProgress) {
		t.Fatalf("over-cap park err = %v, want ErrAccountPoolReorgInProgress", err)
	}
	if time.Since(start) > time.Second || ap.AdmissionsWaitingOnReorg() != 2 {
		t.Fatalf("over-cap admission parked (waiters=%d)", ap.AdmissionsWaitingOnReorg())
	}
	ap.EndReorgWindow(snap)
	for i := 0; i < 2; i++ {
		select {
		case r := <-got:
			if r.err != nil || ap.ValidateAdmissionTicket(r.tk) != nil {
				t.Fatalf("parked admission %d after window: tk=%+v err=%v", i, r.tk, r.err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("parked admission %d not woken", i)
		}
	}
	if len(slots) != 0 {
		t.Fatalf("park slots leaked: %d still held", len(slots))
	}

	// MaxWait is shared by ALL attempts of one admission: every build opens
	// a fresh window that ends after `window`, so each later attempt must
	// park again. With a budget < 2 windows, the admission gives up after
	// at most 2 builds instead of resetting the budget per wait (which would
	// run all MaxAdmissionReorgAttempts builds).
	const window = 150 * time.Millisecond
	var attempts atomic.Int64
	var timers sync.WaitGroup
	start = time.Now()
	err := ap.AdmitAccountBlockTransactionWith(context.Background(), AdmissionWaitPolicy{MaxWait: 250 * time.Millisecond}, func(AdmitFunc) error {
		attempts.Add(1)
		s := ap.BeginReorgWindow()
		timers.Add(1)
		time.AfterFunc(window, func() {
			defer timers.Done()
			ap.EndReorgWindow(s)
		})
		return errors.New("verdict against a window")
	})
	elapsed := time.Since(start)
	timers.Wait()
	if !errors.Is(err, ErrAccountPoolReorgInProgress) {
		t.Fatalf("shared-budget admission err = %v, want ErrAccountPoolReorgInProgress", err)
	}
	if n := attempts.Load(); n < 1 || n >= MaxAdmissionReorgAttempts {
		t.Fatalf("shared-budget admission ran %d builds; the wait budget was reset per attempt", n)
	}
	if elapsed >= MaxAdmissionReorgWait {
		t.Fatalf("shared-budget admission took %v", elapsed)
	}
	if ap.ReorgWindowOpen() || ap.AdmissionsWaitingOnReorg() != 0 {
		t.Fatalf("unexpected fence state after budget test")
	}
}

// TestAccountPoolReorgFenceContextWithAdmissionJoinsEnclosingAttempt covers nested
// admissions (RPC publish -> SubmitTx -> mempool admission): the nested call
// inserts under the ENCLOSING ticket, so a window opening between the outer
// checks and the nested insert refuses the insert and re-runs both.
func TestAccountPoolReorgFenceContextWithAdmissionJoinsEnclosingAttempt(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := indexedUserAddr(1)
	tx := fenceTestTx(alice, 1, types.ZeroHash, 1)

	var outer, inner int
	err := ap.AdmitAccountBlockTransaction(context.Background(), func(admit AdmitFunc) error {
		outer++
		if outer == 1 {
			// A window opens after the outer (state-dependent) checks.
			s := ap.BeginReorgWindow()
			go func() {
				if err := awaitFenceWaiters(ap, 1); err != nil {
					t.Error(err)
				}
				ap.EndReorgWindow(s)
			}()
		}
		nestedCtx := ap.ContextWithAdmission(context.Background(), admit)
		return ap.AdmitAccountBlockTransactionWith(nestedCtx, AdmissionWaitPolicy{NoWait: true}, func(nestedAdmit AdmitFunc) error {
			inner++
			return nestedAdmit(tx, false, 0, 0)
		})
	})
	if err != nil {
		t.Fatalf("enclosing admission: %v", err)
	}
	if outer != 2 || inner != 2 {
		t.Fatalf("outer=%d inner=%d builds, want 2/2 (nested insert fenced by the enclosing ticket, then both re-run)", outer, inner)
	}
	if got := uncommittedHashes(ap, alice); len(got) != 1 || got[0] != tx.Block.Hash {
		t.Fatalf("nested admission not inserted: %v", got)
	}

	// A different pool never joins.
	other := NewAccountPool(nil)
	bobTx := fenceTestTx(indexedUserAddr(2), 1, types.ZeroHash, 2)
	err = ap.AdmitAccountBlockTransaction(context.Background(), func(admit AdmitFunc) error {
		return other.AdmitAccountBlockTransaction(ap.ContextWithAdmission(context.Background(), admit), func(otherAdmit AdmitFunc) error {
			return otherAdmit(bobTx, false, 0, 0)
		})
	})
	if err != nil || !other.HasUncommittedBlocks(bobTx.Block.Address) || ap.HasUncommittedBlocks(bobTx.Block.Address) {
		t.Fatalf("cross-pool nested admission: err=%v other=%v ap=%v", err,
			other.HasUncommittedBlocks(bobTx.Block.Address), ap.HasUncommittedBlocks(bobTx.Block.Address))
	}
}

// TestAccountPoolReorgFenceFullSnapshotRestorePreservesEvictionOrder inserts accounts in
// an order that differs from address order and checks that a full
// snapshot/restore (reorg window or SnapshotUncommitted) keeps evicting the
// OLDEST-inserted account first.
func TestAccountPoolReorgFenceFullSnapshotRestorePreservesEvictionOrder(t *testing.T) {
	insertionOrder := []types.Address{indexedUserAddr(30), indexedUserAddr(10), indexedUserAddr(20)}
	newcomer := indexedUserAddr(40)

	setup := func(t *testing.T) *AccountPool {
		t.Helper()
		ap := NewAccountPoolWithConfig(AccountPoolConfig{MaxUncommittedAccounts: len(insertionOrder)})
		for i, addr := range insertionOrder {
			if err := ap.AddAccountBlockTransaction(fenceTestTx(addr, 1, types.ZeroHash, uint64(i+1)), false, 0, 0); err != nil {
				t.Fatalf("add %d: %v", i, err)
			}
		}
		return ap
	}
	checkEvictsOldest := func(t *testing.T, ap *AccountPool) {
		t.Helper()
		if err := ap.AddAccountBlockTransaction(fenceTestTx(newcomer, 1, types.ZeroHash, 99), false, 0, 0); err != nil {
			t.Fatalf("add newcomer: %v", err)
		}
		if ap.HasUncommittedBlocks(insertionOrder[0]) {
			t.Fatalf("oldest-inserted account %s survived eviction", insertionOrder[0])
		}
		for _, addr := range append(insertionOrder[1:], newcomer) {
			if !ap.HasUncommittedBlocks(addr) {
				t.Fatalf("account %s evicted instead of the oldest-inserted one", addr)
			}
		}
	}

	t.Run("baseline", func(t *testing.T) {
		checkEvictsOldest(t, setup(t))
	})
	t.Run("failed-reorg-window", func(t *testing.T) {
		ap := setup(t)
		snap := ap.BeginReorgWindow()
		var all []*nom.AccountBlock
		for _, a := range ap.GetAllUncommittedAddresses() {
			all = append(all, ap.GetUncommittedAccountBlocksByAddress(a)...)
		}
		_ = ap.reconcileMomentumCommitted(all) // transient side chain wipes the pool
		ap.EndReorgWindow(snap)
		if ap.UncommittedAccountCount() != len(insertionOrder) {
			t.Fatalf("restore lost accounts: %d", ap.UncommittedAccountCount())
		}
		checkEvictsOldest(t, ap)
	})
	t.Run("snapshot-restore", func(t *testing.T) {
		ap := setup(t)
		snap := ap.SnapshotUncommitted()
		ap.RestoreUncommitted(snap)
		checkEvictsOldest(t, ap)
	})
}
