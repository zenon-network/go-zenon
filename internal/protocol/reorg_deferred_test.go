package protocol_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
)

// LUP-193 (#56): ReorgManager must honour the EmbeddedReceiveCache deferred
// cooldown for EVERY candidate of a batch, not only batch[0].

// sealCallCounter is a permissive SealVerifier that records how many times each
// momentum hash reaches VerifySeal. MomentumVM.ApplyMomentum calls VerifySeal
// after executing a momentum, so a zero count proves the momentum was never
// (re-)executed; side-chain cryptographic pre-validation also seals sideHead,
// so a zero sideHead count proves that pre-validation never ran either.
type sealCallCounter struct {
	mu     sync.Mutex
	calls  map[types.Hash]int
	onSeal func(m *nom.Momentum) // optional, runs outside mu after counting
}

func newSealCallCounter() *sealCallCounter {
	return &sealCallCounter{calls: make(map[types.Hash]int)}
}

func (s *sealCallCounter) VerifySeal(_ *chain.MomentumStore, m *nom.Momentum) error {
	if m == nil {
		return nil
	}
	s.mu.Lock()
	s.calls[m.Hash]++
	hook := s.onSeal
	s.mu.Unlock()
	if hook != nil {
		hook(m)
	}
	return nil
}

func (s *sealCallCounter) setOnSeal(fn func(m *nom.Momentum)) {
	s.mu.Lock()
	s.onSeal = fn
	s.mu.Unlock()
}

func (*sealCallCounter) MaxReorgDepth(frontier, finalized uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontier, finalized)
}

func (s *sealCallCounter) count(h types.Hash) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[h]
}

type deferredImportMode int

const (
	modeDirect      deferredImportMode = iota // no Pipeline: importContiguousLocked
	modePipeline                              // Pipeline, ApplyBatch runs Stage-2 internally
	modePreverified                           // Pipeline, Downloader-style ApplyBatchPreverified
)

func (m deferredImportMode) String() string {
	switch m {
	case modeDirect:
		return "direct"
	case modePipeline:
		return "pipeline"
	default:
		return "preverified"
	}
}

type deferredHarness struct {
	env      *protoTestEnv
	rm       *protocol.ReorgManager
	pipe     *pipeline.Pipeline
	seal     *sealCallCounter
	listener *reorgLockProbeListener
	mode     deferredImportMode

	commitMu  sync.Mutex
	committed []uint64 // pipeline OnMomentumCommitted heights (pipeline modes only)
}

func newDeferredHarness(t *testing.T, mode deferredImportMode, funded ...pKey) *deferredHarness {
	t.Helper()
	env := newProtoTestEnv(t, funded)
	h := &deferredHarness{
		env:      env,
		seal:     newSealCallCounter(),
		listener: &reorgLockProbeListener{mp: env.mp},
		mode:     mode,
	}
	env.mp.RegisterListener(h.listener)
	if mode != modeDirect {
		pipe, err := pipeline.New(pipeline.Config{
			MomentumPool: env.mp,
			NomStore:     env.nomStore,
			HotCache:     env.hotCache,
			MomentumVM:   env.mvm,
			SealVerifier: h.seal,
			Params:       env.params,
			Clock:        env.clock,
			MaxBatchSize: 2, // multi-chunk execution for the longer batches below
			OnMomentumCommitted: func(m *nom.Momentum) {
				h.commitMu.Lock()
				h.committed = append(h.committed, m.Height)
				h.commitMu.Unlock()
			},
		})
		if err != nil {
			env.close()
			t.Fatalf("pipeline.New: %v", err)
		}
		h.pipe = pipe
	}
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		AccountPool:  env.ap,
		MomentumVM:   env.mvm,
		SealVerifier: h.seal,
		Pipeline:     h.pipe,
		Params:       env.params,
		Clock:        env.clock,
	})
	if err != nil {
		env.close()
		t.Fatalf("NewReorgManager: %v", err)
	}
	h.rm = rm
	return h
}

func (h *deferredHarness) close() { h.env.close() }

func (h *deferredHarness) apply(t *testing.T, peer uint64, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
	t.Helper()
	return h.applyErr(peer, batch)
}

// applyErr is apply without *testing.T, safe to call from helper goroutines.
func (h *deferredHarness) applyErr(peer uint64, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
	if h.mode != modePreverified {
		return h.rm.ApplyBatch(context.Background(), makeNodeID(peer), batch)
	}
	// Downloader shape: Stage-2 runs over the WHOLE delivered chunk before
	// ReorgManager sees it, so the cooled-down candidate is pre-verified too.
	pre, err := h.pipe.Preverify(context.Background(), batch)
	if err != nil {
		return protocol.ReorgOutcome{}, fmt.Errorf("Preverify: %w", err)
	}
	return h.rm.ApplyBatchPreverified(context.Background(), makeNodeID(peer), pre)
}

func (h *deferredHarness) committedHeights() []uint64 {
	h.commitMu.Lock()
	defer h.commitMu.Unlock()
	return append([]uint64(nil), h.committed...)
}

