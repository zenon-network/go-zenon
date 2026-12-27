package protocol

// Regression tests for #52 / LUP-189: blockCache byte accounting must charge
// the PublicKey and Signature payloads of the momentum, every AccountBlock and
// every DescendantBlock at any depth, walk descendants without recursion, and
// never wrap on overflow.

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func lup189Hash(n uint64) types.Hash {
	var h types.Hash
	h[0] = 0x52
	binary.BigEndian.PutUint64(h[24:32], n)
	return h
}

func lup189NodeID(n uint64) p2p.NodeID {
	var id p2p.NodeID
	id[0] = 0x52
	binary.BigEndian.PutUint64(id[56:64], n)
	return id
}

// lup189PayloadBytes independently sums len(Data)+len(PublicKey)+len(Signature)
// over the momentum and every account block at any depth (breadth-first,
// saturating).
func lup189PayloadBytes(dm *nom.DetailedMomentum) int64 {
	var total int64
	add := func(b ...[]byte) {
		for _, p := range b {
			total = addCacheBytes(total, int64(len(p)))
		}
	}
	if m := dm.Momentum; m != nil {
		add(m.Data, m.PublicKey, m.Signature)
	}
	queue := append([]*nom.AccountBlock(nil), dm.AccountBlocks...)
	for len(queue) > 0 {
		blk := queue[0]
		queue = queue[1:]
		if blk == nil {
			continue
		}
		add(blk.Data, blk.PublicKey, blk.Signature)
		queue = append(queue, blk.DescendantBlocks...)
	}
	return total
}

// lup189AssertCacheAccounting checks that blockCacheBytes equals the
// (saturating) sum of per-entry charges and that every charge equals the
// estimate of the cached momentum and covers all of its payload bytes.
func lup189AssertCacheAccounting(t *testing.T, d *Downloader) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := lup189CacheAccountingErrLocked(d); err != nil {
		t.Fatal(err)
	}
}

func lup189CacheAccountingErrLocked(d *Downloader) error {
	var sum int64
	for h, cb := range d.blockCache {
		if cb.dm == nil || cb.dm.Momentum == nil || cb.dm.Momentum.Hash != h {
			return fmt.Errorf("blockCache[%x] holds a mismatched momentum", h[:4])
		}
		if est := estimateDetailedMomentumBytes(cb.dm); cb.bytes != est {
			return fmt.Errorf("height %d charged %d bytes, estimate is %d", cb.height, cb.bytes, est)
		}
		if payload := lup189PayloadBytes(cb.dm); cb.bytes < payload {
			return fmt.Errorf("height %d charged %d bytes < %d payload bytes", cb.height, cb.bytes, payload)
		}
		sum = addCacheBytes(sum, cb.bytes)
	}
	if d.blockCacheBytes != sum {
		return fmt.Errorf("blockCacheBytes = %d, sum of %d cached charges = %d", d.blockCacheBytes, len(d.blockCache), sum)
	}
	return nil
}

// lup189Momentums builds n momentums at heights 2..n+1: height 1 is genesis,
// which sync never fetches and DeliverBlocks never takes from a reply
// (LUP-184). Every momentum, its one account block and that block's one
// descendant carry the same sig/pk slices (shared backing, so large payloads
// cost no extra test memory).
func lup189Momentums(n int, sig, pk []byte) []*nom.DetailedMomentum {
	out := make([]*nom.DetailedMomentum, n)
	for i := range out {
		height := uint64(i + 2)
		out[i] = &nom.DetailedMomentum{
			Momentum: &nom.Momentum{
				Height:    height,
				Hash:      lup189Hash(height),
				PublicKey: pk,
				Signature: sig,
			},
			AccountBlocks: []*nom.AccountBlock{{
				PublicKey: pk,
				Signature: sig,
				DescendantBlocks: []*nom.AccountBlock{{
					PublicKey: pk,
					Signature: sig,
				}},
			}},
		}
	}
	return out
}

// lup189SyncingDownloader returns a Downloader in an active session whose
// queue wants every momentum in dms. The momentums carry synthetic hashes, so
// the delivery check is off (trustDeliveries).
func lup189SyncingDownloader(dms []*nom.DetailedMomentum) *Downloader {
	d := NewDownloader(DownloaderConfig{})
	trustDeliveries(d)
	d.mu.Lock()
	d.syncing = true
	for _, dm := range dms {
		h := dm.Momentum.Hash
		if d.insertOrderedHashLocked(h, dm.Momentum.Height) {
			d.hashQueueSet[h] = dm.Momentum.Height
		}
	}
	d.mu.Unlock()
	return d
}

func TestLUP189_CacheByteOverheadsCoverStructSizes(t *testing.T) {
	size := func(v any) int64 { return int64(reflect.TypeOf(v).Size()) }
	perMomentum := size(nom.DetailedMomentum{}) + size(nom.Momentum{}) + size(types.Hash{}) + size(cachedBlock{})
	if perMomentum > detailedMomentumOverheadBytes {
		t.Fatalf("DetailedMomentum+Momentum+map key+cachedBlock = %d bytes > detailedMomentumOverheadBytes %d",
			perMomentum, detailedMomentumOverheadBytes)
	}
	if sz := size(nom.AccountBlock{}); sz > accountBlockOverheadBytes {
		t.Fatalf("AccountBlock = %d bytes > accountBlockOverheadBytes %d", sz, accountBlockOverheadBytes)
	}
	if sz := size((*nom.AccountBlock)(nil)); sz > blockPointerSlotBytes {
		t.Fatalf("*AccountBlock = %d bytes > blockPointerSlotBytes %d", sz, blockPointerSlotBytes)
	}
	if sz := size(types.AccountHeader{}); sz > momentumContentEntryBytes {
		t.Fatalf("AccountHeader = %d bytes > momentumContentEntryBytes %d", sz, momentumContentEntryBytes)
	}
}

