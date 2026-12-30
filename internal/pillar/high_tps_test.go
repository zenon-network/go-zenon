package pillar

import (
	"context"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/storage/pebble"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

func deriveTestAccounts(t testing.TB, count int, offset uint32) []*wallet.KeyPair {
	t.Helper()
	ks, err := wallet.NewKeyStoreFromMnemonic("abstract affair idle position alien fluid board ordinary exist afraid chapter wood wood guide sun walnut crew perfect place firm poverty model side million")
	if err != nil {
		t.Fatalf("NewKeyStoreFromMnemonic: %v", err)
	}
	defer ks.Zeroize()

	out := make([]*wallet.KeyPair, count)
	for i := 0; i < count; i++ {
		kp, err := ks.DeriveForIndex(offset + uint32(i))
		if err != nil {
			t.Fatalf("DeriveForIndex(%d): %v", offset+uint32(i), err)
		}
		out[i] = kp
	}
	return out
}

func newHighTPSNode(t testing.TB, producer *wallet.KeyPair, funded []*wallet.KeyPair, vars pow.PlasmaVariables, usePebble bool) *dpNodeHarness {
	t.Helper()
	const genTs uint64 = 1_700_000_000
	sporkKP := deriveTestAccounts(t, 1, 9000)[0]
	params := common.AlphanetParams().WithGenesis(int64(genTs), sporkKP.Address)

	var nomEng, cacheEng storage.KVEngine
	var err error
	if usePebble {
		dir := t.TempDir()
		shared := pebble.NewSharedCache(32 << 20)
		nomCfg := pebble.DefaultConfig(shared)
		nomCfg.MemTableSize = 16 << 20
		nomDB, err := pebble.Open(filepath.Join(dir, "nom"), nomCfg)
		if err != nil {
			shared.Unref()
			t.Fatalf("pebble.Open nom: %v", err)
		}
		cacheCfg := pebble.DefaultConfig(shared)
		cacheCfg.MemTableSize = 4 << 20
		cacheDB, err := pebble.Open(filepath.Join(dir, "cache"), cacheCfg)
		if err != nil {
			_ = nomDB.Close()
			shared.Unref()
			t.Fatalf("pebble.Open cache: %v", err)
		}
		t.Cleanup(func() { shared.Unref() })
		nomEng = nomDB.AsKVEngine()
		cacheEng = cacheDB.AsKVEngine()
	} else {
		nomEng = storage.NewMemEngine()
		cacheEng = storage.NewMemEngine()
	}

	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	ap := chain.NewAccountPool(nomStore)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    nomStore,
		ChainCache:  cc,
		AccountPool: ap,
		Params:      params,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}

	sup := supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Registry:   supervisor.NewFullRegistry(params),
		Params:     params,
		ChainCache: cc,
	})
	mvm := supervisor.NewMomentumVM(sup)

	genPatch := storage.NewPatch()
	plasmaPref := chain.AccountStorePrefix(types.PlasmaContract)
	bal32 := common.FromUint64(1_000_000_000_000).ToBytes32()
	// Fuse 100,000 QSR per account (210,000,000 fused plasma) so each account can
	// comfortably sustain dozens of contiguous blocks even under elevated DP prices.
	fused32 := common.FromUint64(10_000_000_000_000).ToBytes32()
	for _, k := range funded {
		pref := chain.AccountStorePrefix(k.Address)
		balKey := make([]byte, len(pref)+1+types.ZTSSize)
		copy(balKey, pref[:])
		balKey[len(pref)] = chain.PrefixAccountBalance
		copy(balKey[len(pref)+1:], types.ZnnTokenStandard[:])
		genPatch.Put(balKey, bal32[:])

		zKey := chain.NomZnnBalanceKey(k.Address)
		genPatch.Put(zKey[:], bal32[:])

		fusedKey := make([]byte, len(plasmaPref)+2+types.AddressSize)
		copy(fusedKey, plasmaPref[:])
		fusedKey[len(plasmaPref)] = chain.PrefixAccountContractStorage
		fusedKey[len(plasmaPref)+1] = 0x02
		copy(fusedKey[len(plasmaPref)+2:], k.Address[:])
		genPatch.Put(fusedKey, fused32[:])
	}

	sporkRaw, err := chain.SporkRecord{
		ID:                types.DynamicPlasmaSpork,
		Name:              "DynamicPlasma",
		Description:       "High TPS benchmark",
		Activated:         true,
		EnforcementHeight: 0,
	}.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI spork: %v", err)
	}
	sporkKey := chain.NomSporkKey(types.DynamicPlasmaSpork)
	genPatch.Put(sporkKey[:], sporkRaw)

	k03 := plasma.PlasmaVariablesKey()
	varKey := make([]byte, len(plasmaPref)+1+len(k03))
	copy(varKey, plasmaPref[:])
	varKey[len(plasmaPref)] = chain.PrefixAccountContractStorage
	copy(varKey[len(plasmaPref)+1:], k03[:])
	genPatch.Put(varKey, vars.EncodeABI())

	genMom := &nom.Momentum{
		Version:         1,
		ChainIdentifier: params.ChainIdentifier(),
		Height:          1,
		TimestampUnix:   genTs,
		ChangesHash:     genPatch.PatchHash(),
		PublicKey:       append([]byte(nil), producer.Public...),
	}
	genMom.Hash = genMom.ComputeHash()
	sig, err := producer.Sign(genMom.Hash[:])
	if err != nil {
		t.Fatalf("sign genesis: %v", err)
	}
	genMom.Signature = sig[:]

	if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: genMom},
		Changes:  genPatch,
	}); err != nil {
		t.Fatalf("commit genesis: %v", err)
	}

	clk := common.NewMockClock(time.Unix(int64(genTs)+100_000, 0).UTC())
	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool: mp,
		NomStore:     nomStore,
		AccountPool:  ap,
		Supervisor:   sup,
		MomentumVM:   mvm,
		Params:       params,
		Clock:        clk,
		MinPeers:     1,
		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewProtocolManager: %v", err)
	}

	cs := NewContentSelector(ContentSelectorConfig{
		MomentumPool: mp,
		AccountPool:  ap,
		MomentumVM:   mvm,
		Params:       params,
	})

	return &dpNodeHarness{
		nomEng:   nomEng,
		nomStore: nomStore,
		cacheEng: cacheEng,
		cc:       cc,
		ap:       ap,
		mp:       mp,
		sup:      sup,
		mvm:      mvm,
		pm:       pm,
		cs:       cs,
		params:   params,
		clock:    clk,
		producer: producer,
		genesis:  genMom,
	}
}

