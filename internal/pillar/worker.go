package pillar

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

// PillarWorker timing constants (spec/08 §2.3, OWNERSHIP.tsv line 21).
const (
	// DeadlineMargin is the hard stop margin before a slot's EndTime (EndTime - 250ms).
	DeadlineMargin = 250 * time.Millisecond

	// DeadlineSupervisorInterval is the polling cadence of the deadline supervisor (100ms).
	DeadlineSupervisorInterval = 100 * time.Millisecond

	// BroadcastLatenessLimit is the maximum elapsed duration past slot StartTime
	// within which a newly built momentum may be committed locally and then
	// broadcast (StartTime + 3s). A momentum whose build finishes later is
	// dropped WITHOUT being inserted into the local chain, mirroring go-zenon
	// pillar/worker.go, which skips broadcaster.CreateMomentum (insert +
	// broadcast) entirely when Now() > StartTime + 3s.
	BroadcastLatenessLimit = 3 * time.Second

	// slotQueueCapacity bounds queued external slot notifications so stale slots
	// never accumulate unboundedly.
	slotQueueCapacity = 1
)

// ErrMomentumTooLate reports that a slot's candidate momentum was ready only
// after slot.StartTime + BroadcastLatenessLimit. The momentum is dropped
// without being committed locally or broadcast, so the producer never
// self-forks onto a block the network will not receive.
var ErrMomentumTooLate = errors.New("pillar: momentum ready after slot broadcast cutoff; dropped without commit")

// MomentumBroadcaster broadcasts newly produced DetailedMomentums to peers.
// *protocol.ProtocolManager satisfies this interface directly.
type MomentumBroadcaster interface {
	BroadcastMomentum(dm *nom.DetailedMomentum, propagate bool)
}

// TxBroadcaster optionally gossips locally generated AccountBlocks (auto-receives
// and coinbase Update() sends). *protocol.ProtocolManager satisfies this directly.
type TxBroadcaster interface {
	BroadcastTxs(blocks []*nom.AccountBlock)
}

// MomentumBuilder selects uncommitted transactions and builds a signed
// MomentumTransaction for a production slot. *ContentSelector satisfies this
// interface directly.
type MomentumBuilder interface {
	SelectAndBuildMomentum(ctx context.Context, req BuildRequest) (*BuildResult, error)
}

// SlotEvent describes an elected Pillar production slot window [StartTime, EndTime).
type SlotEvent struct {
	// Producer optionally identifies the expected elected producer address.
	// If non-zero and != ProducerKey.Address, ProduceSlot skips cleanly.
	Producer types.Address
	// StartTime is the exact on-grid slot start timestamp (stamped into Momentum.TimestampUnix).
	StartTime time.Time
	// EndTime is the slot end timestamp (hard cancel triggers at EndTime - 250ms).
	EndTime time.Time
}

// ProduceResult reports the outcome of one PillarWorker.ProduceSlot invocation.
type ProduceResult struct {
	Detailed      *nom.DetailedMomentum
	Selection     *SelectionResult
	AutoReceived  int
	UpdatesQueued int
	UpdateFixed   bool
	// Broadcasted reports that the committed momentum was handed to the
	// configured Broadcaster. It records a broadcast ATTEMPT, not delivery:
	// BroadcastMomentum is fire-and-forget and the protocol manager may have
	// zero eligible peers. It is false when no Broadcaster is configured or
	// when nothing was committed.
	Broadcasted   bool
	SkippedReason string
}

