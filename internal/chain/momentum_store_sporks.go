package chain

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// IsSporkActiveErr reports whether spork id is active and enforced at ms's
// frontier height (height > 1 && Activated && EnforcementHeight <= height;
// spec/05 §1.2), propagating any underlying storage or decoding errors instead
// of swallowing them as "inactive".
//
// On a FrontierView-backed read-only store whose frontier matches SporkIndex,
// this executes with 0 store reads and 0 heap allocations.
func (ms *MomentumStore) IsSporkActiveErr(id types.Hash) (bool, error) {
	if hh, ok := ms.frontierFromPinnedView(); ok {
		if hh.Height <= 1 {
			return false, nil
		}
		if ms.sporkIdx != nil {
			if active, matched := ms.sporkIdx.IsSporkActiveForFrontier(hh, id); matched {
				return active, nil
			}
		}
	}
	hh, err := ms.Identifier()
	if err != nil || hh.Height <= 1 {
		return false, err
	}
	if ms.sporkIdx != nil && ms.overlay == nil {
		if active, matched := ms.sporkIdx.IsSporkActiveForFrontier(hh, id); matched {
			return active, nil
		}
	}
	return ms.isSporkActiveFromStoreErr(hh.Height, id)
}

// IsSporkActive reports whether spork id is active at ms's frontier height.
// Per spec/05 §1.2, returns false when frontier height <= 1.
// Uses SporkIndex ONLY when its immutable snapshot atomically matches ms's
// exact frontier (Height, Hash), falling back to ms's own MVCC snapshot otherwise.
// Callers that must fail closed on historical storage I/O errors should use IsSporkActiveErr.
func (ms *MomentumStore) IsSporkActive(id types.Hash) bool {
	active, err := ms.IsSporkActiveErr(id)
	return err == nil && active
}

func (ms *MomentumStore) isSporkActiveFromStoreErr(height uint64, id types.Hash) (bool, error) {
	if height <= 1 {
		return false, nil
	}
	key := NomSporkKey(id)
	var rec SporkRecord
	ok, err := ms.viewValue(key[:], func(raw []byte) error {
		var decErr error
		rec, decErr = DecodeSporkRecord(raw)
		return decErr
	})
	if err != nil || !ok {
		return false, err
	}
	return rec.Activated && rec.EnforcementHeight <= height, nil
}

// SporkMaskErr returns the canonical 5-bit embedded contract variant mask with
// downward closure at ms's frontier height (0 when frontier height <= 1),
// propagating any storage or decoding errors on historical reads.
//
// On a FrontierView-backed read-only store whose frontier matches SporkIndex,
// this executes with 0 store reads and 0 heap allocations.
func (ms *MomentumStore) SporkMaskErr() (uint8, error) {
	if hh, ok := ms.frontierFromPinnedView(); ok {
		if hh.Height <= 1 {
			return 0, nil
		}
		if ms.sporkIdx != nil {
			if mask, matched := ms.sporkIdx.SporkMaskForFrontier(hh); matched {
				return mask, nil
			}
		}
	}
	hh, err := ms.Identifier()
	if err != nil || hh.Height <= 1 {
		return 0, err
	}
	if ms.sporkIdx != nil && ms.overlay == nil {
		if mask, matched := ms.sporkIdx.SporkMaskForFrontier(hh); matched {
			return mask, nil
		}
	}
	accel, err := ms.isSporkActiveFromStoreErr(hh.Height, types.AcceleratorSpork)
	if err != nil {
		return 0, err
	}
	bridgeLiq, err := ms.isSporkActiveFromStoreErr(hh.Height, types.BridgeAndLiquiditySpork)
	if err != nil {
		return 0, err
	}
	htlc, err := ms.isSporkActiveFromStoreErr(hh.Height, types.HtlcSpork)
	if err != nil {
		return 0, err
	}
	dp, err := ms.isSporkActiveFromStoreErr(hh.Height, types.DynamicPlasmaSpork)
	if err != nil {
		return 0, err
	}
	ptlc, err := ms.isSporkActiveFromStoreErr(hh.Height, types.PtlcSpork)
	if err != nil {
		return 0, err
	}
	return common.SporkVariantKey(accel, bridgeLiq, htlc, dp, ptlc), nil
}