// pauseFirstImportBeforeL1 makes the NEXT ApplyBatch call block immediately
// before L1 AcquireInsert(), i.e. after its pre-L1 cooldown scan and Stage-2/3
// work. reached is closed once it blocks; resume releases it (idempotent).
// Later calls pass straight through.
func (h *deferredHarness) pauseFirstImportBeforeL1() (reached <-chan struct{}, resume func()) {
	reachedCh := make(chan struct{})
	resumeCh := make(chan struct{})
	var first atomic.Bool
	h.rm.SetTestHookBeforeInsertLock(func() {
		if first.CompareAndSwap(false, true) {
			close(reachedCh)
			<-resumeCh
		}
	})
	var once sync.Once
	return reachedCh, func() { once.Do(func() { close(resumeCh) }) }
}

type applyResult struct {
	outcome protocol.ReorgOutcome
	err     error
}

func (h *deferredHarness) applyAsync(peer uint64, batch []*nom.DetailedMomentum) <-chan applyResult {
	ch := make(chan applyResult, 1)
	go func() {
		outcome, err := h.applyErr(peer, batch)
		ch <- applyResult{outcome: outcome, err: err}
	}()
	return ch
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitApply(t *testing.T, ch <-chan applyResult) applyResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for ApplyBatch")
		return applyResult{}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func (h *deferredHarness) requireSealCounts(t *testing.T, batch []*nom.DetailedMomentum, want func(i int) int) {
	t.Helper()
	for i, dm := range batch {
		if got, w := h.seal.count(dm.Momentum.Hash), want(i); got != w {
			t.Fatalf("batch[%d] (h=%d) VerifySeal/execution count = %d, want %d", i, dm.Momentum.Height, got, w)
		}
	}
}

func (h *deferredHarness) requireNoPenalty(t *testing.T, peer uint64, cooled types.Hash) {
	t.Helper()
	if h.rm.Quarantine().IsQuarantined(makeNodeID(peer)) || h.rm.Rejected().Contains(cooled) {
		t.Fatalf("deferral must neither quarantine the peer nor blacklist the hash")
	}
}

func (h *deferredHarness) resetListener() {
	h.listener.mu.Lock()
	h.listener.inserted = nil
	h.listener.deleted = nil
	h.listener.mu.Unlock()
}

func (h *deferredHarness) listenerEvents() (ins, del []uint64) {
	h.listener.mu.Lock()
	defer h.listener.mu.Unlock()
	return append([]uint64(nil), h.listener.inserted...), append([]uint64(nil), h.listener.deleted...)
}

// nomMutationProbe pins the nom VersionedStore commit epoch. Every Add, PopTo
// and coalesced BatchCommitter commit advances it, so an unchanged epoch proves
// ApplyBatch performed zero rollback, zero import and zero restore.
func nomMutationProbe(t *testing.T, store *storage.VersionedStore) (unchanged func() bool, release func()) {
	t.Helper()
	view := store.AcquireView()
	if view == nil {
		t.Fatalf("AcquireView returned nil")
	}
	if !store.HotEpochValid(view) {
		view.Release()
		t.Fatalf("nom store epoch probe not coherent before ApplyBatch")
	}
	return func() bool { return store.HotEpochValid(view) }, view.Release
}

func requireDeferred(t *testing.T, err error, wantHash types.Hash, wantRetry time.Duration) {
	t.Helper()
	var de *protocol.ImportDeferredError
	if !errors.As(err, &de) {
		t.Fatalf("expected *ImportDeferredError, got %v", err)
	}
	if de.MomentumHash != wantHash {
		t.Fatalf("ImportDeferredError.MomentumHash = %s, want %s", de.MomentumHash, wantHash)
	}
	if de.RetryAfter != wantRetry {
		t.Fatalf("ImportDeferredError.RetryAfter = %s, want %s (cooldown must not be refreshed)", de.RetryAfter, wantRetry)
	}
	if _, ok := protocol.IsSideChainRejected(err); ok {
		t.Fatalf("deferral must not be reported as *SideChainRejected: %v", err)
	}
}

func detailedOf(moms ...*nom.Momentum) []*nom.DetailedMomentum {
	out := make([]*nom.DetailedMomentum, len(moms))
	for i, m := range moms {
		out[i] = &nom.DetailedMomentum{Momentum: m.Copy()}
	}
	return out
}

func allModes() []deferredImportMode {
	return []deferredImportMode{modeDirect, modePipeline, modePreverified}
}

// (b) + (c) Fast path: a cooled-down candidate at index k > 0 of a direct
// frontier extension commits batch[:k], returns *ImportDeferredError for
// batch[k] without executing it, and the remainder imports after expiry.
func TestReorgDeferredCooldownFastPathCommitsPrefixThenDefers(t *testing.T) {
	const (
		baseHeight = 4
		extLen     = 5
		cooledIdx  = 2
	)
	for _, mode := range allModes() {
		t.Run(mode.String(), func(t *testing.T) {
			h := newDeferredHarness(t, mode)
			defer h.close()
			env := h.env
			for i := 1; i < baseHeight; i++ {
				env.appendEmptyMomentum(t, 10)
			}
			frontier, err := env.mp.Frontier()
			if err != nil || frontier.Height != baseHeight {
				t.Fatalf("frontier = %v (err %v), want height %d", frontier, err, baseHeight)
			}
			ext := buildForkChain(t, env.producer, env.params.ChainIdentifier(), frontier, extLen, 10)
			cooled := ext[cooledIdx].Momentum.Hash
			peer := uint64(5601)

			h.rm.EmbeddedReceiveCache().MarkDeferred(cooled, errors.New("far embedded receive"))
			env.clock.Advance(10 * time.Second)
			h.resetListener()

			outcome, err := h.apply(t, peer, ext)
			requireDeferred(t, err, cooled, 20*time.Second)

			// Valid prefix ext[:cooledIdx] committed; nothing at or after cooledIdx.
			wantHeight := uint64(baseHeight + cooledIdx)
			wantHash := ext[cooledIdx-1].Momentum.Hash
			if outcome.Imported != cooledIdx || outcome.Reorged || outcome.NewHeight != wantHeight || outcome.NewHash != wantHash {
				t.Fatalf("outcome = %+v, want Imported=%d NewHeight=%d NewHash=%s", outcome, cooledIdx, wantHeight, wantHash)
			}
			if env.mp.Height() != wantHeight || env.mp.Hash() != wantHash {
				t.Fatalf("frontier = (%d,%s), want (%d,%s)", env.mp.Height(), env.mp.Hash(), wantHeight, wantHash)
			}
			for i, dm := range ext {
				want := 0
				if i < cooledIdx {
					want = 1
				}
				if got := h.seal.count(dm.Momentum.Hash); got != want {
					t.Fatalf("ext[%d] executed %d times, want %d (cooled-down candidate must not run)", i, got, want)
				}
			}
			ins, del := h.listenerEvents()
			if len(del) != 0 || len(ins) != cooledIdx || ins[0] != baseHeight+1 || ins[cooledIdx-1] != wantHeight {
				t.Fatalf("listener ins=%v del=%v, want prefix inserts %d..%d fired after L1", ins, del, baseHeight+1, wantHeight)
			}
			if h.rm.Quarantine().IsQuarantined(makeNodeID(peer)) || h.rm.Rejected().Contains(cooled) {
				t.Fatalf("deferral must neither quarantine the peer nor blacklist the hash")
			}
			if inCD, rem := h.rm.EmbeddedReceiveCache().InCooldown(cooled); !inCD || rem != 20*time.Second {
				t.Fatalf("cooldown = (%v, %s), want untouched (true, 20s)", inCD, rem)
			}

			// Redelivery of the remainder inside the cooldown: deferred at index 0,
			// zero store mutation.
			unchanged, release := nomMutationProbe(t, env.nomStore)
			outcome, err = h.apply(t, peer, ext[cooledIdx:])
			requireDeferred(t, err, cooled, 20*time.Second)
			if outcome.Imported != 0 || !unchanged() || env.mp.Height() != wantHeight {
				release()
				t.Fatalf("index-0 deferral mutated state: outcome=%+v height=%d", outcome, env.mp.Height())
			}
			release()

			// (c) Expiry: the remainder imports cleanly, executing the formerly
			// cooled-down candidate exactly once.
			env.clock.Advance(20 * time.Second)
			if inCD, _ := h.rm.EmbeddedReceiveCache().InCooldown(cooled); inCD {
				t.Fatalf("cooldown must expire after 30s")
			}
			h.resetListener()
			outcome, err = h.apply(t, peer, ext[cooledIdx:])
			if err != nil {
				t.Fatalf("post-expiry import: %v", err)
			}
			tail := ext[extLen-1].Momentum
			if outcome.Imported != extLen-cooledIdx || env.mp.Height() != tail.Height || env.mp.Hash() != tail.Hash {
				t.Fatalf("post-expiry outcome=%+v frontier=(%d,%s), want tail (%d,%s)",
					outcome, env.mp.Height(), env.mp.Hash(), tail.Height, tail.Hash)
			}
			for i, dm := range ext {
				if got := h.seal.count(dm.Momentum.Hash); got != 1 {
					t.Fatalf("ext[%d] executed %d times overall, want exactly 1", i, got)
				}
			}
			if ins, _ := h.listenerEvents(); len(ins) != extLen-cooledIdx {
				t.Fatalf("post-expiry inserts = %v, want %d", ins, extLen-cooledIdx)
			}
		})
	}
}

// Regression guard: a cooled-down batch[0] on the fast path still defers the
// whole batch before Stage-2/3 and before any import.
func TestReorgDeferredCooldownFastPathIndexZeroDefersWholeBatch(t *testing.T) {
	for _, mode := range allModes() {
		t.Run(mode.String(), func(t *testing.T) {
			h := newDeferredHarness(t, mode)
			defer h.close()
			env := h.env
			ext := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 3, 10)
			h.rm.EmbeddedReceiveCache().MarkDeferred(ext[0].Momentum.Hash, errors.New("far embedded receive"))

			unchanged, release := nomMutationProbe(t, env.nomStore)
			defer release()
			outcome, err := h.apply(t, 5602, ext)
			requireDeferred(t, err, ext[0].Momentum.Hash, protocol.ImportDeferredCooldown)
			if outcome.Imported != 0 || !unchanged() || env.mp.Height() != 1 {
				t.Fatalf("index-0 deferral mutated state: outcome=%+v height=%d", outcome, env.mp.Height())
			}
			for i, dm := range ext {
				if got := h.seal.count(dm.Momentum.Hash); got != 0 {
					t.Fatalf("ext[%d] executed %d times, want 0", i, got)
				}
			}
		})
	}
}

