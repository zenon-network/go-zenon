package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

func resolveExpectedChainID(b *Backend) uint64 {
	if b == nil {
		return 0
	}
	expected := b.params().ChainIdentifier()
	if b.MomentumPool != nil {
		if ms, rel := b.MomentumPool.GetFrontierMomentumStore(); ms != nil {
			if frontier, err := ms.FrontierHeader(); err == nil && frontier != nil && frontier.ChainIdentifier != 0 {
				expected = frontier.ChainIdentifier
			}
			rel()
		}
	}
	return expected
}

// formatPublishTxError converts a publishRawTransaction admission error into
// an *RPCError, aligning canonical refusal messages (P7-23, P7-35) and enriching
// stale-acknowledgement refusals with the offending enforced spork ID (P7-22).
func formatPublishTxError(b *Backend, blk *nom.AccountBlock, err error) *RPCError {
	rpcErr := toRPCError(err)
	if rpcErr == nil {
		return nil
	}
	if errors.Is(err, vmerr.ErrMChainIdentifierMismatch) || errors.Is(err, vmerr.ErrABChainIdentifierMismatch) {
		if blk != nil {
			if expected := resolveExpectedChainID(b); expected != 0 {
				return &RPCError{
					Code:    ErrCodeDefault,
					Message: fmt.Sprintf("the block has a different network Id (%d) from the node (%d)", blk.ChainIdentifier, expected),
				}
			}
		}
		return &RPCError{Code: ErrCodeDefault, Message: fmt.Sprintf("the block has a different network Id (%v)", err)}
	}
	if errors.Is(err, vmerr.ErrABTypeInvalidExternal) {
		return &RPCError{Code: ErrCodeDefault, Message: "can't apply BlockTypeContractSend"}
	}
	if !errors.Is(err, vmerr.ErrABMAStale) && !errors.Is(err, chain.ErrABMAStale) {
		return rpcErr
	}
	if b == nil || b.MomentumPool == nil || blk == nil {
		return rpcErr
	}
	ms, rel := b.MomentumPool.GetFrontierMomentumStore()
	if ms == nil {
		return rpcErr
	}
	defer rel()

	enforced, eErr := ms.EnforcedSporks()
	if eErr != nil || len(enforced) == 0 {
		return rpcErr
	}
	maH := blk.MomentumAcknowledged.Height
	var offending types.Hash
	var maxEnf uint64
	for _, rec := range enforced {
		if maH <= 1 || maH < rec.EnforcementHeight {
			if offending == types.ZeroHash || rec.EnforcementHeight > maxEnf {
				offending = rec.ID
				maxEnf = rec.EnforcementHeight
			}
		}
	}
	if offending == types.ZeroHash {
		if spIdx := b.MomentumPool.SporkIndex(); spIdx != nil {
			for _, rec := range enforced {
				if !spIdx.IsSporkActiveAt(maH, rec.ID) {
					offending = rec.ID
					break
				}
			}
		}
	}
	if offending == types.ZeroHash {
		offending = enforced[0].ID
	}
	if offending != types.ZeroHash && !strings.Contains(rpcErr.Message, offending.String()) {
		return &RPCError{
			Code:    rpcErr.Code,
			Message: fmt.Sprintf("%s (spork %s)", rpcErr.Message, offending.String()),
		}
	}
	return rpcErr
}

func requireMomentumStore(b *Backend) (*chain.MomentumStore, func(), error) {
	if b == nil || b.MomentumPool == nil {
		return nil, func() {}, &RPCError{Code: ErrCodeDefault, Message: "momentum pool unavailable"}
	}
	ms, rel := b.MomentumPool.GetFrontierMomentumStore()
	if ms == nil {
		return nil, func() {}, &RPCError{Code: ErrCodeDefault, Message: "momentum pool closed"}
	}
	return ms, rel, nil
}

func collectUncommittedAbove(ap *chain.AccountPool, addr types.Address, confirmedH uint64) []*nom.AccountBlock {
	if ap == nil {
		return nil
	}
	raw := ap.GetUncommittedAccountBlocksExpanded(addr)
	if len(raw) == 0 {
		return nil
	}
	out := make([]*nom.AccountBlock, 0, len(raw))
	for _, u := range raw {
		if u == nil || u.Height <= confirmedH {
			continue
		}
		out = append(out, u)
	}
	if len(out) <= 1 {
		return out
	}
	slices.SortFunc(out, func(a, b *nom.AccountBlock) int {
		if a.Height < b.Height {
			return -1
		}
		if a.Height > b.Height {
			return 1
		}
		return 0
	})
	dedup := out[:1]
	for _, u := range out[1:] {
		if u.Height == dedup[len(dedup)-1].Height {
			dedup[len(dedup)-1] = u
		} else {
			dedup = append(dedup, u)
		}
	}
	return dedup
}

type rpcDetailedMomentumRaw struct {
	Blocks   []json.RawMessage `json:"blocks"`
	Momentum json.RawMessage   `json:"momentum"`
}

type rpcDetailedMomentumListRaw struct {
	List  []rpcDetailedMomentumRaw `json:"list"`
	Count int                      `json:"count"`
	More  bool                     `json:"more,omitempty"`
}

const (
	maxOversizedMomentumCacheEntries = 64
	detailedMomentumEnvelopeOverhead = 64 // envelope overhead: {"list":[],"count":...,"more":true}
)

// detailedMomentumScanHook is an optional test-only callback invoked once per
// uncached momentum scan in ledger.getDetailedMomentumsByHeight (P7-49).
var detailedMomentumScanHook atomic.Pointer[func(height uint64, hash types.Hash)]

type oversizedMomentumEntry struct {
	height uint64
	hash   types.Hash
}

type detailedMomentumFlight struct {
	done      chan struct{}
	frontier  types.HashHeight
	item      rpcDetailedMomentumRaw
	itemSize  int
	oversized bool
	canceled  bool
	err       error
}

