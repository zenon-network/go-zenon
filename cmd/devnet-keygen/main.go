// Command devnet-keygen generates the key material and configuration
// of the docker devnet: it derives the dev accounts from a fixed
// mnemonic, writes each pillar's producer key file and every role's
// config.json under the selected output directory, reads genesis.json
// to cross-check the addresses, and prints the address table. Configs
// are always rewritten; existing key files are kept unless --force is
// given. The stock topology never rewrites genesis.json. The l5
// topology expands the stock genesis to twelve pillars with all sporks
// disabled.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"

	"github.com/tyler-smith/go-bip39"

	"github.com/zenon-network/go-zenon/chain/genesis"
	"github.com/zenon-network/go-zenon/common/types"
	"github.com/zenon-network/go-zenon/p2p/discover"
	"github.com/zenon-network/go-zenon/p2p/libp2p"
	"github.com/zenon-network/go-zenon/vm/embedded/definition"
	"github.com/zenon-network/go-zenon/wallet"

	"github.com/ethereum/go-ethereum/crypto"
)

const (
	devMnemonic = "abstract affair idle position alien fluid board ordinary exist afraid chapter wood wood guide sun walnut crew perfect place firm poverty model side million"
	devPassword = "devnet"

	devnetDir   = "docker/devnet"
	l5DevnetDir = "build/l5-devnet"
	genesisFile = "docker/devnet/genesis.json"

	topologyStock = "stock"
	topologyL5    = "l5"

	// Stock indices 0/4/6 are producer keys, 1/5/7 are pillar owners,
	// 2 is the spork account, and 3/8/9 are funded general dev accounts.
	// L5 preserves those special accounts and uses 24..27 for the promoted
	// rpc/observer producers and owners.
	derivationCount   uint32 = 10
	l5DerivationCount uint32 = 28

	pillarStakeAmount          int64 = 1500000000000
	stockPillarContractBalance int64 = 4500000000000
	l5PillarContractBalance    int64 = 18000000000000
	stockZNNTotalSupply        int64 = 120500000000000
	l5ZNNTotalSupply           int64 = 134000000000000
)

// pillarSpec describes one elected producer. The producer key for each
// pillar is committed under <Dir>/wallet/<producer-address>; the owner is
// referenced from genesis.json only and is never put in a container.
type pillarSpec struct {
	Role          string // also the docker-compose service name and ZNND_ROLE env var
	Dir           string // <out>/<Role>
	IP            string // static IPv4 on the znnd-devnet bridge
	PillarName    string // name stored in PillarInfo
	Version       string // mixed-version assignment; empty for stock
	ProducerIndex uint32
	OwnerIndex    uint32
	IsBootstrap   bool // bootstrap pillars start with no seeders + MinPeers=0
}

var pillars = []pillarSpec{
	{Role: "pillar", Dir: filepath.Join(devnetDir, "pillar"), IP: "172.30.0.10", PillarName: "dev1", ProducerIndex: 0, OwnerIndex: 1, IsBootstrap: true},
	{Role: "pillar2", Dir: filepath.Join(devnetDir, "pillar2"), IP: "172.30.0.12", PillarName: "dev2", ProducerIndex: 4, OwnerIndex: 5},
	{Role: "pillar3", Dir: filepath.Join(devnetDir, "pillar3"), IP: "172.30.0.13", PillarName: "dev3", ProducerIndex: 6, OwnerIndex: 7},
}