func TestLUP189_EstimateNilAndEmptyBlocks(t *testing.T) {
	const (
		base = detailedMomentumOverheadBytes
		slot = blockPointerSlotBytes
		ab   = accountBlockOverheadBytes
	)
	var fixed nom.AccountBlock
	fixed.Hash = lup189Hash(1)
	fixed.PreviousHash = lup189Hash(2)
	fixed.ChangesHash = lup189Hash(3)
	fixed.FromBlockHash = lup189Hash(4)
	fixed.Amount[0] = math.MaxUint64
	fixed.Height = 9

	cases := []struct {
		name string
		dm   *nom.DetailedMomentum
		want int64
	}{
		{"nil", nil, 0},
		{"zero value", &nom.DetailedMomentum{}, base},
		{"empty momentum", &nom.DetailedMomentum{Momentum: &nom.Momentum{}}, base},
		{"empty non-nil slices", &nom.DetailedMomentum{
			Momentum: &nom.Momentum{
				Data:      []byte{},
				Content:   nom.MomentumContent{},
				PublicKey: []byte{},
				Signature: []byte{},
			},
			AccountBlocks: []*nom.AccountBlock{},
		}, base},
		{"fixed-size momentum fields are struct overhead", &nom.DetailedMomentum{Momentum: &nom.Momentum{
			Hash:            lup189Hash(1),
			PreviousHash:    lup189Hash(2),
			ChangesHash:     lup189Hash(3),
			Height:          7,
			NextFusionPrice: 1,
		}}, base},
		{"nil account blocks charge their slots", &nom.DetailedMomentum{
			AccountBlocks: []*nom.AccountBlock{nil, nil, nil},
		}, base + 3*slot},
		{"empty account block", &nom.DetailedMomentum{
			AccountBlocks: []*nom.AccountBlock{{}},
		}, base + slot + ab},
		{"fixed-size block fields are struct overhead", &nom.DetailedMomentum{
			AccountBlocks: []*nom.AccountBlock{&fixed},
		}, base + slot + ab},
		{"nil and empty descendants", &nom.DetailedMomentum{
			AccountBlocks: []*nom.AccountBlock{{
				DescendantBlocks: []*nom.AccountBlock{nil, {}, {DescendantBlocks: []*nom.AccountBlock{}}},
			}},
		}, base + slot + ab + 3*slot + 2*ab},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := estimateDetailedMomentumBytes(tc.dm); got != tc.want {
				t.Fatalf("estimate = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestLUP189_EstimateCountsMomentumSignatureAndPublicKey(t *testing.T) {
	const (
		sigLen     = 4 << 20
		pkLen      = 1 << 20
		dataLen    = 3
		contentLen = 2
	)
	m := &nom.Momentum{Data: make([]byte, dataLen), Content: make(nom.MomentumContent, contentLen)}
	dm := &nom.DetailedMomentum{Momentum: m}

	before := estimateDetailedMomentumBytes(dm)
	if want := detailedMomentumOverheadBytes + contentLen*momentumContentEntryBytes + dataLen; before != want {
		t.Fatalf("estimate without sig/pk = %d, want %d", before, want)
	}
	m.Signature = make([]byte, sigLen)
	if got := estimateDetailedMomentumBytes(dm); got-before != sigLen {
		t.Fatalf("4 MiB momentum Signature raised estimate by %d, want %d", got-before, sigLen)
	}
	m.PublicKey = make([]byte, pkLen)
	if got := estimateDetailedMomentumBytes(dm); got-before != sigLen+pkLen {
		t.Fatalf("Signature+PublicKey raised estimate by %d, want %d", got-before, sigLen+pkLen)
	}
}

// lup189Chain builds a single-path descendant chain of depth nodes. Node i
// carries Data/PublicKey/Signature of lengths i%7, i%5 and i%11 sliced from one
// shared buffer. It returns the root and the exact bytes the chain should cost,
// computed independently of the estimator.
func lup189Chain(depth int) (*nom.AccountBlock, int64) {
	pad := make([]byte, 16)
	nodes := make([]nom.AccountBlock, depth)
	var want int64
	for i := range nodes {
		n := &nodes[i]
		n.Data = pad[:i%7]
		n.PublicKey = pad[:i%5]
		n.Signature = pad[:i%11]
		want += blockPointerSlotBytes + accountBlockOverheadBytes + int64(i%7+i%5+i%11)
		if i > 0 {
			nodes[i-1].DescendantBlocks = []*nom.AccountBlock{n}
		}
	}
	return &nodes[0], want
}

func TestLUP189_EstimateCountsPayloadsAtEveryDescendantDepth(t *testing.T) {
	const (
		depth  = 4
		sigLen = 2 << 20
		pkLen  = 512 << 10
		data   = 1 << 10
	)
	for level := 0; level < depth; level++ {
		t.Run(fmt.Sprintf("level%d", level), func(t *testing.T) {
			nodes := make([]*nom.AccountBlock, depth)
			for i := range nodes {
				nodes[i] = &nom.AccountBlock{}
				if i > 0 {
					nodes[i-1].DescendantBlocks = []*nom.AccountBlock{nodes[i]}
				}
			}
			// A payload-free sibling at level 1 must not mask the deeper path.
			nodes[0].DescendantBlocks = []*nom.AccountBlock{nodes[1], {}}
			dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{}, AccountBlocks: []*nom.AccountBlock{nodes[0]}}

			before := estimateDetailedMomentumBytes(dm)
			if want := detailedMomentumOverheadBytes + (depth+1)*(blockPointerSlotBytes+accountBlockOverheadBytes); before != want {
				t.Fatalf("payload-free estimate = %d, want %d", before, want)
			}
			nodes[level].Signature = make([]byte, sigLen)
			nodes[level].PublicKey = make([]byte, pkLen)
			nodes[level].Data = make([]byte, data)
			if got := estimateDetailedMomentumBytes(dm); got-before != sigLen+pkLen+data {
				t.Fatalf("payload at depth %d raised estimate by %d, want %d", level, got-before, sigLen+pkLen+data)
			}
		})
	}
}

func TestLUP189_EstimateDeepAndWideDescendantTreesExactly(t *testing.T) {
	for _, depth := range []int{nom.MaxDescendantDepth, 5 * nom.MaxDescendantDepth} {
		t.Run(fmt.Sprintf("chain%d", depth), func(t *testing.T) {
			root, chainBytes := lup189Chain(depth)
			dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{}, AccountBlocks: []*nom.AccountBlock{root}}
			if got, want := estimateDetailedMomentumBytes(dm), detailedMomentumOverheadBytes+chainBytes; got != want {
				t.Fatalf("depth-%d chain estimate = %d, want %d", depth, got, want)
			}
		})
	}

	t.Run("wide", func(t *testing.T) {
		const (
			roots    = 3
			fanOut   = 3
			maxLevel = 6
		)
		pad := make([]byte, 32)
		want := detailedMomentumOverheadBytes
		nodes := 0
		newNode := func() *nom.AccountBlock {
			nodes++
			n := &nom.AccountBlock{
				Data:      pad[:nodes%13],
				PublicKey: pad[:nodes%32],
				Signature: pad[:nodes%29],
			}
			want += blockPointerSlotBytes + accountBlockOverheadBytes + int64(nodes%13+nodes%32+nodes%29)
			return n
		}
		type item struct {
			blk   *nom.AccountBlock
			level int
		}
		// Exact capacities keep len == cap; spare capacity has its own test.
		dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{}, AccountBlocks: make([]*nom.AccountBlock, 0, roots)}
		var queue []item
		for i := 0; i < roots; i++ {
			blk := newNode()
			dm.AccountBlocks = append(dm.AccountBlocks, blk)
			queue = append(queue, item{blk, 0})
		}
		for len(queue) > 0 {
			it := queue[0]
			queue = queue[1:]
			if it.level == maxLevel {
				continue
			}
			it.blk.DescendantBlocks = make([]*nom.AccountBlock, 0, fanOut)
			for c := 0; c < fanOut; c++ {
				child := newNode()
				it.blk.DescendantBlocks = append(it.blk.DescendantBlocks, child)
				queue = append(queue, item{child, it.level + 1})
			}
		}
		if wantNodes := roots * (1093); nodes != wantNodes { // 1093 = sum 3^0..3^6
			t.Fatalf("built %d nodes, want %d", nodes, wantNodes)
		}
		if got := estimateDetailedMomentumBytes(dm); got != want {
			t.Fatalf("wide tree estimate = %d, want %d", got, want)
		}
	})
}