// oversizedMomentumCache is a small bounded LRU cache + per-(height, hash)
// single-flight deduplicator for confirmed momentums whose individual JSON
// encoding exceeds MaxDetailedMomentumResponseBytes (10,000,000 B). Every
// lookup validates against the live canonical m.Hash at m.Height and evicts
// stale entries on hash mismatch (reorg safety) (P7-40, P7-49).
type oversizedMomentumCache struct {
	mu       sync.Mutex
	maxCap   int
	entries  []oversizedMomentumEntry
	inFlight map[types.HashHeight]*detailedMomentumFlight
}

func newOversizedMomentumCache(maxCap int) *oversizedMomentumCache {
	if maxCap <= 0 {
		maxCap = maxOversizedMomentumCacheEntries
	}
	return &oversizedMomentumCache{
		maxCap:   maxCap,
		entries:  make([]oversizedMomentumEntry, 0, maxCap),
		inFlight: make(map[types.HashHeight]*detailedMomentumFlight, 4),
	}
}

func (c *oversizedMomentumCache) containsLocked(height uint64, hash types.Hash) bool {
	for i, e := range c.entries {
		if e.height != height {
			continue
		}
		if e.hash == hash {
			if i > 0 {
				copy(c.entries[1:i+1], c.entries[0:i])
				c.entries[0] = e
			}
			return true
		}
		// Canonical hash changed at height (reorg): invalidate stale entry.
		copy(c.entries[i:], c.entries[i+1:])
		c.entries = c.entries[:len(c.entries)-1]
		return false
	}
	return false
}

func (c *oversizedMomentumCache) recordLocked(height uint64, hash types.Hash) {
	for i, e := range c.entries {
		if e.height == height {
			e.hash = hash
			if i > 0 {
				copy(c.entries[1:i+1], c.entries[0:i])
			}
			c.entries[0] = e
			return
		}
	}
	if len(c.entries) < c.maxCap {
		c.entries = append(c.entries, oversizedMomentumEntry{})
	}
	copy(c.entries[1:], c.entries[:len(c.entries)-1])
	c.entries[0] = oversizedMomentumEntry{height: height, hash: hash}
}

func (c *oversizedMomentumCache) Contains(height uint64, hash types.Hash) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.containsLocked(height, hash)
}

func (c *oversizedMomentumCache) Record(height uint64, hash types.Hash) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recordLocked(height, hash)
}

func (c *oversizedMomentumCache) runLeader(
	ctx context.Context,
	key types.HashHeight,
	fl *detailedMomentumFlight,
	scanFn func() (rpcDetailedMomentumRaw, int, bool, error),
) (rpcDetailedMomentumRaw, int, bool, bool, error) {
	completed := false
	defer func() {
		if !completed {
			c.mu.Lock()
			delete(c.inFlight, key)
			fl.canceled = true
			close(fl.done)
			c.mu.Unlock()
		}
	}()

	if hook := detailedMomentumScanHook.Load(); hook != nil {
		(*hook)(key.Height, key.Hash)
	}
	resItem, resSize, resOversized, resErr := scanFn()

	c.mu.Lock()
	delete(c.inFlight, key)
	if resErr != nil && ctx != nil && ctx.Err() != nil && errors.Is(resErr, ctx.Err()) {
		fl.canceled = true
		fl.err = resErr
	} else {
		fl.item = resItem
		fl.itemSize = resSize
		fl.oversized = resOversized
		fl.err = resErr
		if resErr == nil && resOversized {
			c.recordLocked(key.Height, key.Hash)
		}
	}
	completed = true
	close(fl.done)
	c.mu.Unlock()

	return resItem, resSize, resOversized, true, resErr
}

// getOrScan returns cached oversized status or deduplicates concurrent cold
// scans for the same canonical (height, hash) momentum. Waiters respect
// ctx.Done() without aborting the shared leader scan; if a leader stops due
// to its own cancelled context, live waiters transparently retry (P7-49).
func (c *oversizedMomentumCache) getOrScan(
	ctx context.Context,
	m *nom.Momentum,
	frontier types.HashHeight,
	scanFn func() (rpcDetailedMomentumRaw, int, bool, error),
) (rpcDetailedMomentumRaw, int, bool, bool, error) {
	key := types.HashHeight{Height: m.Height, Hash: m.Hash}
	for {
		if ctx != nil && ctx.Err() != nil {
			return rpcDetailedMomentumRaw{}, 0, false, false, ctx.Err()
		}

		c.mu.Lock()
		if c.containsLocked(m.Height, m.Hash) {
			c.mu.Unlock()
			return rpcDetailedMomentumRaw{}, 0, true, true, nil
		}
		if fl, ok := c.inFlight[key]; ok {
			c.mu.Unlock()
			if ctx != nil {
				select {
				case <-fl.done:
				case <-ctx.Done():
					return rpcDetailedMomentumRaw{}, 0, false, false, ctx.Err()
				}
			} else {
				<-fl.done
			}
			if fl.canceled {
				continue
			}
			if fl.err != nil {
				return rpcDetailedMomentumRaw{}, 0, false, false, fl.err
			}
			if fl.oversized {
				return rpcDetailedMomentumRaw{}, 0, true, true, nil
			}
			if fl.frontier == frontier {
				return fl.item, fl.itemSize, false, true, nil
			}
			return rpcDetailedMomentumRaw{}, 0, false, false, nil
		}

		fl := &detailedMomentumFlight{
			done:     make(chan struct{}),
			frontier: frontier,
		}
		c.inFlight[key] = fl
		c.mu.Unlock()

		return c.runLeader(ctx, key, fl, scanFn)
	}
}

