package election

import (
	"errors"
	"fmt"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/codec/proto"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/gorand"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// PrefixElectionResult is the consensus DB key prefix for persisted
// ElectionDataProto records ([0x0a] || proofHash[32], spec/03 §4.2).
const PrefixElectionResult byte = 0x0a

// Election sentinel errors.
var (
	ErrNoActivePillars       = errors.New("election: no active pillars")
	ErrInvalidElectionParams = errors.New("election: invalid nodeCount or randCount")
	ErrCorruptElectionData   = errors.New("election: corrupt election data encoding")
	ErrNilStorage            = errors.New("election: nil storage engine")
	ErrNilElectionData       = errors.New("election: nil election data")
)

// ElectionData holds the deterministic producer schedule and sorted pillar
// delegations snapshotted for a proof momentum (spec/03 §3.1.4, spec/04 §2.4).
type ElectionData struct {
	Producers   []types.Address
	Delegations []types.PillarDelegation
}

// Clone returns a deep copy of e so callers cannot mutate cached slices.
func (e *ElectionData) Clone() *ElectionData {
	if e == nil {
		return nil
	}
	out := &ElectionData{}
	if len(e.Producers) > 0 {
		out.Producers = make([]types.Address, len(e.Producers))
		copy(out.Producers, e.Producers)
	}
	if len(e.Delegations) > 0 {
		out.Delegations = make([]types.PillarDelegation, len(e.Delegations))
		copy(out.Delegations, e.Delegations)
	}
	return out
}

// SortPDByWeight sorts delegations in place by Weight descending, breaking ties
// by Name ascending in lexicographical byte order (spec/04 §2.2).
func SortPDByWeight(delegations []types.PillarDelegation) {
	types.SortPDByWeight(delegations)
}

// SelectProducers deterministically selects nodeCount slot producers from
// delegations using GoRandV1 seeded by proofBlockHeight (spec/04 §2.4).
//
// SelectProducers never mutates the caller's delegations slice. It returns the
// final shuffled producer addresses (exact length nodeCount) and the canonically
// sorted delegation snapshot.
func SelectProducers(
	delegations []types.PillarDelegation,
	proofBlockHeight uint64,
	nodeCount, randCount int,
) (producers []types.Address, sortedDelegations []types.PillarDelegation, err error) {
	if nodeCount <= 0 || randCount < 0 || randCount > nodeCount {
		return nil, nil, ErrInvalidElectionParams
	}
	if len(delegations) == 0 {
		return nil, nil, ErrNoActivePillars
	}

	sortedDelegations = make([]types.PillarDelegation, len(delegations))
	copy(sortedDelegations, delegations)
	SortPDByWeight(sortedDelegations)

	seed := int64(proofBlockHeight)

	// filterByWeight: partition into groupA (up to nodeCount) and groupB (remainder).
	var groupA, groupB []types.PillarDelegation
	if len(sortedDelegations) <= nodeCount {
		groupA = make([]types.PillarDelegation, len(sortedDelegations))
		copy(groupA, sortedDelegations)
	} else {
		groupA = make([]types.PillarDelegation, nodeCount)
		copy(groupA, sortedDelegations[:nodeCount])
		groupB = make([]types.PillarDelegation, len(sortedDelegations)-nodeCount)
		copy(groupB, sortedDelegations[nodeCount:])
	}

	// filterRandom: select nodeCount pillars using GoRandV1.
	SortPDByWeight(groupA)
	SortPDByWeight(groupB)

	result := make([]types.PillarDelegation, 0, nodeCount)
	if len(groupA) != nodeCount {
		// P < nodeCount: create a fresh GoRand(seed) on each outer iteration
		// and repeat Perm(len(groupA)) until at least nodeCount entries exist.
		for len(result) < nodeCount {
			r := gorand.NewGoRand(seed)
			arr := r.Perm(len(groupA))
			for _, idx := range arr {
				result = append(result, groupA[idx])
			}
		}
		result = result[:nodeCount]
	} else {
		// P >= nodeCount: take topTotal = nodeCount - randCount from groupA via
		// GoRand(seed), append the unselected groupA entries to the TAIL of groupB
		// WITHOUT re-sorting groupB, then pick randCount from groupB via GoRand(seed+1).
		topTotal := nodeCount - randCount
		topIndex := gorand.NewGoRand(seed).Perm(nodeCount)
		for i := 0; i < topTotal; i++ {
			result = append(result, groupA[topIndex[i]])
		}
		for i := topTotal; i < nodeCount; i++ {
			groupB = append(groupB, groupA[topIndex[i]])
		}
		if randCount > 0 {
			randomIndex := gorand.NewGoRand(seed + 1).Perm(len(groupB))
			for i := 0; i < randCount; i++ {
				result = append(result, groupB[randomIndex[i]])
			}
		}
	}

	// shuffleOrder: assign final slot indices via GoRand(seed).Perm(nodeCount).
	perm := gorand.NewGoRand(seed).Perm(nodeCount)
	producers = make([]types.Address, nodeCount)
	for k := 0; k < nodeCount; k++ {
		producers[k] = result[perm[k]].Producing
	}
	return producers, sortedDelegations, nil
}

// VerifySlotProducer reports whether producerAddr is the exact elected producer
// for a momentum stamped at mTimestamp within tick (spec/04 §2.4).
//
// Enforces the strict on-grid check: mTimestamp MUST equal ticker.SlotStart(tick, k)
// for some slot k in [0, len(election.Producers)) strictly inside [TickStart, TickEnd)
// with election.Producers[k] == producerAddr. Off-grid timestamps are always rejected.
func VerifySlotProducer(
	election *ElectionData,
	ticker Ticker,
	tick uint64,
	mTimestamp uint64,
	producerAddr types.Address,
) bool {
	if election == nil || len(election.Producers) == 0 || ticker.BlockTime == 0 || ticker.TickDuration == 0 {
		return false
	}
	tickStart := ticker.TickStart(tick)
	tickEnd := ticker.TickEnd(tick)
	if mTimestamp < tickStart || mTimestamp >= tickEnd {
		return false
	}
	offset := mTimestamp - tickStart
	if offset%ticker.BlockTime != 0 {
		return false
	}
	slotIdx := offset / ticker.BlockTime
	if slotIdx >= uint64(len(election.Producers)) {
		return false
	}
	return election.Producers[slotIdx] == producerAddr
}

// -----------------------------------------------------------------------------
// Canonical Protobuf v3 Wire Codec (spec/03 §3.1.4)
// -----------------------------------------------------------------------------

// EncodePillarDelegationProto encodes d into PillarDelegationProto wire bytes:
//   - tag 1 (bytes):  20-byte producingAddress
//   - tag 2 (string): name (omitted if empty)
//   - tag 3 (bytes):  weight via ToMinimalBytes() (omitted if zero)
func EncodePillarDelegationProto(d types.PillarDelegation) []byte {
	var weightBytes []byte
	if !d.Weight.IsZero() {
		weightBytes = d.Weight.ToMinimalBytes()
	}
	size := 1 + proto.SizeBytes(types.AddressSize)
	if len(d.Name) > 0 {
		size += 1 + proto.SizeBytes(len(d.Name))
	}
	if len(weightBytes) > 0 {
		size += 1 + proto.SizeBytes(len(weightBytes))
	}
	out := make([]byte, 0, size)
	out = proto.AppendTagBytes(out, 1, d.Producing[:])
	if len(d.Name) > 0 {
		out = proto.AppendTagString(out, 2, d.Name)
	}
	if len(weightBytes) > 0 {
		out = proto.AppendTagBytes(out, 3, weightBytes)
	}
	return out
}

// DecodePillarDelegationProto decodes PillarDelegationProto wire bytes.
func DecodePillarDelegationProto(raw []byte) (types.PillarDelegation, error) {
	var d types.PillarDelegation
	var hasAddr bool
	pos := 0
	for pos < len(raw) {
		num, typ, tn, err := proto.ConsumeTag(raw[pos:])
		if err != nil {
			return types.PillarDelegation{}, fmt.Errorf("%w: %v", ErrCorruptElectionData, err)
		}
		pos += tn
		switch num {
		case 1:
			if typ != proto.WireBytes {
				return types.PillarDelegation{}, fmt.Errorf("%w: producingAddress wrong wire type %d", ErrCorruptElectionData, typ)
			}
			b, n, err := proto.ConsumeBytes(raw[pos:])
			if err != nil {
				return types.PillarDelegation{}, fmt.Errorf("%w: %v", ErrCorruptElectionData, err)
			}
			if len(b) != types.AddressSize {
				return types.PillarDelegation{}, fmt.Errorf("%w: producingAddress len %d != %d", ErrCorruptElectionData, len(b), types.AddressSize)
			}
			copy(d.Producing[:], b)
			hasAddr = true
			pos += n
		case 2:
			if typ != proto.WireBytes {
				return types.PillarDelegation{}, fmt.Errorf("%w: name wrong wire type %d", ErrCorruptElectionData, typ)
			}
			s, n, err := proto.ConsumeString(raw[pos:])
			if err != nil {
				return types.PillarDelegation{}, fmt.Errorf("%w: %v", ErrCorruptElectionData, err)
			}
			d.Name = s
			pos += n
		case 3:
			if typ != proto.WireBytes {
				return types.PillarDelegation{}, fmt.Errorf("%w: weight wrong wire type %d", ErrCorruptElectionData, typ)
			}
			b, n, err := proto.ConsumeBytes(raw[pos:])
			if err != nil {
				return types.PillarDelegation{}, fmt.Errorf("%w: %v", ErrCorruptElectionData, err)
			}
			w, err := common.FromBytes(b)
			if err != nil {
				return types.PillarDelegation{}, fmt.Errorf("%w: invalid weight: %v", ErrCorruptElectionData, err)
			}
			d.Weight = w
			pos += n
		default:
			n, err := proto.SkipField(raw[pos:], num, typ)
			if err != nil {
				return types.PillarDelegation{}, fmt.Errorf("%w: %v", ErrCorruptElectionData, err)
			}
			pos += n
		}
	}
	if !hasAddr {
		return types.PillarDelegation{}, fmt.Errorf("%w: missing producingAddress", ErrCorruptElectionData)
	}
	return d, nil
}

// EncodeElectionDataProto encodes e into ElectionDataProto wire bytes:
//   - tag 1 (repeated bytes):                  20-byte producers
//   - tag 2 (repeated PillarDelegationProto):  delegations
func EncodeElectionDataProto(e *ElectionData) []byte {
	if e == nil {
		return nil
	}
	out := make([]byte, 0, len(e.Producers)*(1+proto.SizeBytes(types.AddressSize))+len(e.Delegations)*48)
	for i := range e.Producers {
		out = proto.AppendTagBytes(out, 1, e.Producers[i][:])
	}
	for i := range e.Delegations {
		sub := EncodePillarDelegationProto(e.Delegations[i])
		out = proto.AppendTagBytes(out, 2, sub)
	}
	return out
}

// DecodeElectionDataProto decodes ElectionDataProto wire bytes into a fresh ElectionData.
func DecodeElectionDataProto(raw []byte) (*ElectionData, error) {
	out := &ElectionData{}
	pos := 0
	for pos < len(raw) {
		num, typ, tn, err := proto.ConsumeTag(raw[pos:])
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCorruptElectionData, err)
		}
		pos += tn
		switch num {
		case 1:
			if typ != proto.WireBytes {
				return nil, fmt.Errorf("%w: producer wrong wire type %d", ErrCorruptElectionData, typ)
			}
			b, n, err := proto.ConsumeBytes(raw[pos:])
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrCorruptElectionData, err)
			}
			if len(b) != types.AddressSize {
				return nil, fmt.Errorf("%w: producer len %d != %d", ErrCorruptElectionData, len(b), types.AddressSize)
			}
			var addr types.Address
			copy(addr[:], b)
			out.Producers = append(out.Producers, addr)
			pos += n
		case 2:
			if typ != proto.WireBytes {
				return nil, fmt.Errorf("%w: delegation wrong wire type %d", ErrCorruptElectionData, typ)
			}
			sub, n, err := proto.ConsumeBytes(raw[pos:])
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrCorruptElectionData, err)
			}
			d, err := DecodePillarDelegationProto(sub)
			if err != nil {
				return nil, err
			}
			out.Delegations = append(out.Delegations, d)
			pos += n
		default:
			n, err := proto.SkipField(raw[pos:], num, typ)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrCorruptElectionData, err)
			}
			pos += n
		}
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// ElectionStore ([0x0a] || proofHash[32] in consensus DB + 2,016-entry LRU)
// -----------------------------------------------------------------------------

