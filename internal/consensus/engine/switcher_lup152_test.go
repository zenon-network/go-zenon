package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-152 (#79): a v2 engine whose Start failed, is still in flight, or was
// overtaken by a concurrent Stop must never be reachable through
// EngineAt/VerifySeal (or MaxReorgDepth/Version) on a running switcher.

const (
	lup152CutoverHeight uint64 = 5
	lup152PreHeight     uint64 = 3
	lup152PostHeight    uint64 = 10
	lup152Wait                 = 10 * time.Second
)

var errLUP152Start = errors.New("lup152: injected v2 Start failure")

// lup152Engine is a lifecycle-instrumented ConsensusEngine. Start optionally
// blocks on gate and/or fails with startErr (or with its ctx's error when
// honorCtx is set, like LegacyDposV1); Stop optionally blocks on stopGate.
// Every consensus method other than Name/Start/Stop counts as a dispatch,
// records whether the engine was started when it was invoked, and optionally
// blocks on dispatchGate.
//
// Start/Stop also model LegacyDposV1's listener wiring: Start claims the
// listenerReg flag before it wires a listener (after gate), and Stop clears the
// flag and unregisters every wired listener only if the flag was set. A Stop
// that overlaps a Start therefore leaks a listener, exactly as it does for
// LegacyDposV1 on a real MomentumPool.
type lup152Engine struct {
	version       uint64
	startErr      error
	honorCtx      bool          // Start fails with ctx.Err() if its ctx is already done
	gate          chan struct{} // non-nil: Start blocks until closed
	entered       chan struct{} // closed once Start is first entered
	enterOnce     sync.Once
	stopGate      chan struct{} // non-nil: Stop blocks until closed
	stopEntered   chan struct{} // closed once Stop is first entered
	stopEnterOnce sync.Once
	dispatchGate  chan struct{} // non-nil: dispatch calls block until closed
	dispatchEnter chan struct{} // closed once a gated dispatch call is first entered
	dispatchOnce  sync.Once

	lmu         sync.Mutex
	listenerReg bool         // guarded by lmu; LegacyDposV1.listenerRegistered
	listeners   atomic.Int32 // listeners currently wired on the (modelled) pool

	started             atomic.Bool
	inStart             atomic.Int32
	startCalls          atomic.Int64
	startOKs            atomic.Int64 // successful Start calls
	stopCalls           atomic.Int64
	dispatchCalls       atomic.Int64
	unstartedCalls      atomic.Int64 // dispatches observed while not started
	overlapStarts       atomic.Int64 // Start entered while another Start was in flight
	doubleStarts        atomic.Int64 // Start succeeded while already started
	stopUnstarted       atomic.Int64 // Stop called while not started
	inStop              atomic.Int32
	startInStop         atomic.Int64 // Start entered while a Stop was in flight
	stopInStart         atomic.Int64 // Stop entered while a Start was in flight
	inDispatch          atomic.Int32
	lifecycleInDispatch atomic.Int64 // Start/Stop entered while a dispatch call was in flight
	dispatchInLifecycle atomic.Int64 // dispatch entered while a Start/Stop was in flight
}

var _ ConsensusEngine = (*lup152Engine)(nil)

func newLUP152Engine(version uint64) *lup152Engine {
	return &lup152Engine{
		version:       version,
		entered:       make(chan struct{}),
		stopEntered:   make(chan struct{}),
		dispatchEnter: make(chan struct{}),
	}
}

// newDispatchGatedLUP152Engine returns an engine whose dispatch calls block
// until dispatchGate is closed.
func newDispatchGatedLUP152Engine(version uint64) *lup152Engine {
	e := newLUP152Engine(version)
	e.dispatchGate = make(chan struct{})
	return e
}

func newGatedLUP152Engine(version uint64, startErr error) *lup152Engine {
	e := newLUP152Engine(version)
	e.gate = make(chan struct{})
	e.startErr = startErr
	return e
}

// lup152Name formats an engine by name and identity without reading its
// (concurrently mutated) counters, keeping failure messages race-free.
func lup152Name(e ConsensusEngine) string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%s@%p", e.Name(), e)
}

func newFailingLUP152Engine() *lup152Engine {
	e := newLUP152Engine(MomentumVersionV3)
	e.startErr = errLUP152Start
	return e
}

func (e *lup152Engine) Name() string { return fmt.Sprintf("lup152-v%d", e.version) }

func (e *lup152Engine) Start(ctx context.Context) error {
	e.startCalls.Add(1)
	if e.inStart.Add(1) > 1 {
		e.overlapStarts.Add(1)
	}
	defer e.inStart.Add(-1)
	if e.inStop.Load() > 0 {
		e.startInStop.Add(1)
	}
	if e.inDispatch.Load() > 0 {
		e.lifecycleInDispatch.Add(1)
	}
	if e.honorCtx && ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	// LegacyDposV1.Start: claim the listener registration, then wire it.
	wire := false
	if e.startErr == nil {
		e.lmu.Lock()
		wire = !e.listenerReg
		e.listenerReg = true
		e.lmu.Unlock()
	}
	e.enterOnce.Do(func() { close(e.entered) })
	if e.gate != nil {
		<-e.gate
	}
	if e.startErr != nil {
		return e.startErr
	}
	if wire {
		e.listeners.Add(1)
	}
	if !e.started.CompareAndSwap(false, true) {
		e.doubleStarts.Add(1)
	}
	e.startOKs.Add(1)
	return nil
}

func (e *lup152Engine) Stop() error {
	e.stopCalls.Add(1)
	e.inStop.Add(1)
	defer e.inStop.Add(-1)
	if e.inStart.Load() > 0 {
		e.stopInStart.Add(1)
	}
	if e.inDispatch.Load() > 0 {
		e.lifecycleInDispatch.Add(1)
	}
	e.stopEnterOnce.Do(func() { close(e.stopEntered) })
	if e.stopGate != nil {
		<-e.stopGate
	}
	// LegacyDposV1.Stop: unregister only if the flag says a listener is wired
	// (UnregisterListener removes every registration of the listener).
	e.lmu.Lock()
	wasReg := e.listenerReg
	e.listenerReg = false
	e.lmu.Unlock()
	if wasReg {
		e.listeners.Store(0)
	}
	if !e.started.CompareAndSwap(true, false) {
		e.stopUnstarted.Add(1)
	}
	return nil
}

// observe records a dispatch call, blocks on dispatchGate if set, and returns
// the function that ends the call.
func (e *lup152Engine) observe() func() {
	e.inDispatch.Add(1)
	e.dispatchCalls.Add(1)
	if e.inStart.Load() > 0 || e.inStop.Load() > 0 {
		e.dispatchInLifecycle.Add(1)
	}
	if !e.started.Load() {
		e.unstartedCalls.Add(1)
	}
	if e.dispatchGate != nil {
		e.dispatchOnce.Do(func() { close(e.dispatchEnter) })
		<-e.dispatchGate
	}
	return func() { e.inDispatch.Add(-1) }
}

func (e *lup152Engine) Version() uint64 { defer e.observe()(); return e.version }
func (e *lup152Engine) EpochTicker() election.Ticker {
	defer e.observe()()
	return election.NewTicker(1_700_000_000)
}
func (e *lup152Engine) VerifySeal(_ *chain.MomentumStore, _ *nom.Momentum) error {
	defer e.observe()()
	return nil
}
func (e *lup152Engine) MaxReorgDepth(frontier, finalized uint64) uint64 {
	defer e.observe()()
	if e.version == MomentumVersionV3 {
		return 0
	}
	return EffectiveMaxReorgDepth(frontier, finalized)
}
func (e *lup152Engine) GetPillarWeights(*chain.MomentumStore) (map[string]common.Uint256, error) {
	defer e.observe()()
	return nil, nil
}
func (e *lup152Engine) EpochStats(*chain.MomentumStore, uint64) (*EpochStats, error) {
	defer e.observe()()
	return nil, nil
}
func (e *lup152Engine) GetPillarDelegationsByEpoch(*chain.MomentumStore, uint64) (map[string]*PillarDelegationDetail, error) {
	defer e.observe()()
	return nil, nil
}

// newLUP152Switcher builds a stopped switcher whose ConsensusV2Spork is
// enforced from lup152CutoverHeight, anchored on v1.
func newLUP152Switcher(t *testing.T, v1 ConsensusEngine) *ConsensusSwitcher {
	t.Helper()
	sporkID := types.Hash{0x15, 0x2a}
	sporks := chain.NewSporkIndex(nil)
	raw, err := chain.SporkRecord{
		ID:                sporkID,
		Name:              "cons-v2",
		Activated:         true,
		EnforcementHeight: lup152CutoverHeight,
	}.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI: %v", err)
	}
	p := storage.NewPatch()
	sk := chain.NomSporkKey(sporkID)
	p.Put(sk[:], raw)
	if err := sporks.ApplyPatch(lup152CutoverHeight, p); err != nil {
		t.Fatalf("sporks.ApplyPatch: %v", err)
	}
	sw, err := NewConsensusSwitcher(v1, sporkID, sporks)
	if err != nil {
		t.Fatalf("NewConsensusSwitcher: %v", err)
	}
	if !sw.IsV2ActiveAt(nil, lup152PostHeight) || sw.IsV2ActiveAt(nil, lup152PreHeight) {
		t.Fatal("fixture: ConsensusV2Spork must be active at post-cutover height only")
	}
	return sw
}

