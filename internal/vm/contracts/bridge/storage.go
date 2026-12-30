// Package bridge implements the BridgeContract embedded contract
// (z1qxemdeddedxdrydgexxxxxxxxxxxxxxxmqgr0d) per spec/07 §5.
package bridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// BridgeContract storage key prefixes inside [0x04] (spec/07 §5.1).
const (
	PrefixWrapRequest      byte = 0x01 // [0x01] || ASCII_base10(MaxInt64 - creationMomentumHeight) || id[32] (52B)
	PrefixUnwrapRequest    byte = 0x02 // [0x02] || transactionHash[32] || be_u32(logIndex)[4] (37B)
	PrefixBridgeInfo       byte = 0x03 // [0x03] (1B singleton)
	PrefixOrchestratorInfo byte = 0x04 // [0x04] (1B singleton)
	PrefixNetworkInfo      byte = 0x05 // [0x05] || be_u32(networkClass)[4] || be_u32(chainId)[4] (9B)
	PrefixRequestPair      byte = 0x06 // [0x06] || id[32] (33B)
	PrefixFeeTokenPair     byte = 0x07 // [0x07] || zts[10] (11B)
)

// NetworkClass constants for HashByNetworkClass (spec/07 §5.2).
const (
	NetworkClassNoM uint32 = 1
	NetworkClassEVM uint32 = 2
)

// Canonical 4-byte FIPS-202 SHA3-256 method selectors for all 20 active
// BridgeContract methods (spec/07 §5.1). SetRedeemDelay (0xfd2411ec) is
// intentionally unwired and MUST return vmerr.ErrContractMethodNotFound.
var (
	SelectorWrapToken            = [4]byte{0x61, 0xd2, 0x24, 0xbc} // WrapToken(uint32,uint32,string)
	SelectorUpdateWrapRequest    = [4]byte{0xd4, 0xbb, 0x11, 0xc0} // UpdateWrapRequest(hash,string)
	SelectorSetNetwork           = [4]byte{0xe4, 0xf0, 0xc6, 0x39} // SetNetwork(uint32,uint32,string,string,string)
	SelectorRemoveNetwork        = [4]byte{0x3d, 0x36, 0xaa, 0xc1} // RemoveNetwork(uint32,uint32)
	SelectorSetTokenPair         = [4]byte{0xd5, 0x29, 0x24, 0x76} // SetTokenPair(uint32,uint32,tokenStandard,string,bool,bool,bool,uint256,uint32,uint32,string)
	SelectorSetNetworkMetadata   = [4]byte{0xeb, 0xea, 0x44, 0x02} // SetNetworkMetadata(uint32,uint32,string)
	SelectorRemoveTokenPair      = [4]byte{0xb4, 0x97, 0xbf, 0x39} // RemoveTokenPair(uint32,uint32,tokenStandard,string)
	SelectorHalt                 = [4]byte{0x72, 0x33, 0x4d, 0x21} // Halt(string)
	SelectorUnhalt               = [4]byte{0x3a, 0x16, 0xf2, 0x0e} // Unhalt()
	SelectorEmergency            = [4]byte{0xfa, 0x4b, 0xa1, 0x5f} // Emergency()
	SelectorChangeTssECDSAPubKey = [4]byte{0x15, 0xa0, 0xc6, 0x41} // ChangeTssECDSAPubKey(string,string,string)
	SelectorChangeAdministrator  = [4]byte{0x4f, 0x6b, 0xef, 0x7c} // ChangeAdministrator(address)
	SelectorProposeAdministrator = [4]byte{0x1c, 0xa3, 0x13, 0xbd} // ProposeAdministrator(address)
	SelectorSetAllowKeyGen       = [4]byte{0x4b, 0x9b, 0x3e, 0xcb} // SetAllowKeyGen(bool)
	SelectorSetBridgeMetadata    = [4]byte{0x96, 0xbe, 0x29, 0xe3} // SetBridgeMetadata(string)
	SelectorUnwrapToken          = [4]byte{0xb6, 0x06, 0x94, 0x01} // UnwrapToken(uint32,uint32,hash,uint32,address,string,uint256,string)
	SelectorRevokeUnwrapRequest  = [4]byte{0xfa, 0x7c, 0x7f, 0x3d} // RevokeUnwrapRequest(hash,uint32)
	SelectorRedeem               = [4]byte{0xd4, 0xe0, 0x6c, 0x79} // Redeem(hash,uint32)
	SelectorNominateGuardians    = [4]byte{0x68, 0x8a, 0xc6, 0x08} // NominateGuardians(address[])
	SelectorSetOrchestratorInfo  = [4]byte{0xee, 0xd6, 0x98, 0x56} // SetOrchestratorInfo(uint64,uint32,uint32,uint32)

	// SelectorSetRedeemDelay is exported only so callers/tests can assert that
	// BridgeContract intentionally leaves it unwired (ErrContractMethodNotFound).
	SelectorSetRedeemDelay = [4]byte{0xfd, 0x24, 0x11, 0xec} // SetRedeemDelay(uint64)
)