func signSendTB(t testing.TB, chainID uint64, sender *wallet.KeyPair, to types.Address, prev, ma types.HashHeight, fused, amt uint64) *nom.AccountBlock {
	t.Helper()
	blk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      chainID,
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         prev.Hash,
		Height:               prev.Height + 1,
		MomentumAcknowledged: ma,
		Address:              sender.Address,
		ToAddress:            to,
		Amount:               common.FromUint64(amt),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          fused,
		PublicKey:            append([]byte(nil), sender.Public...),
	}
	blk.Hash = blk.ComputeHash()
	sig, err := sender.Sign(blk.Hash[:])
	if err != nil {
		t.Fatalf("sign send: %v", err)
	}
	blk.Signature = sig[:]
	return blk
}

// buildAccountChains builds totalBlocks valid user send AccountBlocks spread
// evenly across accounts (each account gets contiguous heights 1..k).
func buildAccountChains(t testing.TB, chainID uint64, accounts []*wallet.KeyPair, recipient types.Address, ma types.HashHeight, totalBlocks int, fused uint64) [][]*nom.AccountBlock {
	t.Helper()
	chains := make([][]*nom.AccountBlock, len(accounts))
	prevs := make([]types.HashHeight, len(accounts))
	for i := 0; i < totalBlocks; i++ {
		acctIdx := i % len(accounts)
		blk := signSendTB(t, chainID, accounts[acctIdx], recipient, prevs[acctIdx], ma, fused, 1)
		prevs[acctIdx] = blk.Identifier()
		chains[acctIdx] = append(chains[acctIdx], blk)
	}
	return chains
}

