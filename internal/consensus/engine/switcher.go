package engine

import (
	"context"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const (
	switcherEngineName     = "consensus-switcher"
	sporkInfoStoragePrefix = byte(0x01)
)

// SporkHeightChecker reports whether a spork is active and enforced at a
// specific momentum height. Implemented natively by *chain.SporkIndex.
type SporkHeightChecker interface {
	IsSporkActiveAt(height uint64, id types.Hash) bool
}

// v2State is the lifecycle state of one v2 registration (v2Slot). It is
// guarded by ConsensusSwitcher.mu.
type v2State uint8

const (
	// v2Idle: registered and not started by this switcher. Routable only while
	// the switcher is stopped (the stopped-registration exception: a v2
	// registered on a stopped switcher dispatches like the equally stopped v1).
	v2Idle v2State = iota
	// v2Starting: a Start owns the registration. It is draining dispatch calls
	// routed to the engine while the switcher was stopped, or running its
	// Start. Never routable.
	v2Starting
	// v2Started: the engine's Start succeeded during the current run. Routable
	// while the switcher is running.
	v2Started
	// v2Stopping: Stop (or a Start that a Stop overtook) is draining dispatch
	// calls and stopping the engine. Never routable.
	v2Stopping
	// v2StartFailed: the engine's Start failed inside switcher.Start. The
	// engine stays registered so the next Start retries it, but it is never
	// routable until a Start succeeds or a registration replaces it.
	v2StartFailed
)

// v2Slot is one registration of a v2 engine. calls counts the dispatch calls
// (VerifySeal, MaxReorgDepth, Version, GetPillarWeights, EpochStats,
// GetPillarDelegationsByEpoch) in flight on eng. A dispatch call is added only
// while the slot is routable (under ConsensusSwitcher.mu); the lifecycle owner
// makes the slot unroutable under mu and then waits on calls before it starts
// or stops eng, so a routed call never overlaps eng.Start or eng.Stop. A slot
// that has been unregistered is never routable again (re-registering the same
// engine creates a new slot).
type v2Slot struct {
	eng   ConsensusEngine
	state v2State        // guarded by ConsensusSwitcher.mu
	calls sync.WaitGroup // dispatch calls in flight on eng
}

// release ends a dispatch call pinned by acquireV2Locked. Safe on a nil slot
// (dispatch resolved to v1).
func (sl *v2Slot) release() {
	if sl != nil {
		sl.calls.Done()
	}
}

// ConsensusSwitcher mirrors p2p/switcher (spec/02 §5.3 Seam 1 & Seam 4):
// it runs LegacyDposV1 pre-cutover and dynamically dispatches by momentum height
// to an optional v2 ConsensusEngine once ConsensusV2Spork enforces.
//
// Historical replay across the cutover height H_cut routes heights < H_cut to
// v1 and heights >= H_cut to v2 cleanly. If ConsensusV2Spork activates without
// a routable v2 engine, ConsensusSwitcher fails closed with
// ErrConsensusV2NotConfigured and reports MaxReorgDepth == 0.
//
// v2 dispatch invariant (LUP-152): while the switcher is running, dispatch
// reaches v2 only after the switcher has completed that engine's Start, and
// never once its Stop has begun. A v2 engine is started before it becomes
// routable; an engine whose Start fails, or whose Start a concurrent Stop
// overtakes, never becomes routable on the running switcher. While the switcher
// is stopped, a registered v2 is routable exactly like the (equally stopped) v1
// anchor, unless switcher.Start failed to start it (v2StartFailed), in which
// case post-cutover dispatch fails closed until a Start succeeds or the engine
// is replaced. Every dispatch call that reaches v2 pins its registration
// (v2Slot.calls), and the engine is started or stopped only after those calls
// have drained, so an in-flight call never runs on a starting, stopping,
// stopped or failed engine.
//
// Lifecycle ownership: exactly one call owns each engine transition.
//   - lifeSem is a one-token semaphore serializing Start and
//     RegisterV2EngineErr. Start acquires it bounded by its ctx, so a queued
//     Start returns ctx.Err() instead of waiting out a slow registration or
//     teardown. The owner holds it across engine Start/Stop calls, so engines
//     must not call Start/RegisterV2Engine(Err)/Stop from their own Start, Stop
//     or dispatch methods.
//   - Stop never takes lifeSem, so shutdown is never blocked behind a slow
//     engine Start. runGen lets an in-flight Start or registration detect that
//     Stop ended its run; Stop never stops an engine whose Start is still in
//     flight (v1Starting, or a v2 that is starting or unpublished) and leaves
//     that engine's single Stop to the call that started it. Stop stops v1 only
//     if v1Started and v2 only if it was routable as started.
//   - Start and RegisterV2EngineErr wait for an in-flight Stop's teardown
//     (stopping) before acting, so no engine is restarted or re-registered
//     while it is still being stopped.
//
// Lock rank: L5 (consensusMu). lifeSem is acquired before mu. mu guards the
// fields below and slot state; it is never held while invoking engine methods
// or waiting on a slot's calls.
type ConsensusSwitcher struct {
	lifeSem  chan struct{} // 1-token lifecycle ownership; see lifecycleSem
	lifeOnce sync.Once
	mu       sync.RWMutex
	v1       ConsensusEngine
	v2       *v2Slot // current registration (nil if none); see v2State
	sporkID  types.Hash
	sporks   SporkHeightChecker
	pool     *chain.MomentumPool
	running  bool
	runCtx   context.Context
	runGen   uint64        // bumped whenever running is set or cleared
	stopping chan struct{} // non-nil while Stop is stopping engines; closed when done

	// v1 teardown ownership: each successful v1.Start is matched by exactly
	// one v1.Stop, never concurrent with that Start.
	v1Starting bool // Start is running v1.Start; it owns v1's teardown if a Stop overtakes it
	v1Started  bool // v1 is started for the current run; Stop owns its teardown

	// onLifeContended, when non-nil, is called after a Start or
	// RegisterV2EngineErr finds lifecycle ownership held by another call and
	// before it waits for it. Test hook only; set before the switcher is used.
	onLifeContended func()
}

// Compile-time interface checks.
var (
	_ ConsensusEngine    = (*ConsensusSwitcher)(nil)
	_ FinalityCalculator = (*ConsensusSwitcher)(nil)
)

// NewConsensusSwitcher constructs a ConsensusSwitcher anchored on v1 (typically
// *LegacyDposV1). consensusV2Spork may be ZeroHash if no v2 cutover spork is
// configured; sporks may be nil (falling back to reading SporkContract directly
// from the MomentumStore snapshot, failing closed at height > 1 when neither
// sporks nor MomentumStore is supplied).
func NewConsensusSwitcher(
	v1 ConsensusEngine,
	consensusV2Spork types.Hash,
	sporks SporkHeightChecker,
) (*ConsensusSwitcher, error) {
	if v1 == nil {
		return nil, ErrConsensusEngineUnavailable
	}
	var pool *chain.MomentumPool
	if lv1, ok := v1.(*LegacyDposV1); ok {
		pool = lv1.MomentumPool()
	}
	return &ConsensusSwitcher{
		lifeSem: make(chan struct{}, 1),
		v1:      v1,
		sporkID: consensusV2Spork,
		sporks:  sporks,
		pool:    pool,
	}, nil
}

// lifecycleSem returns the lifecycle ownership semaphore, creating it on first
// use for a switcher not built by NewConsensusSwitcher.
func (s *ConsensusSwitcher) lifecycleSem() chan struct{} {
	s.lifeOnce.Do(func() {
		if s.lifeSem == nil {
			s.lifeSem = make(chan struct{}, 1)
		}
	})
	return s.lifeSem
}

// acquireLifecycle takes lifecycle ownership, waiting until it is free or done
// fires (a nil done waits indefinitely). It reports whether ownership was
// taken; the caller must then call releaseLifecycle.
func (s *ConsensusSwitcher) acquireLifecycle(done <-chan struct{}) bool {
	sem := s.lifecycleSem()
	select {
	case sem <- struct{}{}:
		return true
	default:
	}
	if hook := s.onLifeContended; hook != nil {
		hook()
	}
	select {
	case sem <- struct{}{}:
		return true
	case <-done:
		return false
	}
}

func (s *ConsensusSwitcher) releaseLifecycle() { <-s.lifecycleSem() }

// awaitStopLocked waits until no Stop is stopping engines. s.mu is held on
// entry and on return (it is released while waiting). It returns false if done
// fires first (a nil done waits indefinitely).
func (s *ConsensusSwitcher) awaitStopLocked(done <-chan struct{}) bool {
	for s.stopping != nil {
		stopping := s.stopping
		s.mu.Unlock()
		select {
		case <-stopping:
		case <-done:
			s.mu.Lock()
			return false
		}
		s.mu.Lock()
	}
	return true
}

// AttachMomentumPool wires mp to the switcher (and v1 if *LegacyDposV1) for
// monotonic spork-aware FinalityWatermark advancement (P3-04).
func (s *ConsensusSwitcher) AttachMomentumPool(mp *chain.MomentumPool) {
	s.mu.Lock()
	s.pool = mp
	v1 := s.v1
	running := s.running
	s.mu.Unlock()

	if lv1, ok := v1.(*LegacyDposV1); ok {
		lv1.AttachMomentumPool(mp)
	}
	if running && mp != nil {
		mp.SetFinalityHook(s.FinalizedHeightFor)
	}
}

// FinalizedHeightFor returns frontierHeight (instant BFT finality) once
// ConsensusV2Spork is enforced at frontierHeight, otherwise delegates to v1's
// FinalityCalculator (LegacyFinalizedHeight with rollback window 360) (P3-04).
func (s *ConsensusSwitcher) FinalizedHeightFor(frontierHeight uint64) uint64 {
	if frontierHeight == 0 {
		return 0
	}
	s.mu.RLock()
	v1 := s.v1
	s.mu.RUnlock()

	if s.sporkID != types.ZeroHash && frontierHeight > 1 && s.sporks != nil &&
		s.sporks.IsSporkActiveAt(frontierHeight, s.sporkID) {
		return frontierHeight
	}
	if fc, ok := v1.(FinalityCalculator); ok {
		return fc.FinalizedHeightFor(frontierHeight)
	}
	return LegacyFinalizedHeight(frontierHeight, DefaultFinalityRollbackWindow)
}

// RegisterV2Engine installs or replaces the post-ConsensusV2Spork engine
// (e.g., a future Narwhal & Tusk DAG-BFT engine). If the switcher is already
// started, stops any previously started v2 engine and starts the new v2 engine
// cleanly (P3-08). Passing nil clears v2 so post-cutover operations fail closed.
// Lifecycle errors are discarded; use RegisterV2EngineErr to observe them.
func (s *ConsensusSwitcher) RegisterV2Engine(v2 ConsensusEngine) {
	_ = s.RegisterV2EngineErr(v2)
}

// RegisterV2EngineErr installs or replaces the post-ConsensusV2Spork engine and
// returns any lifecycle error from starting a late-registered v2 engine while
// the switcher is already running (P3-08).
//
// The previous registration (if any) is unregistered first, and dispatch calls
// still in flight on it are drained; if it was started, it is then stopped.
// That engine is unregistered whether or not its Stop succeeds, and an error
// from its Stop is discarded: the result reports only whether v2 was
// installed. Engines that must surface teardown failures report them
// themselves.
//
// On a stopped switcher, v2 is registered immediately (routable like the
// stopped v1; nil clears it) and started by the next Start. On a running
// switcher, v2 is started and becomes routable only once its Start has
// succeeded (LUP-152); until then post-cutover dispatch fails closed with
// ErrConsensusV2NotConfigured. If v2.Start fails, the error is returned and no
// v2 remains registered. If the switcher is stopped while v2.Start is in
// flight, v2 is stopped, left unregistered, and ErrConsensusV2StartAborted is
// returned.
//
// Re-registering the engine that is already registered is a no-op, including
// one whose Start failed inside switcher.Start (the next Start retries it).
// Registrations are serialized with each other and with Start, and wait for an
// in-flight Stop to finish stopping the engines.
func (s *ConsensusSwitcher) RegisterV2EngineErr(v2 ConsensusEngine) error {
	s.acquireLifecycle(nil)
	defer s.releaseLifecycle()

	s.mu.Lock()
	s.awaitStopLocked(nil)
	old := s.v2
	if (old == nil && v2 == nil) || (old != nil && old.eng == v2) {
		// lifeSem excludes Start and no Stop is tearing down: s.v2 is an engine
		// registered on a stopped switcher or a started engine on a running one.
		s.mu.Unlock()
		return nil
	}
	wasRunning := s.running
	runCtx, gen := s.runCtx, s.runGen
	stopOld := old != nil && old.state == v2Started
	if stopOld {
		old.state = v2Stopping
	}
	var nu *v2Slot
	if v2 != nil {
		nu = &v2Slot{eng: v2, state: v2Idle}
	}
	// Unregister the old engine before draining and stopping it. The new
	// engine is registered at once only on a stopped switcher; on a running
	// one it is published only after its Start succeeds.
	if wasRunning {
		s.v2 = nil
	} else {
		s.v2 = nu
	}
	s.mu.Unlock()

	if old != nil {
		// No dispatch can reach old any more; let the calls already on it
		// finish before it is stopped (or before the same engine can be
		// started again through a later registration).
		old.calls.Wait()
		if stopOld {
			_ = old.eng.Stop() // discarded: see the doc comment
		}
	}
	if !wasRunning || v2 == nil {
		return nil
	}

	// Do not start v2 at all if Stop already ran while old was stopping.
	if !s.isCurrentRun(gen) {
		return ErrConsensusV2StartAborted
	}
	if runCtx == nil {
		runCtx = context.Background()
	}
	if err := v2.Start(runCtx); err != nil {
		// v2 was never registered: post-cutover dispatch keeps failing closed.
		return err
	}
	if !s.publishStartedV2(gen, nu) {
		// Stop ran while v2.Start was in flight and could not see v2: this call
		// is its single teardown owner. v2 was never routable, so no dispatch
		// call can be in flight on it.
		_ = v2.Stop()
		return ErrConsensusV2StartAborted
	}
	return nil
}

// isCurrentRun reports whether the run identified by gen is still active, i.e.
// no Stop (or failed Start) has ended it.
func (s *ConsensusSwitcher) isCurrentRun(gen uint64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.isCurrentRunLocked(gen)
}

func (s *ConsensusSwitcher) isCurrentRunLocked(gen uint64) bool {
	return s.running && s.runGen == gen
}

// publishStartedV2 registers sl, whose engine's Start has just succeeded, as
// the started (routable) v2 if the run identified by gen is still active. It
// returns false (registering nothing) if a concurrent Stop ended that run.
func (s *ConsensusSwitcher) publishStartedV2(gen uint64, sl *v2Slot) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.isCurrentRunLocked(gen) {
		return false
	}
	sl.state = v2Started
	s.v2 = sl
	return true
}

