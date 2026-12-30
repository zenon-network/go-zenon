package chain

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Timestamp index sentinel errors.
var (
	ErrTimestampNotMonotonic = errors.New("chain: momentum timestamp decreases below previous height")
	// ErrIndexOutOfSync reports that an in-memory index does not sit at the
	// exact canonical (Height, Hash) an operation was anchored to.
	ErrIndexOutOfSync = errors.New("chain: index not at the expected canonical frontier")
)

const maxTimestampRecentHashes = 512

type timestampHeightHash struct {
	height uint64
	hash   types.Hash
}

type timestampSnapshot struct {
	timestamps []uint64   // timestamps[0] == 0 sentinel; elements within len are immutable once published
	hash       types.Hash // frontier momentum hash at len(timestamps)-1 (ZeroHash when unknown)
}

// TimestampIndex maintains a flat noscan slice mapping momentum height h (1..H)
// to TimestampUnix, enabling lock-free O(log H) binary search for
// GetMomentumBeforeTime with atomic frontier (Height, Hash) verification
// (spec/02 §4.3, spec/04 §2.4).
//
// Lock rank: L6 (leaf). Readers are completely lock-free via atomic.Pointer.
type TimestampIndex struct {
	snap atomic.Pointer[timestampSnapshot]

	mu           sync.Mutex
	timestamps   []uint64 // timestamps[0] == 0 sentinel; timestamps[h] == Momentum(h).TimestampUnix
	hash         types.Hash
	recentHashes []timestampHeightHash
}

// NewTimestampIndex constructs an empty TimestampIndex.
func NewTimestampIndex() *TimestampIndex {
	ts := []uint64{0}
	idx := &TimestampIndex{
		timestamps: ts,
	}
	idx.snap.Store(&timestampSnapshot{timestamps: ts})
	return idx
}

// NewTimestampIndexWithCap constructs an empty TimestampIndex pre-sized for
// capHeights momentums.
func NewTimestampIndexWithCap(capHeights int) *TimestampIndex {
	if capHeights < 0 {
		capHeights = 0
	}
	ts := make([]uint64, 1, capHeights+1)
	idx := &TimestampIndex{
		timestamps: ts,
	}
	idx.snap.Store(&timestampSnapshot{timestamps: ts})
	return idx
}

// Height returns the highest momentum height currently indexed (0 when empty).
func (t *TimestampIndex) Height() uint64 {
	s := t.snap.Load()
	return uint64(len(s.timestamps) - 1)
}

// Identifier returns the frontier (Hash, Height) currently reflected by t.
// Hash may be ZeroHash if entries were appended via Append without hashes.
func (t *TimestampIndex) Identifier() types.HashHeight {
	s := t.snap.Load()
	return types.HashHeight{
		Hash:   s.hash,
		Height: uint64(len(s.timestamps) - 1),
	}
}

// TimestampAt returns the indexed TimestampUnix at momentum height h (1..Height).
func (t *TimestampIndex) TimestampAt(height uint64) (uint64, bool) {
	s := t.snap.Load()
	if height == 0 || height >= uint64(len(s.timestamps)) {
		return 0, false
	}
	return s.timestamps[height], true
}

// Append records tsUnix for the next contiguous momentum height (Height()+1).
// Rejects non-contiguous heights or timestamps strictly smaller than the
// preceding height (preserving the sorted binary-search invariant).
func (t *TimestampIndex) Append(height, tsUnix uint64) error {
	return t.AppendWithHash(height, tsUnix, types.ZeroHash)
}

