package pillar

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

// DefaultMaxAutoReceivesPerPass caps the number of embedded ContractReceive
// blocks generated per AutoReceiver pass when caller passes maxPerPass <= 0.
const DefaultMaxAutoReceivesPerPass = 80

// UpdatableContracts defines the exact canonical contract order scheduled by
// the Pillar ContractUpdater (spec/08 §2.3):
// Pillar -> Stake -> Sentinel -> Liquidity -> Accelerator.
var UpdatableContracts = [5]types.Address{
	types.PillarContract,
	types.StakeContract,
	types.SentinelContract,
	types.LiquidityContract,
	types.AcceleratorContract,
}

func isUpdatableContract(addr types.Address) bool {
	for _, c := range UpdatableContracts {
		if c == addr {
			return true
		}
	}
	return false
}

// -----------------------------------------------------------------------------
// Round-Robin Embedded Auto-Receive Generator
// -----------------------------------------------------------------------------

// AutoReceiverConfig configures an embedded-contract AutoReceiver.
type AutoReceiverConfig struct {
	MomentumPool *chain.MomentumPool
	AccountPool  *chain.AccountPool
	Supervisor   *supervisor.Supervisor
	EpochStats   engine.EpochStatsProvider
	StoreLoader  verifier.MomentumStoreLoader // optional; defaults to MomentumPool.GetMomentumStoreAt (#74)
	// OnGenerated is optionally called outside all internal locks whenever a new
	// ContractReceive block is inserted into AccountPool.
	OnGenerated func(block *nom.AccountBlock)
}

// AutoReceiver loops round-robin across all 12 embedded contract addresses
// (types.EmbeddedContractsList()), inspecting each contract's pending mailbox FIFO
// sequencer (SequencerFront) and invoking Supervisor.GenerateContractReceive
// (or chained GenerateEmbeddedReceive when uncommitted receives are already
// queued for that contract) to enqueue ready ContractReceive blocks into
// AccountPool (spec/08 §2.3).
type AutoReceiver struct {
	mp          *chain.MomentumPool
	ap          *chain.AccountPool
	sup         *supervisor.Supervisor
	epochStats  engine.EpochStatsProvider
	storeLoader verifier.MomentumStoreLoader
	onGenerated func(block *nom.AccountBlock)

	mu    sync.Mutex
	rrIdx int
}

// NewAutoReceiver constructs an AutoReceiver.
func NewAutoReceiver(cfg AutoReceiverConfig) (*AutoReceiver, error) {
	if cfg.MomentumPool == nil {
		return nil, ErrNilMomentumPool
	}
	if cfg.AccountPool == nil {
		return nil, ErrNilAccountPool
	}
	if cfg.Supervisor == nil {
		return nil, ErrNilSupervisor
	}
	return &AutoReceiver{
		mp:          cfg.MomentumPool,
		ap:          cfg.AccountPool,
		sup:         cfg.Supervisor,
		epochStats:  cfg.EpochStats,
		storeLoader: historicalStoreLoader(cfg.MomentumPool, cfg.StoreLoader),
		onGenerated: cfg.OnGenerated,
	}, nil
}

// NextContractIndex returns the next embedded contract index (0..len-1) in the
// round-robin rotation.
func (ar *AutoReceiver) NextContractIndex() int {
	ar.mu.Lock()
	idx := ar.rrIdx
	ar.mu.Unlock()
	return idx
}

