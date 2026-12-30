package chain

import (
	"bytes"
	"container/list"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// AccountPool bounds (spec/04 §3.2, OWNERSHIP.tsv).
const (
	// MaxUncommittedBlocksPerAccount caps fast-forward uncommitted user blocks
	// per address. Embedded contract blocks and ForceAdd are exempt.
	MaxUncommittedBlocksPerAccount = 500

	// DefaultMaxUncommittedAccounts caps distinct uncommitted account managers
	// globally, evicting the oldest non-embedded manager on overflow.
	DefaultMaxUncommittedAccounts = 16_384

	// DefaultMaxUncommittedBlocksTotal caps total uncommitted blocks across all
	// accounts globally, evicting the oldest non-embedded manager(s) on overflow.
	DefaultMaxUncommittedBlocksTotal = 65_536

	// OversizedReportedLRUCap bounds the LRU tracking addresses whose
	// uncommitted pool reached MaxUncommittedBlocksPerAccount.
	OversizedReportedLRUCap = 1024

	// MaxAdmissionReorgAttempts bounds how many times AdmitAccountBlockTransaction
	// re-runs a build step whose verdict was invalidated by an overlapping
	// momentum reorg window before giving up with ErrAccountPoolReorgInProgress.
	MaxAdmissionReorgAttempts = 4

	// DefaultUncommittedUserBlockTTL is the default number of canonical momentums
	// a non-embedded account's uncommitted head may remain unconfirmed without
	// advancing before AccountPool evicts that account's stalled uncommitted chain
	// (360 momentums = 1 hour at 10s/momentum, matching FinalityRollbackWindow).
	DefaultUncommittedUserBlockTTL uint64 = 360
)

// MaxAdmissionReorgWait is the default single end-to-end budget one admission
// may spend parked on momentum reorg windows (in addition to the caller's
// context): it covers one AwaitAdmissionTicket call, or ALL re-validation
// attempts of one AdmitAccountBlockTransaction call together. It is kept well
// below the 30s HTTP write deadline so RPC publishers reliably receive the
// retryable ErrAccountPoolReorgInProgress verdict (LUP-196).
const MaxAdmissionReorgWait = 5 * time.Second

// AccountPool sentinel errors.
var (
	ErrNilAccountTransaction         = errors.New("chain: nil account block transaction")
	ErrUncommittedPoolFull           = errors.New("chain: account uncommitted pool limit reached")
	ErrEmbeddedBlockImmutable        = errors.New("chain: embedded block with non-zero changes hash cannot be replaced")
	ErrForkLostTieBreak              = errors.New("chain: competing block lost uncommitted fork tie-break")
	ErrAccountBlockGap               = errors.New("chain: uncommitted block does not link to account chain")
	ErrAccountHeightAlreadyConfirmed = errors.New("chain: block height is already confirmed")
	ErrBlockAlreadyInPool            = errors.New("chain: identical account block already in pool")

	// ErrAccountPoolReorgInProgress is the retryable admission verdict returned
	// when an account-block admission overlaps a momentum reorg window
	// (BeginReorgWindow..EndReorgWindow). The block was NOT inserted; the
	// caller may resubmit it once the reorg settles (LUP-196).
	ErrAccountPoolReorgInProgress = errors.New("chain: account-block admission overlapped an in-flight momentum reorg; retry")

	// ErrAccountPoolAdmissionHalted is the terminal (non-retryable) admission
	// verdict once FailReorgWindow poisoned the reorg admission fence: a
	// momentum reorg could not restore canonical state, so no admission may
	// validate against, or insert on top of, the partially restored chain. The
	// returned error also wraps the fatal cause (typically
	// ErrCanonicalStateUncertain) (LUP-196).
	ErrAccountPoolAdmissionHalted = errors.New("chain: account-block admissions halted after an unrecoverable momentum reorg failure")
)

// AdmissionTicket pins the momentum-reorg epoch an admission's validation
// reads were taken at. Obtain one via AwaitAdmissionTicket BEFORE acquiring any
// frontier view the candidate block is validated against, and insert with
// AddAccountBlockTransactionWithTicket: the insert is refused with
// ErrAccountPoolReorgInProgress if any reorg window opened in between.
type AdmissionTicket struct {
	epoch uint64
}

// AdmitFunc inserts a validated transaction under the ticket of the enclosing
// AdmitAccountBlockTransaction attempt.
type AdmitFunc func(tx *AccountBlockTransaction, isDP bool, pF, pW uint64) error

// PriceGrace configures an optional secondary (parent-momentum) Dynamic Plasma
// price floor accepted on Case-1 fast-forward append when a user block arrives
// over P2P gossip across a rising-price momentum boundary. Competing fork
// replacement (Case 2) ALWAYS evaluates priority against the primary frontier
// (pF, pW).
type PriceGrace struct {
	FusionPrice uint64
	WorkPrice   uint64
}

// AdmitWithGraceFunc inserts a validated transaction under the ticket of the
// enclosing AdmitAccountBlockTransactionWithGrace attempt with an optional
// parent-momentum PriceGrace.
type AdmitWithGraceFunc func(tx *AccountBlockTransaction, isDP bool, pF, pW uint64, grace PriceGrace) error

// UncommittedBlockMeta pairs a deep copy of an uncommitted AccountBlock with
// the committed momentum height at which it was admitted to AccountPool.
type UncommittedBlockMeta struct {
	Block            *nom.AccountBlock
	AdmittedAtHeight uint64
}

// UncommittedHeadPeek holds read-only scalar metadata of a non-embedded
// account's uncommitted head block (entries[0]) for zero-copy eligibility
// screening without cloning *nom.AccountBlock slices/bytes.
type UncommittedHeadPeek struct {
	Address              types.Address
	Hash                 types.Hash
	Height               uint64
	MomentumAcknowledged types.HashHeight
	FusedPlasma          uint64
	Difficulty           uint64
	BasePlasma           uint64
	AdmittedAtHeight     uint64
	RebroadcastLastSent  uint64
	RebroadcastAttempts  uint8
}

// UncommittedHeadRef identifies an uncommitted user head block for recording
// per-entry lifetime re-broadcast progress.
type UncommittedHeadRef struct {
	Address types.Address
	Hash    types.Hash
}

// AdmissionWaitPolicy bounds how one admission waits out momentum reorg
// windows (LUP-196). The zero value waits up to MaxAdmissionReorgWait.
type AdmissionWaitPolicy struct {
	// MaxWait is the single end-to-end budget, measured from the start of the
	// admission and shared by all of its re-validation attempts, for parking
	// on open reorg windows. Zero or negative selects MaxAdmissionReorgWait.
	MaxWait time.Duration
	// NoWait never parks: an open window (at the start of any attempt) fails
	// the admission immediately with ErrAccountPoolReorgInProgress. Used on
	// paths that must never stall, e.g. a P2P peer read loop.
	NoWait bool
	// ParkSlots, when non-nil, is a counting semaphore bounding how many
	// admissions sharing it may be parked at once. An admission that would
	// park while all slots are taken fails fast with
	// ErrAccountPoolReorgInProgress instead of queueing.
	ParkSlots chan struct{}
}

// reorgFenceState is an immutable snapshot of the reorg admission fence,
// published via AccountPool.fence. Transitions happen ONLY under ap.mu (write
// lock); admitters load it lock-free and park on waitCh.
type reorgFenceState struct {
	// epoch is odd while a reorg window is open and even at rest. Every
	// transition advances it, so a ticket issued at one epoch is stale forever
	// once any window opened after it.
	epoch uint64
	// waitCh is non-nil while a window is open and is closed exactly once,
	// right after the state that ends the window (closed or poisoned) has
	// been published.
	waitCh chan struct{}
	// fatalErr, when non-nil, marks the terminal poisoned state: every
	// admission is refused with it and parked admitters are woken with it.
	fatalErr error
}

// closedFenceAtRest is the fence state of a pool that was never fenced (also
// used for zero-value AccountPools that skipped the constructor).
var closedFenceAtRest = &reorgFenceState{}

// enclosingAdmissionKey is the context key of an in-flight
// AdmitAccountBlockTransaction attempt (see AccountPool.ContextWithAdmission).
type enclosingAdmissionKey struct{}

type enclosingAdmission struct {
	ap    *AccountPool
	admit AdmitFunc
}

// AccountBlockTransaction pairs an AccountBlock (and optional DescendantBlocks)
// with the AccountStore mutations produced during VM execution.
type AccountBlockTransaction struct {
	Block   *nom.AccountBlock
	Changes *storage.Patch
}

// AccountEventListener receives notifications whenever uncommitted blocks are
// inserted into or evicted from AccountPool. Callbacks are ALWAYS invoked
// outside AccountPool locks (spec/02 §6 Unlock-Before-Callback Law).
type AccountEventListener interface {
	InsertAccountBlock(addr types.Address, block *nom.AccountBlock)
	DeleteAccountBlock(addr types.Address, block *nom.AccountBlock)
}

// StableStateProvider supplies lock-free MVCC FrontierViews of committed chain
// state (*storage.VersionedStore satisfies this interface directly).
type StableStateProvider interface {
	AcquireView() *storage.FrontierView
}

type uncommittedEntry struct {
	block               *nom.AccountBlock
	storedPatch         *storage.Patch // includes SetFrontier keys for descendants (in order) + block
	admittedAtHeight    uint64         // committed momentum height when inserted into AccountPool
	rebroadcastLastSent uint64         // committed momentum height of most recent head re-broadcast
	rebroadcastAttempts uint8          // lifetime head re-broadcast count while this entry stays uncommitted
}

func (e uncommittedEntry) clone() uncommittedEntry {
	return uncommittedEntry{
		block:               e.block.Copy(),
		storedPatch:         e.storedPatch.Clone(),
		admittedAtHeight:    e.admittedAtHeight,
		rebroadcastLastSent: e.rebroadcastLastSent,
		rebroadcastAttempts: e.rebroadcastAttempts,
	}
}

type accountManager struct {
	addr            types.Address
	entries         []uncommittedEntry // strictly ascending contiguous uncommitted entries
	orderElem       *list.Element      // element in AccountPool.evictOrder (nil for embedded addresses)
	headSinceHeight uint64             // committed momentum height when entries[0] became head (or was replaced)
}

// AccountPoolSnapshot holds a deep-copied snapshot of uncommitted account state
// captured by SnapshotUncommitted and restored bit-for-bit by RestoreUncommitted.
type AccountPoolSnapshot struct {
	full      bool
	accounts  map[types.Address][]uncommittedEntry
	headSince map[types.Address]uint64
	// order lists every snapshotted address of a full snapshot in the pool's
	// FIFO eviction order (oldest first; embedded addresses, which are never
	// evicted, last), so a full restore preserves which account is evicted
	// next instead of re-attaching managers in address order.
	order []types.Address
}

// addrLRU is a bounded O(1) LRU set of types.Address with zero external deps.
type addrLRU struct {
	cap   int
	ll    *list.List
	items map[types.Address]*list.Element
}

func newAddrLRU(capacity int) *addrLRU {
	if capacity <= 0 {
		capacity = OversizedReportedLRUCap
	}
	return &addrLRU{
		cap:   capacity,
		ll:    list.New(),
		items: make(map[types.Address]*list.Element, min(capacity, 64)),
	}
}

func (l *addrLRU) add(addr types.Address) (newlyAdded bool) {
	if elem, ok := l.items[addr]; ok {
		l.ll.MoveToFront(elem)
		return false
	}
	elem := l.ll.PushFront(addr)
	l.items[addr] = elem
	if l.ll.Len() > l.cap {
		oldest := l.ll.Back()
		if oldest != nil {
			l.ll.Remove(oldest)
			delete(l.items, oldest.Value.(types.Address))
		}
	}
	return true
}

func (l *addrLRU) contains(addr types.Address) bool {
	_, ok := l.items[addr]
	return ok
}

func (l *addrLRU) len() int {
	return l.ll.Len()
}

// AccountPoolConfig configures per-account and global uncommitted caps and TTL
// on AccountPool. Zero caps default to MaxUncommittedBlocksPerAccount (500),
// DefaultMaxUncommittedAccounts (16,384), DefaultMaxUncommittedBlocksTotal
// (65,536), and DefaultUncommittedUserBlockTTL (360 momentums). Setting
// UncommittedUserBlockTTL < 0 disables momentum-based TTL eviction.
type AccountPoolConfig struct {
	Stable                    StableStateProvider
	MaxUncommittedPerAccount  int
	MaxUncommittedAccounts    int
	MaxUncommittedBlocksTotal int
	UncommittedUserBlockTTL   int
}

type cachedViewRelease struct {
	view *storage.FrontierView
	fn   func()
}

type accountPoolMomentumHelpers struct {
	sporkIdx         *SporkIndex
	chainCache       *cache.ChainCache
	rollbackSeq      *atomic.Uint64
	commitPublishSeq *atomic.Uint64
	frontierHdrCache *atomic.Pointer[cachedMomentumHeader]
}

func noopRelease() {}

// AccountPool manages per-account uncommitted transaction chains on top of the
// committed StableStateProvider (spec/01 §4.2, spec/04 §3.2, spec/09 §3.3).
//
// Invariants:
//   - Zero-Alloc Read Misses: read-only queries NEVER insert into managers.
//   - Lock rank: L4 (mu). Never holds mu while invoking listener callbacks.
//   - Uncommitted fork replacement breaks priority ties in favor of strictly
//     SMALLER 32-byte Hash (spec/10 §3 #9).
//   - Reorg admission fence (LUP-196): while a ReorgManager reorg window is
//     open (BeginReorgWindow..EndReorgWindow, strictly nested inside L1), no
//     external admission can insert, and no admission whose validation reads
//     overlapped the window can insert afterwards. Admitters wait for the
//     window lock-free, holding NO locks or views; the reorg never waits on
//     admitters. A reorg that cannot restore canonical state poisons the
//     fence (FailReorgWindow): admissions are refused from then on.
type AccountPool struct {
	stable                    StableStateProvider
	maxUncommitted            int
	maxUncommittedAccounts    int
	maxUncommittedBlocksTotal int
	uncommittedUserTTL        uint64

	cachedRel  atomic.Pointer[cachedViewRelease]
	momHelpers atomic.Pointer[accountPoolMomentumHelpers]
	// forceAddDirty asks MomentumPool to run a recency prune on its next commit.
	// It is set when blocks enter without the admission recency check (force-add,
	// snapshot restore) and when a recency prune keeps a block it could not judge.
	forceAddDirty atomic.Bool
	// rollbackPruneDirty asks MomentumPool to retry a full rollback prune on its
	// next commit (including before DynamicPlasmaSpork activates). It is set when
	// a rollback prune cannot judge a retained entry due to a transient read error
	// or cannot construct an AcknowledgementRequirement.
	rollbackPruneDirty atomic.Bool

	// earliestExpiryHeight is a conservative lower bound on the earliest
	// canonical momentum height at which any tracked non-embedded account's
	// uncommitted head can expire under uncommittedUserTTL (0 when none or TTL
	// disabled). Checked lock-free on every momentum commit.
	earliestExpiryHeight atomic.Uint64
	// totalBlocksAtomic and userBlocksAtomic mirror totalBlocks and userBlocks
	// under mu so fast-path empty-pool checks (e.g. MomentumPool listeners during
	// bulk sync or Pillar slots with only embedded receives) stay lock-free.
	totalBlocksAtomic atomic.Int64
	userBlocksAtomic  atomic.Int64

	// fence is the seqlock-style reorg admission fence. A new immutable
	// state is published ONLY under mu (write lock) by BeginReorgWindow,
	// EndReorgWindow and FailReorgWindow; admitters load it lock-free (and
	// never take mu while waiting). nil means closedFenceAtRest.
	fence atomic.Pointer[reorgFenceState]
	// reorgWaiters counts admitters currently parked on the fence.
	reorgWaiters atomic.Int64

	mu                sync.RWMutex
	reorgWindows      int // open reorg windows (nesting depth); guarded by mu
	managers          map[types.Address]*accountManager
	evictOrder        *list.List // front = oldest non-embedded manager, back = newest
	totalBlocks       int
	userBlocks        int
	oversizedReported *addrLRU

	listenersMu sync.RWMutex
	listeners   []AccountEventListener
}

func (ap *AccountPool) consumeForceAddDirty() bool {
	if ap == nil {
		return false
	}
	return ap.forceAddDirty.Swap(false)
}

func (ap *AccountPool) consumeRollbackPruneDirty() bool {
	if ap == nil {
		return false
	}
	return ap.rollbackPruneDirty.Swap(false)
}

// MarkRollbackPruneDirty schedules a full post-rollback AccountPool prune on
// the next momentum commit (even before DynamicPlasmaSpork is active).
func (ap *AccountPool) MarkRollbackPruneDirty() {
	if ap != nil {
		ap.rollbackPruneDirty.Store(true)
	}
}

// attachMomentumHelpers wires MomentumPool's SporkIndex and ChainCache into ap
// so non-forced AddAccountBlockTransaction recency checks stay lock-free/O(1).
func (ap *AccountPool) attachMomentumHelpers(sporkIdx *SporkIndex, cc *cache.ChainCache) {
	ap.attachMomentumHelpersWithRollbackSeq(sporkIdx, cc, nil)
}

func (ap *AccountPool) attachMomentumHelpersWithRollbackSeq(sporkIdx *SporkIndex, cc *cache.ChainCache, rollbackSeq *atomic.Uint64) {
	ap.attachMomentumHelpersWithHeaderCache(sporkIdx, cc, rollbackSeq, nil)
}

func (ap *AccountPool) attachMomentumHelpersWithHeaderCache(sporkIdx *SporkIndex, cc *cache.ChainCache, rollbackSeq *atomic.Uint64, frontierHdrCache *atomic.Pointer[cachedMomentumHeader]) {
	ap.attachMomentumHelpersWithSeqs(sporkIdx, cc, rollbackSeq, nil, frontierHdrCache)
}

func (ap *AccountPool) attachMomentumHelpersWithSeqs(sporkIdx *SporkIndex, cc *cache.ChainCache, rollbackSeq, commitPublishSeq *atomic.Uint64, frontierHdrCache *atomic.Pointer[cachedMomentumHeader]) {
	if ap == nil {
		return
	}
	ap.momHelpers.Store(&accountPoolMomentumHelpers{
		sporkIdx:         sporkIdx,
		chainCache:       cc,
		rollbackSeq:      rollbackSeq,
		commitPublishSeq: commitPublishSeq,
		frontierHdrCache: frontierHdrCache,
	})
}

// NewAccountPool constructs an AccountPool backed by stable (which may be nil
// for standalone mempool tests with an empty committed chain).
func NewAccountPool(stable StableStateProvider) *AccountPool {
	return NewAccountPoolWithConfig(AccountPoolConfig{Stable: stable})
}

// NewAccountPoolWithLimit constructs an AccountPool with a custom per-account
// uncommitted user-block depth cap (defaults to MaxUncommittedBlocksPerAccount if <= 0).
func NewAccountPoolWithLimit(stable StableStateProvider, maxUncommitted int) *AccountPool {
	return NewAccountPoolWithConfig(AccountPoolConfig{
		Stable:                   stable,
		MaxUncommittedPerAccount: maxUncommitted,
	})
}

// NewAccountPoolWithConfig constructs an AccountPool with explicit per-account
// and global uncommitted account/block bounds.
func NewAccountPoolWithConfig(cfg AccountPoolConfig) *AccountPool {
	perAcct := cfg.MaxUncommittedPerAccount
	if perAcct <= 0 {
		perAcct = MaxUncommittedBlocksPerAccount
	}
	maxAccts := cfg.MaxUncommittedAccounts
	if maxAccts <= 0 {
		maxAccts = DefaultMaxUncommittedAccounts
	}
	maxTotal := cfg.MaxUncommittedBlocksTotal
	if maxTotal <= 0 {
		maxTotal = DefaultMaxUncommittedBlocksTotal
	}
	ttl := DefaultUncommittedUserBlockTTL
	if cfg.UncommittedUserBlockTTL < 0 {
		ttl = 0
	} else if cfg.UncommittedUserBlockTTL > 0 {
		ttl = uint64(cfg.UncommittedUserBlockTTL)
	}
	return &AccountPool{
		stable:                    cfg.Stable,
		maxUncommitted:            perAcct,
		maxUncommittedAccounts:    maxAccts,
		maxUncommittedBlocksTotal: maxTotal,
		uncommittedUserTTL:        ttl,
		managers:                  make(map[types.Address]*accountManager),
		evictOrder:                list.New(),
		oversizedReported:         newAddrLRU(OversizedReportedLRUCap),
	}
}

// RegisterListener registers l for uncommitted block insert/delete events.
func (ap *AccountPool) RegisterListener(l AccountEventListener) {
	if l == nil {
		return
	}
	ap.listenersMu.Lock()
	ap.listeners = append(ap.listeners, l)
	ap.listenersMu.Unlock()
}

// UnregisterListener removes l from the registered listeners list.
func (ap *AccountPool) UnregisterListener(l AccountEventListener) {
	if l == nil {
		return
	}
	ap.listenersMu.Lock()
	for i := len(ap.listeners) - 1; i >= 0; i-- {
		if ap.listeners[i] == l {
			ap.listeners = append(ap.listeners[:i], ap.listeners[i+1:]...)
		}
	}
	ap.listenersMu.Unlock()
}

func (ap *AccountPool) notifyEvents(addr types.Address, deleted, inserted []*nom.AccountBlock) {
	if len(deleted) == 0 && len(inserted) == 0 {
		return
	}
	ap.listenersMu.RLock()
	if len(ap.listeners) == 0 {
		ap.listenersMu.RUnlock()
		return
	}
	snapshot := make([]AccountEventListener, len(ap.listeners))
	copy(snapshot, ap.listeners)
	ap.listenersMu.RUnlock()

	for _, blk := range deleted {
		for _, l := range snapshot {
			l.DeleteAccountBlock(addr, blk.Copy())
		}
	}
	for _, blk := range inserted {
		for _, l := range snapshot {
			l.InsertAccountBlock(addr, blk.Copy())
		}
	}
}

// UncommittedAccountCount returns the number of addresses currently holding
// uncommitted blocks in ap.managers (strictly 0 when idle or after read misses).
func (ap *AccountPool) UncommittedAccountCount() int {
	ap.mu.RLock()
	defer ap.mu.RUnlock()
	return len(ap.managers)
}

// UncommittedBlockCount returns the total number of uncommitted blocks across
// all accounts currently tracked in ap.managers.
func (ap *AccountPool) UncommittedBlockCount() int {
	ap.mu.RLock()
	defer ap.mu.RUnlock()
	return ap.totalBlocks
}

// HasAnyUncommitted reports lock-free whether AccountPool currently holds at
// least one uncommitted block across any account.
func (ap *AccountPool) HasAnyUncommitted() bool {
	if ap == nil {
		return false
	}
	return ap.totalBlocksAtomic.Load() > 0
}

// HasAnyUncommittedUserBlocks reports lock-free whether AccountPool currently
// holds at least one non-embedded (user) uncommitted block.
func (ap *AccountPool) HasAnyUncommittedUserBlocks() bool {
	if ap == nil {
		return false
	}
	return ap.userBlocksAtomic.Load() > 0
}

func (ap *AccountPool) addBlocksLocked(addr types.Address, delta int) {
	ap.totalBlocks += delta
	ap.totalBlocksAtomic.Store(int64(ap.totalBlocks))
	if !types.IsEmbeddedAddress(addr) {
		ap.userBlocks += delta
		ap.userBlocksAtomic.Store(int64(ap.userBlocks))
	}
}

func (ap *AccountPool) noteHeadSinceLocked(addr types.Address, headSince uint64) {
	if types.IsEmbeddedAddress(addr) || ap.uncommittedUserTTL == 0 || headSince == 0 {
		return
	}
	if headSince > math.MaxUint64-ap.uncommittedUserTTL {
		return
	}
	exp := headSince + ap.uncommittedUserTTL
	cur := ap.earliestExpiryHeight.Load()
	if cur == 0 || exp < cur {
		ap.earliestExpiryHeight.Store(exp)
	}
}

func (ap *AccountPool) recomputeEarliestExpiryLocked() {
	if ap.uncommittedUserTTL == 0 || ap.evictOrder.Len() == 0 {
		ap.earliestExpiryHeight.Store(0)
		return
	}
	var earliest uint64
	for e := ap.evictOrder.Front(); e != nil; e = e.Next() {
		addr := e.Value.(types.Address)
		mgr := ap.managers[addr]
		if mgr == nil || len(mgr.entries) == 0 || mgr.headSinceHeight == 0 {
			continue
		}
		if mgr.headSinceHeight > math.MaxUint64-ap.uncommittedUserTTL {
			continue
		}
		exp := mgr.headSinceHeight + ap.uncommittedUserTTL
		if earliest == 0 || exp < earliest {
			earliest = exp
		}
	}
	ap.earliestExpiryHeight.Store(earliest)
}

func (ap *AccountPool) attachManagerLocked(addr types.Address) *accountManager {
	mgr := &accountManager{addr: addr}
	if !types.IsEmbeddedAddress(addr) {
		mgr.orderElem = ap.evictOrder.PushBack(addr)
	}
	ap.managers[addr] = mgr
	return mgr
}

func (ap *AccountPool) removeManagerLocked(addr types.Address, mgr *accountManager) {
	if mgr != nil {
		ap.addBlocksLocked(addr, -len(mgr.entries))
		if mgr.orderElem != nil {
			ap.evictOrder.Remove(mgr.orderElem)
			mgr.orderElem = nil
		}
		clear(mgr.entries)
		mgr.entries = nil
	}
	delete(ap.managers, addr)
	if ap.evictOrder.Len() == 0 {
		ap.earliestExpiryHeight.Store(0)
	}
}

// evictForUserAdmissionLocked ensures admitting 1 block for non-embedded
// incomingAddr respects maxUncommittedAccounts and maxUncommittedBlocksTotal by
// evicting the oldest non-embedded manager(s) other than incomingAddr.
// Atomic on failure: if insufficient evictable capacity exists, mutates nothing
// and returns false.
func (ap *AccountPool) evictForUserAdmissionLocked(
	incomingAddr types.Address,
	needNewAccount bool,
	evictedBatches *[]accountDeletionBatch,
) bool {
	if (!needNewAccount || len(ap.managers) < ap.maxUncommittedAccounts) &&
		ap.totalBlocks+1 <= ap.maxUncommittedBlocksTotal {
		return true
	}

	var victims []types.Address
	simManagers := len(ap.managers)
	simBlocks := ap.totalBlocks
	for e := ap.evictOrder.Front(); e != nil && ((needNewAccount && simManagers >= ap.maxUncommittedAccounts) || simBlocks+1 > ap.maxUncommittedBlocksTotal); e = e.Next() {
		candAddr := e.Value.(types.Address)
		if candAddr == incomingAddr {
			continue
		}
		candMgr := ap.managers[candAddr]
		if candMgr == nil {
			continue
		}
		victims = append(victims, candAddr)
		simManagers--
		simBlocks -= len(candMgr.entries)
	}
	if (needNewAccount && simManagers >= ap.maxUncommittedAccounts) || simBlocks+1 > ap.maxUncommittedBlocksTotal {
		return false
	}

	for _, victimAddr := range victims {
		victimMgr := ap.managers[victimAddr]
		if victimMgr != nil && len(victimMgr.entries) > 0 {
			del := make([]*nom.AccountBlock, 0, len(victimMgr.entries))
			for i := len(victimMgr.entries) - 1; i >= 0; i-- {
				del = append(del, victimMgr.entries[i].block.Copy())
			}
			*evictedBatches = append(*evictedBatches, accountDeletionBatch{
				addr:    victimAddr,
				deleted: del,
			})
		}
		ap.removeManagerLocked(victimAddr, victimMgr)
	}
	return true
}

// HasUncommittedBlocks reports whether addr currently has any uncommitted
// blocks without mutating ap.managers.
func (ap *AccountPool) HasUncommittedBlocks(addr types.Address) bool {
	ap.mu.RLock()
	defer ap.mu.RUnlock()
	mgr, ok := ap.managers[addr]
	return ok && len(mgr.entries) > 0
}

// HasUncommittedBlock reports whether (addr, hh) is currently present as an
// uncommitted entry in AccountPool without mutating ap.managers or allocating.
// Uses an O(1) direct height-offset lookup for contiguous account chains (all
// user accounts) with an O(log n) binary-search fallback for embedded chains
// containing descendant-height gaps.
func (ap *AccountPool) HasUncommittedBlock(addr types.Address, hh types.HashHeight) bool {
	if hh.Height == 0 || hh.Hash == types.ZeroHash {
		return false
	}
	ap.mu.RLock()
	mgr, ok := ap.managers[addr]
	if !ok || len(mgr.entries) == 0 {
		ap.mu.RUnlock()
		return false
	}
	n := len(mgr.entries)
	first := mgr.entries[0].block
	last := mgr.entries[n-1].block
	if first == nil || last == nil || hh.Height < first.Height || hh.Height > last.Height {
		ap.mu.RUnlock()
		return false
	}
	// O(1) direct height-offset fast path for contiguous chains.
	if off := hh.Height - first.Height; off < uint64(n) {
		if b := mgr.entries[off].block; b != nil && b.Height == hh.Height {
			found := b.Hash == hh.Hash
			ap.mu.RUnlock()
			return found
		}
	}
	// O(log n) fallback for embedded chains with descendant-height gaps.
	lo, hi := 0, n-1
	for lo <= hi {
		mid := lo + (hi-lo)/2
		b := mgr.entries[mid].block
		if b == nil || b.Height < hh.Height {
			lo = mid + 1
		} else if b.Height > hh.Height {
			hi = mid - 1
		} else {
			found := b.Hash == hh.Hash
			ap.mu.RUnlock()
			return found
		}
	}
	ap.mu.RUnlock()
	return false
}

// GetUncommittedAccountBlocksByAddress returns deep copies of all uncommitted
// blocks for addr in ascending height order without mutating ap.managers.
func (ap *AccountPool) GetUncommittedAccountBlocksByAddress(addr types.Address) []*nom.AccountBlock {
	ap.mu.RLock()
	defer ap.mu.RUnlock()
	mgr, ok := ap.managers[addr]
	if !ok || len(mgr.entries) == 0 {
		return nil
	}
	out := make([]*nom.AccountBlock, len(mgr.entries))
	for i, e := range mgr.entries {
		out[i] = e.block.Copy()
	}
	return out
}

// GetUncommittedAccountBlocksExpanded returns deep copies of all uncommitted
// blocks for addr in ascending height order, expanding any ContractSend
// DescendantBlocks in slice order immediately before their parent
// ContractReceive (matching go-zenon accountPool.GetUncommittedAccountBlocksByAddress).
func (ap *AccountPool) GetUncommittedAccountBlocksExpanded(addr types.Address) []*nom.AccountBlock {
	ap.mu.RLock()
	defer ap.mu.RUnlock()
	mgr, ok := ap.managers[addr]
	if !ok || len(mgr.entries) == 0 {
		return nil
	}
	total := len(mgr.entries)
	for _, e := range mgr.entries {
		if e.block != nil {
			total += len(e.block.DescendantBlocks)
		}
	}
	out := make([]*nom.AccountBlock, 0, total)
	for _, e := range mgr.entries {
		if e.block == nil {
			continue
		}
		for _, d := range e.block.DescendantBlocks {
			if d != nil {
				out = append(out, d.Copy())
			}
		}
		out = append(out, e.block.Copy())
	}
	return out
}

// SnapshotUncommittedUserBlocks returns deep copies of up to maxBlocks
// uncommitted blocks for non-embedded addr in ascending height order paired
// with their admission momentum height. Returns nil on miss or embedded addr
// without mutating ap.managers.
func (ap *AccountPool) SnapshotUncommittedUserBlocks(addr types.Address, maxBlocks int) []UncommittedBlockMeta {
	if types.IsEmbeddedAddress(addr) || maxBlocks <= 0 {
		return nil
	}
	ap.mu.RLock()
	mgr, ok := ap.managers[addr]
	if !ok || len(mgr.entries) == 0 {
		ap.mu.RUnlock()
		return nil
	}
	n := len(mgr.entries)
	if n > maxBlocks {
		n = maxBlocks
	}
	out := make([]UncommittedBlockMeta, n)
	for i := 0; i < n; i++ {
		out[i] = UncommittedBlockMeta{
			Block:            mgr.entries[i].block.Copy(),
			AdmittedAtHeight: mgr.entries[i].admittedAtHeight,
		}
	}
	ap.mu.RUnlock()
	return out
}

// PeekUncommittedUserHead returns scalar metadata of non-embedded addr's
// uncommitted head block (entries[0]) with zero heap allocations and without
// mutating ap.managers.
func (ap *AccountPool) PeekUncommittedUserHead(addr types.Address) (UncommittedHeadPeek, bool) {
	if types.IsEmbeddedAddress(addr) {
		return UncommittedHeadPeek{}, false
	}
	ap.mu.RLock()
	mgr, ok := ap.managers[addr]
	if !ok || len(mgr.entries) == 0 {
		ap.mu.RUnlock()
		return UncommittedHeadPeek{}, false
	}
	e := mgr.entries[0]
	b := e.block
	if b == nil {
		ap.mu.RUnlock()
		return UncommittedHeadPeek{}, false
	}
	out := UncommittedHeadPeek{
		Address:              b.Address,
		Hash:                 b.Hash,
		Height:               b.Height,
		MomentumAcknowledged: b.MomentumAcknowledged,
		FusedPlasma:          b.FusedPlasma,
		Difficulty:           b.Difficulty,
		BasePlasma:           b.BasePlasma,
		AdmittedAtHeight:     e.admittedAtHeight,
		RebroadcastLastSent:  e.rebroadcastLastSent,
		RebroadcastAttempts:  e.rebroadcastAttempts,
	}
	ap.mu.RUnlock()
	return out, true
}

// RecordUncommittedHeadRebroadcasts updates the lifetime head re-broadcast
// attempt counter (capped at maxAttempts) and last-sent momentum height directly
// on each matching uncommitted user head entry so attempt budgets are never lost
// to cache eviction regardless of uncommitted account count, and automatically
// reset when the entry is confirmed, evicted, or replaced by a fork.
func (ap *AccountPool) RecordUncommittedHeadRebroadcasts(heads []UncommittedHeadRef, sentAtHeight uint64, maxAttempts uint8) {
	if ap == nil || len(heads) == 0 {
		return
	}
	ap.mu.Lock()
	for _, ref := range heads {
		if types.IsEmbeddedAddress(ref.Address) {
			continue
		}
		mgr, ok := ap.managers[ref.Address]
		if !ok || len(mgr.entries) == 0 || mgr.entries[0].block == nil {
			continue
		}
		if mgr.entries[0].block.Hash != ref.Hash {
			continue
		}
		mgr.entries[0].rebroadcastLastSent = sentAtHeight
		if mgr.entries[0].rebroadcastAttempts < maxAttempts {
			mgr.entries[0].rebroadcastAttempts++
		}
	}
	ap.mu.Unlock()
}

// GetAllUncommittedAddresses returns all addresses currently holding
// uncommitted blocks, sorted deterministically in ascending byte order.
func (ap *AccountPool) GetAllUncommittedAddresses() []types.Address {
	ap.mu.RLock()
	if len(ap.managers) == 0 {
		ap.mu.RUnlock()
		return nil
	}
	out := make([]types.Address, 0, len(ap.managers))
	for addr, mgr := range ap.managers {
		if len(mgr.entries) > 0 {
			out = append(out, addr)
		}
	}
	ap.mu.RUnlock()
	slices.SortFunc(out, func(a, b types.Address) int {
		return a.Cmp(b)
	})
	return out
}

// GetAllUncommittedUserAddresses returns all non-embedded addresses currently
// holding uncommitted blocks, sorted deterministically in ascending byte order.
func (ap *AccountPool) GetAllUncommittedUserAddresses() []types.Address {
	ap.mu.RLock()
	if ap.evictOrder.Len() == 0 {
		ap.mu.RUnlock()
		return nil
	}
	out := make([]types.Address, 0, ap.evictOrder.Len())
	for e := ap.evictOrder.Front(); e != nil; e = e.Next() {
		addr := e.Value.(types.Address)
		if mgr := ap.managers[addr]; mgr != nil && len(mgr.entries) > 0 {
			out = append(out, addr)
		}
	}
	ap.mu.RUnlock()
	slices.SortFunc(out, func(a, b types.Address) int {
		return a.Cmp(b)
	})
	return out
}

// GetPatch returns a deep copy of the stored AccountPool patch (including
// account SetFrontier keys) for (addr, hh), or (nil, false) if absent.
// Never mutates ap.managers on a miss.
func (ap *AccountPool) GetPatch(addr types.Address, hh types.HashHeight) (*storage.Patch, bool) {
	ap.mu.RLock()
	defer ap.mu.RUnlock()
	mgr, ok := ap.managers[addr]
	if !ok || len(mgr.entries) == 0 {
		return nil, false
	}
	for _, e := range mgr.entries {
		if e.block.Identifier() == hh {
			return e.storedPatch.Clone(), true
		}
	}
	return nil, false
}

// IsOversizedReported reports whether addr is tracked in the bounded
// oversizedReported LRU.
func (ap *AccountPool) IsOversizedReported(addr types.Address) bool {
	ap.mu.RLock()
	defer ap.mu.RUnlock()
	return ap.oversizedReported.contains(addr)
}

// OversizedReportedLen returns the current number of entries in the bounded
// oversizedReported LRU (always <= OversizedReportedLRUCap).
func (ap *AccountPool) OversizedReportedLen() int {
	ap.mu.RLock()
	defer ap.mu.RUnlock()
	return ap.oversizedReported.len()
}

func (ap *AccountPool) acquireRawStableView() *storage.FrontierView {
	if ap.stable == nil {
		return nil
	}
	return ap.stable.AcquireView()
}

func (ap *AccountPool) releaseFuncFor(view *storage.FrontierView) func() {
	if view == nil {
		return noopRelease
	}
	if c := ap.cachedRel.Load(); c != nil && c.view == view {
		return c.fn
	}
	fn := view.Release
	ap.cachedRel.Store(&cachedViewRelease{view: view, fn: fn})
	return fn
}

var accountFrontierKeyPool = sync.Pool{
	New: func() any {
		var buf [1 + types.AddressSize + 1]byte
		buf[0] = PrefixMomentumAccountStore
		buf[1+types.AddressSize] = KeyFrontierIdentifier
		return &buf
	},
}

func readCommittedFrontier(addr types.Address, view *storage.FrontierView) (types.HashHeight, error) {
	if view == nil {
		return types.ZeroHashHeight, nil
	}
	keyBuf := accountFrontierKeyPool.Get().(*[1 + types.AddressSize + 1]byte)
	copy(keyBuf[1:1+types.AddressSize], addr[:])

	var hh types.HashHeight
	ok, err := view.ViewValue(keyBuf[:], func(raw []byte) error {
		var decErr error
		hh, decErr = nom.DecodeHashHeightProto(raw)
		if decErr != nil {
			return fmt.Errorf("%w: account frontier identifier: %v", ErrCorruptEncoding, decErr)
		}
		return nil
	})
	accountFrontierKeyPool.Put(keyBuf)
	if err != nil || !ok {
		return types.ZeroHashHeight, err
	}
	return hh, nil
}

// GetFrontierAccountStore returns a read-only AccountStore at addr's latest
// state (committed frontier + any uncommitted blocks) together with a release
// function the caller MUST call once finished.
//
// Zero-alloc read miss guarantee (spec/01 §4.2, spec/04 §3.2): when addr has no
// uncommitted blocks, this NEVER mutates ap.managers and NEVER allocates a
// FlatOverlay, returning a direct read-only view over the MVCC FrontierView.
func (ap *AccountPool) GetFrontierAccountStore(addr types.Address) (*AccountStore, func()) {
	pref := AccountStorePrefix(addr)

	ap.mu.RLock()
	view := ap.acquireRawStableView()
	mgr, ok := ap.managers[addr]
	if !ok || len(mgr.entries) == 0 {
		ap.mu.RUnlock()
		return NewAccountStoreReader(addr, view, nil, pref[:]), ap.releaseFuncFor(view)
	}
	entries := make([]uncommittedEntry, len(mgr.entries))
	copy(entries, mgr.entries)
	ap.mu.RUnlock()

	committedHH, err := readCommittedFrontier(addr, view)
	if err != nil {
		view.Release()
		return NewAccountStoreReader(addr, nil, nil, pref[:]), noopRelease
	}

	startIdx := 0
	for startIdx < len(entries) && entries[startIdx].block.Height <= committedHH.Height {
		startIdx++
	}
	if startIdx < len(entries) {
		prevH, prevHeight, _, linkErr := blockLinkInfo(entries[startIdx].block)
		if linkErr != nil || prevH != committedHH.Hash || prevHeight != committedHH.Height {
			startIdx = len(entries)
		}
	}
	if startIdx >= len(entries) {
		return NewAccountStoreReader(addr, view, nil, pref[:]), ap.releaseFuncFor(view)
	}

	ov := storage.NewFlatOverlay(view, nil, pref[:])
	for i := startIdx; i < len(entries); i++ {
		applyPatchToOverlay(ov, entries[i].storedPatch)
	}
	return NewAccountStoreReader(addr, &overlayKVReader{ov: ov}, nil, nil), ap.releaseFuncFor(view)
}

// FrontierAccountStoreOverMomentumStoreErr returns a read-only AccountStore at
// addr's latest state (ms's committed frontier + any uncommitted AccountPool
// blocks linking cleanly to it) WITHOUT acquiring an extra FrontierView,
// returning an error if reading addr's committed frontier identifier fails.
func (ap *AccountPool) FrontierAccountStoreOverMomentumStoreErr(ms *MomentumStore, addr types.Address) (*AccountStore, error) {
	if ms == nil {
		return nil, nil
	}
	if ap == nil {
		return ms.GetAccountStore(addr), nil
	}
	ap.mu.RLock()
	mgr, ok := ap.managers[addr]
	if !ok || len(mgr.entries) == 0 {
		ap.mu.RUnlock()
		return ms.GetAccountStore(addr), nil
	}
	entries := make([]uncommittedEntry, len(mgr.entries))
	copy(entries, mgr.entries)
	ap.mu.RUnlock()

	baseAS := ms.GetAccountStore(addr)
	committedHH, err := baseAS.Identifier()
	if err != nil {
		return nil, err
	}

	startIdx := 0
	for startIdx < len(entries) && entries[startIdx].block.Height <= committedHH.Height {
		startIdx++
	}
	if startIdx < len(entries) {
		prevH, prevHeight, _, linkErr := blockLinkInfo(entries[startIdx].block)
		if linkErr != nil || prevH != committedHH.Hash || prevHeight != committedHH.Height {
			startIdx = len(entries)
		}
	}
	if startIdx >= len(entries) {
		return baseAS, nil
	}

	pref := AccountStorePrefix(addr)
	ov := storage.NewFlatOverlay(ms.KVReader(), nil, pref[:])
	for i := startIdx; i < len(entries); i++ {
		applyPatchToOverlay(ov, entries[i].storedPatch)
	}
	return NewAccountStoreReader(addr, &overlayKVReader{ov: ov}, nil, nil), nil
}

// FrontierAccountStoreOverMomentumStore returns a read-only AccountStore at
// addr's latest state (ms's committed frontier + any uncommitted AccountPool
// blocks linking cleanly to it) WITHOUT acquiring an extra FrontierView, so
// ms's own lifetime governs the returned store with zero extra view releases
// and zero allocations on uncommitted misses.
func (ap *AccountPool) FrontierAccountStoreOverMomentumStore(ms *MomentumStore, addr types.Address) *AccountStore {
	as, err := ap.FrontierAccountStoreOverMomentumStoreErr(ms, addr)
	if err != nil {
		if ms == nil {
			return nil
		}
		return ms.GetAccountStore(addr)
	}
	return as
}

// GetAccountStore returns a read-only AccountStore positioned at exact state
// (addr, hh), or (nil, noop, nil) if hh is neither the committed frontier nor
// an uncommitted entry for addr.
//
// Never mutates ap.managers on a miss.
func (ap *AccountPool) GetAccountStore(addr types.Address, hh types.HashHeight) (*AccountStore, func(), error) {
	// Fast-reject malformed non-canonical identifiers with 0 store reads and 0 allocs.
	if (hh.Height == 0) != (hh.Hash == types.ZeroHash) {
		return nil, noopRelease, nil
	}

	ap.mu.RLock()
	view := ap.acquireRawStableView()
	mgr, ok := ap.managers[addr]
	if !ok || len(mgr.entries) == 0 {
		ap.mu.RUnlock()
		committedHH, err := readCommittedFrontier(addr, view)
		if err != nil {
			view.Release()
			return nil, noopRelease, err
		}
		if hh != committedHH {
			view.Release()
			return nil, noopRelease, nil
		}
		pref := AccountStorePrefix(addr)
		return NewAccountStoreReader(addr, view, nil, pref[:]), ap.releaseFuncFor(view), nil
	}
	entries := make([]uncommittedEntry, len(mgr.entries))
	copy(entries, mgr.entries)
	ap.mu.RUnlock()

	committedHH, err := readCommittedFrontier(addr, view)
	if err != nil {
		view.Release()
		return nil, noopRelease, err
	}

	// Exact match on committed frontier: direct read-only store!
	if hh == committedHH {
		pref := AccountStorePrefix(addr)
		return NewAccountStoreReader(addr, view, nil, pref[:]), ap.releaseFuncFor(view), nil
	}

	startIdx := 0
	for startIdx < len(entries) && entries[startIdx].block.Height <= committedHH.Height {
		startIdx++
	}
	if startIdx < len(entries) {
		prevH, prevHeight, _, linkErr := blockLinkInfo(entries[startIdx].block)
		if linkErr != nil || prevH != committedHH.Hash || prevHeight != committedHH.Height {
			startIdx = len(entries)
		}
	}

	// Search surviving linked uncommitted entries for exact (Hash, Height) match.
	matchIdx := -1
	for i := startIdx; i < len(entries); i++ {
		if entries[i].block.Identifier() == hh {
			matchIdx = i
			break
		}
	}
	if matchIdx < 0 {
		view.Release()
		return nil, noopRelease, nil
	}

	pref := AccountStorePrefix(addr)
	ov := storage.NewFlatOverlay(view, nil, pref[:])
	for i := startIdx; i <= matchIdx; i++ {
		applyPatchToOverlay(ov, entries[i].storedPatch)
	}
	return NewAccountStoreReader(addr, &overlayKVReader{ov: ov}, nil, nil), ap.releaseFuncFor(view), nil
}

// blockLinkInfo extracts the parent (prevHash, prevHeight) that block (or its
// first descendant block) must link to, along with the lowest height occupied
// by this transaction.
func blockLinkInfo(b *nom.AccountBlock) (prevHash types.Hash, prevHeight uint64, startHeight uint64, err error) {
	if b == nil {
		return types.ZeroHash, 0, 0, nom.ErrNilAccountBlock
	}
	if b.Height == 0 {
		return types.ZeroHash, 0, 0, ErrInvalidBlockHeight
	}
	if len(b.DescendantBlocks) == 0 {
		return b.PreviousHash, b.Height - 1, b.Height, nil
	}
	first := b.DescendantBlocks[0]
	if first == nil || first.Height == 0 {
		return types.ZeroHash, 0, 0, ErrInvalidBlockHeight
	}
	if first.Address != b.Address {
		return types.ZeroHash, 0, 0, ErrAccountAddressMismatch
	}
	// Verify internal contiguity and address ownership across descendants -> parent.
	curH := first.Height
	curHash := first.Hash
	for i := 1; i < len(b.DescendantBlocks); i++ {
		d := b.DescendantBlocks[i]
		if d == nil || d.Height != curH+1 || d.PreviousHash != curHash {
			return types.ZeroHash, 0, 0, ErrAccountBlockGap
		}
		if d.Address != b.Address {
			return types.ZeroHash, 0, 0, ErrAccountAddressMismatch
		}
		curH = d.Height
		curHash = d.Hash
	}
	if b.Height != curH+1 || b.PreviousHash != curHash {
		return types.ZeroHash, 0, 0, ErrAccountBlockGap
	}
	return first.PreviousHash, first.Height - 1, first.Height, nil
}

// buildStoredAccountPatch clones changes and appends the 3 SetFrontier Put
// mutations ([0x00], [0x01]||hash, [0x02]||be_u64(h)) for each DescendantBlock
// (in slice order) and then for block itself (spec/03 §4.1 bullet 3).
func buildStoredAccountPatch(block *nom.AccountBlock, changes *storage.Patch) (*storage.Patch, error) {
	p := storage.NewPatch()
	if changes != nil {
		p = changes.Clone()
	}

	appendSetFrontier := func(b *nom.AccountBlock) error {
		blkBytes, err := b.SerializeProto()
		if err != nil {
			return err
		}
		hhBytes := nom.SerializeHashHeightProto(b.Identifier())

		var hashKey [1 + types.HashSize]byte
		hashKey[0] = PrefixHeightByHash
		copy(hashKey[1:], b.Hash[:])

		var heightVal [8]byte
		binary.BigEndian.PutUint64(heightVal[:], b.Height)

		var heightKey [9]byte
		heightKey[0] = PrefixEntryByHeight
		copy(heightKey[1:9], heightVal[:])

		p.Put([]byte{KeyFrontierIdentifier}, hhBytes)
		p.Put(hashKey[:], heightVal[:])
		p.Put(heightKey[:], blkBytes)
		return nil
	}

	for _, d := range block.DescendantBlocks {
		if d == nil {
			return nil, nom.ErrNilAccountBlock
		}
		if err := appendSetFrontier(d); err != nil {
			return nil, err
		}
	}
	if err := appendSetFrontier(block); err != nil {
		return nil, err
	}
	return p, nil
}

// extractAccountStatePatch returns a Patch containing all non-SetFrontier state
// entries ([0x03] balances, [0x04] storage, [0x05] chainPlasma, [0x06] received,
// [0x07] sequencer cursor) from a stored AccountPool patch.
func extractAccountStatePatch(stored *storage.Patch) *storage.Patch {
	out := storage.NewPatch()
	if stored == nil {
		return out
	}
	for _, e := range stored.Entries() {
		if IsStoreFrontierKey(e.Key) {
			continue
		}
		if e.Deleted {
			out.Delete(e.Key)
		} else {
			out.Put(e.Key, e.Value)
		}
	}
	return out
}

// compareUncommittedPriority compares incoming vs existing according to
// spec/04 §3.2 and spec/10 §3 #9:
//   - Post-DP (isDP=true): pow.HigherPrice(incoming, existing, pF, pW, true).
//   - Pre-DP (isDP=false): cross-multiplied TotalPlasma/BasePlasma ratio.
//   - Exact priority tie: strictly SMALLER 32-byte Hash wins (bytes.Compare < 0).
//
// Returns nil if incoming strictly beats existing; otherwise returns
// pow.ErrBlockPriceWorse or ErrForkLostTieBreak.
func compareUncommittedPriority(incoming, existing *nom.AccountBlock, isDP bool, pF, pW uint64) error {
	var priceCmp int
	if isDP {
		c, _ := pow.HigherPrice(
			incoming.FusedPlasma, incoming.Difficulty, incoming.BasePlasma,
			existing.FusedPlasma, existing.Difficulty, existing.BasePlasma,
			pF, pW, true,
		)
		priceCmp = c
	} else {
		lhs, _ := common.FromUint64(incoming.TotalPlasma).Mul(common.FromUint64(existing.BasePlasma))
		rhs, _ := common.FromUint64(existing.TotalPlasma).Mul(common.FromUint64(incoming.BasePlasma))
		priceCmp = lhs.Cmp(rhs)
	}

	if priceCmp < 0 {
		return pow.ErrBlockPriceWorse
	}
	if priceCmp > 0 {
		return nil
	}
	// Exact priority tie: strictly smaller 32-byte Hash wins in AccountPool!
	if bytes.Compare(incoming.Hash[:], existing.Hash[:]) < 0 {
		return nil
	}
	return ErrForkLostTieBreak
}

// AddAccountBlockTransaction inserts tx into the account's uncommitted chain,
// enforcing MaxUncommittedBlocksPerAccount=500 (user fast-forward blocks only),
// embedded non-zero ChangesHash immutability, uncommitted fork replacement with
// strictly-smaller-hash tie-breaking, and SetFrontier patch persistence.
//
// Unticketed: refused with ErrAccountPoolReorgInProgress only while a reorg
// window is open (and with the terminal ErrAccountPoolAdmissionHalted error
// once the fence is poisoned). External admissions that validate tx against frontier state
// MUST use AdmitAccountBlockTransaction (or AwaitAdmissionTicket +
// AddAccountBlockTransactionWithTicket) so validation reads that overlap a
// reorg window are never admitted (LUP-196).
func (ap *AccountPool) AddAccountBlockTransaction(tx *AccountBlockTransaction, isDP bool, pF, pW uint64) error {
	return ap.addAccountBlockTransaction(nil, tx, isDP, pF, pW, PriceGrace{})
}

// AddAccountBlockTransactionWithGrace is AddAccountBlockTransaction with an
// optional secondary parent-momentum PriceGrace checked ONLY on Case-1
// fast-forward append. Case-2 fork priority still uses exact frontier (pF, pW).
func (ap *AccountPool) AddAccountBlockTransactionWithGrace(tx *AccountBlockTransaction, isDP bool, pF, pW uint64, grace PriceGrace) error {
	return ap.addAccountBlockTransaction(nil, tx, isDP, pF, pW, grace)
}

// AddAccountBlockTransactionWithTicket is AddAccountBlockTransaction fenced by
// ticket: the insert is refused with ErrAccountPoolReorgInProgress when a
// momentum reorg window is open OR has opened since ticket was issued, so a
// block validated against transient reorg state is never admitted and an
// admitted block is always captured by the next reorg snapshot (LUP-196).
func (ap *AccountPool) AddAccountBlockTransactionWithTicket(ticket AdmissionTicket, tx *AccountBlockTransaction, isDP bool, pF, pW uint64) error {
	return ap.addAccountBlockTransaction(&ticket, tx, isDP, pF, pW, PriceGrace{})
}

func (ap *AccountPool) addAccountBlockTransaction(ticket *AdmissionTicket, tx *AccountBlockTransaction, isDP bool, pF, pW uint64, grace PriceGrace) error {
	if tx == nil || tx.Block == nil {
		return ErrNilAccountTransaction
	}
	incoming := tx.Block.Copy()
	prevHash, prevHeight, startHeight, err := blockLinkInfo(incoming)
	if err != nil {
		return err
	}
	storedPatch, err := buildStoredAccountPatch(incoming, tx.Changes)
	if err != nil {
		return err
	}

	addr := incoming.Address
	prevID := types.HashHeight{Hash: prevHash, Height: prevHeight}

	var evictedBatches []accountDeletionBatch
	var deleted []*nom.AccountBlock
	var inserted []*nom.AccountBlock

	ap.mu.Lock()
	if err := ap.admissionFenceLocked(ticket); err != nil {
		ap.mu.Unlock()
		return err
	}
	view := ap.acquireRawStableView()
	var admittedAt uint64
	if view != nil {
		admittedAt = view.Height
	}
	committedHH, err := readCommittedFrontier(addr, view)
	if err != nil {
		if view != nil {
			view.Release()
		}
		ap.mu.Unlock()
		return err
	}

	if startHeight <= committedHH.Height {
		if view != nil {
			view.Release()
		}
		ap.mu.Unlock()
		return ErrAccountHeightAlreadyConfirmed
	}

	effIsDP := isDP
	effPF, effPW := pF, pW
	effGrace := grace

	if view != nil && view.Height > 1 && !types.IsEmbeddedAddress(addr) {
		var sporkIdx *SporkIndex
		var cc *cache.ChainCache
		var rollbackSeq *atomic.Uint64
		var frontierHdrCache *atomic.Pointer[cachedMomentumHeader]
		if h := ap.momHelpers.Load(); h != nil {
			sporkIdx = h.sporkIdx
			cc = h.chainCache
			rollbackSeq = h.rollbackSeq
			frontierHdrCache = h.frontierHdrCache
		}
		ms := NewMomentumStoreReader(view, nil, sporkIdx, nil)
		ms.SetChainCache(cc)
		ms.SetRollbackSeq(rollbackSeq)
		ms.setFrontierHeaderCache(frontierHdrCache)
		if vs, ok := ap.stable.(*storage.VersionedStore); ok && (sporkIdx != nil || cc != nil) {
			ms.SetCanonicalStore(vs)
		}
		req, reqErr := NewAcknowledgementRequirement(ms)
		if reqErr != nil {
			view.Release()
			ap.mu.Unlock()
			return reqErr
		}
		if req.Active() {
			if checkErr := req.Check(incoming); checkErr != nil {
				view.Release()
				ap.mu.Unlock()
				return checkErr
			}
		}
		// Bind Dynamic Plasma frontier prices and any requested 1-step parent
		// grace directly to the SAME admission FrontierView that supplies
		// admittedAt, so a concurrent canonical commit between ApplyBlock and
		// insertion can never widen parent grace beyond 1 momentum or grant a
		// Case-2 TTL reset to a block underpriced at admittedAt.
		if sporkIdx != nil {
			effIsDP = sporkIdx.IsSporkActiveAt(view.Height, types.DynamicPlasmaSpork)
			if effIsDP {
				if fm, fmErr := ms.FrontierHeader(); fmErr == nil && fm != nil {
					effPF, effPW = pow.ActivePrices(fm.Version, fm.NextFusionPrice, fm.NextWorkPrice)
					if grace.FusionPrice >= pow.MinResourcePrice && grace.WorkPrice >= pow.MinResourcePrice {
						effGrace = PriceGrace{}
						if pPF, pPW, ok, pErr := ms.FrontierParentPrices(); pErr == nil && ok {
							effGrace.FusionPrice, effGrace.WorkPrice = pPF, pPW
						}
					}
				}
			} else {
				effPF, effPW = pow.MinResourcePrice, pow.MinResourcePrice
				effGrace = PriceGrace{}
			}
		}
	}
	if view != nil {
		view.Release()
	}

	mgr := ap.managers[addr]
	// Prune any stale prefix or unlinked entries superseded by committedHH.
	if mgr != nil {
		if ap.pruneConfirmedPrefixLocked(addr, mgr, committedHH, &deleted) && admittedAt > 0 {
			mgr.headSinceHeight = admittedAt
			ap.noteHeadSinceLocked(addr, admittedAt)
		}
		if len(mgr.entries) == 0 {
			ap.removeManagerLocked(addr, mgr)
			mgr = nil
		}
	}

	curFrontier := committedHH
	if mgr != nil && len(mgr.entries) > 0 {
		curFrontier = mgr.entries[len(mgr.entries)-1].block.Identifier()
	}

	// Case 1: Fast-forward append at current frontier.
	if prevID == curFrontier {
		if !types.IsEmbeddedAddress(addr) {
			if effIsDP && effPF >= pow.MinResourcePrice && effPW >= pow.MinResourcePrice && incoming.BasePlasma > 0 {
				valid := pow.ValidPrice(incoming.FusedPlasma, incoming.Difficulty, incoming.BasePlasma, effPF, effPW, true)
				if !valid && effGrace.FusionPrice >= pow.MinResourcePrice && effGrace.WorkPrice >= pow.MinResourcePrice {
					valid = pow.ValidPrice(incoming.FusedPlasma, incoming.Difficulty, incoming.BasePlasma, effGrace.FusionPrice, effGrace.WorkPrice, true)
				}
				if !valid {
					ap.mu.Unlock()
					ap.notifyEvents(addr, deleted, nil)
					return pow.ErrBlockPriceTooSmall
				}
			}
			if mgr != nil && len(mgr.entries) >= ap.maxUncommitted {
				ap.oversizedReported.add(addr)
				ap.mu.Unlock()
				ap.notifyEvents(addr, deleted, nil)
				return ErrUncommittedPoolFull
			}
			if !ap.evictForUserAdmissionLocked(addr, mgr == nil, &evictedBatches) {
				ap.mu.Unlock()
				ap.notifyEvents(addr, deleted, nil)
				return ErrUncommittedPoolFull
			}
		}
		if mgr == nil {
			mgr = ap.attachManagerLocked(addr)
			mgr.headSinceHeight = admittedAt
			ap.noteHeadSinceLocked(addr, admittedAt)
		}
		mgr.entries = append(mgr.entries, uncommittedEntry{
			block:            incoming,
			storedPatch:      storedPatch,
			admittedAtHeight: admittedAt,
		})
		ap.addBlocksLocked(addr, 1)
		inserted = append(inserted, incoming.Copy())
		ap.mu.Unlock()
		ap.notifyDeletionBatches(evictedBatches)
		ap.notifyEvents(addr, deleted, inserted)
		return nil
	}

	// Case 2: Competing uncommitted fork replacing an existing uncommitted slot.
	if mgr == nil || len(mgr.entries) == 0 {
		ap.mu.Unlock()
		ap.notifyEvents(addr, deleted, nil)
		return ErrAccountBlockGap
	}

	replaceIdx := -1
	if prevID == committedHH {
		replaceIdx = 0
	} else {
		for i := 0; i < len(mgr.entries)-1; i++ {
			if mgr.entries[i].block.Identifier() == prevID {
				replaceIdx = i + 1
				break
			}
		}
	}
	if replaceIdx < 0 {
		ap.mu.Unlock()
		ap.notifyEvents(addr, deleted, nil)
		return ErrAccountBlockGap
	}

	existingEntry := &mgr.entries[replaceIdx]
	existing := existingEntry.block
	if existing.Hash == incoming.Hash && existing.Height == incoming.Height {
		// Same-hash embedded ContractReceive canonicalization: if an uncommitted
		// ContractReceive had non-zero unhashed BasePlasma/TotalPlasma fields while
		// incoming carries canonical zero plasma with identical ChangesHash, update
		// the entry in-place so poisoned plasma fields never stay stuck in pool.
		if types.IsEmbeddedAddress(addr) &&
			incoming.BlockType == nom.BlockTypeContractReceive &&
			existing.ChangesHash == incoming.ChangesHash &&
			(existing.BasePlasma != 0 || existing.TotalPlasma != 0) &&
			incoming.BasePlasma == 0 && incoming.TotalPlasma == 0 {
			existingEntry.block = incoming.Copy()
			if tx.Changes != nil {
				existingEntry.storedPatch = storedPatch
			} else if canonPatch, pErr := buildStoredAccountPatch(incoming, extractAccountStatePatch(existingEntry.storedPatch)); pErr == nil {
				existingEntry.storedPatch = canonPatch
			}
			ap.mu.Unlock()
			ap.notifyEvents(addr, deleted, nil)
			return nil
		}
		ap.mu.Unlock()
		ap.notifyEvents(addr, deleted, nil)
		return ErrBlockAlreadyInPool
	}
	if types.IsEmbeddedAddress(addr) && existing.ChangesHash != types.ZeroHash {
		ap.mu.Unlock()
		ap.notifyEvents(addr, deleted, nil)
		return ErrEmbeddedBlockImmutable
	}

	if err := compareUncommittedPriority(incoming, existing, effIsDP, effPF, effPW); err != nil {
		ap.mu.Unlock()
		ap.notifyEvents(addr, deleted, nil)
		return err
	}

	// Incoming wins: pop entries[replaceIdx:] (clearing truncated slots for GC) and install incoming.
	poppedCount := len(mgr.entries) - replaceIdx
	for i := len(mgr.entries) - 1; i >= replaceIdx; i-- {
		deleted = append(deleted, mgr.entries[i].block.Copy())
	}
	clear(mgr.entries[replaceIdx:])
	mgr.entries = append(mgr.entries[:replaceIdx], uncommittedEntry{
		block:            incoming,
		storedPatch:      storedPatch,
		admittedAtHeight: admittedAt,
	})
	if replaceIdx == 0 {
		// Only reset the stalled-head TTL clock when the replacement is
		// price-valid at the admission frontier (or pre-DP); otherwise an
		// underpriced equal-priority smaller-hash fork could pin an account
		// past UncommittedUserBlockTTL indefinitely.
		priceValidAtFrontier := !effIsDP || effPF < pow.MinResourcePrice || effPW < pow.MinResourcePrice ||
			incoming.BasePlasma == 0 ||
			pow.ValidPrice(incoming.FusedPlasma, incoming.Difficulty, incoming.BasePlasma, effPF, effPW, true)
		if priceValidAtFrontier {
			mgr.headSinceHeight = admittedAt
			ap.noteHeadSinceLocked(addr, admittedAt)
		}
	}
	ap.addBlocksLocked(addr, 1-poppedCount)
	inserted = append(inserted, incoming.Copy())

	ap.mu.Unlock()
	ap.notifyEvents(addr, deleted, inserted)
	return nil
}

// ForceAddAccountBlockTransaction authoritatively adds or replaces tx in
// AccountPool (spec/04 §3.2, spec/09 §3.3):
//   - Exempt from MaxUncommittedBlocksPerAccount=500.
//   - Exempt from embedded immutability and price/hash tie-break checks.
//   - If an uncommitted block with the same (Hash, Height) exists with unequal
//     wire bytes (!EqualBytes) or a different patch, pops higher uncommitted
//     blocks, replaces the slot with tx, and replays all higher uncommitted
//     blocks that still link cleanly.
//   - Refused with ErrAccountPoolReorgInProgress while a momentum reorg window
//     is open, since RestoreUncommitted would silently discard it, and with
//     ErrAccountPoolAdmissionHalted once the fence is poisoned (LUP-196).
func (ap *AccountPool) ForceAddAccountBlockTransaction(tx *AccountBlockTransaction) error {
	if tx == nil || tx.Block == nil {
		return ErrNilAccountTransaction
	}
	incoming := tx.Block.Copy()
	prevHash, prevHeight, startHeight, err := blockLinkInfo(incoming)
	if err != nil {
		return err
	}
	storedPatch, err := buildStoredAccountPatch(incoming, tx.Changes)
	if err != nil {
		return err
	}

	addr := incoming.Address
	prevID := types.HashHeight{Hash: prevHash, Height: prevHeight}

	var deleted []*nom.AccountBlock
	var inserted []*nom.AccountBlock

	ap.mu.Lock()
	if err := ap.admissionFenceLocked(nil); err != nil {
		ap.mu.Unlock()
		return err
	}
	view := ap.acquireRawStableView()
	var admittedAt uint64
	if view != nil {
		admittedAt = view.Height
	}
	committedHH, err := readCommittedFrontier(addr, view)
	if view != nil {
		view.Release()
	}
	if err != nil {
		ap.mu.Unlock()
		return err
	}

	if startHeight <= committedHH.Height {
		ap.mu.Unlock()
		return ErrAccountHeightAlreadyConfirmed
	}

	mgr := ap.managers[addr]
	if mgr != nil {
		if ap.pruneConfirmedPrefixLocked(addr, mgr, committedHH, &deleted) && admittedAt > 0 {
			mgr.headSinceHeight = admittedAt
			ap.noteHeadSinceLocked(addr, admittedAt)
		}
		if len(mgr.entries) == 0 {
			ap.removeManagerLocked(addr, mgr)
			mgr = nil
		}
	}

	curFrontier := committedHH
	if mgr != nil && len(mgr.entries) > 0 {
		curFrontier = mgr.entries[len(mgr.entries)-1].block.Identifier()
	}

	// Case 1: Fast-forward append (exempt from 500 cap!).
	if prevID == curFrontier {
		if mgr == nil {
			mgr = ap.attachManagerLocked(addr)
			mgr.headSinceHeight = admittedAt
			ap.noteHeadSinceLocked(addr, admittedAt)
		}
		mgr.entries = append(mgr.entries, uncommittedEntry{
			block:            incoming,
			storedPatch:      storedPatch,
			admittedAtHeight: admittedAt,
		})
		ap.addBlocksLocked(addr, 1)
		ap.forceAddDirty.Store(true)
		inserted = append(inserted, incoming.Copy())
		ap.mu.Unlock()
		ap.notifyEvents(addr, deleted, inserted)
		return nil
	}

	if mgr == nil || len(mgr.entries) == 0 {
		ap.mu.Unlock()
		ap.notifyEvents(addr, deleted, nil)
		return ErrAccountBlockGap
	}

	replaceIdx := -1
	if prevID == committedHH {
		replaceIdx = 0
	} else {
		for i := 0; i < len(mgr.entries)-1; i++ {
			if mgr.entries[i].block.Identifier() == prevID {
				replaceIdx = i + 1
				break
			}
		}
	}
	if replaceIdx < 0 {
		ap.mu.Unlock()
		ap.notifyEvents(addr, deleted, nil)
		return ErrAccountBlockGap
	}

	existing := mgr.entries[replaceIdx]
	// Case 2: Same (Hash, Height) -> idempotent if EqualBytes && same patch;
	// otherwise pop higher uncommitted blocks, replace with incoming, and replay
	// all higher uncommitted blocks that still link cleanly.
	if existing.block.Hash == incoming.Hash && existing.block.Height == incoming.Height {
		if existing.block.EqualBytes(incoming) && bytes.Equal(existing.storedPatch.Dump(), storedPatch.Dump()) {
			ap.mu.Unlock()
			ap.notifyEvents(addr, deleted, nil)
			return nil
		}
		var tail []uncommittedEntry
		if replaceIdx+1 < len(mgr.entries) {
			tail = make([]uncommittedEntry, len(mgr.entries)-(replaceIdx+1))
			copy(tail, mgr.entries[replaceIdx+1:])
		}

		keptAdmitted := existing.admittedAtHeight
		if keptAdmitted == 0 {
			keptAdmitted = admittedAt
		}
		poppedCount := len(mgr.entries) - replaceIdx
		for i := len(mgr.entries) - 1; i >= replaceIdx; i-- {
			deleted = append(deleted, mgr.entries[i].block.Copy())
		}
		clear(mgr.entries[replaceIdx:])
		mgr.entries = append(mgr.entries[:replaceIdx], uncommittedEntry{
			block:            incoming,
			storedPatch:      storedPatch,
			admittedAtHeight: keptAdmitted,
		})
		ap.addBlocksLocked(addr, 1-poppedCount)
		ap.forceAddDirty.Store(true)
		inserted = append(inserted, incoming.Copy())

		// Replay higher uncommitted blocks cleanly (same identifier preserves links).
		for _, te := range tail {
			tPrevHash, tPrevHeight, _, tErr := blockLinkInfo(te.block)
			if tErr != nil {
				break
			}
			curTop := mgr.entries[len(mgr.entries)-1].block.Identifier()
			if tPrevHash != curTop.Hash || tPrevHeight != curTop.Height {
				break
			}
			mgr.entries = append(mgr.entries, te)
			ap.addBlocksLocked(addr, 1)
			inserted = append(inserted, te.block.Copy())
		}

		ap.mu.Unlock()
		ap.notifyEvents(addr, deleted, inserted)
		return nil
	}

	// Case 3: Different hash at replaceIdx -> pop [replaceIdx:] and install incoming.
	poppedCount := len(mgr.entries) - replaceIdx
	for i := len(mgr.entries) - 1; i >= replaceIdx; i-- {
		deleted = append(deleted, mgr.entries[i].block.Copy())
	}
	clear(mgr.entries[replaceIdx:])
	mgr.entries = append(mgr.entries[:replaceIdx], uncommittedEntry{
		block:            incoming,
		storedPatch:      storedPatch,
		admittedAtHeight: admittedAt,
	})
	if replaceIdx == 0 {
		mgr.headSinceHeight = admittedAt
		ap.noteHeadSinceLocked(addr, admittedAt)
	}
	ap.addBlocksLocked(addr, 1-poppedCount)
	ap.forceAddDirty.Store(true)
	inserted = append(inserted, incoming.Copy())

	ap.mu.Unlock()
	ap.notifyEvents(addr, deleted, inserted)
	return nil
}

// SnapshotUncommitted deep-copies uncommitted state for the listed addresses,
// or for the entire pool when len(addrs) == 0, so failed side-chain imports
// can restore uncommitted pool state bit-for-bit via RestoreUncommitted.
func (ap *AccountPool) SnapshotUncommitted(addrs ...types.Address) *AccountPoolSnapshot {
	ap.mu.RLock()
	defer ap.mu.RUnlock()

	if len(addrs) == 0 {
		return ap.snapshotUncommittedLocked()
	}

	snap := &AccountPoolSnapshot{
		full:      false,
		accounts:  make(map[types.Address][]uncommittedEntry, len(addrs)),
		headSince: make(map[types.Address]uint64, len(addrs)),
	}
	for _, addr := range addrs {
		mgr, ok := ap.managers[addr]
		if !ok || len(mgr.entries) == 0 {
			snap.accounts[addr] = nil // explicitly record absence so restore removes transient additions
			continue
		}
		cp := make([]uncommittedEntry, len(mgr.entries))
		for i, e := range mgr.entries {
			cp[i] = e.clone()
		}
		snap.accounts[addr] = cp
		snap.headSince[addr] = mgr.headSinceHeight
	}
	return snap
}

// snapshotUncommittedLocked deep-copies the entire pool, recording the FIFO
// eviction order so restoreUncommittedLocked can rebuild it exactly. Caller
// MUST hold ap.mu.
func (ap *AccountPool) snapshotUncommittedLocked() *AccountPoolSnapshot {
	snap := &AccountPoolSnapshot{
		full:      true,
		accounts:  make(map[types.Address][]uncommittedEntry, len(ap.managers)),
		headSince: make(map[types.Address]uint64, len(ap.managers)),
		order:     make([]types.Address, 0, len(ap.managers)),
	}
	capture := func(addr types.Address, mgr *accountManager) {
		cp := make([]uncommittedEntry, len(mgr.entries))
		for i, e := range mgr.entries {
			cp[i] = e.clone()
		}
		snap.accounts[addr] = cp
		snap.headSince[addr] = mgr.headSinceHeight
		snap.order = append(snap.order, addr)
	}
	// Evictable (non-embedded) managers, oldest first.
	for e := ap.evictOrder.Front(); e != nil; e = e.Next() {
		addr := e.Value.(types.Address)
		if mgr := ap.managers[addr]; mgr != nil && mgr.orderElem == e && len(mgr.entries) > 0 {
			capture(addr, mgr)
		}
	}
	// Managers outside the eviction order (embedded contracts), in a
	// deterministic address order.
	var rest []types.Address
	for addr, mgr := range ap.managers {
		if _, captured := snap.accounts[addr]; !captured && len(mgr.entries) > 0 {
			rest = append(rest, addr)
		}
	}
	slices.SortFunc(rest, func(a, b types.Address) int {
		return a.Cmp(b)
	})
	for _, addr := range rest {
		capture(addr, ap.managers[addr])
	}
	return snap
}

// RestoreUncommitted restores uncommitted pool state bit-for-bit from snap.
func (ap *AccountPool) RestoreUncommitted(snap *AccountPoolSnapshot) {
	if snap == nil {
		return
	}

	ap.mu.Lock()
	defer ap.mu.Unlock()
	ap.restoreUncommittedLocked(snap)
}

// -----------------------------------------------------------------------------
// Momentum reorg admission fence (LUP-196)
// -----------------------------------------------------------------------------
//
// ReorgManager snapshots the pool before rolling the canonical chain back and
// restores that snapshot wholesale if the candidate side-chain fails. Without a
// fence, an external admission (RPC publishRawTransaction, P2P TxMsg,
// AutoReceiver, ContractUpdater) could (a) be validated against the transient
// rolled-back / partially imported side-chain state, and (b) be inserted after
// the snapshot, report success, and then be silently wiped by the restore.
//
// The fence is a seqlock epoch inside an immutable reorgFenceState, published
// only under mu by the reorg (which already holds L1) and checked under mu by
// every external insert:
//
//   - BeginReorgWindow snapshots the pool AND then publishes an odd epoch in
//     the same mu critical section, so every insert that succeeded before the
//     window is inside the snapshot (and a panic while building the snapshot
//     never strands an open fence).
//   - Inserts are refused while the epoch is odd, and ticketed inserts are
//     refused if the epoch moved since the ticket was issued (i.e. a window
//     opened during the admission's validation reads).
//   - EndReorgWindow optionally restores the snapshot and publishes the next
//     even epoch in the same mu critical section, then wakes parked
//     admitters by closing the window's waitCh.
//   - FailReorgWindow (canonical restore failed, or the reorg panicked after
//     rolling back) publishes a terminal poisoned state instead: parked
//     admitters wake with the fatal error and every later admission is
//     refused with it, so nothing is ever validated against or inserted on top
//     of a partially restored chain.
//
// Deadlock freedom: admitters park holding no locks, views or tickets, only
// before their validation reads, and wait lock-free on the published state's
// waitCh (never on mu, which the reorg holds while copying the pool). The
// reorg window is strictly nested inside L1 and never waits on admitters. A
// caller that holds L1 itself can never observe an open window.

// fenceState returns the current immutable fence state (lock-free).
func (ap *AccountPool) fenceState() *reorgFenceState {
	if st := ap.fence.Load(); st != nil {
		return st
	}
	return closedFenceAtRest
}

// admissionFenceLocked reports whether an external insert under ticket (nil =
// unticketed) must be refused. Caller MUST hold ap.mu (read or write), which
// orders the check against fence transitions and pool snapshots.
func (ap *AccountPool) admissionFenceLocked(ticket *AdmissionTicket) error {
	st := ap.fenceState()
	if st.fatalErr != nil {
		return st.fatalErr
	}
	if st.epoch&1 == 1 {
		return ErrAccountPoolReorgInProgress
	}
	if ticket != nil && ticket.epoch != st.epoch {
		return ErrAccountPoolReorgInProgress
	}
	return nil
}

// BeginReorgWindow opens the reorg admission fence and atomically returns a
// full SnapshotUncommitted of the pool taken in the same critical section
// (built BEFORE the fence is published, so a panic while copying the pool
// leaves the fence untouched).
//
// Caller MUST hold L1 MomentumPool.AcquireInsert() and MUST end the window
// exactly once BEFORE releasing L1: EndReorgWindow when canonical state is
// settled (side chain won, or the snapshot is restored), FailReorgWindow when
// it is not. Windows nest; the fence closes when the outermost one ends. On a
// poisoned pool the window is tracked but the fence stays poisoned.
func (ap *AccountPool) BeginReorgWindow() *AccountPoolSnapshot {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	snap := ap.snapshotUncommittedLocked()
	if ap.reorgWindows == 0 {
		if st := ap.fenceState(); st.fatalErr == nil {
			ap.fence.Store(&reorgFenceState{
				epoch:  st.epoch | 1, // even -> odd: fence open
				waitCh: make(chan struct{}),
			})
		}
	}
	ap.reorgWindows++
	return snap
}

// EndReorgWindow ends the innermost open reorg window. When a window is
// actually open it first restores restore bit-for-bit (when non-nil) and, if
// that closes the outermost window, publishes the next even epoch in the same
// critical section and wakes admitters parked on the fence. Without an open
// window it is a complete no-op: restore is NOT applied.
func (ap *AccountPool) EndReorgWindow(restore *AccountPoolSnapshot) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if ap.reorgWindows == 0 {
		return
	}
	if restore != nil {
		ap.restoreUncommittedLocked(restore)
	}
	ap.reorgWindows--
	if ap.reorgWindows > 0 {
		return
	}
	st := ap.fenceState()
	if st.fatalErr != nil || st.epoch&1 == 0 {
		return
	}
	ap.fence.Store(&reorgFenceState{epoch: st.epoch + 1}) // odd -> even: fence closed
	if st.waitCh != nil {
		close(st.waitCh)
	}
}