// (a) + (c) Side-chain path: a cooled-down candidate at ANY sideChain index is
// refused with *ImportDeferredError BEFORE the canonical chain is snapshotted
// or rolled back (zero rollback/restore churn), and the same batch reorgs
// cleanly once the cooldown expires.
func TestReorgDeferredCooldownSideChainRejectedBeforeRollback(t *testing.T) {
	const (
		canonHeight = 6
		forkHeight  = 3
		sideLen     = 5 // side heights 4'..8' strictly surpass 6
	)
	type tc struct {
		name          string
		canonicalLead bool // prepend canonical heights 2,3 so divIdx = 2 > 0
		cooledSideIdx int  // index into the side-chain (sideChain[cooledSideIdx])
	}
	cases := []tc{
		{name: "mid-side-chain", cooledSideIdx: 2},
		{name: "side-chain-tail", cooledSideIdx: sideLen - 1},
		{name: "canonical-lead/side-head", canonicalLead: true, cooledSideIdx: 0},
		{name: "canonical-lead/mid-side-chain", canonicalLead: true, cooledSideIdx: 3},
	}
	for _, mode := range []deferredImportMode{modeDirect, modePipeline} {
		for _, c := range cases {
			t.Run(mode.String()+"/"+c.name, func(t *testing.T) {
				h := newDeferredHarness(t, mode)
				defer h.close()
				env := h.env
				moms := []*nom.Momentum{env.genesis}
				for i := 1; i < canonHeight; i++ {
					moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
				}
				preHash := env.mp.Hash()
				side := buildForkChain(t, env.producer, env.params.ChainIdentifier(), moms[forkHeight-1], sideLen, 13)
				batch := side
				if c.canonicalLead {
					batch = append(detailedOf(moms[1], moms[2]), side...)
				}
				cooled := side[c.cooledSideIdx].Momentum.Hash
				peer := uint64(5603)

				h.rm.EmbeddedReceiveCache().MarkDeferred(cooled, errors.New("far embedded receive"))
				env.clock.Advance(5 * time.Second)
				h.resetListener()

				unchanged, release := nomMutationProbe(t, env.nomStore)
				outcome, err := h.apply(t, peer, batch)
				requireDeferred(t, err, cooled, 25*time.Second)
				if !unchanged() {
					release()
					t.Fatalf("side-chain deferral rolled back / restored canonical state (nom store mutated)")
				}
				release()
				if outcome != (protocol.ReorgOutcome{}) {
					t.Fatalf("outcome = %+v, want zero", outcome)
				}
				if env.mp.Height() != canonHeight || env.mp.Hash() != preHash {
					t.Fatalf("canonical frontier moved: (%d,%s)", env.mp.Height(), env.mp.Hash())
				}
				if ins, del := h.listenerEvents(); len(ins) != 0 || len(del) != 0 {
					t.Fatalf("deferred side-chain fired callbacks ins=%v del=%v", ins, del)
				}
				// The cooldown is checked BEFORE any cryptographic pre-validation:
				// zero VerifySeal calls on every side-chain candidate, sideHead
				// included (no seal pre-check, no execution).
				h.requireSealCounts(t, side, func(int) int { return 0 })
				if h.rm.Quarantine().IsQuarantined(makeNodeID(peer)) || h.rm.Rejected().Contains(cooled) {
					t.Fatalf("deferral must neither quarantine the peer nor blacklist the hash")
				}
				if inCD, rem := h.rm.EmbeddedReceiveCache().InCooldown(cooled); !inCD || rem != 25*time.Second {
					t.Fatalf("cooldown = (%v, %s), want untouched (true, 25s)", inCD, rem)
				}

				// (c) Expiry: the identical redelivered batch now reorgs cleanly.
				env.clock.Advance(25 * time.Second)
				h.resetListener()
				outcome, err = h.apply(t, peer, batch)
				if err != nil {
					t.Fatalf("post-expiry reorg: %v", err)
				}
				tail := side[sideLen-1].Momentum
				if !outcome.Reorged || outcome.RolledBack != canonHeight-forkHeight ||
					outcome.NewHeight != tail.Height || outcome.NewHash != tail.Hash {
					t.Fatalf("post-expiry outcome = %+v, want reorg to (%d,%s) rolling back %d",
						outcome, tail.Height, tail.Hash, canonHeight-forkHeight)
				}
				ins, del := h.listenerEvents()
				if len(del) != canonHeight-forkHeight || len(ins) != sideLen {
					t.Fatalf("post-expiry listener ins=%v del=%v", ins, del)
				}
				for i := 1; i < sideLen; i++ {
					if got := h.seal.count(side[i].Momentum.Hash); got != 1 {
						t.Fatalf("side[%d] executed %d times after expiry, want 1", i, got)
					}
				}
			})
		}
	}
}

