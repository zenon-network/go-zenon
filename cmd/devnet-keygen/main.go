// Command devnet-keygen deterministically generates Zenon devnet keyfiles,
// genesis.json, and per-node config.json files from the canonical 24-word
// devnet mnemonic (spec/08 §4.2).
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/genesis"
	"github.com/zenon-network/go-zenon-v1/internal/node"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/p2p/libp2p"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

// Canonical devnet derivation constants from spec/08 §4.2.
const (
	DevnetMnemonic        = "abstract affair idle position alien fluid board ordinary exist afraid chapter wood wood guide sun walnut crew perfect place firm poverty model side million"
	DevnetPassword        = "devnet"
	DevnetChainIdentifier = uint64(69)
	DevnetAccountCount    = 10 // m/44'/73404'/0' .. 9'
	DevnetGenesisTs       = int64(1_700_000_000)
	DevnetKeyfileName     = "devnet-wallet.json"
)

// DevnetNodeSpec defines one node in the canonical spec/08 §4.2 devnet topology.
type DevnetNodeSpec struct {
	Name          string
	IP            string
	ProducerIndex int // -1 for non-producing nodes (rpc, observer, syncnode)
	StakeIndex    int // -1 for non-producing nodes
	EnableRPC     bool
}

// DevnetTopology lists all 6 canonical devnet nodes from spec/08 §4.2:
//   - 0/1 pillar (172.30.0.10): producing=0, stake/owner=1
//   - 4/5 pillar2 (172.30.0.12): producing=4, stake/owner=5
//   - 6/7 pillar3 (172.30.0.13): producing=6, stake/owner=7
//   - relays: rpc (172.30.0.11), observer (172.30.0.14), cold-join syncnode
var DevnetTopology = []DevnetNodeSpec{
	{Name: "pillar", IP: "172.30.0.10", ProducerIndex: 0, StakeIndex: 1, EnableRPC: true},
	{Name: "rpc", IP: "172.30.0.11", ProducerIndex: -1, StakeIndex: -1, EnableRPC: true},
	{Name: "pillar2", IP: "172.30.0.12", ProducerIndex: 4, StakeIndex: 5, EnableRPC: true},
	{Name: "pillar3", IP: "172.30.0.13", ProducerIndex: 6, StakeIndex: 7, EnableRPC: true},
	{Name: "observer", IP: "172.30.0.14", ProducerIndex: -1, StakeIndex: -1, EnableRPC: true},
	{Name: "syncnode", IP: "172.30.0.15", ProducerIndex: -1, StakeIndex: -1, EnableRPC: true},
}

// DeriveDevnetAccounts derives all 10 deterministic accounts (m/44'/73404'/0'..9')
// from DevnetMnemonic and returns both the KeyStore (caller must Zeroize) and
// the 10 derived KeyPairs.
func DeriveDevnetAccounts() (*wallet.KeyStore, []*wallet.KeyPair, error) {
	ks, err := wallet.NewKeyStoreFromMnemonic(DevnetMnemonic)
	if err != nil {
		return nil, nil, fmt.Errorf("devnet-keygen: derive keystore: %w", err)
	}
	accounts := make([]*wallet.KeyPair, DevnetAccountCount)
	for i := uint32(0); i < DevnetAccountCount; i++ {
		kp, err := ks.DeriveForIndexPath(i)
		if err != nil {
			ks.Zeroize()
			for _, prev := range accounts {
				if prev != nil {
					prev.Zeroize()
				}
			}
			return nil, nil, fmt.Errorf("devnet-keygen: derive index %d: %w", i, err)
		}
		accounts[i] = kp
	}
	return ks, accounts, nil
}

// BuildDevnetGenesis builds the canonical devnet GenesisConfig using accounts
// 0..9 per spec/08 §4.2:
//   - 0/1 pillar, 4/5 pillar2, 6/7 pillar3
//   - 2 spork authority
//   - 3, 8, 9 funded dev accounts
func BuildDevnetGenesis(accounts []*wallet.KeyPair, genesisTs int64) (*genesis.GenesisConfig, error) {
	return BuildDevnetGenesisWithPlasmaProfile(accounts, genesisTs, "")
}