// l5Pillars is the full-scale mixed-version topology in its required
// role, address and producer order. Existing dev1/dev2/dev3 names remain
// attached to their stock roles; the other pillars use dev4 through dev12.
var l5Pillars = []pillarSpec{
	{Role: "pillar", Dir: filepath.Join(devnetDir, "pillar"), IP: "172.30.0.10", PillarName: "dev1", Version: "dev", ProducerIndex: 0, OwnerIndex: 1, IsBootstrap: true},
	{Role: "rpc", Dir: filepath.Join(devnetDir, "rpc"), IP: "172.30.0.11", PillarName: "dev4", Version: "dev", ProducerIndex: 24, OwnerIndex: 25},
	{Role: "pillar2", Dir: filepath.Join(devnetDir, "pillar2"), IP: "172.30.0.12", PillarName: "dev2", Version: "v0.0.10", ProducerIndex: 4, OwnerIndex: 5},
	{Role: "pillar3", Dir: filepath.Join(devnetDir, "pillar3"), IP: "172.30.0.13", PillarName: "dev3", Version: "dev", ProducerIndex: 6, OwnerIndex: 7},
	{Role: "observer", Dir: filepath.Join(devnetDir, "observer"), IP: "172.30.0.14", PillarName: "dev5", Version: "v0.0.10", ProducerIndex: 26, OwnerIndex: 27},
	{Role: "pillar4", Dir: filepath.Join(devnetDir, "pillar4"), IP: "172.30.0.15", PillarName: "dev6", Version: "dev", ProducerIndex: 10, OwnerIndex: 11},
	{Role: "pillar5", Dir: filepath.Join(devnetDir, "pillar5"), IP: "172.30.0.16", PillarName: "dev7", Version: "dev", ProducerIndex: 12, OwnerIndex: 13},
	{Role: "pillar6", Dir: filepath.Join(devnetDir, "pillar6"), IP: "172.30.0.17", PillarName: "dev8", Version: "dev", ProducerIndex: 14, OwnerIndex: 15},
	{Role: "pillar7", Dir: filepath.Join(devnetDir, "pillar7"), IP: "172.30.0.18", PillarName: "dev9", Version: "v0.0.10", ProducerIndex: 16, OwnerIndex: 17},
	{Role: "pillar8", Dir: filepath.Join(devnetDir, "pillar8"), IP: "172.30.0.19", PillarName: "dev10", Version: "v0.0.10", ProducerIndex: 18, OwnerIndex: 19},
	{Role: "pillar9", Dir: filepath.Join(devnetDir, "pillar9"), IP: "172.30.0.20", PillarName: "dev11", Version: "v0.0.10", ProducerIndex: 20, OwnerIndex: 21},
	{Role: "pillar10", Dir: filepath.Join(devnetDir, "pillar10"), IP: "172.30.0.21", PillarName: "dev12", Version: "v0.0.10", ProducerIndex: 22, OwnerIndex: 23},
}

type relaySpec struct {
	Role              string
	Dir               string
	IP                string
	MinPeers          int
	MinConnectedPeers int
}

var relays = []relaySpec{
	{Role: "rpc", Dir: filepath.Join(devnetDir, "rpc"), IP: "172.30.0.11", MinPeers: 1, MinConnectedPeers: 3},
	{Role: "observer", Dir: filepath.Join(devnetDir, "observer"), IP: "172.30.0.14", MinPeers: 1, MinConnectedPeers: 3},
}

// clientSpec describes a non-pillar, non-relay node that joins the devnet
// like a brand-new node would: it seeds from the bootstrap pillar only and
// discovers every other peer through the discovery DHT. Clients are never
// dialled by the rest of the network, so they get no committed p2p key.
type clientSpec struct {
	Role              string
	Dir               string
	MinPeers          int
	MinConnectedPeers int
}

var clients = []clientSpec{
	// Late joiner used to watch a cold node catch up to the chain frontier.
	// Activated on demand via the docker-compose "sync" profile.
	{Role: "syncnode", Dir: filepath.Join(devnetDir, "syncnode"), MinPeers: 1, MinConnectedPeers: 5},
}

type topologySpec struct {
	name              string
	pillars           []pillarSpec
	relays            []relaySpec
	clients           []clientSpec
	derivationCount   uint32
	minConnectedPeers int
	stockGenesisPath  string
}

