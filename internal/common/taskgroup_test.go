package common

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTaskGroupLifecycleAndZeroLeaks(t *testing.T) {
	// Measure baseline goroutines without t.Parallel to make the leak check exact.
	runtime.GC()
	time.Sleep(10 * time.Millisecond)
	before := runtime.NumGoroutine()

	//lint:ignore SA1012 intentionally tests NewTaskGroup(nil) fallback to context.Background()
	tg := NewTaskGroup(nil)
	if tg.Go(nil) {
		t.Fatalf("Go(nil) should return false")
	}
	if tg.GoErr(nil) {
		t.Fatalf("GoErr(nil) should return false")
	}

	const workers = 32
	var started atomic.Int64
	var exited atomic.Int64
	allStarted := make(chan struct{})

	for i := 0; i < workers; i++ {
		if !tg.Go(func(ctx context.Context) {
			if started.Add(1) == workers {
				close(allStarted)
			}
			<-ctx.Done()
			exited.Add(1)
		}) {
			t.Fatalf("Go(%d) failed", i)
		}
	}

	<-allStarted
	if tg.Active() != workers {
		t.Fatalf("Active() = %d, want %d", tg.Active(), workers)
	}

	tg.Stop()
	// Idempotent second Stop.
	tg.Stop()

	if exited.Load() != workers {
		t.Fatalf("exited = %d, want %d", exited.Load(), workers)
	}
	if tg.Active() != 0 {
		t.Fatalf("Active() after Stop = %d, want 0", tg.Active())
	}
	if tg.Go(func(context.Context) {}) {
		t.Fatalf("Go after Stop should return false")
	}
	if tg.GoErr(func(context.Context) error { return nil }) {
		t.Fatalf("GoErr after Stop should return false")
	}

	runtime.GC()
	time.Sleep(10 * time.Millisecond)
	after := runtime.NumGoroutine()
	if after > before {
		t.Fatalf("goroutine leak detected: before=%d after=%d", before, after)
	}
}

func TestTaskGroupConcurrentGoAndStopRace(t *testing.T) {
	t.Parallel()

	for round := 0; round < 50; round++ {
		tg := NewTaskGroup(context.Background())
		var ran atomic.Int64
		var done atomic.Int64

		var callers sync.WaitGroup
		for i := 0; i < 8; i++ {
			callers.Add(1)
			go func() {
				defer callers.Done()
				for j := 0; j < 50; j++ {
					tg.Go(func(ctx context.Context) {
						ran.Add(1)
						select {
						case <-ctx.Done():
						case <-time.After(time.Millisecond):
						}
						done.Add(1)
					})
				}
			}()
		}

		// Concurrent Stop calls racing with Go calls.
		var stoppers sync.WaitGroup
		for i := 0; i < 4; i++ {
			stoppers.Add(1)
			go func() {
				defer stoppers.Done()
				tg.Stop()
			}()
		}

		callers.Wait()
		stoppers.Wait()

		if ran.Load() != done.Load() {
			t.Fatalf("round %d: ran=%d != done=%d", round, ran.Load(), done.Load())
		}
		if tg.Active() != 0 {
			t.Fatalf("round %d: Active=%d after Stop", round, tg.Active())
		}
	}
}

func TestTaskGroupGoErrCancelsSiblings(t *testing.T) {
	t.Parallel()

	tg := NewTaskGroup(context.Background())
	sentinel := errors.New("worker boom")
	var siblingCancelled atomic.Bool

	started := make(chan struct{})
	tg.Go(func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		siblingCancelled.Store(true)
	})
	<-started

	tg.GoErr(func(ctx context.Context) error {
		return sentinel
	})

	// Wait until group context cancels automatically on error.
	select {
	case <-tg.Context().Done():
	case <-time.After(time.Second):
		t.Fatalf("context was not cancelled by GoErr failure")
	}

	tg.Stop()
	if !siblingCancelled.Load() {
		t.Fatalf("sibling did not observe cancellation")
	}
	if !errors.Is(tg.Err(), sentinel) {
		t.Fatalf("Err() = %v, want %v", tg.Err(), sentinel)
	}
}

