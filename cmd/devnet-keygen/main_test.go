package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/genesis"
	"github.com/zenon-network/go-zenon-v1/internal/node"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

func TestDeriveDevnetAccountsDeterministic(t *testing.T) {
	ks1, acc1, err := DeriveDevnetAccounts()
	if err != nil {
		t.Fatalf("DeriveDevnetAccounts (1): %v", err)
	}
	defer ks1.Zeroize()

	ks2, acc2, err := DeriveDevnetAccounts()
	if err != nil {
		t.Fatalf("DeriveDevnetAccounts (2): %v", err)
	}
	defer ks2.Zeroize()

	if len(acc1) != 10 {
		t.Fatalf("got %d accounts, want 10", len(acc1))
	}
	seen := make(map[string]bool, 10)
	for i := range acc1 {
		defer acc1[i].Zeroize()
		defer acc2[i].Zeroize()
		if acc1[i].Address != acc2[i].Address {
			t.Fatalf("account[%d] non-deterministic: %s != %s", i, acc1[i].Address, acc2[i].Address)
		}
		addrStr := acc1[i].Address.String()
		if seen[addrStr] {
			t.Fatalf("duplicate address at index %d: %s", i, addrStr)
		}
		seen[addrStr] = true
	}
}

func TestGenerateForceAndVerifyGenesis(t *testing.T) {
	outDir := t.TempDir()

	// 1. Fresh generation succeeds.
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"-out", outDir}, &stdout, &stderr); rc != 0 {
		t.Fatalf("generate failed rc=%d stderr=%s", rc, stderr.String())
	}
	if !strings.Contains(stdout.String(), "devnet artifacts generated") {
		t.Fatalf("unexpected stdout: %s", stdout.String())
	}

	// 2. Without -force, re-running refuses to overwrite cleanly.
	stdout.Reset()
	stderr.Reset()
	if rc := run([]string{"-out", outDir}, &stdout, &stderr); rc == 0 {
		t.Fatalf("expected non-zero rc without -force on existing output")
	}

	// 3. With -force, re-running overwrites cleanly.
	stdout.Reset()
	stderr.Reset()
	if rc := run([]string{"-out", outDir, "-force"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("-force failed rc=%d stderr=%s", rc, stderr.String())
	}

	// 4. Verify encrypted keyfile decrypts with password "devnet" and derives all 10 accounts identically.
	keyfilePath := filepath.Join(outDir, "wallet", DevnetKeyfileName)
	kf, err := wallet.ReadKeyFile(keyfilePath)
	if err != nil {
		t.Fatalf("ReadKeyFile: %v", err)
	}
	ks, err := kf.Decrypt(DevnetPassword)
	if err != nil {
		t.Fatalf("Decrypt keyfile with %q: %v", DevnetPassword, err)
	}
	defer ks.Zeroize()

	ksRef, accRef, err := DeriveDevnetAccounts()
	if err != nil {
		t.Fatalf("DeriveDevnetAccounts: %v", err)
	}
	defer ksRef.Zeroize()
	for i := uint32(0); i < DevnetAccountCount; i++ {
		defer accRef[i].Zeroize()
		kp, err := ks.DeriveForIndexPath(i)
		if err != nil {
			t.Fatalf("DeriveForIndexPath(%d): %v", i, err)
		}
		if kp.Address != accRef[i].Address {
			kp.Zeroize()
			t.Fatalf("decrypted account[%d] mismatch: %s != %s", i, kp.Address, accRef[i].Address)
		}
		kp.Zeroize()
	}

	// 5. -verify-genesis succeeds on generated genesis.json and fails on corrupt JSON.
	genesisPath := filepath.Join(outDir, "genesis.json")
	stdout.Reset()
	stderr.Reset()
	if rc := run([]string{"-verify-genesis", genesisPath}, &stdout, &stderr); rc != 0 {
		t.Fatalf("-verify-genesis failed rc=%d stderr=%s", rc, stderr.String())
	}
	if !strings.Contains(stdout.String(), "genesis verified:") {
		t.Fatalf("unexpected verify output: %s", stdout.String())
	}

	badPath := filepath.Join(outDir, "bad-genesis.json")
	_ = os.WriteFile(badPath, []byte(`{"ChainIdentifier": 0}`), 0o600)
	stdout.Reset()
	stderr.Reset()
	if rc := run([]string{"-verify-genesis", badPath}, &stdout, &stderr); rc == 0 {
		t.Fatalf("-verify-genesis must fail on invalid genesis")
	}

	// 6. All 6 generated node configs parse and validate via node.LoadConfig,
	// default to loopback RPC, and populate BootstrapPeers on non-pillar nodes.
	for _, spec := range DevnetTopology {
		cfgPath := filepath.Join(outDir, "nodes", spec.Name, node.DefaultConfigFilename)
		cfg, err := node.LoadConfig(cfgPath, "")
		if err != nil {
			t.Fatalf("LoadConfig(%s): %v", spec.Name, err)
		}
		if spec.ProducerIndex >= 0 && cfg.Producer == nil {
			t.Fatalf("expected Producer configured for %s", spec.Name)
		}
		if spec.ProducerIndex < 0 && cfg.Producer != nil {
			t.Fatalf("unexpected Producer configured for %s", spec.Name)
		}
		if cfg.RPC.HTTPHost != "127.0.0.1" || cfg.RPC.WSHost != "127.0.0.1" {
			t.Fatalf("%s default RPC host = (%q, %q), want 127.0.0.1", spec.Name, cfg.RPC.HTTPHost, cfg.RPC.WSHost)
		}
		if spec.Name == "pillar" {
			if len(cfg.Net.BootstrapPeers) != 0 {
				t.Fatalf("pillar BootstrapPeers = %v, want empty", cfg.Net.BootstrapPeers)
			}
		} else {
			if len(cfg.Net.BootstrapPeers) != 1 || !strings.HasPrefix(cfg.Net.BootstrapPeers[0], "/ip4/172.30.0.10/tcp/35995/p2p/") {
				t.Fatalf("%s BootstrapPeers = %v, want /ip4/172.30.0.10/tcp/35995/p2p/...", spec.Name, cfg.Net.BootstrapPeers)
			}
		}
	}

	// 7. Pre-existing per-node config.json alone must block generation without -force.
	partialDir := t.TempDir()
	orphanCfg := filepath.Join(partialDir, "nodes", "pillar2", node.DefaultConfigFilename)
	if err := os.MkdirAll(filepath.Dir(orphanCfg), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(orphanCfg, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile orphan config: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if rc := run([]string{"-out", partialDir}, &stdout, &stderr); rc == 0 {
		t.Fatalf("expected non-zero rc when nodes/pillar2/config.json already exists without -force")
	}

	// 8. -bind-all-rpc opts in to 0.0.0.0 RPC binding and wildcard vhosts.
	stdout.Reset()
	stderr.Reset()
	if rc := run([]string{"-out", partialDir, "-force", "-bind-all-rpc"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("-bind-all-rpc failed rc=%d stderr=%s", rc, stderr.String())
	}
	rpcCfg, err := node.LoadConfig(filepath.Join(partialDir, "nodes", "rpc", node.DefaultConfigFilename), "")
	if err != nil {
		t.Fatalf("LoadConfig(rpc): %v", err)
	}
	if rpcCfg.RPC.HTTPHost != "0.0.0.0" || rpcCfg.RPC.WSHost != "0.0.0.0" {
		t.Fatalf("-bind-all-rpc host = (%q, %q), want 0.0.0.0", rpcCfg.RPC.HTTPHost, rpcCfg.RPC.WSHost)
	}
}

func TestDevnetChainID_ProducerStakeRoles_AndCanonicalGenesisJSON(t *testing.T) {
	if DevnetChainIdentifier != 69 {
		t.Fatalf("DevnetChainIdentifier = %d, want 69", DevnetChainIdentifier)
	}

	outDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"-out", outDir}, &stdout, &stderr); rc != 0 {
		t.Fatalf("generate failed rc=%d stderr=%s", rc, stderr.String())
	}

	ks, accounts, err := DeriveDevnetAccounts()
	if err != nil {
		t.Fatalf("DeriveDevnetAccounts: %v", err)
	}
	defer func() {
		ks.Zeroize()
		for _, kp := range accounts {
			kp.Zeroize()
		}
	}()

	// 1. Parse generated genesis.json and verify ChainIdentifier == 69 and canonical roles:
	//    producing = 0/4/6, stake/owner/withdraw/delegation = 1/5/7, spork = 2.
	genesisPath := filepath.Join(outDir, "genesis.json")
	genCfg, err := genesis.LoadGenesisFile(genesisPath)
	if err != nil {
		t.Fatalf("LoadGenesisFile: %v", err)
	}
	if genCfg.ChainIdentifier != 69 {
		t.Fatalf("genesis ChainIdentifier = %d, want 69", genCfg.ChainIdentifier)
	}
	if genCfg.SporkAddress == nil || *genCfg.SporkAddress != accounts[2].Address {
		t.Fatalf("genesis SporkAddress = %v, want account[2] %s", genCfg.SporkAddress, accounts[2].Address)
	}

	wantPillars := []struct {
		name     string
		prodIdx  int
		stakeIdx int
	}{
		{"pillar", 0, 1},
		{"pillar2", 4, 5},
		{"pillar3", 6, 7},
	}
	if genCfg.PillarConfig == nil || len(genCfg.PillarConfig.Pillars) != len(wantPillars) {
		t.Fatalf("unexpected PillarConfig: %+v", genCfg.PillarConfig)
	}
	for i, want := range wantPillars {
		got := genCfg.PillarConfig.Pillars[i]
		if got.Name != want.name {
			t.Fatalf("pillar[%d].Name = %q, want %q", i, got.Name, want.name)
		}
		if got.BlockProducingAddress != accounts[want.prodIdx].Address {
			t.Fatalf("pillar %s BlockProducingAddress = %s, want account[%d] %s",
				want.name, got.BlockProducingAddress, want.prodIdx, accounts[want.prodIdx].Address)
		}
		if got.StakeAddress != accounts[want.stakeIdx].Address {
			t.Fatalf("pillar %s StakeAddress = %s, want account[%d] %s",
				want.name, got.StakeAddress, want.stakeIdx, accounts[want.stakeIdx].Address)
		}
		if got.RewardWithdrawAddress != accounts[want.stakeIdx].Address {
			t.Fatalf("pillar %s RewardWithdrawAddress = %s, want account[%d] %s",
				want.name, got.RewardWithdrawAddress, want.stakeIdx, accounts[want.stakeIdx].Address)
		}
		if genCfg.PillarConfig.Delegations[i].Name != want.name ||
			genCfg.PillarConfig.Delegations[i].Backer != accounts[want.stakeIdx].Address {
			t.Fatalf("delegation[%d] = %+v, want (%s, account[%d])",
				i, genCfg.PillarConfig.Delegations[i], want.name, want.stakeIdx)
		}

		// Verify corresponding per-node config.json uses the producing account (0/4/6).
		nodeCfgPath := filepath.Join(outDir, "nodes", want.name, node.DefaultConfigFilename)
		nodeCfg, err := node.LoadConfig(nodeCfgPath, "")
		if err != nil {
			t.Fatalf("LoadConfig(%s): %v", want.name, err)
		}
		if nodeCfg.Producer == nil {
			t.Fatalf("node %s missing Producer config", want.name)
		}
		if nodeCfg.Producer.Index != uint32(want.prodIdx) || nodeCfg.Producer.Address != accounts[want.prodIdx].Address.String() {
			t.Fatalf("node %s Producer = (idx=%d addr=%s), want (idx=%d addr=%s)",
				want.name, nodeCfg.Producer.Index, nodeCfg.Producer.Address, want.prodIdx, accounts[want.prodIdx].Address.String())
		}
	}

	// 2. Verify raw genesis.json emitted by genesis.MarshalGenesisJSON uses canonical
	//    JSON numbers (not quoted strings) for amounts and object-form GenesisBlocks.
	rawBytes, err := os.ReadFile(genesisPath)
	if err != nil {
		t.Fatalf("ReadFile genesis.json: %v", err)
	}
	var rawDoc struct {
		ChainIdentifier uint64 `json:"ChainIdentifier"`
		PillarConfig    struct {
			Pillars []struct {
				Amount json.RawMessage `json:"Amount"`
			} `json:"Pillars"`
		} `json:"PillarConfig"`
		TokenConfig struct {
			Tokens []struct {
				TotalSupply json.RawMessage `json:"TotalSupply"`
				MaxSupply   json.RawMessage `json:"MaxSupply"`
			} `json:"Tokens"`
		} `json:"TokenConfig"`
		PlasmaConfig struct {
			Fusions []struct {
				Amount             json.RawMessage `json:"Amount"`
				WithdrawHeight     uint64          `json:"withdrawHeight"`
				BeneficiaryAddress string          `json:"beneficiaryAddress"`
			} `json:"Fusions"`
		} `json:"PlasmaConfig"`
		GenesisBlocks json.RawMessage `json:"GenesisBlocks"`
	}
	if err := json.Unmarshal(rawBytes, &rawDoc); err != nil {
		t.Fatalf("Unmarshal raw genesis.json: %v", err)
	}
	if rawDoc.ChainIdentifier != 69 {
		t.Fatalf("raw ChainIdentifier = %d, want 69", rawDoc.ChainIdentifier)
	}
	assertNumericJSON := func(label string, raw json.RawMessage) {
		t.Helper()
		s := strings.TrimSpace(string(raw))
		if len(s) == 0 || s[0] == '"' {
			t.Fatalf("%s must be a numeric JSON literal, got %s", label, s)
		}
	}
	assertNumericJSON("PillarConfig.Pillars[0].Amount", rawDoc.PillarConfig.Pillars[0].Amount)
	assertNumericJSON("TokenConfig.Tokens[0].TotalSupply", rawDoc.TokenConfig.Tokens[0].TotalSupply)
	assertNumericJSON("TokenConfig.Tokens[0].MaxSupply", rawDoc.TokenConfig.Tokens[0].MaxSupply)
	assertNumericJSON("PlasmaConfig.Fusions[0].Amount", rawDoc.PlasmaConfig.Fusions[0].Amount)
	if rawDoc.PlasmaConfig.Fusions[0].WithdrawHeight == 0 || rawDoc.PlasmaConfig.Fusions[0].BeneficiaryAddress == "" {
		t.Fatalf("expected canonical withdrawHeight/beneficiaryAddress in fusion JSON: %+v", rawDoc.PlasmaConfig.Fusions[0])
	}
	if !strings.HasPrefix(strings.TrimSpace(string(rawDoc.GenesisBlocks)), "{") {
		t.Fatalf("GenesisBlocks must be canonical object form, got %s", string(rawDoc.GenesisBlocks))
	}
}

func TestGenerateWithHighTPSPlasmaProfile(t *testing.T) {
	outDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"-out", outDir, "-plasma-profile", "flat"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("generate -plasma-profile flat failed rc=%d stderr=%s", rc, stderr.String())
	}
	genPath := filepath.Join(outDir, "genesis.json")
	cfg, err := genesis.LoadGenesisFile(genPath)
	if err != nil {
		t.Fatalf("LoadGenesisFile: %v", err)
	}
	if cfg.PlasmaConfig == nil || cfg.PlasmaConfig.Variables == nil {
		t.Fatalf("expected PlasmaConfig.Variables in generated genesis.json")
	}
	if cfg.PlasmaConfig.Variables.MaxBasePlasmaInMomentum != 25_200_000 || cfg.PlasmaConfig.Variables.FusedPlasmaTarget != 21_000_000 {
		t.Fatalf("unexpected genesis PlasmaConfig.Variables: %+v", cfg.PlasmaConfig.Variables)
	}
	stdout.Reset()
	stderr.Reset()
	if rc := run([]string{"-verify-genesis", genPath}, &stdout, &stderr); rc != 0 {
		t.Fatalf("-verify-genesis failed on flat-profile genesis: rc=%d stderr=%s", rc, stderr.String())
	}

	// Invalid profile must fail cleanly.
	stderr.Reset()
	if rc := run([]string{"-out", t.TempDir(), "-plasma-profile", "invalid"}, &stdout, &stderr); rc == 0 {
		t.Fatal("expected non-zero exit code for invalid -plasma-profile")
	}
}
