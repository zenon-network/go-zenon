package rpc

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 8. embedded.token (3 Methods)
// -----------------------------------------------------------------------------

type rpcTokenList struct {
	Count int         `json:"count"`
	List  []*RPCToken `json:"list"`
}

func listAllTokens(b *Backend, ms *chain.MomentumStore) ([]*RPCToken, error) {
	vctx, err := b.contractVmContext(ms, types.TokenContract)
	if err != nil {
		return nil, err
	}
	it, err := vctx.NewStorageIter([]byte{token.PrefixTokenInfo})
	if err != nil {
		return nil, err
	}
	defer it.Close()

	var all []*RPCToken
	for it.First(); it.Valid(); it.Next() {
		key := it.Key()
		if len(key) < types.ZTSSize {
			continue
		}
		var zts types.ZenonTokenStandard
		copy(zts[:], key[len(key)-types.ZTSSize:])
		var ti token.TokenInfo
		if err := token.ABI().UnpackVariable(&ti, "tokenInfo", it.Value()); err != nil {
			continue
		}
		ti.TokenStandard = zts
		all = append(all, toRPCToken(&ti))
	}
	if err := it.Error(); err != nil {
		return nil, err
	}
	return all, nil
}

type tokenAPI struct {
	b *Backend
}

func registerEmbeddedTokenAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.token")
	api := &tokenAPI{b: b}
	d.RegisterMethod("embedded.token.getAll", api.getAll)
	d.RegisterMethod("embedded.token.getByOwner", api.getByOwner)
	d.RegisterMethod("embedded.token.getByZts", api.getByZts)
}

func (api *tokenAPI) getAll(_ context.Context, raw json.RawMessage) (any, error) {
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
	all, err := listAllTokens(api.b, ms)
	if err != nil {
		return nil, err
	}
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcTokenList{Count: len(all), List: page}, nil
}

func (api *tokenAPI) getByOwner(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 3, 3)
	if err != nil {
		return nil, err
	}
	owner, err := decodeAddressArg(params, 0)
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
	all, err := listAllTokens(api.b, ms)
	if err != nil {
		return nil, err
	}
	ownerStr := owner.String()
	var filtered []*RPCToken
	for _, tok := range all {
		if tok.Owner == ownerStr {
			filtered = append(filtered, tok)
		}
	}
	page, _ := paginateSlice(filtered, pIdx, pSize)
	return rpcTokenList{Count: len(filtered), List: page}, nil
}

func (api *tokenAPI) getByZts(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	zts, err := decodeZTSArg(params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.TokenContract)
	if err != nil {
		return nil, err
	}
	ti, err := token.GetTokenInfo(vctx, zts)
	if errors.Is(err, vmerr.ErrDataNonExistent) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if ti == nil {
		return nil, nil
	}
	return toRPCToken(ti), nil
}