// GenerateRoundRobin visits all 12 embedded contracts in fair round-robin order,
// generating at most 1 pending ContractReceive per visit before advancing the
// cursor to the next contract, until either ctx is cancelled, maxPerPass blocks
// have been generated, or a complete sweep of all 12 contracts produces zero
// new receives.
//
// If an admission cannot settle because of a momentum reorg window (fence wait
// budget or ctx exhausted: chain.ErrAccountPoolReorgInProgress) or admissions
// are halted after an unrecoverable reorg (chain.ErrAccountPoolAdmissionHalted),
// the pass stops and returns the receives generated so far together with that
// error instead of treating the contract as merely empty (LUP-196).
func (ar *AutoReceiver) GenerateRoundRobin(ctx context.Context, maxPerPass int) ([]*nom.AccountBlock, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxPerPass <= 0 {
		maxPerPass = DefaultMaxAutoReceivesPerPass
	}

	contracts := types.EmbeddedContractsList()
	totalContracts := len(contracts)
	var generated []*nom.AccountBlock
	consecutiveEmpty := 0

	for len(generated) < maxPerPass && consecutiveEmpty < totalContracts {
		if err := ctx.Err(); err != nil {
			return generated, err
		}

		ar.mu.Lock()
		idx := ar.rrIdx
		ar.rrIdx = (ar.rrIdx + 1) % totalContracts
		ar.mu.Unlock()

		contractAddr := contracts[idx]
		blk, inserted, err := ar.generateNextForContract(ctx, contractAddr)
		if err != nil {
			if errors.Is(err, chain.ErrAccountPoolReorgInProgress) || errors.Is(err, chain.ErrAccountPoolAdmissionHalted) {
				// The fence, not the contract, blocked this admission: report
				// the partial pass and the (retryable or terminal) verdict.
				return generated, err
			}
			// Skip stalled/failing contract for this visit and continue fair rotation.
			consecutiveEmpty++
			continue
		}
		if !inserted || blk == nil {
			consecutiveEmpty++
			continue
		}

		consecutiveEmpty = 0
		generated = append(generated, blk)
		if ar.onGenerated != nil {
			ar.onGenerated(blk.Copy())
		}
	}

	return generated, nil
}

// generateNextForContract generates and admits the next FIFO ContractReceive
// for contractAddr inside AccountPool.AdmitAccountBlockTransaction, so the
// receive is never generated from transient momentum-reorg state nor reported
// generated and then discarded by a failed reorg restore (LUP-196).
func (ar *AutoReceiver) generateNextForContract(ctx context.Context, contractAddr types.Address) (*nom.AccountBlock, bool, error) {
	var generated *nom.AccountBlock
	err := ar.ap.AdmitAccountBlockTransaction(ctx, func(admit chain.AdmitFunc) error {
		blk, err := ar.generateNextForContractFenced(contractAddr, admit)
		generated = blk
		return err
	})
	if err != nil || generated == nil {
		return nil, false, err
	}
	return generated, true, nil
}

func (ar *AutoReceiver) generateNextForContractFenced(contractAddr types.Address, admit chain.AdmitFunc) (*nom.AccountBlock, error) {
	frontierStore, releaseFrontier := ar.mp.GetFrontierMomentumStore()
	if frontierStore == nil {
		return nil, chain.ErrMomentumPoolClosed
	}
	defer releaseFrontier()

	frontierMom, err := frontierStore.FrontierHeader()
	if err != nil || frontierMom == nil {
		return nil, err
	}

	acctStore, releaseAS := ar.ap.GetFrontierAccountStore(contractAddr)
	if acctStore == nil {
		releaseAS()
		return nil, nil
	}
	defer releaseAS()

	cursor, err := acctStore.SequencerCursor()
	if err != nil {
		return nil, err
	}
	frontHdr, err := frontierStore.GetAccountMailbox(contractAddr).SequencerFront(cursor)
	if err != nil || frontHdr == nil {
		return nil, err
	}

	acctFrontier, err := acctStore.Identifier()
	if err != nil {
		return nil, err
	}
	committedFrontier, err := frontierStore.GetAccountStore(contractAddr).Identifier()
	if err != nil {
		return nil, err
	}

	var tx *chain.AccountBlockTransaction
	var fatalErr error

	if acctFrontier == committedFrontier {
		vctx := verifier.NewStoreContext(frontierStore, ar.mp, ar.ap, ar.sup.Params())
		if ar.storeLoader != nil {
			vctx = vctx.WithMomentumStoreLoader(ar.storeLoader)
		}
		tx, _, fatalErr = ar.sup.GenerateContractReceive(vctx, contractAddr, frontHdr.Hash, types.ZeroHashHeight, ar.storeLoader)
	} else {
		// Contract already has uncommitted ContractReceive(s) in AccountPool:
		// chain the next FIFO receive directly on top of acctStore's uncommitted state.
		vmCtx := supervisor.NewAccountVmContext(supervisor.AccountVmContextConfig{
			Address:          contractAddr,
			BaseAccountStore: acctStore,
			MomentumStore:    frontierStore,
			Params:           ar.sup.Params(),
			EpochStats:       ar.epochStats,
			ChainCache:       ar.mp.ChainCache(),
			StoreLoader:      ar.storeLoader,
		})
		defer vmCtx.Release()
		tx, fatalErr = ar.generateChainedSafe(vmCtx, frontHdr.Hash)
	}
	if fatalErr != nil || tx == nil || tx.Block == nil {
		return nil, fatalErr
	}

	isDP := frontierMom.Height > 1 && frontierStore.IsSporkActive(types.Hash(ar.sup.Params().Config().DynamicPlasmaSporkID))
	pF, pW := pow.ActivePrices(frontierMom.Version, frontierMom.NextFusionPrice, frontierMom.NextWorkPrice)

	if err := admit(tx, isDP, pF, pW); err != nil {
		if errors.Is(err, chain.ErrBlockAlreadyInPool) {
			return nil, nil
		}
		return nil, err
	}
	return tx.Block, nil
}

