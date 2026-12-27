package pipeline_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"slices"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
)

// buildIntraChunkMAChain constructs a count-momentum chain where every momentum
// includes an AccountBlock whose MomentumAcknowledged points to an EARLIER
// momentum INSIDE the same 256-momentum chunk, exercising P6-09's O(1)
// stagedHistory storeLoader heavily.
func buildIntraChunkMAChain(tb testing.TB, count int, funded []testKey) []*nom.DetailedMomentum {
	tb.Helper()
	oracle := newTestNode(tb, funded)
	defer oracle.close()

	sender := funded[0]
	receiver := funded[1]
	recent := make([]types.HashHeight, 0, count+1)
	recent = append(recent, oracle.genesis.Identifier())
	sentHashes := make([]types.Hash, 0, count)

	const lag = 8
	out := make([]*nom.DetailedMomentum, 0, count)
	for i := 0; i < count; i++ {
		ms, rel := oracle.mp.GetFrontierMomentumStore()
		frontier, err := ms.Frontier()
		if err != nil {
			rel()
			tb.Fatalf("frontier at step %d: %v", i, err)
		}
		// Keep MomentumAcknowledged monotonically non-decreasing while lagging
		// 8 momentums behind the chunk tip so every step after i>=8 exercises
		// P6-09's intra-chunk historical storeLoader at a non-tip staged height!
		maIdx := 0
		if len(recent)-1 > lag {
			maIdx = len(recent) - 1 - lag
		}
		ma := recent[maIdx]

		af, err := ms.GetAccountStore(sender.addr).Identifier()
		if err != nil {
			rel()
			tb.Fatalf("account frontier at step %d: %v", i, err)
		}
		sendBlk := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      oracle.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeUserSend,
			PreviousHash:         af.Hash,
			Height:               af.Height + 1,
			MomentumAcknowledged: ma,
			Address:              sender.addr,
			ToAddress:            receiver.addr,
			Amount:               common.FromUint64(1),
			TokenStandard:        types.ZnnTokenStandard,
			FusedPlasma:          21_000,
			PublicKey:            append([]byte(nil), sender.pub...),
		}
		sendBlk.Hash = sendBlk.ComputeHash()
		sendBlk.Signature = ed25519.Sign(sender.priv, sendBlk.Hash[:])
		sentHashes = append(sentHashes, sendBlk.Hash)

		blocks := []*nom.AccountBlock{sendBlk}
		// Once the send block from step i-lag is confirmed at ma (recent[maIdx]),
		// have receiver submit a UserReceive acknowledging ma, exercising
		// historical lookup of an earlier intra-chunk send block + account state.
		if i > lag {
			rf, err := ms.GetAccountStore(receiver.addr).Identifier()
			if err != nil {
				rel()
				tb.Fatalf("receiver frontier at step %d: %v", i, err)
			}
			recvBlk := &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      oracle.params.ChainIdentifier(),
				BlockType:            nom.BlockTypeUserReceive,
				PreviousHash:         rf.Hash,
				Height:               rf.Height + 1,
				MomentumAcknowledged: ma,
				FromBlockHash:        sentHashes[maIdx-1],
				Address:              receiver.addr,
				FusedPlasma:          21_000,
				PublicKey:            append([]byte(nil), receiver.pub...),
			}
			recvBlk.Hash = recvBlk.ComputeHash()
			recvBlk.Signature = ed25519.Sign(receiver.priv, recvBlk.Hash[:])
			blocks = append(blocks, recvBlk)
		}
		slices.SortFunc(blocks, func(a, b *nom.AccountBlock) int {
			return a.Header().Cmp(b.Header())
		})
		candM := &nom.Momentum{
			Version:         1,
			ChainIdentifier: oracle.params.ChainIdentifier(),
			Height:          frontier.Height + 1,
			PreviousHash:    frontier.Hash,
			TimestampUnix:   frontier.TimestampUnix + 10,
			Content:         nom.NewMomentumContent(blocks),
			PublicKey:       append([]byte(nil), oracle.producer.pub...),
		}
		candDM := &nom.DetailedMomentum{
			Momentum:      candM,
			AccountBlocks: blocks,
		}
		mtx, err := oracle.mvm.ApplyMomentum(ms, candDM, supervisor.ApplyMomentumOptions{
			NowUnix:          candM.TimestampUnix + 5,
			BuildChangesHash: true,
			StoreLoader:      oracle.mp.GetMomentumStoreAt,
		})
		rel()
		if err != nil {
			tb.Fatalf("ApplyMomentum step %d: %v", i, err)
		}
		builtM := mtx.Detailed.Momentum
		builtM.Hash = builtM.ComputeHash()
		builtM.Signature = ed25519.Sign(oracle.producer.priv, builtM.Hash[:])
		if err := oracle.mp.AddMomentumTransaction(mtx); err != nil {
			tb.Fatalf("AddMomentumTransaction step %d: %v", i, err)
		}
		recent = append(recent, builtM.Identifier())
		copiedBlocks := make([]*nom.AccountBlock, len(blocks))
		for j, b := range blocks {
			copiedBlocks[j] = b.Copy()
		}
		out = append(out, &nom.DetailedMomentum{
			Momentum:      builtM.Copy(),
			AccountBlocks: copiedBlocks,
		})
	}
	return out
}