func lup152PostMomentum() *nom.Momentum {
	return &nom.Momentum{Version: MomentumVersionV3, Height: lup152PostHeight}
}

func lup152PreMomentum() *nom.Momentum {
	return &nom.Momentum{Version: 1, Height: lup152PreHeight}
}

// lup152CheckFailClosed returns an error unless every post-cutover dispatch
// path fails closed (no v2 reachable) while pre-cutover still reaches v1. Safe
// to call from any goroutine.
func lup152CheckFailClosed(sw *ConsensusSwitcher, v1 ConsensusEngine) error {
	if eng, err := sw.EngineAt(nil, lup152PostHeight); eng != nil || !errors.Is(err, ErrConsensusV2NotConfigured) {
		return fmt.Errorf("post-cutover EngineAt = (%s, %v), want (nil, ErrConsensusV2NotConfigured)", lup152Name(eng), err)
	}
	if err := sw.VerifySeal(nil, lup152PostMomentum()); !errors.Is(err, ErrConsensusV2NotConfigured) {
		return fmt.Errorf("post-cutover VerifySeal err = %v, want ErrConsensusV2NotConfigured", err)
	}
	if got := sw.MaxReorgDepth(lup152PostHeight, 0); got != 0 {
		return fmt.Errorf("post-cutover MaxReorgDepth = %d, want 0 (fail closed)", got)
	}
	if got := sw.Version(); got != 1 {
		return fmt.Errorf("Version() = %d, want v1's 1 while no v2 is published", got)
	}
	if eng, err := sw.EngineAt(nil, lup152PreHeight); err != nil || eng != v1 {
		return fmt.Errorf("pre-cutover EngineAt = (%s, %v), want (v1, nil)", lup152Name(eng), err)
	}
	if err := sw.VerifySeal(nil, lup152PreMomentum()); err != nil {
		return fmt.Errorf("pre-cutover VerifySeal err = %v, want nil", err)
	}
	return nil
}

func assertLUP152FailClosed(t *testing.T, sw *ConsensusSwitcher, v1 ConsensusEngine) {
	t.Helper()
	if err := lup152CheckFailClosed(sw, v1); err != nil {
		t.Fatal(err)
	}
}

func assertLUP152RoutesTo(t *testing.T, sw *ConsensusSwitcher, v2 ConsensusEngine) {
	t.Helper()
	if eng, err := sw.EngineAt(nil, lup152PostHeight); err != nil || eng != v2 {
		t.Fatalf("post-cutover EngineAt = (%s, %v), want (%s, nil)", lup152Name(eng), err, lup152Name(v2))
	}
	if err := sw.VerifySeal(nil, lup152PostMomentum()); err != nil {
		t.Fatalf("post-cutover VerifySeal err = %v, want nil", err)
	}
}

func (st v2State) String() string {
	switch st {
	case v2Idle:
		return "idle"
	case v2Starting:
		return "starting"
	case v2Started:
		return "started"
	case v2Stopping:
		return "stopping"
	case v2StartFailed:
		return "start-failed"
	default:
		return fmt.Sprintf("v2State(%d)", uint8(st))
	}
}

// assertLUP152State checks the registered v2 engine, its registration state
// (ignored when wantV2 is nil) and whether the switcher is running.
func assertLUP152State(t *testing.T, sw *ConsensusSwitcher, wantV2 ConsensusEngine, wantState v2State, wantRunning bool) {
	t.Helper()
	sw.mu.RLock()
	var (
		v2    ConsensusEngine
		state v2State
	)
	if sw.v2 != nil {
		v2, state = sw.v2.eng, sw.v2.state
	}
	running := sw.running
	sw.mu.RUnlock()
	if v2 != wantV2 || (wantV2 != nil && state != wantState) || running != wantRunning {
		t.Fatalf("switcher state = (v2=%s, state=%s, running=%v), want (v2=%s, state=%s, running=%v)",
			lup152Name(v2), state, running, lup152Name(wantV2), wantState, wantRunning)
	}
}

// assertLUP152Lifecycle checks e's Start/Stop counts and started flag, and
// that the switcher never overlapped e's Start and Stop, never let a dispatch
// call overlap either, and never leaked a (modelled) listener.
func assertLUP152Lifecycle(t *testing.T, label string, e *lup152Engine, starts, stops int64, started bool) {
	t.Helper()
	if got := e.startCalls.Load(); got != starts {
		t.Fatalf("%s: Start calls = %d, want %d", label, got, starts)
	}
	if got := e.stopCalls.Load(); got != stops {
		t.Fatalf("%s: Stop calls = %d, want %d", label, got, stops)
	}
	if got := e.started.Load(); got != started {
		t.Fatalf("%s: started = %v, want %v", label, got, started)
	}
	if n := e.overlapStarts.Load() + e.doubleStarts.Load() + e.startInStop.Load(); n != 0 {
		t.Fatalf("%s: %d overlapping/double Start calls", label, n)
	}
	if n := e.stopInStart.Load(); n != 0 {
		t.Fatalf("%s: Stop called %d times while its Start was in flight", label, n)
	}
	if n := e.lifecycleInDispatch.Load() + e.dispatchInLifecycle.Load(); n != 0 {
		t.Fatalf("%s: %d dispatch calls overlapped its Start/Stop", label, n)
	}
	wantListeners := int32(0)
	if started {
		wantListeners = 1
	}
	if got := e.listeners.Load(); got != wantListeners {
		t.Fatalf("%s: %d listeners wired, want %d (leaked listener)", label, got, wantListeners)
	}
}

func lup152WaitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(lup152Wait):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func lup152WaitErr(t *testing.T, ch <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(lup152Wait):
		t.Fatalf("timed out waiting for %s", what)
		return nil
	}
}

func lup152Go(fn func() error) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- fn() }()
	return ch
}

// lup152ContendedSignal installs sw's lifecycle-contention test hook. The
// returned channel receives once each time a Start or RegisterV2EngineErr
// finds lifecycle ownership held and is about to wait for it. Call before any
// goroutine uses sw.
func lup152ContendedSignal(sw *ConsensusSwitcher) <-chan struct{} {
	ch := make(chan struct{}, 64)
	sw.onLifeContended = func() { ch <- struct{}{} }
	return ch
}

// lup152WaitFor polls cond until it holds, failing the test after lup152Wait.
func lup152WaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(lup152Wait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Microsecond)
	}
}

// lup152Unpublished reports whether post-cutover dispatch currently fails
// closed (no v2 routable).
func lup152Unpublished(sw *ConsensusSwitcher) bool {
	_, err := sw.EngineAt(nil, lup152PostHeight)
	return errors.Is(err, ErrConsensusV2NotConfigured)
}

