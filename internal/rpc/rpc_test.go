package rpc_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/accelerator"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/htlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/liquidity"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/ptlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/sentinel"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/swap"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
)

// -----------------------------------------------------------------------------
// Shared Test Environment
// -----------------------------------------------------------------------------

type testKey struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
	addr types.Address
}

func makeKey(b byte) testKey {
	var seed [ed25519.SeedSize]byte
	seed[0] = 0x52
	seed[31] = b
	priv := ed25519.NewKeyFromSeed(seed[:])
	pub := priv.Public().(ed25519.PublicKey)
	return testKey{pub: pub, priv: priv, addr: types.PubKeyToAddress(pub)}
}

func makeHash(n uint64) types.Hash {
	var h types.Hash
	h[0] = 0x77
	binary.BigEndian.PutUint64(h[24:32], n)
	return h
}

func contractStorageKey(contract types.Address, subkey []byte) []byte {
	k := make([]byte, 1+types.AddressSize+1+len(subkey))
	k[0] = chain.PrefixMomentumAccountStore
	copy(k[1:], contract[:])
	k[1+types.AddressSize] = chain.PrefixAccountContractStorage
	copy(k[1+types.AddressSize+1:], subkey)
	return k
}

type staticNetworkProvider struct {
	info rpc.NetworkInfoResponse
}

func (p staticNetworkProvider) NetworkInfo() rpc.NetworkInfoResponse { return p.info }

type staticSyncProvider struct {
	info protocol.SyncInfo
}

func (p staticSyncProvider) SyncInfo() protocol.SyncInfo { return p.info }

type rpcTestEnv struct {
	nomEng   storage.KVEngine
	nomStore *storage.VersionedStore
	cacheEng storage.KVEngine
	cc       *cache.ChainCache
	ap       *chain.AccountPool
	mp       *chain.MomentumPool
	sup      *supervisor.Supervisor
	mvm      *supervisor.MomentumVM
	params   *common.ProtocolParams
	clock    *common.MockClock
	producer testKey
	genesis  *nom.Momentum
	backend  rpc.Backend
}

func newRPCTestEnv(t *testing.T, funded []testKey, extraGenesisPatch *storage.Patch) *rpcTestEnv {
	t.Helper()
	params := common.AlphanetParams()
	genTs := uint64(params.Config().GenesisTimestampSec)
	clk := common.NewMockClock(time.Unix(int64(genTs)+120, 0))
	producer := makeKey(1)

	nomEng := storage.NewMemEngine()
	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	cacheEng := storage.NewMemEngine()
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

	// Seed ZNN & QSR token definitions + funded balances + fused plasma in genesis!
	p := storage.NewPatch()
	if extraGenesisPatch != nil {
		for _, e := range extraGenesisPatch.Entries() {
			if e.Deleted {
				p.Delete(e.Key)
			} else {
				p.Put(e.Key, e.Value)
			}
		}
	}

	znnRaw, err := token.ABI().PackVariable("tokenInfo",
		types.TokenContract, "Zenon", "ZNN", "zenon.network",
		common.FromUint64(10_000_000_000), common.FromUint64(100_000_000_000),
		uint8(8), true, true, true,
	)
	if err != nil {
		t.Fatalf("pack ZNN tokenInfo: %v", err)
	}
	qsrRaw, err := token.ABI().PackVariable("tokenInfo",
		types.TokenContract, "Quasar", "QSR", "zenon.network",
		common.FromUint64(50_000_000_000), common.FromUint64(500_000_000_000),
		uint8(8), true, true, true,
	)
	if err != nil {
		t.Fatalf("pack QSR tokenInfo: %v", err)
	}
	zk := token.TokenInfoKey(types.ZnnTokenStandard)
	qk := token.TokenInfoKey(types.QsrTokenStandard)
	p.Put(contractStorageKey(types.TokenContract, zk[:]), znnRaw)
	p.Put(contractStorageKey(types.TokenContract, qk[:]), qsrRaw)

	for _, fk := range funded {
		balKey := make([]byte, 1+types.AddressSize+1+types.ZTSSize)
		balKey[0] = chain.PrefixMomentumAccountStore
		copy(balKey[1:], fk.addr[:])
		balKey[1+types.AddressSize] = chain.PrefixAccountBalance
		copy(balKey[1+types.AddressSize+1:], types.ZnnTokenStandard[:])
		balBytes := common.FromUint64(1_000_000).ToBytes32()
		p.Put(balKey, balBytes[:])

		znnMirror := make([]byte, 1+types.AddressSize)
		znnMirror[0] = chain.PrefixMomentumZnnBalance
		copy(znnMirror[1:], fk.addr[:])
		p.Put(znnMirror, balBytes[:])

		fusedRaw, fErr := plasma.ABI().PackVariable("fusedAmount", common.FromUint64(500_000_000_000))
		if fErr != nil {
			t.Fatalf("pack fusedAmount: %v", fErr)
		}
		fak := plasma.FusedAmountKey(fk.addr)
		p.Put(contractStorageKey(types.PlasmaContract, fak[:]), fusedRaw)
	}

	genMom := &nom.Momentum{
		Version:         1,
		ChainIdentifier: params.ChainIdentifier(),
		Height:          1,
		TimestampUnix:   genTs,
		ChangesHash:     p.PatchHash(),
		PublicKey:       append([]byte(nil), producer.pub...),
	}
	genMom.Hash = genMom.ComputeHash()
	genMom.Signature = ed25519.Sign(producer.priv, genMom.Hash[:])
	if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: genMom},
		Changes:  p,
	}); err != nil {
		t.Fatalf("commit genesis: %v", err)
	}

	sup := supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Params:   params,
		Registry: supervisor.NewFullRegistry(params),
	})
	mvm := supervisor.NewMomentumVM(sup)

	backend := rpc.Backend{
		MomentumPool: mp,
		AccountPool:  ap,
		ChainCache:   cc,
		Supervisor:   sup,
		Params:       params,
		Network: staticNetworkProvider{
			info: rpc.NetworkInfoResponse{
				NumPeers: 1,
				Peers: []rpc.PeerNetworkInfo{
					{PublicKey: strings.Repeat("ab", 64), IP: "10.0.0.2", Name: "peer-1"},
				},
				Self: rpc.PeerNetworkInfo{PublicKey: strings.Repeat("cd", 64), IP: "127.0.0.1", Name: "*self*"},
			},
		},
		Sync: staticSyncProvider{
			info: protocol.SyncInfo{
				State:         protocol.SyncStateSyncDone,
				CurrentHeight: 1,
				TargetHeight:  1,
			},
		},
		Process: rpc.ProcessInfo{Version: "v1.0.0-test", Commit: "deadbeef"},
		Clock:   clk,
	}

	return &rpcTestEnv{
		nomEng:   nomEng,
		nomStore: nomStore,
		cacheEng: cacheEng,
		cc:       cc,
		ap:       ap,
		mp:       mp,
		sup:      sup,
		mvm:      mvm,
		params:   params,
		clock:    clk,
		producer: producer,
		genesis:  genMom,
		backend:  backend,
	}
}

func (e *rpcTestEnv) close() {
	_ = e.mp.Close()
	_ = e.nomEng.Close()
	_ = e.cacheEng.Close()
}

func signUserBlock(t *testing.T, k testKey, blk *nom.AccountBlock) *nom.AccountBlock {
	t.Helper()
	blk.PublicKey = append([]byte(nil), k.pub...)
	blk.Hash = blk.ComputeHash()
	blk.Signature = ed25519.Sign(k.priv, blk.Hash[:])
	return blk
}

func (e *rpcTestEnv) commitMomentumWithBlocks(t *testing.T, blocks []*nom.AccountBlock, dtSec uint64) *nom.DetailedMomentum {
	t.Helper()
	ms, rel := e.mp.GetFrontierMomentumStore()
	parent, _ := ms.Frontier()

	content := make([]types.AccountHeader, len(blocks))
	for i, blk := range blocks {
		content[i] = blk.Header()
	}
	dm := &nom.DetailedMomentum{
		Momentum: &nom.Momentum{
			Version:         1,
			ChainIdentifier: e.params.ChainIdentifier(),
			PreviousHash:    parent.Hash,
			Height:          parent.Height + 1,
			TimestampUnix:   parent.TimestampUnix + dtSec,
			Content:         content,
			PublicKey:       append([]byte(nil), e.producer.pub...),
		},
		AccountBlocks: blocks,
	}
	tx, err := e.mvm.ApplyMomentum(ms, dm, supervisor.ApplyMomentumOptions{
		BuildChangesHash: true,
		SkipHeaderVerify: true,
		NowUnix:          uint64(e.clock.Now().Unix()),
		StoreLoader:      e.mp.GetMomentumStoreAt,
	})
	rel()
	if err != nil {
		t.Fatalf("ApplyMomentum h=%d: %v", dm.Momentum.Height, err)
	}
	tx.Detailed.Momentum.Hash = tx.Detailed.Momentum.ComputeHash()
	tx.Detailed.Momentum.Signature = ed25519.Sign(e.producer.priv, tx.Detailed.Momentum.Hash[:])
	if err := e.mp.AddMomentumTransaction(tx); err != nil {
		t.Fatalf("AddMomentumTransaction h=%d: %v", tx.Detailed.Momentum.Height, err)
	}
	return tx.Detailed
}

func callRPC(t *testing.T, d *rpc.Dispatcher, method string, params any) (json.RawMessage, *rpc.RPCError) {
	t.Helper()
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	rawReq, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request %s: %v", method, err)
	}
	rawResp, hasResp := d.HandlePayload(context.Background(), rawReq)
	if !hasResp {
		t.Fatalf("method %s produced no response", method)
	}
	var env struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   *rpc.RPCError   `json:"error"`
	}
	if err := json.Unmarshal(rawResp, &env); err != nil {
		t.Fatalf("unmarshal response %s (%s): %v", method, rawResp, err)
	}
	if env.JSONRPC != "2.0" {
		t.Fatalf("method %s jsonrpc=%q, want 2.0", method, env.JSONRPC)
	}
	return env.Result, env.Error
}

// -----------------------------------------------------------------------------
// 1. Complete 15-Namespace & 82-Method Registry Verification
// -----------------------------------------------------------------------------

func TestRegistryCompletenessAll15NamespacesAnd82Methods(t *testing.T) {
	env := newRPCTestEnv(t, nil, nil)
	defer env.close()

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)

	// Verify rpc.modules returns the exact 15 namespaces all version "1.0".
	rawMods, rpcErr := callRPC(t, srv.Dispatcher(), "rpc.modules", []any{})
	if rpcErr != nil {
		t.Fatalf("rpc.modules failed: %v", rpcErr)
	}
	var mods map[string]string
	if err := json.Unmarshal(rawMods, &mods); err != nil {
		t.Fatalf("unmarshal rpc.modules: %v", err)
	}
	wantNamespaces := []string{
		"rpc", "ledger", "stats",
		"embedded.token", "embedded.sentinel", "embedded.pillar", "embedded.plasma",
		"embedded.stake", "embedded.swap", "embedded.spork", "embedded.accelerator",
		"embedded.htlc", "embedded.ptlc", "embedded.bridge", "embedded.liquidity",
	}
	if len(mods) != len(wantNamespaces) {
		t.Fatalf("rpc.modules count = %d, want %d (%v)", len(mods), len(wantNamespaces), mods)
	}
	for _, ns := range wantNamespaces {
		if mods[ns] != "1.0" {
			t.Fatalf("rpc.modules[%q] = %q, want \"1.0\"", ns, mods[ns])
		}
	}

	// Verify EVERY SINGLE ONE of the 82 spec/08 §3.2 methods is registered!
	wantMethods := []string{
		// rpc (1)
		"rpc.modules",
		// ledger (17 incl. subscribe & unsubscribe)
		"ledger.string",
		"ledger.publishRawTransaction",
		"ledger.getUnconfirmedBlocksByAddress",
		"ledger.getFrontierAccountBlock",
		"ledger.getAccountBlockByHash",
		"ledger.getAccountBlocksByHeight",
		"ledger.getAccountBlocksByPage",
		"ledger.getAccountInfoByAddress",
		"ledger.getUnreceivedBlocksByAddress",
		"ledger.getFrontierMomentum",
		"ledger.getMomentumBeforeTime",
		"ledger.getMomentumByHash",
		"ledger.getMomentumsByHeight",
		"ledger.getMomentumsByPage",
		"ledger.getDetailedMomentumsByHeight",
		"ledger.subscribe",
		"ledger.unsubscribe",
		// stats (4)
		"stats.osInfo",
		"stats.processInfo",
		"stats.networkInfo",
		"stats.syncInfo",
		// embedded.pillar (11)
		"embedded.pillar.getDepositedQsr",
		"embedded.pillar.getUncollectedReward",
		"embedded.pillar.getFrontierRewardByPage",
		"embedded.pillar.getQsrRegistrationCost",
		"embedded.pillar.getAll",
		"embedded.pillar.getByOwner",
		"embedded.pillar.getByName",
		"embedded.pillar.checkNameAvailability",
		"embedded.pillar.getDelegatedPillar",
		"embedded.pillar.getPillarEpochHistory",
		"embedded.pillar.getPillarsHistoryByEpoch",
		// embedded.plasma (4)
		"embedded.plasma.get",
		"embedded.plasma.getEntriesByAddress",
		"embedded.plasma.getRequiredPoWForAccountBlock",
		"embedded.plasma.getVariables",
		// embedded.sentinel (5)
		"embedded.sentinel.getByOwner",
		"embedded.sentinel.getAllActive",
		"embedded.sentinel.getDepositedQsr",
		"embedded.sentinel.getUncollectedReward",
		"embedded.sentinel.getFrontierRewardByPage",
		// embedded.stake (3)
		"embedded.stake.getUncollectedReward",
		"embedded.stake.getFrontierRewardByPage",
		"embedded.stake.getEntriesByAddress",
		// embedded.token (3)
		"embedded.token.getAll",
		"embedded.token.getByOwner",
		"embedded.token.getByZts",
		// embedded.spork (1)
		"embedded.spork.getAll",
		// embedded.swap (3)
		"embedded.swap.getAssetsByKeyIdHash",
		"embedded.swap.getAssets",
		"embedded.swap.getLegacyPillars",
		// embedded.accelerator (5)
		"embedded.accelerator.getAll",
		"embedded.accelerator.getProjectById",
		"embedded.accelerator.getPhaseById",
		"embedded.accelerator.getVoteBreakdown",
		"embedded.accelerator.getPillarVotes",
		// embedded.htlc (2)
		"embedded.htlc.getById",
		"embedded.htlc.getProxyUnlockStatus",
		// embedded.ptlc (2)
		"embedded.ptlc.getById",
		"embedded.ptlc.getReclaimLockById",
		// embedded.bridge (15)
		"embedded.bridge.getBridgeInfo",
		"embedded.bridge.getSecurityInfo",
		"embedded.bridge.getOrchestratorInfo",
		"embedded.bridge.getTimeChallengesInfo",
		"embedded.bridge.getNetworkInfo",
		"embedded.bridge.getAllNetworks",
		"embedded.bridge.getWrapTokenRequestById",
		"embedded.bridge.getAllWrapTokenRequests",
		"embedded.bridge.getAllWrapTokenRequestsByToAddress",
		"embedded.bridge.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId",
		"embedded.bridge.getAllUnsignedWrapTokenRequests",
		"embedded.bridge.getUnwrapTokenRequestByHashAndLog",
		"embedded.bridge.getAllUnwrapTokenRequests",
		"embedded.bridge.getAllUnwrapTokenRequestsByToAddress",
		"embedded.bridge.getFeeTokenPair",
		// embedded.liquidity (6)
		"embedded.liquidity.getLiquidityInfo",
		"embedded.liquidity.getSecurityInfo",
		"embedded.liquidity.getLiquidityStakeEntriesByAddress",
		"embedded.liquidity.getUncollectedReward",
		"embedded.liquidity.getFrontierRewardByPage",
		"embedded.liquidity.getTimeChallengesInfo",
	}

	registered := make(map[string]bool)
	for _, m := range srv.Dispatcher().MethodNames() {
		registered[m] = true
	}
	if len(registered) != len(wantMethods) {
		t.Fatalf("registered method count = %d, want %d", len(registered), len(wantMethods))
	}
	for _, m := range wantMethods {
		if !registered[m] {
			t.Fatalf("missing required RPC method %q", m)
		}
	}
}

// -----------------------------------------------------------------------------
// 2. All Ledger (17) & Stats (4) Methods + Mandatory JSON Casing/Nullability
// -----------------------------------------------------------------------------

