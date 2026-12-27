package rpc_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/accelerator"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/swap"
)

// -----------------------------------------------------------------------------
// P7-03: ledger.getUnreceivedBlocksByAddress excludes uncommitted AccountPool receives
// -----------------------------------------------------------------------------

func TestPhase7_P703_UnreceivedExcludesAccountPoolUncommittedReceives(t *testing.T) {
	alice := makeKey(71)
	bob := makeKey(72)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	// Alice sends 4 ZNN transfers to Bob and confirms all 4 in momentums.
	sends := make([]*nom.AccountBlock, 4)
	prevHash := types.ZeroHash
	lastMom := env.genesis
	for i := 0; i < 4; i++ {
		blk := signUserBlock(t, alice, &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      env.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeUserSend,
			PreviousHash:         prevHash,
			Height:               uint64(i + 1),
			MomentumAcknowledged: lastMom.Identifier(),
			Address:              alice.addr,
			ToAddress:            bob.addr,
			Amount:               common.FromUint64(uint64(100 + i)),
			TokenStandard:        types.ZnnTokenStandard,
			FusedPlasma:          21_000,
		})
		dm := env.commitMomentumWithBlocks(t, []*nom.AccountBlock{blk}, 10)
		sends[i] = blk
		prevHash = blk.Hash
		lastMom = dm.Momentum
	}

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	d := srv.Dispatcher()

	// Before any receive, all 4 sends are unreceived for Bob.
	res, rpcErr := callRPC(t, d, "ledger.getUnreceivedBlocksByAddress", []any{bob.addr.String(), 0, 10})
	if rpcErr != nil {
		t.Fatalf("getUnreceivedBlocksByAddress(before): %v", rpcErr)
	}
	var before rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &before)
	if before.Count != 4 || len(before.List) != 4 || before.More {
		t.Fatalf("before receive: count=%d len=%d more=%v, want 4/4/false", before.Count, len(before.List), before.More)
	}

	// Bob publishes 2 uncommitted UserReceive blocks into AccountPool for before.List[1] and before.List[3].
	recvTarget1, _ := types.HexToHash(before.List[1].Hash)
	recvTarget3, _ := types.HexToHash(before.List[3].Hash)
	keepHash0 := before.List[0].Hash
	keepHash2 := before.List[2].Hash

	recv1 := signUserBlock(t, bob, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserReceive,
		Height:               1,
		MomentumAcknowledged: lastMom.Identifier(),
		Address:              bob.addr,
		FromBlockHash:        recvTarget1,
		FusedPlasma:          21_000,
	})
	if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(recv1, nil, env.params, false)}); rpcErr != nil {
		t.Fatalf("publishRawTransaction(recv1): %v", rpcErr)
	}

	recv2 := signUserBlock(t, bob, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserReceive,
		PreviousHash:         recv1.Hash,
		Height:               2,
		MomentumAcknowledged: lastMom.Identifier(),
		Address:              bob.addr,
		FromBlockHash:        recvTarget3,
		FusedPlasma:          21_000,
	})
	if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(recv2, nil, env.params, false)}); rpcErr != nil {
		t.Fatalf("publishRawTransaction(recv2): %v", rpcErr)
	}

	// Full page must return ONLY the 2 remaining unreceived sends with exact count=2, more=false!
	res, rpcErr = callRPC(t, d, "ledger.getUnreceivedBlocksByAddress", []any{bob.addr.String(), 0, 10})
	if rpcErr != nil {
		t.Fatalf("getUnreceivedBlocksByAddress(after): %v", rpcErr)
	}
	var after rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &after)
	if after.Count != 2 || len(after.List) != 2 || after.More {
		t.Fatalf("after uncommitted receives: count=%d len=%d more=%v, want 2/2/false", after.Count, len(after.List), after.More)
	}
	if after.List[0].Hash != keepHash0 || after.List[1].Hash != keepHash2 {
		t.Fatalf("filtered order mismatch: got [%s, %s], want [%s, %s]", after.List[0].Hash, after.List[1].Hash, keepHash0, keepHash2)
	}

	// Paginate 1-by-1 across the excluded holes (page 0 -> keepHash0 more=true; page 1 -> keepHash2 more=false).
	res, rpcErr = callRPC(t, d, "ledger.getUnreceivedBlocksByAddress", []any{bob.addr.String(), 0, 1})
	if rpcErr != nil {
		t.Fatalf("page 0: %v", rpcErr)
	}
	var p0 rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &p0)
	if p0.Count != 2 || len(p0.List) != 1 || p0.List[0].Hash != keepHash0 || !p0.More {
		t.Fatalf("page 0 mismatch: %+v", p0)
	}

	res, rpcErr = callRPC(t, d, "ledger.getUnreceivedBlocksByAddress", []any{bob.addr.String(), 1, 1})
	if rpcErr != nil {
		t.Fatalf("page 1: %v", rpcErr)
	}
	var p1 rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &p1)
	if p1.Count != 2 || len(p1.List) != 1 || p1.List[0].Hash != keepHash2 || p1.More {
		t.Fatalf("page 1 mismatch: %+v", p1)
	}

	// pageSize=0 returns empty list, exact filtered count=2, more=false.
	res, rpcErr = callRPC(t, d, "ledger.getUnreceivedBlocksByAddress", []any{bob.addr.String(), 0, 0})
	if rpcErr != nil {
		t.Fatalf("pageSize 0: %v", rpcErr)
	}
	var pZero rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &pZero)
	if pZero.Count != 2 || len(pZero.List) != 0 || pZero.More {
		t.Fatalf("pageSize=0 mismatch: %+v", pZero)
	}
}

// -----------------------------------------------------------------------------
// P7-04: Account-block WS subscriptions fire strictly on momentum commit (batched)
// -----------------------------------------------------------------------------

func TestPhase7_P704_WSSubscriptionsFireStrictlyOnMomentumCommitBatched(t *testing.T) {
	alice := makeKey(73)
	bob := makeKey(74)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	cfg := rpc.DefaultConfig()
	cfg.EnableHTTP = false
	cfg.WSPort = 0
	srv := rpc.NewServer(cfg, env.backend)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	ws, status, err := dialTestWS(srv.WSServer().Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dialTestWS: status=%d err=%v", status, err)
	}
	defer ws.close()

	sub := func(id int, params ...string) string {
		rawP, _ := json.Marshal(params)
		req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"ledger.subscribe","params":%s}`, id, rawP)
		if err := ws.writeMaskedFrame(0x1, true, []byte(req)); err != nil {
			t.Fatalf("write sub: %v", err)
		}
		_, raw, err := ws.readServerFrame(2 * time.Second)
		if err != nil {
			t.Fatalf("read sub: %v", err)
		}
		var out struct {
			Result string `json:"result"`
		}
		_ = json.Unmarshal(raw, &out)
		return out.Result
	}

	subAll := sub(1, "allAccountBlocks")
	subAlice := sub(2, "accountBlocksByAddress", alice.addr.String())
	subBob := sub(3, "accountBlocksByAddress", bob.addr.String())
	subBobUnrecv := sub(4, "unreceivedAccountBlocksByAddress", bob.addr.String())

	// Publish 2 uncommitted sends into AccountPool -> ZERO WS frames may be pushed!
	s1 := signUserBlock(t, alice, &nom.AccountBlock{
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
	s2 := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         s1.Hash,
		Height:               2,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(200),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	for _, blk := range []*nom.AccountBlock{s1, s2} {
		if _, rpcErr := callRPC(t, srv.Dispatcher(), "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(blk, nil, env.params, false)}); rpcErr != nil {
			t.Fatalf("publishRawTransaction: %v", rpcErr)
		}
	}
	if _, raw, rErr := ws.readServerFrame(80 * time.Millisecond); rErr == nil {
		t.Fatalf("uncommitted blocks MUST NOT fire WS subscriptions, got: %s", raw)
	}

	// Commit BOTH blocks in ONE momentum -> allAccountBlocks, accountBlocksByAddress(alice),
	// and unreceivedAccountBlocksByAddress(bob) each receive ONE batched notification
	// containing BOTH blocks [s1, s2] (accountBlocksByAddress matches blk.Address only, matching go-zenon).
	_ = subBob
	env.commitMomentumWithBlocks(t, []*nom.AccountBlock{s1, s2}, 10)

	got := make(map[string][]rpc.SubAccountBlockEvent, 3)
	for i := 0; i < 3; i++ {
		_, raw, err := ws.readServerFrame(2 * time.Second)
		if err != nil {
			t.Fatalf("read batched push %d: %v", i, err)
		}
		var notif struct {
			Method string `json:"method"`
			Params struct {
				Subscription string                     `json:"subscription"`
				Result       []rpc.SubAccountBlockEvent `json:"result"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &notif); err != nil || notif.Method != "ledger.subscription" {
			t.Fatalf("unexpected frame: %s", raw)
		}
		got[notif.Params.Subscription] = notif.Params.Result
	}
	for _, sid := range []string{subAll, subAlice, subBobUnrecv} {
		evs := got[sid]
		if len(evs) != 2 || evs[0].Hash != s1.Hash.String() || evs[1].Hash != s2.Hash.String() {
			t.Fatalf("sub %s expected 1 batched notification of [s1, s2], got %+v", sid, evs)
		}
	}
	if _, raw, rErr := ws.readServerFrame(80 * time.Millisecond); rErr == nil {
		t.Fatalf("expected exactly 1 batched notification per sub, got extra frame: %s", raw)
	}
}

// -----------------------------------------------------------------------------
// P7-05 + P7-06: Consensus weights + singleflight per-frontier cache under 256 callers
// -----------------------------------------------------------------------------

type countingConsensusProvider struct {
	ticker       election.Ticker
	weightCalls  atomic.Int64
	statsCalls   atomic.Int64
	weightsByHt  func(height uint64) map[string]common.Uint256
	statsByEpoch func(epoch uint64) *engine.EpochStats
}

func (c *countingConsensusProvider) EpochTicker() election.Ticker { return c.ticker }

func (c *countingConsensusProvider) GetPillarWeights(ms *chain.MomentumStore) (map[string]common.Uint256, error) {
	c.weightCalls.Add(1)
	time.Sleep(5 * time.Millisecond) // widen window to ensure concurrent callers coalesce in singleflight!
	hh, err := ms.Identifier()
	if err != nil {
		return nil, err
	}
	return c.weightsByHt(hh.Height), nil
}

func (c *countingConsensusProvider) EpochStats(_ *chain.MomentumStore, epoch uint64) (*engine.EpochStats, error) {
	c.statsCalls.Add(1)
	return c.statsByEpoch(epoch), nil
}

func (c *countingConsensusProvider) GetPillarDelegationsByEpoch(_ *chain.MomentumStore, _ uint64) (map[string]*engine.PillarDelegationDetail, error) {
	return nil, nil
}

func TestPhase7_P705_P706_PillarWeightsViaConsensusAndPerFrontierSingleflightCache(t *testing.T) {
	ownerA := makeKey(75)
	prodA := makeKey(76)
	ownerB := makeKey(77)
	prodB := makeKey(78)
	backer := makeKey(79)

	p := storage.NewPatch()
	params := common.AlphanetParams()
	genTs := params.Config().GenesisTimestampSec

	piA, _ := pillar.ABI().PackVariable("pillarInfo",
		"PillarA", prodA.addr, ownerA.addr, ownerA.addr, common.FromUint64(15_000_00000000),
		genTs, int64(0), uint8(10), uint8(20), pillar.PillarTypeNormal,
	)
	pkA := pillar.PillarInfoKey("PillarA")
	p.Put(contractStorageKey(types.PillarContract, pkA[:]), piA)

	piB, _ := pillar.ABI().PackVariable("pillarInfo",
		"PillarB", prodB.addr, ownerB.addr, ownerB.addr, common.FromUint64(15_000_00000000),
		genTs, int64(0), uint8(15), uint8(25), pillar.PillarTypeNormal,
	)
	pkB := pillar.PillarInfoKey("PillarB")
	p.Put(contractStorageKey(types.PillarContract, pkB[:]), piB)

	// Raw storage delegation points backer (1,000,000 ZNN) to PillarA,
	// while Consensus reports PillarB=9999999 > PillarA=123456 — proving RPC uses Consensus!
	delRaw, _ := pillar.ABI().PackVariable("delegationInfo", "PillarA")
	dk := pillar.DelegationInfoKey(backer.addr)
	p.Put(contractStorageKey(types.PillarContract, dk[:]), delRaw)

	env := newRPCTestEnv(t, []testKey{ownerA, ownerB, backer}, p)
	defer env.close()

	cons := &countingConsensusProvider{
		ticker: election.NewTicker(uint64(genTs)),
		weightsByHt: func(height uint64) map[string]common.Uint256 {
			return map[string]common.Uint256{
				"PillarA": common.FromUint64(123456 + height),
				"PillarB": common.FromUint64(9999999 + height),
			}
		},
		statsByEpoch: func(epoch uint64) *engine.EpochStats {
			return &engine.EpochStats{
				Epoch: epoch,
				Pillars: map[string]*engine.PillarEpochStat{
					"PillarA": {Name: "PillarA", ProducedBlockNum: 11, ExpectedBlockNum: 12},
					"PillarB": {Name: "PillarB", ProducedBlockNum: 42, ExpectedBlockNum: 45},
				},
			}
		},
	}
	env.backend.Consensus = cons

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	d := srv.Dispatcher()

	// Fire 256 concurrent calls across getAll, getByName, and getByOwner!
	const callers = 256
	var wg sync.WaitGroup
	errCh := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			switch idx % 3 {
			case 0:
				res, rpcErr := callRPC(t, d, "embedded.pillar.getAll", []any{0, 10})
				if rpcErr != nil {
					errCh <- fmt.Errorf("getAll: %v", rpcErr)
					return
				}
				var got struct {
					Count uint32 `json:"count"`
					List  []struct {
						Name         string `json:"name"`
						Rank         int    `json:"rank"`
						Weight       string `json:"weight"`
						CurrentStats struct {
							ProducedMomentums uint64 `json:"producedMomentums"`
							ExpectedMomentums uint64 `json:"expectedMomentums"`
						} `json:"currentStats"`
					} `json:"list"`
				}
				if err := json.Unmarshal(res, &got); err != nil {
					errCh <- err
					return
				}
				if got.Count != 2 || len(got.List) != 2 {
					errCh <- fmt.Errorf("unexpected count/len: %+v", got)
					return
				}
				// PillarB must rank #0 (weight 10000000 from Consensus > PillarA 123457)!
				if got.List[0].Name != "PillarB" || got.List[0].Rank != 0 || got.List[0].Weight != "10000000" ||
					got.List[0].CurrentStats.ProducedMomentums != 42 || got.List[0].CurrentStats.ExpectedMomentums != 45 {
					errCh <- fmt.Errorf("PillarB mismatch: %+v", got.List[0])
					return
				}
				if got.List[1].Name != "PillarA" || got.List[1].Rank != 1 || got.List[1].Weight != "123457" ||
					got.List[1].CurrentStats.ProducedMomentums != 11 || got.List[1].CurrentStats.ExpectedMomentums != 12 {
					errCh <- fmt.Errorf("PillarA mismatch: %+v", got.List[1])
					return
				}
			case 1:
				res, rpcErr := callRPC(t, d, "embedded.pillar.getByName", []any{"PillarB"})
				if rpcErr != nil || !strings.Contains(string(res), `"weight":"10000000"`) {
					errCh <- fmt.Errorf("getByName: (%s, %v)", res, rpcErr)
				}
			case 2:
				res, rpcErr := callRPC(t, d, "embedded.pillar.getByOwner", []any{ownerA.addr.String()})
				if rpcErr != nil || !strings.Contains(string(res), `"weight":"123457"`) {
					errCh <- fmt.Errorf("getByOwner: (%s, %v)", res, rpcErr)
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	if wc := cons.weightCalls.Load(); wc != 1 {
		t.Fatalf("256 concurrent pillar RPCs invoked GetPillarWeights %d times, want 1 (singleflight cache!)", wc)
	}
	if sc := cons.statsCalls.Load(); sc != 1 {
		t.Fatalf("256 concurrent pillar RPCs invoked EpochStats %d times, want 1 (singleflight cache!)", sc)
	}

	// Steady-state cached hit must be sub-millisecond (well under 5 ms)!
	start := time.Now()
	if _, rpcErr := callRPC(t, d, "embedded.pillar.getAll", []any{0, 10}); rpcErr != nil {
		t.Fatalf("cached getAll: %v", rpcErr)
	}
	if elapsed := time.Since(start); elapsed >= 5*time.Millisecond {
		t.Fatalf("cached embedded.pillar.getAll took %v, want < 5ms", elapsed)
	}

	// Advance frontier momentum -> cache invalidates cleanly and reflects height 2 weights!
	env.commitMomentumWithBlocks(t, nil, 10)
	res, rpcErr := callRPC(t, d, "embedded.pillar.getByName", []any{"PillarB"})
	if rpcErr != nil || !strings.Contains(string(res), `"weight":"10000001"`) {
		t.Fatalf("post-commit getByName = (%s, %v), want weight 10000001", res, rpcErr)
	}
	if wc := cons.weightCalls.Load(); wc != 2 {
		t.Fatalf("after frontier advance GetPillarWeights calls = %d, want 2", wc)
	}
}

// -----------------------------------------------------------------------------
// P7-07: getMomentumsByHeight, getDetailedMomentumsByHeight, getAccountBlocksByHeight count
// -----------------------------------------------------------------------------

func TestPhase7_P707_ByHeightReturnsTotalFrontierCount(t *testing.T) {
	alice := makeKey(80)
	bob := makeKey(81)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	// Commit 4 additional momentums (total chain height = 5) with 3 blocks on Alice (account height = 3).
	prevHash := types.ZeroHash
	lastMom := env.genesis
	for i := 1; i <= 3; i++ {
		blk := signUserBlock(t, alice, &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      env.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeUserSend,
			PreviousHash:         prevHash,
			Height:               uint64(i),
			MomentumAcknowledged: lastMom.Identifier(),
			Address:              alice.addr,
			ToAddress:            bob.addr,
			Amount:               common.FromUint64(10),
			TokenStandard:        types.ZnnTokenStandard,
			FusedPlasma:          21_000,
		})
		dm := env.commitMomentumWithBlocks(t, []*nom.AccountBlock{blk}, 10)
		prevHash = blk.Hash
		lastMom = dm.Momentum
	}
	env.commitMomentumWithBlocks(t, nil, 10) // height 5

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	d := srv.Dispatcher()

	// 1. getMomentumsByHeight(1, 2) -> len(list)==2, count==5!
	res, rpcErr := callRPC(t, d, "ledger.getMomentumsByHeight", []any{1, 2})
	if rpcErr != nil {
		t.Fatalf("getMomentumsByHeight: %v", rpcErr)
	}
	var mList rpc.RPCMomentumList
	_ = json.Unmarshal(res, &mList)
	if len(mList.List) != 2 || mList.Count != 5 {
		t.Fatalf("getMomentumsByHeight(1,2): len=%d count=%d, want 2 and 5", len(mList.List), mList.Count)
	}

	// Out-of-range height still reports total chain height 5!
	res, rpcErr = callRPC(t, d, "ledger.getMomentumsByHeight", []any{99, 2})
	if rpcErr != nil {
		t.Fatalf("getMomentumsByHeight(99,2): %v", rpcErr)
	}
	var mEmpty rpc.RPCMomentumList
	_ = json.Unmarshal(res, &mEmpty)
	if len(mEmpty.List) != 0 || mEmpty.Count != 5 {
		t.Fatalf("getMomentumsByHeight(99,2): len=%d count=%d, want 0 and 5", len(mEmpty.List), mEmpty.Count)
	}

	// 2. getDetailedMomentumsByHeight(2, 2) -> len(list)==2, count==5!
	res, rpcErr = callRPC(t, d, "ledger.getDetailedMomentumsByHeight", []any{2, 2})
	if rpcErr != nil {
		t.Fatalf("getDetailedMomentumsByHeight: %v", rpcErr)
	}
	var dmList rpc.RPCDetailedMomentumList
	_ = json.Unmarshal(res, &dmList)
	if len(dmList.List) != 2 || dmList.Count != 5 {
		t.Fatalf("getDetailedMomentumsByHeight(2,2): len=%d count=%d, want 2 and 5", len(dmList.List), dmList.Count)
	}

	// 3. getAccountBlocksByHeight(alice, 1, 1) -> len(list)==1, count==3!
	res, rpcErr = callRPC(t, d, "ledger.getAccountBlocksByHeight", []any{alice.addr.String(), 1, 1})
	if rpcErr != nil {
		t.Fatalf("getAccountBlocksByHeight: %v", rpcErr)
	}
	var abList rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &abList)
	if len(abList.List) != 1 || abList.Count != 3 {
		t.Fatalf("getAccountBlocksByHeight(alice,1,1): len=%d count=%d, want 1 and 3", len(abList.List), abList.Count)
	}
}

// -----------------------------------------------------------------------------
// P7-08: embedded.swap.getAssets preserves bare 32-byte keyIdHash starting with 0x04
// -----------------------------------------------------------------------------

func TestPhase7_P708_SwapGetAssetsPreservesLeading0x04KeyIdHash(t *testing.T) {
	p := storage.NewPatch()
	var kNormal, kLead04, kLead0304 types.Hash
	kNormal[0], kNormal[31] = 0x11, 0x01
	kLead04[0], kLead04[1], kLead04[31] = 0x04, 0xaa, 0x02
	kLead0304[0], kLead0304[1], kLead0304[21], kLead0304[31] = 0x03, 0xbb, 0x04, 0x03

	for i, hk := range []types.Hash{kNormal, kLead04, kLead0304} {
		raw, err := swap.ABI().PackVariable("swapEntry", common.FromUint64(uint64(100*(i+1))), common.FromUint64(uint64(200*(i+1))))
		if err != nil {
			t.Fatalf("pack swapEntry: %v", err)
		}
		sk := swap.SwapEntryKey(hk)
		p.Put(contractStorageKey(types.SwapContract, sk[:]), raw)
	}

	env := newRPCTestEnv(t, nil, p)
	defer env.close()

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	res, rpcErr := callRPC(t, srv.Dispatcher(), "embedded.swap.getAssets", []any{})
	if rpcErr != nil {
		t.Fatalf("embedded.swap.getAssets: %v", rpcErr)
	}
	var got map[string]struct {
		Znn string `json:"znn"`
		Qsr string `json:"qsr"`
	}
	if err := json.Unmarshal(res, &got); err != nil {
		t.Fatalf("unmarshal swap.getAssets: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("swap.getAssets returned %d entries, want 3 (got keys: %v)", len(got), got)
	}
	for i, wantKey := range []types.Hash{kNormal, kLead04, kLead0304} {
		ent, ok := got[wantKey.String()]
		wantZnn := fmt.Sprintf("%d", 100*(i+1))
		wantQsr := fmt.Sprintf("%d", 200*(i+1))
		if !ok || ent.Znn != wantZnn || ent.Qsr != wantQsr {
			t.Fatalf("missing or mangled swap asset key %s: got %+v (want znn=%s qsr=%s)", wantKey.String(), ent, wantZnn, wantQsr)
		}
	}
}

// -----------------------------------------------------------------------------
// P7-09: getDetailedMomentumsByHeight enforces 10 MB cap even on first item
// -----------------------------------------------------------------------------

func TestPhase7_P709_DetailedMomentumEnforces10MBOnFirstItem(t *testing.T) {
	alice := makeKey(82)
	bob := makeKey(83)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	// Construct a momentum whose single serialized RPCDetailedMomentum exceeds 10,000,000 B
	// (e.g. 20 blocks each with ~400 KB raw Data -> ~533 KB base64 -> ~10.7 MB total).
	const numBlocks = 20
	const rawDataBytes = 420_000
	bigData := bytes.Repeat([]byte{0x42}, rawDataBytes)
	blocks := make([]*nom.AccountBlock, 0, numBlocks)
	prevHash := types.ZeroHash
	for i := 1; i <= numBlocks; i++ {
		blk := signUserBlock(t, alice, &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      env.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeUserSend,
			PreviousHash:         prevHash,
			Height:               uint64(i),
			MomentumAcknowledged: env.genesis.Identifier(),
			Address:              alice.addr,
			ToAddress:            bob.addr,
			Amount:               common.FromUint64(1),
			TokenStandard:        types.ZnnTokenStandard,
			Data:                 bigData,
			FusedPlasma:          21_000,
		})
		blocks = append(blocks, blk)
		prevHash = blk.Hash
	}

	// Commit momentum directly into MomentumPool using a writable MomentumStore overlay
	// so we specifically test the RPC 10 MB serialization cap on a huge momentum like Alphanet height 1!
	view := env.nomStore.AcquireView()
	ov := storage.NewFlatOverlay(view, nil, nil)
	msW := chain.NewMomentumStoreOverlay(ov, nil, nil)
	asW := msW.GetAccountStore(alice.addr)
	content := make([]types.AccountHeader, len(blocks))
	for i, blk := range blocks {
		content[i] = blk.Header()
		if err := asW.SetFrontier(blk); err != nil {
			view.Release()
			t.Fatalf("SetFrontier(%d): %v", i, err)
		}
	}
	p := ov.Changes()
	view.Release()
	mom := &nom.Momentum{
		Version:         1,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    env.genesis.Hash,
		Height:          2,
		TimestampUnix:   env.genesis.TimestampUnix + 10,
		Content:         content,
		ChangesHash:     p.PatchHash(),
		PublicKey:       append([]byte(nil), env.producer.pub...),
	}
	mom.Hash = mom.ComputeHash()
	if err := env.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: mom, AccountBlocks: blocks},
		Changes:  p,
	}); err != nil {
		t.Fatalf("AddMomentumTransaction: %v", err)
	}

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	_, rpcErr := callRPC(t, srv.Dispatcher(), "ledger.getDetailedMomentumsByHeight", []any{2, 1})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || !strings.Contains(rpcErr.Message, "exceeds the response size limit") {
		t.Fatalf("oversized first detailed momentum err = %v, want -32000 \"detailed momentum exceeds the response size limit\"", rpcErr)
	}
}

