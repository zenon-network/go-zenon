package storage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-210 (#83): SetFinalizedHeight is serialized with rollback commits and only
// ever finalizes a committed height:
//   - an advance can never land between the watermark check in
//     Pop/PopTo/ResetAll and the commit of their rollback batch;
//   - an advance that loses commitMu to a rollback is re-checked against the
//     rolled-back height, and ignored if that height no longer exists;
//   - a rollback that loses commitMu to an advance is refused.
//
// These tests order the racing goroutines with store.finalityTestHook and a
// KVBatch commit hook. Timeouts only detect hangs; they never decide a pass.

const finalityHangTimeout = 10 * time.Second

// awaitFinality reports whether ch closed before finalityHangTimeout.
func awaitFinality(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-time.After(finalityHangTimeout):
		return false
	}
}

// holdsCommitMu reports whether commitMu is held. Only meaningful where the
// caller expects commitMu to be held (inside a finalityTestHook decided stage
// or a commit hook): there TryLock must fail.
func holdsCommitMu(s *VersionedStore) bool {
	if s.commitMu.TryLock() {
		s.commitMu.Unlock()
		return false
	}
	return true
}

// commitHookEngine wraps a KVEngine so every KVBatch.Commit first runs an
// optional hook. VersionedStore commits its batches while holding commitMu, so
// the hook observes the store from inside a mutation's critical section, after
// the FinalityWatermark check and before the rollback becomes durable.
type commitHookEngine struct {
	KVEngine
	hook atomic.Pointer[func()]
}

type commitHookBatch struct {
	KVBatch
	parent *commitHookEngine
}

func (e *commitHookEngine) NewBatch() KVBatch {
	return &commitHookBatch{KVBatch: e.KVEngine.NewBatch(), parent: e}
}

func (e *commitHookEngine) setHook(fn func()) {
	if fn == nil {
		e.hook.Store(nil)
		return
	}
	e.hook.Store(&fn)
}

func (b *commitHookBatch) Commit(sync bool) error {
	if fn := b.parent.hook.Load(); fn != nil {
		(*fn)()
	}
	return b.KVBatch.Commit(sync)
}

func newFinalityHookStore(t *testing.T) (*VersionedStore, *commitHookEngine) {
	t.Helper()
	mem := NewMemEngine()
	t.Cleanup(func() { _ = mem.Close() })
	eng := &commitHookEngine{KVEngine: mem}
	opts := DefaultVersionedOptions()
	opts.HotCache = NewHotStateCache(64 << 10)
	store, err := NewVersionedStore(eng, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() }) // runs before mem.Close (LIFO)
	return store, eng
}

// finalityModel is the single-writer reference for the frontier: the expected
// logical state and hash after every committed height.
type finalityModel struct {
	hashes []types.Hash
	states []map[string][]byte
}

var finalityModelKeys = []string{"k0", "k1", "k2", "k3", "k4", "tip"}

func newFinalityModel() *finalityModel {
	return &finalityModel{
		hashes: []types.Hash{types.ZeroHash},
		states: []map[string][]byte{{}},
	}
}

func (m *finalityModel) height() uint64 { return uint64(len(m.states) - 1) }

func finalityValue(height, gen uint64) []byte {
	var v [16]byte
	binary.BigEndian.PutUint64(v[:8], height)
	binary.BigEndian.PutUint64(v[8:], gen)
	return v[:]
}

// push records height()+1 for fork generation gen, returning its forward patch.
func (m *finalityModel) push(gen uint64, del bool) (uint64, types.Hash, *Patch) {
	h := m.height() + 1
	next := maps.Clone(m.states[h-1])
	p := NewPatch()
	if del {
		victim := fmt.Sprintf("k%d", (h+2)%5)
		p.Delete([]byte(victim))
		delete(next, victim)
	}
	val := finalityValue(h, gen)
	slot := fmt.Sprintf("k%d", h%5)
	p.Put([]byte(slot), val)
	next[slot] = val
	p.Put([]byte("tip"), val)
	next["tip"] = val
	hash := testHash(gen<<32 | h)
	m.states = append(m.states, next)
	m.hashes = append(m.hashes, hash)
	return h, hash, p
}