// A cooled-down hash that sits only in the already-canonical lead of a
// side-chain batch is never re-executed (trimmed before divIdx), so it must not
// block an otherwise valid reorg -- including when it is batch[0], which must
// not trigger the early pre-L1 deferral shortcut.
func TestReorgDeferredCooldownOnCanonicalLeadDoesNotBlockReorg(t *testing.T) {
	cases := []struct {
		name   string
		cooled []int // indexes into the canonical lead (batch[0], batch[1])
	}{
		{name: "first", cooled: []int{0}},
		{name: "second", cooled: []int{1}},
		{name: "first-and-second", cooled: []int{0, 1}},
	}
	for _, mode := range allModes() {
		for _, c := range cases {
			t.Run(mode.String()+"/"+c.name, func(t *testing.T) {
				h := newDeferredHarness(t, mode)
				defer h.close()
				env := h.env
				moms := []*nom.Momentum{env.genesis}
				for i := 1; i < 6; i++ {
					moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
				}
				side := buildForkChain(t, env.producer, env.params.ChainIdentifier(), moms[2], 5, 13)
				lead := detailedOf(moms[1], moms[2])
				batch := append(lead, side...)
				for _, i := range c.cooled {
					h.rm.EmbeddedReceiveCache().MarkDeferred(lead[i].Momentum.Hash, errors.New("far embedded receive"))
				}
				env.clock.Advance(time.Second)

				outcome, err := h.apply(t, 5604, batch)
				if err != nil {
					t.Fatalf("reorg with cooled canonical-lead momentum(s) %v: %v", c.cooled, err)
				}
				tail := side[len(side)-1].Momentum
				if !outcome.Reorged || outcome.RolledBack != 3 || outcome.NewHash != tail.Hash || env.mp.Hash() != tail.Hash {
					t.Fatalf("outcome = %+v, want reorg to %s", outcome, tail.Hash)
				}
				// The canonical lead was never re-executed and its cooldowns are
				// neither consumed nor refreshed.
				h.requireSealCounts(t, lead, func(int) int { return 0 })
				for _, i := range c.cooled {
					if inCD, rem := h.rm.EmbeddedReceiveCache().InCooldown(lead[i].Momentum.Hash); !inCD || rem != 29*time.Second {
						t.Fatalf("lead[%d] cooldown = (%v, %s), want untouched (true, 29s)", i, inCD, rem)
					}
				}
			})
		}
	}
}