// AppendWithHash records tsUnix and frontier hash for the next contiguous
// momentum height (Height()+1), publishing an atomic snapshot for lock-free
// frontier-verified GetMomentumBeforeTime lookups.
func (t *TimestampIndex) AppendWithHash(height, tsUnix uint64, hash types.Hash) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	expected := uint64(len(t.timestamps))
	if height != expected {
		return fmt.Errorf("%w: append height %d, want %d", ErrInvalidHeight, height, expected)
	}
	if height > 1 && tsUnix < t.timestamps[height-1] {
		return fmt.Errorf("%w: height %d ts=%d < prev ts=%d", ErrTimestampNotMonotonic, height, tsUnix, t.timestamps[height-1])
	}
	t.timestamps = append(t.timestamps, tsUnix)
	t.hash = hash
	t.recordRecentHashLocked(height, hash)
	t.snap.Store(&timestampSnapshot{
		timestamps: t.timestamps,
		hash:       hash,
	})
	return nil
}

func (t *TimestampIndex) recordRecentHashLocked(height uint64, hash types.Hash) {
	if hash == types.ZeroHash {
		return
	}
	t.recentHashes = append(t.recentHashes, timestampHeightHash{height: height, hash: hash})
	if len(t.recentHashes) > maxTimestampRecentHashes {
		excess := len(t.recentHashes) - maxTimestampRecentHashes
		copy(t.recentHashes, t.recentHashes[excess:])
		t.recentHashes = t.recentHashes[:maxTimestampRecentHashes]
	}
}

func (t *TimestampIndex) lookupHashLocked(height uint64) types.Hash {
	if height == 0 {
		return types.ZeroHash
	}
	for i := len(t.recentHashes) - 1; i >= 0; i-- {
		if t.recentHashes[i].height == height {
			return t.recentHashes[i].hash
		}
		if t.recentHashes[i].height < height {
			break
		}
	}
	return types.ZeroHash
}

// TruncateTo discards all indexed heights strictly greater than height.
// No-op when height >= Height().
func (t *TimestampIndex) TruncateTo(height uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()

	cur := uint64(len(t.timestamps) - 1)
	if height >= cur {
		return
	}
	t.truncateLocked(height)
}

// truncateLocked drops every height above height (< current height) and
// publishes the truncated snapshot. Caller holds t.mu.
func (t *TimestampIndex) truncateLocked(height uint64) {
	// Clip capacity to len so subsequent Append calls allocate a fresh backing
	// array and never overwrite elements still visible to old atomic snapshots.
	t.timestamps = t.timestamps[: height+1 : height+1]
	for len(t.recentHashes) > 0 && t.recentHashes[len(t.recentHashes)-1].height > height {
		t.recentHashes = t.recentHashes[:len(t.recentHashes)-1]
	}
	t.hash = t.lookupHashLocked(height)
	t.snap.Store(&timestampSnapshot{
		timestamps: t.timestamps,
		hash:       t.hash,
	})
}

// ResyncTo makes t reflect exactly frontier (Height, Hash) of the canonical
// store r. It truncates t when frontier is at or below its indexed height and
// the retained hash at frontier.Height is frontier.Hash. Otherwise (t is behind
// frontier, the hash at frontier.Height was evicted from the bounded history,
// or t diverged from r) it rebuilds t from r. It returns an error if r cannot
// be read or the rebuilt index still does not match frontier, so callers never
// report a successful resync on the wrong frontier.
func (t *TimestampIndex) ResyncTo(r storage.KVReader, frontier types.HashHeight) error {
	if frontier.Height == 0 {
		t.Reset()
		return nil
	}
	t.mu.Lock()
	cur := uint64(len(t.timestamps) - 1)
	if frontier.Height <= cur && frontier.Hash != types.ZeroHash {
		var hash types.Hash
		if frontier.Height == cur {
			hash = t.hash
		} else {
			hash = t.lookupHashLocked(frontier.Height)
		}
		if hash == frontier.Hash {
			if frontier.Height < cur {
				t.truncateLocked(frontier.Height)
			}
			t.mu.Unlock()
			return nil
		}
	}
	t.mu.Unlock()

	if err := t.RebuildFromReader(r, frontier.Height); err != nil {
		return err
	}
	if got := t.Identifier(); got != frontier {
		return fmt.Errorf("%w: timestamp index rebuilt at (%d,%s), want (%d,%s)",
			ErrIndexOutOfSync, got.Height, got.Hash, frontier.Height, frontier.Hash)
	}
	return nil
}