func encodeDetailedMomentum(
	ctx context.Context,
	ms *chain.MomentumStore,
	fmtCache *accountBlockFormatCache,
	m *nom.Momentum,
	baseUsedBytes int,
) (rpcDetailedMomentumRaw, int, bool, error) {
	const (
		dmPrefix = `{"blocks":[`
		dmMid    = `],"momentum":`
		dmSuffix = `}`
	)
	if ctx != nil && ctx.Err() != nil {
		return rpcDetailedMomentumRaw{}, 0, false, ctx.Err()
	}
	momJSON, err := json.Marshal(ToRPCMomentum(m))
	if err != nil {
		return rpcDetailedMomentumRaw{}, 0, false, err
	}
	momConf := fmtCache.confirmationForMomentum(m)

	itemOverhead := len(dmPrefix) + len(dmMid) + len(momJSON) + len(dmSuffix)
	if baseUsedBytes+itemOverhead > MaxDetailedMomentumResponseBytes {
		return rpcDetailedMomentumRaw{}, 0, true, nil
	}

	// Keep per-block JSON slices (capped small initial capacity) rather than
	// a single doubling bytes.Buffer so aborting at 10 MB never spikes past ~11 MB!
	blocksJSON := make([]json.RawMessage, 0, min(len(m.Content), 64))
	blocksBytes := 0
	for idx, hdr := range m.Content {
		if ctx != nil && ctx.Err() != nil {
			return rpcDetailedMomentumRaw{}, 0, false, ctx.Err()
		}
		blk, err := ms.GetAccountStore(hdr.Address).ByHeight(hdr.Height)
		if err != nil {
			return rpcDetailedMomentumRaw{}, 0, false, err
		}
		if blk == nil || blk.Hash != hdr.Hash {
			return rpcDetailedMomentumRaw{}, 0, false, fmt.Errorf("rpc: missing confirmed account block %s@%d (%s)", hdr.Address, hdr.Height, hdr.Hash)
		}
		rpcBlk := fmtCache.formatBlock(blk, momConf, true)
		blkJSON, err := json.Marshal(rpcBlk)
		if err != nil {
			return rpcDetailedMomentumRaw{}, 0, false, err
		}
		blkComma := 0
		if idx > 0 {
			blkComma = 1
		}
		if baseUsedBytes+itemOverhead+blocksBytes+blkComma+len(blkJSON) > MaxDetailedMomentumResponseBytes {
			return rpcDetailedMomentumRaw{}, 0, true, nil
		}
		blocksJSON = append(blocksJSON, json.RawMessage(blkJSON))
		blocksBytes += blkComma + len(blkJSON)
	}

	return rpcDetailedMomentumRaw{
		Blocks:   blocksJSON,
		Momentum: json.RawMessage(momJSON),
	}, itemOverhead + blocksBytes, false, nil
}

// ledgerAPIOptions carries per-server ledger namespace limits.
type ledgerAPIOptions struct {
	publish publishAdmissionLimits
}

// publishAdmissionLimits bounds how ledger.publishRawTransaction waits out
// momentum reorg windows (LUP-196): maxWait is ONE end-to-end parking budget
// shared by all re-validation attempts of a publish, and parkSlots caps how
// many publishes may be parked at once (the rest fail fast), so a reorg stall
// can neither outlive the HTTP write deadline nor tie up every HTTP/WS call
// slot.
type publishAdmissionLimits struct {
	maxWait   time.Duration
	parkSlots chan struct{}
}

func newPublishAdmissionLimits(maxWait time.Duration, maxParked int) publishAdmissionLimits {
	if maxWait <= 0 {
		maxWait = DefaultPublishReorgWaitBudget
	}
	if maxParked <= 0 {
		maxParked = DefaultMaxParkedPublishes
	}
	return publishAdmissionLimits{
		maxWait:   maxWait,
		parkSlots: make(chan struct{}, maxParked),
	}
}

// publishRawTransaction runs the state-dependent refusal precedence checks
// AND the insertion of ledger.publishRawTransaction inside ONE AccountPool
// admission attempt (LUP-196): every chain read (expected chain id, token
// existence, the negative-amount verifier probe, validation) happens under the
// attempt's reorg ticket, so a verdict reached against transient reorg state
// (e.g. "data non existent" for a token rolled back by a losing side chain) is
// discarded and the whole publish re-runs after the window. Both backend paths
// share this: the fallback inserts with the attempt's admit directly, and the
// SubmitTx path (node mempool) joins the attempt via ContextWithAdmission.
func publishRawTransaction(ctx context.Context, b *Backend, limits publishAdmissionLimits, blk *nom.AccountBlock, negativeAmount bool) error {
	if b.AccountPool == nil {
		// No AccountPool (and hence no reorg fence) to coordinate with.
		return publishRawTransactionAttempt(ctx, b, blk, negativeAmount, nil)
	}
	admitErr := b.AccountPool.AdmitAccountBlockTransactionWith(ctx, chain.AdmissionWaitPolicy{
		MaxWait:   limits.maxWait,
		ParkSlots: limits.parkSlots,
	}, func(admit chain.AdmitFunc) error {
		return publishRawTransactionAttempt(ctx, b, blk, negativeAmount, admit)
	})
	if admitErr == nil {
		return nil
	}
	// Attempt verdicts are always already-formatted *RPCErrors; fence verdicts
	// (reorg in progress, park budget/slots exhausted, ctx ended, admissions
	// halted) never are, and still need formatting.
	var rpcErr *RPCError
	if errors.As(admitErr, &rpcErr) {
		return rpcErr
	}
	return formatPublishTxError(b, blk, admitErr)
}

