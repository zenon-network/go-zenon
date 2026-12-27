package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/genesis"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

// MockNodeOptions configures a deterministic MockNode for integration testing
// and multi-node simulations.
type MockNodeOptions struct {
	Name              string
	DataPath          string
	GenesisConfig     *genesis.GenesisConfig
	Params            *common.ProtocolParams
	ProducerKey       *wallet.KeyPair // nil for non-producing observer
	NetKey            *p2p.PrivateKey
	Clock             common.Clock
	P2PBackend        string // "", "auto", "legacy", "libp2p"
	DisableP2P        bool
	EnableRPC         bool
	SporkPollInterval time.Duration
	LogWriter         io.Writer
}

// MockNode wraps a live *Node configured with ephemeral ports, lightweight
// Pebble caches, deterministic MockClock support, and convenience helpers for
// slot production, HTTP RPC calls, transaction submission, and peering.
type MockNode struct {
	*Node
	Clock  common.Clock
	client *http.Client
}

// NewMockNode builds and starts a deterministic full-stack MockNode.
func NewMockNode(ctx context.Context, opts MockNodeOptions) (*MockNode, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.DataPath == "" {
		return nil, fmt.Errorf("%w: MockNodeOptions.DataPath is required", ErrInvalidConfig)
	}
	name := opts.Name
	if name == "" {
		name = "mock-znn"
	}

	emptyPeerstore := ""
	cfg := DefaultConfig()
	cfg.DataPath = opts.DataPath
	cfg.WalletPath = opts.DataPath + "/wallet"
	cfg.Name = name
	cfg.LogLevel = "error"
	cfg.RPC.EnableHTTP = opts.EnableRPC
	cfg.RPC.EnableWS = opts.EnableRPC
	cfg.RPC.HTTPHost = "127.0.0.1"
	cfg.RPC.HTTPPort = 0 // ephemeral port
	cfg.RPC.WSHost = "127.0.0.1"
	cfg.RPC.WSPort = 0 // ephemeral port
	cfg.RPC.HTTPVirtualHosts = []string{"localhost", "127.0.0.1"}
	cfg.Net.ListenHost = "127.0.0.1"
	cfg.Net.ListenPort = 0 // ephemeral port
	cfg.Net.P2PBackend = opts.P2PBackend
	cfg.Net.MinPeers = 0
	cfg.Net.MinConnectedPeers = 0
	cfg.Net.Seeders = nil
	cfg.Net.BootstrapPeers = nil
	cfg.Net.PeerstoreDir = &emptyPeerstore

	clk := opts.Clock
	if clk == nil {
		clk = common.NewRealClock()
	}
	logOut := opts.LogWriter
	if logOut == nil {
		logOut = io.Discard
	}
	pollInt := opts.SporkPollInterval
	if pollInt <= 0 {
		pollInt = 50 * time.Millisecond
	}

	n, err := New(cfg, Options{
		GenesisConfig:       opts.GenesisConfig,
		Params:              opts.Params,
		ProducerKey:         opts.ProducerKey,
		NetKey:              opts.NetKey,
		Clock:               clk,
		LogWriter:           logOut,
		SharedCacheBytes:    8 << 20, // 8 MiB for lightweight multi-node runs
		PebbleMemTableBytes: 4 << 20, // 4 MiB memtable
		DisableDiscovery:    true,
		DisableP2P:          opts.DisableP2P,
		DisableAutoSlotLoop: true,
		SporkPollInterval:   pollInt,
		Version:             "0.0.1-mock",
		Commit:              "mock-node",
	})
	if err != nil {
		return nil, err
	}
	if err := n.Start(ctx); err != nil {
		return nil, err
	}

	return &MockNode{
		Node:  n,
		Clock: clk,
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
	}, nil
}

// NewDeterministicKeyPair derives a reproducible Ed25519 KeyPair from seedTag.
func NewDeterministicKeyPair(seedTag byte) *wallet.KeyPair {
	var seed [32]byte
	for i := range seed {
		seed[i] = seedTag + byte(i*13+7)
	}
	pub, priv, err := crypto.Ed25519KeyPairFromSeed(seed[:])
	if err != nil {
		panic(err)
	}
	return &wallet.KeyPair{
		Public:  pub,
		Private: priv,
		Address: types.PubKeyToAddress(pub),
	}
}