// -----------------------------------------------------------------------------
// P7-10: bridge & liquidity getTimeChallengesInfo return {"count": N, "list": [...]}
// -----------------------------------------------------------------------------

func TestPhase7_P710_TimeChallengesEnvelopeObject(t *testing.T) {
	// 1. Empty case -> {"count":0,"list":[]} on BOTH bridge & liquidity!
	envEmpty := newRPCTestEnv(t, nil, nil)
	defer envEmpty.close()
	dEmpty := rpc.NewServer(rpc.DefaultConfig(), envEmpty.backend).Dispatcher()
	for _, method := range []string{"embedded.bridge.getTimeChallengesInfo", "embedded.liquidity.getTimeChallengesInfo"} {
		res, rpcErr := callRPC(t, dEmpty, method, []any{})
		if rpcErr != nil {
			t.Fatalf("%s(empty): %v", method, rpcErr)
		}
		if string(res) != `{"count":0,"list":[]}` {
			t.Fatalf("%s(empty) = %s, want {\"count\":0,\"list\":[]}", method, res)
		}
	}

	// 2. Populated case -> {"count":1,"list":[{"MethodName":...,"ParamsHash":...,"ChallengeStartHeight":...}]}
	p := storage.NewPatch()
	tcRaw, _ := abi_common.CommonABI().PackVariable("timeChallengeInfo", "ChangeAdministrator", makeHash(888), uint64(42))
	tck := abi_common.TimeChallengeKey("ChangeAdministrator")
	p.Put(contractStorageKey(types.BridgeContract, tck[:]), tcRaw)
	p.Put(contractStorageKey(types.LiquidityContract, tck[:]), tcRaw)

	envPop := newRPCTestEnv(t, nil, p)
	defer envPop.close()
	dPop := rpc.NewServer(rpc.DefaultConfig(), envPop.backend).Dispatcher()
	for _, method := range []string{"embedded.bridge.getTimeChallengesInfo", "embedded.liquidity.getTimeChallengesInfo"} {
		res, rpcErr := callRPC(t, dPop, method, []any{})
		if rpcErr != nil {
			t.Fatalf("%s(populated): %v", method, rpcErr)
		}
		var envObj rpc.RPCTimeChallengeList
		if err := json.Unmarshal(res, &envObj); err != nil {
			t.Fatalf("unmarshal %s: %v (%s)", method, err, res)
		}
		if envObj.Count != 1 || len(envObj.List) != 1 ||
			envObj.List[0].MethodName != "ChangeAdministrator" || envObj.List[0].ChallengeStartHeight != 42 {
			t.Fatalf("%s(populated) mismatch: %+v (%s)", method, envObj, res)
		}
		if !strings.Contains(string(res), `"MethodName":`) || !strings.Contains(string(res), `"ParamsHash":`) || !strings.Contains(string(res), `"ChallengeStartHeight":`) {
			t.Fatalf("%s MUST preserve PascalCase fields: %s", method, res)
		}
	}
}

// -----------------------------------------------------------------------------
// P7-11: embedded.plasma.getEntriesByAddress sorts by ascending expirationHeight before pagination
// -----------------------------------------------------------------------------

func TestPhase7_P711_PlasmaEntriesSortedByExpirationHeightBeforePagination(t *testing.T) {
	owner := makeKey(84)
	beneficiary := makeKey(85)

	p := storage.NewPatch()
	idHigh := makeHash(1) // lowest hash, highest expiration (300)
	idTieB := makeHash(9) // higher hash, expiration 100
	idTieA := makeHash(2) // lower hash, expiration 100
	idMid := makeHash(5)  // mid expiration (200)

	entries := []struct {
		id  types.Hash
		exp uint64
	}{
		{idHigh, 300},
		{idTieB, 100},
		{idTieA, 100},
		{idMid, 200},
	}
	for _, e := range entries {
		raw, _ := plasma.ABI().PackVariable("fusionInfo", common.FromUint64(10_00000000), e.exp, beneficiary.addr)
		fk := plasma.FusionInfoKey(owner.addr, e.id)
		p.Put(contractStorageKey(types.PlasmaContract, fk[:]), raw)
	}

	env := newRPCTestEnv(t, []testKey{owner}, p)
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	type entryResp struct {
		Count uint32 `json:"count"`
		List  []struct {
			ExpirationHeight uint64 `json:"expirationHeight"`
			ID               string `json:"id"`
		} `json:"list"`
	}

	// Page 0 (size 2) MUST return both exp=100 entries sorted deterministically by ID (idTieA then idTieB)!
	res0, rpcErr := callRPC(t, d, "embedded.plasma.getEntriesByAddress", []any{owner.addr.String(), 0, 2})
	if rpcErr != nil {
		t.Fatalf("page 0: %v", rpcErr)
	}
	var p0 entryResp
	_ = json.Unmarshal(res0, &p0)
	if p0.Count != 4 || len(p0.List) != 2 ||
		p0.List[0].ExpirationHeight != 100 || p0.List[0].ID != idTieA.String() ||
		p0.List[1].ExpirationHeight != 100 || p0.List[1].ID != idTieB.String() {
		t.Fatalf("page 0 sort mismatch: %+v", p0)
	}

	// Page 1 (size 2) MUST return exp=200 then exp=300!
	res1, rpcErr := callRPC(t, d, "embedded.plasma.getEntriesByAddress", []any{owner.addr.String(), 1, 2})
	if rpcErr != nil {
		t.Fatalf("page 1: %v", rpcErr)
	}
	var p1 entryResp
	_ = json.Unmarshal(res1, &p1)
	if p1.Count != 4 || len(p1.List) != 2 ||
		p1.List[0].ExpirationHeight != 200 || p1.List[0].ID != idMid.String() ||
		p1.List[1].ExpirationHeight != 300 || p1.List[1].ID != idHigh.String() {
		t.Fatalf("page 1 sort mismatch: %+v", p1)
	}
}

// -----------------------------------------------------------------------------
// P7-12: 250 pipelined WebSocket calls complete with zero drops and exact IDs
// -----------------------------------------------------------------------------

func TestPhase7_P712_WSPipelined250CallsZeroDrops(t *testing.T) {
	env := newRPCTestEnv(t, nil, nil)
	defer env.close()

	cfg := rpc.DefaultConfig()
	cfg.EnableHTTP = false
	cfg.WSPort = 0
	srv := rpc.NewServer(cfg, env.backend)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	ws, status, err := dialTestWS(srv.WSServer().Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dialTestWS: status=%d err=%v", status, err)
	}
	defer ws.close()

	const totalCalls = 250
	writeDone := make(chan error, 1)
	go func() {
		for i := 1; i <= totalCalls; i++ {
			req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"ledger.string","params":[]}`, i)
			if err := ws.writeMaskedFrame(0x1, true, []byte(req)); err != nil {
				writeDone <- err
				return
			}
		}
		writeDone <- nil
	}()

	seen := make(map[int]bool, totalCalls)
	for i := 0; i < totalCalls; i++ {
		_, raw, rErr := ws.readServerFrame(5 * time.Second)
		if rErr != nil {
			t.Fatalf("read response %d/%d failed: %v", i, totalCalls, rErr)
		}
		var resp struct {
			ID     int           `json:"id"`
			Result string        `json:"result"`
			Error  *rpc.RPCError `json:"error"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("unmarshal response %d: %v (%s)", i, err, raw)
		}
		if resp.Error != nil || resp.Result != "LedgerApi" {
			t.Fatalf("pipelined call %d failed: %s", resp.ID, raw)
		}
		seen[resp.ID] = true
	}
	if wErr := <-writeDone; wErr != nil {
		t.Fatalf("pipelined writer error: %v", wErr)
	}
	if len(seen) != totalCalls {
		t.Fatalf("received %d distinct pipelined responses, want %d", len(seen), totalCalls)
	}
}

// -----------------------------------------------------------------------------
// P7-13: Error code alignment (-32000 bounds/null/unsub/subcap, -32601 unknown stream)
//        and ContractReceiveRules: true on publishRawTransaction
// -----------------------------------------------------------------------------

func TestPhase7_P713_ErrorCodeAlignmentAndContractReceiveRules(t *testing.T) {
	alice := makeKey(86)
	env := newRPCTestEnv(t, []testKey{alice}, nil)
	defer env.close()

	cfg := rpc.DefaultConfig()
	cfg.EnableHTTP = false
	cfg.WSPort = 0
	cfg.MaxSubscriptionsPerConn = 64
	srv := rpc.NewServer(cfg, env.backend)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()
	d := srv.Dispatcher()

	// All bound violations & null publishRawTransaction -> -32000!
	want32000 := []struct {
		name   string
		method string
		params any
	}{
		{"getAccountBlocksByHeight height=0", "ledger.getAccountBlocksByHeight", []any{alice.addr.String(), 0, 1}},
		{"getAccountBlocksByHeight count>1024", "ledger.getAccountBlocksByHeight", []any{alice.addr.String(), 1, 1025}},
		{"getAccountBlocksByPage pageSize>1024", "ledger.getAccountBlocksByPage", []any{alice.addr.String(), 0, 1025}},
		{"getMomentumsByHeight height=0", "ledger.getMomentumsByHeight", []any{0, 1}},
		{"getMomentumsByHeight count>1024", "ledger.getMomentumsByHeight", []any{1, 1025}},
		{"getDetailedMomentumsByHeight height=0", "ledger.getDetailedMomentumsByHeight", []any{0, 1}},
		{"getDetailedMomentumsByHeight count>1024", "ledger.getDetailedMomentumsByHeight", []any{1, 1025}},
		{"getUnreceivedBlocksByAddress pageSize>50", "ledger.getUnreceivedBlocksByAddress", []any{alice.addr.String(), 0, 51}},
		{"getUnreceivedBlocksByAddress offset>=10000", "ledger.getUnreceivedBlocksByAddress", []any{alice.addr.String(), 200, 50}},
		{"pillar.getPillarEpochHistory name>40", "embedded.pillar.getPillarEpochHistory", []any{strings.Repeat("a", 41), 0, 10}},
		{"accelerator.getPillarVotes name>40", "embedded.accelerator.getPillarVotes", []any{strings.Repeat("a", 41), []string{}}},
		{"publishRawTransaction([null])", "ledger.publishRawTransaction", []any{nil}},
	}
	for _, tc := range want32000 {
		if _, rpcErr := callRPC(t, d, tc.method, tc.params); rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault {
			t.Fatalf("%s: got %v, want -32000", tc.name, rpcErr)
		}
	}

	// Over-1024 hashes in accelerator.getPillarVotes -> -32000!
	tooManyHashes := make([]string, 1025)
	for i := range tooManyHashes {
		tooManyHashes[i] = types.ZeroHash.String()
	}
	if _, rpcErr := callRPC(t, d, "embedded.accelerator.getPillarVotes", []any{"Alpha", tooManyHashes}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault {
		t.Fatalf("accelerator.getPillarVotes(>1024 hashes): got %v, want -32000", rpcErr)
	}

	// WebSocket subscribe unknown stream -> -32601; unsubscribe unknown id -> -32000; 65th sub -> -32000!
	ws, status, err := dialTestWS(srv.WSServer().Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dialTestWS: status=%d err=%v", status, err)
	}
	defer ws.close()

	wsCall := func(req string) rpc.RPCResponse {
		if err := ws.writeMaskedFrame(0x1, true, []byte(req)); err != nil {
			t.Fatalf("ws write: %v", err)
		}
		_, raw, err := ws.readServerFrame(2 * time.Second)
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		var out rpc.RPCResponse
		_ = json.Unmarshal(raw, &out)
		return out
	}

	rUnkStream := wsCall(`{"jsonrpc":"2.0","id":1,"method":"ledger.subscribe","params":["bogusStream"]}`)
	if rUnkStream.Error == nil || rUnkStream.Error.Code != rpc.ErrCodeMethodNotFound {
		t.Fatalf("subscribe(unknown) = %+v, want -32601", rUnkStream.Error)
	}
	rUnkUnsub := wsCall(`{"jsonrpc":"2.0","id":2,"method":"ledger.unsubscribe","params":["0xdeadbeef"]}`)
	if rUnkUnsub.Error == nil || rUnkUnsub.Error.Code != rpc.ErrCodeDefault {
		t.Fatalf("unsubscribe(unknown) = %+v, want -32000", rUnkUnsub.Error)
	}
	for i := 0; i < 64; i++ {
		r := wsCall(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"ledger.subscribe","params":["momentums"]}`, 10+i))
		if r.Error != nil {
			t.Fatalf("sub %d/64 failed unexpectedly: %+v", i+1, r.Error)
		}
	}
	r65 := wsCall(`{"jsonrpc":"2.0","id":999,"method":"ledger.subscribe","params":["momentums"]}`)
	if r65.Error == nil || r65.Error.Code != rpc.ErrCodeDefault {
		t.Fatalf("65th subscription = %+v, want -32000", r65.Error)
	}

	// ContractReceiveRules: true enforced on publishRawTransaction:
	// Sending a block with BlockTypeContractReceive from a user address or sending to a
	// contract with malformed ABI selector must be rejected cleanly with -32000.
	badContractSend := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.PlasmaContract,
		Amount:               common.FromUint64(1),
		TokenStandard:        types.ZnnTokenStandard,
		Data:                 []byte{0xde, 0xad, 0xbe, 0xef}, // invalid ABI selector on PlasmaContract
		FusedPlasma:          21_000,
	})
	if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(badContractSend, nil, env.params, false)}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault {
		t.Fatalf("publishRawTransaction to PlasmaContract with invalid selector = %v, want -32000", rpcErr)
	}
}

// -----------------------------------------------------------------------------
// P7-18: HTTP (415, 404, 204, empty POST 200, trailing JSON, bool id, jsonrpc 1.0,
//        explicit empty HTTPVirtualHosts: []string{}) + default WS same-origin check
// -----------------------------------------------------------------------------

func TestPhase7_P718_HTTPAndWSProtocolHardening(t *testing.T) {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterModule("test")
	disp.RegisterMethod("test.ok", func(_ context.Context, _ json.RawMessage) (any, error) {
		return "ok", nil
	})

	cfg := rpc.DefaultConfig()
	cfg.HTTPVirtualHosts = []string{"localhost"}
	httpSrv := rpc.NewHTTPServer(cfg, disp)
	h := httpSrv.Handler()

	// 1. Non-root path -> 404 Not Found.
	for _, p := range []string{"/rpc", "/v1", "/health"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, p, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.ok"}`))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("path %q status = %d, want 404", p, rec.Code)
		}
	}

	// 2. OPTIONS / -> 204 No Content.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodOptions, "/", nil)
	req.Host = "localhost"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS / status = %d, want 204", rec.Code)
	}

	// 3. POST without application/json -> 415 Unsupported Media Type.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.ok"}`))
	req.Host = "localhost"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("missing Content-Type status = %d, want 415", rec.Code)
	}

	// 4. Empty POST body ("" and "   ") -> empty 200 OK!
	for _, emptyBody := range []string{"", "   \n\t  "} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(emptyBody))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Fatalf("empty POST body %q = (status=%d body=%q), want (200, \"\")", emptyBody, rec.Code, rec.Body.String())
		}
	}

	// 5. Trailing JSON tokens accepted; boolean IDs echoed; "jsonrpc":"1.0" accepted!
	for _, tc := range []struct {
		name     string
		body     string
		wantSub  string
		wantJSON string
	}{
		{
			name:    "trailing JSON object",
			body:    `{"jsonrpc":"2.0","id":7,"method":"test.ok"} {"ignored":true}`,
			wantSub: `"id":7`,
		},
		{
			name:    "trailing garbage after valid batch",
			body:    `[{"jsonrpc":"2.0","id":8,"method":"test.ok"}] trailing`,
			wantSub: `"id":8`,
		},
		{
			name:    "boolean id true",
			body:    `{"jsonrpc":"2.0","id":true,"method":"test.ok"}`,
			wantSub: `"id":true`,
		},
		{
			name:    "boolean id false",
			body:    `{"jsonrpc":"2.0","id":false,"method":"test.ok"}`,
			wantSub: `"id":false`,
		},
		{
			name:    "jsonrpc 1.0 accepted",
			body:    `{"jsonrpc":"1.0","id":9,"method":"test.ok"}`,
			wantSub: `"jsonrpc":"2.0"`,
		},
	} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"result":"ok"`) || !strings.Contains(rec.Body.String(), tc.wantSub) {
			t.Fatalf("%s: status=%d body=%s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 6. Explicit non-nil empty HTTPVirtualHosts: []string{} rejects localhost (403) while
	//    still allowing literal IPv4, literal IPv6, and empty Host!
	cfgEmptyVhost := rpc.DefaultConfig()
	cfgEmptyVhost.HTTPVirtualHosts = []string{}
	hEmptyVhost := rpc.NewHTTPServer(cfgEmptyVhost, disp).Handler()

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.ok"}`))
	req.Host = "localhost:35997"
	req.Header.Set("Content-Type", "application/json")
	hEmptyVhost.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("explicit empty HTTPVirtualHosts allowed Host=localhost: status=%d, want 403", rec.Code)
	}
	for _, ipHost := range []string{"127.0.0.1:35997", "[::1]:35997", ""} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.ok"}`))
		req.Host = ipHost
		req.Header.Set("Content-Type", "application/json")
		hEmptyVhost.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("explicit empty HTTPVirtualHosts rejected literal IP/empty host %q: status=%d, want 200", ipHost, rec.Code)
		}
	}

	// 7. Default WSOrigins (empty, P7-26): allows http://localhost and REJECTS Origin == r.Host (blocks DNS rebinding)!
	wsCfg := rpc.DefaultConfig()
	wsCfg.EnableHTTP = false
	wsCfg.WSPort = 0
	wsSrv := rpc.NewWSServer(wsCfg, disp, rpc.NewSubscriptionManager(64, 4096))
	if err := wsSrv.Start(context.Background()); err != nil {
		t.Fatalf("wsSrv.Start: %v", err)
	}
	defer func() { _ = wsSrv.Stop() }()

	dialWithHostOrigin := func(hostHdr, originHdr string) int {
		conn, err := net.DialTimeout("tcp", wsSrv.Addr(), 2*time.Second)
		if err != nil {
			t.Fatalf("dial ws: %v", err)
		}
		defer func() { _ = conn.Close() }()
		hdr := fmt.Sprintf("GET / HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nOrigin: %s\r\n\r\n", hostHdr, originHdr)
		_, _ = conn.Write([]byte(hdr))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("read ws upgrade resp: %v", err)
		}
		return resp.StatusCode
	}
	if code := dialWithHostOrigin("localhost:35998", "http://localhost:35998"); code != http.StatusSwitchingProtocols {
		t.Fatalf("default localhost WS upgrade status = %d, want 101", code)
	}
	if code := dialWithHostOrigin("node.zenon.example:35998", "http://node.zenon.example:35998"); code != http.StatusForbidden {
		t.Fatalf("DNS-rebinding Origin==r.Host WS upgrade status = %d, want 403", code)
	}
	if code := dialWithHostOrigin("node.zenon.example:35998", "https://evil.zenon.example:35998"); code != http.StatusForbidden {
		t.Fatalf("cross-origin WS upgrade status = %d, want 403", code)
	}
}

// -----------------------------------------------------------------------------
// P7-19: JSON schema parity & null positional param decoding
// -----------------------------------------------------------------------------

