package protocol

import (
	"bytes"
	"context"
	"slices"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Bounded re-broadcast parameters for stuck price-eligible uncommitted user blocks.
const (
	// RebroadcastMinPendingMomentums is the minimum number of canonical momentums
	// a user block must stay uncommitted under Dynamic Plasma before periodic
	// re-broadcast triggers. On a Dynamic Plasma price decrease, previously
	// underpriced blocks admitted before the current momentum (or transitioning
	// from underpriced to price-eligible during cooldown) are re-broadcast
	// immediately without waiting for this threshold.
	RebroadcastMinPendingMomentums uint64 = 2

	// RebroadcastMinPendingMomentumsPreDP is the higher periodic age threshold
	// used before DynamicPlasmaSpork activates so ordinary pre-DP backlogs do not
	// churn redundant gossip.
	RebroadcastMinPendingMomentumsPreDP uint64 = 6

	// RebroadcastBaseCooldownMomentums is the initial per-block momentum cooldown
	// after its first re-broadcast attempt; subsequent attempts double up to
	// RebroadcastMaxCooldownMomentums.
	RebroadcastBaseCooldownMomentums uint64 = 3

	// RebroadcastMaxCooldownMomentums caps exponential backoff between repeated
	// re-broadcasts of the same uncommitted block.
	RebroadcastMaxCooldownMomentums uint64 = 24

	// MaxRebroadcastAttempts caps how many times a single uncommitted head block
	// is re-broadcast while it remains in AccountPool. Tracked directly on the
	// uncommitted entry so attempt budgets are never erased by cache eviction
	// regardless of uncommitted account count, and automatically reset if the
	// block is evicted and later resubmitted.
	MaxRebroadcastAttempts uint8 = 16

	// MaxRebroadcastBlocksPerAccount bounds the contiguous prefix of price-eligible
	// uncommitted blocks re-broadcast per user account in a single pass at default
	// Dynamic Plasma capacity (4.2M base plasma = 20 TPS). Scales proportionally
	// up to MaxRebroadcastHighTPSBlocksPerAccount when MaxBasePlasmaInMomentum is raised.
	MaxRebroadcastBlocksPerAccount = 8

	// MaxRebroadcastHighTPSBlocksPerAccount caps scaled per-account re-broadcast
	// depth when MaxBasePlasmaInMomentum exceeds DefaultMaxBasePlasmaInMomentum.
	MaxRebroadcastHighTPSBlocksPerAccount = 64

	// MaxRebroadcastBlocksPerPass caps total blocks re-broadcast across all
	// accounts in a single momentum pass at default capacity (4.2M base plasma).
	// Scales proportionally up to MaxRebroadcastHighTPSBlocksPerPass when
	// MaxBasePlasmaInMomentum is raised.
	MaxRebroadcastBlocksPerPass = 64

	// MaxRebroadcastHighTPSBlocksPerPass caps scaled total blocks re-broadcast
	// per momentum pass when MaxBasePlasmaInMomentum exceeds default 4.2M.
	MaxRebroadcastHighTPSBlocksPerPass = 1024

	// MaxRebroadcastBytesPerPass caps cumulative RLP wire bytes of blocks
	// re-broadcast in a single momentum pass at default capacity (scales up to
	// 4x = 1 MiB when MaxBasePlasmaInMomentum is raised, split across bounded
	// <= 64-block / 512 KiB TxMsg frames).
	MaxRebroadcastBytesPerPass = 256 * 1024

	// rebroadcastPeerQueueHeadroomDiv limits best-effort re-broadcast enqueues
	// to peers below 1/2 of BroadcastQueueMaxMsgs and BroadcastQueueMaxBytes.
	rebroadcastPeerQueueHeadroomDiv = 2
)

var rebroadcastPlasmaVarsKey = []byte{0x03}

func rebroadcastPassLimits(ms *chain.MomentumStore, params *common.ProtocolParams, isDP bool) (perAcct, perPass, maxBytes int) {
	perAcct = MaxRebroadcastBlocksPerAccount
	perPass = MaxRebroadcastBlocksPerPass
	maxBytes = MaxRebroadcastBytesPerPass
	if !isDP || ms == nil {
		return perAcct, perPass, maxBytes
	}
	vars := pow.DefaultPlasmaVariablesFromParams(params)
	if raw, ok, err := ms.GetAccountStore(types.PlasmaContract).GetStorage(rebroadcastPlasmaVarsKey); err == nil && ok && len(raw) > 0 {
		if decoded, decErr := pow.DecodeABI(raw); decErr == nil {
			vars = decoded
		}
	}
	if vars.MaxBasePlasmaInMomentum <= pow.DefaultMaxBasePlasmaInMomentum {
		return perAcct, perPass, maxBytes
	}
	scale := int(vars.MaxBasePlasmaInMomentum / pow.DefaultMaxBasePlasmaInMomentum)
	if scale < 1 {
		scale = 1
	}
	if scale > 16 {
		scale = 16
	}
	perAcct = min(MaxRebroadcastHighTPSBlocksPerAccount, MaxRebroadcastBlocksPerAccount*scale)
	perPass = min(MaxRebroadcastHighTPSBlocksPerPass, MaxRebroadcastBlocksPerPass*scale)
	byteScale := min(scale, 4)
	maxBytes = MaxRebroadcastBytesPerPass * byteScale
	return perAcct, perPass, maxBytes
}

type txRebroadcaster struct {
	mu         sync.Mutex // leaf lock: NEVER held across AccountPool, MomentumPool, or peerSet calls
	lastHeight uint64
	lastHash   types.Hash
	lastPF     uint64
	lastPW     uint64
	cursorAddr types.Address
	peerOffset uint64
}

func newTxRebroadcaster() *txRebroadcaster {
	return &txRebroadcaster{}
}

type rebroadcastMomentumListener struct {
	pm *ProtocolManager
}

func (l *rebroadcastMomentumListener) InsertMomentum(_ *nom.Momentum) {
	if l == nil || l.pm == nil || l.pm.ap == nil {
		return
	}
	// Lock-free O(1) fast path during bulk sync and on Pillar slots holding only
	// embedded AutoReceiver blocks.
	if !l.pm.ap.HasAnyUncommittedUserBlocks() {
		return
	}
	select {
	case l.pm.rebroadcastWake <- struct{}{}:
	default:
	}
}

func (l *rebroadcastMomentumListener) DeleteMomentum(_ *nom.Momentum) {}

func (pm *ProtocolManager) runTxRebroadcaster(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-pm.rebroadcastWake:
			if ctx.Err() != nil {
				return
			}
			pm.RebroadcastEligibleTxs()
		}
	}
}