func makeTopology(name, out string) (topologySpec, error) {
	if out == "" {
		return topologySpec{}, fmt.Errorf("--out must not be empty")
	}
	t := topologySpec{name: name, stockGenesisPath: genesisFile}
	switch name {
	case topologyStock:
		t.pillars = append([]pillarSpec(nil), pillars...)
		t.relays = append([]relaySpec(nil), relays...)
		t.clients = append([]clientSpec(nil), clients...)
		t.derivationCount = derivationCount
		// Preserve the stock value exactly, including its committed configs.
		t.minConnectedPeers = len(pillars)
	case topologyL5:
		outAbs, err := filepath.Abs(out)
		stockAbs, stockErr := filepath.Abs(devnetDir)
		if err != nil || stockErr != nil {
			return topologySpec{}, fmt.Errorf("resolve L5 output directory: %v/%v", err, stockErr)
		}
		if outAbs == stockAbs {
			return topologySpec{}, fmt.Errorf("L5 output must not be the stock asset directory %s", devnetDir)
		}
		outInfo, outStatErr := os.Stat(out)
		stockInfo, stockStatErr := os.Stat(devnetDir)
		if outStatErr != nil && !os.IsNotExist(outStatErr) {
			return topologySpec{}, fmt.Errorf("inspect L5 output: %w", outStatErr)
		}
		if stockStatErr != nil && !os.IsNotExist(stockStatErr) {
			return topologySpec{}, fmt.Errorf("inspect stock output: %w", stockStatErr)
		}
		if outStatErr == nil && stockStatErr == nil && os.SameFile(outInfo, stockInfo) {
			return topologySpec{}, fmt.Errorf("L5 output resolves to the stock asset directory %s", devnetDir)
		}
		t.pillars = append([]pillarSpec(nil), l5Pillars...)
		t.derivationCount = l5DerivationCount
		t.minConnectedPeers = len(l5Pillars) - 1
	default:
		return topologySpec{}, fmt.Errorf("unknown --topology %q (want %q or %q)", name, topologyStock, topologyL5)
	}
	for i := range t.pillars {
		t.pillars[i].Dir = filepath.Join(out, t.pillars[i].Role)
	}
	for i := range t.relays {
		t.relays[i].Dir = filepath.Join(out, t.relays[i].Role)
	}
	for i := range t.clients {
		t.clients[i].Dir = filepath.Join(out, t.clients[i].Role)
	}
	return t, nil
}

func outputDir(topology, out string) string {
	if out != "" {
		return out
	}
	if topology == topologyL5 {
		return l5DevnetDir
	}
	return devnetDir
}