// WorkerConfig configures a PillarWorker (OWNERSHIP.tsv line 21).
type WorkerConfig struct {
	MomentumPool   *chain.MomentumPool
	AccountPool    *chain.AccountPool
	MomentumVM     *supervisor.MomentumVM
	Supervisor     *supervisor.Supervisor // optional; defaults to MomentumVM.Supervisor()
	ProducerKey    *wallet.KeyPair
	Params         *common.ProtocolParams
	EpochStats     engine.EpochStatsProvider
	StoreLoader    verifier.MomentumStoreLoader // optional; defaults to MomentumPool.GetMomentumStoreAt (#74)
	SealVerifier   engine.SealVerifier
	Broadcaster    MomentumBroadcaster
	TxBroadcaster  TxBroadcaster
	ReadyToProduce func() bool // e.g. (*protocol.Downloader).ReadyToProduce or (*protocol.ProtocolManager).ReadyToProduce
	Clock          common.Clock

	// Optional overrides; sane defaults constructed from MomentumPool/AccountPool/MomentumVM.
	Builder                MomentumBuilder
	AutoReceiver           *AutoReceiver
	ContractUpdater        *ContractUpdater
	MaxAutoReceivesPerSlot int
	DeadlineMargin         time.Duration // defaults to DeadlineMargin (250ms)
	SupervisorInterval     time.Duration // defaults to DeadlineSupervisorInterval (100ms)
	BroadcastLatenessLimit time.Duration // defaults to BroadcastLatenessLimit (3s); commit + broadcast cutoff

	// OnSlotComplete is optionally invoked after each background slot processed
	// by Start's slot loop (outside all internal locks).
	OnSlotComplete func(slot SlotEvent, res *ProduceResult, err error)

	// OnFatalError is optionally invoked (outside all internal locks) whenever
	// slot production encounters chain.ErrCanonicalStateUncertain or
	// chain.ErrUnknownActiveSpork.
	OnFatalError func(error)
}

// PillarWorker coordinates single-slot Pillar momentum production with:
//   - working sync.Mutex (L2): strictly 1 slot task at a time.
//   - 100ms deadline supervisor (owned by common.TaskGroup; zero detached goroutines)
//     enforcing hard context cancel at EndTime - 250ms.
//   - ReadyToProduce() sync/stall gating.
//   - AutoReceiver round-robin embedded receives + ContractUpdater Dynamic Plasma
//     coinbase Update() scheduling OUTSIDE L1.
//   - L1 MomentumPool.AcquireInsert() held ONLY while building and committing the
//     candidate momentum, and strictly RELEASED BEFORE deferred chain event
//     notifications and P2P BroadcastMomentum.
//   - StartTime + 3s lateness cutoff checked before contending for L1 and
//     again under L1 immediately BEFORE the local commit: a momentum ready
//     after StartTime + 3s (or at/after EndTime - 250ms) is dropped without
//     being committed; every committed momentum is then broadcast (go-zenon
//     "insert then broadcast" parity).
type PillarWorker struct {
	mp             *chain.MomentumPool
	ap             *chain.AccountPool
	producerKey    *wallet.KeyPair
	builder        MomentumBuilder
	autoReceiver   *AutoReceiver
	updater        *ContractUpdater
	broadcaster    MomentumBroadcaster
	readyToProduce func() bool
	clock          common.Clock
	onSlotComplete func(slot SlotEvent, res *ProduceResult, err error)
	onFatalError   func(error)

	maxAutoReceives        int
	deadlineMargin         time.Duration
	supervisorInterval     time.Duration
	broadcastLatenessLimit time.Duration

	// working serializes slot production tasks (1 slot at a time; lock rank L2 -> L1).
	working sync.Mutex

	// Lifecycle management via structured common.TaskGroup (zero detached goroutines).
	tgMu   sync.Mutex
	tg     *common.TaskGroup
	slotCh chan SlotEvent
}

// historicalStoreLoader returns explicit when set, otherwise mp's canonical
// historical MomentumStore loader (nil only when mp is nil). Delayed embedded
// ContractReceives execute at their MomentumAcknowledged snapshot, mirroring
// go-zenon's Supervisor.newEmbeddedBlockContext, and the VM fails closed when
// that snapshot cannot be loaded (issue #74 / LUP-225).
func historicalStoreLoader(mp *chain.MomentumPool, explicit verifier.MomentumStoreLoader) verifier.MomentumStoreLoader {
	if explicit != nil {
		return explicit
	}
	if mp == nil {
		return nil
	}
	return mp.GetMomentumStoreAt
}

