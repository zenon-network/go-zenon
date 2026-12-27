package points

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Consensus DB key prefixes for persisted period and epoch ConsensusPointProto
// records (spec/03 §4.2).
const (
	PrefixPeriodPoint byte = 0x00 // [0x00] || be_u64(periodTick)
	PrefixEpochPoint  byte = 0x01 // [0x01] || be_u64(epoch)
)

// Points sentinel errors.
var (
	ErrNilPointStorage            = errors.New("points: nil storage engine")
	ErrNilElectionStore           = errors.New("points: nil election store")
	ErrNilMomentumStore           = errors.New("points: nil momentum store")
	ErrCorruptConsensusPoint      = errors.New("points: corrupt consensus point encoding")
	ErrPointHashChainBroken       = errors.New("points: hash chain discontinuity in compound point")
	ErrPointWeightOverflow        = errors.New("points: weight uint256 overflow")
	ErrHistoricalStoreUnavailable = errors.New("points: historical momentum store resolver required for proof block before frontier")
)

// DelegationResolver computes canonical PillarDelegations at a MomentumStore.
// Implemented natively by *chain.DelegationIndex; falls back to
// chain.ComputePillarDelegationsFullScan when nil.
type DelegationResolver interface {
	ComputePillarDelegations(ms *chain.MomentumStore) ([]types.PillarDelegation, error)
}

// HistoricalStoreResolver reconstructs a read-only MomentumStore snapshot at an
// earlier canonical ancestor (Hash, Height). Implemented natively by *chain.MomentumPool.
type HistoricalStoreResolver interface {
	GetMomentumStoreAt(hh types.HashHeight) (*chain.MomentumStore, func(), error)
}

// HistoricalStepperProvider is an optional extension of HistoricalStoreResolver
// (implemented natively by *chain.MomentumPool) that opens a reusable O(Delta H)
// backward historical store stepper over a pinned MVCC FrontierView.
type HistoricalStepperProvider interface {
	OpenHistoricalStepper(ms *chain.MomentumStore) (*chain.HistoricalStepper, error)
}

// PeriodPointKey returns the canonical 9-byte DB key [0x00] || be_u64(tick).
func PeriodPointKey(tick uint64) [9]byte {
	var key [9]byte
	key[0] = PrefixPeriodPoint
	binary.BigEndian.PutUint64(key[1:9], tick)
	return key
}

// EpochPointKey returns the canonical 9-byte DB key [0x01] || be_u64(epoch).
func EpochPointKey(epoch uint64) [9]byte {
	var key [9]byte
	key[0] = PrefixEpochPoint
	binary.BigEndian.PutUint64(key[1:9], epoch)
	return key
}

// LeftAppend merges an earlier contiguous ConsensusPoint prev onto the left side
// of a later ConsensusPoint acc (backwards accumulation along the momentum hash
// chain: [prev.PrevHash -> prev.EndHash] + [acc.PrevHash -> acc.EndHash],
// spec/04 §2.4, spec/09 §3.4).
//
// Nil behaves as the identity element. When both are non-nil, enforces strict
// hash-chain contiguity prev.EndHash == acc.PrevHash, returning
// ErrPointHashChainBroken on mismatch. Neither input is mutated.
func LeftAppend(acc *ConsensusPoint, prev *ConsensusPoint) (*ConsensusPoint, error) {
	if prev == nil {
		return acc.Clone(), nil
	}
	if acc == nil {
		return prev.Clone(), nil
	}
	if prev.EndHash != acc.PrevHash {
		return nil, fmt.Errorf("%w: prev.EndHash=%s != acc.PrevHash=%s",
			ErrPointHashChainBroken, prev.EndHash, acc.PrevHash)
	}

	totalWeight, overflow := acc.TotalWeight.Add(prev.TotalWeight)
	if overflow {
		return nil, ErrPointWeightOverflow
	}

	out := &ConsensusPoint{
		PrevHash:    prev.PrevHash,
		EndHash:     acc.EndHash,
		TotalWeight: totalWeight,
		Content:     make(map[string]*ProducerDetail, len(acc.Content)+len(prev.Content)),
	}
	for name, det := range acc.Content {
		if det != nil {
			out.Content[name] = det.Clone()
		}
	}
	for name, det := range prev.Content {
		if det == nil {
			continue
		}
		existing, ok := out.Content[name]
		if !ok {
			out.Content[name] = det.Clone()
			continue
		}
		sumW, ov := existing.Weight.Add(det.Weight)
		if ov {
			return nil, fmt.Errorf("%w: pillar %q", ErrPointWeightOverflow, name)
		}
		existing.FactualNum += det.FactualNum
		existing.ExpectedNum += det.ExpectedNum
		existing.Weight = sumW
	}
	return out, nil
}