// hammerLUP152FailClosed checks fail-closed dispatch from several goroutines
// concurrently and fails the test on the first violation.
func hammerLUP152FailClosed(t *testing.T, sw *ConsensusSwitcher, v1 ConsensusEngine) {
	t.Helper()
	var (
		wg       sync.WaitGroup
		firstErr atomic.Pointer[error]
	)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if err := lup152CheckFailClosed(sw, v1); err != nil {
					firstErr.CompareAndSwap(nil, &err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if p := firstErr.Load(); p != nil {
		t.Fatalf("concurrent dispatch while v2.Start in flight: %v", *p)
	}
}

// TestLUP152_FailedLateV2StartFailsClosed: a late-registered v2 whose Start
// fails on a running switcher past cutover is never published; EngineAt and
// VerifySeal fail closed and the failed engine is never invoked or stopped.
func TestLUP152_FailedLateV2StartFailsClosed(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	defer func() { _ = sw.Stop() }()

	bad := newFailingLUP152Engine()
	if err := sw.RegisterV2EngineErr(bad); !errors.Is(err, errLUP152Start) {
		t.Fatalf("RegisterV2EngineErr(bad) err = %v, want %v", err, errLUP152Start)
	}
	assertLUP152FailClosed(t, sw, v1)
	assertLUP152State(t, sw, nil, v2Idle, true)
	assertLUP152Lifecycle(t, "bad", bad, 1, 0, false)
	if n := bad.dispatchCalls.Load(); n != 0 {
		t.Fatalf("failed v2 was dispatched %d times", n)
	}

	// The error-discarding variant must leave the same fail-closed state.
	bad2 := newFailingLUP152Engine()
	sw.RegisterV2Engine(bad2)
	assertLUP152FailClosed(t, sw, v1)
	assertLUP152State(t, sw, nil, v2Idle, true)
	assertLUP152Lifecycle(t, "bad2", bad2, 1, 0, false)
	if n := bad2.dispatchCalls.Load(); n != 0 {
		t.Fatalf("failed v2 (RegisterV2Engine) was dispatched %d times", n)
	}

	// Re-registering the same failed engine retries its Start (it is not
	// considered already registered) and fails closed again.
	if err := sw.RegisterV2EngineErr(bad); !errors.Is(err, errLUP152Start) {
		t.Fatalf("re-RegisterV2EngineErr(bad) err = %v, want %v", err, errLUP152Start)
	}
	assertLUP152Lifecycle(t, "bad retry", bad, 2, 0, false)
	assertLUP152FailClosed(t, sw, v1)

	// A working engine can still be registered afterwards and is dispatched.
	good := newLUP152Engine(MomentumVersionV3)
	if err := sw.RegisterV2EngineErr(good); err != nil {
		t.Fatalf("RegisterV2EngineErr(good): %v", err)
	}
	assertLUP152State(t, sw, good, v2Started, true)
	assertLUP152RoutesTo(t, sw, good)
	if got := sw.Version(); got != MomentumVersionV3 {
		t.Fatalf("Version() with started v2 = %d, want %d", got, MomentumVersionV3)
	}

	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "good", good, 1, 1, false)
	assertLUP152Lifecycle(t, "bad after Stop", bad, 2, 0, false)
	assertLUP152Lifecycle(t, "bad2 after Stop", bad2, 1, 0, false)
	if bad.dispatchCalls.Load()+bad2.dispatchCalls.Load() != 0 {
		t.Fatal("a failed v2 engine was dispatched")
	}
	if good.unstartedCalls.Load() != 0 {
		t.Fatalf("good v2 dispatched %d times while not started", good.unstartedCalls.Load())
	}
}

// TestLUP152_FailedReplacementStopsOldAndFailsClosed: replacing a started v2
// with one whose Start fails stops the old engine first and leaves no v2
// published; the stopped old engine is never restored or dispatched again.
func TestLUP152_FailedReplacementStopsOldAndFailsClosed(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	defer func() { _ = sw.Stop() }()

	old := newLUP152Engine(MomentumVersionV3)
	if err := sw.RegisterV2EngineErr(old); err != nil {
		t.Fatalf("RegisterV2EngineErr(old): %v", err)
	}
	assertLUP152RoutesTo(t, sw, old)
	oldDispatch := old.dispatchCalls.Load()

	bad := newFailingLUP152Engine()
	if err := sw.RegisterV2EngineErr(bad); !errors.Is(err, errLUP152Start) {
		t.Fatalf("RegisterV2EngineErr(bad) err = %v, want %v", err, errLUP152Start)
	}
	assertLUP152FailClosed(t, sw, v1)
	assertLUP152State(t, sw, nil, v2Idle, true)
	assertLUP152Lifecycle(t, "old", old, 1, 1, false)
	assertLUP152Lifecycle(t, "bad", bad, 1, 0, false)
	if got := old.dispatchCalls.Load(); got != oldDispatch {
		t.Fatalf("stopped old v2 dispatched %d more times after replacement", got-oldDispatch)
	}
	if n := bad.dispatchCalls.Load(); n != 0 {
		t.Fatalf("failed replacement v2 dispatched %d times", n)
	}

	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	// Neither engine is stopped (again) by the switcher's Stop.
	assertLUP152Lifecycle(t, "old after Stop", old, 1, 1, false)
	assertLUP152Lifecycle(t, "bad after Stop", bad, 1, 0, false)
	if old.stopUnstarted.Load()+bad.stopUnstarted.Load() != 0 {
		t.Fatal("switcher stopped a v2 engine it had not started")
	}
}

// TestLUP152_ConcurrentDispatchNeverReachesStartingV2: while a late-registered
// v2's Start is blocked, concurrent EngineAt/VerifySeal/MaxReorgDepth/Version
// fail closed and never invoke it; once Start succeeds it is dispatched, and
// no dispatch ever observes it unstarted.
func TestLUP152_ConcurrentDispatchNeverReachesStartingV2(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	defer func() { _ = sw.Stop() }()

	v2 := newGatedLUP152Engine(MomentumVersionV3, nil)
	regDone := lup152Go(func() error { return sw.RegisterV2EngineErr(v2) })
	lup152WaitClosed(t, v2.entered, "v2.Start to be entered")

	hammerLUP152FailClosed(t, sw, v1)
	assertLUP152State(t, sw, nil, v2Idle, true)
	if n := v2.dispatchCalls.Load(); n != 0 {
		t.Fatalf("v2 dispatched %d times while its Start was still in flight", n)
	}
	select {
	case err := <-regDone:
		t.Fatalf("RegisterV2EngineErr returned (%v) before v2.Start completed", err)
	default:
	}

	// Keep dispatching across the release: every dispatch that reaches v2 must
	// observe it already started.
	stopHammer := make(chan struct{})
	var (
		wg       sync.WaitGroup
		badErr   atomic.Pointer[error]
		reachedB atomic.Int64
	)
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopHammer:
					return
				default:
				}
				err := sw.VerifySeal(nil, lup152PostMomentum())
				switch {
				case err == nil:
					reachedB.Add(1)
				case !errors.Is(err, ErrConsensusV2NotConfigured):
					badErr.CompareAndSwap(nil, &err)
				}
				_ = sw.MaxReorgDepth(lup152PostHeight, 0)
				_ = sw.Version()
			}
		}()
	}
	close(v2.gate)
	if err := lup152WaitErr(t, regDone, "RegisterV2EngineErr"); err != nil {
		close(stopHammer)
		wg.Wait()
		t.Fatalf("RegisterV2EngineErr(v2): %v", err)
	}
	assertLUP152RoutesTo(t, sw, v2)
	close(stopHammer)
	wg.Wait()
	if p := badErr.Load(); p != nil {
		t.Fatalf("unexpected VerifySeal error across v2 publication: %v", *p)
	}
	if n := v2.unstartedCalls.Load(); n != 0 {
		t.Fatalf("v2 was dispatched %d times before its Start completed", n)
	}
	if v2.dispatchCalls.Load() == 0 {
		t.Fatal("v2 was never dispatched after its Start completed")
	}
	assertLUP152State(t, sw, v2, v2Started, true)
	assertLUP152Lifecycle(t, "v2", v2, 1, 0, true)
}

// TestLUP152_StopDuringBlockedLateV2Start: Stop is not blocked by an in-flight
// late v2.Start; when that Start later succeeds the engine is stopped, left
// unpublished, and RegisterV2EngineErr reports ErrConsensusV2StartAborted.
func TestLUP152_StopDuringBlockedLateV2Start(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}

	v2 := newGatedLUP152Engine(MomentumVersionV3, nil)
	regDone := lup152Go(func() error { return sw.RegisterV2EngineErr(v2) })
	lup152WaitClosed(t, v2.entered, "v2.Start to be entered")

	if err := lup152WaitErr(t, lup152Go(sw.Stop), "Stop while v2.Start is blocked"); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "v1 after Stop", v1, 1, 1, false)
	assertLUP152State(t, sw, nil, v2Idle, false)
	if n := v2.stopCalls.Load(); n != 0 {
		t.Fatalf("Stop stopped v2 (%d calls) before its Start returned", n)
	}

	close(v2.gate)
	if err := lup152WaitErr(t, regDone, "RegisterV2EngineErr"); !errors.Is(err, ErrConsensusV2StartAborted) {
		t.Fatalf("RegisterV2EngineErr err = %v, want ErrConsensusV2StartAborted", err)
	}
	assertLUP152Lifecycle(t, "v2", v2, 1, 1, false)
	if n := v2.stopUnstarted.Load(); n != 0 {
		t.Fatalf("v2 stopped %d times while not started", n)
	}
	assertLUP152State(t, sw, nil, v2Idle, false)
	if eng, err := sw.EngineAt(nil, lup152PostHeight); eng != nil || !errors.Is(err, ErrConsensusV2NotConfigured) {
		t.Fatalf("post-cutover EngineAt after aborted registration = (%s, %v), want fail closed", lup152Name(eng), err)
	}
	if err := sw.VerifySeal(nil, lup152PostMomentum()); !errors.Is(err, ErrConsensusV2NotConfigured) {
		t.Fatalf("post-cutover VerifySeal after aborted registration err = %v, want ErrConsensusV2NotConfigured", err)
	}
	if n := v2.dispatchCalls.Load(); n != 0 {
		t.Fatalf("aborted v2 dispatched %d times", n)
	}

	// Stop stays idempotent and does not stop v2 again.
	if err := sw.Stop(); err != nil {
		t.Fatalf("second sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "v2 after second Stop", v2, 1, 1, false)

	// Restarting must not resurrect the aborted registration.
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start (restart): %v", err)
	}
	assertLUP152FailClosed(t, sw, v1)
	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop (restart): %v", err)
	}
	assertLUP152Lifecycle(t, "v2 after restart", v2, 1, 1, false)
}

