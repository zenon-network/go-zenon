package node

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/points"
	"github.com/zenon-network/go-zenon-v1/internal/genesis"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/storage/pebble"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

type rollbackTestFixture struct {
	dataDir   string
	genCfg    *genesis.GenesisConfig
	pillar    *wallet.KeyPair
	spork     *wallet.KeyPair
	alice     *wallet.KeyPair
	bob       *wallet.KeyPair
	genesisTs int64
	hashes    map[uint64]types.Hash
	balances  map[uint64]common.Uint256 // alice ZNN balance after each height
	lastSlot  uint64
}

func newRollbackTestFixture(t *testing.T, targetHeight uint64, sendAtHeights map[uint64]uint64) *rollbackTestFixture {
	t.Helper()

	dir := t.TempDir()
	pillarKP := NewDeterministicKeyPair(0x11)
	sporkKP := NewDeterministicKeyPair(0x22)
	aliceKP := NewDeterministicKeyPair(0x33)
	bobKP := NewDeterministicKeyPair(0x44)
	genesisTs := int64(1_700_000_000)

	genCfg, err := BuildTestGenesis(777, genesisTs, []*wallet.KeyPair{pillarKP}, sporkKP, []*wallet.KeyPair{aliceKP, bobKP}, nil)
	if err != nil {
		t.Fatalf("BuildTestGenesis: %v", err)
	}

	clk := common.NewMockClock(time.Unix(genesisTs, 0).UTC())
	mn, err := NewMockNode(context.Background(), MockNodeOptions{
		Name:          "rollback-fixture",
		DataPath:      dir,
		GenesisConfig: genCfg,
		ProducerKey:   pillarKP,
		Clock:         clk,
		DisableP2P:    true,
		EnableRPC:     false,
	})
	if err != nil {
		t.Fatalf("NewMockNode: %v", err)
	}

	fx := &rollbackTestFixture{
		dataDir:   dir,
		genCfg:    genCfg,
		pillar:    pillarKP,
		spork:     sporkKP,
		alice:     aliceKP,
		bob:       bobKP,
		genesisTs: genesisTs,
		hashes:    make(map[uint64]types.Hash, targetHeight),
		balances:  make(map[uint64]common.Uint256, targetHeight),
	}

	readAliceZNN := func(n *Node) common.Uint256 {
		as, rel := n.AccountPool().GetFrontierAccountStore(aliceKP.Address)
		defer rel()
		bal, bErr := as.GetBalance(types.ZnnTokenStandard)
		if bErr != nil {
			t.Fatalf("GetBalance: %v", bErr)
		}
		return bal
	}

	fx.hashes[1] = mn.MomentumPool().Hash()
	fx.balances[1] = readAliceZNN(mn.Node)

	ctx := context.Background()
	slotTs := uint64(genesisTs)
	for h := uint64(2); h <= targetHeight; h++ {
		if amt, ok := sendAtHeights[h]; ok {
			blk, err := mn.BuildSignedUserSend(aliceKP, bobKP.Address, types.ZnnTokenStandard, common.FromUint64(amt), nil, 21000)
			if err != nil {
				t.Fatalf("BuildSignedUserSend at h=%d: %v", h, err)
			}
			if err := mn.submitExternalTx(ctx, blk); err != nil {
				t.Fatalf("submitExternalTx at h=%d: %v", h, err)
			}
		}

		slotTs += election.DefaultBlockTimeSec
		clk.Set(time.Unix(int64(slotTs)+1, 0).UTC())
		res, err := mn.ProduceSlotAt(ctx, slotTs)
		if err != nil {
			t.Fatalf("ProduceSlotAt(h=%d ts=%d): %v", h, slotTs, err)
		}
		if res == nil || res.Detailed == nil || res.Detailed.Momentum == nil || res.Detailed.Momentum.Height != h {
			t.Fatalf("ProduceSlotAt(h=%d): unexpected result %+v", h, res)
		}
		fx.hashes[h] = res.Detailed.Momentum.Hash
		fx.balances[h] = readAliceZNN(mn.Node)
		fx.lastSlot = slotTs
	}

	// Materialize period points & elections into consensusDB for completed ticks.
	ms, rel := mn.MomentumPool().GetFrontierMomentumStore()
	if ms != nil {
		ticker := mn.Consensus().EpochTicker()
		if lastTick, err := ticker.ToTick(fx.lastSlot); err == nil {
			for tick := uint64(0); tick <= lastTick; tick++ {
				if _, err := mn.PointStore().GetPeriodPoint(ms, tick); err != nil {
					rel()
					t.Fatalf("GetPeriodPoint(%d): %v", tick, err)
				}
			}
		}
		rel()
	}

	if err := mn.Stop(); err != nil {
		t.Fatalf("Stop fixture node: %v", err)
	}
	return fx
}

func testRollbackConfig(dataDir string) *Config {
	cfg := DefaultConfig()
	cfg.DataPath = dataDir
	cfg.SharedCacheBytes = 4 << 20
	return cfg
}