func TestLUP189_EstimateChargesSpareCapacityOfGrownSlices(t *testing.T) {
	const (
		base  = detailedMomentumOverheadBytes
		slot  = blockPointerSlotBytes
		ab    = accountBlockOverheadBytes
		entry = momentumContentEntryBytes
	)

	t.Run("explicit capacity", func(t *testing.T) {
		desc := make([]*nom.AccountBlock, 1, 7)
		desc[0] = &nom.AccountBlock{}
		blocks := make([]*nom.AccountBlock, 2, 5)
		blocks[0] = &nom.AccountBlock{DescendantBlocks: desc}
		// A zero-length slice still pins its 4-slot backing array.
		blocks[1] = &nom.AccountBlock{DescendantBlocks: make([]*nom.AccountBlock, 0, 4)}
		dm := &nom.DetailedMomentum{
			Momentum:      &nom.Momentum{Content: make(nom.MomentumContent, 2, 9)},
			AccountBlocks: blocks,
		}
		want := base + 9*entry + 5*slot + // momentum, Content and AccountBlocks at cap
			ab + 7*slot + ab + // blocks[0], its DescendantBlocks at cap, desc[0]
			ab + 4*slot // blocks[1] and its empty-but-allocated DescendantBlocks
		if got := estimateDetailedMomentumBytes(dm); got != want {
			t.Fatalf("estimate = %d, want %d", got, want)
		}

		// Pointers parked past len are not live elements: their slots are
		// already charged, and they must not be walked.
		stale := &nom.AccountBlock{Signature: make([]byte, 1<<20), DescendantBlocks: []*nom.AccountBlock{{}}}
		blocks[:cap(blocks)][4] = stale
		desc[:cap(desc)][6] = stale
		if got := estimateDetailedMomentumBytes(dm); got != want {
			t.Fatalf("estimate with stale pointers past len = %d, want %d", got, want)
		}
	})

	t.Run("append-grown like the lazy decoders", func(t *testing.T) {
		const children = 5
		parent := &nom.AccountBlock{}
		dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{}}
		for i := 0; i < children; i++ {
			dm.Momentum.Content = append(dm.Momentum.Content, types.AccountHeader{})
			parent.DescendantBlocks = append(parent.DescendantBlocks, &nom.AccountBlock{})
		}
		dm.AccountBlocks = make([]*nom.AccountBlock, 0, 4)
		dm.AccountBlocks = append(dm.AccountBlocks, parent, nil, nil)
		spareContent := cap(dm.Momentum.Content) - len(dm.Momentum.Content)
		spareBlocks := cap(dm.AccountBlocks) - len(dm.AccountBlocks)
		spareDesc := cap(parent.DescendantBlocks) - len(parent.DescendantBlocks)
		if spareContent == 0 || spareBlocks == 0 || spareDesc == 0 {
			t.Fatalf("precondition: append left no spare capacity (content %d, blocks %d, descendants %d)",
				spareContent, spareBlocks, spareDesc)
		}
		grown := estimateDetailedMomentumBytes(dm)

		clipped := &nom.DetailedMomentum{
			Momentum:      &nom.Momentum{Content: slices.Clip(dm.Momentum.Content)},
			AccountBlocks: slices.Clip(slices.Clone(dm.AccountBlocks)),
		}
		clipped.AccountBlocks[0] = &nom.AccountBlock{DescendantBlocks: slices.Clip(parent.DescendantBlocks)}
		exact := estimateDetailedMomentumBytes(clipped)
		if want := base + children*entry + 3*slot + ab + children*(slot+ab); exact != want {
			t.Fatalf("clipped estimate = %d, want %d", exact, want)
		}
		wantSpare := int64(spareContent)*entry + int64(spareBlocks+spareDesc)*slot
		if grown-exact != wantSpare {
			t.Fatalf("spare capacity raised the estimate by %d, want %d", grown-exact, wantSpare)
		}
	})
}