// Finding (L1 recheck, interleaving 1): two importers (e.g. Fetcher and
// Downloader) both pass the pre-L1 cooldown scan; the first then defers a
// candidate inside its own L1 critical section. The second MUST re-check under
// L1 and must not execute that candidate: it commits only the importable prefix
// (or nothing when the candidate is batch[0]) and reports a RetryAfter computed
// under L1, after the prefix committed.
func TestReorgDeferredCooldownRecheckedUnderL1AfterPreL1Scan(t *testing.T) {
	const (
		baseHeight = 4
		extLen     = 5
	)
	for _, mode := range allModes() {
		for _, cooledIdx := range []int{0, 2} {
			t.Run(fmt.Sprintf("%s/cooled-at-%d", mode, cooledIdx), func(t *testing.T) {
				h := newDeferredHarness(t, mode)
				defer h.close()
				env := h.env
				for i := 1; i < baseHeight; i++ {
					env.appendEmptyMomentum(t, 10)
				}
				frontier, err := env.mp.Frontier()
				if err != nil {
					t.Fatalf("frontier: %v", err)
				}
				ext := buildForkChain(t, env.producer, env.params.ChainIdentifier(), frontier, extLen, 10)
				cooled := ext[cooledIdx].Momentum.Hash
				const peer = 5611

				reached, resume := h.pauseFirstImportBeforeL1()
				defer resume()
				h.resetListener()
				resCh := h.applyAsync(peer, ext)
				waitClosed(t, reached, "importer to pass its pre-L1 cooldown scan")

				// The concurrent importer defers ext[cooledIdx] inside its own L1
				// critical section, after our pre-L1 scan saw no cooldown at all.
				env.mp.AcquireInsert()
				h.rm.EmbeddedReceiveCache().MarkDeferred(cooled, errors.New("far embedded receive"))
				env.mp.ReleaseInsert()
				env.clock.Advance(4 * time.Second)

				var unchanged func() bool
				if cooledIdx == 0 {
					var release func()
					unchanged, release = nomMutationProbe(t, env.nomStore)
					defer release()
				}
				resume()
				res := waitApply(t, resCh)

				requireDeferred(t, res.err, cooled, 26*time.Second)
				wantHeight := uint64(baseHeight + cooledIdx)
				if res.outcome.Imported != cooledIdx || res.outcome.NewHeight != wantHeight || env.mp.Height() != wantHeight {
					t.Fatalf("outcome = %+v frontier=%d, want Imported=%d height=%d", res.outcome, env.mp.Height(), cooledIdx, wantHeight)
				}
				if unchanged != nil && !unchanged() {
					t.Fatalf("index-0 L1 deferral mutated the nom store")
				}
				h.requireSealCounts(t, ext, func(i int) int {
					if i < cooledIdx {
						return 1
					}
					return 0
				})
				if ins, del := h.listenerEvents(); len(ins) != cooledIdx || len(del) != 0 {
					t.Fatalf("listener ins=%v del=%v, want %d prefix inserts", ins, del, cooledIdx)
				}
				h.requireNoPenalty(t, peer, cooled)
				if inCD, rem := h.rm.EmbeddedReceiveCache().InCooldown(cooled); !inCD || rem != 26*time.Second {
					t.Fatalf("cooldown = (%v, %s), want untouched (true, 26s)", inCD, rem)
				}

				// Expiry: the remainder imports, executing every candidate once.
				env.clock.Advance(26 * time.Second)
				if _, err := h.apply(t, peer, ext[cooledIdx:]); err != nil {
					t.Fatalf("post-expiry import: %v", err)
				}
				tail := ext[extLen-1].Momentum
				if env.mp.Height() != tail.Height || env.mp.Hash() != tail.Hash {
					t.Fatalf("frontier = (%d,%s), want tail (%d,%s)", env.mp.Height(), env.mp.Hash(), tail.Height, tail.Hash)
				}
				h.requireSealCounts(t, ext, func(int) int { return 1 })
			})
		}
	}
}

