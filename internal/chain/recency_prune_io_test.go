package chain

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// heightByHashFaultReader fails reads of one momentum's PrefixHeightByHash
// entry while armed, modelling a transient storage read failure (Pebble I/O
// error, or a retired and closed snapshot as in LUP-200) during the
// IsCanonical step of an acknowledgement-recency Check.
type heightByHashFaultReader struct {
	base    storage.KVReader
	hash    types.Hash
	failErr error
	armed   atomic.Bool
}

func (r *heightByHashFaultReader) Get(key []byte) ([]byte, io.Closer, error) {
	if r.armed.Load() && len(key) == 1+types.HashSize && key[0] == PrefixHeightByHash && bytes.Equal(key[1:], r.hash[:]) {
		return nil, nil, r.failErr
	}
	return r.base.Get(key)
}

func (r *heightByHashFaultReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	return r.base.NewIter(lower, upper)
}

type deletionCountingListener struct {
	mu      sync.Mutex
	deleted map[types.Address][]types.Hash
}

func (l *deletionCountingListener) InsertAccountBlock(types.Address, *nom.AccountBlock) {}

func (l *deletionCountingListener) DeleteAccountBlock(addr types.Address, b *nom.AccountBlock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.deleted == nil {
		l.deleted = make(map[types.Address][]types.Hash)
	}
	l.deleted[addr] = append(l.deleted[addr], b.Hash)
}

func (l *deletionCountingListener) get(addr types.Address) []types.Hash {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]types.Hash(nil), l.deleted[addr]...)
}