// endRunLocked marks the run identified by gen stopped and reports whether it
// did so; false means a concurrent Stop already ended that run. Callers hold
// s.mu.
func (s *ConsensusSwitcher) endRunLocked(gen uint64) bool {
	if s.runGen != gen {
		return false
	}
	s.running = false
	s.runCtx = nil
	s.runGen++
	return true
}

// acquireV2Locked returns the current v2 registration if dispatch may invoke
// it, pinning it against teardown until the caller calls release; otherwise
// nil. Callers hold s.mu (read or write).
func (s *ConsensusSwitcher) acquireV2Locked() *v2Slot {
	sl := s.v2
	if sl == nil {
		return nil
	}
	routable := v2Idle // stopped switcher: registered, never-failed engine
	if s.running {
		routable = v2Started
	}
	if sl.state != routable {
		return nil
	}
	sl.calls.Add(1)
	return sl
}

func (s *ConsensusSwitcher) acquireV2() *v2Slot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.acquireV2Locked()
}

// Name returns "consensus-switcher".
func (s *ConsensusSwitcher) Name() string { return switcherEngineName }

func (s *ConsensusSwitcher) currentHeight() uint64 {
	s.mu.RLock()
	mp := s.pool
	v1 := s.v1
	s.mu.RUnlock()

	if mp != nil {
		if h := mp.Height(); h > 0 {
			return h
		}
	}
	if hc, ok := s.sporks.(interface{ Height() uint64 }); ok && hc != nil {
		if h := hc.Height(); h > 0 {
			return h
		}
	}
	if lv1, ok := v1.(*LegacyDposV1); ok {
		if lmp := lv1.MomentumPool(); lmp != nil {
			return lmp.Height()
		}
	}
	return 0
}