// TimestampStage accumulates contiguous momentum timestamps above a pinned
// base frontier without publishing them. Readers and t's bounded hash history
// are untouched until Publish, so discarding a stage (a rejected batch) leaves
// t exactly as it was.
type TimestampStage struct {
	idx    *TimestampIndex
	base   types.HashHeight
	lastTs uint64
	ts     []uint64
	hashes []types.Hash
}

// BeginStage opens a private stage on top of base. It fails with
// ErrIndexOutOfSync unless t currently reflects exactly base (Height, Hash).
func (t *TimestampIndex) BeginStage(base types.HashHeight) (*TimestampStage, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	cur := uint64(len(t.timestamps) - 1)
	if cur != base.Height || t.hash != base.Hash {
		return nil, fmt.Errorf("%w: timestamp index at (%d,%s), want base (%d,%s)",
			ErrIndexOutOfSync, cur, t.hash, base.Height, base.Hash)
	}
	return &TimestampStage{
		idx:    t,
		base:   base,
		lastTs: t.timestamps[cur],
	}, nil
}

// Append stages tsUnix and hash for the next contiguous height, with the same
// contiguity and monotonicity rules as TimestampIndex.AppendWithHash.
func (s *TimestampStage) Append(height, tsUnix uint64, hash types.Hash) error {
	expected := s.base.Height + uint64(len(s.ts)) + 1
	if height != expected {
		return fmt.Errorf("%w: append height %d, want %d", ErrInvalidHeight, height, expected)
	}
	if height > 1 && tsUnix < s.lastTs {
		return fmt.Errorf("%w: height %d ts=%d < prev ts=%d", ErrTimestampNotMonotonic, height, tsUnix, s.lastTs)
	}
	s.ts = append(s.ts, tsUnix)
	s.hashes = append(s.hashes, hash)
	s.lastTs = tsUnix
	return nil
}

// Publish appends every staged height to the index and publishes one atomic
// snapshot at the staged tip. It fails with ErrIndexOutOfSync (leaving the
// index unchanged) if the index moved off the stage's base after BeginStage.
func (s *TimestampStage) Publish() error {
	if len(s.ts) == 0 {
		return nil
	}
	t := s.idx
	t.mu.Lock()
	defer t.mu.Unlock()
	cur := uint64(len(t.timestamps) - 1)
	if cur != s.base.Height || t.hash != s.base.Hash {
		return fmt.Errorf("%w: timestamp index moved to (%d,%s) before publishing stage on (%d,%s)",
			ErrIndexOutOfSync, cur, t.hash, s.base.Height, s.base.Hash)
	}
	t.timestamps = append(t.timestamps, s.ts...)
	for i, h := range s.hashes {
		t.recordRecentHashLocked(s.base.Height+uint64(i)+1, h)
	}
	t.hash = s.hashes[len(s.hashes)-1]
	t.snap.Store(&timestampSnapshot{
		timestamps: t.timestamps,
		hash:       t.hash,
	})
	return nil
}

// Reset clears all indexed momentum timestamps back to height 0.
func (t *TimestampIndex) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	ts := []uint64{0}
	t.timestamps = ts
	t.hash = types.ZeroHash
	t.recentHashes = nil
	t.snap.Store(&timestampSnapshot{timestamps: ts})
}

// GetHeightBeforeTime performs O(log H) binary search to find the maximum
// momentum height h in [1 .. min(maxHeight, Height())] satisfying strictly
// timestamps[h] < targetUnix (NEVER <=; spec/04 §2.4, spec/09 §3.4).
// Returns (0, false) if no such height exists.
func (t *TimestampIndex) GetHeightBeforeTime(targetUnix uint64, maxHeight uint64) (uint64, bool) {
	s := t.snap.Load()
	return searchHeightBeforeTime(s.timestamps, targetUnix, maxHeight)
}