func TestRollbackEndToEndStateBalancesConsensusAndRestart(t *testing.T) {
	// Produce 35 momentums (crosses tick 0 -> tick 1 at 300s = 30 slots),
	// with user sends at heights 5, 10, 20, 30 so balances mutate across heights.
	fx := newRollbackTestFixture(t, 35, map[uint64]uint64{
		5:  1_000,
		10: 2_000,
		20: 4_000,
		30: 8_000,
	})

	// 1. Dry-run to height 12 must validate everything and mutate nothing.
	dryRes, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 12,
		DryRun:       true,
	})
	if err != nil {
		t.Fatalf("Rollback dry-run: %v", err)
	}
	if !dryRes.DryRun || dryRes.NoOp || dryRes.FromHeight != 35 || dryRes.TargetHeight != 12 ||
		dryRes.CurrentHeight != 35 || dryRes.RolledBack != 0 || dryRes.TargetHash != fx.hashes[12] ||
		dryRes.CacheAction != CacheActionPopped || dryRes.ConsensusAction != ConsensusActionPruned {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}

	// 2. Real rollback using --blocks 23 (35 -> 12) with small chunk size (5) and compaction.
	var progressSteps []RollbackProgress
	res, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		Blocks:    23,
		ChunkSize: 5,
		Compact:   true,
		OnProgress: func(p RollbackProgress) {
			progressSteps = append(progressSteps, p)
		},
	})
	if err != nil {
		t.Fatalf("Rollback(blocks=23): %v", err)
	}
	if res.FromHeight != 35 || res.TargetHeight != 12 || res.CurrentHeight != 12 ||
		res.CurrentHash != fx.hashes[12] || res.RolledBack != 23 || res.ChunksCompleted != 5 ||
		res.CacheAction != CacheActionPopped || res.CacheFromHeight != 35 || res.CacheToHeight != 12 ||
		res.ConsensusAction != ConsensusActionPruned || !res.Compacted {
		t.Fatalf("unexpected rollback result: %+v", res)
	}
	if len(progressSteps) != 5 || progressSteps[len(progressSteps)-1].CurrentHeight != 12 {
		t.Fatalf("unexpected progress callbacks: %+v", progressSteps)
	}

	// Verify consensus DB pruned tick 0 (unfinished at height 12, ts = T0 + 110s < T0 + 300s),
	// while keeping hash-keyed ElectionStore entries ([0x0a]) intact.
	consDB, err := pebble.Open(filepath.Join(fx.dataDir, "consensus"), pebble.Config{ReadOnly: true})
	if err != nil {
		t.Fatalf("open consensus DB: %v", err)
	}
	pk0 := points.PeriodPointKey(0)
	if _, closer, err := consDB.Get(pk0[:]); !errors.Is(err, pebble.ErrNotFound) {
		if closer != nil {
			_ = closer.Close()
		}
		t.Fatalf("period point tick 0 still present after rollback to height 12: err=%v", err)
	}
	elecIt, err := consDB.NewIter([]byte{election.PrefixElectionResult}, []byte{election.PrefixElectionResult + 1})
	if err != nil {
		t.Fatalf("NewIter elections: %v", err)
	}
	hasElection := elecIt.First()
	_ = elecIt.Close()
	if !hasElection {
		t.Fatalf("expected hash-keyed election records ([0x0a]) to be retained after consensus prune")
	}
	_ = consDB.Close()

	// 3. Re-running rollback to height 12 is a clean no-op.
	noopRes, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 12,
	})
	if err != nil {
		t.Fatalf("no-op Rollback(12): %v", err)
	}
	if !noopRes.NoOp || noopRes.RolledBack != 0 || noopRes.CurrentHeight != 12 ||
		noopRes.CacheAction != CacheActionAlreadyAligned || noopRes.ConsensusAction != ConsensusActionUnchanged {
		t.Fatalf("unexpected no-op result: %+v", noopRes)
	}

	// 4. Restart a real MockNode WITHOUT GenesisFile, verify exact height 12,
	//    exact Alice balance at height 12, ChainCache at height 12, AND produce
	//    a brand new momentum 13' on a diverging branch!
	clk := common.NewMockClock(time.Unix(fx.genesisTs+120, 0).UTC())
	reopened, err := NewMockNode(context.Background(), MockNodeOptions{
		Name:        "reopened",
		DataPath:    fx.dataDir,
		ProducerKey: fx.pillar,
		Clock:       clk,
		DisableP2P:  true,
		EnableRPC:   false,
	})
	if err != nil {
		t.Fatalf("restart MockNode after rollback: %v", err)
	}
	defer func() { _ = reopened.Stop() }()

	if reopened.MomentumPool().Height() != 12 || reopened.MomentumPool().Hash() != fx.hashes[12] {
		t.Fatalf("reopened frontier = (%d, %s), want (12, %s)",
			reopened.MomentumPool().Height(), reopened.MomentumPool().Hash(), fx.hashes[12])
	}
	if reopened.ChainCache().Height() != 12 || reopened.ChainCache().Hash() != fx.hashes[12] {
		t.Fatalf("reopened ChainCache = (%d, %s), want (12, %s)",
			reopened.ChainCache().Height(), reopened.ChainCache().Hash(), fx.hashes[12])
	}
	as, rel := reopened.AccountPool().GetFrontierAccountStore(fx.alice.Address)
	gotBal, err := as.GetBalance(types.ZnnTokenStandard)
	rel()
	if err != nil {
		t.Fatalf("GetBalance after rollback: %v", err)
	}
	if gotBal != fx.balances[12] {
		t.Fatalf("alice ZNN balance at height 12 = %s, want %s", gotBal, fx.balances[12])
	}

	// Produce height 13 on a new slot timestamp (diverging from original height 13).
	newSlot := uint64(fx.genesisTs) + 20*election.DefaultBlockTimeSec
	clk.Set(time.Unix(int64(newSlot)+1, 0).UTC())
	prod, err := reopened.ProduceSlotAt(context.Background(), newSlot)
	if err != nil {
		t.Fatalf("ProduceSlotAt new height 13: %v", err)
	}
	if prod == nil || prod.Detailed == nil || prod.Detailed.Momentum == nil ||
		prod.Detailed.Momentum.Height != 13 || prod.Detailed.Momentum.Hash == fx.hashes[13] {
		t.Fatalf("expected new diverging height 13 momentum, got %+v", prod)
	}
}

