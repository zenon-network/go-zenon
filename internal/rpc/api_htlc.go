package rpc

import (
	"context"
	"encoding/json"

	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/htlc"
)

// -----------------------------------------------------------------------------
// 12. embedded.htlc (2 Methods — -32000 if absent, default true proxy status!)
// -----------------------------------------------------------------------------

type rpcHTLCInfo struct {
	ID             string     `json:"id"`
	TimeLocked     string     `json:"timeLocked"`
	HashLocked     string     `json:"hashLocked"`
	TokenStandard  string     `json:"tokenStandard"`
	Amount         AmountJSON `json:"amount"`
	ExpirationTime int64      `json:"expirationTime"`
	HashType       uint8      `json:"hashType"`
	KeyMaxSize     uint8      `json:"keyMaxSize"`
	HashLock       B64Bytes   `json:"hashLock"`
}

type htlcAPI struct {
	b *Backend
}

func registerEmbeddedHTLCAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.htlc")
	api := &htlcAPI{b: b}
	d.RegisterMethod("embedded.htlc.getById", api.getById)
	d.RegisterMethod("embedded.htlc.getProxyUnlockStatus", api.getProxyUnlockStatus)
}

func (api *htlcAPI) getById(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	id, err := decodeHashArg(params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.HtlcContract)
	if err != nil {
		return nil, err
	}
	info, err := htlc.GetHtlcInfo(vctx, id)
	if err != nil {
		return nil, toRPCError(err)
	}
	if info == nil {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "htlc entry not found"}
	}
	return rpcHTLCInfo{
		ID:             info.Id.String(),
		TimeLocked:     info.TimeLocked.String(),
		HashLocked:     info.HashLocked.String(),
		TokenStandard:  info.TokenStandard.String(),
		Amount:         AmountJSON(info.Amount),
		ExpirationTime: info.ExpirationTime,
		HashType:       info.HashType,
		KeyMaxSize:     info.KeyMaxSize,
		HashLock:       B64Bytes(info.HashLock),
	}, nil
}

func (api *htlcAPI) getProxyUnlockStatus(_ context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.HtlcContract)
	if err != nil {
		return nil, err
	}
	return htlc.GetProxyUnlockStatus(vctx, addr)
}