func TestIsAcknowledgementRejection(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{ErrABMAMissing, true},
		{ErrABMAStale, true},
		{fmt.Errorf("wrapped: %w", ErrABMAMissing), true},
		{fmt.Errorf("wrapped: %w", ErrABMAStale), true},
		{storage.ErrClosed, false},
		{ErrHistoricalSporkStateUnavailable, false},
		{ErrCorruptEncoding, false},
		{errors.New("injected pebble I/O error"), false},
	} {
		if got := IsAcknowledgementRejection(tc.err); got != tc.want {
			t.Errorf("IsAcknowledgementRejection(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// TestAccountPoolPruneKeepsPendingBlocksOnStorageReadError pins LUP-200
// finding #4: a recency prune must only evict blocks the rule definitively
// rejects (non-canonical, too old, mismatched hash). A transient storage read
// error says nothing about the block, so the block and its pending
// descendants stay, matching go-zenon's accountPool.evictFailingAcknowledgements.
func TestAccountPoolPruneKeepsPendingBlocksOnStorageReadError(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	sporkIdx := NewSporkIndex(nil)
	timeIdx := NewTimestampIndex()

	// Commit 15 momentums with DP enforced at 8 and EmbeddedRefund enforced at
	// 12, so MinAcknowledgedHeight is 12 at the frontier.
	var moms []*nom.Momentum
	var prevM types.Hash
	for h := uint64(1); h <= 15; h++ {
		view := vs.AcquireView()
		ov := storage.NewFlatOverlay(view, nil, nil)
		ms := NewMomentumStoreOverlay(ov, nil, nil)
		if h == 2 {
			raw, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 8}.EncodeABI()
			k := NomSporkKey(types.DynamicPlasmaSpork)
			ov.Put(k[:], raw)
		}
		if h == 6 {
			raw, _ := SporkRecord{ID: types.EmbeddedRefundSpork, Name: "ref", Activated: true, EnforcementHeight: 12}.EncodeABI()
			k := NomSporkKey(types.EmbeddedRefundSpork)
			ov.Put(k[:], raw)
		}
		m := makeMomentum(h, 1000+h*10, prevM, ms.MomentumChangesHash())
		_ = ms.SetFrontier(m)
		view.Release()
		full := ms.FullChanges()
		if err := vs.Add(h, m.Hash, full); err != nil {
			t.Fatalf("commit momentum %d: %v", h, err)
		}
		_ = sporkIdx.ApplyPatch(h, full)
		_ = timeIdx.Append(h, m.TimestampUnix)
		moms = append(moms, m)
		prevM = m.Hash
	}

	alice := testUserAddr(1)
	bob := testUserAddr(2)
	carol := testUserAddr(3)
	faulted := moms[12] // height 13: canonical and recent, but unreadable while armed
	nonCanonMA := types.HashHeight{Hash: testHash(0xfe), Height: 13}

	for _, tc := range []struct {
		name     string
		injected error
	}{
		{name: "io-error", injected: errors.New("injected pebble I/O error")},
		{name: "closed-snapshot", injected: fmt.Errorf("retired frontier view: %w", storage.ErrClosed)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap := NewAccountPool(vs)
			ap.attachMomentumHelpers(sporkIdx, nil)
			rec := &deletionCountingListener{}
			ap.RegisterListener(rec)

			// Alice: a valid 3-block chain whose middle block acknowledges the
			// faulted momentum. Every block is admitted by the regular path.
			a1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[11].Identifier(), 21_000, 0, 21_000, 21_000, 1)
			a2 := makePricedSendBlock(alice, bob, 2, a1.Hash, faulted.Identifier(), 21_000, 0, 21_000, 21_000, 2)
			a3 := makePricedSendBlock(alice, bob, 3, a2.Hash, moms[13].Identifier(), 21_000, 0, 21_000, 21_000, 3)
			// Carol: c1 acknowledges the faulted momentum (kept), c2 acknowledges a
			// non-canonical momentum (definitive rejection: evicted), c3 is fresh
			// but descends from c2 (evicted with it).
			c1 := makePricedSendBlock(carol, bob, 1, types.ZeroHash, faulted.Identifier(), 21_000, 0, 21_000, 21_000, 4)
			c2 := makePricedSendBlock(carol, bob, 2, c1.Hash, nonCanonMA, 21_000, 0, 21_000, 21_000, 5)
			c3 := makePricedSendBlock(carol, bob, 3, c2.Hash, moms[14].Identifier(), 21_000, 0, 21_000, 21_000, 6)
			for _, b := range []*nom.AccountBlock{a1, a2, a3, c1} {
				if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b}, true, 1000, 1000); err != nil {
					t.Fatalf("add %s@%d: %v", b.Address, b.Height, err)
				}
			}
			if err := ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: c2}); err != nil {
				t.Fatalf("force-add carol 2: %v", err)
			}
			if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: c3}, true, 1000, 1000); err != nil {
				t.Fatalf("add carol 3: %v", err)
			}

			view := vs.AcquireView()
			defer view.Release()
			reader := &heightByHashFaultReader{base: view, hash: faulted.Hash, failErr: tc.injected}
			req, err := NewAcknowledgementRequirement(NewMomentumStoreReader(reader, nil, sporkIdx, timeIdx))
			if err != nil {
				t.Fatalf("NewAcknowledgementRequirement: %v", err)
			}
			if !req.Active() || req.MinAcknowledgedHeight() != 12 {
				t.Fatalf("requirement active=%v minAck=%d, want (true, 12)", req.Active(), req.MinAcknowledgedHeight())
			}
			reader.armed.Store(true)

			// Check surfaces the read failure as an indeterminate error, and a
			// non-canonical acknowledgement as a definitive rejection.
			if err := req.Check(a2); !errors.Is(err, tc.injected) || IsAcknowledgementRejection(err) {
				t.Fatalf("Check(a2) under read fault = %v, want indeterminate %v", err, tc.injected)
			}
			if err := req.Check(c2); !errors.Is(err, ErrABMAMissing) || !IsAcknowledgementRejection(err) {
				t.Fatalf("Check(c2) = %v, want definitive ErrABMAMissing", err)
			}

			kept, evicted := req.FilterUncommittedChain([]*nom.AccountBlock{a3, a1, a2})
			if len(evicted) != 0 || len(kept) != 3 || kept[0] != a1 || kept[1] != a2 || kept[2] != a3 {
				t.Fatalf("FilterUncommittedChain under read fault: kept=%d evicted=%d, want all 3 kept", len(kept), len(evicted))
			}

			if n := ap.PruneStaleUncommitted(req); n != 2 {
				t.Fatalf("PruneStaleUncommitted under read fault evicted %d, want 2 (c2, c3)", n)
			}
			assertPending(t, ap, alice, a1, a2, a3)
			assertPending(t, ap, carol, c1)
			if got := rec.get(alice); len(got) != 0 {
				t.Fatalf("alice deletion events = %d, want 0: a transient read error evicted a valid suffix", len(got))
			}
			if got := rec.get(carol); len(got) != 2 || got[0] != c2.Hash || got[1] != c3.Hash {
				t.Fatalf("carol deletion events = %v, want [c2 c3]", got)
			}

			// Once reads recover the same blocks pass: they were valid all along.
			reader.armed.Store(false)
			if n := ap.PruneStaleUncommitted(req); n != 0 {
				t.Fatalf("PruneStaleUncommitted after recovery evicted %d, want 0", n)
			}
			assertPending(t, ap, alice, a1, a2, a3)
			assertPending(t, ap, carol, c1)
		})
	}
}

func assertPending(t *testing.T, ap *AccountPool, addr types.Address, want ...*nom.AccountBlock) {
	t.Helper()
	got := ap.GetUncommittedAccountBlocksByAddress(addr)
	if len(got) != len(want) {
		t.Fatalf("%s pending blocks = %d, want %d", addr, len(got), len(want))
	}
	for i := range want {
		if got[i].Hash != want[i].Hash {
			t.Fatalf("%s pending block %d = %s, want %s", addr, i, got[i].Hash, want[i].Hash)
		}
	}
}