// ElectionKey returns the canonical 33-byte consensus DB key [0x0a] || proofHash[32].
func ElectionKey(proofHash types.Hash) [1 + types.HashSize]byte {
	var key [1 + types.HashSize]byte
	key[0] = PrefixElectionResult
	copy(key[1:], proofHash[:])
	return key
}

// ElectionStore persists ElectionDataProto records under [0x0a] || proofHash[32]
// in a consensus storage.KVEngine fronted by an unboxed LruCache.
//
// Lock rank: L5 (consensusMu). Safe for concurrent use.
type ElectionStore struct {
	mu    sync.RWMutex
	db    storage.KVEngine
	cache *LruCache[types.Hash, *ElectionData]
}

// NewElectionStore creates an ElectionStore backed by db with an unboxed LRU
// cache (defaulting to DefaultLRUCap = 2016 when cacheCap <= 0).
func NewElectionStore(db storage.KVEngine, cacheCap int) (*ElectionStore, error) {
	if db == nil {
		return nil, ErrNilStorage
	}
	return &ElectionStore{
		db:    db,
		cache: NewLruCache[types.Hash, *ElectionData](cacheCap),
	}, nil
}

// Get loads the ElectionData for proofHash, consulting the LRU cache before
// reading from the underlying KVEngine. Returns a cloned ElectionData so caller
// mutations cannot alias cached slices.
func (s *ElectionStore) Get(proofHash types.Hash) (*ElectionData, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if cached, ok := s.cache.Get(proofHash); ok {
		return cached.Clone(), true, nil
	}

	key := ElectionKey(proofHash)
	raw, closer, err := s.db.Get(key[:])
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	decoded, decErr := DecodeElectionDataProto(raw)
	closeErr := closer.Close()
	if decErr != nil {
		return nil, false, decErr
	}
	if closeErr != nil {
		return nil, false, closeErr
	}
	s.cache.Put(proofHash, decoded.Clone())
	return decoded, true, nil
}

// Put encodes and persists data under [0x0a] || proofHash[32] and updates the LRU.
func (s *ElectionStore) Put(proofHash types.Hash, data *ElectionData) error {
	if data == nil {
		return ErrNilElectionData
	}
	raw := EncodeElectionDataProto(data)
	key := ElectionKey(proofHash)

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
	s.cache.Put(proofHash, data.Clone())
	return nil
}

// Delete removes [0x0a] || proofHash[32] from both the KVEngine and the LRU.
func (s *ElectionStore) Delete(proofHash types.Hash) error {
	key := ElectionKey(proofHash)

	s.mu.Lock()
	defer s.mu.Unlock()

	batch := s.db.NewBatch()
	defer batch.Close()
	if err := batch.Delete(key[:]); err != nil {
		return err
	}
	if err := batch.Commit(false); err != nil {
		return err
	}
	s.cache.Delete(proofHash)
	return nil
}

// CacheLen returns the number of election entries currently cached in RAM.
func (s *ElectionStore) CacheLen() int {
	return s.cache.Len()
}

// ClearCache evicts all RAM-cached entries without altering persisted DB data.
func (s *ElectionStore) ClearCache() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache.Clear()
}