// publishRawTransactionAttempt is one attempt of publishRawTransaction. admit
// is nil only when b has no AccountPool.
func publishRawTransactionAttempt(ctx context.Context, b *Backend, blk *nom.AccountBlock, negativeAmount bool, admit chain.AdmitFunc) error {
	// Resolve expectedChainID and token existence under a short-lived MomentumStore
	// snapshot before running refusal precedence checks and admission.
	expectedChainID := b.params().ChainIdentifier()
	var unknownToken bool
	if b.MomentumPool != nil {
		ms, rel, err := requireMomentumStore(b)
		if err != nil {
			return err
		}
		if frontier, fErr := ms.FrontierHeader(); fErr == nil && frontier != nil && frontier.ChainIdentifier != 0 {
			expectedChainID = frontier.ChainIdentifier
		}
		if blk.TokenStandard != types.ZeroTokenStandard {
			vctx, vErr := b.contractVmContext(ms, types.TokenContract)
			var known bool
			if vErr == nil {
				if ti, tErr := token.GetTokenInfo(vctx, blk.TokenStandard); tErr == nil && ti != nil {
					known = true
				}
			}
			unknownToken = !known
		}
		rel()
	} else if blk.TokenStandard != types.ZeroTokenStandard {
		unknownToken = true
	}

	// P7-35 & P7-36 canonical refusal precedence order:
	//   1. Non-zero wrong chainIdentifier (chainIdentifier == 0 flows to verifier -> "momentum chain-identifier is missing")
	if blk.ChainIdentifier != 0 && expectedChainID != 0 && blk.ChainIdentifier != expectedChainID {
		return &RPCError{
			Code:    ErrCodeDefault,
			Message: fmt.Sprintf("the block has a different network Id (%d) from the node (%d)", blk.ChainIdentifier, expectedChainID),
		}
	}
	//   2. Embedded contract address
	if types.IsEmbeddedAddress(blk.Address) {
		return &RPCError{Code: ErrCodeDefault, Message: "cannot publish a block for an embedded contract address"}
	}
	//   3. Unknown token standard
	if unknownToken {
		return &RPCError{Code: ErrCodeDefault, Message: vmerr.ErrDataNonExistent.Error()}
	}
	//   4. BlockTypeContractSend only (BlockTypeContractReceive flows to verifier -> "account-block type is not suitable for user-blocks")
	if blk.BlockType == nom.BlockTypeContractSend {
		return &RPCError{Code: ErrCodeDefault, Message: "can't apply BlockTypeContractSend"}
	}
	//   5. Verifier stage: handle deferred negative amount (P7-36 B-10, P7-41) after
	//      earlier verifier checks (height/previous incl. first-descendant anchor,
	//      MA!=0, version, chainId==0, blockType) run in canonical verifier order,
	//      with negative amount winning over ErrABDescendantMustBeZero.
	if negativeAmount {
		if b.MomentumPool != nil {
			probe := blk.Copy()
			probe.Amount = common.Uint256{0, 0, 0, uint64(1) << 63}
			vctx := verifier.NewPoolContext(b.MomentumPool, b.AccountPool, b.params())
			if err := verifier.VerifyAccountBlock(vctx, probe, true); err != nil {
				if errors.Is(err, vmerr.ErrABAmountTooBig) || errors.Is(err, vmerr.ErrABDescendantMustBeZero) {
					return &RPCError{Code: ErrCodeDefault, Message: vmerr.ErrABAmountNegative.Error()}
				}
				return formatPublishTxError(b, blk, err)
			}
		}
		return &RPCError{Code: ErrCodeDefault, Message: vmerr.ErrABAmountNegative.Error()}
	}

	if b.SubmitTx != nil {
		submitCtx := ctx
		if admit != nil {
			// The node mempool admission (ProtocolManager.AdmitAccountBlock)
			// joins this attempt, so its validation and insert share the
			// ticket that covered the checks above.
			submitCtx = b.AccountPool.ContextWithAdmission(ctx, admit)
		}
		if err := b.SubmitTx(submitCtx, blk); err != nil {
			if errors.Is(err, chain.ErrBlockAlreadyInPool) {
				return nil
			}
			return formatPublishTxError(b, blk, err)
		}
		return nil
	}

	if b.Supervisor == nil || admit == nil || b.MomentumPool == nil {
		return &RPCError{Code: ErrCodeDefault, Message: "transaction submission unavailable"}
	}
	ms, rel, err := requireMomentumStore(b)
	if err != nil {
		return err
	}
	defer rel()

	vctx := verifier.NewPoolContext(b.MomentumPool, b.AccountPool, b.params())
	tx, err := b.Supervisor.ApplyBlock(vctx, blk, supervisor.ApplyOptions{
		StrictPoW:            true,
		ContractReceiveRules: true,
		External:             true,
		MomentumStore:        ms,
		StoreLoader:          b.MomentumPool.GetMomentumStoreAt,
	})
	if err != nil {
		return formatPublishTxError(b, blk, err)
	}
	isDP := false
	pF, pW := pow.MinResourcePrice, pow.MinResourcePrice
	if frontier, fErr := ms.FrontierHeader(); fErr == nil && frontier != nil {
		isDP = b.MomentumPool.SporkIndex().IsSporkActiveAt(frontier.Height, types.DynamicPlasmaSpork)
		pF, pW = pow.ActivePrices(frontier.Version, frontier.NextFusionPrice, frontier.NextWorkPrice)
	}
	if err := admit(tx, isDP, pF, pW); err != nil {
		if errors.Is(err, chain.ErrBlockAlreadyInPool) {
			return nil
		}
		return formatPublishTxError(b, blk, err)
	}
	return nil
}

type ledgerAPI struct {
	b                 *Backend
	subs              *SubscriptionManager
	opts              ledgerAPIOptions
	oversizedMomCache *oversizedMomentumCache
}

