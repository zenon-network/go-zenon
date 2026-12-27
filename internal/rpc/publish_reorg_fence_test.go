package rpc_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// LUP-196 (#59): ledger.publishRawTransaction against the AccountPool momentum
// reorg admission fence, through the RPC dispatcher, on BOTH backend paths
// (fallback ApplyBlock + AccountPool, and SubmitTx -> ProtocolManager mempool).

type publishResult struct {
	result json.RawMessage
	err    *rpc.RPCError
	took   time.Duration
}

// publishAsync dispatches ledger.publishRawTransaction(blk) on its own
// goroutine (tracked by wg) without touching *testing.T.
func publishAsync(wg *sync.WaitGroup, d *rpc.Dispatcher, blk *nom.AccountBlock, params *common.ProtocolParams) <-chan publishResult {
	out := make(chan publishResult, 1)
	payload := rpc.ToRPCAccountBlock(blk, nil, params, false)
	wg.Add(1)
	go func() {
		defer wg.Done()
		start := time.Now()
		raw, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "ledger.publishRawTransaction",
			"params":  []any{payload},
		})
		if err != nil {
			out <- publishResult{err: &rpc.RPCError{Code: -1, Message: err.Error()}}
			return
		}
		resp, _ := d.HandlePayload(context.Background(), raw)
		var env struct {
			Result json.RawMessage `json:"result"`
			Error  *rpc.RPCError   `json:"error"`
		}
		if uErr := json.Unmarshal(resp, &env); uErr != nil {
			out <- publishResult{err: &rpc.RPCError{Code: -1, Message: fmt.Sprintf("unmarshal %s: %v", resp, uErr)}}
			return
		}
		out <- publishResult{result: env.Result, err: env.Error, took: time.Since(start)}
	}()
	return out
}

func awaitPublish(t *testing.T, name string, ch <-chan publishResult, d time.Duration) publishResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(d):
		t.Fatalf("%s did not return within %v", name, d)
		return publishResult{}
	}
}

func waitPublishParked(t *testing.T, ap *chain.AccountPool, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for ap.AdmissionsWaitingOnReorg() < want {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d publishes parked on the reorg fence (have %d)", want, ap.AdmissionsWaitingOnReorg())
		}
		time.Sleep(time.Millisecond)
	}
}

func uncommittedContains(ap *chain.AccountPool, blk *nom.AccountBlock) bool {
	for _, b := range ap.GetUncommittedAccountBlocksByAddress(blk.Address) {
		if b.Hash == blk.Hash {
			return true
		}
	}
	return false
}

// commitTokenMomentum commits momentum 2 issuing token zts with a balance for
// holder, returning the transaction so it can be re-committed after a rollback.
func commitTokenMomentum(t *testing.T, env *rpcTestEnv, zts types.ZenonTokenStandard, holder types.Address) *chain.MomentumTransaction {
	t.Helper()
	p := storage.NewPatch()
	tiRaw, err := token.ABI().PackVariable("tokenInfo",
		holder, "Fence", "FNC", "fence.test",
		common.FromUint64(1_000_000_000), common.FromUint64(10_000_000_000),
		uint8(8), true, true, true,
	)
	if err != nil {
		t.Fatalf("pack tokenInfo: %v", err)
	}
	tk := token.TokenInfoKey(zts)
	p.Put(contractStorageKey(types.TokenContract, tk[:]), tiRaw)
	balKey := make([]byte, 1+types.AddressSize+1+types.ZTSSize)
	balKey[0] = chain.PrefixMomentumAccountStore
	copy(balKey[1:], holder[:])
	balKey[1+types.AddressSize] = chain.PrefixAccountBalance
	copy(balKey[1+types.AddressSize+1:], zts[:])
	bal := common.FromUint64(1_000_000).ToBytes32()
	p.Put(balKey, bal[:])

	m2 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    env.genesis.Hash,
		Height:          2,
		TimestampUnix:   env.genesis.TimestampUnix + 10,
		ChangesHash:     p.PatchHash(),
		PublicKey:       append([]byte(nil), env.producer.pub...),
	}
	m2.Hash = m2.ComputeHash()
	m2.Signature = ed25519.Sign(env.producer.priv, m2.Hash[:])
	tx := &chain.MomentumTransaction{Detailed: &nom.DetailedMomentum{Momentum: m2}, Changes: p}
	if err := env.mp.AddMomentumTransaction(tx); err != nil {
		t.Fatalf("commit token momentum: %v", err)
	}
	return tx
}