// GetHeightBeforeTimeForFrontier atomically loads t's snapshot, checks whether
// it matches frontier (Height, Hash) exactly, and performs O(log H) binary
// search in [1 .. min(frontier.Height, Height())] for timestamps[h] < targetUnix.
func (t *TimestampIndex) GetHeightBeforeTimeForFrontier(
	targetUnix uint64,
	frontier types.HashHeight,
) (height uint64, found bool, frontierMatched bool) {
	if t == nil || frontier.Height == 0 {
		return 0, false, false
	}
	s := t.snap.Load()
	cur := uint64(len(s.timestamps) - 1)
	matched := cur == frontier.Height && frontier.Hash != types.ZeroHash && s.hash == frontier.Hash
	h, ok := searchHeightBeforeTime(s.timestamps, targetUnix, frontier.Height)
	return h, ok, matched
}

func searchHeightBeforeTime(timestamps []uint64, targetUnix uint64, maxHeight uint64) (uint64, bool) {
	cur := uint64(len(timestamps) - 1)
	if cur == 0 || maxHeight == 0 {
		return 0, false
	}
	hi := maxHeight
	if hi > cur {
		hi = cur
	}

	lo := uint64(1)
	var best uint64
	for lo <= hi {
		mid := lo + (hi-lo)/2
		if timestamps[mid] < targetUnix {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best == 0 {
		return 0, false
	}
	return best, true
}

// RebuildFromReader populates t by scanning Momentums 1..frontierHeight from r.
// Each backing Get closer is released immediately on every iteration.
func (t *TimestampIndex) RebuildFromReader(r storage.KVReader, frontierHeight uint64) error {
	if r == nil {
		return storage.ErrClosed
	}
	rebuilt := make([]uint64, 1, frontierHeight+1)
	var recentStart uint64 = 1
	if frontierHeight > maxTimestampRecentHashes {
		recentStart = frontierHeight - maxTimestampRecentHashes + 1
	}
	var rebuiltHashes []timestampHeightHash
	if frontierHeight > 0 {
		capH := frontierHeight - recentStart + 1
		rebuiltHashes = make([]timestampHeightHash, 0, capH)
	}
	var frontierHash types.Hash

	var key [9]byte
	key[0] = PrefixEntryByHeight
	for h := uint64(1); h <= frontierHeight; h++ {
		binary.BigEndian.PutUint64(key[1:9], h)
		raw, closer, err := r.Get(key[:])
		if err != nil {
			if closer != nil {
				_ = closer.Close()
			}
			return fmt.Errorf("chain: rebuild timestamp index at height %d: %w", h, err)
		}
		m, decErr := nom.DeserializeMomentumProto(raw)
		closeErr := closer.Close()
		if decErr != nil {
			return fmt.Errorf("chain: decode momentum %d: %w", h, decErr)
		}
		if closeErr != nil {
			return closeErr
		}
		if h > 1 && m.TimestampUnix < rebuilt[h-1] {
			return fmt.Errorf("%w: height %d ts=%d < prev ts=%d", ErrTimestampNotMonotonic, h, m.TimestampUnix, rebuilt[h-1])
		}
		rebuilt = append(rebuilt, m.TimestampUnix)
		if h >= recentStart && m.Hash != types.ZeroHash {
			rebuiltHashes = append(rebuiltHashes, timestampHeightHash{height: h, hash: m.Hash})
		}
		if h == frontierHeight {
			frontierHash = m.Hash
		}
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	t.timestamps = rebuilt
	t.hash = frontierHash
	t.recentHashes = rebuiltHashes
	t.snap.Store(&timestampSnapshot{
		timestamps: rebuilt,
		hash:       frontierHash,
	})
	return nil
}