// TestLUP152_StopDuringBlockedFailingLateV2Start: same race, but the in-flight
// v2.Start fails; its error is returned, v2 is never stopped or published.
func TestLUP152_StopDuringBlockedFailingLateV2Start(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}

	v2 := newGatedLUP152Engine(MomentumVersionV3, errLUP152Start)
	regDone := lup152Go(func() error { return sw.RegisterV2EngineErr(v2) })
	lup152WaitClosed(t, v2.entered, "v2.Start to be entered")
	if err := lup152WaitErr(t, lup152Go(sw.Stop), "Stop while v2.Start is blocked"); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	close(v2.gate)
	if err := lup152WaitErr(t, regDone, "RegisterV2EngineErr"); !errors.Is(err, errLUP152Start) {
		t.Fatalf("RegisterV2EngineErr err = %v, want %v", err, errLUP152Start)
	}
	if eng, err := sw.EngineAt(nil, lup152PostHeight); eng != nil || !errors.Is(err, ErrConsensusV2NotConfigured) {
		t.Fatalf("post-cutover EngineAt = (%s, %v), want fail closed", lup152Name(eng), err)
	}
	assertLUP152Lifecycle(t, "v2", v2, 1, 0, false)
	assertLUP152Lifecycle(t, "v1", v1, 1, 1, false)
	assertLUP152State(t, sw, nil, v2Idle, false)
	if n := v2.dispatchCalls.Load(); n != 0 {
		t.Fatalf("failed v2 dispatched %d times", n)
	}
}

// TestLUP152_SwitcherStartV2FailureFailsClosedUntilRetry covers the analogous
// Start() bug: a registered v2 whose Start fails inside switcher.Start stays
// registered for a retry but is never routable while it has failed, on the
// stopped switcher too. A retry retries it; a registration clears or replaces
// it.
func TestLUP152_SwitcherStartV2FailureFailsClosedUntilRetry(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	bad := newFailingLUP152Engine()
	if err := sw.RegisterV2EngineErr(bad); err != nil {
		t.Fatalf("RegisterV2EngineErr on stopped switcher: %v", err)
	}
	assertLUP152Lifecycle(t, "bad before Start", bad, 0, 0, false)

	if err := sw.Start(context.Background()); !errors.Is(err, errLUP152Start) {
		t.Fatalf("sw.Start err = %v, want %v", err, errLUP152Start)
	}
	assertLUP152FailClosed(t, sw, v1)
	assertLUP152Lifecycle(t, "v1", v1, 1, 1, false)
	assertLUP152Lifecycle(t, "bad", bad, 1, 0, false)
	assertLUP152State(t, sw, bad, v2StartFailed, false)

	// Re-registering the failed engine is a no-op: it stays failed and
	// unroutable until a Start retries it.
	if err := sw.RegisterV2EngineErr(bad); err != nil {
		t.Fatalf("re-RegisterV2EngineErr(bad) on stopped switcher: %v", err)
	}
	assertLUP152State(t, sw, bad, v2StartFailed, false)
	assertLUP152FailClosed(t, sw, v1)

	// A retry retries the registered engine (failing again here, since this
	// engine always fails) instead of silently running v1 alone.
	if err := sw.Start(context.Background()); !errors.Is(err, errLUP152Start) {
		t.Fatalf("sw.Start retry err = %v, want %v", err, errLUP152Start)
	}
	assertLUP152Lifecycle(t, "bad after retry", bad, 2, 0, false)
	assertLUP152Lifecycle(t, "v1 after retry", v1, 2, 2, false)
	assertLUP152State(t, sw, bad, v2StartFailed, false)
	assertLUP152FailClosed(t, sw, v1)

	// Clearing the registration drops the failed engine: Start then runs v1
	// alone and post-cutover dispatch fails closed.
	if err := sw.RegisterV2EngineErr(nil); err != nil {
		t.Fatalf("RegisterV2EngineErr(nil): %v", err)
	}
	assertLUP152State(t, sw, nil, v2Idle, false)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start after clearing v2: %v", err)
	}
	assertLUP152FailClosed(t, sw, v1)
	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}

	// Replacing a failed engine on the stopped switcher registers the new one,
	// which the next Start starts and routes to.
	if err := sw.RegisterV2EngineErr(bad); err != nil {
		t.Fatalf("RegisterV2EngineErr(bad) again: %v", err)
	}
	if err := sw.Start(context.Background()); !errors.Is(err, errLUP152Start) {
		t.Fatalf("sw.Start with bad again err = %v, want %v", err, errLUP152Start)
	}
	good := newLUP152Engine(MomentumVersionV3)
	if err := sw.RegisterV2EngineErr(good); err != nil {
		t.Fatalf("RegisterV2EngineErr(good) over failed v2: %v", err)
	}
	assertLUP152State(t, sw, good, v2Idle, false)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start with good: %v", err)
	}
	assertLUP152State(t, sw, good, v2Started, true)
	assertLUP152RoutesTo(t, sw, good)
	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "bad at end", bad, 3, 0, false)
	assertLUP152Lifecycle(t, "good", good, 1, 1, false)
	if n := bad.dispatchCalls.Load(); n != 0 {
		t.Fatalf("failed v2 dispatched %d times", n)
	}
	if n := good.unstartedCalls.Load(); n != 0 {
		t.Fatalf("good v2 dispatched %d times while not started", n)
	}
}

// TestLUP152_SwitcherStartTransientV2FailureRetriesV2: a transient cold-start
// failure of a v2 registered while stopped (here a cancelled ctx) keeps v2
// configured. While stopped after the failure, post-cutover dispatch fails
// closed and never invokes it; a retry with a fresh ctx starts and routes to it
// rather than silently running v1 alone.
func TestLUP152_SwitcherStartTransientV2FailureRetriesV2(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	v2 := newLUP152Engine(MomentumVersionV3)
	v2.honorCtx = true
	if err := sw.RegisterV2EngineErr(v2); err != nil {
		t.Fatalf("RegisterV2EngineErr on stopped switcher: %v", err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sw.Start(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("sw.Start(cancelled) err = %v, want context.Canceled", err)
	}
	assertLUP152State(t, sw, v2, v2StartFailed, false)
	assertLUP152FailClosed(t, sw, v1)
	if n := v2.dispatchCalls.Load(); n != 0 {
		t.Fatalf("v2 dispatched %d times after its Start failed", n)
	}
	assertLUP152Lifecycle(t, "v1 after failed Start", v1, 1, 1, false)
	assertLUP152Lifecycle(t, "v2 after failed Start", v2, 1, 0, false)

	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start retry: %v", err)
	}
	assertLUP152State(t, sw, v2, v2Started, true)
	assertLUP152RoutesTo(t, sw, v2)
	if got := sw.Version(); got != MomentumVersionV3 {
		t.Fatalf("Version() after retry = %d, want v2's %d", got, MomentumVersionV3)
	}
	if v2.dispatchCalls.Load() == 0 {
		t.Fatal("v2 was not dispatched after a successful retry")
	}
	if n := v2.unstartedCalls.Load(); n != 0 {
		t.Fatalf("v2 dispatched %d times while not started", n)
	}
	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "v2", v2, 2, 1, false)
	assertLUP152Lifecycle(t, "v1", v1, 2, 2, false)
}

// TestLUP152_SwitcherStartWithholdsV2UntilStarted: while switcher.Start is
// blocked in v2.Start, post-cutover dispatch fails closed instead of reaching
// the unstarted registered v2.
func TestLUP152_SwitcherStartWithholdsV2UntilStarted(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	v2 := newGatedLUP152Engine(MomentumVersionV3, nil)
	if err := sw.RegisterV2EngineErr(v2); err != nil {
		t.Fatalf("RegisterV2EngineErr: %v", err)
	}

	startDone := lup152Go(func() error { return sw.Start(context.Background()) })
	lup152WaitClosed(t, v2.entered, "v2.Start to be entered")
	hammerLUP152FailClosed(t, sw, v1)
	assertLUP152State(t, sw, v2, v2Starting, true)
	if n := v2.dispatchCalls.Load(); n != 0 {
		t.Fatalf("registered v2 dispatched %d times while switcher.Start was starting it", n)
	}

	close(v2.gate)
	if err := lup152WaitErr(t, startDone, "switcher Start"); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	assertLUP152State(t, sw, v2, v2Started, true)
	assertLUP152RoutesTo(t, sw, v2)
	if n := v2.unstartedCalls.Load(); n != 0 {
		t.Fatalf("v2 dispatched %d times while not started", n)
	}
	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "v2", v2, 1, 1, false)
}

