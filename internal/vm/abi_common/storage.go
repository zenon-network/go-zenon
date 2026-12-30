package abi_common

import (
	"encoding/binary"
	"fmt"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// Shared ABICommon storage key prefixes inside contract [0x04] storage (spec/06 §1.2).
const (
	PrefixRewardDeposit        byte = 0x80 // [0x80] || address[20]
	PrefixLastUpdate           byte = 0x81 // [0x81]
	PrefixQsrDeposit           byte = 0x82 // [0x82] || address[20]
	PrefixLastEpochUpdate      byte = 0x83 // [0x83]
	PrefixRewardDepositHistory byte = 0x84 // [0x84] || address[20] || le_u64(epoch) (LITTLE-ENDIAN!)
	PrefixPillarVote           byte = 0x85 // [0x85] || id[32] || SHA3_256(name)[0..20]
	PrefixVotableHash          byte = 0x86 // [0x86] || id[32]
	PrefixTimeChallengeInfo    byte = 0x87 // [0x87] || SHA3_256(methodName)[32]
	PrefixSecurityInfo         byte = 0x88 // [0x88]
)

// Default SecurityInfo delays when [0x88] is absent (spec/06 §1.2).
const (
	DefaultAdministratorDelay uint64 = 17_280
	DefaultSoftDelay          uint64 = 8_640
)

// Canonical 4-byte FIPS-202 SHA3-256 selectors for shared methods (spec/06 §1.3, §4, spec/07 §1).
var (
	SelectorCollectReward = [4]byte{0xaf, 0x43, 0xd3, 0xf0} // CollectReward()
	SelectorDepositQsr    = [4]byte{0xd4, 0x95, 0x77, 0xf4} // DepositQsr()
	SelectorWithdrawQsr   = [4]byte{0xb3, 0xd6, 0x58, 0xfd} // WithdrawQsr()
	SelectorUpdate        = [4]byte{0x20, 0x09, 0x3e, 0xa6} // Update()
	SelectorDonate        = [4]byte{0xcb, 0x7f, 0x8b, 0x2a} // Donate()
	SelectorTokenMint     = [4]byte{0xcd, 0x70, 0xf9, 0xbc} // Mint(tokenStandard,uint256,address)
	SelectorTokenBurn     = vmerr.TokenBurnSelector         // Burn() = 0x3395ab94
)

const commonABISchemaJSON = `[
	{"type":"function","name":"CollectReward","inputs":[]},
	{"type":"function","name":"DepositQsr","inputs":[]},
	{"type":"function","name":"WithdrawQsr","inputs":[]},
	{"type":"function","name":"Update","inputs":[]},
	{"type":"function","name":"Donate","inputs":[]},
	{"type":"function","name":"Mint","inputs":[
		{"name":"tokenStandard","type":"tokenStandard"},
		{"name":"amount","type":"uint256"},
		{"name":"receiveAddress","type":"address"}
	]},
	{"type":"function","name":"Burn","inputs":[]},
	{"type":"variable","name":"rewardDeposit","inputs":[
		{"name":"znn","type":"uint256"},
		{"name":"qsr","type":"uint256"}
	]},
	{"type":"variable","name":"lastUpdate","inputs":[
		{"name":"height","type":"uint64"}
	]},
	{"type":"variable","name":"qsrDeposit","inputs":[
		{"name":"qsr","type":"uint256"}
	]},
	{"type":"variable","name":"lastEpochUpdate","inputs":[
		{"name":"lastEpoch","type":"int64"}
	]},
	{"type":"variable","name":"rewardDepositHistory","inputs":[
		{"name":"znn","type":"uint256"},
		{"name":"qsr","type":"uint256"}
	]},
	{"type":"variable","name":"pillarVote","inputs":[
		{"name":"id","type":"hash"},
		{"name":"name","type":"string"},
		{"name":"vote","type":"uint8"}
	]},
	{"type":"variable","name":"votableHash","inputs":[
		{"name":"exists","type":"bool"}
	]},
	{"type":"variable","name":"timeChallengeInfo","inputs":[
		{"name":"methodName","type":"string"},
		{"name":"paramsHash","type":"hash"},
		{"name":"challengeStartHeight","type":"uint64"}
	]},
	{"type":"variable","name":"securityInfo","inputs":[
		{"name":"guardians","type":"address[]"},
		{"name":"guardiansVotes","type":"address[]"},
		{"name":"administratorDelay","type":"uint64"},
		{"name":"softDelay","type":"uint64"}
	]}
]`

var commonABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(commonABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("abi_common: invalid static ABI schema: %v", err))
	}
	return parsed
})