// FailReorgWindow poisons the reorg admission fence permanently with fatalErr
// (ErrCanonicalStateUncertain when nil): it ends every open window WITHOUT
// reopening admission, wakes all parked admitters with the fatal error, and
// refuses every later admission (ticketed, unticketed and forced) with an
// error matching both ErrAccountPoolAdmissionHalted and fatalErr. It is the
// only correct way to leave a reorg window whose canonical restore failed or
// panicked: the chain is then partially restored and must never be admitted
// against. Idempotent; the first fatal error wins.
func (ap *AccountPool) FailReorgWindow(fatalErr error) {
	if fatalErr == nil {
		fatalErr = ErrCanonicalStateUncertain
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	ap.reorgWindows = 0
	st := ap.fenceState()
	if st.fatalErr != nil {
		return
	}
	ap.fence.Store(&reorgFenceState{
		epoch:    (st.epoch | 1) + 1, // invalidates every outstanding ticket
		fatalErr: fmt.Errorf("%w: %w", ErrAccountPoolAdmissionHalted, fatalErr),
	})
	if st.waitCh != nil {
		close(st.waitCh)
	}
}

// ReorgWindowOpen reports whether a momentum reorg admission fence is open
// (false once the fence is poisoned; see AdmissionHaltedError).
func (ap *AccountPool) ReorgWindowOpen() bool {
	st := ap.fenceState()
	return st.fatalErr == nil && st.epoch&1 == 1
}

// AdmissionHaltedError returns the terminal error every admission is refused
// with after FailReorgWindow, or nil while the fence is healthy.
func (ap *AccountPool) AdmissionHaltedError() error {
	return ap.fenceState().fatalErr
}

// AdmissionsWaitingOnReorg returns the number of admitters currently parked
// waiting for a momentum reorg window to end.
func (ap *AccountPool) AdmissionsWaitingOnReorg() int {
	return int(ap.reorgWaiters.Load())
}

// ValidateAdmissionTicket reports whether ticket is still current, i.e. no
// reorg window opened since it was issued, so verdicts (including "nothing to
// admit") reached from validation reads taken under it are still trustworthy.
// It returns ErrAccountPoolReorgInProgress for a stale ticket and the terminal
// error once the fence is poisoned.
func (ap *AccountPool) ValidateAdmissionTicket(ticket AdmissionTicket) error {
	st := ap.fenceState()
	if st.fatalErr != nil {
		return st.fatalErr
	}
	if st.epoch&1 == 1 || st.epoch != ticket.epoch {
		return ErrAccountPoolReorgInProgress
	}
	return nil
}

// AwaitAdmissionTicket returns a ticket for the current reorg epoch, first
// waiting (bounded by ctx and MaxAdmissionReorgWait) for any open momentum
// reorg window to end. Callers MUST NOT hold any lock or frontier view while
// calling it, and MUST acquire every view the candidate is validated against
// only AFTER it returns.
//
// On wait expiry it returns an error matching ErrAccountPoolReorgInProgress
// (and ctx's error when ctx ended the wait); on a poisoned fence it returns
// the terminal ErrAccountPoolAdmissionHalted error.
func (ap *AccountPool) AwaitAdmissionTicket(ctx context.Context) (AdmissionTicket, error) {
	return ap.AwaitAdmissionTicketWith(ctx, AdmissionWaitPolicy{})
}

// AwaitAdmissionTicketWith is AwaitAdmissionTicket under policy.
func (ap *AccountPool) AwaitAdmissionTicketWith(ctx context.Context, policy AdmissionWaitPolicy) (AdmissionTicket, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return ap.awaitAdmissionTicket(ctx, newAdmissionWaitBudget(policy))
}

// admissionWaitBudget is the end-to-end parking budget of one admission.
type admissionWaitBudget struct {
	noWait   bool
	deadline time.Time
	slots    chan struct{}
}

func newAdmissionWaitBudget(policy AdmissionWaitPolicy) *admissionWaitBudget {
	maxWait := policy.MaxWait
	if maxWait <= 0 {
		maxWait = MaxAdmissionReorgWait
	}
	return &admissionWaitBudget{
		noWait:   policy.NoWait,
		deadline: time.Now().Add(maxWait),
		slots:    policy.ParkSlots,
	}
}

// awaitAdmissionTicket waits lock-free on the published fence state: it never
// touches ap.mu, so a reorg holding mu while it snapshots or restores the pool
// can never stall ctx cancellation or budget expiry of a parked admitter.
func (ap *AccountPool) awaitAdmissionTicket(ctx context.Context, budget *admissionWaitBudget) (AdmissionTicket, error) {
	st := ap.fenceState()
	if st.fatalErr != nil {
		return AdmissionTicket{}, st.fatalErr
	}
	if st.epoch&1 == 0 {
		return AdmissionTicket{epoch: st.epoch}, nil
	}
	if budget.noWait {
		return AdmissionTicket{}, ErrAccountPoolReorgInProgress
	}
	remaining := time.Until(budget.deadline)
	if remaining <= 0 {
		return AdmissionTicket{}, ErrAccountPoolReorgInProgress
	}
	if budget.slots != nil {
		select {
		case budget.slots <- struct{}{}:
			defer func() { <-budget.slots }()
		default:
			// Every park slot is taken: fail fast (retryable) instead of
			// queueing behind the reorg and tying up the caller's resources.
			return AdmissionTicket{}, ErrAccountPoolReorgInProgress
		}
	}
	ap.reorgWaiters.Add(1)
	defer ap.reorgWaiters.Add(-1)
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	for {
		select {
		case <-st.waitCh:
		case <-ctx.Done():
			return AdmissionTicket{}, errors.Join(ErrAccountPoolReorgInProgress, context.Cause(ctx))
		case <-timer.C:
			return AdmissionTicket{}, ErrAccountPoolReorgInProgress
		}
		st = ap.fenceState()
		if st.fatalErr != nil {
			return AdmissionTicket{}, st.fatalErr
		}
		if st.epoch&1 == 0 {
			// Re-check ctx before handing out a ticket: the caller is about
			// to start (possibly expensive) validation work.
			if ctx.Err() != nil {
				return AdmissionTicket{}, errors.Join(ErrAccountPoolReorgInProgress, context.Cause(ctx))
			}
			return AdmissionTicket{epoch: st.epoch}, nil
		}
		// Another window opened before this admitter observed the close:
		// keep waiting on the new window within the same budget.
	}
}

// ContextWithAdmission returns a child of ctx carrying admit, the AdmitFunc of
// an in-flight AdmitAccountBlockTransaction attempt on ap. A nested
// ap.AdmitAccountBlockTransaction call under that context (e.g. reached
// through an injected submit hook such as the RPC SubmitTx -> mempool path)
// joins the enclosing attempt: it runs its build exactly once with admit,
// under the enclosing ticket, instead of taking its own ticket, waiting or
// retrying. The enclosing attempt therefore covers every validation read of
// both the outer and the nested caller (LUP-196).
func (ap *AccountPool) ContextWithAdmission(ctx context.Context, admit AdmitFunc) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if admit == nil {
		return ctx
	}
	return context.WithValue(ctx, enclosingAdmissionKey{}, &enclosingAdmission{ap: ap, admit: admit})
}

