// Package pillar implements the PillarContract embedded contract
// (z1qxemdeddedxpyllarxxxxxxxxxxxxxxxsy3fmg) per spec/06 §3.
package pillar

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// PillarType enumerates Pillar registration types (spec/06 §3.1).
const (
	PillarTypeLegacy uint8 = 1
	PillarTypeNormal uint8 = 2
)

// PillarContract storage key prefixes inside [0x04] (spec/06 §3.1).
// CRITICAL ENDIANNESS RULE (spec/06 §3.1, spec/10 §3 #6):
//   - 0x05 pillarEpochHistory uses LITTLE-ENDIAN uint64 epoch + raw unhashed name.
//   - 0x06 pillarEpochTerms   uses BIG-ENDIAN    uint64 effectiveEpoch + SHA3_256(name).
const (
	PrefixPillarInfo          byte = 0x01 // [0x01] || SHA3_256(name)[32] (33B)
	PrefixProducingPillarName byte = 0x02 // [0x02] || producingAddr[20] (21B, never deleted)
	PrefixLegacyPillarEntry   byte = 0x03 // [0x03] || keyIdHash[32] (33B, deleted when 0)
	PrefixDelegationInfo      byte = 0x04 // [0x04] || backerAddr[20] (21B, deleted on Undelegate)
	PrefixPillarEpochHistory  byte = 0x05 // [0x05] || le_u64(epoch) || raw_bytes(name)
	PrefixPillarEpochTerms    byte = 0x06 // [0x06] || SHA3_256(name)[32] || be_u64(effectiveEpoch) (41B)
)

// Canonical 4-byte FIPS-202 SHA3-256 method selectors for PillarContract (spec/06 §3.1).
var (
	SelectorRegister       = [4]byte{0x64, 0x4d, 0xe9, 0x27} // Register(string,address,address,uint8,uint8)
	SelectorRegisterLegacy = [4]byte{0xe4, 0x58, 0x82, 0x07} // RegisterLegacy(string,address,address,uint8,uint8,string,string)
	SelectorUpdatePillar   = [4]byte{0xde, 0x0a, 0xe3, 0x4b} // UpdatePillar(string,address,address,uint8,uint8)
	SelectorRevoke         = [4]byte{0x95, 0x63, 0x13, 0x06} // Revoke(string)
	SelectorDelegate       = [4]byte{0x7c, 0x2d, 0x5d, 0x6e} // Delegate(string)
	SelectorUndelegate     = [4]byte{0x7e, 0x89, 0x52, 0xc8} // Undelegate()
	SelectorDepositQsr     = abi_common.SelectorDepositQsr   // 0xd49577f4
	SelectorWithdrawQsr    = abi_common.SelectorWithdrawQsr  // 0xb3d658fd
	SelectorCollectReward  = abi_common.SelectorCollectReward
	SelectorUpdate         = abi_common.SelectorUpdate
)

const (
	swapSigHeader       = "Zenon secp256k1 signature:" // 26 bytes = 0x1a
	legacyPillarMsgPref = "ZNN swap retrieve legacy pillar "
)

var pillarNameRegex = regexp.MustCompile(`^([a-zA-Z0-9]+[-._]?)*[a-zA-Z0-9]$`)

