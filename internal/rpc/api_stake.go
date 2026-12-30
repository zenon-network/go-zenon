package rpc

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
)

// -----------------------------------------------------------------------------
// 7. embedded.stake (3 Methods)
// -----------------------------------------------------------------------------

type rpcStakeEntry struct {
	Amount              AmountJSON `json:"amount"`
	WeightedAmount      AmountJSON `json:"weightedAmount"`
	StartTimestamp      int64      `json:"startTimestamp"`
	ExpirationTimestamp int64      `json:"expirationTimestamp"`
	Address             string     `json:"address"`
	ID                  string     `json:"id"`
}

type rpcStakeEntryList struct {
	TotalAmount         AmountJSON      `json:"totalAmount"`
	TotalWeightedAmount AmountJSON      `json:"totalWeightedAmount"`
	Count               int             `json:"count"`
	List                []rpcStakeEntry `json:"list"`
}

type stakeAPI struct {
	b *Backend
}

func registerEmbeddedStakeAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.stake")
	api := &stakeAPI{b: b}
	d.RegisterMethod("embedded.stake.getUncollectedReward", api.getUncollectedReward)
	d.RegisterMethod("embedded.stake.getFrontierRewardByPage", api.getFrontierRewardByPage)
	d.RegisterMethod("embedded.stake.getEntriesByAddress", api.getEntriesByAddress)
}

func (api *stakeAPI) getUncollectedReward(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	return queryUncollectedReward(api.b, types.StakeContract, addr)
}

func (api *stakeAPI) getFrontierRewardByPage(ctx context.Context, raw json.RawMessage) (any, error) {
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
	return queryRewardHistoryByPage(ctx, api.b, types.StakeContract, addr, pIdx, pSize)
}

func (api *stakeAPI) getEntriesByAddress(_ context.Context, raw json.RawMessage) (any, error) {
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
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.StakeContract)
	if err != nil {
		return nil, err
	}
	entries, err := stake.ListStakeEntriesByAddress(vctx, addr)
	if err != nil {
		return nil, err
	}
	totalAmt := common.ZeroUint256()
	totalWeighted := common.ZeroUint256()
	var filtered []rpcStakeEntry
	for _, e := range entries {
		if e == nil || e.StakeAddress != addr || e.RevokeTime != 0 {
			continue
		}
		totalAmt, _ = totalAmt.Add(e.Amount)
		totalWeighted, _ = totalWeighted.Add(e.WeightedAmount)
		filtered = append(filtered, rpcStakeEntry{
			Amount:              AmountJSON(e.Amount),
			WeightedAmount:      AmountJSON(e.WeightedAmount),
			StartTimestamp:      e.StartTime,
			ExpirationTimestamp: e.ExpirationTime,
			Address:             e.StakeAddress.String(),
			ID:                  e.Id.String(),
		})
	}
	slices.SortFunc(filtered, func(a, b rpcStakeEntry) int {
		if a.ExpirationTimestamp < b.ExpirationTimestamp {
			return -1
		}
		if a.ExpirationTimestamp > b.ExpirationTimestamp {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	page, _ := paginateSlice(filtered, pIdx, pSize)
	return rpcStakeEntryList{
		TotalAmount:         AmountJSON(totalAmt),
		TotalWeightedAmount: AmountJSON(totalWeighted),
		Count:               len(filtered),
		List:                page,
	}, nil
}
