package rpc

import (
	"context"
	"encoding/json"

	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/ptlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 13. embedded.ptlc (2 Methods — -32000 if absent!)
// -----------------------------------------------------------------------------

type rpcPTLCInfo struct {
	ID             string     `json:"id"`
	TimeLocked     string     `json:"timeLocked"`
	TokenStandard  string     `json:"tokenStandard"`
	Amount         AmountJSON `json:"amount"`
	ExpirationTime int64      `json:"expirationTime"`
	PointType      uint8      `json:"pointType"`
	PointLock      B64Bytes   `json:"pointLock"`
	Destination    string     `json:"destination"`
}

type rpcPTLCReclaimLock struct {
	ID        string   `json:"id"`
	PointType uint8    `json:"pointType"`
	PointLock B64Bytes `json:"pointLock"`
}

type ptlcAPI struct {
	b *Backend
}

func registerEmbeddedPTLCAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.ptlc")
	api := &ptlcAPI{b: b}
	d.RegisterMethod("embedded.ptlc.getById", api.getById)
	d.RegisterMethod("embedded.ptlc.getReclaimLockById", api.getReclaimLockById)
}

func (api *ptlcAPI) getById(_ context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.PtlcContract)
	if err != nil {
		return nil, err
	}
	info, err := ptlc.GetPtlcInfo(vctx, id)
	if err != nil {
		return nil, toRPCError(err)
	}
	if info == nil {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "ptlc entry not found"}
	}
	return rpcPTLCInfo{
		ID:             info.Id.String(),
		TimeLocked:     info.TimeLocked.String(),
		TokenStandard:  info.TokenStandard.String(),
		Amount:         AmountJSON(info.Amount),
		ExpirationTime: info.ExpirationTime,
		PointType:      info.PointType,
		PointLock:      B64Bytes(info.PointLock),
		Destination:    info.Destination.String(),
	}, nil
}

func (api *ptlcAPI) getReclaimLockById(_ context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.PtlcContract)
	if err != nil {
		return nil, err
	}
	rl, ok, err := ptlc.GetPtlcReclaimLock(vctx, id)
	if err != nil {
		return nil, toRPCError(err)
	}
	if !ok || rl == nil {
		return nil, toRPCError(vmerr.ErrDataNonExistent)
	}
	return rpcPTLCReclaimLock{
		ID:        rl.Id.String(),
		PointType: rl.PointType,
		PointLock: B64Bytes(rl.PointLock),
	}, nil
}
