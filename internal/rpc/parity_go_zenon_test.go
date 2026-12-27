package rpc_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/liquidity"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
)

func TestGoZenonParity_UncommittedAccountPoolReadsAndExpandedDescendants(t *testing.T) {
	alice := makeKey(0x71)
	env := newRPCTestEnv(t, []testKey{alice}, nil)
	defer env.close()

	// 1. Stage an uncommitted embedded PillarContract QSR deposit patch in AccountPool:
	//    embedded.pillar.getDepositedQsr MUST read the uncommitted frontier (go-zenon parity)
	//    with only 1 VersionedStore view acquired!
	probe := newStorageProbe(t, &env.backend, true)
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()
	qsrKey := abi_common.QsrDepositKey(alice.addr)
	qsrRaw, err := abi_common.CommonABI().PackVariable("qsrDeposit", common.FromUint64(42_000))
	if err != nil {
		t.Fatalf("pack qsrDeposit: %v", err)
	}
	patch := storage.NewPatch()
	patch.Put(append([]byte{chain.PrefixAccountContractStorage}, qsrKey[:]...), qsrRaw)

	descSend := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeContractSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              types.PillarContract,
		ToAddress:            alice.addr,
		Amount:               common.FromUint64(555),
		TokenStandard:        types.ZnnTokenStandard,
	}
	descSend.Hash = descSend.ComputeHash()

	parentRecv := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeContractReceive,
		PreviousHash:         descSend.Hash,
		Height:               2,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              types.PillarContract,
		FromBlockHash:        makeHash(999),
		DescendantBlocks:     []*nom.AccountBlock{descSend},
	}
	parentRecv.Hash = parentRecv.ComputeHash()

	if err := env.ap.ForceAddAccountBlockTransaction(&chain.AccountBlockTransaction{
		Block:   parentRecv,
		Changes: patch,
	}); err != nil {
		t.Fatalf("ForceAddAccountBlockTransaction: %v", err)
	}

	probe.take()
	res, rpcErr := callRPC(t, d, "embedded.pillar.getDepositedQsr", []any{alice.addr.String()})
	if rpcErr != nil || string(res) != `"42000"` {
		t.Fatalf("uncommitted getDepositedQsr = (%s, %v), want \"42000\"", res, rpcErr)
	}
	if s := probe.take(); s.views != 1 {
		t.Fatalf("contractVmContext views = %d, want 1", s.views)
	}

	// 2. ledger.getAccountBlocksByPage on PillarContract MUST expand [descSend, parentRecv] (height 2 -> height 1)!
	blkRes, rpcErr := callRPC(t, d, "ledger.getAccountBlocksByPage", []any{types.PillarContract.String(), 0, 10})
	if rpcErr != nil {
		t.Fatalf("ledger.getAccountBlocksByPage: %v", rpcErr)
	}
	var blkList struct {
		Count int `json:"count"`
		List  []struct {
			Hash   string `json:"hash"`
			Height uint64 `json:"height"`
		} `json:"list"`
	}
	if err := json.Unmarshal(blkRes, &blkList); err != nil {
		t.Fatalf("unmarshal getBlocksByPage: %v", err)
	}
	if blkList.Count != 2 || len(blkList.List) != 2 ||
		blkList.List[0].Hash != parentRecv.Hash.String() || blkList.List[1].Hash != descSend.Hash.String() {
		t.Fatalf("expanded uncommitted getBlocksByPage = %+v, want [parentRecv(h=2), descSend(h=1)]", blkList)
	}

	// 3. ledger.publishRawTransaction is idempotent on duplicate submission (ErrBlockAlreadyInPool -> nil)!
	uSend := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            alice.addr,
		Amount:               common.FromUint64(10),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	rawTx := rpc.ToRPCAccountBlock(uSend, nil, env.params, false)
	for attempt := 0; attempt < 2; attempt++ {
		if _, rpcErr := callRPC(t, d, "ledger.publishRawTransaction", []any{rawTx}); rpcErr != nil {
			t.Fatalf("publishRawTransaction attempt %d = %v, want idempotent nil", attempt, rpcErr)
		}
	}
}