const bridgeABISchemaJSON = `[
	{"type":"function","name":"WrapToken","inputs":[
		{"name":"networkClass","type":"uint32"},
		{"name":"chainId","type":"uint32"},
		{"name":"toAddress","type":"string"}
	]},
	{"type":"function","name":"UpdateWrapRequest","inputs":[
		{"name":"id","type":"hash"},
		{"name":"signature","type":"string"}
	]},
	{"type":"function","name":"SetNetwork","inputs":[
		{"name":"networkClass","type":"uint32"},
		{"name":"chainId","type":"uint32"},
		{"name":"name","type":"string"},
		{"name":"contractAddress","type":"string"},
		{"name":"metadata","type":"string"}
	]},
	{"type":"function","name":"RemoveNetwork","inputs":[
		{"name":"networkClass","type":"uint32"},
		{"name":"chainId","type":"uint32"}
	]},
	{"type":"function","name":"SetTokenPair","inputs":[
		{"name":"networkClass","type":"uint32"},
		{"name":"chainId","type":"uint32"},
		{"name":"tokenStandard","type":"tokenStandard"},
		{"name":"tokenAddress","type":"string"},
		{"name":"bridgeable","type":"bool"},
		{"name":"redeemable","type":"bool"},
		{"name":"owned","type":"bool"},
		{"name":"minAmount","type":"uint256"},
		{"name":"feePercentage","type":"uint32"},
		{"name":"redeemDelay","type":"uint32"},
		{"name":"metadata","type":"string"}
	]},
	{"type":"function","name":"SetNetworkMetadata","inputs":[
		{"name":"networkClass","type":"uint32"},
		{"name":"chainId","type":"uint32"},
		{"name":"metadata","type":"string"}
	]},
	{"type":"function","name":"RemoveTokenPair","inputs":[
		{"name":"networkClass","type":"uint32"},
		{"name":"chainId","type":"uint32"},
		{"name":"tokenStandard","type":"tokenStandard"},
		{"name":"tokenAddress","type":"string"}
	]},
	{"type":"function","name":"Halt","inputs":[
		{"name":"signature","type":"string"}
	]},
	{"type":"function","name":"Unhalt","inputs":[]},
	{"type":"function","name":"Emergency","inputs":[]},
	{"type":"function","name":"ChangeTssECDSAPubKey","inputs":[
		{"name":"pubKey","type":"string"},
		{"name":"oldPubKeySignature","type":"string"},
		{"name":"newPubKeySignature","type":"string"}
	]},
	{"type":"function","name":"ChangeAdministrator","inputs":[
		{"name":"administrator","type":"address"}
	]},
	{"type":"function","name":"ProposeAdministrator","inputs":[
		{"name":"address","type":"address"}
	]},
	{"type":"function","name":"SetAllowKeyGen","inputs":[
		{"name":"allowKeyGen","type":"bool"}
	]},
	{"type":"function","name":"SetBridgeMetadata","inputs":[
		{"name":"metadata","type":"string"}
	]},
	{"type":"function","name":"UnwrapToken","inputs":[
		{"name":"networkClass","type":"uint32"},
		{"name":"chainId","type":"uint32"},
		{"name":"transactionHash","type":"hash"},
		{"name":"logIndex","type":"uint32"},
		{"name":"toAddress","type":"address"},
		{"name":"tokenAddress","type":"string"},
		{"name":"amount","type":"uint256"},
		{"name":"signature","type":"string"}
	]},
	{"type":"function","name":"RevokeUnwrapRequest","inputs":[
		{"name":"transactionHash","type":"hash"},
		{"name":"logIndex","type":"uint32"}
	]},
	{"type":"function","name":"Redeem","inputs":[
		{"name":"transactionHash","type":"hash"},
		{"name":"logIndex","type":"uint32"}
	]},
	{"type":"function","name":"NominateGuardians","inputs":[
		{"name":"guardiansAddress","type":"address[]"}
	]},
	{"type":"function","name":"SetOrchestratorInfo","inputs":[
		{"name":"windowSize","type":"uint64"},
		{"name":"keyGenThreshold","type":"uint32"},
		{"name":"confirmationsToFinality","type":"uint32"},
		{"name":"estimatedMomentumTime","type":"uint32"}
	]},
	{"type":"variable","name":"wrapRequest","inputs":[
		{"name":"networkClass","type":"uint32"},
		{"name":"chainId","type":"uint32"},
		{"name":"toAddress","type":"string"},
		{"name":"tokenStandard","type":"tokenStandard"},
		{"name":"tokenAddress","type":"string"},
		{"name":"amount","type":"uint256"},
		{"name":"fee","type":"uint256"},
		{"name":"signature","type":"string"},
		{"name":"creationMomentumHeight","type":"uint64"}
	]},
	{"type":"variable","name":"unwrapRequest","inputs":[
		{"name":"registrationMomentumHeight","type":"uint64"},
		{"name":"networkClass","type":"uint32"},
		{"name":"chainId","type":"uint32"},
		{"name":"toAddress","type":"address"},
		{"name":"tokenAddress","type":"string"},
		{"name":"tokenStandard","type":"tokenStandard"},
		{"name":"amount","type":"uint256"},
		{"name":"signature","type":"string"},
		{"name":"redeemed","type":"uint8"},
		{"name":"revoked","type":"uint8"}
	]},
	{"type":"variable","name":"bridgeInfo","inputs":[
		{"name":"administrator","type":"address"},
		{"name":"compressedTssECDSAPubKey","type":"string"},
		{"name":"decompressedTssECDSAPubKey","type":"string"},
		{"name":"allowKeyGen","type":"bool"},
		{"name":"halted","type":"bool"},
		{"name":"unhaltedAt","type":"uint64"},
		{"name":"unhaltDurationInMomentums","type":"uint64"},
		{"name":"tssNonce","type":"uint64"},
		{"name":"metadata","type":"string"}
	]},
	{"type":"variable","name":"orchestratorInfo","inputs":[
		{"name":"windowSize","type":"uint64"},
		{"name":"keyGenThreshold","type":"uint32"},
		{"name":"confirmationsToFinality","type":"uint32"},
		{"name":"estimatedMomentumTime","type":"uint32"},
		{"name":"allowKeyGenHeight","type":"uint64"}
	]},
	{"type":"variable","name":"networkInfo","inputs":[
		{"name":"networkClass","type":"uint32"},
		{"name":"id","type":"uint32"},
		{"name":"name","type":"string"},
		{"name":"contractAddress","type":"string"},
		{"name":"metadata","type":"string"},
		{"name":"tokenPairs","type":"bytes[]"}
	]},
	{"type":"variable","name":"tokenPair","inputs":[
		{"name":"tokenStandard","type":"tokenStandard"},
		{"name":"tokenAddress","type":"string"},
		{"name":"bridgeable","type":"bool"},
		{"name":"redeemable","type":"bool"},
		{"name":"owned","type":"bool"},
		{"name":"minAmount","type":"uint256"},
		{"name":"feePercentage","type":"uint32"},
		{"name":"redeemDelay","type":"uint32"},
		{"name":"metadata","type":"string"}
	]},
	{"type":"variable","name":"requestPair","inputs":[
		{"name":"creationMomentumHeight","type":"uint64"}
	]},
	{"type":"variable","name":"feeTokenPair","inputs":[
		{"name":"accumulatedFee","type":"uint256"}
	]},
	{"type":"variable","name":"haltMessage","inputs":[
		{"name":"action","type":"string"},
		{"name":"networkClass","type":"uint256"},
		{"name":"chainId","type":"uint256"},
		{"name":"tssNonce","type":"uint256"}
	]},
	{"type":"variable","name":"changeTssMessage","inputs":[
		{"name":"action","type":"string"},
		{"name":"networkClass","type":"uint256"},
		{"name":"chainId","type":"uint256"},
		{"name":"tssNonce","type":"uint256"},
		{"name":"pubKeyX","type":"uint256"}
	]}
]`

var bridgeABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(bridgeABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("bridge: invalid static ABI schema: %v", err))
	}
	return parsed
})

// ABI returns the immutable parsed ABI for BridgeContract.
func ABI() abi.ABI {
	return bridgeABIOnce()
}

// -----------------------------------------------------------------------------
// Storage Key Builders (spec/07 §5.1)
// -----------------------------------------------------------------------------

// WrapRequestKey builds [0x01] || ASCII_base10(int64(MaxInt64 - creationMomentumHeight)) || id[32]
// (52 bytes for canonical heights, yielding newest-first lexicographic order).
func WrapRequestKey(creationMomentumHeight uint64, id types.Hash) []byte {
	diff := int64(math.MaxInt64) - int64(creationMomentumHeight)
	ascii := strconv.FormatInt(diff, 10)
	k := make([]byte, 1+len(ascii)+types.HashSize)
	k[0] = PrefixWrapRequest
	copy(k[1:], ascii)
	copy(k[1+len(ascii):], id[:])
	return k
}

// UnwrapRequestKey builds [0x02] || transactionHash[32] || be_u32(logIndex)[4] (37 bytes).
func UnwrapRequestKey(txHash types.Hash, logIndex uint32) [1 + types.HashSize + 4]byte {
	var k [1 + types.HashSize + 4]byte
	k[0] = PrefixUnwrapRequest
	copy(k[1:1+types.HashSize], txHash[:])
	binary.BigEndian.PutUint32(k[1+types.HashSize:], logIndex)
	return k
}

// BridgeInfoKey returns the 1-byte singleton key [0x03].
func BridgeInfoKey() [1]byte { return [1]byte{PrefixBridgeInfo} }

// OrchestratorInfoKey returns the 1-byte singleton key [0x04].
func OrchestratorInfoKey() [1]byte { return [1]byte{PrefixOrchestratorInfo} }

// NetworkInfoKey builds [0x05] || be_u32(networkClass)[4] || be_u32(chainId)[4] (9 bytes).
func NetworkInfoKey(networkClass, chainID uint32) [9]byte {
	var k [9]byte
	k[0] = PrefixNetworkInfo
	binary.BigEndian.PutUint32(k[1:5], networkClass)
	binary.BigEndian.PutUint32(k[5:9], chainID)
	return k
}

// RequestPairKey builds [0x06] || id[32] (33 bytes).
func RequestPairKey(id types.Hash) [1 + types.HashSize]byte {
	var k [1 + types.HashSize]byte
	k[0] = PrefixRequestPair
	copy(k[1:], id[:])
	return k
}

// FeeTokenPairKey builds [0x07] || zts[10] (11 bytes).
func FeeTokenPairKey(zts types.ZenonTokenStandard) [1 + types.ZTSSize]byte {
	var k [1 + types.ZTSSize]byte
	k[0] = PrefixFeeTokenPair
	copy(k[1:], zts[:])
	return k
}

// -----------------------------------------------------------------------------
// Storage Structs & CRUD Helpers (spec/07 §5.1)
// -----------------------------------------------------------------------------

// WrapTokenRequest represents a [0x01] wrapRequest entry.
type WrapTokenRequest struct {
	Id                     types.Hash
	NetworkClass           uint32
	ChainId                uint32
	ToAddress              string
	TokenStandard          types.ZenonTokenStandard
	TokenAddress           string
	Amount                 common.Uint256
	Fee                    common.Uint256
	Signature              string
	CreationMomentumHeight uint64
}

// UnwrapTokenRequest represents a [0x02] unwrapRequest entry.
type UnwrapTokenRequest struct {
	TransactionHash            types.Hash
	LogIndex                   uint32
	RegistrationMomentumHeight uint64
	NetworkClass               uint32
	ChainId                    uint32
	ToAddress                  types.Address
	TokenAddress               string
	TokenStandard              types.ZenonTokenStandard
	Amount                     common.Uint256
	Signature                  string
	Redeemed                   uint8
	Revoked                    uint8
}

// BridgeInfo represents the [0x03] bridgeInfo singleton.
type BridgeInfo struct {
	Administrator              types.Address
	CompressedTssECDSAPubKey   string
	DecompressedTssECDSAPubKey string
	AllowKeyGen                bool
	Halted                     bool
	UnhaltedAt                 uint64
	UnhaltDurationInMomentums  uint64
	TssNonce                   uint64
	Metadata                   string
}

