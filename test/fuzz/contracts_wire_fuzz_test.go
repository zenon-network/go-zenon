package fuzz_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p/libp2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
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
// 10. All 12 Embedded Contracts ValidateSendBlock Fuzz Target (ALL 32 Spork Masks)
// -----------------------------------------------------------------------------

func FuzzAll12EmbeddedContractsValidateSend(f *testing.F) {
	params := common.AlphanetParams()
	reg := supervisor.NewFullRegistry(params)

	contracts := []types.Address{
		types.PlasmaContract,
		types.PillarContract,
		types.TokenContract,
		types.SentinelContract,
		types.SwapContract,
		types.StakeContract,
		types.SporkContract,
		types.AcceleratorContract,
		types.HtlcContract,
		types.PtlcContract,
		types.BridgeContract,
		types.LiquidityContract,
	}

	// Seed valid packed payloads for every single contract so the fuzzer starts inside valid selectors!
	seedPacks := []struct {
		idx  uint8
		data []byte
	}{
		{0, mustPack(plasma.ABI().PackMethod("Fuse", types.PlasmaContract))},
		{0, mustPack(plasma.ABI().PackMethod("CancelFuse", types.ZeroHash))},
		{0, mustPack(plasma.ABI().PackMethod("SetVariables", uint64(4200000), uint64(1050000), uint64(1050000), uint8(10), uint8(20)))},
		{1, mustPack(pillar.ABI().PackMethod("Delegate", "p1"))},
		{1, mustPack(pillar.ABI().PackMethod("Register", "p1", types.PlasmaContract, types.PlasmaContract, uint8(0), uint8(100)))},
		{1, mustPack(pillar.ABI().PackMethod("RegisterLegacy", "p1", types.PlasmaContract, types.PlasmaContract, uint8(0), uint8(100), "a", "b"))},
		{2, mustPack(token.ABI().PackMethod("IssueToken", "T", "T", "t.dev", common.FromUint64(1), common.FromUint64(10), uint8(8), true, true, true))},
		{2, mustPack(token.ABI().PackMethod("Mint", types.ZnnTokenStandard, common.FromUint64(1), types.PlasmaContract))},
		{3, mustPack(sentinel.ABI().PackMethod("Register"))},
		{4, mustPack(swap.ABI().PackMethod("RetrieveAssets", "AAAA", "BBBB"))},
		{5, mustPack(stake.ABI().PackMethod("Stake", int64(30*86400)))},
		{6, mustPack(spork.ABI().PackMethod("CreateSpork", "s", "d"))},
		{6, mustPack(spork.ABI().PackMethod("ActivateSpork", types.DynamicPlasmaSpork))},
		{7, mustPack(accelerator.ABI().PackMethod("CreateProject", "p", "d", "https://x.y", common.FromUint64(1), common.FromUint64(1)))},
		{7, mustPack(accelerator.ABI().PackMethod("VoteByName", types.ZeroHash, "p1", uint8(0)))},
		{8, mustPack(htlc.ABI().PackMethod("Create", types.PlasmaContract, int64(100), uint8(0), uint8(32), make([]byte, 32)))},
		{8, mustPack(htlc.ABI().PackMethod("Unlock", types.ZeroHash, make([]byte, 32)))},
		{9, mustPack(ptlc.ABI().PackMethod("Create", int64(100), uint8(0), make([]byte, 32), types.PlasmaContract))},
		{9, mustPack(ptlc.ABI().PackMethod("CreateWithReclaimLock", int64(100), uint8(0), make([]byte, 32), types.PlasmaContract, uint8(0), make([]byte, 32)))},
		{10, mustPack(bridge.ABI().PackMethod("ChangeTssECDSAPubKey", "AAAA", "BBBB", "CCCC"))},
		{10, mustPack(bridge.ABI().PackMethod("SetTokenPair", uint32(2), uint32(1), types.ZnnTokenStandard, "0x1", true, true, true, common.FromUint64(1), uint32(10), uint32(10), "{}"))},
		{10, mustPack(bridge.ABI().PackMethod("NominateGuardians", []types.Address{types.PlasmaContract}))},
		{11, mustPack(liquidity.ABI().PackMethod("SetTokenTuple", []string{types.ZnnTokenStandard.String()}, []uint32{5000}, []uint32{5000}, []common.Uint256{common.FromUint64(1)}))},
		{11, mustPack(liquidity.ABI().PackMethod("LiquidityStake", int64(30*86400)))},
	}
	for _, sp := range seedPacks {
		f.Add(sp.idx, uint8(0x1f), uint8(0), uint64(100_000_000), sp.data)
	}
	f.Add(uint8(0), uint8(0), uint8(1), uint64(0), []byte{})

	tokens := []types.ZenonTokenStandard{
		types.ZnnTokenStandard,
		types.QsrTokenStandard,
		types.ZeroTokenStandard,
	}

	f.Fuzz(func(t *testing.T, contractIdx, sporkMask, tokIdx uint8, amount uint64, data []byte) {
		if len(data) > 32*1024 {
			data = data[:32*1024]
		}
		target := contracts[int(contractIdx)%len(contracts)]
		tok := tokens[int(tokIdx)%len(tokens)]
		mask := sporkMask & 0x1F

		m, err := reg.GetMethod(mask, target, data)
		if err != nil || m == nil {
			return
		}
		dataCopy := append([]byte(nil), data...)
		blk := &nom.AccountBlock{
			Version:         1,
			ChainIdentifier: 1,
			BlockType:       nom.BlockTypeUserSend,
			Address:         types.DefaultSporkAddress,
			ToAddress:       target,
			TokenStandard:   tok,
			Amount:          common.FromUint64(amount),
			Data:            dataCopy,
			Height:          1,
		}
		// Must NEVER panic on any combination of contract, sporkMask, token, amount, or calldata!
		_ = m.ValidateSendBlock(blk)
	})
}