// AdmitAccountBlockTransaction runs build under a fresh AdmissionTicket and
// lets it insert its validated transaction via admit (at most once per call),
// re-running build after the window ends whenever a momentum reorg window
// overlapped the attempt (LUP-196):
//
//   - build MUST acquire every frontier view / account store it validates
//     against INSIDE the call (after the ticket was issued) and should call
//     admit while those views are still pinned.
//   - A verdict reached with the ticket still current (success, rejection or
//     "nothing to admit") is final and returned as-is.
//   - A verdict reached after a window opened is discarded and build re-runs
//     against the settled chain, up to MaxAdmissionReorgAttempts attempts,
//     after which ErrAccountPoolReorgInProgress is returned. All attempts
//     share one MaxAdmissionReorgWait parking budget.
//   - On a poisoned fence the terminal ErrAccountPoolAdmissionHalted error is
//     returned.
//
// Hence admit never succeeds for a block validated against transient reorg
// state, and every successful admit is captured by any later reorg snapshot.
func (ap *AccountPool) AdmitAccountBlockTransaction(ctx context.Context, build func(admit AdmitFunc) error) error {
	return ap.AdmitAccountBlockTransactionWith(ctx, AdmissionWaitPolicy{}, build)
}

// AdmitAccountBlockTransactionWith is AdmitAccountBlockTransaction under
// policy. When ctx carries an enclosing attempt on ap (ContextWithAdmission),
// build runs once with the enclosing admit and policy is ignored.
func (ap *AccountPool) AdmitAccountBlockTransactionWith(ctx context.Context, policy AdmissionWaitPolicy, build func(admit AdmitFunc) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if enc, ok := ctx.Value(enclosingAdmissionKey{}).(*enclosingAdmission); ok && enc.ap == ap {
		return build(enc.admit)
	}
	return ap.admitAccountBlockTransactionWithGrace(ctx, policy, func(admit AdmitWithGraceFunc) error {
		return build(func(tx *AccountBlockTransaction, isDP bool, pF, pW uint64) error {
			return admit(tx, isDP, pF, pW, PriceGrace{})
		})
	})
}

