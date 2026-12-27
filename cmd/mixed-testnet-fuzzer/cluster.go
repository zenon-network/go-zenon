package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/genesis"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/p2p/libp2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

const (
	TestnetMnemonic = "abstract affair idle position alien fluid board ordinary exist afraid chapter wood wood guide sun walnut crew perfect place firm poverty model side million"
	KeyfilePassword = "adversarial-devnet"
	ChainID         = uint64(69)
)

type NodeImpl string

const (
	ImplRef NodeImpl = "go-zenon"
	ImplV1  NodeImpl = "go-zenon-v1"
	ImplRS  NodeImpl = "zenon-rs"
)

type Finding struct {
	Severity string `json:"severity"`
	Phase    string `json:"phase"`
	Title    string `json:"title"`
	Details  string `json:"details"`
}

type SwapKeyEntry struct {
	SecpPriv  [32]byte
	PubKeyB64 string
	KeyIDHash types.Hash
	Znn       common.Uint256
	Qsr       common.Uint256
}

type GenesisFusionID struct {
	Owner types.Address
	ID    types.Hash
}

type ValidatorNode struct {
	Idx                 int
	Name                string
	PillarName          string
	Kind                NodeImpl
	Binary              string
	DataDir             string
	LogPath             string
	P2PPort             uint16
	HTTPPort            uint16
	WSPort              uint16
	NetPrivHex          string
	Enode               string
	Multiaddr           string
	PeerID              string
	ProducerAddr        types.Address
	ProducerKeyfileName string
	OwnerAccount        TestAccount
	ProducerAccount     TestAccount
	RPC                 *RPCClient
	cmd                 *exec.Cmd
	waitDone            chan struct{}
	termed              bool
	logFile             *os.File
}

func (n *ValidatorNode) IsRunning() bool {
	if n.cmd == nil || n.waitDone == nil {
		return false
	}
	select {
	case <-n.waitDone:
		return false
	default:
		return true
	}
}

func (n *ValidatorNode) PID() int {
	if !n.IsRunning() || n.cmd.Process == nil {
		return 0
	}
	return n.cmd.Process.Pid
}

func (n *ValidatorNode) SignalTERM() {
	if n.IsRunning() && !n.termed && n.cmd.Process != nil {
		n.termed = true
		_ = n.cmd.Process.Signal(syscall.SIGTERM)
	}
}

