package rpc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// Full-materialization reference implementations of the embedded.bridge list
// handlers (with go-zenon #93/#95 enrichment, filtering, and sort parity).
// They materialize and decode the full history and then paginate; the LUP-194
// parity tests compare the bounded scans against them byte for byte.

// NewBridgeVmContextForTest returns the read-only VmContext the
// embedded.bridge handlers build for ms.
func NewBridgeVmContextForTest(ms *chain.MomentumStore, params *common.ProtocolParams) (abi_common.VmContext, error) {
	return newRPCVmContext(ms, types.BridgeContract, params, nil)
}

func legacyListWrapTokenRequests(ctx abi_common.VmContext) ([]*bridge.WrapTokenRequest, error) {
	it, err := ctx.NewStorageIter([]byte{bridge.PrefixWrapRequest})
	if err != nil {
		return nil, err
	}
	var out []*bridge.WrapTokenRequest
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) < 1+types.HashSize {
			continue
		}
		var id types.Hash
		copy(id[:], k[len(k)-types.HashSize:])
		req := &bridge.WrapTokenRequest{Id: id}
		if decErr := bridge.ABI().UnpackVariable(req, "wrapRequest", it.Value()); decErr != nil {
			_ = it.Close()
			return nil, decErr
		}
		out = append(out, req)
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

func legacyListAllUnwrapRequests(vctx abi_common.VmContext, filter func(*bridge.UnwrapTokenRequest) bool) ([]rpcUnwrapTokenRequest, error) {
	it, err := vctx.NewStorageIter([]byte{bridge.PrefixUnwrapRequest})
	if err != nil {
		return nil, err
	}
	defer it.Close()

	var frontierH uint64
	if f := vctx.FrontierMomentum(); f != nil {
		frontierH = f.Height
	}
	tokCtx, err := resolveBridgeTokenContext(nil, vctx.GetMomentumStore(), vctx)
	if err != nil {
		return nil, err
	}
	tokCache := make(map[types.ZenonTokenStandard]*RPCToken, 4)
	tokSeen := make(map[types.ZenonTokenStandard]bool, 4)

	var all []rpcUnwrapTokenRequest
	for it.First(); it.Valid(); it.Next() {
		sub := it.Key()
		if len(sub) < 1+types.HashSize+4 || sub[0] != bridge.PrefixUnwrapRequest {
			continue
		}
		val := it.Value()
		if len(val) == 0 {
			continue
		}
		var txHash types.Hash
		copy(txHash[:], sub[1:1+types.HashSize])
		logIdx := binary.BigEndian.Uint32(sub[1+types.HashSize : 1+types.HashSize+4])
		req := &bridge.UnwrapTokenRequest{
			TransactionHash: txHash,
			LogIndex:        logIdx,
		}
		if err := bridge.ABI().UnpackVariable(req, "unwrapRequest", val); err != nil {
			return nil, err
		}
		if filter != nil && !filter(req) {
			continue
		}
		pair, pErr := checkActiveBridgePair(vctx, req.NetworkClass, req.ChainId, req.TokenAddress)
		if errors.Is(pErr, vmerr.ErrUnknownNetwork) || errors.Is(pErr, vmerr.ErrTokenNotFound) {
			continue
		}
		if pErr != nil {
			return nil, pErr
		}
		tok, tErr := lookupBridgeTokenCached(tokCtx, tokCache, tokSeen, req.TokenStandard)
		if tErr != nil {
			return nil, tErr
		}
		rem := countdownFrom(req.RegistrationMomentumHeight, pair.RedeemDelay, frontierH)
		all = append(all, toRPCUnwrapRequest(req, tok, rem))
	}
	if err := it.Error(); err != nil {
		return nil, err
	}
	// Newest registration height first.
	slices.SortFunc(all, func(a, b rpcUnwrapTokenRequest) int {
		if a.RegistrationMomentumHeight > b.RegistrationMomentumHeight {
			return -1
		}
		if a.RegistrationMomentumHeight < b.RegistrationMomentumHeight {
			return 1
		}
		if a.TransactionHash != b.TransactionHash {
			if a.TransactionHash < b.TransactionHash {
				return -1
			}
			return 1
		}
		if a.LogIndex < b.LogIndex {
			return -1
		}
		if a.LogIndex > b.LogIndex {
			return 1
		}
		return 0
	})
	return all, nil
}

// LegacyGetAllWrapTokenRequests is the full-materialization embedded.bridge.getAllWrapTokenRequests.
func LegacyGetAllWrapTokenRequests(vctx abi_common.VmContext, pIdx, pSize uint32) (any, error) {
	reqs, err := legacyListWrapTokenRequests(vctx)
	if err != nil {
		return nil, err
	}
	all, err := enrichWrapRequests(nil, vctx.GetMomentumStore(), vctx, reqs)
	if err != nil {
		return nil, err
	}
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcWrapTokenRequestList{Count: len(all), List: page}, nil
}