func TestRollbackDeepExceedingCacheWindowResetAndRebuild(t *testing.T) {
	// Produce 115 momentums (> cache.RollbackCacheSize = 100).
	fx := newRollbackTestFixture(t, 115, map[uint64]uint64{
		3:   500,
		110: 9_000,
	})

	// 1. Dry-run to height 5 (110 blocks > 100 cache window) plans CacheActionReset.
	dryReset, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 5,
		DryRun:       true,
	})
	if err != nil {
		t.Fatalf("dry-run reset: %v", err)
	}
	if dryReset.CacheAction != CacheActionReset || dryReset.CacheFromHeight != 115 || dryReset.CacheToHeight != 0 {
		t.Fatalf("dry-run cache plan = (%s, %d -> %d), want (reset, 115 -> 0)",
			dryReset.CacheAction, dryReset.CacheFromHeight, dryReset.CacheToHeight)
	}

	// Dry-run with RebuildCache=true plans CacheActionRebuilt.
	dryRebuild, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 5,
		DryRun:       true,
		RebuildCache: true,
	})
	if err != nil {
		t.Fatalf("dry-run rebuild: %v", err)
	}
	if dryRebuild.CacheAction != CacheActionRebuilt || dryRebuild.CacheToHeight != 5 {
		t.Fatalf("dry-run rebuild plan = (%s, to %d), want (rebuilt, 5)",
			dryRebuild.CacheAction, dryRebuild.CacheToHeight)
	}

	// 2. Roll back 115 -> 5 without RebuildCache: cache resets to 0 and next Node.Start rebuilds automatically.
	res, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 5,
		ChunkSize:    17,
	})
	if err != nil {
		t.Fatalf("Rollback(115 -> 5): %v", err)
	}
	if res.CurrentHeight != 5 || res.CurrentHash != fx.hashes[5] ||
		res.CacheAction != CacheActionReset || res.CacheToHeight != 0 {
		t.Fatalf("unexpected deep rollback result: %+v", res)
	}

	// Starting MockNode automatically rebuilds ChainCache to height 5!
	mn, err := NewMockNode(context.Background(), MockNodeOptions{
		Name:       "post-deep-rollback",
		DataPath:   fx.dataDir,
		DisableP2P: true,
	})
	if err != nil {
		t.Fatalf("NewMockNode after deep rollback: %v", err)
	}
	if mn.MomentumPool().Height() != 5 || mn.ChainCache().Height() != 5 || mn.ChainCache().Hash() != fx.hashes[5] {
		_ = mn.Stop()
		t.Fatalf("after auto-rebuild: mp=%d cache=(%d,%s) want 5/%s",
			mn.MomentumPool().Height(), mn.ChainCache().Height(), mn.ChainCache().Hash(), fx.hashes[5])
	}
	if err := mn.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	// 3. Roll all the way back to height 1 (genesis) with RebuildCache=true and restart!
	// First reset cache artificially so we exercise RebuildCache=true from empty cache too.
	cacheDB, err := pebble.Open(filepath.Join(fx.dataDir, "cache"), pebble.DefaultConfig(nil))
	if err != nil {
		t.Fatalf("open cache DB: %v", err)
	}
	cc, err := cache.NewChainCache(cacheDB.AsKVEngine())
	if err != nil {
		_ = cacheDB.Close()
		t.Fatalf("NewChainCache: %v", err)
	}
	if err := cc.Reset(); err != nil {
		t.Fatalf("cc.Reset: %v", err)
	}
	_ = cc.Close()
	_ = cacheDB.Close()

	resGen, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 1,
		RebuildCache: true,
	})
	if err != nil {
		t.Fatalf("Rollback(5 -> 1): %v", err)
	}
	if resGen.CurrentHeight != 1 || resGen.CurrentHash != fx.hashes[1] ||
		resGen.CacheAction != CacheActionRebuilt || resGen.CacheToHeight != 1 {
		t.Fatalf("unexpected genesis rollback result: %+v", resGen)
	}

	// Restart at height 1 with explicit GenesisConfig to confirm genesis binding & invariants pass!
	mnGen, err := NewMockNode(context.Background(), MockNodeOptions{
		Name:          "at-genesis",
		DataPath:      fx.dataDir,
		GenesisConfig: fx.genCfg,
		DisableP2P:    true,
	})
	if err != nil {
		t.Fatalf("restart at genesis height 1: %v", err)
	}
	defer func() { _ = mnGen.Stop() }()
	if mnGen.MomentumPool().Height() != 1 || mnGen.MomentumPool().Hash() != fx.hashes[1] {
		t.Fatalf("genesis frontier = (%d, %s), want (1, %s)",
			mnGen.MomentumPool().Height(), mnGen.MomentumPool().Hash(), fx.hashes[1])
	}
}

func TestRollbackCachePrefixPreservedAndDivergedReset(t *testing.T) {
	fx := newRollbackTestFixture(t, 12, nil)

	// Pop cache ahead of time to height 4 (a valid prefix of target height 8).
	cacheDB, err := pebble.Open(filepath.Join(fx.dataDir, "cache"), pebble.DefaultConfig(nil))
	if err != nil {
		t.Fatalf("open cache DB: %v", err)
	}
	cc, err := cache.NewChainCache(cacheDB.AsKVEngine())
	if err != nil {
		_ = cacheDB.Close()
		t.Fatalf("NewChainCache: %v", err)
	}
	if err := cc.PopTo(4); err != nil {
		t.Fatalf("cache PopTo(4): %v", err)
	}
	_ = cc.Close()
	_ = cacheDB.Close()

	res, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 8,
	})
	if err != nil {
		t.Fatalf("Rollback(12 -> 8): %v", err)
	}
	if res.CacheAction != CacheActionKeptPrefix || res.CacheFromHeight != 4 || res.CacheToHeight != 4 {
		t.Fatalf("expected kept-prefix at height 4, got (%s, %d -> %d)",
			res.CacheAction, res.CacheFromHeight, res.CacheToHeight)
	}

	// Now corrupt cache by adding a diverging height 5 with wrong hash, and roll back 8 -> 6.
	cacheDB, err = pebble.Open(filepath.Join(fx.dataDir, "cache"), pebble.DefaultConfig(nil))
	if err != nil {
		t.Fatalf("reopen cache DB: %v", err)
	}
	cc, err = cache.NewChainCache(cacheDB.AsKVEngine())
	if err != nil {
		_ = cacheDB.Close()
		t.Fatalf("NewChainCache: %v", err)
	}
	var badHash types.Hash
	badHash[0] = 0xde
	badHash[1] = 0xad
	if err := cc.Add(5, badHash, storage.NewPatch()); err != nil {
		t.Fatalf("cache Add diverging height 5: %v", err)
	}
	_ = cc.Close()
	_ = cacheDB.Close()

	resDiv, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 6,
	})
	if err != nil {
		t.Fatalf("Rollback(8 -> 6) with diverged cache: %v", err)
	}
	if resDiv.CacheAction != CacheActionReset || resDiv.CacheToHeight != 0 {
		t.Fatalf("expected diverged cache reset, got (%s, to %d)", resDiv.CacheAction, resDiv.CacheToHeight)
	}
}

