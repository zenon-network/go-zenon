package rpc

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 4. embedded.pillar (11 Methods)
// -----------------------------------------------------------------------------

type rpcPillarStats struct {
	ProducedMomentums uint64 `json:"producedMomentums"`
	ExpectedMomentums uint64 `json:"expectedMomentums"`
}

type rpcPillarInfo struct {
	Name                         string         `json:"name"`
	Rank                         int            `json:"rank"`
	Type                         uint8          `json:"type"`
	OwnerAddress                 string         `json:"ownerAddress"`
	ProducerAddress              string         `json:"producerAddress"`
	WithdrawAddress              string         `json:"withdrawAddress"`
	IsRevocable                  bool           `json:"isRevocable"`
	RevokeCooldown               int64          `json:"revokeCooldown"`
	RevokeTimestamp              int64          `json:"revokeTimestamp"`
	GiveMomentumRewardPercentage uint8          `json:"giveMomentumRewardPercentage"`
	GiveDelegateRewardPercentage uint8          `json:"giveDelegateRewardPercentage"`
	CurrentStats                 rpcPillarStats `json:"currentStats"`
	Weight                       AmountJSON     `json:"weight"`
}

type rpcPillarInfoList struct {
	Count uint32          `json:"count"`
	List  []rpcPillarInfo `json:"list"`
}

type rpcDelegatedPillar struct {
	Name   string     `json:"name"`
	Status uint8      `json:"status"`
	Weight AmountJSON `json:"weight"`
}

type rpcPillarEpochHistory struct {
	Name                         string     `json:"name"`
	Epoch                        uint64     `json:"epoch"`
	GiveBlockRewardPercentage    uint8      `json:"giveBlockRewardPercentage"`
	GiveDelegateRewardPercentage uint8      `json:"giveDelegateRewardPercentage"`
	ProducedBlockNum             int32      `json:"producedBlockNum"`
	ExpectedBlockNum             int32      `json:"expectedBlockNum"`
	Weight                       AmountJSON `json:"weight"`
}

type rpcPillarEpochHistoryList struct {
	Count int64                   `json:"count"`
	List  []rpcPillarEpochHistory `json:"list"`
}

type pillarRankingFlight struct {
	done chan struct{}
	list []rpcPillarInfo
	err  error
}

// pillarRankingCache deduplicates and caches ranked pillar info per canonical
// frontier (height, hash) so concurrent embedded.pillar.{getAll,getByName,getByOwner}
// calls share a single computation with O(1) steady-state latency and RSS (P7-05, P7-06).
type pillarRankingCache struct {
	mu       sync.Mutex
	cachedHH types.HashHeight
	cached   []rpcPillarInfo
	inFlight map[types.HashHeight]*pillarRankingFlight
}

func newPillarRankingCache() *pillarRankingCache {
	return &pillarRankingCache{
		inFlight: make(map[types.HashHeight]*pillarRankingFlight, 4),
	}
}

func (c *pillarRankingCache) get(b *Backend, ms *chain.MomentumStore) ([]rpcPillarInfo, error) {
	if ms == nil {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "momentum store unavailable"}
	}
	hh, err := ms.Identifier()
	if err != nil {
		return nil, err
	}
	if hh.Height == 0 || hh.Hash == types.ZeroHash || (b != nil && b.AccountPool != nil && b.AccountPool.HasUncommittedBlocks(types.PillarContract)) {
		return computeAllPillarsRanked(b, ms, true)
	}

	c.mu.Lock()
	if c.cachedHH == hh && c.cached != nil {
		out := c.cached
		c.mu.Unlock()
		return out, nil
	}
	if fl, ok := c.inFlight[hh]; ok {
		c.mu.Unlock()
		<-fl.done
		return fl.list, fl.err
	}
	fl := &pillarRankingFlight{done: make(chan struct{})}
	c.inFlight[hh] = fl
	c.mu.Unlock()

	list, compErr := computeAllPillarsRanked(b, ms, false)

	c.mu.Lock()
	delete(c.inFlight, hh)
	if compErr == nil {
		c.cachedHH = hh
		c.cached = list
	}
	fl.list = list
	fl.err = compErr
	close(fl.done)
	c.mu.Unlock()
	return list, compErr
}