// AdmitAccountBlockTransactionWithGrace runs build under a fresh AdmissionTicket
// and lets it insert its validated transaction with an optional parent-momentum
// PriceGrace (checked ONLY on Case-1 fast-forward append). Used by P2P TxMsg
// gossip admission to eliminate the single-momentum rising-price boundary drop
// race while keeping the LUP-196 momentum reorg fence intact.
func (ap *AccountPool) AdmitAccountBlockTransactionWithGrace(ctx context.Context, policy AdmissionWaitPolicy, build func(admit AdmitWithGraceFunc) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if enc, ok := ctx.Value(enclosingAdmissionKey{}).(*enclosingAdmission); ok && enc.ap == ap {
		return build(func(tx *AccountBlockTransaction, isDP bool, pF, pW uint64, _ PriceGrace) error {
			return enc.admit(tx, isDP, pF, pW)
		})
	}
	return ap.admitAccountBlockTransactionWithGrace(ctx, policy, build)
}

func (ap *AccountPool) admitAccountBlockTransactionWithGrace(ctx context.Context, policy AdmissionWaitPolicy, build func(admit AdmitWithGraceFunc) error) error {
	budget := newAdmissionWaitBudget(policy)
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		ticket, err := ap.awaitAdmissionTicket(ctx, budget)
		if err != nil {
			return err
		}
		var (
			admitMu  sync.Mutex
			inserted bool
		)
		buildErr := build(func(tx *AccountBlockTransaction, isDP bool, pF, pW uint64, grace PriceGrace) error {
			admitMu.Lock()
			defer admitMu.Unlock()
			if inserted {
				return ErrBlockAlreadyInPool
			}
			if addErr := ap.addAccountBlockTransaction(&ticket, tx, isDP, pF, pW, grace); addErr != nil {
				return addErr
			}
			inserted = true
			return nil
		})
		admitMu.Lock()
		done := inserted
		admitMu.Unlock()
		if done {
			return buildErr
		}
		ticketErr := ap.ValidateAdmissionTicket(ticket)
		if ticketErr == nil {
			return buildErr
		}
		if !errors.Is(ticketErr, ErrAccountPoolReorgInProgress) {
			return ticketErr // poisoned while validating
		}
		if attempt >= MaxAdmissionReorgAttempts {
			return ErrAccountPoolReorgInProgress
		}
	}
}