func mustPack(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// -----------------------------------------------------------------------------
// 11. Protocol "eth"/61 Wire Decoders & Libp2p Stream Framing Fuzz Target
// -----------------------------------------------------------------------------

func FuzzProtocolWireAndLibp2pFrame(f *testing.F) {
	b := seedAccountBlock()
	m := seedMomentum()
	dm := &nom.DetailedMomentum{Momentum: m, AccountBlocks: []*nom.AccountBlock{b}}

	f.Add(protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: 61, NetworkID: 1, TD: 100, CurrentBlock: m.Hash, GenesisBlock: types.Hash{1},
	}))
	if enc, err := protocol.EncodeBlocksMsg([]*nom.DetailedMomentum{dm}); err == nil {
		f.Add(enc)
	}
	if enc, err := protocol.EncodeNewBlockMsg(protocol.NewBlockData{Momentum: m, AccountBlocks: []*nom.AccountBlock{b}}); err == nil {
		f.Add(enc)
	}
	if enc, err := protocol.EncodeTxMsg([]*nom.AccountBlock{b}); err == nil {
		f.Add(enc)
	}
	if enc, err := protocol.EncodeHashListMsg([]types.Hash{m.Hash, b.Hash}); err == nil {
		f.Add(enc)
	}
	f.Add(protocol.EncodeGetBlockHashesMsg(protocol.GetBlockHashesData{Origin: m.Hash, Amount: 64}))
	f.Add(protocol.EncodeGetBlockHashesFromNumberMsg(protocol.GetBlockHashesFromNumberData{Number: 1, Amount: 64}))
	f.Add([]byte{})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 256*1024 {
			data = data[:256*1024]
		}
		_, _ = protocol.DecodeStatusMsg(data)
		_, _ = protocol.DecodeHashListMsg(data, 512)
		_, _ = protocol.DecodeHashListMsgStrict(data, 512)
		_, _ = protocol.DecodeGetBlockHashesMsg(data)
		_, _ = protocol.DecodeGetBlockHashesFromNumberMsg(data)
		_, _ = protocol.DecodeBlocksMsg(data)
		_, _ = protocol.DecodeNewBlockMsg(data)
		_, _ = protocol.DecodeTxMsg(data)
		_, _ = libp2p.ReadStreamFrame(bytes.NewReader(data), 1024*1024)
	})
}

// -----------------------------------------------------------------------------
// 12. Full HTTP JSON-RPC Server Dispatch & Batch Fuzz Target
// -----------------------------------------------------------------------------

func FuzzRPCServerDispatch(f *testing.F) {
	eng := storage.NewMemEngine()
	defer func() { _ = eng.Close() }()
	nomStore, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		f.Fatalf("NewVersionedStore: %v", err)
	}
	defer func() { _ = nomStore.Close() }()

	params := common.AlphanetParams()
	ap := chain.NewAccountPool(nomStore)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    nomStore,
		AccountPool: ap,
		Params:      params,
	})
	if err != nil {
		f.Fatalf("NewMomentumPool: %v", err)
	}
	defer func() { _ = mp.Close() }()

	cfg := rpc.DefaultConfig()
	cfg.HTTPVirtualHosts = []string{"*"}
	srv := rpc.NewServer(cfg, rpc.Backend{
		MomentumPool: mp,
		AccountPool:  ap,
		Params:       params,
	})
	handler := srv.HTTPServer().Handler()

	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"ledger.getFrontierMomentum","params":[]}`))
	f.Add([]byte(`[{"jsonrpc":"2.0","id":1,"method":"stats.syncInfo","params":[]},{"jsonrpc":"2.0","id":2,"method":"embedded.pillar.getAll","params":[0,10]}]`))
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"ledger.publishRawTransaction","params":[{"descendantBlocks":[null]}]}`))
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"embedded.plasma.get","params":["not-an-address"]}`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`null`))
	f.Add([]byte{})
	f.Add(bytes.Repeat([]byte("["), 200))

	f.Fuzz(func(t *testing.T, body []byte) {
		if len(body) > 128*1024 {
			body = body[:128*1024]
		}
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
	})
}
