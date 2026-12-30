package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/genesis"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

func testRPCGetPlasmaVariables(t *testing.T, httpURL string) pow.PlasmaVariables {
	t.Helper()
	raw, err := callHTTPURL(httpURL, "embedded.plasma.getVariables", []any{})
	if err != nil {
		t.Fatalf("embedded.plasma.getVariables RPC: %v", err)
	}
	var resp struct {
		MaxBasePlasmaInMomentum uint64 `json:"MaxBasePlasmaInMomentum"`
		FusedPlasmaTarget       uint64 `json:"FusedPlasmaTarget"`
		PowPlasmaTarget         uint64 `json:"PowPlasmaTarget"`
		MaxPriceChangePercent   uint8  `json:"MaxPriceChangePercent"`
		PriceChangeDenominator  uint8  `json:"PriceChangeDenominator"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal getVariables (%s): %v", string(raw), err)
	}
	return pow.PlasmaVariables{
		MaxBasePlasmaInMomentum: resp.MaxBasePlasmaInMomentum,
		FusedPlasmaTarget:       resp.FusedPlasmaTarget,
		PowPlasmaTarget:         resp.PowPlasmaTarget,
		MaxPriceChangePercent:   resp.MaxPriceChangePercent,
		PriceChangeDenominator:  resp.PriceChangeDenominator,
	}
}

func enableDynamicPlasmaAtGenesis(cfg *genesis.GenesisConfig) {
	if cfg.SporkConfig == nil {
		cfg.SporkConfig = &genesis.SporkGenesisConfig{}
	}
	for _, sp := range cfg.SporkConfig.Sporks {
		if sp != nil && sp.Id == types.DynamicPlasmaSpork {
			sp.Activated = true
			sp.EnforcementHeight = 1
			return
		}
	}
	cfg.SporkConfig.Sporks = append(cfg.SporkConfig.Sporks, &genesis.SporkGenesisInfo{
		Id:                types.DynamicPlasmaSpork,
		Name:              "dynamic-plasma",
		Description:       "Dynamic Plasma enabled at height 1 for high-TPS testing",
		Activated:         true,
		EnforcementHeight: 1,
	})
}

// TestNodeHighTPSGenesisVariablesZeroCommands verifies that a fresh chain whose
// genesis.json sets PlasmaConfig.Variables boots directly at 120 TPS
// (25,200,000 MaxBasePlasmaInMomentum / 21,000,000 FusedPlasmaTarget) with zero
// CLI flags and zero Plasma.SetVariables transactions.
func TestNodeHighTPSGenesisVariablesZeroCommands(t *testing.T) {
	flatVars, ok := pow.PlasmaVariablesForProfile(pow.PlasmaProfileFlat)
	if !ok {
		t.Fatal("missing flat profile")
	}

	p1 := NewDeterministicKeyPair(0x11)
	sporkKP := NewDeterministicKeyPair(0x22)
	users := make([]*wallet.KeyPair, 10)
	for i := range users {
		users[i] = NewDeterministicKeyPair(byte(0x40 + i))
	}

	genCfg, err := BuildTestGenesis(73404, 1_700_000_000, []*wallet.KeyPair{p1}, sporkKP, users, nil)
	if err != nil {
		t.Fatalf("BuildTestGenesis: %v", err)
	}
	enableDynamicPlasmaAtGenesis(genCfg)
	genCfg.PlasmaConfig.Variables = genesis.PlasmaVariablesGenesisFromPow(flatVars)

	dir := t.TempDir()
	emptyPS := ""
	cfg := DefaultConfig()
	cfg.DataPath = dir
	cfg.WalletPath = filepath.Join(dir, "wallet")
	cfg.LogLevel = "error"
	cfg.RPC.EnableHTTP = true
	cfg.RPC.HTTPHost = "127.0.0.1"
	cfg.RPC.HTTPPort = 0
	cfg.RPC.EnableWS = false
	cfg.Net.PeerstoreDir = &emptyPS

	n, err := New(cfg, Options{
		GenesisConfig:       genCfg,
		ProducerKey:         p1,
		SharedCacheBytes:    4 << 20,
		PebbleMemTableBytes: 2 << 20,
		DisableP2P:          true,
		DisableDiscovery:    true,
		DisableAutoSlotLoop: true,
		LogWriter:           io.Discard,
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("node.Start: %v", err)
	}
	defer func() { _ = n.Stop() }()

	gotVars := testRPCGetPlasmaVariables(t, "http://"+n.HTTPAddr())
	if gotVars != flatVars {
		t.Fatalf("embedded.plasma.getVariables = %+v, want %+v", gotVars, flatVars)
	}
}

// TestNodeHighTPSPlasmaProfileNonAlphanetAndAlphanetGuard verifies:
//  1. A non-Alphanet node booted with Config.PlasmaProfile="flat" immediately
//     serves 120 TPS limits via embedded.plasma.getVariables and packs >200
//     user blocks into a single momentum with ZERO Plasma.SetVariables tx.
//  2. Starting a node with non-default Config.PlasmaProfile on Alphanet
//     (ChainIdentifier=1) fails closed with ErrAlphanetPlasmaProfileForbidden.
func TestNodeHighTPSPlasmaProfileNonAlphanetAndAlphanetGuard(t *testing.T) {
	flatVars, ok := pow.PlasmaVariablesForProfile(pow.PlasmaProfileFlat)
	if !ok {
		t.Fatal("missing flat profile")
	}

	p1 := NewDeterministicKeyPair(0x31)
	sporkKP := NewDeterministicKeyPair(0x32)
	const numUsers = 25
	users := make([]*wallet.KeyPair, numUsers)
	for i := range users {
		users[i] = NewDeterministicKeyPair(byte(0x70 + i))
	}
	recipient := NewDeterministicKeyPair(0xEE)

	// 1. Alphanet (ChainIdentifier=1) MUST refuse non-default PlasmaProfile.
	t.Run("alphanet_refuses_non_default_profile", func(t *testing.T) {
		alphanetGen, err := BuildTestGenesis(1, 1_700_000_000, []*wallet.KeyPair{p1}, sporkKP, nil, nil)
		if err != nil {
			t.Fatalf("BuildTestGenesis(alphanet): %v", err)
		}
		dir := t.TempDir()
		emptyPS := ""
		cfg := DefaultConfig()
		cfg.DataPath = dir
		cfg.WalletPath = filepath.Join(dir, "wallet")
		cfg.PlasmaProfile = pow.PlasmaProfileFlat
		cfg.RPC.EnableHTTP = false
		cfg.RPC.EnableWS = false
		cfg.Net.MinPeers = 0
		cfg.Net.PeerstoreDir = &emptyPS

		n, err := New(cfg, Options{
			GenesisConfig:       alphanetGen,
			SharedCacheBytes:    4 << 20,
			PebbleMemTableBytes: 2 << 20,
			DisableP2P:          true,
			DisableDiscovery:    true,
			DisableAutoSlotLoop: true,
			LogWriter:           io.Discard,
		})
		if err != nil {
			t.Fatalf("node.New: %v", err)
		}
		err = n.Start(context.Background())
		_ = n.Stop()
		if !errors.Is(err, ErrAlphanetPlasmaProfileForbidden) {
			t.Fatalf("Alphanet start with PlasmaProfile=flat err = %v, want ErrAlphanetPlasmaProfileForbidden", err)
		}

		// Default Alphanet start MUST succeed and MUST NOT write plasmaProfileMetaKey
		// into nomStore metadata (zero metadata mutation on Alphanet).
		okDir := t.TempDir()
		okCfg := DefaultConfig()
		okCfg.DataPath = okDir
		okCfg.WalletPath = filepath.Join(okDir, "wallet")
		okCfg.LogLevel = "error"
		okCfg.RPC.EnableHTTP = false
		okCfg.RPC.EnableWS = false
		okCfg.Net.PeerstoreDir = &emptyPS
		okNode, err := New(okCfg, Options{
			GenesisConfig:       alphanetGen,
			SharedCacheBytes:    4 << 20,
			PebbleMemTableBytes: 2 << 20,
			DisableP2P:          true,
			DisableDiscovery:    true,
			DisableAutoSlotLoop: true,
			LogWriter:           io.Discard,
		})
		if err != nil {
			t.Fatalf("node.New(alphanet default): %v", err)
		}
		if err := okNode.Start(context.Background()); err != nil {
			t.Fatalf("node.Start(alphanet default): %v", err)
		}
		if raw, metaErr := okNode.nomStore.GetMetadata([]byte(plasmaProfileMetaKey)); !errors.Is(metaErr, storage.ErrNotFound) {
			_ = okNode.Stop()
			t.Fatalf("Alphanet unexpectedly persisted plasmaProfileMetaKey: raw=%q err=%v", string(raw), metaErr)
		}
		if err := okNode.Stop(); err != nil {
			t.Fatalf("okNode.Stop: %v", err)
		}
	})

	// 2. Non-Alphanet chain with Config.PlasmaProfile="flat" boots at 120 TPS
	//    and produces >200 blocks (250 blocks) in a single momentum without any SetVariables command.
	t.Run("non_alphanet_flat_profile_exceeds_200_blocks_without_setvars", func(t *testing.T) {
		const (
			blocksPerUser = 10
			totalBlocks   = numUsers * blocksPerUser // 250 > 200 (20 TPS default cap)
		)
		genCfg, err := BuildTestGenesis(73404, 1_700_000_000, []*wallet.KeyPair{p1}, sporkKP, users, nil)
		if err != nil {
			t.Fatalf("BuildTestGenesis: %v", err)
		}
		enableDynamicPlasmaAtGenesis(genCfg)

		dir := t.TempDir()
		emptyPS := ""
		cfg := DefaultConfig()
		cfg.DataPath = dir
		cfg.WalletPath = filepath.Join(dir, "wallet")
		cfg.LogLevel = "error"
		cfg.PlasmaProfile = pow.PlasmaProfileFlat
		cfg.RPC.EnableHTTP = true
		cfg.RPC.HTTPHost = "127.0.0.1"
		cfg.RPC.HTTPPort = 0
		cfg.RPC.EnableWS = false
		cfg.Net.MinPeers = 0
		cfg.Net.PeerstoreDir = &emptyPS

		startUnix := int64(1_700_000_000)
		clk := common.NewMockClock(time.Unix(startUnix+10, 0).UTC())
		n, err := New(cfg, Options{
			GenesisConfig:       genCfg,
			ProducerKey:         p1,
			Clock:               clk,
			SharedCacheBytes:    4 << 20,
			PebbleMemTableBytes: 2 << 20,
			DisableP2P:          true,
			DisableDiscovery:    true,
			DisableAutoSlotLoop: true,
			LogWriter:           io.Discard,
		})
		if err != nil {
			t.Fatalf("node.New: %v", err)
		}
		if err := n.Start(context.Background()); err != nil {
			t.Fatalf("node.Start: %v", err)
		}
		defer func() { _ = n.Stop() }()

		gotVars := testRPCGetPlasmaVariables(t, "http://"+n.HTTPAddr())
		if gotVars != flatVars {
			t.Fatalf("embedded.plasma.getVariables = %+v, want %+v", gotVars, flatVars)
		}

		// Advance mock clock past ProducerStallWindow (60s) so isolated single-node
		// Pillar satisfies ReadyToProduce() without external peers, then produce M2.
		clk.Advance(60 * time.Second)
		slot2 := pillar.SlotEvent{
			Producer:  p1.Address,
			StartTime: time.Unix(startUnix+70, 0).UTC(),
			EndTime:   time.Unix(startUnix+80, 0).UTC(),
		}
		res2, err := n.PillarWorker().ProduceSlot(context.Background(), slot2)
		if err != nil || res2 == nil || res2.Detailed == nil || res2.Detailed.Momentum.Height != 2 {
			t.Fatalf("ProduceSlot M2 = (%+v, %v)", res2, err)
		}
		ma2 := res2.Detailed.Momentum.Identifier()

		// Admit 250 simple user sends (exceeding the default 200-block / 20 TPS cap).
		ms, relMS := n.MomentumPool().GetFrontierMomentumStore()
		for uIdx, u := range users {
			prev, idErr := ms.GetAccountStore(u.Address).Identifier()
			if idErr != nil {
				relMS()
				t.Fatalf("account frontier u=%d: %v", uIdx, idErr)
			}
			for step := 0; step < blocksPerUser; step++ {
				blk := &nom.AccountBlock{
					Version:              1,
					ChainIdentifier:      73404,
					BlockType:            nom.BlockTypeUserSend,
					PreviousHash:         prev.Hash,
					Height:               prev.Height + 1,
					MomentumAcknowledged: ma2,
					Address:              u.Address,
					ToAddress:            recipient.Address,
					Amount:               common.FromUint64(1),
					TokenStandard:        types.ZnnTokenStandard,
					FusedPlasma:          pow.AccountBlockBasePlasma,
					PublicKey:            append([]byte(nil), u.Public...),
				}
				blk.Hash = blk.ComputeHash()
				sig, sErr := u.Sign(blk.Hash[:])
				if sErr != nil {
					relMS()
					t.Fatalf("sign: %v", sErr)
				}
				blk.Signature = sig[:]
				prev = blk.Identifier()
				if err := n.ProtocolManager().AdmitAccountBlock(context.Background(), blk); err != nil {
					relMS()
					t.Fatalf("AdmitAccountBlock u=%d step=%d: %v", uIdx, step, err)
				}
			}
		}
		relMS()

		// Record M2 progress in Downloader before advancing past ProducerStallWindow (60s),
		// then produce M3: MUST include all 250 user blocks in one momentum with NextFusionPrice=1000!
		_ = n.ProtocolManager().SyncInfo()
		clk.Advance(60 * time.Second)
		slot3 := pillar.SlotEvent{
			Producer:  p1.Address,
			StartTime: time.Unix(startUnix+130, 0).UTC(),
			EndTime:   time.Unix(startUnix+140, 0).UTC(),
		}
		res3, err := n.PillarWorker().ProduceSlot(context.Background(), slot3)
		if err != nil || res3 == nil || res3.Detailed == nil {
			t.Fatalf("ProduceSlot M3 = (%+v, %v)", res3, err)
		}
		userIncluded := 0
		for _, hdr := range res3.Detailed.Momentum.Content {
			if !types.IsEmbeddedAddress(hdr.Address) {
				userIncluded++
			}
		}
		if userIncluded != totalBlocks {
			t.Fatalf("M3 included %d user blocks, want all %d (proving >20 TPS default cap bypassed via PlasmaProfile=flat)", userIncluded, totalBlocks)
		}
		if res3.Detailed.Momentum.NextFusionPrice != pow.MinResourcePrice {
			t.Fatalf("M3 NextFusionPrice = %d, want floor %d (250 sends < 1,000 flat target)", res3.Detailed.Momentum.NextFusionPrice, pow.MinResourcePrice)
		}

		// Close cleanly and verify M1 persisted PlasmaProfile binding on reopen:
		// forgetting --plasma-profile (default) or switching to stress MUST fail
		// closed with ErrPlasmaProfileMismatch, while reopening with flat succeeds.
		if err := n.Stop(); err != nil {
			t.Fatalf("n.Stop: %v", err)
		}

		reopenOpts := Options{
			GenesisConfig:       genCfg,
			ProducerKey:         p1,
			Clock:               clk,
			SharedCacheBytes:    4 << 20,
			PebbleMemTableBytes: 2 << 20,
			DisableP2P:          true,
			DisableDiscovery:    true,
			DisableAutoSlotLoop: true,
			LogWriter:           io.Discard,
		}
		for _, badProf := range []string{"", pow.PlasmaProfileDefault, pow.PlasmaProfileStress} {
			badCfgVal := *cfg
			badCfgVal.PlasmaProfile = badProf
			badNode, err := New(&badCfgVal, reopenOpts)
			if err != nil {
				t.Fatalf("node.New(reopen %q): %v", badProf, err)
			}
			err = badNode.Start(context.Background())
			if !errors.Is(err, ErrPlasmaProfileMismatch) {
				_ = badNode.Stop()
				t.Fatalf("reopen flat DB with PlasmaProfile=%q: got err=%v, want ErrPlasmaProfileMismatch", badProf, err)
			}
		}

		okNode, err := New(cfg, reopenOpts)
		if err != nil {
			t.Fatalf("node.New(reopen flat): %v", err)
		}
		if err := okNode.Start(context.Background()); err != nil {
			t.Fatalf("reopen flat DB with matching PlasmaProfile=flat failed: %v", err)
		}
		if err := okNode.Stop(); err != nil {
			t.Fatalf("okNode.Stop: %v", err)
		}
	})

	t.Run("non_default_profile_with_explicit_options_params_fails_closed", func(t *testing.T) {
		genCfg, err := BuildTestGenesis(73404, 1_700_000_000, []*wallet.KeyPair{p1}, sporkKP, users, nil)
		if err != nil {
			t.Fatalf("BuildTestGenesis: %v", err)
		}
		dir := t.TempDir()
		emptyPS := ""
		cfg := DefaultConfig()
		cfg.DataPath = dir
		cfg.WalletPath = filepath.Join(dir, "wallet")
		cfg.LogLevel = "error"
		cfg.PlasmaProfile = pow.PlasmaProfileFlat
		cfg.RPC.EnableHTTP = false
		cfg.RPC.EnableWS = false
		cfg.Net.MinPeers = 0
		cfg.Net.PeerstoreDir = &emptyPS

		customParams, err := common.AlphanetParams().With(func(c *common.ProtocolParamsConfig) {
			c.ChainIdentifier = 73404
		})
		if err != nil {
			t.Fatalf("With: %v", err)
		}
		n, err := New(cfg, Options{
			GenesisConfig:       genCfg,
			Params:              customParams,
			SharedCacheBytes:    4 << 20,
			PebbleMemTableBytes: 2 << 20,
			DisableP2P:          true,
			DisableDiscovery:    true,
			DisableAutoSlotLoop: true,
			LogWriter:           io.Discard,
		})
		if err != nil {
			t.Fatalf("node.New: %v", err)
		}
		err = n.Start(context.Background())
		if !errors.Is(err, ErrPlasmaProfileConflict) {
			_ = n.Stop()
			t.Fatalf("Start with Options.Params + PlasmaProfile=flat: got %v, want ErrPlasmaProfileConflict", err)
		}
	})
}

func TestResolveBuildCommit(t *testing.T) {
	if got := ResolveBuildCommit("deadbeef1234"); got != "deadbeef1234" {
		t.Fatalf("ResolveBuildCommit(explicit) = %q, want deadbeef1234", got)
	}
	if got := ResolveBuildCommit(""); got == "" {
		t.Fatal("ResolveBuildCommit(\"\") returned empty string")
	}
	if got := ResolveBuildCommit(DefaultCommit); got == "" {
		t.Fatal("ResolveBuildCommit(DefaultCommit) returned empty string")
	}
}