// TestLUP152_StopDuringSwitcherStartV2: a Stop that overtakes switcher.Start
// while v2.Start is blocked must not leave v2 running; v2 stays registered
// (as after Start then Stop) and the next Start starts and publishes it.
func TestLUP152_StopDuringSwitcherStartV2(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	v2 := newGatedLUP152Engine(MomentumVersionV3, nil)
	if err := sw.RegisterV2EngineErr(v2); err != nil {
		t.Fatalf("RegisterV2EngineErr: %v", err)
	}

	startDone := lup152Go(func() error { return sw.Start(context.Background()) })
	lup152WaitClosed(t, v2.entered, "v2.Start to be entered")
	if err := lup152WaitErr(t, lup152Go(sw.Stop), "Stop while switcher Start is blocked"); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "v1 after Stop", v1, 1, 1, false)
	assertLUP152State(t, sw, v2, v2Starting, false)
	assertLUP152FailClosed(t, sw, v1)
	if n := v2.stopCalls.Load(); n != 0 {
		t.Fatalf("Stop stopped v2 (%d calls) while its Start was in flight", n)
	}

	close(v2.gate)
	if err := lup152WaitErr(t, startDone, "switcher Start"); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	assertLUP152Lifecycle(t, "v2", v2, 1, 1, false)
	if n := v2.stopUnstarted.Load(); n != 0 {
		t.Fatalf("v2 stopped %d times while not started", n)
	}
	assertLUP152State(t, sw, v2, v2Idle, false)

	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start (restart): %v", err)
	}
	assertLUP152State(t, sw, v2, v2Started, true)
	assertLUP152RoutesTo(t, sw, v2)
	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop (restart): %v", err)
	}
	assertLUP152Lifecycle(t, "v2 after restart", v2, 2, 2, false)
	if n := v2.unstartedCalls.Load(); n != 0 {
		t.Fatalf("v2 dispatched %d times while not started", n)
	}
}

// TestLUP152_StopDuringSwitcherStartFailingV2: a Stop that overtakes
// switcher.Start while v2.Start is blocked, followed by v2.Start failing,
// returns the start error, keeps v2 registered but failed (unroutable), and
// stops v1 exactly once.
func TestLUP152_StopDuringSwitcherStartFailingV2(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	v2 := newGatedLUP152Engine(MomentumVersionV3, errLUP152Start)
	if err := sw.RegisterV2EngineErr(v2); err != nil {
		t.Fatalf("RegisterV2EngineErr: %v", err)
	}

	startDone := lup152Go(func() error { return sw.Start(context.Background()) })
	lup152WaitClosed(t, v2.entered, "v2.Start to be entered")
	if err := lup152WaitErr(t, lup152Go(sw.Stop), "Stop while switcher Start is blocked"); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	close(v2.gate)
	if err := lup152WaitErr(t, startDone, "switcher Start"); !errors.Is(err, errLUP152Start) {
		t.Fatalf("sw.Start err = %v, want %v", err, errLUP152Start)
	}
	if eng, err := sw.EngineAt(nil, lup152PostHeight); eng != nil || !errors.Is(err, ErrConsensusV2NotConfigured) {
		t.Fatalf("post-cutover EngineAt = (%s, %v), want fail closed", lup152Name(eng), err)
	}
	assertLUP152Lifecycle(t, "v1", v1, 1, 1, false)
	assertLUP152Lifecycle(t, "v2", v2, 1, 0, false)
	if n := v1.stopUnstarted.Load(); n != 0 {
		t.Fatalf("v1 stopped %d extra times after the concurrent Stop", n)
	}
	assertLUP152State(t, sw, v2, v2StartFailed, false)
	if n := v2.dispatchCalls.Load(); n != 0 {
		t.Fatalf("failed v2 dispatched %d times", n)
	}
}

// TestLUP152_RestartWaitsForInFlightStopTeardown: a Start racing a Stop that
// is still stopping v2 must wait for that teardown instead of restarting v2
// mid-Stop (which would publish an engine that is about to be stopped).
func TestLUP152_RestartWaitsForInFlightStopTeardown(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	v2 := newLUP152Engine(MomentumVersionV3)
	v2.stopGate = make(chan struct{})
	if err := sw.RegisterV2EngineErr(v2); err != nil {
		t.Fatalf("RegisterV2EngineErr: %v", err)
	}

	stopDone := lup152Go(sw.Stop)
	lup152WaitClosed(t, v2.stopEntered, "v2.Stop to be entered")
	startDone := lup152Go(func() error { return sw.Start(context.Background()) })
	select {
	case err := <-startDone:
		t.Fatalf("sw.Start returned (%v) while Stop was still stopping v2", err)
	case <-time.After(50 * time.Millisecond):
	}
	if n := v2.startCalls.Load(); n != 1 {
		t.Fatalf("v2 Start calls = %d while its Stop was in flight, want 1", n)
	}

	close(v2.stopGate)
	if err := lup152WaitErr(t, stopDone, "sw.Stop"); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	if err := lup152WaitErr(t, startDone, "sw.Start (restart)"); err != nil {
		t.Fatalf("sw.Start (restart): %v", err)
	}
	assertLUP152Lifecycle(t, "v2", v2, 2, 1, true)
	assertLUP152Lifecycle(t, "v1", v1, 2, 1, true)
	assertLUP152State(t, sw, v2, v2Started, true)
	assertLUP152RoutesTo(t, sw, v2)
	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "v2 after Stop", v2, 2, 2, false)
}

// TestLUP152_RestartWaitForTeardownHonorsContext: a Start blocked behind an
// in-flight Stop teardown returns its context error once ctx is cancelled and
// starts nothing.
func TestLUP152_RestartWaitForTeardownHonorsContext(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	v2 := newLUP152Engine(MomentumVersionV3)
	v2.stopGate = make(chan struct{})
	if err := sw.RegisterV2EngineErr(v2); err != nil {
		t.Fatalf("RegisterV2EngineErr: %v", err)
	}
	stopDone := lup152Go(sw.Stop)
	lup152WaitClosed(t, v2.stopEntered, "v2.Stop to be entered")

	ctx, cancel := context.WithCancel(context.Background())
	startDone := lup152Go(func() error { return sw.Start(ctx) })
	cancel()
	if err := lup152WaitErr(t, startDone, "cancelled sw.Start"); !errors.Is(err, context.Canceled) {
		t.Fatalf("sw.Start err = %v, want context.Canceled", err)
	}
	close(v2.stopGate)
	if err := lup152WaitErr(t, stopDone, "sw.Stop"); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "v2", v2, 1, 1, false)
	assertLUP152Lifecycle(t, "v1", v1, 1, 1, false)
	assertLUP152State(t, sw, v2, v2Idle, false)
}

// TestLUP152_RegisterWaitsForInFlightStopTeardown: registrations made while
// Stop is still stopping v2 wait for that teardown. Clearing and re-registering
// the engine being stopped therefore cannot make it routable (as a stopped
// registration) while its Stop is still running.
func TestLUP152_RegisterWaitsForInFlightStopTeardown(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	v2 := newLUP152Engine(MomentumVersionV3)
	v2.stopGate = make(chan struct{})
	if err := sw.RegisterV2EngineErr(v2); err != nil {
		t.Fatalf("RegisterV2EngineErr: %v", err)
	}
	stopDone := lup152Go(sw.Stop)
	lup152WaitClosed(t, v2.stopEntered, "v2.Stop to be entered")

	regDone := lup152Go(func() error {
		if err := sw.RegisterV2EngineErr(nil); err != nil {
			return err
		}
		return sw.RegisterV2EngineErr(v2)
	})
	select {
	case err := <-regDone:
		t.Fatalf("registrations returned (%v) while Stop was still stopping v2", err)
	case <-time.After(50 * time.Millisecond):
	}
	assertLUP152FailClosed(t, sw, v1)
	if n := v2.dispatchCalls.Load(); n != 0 {
		t.Fatalf("v2 dispatched %d times while Stop was stopping it", n)
	}

	close(v2.stopGate)
	if err := lup152WaitErr(t, stopDone, "sw.Stop"); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	if err := lup152WaitErr(t, regDone, "registrations"); err != nil {
		t.Fatalf("registrations: %v", err)
	}
	assertLUP152Lifecycle(t, "v2", v2, 1, 1, false)
	assertLUP152State(t, sw, v2, v2Idle, false)
	// Now a stopped registration, v2 is routable like the stopped v1.
	assertLUP152RoutesTo(t, sw, v2)
}