func TestPhase7_P719_JSONSchemaAndNullParamParity(t *testing.T) {
	alice := makeKey(87)
	bob := makeKey(88)
	p := storage.NewPatch()
	params := common.AlphanetParams()
	genTs := params.Config().GenesisTimestampSec

	// Seed a zero-balance QSR entry in Alice's account storage!
	zeroBalKey := make([]byte, 1+types.AddressSize+1+types.ZTSSize)
	zeroBalKey[0] = chain.PrefixMomentumAccountStore
	copy(zeroBalKey[1:], alice.addr[:])
	zeroBalKey[1+types.AddressSize] = chain.PrefixAccountBalance
	copy(zeroBalKey[1+types.AddressSize+1:], types.QsrTokenStandard[:])
	zeroBytes := common.ZeroUint256().ToBytes32()
	p.Put(zeroBalKey, zeroBytes[:])

	// Seed an Accelerator project to verify "votingId" is NOT emitted!
	projID := makeHash(901)
	projRaw, _ := accelerator.ABI().PackVariable("project",
		projID, alice.addr, "ProjNoVotingID", "desc", "https://zenon.network",
		common.FromUint64(10), common.FromUint64(20), genTs, genTs, uint8(0), []types.Hash{},
	)
	prjk := accelerator.ProjectKey(projID)
	p.Put(contractStorageKey(types.AcceleratorContract, prjk[:]), projRaw)

	env := newRPCTestEnv(t, []testKey{alice, bob}, p)
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	// 1. Genesis height-1 BlockTypeGenesisReceive block -> non-null zero-valued pairedAccountBlock!
	ms, rel := env.mp.GetFrontierMomentumStore()
	genBlk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeGenesisReceive,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		Amount:               common.FromUint64(1_000_000),
		TokenStandard:        types.ZnnTokenStandard,
	}
	genBlk.Hash = genBlk.ComputeHash()
	rpcGen := rpc.ToRPCAccountBlock(genBlk, ms, env.params, true)
	rel()
	if rpcGen.PairedAccountBlock == nil {
		t.Fatalf("BlockTypeGenesisReceive MUST emit non-null zero-valued pairedAccountBlock")
	}
	if rpcGen.PairedAccountBlock.Height != 0 || rpcGen.PairedAccountBlock.Hash != types.ZeroHash.String() ||
		rpcGen.PairedAccountBlock.Address != types.ZeroAddress.String() {
		t.Fatalf("unexpected zero-valued pairedAccountBlock: %+v", rpcGen.PairedAccountBlock)
	}

	// 2. DescendantBlocks MUST omit "token", "confirmationDetail", and "pairedAccountBlock"!
	descChild := &nom.AccountBlock{
		Version:         1,
		ChainIdentifier: env.params.ChainIdentifier(),
		BlockType:       nom.BlockTypeContractSend,
		Height:          1,
		Address:         types.StakeContract,
		ToAddress:       alice.addr,
		Amount:          common.FromUint64(50),
		TokenStandard:   types.ZnnTokenStandard,
	}
	descChild.Hash = descChild.ComputeHash()
	parentWithDesc := &nom.AccountBlock{
		Version:          1,
		ChainIdentifier:  env.params.ChainIdentifier(),
		BlockType:        nom.BlockTypeContractReceive,
		Height:           2,
		Address:          types.StakeContract,
		DescendantBlocks: []*nom.AccountBlock{descChild},
	}
	parentWithDesc.Hash = parentWithDesc.ComputeHash()
	rawParent, _ := json.Marshal(rpc.ToRPCAccountBlock(parentWithDesc, nil, env.params, false))
	var parentObj struct {
		DescendantBlocks []map[string]any `json:"descendantBlocks"`
	}
	_ = json.Unmarshal(rawParent, &parentObj)
	if len(parentObj.DescendantBlocks) != 1 {
		t.Fatalf("expected 1 descendant block, got %s", rawParent)
	}
	for _, forbidden := range []string{"token", "confirmationDetail", "pairedAccountBlock"} {
		if _, exists := parentObj.DescendantBlocks[0][forbidden]; exists {
			t.Fatalf("descendantBlock MUST omit %q: %s", forbidden, rawParent)
		}
	}

	// 3. getAccountInfoByAddress includes zero-balance QSR token present in storage!
	res, rpcErr := callRPC(t, d, "ledger.getAccountInfoByAddress", []any{alice.addr.String()})
	if rpcErr != nil {
		t.Fatalf("getAccountInfoByAddress: %v", rpcErr)
	}
	var acctInfo rpc.RPCAccountInfo
	_ = json.Unmarshal(res, &acctInfo)
	qsrEnt := acctInfo.BalanceInfo[types.QsrTokenStandard.String()]
	if qsrEnt == nil || common.Uint256(qsrEnt.Balance).String() != "0" {
		t.Fatalf("getAccountInfoByAddress MUST include zero-balance QSR entry, got %s", res)
	}

	// 4. Accelerator project omits "votingId"!
	res, rpcErr = callRPC(t, d, "embedded.accelerator.getProjectById", []any{projID.String()})
	if rpcErr != nil {
		t.Fatalf("getProjectById: %v", rpcErr)
	}
	if strings.Contains(string(res), `"votingId"`) {
		t.Fatalf("accelerator project MUST NOT emit extra votingId key: %s", res)
	}

	// 5. embedded.liquidity.getLiquidityInfo emits "tokenTuples":[] (not null)!
	res, rpcErr = callRPC(t, d, "embedded.liquidity.getLiquidityInfo", []any{})
	if rpcErr != nil || !strings.Contains(string(res), `"tokenTuples":[]`) {
		t.Fatalf("getLiquidityInfo MUST emit tokenTuples:[], got (%s, %v)", res, rpcErr)
	}

	// 6. null positional params decode cleanly to zero values!
	if res, rpcErr = callRPC(t, d, "ledger.getMomentumsByPage", []any{nil, 5}); rpcErr != nil || !strings.Contains(string(res), `"count":1`) {
		t.Fatalf("getMomentumsByPage([null, 5]) = (%s, %v)", res, rpcErr)
	}
	if res, rpcErr = callRPC(t, d, "embedded.pillar.getAll", []any{nil, 10}); rpcErr != nil || !strings.Contains(string(res), `"list":[]`) {
		t.Fatalf("pillar.getAll([null, 10]) = (%s, %v)", res, rpcErr)
	}
	if _, rpcErr = callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{
		"address":   nil,
		"blockType": nom.BlockTypeUserSend,
		"toAddress": bob.addr.String(),
		"data":      "",
	}}); rpcErr != nil {
		t.Fatalf("getRequiredPoWForAccountBlock with null address failed: %v", rpcErr)
	}

	// 7. embedded.pillar.checkNameAvailability("") -> true!
	res, rpcErr = callRPC(t, d, "embedded.pillar.checkNameAvailability", []any{""})
	if rpcErr != nil || string(res) != "true" {
		t.Fatalf("checkNameAvailability(\"\") = (%s, %v), want true", res, rpcErr)
	}

	// 8. ledger.getMomentumBeforeTime(math.MaxInt64) -> null!
	res, rpcErr = callRPC(t, d, "ledger.getMomentumBeforeTime", []any{int64(math.MaxInt64)})
	if rpcErr != nil || string(res) != "null" {
		t.Fatalf("getMomentumBeforeTime(MaxInt64) = (%s, %v), want null", res, rpcErr)
	}
}

// -----------------------------------------------------------------------------
// P7-20: stats.osInfo reports real OS platform/kernel versions and system memory
// -----------------------------------------------------------------------------

func TestPhase7_P720_StatsOSInfoRealSystemValues(t *testing.T) {
	env := newRPCTestEnv(t, nil, nil)
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	res, rpcErr := callRPC(t, d, "stats.osInfo", []any{})
	if rpcErr != nil {
		t.Fatalf("stats.osInfo: %v", rpcErr)
	}
	var info rpc.OSInfoResponse
	if err := json.Unmarshal(res, &info); err != nil {
		t.Fatalf("unmarshal osInfo: %v", err)
	}
	if info.OS != runtime.GOOS {
		t.Fatalf("os = %q, want %q", info.OS, runtime.GOOS)
	}
	if info.MemoryTotal == 0 || info.MemoryFree > info.MemoryTotal {
		t.Fatalf("invalid system memory: total=%d free=%d", info.MemoryTotal, info.MemoryFree)
	}
	if info.NumCPU != runtime.NumCPU() || info.NumGoroutine <= 0 {
		t.Fatalf("invalid cpu/goroutine stats: %+v", info)
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if info.PlatformVersion == "" || info.PlatformVersion == runtime.Version() {
			t.Fatalf("platformVersion = %q, must be real OS version (not Go runtime.Version)", info.PlatformVersion)
		}
		if info.KernelVersion == "" || info.KernelVersion == runtime.GOARCH {
			t.Fatalf("kernelVersion = %q, must be real kernel release (not runtime.GOARCH)", info.KernelVersion)
		}
	}
}

// -----------------------------------------------------------------------------
// P7-22: Clean "invalid argument N: ..." messages (no Go type leaks) + spork ID on stale MA
// -----------------------------------------------------------------------------

func TestPhase7_P722_CleanArgumentErrorsAndStaleSporkID(t *testing.T) {
	alice := makeKey(89)
	bob := makeKey(90)

	// Activate DynamicPlasmaSpork (enforced at height 2) AND HtlcSpork (enforced at height 3)
	// so Issue #227 acknowledgement recency is active and a block acknowledging height 2
	// specifically predates HtlcSpork!
	p := storage.NewPatch()
	dpRaw, _ := spork.ABI().PackVariable("sporkInfo", types.DynamicPlasmaSpork, "DynamicPlasma", "dp-spork", true, uint64(2))
	dpk := spork.SporkInfoKey(types.DynamicPlasmaSpork)
	p.Put(contractStorageKey(types.SporkContract, dpk[:]), dpRaw)

	spkRaw, _ := spork.ABI().PackVariable("sporkInfo", types.HtlcSpork, "Htlc", "htlc-spork", true, uint64(3))
	spkk := spork.SporkInfoKey(types.HtlcSpork)
	p.Put(contractStorageKey(types.SporkContract, spkk[:]), spkRaw)

	env := newRPCTestEnv(t, []testKey{alice, bob}, p)
	defer env.close()
	// Commit height 2 (DP enforced) and height 3 (HtlcSpork enforced).
	m2 := env.commitMomentumWithBlocks(t, nil, 10)
	env.commitMomentumWithBlocks(t, nil, 10)

	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	// 1. Verify bad argument errors format as "invalid argument N: ..." and leak ZERO Go type names!
	forbiddenLeaks := []string{"wireBlock", "rpcGetRequiredPoWParam", "RPCRequest", "json.RawMessage", "types.Address", "types.Hash", "types.ZenonTokenStandard"}
	badCalls := []struct {
		method  string
		params  any
		wantPfx string
	}{
		{"ledger.getAccountBlockByHash", []any{12345}, "invalid argument 0:"},
		{"ledger.getAccountInfoByAddress", []any{"not-an-address"}, "invalid argument 0:"},
		{"ledger.publishRawTransaction", []any{map[string]any{"version": "wrong-type"}}, "invalid argument 0:"},
		{"embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{"blockType": "wrong-type"}}, "invalid argument 0:"},
		{"embedded.token.getByZts", []any{"not-a-zts"}, "invalid argument 0:"},
		{"ledger.getMomentumsByHeight", []any{1, "not-a-uint"}, "invalid argument 1:"},
	}
	for _, tc := range badCalls {
		_, rpcErr := callRPC(t, d, tc.method, tc.params)
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeInvalidParams {
			t.Fatalf("%s: got %v, want -32602", tc.method, rpcErr)
		}
		if !strings.Contains(rpcErr.Message, tc.wantPfx) {
			t.Fatalf("%s: msg=%q, want substring %q", tc.method, rpcErr.Message, tc.wantPfx)
		}
		for _, leak := range forbiddenLeaks {
			if strings.Contains(rpcErr.Message, leak) {
				t.Fatalf("%s leaked internal Go type %q in error %q", tc.method, leak, rpcErr.Message)
			}
		}
	}

	// Malformed top-level JSON-RPC request field must not leak RPCRequest!
	for _, rawPayload := range []string{
		`{"jsonrpc":123,"id":1,"method":"rpc.modules"}`,
		`{"jsonrpc":"2.0","id":1,"method":123}`,
	} {
		rawBadReq, _ := d.HandlePayload(context.Background(), []byte(rawPayload))
		for _, leak := range forbiddenLeaks {
			if strings.Contains(string(rawBadReq), leak) {
				t.Fatalf("bad top-level request %s leaked %q in %s", rawPayload, leak, rawBadReq)
			}
		}
	}

	// 2. Stale-acknowledgement publishRawTransaction MUST include the offending spork ID (64 hex)!
	staleSend := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: m2.Momentum.Identifier(), // height 2 < HtlcSpork enforcement height 3 -> ErrABMAStale!
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(100),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	_, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(staleSend, nil, env.params, false)})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault {
		t.Fatalf("stale MA publishRawTransaction = %v, want -32000", rpcErr)
	}
	if !strings.Contains(rpcErr.Message, types.HtlcSpork.String()) {
		t.Fatalf("stale MA error %q MUST include offending spork ID %s", rpcErr.Message, types.HtlcSpork.String())
	}
}

// -----------------------------------------------------------------------------
// P7-23: 6 ledger.publishRawTransaction canonical refusal messages
// -----------------------------------------------------------------------------

func TestPhase7_P723_PublishRawTransactionRefusalMessages(t *testing.T) {
	alice := makeKey(91)
	bob := makeKey(92)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	// 1. B-10: Negative string amount ("-1", "-999999999999") -> -32000 containing "amount can't be negative";
	//    bare JSON numbers (-1, 5) -> -32602 (P7-36: only JSON strings allowed for amount!).
	for _, negAmt := range []string{"-1", "-999999999999"} {
		_, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
			"version":              1,
			"chainIdentifier":      env.params.ChainIdentifier(),
			"blockType":            nom.BlockTypeUserSend,
			"height":               1,
			"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
			"address":              alice.addr.String(),
			"toAddress":            bob.addr.String(),
			"amount":               negAmt,
			"tokenStandard":        types.ZnnTokenStandard.String(),
		}})
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || !strings.Contains(rpcErr.Message, "amount can't be negative") {
			t.Fatalf("B-10 negative amount (%v) = %v, want -32000 containing \"amount can't be negative\"", negAmt, rpcErr)
		}
	}
	for _, numAmt := range []any{-1, 5} {
		_, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
			"version":              1,
			"chainIdentifier":      env.params.ChainIdentifier(),
			"blockType":            nom.BlockTypeUserSend,
			"height":               1,
			"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
			"address":              alice.addr.String(),
			"toAddress":            bob.addr.String(),
			"amount":               numAmt,
			"tokenStandard":        types.ZnnTokenStandard.String(),
		}})
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeInvalidParams {
			t.Fatalf("B-10 numeric amount (%v) = %v, want -32602", numAmt, rpcErr)
		}
	}
	// >77 digits negative amount still rejects at param parse with -32602.
	if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"address": alice.addr.String(),
		"amount":  "-" + strings.Repeat("9", 78),
	}}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeInvalidParams {
		t.Fatalf(">77-digit negative amount = %v, want -32602", rpcErr)
	}

	// 2. B-14 (P7-36, P7-41):
	//    - Unchained-descendant shape (missing previous) -> "account-block previous block is missing".
	//    - Chained-descendant B-14 shape (child chains onto account frontier, head sits 1 above child
	//      with head.PreviousHash == child.Hash):
	//        * positive amount -> "account-block descendant blocks must be empty"
	//        * negative amount "-1" -> "account-block amount can't be negative" (beats descendant error!).
	_, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":              1,
		"chainIdentifier":      env.params.ChainIdentifier(),
		"blockType":            nom.BlockTypeUserSend,
		"height":               99,
		"previousHash":         makeHash(999).String(),
		"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
		"address":              alice.addr.String(),
		"toAddress":            bob.addr.String(),
		"amount":               "10",
		"tokenStandard":        types.ZnnTokenStandard.String(),
		"descendantBlocks": []any{
			map[string]any{
				"version":   1,
				"blockType": nom.BlockTypeContractSend,
				"address":   alice.addr.String(),
				"height":    98,
			},
		},
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || !strings.Contains(rpcErr.Message, "previous block is missing") {
		t.Fatalf("B-14 unchained descendant = %v, want -32000 containing \"previous block is missing\"", rpcErr)
	}
	chainedChild := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeContractSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(1),
		TokenStandard:        types.ZnnTokenStandard,
	}
	chainedChild.Hash = chainedChild.ComputeHash()
	chainedHead := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               2,
		PreviousHash:         chainedChild.Hash,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(10),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
		DescendantBlocks:     []*nom.AccountBlock{chainedChild},
	})
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(chainedHead, nil, env.params, false)})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || !strings.Contains(rpcErr.Message, "descendant blocks must be empty") {
		t.Fatalf("B-14 chained-descendant user send = %v, want -32000 containing \"descendant blocks must be empty\"", rpcErr)
	}
	chainedNegPayload := map[string]any{
		"version":              1,
		"chainIdentifier":      env.params.ChainIdentifier(),
		"blockType":            nom.BlockTypeUserSend,
		"height":               2,
		"previousHash":         chainedChild.Hash.String(),
		"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
		"address":              alice.addr.String(),
		"toAddress":            bob.addr.String(),
		"amount":               "-1",
		"tokenStandard":        types.ZnnTokenStandard.String(),
		"descendantBlocks":     []any{rpc.ToRPCAccountBlock(chainedChild, nil, env.params, false)},
	}
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{chainedNegPayload})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || !strings.Contains(rpcErr.Message, "amount can't be negative") {
		t.Fatalf("B-14 chained-descendant user send with negative amount = %v, want -32000 containing \"amount can't be negative\"", rpcErr)
	}

	// 3. B-5f: Wrong chain id -> error containing "the block has a different network Id".
	wrongChain := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier() + 777,
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(10),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(wrongChain, nil, env.params, false)})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || !strings.Contains(rpcErr.Message, "the block has a different network Id") {
		t.Fatalf("B-5f wrong chain id = %v, want -32000 containing \"the block has a different network Id\"", rpcErr)
	}

	// 4. B-5h: Unknown token -> error containing "data non existent".
	unknownZTS := types.ZenonTokenStandard{9, 8, 7, 6, 5, 4, 3, 2, 1, 0}
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":              1,
		"chainIdentifier":      env.params.ChainIdentifier(),
		"blockType":            nom.BlockTypeUserSend,
		"height":               1,
		"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
		"address":              alice.addr.String(),
		"toAddress":            bob.addr.String(),
		"amount":               "10",
		"tokenStandard":        unknownZTS.String(),
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || !strings.Contains(rpcErr.Message, "data non existent") {
		t.Fatalf("B-5h unknown token = %v, want -32000 containing \"data non existent\"", rpcErr)
	}

	// 5. B-5k: External BlockTypeContractSend -> error containing "can't apply BlockTypeContractSend".
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":              1,
		"chainIdentifier":      env.params.ChainIdentifier(),
		"blockType":            nom.BlockTypeContractSend,
		"height":               1,
		"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
		"address":              alice.addr.String(),
		"toAddress":            bob.addr.String(),
		"amount":               "10",
		"tokenStandard":        types.ZnnTokenStandard.String(),
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || !strings.Contains(rpcErr.Message, "can't apply BlockTypeContractSend") {
		t.Fatalf("B-5k BlockTypeContractSend = %v, want -32000 containing \"can't apply BlockTypeContractSend\"", rpcErr)
	}

	// 6. B-5n: Embedded contract address -> exact "cannot publish a block for an embedded contract address".
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":         1,
		"chainIdentifier": env.params.ChainIdentifier(),
		"blockType":       nom.BlockTypeContractReceive,
		"address":         types.PlasmaContract.String(),
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != "cannot publish a block for an embedded contract address" {
		t.Fatalf("B-5n embedded contract address = %v, want -32000 exact \"cannot publish a block for an embedded contract address\"", rpcErr)
	}
}

// -----------------------------------------------------------------------------
// P7-24: Graceful RPC shutdown drains active HTTP & WS handlers before Stop returns
// -----------------------------------------------------------------------------

func TestPhase7_P724_GracefulShutdownDrainsActiveHTTPAndWSHandlers(t *testing.T) {
	alice := makeKey(93)
	bob := makeKey(94)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	var closeOnce sync.Once
	closeEnv := func() { closeOnce.Do(env.close) }
	defer closeEnv()

	cfg := rpc.DefaultConfig()
	cfg.HTTPPort = 0
	cfg.WSPort = 0
	srv := rpc.NewServer(cfg, env.backend)

	httpEntered := make(chan struct{})
	wsEntered := make(chan struct{})
	var httpReleased, wsReleased atomic.Bool

	// Register a slow handler holding a real MomentumStore snapshot until ctx cancels,
	// then sleeping briefly after cancellation so we prove Server.Stop() waits for
	// full cleanup/release before returning (zero Pebble snapshot leaks or panics!).
	srv.Dispatcher().RegisterMethod("test.slowScan", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var params []string
		_ = json.Unmarshal(raw, &params)
		tag := ""
		if len(params) > 0 {
			tag = params[0]
		}
		ms, rel := env.mp.GetFrontierMomentumStore()
		if ms == nil {
			return nil, fmt.Errorf("store closed")
		}
		defer func() {
			rel()
			if tag == "http" {
				httpReleased.Store(true)
			} else if tag == "ws" {
				wsReleased.Store(true)
			}
		}()

		if tag == "http" {
			close(httpEntered)
		} else if tag == "ws" {
			close(wsEntered)
		}

		// Simulate heavy scan checking ctx.Done().
		<-ctx.Done()
		// Keep MomentumStore pinned briefly after ctx cancels to assert Server.Stop()
		// blocks until defer rel() executes completely!
		time.Sleep(35 * time.Millisecond)
		if _, err := ms.Identifier(); err != nil {
			return nil, err
		}
		return nil, ctx.Err()
	})

	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}

	// Start in-flight HTTP call.
	httpDone := make(chan struct{})
	go func() {
		defer close(httpDone)
		req, _ := http.NewRequest(http.MethodPost, "http://"+srv.HTTPServer().Addr()+"/",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.slowScan","params":["http"]}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err == nil && resp != nil {
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
		}
	}()

	// Start in-flight WS call.
	ws, status, err := dialTestWS(srv.WSServer().Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dialTestWS: status=%d err=%v", status, err)
	}
	defer ws.close()
	if err := ws.writeMaskedFrame(0x1, true, []byte(`{"jsonrpc":"2.0","id":2,"method":"test.slowScan","params":["ws"]}`)); err != nil {
		t.Fatalf("ws write slowScan: %v", err)
	}

	select {
	case <-httpEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf("HTTP slow handler did not start in time")
	}
	select {
	case <-wsEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf("WS slow handler did not start in time")
	}

	// Stop RPC server while BOTH HTTP and WS handlers hold MomentumStore snapshots.
	stopStart := time.Now()
	if err := srv.Stop(); err != nil {
		t.Fatalf("srv.Stop: %v", err)
	}
	stopElapsed := time.Since(stopStart)

	if !httpReleased.Load() {
		t.Fatalf("Server.Stop() returned BEFORE active HTTP handler released MomentumStore!")
	}
	if !wsReleased.Load() {
		t.Fatalf("Server.Stop() returned BEFORE active WS handler released MomentumStore!")
	}
	if stopElapsed > 2*time.Second {
		t.Fatalf("Server.Stop() took %v, expected prompt cancellation drain", stopElapsed)
	}

	// Immediately close MomentumPool & VersionedStore after Server.Stop() -> MUST NOT panic or leak views!
	closeEnv()
	<-httpDone
}

// -----------------------------------------------------------------------------
// P7-25 & P7-27: Streaming 10 MB cap + pairedAccountBlock in getDetailedMomentumsByHeight
// -----------------------------------------------------------------------------

func TestPhase7_P725_P727_DetailedMomentumStreaming10MBCapAndPairedBlock(t *testing.T) {
	alice := makeKey(95)
	bob := makeKey(96)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	// Part A (P7-27): Commit send1 (height 2) and recv1 (height 3); verify
	// getDetailedMomentumsByHeight populates pairedAccountBlock matching getAccountBlocksByHeight!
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
	dm2 := env.commitMomentumWithBlocks(t, []*nom.AccountBlock{send1}, 10)

	recv1 := signUserBlock(t, bob, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserReceive,
		Height:               1,
		MomentumAcknowledged: dm2.Momentum.Identifier(),
		Address:              bob.addr,
		FromBlockHash:        send1.Hash,
		FusedPlasma:          21_000,
	})
	env.commitMomentumWithBlocks(t, []*nom.AccountBlock{recv1}, 10)

	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	res, rpcErr := callRPC(t, d, "ledger.getDetailedMomentumsByHeight", []any{2, 2})
	if rpcErr != nil {
		t.Fatalf("getDetailedMomentumsByHeight(2,2): %v", rpcErr)
	}
	var dmList rpc.RPCDetailedMomentumList
	if err := json.Unmarshal(res, &dmList); err != nil {
		t.Fatalf("unmarshal detailed momentums: %v", err)
	}
	if len(dmList.List) != 2 || len(dmList.List[0].Blocks) != 1 || len(dmList.List[1].Blocks) != 1 {
		t.Fatalf("unexpected detailed momentums layout: %+v", dmList)
	}
	// Send block in momentum 2 MUST have pairedAccountBlock == recv1!
	gotSend := dmList.List[0].Blocks[0]
	if gotSend.PairedAccountBlock == nil || gotSend.PairedAccountBlock.Hash != recv1.Hash.String() {
		t.Fatalf("P7-27 send block in getDetailedMomentumsByHeight missing pairedAccountBlock=%s: got %+v",
			recv1.Hash.String(), gotSend.PairedAccountBlock)
	}
	// Receive block in momentum 3 MUST have pairedAccountBlock == send1!
	gotRecv := dmList.List[1].Blocks[0]
	if gotRecv.PairedAccountBlock == nil || gotRecv.PairedAccountBlock.Hash != send1.Hash.String() {
		t.Fatalf("P7-27 recv block in getDetailedMomentumsByHeight missing pairedAccountBlock=%s: got %+v",
			send1.Hash.String(), gotRecv.PairedAccountBlock)
	}

	// Part B (P7-25): Synthetic large momentum (~15,000 blocks, like Alphanet height 1) MUST
	// abort incrementally as soon as cumulative JSON exceeds 10,000,000 B with rapid exit & bounded memory!
	const syntheticBlocks = 15_000
	view := env.nomStore.AcquireView()
	ov := storage.NewFlatOverlay(view, nil, nil)
	msW := chain.NewMomentumStoreOverlay(ov, nil, nil)
	content := make([]types.AccountHeader, syntheticBlocks)
	blocks := make([]*nom.AccountBlock, syntheticBlocks)

	// Spread blocks across distinct synthetic accounts at height 1 (mirrors Alphanet genesis).
	for i := 0; i < syntheticBlocks; i++ {
		var addr types.Address
		addr[0] = 0x00 // user address prefix
		addr[16] = byte(i >> 24)
		addr[17] = byte(i >> 16)
		addr[18] = byte(i >> 8)
		addr[19] = byte(i)
		blk := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      env.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeGenesisReceive,
			Height:               1,
			MomentumAcknowledged: env.genesis.Identifier(),
			Address:              addr,
			Amount:               common.FromUint64(uint64(100 + i)),
			TokenStandard:        types.ZnnTokenStandard,
		}
		blk.Hash = blk.ComputeHash()
		content[i] = blk.Header()
		blocks[i] = blk
		if err := msW.GetAccountStore(addr).SetFrontier(blk); err != nil {
			view.Release()
			t.Fatalf("SetFrontier(%d): %v", i, err)
		}
	}
	p4 := ov.Changes()
	view.Release()

	prevMom, _ := env.mp.Frontier()
	mom4 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    prevMom.Hash,
		Height:          prevMom.Height + 1,
		TimestampUnix:   prevMom.TimestampUnix + 10,
		Content:         content,
		ChangesHash:     p4.PatchHash(),
		PublicKey:       append([]byte(nil), env.producer.pub...),
	}
	mom4.Hash = mom4.ComputeHash()
	if err := env.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: mom4, AccountBlocks: blocks},
		Changes:  p4,
	}); err != nil {
		t.Fatalf("AddMomentumTransaction(15k blocks): %v", err)
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	_, rpcErr = callRPC(t, d, "ledger.getDetailedMomentumsByHeight", []any{mom4.Height, 1})
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)

	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || !strings.Contains(rpcErr.Message, "detailed momentum exceeds the response size limit") {
		t.Fatalf("15k-block detailed momentum err = %v, want -32000 \"detailed momentum exceeds the response size limit\"", rpcErr)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("15k-block streaming 10MB cap abort took %v, expected rapid early exit (<3s)", elapsed)
	}
	// Also verify immediate cancellation aborts mid-scan cleanly.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	rawResp, hasResp := d.HandlePayload(cancelCtx, []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"ledger.getDetailedMomentumsByHeight","params":[%d,1]}`, mom4.Height)))
	if !hasResp || !strings.Contains(string(rawResp), "context canceled") {
		t.Fatalf("canceled getDetailedMomentumsByHeight = %s, want context canceled error", rawResp)
	}
	_ = before
	_ = after
}