func TestAllLedgerAndStatsMethodsAndJSONQuirks(t *testing.T) {
	alice := makeKey(10)
	bob := makeKey(11)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	// Momentum 2: Alice sends 1000 ZNN to Bob (creates unreceived block for Bob!).
	send1 := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(1000),
		TokenStandard:        types.ZnnTokenStandard,
		Data:                 []byte("hello-znn"),
		FusedPlasma:          22_000,
	})
	m2 := env.commitMomentumWithBlocks(t, []*nom.AccountBlock{send1}, 10)

	// Momentum 3: Bob receives send1, AND Alice sends a 2nd unreceived tx send2.
	recv1 := signUserBlock(t, bob, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserReceive,
		Height:               1,
		MomentumAcknowledged: m2.Momentum.Identifier(),
		Address:              bob.addr,
		FromBlockHash:        send1.Hash,
		FusedPlasma:          21_000,
	})
	send2 := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         send1.Hash,
		Height:               2,
		MomentumAcknowledged: m2.Momentum.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(250),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	m3 := env.commitMomentumWithBlocks(t, []*nom.AccountBlock{recv1, send2}, 10)

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	d := srv.Dispatcher()

	// ledger.string
	res, err := callRPC(t, d, "ledger.string", []any{})
	if err != nil || string(res) != `"LedgerApi"` {
		t.Fatalf("ledger.string = (%s, %v), want \"LedgerApi\"", res, err)
	}

	// ledger.publishRawTransaction:
	//   (a) rejects embedded address
	_, err = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"address": types.PlasmaContract.String(),
	}})
	if err == nil || err.Code != rpc.ErrCodeDefault {
		t.Fatalf("publishRawTransaction(embedded) = %v, want -32000", err)
	}
	//   (b) rejects unknown ZTS
	unknownZTS := types.ZenonTokenStandard{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	_, err = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"address":       alice.addr.String(),
		"tokenStandard": unknownZTS.String(),
		"amount":        "10",
	}})
	if err == nil || err.Code != rpc.ErrCodeDefault {
		t.Fatalf("publishRawTransaction(unknown ZTS) = %v, want -32000", err)
	}
	//   (c) rejects > 77 digits amount
	_, err = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"address": alice.addr.String(),
		"amount":  strings.Repeat("9", 78),
	}})
	if err == nil || err.Code != rpc.ErrCodeInvalidParams {
		t.Fatalf("publishRawTransaction(>77 digits) = %v, want -32602", err)
	}
	//   (d) succeeds on a valid signed uncommitted send block -> JSON null!
	send3 := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         send2.Hash,
		Height:               3,
		MomentumAcknowledged: m3.Momentum.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(50),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	pubPayload := rpc.ToRPCAccountBlock(send3, nil, env.params, false)
	res, err = callRPC(t, d, "ledger.publishRawTransaction", []any{pubPayload})
	if err != nil || string(res) != "null" {
		t.Fatalf("publishRawTransaction(valid) = (%s, %v), want null", res, err)
	}

	// ledger.getUnconfirmedBlocksByAddress -> more ALWAYS present (false)!
	res, err = callRPC(t, d, "ledger.getUnconfirmedBlocksByAddress", []any{alice.addr.String(), 0, 10})
	if err != nil {
		t.Fatalf("getUnconfirmedBlocksByAddress: %v", err)
	}
	var abListRaw map[string]json.RawMessage
	_ = json.Unmarshal(res, &abListRaw)
	if _, hasMore := abListRaw["more"]; !hasMore || string(abListRaw["more"]) != "false" {
		t.Fatalf("AccountBlockList.more MUST always be present (false), got %s", res)
	}

	// ledger.getFrontierAccountBlock (includes uncommitted send3 at height 3!)
	res, err = callRPC(t, d, "ledger.getFrontierAccountBlock", []any{alice.addr.String()})
	if err != nil {
		t.Fatalf("getFrontierAccountBlock: %v", err)
	}
	var blkObj map[string]any
	_ = json.Unmarshal(res, &blkObj)
	if uint64(blkObj["height"].(float64)) != 3 {
		t.Fatalf("frontier block height = %v, want 3 (uncommitted)", blkObj["height"])
	}
	// Verify mandatory JSON overrides: "usedPlasma" (not "totalPlasma"), 16-hex "nonce", decimal string "amount".
	if _, ok := blkObj["usedPlasma"]; !ok {
		t.Fatalf("AccountBlock missing mandatory \"usedPlasma\" key: %s", res)
	}
	if _, ok := blkObj["totalPlasma"]; ok {
		t.Fatalf("AccountBlock MUST NOT emit \"totalPlasma\": %s", res)
	}
	if nonceStr, ok := blkObj["nonce"].(string); !ok || len(nonceStr) != 16 {
		t.Fatalf("AccountBlock.nonce = %v, want 16-hex string", blkObj["nonce"])
	}
	if amtStr, ok := blkObj["amount"].(string); !ok || amtStr != "50" {
		t.Fatalf("AccountBlock.amount = %v, want decimal string \"50\"", blkObj["amount"])
	}

	// Verify empty publicKey/signature serialize as JSON null!
	emptyBlkJSON, _ := json.Marshal(rpc.ToRPCAccountBlock(&nom.AccountBlock{}, nil, env.params, false))
	var emptyBlkMap map[string]json.RawMessage
	_ = json.Unmarshal(emptyBlkJSON, &emptyBlkMap)
	if string(emptyBlkMap["publicKey"]) != "null" || string(emptyBlkMap["signature"]) != "null" {
		t.Fatalf("empty publicKey/signature MUST be JSON null, got pk=%s sig=%s",
			emptyBlkMap["publicKey"], emptyBlkMap["signature"])
	}

	// ledger.getAccountBlockByHash (committed only: send1 found with pairedAccountBlock + confirmationDetail; uncommitted send3 -> null!)
	res, err = callRPC(t, d, "ledger.getAccountBlockByHash", []any{send1.Hash.String()})
	if err != nil {
		t.Fatalf("getAccountBlockByHash(send1): %v", err)
	}
	var s1Map map[string]any
	_ = json.Unmarshal(res, &s1Map)
	if s1Map["confirmationDetail"] == nil || s1Map["pairedAccountBlock"] == nil || s1Map["token"] == nil {
		t.Fatalf("committed send1 should include token, confirmationDetail, and pairedAccountBlock: %s", res)
	}
	res, err = callRPC(t, d, "ledger.getAccountBlockByHash", []any{send3.Hash.String()})
	if err != nil || string(res) != "null" {
		t.Fatalf("uncommitted send3 getAccountBlockByHash = (%s, %v), want null", res, err)
	}

	// ledger.getAccountBlocksByHeight (ascending) & ledger.getAccountBlocksByPage (newest-first)
	// P7-28: both include uncommitted send3 at height 3!
	res, err = callRPC(t, d, "ledger.getAccountBlocksByHeight", []any{alice.addr.String(), 1, 10})
	if err != nil {
		t.Fatalf("getAccountBlocksByHeight: %v", err)
	}
	var byH rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &byH)
	if len(byH.List) != 3 || byH.Count != 3 || byH.List[0].Height != 1 || byH.List[1].Height != 2 || byH.List[2].Height != 3 {
		t.Fatalf("getAccountBlocksByHeight order/count mismatch: %+v", byH)
	}

	res, err = callRPC(t, d, "ledger.getAccountBlocksByPage", []any{alice.addr.String(), 0, 1})
	if err != nil {
		t.Fatalf("getAccountBlocksByPage: %v", err)
	}
	var byP rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &byP)
	if len(byP.List) != 1 || byP.List[0].Height != 3 || !byP.More || byP.Count != 3 {
		t.Fatalf("getAccountBlocksByPage newest-first mismatch: %+v", byP)
	}

	// ledger.getAccountInfoByAddress (includes uncommitted send3: height=3, balance = 1_000_000 - 1000 - 250 - 50 = 998700!)
	res, err = callRPC(t, d, "ledger.getAccountInfoByAddress", []any{alice.addr.String()})
	if err != nil {
		t.Fatalf("getAccountInfoByAddress: %v", err)
	}
	var info rpc.RPCAccountInfo
	_ = json.Unmarshal(res, &info)
	if info.AccountHeight != 3 {
		t.Fatalf("accountHeight = %d, want 3", info.AccountHeight)
	}
	znnEnt := info.BalanceInfo[types.ZnnTokenStandard.String()]
	if znnEnt == nil || common.Uint256(znnEnt.Balance).String() != "998700" || znnEnt.Token == nil {
		t.Fatalf("unexpected alice ZNN balance info: %+v", znnEnt)
	}

	// ledger.getUnreceivedBlocksByAddress (send2 is unreceived for Bob; also check <=50 and <10000 caps!)
	res, err = callRPC(t, d, "ledger.getUnreceivedBlocksByAddress", []any{bob.addr.String(), 0, 10})
	if err != nil {
		t.Fatalf("getUnreceivedBlocksByAddress: %v", err)
	}
	var unrecv rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &unrecv)
	if unrecv.Count != 1 || len(unrecv.List) != 1 || unrecv.List[0].Hash != send2.Hash.String() {
		t.Fatalf("unreceived blocks mismatch: %+v", unrecv)
	}
	if _, err = callRPC(t, d, "ledger.getUnreceivedBlocksByAddress", []any{bob.addr.String(), 0, 51}); err == nil || err.Code != rpc.ErrCodeDefault {
		t.Fatalf("pageSize 51 must fail with -32000, got %v", err)
	}
	if _, err = callRPC(t, d, "ledger.getUnreceivedBlocksByAddress", []any{bob.addr.String(), 200, 50}); err == nil || err.Code != rpc.ErrCodeDefault {
		t.Fatalf("pageIndex*pageSize == 10000 must fail with -32000, got %v", err)
	}

	// ledger.getFrontierMomentum ("timestamp" override!)
	res, err = callRPC(t, d, "ledger.getFrontierMomentum", []any{})
	if err != nil {
		t.Fatalf("getFrontierMomentum: %v", err)
	}
	var momObj map[string]any
	_ = json.Unmarshal(res, &momObj)
	if _, hasTs := momObj["timestamp"]; !hasTs {
		t.Fatalf("Momentum missing mandatory \"timestamp\" key: %s", res)
	}
	if _, hasBad := momObj["timestampUnix"]; hasBad {
		t.Fatalf("Momentum MUST NOT emit \"timestampUnix\": %s", res)
	}

	// ledger.getMomentumBeforeTime (strictly < timestamp!)
	res, err = callRPC(t, d, "ledger.getMomentumBeforeTime", []any{int64(m3.Momentum.TimestampUnix)})
	if err != nil {
		t.Fatalf("getMomentumBeforeTime: %v", err)
	}
	var mBefore rpc.RPCMomentum
	_ = json.Unmarshal(res, &mBefore)
	if mBefore.Height != 2 {
		t.Fatalf("getMomentumBeforeTime(m3.ts) height = %d, want 2 (strictly <)", mBefore.Height)
	}

	// ledger.getMomentumByHash, getMomentumsByHeight, getMomentumsByPage
	res, err = callRPC(t, d, "ledger.getMomentumByHash", []any{m2.Momentum.Hash.String()})
	if err != nil || !strings.Contains(string(res), m2.Momentum.Hash.String()) {
		t.Fatalf("getMomentumByHash: (%s, %v)", res, err)
	}
	res, err = callRPC(t, d, "ledger.getMomentumsByHeight", []any{1, 3})
	if err != nil {
		t.Fatalf("getMomentumsByHeight: %v", err)
	}
	var mList rpc.RPCMomentumList
	_ = json.Unmarshal(res, &mList)
	if len(mList.List) != 3 || mList.List[0].Height != 1 || mList.List[2].Height != 3 {
		t.Fatalf("getMomentumsByHeight mismatch: %+v", mList)
	}
	res, err = callRPC(t, d, "ledger.getMomentumsByPage", []any{0, 2})
	if err != nil {
		t.Fatalf("getMomentumsByPage: %v", err)
	}
	_ = json.Unmarshal(res, &mList)
	if len(mList.List) != 2 || mList.List[0].Height != 3 || mList.List[1].Height != 2 || mList.Count != 3 {
		t.Fatalf("getMomentumsByPage newest-first mismatch: %+v", mList)
	}

	// ledger.getDetailedMomentumsByHeight: {"blocks":[...],"momentum":{...}} AND `more` OMITTED when false!
	res, err = callRPC(t, d, "ledger.getDetailedMomentumsByHeight", []any{2, 2})
	if err != nil {
		t.Fatalf("getDetailedMomentumsByHeight: %v", err)
	}
	var dmListRaw map[string]json.RawMessage
	_ = json.Unmarshal(res, &dmListRaw)
	if _, hasMore := dmListRaw["more"]; hasMore {
		t.Fatalf("DetailedMomentumList.more MUST be omitted (omitempty) when false: %s", res)
	}
	var dmList rpc.RPCDetailedMomentumList
	_ = json.Unmarshal(res, &dmList)
	if len(dmList.List) != 2 || len(dmList.List[0].Blocks) != 1 || len(dmList.List[1].Blocks) != 2 {
		t.Fatalf("getDetailedMomentumsByHeight mismatch: %+v", dmList)
	}

	// ledger.subscribe & ledger.unsubscribe on HTTP MUST return -32000!
	if _, err = callRPC(t, d, "ledger.subscribe", []any{"momentums"}); err == nil || err.Code != rpc.ErrCodeDefault {
		t.Fatalf("ledger.subscribe on HTTP = %v, want -32000", err)
	}
	if _, err = callRPC(t, d, "ledger.unsubscribe", []any{"0x01"}); err == nil || err.Code != rpc.ErrCodeDefault {
		t.Fatalf("ledger.unsubscribe on HTTP = %v, want -32000", err)
	}

	// stats.* (all 4 methods!)
	for _, m := range []string{"stats.osInfo", "stats.processInfo", "stats.networkInfo", "stats.syncInfo"} {
		res, err = callRPC(t, d, m, []any{})
		if err != nil {
			t.Fatalf("%s failed: %v", m, err)
		}
		if len(res) < 2 {
			t.Fatalf("%s empty result", m)
		}
	}
	res, _ = callRPC(t, d, "stats.syncInfo", []any{})
	var si rpc.SyncInfoResponse
	_ = json.Unmarshal(res, &si)
	if si.State != protocol.SyncStateSyncDone {
		t.Fatalf("stats.syncInfo state = %d, want SyncDone (2)", si.State)
	}
}

// -----------------------------------------------------------------------------
// 3. All 12 Embedded Contract Namespaces (60 Methods) + Mandatory JSON Quirks
// -----------------------------------------------------------------------------