// TestLUP152_StopWhileReplacingSkipsNewV2Start: if Stop runs while a
// replacement is still stopping the old v2, the new engine is never started
// and the registration reports ErrConsensusV2StartAborted.
func TestLUP152_StopWhileReplacingSkipsNewV2Start(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	old := newLUP152Engine(MomentumVersionV3)
	old.stopGate = make(chan struct{})
	if err := sw.RegisterV2EngineErr(old); err != nil {
		t.Fatalf("RegisterV2EngineErr(old): %v", err)
	}

	nu := newLUP152Engine(MomentumVersionV3)
	regDone := lup152Go(func() error { return sw.RegisterV2EngineErr(nu) })
	lup152WaitClosed(t, old.stopEntered, "old.Stop to be entered")
	if eng, err := sw.EngineAt(nil, lup152PostHeight); eng != nil || !errors.Is(err, ErrConsensusV2NotConfigured) {
		t.Fatalf("post-cutover EngineAt while old v2 stops = (%s, %v), want fail closed", lup152Name(eng), err)
	}
	if err := lup152WaitErr(t, lup152Go(sw.Stop), "Stop while old v2 is stopping"); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	close(old.stopGate)
	if err := lup152WaitErr(t, regDone, "RegisterV2EngineErr(nu)"); !errors.Is(err, ErrConsensusV2StartAborted) {
		t.Fatalf("RegisterV2EngineErr(nu) err = %v, want ErrConsensusV2StartAborted", err)
	}
	assertLUP152Lifecycle(t, "nu", nu, 0, 0, false)
	assertLUP152Lifecycle(t, "old", old, 1, 1, false)
	assertLUP152Lifecycle(t, "v1", v1, 1, 1, false)
	assertLUP152State(t, sw, nil, v2Idle, false)
}

// assertLUP152V1Ownership checks the switcher's v1 teardown-ownership flags.
func assertLUP152V1Ownership(t *testing.T, sw *ConsensusSwitcher, wantStarting, wantStarted bool) {
	t.Helper()
	sw.mu.RLock()
	starting, started := sw.v1Starting, sw.v1Started
	sw.mu.RUnlock()
	if starting != wantStarting || started != wantStarted {
		t.Fatalf("v1 ownership = (v1Starting=%v, v1Started=%v), want (%v, %v)", starting, started, wantStarting, wantStarted)
	}
}

// TestLUP152_StopDuringSwitcherStartV1: a Stop that overtakes v1.Start never
// stops v1 while its Start is in flight. The overtaken Start is v1's single
// teardown owner and stops it exactly once after v1.Start returns, so v1 is
// not left running and no listener leaks. (v1 models LegacyDposV1, which
// claims its listener flag before registering the listener: a Stop overlapping
// that Start clears the flag early, and the listener registered afterwards is
// never unregistered.)
func TestLUP152_StopDuringSwitcherStartV1(t *testing.T) {
	v1 := newGatedLUP152Engine(1, nil)
	sw := newLUP152Switcher(t, v1)

	startDone := lup152Go(func() error { return sw.Start(context.Background()) })
	lup152WaitClosed(t, v1.entered, "v1.Start to be entered")
	assertLUP152V1Ownership(t, sw, true, false)
	if err := lup152WaitErr(t, lup152Go(sw.Stop), "Stop while v1.Start is blocked"); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	if n := v1.stopCalls.Load(); n != 0 {
		t.Fatalf("Stop called v1.Stop %d times while v1.Start was in flight", n)
	}
	assertLUP152State(t, sw, nil, v2Idle, false)

	close(v1.gate)
	if err := lup152WaitErr(t, startDone, "switcher Start"); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	// Exactly one Stop for the one Start, never overlapping it, and no
	// listener left wired.
	assertLUP152Lifecycle(t, "v1", v1, 1, 1, false)
	if n := v1.stopUnstarted.Load(); n != 0 {
		t.Fatalf("v1 stopped %d times while not started", n)
	}
	assertLUP152State(t, sw, nil, v2Idle, false)
	assertLUP152V1Ownership(t, sw, false, false)

	// A Stop with nothing running stays a no-op, and a restart/Stop cycle
	// stops v1 exactly once more.
	if err := sw.Stop(); err != nil {
		t.Fatalf("idle sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "v1 after idle Stop", v1, 1, 1, false)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start (restart): %v", err)
	}
	assertLUP152V1Ownership(t, sw, false, true)
	assertLUP152Lifecycle(t, "v1 restarted", v1, 2, 1, true)
	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop (restart): %v", err)
	}
	assertLUP152Lifecycle(t, "v1 after restart", v1, 2, 2, false)
	assertLUP152V1Ownership(t, sw, false, false)
}

// TestLUP152_RegisterDuringSwitcherStartIsSerialized: a registration racing a
// blocked switcher.Start waits for it, then replaces (and stops) the engine
// Start brought up; no engine is left running unpublished.
func TestLUP152_RegisterDuringSwitcherStartIsSerialized(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	contended := lup152ContendedSignal(sw)
	a := newGatedLUP152Engine(MomentumVersionV3, nil)
	if err := sw.RegisterV2EngineErr(a); err != nil {
		t.Fatalf("RegisterV2EngineErr(a): %v", err)
	}
	startDone := lup152Go(func() error { return sw.Start(context.Background()) })
	lup152WaitClosed(t, a.entered, "a.Start to be entered")

	b := newLUP152Engine(MomentumVersionV3)
	regDone := lup152Go(func() error { return sw.RegisterV2EngineErr(b) })
	lup152WaitClosed(t, contended, "RegisterV2EngineErr(b) to queue behind switcher.Start")
	select {
	case err := <-regDone:
		t.Fatalf("RegisterV2EngineErr(b) returned (%v) while switcher.Start was in flight", err)
	default:
	}
	assertLUP152Lifecycle(t, "b while Start in flight", b, 0, 0, false)

	close(a.gate)
	if err := lup152WaitErr(t, startDone, "switcher Start"); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	if err := lup152WaitErr(t, regDone, "RegisterV2EngineErr(b)"); err != nil {
		t.Fatalf("RegisterV2EngineErr(b): %v", err)
	}
	assertLUP152Lifecycle(t, "a", a, 1, 1, false)
	assertLUP152Lifecycle(t, "b", b, 1, 0, true)
	assertLUP152State(t, sw, b, v2Started, true)
	assertLUP152RoutesTo(t, sw, b)
	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "b after Stop", b, 1, 1, false)
}

// TestLUP152_ConcurrentSameEngineRegistrationStartsOnce: concurrent
// registrations of the same engine never start it twice. The second
// registration is gated to contend for lifecycle ownership while the first is
// still inside v2.Start.
func TestLUP152_ConcurrentSameEngineRegistrationStartsOnce(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	defer func() { _ = sw.Stop() }()
	contended := lup152ContendedSignal(sw)

	v2 := newGatedLUP152Engine(MomentumVersionV3, nil)
	first := lup152Go(func() error { return sw.RegisterV2EngineErr(v2) })
	lup152WaitClosed(t, v2.entered, "v2.Start to be entered")
	second := lup152Go(func() error { return sw.RegisterV2EngineErr(v2) })
	lup152WaitClosed(t, contended, "second registration to contend with the first")
	select {
	case err := <-second:
		t.Fatalf("second RegisterV2EngineErr returned (%v) while the first was starting v2", err)
	default:
	}
	assertLUP152Lifecycle(t, "v2 while both registrations are in flight", v2, 1, 0, false)
	close(v2.gate)
	if err := lup152WaitErr(t, first, "first registration"); err != nil {
		t.Fatalf("first RegisterV2EngineErr: %v", err)
	}
	if err := lup152WaitErr(t, second, "second registration"); err != nil {
		t.Fatalf("second RegisterV2EngineErr: %v", err)
	}
	assertLUP152Lifecycle(t, "v2", v2, 1, 0, true)
	assertLUP152State(t, sw, v2, v2Started, true)
}

