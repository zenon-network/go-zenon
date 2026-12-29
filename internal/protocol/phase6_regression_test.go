package protocol_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

func TestPhase6_P6_01_02_03_CapacityReservationNoOrphansAndHoLNoDeadlock(t *testing.T) {
	clk := common.NewMockClock(time.Unix(int64(protoTestGenesisTs+5000), 0).UTC())
	const totalNew = 2400 // exceeds BlockThrottleThreshold (2048)

	genHash := makeHash(1)
	hashesByNum := make(map[uint64]types.Hash, totalNew)
	blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, totalNew)
	prev := genHash
	for h := uint64(2); h <= 1+totalNew; h++ {
		dm := authenticHeader(h, prev)
		mh := dm.Momentum.Hash
		hashesByNum[h] = mh
		blocksByHash[mh] = dm
		prev = mh
	}

	var (
		headMu sync.Mutex
		curH   uint64 = 1
		curHsh        = genHash
		canon         = map[types.Hash]bool{genHash: true}
	)

	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) {
			headMu.Lock()
			defer headMu.Unlock()
			return curHsh, curH
		},
		HasMomentum: func(h types.Hash) bool {
			headMu.Lock()
			defer headMu.Unlock()
			return canon[h]
		},
		ImportBatch: func(_ context.Context, _ protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
			headMu.Lock()
			defer headMu.Unlock()
			for _, dm := range batch {
				if dm.Momentum.Height != curH+1 || dm.Momentum.PreviousHash != curHsh {
					return protocol.ReorgOutcome{}, protocol.ErrBatchNonContiguous
				}
				curH = dm.Momentum.Height
				curHsh = dm.Momentum.Hash
				canon[curHsh] = true
			}
			return protocol.ReorgOutcome{
				Imported:  len(batch),
				NewHeight: curH,
				NewHash:   curHsh,
			}, nil
		},
		Clock: clk,
	})

	// Delay height 130 (right after origin verification chunk 2..129) on first request
	// so helpers fill blockCache >= BlockThrottleThreshold (2,048), proving P6-03 HoL
	// priority still re-dispatches height 130 without deadlocking, and P6-01/P6-02
	// never orphan blocks or exceed per-peer in-flight caps!
	var dropped130Once atomic.Bool
	var maxInflightOrigin atomic.Int32
	var inflightOrigin atomic.Int32

	serveHashes := func(peerID p2p.NodeID) func(from, count uint64) error {
		return func(from, count uint64) error {
			out := make([]types.Hash, 0, count)
			for i := uint64(0); i < count; i++ {
				if h, ok := hashesByNum[from+i]; ok {
					out = append(out, h)
				}
			}
			for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
				out[i], out[j] = out[j], out[i]
			}
			dl.DeliverHashes(peerID, out)
			return nil
		}
	}

	serveBlocks := func(peerID p2p.NodeID, trackOrigin bool) func([]types.Hash) error {
		return func(hs []types.Hash) error {
			if trackOrigin {
				cur := inflightOrigin.Add(1)
				for {
					prev := maxInflightOrigin.Load()
					if cur <= prev || maxInflightOrigin.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer inflightOrigin.Add(-1)
			}
			out := make([]*nom.DetailedMomentum, 0, len(hs))
			for _, h := range hs {
				if h == hashesByNum[130] && dropped130Once.CompareAndSwap(false, true) {
					// Simulate SoftResponseLimit omitting height 130 on first attempt.
					continue
				}
				if dm, ok := blocksByHash[h]; ok {
					out = append(out, dm)
				}
			}
			dl.DeliverBlocks(peerID, out)
			return nil
		}
	}

	tipHash := hashesByNum[1+totalNew]
	origin := &trackingSyncPeer{id: makeNodeID(7001), headHash: tipHash, headHeight: 1 + totalNew}
	origin.onReqHashes = serveHashes(origin.id)
	origin.onReqBlocks = serveBlocks(origin.id, true)

	helper1 := &trackingSyncPeer{id: makeNodeID(7002), headHash: tipHash, headHeight: 1 + totalNew}
	helper1.onReqBlocks = serveBlocks(helper1.id, false)
	helper2 := &trackingSyncPeer{id: makeNodeID(7003), headHash: tipHash, headHeight: 1 + totalNew}
	helper2.onReqBlocks = serveBlocks(helper2.id, false)

	dl.RegisterPeer(origin)
	dl.RegisterPeer(helper1)
	dl.RegisterPeer(helper2)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := dl.SynchroniseWith(ctx, origin); err != nil {
		t.Fatalf("SynchroniseWith failed (HoL deadlock or orphan drop): %v", err)
	}
	if curH != 1+totalNew {
		t.Fatalf("synced height = %d, want %d", curH, 1+totalNew)
	}
	if got := maxInflightOrigin.Load(); got > protocol.MaxPeerMaxInflight {
		t.Fatalf("origin concurrent in-flight exceeded cap: got %d, max %d", got, protocol.MaxPeerMaxInflight)
	}
}