func TestHighTPS_1200BlocksMomentumBuildImportAndDynamicPlasma(t *testing.T) {
	const (
		numAccounts = 200
		totalBlocks = 1_200 // 6 contiguous sends per account across 200 accounts
		maxBase     = 25_200_000
	)

	profiles := []struct {
		name           string
		vars           pow.PlasmaVariables
		blockCount     int
		wantNextFusion uint64
		wantNextWork   uint64
		usePebble      bool
	}{
		{
			name: "stress_profile_1200_blocks_mem",
			vars: pow.PlasmaVariables{
				MaxBasePlasmaInMomentum: maxBase,
				FusedPlasmaTarget:       10_500_000,
				PowPlasmaTarget:         1_050_000,
				MaxPriceChangePercent:   10,
				PriceChangeDenominator:  20,
			},
			blockCount: totalBlocks,
			// usedFused = 1200 * 21_000 = 25_200_000; target = 10_500_000
			// diff = 14_700_000; n1 = floor(14_700_000 * 1000 / 10_500_000) = 1400
			// delta = floor(1400 / 20) = 70 -> NextFusionPrice = 1070 (< pMax 1100).
			wantNextFusion: 1070,
			wantNextWork:   pow.MinResourcePrice,
			usePebble:      false,
		},
		{
			name: "flat_profile_1000_blocks_floor_mem",
			vars: pow.PlasmaVariables{
				MaxBasePlasmaInMomentum: maxBase,
				FusedPlasmaTarget:       21_000_000,
				PowPlasmaTarget:         1_050_000,
				MaxPriceChangePercent:   10,
				PriceChangeDenominator:  20,
			},
			blockCount: 1_000,
			// usedFused = 1000 * 21_000 = 21_000_000 == FusedPlasmaTarget -> stays at floor 1000.
			wantNextFusion: 1000,
			wantNextWork:   pow.MinResourcePrice,
			usePebble:      false,
		},
		{
			name: "flat_profile_1200_blocks_cap_mem",
			vars: pow.PlasmaVariables{
				MaxBasePlasmaInMomentum: maxBase,
				FusedPlasmaTarget:       21_000_000,
				PowPlasmaTarget:         1_050_000,
				MaxPriceChangePercent:   10,
				PriceChangeDenominator:  20,
			},
			blockCount: totalBlocks,
			// usedFused = 1200 * 21_000 = 25_200_000; target = 21_000_000
			// diff = 4_200_000; n1 = floor(4_200_000 * 1000 / 21_000_000) = 200
			// delta = floor(200 / 20) = 10 -> NextFusionPrice = 1010.
			wantNextFusion: 1010,
			wantNextWork:   pow.MinResourcePrice,
			usePebble:      false,
		},
		{
			name: "stress_profile_1200_blocks_pebble_sync",
			vars: pow.PlasmaVariables{
				MaxBasePlasmaInMomentum: maxBase,
				FusedPlasmaTarget:       10_500_000,
				PowPlasmaTarget:         1_050_000,
				MaxPriceChangePercent:   10,
				PriceChangeDenominator:  20,
			},
			blockCount:     totalBlocks,
			wantNextFusion: 1070,
			wantNextWork:   pow.MinResourcePrice,
			usePebble:      true,
		},
	}

	producer := deriveTestAccounts(t, 1, 1)[0]
	recipient := deriveTestAccounts(t, 1, 2)[0]
	accounts := deriveTestAccounts(t, numAccounts, 100)

	for _, tc := range profiles {
		t.Run(tc.name, func(t *testing.T) {
			pillarNode := newHighTPSNode(t, producer, accounts, tc.vars, tc.usePebble)
			defer pillarNode.close()
			peerNode := newHighTPSNode(t, producer, accounts, tc.vars, tc.usePebble)
			defer peerNode.close()

			// Produce empty height-2 V2 momentum so Dynamic Plasma is active at frontier.
			_, m2 := pillarNode.produceNext(t)
			if _, err := peerNode.pm.ReorgManager().ApplyBatch(context.Background(), p2p.NodeID{0x01}, []*nom.DetailedMomentum{m2}); err != nil {
				t.Fatalf("peer import m2: %v", err)
			}
			ma := m2.Momentum.Identifier()

			// Build tc.blockCount signed user sends across 200 accounts.
			chains := buildAccountChains(t, pillarNode.params.ChainIdentifier(), accounts, recipient.Address, ma, tc.blockCount, pow.AccountBlockBasePlasma)

			// 1. Concurrent admission into AccountPool across 16 workers (simulating concurrent RPC + P2P ingestion).
			admitStart := time.Now()
			const workers = 16
			acctCh := make(chan int, numAccounts)
			for i := 0; i < numAccounts; i++ {
				acctCh <- i
			}
			close(acctCh)

			var wg sync.WaitGroup
			errCh := make(chan error, tc.blockCount)
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for idx := range acctCh {
						for _, blk := range chains[idx] {
							if err := pillarNode.pm.AdmitAccountBlock(context.Background(), blk); err != nil {
								errCh <- err
								return
							}
						}
					}
				}()
			}
			wg.Wait()
			close(errCh)
			for err := range errCh {
				t.Fatalf("AdmitAccountBlock: %v", err)
			}
			admitDur := time.Since(admitStart)

			// 2. Pillar SelectAndBuildMomentum + Commit timing vs BroadcastLatenessLimit (3s).
			pillarNode.mp.AcquireInsert()
			prev, err := pillarNode.mp.Frontier()
			if err != nil || prev == nil {
				pillarNode.mp.ReleaseInsert()
				t.Fatalf("Frontier: (%v, %v)", prev, err)
			}
			buildStart := time.Now()
			buildRes, err := pillarNode.cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
				SlotStartTime: time.Unix(int64(prev.TimestampUnix+10), 0).UTC(),
				ProducerKey:   producer,
				NowUnix:       uint64(pillarNode.clock.Now().Unix()),
			})
			buildDur := time.Since(buildStart)
			if err != nil {
				pillarNode.mp.ReleaseInsert()
				t.Fatalf("SelectAndBuildMomentum: %v", err)
			}

			commitStart := time.Now()
			ev, err := pillarNode.mp.AddMomentumTransactionDeferred(buildRes.Tx)
			commitDur := time.Since(commitStart)
			pillarNode.mp.ReleaseInsert()
			if err != nil {
				t.Fatalf("AddMomentumTransactionDeferred: %v", err)
			}
			ev.Notify()

			dm := buildRes.Tx.Detailed
			if got := len(dm.Momentum.Content); got != tc.blockCount {
				t.Fatalf("Content count = %d, want %d (skipped=%d)", got, tc.blockCount, len(buildRes.Selection.SkippedAddresses))
			}

			// 3. Exact Dynamic Plasma NextFusionPrice / NextWorkPrice check.
			if dm.Momentum.NextFusionPrice != tc.wantNextFusion {
				t.Fatalf("NextFusionPrice = %d, want %d", dm.Momentum.NextFusionPrice, tc.wantNextFusion)
			}
			if dm.Momentum.NextWorkPrice != tc.wantNextWork {
				t.Fatalf("NextWorkPrice = %d, want %d", dm.Momentum.NextWorkPrice, tc.wantNextWork)
			}

			// 4. Wire RLP and cumulative Protobuf sizes vs 8 MiB caps.
			rlpWire, err := dm.EncodeRLP()
			if err != nil {
				t.Fatalf("DetailedMomentum.EncodeRLP: %v", err)
			}
			var totalProto uint64
			for _, blk := range dm.AccountBlocks {
				pb, err := blk.SerializeProto()
				if err != nil {
					t.Fatalf("SerializeProto: %v", err)
				}
				totalProto += uint64(len(pb))
			}
			if uint64(len(rlpWire)) > MaxDetailedMomentumWireSize {
				t.Fatalf("RLP wire size %d exceeds MaxDetailedMomentumWireSize %d", len(rlpWire), MaxDetailedMomentumWireSize)
			}
			if totalProto > MaxMomentumContentBytes {
				t.Fatalf("Proto size %d exceeds MaxMomentumContentBytes %d", totalProto, MaxMomentumContentBytes)
			}

			// 5. Standalone VerifyMomentum + Peer ReorgManager.ApplyBatch import timing.
			peerMS, relPeerMS := peerNode.mp.GetFrontierMomentumStore()
			verifyStart := time.Now()
			vErr := verifier.VerifyMomentum(verifier.NewStoreContext(peerMS, peerNode.mp, nil, peerNode.params), dm, uint64(peerNode.clock.Now().Unix()))
			verifyDur := time.Since(verifyStart)
			relPeerMS()
			if vErr != nil {
				t.Fatalf("VerifyMomentum: %v", vErr)
			}

			importStart := time.Now()
			outcome, err := peerNode.pm.ReorgManager().ApplyBatch(context.Background(), p2p.NodeID{0x01}, []*nom.DetailedMomentum{dm})
			importDur := time.Since(importStart)
			if err != nil {
				t.Fatalf("peer ApplyBatch: %v", err)
			}
			if outcome.Imported != 1 || outcome.NewHeight != dm.Momentum.Height {
				t.Fatalf("unexpected import outcome: %+v", outcome)
			}

			totalProduce := buildDur + commitDur
			t.Logf(
				"[%s] blocks=%d admit(16w)=%s (%.0f tx/s) build=%s commit=%s totalProduce=%s verify=%s peerImport=%s rlp=%dB (%.1f%% of 8MiB) proto=%dB (%.1f%% of 8MiB) nextPF=%d nextPW=%d",
				tc.name,
				tc.blockCount,
				admitDur.Round(time.Millisecond),
				float64(tc.blockCount)/admitDur.Seconds(),
				buildDur.Round(time.Millisecond),
				commitDur.Round(time.Millisecond),
				totalProduce.Round(time.Millisecond),
				verifyDur.Round(time.Millisecond),
				importDur.Round(time.Millisecond),
				len(rlpWire), float64(len(rlpWire))*100/float64(MaxDetailedMomentumWireSize),
				totalProto, float64(totalProto)*100/float64(MaxMomentumContentBytes),
				dm.Momentum.NextFusionPrice,
				dm.Momentum.NextWorkPrice,
			)

			if totalProduce >= highTPSBuildBudget {
				t.Fatalf("build+commit took %s, exceeds %s budget (BroadcastLatenessLimit=%s)", totalProduce, highTPSBuildBudget, BroadcastLatenessLimit)
			}
		})
	}
}