func (ar *AutoReceiver) generateChainedSafe(
	vmCtx *supervisor.AccountVmContext,
	fromBlockHash types.Hash,
) (tx *chain.AccountBlockTransaction, fatalErr error) {
	defer func() {
		if r := recover(); r != nil {
			tx = nil
			fatalErr = fmt.Errorf("%w: %v", vmerr.ErrVmRunPanic, r)
		}
	}()
	genTx, _, fErr := ar.sup.VM().GenerateEmbeddedReceive(vmCtx, fromBlockHash, types.ZeroHashHeight)
	return genTx, fErr
}

// -----------------------------------------------------------------------------
// Dynamic Plasma Contract Auto-Updater
// -----------------------------------------------------------------------------

// ComputeUpdatePlasma computes the minimum Dynamic Plasma floor and target
// desired fusion plasma for a coinbase Update() send block (spec/08 §2.3):
//   - Pre-DP:  floor = basePlasma; desired = min(basePlasma, availableFusion, maxBlock).
//   - Post-DP: floor = ceil(basePlasma * nextFusionPrice / 1000);
//     desired = min(2 * floor, availableFusion, maxBlock).
func ComputeUpdatePlasma(basePlasma, nextFusionPrice, availableFusion uint64, isDP bool) (floor uint64, desired uint64) {
	maxBlock := pow.MaxPlasmaForAccountBlock(isDP)
	capLimit := maxBlock
	if availableFusion < capLimit {
		capLimit = availableFusion
	}

	if !isDP {
		floor = basePlasma
		desired = basePlasma
		if desired > capLimit {
			desired = capLimit
		}
		return floor, desired
	}

	if nextFusionPrice < pow.MinResourcePrice {
		nextFusionPrice = pow.MinResourcePrice
	}

	// Exact ceiling division floor = ceil(basePlasma * nextFusionPrice / 1000) in Uint256.
	prod, _ := common.FromUint64(basePlasma).Mul(common.FromUint64(nextFusionPrice))
	num, _ := prod.Add(common.FromUint64(pow.PriceScaleFactor - 1))
	q, _, _ := num.DivMod(common.FromUint64(pow.PriceScaleFactor))
	if v, ok := q.Uint64(); ok {
		floor = v
	} else {
		floor = math.MaxUint64
	}

	if floor > math.MaxUint64/2 {
		desired = math.MaxUint64
	} else {
		desired = 2 * floor
	}
	if desired > capLimit {
		desired = capLimit
	}
	return floor, desired
}

// ContractUpdaterConfig configures a Dynamic Plasma ContractUpdater.
type ContractUpdaterConfig struct {
	MomentumPool *chain.MomentumPool
	AccountPool  *chain.AccountPool
	Supervisor   *supervisor.Supervisor
	CoinbaseKey  *wallet.KeyPair
	Params       *common.ProtocolParams
	StoreLoader  verifier.MomentumStoreLoader // optional; defaults to MomentumPool.GetMomentumStoreAt (#74)
	// OnGenerated is optionally called outside all locks when an Update() send
	// block is inserted into or replaces an underpriced block in AccountPool.
	OnGenerated func(block *nom.AccountBlock)
}