// CommonABI returns the immutable parsed ABI for shared ABICommon methods and
// storage variables (0x80..0x88).
func CommonABI() abi.ABI {
	return commonABIOnce()
}

// PackCollectReward returns the canonical 4-byte ABI encoding of CollectReward().
func PackCollectReward() []byte {
	b := SelectorCollectReward
	return b[:]
}

// PackDepositQsr returns the canonical 4-byte ABI encoding of DepositQsr().
func PackDepositQsr() []byte {
	b := SelectorDepositQsr
	return b[:]
}

// PackWithdrawQsr returns the canonical 4-byte ABI encoding of WithdrawQsr().
func PackWithdrawQsr() []byte {
	b := SelectorWithdrawQsr
	return b[:]
}

// PackUpdate returns the canonical 4-byte ABI encoding of Update().
func PackUpdate() []byte {
	b := SelectorUpdate
	return b[:]
}

// PackDonate returns the canonical 4-byte ABI encoding of Donate() (0xcb7f8b2a).
func PackDonate() []byte {
	b := SelectorDonate
	return b[:]
}

// PackTokenBurn returns the canonical 4-byte ABI encoding of Token.Burn() (0x3395ab94).
func PackTokenBurn() []byte {
	b := SelectorTokenBurn
	return b[:]
}

// PackTokenMint packs a canonical Token.Mint(tokenStandard, uint256, address) call
// (selector 0xcd70f9bc + 96 bytes of ABI-encoded arguments).
func PackTokenMint(zts types.ZenonTokenStandard, amount common.Uint256, receiveAddr types.Address) ([]byte, error) {
	packed, err := CommonABI().PackMethod("Mint", zts, amount, receiveAddr)
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	return packed, nil
}

// -----------------------------------------------------------------------------
// Storage Key Builders (spec/06 §1.2)
// -----------------------------------------------------------------------------

// RewardDepositKey builds [0x80] || addr[20] (21 bytes).
func RewardDepositKey(addr types.Address) [1 + types.AddressSize]byte {
	var k [1 + types.AddressSize]byte
	k[0] = PrefixRewardDeposit
	copy(k[1:], addr[:])
	return k
}

// LastUpdateKey returns the 1-byte singleton key [0x81].
func LastUpdateKey() [1]byte {
	return [1]byte{PrefixLastUpdate}
}

// QsrDepositKey builds [0x82] || addr[20] (21 bytes).
func QsrDepositKey(addr types.Address) [1 + types.AddressSize]byte {
	var k [1 + types.AddressSize]byte
	k[0] = PrefixQsrDeposit
	copy(k[1:], addr[:])
	return k
}

// LastEpochUpdateKey returns the 1-byte singleton key [0x83].
func LastEpochUpdateKey() [1]byte {
	return [1]byte{PrefixLastEpochUpdate}
}

// RewardDepositHistoryKey builds [0x84] || addr[20] || le_u64(epoch) (29 bytes).
// CRITICAL CONSENSUS RULE (spec/06 §1.2, spec/10 §3 #6): epoch is encoded in
// LITTLE-ENDIAN uint64 order.
func RewardDepositHistoryKey(addr types.Address, epoch uint64) [1 + types.AddressSize + 8]byte {
	var k [1 + types.AddressSize + 8]byte
	k[0] = PrefixRewardDepositHistory
	copy(k[1:1+types.AddressSize], addr[:])
	binary.LittleEndian.PutUint64(k[1+types.AddressSize:], epoch)
	return k
}

// PillarVoteKey builds [0x85] || id[32] || SHA3_256(name)[0..20] (53 bytes).
func PillarVoteKey(id types.Hash, name string) [1 + types.HashSize + 20]byte {
	var k [1 + types.HashSize + 20]byte
	k[0] = PrefixPillarVote
	copy(k[1:1+types.HashSize], id[:])
	nameHash := crypto.SHA3256([]byte(name))
	copy(k[1+types.HashSize:], nameHash[:20])
	return k
}

// PillarVotePrefix builds [0x85] || id[32] (33 bytes) for iterating all votes on id.
func PillarVotePrefix(id types.Hash) [1 + types.HashSize]byte {
	var k [1 + types.HashSize]byte
	k[0] = PrefixPillarVote
	copy(k[1:], id[:])
	return k
}

