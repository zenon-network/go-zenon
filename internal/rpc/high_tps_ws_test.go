package rpc_test

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
)

func makeIndexedKey(idx int) testKey {
	var seed [ed25519.SeedSize]byte
	seed[0] = 0x73
	binary.BigEndian.PutUint32(seed[28:32], uint32(idx+1))
	priv := ed25519.NewKeyFromSeed(seed[:])
	pub := priv.Public().(ed25519.PublicKey)
	return testKey{pub: pub, priv: priv, addr: types.PubKeyToAddress(pub)}
}

func TestHighTPS_WSConcurrentIngestion16Conns(t *testing.T) {
	const (
		numConns      = 16
		acctsPerConn  = 8
		txsPerAcct    = 10 // 16 * 8 * 10 = 1,280 publishRawTransaction calls
		readsPerConn  = 20 // + 320 concurrent read calls = 1,600 total WS calls
		totalAccounts = numConns * acctsPerConn
	)

	accounts := make([]testKey, totalAccounts)
	for i := range accounts {
		accounts[i] = makeIndexedKey(i)
	}
	recipient := makeIndexedKey(99999)

	// Enable DynamicPlasmaSpork with 25.2M stress profile in genesis.
	extra := storage.NewPatch()
	sporkRaw, err := chain.SporkRecord{
		ID:                types.DynamicPlasmaSpork,
		Name:              "DynamicPlasma",
		Description:       "WS High TPS test",
		Activated:         true,
		EnforcementHeight: 0,
	}.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI spork: %v", err)
	}
	sk := chain.NomSporkKey(types.DynamicPlasmaSpork)
	extra.Put(sk[:], sporkRaw)
	vars := pow.PlasmaVariables{
		MaxBasePlasmaInMomentum: 25_200_000,
		FusedPlasmaTarget:       10_500_000,
		PowPlasmaTarget:         1_050_000,
		MaxPriceChangePercent:   10,
		PriceChangeDenominator:  20,
	}
	vk := plasma.PlasmaVariablesKey()
	extra.Put(contractStorageKey(types.PlasmaContract, vk[:]), vars.EncodeABI())

	env := newRPCTestEnv(t, accounts, extra)
	defer env.close()

	// Commit an empty height-2 V2 momentum so Dynamic Plasma is active at frontier.
	m2 := &nom.Momentum{
		Version:         2,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    env.genesis.Hash,
		Height:          2,
		TimestampUnix:   env.genesis.TimestampUnix + 10,
		ChangesHash:     storage.NewPatch().PatchHash(),
		PublicKey:       append([]byte(nil), env.producer.pub...),
		NextFusionPrice: 1000,
		NextWorkPrice:   1000,
	}
	m2.Hash = m2.ComputeHash()
	m2.Signature = ed25519.Sign(env.producer.priv, m2.Hash[:])
	if err := env.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2},
		Changes:  storage.NewPatch(),
	}); err != nil {
		t.Fatalf("commit m2: %v", err)
	}
	ma := m2.Identifier()

	// Pre-sign all 1,280 account blocks & marshal publishRawTransaction JSON-RPC payloads.
	connPayloads := make([][]string, numConns)
	for c := 0; c < numConns; c++ {
		var payloads []string
		reqID := 1
		for a := 0; a < acctsPerConn; a++ {
			k := accounts[c*acctsPerConn+a]
			var prev types.HashHeight
			for h := 0; h < txsPerAcct; h++ {
				blk := &nom.AccountBlock{
					Version:              1,
					ChainIdentifier:      env.params.ChainIdentifier(),
					BlockType:            nom.BlockTypeUserSend,
					PreviousHash:         prev.Hash,
					Height:               prev.Height + 1,
					MomentumAcknowledged: ma,
					Address:              k.addr,
					ToAddress:            recipient.addr,
					Amount:               common.FromUint64(1),
					TokenStandard:        types.ZnnTokenStandard,
					FusedPlasma:          pow.AccountBlockBasePlasma,
					PublicKey:            append([]byte(nil), k.pub...),
				}
				blk.Hash = blk.ComputeHash()
				blk.Signature = ed25519.Sign(k.priv, blk.Hash[:])
				prev = blk.Identifier()

				rpcObj := map[string]any{
					"version":              blk.Version,
					"chainIdentifier":      blk.ChainIdentifier,
					"blockType":            blk.BlockType,
					"hash":                 blk.Hash.String(),
					"previousHash":         blk.PreviousHash.String(),
					"height":               blk.Height,
					"momentumAcknowledged": map[string]any{"hash": blk.MomentumAcknowledged.Hash.String(), "height": blk.MomentumAcknowledged.Height},
					"address":              blk.Address.String(),
					"toAddress":            blk.ToAddress.String(),
					"amount":               blk.Amount.String(),
					"tokenStandard":        blk.TokenStandard.String(),
					"fromBlockHash":        blk.FromBlockHash.String(),
					"descendantBlocks":     []any{},
					"data":                 base64.StdEncoding.EncodeToString(blk.Data),
					"fusedPlasma":          blk.FusedPlasma,
					"difficulty":           blk.Difficulty,
					"nonce":                blk.Nonce.String(),
					"publicKey":            base64.StdEncoding.EncodeToString(blk.PublicKey),
					"signature":            base64.StdEncoding.EncodeToString(blk.Signature),
				}
				frame, err := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"method":  "ledger.publishRawTransaction",
					"params":  []any{rpcObj},
				})
				if err != nil {
					t.Fatalf("marshal tx rpc: %v", err)
				}
				payloads = append(payloads, string(frame))
				reqID++
			}
		}
		for r := 0; r < readsPerConn; r++ {
			method := "embedded.plasma.getVariables"
			if r%2 == 1 {
				method = "ledger.getFrontierMomentum"
			}
			frame := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":[]}`, reqID, method)
			payloads = append(payloads, frame)
			reqID++
		}
		connPayloads[c] = payloads
	}

	cfg := rpc.DefaultConfig()
	cfg.EnableHTTP = false
	cfg.EnableWS = true
	cfg.WSHost = "127.0.0.1"
	cfg.WSPort = 0
	// Also test with MaxWSConnectionsPerIP = 16 to verify 16 conns from 1 IP succeed cleanly.
	cfg.MaxWSConnectionsPerIP = numConns

	srv := rpc.NewServer(cfg, env.backend)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("rpc.Server.Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	wsAddr := srv.WSServer().Addr()
	clients := make([]*testWSClient, numConns)
	for i := 0; i < numConns; i++ {
		c, status, err := dialTestWS(wsAddr, "http://localhost")
		if err != nil || status != 101 {
			t.Fatalf("dialTestWS[%d]: status=%d err=%v", i, status, err)
		}
		clients[i] = c
	}
	defer func() {
		for _, c := range clients {
			c.close()
		}
	}()

	var okCalls atomic.Int64
	var errCalls atomic.Int64
	start := time.Now()
	var wg sync.WaitGroup
	errMsgs := make(chan string, numConns*4)

	for i := 0; i < numConns; i++ {
		wg.Add(1)
		go func(connIdx int) {
			defer wg.Done()
			cli := clients[connIdx]
			payloads := connPayloads[connIdx]
			// Send sequentially per account chain (pipelining would reorder heights
			// of the same account), while all 16 connections run concurrently!
			for j, p := range payloads {
				if err := cli.writeMaskedFrame(0x1, true, []byte(p)); err != nil {
					errMsgs <- fmt.Sprintf("conn %d write %d: %v", connIdx, j, err)
					return
				}
				op, raw, err := cli.readServerFrame(10 * time.Second)
				if err != nil {
					errMsgs <- fmt.Sprintf("conn %d read %d: %v", connIdx, j, err)
					return
				}
				if op != 0x1 {
					errMsgs <- fmt.Sprintf("conn %d op %d != text", connIdx, op)
					return
				}
				var resp struct {
					Error *struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if err := json.Unmarshal(raw, &resp); err != nil {
					errMsgs <- fmt.Sprintf("conn %d unmarshal %d: %v", connIdx, j, err)
					return
				}
				if resp.Error != nil {
					errCalls.Add(1)
					errMsgs <- fmt.Sprintf("conn %d call %d RPC error %d: %s", connIdx, j, resp.Error.Code, resp.Error.Message)
					return
				}
				okCalls.Add(1)
			}
		}(i)
	}
	wg.Wait()
	elapsed := time.Since(start)
	close(errMsgs)

	for msg := range errMsgs {
		t.Errorf("%s", msg)
	}
	wantTotal := int64(numConns * (acctsPerConn*txsPerAcct + readsPerConn))
	if okCalls.Load() != wantTotal || errCalls.Load() != 0 {
		t.Fatalf("ok=%d err=%d want ok=%d err=0", okCalls.Load(), errCalls.Load(), wantTotal)
	}
	if got := env.ap.UncommittedBlockCount(); got != numConns*acctsPerConn*txsPerAcct {
		t.Fatalf("AccountPool uncommitted = %d, want %d", got, numConns*acctsPerConn*txsPerAcct)
	}

	t.Logf("WS 16-conn ingestion: %d calls (%d publishRawTransaction + %d reads) in %s = %.0f calls/s (0 drops, 0 errors)",
		wantTotal, numConns*acctsPerConn*txsPerAcct, numConns*readsPerConn, elapsed.Round(time.Millisecond),
		float64(wantTotal)/elapsed.Seconds())
}