func main() {
	force := flag.Bool("force", false, "overwrite existing keystores and network-private-keys")
	verifyGenesis := flag.String("verify-genesis", "", "path to genesis.json to validate (skips key generation)")
	topology := flag.String("topology", topologyStock, "devnet topology: stock or l5")
	out := flag.String("out", "", "asset output directory (default docker/devnet for stock, build/l5-devnet for l5)")
	flag.Parse()

	outDir := outputDir(*topology, *out)
	t, err := makeTopology(*topology, outDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "devnet-keygen failed: %v\n", err)
		os.Exit(1)
	}
	if *verifyGenesis != "" {
		if err := runVerifyGenesis(*verifyGenesis, t); err != nil {
			fmt.Fprintf(os.Stderr, "verify-genesis failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := run(*force, t, filepath.Join(outDir, "genesis.json")); err != nil {
		fmt.Fprintf(os.Stderr, "devnet-keygen failed: %v\n", err)
		os.Exit(1)
	}
}

func readGenesisConfig(path string) (*genesis.GenesisConfig, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg := new(genesis.GenesisConfig)
	if err := json.NewDecoder(f).Decode(cfg); err != nil {
		return nil, fmt.Errorf("decode genesis: %w", err)
	}
	return cfg, nil
}

func deriveAccounts(count uint32) (*wallet.KeyStore, []types.Address, error) {
	entropy, err := bip39.EntropyFromMnemonic(devMnemonic)
	if err != nil {
		return nil, nil, fmt.Errorf("decode mnemonic: %w", err)
	}
	ks, err := keystoreFromEntropy(entropy)
	if err != nil {
		return nil, nil, fmt.Errorf("derive keystore: %w", err)
	}
	addrs := make([]types.Address, count)
	for i := uint32(0); i < count; i++ {
		_, kp, err := ks.DeriveForIndexPath(i)
		if err != nil {
			return nil, nil, fmt.Errorf("derive index %d: %w", i, err)
		}
		addrs[i] = kp.Address
	}
	return ks, addrs, nil
}

func run(force bool, t topologySpec, genesisPath string) error {
	inputGenesisPath := genesisPath
	cfg, err := readGenesisConfig(inputGenesisPath)
	if err != nil && t.name == topologyL5 && os.IsNotExist(err) {
		// A fresh L5 output directory has no input of its own yet. Start from
		// the committed stock genesis, then write the expanded config below.
		inputGenesisPath = t.stockGenesisPath
		cfg, err = readGenesisConfig(inputGenesisPath)
	}
	if err != nil {
		return fmt.Errorf("load genesis: %w", err)
	}
	fmt.Printf("ChainIdentifier: %d (from %s)\n", cfg.ChainIdentifier, inputGenesisPath)

	ks, addrs, err := deriveAccounts(t.derivationCount)
	if err != nil {
		return err
	}
	if t.name == topologyL5 {
		cfg, err = makeL5Genesis(cfg, t.pillars, addrs)
		if err != nil {
			return fmt.Errorf("generate L5 genesis: %w", err)
		}
		if err := writeGenesis(genesisPath, cfg); err != nil {
			return err
		}
	}

	// Pass 1: write keystores + network-private-keys per elected producer.
	for _, p := range t.pillars {
		producer := addrs[p.ProducerIndex]
		walletDir := filepath.Join(p.Dir, "wallet")
		if err := os.MkdirAll(walletDir, 0o755); err != nil {
			return err
		}
		keyfilePath := filepath.Join(walletDir, producer.String())
		if force || !fileExists(keyfilePath) {
			if err := writeKeystore(ks, producer, keyfilePath); err != nil {
				return err
			}
			fmt.Printf("wrote keystore: %s\n", keyfilePath)
		} else {
			fmt.Printf("keystore already exists, leaving in place: %s (use --force to overwrite)\n", keyfilePath)
		}

		netKeyPath := filepath.Join(p.Dir, "network-private-key")
		if force || !fileExists(netKeyPath) {
			k, err := crypto.GenerateKey()
			if err != nil {
				return fmt.Errorf("generate p2p key for %s: %w", p.Role, err)
			}
			if err := crypto.SaveECDSA(netKeyPath, k); err != nil {
				return fmt.Errorf("save p2p key for %s: %w", p.Role, err)
			}
			fmt.Printf("wrote network-private-key: %s\n", netKeyPath)
		} else {
			fmt.Printf("network-private-key already exists: %s (use --force to regenerate)\n", netKeyPath)
		}
	}
	for _, r := range t.relays {
		netKeyPath := filepath.Join(r.Dir, "network-private-key")
		if err := os.MkdirAll(filepath.Dir(netKeyPath), 0o755); err != nil {
			return err
		}
		if force || !fileExists(netKeyPath) {
			k, err := crypto.GenerateKey()
			if err != nil {
				return fmt.Errorf("generate p2p key for %s: %w", r.Role, err)
			}
			if err := crypto.SaveECDSA(netKeyPath, k); err != nil {
				return fmt.Errorf("save p2p key for %s: %w", r.Role, err)
			}
			fmt.Printf("wrote network-private-key: %s\n", netKeyPath)
		} else {
			fmt.Printf("network-private-key already exists: %s (use --force to regenerate)\n", netKeyPath)
		}
	}

	// Pass 2: load each p2p key, build bootstrap addresses in both formats.
	// The switcher uses the legacy (enode://) list pre-activation and the
	// libp2p (multiaddr) list post-activation. The two formats are derived
	// from the same secp256k1 network-private-key.
	maddrs := make(map[string]string, len(t.pillars))
	enodes := make(map[string]string, len(t.pillars)+len(t.relays))
	var bootstrapMaddr, bootstrapEnode string
	hasBootstrap := false
	for _, p := range t.pillars {
		k, err := crypto.LoadECDSA(filepath.Join(p.Dir, "network-private-key"))
		if err != nil {
			return fmt.Errorf("load p2p key for %s: %w", p.Role, err)
		}
		pid, err := libp2p.PeerIDFromECDSA(k)
		if err != nil {
			return fmt.Errorf("derive libp2p peer ID for %s: %w", p.Role, err)
		}
		maddr := fmt.Sprintf("/ip4/%s/tcp/35995/p2p/%s", p.IP, pid)
		maddrs[p.Role] = maddr

		// discover.PubkeyID gives the 64-byte uncompressed-pubkey
		// representation that devp2p uses to identify peers.
		nodeID := discover.PubkeyID(&k.PublicKey)
		enode := fmt.Sprintf("enode://%x@%s:35995", nodeID[:], p.IP)
		enodes[p.Role] = enode

		if p.IsBootstrap {
			bootstrapEnode = enode
			bootstrapMaddr = maddr
			hasBootstrap = true
		}
	}
	for _, r := range t.relays {
		k, err := crypto.LoadECDSA(filepath.Join(r.Dir, "network-private-key"))
		if err != nil {
			return fmt.Errorf("load p2p key for %s: %w", r.Role, err)
		}
		nodeID := discover.PubkeyID(&k.PublicKey)
		enodes[r.Role] = fmt.Sprintf("enode://%x@%s:35995", nodeID[:], r.IP)
	}
	if !hasBootstrap {
		return fmt.Errorf("no bootstrap pillar configured")
	}

	// Pass 3: write per-node configs. Every elected producer gets the full
	// mesh in both bootstrap lists (excluding itself) so the mesh re-forms
	// after any single-node restart.
	allMaddrs := make([]string, 0, len(t.pillars))
	allEnodes := make([]string, 0, len(t.pillars))
	for _, p := range t.pillars {
		allMaddrs = append(allMaddrs, maddrs[p.Role])
		allEnodes = append(allEnodes, enodes[p.Role])
	}
	for _, p := range t.pillars {
		producer := addrs[p.ProducerIndex]
		bootstrapPeers := excludeEntry(allMaddrs, maddrs[p.Role])
		seeders := excludeEntry(allEnodes, enodes[p.Role])
		// Stock keeps its historical bootstrap exception. L5 instead holds the
		// bootstrap at genesis until the full mesh exists, so formation delays
		// do not become missing production slots before the rehearsal starts.
		minPeers := 1
		if p.IsBootstrap {
			if t.name == topologyL5 {
				minPeers = t.minConnectedPeers
			} else {
				minPeers = 0
			}
		}
		cfgPath := filepath.Join(p.Dir, "config.json")
		if err := writePillarConfig(cfgPath, p.Role, producer, p.ProducerIndex, seeders, bootstrapPeers, minPeers, t.minConnectedPeers); err != nil {
			return err
		}
	}
	for _, r := range t.relays {
		seeders := relaySeedersExcept(t.pillars, t.relays, enodes, r.Role)
		if err := writeRelayConfig(filepath.Join(r.Dir, "config.json"), r.Role, seeders, allMaddrs, r.MinPeers, r.MinConnectedPeers); err != nil {
			return err
		}
	}
	// Clients join as new nodes: a single bootstrap seeder, discover the rest.
	for _, c := range t.clients {
		if err := writeRelayConfig(filepath.Join(c.Dir, "config.json"), c.Role, []string{bootstrapEnode}, []string{bootstrapMaddr}, c.MinPeers, c.MinConnectedPeers); err != nil {
			return err
		}
	}

	fmt.Println()
	fmt.Println("Dev addresses (BIP-44 m/44'/73404'/i'):")
	roleByIdx := stockAddressRoles()
	if t.name == topologyL5 {
		roleByIdx = l5AddressRoles(t.pillars)
	}
	for i := uint32(0); i < t.derivationCount; i++ {
		fmt.Printf("  index %d (%-28s): %s\n", i, roleByIdx[i], addrs[i])
	}
	fmt.Println()
	for _, p := range t.pillars {
		fmt.Printf("%s multiaddr: %s\n", p.Role, maddrs[p.Role])
	}
	for _, r := range t.relays {
		fmt.Printf("%s enode: %s\n", r.Role, enodes[r.Role])
	}
	for _, c := range t.clients {
		fmt.Printf("%s: new-node client, seeds from bootstrap %s (no committed identity)\n", c.Role, bootstrapEnode)
	}
	return nil
}

func stockAddressRoles() map[uint32]string {
	return map[uint32]string{
		0: "pillar 1 producer",
		1: "pillar 1 owner / dev wallet",
		2: "spork address",
		3: "general dev account",
		4: "pillar 2 producer",
		5: "pillar 2 owner",
		6: "pillar 3 producer",
		7: "pillar 3 owner",
		8: "general dev account",
		9: "general dev account",
	}
}

func l5AddressRoles(nodes []pillarSpec) map[uint32]string {
	roles := make(map[uint32]string, l5DerivationCount)
	for _, p := range nodes {
		roles[p.ProducerIndex] = p.Role + " producer"
		roles[p.OwnerIndex] = p.Role + " owner"
	}
	roles[1] = "pillar owner / dev wallet"
	roles[2] = "spork address"
	roles[3] = "general dev account"
	roles[8] = "general dev account"
	roles[9] = "general dev account"
	return roles
}

func writeKeystore(ks *wallet.KeyStore, producer types.Address, dst string) error {
	kf, err := ks.Encrypt(devPassword)
	if err != nil {
		return fmt.Errorf("encrypt keystore: %w", err)
	}
	// v0.0.10 reads the serialized container path before the wallet manager
	// replaces it with the scanned host path.
	kf.Path = "/root/.znn/wallet/" + producer.String()
	b, err := json.MarshalIndent(kf, "", "    ")
	if err != nil {
		return fmt.Errorf("marshal keystore: %w", err)
	}
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		return fmt.Errorf("write keystore: %w", err)
	}
	return nil
}