func TestAll12EmbeddedNamespacesAndJSONQuirks(t *testing.T) {
	owner := makeKey(20)
	prod := makeKey(21)
	withdraw := makeKey(22)
	backer := makeKey(23)

	// Build rich genesis patch seeding real ABI storage across all 12 contracts!
	p := storage.NewPatch()
	params := common.AlphanetParams()
	genTs := params.Config().GenesisTimestampSec

	// --- Pillar ---
	piRaw, _ := pillar.ABI().PackVariable("pillarInfo",
		"Alpha", prod.addr, withdraw.addr, owner.addr, common.FromUint64(15_000_00000000),
		genTs, int64(0), uint8(10), uint8(20), pillar.PillarTypeNormal,
	)
	pk := pillar.PillarInfoKey("Alpha")
	p.Put(contractStorageKey(types.PillarContract, pk[:]), piRaw)

	delRaw, _ := pillar.ABI().PackVariable("delegationInfo", "Alpha")
	dk := pillar.DelegationInfoKey(backer.addr)
	p.Put(contractStorageKey(types.PillarContract, dk[:]), delRaw)

	pehRaw, _ := pillar.ABI().PackVariable("pillarEpochHistory", uint8(10), uint8(20), int32(55), int32(60), common.FromUint64(1_000_000))
	pehk := pillar.PillarEpochHistoryKey(7, "Alpha")
	p.Put(contractStorageKey(types.PillarContract, pehk), pehRaw)
	// getPillarEpochHistory walks epochs down from lastEpochUpdate (go-zenon
	// parity, LUP-191); without it the method returns count 0 and an empty list.
	leRaw, _ := abi_common.CommonABI().PackVariable("lastEpochUpdate", int64(8))
	lek := abi_common.LastEpochUpdateKey()
	p.Put(contractStorageKey(types.PillarContract, lek[:]), leRaw)

	lpeHash := makeHash(500)
	lpeRaw, _ := pillar.ABI().PackVariable("LegacyPillarEntry", uint8(3))
	lpek := pillar.LegacyPillarEntryKey(lpeHash)
	p.Put(contractStorageKey(types.PillarContract, lpek[:]), lpeRaw)

	// Shared QSR deposits, uncollected rewards, reward history across Pillar/Sentinel/Stake/Liquidity.
	for _, cAddr := range []types.Address{types.PillarContract, types.SentinelContract, types.StakeContract, types.LiquidityContract} {
		qsrDepRaw, _ := abi_common.CommonABI().PackVariable("qsrDeposit", common.FromUint64(999))
		qdk := abi_common.QsrDepositKey(owner.addr)
		p.Put(contractStorageKey(cAddr, qdk[:]), qsrDepRaw)

		rewRaw, _ := abi_common.CommonABI().PackVariable("rewardDeposit", common.FromUint64(111), common.FromUint64(222))
		rdk := abi_common.RewardDepositKey(owner.addr)
		p.Put(contractStorageKey(cAddr, rdk[:]), rewRaw)

		histRaw, _ := abi_common.CommonABI().PackVariable("rewardDepositHistory", common.FromUint64(333), common.FromUint64(444))
		rhk := abi_common.RewardDepositHistoryKey(owner.addr, 5)
		p.Put(contractStorageKey(cAddr, rhk[:]), histRaw)
	}

	// --- Plasma ---
	fusID := makeHash(501)
	fusRaw, _ := plasma.ABI().PackVariable("fusionInfo", common.FromUint64(10_00000000), uint64(100), backer.addr)
	fk := plasma.FusionInfoKey(owner.addr, fusID)
	p.Put(contractStorageKey(types.PlasmaContract, fk[:]), fusRaw)

	// --- Sentinel ---
	sentRaw, _ := sentinel.ABI().PackVariable("sentinelInfo", owner.addr, genTs, int64(0), common.FromUint64(5000_00000000), common.FromUint64(50000_00000000))
	sk := sentinel.SentinelInfoKey(owner.addr)
	p.Put(contractStorageKey(types.SentinelContract, sk[:]), sentRaw)

	// --- Stake ---
	stakeID := makeHash(502)
	stkRaw, _ := stake.ABI().PackVariable("stakeInfo", common.FromUint64(500), common.FromUint64(1000), genTs, int64(0), genTs+86400*30)
	stkk := stake.StakeInfoKey(owner.addr, stakeID)
	p.Put(contractStorageKey(types.StakeContract, stkk[:]), stkRaw)

	// --- Spork ---
	spkRaw, _ := spork.ABI().PackVariable("sporkInfo", types.HtlcSpork, "Htlc", "htlc-spork", true, uint64(10))
	spkk := spork.SporkInfoKey(types.HtlcSpork)
	p.Put(contractStorageKey(types.SporkContract, spkk[:]), spkRaw)

	// --- Swap ---
	swapKey := makeHash(503)
	swpRaw, _ := swap.ABI().PackVariable("swapEntry", common.FromUint64(1000), common.FromUint64(2000))
	swpk := swap.SwapEntryKey(swapKey)
	p.Put(contractStorageKey(types.SwapContract, swpk[:]), swpRaw)

	// --- Accelerator ---
	projID := makeHash(504)
	phaseID := makeHash(505)
	projRaw, _ := accelerator.ABI().PackVariable("project",
		projID, owner.addr, "ProjA", "desc", "https://zenon.network",
		common.FromUint64(100), common.FromUint64(200), genTs, genTs, uint8(0), []types.Hash{phaseID},
	)
	prjk := accelerator.ProjectKey(projID)
	p.Put(contractStorageKey(types.AcceleratorContract, prjk[:]), projRaw)

	phRaw, _ := accelerator.ABI().PackVariable("phase",
		phaseID, projID, "Phase1", "pdesc", "https://zenon.network/p1",
		common.FromUint64(50), common.FromUint64(60), genTs, int64(0), uint8(0),
	)
	phk := accelerator.PhaseKey(phaseID)
	p.Put(contractStorageKey(types.AcceleratorContract, phk[:]), phRaw)

	pvRaw, _ := abi_common.CommonABI().PackVariable("pillarVote", projID, "Alpha", accelerator.VoteYes)
	pvk := abi_common.PillarVoteKey(projID, "Alpha")
	p.Put(contractStorageKey(types.AcceleratorContract, pvk[:]), pvRaw)

	// --- HTLC ---
	htlcID := makeHash(506)
	htlcRaw, _ := htlc.ABI().PackVariable("htlcInfo",
		owner.addr, backer.addr, types.ZnnTokenStandard, common.FromUint64(777),
		genTs+3600, uint8(0), uint8(32), []byte("01234567890123456789012345678901"),
	)
	hk := htlc.HtlcInfoKey(htlcID)
	p.Put(contractStorageKey(types.HtlcContract, hk[:]), htlcRaw)

	// --- PTLC ---
	ptlcID := makeHash(507)
	ptlcRaw, _ := ptlc.ABI().PackVariable("ptlcInfo",
		owner.addr, types.ZnnTokenStandard, common.FromUint64(888),
		genTs+3600, uint8(0), make([]byte, 32), backer.addr,
	)
	ptk := ptlc.PtlcInfoKey(ptlcID)
	p.Put(contractStorageKey(types.PtlcContract, ptk[:]), ptlcRaw)

	rlRaw, _ := ptlc.ABI().PackVariable("ptlcReclaimLock", uint8(0), make([]byte, 32))
	rlk := ptlc.PtlcReclaimLockKey(ptlcID)
	p.Put(contractStorageKey(types.PtlcContract, rlk[:]), rlRaw)

	// --- Bridge ---
	tpRaw, _ := bridge.ABI().PackVariable("tokenPair",
		types.ZnnTokenStandard, "0x1111", true, true, true, common.FromUint64(10), uint32(100), uint32(20), "{}",
	)
	netRaw, _ := bridge.ABI().PackVariable("networkInfo", uint32(2), uint32(1), "Ethereum", "0xbridge", "{}", [][]byte{tpRaw})
	nk := bridge.NetworkInfoKey(2, 1)
	p.Put(contractStorageKey(types.BridgeContract, nk[:]), netRaw)

	// Two unsigned wrap requests at heights 10 and 5 to test OLDEST-FIRST ordering!
	wrapIDNew := makeHash(508)
	wrapIDOld := makeHash(509)
	wrapNewRaw, _ := bridge.ABI().PackVariable("wrapRequest", uint32(2), uint32(1), "0xrec", types.ZnnTokenStandard, "0x1111", common.FromUint64(100), common.FromUint64(1), "", uint64(10))
	wrapOldRaw, _ := bridge.ABI().PackVariable("wrapRequest", uint32(2), uint32(1), "0xrec", types.ZnnTokenStandard, "0x1111", common.FromUint64(200), common.FromUint64(2), "", uint64(5))
	p.Put(contractStorageKey(types.BridgeContract, bridge.WrapRequestKey(10, wrapIDNew)), wrapNewRaw)
	p.Put(contractStorageKey(types.BridgeContract, bridge.WrapRequestKey(5, wrapIDOld)), wrapOldRaw)
	rpNew, _ := bridge.ABI().PackVariable("requestPair", uint64(10))
	rpOld, _ := bridge.ABI().PackVariable("requestPair", uint64(5))
	rpkNew := bridge.RequestPairKey(wrapIDNew)
	rpkOld := bridge.RequestPairKey(wrapIDOld)
	p.Put(contractStorageKey(types.BridgeContract, rpkNew[:]), rpNew)
	p.Put(contractStorageKey(types.BridgeContract, rpkOld[:]), rpOld)

	unwrapTx := makeHash(510)
	unwrapRaw, _ := bridge.ABI().PackVariable("unwrapRequest", uint64(12), uint32(2), uint32(1), owner.addr, "0x1111", types.ZnnTokenStandard, common.FromUint64(300), "sig", uint8(0), uint8(0))
	urk := bridge.UnwrapRequestKey(unwrapTx, 0)
	p.Put(contractStorageKey(types.BridgeContract, urk[:]), unwrapRaw)

	ftpRaw, _ := bridge.ABI().PackVariable("feeTokenPair", common.FromUint64(42))
	ftpk := bridge.FeeTokenPairKey(types.ZnnTokenStandard)
	p.Put(contractStorageKey(types.BridgeContract, ftpk[:]), ftpRaw)

	tcRaw, _ := abi_common.CommonABI().PackVariable("timeChallengeInfo", "ChangeAdministrator", makeHash(511), uint64(100))
	tck := abi_common.TimeChallengeKey("ChangeAdministrator")
	p.Put(contractStorageKey(types.BridgeContract, tck[:]), tcRaw)
	p.Put(contractStorageKey(types.LiquidityContract, tck[:]), tcRaw)

	// --- Liquidity --- (intentionally do NOT set TokenTuples so getLiquidityInfo returns tokenTuples: null!)
	liqStkID := makeHash(512)
	liqStkRaw, _ := liquidity.ABI().PackVariable("liquidityStakeEntry", common.FromUint64(600), types.ZnnTokenStandard, common.FromUint64(1200), genTs, int64(0), genTs+86400*30)
	lsk := liquidity.LiquidityStakeEntryKey(owner.addr, liqStkID)
	p.Put(contractStorageKey(types.LiquidityContract, lsk[:]), liqStkRaw)

	env := newRPCTestEnv(t, []testKey{owner, backer}, p)
	defer env.close()

	// Advance clock to epoch 149 (149 days past genesis) to verify swap decay (90%)!
	env.commitMomentumWithBlocks(t, nil, 149*86_400)

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	d := srv.Dispatcher()

	// --- Verify embedded.pillar (11) ---
	if res, err := callRPC(t, d, "embedded.pillar.getDepositedQsr", []any{owner.addr.String()}); err != nil || string(res) != `"999"` {
		t.Fatalf("pillar.getDepositedQsr = (%s, %v)", res, err)
	}
	if _, err := callRPC(t, d, "embedded.pillar.getUncollectedReward", []any{owner.addr.String()}); err != nil {
		t.Fatalf("pillar.getUncollectedReward: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.pillar.getFrontierRewardByPage", []any{owner.addr.String(), 0, 10}); err != nil {
		t.Fatalf("pillar.getFrontierRewardByPage: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.pillar.getQsrRegistrationCost", []any{}); err != nil {
		t.Fatalf("pillar.getQsrRegistrationCost: %v", err)
	}
	if res, err := callRPC(t, d, "embedded.pillar.getAll", []any{0, 10}); err != nil || !strings.Contains(string(res), `"Alpha"`) {
		t.Fatalf("pillar.getAll = (%s, %v)", res, err)
	}
	if res, err := callRPC(t, d, "embedded.pillar.getByOwner", []any{owner.addr.String()}); err != nil || !strings.Contains(string(res), `"Alpha"`) {
		t.Fatalf("pillar.getByOwner = (%s, %v)", res, err)
	}
	if res, err := callRPC(t, d, "embedded.pillar.getByName", []any{"Alpha"}); err != nil || !strings.Contains(string(res), `"giveMomentumRewardPercentage":10`) {
		t.Fatalf("pillar.getByName = (%s, %v)", res, err)
	}
	if res, err := callRPC(t, d, "embedded.pillar.checkNameAvailability", []any{"Alpha"}); err != nil || string(res) != "false" {
		t.Fatalf("pillar.checkNameAvailability(Alpha) = (%s, %v), want false", res, err)
	}
	if res, err := callRPC(t, d, "embedded.pillar.checkNameAvailability", []any{"Beta"}); err != nil || string(res) != "true" {
		t.Fatalf("pillar.checkNameAvailability(Beta) = (%s, %v), want true", res, err)
	}
	if res, err := callRPC(t, d, "embedded.pillar.getDelegatedPillar", []any{backer.addr.String()}); err != nil || !strings.Contains(string(res), `"Alpha"`) {
		t.Fatalf("pillar.getDelegatedPillar = (%s, %v)", res, err)
	}
	// count = lastEpochUpdate+1 = 9; one entry per epoch 8..0, newest first;
	// epochs without a record for Alpha are zero-filled (go-zenon parity).
	if res, err := callRPC(t, d, "embedded.pillar.getPillarEpochHistory", []any{"Alpha", 0, 10}); err != nil ||
		!strings.HasPrefix(string(res), `{"count":9,"list":[`+
			`{"name":"Alpha","epoch":8,"giveBlockRewardPercentage":0,"giveDelegateRewardPercentage":0,"producedBlockNum":0,"expectedBlockNum":0,"weight":"0"},`+
			`{"name":"Alpha","epoch":7,"giveBlockRewardPercentage":10,"giveDelegateRewardPercentage":20,"producedBlockNum":55,"expectedBlockNum":60,"weight":"1000000"},`+
			`{"name":"Alpha","epoch":6,`) ||
		strings.Count(string(res), `"name":"Alpha"`) != 9 ||
		!strings.HasSuffix(string(res), `{"name":"Alpha","epoch":0,"giveBlockRewardPercentage":0,"giveDelegateRewardPercentage":0,"producedBlockNum":0,"expectedBlockNum":0,"weight":"0"}]}`) {
		t.Fatalf("pillar.getPillarEpochHistory = (%s, %v)", res, err)
	}
	if res, err := callRPC(t, d, "embedded.pillar.getPillarsHistoryByEpoch", []any{7, 0, 10}); err != nil || !strings.Contains(string(res), `"Alpha"`) {
		t.Fatalf("pillar.getPillarsHistoryByEpoch = (%s, %v)", res, err)
	}

	// --- Verify embedded.plasma (4 — PascalCase getVariables!) ---
	if _, err := callRPC(t, d, "embedded.plasma.get", []any{owner.addr.String()}); err != nil {
		t.Fatalf("plasma.get: %v", err)
	}
	if res, err := callRPC(t, d, "embedded.plasma.getEntriesByAddress", []any{owner.addr.String(), 0, 10}); err != nil || !strings.Contains(string(res), fusID.String()) {
		t.Fatalf("plasma.getEntriesByAddress = (%s, %v)", res, err)
	}
	if _, err := callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{
		"address":   owner.addr.String(),
		"blockType": nom.BlockTypeUserSend,
		"toAddress": backer.addr.String(),
		"data":      "",
	}}); err != nil {
		t.Fatalf("plasma.getRequiredPoWForAccountBlock: %v", err)
	}
	res, err := callRPC(t, d, "embedded.plasma.getVariables", []any{})
	if err != nil {
		t.Fatalf("plasma.getVariables: %v", err)
	}
	var pvMap map[string]any
	_ = json.Unmarshal(res, &pvMap)
	for _, k := range []string{"MaxBasePlasmaInMomentum", "FusedPlasmaTarget", "PowPlasmaTarget", "MaxPriceChangePercent", "PriceChangeDenominator"} {
		if _, ok := pvMap[k]; !ok {
			t.Fatalf("plasma.getVariables MUST use PascalCase key %q, got %s", k, res)
		}
	}

	// --- Verify embedded.sentinel (5), embedded.stake (3), embedded.token (3), embedded.spork (1) ---
	if res, err := callRPC(t, d, "embedded.sentinel.getByOwner", []any{owner.addr.String()}); err != nil || !strings.Contains(string(res), `"active":true`) {
		t.Fatalf("sentinel.getByOwner = (%s, %v)", res, err)
	}
	if res, err := callRPC(t, d, "embedded.sentinel.getAllActive", []any{0, 10}); err != nil || !strings.Contains(string(res), owner.addr.String()) {
		t.Fatalf("sentinel.getAllActive = (%s, %v)", res, err)
	}
	for _, m := range []string{"embedded.sentinel.getDepositedQsr", "embedded.sentinel.getUncollectedReward", "embedded.stake.getUncollectedReward"} {
		if _, err := callRPC(t, d, m, []any{owner.addr.String()}); err != nil {
			t.Fatalf("%s: %v", m, err)
		}
	}
	for _, m := range []string{"embedded.sentinel.getFrontierRewardByPage", "embedded.stake.getFrontierRewardByPage", "embedded.stake.getEntriesByAddress"} {
		if _, err := callRPC(t, d, m, []any{owner.addr.String(), 0, 10}); err != nil {
			t.Fatalf("%s: %v", m, err)
		}
	}
	if res, err := callRPC(t, d, "embedded.token.getAll", []any{0, 10}); err != nil || !strings.Contains(string(res), `"ZNN"`) {
		t.Fatalf("token.getAll = (%s, %v)", res, err)
	}
	if _, err := callRPC(t, d, "embedded.token.getByOwner", []any{types.TokenContract.String(), 0, 10}); err != nil {
		t.Fatalf("token.getByOwner: %v", err)
	}
	if res, err := callRPC(t, d, "embedded.token.getByZts", []any{types.ZnnTokenStandard.String()}); err != nil || !strings.Contains(string(res), `"Zenon"`) {
		t.Fatalf("token.getByZts = (%s, %v)", res, err)
	}
	if res, err := callRPC(t, d, "embedded.spork.getAll", []any{0, 10}); err != nil || !strings.Contains(string(res), `"Htlc"`) {
		t.Fatalf("spork.getAll = (%s, %v)", res, err)
	}

	// --- Verify embedded.swap (3 — decayed getAssetsByKeyIdHash at epoch 149 -> 80%: 100%<=118, 90%<=148, 80%<=178!) ---
	res, err = callRPC(t, d, "embedded.swap.getAssetsByKeyIdHash", []any{swapKey.String()})
	if err != nil {
		t.Fatalf("swap.getAssetsByKeyIdHash: %v", err)
	}
	if !strings.Contains(string(res), `"znn":"800"`) || !strings.Contains(string(res), `"qsr":"1600"`) {
		t.Fatalf("swap.getAssetsByKeyIdHash at epoch 149 expected 80%% decay (800/1600), got %s", res)
	}
	// Missing-entry null/zero parity checks across contracts returning ErrDataNonExistent internally.
	if res, err := callRPC(t, d, "embedded.swap.getAssetsByKeyIdHash", []any{makeHash(9998).String()}); err != nil || !strings.Contains(string(res), `"znn":"0"`) {
		t.Fatalf("swap.getAssetsByKeyIdHash(missing) = (%s, %v), want 0/0", res, err)
	}
	if res, err := callRPC(t, d, "embedded.token.getByZts", []any{types.ZenonTokenStandard{9, 9, 9, 9, 9, 9, 9, 9, 9, 9}.String()}); err != nil || string(res) != "null" {
		t.Fatalf("token.getByZts(missing) = (%s, %v), want null", res, err)
	}
	if res, err := callRPC(t, d, "embedded.sentinel.getByOwner", []any{makeKey(99).addr.String()}); err != nil || string(res) != "null" {
		t.Fatalf("sentinel.getByOwner(missing) = (%s, %v), want null", res, err)
	}
	if res, err := callRPC(t, d, "embedded.pillar.getDelegatedPillar", []any{makeKey(99).addr.String()}); err != nil || string(res) != "null" {
		t.Fatalf("pillar.getDelegatedPillar(missing) = (%s, %v), want null", res, err)
	}
	if res, err := callRPC(t, d, "embedded.bridge.getFeeTokenPair", []any{types.QsrTokenStandard.String()}); err != nil || !strings.Contains(string(res), `"accumulatedFee":"0"`) {
		t.Fatalf("bridge.getFeeTokenPair(missing) = (%s, %v), want 0", res, err)
	}
	if res, err := callRPC(t, d, "embedded.swap.getAssets", []any{}); err != nil || !strings.Contains(string(res), swapKey.String()) {
		t.Fatalf("swap.getAssets = (%s, %v)", res, err)
	}
	if res, err := callRPC(t, d, "embedded.swap.getLegacyPillars", []any{}); err != nil || !strings.Contains(string(res), `"numPillars":3`) {
		t.Fatalf("swap.getLegacyPillars = (%s, %v)", res, err)
	}

	// --- Verify embedded.accelerator (5 — "projectID" casing + -32000 on missing!) ---
	if res, err := callRPC(t, d, "embedded.accelerator.getAll", []any{0, 10}); err != nil || !strings.Contains(string(res), `"ProjA"`) {
		t.Fatalf("accelerator.getAll = (%s, %v)", res, err)
	}
	if _, err := callRPC(t, d, "embedded.accelerator.getProjectById", []any{projID.String()}); err != nil {
		t.Fatalf("accelerator.getProjectById: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.accelerator.getProjectById", []any{makeHash(9999).String()}); err == nil || err.Code != rpc.ErrCodeDefault {
		t.Fatalf("missing project MUST return -32000, got %v", err)
	}
	res, err = callRPC(t, d, "embedded.accelerator.getPhaseById", []any{phaseID.String()})
	if err != nil || !strings.Contains(string(res), `"projectID":"`+projID.String()+`"`) {
		t.Fatalf("accelerator.getPhaseById MUST emit \"projectID\" casing, got (%s, %v)", res, err)
	}
	if _, err := callRPC(t, d, "embedded.accelerator.getPhaseById", []any{makeHash(9999).String()}); err == nil || err.Code != rpc.ErrCodeDefault {
		t.Fatalf("missing phase MUST return -32000, got %v", err)
	}
	if res, err := callRPC(t, d, "embedded.accelerator.getVoteBreakdown", []any{projID.String()}); err != nil || !strings.Contains(string(res), `"yes":1`) {
		t.Fatalf("accelerator.getVoteBreakdown = (%s, %v)", res, err)
	}
	if res, err := callRPC(t, d, "embedded.accelerator.getPillarVotes", []any{"Alpha", []string{projID.String(), makeHash(9999).String()}}); err != nil || !strings.Contains(string(res), ",null]") {
		t.Fatalf("accelerator.getPillarVotes = (%s, %v), want [vote, null]", res, err)
	}
	// Hash-list boundaries and errors through the bounded decoder (LUP-203, #66).
	pillarVoteHashes := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = makeHash(uint64(20_000 + i)).String()
		}
		return out
	}
	for _, tc := range []struct {
		name string
		arg  any
		want string
	}{
		{"null", json.RawMessage(`null`), `[]`},
		{"empty", json.RawMessage(`[]`), `[]`},
		{"one unknown", pillarVoteHashes(1), `[null]`},
		{"null entry is ZeroHash", json.RawMessage(`[null]`), `[null]`},
		{"1024 unknown", pillarVoteHashes(rpc.MaxPillarVoteHashes), "[" + strings.TrimSuffix(strings.Repeat("null,", rpc.MaxPillarVoteHashes), ",") + "]"},
	} {
		if res, err := callRPC(t, d, "embedded.accelerator.getPillarVotes", []any{"Alpha", tc.arg}); err != nil || string(res) != tc.want {
			t.Fatalf("accelerator.getPillarVotes(%s) = (%.80s, %v), want %.80s", tc.name, res, err, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		arg  any
		code int
		msg  string
	}{
		{"1025 hashes", pillarVoteHashes(rpc.MaxPillarVoteHashes + 1), rpc.ErrCodeDefault, "hashes count 1025 exceeds max 1024"},
		{"invalid hash", []any{projID.String(), nil, "zz"}, rpc.ErrCodeInvalidParams, "invalid argument 1: invalid hash at index 2: " + types.ErrInvalidHashHex.Error()},
		{"number entry", []any{nil, 7}, rpc.ErrCodeInvalidParams, "invalid argument 1: cannot unmarshal number into expected type"},
		{"non-array", projID.String(), rpc.ErrCodeInvalidParams, "invalid argument 1: cannot unmarshal string into expected type"},
	} {
		if _, err := callRPC(t, d, "embedded.accelerator.getPillarVotes", []any{"Alpha", tc.arg}); err == nil || err.Code != tc.code || err.Message != tc.msg {
			t.Fatalf("accelerator.getPillarVotes(%s) error = %v, want (%d, %q)", tc.name, err, tc.code, tc.msg)
		}
	}

	// --- Verify embedded.htlc (2) & embedded.ptlc (2) ---
	if _, err := callRPC(t, d, "embedded.htlc.getById", []any{htlcID.String()}); err != nil {
		t.Fatalf("htlc.getById: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.htlc.getById", []any{makeHash(9999).String()}); err == nil || err.Code != rpc.ErrCodeDefault {
		t.Fatalf("missing htlc MUST return -32000, got %v", err)
	}
	if res, err := callRPC(t, d, "embedded.htlc.getProxyUnlockStatus", []any{owner.addr.String()}); err != nil || string(res) != "true" {
		t.Fatalf("htlc.getProxyUnlockStatus default = (%s, %v), want true", res, err)
	}
	if _, err := callRPC(t, d, "embedded.ptlc.getById", []any{ptlcID.String()}); err != nil {
		t.Fatalf("ptlc.getById: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.ptlc.getById", []any{makeHash(9999).String()}); err == nil || err.Code != rpc.ErrCodeDefault {
		t.Fatalf("missing ptlc MUST return -32000, got %v", err)
	}
	if _, err := callRPC(t, d, "embedded.ptlc.getReclaimLockById", []any{ptlcID.String()}); err != nil {
		t.Fatalf("ptlc.getReclaimLockById: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.ptlc.getReclaimLockById", []any{makeHash(9999).String()}); err == nil || err.Code != rpc.ErrCodeDefault {
		t.Fatalf("missing ptlc reclaim lock MUST return -32000, got %v", err)
	}

	// --- Verify embedded.bridge (15 — PascalCase TimeChallenges, tokenPairs:null unknown, oldest-first unsigned!) ---
	for _, m := range []string{"embedded.bridge.getBridgeInfo", "embedded.bridge.getSecurityInfo", "embedded.bridge.getOrchestratorInfo"} {
		if _, err := callRPC(t, d, m, []any{}); err != nil {
			t.Fatalf("%s: %v", m, err)
		}
	}
	res, err = callRPC(t, d, "embedded.bridge.getTimeChallengesInfo", []any{})
	if err != nil || !strings.Contains(string(res), `"count":1`) || !strings.Contains(string(res), `"list":[`) ||
		!strings.Contains(string(res), `"MethodName":"ChangeAdministrator"`) || !strings.Contains(string(res), `"ChallengeStartHeight":100`) {
		t.Fatalf("bridge.getTimeChallengesInfo MUST return {count,list} with PascalCase keys, got (%s, %v)", res, err)
	}
	// Known network vs unknown network (tokenPairs: null!).
	if _, err := callRPC(t, d, "embedded.bridge.getNetworkInfo", []any{2, 1}); err != nil {
		t.Fatalf("bridge.getNetworkInfo(known): %v", err)
	}
	res, err = callRPC(t, d, "embedded.bridge.getNetworkInfo", []any{99, 99})
	if err != nil || !strings.Contains(string(res), `"tokenPairs":null`) {
		t.Fatalf("bridge.getNetworkInfo(unknown) MUST return tokenPairs:null, got (%s, %v)", res, err)
	}
	if _, err := callRPC(t, d, "embedded.bridge.getAllNetworks", []any{0, 10}); err != nil {
		t.Fatalf("bridge.getAllNetworks: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.bridge.getWrapTokenRequestById", []any{wrapIDOld.String()}); err != nil {
		t.Fatalf("bridge.getWrapTokenRequestById: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.bridge.getAllWrapTokenRequests", []any{0, 10}); err != nil {
		t.Fatalf("bridge.getAllWrapTokenRequests: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.bridge.getAllWrapTokenRequestsByToAddress", []any{"0xrec", 0, 10}); err != nil {
		t.Fatalf("bridge.getAllWrapTokenRequestsByToAddress: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.bridge.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId", []any{"0xrec", 2, 1, 0, 10}); err != nil {
		t.Fatalf("bridge.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId: %v", err)
	}
	// getAllUnsignedWrapTokenRequests MUST be OLDEST-FIRST (height 5 before height 10)!
	res, err = callRPC(t, d, "embedded.bridge.getAllUnsignedWrapTokenRequests", []any{0, 10})
	if err != nil {
		t.Fatalf("bridge.getAllUnsignedWrapTokenRequests: %v", err)
	}
	var unsignedList struct {
		Count int `json:"count"`
		List  []struct {
			ID                     string `json:"id"`
			CreationMomentumHeight uint64 `json:"creationMomentumHeight"`
		} `json:"list"`
	}
	_ = json.Unmarshal(res, &unsignedList)
	if unsignedList.Count != 2 || len(unsignedList.List) != 2 ||
		unsignedList.List[0].CreationMomentumHeight != 5 || unsignedList.List[1].CreationMomentumHeight != 10 {
		t.Fatalf("getAllUnsignedWrapTokenRequests MUST be oldest-first (5 then 10), got %+v", unsignedList)
	}
	if _, err := callRPC(t, d, "embedded.bridge.getUnwrapTokenRequestByHashAndLog", []any{unwrapTx.String(), 0}); err != nil {
		t.Fatalf("bridge.getUnwrapTokenRequestByHashAndLog: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.bridge.getAllUnwrapTokenRequests", []any{0, 10}); err != nil {
		t.Fatalf("bridge.getAllUnwrapTokenRequests: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.bridge.getAllUnwrapTokenRequestsByToAddress", []any{owner.addr.String(), 0, 10}); err != nil {
		t.Fatalf("bridge.getAllUnwrapTokenRequestsByToAddress: %v", err)
	}
	if res, err := callRPC(t, d, "embedded.bridge.getFeeTokenPair", []any{types.ZnnTokenStandard.String()}); err != nil || !strings.Contains(string(res), `"accumulatedFee":"42"`) {
		t.Fatalf("bridge.getFeeTokenPair = (%s, %v)", res, err)
	}

	// --- Verify embedded.liquidity (6 — tokenTuples: [] before SetTokenTuple + {count,list} PascalCase TimeChallenges!) ---
	res, err = callRPC(t, d, "embedded.liquidity.getLiquidityInfo", []any{})
	if err != nil || !strings.Contains(string(res), `"tokenTuples":[]`) {
		t.Fatalf("liquidity.getLiquidityInfo before SetTokenTuple MUST emit tokenTuples:[], got (%s, %v)", res, err)
	}
	if _, err := callRPC(t, d, "embedded.liquidity.getSecurityInfo", []any{}); err != nil {
		t.Fatalf("liquidity.getSecurityInfo: %v", err)
	}
	if res, err := callRPC(t, d, "embedded.liquidity.getLiquidityStakeEntriesByAddress", []any{owner.addr.String(), 0, 10}); err != nil || !strings.Contains(string(res), liqStkID.String()) {
		t.Fatalf("liquidity.getLiquidityStakeEntriesByAddress = (%s, %v)", res, err)
	}
	if _, err := callRPC(t, d, "embedded.liquidity.getUncollectedReward", []any{owner.addr.String()}); err != nil {
		t.Fatalf("liquidity.getUncollectedReward: %v", err)
	}
	if _, err := callRPC(t, d, "embedded.liquidity.getFrontierRewardByPage", []any{owner.addr.String(), 0, 10}); err != nil {
		t.Fatalf("liquidity.getFrontierRewardByPage: %v", err)
	}
	res, err = callRPC(t, d, "embedded.liquidity.getTimeChallengesInfo", []any{})
	if err != nil || !strings.Contains(string(res), `"count":1`) || !strings.Contains(string(res), `"list":[`) ||
		!strings.Contains(string(res), `"MethodName":"ChangeAdministrator"`) {
		t.Fatalf("liquidity.getTimeChallengesInfo MUST return {count,list} with PascalCase keys, got (%s, %v)", res, err)
	}
}

// -----------------------------------------------------------------------------
// 4. HTTP Security Caps: 256 Gate BEFORE Body Read, 5 MiB 413, 1000/25MB Batch,
//    Vhosts, CORS, gzip, GET / 200 OK
// -----------------------------------------------------------------------------

type trackingReader struct {
	data   []byte
	called atomic.Bool
}

func (r *trackingReader) Read(p []byte) (int, error) {
	r.called.Store(true)
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, io.EOF
	}
	return n, nil
}

func TestHTTPConcurrencyGate256BodyCap5MiBBatchCapsVhostsCORSGzipAndHealth(t *testing.T) {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterModule("test")
	disp.RegisterMethod("test.echo", func(_ context.Context, params json.RawMessage) (any, error) {
		var s []string
		_ = json.Unmarshal(params, &s)
		if len(s) > 0 {
			return s[0], nil
		}
		return "ok", nil
	})
	disp.RegisterMethod("test.big", func(_ context.Context, params json.RawMessage) (any, error) {
		var sizes []int
		_ = json.Unmarshal(params, &sizes)
		n := 10
		if len(sizes) > 0 {
			n = sizes[0]
		}
		return strings.Repeat("x", n), nil
	})

	cfg := rpc.DefaultConfig()
	cfg.HTTPVirtualHosts = []string{"localhost"}
	cfg.HTTPCors = []string{"https://allowed.znn"}
	httpSrv := rpc.NewHTTPServer(cfg, disp)
	handler := httpSrv.Handler()

	// 1. Empty GET / -> 200 OK!
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "localhost"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}

	// 2. Vhosts: localhost, literal IPv4, literal IPv6, empty Host pass; evil host -> 403!
	for _, host := range []string{"localhost:35997", "127.0.0.1:35997", "[::1]:35997", ""} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.echo"}`))
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Vhost %q status = %d, want 200", host, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.echo"}`))
	req.Host = "evil.example:35997"
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disallowed Vhost status = %d, want 403", rec.Code)
	}

	// 3. CORS + OPTIONS preflight (204 No Content, P7-18) + gzip response compression!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodOptions, "/", nil)
	req.Host = "localhost"
	req.Header.Set("Origin", "https://allowed.znn")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "https://allowed.znn" {
		t.Fatalf("CORS preflight failed: code=%d hdr=%q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.echo","params":["hello"]}`))
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip response failed: code=%d enc=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	gzr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	unzipped, _ := io.ReadAll(gzr)
	_ = gzr.Close()
	if !strings.Contains(string(unzipped), `"result":"hello"`) {
		t.Fatalf("unzipped gzip body = %s", unzipped)
	}

	// 4. Concurrency Gate (256) checked BEFORE reading body -> HTTP 503 + JSON-RPC -32005!
	for i := 0; i < rpc.DefaultMaxConcurrentHTTPRequests; i++ {
		if !httpSrv.Gate().TryAcquire() {
			t.Fatalf("expected slot %d to acquire", i)
		}
	}
	tr := &trackingReader{data: []byte(`{"jsonrpc":"2.0","id":9,"method":"test.echo"}`)}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", tr)
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	for i := 0; i < rpc.DefaultMaxConcurrentHTTPRequests; i++ {
		httpSrv.Gate().Release()
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("saturated concurrency gate HTTP status = %d, want 503", rec.Code)
	}
	if tr.called.Load() {
		t.Fatalf("concurrency gate MUST reject BEFORE reading request body!")
	}
	if !strings.Contains(rec.Body.String(), fmt.Sprintf(`"code":%d`, rpc.ErrCodeLimitExceeded)) {
		t.Fatalf("saturated gate body = %s, want code -32005", rec.Body.String())
	}

	// 5. Body Size Cap (5 MiB + 1 B) -> HTTP 413 Request Entity Too Large!
	overBody := bytes.Repeat([]byte(" "), rpc.MaxHTTPBodySize+1)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(overBody))
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body HTTP status = %d, want 413", rec.Code)
	}

	// 6. Batch call count caps: empty [] -> -32600; 1,001 items -> -32600!
	rawEmpty, _ := disp.HandlePayload(context.Background(), []byte(`[]`))
	if !strings.Contains(string(rawEmpty), fmt.Sprintf(`"code":%d`, rpc.ErrCodeInvalidRequest)) {
		t.Fatalf("empty batch = %s, want -32600", rawEmpty)
	}
	var tooMany []map[string]any
	for i := 0; i < rpc.MaxBatchCalls+1; i++ {
		tooMany = append(tooMany, map[string]any{"jsonrpc": "2.0", "id": i + 1, "method": "test.echo"})
	}
	rawTooManyReq, _ := json.Marshal(tooMany)
	rawTooManyResp, _ := disp.HandlePayload(context.Background(), rawTooManyReq)
	if !strings.Contains(string(rawTooManyResp), fmt.Sprintf(`"code":%d`, rpc.ErrCodeInvalidRequest)) {
		t.Fatalf("1001-call batch = %s, want -32600", rawTooManyResp)
	}

	// 7. 25,000,000 B batch response cap truncates tail items with -32003 (spec/09 §3.8)!
	//    Item 1 (10MB) + Item 2 (10MB) = 20MB OK; Item 3 (10MB) crosses 25MB -> -32003;
	//    Item 4 (tiny 2B!) MUST ALSO get -32003 (tail truncation stays latched!).
	batch25Req := `[
		{"jsonrpc":"2.0","id":1,"method":"test.big","params":[10000000]},
		{"jsonrpc":"2.0","id":2,"method":"test.big","params":[10000000]},
		{"jsonrpc":"2.0","id":3,"method":"test.big","params":[10000000]},
		{"jsonrpc":"2.0","id":4,"method":"test.echo","params":["hi"]}
	]`
	rawBatch25, hasResp := disp.HandlePayload(context.Background(), []byte(batch25Req))
	if !hasResp {
		t.Fatalf("expected batch response")
	}
	var batchItems []struct {
		ID     int           `json:"id"`
		Result string        `json:"result"`
		Error  *rpc.RPCError `json:"error"`
	}
	if err := json.Unmarshal(rawBatch25, &batchItems); err != nil {
		t.Fatalf("unmarshal 25MB batch response: %v", err)
	}
	if len(batchItems) != 4 {
		t.Fatalf("batch response count = %d, want 4", len(batchItems))
	}
	if batchItems[0].Error != nil || len(batchItems[0].Result) != 10_000_000 ||
		batchItems[1].Error != nil || len(batchItems[1].Result) != 10_000_000 {
		t.Fatalf("first two items within 25MB cap should succeed")
	}
	if batchItems[2].Error == nil || batchItems[2].Error.Code != rpc.ErrCodeResponseTooLarge ||
		batchItems[3].Error == nil || batchItems[3].Error.Code != rpc.ErrCodeResponseTooLarge {
		t.Fatalf("tail items 3 & 4 MUST be truncated with -32003, got item3=%+v item4=%+v",
			batchItems[2].Error, batchItems[3].Error)
	}
}

// -----------------------------------------------------------------------------
// 5. Real TCP RFC 6455 WebSocket Client: All 4 Subscriptions, Caps, 15 MiB Frame,
//    MaxWSConnectionsPerIP (429), and Graceful Zero-Leak Shutdown
// -----------------------------------------------------------------------------

type testWSClient struct {
	conn net.Conn
	br   *bufio.Reader
}

func dialTestWS(addr, origin string) (*testWSClient, int, error) {
	return dialTestWSWithHeader(addr, origin != "", origin)
}

func dialTestWSWithHeader(addr string, sendOrigin bool, origin string) (*testWSClient, int, error) {
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return nil, 0, err
	}
	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	var req strings.Builder
	req.WriteString("GET / HTTP/1.1\r\n")
	req.WriteString("Host: " + addr + "\r\n")
	req.WriteString("Upgrade: websocket\r\n")
	req.WriteString("Connection: Upgrade\r\n")
	req.WriteString("Sec-WebSocket-Version: 13\r\n")
	req.WriteString("Sec-WebSocket-Key: " + wsKey + "\r\n")
	if sendOrigin {
		req.WriteString("Origin: " + origin + "\r\n")
	}
	req.WriteString("\r\n")
	if _, err := conn.Write([]byte(req.String())); err != nil {
		_ = conn.Close()
		return nil, 0, err
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = conn.Close()
		return nil, resp.StatusCode, nil
	}
	sum := sha1.Sum([]byte(wsKey + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	wantAccept := base64.StdEncoding.EncodeToString(sum[:])
	if resp.Header.Get("Sec-WebSocket-Accept") != wantAccept {
		_ = conn.Close()
		return nil, resp.StatusCode, fmt.Errorf("bad Sec-WebSocket-Accept: got %q want %q", resp.Header.Get("Sec-WebSocket-Accept"), wantAccept)
	}
	return &testWSClient{conn: conn, br: br}, resp.StatusCode, nil
}

func (c *testWSClient) writeMaskedFrame(opcode byte, fin bool, payload []byte) error {
	var hdr [14]byte
	hdr[0] = opcode & 0x0f
	if fin {
		hdr[0] |= 0x80
	}
	n := len(payload)
	idx := 2
	switch {
	case n < 126:
		hdr[1] = 0x80 | byte(n)
	case n <= 0xffff:
		hdr[1] = 0x80 | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		idx = 4
	default:
		hdr[1] = 0x80 | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		idx = 10
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	copy(hdr[idx:idx+4], mask[:])
	idx += 4
	if _, err := c.conn.Write(hdr[:idx]); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i&3]
	}
	_, err := c.conn.Write(masked)
	return err
}

func (c *testWSClient) readServerFrame(timeout time.Duration) (byte, []byte, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		return 0, nil, err
	}
	op := hdr[0] & 0x0f
	plen := uint64(hdr[1] & 0x7f)
	switch plen {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		plen = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		plen = binary.BigEndian.Uint64(ext[:])
	}
	buf := make([]byte, int(plen))
	if plen > 0 {
		if _, err := io.ReadFull(c.br, buf); err != nil {
			return 0, nil, err
		}
	}
	return op, buf, nil
}

func (c *testWSClient) close() { _ = c.conn.Close() }

func TestWebSocketRFC6455SubscriptionsCapsFrameCapPerIPAndGracefulShutdown(t *testing.T) {
	alice := makeKey(30)
	bob := makeKey(31)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	beforeG := runtime.NumGoroutine()

	cfg := rpc.DefaultConfig()
	cfg.HTTPPort = 0 // ephemeral
	cfg.WSPort = 0   // ephemeral
	cfg.WSOrigins = []string{"https://wallet.znn"}
	cfg.MaxWSConnectionsPerIP = 2
	cfg.MaxSubscriptionsPerConn = 4
	cfg.MaxSubscriptions = 5
	cfg.WSPingInterval = 10 * time.Second

	srv := rpc.NewServer(cfg, env.backend)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}

	wsAddr := srv.WSServer().Addr()

	// 1. Disallowed WS Origin -> HTTP 403!
	_, status, err := dialTestWS(wsAddr, "https://evil.org")
	if err != nil || status != http.StatusForbidden {
		t.Fatalf("disallowed WS origin = (%d, %v), want 403", status, err)
	}

	// 2. Connect client 1 and test RFC 6455 ping -> pong + fragmented RPC call!
	c1, status, err := dialTestWS(wsAddr, "https://wallet.znn")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dialTestWS c1: status=%d err=%v", status, err)
	}
	defer c1.close()

	if err := c1.writeMaskedFrame(0x9, true, []byte("ping-body")); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	op, pongBody, err := c1.readServerFrame(2 * time.Second)
	if err != nil || op != 0xA || string(pongBody) != "ping-body" {
		t.Fatalf("expected pong \"ping-body\", got op=0x%x body=%q err=%v", op, pongBody, err)
	}

	// Send fragmented text JSON-RPC request (`FIN=0` + continuation `FIN=1`)!
	part1 := `{"jsonrpc":"2.0","id":42,`
	part2 := `"method":"ledger.string","params":[]}`
	if err := c1.writeMaskedFrame(0x1, false, []byte(part1)); err != nil {
		t.Fatalf("write frag1: %v", err)
	}
	if err := c1.writeMaskedFrame(0x0, true, []byte(part2)); err != nil {
		t.Fatalf("write frag2: %v", err)
	}
	op, respBytes, err := c1.readServerFrame(2 * time.Second)
	if err != nil || op != 0x1 || !strings.Contains(string(respBytes), `"LedgerApi"`) {
		t.Fatalf("fragmented WS RPC call failed: op=0x%x body=%s err=%v", op, respBytes, err)
	}

	// 3. Subscribe to ALL 4 ledger.subscribe streams on c1 (filling per-conn cap = 4)!
	subReqs := []string{
		`{"jsonrpc":"2.0","id":101,"method":"ledger.subscribe","params":["momentums"]}`,
		`{"jsonrpc":"2.0","id":102,"method":"ledger.subscribe","params":["allAccountBlocks"]}`,
		fmt.Sprintf(`{"jsonrpc":"2.0","id":103,"method":"ledger.subscribe","params":["accountBlocksByAddress",%q]}`, alice.addr.String()),
		fmt.Sprintf(`{"jsonrpc":"2.0","id":104,"method":"ledger.subscribe","params":["unreceivedAccountBlocksByAddress",%q]}`, bob.addr.String()),
	}
	subIDs := make([]string, len(subReqs))
	for i, reqJSON := range subReqs {
		if err := c1.writeMaskedFrame(0x1, true, []byte(reqJSON)); err != nil {
			t.Fatalf("subscribe %d: %v", i, err)
		}
		_, raw, err := c1.readServerFrame(2 * time.Second)
		if err != nil {
			t.Fatalf("read subscribe %d: %v", i, err)
		}
		var envResp struct {
			Result string        `json:"result"`
			Error  *rpc.RPCError `json:"error"`
		}
		_ = json.Unmarshal(raw, &envResp)
		if envResp.Error != nil || !strings.HasPrefix(envResp.Result, "0x") || len(envResp.Result) < 3 || len(envResp.Result) > 34 {
			t.Fatalf("subscribe %d unexpected response: %s", i, raw)
		}
		subIDs[i] = envResp.Result
	}

	// 5th subscription on c1 exceeds MaxSubscriptionsPerConn (4) -> -32000 (P7-13)!
	if err := c1.writeMaskedFrame(0x1, true, []byte(`{"jsonrpc":"2.0","id":105,"method":"ledger.subscribe","params":["momentums"]}`)); err != nil {
		t.Fatalf("write 5th sub: %v", err)
	}
	_, rawCap, err := c1.readServerFrame(2 * time.Second)
	if err != nil || !strings.Contains(string(rawCap), fmt.Sprintf(`"code":%d`, rpc.ErrCodeDefault)) {
		t.Fatalf("per-conn sub cap expected -32000, got (%s, %v)", rawCap, err)
	}

	// 4. Trigger live Momentum + AccountBlock events -> verify push notifications arrive on all 4 streams
	//    strictly on momentum confirmation (InsertAccountBlock is a no-op, P7-04)!
	sendBlk := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(500),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	srv.Subscriptions().InsertAccountBlock(alice.addr, sendBlk)
	env.commitMomentumWithBlocks(t, []*nom.AccountBlock{sendBlk}, 10)

	seenSubs := make(map[string]bool)
	for i := 0; i < 4; i++ {
		_, pushRaw, err := c1.readServerFrame(2 * time.Second)
		if err != nil {
			t.Fatalf("read push notification %d: %v", i, err)
		}
		var notif struct {
			Method string `json:"method"`
			Params struct {
				Subscription string          `json:"subscription"`
				Result       json.RawMessage `json:"result"`
			} `json:"params"`
		}
		if err := json.Unmarshal(pushRaw, &notif); err != nil || notif.Method != "ledger.subscription" {
			t.Fatalf("unexpected WS push frame: %s", pushRaw)
		}
		seenSubs[notif.Params.Subscription] = true
	}
	for i, sid := range subIDs {
		if !seenSubs[sid] {
			t.Fatalf("did not receive push notification for stream %d (subID=%s)", i, sid)
		}
	}

	// 5. ledger.unsubscribe -> true on 1st call, -32000 on 2nd call (P7-13)!
	unsubReq := fmt.Sprintf(`{"jsonrpc":"2.0","id":201,"method":"ledger.unsubscribe","params":[%q]}`, subIDs[0])
	_ = c1.writeMaskedFrame(0x1, true, []byte(unsubReq))
	_, rawUnsub1, err := c1.readServerFrame(2 * time.Second)
	if err != nil || !strings.Contains(string(rawUnsub1), `"result":true`) {
		t.Fatalf("first unsubscribe = (%s, %v), want true", rawUnsub1, err)
	}
	_ = c1.writeMaskedFrame(0x1, true, []byte(unsubReq))
	_, rawUnsub2, err := c1.readServerFrame(2 * time.Second)
	if err != nil || !strings.Contains(string(rawUnsub2), fmt.Sprintf(`"code":%d`, rpc.ErrCodeDefault)) {
		t.Fatalf("second unsubscribe = (%s, %v), want -32000", rawUnsub2, err)
	}

	// 6. Connect c2 (2nd conn from 127.0.0.1 == MaxWSConnectionsPerIP), then 3rd conn -> HTTP 429!
	c2, status, err := dialTestWS(wsAddr, "https://wallet.znn")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dialTestWS c2: status=%d err=%v", status, err)
	}
	defer c2.close()

	_, status3, err := dialTestWS(wsAddr, "https://wallet.znn")
	if err != nil || status3 != http.StatusTooManyRequests {
		t.Fatalf("3rd WS conn from same IP = (%d, %v), want 429", status3, err)
	}

	// 7. Global subscription cap (c1 has 3 active subs; c2 subscribes 2 -> hits global cap=5; 3rd fails -32000)!
	for k := 0; k < 2; k++ {
		_ = c2.writeMaskedFrame(0x1, true, []byte(`{"jsonrpc":"2.0","id":301,"method":"ledger.subscribe","params":["momentums"]}`))
		_, raw, _ := c2.readServerFrame(2 * time.Second)
		if strings.Contains(string(raw), `"error"`) {
			t.Fatalf("global sub %d should succeed, got %s", k, raw)
		}
	}
	_ = c2.writeMaskedFrame(0x1, true, []byte(`{"jsonrpc":"2.0","id":303,"method":"ledger.subscribe","params":["momentums"]}`))
	_, rawGlobalCap, err := c2.readServerFrame(2 * time.Second)
	if err != nil || !strings.Contains(string(rawGlobalCap), fmt.Sprintf(`"code":%d`, rpc.ErrCodeDefault)) {
		t.Fatalf("global sub cap expected -32000, got (%s, %v)", rawGlobalCap, err)
	}

	// 8. Oversized 15 MiB + 1 B WS frame header -> server immediately closes with RFC 6455 1009 (Message Too Big)!
	var bigHdr [14]byte
	bigHdr[0] = 0x81 // FIN + text
	bigHdr[1] = 0x80 | 127
	binary.BigEndian.PutUint64(bigHdr[2:10], uint64(rpc.MaxWSFrameSize+1))
	_, _ = c2.conn.Write(bigHdr[:])
	opClose, closePayload, err := c2.readServerFrame(2 * time.Second)
	if err != nil || opClose != 0x8 || len(closePayload) < 2 || binary.BigEndian.Uint16(closePayload[:2]) != 1009 {
		t.Fatalf("oversized >15MiB WS frame expected close 1009, got op=0x%x payload=%x err=%v", opClose, closePayload, err)
	}

	// 9. Graceful shutdown closes active connections cleanly with ZERO leaked goroutines!
	var wg sync.WaitGroup
	wg.Add(1)
	stopErrCh := make(chan error, 1)
	stopTG := common.NewTaskGroup(context.Background())
	stopTG.Go(func(_ context.Context) {
		defer wg.Done()
		stopErrCh <- srv.Stop()
	})
	wg.Wait()
	stopTG.Stop()
	if stopErr := <-stopErrCh; stopErr != nil {
		t.Fatalf("srv.Stop(): %v", stopErr)
	}
	c1.close()
	c2.close()

	// Verify SubscriptionManager cleaned up all subscriptions on shutdown.
	if g, _ := srv.Subscriptions().Stats(0); g != 0 {
		t.Fatalf("expected 0 remaining global subscriptions after Stop(), got %d", g)
	}

	runtime.Gosched()
	time.Sleep(40 * time.Millisecond)
	afterG := runtime.NumGoroutine()
	if afterG > beforeG+3 {
		t.Fatalf("goroutine leak after rpc.Server.Stop(): before=%d after=%d", beforeG, afterG)
	}
}