// lup189EstimateSink keeps estimate calls in allocation probes from being
// optimised away.
var lup189EstimateSink int64

// TestLUP189_EstimateScratchIsBoundedByDepthNotWidth walks a million-wide
// level, at the root and below it. A walker that copies pending siblings onto
// its stack allocates at least width*8 bytes there; the per-level cursor stack
// allocates a few cursors.
func TestLUP189_EstimateScratchIsBoundedByDepthNotWidth(t *testing.T) {
	const (
		width = 1 << 20
		limit = 64 << 10 // far below the width*8 = 8 MiB a sibling copy needs
	)
	wide := make([]*nom.AccountBlock, width) // nil slots: charged, not walked
	wide[0] = &nom.AccountBlock{Data: make([]byte, 3)}
	wide[width-1] = &nom.AccountBlock{Signature: make([]byte, 7)}
	widePayload := int64(width)*blockPointerSlotBytes + 2*accountBlockOverheadBytes + 3 + 7

	cases := []struct {
		name string
		dm   *nom.DetailedMomentum
		want int64
	}{
		{"wide root level", &nom.DetailedMomentum{Momentum: &nom.Momentum{}, AccountBlocks: wide},
			detailedMomentumOverheadBytes + widePayload},
		{"wide descendant level", &nom.DetailedMomentum{
			Momentum:      &nom.Momentum{},
			AccountBlocks: []*nom.AccountBlock{{DescendantBlocks: wide}},
		}, detailedMomentumOverheadBytes + blockPointerSlotBytes + accountBlockOverheadBytes + widePayload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := estimateDetailedMomentumBytes(tc.dm); got != tc.want {
				t.Fatalf("estimate = %d, want %d", got, tc.want)
			}
			best := uint64(math.MaxUint64)
			for i := 0; i < 5; i++ {
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				lup189EstimateSink += estimateDetailedMomentumBytes(tc.dm)
				runtime.ReadMemStats(&after)
				best = min(best, after.TotalAlloc-before.TotalAlloc)
			}
			if best > limit {
				t.Fatalf("estimating a %d-wide level allocated %d bytes of scratch, want <= %d (O(depth), not O(width))",
					width, best, limit)
			}
		})
	}
}

const (
	lup189StackChildEnv = "LUP189_STACK_CHILD"
	lup189StackLimit    = 256 << 10
	lup189StackDepth    = 4 * nom.MaxDescendantDepth
)

// lup189RecursiveBlockBytes is the recursive walker the fix must not be. It is
// only the control that proves the stack-limit harness detects recursion.
func lup189RecursiveBlockBytes(blk *nom.AccountBlock) int64 {
	if blk == nil {
		return blockPointerSlotBytes
	}
	n := blockPointerSlotBytes + accountBlockOverheadBytes + int64(len(blk.Data)+len(blk.PublicKey)+len(blk.Signature))
	for _, c := range blk.DescendantBlocks {
		n += lup189RecursiveBlockBytes(c)
	}
	return n
}

// TestLUP189_EstimateIsIterativeUnderTinyStackLimit re-runs itself in a child
// process with debug.SetMaxStack(256 KiB) and walks a 40,000-deep descendant
// chain. A recursive walker needs megabytes of stack there and the runtime
// aborts it (verified by the control); the iterative estimator must return the
// exact total.
func TestLUP189_EstimateIsIterativeUnderTinyStackLimit(t *testing.T) {
	if mode := os.Getenv(lup189StackChildEnv); mode != "" {
		root, chainBytes := lup189Chain(lup189StackDepth)
		dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{}, AccountBlocks: []*nom.AccountBlock{root}}
		want := detailedMomentumOverheadBytes + chainBytes
		debug.SetMaxStack(lup189StackLimit)
		var got int64
		switch mode {
		case "iterative":
			got = estimateDetailedMomentumBytes(dm)
		case "recursive":
			got = detailedMomentumOverheadBytes + lup189RecursiveBlockBytes(root)
		default:
			t.Fatalf("unknown %s mode %q", lup189StackChildEnv, mode)
		}
		if got != want {
			t.Fatalf("%s estimate = %d, want %d", mode, got, want)
		}
		return
	}

	run := func(mode string) (string, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLUP189_EstimateIsIterativeUnderTinyStackLimit$", "-test.count=1")
		cmd.Env = append(os.Environ(), lup189StackChildEnv+"="+mode)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	out, err := run("recursive")
	if err == nil || !strings.Contains(out, "stack exceeds") {
		t.Fatalf("control: recursive walk of a %d-deep chain did not overflow a %d-byte stack (err=%v); harness cannot detect recursion:\n%s",
			lup189StackDepth, lup189StackLimit, err, out)
	}
	out, err = run("iterative")
	if err != nil {
		t.Fatalf("estimateDetailedMomentumBytes failed on a %d-deep chain under a %d-byte stack limit: %v\n%s",
			lup189StackDepth, lup189StackLimit, err, out)
	}
}

