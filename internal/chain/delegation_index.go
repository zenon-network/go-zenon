package chain

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Delegation index sentinel errors.
var (
	ErrInvalidPillarRecord         = errors.New("chain: invalid pillarInfo ABI encoding")
	ErrInvalidDelegationRecord     = errors.New("chain: invalid delegationInfo ABI encoding")
	ErrDelegationWeightOverflow    = errors.New("chain: pillar delegation weight uint256 overflow")
	ErrDelegationWeightUnderflow   = errors.New("chain: pillar delegation weight uint256 underflow")
	ErrDelegationRollbackBelowBase = errors.New("chain: cannot roll back delegation index below base height")
)

const (
	// PillarContract internal storage sub-prefixes (spec/06 §3.1).
	pillarInfoStoragePrefix       byte = 0x01 // [0x01] || SHA3_256(name)[32] -> pillarInfo ABI
	pillarDelegationStoragePrefix byte = 0x04 // [0x04] || backerAddr[20] -> delegationInfo ABI

	// Logical MomentumStore key lengths (spec/03 §4.2, spec/06 §3.1).
	nomKeyLenPillarInfo     = 1 + types.AddressSize + 1 + 1 + types.HashSize    // 55B
	nomKeyLenDelegationInfo = 1 + types.AddressSize + 1 + 1 + types.AddressSize // 43B
	nomKeyLenZnnBalance     = 1 + types.AddressSize                             // 21B

	// DefaultDelegationUndoWindow retains >= 360 heights of per-height inverse
	// deltas (exceeding FinalityRollbackWindow = 360) for fast RollbackTo.
	DefaultDelegationUndoWindow uint64 = 512
)

// pillarInfoABIArgs returns the immutable ABI argument schema for PillarContract's
// pillarInfo variable (spec/06 §3.1).
var pillarInfoABIArgs = sync.OnceValue(func() abi.Arguments {
	mustType := func(s string) abi.Type {
		t, err := abi.NewType(s)
		if err != nil {
			panic(err)
		}
		return t
	}
	return abi.Arguments{
		{Name: "name", Type: mustType("string")},
		{Name: "blockProducingAddress", Type: mustType("address")},
		{Name: "rewardWithdrawAddress", Type: mustType("address")},
		{Name: "stakeAddress", Type: mustType("address")},
		{Name: "amount", Type: mustType("uint256")},
		{Name: "registrationTime", Type: mustType("int64")},
		{Name: "revokeTime", Type: mustType("int64")},
		{Name: "giveBlockRewardPercentage", Type: mustType("uint8")},
		{Name: "giveDelegateRewardPercentage", Type: mustType("uint8")},
		{Name: "pillarType", Type: mustType("uint8")},
	}
})

// delegationInfoABIArgs returns the immutable ABI argument schema for
// PillarContract's delegationInfo(string name) variable (spec/06 §3.1).
var delegationInfoABIArgs = sync.OnceValue(func() abi.Arguments {
	strTy, err := abi.NewType("string")
	if err != nil {
		panic(err)
	}
	return abi.Arguments{
		{Name: "name", Type: strTy},
	}
})

// PillarInfoRecord represents an on-chain PillarContract pillarInfo entry (spec/06 §3.1).
type PillarInfoRecord struct {
	Name                         string
	BlockProducingAddress        types.Address
	RewardWithdrawAddress        types.Address
	StakeAddress                 types.Address
	Amount                       common.Uint256
	RegistrationTime             int64
	RevokeTime                   int64
	GiveBlockRewardPercentage    uint8
	GiveDelegateRewardPercentage uint8
	PillarType                   uint8
}

// IsActive reports whether the pillar is currently active (RevokeTime == 0).
func (r PillarInfoRecord) IsActive() bool {
	return r.RevokeTime == 0
}

// EncodeABI encodes r using the canonical Zenon ABI layout for PillarContract's
// pillarInfo variable.
func (r PillarInfoRecord) EncodeABI() ([]byte, error) {
	return pillarInfoABIArgs().Pack(
		r.Name,
		r.BlockProducingAddress,
		r.RewardWithdrawAddress,
		r.StakeAddress,
		r.Amount,
		r.RegistrationTime,
		r.RevokeTime,
		r.GiveBlockRewardPercentage,
		r.GiveDelegateRewardPercentage,
		r.PillarType,
	)
}

// DecodePillarInfo decodes canonical ABI-packed pillarInfo variable bytes into a PillarInfoRecord.
func DecodePillarInfo(data []byte) (PillarInfoRecord, error) {
	if len(data) == 0 {
		return PillarInfoRecord{}, fmt.Errorf("%w: empty payload", ErrInvalidPillarRecord)
	}
	vals, err := pillarInfoABIArgs().UnpackValues(data)
	if err != nil {
		return PillarInfoRecord{}, fmt.Errorf("%w: %v", ErrInvalidPillarRecord, err)
	}
	if len(vals) != 10 {
		return PillarInfoRecord{}, fmt.Errorf("%w: got %d fields, want 10", ErrInvalidPillarRecord, len(vals))
	}

	name, ok0 := vals[0].(string)
	prod, ok1 := vals[1].(types.Address)
	withdraw, ok2 := vals[2].(types.Address)
	stake, ok3 := vals[3].(types.Address)
	amtBig, ok4 := vals[4].(*big.Int)
	regTime, ok5 := vals[5].(int64)
	revTime, ok6 := vals[6].(int64)
	giveBlock, ok7 := vals[7].(uint8)
	giveDel, ok8 := vals[8].(uint8)
	pType, ok9 := vals[9].(uint8)
	if !ok0 || !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || !ok7 || !ok8 || !ok9 {
		return PillarInfoRecord{}, fmt.Errorf("%w: unexpected decoded field types", ErrInvalidPillarRecord)
	}
	amt, err := common.FromBigInt(amtBig)
	if err != nil {
		return PillarInfoRecord{}, fmt.Errorf("%w: amount: %v", ErrInvalidPillarRecord, err)
	}
	return PillarInfoRecord{
		Name:                         name,
		BlockProducingAddress:        prod,
		RewardWithdrawAddress:        withdraw,
		StakeAddress:                 stake,
		Amount:                       amt,
		RegistrationTime:             regTime,
		RevokeTime:                   revTime,
		GiveBlockRewardPercentage:    giveBlock,
		GiveDelegateRewardPercentage: giveDel,
		PillarType:                   pType,
	}, nil
}

// EncodeDelegationInfo encodes pillarName using the canonical Zenon ABI layout
// for PillarContract's delegationInfo(string name) variable (spec/06 §3.1).
func EncodeDelegationInfo(pillarName string) ([]byte, error) {
	return delegationInfoABIArgs().Pack(pillarName)
}

// DecodeDelegationInfo decodes canonical ABI-packed delegationInfo(string name) bytes.
func DecodeDelegationInfo(data []byte) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("%w: empty payload", ErrInvalidDelegationRecord)
	}
	vals, err := delegationInfoABIArgs().UnpackValues(data)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidDelegationRecord, err)
	}
	if len(vals) != 1 {
		return "", fmt.Errorf("%w: got %d fields, want 1", ErrInvalidDelegationRecord, len(vals))
	}
	name, ok := vals[0].(string)
	if !ok {
		return "", fmt.Errorf("%w: unexpected decoded field type", ErrInvalidDelegationRecord)
	}
	return name, nil
}

// NomPillarInfoKeyByHash builds the canonical 55-byte MomentumStore key
// [0x03] || PillarContract[20] || [0x04] || [0x01] || nameHash[32].
func NomPillarInfoKeyByHash(nameHash types.Hash) [nomKeyLenPillarInfo]byte {
	var out [nomKeyLenPillarInfo]byte
	out[0] = PrefixMomentumAccountStore
	copy(out[1:21], types.PillarContract[:])
	out[21] = PrefixAccountContractStorage
	out[22] = pillarInfoStoragePrefix
	copy(out[23:55], nameHash[:])
	return out
}

// NomPillarInfoKey builds the canonical 55-byte MomentumStore key for pillar name.
func NomPillarInfoKey(name string) [nomKeyLenPillarInfo]byte {
	return NomPillarInfoKeyByHash(crypto.SHA3256([]byte(name)))
}

// NomDelegationInfoKey builds the canonical 43-byte MomentumStore key
// [0x03] || PillarContract[20] || [0x04] || [0x04] || backer[20].
func NomDelegationInfoKey(backer types.Address) [nomKeyLenDelegationInfo]byte {
	var out [nomKeyLenDelegationInfo]byte
	out[0] = PrefixMomentumAccountStore
	copy(out[1:21], types.PillarContract[:])
	out[21] = PrefixAccountContractStorage
	out[22] = pillarDelegationStoragePrefix
	copy(out[23:43], backer[:])
	return out
}

// NomZnnBalanceKey builds the canonical 21-byte MomentumStore key [0x08] || addr[20].
func NomZnnBalanceKey(addr types.Address) [nomKeyLenZnnBalance]byte {
	var out [nomKeyLenZnnBalance]byte
	out[0] = PrefixMomentumZnnBalance
	copy(out[1:21], addr[:])
	return out
}

func nomPillarInfoPrefix() [23]byte {
	var out [23]byte
	out[0] = PrefixMomentumAccountStore
	copy(out[1:21], types.PillarContract[:])
	out[21] = PrefixAccountContractStorage
	out[22] = pillarInfoStoragePrefix
	return out
}

func nomDelegationInfoPrefix() [23]byte {
	var out [23]byte
	out[0] = PrefixMomentumAccountStore
	copy(out[1:21], types.PillarContract[:])
	out[21] = PrefixAccountContractStorage
	out[22] = pillarDelegationStoragePrefix
	return out
}

func parseNomPillarInfoKey(key []byte) (types.Hash, bool) {
	if len(key) != nomKeyLenPillarInfo {
		return types.ZeroHash, false
	}
	if key[0] != PrefixMomentumAccountStore ||
		key[21] != PrefixAccountContractStorage ||
		key[22] != pillarInfoStoragePrefix ||
		!bytes.Equal(key[1:21], types.PillarContract[:]) {
		return types.ZeroHash, false
	}
	var h types.Hash
	copy(h[:], key[23:55])
	return h, true
}

func parseNomDelegationInfoKey(key []byte) (types.Address, bool) {
	if len(key) != nomKeyLenDelegationInfo {
		return types.ZeroAddress, false
	}
	if key[0] != PrefixMomentumAccountStore ||
		key[21] != PrefixAccountContractStorage ||
		key[22] != pillarDelegationStoragePrefix ||
		!bytes.Equal(key[1:21], types.PillarContract[:]) {
		return types.ZeroAddress, false
	}
	var addr types.Address
	copy(addr[:], key[23:43])
	return addr, true
}