// addTo commits n new heights of fork generation 1 to store and the model.
func (m *finalityModel) addTo(t *testing.T, store *VersionedStore, n int) {
	t.Helper()
	for range n {
		h, hash, p := m.push(1, false)
		if err := store.Add(h, hash, p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}
}

func (m *finalityModel) truncate(target uint64) {
	m.states = m.states[:target+1]
	m.hashes = m.hashes[:target+1]
}

func (m *finalityModel) verify(store *VersionedStore) error {
	h := m.height()
	if f := store.Frontier(); f.Height != h || f.Hash != m.hashes[h] {
		return fmt.Errorf("frontier = (%d, %s), want (%d, %s)", f.Height, f.Hash, h, m.hashes[h])
	}
	v := store.AcquireView()
	if v == nil {
		return ErrClosed
	}
	defer v.Release()
	if v.Height != h {
		return fmt.Errorf("view height = %d, want %d", v.Height, h)
	}
	want := m.states[h]
	for _, k := range finalityModelKeys {
		got, ok, err := v.GetBytes([]byte(k))
		if err != nil {
			return fmt.Errorf("view.GetBytes(%s): %v", k, err)
		}
		wantVal, wantOK := want[k]
		if ok != wantOK || (ok && !bytes.Equal(got, wantVal)) {
			return fmt.Errorf("height %d key %s = (%x, %v), want (%x, %v)", h, k, got, ok, wantVal, wantOK)
		}
	}
	return nil
}

// verifyFinalized checks that the watermark is exactly wantFin and names a
// committed height: FinalizedHeight() <= Height() and HashAtHeight succeeds
// for it with the model's hash.
func (m *finalityModel) verifyFinalized(store *VersionedStore, wantFin uint64) error {
	fin := store.FinalizedHeight()
	if fin != wantFin {
		return fmt.Errorf("FinalizedHeight = %d, want %d", fin, wantFin)
	}
	if h := store.Height(); fin > h || fin > m.height() {
		return fmt.Errorf("FinalizedHeight %d above Height %d (model %d)", fin, h, m.height())
	}
	hash, err := store.HashAtHeight(fin)
	if err != nil {
		return fmt.Errorf("HashAtHeight(finalized %d): %v", fin, err)
	}
	if hash != m.hashes[fin] {
		return fmt.Errorf("HashAtHeight(finalized %d) = %s, want %s", fin, hash, m.hashes[fin])
	}
	return nil
}

// TestVersionedStoreFinalityRollbackFirstIgnoresStaleAdvance pins the LUP-210
// interleaving in which the rollback wins commitMu: it has passed its
// watermark check and is about to commit when a SetFinalizedHeight computed
// from the pre-rollback frontier arrives with a height above the rollback
// target (SetFinalizedHeight(98) against PopTo(95) from height 100 with the
// watermark at 90). The advance must wait until the rollback has committed and
// then be ignored, because the height it names no longer exists. The
// post-state is exactly (rolled-back height, previous watermark), and the
// ignored advance leaves no rollback barrier behind.
func TestVersionedStoreFinalityRollbackFirstIgnoresStaleAdvance(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		startFin uint64
		staleFin uint64 // committed before the rollback, above the rolled-back height after it
		rollback func(*VersionedStore) error
		// wantHeight is the exact post-rollback height; the watermark stays startFin.
		wantHeight uint64
		// again is a further rollback that the unchanged watermark still allows.
		again       func(*VersionedStore) error
		againHeight uint64
	}{
		{
			name:        "PopTo",
			startFin:    3,
			staleFin:    7,
			rollback:    func(s *VersionedStore) error { return s.PopTo(5) },
			wantHeight:  5, // post-state (5, 3)
			again:       func(s *VersionedStore) error { return s.PopTo(3) },
			againHeight: 3,
		},
		{
			name:        "Pop",
			startFin:    3,
			staleFin:    10,
			rollback:    func(s *VersionedStore) error { return s.Pop() },
			wantHeight:  9, // post-state (9, 3)
			again:       func(s *VersionedStore) error { return s.Pop() },
			againHeight: 8,
		},
		{
			name:        "ResetAll",
			startFin:    0,
			staleFin:    1,
			rollback:    func(s *VersionedStore) error { return s.ResetAll() },
			wantHeight:  0, // post-state (0, 0)
			again:       func(s *VersionedStore) error { return s.ResetAll() },
			againHeight: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store, eng := newFinalityHookStore(t)
			m := newFinalityModel()
			m.addTo(t, store, 10)
			store.SetFinalizedHeight(tc.startFin)
			if err := m.verifyFinalized(store, tc.startFin); err != nil {
				t.Fatalf("setup: %v", err)
			}

			var (
				locking          = make(chan struct{})
				setterDone       = make(chan struct{})
				decided          atomic.Bool
				heightAtDecision atomic.Uint64
				finAtDecision    atomic.Uint64
			)
			store.finalityTestHook = func(stage finalityStage, h uint64) {
				if h != tc.staleFin {
					return
				}
				switch stage {
				case finalityStageLocking:
					close(locking)
				case finalityStageDecided:
					// commitMu is held, so the frontier and watermark are stable.
					if !holdsCommitMu(store) {
						t.Errorf("SetFinalizedHeight(%d) decided without holding commitMu", h)
					}
					decided.Store(true)
					heightAtDecision.Store(store.height)
					finAtDecision.Store(store.finalizedHeight.Load())
				}
			}

			var armed, fired atomic.Bool
			armed.Store(true)
			eng.setHook(func() {
				if !armed.CompareAndSwap(true, false) {
					return
				}
				fired.Store(true)
				// commitMu is held: the rollback has passed its watermark check
				// but its batch is not yet committed.
				go func() {
					defer close(setterDone)
					store.SetFinalizedHeight(tc.staleFin)
				}()
				select {
				case <-locking:
				case <-setterDone:
					t.Errorf("SetFinalizedHeight(%d) returned without taking commitMu", tc.staleFin)
					return
				case <-time.After(finalityHangTimeout):
					t.Errorf("SetFinalizedHeight(%d) never reached commitMu", tc.staleFin)
					return
				}
				// The setter is at commitMu.Lock, which cannot succeed until this
				// rollback commits and releases commitMu.
				select {
				case <-setterDone:
					t.Errorf("SetFinalizedHeight(%d) completed inside the rollback's commitMu critical section", tc.staleFin)
				default:
				}
				if got := store.FinalizedHeight(); got != tc.startFin {
					t.Errorf("FinalizedHeight at rollback commit = %d, want %d (checked watermark advanced before commit)", got, tc.startFin)
				}
			})

			err := tc.rollback(store)
			eng.setHook(nil)
			if !fired.Load() {
				t.Fatalf("commit hook never ran; rollback err = %v", err)
			}
			if !awaitFinality(setterDone) {
				t.Fatalf("SetFinalizedHeight(%d) never returned after the rollback released commitMu", tc.staleFin)
			}
			store.finalityTestHook = nil
			if t.Failed() {
				t.FailNow()
			}
			if err != nil {
				t.Fatalf("rollback with FinalizedHeight=%d: %v", tc.startFin, err)
			}
			if !decided.Load() {
				t.Fatalf("SetFinalizedHeight(%d) never re-checked the watermark under commitMu", tc.staleFin)
			}
			if got := heightAtDecision.Load(); got != tc.wantHeight {
				t.Fatalf("SetFinalizedHeight(%d) decided at height %d, want %d (after the rollback committed)", tc.staleFin, got, tc.wantHeight)
			}
			if got := finAtDecision.Load(); got != tc.startFin {
				t.Fatalf("SetFinalizedHeight(%d) above rolled-back height %d left FinalizedHeight = %d, want %d (stale advance ignored)", tc.staleFin, tc.wantHeight, got, tc.startFin)
			}
			m.truncate(tc.wantHeight)
			if err := m.verify(store); err != nil {
				t.Fatalf("rolled-back state: %v", err)
			}
			if err := m.verifyFinalized(store, tc.startFin); err != nil {
				t.Fatalf("post-rollback watermark: %v", err)
			}

			// Re-sent without a race, the stale height is still ignored.
			store.SetFinalizedHeight(tc.staleFin)
			if err := m.verifyFinalized(store, tc.startFin); err != nil {
				t.Fatalf("SetFinalizedHeight(%d) at height %d: %v", tc.staleFin, tc.wantHeight, err)
			}

			// The ignored advance left no barrier: rolling back as far as the
			// real watermark still succeeds.
			if err := tc.again(store); err != nil {
				t.Fatalf("rollback to %d with FinalizedHeight=%d: %v", tc.againHeight, tc.startFin, err)
			}
			m.truncate(tc.againHeight)
			if err := m.verify(store); err != nil {
				t.Fatalf("second rollback state: %v", err)
			}
			if err := m.verifyFinalized(store, tc.startFin); err != nil {
				t.Fatalf("second rollback watermark: %v", err)
			}
		})
	}
}