func (n *ValidatorNode) StopGraceful() {
	if n.cmd == nil {
		return
	}
	cmd := n.cmd
	done := n.waitDone
	if !n.termed && cmd.Process != nil {
		n.termed = true
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	n.cmd = nil
	n.waitDone = nil
	n.termed = false
	if done != nil {
		select {
		case <-done:
		case <-time.After(12 * time.Second):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-done
		}
	}
	if n.logFile != nil {
		_ = n.logFile.Close()
		n.logFile = nil
	}
}

func (n *ValidatorNode) CrashKill9() {
	if n.cmd == nil {
		return
	}
	cmd := n.cmd
	done := n.waitDone
	n.cmd = nil
	n.waitDone = nil
	n.termed = false
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if done != nil {
		<-done
	}
	if n.logFile != nil {
		_ = n.logFile.Close()
		n.logFile = nil
	}
}

func (n *ValidatorNode) WriteConfig(genesisPath string, seeders, bootstrapPeers []string, minConnectedPeers int, p2pBackend string) error {
	walletDir := filepath.Join(n.DataDir, "wallet")
	netCfg := map[string]any{
		"ListenHost":        "127.0.0.1",
		"ListenPort":        n.P2PPort,
		"MinPeers":          0,
		"MinConnectedPeers": minConnectedPeers,
		"MaxPeers":          60,
		"MaxPendingPeers":   20,
		"Seeders":           seeders,
		"BootstrapPeers":    bootstrapPeers,
		"NATPortMap":        false,
	}
	if p2pBackend != "" {
		netCfg["P2PBackend"] = p2pBackend
	}
	cfg := map[string]any{
		"DataPath":    n.DataDir,
		"WalletPath":  walletDir,
		"GenesisFile": genesisPath,
		"Name":        n.Name,
		"LogLevel":    "info",
		"Producer": map[string]any{
			"Address":     n.ProducerAddr.String(),
			"Index":       0,
			"KeyFilePath": n.ProducerKeyfileName,
			"Password":    KeyfilePassword,
		},
		"RPC": localOnlyRPCConfig(n.HTTPPort, n.WSPort, true),
		"Net": netCfg,
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(n.DataDir, "config.json"), raw, 0o644)
}

// localOnlyRPCConfig returns the "RPC" section of every node config the fuzzer
// writes (validators and cold-sync nodes, for go-zenon, go-zenon-v1 and
// zenon-rs alike).
//
// Loopback listeners are still reachable from any web page open in a browser on
// the fuzzer host, so the browser-facing access lists are always written
// explicitly (LUP-132, #5). Omitting them is not enough: upstream go-zenon
// master defaults HTTPCors and WSOrigins to ["*"].
//
//   - HTTPCors []: no CORS headers, so a browser cannot read responses
//     cross-origin.
//   - HTTPVirtualHosts ["localhost"]: IP-literal Host headers always pass the
//     vhost check, and the fuzzer's client always sends 127.0.0.1:<port>.
//     Other host names, such as a DNS-rebinding name, are rejected.
//   - WSOrigins []: upgrades without an Origin header, like the fuzzer's raw
//     WebSocket client, are accepted. Browser origins other than
//     http://localhost and http://<hostname> are rejected.
//
// Writing the lists as explicit JSON [] (never omitted, never null) is the
// fuzzer's output contract for these keys. An explicit [] replaces go-zenon
// master's ["*"] defaults, and the generated file states the effective value
// instead of depending on how each implementation treats an absent key or null.
func localOnlyRPCConfig(httpPort, wsPort uint16, enableWS bool) map[string]any {
	return map[string]any{
		"EnableHTTP":       true,
		"EnableWS":         enableWS,
		"HTTPHost":         "127.0.0.1",
		"HTTPPort":         httpPort,
		"WSHost":           "127.0.0.1",
		"WSPort":           wsPort,
		"Endpoints":        []string{},
		"HTTPCors":         []string{},
		"HTTPVirtualHosts": []string{"localhost"},
		"WSOrigins":        []string{},
	}
}

func (n *ValidatorNode) Start() error {
	if n.IsRunning() {
		return nil
	}
	lf, err := os.OpenFile(n.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open log %s: %w", n.LogPath, err)
	}
	cmd := exec.Command(n.Binary, "--data", n.DataDir, "--config", filepath.Join(n.DataDir, "config.json"))
	cmd.Stdout = lf
	cmd.Stderr = lf
	if err := cmd.Start(); err != nil {
		_ = lf.Close()
		return fmt.Errorf("spawn %s (%s): %w", n.Name, n.Binary, err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	n.cmd = cmd
	n.waitDone = done
	n.termed = false
	n.logFile = lf
	return nil
}

func (n *ValidatorNode) ClearPeerstore() {
	_ = os.RemoveAll(filepath.Join(n.DataDir, "network", "libp2p-peerstore"))
	_ = os.RemoveAll(filepath.Join(n.DataDir, "network", "nodes"))
}

func (n *ValidatorNode) ScanLogForPanics() []string {
	b, err := os.ReadFile(n.LogPath)
	if err != nil {
		return nil
	}
	var bad []string
	for _, line := range strings.Split(string(b), "\n") {
		low := strings.ToLower(line)
		if strings.Contains(low, "panic:") || strings.Contains(low, "fatal error:") || strings.Contains(low, "runtime error:") || strings.Contains(low, "thread '") {
			bad = append(bad, line)
		}
	}
	return bad
}

type coldProc struct {
	name    string
	cmd     *exec.Cmd
	logFile *os.File
}

type MixedCluster struct {
	WorkDir            string
	GenesisPath        string
	GenesisHash        types.Hash
	RefBin             string
	V1Bin              string
	RSBin              string
	ThreeWay           bool
	Nodes              []*ValidatorNode
	SporkAccount       TestAccount
	Funder             TestAccount
	Users              []TestAccount
	GenesisFusionIDs   []GenesisFusionID
	SwapEntries        []SwapKeyEntry
	Findings           []Finding
	LastVerifiedHeight uint64
	RefProducedHeights map[uint64]struct{}
	V1ProducedHeights  map[uint64]struct{}
	RSProducedHeights  map[uint64]struct{}
	coldProcs          []coldProc
}

func deterministicSecpKey(tag string, idx byte) (*p2p.PrivateKey, [32]byte, error) {
	digest := crypto.SHA3256([]byte("zenon-mixed-testnet-netkey:"), []byte(tag), []byte{idx})
	pk, err := p2p.PrivateKeyFromBytes(digest[:])
	return pk, digest, err
}

func swapPubKeyToKeyIDHash(uncompressed65 []byte) (types.Hash, error) {
	comp33, err := crypto.CompressPubkey(uncompressed65)
	if err != nil {
		return types.ZeroHash, err
	}
	h160 := crypto.Hash160(comp33[:])
	sha := sha256.Sum256(h160[:])
	return types.Hash(sha), nil
}

func SignSwapRetrieveAssets(sender types.Address, priv32 [32]byte, pubKeyB64 string) (string, error) {
	const swapHeader = "Zenon secp256k1 signature:"
	const swapPref = "ZNN swap retrieve assets "
	body := swapPref + pubKeyB64 + " " + sender.String()
	preimage := make([]byte, 0, 1+len(swapHeader)+1+len(body))
	preimage = append(preimage, byte(len(swapHeader)))
	preimage = append(preimage, swapHeader...)
	preimage = append(preimage, byte(len(body)&0xff))
	preimage = append(preimage, body...)
	h1 := sha256.Sum256(preimage)
	digest := sha256.Sum256(h1[:])
	recSig, err := crypto.SignRecoverable(digest[:], priv32[:])
	if err != nil {
		return "", err
	}
	// Zenon swap signature format: [31 + recID] || r(32) || s(32)
	var out [65]byte
	out[0] = 31 + recSig[64]
	copy(out[1:65], recSig[0:64])
	return base64.StdEncoding.EncodeToString(out[:]), nil
}

func writeProducerKeyfile(walletDir string, ks *wallet.KeyStore) (types.Address, string, error) {
	if err := os.MkdirAll(walletDir, 0o755); err != nil {
		return types.ZeroAddress, "", err
	}
	kp, err := ks.DeriveForIndex(0)
	if err != nil {
		return types.ZeroAddress, "", err
	}
	addr := kp.Address
	fileName := addr.String()
	fullPath := filepath.Join(walletDir, fileName)
	kf, err := ks.Encrypt(KeyfilePassword)
	if err != nil {
		return types.ZeroAddress, "", err
	}
	kf.Path = fullPath
	if err := kf.Write(fullPath); err != nil {
		return types.ZeroAddress, "", err
	}
	return addr, fileName, nil
}

func InitMixedCluster(workDir, refBin, v1Bin, rsBin string, basePort uint16, reuseExisting bool) (*MixedCluster, error) {
	const sentinel = ".mixed_testnet_fuzzer_workdir"
	if !reuseExisting {
		if info, err := os.Stat(workDir); err == nil && info.IsDir() {
			entries, err := os.ReadDir(workDir)
			if err != nil {
				return nil, fmt.Errorf("inspect workdir %s: %w", workDir, err)
			}
			_, hasSentinel := os.Stat(filepath.Join(workDir, sentinel))
			if len(entries) > 0 && hasSentinel != nil {
				return nil, fmt.Errorf("refusing to delete non-empty --work-dir %s without %s marker", workDir, sentinel)
			}
			if err := os.RemoveAll(workDir); err != nil {
				return nil, fmt.Errorf("clean previous workdir %s: %w", workDir, err)
			}
		}
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(workDir, sentinel), []byte("mixed_testnet_fuzzer_go\n"), 0o644); err != nil {
			return nil, err
		}
	} else {
		if _, err := os.Stat(filepath.Join(workDir, "genesis.json")); err != nil {
			return nil, fmt.Errorf("--start-phase > 1 requires existing %s", filepath.Join(workDir, "genesis.json"))
		}
	}

	masterKS, err := wallet.NewKeyStoreFromMnemonic(TestnetMnemonic)
	if err != nil {
		return nil, fmt.Errorf("load master mnemonic: %w", err)
	}

	threeWay := rsBin != ""
	nodes := make([]*ValidatorNode, 0, 6)
	genesisPillars := make([]map[string]any, 0, 6)

	type balPair struct {
		znn common.Uint256
		qsr common.Uint256
	}
	genBals := make(map[types.Address]*balPair)
	addBal := func(addr types.Address, z, q common.Uint256) {
		bp, ok := genBals[addr]
		if !ok {
			bp = &balPair{}
			genBals[addr] = bp
		}
		bp.znn, _ = bp.znn.Add(z)
		bp.qsr, _ = bp.qsr.Add(q)
	}

	addBal(types.AcceleratorContract, Coins(1_000_000), Coins(10_000_000))

	totalFusedQSR := common.ZeroUint256()
	var genesisFusions []map[string]any
	var genesisFusionIDs []GenesisFusionID
	addGenesisFusion := func(owner, beneficiary types.Address, qsrCoins uint64, tag string) {
		amt := Coins(qsrCoins)
		id := types.Hash(crypto.SHA3256([]byte("genesis-fusion:"), []byte(tag)))
		totalFusedQSR, _ = totalFusedQSR.Add(amt)
		genesisFusionIDs = append(genesisFusionIDs, GenesisFusionID{Owner: owner, ID: id})
		amtU64, _ := amt.Uint64()
		genesisFusions = append(genesisFusions, map[string]any{
			"owner":              owner.String(),
			"id":                 id.String(),
			"amount":             amtU64,
			"withdrawHeight":     1,
			"beneficiaryAddress": beneficiary.String(),
		})
	}

	for i := 0; i < 6; i++ {
		var kind NodeImpl
		var short, bin string
		if threeWay {
			switch {
			case i < 2:
				kind, short, bin = ImplRef, fmt.Sprintf("ref%d", i+1), refBin
			case i < 4:
				kind, short, bin = ImplV1, fmt.Sprintf("v1_%d", i-1), v1Bin
			default:
				kind, short, bin = ImplRS, fmt.Sprintf("rs%d", i-3), rsBin
			}
		} else {
			if i < 3 {
				kind, short, bin = ImplRef, fmt.Sprintf("ref%d", i+1), refBin
			} else {
				kind, short, bin = ImplV1, fmt.Sprintf("v1_%d", i-2), v1Bin
			}
		}
		pillarName := fmt.Sprintf("%s-pillar", strings.ReplaceAll(short, "_", "-"))
		dataDir := filepath.Join(workDir, short)
		walletDir := filepath.Join(dataDir, "wallet")
		if err := os.MkdirAll(walletDir, 0o755); err != nil {
			return nil, err
		}

		entropy := make([]byte, 16)
		entropy[0] = 0xA0 + byte(i)
		entropy[15] = 0x50 + byte(i)
		prodKS, err := wallet.NewKeyStoreFromEntropy(entropy)
		if err != nil {
			return nil, err
		}
		prodKP, err := prodKS.DeriveForIndex(0)
		if err != nil {
			return nil, err
		}
		var prodAddr types.Address
		var prodKeyfileName string
		if reuseExisting {
			prodAddr = prodKP.Address
			prodKeyfileName = prodAddr.String()
		} else {
			prodAddr, prodKeyfileName, err = writeProducerKeyfile(walletDir, prodKS)
			if err != nil {
				return nil, err
			}
		}

		ownerKP, err := masterKS.DeriveForIndex(uint32(10 + i))
		if err != nil {
			return nil, err
		}
		ownerAddr := ownerKP.Address

		addBal(ownerAddr, Coins(50_000), Coins(500_000))
		addBal(prodAddr, Coins(1_000), Coins(50_000))
		addGenesisFusion(ownerAddr, ownerAddr, 20_000, fmt.Sprintf("owner-%d", i))
		addGenesisFusion(ownerAddr, prodAddr, 10_000, fmt.Sprintf("prod-%d", i))

		netPK, _, err := deterministicSecpKey(short, byte(i))
		if err != nil {
			return nil, err
		}
		netPrivHex := netPK.Hex()
		if !reuseExisting {
			if err := os.WriteFile(filepath.Join(dataDir, "network-private-key"), []byte(netPrivHex), 0o600); err != nil {
				return nil, err
			}
		}
		p2pPort := basePort + uint16(i*10)
		httpPort := basePort + uint16(i*10) + 1
		wsPort := basePort + uint16(i*10) + 2

		nid := netPK.NodeID()
		enode := fmt.Sprintf("enode://%s@127.0.0.1:%d", hex.EncodeToString(nid[:]), p2pPort)
		pid, err := libp2p.PeerIDFromNodeID(nid)
		if err != nil {
			return nil, fmt.Errorf("derive libp2p peerID for %s: %w", short, err)
		}
		multiaddr := fmt.Sprintf("/ip4/127.0.0.1/tcp/%d/p2p/%s", p2pPort, pid.String())

		genesisPillars = append(genesisPillars, map[string]any{
			"Name":                         pillarName,
			"BlockProducingAddress":        prodAddr.String(),
			"RewardWithdrawAddress":        ownerAddr.String(),
			"StakeAddress":                 ownerAddr.String(),
			"Amount":                       uint64(1_500_000_000_000),
			"RegistrationTime":             0,
			"RevokeTime":                   0,
			"GiveBlockRewardPercentage":    0,
			"GiveDelegateRewardPercentage": 100,
			"PillarType":                   1,
		})

		nodes = append(nodes, &ValidatorNode{
			Idx:                 i,
			Name:                short,
			PillarName:          pillarName,
			Kind:                kind,
			Binary:              bin,
			DataDir:             dataDir,
			LogPath:             filepath.Join(workDir, short+".log"),
			P2PPort:             p2pPort,
			HTTPPort:            httpPort,
			WSPort:              wsPort,
			NetPrivHex:          netPrivHex,
			Enode:               enode,
			Multiaddr:           multiaddr,
			PeerID:              pid.String(),
			ProducerAddr:        prodAddr,
			ProducerKeyfileName: prodKeyfileName,
			OwnerAccount:        NewTestAccount(short+"-owner", ownerKP, ChainID),
			ProducerAccount:     NewTestAccount(short+"-producer", prodKP, ChainID),
			RPC:                 NewRPCClient(short, httpPort, wsPort),
		})
	}

	addBal(types.PillarContract, Coins(6*15_000), common.ZeroUint256())

	sporkKP, err := masterKS.DeriveForIndex(20)
	if err != nil {
		return nil, err
	}
	sporkAcct := NewTestAccount("spork-admin", sporkKP, ChainID)
	addBal(sporkAcct.Address, Coins(50_000), Coins(500_000))
	addGenesisFusion(sporkAcct.Address, sporkAcct.Address, 20_000, "spork-admin")

	funderKP, err := masterKS.DeriveForIndex(21)
	if err != nil {
		return nil, err
	}
	funder := NewTestAccount("funder", funderKP, ChainID)
	addBal(funder.Address, Coins(500_000), Coins(5_000_000))
	addGenesisFusion(funder.Address, funder.Address, 50_000, "funder")

	users := make([]TestAccount, 0, 20)
	for u := uint32(0); u < 20; u++ {
		kp, err := masterKS.DeriveForIndex(30 + u)
		if err != nil {
			return nil, err
		}
		acct := NewTestAccount(fmt.Sprintf("user-%d", u), kp, ChainID)
		if u < 18 {
			addBal(acct.Address, Coins(50_000), Coins(500_000))
			if u < 16 {
				addGenesisFusion(acct.Address, acct.Address, 15_000, fmt.Sprintf("user-%d", u))
			}
		} else if u == 18 {
			// PoW-only funded user with 0 fused plasma!
			addBal(acct.Address, Coins(10_000), Coins(100_000))
		}
		// user-19 stays unfunded/unseen at genesis (S-7 stale-ack test!)
		users = append(users, acct)
	}

	addBal(types.PlasmaContract, common.ZeroUint256(), totalFusedQSR)

	// Two deterministic SwapConfig entries
	var swapEntries []SwapKeyEntry
	var swapJSONEntries []map[string]any
	for sIdx := byte(0); sIdx < 2; sIdx++ {
		sk, priv32, err := deterministicSecpKey("swap-legacy", sIdx)
		if err != nil {
			return nil, err
		}
		pub65 := sk.PublicKey65()
		pubB64 := base64.StdEncoding.EncodeToString(pub65[:])
		kid, err := swapPubKeyToKeyIDHash(pub65[:])
		if err != nil {
			return nil, err
		}
		swapEntries = append(swapEntries, SwapKeyEntry{
			SecpPriv:  priv32,
			PubKeyB64: pubB64,
			KeyIDHash: kid,
			Znn:       Coins(500),
			Qsr:       Coins(5_000),
		})
		swapJSONEntries = append(swapJSONEntries, map[string]any{
			"keyIdHash": kid.String(),
			"znn":       uint64(500 * OneCoin),
			"qsr":       uint64(5_000 * OneCoin),
		})
	}

	// Deterministic sorted GenesisBlocks + exact totalSupply
	addrs := make([]types.Address, 0, len(genBals))
	for a := range genBals {
		addrs = append(addrs, a)
	}
	sort.Slice(addrs, func(i, j int) bool { return addrs[i].String() < addrs[j].String() })

	totalZNN := common.ZeroUint256()
	totalQSR := common.ZeroUint256()
	var genesisBlocksJSON []map[string]any
	for _, a := range addrs {
		bp := genBals[a]
		bl := map[string]any{}
		if !bp.znn.IsZero() {
			totalZNN, _ = totalZNN.Add(bp.znn)
			u, _ := bp.znn.Uint64()
			bl[types.ZnnTokenStandard.String()] = u
		}
		if !bp.qsr.IsZero() {
			totalQSR, _ = totalQSR.Add(bp.qsr)
			u, _ := bp.qsr.Uint64()
			bl[types.QsrTokenStandard.String()] = u
		}
		if len(bl) > 0 {
			genesisBlocksJSON = append(genesisBlocksJSON, map[string]any{
				"Address":     a.String(),
				"BalanceList": bl,
			})
		}
	}

	nowSec := uint64(time.Now().Unix())
	genesisTS := (nowSec/10)*10 - 30

	sporksJSON := []map[string]any{
		{"id": types.AcceleratorSpork.String(), "name": "az", "description": "Accelerator-Z", "activated": true, "enforcementHeight": 0},
		{"id": types.HtlcSpork.String(), "name": "htlc", "description": "HTLC", "activated": true, "enforcementHeight": 0},
		{"id": types.BridgeAndLiquiditySpork.String(), "name": "bridge-liq", "description": "Bridge and Liquidity", "activated": true, "enforcementHeight": 0},
		{"id": types.Libp2pSpork.String(), "name": "libp2p", "description": "Activates the libp2p networking stack", "activated": false, "enforcementHeight": 0},
		{"id": types.DynamicPlasmaSpork.String(), "name": "dynamic-plasma", "description": "Activates Dynamic Plasma", "activated": false, "enforcementHeight": 0},
		{"id": types.PtlcSpork.String(), "name": "ptlc", "description": "Activates PTLC", "activated": false, "enforcementHeight": 0},
		{"id": types.EmbeddedRefundSpork.String(), "name": "embedded-refund", "description": "Refund of failed contract-to-contract sends", "activated": false, "enforcementHeight": 0},
		{"id": types.EpochRewardTermsSpork.String(), "name": "epoch-reward-terms", "description": "Per-epoch pillar reward terms", "activated": false, "enforcementHeight": 0},
	}

	totalZNNU64, _ := totalZNN.Uint64()
	totalQSRU64, _ := totalQSR.Uint64()
	genesisObj := map[string]any{
		"ChainIdentifier":     ChainID,
		"ExtraData":           "ZENON 6-NODE MIXED ADVERSARIAL TESTNET (GO-ZENON-V1)",
		"GenesisTimestampSec": genesisTS,
		"SporkAddress":        sporkAcct.Address.String(),
		"PillarConfig": map[string]any{
			"Pillars":       genesisPillars,
			"Delegations":   []any{},
			"LegacyEntries": []any{},
		},
		"TokenConfig": map[string]any{
			"Tokens": []map[string]any{
				{
					"owner":         types.TokenContract.String(),
					"tokenName":     "ZNN",
					"tokenSymbol":   "ZNN",
					"tokenDomain":   "zenon.devnet",
					"totalSupply":   totalZNNU64,
					"maxSupply":     uint64(9_007_199_254_740_991),
					"decimals":      8,
					"isMintable":    true,
					"isBurnable":    true,
					"isUtility":     true,
					"tokenStandard": types.ZnnTokenStandard.String(),
				},
				{
					"owner":         types.TokenContract.String(),
					"tokenName":     "QSR",
					"tokenSymbol":   "QSR",
					"tokenDomain":   "zenon.devnet",
					"totalSupply":   totalQSRU64,
					"maxSupply":     uint64(9_007_199_254_740_991),
					"decimals":      8,
					"isMintable":    true,
					"isBurnable":    true,
					"isUtility":     true,
					"tokenStandard": types.QsrTokenStandard.String(),
				},
			},
		},
		"PlasmaConfig":  map[string]any{"Fusions": genesisFusions},
		"SwapConfig":    map[string]any{"Entries": swapJSONEntries},
		"SporkConfig":   map[string]any{"Sporks": sporksJSON},
		"GenesisBlocks": map[string]any{"Blocks": genesisBlocksJSON},
	}

	genesisPath := filepath.Join(workDir, "genesis.json")
	if !reuseExisting {
		rawGen, err := json.MarshalIndent(genesisObj, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(genesisPath, rawGen, 0o644); err != nil {
			return nil, err
		}
	}

	gcfg, err := genesis.LoadGenesisFile(genesisPath)
	if err != nil {
		return nil, fmt.Errorf("load generated genesis: %w", err)
	}
	if err := genesis.CheckGenesis(gcfg); err != nil {
		return nil, fmt.Errorf("generated genesis failed CheckGenesis: %w", err)
	}
	gres, err := genesis.BuildGenesis(gcfg)
	if err != nil {
		return nil, fmt.Errorf("generated genesis failed BuildGenesis: %w", err)
	}

	c := &MixedCluster{
		WorkDir:            workDir,
		GenesisPath:        genesisPath,
		GenesisHash:        gres.GenesisHash,
		RefBin:             refBin,
		V1Bin:              v1Bin,
		RSBin:              rsBin,
		ThreeWay:           threeWay,
		Nodes:              nodes,
		SporkAccount:       sporkAcct,
		Funder:             funder,
		Users:              users,
		GenesisFusionIDs:   genesisFusionIDs,
		SwapEntries:        swapEntries,
		RefProducedHeights: make(map[uint64]struct{}),
		V1ProducedHeights:  make(map[uint64]struct{}),
		RSProducedHeights:  make(map[uint64]struct{}),
	}
	if !reuseExisting {
		if err := c.ConfigureFullMesh(3, ""); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (c *MixedCluster) Ref1Idx() int { return 0 }
func (c *MixedCluster) V1_1Idx() int {
	if c.ThreeWay {
		return 2
	}
	return 3
}
func (c *MixedCluster) Ref1() *RPCClient { return c.Nodes[c.Ref1Idx()].RPC }
func (c *MixedCluster) V1_1() *RPCClient { return c.Nodes[c.V1_1Idx()].RPC }

func (c *MixedCluster) RecordFinding(severity, phase, title, details string) {
	f := Finding{Severity: severity, Phase: phase, Title: title, Details: details}
	fmt.Fprintf(os.Stderr, "  [FINDING][%s][%s] %s: %s\n", f.Severity, f.Phase, f.Title, f.Details)
	c.Findings = append(c.Findings, f)
}

func (c *MixedCluster) ConfigureFullMesh(minConnectedPeers int, p2pBackend string) error {
	allEnodes := make([]string, len(c.Nodes))
	allAddrs := make([]string, len(c.Nodes))
	for i, n := range c.Nodes {
		allEnodes[i] = n.Enode
		allAddrs[i] = n.Multiaddr
	}
	for i, n := range c.Nodes {
		var seeders, bootstrap []string
		for j := range c.Nodes {
			if j != i {
				seeders = append(seeders, allEnodes[j])
				bootstrap = append(bootstrap, allAddrs[j])
			}
		}
		if err := n.WriteConfig(c.GenesisPath, seeders, bootstrap, minConnectedPeers, p2pBackend); err != nil {
			return err
		}
	}
	return nil
}

// Configure3v3Partition isolates nodes[0..3] vs nodes[3..6] into two completely disconnected 3-validator islands.
func (c *MixedCluster) Configure3v3Partition(minConnectedPeers int) error {
	for i, n := range c.Nodes {
		n.ClearPeerstore()
		start, end := 0, 3
		if i >= 3 {
			start, end = 3, 6
		}
		var seeders, bootstrap []string
		for j := start; j < end; j++ {
			if j != i {
				seeders = append(seeders, c.Nodes[j].Enode)
				bootstrap = append(bootstrap, c.Nodes[j].Multiaddr)
			}
		}
		if err := n.WriteConfig(c.GenesisPath, seeders, bootstrap, minConnectedPeers, ""); err != nil {
			return err
		}
	}
	return nil
}

func (c *MixedCluster) StartAll() error {
	for _, n := range c.Nodes {
		if err := n.Start(); err != nil {
			return err
		}
	}
	return nil
}

func (c *MixedCluster) StopAll() {
	for _, n := range c.Nodes {
		n.SignalTERM()
	}
	for _, n := range c.Nodes {
		n.StopGraceful()
	}
	c.StopColdNodes()
}

func (c *MixedCluster) StopColdNodes() {
	for _, cp := range c.coldProcs {
		if cp.cmd != nil && cp.cmd.Process != nil {
			_ = cp.cmd.Process.Kill()
			_ = cp.cmd.Wait()
		}
		if cp.logFile != nil {
			_ = cp.logFile.Close()
		}
	}
	c.coldProcs = nil
}

func (c *MixedCluster) WaitReady(indices []int, minPeers int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		allOK := true
		for _, i := range indices {
			if !c.Nodes[i].IsRunning() {
				return fmt.Errorf("node %s exited prematurely while waiting for readiness (check %s)", c.Nodes[i].Name, c.Nodes[i].LogPath)
			}
			ni, err := c.Nodes[i].RPC.NetworkInfo()
			if err != nil || ni.NumPeers < minPeers {
				allOK = false
				break
			}
		}
		if allOK {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	var st []string
	for _, i := range indices {
		p := -1
		if ni, err := c.Nodes[i].RPC.NetworkInfo(); err == nil {
			p = ni.NumPeers
		}
		st = append(st, fmt.Sprintf("%s:peers=%d", c.Nodes[i].Name, p))
	}
	return fmt.Errorf("cluster not ready (need >=%d peers) within %s: %s", minPeers, timeout, strings.Join(st, ", "))
}

func (c *MixedCluster) WaitAllHeight(indices []int, minHeight uint64, timeout time.Duration) (uint64, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		minH := ^uint64(0)
		ok := true
		for _, i := range indices {
			fm, err := c.Nodes[i].RPC.FrontierMomentum()
			if err != nil {
				ok = false
				continue
			}
			if fm.Height < minH {
				minH = fm.Height
			}
			if fm.Height < minHeight {
				ok = false
			}
		}
		if ok && minH != ^uint64(0) {
			return minH, nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	var hs []string
	for _, i := range indices {
		s := "ERR"
		if fm, err := c.Nodes[i].RPC.FrontierMomentum(); err == nil {
			s = strconv.FormatUint(fm.Height, 10)
		}
		hs = append(hs, fmt.Sprintf("%s=%s", c.Nodes[i].Name, s))
	}
	return 0, fmt.Errorf("nodes did not all reach height %d within %s: %s", minHeight, timeout, strings.Join(hs, ", "))
}

func (c *MixedCluster) AssertNoChainSplit(phase string, indices []int, fromHeight *uint64) (uint64, error) {
	type pair struct {
		idx int
		fm  RPCMomentum
	}
	frontiers := make([]pair, 0, len(indices))
	minH := ^uint64(0)
	maxH := uint64(0)
	for _, i := range indices {
		fm, err := c.Nodes[i].RPC.FrontierMomentum()
		if err != nil {
			return 0, fmt.Errorf("%s: frontier_momentum on %s: %w", phase, c.Nodes[i].Name, err)
		}
		frontiers = append(frontiers, pair{i, fm})
		if fm.Height < minH {
			minH = fm.Height
		}
		if fm.Height > maxH {
			maxH = fm.Height
		}
	}
	if maxH-minH > 4 {
		var parts []string
		for _, p := range frontiers {
			hPrefix := p.fm.Hash
			if len(hPrefix) > 10 {
				hPrefix = hPrefix[:10]
			}
			parts = append(parts, fmt.Sprintf("%s=%d (%s)", c.Nodes[p.idx].Name, p.fm.Height, hPrefix))
		}
		c.RecordFinding("HIGH", phase, "Large height skew across validators", strings.Join(parts, ", "))
	}

	startH := c.LastVerifiedHeight + 1
	if startH < 1 {
		startH = 1
	}
	if fromHeight != nil {
		startH = *fromHeight
	}
	if startH > minH {
		return minH, nil
	}

	prodKind := make(map[string]NodeImpl, len(c.Nodes))
	for _, n := range c.Nodes {
		prodKind[n.ProducerAddr.String()] = n.Kind
	}

	for h := startH; h <= minH; {
		count := minH - h + 1
		if count > 100 {
			count = 100
		}
		type nodeList struct {
			idx  int
			list []RPCMomentum
		}
		perNode := make([]nodeList, 0, len(indices))
		for _, i := range indices {
			list, err := c.Nodes[i].RPC.MomentumsByHeight(h, count)
			if err != nil {
				return 0, err
			}
			if uint64(len(list)) != count {
				return 0, fmt.Errorf("%s: %s returned %d momentums for %d..%d (expected %d)", phase, c.Nodes[i].Name, len(list), h, h+count-1, count)
			}
			for off, m := range list {
				if m.Height != h+uint64(off) {
					return 0, fmt.Errorf("%s: %s returned height %d at offset %d (expected %d)", phase, c.Nodes[i].Name, m.Height, off, h+uint64(off))
				}
			}
			perNode = append(perNode, nodeList{i, list})
		}

		baseIdx := perNode[0].idx
		baseList := perNode[0].list
		for off, refM := range baseList {
			switch prodKind[refM.Producer] {
			case ImplRef:
				c.RefProducedHeights[refM.Height] = struct{}{}
			case ImplV1:
				c.V1ProducedHeights[refM.Height] = struct{}{}
			case ImplRS:
				c.RSProducedHeights[refM.Height] = struct{}{}
			}
			for _, other := range perNode[1:] {
				otherM := other.list[off]
				if !refM.Equal(otherM) {
					dumpPath := filepath.Join(c.WorkDir, fmt.Sprintf("CHAIN_SPLIT_h%d.json", refM.Height))
					dump, _ := json.MarshalIndent(map[string]any{
						"phase":      phase,
						"height":     refM.Height,
						"node_a":     c.Nodes[baseIdx].Name,
						"momentum_a": refM,
						"node_b":     c.Nodes[other.idx].Name,
						"momentum_b": otherM,
					}, "", "  ")
					_ = os.WriteFile(dumpPath, dump, 0o644)
					c.RecordFinding("CRITICAL", phase, fmt.Sprintf("CHAIN SPLIT at height %d", refM.Height),
						fmt.Sprintf("%s hash=%s changes=%s vs %s hash=%s changes=%s (dumped to %s)",
							c.Nodes[baseIdx].Name, refM.Hash, refM.ChangesHash,
							c.Nodes[other.idx].Name, otherM.Hash, otherM.ChangesHash, dumpPath))
					return 0, fmt.Errorf("CHAIN SPLIT DETECTED at height %d in %s (dumped to %s)", refM.Height, phase, dumpPath)
				}
			}
		}
		h += count
	}

	if minH > c.LastVerifiedHeight {
		c.LastVerifiedHeight = minH
	}

	// Scan v1 (and rs) node logs for panics/fatals
	for _, i := range indices {
		if c.Nodes[i].Kind == ImplV1 || c.Nodes[i].Kind == ImplRS {
			if bad := c.Nodes[i].ScanLogForPanics(); len(bad) > 0 {
				if len(bad) > 5 {
					bad = bad[:5]
				}
				c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Panic/fatal in %s.log", c.Nodes[i].Name), strings.Join(bad, " | "))
			}
		}
	}
	return minH, nil
}

func (c *MixedCluster) AssertEmbeddedStateParity(phase string) error {
	ref := c.Ref1()
	v1 := c.V1_1()
	queries := []struct {
		method string
		params any
	}{
		{"embedded.pillar.getAll", []any{0, 100}},
		{"embedded.pillar.getQsrRegistrationCost", []any{}},
		{"embedded.token.getAll", []any{0, 100}},
		{"embedded.sentinel.getAllActive", []any{0, 100}},
		{"embedded.spork.getAll", []any{0, 100}},
		{"embedded.accelerator.getAll", []any{0, 100}},
		{"embedded.bridge.getBridgeInfo", []any{}},
		{"embedded.bridge.getSecurityInfo", []any{}},
		{"embedded.liquidity.getLiquidityInfo", []any{}},
		{"embedded.liquidity.getSecurityInfo", []any{}},
		{"embedded.swap.getAssets", []any{}},
		{"embedded.swap.getLegacyPillars", []any{}},
	}

	for attempt := 0; attempt < 20; attempt++ {
		gh, e1 := ref.FrontierMomentum()
		vh, e2 := v1.FrontierMomentum()
		if e1 == nil && e2 == nil && gh.Height == vh.Height {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}

	stripPillarAsyncStats := func(raw json.RawMessage) json.RawMessage {
		var obj map[string]any
		if json.Unmarshal(raw, &obj) != nil {
			return raw
		}
		if list, ok := obj["list"].([]any); ok {
			for _, item := range list {
				if m, ok := item.(map[string]any); ok {
					// Reference go-zenon caches pillar currentStats asynchronously on a 5m TTL
					// while go-zenon-v1 computes exact live frontier currentStats synchronously.
					// Still compare every consensus-backed field (name, rank, weight, addresses,
					// reward splits, revoke windows) strictly against ref1!
					delete(m, "currentStats")
				}
			}
		}
		b, _ := json.Marshal(obj)
		return b
	}

	for _, q := range queries {
		matched := false
		var lastDiff string
		for attempt := 0; attempt < 4; attempt++ {
			gRaw, gRPCErr, gErr := ref.CallRaw(q.method, q.params)
			vRaw, vRPCErr, vErr := v1.CallRaw(q.method, q.params)
			if gErr != nil || vErr != nil || gRPCErr != nil || vRPCErr != nil {
				lastDiff = fmt.Sprintf("ref=(%v,%v) vs v1=(%v,%v)", gRPCErr, gErr, vRPCErr, vErr)
				time.Sleep(400 * time.Millisecond)
				continue
			}
			cmpG, cmpV := gRaw, vRaw
			if q.method == "embedded.pillar.getAll" {
				cmpG = stripPillarAsyncStats(gRaw)
				cmpV = stripPillarAsyncStats(vRaw)
			}
			if jsonEqualBytes(cmpG, cmpV) {
				matched = true
				break
			}
			lastDiff = fmt.Sprintf("ref=%s vs v1=%s", truncStr(string(cmpG), 300), truncStr(string(cmpV), 300))
			time.Sleep(400 * time.Millisecond)
		}
		if !matched {
			c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Embedded RPC state mismatch on %s", q.method), lastDiff)
			return fmt.Errorf("%s: embedded state mismatch on %s: %s", phase, q.method, lastDiff)
		}
	}
	return nil
}

func (c *MixedCluster) SpawnColdSyncNode(name string, kind NodeImpl, targetIdx int, p2pPort, httpPort, wsPort uint16) (*RPCClient, error) {
	dataDir := filepath.Join(c.WorkDir, name)
	_ = os.RemoveAll(dataDir)
	if err := os.MkdirAll(filepath.Join(dataDir, "wallet"), 0o755); err != nil {
		return nil, err
	}
	target := c.Nodes[targetIdx]
	cfg := map[string]any{
		"DataPath":    dataDir,
		"WalletPath":  filepath.Join(dataDir, "wallet"),
		"GenesisFile": c.GenesisPath,
		"Name":        name,
		"LogLevel":    "info",
		"RPC":         localOnlyRPCConfig(httpPort, wsPort, false),
		"Net": map[string]any{
			"ListenHost":        "127.0.0.1",
			"ListenPort":        p2pPort,
			"P2PBackend":        "libp2p",
			"MinPeers":          0,
			"MinConnectedPeers": 1,
			"MaxPeers":          10,
			"MaxPendingPeers":   10,
			"Seeders":           []string{target.Enode},
			"BootstrapPeers":    []string{target.Multiaddr},
			"NATPortMap":        false,
		},
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
		return nil, err
	}
	lf, err := os.Create(filepath.Join(c.WorkDir, name+".log"))
	if err != nil {
		return nil, err
	}
	bin := c.RefBin
	switch kind {
	case ImplV1:
		bin = c.V1Bin
	case ImplRS:
		bin = c.RSBin
	}
	cmd := exec.Command(bin, "--data", dataDir, "--config", cfgPath)
	cmd.Stdout = lf
	cmd.Stderr = lf
	if err := cmd.Start(); err != nil {
		_ = lf.Close()
		return nil, fmt.Errorf("spawn cold sync node %s: %w", name, err)
	}
	c.coldProcs = append(c.coldProcs, coldProc{name: name, cmd: cmd, logFile: lf})
	return NewRPCClient(name, httpPort, wsPort), nil
}

func (c *MixedCluster) NodeRSSKiB(idx int) uint64 {
	pid := c.Nodes[idx].PID()
	if pid == 0 {
		return 0
	}
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
	return v
}

func (c *MixedCluster) ProductionSummary() map[string]int {
	m := map[string]int{
		"ref_momentums": len(c.RefProducedHeights),
		"v1_momentums":  len(c.V1ProducedHeights),
	}
	if c.ThreeWay {
		m["rs_momentums"] = len(c.RSProducedHeights)
	}
	return m
}

func truncStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
