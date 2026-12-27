package pillar

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
)

// LUP-196 (#59): PillarWorker Phase A admissions against the AccountPool
// momentum reorg admission fence.

// newPendingReceivesLedger commits embedded-contract sends so Plasma (x2),
// Pillar and Sentinel each have pending ContractReceives to auto-generate.
func newPendingReceivesLedger(t *testing.T) *testLedger {
	t.Helper()
	const genesisTs = uint64(1_700_000_000)
	tl := newTestLedger(t, nil, genesisTs)

	sender := testKeyPair(t, 0x44)
	qsrLarge, _ := common.FromUint64(500).Mul(tl.params.Config().OneCoin)
	tl.commitStatePatch(genesisTs+10, false, 0, 0, func(p *storage.Patch) {
		tl.putBalance(p, sender.Address, types.QsrTokenStandard, qsrLarge)
		tl.putFusedQsr(p, sender.Address, qsrLarge)
	})
	fuseData, err := plasma.ABI().PackMethod("Fuse", sender.Address)
	if err != nil {
		t.Fatalf("PackMethod Fuse: %v", err)
	}
	tenQsr, _ := common.FromUint64(10).Mul(tl.params.Config().OneCoin)
	depData := abi_common.PackDepositQsr()
	tl.signAndPoolUserSend(sender, types.PlasmaContract, types.QsrTokenStandard, tenQsr, fuseData, pow.EmbeddedSimplePlasma, types.ZeroHashHeight)
	tl.signAndPoolUserSend(sender, types.PlasmaContract, types.QsrTokenStandard, tenQsr, fuseData, pow.EmbeddedSimplePlasma, types.ZeroHashHeight)
	tl.signAndPoolUserSend(sender, types.PillarContract, types.QsrTokenStandard, tenQsr, depData, pow.EmbeddedSimplePlasma, types.ZeroHashHeight)
	tl.signAndPoolUserSend(sender, types.SentinelContract, types.QsrTokenStandard, tenQsr, depData, pow.EmbeddedSimplePlasma, types.ZeroHashHeight)

	cs := NewContentSelector(ContentSelectorConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		MomentumVM:   tl.mvm,
		Params:       tl.params,
	})
	tl.mp.AcquireInsert()
	bRes, err := cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
		SlotStartTime: time.Unix(int64(genesisTs+20), 0).UTC(),
		ProducerKey:   tl.producer,
		NowUnix:       genesisTs + 20,
	})
	if err != nil {
		tl.mp.ReleaseInsert()
		t.Fatalf("build momentum with contract sends: %v", err)
	}
	ev, err := tl.mp.AddMomentumTransactionDeferred(bRes.Tx)
	tl.mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("commit momentum with contract sends: %v", err)
	}
	ev.Notify()
	return tl
}