func makeL5Genesis(stock *genesis.GenesisConfig, nodes []pillarSpec, addrs []types.Address) (*genesis.GenesisConfig, error) {
	if len(nodes) != 12 {
		return nil, fmt.Errorf("L5 requires 12 producers, got %d", len(nodes))
	}
	if len(addrs) < int(l5DerivationCount) {
		return nil, fmt.Errorf("L5 requires %d derived addresses, got %d", l5DerivationCount, len(addrs))
	}
	if err := genesis.CheckGenesis(stock); err != nil {
		return nil, fmt.Errorf("invalid stock input: %w", err)
	}

	// Clone through the same JSON representation used on disk so expanding
	// the L5 input in place never mutates the caller's stock config.
	data, err := json.Marshal(stock)
	if err != nil {
		return nil, fmt.Errorf("clone stock genesis: %w", err)
	}
	cfg := new(genesis.GenesisConfig)
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("clone stock genesis: %w", err)
	}

	cfg.PillarConfig.Pillars = make([]*definition.PillarInfo, 0, len(nodes))
	cfg.PillarConfig.Delegations = []*definition.DelegationInfo{}
	for _, node := range nodes {
		if int(node.ProducerIndex) >= len(addrs) || int(node.OwnerIndex) >= len(addrs) {
			return nil, fmt.Errorf("role %s has an out-of-range account index", node.Role)
		}
		producer := addrs[node.ProducerIndex]
		owner := addrs[node.OwnerIndex]
		cfg.PillarConfig.Pillars = append(cfg.PillarConfig.Pillars, &definition.PillarInfo{
			Name:                         node.PillarName,
			BlockProducingAddress:        producer,
			RewardWithdrawAddress:        owner,
			StakeAddress:                 owner,
			Amount:                       big.NewInt(pillarStakeAmount),
			RegistrationTime:             0,
			RevokeTime:                   0,
			GiveBlockRewardPercentage:    0,
			GiveDelegateRewardPercentage: 100,
			PillarType:                   1,
		})
	}

	pillarBlock := findGenesisBlock(cfg, types.PillarContract)
	if pillarBlock == nil {
		return nil, fmt.Errorf("stock input has no pillar contract genesis block")
	}
	if pillarBlock.BalanceList == nil {
		pillarBlock.BalanceList = make(map[types.ZenonTokenStandard]*big.Int)
	}
	pillarBlock.BalanceList[types.ZnnTokenStandard] = big.NewInt(l5PillarContractBalance)

	foundZNN := false
	for _, token := range cfg.TokenConfig.Tokens {
		if token.TokenStandard == types.ZnnTokenStandard {
			token.TotalSupply = big.NewInt(l5ZNNTotalSupply)
			foundZNN = true
			break
		}
	}
	if !foundZNN {
		return nil, fmt.Errorf("stock input has no ZNN token")
	}
	cfg.SporkConfig = &genesis.SporkConfig{Sporks: []*definition.Spork{}}

	if err := genesis.CheckGenesis(cfg); err != nil {
		return nil, fmt.Errorf("CheckGenesis: %w", err)
	}
	return cfg, nil
}