// PointStore computes, caches, and persists period points ([0x00]||be_u64(tick))
// and compound epoch points ([0x01]||be_u64(epoch)) backed by two unboxed
// 2,016-entry LruCaches (OWNERSHIP.tsv line 17).
//
// Unfinished period and epoch points are NEVER persisted to DB or cached in LRU.
// Finished points whose stored EndHash diverges from the canonical endBlock after
// a chain reorganization are transparently recomputed and overwritten.
//
// Lock rank: L5 (consensusMu). Safe for concurrent use.
type PointStore struct {
	mu          sync.RWMutex
	db          storage.KVEngine
	elections   *election.ElectionStore
	ticker      election.Ticker
	delegations DelegationResolver
	histStores  HistoricalStoreResolver
	periodCache *election.LruCache[uint64, *ConsensusPoint]
	epochCache  *election.LruCache[uint64, *ConsensusPoint]
}

// NewPointStore constructs a PointStore over db and elections.
// delegations may be nil (falling back to chain.ComputePillarDelegationsFullScan);
// histStores may be nil (evaluating proof-block state directly on caller's ms);
// cacheCap <= 0 defaults to election.DefaultLRUCap (2016) for each LRU.
func NewPointStore(
	db storage.KVEngine,
	elections *election.ElectionStore,
	ticker election.Ticker,
	delegations DelegationResolver,
	histStores HistoricalStoreResolver,
	cacheCap int,
) (*PointStore, error) {
	if db == nil {
		return nil, ErrNilPointStorage
	}
	if elections == nil {
		return nil, ErrNilElectionStore
	}
	return &PointStore{
		db:          db,
		elections:   elections,
		ticker:      ticker,
		delegations: delegations,
		histStores:  histStores,
		periodCache: election.NewLruCache[uint64, *ConsensusPoint](cacheCap),
		epochCache:  election.NewLruCache[uint64, *ConsensusPoint](cacheCap),
	}, nil
}

// Ticker returns the consensus schedule configured on s.
func (s *PointStore) Ticker() election.Ticker {
	return s.ticker
}

// PeriodCacheLen returns the number of finished period points currently cached in RAM.
func (s *PointStore) PeriodCacheLen() int {
	return s.periodCache.Len()
}

// EpochCacheLen returns the number of finished epoch points currently cached in RAM.
func (s *PointStore) EpochCacheLen() int {
	return s.epochCache.Len()
}

// ClearCaches empties both RAM LRU caches without modifying persisted DB records.
func (s *PointStore) ClearCaches() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.periodCache.Clear()
	s.epochCache.Clear()
}

// ResolveElection resolves the deterministic ElectionData and proof momentum for
// tick against ms, serving cached/persisted [0x0a] records on hit and computing
// & persisting via SelectProducers on miss.
// Returns (nil, nil, nil) if no canonical momentum exists strictly before GenProofTime(tick).
func (s *PointStore) ResolveElection(ms *chain.MomentumStore, tick uint64) (*election.ElectionData, *nom.Momentum, error) {
	if ms == nil {
		return nil, nil, ErrNilMomentumStore
	}
	return s.resolveElectionWithStepper(ms, nil, tick, nil)
}