func (ap *AccountPool) restoreUncommittedLocked(snap *AccountPoolSnapshot) {
	if snap.full {
		order := snap.order
		if order == nil {
			// Legacy full snapshot without a recorded order: fall back to a
			// deterministic address order.
			order = make([]types.Address, 0, len(snap.accounts))
			for addr := range snap.accounts {
				order = append(order, addr)
			}
			slices.SortFunc(order, func(a, b types.Address) int {
				return a.Cmp(b)
			})
		}
		ap.managers = make(map[types.Address]*accountManager, len(snap.accounts))
		ap.evictOrder.Init()
		restoredTotal := 0
		restoredUsers := 0
		// Re-attach in recorded FIFO order so eviction order is preserved,
		// accumulating counts locally so lock-free readers never observe a
		// transient empty pool mid-restore.
		for _, addr := range order {
			entries := snap.accounts[addr]
			if len(entries) == 0 {
				continue
			}
			if _, dup := ap.managers[addr]; dup {
				continue
			}
			cp := make([]uncommittedEntry, len(entries))
			for i, e := range entries {
				cp[i] = e.clone()
			}
			mgr := ap.attachManagerLocked(addr)
			mgr.entries = cp
			hs := snap.headSince[addr]
			if hs == 0 && len(cp) > 0 {
				hs = cp[0].admittedAtHeight
			}
			mgr.headSinceHeight = hs
			restoredTotal += len(cp)
			if !types.IsEmbeddedAddress(addr) {
				restoredUsers += len(cp)
			}
		}
		ap.totalBlocks = restoredTotal
		ap.userBlocks = restoredUsers
		ap.totalBlocksAtomic.Store(int64(restoredTotal))
		ap.userBlocksAtomic.Store(int64(restoredUsers))
		ap.recomputeEarliestExpiryLocked()
		if ap.totalBlocks > 0 {
			ap.forceAddDirty.Store(true)
		}
		return
	}

	addrs := make([]types.Address, 0, len(snap.accounts))
	for addr := range snap.accounts {
		addrs = append(addrs, addr)
	}
	slices.SortFunc(addrs, func(a, b types.Address) int {
		return a.Cmp(b)
	})
	for _, addr := range addrs {
		entries := snap.accounts[addr]
		if len(entries) == 0 {
			if existing, ok := ap.managers[addr]; ok {
				ap.removeManagerLocked(addr, existing)
			}
			continue
		}
		cp := make([]uncommittedEntry, len(entries))
		for i, e := range entries {
			cp[i] = e.clone()
		}
		hs := snap.headSince[addr]
		if hs == 0 && len(cp) > 0 {
			hs = cp[0].admittedAtHeight
		}
		if mgr, ok := ap.managers[addr]; ok {
			ap.addBlocksLocked(addr, len(cp)-len(mgr.entries))
			mgr.entries = cp
			mgr.headSinceHeight = hs
		} else {
			mgr := ap.attachManagerLocked(addr)
			mgr.entries = cp
			mgr.headSinceHeight = hs
			ap.addBlocksLocked(addr, len(cp))
		}
	}
	ap.recomputeEarliestExpiryLocked()
	if ap.totalBlocks > 0 {
		ap.forceAddDirty.Store(true)
	}
}