func findGenesisBlock(cfg *genesis.GenesisConfig, address types.Address) *genesis.GenesisBlockConfig {
	for _, block := range cfg.GenesisBlocks.Blocks {
		if block.Address == address {
			return block
		}
	}
	return nil
}

// keystoreFromEntropy mirrors wallet.keyStoreFromEntropy (which is
// unexported). It builds a KeyStore directly from raw entropy and seeds the
// BaseAddress from the index-0 derivation, matching wallet/keystore.go.
func keystoreFromEntropy(entropy []byte) (*wallet.KeyStore, error) {
	mnemonic, err := bip39.NewMnemonic(entropy)
	if err != nil {
		return nil, err
	}
	ks := &wallet.KeyStore{
		Entropy:  entropy,
		Seed:     bip39.NewSeed(mnemonic, ""),
		Mnemonic: mnemonic,
	}
	_, kp, err := ks.DeriveForIndexPath(0)
	if err != nil {
		return nil, err
	}
	ks.BaseAddress = kp.Address
	return ks, nil
}

// excludeEntry returns entries minus any element equal to self.
func excludeEntry(entries []string, self string) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e != self {
			out = append(out, e)
		}
	}
	return out
}

func writePillarConfig(path, name string, producer types.Address, producerIdx uint32, seeders, bootstrapPeers []string, minPeers, minConnected int) error {
	cfg := map[string]any{
		"DataPath":    "/root/.znn",
		"WalletPath":  "/root/.znn/wallet",
		"GenesisFile": "/root/.znn/genesis.json",
		"Name":        "devnet-" + name,
		"LogLevel":    "info",
		"Producer": map[string]any{
			"Address":     producer.String(),
			"Index":       producerIdx,
			"KeyFilePath": producer.String(),
			"Password":    devPassword,
		},
		"RPC": map[string]any{
			"EnableHTTP":       true,
			"EnableWS":         true,
			"HTTPHost":         "0.0.0.0",
			"HTTPPort":         35997,
			"WSHost":           "0.0.0.0",
			"WSPort":           35998,
			"Endpoints":        []string{},
			"HTTPVirtualHosts": []string{"*"},
			"HTTPCors":         []string{"*"},
			"WSOrigins":        []string{"*"},
		},
		"Net": map[string]any{
			"ListenHost":        "0.0.0.0",
			"ListenPort":        35995,
			"MinPeers":          minPeers,
			"MinConnectedPeers": minConnected,
			"Seeders":           seeders,
			"BootstrapPeers":    bootstrapPeers,
		},
	}
	return writeJSON(path, cfg)
}