// OrchestratorInfo represents the [0x04] orchestratorInfo singleton.
type OrchestratorInfo struct {
	WindowSize              uint64
	KeyGenThreshold         uint32
	ConfirmationsToFinality uint32
	EstimatedMomentumTime   uint32
	AllowKeyGenHeight       uint64
}

// TokenPair represents an inner packed tokenPair inside networkInfo.tokenPairs.
type TokenPair struct {
	TokenStandard types.ZenonTokenStandard
	TokenAddress  string
	Bridgeable    bool
	Redeemable    bool
	Owned         bool
	MinAmount     common.Uint256
	FeePercentage uint32
	RedeemDelay   uint32
	Metadata      string
}

// NetworkInfo represents a [0x05] networkInfo entry.
type NetworkInfo struct {
	NetworkClass    uint32
	Id              uint32
	Name            string
	ContractAddress string
	Metadata        string
	TokenPairs      []TokenPair
}

type networkInfoRaw struct {
	NetworkClass    uint32
	Id              uint32
	Name            string
	ContractAddress string
	Metadata        string
	TokenPairs      [][]byte
}

// RequestPair represents a [0x06] requestPair index entry.
type RequestPair struct {
	Id                     types.Hash
	CreationMomentumHeight uint64
}

// FeeTokenPair represents a [0x07] feeTokenPair entry.
type FeeTokenPair struct {
	TokenStandard  types.ZenonTokenStandard
	AccumulatedFee common.Uint256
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

// DefaultBridgeInfo returns the canonical initial BridgeInfo when [0x03] is absent.
func DefaultBridgeInfo(params *common.ProtocolParams) *BridgeInfo {
	cfg := abi_common.ResolveParams(params).Config()
	return &BridgeInfo{
		Administrator:             types.Address(cfg.InitialBridgeAdministrator),
		UnhaltDurationInMomentums: cfg.DefaultUnhaltDurationMomentum,
		Metadata:                  "{}",
	}
}

// GetBridgeInfo loads [0x03], returning DefaultBridgeInfo when absent.
func GetBridgeInfo(ctx abi_common.VmContext) (*BridgeInfo, error) {
	k := BridgeInfoKey()
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return DefaultBridgeInfo(ctx.Params()), nil
	}
	bi := &BridgeInfo{}
	if err := ABI().UnpackVariable(bi, "bridgeInfo", raw); err != nil {
		return nil, err
	}
	return bi, nil
}

// SaveBridgeInfo encodes and writes [0x03].
func SaveBridgeInfo(ctx abi_common.VmContext, bi *BridgeInfo) error {
	packed, err := ABI().PackVariable(
		"bridgeInfo",
		bi.Administrator,
		bi.CompressedTssECDSAPubKey,
		bi.DecompressedTssECDSAPubKey,
		bi.AllowKeyGen,
		bi.Halted,
		bi.UnhaltedAt,
		bi.UnhaltDurationInMomentums,
		bi.TssNonce,
		bi.Metadata,
	)
	if err != nil {
		return err
	}
	k := BridgeInfoKey()
	return ctx.SetStorage(k[:], packed)
}

// GetOrchestratorInfo loads [0x04], defaulting to all-zero OrchestratorInfo when absent.
func GetOrchestratorInfo(ctx abi_common.VmContext) (*OrchestratorInfo, error) {
	k := OrchestratorInfoKey()
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return &OrchestratorInfo{}, nil
	}
	oi := &OrchestratorInfo{}
	if err := ABI().UnpackVariable(oi, "orchestratorInfo", raw); err != nil {
		return nil, err
	}
	return oi, nil
}

// SaveOrchestratorInfo encodes and writes [0x04].
func SaveOrchestratorInfo(ctx abi_common.VmContext, oi *OrchestratorInfo) error {
	packed, err := ABI().PackVariable(
		"orchestratorInfo",
		oi.WindowSize,
		oi.KeyGenThreshold,
		oi.ConfirmationsToFinality,
		oi.EstimatedMomentumTime,
		oi.AllowKeyGenHeight,
	)
	if err != nil {
		return err
	}
	k := OrchestratorInfoKey()
	return ctx.SetStorage(k[:], packed)
}

// GetNetworkInfo loads [0x05] || be_u32(class) || be_u32(chainID), returning
// vmerr.ErrUnknownNetwork when absent.
func GetNetworkInfo(ctx abi_common.VmContext, networkClass, chainID uint32) (*NetworkInfo, error) {
	k := NetworkInfoKey(networkClass, chainID)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrUnknownNetwork
	}
	var nr networkInfoRaw
	if err := ABI().UnpackVariable(&nr, "networkInfo", raw); err != nil {
		return nil, err
	}
	pairs := make([]TokenPair, len(nr.TokenPairs))
	for i, tpBytes := range nr.TokenPairs {
		if err := ABI().UnpackVariable(&pairs[i], "tokenPair", tpBytes); err != nil {
			return nil, err
		}
	}
	return &NetworkInfo{
		NetworkClass:    nr.NetworkClass,
		Id:              nr.Id,
		Name:            nr.Name,
		ContractAddress: nr.ContractAddress,
		Metadata:        nr.Metadata,
		TokenPairs:      pairs,
	}, nil
}