// UpdateRunResult summarizes one ContractUpdater.Run execution.
type UpdateRunResult struct {
	Replaced  *nom.AccountBlock   // non-nil if the lowest underpriced coinbase Update() was replaced
	Scheduled []*nom.AccountBlock // newly scheduled Update() send blocks in UpdatableContracts order
}

// ContractUpdater schedules coinbase Update() calls across UpdatableContracts
// in exact spec order [Pillar, Stake, Sentinel, Liquidity, Accelerator], using
// Dynamic Plasma 2x headroom (floor = ceil(base * NextFusionPrice / 1000),
// desired = min(2 * floor, available, maxBlock)) and replacing the lowest
// underpriced uncommitted coinbase Update() block when prices rise (spec/08 §2.3).
type ContractUpdater struct {
	mp          *chain.MomentumPool
	ap          *chain.AccountPool
	sup         *supervisor.Supervisor
	coinbase    *wallet.KeyPair
	params      *common.ProtocolParams
	storeLoader verifier.MomentumStoreLoader
	onGenerated func(block *nom.AccountBlock)

	// afterPlanSnapshot is a test seam invoked right after Run pins its
	// planning frontier snapshot (nil in production).
	afterPlanSnapshot func()
}

// NewContractUpdater constructs a ContractUpdater.
func NewContractUpdater(cfg ContractUpdaterConfig) (*ContractUpdater, error) {
	if cfg.MomentumPool == nil {
		return nil, ErrNilMomentumPool
	}
	if cfg.AccountPool == nil {
		return nil, ErrNilAccountPool
	}
	if cfg.Supervisor == nil {
		return nil, ErrNilSupervisor
	}
	if cfg.CoinbaseKey == nil || len(cfg.CoinbaseKey.Public) != 32 || len(cfg.CoinbaseKey.Private) != 64 {
		return nil, ErrNilProducerKey
	}
	params := cfg.Params
	if params == nil {
		params = cfg.Supervisor.Params()
	}
	return &ContractUpdater{
		mp:          cfg.MomentumPool,
		ap:          cfg.AccountPool,
		sup:         cfg.Supervisor,
		coinbase:    cfg.CoinbaseKey,
		params:      params,
		storeLoader: historicalStoreLoader(cfg.MomentumPool, cfg.StoreLoader),
		onGenerated: cfg.OnGenerated,
	}, nil
}