// NewPillarWorker constructs a PillarWorker from cfg.
func NewPillarWorker(cfg WorkerConfig) (*PillarWorker, error) {
	if cfg.MomentumPool == nil {
		return nil, ErrNilMomentumPool
	}
	ap := cfg.AccountPool
	if ap == nil {
		ap = cfg.MomentumPool.AccountPool()
	}
	if ap == nil {
		return nil, ErrNilAccountPool
	}
	if cfg.ProducerKey == nil || len(cfg.ProducerKey.Public) != 32 || len(cfg.ProducerKey.Private) != 64 {
		return nil, ErrNilProducerKey
	}

	sup := cfg.Supervisor
	if sup == nil && cfg.MomentumVM != nil {
		sup = cfg.MomentumVM.Supervisor()
	}

	// Delayed embedded receives (and chained auto-receives) MUST execute against
	// their acknowledged momentum snapshot, as go-zenon does; the VM fails closed
	// without a loader, so production always wires the pool's historical loader.
	cfg.StoreLoader = historicalStoreLoader(cfg.MomentumPool, cfg.StoreLoader)

	params := cfg.Params
	if params == nil {
		if sup != nil {
			params = sup.Params()
		} else {
			params = common.AlphanetParams()
		}
	}

	builder := cfg.Builder
	if builder == nil {
		if cfg.MomentumVM == nil {
			return nil, ErrNilMomentumVM
		}
		builder = NewContentSelector(ContentSelectorConfig{
			MomentumPool: cfg.MomentumPool,
			AccountPool:  ap,
			MomentumVM:   cfg.MomentumVM,
			Params:       params,
			StoreLoader:  cfg.StoreLoader,
			SealVerifier: cfg.SealVerifier,
		})
	}

	var txBroadcasterFn func(block *nom.AccountBlock)
	if cfg.TxBroadcaster != nil {
		tb := cfg.TxBroadcaster
		txBroadcasterFn = func(block *nom.AccountBlock) {
			if block != nil {
				tb.BroadcastTxs([]*nom.AccountBlock{block})
			}
		}
	}

	autoRev := cfg.AutoReceiver
	if autoRev == nil && sup != nil {
		var err error
		autoRev, err = NewAutoReceiver(AutoReceiverConfig{
			MomentumPool: cfg.MomentumPool,
			AccountPool:  ap,
			Supervisor:   sup,
			EpochStats:   cfg.EpochStats,
			StoreLoader:  cfg.StoreLoader,
			OnGenerated:  txBroadcasterFn,
		})
		if err != nil {
			return nil, err
		}
	}

	updater := cfg.ContractUpdater
	if updater == nil && sup != nil {
		var err error
		updater, err = NewContractUpdater(ContractUpdaterConfig{
			MomentumPool: cfg.MomentumPool,
			AccountPool:  ap,
			Supervisor:   sup,
			CoinbaseKey:  cfg.ProducerKey,
			Params:       params,
			StoreLoader:  cfg.StoreLoader,
			OnGenerated:  txBroadcasterFn,
		})
		if err != nil {
			return nil, err
		}
	}

	clk := cfg.Clock
	if clk == nil {
		clk = common.RealClock{}
	}
	margin := cfg.DeadlineMargin
	if margin <= 0 {
		margin = DeadlineMargin
	}
	supInterval := cfg.SupervisorInterval
	if supInterval <= 0 {
		supInterval = DeadlineSupervisorInterval
	}
	latenessLimit := cfg.BroadcastLatenessLimit
	if latenessLimit <= 0 {
		latenessLimit = BroadcastLatenessLimit
	}
	maxAuto := cfg.MaxAutoReceivesPerSlot
	if maxAuto <= 0 {
		maxAuto = DefaultMaxAutoReceivesPerPass
	}

	return &PillarWorker{
		mp:                     cfg.MomentumPool,
		ap:                     ap,
		producerKey:            cfg.ProducerKey,
		builder:                builder,
		autoReceiver:           autoRev,
		updater:                updater,
		broadcaster:            cfg.Broadcaster,
		readyToProduce:         cfg.ReadyToProduce,
		clock:                  clk,
		onSlotComplete:         cfg.OnSlotComplete,
		onFatalError:           cfg.OnFatalError,
		maxAutoReceives:        maxAuto,
		deadlineMargin:         margin,
		supervisorInterval:     supInterval,
		broadcastLatenessLimit: latenessLimit,
		slotCh:                 make(chan SlotEvent, slotQueueCapacity),
	}, nil
}

