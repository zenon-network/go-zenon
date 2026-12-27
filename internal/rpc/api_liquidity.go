package rpc

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/liquidity"
)

// -----------------------------------------------------------------------------
// 15. embedded.liquidity (6 Methods — empty tokenTuples: []!)
// -----------------------------------------------------------------------------

type rpcTokenTuple struct {
	TokenStandard string     `json:"tokenStandard"`
	ZnnPercentage uint32     `json:"znnPercentage"`
	QsrPercentage uint32     `json:"qsrPercentage"`
	MinAmount     AmountJSON `json:"minAmount"`
}

// rpcLiquidityInfo emits TokenTuples as [] (non-null empty array) when empty (P7-19).
type rpcLiquidityInfo struct {
	Administrator string          `json:"administrator"`
	IsHalted      bool            `json:"isHalted"`
	ZnnReward     AmountJSON      `json:"znnReward"`
	QsrReward     AmountJSON      `json:"qsrReward"`
	TokenTuples   []rpcTokenTuple `json:"tokenTuples"`
}

type rpcLiquidityStakeEntry struct {
	Amount         AmountJSON `json:"amount"`
	TokenStandard  string     `json:"tokenStandard"`
	WeightedAmount AmountJSON `json:"weightedAmount"`
	StartTime      int64      `json:"startTime"`
	RevokeTime     int64      `json:"revokeTime"`
	ExpirationTime int64      `json:"expirationTime"`
	StakeAddress   string     `json:"stakeAddress"`
	ID             string     `json:"id"`
}

type rpcLiquidityStakeEntryList struct {
	TotalAmount         AmountJSON               `json:"totalAmount"`
	TotalWeightedAmount AmountJSON               `json:"totalWeightedAmount"`
	Count               int                      `json:"count"`
	List                []rpcLiquidityStakeEntry `json:"list"`
}

type liquidityAPI struct {
	b *Backend
}

func registerEmbeddedLiquidityAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.liquidity")
	api := &liquidityAPI{b: b}
	d.RegisterMethod("embedded.liquidity.getLiquidityInfo", api.getLiquidityInfo)
	d.RegisterMethod("embedded.liquidity.getSecurityInfo", api.getSecurityInfo)
	d.RegisterMethod("embedded.liquidity.getLiquidityStakeEntriesByAddress", api.getLiquidityStakeEntriesByAddress)
	d.RegisterMethod("embedded.liquidity.getUncollectedReward", api.getUncollectedReward)
	d.RegisterMethod("embedded.liquidity.getFrontierRewardByPage", api.getFrontierRewardByPage)
	d.RegisterMethod("embedded.liquidity.getTimeChallengesInfo", api.getTimeChallengesInfo)
}

// 1. embedded.liquidity.getLiquidityInfo([]) -> empty tokenTuples: [] (P7-19)!
func (api *liquidityAPI) getLiquidityInfo(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.LiquidityContract)
	if err != nil {
		return nil, err
	}
	li, err := liquidity.GetLiquidityInfo(vctx)
	if err != nil {
		return nil, err
	}
	tuples := make([]rpcTokenTuple, len(li.TokenTuples))
	for i, tt := range li.TokenTuples {
		tuples[i] = rpcTokenTuple{
			TokenStandard: tt.TokenStandard,
			ZnnPercentage: tt.ZnnPercentage,
			QsrPercentage: tt.QsrPercentage,
			MinAmount:     AmountJSON(tt.MinAmount),
		}
	}
	return rpcLiquidityInfo{
		Administrator: li.Administrator.String(),
		IsHalted:      li.IsHalted,
		ZnnReward:     AmountJSON(li.ZnnReward),
		QsrReward:     AmountJSON(li.QsrReward),
		TokenTuples:   tuples,
	}, nil
}

// 2. embedded.liquidity.getSecurityInfo([])
func (api *liquidityAPI) getSecurityInfo(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	return querySecurityInfo(api.b, types.LiquidityContract)
}

// 3. embedded.liquidity.getLiquidityStakeEntriesByAddress([addr, pIdx, pSize<=1024])
func (api *liquidityAPI) getLiquidityStakeEntriesByAddress(_ context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.LiquidityContract)
	if err != nil {
		return nil, err
	}
	entries, err := liquidity.ListLiquidityStakeEntriesByAddress(vctx, addr)
	if err != nil {
		return nil, err
	}
	totalAmt := common.ZeroUint256()
	totalWeighted := common.ZeroUint256()
	var filtered []rpcLiquidityStakeEntry
	for _, e := range entries {
		if e == nil || e.StakeAddress != addr || e.RevokeTime != 0 {
			continue
		}
		totalAmt, _ = totalAmt.Add(e.Amount)
		totalWeighted, _ = totalWeighted.Add(e.WeightedAmount)
		filtered = append(filtered, rpcLiquidityStakeEntry{
			Amount:         AmountJSON(e.Amount),
			TokenStandard:  e.TokenStandard.String(),
			WeightedAmount: AmountJSON(e.WeightedAmount),
			StartTime:      e.StartTime,
			RevokeTime:     e.RevokeTime,
			ExpirationTime: e.ExpirationTime,
			StakeAddress:   e.StakeAddress.String(),
			ID:             e.Id.String(),
		})
	}
	slices.SortFunc(filtered, func(a, b rpcLiquidityStakeEntry) int {
		if a.ExpirationTime < b.ExpirationTime {
			return -1
		}
		if a.ExpirationTime > b.ExpirationTime {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	page, _ := paginateSlice(filtered, pIdx, pSize)
	return rpcLiquidityStakeEntryList{
		TotalAmount:         AmountJSON(totalAmt),
		TotalWeightedAmount: AmountJSON(totalWeighted),
		Count:               len(filtered),
		List:                page,
	}, nil
}

// 4. embedded.liquidity.getUncollectedReward([addr])
func (api *liquidityAPI) getUncollectedReward(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	addr, err := decodeAddressArg(params, 0)
	if err != nil {
		return nil, err
	}
	return queryUncollectedReward(api.b, types.LiquidityContract, addr)
}

// 5. embedded.liquidity.getFrontierRewardByPage([addr, pIdx, pSize<=1024])
func (api *liquidityAPI) getFrontierRewardByPage(ctx context.Context, raw json.RawMessage) (any, error) {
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
	return queryRewardHistoryByPage(ctx, api.b, types.LiquidityContract, addr, pIdx, pSize)
}

// 6. embedded.liquidity.getTimeChallengesInfo([]) -> {"count", "list"} with PascalCase items!
func (api *liquidityAPI) getTimeChallengesInfo(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	return queryTimeChallengesInfo(api.b, types.LiquidityContract, liquidityTimeChallengeMethods)
}