// Run checks for underpriced uncommitted coinbase Update() blocks (replacing the
// lowest-height underpriced one when DynamicPlasmaSpork is active) and then
// schedules due Update() calls in exact UpdatableContracts order.
//
// The whole run is fenced by one AccountPool AdmissionTicket taken BEFORE the
// frontier snapshot it plans against: if a momentum reorg window opens during
// the run, every later insert is refused and Run returns
// chain.ErrAccountPoolReorgInProgress, so no Update() block built from
// transient reorg state is admitted, and none reported as scheduled is
// silently discarded by a failed reorg restore (LUP-196). The ticket is also
// re-validated before Run reports completion, so a run whose planning reads
// overlapped a window never reports a (possibly wrong) completed or no-op
// result: it returns the blocks admitted so far plus the retryable error, and
// the next run retries.
func (cu *ContractUpdater) Run(ctx context.Context) (*UpdateRunResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Holds no locks or views while (briefly) waiting out an open reorg window.
	ticket, err := cu.ap.AwaitAdmissionTicket(ctx)
	if err != nil {
		return nil, err
	}

	frontierStore, releaseFrontier := cu.mp.GetFrontierMomentumStore()
	if frontierStore == nil {
		return nil, chain.ErrMomentumPoolClosed
	}
	defer releaseFrontier()
	if cu.afterPlanSnapshot != nil {
		cu.afterPlanSnapshot()
	}

	frontierMom, err := frontierStore.FrontierHeader()
	if err != nil {
		return nil, err
	}
	if frontierMom == nil {
		return nil, ErrEmptyChain
	}

	isDP := frontierMom.Height > 1 && frontierStore.IsSporkActive(types.Hash(cu.params.Config().DynamicPlasmaSporkID))
	pF, pW := pow.ActivePrices(frontierMom.Version, frontierMom.NextFusionPrice, frontierMom.NextWorkPrice)
	sporkMask := frontierStore.SporkMask()

	fusedQsr, err := readBeneficiaryFusedQsr(frontierStore, cu.coinbase.Address)
	if err != nil {
		return nil, err
	}
	baselineChainPlasma, err := frontierStore.GetAccountStore(cu.coinbase.Address).ChainPlasma()
	if err != nil {
		return nil, err
	}

	res := &UpdateRunResult{}
	updateData := abi_common.PackUpdate()
	uncommitted := cu.ap.GetUncommittedAccountBlocksByAddress(cu.coinbase.Address)

	// Step 1: Under DynamicPlasma, locate and replace the lowest-height underpriced
	// uncommitted coinbase Update() block when prices have risen above its bid.
	if isDP {
		for _, blk := range uncommitted {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			if !isCoinbaseUpdateBlock(blk, updateData) {
				continue
			}
			basePlasma, err := pow.GetBasePlasmaForAccountBlock(blk, sporkMask)
			if err != nil {
				continue
			}
			if pow.ValidPrice(blk.FusedPlasma, blk.Difficulty, basePlasma, pF, pW, true) {
				continue
			}

			// Found the lowest-height underpriced uncommitted coinbase Update() block.
			prevHH := blk.Previous()
			avail, err := cu.availableFusionAt(frontierStore, prevHH, fusedQsr, baselineChainPlasma, true)
			if err != nil {
				return res, err
			}
			floor, desired := ComputeUpdatePlasma(basePlasma, pF, avail, true)
			if desired < floor {
				// Insufficient available fused plasma to cover the new price floor;
				// do not inject an underpriced replacement.
				break
			}

			replaced, err := cu.buildAndSubmitUpdate(
				ticket,
				frontierStore,
				frontierMom,
				blk.ToAddress,
				prevHH,
				desired,
				true,
				pF,
				pW,
			)
			if err != nil {
				return res, err
			}
			res.Replaced = replaced
			if cu.onGenerated != nil {
				cu.onGenerated(replaced.Copy())
			}
			// Refresh uncommitted chain because AccountPool evicted entries above replaced.
			uncommitted = cu.ap.GetUncommittedAccountBlocksByAddress(cu.coinbase.Address)
			break
		}
	}

	// Build set of contracts already targeted by an uncommitted coinbase Update().
	pendingTargets := make(map[types.Address]struct{}, len(UpdatableContracts))
	for _, blk := range uncommitted {
		if isCoinbaseUpdateBlock(blk, updateData) {
			pendingTargets[blk.ToAddress] = struct{}{}
		}
	}

	// Resolve coinbase's current frontier (committed + uncommitted) for appending.
	curFrontier, err := cu.coinbaseFrontier(frontierStore, uncommitted)
	if err != nil {
		return res, err
	}

	// Step 2: Schedule due Update() calls in exact UpdatableContracts order.
	for _, target := range UpdatableContracts {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if _, alreadyPending := pendingTargets[target]; alreadyPending {
			continue
		}
		due, err := cu.contractNeedsUpdate(frontierStore, frontierMom, target)
		if err != nil || !due {
			continue
		}

		// Compute canonical base plasma for target.Update() under active spork mask
		// (52,500 for Pillar/Stake/Sentinel/Liquidity; 73,500 for Accelerator).
		probe := &nom.AccountBlock{
			BlockType: nom.BlockTypeUserSend,
			Address:   cu.coinbase.Address,
			ToAddress: target,
			Data:      updateData,
		}
		basePlasma, err := pow.GetBasePlasmaForAccountBlock(probe, sporkMask)
		if err != nil {
			continue
		}

		avail, err := cu.availableFusionAt(frontierStore, curFrontier, fusedQsr, baselineChainPlasma, isDP)
		if err != nil {
			return res, err
		}
		floor, desired := ComputeUpdatePlasma(basePlasma, pF, avail, isDP)
		if desired < floor {
			// Not enough remaining fused plasma for this contract; try next or stop.
			continue
		}

		created, err := cu.buildAndSubmitUpdate(
			ticket,
			frontierStore,
			frontierMom,
			target,
			curFrontier,
			desired,
			isDP,
			pF,
			pW,
		)
		if err != nil {
			if errors.Is(err, chain.ErrAccountPoolReorgInProgress) || errors.Is(err, chain.ErrAccountPoolAdmissionHalted) {
				// The planning snapshot is stale (retry next run) or
				// admissions are halted: stop now.
				return res, err
			}
			continue
		}

		res.Scheduled = append(res.Scheduled, created)
		pendingTargets[target] = struct{}{}
		curFrontier = created.Identifier()
		if cu.onGenerated != nil {
			cu.onGenerated(created.Copy())
		}
	}

	// Every skip/no-op verdict above was reached from reads taken under
	// ticket: only report the run as complete if no reorg window overlapped it.
	if err := cu.ap.ValidateAdmissionTicket(ticket); err != nil {
		return res, err
	}
	return res, nil
}