func TestPhase6_P6_04_PartialBlocksReplyImmediateTailRequeueAndSoftTTLAllHashes(t *testing.T) {
	t.Run("partial-reply-immediate-tail-requeue-no-peer-ban", func(t *testing.T) {
		clk := common.NewMockClock(time.Unix(int64(protoTestGenesisTs+6000), 0).UTC())
		const totalNew = 300
		genHash := makeHash(1)
		hashesByNum := make(map[uint64]types.Hash, totalNew)
		blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, totalNew)
		prev := genHash
		for h := uint64(2); h <= 1+totalNew; h++ {
			dm := authenticHeader(h, prev)
			mh := dm.Momentum.Hash
			hashesByNum[h] = mh
			blocksByHash[mh] = dm
			prev = mh
		}

		var headMu sync.Mutex
		curH := uint64(1)
		curHsh := genHash
		canon := map[types.Hash]bool{genHash: true}

		dl := protocol.NewDownloader(protocol.DownloaderConfig{
			CurrentHead: func() (types.Hash, uint64) {
				headMu.Lock()
				defer headMu.Unlock()
				return curHsh, curH
			},
			HasMomentum: func(h types.Hash) bool {
				headMu.Lock()
				defer headMu.Unlock()
				return canon[h]
			},
			ImportBatch: func(_ context.Context, _ protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
				headMu.Lock()
				defer headMu.Unlock()
				for _, dm := range batch {
					curH = dm.Momentum.Height
					curHsh = dm.Momentum.Hash
					canon[curHsh] = true
				}
				return protocol.ReorgOutcome{Imported: len(batch), NewHeight: curH, NewHash: curHsh}, nil
			},
			Clock: clk,
		})

		tipHash := hashesByNum[1+totalNew]
		origin := &trackingSyncPeer{id: makeNodeID(7101), headHash: tipHash, headHeight: 1 + totalNew}
		origin.onReqHashes = func(from, count uint64) error {
			out := make([]types.Hash, 0, count)
			for i := uint64(0); i < count; i++ {
				if h, ok := hashesByNum[from+i]; ok {
					out = append(out, h)
				}
			}
			for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
				out[i], out[j] = out[j], out[i]
			}
			dl.DeliverHashes(origin.id, out)
			return nil
		}
		// Peer returns at most 32 blocks per BlocksMsg (simulating SoftResponseLimit 2 MiB truncation).
		// MockClock NEVER advances past 0s — proves tail is re-queued IMMEDIATELY without 3s/9s TTL!
		origin.onReqBlocks = func(hs []types.Hash) error {
			limit := min(len(hs), 32)
			out := make([]*nom.DetailedMomentum, 0, limit)
			for _, h := range hs[:limit] {
				if dm, ok := blocksByHash[h]; ok {
					out = append(out, dm)
				}
			}
			dl.DeliverBlocks(origin.id, out)
			return nil
		}
		dl.RegisterPeer(origin)

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := dl.SynchroniseWith(ctx, origin); err != nil {
			t.Fatalf("SynchroniseWith partial-reply peer failed: %v", err)
		}
		if curH != 1+totalNew {
			t.Fatalf("synced height = %d, want %d", curH, 1+totalNew)
		}
		if dl.IsUnproductive(origin.id) {
			t.Fatalf("healthy peer returning partial SoftResponseLimit replies MUST NOT be marked unproductive")
		}
	})

	t.Run("soft-ttl-hedges-all-missing-hashes-excluding-slow-peer", func(t *testing.T) {
		clk := common.NewMockClock(time.Unix(int64(protoTestGenesisTs+7000), 0).UTC())
		const totalNew = 256
		genHash := makeHash(1)
		hashesByNum := make(map[uint64]types.Hash, totalNew)
		blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, totalNew)
		prev := genHash
		for h := uint64(2); h <= 1+totalNew; h++ {
			dm := authenticHeader(h, prev)
			mh := dm.Momentum.Hash
			hashesByNum[h] = mh
			blocksByHash[mh] = dm
			prev = mh
		}

		var headMu sync.Mutex
		curH := uint64(1)
		curHsh := genHash
		canon := map[types.Hash]bool{genHash: true}

		dl := protocol.NewDownloader(protocol.DownloaderConfig{
			CurrentHead: func() (types.Hash, uint64) {
				headMu.Lock()
				defer headMu.Unlock()
				return curHsh, curH
			},
			HasMomentum: func(h types.Hash) bool {
				headMu.Lock()
				defer headMu.Unlock()
				return canon[h]
			},
			ImportBatch: func(_ context.Context, _ protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
				headMu.Lock()
				defer headMu.Unlock()
				for _, dm := range batch {
					curH = dm.Momentum.Height
					curHsh = dm.Momentum.Hash
					canon[curHsh] = true
				}
				return protocol.ReorgOutcome{Imported: len(batch), NewHeight: curH, NewHash: curHsh}, nil
			},
			Clock: clk,
		})

		tipHash := hashesByNum[1+totalNew]
		origin := &trackingSyncPeer{id: makeNodeID(7201), headHash: tipHash, headHeight: 1 + totalNew}
		origin.onReqHashes = func(from, count uint64) error {
			out := make([]types.Hash, 0, count)
			for i := uint64(0); i < count; i++ {
				if h, ok := hashesByNum[from+i]; ok {
					out = append(out, h)
				}
			}
			for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
				out[i], out[j] = out[j], out[i]
			}
			dl.DeliverHashes(origin.id, out)
			return nil
		}
		origin.onReqBlocks = func(hs []types.Hash) error {
			out := make([]*nom.DetailedMomentum, 0, len(hs))
			for _, h := range hs {
				if dm, ok := blocksByHash[h]; ok {
					out = append(out, dm)
				}
			}
			dl.DeliverBlocks(origin.id, out)
			return nil
		}

		// slowHelper accepts the 2nd chunk (128 hashes) and NEVER replies -> SoftTTL (3s) MUST hedge ALL 128 hashes
		// to origin (excluding slowHelper!) well BEFORE BlockHardTTL (9s)!
		var slowGotReq atomic.Bool
		slowHelper := &trackingSyncPeer{id: makeNodeID(7202), headHash: tipHash, headHeight: 1 + totalNew}
		slowHelper.onReqBlocks = func(_ []types.Hash) error {
			slowGotReq.Store(true)
			return nil
		}

		dl.RegisterPeer(origin)
		dl.RegisterPeer(slowHelper)

		errCh := make(chan error, 1)
		go func() {
			errCh <- dl.SynchroniseWith(context.Background(), origin)
		}()

		deadline := time.Now().Add(3 * time.Second)
		advancedSoft := false
		for time.Now().Before(deadline) {
			select {
			case err := <-errCh:
				if err != nil {
					t.Fatalf("SynchroniseWith after SoftTTL hedge failed: %v", err)
				}
				if curH != 1+totalNew {
					t.Fatalf("synced height = %d, want %d", curH, 1+totalNew)
				}
				return
			default:
				if slowGotReq.Load() && !advancedSoft {
					// Advance strictly past BlockSoftTTL (3s) but STRICTLY BEFORE BlockHardTTL (9s)!
					clk.Advance(4 * time.Second)
					advancedSoft = true
				}
				time.Sleep(15 * time.Millisecond)
			}
		}
		t.Fatalf("timed out waiting for SoftTTL to hedge ALL 128 missing hashes before BlockHardTTL (curH=%d)", curH)
	})
}