// Version returns the currently active engine's version (v2.Version() when
// ConsensusV2Spork is active at the current frontier height and v2 is
// routable, otherwise v1.Version()) (P3-08). The v2 call is pinned against a
// concurrent replacement or Stop.
func (s *ConsensusSwitcher) Version() uint64 {
	s.mu.RLock()
	v1, hasV2 := s.v1, s.v2 != nil
	s.mu.RUnlock()

	if hasV2 && s.sporkID != types.ZeroHash && s.sporks != nil {
		if h := s.currentHeight(); h > 1 && s.sporks.IsSporkActiveAt(h, s.sporkID) {
			if sl := s.acquireV2(); sl != nil {
				defer sl.release()
				return sl.eng.Version()
			}
		}
	}
	return v1.Version()
}

// Start starts v1 (and v2 if registered) and installs the switcher's
// spork-aware FinalityWatermark hook on any attached MomentumPool.
//
// A registered v2 is withheld from dispatch until its Start succeeds, so
// post-cutover dispatch fails closed while v2 is starting (LUP-152); dispatch
// calls that reached it while the switcher was stopped finish before v2.Start
// is called. If v2.Start fails, v1 is stopped, the error is returned, and v2
// stays registered but marked failed: post-cutover dispatch fails closed with
// ErrConsensusV2NotConfigured until a later Start starts it successfully (a
// retry with a fresh ctx retries v2) or a registration replaces it.
//
// If a concurrent Stop overtakes Start, every engine started here is stopped
// by this call exactly once (Stop leaves engines whose Start is in flight to
// it), Start returns nil, and v2 stays registered, as after Start then Stop.
//
// Start is serialized with RegisterV2EngineErr and other Starts; while waiting
// for one of them, or for an in-flight Stop to finish stopping the engines,
// it returns ctx.Err() once ctx is done.
func (s *ConsensusSwitcher) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !s.acquireLifecycle(ctx.Done()) {
		return ctx.Err()
	}
	defer s.releaseLifecycle()

	s.mu.Lock()
	if !s.awaitStopLocked(ctx.Done()) {
		s.mu.Unlock()
		return ctx.Err()
	}
	if s.running {
		s.mu.Unlock()
		return nil
	}
	v1, mp, sl := s.v1, s.pool, s.v2
	s.running = true // sl (idle or failed) is unroutable on a running switcher
	s.runCtx = ctx
	s.runGen++
	gen := s.runGen
	s.v1Starting = true
	s.mu.Unlock()

	err := v1.Start(ctx)
	s.mu.Lock()
	s.v1Starting = false
	if err != nil {
		s.endRunLocked(gen)
		s.mu.Unlock()
		return err
	}
	if !s.isCurrentRunLocked(gen) {
		s.mu.Unlock()
		// A concurrent Stop overtook v1.Start. Stop never stops v1 while its
		// Start is in flight, so this call is v1's single teardown owner.
		_ = v1.Stop()
		return nil
	}
	s.v1Started = true
	var prev v2State
	if sl != nil {
		prev = sl.state
		sl.state = v2Starting
	}
	s.mu.Unlock()

	if sl != nil {
		// Let dispatch calls that reached v2 while the switcher was stopped
		// finish before starting it.
		sl.calls.Wait()
		if !s.isCurrentRun(gen) {
			// Overtaken by Stop (which stopped v1) before v2.Start: leave v2
			// registered as it was.
			s.mu.Lock()
			sl.state = prev
			s.mu.Unlock()
			return nil
		}
		if err := sl.eng.Start(ctx); err != nil {
			s.mu.Lock()
			sl.state = v2StartFailed // kept for a retry, never routable
			s.endRunLocked(gen)
			stopV1 := s.v1Started // false if a concurrent Stop already stopped v1
			s.v1Started = false
			s.mu.Unlock()
			if stopV1 {
				_ = v1.Stop()
			}
			return err
		}
		s.mu.Lock()
		if !s.isCurrentRunLocked(gen) {
			// A concurrent Stop ran while v2.Start was in flight and left v2 to
			// this call. v2 was never routable, so no dispatch is in flight on it.
			sl.state = v2Stopping
			s.mu.Unlock()
			_ = sl.eng.Stop()
			s.mu.Lock()
			sl.state = v2Idle // registered and stopped, as after Start then Stop
			s.mu.Unlock()
			return nil
		}
		sl.state = v2Started
		s.mu.Unlock()
	}

	if mp == nil {
		if lv1, ok := v1.(*LegacyDposV1); ok {
			mp = lv1.MomentumPool()
		}
	}
	if mp != nil {
		mp.SetFinalityHook(s.FinalizedHeightFor)
	}
	return nil
}