func TestLUP189_SaturatingArithmetic(t *testing.T) {
	addCases := []struct{ a, b, want int64 }{
		{7, 0, 7},
		{7, -3, 7},
		{7, 5, 12},
		{0, math.MaxInt64, math.MaxInt64},
		{math.MaxInt64 - 5, 5, math.MaxInt64},
		{math.MaxInt64 - 5, 6, math.MaxInt64},
		{math.MaxInt64 - 5, 1 << 40, math.MaxInt64},
		{math.MaxInt64, 1, math.MaxInt64},
		{math.MaxInt64, math.MaxInt64, math.MaxInt64},
	}
	for _, c := range addCases {
		if got := addCacheBytes(c.a, c.b); got != c.want {
			t.Errorf("addCacheBytes(%d, %d) = %d, want %d", c.a, c.b, got, c.want)
		}
	}

	type mulCase struct {
		n          int
		unit, want int64
	}
	mulCases := []mulCase{
		{0, 64, 0},
		{-1, 64, 0},
		{math.MinInt, 64, 0},
		{3, 0, 0},
		{3, -8, 0},
		{3, 64, 192},
		{math.MaxInt32, 2, 2 * math.MaxInt32},
		{math.MaxInt32, math.MaxInt64, math.MaxInt64},
		{math.MaxInt, 1, int64(math.MaxInt)},
		{math.MaxInt, math.MaxInt64, math.MaxInt64},
	}
	if strconv.IntSize == 64 {
		// Counts past math.MaxInt32 are built from an int64 variable, so the
		// int conversions are not constant expressions and this file still
		// compiles for 32-bit targets, where the branch never runs.
		limit := int64(math.MaxInt64 / 64)
		mulCases = append(mulCases,
			mulCase{int(limit), 64, limit * 64},
			mulCase{int(limit + 1), 64, math.MaxInt64},
		)
	}
	for _, c := range mulCases {
		if got := mulCacheBytes(c.n, c.unit); got != c.want {
			t.Errorf("mulCacheBytes(%d, %d) = %d, want %d", c.n, c.unit, got, c.want)
		}
	}

	// Estimator-shaped accumulation: once saturated, further terms keep it
	// pinned at math.MaxInt64 instead of wrapping negative.
	var total int64
	for i := 0; i < 4; i++ {
		total = addCacheBytes(total, mulCacheBytes(math.MaxInt32, math.MaxInt32))
		if total < 0 {
			t.Fatalf("accumulated total wrapped negative after %d terms: %d", i+1, total)
		}
	}
	if total != math.MaxInt64 {
		t.Fatalf("4 x MaxInt32^2 accumulated to %d, want saturation at math.MaxInt64", total)
	}
}

// lup189CacheSumErrLocked checks only that blockCacheBytes equals the
// saturating sum of the per-entry charges, for tests that seed charges which
// are not estimates.
func lup189CacheSumErrLocked(d *Downloader) error {
	var sum int64
	for _, cb := range d.blockCache {
		sum = addCacheBytes(sum, cb.bytes)
	}
	if d.blockCacheBytes < 0 || d.blockCacheBytes != sum {
		return fmt.Errorf("blockCacheBytes = %d, saturating sum of %d cached charges = %d", d.blockCacheBytes, len(d.blockCache), sum)
	}
	return nil
}

// TestLUP189_CacheBlockLockedReplacementReleasesPriorCharge replaces one cached
// entry repeatedly. Each replacement must release the prior charge before
// adding the new one, including when the running total is saturated.
func TestLUP189_CacheBlockLockedReplacementReleasesPriorCharge(t *testing.T) {
	d := NewDownloader(DownloaderConfig{})
	d.mu.Lock()
	defer d.mu.Unlock()

	entry := func(height uint64, bytes int64) cachedBlock {
		return cachedBlock{
			dm:     &nom.DetailedMomentum{Momentum: &nom.Momentum{Height: height, Hash: lup189Hash(height)}},
			height: height,
			bytes:  bytes,
		}
	}
	h, other := lup189Hash(1), lup189Hash(2)
	steps := []struct {
		name      string
		bytes     int64
		wantEntry int64
		wantTotal int64
	}{
		{"first insert", 1_000, 1_000, 1_300},
		{"same charge again", 1_000, 1_000, 1_300},
		{"shrink", 40, 40, 340},
		{"grow", 5_000, 5_000, 5_300},
		{"saturate", math.MaxInt64, math.MaxInt64, math.MaxInt64},
		{"replace saturated entry", 7, 7, 307},
		{"negative clamps to zero", -9, 0, 300},
	}
	d.cacheBlockLocked(other, entry(2, 300))
	for _, s := range steps {
		d.cacheBlockLocked(h, entry(1, s.bytes))
		if got := len(d.blockCache); got != 2 {
			t.Fatalf("%s: len(blockCache) = %d, want 2", s.name, got)
		}
		if got := d.blockCache[h].bytes; got != s.wantEntry {
			t.Fatalf("%s: entry charge = %d, want %d", s.name, got, s.wantEntry)
		}
		if d.blockCacheBytes != s.wantTotal {
			t.Fatalf("%s: blockCacheBytes = %d, want %d (replacement double-charged or leaked)", s.name, d.blockCacheBytes, s.wantTotal)
		}
		if err := lup189CacheSumErrLocked(d); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
	}
	if !d.uncacheBlockLocked(h) || d.blockCacheBytes != 300 {
		t.Fatalf("after uncaching the replaced entry blockCacheBytes = %d, want 300", d.blockCacheBytes)
	}
	if !d.uncacheBlockLocked(other) || d.blockCacheBytes != 0 || len(d.blockCache) != 0 {
		t.Fatalf("after uncaching everything blockCacheBytes=%d len=%d, want 0/0", d.blockCacheBytes, len(d.blockCache))
	}
}