// BuildTestGenesis constructs a valid, conservation-checked GenesisConfig with
// the supplied pillars, spork authority, and funded user accounts, pre-creating
// all 8 implemented Zenon sporks (inactive at genesis) so tests can activate
// any spork live via SporkContract.ActivateSpork.
func BuildTestGenesis(
	chainID uint64,
	genesisTs int64,
	pillars []*wallet.KeyPair,
	sporkKey *wallet.KeyPair,
	users []*wallet.KeyPair,
	params *common.ProtocolParams,
) (*genesis.GenesisConfig, error) {
	if params == nil {
		params = common.AlphanetParams()
	}
	if len(pillars) == 0 {
		return nil, fmt.Errorf("%w: at least one pillar required", ErrInvalidConfig)
	}
	if sporkKey == nil {
		return nil, fmt.Errorf("%w: spork key required", ErrInvalidConfig)
	}

	cfg := params.Config()
	oneCoin := cfg.OneCoin

	pillarStake := cfg.PillarRegisterZnnAmount // 15,000 ZNN each
	userZnn, _ := common.FromUint64(50_000).Mul(oneCoin)
	userQsr, _ := common.FromUint64(50_000).Mul(oneCoin)
	fusionAmt, _ := common.FromUint64(5_000).Mul(oneCoin) // 5,000 QSR fused each

	var pillarInfos []*genesis.PillarGenesisInfo
	var delegations []*genesis.DelegationGenesisInfo
	var fusions []*genesis.FusionGenesisInfo
	var blocks []*genesis.GenesisBlockConfig

	totalZnn := common.ZeroUint256()
	totalQsr := common.ZeroUint256()
	pillarZnnPool := common.ZeroUint256()
	plasmaQsrPool := common.ZeroUint256()

	addZnn := func(a common.Uint256) {
		totalZnn, _ = totalZnn.Add(a)
	}
	addQsr := func(a common.Uint256) {
		totalQsr, _ = totalQsr.Add(a)
	}

	// Register each pillar + give each pillar's producer address ZNN (delegated to itself) + fused QSR.
	for i, kp := range pillars {
		name := fmt.Sprintf("pillar-%d", i+1)
		pillarInfos = append(pillarInfos, &genesis.PillarGenesisInfo{
			Name:                         name,
			BlockProducingAddress:        kp.Address,
			RewardWithdrawAddress:        kp.Address,
			StakeAddress:                 kp.Address,
			Amount:                       pillarStake,
			RegistrationTime:             genesisTs,
			RevokeTime:                   0,
			GiveBlockRewardPercentage:    0,
			GiveDelegateRewardPercentage: 100,
			PillarType:                   1,
		})
		pillarZnnPool, _ = pillarZnnPool.Add(pillarStake)
		delegations = append(delegations, &genesis.DelegationGenesisInfo{
			Name:   name,
			Backer: kp.Address,
		})

		fusionID := types.Hash(crypto.SHA3256([]byte(fmt.Sprintf("fusion-pillar-%d", i))))
		fusions = append(fusions, &genesis.FusionGenesisInfo{
			Owner:            kp.Address,
			Id:               fusionID,
			Amount:           fusionAmt,
			ExpirationHeight: 1,
			Beneficiary:      kp.Address,
		})
		plasmaQsrPool, _ = plasmaQsrPool.Add(fusionAmt)

		blocks = append(blocks, &genesis.GenesisBlockConfig{
			Address: kp.Address,
			BalanceList: map[types.ZenonTokenStandard]common.Uint256{
				types.ZnnTokenStandard: userZnn,
				types.QsrTokenStandard: userQsr,
			},
		})
		addZnn(userZnn)
		addQsr(userQsr)
	}

	// Fund spork authority + fuse QSR so it can send ActivateSpork transactions with 0 PoW.
	sporkFusionID := types.Hash(crypto.SHA3256([]byte("fusion-spork")))
	fusions = append(fusions, &genesis.FusionGenesisInfo{
		Owner:            sporkKey.Address,
		Id:               sporkFusionID,
		Amount:           fusionAmt,
		ExpirationHeight: 1,
		Beneficiary:      sporkKey.Address,
	})
	plasmaQsrPool, _ = plasmaQsrPool.Add(fusionAmt)
	blocks = append(blocks, &genesis.GenesisBlockConfig{
		Address: sporkKey.Address,
		BalanceList: map[types.ZenonTokenStandard]common.Uint256{
			types.ZnnTokenStandard: userZnn,
			types.QsrTokenStandard: userQsr,
		},
	})
	addZnn(userZnn)
	addQsr(userQsr)

	// Fund extra user accounts + fuse QSR for each.
	for i, kp := range users {
		fid := types.Hash(crypto.SHA3256([]byte(fmt.Sprintf("fusion-user-%d", i))))
		fusions = append(fusions, &genesis.FusionGenesisInfo{
			Owner:            kp.Address,
			Id:               fid,
			Amount:           fusionAmt,
			ExpirationHeight: 1,
			Beneficiary:      kp.Address,
		})
		plasmaQsrPool, _ = plasmaQsrPool.Add(fusionAmt)
		blocks = append(blocks, &genesis.GenesisBlockConfig{
			Address: kp.Address,
			BalanceList: map[types.ZenonTokenStandard]common.Uint256{
				types.ZnnTokenStandard: userZnn,
				types.QsrTokenStandard: userQsr,
			},
		})
		addZnn(userZnn)
		addQsr(userQsr)
	}

	// Embedded PillarContract & PlasmaContract genesis balance blocks (conservation!).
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
	addZnn(pillarZnnPool)
	addQsr(plasmaQsrPool)

	// Seed all 8 implemented Zenon sporks (inactive at genesis) so ActivateSpork works directly.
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

	sporkAddr := sporkKey.Address
	maxSupply, _ := common.FromUint64(1_000_000_000).Mul(oneCoin)

	genCfg := &genesis.GenesisConfig{
		ChainIdentifier:     chainID,
		ExtraData:           "zenon-mock-devnet",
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
			Fusions: fusions,
		},
		SwapConfig: &genesis.SwapGenesisConfig{},
		SporkConfig: &genesis.SporkGenesisConfig{
			Sporks: sporks,
		},
		GenesisBlocks: blocks,
	}

	if err := genesis.CheckGenesis(genCfg); err != nil {
		return nil, err
	}
	return genCfg, nil
}