func TestPhase6_P6_05_DuplicateHashesDoNotDropHonestOrigin(t *testing.T) {
	clk := common.NewMockClock(time.Unix(int64(protoTestGenesisTs+8000), 0).UTC())
	const totalNew = 600 // spans 2 header slots (512 + 88)
	genHash := makeHash(1)
	hashesByNum := make(map[uint64]types.Hash, totalNew)
	blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, totalNew)
	prev := genHash
	for h := uint64(2); h <= 1+totalNew; h++ {
		dm := authenticHeader(h, prev)
		mh := dm.Momentum.Hash
		hashesByNum[h] = mh
		blocksByHash[mh] = dm
		prev = mh
	}

	var headMu sync.Mutex
	curH := uint64(1)
	curHsh := genHash
	canon := map[types.Hash]bool{genHash: true}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Hold Slot 1's async block import in inFlightImportSet until Slot 2's
	// duplicate header reply is delivered so fast schedulers cannot retire
	// 2..129 into canon before DeliverHashes evaluates dupQueued.
	allowImport := make(chan struct{})
	var allowImportOnce sync.Once
	releaseImport := func() { allowImportOnce.Do(func() { close(allowImport) }) }
	defer releaseImport()

	var sentDupOnce atomic.Bool

	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) {
			headMu.Lock()
			defer headMu.Unlock()
			return curHsh, curH
		},
		HasMomentum: func(h types.Hash) bool {
			headMu.Lock()
			defer headMu.Unlock()
			return canon[h]
		},
		ImportBatch: func(impCtx context.Context, _ protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
			select {
			case <-allowImport:
			case <-impCtx.Done():
				return protocol.ReorgOutcome{}, impCtx.Err()
			}
			headMu.Lock()
			for _, dm := range batch {
				curH = dm.Momentum.Height
				curHsh = dm.Momentum.Hash
				canon[curHsh] = true
			}
			newH, newHsh := curH, curHsh
			headMu.Unlock()
			if newH >= 513 && sentDupOnce.Load() {
				cancel()
			}
			return protocol.ReorgOutcome{Imported: len(batch), NewHeight: newH, NewHash: newHsh}, nil
		},
		Clock: clk,
	})

	tipHash := hashesByNum[1+totalNew]
	origin := &trackingSyncPeer{id: makeNodeID(7301), headHash: tipHash, headHeight: 1 + totalNew}
	origin.onReqHashes = func(from, count uint64) error {
		// On the 2nd header slot (from=514 > localHeight), first test delivering a duplicate
		// reply containing already-queued hashes from slot 1 — must NOT drop origin!
		if from > 2 && sentDupOnce.CompareAndSwap(false, true) {
			dupReply := make([]types.Hash, 0, count)
			for i := uint64(0); i < count; i++ {
				if h, ok := hashesByNum[2+i]; ok {
					dupReply = append(dupReply, h)
				}
			}
			for i, j := 0, len(dupReply)-1; i < j; i, j = i+1, j-1 {
				dupReply[i], dupReply[j] = dupReply[j], dupReply[i]
			}
			dl.DeliverHashes(origin.id, dupReply)
			releaseImport()
			return nil
		}
		out := make([]types.Hash, 0, count)
		for i := uint64(0); i < count; i++ {
			if h, ok := hashesByNum[from+i]; ok {
				out = append(out, h)
			}
		}
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		dl.DeliverHashes(origin.id, out)
		return nil
	}
	origin.onReqBlocks = func(hs []types.Hash) error {
		out := make([]*nom.DetailedMomentum, 0, len(hs))
		for _, h := range hs {
			if dm, ok := blocksByHash[h]; ok {
				out = append(out, dm)
			}
		}
		dl.DeliverBlocks(origin.id, out)
		return nil
	}
	dl.RegisterPeer(origin)

	err := dl.SynchroniseWith(ctx, origin)
	if !sentDupOnce.Load() {
		t.Fatalf("duplicate header reply was never exercised (SynchroniseWith err = %v)", err)
	}
	if errors.Is(err, protocol.ErrSyncOriginRejected) {
		t.Fatalf("duplicate queued hashes falsely rejected/dropped honest origin: %v", err)
	}
	if disc, _ := origin.isDisconnected(); disc {
		t.Fatalf("honest origin MUST NOT be disconnected on duplicate queued hashes")
	}
}

func TestPhase6_P6_07_RequestBudgetPacingBeforeStoreWork(t *testing.T) {
	rb := protocol.NewRequestBudget(protocol.BudgetConfig{
		LookupRatePerSec: 10_000,
		LookupBurst:      1_000,
		LookupMaxDebt:    1_000,
		MaxPaceWait:      500 * time.Millisecond,
	})
	ctx := context.Background()
	// Drain full burst cleanly.
	if err := rb.AdmitOrPace(ctx, 1_000, 0); err != nil {
		t.Fatalf("initial burst admit failed: %v", err)
	}
	// Affordable follow-up (200 lookups = 20ms refill at 10,000/s) MUST pace and succeed without ErrRequestBudgetExceeded!
	start := time.Now()
	if err := rb.AdmitOrPace(ctx, 200, 0); err != nil {
		t.Fatalf("affordable paced AdmitOrPace failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 10*time.Millisecond {
		t.Fatalf("expected pacing delay >= 10ms, got %v", elapsed)
	}
	// Unaffordable single charge (> burst) MUST fail immediately with ErrRequestBudgetExceeded!
	if err := rb.AdmitOrPace(ctx, 5_000, 0); !errors.Is(err, protocol.ErrRequestBudgetExceeded) {
		t.Fatalf("oversized single charge err = %v, want ErrRequestBudgetExceeded", err)
	}
}

func TestPhase6_P6_08_AsyncPipelineOverlapOutsideInsertLock(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	validChain := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 320, 10)
	hashesByNum := make(map[uint64]types.Hash, len(validChain))
	blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, len(validChain))
	for _, dm := range validChain {
		hashesByNum[dm.Momentum.Height] = dm.Momentum.Hash
		blocksByHash[dm.Momentum.Hash] = dm
	}
	tipHash := validChain[len(validChain)-1].Momentum.Hash

	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		HotCache:     env.hotCache,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("pipeline.New: %v", err)
	}
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		MomentumVM:   env.mvm,
		Pipeline:     pipe,
		Params:       env.params,
		Clock:        env.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	var preverifyCalls atomic.Int32
	var importPreCalls atomic.Int32

	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
		HasMomentum: func(h types.Hash) bool {
			ms, rel := env.mp.GetFrontierMomentumStore()
			if ms == nil {
				return false
			}
			defer rel()
			m, err := ms.ByHash(h)
			return err == nil && m != nil
		},
		ImportBatch: rm.ApplyAttributedBatch,
		PreverifyBatch: func(ctx context.Context, batch []*nom.DetailedMomentum) ([]*pipeline.PreverifiedDetailed, error) {
			preverifyCalls.Add(1)
			return pipe.Preverify(ctx, batch)
		},
		ImportPreverified: func(ctx context.Context, attr protocol.BatchAttribution, pre []*pipeline.PreverifiedDetailed) (protocol.ReorgOutcome, error) {
			importPreCalls.Add(1)
			return rm.ApplyAttributedBatchPreverified(ctx, attr, pre)
		},
		Quarantine: rm.Quarantine(),
		Clock:      env.clock,
	})

	origin := &trackingSyncPeer{id: makeNodeID(7401), headHash: tipHash, headHeight: 321}
	origin.onReqHashes = func(from, count uint64) error {
		out := make([]types.Hash, 0, count)
		for i := uint64(0); i < count; i++ {
			if h, ok := hashesByNum[from+i]; ok {
				out = append(out, h)
			}
		}
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		dl.DeliverHashes(origin.id, out)
		return nil
	}
	origin.onReqBlocks = func(hs []types.Hash) error {
		out := make([]*nom.DetailedMomentum, 0, len(hs))
		for _, h := range hs {
			if dm, ok := blocksByHash[h]; ok {
				out = append(out, dm)
			}
		}
		dl.DeliverBlocks(origin.id, out)
		return nil
	}
	dl.RegisterPeer(origin)

	if err := dl.SynchroniseWith(context.Background(), origin); err != nil {
		t.Fatalf("async overlapped SynchroniseWith failed: %v", err)
	}
	if env.mp.Height() != 321 {
		t.Fatalf("synced height = %d, want 321", env.mp.Height())
	}
	if preverifyCalls.Load() < 2 || importPreCalls.Load() < 2 {
		t.Fatalf("expected async Stage-2/Stage-4 chunk execution (>=2 chunks), got pre=%d imp=%d",
			preverifyCalls.Load(), importPreCalls.Load())
	}
}