// TestLUP189_NearMaxCachedBytesCannotWrapAdmission fills the cache to the
// head-of-line slot count with small valid momentums, seeds the charges of the
// highest heights so blockCacheBytes sits at or next to math.MaxInt64, then
// delivers small valid head-of-line momentums. The pre-fix check
// (cached+size > cap) wrapped negative there and admitted without evicting,
// and the pre-fix charge (cached += size) wrapped the total negative.
//
// Since LUP-185 the byte cap binds at any cache size and an arrival evicts the
// highest cached heights until the cap holds again. So the first arrival must
// lup189Deliver hands dms to DeliverBlocks as peer's reply to one GetBlocksMsg
// for exactly their hashes, recorded in flight as the scheduler would: a reply
// that answers no request is ignored (LUP-184).
func lup189Deliver(d *Downloader, peer p2p.NodeID, dms []*nom.DetailedMomentum) int {
	d.mu.Lock()
	req := &blockReq{peerID: peer, hashes: make([]types.Hash, len(dms)), sentAt: d.clock.Now()}
	for i, dm := range dms {
		req.hashes[i] = dm.Momentum.Hash
		d.pendingBlocks[dm.Momentum.Hash] = req
	}
	d.peerBlockReqs[peer] = append(d.peerBlockReqs[peer], req)
	d.mu.Unlock()
	return d.DeliverBlocks(peer, dms)
}

// evict every seeded entry, highest first, and nothing below them; later
// arrivals fit without evicting. blockCacheBytes must equal the saturating sum
// of the charges through every admission, eviction and release until only
// exact estimates remain.
func TestLUP189_NearMaxCachedBytesCannotWrapAdmission(t *testing.T) {
	cases := []struct {
		name string
		// seed returns the charges for the highest cached heights, highest
		// first, given the summed charge of every entry left unseeded.
		seed      func(others int64) []int64
		seedCount int
		wantTotal int64
	}{
		{"total one below MaxInt64", func(o int64) []int64 { return []int64{math.MaxInt64 - 1 - o} }, 1, math.MaxInt64 - 1},
		{"total saturated by one entry", func(int64) []int64 { return []int64{math.MaxInt64} }, 1, math.MaxInt64},
		{"total saturated by two entries", func(int64) []int64 {
			return []int64{math.MaxInt64/2 + 1, math.MaxInt64/2 + 1}
		}, 2, math.MaxInt64},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filler := make([]*nom.DetailedMomentum, HeadOfLinePrioritySlots)
			for i := range filler {
				height := uint64(1_000 + i)
				filler[i] = &nom.DetailedMomentum{Momentum: &nom.Momentum{Height: height, Hash: lup189Hash(height)}}
			}
			small := make([]*nom.DetailedMomentum, tc.seedCount)
			for i := range small {
				height := uint64(10 + i)
				small[i] = &nom.DetailedMomentum{Momentum: &nom.Momentum{Height: height, Hash: lup189Hash(height)}}
			}
			perEntry := estimateDetailedMomentumBytes(filler[0])

			d := lup189SyncingDownloader(append(append([]*nom.DetailedMomentum(nil), small...), filler...))
			peer := lup189NodeID(1)
			if added := lup189Deliver(d, peer, filler); added != len(filler) {
				t.Fatalf("filler admitted %d of %d", added, len(filler))
			}
			lup189AssertCacheAccounting(t, d)

			d.mu.Lock()
			others := int64(len(filler)-tc.seedCount) * perEntry
			for i, bytes := range tc.seed(others) {
				dm := filler[len(filler)-1-i]
				d.cacheBlockLocked(dm.Momentum.Hash, cachedBlock{dm: dm, height: dm.Momentum.Height, origin: peer, bytes: bytes})
			}
			seeded, err := d.blockCacheBytes, lup189CacheSumErrLocked(d)
			d.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if seeded != tc.wantTotal {
				t.Fatalf("seeded blockCacheBytes = %d, want %d", seeded, tc.wantTotal)
			}

			for i, dm := range small {
				if added := lup189Deliver(d, peer, []*nom.DetailedMomentum{dm}); added != 1 {
					t.Fatalf("small head-of-line momentum %d admitted %d, want 1", i, added)
				}
				d.mu.Lock()
				seededKept := 0
				for j := 0; j < tc.seedCount; j++ {
					if _, kept := d.blockCache[filler[len(filler)-1-j].Momentum.Hash]; kept {
						seededKept++
					}
				}
				_, nextKept := d.blockCache[filler[len(filler)-1-tc.seedCount].Momentum.Hash]
				n := len(d.blockCache)
				total := d.blockCacheBytes
				err := lup189CacheSumErrLocked(d)
				d.mu.Unlock()
				// The first arrival evicts the seedCount seeded entries and adds
				// itself; every later arrival only adds itself.
				wantLen := HeadOfLinePrioritySlots - tc.seedCount + i + 1
				if seededKept != 0 || !nextKept || n != wantLen || total > BlockCacheMaxBytes {
					t.Fatalf("arrival %d: seeded entries still cached=%d, next height kept=%v, len=%d, blockCacheBytes=%d (want 0, true, %d, <= %d): the near-max total wrapped the cap check",
						i, seededKept, nextKept, n, total, wantLen, BlockCacheMaxBytes)
				}
				if err != nil {
					t.Fatalf("arrival %d: %v", i, err)
				}
			}

			// Every seeded charge is gone: the total is the exact sum of real estimates.
			lup189AssertCacheAccounting(t, d)
			d.mu.Lock()
			got := d.blockCacheBytes
			d.mu.Unlock()
			if want := int64(HeadOfLinePrioritySlots) * perEntry; got != want {
				t.Fatalf("after evicting every seeded entry blockCacheBytes = %d, want %d", got, want)
			}
		})
	}
}