// TestPublishRawTransactionReorgFenceRetriesStateDependentChecks rolls the
// chain back (inside an AccountPool reorg window) below the momentum that
// issued a token, then publishes a send of that token. Before LUP-196 the
// token lookup ran BEFORE the admission ticket and returned "data non
// existent" against the transient state; now every state-dependent check and
// the insertion run under one ticket, so the publish parks, re-runs after the
// canonical chain is restored, and succeeds — on both backend paths.
func TestPublishRawTransactionReorgFenceRetriesStateDependentChecks(t *testing.T) {
	for _, path := range []string{"fallback", "submit-tx"} {
		t.Run(path, func(t *testing.T) {
			alice, bob := makeKey(70), makeKey(71)
			env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
			defer env.close()

			zts := types.ZenonTokenStandard{0xfe, 0xce, 1, 2, 3, 4, 5, 6, 7, 8}
			m2tx := commitTokenMomentum(t, env, zts, alice.addr)

			backend := env.backend
			if path == "submit-tx" {
				pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
					MomentumPool: env.mp,
					NomStore:     env.nomStore,
					AccountPool:  env.ap,
					Supervisor:   env.sup,
					MomentumVM:   env.mvm,
					Params:       env.params,
					Clock:        env.clock,

					SealVerifier: nopSealVerifier{},
				})
				if err != nil {
					t.Fatalf("NewProtocolManager: %v", err)
				}
				backend.SubmitTx = pm.Mempool().DisseminateBlock
			}
			d := rpc.NewServer(rpc.DefaultConfig(), backend).Dispatcher()

			var wg sync.WaitGroup
			var snap *chain.AccountPoolSnapshot
			defer func() {
				if snap != nil {
					env.ap.EndReorgWindow(snap)
				}
				wg.Wait()
			}()

			// Transient reorg state: window open, chain rolled back below m2.
			snap = env.ap.BeginReorgWindow()
			if _, err := env.mp.RollbackToDeferred(1); err != nil {
				t.Fatalf("RollbackToDeferred(1): %v", err)
			}

			send := signUserBlock(t, alice, &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      env.params.ChainIdentifier(),
				BlockType:            nom.BlockTypeUserSend,
				Height:               1,
				MomentumAcknowledged: m2tx.Detailed.Momentum.Identifier(),
				Address:              alice.addr,
				ToAddress:            bob.addr,
				Amount:               common.FromUint64(10),
				TokenStandard:        zts,
				FusedPlasma:          21_000,
			})
			res := publishAsync(&wg, d, send, env.params)
			// The publish must park on the window BEFORE any chain read.
			deadline := time.Now().Add(10 * time.Second)
			for env.ap.AdmissionsWaitingOnReorg() < 1 {
				select {
				case r := <-res:
					t.Fatalf("publish returned inside the reorg window (read transient state?): result=%s err=%v", r.result, r.err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatalf("publish never parked on the reorg window")
				}
				time.Sleep(time.Millisecond)
			}

			// Canonical restore, then the window closes (failed reorg).
			if _, err := env.mp.AddMomentumTransactionDeferred(m2tx); err != nil {
				t.Fatalf("re-commit m2: %v", err)
			}
			env.ap.EndReorgWindow(snap)
			snap = nil

			r := awaitPublish(t, "publish", res, 10*time.Second)
			if r.err != nil || string(r.result) != "null" {
				if r.err != nil && r.err.Message == vmerr.ErrDataNonExistent.Error() {
					t.Fatalf("token lookup observed the transient rolled-back state: %v", r.err)
				}
				t.Fatalf("publish after restore = (%s, %v), want null", r.result, r.err)
			}
			if !uncommittedContains(env.ap, send) {
				t.Fatalf("published block missing from AccountPool")
			}

			// A token that is unknown on the SETTLED chain is still refused
			// with the canonical precedence error.
			unknown := signUserBlock(t, bob, &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      env.params.ChainIdentifier(),
				BlockType:            nom.BlockTypeUserSend,
				Height:               1,
				MomentumAcknowledged: m2tx.Detailed.Momentum.Identifier(),
				Address:              bob.addr,
				ToAddress:            alice.addr,
				Amount:               common.FromUint64(1),
				TokenStandard:        types.ZenonTokenStandard{9, 9, 9, 9, 9, 9, 9, 9, 9, 9},
				FusedPlasma:          21_000,
			})
			r = awaitPublish(t, "unknown-token publish", publishAsync(&wg, d, unknown, env.params), 10*time.Second)
			if r.err == nil || r.err.Code != rpc.ErrCodeDefault || r.err.Message != vmerr.ErrDataNonExistent.Error() {
				t.Fatalf("unknown-token publish = (%s, %v), want -32000 %q", r.result, r.err, vmerr.ErrDataNonExistent.Error())
			}
		})
	}
}