func computeAllPillarsRanked(b *Backend, ms *chain.MomentumStore, includePool bool) ([]rpcPillarInfo, error) {
	var (
		vctx abi_common.VmContext
		err  error
	)
	if includePool {
		vctx, err = b.contractVmContext(ms, types.PillarContract)
	} else {
		vctx, err = b.committedContractVmContext(ms, types.PillarContract)
	}
	if err != nil {
		return nil, err
	}
	cfg := b.params().Config()
	var nowUnix int64
	if f := vctx.FrontierMomentum(); f != nil {
		nowUnix = int64(f.TimestampUnix)
	}

	// P7-05: route pillar weights through Consensus.GetPillarWeights() when
	// consensus is attached (last completed election tick), falling back to
	// ComputePillarDelegations only in standalone test backends without Consensus.
	weights := make(map[string]common.Uint256)
	if b.Consensus != nil {
		if wMap, wErr := b.Consensus.GetPillarWeights(ms); wErr == nil && wMap != nil {
			weights = wMap
		}
	} else if dels, dErr := ms.ComputePillarDelegations(); dErr == nil {
		for _, d := range dels {
			weights[d.Name] = d.Weight
		}
	}

	// Current epoch participation stats when Consensus provider is attached.
	prodStats := make(map[string]rpcPillarStats)
	if b.Consensus != nil && vctx.FrontierMomentum() != nil {
		et := election.NewTickerFromParams(b.params())
		curEpoch := et.ToEpochClamped(vctx.FrontierMomentum().TimestampUnix)
		if es, eErr := b.Consensus.EpochStats(ms, curEpoch); eErr == nil && es != nil {
			for name, ps := range es.Pillars {
				if ps != nil {
					prodStats[name] = rpcPillarStats{
						ProducedMomentums: uint64(ps.ProducedBlockNum),
						ExpectedMomentums: uint64(ps.ExpectedBlockNum),
					}
				}
			}
		}
	}

	it, err := vctx.NewStorageIter([]byte{pillar.PrefixPillarInfo})
	if err != nil {
		return nil, err
	}
	defer it.Close()

	var raw []*pillar.PillarInfo
	for it.First(); it.Valid(); it.Next() {
		var pi pillar.PillarInfo
		if err := pillar.ABI().UnpackVariable(&pi, "pillarInfo", it.Value()); err != nil {
			continue
		}
		if pi.IsActive() {
			raw = append(raw, &pi)
		}
	}
	if err := it.Error(); err != nil {
		return nil, err
	}

	slices.SortFunc(raw, func(a, b *pillar.PillarInfo) int {
		wa := weights[a.Name]
		wb := weights[b.Name]
		if cmp := wb.Cmp(wa); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Name, b.Name)
	})

	out := make([]rpcPillarInfo, 0, len(raw))
	for idx, pi := range raw {
		isRev, cd := computeRevokeWindow(pi.RegistrationTime, nowUnix, cfg.PillarEpochLockTimeSec, cfg.PillarRevokeThresholdSec)
		out = append(out, rpcPillarInfo{
			Name:                         pi.Name,
			Rank:                         idx,
			Type:                         pi.PillarType,
			OwnerAddress:                 pi.StakeAddress.String(),
			ProducerAddress:              pi.BlockProducingAddress.String(),
			WithdrawAddress:              pi.RewardWithdrawAddress.String(),
			IsRevocable:                  isRev,
			RevokeCooldown:               cd,
			RevokeTimestamp:              pi.RevokeTime,
			GiveMomentumRewardPercentage: pi.GiveBlockRewardPercentage,
			GiveDelegateRewardPercentage: pi.GiveDelegateRewardPercentage,
			CurrentStats:                 prodStats[pi.Name],
			Weight:                       AmountJSON(weights[pi.Name]),
		})
	}
	return out, nil
}