// VotableHashKey builds [0x86] || id[32] (33 bytes).
func VotableHashKey(id types.Hash) [1 + types.HashSize]byte {
	var k [1 + types.HashSize]byte
	k[0] = PrefixVotableHash
	copy(k[1:], id[:])
	return k
}

// TimeChallengeKey builds [0x87] || SHA3_256(methodName)[32] (33 bytes).
func TimeChallengeKey(methodName string) [1 + types.HashSize]byte {
	var k [1 + types.HashSize]byte
	k[0] = PrefixTimeChallengeInfo
	h := crypto.SHA3256([]byte(methodName))
	copy(k[1:], h[:])
	return k
}

// SecurityInfoKey returns the 1-byte singleton key [0x88].
func SecurityInfoKey() [1]byte {
	return [1]byte{PrefixSecurityInfo}
}

// -----------------------------------------------------------------------------
// Typed Storage Variables & CRUD Helpers (0x80..0x88)
// -----------------------------------------------------------------------------

// RewardDeposit represents [0x80] || addr -> rewardDeposit(uint256 znn, uint256 qsr).
type RewardDeposit struct {
	Address types.Address
	Znn     common.Uint256
	Qsr     common.Uint256
}

// GetRewardDeposit loads [0x80] || addr, defaulting to (0, 0) when absent.
func GetRewardDeposit(ctx VmContext, addr types.Address) (*RewardDeposit, error) {
	k := RewardDepositKey(addr)
	raw, ok, err := getStorageRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	dep := &RewardDeposit{Address: addr}
	if !ok {
		return dep, nil
	}
	if err := CommonABI().UnpackVariable(dep, "rewardDeposit", raw); err != nil {
		return nil, err
	}
	return dep, nil
}

// SaveRewardDeposit encodes and writes [0x80] || dep.Address (even when Znn == 0 && Qsr == 0).
func SaveRewardDeposit(ctx VmContext, dep *RewardDeposit) error {
	packed, err := CommonABI().PackVariable("rewardDeposit", dep.Znn, dep.Qsr)
	if err != nil {
		return err
	}
	k := RewardDepositKey(dep.Address)
	return ctx.SetStorage(k[:], packed)
}

// DeleteRewardDeposit deletes [0x80] || addr.
func DeleteRewardDeposit(ctx VmContext, addr types.Address) error {
	k := RewardDepositKey(addr)
	return ctx.DeleteStorage(k[:])
}

// LastUpdate represents [0x81] -> lastUpdate(uint64 height).
type LastUpdate struct {
	Height uint64
}

// GetLastUpdate loads [0x81], defaulting to Height = 0 when absent.
func GetLastUpdate(ctx VmContext) (*LastUpdate, error) {
	k := LastUpdateKey()
	raw, ok, err := getStorageRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	lu := &LastUpdate{}
	if !ok {
		return lu, nil
	}
	if err := CommonABI().UnpackVariable(lu, "lastUpdate", raw); err != nil {
		return nil, err
	}
	return lu, nil
}

// SaveLastUpdate writes [0x81] -> lastUpdate(height).
func SaveLastUpdate(ctx VmContext, height uint64) error {
	packed, err := CommonABI().PackVariable("lastUpdate", height)
	if err != nil {
		return err
	}
	k := LastUpdateKey()
	return ctx.SetStorage(k[:], packed)
}

// QsrDeposit represents [0x82] || addr -> qsrDeposit(uint256 qsr).
type QsrDeposit struct {
	Address types.Address
	Qsr     common.Uint256
}

// GetQsrDeposit loads [0x82] || addr, defaulting to Qsr = 0 when absent.
func GetQsrDeposit(ctx VmContext, addr types.Address) (*QsrDeposit, error) {
	k := QsrDepositKey(addr)
	raw, ok, err := getStorageRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	dep := &QsrDeposit{Address: addr}
	if !ok {
		return dep, nil
	}
	if err := CommonABI().UnpackVariable(dep, "qsrDeposit", raw); err != nil {
		return nil, err
	}
	return dep, nil
}

// SaveQsrDeposit writes [0x82] || addr -> qsrDeposit(qsr).
func SaveQsrDeposit(ctx VmContext, addr types.Address, qsr common.Uint256) error {
	packed, err := CommonABI().PackVariable("qsrDeposit", qsr)
	if err != nil {
		return err
	}
	k := QsrDepositKey(addr)
	return ctx.SetStorage(k[:], packed)
}

// DeleteQsrDeposit deletes [0x82] || addr.
func DeleteQsrDeposit(ctx VmContext, addr types.Address) error {
	k := QsrDepositKey(addr)
	return ctx.DeleteStorage(k[:])
}

