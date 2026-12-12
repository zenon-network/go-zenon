package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/zenon-network/go-zenon/chain/genesis"
	"github.com/zenon-network/go-zenon/common/types"
	"github.com/zenon-network/go-zenon/p2p/discover"
	"github.com/zenon-network/go-zenon/p2p/libp2p"
	"github.com/zenon-network/go-zenon/vm/embedded/definition"
)

type fileSnapshot struct {
	data []byte
	mode fs.FileMode
}

func stockGenesisTestPath() string {
	return filepath.Join("..", "..", "docker", "devnet", "genesis.json")
}

func readTestGenesis(t *testing.T, path string) *genesis.GenesisConfig {
	t.Helper()
	cfg, err := readGenesisConfig(path)
	if err != nil {
		t.Fatalf("read genesis %s: %v", path, err)
	}
	return cfg
}

func testAddresses(t *testing.T, count uint32) []types.Address {
	t.Helper()
	_, addrs, err := deriveAccounts(count)
	if err != nil {
		t.Fatal(err)
	}
	return addrs
}

func snapshotTree(t *testing.T, root string) map[string]fileSnapshot {
	t.Helper()
	files := make(map[string]fileSnapshot)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files[rel] = fileSnapshot{data: data, mode: info.Mode()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func requireSameTree(t *testing.T, before, after map[string]fileSnapshot) {
	t.Helper()
	if len(after) != len(before) {
		t.Fatalf("file count = %d, want %d", len(after), len(before))
	}
	for name, want := range before {
		got, ok := after[name]
		if !ok {
			t.Errorf("file %s disappeared", name)
			continue
		}
		if !bytes.Equal(got.data, want.data) {
			t.Errorf("file %s changed", name)
		}
		if got.mode != want.mode {
			t.Errorf("file %s mode = %v, want %v", name, got.mode, want.mode)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("unexpected new file %s", name)
		}
	}
}

func TestStockRunPreservesCommittedAssets(t *testing.T) {
	src := filepath.Join("..", "..", "docker", "devnet")
	out := filepath.Join(t.TempDir(), "devnet")
	copyTree(t, src, out)
	before := snapshotTree(t, out)

	top, err := makeTopology(topologyStock, out)
	if err != nil {
		t.Fatal(err)
	}
	if len(top.pillars) != 3 {
		t.Fatalf("stock pillar count = %d, want 3", len(top.pillars))
	}
	if err := run(false, top, filepath.Join(out, "genesis.json")); err != nil {
		t.Fatalf("stock run: %v", err)
	}
	requireSameTree(t, before, snapshotTree(t, out))

	genesisPath := filepath.Join(out, "genesis.json")
	if err := runVerifyGenesis(genesisPath, top); err != nil {
		t.Fatalf("stock verify: %v", err)
	}
	cfg := readTestGenesis(t, genesisPath)
	if got := len(cfg.PillarConfig.Pillars); got != 3 {
		t.Fatalf("stock genesis pillars = %d, want 3", got)
	}
	pillarBlock := findGenesisBlock(cfg, types.PillarContract)
	if pillarBlock == nil || pillarBlock.BalanceList[types.ZnnTokenStandard].Cmp(big.NewInt(stockPillarContractBalance)) != 0 {
		t.Fatalf("stock pillar contract balance is not %d", stockPillarContractBalance)
	}
	if got := testToken(t, cfg, types.ZnnTokenStandard).TotalSupply; got.Cmp(big.NewInt(stockZNNTotalSupply)) != 0 {
		t.Fatalf("stock ZNN supply = %v, want %d", got, stockZNNTotalSupply)
	}
}

func testToken(t *testing.T, cfg *genesis.GenesisConfig, zts types.ZenonTokenStandard) *definition.TokenInfo {
	t.Helper()
	for _, token := range cfg.TokenConfig.Tokens {
		if token.TokenStandard == zts {
			return token
		}
	}
	t.Fatalf("token %s not found", zts)
	return nil
}

func TestL5OutputDefaultsAndStockGuard(t *testing.T) {
	if got := outputDir(topologyStock, ""); got != devnetDir {
		t.Fatalf("stock default = %q, want %q", got, devnetDir)
	}
	if got := outputDir(topologyL5, ""); got != l5DevnetDir {
		t.Fatalf("L5 default = %q, want %q", got, l5DevnetDir)
	}
	if got := outputDir(topologyL5, "custom"); got != "custom" {
		t.Fatalf("explicit L5 output = %q, want custom", got)
	}
	for _, out := range []string{devnetDir, filepath.Join(".", devnetDir)} {
		if _, err := makeTopology(topologyL5, out); err == nil {
			t.Fatalf("L5 accepted stock output directory %q", out)
		}
	}
	if _, err := makeTopology(topologyStock, devnetDir); err != nil {
		t.Fatalf("stock rejected its own output directory: %v", err)
	}
}

func TestWriteFileAtomicFailurePreservesExistingGenesis(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "genesis.json")
	original := []byte("known-good-genesis\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	err := writeFileAtomic(path, 0o644, func(f *os.File) error {
		_, _ = f.Write([]byte("partial replacement"))
		return errors.New("injected disk-full failure")
	})
	if err == nil {
		t.Fatal("atomic write accepted an injected partial write")
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("failed write changed destination to %q", got)
	}
	entries, readDirErr := os.ReadDir(dir)
	if readDirErr != nil {
		t.Fatal(readDirErr)
	}
	if len(entries) != 1 || entries[0].Name() != "genesis.json" {
		t.Fatalf("failed write left temporary files: %v", entries)
	}
}