func writeRelayConfig(path, name string, seeders, bootstrapPeers []string, minPeers, minConnectedPeers int) error {
	cfg := map[string]any{
		"DataPath":    "/root/.znn",
		"WalletPath":  "/root/.znn/wallet",
		"GenesisFile": "/root/.znn/genesis.json",
		"Name":        "devnet-" + name,
		"LogLevel":    "info",
		"RPC": map[string]any{
			"EnableHTTP":       true,
			"EnableWS":         true,
			"HTTPHost":         "0.0.0.0",
			"HTTPPort":         35997,
			"WSHost":           "0.0.0.0",
			"WSPort":           35998,
			"Endpoints":        []string{},
			"HTTPVirtualHosts": []string{"*"},
			"HTTPCors":         []string{"*"},
			"WSOrigins":        []string{"*"},
		},
		"Net": map[string]any{
			"ListenHost":        "0.0.0.0",
			"ListenPort":        35995,
			"MinPeers":          minPeers,
			"MinConnectedPeers": minConnectedPeers,
			"Seeders":           seeders,
			"BootstrapPeers":    bootstrapPeers,
		},
	}
	return writeJSON(path, cfg)
}

func relaySeedersExcept(pillars []pillarSpec, relays []relaySpec, enodes map[string]string, self string) []string {
	seeders := make([]string, 0, len(pillars)+len(relays)-1)
	for _, p := range pillars {
		seeders = append(seeders, enodes[p.Role])
	}
	for _, r := range relays {
		if r.Role != self {
			seeders = append(seeders, enodes[r.Role])
		}
	}
	return seeders
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "    ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote config: %s\n", path)
	return nil
}