func TestLUP189_DeliverBlocksChargesSignaturePayloadsAgainstByteCap(t *testing.T) {
	const n = 1_024
	peer := lup189NodeID(1)
	deliverAscending := func(t *testing.T, d *Downloader, dms []*nom.DetailedMomentum) {
		t.Helper()
		for i := 0; i < len(dms); i += 64 {
			lup189Deliver(d, peer, dms[i:i+64])
			lup189AssertCacheAccounting(t, d)
		}
	}

	t.Run("control: small signatures all fit", func(t *testing.T) {
		dms := lup189Momentums(n, make([]byte, 64), make([]byte, 32))
		d := lup189SyncingDownloader(dms)
		deliverAscending(t, d, dms)
		d.mu.Lock()
		defer d.mu.Unlock()
		if len(d.blockCache) != n {
			t.Fatalf("cached %d of %d small momentums, want all", len(d.blockCache), n)
		}
	})

	t.Run("32 KiB signatures at three depths engage the cap", func(t *testing.T) {
		sig, pk := make([]byte, 32<<10), make([]byte, 32)
		dms := lup189Momentums(n, sig, pk)
		var total int64
		for _, dm := range dms {
			total += estimateDetailedMomentumBytes(dm)
		}
		if total <= BlockCacheMaxBytes {
			t.Fatalf("precondition: %d momentums cost %d bytes, need > %d", n, total, BlockCacheMaxBytes)
		}
		d := lup189SyncingDownloader(dms)
		deliverAscending(t, d, dms)

		d.mu.Lock()
		defer d.mu.Unlock()
		if len(d.blockCache) >= n {
			t.Fatalf("all %d momentums cached with blockCacheBytes=%d: signature/public-key bytes were not charged",
				n, d.blockCacheBytes)
		}
		if len(d.blockOrder) != n {
			t.Fatalf("blockOrder len = %d, want %d (rejected momentums must stay queued)", len(d.blockOrder), n)
		}
		for _, dm := range dms {
			h := dm.Momentum.Hash
			if _, cached := d.blockCache[h]; cached {
				continue
			}
			if _, queued := d.hashQueueSet[h]; !queued {
				t.Fatalf("height %d rejected by the byte cap and dropped from hashQueueSet", dm.Momentum.Height)
			}
			if _, pending := d.pendingBlocks[h]; pending {
				t.Fatalf("height %d rejected by the byte cap but left pending (would not re-fetch)", dm.Momentum.Height)
			}
		}
	})
}