// TestVersionedStoreFinalityAdvanceFirstRefusesRollback pins the opposite
// order: SetFinalizedHeight wins commitMu and advances the watermark to a
// committed height, and a rollback issued while it still holds commitMu runs
// strictly after it. The rollback sees the new watermark and is refused with
// ErrBelowFinalizedHeight without committing a batch or changing the frontier.
func TestVersionedStoreFinalityAdvanceFirstRefusesRollback(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		startFin uint64
		advance  uint64 // at most the frontier height 10, so it is applied
		rollback func(*VersionedStore) error
		// beginsWriter: the rollback increments activeWriters immediately
		// before commitMu.Lock, so the test can see it waiting for commitMu.
		beginsWriter bool
	}{
		{
			name:         "PopTo",
			startFin:     3,
			advance:      7, // above the PopTo(5) target
			rollback:     func(s *VersionedStore) error { return s.PopTo(5) },
			beginsWriter: true,
		},
		{
			name:         "Pop",
			startFin:     3,
			advance:      10, // the frontier itself
			rollback:     func(s *VersionedStore) error { return s.Pop() },
			beginsWriter: true,
		},
		{
			name:     "ResetAll",
			startFin: 0,
			advance:  1,
			rollback: func(s *VersionedStore) error { return s.ResetAll() },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store, eng := newFinalityHookStore(t)
			m := newFinalityModel()
			m.addTo(t, store, 10)
			store.SetFinalizedHeight(tc.startFin)
			if err := m.verifyFinalized(store, tc.startFin); err != nil {
				t.Fatalf("setup: %v", err)
			}

			var commits atomic.Int32
			eng.setHook(func() { commits.Add(1) })

			var (
				decided         bool
				rollbackErr     error
				rollbackStarted = make(chan struct{})
				rollbackDone    = make(chan struct{})
			)
			store.finalityTestHook = func(stage finalityStage, h uint64) {
				if stage != finalityStageDecided || h != tc.advance {
					return
				}
				// On the test goroutine, holding commitMu: this advance won
				// commitMu and has been applied.
				if !holdsCommitMu(store) {
					t.Errorf("SetFinalizedHeight(%d) decided without holding commitMu", h)
				}
				decided = true
				if got := store.finalizedHeight.Load(); got != tc.advance {
					t.Errorf("SetFinalizedHeight(%d) holding commitMu: FinalizedHeight = %d, want %d", tc.advance, got, tc.advance)
				}
				go func() {
					defer close(rollbackDone)
					close(rollbackStarted)
					rollbackErr = tc.rollback(store)
				}()
				if !awaitFinality(rollbackStarted) {
					t.Errorf("rollback goroutine never started")
					return
				}
				if tc.beginsWriter {
					// Wait until the rollback is registered and so at commitMu.Lock
					// (or has finished, which the check below reports).
					deadline := time.Now().Add(finalityHangTimeout)
				waitWriter:
					for store.activeWriters.Load() == 0 {
						select {
						case <-rollbackDone:
							break waitWriter
						default:
						}
						if time.Now().After(deadline) {
							t.Errorf("rollback never reached commitMu.Lock")
							return
						}
						runtime.Gosched()
					}
				}
				select {
				case <-rollbackDone:
					t.Errorf("rollback completed while SetFinalizedHeight(%d) held commitMu", tc.advance)
				default:
				}
			}

			store.SetFinalizedHeight(tc.advance)
			if !awaitFinality(rollbackDone) {
				t.Fatalf("rollback never returned after SetFinalizedHeight(%d) released commitMu", tc.advance)
			}
			store.finalityTestHook = nil
			eng.setHook(nil)
			if t.Failed() {
				t.FailNow()
			}
			if !decided {
				t.Fatalf("SetFinalizedHeight(%d) never decided under commitMu", tc.advance)
			}
			if !errors.Is(rollbackErr, ErrBelowFinalizedHeight) {
				t.Fatalf("rollback after SetFinalizedHeight(%d) = %v, want ErrBelowFinalizedHeight", tc.advance, rollbackErr)
			}
			if n := commits.Load(); n != 0 {
				t.Fatalf("refused rollback committed %d batch(es)", n)
			}
			if err := m.verify(store); err != nil {
				t.Fatalf("refused rollback changed the frontier: %v", err)
			}
			if err := m.verifyFinalized(store, tc.advance); err != nil {
				t.Fatalf("watermark after refused rollback: %v", err)
			}
		})
	}
}

