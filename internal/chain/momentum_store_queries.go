package chain

import (
	"encoding/binary"
	"fmt"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Identifier returns the frontier momentum's (Hash, Height) from [0x00].
// Returns (ZeroHashHeight, nil) when the store is empty.
func (ms *MomentumStore) Identifier() (types.HashHeight, error) {
	var hh types.HashHeight
	ok, err := ms.viewValue(frontierIdentifierKey[:], func(raw []byte) error {
		var decErr error
		hh, decErr = nom.DecodeHashHeightProto(raw)
		if decErr != nil {
			return fmt.Errorf("%w: momentum frontier identifier: %v", ErrCorruptEncoding, decErr)
		}
		return nil
	})
	if err != nil || !ok {
		return types.ZeroHashHeight, err
	}
	return hh, nil
}

// Frontier returns the frontier Momentum, or (nil, nil) if empty.
func (ms *MomentumStore) Frontier() (*nom.Momentum, error) {
	hh, err := ms.Identifier()
	if err != nil || hh.Height == 0 {
		return nil, err
	}
	return ms.ByHeight(hh.Height)
}

// FrontierHeader returns the frontier Momentum with Content omitted (nil), or
// (nil, nil) if empty.
//
// On immutable MVCC snapshot stores (read-only FrontierView or WithAccountOverlay
// wrappers over one), the decoded header is memoized lock-free keyed by exact
// frontier (epoch, Hash, Height) so repeated hot-path callers (block verification,
// AccountPool admission, MomentumVM execution) pay zero Content decoding or
// full-momentum storage read overhead on high-TPS momentums.
//
// Callers MUST NOT mutate the returned *nom.Momentum and MUST NOT call
// ComputeHash() or SerializeProto() on it (both depend on Content and silently
// produce mismatched hashes/bytes when Content is omitted).
func (ms *MomentumStore) FrontierHeader() (*nom.Momentum, error) {
	hh, err := ms.Identifier()
	if err != nil || hh.Height == 0 {
		return nil, err
	}
	pv := ms.resolvePinnedView()
	cacheable := ms.overlay == nil && !ms.hdrCacheDisabled && pv != nil
	if cacheable {
		epoch := pv.Epoch()
		if c := ms.localFrontierHdr.Load(); c != nil && c.epoch == epoch && c.hh == hh {
			return c.hdr, nil
		}
		if ms.frontierHdrCache != nil {
			if c := ms.frontierHdrCache.Load(); c != nil && c.epoch == epoch && c.hh == hh {
				ms.localFrontierHdr.Store(c)
				return c.hdr, nil
			}
		}
	}
	hdr, err := ms.HeaderByHeight(hh.Height)
	if err != nil || hdr == nil {
		return hdr, err
	}
	if cacheable && hdr.Identifier() == hh {
		epoch := pv.Epoch()
		entry := &cachedMomentumHeader{epoch: epoch, hh: hh, hdr: hdr}
		ms.localFrontierHdr.Store(entry)
		if ms.frontierHdrCache != nil {
			if cur := ms.frontierHdrCache.Load(); cur == nil || epoch > cur.epoch || (epoch == cur.epoch && cur.hh != hh) {
				ms.frontierHdrCache.CompareAndSwap(cur, entry)
			}
		}
	}
	return hdr, nil
}

// FrontierParentPrices returns the active Dynamic Plasma (FusionPrice, WorkPrice)
// supplied by the immediate parent momentum (frontier.Height - 1) when
// frontier.Height > 1 and parent.Hash == frontier.PreviousHash.
//
// On immutable FrontierView-backed stores, the result is memoized lock-free
// alongside FrontierHeader() so high-TPS gossip admission never re-reads or
// decodes the parent momentum on every transaction (including inside
// AccountPool's write-locked admission path).
func (ms *MomentumStore) FrontierParentPrices() (pF, pW uint64, ok bool, err error) {
	hh, err := ms.Identifier()
	if err != nil || hh.Height <= 1 {
		return 0, 0, false, err
	}
	pv := ms.resolvePinnedView()
	cacheable := ms.overlay == nil && !ms.hdrCacheDisabled && pv != nil
	var epoch uint64
	if cacheable {
		epoch = pv.Epoch()
		if c := ms.localFrontierHdr.Load(); c != nil && c.epoch == epoch && c.hh == hh && c.hasParentPrice {
			return c.parentPF, c.parentPW, true, nil
		}
		if ms.frontierHdrCache != nil {
			if c := ms.frontierHdrCache.Load(); c != nil && c.epoch == epoch && c.hh == hh && c.hasParentPrice {
				ms.localFrontierHdr.Store(c)
				return c.parentPF, c.parentPW, true, nil
			}
		}
	}

	fm, err := ms.FrontierHeader()
	if err != nil || fm == nil || fm.Height <= 1 {
		return 0, 0, false, err
	}
	parent, err := ms.HeaderByHeight(fm.Height - 1)
	if err != nil || parent == nil || parent.Hash != fm.PreviousHash {
		return 0, 0, false, err
	}
	pF, pW = pow.ActivePrices(parent.Version, parent.NextFusionPrice, parent.NextWorkPrice)
	if cacheable && fm.Identifier() == hh {
		entry := &cachedMomentumHeader{
			epoch:          epoch,
			hh:             hh,
			hdr:            fm,
			hasParentPrice: true,
			parentPF:       pF,
			parentPW:       pW,
		}
		ms.localFrontierHdr.Store(entry)
		if ms.frontierHdrCache != nil {
			if cur := ms.frontierHdrCache.Load(); cur == nil || epoch > cur.epoch || (epoch == cur.epoch && (cur.hh != hh || !cur.hasParentPrice)) {
				ms.frontierHdrCache.CompareAndSwap(cur, entry)
			}
		}
	}
	return pF, pW, true, nil
}

// ByHeight returns the Momentum stored at [0x02] || be_u64(height),
// or (nil, nil) if absent or height == 0.
func (ms *MomentumStore) ByHeight(height uint64) (*nom.Momentum, error) {
	if height == 0 {
		return nil, nil
	}
	var key [9]byte
	key[0] = PrefixEntryByHeight
	binary.BigEndian.PutUint64(key[1:9], height)

	var m *nom.Momentum
	ok, err := ms.viewValue(key[:], func(raw []byte) error {
		var decErr error
		m, decErr = nom.DeserializeMomentumProto(raw)
		if decErr != nil {
			return fmt.Errorf("%w: momentum height %d: %v", ErrCorruptEncoding, height, decErr)
		}
		return nil
	})
	if err != nil || !ok {
		return nil, err
	}
	return m, nil
}

// HeaderByHeight returns the Momentum stored at [0x02] || be_u64(height) with
// Content omitted (nil), or (nil, nil) if absent or height == 0.
//
// Callers MUST NOT call ComputeHash() or SerializeProto() on the returned
// header-only *nom.Momentum (both depend on Content and silently produce
// mismatched hashes/bytes when Content is omitted).
func (ms *MomentumStore) HeaderByHeight(height uint64) (*nom.Momentum, error) {
	if height == 0 {
		return nil, nil
	}
	var key [9]byte
	key[0] = PrefixEntryByHeight
	binary.BigEndian.PutUint64(key[1:9], height)

	var m *nom.Momentum
	ok, err := ms.viewValue(key[:], func(raw []byte) error {
		var decErr error
		m, decErr = nom.DeserializeMomentumHeaderProto(raw)
		if decErr != nil {
			return fmt.Errorf("%w: momentum height %d: %v", ErrCorruptEncoding, height, decErr)
		}
		return nil
	})
	if err != nil || !ok {
		return nil, err
	}
	return m, nil
}

// ByHash looks up the momentum height at [0x01] || hash[32] and returns the
// corresponding Momentum, or (nil, nil) if absent.
func (ms *MomentumStore) ByHash(hash types.Hash) (*nom.Momentum, error) {
	h, ok, err := ms.heightByHash(hash)
	if err != nil || !ok {
		return nil, err
	}
	return ms.ByHeight(h)
}

// HeaderByHash looks up the momentum height at [0x01] || hash[32] and returns
// the corresponding header-only Momentum (Content == nil), or (nil, nil) if absent.
//
// Callers MUST NOT call ComputeHash() or SerializeProto() on the returned value.
func (ms *MomentumStore) HeaderByHash(hash types.Hash) (*nom.Momentum, error) {
	h, ok, err := ms.heightByHash(hash)
	if err != nil || !ok {
		return nil, err
	}
	return ms.HeaderByHeight(h)
}

func (ms *MomentumStore) heightByHash(hash types.Hash) (uint64, bool, error) {
	var key [1 + types.HashSize]byte
	key[0] = PrefixHeightByHash
	copy(key[1:], hash[:])

	raw, ok, err := ms.get(key[:])
	if err != nil || !ok {
		return 0, false, err
	}
	if len(raw) != 8 {
		return 0, false, fmt.Errorf("%w: momentum height-by-hash len=%d", ErrCorruptEncoding, len(raw))
	}
	h := binary.BigEndian.Uint64(raw)
	if h == 0 {
		return 0, false, fmt.Errorf("%w: momentum height-by-hash stored zero height", ErrCorruptEncoding)
	}
	return h, true, nil
}

// IsCanonical reports whether hh refers to a canonical momentum present in ms
// at exact (Hash, Height) <= frontier height.
func (ms *MomentumStore) IsCanonical(hh types.HashHeight) (bool, error) {
	if hh.Height == 0 || hh.Hash == types.ZeroHash {
		return false, nil
	}
	frontier, err := ms.Identifier()
	if err != nil {
		return false, err
	}
	if hh.Height > frontier.Height {
		return false, nil
	}
	var key [1 + types.HashSize]byte
	key[0] = PrefixHeightByHash
	copy(key[1:], hh.Hash[:])

	raw, ok, err := ms.get(key[:])
	if err != nil || !ok {
		return false, err
	}
	if len(raw) != 8 {
		return false, fmt.Errorf("%w: momentum height-by-hash len=%d", ErrCorruptEncoding, len(raw))
	}
	storedHeight := binary.BigEndian.Uint64(raw)
	return storedHeight == hh.Height, nil
}

// GetMomentumBeforeTime returns the highest canonical momentum m in ms whose
// timestamp is STRICTLY less than tUnix (m.TimestampUnix < tUnix, NEVER <=;
// spec/04 §2.4, spec/09 §3.4). Uses O(log H) RAM TimestampIndex when available
// and verifies the boundary against ms's own MVCC snapshot before returning,
// falling back to exact store binary search on any fork/snapshot divergence.
func (ms *MomentumStore) GetMomentumBeforeTime(tUnix uint64) (*nom.Momentum, error) {
	hh, err := ms.Identifier()
	if err != nil || hh.Height == 0 {
		return nil, err
	}
	if ms.timeIdx != nil && ms.overlay == nil {
		h, ok, frontierMatched := ms.timeIdx.GetHeightBeforeTimeForFrontier(tUnix, hh)
		if ok {
			m, err := ms.ByHeight(h)
			if err != nil {
				return nil, err
			}
			if m != nil && m.TimestampUnix < tUnix {
				if frontierMatched || h == hh.Height {
					return m, nil
				}
				nextM, err := ms.HeaderByHeight(h + 1)
				if err != nil {
					return nil, err
				}
				if nextM != nil && nextM.TimestampUnix >= tUnix {
					return m, nil
				}
			}
		} else if frontierMatched {
			return nil, nil
		} else {
			m1, err := ms.HeaderByHeight(1)
			if err != nil {
				return nil, err
			}
			if m1 != nil && m1.TimestampUnix >= tUnix {
				return nil, nil
			}
		}
	}
	return ms.getMomentumBeforeTimeByStore(tUnix, hh.Height)
}

func (ms *MomentumStore) getMomentumBeforeTimeByStore(tUnix uint64, maxHeight uint64) (*nom.Momentum, error) {
	lo := uint64(1)
	hi := maxHeight
	var bestHeight uint64
	for lo <= hi {
		mid := lo + (hi-lo)/2
		m, err := ms.HeaderByHeight(mid)
		if err != nil {
			return nil, err
		}
		if m == nil {
			return nil, fmt.Errorf("%w: missing momentum at height %d", ErrCorruptEncoding, mid)
		}
		if m.TimestampUnix < tUnix {
			bestHeight = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if bestHeight == 0 {
		return nil, nil
	}
	return ms.ByHeight(bestHeight)
}

// GetAccountStore returns an AccountStore scoped to [0x03] || addr[20].
// Read-only when ms is read-only; writable into ms's overlay when ms is writable.
func (ms *MomentumStore) GetAccountStore(addr types.Address) *AccountStore {
	pref := AccountStorePrefix(addr)
	if ms.overlay != nil {
		return NewAccountStorePrefixedOverlay(addr, ms.overlay, pref[:])
	}
	return NewAccountStoreReader(addr, ms.reader, ms.hot, pref[:])
}

// GetAccountMailbox returns an AccountMailbox scoped to [0x04] || addr[20].
// Read-only when ms is read-only; writable into ms's overlay when ms is writable.
func (ms *MomentumStore) GetAccountMailbox(addr types.Address) *AccountMailbox {
	pref := AccountMailboxPrefix(addr)
	if ms.overlay != nil {
		return NewAccountMailboxOverlay(addr, ms.overlay, pref[:])
	}
	return NewAccountMailboxReader(addr, ms.reader, ms.hot, pref[:])
}

// SetBlockConfirmationHeight writes [0x05] || blockHash[32] -> be_u64(momHeight).
func (ms *MomentumStore) SetBlockConfirmationHeight(blockHash types.Hash, momHeight uint64) error {
	var key [1 + types.HashSize]byte
	key[0] = PrefixMomentumBlockConfHeight
	copy(key[1:], blockHash[:])
	var val [8]byte
	binary.BigEndian.PutUint64(val[:], momHeight)
	return ms.put(key[:], val[:])
}

// GetBlockConfirmationHeight reads the momentum height that confirmed blockHash
// from [0x05] || blockHash[32]. Returns (0, false, nil) if unconfirmed.
func (ms *MomentumStore) GetBlockConfirmationHeight(blockHash types.Hash) (uint64, bool, error) {
	var key [1 + types.HashSize]byte
	key[0] = PrefixMomentumBlockConfHeight
	copy(key[1:], blockHash[:])

	raw, ok, err := ms.get(key[:])
	if err != nil || !ok {
		return 0, false, err
	}
	if len(raw) != 8 {
		return 0, false, fmt.Errorf("%w: confirmation height len=%d", ErrCorruptEncoding, len(raw))
	}
	return binary.BigEndian.Uint64(raw), true, nil
}

// SetZnnBalance writes addr's cached ZNN balance to [0x08] || addr[20] as exact
// 32-byte big-endian BigIntToBytes (32 zero bytes when 0, never deleted; spec/03 §4.2).
func (ms *MomentumStore) SetZnnBalance(addr types.Address, balance common.Uint256) error {
	var key [1 + types.AddressSize]byte
	key[0] = PrefixMomentumZnnBalance
	copy(key[1:], addr[:])
	b32 := balance.ToBytes32()
	return ms.put(key[:], b32[:])
}

// GetZnnBalance reads addr's cached 32-byte BE ZNN balance from [0x08] || addr[20].
// Returns zero Uint256 when absent.
func (ms *MomentumStore) GetZnnBalance(addr types.Address) (common.Uint256, error) {
	var key [1 + types.AddressSize]byte
	key[0] = PrefixMomentumZnnBalance
	copy(key[1:], addr[:])

	raw, ok, err := ms.get(key[:])
	if err != nil || !ok {
		return common.Uint256{}, err
	}
	if len(raw) != 32 {
		return common.Uint256{}, fmt.Errorf("%w: momentum znn balance len=%d, want 32", ErrCorruptEncoding, len(raw))
	}
	var b32 [32]byte
	copy(b32[:], raw)
	return common.FromBytes32(b32), nil
}

// SetAccountHeaderByHash writes [0x09] || hdr.Hash[32] -> AccountHeaderProto.
func (ms *MomentumStore) SetAccountHeaderByHash(hdr types.AccountHeader) error {
	var key [1 + types.HashSize]byte
	key[0] = PrefixMomentumAccountHeaderByHash
	copy(key[1:], hdr.Hash[:])
	return ms.put(key[:], nom.SerializeAccountHeaderProto(hdr))
}

// GetAccountHeaderByHash reads the confirmed AccountHeader for blockHash from
// [0x09] || blockHash[32], or returns (nil, nil) if absent.
func (ms *MomentumStore) GetAccountHeaderByHash(blockHash types.Hash) (*types.AccountHeader, error) {
	var key [1 + types.HashSize]byte
	key[0] = PrefixMomentumAccountHeaderByHash
	copy(key[1:], blockHash[:])

	raw, ok, err := ms.get(key[:])
	if err != nil || !ok {
		return nil, err
	}
	hdr, err := nom.DecodeAccountHeaderProto(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: account header by hash: %v", ErrCorruptEncoding, err)
	}
	return &hdr, nil
}

// GetAccountBlockByHash resolves blockHash via [0x09] || blockHash[32] and
// loads the full AccountBlock from the owning AccountStore.
func (ms *MomentumStore) GetAccountBlockByHash(blockHash types.Hash) (*nom.AccountBlock, error) {
	hdr, err := ms.GetAccountHeaderByHash(blockHash)
	if err != nil || hdr == nil {
		return nil, err
	}
	return ms.GetAccountStore(hdr.Address).ByHeight(hdr.Height)
}

// frontierIdentifierKey is a read-only 1-byte key avoiding slice heap escapes on hot reads.
var frontierIdentifierKey = [1]byte{KeyFrontierIdentifier}

// frontierFromPinnedView extracts (Hash, Height) directly from an immutable
// *storage.FrontierView with 0 store reads and 0 heap allocations.
func (ms *MomentumStore) frontierFromPinnedView() (types.HashHeight, bool) {
	if ms.overlay != nil {
		return types.ZeroHashHeight, false
	}
	if view, ok := ms.reader.(*storage.FrontierView); ok && view != nil {
		return types.HashHeight{Hash: view.Hash, Height: view.Height}, true
	}
	return types.ZeroHashHeight, false
}
