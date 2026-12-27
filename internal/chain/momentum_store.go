package chain

import (
	"encoding/binary"
	"errors"
	"sync/atomic"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// MomentumStore logical key prefixes (under nom physical prefix 0x55; spec/03 §4.2).
// Top-level [0x00], [0x01], [0x02] are excluded from Momentum.ChangesHash;
// all keys under [0x03], [0x04], [0x05], [0x08], [0x09] (INCLUDING account
// SetFrontier keys [0x03]||addr||[0x00/0x01/0x02]) ARE included in Momentum.ChangesHash.
const (
	PrefixMomentumAccountStore        byte = 0x03 // [0x03] || addr[20] || acctKey
	PrefixMomentumAccountMailbox      byte = 0x04 // [0x04] || addr[20] || mboxKey
	PrefixMomentumBlockConfHeight     byte = 0x05 // [0x05] || blockHash[32] -> be_u64(momHeight) (8B)
	PrefixMomentumZnnBalance          byte = 0x08 // [0x08] || addr[20] -> 32B BE BigIntToBytes (32 zeros when 0!)
	PrefixMomentumAccountHeaderByHash byte = 0x09 // [0x09] || blockHash[32] -> AccountHeaderProto
)

// ErrHistoricalSporkStateUnavailable is returned when an acknowledgement recency
// check requires historical spork state at M < P on a MomentumStore whose
// SporkIndex, storeLoader, ChainCache, and canonical store cannot determine M's
// state, including an isolated overlay-only store (fail closed, P2-01/P2-16,
// LUP-142). It is a local error, never a validation verdict: the block must not
// pass, but its sender is not at fault.
var ErrHistoricalSporkStateUnavailable = errors.New("chain: historical spork state unavailable for acknowledgement check")

// cachedMomentumHeader pairs a canonical frontier (epoch, Hash, Height) with its
// decoded header-only Momentum (Content == nil) and optional immediate parent
// Dynamic Plasma resource prices. Scoping hits by the pinned FrontierView's
// monotonic commit epoch prevents a reader pinned before a Pop from serving
// stale Signature or price bytes if the same (Hash, Height) is re-added.
type cachedMomentumHeader struct {
	epoch          uint64
	hh             types.HashHeight
	hdr            *nom.Momentum
	hasParentPrice bool
	parentPF       uint64
	parentPW       uint64
}

// MomentumStore provides typed read and staged-write access to global Zenon
// momentum state (momentums, account stores, mailboxes, confirmation heights,
// cached ZNN balances, account headers, sporks, and timestamp binary search).
type MomentumStore struct {
	reader           storage.KVReader
	hot              *storage.HotStateCache
	overlay          *storage.FlatOverlay
	sporkIdx         *SporkIndex
	timeIdx          *TimestampIndex
	delegIdx         *DelegationIndex
	chainCache       *cache.ChainCache
	storeLoader      func(types.HashHeight) (*MomentumStore, func(), error)
	anchorTip        types.HashHeight
	canonStore       *storage.VersionedStore
	pinnedView       *storage.FrontierView
	rollbackSeq      *atomic.Uint64
	frontierHdrCache *atomic.Pointer[cachedMomentumHeader]
	localFrontierHdr atomic.Pointer[cachedMomentumHeader]
	hdrCacheDisabled bool
}

// NewMomentumStoreReader constructs a read-only MomentumStore over reader
// (typically a *storage.FrontierView) with optional HotStateCache, SporkIndex,
// and TimestampIndex accelerators.
func NewMomentumStoreReader(
	reader storage.KVReader,
	hot *storage.HotStateCache,
	sporkIdx *SporkIndex,
	timeIdx *TimestampIndex,
) *MomentumStore {
	return NewMomentumStoreReaderWithIndexes(reader, hot, sporkIdx, timeIdx, nil)
}

// NewMomentumStoreReaderWithIndexes constructs a read-only MomentumStore over
// reader with optional HotStateCache, SporkIndex, TimestampIndex, and
// DelegationIndex accelerators.
func NewMomentumStoreReaderWithIndexes(
	reader storage.KVReader,
	hot *storage.HotStateCache,
	sporkIdx *SporkIndex,
	timeIdx *TimestampIndex,
	delegIdx *DelegationIndex,
) *MomentumStore {
	return &MomentumStore{
		reader:   reader,
		hot:      hot,
		sporkIdx: sporkIdx,
		timeIdx:  timeIdx,
		delegIdx: delegIdx,
	}
}

// NewMomentumStoreOverlay constructs a writable MomentumStore backed by a
// momentum-level FlatOverlay (with optional SporkIndex and TimestampIndex).
func NewMomentumStoreOverlay(
	overlay *storage.FlatOverlay,
	sporkIdx *SporkIndex,
	timeIdx *TimestampIndex,
) *MomentumStore {
	return &MomentumStore{
		overlay:  overlay,
		sporkIdx: sporkIdx,
		timeIdx:  timeIdx,
	}
}

// ReadOnly reports whether ms forbids mutations.
func (ms *MomentumStore) ReadOnly() bool {
	return ms.overlay == nil
}

// Overlay returns the underlying momentum FlatOverlay when writable, or nil.
func (ms *MomentumStore) Overlay() *storage.FlatOverlay {
	return ms.overlay
}

// DelegationIndex returns the attached DelegationIndex accelerator, or nil.
func (ms *MomentumStore) DelegationIndex() *DelegationIndex {
	if ms == nil {
		return nil
	}
	return ms.delegIdx
}

// SetChainCache attaches an optional ChainCache accelerator for O(1) historical
// spork lookups at arbitrary acknowledged heights.
func (ms *MomentumStore) SetChainCache(cc *cache.ChainCache) {
	if ms == nil {
		return
	}
	ms.chainCache = cc
}

// ChainCache returns the attached ChainCache accelerator, or nil.
func (ms *MomentumStore) ChainCache() *cache.ChainCache {
	if ms == nil {
		return nil
	}
	return ms.chainCache
}

// SetStoreLoader attaches an optional historical/staged MomentumStore resolver
// (e.g. during Stage-4 coalesced sync before BatchCommitter.Commit).
func (ms *MomentumStore) SetStoreLoader(fn func(types.HashHeight) (*MomentumStore, func(), error)) {
	if ms == nil {
		return
	}
	ms.storeLoader = fn
}

// SetAnchorTip records the committed canonical tip (Hash, Height) of the
// underlying FrontierView from which a non-frontier historical MomentumStore
// was reconstructed, enabling O(1) SporkIndex / ChainCache historical spork
// lookups without linear rollback scans (P2-01/P2-16).
func (ms *MomentumStore) SetAnchorTip(hh types.HashHeight) {
	if ms == nil {
		return
	}
	ms.anchorTip = hh
}

// AnchorTip returns the anchored canonical tip recorded via SetAnchorTip, or
// types.ZeroHashHeight if unset.
func (ms *MomentumStore) AnchorTip() types.HashHeight {
	if ms == nil {
		return types.ZeroHashHeight
	}
	return ms.anchorTip
}

// SetCanonicalStore attaches the owning *storage.VersionedStore so pinned
// snapshots that fall >512 heights behind the canonical tip can verify
// canonicality in O(1) and query SporkIndex/ChainCache without linear rollback
// scans (P2-01/P2-16 Case B).
func (ms *MomentumStore) SetCanonicalStore(vs *storage.VersionedStore) {
	if ms == nil {
		return
	}
	ms.canonStore = vs
}

// SetPinnedView records the underlying pinned *storage.FrontierView held alive
// by a historical or wrapped MomentumStore so an abandoned non-canonical branch
// can still reconstruct its own historical spork state cleanly (P2-01/P2-16 Case C).
func (ms *MomentumStore) SetPinnedView(v *storage.FrontierView) {
	if ms == nil {
		return
	}
	ms.pinnedView = v
}

// SetRollbackSeq attaches the owning MomentumPool's monotonic rollback seqlock
// counter (odd while a rollback is in flight, even at rest) so ChainCache spork
// reads can detect any concurrent rollback (including identical-branch ABA) and
// fall back cleanly to the pinned FrontierView.
func (ms *MomentumStore) SetRollbackSeq(seq *atomic.Uint64) {
	if ms == nil {
		return
	}
	ms.rollbackSeq = seq
}

func (ms *MomentumStore) resolvePinnedView() *storage.FrontierView {
	if ms == nil {
		return nil
	}
	if ms.pinnedView != nil {
		return ms.pinnedView
	}
	if v, ok := ms.reader.(*storage.FrontierView); ok {
		return v
	}
	return nil
}

// setFrontierHeaderCache attaches a shared content-addressed frontier header
// cache (owned by MomentumPool) so repeated FrontierHeader lookups across fresh
// FrontierView-backed MomentumStores avoid redundant protobuf decoding.
func (ms *MomentumStore) setFrontierHeaderCache(c *atomic.Pointer[cachedMomentumHeader]) {
	if ms == nil {
		return
	}
	ms.frontierHdrCache = c
}

// WithReader returns a read-only MomentumStore over reader that inherits ms's
// metadata accelerators (SporkIndex, TimestampIndex, DelegationIndex,
// ChainCache, storeLoader, anchorTip, canonStore, pinnedView, rollbackSeq) without
// inheriting ms's HotStateCache, FlatOverlay, or cached frontier headers (since
// an arbitrary replacement reader may mask or override momentum records).
// Callers overlaying only a single account's keys should use WithAccountOverlay,
// which preserves momentum keys and reuses the frontier header cache safely.
func (ms *MomentumStore) WithReader(reader storage.KVReader) *MomentumStore {
	if ms == nil {
		return NewMomentumStoreReader(reader, nil, nil, nil)
	}
	return &MomentumStore{
		reader:           reader,
		sporkIdx:         ms.sporkIdx,
		timeIdx:          ms.timeIdx,
		delegIdx:         ms.delegIdx,
		chainCache:       ms.chainCache,
		storeLoader:      ms.storeLoader,
		anchorTip:        ms.anchorTip,
		canonStore:       ms.canonStore,
		pinnedView:       ms.resolvePinnedView(),
		rollbackSeq:      ms.rollbackSeq,
		hdrCacheDisabled: true,
	}
}

// WithAccountOverlay returns a read-only MomentumStore that redirects reads
// under [0x03]||addr to acctOverlay while delegating all other keys (including
// all momentum headers [0x00]/[0x02] and other accounts) to ms. Because
// momentum keys are preserved unchanged, read-only snapshot header caches are
// safely inherited.
func (ms *MomentumStore) WithAccountOverlay(addr types.Address, acctOverlay *storage.FlatOverlay) *MomentumStore {
	if ms == nil || acctOverlay == nil {
		return ms
	}
	ovReader := &accountOverrideKVReader{
		parent:      ms.KVReader(),
		addrPrefix:  AccountStorePrefix(addr),
		acctOverlay: acctOverlay,
	}
	child := ms.WithReader(ovReader)
	if !ms.hdrCacheDisabled && ms.overlay == nil {
		child.hdrCacheDisabled = false
		child.frontierHdrCache = ms.frontierHdrCache
		if c := ms.localFrontierHdr.Load(); c != nil {
			child.localFrontierHdr.Store(c)
		}
	}
	return child
}

// KVReader returns a read-only storage.KVReader over ms's raw logical keyspace
// (respecting ms's FlatOverlay, HotStateCache, and underlying reader without
// decoding or re-encoding stored protobuf values).
func (ms *MomentumStore) KVReader() storage.KVReader {
	if ms == nil {
		return emptyKVReader{}
	}
	if ms.overlay == nil && ms.hot == nil && ms.reader != nil {
		return ms.reader
	}
	return &momentumStoreRawKVReader{ms: ms}
}

// HasStoreLoader reports whether ms has a custom storeLoader attached.
func (ms *MomentumStore) HasStoreLoader() bool {
	return ms != nil && ms.storeLoader != nil
}

// LoadStoreAt invokes ms's attached storeLoader for hh when present, returning
// (store, release, true, err). Returns (nil, nil, false, nil) when unset.
func (ms *MomentumStore) LoadStoreAt(hh types.HashHeight) (*MomentumStore, func(), bool, error) {
	if ms != nil && ms.storeLoader != nil {
		s, rel, err := ms.storeLoader(hh)
		return s, rel, true, err
	}
	return nil, nil, false, nil
}

// ComputePillarDelegations returns sorted active PillarDelegations for ms,
// using the lock-free DelegationIndex snapshot when ms is a read-only store
// matching the index's exact frontier (Height, Hash) and falling back to
// ComputePillarDelegationsFullScan otherwise.
func (ms *MomentumStore) ComputePillarDelegations() ([]types.PillarDelegation, error) {
	return ms.delegIdx.ComputePillarDelegations(ms)
}

// ComputePillarBackers returns the backer -> ZNN balance map for pillarName at
// ms, using the attached DelegationIndex on exact frontier match and falling
// back to ComputePillarBackersFullScan otherwise.
func (ms *MomentumStore) ComputePillarBackers(pillarName string) (map[types.Address]common.Uint256, error) {
	return ms.delegIdx.ComputePillarBackers(ms, pillarName)
}

func (ms *MomentumStore) get(key []byte) ([]byte, bool, error) {
	if ms.overlay != nil {
		return ms.overlay.Get(key)
	}
	if ms.hot != nil {
		if val, ok := ms.hot.Get(key); ok {
			return val, true, nil
		}
	}
	if ms.reader == nil {
		return nil, false, nil
	}
	raw, closer, err := ms.reader.Get(key)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		if errors.Is(err, storage.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	out := make([]byte, len(raw))
	copy(out, raw)
	if closeErr := closer.Close(); closeErr != nil {
		return nil, false, closeErr
	}
	return out, true, nil
}

func (ms *MomentumStore) put(key, val []byte) error {
	if ms.overlay == nil {
		return ErrReadOnly
	}
	ms.overlay.Put(key, val)
	return nil
}

func (ms *MomentumStore) newIter(lower, upper []byte) (storage.KVIterator, error) {
	if ms.overlay != nil {
		return ms.overlay.NewIter(lower, upper)
	}
	if ms.reader != nil {
		return ms.reader.NewIter(lower, upper)
	}
	return emptyIterator{}, nil
}

// viewValue invokes fn on the raw value bytes for key without cloning when
// reading from a FrontierView, FlatOverlay, HotStateCache, or KVReader.
func (ms *MomentumStore) viewValue(key []byte, fn func([]byte) error) (bool, error) {
	if ms.overlay != nil {
		return ms.overlay.ViewValue(key, fn)
	}
	if ms.hot != nil {
		if ok, err := ms.hot.ViewValue(key, fn); ok {
			return true, err
		}
	}
	if ms.reader == nil {
		return false, nil
	}
	if view, ok := ms.reader.(*storage.FrontierView); ok && view != nil {
		return view.ViewValue(key, fn)
	}
	raw, closer, err := ms.reader.Get(key)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		if errors.Is(err, storage.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	fnErr := fn(raw)
	closeErr := closer.Close()
	if fnErr != nil {
		return true, fnErr
	}
	if closeErr != nil {
		return true, closeErr
	}
	return true, nil
}

// ApplyAccountBlockCommit replays an account block's stored AccountPool patch
// (which INCLUDES the account's [0x00], [0x01], [0x02] SetFrontier keys!) into
// ms's momentum overlay under [0x03] || block.Address || acctKey, mirrors any
// ZNN balance update into [0x08] || block.Address (32B BE padded), and updates
// confirmation heights ([0x05]), account headers ([0x09]), and mailboxes ([0x04])
// for every descendant block (in slice order) and block itself (spec/03 §4.1-4.2,
// spec/04 §3.1).
func (ms *MomentumStore) ApplyAccountBlockCommit(block *nom.AccountBlock, accountPatch *storage.Patch, momHeight uint64) error {
	if ms.overlay == nil {
		return ErrReadOnly
	}
	if block == nil {
		return nom.ErrNilAccountBlock
	}
	if momHeight == 0 {
		return ErrInvalidHeight
	}

	acctPref := AccountStorePrefix(block.Address)
	if accountPatch != nil && accountPatch.Len() > 0 {
		var keyBuf [128]byte
		for _, entry := range accountPatch.Entries() {
			fullKey := storage.AppendPrefixedKey(keyBuf[:0], acctPref[:], entry.Key)
			if entry.Deleted {
				ms.overlay.Delete(fullKey)
				continue
			}
			ms.overlay.Put(fullKey, entry.Value)
		}
	}

	// Unconditionally mirror the account's post-block ZNN balance into
	// MomentumStore [0x08] || addr[20] preserving exact 32-byte BE left-padding
	// (32 zero bytes when absent/0), matching canonical Momentum.ChangesHash
	// (go-zenon chain/momentum/ledger_store.go).
	znnBal, err := ms.GetAccountStore(block.Address).GetBalance(types.ZnnTokenStandard)
	if err != nil {
		return err
	}
	if err := ms.SetZnnBalance(block.Address, znnBal); err != nil {
		return err
	}

	// Confirm descendants in slice order, followed by the parent block itself.
	for _, desc := range block.DescendantBlocks {
		if desc == nil {
			return nom.ErrNilAccountBlock
		}
		if err := ms.confirmSingleBlock(desc, momHeight); err != nil {
			return err
		}
	}
	return ms.confirmSingleBlock(block, momHeight)
}

func (ms *MomentumStore) confirmSingleBlock(b *nom.AccountBlock, momHeight uint64) error {
	if err := ms.SetBlockConfirmationHeight(b.Hash, momHeight); err != nil {
		return err
	}
	if err := ms.SetAccountHeaderByHash(b.Header()); err != nil {
		return err
	}

	if b.IsSendBlock() {
		return ms.GetAccountMailbox(b.ToAddress).ConfirmSend(b)
	}
	if b.BlockType == nom.BlockTypeUserReceive || b.BlockType == nom.BlockTypeContractReceive {
		sendHdr, err := ms.GetAccountHeaderByHash(b.FromBlockHash)
		if err != nil {
			return err
		}
		if sendHdr == nil {
			return ErrABFromBlockMissing
		}
		return ms.GetAccountMailbox(b.Address).ConfirmReceive(
			ms.GetAccountMailbox(sendHdr.Address),
			b.FromBlockHash,
			b.Header(),
		)
	}
	return nil
}

// SetFrontier writes the momentum's own 3 Store Version Keys:
//   - [0x00] -> HashHeightProto
//   - [0x01] || m.Hash[32] -> be_u64(m.Height)
//   - [0x02] || be_u64(m.Height) -> MomentumProto
//
// These 3 top-level keys are EXCLUDED from Momentum.ChangesHash (spec/03 §4.1),
// while confirmed accounts' [0x03]||addr||[0x00/0x01/0x02] keys ARE INCLUDED.
func (ms *MomentumStore) SetFrontier(m *nom.Momentum) error {
	if ms.overlay == nil {
		return ErrReadOnly
	}
	if m == nil {
		return nom.ErrNilMomentum
	}
	if m.Height == 0 {
		return ErrInvalidHeight
	}

	momBytes, err := m.SerializeProto()
	if err != nil {
		return err
	}
	hhBytes := nom.SerializeHashHeightProto(m.Identifier())

	var hashKey [1 + types.HashSize]byte
	hashKey[0] = PrefixHeightByHash
	copy(hashKey[1:], m.Hash[:])

	var heightVal [8]byte
	binary.BigEndian.PutUint64(heightVal[:], m.Height)

	var heightKey [9]byte
	heightKey[0] = PrefixEntryByHeight
	copy(heightKey[1:9], heightVal[:])

	if err := ms.put([]byte{KeyFrontierIdentifier}, hhBytes); err != nil {
		return err
	}
	if err := ms.put(hashKey[:], heightVal[:]); err != nil {
		return err
	}
	return ms.put(heightKey[:], momBytes)
}

// MomentumChanges exports the canonical sorted Patch for Momentum.ChangesHash:
// INCLUDES all account state (including account SetFrontier keys under [0x03]),
// mailboxes ([0x04]), confirmation heights ([0x05]), ZNN balances ([0x08]), and
// account headers ([0x09]), while EXCLUDING the momentum's own top-level
// [0x00], [0x01]||hash, and [0x02]||be_u64(height) keys (spec/03 §4.1).
func (ms *MomentumStore) MomentumChanges() *storage.Patch {
	if ms.overlay == nil {
		return storage.NewPatch()
	}
	return ms.overlay.ChangesExcludingPrefixes(
		[]byte{KeyFrontierIdentifier},
		[]byte{PrefixHeightByHash},
		[]byte{PrefixEntryByHeight},
	)
}

// MomentumChangesHash computes Momentum.ChangesHash = PatchHash(ms.MomentumChanges()).
func (ms *MomentumStore) MomentumChangesHash() types.Hash {
	return ms.MomentumChanges().PatchHash()
}

// FullChanges exports the complete sorted Patch including the momentum's own
// SetFrontier keys, ready for VersionedStore.Add(m.Height, m.Hash, fullPatch).
func (ms *MomentumStore) FullChanges() *storage.Patch {
	if ms.overlay == nil {
		return storage.NewPatch()
	}
	return ms.overlay.Changes()
}