func (s *PointStore) resolveElectionWithStepper(
	ms *chain.MomentumStore,
	frontier *nom.Momentum,
	tick uint64,
	stepper **chain.HistoricalStepper,
) (*election.ElectionData, *nom.Momentum, error) {
	proofTime := s.ticker.GenProofTime(tick)
	var proofBlock *nom.Momentum
	var err error
	if frontier != nil && frontier.TimestampUnix < proofTime {
		proofBlock = frontier
	} else {
		proofBlock, err = ms.GetMomentumBeforeTime(proofTime)
		if err != nil || proofBlock == nil {
			return nil, nil, err
		}
	}

	if cached, found, err := s.elections.Get(proofBlock.Hash); err != nil {
		return nil, nil, err
	} else if found {
		return cached, proofBlock, nil
	}

	dels, err := s.delegationsAtWithStepper(ms, frontier, proofBlock, stepper)
	if err != nil {
		return nil, nil, err
	}
	prods, sorted, err := election.SelectProducers(dels, proofBlock.Height, s.ticker.NodeCount, s.ticker.RandCount)
	if err != nil {
		return nil, nil, err
	}
	ed := &election.ElectionData{
		Producers:   prods,
		Delegations: sorted,
	}
	if err := s.elections.Put(proofBlock.Hash, ed); err != nil {
		return nil, nil, err
	}
	return ed, proofBlock, nil
}

func (s *PointStore) delegationsAtWithStepper(
	ms *chain.MomentumStore,
	frontier *nom.Momentum,
	proofBlock *nom.Momentum,
	stepper **chain.HistoricalStepper,
) ([]types.PillarDelegation, error) {
	proofHH := proofBlock.Identifier()
	var msHH types.HashHeight
	if frontier != nil {
		msHH = frontier.Identifier()
	} else {
		var err error
		msHH, err = ms.Identifier()
		if err != nil {
			return nil, err
		}
	}
	if proofHH != msHH && s.histStores == nil && !ms.HasStoreLoader() {
		return nil, fmt.Errorf("%w: proof height %d != frontier height %d",
			ErrHistoricalStoreUnavailable, proofHH.Height, msHH.Height)
	}

	// Fast O(P) RAM path: check DelegationIndex snapshot window first before
	// opening or reconstructing any historical store.
	if s.delegations == nil {
		if idx := ms.DelegationIndex(); idx != nil && ms.ReadOnly() {
			if dels, matched := idx.DelegationsForFrontier(proofHH); matched {
				return dels, nil
			}
		}
	} else if idx, ok := s.delegations.(*chain.DelegationIndex); ok && idx != nil {
		if dels, matched := idx.DelegationsForFrontier(proofHH); matched {
			return dels, nil
		}
	}

	target := ms
	var release func()
	if proofHH != msHH {
		loadedViaStepper := false
		if stepper != nil {
			if prov, ok := s.histStores.(HistoricalStepperProvider); ok {
				if *stepper == nil {
					var st *chain.HistoricalStepper
					var stErr error
					if ms.HasStoreLoader() {
						// Use committed FrontierView stepper for canonical heights <= committedH.
						st, stErr = prov.OpenHistoricalStepper(nil)
					} else {
						st, stErr = prov.OpenHistoricalStepper(ms)
					}
					if stErr != nil {
						return nil, stErr
					}
					*stepper = st
				}
				if *stepper != nil && !(*stepper).UseLoader() && proofHH.Height <= (*stepper).ViewIdentifier().Height {
					canon, cErr := (*stepper).IsCanonical(proofHH)
					if cErr != nil {
						return nil, cErr
					}
					if canon {
						histMS, sErr := (*stepper).StepTo(proofHH)
						if sErr != nil {
							return nil, sErr
						}
						target = histMS
						loadedViaStepper = true
					}
				}
			}
		}
		if !loadedViaStepper {
			if histMS, rel, ok, err := ms.LoadStoreAt(proofHH); ok {
				if err != nil {
					if rel != nil {
						rel()
					}
					return nil, err
				}
				target = histMS
				release = rel
			} else {
				if s.histStores == nil {
					return nil, fmt.Errorf("%w: proof height %d != frontier height %d",
						ErrHistoricalStoreUnavailable, proofHH.Height, msHH.Height)
				}
				histMS, rel, err := s.histStores.GetMomentumStoreAt(proofHH)
				if err != nil {
					return nil, err
				}
				target = histMS
				release = rel
			}
		}
	}
	if release != nil {
		defer release()
	}
	if s.delegations != nil {
		return s.delegations.ComputePillarDelegations(target)
	}
	return target.ComputePillarDelegations()
}