// BuildDevnetGenesisWithPlasmaProfile builds the canonical devnet GenesisConfig
// with optional initial PlasmaContract[0x03] Dynamic Plasma variables selected
// by plasmaProfile ("", "default", "flat", "stress", or "high"). Non-default
// profiles write PlasmaConfig.Variables into height-1 genesis state so every
// node boots at 100+ TPS without issuing Plasma.SetVariables.
func BuildDevnetGenesisWithPlasmaProfile(accounts []*wallet.KeyPair, genesisTs int64, plasmaProfile string) (*genesis.GenesisConfig, error) {
	if len(accounts) < DevnetAccountCount {
		return nil, fmt.Errorf("devnet-keygen: need %d accounts, got %d", DevnetAccountCount, len(accounts))
	}
	var plasmaVars *genesis.PlasmaVariablesGenesisInfo
	if prof := strings.ToLower(strings.TrimSpace(plasmaProfile)); prof != "" && prof != pow.PlasmaProfileDefault {
		v, ok := pow.PlasmaVariablesForProfile(prof)
		if !ok {
			return nil, fmt.Errorf("devnet-keygen: unsupported --plasma-profile %q (want default, flat, stress, or high)", plasmaProfile)
		}
		plasmaVars = genesis.PlasmaVariablesGenesisFromPow(v)
	}
	if genesisTs <= 0 {
		genesisTs = DevnetGenesisTs
	}

	params := common.AlphanetParams()
	cfg := params.Config()
	oneCoin := cfg.OneCoin

	pillarStake := cfg.PillarRegisterZnnAmount
	devZnn, _ := common.FromUint64(100_000).Mul(oneCoin)
	devQsr, _ := common.FromUint64(100_000).Mul(oneCoin)
	fusionAmt, _ := common.FromUint64(5_000).Mul(oneCoin)

	totalZnn := common.ZeroUint256()
	totalQsr := common.ZeroUint256()
	pillarZnnPool := common.ZeroUint256()
	plasmaQsrPool := common.ZeroUint256()

	var pillarInfos []*genesis.PillarGenesisInfo
	var delegations []*genesis.DelegationGenesisInfo
	var fusions []*genesis.FusionGenesisInfo
	var blocks []*genesis.GenesisBlockConfig

	pillarSpecs := []struct {
		name     string
		prodIdx  int
		stakeIdx int
	}{
		{"pillar", 0, 1},
		{"pillar2", 4, 5},
		{"pillar3", 6, 7},
	}

	for _, ps := range pillarSpecs {
		stakeAddr := accounts[ps.stakeIdx].Address
		prodAddr := accounts[ps.prodIdx].Address

		pillarInfos = append(pillarInfos, &genesis.PillarGenesisInfo{
			Name:                         ps.name,
			BlockProducingAddress:        prodAddr,
			RewardWithdrawAddress:        stakeAddr,
			StakeAddress:                 stakeAddr,
			Amount:                       pillarStake,
			RegistrationTime:             genesisTs,
			RevokeTime:                   0,
			GiveBlockRewardPercentage:    0,
			GiveDelegateRewardPercentage: 100,
			PillarType:                   1,
		})
		pillarZnnPool, _ = pillarZnnPool.Add(pillarStake)

		delegations = append(delegations, &genesis.DelegationGenesisInfo{
			Name:   ps.name,
			Backer: stakeAddr,
		})

		// Fuse QSR to both stake and producer addresses so pillars can auto-update immediately.
		for _, target := range []types.Address{stakeAddr, prodAddr} {
			fid := types.Hash(crypto.SHA3256([]byte("devnet-fusion:" + ps.name + ":" + target.String())))
			fusions = append(fusions, &genesis.FusionGenesisInfo{
				Owner:            stakeAddr,
				Id:               fid,
				Amount:           fusionAmt,
				ExpirationHeight: 1,
				Beneficiary:      target,
			})
			plasmaQsrPool, _ = plasmaQsrPool.Add(fusionAmt)
		}
	}

	// Fuse QSR to spork authority (2) and funded dev accounts (3, 8, 9).
	for _, idx := range []int{2, 3, 8, 9} {
		addr := accounts[idx].Address
		fid := types.Hash(crypto.SHA3256([]byte(fmt.Sprintf("devnet-fusion-acct-%d", idx))))
		fusions = append(fusions, &genesis.FusionGenesisInfo{
			Owner:            addr,
			Id:               fid,
			Amount:           fusionAmt,
			ExpirationHeight: 1,
			Beneficiary:      addr,
		})
		plasmaQsrPool, _ = plasmaQsrPool.Add(fusionAmt)
	}

	// Fund all 10 derived accounts with devnet ZNN & QSR.
	for i := 0; i < DevnetAccountCount; i++ {
		blocks = append(blocks, &genesis.GenesisBlockConfig{
			Address: accounts[i].Address,
			BalanceList: map[types.ZenonTokenStandard]common.Uint256{
				types.ZnnTokenStandard: devZnn,
				types.QsrTokenStandard: devQsr,
			},
		})
		totalZnn, _ = totalZnn.Add(devZnn)
		totalQsr, _ = totalQsr.Add(devQsr)
	}

	// Embedded contract genesis balance blocks for strict supply conservation.
	blocks = append(blocks,
		&genesis.GenesisBlockConfig{
			Address: types.PillarContract,
			BalanceList: map[types.ZenonTokenStandard]common.Uint256{
				types.ZnnTokenStandard: pillarZnnPool,
			},
		},
		&genesis.GenesisBlockConfig{
			Address: types.PlasmaContract,
			BalanceList: map[types.ZenonTokenStandard]common.Uint256{
				types.QsrTokenStandard: plasmaQsrPool,
			},
		},
	)
	totalZnn, _ = totalZnn.Add(pillarZnnPool)
	totalQsr, _ = totalQsr.Add(plasmaQsrPool)

	var sporks []*genesis.SporkGenesisInfo
	for _, def := range cfg.ImplementedSporks {
		sporks = append(sporks, &genesis.SporkGenesisInfo{
			Id:                types.Hash(def.ID),
			Name:              def.Name,
			Description:       def.Name + " spork",
			Activated:         false,
			EnforcementHeight: 0,
		})
	}

	sporkAddr := accounts[2].Address
	maxSupply, _ := common.FromUint64(1_000_000_000).Mul(oneCoin)

	genCfg := &genesis.GenesisConfig{
		ChainIdentifier:     DevnetChainIdentifier,
		ExtraData:           "zenon-devnet",
		GenesisTimestampSec: genesisTs,
		SporkAddress:        &sporkAddr,
		PillarConfig: &genesis.PillarGenesisConfig{
			Pillars:     pillarInfos,
			Delegations: delegations,
		},
		TokenConfig: &genesis.TokenGenesisConfig{
			Tokens: []*genesis.TokenGenesisInfo{
				{
					Owner:         types.TokenContract,
					TokenName:     "ZNN",
					TokenSymbol:   "ZNN",
					TokenDomain:   "zenon.network",
					TotalSupply:   totalZnn,
					MaxSupply:     maxSupply,
					Decimals:      8,
					IsMintable:    true,
					IsBurnable:    true,
					IsUtility:     true,
					TokenStandard: types.ZnnTokenStandard,
				},
				{
					Owner:         types.TokenContract,
					TokenName:     "QSR",
					TokenSymbol:   "QSR",
					TokenDomain:   "zenon.network",
					TotalSupply:   totalQsr,
					MaxSupply:     maxSupply,
					Decimals:      8,
					IsMintable:    true,
					IsBurnable:    true,
					IsUtility:     true,
					TokenStandard: types.QsrTokenStandard,
				},
			},
		},
		PlasmaConfig: &genesis.PlasmaGenesisConfig{
			Fusions:   fusions,
			Variables: plasmaVars,
		},
		SwapConfig: &genesis.SwapGenesisConfig{},
		SporkConfig: &genesis.SporkGenesisConfig{
			Sporks: sporks,
		},
		GenesisBlocks: blocks,
	}

	if err := genesis.CheckGenesis(genCfg); err != nil {
		return nil, fmt.Errorf("devnet-keygen: check genesis: %w", err)
	}
	return genCfg, nil
}