// Stop stops v2 (if started) and v1. Idempotent. Stop never waits for an
// in-flight Start or RegisterV2EngineErr and never stops an engine whose Start
// is still in flight: that call stops the engine itself once its Start returns
// (LUP-152), before releasing lifecycle ownership. A started v2 is first made
// unroutable and its in-flight dispatch calls are drained, so no call routed
// to it overlaps its Stop.
func (s *ConsensusSwitcher) Stop() error {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return nil
	}
	v1 := s.v1
	stopV1 := s.v1Started // false while v1.Start is in flight (v1Starting)
	s.v1Started = false
	var sl *v2Slot
	if s.v2 != nil && s.v2.state == v2Started {
		sl = s.v2
		sl.state = v2Stopping
	}
	s.running = false
	s.runCtx = nil
	s.runGen++
	stopping := make(chan struct{})
	s.stopping = stopping
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		if sl != nil && sl.state == v2Stopping {
			sl.state = v2Idle // registered and stopped
		}
		if s.stopping == stopping {
			s.stopping = nil
		}
		s.mu.Unlock()
		close(stopping)
	}()

	var firstErr error
	if sl != nil {
		sl.calls.Wait()
		if err := sl.eng.Stop(); err != nil {
			firstErr = err
		}
	}
	if stopV1 {
		if err := v1.Stop(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// IsV2ActiveAt reports whether ConsensusV2Spork is active and enforced at height.
// Per spec/05 §1.2, sporks are never active at height <= 1.
func (s *ConsensusSwitcher) IsV2ActiveAt(ms *chain.MomentumStore, height uint64) bool {
	if s.sporkID == types.ZeroHash || height <= 1 {
		return false
	}
	if s.sporks != nil {
		return s.sporks.IsSporkActiveAt(height, s.sporkID)
	}
	if ms == nil {
		return false
	}
	return isSporkActiveAtStore(ms, height, s.sporkID)
}

func isSporkActiveAtStore(ms *chain.MomentumStore, height uint64, id types.Hash) bool {
	if ms == nil || height <= 1 {
		return false
	}
	var key [1 + types.HashSize]byte
	key[0] = sporkInfoStoragePrefix
	copy(key[1:], id[:])
	raw, ok, err := ms.GetAccountStore(types.SporkContract).GetStorage(key[:])
	if err != nil || !ok {
		return false
	}
	rec, err := chain.DecodeSporkRecord(raw)
	if err != nil {
		return false
	}
	// P2-02: canonical spork predicate at height > 1 omits EnforcementHeight > 0.
	return rec.Activated && rec.EnforcementHeight <= height
}

// engineAt resolves the engine governing height like EngineAt. When it
// resolves to v2, the returned slot pins that engine against a concurrent
// replacement or Stop and must be released once the engine call returns; for
// v1 (or on error) the slot is nil.
func (s *ConsensusSwitcher) engineAt(ms *chain.MomentumStore, height uint64) (ConsensusEngine, *v2Slot, error) {
	s.mu.RLock()
	v1 := s.v1
	s.mu.RUnlock()

	if s.sporkID == types.ZeroHash || height <= 1 {
		return v1, nil, nil
	}
	if s.sporks == nil && ms == nil {
		return nil, nil, ErrConsensusV2NotConfigured
	}
	if !s.IsV2ActiveAt(ms, height) {
		return v1, nil, nil
	}
	sl := s.acquireV2()
	if sl == nil {
		return nil, nil, ErrConsensusV2NotConfigured
	}
	return sl.eng, sl, nil
}

// EngineAt resolves the ConsensusEngine governing momentum height against ms.
// Returns ErrConsensusV2NotConfigured (fail-closed) if ConsensusV2Spork is
// active at height without a routable v2 engine (none registered, still
// starting, stopping, or failed to start), or if height > 1 with a configured
// ConsensusV2Spork and neither sporks nor ms is available (P3-08).
//
// The returned engine is not pinned: a concurrent RegisterV2EngineErr or Stop
// may stop it while the caller still uses it. Callers needing call-lifetime
// safety across concurrent replacement or shutdown should call the switcher's
// own dispatch methods (VerifySeal, MaxReorgDepth, Version, GetPillarWeights,
// EpochStats, GetPillarDelegationsByEpoch), which pin v2 for the duration of
// the call, or synchronize externally with RegisterV2EngineErr and Stop.
func (s *ConsensusSwitcher) EngineAt(ms *chain.MomentumStore, height uint64) (ConsensusEngine, error) {
	eng, sl, err := s.engineAt(ms, height)
	sl.release()
	return eng, err
}

// VerifySeal dispatches seal validation by m.Height:
//   - m.Height < H_cutover  -> v1.VerifySeal (LegacyDposV1)
//   - m.Height >= H_cutover -> v2.VerifySeal (or ErrConsensusV2NotConfigured if
//     no v2 is routable)
//
// A v2 call is pinned: the engine is not stopped until it returns.
func (s *ConsensusSwitcher) VerifySeal(parent *chain.MomentumStore, m *nom.Momentum) error {
	if m == nil {
		return ErrInvalidMomentum
	}
	eng, sl, err := s.engineAt(parent, m.Height)
	if err != nil {
		return err
	}
	defer sl.release()
	return eng.VerifySeal(parent, m)
}

// MaxReorgDepth returns v1's FinalityWatermark-clamped depth before ConsensusV2Spork
// activates (including at height <= 1 where sporks are never active) and 0 once
// ConsensusV2Spork is active (delegating to v2 when routable, or returning 0
// fail-closed at height > 1 if v2 or SporkHeightChecker is unconfigured) (P3-08).
// A v2 call is pinned: the engine is not stopped until it returns.
func (s *ConsensusSwitcher) MaxReorgDepth(frontierHeight, finalizedHeight uint64) uint64 {
	s.mu.RLock()
	v1 := s.v1
	s.mu.RUnlock()

	if s.sporkID == types.ZeroHash || frontierHeight <= 1 {
		return v1.MaxReorgDepth(frontierHeight, finalizedHeight)
	}
	if s.sporks == nil {
		return 0
	}
	if s.sporks.IsSporkActiveAt(frontierHeight, s.sporkID) {
		sl := s.acquireV2()
		if sl == nil {
			return 0
		}
		defer sl.release()
		return sl.eng.MaxReorgDepth(frontierHeight, finalizedHeight)
	}
	return v1.MaxReorgDepth(frontierHeight, finalizedHeight)
}

// EpochTicker returns the canonical epoch schedule ticker.
func (s *ConsensusSwitcher) EpochTicker() election.Ticker {
	s.mu.RLock()
	v1 := s.v1
	s.mu.RUnlock()
	return v1.EpochTicker()
}

// GetPillarWeights dispatches to the engine active at ms's frontier height.
func (s *ConsensusSwitcher) GetPillarWeights(ms *chain.MomentumStore) (map[string]common.Uint256, error) {
	if ms == nil {
		return nil, ErrNilMomentumStore
	}
	hh, err := ms.Identifier()
	if err != nil {
		return nil, err
	}
	eng, sl, err := s.engineAt(ms, hh.Height)
	if err != nil {
		return nil, err
	}
	defer sl.release()
	return eng.GetPillarWeights(ms)
}

// engineForEpoch resolves the ConsensusEngine governing epoch by inspecting the
// epoch's canonical endBlock height (GetMomentumBeforeTime(TickStart(endTick)))
// rather than ms's current frontier height, so post-cutover queries for
// historical pre-cutover epochs route cleanly to v1 (spec/02 §5.3). A non-nil
// slot pins a v2 engine and must be released after the engine call.
func (s *ConsensusSwitcher) engineForEpoch(ms *chain.MomentumStore, epoch uint64) (ConsensusEngine, *v2Slot, bool, error) {
	if ms == nil {
		return nil, nil, false, ErrNilMomentumStore
	}
	tk := s.EpochTicker()
	startTick, endTick := tk.EpochToTicks(epoch)
	if endTick <= startTick {
		return nil, nil, false, nil
	}
	frontier, err := ms.Frontier()
	if err != nil || frontier == nil {
		return nil, nil, false, err
	}
	if frontier.TimestampUnix < tk.TickStart(startTick) {
		return nil, nil, false, nil
	}
	epochEndTs := tk.TickStart(endTick)
	endBlock, err := ms.GetMomentumBeforeTime(epochEndTs)
	if err != nil || endBlock == nil {
		return nil, nil, false, err
	}
	eng, sl, err := s.engineAt(ms, endBlock.Height)
	if err != nil {
		return nil, nil, false, err
	}
	return eng, sl, true, nil
}

// EpochStats dispatches to the engine active at epoch's canonical endBlock height.
// Returns (nil, nil) if epoch has not started or has no momentum before epoch end.
func (s *ConsensusSwitcher) EpochStats(ms *chain.MomentumStore, epoch uint64) (*EpochStats, error) {
	eng, sl, ok, err := s.engineForEpoch(ms, epoch)
	if err != nil || !ok {
		return nil, err
	}
	defer sl.release()
	return eng.EpochStats(ms, epoch)
}

// GetPillarDelegationsByEpoch dispatches to the engine active at epoch's canonical
// endBlock height. Returns (nil, nil) if epoch has not started or has no momentum
// before epoch end.
func (s *ConsensusSwitcher) GetPillarDelegationsByEpoch(
	ms *chain.MomentumStore,
	epoch uint64,
) (map[string]*PillarDelegationDetail, error) {
	eng, sl, ok, err := s.engineForEpoch(ms, epoch)
	if err != nil || !ok {
		return nil, err
	}
	defer sl.release()
	return eng.GetPillarDelegationsByEpoch(ms, epoch)
}