func parseNomZnnBalanceKey(key []byte) (types.Address, bool) {
	if len(key) != nomKeyLenZnnBalance || key[0] != PrefixMomentumZnnBalance {
		return types.ZeroAddress, false
	}
	var addr types.Address
	copy(addr[:], key[1:21])
	return addr, true
}

func decodeZnnBalance32(raw []byte) (common.Uint256, error) {
	if len(raw) != 32 {
		return common.ZeroUint256(), fmt.Errorf("%w: znn balance len=%d, want 32", ErrCorruptEncoding, len(raw))
	}
	var b32 [32]byte
	copy(b32[:], raw)
	return common.FromBytes32(b32), nil
}

// -----------------------------------------------------------------------------
// Reference Full-Scan Pillar Delegation Computation (spec/04 §2.2)
// -----------------------------------------------------------------------------

// ComputePillarDelegationsFullScan performs a full snapshot scan over ms's
// PillarContract [0x01] pillarInfo entries, [0x04] delegationInfo entries, and
// MomentumStore [0x08] ZNN balances (spec/04 §2.2):
//   - Includes every active pillar (RevokeTime == 0) initialized with Weight = 0
//     (a pillar's own 15,000 ZNN stake is NEVER counted without explicit delegation).
//   - For each delegation (backer -> name), if name is an active pillar, adds
//     ms.GetZnnBalance(backer) to that pillar's Weight.
//   - Returns the resulting slice sorted by SortPDByWeight (Weight DESC, Name ASC).
func ComputePillarDelegationsFullScan(ms *MomentumStore) ([]types.PillarDelegation, error) {
	if ms == nil {
		return nil, ErrNilStore
	}

	pillarAcct := ms.GetAccountStore(types.PillarContract)

	// 1. Scan all [0x01] || SHA3_256(name)[32] pillarInfo entries.
	active := make(map[string]*types.PillarDelegation)
	pIter, err := pillarAcct.NewStorageIter([]byte{pillarInfoStoragePrefix})
	if err != nil {
		return nil, err
	}
	for ok := pIter.First(); ok; ok = pIter.Next() {
		k := pIter.Key()
		if len(k) != 1+types.HashSize || k[0] != pillarInfoStoragePrefix {
			continue
		}
		var keyHash types.Hash
		copy(keyHash[:], k[1:])
		rec, decErr := DecodePillarInfo(pIter.Value())
		if decErr != nil {
			_ = pIter.Close()
			return nil, decErr
		}
		if crypto.SHA3256([]byte(rec.Name)) != keyHash {
			_ = pIter.Close()
			return nil, fmt.Errorf("%w: pillar key hash mismatch for %q", ErrInvalidPillarRecord, rec.Name)
		}
		if rec.IsActive() {
			active[rec.Name] = &types.PillarDelegation{
				Name:      rec.Name,
				Producing: rec.BlockProducingAddress,
				Weight:    common.ZeroUint256(),
			}
		}
	}
	pIterErr := pIter.Error()
	pCloseErr := pIter.Close()
	if pIterErr != nil {
		return nil, pIterErr
	}
	if pCloseErr != nil {
		return nil, pCloseErr
	}

	if len(active) == 0 {
		return nil, nil
	}

	// 2. Scan all [0x04] || backerAddr[20] delegationInfo entries.
	dIter, err := pillarAcct.NewStorageIter([]byte{pillarDelegationStoragePrefix})
	if err != nil {
		return nil, err
	}
	for ok := dIter.First(); ok; ok = dIter.Next() {
		k := dIter.Key()
		if len(k) != 1+types.AddressSize || k[0] != pillarDelegationStoragePrefix {
			continue
		}
		var backer types.Address
		copy(backer[:], k[1:])
		pillarName, decErr := DecodeDelegationInfo(dIter.Value())
		if decErr != nil {
			_ = dIter.Close()
			return nil, decErr
		}
		pd, isActive := active[pillarName]
		if !isActive {
			continue
		}
		bal, balErr := ms.GetZnnBalance(backer)
		if balErr != nil {
			_ = dIter.Close()
			return nil, balErr
		}
		next, overflow := pd.Weight.Add(bal)
		if overflow {
			_ = dIter.Close()
			return nil, fmt.Errorf("%w: pillar %q", ErrDelegationWeightOverflow, pillarName)
		}
		pd.Weight = next
	}
	dIterErr := dIter.Error()
	dCloseErr := dIter.Close()
	if dIterErr != nil {
		return nil, dIterErr
	}
	if dCloseErr != nil {
		return nil, dCloseErr
	}

	out := make([]types.PillarDelegation, 0, len(active))
	for _, pd := range active {
		out = append(out, *pd)
	}
	types.SortPDByWeight(out)
	return out, nil
}

// ComputePillarBackersFullScan scans ms to return every backer currently
// delegated to pillarName together with its [0x08] ZNN balance.
// Returns (nil, nil) if pillarName is absent or revoked.
func ComputePillarBackersFullScan(ms *MomentumStore, pillarName string) (map[types.Address]common.Uint256, error) {
	if ms == nil {
		return nil, ErrNilStore
	}
	pillarAcct := ms.GetAccountStore(types.PillarContract)

	nameHash := crypto.SHA3256([]byte(pillarName))
	var pKey [1 + types.HashSize]byte
	pKey[0] = pillarInfoStoragePrefix
	copy(pKey[1:], nameHash[:])
	rawPillar, ok, err := pillarAcct.GetStorage(pKey[:])
	if err != nil || !ok {
		return nil, err
	}
	rec, err := DecodePillarInfo(rawPillar)
	if err != nil {
		return nil, err
	}
	if rec.Name != pillarName || !rec.IsActive() {
		return nil, nil
	}

	dIter, err := pillarAcct.NewStorageIter([]byte{pillarDelegationStoragePrefix})
	if err != nil {
		return nil, err
	}
	out := make(map[types.Address]common.Uint256)
	for ok := dIter.First(); ok; ok = dIter.Next() {
		k := dIter.Key()
		if len(k) != 1+types.AddressSize || k[0] != pillarDelegationStoragePrefix {
			continue
		}
		var backer types.Address
		copy(backer[:], k[1:])
		delName, decErr := DecodeDelegationInfo(dIter.Value())
		if decErr != nil {
			_ = dIter.Close()
			return nil, decErr
		}
		if delName != pillarName {
			continue
		}
		bal, balErr := ms.GetZnnBalance(backer)
		if balErr != nil {
			_ = dIter.Close()
			return nil, balErr
		}
		out[backer] = bal
	}
	dIterErr := dIter.Error()
	dCloseErr := dIter.Close()
	if dIterErr != nil {
		return nil, dIterErr
	}
	if dCloseErr != nil {
		return nil, dCloseErr
	}
	return out, nil
}

// AllBackersSnapshot captures the complete pillar/backer/balance state at a
// single momentum height for single-pass epoch settlement (P3-01).
type AllBackersSnapshot struct {
	PillarsByHash map[types.Hash]PillarInfoRecord
	ActivePillars map[string]bool
	BackerPillar  map[types.Address]string
	BackerBalance map[types.Address]common.Uint256
}

// ComputeAllPillarBackersFullScan scans ms once over PillarContract [0x01] and
// [0x04] and reads [0x08] ZNN balances for all delegated backers, returning a
// complete AllBackersSnapshot in a single pass.
func ComputeAllPillarBackersFullScan(ms *MomentumStore) (*AllBackersSnapshot, error) {
	if ms == nil {
		return nil, ErrNilStore
	}
	pillarAcct := ms.GetAccountStore(types.PillarContract)

	pillarsByHash := make(map[types.Hash]PillarInfoRecord)
	activePillars := make(map[string]bool)
	pIter, err := pillarAcct.NewStorageIter([]byte{pillarInfoStoragePrefix})
	if err != nil {
		return nil, err
	}
	for ok := pIter.First(); ok; ok = pIter.Next() {
		k := pIter.Key()
		if len(k) != 1+types.HashSize || k[0] != pillarInfoStoragePrefix {
			continue
		}
		var keyHash types.Hash
		copy(keyHash[:], k[1:])
		rec, decErr := DecodePillarInfo(pIter.Value())
		if decErr != nil {
			_ = pIter.Close()
			return nil, decErr
		}
		if crypto.SHA3256([]byte(rec.Name)) != keyHash {
			_ = pIter.Close()
			return nil, fmt.Errorf("%w: pillar key hash mismatch for %q", ErrInvalidPillarRecord, rec.Name)
		}
		pillarsByHash[keyHash] = rec
		if rec.IsActive() {
			activePillars[rec.Name] = true
		}
	}
	pIterErr := pIter.Error()
	pCloseErr := pIter.Close()
	if pIterErr != nil {
		return nil, pIterErr
	}
	if pCloseErr != nil {
		return nil, pCloseErr
	}

	backerPillar := make(map[types.Address]string)
	backerBalance := make(map[types.Address]common.Uint256)
	dIter, err := pillarAcct.NewStorageIter([]byte{pillarDelegationStoragePrefix})
	if err != nil {
		return nil, err
	}
	for ok := dIter.First(); ok; ok = dIter.Next() {
		k := dIter.Key()
		if len(k) != 1+types.AddressSize || k[0] != pillarDelegationStoragePrefix {
			continue
		}
		var backer types.Address
		copy(backer[:], k[1:])
		pName, decErr := DecodeDelegationInfo(dIter.Value())
		if decErr != nil {
			_ = dIter.Close()
			return nil, decErr
		}
		bal, balErr := ms.GetZnnBalance(backer)
		if balErr != nil {
			_ = dIter.Close()
			return nil, balErr
		}
		backerPillar[backer] = pName
		backerBalance[backer] = bal
	}
	dIterErr := dIter.Error()
	dCloseErr := dIter.Close()
	if dIterErr != nil {
		return nil, dIterErr
	}
	if dCloseErr != nil {
		return nil, dCloseErr
	}

	return &AllBackersSnapshot{
		PillarsByHash: pillarsByHash,
		ActivePillars: activePillars,
		BackerPillar:  backerPillar,
		BackerBalance: backerBalance,
	}, nil
}

// BackerMutationKind classifies a delegation-relevant mutation inside a
// momentum forward or rollback patch.
type BackerMutationKind uint8