func TestRollbackCancellationResumesCleanly(t *testing.T) {
	fx := newRollbackTestFixture(t, 20, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Cancel right after the first chunk (20 -> 16).
	partialRes, err := Rollback(ctx, testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 4,
		ChunkSize:    4,
		OnProgress: func(p RollbackProgress) {
			if p.ChunksCompleted == 1 {
				cancel()
			}
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if partialRes == nil || partialRes.CurrentHeight != 16 || partialRes.CurrentHash != fx.hashes[16] ||
		partialRes.RolledBack != 4 || partialRes.ChunksCompleted != 1 {
		t.Fatalf("unexpected partial result on cancel: %+v", partialRes)
	}

	// Re-run with same target height 4 -> resumes cleanly from 16 -> 4.
	resumed, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 4,
		ChunkSize:    4,
	})
	if err != nil {
		t.Fatalf("resumed Rollback(16 -> 4): %v", err)
	}
	if resumed.FromHeight != 16 || resumed.CurrentHeight != 4 || resumed.CurrentHash != fx.hashes[4] ||
		resumed.RolledBack != 12 || resumed.ChunksCompleted != 3 || resumed.CacheAction != CacheActionPopped {
		t.Fatalf("unexpected resumed result: %+v", resumed)
	}
}

func TestRollbackSafetyGuardsAndErrors(t *testing.T) {
	t.Run("missing_data_dir_not_created", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		_, err := Rollback(context.Background(), testRollbackConfig(missing), RollbackOptions{TargetHeight: 1})
		if !errors.Is(err, ErrNoChainData) {
			t.Fatalf("missing dir err = %v, want ErrNoChainData", err)
		}
		if _, statErr := os.Stat(missing); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("Rollback created missing directory %q!", missing)
		}
	})

	t.Run("missing_nom_subdir", func(t *testing.T) {
		dir := t.TempDir()
		_, err := Rollback(context.Background(), testRollbackConfig(dir), RollbackOptions{TargetHeight: 1})
		if !errors.Is(err, ErrNoChainData) {
			t.Fatalf("missing nom dir err = %v, want ErrNoChainData", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, LockFilename)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("Rollback created .lock in directory without nom DB!")
		}
	})

	t.Run("empty_nom_db", func(t *testing.T) {
		dir := t.TempDir()
		nomDB, err := pebble.Open(filepath.Join(dir, "nom"), pebble.DefaultConfig(nil))
		if err != nil {
			t.Fatalf("open empty nom DB: %v", err)
		}
		_ = nomDB.Close()

		_, err = Rollback(context.Background(), testRollbackConfig(dir), RollbackOptions{TargetHeight: 1})
		if !errors.Is(err, ErrEmptyChain) {
			t.Fatalf("empty nom err = %v, want ErrEmptyChain", err)
		}
	})

	t.Run("refuses_while_node_running", func(t *testing.T) {
		dir := t.TempDir()
		p1 := NewDeterministicKeyPair(0x61)
		sporkKP := NewDeterministicKeyPair(0x62)
		genCfg, err := BuildTestGenesis(888, 1_700_000_000, []*wallet.KeyPair{p1}, sporkKP, nil, nil)
		if err != nil {
			t.Fatalf("BuildTestGenesis: %v", err)
		}
		mn, err := NewMockNode(context.Background(), MockNodeOptions{
			Name:          "locked-node",
			DataPath:      dir,
			GenesisConfig: genCfg,
			DisableP2P:    true,
		})
		if err != nil {
			t.Fatalf("NewMockNode: %v", err)
		}
		defer func() { _ = mn.Stop() }()

		for _, dry := range []bool{false, true} {
			_, err := Rollback(context.Background(), testRollbackConfig(dir), RollbackOptions{
				TargetHeight: 1,
				DryRun:       dry,
			})
			if !errors.Is(err, ErrDataDirLocked) {
				t.Fatalf("dry=%v locked node err = %v, want ErrDataDirLocked", dry, err)
			}
		}
	})

	t.Run("option_and_bound_validation", func(t *testing.T) {
		fx := newRollbackTestFixture(t, 5, nil)
		cfg := testRollbackConfig(fx.dataDir)

		if _, err := Rollback(context.Background(), nil, RollbackOptions{TargetHeight: 1}); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("nil cfg err = %v, want ErrInvalidConfig", err)
		}
		if _, err := Rollback(context.Background(), cfg, RollbackOptions{}); !errors.Is(err, ErrInvalidRollbackTarget) {
			t.Fatalf("empty opts err = %v, want ErrInvalidRollbackTarget", err)
		}
		if _, err := Rollback(context.Background(), cfg, RollbackOptions{TargetHeight: 2, Blocks: 1}); !errors.Is(err, ErrInvalidRollbackTarget) {
			t.Fatalf("both target and blocks err = %v, want ErrInvalidRollbackTarget", err)
		}
		if _, err := Rollback(context.Background(), cfg, RollbackOptions{TargetHeight: 2, ChunkSize: MaxRollbackChunkSize + 1}); !errors.Is(err, ErrInvalidRollbackTarget) {
			t.Fatalf("oversized chunk err = %v, want ErrInvalidRollbackTarget", err)
		}
		if _, err := Rollback(context.Background(), cfg, RollbackOptions{Blocks: 5}); !errors.Is(err, ErrInvalidRollbackTarget) {
			t.Fatalf("blocks == height err = %v, want ErrInvalidRollbackTarget", err)
		}
		if _, err := Rollback(context.Background(), cfg, RollbackOptions{TargetHeight: 6}); !errors.Is(err, ErrRollbackTargetAboveFrontier) {
			t.Fatalf("target > height err = %v, want ErrRollbackTargetAboveFrontier", err)
		}
	})

	t.Run("preflight_corrupt_patch_leaves_nom_unmodified", func(t *testing.T) {
		fx := newRollbackTestFixture(t, 8, nil)

		// Delete rollback patch [0x77] for height 5 in nom DB.
		nomDB, err := pebble.Open(filepath.Join(fx.dataDir, "nom"), pebble.DefaultConfig(nil))
		if err != nil {
			t.Fatalf("open nom DB: %v", err)
		}
		var rk [9]byte
		rk[0] = storage.PrefixRollback
		binary.BigEndian.PutUint64(rk[1:9], 5)
		b := nomDB.NewBatch()
		if err := b.Delete(rk[:]); err != nil {
			t.Fatalf("Delete rollback patch 5: %v", err)
		}
		if err := b.Commit(true); err != nil {
			t.Fatalf("Commit: %v", err)
		}
		_ = b.Close()
		_ = nomDB.Close()

		// Attempting rollback to height 2 (chunkSize 2) MUST fail in pre-flight BEFORE popping 8->6!
		if _, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
			TargetHeight: 2,
			ChunkSize:    2,
		}); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("missing patch preflight err = %v, want ErrNotFound", err)
		}

		// Confirm frontier is still untouched at height 8!
		nomDB, err = pebble.Open(filepath.Join(fx.dataDir, "nom"), pebble.Config{ReadOnly: true})
		if err != nil {
			t.Fatalf("reopen nom DB: %v", err)
		}
		vs, err := storage.NewVersionedStore(nomDB.AsKVEngine(), nomVersionedOptions(nil))
		if err != nil {
			_ = nomDB.Close()
			t.Fatalf("NewVersionedStore: %v", err)
		}
		if vs.Height() != 8 || vs.Frontier().Hash != fx.hashes[8] {
			t.Fatalf("frontier mutated on preflight failure: (%d, %s), want (8, %s)",
				vs.Height(), vs.Frontier().Hash, fx.hashes[8])
		}
		_ = vs.Close()
		_ = nomDB.Close()
	})

	t.Run("empty_nom_dir_creates_no_files", func(t *testing.T) {
		dir := t.TempDir()
		nomDir := filepath.Join(dir, "nom")
		if err := os.MkdirAll(nomDir, 0o700); err != nil {
			t.Fatalf("MkdirAll nom: %v", err)
		}

		for _, dry := range []bool{false, true} {
			_, err := Rollback(context.Background(), testRollbackConfig(dir), RollbackOptions{
				TargetHeight: 1,
				DryRun:       dry,
			})
			if !errors.Is(err, ErrNoChainData) {
				t.Fatalf("dry=%v empty nom dir err = %v, want ErrNoChainData", dry, err)
			}
			entries, rErr := os.ReadDir(nomDir)
			if rErr != nil || len(entries) != 0 {
				t.Fatalf("dry=%v empty nom dir was populated: entries=%v err=%v", dry, entries, rErr)
			}
		}
	})

	t.Run("target_height_hash_meta_mismatch_fails_before_mutation", func(t *testing.T) {
		fx := newRollbackTestFixture(t, 6, nil)

		nomDB, err := pebble.Open(filepath.Join(fx.dataDir, "nom"), pebble.DefaultConfig(nil))
		if err != nil {
			t.Fatalf("open nom DB: %v", err)
		}
		var hk [11]byte
		hk[0] = storage.PrefixMetadata
		hk[1] = 0x00
		hk[2] = 'h'
		binary.BigEndian.PutUint64(hk[3:11], 3)
		var bogus [32]byte
		bogus[0] = 0xbe
		bogus[31] = 0xef
		b := nomDB.NewBatch()
		if err := b.Set(hk[:], bogus[:]); err != nil {
			t.Fatalf("Set bogus hash meta: %v", err)
		}
		if err := b.Commit(true); err != nil {
			t.Fatalf("Commit: %v", err)
		}
		_ = b.Close()
		_ = nomDB.Close()

		if _, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
			TargetHeight: 3,
		}); err == nil {
			t.Fatal("expected error for mismatched target height-hash metadata")
		}

		// Frontier must remain untouched at height 6.
		nomDB, err = pebble.Open(filepath.Join(fx.dataDir, "nom"), pebble.Config{ReadOnly: true})
		if err != nil {
			t.Fatalf("reopen nom DB: %v", err)
		}
		vs, err := storage.NewVersionedStore(nomDB.AsKVEngine(), nomVersionedOptions(nil))
		if err != nil {
			_ = nomDB.Close()
			t.Fatalf("NewVersionedStore: %v", err)
		}
		if vs.Height() != 6 || vs.Frontier().Hash != fx.hashes[6] {
			t.Fatalf("frontier mutated after target meta-hash mismatch: (%d, %s)", vs.Height(), vs.Frontier().Hash)
		}
		_ = vs.Close()
		_ = nomDB.Close()
	})
}