func rebroadcastCooldown(attempts uint8) uint64 {
	if attempts == 0 {
		return 0
	}
	shift := attempts - 1
	if shift > 10 {
		shift = 10
	}
	cd := RebroadcastBaseCooldownMomentums << shift
	if cd > RebroadcastMaxCooldownMomentums {
		return RebroadcastMaxCooldownMomentums
	}
	return cd
}

func isHeadEligibleForRebroadcast(
	frontierHeight, admittedAt, minPending uint64,
	priceDropped, newlyPriceEligible bool,
	lastSentHeight uint64,
	attempts uint8,
) bool {
	if attempts >= MaxRebroadcastAttempts {
		return false
	}
	if attempts == 0 {
		if (priceDropped || newlyPriceEligible) && frontierHeight > admittedAt {
			return true
		}
		return frontierHeight > admittedAt && frontierHeight-admittedAt >= minPending
	}
	// If a price decrease just moved this head from underpriced to price-eligible,
	// bypass the cooldown immediately once per transition (without re-firing on
	// consecutive empty step-downs while already eligible).
	if newlyPriceEligible && frontierHeight > lastSentHeight {
		return true
	}
	// If a reorg rolled the chain back below lastSentHeight, allow recovery once
	// the block is older than the frontier (or price dropped).
	if frontierHeight < lastSentHeight {
		if (priceDropped || newlyPriceEligible) && frontierHeight > admittedAt {
			return true
		}
		return frontierHeight > admittedAt && frontierHeight-admittedAt >= minPending
	}
	return frontierHeight-lastSentHeight >= rebroadcastCooldown(attempts)
}