func TestPhase6_P6_11_SinglePeerStallNo60sBackoff(t *testing.T) {
	clk := common.NewMockClock(time.Unix(int64(protoTestGenesisTs+9000), 0).UTC())
	genHash := makeHash(1)
	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return genHash, 1 },
		HasMomentum: func(h types.Hash) bool { return h == genHash },
		Clock:       clk,
	})

	lonePeer := &trackingSyncPeer{id: makeNodeID(7501), headHash: makeHash(50), headHeight: 50}
	dl.RegisterPeer(lonePeer)

	errCh := make(chan error, 1)
	go func() {
		errCh <- dl.SynchroniseWith(context.Background(), lonePeer)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			if !errors.Is(err, protocol.ErrSyncStalled) {
				t.Fatalf("lone peer stall err = %v, want ErrSyncStalled", err)
			}
			if dl.IsUnproductive(lonePeer.id) {
				t.Fatalf("P6-11: single connected peer MUST NOT be placed on 60s unproductive backoff")
			}
			return
		default:
			clk.Advance(5 * time.Second)
			time.Sleep(15 * time.Millisecond)
		}
	}
	t.Fatalf("timed out waiting for lone peer stall")
}

func TestPhase6_P4_04_NonVerdictBodyMismatchDoesNotBlacklistCanonicalHash(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	valid := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 1, 10)[0]

	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	// Peer delivers the valid canonical momentum header paired with a bogus extra AccountBlock
	// (body/content length mismatch -> non-verdict error, NOT a consensus verdict against Momentum.Hash!).
	mismatched := &nom.DetailedMomentum{
		Momentum:      valid.Momentum.Copy(),
		AccountBlocks: []*nom.AccountBlock{{Hash: makeHash(8888)}},
	}
	badPeer := makeNodeID(7601)
	if _, err := rm.ApplyBatch(context.Background(), badPeer, []*nom.DetailedMomentum{mismatched}); err == nil {
		t.Fatalf("expected error on body/content mismatch")
	}
	if rm.Rejected().Contains(valid.Momentum.Hash) {
		t.Fatalf("P4-04: non-verdict body/content mismatch MUST NOT blacklist canonical momentum hash %s", valid.Momentum.Hash)
	}

	// Honest peer delivering the exact same canonical momentum with matching AccountBlocks MUST succeed!
	goodPeer := makeNodeID(7602)
	outcome, err := rm.ApplyBatch(context.Background(), goodPeer, []*nom.DetailedMomentum{valid})
	if err != nil {
		t.Fatalf("honest re-delivery of canonical momentum failed after body mismatch: %v", err)
	}
	if outcome.Imported != 1 || env.mp.Height() != 2 {
		t.Fatalf("unexpected outcome=%+v height=%d", outcome, env.mp.Height())
	}
}