// TestPublishRawTransactionReorgFenceBoundedWaitAndParkSlots checks that a
// stalled reorg can neither hold a publish past its single end-to-end budget
// (well below the HTTP write deadline) nor park more than MaxParkedPublishes
// publishes at once: excess publishes fail fast with the retryable -32000.
func TestPublishRawTransactionReorgFenceBoundedWaitAndParkSlots(t *testing.T) {
	keys := []testKey{makeKey(72), makeKey(73), makeKey(74), makeKey(75)}
	env := newRPCTestEnv(t, keys, nil)
	defer env.close()

	const budget = 1500 * time.Millisecond
	cfg := rpc.DefaultConfig()
	cfg.PublishReorgWaitBudget = budget
	cfg.MaxParkedPublishes = 2
	d := rpc.NewServer(cfg, env.backend).Dispatcher()

	send := func(k testKey, to types.Address) *nom.AccountBlock {
		return signUserBlock(t, k, &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      env.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeUserSend,
			Height:               1,
			MomentumAcknowledged: env.genesis.Identifier(),
			Address:              k.addr,
			ToAddress:            to,
			Amount:               common.FromUint64(1),
			TokenStandard:        types.ZnnTokenStandard,
			FusedPlasma:          21_000,
		})
	}

	var wg sync.WaitGroup
	snap := env.ap.BeginReorgWindow() // a reorg that stalls past every budget
	defer func() {
		if snap != nil {
			env.ap.EndReorgWindow(snap)
		}
		wg.Wait()
	}()

	parked1 := publishAsync(&wg, d, send(keys[0], keys[3].addr), env.params)
	parked2 := publishAsync(&wg, d, send(keys[1], keys[3].addr), env.params)
	waitPublishParked(t, env.ap, 2)

	isRetryable := func(name string, r publishResult) {
		t.Helper()
		if r.err == nil || r.err.Code != rpc.ErrCodeDefault || !strings.Contains(r.err.Message, chain.ErrAccountPoolReorgInProgress.Error()) {
			t.Fatalf("%s = (%s, %v), want retryable -32000 %q", name, r.result, r.err, chain.ErrAccountPoolReorgInProgress.Error())
		}
	}

	// Over the park cap: fails fast without parking.
	over := awaitPublish(t, "over-cap publish", publishAsync(&wg, d, send(keys[2], keys[3].addr), env.params), 5*time.Second)
	isRetryable("over-cap publish", over)
	if over.took >= budget/2 {
		t.Fatalf("over-cap publish took %v; it must fail fast instead of parking", over.took)
	}
	if n := env.ap.AdmissionsWaitingOnReorg(); n != 2 {
		t.Fatalf("parked publishes = %d, want 2 (cap)", n)
	}

	// Parked publishes give up at the configured end-to-end budget.
	for name, ch := range map[string]<-chan publishResult{"parked publish 1": parked1, "parked publish 2": parked2} {
		r := awaitPublish(t, name, ch, rpc.HTTPWriteTimeout)
		isRetryable(name, r)
		if r.took < budget-200*time.Millisecond || r.took >= rpc.DefaultPublishReorgWaitBudget+budget {
			t.Fatalf("%s returned after %v, want ~%v budget", name, r.took, budget)
		}
	}
	if n := env.ap.AdmissionsWaitingOnReorg(); n != 0 {
		t.Fatalf("parked publishes after budget = %d, want 0", n)
	}

	// Once the window closes, publishing works again (park slots released).
	env.ap.EndReorgWindow(snap)
	snap = nil
	ok := send(keys[0], keys[3].addr)
	r := awaitPublish(t, "publish after window", publishAsync(&wg, d, ok, env.params), 10*time.Second)
	if r.err != nil || string(r.result) != "null" || !uncommittedContains(env.ap, ok) {
		t.Fatalf("publish after window = (%s, %v), want null and admitted", r.result, r.err)
	}
	if rpc.DefaultPublishReorgWaitBudget >= rpc.HTTPWriteTimeout {
		t.Fatalf("default publish budget %v must stay below the HTTP write timeout %v", rpc.DefaultPublishReorgWaitBudget, rpc.HTTPWriteTimeout)
	}
}