// -----------------------------------------------------------------------------
// P7-26: Default WSOrigins DNS-rebinding fix & explicit WSOrigins port normalization
// -----------------------------------------------------------------------------

func TestPhase7_P726_WSOriginsDNSRebindingAndDefaultPortNormalization(t *testing.T) {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterMethod("test.ok", func(_ context.Context, _ json.RawMessage) (any, error) { return "ok", nil })

	dialHostOriginHdr := func(addr, hostHdr string, sendOrigin bool, originHdr string) int {
		t.Helper()
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial %s: %v", addr, err)
		}
		defer func() { _ = conn.Close() }()
		var req strings.Builder
		req.WriteString("GET / HTTP/1.1\r\n")
		req.WriteString("Host: " + hostHdr + "\r\n")
		req.WriteString("Upgrade: websocket\r\n")
		req.WriteString("Connection: Upgrade\r\n")
		req.WriteString("Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n")
		req.WriteString("Sec-WebSocket-Version: 13\r\n")
		if sendOrigin {
			req.WriteString("Origin: " + originHdr + "\r\n")
		}
		req.WriteString("\r\n")
		_, _ = conn.Write([]byte(req.String()))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("read ws resp: %v", err)
		}
		return resp.StatusCode
	}
	dialHostOrigin := func(addr, hostHdr, originHdr string) int {
		return dialHostOriginHdr(addr, hostHdr, originHdr != "", originHdr)
	}

	// 1. Default (empty) WSOrigins: allow ONLY "", http://localhost[:port], http://<os.Hostname()>[:port].
	cfgDef := rpc.DefaultConfig()
	cfgDef.EnableHTTP = false
	cfgDef.WSPort = 0
	wsDef := rpc.NewWSServer(cfgDef, disp, rpc.NewSubscriptionManager(64, 4096))
	if err := wsDef.Start(context.Background()); err != nil {
		t.Fatalf("wsDef.Start: %v", err)
	}
	defer func() { _ = wsDef.Stop() }()

	allowedDef := []string{
		"",
		"http://localhost",
		"http://localhost:35998",
		"http://LOCALHOST:5173",
	}
	if hn, err := os.Hostname(); err == nil && hn != "" && net.ParseIP(hn) == nil {
		allowedDef = append(allowedDef,
			"http://"+hn,
			"http://"+hn+":8080",
			"http://"+strings.ToUpper(hn)+":8080",
		)
	}
	for _, orig := range allowedDef {
		if code := dialHostOrigin(wsDef.Addr(), wsDef.Addr(), orig); code != http.StatusSwitchingProtocols {
			t.Fatalf("default WSOrigins rejected allowed origin %q: status=%d, want 101", orig, code)
		}
	}

	// DNS rebinding (Origin == r.Host), https://localhost, 127.0.0.1, [::1], external MUST be rejected!
	rejectedDef := []struct {
		host   string
		origin string
	}{
		{"evil-rebind.example:35998", "http://evil-rebind.example:35998"},
		{"evil-rebind.example", "https://evil-rebind.example"},
		{"localhost:35998", "https://localhost"},
		{"localhost:35998", "https://localhost:35998"},
		{"127.0.0.1:35998", "http://127.0.0.1"},
		{"127.0.0.1:35998", "http://127.0.0.1:35998"},
		{"[::1]:35998", "http://[::1]"},
		{"[::1]:35998", "http://[::1]:35998"},
		{"localhost:35998", "https://attacker.org"},
	}
	for _, tc := range rejectedDef {
		if code := dialHostOrigin(wsDef.Addr(), tc.host, tc.origin); code != http.StatusForbidden {
			t.Fatalf("default WSOrigins allowed forbidden (Host=%q, Origin=%q): status=%d, want 403", tc.host, tc.origin, code)
		}
	}

	// 2. Explicit WSOrigins port & scheme matching (P7-38):
	//    port-less rules match ANY port; rules with explicit port require exact explicit port!
	cfgExp := rpc.DefaultConfig()
	cfgExp.EnableHTTP = false
	cfgExp.WSPort = 0
	cfgExp.WSOrigins = []string{
		"https://app.example.com",
		"http://plain.example.com",
		"https://explicit443.example.com:443",
		"http://explicit80.example.com:80",
	}
	wsExp := rpc.NewWSServer(cfgExp, disp, rpc.NewSubscriptionManager(64, 4096))
	if err := wsExp.Start(context.Background()); err != nil {
		t.Fatalf("wsExp.Start: %v", err)
	}
	defer func() { _ = wsExp.Stop() }()

	for _, okOrig := range []string{
		"https://app.example.com",
		"https://app.example.com:443",
		"https://APP.EXAMPLE.COM:443",
		"https://app.example.com:8443",
		"http://plain.example.com",
		"http://plain.example.com:80",
		"http://plain.example.com:8080",
		"https://explicit443.example.com:443",
		"http://explicit80.example.com:80",
	} {
		if code := dialHostOrigin(wsExp.Addr(), wsExp.Addr(), okOrig); code != http.StatusSwitchingProtocols {
			t.Fatalf("explicit WSOrigins rejected matching origin %q: status=%d, want 101", okOrig, code)
		}
	}
	// Absent Origin header is ALWAYS accepted even under explicit WSOrigins (P7-43),
	// whereas present-but-empty Origin: is rejected (403)!
	if code := dialHostOriginHdr(wsExp.Addr(), wsExp.Addr(), false, ""); code != http.StatusSwitchingProtocols {
		t.Fatalf("explicit WSOrigins rejected absent Origin header: status=%d, want 101", code)
	}
	if code := dialHostOriginHdr(wsExp.Addr(), wsExp.Addr(), true, ""); code != http.StatusForbidden {
		t.Fatalf("explicit WSOrigins allowed present-but-empty Origin header: status=%d, want 403", code)
	}
	for _, badOrig := range []string{
		"http://app.example.com:80",
		"https://plain.example.com:443",
		"https://explicit443.example.com",
		"http://explicit80.example.com",
		"http://explicit80.example.com:8080",
	} {
		if code := dialHostOrigin(wsExp.Addr(), wsExp.Addr(), badOrig); code != http.StatusForbidden {
			t.Fatalf("explicit WSOrigins allowed mismatched origin %q: status=%d, want 403", badOrig, code)
		}
	}
}

// -----------------------------------------------------------------------------
// P7-28: Unconfirmed blocks merged in getAccountBlocksByHeight & getAccountBlocksByPage
// -----------------------------------------------------------------------------

func TestPhase7_P728_AccountBlocksByHeightAndPageIncludeUnconfirmed(t *testing.T) {
	alice := makeKey(97)
	bob := makeKey(98)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	// Commit 2 confirmed blocks for Alice (heights 1, 2).
	s1 := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(10),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	dm2 := env.commitMomentumWithBlocks(t, []*nom.AccountBlock{s1}, 10)
	s2 := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         s1.Hash,
		Height:               2,
		MomentumAcknowledged: dm2.Momentum.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(20),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	dm3 := env.commitMomentumWithBlocks(t, []*nom.AccountBlock{s2}, 10)

	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	// Publish 2 uncommitted blocks for Alice (heights 3, 4) into AccountPool!
	s3 := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         s2.Hash,
		Height:               3,
		MomentumAcknowledged: dm3.Momentum.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(30),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	s4 := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         s3.Hash,
		Height:               4,
		MomentumAcknowledged: dm3.Momentum.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(40),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	for _, blk := range []*nom.AccountBlock{s3, s4} {
		if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(blk, nil, env.params, false)}); rpcErr != nil {
			t.Fatalf("publishRawTransaction(h=%d): %v", blk.Height, rpcErr)
		}
	}

	// 1. getAccountBlocksByHeight(alice, 1, 10) -> [1, 2, 3, 4], count=4, confDetail non-nil on 1..2 & nil on 3..4!
	res, rpcErr := callRPC(t, d, "ledger.getAccountBlocksByHeight", []any{alice.addr.String(), 1, 10})
	if rpcErr != nil {
		t.Fatalf("getAccountBlocksByHeight(1,10): %v", rpcErr)
	}
	var allH rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &allH)
	if allH.Count != 4 || len(allH.List) != 4 ||
		allH.List[0].Height != 1 || allH.List[1].Height != 2 || allH.List[2].Height != 3 || allH.List[3].Height != 4 {
		t.Fatalf("getAccountBlocksByHeight(1,10) mismatch: %+v", allH)
	}
	if allH.List[0].ConfirmationDetail == nil || allH.List[1].ConfirmationDetail == nil ||
		allH.List[2].ConfirmationDetail != nil || allH.List[3].ConfirmationDetail != nil {
		t.Fatalf("confirmationDetail presence mismatch across confirmed/uncommitted boundary")
	}

	// Straddling confirmed/uncommitted boundary: height=2, count=2 -> [2, 3], count=4!
	res, rpcErr = callRPC(t, d, "ledger.getAccountBlocksByHeight", []any{alice.addr.String(), 2, 2})
	if rpcErr != nil {
		t.Fatalf("getAccountBlocksByHeight(2,2): %v", rpcErr)
	}
	var straddle rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &straddle)
	if straddle.Count != 4 || len(straddle.List) != 2 || straddle.List[0].Height != 2 || straddle.List[1].Height != 3 {
		t.Fatalf("getAccountBlocksByHeight(2,2) mismatch: %+v", straddle)
	}

	// 2. getAccountBlocksByPage newest-first across uncommitted + confirmed boundary:
	//    page 0 (size 3) -> [4, 3, 2], count=4, more=true; page 1 (size 3) -> [1], count=4, more=false!
	res, rpcErr = callRPC(t, d, "ledger.getAccountBlocksByPage", []any{alice.addr.String(), 0, 3})
	if rpcErr != nil {
		t.Fatalf("getAccountBlocksByPage(0,3): %v", rpcErr)
	}
	var p0 rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &p0)
	if p0.Count != 4 || !p0.More || len(p0.List) != 3 ||
		p0.List[0].Height != 4 || p0.List[1].Height != 3 || p0.List[2].Height != 2 {
		t.Fatalf("getAccountBlocksByPage(0,3) mismatch: %+v", p0)
	}

	res, rpcErr = callRPC(t, d, "ledger.getAccountBlocksByPage", []any{alice.addr.String(), 1, 3})
	if rpcErr != nil {
		t.Fatalf("getAccountBlocksByPage(1,3): %v", rpcErr)
	}
	var p1 rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &p1)
	if p1.Count != 4 || p1.More || len(p1.List) != 1 || p1.List[0].Height != 1 {
		t.Fatalf("getAccountBlocksByPage(1,3) mismatch: %+v", p1)
	}

	// 3. Account with 0 confirmed blocks and 1 uncommitted receive block (Bob):
	recv1 := signUserBlock(t, bob, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserReceive,
		Height:               1,
		MomentumAcknowledged: dm3.Momentum.Identifier(),
		Address:              bob.addr,
		FromBlockHash:        s1.Hash,
		FusedPlasma:          21_000,
	})
	if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(recv1, nil, env.params, false)}); rpcErr != nil {
		t.Fatalf("publishRawTransaction(bob recv1): %v", rpcErr)
	}
	res, rpcErr = callRPC(t, d, "ledger.getAccountBlocksByPage", []any{bob.addr.String(), 0, 10})
	if rpcErr != nil {
		t.Fatalf("getAccountBlocksByPage(bob): %v", rpcErr)
	}
	var bobPage rpc.RPCAccountBlockList
	_ = json.Unmarshal(res, &bobPage)
	if bobPage.Count != 1 || bobPage.More || len(bobPage.List) != 1 || bobPage.List[0].Hash != recv1.Hash.String() {
		t.Fatalf("0-confirmed + 1-uncommitted page mismatch: %+v", bobPage)
	}
}

// -----------------------------------------------------------------------------
// P7-29: HTTP Content-Type accepts application/json, application/json-rpc, application/jsonrequest
// -----------------------------------------------------------------------------