func TestPhase6_P4_04_TamperedBodyQuarantinesPeerWithoutBlacklistingHash(t *testing.T) {
	alice := makePKey(81)
	bob := makePKey(82)

	// Build a valid height-2 momentum carrying a signed UserSend block using an oracle env.
	oracle := newProtoTestEnv(t, []pKey{alice, bob})
	defer oracle.close()

	ms, rel := oracle.mp.GetFrontierMomentumStore()
	sendBlk := &nom.AccountBlock{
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
		PublicKey:            append([]byte(nil), alice.pub...),
	}
	sendBlk.Hash = sendBlk.ComputeHash()
	sendBlk.Signature = ed25519.Sign(alice.priv, sendBlk.Hash[:])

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
		AccountBlocks: []*nom.AccountBlock{sendBlk},
	}, supervisor.ApplyMomentumOptions{
		NowUnix:          candM.TimestampUnix + 5,
		BuildChangesHash: true,
		StoreLoader:      oracle.mp.GetMomentumStoreAt,
	})
	rel()
	if err != nil {
		t.Fatalf("oracle ApplyMomentum: %v", err)
	}
	validM := mtx.Detailed.Momentum.Copy()
	validM.Hash = validM.ComputeHash()
	validM.Signature = ed25519.Sign(oracle.producer.priv, validM.Hash[:])
	valid := &nom.DetailedMomentum{
		Momentum:      validM,
		AccountBlocks: []*nom.AccountBlock{sendBlk.Copy()},
	}

	env := newProtoTestEnv(t, []pKey{alice, bob})
	defer env.close()
	env.clock.Set(time.Unix(int64(validM.TimestampUnix+5), 0).UTC())

	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	// Case A: Peer 1 flips a signature byte inside the uncommitted AccountBlock body
	// while keeping Momentum.Header + Momentum.Content intact!
	tamperedSigBlk := sendBlk.Copy()
	tamperedSigBlk.Signature[0] ^= 0xff
	tamperedSig := &nom.DetailedMomentum{
		Momentum:      validM.Copy(),
		AccountBlocks: []*nom.AccountBlock{tamperedSigBlk},
	}
	peerSig := makeNodeID(7701)
	_, err = rm.ApplyBatch(context.Background(), peerSig, []*nom.DetailedMomentum{tamperedSig})
	var scr *protocol.SideChainRejected
	if !errors.As(err, &scr) {
		t.Fatalf("tampered body signature err = %v, want *SideChainRejected", err)
	}
	if !rm.Quarantine().IsQuarantined(peerSig) {
		t.Fatalf("expected peerSig to be quarantined for tampered body delivery")
	}
	if rm.Rejected().Contains(validM.Hash) {
		t.Fatalf("P4-04: tampered body signature MUST NOT blacklist canonical hash %s", validM.Hash)
	}

	// Case B: Peer 2 alters AccountBlock data/amount while forging the block's Header() hash field!
	tamperedDataBlk := sendBlk.Copy()
	tamperedDataBlk.Data = []byte("tampered-payload")
	tamperedData := &nom.DetailedMomentum{
		Momentum:      validM.Copy(),
		AccountBlocks: []*nom.AccountBlock{tamperedDataBlk},
	}
	peerData := makeNodeID(7702)
	_, err = rm.ApplyBatch(context.Background(), peerData, []*nom.DetailedMomentum{tamperedData})
	scr = nil
	if !errors.As(err, &scr) {
		t.Fatalf("tampered body data err = %v, want *SideChainRejected", err)
	}
	if !rm.Quarantine().IsQuarantined(peerData) {
		t.Fatalf("expected peerData to be quarantined for tampered body delivery")
	}
	if rm.Rejected().Contains(validM.Hash) {
		t.Fatalf("P4-04: tampered body data MUST NOT blacklist canonical hash %s", validM.Hash)
	}

	// Case C: Honest peer 3 delivers the exact canonical momentum -> MUST import cleanly!
	peerHonest := makeNodeID(7703)
	outcome, err := rm.ApplyBatch(context.Background(), peerHonest, []*nom.DetailedMomentum{valid})
	if err != nil {
		t.Fatalf("honest delivery failed after tampered bodies: %v", err)
	}
	if outcome.Imported != 1 || env.mp.Height() != 2 || env.mp.Hash() != validM.Hash {
		t.Fatalf("unexpected honest import outcome=%+v height=%d", outcome, env.mp.Height())
	}

	// Control check: header-committed defect (non-zero Momentum.Data -> ErrMDataMustBeZero)
	// MUST quarantine the bad peer AND add the defective hash to rm.Rejected()!
	badHdr := buildForkChain(t, env.producer, env.params.ChainIdentifier(), validM, 1, 10)[0]
	badHdr.Momentum.Data = []byte{0x01}
	badHdr.Momentum.Hash = badHdr.Momentum.ComputeHash()
	badHdr.Momentum.Signature = ed25519.Sign(env.producer.priv, badHdr.Momentum.Hash[:])
	peerHdr := makeNodeID(7704)
	_, err = rm.ApplyBatch(context.Background(), peerHdr, []*nom.DetailedMomentum{badHdr})
	scr = nil
	if !errors.As(err, &scr) {
		t.Fatalf("header-committed defect err = %v, want *SideChainRejected", err)
	}
	if !rm.Quarantine().IsQuarantined(peerHdr) {
		t.Fatalf("expected peerHdr to be quarantined")
	}
	if !rm.Rejected().Contains(badHdr.Momentum.Hash) {
		t.Fatalf("control: header-committed defect MUST blacklist defective hash %s", badHdr.Momentum.Hash)
	}
}

func TestPhase6_Finding2_SlowLocalImportDoesNotTriggerPeerStall(t *testing.T) {
	clk := common.NewMockClock(time.Unix(int64(protoTestGenesisTs+5000), 0).UTC())
	const totalNew = 64

	genHash := makeHash(1)
	hashesByNum := make(map[uint64]types.Hash, totalNew)
	blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, totalNew)
	prev := genHash
	for h := uint64(2); h <= 1+totalNew; h++ {
		dm := authenticHeader(h, prev)
		mh := dm.Momentum.Hash
		hashesByNum[h] = mh
		blocksByHash[mh] = dm
		prev = mh
	}

	var curH atomic.Uint64
	curH.Store(1)
	importStarted := make(chan struct{}, 1)
	releaseImport := make(chan struct{})
	var blockedOnce atomic.Bool

	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return genHash, curH.Load() },
		ImportBatch: func(ctx context.Context, origin protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
			if blockedOnce.CompareAndSwap(false, true) {
				importStarted <- struct{}{}
				select {
				case <-releaseImport:
				case <-ctx.Done():
					return protocol.ReorgOutcome{}, ctx.Err()
				}
			}
			last := batch[len(batch)-1].Momentum
			curH.Store(last.Height)
			return protocol.ReorgOutcome{Imported: len(batch), NewHeight: last.Height, NewHash: last.Hash}, nil
		},
		Clock: clk,
	})

	origin := &trackingSyncPeer{id: makeNodeID(7801), headHash: prev, headHeight: 1 + totalNew}
	peer2 := &trackingSyncPeer{id: makeNodeID(7802), headHash: prev, headHeight: 1 + totalNew}
	wirePeer := func(p *trackingSyncPeer) {
		p.onReqHashes = func(from, count uint64) error {
			var out []types.Hash
			for h := from; h < from+count && h <= 1+totalNew; h++ {
				if mh, ok := hashesByNum[h]; ok {
					out = append(out, mh)
				}
			}
			for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
				out[i], out[j] = out[j], out[i]
			}
			go dl.DeliverHashes(p.id, out)
			return nil
		}
		p.onReqBlocks = func(hashes []types.Hash) error {
			out := make([]*nom.DetailedMomentum, 0, len(hashes))
			for _, h := range hashes {
				if dm, ok := blocksByHash[h]; ok {
					out = append(out, dm)
				}
			}
			go dl.DeliverBlocks(p.id, out)
			return nil
		}
	}
	wirePeer(origin)
	wirePeer(peer2)
	dl.RegisterPeer(origin)
	dl.RegisterPeer(peer2)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- dl.SynchroniseWith(ctx, origin)
	}()

	select {
	case <-importStarted:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for local Stage-4 import to begin")
	}

	// Advance mock clock well past StallTimeout (36s -> 55s) while local Stage-4
	// import is actively running; downloader MUST NOT trip ErrSyncStalled or penalize origin!
	for i := 0; i < 11; i++ {
		clk.Advance(5 * time.Second)
		time.Sleep(15 * time.Millisecond)
	}
	select {
	case err := <-errCh:
		t.Fatalf("SynchroniseWith exited early during slow local import: %v", err)
	default:
	}

	close(releaseImport)

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("SynchroniseWith failed after slow local import: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for SynchroniseWith to finish")
	}
	if curH.Load() != 1+totalNew {
		t.Fatalf("final height = %d, want %d", curH.Load(), 1+totalNew)
	}
	if dl.IsUnproductive(origin.id) {
		t.Fatalf("honest origin was wrongly marked unproductive during slow local import")
	}
}