// ProducerAddress returns the Zenon address of this worker's producer keypair.
func (w *PillarWorker) ProducerAddress() types.Address {
	return w.producerKey.Address
}

// Start launches the worker's structured TaskGroup slot loop consuming events
// submitted via SubmitSlot (or an optional external slots channel). Idempotent.
func (w *PillarWorker) Start(ctx context.Context, externalSlots <-chan SlotEvent) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	w.tgMu.Lock()
	defer w.tgMu.Unlock()
	if w.tg != nil {
		return nil
	}

	tg := common.NewTaskGroup(ctx)
	tg.Go(func(loopCtx context.Context) {
		for {
			select {
			case <-loopCtx.Done():
				return
			case slot := <-w.slotCh:
				res, err := w.ProduceSlot(loopCtx, slot)
				if w.onSlotComplete != nil {
					w.onSlotComplete(slot, res, err)
				}
			case slot, ok := <-externalSlots:
				if !ok {
					externalSlots = nil
					continue
				}
				res, err := w.ProduceSlot(loopCtx, slot)
				if w.onSlotComplete != nil {
					w.onSlotComplete(slot, res, err)
				}
			}
		}
	})
	w.tg = tg
	return nil
}

// Stop cancels the worker's TaskGroup and blocks until all managed goroutines
// (including any active slot deadline supervisor) exit cleanly. Idempotent.
func (w *PillarWorker) Stop() {
	w.tgMu.Lock()
	tg := w.tg
	w.tg = nil
	w.tgMu.Unlock()

	if tg != nil {
		tg.Stop()
	}
}

// SubmitSlot enqueues slot for asynchronous execution by the started slot loop.
// Non-blocking: drops any stale unconsumed slot in favor of the latest slot.
func (w *PillarWorker) SubmitSlot(slot SlotEvent) bool {
	w.tgMu.Lock()
	running := w.tg != nil
	w.tgMu.Unlock()
	if !running {
		return false
	}

	select {
	case w.slotCh <- slot:
		return true
	default:
		// Replace any stale buffered slot with the freshest slot event.
		select {
		case <-w.slotCh:
		default:
		}
		select {
		case w.slotCh <- slot:
			return true
		default:
			return false
		}
	}
}

// ProduceSlot executes one full Pillar production slot under w.working (L2):
//  1. Verifies slot Producer match and ReadyToProduce() gate.
//  2. Starts the 100ms TaskGroup-owned deadline supervisor enforcing hard context
//     cancel at slot.EndTime - 250ms.
//  3. Runs AutoReceiver round-robin across all 12 embedded contracts and
//     ContractUpdater across [Pillar, Stake, Sentinel, Liquidity, Accelerator]
//     OUTSIDE L1.
//  4. Checks slot eligibility against clock.Now() BEFORE contending for L1,
//     then acquires L1 MomentumPool.AcquireInsert() ONLY while building the
//     candidate momentum, re-checking eligibility (after acquiring L1 and
//     again immediately before the commit), and committing via
//     AddMomentumTransactionDeferred. A slot that is no longer eligible -
//     now > slot.StartTime + 3s (ErrMomentumTooLate) or
//     now >= slot.EndTime - 250ms (context.DeadlineExceeded) - is dropped
//     WITHOUT committing.
//  5. Strictly RELEASES L1 BEFORE invoking DeferredChainEvents.Notify() and
//     BEFORE handing the momentum to Broadcaster.BroadcastMomentum. Every
//     committed momentum is broadcast (when a Broadcaster is configured), so
//     the local chain never holds an own momentum that peers were not sent.
func isFatalChainError(err error) bool {
	return errors.Is(err, chain.ErrCanonicalStateUncertain) || errors.Is(err, chain.ErrUnknownActiveSpork)
}