func TestLUP189_EvictAndPopReleaseExactChargedBytes(t *testing.T) {
	const n = 1_024
	sig, pk := make([]byte, 32<<10), make([]byte, 32)
	dms := lup189Momentums(n, sig, pk)
	d := lup189SyncingDownloader(dms)
	peer := lup189NodeID(1)

	// Deliver newest-first so every arrival is lower than everything cached and
	// the byte cap must evict the highest cached height to admit it.
	for hi := n; hi > 0; hi -= 64 {
		chunk := make([]*nom.DetailedMomentum, 0, 64)
		for i := hi - 1; i >= hi-64; i-- {
			chunk = append(chunk, dms[i])
		}
		lup189Deliver(d, peer, chunk)
		lup189AssertCacheAccounting(t, d)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	cached := len(d.blockCache)
	if cached == 0 || cached >= n {
		t.Fatalf("cached %d of %d momentums; the byte cap should have forced evictions", cached, n)
	}
	for i, dm := range dms {
		_, ok := d.blockCache[dm.Momentum.Hash]
		if ok != (i < cached) {
			t.Fatalf("height %d cached=%v; eviction must keep exactly the lowest %d heights", dm.Momentum.Height, ok, cached)
		}
	}

	// Pop in import order, as the scheduler does: each release must return
	// exactly the bytes charged at admission, ending at zero.
	for i := 0; i < cached; i++ {
		h := dms[i].Momentum.Hash
		charged := d.blockCache[h].bytes
		before := d.blockCacheBytes
		if !d.uncacheBlockLocked(h) {
			t.Fatalf("height %d missing at pop", dms[i].Momentum.Height)
		}
		if released := before - d.blockCacheBytes; released != charged {
			t.Fatalf("pop of height %d released %d bytes, charged %d", dms[i].Momentum.Height, released, charged)
		}
		if err := lup189CacheAccountingErrLocked(d); err != nil {
			t.Fatal(err)
		}
	}
	if d.blockCacheBytes != 0 || len(d.blockCache) != 0 {
		t.Fatalf("after popping everything blockCacheBytes=%d len=%d, want 0/0", d.blockCacheBytes, len(d.blockCache))
	}
	if d.uncacheBlockLocked(dms[0].Momentum.Hash) {
		t.Fatal("second release of the same hash succeeded")
	}
}

type lup189Peer struct {
	id       p2p.NodeID
	head     types.Hash
	height   uint64
	onHashes func(from, count uint64)
	onBlocks func(hashes []types.Hash)
}

func (p *lup189Peer) ID() p2p.NodeID                          { return p.id }
func (p *lup189Peer) Head() (types.Hash, uint64)              { return p.head, p.height }
func (p *lup189Peer) RequestHashes(types.Hash, uint64) error  { return nil }
func (p *lup189Peer) Disconnect(p2p.DiscReason)               {}
func (p *lup189Peer) RequestBlocks(hashes []types.Hash) error { p.onBlocks(hashes); return nil }
func (p *lup189Peer) RequestHashesFromNumber(from, count uint64) error {
	p.onHashes(from, count)
	return nil
}

// TestLUP189_SyncSessionKeepsCacheBytesExactAcrossInsertEvictPop runs a real
// sync session over momentums carrying 32 KiB signatures at three depths. The
// first import is held until the byte cap binds, so the scheduler's own
// admission, eviction and drop paths run; every delivery and every popped
// import batch must leave blockCacheBytes equal to the sum of exact charges.
func TestLUP189_SyncSessionKeepsCacheBytesExactAcrossInsertEvictPop(t *testing.T) {
	const total = 2_048
	sig, pk := make([]byte, 32<<10), make([]byte, 32)

	genesis := lup189Hash(1 << 32)
	byHeight := make(map[uint64]*nom.DetailedMomentum, total)
	byHash := make(map[types.Hash]*nom.DetailedMomentum, total)
	prev := genesis
	var perMomentum int64
	for i, dm := range lup189Momentums(total, sig, pk) {
		height := uint64(i + 2)
		dm.Momentum.Height = height
		dm.Momentum.Hash = lup189Hash(height)
		dm.Momentum.PreviousHash = prev
		prev = dm.Momentum.Hash
		byHeight[height] = dm
		byHash[dm.Momentum.Hash] = dm
		perMomentum = estimateDetailedMomentumBytes(dm)
	}
	tip := prev

	var (
		headMu  sync.Mutex
		curH    uint64 = 1
		curHash        = genesis
		canon          = map[types.Hash]bool{genesis: true}

		checkMu    sync.Mutex
		firstErr   error
		capReached bool
		imports    int
	)
	recordErr := func(err error) {
		checkMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		checkMu.Unlock()
	}

	var d *Downloader
	d = NewDownloader(DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) {
			headMu.Lock()
			defer headMu.Unlock()
			return curHash, curH
		},
		HasMomentum: func(h types.Hash) bool {
			headMu.Lock()
			defer headMu.Unlock()
			return canon[h]
		},
		ImportBatch: func(ctx context.Context, _ BatchAttribution, batch []*nom.DetailedMomentum) (ReorgOutcome, error) {
			checkMu.Lock()
			imports++
			first := imports == 1
			checkMu.Unlock()
			if first {
				// Hold the first import until the next momentum no longer fits
				// under the byte cap. Without signature accounting the cache
				// never gets there.
				deadline := time.Now().Add(15 * time.Second)
				for {
					d.mu.Lock()
					binding := d.blockCacheBytes+perMomentum > BlockCacheMaxBytes
					d.mu.Unlock()
					if binding {
						checkMu.Lock()
						capReached = true
						checkMu.Unlock()
						break
					}
					if time.Now().After(deadline) || ctx.Err() != nil {
						break
					}
					time.Sleep(time.Millisecond)
				}
			}

			d.mu.Lock()
			err := lup189CacheAccountingErrLocked(d)
			for _, dm := range batch {
				if _, still := d.blockCache[dm.Momentum.Hash]; still && err == nil {
					err = fmt.Errorf("height %d handed to import but still cached", dm.Momentum.Height)
				}
			}
			d.mu.Unlock()
			if err != nil {
				recordErr(fmt.Errorf("at import: %w", err))
			}

			headMu.Lock()
			defer headMu.Unlock()
			for _, dm := range batch {
				if dm.Momentum.Height != curH+1 || dm.Momentum.PreviousHash != curHash {
					return ReorgOutcome{}, ErrBatchNonContiguous
				}
				curH = dm.Momentum.Height
				curHash = dm.Momentum.Hash
				canon[curHash] = true
			}
			return ReorgOutcome{Imported: len(batch), NewHeight: curH, NewHash: curHash}, nil
		},
	})

	trustDeliveries(d)

	origin := &lup189Peer{id: lup189NodeID(52), head: tip, height: total + 1}
	origin.onHashes = func(from, count uint64) {
		out := make([]types.Hash, 0, count)
		for i := uint64(0); i < count; i++ {
			if dm, ok := byHeight[from+i]; ok {
				out = append(out, dm.Momentum.Hash)
			}
		}
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		d.DeliverHashes(origin.id, out)
	}
	origin.onBlocks = func(hashes []types.Hash) {
		out := make([]*nom.DetailedMomentum, 0, len(hashes))
		for _, h := range hashes {
			if dm, ok := byHash[h]; ok {
				out = append(out, dm)
			}
		}
		d.DeliverBlocks(origin.id, out)
		d.mu.Lock()
		err := lup189CacheAccountingErrLocked(d)
		d.mu.Unlock()
		if err != nil {
			recordErr(fmt.Errorf("after delivery: %w", err))
		}
	}
	d.RegisterPeer(origin)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := d.SynchroniseWith(ctx, origin); err != nil {
		t.Fatalf("SynchroniseWith: %v", err)
	}

	checkMu.Lock()
	defer checkMu.Unlock()
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	if !capReached {
		t.Fatalf("blockCache never approached the %d-byte cap while import was held: signature bytes not charged", BlockCacheMaxBytes)
	}
	headMu.Lock()
	defer headMu.Unlock()
	if curH != total+1 {
		t.Fatalf("synced to height %d, want %d", curH, total+1)
	}
}