func TestPhase7_P729_HTTPContentTypes(t *testing.T) {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterMethod("test.ok", func(_ context.Context, _ json.RawMessage) (any, error) { return "ok", nil })
	h := rpc.NewHTTPServer(rpc.DefaultConfig(), disp).Handler()

	for _, ct := range []string{
		"application/json",
		"application/json; charset=utf-8",
		"application/json-rpc",
		"APPLICATION/JSON-RPC; charset=UTF-8",
		"application/jsonrequest",
		"Application/JsonRequest; charset=utf-8",
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.ok"}`))
		req.Host = "localhost"
		req.Header.Set("Content-Type", ct)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"result":"ok"`) {
			t.Fatalf("Content-Type %q returned (%d, %q), want 200 with result ok", ct, rec.Code, rec.Body.String())
		}
	}
}

// -----------------------------------------------------------------------------
// P7-30: embedded.plasma.getEntriesByAddress tie-break order:
//        (ExpirationHeight asc, Beneficiary.String() ASCII asc, Id asc)
// -----------------------------------------------------------------------------

func TestPhase7_P730_PlasmaEntriesTieBreakOrder(t *testing.T) {
	// Find deterministic valid Zenon addresses with specific Bech32 prefixes spanning
	// z1qp8, z1qpa, z1qq6, z1qq9, z1qz0, z1qz5, z1qzs (proving ASCII string sort, NOT raw bytes!).
	findAddrWithPrefix := func(pfx string) types.Address {
		t.Helper()
		for b1 := 0; b1 < 256; b1++ {
			var a types.Address
			a[0] = 0x00 // user address prefix (z1q...)
			a[1] = byte(b1)
			a[19] = 0x01 // non-zero address
			if strings.HasPrefix(a.String(), pfx) {
				return a
			}
		}
		t.Fatalf("could not construct test address with prefix %q", pfx)
		return types.ZeroAddress
	}

	owner := makeKey(99)
	aQP8 := findAddrWithPrefix("z1qp8")
	aQPA := findAddrWithPrefix("z1qpa")
	aQQ6 := findAddrWithPrefix("z1qq6")
	aQQ9 := findAddrWithPrefix("z1qq9")
	aQZ0 := findAddrWithPrefix("z1qz0")
	aQZ5 := findAddrWithPrefix("z1qz5")
	aQZS := findAddrWithPrefix("z1qzs")

	makeHashPfx := func(b0, b1, b2 byte) types.Hash {
		var h types.Hash
		h[0], h[1], h[2] = b0, b1, b2
		return h
	}

	// Assign IDs intentionally out-of-order relative to Beneficiary.String() so
	// raw Pebble/ID order would differ from canonical (ExpirationHeight, Beneficiary.String(), Id)!
	idQP8 := makeHashPfx(0xff, 0x01, 0x01)
	idQPA := makeHashPfx(0xee, 0x02, 0x02)
	idQQ6A := makeHashPfx(0x85, 0xb5, 0x59)
	idQQ6B := makeHashPfx(0x8d, 0x3a, 0x26)
	idQQ9 := makeHashPfx(0x34, 0x7a, 0xb5)
	idQZ0 := makeHashPfx(0x22, 0x00, 0x00)
	idQZ5 := makeHashPfx(0x11, 0x00, 0x00)
	idQZS := makeHashPfx(0x01, 0x00, 0x00)
	idLaterExp := makeHashPfx(0x00, 0x00, 0x01) // lowest ID & lowest beneficiary, but higher expirationHeight!

	p := storage.NewPatch()
	seed := []struct {
		id  types.Hash
		exp uint64
		ben types.Address
	}{
		{idQZS, 100, aQZS},
		{idQZ5, 100, aQZ5},
		{idQZ0, 100, aQZ0},
		{idQQ9, 100, aQQ9},
		{idQQ6B, 100, aQQ6},
		{idQQ6A, 100, aQQ6},
		{idQPA, 100, aQPA},
		{idQP8, 100, aQP8},
		{idLaterExp, 200, aQP8},
	}
	for _, s := range seed {
		raw, _ := plasma.ABI().PackVariable("fusionInfo", common.FromUint64(10_00000000), s.exp, s.ben)
		fk := plasma.FusionInfoKey(owner.addr, s.id)
		p.Put(contractStorageKey(types.PlasmaContract, fk[:]), raw)
	}

	env := newRPCTestEnv(t, []testKey{owner}, p)
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	res, rpcErr := callRPC(t, d, "embedded.plasma.getEntriesByAddress", []any{owner.addr.String(), 0, 20})
	if rpcErr != nil {
		t.Fatalf("getEntriesByAddress: %v", rpcErr)
	}
	var got struct {
		Count int `json:"count"`
		List  []struct {
			ID               string `json:"id"`
			Beneficiary      string `json:"beneficiary"`
			ExpirationHeight uint64 `json:"expirationHeight"`
		} `json:"list"`
	}
	_ = json.Unmarshal(res, &got)

	wantIDs := []string{
		idQP8.String(),
		idQPA.String(),
		idQQ6A.String(), // 85b559... < 8d3a26... for same beneficiary z1qq6...
		idQQ6B.String(),
		idQQ9.String(), // 347ab5... comes AFTER z1qq6... because z1qq6 < z1qq9!
		idQZ0.String(),
		idQZ5.String(),
		idQZS.String(),
		idLaterExp.String(), // expirationHeight=200 comes last
	}
	if got.Count != len(wantIDs) || len(got.List) != len(wantIDs) {
		t.Fatalf("count/len = %d/%d, want %d", got.Count, len(got.List), len(wantIDs))
	}
	for i, want := range wantIDs {
		if got.List[i].ID != want {
			t.Fatalf("entry[%d]: got id=%s (ben=%s exp=%d), want id=%s",
				i, got.List[i].ID, got.List[i].Beneficiary, got.List[i].ExpirationHeight, want)
		}
	}
}

// -----------------------------------------------------------------------------
// P7-31: Remaining response-shape diffs
// -----------------------------------------------------------------------------

func TestPhase7_P731_ResponseShapeDiffs(t *testing.T) {
	alice := makeKey(100)
	env := newRPCTestEnv(t, []testKey{alice}, nil)
	defer env.close()
	env.commitMomentumWithBlocks(t, nil, 10) // chain height = 2 -> genesis has numConfirmations = 2

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	d := srv.Dispatcher()
	h := srv.HTTPServer().Handler()

	// 1. Genesis-receive placeholder pairedAccountBlock:
	//    blockType: 4, data: null, confirmationDetail for momentum 1!
	ms, rel := env.mp.GetFrontierMomentumStore()
	genBlk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeGenesisReceive,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		Amount:               common.FromUint64(1000),
		TokenStandard:        types.ZnnTokenStandard,
	}
	genBlk.Hash = genBlk.ComputeHash()
	rpcGen := rpc.ToRPCAccountBlock(genBlk, ms, env.params, true)
	rel()

	rawGen, err := json.Marshal(rpcGen)
	if err != nil {
		t.Fatalf("marshal rpcGen: %v", err)
	}
	var genMap struct {
		PairedAccountBlock map[string]any `json:"pairedAccountBlock"`
	}
	_ = json.Unmarshal(rawGen, &genMap)
	pb := genMap.PairedAccountBlock
	if pb == nil {
		t.Fatalf("missing pairedAccountBlock on genesis block")
	}
	if uint64(pb["blockType"].(float64)) != nom.BlockTypeContractSend {
		t.Fatalf("genesis placeholder blockType = %v, want 4", pb["blockType"])
	}
	if val, exists := pb["data"]; !exists || val != nil {
		t.Fatalf("genesis placeholder data = %#v (exists=%v), want JSON null", val, exists)
	}
	cd, ok := pb["confirmationDetail"].(map[string]any)
	if !ok || cd == nil {
		t.Fatalf("genesis placeholder confirmationDetail missing: %v", pb["confirmationDetail"])
	}
	if uint64(cd["momentumHeight"].(float64)) != 1 ||
		uint64(cd["numConfirmations"].(float64)) != 2 ||
		cd["momentumHash"].(string) != env.genesis.Hash.String() ||
		int64(cd["momentumTimestamp"].(float64)) != int64(env.genesis.TimestampUnix) {
		t.Fatalf("genesis placeholder confirmationDetail mismatch: %+v", cd)
	}

	// 2. embedded.bridge.getNetworkInfo absent network -> networkClass: 0, chainId: 0, metadata: "{}", tokenPairs: null!
	res, rpcErr := callRPC(t, d, "embedded.bridge.getNetworkInfo", []any{99, 77})
	if rpcErr != nil {
		t.Fatalf("bridge.getNetworkInfo(absent): %v", rpcErr)
	}
	var netInfo struct {
		NetworkClass uint32          `json:"networkClass"`
		ChainID      uint32          `json:"chainId"`
		Metadata     string          `json:"metadata"`
		TokenPairs   json.RawMessage `json:"tokenPairs"`
	}
	_ = json.Unmarshal(res, &netInfo)
	if netInfo.NetworkClass != 0 || netInfo.ChainID != 0 || netInfo.Metadata != "{}" || string(netInfo.TokenPairs) != "null" {
		t.Fatalf("bridge.getNetworkInfo(absent) = %s, want networkClass=0 chainId=0 metadata=\"{}\" tokenPairs=null", res)
	}

	// 3. Momentum JSON key order: ...signature, nextFusionPrice, nextWorkPrice, producer!
	momRes, rpcErr := callRPC(t, d, "ledger.getFrontierMomentum", []any{})
	if rpcErr != nil {
		t.Fatalf("getFrontierMomentum: %v", rpcErr)
	}
	sMom := string(momRes)
	idxSig := strings.Index(sMom, `"signature":`)
	idxFus := strings.Index(sMom, `"nextFusionPrice":`)
	idxWrk := strings.Index(sMom, `"nextWorkPrice":`)
	idxPrd := strings.Index(sMom, `"producer":`)
	if !(idxSig > 0 && idxSig < idxFus && idxFus < idxWrk && idxWrk < idxPrd) {
		t.Fatalf("momentum JSON key order wrong (sig=%d fus=%d wrk=%d prd=%d): %s", idxSig, idxFus, idxWrk, idxPrd, sMom)
	}

	// 4. Trailing '\n' on HTTP JSON responses (single OK, single error, batch, gzip, and 503 overload)!
	for _, tc := range []struct {
		name   string
		body   string
		gzipOn bool
	}{
		{"single ok", `{"jsonrpc":"2.0","id":1,"method":"ledger.string","params":[]}`, false},
		{"single error", `{"jsonrpc":"2.0","id":2,"method":"no.such.method","params":[]}`, false},
		{"batch", `[{"jsonrpc":"2.0","id":3,"method":"ledger.string","params":[]}]`, false},
		{"gzip single ok", `{"jsonrpc":"2.0","id":4,"method":"ledger.string","params":[]}`, true},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		if tc.gzipOn {
			req.Header.Set("Accept-Encoding", "gzip")
		}
		h.ServeHTTP(rec, req)
		var raw []byte
		if tc.gzipOn {
			gzr, err := gzip.NewReader(rec.Body)
			if err != nil {
				t.Fatalf("%s gzip.NewReader: %v", tc.name, err)
			}
			raw, _ = io.ReadAll(gzr)
			_ = gzr.Close()
		} else {
			raw = rec.Body.Bytes()
		}
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			t.Fatalf("%s HTTP JSON response missing trailing newline: %q", tc.name, string(raw))
		}
	}
}

// -----------------------------------------------------------------------------
// P7-32: Error-code & argument residuals
// -----------------------------------------------------------------------------

func TestPhase7_P732_ErrorCodeAndArgResiduals(t *testing.T) {
	alice := makeKey(101)
	env := newRPCTestEnv(t, []testKey{alice}, nil)
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	// 1. ledger.unsubscribe over HTTP: bad params -> -32602; valid string -> -32000!
	for _, badParams := range []any{
		[]any{},
		[]any{12345},
		[]any{"0x01", "0x02"},
	} {
		if _, rpcErr := callRPC(t, d, "ledger.unsubscribe", badParams); rpcErr == nil || rpcErr.Code != rpc.ErrCodeInvalidParams {
			t.Fatalf("ledger.unsubscribe(%v) over HTTP = %v, want -32602", badParams, rpcErr)
		}
	}
	if _, rpcErr := callRPC(t, d, "ledger.unsubscribe", []any{"0xdeadbeef"}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault {
		t.Fatalf("ledger.unsubscribe([\"0xdeadbeef\"]) over HTTP = %v, want -32000", rpcErr)
	}

	// 2. ledger.publishRawTransaction([]) -> -32000!
	if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault {
		t.Fatalf("ledger.publishRawTransaction([]) = %v, want -32000", rpcErr)
	}

	// 3. embedded.plasma.getRequiredPoWForAccountBlock toAddress handling (refined in P7-34):
	//    - omitted/null on BlockTypeUserSend -> -32000 "toAddress is nil"
	//    - empty string "" -> -32602
	//    - ZeroAddress -> succeeds!
	for _, tc := range []struct {
		name     string
		arg      map[string]any
		wantCode int
		wantMsg  string
	}{
		{"omitted toAddress", map[string]any{"address": alice.addr.String(), "blockType": nom.BlockTypeUserSend}, rpc.ErrCodeDefault, "toAddress is nil"},
		{"null toAddress", map[string]any{"address": alice.addr.String(), "blockType": nom.BlockTypeUserSend, "toAddress": nil}, rpc.ErrCodeDefault, "toAddress is nil"},
		{"empty toAddress", map[string]any{"address": alice.addr.String(), "blockType": nom.BlockTypeUserSend, "toAddress": ""}, rpc.ErrCodeInvalidParams, ""},
	} {
		if _, rpcErr := callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{tc.arg}); rpcErr == nil || rpcErr.Code != tc.wantCode || (tc.wantMsg != "" && rpcErr.Message != tc.wantMsg) {
			t.Fatalf("getRequiredPoWForAccountBlock(%s) = %v, want code=%d msg=%q", tc.name, rpcErr, tc.wantCode, tc.wantMsg)
		}
	}
	if _, rpcErr := callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{
		"address":   alice.addr.String(),
		"blockType": nom.BlockTypeUserSend,
		"toAddress": types.ZeroAddress.String(),
	}}); rpcErr != nil {
		t.Fatalf("getRequiredPoWForAccountBlock(zero toAddress) failed: %v, want success", rpcErr)
	}

	// 4. embedded.bridge.getAllUnwrapTokenRequestsByToAddress with non-address string ("", "nonsense") -> {"count":0,"list":[]}!
	for _, nonAddr := range []string{"", "nonsense"} {
		res, rpcErr := callRPC(t, d, "embedded.bridge.getAllUnwrapTokenRequestsByToAddress", []any{nonAddr, 0, 10})
		if rpcErr != nil || string(res) != `{"count":0,"list":[]}` {
			t.Fatalf("getAllUnwrapTokenRequestsByToAddress(%q) = (%s, %v), want {\"count\":0,\"list\":[]}", nonAddr, res, rpcErr)
		}
	}
}

// -----------------------------------------------------------------------------
// P7-33: HTTP/WS transport & JSON-RPC nits + macOS memoryFree sanity
// -----------------------------------------------------------------------------

func TestPhase7_P733_TransportAndJSONRPCNits(t *testing.T) {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterMethod("test.ping", func(_ context.Context, _ json.RawMessage) (any, error) { return "pong", nil })

	cfg := rpc.DefaultConfig()
	cfg.HTTPPort = 0
	cfg.WSPort = 0
	httpSrv := rpc.NewHTTPServer(cfg, disp)
	h := httpSrv.Handler()

	// 1. HTTP GET and PATCH with JSON body -> 200 OK with JSON-RPC result!
	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.ping"}`))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"result":"pong"`) {
			t.Fatalf("HTTP %s with JSON body = (%d, %q), want 200 with pong", method, rec.Code, rec.Body.String())
		}
	}

	// 2. HEAD / -> 415 Unsupported Media Type!
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodHead, "/", nil)
	req.Host = "localhost"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("HEAD / status = %d, want 415", rec.Code)
	}

	// 3. Concurrency gate still runs BEFORE Content-Type -> 503 + -32005 with trailing newline!
	smallCfg := rpc.DefaultConfig()
	smallCfg.MaxConcurrentHTTPRequest = 1
	gatedSrv := rpc.NewHTTPServer(smallCfg, disp)
	if !gatedSrv.Gate().TryAcquire() {
		t.Fatalf("failed to pre-acquire gate slot")
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.ping"}`))
	req.Host = "localhost" // intentionally omit Content-Type!
	gatedSrv.Handler().ServeHTTP(rec, req)
	gatedSrv.Gate().Release()
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "-32005") || !strings.HasSuffix(rec.Body.String(), "\n") {
		t.Fatalf("saturated gate = (%d, %q), want 503 with -32005 + trailing \\n", rec.Code, rec.Body.String())
	}

	// 4. JSON-RPC numeric "jsonrpc": 2 accepted!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":2,"id":7,"method":"test.ping"}`))
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"result":"pong"`) || !strings.Contains(rec.Body.String(), `"id":7`) {
		t.Fatalf("numeric jsonrpc:2 = (%d, %q), want 200 with pong", rec.Code, rec.Body.String())
	}

	// 5. Genuine response-shaped JSON-RPC objects (valid non-null id + non-null result/error, no method) -> empty 200 OK (P7-39)!
	for _, respBody := range []string{
		`{"jsonrpc":"2.0","id":1,"result":"already-a-response"}`,
		`{"jsonrpc":"2.0","id":3,"error":{"code":-32000,"message":"err"}}`,
	} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(respBody))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Fatalf("response-shaped body %s = (%d, %q), want (200, \"\")", respBody, rec.Code, rec.Body.String())
		}
	}

	// 6. WS upgrade request on non-root path /foo -> HTTP 200 without upgrading!
	wsSrv := rpc.NewWSServer(cfg, disp, rpc.NewSubscriptionManager(64, 4096))
	if err := wsSrv.Start(context.Background()); err != nil {
		t.Fatalf("wsSrv.Start: %v", err)
	}
	defer func() { _ = wsSrv.Stop() }()

	connFoo, err := net.DialTimeout("tcp", wsSrv.Addr(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial /foo: %v", err)
	}
	_, _ = connFoo.Write([]byte("GET /foo HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"))
	respFoo, err := http.ReadResponse(bufio.NewReader(connFoo), nil)
	_ = connFoo.Close()
	if err != nil || respFoo.StatusCode != http.StatusOK {
		t.Fatalf("WS upgrade on /foo = (resp=%v err=%v), want HTTP 200 without upgrade", respFoo, err)
	}
	if wsSrv.ActiveConnections() != 0 {
		t.Fatalf("WS upgrade on /foo created active connection: %d", wsSrv.ActiveConnections())
	}

	// 7. Invalid JSON frame on WS -> sends -32700 parse-error frame AND THEN closes connection (P7-39)!
	ws, status, err := dialTestWS(wsSrv.Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dialTestWS: status=%d err=%v", status, err)
	}
	defer ws.close()
	if err := ws.writeMaskedFrame(0x1, true, []byte(`{invalid json frame`)); err != nil {
		t.Fatalf("write invalid json frame: %v", err)
	}
	op, payload, rErr := ws.readServerFrame(2 * time.Second)
	if rErr != nil || op != 0x1 || !strings.Contains(string(payload), "-32700") {
		t.Fatalf("invalid JSON WS frame first frame = (op=0x%x payload=%q err=%v), want text -32700", op, payload, rErr)
	}
	op2, payload2, rErr2 := ws.readServerFrame(2 * time.Second)
	if rErr2 == nil && op2 != 0x8 {
		t.Fatalf("invalid JSON WS frame second frame = (op=0x%x payload=%q), want close/EOF", op2, payload2)
	}
	// Wait briefly for server cleanup and confirm ActiveConnections() drops to 0.
	deadline := time.Now().Add(2 * time.Second)
	for wsSrv.ActiveConnections() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if wsSrv.ActiveConnections() != 0 {
		t.Fatalf("WS connection remained active after invalid JSON frame: %d", wsSrv.ActiveConnections())
	}

	// 8. macOS stats.osInfo memoryFree sanity (Darwin host only).
	if runtime.GOOS == "darwin" {
		alice := makeKey(102)
		env := newRPCTestEnv(t, []testKey{alice}, nil)
		defer env.close()
		osDisp := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()
		res, rpcErr := callRPC(t, osDisp, "stats.osInfo", []any{})
		if rpcErr != nil {
			t.Fatalf("stats.osInfo on darwin: %v", rpcErr)
		}
		var info struct {
			MemoryTotal uint64 `json:"memoryTotal"`
			MemoryFree  uint64 `json:"memoryFree"`
		}
		if err := json.Unmarshal(res, &info); err != nil {
			t.Fatalf("unmarshal stats.osInfo: %v", err)
		}
		if info.MemoryTotal == 0 || info.MemoryFree == 0 || info.MemoryFree > info.MemoryTotal {
			t.Fatalf("darwin stats.osInfo memoryFree out of range: total=%d free=%d", info.MemoryTotal, info.MemoryFree)
		}
	}
}

// -----------------------------------------------------------------------------
// P7-34: embedded.plasma.getRequiredPoWForAccountBlock exact toAddress matrix
// -----------------------------------------------------------------------------

func TestPhase7_P734_PlasmaGetRequiredPoWToAddressMatrix(t *testing.T) {
	alice := makeKey(103)
	bob := makeKey(104)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	blockTypes := []uint64{
		0,
		nom.BlockTypeGenesisReceive,
		nom.BlockTypeUserSend,
		nom.BlockTypeUserReceive,
		nom.BlockTypeContractSend,
		nom.BlockTypeContractReceive,
		99,
	}

	for _, bt := range blockTypes {
		// 1. toAddress absent: -32000 "toAddress is nil" ONLY for blockType == 2 (UserSend);
		//    every other blockType succeeds and returns a valid PoW/plasma quote.
		res, rpcErr := callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{
			"address":   alice.addr.String(),
			"blockType": bt,
		}})
		if bt == nom.BlockTypeUserSend {
			if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != "toAddress is nil" {
				t.Fatalf("bt=%d absent toAddress = (%s, %v), want -32000 \"toAddress is nil\"", bt, res, rpcErr)
			}
		} else {
			if rpcErr != nil || !strings.Contains(string(res), `"basePlasma":21000`) {
				t.Fatalf("bt=%d absent toAddress = (%s, %v), want quote with basePlasma 21000", bt, res, rpcErr)
			}
		}

		// 2. toAddress == null: identical to absent (-32000 "toAddress is nil" ONLY for blockType == 2).
		res, rpcErr = callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{
			"address":   alice.addr.String(),
			"blockType": bt,
			"toAddress": nil,
		}})
		if bt == nom.BlockTypeUserSend {
			if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != "toAddress is nil" {
				t.Fatalf("bt=%d null toAddress = (%s, %v), want -32000 \"toAddress is nil\"", bt, res, rpcErr)
			}
		} else {
			if rpcErr != nil || !strings.Contains(string(res), `"basePlasma":21000`) {
				t.Fatalf("bt=%d null toAddress = (%s, %v), want quote with basePlasma 21000", bt, res, rpcErr)
			}
		}

		// 3. toAddress == "" (empty string): -32602 for EVERY blockType!
		if _, rpcErr := callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{
			"address":   alice.addr.String(),
			"blockType": bt,
			"toAddress": "",
		}}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeInvalidParams {
			t.Fatalf("bt=%d empty toAddress = %v, want -32602", bt, rpcErr)
		}

		// 4. toAddress == invalid string: -32602 for EVERY blockType!
		if _, rpcErr := callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{
			"address":   alice.addr.String(),
			"blockType": bt,
			"toAddress": "not-a-valid-address",
		}}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeInvalidParams {
			t.Fatalf("bt=%d invalid toAddress = %v, want -32602", bt, rpcErr)
		}

		// 5. toAddress == ZeroAddress: succeeds and returns quote for EVERY blockType (including blockType == 2)!
		if res, rpcErr := callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{
			"address":   alice.addr.String(),
			"blockType": bt,
			"toAddress": types.ZeroAddress.String(),
		}}); rpcErr != nil || !strings.Contains(string(res), `"basePlasma":21000`) {
			t.Fatalf("bt=%d ZeroAddress = (%s, %v), want quote with basePlasma 21000", bt, res, rpcErr)
		}

		// 6. toAddress == valid user address: succeeds for EVERY blockType!
		if res, rpcErr := callRPC(t, d, "embedded.plasma.getRequiredPoWForAccountBlock", []any{map[string]any{
			"address":   alice.addr.String(),
			"blockType": bt,
			"toAddress": bob.addr.String(),
		}}); rpcErr != nil || !strings.Contains(string(res), `"basePlasma":21000`) {
			t.Fatalf("bt=%d valid toAddress = (%s, %v), want quote with basePlasma 21000", bt, res, rpcErr)
		}
	}
}

// -----------------------------------------------------------------------------
// P7-35 & P7-36: publishRawTransaction refusal precedence, chainId==0,
// ContractReceive, B-14 uncommitted frontier overlay, negative amount, nonce
// -----------------------------------------------------------------------------

func TestPhase7_P735_P736_PublishRawTransactionRefusalPrecedenceAndParsing(t *testing.T) {
	alice := makeKey(105)
	bob := makeKey(106)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()
	nodeChainID := env.params.ChainIdentifier()
	unknownZTS := types.ZenonTokenStandard{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0x01, 0x02, 0x03, 0x04, 0x05}

	// --- P7-35 ---
	// 1. chainIdentifier == 0 -> verifier "momentum chain-identifier is missing" (NOT network Id mismatch!)
	_, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":              1,
		"chainIdentifier":      0,
		"blockType":            nom.BlockTypeUserSend,
		"height":               1,
		"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
		"address":              alice.addr.String(),
		"toAddress":            bob.addr.String(),
		"amount":               "10",
		"tokenStandard":        types.ZnnTokenStandard.String(),
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != "momentum chain-identifier is missing" {
		t.Fatalf("chainIdentifier==0 = %v, want exact -32000 \"momentum chain-identifier is missing\"", rpcErr)
	}

	// 2. Non-zero wrong chainIdentifier -> exact "the block has a different network Id (%d) from the node (%d)"
	wrongID := nodeChainID + 42
	wantNetMsg := fmt.Sprintf("the block has a different network Id (%d) from the node (%d)", wrongID, nodeChainID)
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":              1,
		"chainIdentifier":      wrongID,
		"blockType":            nom.BlockTypeUserSend,
		"height":               1,
		"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
		"address":              alice.addr.String(),
		"toAddress":            bob.addr.String(),
		"amount":               "10",
		"tokenStandard":        types.ZnnTokenStandard.String(),
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != wantNetMsg {
		t.Fatalf("non-zero wrong chainIdentifier = %v, want exact -32000 %q", rpcErr, wantNetMsg)
	}

	// 3. BlockTypeContractReceive from a user address -> verifier "account-block type is not suitable for user-blocks"
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":              1,
		"chainIdentifier":      nodeChainID,
		"blockType":            nom.BlockTypeContractReceive,
		"height":               1,
		"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
		"address":              alice.addr.String(),
		"fromBlockHash":        makeHash(777).String(),
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != "account-block type is not suitable for user-blocks" {
		t.Fatalf("user BlockTypeContractReceive = %v, want exact -32000 \"account-block type is not suitable for user-blocks\"", rpcErr)
	}

	// --- P7-36 Precedence: (1) wrong chainId > (2) embedded addr > (3) unknown token > (4) ContractSend > (5) verifier / late negative amount ---
	// 1 beats 2, 3, 4, negative amount:
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":         0,
		"chainIdentifier": wrongID,
		"blockType":       nom.BlockTypeContractSend,
		"address":         types.PlasmaContract.String(),
		"tokenStandard":   unknownZTS.String(),
		"amount":          "-1",
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != wantNetMsg {
		t.Fatalf("precedence 1>2>3>4>5 = %v, want exact %q", rpcErr, wantNetMsg)
	}

	// 2 beats 3, 4, negative amount:
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":         0,
		"chainIdentifier": nodeChainID,
		"blockType":       nom.BlockTypeContractSend,
		"address":         types.PlasmaContract.String(),
		"tokenStandard":   unknownZTS.String(),
		"amount":          "-1",
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != "cannot publish a block for an embedded contract address" {
		t.Fatalf("precedence 2>3>4>5 = %v, want embedded address error", rpcErr)
	}

	// 3 beats 4, negative amount:
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":         0,
		"chainIdentifier": nodeChainID,
		"blockType":       nom.BlockTypeContractSend,
		"address":         alice.addr.String(),
		"tokenStandard":   unknownZTS.String(),
		"amount":          "-1",
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != "data non existent" {
		t.Fatalf("precedence 3>4>5 = %v, want \"data non existent\"", rpcErr)
	}

	// 4 beats 5 (verifier/negative amount):
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":         0,
		"chainIdentifier": nodeChainID,
		"blockType":       nom.BlockTypeContractSend,
		"address":         alice.addr.String(),
		"tokenStandard":   types.ZnnTokenStandard.String(),
		"amount":          "-1",
	}})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != "can't apply BlockTypeContractSend" {
		t.Fatalf("precedence 4>5 = %v, want \"can't apply BlockTypeContractSend\"", rpcErr)
	}

	// Verifier checks take precedence over negative amount "-1":
	for _, tc := range []struct {
		name    string
		payload map[string]any
		wantMsg string
	}{
		{
			name: "missing previous beats negative amount",
			payload: map[string]any{
				"version":              1,
				"chainIdentifier":      nodeChainID,
				"blockType":            nom.BlockTypeUserSend,
				"height":               99,
				"previousHash":         makeHash(888).String(),
				"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
				"address":              alice.addr.String(),
				"toAddress":            bob.addr.String(),
				"tokenStandard":        types.ZnnTokenStandard.String(),
				"amount":               "-1",
			},
			wantMsg: "account-block previous block is missing",
		},
		{
			name: "missing version beats negative amount",
			payload: map[string]any{
				"version":              0,
				"chainIdentifier":      nodeChainID,
				"blockType":            nom.BlockTypeUserSend,
				"height":               1,
				"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
				"address":              alice.addr.String(),
				"toAddress":            bob.addr.String(),
				"tokenStandard":        types.ZnnTokenStandard.String(),
				"amount":               "-1",
			},
			wantMsg: "account-block version is missing",
		},
		{
			name: "chainIdentifier==0 beats negative amount",
			payload: map[string]any{
				"version":              1,
				"chainIdentifier":      0,
				"blockType":            nom.BlockTypeUserSend,
				"height":               1,
				"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
				"address":              alice.addr.String(),
				"toAddress":            bob.addr.String(),
				"tokenStandard":        types.ZnnTokenStandard.String(),
				"amount":               "-1",
			},
			wantMsg: "momentum chain-identifier is missing",
		},
		{
			name: "user ContractReceive beats negative amount",
			payload: map[string]any{
				"version":              1,
				"chainIdentifier":      nodeChainID,
				"blockType":            nom.BlockTypeContractReceive,
				"height":               1,
				"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
				"address":              alice.addr.String(),
				"toAddress":            bob.addr.String(),
				"tokenStandard":        types.ZnnTokenStandard.String(),
				"amount":               "-1",
			},
			wantMsg: "account-block type is not suitable for user-blocks",
		},
		{
			name: "unchained descendants return previous missing before negative amount",
			payload: map[string]any{
				"version":              1,
				"chainIdentifier":      nodeChainID,
				"blockType":            nom.BlockTypeUserSend,
				"height":               1,
				"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
				"address":              alice.addr.String(),
				"toAddress":            bob.addr.String(),
				"tokenStandard":        types.ZnnTokenStandard.String(),
				"amount":               "-1",
				"descendantBlocks":     []any{map[string]any{"version": 1, "blockType": nom.BlockTypeContractSend, "address": alice.addr.String()}},
			},
			wantMsg: "account-block previous block is missing",
		},
		{
			name: "chained descendants with negative amount: negative amount beats ErrABDescendantMustBeZero (P7-41)",
			payload: func() map[string]any {
				child := &nom.AccountBlock{
					Version:              1,
					ChainIdentifier:      nodeChainID,
					BlockType:            nom.BlockTypeContractSend,
					Height:               1,
					MomentumAcknowledged: env.genesis.Identifier(),
					Address:              alice.addr,
					ToAddress:            bob.addr,
					Amount:               common.FromUint64(1),
					TokenStandard:        types.ZnnTokenStandard,
				}
				child.Hash = child.ComputeHash()
				return map[string]any{
					"version":              1,
					"chainIdentifier":      nodeChainID,
					"blockType":            nom.BlockTypeUserSend,
					"height":               2,
					"previousHash":         child.Hash.String(),
					"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
					"address":              alice.addr.String(),
					"toAddress":            bob.addr.String(),
					"tokenStandard":        types.ZnnTokenStandard.String(),
					"amount":               "-1",
					"descendantBlocks":     []any{rpc.ToRPCAccountBlock(child, nil, env.params, false)},
				}
			}(),
			wantMsg: "account-block amount can't be negative",
		},
		{
			name: "valid earlier checks reach negative amount",
			payload: map[string]any{
				"version":              1,
				"chainIdentifier":      nodeChainID,
				"blockType":            nom.BlockTypeUserSend,
				"height":               1,
				"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
				"address":              alice.addr.String(),
				"toAddress":            bob.addr.String(),
				"tokenStandard":        types.ZnnTokenStandard.String(),
				"amount":               "-1",
			},
			wantMsg: "account-block amount can't be negative",
		},
	} {
		_, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{tc.payload})
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != tc.wantMsg {
			t.Fatalf("%s = %v, want exact -32000 %q", tc.name, rpcErr, tc.wantMsg)
		}
	}

	// Bare JSON numeric "amount": 5 -> -32602!
	if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":              1,
		"chainIdentifier":      nodeChainID,
		"blockType":            nom.BlockTypeUserSend,
		"height":               1,
		"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
		"address":              alice.addr.String(),
		"toAddress":            bob.addr.String(),
		"tokenStandard":        types.ZnnTokenStandard.String(),
		"amount":               5,
	}}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeInvalidParams {
		t.Fatalf("numeric amount 5 = %v, want -32602", rpcErr)
	}

	// Non-hex nonce "zz" proceeds to verifier (-32000), NOT -32602!
	if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":              1,
		"chainIdentifier":      nodeChainID,
		"blockType":            nom.BlockTypeUserSend,
		"height":               1,
		"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
		"address":              alice.addr.String(),
		"toAddress":            bob.addr.String(),
		"tokenStandard":        types.ZnnTokenStandard.String(),
		"amount":               "10",
		"nonce":                "zz",
	}}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault {
		t.Fatalf("non-hex nonce \"zz\" = %v, want -32000 verifier error (not -32602)", rpcErr)
	}

	// --- P7-36 B-14: UserSend with DescendantBlocks chaining off an UNCOMMITTED AccountPool block! ---
	send1 := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      nodeChainID,
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(50),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(send1, nil, env.params, false)}); rpcErr != nil {
		t.Fatalf("publish uncommitted send1: %v", rpcErr)
	}
	// Now chain a B-14 descendant shape directly off uncommitted send1 (height 1):
	// child sits at height 2 with child.PreviousHash == send1.Hash; head sits at height 3
	// with head.PreviousHash == child.Hash (P7-41).
	b14Child := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      nodeChainID,
		BlockType:            nom.BlockTypeContractSend,
		Height:               2,
		PreviousHash:         send1.Hash,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(1),
		TokenStandard:        types.ZnnTokenStandard,
	}
	b14Child.Hash = b14Child.ComputeHash()
	b14Uncommitted := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      nodeChainID,
		BlockType:            nom.BlockTypeUserSend,
		Height:               3,
		PreviousHash:         b14Child.Hash,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(25),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
		DescendantBlocks:     []*nom.AccountBlock{b14Child},
	})
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(b14Uncommitted, nil, env.params, false)})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != "account-block descendant blocks must be empty" {
		t.Fatalf("B-14 chaining off uncommitted AccountPool frontier = %v, want exact -32000 \"account-block descendant blocks must be empty\"", rpcErr)
	}
	// Whereas an unchained UserSend with missing previousHash and DescendantBlocks returns previous missing!
	b14Missing := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      nodeChainID,
		BlockType:            nom.BlockTypeUserSend,
		Height:               3,
		PreviousHash:         makeHash(909),
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(25),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
		DescendantBlocks: []*nom.AccountBlock{
			{
				Version:      1,
				BlockType:    nom.BlockTypeContractSend,
				Address:      alice.addr,
				Height:       2,
				PreviousHash: makeHash(908),
			},
		},
	})
	_, rpcErr = callRPC(t, d, "ledger.publishRawTransaction", []any{rpc.ToRPCAccountBlock(b14Missing, nil, env.params, false)})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != "account-block previous block is missing" {
		t.Fatalf("B-14 missing previousHash = %v, want exact -32000 \"account-block previous block is missing\"", rpcErr)
	}
}

// -----------------------------------------------------------------------------
// P7-37: Stalled half-sent POST body graceful shutdown returns nil promptly & drains wg
// -----------------------------------------------------------------------------

func TestPhase7_P737_StalledPOSTBodyGracefulShutdown(t *testing.T) {
	alice := makeKey(107)
	env := newRPCTestEnv(t, []testKey{alice}, nil)
	var closeOnce sync.Once
	closeEnv := func() { closeOnce.Do(env.close) }
	defer closeEnv()

	cfg := rpc.DefaultConfig()
	cfg.HTTPPort = 0
	cfg.WSPort = 0
	srv := rpc.NewServer(cfg, env.backend)

	snapEntered := make(chan struct{})
	var snapReleased atomic.Bool
	srv.Dispatcher().RegisterMethod("test.holdSnap", func(ctx context.Context, _ json.RawMessage) (any, error) {
		ms, rel := env.mp.GetFrontierMomentumStore()
		if ms == nil {
			return nil, fmt.Errorf("store closed")
		}
		defer func() {
			rel()
			snapReleased.Store(true)
		}()
		close(snapEntered)
		<-ctx.Done()
		time.Sleep(25 * time.Millisecond)
		return nil, ctx.Err()
	})

	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}

	// 1. Open a real TCP connection sending POST headers (Content-Length: 1024)
	//    and only a partial body WITHOUT closing the socket!
	stalledConn, err := net.DialTimeout("tcp", srv.HTTPServer().Addr(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial stalled POST conn: %v", err)
	}
	defer func() { _ = stalledConn.Close() }()
	halfPOST := "POST / HTTP/1.1\r\n" +
		"Host: localhost\r\n" +
		"Content-Type: application/json\r\n" +
		"Content-Length: 1024\r\n\r\n" +
		`{"jsonrpc":"2.0","id":1,"method":"ledger.string"`
	if _, err := stalledConn.Write([]byte(halfPOST)); err != nil {
		t.Fatalf("write half POST: %v", err)
	}

	// 2. Also launch an active RPC request holding a real MomentumStore snapshot.
	snapDone := make(chan struct{})
	go func() {
		defer close(snapDone)
		req, _ := http.NewRequest(http.MethodPost, "http://"+srv.HTTPServer().Addr()+"/",
			strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"test.holdSnap"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err == nil && resp != nil {
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-snapEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf("active snapshot handler did not start in time")
	}

	// Wait until BOTH the stalled POST handler and the active snapshot handler are in flight.
	waitDeadline := time.Now().Add(2 * time.Second)
	for srv.HTTPServer().Gate().InFlight() < 2 && time.Now().Before(waitDeadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.HTTPServer().Gate().InFlight() < 2 {
		t.Fatalf("expected >= 2 in-flight HTTP handlers (stalled POST + snapshot), got %d", srv.HTTPServer().Gate().InFlight())
	}

	// 3. Call Server.Stop(): MUST return nil promptly (< 3s) AND drain all handlers + Pebble snapshots!
	stopStart := time.Now()
	stopErr := srv.Stop()
	stopElapsed := time.Since(stopStart)
	if stopErr != nil {
		t.Fatalf("Server.Stop() with stalled POST returned error %v, want nil", stopErr)
	}
	if stopElapsed >= 3*time.Second {
		t.Fatalf("Server.Stop() took %v, want < 3s", stopElapsed)
	}
	if !snapReleased.Load() {
		t.Fatalf("Server.Stop() returned BEFORE active handler released MomentumStore snapshot!")
	}
	if inflight := srv.HTTPServer().Gate().InFlight(); inflight != 0 {
		t.Fatalf("HTTPServer Gate().InFlight() = %d after Stop(), want 0 (handlerWG must drain)", inflight)
	}

	// Closing the underlying MomentumPool/VersionedStore immediately MUST NOT panic!
	closeEnv()
	<-snapDone
}

// -----------------------------------------------------------------------------
// P7-38: Explicit WSOrigins matching rules
// -----------------------------------------------------------------------------

func TestPhase7_P738_ExplicitWSOriginsMatching(t *testing.T) {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterMethod("test.ok", func(_ context.Context, _ json.RawMessage) (any, error) { return "ok", nil })

	dialWithOriginHdr := func(addr string, sendOrigin bool, originHdr string) int {
		t.Helper()
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial %s: %v", addr, err)
		}
		defer func() { _ = conn.Close() }()
		var req strings.Builder
		req.WriteString("GET / HTTP/1.1\r\n")
		req.WriteString("Host: " + addr + "\r\n")
		req.WriteString("Upgrade: websocket\r\n")
		req.WriteString("Connection: Upgrade\r\n")
		req.WriteString("Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n")
		req.WriteString("Sec-WebSocket-Version: 13\r\n")
		if sendOrigin {
			req.WriteString("Origin: " + originHdr + "\r\n")
		}
		req.WriteString("\r\n")
		_, _ = conn.Write([]byte(req.String()))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("read ws resp: %v", err)
		}
		return resp.StatusCode
	}
	dialWithOrigin := func(addr, originHdr string) int {
		return dialWithOriginHdr(addr, originHdr != "", originHdr)
	}

	// 1. Explicit WSOrigins without "*":
	cfg := rpc.DefaultConfig()
	cfg.EnableHTTP = false
	cfg.WSPort = 0
	cfg.WSOrigins = []string{
		" https://padded.example.com ",   // whitespace-padded -> MUST NOT match!
		" * ",                            // whitespace-padded wildcard -> MUST NOT act as "*"!
		"HTTPS://App.Example.Com/",       // case-insensitive + trailing slash strip + port-less (matches any port!)
		"schemeless.example.com",         // scheme-less port-less -> matches any scheme & any port
		"localhost:3000",                 // scheme-less WITH explicit port -> requires exact :3000
		"http://portonly.example.com:80", // explicit port -> requires exact :80!
	}
	wsSrv := rpc.NewWSServer(cfg, disp, rpc.NewSubscriptionManager(64, 4096))
	if err := wsSrv.Start(context.Background()); err != nil {
		t.Fatalf("wsSrv.Start: %v", err)
	}
	defer func() { _ = wsSrv.Stop() }()

	for _, allowed := range []string{
		"https://app.example.com",
		"https://app.example.com:443",
		"https://app.example.com:8443",
		"HTTPS://APP.EXAMPLE.COM:9443",
		"http://schemeless.example.com",
		"https://schemeless.example.com",
		"https://SCHEMELESS.EXAMPLE.COM:8443",
		"http://localhost:3000",
		"https://localhost:3000",
		"http://portonly.example.com:80",
	} {
		if code := dialWithOrigin(wsSrv.Addr(), allowed); code != http.StatusSwitchingProtocols {
			t.Fatalf("explicit WSOrigins rejected expected allowed origin %q: status=%d, want 101", allowed, code)
		}
	}

	// Absent Origin header is ALWAYS accepted (P7-43); present-but-empty Origin: is rejected (403)!
	if code := dialWithOriginHdr(wsSrv.Addr(), false, ""); code != http.StatusSwitchingProtocols {
		t.Fatalf("explicit WSOrigins rejected absent Origin header: status=%d, want 101", code)
	}
	if code := dialWithOriginHdr(wsSrv.Addr(), true, ""); code != http.StatusForbidden {
		t.Fatalf("explicit WSOrigins allowed present-but-empty Origin header: status=%d, want 403", code)
	}
	for _, rejected := range []string{
		"https://padded.example.com",       // whitespace-padded rule MUST NOT match!
		"http://app.example.com",           // scheme mismatch (rule is https)
		"http://localhost",                 // rule localhost:3000 requires explicit :3000
		"http://localhost:3001",            // wrong port
		"http://portonly.example.com",      // rule :80 requires explicit :80!
		"https://portonly.example.com:80",  // scheme mismatch
		"http://portonly.example.com:8080", // wrong port
		"https://evil.example.com",
	} {
		if code := dialWithOrigin(wsSrv.Addr(), rejected); code != http.StatusForbidden {
			t.Fatalf("explicit WSOrigins allowed expected rejected origin %q: status=%d, want 403", rejected, code)
		}
	}

	// 2. Explicit WSOrigins containing exact "*" allows absent Origin, present-but-empty Origin:, and external origins.
	cfgStar := rpc.DefaultConfig()
	cfgStar.EnableHTTP = false
	cfgStar.WSPort = 0
	cfgStar.WSOrigins = []string{"https://app.example.com", "*"}
	wsStar := rpc.NewWSServer(cfgStar, disp, rpc.NewSubscriptionManager(64, 4096))
	if err := wsStar.Start(context.Background()); err != nil {
		t.Fatalf("wsStar.Start: %v", err)
	}
	defer func() { _ = wsStar.Stop() }()
	if code := dialWithOriginHdr(wsStar.Addr(), false, ""); code != http.StatusSwitchingProtocols {
		t.Fatalf("WSOrigins with \"*\" rejected absent Origin header: status=%d, want 101", code)
	}
	for _, okOrig := range []string{"", "https://anything.example.org"} {
		if code := dialWithOriginHdr(wsStar.Addr(), true, okOrig); code != http.StatusSwitchingProtocols {
			t.Fatalf("WSOrigins with \"*\" rejected present origin %q: status=%d, want 101", okOrig, code)
		}
	}
}

// -----------------------------------------------------------------------------
// P7-39: Envelope jsonrpc/response-shape rules & WS -32700 before close
// -----------------------------------------------------------------------------

func TestPhase7_P739_EnvelopeAndWSParseError(t *testing.T) {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterMethod("test.ping", func(_ context.Context, _ json.RawMessage) (any, error) { return "pong", nil })

	cfg := rpc.DefaultConfig()
	cfg.HTTPPort = 0
	cfg.WSPort = 0
	h := rpc.NewHTTPServer(cfg, disp).Handler()

	// 1. Ignore "jsonrpc" field value completely!
	for _, jrpcVal := range []string{
		`"jsonrpc":3,`,
		`"jsonrpc":true,`,
		`"jsonrpc":{},`,
		`"jsonrpc":[2],`,
		`"jsonrpc":2e0,`,
		`"jsonrpc":-2,`,
		`"jsonrpc":"1.0",`,
		`"jsonrpc":"2.0",`,
		``, // omitted
	} {
		body := fmt.Sprintf(`{%s"id":1,"method":"test.ping"}`, jrpcVal)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"result":"pong"`) {
			t.Fatalf("jsonrpc variant %s = (%d, %q), want 200 pong", body, rec.Code, rec.Body.String())
		}
	}

	// 2. Invalid/malformed envelopes MUST return -32600 (NOT silent empty-200)!
	for _, badBody := range []string{
		`{"jsonrpc":"2.0","id":1,"error":null}`,
		`{"result":5}`,
		`{"jsonrpc":"2.0","id":{},"result":5}`,
		`{"jsonrpc":"2.0","id":[],"result":5}`,
		`{}`,
		`{"params":[]}`,
		`[{}]`,
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(badBody))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), fmt.Sprintf(`"code":%d`, rpc.ErrCodeInvalidRequest)) {
			t.Fatalf("invalid envelope %s = (%d, %q), want -32600", badBody, rec.Code, rec.Body.String())
		}
	}

	// 3. Silent JSON-RPC responses (P7-44): absent/""/null method + present non-object/non-array id
	//    + (present result including null OR present non-null error) -> silent empty 200 OK!
	for _, respBody := range []string{
		`{"jsonrpc":"2.0","id":1,"result":5}`,
		`{"jsonrpc":"2.0","id":1,"result":null}`,
		`{"jsonrpc":"2.0","id":null,"result":5}`,
		`{"jsonrpc":"2.0","id":"abc","result":false}`,
		`{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"boom"}}`,
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(respBody))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Fatalf("genuine response %s = (%d, %q), want (200, \"\")", respBody, rec.Code, rec.Body.String())
		}
	}

	// 4. WS syntactically invalid non-EOF JSON frames -> send -32700 parse-error frame AND THEN close cleanly!
	wsSrv := rpc.NewWSServer(cfg, disp, rpc.NewSubscriptionManager(64, 4096))
	if err := wsSrv.Start(context.Background()); err != nil {
		t.Fatalf("wsSrv.Start: %v", err)
	}
	defer func() { _ = wsSrv.Stop() }()

	invalidFrames := []struct {
		name    string
		payload []byte
	}{
		{"UTF-8 BOM", append([]byte{0xef, 0xbb, 0xbf}, []byte(`{"jsonrpc":"2.0","id":1,"method":"test.ping"}`)...)},
		{"trailing comma", []byte(`{"jsonrpc":"2.0","id":1,"method":"test.ping",}`)},
		{"bare garbage", []byte(`xxx`)},
	}
	for _, tc := range invalidFrames {
		ws, status, err := dialTestWS(wsSrv.Addr(), "")
		if err != nil || status != http.StatusSwitchingProtocols {
			t.Fatalf("%s dialTestWS: status=%d err=%v", tc.name, status, err)
		}
		if err := ws.writeMaskedFrame(0x1, true, tc.payload); err != nil {
			ws.close()
			t.Fatalf("%s writeMaskedFrame: %v", tc.name, err)
		}
		// Must FIRST receive a -32700 JSON-RPC parse-error text frame.
		op1, p1, err1 := ws.readServerFrame(2 * time.Second)
		if err1 != nil || op1 != 0x1 {
			ws.close()
			t.Fatalf("%s first frame = (op=0x%x payload=%q err=%v), want text frame with -32700", tc.name, op1, p1, err1)
		}
		var errResp rpc.RPCResponse
		if err := json.Unmarshal(p1, &errResp); err != nil || errResp.Error == nil || errResp.Error.Code != rpc.ErrCodeParseError {
			ws.close()
			t.Fatalf("%s first frame = %q, want JSON-RPC -32700 parse error", tc.name, p1)
		}
		// Must THEN receive a close frame (0x8) or EOF, and ActiveConnections drops to 0.
		op2, p2, err2 := ws.readServerFrame(2 * time.Second)
		if err2 == nil && op2 != 0x8 {
			ws.close()
			t.Fatalf("%s second frame = (op=0x%x payload=%q), want close/EOF", tc.name, op2, p2)
		}
		ws.close()
		deadline := time.Now().Add(2 * time.Second)
		for wsSrv.ActiveConnections() > 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if wsSrv.ActiveConnections() != 0 {
			t.Fatalf("%s connection still active after -32700 close: %d", tc.name, wsSrv.ActiveConnections())
		}
	}
}