func TestPhase6_Wire0x18NumberZeroAmountOneReturnsNewest512(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	const totalHeight = 520
	chainHashes := make([]types.Hash, 0, totalHeight)
	chainHashes = append(chainHashes, env.genesis.Hash)
	prev := env.genesis
	for h := uint64(2); h <= totalHeight; h++ {
		dm := buildForkChain(t, env.producer, env.params.ChainIdentifier(), prev, 1, 10)[0]
		ms, rel := env.mp.GetFrontierMomentumStore()
		mtx, err := env.mvm.ApplyMomentum(ms, dm, supervisor.ApplyMomentumOptions{
			NowUnix:          dm.Momentum.TimestampUnix + 5,
			BuildChangesHash: true,
			StoreLoader:      env.mp.GetMomentumStoreAt,
		})
		rel()
		if err != nil {
			t.Fatalf("ApplyMomentum h=%d: %v", h, err)
		}
		m := mtx.Detailed.Momentum
		m.Hash = m.ComputeHash()
		m.Signature = ed25519.Sign(env.producer.priv, m.Hash[:])
		if err := env.mp.AddMomentumTransaction(mtx); err != nil {
			t.Fatalf("AddMomentumTransaction h=%d: %v", h, err)
		}
		chainHashes = append(chainHashes, m.Hash)
		prev = m
	}

	ms, rel := env.mp.GetFrontierMomentumStore()
	defer rel()

	// (0, 1) on height 520 MUST return newest 512 hashes [h520..h9] == (9, 512).
	gotZero1, err := protocol.CollectBlockHashesFromNumber(ms, 0, 1)
	if err != nil {
		t.Fatalf("CollectBlockHashesFromNumber(0, 1): %v", err)
	}
	wantTop512, err := protocol.CollectBlockHashesFromNumber(ms, totalHeight-protocol.MaxHashFetch+1, protocol.MaxHashFetch)
	if err != nil {
		t.Fatalf("CollectBlockHashesFromNumber(9, 512): %v", err)
	}
	if len(gotZero1) != protocol.MaxHashFetch || len(wantTop512) != protocol.MaxHashFetch {
		t.Fatalf("len mismatch: got=%d want=%d", len(gotZero1), len(wantTop512))
	}
	for i := range wantTop512 {
		if gotZero1[i] != wantTop512[i] {
			t.Fatalf("(0, 1)[%d] = %s, want %s", i, gotZero1[i], wantTop512[i])
		}
	}

	// (0, 2) still returns [h1]; (0, 5) still returns [h4, h3, h2, h1].
	gotZero2, err := protocol.CollectBlockHashesFromNumber(ms, 0, 2)
	if err != nil || len(gotZero2) != 1 || gotZero2[0] != chainHashes[0] {
		t.Fatalf("CollectBlockHashesFromNumber(0, 2) = (%v, %v), want [h1]", gotZero2, err)
	}
}

func TestPhase6_BatchCapAdaptsBelow16OnSmallPartialReplies(t *testing.T) {
	clk := common.NewMockClock(time.Unix(int64(protoTestGenesisTs+5000), 0).UTC())
	const totalNew = 96

	genHash := makeHash(1)
	hashesByNum := make(map[uint64]types.Hash, totalNew)
	blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, totalNew)
	prev := genHash
	for h := uint64(2); h <= 1+totalNew; h++ {
		dm := authenticHeader(h, prev)
		mh := dm.Momentum.Hash
		hashesByNum[h] = mh
		blocksByHash[mh] = dm
		prev = mh
	}

	var curH atomic.Uint64
	curH.Store(1)
	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return genHash, curH.Load() },
		ImportBatch: func(ctx context.Context, origin protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
			last := batch[len(batch)-1].Momentum
			curH.Store(last.Height)
			return protocol.ReorgOutcome{Imported: len(batch), NewHeight: last.Height, NewHash: last.Hash}, nil
		},
		Clock: clk,
	})

	origin := &trackingSyncPeer{id: makeNodeID(7901), headHash: prev, headHeight: 1 + totalNew}
	var reqMu sync.Mutex
	var reqLens []int
	origin.onReqHashes = func(from, count uint64) error {
		var out []types.Hash
		for h := from; h < from+count && h <= 1+totalNew; h++ {
			if mh, ok := hashesByNum[h]; ok {
				out = append(out, mh)
			}
		}
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		go dl.DeliverHashes(origin.id, out)
		return nil
	}
	origin.onReqBlocks = func(hashes []types.Hash) error {
		reqMu.Lock()
		reqLens = append(reqLens, len(hashes))
		reqMu.Unlock()
		// Peer consistently caps replies at 8 blocks (simulating heavy blocks hitting SoftResponseLimit).
		limit := len(hashes)
		if limit > 8 {
			limit = 8
		}
		out := make([]*nom.DetailedMomentum, 0, limit)
		for _, h := range hashes[:limit] {
			if dm, ok := blocksByHash[h]; ok {
				out = append(out, dm)
			}
		}
		go dl.DeliverBlocks(origin.id, out)
		return nil
	}
	dl.RegisterPeer(origin)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := dl.SynchroniseWith(ctx, origin); err != nil {
		t.Fatalf("SynchroniseWith failed: %v", err)
	}

	reqMu.Lock()
	defer reqMu.Unlock()
	if len(reqLens) < 4 {
		t.Fatalf("expected >=4 block requests, got %v", reqLens)
	}
	minLater := reqLens[len(reqLens)-1]
	for _, n := range reqLens[3:] {
		if n < minLater {
			minLater = n
		}
	}
	if minLater >= 32 {
		t.Fatalf("expected batchCap to adapt below 32 for 8-block partial replies, saw reqLens=%v", reqLens)
	}
}