// Regression (#201 Findings #1, #2, #3):
//   - Finding #1: Lifetime confirmed ChainPlasma >= maxPlasma with 0 uncommitted
//     blocks MUST report currentPlasma == maxPlasma and availablePlasma == maxPlasma
//     (requiredDifficulty == 0), while an uncommitted AccountPool block reduces
//     currentPlasma by its uncommitted FusedPlasma delta!
//   - Finding #2: Extreme Dynamic Plasma prices (NextFusionPrice / NextWorkPrice
//     near MaxUint64) compute overflow-safe saturated requiredFusedPlasma and
//     requiredDifficulty without uint64 wraparound!
//   - Finding #3: ledger.getUnreceivedBlocksByAddress with pageSize == 0 (and
//     pageIndex == MaxUint32) returns more == false!
func TestPlasmaDeltaAfterLifetimeConfirmedChainPlasmaAndHighPriceOverflowSafe(t *testing.T) {
	alice := makeKey(40)
	bob := makeKey(41)

	// Seed Alice with:
	//  - Lifetime confirmed ChainPlasma = 10,000,000,000 (FAR exceeding maxPlasma!),
	//  - Fused QSR = 100 QSR (100 * 1e8), giving maxPlasma = 210,000 (pre-DP).
	p := storage.NewPatch()
	cpKey := make([]byte, 1+types.AddressSize+1)
	cpKey[0] = chain.PrefixMomentumAccountStore
	copy(cpKey[1:], alice.addr[:])
	cpKey[1+types.AddressSize] = chain.KeyAccountChainPlasma
	hugeLifetimeCP := common.FromUint64(10_000_000_000).ToBytes32()
	p.Put(cpKey, hugeLifetimeCP[:])

	env := newRPCTestEnv(t, []testKey{alice, bob}, p)
	defer env.close()

	// Commit a send block from Alice -> Bob so Bob also has an unreceived block for Finding #3.
	send1 := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(100),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	m2 := env.commitMomentumWithBlocks(t, []*nom.AccountBlock{send1}, 10)

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	d := srv.Dispatcher()

	// 1. Committed lifetime ChainPlasma >> maxPlasma, 0 uncommitted blocks:
	//    currentPlasma MUST equal maxPlasma and availablePlasma == maxPlasma, requiredDifficulty == 0!
	res, rpcErr := callRPC(t, d, "embedded.plasma.get", []any{alice.addr.String()})
	if rpcErr != nil {
		t.Fatalf("embedded.plasma.get: %v", rpcErr)
	}
	var pInfo struct {
		CurrentPlasma uint64 `json:"currentPlasma"`
		MaxPlasma     uint64 `json:"maxPlasma"`
	}
	if err := json.Unmarshal(res, &pInfo); err != nil {
		t.Fatalf("unmarshal plasma.get: %v", err)
	}
	if pInfo.MaxPlasma == 0 || pInfo.CurrentPlasma != pInfo.MaxPlasma {
		t.Fatalf("with 0 uncommitted blocks and huge lifetime ChainPlasma: currentPlasma=%d != maxPlasma=%d",
			pInfo.CurrentPlasma, pInfo.MaxPlasma)
	}

	res, rpcErr = callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{
		"address":   alice.addr.String(),
		"blockType": nom.BlockTypeUserSend,
		"toAddress": bob.addr.String(),
		"data":      "",
	}})
	if rpcErr != nil {
		t.Fatalf("getRequiredPoWForAccountBlock(0 uncommitted): %v", rpcErr)
	}
	var powResp struct {
		AvailablePlasma     uint64 `json:"availablePlasma"`
		BasePlasma          uint64 `json:"basePlasma"`
		RequiredDifficulty  uint64 `json:"requiredDifficulty"`
		RequiredFusedPlasma uint64 `json:"requiredFusedPlasma"`
	}
	_ = json.Unmarshal(res, &powResp)
	if powResp.AvailablePlasma != pInfo.MaxPlasma || powResp.RequiredDifficulty != 0 {
		t.Fatalf("expected availablePlasma=%d requiredDifficulty=0, got %+v", pInfo.MaxPlasma, powResp)
	}

	// 2. Publish one uncommitted block spending FusedPlasma = 21_000 -> currentPlasma drops by exactly 21_000!
	uncommitted := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         send1.Hash,
		Height:               2,
		MomentumAcknowledged: m2.Momentum.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(50),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	if _, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(uncommitted, nil, env.params, false)}); rpcErr != nil {
		t.Fatalf("publishRawTransaction uncommitted: %v", rpcErr)
	}

	res, rpcErr = callRPC(t, d, "embedded.plasma.get", []any{alice.addr.String()})
	if rpcErr != nil {
		t.Fatalf("embedded.plasma.get after uncommitted: %v", rpcErr)
	}
	var pAfter struct {
		CurrentPlasma uint64 `json:"currentPlasma"`
		MaxPlasma     uint64 `json:"maxPlasma"`
	}
	_ = json.Unmarshal(res, &pAfter)
	if pAfter.CurrentPlasma != pInfo.MaxPlasma-21_000 {
		t.Fatalf("after 21,000 uncommitted FusedPlasma: currentPlasma=%d, want %d",
			pAfter.CurrentPlasma, pInfo.MaxPlasma-21_000)
	}

	// 3. Finding #3: getUnreceivedBlocksByAddress with pageSize=0 & pageIndex=MaxUint32 -> more == false!
	for _, tc := range [][2]uint32{{0, 0}, {math.MaxUint32, 0}} {
		res, rpcErr = callRPC(t, d, "ledger.getUnreceivedBlocksByAddress", []any{bob.addr.String(), tc[0], tc[1]})
		if rpcErr != nil {
			t.Fatalf("getUnreceivedBlocksByAddress(%v): %v", tc, rpcErr)
		}
		var ul rpc.RPCAccountBlockList
		_ = json.Unmarshal(res, &ul)
		if ul.More {
			t.Fatalf("getUnreceivedBlocksByAddress(%v) returned more=true, want false", tc)
		}
	}

	// 4. Finding #2: Activate DynamicPlasmaSpork with extreme pF / pW (MaxUint64/2) ->
	//    overflow-safe saturation at MaxUint64 (NO uint64 wraparound!).
	dpRec := chain.SporkRecord{
		ID:                types.DynamicPlasmaSpork,
		Name:              "DynamicPlasma",
		Description:       "dp-overflow-test",
		Activated:         true,
		EnforcementHeight: 3,
	}
	dpRaw, err := dpRec.EncodeABI()
	if err != nil {
		t.Fatalf("dpRec.EncodeABI: %v", err)
	}
	spKey := spork.SporkInfoKey(types.DynamicPlasmaSpork)
	p3 := storage.NewPatch()
	p3.Put(contractStorageKey(types.SporkContract, spKey[:]), dpRaw)
	m3 := &nom.Momentum{
		Version:         2,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    m2.Momentum.Hash,
		Height:          3,
		TimestampUnix:   m2.Momentum.TimestampUnix + 10,
		NextFusionPrice: math.MaxUint64 / 2,
		NextWorkPrice:   math.MaxUint64 / 2,
		ChangesHash:     p3.PatchHash(),
		PublicKey:       append([]byte(nil), env.producer.pub...),
	}
	m3.Hash = m3.ComputeHash()
	m3.Signature = ed25519.Sign(env.producer.priv, m3.Hash[:])
	if err := env.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m3},
		Changes:  p3,
	}); err != nil {
		t.Fatalf("commit v2 high-price momentum: %v", err)
	}

	_, rpcErr = callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{
		"address":   alice.addr.String(),
		"blockType": nom.BlockTypeUserSend,
		"toAddress": bob.addr.String(),
		"data":      "",
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != "forbidden parameter" {
		t.Fatalf("extreme pF/pW MUST return ErrForbiddenParam (-32000) matching go-zenon, got %+v", rpcErr)
	}
}