const (
	BackerMutPillarInfo BackerMutationKind = iota + 1
	BackerMutDelegationInfo
	BackerMutZnnBalance
)

// BackerMutation represents one decoded PillarInfo, DelegationInfo, or ZNN
// balance entry from a storage.Patch.
type BackerMutation struct {
	Kind       BackerMutationKind
	Deleted    bool
	NameHash   types.Hash
	Addr       types.Address
	Pillar     PillarInfoRecord
	PillarName string
	ZnnBalance common.Uint256
}

// ForEachBackerMutation iterates all PillarInfo ([0x01]), DelegationInfo ([0x04]),
// and ZNN balance ([0x08]) entries in patch without intermediate slice allocation.
func ForEachBackerMutation(patch *storage.Patch, fn func(BackerMutation) error) error {
	if patch == nil || patch.Len() == 0 {
		return nil
	}
	for _, entry := range patch.Entries() {
		if nameHash, ok := parseNomPillarInfoKey(entry.Key); ok {
			if entry.Deleted {
				if err := fn(BackerMutation{
					Kind:     BackerMutPillarInfo,
					Deleted:  true,
					NameHash: nameHash,
				}); err != nil {
					return err
				}
				continue
			}
			rec, err := DecodePillarInfo(entry.Value)
			if err != nil {
				return err
			}
			if crypto.SHA3256([]byte(rec.Name)) != nameHash {
				return fmt.Errorf("%w: pillar key hash mismatch for %q", ErrInvalidPillarRecord, rec.Name)
			}
			if err := fn(BackerMutation{
				Kind:     BackerMutPillarInfo,
				NameHash: nameHash,
				Pillar:   rec,
			}); err != nil {
				return err
			}
			continue
		}

		if backer, ok := parseNomDelegationInfoKey(entry.Key); ok {
			if entry.Deleted {
				if err := fn(BackerMutation{
					Kind:    BackerMutDelegationInfo,
					Deleted: true,
					Addr:    backer,
				}); err != nil {
					return err
				}
				continue
			}
			pName, err := DecodeDelegationInfo(entry.Value)
			if err != nil {
				return err
			}
			if err := fn(BackerMutation{
				Kind:       BackerMutDelegationInfo,
				Addr:       backer,
				PillarName: pName,
			}); err != nil {
				return err
			}
			continue
		}

		if addr, ok := parseNomZnnBalanceKey(entry.Key); ok {
			if entry.Deleted {
				if err := fn(BackerMutation{
					Kind:    BackerMutZnnBalance,
					Deleted: true,
					Addr:    addr,
				}); err != nil {
					return err
				}
				continue
			}
			bal, err := decodeZnnBalance32(entry.Value)
			if err != nil {
				return err
			}
			if err := fn(BackerMutation{
				Kind:       BackerMutZnnBalance,
				Addr:       addr,
				ZnnBalance: bal,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// -----------------------------------------------------------------------------
// Incremental Materialized DelegationIndex (spec/02 §4.3 #3, OWNERSHIP.tsv #15)
// -----------------------------------------------------------------------------

type activePillarState struct {
	producing types.Address
	weight    common.Uint256
}

type delegationSnapshot struct {
	height      uint64
	hash        types.Hash
	delegations []types.PillarDelegation // immutable, sorted by types.SortPDByWeight
}

func newDelegationSnapshot(height uint64, hash types.Hash, active map[string]*activePillarState) *delegationSnapshot {
	if len(active) == 0 {
		return &delegationSnapshot{
			height: height,
			hash:   hash,
		}
	}
	dels := make([]types.PillarDelegation, 0, len(active))
	for name, st := range active {
		dels = append(dels, types.PillarDelegation{
			Name:      name,
			Producing: st.producing,
			Weight:    st.weight,
		})
	}
	types.SortPDByWeight(dels)
	return &delegationSnapshot{
		height:      height,
		hash:        hash,
		delegations: dels,
	}
}

func (s *delegationSnapshot) matchesFrontier(frontier types.HashHeight) bool {
	return frontier.Height > 0 &&
		s.height == frontier.Height &&
		s.hash != types.ZeroHash &&
		s.hash == frontier.Hash
}

type delegationUndoKind uint8

const (
	undoKindPillarInfo delegationUndoKind = iota
	undoKindDelegationInfo
	undoKindZnnBalance
)

type delegationUndoEntry struct {
	kind           delegationUndoKind
	nameHash       types.Hash
	addr           types.Address
	hadPrev        bool
	prevPillar     PillarInfoRecord
	prevPillarName string
	// prevBal is, for undoKindZnnBalance, addr's balance before the change.
	// For undoKindDelegationInfo it is addr's znnBalances entry (zero = none)
	// captured when the mutation was applied, used by the two flags below.
	prevBal common.Uint256
	// restorePrevBal is set on every undelegation, scoped or not: undo writes
	// prevBal (the backer's exact balance when it undelegated) back into
	// znnBalances before re-attaching it. The balance is captured at apply
	// time because nothing later can rebuild it: a scoped index evicts the
	// backer and reader-backed patches skip its [0x08] changes (LUP-139).
	restorePrevBal bool
	// clearBalOnUndo is set when a scoped first delegation loaded addr's
	// balance into znnBalances (or SetBalanceStore converted an unscoped first
	// delegation): undo detaches addr, then puts prevBal back (zero = evict),
	// so znnBalances ends exactly as it was before the load.
	clearBalOnUndo bool
}

type delegationUndoBlock struct {
	height  uint64
	changes []delegationUndoEntry
}

type delegationHeightHash struct {
	height uint64
	hash   types.Hash
}

// DelegationIndex maintains an in-memory incrementally updated view of active
// Pillars, backer delegations, and ZNN balances with per-height inverse undo
// deltas and lock-free MVCC frontier snapshots (spec/02 §4.3 #3, spec/04 §2.2,
// OWNERSHIP.tsv line 15).
//
// When a backing VersionedStore is attached via SetBalanceStore (or a reader is
// supplied to ApplyPatchWithReader), znnBalances is strictly scoped to currently
// delegating addresses so non-delegating ZNN holders consume 0 bytes in RAM.
//
// Lock rank: L6 (leaf). Frontier reads via DelegationsForFrontier are lock-free
// via atomic.Pointer and verify exact (Height, Hash) match before returning.
type DelegationIndex struct {
	undoWindow uint64 // immutable after construction
	snap       atomic.Pointer[delegationSnapshot]

	mu             sync.RWMutex
	balanceStore   *storage.VersionedStore
	baseHeight     uint64
	baseHash       types.Hash
	height         uint64
	hash           types.Hash
	pillarsByHash  map[types.Hash]PillarInfoRecord
	activePillars  map[string]*activePillarState
	backerToPillar map[types.Address]string
	pillarBackers  map[string]map[types.Address]struct{}
	znnBalances    map[types.Address]common.Uint256
	history        []delegationUndoBlock
	recentHashes   []delegationHeightHash
	snapshots      map[uint64]*delegationSnapshot
}

// NewDelegationIndex constructs an empty DelegationIndex retaining
// DefaultDelegationUndoWindow (512) heights of per-height rollback history.
func NewDelegationIndex() *DelegationIndex {
	return NewDelegationIndexWithUndoWindow(DefaultDelegationUndoWindow)
}

// NewDelegationIndexWithUndoWindow constructs an empty DelegationIndex with a
// custom rollback history window (defaults to DefaultDelegationUndoWindow if 0).
func NewDelegationIndexWithUndoWindow(window uint64) *DelegationIndex {
	if window == 0 {
		window = DefaultDelegationUndoWindow
	}
	idx := &DelegationIndex{
		undoWindow:     window,
		pillarsByHash:  make(map[types.Hash]PillarInfoRecord),
		activePillars:  make(map[string]*activePillarState),
		backerToPillar: make(map[types.Address]string),
		pillarBackers:  make(map[string]map[types.Address]struct{}),
		znnBalances:    make(map[types.Address]common.Uint256),
		snapshots:      make(map[uint64]*delegationSnapshot),
	}
	idx.snap.Store(&delegationSnapshot{})
	return idx
}

// Height returns the highest momentum height currently reflected by idx.
func (idx *DelegationIndex) Height() uint64 {
	return idx.snap.Load().height
}

// Identifier returns the frontier (Hash, Height) currently reflected by idx.
func (idx *DelegationIndex) Identifier() types.HashHeight {
	s := idx.snap.Load()
	return types.HashHeight{Hash: s.hash, Height: s.height}
}

// BaseHeight returns the lowest height reachable via RollbackTo without a
// RebuildFromStore (0 for an index built from genesis within the undo window;
// advances on RebuildFromStore or when history exceeds undoWindow).
func (idx *DelegationIndex) BaseHeight() uint64 {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return idx.baseHeight
}

// ActivePillarCount returns the number of currently active (non-revoked) pillars.
func (idx *DelegationIndex) ActivePillarCount() int {
	return len(idx.snap.Load().delegations)
}

// BackerCount returns the number of addresses currently holding a delegation entry.
func (idx *DelegationIndex) BackerCount() int {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return len(idx.backerToPillar)
}

// SetBalanceStore attaches a backing VersionedStore so znnBalances is scoped
// strictly to currently delegating addresses (loading a backer's [0x08] ZNN
// balance on first delegation and deleting it on undelegation).
//
// Attaching a store to a warm index (one that applied patches with a nil
// reader, possibly interleaved with reader-backed ones) first rewrites every
// retained undo block into scoped form via scopeRetainedHistoryLocked, so
// pruning non-delegating balances never changes what
// GetPillarBackersForFrontier, SnapshotAllBackersForFrontier or RollbackTo
// report for a height inside the retained window (LUP-139). A rebuild whose
// unscoped scan is still running when the store is attached scopes its result
// before publishing it.
//
// Detaching (s == nil) keeps znnBalances, history and the scoped undo records
// as they are, so historical reads and rollbacks stay exact. Non-delegating
// balances are not repopulated: rebuild idx (RebuildFromStore /
// RebuildFromReader) before relying on unscoped first-delegation balances.
func (idx *DelegationIndex) SetBalanceStore(s *storage.VersionedStore) {
	if idx == nil {
		return
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.balanceStore = s
	if s == nil {
		return
	}
	idx.scopeRetainedHistoryLocked()
	pruneNonDelegatorBalances(idx.znnBalances, idx.backerToPillar)
}

// pruneNonDelegatorBalances deletes from bals every address that has no entry
// in delegations, leaving exactly the scoped znnBalances contents.
func pruneNonDelegatorBalances(bals map[types.Address]common.Uint256, delegations map[types.Address]string) {
	for addr := range bals {
		if _, delegated := delegations[addr]; !delegated {
			delete(bals, addr)
		}
	}
}

// scopeRetainedHistoryLocked rewrites idx.history into exactly the undo records
// a scoped index (balanceStore attached) would have produced for the same
// patches, so that once non-delegating addresses are pruned from znnBalances
// every retained height still replays and reconstructs exactly:
//
//   - undelegation: nothing to do. Every undelegation, scoped or not, already
//     carries restorePrevBal with the exact balance captured when it was
//     applied, so no balance is ever inferred here (an inference walking back
//     across reader-backed blocks, which skip non-delegators' [0x08] changes,
//     cannot be exact);
//   - first delegation (!hadPrev, delegated afterwards): clearBalOnUndo = true
//     with prevBal = 0, so rolling back past it evicts the balance again (a
//     scoped index caches no non-delegator, so there is no entry to restore);
//   - [0x08] balance change of an address not delegating at that point:
//     dropped, as a scoped index never records it (rolling back to a height
//     where that address delegates crosses its undelegation, which restores
//     the exact balance), and blocks left empty are removed.
//
// The walk runs newest to oldest — the order RollbackTo replays — tracking
// each touched address's delegation state at that point, seeded from
// backerToPillar. It reads no balances, so it may run before or after
// pruning, and it is idempotent on history that is already scoped.
// Caller must hold idx.mu (write).
func (idx *DelegationIndex) scopeRetainedHistoryLocked() {
	if len(idx.history) == 0 {
		return
	}
	delegatedAt := make(map[types.Address]bool)
	isDelegated := func(addr types.Address) bool {
		if d, ok := delegatedAt[addr]; ok {
			return d
		}
		_, d := idx.backerToPillar[addr]
		return d
	}

	var keep []bool
	for bIdx := len(idx.history) - 1; bIdx >= 0; bIdx-- {
		changes := idx.history[bIdx].changes
		if cap(keep) < len(changes) {
			keep = make([]bool, len(changes))
		}
		keep = keep[:len(changes)] // every slot is assigned below
		dropped := 0
		for cIdx := len(changes) - 1; cIdx >= 0; cIdx-- {
			u := &changes[cIdx]
			keep[cIdx] = true
			switch u.kind {
			case undoKindDelegationInfo:
				if !u.hadPrev && isDelegated(u.addr) {
					// First delegation. A reader-backed one may have
					// recorded a stale pre-load cache entry in prevBal;
					// once scoped, the entry to restore is "none".
					u.clearBalOnUndo = true
					u.prevBal = common.ZeroUint256()
				}
				delegatedAt[u.addr] = u.hadPrev
			case undoKindZnnBalance:
				if !isDelegated(u.addr) {
					keep[cIdx] = false
					dropped++
				}
			}
		}
		if dropped > 0 {
			n := 0
			for cIdx := range changes {
				if keep[cIdx] {
					changes[n] = changes[cIdx]
					n++
				}
			}
			clear(changes[n:])
			idx.history[bIdx].changes = changes[:n]
		}
	}

	n := 0
	for _, blk := range idx.history {
		if len(blk.changes) > 0 {
			idx.history[n] = blk
			n++
		}
	}
	clear(idx.history[n:])
	idx.history = idx.history[:n]
}

// ZnnBalanceCacheLen returns the number of addresses currently stored in
// idx.znnBalances (scoped to delegators when a balance store is attached).
func (idx *DelegationIndex) ZnnBalanceCacheLen() int {
	if idx == nil {
		return 0
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return len(idx.znnBalances)
}

// SnapshotWindowLen returns the number of historical delegation snapshots
// currently retained in RAM (bounded by undoWindow + 1).
func (idx *DelegationIndex) SnapshotWindowLen() int {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return len(idx.snapshots)
}

// Reset clears idx back to an empty height-0 state.
func (idx *DelegationIndex) Reset() {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.baseHeight = 0
	idx.baseHash = types.ZeroHash
	idx.height = 0
	idx.hash = types.ZeroHash
	idx.pillarsByHash = make(map[types.Hash]PillarInfoRecord)
	idx.activePillars = make(map[string]*activePillarState)
	idx.backerToPillar = make(map[types.Address]string)
	idx.pillarBackers = make(map[string]map[types.Address]struct{})
	idx.znnBalances = make(map[types.Address]common.Uint256)
	idx.history = nil
	idx.recentHashes = nil
	idx.snapshots = make(map[uint64]*delegationSnapshot)
	idx.snap.Store(&delegationSnapshot{})
}

func cloneDelegationSlice(src []types.PillarDelegation) []types.PillarDelegation {
	if len(src) == 0 {
		return nil
	}
	out := make([]types.PillarDelegation, len(src))
	copy(out, src)
	return out
}

// DelegationsForFrontier verifies that idx holds an immutable snapshot matching
// frontier (Height, Hash) — lock-free at the live tip and O(P) in RAM for any
// canonical height within undoWindow of the frontier — and returns a fresh
// cloned slice of sorted PillarDelegations. Returns (nil, false) on any height
// or hash mismatch so older historical or pre-reorg MVCC readers fall back to
// full scan safely.
func (idx *DelegationIndex) DelegationsForFrontier(frontier types.HashHeight) ([]types.PillarDelegation, bool) {
	if idx == nil || frontier.Height == 0 || frontier.Hash == types.ZeroHash {
		return nil, false
	}
	s := idx.snap.Load()
	if s.matchesFrontier(frontier) {
		return cloneDelegationSlice(s.delegations), true
	}
	idx.mu.RLock()
	histSnap := idx.snapshots[frontier.Height]
	idx.mu.RUnlock()
	if histSnap != nil && histSnap.matchesFrontier(frontier) {
		return cloneDelegationSlice(histSnap.delegations), true
	}
	return nil, false
}

// GetPillarBackersForFrontier verifies that idx matches frontier (Height, Hash)
// — either at the live tip or at any canonical ancestor within idx's undoWindow
// — and returns a fresh map of every backer delegated to pillarName along with
// its ZNN balance at frontier (returns (nil, true) if pillarName is absent or
// revoked; returns (nil, false) if frontier is outside the verified window).
func (idx *DelegationIndex) GetPillarBackersForFrontier(frontier types.HashHeight, pillarName string) (map[types.Address]common.Uint256, bool) {
	if idx == nil || frontier.Height == 0 || frontier.Hash == types.ZeroHash {
		return nil, false
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()

	if idx.height == frontier.Height && idx.hash == frontier.Hash {
		if _, active := idx.activePillars[pillarName]; !active {
			return nil, true
		}
		backers := idx.pillarBackers[pillarName]
		out := make(map[types.Address]common.Uint256, len(backers))
		for addr := range backers {
			out[addr] = idx.znnBalances[addr]
		}
		return out, true
	}

	if frontier.Height < idx.baseHeight || frontier.Height > idx.height {
		return nil, false
	}
	knownHash := idx.lookupHashLocked(frontier.Height)
	if knownHash == types.ZeroHash || knownHash != frontier.Hash {
		return nil, false
	}

	return idx.reconstructBackersAtHeightRLocked(frontier.Height, pillarName), true
}

// reconstructBackersAtHeightRLocked reconstructs pillarName's backer -> ZNN
// balance map at targetHeight (< idx.height) purely in RAM by walking
// idx.history undo entries backwards from idx.height down to targetHeight+1
// without mutating idx. Caller must hold idx.mu.RLock().
func (idx *DelegationIndex) reconstructBackersAtHeightRLocked(targetHeight uint64, pillarName string) map[types.Address]common.Uint256 {
	targetNameHash := crypto.SHA3256([]byte(pillarName))
	_, isActive := idx.activePillars[pillarName]

	for bIdx := len(idx.history) - 1; bIdx >= 0 && idx.history[bIdx].height > targetHeight; bIdx-- {
		changes := idx.history[bIdx].changes
		for cIdx := len(changes) - 1; cIdx >= 0; cIdx-- {
			u := changes[cIdx]
			if u.kind == undoKindPillarInfo && u.nameHash == targetNameHash {
				isActive = u.hadPrev && u.prevPillar.Name == pillarName && u.prevPillar.IsActive()
			}
		}
	}
	if !isActive {
		return nil
	}

	backersAtH := make(map[types.Address]struct{}, len(idx.pillarBackers[pillarName]))
	for addr := range idx.pillarBackers[pillarName] {
		backersAtH[addr] = struct{}{}
	}
	var balOverride map[types.Address]common.Uint256
	for bIdx := len(idx.history) - 1; bIdx >= 0 && idx.history[bIdx].height > targetHeight; bIdx-- {
		changes := idx.history[bIdx].changes
		for cIdx := len(changes) - 1; cIdx >= 0; cIdx-- {
			u := changes[cIdx]
			switch u.kind {
			case undoKindDelegationInfo:
				if u.hadPrev && u.prevPillarName == pillarName {
					backersAtH[u.addr] = struct{}{}
				} else {
					delete(backersAtH, u.addr)
				}
				if u.restorePrevBal {
					if balOverride == nil {
						balOverride = make(map[types.Address]common.Uint256, 8)
					}
					balOverride[u.addr] = u.prevBal
				} else if u.clearBalOnUndo {
					if balOverride == nil {
						balOverride = make(map[types.Address]common.Uint256, 8)
					}
					balOverride[u.addr] = common.ZeroUint256()
				}
			case undoKindZnnBalance:
				if balOverride == nil {
					balOverride = make(map[types.Address]common.Uint256, 8)
				}
				if u.hadPrev {
					balOverride[u.addr] = u.prevBal
				} else {
					balOverride[u.addr] = common.ZeroUint256()
				}
			}
		}
	}

	out := make(map[types.Address]common.Uint256, len(backersAtH))
	for addr := range backersAtH {
		if balOverride != nil {
			if v, ok := balOverride[addr]; ok {
				out[addr] = v
				continue
			}
		}
		out[addr] = idx.znnBalances[addr]
	}
	return out
}

// SnapshotAllBackersForFrontier returns a complete AllBackersSnapshot at
// frontier purely from RAM whenever frontier matches idx's live tip or any
// verified canonical ancestor within idx's undoWindow.
func (idx *DelegationIndex) SnapshotAllBackersForFrontier(frontier types.HashHeight) (*AllBackersSnapshot, bool) {
	if idx == nil || frontier.Height == 0 || frontier.Hash == types.ZeroHash {
		return nil, false
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()

	atTip := idx.height == frontier.Height && idx.hash == frontier.Hash
	if !atTip {
		if frontier.Height < idx.baseHeight || frontier.Height > idx.height {
			return nil, false
		}
		knownHash := idx.lookupHashLocked(frontier.Height)
		if knownHash == types.ZeroHash || knownHash != frontier.Hash {
			return nil, false
		}
	}

	pillarsByHash := make(map[types.Hash]PillarInfoRecord, len(idx.pillarsByHash))
	for h, rec := range idx.pillarsByHash {
		pillarsByHash[h] = rec
	}
	activePillars := make(map[string]bool, len(idx.activePillars))
	for name := range idx.activePillars {
		activePillars[name] = true
	}
	backerPillar := make(map[types.Address]string, len(idx.backerToPillar))
	backerBalance := make(map[types.Address]common.Uint256, len(idx.backerToPillar))
	for addr, pName := range idx.backerToPillar {
		backerPillar[addr] = pName
		backerBalance[addr] = idx.znnBalances[addr]
	}

	if !atTip {
		var balOverride map[types.Address]common.Uint256
		for bIdx := len(idx.history) - 1; bIdx >= 0 && idx.history[bIdx].height > frontier.Height; bIdx-- {
			changes := idx.history[bIdx].changes
			for cIdx := len(changes) - 1; cIdx >= 0; cIdx-- {
				u := changes[cIdx]
				switch u.kind {
				case undoKindPillarInfo:
					if prev, existed := pillarsByHash[u.nameHash]; existed {
						delete(activePillars, prev.Name)
					}
					if u.hadPrev {
						pillarsByHash[u.nameHash] = u.prevPillar
						if u.prevPillar.IsActive() {
							activePillars[u.prevPillar.Name] = true
						}
					} else {
						delete(pillarsByHash, u.nameHash)
					}
				case undoKindDelegationInfo:
					if u.hadPrev {
						backerPillar[u.addr] = u.prevPillarName
						if u.restorePrevBal {
							backerBalance[u.addr] = u.prevBal
							if balOverride == nil {
								balOverride = make(map[types.Address]common.Uint256, 8)
							}
							balOverride[u.addr] = u.prevBal
						} else if balOverride != nil {
							if v, ok := balOverride[u.addr]; ok {
								backerBalance[u.addr] = v
							} else {
								backerBalance[u.addr] = idx.znnBalances[u.addr]
							}
						} else {
							backerBalance[u.addr] = idx.znnBalances[u.addr]
						}
					} else {
						delete(backerPillar, u.addr)
						delete(backerBalance, u.addr)
						if u.clearBalOnUndo {
							if balOverride == nil {
								balOverride = make(map[types.Address]common.Uint256, 8)
							}
							balOverride[u.addr] = common.ZeroUint256()
						}
					}
				case undoKindZnnBalance:
					if balOverride == nil {
						balOverride = make(map[types.Address]common.Uint256, 8)
					}
					bal := common.ZeroUint256()
					if u.hadPrev {
						bal = u.prevBal
					}
					balOverride[u.addr] = bal
					if _, delegated := backerPillar[u.addr]; delegated {
						backerBalance[u.addr] = bal
					}
				}
			}
		}
	}

	return &AllBackersSnapshot{
		PillarsByHash: pillarsByHash,
		ActivePillars: activePillars,
		BackerPillar:  backerPillar,
		BackerBalance: backerBalance,
	}, true
}

func readZnnBalanceFromReader(r storage.KVReader, addr types.Address) (common.Uint256, error) {
	if r == nil {
		return common.ZeroUint256(), nil
	}
	key := NomZnnBalanceKey(addr)
	if fv, ok := r.(*storage.FrontierView); ok {
		var bal common.Uint256
		found, err := fv.ViewValue(key[:], func(raw []byte) error {
			var decErr error
			bal, decErr = decodeZnnBalance32(raw)
			return decErr
		})
		if err != nil {
			return common.ZeroUint256(), err
		}
		if !found {
			return common.ZeroUint256(), nil
		}
		return bal, nil
	}
	raw, closer, err := r.Get(key[:])
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		if errors.Is(err, storage.ErrNotFound) {
			return common.ZeroUint256(), nil
		}
		return common.ZeroUint256(), err
	}
	bal, decErr := decodeZnnBalance32(raw)
	closeErr := closer.Close()
	if decErr != nil {
		return common.ZeroUint256(), decErr
	}
	if closeErr != nil {
		return common.ZeroUint256(), closeErr
	}
	return bal, nil
}

// ComputePillarDelegations returns sorted active PillarDelegations for ms.
// Uses the lock-free O(P) RAM DelegationIndex snapshot whenever ms is a
// read-only store whose frontier (Height, Hash) matches idx exactly; otherwise
// transparently falls back to ComputePillarDelegationsFullScan(ms).
func (idx *DelegationIndex) ComputePillarDelegations(ms *MomentumStore) ([]types.PillarDelegation, error) {
	if ms == nil {
		return nil, ErrNilStore
	}
	if idx != nil && ms.Overlay() == nil {
		hh, err := ms.Identifier()
		if err != nil {
			return nil, err
		}
		if dels, matched := idx.DelegationsForFrontier(hh); matched {
			return dels, nil
		}
	}
	return ComputePillarDelegationsFullScan(ms)
}

// ComputePillarBackers returns the backer -> ZNN balance map for pillarName at
// ms, using idx when ms is a read-only store matching idx's exact frontier
// (Height, Hash) and falling back to ComputePillarBackersFullScan(ms, pillarName).
func (idx *DelegationIndex) ComputePillarBackers(ms *MomentumStore, pillarName string) (map[types.Address]common.Uint256, error) {
	if ms == nil {
		return nil, ErrNilStore
	}
	if idx != nil && ms.Overlay() == nil {
		hh, err := ms.Identifier()
		if err != nil {
			return nil, err
		}
		if backers, matched := idx.GetPillarBackersForFrontier(hh, pillarName); matched {
			return backers, nil
		}
	}
	return ComputePillarBackersFullScan(ms, pillarName)
}

// ApplyPatch extracts all PillarContract [0x01] pillarInfo, [0x04] delegationInfo,
// and MomentumStore [0x08] ZNN balance mutations from a momentum's logical patch
// at height, records exact inverse undo deltas for RollbackTo, and atomically
// publishes a fresh sorted snapshot.
//
// Fully atomic: any validation or arithmetic overflow error leaves idx strictly unchanged.
func (idx *DelegationIndex) ApplyPatch(height uint64, patch *storage.Patch) error {
	return idx.ApplyPatchWithReader(height, patch, nil)
}

// ApplyPatchWithReader applies patch at height using r (when non-nil, or the
// attached balanceStore when set) to load pre-patch [0x08] ZNN balances on
// first delegation while scoping znnBalances strictly to delegating addresses.
func (idx *DelegationIndex) ApplyPatchWithReader(height uint64, patch *storage.Patch, r storage.KVReader) error {
	if height == 0 {
		return fmt.Errorf("%w: height must be > 0", ErrInvalidHeight)
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()

	if height <= idx.height {
		return fmt.Errorf("%w: patch height %d <= current delegation index height %d", ErrInvalidHeight, height, idx.height)
	}

	scoped := r != nil || idx.balanceStore != nil

	// Pass 1: parse and validate every relevant entry BEFORE mutating state.
	type parsedMut struct {
		kind       delegationUndoKind
		deleted    bool
		nameHash   types.Hash
		addr       types.Address
		pillar     PillarInfoRecord
		pillarName string
		znnBal     common.Uint256
	}
	var muts []parsedMut
	var nextHash types.Hash
	var delegatedInPatch map[types.Address]struct{}

	if patch != nil && patch.Len() > 0 {
		for _, entry := range patch.Entries() {
			if !entry.Deleted && len(entry.Key) == 1 && entry.Key[0] == KeyFrontierIdentifier {
				hh, err := nom.DecodeHashHeightProto(entry.Value)
				if err != nil {
					return fmt.Errorf("%w: frontier identifier in delegation patch: %v", ErrCorruptEncoding, err)
				}
				if hh.Height != height {
					return fmt.Errorf("%w: frontier identifier height %d != patch height %d", ErrInvalidHeight, hh.Height, height)
				}
				nextHash = hh.Hash
				continue
			}

			if nameHash, ok := parseNomPillarInfoKey(entry.Key); ok {
				if entry.Deleted {
					muts = append(muts, parsedMut{
						kind:     undoKindPillarInfo,
						deleted:  true,
						nameHash: nameHash,
					})
					continue
				}
				rec, err := DecodePillarInfo(entry.Value)
				if err != nil {
					return err
				}
				if crypto.SHA3256([]byte(rec.Name)) != nameHash {
					return fmt.Errorf("%w: pillar key hash mismatch for %q", ErrInvalidPillarRecord, rec.Name)
				}
				muts = append(muts, parsedMut{
					kind:     undoKindPillarInfo,
					nameHash: nameHash,
					pillar:   rec,
				})
				continue
			}

			if backer, ok := parseNomDelegationInfoKey(entry.Key); ok {
				if entry.Deleted {
					muts = append(muts, parsedMut{
						kind:    undoKindDelegationInfo,
						deleted: true,
						addr:    backer,
					})
					continue
				}
				pName, err := DecodeDelegationInfo(entry.Value)
				if err != nil {
					return err
				}
				if scoped {
					if delegatedInPatch == nil {
						delegatedInPatch = make(map[types.Address]struct{}, 4)
					}
					delegatedInPatch[backer] = struct{}{}
				}
				muts = append(muts, parsedMut{
					kind:       undoKindDelegationInfo,
					addr:       backer,
					pillarName: pName,
				})
				continue
			}

			if addr, ok := parseNomZnnBalanceKey(entry.Key); ok {
				if entry.Deleted {
					if scoped {
						_, curDel := idx.backerToPillar[addr]
						_, patchDel := delegatedInPatch[addr]
						if !curDel && !patchDel {
							continue
						}
					}
					muts = append(muts, parsedMut{
						kind:    undoKindZnnBalance,
						deleted: true,
						addr:    addr,
					})
					continue
				}
				bal, err := decodeZnnBalance32(entry.Value)
				if err != nil {
					return err
				}
				if scoped {
					_, curDel := idx.backerToPillar[addr]
					_, patchDel := delegatedInPatch[addr]
					if !curDel && !patchDel {
						continue
					}
				}
				muts = append(muts, parsedMut{
					kind:   undoKindZnnBalance,
					addr:   addr,
					znnBal: bal,
				})
			}
		}
	}

	// Fast path: no pillar, delegation, or tracked-backer ZNN balance changes.
	if len(muts) == 0 {
		idx.height = height
		idx.hash = nextHash
		prevSnap := idx.snap.Load()
		nextSnap := &delegationSnapshot{
			height:      height,
			hash:        nextHash,
			delegations: prevSnap.delegations,
		}
		if nextHash != types.ZeroHash {
			idx.snapshots[height] = nextSnap
		}
		idx.recordRecentHashAndPruneLocked(height, nextHash)
		idx.snap.Store(nextSnap)
		return nil
	}

	// Lazily acquire a view from balanceStore only if a scoped first-delegation
	// actually needs a pre-patch balance lookup and caller did not pass r.
	var lazyView *storage.FrontierView
	defer func() {
		if lazyView != nil {
			lazyView.Release()
		}
	}()
	loadBalance := func(addr types.Address) (common.Uint256, error) {
		reader := r
		if reader == nil && idx.balanceStore != nil {
			if lazyView == nil {
				lazyView = idx.balanceStore.AcquireView()
				if lazyView == nil {
					return common.ZeroUint256(), storage.ErrClosed
				}
			}
			reader = lazyView
		}
		return readZnnBalanceFromReader(reader, addr)
	}

	// Pass 2: apply validated mutations recording exact prior state for rollback
	// (and unwinding cleanly if any uint256 weight overflow or I/O error occurs).
	undo := make([]delegationUndoEntry, 0, len(muts))
	snapDirty := false

	for _, m := range muts {
		switch m.kind {
		case undoKindPillarInfo:
			prev, hadPrev := idx.pillarsByHash[m.nameHash]
			changed, err := idx.setPillarInfoLocked(m.nameHash, !m.deleted, m.pillar)
			if err != nil {
				_ = idx.replayUndoEntriesLocked(undo)
				return err
			}
			undo = append(undo, delegationUndoEntry{
				kind:       undoKindPillarInfo,
				nameHash:   m.nameHash,
				hadPrev:    hadPrev,
				prevPillar: prev,
			})
			if changed {
				snapDirty = true
			}

		case undoKindDelegationInfo:
			prevName, hadPrev := idx.backerToPillar[m.addr]
			// prevBal: m.addr's cache entry before this mutation (zero =
			// none), recorded for the two flags (see delegationUndoEntry).
			var restorePrevBal, clearBalOnUndo bool
			var prevBal common.Uint256

			switch {
			case m.deleted && hadPrev:
				// Undelegation: always record the exact balance, scoped or
				// not, so rollback and history never have to infer it.
				prevBal = idx.znnBalances[m.addr]
				restorePrevBal = true
			case scoped && !m.deleted && !hadPrev:
				prevBal = idx.znnBalances[m.addr]
				loadedBal, loadErr := loadBalance(m.addr)
				if loadErr != nil {
					_ = idx.replayUndoEntriesLocked(undo)
					return loadErr
				}
				// The pre-patch store balance is authoritative: a zero
				// load must also evict any stale RAM entry left by
				// unscoped patches, not leave it weighting the pillar.
				// Undo (and the error unwind) puts prevBal back.
				putCachedZnnBalance(idx.znnBalances, m.addr, loadedBal)
				clearBalOnUndo = true
			}

			changed, err := idx.setDelegationLocked(m.addr, !m.deleted, m.pillarName)
			if err != nil {
				if clearBalOnUndo {
					putCachedZnnBalance(idx.znnBalances, m.addr, prevBal)
				}
				_ = idx.replayUndoEntriesLocked(undo)
				return err
			}
			if restorePrevBal && scoped {
				delete(idx.znnBalances, m.addr)
			}
			undo = append(undo, delegationUndoEntry{
				kind:           undoKindDelegationInfo,
				addr:           m.addr,
				hadPrev:        hadPrev,
				prevPillarName: prevName,
				prevBal:        prevBal,
				restorePrevBal: restorePrevBal,
				clearBalOnUndo: clearBalOnUndo,
			})
			if changed {
				snapDirty = true
			}

		case undoKindZnnBalance:
			if scoped {
				if _, delegated := idx.backerToPillar[m.addr]; !delegated {
					continue
				}
			}
			prevBal, hadPrev := idx.znnBalances[m.addr]
			newBal := m.znnBal
			if m.deleted {
				newBal = common.ZeroUint256()
			}
			changed, err := idx.setZnnBalanceLocked(m.addr, newBal)
			if err != nil {
				_ = idx.replayUndoEntriesLocked(undo)
				return err
			}
			undo = append(undo, delegationUndoEntry{
				kind:    undoKindZnnBalance,
				addr:    m.addr,
				hadPrev: hadPrev,
				prevBal: prevBal,
			})
			if changed {
				snapDirty = true
			}
		}
	}

	idx.height = height
	idx.hash = nextHash
	if len(undo) > 0 {
		idx.history = append(idx.history, delegationUndoBlock{
			height:  height,
			changes: undo,
		})
	}

	var nextSnap *delegationSnapshot
	if snapDirty {
		nextSnap = newDelegationSnapshot(height, nextHash, idx.activePillars)
	} else {
		prevSnap := idx.snap.Load()
		nextSnap = &delegationSnapshot{
			height:      height,
			hash:        nextHash,
			delegations: prevSnap.delegations,
		}
	}
	if nextHash != types.ZeroHash {
		idx.snapshots[height] = nextSnap
	}
	idx.recordRecentHashAndPruneLocked(height, nextHash)
	idx.snap.Store(nextSnap)
	return nil
}

// DelegationStage applies a run of contiguous momentum patches to a private
// copy of a DelegationIndex anchored at a pinned base frontier. Nothing is
// visible to readers (lock-free snapshots, RLock readers, or Identifier) until
// Publish, so discarding a stage (a rejected batch) leaves the live index
// exactly as it was. ApplyPatchWithReader runs the same code as the live
// index, so a published stage is identical to applying the patches in place.
type DelegationStage struct {
	idx  *DelegationIndex
	base types.HashHeight
	work *DelegationIndex
}

// BeginStage opens a private stage on top of base. It fails with
// ErrIndexOutOfSync unless idx currently reflects exactly base (Height, Hash).
// The stage is a deep copy of idx's mutable state (O(pillars + backers +
// retained undo entries)), taken once per coalesced batch.
func (idx *DelegationIndex) BeginStage(base types.HashHeight) (*DelegationStage, error) {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	if idx.height != base.Height || idx.hash != base.Hash {
		return nil, fmt.Errorf("%w: delegation index at (%d,%s), want base (%d,%s)",
			ErrIndexOutOfSync, idx.height, idx.hash, base.Height, base.Hash)
	}
	return &DelegationStage{
		idx:  idx,
		base: base,
		work: idx.cloneRLocked(),
	}, nil
}

// cloneRLocked returns a deep copy of idx sharing no mutable state with idx.
// Immutable values (snapshots, pillar records) are shared. Undo blocks are
// copied entry by entry: scopeRetainedHistoryLocked rewrites and compacts a
// block's changes in place, so a clone sharing those backing arrays would see
// (and, once published, install) half-rewritten undo records.
// Caller holds idx.mu (read or write).
func (idx *DelegationIndex) cloneRLocked() *DelegationIndex {
	c := &DelegationIndex{
		undoWindow:     idx.undoWindow,
		balanceStore:   idx.balanceStore,
		baseHeight:     idx.baseHeight,
		baseHash:       idx.baseHash,
		height:         idx.height,
		hash:           idx.hash,
		pillarsByHash:  make(map[types.Hash]PillarInfoRecord, len(idx.pillarsByHash)),
		activePillars:  make(map[string]*activePillarState, len(idx.activePillars)),
		backerToPillar: make(map[types.Address]string, len(idx.backerToPillar)),
		pillarBackers:  make(map[string]map[types.Address]struct{}, len(idx.pillarBackers)),
		znnBalances:    make(map[types.Address]common.Uint256, len(idx.znnBalances)),
		history:        make([]delegationUndoBlock, len(idx.history)),
		recentHashes:   slices.Clone(idx.recentHashes),
		snapshots:      make(map[uint64]*delegationSnapshot, len(idx.snapshots)),
	}
	for k, v := range idx.pillarsByHash {
		c.pillarsByHash[k] = v
	}
	for k, v := range idx.activePillars {
		st := *v
		c.activePillars[k] = &st
	}
	for k, v := range idx.backerToPillar {
		c.backerToPillar[k] = v
	}
	for name, set := range idx.pillarBackers {
		cp := make(map[types.Address]struct{}, len(set))
		for a := range set {
			cp[a] = struct{}{}
		}
		c.pillarBackers[name] = cp
	}
	for k, v := range idx.znnBalances {
		c.znnBalances[k] = v
	}
	for k, v := range idx.snapshots {
		c.snapshots[k] = v
	}
	for i, blk := range idx.history {
		c.history[i] = delegationUndoBlock{height: blk.height, changes: slices.Clone(blk.changes)}
	}
	c.snap.Store(idx.snap.Load())
	return c
}

// ApplyPatchWithReader applies patch at height to the stage's private copy
// (same semantics and validation as DelegationIndex.ApplyPatchWithReader).
// On error the stage must be discarded.
func (s *DelegationStage) ApplyPatchWithReader(height uint64, patch *storage.Patch, r storage.KVReader) error {
	return s.work.ApplyPatchWithReader(height, patch, r)
}

// Identifier returns the frontier (Hash, Height) the stage has reached.
func (s *DelegationStage) Identifier() types.HashHeight {
	return s.work.Identifier()
}

// Publish atomically installs the staged state into the live index under
// idx.mu and publishes its frontier snapshot. It fails with ErrIndexOutOfSync
// (leaving the live index unchanged) if the live index moved off the stage's
// base after BeginStage. The stage must not be used after Publish.
func (s *DelegationStage) Publish() error {
	idx, w := s.idx, s.work
	if w.height == s.base.Height && w.hash == s.base.Hash {
		return nil
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if idx.height != s.base.Height || idx.hash != s.base.Hash {
		return fmt.Errorf("%w: delegation index moved to (%d,%s) before publishing stage on (%d,%s)",
			ErrIndexOutOfSync, idx.height, idx.hash, s.base.Height, s.base.Hash)
	}
	idx.baseHeight = w.baseHeight
	idx.baseHash = w.baseHash
	idx.height = w.height
	idx.hash = w.hash
	idx.pillarsByHash = w.pillarsByHash
	idx.activePillars = w.activePillars
	idx.backerToPillar = w.backerToPillar
	idx.pillarBackers = w.pillarBackers
	idx.znnBalances = w.znnBalances
	idx.history = w.history
	idx.recentHashes = w.recentHashes
	idx.snapshots = w.snapshots
	idx.snap.Store(w.snap.Load())
	s.work = nil
	return nil
}

// setPillarInfoLocked updates pillarsByHash[nameHash] and keeps activePillars
// (including summed weights of any pre-existing backers) in exact sync.
func (idx *DelegationIndex) setPillarInfoLocked(nameHash types.Hash, present bool, rec PillarInfoRecord) (snapChanged bool, err error) {
	prev, hadPrev := idx.pillarsByHash[nameHash]

	if !present {
		if !hadPrev {
			return false, nil
		}
		delete(idx.pillarsByHash, nameHash)
		if _, wasActive := idx.activePillars[prev.Name]; wasActive {
			delete(idx.activePillars, prev.Name)
			return true, nil
		}
		return false, nil
	}

	idx.pillarsByHash[nameHash] = rec

	if !rec.IsActive() {
		// Revoked pillar: remove from activePillars while leaving backerToPillar
		// & pillarBackers untouched (spec/06 §3.2 Revoke does not delete [0x04]).
		if _, wasActive := idx.activePillars[rec.Name]; wasActive {
			delete(idx.activePillars, rec.Name)
			return true, nil
		}
		return false, nil
	}

	// Active pillar: update existing entry or compute initial weight across existing backers.
	if cur, alreadyActive := idx.activePillars[rec.Name]; alreadyActive {
		if cur.producing != rec.BlockProducingAddress {
			cur.producing = rec.BlockProducingAddress
			return true, nil
		}
		return false, nil
	}

	weight := common.ZeroUint256()
	for backer := range idx.pillarBackers[rec.Name] {
		bal := idx.znnBalances[backer]
		if bal.IsZero() {
			continue
		}
		var overflow bool
		weight, overflow = weight.Add(bal)
		if overflow {
			// Restore pillarsByHash before returning error.
			if hadPrev {
				idx.pillarsByHash[nameHash] = prev
			} else {
				delete(idx.pillarsByHash, nameHash)
			}
			return false, fmt.Errorf("%w: activating pillar %q", ErrDelegationWeightOverflow, rec.Name)
		}
	}
	idx.activePillars[rec.Name] = &activePillarState{
		producing: rec.BlockProducingAddress,
		weight:    weight,
	}
	return true, nil
}

// setDelegationLocked updates backerToPillar[backer] and pillarBackers, shifting
// backer's ZNN balance off the previous active pillar (if any) and onto the new
// active pillar (if any). Handles first Delegate, re-delegation, and Undelegate.
func (idx *DelegationIndex) setDelegationLocked(backer types.Address, present bool, newPillar string) (snapChanged bool, err error) {
	oldPillar, hadPrev := idx.backerToPillar[backer]
	if !present && !hadPrev {
		return false, nil
	}
	if present && hadPrev && oldPillar == newPillar {
		return false, nil
	}

	bal := idx.znnBalances[backer]

	// Pre-check addition on new active pillar BEFORE mutating old pillar so
	// overflow leaves state strictly unchanged.
	var newActive *activePillarState
	var newAddedWeight common.Uint256
	if present {
		if ap, ok := idx.activePillars[newPillar]; ok {
			newActive = ap
			if !bal.IsZero() {
				var overflow bool
				newAddedWeight, overflow = ap.weight.Add(bal)
				if overflow {
					return false, fmt.Errorf("%w: delegating %s to %q", ErrDelegationWeightOverflow, backer, newPillar)
				}
			} else {
				newAddedWeight = ap.weight
			}
		}
	}

	// Remove from old pillar.
	if hadPrev {
		if oldAP, ok := idx.activePillars[oldPillar]; ok && !bal.IsZero() {
			next, underflow := oldAP.weight.Sub(bal)
			if underflow {
				return false, fmt.Errorf("%w: removing %s from %q", ErrDelegationWeightUnderflow, backer, oldPillar)
			}
			oldAP.weight = next
			snapChanged = true
		}
		if set := idx.pillarBackers[oldPillar]; set != nil {
			delete(set, backer)
			if len(set) == 0 {
				delete(idx.pillarBackers, oldPillar)
			}
		}
		delete(idx.backerToPillar, backer)
	}

	// Attach to new pillar.
	if present {
		idx.backerToPillar[backer] = newPillar
		set := idx.pillarBackers[newPillar]
		if set == nil {
			set = make(map[types.Address]struct{})
			idx.pillarBackers[newPillar] = set
		}
		set[backer] = struct{}{}
		if newActive != nil && !bal.IsZero() {
			newActive.weight = newAddedWeight
			snapChanged = true
		}
	}

	return snapChanged, nil
}

// setZnnBalanceLocked updates znnBalances[addr] (pruning zero balances) and
// applies the exact balance delta to addr's currently delegated active pillar.
func (idx *DelegationIndex) setZnnBalanceLocked(addr types.Address, newBal common.Uint256) (snapChanged bool, err error) {
	oldBal := idx.znnBalances[addr]
	if oldBal == newBal {
		return false, nil
	}

	var ap *activePillarState
	var nextWeight common.Uint256
	if pillarName, delegated := idx.backerToPillar[addr]; delegated {
		if activePillar, ok := idx.activePillars[pillarName]; ok {
			ap = activePillar
			switch newBal.Cmp(oldBal) {
			case 1:
				delta, _ := newBal.Sub(oldBal)
				var overflow bool
				nextWeight, overflow = ap.weight.Add(delta)
				if overflow {
					return false, fmt.Errorf("%w: crediting %s on %q", ErrDelegationWeightOverflow, addr, pillarName)
				}
			case -1:
				delta, _ := oldBal.Sub(newBal)
				var underflow bool
				nextWeight, underflow = ap.weight.Sub(delta)
				if underflow {
					return false, fmt.Errorf("%w: debiting %s on %q", ErrDelegationWeightUnderflow, addr, pillarName)
				}
			}
		}
	}

	if newBal.IsZero() {
		delete(idx.znnBalances, addr)
	} else {
		idx.znnBalances[addr] = newBal
	}
	if ap != nil {
		ap.weight = nextWeight
		return true, nil
	}
	return false, nil
}

// putCachedZnnBalance stores bal as addr's cached ZNN balance without touching
// any pillar weight, keeping the invariant that znnBalances never holds zero.
func putCachedZnnBalance(bals map[types.Address]common.Uint256, addr types.Address, bal common.Uint256) {
	if bal.IsZero() {
		delete(bals, addr)
	} else {
		bals[addr] = bal
	}
}

func (idx *DelegationIndex) replayUndoEntriesLocked(entries []delegationUndoEntry) bool {
	snapDirty := false
	for i := len(entries) - 1; i >= 0; i-- {
		u := entries[i]
		switch u.kind {
		case undoKindPillarInfo:
			if changed, _ := idx.setPillarInfoLocked(u.nameHash, u.hadPrev, u.prevPillar); changed {
				snapDirty = true
			}
		case undoKindDelegationInfo:
			if u.restorePrevBal {
				putCachedZnnBalance(idx.znnBalances, u.addr, u.prevBal)
			}
			if changed, _ := idx.setDelegationLocked(u.addr, u.hadPrev, u.prevPillarName); changed {
				snapDirty = true
			}
			if u.clearBalOnUndo {
				putCachedZnnBalance(idx.znnBalances, u.addr, u.prevBal)
			}
		case undoKindZnnBalance:
			bal := common.ZeroUint256()
			if u.hadPrev {
				bal = u.prevBal
			}
			if changed, _ := idx.setZnnBalanceLocked(u.addr, bal); changed {
				snapDirty = true
			}
		}
	}
	return snapDirty
}

func (idx *DelegationIndex) recordRecentHashAndPruneLocked(height uint64, hash types.Hash) {
	if hash != types.ZeroHash {
		idx.recentHashes = append(idx.recentHashes, delegationHeightHash{height: height, hash: hash})
	}

	// Enforce bounded undo history & snapshot window while advancing baseHeight/baseHash
	// monotonically so RollbackTo below the pruned window fails closed with ErrDelegationRollbackBelowBase.
	if height > idx.undoWindow {
		cutoff := height - idx.undoWindow
		if cutoff > idx.baseHeight {
			oldBase := idx.baseHeight
			idx.baseHash = idx.lookupHashLocked(cutoff)
			idx.baseHeight = cutoff

			dropHist := 0
			for dropHist < len(idx.history) && idx.history[dropHist].height <= cutoff {
				dropHist++
			}
			if dropHist > 0 {
				copy(idx.history, idx.history[dropHist:])
				clear(idx.history[len(idx.history)-dropHist:])
				idx.history = idx.history[:len(idx.history)-dropHist]
			}

			dropHash := 0
			for dropHash < len(idx.recentHashes) && idx.recentHashes[dropHash].height <= cutoff {
				dropHash++
			}
			if dropHash > 0 {
				copy(idx.recentHashes, idx.recentHashes[dropHash:])
				idx.recentHashes = idx.recentHashes[:len(idx.recentHashes)-dropHash]
			}

			if cutoff-oldBase <= uint64(len(idx.snapshots)) {
				for h := oldBase; h < cutoff; h++ {
					delete(idx.snapshots, h)
				}
			} else {
				for h := range idx.snapshots {
					if h < cutoff {
						delete(idx.snapshots, h)
					}
				}
			}
		}
	}
}

func (idx *DelegationIndex) lookupHashLocked(height uint64) types.Hash {
	if height == idx.baseHeight {
		return idx.baseHash
	}
	for i := len(idx.recentHashes) - 1; i >= 0; i-- {
		if idx.recentHashes[i].height == height {
			return idx.recentHashes[i].hash
		}
		if idx.recentHashes[i].height < height {
			break
		}
	}
	return types.ZeroHash
}

func (idx *DelegationIndex) unwindLocked(targetHeight uint64) {
	oldHeight := idx.height
	snapDirty := false
	for len(idx.history) > 0 && idx.history[len(idx.history)-1].height > targetHeight {
		blk := idx.history[len(idx.history)-1]
		idx.history[len(idx.history)-1] = delegationUndoBlock{}
		idx.history = idx.history[:len(idx.history)-1]
		if idx.replayUndoEntriesLocked(blk.changes) {
			snapDirty = true
		}
	}

	for len(idx.recentHashes) > 0 && idx.recentHashes[len(idx.recentHashes)-1].height > targetHeight {
		idx.recentHashes = idx.recentHashes[:len(idx.recentHashes)-1]
	}

	if oldHeight > targetHeight {
		if oldHeight-targetHeight <= uint64(len(idx.snapshots)) {
			for h := targetHeight + 1; h <= oldHeight; h++ {
				delete(idx.snapshots, h)
			}
		} else {
			for h := range idx.snapshots {
				if h > targetHeight {
					delete(idx.snapshots, h)
				}
			}
		}
	}

	restoredHash := idx.lookupHashLocked(targetHeight)
	idx.height = targetHeight
	idx.hash = restoredHash
	var restoredSnap *delegationSnapshot
	if snapDirty {
		restoredSnap = newDelegationSnapshot(targetHeight, restoredHash, idx.activePillars)
	} else {
		prevSnap := idx.snap.Load()
		restoredSnap = &delegationSnapshot{
			height:      targetHeight,
			hash:        restoredHash,
			delegations: prevSnap.delegations,
		}
	}
	if targetHeight > 0 && restoredHash != types.ZeroHash {
		idx.snapshots[targetHeight] = restoredSnap
	}
	idx.snap.Store(restoredSnap)
}

// RollbackTo rewinds all delegation, pillar, and ZNN balance mutations applied
// above targetHeight and atomically publishes the restored frontier snapshot.
//
// If targetHeight < BaseHeight(), fails closed with ErrDelegationRollbackBelowBase
// without mutating index state; callers should use RollbackToView or RebuildFromStore.
func (idx *DelegationIndex) RollbackTo(targetHeight uint64) error {
	idx.mu.Lock()
	defer idx.mu.Unlock()

	if targetHeight < idx.baseHeight {
		return fmt.Errorf("%w: target=%d < base=%d", ErrDelegationRollbackBelowBase, targetHeight, idx.baseHeight)
	}
	if targetHeight >= idx.height {
		return nil
	}
	idx.unwindLocked(targetHeight)
	return nil
}

// RollbackToView synchronizes idx to view's committed frontier (Height, Hash).
// Fast-unwinds via per-height undo history ONLY when view.Height >= BaseHeight()
// and view.Hash matches idx's verified recorded hash at view.Height, falling
// back transparently to RebuildFromStore(view) on unverified or divergent forks.
func (idx *DelegationIndex) RollbackToView(view *storage.FrontierView) error {
	if view == nil {
		return storage.ErrClosed
	}
	if view.Height == 0 {
		return idx.RebuildFromStore(view)
	}

	idx.mu.Lock()
	if view.Height == idx.height && view.Hash != types.ZeroHash && view.Hash == idx.hash {
		idx.mu.Unlock()
		return nil
	}
	if view.Height >= idx.baseHeight && view.Height < idx.height {
		knownHash := idx.lookupHashLocked(view.Height)
		if knownHash != types.ZeroHash && knownHash == view.Hash {
			idx.unwindLocked(view.Height)
			idx.mu.Unlock()
			return nil
		}
	}
	idx.mu.Unlock()

	return idx.RebuildFromStore(view)
}

// RebuildFromStore scans all PillarContract pillarInfo/delegationInfo entries
// and MomentumStore [0x08] ZNN balances from a committed FrontierView snapshot
// and atomically replaces idx state, anchoring BaseHeight to view.Height and
// frontier hash to view.Hash.
func (idx *DelegationIndex) RebuildFromStore(view *storage.FrontierView) error {
	if view == nil {
		return storage.ErrClosed
	}
	return idx.rebuildFromReaderWithHash(view, view.Height, view.Hash)
}

// RebuildFromReader scans r at height and atomically replaces idx state,
// anchoring BaseHeight to height and reading [0x00] for the frontier hash.
func (idx *DelegationIndex) RebuildFromReader(r storage.KVReader, height uint64) error {
	if r == nil {
		return storage.ErrClosed
	}
	var frontierHash types.Hash
	if height > 0 {
		raw, closer, err := r.Get([]byte{KeyFrontierIdentifier})
		if err == nil {
			hh, decErr := nom.DecodeHashHeightProto(raw)
			closeErr := closer.Close()
			if closeErr != nil {
				return closeErr
			}
			if decErr == nil && hh.Height == height {
				frontierHash = hh.Hash
			}
		} else {
			if closer != nil {
				_ = closer.Close()
			}
			if !errors.Is(err, storage.ErrNotFound) {
				return err
			}
		}
	}
	return idx.rebuildFromReaderWithHash(r, height, frontierHash)
}

func (idx *DelegationIndex) rebuildFromReaderWithHash(r storage.KVReader, height uint64, hash types.Hash) error {
	if height == 0 {
		idx.Reset()
		return nil
	}

	pillarsByHash := make(map[types.Hash]PillarInfoRecord)
	activePillars := make(map[string]*activePillarState)
	backerToPillar := make(map[types.Address]string)
	pillarBackers := make(map[string]map[types.Address]struct{})
	znnBalances := make(map[types.Address]common.Uint256)

	// 1. Scan [0x03] || PillarContract[20] || [0x04] || [0x01] -> pillarInfo.
	pPref := nomPillarInfoPrefix()
	pIter, err := r.NewIter(pPref[:], storage.PrefixUpperBound(pPref[:]))
	if err != nil {
		return err
	}
	for ok := pIter.First(); ok; ok = pIter.Next() {
		nameHash, valid := parseNomPillarInfoKey(pIter.Key())
		if !valid {
			continue
		}
		rec, decErr := DecodePillarInfo(pIter.Value())
		if decErr != nil {
			_ = pIter.Close()
			return decErr
		}
		if crypto.SHA3256([]byte(rec.Name)) != nameHash {
			_ = pIter.Close()
			return fmt.Errorf("%w: pillar key hash mismatch for %q", ErrInvalidPillarRecord, rec.Name)
		}
		pillarsByHash[nameHash] = rec
		if rec.IsActive() {
			activePillars[rec.Name] = &activePillarState{
				producing: rec.BlockProducingAddress,
				weight:    common.ZeroUint256(),
			}
		}
	}
	pIterErr := pIter.Error()
	pCloseErr := pIter.Close()
	if pIterErr != nil {
		return pIterErr
	}
	if pCloseErr != nil {
		return pCloseErr
	}

	// 2. Scan [0x03] || PillarContract[20] || [0x04] || [0x04] -> delegationInfo.
	dPref := nomDelegationInfoPrefix()
	dIter, err := r.NewIter(dPref[:], storage.PrefixUpperBound(dPref[:]))
	if err != nil {
		return err
	}
	for ok := dIter.First(); ok; ok = dIter.Next() {
		backer, valid := parseNomDelegationInfoKey(dIter.Key())
		if !valid {
			continue
		}
		pName, decErr := DecodeDelegationInfo(dIter.Value())
		if decErr != nil {
			_ = dIter.Close()
			return decErr
		}
		backerToPillar[backer] = pName
		set := pillarBackers[pName]
		if set == nil {
			set = make(map[types.Address]struct{})
			pillarBackers[pName] = set
		}
		set[backer] = struct{}{}
	}
	dIterErr := dIter.Error()
	dCloseErr := dIter.Close()
	if dIterErr != nil {
		return dIterErr
	}
	if dCloseErr != nil {
		return dCloseErr
	}

	// 3. Load [0x08] || addr[20] -> 32B padded ZNN balances and accumulate active
	// pillar weights. When balanceStore is attached, strictly scope to delegating
	// addresses via point lookups (O(backers), 0 RAM for non-delegating holders).
	idx.mu.RLock()
	scoped := idx.balanceStore != nil
	idx.mu.RUnlock()

	if scoped {
		for backer, pName := range backerToPillar {
			bal, balErr := readZnnBalanceFromReader(r, backer)
			if balErr != nil {
				return balErr
			}
			if bal.IsZero() {
				continue
			}
			znnBalances[backer] = bal
			if ap, active := activePillars[pName]; active {
				next, overflow := ap.weight.Add(bal)
				if overflow {
					return fmt.Errorf("%w: rebuild pillar %q", ErrDelegationWeightOverflow, pName)
				}
				ap.weight = next
			}
		}
	} else {
		zPref := []byte{PrefixMomentumZnnBalance}
		zIter, err := r.NewIter(zPref, storage.PrefixUpperBound(zPref))
		if err != nil {
			return err
		}
		for ok := zIter.First(); ok; ok = zIter.Next() {
			addr, valid := parseNomZnnBalanceKey(zIter.Key())
			if !valid {
				continue
			}
			bal, decErr := decodeZnnBalance32(zIter.Value())
			if decErr != nil {
				_ = zIter.Close()
				return decErr
			}
			if bal.IsZero() {
				continue
			}
			znnBalances[addr] = bal
			if pName, delegated := backerToPillar[addr]; delegated {
				if ap, active := activePillars[pName]; active {
					next, overflow := ap.weight.Add(bal)
					if overflow {
						_ = zIter.Close()
						return fmt.Errorf("%w: rebuild pillar %q", ErrDelegationWeightOverflow, pName)
					}
					ap.weight = next
				}
			}
		}
		zIterErr := zIter.Error()
		zCloseErr := zIter.Close()
		if zIterErr != nil {
			return zIterErr
		}
		if zCloseErr != nil {
			return zCloseErr
		}
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()
	if !scoped && idx.balanceStore != nil {
		// SetBalanceStore attached a store while this unscoped scan ran
		// unlocked: scope the result now, or publishing it would undo the
		// attach's pruning and cache every non-delegator again (LUP-139).
		pruneNonDelegatorBalances(znnBalances, backerToPillar)
	}
	idx.baseHeight = height
	idx.baseHash = hash
	idx.height = height
	idx.hash = hash
	idx.pillarsByHash = pillarsByHash
	idx.activePillars = activePillars
	idx.backerToPillar = backerToPillar
	idx.pillarBackers = pillarBackers
	idx.znnBalances = znnBalances
	idx.history = nil
	idx.recentHashes = nil
	rebuiltSnap := newDelegationSnapshot(height, hash, activePillars)
	idx.snapshots = make(map[uint64]*delegationSnapshot, 1)
	if height > 0 && hash != types.ZeroHash {
		idx.snapshots[height] = rebuiltSnap
	}
	idx.snap.Store(rebuiltSnap)
	return nil
}