// PruneStaleUncommitted evaluates req.FilterUncommittedChain across all
// uncommitted user accounts, evicting each account's first definitively
// rejected block and every higher-height descendant while deleting emptied
// account managers. Blocks whose check hits an indeterminate error (storage
// I/O, a closed snapshot, unreadable historical spork state) are kept, and the
// pool re-arms its prune so the next momentum commit re-evaluates them (see
// FilterUncommittedChain).
func (ap *AccountPool) PruneStaleUncommitted(req *AcknowledgementRequirement) int {
	batches, totalEvicted := ap.pruneStaleUncommittedDeferred(req)
	ap.notifyDeletionBatches(batches)
	return totalEvicted
}

// PruneStaleUncommittedDeferred evicts exactly like PruneStaleUncommitted but
// does not invoke listeners. It returns the number of evicted blocks and a
// notify func, never nil, that dispatches their DeleteAccountBlock events.
//
// Callers that must evict while holding L1 AcquireInsert(), so that req's
// pinned frontier is still the live one, use it to keep listeners out from
// under L1: they MUST call notify only after releasing L1 (spec/02 §6
// Unlock-Before-Callback Law). Lock order is L1 chainInsertMu -> L4 apMu, as
// in MomentumPool's per-commit prune.
func (ap *AccountPool) PruneStaleUncommittedDeferred(req *AcknowledgementRequirement) (evicted int, notify func()) {
	batches, evicted := ap.pruneStaleUncommittedDeferred(req)
	if len(batches) == 0 {
		return evicted, func() {}
	}
	return evicted, func() { ap.notifyDeletionBatches(batches) }
}