// TestAutoReceiver_ReorgFenceReturnsPartialPassWithError: once the first
// receive of a pass is admitted, a reorg window opens. The pass must stop and
// return the receive generated so far together with the retryable fence
// error (or, once the fence is poisoned, the terminal error) instead of
// treating the remaining contracts as merely empty.
func TestAutoReceiver_ReorgFenceReturnsPartialPassWithError(t *testing.T) {
	t.Run("window-outlasts-wait", func(t *testing.T) {
		tl := newPendingReceivesLedger(t)
		var snap *chain.AccountPoolSnapshot
		ar, err := NewAutoReceiver(AutoReceiverConfig{
			MomentumPool: tl.mp,
			AccountPool:  tl.ap,
			Supervisor:   tl.sup,
			OnGenerated: func(*nom.AccountBlock) {
				if snap == nil {
					snap = tl.ap.BeginReorgWindow()
				}
			},
		})
		if err != nil {
			t.Fatalf("NewAutoReceiver: %v", err)
		}
		defer func() {
			if snap != nil {
				tl.ap.EndReorgWindow(snap)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		gen, err := ar.GenerateRoundRobin(ctx, 10)
		if !errors.Is(err, chain.ErrAccountPoolReorgInProgress) {
			t.Fatalf("GenerateRoundRobin err = %v, want ErrAccountPoolReorgInProgress", err)
		}
		if len(gen) != 1 || gen[0].Address != types.PlasmaContract {
			t.Fatalf("partial pass = %d blocks, want exactly the Plasma receive admitted before the window", len(gen))
		}
	})

	t.Run("fence-poisoned", func(t *testing.T) {
		tl := newPendingReceivesLedger(t)
		poisoned := false
		ar, err := NewAutoReceiver(AutoReceiverConfig{
			MomentumPool: tl.mp,
			AccountPool:  tl.ap,
			Supervisor:   tl.sup,
			OnGenerated: func(*nom.AccountBlock) {
				if !poisoned {
					poisoned = true
					tl.ap.FailReorgWindow(errors.Join(chain.ErrCanonicalStateUncertain, errors.New("injected restore failure")))
				}
			},
		})
		if err != nil {
			t.Fatalf("NewAutoReceiver: %v", err)
		}
		gen, err := ar.GenerateRoundRobin(context.Background(), 10)
		if !errors.Is(err, chain.ErrAccountPoolAdmissionHalted) || !isFatalChainError(err) {
			t.Fatalf("GenerateRoundRobin err = %v, want terminal halted (fatal) error", err)
		}
		if len(gen) != 1 {
			t.Fatalf("partial pass = %d blocks, want 1", len(gen))
		}
	})
}

// TestContractUpdater_ReorgWindowDuringRunIsNotReportedComplete: a reorg
// window that opens and closes after Run pinned its planning snapshot makes
// every skip / no-op verdict untrustworthy, so Run must return the retryable
// fence error instead of reporting a completed (no-op) run.
func TestContractUpdater_ReorgWindowDuringRunIsNotReportedComplete(t *testing.T) {
	cfg := common.AlphanetParams().Config()
	cfg.UpdateMinMomentumHeightDiff = 2
	params, err := common.NewProtocolParams(cfg)
	if err != nil {
		t.Fatalf("NewProtocolParams: %v", err)
	}
	const genesisTs = uint64(1_700_000_000)
	tl := newTestLedger(t, params, genesisTs)
	qsrMax, _ := common.FromUint64(5_000).Mul(params.Config().OneCoin)
	tl.commitStatePatch(genesisTs+10, false, 0, 0, func(p *storage.Patch) {
		tl.putFusedQsr(p, tl.producer.Address, qsrMax)
		tl.putActiveSpork(p, types.DynamicPlasmaSpork, "dynamic-plasma", 2)
		tl.putActiveSpork(p, types.AcceleratorSpork, "accelerator", 2)
	})
	tl.commitStatePatch(genesisTs+20, true, 1_500, 1_000, nil)

	cu, err := NewContractUpdater(ContractUpdaterConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		Supervisor:   tl.sup,
		CoinbaseKey:  tl.producer,
		Params:       params,
	})
	if err != nil {
		t.Fatalf("NewContractUpdater: %v", err)
	}
	run1, err := cu.Run(context.Background())
	if err != nil || len(run1.Scheduled) != 5 {
		t.Fatalf("Run 1: scheduled=%v err=%v, want 5 scheduled", run1, err)
	}

	// No-op run whose planning overlapped a (failed, restored) reorg window.
	cu.afterPlanSnapshot = func() {
		tl.ap.EndReorgWindow(tl.ap.BeginReorgWindow())
	}
	res, err := cu.Run(context.Background())
	if !errors.Is(err, chain.ErrAccountPoolReorgInProgress) {
		t.Fatalf("no-op Run overlapping a reorg window: err = %v, want ErrAccountPoolReorgInProgress", err)
	}
	if res != nil && (res.Replaced != nil || len(res.Scheduled) != 0) {
		t.Fatalf("overlapped no-op Run admitted blocks: %+v", res)
	}

	// Without an overlapping window the same run is a clean, completed no-op.
	cu.afterPlanSnapshot = nil
	res, err = cu.Run(context.Background())
	if err != nil || res.Replaced != nil || len(res.Scheduled) != 0 {
		t.Fatalf("settled no-op Run = %+v, %v; want completed no-op", res, err)
	}
}