const pillarABISchemaJSON = `[
	{"type":"function","name":"Register","inputs":[
		{"name":"name","type":"string"},
		{"name":"producerAddress","type":"address"},
		{"name":"rewardAddress","type":"address"},
		{"name":"giveBlockRewardPercentage","type":"uint8"},
		{"name":"giveDelegateRewardPercentage","type":"uint8"}
	]},
	{"type":"function","name":"RegisterLegacy","inputs":[
		{"name":"name","type":"string"},
		{"name":"producerAddress","type":"address"},
		{"name":"rewardAddress","type":"address"},
		{"name":"giveBlockRewardPercentage","type":"uint8"},
		{"name":"giveDelegateRewardPercentage","type":"uint8"},
		{"name":"publicKey","type":"string"},
		{"name":"signature","type":"string"}
	]},
	{"type":"function","name":"UpdatePillar","inputs":[
		{"name":"name","type":"string"},
		{"name":"producerAddress","type":"address"},
		{"name":"rewardAddress","type":"address"},
		{"name":"giveBlockRewardPercentage","type":"uint8"},
		{"name":"giveDelegateRewardPercentage","type":"uint8"}
	]},
	{"type":"function","name":"Revoke","inputs":[
		{"name":"name","type":"string"}
	]},
	{"type":"function","name":"Delegate","inputs":[
		{"name":"name","type":"string"}
	]},
	{"type":"function","name":"Undelegate","inputs":[]},
	{"type":"function","name":"DepositQsr","inputs":[]},
	{"type":"function","name":"WithdrawQsr","inputs":[]},
	{"type":"function","name":"CollectReward","inputs":[]},
	{"type":"function","name":"Update","inputs":[]},
	{"type":"variable","name":"pillarInfo","inputs":[
		{"name":"name","type":"string"},
		{"name":"blockProducingAddress","type":"address"},
		{"name":"rewardWithdrawAddress","type":"address"},
		{"name":"stakeAddress","type":"address"},
		{"name":"amount","type":"uint256"},
		{"name":"registrationTime","type":"int64"},
		{"name":"revokeTime","type":"int64"},
		{"name":"giveBlockRewardPercentage","type":"uint8"},
		{"name":"giveDelegateRewardPercentage","type":"uint8"},
		{"name":"pillarType","type":"uint8"}
	]},
	{"type":"variable","name":"producingPillarName","inputs":[
		{"name":"name","type":"string"}
	]},
	{"type":"variable","name":"LegacyPillarEntry","inputs":[
		{"name":"pillarCount","type":"uint8"}
	]},
	{"type":"variable","name":"delegationInfo","inputs":[
		{"name":"name","type":"string"}
	]},
	{"type":"variable","name":"pillarEpochHistory","inputs":[
		{"name":"giveBlockRewardPercentage","type":"uint8"},
		{"name":"giveDelegateRewardPercentage","type":"uint8"},
		{"name":"producedBlockNum","type":"int32"},
		{"name":"expectedBlockNum","type":"int32"},
		{"name":"weight","type":"uint256"}
	]},
	{"type":"variable","name":"pillarEpochTerms","inputs":[
		{"name":"giveBlockRewardPercentage","type":"uint8"},
		{"name":"giveDelegateRewardPercentage","type":"uint8"}
	]}
]`

var pillarABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(pillarABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("pillar: invalid static ABI schema: %v", err))
	}
	return parsed
})

// ABI returns the immutable parsed ABI for PillarContract.
func ABI() abi.ABI {
	return pillarABIOnce()
}

// -----------------------------------------------------------------------------
// Storage Key Builders (spec/06 §3.1)
// -----------------------------------------------------------------------------

// PillarInfoKey builds [0x01] || SHA3_256(name)[32] (33 bytes).
func PillarInfoKey(name string) [1 + types.HashSize]byte {
	var k [1 + types.HashSize]byte
	k[0] = PrefixPillarInfo
	h := crypto.SHA3256([]byte(name))
	copy(k[1:], h[:])
	return k
}

// ProducingPillarNameKey builds [0x02] || producingAddr[20] (21 bytes).
func ProducingPillarNameKey(producingAddr types.Address) [1 + types.AddressSize]byte {
	var k [1 + types.AddressSize]byte
	k[0] = PrefixProducingPillarName
	copy(k[1:], producingAddr[:])
	return k
}

// LegacyPillarEntryKey builds [0x03] || keyIdHash[32] (33 bytes).
func LegacyPillarEntryKey(keyIdHash types.Hash) [1 + types.HashSize]byte {
	var k [1 + types.HashSize]byte
	k[0] = PrefixLegacyPillarEntry
	copy(k[1:], keyIdHash[:])
	return k
}

// DelegationInfoKey builds [0x04] || backerAddr[20] (21 bytes).
func DelegationInfoKey(backer types.Address) [1 + types.AddressSize]byte {
	var k [1 + types.AddressSize]byte
	k[0] = PrefixDelegationInfo
	copy(k[1:], backer[:])
	return k
}

// PillarEpochHistoryKey builds [0x05] || le_u64(epoch) || raw_bytes(name).
// CRITICAL CONSENSUS RULE (spec/06 §3.1): epoch is LITTLE-ENDIAN uint64 and
// name is appended as raw unhashed bytes.
func PillarEpochHistoryKey(epoch uint64, name string) []byte {
	k := make([]byte, 1+8+len(name))
	k[0] = PrefixPillarEpochHistory
	binary.LittleEndian.PutUint64(k[1:9], epoch)
	copy(k[9:], name)
	return k
}