// LastEpochUpdate represents [0x83] -> lastEpochUpdate(int64 lastEpoch).
// Default when absent is LastEpoch = -1 (spec/06 §1.2).
type LastEpochUpdate struct {
	LastEpoch int64
}

// GetLastEpochUpdate loads [0x83], defaulting to LastEpoch = -1 when absent.
func GetLastEpochUpdate(ctx VmContext) (*LastEpochUpdate, error) {
	k := LastEpochUpdateKey()
	raw, ok, err := getStorageRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	le := &LastEpochUpdate{LastEpoch: -1}
	if !ok {
		return le, nil
	}
	if err := CommonABI().UnpackVariable(le, "lastEpochUpdate", raw); err != nil {
		return nil, err
	}
	return le, nil
}

// SaveLastEpochUpdate writes [0x83] -> lastEpochUpdate(lastEpoch).
func SaveLastEpochUpdate(ctx VmContext, lastEpoch int64) error {
	packed, err := CommonABI().PackVariable("lastEpochUpdate", lastEpoch)
	if err != nil {
		return err
	}
	k := LastEpochUpdateKey()
	return ctx.SetStorage(k[:], packed)
}

// RewardDepositHistory represents [0x84] || addr || le_u64(epoch) ->
// rewardDepositHistory(uint256 znn, uint256 qsr).
type RewardDepositHistory struct {
	Address types.Address
	Epoch   uint64
	Znn     common.Uint256
	Qsr     common.Uint256
}

// GetRewardDepositHistory loads [0x84] || addr || le_u64(epoch), defaulting to (0, 0).
func GetRewardDepositHistory(ctx VmContext, addr types.Address, epoch uint64) (*RewardDepositHistory, error) {
	k := RewardDepositHistoryKey(addr, epoch)
	raw, ok, err := getStorageRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	h := &RewardDepositHistory{Address: addr, Epoch: epoch}
	if !ok {
		return h, nil
	}
	if err := CommonABI().UnpackVariable(h, "rewardDepositHistory", raw); err != nil {
		return nil, err
	}
	return h, nil
}

// SaveRewardDepositHistory writes [0x84] || h.Address || le_u64(h.Epoch).
func SaveRewardDepositHistory(ctx VmContext, h *RewardDepositHistory) error {
	packed, err := CommonABI().PackVariable("rewardDepositHistory", h.Znn, h.Qsr)
	if err != nil {
		return err
	}
	k := RewardDepositHistoryKey(h.Address, h.Epoch)
	return ctx.SetStorage(k[:], packed)
}

// PillarVote represents [0x85] || id || SHA3_256(name)[0..20] ->
// pillarVote(hash id, string name, uint8 vote).
type PillarVote struct {
	Id   types.Hash
	Name string
	Vote uint8
}

// GetPillarVote loads [0x85] || id || SHA3_256(name)[0..20], returning
// vmerr.ErrDataNonExistent when absent (spec/06 §1.2).
func GetPillarVote(ctx VmContext, id types.Hash, name string) (*PillarVote, error) {
	k := PillarVoteKey(id, name)
	raw, ok, err := getStorageRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	pv := &PillarVote{}
	if err := CommonABI().UnpackVariable(pv, "pillarVote", raw); err != nil {
		return nil, err
	}
	return pv, nil
}

// SavePillarVote writes [0x85] || v.Id || SHA3_256(v.Name)[0..20].
func SavePillarVote(ctx VmContext, v *PillarVote) error {
	packed, err := CommonABI().PackVariable("pillarVote", v.Id, v.Name, v.Vote)
	if err != nil {
		return err
	}
	k := PillarVoteKey(v.Id, v.Name)
	return ctx.SetStorage(k[:], packed)
}

// DeletePillarVote deletes [0x85] || id || SHA3_256(name)[0..20].
func DeletePillarVote(ctx VmContext, id types.Hash, name string) error {
	k := PillarVoteKey(id, name)
	return ctx.DeleteStorage(k[:])
}

// VotableHash represents [0x86] || id -> votableHash(bool exists).
type VotableHash struct {
	Id     types.Hash
	Exists bool
}

// GetVotableHash loads [0x86] || id, returning vmerr.ErrDataNonExistent when absent.
func GetVotableHash(ctx VmContext, id types.Hash) (*VotableHash, error) {
	k := VotableHashKey(id)
	raw, ok, err := getStorageRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	vh := &VotableHash{Id: id}
	if err := CommonABI().UnpackVariable(vh, "votableHash", raw); err != nil {
		return nil, err
	}
	return vh, nil
}