// MarshalGenesisJSON encodes a GenesisConfig into canonical indented JSON
// formatting every Uint256 amount as a base-10 decimal string so
// genesis.ParseGenesisJSON round-trips it identically.
func MarshalGenesisJSON(cfg *genesis.GenesisConfig) ([]byte, error) {
	if cfg == nil {
		return nil, fmt.Errorf("%w: nil genesis config", ErrInvalidConfig)
	}
	return genesis.MarshalGenesisJSON(cfg)
}

// ResolveSlotProducer returns the exact elected Pillar address for the 10-second
// slot starting at slotStartUnix according to this node's frontier state.
func (m *MockNode) ResolveSlotProducer(slotStartUnix uint64) (types.Address, error) {
	ticker := m.Consensus().EpochTicker()
	tick, err := ticker.ToTick(slotStartUnix)
	if err != nil {
		return types.ZeroAddress, err
	}
	tickStart := ticker.TickStart(tick)
	if slotStartUnix < tickStart || (slotStartUnix-tickStart)%ticker.BlockTime != 0 {
		return types.ZeroAddress, fmt.Errorf("node: timestamp %d is not on-grid", slotStartUnix)
	}
	slotIdx := int((slotStartUnix - tickStart) / ticker.BlockTime)

	ms, rel := m.MomentumPool().GetFrontierMomentumStore()
	if ms == nil {
		return types.ZeroAddress, ErrNodeStopped
	}
	defer rel()

	ed, proofBlk, err := m.PointStore().ResolveElection(ms, tick)
	if err != nil {
		return types.ZeroAddress, err
	}
	if ed == nil || proofBlk == nil || slotIdx >= len(ed.Producers) {
		return types.ZeroAddress, errors.New("node: unable to resolve slot producer")
	}
	return ed.Producers[slotIdx], nil
}