func TestWebSocketConfirmedUnreceivedAndContractSendDescendants(t *testing.T) {
	alice := makeKey(60)
	bob := makeKey(61)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	cfg := rpc.DefaultConfig()
	cfg.HTTPPort = 0
	cfg.WSPort = 0
	srv := rpc.NewServer(cfg, env.backend)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	// Connect with empty Origin (CLI/SDK) -> 101 Switching Protocols.
	ws, status, err := dialTestWS(srv.WSServer().Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dialTestWS: status=%d err=%v", status, err)
	}
	defer ws.close()

	subscribe := func(id int, params ...any) string {
		t.Helper()
		rawReq, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "ledger.subscribe",
			"params":  params,
		})
		if err := ws.writeMaskedFrame(0x1, true, rawReq); err != nil {
			t.Fatalf("subscribe write %d: %v", id, err)
		}
		_, rawResp, err := ws.readServerFrame(2 * time.Second)
		if err != nil {
			t.Fatalf("subscribe read %d: %v", id, err)
		}
		var envResp struct {
			Result string        `json:"result"`
			Error  *rpc.RPCError `json:"error"`
		}
		if err := json.Unmarshal(rawResp, &envResp); err != nil || envResp.Error != nil {
			t.Fatalf("subscribe %d failed: %s", id, rawResp)
		}
		return envResp.Result
	}

	subAll := subscribe(1, "allAccountBlocks")
	subBobAddr := subscribe(2, "accountBlocksByAddress", bob.addr.String())
	subBobUnrecv := subscribe(3, "unreceivedAccountBlocksByAddress", bob.addr.String())
	subAliceAddr := subscribe(4, "accountBlocksByAddress", alice.addr.String())
	subAliceUnrecv := subscribe(5, "unreceivedAccountBlocksByAddress", alice.addr.String())

	type pushedEvent struct {
		sub string
		ev  rpc.SubAccountBlockEvent
	}
	readPush := func(timeout time.Duration) (pushedEvent, error) {
		_, raw, err := ws.readServerFrame(timeout)
		if err != nil {
			return pushedEvent{}, err
		}
		var notif struct {
			Method string `json:"method"`
			Params struct {
				Subscription string                     `json:"subscription"`
				Result       []rpc.SubAccountBlockEvent `json:"result"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &notif); err != nil {
			return pushedEvent{}, err
		}
		if notif.Method != "ledger.subscription" || len(notif.Params.Result) == 0 {
			return pushedEvent{}, fmt.Errorf("unexpected push: %s", raw)
		}
		return pushedEvent{sub: notif.Params.Subscription, ev: notif.Params.Result[0]}, nil
	}

	type pushedBatch struct {
		sub    string
		events []rpc.SubAccountBlockEvent
	}
	readPushBatch := func(timeout time.Duration) (pushedBatch, error) {
		_, raw, err := ws.readServerFrame(timeout)
		if err != nil {
			return pushedBatch{}, err
		}
		var notif struct {
			Method string `json:"method"`
			Params struct {
				Subscription string                     `json:"subscription"`
				Result       []rpc.SubAccountBlockEvent `json:"result"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &notif); err != nil {
			return pushedBatch{}, err
		}
		if notif.Method != "ledger.subscription" || len(notif.Params.Result) == 0 {
			return pushedBatch{}, fmt.Errorf("unexpected push: %s", raw)
		}
		return pushedBatch{sub: notif.Params.Subscription, events: notif.Params.Result}, nil
	}

	// 1. Uncommitted UserSend (alice -> bob) enters AccountPool:
	//    P7-04: MUST NOT emit ANY subscription notification before momentum confirmation!
	send1 := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(500),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	if _, rpcErr := callRPC(t, srv.Dispatcher(), "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(send1, nil, env.params, false)}); rpcErr != nil {
		t.Fatalf("publishRawTransaction(send1): %v", rpcErr)
	}
	if pe, err := readPush(60 * time.Millisecond); err == nil {
		t.Fatalf("P7-04 violation: uncommitted AccountPool block emitted premature WS notification: %+v", pe)
	}

	// 2. Commit send1 in Momentum 2:
	//    Fires allAccountBlocks, accountBlocksByAddress(alice), AND
	//    unreceivedAccountBlocksByAddress(bob) cleanly on confirmation!
	m2 := env.commitMomentumWithBlocks(t, []*nom.AccountBlock{send1}, 10)
	gotConfirmed := make(map[string]rpc.SubAccountBlockEvent)
	for i := 0; i < 3; i++ {
		pe, err := readPush(2 * time.Second)
		if err != nil {
			t.Fatalf("expected 3 confirmed notifications for send1, failed at %d: %v", i, err)
		}
		gotConfirmed[pe.sub] = pe.ev
	}
	for _, sid := range []string{subAll, subAliceAddr, subBobUnrecv} {
		if gotConfirmed[sid].Hash != send1.Hash.String() {
			t.Fatalf("missing confirmed push on %s: %+v", sid, gotConfirmed[sid])
		}
	}
	if pe, err := readPush(60 * time.Millisecond); err == nil {
		t.Fatalf("unexpected extra notification on confirmation of send1: %+v", pe)
	}

	// 3. Synced momentum block (bob -> alice) NEVER added to AccountPool, PLUS a
	//    ContractReceive carrying a BlockTypeContractSend descendant payout -> alice!
	syncedSend := signUserBlock(t, bob, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: m2.Momentum.Identifier(),
		Address:              bob.addr,
		ToAddress:            alice.addr,
		Amount:               common.FromUint64(250),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	m3 := env.commitMomentumWithBlocks(t, []*nom.AccountBlock{syncedSend}, 10)

	gotSynced := make(map[string]rpc.SubAccountBlockEvent)
	for i := 0; i < 3; i++ {
		pe, err := readPush(2 * time.Second)
		if err != nil {
			t.Fatalf("expected 3 notifications for syncedSend, failed at %d: %v", i, err)
		}
		gotSynced[pe.sub] = pe.ev
	}
	for _, sid := range []string{subAll, subBobAddr, subAliceUnrecv} {
		if gotSynced[sid].Hash != syncedSend.Hash.String() {
			t.Fatalf("syncedSend missing push on %s: %+v", sid, gotSynced[sid])
		}
	}

	// Verify InsertDetailedMomentum recursively walks DescendantBlocks (BlockTypeContractSend)
	// and batches parent + descendant into ONE momentum notification per subscription (P7-04)!
	contractSend := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeContractSend,
		Height:               1,
		MomentumAcknowledged: m3.Momentum.Identifier(),
		Address:              types.StakeContract,
		ToAddress:            alice.addr,
		Amount:               common.FromUint64(777),
		TokenStandard:        types.ZnnTokenStandard,
	}
	contractSend.Hash = contractSend.ComputeHash()

	contractRecv := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeContractReceive,
		PreviousHash:         contractSend.Hash,
		Height:               2,
		MomentumAcknowledged: m3.Momentum.Identifier(),
		Address:              types.StakeContract,
		FromBlockHash:        send1.Hash,
		DescendantBlocks:     []*nom.AccountBlock{contractSend},
	}
	contractRecv.Hash = contractRecv.ComputeHash()

	// InsertAccountBlock is a no-op (P7-04): zero notifications before InsertDetailedMomentum.
	srv.Subscriptions().InsertAccountBlock(types.StakeContract, contractRecv)
	if pe, err := readPush(60 * time.Millisecond); err == nil {
		t.Fatalf("InsertAccountBlock must not emit uncommitted notification, got %+v", pe)
	}

	srv.Subscriptions().InsertDetailedMomentum(&nom.DetailedMomentum{
		Momentum:      m3.Momentum,
		AccountBlocks: []*nom.AccountBlock{contractRecv},
	})

	gotDesc := make(map[string][]rpc.SubAccountBlockEvent)
	for i := 0; i < 2; i++ {
		pb, err := readPushBatch(2 * time.Second)
		if err != nil {
			t.Fatalf("expected 2 batched descendant notifications, failed at %d: %v", i, err)
		}
		gotDesc[pb.sub] = pb.events
	}
	// allAccountBlocks receives BOTH contractRecv and contractSend in ONE batched event!
	if len(gotDesc[subAll]) != 2 || gotDesc[subAll][0].Hash != contractRecv.Hash.String() || gotDesc[subAll][1].Hash != contractSend.Hash.String() {
		t.Fatalf("allAccountBlocks batched events mismatch: %+v", gotDesc[subAll])
	}
	evs := gotDesc[subAliceUnrecv]
	if len(evs) != 1 || evs[0].Hash != contractSend.Hash.String() ||
		evs[0].BlockType != nom.BlockTypeContractSend ||
		evs[0].Address != types.StakeContract.String() ||
		evs[0].ToAddress != alice.addr.String() {
		t.Fatalf("ContractSend descendant mismatch on %s: %+v", subAliceUnrecv, evs)
	}
	if pe, err := readPush(60 * time.Millisecond); err == nil {
		t.Fatalf("unexpected extra notification after ContractSend descendant: %+v", pe)
	}
}