func registerLedgerAPI(d *Dispatcher, b *Backend, subs *SubscriptionManager, opts ledgerAPIOptions) {
	d.RegisterModule("ledger")
	api := &ledgerAPI{
		b:                 b,
		subs:              subs,
		opts:              opts,
		oversizedMomCache: newOversizedMomentumCache(maxOversizedMomentumCacheEntries),
	}
	d.RegisterMethod("ledger.string", api.apiString)
	d.RegisterMethod("ledger.publishRawTransaction", api.publishRawTransaction)
	d.RegisterMethod("ledger.getUnconfirmedBlocksByAddress", api.getUnconfirmedBlocksByAddress)
	d.RegisterMethod("ledger.getFrontierAccountBlock", api.getFrontierAccountBlock)
	d.RegisterMethod("ledger.getAccountBlockByHash", api.getAccountBlockByHash)
	d.RegisterMethod("ledger.getAccountBlocksByHeight", api.getAccountBlocksByHeight)
	d.RegisterMethod("ledger.getAccountBlocksByPage", api.getAccountBlocksByPage)
	d.RegisterMethod("ledger.getAccountInfoByAddress", api.getAccountInfoByAddress)
	d.RegisterMethod("ledger.getUnreceivedBlocksByAddress", api.getUnreceivedBlocksByAddress)
	d.RegisterMethod("ledger.getFrontierMomentum", api.getFrontierMomentum)
	d.RegisterMethod("ledger.getMomentumBeforeTime", api.getMomentumBeforeTime)
	d.RegisterMethod("ledger.getMomentumByHash", api.getMomentumByHash)
	d.RegisterMethod("ledger.getMomentumsByHeight", api.getMomentumsByHeight)
	d.RegisterMethod("ledger.getMomentumsByPage", api.getMomentumsByPage)
	d.RegisterMethod("ledger.getDetailedMomentumsByHeight", api.getDetailedMomentumsByHeight)
	d.RegisterMethod("ledger.subscribe", api.subscribe)
	d.RegisterMethod("ledger.unsubscribe", api.unsubscribe)
}

// 1. ledger.string([]) -> "LedgerApi"
func (api *ledgerAPI) apiString(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	return "LedgerApi", nil
}

//  2. ledger.publishRawTransaction([block: AccountBlock]) -> null
//     Enforces: non-null, !IsEmbeddedAddress, empty DescendantBlocks,
//     user block type, known ZTS, matching chain id, <=77 digits, <=10,000 depth,
//     <=10,000 blocks in the descendant tree (root included).
func (api *ledgerAPI) publishRawTransaction(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 0, 1)
	if err != nil {
		return nil, err
	}
	if len(params) == 0 {
		// P7-32: ledger.publishRawTransaction([]) returns -32000.
		return nil, &RPCError{Code: ErrCodeDefault, Message: "account block must not be null"}
	}
	blk, negativeAmount, err := parseIncomingAccountBlockJSON(params[0])
	if err != nil {
		return nil, err
	}
	if err := publishRawTransaction(ctx, api.b, api.opts.publish, blk, negativeAmount); err != nil {
		return nil, err
	}
	return nil, nil
}

// 3. ledger.getUnconfirmedBlocksByAddress([address, pageIndex, pageSize])
func (api *ledgerAPI) getUnconfirmedBlocksByAddress(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 3, 3)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	pageIndex, pageSize, err := decodePageParams(params, 1, MaxPageSize)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	var all []*nom.AccountBlock
	if api.b.AccountPool != nil {
		all = api.b.AccountPool.GetUncommittedAccountBlocksExpanded(addr)
	}
	paged, _ := paginateSlice(all, pageIndex, pageSize)
	fmtCache := newAccountBlockFormatCache(ms, api.b.params())
	list := make([]*RPCAccountBlock, 0, len(paged))
	for _, blk := range paged {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		list = append(list, fmtCache.formatBlock(blk, nil, true))
	}
	return RPCAccountBlockList{
		List:  list,
		Count: len(all),
		More:  false,
	}, nil
}

// 4. ledger.getFrontierAccountBlock([address]) -> AccountBlock | null (includes uncommitted!)
func (api *ledgerAPI) getFrontierAccountBlock(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	var blk *nom.AccountBlock
	if api.b.AccountPool != nil {
		as, asRel := api.b.AccountPool.GetFrontierAccountStore(addr)
		if as != nil {
			blk, err = as.Frontier()
			asRel()
			if err != nil {
				return nil, err
			}
		}
	} else {
		blk, err = ms.GetAccountStore(addr).Frontier()
		if err != nil {
			return nil, err
		}
	}
	if blk == nil {
		return nil, nil
	}
	return ToRPCAccountBlock(blk, ms, api.b.params(), true), nil
}

// 5. ledger.getAccountBlockByHash([blockHash]) -> AccountBlock | null (committed only!)
func (api *ledgerAPI) getAccountBlockByHash(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	h, err := decodeHashArg(params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	blk, err := ms.GetAccountBlockByHash(h)
	if err != nil {
		return nil, err
	}
	if blk == nil {
		return nil, nil
	}
	return ToRPCAccountBlock(blk, ms, api.b.params(), true), nil
}

//  6. ledger.getAccountBlocksByHeight([address, height, count]) -> ascending, height>=1, count<=1024
//     P7-28: includes uncommitted AccountPool blocks above the confirmed account frontier.
func (api *ledgerAPI) getAccountBlocksByHeight(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 3, 3)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	height, err := decodeArg[uint64](params, 1)
	if err != nil {
		return nil, err
	}
	count, err := decodeArg[uint64](params, 2)
	if err != nil {
		return nil, err
	}
	if height < 1 {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "height must be >= 1"}
	}
	if count > MaxPageSize {
		return nil, &RPCError{Code: ErrCodeDefault, Message: fmt.Sprintf("count %d exceeds max %d", count, MaxPageSize)}
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	as := ms.GetAccountStore(addr)
	id, err := as.Identifier()
	if err != nil {
		return nil, err
	}
	confirmedH := id.Height
	uncommitted := collectUncommittedAbove(api.b.AccountPool, addr, confirmedH)
	totalH := confirmedH + uint64(len(uncommitted))

	var blocks []*nom.AccountBlock
	if count > 0 {
		var endH uint64
		if count-1 > math.MaxUint64-height {
			endH = math.MaxUint64
		} else {
			endH = height + count - 1
		}
		if height <= confirmedH {
			confWant := min(count, confirmedH-height+1)
			confBlocks, err := as.MoreByHeight(height, confWant)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, confBlocks...)
		}
		for _, u := range uncommitted {
			if u.Height < height {
				continue
			}
			if u.Height > endH {
				break
			}
			blocks = append(blocks, u)
		}
	}

	fmtCache := newAccountBlockFormatCache(ms, api.b.params())
	list := make([]*RPCAccountBlock, 0, len(blocks))
	for _, blk := range blocks {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		list = append(list, fmtCache.formatBlock(blk, nil, true))
	}
	return RPCAccountBlockList{
		List:  list,
		Count: int(totalH),
		More:  false,
	}, nil
}