func resolveRebroadcastBasePlasma(ms *chain.MomentumStore, params *common.ProtocolParams, blk *nom.AccountBlock) (uint64, bool) {
	if blk == nil {
		return 0, false
	}
	if blk.BasePlasma > 0 {
		return blk.BasePlasma, true
	}
	mask := ms.SporkMask()
	if blk.MomentumAcknowledged.Height > 1 {
		if histMask, err := ms.SporkMaskAtHeight(blk.MomentumAcknowledged.Height, params); err == nil {
			mask = histMask
		}
	}
	base, err := pow.GetBasePlasmaForAccountBlock(blk, mask)
	if err != nil || base == 0 {
		return 0, false
	}
	return base, true
}

func isNewlyPriceEligible(
	fused, diff, base uint64,
	hasParent bool, parentPF, parentPW uint64,
	hasLast bool, lastPF, lastPW uint64,
) bool {
	if hasParent && !pow.ValidPrice(fused, diff, base, parentPF, parentPW, true) {
		return true
	}
	if hasLast && !pow.ValidPrice(fused, diff, base, lastPF, lastPW, true) {
		return true
	}
	return false
}

// ForgetKnownTx removes h from every connected peer's KnownTxs set. Used when a
// local RPC submission freshly admits a block into AccountPool so identical
// signed bytes resubmitted after an earlier eviction propagate immediately.
func (pm *ProtocolManager) ForgetKnownTx(h types.Hash) {
	if pm == nil || h == types.ZeroHash {
		return
	}
	for _, p := range pm.snapshotPeers() {
		p.queue.KnownTxs().Delete(h)
	}
}

// RebroadcastTxs enqueues blocks as a best-effort TxMsg (0x12) to connected
// peers with sufficient BroadcastQueue headroom, bypassing stale KnownTxs
// entries (and refreshing KnownTxs on enqueue). When more than
// MinFullBroadcastPeers (10) peers are connected, targets a rotating
// MomentumBroadcastFanout(N) subset to bound worst-case fanout bandwidth.
// Peers whose queue exceeds half capacity are skipped without disconnecting.
// Returns the number of peers to which the message was enqueued.
func (pm *ProtocolManager) RebroadcastTxs(blocks []*nom.AccountBlock) int {
	sentPeers, _ := pm.rebroadcastTxsWithDelivery(blocks, pm.isDynamicPlasmaActiveAtFrontier())
	return sentPeers
}