// pruneStaleUncommittedDeferred performs state eviction under ap.mu and returns
// pending deletion notifications WITHOUT invoking listeners so callers such as
// MomentumPool can fire callbacks strictly outside opMu and L1 AcquireInsert().
//
// When a block is kept only because its check hit an indeterminate error, this
// pass has not judged it. MomentumPool consumes its prune triggers before the
// pass runs, so forceAddDirty is set again here: the next momentum commit then
// prunes once more, and keeps doing so until every kept block gets a verdict.
// Without it a block that turned stale during a transient read failure would
// sit in the pool until an unrelated rollback or spork change.
type stalePruneAction struct {
	addr    types.Address
	mgr     *accountManager
	keptLen int
	evicted []*nom.AccountBlock
}

func (ap *AccountPool) planPruneStaleLocked(req *AcknowledgementRequirement) ([]stalePruneAction, bool) {
	if req == nil || !req.Active() || len(ap.managers) == 0 {
		return nil, false
	}
	var actions []stalePruneAction
	rearm := false
	for addr, mgr := range ap.managers {
		if mgr == nil || len(mgr.entries) == 0 || types.IsEmbeddedAddress(addr) {
			continue
		}
		blocks := make([]*nom.AccountBlock, len(mgr.entries))
		for i, e := range mgr.entries {
			blocks[i] = e.block
		}
		kept, evicted, indeterminate := req.filterUncommittedChain(blocks)
		if indeterminate {
			rearm = true
		}
		if len(evicted) == 0 {
			continue
		}
		evCopy := make([]*nom.AccountBlock, len(evicted))
		for i, b := range evicted {
			evCopy[i] = b.Copy()
		}
		actions = append(actions, stalePruneAction{
			addr:    addr,
			mgr:     mgr,
			keptLen: len(kept),
			evicted: evCopy,
		})
	}
	return actions, rearm
}

func (ap *AccountPool) applyPruneStaleLocked(actions []stalePruneAction) ([]accountDeletionBatch, int) {
	if len(actions) == 0 {
		return nil, 0
	}
	batches := make([]accountDeletionBatch, 0, len(actions))
	totalEvicted := 0
	for _, act := range actions {
		batches = append(batches, accountDeletionBatch{addr: act.addr, deleted: act.evicted})
		totalEvicted += len(act.evicted)
		if act.keptLen == 0 {
			ap.removeManagerLocked(act.addr, act.mgr)
		} else {
			ap.addBlocksLocked(act.addr, -(len(act.mgr.entries) - act.keptLen))
			clear(act.mgr.entries[act.keptLen:])
			act.mgr.entries = act.mgr.entries[:act.keptLen]
		}
	}
	return batches, totalEvicted
}

func (ap *AccountPool) pruneStaleUncommittedDeferred(req *AcknowledgementRequirement) ([]accountDeletionBatch, int) {
	if req == nil || !req.Active() {
		return nil, 0
	}

	ap.mu.Lock()
	actions, rearm := ap.planPruneStaleLocked(req)
	batches, totalEvicted := ap.applyPruneStaleLocked(actions)
	if rearm {
		ap.forceAddDirty.Store(true)
	}
	ap.mu.Unlock()
	return batches, totalEvicted
}

// pruneStaleAtLiveFrontierDeferred acquires the live canonical frontier
// MomentumStore UNDER ap.mu (guarded by ReorgWindowOpen and MomentumPool's
// rollbackSeq seqlock) and stages eviction decisions before validating
// rollbackSeq so neither a concurrent commit+admission nor a concurrent
// rollback can cause false eviction against a stale snapshot.
func (ap *AccountPool) pruneStaleAtLiveFrontierDeferred(acquireMS func() (*MomentumStore, func())) ([]accountDeletionBatch, int) {
	if acquireMS == nil {
		return nil, 0
	}
	var rollbackSeq, commitPublishSeq *atomic.Uint64
	if h := ap.momHelpers.Load(); h != nil {
		rollbackSeq = h.rollbackSeq
		commitPublishSeq = h.commitPublishSeq
	}

	ap.mu.Lock()
	if ap.reorgWindows > 0 || ap.ReorgWindowOpen() {
		ap.forceAddDirty.Store(true)
		ap.mu.Unlock()
		return nil, 0
	}
	if len(ap.managers) == 0 {
		ap.mu.Unlock()
		return nil, 0
	}
	var seqBefore, pubBefore uint64
	if rollbackSeq != nil {
		seqBefore = rollbackSeq.Load()
		if seqBefore&1 != 0 {
			ap.forceAddDirty.Store(true)
			ap.mu.Unlock()
			return nil, 0
		}
	}
	if commitPublishSeq != nil {
		pubBefore = commitPublishSeq.Load()
		if pubBefore&1 != 0 {
			ap.forceAddDirty.Store(true)
			ap.mu.Unlock()
			return nil, 0
		}
	}
	ms, release := acquireMS()
	if ms == nil {
		ap.mu.Unlock()
		return nil, 0
	}
	req, err := NewAcknowledgementRequirement(ms)
	if err != nil {
		ap.forceAddDirty.Store(true)
		release()
		ap.mu.Unlock()
		return nil, 0
	}
	if !req.Active() {
		release()
		ap.mu.Unlock()
		return nil, 0
	}
	actions, rearm := ap.planPruneStaleLocked(req)
	if (rollbackSeq != nil && rollbackSeq.Load() != seqBefore) ||
		(commitPublishSeq != nil && commitPublishSeq.Load() != pubBefore) {
		ap.forceAddDirty.Store(true)
		release()
		ap.mu.Unlock()
		return nil, 0
	}
	batches, totalEvicted := ap.applyPruneStaleLocked(actions)
	if rearm {
		ap.forceAddDirty.Store(true)
	}
	release()
	ap.mu.Unlock()
	return batches, totalEvicted
}

// MarkPruneDirty schedules a full AccountPool stale-block prune on the next
// momentum commit.
func (ap *AccountPool) MarkPruneDirty() {
	if ap != nil {
		ap.forceAddDirty.Store(true)
	}
}

type rollbackPruneAction struct {
	addr            types.Address
	mgr             *accountManager
	evictAll        bool
	keepStart       int
	confirmedHeight uint64
	cutIdx          int
}

// PruneAfterRollbackDeferred reconciles all uncommitted user and embedded
// accounts against the post-rollback canonical MomentumStore ms (and optional
// AcknowledgementRequirement req), evicting confirmed prefixes, chains whose
// predecessor or FromBlockHash or MomentumAcknowledged was orphaned by the
// rollback, and stale acknowledgements, without invoking listeners under locks.
func (ap *AccountPool) PruneAfterRollbackDeferred(ms *MomentumStore, req *AcknowledgementRequirement) (evicted int, notify func()) {
	batches, evicted := ap.pruneAfterRollbackDeferred(ms, req)
	if len(batches) == 0 {
		return evicted, func() {}
	}
	return evicted, func() { ap.notifyDeletionBatches(batches) }
}

func (ap *AccountPool) pruneAfterRollbackDeferred(ms *MomentumStore, req *AcknowledgementRequirement) ([]accountDeletionBatch, int) {
	if ms == nil {
		return nil, 0
	}

	ap.mu.Lock()
	actions, rearm := ap.planPruneAfterRollbackLocked(ms, req)
	batches, totalEvicted := ap.applyPruneAfterRollbackLocked(actions)
	if rearm {
		ap.rollbackPruneDirty.Store(true)
	}
	ap.mu.Unlock()
	return batches, totalEvicted
}

// pruneAfterRollbackAtLiveFrontierDeferred acquires the live canonical frontier
// MomentumStore UNDER ap.mu (guarded by ReorgWindowOpen and MomentumPool's
// rollbackSeq seqlock) and stages eviction decisions before validating
// rollbackSeq so neither a concurrent commit+admission nor a concurrent
// rollback (including a compensating rollback on commit publication failure)
// can cause destructive eviction against a stale snapshot.
func (ap *AccountPool) pruneAfterRollbackAtLiveFrontierDeferred(acquireMS func() (*MomentumStore, func())) ([]accountDeletionBatch, int) {
	if acquireMS == nil {
		return nil, 0
	}
	var rollbackSeq, commitPublishSeq *atomic.Uint64
	if h := ap.momHelpers.Load(); h != nil {
		rollbackSeq = h.rollbackSeq
		commitPublishSeq = h.commitPublishSeq
	}

	ap.mu.Lock()
	if ap.reorgWindows > 0 || ap.ReorgWindowOpen() {
		ap.rollbackPruneDirty.Store(true)
		ap.mu.Unlock()
		return nil, 0
	}
	if len(ap.managers) == 0 {
		ap.mu.Unlock()
		return nil, 0
	}
	var seqBefore, pubBefore uint64
	if rollbackSeq != nil {
		seqBefore = rollbackSeq.Load()
		if seqBefore&1 != 0 {
			ap.rollbackPruneDirty.Store(true)
			ap.mu.Unlock()
			return nil, 0
		}
	}
	if commitPublishSeq != nil {
		pubBefore = commitPublishSeq.Load()
		if pubBefore&1 != 0 {
			ap.rollbackPruneDirty.Store(true)
			ap.mu.Unlock()
			return nil, 0
		}
	}
	ms, release := acquireMS()
	if ms == nil {
		ap.mu.Unlock()
		return nil, 0
	}
	req, err := NewAcknowledgementRequirement(ms)
	if err != nil {
		ap.rollbackPruneDirty.Store(true)
		release()
		ap.mu.Unlock()
		return nil, 0
	}
	actions, rearm := ap.planPruneAfterRollbackLocked(ms, req)
	if (rollbackSeq != nil && rollbackSeq.Load() != seqBefore) ||
		(commitPublishSeq != nil && commitPublishSeq.Load() != pubBefore) {
		ap.rollbackPruneDirty.Store(true)
		release()
		ap.mu.Unlock()
		return nil, 0
	}
	batches, totalEvicted := ap.applyPruneAfterRollbackLocked(actions)
	if rearm {
		ap.rollbackPruneDirty.Store(true)
	}
	release()
	ap.mu.Unlock()
	return batches, totalEvicted
}

func (ap *AccountPool) planPruneAfterRollbackLocked(ms *MomentumStore, req *AcknowledgementRequirement) ([]rollbackPruneAction, bool) {
	if len(ap.managers) == 0 {
		return nil, false
	}

	var actions []rollbackPruneAction
	rearm := false

	frontierHH, fErr := ms.Identifier()
	if fErr != nil {
		return nil, true
	}
	// Resetting the chain to height 0 (genesis removed) invalidates every pending
	// uncommitted chain regardless of its acknowledged height or spork state.
	if frontierHH.Height == 0 {
		for addr, mgr := range ap.managers {
			if mgr == nil || len(mgr.entries) == 0 {
				continue
			}
			actions = append(actions, rollbackPruneAction{
				addr:     addr,
				mgr:      mgr,
				evictAll: true,
			})
		}
		return actions, false
	}

	for addr, mgr := range ap.managers {
		if mgr == nil || len(mgr.entries) == 0 {
			continue
		}

		committedHH, err := ms.GetAccountStore(addr).Identifier()
		if err != nil {
			rearm = true
			continue
		}

		keepStart := 0
		for keepStart < len(mgr.entries) && mgr.entries[keepStart].block.Height <= committedHH.Height {
			keepStart++
		}
		remaining := mgr.entries[keepStart:]
		if len(remaining) == 0 {
			actions = append(actions, rollbackPruneAction{
				addr:     addr,
				mgr:      mgr,
				evictAll: true,
			})
			continue
		}
		prevHash, prevHeight, startHeight, linkErr := blockLinkInfo(remaining[0].block)
		if linkErr != nil || startHeight <= committedHH.Height || prevHash != committedHH.Hash || prevHeight != committedHH.Height {
			actions = append(actions, rollbackPruneAction{
				addr:     addr,
				mgr:      mgr,
				evictAll: true,
			})
			continue
		}

		isEmb := types.IsEmbeddedAddress(addr)
		cutIdx := -1
		for i, e := range remaining {
			b := e.block
			if b == nil {
				cutIdx = i
				break
			}
			if b.MomentumAcknowledged != types.ZeroHashHeight {
				canon, cErr := ms.IsCanonical(b.MomentumAcknowledged)
				if cErr != nil {
					rearm = true
					continue
				}
				if !canon {
					cutIdx = i
					break
				}
			}
			if b.IsReceiveBlock() && b.FromBlockHash != types.ZeroHash {
				confH, ok, fErr := ms.GetBlockConfirmationHeight(b.FromBlockHash)
				if fErr != nil {
					rearm = true
					continue
				}
				if !ok || (b.MomentumAcknowledged.Height > 0 && confH > b.MomentumAcknowledged.Height) {
					cutIdx = i
					break
				}
				if b.BlockType == nom.BlockTypeContractReceive {
					rcvd, rErr := ms.GetAccountStore(addr).IsReceived(b.FromBlockHash)
					if rErr != nil {
						rearm = true
						continue
					}
					if rcvd {
						cutIdx = i
						break
					}
				}
			}
			if !isEmb && req != nil && req.Active() {
				chkErr := req.Check(b)
				if IsAcknowledgementRejection(chkErr) {
					cutIdx = i
					break
				}
				if chkErr != nil {
					rearm = true
				}
			}
		}

		if cutIdx == 0 {
			actions = append(actions, rollbackPruneAction{
				addr:     addr,
				mgr:      mgr,
				evictAll: true,
			})
			continue
		}

		if keepStart == 0 && cutIdx < 0 {
			continue
		}

		var confirmedHeight uint64
		if keepStart > 0 && !isEmb {
			if committedHH.Hash != types.ZeroHash {
				confH, ok, chErr := ms.GetBlockConfirmationHeight(committedHH.Hash)
				if chErr != nil {
					rearm = true
					confirmedHeight = frontierHH.Height
				} else if ok && confH > 0 {
					confirmedHeight = confH
				} else {
					confirmedHeight = frontierHH.Height
				}
			} else {
				confirmedHeight = frontierHH.Height
			}
		}

		actions = append(actions, rollbackPruneAction{
			addr:            addr,
			mgr:             mgr,
			keepStart:       keepStart,
			confirmedHeight: confirmedHeight,
			cutIdx:          cutIdx,
		})
	}

	return actions, rearm
}