// GetPeriodPoint computes or loads the ConsensusPoint for 300s period tick (spec/04 §2.4).
// Returns (nil, nil) if the tick has not started at ms's frontier yet
// (frontier == nil || frontier.TimestampUnix < TickStart(tick)) or if no
// canonical momentum exists strictly before TickEnd(tick).
//
// Caching discipline:
//   - Only served from or persisted to LRU/DB when finished (frontier.TimestampUnix >= TickEnd(tick))
//     AND EndHash matches the current canonical endBlock.Hash.
//   - Unfinished ticks are computed fresh and never written to DB or LRU.
//   - Reorged finished ticks whose stored EndHash != endBlock.Hash are recomputed and overwritten.
func (s *PointStore) GetPeriodPoint(ms *chain.MomentumStore, tick uint64) (*ConsensusPoint, error) {
	if ms == nil {
		return nil, ErrNilMomentumStore
	}
	frontier, err := ms.Frontier()
	if err != nil || frontier == nil {
		return nil, err
	}
	return s.getPeriodPointWithFrontier(ms, frontier, tick, nil)
}

func (s *PointStore) getPeriodPointWithFrontier(
	ms *chain.MomentumStore,
	frontier *nom.Momentum,
	tick uint64,
	stepper **chain.HistoricalStepper,
) (*ConsensusPoint, error) {
	tickStart := s.ticker.TickStart(tick)
	tickEnd := s.ticker.TickEnd(tick)

	if frontier.TimestampUnix < tickStart {
		// Tick has not started at ms's frontier; never fabricate future period points.
		return nil, nil
	}

	var endBlock *nom.Momentum
	var err error
	finished := frontier.TimestampUnix >= tickEnd
	if !finished {
		endBlock = frontier
	} else {
		endBlock, err = ms.GetMomentumBeforeTime(tickEnd)
		if err != nil || endBlock == nil {
			return nil, err
		}
	}

	if finished {
		if cached, ok, err := s.loadPeriodPoint(tick, endBlock.Hash); err != nil {
			return nil, err
		} else if ok {
			return cached, nil
		}
	}

	ed, proofBlock, err := s.resolveElectionWithStepper(ms, frontier, tick, stepper)
	if err != nil {
		return nil, err
	}
	if proofBlock == nil || ed == nil {
		return nil, nil
	}

	addrToName := make(map[types.Address]string, len(ed.Delegations))
	content := make(map[string]*ProducerDetail, len(ed.Delegations))
	var totalWeight common.Uint256
	for _, d := range ed.Delegations {
		addrToName[d.Producing] = d.Name
		content[d.Name] = &ProducerDetail{
			Name:   d.Name,
			Weight: d.Weight,
		}
		totalWeight, _ = totalWeight.Add(d.Weight)
	}

	for _, prodAddr := range ed.Producers {
		if name, ok := addrToName[prodAddr]; ok {
			content[name].ExpectedNum++
		}
	}

	// Collect all canonical momentums with height > 1 in [tickStart, tickEnd)
	// walking backwards from endBlock (P3-03: genesis height 1 is excluded so
	// tick 0's PrevHash anchors to genesisHash rather than ZeroHash).
	var revBlocks []*nom.Momentum
	cur := endBlock
	for cur != nil && cur.Height > 1 && cur.TimestampUnix >= tickStart {
		revBlocks = append(revBlocks, cur)
		cur, err = ms.ByHeight(cur.Height - 1)
		if err != nil {
			return nil, err
		}
	}

	prevHash := endBlock.Hash
	endHash := endBlock.Hash
	if len(revBlocks) > 0 {
		first := revBlocks[len(revBlocks)-1]
		last := revBlocks[0]
		prevHash = first.PreviousHash
		endHash = last.Hash
		for _, m := range revBlocks {
			if len(m.PublicKey) == 32 {
				prodAddr := types.PubKeyToAddress(m.PublicKey)
				if name, ok := addrToName[prodAddr]; ok {
					content[name].FactualNum++
				}
			}
		}
	}

	pt := &ConsensusPoint{
		PrevHash:    prevHash,
		EndHash:     endHash,
		TotalWeight: totalWeight,
		Content:     content,
	}

	if finished {
		if err := s.storePeriodPoint(tick, pt); err != nil {
			return nil, err
		}
	}
	return pt, nil
}