// Finding (L1 recheck, interleaving 1, overlapping batches): the Downloader
// passes its pre-L1 scan for ext, then the Fetcher wins L1, commits ext[:k] and
// defers ext[k]. Under L1 the Downloader's ext[:k] is now canonical: the
// canonical lead is trimmed and the suffix routes to applyFastPathLocked, where
// the cooled-down ext[k] defers immediately with zero imports, zero
// cryptographic checks, and zero store churn.
func TestReorgDeferredCooldownConcurrentImporterCommitsPrefixThenDefers(t *testing.T) {
	const (
		baseHeight = 4
		extLen     = 5
		k          = 2
	)
	for _, mode := range allModes() {
		t.Run(mode.String(), func(t *testing.T) {
			h := newDeferredHarness(t, mode)
			defer h.close()
			env := h.env
			for i := 1; i < baseHeight; i++ {
				env.appendEmptyMomentum(t, 10)
			}
			frontier, err := env.mp.Frontier()
			if err != nil {
				t.Fatalf("frontier: %v", err)
			}
			ext := buildForkChain(t, env.producer, env.params.ChainIdentifier(), frontier, extLen, 10)
			cooled := ext[k].Momentum.Hash
			const downloaderPeer, fetcherPeer = 5612, 5613

			reached, resume := h.pauseFirstImportBeforeL1()
			defer resume()
			resCh := h.applyAsync(downloaderPeer, ext)
			waitClosed(t, reached, "downloader import to pass its pre-L1 cooldown scan")

			// Fetcher: commits ext[:k], then its import of ext[k] is deferred.
			if outcome, err := h.apply(t, fetcherPeer, ext[:k]); err != nil || outcome.Imported != k {
				t.Fatalf("fetcher import = (%+v, %v), want Imported=%d", outcome, err, k)
			}
			h.rm.EmbeddedReceiveCache().MarkDeferred(cooled, errors.New("far embedded receive"))
			env.clock.Advance(3 * time.Second)
			h.resetListener()

			unchanged, release := nomMutationProbe(t, env.nomStore)
			resume()
			res := waitApply(t, resCh)
			stable := unchanged()
			release()

			requireDeferred(t, res.err, cooled, 27*time.Second)
			wantHead := ext[k-1].Momentum
			if res.outcome.Imported != 0 || res.outcome.Reorged || res.outcome.RolledBack != 0 ||
				res.outcome.NewHeight != wantHead.Height || res.outcome.NewHash != wantHead.Hash {
				t.Fatalf("outcome = %+v, want Imported=0 at settled frontier (%d,%s)",
					res.outcome, wantHead.Height, wantHead.Hash)
			}
			if !stable {
				t.Fatalf("deferred downloader import mutated the nom store (rollback/restore/import)")
			}
			// ext[:k] executed once (by the Fetcher only); ext[k:] never reached
			// seal pre-validation or execution.
			h.requireSealCounts(t, ext, func(i int) int {
				if i < k {
					return 1
				}
				return 0
			})
			if ins, del := h.listenerEvents(); len(ins) != 0 || len(del) != 0 {
				t.Fatalf("deferred downloader import fired callbacks ins=%v del=%v", ins, del)
			}
			h.requireNoPenalty(t, downloaderPeer, cooled)

			env.clock.Advance(27 * time.Second)
			if _, err := h.apply(t, downloaderPeer, ext[k:]); err != nil {
				t.Fatalf("post-expiry import: %v", err)
			}
			if tail := ext[extLen-1].Momentum; env.mp.Hash() != tail.Hash {
				t.Fatalf("frontier = %s, want tail %s", env.mp.Hash(), tail.Hash)
			}
			h.requireSealCounts(t, ext, func(int) int { return 1 })
		})
	}
}