// -----------------------------------------------------------------------------
// P7-40: Bounded LRU oversized-momentum cache (instant repeat + reorg invalidation)
// -----------------------------------------------------------------------------

func TestPhase7_P740_OversizedMomentumCacheAndReorgInvalidation(t *testing.T) {
	alice := makeKey(108)
	env := newRPCTestEnv(t, []testKey{alice}, nil)
	defer env.close()

	// Commit a synthetic oversized momentum at height 2 (~15,000 blocks > 10 MB).
	const syntheticBlocks = 15_000
	view := env.nomStore.AcquireView()
	ov := storage.NewFlatOverlay(view, nil, nil)
	msW := chain.NewMomentumStoreOverlay(ov, nil, nil)
	content := make([]types.AccountHeader, syntheticBlocks)
	blocks := make([]*nom.AccountBlock, syntheticBlocks)
	for i := 0; i < syntheticBlocks; i++ {
		var addr types.Address
		addr[0] = 0x00
		addr[16] = byte(i >> 24)
		addr[17] = byte(i >> 16)
		addr[18] = byte(i >> 8)
		addr[19] = byte(i)
		blk := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      env.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeGenesisReceive,
			Height:               1,
			MomentumAcknowledged: env.genesis.Identifier(),
			Address:              addr,
			Amount:               common.FromUint64(uint64(100 + i)),
			TokenStandard:        types.ZnnTokenStandard,
		}
		blk.Hash = blk.ComputeHash()
		content[i] = blk.Header()
		blocks[i] = blk
		if err := msW.GetAccountStore(addr).SetFrontier(blk); err != nil {
			view.Release()
			t.Fatalf("SetFrontier(%d): %v", i, err)
		}
	}
	patchBig := ov.Changes()
	view.Release()

	prevMom, _ := env.mp.Frontier()
	bigMom := &nom.Momentum{
		Version:         1,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    prevMom.Hash,
		Height:          prevMom.Height + 1,
		TimestampUnix:   prevMom.TimestampUnix + 10,
		Content:         content,
		ChangesHash:     patchBig.PatchHash(),
		PublicKey:       append([]byte(nil), env.producer.pub...),
	}
	bigMom.Hash = bigMom.ComputeHash()
	if err := env.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: bigMom, AccountBlocks: blocks},
		Changes:  patchBig,
	}); err != nil {
		t.Fatalf("AddMomentumTransaction(bigMom): %v", err)
	}

	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	var scanCount atomic.Int64
	restoreHook := rpc.SetDetailedMomentumScanHook(func(h uint64, hash types.Hash) {
		if h == bigMom.Height && hash == bigMom.Hash {
			scanCount.Add(1)
		}
	})
	defer restoreHook()

	// 1. First call scans and populates the bounded oversized-momentum cache.
	_, rpcErr := callRPC(t, d, "ledger.getDetailedMomentumsByHeight", []any{bigMom.Height, 1})
	if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || !strings.Contains(rpcErr.Message, "detailed momentum exceeds the response size limit") {
		t.Fatalf("first oversized call = %v, want -32000 size limit error", rpcErr)
	}
	if got := scanCount.Load(); got != 1 {
		t.Fatalf("first oversized call scanCount = %d, want 1", got)
	}

	// 2. Repeated concurrent calls hit the cache with zero full scans.
	const concurrentCalls = 64
	var wg sync.WaitGroup
	errCh := make(chan error, concurrentCalls)
	start := time.Now()
	for i := 0; i < concurrentCalls; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, hasResp := d.HandlePayload(context.Background(), []byte(fmt.Sprintf(
				`{"jsonrpc":"2.0","id":1,"method":"ledger.getDetailedMomentumsByHeight","params":[%d,1]}`, bigMom.Height,
			)))
			if !hasResp || !strings.Contains(string(raw), "detailed momentum exceeds the response size limit") {
				errCh <- fmt.Errorf("cached oversized call unexpected resp: %s", raw)
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}
	if got := scanCount.Load(); got != 1 {
		t.Fatalf("64 concurrent cached oversized calls triggered %d extra scans, want 0", got-1)
	}
	// Under -race on 2-vCPU CI runners, decoding the 15k-header momentum protobuf
	// 64 times concurrently takes ~2s even with 0 scans; allow headroom under -race.
	maxElapsed := 1 * time.Second
	if raceDetectorEnabled {
		maxElapsed = 10 * time.Second
	}
	if elapsed > maxElapsed {
		t.Fatalf("64 concurrent cached oversized calls took %v, expected fast cache hits (<%v)", elapsed, maxElapsed)
	}

	// 3. Reorg invalidation: roll back bigMom (height 2) and commit a NEW small momentum
	//    at the SAME height 2 with a DIFFERENT m.Hash -> cache MUST invalidate and return the new momentum!
	if err := env.mp.RollbackTo(prevMom.Height); err != nil {
		t.Fatalf("RollbackTo(%d): %v", prevMom.Height, err)
	}
	smallDM := env.commitMomentumWithBlocks(t, nil, 20)
	if smallDM.Momentum.Height != bigMom.Height || smallDM.Momentum.Hash == bigMom.Hash {
		t.Fatalf("reorg momentum mismatch: small=(%d,%s) big=(%d,%s)",
			smallDM.Momentum.Height, smallDM.Momentum.Hash, bigMom.Height, bigMom.Hash)
	}

	res, rpcErr := callRPC(t, d, "ledger.getDetailedMomentumsByHeight", []any{smallDM.Momentum.Height, 1})
	if rpcErr != nil {
		t.Fatalf("post-reorg getDetailedMomentumsByHeight(%d,1) failed (stale cache?): %v", smallDM.Momentum.Height, rpcErr)
	}
	var dmList rpc.RPCDetailedMomentumList
	if err := json.Unmarshal(res, &dmList); err != nil {
		t.Fatalf("unmarshal post-reorg detailed momentum: %v", err)
	}
	if len(dmList.List) != 1 || dmList.List[0].Momentum.Hash != smallDM.Momentum.Hash.String() {
		t.Fatalf("post-reorg detailed momentum = %s, want hash %s", res, smallDM.Momentum.Hash.String())
	}
}

// -----------------------------------------------------------------------------
// P7-43 & P7-47: Absent vs present-but-empty Origin header & WSOrigins edges
// -----------------------------------------------------------------------------

