// Package sentinel implements the SentinelContract embedded contract
// (z1qxemdeddedxsentynelxxxxxxxxxxxxxwy0r2r) per spec/06 §5.
package sentinel

import (
	"errors"
	"fmt"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// SentinelContract storage key prefix inside [0x04] (spec/06 §5).
const (
	PrefixSentinelInfo byte = 0x01 // [0x01] || owner[20] (21B, never deleted!)
)

// Canonical 4-byte FIPS-202 SHA3-256 method selectors for SentinelContract (spec/06 §5).
var (
	SelectorRegister      = [4]byte{0x4d, 0xd2, 0x35, 0x17} // Register()
	SelectorRevoke        = [4]byte{0x58, 0x36, 0x3e, 0x24} // Revoke()
	SelectorUpdate        = abi_common.SelectorUpdate       // 0x20093ea6
	SelectorDepositQsr    = abi_common.SelectorDepositQsr   // 0xd49577f4
	SelectorWithdrawQsr   = abi_common.SelectorWithdrawQsr  // 0xb3d658fd
	SelectorCollectReward = abi_common.SelectorCollectReward
)

const sentinelABISchemaJSON = `[
	{"type":"function","name":"Register","inputs":[]},
	{"type":"function","name":"Revoke","inputs":[]},
	{"type":"function","name":"Update","inputs":[]},
	{"type":"function","name":"DepositQsr","inputs":[]},
	{"type":"function","name":"WithdrawQsr","inputs":[]},
	{"type":"function","name":"CollectReward","inputs":[]},
	{"type":"variable","name":"sentinelInfo","inputs":[
		{"name":"owner","type":"address"},
		{"name":"registrationTimestamp","type":"int64"},
		{"name":"revokeTimestamp","type":"int64"},
		{"name":"znnAmount","type":"uint256"},
		{"name":"qsrAmount","type":"uint256"}
	]}
]`

var sentinelABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(sentinelABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("sentinel: invalid static ABI schema: %v", err))
	}
	return parsed
})

// ABI returns the immutable parsed ABI for SentinelContract.
func ABI() abi.ABI {
	return sentinelABIOnce()
}

// -----------------------------------------------------------------------------
// Storage Key Builders & CRUD Helpers (spec/06 §5)
// -----------------------------------------------------------------------------

// SentinelInfoKey builds [0x01] || owner[20] (21 bytes).
func SentinelInfoKey(owner types.Address) [1 + types.AddressSize]byte {
	var k [1 + types.AddressSize]byte
	k[0] = PrefixSentinelInfo
	copy(k[1:], owner[:])
	return k
}

// SentinelInfo represents [0x01] || owner ->
// sentinelInfo(address owner, int64 registrationTimestamp, int64 revokeTimestamp, uint256 znnAmount, uint256 qsrAmount).
type SentinelInfo struct {
	Owner                 types.Address
	RegistrationTimestamp int64
	RevokeTimestamp       int64
	ZnnAmount             common.Uint256
	QsrAmount             common.Uint256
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

// GetSentinelInfo loads [0x01] || owner, returning vmerr.ErrDataNonExistent if absent.
func GetSentinelInfo(ctx abi_common.VmContext, owner types.Address) (*SentinelInfo, error) {
	k := SentinelInfoKey(owner)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	info := &SentinelInfo{}
	if err := ABI().UnpackVariable(info, "sentinelInfo", raw); err != nil {
		return nil, err
	}
	return info, nil
}

// SaveSentinelInfo encodes and writes [0x01] || info.Owner (never deleted).
func SaveSentinelInfo(ctx abi_common.VmContext, info *SentinelInfo) error {
	packed, err := ABI().PackVariable(
		"sentinelInfo",
		info.Owner,
		info.RegistrationTimestamp,
		info.RevokeTimestamp,
		info.ZnnAmount,
		info.QsrAmount,
	)
	if err != nil {
		return err
	}
	k := SentinelInfoKey(info.Owner)
	return ctx.SetStorage(k[:], packed)
}

// ListSentinels returns all [0x01] || owner records in ascending KV key order.
func ListSentinels(ctx abi_common.VmContext) ([]*SentinelInfo, error) {
	it, err := ctx.NewStorageIter([]byte{PrefixSentinelInfo})
	if err != nil {
		return nil, err
	}
	var out []*SentinelInfo
	for ok := it.First(); ok; ok = it.Next() {
		if len(it.Key()) != 1+types.AddressSize {
			continue
		}
		info := &SentinelInfo{}
		if decErr := ABI().UnpackVariable(info, "sentinelInfo", it.Value()); decErr != nil {
			_ = it.Close()
			return nil, decErr
		}
		out = append(out, info)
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

// SentinelCanRevoke reports whether nowUnix falls inside the revoke window:
// ((now - registrationTimestamp) % 2,592,000) >= 2,332,800 (spec/06 §5).
func SentinelCanRevoke(registrationTimestamp, nowUnix int64, params *common.ProtocolParams) bool {
	if nowUnix < registrationTimestamp {
		return false
	}
	cfg := abi_common.ResolveParams(params).Config()
	elapsed := nowUnix - registrationTimestamp
	return (elapsed % cfg.SentinelLockTimeSec) >= cfg.SentinelRevokeThresholdSec
}

// IsEligibleForEpoch reports whether sentinel info satisfies the STRICT '> 90%'
// uptime requirement over [epochStart, epochEnd) (spec/06 §5):
//
//	s = max(epochStart, info.RegistrationTimestamp)
//	t = min(epochEnd, info.RevokeTimestamp if != 0 else epochEnd)
//	eligible iff s < t && (epochEnd - epochStart) * 90 < (t - s) * 100
//
// On an 86,400s epoch: 77,760s is NOT eligible; >= 77,761s IS eligible.
func IsEligibleForEpoch(info *SentinelInfo, epochStart, epochEnd int64, minUptimePct uint64) bool {
	if info == nil || epochEnd <= epochStart {
		return false
	}
	s := epochStart
	if info.RegistrationTimestamp > s {
		s = info.RegistrationTimestamp
	}
	t := epochEnd
	if info.RevokeTimestamp != 0 && info.RevokeTimestamp < t {
		t = info.RevokeTimestamp
	}
	if s >= t {
		return false
	}
	epochDur := uint64(epochEnd - epochStart)
	activeDur := uint64(t - s)
	return epochDur*minUptimePct < activeDur*100
}