func TestRollbackLateCancelReRunReconcilesAuxAndCompacts(t *testing.T) {
	// Produce 115 momentums (> cache.RollbackCacheSize=100, > 1 tick so consensus has period points).
	fx := newRollbackTestFixture(t, 115, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Cancel on the FINAL chunk right as nom reaches targetHeight=5, BEFORE cache/consensus reconciliation runs!
	partial, err := Rollback(ctx, testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 5,
		ChunkSize:    55, // 2 chunks: 115->60, 60->5
		RebuildCache: true,
		Compact:      true,
		OnProgress: func(p RollbackProgress) {
			if p.CurrentHeight == p.TargetHeight {
				cancel()
			}
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled after final nom chunk, got %v", err)
	}
	if partial == nil || partial.CurrentHeight != 5 || partial.RolledBack != 110 {
		t.Fatalf("unexpected partial result: %+v", partial)
	}

	// Dry-run at target height 5 MUST report pending cache rebuild & consensus prune (NOT NoOp!).
	dryPlan, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 5,
		DryRun:       true,
		RebuildCache: true,
		Compact:      true,
	})
	if err != nil {
		t.Fatalf("dry-run resume at height 5: %v", err)
	}
	if dryPlan.NoOp || dryPlan.CacheAction != CacheActionRebuilt || dryPlan.CacheFromHeight != 115 ||
		dryPlan.CacheToHeight != 5 || dryPlan.ConsensusAction != ConsensusActionPruned ||
		!slices.Equal(dryPlan.CompactTargets, []string{"nom", "cache", "consensus"}) {
		t.Fatalf("unexpected dry-run resume plan: %+v", dryPlan)
	}

	// Re-running with TargetHeight=5, RebuildCache=true, Compact=true MUST reconcile cache, prune consensus, and compact all 3 DBs (including rebuilt cache after cc.Close)!
	resumed, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 5,
		RebuildCache: true,
		Compact:      true,
	})
	if err != nil {
		t.Fatalf("resume Rollback at height 5: %v", err)
	}
	if resumed.NoOp || resumed.RolledBack != 0 || resumed.CurrentHeight != 5 ||
		resumed.CacheAction != CacheActionRebuilt || resumed.CacheFromHeight != 115 || resumed.CacheToHeight != 5 ||
		resumed.ConsensusAction != ConsensusActionPruned || !resumed.Compacted ||
		!slices.Equal(resumed.CompactTargets, []string{"nom", "cache", "consensus"}) {
		t.Fatalf("unexpected resumed result: %+v", resumed)
	}

	// A subsequent re-run without Compact is now a genuine NoOp.
	noop, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 5,
	})
	if err != nil {
		t.Fatalf("post-reconcile Rollback(5): %v", err)
	}
	if !noop.NoOp || noop.CacheAction != CacheActionAlreadyAligned || noop.ConsensusAction != ConsensusActionUnchanged {
		t.Fatalf("expected clean no-op after reconciliation, got %+v", noop)
	}
}