// TestLUP152_InFlightDispatchDelaysV2Teardown: a VerifySeal, MaxReorgDepth or
// Version call already running on the started v2 pins it. A concurrent
// RegisterV2EngineErr(nil), RegisterV2EngineErr(replacement) or Stop unpublishes
// v2 at once (later dispatch fails closed and never reaches it) but does not
// stop it until the in-flight call returns, so that call never runs on a
// stopping or stopped engine.
func TestLUP152_InFlightDispatchDelaysV2Teardown(t *testing.T) {
	calls := []struct {
		name string
		call func(*ConsensusSwitcher) error
	}{
		{"VerifySeal", func(sw *ConsensusSwitcher) error {
			return sw.VerifySeal(nil, lup152PostMomentum())
		}},
		{"MaxReorgDepth", func(sw *ConsensusSwitcher) error {
			if got := sw.MaxReorgDepth(lup152PostHeight, 0); got != 0 {
				return fmt.Errorf("MaxReorgDepth = %d, want v2's 0", got)
			}
			return nil
		}},
		{"Version", func(sw *ConsensusSwitcher) error {
			if got := sw.Version(); got != MomentumVersionV3 {
				return fmt.Errorf("Version() = %d, want v2's %d", got, MomentumVersionV3)
			}
			return nil
		}},
	}
	ops := []struct {
		name string
		run  func(sw *ConsensusSwitcher, replacement ConsensusEngine) error
	}{
		{"clear", func(sw *ConsensusSwitcher, _ ConsensusEngine) error { return sw.RegisterV2EngineErr(nil) }},
		{"replace", func(sw *ConsensusSwitcher, nu ConsensusEngine) error { return sw.RegisterV2EngineErr(nu) }},
		{"stop", func(sw *ConsensusSwitcher, _ ConsensusEngine) error { return sw.Stop() }},
	}
	for _, c := range calls {
		for _, op := range ops {
			t.Run(c.name+"/"+op.name, func(t *testing.T) {
				v1 := newLUP152Engine(1)
				sw := newLUP152Switcher(t, v1)
				if err := sw.Start(context.Background()); err != nil {
					t.Fatalf("sw.Start: %v", err)
				}
				defer func() { _ = sw.Stop() }()
				old := newDispatchGatedLUP152Engine(MomentumVersionV3)
				if err := sw.RegisterV2EngineErr(old); err != nil {
					t.Fatalf("RegisterV2EngineErr(old): %v", err)
				}
				nu := newLUP152Engine(MomentumVersionV3)

				callDone := lup152Go(func() error { return c.call(sw) })
				lup152WaitClosed(t, old.dispatchEnter, c.name+" to enter old v2")
				opDone := lup152Go(func() error { return op.run(sw, nu) })
				lup152WaitFor(t, "old v2 to be unpublished", func() bool { return lup152Unpublished(sw) })
				if err := sw.VerifySeal(nil, lup152PostMomentum()); !errors.Is(err, ErrConsensusV2NotConfigured) {
					t.Fatalf("VerifySeal while old v2 drains err = %v, want ErrConsensusV2NotConfigured", err)
				}
				if got := sw.MaxReorgDepth(lup152PostHeight, 0); got != 0 {
					t.Fatalf("MaxReorgDepth while old v2 drains = %d, want 0", got)
				}
				if got := sw.Version(); got != 1 {
					t.Fatalf("Version() while old v2 drains = %d, want v1's 1", got)
				}
				select {
				case err := <-opDone:
					t.Fatalf("%s returned (%v) while %s was still running on old v2", op.name, err, c.name)
				case <-time.After(50 * time.Millisecond):
				}
				if n := old.stopCalls.Load(); n != 0 {
					t.Fatalf("old v2 stopped (%d calls) while %s was still running on it", n, c.name)
				}
				if n := old.dispatchCalls.Load(); n != 1 {
					t.Fatalf("old v2 dispatched %d times, want only the in-flight call", n)
				}
				assertLUP152Lifecycle(t, "replacement before old drained", nu, 0, 0, false)

				close(old.dispatchGate)
				if err := lup152WaitErr(t, callDone, c.name); err != nil {
					t.Fatalf("in-flight %s: %v", c.name, err)
				}
				if err := lup152WaitErr(t, opDone, op.name); err != nil {
					t.Fatalf("%s: %v", op.name, err)
				}
				// One Start, one Stop, and the call overlapped neither.
				assertLUP152Lifecycle(t, "old", old, 1, 1, false)
				if n := old.unstartedCalls.Load(); n != 0 {
					t.Fatalf("in-flight %s ran on old v2 after it was stopped", c.name)
				}
				if n := old.dispatchCalls.Load(); n != 1 {
					t.Fatalf("old v2 dispatched %d times after it was unpublished", n-1)
				}
				switch op.name {
				case "clear":
					assertLUP152State(t, sw, nil, v2Idle, true)
					assertLUP152FailClosed(t, sw, v1)
				case "replace":
					assertLUP152State(t, sw, nu, v2Started, true)
					assertLUP152RoutesTo(t, sw, nu)
					assertLUP152Lifecycle(t, "replacement", nu, 1, 0, true)
				case "stop":
					// Registered and stopped (routable again only as a stopped
					// registration, like v1).
					assertLUP152State(t, sw, old, v2Idle, false)
					assertLUP152Lifecycle(t, "v1", v1, 1, 1, false)
				}
				if n := old.dispatchCalls.Load(); n != 1 {
					t.Fatalf("old v2 dispatched %d times after it was unpublished", n-1)
				}
			})
		}
	}
}

// TestLUP152_ColdStartDrainsStoppedModeDispatch: a dispatch call that reached
// v2 while the switcher was stopped (the stopped-registration exception) pins
// it; switcher.Start withdraws v2 from dispatch at once but calls v2.Start only
// after that call has returned.
func TestLUP152_ColdStartDrainsStoppedModeDispatch(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)
	v2 := newDispatchGatedLUP152Engine(MomentumVersionV3)
	if err := sw.RegisterV2EngineErr(v2); err != nil {
		t.Fatalf("RegisterV2EngineErr on stopped switcher: %v", err)
	}

	callDone := lup152Go(func() error { return sw.VerifySeal(nil, lup152PostMomentum()) })
	lup152WaitClosed(t, v2.dispatchEnter, "stopped-mode VerifySeal to enter v2")
	startDone := lup152Go(func() error { return sw.Start(context.Background()) })
	lup152WaitFor(t, "v2 to be withdrawn from dispatch", func() bool { return lup152Unpublished(sw) })
	select {
	case <-v2.entered:
		t.Fatal("v2.Start called while a dispatch call was still running on it")
	case err := <-startDone:
		t.Fatalf("sw.Start returned (%v) before the in-flight dispatch call drained", err)
	case <-time.After(50 * time.Millisecond):
	}
	assertLUP152State(t, sw, v2, v2Starting, true)
	assertLUP152Lifecycle(t, "v2 while draining", v2, 0, 0, false)

	close(v2.dispatchGate)
	if err := lup152WaitErr(t, callDone, "stopped-mode VerifySeal"); err != nil {
		t.Fatalf("stopped-mode VerifySeal: %v", err)
	}
	if err := lup152WaitErr(t, startDone, "sw.Start"); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	assertLUP152State(t, sw, v2, v2Started, true)
	assertLUP152RoutesTo(t, sw, v2)
	assertLUP152Lifecycle(t, "v2", v2, 1, 0, true)
	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	assertLUP152Lifecycle(t, "v2 after Stop", v2, 1, 1, false)
}