// Finding (L1 recheck, interleaving 2): the cooldown of batch[k] elapses while
// the fast path commits batch[:k] under L1. The deferral must carry the
// RetryAfter remaining AFTER the prefix committed, and when the cooldown fully
// expired the remainder imports in the same call instead of returning a stale
// deferral.
func TestReorgDeferredCooldownFreshRetryAfterWhenPrefixCommitOutlastsCooldown(t *testing.T) {
	const (
		baseHeight = 4
		extLen     = 5
		cooledIdx  = 2
	)
	cases := []struct {
		name         string
		elapse       time.Duration // mock time spent committing batch[:k]
		wantDeferred bool
		wantRetry    time.Duration
	}{
		{name: "cooldown-partially-elapsed", elapse: 7 * time.Second, wantDeferred: true, wantRetry: 13 * time.Second},
		{name: "cooldown-expired", elapse: 20 * time.Second},
	}
	for _, mode := range allModes() {
		for _, c := range cases {
			t.Run(mode.String()+"/"+c.name, func(t *testing.T) {
				h := newDeferredHarness(t, mode)
				defer h.close()
				env := h.env
				for i := 1; i < baseHeight; i++ {
					env.appendEmptyMomentum(t, 10)
				}
				frontier, err := env.mp.Frontier()
				if err != nil {
					t.Fatalf("frontier: %v", err)
				}
				ext := buildForkChain(t, env.producer, env.params.ChainIdentifier(), frontier, extLen, 10)
				cooled := ext[cooledIdx].Momentum.Hash
				const peer = 5614

				h.rm.EmbeddedReceiveCache().MarkDeferred(cooled, errors.New("far embedded receive"))
				env.clock.Advance(10 * time.Second) // 20s of cooldown left before the call

				// Advance the mock clock while the last prefix momentum executes
				// under L1, i.e. after the pre-L1 scan captured RetryAfter=20s.
				lastPrefix := ext[cooledIdx-1].Momentum.Hash
				var fired atomic.Bool
				h.seal.setOnSeal(func(m *nom.Momentum) {
					if m.Hash == lastPrefix && fired.CompareAndSwap(false, true) {
						env.clock.Advance(c.elapse)
					}
				})
				h.resetListener()

				outcome, err := h.apply(t, peer, ext)
				if !fired.Load() {
					t.Fatalf("prefix commit never reached VerifySeal for %s", lastPrefix)
				}
				if c.wantDeferred {
					requireDeferred(t, err, cooled, c.wantRetry)
					if outcome.Imported != cooledIdx || env.mp.Height() != baseHeight+cooledIdx {
						t.Fatalf("outcome = %+v frontier=%d, want prefix of %d", outcome, env.mp.Height(), cooledIdx)
					}
					h.requireSealCounts(t, ext, func(i int) int {
						if i < cooledIdx {
							return 1
						}
						return 0
					})
					h.requireNoPenalty(t, peer, cooled)
					return
				}
				if err != nil {
					t.Fatalf("cooldown expired during the prefix commit, want the whole batch imported, got %v", err)
				}
				tail := ext[extLen-1].Momentum
				if outcome.Imported != extLen || outcome.NewHash != tail.Hash || env.mp.Hash() != tail.Hash {
					t.Fatalf("outcome = %+v frontier=%s, want all %d imported to %s", outcome, env.mp.Hash(), extLen, tail.Hash)
				}
				h.requireSealCounts(t, ext, func(int) int { return 1 })
				if ins, del := h.listenerEvents(); len(ins) != extLen || len(del) != 0 || !slices.IsSorted(ins) {
					t.Fatalf("listener ins=%v del=%v, want %d ascending inserts", ins, del, extLen)
				}
				if inCD, _ := h.rm.EmbeddedReceiveCache().InCooldown(cooled); inCD {
					t.Fatalf("expired cooldown still reported")
				}
			})
		}
	}
}

type accountEventRecorder struct {
	mu       sync.Mutex
	inserted []types.Hash
	deleted  []types.Hash
}

func (r *accountEventRecorder) InsertAccountBlock(_ types.Address, b *nom.AccountBlock) {
	r.mu.Lock()
	r.inserted = append(r.inserted, b.Hash)
	r.mu.Unlock()
}

func (r *accountEventRecorder) DeleteAccountBlock(_ types.Address, b *nom.AccountBlock) {
	r.mu.Lock()
	r.deleted = append(r.deleted, b.Hash)
	r.mu.Unlock()
}

func (r *accountEventRecorder) events() (ins, del []types.Hash) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]types.Hash(nil), r.inserted...), append([]types.Hash(nil), r.deleted...)
}

// buildSendChain builds, on an oracle env funded like the env under test, a
// valid chain of count momentums from genesis whose first momentum confirms a
// signed alice -> bob UserSend; the rest are empty.
func buildSendChain(t *testing.T, alice, bob pKey, count int) ([]*nom.DetailedMomentum, *nom.AccountBlock) {
	t.Helper()
	oracle := newProtoTestEnv(t, []pKey{alice, bob})
	defer oracle.close()

	sendBlk := signPUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      oracle.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: oracle.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(10),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	ms, rel := oracle.mp.GetFrontierMomentumStore()
	candM := &nom.Momentum{
		Version:         1,
		ChainIdentifier: oracle.params.ChainIdentifier(),
		Height:          2,
		PreviousHash:    oracle.genesis.Hash,
		TimestampUnix:   oracle.genesis.TimestampUnix + 10,
		Content:         nom.NewMomentumContent([]*nom.AccountBlock{sendBlk}),
		PublicKey:       append([]byte(nil), oracle.producer.pub...),
	}
	mtx, err := oracle.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{
		Momentum:      candM,
		AccountBlocks: []*nom.AccountBlock{sendBlk.Copy()},
	}, supervisor.ApplyMomentumOptions{
		NowUnix:          candM.TimestampUnix + 5,
		BuildChangesHash: true,
		StoreLoader:      oracle.mp.GetMomentumStoreAt,
	})
	rel()
	if err != nil {
		t.Fatalf("oracle ApplyMomentum: %v", err)
	}
	m := mtx.Detailed.Momentum
	m.Hash = m.ComputeHash()
	m.Signature = ed25519.Sign(oracle.producer.priv, m.Hash[:])
	if err := oracle.mp.AddMomentumTransaction(mtx); err != nil {
		t.Fatalf("oracle commit h=2: %v", err)
	}
	out := []*nom.DetailedMomentum{{Momentum: m.Copy(), AccountBlocks: []*nom.AccountBlock{sendBlk.Copy()}}}
	for len(out) < count {
		out = append(out, oracle.appendEmptyMomentum(t, 10))
	}
	return out, sendBlk
}