func TestBoundedTaskGroupEnforcesLimit(t *testing.T) {
	t.Parallel()

	if _, err := NewBoundedTaskGroup(context.Background(), 0); !errors.Is(err, ErrInvalidWorkerLimit) {
		t.Fatalf("limit=0 err = %v, want ErrInvalidWorkerLimit", err)
	}
	if _, err := NewBoundedTaskGroup(context.Background(), -5); !errors.Is(err, ErrInvalidWorkerLimit) {
		t.Fatalf("limit=-5 err = %v, want ErrInvalidWorkerLimit", err)
	}

	const limit = 4
	tg, err := NewBoundedTaskGroup(context.Background(), limit)
	if err != nil {
		t.Fatalf("NewBoundedTaskGroup: %v", err)
	}

	var cur atomic.Int64
	var peak atomic.Int64

	for i := 0; i < 40; i++ {
		if !tg.Go(func(ctx context.Context) {
			n := cur.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			cur.Add(-1)
		}) {
			t.Fatalf("bounded Go(%d) returned false", i)
		}
	}

	tg.Stop()
	if peak.Load() > limit {
		t.Fatalf("peak concurrency = %d, exceeded limit %d", peak.Load(), limit)
	}
	if tg.Active() != 0 {
		t.Fatalf("Active() = %d, want 0", tg.Active())
	}

	// Verify blocked bounded Go() unblocks cleanly when Stop() cancels context.
	tg2, err := NewBoundedTaskGroup(context.Background(), 1)
	if err != nil {
		t.Fatalf("NewBoundedTaskGroup(1): %v", err)
	}
	holding := make(chan struct{})
	tg2.Go(func(ctx context.Context) {
		close(holding)
		<-ctx.Done()
	})
	<-holding
	go func() {
		time.Sleep(10 * time.Millisecond)
		tg2.Stop()
	}()
	if tg2.Go(func(ctx context.Context) {}) {
		t.Fatalf("expected blocked Go() to return false on Stop()")
	}
	tg2.Stop()
}

func TestTaskGroupCancelFromInsideTask(t *testing.T) {
	t.Parallel()

	tg := NewTaskGroup(context.Background())
	tg.Go(func(ctx context.Context) {
		tg.Cancel()
		<-ctx.Done()
	})
	<-tg.Context().Done()
	tg.Stop()
}

func TestTaskGroupRejectsSpawnsDeterministicallyAfterCancel(t *testing.T) {
	t.Parallel()

	verifyPostCancelReject := func(name string, makeGroup func() *TaskGroup, cancelFn func(*TaskGroup)) {
		t.Helper()
		tg := makeGroup()
		defer tg.Stop()
		cancelFn(tg)
		<-tg.Context().Done()

		// Run 100 attempts so a coin-flipping select would fail with prob 1 - 2^-100.
		for i := 0; i < 100; i++ {
			if tg.Go(func(context.Context) { t.Errorf("%s: Go ran after cancel", name) }) {
				t.Fatalf("%s: Go(%d) returned true after cancel", name, i)
			}
			if tg.GoErr(func(context.Context) error { t.Errorf("%s: GoErr ran after cancel", name); return nil }) {
				t.Fatalf("%s: GoErr(%d) returned true after cancel", name, i)
			}
		}
	}

	// 1. Direct Cancel() on unbounded and bounded (with free slots) groups.
	verifyPostCancelReject("unbounded-cancel",
		func() *TaskGroup { return NewTaskGroup(context.Background()) },
		func(tg *TaskGroup) { tg.Cancel() },
	)
	verifyPostCancelReject("bounded-cancel",
		func() *TaskGroup {
			tg, err := NewBoundedTaskGroup(context.Background(), 4)
			if err != nil {
				t.Fatalf("NewBoundedTaskGroup: %v", err)
			}
			return tg
		},
		func(tg *TaskGroup) { tg.Cancel() },
	)

	// 2. Parent context cancellation on unbounded and bounded groups.
	pCtx1, pCancel1 := context.WithCancel(context.Background())
	verifyPostCancelReject("unbounded-parent-cancel",
		func() *TaskGroup { return NewTaskGroup(pCtx1) },
		func(*TaskGroup) { pCancel1() },
	)
	pCtx2, pCancel2 := context.WithCancel(context.Background())
	verifyPostCancelReject("bounded-parent-cancel",
		func() *TaskGroup {
			tg, err := NewBoundedTaskGroup(pCtx2, 4)
			if err != nil {
				t.Fatalf("NewBoundedTaskGroup: %v", err)
			}
			return tg
		},
		func(*TaskGroup) { pCancel2() },
	)

	// 3. GoErr failure cancellation on unbounded and bounded groups.
	failErr := errors.New("task failed")
	verifyPostCancelReject("unbounded-goerr-cancel",
		func() *TaskGroup { return NewTaskGroup(context.Background()) },
		func(tg *TaskGroup) {
			if !tg.GoErr(func(context.Context) error { return failErr }) {
				t.Fatalf("initial GoErr failed")
			}
		},
	)
	verifyPostCancelReject("bounded-goerr-cancel",
		func() *TaskGroup {
			tg, err := NewBoundedTaskGroup(context.Background(), 4)
			if err != nil {
				t.Fatalf("NewBoundedTaskGroup: %v", err)
			}
			return tg
		},
		func(tg *TaskGroup) {
			if !tg.GoErr(func(context.Context) error { return failErr }) {
				t.Fatalf("initial bounded GoErr failed")
			}
		},
	)
}