// TestLUP152_QueuedStartHonorsContext: a Start queued behind another lifecycle
// owner (a slow registration, or a restart waiting out a blocked Stop
// teardown) returns ctx.Err() as soon as its ctx is cancelled, without waiting
// for that owner, and starts nothing.
func TestLUP152_QueuedStartHonorsContext(t *testing.T) {
	t.Run("behind slow registration", func(t *testing.T) {
		v1 := newLUP152Engine(1)
		sw := newLUP152Switcher(t, v1)
		contended := lup152ContendedSignal(sw)
		if err := sw.Start(context.Background()); err != nil {
			t.Fatalf("sw.Start: %v", err)
		}
		v2 := newGatedLUP152Engine(MomentumVersionV3, nil)
		regDone := lup152Go(func() error { return sw.RegisterV2EngineErr(v2) })
		lup152WaitClosed(t, v2.entered, "v2.Start to be entered")
		if err := lup152WaitErr(t, lup152Go(sw.Stop), "Stop during slow registration"); err != nil {
			t.Fatalf("sw.Stop: %v", err)
		}

		first := lup152Go(func() error { return sw.Start(context.Background()) })
		lup152WaitClosed(t, contended, "first restart to queue behind the registration")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		second := lup152Go(func() error { return sw.Start(ctx) })
		lup152WaitClosed(t, contended, "second restart to queue behind the registration")
		cancel()
		if err := lup152WaitErr(t, second, "cancelled queued Start"); !errors.Is(err, context.Canceled) {
			t.Fatalf("queued sw.Start(ctx) err = %v, want context.Canceled", err)
		}
		select {
		case err := <-first:
			t.Fatalf("first queued Start returned (%v) while the registration owned the lifecycle", err)
		case err := <-regDone:
			t.Fatalf("registration returned (%v) before its v2.Start was released", err)
		default:
		}
		assertLUP152Lifecycle(t, "v1 while queued", v1, 1, 1, false)

		close(v2.gate)
		if err := lup152WaitErr(t, regDone, "RegisterV2EngineErr"); !errors.Is(err, ErrConsensusV2StartAborted) {
			t.Fatalf("RegisterV2EngineErr err = %v, want ErrConsensusV2StartAborted", err)
		}
		if err := lup152WaitErr(t, first, "first queued Start"); err != nil {
			t.Fatalf("first queued Start: %v", err)
		}
		assertLUP152State(t, sw, nil, v2Idle, true)
		assertLUP152Lifecycle(t, "v1 restarted once", v1, 2, 1, true)
		assertLUP152Lifecycle(t, "v2", v2, 1, 1, false)
		if err := sw.Stop(); err != nil {
			t.Fatalf("sw.Stop: %v", err)
		}
		assertLUP152Lifecycle(t, "v1 after Stop", v1, 2, 2, false)
	})

	t.Run("behind blocked Stop teardown", func(t *testing.T) {
		v1 := newLUP152Engine(1)
		sw := newLUP152Switcher(t, v1)
		contended := lup152ContendedSignal(sw)
		if err := sw.Start(context.Background()); err != nil {
			t.Fatalf("sw.Start: %v", err)
		}
		v2 := newLUP152Engine(MomentumVersionV3)
		v2.stopGate = make(chan struct{})
		if err := sw.RegisterV2EngineErr(v2); err != nil {
			t.Fatalf("RegisterV2EngineErr: %v", err)
		}
		stopDone := lup152Go(sw.Stop)
		lup152WaitClosed(t, v2.stopEntered, "v2.Stop to be entered")

		// The first restart takes lifecycle ownership and waits out the
		// teardown; the second queues behind it.
		first := lup152Go(func() error { return sw.Start(context.Background()) })
		lup152WaitFor(t, "first restart to take lifecycle ownership", func() bool {
			return len(sw.lifecycleSem()) == 1
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		second := lup152Go(func() error { return sw.Start(ctx) })
		lup152WaitClosed(t, contended, "second restart to queue behind the first")
		cancel()
		if err := lup152WaitErr(t, second, "cancelled queued Start"); !errors.Is(err, context.Canceled) {
			t.Fatalf("queued sw.Start(ctx) err = %v, want context.Canceled", err)
		}
		select {
		case err := <-first:
			t.Fatalf("first restart returned (%v) while Stop was still stopping v2", err)
		case err := <-stopDone:
			t.Fatalf("sw.Stop returned (%v) before v2.Stop was released", err)
		default:
		}
		assertLUP152Lifecycle(t, "v2 while queued", v2, 1, 1, true)

		close(v2.stopGate)
		if err := lup152WaitErr(t, stopDone, "sw.Stop"); err != nil {
			t.Fatalf("sw.Stop: %v", err)
		}
		if err := lup152WaitErr(t, first, "first restart"); err != nil {
			t.Fatalf("first restart: %v", err)
		}
		assertLUP152State(t, sw, v2, v2Started, true)
		assertLUP152Lifecycle(t, "v2 restarted once", v2, 2, 1, true)
		assertLUP152Lifecycle(t, "v1 restarted once", v1, 2, 1, true)
		if err := sw.Stop(); err != nil {
			t.Fatalf("sw.Stop: %v", err)
		}
		assertLUP152Lifecycle(t, "v2 after Stop", v2, 2, 2, false)
	})
}

// TestLUP152_LifecycleStress races Start (sometimes with a cancelled ctx),
// Stop from two goroutines (so Stop overtakes in-flight Starts and
// registrations), registrations of good, transiently failing, failing and nil
// engines, and dispatch. Every engine (v1 included) must see strictly
// alternating Start/Stop: no overlapping or double Start, no Stop overlapping a
// Start, no Stop of an engine the switcher did not start, exactly one Stop per
// successful Start, and no leaked listener. No v2 dispatch call may overlap
// that engine's Start or Stop, no engine may be left running after the final
// Stop, and a failing engine is never stopped.
func TestLUP152_LifecycleStress(t *testing.T) {
	v1 := newLUP152Engine(1)
	sw := newLUP152Switcher(t, v1)

	goods := make([]*lup152Engine, 4)
	for i := range goods {
		goods[i] = newLUP152Engine(MomentumVersionV3)
	}
	goods[len(goods)-1].honorCtx = true // fails transiently under a cancelled ctx
	bads := make([]*lup152Engine, 2)
	for i := range bads {
		bads[i] = newFailingLUP152Engine()
	}

	const iters = 300
	regsDone := make(chan struct{})
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	var lwg sync.WaitGroup
	lwg.Add(2)
	go func() { // lifecycle: keeps toggling until every registrar has finished
		defer lwg.Done()
		for i := 0; ; i++ {
			select {
			case <-regsDone:
				return
			default:
			}
			ctx := context.Background()
			if i%5 == 4 {
				ctx = cancelled
			}
			_ = sw.Start(ctx)
			runtime.Gosched()
			if i%3 != 0 {
				_ = sw.Stop()
			}
			runtime.Gosched()
		}
	}()
	go func() { // stopper: overtakes in-flight Starts and registrations
		defer lwg.Done()
		for i := 0; ; i++ {
			select {
			case <-regsDone:
				return
			default:
			}
			if i%8 == 0 {
				_ = sw.Stop()
			}
			runtime.Gosched()
		}
	}()
	var rwg sync.WaitGroup
	for r := 0; r < 2; r++ {
		rwg.Add(1)
		go func(seed int64) { // registrars
			defer rwg.Done()
			rng := rand.New(rand.NewSource(seed))
			for i := 0; i < iters; i++ {
				switch k := rng.Intn(len(goods) + len(bads) + 1); {
				case k < len(goods):
					_ = sw.RegisterV2EngineErr(goods[k])
				case k < len(goods)+len(bads):
					_ = sw.RegisterV2EngineErr(bads[k-len(goods)])
				default:
					_ = sw.RegisterV2EngineErr(nil)
				}
				runtime.Gosched()
			}
		}(int64(r + 1))
	}
	stopDispatch := make(chan struct{})
	var dwg sync.WaitGroup
	for d := 0; d < 4; d++ {
		dwg.Add(1)
		go func() { // dispatchers
			defer dwg.Done()
			for {
				select {
				case <-stopDispatch:
					return
				default:
				}
				_ = sw.VerifySeal(nil, lup152PostMomentum())
				_ = sw.VerifySeal(nil, lup152PreMomentum())
				_, _ = sw.EngineAt(nil, lup152PostHeight)
				_ = sw.MaxReorgDepth(lup152PostHeight, 0)
				_ = sw.Version()
				runtime.Gosched()
			}
		}()
	}
	rwg.Wait()
	close(regsDone)
	lwg.Wait()
	close(stopDispatch)
	dwg.Wait()
	if err := sw.Stop(); err != nil {
		t.Fatalf("final sw.Stop: %v", err)
	}

	sw.mu.RLock()
	running, stopping := sw.running, sw.stopping
	v1Starting, v1Started := sw.v1Starting, sw.v1Started
	state := v2Idle
	if sw.v2 != nil {
		state = sw.v2.state
	}
	sw.mu.RUnlock()
	if running || stopping != nil || v1Starting || v1Started || (state != v2Idle && state != v2StartFailed) {
		t.Fatalf("after final Stop: running=%v stopping=%v v1Starting=%v v1Started=%v v2 state=%s",
			running, stopping != nil, v1Starting, v1Started, state)
	}
	checkBalanced := func(label string, e *lup152Engine, checkDispatch bool) {
		t.Helper()
		if e.started.Load() {
			t.Fatalf("%s left running after final Stop", label)
		}
		if n := e.overlapStarts.Load() + e.doubleStarts.Load() + e.startInStop.Load(); n != 0 {
			t.Fatalf("%s: %d overlapping/double Start calls", label, n)
		}
		if n := e.stopInStart.Load(); n != 0 {
			t.Fatalf("%s: Stop called %d times while its Start was in flight", label, n)
		}
		if n := e.stopUnstarted.Load(); n != 0 {
			t.Fatalf("%s: switcher stopped it %d times while not started", label, n)
		}
		if starts, stops := e.startOKs.Load(), e.stopCalls.Load(); starts != stops {
			t.Fatalf("%s: %d successful Start vs %d Stop calls (unbalanced lifecycle)", label, starts, stops)
		}
		if n := e.listeners.Load(); n != 0 {
			t.Fatalf("%s: %d listeners leaked", label, n)
		}
		if checkDispatch {
			if n := e.lifecycleInDispatch.Load() + e.dispatchInLifecycle.Load(); n != 0 {
				t.Fatalf("%s: %d dispatch calls overlapped its Start/Stop", label, n)
			}
		}
	}
	// v1 is never pinned (it is always routable), so only its lifecycle is checked.
	checkBalanced("v1", v1, false)
	for i, e := range goods {
		checkBalanced(fmt.Sprintf("goods[%d]", i), e, true)
	}
	for i, e := range bads {
		label := fmt.Sprintf("bads[%d]", i)
		checkBalanced(label, e, true)
		if n := e.stopCalls.Load(); n != 0 {
			t.Fatalf("%s: never-started engine stopped %d times", label, n)
		}
	}
	// Coverage sanity: the race started v2 engines.
	var started int64
	for _, e := range goods {
		started += e.startOKs.Load()
	}
	if started == 0 {
		t.Fatal("stress never started a v2 engine")
	}
}