// GetCompoundPoint computes or loads the compound epoch ConsensusPoint by
// backwards LeftAppend across epoch's ticks [startTick, endTick) (288 ticks on
// Alphanet, spec/04 §2.4).
//
//   - Skips nil tail period points while numPresent == 0.
//   - Enforces strict hash-chain contiguity via LeftAppend (ErrPointHashChainBroken).
//   - Averages each pillar's accumulated Weight via truncated division (TruncDiv)
//     by uint64(numPresent) (NEVER hardcoded 288) and recomputes TotalWeight = sum(Weight).
//   - Serves from and persists to DB/LRU ([0x01]||be_u64(epoch)) ONLY when finished
//     AND EndHash matches the canonical epoch endBlock.Hash.
func (s *PointStore) GetCompoundPoint(ms *chain.MomentumStore, epoch uint64) (*ConsensusPoint, error) {
	if ms == nil {
		return nil, ErrNilMomentumStore
	}
	startTick, endTick := s.ticker.EpochToTicks(epoch)
	if endTick <= startTick {
		return nil, nil
	}
	epochStartTs := s.ticker.TickStart(startTick)
	epochEndTs := s.ticker.TickStart(endTick)

	frontier, err := ms.Frontier()
	if err != nil || frontier == nil {
		return nil, err
	}
	if frontier.TimestampUnix < epochStartTs {
		// Epoch has not started at ms's frontier yet; never fabricate future epochs.
		return nil, nil
	}

	var endBlock *nom.Momentum
	finished := frontier.TimestampUnix >= epochEndTs
	if !finished {
		endBlock = frontier
	} else {
		endBlock, err = ms.GetMomentumBeforeTime(epochEndTs)
		if err != nil || endBlock == nil {
			return nil, err
		}
	}

	if finished {
		if cached, ok, err := s.loadEpochPoint(epoch, endBlock.Hash); err != nil {
			return nil, err
		} else if ok {
			return cached, nil
		}
	}

	var stepper *chain.HistoricalStepper
	defer func() {
		if stepper != nil {
			stepper.Close()
		}
	}()

	var result *ConsensusPoint
	var numPresent uint64
	weightSums := make(map[string]*big.Int)
	for offset := endTick - startTick; offset > 0; offset-- {
		tick := startTick + offset - 1
		if frontier.TimestampUnix < s.ticker.TickStart(tick) {
			if numPresent == 0 {
				continue
			}
			break
		}
		p, err := s.getPeriodPointWithFrontier(ms, frontier, tick, &stepper)
		if err != nil {
			return nil, err
		}
		if p == nil {
			if numPresent == 0 {
				continue
			}
			break
		}
		numPresent++
		pZero := &ConsensusPoint{
			PrevHash: p.PrevHash,
			EndHash:  p.EndHash,
			Content:  make(map[string]*ProducerDetail, len(p.Content)),
		}
		for name, det := range p.Content {
			if det == nil {
				continue
			}
			pZero.Content[name] = &ProducerDetail{
				Name:        det.Name,
				FactualNum:  det.FactualNum,
				ExpectedNum: det.ExpectedNum,
			}
			sum := weightSums[name]
			if sum == nil {
				sum = new(big.Int)
				weightSums[name] = sum
			}
			sum.Add(sum, det.Weight.ToBigInt())
		}
		result, err = LeftAppend(result, pZero)
		if err != nil {
			return nil, err
		}
	}
	if result == nil || numPresent == 0 {
		return nil, nil
	}

	divisor := common.FromUint64(numPresent)
	divBig := divisor.ToBigInt()
	var totalWeight common.Uint256
	for name, det := range result.Content {
		if det == nil {
			continue
		}
		var avg common.Uint256
		if sum := weightSums[name]; sum != nil && sum.Sign() > 0 {
			avgBig := new(big.Int).Quo(sum, divBig)
			var cErr error
			avg, cErr = common.FromBigInt(avgBig)
			if cErr != nil {
				return nil, fmt.Errorf("%w: epoch %d pillar %q", ErrPointWeightOverflow, epoch, name)
			}
		}
		det.Weight = avg
		totalWeight, _ = totalWeight.Add(avg)
	}
	result.TotalWeight = totalWeight

	if finished {
		if err := s.storeEpochPoint(epoch, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (s *PointStore) loadPeriodPoint(tick uint64, wantEndHash types.Hash) (*ConsensusPoint, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if cached, ok := s.periodCache.Get(tick); ok {
		if cached.EndHash == wantEndHash {
			return cached.Clone(), true, nil
		}
		return nil, false, nil
	}

	key := PeriodPointKey(tick)
	raw, closer, err := s.db.Get(key[:])
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	pt, decErr := DecodeConsensusPointProto(raw)
	closeErr := closer.Close()
	if decErr != nil {
		return nil, false, decErr
	}
	if closeErr != nil {
		return nil, false, closeErr
	}
	if pt.EndHash != wantEndHash {
		return nil, false, nil
	}
	s.periodCache.Put(tick, pt.Clone())
	return pt, true, nil
}

func (s *PointStore) storePeriodPoint(tick uint64, pt *ConsensusPoint) error {
	raw := EncodeConsensusPointProto(pt)
	key := PeriodPointKey(tick)

	s.mu.Lock()
	defer s.mu.Unlock()

	batch := s.db.NewBatch()
	defer batch.Close()
	if err := batch.Set(key[:], raw); err != nil {
		return err
	}
	if err := batch.Commit(false); err != nil {
		return err
	}
	s.periodCache.Put(tick, pt.Clone())
	return nil
}

func (s *PointStore) loadEpochPoint(epoch uint64, wantEndHash types.Hash) (*ConsensusPoint, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if cached, ok := s.epochCache.Get(epoch); ok {
		if cached.EndHash == wantEndHash {
			return cached.Clone(), true, nil
		}
		return nil, false, nil
	}

	key := EpochPointKey(epoch)
	raw, closer, err := s.db.Get(key[:])
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	pt, decErr := DecodeConsensusPointProto(raw)
	closeErr := closer.Close()
	if decErr != nil {
		return nil, false, decErr
	}
	if closeErr != nil {
		return nil, false, closeErr
	}
	if pt.EndHash != wantEndHash {
		return nil, false, nil
	}
	s.epochCache.Put(epoch, pt.Clone())
	return pt, true, nil
}

func (s *PointStore) storeEpochPoint(epoch uint64, pt *ConsensusPoint) error {
	raw := EncodeConsensusPointProto(pt)
	key := EpochPointKey(epoch)

	s.mu.Lock()
	defer s.mu.Unlock()

	batch := s.db.NewBatch()
	defer batch.Close()
	if err := batch.Set(key[:], raw); err != nil {
		return err
	}
	if err := batch.Commit(false); err != nil {
		return err
	}
	s.epochCache.Put(epoch, pt.Clone())
	return nil
}