// admitUncommitted adds blk to env's AccountPool as a pending (uncommitted) block.
func admitUncommitted(t *testing.T, env *protoTestEnv, blk *nom.AccountBlock) {
	t.Helper()
	ms, rel := env.mp.GetFrontierMomentumStore()
	abTx, err := env.sup.ApplyBlock(verifier.NewPoolContext(env.mp, env.ap, env.params), blk.Copy(), supervisor.ApplyOptions{
		StrictPoW:     true,
		External:      true,
		MomentumStore: ms,
		StoreLoader:   env.mp.GetMomentumStoreAt,
	})
	rel()
	if err != nil {
		t.Fatalf("ApplyBlock pending: %v", err)
	}
	if err := env.ap.AddAccountBlockTransaction(abTx, false, pow.MinResourcePrice, pow.MinResourcePrice); err != nil {
		t.Fatalf("AddAccountBlockTransaction: %v", err)
	}
}

// Finding (callback reconciliation): a fast-path prefix commit that confirms a
// pending AccountPool block, followed by the post-expiry suffix retry, must fire
// OnMomentumCommitted / InsertMomentum exactly once per momentum and reconcile
// (delete) the pending block exactly once.
func TestReorgDeferredCooldownPrefixCommitReconcilesCallbacksExactlyOnce(t *testing.T) {
	const (
		extLen    = 5
		cooledIdx = 2
	)
	alice := makePKey(93)
	bob := makePKey(94)
	for _, mode := range allModes() {
		t.Run(mode.String(), func(t *testing.T) {
			h := newDeferredHarness(t, mode, alice, bob)
			defer h.close()
			env := h.env
			ext, sendBlk := buildSendChain(t, alice, bob, extLen)
			if ext[0].Momentum.PreviousHash != env.genesis.Hash {
				t.Fatalf("oracle genesis diverges from env genesis")
			}

			admitUncommitted(t, env, sendBlk)
			if pending := env.ap.GetUncommittedAccountBlocksByAddress(alice.addr); len(pending) != 1 || pending[0].Hash != sendBlk.Hash {
				t.Fatalf("pending AccountPool blocks = %v, want [%s]", pending, sendBlk.Hash)
			}
			rec := &accountEventRecorder{}
			env.ap.RegisterListener(rec)
			h.resetListener()

			cooled := ext[cooledIdx].Momentum.Hash
			const peer = 5615
			h.rm.EmbeddedReceiveCache().MarkDeferred(cooled, errors.New("far embedded receive"))
			env.clock.Advance(10 * time.Second)

			// Prefix commit: ext[0] confirms the pending block.
			outcome, err := h.apply(t, peer, ext)
			requireDeferred(t, err, cooled, 20*time.Second)
			if outcome.Imported != cooledIdx {
				t.Fatalf("outcome = %+v, want Imported=%d", outcome, cooledIdx)
			}
			if env.ap.HasUncommittedBlocks(alice.addr) {
				t.Fatalf("prefix commit did not reconcile alice's pending block")
			}
			apIns, apDel := rec.events()
			if len(apIns) != 0 || len(apDel) != 1 || apDel[0] != sendBlk.Hash {
				t.Fatalf("AccountPool events after prefix ins=%v del=%v, want exactly one delete of %s", apIns, apDel, sendBlk.Hash)
			}
			wantPrefix := []uint64{2, 3}
			if ins, del := h.listenerEvents(); !slices.Equal(ins, wantPrefix) || len(del) != 0 {
				t.Fatalf("InsertMomentum after prefix = %v (del %v), want %v", ins, del, wantPrefix)
			}
			if mode != modeDirect {
				if got := h.committedHeights(); !slices.Equal(got, wantPrefix) {
					t.Fatalf("OnMomentumCommitted after prefix = %v, want %v", got, wantPrefix)
				}
			}

			// Post-expiry suffix retry.
			env.clock.Advance(20 * time.Second)
			if _, err := h.apply(t, peer, ext[cooledIdx:]); err != nil {
				t.Fatalf("post-expiry suffix import: %v", err)
			}
			wantAll := []uint64{2, 3, 4, 5, 6}
			if ins, del := h.listenerEvents(); !slices.Equal(ins, wantAll) || len(del) != 0 {
				t.Fatalf("InsertMomentum overall = %v (del %v), want %v", ins, del, wantAll)
			}
			if mode != modeDirect {
				if got := h.committedHeights(); !slices.Equal(got, wantAll) {
					t.Fatalf("OnMomentumCommitted overall = %v, want each of %v exactly once", got, wantAll)
				}
			}
			apIns, apDel = rec.events()
			if len(apIns) != 0 || len(apDel) != 1 {
				t.Fatalf("AccountPool events overall ins=%v del=%v, want the single prefix delete", apIns, apDel)
			}
			if env.ap.HasUncommittedBlocks(alice.addr) {
				t.Fatalf("alice's confirmed block reappeared in AccountPool")
			}
			h.requireSealCounts(t, ext, func(int) int { return 1 })
		})
	}
}