// SporkMask returns the canonical 5-bit embedded contract variant mask with
// downward closure at ms's frontier height (0 when frontier height <= 1).
// Callers that must fail closed on historical storage I/O errors should use SporkMaskErr.
func (ms *MomentumStore) SporkMask() uint8 {
	mask, err := ms.SporkMaskErr()
	if err != nil {
		return 0
	}
	return mask
}

// EnforcedSporks returns all sporks active and enforced at ms's frontier height,
// sorted deterministically by ascending ID. Returns (nil, nil) when height <= 1.
func (ms *MomentumStore) EnforcedSporks() ([]SporkRecord, error) {
	if hh, ok := ms.frontierFromPinnedView(); ok {
		if hh.Height <= 1 {
			return nil, nil
		}
		if ms.sporkIdx != nil {
			if enforced, matched := ms.sporkIdx.EnforcedSporksForFrontier(hh); matched {
				return enforced, nil
			}
		}
	}
	hh, err := ms.Identifier()
	if err != nil || hh.Height <= 1 {
		return nil, err
	}
	if ms.sporkIdx != nil && ms.overlay == nil {
		if enforced, matched := ms.sporkIdx.EnforcedSporksForFrontier(hh); matched {
			return enforced, nil
		}
	}
	prefix := nomSporkPrefix()
	it, err := ms.newIter(prefix[:], storage.PrefixUpperBound(prefix[:]))
	if err != nil {
		return nil, err
	}

	var enforced []SporkRecord
	for ok := it.First(); ok; ok = it.Next() {
		id, valid := parseNomSporkKey(it.Key())
		if !valid {
			continue
		}
		rec, decErr := DecodeSporkRecord(it.Value())
		if decErr != nil {
			_ = it.Close()
			return nil, decErr
		}
		if rec.ID != id {
			_ = it.Close()
			return nil, fmt.Errorf("%w: spork key %s != payload %s", ErrInvalidSporkRecord, id, rec.ID)
		}
		if rec.Activated && rec.EnforcementHeight <= hh.Height {
			enforced = append(enforced, rec)
		}
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return nil, iterErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	slices.SortFunc(enforced, func(a, b SporkRecord) int {
		return a.ID.Cmp(b.ID)
	})
	return enforced, nil
}

// isCanonicalInView checks in O(1) (single 33-byte point lookup) whether hh is
// canonical in view's committed snapshot.
func isCanonicalInView(view *storage.FrontierView, hh types.HashHeight) (bool, error) {
	if view == nil || hh.Height == 0 || hh.Hash == types.ZeroHash || hh.Height > view.Height {
		return false, nil
	}
	if hh.Height == view.Height {
		return hh.Hash == view.Hash, nil
	}
	var key [1 + types.HashSize]byte
	key[0] = PrefixHeightByHash
	copy(key[1:], hh.Hash[:])
	raw, closer, err := view.Get(key[:])
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		if errors.Is(err, storage.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	var gotH uint64
	if len(raw) == 8 {
		gotH = binary.BigEndian.Uint64(raw)
	}
	if closeErr := closer.Close(); closeErr != nil {
		return false, closeErr
	}
	return len(raw) == 8 && gotH == hh.Height, nil
}

func hasDefaultSporkIDs(params *common.ProtocolParams) bool {
	if params == nil {
		return true
	}
	cfg := params.Config()
	return types.Hash(cfg.AcceleratorSporkID) == types.AcceleratorSpork &&
		types.Hash(cfg.BridgeAndLiquiditySporkID) == types.BridgeAndLiquiditySpork &&
		types.Hash(cfg.HtlcSporkID) == types.HtlcSpork &&
		types.Hash(cfg.DynamicPlasmaSporkID) == types.DynamicPlasmaSpork &&
		types.Hash(cfg.PtlcSporkID) == types.PtlcSpork
}

// IsSporkActiveAtHeight reports whether spork id was BOTH recorded/landed on
// chain at or before height (activatedAt <= height) AND enforced at height
// (height > 1 && Activated && EnforcementHeight <= height; spec/05 §1.2,
// Phase 2 Finding 3).
//
// For height >= ms's frontier height (e.g. evaluating child height parentH+1
// on parentStore), evaluates ms's frontier spork record against height.
// For height < ms's frontier height, evaluates the exact historical state as of
// height in O(1) via SporkIndex landing heights (falling back to storeLoader,
// canonical ChainCache, or abandoned pinned-view rollback patches) and fails
// closed on storage/decode errors or unavailable history on bare read-only stores.
func (ms *MomentumStore) IsSporkActiveAtHeight(id types.Hash, height uint64) (bool, error) {
	if ms == nil {
		return false, ErrNilStore
	}
	if height <= 1 {
		return false, nil
	}
	frontierHH, ok := ms.frontierFromPinnedView()
	if !ok {
		var err error
		frontierHH, err = ms.Identifier()
		if err != nil {
			return false, err
		}
	}
	if frontierHH.Height == 0 {
		return false, nil
	}
	if height >= frontierHH.Height {
		if ms.sporkIdx != nil && ms.overlay == nil {
			if active, matched := ms.sporkIdx.IsSporkActiveForFrontierAtHeight(frontierHH, height, id); matched {
				return active, nil
			}
		}
		return ms.isSporkActiveFromStoreErr(height, id)
	}

	var single [1]types.Hash
	single[0] = id
	actives, known, err := ms.evalSporksAtHistoricalHeight(frontierHH, types.ZeroHashHeight, height, single[:])
	if err != nil {
		return false, err
	}
	if !known {
		// Isolated synthetic single-snapshot overlay: evaluate against overlay record.
		return ms.isSporkActiveFromStoreErr(height, id)
	}
	return len(actives) == 1 && actives[0], nil
}

// SporkMaskAtHeight returns the canonical 5-bit embedded contract variant mask
// with downward closure as of height (always 0 when height <= 1), routing spork
// IDs through params (defaulting to common.AlphanetParams() when nil) and
// requiring each spork to have BOTH landed at or before height AND
// EnforcementHeight <= height (spec/05 §1.2, Phase 2 Finding 3).
func (ms *MomentumStore) SporkMaskAtHeight(height uint64, params *common.ProtocolParams) (uint8, error) {
	if ms == nil {
		return 0, ErrNilStore
	}
	if height <= 1 {
		return 0, nil
	}
	frontierHH, ok := ms.frontierFromPinnedView()
	if !ok {
		var err error
		frontierHH, err = ms.Identifier()
		if err != nil {
			return 0, err
		}
	}
	if frontierHH.Height == 0 {
		return 0, nil
	}

	defaultIDs := hasDefaultSporkIDs(params)
	if defaultIDs && ms.sporkIdx != nil && ms.overlay == nil {
		if height >= frontierHH.Height {
			if mask, matched := ms.sporkIdx.SporkMaskForFrontierAtHeight(frontierHH, height); matched {
				return mask, nil
			}
		} else {
			anchor := frontierHH
			if ms.anchorTip.Height >= frontierHH.Height && ms.anchorTip.Hash != types.ZeroHash {
				anchor = ms.anchorTip
			}
			if mask, matched := ms.sporkIdx.SporkMaskForFrontierAtHeight(anchor, height); matched {
				return mask, nil
			}
		}
	}

	if params == nil {
		params = common.AlphanetParams()
	}
	pCfg := params.Config()
	ids := [5]types.Hash{
		types.Hash(pCfg.AcceleratorSporkID),
		types.Hash(pCfg.BridgeAndLiquiditySporkID),
		types.Hash(pCfg.HtlcSporkID),
		types.Hash(pCfg.DynamicPlasmaSporkID),
		types.Hash(pCfg.PtlcSporkID),
	}

	if height >= frontierHH.Height {
		var vals [5]bool
		for i, id := range ids {
			v, err := ms.IsSporkActiveAtHeight(id, height)
			if err != nil {
				return 0, err
			}
			vals[i] = v
		}
		return common.SporkVariantKey(vals[0], vals[1], vals[2], vals[3], vals[4]), nil
	}

	actives, known, err := ms.evalSporksAtHistoricalHeight(frontierHH, types.ZeroHashHeight, height, ids[:])
	if err != nil {
		return 0, err
	}
	if !known {
		// Isolated synthetic single-snapshot overlay: evaluate against overlay records.
		var vals [5]bool
		for i, id := range ids {
			v, sErr := ms.isSporkActiveFromStoreErr(height, id)
			if sErr != nil {
				return 0, sErr
			}
			vals[i] = v
		}
		return common.SporkVariantKey(vals[0], vals[1], vals[2], vals[3], vals[4]), nil
	}
	return common.SporkVariantKey(actives[0], actives[1], actives[2], actives[3], actives[4]), nil
}

// evalSporksAtHistoricalHeight evaluates whether each spork in ids was BOTH
// recorded/landed on chain and enforced as of targetHeight (< frontierHH.Height).
//
// Resolution order (P2-01/P2-16):
//  1. SporkIndex landing heights / undo history (O(1) lock-free on tip or recentHashes).
//  2. Attached storeLoader (e.g. Stage-4 coalesced sync staged heights).
//  3. Canonicality verification via canonStore + O(1) SporkIndex / O(log H) ChainCache
//     (handles pinned views > 512 heights behind canonical tip without linear rewind).
//  4. Non-bare pinned FrontierView rollback patches (strictly for abandoned non-canonical
//     branches after reorg, or unanchored index/cache-backed views > 512 behind tip;
//     NEVER triggered on bare NewMomentumStoreReader(kv, nil, nil, nil)).
//  5. Isolated synthetic single-snapshot overlay -> (nil, false, nil); the
//     callers decide (AcknowledgementRequirement.Check fails closed on it).
//  6. Bare read-only store -> fail closed with ErrHistoricalSporkStateUnavailable.
func (ms *MomentumStore) evalSporksAtHistoricalHeight(
	frontierHH types.HashHeight,
	targetHH types.HashHeight,
	targetHeight uint64,
	ids []types.Hash,
) (actives []bool, known bool, err error) {
	if len(ids) == 0 {
		return nil, true, nil
	}
	if targetHeight <= 1 {
		return make([]bool, len(ids)), true, nil
	}

	anchor := frontierHH
	if ms.anchorTip.Height >= frontierHH.Height && ms.anchorTip.Hash != types.ZeroHash {
		anchor = ms.anchorTip
	}

	// Path 1: O(1) pure-RAM check via SporkIndex landing heights / undo history.
	if ms.sporkIdx != nil && ms.overlay == nil {
		out := make([]bool, len(ids))
		allMatched := true
		for i, id := range ids {
			active, matched := ms.sporkIdx.IsSporkActiveAtHistoricalHeight(anchor, targetHeight, id)
			if !matched {
				allMatched = false
				break
			}
			out[i] = active
		}
		if allMatched {
			return out, true, nil
		}
	}

	// Path 2: Attached historical/staged store loader (e.g. Stage-4 coalesced sync).
	if ms.storeLoader != nil {
		hh := targetHH
		if hh.Height == 0 || hh.Hash == types.ZeroHash {
			m, mErr := ms.ByHeight(targetHeight)
			if mErr != nil {
				return nil, true, mErr
			}
			if m == nil {
				return nil, true, ErrMomentumNotFound
			}
			hh = m.Identifier()
		}
		histMS, rel, ok, loadErr := ms.LoadStoreAt(hh)
		if loadErr != nil {
			if rel != nil {
				rel()
			}
			return nil, true, loadErr
		}
		if ok && histMS != nil {
			defer rel()
			out := make([]bool, len(ids))
			for i, id := range ids {
				active, activeErr := histMS.IsSporkActiveErr(id)
				if activeErr != nil {
					return nil, true, activeErr
				}
				out[i] = active
			}
			return out, true, nil
		}
	}

	// Path 3: Canonical verification + O(1) SporkIndex / O(log H) ChainCache.
	if ms.overlay == nil {
		// Only consult shared ChainCache when protected by rollbackSeq OR when
		// no pinned FrontierView exists for Path 4 fallback. Hand-built stores
		// carrying a pinned FrontierView without rollbackSeq skip directly to
		// Path 4 (evalSporksFromPinnedRollback) so even identical-branch ABA
		// cannot produce a torn ChainCache read.
		canUseChainCache := ms.chainCache != nil && (ms.rollbackSeq != nil || ms.resolvePinnedView() == nil)

		// Path 3a: Verify anchor canonicality in owning VersionedStore (O(1) point lookup),
		// unlocking O(1) SporkIndex landing heights and O(log H) ChainCache even for views
		// pinned >512 heights behind tip (P2-01/P2-16 Case B).
		if ms.canonStore != nil && anchor.Height > 0 && anchor.Hash != types.ZeroHash {
			for attempt := 0; attempt < 2; attempt++ {
				var seqBefore uint64
				if ms.rollbackSeq != nil {
					seqBefore = ms.rollbackSeq.Load()
					if seqBefore&1 != 0 {
						// Concurrent rollback in flight: skip shared caches and
						// read directly from ms's immutable pinned view (Path 4).
						break
					}
				}
				liveView := ms.canonStore.AcquireView()
				if liveView == nil {
					break
				}
				canon, cErr := isCanonicalInView(liveView, anchor)
				if cErr != nil {
					liveView.Release()
					return nil, true, cErr
				}
				if !canon {
					// Anchor is NOT on the live canonical chain (abandoned branch);
					// never consult lagging ChainCache — jump straight to Path 4.
					liveView.Release()
					break
				}
				liveTip := types.HashHeight{Hash: liveView.Hash, Height: liveView.Height}
				if ms.sporkIdx != nil {
					out := make([]bool, len(ids))
					allMatched := true
					for i, id := range ids {
						active, matched := ms.sporkIdx.IsSporkActiveAtHistoricalHeight(liveTip, targetHeight, id)
						if !matched {
							allMatched = false
							break
						}
						out[i] = active
					}
					if allMatched {
						liveView.Release()
						return out, true, nil
					}
				}
				if !canUseChainCache {
					liveView.Release()
					break
				}
				ccTip, tipOK := readChainCacheTipStable(ms.chainCache)
				ccCanon := false
				if tipOK && ccTip.Height >= anchor.Height {
					if ccTip == liveTip {
						ccCanon = true
					} else if ok, err := isCanonicalInView(liveView, ccTip); err == nil && ok {
						ccCanon = true
					}
				}
				liveView.Release()
				if !ccCanon {
					break
				}
				out, valid, ccErr := ms.evalSporksFromChainCacheValidated(anchor, targetHeight, ids, ccTip, seqBefore)
				if ccErr != nil {
					return nil, true, ccErr
				}
				if valid {
					return out, true, nil
				}
				// If a rollback occurred (not just a pure forward commit), stop
				// retrying and fall straight through to Path 4.
				if ms.rollbackSeq != nil && ms.rollbackSeq.Load() != seqBefore {
					break
				}
			}
		} else if ms.canonStore == nil && canUseChainCache && anchor.Height > 0 && anchor.Hash != types.ZeroHash {
			// Path 3b: Direct ChainCache canonical match strictly when canonStore is
			// unset and either rollbackSeq is attached (ABA-safe) or no pinned
			// FrontierView exists. Re-validates rollbackSeq and tip stability before
			// and after reads so concurrent rollbacks never return torn results.
			for attempt := 0; attempt < 2; attempt++ {
				var seqBefore uint64
				if ms.rollbackSeq != nil {
					seqBefore = ms.rollbackSeq.Load()
					if seqBefore&1 != 0 {
						break
					}
				}
				ccTip, tipOK := readChainCacheTipStable(ms.chainCache)
				if !tipOK {
					break
				}
				ccMatch := ccTip == anchor
				if !ccMatch && anchor.Height < ccTip.Height {
					if h, hErr := ms.chainCache.HashAt(anchor.Height); hErr == nil && h == anchor.Hash {
						ccMatch = true
					}
				}
				if !ccMatch {
					break
				}
				out, valid, ccErr := ms.evalSporksFromChainCacheValidated(anchor, targetHeight, ids, ccTip, seqBefore)
				if ccErr != nil {
					return nil, true, ccErr
				}
				if valid {
					return out, true, nil
				}
				if ms.rollbackSeq != nil && ms.rollbackSeq.Load() != seqBefore {
					break
				}
			}
		}

		// Path 4 (P2-01/P2-16 Case C): Non-bare pinned FrontierView rollback fallback.
		// Handles abandoned reorged branches (not canonical on live tip), concurrent
		// rollbacks racing ChainCache, and manually constructed index/cache-backed
		// views >512 behind tip without canonStore. Strictly gated on
		// (sporkIdx != nil || chainCache != nil || canonStore != nil) so bare
		// NewMomentumStoreReader(kv, nil, nil, nil) always fails closed.
		if ms.sporkIdx != nil || ms.chainCache != nil || ms.canonStore != nil {
			if view := ms.resolvePinnedView(); view != nil && targetHeight < frontierHH.Height && frontierHH.Height <= view.Height {
				return ms.evalSporksFromPinnedRollback(view, frontierHH.Height, targetHeight, ids)
			}
		}
	}

	// Path 5: Isolated single-snapshot synthetic overlay with no backing store.
	if ms.overlay != nil && ms.reader == nil && ms.storeLoader == nil && ms.chainCache == nil && ms.canonStore == nil {
		return nil, false, nil
	}

	// Path 6: Fail closed on bare read-only stores where history cannot be proven.
	return nil, true, ErrHistoricalSporkStateUnavailable
}

func readChainCacheTipStable(cc *cache.ChainCache) (types.HashHeight, bool) {
	if cc == nil {
		return types.ZeroHashHeight, false
	}
	h1 := cc.Height()
	hash := cc.Hash()
	h2 := cc.Height()
	if h1 != h2 || h1 == 0 || hash == types.ZeroHash {
		return types.ZeroHashHeight, false
	}
	return types.HashHeight{Hash: hash, Height: h1}, true
}

func (ms *MomentumStore) isAnchorCanonicalNow(anchor types.HashHeight) (bool, error) {
	if ms.canonStore == nil {
		return true, nil
	}
	liveView := ms.canonStore.AcquireView()
	if liveView == nil {
		return false, nil
	}
	defer liveView.Release()
	return isCanonicalInView(liveView, anchor)
}

// evalSporksFromChainCacheValidated reads spork records at targetHeight from
// ms.chainCache using seqlock-style pre/post validation against rollbackSeq,
// ChainCache's tip (Height, Hash), and canonStore canonicality. Whenever a
// concurrent rollback or tip move invalidates the read window, returns
// (nil, false, nil) so callers discard the read and fall through cleanly to
// evalSporksFromPinnedRollback.
func (ms *MomentumStore) evalSporksFromChainCacheValidated(
	anchor types.HashHeight,
	targetHeight uint64,
	ids []types.Hash,
	expectedTip types.HashHeight,
	seqBefore uint64,
) ([]bool, bool, error) {
	cc := ms.chainCache
	if cc == nil {
		return nil, false, nil
	}
	if ms.rollbackSeq == nil && ms.resolvePinnedView() != nil {
		return nil, false, nil
	}
	if ms.rollbackSeq != nil {
		if seqBefore&1 != 0 || ms.rollbackSeq.Load() != seqBefore {
			return nil, false, nil
		}
	}

	out := make([]bool, len(ids))
	for i, id := range ids {
		raw, found, cacheErr := cc.GetSporkRaw(id, targetHeight)
		if cacheErr != nil {
			return nil, false, cacheErr
		}
		if !found {
			out[i] = false
			continue
		}
		rec, decErr := DecodeSporkRecord(raw)
		if decErr != nil {
			return nil, false, decErr
		}
		out[i] = IsSporkEnforcedAt(rec.Activated, rec.EnforcementHeight, targetHeight)
	}

	if ms.rollbackSeq != nil && ms.rollbackSeq.Load() != seqBefore {
		return nil, false, nil
	}
	tipAfter, ok := readChainCacheTipStable(cc)
	if !ok || tipAfter != expectedTip {
		return nil, false, nil
	}
	if ms.canonStore != nil {
		canon, cErr := ms.isAnchorCanonicalNow(anchor)
		if cErr != nil {
			return nil, false, cErr
		}
		if !canon {
			return nil, false, nil
		}
	}
	return out, true, nil
}

func (ms *MomentumStore) evalSporksFromPinnedRollback(
	view *storage.FrontierView,
	fromHeight uint64,
	targetHeight uint64,
	ids []types.Hash,
) ([]bool, bool, error) {
	type sporkState struct {
		present bool
		raw     []byte
	}
	states := make(map[types.Hash]sporkState, len(ids))
	for _, id := range ids {
		k := NomSporkKey(id)
		raw, found, getErr := ms.get(k[:])
		if getErr != nil {
			return nil, true, getErr
		}
		states[id] = sporkState{present: found, raw: raw}
	}
	for h := fromHeight; h > targetHeight; h-- {
		rb, rbErr := view.GetRollbackPatch(h)
		if rbErr != nil {
			return nil, true, rbErr
		}
		if rb == nil || rb.Len() == 0 {
			continue
		}
		for _, entry := range rb.Entries() {
			id, valid := parseNomSporkKey(entry.Key)
			if !valid {
				continue
			}
			if _, tracked := states[id]; !tracked {
				continue
			}
			if entry.Deleted {
				states[id] = sporkState{present: false}
			} else {
				states[id] = sporkState{present: true, raw: entry.Value}
			}
		}
	}
	out := make([]bool, len(ids))
	for i, id := range ids {
		st := states[id]
		if !st.present {
			out[i] = false
			continue
		}
		rec, decErr := DecodeSporkRecord(st.raw)
		if decErr != nil {
			return nil, true, decErr
		}
		out[i] = IsSporkEnforcedAt(rec.Activated, rec.EnforcementHeight, targetHeight)
	}
	return out, true, nil
}

// areAllSporksActiveAtHistoricalHeight verifies whether every spork in ids was
// recorded, activated, and enforced as of targetHH's own state on the canonical
// chain ending at frontierHH. known is false (with allActive false and a nil
// error) when ms has no source for targetHH's spork state (Path 5 of
// evalSporksAtHistoricalHeight); callers must treat that as undecidable.
func (ms *MomentumStore) areAllSporksActiveAtHistoricalHeight(
	frontierHH types.HashHeight,
	targetHH types.HashHeight,
	ids []types.Hash,
) (allActive bool, known bool, err error) {
	if len(ids) == 0 {
		return true, true, nil
	}
	if targetHH.Height <= 1 {
		return false, true, nil
	}
	if targetHH == frontierHH {
		for _, id := range ids {
			active, err := ms.IsSporkActiveErr(id)
			if err != nil {
				return false, true, err
			}
			if !active {
				return false, true, nil
			}
		}
		return true, true, nil
	}

	// Zero-alloc hot fast path on SporkIndex before delegating to unified evaluator.
	if ms.sporkIdx != nil && ms.overlay == nil {
		anchor := frontierHH
		if ms.anchorTip.Height >= frontierHH.Height && ms.anchorTip.Hash != types.ZeroHash {
			anchor = ms.anchorTip
		}
		allMatched := true
		for _, id := range ids {
			active, matched := ms.sporkIdx.IsSporkActiveAtHistoricalHeight(anchor, targetHH.Height, id)
			if !matched {
				allMatched = false
				break
			}
			if !active {
				return false, true, nil
			}
		}
		if allMatched {
			return true, true, nil
		}
	}

	actives, known, err := ms.evalSporksAtHistoricalHeight(frontierHH, targetHH, targetHH.Height, ids)
	if err != nil || !known {
		// Never report allActive when the state is unknown: callers must
		// check known and fail closed (AcknowledgementRequirement.Check).
		return false, known, err
	}
	for _, a := range actives {
		if !a {
			return false, true, nil
		}
	}
	return true, true, nil
}
