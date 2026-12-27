package rpc

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/sentinel"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 6. embedded.sentinel (5 Methods)
// -----------------------------------------------------------------------------

type rpcSentinelInfo struct {
	Owner                 string `json:"owner"`
	RegistrationTimestamp int64  `json:"registrationTimestamp"`
	IsRevocable           bool   `json:"isRevocable"`
	RevokeCooldown        int64  `json:"revokeCooldown"`
	Active                bool   `json:"active"`
}

type rpcSentinelInfoList struct {
	Count int               `json:"count"`
	List  []rpcSentinelInfo `json:"list"`
}

func toRPCSentinel(si *sentinel.SentinelInfo, nowUnix int64, params *common.ProtocolParams) rpcSentinelInfo {
	cfg := params.Config()
	isRev, cd := computeRevokeWindow(si.RegistrationTimestamp, nowUnix, cfg.SentinelLockTimeSec, cfg.SentinelRevokeThresholdSec)
	return rpcSentinelInfo{
		Owner:                 si.Owner.String(),
		RegistrationTimestamp: si.RegistrationTimestamp,
		IsRevocable:           isRev,
		RevokeCooldown:        cd,
		Active:                si.RevokeTimestamp == 0,
	}
}

type sentinelAPI struct {
	b *Backend
}

func registerEmbeddedSentinelAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.sentinel")
	api := &sentinelAPI{b: b}
	d.RegisterMethod("embedded.sentinel.getByOwner", api.getByOwner)
	d.RegisterMethod("embedded.sentinel.getAllActive", api.getAllActive)
	d.RegisterMethod("embedded.sentinel.getDepositedQsr", api.getDepositedQsr)
	d.RegisterMethod("embedded.sentinel.getUncollectedReward", api.getUncollectedReward)
	d.RegisterMethod("embedded.sentinel.getFrontierRewardByPage", api.getFrontierRewardByPage)
}

func (api *sentinelAPI) getByOwner(_ context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.SentinelContract)
	if err != nil {
		return nil, err
	}
	si, err := sentinel.GetSentinelInfo(vctx, owner)
	if errors.Is(err, vmerr.ErrDataNonExistent) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if si == nil {
		return nil, nil
	}
	var nowUnix int64
	if f := vctx.FrontierMomentum(); f != nil {
		nowUnix = int64(f.TimestampUnix)
	}
	out := toRPCSentinel(si, nowUnix, api.b.params())
	return &out, nil
}

func (api *sentinelAPI) getAllActive(_ context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.SentinelContract)
	if err != nil {
		return nil, err
	}
	sentinels, err := sentinel.ListSentinels(vctx)
	if err != nil {
		return nil, err
	}
	var nowUnix int64
	if f := vctx.FrontierMomentum(); f != nil {
		nowUnix = int64(f.TimestampUnix)
	}
	var active []rpcSentinelInfo
	for _, si := range sentinels {
		if si != nil && si.RevokeTimestamp == 0 {
			active = append(active, toRPCSentinel(si, nowUnix, api.b.params()))
		}
	}
	page, _ := paginateSlice(active, pIdx, pSize)
	return rpcSentinelInfoList{
		Count: len(active),
		List:  page,
	}, nil
}

func (api *sentinelAPI) getDepositedQsr(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	return queryDepositedQsr(api.b, types.SentinelContract, addr)
}

func (api *sentinelAPI) getUncollectedReward(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	return queryUncollectedReward(api.b, types.SentinelContract, addr)
}

func (api *sentinelAPI) getFrontierRewardByPage(ctx context.Context, raw json.RawMessage) (any, error) {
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
	return queryRewardHistoryByPage(ctx, api.b, types.SentinelContract, addr, pIdx, pSize)
}