// TestHighTPS_TwoMomentumSurgeAndDeepAccountChains exercises:
//  1. Two consecutive 1,200-block momentums under the stress profile (25.2M cap,
//     10.5M fused target): M3 steps NextFusionPrice 1000 -> 1070, and M4 at the
//     new pF=1070 floor (22,470 fused plasma/tx) steps NextFusionPrice 1070 -> 1144.
//  2. Concentrated deep account chains (3 accounts x 400 blocks = 1,200 blocks,
//     stressing AccountPool.GetAccountStore overlay replay near the 500/acct cap).
func TestHighTPS_TwoMomentumSurgeAndDeepAccountChains(t *testing.T) {
	vars := pow.PlasmaVariables{
		MaxBasePlasmaInMomentum: 25_200_000,
		FusedPlasmaTarget:       10_500_000,
		PowPlasmaTarget:         1_050_000,
		MaxPriceChangePercent:   10,
		PriceChangeDenominator:  20,
	}
	producer := deriveTestAccounts(t, 1, 1)[0]
	recipient := deriveTestAccounts(t, 1, 2)[0]

	t.Run("two_consecutive_1200_tx_surge_momentums", func(t *testing.T) {
		const (
			numAccounts = 200
			totalBlocks = 1_200
		)
		accounts := deriveTestAccounts(t, numAccounts, 400)
		node := newHighTPSNode(t, producer, accounts, vars, false)
		defer node.close()

		// Height 2 (empty V2 momentum, pF=1000).
		_, m2 := node.produceNext(t)
		ma2 := m2.Momentum.Identifier()

		// M3: 1,200 sends at pF=1000 (21,000 fused) -> NextFusionPrice = 1070.
		chains1 := buildAccountChains(t, node.params.ChainIdentifier(), accounts, recipient.Address, ma2, totalBlocks, pow.AccountBlockBasePlasma)
		prevs := make([]types.HashHeight, numAccounts)
		for i, ch := range chains1 {
			for _, blk := range ch {
				if err := node.pm.AdmitAccountBlock(context.Background(), blk); err != nil {
					t.Fatalf("M3 admit acct %d: %v", i, err)
				}
				prevs[i] = blk.Identifier()
			}
		}
		m3Start := time.Now()
		_, m3 := node.produceNext(t)
		m3Dur := time.Since(m3Start)
		if got := len(m3.Momentum.Content); got != totalBlocks {
			t.Fatalf("M3 Content = %d, want %d", got, totalBlocks)
		}
		if got := m3.Momentum.NextFusionPrice; got != 1070 {
			t.Fatalf("M3 NextFusionPrice = %d, want 1070", got)
		}

		// M4: 1,200 sends at pF=1070 (ceil(21_000 * 1070 / 1000) = 22,470 fused) -> NextFusionPrice = 1144.
		ma3 := m3.Momentum.Identifier()
		const fusedAt1070 uint64 = 22_470
		for i := 0; i < totalBlocks; i++ {
			acctIdx := i % numAccounts
			blk := signSendTB(t, node.params.ChainIdentifier(), accounts[acctIdx], recipient.Address, prevs[acctIdx], ma3, fusedAt1070, 1)
			prevs[acctIdx] = blk.Identifier()
			if err := node.pm.AdmitAccountBlock(context.Background(), blk); err != nil {
				t.Fatalf("M4 admit block %d: %v", i, err)
			}
		}
		buildStart := time.Now()
		_, m4 := node.produceNext(t)
		buildDur := time.Since(buildStart)
		if got := len(m4.Momentum.Content); got != totalBlocks {
			t.Fatalf("M4 Content = %d, want %d", got, totalBlocks)
		}
		// diff=14_700_000, n1=floor(14_700_000*1070/10_500_000)=1498, delta=floor(1498/20)=74 -> 1070+74=1144.
		if got := m4.Momentum.NextFusionPrice; got != 1144 {
			t.Fatalf("M4 NextFusionPrice = %d, want 1144", got)
		}
		if buildDur >= highTPSBuildBudget {
			t.Fatalf("M4 build+commit took %s, exceeds %s budget (BroadcastLatenessLimit=%s)", buildDur, highTPSBuildBudget, BroadcastLatenessLimit)
		}
		t.Logf("Consecutive 1,200-block surge: M3 (pF 1000->1070)=%s, M4 (pF 1070->1144)=%s", m3Dur.Round(time.Millisecond), buildDur.Round(time.Millisecond))
	})

	t.Run("deep_chains_3_accounts_x_400_blocks", func(t *testing.T) {
		const (
			numAccounts = 3
			totalBlocks = 1_200 // 400 contiguous uncommitted blocks per account (< MaxUncommittedBlocksPerAccount=500)
		)
		accounts := deriveTestAccounts(t, numAccounts, 700)
		node := newHighTPSNode(t, producer, accounts, vars, false)
		defer node.close()

		_, m2 := node.produceNext(t)
		chains := buildAccountChains(t, node.params.ChainIdentifier(), accounts, recipient.Address, m2.Momentum.Identifier(), totalBlocks, pow.AccountBlockBasePlasma)

		admitStart := time.Now()
		for i, ch := range chains {
			for _, blk := range ch {
				if err := node.pm.AdmitAccountBlock(context.Background(), blk); err != nil {
					t.Fatalf("deep admit acct %d: %v", i, err)
				}
			}
		}
		admitDur := time.Since(admitStart)

		buildStart := time.Now()
		_, m3 := node.produceNext(t)
		buildDur := time.Since(buildStart)
		if got := len(m3.Momentum.Content); got != totalBlocks {
			t.Fatalf("deep M3 Content = %d, want %d", got, totalBlocks)
		}
		t.Logf("Deep chains (3 accts x 400 blocks = 1,200): admit=%s build+commit=%s",
			admitDur.Round(time.Millisecond), buildDur.Round(time.Millisecond))
		if buildDur >= highTPSBuildBudget {
			t.Fatalf("deep chains build+commit took %s, exceeds %s budget", buildDur, highTPSBuildBudget)
		}
	})
}