// SaveVotableHash writes [0x86] || id -> votableHash(true) (spec/06 §1.2).
func SaveVotableHash(ctx VmContext, id types.Hash) error {
	packed, err := CommonABI().PackVariable("votableHash", true)
	if err != nil {
		return err
	}
	k := VotableHashKey(id)
	return ctx.SetStorage(k[:], packed)
}

// DeleteVotableHash deletes [0x86] || id.
func DeleteVotableHash(ctx VmContext, id types.Hash) error {
	k := VotableHashKey(id)
	return ctx.DeleteStorage(k[:])
}

// TimeChallengeInfo represents [0x87] || SHA3_256(methodName)[32] ->
// timeChallengeInfo(string methodName, hash paramsHash, uint64 challengeStartHeight).
type TimeChallengeInfo struct {
	MethodName           string
	ParamsHash           types.Hash
	ChallengeStartHeight uint64
}

// GetTimeChallengeInfo loads [0x87] || SHA3_256(methodName), returning (nil, nil)
// when absent (spec/06 §1.2).
func GetTimeChallengeInfo(ctx VmContext, methodName string) (*TimeChallengeInfo, error) {
	k := TimeChallengeKey(methodName)
	raw, ok, err := getStorageRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	tc := &TimeChallengeInfo{}
	if err := CommonABI().UnpackVariable(tc, "timeChallengeInfo", raw); err != nil {
		return nil, err
	}
	return tc, nil
}

// SaveTimeChallengeInfo writes [0x87] || SHA3_256(tc.MethodName).
func SaveTimeChallengeInfo(ctx VmContext, tc *TimeChallengeInfo) error {
	packed, err := CommonABI().PackVariable("timeChallengeInfo", tc.MethodName, tc.ParamsHash, tc.ChallengeStartHeight)
	if err != nil {
		return err
	}
	k := TimeChallengeKey(tc.MethodName)
	return ctx.SetStorage(k[:], packed)
}

// SecurityInfo represents [0x88] ->
// securityInfo(address[] guardians, address[] guardiansVotes, uint64 administratorDelay, uint64 softDelay).
type SecurityInfo struct {
	Guardians          []types.Address
	GuardiansVotes     []types.Address
	AdministratorDelay uint64
	SoftDelay          uint64
}

// DefaultSecurityInfo returns the canonical default SecurityInfo when [0x88] is absent:
// ([], [], 17280, 8640) (spec/06 §1.2).
func DefaultSecurityInfo(params *common.ProtocolParams) *SecurityInfo {
	adminDelay := DefaultAdministratorDelay
	softDelay := DefaultSoftDelay
	if params != nil {
		cfg := params.Config()
		if cfg.DefaultAdministratorDelayMomentum > 0 {
			adminDelay = cfg.DefaultAdministratorDelayMomentum
		}
		if cfg.DefaultSoftDelayMomentum > 0 {
			softDelay = cfg.DefaultSoftDelayMomentum
		}
	}
	return &SecurityInfo{
		Guardians:          []types.Address{},
		GuardiansVotes:     []types.Address{},
		AdministratorDelay: adminDelay,
		SoftDelay:          softDelay,
	}
}

// GetSecurityInfo loads [0x88], defaulting to ([], [], 17280, 8640) when absent.
func GetSecurityInfo(ctx VmContext) (*SecurityInfo, error) {
	k := SecurityInfoKey()
	raw, ok, err := getStorageRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return DefaultSecurityInfo(ctx.Params()), nil
	}
	si := &SecurityInfo{}
	if err := CommonABI().UnpackVariable(si, "securityInfo", raw); err != nil {
		return nil, err
	}
	if si.Guardians == nil {
		si.Guardians = []types.Address{}
	}
	if si.GuardiansVotes == nil {
		si.GuardiansVotes = []types.Address{}
	}
	return si, nil
}

// SaveSecurityInfo writes [0x88] -> securityInfo(...).
func SaveSecurityInfo(ctx VmContext, si *SecurityInfo) error {
	guardians := si.Guardians
	if guardians == nil {
		guardians = []types.Address{}
	}
	votes := si.GuardiansVotes
	if votes == nil {
		votes = []types.Address{}
	}
	packed, err := CommonABI().PackVariable("securityInfo", guardians, votes, si.AdministratorDelay, si.SoftDelay)
	if err != nil {
		return err
	}
	k := SecurityInfoKey()
	return ctx.SetStorage(k[:], packed)
}