func TestWebSocketOriginHardeningAndReadPongDeadlines(t *testing.T) {
	env := newRPCTestEnv(t, nil, nil)
	defer env.close()

	// 1. Default WSOrigins (empty, P7-26): allows ONLY empty Origin, http://localhost[:port],
	//    and http://<os.Hostname()>[:port]; rejects https://localhost, 127.0.0.1, [::1], and external!
	cfgDefault := rpc.DefaultConfig()
	cfgDefault.EnableHTTP = false
	cfgDefault.WSPort = 0
	srvDefault := rpc.NewServer(cfgDefault, env.backend)
	if err := srvDefault.Start(context.Background()); err != nil {
		t.Fatalf("srvDefault.Start: %v", err)
	}
	defer func() { _ = srvDefault.Stop() }()
	addrDef := srvDefault.WSServer().Addr()

	okOrigins := []string{
		"",
		"http://localhost",
		"http://localhost:5173",
		"http://LOCALHOST:3000",
	}
	for _, okOrigin := range okOrigins {
		c, status, err := dialTestWS(addrDef, okOrigin)
		if err != nil || status != http.StatusSwitchingProtocols {
			t.Fatalf("default WSOrigins rejected valid origin %q: status=%d err=%v", okOrigin, status, err)
		}
		c.close()
	}

	for _, badOrigin := range []string{
		"https://LOCALHOST:8443",
		"https://localhost",
		"http://127.0.0.1",
		"http://127.0.0.1:3000",
		"http://[::1]",
		"https://[::1]:9443",
		"https://evil.example",
		"http://localhost.evil.example",
		"http://127.0.0.2:8080",
		"ws://localhost:8080",
		"null",
	} {
		_, status, err := dialTestWS(addrDef, badOrigin)
		if err != nil || status != http.StatusForbidden {
			t.Fatalf("default WSOrigins allowed untrusted origin %q: status=%d err=%v", badOrigin, status, err)
		}
	}

	// 2. WSOrigins: ["*"]: allows external origins.
	cfgStar := rpc.DefaultConfig()
	cfgStar.EnableHTTP = false
	cfgStar.WSPort = 0
	cfgStar.WSOrigins = []string{"*"}
	srvStar := rpc.NewServer(cfgStar, env.backend)
	if err := srvStar.Start(context.Background()); err != nil {
		t.Fatalf("srvStar.Start: %v", err)
	}
	defer func() { _ = srvStar.Stop() }()
	cStar, status, err := dialTestWS(srvStar.WSServer().Addr(), "https://evil.example")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("WSOrigins=[\"*\"] rejected external origin: status=%d err=%v", status, err)
	}
	cStar.close()

	// 3. WSOrigins: ["none"]: absent Origin header (non-browser SDK/CLI) is ALWAYS
	//    accepted (P7-43), while present-but-empty Origin: and all other explicit
	//    Origin values are rejected with 403!
	cfgNone := rpc.DefaultConfig()
	cfgNone.EnableHTTP = false
	cfgNone.WSPort = 0
	cfgNone.WSOrigins = []string{"none"}
	srvNone := rpc.NewServer(cfgNone, env.backend)
	if err := srvNone.Start(context.Background()); err != nil {
		t.Fatalf("srvNone.Start: %v", err)
	}
	defer func() { _ = srvNone.Stop() }()
	cNoOrig, status, err := dialTestWSWithHeader(srvNone.WSServer().Addr(), false, "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("WSOrigins=[\"none\"] rejected absent Origin header: status=%d err=%v", status, err)
	}
	cNoOrig.close()
	for _, blocked := range []string{"", "http://localhost:3000", "http://127.0.0.1", "none"} {
		_, status, err := dialTestWSWithHeader(srvNone.WSServer().Addr(), true, blocked)
		if err != nil || status != http.StatusForbidden {
			t.Fatalf("WSOrigins=[\"none\"] allowed present origin %q: status=%d err=%v", blocked, status, err)
		}
	}

	// 4. Rolling Read/Pong Deadline + Mid-Frame Completion Deadline:
	cfgFast := rpc.DefaultConfig()
	cfgFast.EnableHTTP = false
	cfgFast.WSPort = 0
	cfgFast.WSPingInterval = 30 * time.Millisecond
	srvFast := rpc.NewServer(cfgFast, env.backend)
	if err := srvFast.Start(context.Background()); err != nil {
		t.Fatalf("srvFast.Start: %v", err)
	}
	defer func() { _ = srvFast.Stop() }()

	// (a) Responsive client answering server pings with wsOpPong stays alive past 5 ping intervals!
	cLive, status, err := dialTestWS(srvFast.WSServer().Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dial cLive: status=%d err=%v", status, err)
	}
	defer cLive.close()
	deadline := time.Now().Add(160 * time.Millisecond)
	for time.Now().Before(deadline) {
		op, body, rErr := cLive.readServerFrame(100 * time.Millisecond)
		if rErr != nil {
			t.Fatalf("live pong client closed prematurely: %v", rErr)
		}
		if op == 0x9 {
			if wErr := cLive.writeMaskedFrame(0xA, true, body); wErr != nil {
				t.Fatalf("write pong: %v", wErr)
			}
		}
	}

	// (b) Stalled client ignoring pings is disconnected cleanly by rolling read deadline!
	cStalled, status, err := dialTestWS(srvFast.WSServer().Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dial cStalled: status=%d err=%v", status, err)
	}
	defer cStalled.close()
	waitClosed := time.Now().Add(1 * time.Second)
	for srvFast.WSServer().ActiveConnections() > 1 && time.Now().Before(waitClosed) {
		// Keep cLive alive while cStalled ignores everything.
		if op, body, rErr := cLive.readServerFrame(40 * time.Millisecond); rErr == nil && op == 0x9 {
			_ = cLive.writeMaskedFrame(0xA, true, body)
		}
	}
	if srvFast.WSServer().ActiveConnections() != 1 {
		t.Fatalf("stalled WS client was not reaped by rolling read deadline; active=%d",
			srvFast.WSServer().ActiveConnections())
	}
	cLive.close()

	// (c) Mid-frame body completion deadline reaps a client stalling after sending a 14-byte header!
	cfgBody := rpc.DefaultConfig()
	cfgBody.EnableHTTP = false
	cfgBody.WSPort = 0
	cfgBody.WSPingInterval = 10 * time.Second
	cfgBody.WSFrameReadTimeout = 40 * time.Millisecond
	srvBody := rpc.NewServer(cfgBody, env.backend)
	if err := srvBody.Start(context.Background()); err != nil {
		t.Fatalf("srvBody.Start: %v", err)
	}
	defer func() { _ = srvBody.Stop() }()

	cHalf, status, err := dialTestWS(srvBody.WSServer().Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dial cHalf: status=%d err=%v", status, err)
	}
	defer cHalf.close()
	var halfHdr [14]byte
	halfHdr[0] = 0x81
	halfHdr[1] = 0x80 | 127
	binary.BigEndian.PutUint64(halfHdr[2:10], uint64(rpc.MaxWSFrameSize))
	_, _ = cHalf.conn.Write(halfHdr[:])

	waitBody := time.Now().Add(1 * time.Second)
	for srvBody.WSServer().ActiveConnections() > 0 && time.Now().Before(waitBody) {
		time.Sleep(10 * time.Millisecond)
	}
	if srvBody.WSServer().ActiveConnections() != 0 {
		t.Fatalf("mid-frame stalled WS client was not reaped by frame-body deadline")
	}
}

func TestHTTPCrossOriginCSRFGuardAndBatchContextCancellation(t *testing.T) {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterModule("test")
	disp.RegisterMethod("test.ping", func(_ context.Context, _ json.RawMessage) (any, error) {
		return "pong", nil
	})

	cfg := rpc.DefaultConfig()
	cfg.HTTPVirtualHosts = []string{"localhost"}
	cfg.HTTPCors = []string{"https://trusted.znn"}
	httpSrv := rpc.NewHTTPServer(cfg, disp)
	h := httpSrv.Handler()

	bodyJSON := `{"jsonrpc":"2.0","id":1,"method":"test.ping"}`

	// 1. Strict Content-Type: application/json required on all POSTs (P7-18)!
	for _, ct := range []string{"", "text/plain", "text/plain; charset=utf-8", "application/x-www-form-urlencoded", "multipart/form-data; boundary=abc"} {
		for _, orig := range []string{"", "https://evil.example", "https://trusted.znn"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(bodyJSON))
			req.Host = "localhost"
			if orig != "" {
				req.Header.Set("Origin", orig)
			}
			if ct != "" {
				req.Header.Set("Content-Type", ct)
			}
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("POST (Origin=%q, Content-Type=%q) returned %d, want 415", orig, ct, rec.Code)
			}
		}
	}

	// 2. application/json (with or without charset parameter) succeeds -> 200 OK!
	for _, ct := range []string{"application/json", "application/json; charset=utf-8"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(bodyJSON))
		req.Host = "localhost"
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Content-Type", ct)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST with Content-Type=%q returned %d, want 200", ct, rec.Code)
		}
	}

	// 4. Batch loop checks ctx.Err() at the top of each iteration and aborts remaining calls promptly!
	ctx, cancel := context.WithCancel(context.Background())
	var executed atomic.Int64
	disp.RegisterMethod("test.step", func(_ context.Context, _ json.RawMessage) (any, error) {
		if executed.Add(1) == 2 {
			cancel()
		}
		return "ok", nil
	})
	var batchReqs []map[string]any
	for i := 0; i < 10; i++ {
		batchReqs = append(batchReqs, map[string]any{
			"jsonrpc": "2.0",
			"id":      i + 1,
			"method":  "test.step",
		})
	}
	rawBatch, _ := json.Marshal(batchReqs)
	respBytes, hasResp := disp.HandlePayload(ctx, rawBatch)
	if !hasResp {
		t.Fatalf("expected partial batch response before cancellation")
	}
	if got := executed.Load(); got != 2 {
		t.Fatalf("batch executed %d calls after cancellation at call 2, want 2", got)
	}
	var partial []map[string]any
	if err := json.Unmarshal(respBytes, &partial); err != nil || len(partial) != 2 {
		t.Fatalf("expected 2 valid JSON-RPC responses, got (%s, %v)", respBytes, err)
	}
}

// -----------------------------------------------------------------------------
// LUP-205 (#67): server-wide MaxConcurrentWSRequests gate across WS connections
// -----------------------------------------------------------------------------

func startWSGlobalGateServer(t *testing.T, disp *rpc.Dispatcher, maxConcurrent int) *rpc.WSServer {
	t.Helper()
	return startWSGlobalGateServerWithLogger(t, disp, maxConcurrent, nil)
}

func startWSGlobalGateServerWithLogger(t *testing.T, disp *rpc.Dispatcher, maxConcurrent int, logger common.Logger) *rpc.WSServer {
	t.Helper()
	cfg := rpc.DefaultConfig()
	cfg.EnableHTTP = false
	cfg.WSPort = 0
	cfg.MaxWSConnectionsPerIP = 0
	cfg.MaxConcurrentWSRequests = maxConcurrent
	cfg.Logger = logger
	srv := rpc.NewWSServer(cfg, disp, rpc.NewSubscriptionManager(rpc.DefaultMaxSubsPerConn, rpc.DefaultMaxSubsGlobal))
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("WSServer.Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	if got := rpc.WSGlobalCallCap(srv); got != maxConcurrent {
		t.Fatalf("WSGlobalCallCap = %d, want %d", got, maxConcurrent)
	}
	return srv
}

func dialWSGlobalGate(t *testing.T, srv *rpc.WSServer) *testWSClient {
	t.Helper()
	c, status, err := dialTestWS(srv.Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dial WS: status=%d err=%v", status, err)
	}
	t.Cleanup(c.close)
	return c
}

func sendWSText(t *testing.T, c *testWSClient, payload string) {
	t.Helper()
	if err := c.writeMaskedFrame(0x1, true, []byte(payload)); err != nil {
		t.Fatalf("write WS frame %s: %v", payload, err)
	}
}

// readWSText returns the next text frame, skipping control frames.
func readWSText(t *testing.T, c *testWSClient) []byte {
	t.Helper()
	for {
		op, data, err := c.readServerFrame(5 * time.Second)
		if err != nil {
			t.Fatalf("read WS frame: %v", err)
		}
		if op == 0x1 {
			return data
		}
	}
}

func expectWSOverload(t *testing.T, raw []byte, wantID string) {
	t.Helper()
	expectWSError(t, raw, rpc.ErrCodeLimitExceeded, wantID)
}

// expectWSError asserts raw is a single JSON-RPC error with code and id.
func expectWSError(t *testing.T, raw []byte, code int, wantID string) {
	t.Helper()
	var resp rpc.RPCResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	if resp.Error == nil || resp.Error.Code != code || string(resp.ID) != wantID {
		t.Fatalf("response = %s, want error %d with id %s", raw, code, wantID)
	}
}

