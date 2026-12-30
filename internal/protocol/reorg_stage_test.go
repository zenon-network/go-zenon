package protocol

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// stageTestBlocks returns n chained blocks of size cache bytes at heights
// from, from+1, ...
func stageTestBlocks(t *testing.T, n int, from uint64, size int64) []readyBlock {
	t.Helper()
	var out []readyBlock
	for i := 0; i < n; i++ {
		h := cacheTestHash(500 + uint64(i))
		dm := cacheTestBlock(t, h, from+uint64(i), size)
		if i > 0 {
			dm.Momentum.PreviousHash = out[i-1].hash
		}
		out = append(out, readyBlock{hash: h, height: from + uint64(i), dm: dm, bytes: size})
	}
	return out
}

// LUP-185: a staged reorg candidate keeps at most ReorgStageMemBytes in RAM
// and spills the rest, reads it back intact and in order, and leaves no file
// or open descriptor behind.
func TestReorgStageSpillsBeyondMemCapAndReadsBack(t *testing.T) {
	dir := t.TempDir()
	s := newReorgStage(dir)
	blocks := stageTestBlocks(t, 10, 100, 7*mib)

	for i, rb := range blocks {
		if err := s.add(rb); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
		if s.memBytes > ReorgStageMemBytes {
			t.Fatalf("after %d blocks the stage holds %d bytes in RAM, cap %d", i+1, s.memBytes, ReorgStageMemBytes)
		}
	}
	if got, want := s.memBytes, 7*mib; got != want {
		t.Fatalf("stage holds %d bytes in RAM, want %d (one 7 MiB block)", got, want)
	}
	if names := dirNames(t, dir); len(names) != 1 {
		t.Fatalf("stage dir holds %v, want one spill file", names)
	}
	f := s.file
	// Each spilled block's RLP carries at least its Data: its size less the
	// 512 bytes of fixed overhead the estimate charges.
	if fi, err := f.Stat(); err != nil || fi.Size() < 9*(7*mib-512) {
		t.Fatalf("spill file size = %v (%v), want at least the 9 spilled blocks", fi.Size(), err)
	}

	got, err := s.take()
	if err != nil {
		t.Fatalf("take: %v", err)
	}
	if len(got) != len(blocks) {
		t.Fatalf("take returned %d blocks, want %d", len(got), len(blocks))
	}
	for i, rb := range got {
		want := blocks[i]
		if rb.hash != want.hash || rb.height != want.height || rb.bytes != want.bytes {
			t.Fatalf("block %d = %x@%d (%d bytes), want %x@%d (%d bytes)", i, rb.hash[:4], rb.height, rb.bytes, want.hash[:4], want.height, want.bytes)
		}
		m, wm := rb.dm.Momentum, want.dm.Momentum
		if m.Hash != wm.Hash || m.Height != wm.Height || m.PreviousHash != wm.PreviousHash || !bytes.Equal(m.Data, wm.Data) {
			t.Fatalf("block %d did not read back intact", i)
		}
	}
	if got[0].dm != blocks[0].dm || got[1].dm == blocks[1].dm {
		t.Fatal("expected block 0 held in RAM and block 1 read back from disk")
	}

	if err := s.reset(); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("reset left %v behind", names)
	}
	if _, err := f.Write([]byte{0}); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("spill file still open after reset: write err = %v", err)
	}
	if s.len() != 0 || s.memBytes != 0 || s.file != nil {
		t.Fatal("reset left blocks or a file in the stage")
	}
	if err := s.reset(); err != nil {
		t.Fatalf("second reset: %v", err)
	}
}

// LUP-184 x LUP-185: a staged block keeps the peer that delivered it whether
// it stays in RAM or is spilled and read back, so a reorg candidate that fails
// import is held against the peer whose bytes failed. Losing it would make
// BatchAttribution.DelivererAt fall back to the session origin.
func TestReorgStageKeepsDelivererAcrossSpill(t *testing.T) {
	dir := t.TempDir()
	s := newReorgStage(dir)
	origin, helperA, helperB := cacheTestNodeID(1), cacheTestNodeID(2), cacheTestNodeID(3)
	// The zero deliverer stands for "the session peer" and must stay zero.
	deliverers := []p2p.NodeID{origin, helperA, origin, helperB, {}, helperA}
	blocks := stageTestBlocks(t, len(deliverers), 100, 7*mib)
	for i := range blocks {
		blocks[i].deliverer = deliverers[i]
		if err := s.add(blocks[i]); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}
	if names := dirNames(t, dir); len(names) != 1 {
		t.Fatalf("stage dir holds %v, want one spill file", names)
	}
	for i, sb := range s.blocks {
		if spilled := sb.dm == nil; spilled != (i > 0) {
			t.Fatalf("block %d spilled = %v, want only block 0 held in RAM", i, spilled)
		}
		if sb.deliverer != deliverers[i] {
			t.Fatalf("staged block %d deliverer = %s, want %s", i, sb.deliverer.ShortHex(), deliverers[i].ShortHex())
		}
	}

	got, err := s.take()
	if err != nil {
		t.Fatalf("take: %v", err)
	}
	if len(got) != len(blocks) {
		t.Fatalf("take returned %d blocks, want %d", len(got), len(blocks))
	}
	attr := BatchAttribution{Session: origin, Deliverers: make([]p2p.NodeID, len(got))}
	for i, rb := range got {
		if rb.hash != blocks[i].hash || rb.dm == nil || rb.dm.Momentum.Hash != blocks[i].hash {
			t.Fatalf("block %d did not read back in order", i)
		}
		if readBack := rb.dm != blocks[i].dm; readBack != (i > 0) {
			t.Fatalf("block %d read back from disk = %v, want only block 0 served from RAM", i, readBack)
		}
		if rb.deliverer != deliverers[i] {
			t.Fatalf("block %d came back attributed to %s, want its deliverer %s", i, rb.deliverer.ShortHex(), deliverers[i].ShortHex())
		}
		attr.Deliverers[i] = rb.deliverer
	}
	// What SynchroniseWith builds from the taken blocks blames each momentum's
	// own deliverer; only the block nobody is recorded for falls to the session.
	for i, want := range []p2p.NodeID{origin, helperA, origin, helperB, origin, helperA} {
		if got := attr.DelivererAt(i); got != want {
			t.Fatalf("DelivererAt(%d) = %s, want %s", i, got.ShortHex(), want.ShortHex())
		}
	}

	if err := s.reset(); err != nil {
		t.Fatalf("reset: %v", err)
	}
	for i, sb := range s.blocks[:cap(s.blocks)] {
		if !sb.deliverer.IsZero() || sb.dm != nil {
			t.Fatalf("reset left block %d's deliverer or momentum in the stage", i)
		}
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("reset left %v behind", names)
	}
}