// TestVersionedStoreFinalityNoOpNeverBlocksOnCommitMu checks the lock-free
// paths: FinalizedHeight and non-advancing SetFinalizedHeight calls (duplicate
// or stale finality notifications) never reach commitMu, while any call that
// could advance waits for commitMu and is then applied only if its height is
// committed.
func TestVersionedStoreFinalityNoOpNeverBlocksOnCommitMu(t *testing.T) {
	t.Parallel()

	store, _ := newFinalityHookStore(t)
	m := newFinalityModel()
	m.addTo(t, store, 3)
	store.SetFinalizedHeight(2)

	locking := make(chan uint64, 8)
	store.finalityTestHook = func(stage finalityStage, h uint64) {
		if stage == finalityStageLocking {
			locking <- h
		}
	}

	store.commitMu.Lock() // stand-in for an in-flight Add/Pop/PopTo/Commit
	locked := true
	defer func() {
		if locked {
			store.commitMu.Unlock()
		}
	}()

	noop := make(chan uint64, 1)
	go func() {
		store.SetFinalizedHeight(2) // equal
		store.SetFinalizedHeight(1) // stale
		store.SetFinalizedHeight(0)
		noop <- store.FinalizedHeight()
	}()
	select {
	case got := <-noop:
		if got != 2 {
			t.Fatalf("FinalizedHeight = %d, want 2", got)
		}
	case <-time.After(finalityHangTimeout):
		t.Fatal("non-advancing SetFinalizedHeight / FinalizedHeight blocked on commitMu")
	}
	if n := len(locking); n != 0 {
		t.Fatalf("%d non-advancing SetFinalizedHeight call(s) left the lock-free fast path", n)
	}

	advanced := make(chan struct{})
	go func() {
		defer close(advanced)
		store.SetFinalizedHeight(3)
	}()
	select {
	case h := <-locking:
		if h != 3 {
			t.Fatalf("finalityStageLocking for height %d, want 3", h)
		}
	case <-advanced:
		t.Fatal("advancing SetFinalizedHeight(3) returned without taking commitMu")
	case <-time.After(finalityHangTimeout):
		t.Fatal("advancing SetFinalizedHeight(3) never reached commitMu")
	}
	// The advance is at commitMu.Lock, which this goroutine holds.
	select {
	case <-advanced:
		t.Fatal("advancing SetFinalizedHeight(3) completed while commitMu was held")
	default:
	}
	if got := store.FinalizedHeight(); got != 2 {
		t.Fatalf("FinalizedHeight = %d while the advance waits on commitMu, want 2", got)
	}

	locked = false
	store.commitMu.Unlock()
	if !awaitFinality(advanced) {
		t.Fatal("SetFinalizedHeight(3) never returned after commitMu was released")
	}
	if err := m.verifyFinalized(store, 3); err != nil {
		t.Fatal(err)
	}

	// Above the committed frontier: checked under commitMu, then ignored.
	store.SetFinalizedHeight(4)
	select {
	case h := <-locking:
		if h != 4 {
			t.Fatalf("finalityStageLocking for height %d, want 4", h)
		}
	default:
		t.Fatal("SetFinalizedHeight(4) above Height 3 skipped the commitMu check")
	}
	if err := m.verifyFinalized(store, 3); err != nil {
		t.Fatalf("SetFinalizedHeight(4) at height 3: %v", err)
	}
}