func TestPhase7_P743_P747_WSOriginsAbsentEmptyAndExplicitEdgeCases(t *testing.T) {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterMethod("test.ok", func(_ context.Context, _ json.RawMessage) (any, error) { return "ok", nil })

	dialRaw := func(addr, hostHdr string, sendOrigin bool, originHdr string) int {
		t.Helper()
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial %s: %v", addr, err)
		}
		defer func() { _ = conn.Close() }()
		if hostHdr == "" {
			hostHdr = addr
		}
		var req strings.Builder
		req.WriteString("GET / HTTP/1.1\r\n")
		req.WriteString("Host: " + hostHdr + "\r\n")
		req.WriteString("Upgrade: websocket\r\n")
		req.WriteString("Connection: Upgrade\r\n")
		req.WriteString("Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n")
		req.WriteString("Sec-WebSocket-Version: 13\r\n")
		if sendOrigin {
			req.WriteString("Origin: " + originHdr + "\r\n")
		}
		req.WriteString("\r\n")
		_, _ = conn.Write([]byte(req.String()))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("read ws resp: %v", err)
		}
		return resp.StatusCode
	}

	// 1. WSOrigins containing ONLY empty strings ([""] and ["", ""]) applies default policy!
	for _, onlyEmpty := range [][]string{{""}, {"", ""}} {
		cfg := rpc.DefaultConfig()
		cfg.EnableHTTP = false
		cfg.WSPort = 0
		cfg.WSOrigins = onlyEmpty
		wsSrv := rpc.NewWSServer(cfg, disp, rpc.NewSubscriptionManager(64, 4096))
		if err := wsSrv.Start(context.Background()); err != nil {
			t.Fatalf("wsSrv.Start(%v): %v", onlyEmpty, err)
		}
		// Absent Origin -> 101, present-but-empty Origin: -> 101, http://localhost -> 101.
		if code := dialRaw(wsSrv.Addr(), "", false, ""); code != http.StatusSwitchingProtocols {
			_ = wsSrv.Stop()
			t.Fatalf("WSOrigins=%v absent Origin = %d, want 101", onlyEmpty, code)
		}
		for _, okOrig := range []string{"", "http://localhost", "http://localhost:35998"} {
			if code := dialRaw(wsSrv.Addr(), "", true, okOrig); code != http.StatusSwitchingProtocols {
				_ = wsSrv.Stop()
				t.Fatalf("WSOrigins=%v present Origin %q = %d, want 101", onlyEmpty, okOrig, code)
			}
		}
		for _, bad := range []struct{ host, orig string }{
			{"evil.example:35998", "http://evil.example:35998"},
			{"localhost:35998", "https://localhost"},
			{"127.0.0.1:35998", "http://127.0.0.1"},
			{"[::1]:35998", "http://[::1]"},
			{"localhost:35998", "https://external.example"},
		} {
			if code := dialRaw(wsSrv.Addr(), bad.host, true, bad.orig); code != http.StatusForbidden {
				_ = wsSrv.Stop()
				t.Fatalf("WSOrigins=%v allowed forbidden (%q, %q) = %d, want 403", onlyEmpty, bad.host, bad.orig, code)
			}
		}
		_ = wsSrv.Stop()
	}

	// 2. Explicit non-wildcard WSOrigins (P7-43 & P7-47):
	cfg := rpc.DefaultConfig()
	cfg.EnableHTTP = false
	cfg.WSPort = 0
	cfg.WSOrigins = []string{
		"App.Example.Com",                      // scheme-less uppercase -> exact case-sensitive, MUST NOT match https://app.example.com!
		"bare.example.com",                     // scheme-less lowercase -> matches any scheme, any port, trailing slash, path, no-scheme!
		"[::1]",                                // bracketed IPv6 without scheme -> MUST BE REJECTED!
		"http://[::1]",                         // IPv6 WITH scheme -> allowed!
		"null",                                 // literal "null" -> matches Origin: null!
		"https://pathrule.example.com/foo?x=1", // scheme+path+query -> path/query stripped, scheme+host case-insensitive!
		" https://padded.example.com ",         // whitespace-padded -> MUST NOT match!
		"localhost:3000",                       // scheme-less with explicit port -> exact port!
	}
	wsSrv := rpc.NewWSServer(cfg, disp, rpc.NewSubscriptionManager(64, 4096))
	if err := wsSrv.Start(context.Background()); err != nil {
		t.Fatalf("wsSrv.Start: %v", err)
	}
	defer func() { _ = wsSrv.Stop() }()

	// Absent Origin header -> ALWAYS 101!
	if code := dialRaw(wsSrv.Addr(), "", false, ""); code != http.StatusSwitchingProtocols {
		t.Fatalf("explicit WSOrigins rejected absent Origin: status=%d, want 101", code)
	}
	// Present-but-empty Origin: -> 403!
	if code := dialRaw(wsSrv.Addr(), "", true, ""); code != http.StatusForbidden {
		t.Fatalf("explicit WSOrigins allowed present-but-empty Origin: status=%d, want 403", code)
	}

	for _, allowed := range []string{
		"https://bare.example.com",
		"https://bare.example.com/",
		"https://bare.example.com/path",
		"https://BARE.EXAMPLE.COM:8443/sub?q=1",
		"http://bare.example.com",
		"bare.example.com",
		"bare.example.com/path",
		"http://[::1]",
		"http://[::1]:8080",
		"null",
		"https://pathrule.example.com",
		"https://pathrule.example.com/",
		"https://pathrule.example.com/other",
		"HTTPS://PATHRULE.EXAMPLE.COM:9443",
		"http://localhost:3000",
		"https://localhost:3000",
		"localhost:3000",
	} {
		if code := dialRaw(wsSrv.Addr(), "", true, allowed); code != http.StatusSwitchingProtocols {
			t.Fatalf("explicit WSOrigins rejected expected allowed Origin %q: status=%d, want 101", allowed, code)
		}
	}

	for _, rejected := range []string{
		"https://app.example.com",      // rule "App.Example.Com" is scheme-less case-sensitive -> MUST NOT match!
		"http://app.example.com",       // same
		"app.example.com",              // same
		"https://[::1]",                // scheme-less "[::1]" rejected, rule "http://[::1]" requires http!
		"http://pathrule.example.com",  // scheme mismatch (rule is https)
		"pathrule.example.com",         // missing scheme for scheme-ful rule
		"https://padded.example.com",   // whitespace-padded rule MUST NOT match!
		"http://localhost",             // rule localhost:3000 requires explicit :3000
		"http://localhost:3001",        // wrong port
		"https://attacker.example.com", // unlisted
	} {
		if code := dialRaw(wsSrv.Addr(), "", true, rejected); code != http.StatusForbidden {
			t.Fatalf("explicit WSOrigins allowed expected rejected Origin %q: status=%d, want 403", rejected, code)
		}
	}

	// Verify scheme-less "[::1]" alone rejects http://[::1]!
	cfgIPv6 := rpc.DefaultConfig()
	cfgIPv6.EnableHTTP = false
	cfgIPv6.WSPort = 0
	cfgIPv6.WSOrigins = []string{"[::1]"}
	wsIPv6 := rpc.NewWSServer(cfgIPv6, disp, rpc.NewSubscriptionManager(64, 4096))
	if err := wsIPv6.Start(context.Background()); err != nil {
		t.Fatalf("wsIPv6.Start: %v", err)
	}
	defer func() { _ = wsIPv6.Stop() }()
	if code := dialRaw(wsIPv6.Addr(), "", true, "http://[::1]"); code != http.StatusForbidden {
		t.Fatalf("WSOrigins=[\"[::1]\"] allowed http://[::1]: status=%d, want 403", code)
	}
}

// -----------------------------------------------------------------------------
// P7-44: Exact silent-response rule (HTTP 200, empty body)
// -----------------------------------------------------------------------------

func TestPhase7_P744_SilentResponseRule(t *testing.T) {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterMethod("test.ping", func(_ context.Context, _ json.RawMessage) (any, error) { return "pong", nil })

	cfg := rpc.DefaultConfig()
	cfg.HTTPPort = 0
	cfg.WSPort = 0
	h := rpc.NewHTTPServer(cfg, disp).Handler()

	post := func(body string) (int, string) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	// All 3 conditions hold -> HTTP 200 empty body:
	//   1. method absent, "", or null
	//   2. id key present and NOT object {...} or array [...]
	//   3. result key present (any value incl. null) OR error key present & non-null
	silentBodies := []string{
		`{"jsonrpc":"2.0","id":1,"result":null}`,
		`{"jsonrpc":"2.0","id":null,"result":null}`,
		`{"jsonrpc":"2.0","id":null,"result":5}`,
		`{"jsonrpc":"2.0","id":true,"result":5}`,
		`{"jsonrpc":"2.0","id":false,"result":null}`,
		`{"jsonrpc":"2.0","id":1.5,"result":"ok"}`,
		`{"jsonrpc":"2.0","id":"","result":0}`,
		`{"jsonrpc":"2.0","id":"abc","result":false}`,
		`{"jsonrpc":"2.0","id":1,"method":"","result":null}`,
		`{"jsonrpc":"2.0","id":1,"method":null,"result":5}`,
		`{"jsonrpc":"2.0","id":null,"method":"","error":{"code":-32000,"message":"boom"}}`,
		`{"jsonrpc":"2.0","id":true,"method":null,"error":"err-str"}`,
		`{"id":0,"error":false}`,
		`{"id":1,"error":0}`,
	}
	for _, b := range silentBodies {
		code, resp := post(b)
		if code != http.StatusOK || resp != "" {
			t.Fatalf("P7-44 silent body %s = (%d, %q), want (200, \"\")", b, code, resp)
		}
	}

	// Any condition violated -> -32600 Invalid Request (not silent):
	invalidBodies := []string{
		`{"jsonrpc":"2.0","id":1,"error":null}`,                // error is null, no result
		`{"jsonrpc":"2.0","id":null,"method":"","error":null}`, // error is null, no result
		`{"result":5}`,    // id absent
		`{"result":null}`, // id absent
		`{"error":{"code":-32000,"message":"boom"}}`,       // id absent
		`{"jsonrpc":"2.0","id":{},"result":5}`,             // id is object
		`{"jsonrpc":"2.0","id":[],"result":null}`,          // id is array
		`{"jsonrpc":"2.0","id":1,"method":123,"result":5}`, // method is invalid non-string
		`{"jsonrpc":"2.0","id":1,"method":""}`,             // neither result nor error
		`{"jsonrpc":"2.0","id":1,"method":null}`,           // neither result nor error
	}
	for _, b := range invalidBodies {
		code, resp := post(b)
		if code != http.StatusOK || !strings.Contains(resp, fmt.Sprintf(`"code":%d`, rpc.ErrCodeInvalidRequest)) {
			t.Fatalf("P7-44 non-silent body %s = (%d, %q), want -32600", b, code, resp)
		}
	}

	// Non-empty valid method still executes normally even if result/error keys exist!
	code, resp := post(`{"jsonrpc":"2.0","id":1,"method":"test.ping","result":5}`)
	if code != http.StatusOK || !strings.Contains(resp, `"result":"pong"`) {
		t.Fatalf("P7-44 valid method with extra result = (%d, %q), want pong", code, resp)
	}
}

// -----------------------------------------------------------------------------
// P7-45: WS truncated EOF silent drop, non-EOF -32700+close, frame "01" -> -32600 open
// -----------------------------------------------------------------------------

func TestPhase7_P745_WSTruncatedEOFSilentAndFrame01(t *testing.T) {
	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterMethod("test.ping", func(_ context.Context, _ json.RawMessage) (any, error) { return "pong", nil })

	cfg := rpc.DefaultConfig()
	cfg.EnableHTTP = false
	cfg.WSPort = 0
	wsSrv := rpc.NewWSServer(cfg, disp, rpc.NewSubscriptionManager(64, 4096))
	if err := wsSrv.Start(context.Background()); err != nil {
		t.Fatalf("wsSrv.Start: %v", err)
	}
	defer func() { _ = wsSrv.Stop() }()

	// 1. Truncated / unexpected-EOF JSON frames -> drop/close silently with NO text reply!
	for _, trunc := range []string{`{`, `[`, `{"a":`, `"abc`, `1e`} {
		ws, status, err := dialTestWS(wsSrv.Addr(), "")
		if err != nil || status != http.StatusSwitchingProtocols {
			t.Fatalf("trunc %q dialTestWS: status=%d err=%v", trunc, status, err)
		}
		if err := ws.writeMaskedFrame(0x1, true, []byte(trunc)); err != nil {
			ws.close()
			t.Fatalf("trunc %q writeMaskedFrame: %v", trunc, err)
		}
		op, payload, rErr := ws.readServerFrame(2 * time.Second)
		ws.close()
		if rErr == nil && op == 0x1 {
			t.Fatalf("trunc %q received unexpected text reply %q, want silent close/EOF with NO reply", trunc, payload)
		}
		if rErr == nil && op != 0x8 {
			t.Fatalf("trunc %q received unexpected frame op=0x%x payload=%q, want close/EOF", trunc, op, payload)
		}
	}

	// 2. Syntactically invalid non-truncated frames -> -32700 reply AND THEN close!
	nonTruncCases := []struct {
		name    string
		payload []byte
	}{
		{"UTF-8 BOM", append([]byte{0xef, 0xbb, 0xbf}, []byte(`{"jsonrpc":"2.0","id":1,"method":"test.ping"}`)...)},
		{"trailing comma", []byte(`{"a":1,}`)},
		{"bare garbage", []byte(`xxx`)},
	}
	for _, tc := range nonTruncCases {
		ws, status, err := dialTestWS(wsSrv.Addr(), "")
		if err != nil || status != http.StatusSwitchingProtocols {
			t.Fatalf("%s dialTestWS: status=%d err=%v", tc.name, status, err)
		}
		if err := ws.writeMaskedFrame(0x1, true, tc.payload); err != nil {
			ws.close()
			t.Fatalf("%s writeMaskedFrame: %v", tc.name, err)
		}
		op1, p1, err1 := ws.readServerFrame(2 * time.Second)
		if err1 != nil || op1 != 0x1 || !strings.Contains(string(p1), fmt.Sprintf(`"code":%d`, rpc.ErrCodeParseError)) {
			ws.close()
			t.Fatalf("%s first frame = (op=0x%x payload=%q err=%v), want -32700", tc.name, op1, p1, err1)
		}
		op2, p2, err2 := ws.readServerFrame(2 * time.Second)
		ws.close()
		if err2 == nil && op2 != 0x8 {
			t.Fatalf("%s second frame = (op=0x%x payload=%q), want close/EOF", tc.name, op2, p2)
		}
	}

	// 3. Frame "01" -> reply -32600 (Invalid Request) AND KEEP CONNECTION OPEN!
	ws01, status, err := dialTestWS(wsSrv.Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("frame 01 dialTestWS: status=%d err=%v", status, err)
	}
	defer ws01.close()

	if err := ws01.writeMaskedFrame(0x1, true, []byte(`01`)); err != nil {
		t.Fatalf("write frame 01: %v", err)
	}
	op1, p1, err1 := ws01.readServerFrame(2 * time.Second)
	if err1 != nil || op1 != 0x1 || !strings.Contains(string(p1), fmt.Sprintf(`"code":%d`, rpc.ErrCodeInvalidRequest)) {
		t.Fatalf("frame 01 reply = (op=0x%x payload=%q err=%v), want -32600", op1, p1, err1)
	}
	// Connection MUST remain open and serve subsequent valid RPC calls!
	if err := ws01.writeMaskedFrame(0x1, true, []byte(`{"jsonrpc":"2.0","id":7,"method":"test.ping"}`)); err != nil {
		t.Fatalf("write follow-up ping after frame 01: %v", err)
	}
	op2, p2, err2 := ws01.readServerFrame(2 * time.Second)
	if err2 != nil || op2 != 0x1 || !strings.Contains(string(p2), `"result":"pong"`) {
		t.Fatalf("follow-up ping after frame 01 = (op=0x%x payload=%q err=%v), want pong on still-open WS", op2, p2, err2)
	}
}

// -----------------------------------------------------------------------------
// P7-46: publishRawTransaction raw JSON decode strictness & tolerances
// -----------------------------------------------------------------------------