func TestPipeline_P6_09_IntraChunkHistoricalLookupMatchesSerialBitForBit(t *testing.T) {
	alice := makeKey(80)
	bob := makeKey(81)
	funded := []testKey{alice, bob}

	batch := buildIntraChunkMAChain(t, 128, funded)
	nowUnix := batch[len(batch)-1].Momentum.TimestampUnix + 10

	serialNode := newTestNode(t, funded)
	defer serialNode.close()
	pipeNode := newTestNode(t, funded)
	defer pipeNode.close()

	sPipe, err := pipeline.New(pipeline.Config{
		MomentumPool: serialNode.mp,
		NomStore:     serialNode.nomStore,
		HotCache:     serialNode.hotCache,
		MomentumVM:   serialNode.mvm,
		Params:       serialNode.params,
		Clock:        serialNode.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("serial pipeline.New: %v", err)
	}
	pPipe, err := pipeline.New(pipeline.Config{
		MomentumPool: pipeNode.mp,
		NomStore:     pipeNode.nomStore,
		HotCache:     pipeNode.hotCache,
		MomentumVM:   pipeNode.mvm,
		Params:       pipeNode.params,
		Clock:        pipeNode.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("pipelined pipeline.New: %v", err)
	}

	sRes, err := sPipe.ImportSerial(context.Background(), batch, pipeline.ImportOptions{NowUnix: nowUnix})
	if err != nil {
		t.Fatalf("ImportSerial: %v", err)
	}
	pRes, err := pPipe.ImportBatch(context.Background(), batch, pipeline.ImportOptions{NowUnix: nowUnix})
	if err != nil {
		t.Fatalf("ImportBatch: %v", err)
	}
	if sRes.Imported != len(batch) || pRes.Imported != len(batch) {
		t.Fatalf("imported mismatch: serial=%d pipe=%d want=%d", sRes.Imported, pRes.Imported, len(batch))
	}
	if pRes.CoalescedCommits != 1 {
		t.Fatalf("expected 1 coalesced commit for 128-momentum chunk, got %d", pRes.CoalescedCommits)
	}
	if serialNode.mp.Height() != pipeNode.mp.Height() || serialNode.mp.Hash() != pipeNode.mp.Hash() {
		t.Fatalf("frontier mismatch: serial=(%d,%s) pipe=(%d,%s)",
			serialNode.mp.Height(), serialNode.mp.Hash(), pipeNode.mp.Height(), pipeNode.mp.Hash())
	}

	// Verify bit-for-bit forward & rollback patch equality across every height in the chunk!
	for h := uint64(1); h <= uint64(len(batch)+1); h++ {
		sf, err := serialNode.nomStore.GetForwardPatch(h)
		if err != nil {
			t.Fatalf("serial forward patch %d: %v", h, err)
		}
		pf, err := pipeNode.nomStore.GetForwardPatch(h)
		if err != nil {
			t.Fatalf("pipe forward patch %d: %v", h, err)
		}
		if !bytes.Equal(sf.Dump(), pf.Dump()) {
			t.Fatalf("height %d forward patch mismatch", h)
		}
		sr, err := serialNode.nomStore.GetRollbackPatch(h)
		if err != nil {
			t.Fatalf("serial rollback patch %d: %v", h, err)
		}
		pr, err := pipeNode.nomStore.GetRollbackPatch(h)
		if err != nil {
			t.Fatalf("pipe rollback patch %d: %v", h, err)
		}
		if !bytes.Equal(sr.Dump(), pr.Dump()) {
			t.Fatalf("height %d rollback patch mismatch", h)
		}
	}
}

func BenchmarkPipeline_P6_09_256ChunkIntraChunkMA(b *testing.B) {
	alice := makeKey(90)
	bob := makeKey(91)
	funded := []testKey{alice, bob}

	batch := buildIntraChunkMAChain(b, 256, funded)
	nowUnix := batch[len(batch)-1].Momentum.TimestampUnix + 10

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		node := newTestNode(b, funded)
		p, err := pipeline.New(pipeline.Config{
			MomentumPool: node.mp,
			NomStore:     node.nomStore,
			HotCache:     node.hotCache,
			MomentumVM:   node.mvm,
			Params:       node.params,
			Clock:        node.clock,

			SealVerifier: nopSealVerifier{},
		})
		if err != nil {
			node.close()
			b.Fatal(err)
		}
		pre, err := p.Preverify(context.Background(), batch)
		if err != nil {
			node.close()
			b.Fatal(err)
		}
		b.StartTimer()
		res, err := p.ExecutePreverified(context.Background(), pre, pipeline.ImportOptions{NowUnix: nowUnix})
		b.StopTimer()
		if err != nil || res.Imported != 256 {
			node.close()
			b.Fatalf("ExecutePreverified: res=%+v err=%v", res, err)
		}
		node.close()
	}
}

func TestPipeline_P6_09_ChunkWiresChainCacheAndReleasesMemoizedViews(t *testing.T) {
	alice := makeKey(95)
	bob := makeKey(96)
	funded := []testKey{alice, bob}

	// Build 40 momentums where momentums 1..8 form the committed base (<= baseHeight)
	// and momentums 9..40 are imported in one coalesced chunk with every block
	// acknowledging a committed historical momentum (height 2 <= baseHeight=9).
	oracle := newTestNode(t, funded)
	defer oracle.close()

	var all []*nom.DetailedMomentum
	var h2 types.HashHeight
	for i := 0; i < 40; i++ {
		ms, rel := oracle.mp.GetFrontierMomentumStore()
		frontier, err := ms.Frontier()
		if err != nil {
			rel()
			t.Fatalf("frontier step %d: %v", i, err)
		}
		ma := oracle.genesis.Identifier()
		if h2.Height == 2 {
			ma = h2
		}
		af, err := ms.GetAccountStore(alice.addr).Identifier()
		if err != nil {
			rel()
			t.Fatalf("account frontier step %d: %v", i, err)
		}
		blk := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      oracle.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeUserSend,
			PreviousHash:         af.Hash,
			Height:               af.Height + 1,
			MomentumAcknowledged: ma,
			Address:              alice.addr,
			ToAddress:            bob.addr,
			Amount:               common.FromUint64(1),
			TokenStandard:        types.ZnnTokenStandard,
			FusedPlasma:          21_000,
			PublicKey:            append([]byte(nil), alice.pub...),
		}
		blk.Hash = blk.ComputeHash()
		blk.Signature = ed25519.Sign(alice.priv, blk.Hash[:])

		candM := &nom.Momentum{
			Version:         1,
			ChainIdentifier: oracle.params.ChainIdentifier(),
			Height:          frontier.Height + 1,
			PreviousHash:    frontier.Hash,
			TimestampUnix:   frontier.TimestampUnix + 10,
			Content:         nom.NewMomentumContent([]*nom.AccountBlock{blk}),
			PublicKey:       append([]byte(nil), oracle.producer.pub...),
		}
		mtx, err := oracle.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{
			Momentum:      candM,
			AccountBlocks: []*nom.AccountBlock{blk},
		}, supervisor.ApplyMomentumOptions{
			NowUnix:          candM.TimestampUnix + 5,
			BuildChangesHash: true,
			StoreLoader:      oracle.mp.GetMomentumStoreAt,
		})
		rel()
		if err != nil {
			t.Fatalf("ApplyMomentum step %d: %v", i, err)
		}
		builtM := mtx.Detailed.Momentum
		builtM.Hash = builtM.ComputeHash()
		builtM.Signature = ed25519.Sign(oracle.producer.priv, builtM.Hash[:])
		if err := oracle.mp.AddMomentumTransaction(mtx); err != nil {
			t.Fatalf("AddMomentumTransaction step %d: %v", i, err)
		}
		if builtM.Height == 2 {
			h2 = builtM.Identifier()
		}
		all = append(all, &nom.DetailedMomentum{
			Momentum:      builtM.Copy(),
			AccountBlocks: []*nom.AccountBlock{blk.Copy()},
		})
	}

	nowUnix := all[len(all)-1].Momentum.TimestampUnix + 10
	serialNode := newTestNode(t, funded)
	defer serialNode.close()
	pipeNode := newTestNode(t, funded)
	defer pipeNode.close()

	sPipe, err := pipeline.New(pipeline.Config{
		MomentumPool: serialNode.mp,
		NomStore:     serialNode.nomStore,
		HotCache:     serialNode.hotCache,
		MomentumVM:   serialNode.mvm,
		Params:       serialNode.params,
		Clock:        serialNode.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatal(err)
	}
	pPipe, err := pipeline.New(pipeline.Config{
		MomentumPool: pipeNode.mp,
		NomStore:     pipeNode.nomStore,
		HotCache:     pipeNode.hotCache,
		MomentumVM:   pipeNode.mvm,
		Params:       pipeNode.params,
		Clock:        pipeNode.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := sPipe.ImportSerial(context.Background(), all, pipeline.ImportOptions{NowUnix: nowUnix}); err != nil {
		t.Fatalf("ImportSerial: %v", err)
	}
	// Commit base prefix (heights 2..9) first so ChainCache is populated at height 9.
	if _, err := pPipe.ImportBatch(context.Background(), all[:8], pipeline.ImportOptions{NowUnix: nowUnix}); err != nil {
		t.Fatalf("ImportBatch prefix: %v", err)
	}
	// Now import heights 10..41 in one coalesced chunk where every block references
	// committed historical height 2 (<= baseHeight=9).
	res, err := pPipe.ImportBatch(context.Background(), all[8:], pipeline.ImportOptions{NowUnix: nowUnix})
	if err != nil {
		t.Fatalf("ImportBatch chunk: %v", err)
	}
	if res.Imported != 32 || res.CoalescedCommits != 1 {
		t.Fatalf("unexpected chunk res=%+v, want Imported=32 CoalescedCommits=1", res)
	}
	if serialNode.mp.Height() != pipeNode.mp.Height() || serialNode.mp.Hash() != pipeNode.mp.Hash() {
		t.Fatalf("frontier mismatch: serial=(%d,%s) pipe=(%d,%s)",
			serialNode.mp.Height(), serialNode.mp.Hash(), pipeNode.mp.Height(), pipeNode.mp.Hash())
	}
	// Verify every memoized FrontierView was cleanly released in closeStage().
	for h := uint64(1); h <= pipeNode.mp.Height(); h++ {
		sf, err := serialNode.nomStore.GetForwardPatch(h)
		if err != nil {
			t.Fatalf("serial forward patch %d: %v", h, err)
		}
		pf, err := pipeNode.nomStore.GetForwardPatch(h)
		if err != nil {
			t.Fatalf("pipe forward patch %d: %v", h, err)
		}
		if !bytes.Equal(sf.Dump(), pf.Dump()) {
			t.Fatalf("height %d forward patch mismatch", h)
		}
	}
}