// TestVersionedStoreFinalityRollbackCommitRace hammers one writer (Pop, PopTo,
// Add, BatchCommitter.Commit, as a single chain-insert owner would) against
// concurrent finality advancers and lock-free readers. Run with -race. It
// checks that no rollback batch ever commits below the watermark in force at
// commit time, that refused rollbacks leave the store untouched, that the
// frontier always matches the single-writer model, that the watermark never
// regresses for any observer, and that it never exceeds the committed height:
// every observed FinalizedHeight resolves through HashAtHeight, including
// after advances computed from a frontier that a rollback has since removed.
func TestVersionedStoreFinalityRollbackCommitRace(t *testing.T) {
	t.Parallel()

	const (
		initialHeight = 32
		chainOps      = 600
		probeEvery    = 75
		finalizers    = 3
		readers       = 2
	)

	store, eng := newFinalityHookStore(t)
	m := newFinalityModel()
	m.addTo(t, store, initialHeight)

	// popTarget is target+1 while the writer's Pop/PopTo is in flight, else 0.
	var (
		popTarget      atomic.Uint64
		staleAbove     atomic.Int64
		violations     atomic.Int64
		violationMu    sync.Mutex
		firstViolation string
	)
	violate := func(msg string) {
		violations.Add(1)
		violationMu.Lock()
		if firstViolation == "" {
			firstViolation = msg
		}
		violationMu.Unlock()
	}
	eng.setHook(func() {
		tp := popTarget.Load()
		if tp == 0 {
			return
		}
		target := tp - 1
		// Widen the window between popToLocked's watermark check and this
		// commit so an unserialized advance would land here.
		for range 4 {
			runtime.Gosched()
		}
		if fin := store.FinalizedHeight(); fin > target {
			violate(fmt.Sprintf("rollback to %d committed with FinalizedHeight=%d", target, fin))
		}
	})
	defer eng.setHook(nil)

	// Set before any goroutine starts; runs under commitMu in whichever
	// goroutine called SetFinalizedHeight.
	store.finalityTestHook = func(stage finalityStage, h uint64) {
		if stage != finalityStageDecided {
			return
		}
		if !holdsCommitMu(store) {
			violate(fmt.Sprintf("SetFinalizedHeight(%d) decided without holding commitMu", h))
			return
		}
		if h > store.height {
			staleAbove.Add(1)
		}
		if fin := store.finalizedHeight.Load(); fin > store.height {
			violate(fmt.Sprintf("SetFinalizedHeight(%d) left FinalizedHeight=%d above Height=%d", h, fin, store.height))
		}
	}

	var (
		stop atomic.Bool
		wg   sync.WaitGroup
	)
	defer func() {
		stop.Store(true)
		wg.Wait()
	}()

	for i := range finalizers {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			var last uint64
			for !stop.Load() {
				// The lagged height is computed from a frontier snapshot that a
				// concurrent rollback may remove before the advance takes commitMu.
				h := store.Height()
				if lag := uint64(2 + rng.Intn(8)); h > lag {
					store.SetFinalizedHeight(h - lag)
				}
				if rng.Intn(4) == 0 {
					store.SetFinalizedHeight(uint64(rng.Intn(4))) // stale: no-op path
				}
				fin := store.FinalizedHeight()
				if fin < last {
					t.Errorf("finalizer observed FinalizedHeight regress %d -> %d", last, fin)
					return
				}
				last = fin
				runtime.Gosched()
			}
		}(int64(8300 + i))
	}

	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var last uint64
			for !stop.Load() {
				v := store.AcquireView()
				if v == nil {
					return
				}
				if v.Height > 0 {
					tip, ok, err := v.GetBytes([]byte("tip"))
					if err != nil || !ok || len(tip) != 16 || binary.BigEndian.Uint64(tip[:8]) != v.Height {
						t.Errorf("view at height %d has tip (%x, %v, %v)", v.Height, tip, ok, err)
						v.Release()
						return
					}
				}
				v.Release()
				fin := store.FinalizedHeight()
				if fin < last {
					t.Errorf("reader observed FinalizedHeight regress %d -> %d", last, fin)
					return
				}
				last = fin
				// A finalized height is always committed, so it always resolves.
				if _, err := store.HashAtHeight(fin); err != nil {
					t.Errorf("reader: HashAtHeight(FinalizedHeight=%d): %v", fin, err)
					return
				}
				runtime.Gosched()
			}
		}()
	}

	rng := rand.New(rand.NewSource(83210))
	gen := uint64(1)
	var pops, refused, probes int

	popTo := func(op int, target uint64, single bool) {
		before := store.Height()
		popTarget.Store(target + 1)
		var err error
		if single {
			err = store.Pop()
		} else {
			err = store.PopTo(target)
		}
		popTarget.Store(0)
		switch {
		case err == nil:
			pops++
			m.truncate(target)
		case errors.Is(err, ErrBelowFinalizedHeight):
			refused++
			if fin := store.FinalizedHeight(); fin <= target {
				t.Fatalf("op %d: rollback %d -> %d refused but FinalizedHeight=%d", op, before, target, fin)
			}
		default:
			t.Fatalf("op %d: rollback %d -> %d: %v", op, before, target, err)
		}
	}

	for op := range chainOps {
		h := m.height()
		r := rng.Intn(10)
		switch {
		case op > 0 && op%probeEvery == 0 && h >= 2:
			// Deterministic probes from the writer goroutine (as
			// MomentumPool.advanceFinalityLocked does under opMu): an advance
			// above the frontier is ignored, and one below it gates rollback.
			probes++
			store.SetFinalizedHeight(h + 1)
			if fin := store.FinalizedHeight(); fin > h {
				t.Fatalf("op %d: SetFinalizedHeight(%d) above Height %d set FinalizedHeight=%d", op, h+1, h, fin)
			}
			store.SetFinalizedHeight(h - 1)
			popTo(op, h-2, false)
			if err := m.verify(store); err != nil || store.Height() != h {
				t.Fatalf("op %d: probe rollback below FinalizedHeight=%d mutated store (height %d): %v", op, h-1, store.Height(), err)
			}
		case r < 4 && h > 0:
			k := min(uint64(1+rng.Intn(6)), h)
			popTo(op, h-k, k == 1 && rng.Intn(2) == 0)
		case r < 7:
			gen++
			for range 1 + rng.Intn(3) {
				nh, hash, p := m.push(gen, rng.Intn(4) == 0)
				if err := store.Add(nh, hash, p); err != nil {
					t.Fatalf("op %d: Add(%d): %v", op, nh, err)
				}
			}
		default:
			gen++
			bc, err := store.NewBatchCommitter()
			if err != nil {
				t.Fatalf("op %d: NewBatchCommitter: %v", op, err)
			}
			for range 1 + rng.Intn(4) {
				nh, hash, p := m.push(gen, rng.Intn(4) == 0)
				if err := bc.Stage(nh, hash, p); err != nil {
					bc.Abort()
					t.Fatalf("op %d: Stage(%d): %v", op, nh, err)
				}
			}
			if err := bc.Commit(); err != nil {
				t.Fatalf("op %d: BatchCommitter.Commit: %v", op, err)
			}
		}
		if err := m.verify(store); err != nil {
			t.Fatalf("op %d: %v", op, err)
		}
		// Only this goroutine moves the frontier, and the watermark never
		// exceeds it, so this read pair is stable.
		if fin := store.FinalizedHeight(); fin > m.height() {
			t.Fatalf("op %d: FinalizedHeight=%d above Height=%d", op, fin, m.height())
		}
		if n := violations.Load(); n > 0 {
			violationMu.Lock()
			msg := firstViolation
			violationMu.Unlock()
			t.Fatalf("op %d: %d finality violation(s); first: %s", op, n, msg)
		}
	}

	if pops == 0 || refused == 0 || probes == 0 {
		t.Fatalf("race not exercised: pops=%d refused=%d probes=%d", pops, refused, probes)
	}
	t.Logf("pops=%d refused=%d probes=%d stale-above-frontier advances=%d final height=%d finalized=%d",
		pops, refused, probes, staleAbove.Load(), store.Height(), store.FinalizedHeight())
}