func (w *PillarWorker) ProduceSlot(parentCtx context.Context, slot SlotEvent) (res *ProduceResult, retErr error) {
	defer func() {
		if isFatalChainError(retErr) && w.onFatalError != nil {
			w.onFatalError(retErr)
		}
	}()
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if err := parentCtx.Err(); err != nil {
		return nil, err
	}

	// Fast-path checks before acquiring working mutex.
	if slot.Producer != types.ZeroAddress && slot.Producer != w.producerKey.Address {
		return &ProduceResult{SkippedReason: "not_producer"}, nil
	}
	if w.readyToProduce != nil && !w.readyToProduce() {
		return &ProduceResult{SkippedReason: "not_ready"}, ErrNotReadyToProduce
	}
	if slot.StartTime.IsZero() || slot.StartTime.Unix() <= 0 {
		return nil, ErrInvalidSlotTimestamp
	}

	// Hard deadline check before starting work (EndTime - 250ms).
	hasDeadline := !slot.EndTime.IsZero()
	var hardDeadline time.Time
	if hasDeadline {
		hardDeadline = slot.EndTime.Add(-w.deadlineMargin)
		if !w.clock.Now().Before(hardDeadline) {
			return nil, context.DeadlineExceeded
		}
	}

	// Serialize slot tasks: strictly 1 slot task at a time (L2).
	w.working.Lock()
	defer w.working.Unlock()

	if err := parentCtx.Err(); err != nil {
		return nil, err
	}
	if w.readyToProduce != nil && !w.readyToProduce() {
		return &ProduceResult{SkippedReason: "not_ready"}, ErrNotReadyToProduce
	}
	if hasDeadline && !w.clock.Now().Before(hardDeadline) {
		return nil, context.DeadlineExceeded
	}

	// Launch structured 100ms deadline supervisor owned by slotTG (zero detached goroutines).
	// Defer order (LIFO): slotCancel runs first to stop supervisor, then slotTG.Stop joins it.
	slotCtx, slotCancel := context.WithCancelCause(parentCtx)
	slotTG := common.NewTaskGroup(slotCtx)
	defer slotTG.Stop()
	defer slotCancel(nil)

	if hasDeadline {
		slotTG.Go(func(supCtx context.Context) {
			ticker := time.NewTicker(w.supervisorInterval)
			defer ticker.Stop()
			for {
				select {
				case <-supCtx.Done():
					return
				case <-ticker.C:
					if !w.clock.Now().Before(hardDeadline) {
						slotCancel(context.DeadlineExceeded)
						return
					}
				}
			}
		})
	}

	res = &ProduceResult{}

	// Phase A (OUTSIDE L1): Auto-receive pending embedded mailbox sends round-robin,
	// then schedule/replace due Dynamic Plasma coinbase Update() calls.
	if w.autoReceiver != nil {
		gen, err := w.autoReceiver.GenerateRoundRobin(slotCtx, w.maxAutoReceives)
		res.AutoReceived = len(gen)
		if err != nil {
			if isFatalChainError(err) {
				return res, err
			}
			if slotCtx.Err() != nil {
				return res, slotErr(slotCtx)
			}
		}
	}
	if slotCtx.Err() != nil {
		return res, slotErr(slotCtx)
	}

	if w.updater != nil {
		updRes, err := w.updater.Run(slotCtx)
		if updRes != nil {
			res.UpdatesQueued = len(updRes.Scheduled)
			res.UpdateFixed = updRes.Replaced != nil
		}
		if err != nil {
			if isFatalChainError(err) {
				return res, err
			}
			if slotCtx.Err() != nil {
				return res, slotErr(slotCtx)
			}
		}
	}
	if slotCtx.Err() != nil {
		return res, slotErr(slotCtx)
	}

	// Phase B (Acquires L1 MomentumPool.AcquireInsert() ONLY around candidate build + commit).
	tx, sel, deferredEv, err := w.buildAndCommitUnderL1(slotCtx, slot)
	if err != nil {
		if errors.Is(err, ErrMomentumTooLate) {
			res.SkippedReason = "too_late"
		}
		return res, err
	}
	res.Detailed = tx.Detailed
	res.Selection = sel

	// Phase C (STRICTLY OUTSIDE L1!): Deliver deferred chain events, then
	// broadcast. The StartTime + 3s lateness cutoff was already enforced under
	// L1 immediately before the commit; re-gating the broadcast here would let a
	// committed momentum go unbroadcast and self-fork this node (LUP-181).
	deferredEv.Notify()

	if w.broadcaster != nil {
		w.broadcaster.BroadcastMomentum(tx.Detailed, true)
		// A broadcast attempt: the protocol manager may have no eligible peers.
		res.Broadcasted = true
	}

	return res, nil
}