func isCoinbaseUpdateBlock(blk *nom.AccountBlock, updateData []byte) bool {
	return blk != nil &&
		blk.BlockType == nom.BlockTypeUserSend &&
		isUpdatableContract(blk.ToAddress) &&
		bytes.Equal(blk.Data, updateData)
}

func (cu *ContractUpdater) coinbaseFrontier(
	frontierStore *chain.MomentumStore,
	uncommitted []*nom.AccountBlock,
) (types.HashHeight, error) {
	if len(uncommitted) > 0 {
		return uncommitted[len(uncommitted)-1].Identifier(), nil
	}
	return frontierStore.GetAccountStore(cu.coinbase.Address).Identifier()
}

func (cu *ContractUpdater) availableFusionAt(
	frontierStore *chain.MomentumStore,
	prevHH types.HashHeight,
	fusedQsr common.Uint256,
	baselineChainPlasma common.Uint256,
	isDP bool,
) (uint64, error) {
	as, releaseAS, err := cu.ap.GetAccountStore(cu.coinbase.Address, prevHH)
	if err != nil {
		return 0, err
	}
	var curChainPlasma common.Uint256
	if as != nil {
		curChainPlasma, err = as.ChainPlasma()
		releaseAS()
		if err != nil {
			return 0, err
		}
	} else {
		releaseAS()
		curChainPlasma, err = frontierStore.GetAccountStore(cu.coinbase.Address).ChainPlasma()
		if err != nil {
			return 0, err
		}
	}

	var usedSinceMA common.Uint256
	if curChainPlasma.Cmp(baselineChainPlasma) > 0 {
		usedSinceMA, _ = curChainPlasma.Sub(baselineChainPlasma)
	}
	return pow.AvailableFusionPlasma(fusedQsr, usedSinceMA, isDP), nil
}

func (cu *ContractUpdater) contractNeedsUpdate(
	frontierStore *chain.MomentumStore,
	frontierMom *nom.Momentum,
	target types.Address,
) (bool, error) {
	cfg := cu.params.Config()

	if target == types.AcceleratorContract {
		if !frontierStore.IsSporkActive(types.Hash(cfg.AcceleratorSporkID)) {
			return false, nil
		}
		genesisTs := cfg.GenesisTimestampSec
		if m1, err := frontierStore.ByHeight(1); err == nil && m1 != nil && m1.TimestampUnix > 0 {
			genesisTs = int64(m1.TimestampUnix)
		}
		if genesisTs+cfg.AcceleratorDurationSec < int64(frontierMom.TimestampUnix) {
			return false, nil
		}
	}

	minGap := cfg.UpdateMinMomentumHeightDiff
	if minGap == 0 {
		minGap = abi_common.UpdateMinMomentumHeightDiff
	}

	var lastUpdateHeight uint64
	var err error
	if cu.ap != nil {
		as, releaseAS := cu.ap.GetFrontierAccountStore(target)
		lastUpdateHeight, err = readAccountLastUpdateHeight(as)
		releaseAS()
	} else {
		lastUpdateHeight, err = readContractLastUpdateHeight(frontierStore, target)
	}
	if err != nil {
		return false, err
	}
	if frontierMom.Height < lastUpdateHeight || frontierMom.Height-lastUpdateHeight < minGap {
		return false, nil
	}
	return true, nil
}