//  7. ledger.getAccountBlocksByPage([address, pageIndex, pageSize]) -> newest-first, pageSize<=1024
//     P7-28: includes uncommitted AccountPool blocks above the confirmed account frontier.
func (api *ledgerAPI) getAccountBlocksByPage(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 3, 3)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	pageIndex, pageSize, err := decodePageParams(params, 1, MaxPageSize)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	as := ms.GetAccountStore(addr)
	id, err := as.Identifier()
	if err != nil {
		return nil, err
	}
	confirmedH := id.Height
	uncommitted := collectUncommittedAbove(api.b.AccountPool, addr, confirmedH)
	totalH := confirmedH + uint64(len(uncommitted))
	if totalH == 0 || pageSize == 0 {
		return RPCAccountBlockList{List: []*RPCAccountBlock{}, Count: int(totalH), More: false}, nil
	}
	offset := uint64(pageIndex) * uint64(pageSize)
	if offset >= totalH {
		return RPCAccountBlockList{List: []*RPCAccountBlock{}, Count: int(totalH), More: false}, nil
	}
	top := totalH - offset
	var low uint64 = 1
	if top > uint64(pageSize) {
		low = top - uint64(pageSize) + 1
	}

	blocks := make([]*nom.AccountBlock, 0, int(top-low+1))
	if top > confirmedH && len(uncommitted) > 0 {
		uHigh := int(top - confirmedH - 1)
		if uHigh >= len(uncommitted) {
			uHigh = len(uncommitted) - 1
		}
		uLowPos := max(low, confirmedH+1)
		uLow := int(uLowPos - confirmedH - 1)
		for i := uHigh; i >= uLow; i-- {
			blocks = append(blocks, uncommitted[i])
		}
	}
	if low <= confirmedH {
		cTop := min(top, confirmedH)
		confBlocks, err := as.MoreByHeight(low, cTop-low+1)
		if err != nil {
			return nil, err
		}
		// Reverse ascending range [low..cTop] into newest-first [cTop..low].
		slices.Reverse(confBlocks)
		blocks = append(blocks, confBlocks...)
	}

	fmtCache := newAccountBlockFormatCache(ms, api.b.params())
	list := make([]*RPCAccountBlock, 0, len(blocks))
	for _, blk := range blocks {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		list = append(list, fmtCache.formatBlock(blk, nil, true))
	}
	more := low > 1
	return RPCAccountBlockList{
		List:  list,
		Count: int(totalH),
		More:  more,
	}, nil
}

// 8. ledger.getAccountInfoByAddress([address]) -> confirmed + uncommitted frontier
func (api *ledgerAPI) getAccountInfoByAddress(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	var as *chain.AccountStore
	if api.b.AccountPool != nil {
		as, err = api.b.AccountPool.FrontierAccountStoreOverMomentumStoreErr(ms, addr)
		if err != nil {
			return nil, err
		}
	}
	if as == nil {
		as = ms.GetAccountStore(addr)
	}

	id, err := as.Identifier()
	if err != nil {
		return nil, err
	}
	balMap, err := as.GetBalanceMap()
	if err != nil {
		return nil, err
	}
	tokCtx, err := api.b.contractVmContext(ms, types.TokenContract)
	if err != nil {
		return nil, err
	}
	infoMap := make(map[string]*RPCBalanceInfoEntry, len(balMap))
	for zts, bal := range balMap {
		if zts == types.ZeroTokenStandard {
			continue
		}
		ti, tErr := token.GetTokenInfo(tokCtx, zts)
		if errors.Is(tErr, vmerr.ErrDataNonExistent) {
			continue
		}
		if tErr != nil {
			return nil, tErr
		}
		if ti == nil {
			continue
		}
		infoMap[zts.String()] = &RPCBalanceInfoEntry{
			Token:   toRPCToken(ti),
			Balance: AmountJSON(bal),
		}
	}
	return RPCAccountInfo{
		Address:       addr.String(),
		AccountHeight: id.Height,
		BalanceInfo:   infoMap,
	}, nil
}