// ProduceSlotAt executes PillarWorker.ProduceSlot for the 10-second slot
// starting at slotStartUnix.
func (m *MockNode) ProduceSlotAt(ctx context.Context, slotStartUnix uint64) (*pillar.ProduceResult, error) {
	pw := m.PillarWorker()
	if pw == nil {
		return nil, errors.New("node: observer node has no PillarWorker")
	}
	blockTime := time.Duration(m.Consensus().EpochTicker().BlockTime) * time.Second
	start := time.Unix(int64(slotStartUnix), 0).UTC()
	return pw.ProduceSlot(ctx, pillar.SlotEvent{
		Producer:  pw.ProducerAddress(),
		StartTime: start,
		EndTime:   start.Add(blockTime),
	})
}

// BuildSignedUserSend constructs and signs a canonical UserSend AccountBlock
// extending kp's current AccountPool frontier on m.
func (m *MockNode) BuildSignedUserSend(
	kp *wallet.KeyPair,
	to types.Address,
	zts types.ZenonTokenStandard,
	amount common.Uint256,
	data []byte,
	fusedPlasma uint64,
) (*nom.AccountBlock, error) {
	as, relAS := m.AccountPool().GetFrontierAccountStore(kp.Address)
	prevHH, err := as.Identifier()
	relAS()
	if err != nil {
		return nil, err
	}
	frontier, err := m.MomentumPool().Frontier()
	if err != nil || frontier == nil {
		return nil, fmt.Errorf("node: frontier unavailable: %w", err)
	}

	blk := &nom.AccountBlock{
		Version:              m.Params().Config().AccountBlockVersion,
		ChainIdentifier:      frontier.ChainIdentifier,
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         prevHH.Hash,
		Height:               prevHH.Height + 1,
		MomentumAcknowledged: frontier.Identifier(),
		Address:              kp.Address,
		ToAddress:            to,
		TokenStandard:        zts,
		Amount:               amount,
		Data:                 data,
		FusedPlasma:          fusedPlasma,
		PublicKey:            append([]byte(nil), kp.Public...),
	}
	blk.Hash = blk.ComputeHash()
	sig, err := kp.Sign(blk.Hash[:])
	if err != nil {
		return nil, err
	}
	blk.Signature = sig[:]
	return blk, nil
}

// BuildActivateSporkSend builds a signed SporkContract.ActivateSpork(sporkID)
// UserSend block signed by sporkKey.
func (m *MockNode) BuildActivateSporkSend(sporkKey *wallet.KeyPair, sporkID types.SporkId, fusedPlasma uint64) (*nom.AccountBlock, error) {
	data, err := spork.ABI().PackMethod("ActivateSpork", sporkID)
	if err != nil {
		return nil, err
	}
	return m.BuildSignedUserSend(sporkKey, types.SporkContract, types.ZnnTokenStandard, common.ZeroUint256(), data, fusedPlasma)
}

// HTTPCall performs a live JSON-RPC 2.0 HTTP POST request against m.HTTPAddr().
func (m *MockNode) HTTPCall(method string, params any) (json.RawMessage, error) {
	addr := m.HTTPAddr()
	if addr == "" {
		return nil, errors.New("node: HTTP RPC not enabled")
	}
	reqBody, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, err
	}
	resp, err := m.client.Post("http://"+addr, "application/json", bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http status %d: %s", resp.StatusCode, string(raw))
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode rpc response %q: %w", string(raw), err)
	}
	if env.Error != nil {
		return nil, fmt.Errorf("rpc error (%d): %s", env.Error.Code, env.Error.Message)
	}
	return env.Result, nil
}