// SaveNetworkInfo encodes and writes [0x05] || be_u32(ni.NetworkClass) || be_u32(ni.Id).
func SaveNetworkInfo(ctx abi_common.VmContext, ni *NetworkInfo) error {
	tpBytes := make([][]byte, len(ni.TokenPairs))
	for i, tp := range ni.TokenPairs {
		enc, err := ABI().PackVariable(
			"tokenPair",
			tp.TokenStandard,
			tp.TokenAddress,
			tp.Bridgeable,
			tp.Redeemable,
			tp.Owned,
			tp.MinAmount,
			tp.FeePercentage,
			tp.RedeemDelay,
			tp.Metadata,
		)
		if err != nil {
			return err
		}
		tpBytes[i] = enc
	}
	packed, err := ABI().PackVariable(
		"networkInfo",
		ni.NetworkClass,
		ni.Id,
		ni.Name,
		ni.ContractAddress,
		ni.Metadata,
		tpBytes,
	)
	if err != nil {
		return err
	}
	k := NetworkInfoKey(ni.NetworkClass, ni.Id)
	return ctx.SetStorage(k[:], packed)
}

// DeleteNetworkInfo deletes [0x05] || be_u32(networkClass) || be_u32(chainID).
func DeleteNetworkInfo(ctx abi_common.VmContext, networkClass, chainID uint32) error {
	k := NetworkInfoKey(networkClass, chainID)
	return ctx.DeleteStorage(k[:])
}

