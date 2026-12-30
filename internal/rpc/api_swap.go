package rpc

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/swap"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 10. embedded.swap (3 Methods — decayed getAssetsByKeyIdHash!)
// -----------------------------------------------------------------------------

type rpcSwapAssetByKey struct {
	KeyIDHash string     `json:"keyIdHash"`
	Znn       AmountJSON `json:"znn"`
	Qsr       AmountJSON `json:"qsr"`
}

type rpcSwapAssetAmounts struct {
	Znn AmountJSON `json:"znn"`
	Qsr AmountJSON `json:"qsr"`
}

type rpcLegacyPillarEntry struct {
	KeyIDHash  string `json:"keyIdHash"`
	NumPillars int    `json:"numPillars"`
}

type swapAPI struct {
	b *Backend
}

func registerEmbeddedSwapAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.swap")
	api := &swapAPI{b: b}
	d.RegisterMethod("embedded.swap.getAssetsByKeyIdHash", api.getAssetsByKeyIdHash)
	d.RegisterMethod("embedded.swap.getAssets", api.getAssets)
	d.RegisterMethod("embedded.swap.getLegacyPillars", api.getLegacyPillars)
}

func (api *swapAPI) getAssetsByKeyIdHash(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	keyIDHash, err := decodeHashArg(params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.SwapContract)
	if err != nil {
		return nil, err
	}
	entry, err := swap.GetSwapEntry(vctx, keyIDHash)
	if errors.Is(err, vmerr.ErrDataNonExistent) || (err == nil && entry == nil) {
		return rpcSwapAssetByKey{
			KeyIDHash: keyIDHash.String(),
			Znn:       AmountJSON(common.ZeroUint256()),
			Qsr:       AmountJSON(common.ZeroUint256()),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	var curEpoch uint64
	if f := vctx.FrontierMomentum(); f != nil {
		et := election.NewTickerFromParams(api.b.params())
		curEpoch = et.ToEpochClamped(f.TimestampUnix)
	}
	znnOut, qsrOut := swap.ApplyDecay(curEpoch, entry.Znn, entry.Qsr, api.b.params())
	return rpcSwapAssetByKey{
		KeyIDHash: keyIDHash.String(),
		Znn:       AmountJSON(znnOut),
		Qsr:       AmountJSON(qsrOut),
	}, nil
}

func (api *swapAPI) getAssets(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.SwapContract)
	if err != nil {
		return nil, err
	}
	it, err := vctx.NewStorageIter(nil)
	if err != nil {
		return nil, err
	}
	defer it.Close()

	var curEpoch uint64
	if f := vctx.FrontierMomentum(); f != nil {
		et := election.NewTickerFromParams(api.b.params())
		curEpoch = et.ToEpochClamped(f.TimestampUnix)
	}
	out := make(map[string]rpcSwapAssetAmounts)
	for it.First(); it.Valid(); it.Next() {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// P7-08: AccountStore.NewStorageIter already strips [0x03]||addr||[0x04];
		// SwapEntry keys are bare 32-byte keyIdHash values (which may legitimately
		// begin with 0x04), so NEVER strip any leading byte from it.Key()!
		sub := it.Key()
		if len(sub) != types.HashSize {
			continue
		}
		var keyIDHash types.Hash
		copy(keyIDHash[:], sub)
		var se swap.SwapEntry
		if err := swap.ABI().UnpackVariable(&se, "swapEntry", it.Value()); err != nil {
			continue
		}
		znnOut, qsrOut := swap.ApplyDecay(curEpoch, se.Znn, se.Qsr, api.b.params())
		out[keyIDHash.String()] = rpcSwapAssetAmounts{
			Znn: AmountJSON(znnOut),
			Qsr: AmountJSON(qsrOut),
		}
	}
	if err := it.Error(); err != nil {
		return nil, err
	}
	return out, nil
}

func (api *swapAPI) getLegacyPillars(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.PillarContract)
	if err != nil {
		return nil, err
	}
	it, err := vctx.NewStorageIter([]byte{pillar.PrefixLegacyPillarEntry})
	if err != nil {
		return nil, err
	}
	defer it.Close()

	out := make([]rpcLegacyPillarEntry, 0)
	for it.First(); it.Valid(); it.Next() {
		key := it.Key()
		if len(key) < types.HashSize {
			continue
		}
		var kh types.Hash
		copy(kh[:], key[len(key)-types.HashSize:])
		var lpe pillar.LegacyPillarEntry
		if err := pillar.ABI().UnpackVariable(&lpe, "LegacyPillarEntry", it.Value()); err != nil {
			continue
		}
		out = append(out, rpcLegacyPillarEntry{
			KeyIDHash:  kh.String(),
			NumPillars: int(lpe.PillarCount),
		})
	}
	if err := it.Error(); err != nil {
		return nil, err
	}
	return out, nil
}