func BenchmarkHighTPS_1200BlocksBuildAndImport(b *testing.B) {
	const (
		numAccounts = 200
		totalBlocks = 1_200
	)
	vars := pow.PlasmaVariables{
		MaxBasePlasmaInMomentum: 25_200_000,
		FusedPlasmaTarget:       10_500_000,
		PowPlasmaTarget:         1_050_000,
		MaxPriceChangePercent:   10,
		PriceChangeDenominator:  20,
	}
	producer := deriveTestAccounts(b, 1, 1)[0]
	recipient := deriveTestAccounts(b, 1, 2)[0]
	accounts := deriveTestAccounts(b, numAccounts, 100)

	var sumBuild, sumCommit, sumImport time.Duration
	var wireBytes int

	b.ResetTimer()
	for iter := 0; iter < b.N; iter++ {
		b.StopTimer()
		pillarNode := newHighTPSNode(b, producer, accounts, vars, false)
		peerNode := newHighTPSNode(b, producer, accounts, vars, false)

		pillarNode.mp.AcquireInsert()
		prev, _ := pillarNode.mp.Frontier()
		m2Res, err := pillarNode.cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
			SlotStartTime: time.Unix(int64(prev.TimestampUnix+10), 0).UTC(),
			ProducerKey:   producer,
			NowUnix:       uint64(pillarNode.clock.Now().Unix()),
		})
		if err != nil {
			pillarNode.mp.ReleaseInsert()
			b.Fatalf("m2 build: %v", err)
		}
		ev2, err := pillarNode.mp.AddMomentumTransactionDeferred(m2Res.Tx)
		pillarNode.mp.ReleaseInsert()
		if err != nil {
			b.Fatalf("m2 commit: %v", err)
		}
		ev2.Notify()
		if _, err := peerNode.pm.ReorgManager().ApplyBatch(context.Background(), p2p.NodeID{0x01}, []*nom.DetailedMomentum{m2Res.Tx.Detailed}); err != nil {
			b.Fatalf("peer m2: %v", err)
		}

		chains := buildAccountChains(b, pillarNode.params.ChainIdentifier(), accounts, recipient.Address, m2Res.Tx.Detailed.Momentum.Identifier(), totalBlocks, pow.AccountBlockBasePlasma)
		for _, ch := range chains {
			for _, blk := range ch {
				if err := pillarNode.pm.AdmitAccountBlock(context.Background(), blk); err != nil {
					b.Fatalf("admit: %v", err)
				}
			}
		}

		b.StartTimer()
		pillarNode.mp.AcquireInsert()
		prev3, _ := pillarNode.mp.Frontier()
		t0 := time.Now()
		res3, err := pillarNode.cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
			SlotStartTime: time.Unix(int64(prev3.TimestampUnix+10), 0).UTC(),
			ProducerKey:   producer,
			NowUnix:       uint64(pillarNode.clock.Now().Unix()),
		})
		if err != nil {
			pillarNode.mp.ReleaseInsert()
			b.Fatalf("m3 build: %v", err)
		}
		t1 := time.Now()
		ev3, err := pillarNode.mp.AddMomentumTransactionDeferred(res3.Tx)
		pillarNode.mp.ReleaseInsert()
		if err != nil {
			b.Fatalf("m3 commit: %v", err)
		}
		ev3.Notify()
		t2 := time.Now()

		if _, err := peerNode.pm.ReorgManager().ApplyBatch(context.Background(), p2p.NodeID{0x01}, []*nom.DetailedMomentum{res3.Tx.Detailed}); err != nil {
			b.Fatalf("peer m3: %v", err)
		}
		t3 := time.Now()
		b.StopTimer()

		sumBuild += t1.Sub(t0)
		sumCommit += t2.Sub(t1)
		sumImport += t3.Sub(t2)
		if iter == 0 {
			if raw, err := res3.Tx.Detailed.EncodeRLP(); err == nil {
				wireBytes = len(raw)
			}
		}
		pillarNode.close()
		peerNode.close()
	}

	b.ReportMetric(float64(sumBuild.Microseconds())/float64(b.N)/1000.0, "build-ms/op")
	b.ReportMetric(float64(sumCommit.Microseconds())/float64(b.N)/1000.0, "commit-ms/op")
	b.ReportMetric(float64(sumImport.Microseconds())/float64(b.N)/1000.0, "import-ms/op")
	b.ReportMetric(float64(wireBytes), "wire-bytes")
}