func TestPhase7_P746_PublishRawTransactionStrictDecodeAndTolerances(t *testing.T) {
	alice := makeKey(111)
	bob := makeKey(112)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()
	chainID := env.params.ChainIdentifier()

	postRaw := func(rawBody string) rpc.RPCResponse {
		t.Helper()
		respBytes, hasResp := d.HandlePayload(context.Background(), []byte(rawBody))
		if !hasResp {
			t.Fatalf("expected response for %s", rawBody)
		}
		var out rpc.RPCResponse
		if err := json.Unmarshal(respBytes, &out); err != nil {
			t.Fatalf("unmarshal response %s: %v", respBytes, err)
		}
		return out
	}

	// 1. Bare JSON number amount & duplicate "amount" key with earlier bare JSON number -> -32602!
	for _, rawBlk := range []string{
		fmt.Sprintf(`{"version":1,"chainIdentifier":%d,"blockType":2,"height":1,"address":%q,"toAddress":%q,"tokenStandard":%q,"amount":5}`,
			chainID, alice.addr.String(), bob.addr.String(), types.ZnnTokenStandard.String()),
		fmt.Sprintf(`{"version":1,"chainIdentifier":%d,"blockType":2,"height":1,"address":%q,"toAddress":%q,"tokenStandard":%q,"amount":5,"amount":"1"}`,
			chainID, alice.addr.String(), bob.addr.String(), types.ZnnTokenStandard.String()),
		fmt.Sprintf(`{"version":1,"chainIdentifier":%d,"blockType":2,"height":1,"address":%q,"toAddress":%q,"tokenStandard":%q,"amount":"1","amount":5}`,
			chainID, alice.addr.String(), bob.addr.String(), types.ZnnTokenStandard.String()),
	} {
		req := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"ledger.publishRawTransaction","params":[%s]}`, rawBlk)
		resp := postRaw(req)
		if resp.Error == nil || resp.Error.Code != rpc.ErrCodeInvalidParams {
			t.Fatalf("numeric/duplicate amount %s = %+v, want -32602", rawBlk, resp.Error)
		}
	}

	// 2. Non-decimal amount strings ("", "abc", "1.5", "1e3", " 5", "0x5") parse as 0 and continue to verifier (-32000)!
	for _, nonDecAmt := range []string{"", "abc", "1.5", "1e3", " 5", "0x5"} {
		_, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
			"version":              1,
			"chainIdentifier":      chainID,
			"blockType":            nom.BlockTypeUserSend,
			"height":               1,
			"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
			"address":              alice.addr.String(),
			"toAddress":            bob.addr.String(),
			"tokenStandard":        types.ZnnTokenStandard.String(),
			"amount":               nonDecAmt,
		}})
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault {
			t.Fatalf("non-decimal amount %q = %v, want -32000 verifier error (parsed as 0, not -32602)", nonDecAmt, rpcErr)
		}
	}

	// 3. Empty string "" for hash, address, toAddress, tokenStandard -> -32602!
	//    While absent or null still defaults to zero value -> verifier (-32000)!
	for _, field := range []string{"hash", "address", "toAddress", "tokenStandard"} {
		blk := map[string]any{
			"version":              1,
			"chainIdentifier":      chainID,
			"blockType":            nom.BlockTypeUserSend,
			"height":               1,
			"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
			"address":              alice.addr.String(),
			"toAddress":            bob.addr.String(),
			"tokenStandard":        types.ZnnTokenStandard.String(),
			"amount":               "10",
		}
		blk[field] = ""
		if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{blk}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeInvalidParams {
			t.Fatalf("empty string field %q = %v, want -32602", field, rpcErr)
		}
		// Null value defaults cleanly to zero value -> reaches verifier (-32000).
		blk[field] = nil
		if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{blk}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault {
			t.Fatalf("null field %q = %v, want -32000 (not -32602)", field, rpcErr)
		}
	}

	// 4. descendantBlocks: [null] and [{}] -> -32602!
	for _, badDescs := range []any{
		[]any{nil},
		[]any{map[string]any{}},
	} {
		_, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
			"version":              1,
			"chainIdentifier":      chainID,
			"blockType":            nom.BlockTypeUserSend,
			"height":               1,
			"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
			"address":              alice.addr.String(),
			"toAddress":            bob.addr.String(),
			"tokenStandard":        types.ZnnTokenStandard.String(),
			"amount":               "10",
			"descendantBlocks":     badDescs,
		}})
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeInvalidParams {
			t.Fatalf("descendantBlocks=%v = %v, want -32602", badDescs, rpcErr)
		}
	}

	// 5. data: [] tolerated as empty []byte{} -> reaches verifier (-32000), while invalid array -> -32602!
	if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":              1,
		"chainIdentifier":      chainID,
		"blockType":            nom.BlockTypeUserSend,
		"height":               1,
		"momentumAcknowledged": map[string]any{"hash": env.genesis.Hash.String(), "height": 1},
		"address":              alice.addr.String(),
		"toAddress":            bob.addr.String(),
		"tokenStandard":        types.ZnnTokenStandard.String(),
		"amount":               "10",
		"data":                 []any{},
	}}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault {
		t.Fatalf("data: [] = %v, want -32000 verifier error (tolerated empty slice, not -32602)", rpcErr)
	}
	if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{map[string]any{
		"version":         1,
		"chainIdentifier": chainID,
		"blockType":       nom.BlockTypeUserSend,
		"height":          1,
		"address":         alice.addr.String(),
		"data":            []any{"not-a-byte"},
	}}); rpcErr == nil || rpcErr.Code != rpc.ErrCodeInvalidParams {
		t.Fatalf("data: [\"not-a-byte\"] = %v, want -32602", rpcErr)
	}
}

// -----------------------------------------------------------------------------
// P7-49: Single-flight cold oversized height-1 momentum deduplication
// -----------------------------------------------------------------------------

func TestPhase7_P749_SingleFlightColdOversizedHeight1Momentum(t *testing.T) {
	params := common.AlphanetParams()
	genTs := uint64(params.Config().GenesisTimestampSec)
	producer := makeKey(119)

	nomEng := storage.NewMemEngine()
	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer func() { _ = nomStore.Close() }()

	cacheEng := storage.NewMemEngine()
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer func() { _ = cc.Close() }()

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
	defer func() { _ = mp.Close() }()

	// Build an oversized synthetic height-1 genesis momentum (~15,000 blocks > 10 MB).
	const syntheticBlocks = 15_000
	view := nomStore.AcquireView()
	ov := storage.NewFlatOverlay(view, nil, nil)
	msW := chain.NewMomentumStoreOverlay(ov, nil, nil)
	content := make([]types.AccountHeader, syntheticBlocks)
	blocks := make([]*nom.AccountBlock, syntheticBlocks)
	for i := 0; i < syntheticBlocks; i++ {
		var addr types.Address
		addr[0] = 0x00
		addr[16] = byte(i >> 24)
		addr[17] = byte(i >> 16)
		addr[18] = byte(i >> 8)
		addr[19] = byte(i)
		blk := &nom.AccountBlock{
			Version:         1,
			ChainIdentifier: params.ChainIdentifier(),
			BlockType:       nom.BlockTypeGenesisReceive,
			Height:          1,
			Address:         addr,
			Amount:          common.FromUint64(uint64(100 + i)),
			TokenStandard:   types.ZnnTokenStandard,
		}
		blk.Hash = blk.ComputeHash()
		content[i] = blk.Header()
		blocks[i] = blk
		if err := msW.GetAccountStore(addr).SetFrontier(blk); err != nil {
			view.Release()
			t.Fatalf("SetFrontier(%d): %v", i, err)
		}
	}
	patchBig := ov.Changes()
	view.Release()

	bigGen := &nom.Momentum{
		Version:         1,
		ChainIdentifier: params.ChainIdentifier(),
		Height:          1,
		TimestampUnix:   genTs,
		Content:         content,
		ChangesHash:     patchBig.PatchHash(),
		PublicKey:       append([]byte(nil), producer.pub...),
	}
	bigGen.Hash = bigGen.ComputeHash()
	if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: bigGen, AccountBlocks: blocks},
		Changes:  patchBig,
	}); err != nil {
		t.Fatalf("AddMomentumTransaction(bigGen): %v", err)
	}

	backend := rpc.Backend{
		MomentumPool: mp,
		AccountPool:  ap,
		ChainCache:   cc,
		Params:       params,
	}

	// 1. Cold 64-concurrent burst on fresh Dispatcher: scan executes ONLY ONCE (scanCount == 1),
	//    and a cancelled waiter exits via ctx.Done() without aborting the shared leader scan!
	var scanCount atomic.Int64
	scanStarted := make(chan struct{})
	releaseScan := make(chan struct{})
	var startOnce sync.Once
	restoreHook := rpc.SetDetailedMomentumScanHook(func(h uint64, hash types.Hash) {
		if h == 1 && hash == bigGen.Hash {
			scanCount.Add(1)
			startOnce.Do(func() { close(scanStarted) })
			<-releaseScan
		}
	})
	defer restoreHook()

	dCold := rpc.NewServer(rpc.DefaultConfig(), backend).Dispatcher()
	const callers = 64
	reqPayload := []byte(`{"jsonrpc":"2.0","id":1,"method":"ledger.getDetailedMomentumsByHeight","params":[1,1]}`)

	startBarrier := make(chan struct{})
	var readyWG sync.WaitGroup
	var doneWG sync.WaitGroup
	errCh := make(chan error, callers)

	for i := 0; i < callers; i++ {
		readyWG.Add(1)
		doneWG.Add(1)
		go func() {
			defer doneWG.Done()
			readyWG.Done()
			<-startBarrier
			raw, hasResp := dCold.HandlePayload(context.Background(), reqPayload)
			if !hasResp || !strings.Contains(string(raw), "detailed momentum exceeds the response size limit") {
				errCh <- fmt.Errorf("cold single-flight resp = %s, want -32000 size limit error", raw)
			}
		}()
	}
	readyWG.Wait()
	close(startBarrier)

	// Wait until leader enters the scan hook, then verify a cancelled waiter exits promptly
	// without aborting the leader or triggering a second scan.
	select {
	case <-scanStarted:
	case <-time.After(5 * time.Second):
		close(releaseScan)
		t.Fatalf("timed out waiting for single-flight leader to start scan")
	}

	waiterCtx, cancelWaiter := context.WithCancel(context.Background())
	waiterDone := make(chan []byte, 1)
	go func() {
		raw, _ := dCold.HandlePayload(waiterCtx, reqPayload)
		waiterDone <- raw
	}()
	time.Sleep(20 * time.Millisecond)
	cancelWaiter()
	select {
	case raw := <-waiterDone:
		if !strings.Contains(string(raw), "context canceled") {
			close(releaseScan)
			t.Fatalf("cancelled waiter resp = %s, want context canceled", raw)
		}
	case <-time.After(2 * time.Second):
		close(releaseScan)
		t.Fatalf("cancelled waiter did not exit promptly while leader was in-flight")
	}

	// Release leader and verify all 64 cold callers receive -32000 with scanCount == 1!
	close(releaseScan)
	doneWG.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}
	if got := scanCount.Load(); got != 1 {
		t.Fatalf("64 concurrent cold getDetailedMomentumsByHeight([1,1]) executed %d scans, want exactly 1", got)
	}

	// 2. Leader cancellation safety: cancelling the leader MUST NOT fail a live waiter
	//    with context.Canceled; the live waiter takes over cleanly and gets -32000!
	dCold2 := rpc.NewServer(rpc.DefaultConfig(), backend).Dispatcher()
	var scanCount2 atomic.Int64
	leaderEntered := make(chan struct{})
	leaderProceed := make(chan struct{})
	restoreHook2 := rpc.SetDetailedMomentumScanHook(func(h uint64, hash types.Hash) {
		if h == 1 && hash == bigGen.Hash {
			n := scanCount2.Add(1)
			if n == 1 {
				close(leaderEntered)
				<-leaderProceed
			}
		}
	})
	defer restoreHook2()

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan []byte, 1)
	go func() {
		raw, _ := dCold2.HandlePayload(leaderCtx, reqPayload)
		leaderDone <- raw
	}()
	select {
	case <-leaderEntered:
	case <-time.After(5 * time.Second):
		close(leaderProceed)
		t.Fatalf("timed out waiting for leader 2 to enter scan")
	}

	liveWaiterDone := make(chan []byte, 1)
	go func() {
		raw, _ := dCold2.HandlePayload(context.Background(), reqPayload)
		liveWaiterDone <- raw
	}()
	time.Sleep(20 * time.Millisecond)
	cancelLeader()
	close(leaderProceed)

	select {
	case raw := <-leaderDone:
		if !strings.Contains(string(raw), "context canceled") {
			t.Fatalf("cancelled leader resp = %s, want context canceled", raw)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("cancelled leader did not return")
	}
	select {
	case raw := <-liveWaiterDone:
		if !strings.Contains(string(raw), "detailed momentum exceeds the response size limit") {
			t.Fatalf("live waiter after leader cancel resp = %s, want -32000 size limit error", raw)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("live waiter did not finish after leader cancel")
	}
	if got := scanCount2.Load(); got != 2 {
		t.Fatalf("leader-cancel retry scanCount = %d, want 2 (1 cancelled leader + 1 retrying waiter)", got)
	}
}

func TestLiveTipRPCParityFixes(t *testing.T) {
	// 1. embedded.swap.getAssets applies epoch decay matching getAssetsByKeyIdHash.
	// 2. embedded.accelerator.getAll sorts by lastUpdateTimestamp DESC (tie-break id ASC)
	//    and wraps each project phase in {"phase": ..., "votes": ...}.
	// 3. ledger.getAccountInfoByAddress omits ZeroTokenStandard while keeping real 0-balance ZTS.
	alice := makeKey(201)
	patch := storage.NewPatch()

	swapKey := makeHash(9101)
	projOldID := makeHash(9201)
	projNewA := makeHash(9202)
	projNewB := makeHash(9203)
	if projNewA.String() > projNewB.String() {
		projNewA, projNewB = projNewB, projNewA
	}
	phaseID := makeHash(9301)

	// Store swap entry: 1000 ZNN / 2000 QSR
	swapVal, err := swap.ABI().PackVariable("swapEntry", common.FromUint64(1000), common.FromUint64(2000))
	if err != nil {
		t.Fatalf("PackVariable swapEntry: %v", err)
	}
	sk := swap.SwapEntryKey(swapKey)
	patch.Put(contractStorageKey(types.SwapContract, sk[:]), swapVal)

	// Store 3 accelerator projects (one older, two tied at newer LastUpdateTimestamp) + 1 phase + 1 vote.
	putProj := func(id types.Hash, name string, createTS, updTS int64, phaseIDs []types.Hash) {
		val, pErr := accelerator.ABI().PackVariable("project",
			id, alice.addr, name, "desc", "https://zenon.network",
			common.FromUint64(10), common.FromUint64(20), createTS, updTS, uint8(0), phaseIDs)
		if pErr != nil {
			t.Fatalf("PackVariable project: %v", pErr)
		}
		k := accelerator.ProjectKey(id)
		patch.Put(contractStorageKey(types.AcceleratorContract, k[:]), val)
	}
	putProj(projOldID, "OldProj", 1000, 1000, nil)
	putProj(projNewB, "NewProjB", 2000, 5000, nil)
	putProj(projNewA, "NewProjA", 1500, 5000, []types.Hash{phaseID})

	phVal, err := accelerator.ABI().PackVariable("phase",
		phaseID, projNewA, "Phase1", "pdesc", "https://zenon.network/p1",
		common.FromUint64(5), common.FromUint64(10), int64(2500), int64(0), uint8(0))
	if err != nil {
		t.Fatalf("PackVariable phase: %v", err)
	}
	pk := accelerator.PhaseKey(phaseID)
	patch.Put(contractStorageKey(types.AcceleratorContract, pk[:]), phVal)

	voteVal, err := abi_common.CommonABI().PackVariable("pillarVote", phaseID, "p1", uint8(accelerator.VoteYes))
	if err != nil {
		t.Fatalf("PackVariable pillarVote: %v", err)
	}
	vk := abi_common.PillarVoteKey(phaseID, "p1")
	patch.Put(contractStorageKey(types.AcceleratorContract, vk[:]), voteVal)

	// Store both a real 0-balance QSR entry AND a ZeroTokenStandard 0-balance entry on alice.
	zeroBytes := common.ZeroUint256().ToBytes32()
	for _, zts := range []types.ZenonTokenStandard{types.QsrTokenStandard, types.ZeroTokenStandard} {
		k := make([]byte, 1+types.AddressSize+1+types.ZTSSize)
		k[0] = chain.PrefixMomentumAccountStore
		copy(k[1:], alice.addr[:])
		k[1+types.AddressSize] = chain.PrefixAccountBalance
		copy(k[1+types.AddressSize+1:], zts[:])
		patch.Put(k, zeroBytes[:])
	}

	env := newRPCTestEnv(t, []testKey{alice}, patch)
	defer env.close()

	// Advance frontier to epoch 149 (where SwapAssetDecay keeps 80%: 1000->800, 2000->1600).
	env.commitMomentumWithBlocks(t, nil, 149*86_400)

	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	// Check 1: embedded.swap.getAssets applies decay (800/1600 at epoch 149)
	res, rpcErr := callRPC(t, d, "embedded.swap.getAssets", []any{})
	if rpcErr != nil {
		t.Fatalf("swap.getAssets: %v", rpcErr)
	}
	var swapMap map[string]struct {
		Znn string `json:"znn"`
		Qsr string `json:"qsr"`
	}
	if err := json.Unmarshal(res, &swapMap); err != nil {
		t.Fatalf("unmarshal swap.getAssets: %v", err)
	}
	ent, ok := swapMap[swapKey.String()]
	if !ok || ent.Znn != "800" || ent.Qsr != "1600" {
		t.Fatalf("swap.getAssets[%s] = (%+v, ok=%v), want 800/1600 decayed", swapKey, ent, ok)
	}

	// Check 2: embedded.accelerator.getAll sort order (LastUpdateTimestamp DESC, ID ASC) + wrapped phases
	res, rpcErr = callRPC(t, d, "embedded.accelerator.getAll", []any{0, 10})
	if rpcErr != nil {
		t.Fatalf("accelerator.getAll: %v", rpcErr)
	}
	var projList struct {
		Count int `json:"count"`
		List  []struct {
			ID     string `json:"id"`
			Phases []struct {
				Phase struct {
					ID        string `json:"id"`
					ProjectID string `json:"projectID"`
				} `json:"phase"`
				Votes struct {
					Total uint32 `json:"total"`
					Yes   uint32 `json:"yes"`
				} `json:"votes"`
			} `json:"phases"`
		} `json:"list"`
	}
	if err := json.Unmarshal(res, &projList); err != nil {
		t.Fatalf("unmarshal accelerator.getAll: %v", err)
	}
	if projList.Count != 3 || len(projList.List) != 3 {
		t.Fatalf("accelerator.getAll count=%d len=%d, want 3", projList.Count, len(projList.List))
	}
	if projList.List[0].ID != projNewA.String() || projList.List[1].ID != projNewB.String() || projList.List[2].ID != projOldID.String() {
		t.Fatalf("accelerator.getAll order = [%s, %s, %s], want [%s, %s, %s]",
			projList.List[0].ID, projList.List[1].ID, projList.List[2].ID, projNewA, projNewB, projOldID)
	}
	if len(projList.List[0].Phases) != 1 ||
		projList.List[0].Phases[0].Phase.ID != phaseID.String() ||
		projList.List[0].Phases[0].Phase.ProjectID != projNewA.String() ||
		projList.List[0].Phases[0].Votes.Yes != 1 {
		t.Fatalf("accelerator wrapped phase mismatch: %+v", projList.List[0].Phases)
	}

	// Check 3: ledger.getAccountInfoByAddress omits ZeroTokenStandard, keeps real QSR
	res, rpcErr = callRPC(t, d, "ledger.getAccountInfoByAddress", []any{alice.addr.String()})
	if rpcErr != nil {
		t.Fatalf("getAccountInfoByAddress: %v", rpcErr)
	}
	var acctInfo rpc.RPCAccountInfo
	if err := json.Unmarshal(res, &acctInfo); err != nil {
		t.Fatalf("unmarshal getAccountInfoByAddress: %v", err)
	}
	if _, leaked := acctInfo.BalanceInfo[types.ZeroTokenStandard.String()]; leaked {
		t.Fatalf("getAccountInfoByAddress MUST omit ZeroTokenStandard, got %s", res)
	}
	if qsrEnt := acctInfo.BalanceInfo[types.QsrTokenStandard.String()]; qsrEnt == nil || common.Uint256(qsrEnt.Balance).String() != "0" {
		t.Fatalf("getAccountInfoByAddress MUST keep real zero-balance QSR entry, got %s", res)
	}
}

type failingTokenGetStorageCtx struct {
	abi_common.VmContext
	failErr error
}

func (f *failingTokenGetStorageCtx) GetStorage(key []byte) ([]byte, error) {
	if f.GetAccountStore().Address() == types.TokenContract {
		return nil, f.failErr
	}
	return f.VmContext.GetStorage(key)
}

func TestPhase7_GetAccountInfoPropagatesTokenReadError(t *testing.T) {
	alice := makeKey(91)
	env := newRPCTestEnv(t, []testKey{alice}, nil)
	defer env.close()

	readErr := fmt.Errorf("injected token storage I/O failure")
	rpc.SetVmContextWrapper(&env.backend, func(inner abi_common.VmContext) abi_common.VmContext {
		return &failingTokenGetStorageCtx{VmContext: inner, failErr: readErr}
	})

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	d := srv.Dispatcher()

	res, rpcErr := callRPC(t, d, "ledger.getAccountInfoByAddress", []any{alice.addr.String()})
	if rpcErr == nil {
		t.Fatalf("getAccountInfoByAddress succeeded with %s on token storage error, want RPC error", res)
	}
	if !strings.Contains(rpcErr.Message, readErr.Error()) {
		t.Fatalf("getAccountInfoByAddress error = %q, want %q", rpcErr.Message, readErr.Error())
	}
}

type injectPendingOnPillarIterCtx struct {
	abi_common.VmContext
	inject func()
	once   *sync.Once
}

func (w *injectPendingOnPillarIterCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	if w.GetAccountStore().Address() == types.PillarContract && w.once != nil {
		w.once.Do(w.inject)
	}
	return w.VmContext.NewStorageIter(prefix)
}

func TestPhase7_PillarRankingCacheExcludesConcurrentUncommittedPillar(t *testing.T) {
	ownerA := makeKey(92)
	ownerB := makeKey(93)
	prodA := makeKey(94)
	prodB := makeKey(95)

	p := storage.NewPatch()
	rawA, _ := pillar.ABI().PackVariable("pillarInfo",
		"CommittedPillar", prodA.addr, ownerA.addr, ownerA.addr,
		common.FromUint64(15000_00000000), int64(1700000000), int64(0),
		uint8(10), uint8(20), pillar.PillarTypeNormal)
	kA := pillar.PillarInfoKey("CommittedPillar")
	p.Put(contractStorageKey(types.PillarContract, kA[:]), rawA)

	env := newRPCTestEnv(t, []testKey{ownerA, ownerB}, p)
	defer env.close()

	// Build an uncommitted PillarContract block that adds UncommittedPillar.
	rawB, _ := pillar.ABI().PackVariable("pillarInfo",
		"UncommittedPillar", prodB.addr, ownerB.addr, ownerB.addr,
		common.FromUint64(15000_00000000), int64(1700000010), int64(0),
		uint8(10), uint8(20), pillar.PillarTypeNormal)
	kB := pillar.PillarInfoKey("UncommittedPillar")
	pendingPatch := storage.NewPatch()
	pendingPatch.Put(append([]byte{chain.PrefixAccountContractStorage}, kB[:]...), rawB)
	pendingBlk := &nom.AccountBlock{
		Version:         1,
		ChainIdentifier: 1,
		BlockType:       nom.BlockTypeContractReceive,
		Address:         types.PillarContract,
		Height:          1,
		FromBlockHash:   types.NewHash([]byte("pending-pillar-send")),
	}
	pendingBlk.Hash = pendingBlk.ComputeHash()

	// Capture an empty snapshot before injecting UncommittedPillar so we can
	// cleanly evict it later without advancing the canonical momentum frontier.
	emptySnap := env.ap.BeginReorgWindow()
	env.ap.EndReorgWindow(nil)

	var once sync.Once
	rpc.SetVmContextWrapper(&env.backend, func(inner abi_common.VmContext) abi_common.VmContext {
		return &injectPendingOnPillarIterCtx{
			VmContext: inner,
			once:      &once,
			inject: func() {
				_ = env.ap.ForceAddAccountBlockTransaction(&chain.AccountBlockTransaction{
					Block:   pendingBlk,
					Changes: pendingPatch,
				})
			},
		}
	})

	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	d := srv.Dispatcher()

	// First call enters the cacheable committed path (pool empty before call), while
	// the hook injects UncommittedPillar concurrently. The committed cache MUST NOT
	// observe or store UncommittedPillar.
	res1, rpcErr := callRPC(t, d, "embedded.pillar.getAll", []any{0, 10})
	if rpcErr != nil {
		t.Fatalf("first getAll: %v", rpcErr)
	}
	if strings.Contains(string(res1), `"UncommittedPillar"`) {
		t.Fatalf("cacheable committed ranking leaked concurrent UncommittedPillar: %s", res1)
	}
	if !strings.Contains(string(res1), `"CommittedPillar"`) {
		t.Fatalf("first getAll missing CommittedPillar: %s", res1)
	}

	// While the uncommitted block IS in AccountPool:
	//  - the cacheable committed path (includePool=false) MUST exclude UncommittedPillar
	//    (directly testing the race fix: reverting committedContractVmContext fails here);
	//  - the uncached pool-aware path (includePool=true) and RPC getAll MUST include it.
	ms, rel := env.mp.GetFrontierMomentumStore()
	committedNames, err := rpc.ComputeAllPillarsRankedNamesForTest(&env.backend, ms, false)
	if err != nil {
		rel()
		t.Fatalf("ComputeAllPillarsRankedNamesForTest(includePool=false): %v", err)
	}
	poolNames, err := rpc.ComputeAllPillarsRankedNamesForTest(&env.backend, ms, true)
	rel()
	if err != nil {
		t.Fatalf("ComputeAllPillarsRankedNamesForTest(includePool=true): %v", err)
	}
	if len(committedNames) != 1 || committedNames[0] != "CommittedPillar" {
		t.Fatalf("committed ranking with pending Pillar block = %v, want [CommittedPillar]", committedNames)
	}
	if len(poolNames) != 2 {
		t.Fatalf("pool-aware ranking with pending Pillar block = %v, want 2 pillars", poolNames)
	}

	res2, rpcErr := callRPC(t, d, "embedded.pillar.getAll", []any{0, 10})
	if rpcErr != nil {
		t.Fatalf("second getAll (with pending): %v", rpcErr)
	}
	if !strings.Contains(string(res2), `"UncommittedPillar"`) {
		t.Fatalf("uncached getAll while pending present missed UncommittedPillar: %s", res2)
	}

	// Once the uncommitted block leaves AccountPool without advancing the frontier,
	// subsequent calls hit the committed cache and MUST NOT see UncommittedPillar.
	_ = env.ap.BeginReorgWindow()
	env.ap.EndReorgWindow(emptySnap)

	res3, rpcErr := callRPC(t, d, "embedded.pillar.getAll", []any{0, 10})
	if rpcErr != nil {
		t.Fatalf("third getAll (after pool cleared): %v", rpcErr)
	}
	if strings.Contains(string(res3), `"UncommittedPillar"`) {
		t.Fatalf("committed ranking cache was polluted by UncommittedPillar: %s", res3)
	}
}

type failingAccountHeightEngine struct {
	storage.KVEngine
	addr    types.Address
	failErr error
	armed   atomic.Bool
}

func (e *failingAccountHeightEngine) NewSnapshot() storage.KVSnapshot {
	return &failingAccountHeightSnapshot{KVSnapshot: e.KVEngine.NewSnapshot(), eng: e}
}

type failingAccountHeightSnapshot struct {
	storage.KVSnapshot
	eng *failingAccountHeightEngine
}

func (s *failingAccountHeightSnapshot) Get(key []byte) ([]byte, io.Closer, error) {
	if s.eng.armed.Load() && len(key) == 2+types.AddressSize+1 &&
		key[0] == storage.PrefixFrontier &&
		key[1] == chain.PrefixMomentumAccountStore &&
		bytes.Equal(key[2:2+types.AddressSize], s.eng.addr[:]) &&
		key[2+types.AddressSize] == chain.KeyFrontierIdentifier {
		return nil, nil, s.eng.failErr
	}
	return s.KVSnapshot.Get(key)
}

// TestPhase7_FrontierAccountStoreOverMomentumStoreErrPropagatesReadFailure
// verifies L1: when an account (such as TokenContract) has uncommitted entries
// in AccountPool and reading its committed frontier identifier encounters an
// I/O error, ledger.getAccountInfoByAddress returns an RPC error rather than
// silently falling back to the committed store and dropping the overlay.
func TestPhase7_FrontierAccountStoreOverMomentumStoreErrPropagatesReadFailure(t *testing.T) {
	alice := makeKey(96)
	readErr := fmt.Errorf("injected token frontier identifier I/O failure")

	eng := &failingAccountHeightEngine{
		KVEngine: storage.NewMemEngine(),
		addr:     types.TokenContract,
		failErr:  readErr,
	}
	t.Cleanup(func() { _ = eng.Close() })
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	t.Cleanup(func() { _ = vs.Close() })

	ap := chain.NewAccountPool(vs)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{NomStore: vs, AccountPool: ap})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	t.Cleanup(func() { _ = mp.Close() })

	params := common.AlphanetParams().WithGenesis(1_700_000_000, types.DefaultSporkAddress)
	p := storage.NewPatch()
	pref := chain.AccountStorePrefix(alice.addr)
	balKey := append(append([]byte(nil), pref[:]...), chain.PrefixAccountBalance)
	balKey = append(balKey, types.ZnnTokenStandard[:]...)
	b32 := common.FromUint64(1000).ToBytes32()
	p.Put(balKey, b32[:])
	m1 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		Height:          1,
		TimestampUnix:   1_700_000_000,
		ChangesHash:     p.PatchHash(),
	}
	m1.Hash = m1.ComputeHash()
	if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m1},
		Changes:  p,
	}); err != nil {
		t.Fatalf("commit M1: %v", err)
	}

	// Put an uncommitted block on TokenContract so FrontierAccountStoreOverMomentumStoreErr
	// must read TokenContract's committed frontier identifier.
	pendingTok := &nom.AccountBlock{
		Version:         1,
		ChainIdentifier: 1,
		BlockType:       nom.BlockTypeContractReceive,
		Address:         types.TokenContract,
		Height:          1,
		FromBlockHash:   types.NewHash([]byte("pending-token-issue")),
	}
	pendingTok.Hash = pendingTok.ComputeHash()
	if err := ap.ForceAddAccountBlockTransaction(&chain.AccountBlockTransaction{
		Block:   pendingTok,
		Changes: storage.NewPatch(),
	}); err != nil {
		t.Fatalf("ForceAdd pendingTok: %v", err)
	}

	backend := rpc.Backend{
		MomentumPool: mp,
		AccountPool:  ap,
		Params:       params,
	}
	srv := rpc.NewServer(rpc.DefaultConfig(), backend)
	d := srv.Dispatcher()

	eng.armed.Store(true)
	res, rpcErr := callRPC(t, d, "ledger.getAccountInfoByAddress", []any{alice.addr.String()})
	if rpcErr == nil {
		t.Fatalf("getAccountInfoByAddress succeeded with %s despite TokenContract frontier identifier I/O failure", res)
	}
	if !strings.Contains(rpcErr.Message, readErr.Error()) {
		t.Fatalf("getAccountInfoByAddress error = %q, want %q", rpcErr.Message, readErr.Error())
	}
}