func TestRollbackEmptyCacheAndConsensusDirs(t *testing.T) {
	fx := newRollbackTestFixture(t, 10, nil)

	// Wipe all files inside cache/ and consensus/ while leaving the empty directories in place.
	for _, sub := range []string{"cache", "consensus"} {
		dir := filepath.Join(fx.dataDir, sub)
		if err := os.RemoveAll(dir); err != nil {
			t.Fatalf("RemoveAll %s: %v", sub, err)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("MkdirAll %s: %v", sub, err)
		}
	}

	// 1. Dry-run must succeed (not fail with ErrDBDoesNotExist) and report absent aux DBs.
	dry, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 6,
		DryRun:       true,
	})
	if err != nil {
		t.Fatalf("dry-run with empty aux dirs: %v", err)
	}
	if dry.CacheAction != CacheActionAbsent || dry.ConsensusAction != ConsensusActionAbsent {
		t.Fatalf("dry-run empty aux actions = (%s, %s), want (absent, absent)", dry.CacheAction, dry.ConsensusAction)
	}

	// Dry-run with RebuildCache=true plans CacheActionRebuilt.
	dryRebuild, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 6,
		DryRun:       true,
		RebuildCache: true,
	})
	if err != nil {
		t.Fatalf("dry-run rebuild with empty cache dir: %v", err)
	}
	if dryRebuild.CacheAction != CacheActionRebuilt || dryRebuild.CacheToHeight != 6 {
		t.Fatalf("dry-run rebuild plan = (%s, to %d), want (rebuilt, 6)", dryRebuild.CacheAction, dryRebuild.CacheToHeight)
	}

	// 2. Real rollback without RebuildCache must succeed and NOT create Pebble files in empty cache/ or consensus/.
	res, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 6,
	})
	if err != nil {
		t.Fatalf("rollback with empty aux dirs: %v", err)
	}
	if res.CurrentHeight != 6 || res.CacheAction != CacheActionAbsent || res.ConsensusAction != ConsensusActionAbsent {
		t.Fatalf("unexpected rollback result with empty aux dirs: %+v", res)
	}
	for _, sub := range []string{"cache", "consensus"} {
		entries, rErr := os.ReadDir(filepath.Join(fx.dataDir, sub))
		if rErr != nil || len(entries) != 0 {
			t.Fatalf("empty %s/ dir was unexpectedly populated: entries=%v err=%v", sub, entries, rErr)
		}
	}

	// 3. Real rollback with RebuildCache=true initializes and rebuilds cache/ cleanly to height 4.
	resRebuilt, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 4,
		RebuildCache: true,
	})
	if err != nil {
		t.Fatalf("rollback with RebuildCache on empty cache dir: %v", err)
	}
	if resRebuilt.CurrentHeight != 4 || resRebuilt.CacheAction != CacheActionRebuilt || resRebuilt.CacheToHeight != 4 {
		t.Fatalf("unexpected rebuild result: %+v", resRebuilt)
	}
}