func (cu *ContractUpdater) buildAndSubmitUpdate(
	ticket chain.AdmissionTicket,
	frontierStore *chain.MomentumStore,
	frontierMom *nom.Momentum,
	target types.Address,
	prevHH types.HashHeight,
	fusedPlasma uint64,
	isDP bool,
	pF, pW uint64,
) (*nom.AccountBlock, error) {
	cfg := cu.params.Config()
	chainID := frontierMom.ChainIdentifier
	if chainID == 0 {
		chainID = cfg.ChainIdentifier
	}

	blk := &nom.AccountBlock{
		Version:              cfg.AccountBlockVersion,
		ChainIdentifier:      chainID,
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         prevHH.Hash,
		Height:               prevHH.Height + 1,
		MomentumAcknowledged: frontierMom.Identifier(),
		Address:              cu.coinbase.Address,
		ToAddress:            target,
		TokenStandard:        types.ZeroTokenStandard,
		Amount:               common.ZeroUint256(),
		Data:                 abi_common.PackUpdate(),
		FusedPlasma:          fusedPlasma,
		PublicKey:            append([]byte(nil), cu.coinbase.Public...),
	}
	blk.Hash = blk.ComputeHash()
	sig, err := cu.coinbase.Sign(blk.Hash[:])
	if err != nil {
		return nil, err
	}
	blk.Signature = sig[:]

	vctx := verifier.NewStoreContext(frontierStore, cu.mp, cu.ap, cu.params)
	if cu.storeLoader != nil {
		vctx = vctx.WithMomentumStoreLoader(cu.storeLoader)
	}

	contractReceiveRules := vmerr.ContractReceiveRulesActiveWithParams(cu.params, frontierMom.Height+1)
	tx, err := cu.sup.ApplyBlock(vctx, blk, supervisor.ApplyOptions{
		StrictPoW:            true,
		ContractReceiveRules: contractReceiveRules,
		External:             true,
		StoreLoader:          cu.storeLoader,
		MomentumStore:        frontierStore,
	})
	if err != nil {
		return nil, err
	}

	if err := cu.ap.AddAccountBlockTransactionWithTicket(ticket, tx, isDP, pF, pW); err != nil {
		return nil, err
	}
	return tx.Block, nil
}

func readBeneficiaryFusedQsr(ms *chain.MomentumStore, beneficiary types.Address) (common.Uint256, error) {
	k := plasma.FusedAmountKey(beneficiary)
	raw, ok, err := ms.GetAccountStore(types.PlasmaContract).GetStorage(k[:])
	if err != nil || !ok || len(raw) == 0 {
		return common.ZeroUint256(), err
	}
	if len(raw) == 32 {
		var b32 [32]byte
		copy(b32[:], raw)
		return common.FromBytes32(b32), nil
	}
	return common.FromBytes(raw)
}

func readContractLastUpdateHeight(ms *chain.MomentumStore, contract types.Address) (uint64, error) {
	return readAccountLastUpdateHeight(ms.GetAccountStore(contract))
}

func readAccountLastUpdateHeight(as *chain.AccountStore) (uint64, error) {
	if as == nil {
		return 0, nil
	}
	k := abi_common.LastUpdateKey()
	raw, ok, err := as.GetStorage(k[:])
	if err != nil || !ok || len(raw) == 0 {
		return 0, err
	}
	var lu abi_common.LastUpdate
	if err := abi_common.CommonABI().UnpackVariable(&lu, "lastUpdate", raw); err != nil {
		return 0, err
	}
	return lu.Height, nil
}