func TestReorgStageResetWithoutTakeRemovesSpill(t *testing.T) {
	dir := t.TempDir()
	s := newReorgStage(dir)
	for _, rb := range stageTestBlocks(t, 3, 100, 6*mib) {
		if err := s.add(rb); err != nil {
			t.Fatalf("add: %v", err)
		}
	}
	if names := dirNames(t, dir); len(names) != 1 {
		t.Fatalf("stage dir holds %v, want one spill file", names)
	}
	if err := s.reset(); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("reset left %v behind", names)
	}

	// The stage is reusable after a reset, with a fresh file.
	for _, rb := range stageTestBlocks(t, 2, 200, 6*mib) {
		if err := s.add(rb); err != nil {
			t.Fatalf("add after reset: %v", err)
		}
	}
	got, err := s.take()
	if err != nil || len(got) != 2 || got[1].height != 201 {
		t.Fatalf("take after reset = %d blocks, %v", len(got), err)
	}
	if err := s.reset(); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("reset left %v behind", names)
	}
}

func TestReorgStageRejectsCorruptSpill(t *testing.T) {
	dir := t.TempDir()
	s := newReorgStage(dir)
	for _, rb := range stageTestBlocks(t, 3, 100, 6*mib) {
		if err := s.add(rb); err != nil {
			t.Fatalf("add: %v", err)
		}
	}
	if _, err := s.file.WriteAt(bytes.Repeat([]byte{0xff}, 64), s.blocks[1].off); err != nil {
		t.Fatalf("corrupt spill: %v", err)
	}
	if _, err := s.take(); err == nil {
		t.Fatal("take accepted a corrupt spill")
	}
	if err := s.reset(); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("reset left %v behind", names)
	}
}

func TestReorgStageSurfacesSpillFailure(t *testing.T) {
	s := newReorgStage(filepath.Join(t.TempDir(), "missing"))
	blocks := stageTestBlocks(t, 2, 100, 6*mib)
	if err := s.add(blocks[0]); err != nil {
		t.Fatalf("add in RAM: %v", err)
	}
	if err := s.add(blocks[1]); err == nil {
		t.Fatal("spilling into a missing directory succeeded")
	}
	if err := s.reset(); err != nil {
		t.Fatalf("reset: %v", err)
	}
}

// Start removes stage files a crashed run left in SpillDir, and nothing else.
func TestDownloaderStartRemovesStaleStageFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"zenon-reorg-stage-123.rlp", "zenon-reorg-stage-9.rlp", "keep.rlp", "zenon-reorg-stage-1.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := NewDownloader(DownloaderConfig{Clock: common.NewMockClock(time.Unix(1_700_000_000, 0).UTC()), SpillDir: dir})
	d.Start(t.Context())
	d.Stop()
	if got, want := dirNames(t, dir), []string{"keep.rlp", "zenon-reorg-stage-1.txt"}; !slices.Equal(got, want) {
		t.Fatalf("SpillDir holds %v after Start, want %v", got, want)
	}
}

// LUP-189 lets a block's size estimate saturate at math.MaxInt64. Such a block
// must spill: memBytes + MaxInt64 must not wrap into keeping it in RAM.
func TestReorgStageSpillsSaturatedSizeBlock(t *testing.T) {
	s := newReorgStage(t.TempDir())
	blocks := stageTestBlocks(t, 3, 100, 1*mib)
	blocks[1].bytes = math.MaxInt64
	for i, rb := range blocks {
		if err := s.add(rb); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}
	if got, want := s.memBytes, 2*mib; got != want {
		t.Fatalf("stage holds %d bytes in RAM, want %d (blocks 0 and 2)", got, want)
	}
	if s.blocks[0].dm == nil || s.blocks[1].dm != nil || s.blocks[2].dm == nil {
		t.Fatal("expected only the saturated block spilled")
	}
	got, err := s.take()
	if err != nil {
		t.Fatalf("take: %v", err)
	}
	if len(got) != len(blocks) {
		t.Fatalf("take returned %d blocks, want %d", len(got), len(blocks))
	}
	for i, rb := range got {
		if rb.hash != blocks[i].hash || rb.dm == nil || rb.dm.Momentum.Hash != blocks[i].hash {
			t.Fatalf("block %d did not read back in order", i)
		}
	}
	if err := s.reset(); err != nil {
		t.Fatalf("reset: %v", err)
	}
}
