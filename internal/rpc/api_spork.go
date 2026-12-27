package rpc

import (
	"context"
	"encoding/json"

	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
)

// -----------------------------------------------------------------------------
// 9. embedded.spork (1 Method)
// -----------------------------------------------------------------------------

type rpcSporkInfo struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Description       string `json:"description"`
	Activated         bool   `json:"activated"`
	EnforcementHeight uint64 `json:"enforcementHeight"`
}

type rpcSporkList struct {
	Count uint32         `json:"count"`
	List  []rpcSporkInfo `json:"list"`
}

type sporkAPI struct {
	b *Backend
}

func registerEmbeddedSporkAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.spork")
	api := &sporkAPI{b: b}
	d.RegisterMethod("embedded.spork.getAll", api.getAll)
}

func (api *sporkAPI) getAll(_ context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.SporkContract)
	if err != nil {
		return nil, err
	}
	it, err := vctx.NewStorageIter([]byte{spork.PrefixSporkInfo})
	if err != nil {
		return nil, err
	}
	defer it.Close()

	var all []rpcSporkInfo
	for it.First(); it.Valid(); it.Next() {
		var si spork.SporkInfo
		if err := spork.ABI().UnpackVariable(&si, "sporkInfo", it.Value()); err != nil {
			continue
		}
		all = append(all, rpcSporkInfo{
			ID:                si.Id.String(),
			Name:              si.Name,
			Description:       si.Description,
			Activated:         si.Activated,
			EnforcementHeight: si.EnforcementHeight,
		})
	}
	if err := it.Error(); err != nil {
		return nil, err
	}
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcSporkList{
		Count: uint32(len(all)),
		List:  page,
	}, nil
}