//  9. ledger.getUnreceivedBlocksByAddress([address, pageIndex, pageSize])
//     Caps: pageSize <= 50, pageIndex*pageSize < 10,000!
//     P7-03: excludes send hashes already received by uncommitted AccountPool blocks.
func (api *ledgerAPI) getUnreceivedBlocksByAddress(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 3, 3)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	pageIndex, pageSize, err := decodePageParams(params, 1, MaxUnreceivedPageSize)
	if err != nil {
		return nil, err
	}
	if uint64(pageIndex)*uint64(pageSize) >= MaxUnreceivedOffset {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "pageIndex * pageSize must be < 10000"}
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	mbox := ms.GetAccountMailbox(addr)

	// Collect FromBlockHash of any uncommitted receive blocks for addr in AccountPool.
	var uncommittedReceived map[types.Hash]struct{}
	if api.b.AccountPool != nil {
		if uncommitted := api.b.AccountPool.GetUncommittedAccountBlocksByAddress(addr); len(uncommitted) > 0 {
			addRecv := func(h types.Hash) {
				if h == types.ZeroHash {
					return
				}
				if uncommittedReceived == nil {
					uncommittedReceived = make(map[types.Hash]struct{}, len(uncommitted))
				}
				uncommittedReceived[h] = struct{}{}
			}
			for _, u := range uncommitted {
				if u == nil {
					continue
				}
				addRecv(u.FromBlockHash)
				for _, d := range u.DescendantBlocks {
					if d != nil {
						addRecv(d.FromBlockHash)
					}
				}
			}
		}
	}

	// Count how many uncommitted receive hashes are still pending in mbox.
	var excludedCount uint64
	for h := range uncommittedReceived {
		pending, pErr := mbox.IsPending(h)
		if pErr != nil {
			return nil, pErr
		}
		if pending {
			excludedCount++
		}
	}

	var hashes []types.Hash
	var total uint64
	if excludedCount == 0 {
		hashes, total, err = mbox.GetPendingHashes(pageIndex, pageSize)
		if err != nil {
			return nil, err
		}
	} else {
		offset := uint64(pageIndex) * uint64(pageSize)
		if pageSize == 0 {
			_, rawTotal, pErr := mbox.GetPendingHashes(0, 0)
			if pErr != nil {
				return nil, pErr
			}
			if rawTotal > excludedCount {
				total = rawTotal - excludedCount
			}
		} else {
			needRaw := offset + uint64(pageSize) + excludedCount
			if needRaw > math.MaxUint32 {
				needRaw = math.MaxUint32
			}
			rawHashes, rawTotal, pErr := mbox.GetPendingHashes(0, uint32(needRaw))
			if pErr != nil {
				return nil, pErr
			}
			if rawTotal > excludedCount {
				total = rawTotal - excludedCount
			}
			var seen uint64
			end := offset + uint64(pageSize)
			hashes = make([]types.Hash, 0, min(int(pageSize), len(rawHashes)))
			for _, h := range rawHashes {
				if _, skip := uncommittedReceived[h]; skip {
					continue
				}
				if seen >= offset && seen < end {
					hashes = append(hashes, h)
				}
				seen++
				if seen >= end {
					break
				}
			}
		}
	}

	fmtCache := newAccountBlockFormatCache(ms, api.b.params())
	list := make([]*RPCAccountBlock, 0, len(hashes))
	for _, h := range hashes {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		blk, bErr := ms.GetAccountBlockByHash(h)
		if bErr == nil && blk != nil {
			list = append(list, fmtCache.formatBlock(blk, nil, false))
		}
	}
	more := pageSize > 0 && (uint64(pageIndex)+1)*uint64(pageSize) < total
	return RPCAccountBlockList{
		List:  list,
		Count: int(total),
		More:  more,
	}, nil
}

// 10. ledger.getFrontierMomentum([]) -> canonical head
func (api *ledgerAPI) getFrontierMomentum(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	m, err := ms.Frontier()
	if err != nil {
		return nil, err
	}
	return ToRPCMomentum(m), nil
}

// 11. ledger.getMomentumBeforeTime([timestamp: int64]) -> strictly < timestamp | null
func (api *ledgerAPI) getMomentumBeforeTime(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	ts, err := decodeArg[int64](params, 0)
	if err != nil {
		return nil, err
	}
	// Guard <= 0 and Go time.Unix(ts, 0) int64 internal-epoch wraparound
	// (e.g. ts == math.MaxInt64 wraps below Unix epoch -> null, P7-19).
	if ts <= 0 || time.Unix(ts, 0).Before(time.Unix(0, 0)) {
		return nil, nil
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	m, err := ms.GetMomentumBeforeTime(uint64(ts))
	if err != nil {
		return nil, err
	}
	if m == nil || int64(m.TimestampUnix) >= ts {
		return nil, nil
	}
	return ToRPCMomentum(m), nil
}

// 12. ledger.getMomentumByHash([hash]) -> canonical only | null
func (api *ledgerAPI) getMomentumByHash(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	h, err := decodeHashArg(params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	m, err := ms.ByHash(h)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, nil
	}
	return ToRPCMomentum(m), nil
}

// 13. ledger.getMomentumsByHeight([height, count]) -> height>=1, count<=1024, ascending
func (api *ledgerAPI) getMomentumsByHeight(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 2, 2)
	if err != nil {
		return nil, err
	}
	height, err := decodeArg[uint64](params, 0)
	if err != nil {
		return nil, err
	}
	count, err := decodeArg[uint64](params, 1)
	if err != nil {
		return nil, err
	}
	if height < 1 {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "height must be >= 1"}
	}
	if count > MaxPageSize {
		return nil, &RPCError{Code: ErrCodeDefault, Message: fmt.Sprintf("count %d exceeds max %d", count, MaxPageSize)}
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	frontier, err := ms.Identifier()
	if err != nil {
		return nil, err
	}
	list := make([]*RPCMomentum, 0, min(count, 64))
	for i := uint64(0); i < count && height+i <= frontier.Height; i++ {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		m, err := ms.ByHeight(height + i)
		if err != nil {
			return nil, err
		}
		if m == nil {
			break
		}
		list = append(list, ToRPCMomentum(m))
	}
	return RPCMomentumList{
		List:  list,
		Count: int(frontier.Height),
	}, nil
}

