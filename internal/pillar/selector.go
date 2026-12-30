// Package pillar implements Layer 8 Pillar momentum production, ContentSelector
// (5-budget 2-phase selection with atomic embedded contract batches and max-heap
// user K-way merge), round-robin embedded auto-receive generation, Dynamic Plasma
// contract auto-updating, and the deadline-supervised PillarWorker (spec/08 §2.3,
// spec/09 §3.8, OWNERSHIP.tsv line 21).
package pillar

import (
	"bytes"
	"container/heap"
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

// ContentSelector canonical budget and wire overhead constants (spec/08 §2.3, spec/09 §3.8).
const (
	// MaxDetailedMomentumWireSize is the hard RLP wire cap for a produced
	// DetailedMomentum (8,384,512 bytes).
	MaxDetailedMomentumWireSize uint64 = 8_384_512

	// MaxMomentumContentBytes is the hard cumulative Protobuf byte cap across all
	// confirmed AccountBlocks in a momentum (8,388,608 bytes).
	MaxMomentumContentBytes uint64 = 8_388_608

	// MomentumWireBaseBytes is the fixed base wire overhead of a DetailedMomentum
	// envelope before adding individual AccountBlocks (289 bytes).
	MomentumWireBaseBytes uint64 = 289

	// AccountBlockWireOverhead is the per-AccountBlock wire envelope overhead
	// added to len(RLP(block)) when tracking MaxDetailedMomentumWireSize (67 bytes).
	AccountBlockWireOverhead uint64 = 67

	// PreDPMaxAccountBlocks is the maximum number of AccountBlocks allowed in a
	// momentum prior to DynamicPlasmaSpork activation (100).
	PreDPMaxAccountBlocks uint64 = 100

	// ContractBlockBasePlasma is the plasma divisor defining MaxContractBlocks
	// post-DynamicPlasmaSpork (MaxBasePlasmaInMomentum / 52,500).
	ContractBlockBasePlasma uint64 = pow.EmbeddedSimplePlasma

	// UserBlockBasePlasma is the plasma divisor defining MaxAccountBlocks
	// post-DynamicPlasmaSpork (MaxBasePlasmaInMomentum / 21,000).
	UserBlockBasePlasma uint64 = pow.AccountBlockBasePlasma
)

// Pillar / ContentSelector sentinel errors.
var (
	ErrNilMomentumPool      = errors.New("pillar: nil momentum pool")
	ErrNilAccountPool       = errors.New("pillar: nil account pool")
	ErrNilMomentumVM        = errors.New("pillar: nil momentum VM")
	ErrNilSupervisor        = errors.New("pillar: nil supervisor")
	ErrNilProducerKey       = errors.New("pillar: nil producer keypair")
	ErrEmptyChain           = errors.New("pillar: momentum pool has no frontier momentum")
	ErrStaleSlotTimestamp   = errors.New("pillar: slot timestamp is not strictly greater than frontier timestamp")
	ErrInvalidSlotTimestamp = errors.New("pillar: slot timestamp must be positive")
	ErrNotReadyToProduce    = errors.New("pillar: node is not ready to produce momentums")
)

// Budgets holds the exact 5 resource budgets enforced by ContentSelector
// (spec/08 §2.3, spec/09 §3.8).
type Budgets struct {
	MaxWireBytes      uint64 // MaxDetailedMomentumWireSize (8,384,512; starts with 289B base)
	MaxProtoBytes     uint64 // MaxMomentumContentBytes (8,388,608)
	MaxUserPlasma     uint64 // vars.MaxBasePlasmaInMomentum (math.MaxUint64 when unbounded pre-DP)
	MaxContractBlocks uint64 // vars.MaxBasePlasmaInMomentum / 52,500 post-DP (PreDPMaxAccountBlocks pre-DP)
	MaxAccountBlocks  uint64 // vars.MaxBasePlasmaInMomentum / 21,000 post-DP (100 pre-DP)
}

// ComputeBudgets computes the exact 5 ContentSelector budgets for the active
// DynamicPlasmaSpork state, PlasmaVariables, and ProtocolParams.
func ComputeBudgets(isDP bool, vars pow.PlasmaVariables, params *common.ProtocolParams) Budgets {
	if params == nil {
		params = common.AlphanetParams()
	}
	cfg := params.Config()

	maxWire := MaxDetailedMomentumWireSize
	if cfg.MaxDetailedMomentumWireSize > 0 {
		maxWire = uint64(cfg.MaxDetailedMomentumWireSize)
	}
	maxProto := MaxMomentumContentBytes
	if cfg.MaxMomentumContentBytes > 0 {
		maxProto = uint64(cfg.MaxMomentumContentBytes)
	}
	preDPMax := PreDPMaxAccountBlocks
	if cfg.MaxMomentumContentPreDP > 0 {
		preDPMax = uint64(cfg.MaxMomentumContentPreDP)
	}

	if !isDP {
		return Budgets{
			MaxWireBytes:      maxWire,
			MaxProtoBytes:     maxProto,
			MaxUserPlasma:     math.MaxUint64,
			MaxContractBlocks: preDPMax,
			MaxAccountBlocks:  preDPMax,
		}
	}

	if vars.MaxBasePlasmaInMomentum == 0 {
		vars = pow.DefaultPlasmaVariablesFromParams(params)
	}
	maxContractBlocks := vars.MaxBasePlasmaInMomentum / ContractBlockBasePlasma
	return Budgets{
		MaxWireBytes:      maxWire,
		MaxProtoBytes:     maxProto,
		MaxUserPlasma:     vars.MaxBasePlasmaInMomentum,
		MaxContractBlocks: maxContractBlocks,
		MaxAccountBlocks:  vars.MaxBasePlasmaInMomentum/UserBlockBasePlasma + maxContractBlocks,
	}
}

// SkipReason classifies why ContentSelector skipped an address's block at height h
// (marking skippedAddresses[addr] = true so no height > h of addr is selected).
type SkipReason string

const (
	SkipContiguity      SkipReason = "contiguity"
	SkipIncompleteBatch SkipReason = "incomplete_contract_batch"
	SkipRecency         SkipReason = "recency"
	SkipPrice           SkipReason = "underpriced"
	SkipBasePlasma      SkipReason = "base_plasma"
	SkipWireBudget      SkipReason = "wire_budget"
	SkipProtoBudget     SkipReason = "proto_budget"
	SkipUserPlasma      SkipReason = "user_plasma_budget"
	SkipContractBlocks  SkipReason = "contract_block_budget"
	SkipAccountBlocks   SkipReason = "account_block_budget"
	SkipValidation      SkipReason = "validation"
	SkipEncoding        SkipReason = "encoding"
)

// CandidateQueue pairs an account address, its committed frontier (Hash, Height),
// and its ordered uncommitted blocks (ascending height).
type CandidateQueue struct {
	Address  types.Address
	Frontier types.HashHeight
	Blocks   []*nom.AccountBlock
}

// SelectionRequest configures a pure ContentSelector candidate selection pass
// over embedded contract queues and user queues.
type SelectionRequest struct {
	Budgets           Budgets
	IsDP              bool
	FusionPrice       uint64
	WorkPrice         uint64
	ContractQueues    []CandidateQueue
	UserQueues        []CandidateQueue
	CheckRecency      func(block *nom.AccountBlock) error
	ResolveBasePlasma func(block *nom.AccountBlock) (uint64, error)
	ValidateBlock     func(block *nom.AccountBlock) error
}

// SelectionResult reports the selected blocks, final budget usage, Dynamic Plasma
// resource attribution, and every skipped address with its first skip reason.
type SelectionResult struct {
	Selected           []*nom.AccountBlock
	UsedWireBytes      uint64
	UsedProtoBytes     uint64
	UsedUserPlasma     uint64
	UsedFusedPlasma    uint64
	UsedWorkPlasma     uint64
	UsedContractBlocks uint64
	UsedAccountBlocks  uint64
	SkippedAddresses   map[types.Address]SkipReason
	Cancelled          bool
}

// ContentSelectorConfig configures a ContentSelector bound to live chain stores.
type ContentSelectorConfig struct {
	MomentumPool *chain.MomentumPool
	AccountPool  *chain.AccountPool
	MomentumVM   *supervisor.MomentumVM
	Params       *common.ProtocolParams
	StoreLoader  verifier.MomentumStoreLoader // optional; defaults to MomentumPool.GetMomentumStoreAt when MomentumPool is set (#74)
	SealVerifier engine.SealVerifier
}

// ContentSelector implements Zenon's 2-phase, 5-budget Pillar momentum content
// selector and candidate momentum builder (spec/08 §2.3, spec/09 §3.8, spec/10 §3 #9).
type ContentSelector struct {
	mp           *chain.MomentumPool
	ap           *chain.AccountPool
	mvm          *supervisor.MomentumVM
	params       *common.ProtocolParams
	storeLoader  verifier.MomentumStoreLoader
	sealVerifier engine.SealVerifier
}

// NewContentSelector constructs a ContentSelector.
// MomentumPool, AccountPool, and MomentumVM may be omitted only when calling the
// pure SelectCandidates method directly; SelectAndBuildMomentum requires them.
func NewContentSelector(cfg ContentSelectorConfig) *ContentSelector {
	params := cfg.Params
	if params == nil {
		if cfg.MomentumVM != nil && cfg.MomentumVM.Supervisor() != nil {
			params = cfg.MomentumVM.Supervisor().Params()
		} else {
			params = common.AlphanetParams()
		}
	}
	return &ContentSelector{
		mp:           cfg.MomentumPool,
		ap:           cfg.AccountPool,
		mvm:          cfg.MomentumVM,
		params:       params,
		storeLoader:  historicalStoreLoader(cfg.MomentumPool, cfg.StoreLoader),
		sealVerifier: cfg.SealVerifier,
	}
}

// CompareUserPriority compares user candidate a against b using ContentSelector's
// exact ordering (spec/08 §2.3, spec/09 §3.8, spec/10 §3 #9):
//  1. Higher effective unit price wins (pow.HigherPrice post-DP; cross-multiplied
//     TotalPlasma/BasePlasma pre-DP).
//  2. On an exact price tie, strictly LARGER 32-byte Hash wins
//     (bytes.Compare(a.Hash[:], b.Hash[:]) > 0 — deliberately opposite of
//     AccountPool's strictly smaller Hash '<' tie-breaker).
//  3. On identical hash (defensive), ascending groupIdx wins.
//
// Returns > 0 if a has higher selection priority than b, < 0 if b has higher
// priority, or 0 if completely equal.
func CompareUserPriority(
	a *nom.AccountBlock, aBase uint64, aGroupIdx int,
	b *nom.AccountBlock, bBase uint64, bGroupIdx int,
	isDP bool, pF, pW uint64,
) int {
	var priceCmp int
	if isDP {
		c, _ := pow.HigherPrice(
			a.FusedPlasma, a.Difficulty, aBase,
			b.FusedPlasma, b.Difficulty, bBase,
			pF, pW, true,
		)
		priceCmp = c
	} else {
		if aBase > 0 && bBase > 0 {
			lhs, _ := common.FromUint64(a.TotalPlasma).Mul(common.FromUint64(bBase))
			rhs, _ := common.FromUint64(b.TotalPlasma).Mul(common.FromUint64(aBase))
			priceCmp = lhs.Cmp(rhs)
		} else if a.TotalPlasma > b.TotalPlasma {
			priceCmp = 1
		} else if a.TotalPlasma < b.TotalPlasma {
			priceCmp = -1
		}
	}
	if priceCmp != 0 {
		return priceCmp
	}

	// Tie-breaker #1: strictly LARGER 32-byte Hash wins in ContentSelector!
	if hashCmp := bytes.Compare(a.Hash[:], b.Hash[:]); hashCmp != 0 {
		return hashCmp
	}

	// Tie-breaker #2: ascending group index wins.
	if aGroupIdx < bGroupIdx {
		return 1
	}
	if aGroupIdx > bGroupIdx {
		return -1
	}
	return 0
}

type userHeapItem struct {
	block      *nom.AccountBlock
	basePlasma uint64
	groupIdx   int
	blockIdx   int
}

type userPriorityHeap struct {
	items []userHeapItem
	isDP  bool
	pF    uint64
	pW    uint64
}

func (h *userPriorityHeap) Len() int { return len(h.items) }

// Less implements a max-heap: element i pops before element j iff i has strictly
// higher ContentSelector priority than j.
func (h *userPriorityHeap) Less(i, j int) bool {
	a, b := h.items[i], h.items[j]
	return CompareUserPriority(
		a.block, a.basePlasma, a.groupIdx,
		b.block, b.basePlasma, b.groupIdx,
		h.isDP, h.pF, h.pW,
	) > 0
}

func (h *userPriorityHeap) Swap(i, j int) { h.items[i], h.items[j] = h.items[j], h.items[i] }

func (h *userPriorityHeap) Push(x any) {
	h.items = append(h.items, x.(userHeapItem))
}

func (h *userPriorityHeap) Pop() any {
	n := len(h.items)
	item := h.items[n-1]
	h.items[n-1] = userHeapItem{}
	h.items = h.items[:n-1]
	return item
}

// SelectCandidates executes the pure 2-phase, 5-budget ContentSelector algorithm:
//   - Phase 1: Embedded contract blocks precede all user blocks and are selected
//     as atomic [ContractSend..., ContractReceive] batches (all-or-nothing;
//     ContractSend descendants are never split from their parent ContractReceive).
//   - Phase 2: Max-heap K-way merge across user addresses ordered by
//     (HigherPrice DESC, Hash DESC, groupIdx ASC).
//   - Skipped-Address Contiguity: once height h of address A is skipped for any
//     reason (recency, price, validation, or budget), skippedAddresses[A] is set
//     so no height > h of A is ever selected while other addresses keep filling
//     remaining momentum capacity.
func SelectCandidates(ctx context.Context, req SelectionRequest) *SelectionResult {
	if ctx == nil {
		ctx = context.Background()
	}

	res := &SelectionResult{
		UsedWireBytes:    MomentumWireBaseBytes,
		SkippedAddresses: make(map[types.Address]SkipReason),
	}

	budgets := req.Budgets
	if budgets.MaxWireBytes < MomentumWireBaseBytes {
		return res
	}

	// -------------------------------------------------------------------------
	// Phase 1: Embedded contract blocks (atomic [ContractSend..., ContractReceive] batches).
	// -------------------------------------------------------------------------
	contractQueues := make([]CandidateQueue, len(req.ContractQueues))
	copy(contractQueues, req.ContractQueues)
	slices.SortFunc(contractQueues, func(a, b CandidateQueue) int {
		return a.Address.Cmp(b.Address)
	})

	for _, cq := range contractQueues {
		if ctx.Err() != nil {
			res.Cancelled = true
			return res
		}
		if len(cq.Blocks) == 0 {
			continue
		}
		if res.UsedContractBlocks >= budgets.MaxContractBlocks || res.UsedAccountBlocks >= budgets.MaxAccountBlocks {
			res.SkippedAddresses[cq.Address] = skipCapReason(res, budgets)
			continue
		}

		batches, incomplete := splitContractBatches(cq.Blocks)
		expectedPrev := cq.Frontier
		addrSkipped := false

		for _, batch := range batches {
			if ctx.Err() != nil {
				res.Cancelled = true
				return res
			}
			nextPrev, batchWire, batchProto, reason := evaluateContractBatch(
				cq.Address,
				expectedPrev,
				batch,
				budgets,
				res,
				req.ValidateBlock,
			)
			if reason != "" {
				res.SkippedAddresses[cq.Address] = reason
				addrSkipped = true
				break
			}

			// All checks passed: commit the entire atomic batch together.
			res.Selected = append(res.Selected, batch...)
			res.UsedWireBytes += batchWire
			res.UsedProtoBytes += batchProto
			res.UsedContractBlocks += uint64(len(batch))
			res.UsedAccountBlocks += uint64(len(batch))
			expectedPrev = nextPrev
		}

		if !addrSkipped && incomplete {
			res.SkippedAddresses[cq.Address] = SkipIncompleteBatch
		}
	}

	// -------------------------------------------------------------------------
	// Phase 2: Max-heap K-way merge across user addresses.
	// -------------------------------------------------------------------------
	if res.UsedAccountBlocks >= budgets.MaxAccountBlocks {
		for _, uq := range req.UserQueues {
			if len(uq.Blocks) > 0 {
				res.SkippedAddresses[uq.Address] = SkipAccountBlocks
			}
		}
		return res
	}

	userQueues := make([]CandidateQueue, len(req.UserQueues))
	copy(userQueues, req.UserQueues)

	frontiers := make(map[types.Address]types.HashHeight, len(userQueues))
	pq := &userPriorityHeap{
		items: make([]userHeapItem, 0, len(userQueues)),
		isDP:  req.IsDP,
		pF:    req.FusionPrice,
		pW:    req.WorkPrice,
	}

	resolveBase := func(blk *nom.AccountBlock) (uint64, error) {
		if req.ResolveBasePlasma != nil {
			return req.ResolveBasePlasma(blk)
		}
		if blk.BasePlasma > 0 {
			return blk.BasePlasma, nil
		}
		return pow.GetBasePlasmaForAccountBlock(blk, 0)
	}

	pushNext := func(groupIdx, blockIdx int) {
		uq := userQueues[groupIdx]
		if blockIdx >= len(uq.Blocks) {
			return
		}
		if _, skipped := res.SkippedAddresses[uq.Address]; skipped {
			return
		}
		blk := uq.Blocks[blockIdx]
		if blk == nil || blk.Address != uq.Address {
			res.SkippedAddresses[uq.Address] = SkipContiguity
			return
		}
		base, err := resolveBase(blk)
		if err != nil {
			res.SkippedAddresses[uq.Address] = SkipBasePlasma
			return
		}
		heap.Push(pq, userHeapItem{
			block:      blk,
			basePlasma: base,
			groupIdx:   groupIdx,
			blockIdx:   blockIdx,
		})
	}

	for gIdx, uq := range userQueues {
		if len(uq.Blocks) == 0 {
			continue
		}
		frontiers[uq.Address] = uq.Frontier
		pushNext(gIdx, 0)
	}

	for pq.Len() > 0 {
		if ctx.Err() != nil {
			res.Cancelled = true
			return res
		}
		if res.UsedAccountBlocks >= budgets.MaxAccountBlocks {
			// Record remaining queued addresses as skipped on account block budget.
			for pq.Len() > 0 {
				rem := heap.Pop(pq).(userHeapItem)
				res.SkippedAddresses[rem.block.Address] = SkipAccountBlocks
			}
			break
		}

		item := heap.Pop(pq).(userHeapItem)
		blk := item.block
		addr := blk.Address

		if _, alreadySkipped := res.SkippedAddresses[addr]; alreadySkipped {
			continue
		}

		// 1. Contiguity check against addr's current frontier (committed + earlier selected).
		expectedPrev := frontiers[addr]
		if blk.Height == 0 || len(blk.DescendantBlocks) > 0 || blk.Previous() != expectedPrev {
			res.SkippedAddresses[addr] = SkipContiguity
			continue
		}

		// 2. Acknowledgement recency check (Issue #227).
		if req.CheckRecency != nil {
			if err := req.CheckRecency(blk); err != nil {
				res.SkippedAddresses[addr] = SkipRecency
				continue
			}
		}

		// 3. Dynamic Plasma minimum unit price check.
		if req.IsDP {
			if !pow.ValidPrice(blk.FusedPlasma, blk.Difficulty, item.basePlasma, req.FusionPrice, req.WorkPrice, true) {
				res.SkippedAddresses[addr] = SkipPrice
				continue
			}
		}

		// 4. All 5 budgets check (overflow-safe).
		rlpBytes, err := blk.EncodeRLP()
		if err != nil {
			res.SkippedAddresses[addr] = SkipEncoding
			continue
		}
		wireDelta := uint64(len(rlpBytes)) + AccountBlockWireOverhead
		if wireDelta > budgets.MaxWireBytes-res.UsedWireBytes {
			res.SkippedAddresses[addr] = SkipWireBudget
			continue
		}

		protoBytes, err := blk.SerializeProto()
		if err != nil {
			res.SkippedAddresses[addr] = SkipEncoding
			continue
		}
		protoDelta := uint64(len(protoBytes))
		if protoDelta > budgets.MaxProtoBytes-res.UsedProtoBytes {
			res.SkippedAddresses[addr] = SkipProtoBudget
			continue
		}

		if item.basePlasma > budgets.MaxUserPlasma-res.UsedUserPlasma {
			res.SkippedAddresses[addr] = SkipUserPlasma
			continue
		}

		if res.UsedAccountBlocks >= budgets.MaxAccountBlocks {
			res.SkippedAddresses[addr] = SkipAccountBlocks
			continue
		}

		// 5. Optional stateful / VM block verification callback.
		if req.ValidateBlock != nil {
			if err := req.ValidateBlock(blk); err != nil {
				res.SkippedAddresses[addr] = SkipValidation
				continue
			}
		}

		// Accepted! Advance counters, attribute fused/work plasma, update frontier,
		// and enqueue the next height for this address.
		res.Selected = append(res.Selected, blk)
		res.UsedWireBytes += wireDelta
		res.UsedProtoBytes += protoDelta
		res.UsedUserPlasma += item.basePlasma
		res.UsedAccountBlocks++

		if req.IsDP {
			bf, bw := pow.ComputeBasePlasma(false, blk.FusedPlasma, blk.Difficulty, item.basePlasma, req.FusionPrice, req.WorkPrice, true)
			res.UsedFusedPlasma += bf
			res.UsedWorkPlasma += bw
		}

		frontiers[addr] = blk.Identifier()
		pushNext(item.groupIdx, item.blockIdx+1)
	}

	return res
}

func skipCapReason(res *SelectionResult, budgets Budgets) SkipReason {
	if res.UsedAccountBlocks >= budgets.MaxAccountBlocks {
		return SkipAccountBlocks
	}
	return SkipContractBlocks
}

// splitContractBatches partitions an embedded contract's ascending uncommitted
// blocks into atomic [ContractSend..., ContractReceive] batches.
//
// In live Zenon AccountPool, each ContractReceive carries its ContractSend
// descendants nested in blk.DescendantBlocks (forming a 1-element batch whose
// wire/proto sizes include all descendants). When flat [ContractSend...,
// ContractReceive] sequences are provided directly, consecutive ContractSend
// blocks are grouped with their terminating parent ContractReceive so descendants
// are NEVER split across momentums. Any trailing ContractSend(s) without a
// parent ContractReceive set incomplete=true and are never emitted.
func splitContractBatches(blocks []*nom.AccountBlock) (batches [][]*nom.AccountBlock, incomplete bool) {
	var pending []*nom.AccountBlock
	for _, blk := range blocks {
		if blk == nil {
			return batches, true
		}
		switch blk.BlockType {
		case nom.BlockTypeContractSend:
			pending = append(pending, blk)
		case nom.BlockTypeContractReceive:
			batch := make([]*nom.AccountBlock, 0, len(pending)+1)
			batch = append(batch, pending...)
			batch = append(batch, blk)
			batches = append(batches, batch)
			pending = pending[:0]
		default:
			// Unexpected block type on embedded address: flush as invalid batch
			// so evaluation skips the address cleanly.
			batch := make([]*nom.AccountBlock, 0, len(pending)+1)
			batch = append(batch, pending...)
			batch = append(batch, blk)
			batches = append(batches, batch)
			pending = pending[:0]
		}
	}
	if len(pending) > 0 {
		incomplete = true
	}
	return batches, incomplete
}

func evaluateContractBatch(
	addr types.Address,
	startPrev types.HashHeight,
	batch []*nom.AccountBlock,
	budgets Budgets,
	res *SelectionResult,
	validateBlock func(*nom.AccountBlock) error,
) (nextPrev types.HashHeight, batchWire uint64, batchProto uint64, reason SkipReason) {
	if len(batch) == 0 {
		return startPrev, 0, 0, SkipIncompleteBatch
	}
	// The terminal block of every embedded batch MUST be a ContractReceive.
	if batch[len(batch)-1].BlockType != nom.BlockTypeContractReceive {
		return startPrev, 0, 0, SkipIncompleteBatch
	}

	batchCount := uint64(len(batch))
	if batchCount > budgets.MaxContractBlocks-res.UsedContractBlocks {
		return startPrev, 0, 0, SkipContractBlocks
	}
	if batchCount > budgets.MaxAccountBlocks-res.UsedAccountBlocks {
		return startPrev, 0, 0, SkipAccountBlocks
	}

	curPrev := startPrev
	for _, blk := range batch {
		if blk == nil || blk.Address != addr || blk.Height == 0 {
			return startPrev, 0, 0, SkipContiguity
		}
		if len(blk.DescendantBlocks) > 0 {
			if blk.BlockType != nom.BlockTypeContractReceive {
				return startPrev, 0, 0, SkipContiguity
			}
			if len(batch) == 1 {
				// Direct 1-element [ContractReceive] batch with nested DescendantBlocks.
				for _, desc := range blk.DescendantBlocks {
					if desc == nil || desc.Address != addr || desc.Height == 0 ||
						desc.BlockType != nom.BlockTypeContractSend || desc.Previous() != curPrev {
						return startPrev, 0, 0, SkipContiguity
					}
					curPrev = desc.Identifier()
				}
			} else {
				// Expanded [d_0, ..., d_{k-1}, recv] batch: verify prefix matches DescendantBlocks.
				if len(batch)-1 != len(blk.DescendantBlocks) {
					return startPrev, 0, 0, SkipContiguity
				}
				for j, desc := range blk.DescendantBlocks {
					if desc == nil || batch[j] == nil ||
						desc.Address != addr || desc.Height == 0 ||
						desc.BlockType != nom.BlockTypeContractSend ||
						batch[j].Identifier() != desc.Identifier() {
						return startPrev, 0, 0, SkipContiguity
					}
				}
			}
		}
		if blk.Previous() != curPrev {
			return startPrev, 0, 0, SkipContiguity
		}
		curPrev = blk.Identifier()

		rlpBytes, err := blk.EncodeRLP()
		if err != nil {
			return startPrev, 0, 0, SkipEncoding
		}
		wireDelta := uint64(len(rlpBytes)) + AccountBlockWireOverhead
		if wireDelta > budgets.MaxWireBytes-res.UsedWireBytes-batchWire {
			return startPrev, 0, 0, SkipWireBudget
		}
		batchWire += wireDelta

		protoBytes, err := blk.SerializeProto()
		if err != nil {
			return startPrev, 0, 0, SkipEncoding
		}
		protoDelta := uint64(len(protoBytes))
		if protoDelta > budgets.MaxProtoBytes-res.UsedProtoBytes-batchProto {
			return startPrev, 0, 0, SkipProtoBudget
		}
		batchProto += protoDelta
	}

	if validateBlock != nil {
		for _, blk := range batch {
			if blk.BlockType == nom.BlockTypeContractSend {
				continue
			}
			if err := validateBlock(blk); err != nil {
				return startPrev, 0, 0, SkipValidation
			}
		}
	}

	return curPrev, batchWire, batchProto, ""
}

// BuildRequest configures a full SelectAndBuildMomentum call against live
// MomentumPool, AccountPool, and MomentumVM.
type BuildRequest struct {
	SlotStartTime time.Time
	ProducerKey   *wallet.KeyPair
	NowUnix       uint64 // defaults to SlotStartTime.Unix() if 0
}

// BuildResult holds the signed, executed MomentumTransaction and its selection summary.
type BuildResult struct {
	Tx        *chain.MomentumTransaction
	Selection *SelectionResult
}

// SelectAndBuildMomentum reads all uncommitted blocks from AccountPool, runs the
// 2-phase 5-budget ContentSelector against the current frontier MomentumStore,
// computes v2 NextFusionPrice/NextWorkPrice, executes MomentumVM with
// BuildChangesHash=true, computes the canonical Momentum hash, and signs the
// Momentum with req.ProducerKey.
//
// Callers MUST hold L1 MomentumPool.AcquireInsert() across this call and the
// subsequent AddMomentumTransactionDeferred commit if committing canonically.
func (cs *ContentSelector) SelectAndBuildMomentum(ctx context.Context, req BuildRequest) (*BuildResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if cs == nil || cs.mp == nil {
		return nil, ErrNilMomentumPool
	}
	if cs.ap == nil {
		return nil, ErrNilAccountPool
	}
	if cs.mvm == nil {
		return nil, ErrNilMomentumVM
	}
	if req.ProducerKey == nil || len(req.ProducerKey.Public) != 32 || len(req.ProducerKey.Private) != 64 {
		return nil, ErrNilProducerKey
	}
	if req.SlotStartTime.IsZero() || req.SlotStartTime.Unix() <= 0 {
		return nil, ErrInvalidSlotTimestamp
	}

	slotUnix := uint64(req.SlotStartTime.Unix())
	nowUnix := req.NowUnix
	if nowUnix == 0 {
		nowUnix = slotUnix
	}

	parentStore, releaseParent := cs.mp.GetFrontierMomentumStore()
	if parentStore == nil {
		return nil, chain.ErrMomentumPoolClosed
	}
	defer releaseParent()

	parentMom, err := parentStore.FrontierHeader()
	if err != nil {
		return nil, err
	}
	if parentMom == nil {
		return nil, ErrEmptyChain
	}
	if slotUnix <= parentMom.TimestampUnix {
		return nil, fmt.Errorf("%w: slot=%d frontier=%d", ErrStaleSlotTimestamp, slotUnix, parentMom.TimestampUnix)
	}

	params := cs.params
	if params == nil {
		params = common.AlphanetParams()
	}
	cfg := params.Config()
	isDP := parentMom.Height > 1 && parentStore.IsSporkActive(types.Hash(cfg.DynamicPlasmaSporkID))
	vars := pow.DefaultPlasmaVariablesFromParams(params)
	if isDP {
		vars, err = loadPlasmaVariables(parentStore, params)
		if err != nil {
			return nil, err
		}
	}
	pF, pW := pow.ActivePrices(parentMom.Version, parentMom.NextFusionPrice, parentMom.NextWorkPrice)
	budgets := ComputeBudgets(isDP, vars, params)

	ackReq, err := chain.NewAcknowledgementRequirement(parentStore)
	if err != nil {
		return nil, err
	}

	// Snapshot uncommitted addresses and their queues from AccountPool.
	uncommittedAddrs := cs.ap.GetAllUncommittedAddresses()
	var contractQueues []CandidateQueue
	var userQueues []CandidateQueue

	for _, addr := range uncommittedAddrs {
		blocks := cs.ap.GetUncommittedAccountBlocksExpanded(addr)
		if len(blocks) == 0 {
			continue
		}
		committedHH, err := parentStore.GetAccountStore(addr).Identifier()
		if err != nil {
			return nil, err
		}
		q := CandidateQueue{
			Address:  addr,
			Frontier: committedHH,
			Blocks:   blocks,
		}
		if types.IsEmbeddedAddress(addr) {
			contractQueues = append(contractQueues, q)
		} else {
			userQueues = append(userQueues, q)
		}
	}

	nextHeight := parentMom.Height + 1
	contractReceiveRules := vmerr.ContractReceiveRulesActiveWithParams(params, nextHeight)
	sup := cs.mvm.Supervisor()

	// Pre-verify up to eagerCap highest-priority candidate account blocks in
	// parallel so SelectCandidates and MomentumVM.ApplyMomentum share the same
	// pointer-bound Ed25519/SHA3/PoW verdicts even when AccountPool holds a deep
	// backlog (> eagerCap). Any candidate outside the eager prefix falls back
	// transparently to lazy verification without cloning the full preverified map.
	preBlocks := buildCandidatePreverifiedBlocks(ctx, contractQueues, userQueues, budgets.MaxAccountBlocks, isDP, pF, pW, contractReceiveRules)
	preMom := &verifier.PreverifiedMomentum{Blocks: preBlocks}

	lazyVctx := verifier.NewStoreContext(parentStore, cs.mp, cs.ap, params)
	if cs.storeLoader != nil {
		lazyVctx = lazyVctx.WithMomentumStoreLoader(cs.storeLoader)
	}
	vctx := lazyVctx.WithPreverifiedMomentum(preMom)

	// Incremental per-account overlays for user blocks so multi-block user
	// accounts validate in O(k) during SelectCandidates instead of replaying
	// 0..k-1 AccountPool patches per block (O(k^2)) under L1 AcquireInsert().
	lazyUserBaseVctx := verifier.NewStoreContext(parentStore, nil, nil, params)
	if cs.storeLoader != nil {
		lazyUserBaseVctx = lazyUserBaseVctx.WithMomentumStoreLoader(cs.storeLoader)
	}
	userBaseVctx := lazyUserBaseVctx.WithPreverifiedMomentum(preMom)
	userRemaining := make(map[types.Address]int, len(userQueues))
	for _, uq := range userQueues {
		if len(uq.Blocks) > 1 {
			userRemaining[uq.Address] = len(uq.Blocks)
		}
	}
	var perAccountOverlays map[types.Address]*storage.FlatOverlay
	defer func() {
		for _, ov := range perAccountOverlays {
			storage.ReleaseOverlay(ov)
		}
	}()

	resolveBase := func(blk *nom.AccountBlock) (uint64, error) {
		if types.IsEmbeddedAddress(blk.Address) {
			return 0, nil
		}
		canon, err := parentStore.IsCanonical(blk.MomentumAcknowledged)
		if err != nil {
			return 0, err
		}
		if !canon {
			return 0, vmerr.ErrABMAMissing
		}
		mask, err := sporkMaskAtHeight(parentStore, blk.MomentumAcknowledged.Height, params)
		if err != nil {
			return 0, err
		}
		return pow.GetBasePlasmaForAccountBlock(blk, mask)
	}

	validateBlock := func(blk *nom.AccountBlock) error {
		added := ensurePreverifiedBlock(preBlocks, blk, contractReceiveRules)
		applyOpts := supervisor.ApplyOptions{
			StrictPoW:            false,
			ContractReceiveRules: contractReceiveRules,
			External:             true,
			StoreLoader:          cs.storeLoader,
			MomentumStore:        parentStore,
		}
		if types.IsEmbeddedAddress(blk.Address) {
			blockVctx := vctx
			if len(added) > 0 {
				blockVctx = lazyVctx.WithPreverified(added...)
			}
			_, err := sup.ApplyBlock(blockVctx, blk, applyOpts)
			return err
		}

		baseCtx := userBaseVctx
		if len(added) > 0 {
			baseCtx = lazyUserBaseVctx.WithPreverified(added...)
		}
		blockVctx := baseCtx
		if acctOv, exists := perAccountOverlays[blk.Address]; exists {
			blockVctx = baseCtx.WithMomentumStore(parentStore.WithAccountOverlay(blk.Address, acctOv))
		}
		tx, err := sup.ApplyBlock(blockVctx, blk, applyOpts)
		if err != nil {
			return err
		}
		if rem := userRemaining[blk.Address] - 1; rem > 0 {
			userRemaining[blk.Address] = rem
			if perAccountOverlays == nil {
				perAccountOverlays = make(map[types.Address]*storage.FlatOverlay)
			}
			acctOv, exists := perAccountOverlays[blk.Address]
			if !exists {
				acctOv = storage.AcquireOverlay(parentStore.GetAccountStore(blk.Address).KVReader(), nil, nil)
				perAccountOverlays[blk.Address] = acctOv
			}
			if tx.Changes != nil {
				for _, e := range tx.Changes.Entries() {
					if e.Deleted {
						acctOv.Delete(e.Key)
					} else {
						acctOv.Put(e.Key, e.Value)
					}
				}
			}
			if err := chain.NewAccountStoreOverlay(blk.Address, acctOv).SetFrontier(tx.Block); err != nil {
				return err
			}
		}
		return nil
	}

	sel := SelectCandidates(ctx, SelectionRequest{
		Budgets:           budgets,
		IsDP:              isDP,
		FusionPrice:       pF,
		WorkPrice:         pW,
		ContractQueues:    contractQueues,
		UserQueues:        userQueues,
		CheckRecency:      ackReq.Check,
		ResolveBasePlasma: resolveBase,
		ValidateBlock:     validateBlock,
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	chainID := parentMom.ChainIdentifier
	if chainID == 0 {
		chainID = cfg.ChainIdentifier
	}
	version := cfg.MomentumVersionV1
	var nextFusion, nextWork uint64
	if isDP {
		version = cfg.MomentumVersionV2
		nextFusion = pow.NextResourcePrice(pF, sel.UsedFusedPlasma, vars.FusedPlasmaTarget, vars)
		nextWork = pow.NextResourcePrice(pW, sel.UsedWorkPlasma, vars.PowPlasmaTarget, vars)
	}

	// Sort and index-align AccountBlocks identically to Momentum.Content
	// (AccountBlocks[i].Header() == Content[i] for every i) BEFORE VM execution
	// and BEFORE P2P broadcast (P7-02).
	orderedBlocks := make([]*nom.AccountBlock, 0, len(sel.Selected))
	for _, b := range sel.Selected {
		if b != nil {
			orderedBlocks = append(orderedBlocks, b)
		}
	}
	slices.SortStableFunc(orderedBlocks, func(a, b *nom.AccountBlock) int {
		return a.Header().Cmp(b.Header())
	})
	content := make(nom.MomentumContent, len(orderedBlocks))
	for i, b := range orderedBlocks {
		content[i] = b.Header()
	}

	candidateMom := &nom.Momentum{
		Version:         version,
		ChainIdentifier: chainID,
		PreviousHash:    parentMom.Hash,
		Height:          nextHeight,
		TimestampUnix:   slotUnix,
		Content:         content,
		NextFusionPrice: nextFusion,
		NextWorkPrice:   nextWork,
	}

	detailed := &nom.DetailedMomentum{
		Momentum:      candidateMom,
		AccountBlocks: orderedBlocks,
	}

	tx, err := cs.mvm.ApplyMomentum(parentStore, detailed, supervisor.ApplyMomentumOptions{
		NowUnix:          nowUnix,
		StoreLoader:      cs.storeLoader,
		Preverified:      preMom,
		BuildChangesHash: true,
	})
	if err != nil {
		return nil, err
	}

	// Populate canonical PublicKey, Hash (over final ChangesHash), and Ed25519 Signature.
	outMom := tx.Detailed.Momentum
	outMom.PublicKey = append([]byte(nil), req.ProducerKey.Public...)
	outMom.Hash = outMom.ComputeHash()
	sig, err := req.ProducerKey.Sign(outMom.Hash[:])
	if err != nil {
		return nil, err
	}
	outMom.Signature = sig[:]

	if cs.sealVerifier != nil {
		verifyCtx := verifier.NewStoreContext(parentStore, cs.mp, nil, params)
		if cs.storeLoader != nil {
			verifyCtx = verifyCtx.WithMomentumStoreLoader(cs.storeLoader)
		}
		if err := verifier.VerifyMomentumTransaction(verifyCtx, tx, cs.sealVerifier); err != nil {
			return nil, err
		}
	}

	return &BuildResult{
		Tx:        tx,
		Selection: sel,
	}, nil
}

func loadPlasmaVariables(ms *chain.MomentumStore, params *common.ProtocolParams) (pow.PlasmaVariables, error) {
	k := plasma.PlasmaVariablesKey()
	raw, ok, err := ms.GetAccountStore(types.PlasmaContract).GetStorage(k[:])
	if err != nil {
		return pow.PlasmaVariables{}, err
	}
	if !ok || len(raw) == 0 {
		return pow.DefaultPlasmaVariablesFromParams(params), nil
	}
	return pow.DecodeABI(raw)
}

func sporkMaskAtHeight(ms *chain.MomentumStore, height uint64, params *common.ProtocolParams) (uint8, error) {
	if height <= 1 || ms == nil {
		return 0, nil
	}
	return ms.SporkMaskAtHeight(height, params)
}

const (
	minParallelPreverifyBlocks = 64
	maxEagerPreverifyBlocks    = 4096
)

func collectPreverifyRootTargets(seen map[*nom.AccountBlock]struct{}, root *nom.AccountBlock, contractRules bool, maxRemaining int) (rootTargets []*nom.AccountBlock, fits bool) {
	if root == nil || maxRemaining <= 0 {
		return nil, root == nil
	}
	localSeen := make(map[*nom.AccountBlock]struct{}, 1+len(root.DescendantBlocks))
	stack := []*nom.AccountBlock{root}
	for len(stack) > 0 {
		blk := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if blk == nil {
			continue
		}
		if _, ok := seen[blk]; ok {
			continue
		}
		if _, ok := localSeen[blk]; ok {
			continue
		}
		localSeen[blk] = struct{}{}
		if blk.BlockType != nom.BlockTypeContractSend || contractRules {
			if len(rootTargets) >= maxRemaining {
				return nil, false
			}
			rootTargets = append(rootTargets, blk)
		}
		for _, desc := range blk.DescendantBlocks {
			if desc != nil {
				stack = append(stack, desc)
			}
		}
	}
	for blk := range localSeen {
		seen[blk] = struct{}{}
	}
	return rootTargets, true
}

func ensurePreverifiedBlock(preBlocks map[*nom.AccountBlock]*verifier.PreverifiedBlock, root *nom.AccountBlock, contractRules bool) []*verifier.PreverifiedBlock {
	if root == nil {
		return nil
	}
	var added []*verifier.PreverifiedBlock
	stack := []*nom.AccountBlock{root}
	for len(stack) > 0 {
		blk := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if blk == nil {
			continue
		}
		if _, ok := preBlocks[blk]; ok {
			continue
		}
		if blk.BlockType != nom.BlockTypeContractSend || contractRules {
			pv := verifier.PreverifyAccountBlock(blk)
			preBlocks[blk] = pv
			added = append(added, pv)
		}
		for _, desc := range blk.DescendantBlocks {
			if desc != nil {
				stack = append(stack, desc)
			}
		}
	}
	return added
}

func estimatePreverifyBasePlasma(blk *nom.AccountBlock) uint64 {
	if blk == nil {
		return pow.AccountBlockBasePlasma
	}
	if blk.BasePlasma > 0 {
		return blk.BasePlasma
	}
	if blk.IsReceiveBlock() {
		return pow.AccountBlockBasePlasma
	}
	if types.IsEmbeddedAddress(blk.ToAddress) {
		return pow.EmbeddedSimplePlasma
	}
	if len(blk.Data) > 0 && len(blk.Data) <= pow.MaxDataLength {
		return pow.AccountBlockBasePlasma + uint64(len(blk.Data))*pow.ABByteDataPlasma
	}
	return pow.AccountBlockBasePlasma
}

func buildCandidatePreverifiedBlocks(
	ctx context.Context,
	contractQueues []CandidateQueue,
	userQueues []CandidateQueue,
	maxAccountBlocks uint64,
	isDP bool,
	pF, pW uint64,
	contractRules bool,
) map[*nom.AccountBlock]*verifier.PreverifiedBlock {
	totalQueued := 0
	for _, q := range contractQueues {
		totalQueued += len(q.Blocks)
	}
	for _, q := range userQueues {
		totalQueued += len(q.Blocks)
	}

	eagerCap := maxEagerPreverifyBlocks
	if maxAccountBlocks > 0 && maxAccountBlocks < uint64(maxEagerPreverifyBlocks/2) {
		eagerCap = int(maxAccountBlocks) * 2
	}
	initCap := totalQueued
	if initCap > eagerCap {
		initCap = eagerCap
	}
	preBlocks := make(map[*nom.AccountBlock]*verifier.PreverifiedBlock, initCap)

	workers := runtime.GOMAXPROCS(0)
	if workers <= 1 || totalQueued < minParallelPreverifyBlocks || eagerCap < minParallelPreverifyBlocks {
		return preBlocks
	}

	seen := make(map[*nom.AccountBlock]struct{}, initCap)
	targets := make([]*nom.AccountBlock, 0, initCap)

	// 1. Phase-1 embedded contract queues in deterministic address order (never
	// exceeding eagerCap across root + descendant blocks).
	if len(contractQueues) > 0 {
		sortedContracts := make([]CandidateQueue, len(contractQueues))
		copy(sortedContracts, contractQueues)
		slices.SortFunc(sortedContracts, func(a, b CandidateQueue) int {
			return a.Address.Cmp(b.Address)
		})
		contractDone := false
		for _, q := range sortedContracts {
			if contractDone {
				break
			}
			for _, blk := range q.Blocks {
				rem := eagerCap - len(targets)
				if rem <= 0 {
					contractDone = true
					break
				}
				rootTargets, fits := collectPreverifyRootTargets(seen, blk, contractRules, rem)
				if !fits {
					contractDone = true
					break
				}
				targets = append(targets, rootTargets...)
			}
		}
	}

	// 2. Phase-2 user queues: when all queued user blocks fit within eagerCap,
	// collect directly; when AccountPool holds a deep backlog (> eagerCap),
	// prioritize the top-priced head-first candidates using the exact same
	// max-heap comparator as SelectCandidates so parallel pre-verification stays
	// active under sustained high-TPS backlogs instead of falling back to serial.
	remainingCap := eagerCap - len(targets)
	if remainingCap > 0 && len(userQueues) > 0 {
		userQueued := 0
		for _, q := range userQueues {
			userQueued += len(q.Blocks)
		}
		if userQueued <= remainingCap {
			userDone := false
			for _, q := range userQueues {
				if userDone {
					break
				}
				for _, blk := range q.Blocks {
					rem := eagerCap - len(targets)
					if rem <= 0 {
						userDone = true
						break
					}
					rootTargets, fits := collectPreverifyRootTargets(seen, blk, contractRules, rem)
					if !fits {
						userDone = true
						break
					}
					targets = append(targets, rootTargets...)
				}
			}
		} else {
			pq := &userPriorityHeap{
				items: make([]userHeapItem, 0, len(userQueues)),
				isDP:  isDP,
				pF:    pF,
				pW:    pW,
			}
			for gIdx, q := range userQueues {
				if len(q.Blocks) == 0 || q.Blocks[0] == nil {
					continue
				}
				heap.Push(pq, userHeapItem{
					block:      q.Blocks[0],
					basePlasma: estimatePreverifyBasePlasma(q.Blocks[0]),
					groupIdx:   gIdx,
					blockIdx:   0,
				})
			}
			for pq.Len() > 0 && len(targets) < eagerCap {
				item := heap.Pop(pq).(userHeapItem)
				rem := eagerCap - len(targets)
				rootTargets, fits := collectPreverifyRootTargets(seen, item.block, contractRules, rem)
				if !fits {
					break
				}
				targets = append(targets, rootTargets...)
				nextIdx := item.blockIdx + 1
				q := userQueues[item.groupIdx]
				if nextIdx < len(q.Blocks) && q.Blocks[nextIdx] != nil {
					heap.Push(pq, userHeapItem{
						block:      q.Blocks[nextIdx],
						basePlasma: estimatePreverifyBasePlasma(q.Blocks[nextIdx]),
						groupIdx:   item.groupIdx,
						blockIdx:   nextIdx,
					})
				}
			}
		}
	}

	if len(targets) < minParallelPreverifyBlocks {
		return preBlocks
	}
	if workers > len(targets) {
		workers = len(targets)
	}

	verdicts := make([]*verifier.PreverifiedBlock, len(targets))
	tg, err := common.NewBoundedTaskGroup(ctx, workers)
	if err != nil {
		return preBlocks
	}
	chunkSize := (len(targets) + workers - 1) / workers
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		start := w * chunkSize
		if start >= len(targets) {
			break
		}
		end := start + chunkSize
		if end > len(targets) {
			end = len(targets)
		}
		wg.Add(1)
		if !tg.Go(func(wctx context.Context) {
			defer wg.Done()
			for i := start; i < end; i++ {
				if wctx.Err() != nil {
					return
				}
				verdicts[i] = verifier.PreverifyAccountBlock(targets[i])
			}
		}) {
			wg.Done()
		}
	}
	wg.Wait()
	tg.Stop()

	for i, pv := range verdicts {
		if pv != nil {
			preBlocks[targets[i]] = pv
		}
	}
	return preBlocks
}