func TestRollbackConsensusEpochBoundaryCustomParamsAndRetention(t *testing.T) {
	// Custom fast consensus cadence: BlockTime=10s, NodeCount=3, RandCount=1,
	// ElectionTickSec=30s (3 slots/tick), EpochDurationSec=60s (2 ticks/epoch).
	genesisTs := int64(1_700_000_000)
	pCfg := common.AlphanetParams().Config()
	pCfg.ChainIdentifier = 779
	pCfg.GenesisTimestampSec = genesisTs
	pCfg.BlockTimeSec = 10
	pCfg.NodeCount = 3
	pCfg.RandCount = 1
	pCfg.ElectionTickSec = 30
	pCfg.EpochDurationSec = 60
	pCfg.TicksPerEpoch = 2
	pCfg.MomentumsPerEpoch = 6
	customParams, err := common.NewProtocolParams(pCfg)
	if err != nil {
		t.Fatalf("NewProtocolParams: %v", err)
	}

	dir := t.TempDir()
	pillarKP := NewDeterministicKeyPair(0x51)
	sporkKP := NewDeterministicKeyPair(0x52)
	genCfg, err := BuildTestGenesis(779, genesisTs, []*wallet.KeyPair{pillarKP}, sporkKP, nil, customParams)
	if err != nil {
		t.Fatalf("BuildTestGenesis: %v", err)
	}

	clk := common.NewMockClock(time.Unix(genesisTs, 0).UTC())
	mn, err := NewMockNode(context.Background(), MockNodeOptions{
		Name:          "custom-cadence-node",
		DataPath:      dir,
		GenesisConfig: genCfg,
		Params:        customParams,
		ProducerKey:   pillarKP,
		Clock:         clk,
		DisableP2P:    true,
	})
	if err != nil {
		t.Fatalf("NewMockNode: %v", err)
	}

	// Produce heights 2..16 (timestamps T0+10 .. T0+150 => ticks 0..5, epochs 0..2).
	ctx := context.Background()
	slotTs := uint64(genesisTs)
	for h := uint64(2); h <= 16; h++ {
		slotTs += 10
		clk.Set(time.Unix(int64(slotTs)+1, 0).UTC())
		if _, err := mn.ProduceSlotAt(ctx, slotTs); err != nil {
			_ = mn.Stop()
			t.Fatalf("ProduceSlotAt(%d): %v", h, err)
		}
	}

	// Materialize finished period points (ticks 0..4) and finished compound epoch points (epochs 0..1).
	ms, rel := mn.MomentumPool().GetFrontierMomentumStore()
	for tick := uint64(0); tick <= 4; tick++ {
		if pt, err := mn.PointStore().GetPeriodPoint(ms, tick); err != nil || pt == nil {
			rel()
			_ = mn.Stop()
			t.Fatalf("GetPeriodPoint(%d) = (%v, %v)", tick, pt, err)
		}
	}
	for ep := uint64(0); ep <= 1; ep++ {
		if epPt, err := mn.PointStore().GetCompoundPoint(ms, ep); err != nil || epPt == nil {
			rel()
			_ = mn.Stop()
			t.Fatalf("GetCompoundPoint(%d) = (%v, %v)", ep, epPt, err)
		}
	}
	rel()
	if err := mn.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	// Roll back to height 10 (ts = T0 + 90s):
	//   - custom cadence: targetTick = 90/30 = 3, targetEpoch = 90/60 = 1.
	//   - ticks 0, 1, 2 MUST be RETAINED; ticks 3, 4 MUST be PRUNED.
	//   - epoch 0 MUST be RETAINED; epoch 1 MUST be PRUNED.
	//   - election records [0x0a] MUST be RETAINED.
	res, err := Rollback(context.Background(), testRollbackConfig(dir), RollbackOptions{
		TargetHeight: 10,
		Params:       customParams,
	})
	if err != nil {
		t.Fatalf("Rollback with custom Params: %v", err)
	}
	if res.ConsensusAction != ConsensusActionPruned || res.CurrentHeight != 10 {
		t.Fatalf("unexpected custom-cadence rollback result: %+v", res)
	}

	consDB, err := pebble.Open(filepath.Join(dir, "consensus"), pebble.Config{ReadOnly: true})
	if err != nil {
		t.Fatalf("open consensus DB: %v", err)
	}
	defer func() { _ = consDB.Close() }()

	mustExist := func(key []byte, label string) {
		t.Helper()
		_, closer, err := consDB.Get(key)
		if err != nil {
			t.Fatalf("expected %s to be retained, got err=%v", label, err)
		}
		_ = closer.Close()
	}
	mustAbsent := func(key []byte, label string) {
		t.Helper()
		_, closer, err := consDB.Get(key)
		if !errors.Is(err, pebble.ErrNotFound) {
			if closer != nil {
				_ = closer.Close()
			}
			t.Fatalf("expected %s to be pruned, got err=%v", label, err)
		}
	}

	for _, keptTick := range []uint64{0, 1, 2} {
		k := points.PeriodPointKey(keptTick)
		mustExist(k[:], "period tick")
	}
	for _, prunedTick := range []uint64{3, 4} {
		k := points.PeriodPointKey(prunedTick)
		mustAbsent(k[:], "period tick")
	}
	ep0 := points.EpochPointKey(0)
	ep1 := points.EpochPointKey(1)
	mustExist(ep0[:], "epoch 0")
	mustAbsent(ep1[:], "epoch 1")

	elecIt, err := consDB.NewIter([]byte{election.PrefixElectionResult}, []byte{election.PrefixElectionResult + 1})
	if err != nil {
		t.Fatalf("NewIter elections: %v", err)
	}
	if !elecIt.First() {
		_ = elecIt.Close()
		t.Fatal("expected [0x0a] election records to be retained")
	}
	_ = elecIt.Close()
}

func hashTreeFiles(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	out := make(map[string][32]byte)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = sha256.Sum256(raw)
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir(%q): %v", root, err)
	}
	return out
}

func TestRollbackDryRunLeavesAllDBBytesIdentical(t *testing.T) {
	fx := newRollbackTestFixture(t, 12, map[uint64]uint64{5: 1000})

	before := make(map[string]map[string][32]byte, 3)
	for _, sub := range []string{"nom", "cache", "consensus"} {
		before[sub] = hashTreeFiles(t, filepath.Join(fx.dataDir, sub))
	}

	res, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 4,
		DryRun:       true,
		RebuildCache: true,
		Compact:      true,
	})
	if err != nil {
		t.Fatalf("DryRun Rollback: %v", err)
	}
	if !res.DryRun || res.RolledBack != 0 || res.CurrentHeight != 12 {
		t.Fatalf("unexpected dry-run result: %+v", res)
	}

	for _, sub := range []string{"nom", "cache", "consensus"} {
		after := hashTreeFiles(t, filepath.Join(fx.dataDir, sub))
		if len(after) != len(before[sub]) {
			t.Fatalf("%s file count changed during dry-run: before=%d after=%d", sub, len(before[sub]), len(after))
		}
		for rel, wantSum := range before[sub] {
			gotSum, ok := after[rel]
			if !ok {
				t.Fatalf("%s/%s disappeared during dry-run", sub, rel)
			}
			if gotSum != wantSum {
				t.Fatalf("%s/%s bytes mutated during dry-run", sub, rel)
			}
		}
	}
}

func assertTreeUnchanged(t *testing.T, root string, before map[string][32]byte, label string) {
	t.Helper()
	after := hashTreeFiles(t, root)
	if len(after) != len(before) {
		t.Fatalf("%s: file count changed: before=%d after=%d", label, len(before), len(after))
	}
	for rel, wantSum := range before {
		gotSum, ok := after[rel]
		if !ok {
			t.Fatalf("%s: file %s disappeared", label, rel)
		}
		if gotSum != wantSum {
			t.Fatalf("%s: file %s mutated", label, rel)
		}
	}
}