func (pm *ProtocolManager) rebroadcastTxsWithDelivery(blocks []*nom.AccountBlock, allowBatch bool) (int, map[types.Hash]struct{}) {
	if len(blocks) == 0 {
		return 0, nil
	}
	valid := make([]*nom.AccountBlock, 0, len(blocks))
	hashes := make([]types.Hash, 0, len(blocks))
	for _, blk := range blocks {
		if blk == nil {
			continue
		}
		valid = append(valid, blk)
		hashes = append(hashes, blk.Hash)
	}
	if len(valid) == 0 {
		return 0, nil
	}
	type rebroadcastChunk struct {
		hashes  []types.Hash
		payload []byte
	}
	var chunks []rebroadcastChunk
	if !allowBatch {
		// Pre-DynamicPlasmaSpork: send single-block TxMsg frames so legacy
		// go-zenon peers never abort trailing blocks in a multi-block frame
		// after the first failing block.
		chunks = make([]rebroadcastChunk, 0, len(valid))
		for i, blk := range valid {
			payload, err := EncodeTxMsg([]*nom.AccountBlock{blk})
			if err != nil || len(payload) > MaxMessageSize {
				continue
			}
			chunks = append(chunks, rebroadcastChunk{
				hashes:  hashes[i : i+1],
				payload: payload,
			})
		}
		if len(chunks) == 0 {
			return 0, nil
		}
	} else if len(valid) <= TxBroadcastMaxBatchBlocks {
		payload, err := EncodeTxMsg(valid)
		if err != nil || len(payload) > MaxMessageSize {
			return 0, nil
		}
		chunks = []rebroadcastChunk{{hashes: hashes, payload: payload}}
	} else {
		// Split large high-TPS rebroadcast passes into bounded <= 64-block /
		// <= 512 KiB TxMsg frames so every frame stays small on the wire.
		start := 0
		for start < len(valid) {
			end := start
			estBytes := 9
			for end < len(valid) && end-start < TxBroadcastMaxBatchBlocks {
				blkEst := estimateBlockWireBytes(valid[end])
				if end > start && estBytes+blkEst > TxBroadcastMaxBatchBytes {
					break
				}
				estBytes += blkEst
				end++
			}
			payload, err := EncodeTxMsg(valid[start:end])
			if err != nil || len(payload) > MaxMessageSize {
				start = end
				continue
			}
			chunks = append(chunks, rebroadcastChunk{
				hashes:  hashes[start:end],
				payload: payload,
			})
			start = end
		}
		if len(chunks) == 0 {
			return 0, nil
		}
	}

	peers := pm.snapshotPeers()
	if len(peers) == 0 {
		return 0, nil
	}

	targetCount := MomentumBroadcastFanout(len(peers))
	startOffset := 0
	if targetCount < len(peers) {
		slices.SortFunc(peers, func(a, b *ProtocolPeer) int {
			aid, bid := a.ID(), b.ID()
			return bytes.Compare(aid[:], bid[:])
		})
		if pm.rebroadcaster != nil {
			pm.rebroadcaster.mu.Lock()
			startOffset = int(pm.rebroadcaster.peerOffset % uint64(len(peers)))
			pm.rebroadcaster.peerOffset += uint64(targetCount)
			pm.rebroadcaster.mu.Unlock()
		}
	}

	softMsgs := BroadcastQueueMaxMsgs / rebroadcastPeerQueueHeadroomDiv
	softBytes := BroadcastQueueMaxBytes / rebroadcastPeerQueueHeadroomDiv
	chunkDelivered := make([]bool, len(chunks))
	sentPeers := 0
	for i := 0; i < targetCount; i++ {
		p := peers[(startOffset+i)%len(peers)]
		peerSent := false
		for ci, ch := range chunks {
			if p.queue.EnqueueTxBestEffort(ch.hashes, ch.payload, softMsgs, softBytes) {
				peerSent = true
				chunkDelivered[ci] = true
			} else {
				break
			}
		}
		if peerSent {
			sentPeers++
		}
	}
	if sentPeers == 0 {
		return 0, nil
	}
	delivered := make(map[types.Hash]struct{}, len(hashes))
	for ci, ok := range chunkDelivered {
		if !ok {
			continue
		}
		for _, h := range chunks[ci].hashes {
			delivered[h] = struct{}{}
		}
	}
	return sentPeers, delivered
}