func TestGoZenonParity_Issues92_93_95_LiquidityKeysAndPtlcReclaim(t *testing.T) {
	alice := makeKey(0x72)
	p := storage.NewPatch()
	put := func(contract types.Address, subkey, val []byte) {
		p.Put(contractStorageKey(contract, subkey), val)
	}

	// Seed #92: LastEpochUpdate = 4 on PillarContract, with rewards ONLY at epochs 4 and 1!
	leRaw, _ := abi_common.CommonABI().PackVariable("lastEpochUpdate", int64(4))
	leKey := abi_common.LastEpochUpdateKey()
	put(types.PillarContract, leKey[:], leRaw)
	for _, ep := range []uint64{1, 4} {
		rRaw, _ := abi_common.CommonABI().PackVariable("rewardDepositHistory", common.FromUint64(ep*100), common.FromUint64(ep*10))
		rk := abi_common.RewardDepositHistoryKey(alice.addr, ep)
		put(types.PillarContract, rk[:], rRaw)
	}
	// Seed DelegatedPillar to a pillar absent from [0x01] -> status defaults to 2 (revoked)!
	delRaw, _ := pillar.ABI().PackVariable("delegationInfo", "GhostPillar")
	dk := pillar.DelegationInfoKey(alice.addr)
	put(types.PillarContract, dk[:], delRaw)

	// Seed #93 & #95: OrchestratorInfo (ConfirmationsToFinality=12), active network (2,1) with RedeemDelay=8,
	// two unsigned wraps at same height (5) to test descending ID tie-break, and an active + inactive unwrap!
	oiRaw, _ := bridge.ABI().PackVariable("orchestratorInfo", uint64(10), uint32(1), uint32(12), uint32(10), uint64(0))
	oiKey := bridge.OrchestratorInfoKey()
	put(types.BridgeContract, oiKey[:], oiRaw)

	tpRaw, _ := bridge.ABI().PackVariable("tokenPair",
		types.ZnnTokenStandard, "0x"+strings.Repeat("aa", 20),
		true, true, true, common.FromUint64(1), uint32(0), uint32(8), "{}",
	)
	netRaw, _ := bridge.ABI().PackVariable("networkInfo", uint32(2), uint32(1), "eth", "0xbridge", "{}", [][]byte{tpRaw})
	nk := bridge.NetworkInfoKey(2, 1)
	put(types.BridgeContract, nk[:], netRaw)

	toLower := "0x" + strings.Repeat("bc", 20)
	var idLow, idHigh types.Hash
	idLow[0], idHigh[0] = 0x10, 0xf0
	for _, id := range []types.Hash{idLow, idHigh} {
		wRaw, _ := bridge.ABI().PackVariable("wrapRequest",
			uint32(2), uint32(1), toLower, types.ZnnTokenStandard, "0x"+strings.Repeat("aa", 20),
			common.FromUint64(500), common.FromUint64(5), "", uint64(5),
		)
		put(types.BridgeContract, bridge.WrapRequestKey(5, id), wRaw)
	}

	uActiveHash := makeHash(101)
	uActiveRaw, _ := bridge.ABI().PackVariable("unwrapRequest",
		uint64(3), uint32(2), uint32(1), alice.addr, "0x"+strings.Repeat("aa", 20),
		types.ZnnTokenStandard, common.FromUint64(900), "sig", uint8(0), uint8(0),
	)
	uk1 := bridge.UnwrapRequestKey(uActiveHash, 0)
	put(types.BridgeContract, uk1[:], uActiveRaw)

	uRemovedHash := makeHash(102)
	uRemovedRaw, _ := bridge.ABI().PackVariable("unwrapRequest",
		uint64(3), uint32(2), uint32(1), alice.addr, "0x"+strings.Repeat("ff", 20), /* removed pair */
		types.ZnnTokenStandard, common.FromUint64(900), "sig", uint8(0), uint8(0),
	)
	uk2 := bridge.UnwrapRequestKey(uRemovedHash, 0)
	put(types.BridgeContract, uk2[:], uRemovedRaw)

	// Seed LiquidityStakeEntry to verify JSON field names (startTime, revokeTime, expirationTime, stakeAddress)!
	lsID := makeHash(201)
	lsRaw, lsErr := liquidity.ABI().PackVariable("liquidityStakeEntry",
		common.FromUint64(1234), types.ZnnTokenStandard, common.FromUint64(100), int64(1000), int64(0), int64(2000),
	)
	if lsErr != nil {
		t.Fatalf("pack liquidityStakeEntry: %v", lsErr)
	}
	lsk := liquidity.LiquidityStakeEntryKey(alice.addr, lsID)
	put(types.LiquidityContract, lsk[:], lsRaw)

	env := newRPCTestEnv(t, []testKey{alice}, p)
	defer env.close()
	// Advance frontier to height 7 (so wrap height=5 + ctf=12 -> rem=10; unwrap height=3 + delay=8 -> rem=4).
	for h := 2; h <= 7; h++ {
		env.commitMomentumWithBlocks(t, nil, 10)
	}
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	// Verify #92: Count=5, zero-filled epochs [4, 3, 2, 1, 0]!
	rewRes, rpcErr := callRPC(t, d, "embedded.pillar.getFrontierRewardByPage", []any{alice.addr.String(), 0, 10})
	if rpcErr != nil {
		t.Fatalf("getFrontierRewardByPage: %v", rpcErr)
	}
	var rewPage struct {
		Count int64 `json:"count"`
		List  []struct {
			Epoch     uint64 `json:"epoch"`
			ZnnAmount string `json:"znnAmount"`
		} `json:"list"`
	}
	_ = json.Unmarshal(rewRes, &rewPage)
	if rewPage.Count != 5 || len(rewPage.List) != 5 ||
		rewPage.List[0].Epoch != 4 || rewPage.List[0].ZnnAmount != "400" ||
		rewPage.List[1].Epoch != 3 || rewPage.List[1].ZnnAmount != "0" ||
		rewPage.List[3].Epoch != 1 || rewPage.List[3].ZnnAmount != "100" ||
		rewPage.List[4].Epoch != 0 || rewPage.List[4].ZnnAmount != "0" {
		t.Fatalf("#92 reward page mismatch: %s", rewRes)
	}

	// Verify getDelegatedPillar default status == 2 when pillar is absent from [0x01].
	delRes, rpcErr := callRPC(t, d, "embedded.pillar.getDelegatedPillar", []any{alice.addr.String()})
	if rpcErr != nil || !strings.Contains(string(delRes), `"status":2`) {
		t.Fatalf("getDelegatedPillar = (%s, %v), want status:2", delRes, rpcErr)
	}

	// Verify #93 & #95 wrap enrichment + uppercase toAddress + descending ID tie-break on unsigned!
	wrapRes, rpcErr := callRPC(t, d, "embedded.bridge.getAllWrapTokenRequestsByToAddress", []any{strings.ToUpper(toLower), 0, 10})
	if rpcErr != nil {
		t.Fatalf("getAllWrapTokenRequestsByToAddress(UPPER): %v", rpcErr)
	}
	if !strings.Contains(string(wrapRes), `"confirmationsToFinality":10`) || !strings.Contains(string(wrapRes), `"token":{`) {
		t.Fatalf("#93 wrap enrichment missing token/confirmationsToFinality: %s", wrapRes)
	}
	unsRes, rpcErr := callRPC(t, d, "embedded.bridge.getAllUnsignedWrapTokenRequests", []any{0, 10})
	if rpcErr != nil {
		t.Fatalf("getAllUnsignedWrapTokenRequests: %v", rpcErr)
	}
	var unsPage struct {
		Count int `json:"count"`
		List  []struct {
			ID string `json:"id"`
		} `json:"list"`
	}
	_ = json.Unmarshal(unsRes, &unsPage)
	if unsPage.Count != 2 || unsPage.List[0].ID != idHigh.String() || unsPage.List[1].ID != idLow.String() {
		t.Fatalf("#95 unsigned tie-break = %+v, want [idHigh, idLow]", unsPage)
	}

	// Verify #93 & #95 unwrap enrichment (token + redeemableIn=4), active-pair filtering, and empty toAddress!
	unwRes, rpcErr := callRPC(t, d, "embedded.bridge.getAllUnwrapTokenRequestsByToAddress", []any{"", 0, 10})
	if rpcErr != nil {
		t.Fatalf("getAllUnwrapTokenRequestsByToAddress empty: %v", rpcErr)
	}
	if !strings.Contains(string(unwRes), `"count":1`) || !strings.Contains(string(unwRes), `"redeemableIn":4`) || !strings.Contains(string(unwRes), `"token":{`) {
		t.Fatalf("#93/#95 unwrap enrichment or active-pair filter mismatch: %s", unwRes)
	}
	if _, rpcErr := callRPC(t, d, "embedded.bridge.getUnwrapTokenRequestByHashAndLog", []any{uRemovedHash.String(), 0}); rpcErr == nil || rpcErr.Message != "token not found" {
		t.Fatalf("getUnwrapTokenRequestByHashAndLog(removed pair) = %+v, want ErrTokenNotFound", rpcErr)
	}

	// Verify LiquidityStakeEntry JSON keys!
	lsRes, rpcErr := callRPC(t, d, "embedded.liquidity.getLiquidityStakeEntriesByAddress", []any{alice.addr.String(), 0, 10})
	if rpcErr != nil {
		t.Fatalf("getLiquidityStakeEntriesByAddress: %v", rpcErr)
	}
	for _, wantKey := range []string{`"startTime":1000`, `"revokeTime":0`, `"expirationTime":2000`, `"stakeAddress":`} {
		if !strings.Contains(string(lsRes), wantKey) {
			t.Fatalf("getLiquidityStakeEntriesByAddress missing %s: %s", wantKey, lsRes)
		}
	}

	// Verify ptlc.getReclaimLockById returns "data non existent"!
	if _, rpcErr := callRPC(t, d, "embedded.ptlc.getReclaimLockById", []any{makeHash(999).String()}); rpcErr == nil || rpcErr.Message != "data non existent" {
		t.Fatalf("ptlc.getReclaimLockById(absent) = %+v, want 'data non existent'", rpcErr)
	}
}