// TestBuildCandidatePreverifiedBlocksCapsExpandedDescendants verifies that
// buildCandidatePreverifiedBlocks counts expanded descendant targets against
// eagerCap and caps parallel preverification at <= eagerCap root+descendant
// targets without exceeding the bound (while keeping parallel preverification
// active rather than bailing out to an empty map).
func TestBuildCandidatePreverifiedBlocksCapsExpandedDescendants(t *testing.T) {
	// maxAccountBlocks=100 => eagerCap = 200.
	// Queue 70 root contract-receive blocks, each with 3 ContractSend
	// descendants => 70 * 4 = 280 > 200 expanded targets. Exactly 50 roots
	// (200 targets) fit atomically inside eagerCap=200.
	const (
		rootCount     = 70
		descPerRoot   = 3
		maxAcctBlocks = 100
		eagerCap      = maxAcctBlocks * 2
	)
	roots := make([]*nom.AccountBlock, rootCount)
	for i := 0; i < rootCount; i++ {
		descs := make([]*nom.AccountBlock, descPerRoot)
		for j := 0; j < descPerRoot; j++ {
			descs[j] = &nom.AccountBlock{
				BlockType: nom.BlockTypeContractSend,
				Height:    uint64(i*descPerRoot + j + 1),
			}
		}
		roots[i] = &nom.AccountBlock{
			BlockType:        nom.BlockTypeContractReceive,
			Height:           uint64(i + 1),
			DescendantBlocks: descs,
		}
	}
	contractQueues := []CandidateQueue{{Address: types.PlasmaContract, Blocks: roots}}
	pre := buildCandidatePreverifiedBlocks(context.Background(), contractQueues, nil, maxAcctBlocks, true, 1000, 1000, true)
	if len(pre) > eagerCap {
		t.Fatalf("expected eager preverification map <= eagerCap (%d), got %d entries", eagerCap, len(pre))
	}
	if runtime.GOMAXPROCS(0) > 1 && len(pre) != eagerCap {
		t.Fatalf("expected exactly %d preverified root+descendant targets (50 atomic roots * 4), got %d", eagerCap, len(pre))
	}
}