func deterministicNetKey(nodeName string) (*p2p.PrivateKey, error) {
	digest := crypto.SHA3256([]byte("zenon-devnet-netkey:" + nodeName))
	return p2p.PrivateKeyFromBytes(digest[:])
}

func verifyGenesisFile(path string, stdout io.Writer) error {
	cfg, err := genesis.LoadGenesisFile(path)
	if err != nil {
		return err
	}
	if err := genesis.CheckGenesis(cfg); err != nil {
		return err
	}
	res, err := genesis.BuildGenesis(cfg)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "genesis verified: %s\n", res.GenesisHash.String())
	return nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func generateDevnet(outDir string, force bool, bindAllRPC bool, genesisTs int64, plasmaProfile string, stdout io.Writer) error {
	if outDir == "" {
		outDir = "."
	}
	genesisPath := filepath.Join(outDir, "genesis.json")
	walletDir := filepath.Join(outDir, "wallet")
	keyfilePath := filepath.Join(walletDir, DevnetKeyfileName)

	if !force {
		checks := []string{genesisPath, keyfilePath}
		for _, spec := range DevnetTopology {
			checks = append(checks, filepath.Join(outDir, "nodes", spec.Name, node.DefaultConfigFilename))
		}
		for _, check := range checks {
			if _, err := os.Stat(check); err == nil {
				return fmt.Errorf("output file %q already exists (re-run with -force to overwrite)", check)
			}
		}
	}

	ks, accounts, err := DeriveDevnetAccounts()
	if err != nil {
		return err
	}
	defer func() {
		ks.Zeroize()
		for _, kp := range accounts {
			kp.Zeroize()
		}
	}()

	if err := os.MkdirAll(walletDir, 0o700); err != nil {
		return fmt.Errorf("create wallet dir: %w", err)
	}

	kf, err := ks.EncryptAt(DevnetPassword, genesisTs)
	if err != nil {
		return fmt.Errorf("encrypt devnet keyfile: %w", err)
	}
	if err := kf.Write(keyfilePath); err != nil {
		return fmt.Errorf("write devnet keyfile: %w", err)
	}

	genCfg, err := BuildDevnetGenesisWithPlasmaProfile(accounts, genesisTs, plasmaProfile)
	if err != nil {
		return err
	}
	genRes, err := genesis.BuildGenesis(genCfg)
	if err != nil {
		return fmt.Errorf("build devnet genesis: %w", err)
	}
	genJSON, err := genesis.MarshalGenesisJSON(genCfg)
	if err != nil {
		return fmt.Errorf("marshal devnet genesis: %w", err)
	}
	if err := writeFileAtomic(genesisPath, genJSON, 0o644); err != nil {
		return fmt.Errorf("write genesis.json: %w", err)
	}

	// Deterministic seeder enode + libp2p bootstrap multiaddr from primary pillar (172.30.0.10:35995).
	pillarNetKey, err := deterministicNetKey("pillar")
	if err != nil {
		return err
	}
	pillarNodeID := pillarNetKey.NodeID()
	pillarPeerID, err := libp2p.PeerIDFromNodeID(pillarNodeID)
	pillarNetKey.Zeroize()
	if err != nil {
		return fmt.Errorf("derive pillar peer ID: %w", err)
	}
	seederEnode := fmt.Sprintf("enode://%s@172.30.0.10:%d", pillarNodeID.Hex(), p2p.DefaultListenPort)
	seederMultiaddr := fmt.Sprintf("/ip4/172.30.0.10/tcp/%d/p2p/%s", p2p.DefaultListenPort, pillarPeerID.String())

	rpcHost := rpc.DefaultHTTPHost
	wsHost := rpc.DefaultWSHost
	vhosts := []string{"localhost", "127.0.0.1"}
	if bindAllRPC {
		rpcHost = "0.0.0.0"
		wsHost = "0.0.0.0"
		vhosts = []string{"*"}
	}

	// Write per-node config.json and deterministic network-private-key for all 6 devnet nodes.
	for _, spec := range DevnetTopology {
		nodeDir := filepath.Join(outDir, "nodes", spec.Name)
		if err := os.MkdirAll(nodeDir, 0o700); err != nil {
			return fmt.Errorf("create node dir %q: %w", nodeDir, err)
		}

		nk, err := deterministicNetKey(spec.Name)
		if err != nil {
			return err
		}
		if err := p2p.SavePrivateKey(filepath.Join(nodeDir, p2p.NetworkPrivateKeyFilename), nk); err != nil {
			nk.Zeroize()
			return err
		}
		nk.Zeroize()

		cfg := node.DefaultConfig()
		cfg.DataPath = nodeDir
		cfg.WalletPath = walletDir
		cfg.GenesisFile = genesisPath
		cfg.Name = "zenon-devnet-" + spec.Name
		cfg.LogLevel = "info"
		cfg.RPC.EnableHTTP = spec.EnableRPC
		cfg.RPC.EnableWS = spec.EnableRPC
		cfg.RPC.HTTPHost = rpcHost
		cfg.RPC.WSHost = wsHost
		cfg.RPC.HTTPVirtualHosts = append([]string(nil), vhosts...)
		cfg.Net.ListenHost = "0.0.0.0"
		cfg.Net.ListenPort = p2p.DefaultListenPort
		cfg.Net.MinPeers = 1
		cfg.Net.MinConnectedPeers = 1
		if spec.Name == "pillar" {
			cfg.Net.Seeders = []string{}
			cfg.Net.BootstrapPeers = []string{}
		} else {
			cfg.Net.Seeders = []string{seederEnode}
			cfg.Net.BootstrapPeers = []string{seederMultiaddr}
		}

		if spec.ProducerIndex >= 0 {
			prodAddr := accounts[spec.ProducerIndex].Address.String()
			cfg.Producer = &node.ProducerConfig{
				Address:     prodAddr,
				Index:       uint32(spec.ProducerIndex),
				KeyFilePath: keyfilePath,
				Password:    DevnetPassword,
			}
		}

		rawCfg, err := json.MarshalIndent(cfg, "", "  ")
		if err != nil {
			return err
		}
		rawCfg = append(rawCfg, '\n')
		if err := writeFileAtomic(filepath.Join(nodeDir, node.DefaultConfigFilename), rawCfg, 0o600); err != nil {
			return fmt.Errorf("write config for %s: %w", spec.Name, err)
		}
	}

	_, _ = fmt.Fprintf(stdout, "devnet artifacts generated in %s (genesis=%s)\n", outDir, genRes.GenesisHash.String())
	for i, kp := range accounts {
		_, _ = fmt.Fprintf(stdout, "  account[%d]: %s\n", i, kp.Address.String())
	}
	return nil
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("devnet-keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)

	outDir := fs.String("out", ".", "output directory for devnet wallet, genesis.json, and node configs")
	force := fs.Bool("force", false, "overwrite existing generated files")
	bindAllRPC := fs.Bool("bind-all-rpc", false, "bind generated node RPC servers to 0.0.0.0 with wildcard vhosts (for isolated container bridges)")
	verifyPath := fs.String("verify-genesis", "", "verify an existing genesis.json file and print its hash")
	genesisTs := fs.Int64("timestamp", DevnetGenesisTs, "devnet genesis Unix timestamp (seconds)")
	plasmaProfile := fs.String("plasma-profile", pow.PlasmaProfileDefault, "initial Dynamic Plasma profile written into genesis.json (default, flat, stress, high)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if *verifyPath != "" {
		if err := verifyGenesisFile(*verifyPath, stdout); err != nil {
			_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	}

	if err := generateDevnet(*outDir, *force, *bindAllRPC, *genesisTs, *plasmaProfile, stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