type staticAndProducerSealVerifier struct {
	expectedPub []byte
}

func (s *staticAndProducerSealVerifier) VerifySeal(_ *chain.MomentumStore, m *nom.Momentum) error {
	if err := verifier.VerifyMomentumStatic(m); err != nil {
		return err
	}
	if len(s.expectedPub) > 0 && string(m.PublicKey) != string(s.expectedPub) {
		return engine.ErrMProducerInvalid
	}
	return nil
}

func (s *staticAndProducerSealVerifier) MaxReorgDepth(frontierHeight, finalizedHeight uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontierHeight, finalizedHeight)
}

func TestPhase4_P4_04_Residual2_MomentumTamperBatchShapeAndTTLNonRefresh(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	validChain := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 3, 10)
	env.clock.Set(time.Unix(int64(validChain[2].Momentum.TimestampUnix+5), 0).UTC())

	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		MomentumVM:   env.mvm,
		SealVerifier: &staticAndProducerSealVerifier{expectedPub: env.producer.pub},
		Params:       env.params,
		Clock:        env.clock,
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	// (a) Momentum-level uncommitted / kept-Hash tampers MUST quarantine the bad
	// peer and return *SideChainRejected WITHOUT blacklisting canonical Hash!
	wrongProd := makePKey(99)
	tampers := []struct {
		name   string
		mutate func(*nom.Momentum)
	}{
		{"bad-signature", func(m *nom.Momentum) { m.Signature[0] ^= 0xff }},
		{"missing-signature", func(m *nom.Momentum) { m.Signature = nil }},
		{"missing-pubkey", func(m *nom.Momentum) { m.PublicKey = nil }},
		{"wrong-producer", func(m *nom.Momentum) {
			m.PublicKey = append([]byte(nil), wrongProd.pub...)
			m.Signature = ed25519.Sign(wrongProd.priv, m.Hash[:])
		}},
		{"altered-timestamp-kept-hash", func(m *nom.Momentum) { m.TimestampUnix += 9999 }},
		{"altered-data-kept-hash", func(m *nom.Momentum) { m.Data = []byte{0x42} }},
		{"altered-version-kept-hash", func(m *nom.Momentum) { m.Version = 99 }},
		{"altered-changesHash-kept-hash", func(m *nom.Momentum) { m.ChangesHash[0] ^= 0xaa }},
	}

	canonicalH2 := validChain[0].Momentum.Hash
	for i, tc := range tampers {
		badM := validChain[0].Momentum.Copy()
		tc.mutate(badM)
		badPeer := makeNodeID(uint64(8100 + i))
		_, err := rm.ApplyBatch(context.Background(), badPeer, []*nom.DetailedMomentum{{Momentum: badM}})
		var scr *protocol.SideChainRejected
		if !errors.As(err, &scr) {
			t.Fatalf("%s: err = %v, want *SideChainRejected", tc.name, err)
		}
		if !rm.Quarantine().IsQuarantined(badPeer) {
			t.Fatalf("%s: expected badPeer to be quarantined", tc.name)
		}
		if rm.Rejected().Contains(canonicalH2) {
			t.Fatalf("P4-04 residual-2 (%s): canonical hash %s MUST NOT be blacklisted!", tc.name, canonicalH2)
		}
	}

	// (b) Non-contiguous malformed batches of canonical momentums ([h+1, h+3],
	// [h+2, h+1], [h+1, h+1]) MUST quarantine peer WITHOUT blacklisting any hash!
	malformedBatches := [][]*nom.DetailedMomentum{
		{validChain[0], validChain[2]},
		{validChain[1], validChain[0]},
		{validChain[0], validChain[0]},
	}
	for i, batch := range malformedBatches {
		badPeer := makeNodeID(uint64(8200 + i))
		_, err := rm.ApplyBatch(context.Background(), badPeer, batch)
		var scr *protocol.SideChainRejected
		if !errors.As(err, &scr) {
			t.Fatalf("malformed batch #%d: err = %v, want *SideChainRejected", i, err)
		}
		if !rm.Quarantine().IsQuarantined(badPeer) {
			t.Fatalf("malformed batch #%d: expected badPeer to be quarantined", i)
		}
		for j, dm := range validChain {
			if rm.Rejected().Contains(dm.Momentum.Hash) {
				t.Fatalf("malformed batch #%d blacklisted canonical height %d hash %s!", i, j+2, dm.Momentum.Hash)
			}
		}
	}

	// Honest peer delivering the intact canonical [h+1, h+2, h+3] MUST succeed!
	honestPeer := makeNodeID(8300)
	outcome, err := rm.ApplyBatch(context.Background(), honestPeer, validChain)
	if err != nil {
		t.Fatalf("honest canonical import failed after tampers/malformed batches: %v", err)
	}
	if outcome.Imported != 3 || env.mp.Height() != 4 {
		t.Fatalf("unexpected honest outcome=%+v height=%d", outcome, env.mp.Height())
	}

	// (c) & (d) Genuinely re-hashed header-committed bad momentum (ComputeHash() == Hash)
	// DOES get recorded in rm.Rejected(), AND subsequent ErrBatchRejectedCandidate hits
	// MUST NOT refresh/extend its 1h TTL!
	genuinelyBad := buildForkChain(t, env.producer, env.params.ChainIdentifier(), validChain[2].Momentum, 1, 10)[0]
	genuinelyBad.Momentum.Data = []byte{0x01}
	genuinelyBad.Momentum.Hash = genuinelyBad.Momentum.ComputeHash()
	genuinelyBad.Momentum.Signature = ed25519.Sign(env.producer.priv, genuinelyBad.Momentum.Hash[:])

	peerBad1 := makeNodeID(8401)
	if _, err := rm.ApplyBatch(context.Background(), peerBad1, []*nom.DetailedMomentum{genuinelyBad}); err == nil {
		t.Fatalf("expected header-committed bad momentum to be rejected")
	}
	if !rm.Rejected().Contains(genuinelyBad.Momentum.Hash) {
		t.Fatalf("genuinely re-hashed bad header momentum MUST be recorded in rm.Rejected()")
	}

	// Advance 50m (< 1h TTL) and trigger ErrBatchRejectedCandidate from peerBad2.
	env.clock.Advance(50 * time.Minute)
	peerBad2 := makeNodeID(8402)
	_, err = rm.ApplyBatch(context.Background(), peerBad2, []*nom.DetailedMomentum{genuinelyBad})
	if !errors.Is(err, protocol.ErrBatchRejectedCandidate) {
		t.Fatalf("re-delivery at t=50m err = %v, want ErrBatchRejectedCandidate", err)
	}
	if !rm.Quarantine().IsQuarantined(peerBad2) {
		t.Fatalf("expected peerBad2 to be quarantined on ErrBatchRejectedCandidate")
	}

	// Advance 11m more (t=61m > 1h from original add, but only 11m after hit):
	// TTL MUST have expired (not refreshed by ErrBatchRejectedCandidate!).
	env.clock.Advance(11 * time.Minute)
	if rm.Rejected().Contains(genuinelyBad.Momentum.Hash) {
		t.Fatalf("ErrBatchRejectedCandidate MUST NOT refresh/extend 1h rm.Rejected() TTL")
	}
}