// PillarEpochTermsPrefix builds [0x06] || SHA3_256(name)[32] (33 bytes).
func PillarEpochTermsPrefix(name string) [1 + types.HashSize]byte {
	var k [1 + types.HashSize]byte
	k[0] = PrefixPillarEpochTerms
	h := crypto.SHA3256([]byte(name))
	copy(k[1:], h[:])
	return k
}

// PillarEpochTermsKey builds [0x06] || SHA3_256(name)[32] || be_u64(effectiveEpoch) (41 bytes).
// CRITICAL CONSENSUS RULE (spec/06 §3.1): effectiveEpoch is BIG-ENDIAN uint64
// and name is hashed with SHA3-256.
func PillarEpochTermsKey(name string, effectiveEpoch uint64) [1 + types.HashSize + 8]byte {
	var k [1 + types.HashSize + 8]byte
	k[0] = PrefixPillarEpochTerms
	h := crypto.SHA3256([]byte(name))
	copy(k[1:1+types.HashSize], h[:])
	binary.BigEndian.PutUint64(k[1+types.HashSize:], effectiveEpoch)
	return k
}

// -----------------------------------------------------------------------------
// Typed Storage Records & CRUD Helpers (spec/06 §3.1)
// -----------------------------------------------------------------------------

// PillarInfo represents [0x01] || SHA3_256(name) -> pillarInfo(...).
type PillarInfo struct {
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
func (p *PillarInfo) IsActive() bool {
	return p != nil && p.RevokeTime == 0
}

// LegacyPillarEntry represents [0x03] || keyIdHash -> LegacyPillarEntry(uint8 pillarCount).
type LegacyPillarEntry struct {
	KeyIdHash   types.Hash
	PillarCount uint8
}

// PillarEpochHistory represents [0x05] || le_u64(epoch) || raw_bytes(name) ->
// pillarEpochHistory(uint8,uint8,int32,int32,uint256).
type PillarEpochHistory struct {
	Name                         string
	Epoch                        uint64
	GiveBlockRewardPercentage    uint8
	GiveDelegateRewardPercentage uint8
	ProducedBlockNum             int32
	ExpectedBlockNum             int32
	Weight                       common.Uint256
}

// PillarEpochTerms represents [0x06] || SHA3_256(name) || be_u64(effectiveEpoch) ->
// pillarEpochTerms(uint8,uint8) (EpochRewardTermsSpork).
type PillarEpochTerms struct {
	Name                         string
	EffectiveEpoch               uint64
	GiveBlockRewardPercentage    uint8
	GiveDelegateRewardPercentage uint8
}

func getRaw(ctx abi_common.VmContext, key []byte) ([]byte, bool, error) {
	raw, err := ctx.GetStorage(key)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if len(raw) == 0 {
		return nil, false, nil
	}
	return raw, true, nil
}

// GetPillarInfo loads [0x01] || SHA3_256(name), returning vmerr.ErrDataNonExistent if absent.
func GetPillarInfo(ctx abi_common.VmContext, name string) (*PillarInfo, error) {
	k := PillarInfoKey(name)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	info := &PillarInfo{}
	if err := ABI().UnpackVariable(info, "pillarInfo", raw); err != nil {
		return nil, err
	}
	return info, nil
}

// GetPillarInfoFromStore loads [0x01] || SHA3_256(name) from a PillarContract
// AccountStore, returning vmerr.ErrDataNonExistent if absent.
func GetPillarInfoFromStore(pillarAS *chain.AccountStore, name string) (*PillarInfo, error) {
	if pillarAS == nil {
		return nil, vmerr.ErrDataNonExistent
	}
	k := PillarInfoKey(name)
	raw, ok, err := pillarAS.GetStorage(k[:])
	if err != nil {
		return nil, err
	}
	if !ok || len(raw) == 0 {
		return nil, vmerr.ErrDataNonExistent
	}
	info := &PillarInfo{}
	if err := ABI().UnpackVariable(info, "pillarInfo", raw); err != nil {
		return nil, err
	}
	return info, nil
}

func listActivePillars(newIter func(prefix []byte) (storage.KVIterator, error)) ([]*PillarInfo, error) {
	it, err := newIter([]byte{PrefixPillarInfo})
	if err != nil {
		return nil, err
	}
	var active []*PillarInfo
	for ok := it.First(); ok; ok = it.Next() {
		if len(it.Key()) != 1+types.HashSize {
			continue
		}
		info := &PillarInfo{}
		if decErr := ABI().UnpackVariable(info, "pillarInfo", it.Value()); decErr != nil {
			_ = it.Close()
			return nil, decErr
		}
		if info.IsActive() {
			active = append(active, info)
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
	return active, nil
}

// ListActivePillars scans [0x01] || SHA3_256(name) in ctx in ascending KV key
// order and returns all active (RevokeTime == 0) pillars.
func ListActivePillars(ctx abi_common.VmContext) ([]*PillarInfo, error) {
	if ctx == nil {
		return nil, vmerr.InternalError(errors.New("pillar: nil vm context"))
	}
	return listActivePillars(ctx.NewStorageIter)
}

// ListActivePillarsFromStore scans [0x01] || SHA3_256(name) from a PillarContract
// AccountStore in ascending KV key order and returns all active (RevokeTime == 0)
// pillars, matching go-zenon definition.GetPillarsList iteration order.
func ListActivePillarsFromStore(pillarAS *chain.AccountStore) ([]*PillarInfo, error) {
	if pillarAS == nil {
		return nil, nil
	}
	return listActivePillars(pillarAS.NewStorageIter)
}

// SavePillarInfo encodes and writes [0x01] || SHA3_256(info.Name).
func SavePillarInfo(ctx abi_common.VmContext, info *PillarInfo) error {
	packed, err := ABI().PackVariable(
		"pillarInfo",
		info.Name,
		info.BlockProducingAddress,
		info.RewardWithdrawAddress,
		info.StakeAddress,
		info.Amount,
		info.RegistrationTime,
		info.RevokeTime,
		info.GiveBlockRewardPercentage,
		info.GiveDelegateRewardPercentage,
		info.PillarType,
	)
	if err != nil {
		return err
	}
	k := PillarInfoKey(info.Name)
	return ctx.SetStorage(k[:], packed)
}

// GetProducingPillarName loads [0x02] || producingAddr, returning ("", false, nil) if absent.
func GetProducingPillarName(ctx abi_common.VmContext, producingAddr types.Address) (string, bool, error) {
	k := ProducingPillarNameKey(producingAddr)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil || !ok {
		return "", false, err
	}
	var name string
	if err := ABI().UnpackVariable(&name, "producingPillarName", raw); err != nil {
		return "", false, err
	}
	return name, true, nil
}

// SaveProducingPillarName writes [0x02] || producingAddr -> producingPillarName(name).
func SaveProducingPillarName(ctx abi_common.VmContext, producingAddr types.Address, name string) error {
	packed, err := ABI().PackVariable("producingPillarName", name)
	if err != nil {
		return err
	}
	k := ProducingPillarNameKey(producingAddr)
	return ctx.SetStorage(k[:], packed)
}

// GetLegacyPillarEntry loads [0x03] || keyIdHash, returning (nil, nil) if absent.
func GetLegacyPillarEntry(ctx abi_common.VmContext, keyIdHash types.Hash) (*LegacyPillarEntry, error) {
	k := LegacyPillarEntryKey(keyIdHash)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil || !ok {
		return nil, err
	}
	entry := &LegacyPillarEntry{KeyIdHash: keyIdHash}
	if err := ABI().UnpackVariable(entry, "LegacyPillarEntry", raw); err != nil {
		return nil, err
	}
	return entry, nil
}

// SaveLegacyPillarEntry writes [0x03] || keyIdHash, deleting the key when pillarCount == 0.
func SaveLegacyPillarEntry(ctx abi_common.VmContext, keyIdHash types.Hash, pillarCount uint8) error {
	k := LegacyPillarEntryKey(keyIdHash)
	if pillarCount == 0 {
		return ctx.DeleteStorage(k[:])
	}
	packed, err := ABI().PackVariable("LegacyPillarEntry", pillarCount)
	if err != nil {
		return err
	}
	return ctx.SetStorage(k[:], packed)
}

// GetDelegationInfo loads [0x04] || backer, returning vmerr.ErrDataNonExistent if absent.
func GetDelegationInfo(ctx abi_common.VmContext, backer types.Address) (string, error) {
	k := DelegationInfoKey(backer)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return "", err
	}
	if !ok {
		return "", vmerr.ErrDataNonExistent
	}
	var name string
	if err := ABI().UnpackVariable(&name, "delegationInfo", raw); err != nil {
		return "", err
	}
	return name, nil
}

// SaveDelegationInfo writes [0x04] || backer -> delegationInfo(name).
func SaveDelegationInfo(ctx abi_common.VmContext, backer types.Address, name string) error {
	packed, err := ABI().PackVariable("delegationInfo", name)
	if err != nil {
		return err
	}
	k := DelegationInfoKey(backer)
	return ctx.SetStorage(k[:], packed)
}

// DeleteDelegationInfo deletes [0x04] || backer.
func DeleteDelegationInfo(ctx abi_common.VmContext, backer types.Address) error {
	k := DelegationInfoKey(backer)
	return ctx.DeleteStorage(k[:])
}

// GetPillarEpochHistory loads [0x05] || le_u64(epoch) || raw_bytes(name).
func GetPillarEpochHistory(ctx abi_common.VmContext, epoch uint64, name string) (*PillarEpochHistory, error) {
	k := PillarEpochHistoryKey(epoch, name)
	raw, ok, err := getRaw(ctx, k)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	h := &PillarEpochHistory{Name: name, Epoch: epoch}
	if err := ABI().UnpackVariable(h, "pillarEpochHistory", raw); err != nil {
		return nil, err
	}
	return h, nil
}

// SavePillarEpochHistory writes [0x05] || le_u64(h.Epoch) || raw_bytes(h.Name).
func SavePillarEpochHistory(ctx abi_common.VmContext, h *PillarEpochHistory) error {
	packed, err := ABI().PackVariable(
		"pillarEpochHistory",
		h.GiveBlockRewardPercentage,
		h.GiveDelegateRewardPercentage,
		h.ProducedBlockNum,
		h.ExpectedBlockNum,
		h.Weight,
	)
	if err != nil {
		return err
	}
	return ctx.SetStorage(PillarEpochHistoryKey(h.Epoch, h.Name), packed)
}

// ListPillarEpochTerms returns all [0x06] || SHA3_256(name) || be_u64(eff) records
// for name in strictly ascending EffectiveEpoch order.
func ListPillarEpochTerms(ctx abi_common.VmContext, name string) ([]*PillarEpochTerms, error) {
	pref := PillarEpochTermsPrefix(name)
	it, err := ctx.NewStorageIter(pref[:])
	if err != nil {
		return nil, err
	}
	var out []*PillarEpochTerms
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) != 1+types.HashSize+8 {
			continue
		}
		eff := binary.BigEndian.Uint64(k[1+types.HashSize:])
		rec := &PillarEpochTerms{Name: name, EffectiveEpoch: eff}
		if decErr := ABI().UnpackVariable(rec, "pillarEpochTerms", it.Value()); decErr != nil {
			_ = it.Close()
			return nil, decErr
		}
		out = append(out, rec)
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return nil, iterErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return out, nil
}

// SavePillarEpochTerms writes [0x06] || SHA3_256(t.Name) || be_u64(t.EffectiveEpoch).
func SavePillarEpochTerms(ctx abi_common.VmContext, t *PillarEpochTerms) error {
	packed, err := ABI().PackVariable(
		"pillarEpochTerms",
		t.GiveBlockRewardPercentage,
		t.GiveDelegateRewardPercentage,
	)
	if err != nil {
		return err
	}
	k := PillarEpochTermsKey(t.Name, t.EffectiveEpoch)
	return ctx.SetStorage(k[:], packed)
}

// DeletePillarEpochTerms deletes [0x06] || SHA3_256(name) || be_u64(effectiveEpoch).
func DeletePillarEpochTerms(ctx abi_common.VmContext, name string, effectiveEpoch uint64) error {
	k := PillarEpochTermsKey(name, effectiveEpoch)
	return ctx.DeleteStorage(k[:])
}

// -----------------------------------------------------------------------------
// Validation, Cost, Revoke Window & Legacy Swap Signature Helpers (spec/06 §3.2)
// -----------------------------------------------------------------------------

// CheckPillarName validates 1 <= len(name) <= 40 and pillarNameRegex (spec/06 §3.2).
func CheckPillarName(name string, params *common.ProtocolParams) error {
	maxLen := abi_common.ResolveParams(params).Config().PillarNameMaxLength
	if len(name) == 0 || len(name) > maxLen || !pillarNameRegex.MatchString(name) {
		return vmerr.ErrInvalidName
	}
	return nil
}

// CheckRewardPercentages validates giveBlock <= 100 && giveDelegate <= 100.
func CheckRewardPercentages(giveBlock, giveDelegate uint8) error {
	if giveBlock > 100 || giveDelegate > 100 {
		return vmerr.ErrForbiddenParam
	}
	return nil
}

// GetPillarQsrCost computes the dynamic QSR registration cost BEFORE saving a
// new normal pillar: 150,000*10^8 + N_active_normal * 10,000*10^8 (spec/06 §3.2).
func GetPillarQsrCost(ctx abi_common.VmContext, params *common.ProtocolParams) (common.Uint256, error) {
	cfg := abi_common.ResolveParams(params).Config()
	active, err := ListActivePillars(ctx)
	if err != nil {
		return common.ZeroUint256(), err
	}
	var activeNormal uint64
	for _, info := range active {
		if info.PillarType == PillarTypeNormal {
			activeNormal++
		}
	}

	stepTotal, ov1 := cfg.PillarRegisterQsrStepAmount.Mul(common.FromUint64(activeNormal))
	total, ov2 := cfg.PillarRegisterQsrBaseAmount.Add(stepTotal)
	if ov1 || ov2 {
		return common.ZeroUint256(), errors.New("pillar: qsr cost overflow")
	}
	return total, nil
}

// PillarCanRevoke reports whether nowUnix falls in the 7-day revoke window at
// the end of a 90-day cycle: ((now - regTime) % 7,776,000) >= 7,171,200 (spec/06 §3.2).
func PillarCanRevoke(registrationTime, nowUnix int64, params *common.ProtocolParams) bool {
	if nowUnix < registrationTime {
		return false
	}
	cfg := abi_common.ResolveParams(params).Config()
	elapsed := nowUnix - registrationTime
	return (elapsed % cfg.PillarEpochLockTimeSec) >= cfg.PillarRevokeThresholdSec
}

// CheckSwapSignatureLegacyPillar verifies a RegisterLegacy (type 2) Bitcoin-style
// recoverable secp256k1 signature (accepting high-S) and returns keyIdHash =
// SHA256(RIPEMD160(SHA256(CompressPubkey33(pubKeyBytes)))) (spec/06 §3.2, spec/07 §2).
func CheckSwapSignatureLegacyPillar(sender types.Address, pubKeyStr, sigStr string) (types.Hash, error) {
	pubKeyBytes, err := base64.StdEncoding.DecodeString(pubKeyStr)
	if err != nil || len(pubKeyBytes) != 65 {
		return types.ZeroHash, vmerr.ErrInvalidB64Decode
	}
	sigBytes, err := base64.StdEncoding.DecodeString(sigStr)
	if err != nil {
		return types.ZeroHash, vmerr.ErrInvalidB64Decode
	}
	if len(sigBytes) != 65 {
		return types.ZeroHash, vmerr.ErrInvalidSignature
	}
	if sigBytes[0] < 31 || sigBytes[0] > 34 {
		return types.ZeroHash, vmerr.ErrInvalidSignature
	}

	body := legacyPillarMsgPref + pubKeyStr + " " + sender.String()
	preimage := make([]byte, 0, 1+len(swapSigHeader)+1+len(body))
	preimage = append(preimage, byte(len(swapSigHeader))) // 0x1a
	preimage = append(preimage, swapSigHeader...)
	preimage = append(preimage, uint8(len(body)&0xff))
	preimage = append(preimage, body...)

	h1 := sha256.Sum256(preimage)
	digest := sha256.Sum256(h1[:])

	var recSig [65]byte
	copy(recSig[0:64], sigBytes[1:65])
	recSig[64] = sigBytes[0] - 31

	recovered, err := crypto.RecoverPubkey(digest[:], recSig[:])
	if err != nil || !bytes.Equal(recovered[:], pubKeyBytes) {
		return types.ZeroHash, vmerr.ErrInvalidSignature
	}

	comp33, err := crypto.CompressPubkey(pubKeyBytes)
	if err != nil {
		return types.ZeroHash, vmerr.ErrInvalidSignature
	}
	h160 := crypto.Hash160(comp33[:])
	return types.Hash(sha256.Sum256(h160[:])), nil
}