// GetWrapTokenRequestById resolves [0x06] || id -> height and loads [0x01] || ... || id.
func GetWrapTokenRequestById(ctx abi_common.VmContext, id types.Hash) (*WrapTokenRequest, error) {
	pk := RequestPairKey(id)
	rawPair, ok, err := getRaw(ctx, pk[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	var rp RequestPair
	if err := ABI().UnpackVariable(&rp, "requestPair", rawPair); err != nil {
		return nil, err
	}
	wk := WrapRequestKey(rp.CreationMomentumHeight, id)
	rawReq, ok, err := getRaw(ctx, wk)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	req := &WrapTokenRequest{Id: id}
	if err := ABI().UnpackVariable(req, "wrapRequest", rawReq); err != nil {
		return nil, err
	}
	return req, nil
}

// SaveWrapTokenRequest writes both [0x01] || ASCII(MaxInt64-h) || id and [0x06] || id.
func SaveWrapTokenRequest(ctx abi_common.VmContext, req *WrapTokenRequest) error {
	packedReq, err := ABI().PackVariable(
		"wrapRequest",
		req.NetworkClass,
		req.ChainId,
		req.ToAddress,
		req.TokenStandard,
		req.TokenAddress,
		req.Amount,
		req.Fee,
		req.Signature,
		req.CreationMomentumHeight,
	)
	if err != nil {
		return err
	}
	if err := ctx.SetStorage(WrapRequestKey(req.CreationMomentumHeight, req.Id), packedReq); err != nil {
		return err
	}
	packedPair, err := ABI().PackVariable("requestPair", req.CreationMomentumHeight)
	if err != nil {
		return err
	}
	pk := RequestPairKey(req.Id)
	return ctx.SetStorage(pk[:], packedPair)
}

// ListWrapTokenRequests iterates all [0x01] wrap requests in canonical
// lexicographic key order (newest creationMomentumHeight first). Any entry
// that fails to decode fails the whole listing.
func ListWrapTokenRequests(ctx abi_common.VmContext) ([]*WrapTokenRequest, error) {
	var out []*WrapTokenRequest
	err := ScanWrapTokenRequests(context.Background(), ctx, func(id types.Hash, value []byte) error {
		req, err := DecodeWrapTokenRequest(id, value)
		if err != nil {
			return err
		}
		out = append(out, req)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ScanWrapTokenRequests walks every [0x01] wrap request entry in canonical
// lexicographic key order — exactly the entries, in exactly the order,
// ListWrapTokenRequests returns (newest creationMomentumHeight first) — and
// calls visit with the request id recovered from the key and the still
// packed value, so a reader that needs only some of the requests decodes
// only those with DecodeWrapTokenRequest. Keys too short to hold an id are
// skipped, as ListWrapTokenRequests skips them. value is only valid for the
// duration of the call.
//
// An entry with an empty value fails the walk, before visit sees it, with
// the error decoding it returns — the error ListWrapTokenRequests always
// returned for it — so every listing built on the walk fails on it whether
// or not it would have decoded that entry (upstream go-zenon's scanEntries
// likewise fails every wrap listing on an empty value).
//
// cctx is polled before the iterator is opened and before every entry; once
// it is cancelled or past its deadline the walk stops and returns
// cctx.Err(), even over an empty prefix. A nil cctx never cancels. The walk
// also stops at the first error visit returns and returns it.
func ScanWrapTokenRequests(cctx context.Context, ctx abi_common.VmContext, visit func(id types.Hash, value []byte) error) error {
	if cErr := scanCtxErr(cctx); cErr != nil {
		return cErr
	}
	it, err := ctx.NewStorageIter([]byte{PrefixWrapRequest})
	if err != nil {
		return err
	}
	for ok := it.First(); ok; ok = it.Next() {
		if cErr := scanCtxErr(cctx); cErr != nil {
			_ = it.Close()
			return cErr
		}
		k := it.Key()
		if len(k) < 1+types.HashSize {
			continue
		}
		var id types.Hash
		copy(id[:], k[len(k)-types.HashSize:])
		value := it.Value()
		if len(value) == 0 {
			_, dErr := DecodeWrapTokenRequest(id, value)
			if dErr == nil {
				dErr = errEmptyWrapRequestValue
			}
			_ = it.Close()
			return dErr
		}
		if vErr := visit(id, value); vErr != nil {
			_ = it.Close()
			return vErr
		}
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return iterErr
	}
	return closeErr
}

// scanCtxErr is cctx.Err(), or nil for a nil cctx.
func scanCtxErr(cctx context.Context) error {
	if cctx == nil {
		return nil
	}
	return cctx.Err()
}

// errEmptyWrapRequestValue fails a wrap request scan over an empty value
// should decoding it ever stop failing on its own.
var errEmptyWrapRequestValue = errors.New("bridge: empty wrap request value")

// DecodeWrapTokenRequest decodes one packed [0x01] value handed out by
// ScanWrapTokenRequests exactly as ListWrapTokenRequests decodes it.
func DecodeWrapTokenRequest(id types.Hash, value []byte) (*WrapTokenRequest, error) {
	req := &WrapTokenRequest{Id: id}
	if err := ABI().UnpackVariable(req, "wrapRequest", value); err != nil {
		return nil, err
	}
	return req, nil
}

// ScanUnwrapTokenRequests walks every [0x02] unwrap request entry in storage
// key order (ascending transaction hash, then log index) and calls visit
// with the transaction hash and log index recovered from the key and the
// still packed value. Keys shorter than [0x02] || hash[32] || u32[4] and
// entries with an empty value are skipped. value is only valid for the
// duration of the call. Iterator close errors are not reported.
//
// cctx is polled before the iterator is opened and before every entry; once
// it is cancelled or past its deadline the walk stops and returns
// cctx.Err(), even over an empty prefix. A nil cctx never cancels. The walk
// also stops at the first error visit returns and returns it.
func ScanUnwrapTokenRequests(cctx context.Context, ctx abi_common.VmContext, visit func(txHash types.Hash, logIndex uint32, value []byte) error) error {
	if cErr := scanCtxErr(cctx); cErr != nil {
		return cErr
	}
	it, err := ctx.NewStorageIter([]byte{PrefixUnwrapRequest})
	if err != nil {
		return err
	}
	defer it.Close()
	for it.First(); it.Valid(); it.Next() {
		if cErr := scanCtxErr(cctx); cErr != nil {
			return cErr
		}
		k := it.Key()
		if len(k) < 1+types.HashSize+4 || k[0] != PrefixUnwrapRequest {
			continue
		}
		val := it.Value()
		if len(val) == 0 {
			continue
		}
		var txHash types.Hash
		copy(txHash[:], k[1:1+types.HashSize])
		logIndex := binary.BigEndian.Uint32(k[1+types.HashSize : 1+types.HashSize+4])
		if vErr := visit(txHash, logIndex, val); vErr != nil {
			return vErr
		}
	}
	return it.Error()
}

// DecodeUnwrapTokenRequest decodes one packed [0x02] value handed out by
// ScanUnwrapTokenRequests exactly as GetUnwrapTokenRequest decodes it.
func DecodeUnwrapTokenRequest(txHash types.Hash, logIndex uint32, value []byte) (*UnwrapTokenRequest, error) {
	req := &UnwrapTokenRequest{
		TransactionHash: txHash,
		LogIndex:        logIndex,
	}
	if err := ABI().UnpackVariable(req, "unwrapRequest", value); err != nil {
		return nil, err
	}
	return req, nil
}

// GetUnwrapTokenRequest loads [0x02] || txHash || be_u32(logIndex), returning
// vmerr.ErrDataNonExistent when absent.
func GetUnwrapTokenRequest(ctx abi_common.VmContext, txHash types.Hash, logIndex uint32) (*UnwrapTokenRequest, error) {
	k := UnwrapRequestKey(txHash, logIndex)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	req := &UnwrapTokenRequest{
		TransactionHash: txHash,
		LogIndex:        logIndex,
	}
	if err := ABI().UnpackVariable(req, "unwrapRequest", raw); err != nil {
		return nil, err
	}
	return req, nil
}

// SaveUnwrapTokenRequest writes [0x02] || req.TransactionHash || be_u32(req.LogIndex).
func SaveUnwrapTokenRequest(ctx abi_common.VmContext, req *UnwrapTokenRequest) error {
	packed, err := ABI().PackVariable(
		"unwrapRequest",
		req.RegistrationMomentumHeight,
		req.NetworkClass,
		req.ChainId,
		req.ToAddress,
		req.TokenAddress,
		req.TokenStandard,
		req.Amount,
		req.Signature,
		req.Redeemed,
		req.Revoked,
	)
	if err != nil {
		return err
	}
	k := UnwrapRequestKey(req.TransactionHash, req.LogIndex)
	return ctx.SetStorage(k[:], packed)
}

// GetFeeTokenPair loads [0x07] || zts, defaulting to AccumulatedFee == 0 when absent.
func GetFeeTokenPair(ctx abi_common.VmContext, zts types.ZenonTokenStandard) (*FeeTokenPair, error) {
	k := FeeTokenPairKey(zts)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	fp := &FeeTokenPair{TokenStandard: zts}
	if !ok {
		return fp, nil
	}
	if err := ABI().UnpackVariable(fp, "feeTokenPair", raw); err != nil {
		return nil, err
	}
	return fp, nil
}

// SaveFeeTokenPair writes [0x07] || fp.TokenStandard.
func SaveFeeTokenPair(ctx abi_common.VmContext, fp *FeeTokenPair) error {
	packed, err := ABI().PackVariable("feeTokenPair", fp.AccumulatedFee)
	if err != nil {
		return err
	}
	k := FeeTokenPairKey(fp.TokenStandard)
	return ctx.SetStorage(k[:], packed)
}

// -----------------------------------------------------------------------------
// Validation, Readiness Gates & Cryptographic Preimage Helpers (spec/07 §5.2)
// -----------------------------------------------------------------------------

// IsHexAddress reports whether s is a valid 20-byte EVM hex address with
// optional "0x"/"0X" prefix (matching go-ethereum common.IsHexAddress).
func IsHexAddress(s string) bool {
	if len(s) >= 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		s = s[2:]
	}
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func decodeEVMAddress20(s string) ([20]byte, error) {
	var out [20]byte
	if !IsHexAddress(s) {
		return out, vmerr.ErrForbiddenParam
	}
	trimmed := s
	if len(trimmed) >= 2 && trimmed[0] == '0' && (trimmed[1] == 'x' || trimmed[1] == 'X') {
		trimmed = trimmed[2:]
	}
	raw, err := hex.DecodeString(trimmed)
	if err != nil || len(raw) != 20 {
		return out, vmerr.ErrForbiddenParam
	}
	copy(out[:], raw)
	return out, nil
}

// IsJSON reports whether s is valid JSON content (spec/03 §3.3, spec/07 §5.2).
func IsJSON(s string) bool {
	return jsonx.IsValidJSON(s)
}

// CheckOrchestratorInfoInitialized verifies all 4 orchestrator parameters in [0x04] are non-zero.
func CheckOrchestratorInfoInitialized(ctx abi_common.VmContext) (*OrchestratorInfo, error) {
	oi, err := GetOrchestratorInfo(ctx)
	if err != nil {
		return nil, err
	}
	if oi.WindowSize == 0 ||
		oi.KeyGenThreshold == 0 ||
		oi.ConfirmationsToFinality == 0 ||
		oi.EstimatedMomentumTime == 0 {
		return nil, vmerr.ErrOrchestratorNotInitialized
	}
	return oi, nil
}

// CanPerformAction enforces the exact 4-step Bridge readiness gate (spec/07 §5.2):
//  1. CompressedTssECDSAPubKey != "" && Administrator != ZeroAddress (ErrBridgeNotInitialized)
//  2. len(Guardians) >= MinGuardians (ErrSecurityNotInitialized)
//  3. !Halted && UnhaltedAt + UnhaltDurationInMomentums < frontierHeight (ErrBridgeHalted)
//  4. All 4 orchestrator fields != 0 (ErrOrchestratorNotInitialized)
func CanPerformAction(ctx abi_common.VmContext) (*BridgeInfo, error) {
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return nil, vmerr.ErrBridgeHalted
	}
	bi, err := GetBridgeInfo(ctx)
	if err != nil {
		return nil, err
	}
	if bi.CompressedTssECDSAPubKey == "" || bi.Administrator == types.ZeroAddress {
		return nil, vmerr.ErrBridgeNotInitialized
	}
	if _, err := abi_common.CheckSecurityInitialized(ctx); err != nil {
		return nil, err
	}
	if bi.Halted ||
		frontier.Height <= bi.UnhaltedAt ||
		frontier.Height-bi.UnhaltedAt <= bi.UnhaltDurationInMomentums {
		return nil, vmerr.ErrBridgeHalted
	}
	if _, err := CheckOrchestratorInfoInitialized(ctx); err != nil {
		return nil, err
	}
	return bi, nil
}

// HashByNetworkClass computes the canonical signing digest for networkClass:
//   - class == 1: SHA3-256(b)
//   - class == 2: Keccak256("\x19Ethereum Signed Message:\n32" || Keccak256(b))
func HashByNetworkClass(b []byte, networkClass uint32) (types.Hash, error) {
	switch networkClass {
	case NetworkClassNoM:
		return types.Hash(crypto.SHA3256(b)), nil
	case NetworkClassEVM:
		inner := crypto.Keccak256(b)
		prefix := []byte("\x19Ethereum Signed Message:\n32")
		return types.Hash(crypto.Keccak256(prefix, inner[:])), nil
	default:
		return types.ZeroHash, vmerr.ErrUnknownNetwork
	}
}

// WrapMessageHash builds the exact 224-byte Solidity abi.encode Wrap preimage
// and hashes it via HashByNetworkClass (spec/07 §5.2).
func WrapMessageHash(network *NetworkInfo, req *WrapTokenRequest) (types.Hash, error) {
	netAddr, err := decodeEVMAddress20(network.ContractAddress)
	if err != nil {
		return types.ZeroHash, err
	}
	toAddr, err := decodeEVMAddress20(req.ToAddress)
	if err != nil {
		return types.ZeroHash, err
	}
	tokAddr, err := decodeEVMAddress20(req.TokenAddress)
	if err != nil {
		return types.ZeroHash, err
	}
	netAmt, underflow := req.Amount.Sub(req.Fee)
	if underflow {
		return types.ZeroHash, vmerr.ErrInvalidTokenOrAmount
	}

	var buf [224]byte
	binary.BigEndian.PutUint32(buf[28:32], req.NetworkClass)
	binary.BigEndian.PutUint32(buf[60:64], req.ChainId)
	copy(buf[76:96], netAddr[:])
	copy(buf[96:128], req.Id[:])
	copy(buf[140:160], toAddr[:])
	copy(buf[172:192], tokAddr[:])
	amtBytes := netAmt.ToBytes32()
	copy(buf[192:224], amtBytes[:])

	return HashByNetworkClass(buf[:], req.NetworkClass)
}

// UnwrapMessageHash builds the exact 224-byte Solidity abi.encode Unwrap
// preimage and hashes it via HashByNetworkClass (spec/07 §5.2).
func UnwrapMessageHash(
	networkClass, chainID uint32,
	txHash types.Hash,
	logIndex uint32,
	toAddress types.Address,
	tokenAddress string,
	amount common.Uint256,
) (types.Hash, error) {
	tokAddr, err := decodeEVMAddress20(tokenAddress)
	if err != nil {
		return types.ZeroHash, err
	}

	var buf [224]byte
	binary.BigEndian.PutUint32(buf[28:32], networkClass)
	binary.BigEndian.PutUint32(buf[60:64], chainID)
	copy(buf[64:96], txHash[:])
	binary.BigEndian.PutUint32(buf[124:128], logIndex)
	copy(buf[140:160], toAddress[:])
	copy(buf[172:192], tokAddr[:])
	amtBytes := amount.ToBytes32()
	copy(buf[192:224], amtBytes[:])

	return HashByNetworkClass(buf[:], networkClass)
}

// HaltMessageHash computes SHA3-256(abi.encode("Halt", uint256(1), uint256(chainID), uint256(tssNonce))).
func HaltMessageHash(chainID, tssNonce uint64) (types.Hash, error) {
	encoded, err := ABI().PackVariable(
		"haltMessage",
		"Halt",
		common.FromUint64(1),
		common.FromUint64(chainID),
		common.FromUint64(tssNonce),
	)
	if err != nil {
		return types.ZeroHash, err
	}
	return types.Hash(crypto.SHA3256(encoded)), nil
}

// ChangeTssMessageHash computes SHA3-256(abi.encode("ChangeTssECDSAPubKey",
// uint256(1), uint256(chainID), uint256(tssNonce), uint256(pubKey33[1:33]))).
func ChangeTssMessageHash(chainID, tssNonce uint64, pubKey33 []byte) (types.Hash, error) {
	if len(pubKey33) != 33 {
		return types.ZeroHash, vmerr.ErrInvalidCompressedECDSAPubKeyLength
	}
	var x32 [32]byte
	copy(x32[:], pubKey33[1:33])
	encoded, err := ABI().PackVariable(
		"changeTssMessage",
		"ChangeTssECDSAPubKey",
		common.FromUint64(1),
		common.FromUint64(chainID),
		common.FromUint64(tssNonce),
		common.FromBytes32(x32),
	)
	if err != nil {
		return types.ZeroHash, err
	}
	return types.Hash(crypto.SHA3256(encoded)), nil
}

// verifyTSSSignatureDecompressed verifies a base64-encoded 65-byte recoverable
// secp256k1 signature against an uncompressed 65-byte public key over msgHash.
// Strictly requires len(expectedPub65) == 65 so 64-byte pre-DP leading-zero
// encodings and empty keys are rejected with ErrInvalidECDSASignature (P5-03).
func verifyTSSSignatureDecompressed(expectedPub65 []byte, sigB64 string, msgHash types.Hash) error {
	if len(expectedPub65) != 65 {
		return vmerr.ErrInvalidECDSASignature
	}
	sigBytes, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sigBytes) != 65 {
		return vmerr.ErrInvalidECDSASignature
	}
	rec65, err := crypto.RecoverPubkey(msgHash[:], sigBytes)
	if err != nil {
		return vmerr.ErrInvalidECDSASignature
	}
	if !bytes.Equal(rec65[:], expectedPub65) {
		return vmerr.ErrInvalidECDSASignature
	}
	return nil
}

// verifyTSSSignatureDecompressedB64 decodes the stored DecompressedTssECDSAPubKey
// base64 string and verifies sigB64 strictly against 65 uncompressed bytes (P5-03).
func verifyTSSSignatureDecompressedB64(decompressedPubB64, sigB64 string, msgHash types.Hash) error {
	pub65, err := base64.StdEncoding.DecodeString(decompressedPubB64)
	if err != nil || len(pub65) != 65 {
		return vmerr.ErrInvalidECDSASignature
	}
	return verifyTSSSignatureDecompressed(pub65, sigB64, msgHash)
}

func resolveChainID(ctx abi_common.VmContext, fallback *common.ProtocolParams) uint64 {
	if f := ctx.FrontierMomentum(); f != nil && f.ChainIdentifier != 0 {
		return f.ChainIdentifier
	}
	if p := ctx.Params(); p != nil {
		return p.ChainIdentifier()
	}
	return abi_common.ResolveParams(fallback).ChainIdentifier()
}

// -----------------------------------------------------------------------------
// SetTokenPairParam & Canonical TokenPairParam.Hash() (spec/07 §5.2)
// -----------------------------------------------------------------------------

// SetTokenPairParam holds the decoded arguments of Bridge.SetTokenPair.
type SetTokenPairParam struct {
	NetworkClass  uint32
	ChainId       uint32
	TokenStandard types.ZenonTokenStandard
	TokenAddress  string
	Bridgeable    bool
	Redeemable    bool
	Owned         bool
	MinAmount     common.Uint256
	FeePercentage uint32
	RedeemDelay   uint32
	Metadata      string
}

// Hash computes exact TokenPairParam.Hash() per spec/07 §5.2:
// SHA3-256(be_u32(NetworkClass) || be_u32(ChainId) || ZTS[10] || lower(TokenAddress) ||
// [Bridgeable, Redeemable, Owned] || BigIntToBytes(MinAmount) || be_u32(FeePct) ||
// be_u32(RedeemDelay) || SHA3-256(Metadata)).
func (p SetTokenPairParam) Hash() types.Hash {
	var u32a, u32b, u32c, u32d [4]byte
	binary.BigEndian.PutUint32(u32a[:], p.NetworkClass)
	binary.BigEndian.PutUint32(u32b[:], p.ChainId)
	binary.BigEndian.PutUint32(u32c[:], p.FeePercentage)
	binary.BigEndian.PutUint32(u32d[:], p.RedeemDelay)

	var flags [3]byte
	if p.Bridgeable {
		flags[0] = 1
	}
	if p.Redeemable {
		flags[1] = 1
	}
	if p.Owned {
		flags[2] = 1
	}
	minBytes := p.MinAmount.ToBytes32()
	metaHash := crypto.SHA3256([]byte(p.Metadata))
	lowerAddr := strings.ToLower(p.TokenAddress)

	return types.Hash(crypto.SHA3256(
		u32a[:],
		u32b[:],
		p.TokenStandard[:],
		[]byte(lowerAddr),
		flags[:],
		minBytes[:],
		u32c[:],
		u32d[:],
		metaHash[:],
	))
}