func TestRollbackPreflightRejectsEmptyAndIncompleteCanonicalInverseWithoutTouchingNomFiles(t *testing.T) {
	t.Run("empty_canonical_inverse_patch", func(t *testing.T) {
		fx := newRollbackTestFixture(t, 8, nil)

		// Replace height-8 inverse patch with an empty (0-byte) patch: valid generic
		// Patch encoding, but invalid canonical nom inverse (never restores [0x00] or
		// deletes [0x01]/[0x02]).
		nomDir := filepath.Join(fx.dataDir, "nom")
		nomDB, err := pebble.Open(nomDir, pebble.DefaultConfig(nil))
		if err != nil {
			t.Fatalf("open nom DB: %v", err)
		}
		var rk [9]byte
		rk[0] = storage.PrefixRollback
		binary.BigEndian.PutUint64(rk[1:9], 8)
		b := nomDB.NewBatch()
		if err := b.Set(rk[:], nil); err != nil {
			t.Fatalf("Set empty inverse: %v", err)
		}
		if err := b.Commit(true); err != nil {
			t.Fatalf("Commit: %v", err)
		}
		_ = b.Close()
		_ = nomDB.Close()

		beforeNom := hashTreeFiles(t, nomDir)
		_, err = Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
			TargetHeight: 7,
		})
		if !errors.Is(err, storage.ErrCorruptPatch) {
			t.Fatalf("empty canonical inverse err = %v, want ErrCorruptPatch", err)
		}
		// Because preflight opens nom read-only, EVERY file in nom/ (including WAL/OPTIONS) must be untouched!
		assertTreeUnchanged(t, nomDir, beforeNom, "nom after rejected empty inverse")
	})

	t.Run("incomplete_canonical_inverse_missing_height_index_delete", func(t *testing.T) {
		fx := newRollbackTestFixture(t, 8, nil)

		nomDir := filepath.Join(fx.dataDir, "nom")
		nomDB, err := pebble.Open(nomDir, pebble.DefaultConfig(nil))
		if err != nil {
			t.Fatalf("open nom DB: %v", err)
		}
		// Build a patch that restores [0x00] and deletes [0x01]||hash, but omits [0x02]||8.
		p := storage.NewPatch()
		p.Put([]byte{chain.KeyFrontierIdentifier}, nom.SerializeHashHeightProto(types.HashHeight{Hash: fx.hashes[7], Height: 7}))
		var hashKey [1 + types.HashSize]byte
		hashKey[0] = chain.PrefixHeightByHash
		h8 := fx.hashes[8]
		copy(hashKey[1:], h8[:])
		p.Delete(hashKey[:])

		var rk [9]byte
		rk[0] = storage.PrefixRollback
		binary.BigEndian.PutUint64(rk[1:9], 8)
		b := nomDB.NewBatch()
		if err := b.Set(rk[:], p.Dump()); err != nil {
			t.Fatalf("Set incomplete inverse: %v", err)
		}
		if err := b.Commit(true); err != nil {
			t.Fatalf("Commit: %v", err)
		}
		_ = b.Close()
		_ = nomDB.Close()

		beforeNom := hashTreeFiles(t, nomDir)
		_, err = Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
			TargetHeight: 7,
		})
		if !errors.Is(err, storage.ErrCorruptPatch) {
			t.Fatalf("incomplete canonical inverse err = %v, want ErrCorruptPatch", err)
		}
		assertTreeUnchanged(t, nomDir, beforeNom, "nom after rejected incomplete inverse")
	})
}

func TestRollbackSameHeightRetryRejectsUncertainLogicalFrontier(t *testing.T) {
	fx := newRollbackTestFixture(t, 6, nil)

	// Corrupt logical application frontier [0x55, 0x00] to point to height 5 while
	// VersionedStore's metadata frontier stays at height 6.
	nomDir := filepath.Join(fx.dataDir, "nom")
	nomDB, err := pebble.Open(nomDir, pebble.DefaultConfig(nil))
	if err != nil {
		t.Fatalf("open nom DB: %v", err)
	}
	b := nomDB.NewBatch()
	physFrontier := []byte{storage.PrefixFrontier, chain.KeyFrontierIdentifier}
	if err := b.Set(physFrontier, nom.SerializeHashHeightProto(types.HashHeight{Hash: fx.hashes[5], Height: 5})); err != nil {
		t.Fatalf("Set mismatched logical frontier: %v", err)
	}
	if err := b.Commit(true); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	_ = b.Close()
	_ = nomDB.Close()

	beforeNom := hashTreeFiles(t, nomDir)
	_, err = Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 6,
	})
	if !errors.Is(err, chain.ErrCanonicalStateUncertain) {
		t.Fatalf("same-height retry on uncertain frontier err = %v, want ErrCanonicalStateUncertain", err)
	}
	assertTreeUnchanged(t, nomDir, beforeNom, "nom after uncertain frontier check")
}

func TestRollbackAtTargetCompactResumesAuxCompactionAndSkipsAbsent(t *testing.T) {
	fx := newRollbackTestFixture(t, 10, nil)

	// First roll back cleanly without --compact (simulating reconciliation committed, compaction skipped/canceled).
	if _, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 6,
	}); err != nil {
		t.Fatalf("initial Rollback(10->6): %v", err)
	}

	// Dry-run at target height 6 with --compact must plan compaction for nom, cache, and consensus!
	dry, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 6,
		Compact:      true,
		DryRun:       true,
	})
	if err != nil {
		t.Fatalf("at-target compact dry-run: %v", err)
	}
	if dry.NoOp || !slices.Equal(dry.CompactTargets, []string{"nom", "cache", "consensus"}) {
		t.Fatalf("unexpected at-target compact dry-run: NoOp=%v CompactTargets=%v", dry.NoOp, dry.CompactTargets)
	}

	// Real at-target --compact run must compact nom, cache, and consensus!
	res, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 6,
		Compact:      true,
	})
	if err != nil {
		t.Fatalf("at-target compact run: %v", err)
	}
	if res.NoOp || !res.Compacted || !slices.Equal(res.CompactTargets, []string{"nom", "cache", "consensus"}) {
		t.Fatalf("unexpected at-target compact result: %+v", res)
	}

	// Now remove cache/ and consensus/ and verify at-target --compact compacts ONLY nom and never creates aux DBs.
	for _, sub := range []string{"cache", "consensus"} {
		if err := os.RemoveAll(filepath.Join(fx.dataDir, sub)); err != nil {
			t.Fatalf("RemoveAll %s: %v", sub, err)
		}
	}
	resNomOnly, err := Rollback(context.Background(), testRollbackConfig(fx.dataDir), RollbackOptions{
		TargetHeight: 6,
		Compact:      true,
	})
	if err != nil {
		t.Fatalf("at-target compact with absent aux: %v", err)
	}
	if !resNomOnly.Compacted || !slices.Equal(resNomOnly.CompactTargets, []string{"nom"}) {
		t.Fatalf("unexpected nom-only compact result: %+v", resNomOnly)
	}
	for _, sub := range []string{"cache", "consensus"} {
		if _, statErr := os.Stat(filepath.Join(fx.dataDir, sub)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("at-target compact unexpectedly created %s/", sub)
		}
	}
}