// expectWSBatchErrors asserts raw is a batch reply holding exactly one error
// with code per wanted id, in order.
func expectWSBatchErrors(t *testing.T, raw []byte, code int, wantIDs ...string) {
	t.Helper()
	var batch []rpc.RPCResponse
	if err := json.Unmarshal(raw, &batch); err != nil || len(batch) != len(wantIDs) {
		t.Fatalf("batch reply = %s (err=%v), want %d errors %d", raw, err, len(wantIDs), code)
	}
	for i, wantID := range wantIDs {
		if batch[i].Error == nil || batch[i].Error.Code != code || string(batch[i].ID) != wantID {
			t.Fatalf("batch reply[%d] = %s, want error %d with id %s", i, raw, code, wantID)
		}
	}
}

// countWSCallGoroutines counts goroutines inside (*wsConn).runCall, i.e. live
// WS call workers, in a full goroutine dump.
func countWSCallGoroutines() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	return bytes.Count(buf, []byte("rpc.(*wsConn).runCall("))
}

func expectWSResult(t *testing.T, raw []byte, wantID, wantResult string) {
	t.Helper()
	var resp rpc.RPCResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	if resp.Error != nil || string(resp.ID) != wantID || resp.Result != wantResult {
		t.Fatalf("response = %s, want id %s result %q", raw, wantID, wantResult)
	}
}

func waitWSGlobalCallsInFlight(t *testing.T, srv *rpc.WSServer, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := rpc.WSGlobalCallsInFlight(srv)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("WSGlobalCallsInFlight = %d, want %d", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitStarted(t *testing.T, started <-chan struct{}, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for blocked WS call %d/%d", i+1, n)
		}
	}
}

// newWSGlobalGateDispatcher registers test.block (holds its call until a token
// arrives on release or the call context ends) and test.ping.
func newWSGlobalGateDispatcher(started chan<- struct{}, release <-chan struct{}) *rpc.Dispatcher {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterMethod("test.block", func(ctx context.Context, _ json.RawMessage) (any, error) {
		started <- struct{}{}
		select {
		case <-release:
			return "done", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	disp.RegisterMethod("test.ping", func(context.Context, json.RawMessage) (any, error) {
		return "pong", nil
	})
	return disp
}

// TestWSGlobalConcurrencyCapAcrossConnections verifies LUP-205: in-flight WS
// calls are capped across all connections by MaxConcurrentWSRequests, and a
// call refused by that cap gets -32005 with its own id (singles and batches)
// even when its own connection has free per-connection slots.
func TestWSGlobalConcurrencyCapAcrossConnections(t *testing.T) {
	// Registered before the server starts, so cleanup stops the server first.
	t.Cleanup(rpc.SetWSCallBackpressureTimeout(100 * time.Millisecond))

	if rpc.DefaultMaxConcurrentWSRequests != 256 || rpc.DefaultConfig().MaxConcurrentWSRequests != rpc.DefaultMaxConcurrentWSRequests {
		t.Fatalf("default MaxConcurrentWSRequests = (%d, %d), want 256",
			rpc.DefaultMaxConcurrentWSRequests, rpc.DefaultConfig().MaxConcurrentWSRequests)
	}
	for _, v := range []int{0, -1} {
		cfg := rpc.DefaultConfig()
		cfg.MaxConcurrentWSRequests = v
		if got := rpc.WSGlobalCallCap(rpc.NewWSServer(cfg, rpc.NewDispatcher(0, 0), nil)); got != rpc.DefaultMaxConcurrentWSRequests {
			t.Fatalf("MaxConcurrentWSRequests=%d -> cap %d, want default %d", v, got, rpc.DefaultMaxConcurrentWSRequests)
		}
	}

	const globalCap = 3
	started := make(chan struct{}, 16)
	release := make(chan struct{}, 16)
	srv := startWSGlobalGateServer(t, newWSGlobalGateDispatcher(started, release), globalCap)

	holders := make([]*testWSClient, globalCap)
	for i := range holders {
		holders[i] = dialWSGlobalGate(t, srv)
		sendWSText(t, holders[i], fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"test.block"}`, i+1))
	}
	waitStarted(t, started, globalCap)
	if got := rpc.WSGlobalCallsInFlight(srv); got != globalCap {
		t.Fatalf("WSGlobalCallsInFlight = %d, want %d", got, globalCap)
	}
	if got := countWSCallGoroutines(); got != globalCap {
		t.Fatalf("live WS call goroutines = %d, want %d blocked holders", got, globalCap)
	}

	// A holder has 63 free per-connection slots, but the global cap still refuses it.
	sendWSText(t, holders[0], `{"jsonrpc":"2.0","id":10,"method":"test.ping"}`)
	expectWSOverload(t, readWSText(t, holders[0]), "10")

	// A fresh connection: string id, notification (no reply), and a batch.
	other := dialWSGlobalGate(t, srv)
	sendWSText(t, other, `{"jsonrpc":"2.0","id":"c4-str","method":"test.ping"}`)
	expectWSOverload(t, readWSText(t, other), `"c4-str"`)
	sendWSText(t, other, `{"jsonrpc":"2.0","method":"test.ping"}`)
	sendWSText(t, other, `[{"jsonrpc":"2.0","id":41,"method":"test.ping"},{"jsonrpc":"2.0","method":"test.ping"},{"jsonrpc":"2.0","id":"b-42","method":"test.ping"}]`)
	rawBatch := readWSText(t, other) // the notification produced no frame
	var batch []rpc.RPCResponse
	if err := json.Unmarshal(rawBatch, &batch); err != nil || len(batch) != 2 {
		t.Fatalf("batch overload = %s (err=%v), want 2 errors skipping the notification", rawBatch, err)
	}
	for i, wantID := range []string{"41", `"b-42"`} {
		if batch[i].Error == nil || batch[i].Error.Code != rpc.ErrCodeLimitExceeded || string(batch[i].ID) != wantID {
			t.Fatalf("batch overload[%d] = %s, want -32005 id %s", i, rawBatch, wantID)
		}
	}
	if got := rpc.WSGlobalCallsInFlight(srv); got != globalCap {
		t.Fatalf("rejected calls changed WSGlobalCallsInFlight to %d, want %d", got, globalCap)
	}

	// Freeing one global slot admits the next call on any connection.
	release <- struct{}{}
	waitWSGlobalCallsInFlight(t, srv, globalCap-1)
	sendWSText(t, other, `{"jsonrpc":"2.0","id":43,"method":"test.ping"}`)
	expectWSResult(t, readWSText(t, other), "43", "pong")

	for i := 1; i < globalCap; i++ {
		release <- struct{}{}
	}
	for i, c := range holders {
		expectWSResult(t, readWSText(t, c), fmt.Sprint(i+1), "done")
	}
	waitWSGlobalCallsInFlight(t, srv, 0)
}

// TestWSGlobalConcurrencyCapReleasesSlotsOnTimeoutDisconnectAndShutdown
// verifies that no per-connection or global slot leaks when a call times out
// on the global gate, when a client holding a global slot disconnects, or when
// the server stops with a call in flight.
func TestWSGlobalConcurrencyCapReleasesSlotsOnTimeoutDisconnectAndShutdown(t *testing.T) {
	// Registered before the server starts, so cleanup stops the server first.
	t.Cleanup(rpc.SetWSCallBackpressureTimeout(20 * time.Millisecond))

	started := make(chan struct{}, 16)
	release := make(chan struct{}, 16)
	srv := startWSGlobalGateServer(t, newWSGlobalGateDispatcher(started, release), 1)

	holder := dialWSGlobalGate(t, srv)
	sendWSText(t, holder, `{"jsonrpc":"2.0","id":1,"method":"test.block"}`)
	waitStarted(t, started, 1)

	// Timeout path: more global-gate rejections than one connection has
	// per-connection slots. A leaked per-connection slot per rejection would
	// leave the victim connection unable to run any call afterwards.
	victim := dialWSGlobalGate(t, srv)
	rejections := rpc.MaxWSCallsPerConn + 8
	for i := 0; i < rejections; i++ {
		sendWSText(t, victim, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"test.ping"}`, 1000+i))
	}
	for i := 0; i < rejections; i++ {
		expectWSOverload(t, readWSText(t, victim), fmt.Sprint(1000+i))
	}
	if got := rpc.WSGlobalCallsInFlight(srv); got != 1 {
		t.Fatalf("WSGlobalCallsInFlight after rejections = %d, want 1", got)
	}
	release <- struct{}{}
	expectWSResult(t, readWSText(t, holder), "1", "done")
	waitWSGlobalCallsInFlight(t, srv, 0)
	sendWSText(t, victim, `{"jsonrpc":"2.0","id":2000,"method":"test.ping"}`)
	expectWSResult(t, readWSText(t, victim), "2000", "pong")

	// Disconnect path: the client holding the only global slot goes away.
	dropper := dialWSGlobalGate(t, srv)
	sendWSText(t, dropper, `{"jsonrpc":"2.0","id":3,"method":"test.block"}`)
	waitStarted(t, started, 1)
	if got := rpc.WSGlobalCallsInFlight(srv); got != 1 {
		t.Fatalf("WSGlobalCallsInFlight with dropper call = %d, want 1", got)
	}
	dropper.close()
	waitWSGlobalCallsInFlight(t, srv, 0)
	sendWSText(t, victim, `{"jsonrpc":"2.0","id":2001,"method":"test.ping"}`)
	expectWSResult(t, readWSText(t, victim), "2001", "pong")

	// Shutdown path: Stop cancels the in-flight call and returns its slot.
	sendWSText(t, holder, `{"jsonrpc":"2.0","id":4,"method":"test.block"}`)
	waitStarted(t, started, 1)
	if err := srv.Stop(); err != nil {
		t.Fatalf("WSServer.Stop: %v", err)
	}
	if got := rpc.WSGlobalCallsInFlight(srv); got != 0 {
		t.Fatalf("WSGlobalCallsInFlight after Stop = %d, want 0", got)
	}
}

// TestWSSlowReadersDoNotStarveGlobalCallSlots verifies the LUP-205 slow-reader
// fix. Several clients pipeline large-response calls and never read, so their
// reply queues fill. Each such connection must then wait for reply room in its
// read loop, before admission, instead of parking up to 64 call goroutines
// behind its full queue: live call goroutines across all connections stay
// within MaxConcurrentWSRequests, the stalled connections hold no call slot or
// call goroutine, another client is served without -32005 while they stay
// open, and each of them resumes as soon as its client reads.
func TestWSSlowReadersDoNotStarveGlobalCallSlots(t *testing.T) {
	const (
		globalCap     = 8
		slowConns     = 4
		callsPerConn  = 2048
		responseBytes = 16 * 1024
	)
	// Keep the stalled connections open for the whole test: the liveness
	// checks below must not race the default 10s write deadline. Registered
	// before the server starts, so cleanup stops the server first.
	t.Cleanup(rpc.SetWSWriteTimeout(2 * time.Minute))

	bigResult := strings.Repeat("z", responseBytes)
	var handled [slowConns]atomic.Int64
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	for i := 0; i < slowConns; i++ {
		n := &handled[i]
		disp.RegisterMethod(fmt.Sprintf("test.big%d", i), func(context.Context, json.RawMessage) (any, error) {
			n.Add(1)
			return bigResult, nil
		})
	}
	disp.RegisterMethod("test.ping", func(context.Context, json.RawMessage) (any, error) {
		return "pong", nil
	})
	srv := startWSGlobalGateServer(t, disp, globalCap)
	baseGoroutines := runtime.NumGoroutine()

	var writers sync.WaitGroup
	slow := make([]*testWSClient, slowConns)
	for i := range slow {
		slow[i] = dialWSGlobalGate(t, srv)
		if tc, ok := slow[i].conn.(*net.TCPConn); ok {
			// Keep kernel buffering (and test memory) small while staying at
			// or above Linux loopback's MSS (64 KiB): a 4 KiB SO_RCVBUF on
			// Linux triggers Silly Window Syndrome / 40 ms delayed-ACK stalls
			// while draining 16 KiB replies from an auto-tuned loopback send
			// buffer, causing the resume check below to exceed its deadline.
			_ = tc.SetReadBuffer(64 * 1024)
		}
		writers.Add(1)
		go func(c *testWSClient, method string) {
			defer writers.Done()
			_ = c.conn.SetWriteDeadline(time.Now().Add(time.Minute))
			for id := 1; id <= callsPerConn; id++ {
				req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q}`, id, method)
				if err := c.writeMaskedFrame(0x1, true, []byte(req)); err != nil {
					return // the test closed the conn
				}
			}
		}(slow[i], fmt.Sprintf("test.big%d", i))
	}
	defer func() {
		for _, c := range slow {
			c.close()
		}
		writers.Wait()
	}()

	// Wait until every slow connection stops making progress for well over
	// the backpressure window, sampling live call goroutines on every poll.
	var last [slowConns]int64
	maxCallGoroutines := 0
	stableSince := time.Now()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if n := countWSCallGoroutines(); n > maxCallGoroutines {
			maxCallGoroutines = n
		}
		changed := false
		for i := range last {
			if n := handled[i].Load(); n != last[i] {
				last[i], changed = n, true
			}
		}
		if changed {
			stableSince = time.Now()
		} else if time.Since(stableSince) > 1500*time.Millisecond {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slow connections never stalled: handled=%v", last)
		}
		time.Sleep(20 * time.Millisecond)
	}
	extraGoroutines := runtime.NumGoroutine() - baseGoroutines
	t.Logf("slow connections stalled after handling %v calls; peak live call goroutines %d; %d extra goroutines",
		last, maxCallGoroutines, extraGoroutines)
	for i, n := range last {
		if n >= callsPerConn {
			t.Fatalf("slow conn %d handled all %d calls; its reply queue never filled", i, n)
		}
		if n < int64(rpc.WSOutboundQueueCap) {
			t.Fatalf("slow conn %d stalled after %d calls, before its %d-reply queue filled", i, n, rpc.WSOutboundQueueCap)
		}
	}

	// (a) Live call goroutines never exceeded the global cap, and a stalled
	// connection parks none at all: it waits for reply room in its read loop.
	if maxCallGoroutines > globalCap {
		t.Fatalf("peak live WS call goroutines = %d, want <= MaxConcurrentWSRequests (%d)", maxCallGoroutines, globalCap)
	}
	if n := countWSCallGoroutines(); n != 0 {
		t.Fatalf("stalled slow connections hold %d live call goroutines, want 0", n)
	}
	if limit := 4 * slowConns; extraGoroutines > limit {
		t.Fatalf("%d extra goroutines with %d stalled connections, want <= %d (read loop, writer and client writer each), not up to %d parked workers each",
			extraGoroutines, slowConns, limit, rpc.MaxWSCallsPerConn)
	}
	if got := rpc.WSGlobalCallsInFlight(srv); got != 0 {
		t.Fatalf("WSGlobalCallsInFlight with stalled slow readers = %d, want 0", got)
	}
	// (b) The slow connections are open, not reaped by write deadlines.
	if got := srv.ActiveConnections(); got != slowConns {
		t.Fatalf("ActiveConnections with stalled slow readers = %d, want %d", got, slowConns)
	}

	// Another client gets through, for more calls than the global cap.
	fast := dialWSGlobalGate(t, srv)
	for i := 0; i < 2*globalCap; i++ {
		sendWSText(t, fast, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"test.ping"}`, 9000+i))
	}
	seen := make(map[string]bool, 2*globalCap)
	for i := 0; i < 2*globalCap; i++ {
		raw := readWSText(t, fast)
		var resp rpc.RPCResponse
		if err := json.Unmarshal(raw, &resp); err != nil || resp.Error != nil || resp.Result != "pong" {
			t.Fatalf("fast client call %d starved by slow readers: %s (err=%v)", i, raw, err)
		}
		seen[string(resp.ID)] = true
	}
	if len(seen) != 2*globalCap {
		t.Fatalf("fast client got %d distinct responses, want %d", len(seen), 2*globalCap)
	}

	// The slow connections stayed open, and stalled, while it was served.
	if got := srv.ActiveConnections(); got != slowConns+1 {
		t.Fatalf("ActiveConnections after the fast client's calls = %d, want %d", got, slowConns+1)
	}
	for i := range handled {
		if n := handled[i].Load(); n != last[i] {
			t.Fatalf("slow conn %d went from %d to %d calls while its client was not reading", i, last[i], n)
		}
	}

	// Each slow connection is live, not wedged: once its client reads, its
	// queued replies arrive intact and its read loop admits calls again.
	for i, c := range slow {
		resumeBy := time.Now().Add(10 * time.Second)
		for handled[i].Load() <= last[i] {
			if time.Now().After(resumeBy) {
				t.Fatalf("slow conn %d did not resume after its client started reading", i)
			}
			raw := readWSText(t, c)
			var resp rpc.RPCResponse
			if err := json.Unmarshal(raw, &resp); err != nil || resp.Error != nil || resp.Result != bigResult {
				t.Fatalf("slow conn %d reply while resuming = %.120s (err=%v)", i, raw, err)
			}
		}
	}
}

// TestWSOverloadRepliesFollowDispatchClassification verifies that a payload
// refused for overload is answered exactly as normal dispatch would classify
// it: incoming response envelopes and notifications stay silent, an "id":null
// call gets -32005 with id null, empty and over-limit batches get -32600, and
// a valid batch gets -32005 per call that expects a reply.
func TestWSOverloadRepliesFollowDispatchClassification(t *testing.T) {
	// Registered before the server starts, so cleanup stops the server first.
	t.Cleanup(rpc.SetWSCallBackpressureTimeout(20 * time.Millisecond))

	started := make(chan struct{}, 4)
	release := make(chan struct{}, 4)
	srv := startWSGlobalGateServer(t, newWSGlobalGateDispatcher(started, release), 1)
	holder := dialWSGlobalGate(t, srv)
	sendWSText(t, holder, `{"jsonrpc":"2.0","id":1,"method":"test.block"}`)
	waitStarted(t, started, 1)

	// Replies are queued in read order, so each expected frame also proves
	// that the payloads sent before it produced none.
	c := dialWSGlobalGate(t, srv)
	sendWSText(t, c, `{"jsonrpc":"2.0","id":1,"result":"ok"}`)
	sendWSText(t, c, `{"jsonrpc":"2.0","id":2,"error":{"code":-1,"message":"x"}}`)
	sendWSText(t, c, `{"jsonrpc":"2.0","method":"test.ping"}`)
	sendWSText(t, c, `{"jsonrpc":"2.0","id":null,"method":"test.ping"}`)
	expectWSOverload(t, readWSText(t, c), "null")

	sendWSText(t, c, `[]`)
	expectWSError(t, readWSText(t, c), rpc.ErrCodeInvalidRequest, "null")
	call := `{"jsonrpc":"2.0","id":1,"method":"test.ping"}`
	overLimit := "[" + strings.Repeat(call+",", rpc.MaxBatchCalls) + call + "]"
	sendWSText(t, c, overLimit)
	expectWSError(t, readWSText(t, c), rpc.ErrCodeInvalidRequest, "null")
	sendWSText(t, c, `[{"jsonrpc":"2.0","id":5,"result":"ok"},{"jsonrpc":"2.0","method":"test.ping"},{"jsonrpc":"2.0","id":null,"method":"test.ping"},{"jsonrpc":"2.0","id":"b6","method":"test.ping"}]`)
	expectWSBatchErrors(t, readWSText(t, c), rpc.ErrCodeLimitExceeded, "null", `"b6"`)
	sendWSText(t, c, `[{"jsonrpc":"2.0","id":7,"result":"ok"},{"jsonrpc":"2.0","method":"test.ping"}]`)
	sendWSText(t, c, `{"jsonrpc":"2.0","id":8,"method":"test.ping"}`)
	expectWSOverload(t, readWSText(t, c), "8")

	if got := rpc.WSGlobalCallsInFlight(srv); got != 1 {
		t.Fatalf("overload replies changed WSGlobalCallsInFlight to %d, want 1", got)
	}
	release <- struct{}{}
	expectWSResult(t, readWSText(t, holder), "1", "done")
	waitWSGlobalCallsInFlight(t, srv, 0)

	// Normal dispatch classifies the same envelopes the same way.
	sendWSText(t, c, `{"jsonrpc":"2.0","id":1,"result":"ok"}`)
	sendWSText(t, c, `{"jsonrpc":"2.0","method":"test.ping"}`)
	sendWSText(t, c, `{"jsonrpc":"2.0","id":null,"method":"test.ping"}`)
	expectWSResult(t, readWSText(t, c), "null", "pong")
}

