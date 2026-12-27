package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 5. embedded.plasma (4 Methods — PascalCase getVariables!)
// -----------------------------------------------------------------------------

type rpcPlasmaInfo struct {
	CurrentPlasma uint64     `json:"currentPlasma"`
	MaxPlasma     uint64     `json:"maxPlasma"`
	QsrAmount     AmountJSON `json:"qsrAmount"`
}

type rpcFusionEntry struct {
	QsrAmount        AmountJSON `json:"qsrAmount"`
	Beneficiary      string     `json:"beneficiary"`
	ExpirationHeight uint64     `json:"expirationHeight"`
	ID               string     `json:"id"`
	IsRevocable      bool       `json:"isRevocable"`
}

type rpcFusionEntryList struct {
	QsrAmount AmountJSON       `json:"qsrAmount"`
	Count     int              `json:"count"`
	List      []rpcFusionEntry `json:"list"`
}

type rpcGetRequiredPoWParam struct {
	Address   string   `json:"address"`
	BlockType uint64   `json:"blockType"`
	ToAddress *string  `json:"toAddress"`
	Data      B64Bytes `json:"data"`
}

type rpcGetRequiredPoWResponse struct {
	AvailablePlasma     uint64 `json:"availablePlasma"`
	BasePlasma          uint64 `json:"basePlasma"`
	RequiredDifficulty  uint64 `json:"requiredDifficulty"`
	RequiredFusedPlasma uint64 `json:"requiredFusedPlasma"`
}

// queryUsedChainPlasmaDelta computes the uncommitted fused plasma spent by
// addr since the current committed MomentumStore frontier (curChainPlasma -
// baselineChainPlasma, clamped at 0 when cur <= baseline), mirroring
// internal/vm/supervisor/vm.go so lifetime confirmed ChainPlasma never
// permanently exhausts currentPlasma / availablePlasma.
func queryUsedChainPlasmaDelta(b *Backend, ms *chain.MomentumStore, addr types.Address) (common.Uint256, error) {
	baseline, err := ms.GetAccountStore(addr).ChainPlasma()
	if err != nil {
		return common.ZeroUint256(), err
	}
	if b.AccountPool == nil {
		return common.ZeroUint256(), nil
	}
	as, rel := b.AccountPool.GetFrontierAccountStore(addr)
	if as == nil {
		return common.ZeroUint256(), nil
	}
	cur, err := as.ChainPlasma()
	rel()
	if err != nil {
		return common.ZeroUint256(), err
	}
	if cur.Cmp(baseline) <= 0 {
		return common.ZeroUint256(), nil
	}
	delta, _ := cur.Sub(baseline)
	return delta, nil
}

type plasmaAPI struct {
	b *Backend
}

func registerEmbeddedPlasmaAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.plasma")
	api := &plasmaAPI{b: b}
	d.RegisterMethod("embedded.plasma.get", api.get)
	d.RegisterMethod("embedded.plasma.getEntriesByAddress", api.getEntriesByAddress)
	d.RegisterMethod("embedded.plasma.getRequiredPoWForAccountBlock", api.getRequiredPoWForAccountBlock)
	d.RegisterMethod("embedded.plasma.getVariables", api.getVariables)
}

func (api *plasmaAPI) get(_ context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := newRPCVmContext(ms, types.PlasmaContract, api.b.params(), api.b.Consensus)
	if err != nil {
		return nil, err
	}
	isDP := ms.IsSporkActive(types.DynamicPlasmaSpork)
	fusedQsr, err := plasma.GetFusedAmount(vctx, addr)
	if err != nil {
		return nil, err
	}
	usedSinceFrontier, err := queryUsedChainPlasmaDelta(api.b, ms, addr)
	if err != nil {
		return nil, err
	}
	maxP := pow.FusionPlasmaForQsr(fusedQsr, isDP)
	curP := pow.AvailableFusionPlasma(fusedQsr, usedSinceFrontier, isDP)
	return rpcPlasmaInfo{
		CurrentPlasma: curP,
		MaxPlasma:     maxP,
		QsrAmount:     AmountJSON(fusedQsr),
	}, nil
}