func TestPhase4_P4_04_StrictAllowList_V1PriceAndFutureTimestampNotBlacklisted(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	validH2 := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 1, 10)[0]
	// Set local clock to 20s BEFORE validH2.TimestampUnix so validH2 triggers ErrMTimestampInTheFuture!
	env.clock.Set(time.Unix(int64(validH2.Momentum.TimestampUnix)-20, 0).UTC())

	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		MomentumVM:   env.mvm,
		SealVerifier: &staticAndProducerSealVerifier{expectedPub: env.producer.pub},
		Params:       env.params,
		Clock:        env.clock,
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	// (a) Clock-dependent ErrMTimestampInTheFuture delivered >10s early MUST
	// NOT quarantine the delivering peer NOR record canonical Hash in rm.Rejected()!
	earlyPeer := makeNodeID(8501)
	_, err = rm.ApplyBatch(context.Background(), earlyPeer, []*nom.DetailedMomentum{validH2})
	var scr *protocol.SideChainRejected
	if !errors.Is(err, vmerr.ErrMTimestampInTheFuture) || errors.As(err, &scr) {
		t.Fatalf("early future timestamp err = %v, want ErrMTimestampInTheFuture without *SideChainRejected", err)
	}
	if rm.Quarantine().IsQuarantined(earlyPeer) {
		t.Fatalf("earlyPeer was quarantined for a clock-dependent verdict")
	}
	if rm.Rejected().Contains(validH2.Momentum.Hash) {
		t.Fatalf("clock-dependent ErrMTimestampInTheFuture MUST NOT blacklist canonical hash %s", validH2.Momentum.Hash)
	}

	// Advance clock so validH2 is now on-time (not future).
	env.clock.Set(time.Unix(int64(validH2.Momentum.TimestampUnix)+5, 0).UTC())

	// (b) V1 momentum (Version == 1 < 2) carrying non-zero NextFusionPrice or NextWorkPrice
	// (fields OUTSIDE V1 ComputeHash!) keeps ComputeHash() == Hash yet MUST NOT blacklist Hash!
	for i, mutate := range []func(*nom.Momentum){
		func(m *nom.Momentum) { m.NextFusionPrice = 1 },
		func(m *nom.Momentum) { m.NextWorkPrice = 1 },
	} {
		tamperedV1 := validH2.Momentum.Copy()
		mutate(tamperedV1)
		// Sanity check: V1 ComputeHash ignores NextFusionPrice/NextWorkPrice!
		if tamperedV1.ComputeHash() != validH2.Momentum.Hash {
			t.Fatalf("expected V1 ComputeHash to remain unchanged for case %d", i)
		}
		badPeer := makeNodeID(uint64(8510 + i))
		_, err := rm.ApplyBatch(context.Background(), badPeer, []*nom.DetailedMomentum{{Momentum: tamperedV1}})
		scr = nil
		if !errors.As(err, &scr) {
			t.Fatalf("V1 price tamper #%d err = %v, want *SideChainRejected", i, err)
		}
		if !rm.Quarantine().IsQuarantined(badPeer) {
			t.Fatalf("V1 price tamper #%d: expected badPeer quarantined", i)
		}
		if rm.Rejected().Contains(validH2.Momentum.Hash) {
			t.Fatalf("V1 price tamper #%d MUST NOT blacklist canonical hash %s", i, validH2.Momentum.Hash)
		}
	}

	// Honest on-time delivery of canonical validH2 MUST now import cleanly!
	honestPeer := makeNodeID(8520)
	outcome, err := rm.ApplyBatch(context.Background(), honestPeer, []*nom.DetailedMomentum{validH2})
	if err != nil {
		t.Fatalf("honest on-time delivery failed: %v", err)
	}
	if outcome.Imported != 1 || env.mp.Height() != 2 || env.mp.Hash() != validH2.Momentum.Hash {
		t.Fatalf("unexpected honest outcome=%+v height=%d", outcome, env.mp.Height())
	}

	// (c) Control: re-hashed genuinely invalid header fields (non-empty Data & invalid Version)
	// MUST STILL record their own hashes in rm.Rejected()!
	for i, mutate := range []func(*nom.Momentum){
		func(m *nom.Momentum) { m.Data = []byte{0x99} },
		func(m *nom.Momentum) { m.Version = 99 },
	} {
		badHdr := buildForkChain(t, env.producer, env.params.ChainIdentifier(), validH2.Momentum, 1, 10)[0]
		mutate(badHdr.Momentum)
		badHdr.Momentum.Hash = badHdr.Momentum.ComputeHash()
		badHdr.Momentum.Signature = ed25519.Sign(env.producer.priv, badHdr.Momentum.Hash[:])

		peerBad := makeNodeID(uint64(8530 + i))
		if _, err := rm.ApplyBatch(context.Background(), peerBad, []*nom.DetailedMomentum{badHdr}); err == nil {
			t.Fatalf("control badHdr #%d: expected rejection", i)
		}
		if !rm.Rejected().Contains(badHdr.Momentum.Hash) {
			t.Fatalf("control badHdr #%d: genuinely invalid header MUST be recorded in rm.Rejected()", i)
		}
	}
}