// slotLateErr reports whether, at the current clock reading, it is too late to
// commit slot's momentum: context.DeadlineExceeded at/after EndTime - 250ms
// (when EndTime is set), or ErrMomentumTooLate after StartTime + 3s. The 3s
// bound matches go-zenon pillar/worker.go (Now().After(StartTime + 3s) means
// too late; the exact boundary is still on time).
func (w *PillarWorker) slotLateErr(slot SlotEvent) error {
	now := w.clock.Now()
	if !slot.EndTime.IsZero() && !now.Before(slot.EndTime.Add(-w.deadlineMargin)) {
		return context.DeadlineExceeded
	}
	if cutoff := slot.StartTime.Add(w.broadcastLatenessLimit); now.After(cutoff) {
		return fmt.Errorf("%w: now=%s cutoff=%s", ErrMomentumTooLate,
			now.UTC().Format(time.RFC3339Nano), cutoff.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

// buildAndCommitUnderL1 acquires L1 MomentumPool.AcquireInsert(), constructs and
// commits the candidate momentum transaction via AddMomentumTransactionDeferred,
// and ALWAYS releases L1 before returning.
//
// Slot eligibility (slotLateErr) is checked against clock.Now() - not only via
// slotCtx, whose cancellation lags by up to one supervisor tick and which does
// not track the StartTime + 3s cutoff at all - at three points:
//   - BEFORE AcquireInsert(), so an already-late slot never waits behind a
//     sync-pipeline chunk import holding L1 just to be rejected;
//   - right after acquiring L1, since waiting for L1 may itself cross the
//     cutoff, so a doomed build never holds L1;
//   - immediately before the commit, so a build that finishes late is dropped
//     without touching the local chain.
func (w *PillarWorker) buildAndCommitUnderL1(
	slotCtx context.Context,
	slot SlotEvent,
) (*chain.MomentumTransaction, *SelectionResult, *chain.DeferredChainEvents, error) {
	if slotCtx.Err() != nil {
		return nil, nil, nil, slotErr(slotCtx)
	}
	if err := w.slotLateErr(slot); err != nil {
		return nil, nil, nil, err
	}

	w.mp.AcquireInsert()
	defer w.mp.ReleaseInsert()

	if slotCtx.Err() != nil {
		return nil, nil, nil, slotErr(slotCtx)
	}
	if err := w.slotLateErr(slot); err != nil {
		return nil, nil, nil, err
	}

	buildRes, err := w.builder.SelectAndBuildMomentum(slotCtx, BuildRequest{
		SlotStartTime: slot.StartTime,
		ProducerKey:   w.producerKey,
		NowUnix:       uint64(w.clock.Now().Unix()),
	})
	if err != nil {
		if slotCtx.Err() != nil {
			return nil, nil, nil, slotErr(slotCtx)
		}
		return nil, nil, nil, err
	}
	if slotCtx.Err() != nil {
		return nil, nil, nil, slotErr(slotCtx)
	}
	// LUP-181: the build may have finished past the cutoff before the
	// supervisor tick fired (or past StartTime + 3s, which the supervisor
	// never enforces). Drop it here, still under L1, without committing.
	if err := w.slotLateErr(slot); err != nil {
		return nil, nil, nil, err
	}

	deferredEv, err := w.mp.AddMomentumTransactionDeferred(buildRes.Tx)
	if err != nil {
		return nil, nil, nil, err
	}
	return buildRes.Tx, buildRes.Selection, deferredEv, nil
}

func slotErr(ctx context.Context) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New("pillar: slot aborted")
}