// LegacyGetAllWrapTokenRequestsByToAddress is the full-materialization
// embedded.bridge.getAllWrapTokenRequestsByToAddress.
func LegacyGetAllWrapTokenRequestsByToAddress(vctx abi_common.VmContext, toAddr string, pIdx, pSize uint32) (any, error) {
	toAddr = strings.ToLower(toAddr)
	reqs, err := legacyListWrapTokenRequests(vctx)
	if err != nil {
		return nil, err
	}
	var filtered []*bridge.WrapTokenRequest
	for _, r := range reqs {
		if toAddr == "" || r.ToAddress == toAddr {
			filtered = append(filtered, r)
		}
	}
	all, err := enrichWrapRequests(nil, vctx.GetMomentumStore(), vctx, filtered)
	if err != nil {
		return nil, err
	}
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcWrapTokenRequestList{Count: len(all), List: page}, nil
}

// LegacyGetAllWrapTokenRequestsByToAddressNetworkClassAndChainId is the
// full-materialization embedded.bridge.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId.
func LegacyGetAllWrapTokenRequestsByToAddressNetworkClassAndChainId(vctx abi_common.VmContext, toAddr string, netClass, chainID, pIdx, pSize uint32) (any, error) {
	toAddr = strings.ToLower(toAddr)
	reqs, err := legacyListWrapTokenRequests(vctx)
	if err != nil {
		return nil, err
	}
	var filtered []*bridge.WrapTokenRequest
	for _, r := range reqs {
		if r.NetworkClass == netClass && r.ChainId == chainID && (toAddr == "" || r.ToAddress == toAddr) {
			filtered = append(filtered, r)
		}
	}
	all, err := enrichWrapRequests(nil, vctx.GetMomentumStore(), vctx, filtered)
	if err != nil {
		return nil, err
	}
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcWrapTokenRequestList{Count: len(all), List: page}, nil
}

// LegacyGetAllUnsignedWrapTokenRequests is the full-materialization
// embedded.bridge.getAllUnsignedWrapTokenRequests.
func LegacyGetAllUnsignedWrapTokenRequests(vctx abi_common.VmContext, pIdx, pSize uint32) (any, error) {
	reqs, err := legacyListWrapTokenRequests(vctx)
	if err != nil {
		return nil, err
	}
	var unsigned []*bridge.WrapTokenRequest
	for _, r := range reqs {
		if r.Signature == "" {
			unsigned = append(unsigned, r)
		}
	}
	// go-zenon selectUnsignedWrapRequests backwards storage walk:
	// ascending CreationMomentumHeight, descending ID tie-break!
	slices.SortFunc(unsigned, func(a, b *bridge.WrapTokenRequest) int {
		if a.CreationMomentumHeight < b.CreationMomentumHeight {
			return -1
		}
		if a.CreationMomentumHeight > b.CreationMomentumHeight {
			return 1
		}
		return bytes.Compare(b.Id[:], a.Id[:])
	})
	all, err := enrichWrapRequests(nil, vctx.GetMomentumStore(), vctx, unsigned)
	if err != nil {
		return nil, err
	}
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcWrapTokenRequestList{Count: len(all), List: page}, nil
}

// LegacyGetAllUnwrapTokenRequests is the full-materialization
// embedded.bridge.getAllUnwrapTokenRequests.
func LegacyGetAllUnwrapTokenRequests(vctx abi_common.VmContext, pIdx, pSize uint32) (any, error) {
	all, err := legacyListAllUnwrapRequests(vctx, nil)
	if err != nil {
		return nil, err
	}
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcUnwrapTokenRequestList{Count: len(all), List: page}, nil
}

// LegacyGetAllUnwrapTokenRequestsByToAddress is the full-materialization
// embedded.bridge.getAllUnwrapTokenRequestsByToAddress.
func LegacyGetAllUnwrapTokenRequestsByToAddress(vctx abi_common.VmContext, toAddrStr string, pIdx, pSize uint32) (any, error) {
	var filter func(*bridge.UnwrapTokenRequest) bool
	if toAddrStr != "" {
		filter = func(r *bridge.UnwrapTokenRequest) bool {
			return r.ToAddress.String() == toAddrStr
		}
	}
	all, err := legacyListAllUnwrapRequests(vctx, filter)
	if err != nil {
		return nil, err
	}
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcUnwrapTokenRequestList{Count: len(all), List: page}, nil
}