func writeGenesis(path string, cfg *genesis.GenesisConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "    ")
	if err != nil {
		return fmt.Errorf("marshal genesis: %w", err)
	}
	if err := writeFileAtomic(path, 0o644, func(f *os.File) error {
		n, err := f.Write(b)
		if err != nil {
			return err
		}
		if n != len(b) {
			return io.ErrShortWrite
		}
		return nil
	}); err != nil {
		return fmt.Errorf("write genesis: %w", err)
	}
	fmt.Printf("wrote genesis: %s\n", path)
	return nil
}

// writeFileAtomic leaves an existing destination untouched until the complete
// new contents have been written, synced and closed in the same directory.
func writeFileAtomic(path string, mode os.FileMode, write func(*os.File) error) (err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".genesis-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if f != nil {
			_ = f.Close()
		}
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if err = f.Chmod(mode); err != nil {
		return err
	}
	if err = write(f); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	closeErr := f.Close()
	f = nil
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	return nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func runVerifyGenesis(path string, t topologySpec) error {
	cfg, err := readGenesisConfig(path)
	if err != nil {
		return err
	}
	if err := genesis.CheckGenesis(cfg); err != nil {
		return fmt.Errorf("CheckGenesis: %w", err)
	}
	_, addrs, err := deriveAccounts(t.derivationCount)
	if err != nil {
		return err
	}
	if err := verifyGenesisPillars(cfg, t.pillars, addrs); err != nil {
		return err
	}
	if cfg.TokenConfig == nil || len(cfg.TokenConfig.Tokens) == 0 {
		return fmt.Errorf("no tokens defined")
	}
	for _, token := range cfg.TokenConfig.Tokens {
		if token.TotalSupply == nil || token.TotalSupply.Sign() == 0 {
			return fmt.Errorf("token %s has zero TotalSupply (likely JSON tag mismatch)", token.TokenName)
		}
		if t.name == topologyL5 && token.TokenStandard == types.ZnnTokenStandard && token.TotalSupply.Cmp(big.NewInt(l5ZNNTotalSupply)) != 0 {
			return fmt.Errorf("L5 ZNN TotalSupply = %v, want %d", token.TotalSupply, l5ZNNTotalSupply)
		}
	}
	if t.name == topologyL5 {
		if cfg.ChainIdentifier != 69 {
			return fmt.Errorf("L5 ChainIdentifier = %d, want 69", cfg.ChainIdentifier)
		}
		if cfg.SporkConfig != nil && len(cfg.SporkConfig.Sporks) != 0 {
			return fmt.Errorf("L5 requires all sporks off, got %d", len(cfg.SporkConfig.Sporks))
		}
	}
	fmt.Printf("genesis OK: topology=%s, ChainIdentifier=%d, pillars=%d, tokens=%d\n",
		t.name, cfg.ChainIdentifier, len(cfg.PillarConfig.Pillars), len(cfg.TokenConfig.Tokens))
	return nil
}

func verifyGenesisPillars(cfg *genesis.GenesisConfig, expected []pillarSpec, addrs []types.Address) error {
	if cfg.PillarConfig == nil || len(cfg.PillarConfig.Pillars) != len(expected) {
		count := 0
		if cfg.PillarConfig != nil {
			count = len(cfg.PillarConfig.Pillars)
		}
		return fmt.Errorf("expected exactly %d pillars, got %d", len(expected), count)
	}
	for i, node := range expected {
		pillar := cfg.PillarConfig.Pillars[i]
		if pillar == nil {
			return fmt.Errorf("pillar %d (%s) is nil", i, node.Role)
		}
		producer := addrs[node.ProducerIndex]
		owner := addrs[node.OwnerIndex]
		if pillar.BlockProducingAddress != producer {
			return fmt.Errorf("pillar %d (%s) producer = %s, want index %d address %s", i, node.Role, pillar.BlockProducingAddress, node.ProducerIndex, producer)
		}
		if pillar.RewardWithdrawAddress != owner || pillar.StakeAddress != owner {
			return fmt.Errorf("pillar %d (%s) owner addresses = %s/%s, want index %d address %s", i, node.Role, pillar.RewardWithdrawAddress, pillar.StakeAddress, node.OwnerIndex, owner)
		}
	}
	return nil
}