// -----------------------------------------------------------------------------
// Handler panics: recovered per call with -32000, as upstream go-zenon does
// (rpc/server/service.go callback.call, json.go errorMessage)
// -----------------------------------------------------------------------------

// handlerCrashedReply is the exact reply upstream go-zenon gives a call whose
// handler panicked.
func handlerCrashedReply(id string) string {
	return `{"jsonrpc":"2.0","id":` + id + `,"error":{"code":-32000,"message":"method handler crashed"}}`
}

// crashingRPCHandler is a named handler so a logged stack can be checked for it.
func crashingRPCHandler(context.Context, json.RawMessage) (any, error) {
	panic("handler panic")
}

// crashingResult is a handler result whose JSON encoding panics, i.e. a panic
// in dispatch outside any handler.
type crashingResult struct{}

func (crashingResult) MarshalJSON() ([]byte, error) { panic("encode panic") }

// newHandlerPanicDispatcher returns a dispatcher that logs to logger and
// serves test.before / test.after / test.ping (results "before", "after",
// "pong"; every run is counted in ran), test.panic (crashingRPCHandler) and
// test.badresult (a crashingResult).
func newHandlerPanicDispatcher(logger common.Logger) (disp *rpc.Dispatcher, ran *atomic.Int64) {
	disp = rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.SetLogger(logger)
	ran = new(atomic.Int64)
	for method, result := range map[string]string{"test.before": "before", "test.after": "after", "test.ping": "pong"} {
		disp.RegisterMethod(method, func(context.Context, json.RawMessage) (any, error) {
			ran.Add(1)
			return result, nil
		})
	}
	disp.RegisterMethod("test.panic", crashingRPCHandler)
	disp.RegisterMethod("test.badresult", func(context.Context, json.RawMessage) (any, error) {
		return crashingResult{}, nil
	})
	return disp, ran
}

// handlerPanicCases are payloads with a panicking handler, the exact reply
// each must get ("" for none), how many sibling handlers must still run and
// how many panics must be logged.
var handlerPanicCases = []struct {
	name       string
	payload    string
	wantReply  string
	wantRan    int64
	wantPanics int
}{
	{
		name:       "single call",
		payload:    `{"jsonrpc":"2.0","id":1,"method":"test.panic"}`,
		wantReply:  handlerCrashedReply("1"),
		wantPanics: 1,
	},
	{
		name:       "single call with string id and params",
		payload:    `{"jsonrpc":"2.0","id":"a","method":"test.panic","params":[1,2]}`,
		wantReply:  handlerCrashedReply(`"a"`),
		wantPanics: 1,
	},
	{
		name:       "single call with null id",
		payload:    `{"jsonrpc":"2.0","id":null,"method":"test.panic"}`,
		wantReply:  handlerCrashedReply("null"),
		wantPanics: 1,
	},
	{
		name:       "notification",
		payload:    `{"jsonrpc":"2.0","method":"test.panic"}`,
		wantPanics: 1,
	},
	{
		name: "batch before, panic, after",
		payload: `[{"jsonrpc":"2.0","id":1,"method":"test.before"},` +
			`{"jsonrpc":"2.0","id":2,"method":"test.panic"},` +
			`{"jsonrpc":"2.0","id":3,"method":"test.after"}]`,
		wantReply: `[{"jsonrpc":"2.0","id":1,"result":"before"},` +
			handlerCrashedReply("2") + `,` +
			`{"jsonrpc":"2.0","id":3,"result":"after"}]`,
		wantRan:    2,
		wantPanics: 1,
	},
	{
		name: "batch with panicking first and last calls",
		payload: `[{"jsonrpc":"2.0","id":1,"method":"test.panic"},` +
			`{"jsonrpc":"2.0","id":2,"method":"test.ping"},` +
			`{"jsonrpc":"2.0","id":3,"method":"test.panic"}]`,
		wantReply: `[` + handlerCrashedReply("1") + `,` +
			`{"jsonrpc":"2.0","id":2,"result":"pong"},` +
			handlerCrashedReply("3") + `]`,
		wantRan:    1,
		wantPanics: 2,
	},
	{
		name: "batch with a panicking notification between calls",
		payload: `[{"jsonrpc":"2.0","id":1,"method":"test.before"},` +
			`{"jsonrpc":"2.0","method":"test.panic"},` +
			`{"jsonrpc":"2.0","id":3,"method":"test.after"}]`,
		wantReply: `[{"jsonrpc":"2.0","id":1,"result":"before"},` +
			`{"jsonrpc":"2.0","id":3,"result":"after"}]`,
		wantRan:    2,
		wantPanics: 1,
	},
	{
		name:       "batch of panicking notifications only",
		payload:    `[{"jsonrpc":"2.0","method":"test.panic"},{"jsonrpc":"2.0","method":"test.panic"}]`,
		wantPanics: 2,
	},
}

// expectHandlerPanicsLogged asserts logger holds exactly want records, each
// naming test.panic, the panic value and a stack that reaches the handler.
func expectHandlerPanicsLogged(t *testing.T, logger *rpc.ErrorLogRecorder, want int) {
	t.Helper()
	records := logger.Take()
	if len(records) != want {
		t.Fatalf("logged %d handler panics, want %d: %+v", len(records), want, records)
	}
	for i, rec := range records {
		if rec.Msg != "RPC method crashed" || rec.Fields["method"] != "test.panic" || rec.Fields["panic"] != "handler panic" {
			t.Fatalf("panic log[%d] = msg %q method %q panic %q, want \"RPC method crashed\" / test.panic / handler panic",
				i, rec.Msg, rec.Fields["method"], rec.Fields["panic"])
		}
		if stack := rec.Fields["stack"]; !strings.Contains(stack, "crashingRPCHandler") || !strings.Contains(stack, "goroutine ") {
			t.Fatalf("panic log[%d] stack does not reach the handler:\n%s", i, stack)
		}
	}
}

// TestHandlerPanicIsRecoveredPerCall verifies the upstream go-zenon contract
// on the dispatcher, HTTP and WS: a panicking handler fails its own call with
// -32000 "method handler crashed" and is logged with its method and stack,
// while every other call of the batch runs and keeps its normal reply.
func TestHandlerPanicIsRecoveredPerCall(t *testing.T) {
	t.Run("dispatcher", func(t *testing.T) {
		logger := new(rpc.ErrorLogRecorder)
		disp, ran := newHandlerPanicDispatcher(logger)
		for _, tc := range handlerPanicCases {
			ran.Store(0)
			raw, hasResp := disp.HandlePayload(context.Background(), []byte(tc.payload))
			if hasResp != (tc.wantReply != "") || string(raw) != tc.wantReply {
				t.Fatalf("%s: reply = (%s, %v), want %q", tc.name, raw, hasResp, tc.wantReply)
			}
			if got := ran.Load(); got != tc.wantRan {
				t.Fatalf("%s: %d sibling handlers ran, want %d", tc.name, got, tc.wantRan)
			}
			expectHandlerPanicsLogged(t, logger, tc.wantPanics)
		}
	})

	t.Run("http", func(t *testing.T) {
		logger := new(rpc.ErrorLogRecorder)
		disp, ran := newHandlerPanicDispatcher(logger)
		cfg := rpc.DefaultConfig()
		cfg.HTTPVirtualHosts = []string{"localhost"}
		h := rpc.NewHTTPServer(cfg, disp).Handler()
		for _, tc := range handlerPanicCases {
			ran.Store(0)
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.payload))
			req.Host = "localhost"
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			wantBody := tc.wantReply
			if wantBody != "" {
				wantBody += "\n"
			}
			if rec.Code != http.StatusOK || rec.Body.String() != wantBody {
				t.Fatalf("%s: HTTP %d body %q, want 200 %q", tc.name, rec.Code, rec.Body.String(), wantBody)
			}
			if got := ran.Load(); got != tc.wantRan {
				t.Fatalf("%s: %d sibling handlers ran, want %d", tc.name, got, tc.wantRan)
			}
			expectHandlerPanicsLogged(t, logger, tc.wantPanics)
		}
	})

	t.Run("ws", func(t *testing.T) {
		logger := new(rpc.ErrorLogRecorder)
		disp, ran := newHandlerPanicDispatcher(logger)
		// A global cap of one: a slot leaked by any panic stalls the next call.
		srv := startWSGlobalGateServer(t, disp, 1)
		c := dialWSGlobalGate(t, srv)
		for i, tc := range handlerPanicCases {
			ran.Store(0)
			sendWSText(t, c, tc.payload)
			// Replies are queued in read order, so the ping reply arriving
			// first proves the payload before it produced none.
			pingID := fmt.Sprint(1000 + i)
			sendWSText(t, c, `{"jsonrpc":"2.0","id":`+pingID+`,"method":"test.ping"}`)
			if tc.wantReply != "" {
				if got := string(readWSText(t, c)); got != tc.wantReply {
					t.Fatalf("%s: reply = %s, want %s", tc.name, got, tc.wantReply)
				}
			}
			expectWSResult(t, readWSText(t, c), pingID, "pong")
			if got := ran.Load(); got != tc.wantRan+1 {
				t.Fatalf("%s: %d sibling handlers ran, want %d", tc.name, got, tc.wantRan+1)
			}
			expectHandlerPanicsLogged(t, logger, tc.wantPanics)
		}

		// More panics than the connection has call slots or queued replies:
		// no call slot and no reply reservation may leak.
		for i := 0; i < rpc.WSOutboundQueueCap+rpc.MaxWSCallsPerConn; i++ {
			id := fmt.Sprint(2000 + i)
			sendWSText(t, c, `{"jsonrpc":"2.0","id":`+id+`,"method":"test.panic"}`)
			if got := string(readWSText(t, c)); got != handlerCrashedReply(id) {
				t.Fatalf("panic %d: reply = %s, want %s", i, got, handlerCrashedReply(id))
			}
			sendWSText(t, c, `{"jsonrpc":"2.0","method":"test.panic"}`)
		}
		sendWSText(t, c, `{"jsonrpc":"2.0","id":5,"method":"test.ping"}`)
		expectWSResult(t, readWSText(t, c), "5", "pong")
		waitWSGlobalCallsInFlight(t, srv, 0)
		if got := srv.ActiveConnections(); got != 1 {
			t.Fatalf("ActiveConnections after handler panics = %d, want 1", got)
		}
		expectHandlerPanicsLogged(t, logger, 2*(rpc.WSOutboundQueueCap+rpc.MaxWSCallsPerConn))
	})
}

// TestHandlerPanicValuesAndLoggerFailures covers the recovery itself: error
// and runtime-error panic values are answered like any other, a large panic
// value is logged truncated, and a missing or failing logger changes nothing
// about the reply.
func TestHandlerPanicValuesAndLoggerFailures(t *testing.T) {
	const call = `{"jsonrpc":"2.0","id":7,"method":"test.crash"}`
	huge := strings.Repeat("x", 1<<20)
	for _, tc := range []struct {
		name      string
		handler   rpc.HandlerFunc
		wantPanic string // exact logged value; "" to skip
	}{
		{"error value", func(context.Context, json.RawMessage) (any, error) { panic(fmt.Errorf("boom %d", 7)) }, "boom 7"},
		{"runtime error", func(context.Context, json.RawMessage) (any, error) {
			var m map[string]int
			//lint:ignore SA5000 intentional nil-map write to trigger runtime error panic
			m["x"] = 1
			return nil, nil
		}, "assignment to entry in nil map"},
		{"nil value", func(context.Context, json.RawMessage) (any, error) { panic(nil) }, ""},
		{"huge value", func(context.Context, json.RawMessage) (any, error) { panic(huge) }, ""},
	} {
		logger := new(rpc.ErrorLogRecorder)
		disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
		disp.SetLogger(logger)
		disp.RegisterMethod("test.crash", tc.handler)
		raw, hasResp := disp.HandlePayload(context.Background(), []byte(call))
		if !hasResp || string(raw) != handlerCrashedReply("7") {
			t.Fatalf("%s: reply = (%s, %v), want %s", tc.name, raw, hasResp, handlerCrashedReply("7"))
		}
		records := logger.Take()
		if len(records) != 1 || records[0].Fields["method"] != "test.crash" {
			t.Fatalf("%s: logged %+v, want one record for test.crash", tc.name, records)
		}
		logged := records[0].Fields["panic"]
		if tc.wantPanic != "" && !strings.Contains(logged, tc.wantPanic) {
			t.Fatalf("%s: logged panic %q, want it to contain %q", tc.name, logged, tc.wantPanic)
		}
		if len(logged) > 8<<10 {
			t.Fatalf("%s: logged a %d B panic value, want it truncated", tc.name, len(logged))
		}
	}

	// No logger, a logger that panics and a typed-nil logger: same reply.
	var typedNil *common.RingLogger
	for name, logger := range map[string]common.Logger{
		"no logger":        nil,
		"panicking logger": panickingLogger{},
		"typed-nil logger": typedNil,
	} {
		disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
		disp.SetLogger(logger)
		disp.RegisterMethod("test.crash", crashingRPCHandler)
		disp.RegisterMethod("test.ping", func(context.Context, json.RawMessage) (any, error) { return "pong", nil })
		raw, _ := disp.HandlePayload(context.Background(), []byte(`[`+call+`,{"jsonrpc":"2.0","id":8,"method":"test.ping"}]`))
		if want := `[` + handlerCrashedReply("7") + `,{"jsonrpc":"2.0","id":8,"result":"pong"}]`; string(raw) != want {
			t.Fatalf("%s: reply = %s, want %s", name, raw, want)
		}
	}
}

// panickingLogger is a common.Logger whose every method panics.
type panickingLogger struct{}

func (panickingLogger) Crit(string, ...any)       { panic("logger panic") }
func (panickingLogger) Error(string, ...any)      { panic("logger panic") }
func (panickingLogger) Warn(string, ...any)       { panic("logger panic") }
func (panickingLogger) Info(string, ...any)       { panic("logger panic") }
func (panickingLogger) Debug(string, ...any)      { panic("logger panic") }
func (panickingLogger) With(...any) common.Logger { panic("logger panic") }

// TestWSDispatchPanicOutsideHandlerIsContained verifies the WS safety net for
// a panic outside any handler (here a result whose encoding panics): it is
// logged, every call of the payload that expects a reply gets -32603
// "internal error", nothing leaks and the connection keeps serving calls.
func TestWSDispatchPanicOutsideHandlerIsContained(t *testing.T) {
	handlerLog := new(rpc.ErrorLogRecorder)
	serverLog := new(rpc.ErrorLogRecorder)
	disp, _ := newHandlerPanicDispatcher(handlerLog)
	srv := startWSGlobalGateServerWithLogger(t, disp, 1, serverLog)
	c := dialWSGlobalGate(t, srv)

	expectInternalError := func(raw []byte, wantIDs ...string) {
		t.Helper()
		var replies []rpc.RPCResponse
		if len(wantIDs) == 1 && !bytes.HasPrefix(raw, []byte("[")) {
			replies = make([]rpc.RPCResponse, 1)
			if err := json.Unmarshal(raw, &replies[0]); err != nil {
				t.Fatalf("unmarshal %s: %v", raw, err)
			}
		} else if err := json.Unmarshal(raw, &replies); err != nil {
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		if len(replies) != len(wantIDs) {
			t.Fatalf("reply = %s, want %d internal errors", raw, len(wantIDs))
		}
		for i, wantID := range wantIDs {
			r := replies[i]
			if r.Error == nil || r.Error.Code != rpc.ErrCodeInternalError || r.Error.Message != "internal error" || string(r.ID) != wantID {
				t.Fatalf("reply[%d] = %s, want -32603 \"internal error\" with id %s", i, raw, wantID)
			}
		}
	}
	expectLogged := func(want int) {
		t.Helper()
		records := serverLog.Take()
		if len(records) != want {
			t.Fatalf("server logged %d dispatch panics, want %d: %+v", len(records), want, records)
		}
		for _, rec := range records {
			if rec.Msg != "WS RPC dispatch crashed outside a method handler" || rec.Fields["panic"] != "encode panic" ||
				!strings.Contains(rec.Fields["stack"], "crashingResult") {
				t.Fatalf("dispatch panic log = %q panic %q stack:\n%s", rec.Msg, rec.Fields["panic"], rec.Fields["stack"])
			}
		}
	}

	sendWSText(t, c, `{"jsonrpc":"2.0","id":1,"method":"test.badresult"}`)
	expectInternalError(readWSText(t, c), "1")
	expectLogged(1)

	// A notification's result is never encoded, so it cannot panic there.
	sendWSText(t, c, `{"jsonrpc":"2.0","method":"test.badresult"}`)
	sendWSText(t, c, `[{"jsonrpc":"2.0","id":2,"method":"test.ping"},{"jsonrpc":"2.0","id":3,"method":"test.badresult"},{"jsonrpc":"2.0","method":"test.ping"},{"jsonrpc":"2.0","id":"p4","method":"test.ping"}]`)
	expectInternalError(readWSText(t, c), "2", "3", `"p4"`)
	expectLogged(1)

	for i := 0; i < rpc.WSOutboundQueueCap+rpc.MaxWSCallsPerConn; i++ {
		id := fmt.Sprint(100 + i)
		sendWSText(t, c, `{"jsonrpc":"2.0","id":`+id+`,"method":"test.badresult"}`)
		expectInternalError(readWSText(t, c), id)
	}
	expectLogged(rpc.WSOutboundQueueCap + rpc.MaxWSCallsPerConn)
	sendWSText(t, c, `{"jsonrpc":"2.0","id":5,"method":"test.ping"}`)
	expectWSResult(t, readWSText(t, c), "5", "pong")
	waitWSGlobalCallsInFlight(t, srv, 0)
	if got := srv.ActiveConnections(); got != 1 {
		t.Fatalf("ActiveConnections after dispatch panics = %d, want 1", got)
	}
	if records := handlerLog.Take(); len(records) != 0 {
		t.Fatalf("a panic outside any handler was logged as a handler panic: %+v", records)
	}
}