// pillarEpochHistoryPage serves one page of embedded.pillar.getPillarEpochHistory
// with go-zenon's PillarApi.GetPillarEpochHistory semantics:
//
//   - Count is the number of epochs the pillar contract has processed
//     (lastEpochUpdate.LastEpoch + 1, so 0 before the first epoch), not the
//     number of records stored for name. It is computed as in go-zenon, so it
//     wraps to math.MinInt64 for a LastEpoch of math.MaxInt64.
//   - The page starts at epoch LastEpoch - pageIndex*pageSize and returns one
//     entry per epoch, newest first, stopping after pageSize entries or after
//     epoch 0. The product is computed in int64, as go-zenon dev does;
//     go-zenon master's uint32 product wraps for a large pageIndex and returns
//     the newest epochs instead of an empty page.
//   - An epoch with no record for name yields an entry with zero percentages,
//     zero block counts and weight "0".
//
// A missing lastEpochUpdate reads as LastEpoch -1 and gives count 0 and an
// empty page. The pillar contract never stores any other negative LastEpoch.
// A malformed negative marker gives count LastEpoch + 1 and an empty page,
// with no epoch reads. go-zenon returns the same for every negative marker
// except one below math.MinInt64 + pageIndex*pageSize, where its int64
// subtraction wraps and it walks zero-filled epochs near math.MaxInt64.
//
// go-zenon scans every record of each epoch and keeps the one whose name
// matches. Here each epoch is a single point lookup of
// [0x05] || le_u64(epoch) || name, which returns the same record as long as
// the chain state is well formed. The two differ only on corrupt state:
// go-zenon unpacks every pillar's record in the epoch and fails if any of
// them is corrupt, while this lookup reads and unpacks only name's record.
// A request therefore costs one lastEpochUpdate read plus at most pageSize
// exact-key reads, however many pillars and epochs are stored. The caller
// checks ctx before acquiring the view; ctx is checked again before every
// epoch read so that a canceled or timed-out request stops early.
func pillarEpochHistoryPage(ctx context.Context, vctx abi_common.VmContext, name string, pageIndex, pageSize uint32) (rpcPillarEpochHistoryList, error) {
	le, err := abi_common.GetLastEpochUpdate(vctx)
	if err != nil {
		return rpcPillarEpochHistoryList{}, err
	}
	epoch := int64(-1)
	if le.LastEpoch >= 0 {
		// pageIndex*pageSize is at most (2^32-1)*1024 < 2^42, so this cannot
		// overflow for a non-negative LastEpoch.
		epoch = le.LastEpoch - int64(pageIndex)*int64(pageSize)
	}
	// Entries on this page: min(pageSize, epoch+1), written so that epoch+1
	// cannot overflow when epoch is math.MaxInt64.
	n := 0
	if epoch >= 0 {
		n = int(pageSize)
		if epoch < int64(pageSize) {
			n = int(epoch) + 1
		}
	}
	out := rpcPillarEpochHistoryList{
		Count: le.LastEpoch + 1,
		List:  make([]rpcPillarEpochHistory, 0, n),
	}
	// epoch only decreases and the loop stops once it is negative, so epoch--
	// never wraps and epoch 0 is the last one read.
	for remaining := pageSize; remaining > 0 && epoch >= 0; remaining-- {
		if ctx != nil && ctx.Err() != nil {
			return rpcPillarEpochHistoryList{}, ctx.Err()
		}
		e := uint64(epoch)
		entry := rpcPillarEpochHistory{
			Name:   name,
			Epoch:  e,
			Weight: AmountJSON(common.ZeroUint256()),
		}
		h, err := pillar.GetPillarEpochHistory(vctx, e, name)
		switch {
		case err == nil:
			entry.GiveBlockRewardPercentage = h.GiveBlockRewardPercentage
			entry.GiveDelegateRewardPercentage = h.GiveDelegateRewardPercentage
			entry.ProducedBlockNum = h.ProducedBlockNum
			entry.ExpectedBlockNum = h.ExpectedBlockNum
			entry.Weight = AmountJSON(h.Weight)
		case errors.Is(err, vmerr.ErrDataNonExistent):
			// No record for name in this epoch: keep the zero entry.
		default:
			return rpcPillarEpochHistoryList{}, err
		}
		out.List = append(out.List, entry)
		epoch--
	}
	return out, nil
}

type pillarAPI struct {
	b         *Backend
	rankCache *pillarRankingCache
}

func registerEmbeddedPillarAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.pillar")
	api := &pillarAPI{b: b, rankCache: newPillarRankingCache()}
	d.RegisterMethod("embedded.pillar.getDepositedQsr", api.getDepositedQsr)
	d.RegisterMethod("embedded.pillar.getUncollectedReward", api.getUncollectedReward)
	d.RegisterMethod("embedded.pillar.getFrontierRewardByPage", api.getFrontierRewardByPage)
	d.RegisterMethod("embedded.pillar.getQsrRegistrationCost", api.getQsrRegistrationCost)
	d.RegisterMethod("embedded.pillar.getAll", api.getAll)
	d.RegisterMethod("embedded.pillar.getByOwner", api.getByOwner)
	d.RegisterMethod("embedded.pillar.getByName", api.getByName)
	d.RegisterMethod("embedded.pillar.checkNameAvailability", api.checkNameAvailability)
	d.RegisterMethod("embedded.pillar.getDelegatedPillar", api.getDelegatedPillar)
	d.RegisterMethod("embedded.pillar.getPillarEpochHistory", api.getPillarEpochHistory)
	d.RegisterMethod("embedded.pillar.getPillarsHistoryByEpoch", api.getPillarsHistoryByEpoch)
}

func (api *pillarAPI) getDepositedQsr(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	return queryDepositedQsr(api.b, types.PillarContract, addr)
}

func (api *pillarAPI) getUncollectedReward(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	return queryUncollectedReward(api.b, types.PillarContract, addr)
}

func (api *pillarAPI) getFrontierRewardByPage(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 3, 3)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	pIdx, pSize, err := decodePageParams(params, 1, MaxPageSize)
	if err != nil {
		return nil, err
	}
	return queryRewardHistoryByPage(ctx, api.b, types.PillarContract, addr, pIdx, pSize)
}

func (api *pillarAPI) getQsrRegistrationCost(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.PillarContract)
	if err != nil {
		return nil, err
	}
	cost, err := pillar.GetPillarQsrCost(vctx, api.b.params())
	if err != nil {
		return nil, err
	}
	return AmountJSON(cost), nil
}

func (api *pillarAPI) getAll(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 2, 2)
	if err != nil {
		return nil, err
	}
	pIdx, pSize, err := decodePageParams(params, 0, MaxPageSize)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	all, err := api.rankCache.get(api.b, ms)
	if err != nil {
		return nil, err
	}
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcPillarInfoList{
		Count: uint32(len(all)),
		List:  page,
	}, nil
}

func (api *pillarAPI) getByOwner(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	owner, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	all, err := api.rankCache.get(api.b, ms)
	if err != nil {
		return nil, err
	}
	ownerStr := owner.String()
	out := make([]rpcPillarInfo, 0)
	for _, p := range all {
		if p.OwnerAddress == ownerStr {
			out = append(out, p)
		}
	}
	return out, nil
}

func (api *pillarAPI) getByName(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	name, err := decodeArg[string](params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	all, err := api.rankCache.get(api.b, ms)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].Name == name {
			cp := all[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (api *pillarAPI) checkNameAvailability(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	name, err := decodeArg[string](params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.PillarContract)
	if err != nil {
		return nil, err
	}
	existing, err := pillar.GetPillarInfo(vctx, name)
	if errors.Is(err, vmerr.ErrDataNonExistent) {
		return true, nil
	}
	if err != nil {
		return nil, err
	}
	return existing == nil, nil
}

func (api *pillarAPI) getDelegatedPillar(_ context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.PillarContract)
	if err != nil {
		return nil, err
	}
	name, err := pillar.GetDelegationInfo(vctx, addr)
	if errors.Is(err, vmerr.ErrDataNonExistent) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if name == "" {
		return nil, nil
	}
	status := uint8(2)
	if pi, err := pillar.GetPillarInfo(vctx, name); err == nil && pi != nil && pi.IsActive() {
		status = 1
	}
	bal, err := ms.GetZnnBalance(addr)
	if err != nil {
		return nil, err
	}
	return &rpcDelegatedPillar{
		Name:   name,
		Status: status,
		Weight: AmountJSON(bal),
	}, nil
}

func (api *pillarAPI) getPillarEpochHistory(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 3, 3)
	if err != nil {
		return nil, err
	}
	name, err := decodeArg[string](params, 0)
	if err != nil {
		return nil, err
	}
	// go-zenon dev checks pageSize before the name length, so a request
	// that breaks both bounds reports the pageSize error.
	pIdx, pSize, err := decodePageParams(params, 1, MaxPageSize)
	if err != nil {
		return nil, err
	}
	if len(name) > MaxPillarNameLen {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "pillar name exceeds 40 bytes"}
	}
	// A request canceled before it starts fails without acquiring the
	// view, even when the page would be empty (pageSize 0, a page past
	// epoch 0 or no lastEpochUpdate) and the walk would never run.
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.PillarContract)
	if err != nil {
		return nil, err
	}
	return pillarEpochHistoryPage(ctx, vctx, name, pIdx, pSize)
}