// RebroadcastEligibleTxs performs one bounded, round-robin pass over uncommitted
// user account heads in AccountPool and re-broadcasts those that satisfy
// ValidPrice and acknowledgement recency at the current frontier and are due
// (either immediately on a Dynamic Plasma price drop or after pending >=
// RebroadcastMinPendingMomentums with exponential backoff). Screens accounts
// with a zero-copy head peek before deep-copying only blocks that will be sent.
// Returns the number of blocks re-broadcast to at least one peer.
func (pm *ProtocolManager) RebroadcastEligibleTxs() int {
	if pm == nil || pm.mp == nil || pm.ap == nil || pm.rebroadcaster == nil {
		return 0
	}
	if !pm.ap.HasAnyUncommittedUserBlocks() {
		return 0
	}
	if pm.ap.ReorgWindowOpen() {
		return 0
	}
	if pm.PeerCount() == 0 {
		return 0
	}
	if pm.downloader != nil {
		info := pm.downloader.SyncInfo()
		if info.State == SyncStateSyncing && info.TargetHeight > info.CurrentHeight+1 {
			return 0
		}
	}

	ms, release := pm.mp.GetFrontierMomentumStore()
	if ms == nil {
		return 0
	}

	frontier, fErr := ms.FrontierHeader()
	if fErr != nil || frontier == nil {
		release()
		return 0
	}

	isDP := pm.mp.SporkIndex().IsSporkActiveAt(frontier.Height, pm.dpSporkID())
	curPF, curPW := pow.ActivePrices(frontier.Version, frontier.NextFusionPrice, frontier.NextWorkPrice)

	var (
		hasParent          bool
		parentPF, parentPW uint64
	)
	if isDP && frontier.Height > 1 {
		if pPF, pPW, ok, pErr := ms.FrontierParentPrices(); pErr == nil && ok {
			parentPF, parentPW = pPF, pPW
			hasParent = parentPF >= pow.MinResourcePrice && parentPW >= pow.MinResourcePrice
		}
	}

	perAcctCap, passMaxBlocks, passMaxBytes := rebroadcastPassLimits(ms, pm.params, isDP)

	ackReq, ackErr := chain.NewAcknowledgementRequirement(ms)
	if ackErr != nil {
		release()
		return 0
	}

	rb := pm.rebroadcaster
	rb.mu.Lock()
	sameFrontier := rb.lastHeight == frontier.Height && rb.lastHash == frontier.Hash
	prevHeight, prevPF, prevPW := rb.lastHeight, rb.lastPF, rb.lastPW
	hasLast := isDP && !sameFrontier && prevHeight > 0 && prevHeight < frontier.Height &&
		prevPF >= pow.MinResourcePrice && prevPW >= pow.MinResourcePrice
	priceDropped := false
	if isDP && !sameFrontier {
		if hasParent && (curPF < parentPF || curPW < parentPW) {
			priceDropped = true
		} else if hasLast && (curPF < prevPF || curPW < prevPW) {
			priceDropped = true
		}
	}
	rb.lastHeight = frontier.Height
	rb.lastHash = frontier.Hash
	rb.lastPF = curPF
	rb.lastPW = curPW
	cursorAddr := rb.cursorAddr
	rb.mu.Unlock()

	addrs := pm.ap.GetAllUncommittedUserAddresses()
	if len(addrs) == 0 {
		release()
		return 0
	}

	startIdx := 0
	if cursorAddr != types.ZeroAddress {
		for i, a := range addrs {
			if a.Cmp(cursorAddr) > 0 {
				startIdx = i
				break
			}
		}
	}

	minPending := RebroadcastMinPendingMomentums
	if !isDP {
		minPending = RebroadcastMinPendingMomentumsPreDP
	}

	const outerRLPHeaderOverhead = 5
	var (
		selected      []*nom.AccountBlock
		selectedHeads []chain.UncommittedHeadRef
		usedBytes     = outerRLPHeaderOverhead
		hitPassCap    bool
	)

	for step := 0; step < len(addrs) && len(selected) < passMaxBlocks && !hitPassCap; step++ {
		addr := addrs[(startIdx+step)%len(addrs)]

		// Zero-copy head screening: avoid deep-copying any AccountBlock until we
		// confirm the account's head is actually due and price/recency-eligible.
		peek, ok := pm.ap.PeekUncommittedUserHead(addr)
		if !ok {
			continue
		}
		if peek.RebroadcastAttempts >= MaxRebroadcastAttempts {
			continue
		}

		var newlyEligible bool
		if isDP && peek.BasePlasma > 0 {
			if !pow.ValidPrice(peek.FusedPlasma, peek.Difficulty, peek.BasePlasma, curPF, curPW, true) {
				continue
			}
			newlyEligible = !sameFrontier && isNewlyPriceEligible(
				peek.FusedPlasma, peek.Difficulty, peek.BasePlasma,
				hasParent, parentPF, parentPW,
				hasLast, prevPF, prevPW,
			)
			if !isHeadEligibleForRebroadcast(
				frontier.Height, peek.AdmittedAtHeight, minPending,
				priceDropped, newlyEligible,
				peek.RebroadcastLastSent, peek.RebroadcastAttempts,
			) {
				continue
			}
		} else if !isDP {
			if !isHeadEligibleForRebroadcast(
				frontier.Height, peek.AdmittedAtHeight, minPending,
				false, false,
				peek.RebroadcastLastSent, peek.RebroadcastAttempts,
			) {
				continue
			}
		}

		if ackReq.Active() {
			if err := ackReq.CheckAcknowledgement(peek.Address, peek.MomentumAcknowledged); err != nil {
				continue
			}
		}
		if hdr, err := ms.GetAccountHeaderByHash(peek.Hash); err == nil && hdr != nil {
			continue
		}

		// Head passed zero-copy screening (or needs BasePlasma fallback): deep-copy
		// only the bounded contiguous prefix for this account.
		entries := pm.ap.SnapshotUncommittedUserBlocks(addr, perAcctCap)
		if len(entries) == 0 || entries[0].Block == nil {
			continue
		}
		head := entries[0]
		if head.Block.Hash != peek.Hash {
			// Concurrent confirmation/replacement changed the head; skip for this pass.
			continue
		}
		if isDP && peek.BasePlasma == 0 {
			headBase, baseOK := resolveRebroadcastBasePlasma(ms, pm.params, head.Block)
			if !baseOK || !pow.ValidPrice(head.Block.FusedPlasma, head.Block.Difficulty, headBase, curPF, curPW, true) {
				continue
			}
			newlyEligible = !sameFrontier && isNewlyPriceEligible(
				head.Block.FusedPlasma, head.Block.Difficulty, headBase,
				hasParent, parentPF, parentPW,
				hasLast, prevPF, prevPW,
			)
			if !isHeadEligibleForRebroadcast(
				frontier.Height, head.AdmittedAtHeight, minPending,
				priceDropped, newlyEligible,
				peek.RebroadcastLastSent, peek.RebroadcastAttempts,
			) {
				continue
			}
		}

		addedForAddr := 0
		for j, ent := range entries {
			if len(selected) >= passMaxBlocks {
				hitPassCap = true
				break
			}
			blk := ent.Block
			if blk == nil {
				break
			}
			if j > 0 {
				if hdr, err := ms.GetAccountHeaderByHash(blk.Hash); err == nil && hdr != nil {
					break
				}
				if ackReq.Active() {
					if err := ackReq.CheckAcknowledgement(blk.Address, blk.MomentumAcknowledged); err != nil {
						break
					}
				}
				if isDP {
					base, baseOK := resolveRebroadcastBasePlasma(ms, pm.params, blk)
					if !baseOK || !pow.ValidPrice(blk.FusedPlasma, blk.Difficulty, base, curPF, curPW, true) {
						break
					}
				}
			}

			enc, encErr := blk.EncodeRLP()
			if encErr != nil {
				break
			}
			estBytes := len(enc) + 5
			if outerRLPHeaderOverhead+estBytes > passMaxBytes {
				// Single block cannot fit even an empty pass (e.g. oversized
				// pre-DP Bridge.SetNetwork metadata): skip this block/account
				// without ending the pass so smaller accounts behind it are not starved.
				break
			}
			if usedBytes+estBytes > passMaxBytes {
				hitPassCap = true
				break
			}
			selected = append(selected, blk)
			usedBytes += estBytes
			addedForAddr++
		}
		if addedForAddr > 0 {
			selectedHeads = append(selectedHeads, chain.UncommittedHeadRef{
				Address: head.Block.Address,
				Hash:    head.Block.Hash,
			})
		}
	}

	frontierHeight := frontier.Height
	// Always release the MVCC FrontierView before touching peer broadcast queues.
	release()

	sentCount := 0
	if len(selected) > 0 {
		allowBatch := isDP && pm.isDynamicPlasmaActiveAtFrontier()
		if sentPeers, delivered := pm.rebroadcastTxsWithDelivery(selected, allowBatch); sentPeers > 0 && len(delivered) > 0 {
			for _, blk := range selected {
				if _, ok := delivered[blk.Hash]; ok {
					sentCount++
				}
			}
			// Only charge attempt budgets and advance the round-robin cursor for
			// heads whose chunks actually reached at least one peer.
			deliveredHeads := make([]chain.UncommittedHeadRef, 0, len(selectedHeads))
			var deliveredCursor types.Address
			for _, ref := range selectedHeads {
				if _, ok := delivered[ref.Hash]; ok {
					deliveredHeads = append(deliveredHeads, ref)
					deliveredCursor = ref.Address
				}
			}
			if deliveredCursor != types.ZeroAddress {
				rb.mu.Lock()
				rb.cursorAddr = deliveredCursor
				rb.mu.Unlock()
			}
			// Record lifetime attempt budget directly on each uncommitted head
			// entry (holding NO rb.mu or FrontierView), so tail blocks retain
			// fresh budgets and attempt caps never reset under high account counts.
			if len(deliveredHeads) > 0 {
				pm.ap.RecordUncommittedHeadRebroadcasts(deliveredHeads, frontierHeight, MaxRebroadcastAttempts)
			}
		}
	}

	return sentCount
}