func TestL5Genesis(t *testing.T) {
	stock := readTestGenesis(t, stockGenesisTestPath())
	top, err := makeTopology(topologyL5, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	addrs := testAddresses(t, l5DerivationCount)
	cfg, err := makeL5Genesis(stock, top.pillars, addrs)
	if err != nil {
		t.Fatalf("makeL5Genesis: %v", err)
	}
	if err := genesis.CheckGenesis(cfg); err != nil {
		t.Fatalf("CheckGenesis: %v", err)
	}
	if cfg.ChainIdentifier != 69 {
		t.Fatalf("ChainIdentifier = %d, want 69", cfg.ChainIdentifier)
	}
	if len(cfg.PillarConfig.Pillars) != 12 {
		t.Fatalf("pillar count = %d, want 12", len(cfg.PillarConfig.Pillars))
	}
	if cfg.PillarConfig.Delegations == nil || len(cfg.PillarConfig.Delegations) != 0 {
		t.Fatalf("L5 delegations = %#v, want empty", cfg.PillarConfig.Delegations)
	}
	if cfg.SporkConfig == nil || len(cfg.SporkConfig.Sporks) != 0 {
		t.Fatalf("L5 sporks are not an empty all-off list")
	}

	wantNodes := []struct {
		role, ip, name, version string
		producer, owner         uint32
	}{
		{"pillar", "172.30.0.10", "dev1", "dev", 0, 1},
		{"rpc", "172.30.0.11", "dev4", "dev", 24, 25},
		{"pillar2", "172.30.0.12", "dev2", "v0.0.10", 4, 5},
		{"pillar3", "172.30.0.13", "dev3", "dev", 6, 7},
		{"observer", "172.30.0.14", "dev5", "v0.0.10", 26, 27},
		{"pillar4", "172.30.0.15", "dev6", "dev", 10, 11},
		{"pillar5", "172.30.0.16", "dev7", "dev", 12, 13},
		{"pillar6", "172.30.0.17", "dev8", "dev", 14, 15},
		{"pillar7", "172.30.0.18", "dev9", "v0.0.10", 16, 17},
		{"pillar8", "172.30.0.19", "dev10", "v0.0.10", 18, 19},
		{"pillar9", "172.30.0.20", "dev11", "v0.0.10", 20, 21},
		{"pillar10", "172.30.0.21", "dev12", "v0.0.10", 22, 23},
	}
	versions := make(map[string][]string)
	names := make(map[string]bool)
	for i, node := range top.pillars {
		want := wantNodes[i]
		if node.Role != want.role || node.IP != want.ip || node.PillarName != want.name || node.Version != want.version ||
			node.ProducerIndex != want.producer || node.OwnerIndex != want.owner {
			t.Errorf("node %d = %+v, want role/IP/name/version/indices %s/%s/%s/%s/%d/%d", i, node, want.role, want.ip, want.name, want.version, want.producer, want.owner)
		}
		versions[node.Version] = append(versions[node.Version], node.Role)
		pillar := cfg.PillarConfig.Pillars[i]
		if pillar.BlockProducingAddress != addrs[node.ProducerIndex] {
			t.Errorf("%s producer = %s, want index %d (%s)", node.Role, pillar.BlockProducingAddress, node.ProducerIndex, addrs[node.ProducerIndex])
		}
		if pillar.RewardWithdrawAddress != addrs[node.OwnerIndex] || pillar.StakeAddress != addrs[node.OwnerIndex] {
			t.Errorf("%s does not use owner index %d for reward and stake", node.Role, node.OwnerIndex)
		}
		if pillar.Name != want.name || names[pillar.Name] {
			t.Errorf("pillar name %q is not its expected unique name %q", pillar.Name, want.name)
		}
		names[pillar.Name] = true
		if pillar.Amount.Cmp(big.NewInt(pillarStakeAmount)) != 0 || pillar.RegistrationTime != 0 || pillar.RevokeTime != 0 ||
			pillar.GiveBlockRewardPercentage != 0 || pillar.GiveDelegateRewardPercentage != 100 || pillar.PillarType != 1 {
			t.Errorf("%s has unexpected PillarInfo values: %+v", node.Role, pillar)
		}
	}
	if !reflect.DeepEqual(versions["dev"], []string{"pillar", "rpc", "pillar3", "pillar4", "pillar5", "pillar6"}) {
		t.Errorf("dev roles = %v", versions["dev"])
	}
	if !reflect.DeepEqual(versions["v0.0.10"], []string{"pillar2", "observer", "pillar7", "pillar8", "pillar9", "pillar10"}) {
		t.Errorf("v0.0.10 roles = %v", versions["v0.0.10"])
	}

	pillarBlock := findGenesisBlock(cfg, types.PillarContract)
	if pillarBlock == nil || pillarBlock.BalanceList[types.ZnnTokenStandard].Cmp(big.NewInt(l5PillarContractBalance)) != 0 {
		t.Fatalf("L5 pillar contract balance is not %d", l5PillarContractBalance)
	}
	if got := testToken(t, cfg, types.ZnnTokenStandard).TotalSupply; got.Cmp(big.NewInt(l5ZNNTotalSupply)) != 0 {
		t.Fatalf("L5 ZNN supply = %v, want %d", got, l5ZNNTotalSupply)
	}
	if !reflect.DeepEqual(testToken(t, cfg, types.QsrTokenStandard), testToken(t, stock, types.QsrTokenStandard)) {
		t.Fatal("L5 changed QSR token configuration")
	}

	for _, index := range []uint32{3, 8, 9} {
		address := addrs[index]
		stockBlock := findGenesisBlock(stock, address)
		l5Block := findGenesisBlock(cfg, address)
		if stockBlock == nil || l5Block == nil {
			t.Fatalf("general account index %d lost its genesis block", index)
		}
		if l5Block.Address != address || !reflect.DeepEqual(l5Block.BalanceList, stockBlock.BalanceList) {
			t.Errorf("general account index %d changed its address or balances", index)
		}
	}

	// The source is cloned, not mutated while constructing L5.
	if len(stock.PillarConfig.Pillars) != 3 || findGenesisBlock(stock, types.PillarContract).BalanceList[types.ZnnTokenStandard].Cmp(big.NewInt(stockPillarContractBalance)) != 0 {
		t.Fatal("makeL5Genesis mutated its stock input")
	}
	if got := testToken(t, stock, types.ZnnTokenStandard).TotalSupply; got.Cmp(big.NewInt(stockZNNTotalSupply)) != 0 {
		t.Fatal("makeL5Genesis changed the stock ZNN supply")
	}

	out := t.TempDir()
	l5Path := filepath.Join(out, "genesis.json")
	if err := writeGenesis(l5Path, cfg); err != nil {
		t.Fatal(err)
	}
	if err := runVerifyGenesis(l5Path, top); err != nil {
		t.Fatalf("L5 verify: %v", err)
	}
	if err := runVerifyGenesis(stockGenesisTestPath(), top); err == nil {
		t.Fatal("L5 verification accepted the three-pillar stock genesis")
	}
}

type generatedNodeConfig struct {
	Name     string
	Producer struct {
		Address     string
		Index       uint32
		KeyFilePath string
	}
	Net struct {
		MinPeers          int
		MinConnectedPeers int
		Seeders           []string
		BootstrapPeers    []string
	}
}

func readGeneratedConfig(t *testing.T, path string) generatedNodeConfig {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg generatedNodeConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestL5RunGeneratesFullMesh(t *testing.T) {
	out := filepath.Join(t.TempDir(), "l5-devnet")
	genesisPath := filepath.Join(out, "genesis.json")
	top, err := makeTopology(topologyL5, out)
	if err != nil {
		t.Fatal(err)
	}
	// The test package runs from cmd/devnet-keygen; the CLI uses the
	// repository-root default initialized by makeTopology.
	top.stockGenesisPath = stockGenesisTestPath()
	if err := run(false, top, genesisPath); err != nil {
		t.Fatalf("L5 run: %v", err)
	}
	if err := runVerifyGenesis(genesisPath, top); err != nil {
		t.Fatalf("L5 verify: %v", err)
	}
	addrs := testAddresses(t, l5DerivationCount)

	maddrs := make(map[string]string, len(top.pillars))
	enodes := make(map[string]string, len(top.pillars))
	for _, node := range top.pillars {
		key, err := crypto.LoadECDSA(filepath.Join(node.Dir, "network-private-key"))
		if err != nil {
			t.Fatalf("%s network key: %v", node.Role, err)
		}
		peerID, err := libp2p.PeerIDFromECDSA(key)
		if err != nil {
			t.Fatal(err)
		}
		maddrs[node.Role] = fmt.Sprintf("/ip4/%s/tcp/35995/p2p/%s", node.IP, peerID)
		nodeID := discover.PubkeyID(&key.PublicKey)
		enodes[node.Role] = fmt.Sprintf("enode://%x@%s:35995", nodeID[:], node.IP)
	}

	for i, node := range top.pillars {
		producer := addrs[node.ProducerIndex]
		cfg := readGeneratedConfig(t, filepath.Join(node.Dir, "config.json"))
		if cfg.Name != "devnet-"+node.Role || cfg.Producer.Address != producer.String() ||
			cfg.Producer.Index != node.ProducerIndex || cfg.Producer.KeyFilePath != producer.String() {
			t.Errorf("%s has wrong producer config: %+v", node.Role, cfg)
		}
		wantMinPeers := 1
		if node.Role == "pillar" {
			wantMinPeers = 11
		}
		if cfg.Net.MinPeers != wantMinPeers || cfg.Net.MinConnectedPeers != 11 {
			t.Errorf("%s MinPeers/MinConnectedPeers = %d/%d, want %d/11", node.Role, cfg.Net.MinPeers, cfg.Net.MinConnectedPeers, wantMinPeers)
		}
		var wantSeeders, wantBootstrap []string
		for j, other := range top.pillars {
			if i == j {
				continue
			}
			wantSeeders = append(wantSeeders, enodes[other.Role])
			wantBootstrap = append(wantBootstrap, maddrs[other.Role])
		}
		if !reflect.DeepEqual(cfg.Net.Seeders, wantSeeders) || len(cfg.Net.Seeders) != 11 {
			t.Errorf("%s legacy mesh is not the other 11 nodes", node.Role)
		}
		if !reflect.DeepEqual(cfg.Net.BootstrapPeers, wantBootstrap) || len(cfg.Net.BootstrapPeers) != 11 {
			t.Errorf("%s libp2p mesh is not the other 11 nodes", node.Role)
		}

		walletPath := filepath.Join(node.Dir, "wallet", producer.String())
		data, err := os.ReadFile(walletPath)
		if err != nil {
			t.Fatalf("%s wallet: %v", node.Role, err)
		}
		var keyfile struct {
			Path string
		}
		if err := json.Unmarshal(data, &keyfile); err != nil {
			t.Fatal(err)
		}
		if want := "/root/.znn/wallet/" + producer.String(); keyfile.Path != want {
			t.Errorf("%s serialized keyfile Path = %q, want %q", node.Role, keyfile.Path, want)
		}
	}

	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var gotRoles []string
	for _, entry := range entries {
		if entry.IsDir() {
			gotRoles = append(gotRoles, entry.Name())
		}
	}
	sort.Strings(gotRoles)
	wantRoles := []string{"observer", "pillar", "pillar10", "pillar2", "pillar3", "pillar4", "pillar5", "pillar6", "pillar7", "pillar8", "pillar9", "rpc"}
	if !reflect.DeepEqual(gotRoles, wantRoles) {
		t.Fatalf("generated role directories = %v, want %v", gotRoles, wantRoles)
	}

	// A second run consumes the already-expanded genesis and rewrites only
	// deterministic configs/genesis; all bytes and file modes stay unchanged.
	before := snapshotTree(t, out)
	if err := run(false, top, genesisPath); err != nil {
		t.Fatalf("idempotent L5 run: %v", err)
	}
	requireSameTree(t, before, snapshotTree(t, out))
}