// getPillarsHistoryByEpoch scans every pillar's record for the epoch, so
// ctx is checked before the view is acquired and before each record.
func (api *pillarAPI) getPillarsHistoryByEpoch(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 3, 3)
	if err != nil {
		return nil, err
	}
	epoch, err := decodeArg[uint64](params, 0)
	if err != nil {
		return nil, err
	}
	pIdx, pSize, err := decodePageParams(params, 1, MaxPageSize)
	if err != nil {
		return nil, err
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.PillarContract)
	if err != nil {
		return nil, err
	}

	var prefix [1 + 8]byte
	prefix[0] = pillar.PrefixPillarEpochHistory
	binary.LittleEndian.PutUint64(prefix[1:9], epoch)

	it, err := vctx.NewStorageIter(prefix[:])
	if err != nil {
		return nil, err
	}
	defer it.Close()

	var all []rpcPillarEpochHistory
	for it.First(); it.Valid(); it.Next() {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		key := it.Key()
		subIdx := findSubkeyPrefixBytes(key, prefix[:])
		if subIdx < 0 {
			continue
		}
		entryName := string(key[subIdx+len(prefix):])
		var h pillar.PillarEpochHistory
		if err := pillar.ABI().UnpackVariable(&h, "pillarEpochHistory", it.Value()); err != nil {
			continue
		}
		all = append(all, rpcPillarEpochHistory{
			Name:                         entryName,
			Epoch:                        epoch,
			GiveBlockRewardPercentage:    h.GiveBlockRewardPercentage,
			GiveDelegateRewardPercentage: h.GiveDelegateRewardPercentage,
			ProducedBlockNum:             h.ProducedBlockNum,
			ExpectedBlockNum:             h.ExpectedBlockNum,
			Weight:                       AmountJSON(h.Weight),
		})
	}
	if err := it.Error(); err != nil {
		return nil, err
	}
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcPillarEpochHistoryList{
		Count: int64(len(all)),
		List:  page,
	}, nil
}

// -----------------------------------------------------------------------------
// Storage iterator key-prefix helpers
// -----------------------------------------------------------------------------

// findSubkeyPrefixOffset returns the starting index of the contract storage
// subkey (after [0x03]||addr[20]||[0x04] = 22 bytes, or after [0x04] = 1 byte)
// verifying the first subkey byte matches tag and remaining length >= minLen.
func findSubkeyPrefixOffset(fullKey []byte, tag byte, minLen int) int {
	const fullHdr = 1 + types.AddressSize + 1 // [0x03]||addr[20]||[0x04]
	if len(fullKey) >= fullHdr+minLen &&
		fullKey[0] == chain.PrefixMomentumAccountStore &&
		fullKey[1+types.AddressSize] == chain.PrefixAccountContractStorage &&
		fullKey[fullHdr] == tag {
		return fullHdr
	}
	if len(fullKey) >= 1+minLen &&
		fullKey[0] == chain.PrefixAccountContractStorage &&
		fullKey[1] == tag {
		return 1
	}
	if len(fullKey) >= minLen && fullKey[0] == tag {
		return 0
	}
	return -1
}

func findSubkeyPrefixBytes(fullKey []byte, prefix []byte) int {
	if len(prefix) == 0 {
		return 0
	}
	off := findSubkeyPrefixOffset(fullKey, prefix[0], len(prefix))
	if off < 0 || off+len(prefix) > len(fullKey) {
		return -1
	}
	for i := range prefix {
		if fullKey[off+i] != prefix[i] {
			return -1
		}
	}
	return off
}