// TestPublishRawTransactionSubmitTxJoinsEnclosingTicket opens a reorg window
// AFTER publishRawTransaction's state-dependent checks but BEFORE the node
// mempool (SubmitTx -> ProtocolManager.AdmitAccountBlock) inserts. The mempool
// admission joins the publish's ticket, so its insert is refused and the WHOLE
// publish (checks + submit) re-runs once the window ends and succeeds exactly
// once — rather than the mempool inserting under a ticket of its own and the
// publish then reporting a spurious "already in pool" error on re-run.
func TestPublishRawTransactionSubmitTxJoinsEnclosingTicket(t *testing.T) {
	alice, bob := makeKey(76), makeKey(77)
	env := newRPCTestEnv(t, []testKey{alice, bob}, nil)
	defer env.close()

	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		AccountPool:  env.ap,
		Supervisor:   env.sup,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewProtocolManager: %v", err)
	}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		submits int
		ender   = make(chan error, 1)
	)
	backend := env.backend
	backend.SubmitTx = func(ctx context.Context, blk *nom.AccountBlock) error {
		mu.Lock()
		submits++
		first := submits == 1
		mu.Unlock()
		if first {
			// A reorg window opens between the publish checks and the insert;
			// it ends once the re-run publish is parked on it.
			snap := env.ap.BeginReorgWindow()
			wg.Add(1)
			go func() {
				defer wg.Done()
				deadline := time.Now().Add(10 * time.Second)
				for env.ap.AdmissionsWaitingOnReorg() < 1 && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				parked := env.ap.AdmissionsWaitingOnReorg()
				env.ap.EndReorgWindow(snap)
				if parked < 1 {
					ender <- fmt.Errorf("re-run publish never parked on the window")
					return
				}
				ender <- nil
			}()
		}
		return pm.Mempool().DisseminateBlock(ctx, blk)
	}
	d := rpc.NewServer(rpc.DefaultConfig(), backend).Dispatcher()
	defer wg.Wait()

	send := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(5),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
	r := awaitPublish(t, "publish", publishAsync(&wg, d, send, env.params), 20*time.Second)
	select {
	case err := <-ender:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("window-ending goroutine never finished")
	}
	if r.err != nil || string(r.result) != "null" {
		t.Fatalf("publish = (%s, %v), want null", r.result, r.err)
	}
	mu.Lock()
	n := submits
	mu.Unlock()
	if n != 2 || !uncommittedContains(env.ap, send) {
		t.Fatalf("submits=%d inPool=%v, want the fenced first submit re-run once and admitted", n, uncommittedContains(env.ap, send))
	}
}

// nopSealVerifier is a test-only engine.SealVerifier that accepts any producer
// seal for synthetic fixtures not produced by an elected pillar, while still
// enforcing momentum hash and Ed25519 signature verification in MomentumVM.
type nopSealVerifier struct{}

func (nopSealVerifier) VerifySeal(_ *chain.MomentumStore, _ *nom.Momentum) error { return nil }
func (nopSealVerifier) MaxReorgDepth(frontier, finalized uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontier, finalized)
}