func (api *plasmaAPI) getEntriesByAddress(ctx context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.PlasmaContract)
	if err != nil {
		return nil, err
	}
	var frontierH uint64
	if f := vctx.FrontierMomentum(); f != nil {
		frontierH = f.Height
	}

	prefix := plasma.FusionInfoOwnerPrefix(addr)
	it, err := vctx.NewStorageIter(prefix[:])
	if err != nil {
		return nil, err
	}
	defer it.Close()

	var all []rpcFusionEntry
	totalQsr := common.ZeroUint256()
	for it.First(); it.Valid(); it.Next() {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		key := it.Key()
		if len(key) < types.HashSize {
			continue
		}
		var id types.Hash
		copy(id[:], key[len(key)-types.HashSize:])
		var fi plasma.FusionInfo
		if err := plasma.ABI().UnpackVariable(&fi, "fusionInfo", it.Value()); err != nil {
			continue
		}
		totalQsr, _ = totalQsr.Add(fi.Amount)
		all = append(all, rpcFusionEntry{
			QsrAmount:        AmountJSON(fi.Amount),
			Beneficiary:      fi.Beneficiary.String(),
			ExpirationHeight: fi.ExpirationHeight,
			ID:               id.String(),
			IsRevocable:      frontierH >= fi.ExpirationHeight,
		})
	}
	if err := it.Error(); err != nil {
		return nil, err
	}
	// P7-11 & P7-30: sort by (ExpirationHeight asc, Beneficiary.String() ASCII asc, Id asc)
	// BEFORE paginating.
	slices.SortFunc(all, func(a, b rpcFusionEntry) int {
		if a.ExpirationHeight < b.ExpirationHeight {
			return -1
		}
		if a.ExpirationHeight > b.ExpirationHeight {
			return 1
		}
		if cmp := strings.Compare(a.Beneficiary, b.Beneficiary); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcFusionEntryList{
		QsrAmount: AmountJSON(totalQsr),
		Count:     len(all),
		List:      page,
	}, nil
}

func (api *plasmaAPI) getRequiredPoWForAccountBlock(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	req, err := decodeArg[rpcGetRequiredPoWParam](params, 0)
	if err != nil {
		return nil, err
	}
	var addr types.Address
	if req.Address != "" {
		if addr, err = types.ParseAddress(req.Address); err != nil {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument 0: invalid address: %v", err)}
		}
	}
	// P7-34: distinguish absent/null toAddress (*string == nil) from empty/invalid strings.
	//   - absent or null -> -32000 "toAddress is nil" ONLY for BlockTypeUserSend (2);
	//     every other blockType succeeds with ZeroAddress.
	//   - "" or invalid Bech32 -> -32602 for EVERY blockType.
	//   - valid Bech32 (including ZeroAddress) -> succeeds for EVERY blockType.
	var toAddr types.Address
	if req.ToAddress == nil {
		if req.BlockType == nom.BlockTypeUserSend {
			return nil, &RPCError{Code: ErrCodeDefault, Message: "toAddress is nil"}
		}
	} else {
		toAddr, err = types.ParseAddress(*req.ToAddress)
		if err != nil {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument 0: invalid toAddress: %v", err)}
		}
	}

	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := newRPCVmContext(ms, types.PlasmaContract, api.b.params(), api.b.Consensus)
	if err != nil {
		return nil, err
	}

	probe := &nom.AccountBlock{
		Address:   addr,
		ToAddress: toAddr,
		BlockType: req.BlockType,
		Data:      []byte(req.Data),
	}
	basePlasma, err := pow.GetBasePlasmaForAccountBlock(probe, ms.SporkMask())
	if err != nil {
		return nil, toRPCError(err)
	}
	cfg := api.b.params().Config()
	sporkEnforced := ms.IsSporkActive(types.Hash(cfg.DynamicPlasmaSporkID))
	f := vctx.FrontierMomentum()
	dynamicPlasmaActive := sporkEnforced && f != nil && f.Version >= cfg.MomentumVersionV2

	fusedQsr, err := plasma.GetFusedAmount(vctx, addr)
	if err != nil {
		return nil, err
	}
	usedSinceFrontier, err := queryUsedChainPlasmaDelta(api.b, ms, addr)
	if err != nil {
		return nil, err
	}
	availPlasma := pow.AvailableFusionPlasma(fusedQsr, usedSinceFrontier, sporkEnforced)

	reqFused := basePlasma
	if dynamicPlasmaActive {
		reqFusedBig := new(big.Int).Mul(new(big.Int).SetUint64(basePlasma), new(big.Int).SetUint64(f.NextFusionPrice))
		reqFusedBig.Add(reqFusedBig, new(big.Int).SetUint64(pow.PriceScaleFactor-1))
		reqFusedBig.Div(reqFusedBig, new(big.Int).SetUint64(pow.PriceScaleFactor))
		if !reqFusedBig.IsUint64() {
			return nil, toRPCError(vmerr.ErrForbiddenParam)
		}
		reqFused = reqFusedBig.Uint64()
	}

	var reqDiff uint64
	if availPlasma < reqFused {
		var reqWorkPlasma uint64
		if dynamicPlasmaActive {
			var effectivePlasma uint64
			if f.NextFusionPrice > 0 {
				effBig := new(big.Int).Mul(new(big.Int).SetUint64(availPlasma), new(big.Int).SetUint64(pow.PriceScaleFactor))
				effBig.Div(effBig, new(big.Int).SetUint64(f.NextFusionPrice))
				if effBig.IsUint64() {
					effectivePlasma = effBig.Uint64()
				} else {
					effectivePlasma = math.MaxUint64
				}
			}
			var remBase uint64
			if basePlasma > effectivePlasma {
				remBase = basePlasma - effectivePlasma
			}
			workBig := new(big.Int).Mul(new(big.Int).SetUint64(remBase), new(big.Int).SetUint64(f.NextWorkPrice))
			workBig.Add(workBig, new(big.Int).SetUint64(pow.PriceScaleFactor-1))
			workBig.Div(workBig, new(big.Int).SetUint64(pow.PriceScaleFactor))
			if !workBig.IsUint64() {
				return nil, toRPCError(vmerr.ErrForbiddenParam)
			}
			reqWorkPlasma = workBig.Uint64()
		} else {
			reqWorkPlasma = basePlasma - availPlasma
		}
		if reqWorkPlasma > pow.MaxPoWPlasmaForAccountBlock(sporkEnforced) {
			return nil, toRPCError(vmerr.ErrForbiddenParam)
		}
		reqDiff = reqWorkPlasma * pow.PoWDifficultyPerPlasma
	}
	return rpcGetRequiredPoWResponse{
		AvailablePlasma:     availPlasma,
		BasePlasma:          basePlasma,
		RequiredDifficulty:  reqDiff,
		RequiredFusedPlasma: reqFused,
	}, nil
}

// Mandatory PascalCase JSON keys (spec/08 §3.1–§3.2)!
func (api *plasmaAPI) getVariables(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.PlasmaContract)
	if err != nil {
		return nil, err
	}
	vars, err := plasma.GetPlasmaVariables(vctx)
	if err != nil {
		return nil, err
	}
	return RPCPlasmaVariables{
		MaxBasePlasmaInMomentum: vars.MaxBasePlasmaInMomentum,
		FusedPlasmaTarget:       vars.FusedPlasmaTarget,
		PowPlasmaTarget:         vars.PowPlasmaTarget,
		MaxPriceChangePercent:   uint64(vars.MaxPriceChangePercent),
		PriceChangeDenominator:  uint64(vars.PriceChangeDenominator),
	}, nil
}