// 14. ledger.getMomentumsByPage([pageIndex, pageSize]) -> newest-first, pageSize<=1024
func (api *ledgerAPI) getMomentumsByPage(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 2, 2)
	if err != nil {
		return nil, err
	}
	pageIndex, pageSize, err := decodePageParams(params, 0, MaxPageSize)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	frontier, err := ms.Identifier()
	if err != nil {
		return nil, err
	}
	totalH := frontier.Height
	if totalH == 0 || pageSize == 0 {
		return RPCMomentumList{List: []*RPCMomentum{}, Count: int(totalH)}, nil
	}
	offset := uint64(pageIndex) * uint64(pageSize)
	if offset >= totalH {
		return RPCMomentumList{List: []*RPCMomentum{}, Count: int(totalH)}, nil
	}
	top := totalH - offset
	list := make([]*RPCMomentum, 0, pageSize)
	for i := uint64(0); i < uint64(pageSize) && top > i; i++ {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		m, err := ms.ByHeight(top - i)
		if err != nil {
			return nil, err
		}
		if m == nil {
			break
		}
		list = append(list, ToRPCMomentum(m))
	}
	return RPCMomentumList{
		List:  list,
		Count: int(totalH),
	}, nil
}

//  15. ledger.getDetailedMomentumsByHeight([height, count])
//     height>=1, count<=1024, streaming 10,000,000 B cap with `more?: true`
//     (omitempty when false!), pairedAccountBlock populated (P7-25, P7-27, P7-24).
func (api *ledgerAPI) getDetailedMomentumsByHeight(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 2, 2)
	if err != nil {
		return nil, err
	}
	height, err := decodeArg[uint64](params, 0)
	if err != nil {
		return nil, err
	}
	count, err := decodeArg[uint64](params, 1)
	if err != nil {
		return nil, err
	}
	if height < 1 {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "height must be >= 1"}
	}
	if count > MaxPageSize {
		return nil, &RPCError{Code: ErrCodeDefault, Message: fmt.Sprintf("count %d exceeds max %d", count, MaxPageSize)}
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()

	frontier, err := ms.Identifier()
	if err != nil {
		return nil, err
	}

	fmtCache := newAccountBlockFormatCache(ms, api.b.params())
	encodedItems := make([]rpcDetailedMomentumRaw, 0, min(count, 64))
	usedBytes := detailedMomentumEnvelopeOverhead
	more := false

	for i := uint64(0); i < count && height+i <= frontier.Height; i++ {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		m, err := ms.ByHeight(height + i)
		if err != nil {
			return nil, err
		}
		if m == nil {
			break
		}
		listComma := 0
		if len(encodedItems) > 0 {
			listComma = 1
		}
		// P7-40 & P7-49: single-flight deduplicated scan + bounded LRU cache
		// keyed by canonical (m.Height, m.Hash) so a cold 256-concurrent burst
		// scans an oversized momentum only once.
		item, itemSize, oversized, reusable, err := api.oversizedMomCache.getOrScan(ctx, m, frontier, func() (rpcDetailedMomentumRaw, int, bool, error) {
			return encodeDetailedMomentum(ctx, ms, fmtCache, m, detailedMomentumEnvelopeOverhead)
		})
		if err != nil {
			return nil, err
		}
		if oversized {
			if len(encodedItems) == 0 {
				return nil, &RPCError{
					Code:    ErrCodeDefault,
					Message: "detailed momentum exceeds the response size limit",
				}
			}
			more = true
			break
		}
		if !reusable {
			var exceeded bool
			item, itemSize, exceeded, err = encodeDetailedMomentum(ctx, ms, fmtCache, m, usedBytes+listComma)
			if err != nil {
				return nil, err
			}
			if exceeded {
				if len(encodedItems) == 0 {
					api.oversizedMomCache.Record(m.Height, m.Hash)
					return nil, &RPCError{
						Code:    ErrCodeDefault,
						Message: "detailed momentum exceeds the response size limit",
					}
				}
				more = true
				break
			}
		} else if usedBytes+listComma+itemSize > MaxDetailedMomentumResponseBytes {
			more = true
			break
		}

		encodedItems = append(encodedItems, item)
		usedBytes += listComma + itemSize
	}
	return rpcDetailedMomentumListRaw{
		List:  encodedItems,
		Count: int(frontier.Height),
		More:  more,
	}, nil
}

// 16. ledger.subscribe([stream, ...args]) -> WS ONLY (-32000 on HTTP; -32601 on unknown stream!)
func (api *ledgerAPI) subscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	wc, ok := wsConnFromContext(ctx)
	if !ok {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "notifications not supported on HTTP"}
	}
	if api.subs == nil {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "subscriptions unavailable"}
	}
	params, err := decodeParams(raw, 1, 2)
	if err != nil {
		return nil, err
	}
	stream, err := decodeArg[string](params, 0)
	if err != nil {
		return nil, err
	}
	var addr types.Address
	switch stream {
	case SubStreamMomentums, SubStreamAllAccountBlocks:
		if len(params) != 1 {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: "too many arguments, want at most 1"}
		}
	case SubStreamAccountBlocksByAddr, SubStreamUnreceivedBlocksAddr:
		if len(params) != 2 {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: "too few arguments, want at least 2"}
		}
		addr, err = decodeAddressArg(params, 1)
		if err != nil {
			return nil, err
		}
	default:
		// LUP-199: bound the echoed client-supplied stream name.
		return nil, &RPCError{Code: ErrCodeMethodNotFound, Message: fmt.Sprintf("the subscription %s does not exist/is not available", truncateForEcho(stream, maxEchoBytes))}
	}
	return api.subs.Subscribe(wc.id, stream, addr, wc.enqueueSub)
}

// 17. ledger.unsubscribe([id]) -> WS ONLY (-32602 on bad params even over HTTP; -32000 on HTTP with valid string or unknown sub ID!)
func (api *ledgerAPI) unsubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	id, err := decodeArg[string](params, 0)
	if err != nil {
		return nil, err
	}
	wc, ok := wsConnFromContext(ctx)
	if !ok {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "notifications not supported on HTTP"}
	}
	if api.subs == nil {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "subscriptions unavailable"}
	}
	if !api.subs.Unsubscribe(wc.id, id) {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "subscription not found"}
	}
	return true, nil
}