// TestHighTPS_DeepBacklog5000BlocksParallelPreverify verifies that when
// AccountPool holds a deep backlog (> eagerCap = 2,400 blocks at 120 TPS),
// buildCandidatePreverifiedBlocks still pre-verifies the top-priority eagerCap
// candidates in parallel instead of falling back to serial 1-core verification,
// and SelectAndBuildMomentum selects the highest-priced 1,200 blocks within budget.
func TestHighTPS_DeepBacklog5000BlocksParallelPreverify(t *testing.T) {
	const (
		numAccounts   = 200
		blocksPerAcct = 25 // 200 * 25 = 5,000 queued blocks (> 2,400 eagerCap)
		totalQueued   = numAccounts * blocksPerAcct
		wantSelected  = 1_200
	)
	vars, ok := pow.PlasmaVariablesForProfile(pow.PlasmaProfileFlat)
	if !ok {
		t.Fatal("missing flat plasma profile")
	}
	producer := deriveTestAccounts(t, 1, 1)[0]
	recipient := deriveTestAccounts(t, 1, 2)[0]
	accounts := deriveTestAccounts(t, numAccounts, 900)

	node := newHighTPSNode(t, producer, accounts, vars, false)
	defer node.close()

	_, m2 := node.produceNext(t)
	ma2 := m2.Momentum.Identifier()

	// Give accounts 0..99 a 2x fused plasma bid (42,000) on their first 6 blocks
	// (600 high-priority blocks) and floor bid (21,000) on all remaining 4,400 blocks.
	highPriority := make(map[types.Hash]struct{}, 600)
	prevs := make([]types.HashHeight, numAccounts)
	for acctIdx := 0; acctIdx < numAccounts; acctIdx++ {
		for step := 0; step < blocksPerAcct; step++ {
			fused := pow.AccountBlockBasePlasma
			if acctIdx < 100 && step < 6 {
				fused = pow.AccountBlockBasePlasma * 2
			}
			blk := signSendTB(t, node.params.ChainIdentifier(), accounts[acctIdx], recipient.Address, prevs[acctIdx], ma2, fused, 1)
			prevs[acctIdx] = blk.Identifier()
			if fused > pow.AccountBlockBasePlasma {
				highPriority[blk.Hash] = struct{}{}
			}
			if err := node.pm.AdmitAccountBlock(context.Background(), blk); err != nil {
				t.Fatalf("admit acct=%d step=%d: %v", acctIdx, step, err)
			}
		}
	}

	if got := node.ap.UncommittedBlockCount(); got != totalQueued {
		t.Fatalf("UncommittedBlockCount = %d, want %d", got, totalQueued)
	}

	// Directly verify buildCandidatePreverifiedBlocks does NOT bail out on 5,000 queued blocks.
	var userQueues []CandidateQueue
	for _, addr := range node.ap.GetAllUncommittedAddresses() {
		blks := node.ap.GetUncommittedAccountBlocksByAddress(addr)
		if len(blks) > 0 {
			userQueues = append(userQueues, CandidateQueue{Address: addr, Blocks: blks})
		}
	}
	pre := buildCandidatePreverifiedBlocks(context.Background(), nil, userQueues, wantSelected, true, 1000, 1000, true)
	const wantCap = wantSelected * 2 // 2,400
	if len(pre) > wantCap {
		t.Fatalf("preverified count = %d > eagerCap %d", len(pre), wantCap)
	}
	if runtime.GOMAXPROCS(0) > 1 && len(pre) != wantCap {
		t.Fatalf("expected deep backlog (5,000 queued) to preverify top %d blocks in parallel, got %d", wantCap, len(pre))
	}
	// Every one of the 600 high-priority blocks MUST be inside the eager preverified set.
	if runtime.GOMAXPROCS(0) > 1 {
		hits := 0
		for blk := range pre {
			if _, ok := highPriority[blk.Hash]; ok {
				hits++
			}
		}
		if hits != len(highPriority) {
			t.Fatalf("high-priority blocks in eager preverify set = %d, want %d", hits, len(highPriority))
		}
	}

	// Build + commit M3 from the 5,000-block backlog.
	start := time.Now()
	_, m3 := node.produceNext(t)
	dur := time.Since(start)
	if got := len(m3.Momentum.Content); got != wantSelected {
		t.Fatalf("M3 Content = %d, want %d", got, wantSelected)
	}
	highSelected := 0
	for _, hdr := range m3.Momentum.Content {
		if _, ok := highPriority[hdr.Hash]; ok {
			highSelected++
		}
	}
	if highSelected != len(highPriority) {
		t.Fatalf("selected high-priority blocks = %d, want all %d", highSelected, len(highPriority))
	}
	if dur >= highTPSBuildBudget {
		t.Fatalf("deep backlog (5,000 queued) build+commit took %s, exceeds %s budget", dur, highTPSBuildBudget)
	}
	t.Logf("Deep backlog (5,000 queued -> 1,200 selected): build+commit=%s, preverified=%d", dur.Round(time.Millisecond), len(pre))
}

// nopSealVerifier is a test-only engine.SealVerifier that accepts any producer
// seal for synthetic fixtures not produced by an elected pillar, while still
// enforcing momentum hash and Ed25519 signature verification in MomentumVM.
type nopSealVerifier struct{}

func (nopSealVerifier) VerifySeal(_ *chain.MomentumStore, _ *nom.Momentum) error { return nil }
func (nopSealVerifier) MaxReorgDepth(frontier, finalized uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontier, finalized)
}