func (ap *AccountPool) applyPruneAfterRollbackLocked(actions []rollbackPruneAction) ([]accountDeletionBatch, int) {
	if len(actions) == 0 {
		return nil, 0
	}
	batches := make([]accountDeletionBatch, 0, len(actions))
	totalEvicted := 0

	for _, act := range actions {
		mgr := act.mgr
		if mgr == nil || len(mgr.entries) == 0 {
			continue
		}
		var del []*nom.AccountBlock
		if act.evictAll {
			del = make([]*nom.AccountBlock, 0, len(mgr.entries))
			for _, e := range mgr.entries {
				if e.block != nil {
					del = append(del, e.block.Copy())
				}
			}
			ap.removeManagerLocked(act.addr, mgr)
		} else {
			if act.keepStart > 0 {
				for i := 0; i < act.keepStart; i++ {
					if mgr.entries[i].block != nil {
						del = append(del, mgr.entries[i].block.Copy())
					}
				}
				remaining := mgr.entries[act.keepStart:]
				ap.addBlocksLocked(act.addr, -act.keepStart)
				trimmed := make([]uncommittedEntry, len(remaining))
				copy(trimmed, remaining)
				clear(mgr.entries)
				mgr.entries = trimmed
				if act.confirmedHeight > 0 {
					mgr.headSinceHeight = act.confirmedHeight
					ap.noteHeadSinceLocked(act.addr, act.confirmedHeight)
				}
			}
			if act.cutIdx >= 0 && act.cutIdx < len(mgr.entries) {
				for j := act.cutIdx; j < len(mgr.entries); j++ {
					if mgr.entries[j].block != nil {
						del = append(del, mgr.entries[j].block.Copy())
					}
				}
				if act.cutIdx == 0 {
					ap.removeManagerLocked(act.addr, mgr)
				} else {
					ap.addBlocksLocked(act.addr, -(len(mgr.entries) - act.cutIdx))
					clear(mgr.entries[act.cutIdx:])
					mgr.entries = mgr.entries[:act.cutIdx]
				}
			}
		}

		if len(del) > 0 {
			batches = append(batches, accountDeletionBatch{addr: act.addr, deleted: del})
			totalEvicted += len(del)
		}
	}

	return batches, totalEvicted
}

// PruneExpiredUncommitted evicts non-embedded user accounts whose uncommitted
// head has remained unconfirmed without advancing for at least the configured
// UncommittedUserBlockTTL momentums at currentHeight, emitting DeleteAccountBlock
// notifications strictly outside AccountPool locks (spec/02 §6).
func (ap *AccountPool) PruneExpiredUncommitted(currentHeight uint64) int {
	batches, totalEvicted := ap.pruneExpiredUncommittedDeferred(currentHeight)
	ap.notifyDeletionBatches(batches)
	return totalEvicted
}

// pruneExpiredUncommittedDeferred runs a lock-free fast-path check against
// earliestExpiryHeight so 99.9%+ of momentum commits acquire zero locks and
// allocate nothing. When currentHeight >= earliestExpiryHeight, it scans
// non-embedded user managers in evictOrder under ap.mu, evicts any whose
// uncommitted head has not advanced for >= uncommittedUserTTL momentums, and
// tightens earliestExpiryHeight to the next remaining expiry.
func (ap *AccountPool) pruneExpiredUncommittedDeferred(currentHeight uint64) ([]accountDeletionBatch, int) {
	if ap.uncommittedUserTTL == 0 || currentHeight == 0 {
		return nil, 0
	}
	earliest := ap.earliestExpiryHeight.Load()
	if earliest == 0 || currentHeight < earliest {
		return nil, 0
	}

	ap.mu.Lock()
	batches, totalEvicted := ap.pruneExpiredLocked(currentHeight, nil, 0, nil, 0)
	ap.mu.Unlock()
	return batches, totalEvicted
}

// pruneExpiredAtLiveFrontierDeferred prunes stalled user-block heads against
// the live canonical FrontierView height read under ap.mu, validated with
// MomentumPool's rollbackSeq and commitPublishSeq seqlocks so neither an
// un-fenced concurrent RollbackTo nor a provisional commit that subsequently
// fails can cause eviction at a non-final height.
func (ap *AccountPool) pruneExpiredAtLiveFrontierDeferred(sporkIdx *SporkIndex) ([]accountDeletionBatch, int) {
	if ap.uncommittedUserTTL == 0 || sporkIdx == nil {
		return nil, 0
	}
	var rollbackSeq, commitPublishSeq *atomic.Uint64
	if h := ap.momHelpers.Load(); h != nil {
		rollbackSeq = h.rollbackSeq
		commitPublishSeq = h.commitPublishSeq
	}

	ap.mu.Lock()
	var seqBefore, pubBefore uint64
	if rollbackSeq != nil {
		seqBefore = rollbackSeq.Load()
		if seqBefore&1 != 0 {
			ap.mu.Unlock()
			return nil, 0
		}
	}
	if commitPublishSeq != nil {
		pubBefore = commitPublishSeq.Load()
		if pubBefore&1 != 0 {
			ap.mu.Unlock()
			return nil, 0
		}
	}
	view := ap.acquireRawStableView()
	if view == nil {
		ap.mu.Unlock()
		return nil, 0
	}
	curH := view.Height
	view.Release()
	if curH <= 1 || !sporkIdx.IsSporkActiveAt(curH, types.DynamicPlasmaSpork) {
		ap.mu.Unlock()
		return nil, 0
	}
	earliest := ap.earliestExpiryHeight.Load()
	if earliest == 0 || curH < earliest {
		ap.mu.Unlock()
		return nil, 0
	}
	batches, totalEvicted := ap.pruneExpiredLocked(curH, rollbackSeq, seqBefore, commitPublishSeq, pubBefore)
	ap.mu.Unlock()
	return batches, totalEvicted
}

func (ap *AccountPool) pruneExpiredLocked(currentHeight uint64, rollbackSeq *atomic.Uint64, seqBefore uint64, commitPublishSeq *atomic.Uint64, pubBefore uint64) ([]accountDeletionBatch, int) {
	if ap.evictOrder.Len() == 0 {
		ap.earliestExpiryHeight.Store(0)
		return nil, 0
	}

	var expiredAddrs []types.Address
	var nextEarliest uint64
	for e := ap.evictOrder.Front(); e != nil; e = e.Next() {
		addr := e.Value.(types.Address)
		mgr := ap.managers[addr]
		if mgr == nil || len(mgr.entries) == 0 || mgr.headSinceHeight == 0 {
			continue
		}
		if currentHeight > mgr.headSinceHeight && currentHeight-mgr.headSinceHeight >= ap.uncommittedUserTTL {
			expiredAddrs = append(expiredAddrs, addr)
			continue
		}
		if mgr.headSinceHeight <= math.MaxUint64-ap.uncommittedUserTTL {
			exp := mgr.headSinceHeight + ap.uncommittedUserTTL
			if nextEarliest == 0 || exp < nextEarliest {
				nextEarliest = exp
			}
		}
	}
	if (rollbackSeq != nil && rollbackSeq.Load() != seqBefore) ||
		(commitPublishSeq != nil && commitPublishSeq.Load() != pubBefore) {
		return nil, 0
	}

	var batches []accountDeletionBatch
	totalEvicted := 0
	for _, addr := range expiredAddrs {
		mgr := ap.managers[addr]
		if mgr == nil || len(mgr.entries) == 0 {
			continue
		}
		del := make([]*nom.AccountBlock, 0, len(mgr.entries))
		for i := len(mgr.entries) - 1; i >= 0; i-- {
			del = append(del, mgr.entries[i].block.Copy())
		}
		batches = append(batches, accountDeletionBatch{
			addr:    addr,
			deleted: del,
		})
		totalEvicted += len(del)
		ap.removeManagerLocked(addr, mgr)
	}
	ap.earliestExpiryHeight.Store(nextEarliest)
	return batches, totalEvicted
}

type accountDeletionBatch struct {
	addr    types.Address
	deleted []*nom.AccountBlock
}

// OnMomentumCommitted reconciles uncommitted accounts against the newly
// committed blocks in a momentum. Only touches accounts present in BOTH
// committed and ap.managers (O(1) no-op when ap.managers is empty during bulk
// sync; spec/01 §4.2), pruning confirmed heights, preserving fast-forward
// uncommitted blocks that still link cleanly, and deleting emptied managers.
func (ap *AccountPool) OnMomentumCommitted(committed []*nom.AccountBlock) {
	batches := ap.reconcileMomentumCommitted(committed)
	ap.notifyDeletionBatches(batches)
}

// reconcileMomentumCommitted performs state reconciliation under ap.mu and
// returns pending deletion notifications WITHOUT invoking listeners so callers
// such as MomentumPool can release their own locks before dispatching callbacks
// (spec/02 §6 Unlock-Before-Callback Law).
func (ap *AccountPool) reconcileMomentumCommitted(committed []*nom.AccountBlock) []accountDeletionBatch {
	return ap.reconcileMomentumCommittedAt(committed, 0)
}

type committedAccountBlock struct {
	block          *nom.AccountBlock
	momentumHeight uint64
}

func (ap *AccountPool) reconcileMomentumCommittedAt(committed []*nom.AccountBlock, committedHeight uint64) []accountDeletionBatch {
	if len(committed) == 0 {
		return nil
	}
	items := make([]committedAccountBlock, 0, len(committed))
	for _, blk := range committed {
		if blk != nil {
			items = append(items, committedAccountBlock{block: blk, momentumHeight: committedHeight})
		}
	}
	return ap.reconcileMomentumCommittedBlocks(items)
}

func (ap *AccountPool) reconcileMomentumCommittedBlocks(committed []committedAccountBlock) []accountDeletionBatch {
	if len(committed) == 0 {
		return nil
	}

	var batches []accountDeletionBatch

	ap.mu.Lock()
	if len(ap.managers) == 0 {
		ap.mu.Unlock()
		return nil
	}
	var fallbackHeight uint64
	needFallback := false
	for _, item := range committed {
		if item.block != nil && item.momentumHeight == 0 {
			needFallback = true
			break
		}
	}
	if needFallback {
		if view := ap.acquireRawStableView(); view != nil {
			fallbackHeight = view.Height
			view.Release()
		}
	}

	type confirmedProgress struct {
		hh             types.HashHeight
		momentumHeight uint64
	}
	// Track highest committed (Hash, Height) and the actual momentum height at
	// which it confirmed ONLY for addresses present in ap.managers.
	highest := make(map[types.Address]confirmedProgress)
	for _, item := range committed {
		blk := item.block
		if blk == nil {
			continue
		}
		if _, tracked := ap.managers[blk.Address]; !tracked {
			continue
		}
		mh := item.momentumHeight
		if mh == 0 {
			mh = fallbackHeight
		}
		cur := highest[blk.Address]
		if blk.Height > cur.hh.Height || (blk.Height == cur.hh.Height && mh >= cur.momentumHeight) {
			highest[blk.Address] = confirmedProgress{
				hh:             blk.Identifier(),
				momentumHeight: mh,
			}
		}
	}

	for addr, prog := range highest {
		mgr := ap.managers[addr]
		if mgr == nil || len(mgr.entries) == 0 {
			ap.removeManagerLocked(addr, mgr)
			continue
		}
		var del []*nom.AccountBlock
		if ap.pruneConfirmedPrefixLocked(addr, mgr, prog.hh, &del) && prog.momentumHeight > 0 {
			mgr.headSinceHeight = prog.momentumHeight
			ap.noteHeadSinceLocked(addr, prog.momentumHeight)
		}
		if len(mgr.entries) == 0 {
			ap.removeManagerLocked(addr, mgr)
		}
		if len(del) > 0 {
			batches = append(batches, accountDeletionBatch{addr: addr, deleted: del})
		}
	}
	ap.mu.Unlock()
	return batches
}

func (ap *AccountPool) notifyDeletionBatches(batches []accountDeletionBatch) {
	for _, batch := range batches {
		ap.notifyEvents(batch.addr, batch.deleted, nil)
	}
}

// pruneConfirmedPrefixLocked removes entries <= confirmedHH.Height and ALWAYS
// verifies that the first surviving uncommitted block still links cleanly to
// confirmedHH (catching competing-fork reorgs, height-0 rollbacks, and
// descendant-height overlaps), clearing evicted slice slots for GC and keeping
// ap.totalBlocks strictly synchronized. Reports true when at least one prefix
// entry was confirmed and at least one surviving uncommitted entry remains.
func (ap *AccountPool) pruneConfirmedPrefixLocked(addr types.Address, mgr *accountManager, confirmedHH types.HashHeight, deleted *[]*nom.AccountBlock) bool {
	oldLen := len(mgr.entries)
	if oldLen == 0 {
		return false
	}
	keepStart := 0
	for keepStart < len(mgr.entries) && mgr.entries[keepStart].block.Height <= confirmedHH.Height {
		*deleted = append(*deleted, mgr.entries[keepStart].block.Copy())
		keepStart++
	}
	remaining := mgr.entries[keepStart:]
	if len(remaining) == 0 {
		ap.addBlocksLocked(addr, -oldLen)
		clear(mgr.entries)
		mgr.entries = nil
		return false
	}
	// Unconditionally verify the first surviving uncommitted block links to confirmedHH.
	prevHash, prevHeight, startHeight, err := blockLinkInfo(remaining[0].block)
	if err != nil || startHeight <= confirmedHH.Height || prevHash != confirmedHH.Hash || prevHeight != confirmedHH.Height {
		for _, e := range remaining {
			*deleted = append(*deleted, e.block.Copy())
		}
		ap.addBlocksLocked(addr, -oldLen)
		clear(mgr.entries)
		mgr.entries = nil
		return false
	}
	if keepStart == 0 {
		return false
	}
	ap.addBlocksLocked(addr, -keepStart)
	trimmed := make([]uncommittedEntry, len(remaining))
	copy(trimmed, remaining)
	clear(mgr.entries)
	mgr.entries = trimmed
	return true
}

func applyPatchToOverlay(ov *storage.FlatOverlay, p *storage.Patch) {
	if p == nil || p.Len() == 0 {
		return
	}
	for _, e := range p.Entries() {
		if e.Deleted {
			ov.Delete(e.Key)
		} else {
			ov.Put(e.Key, e.Value)
		}
	}
}
