package rpc

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 14. embedded.bridge (15 Methods)
// -----------------------------------------------------------------------------

type rpcBridgeInfo struct {
	Administrator              string `json:"administrator"`
	CompressedTssECDSAPubKey   string `json:"compressedTssECDSAPubKey"`
	DecompressedTssECDSAPubKey string `json:"decompressedTssECDSAPubKey"`
	AllowKeyGen                bool   `json:"allowKeyGen"`
	Halted                     bool   `json:"halted"`
	UnhaltedAt                 uint64 `json:"unhaltedAt"`
	UnhaltDurationInMomentums  uint64 `json:"unhaltDurationInMomentums"`
	TssNonce                   uint64 `json:"tssNonce"`
	Metadata                   string `json:"metadata"`
}

type rpcOrchestratorInfo struct {
	WindowSize              uint64 `json:"windowSize"`
	KeyGenThreshold         uint32 `json:"keyGenThreshold"`
	ConfirmationsToFinality uint32 `json:"confirmationsToFinality"`
	EstimatedMomentumTime   uint32 `json:"estimatedMomentumTime"`
	AllowKeyGenHeight       uint64 `json:"allowKeyGenHeight"`
}

type rpcTokenPair struct {
	TokenStandard string     `json:"tokenStandard"`
	TokenAddress  string     `json:"tokenAddress"`
	Bridgeable    bool       `json:"bridgeable"`
	Redeemable    bool       `json:"redeemable"`
	Owned         bool       `json:"owned"`
	MinAmount     AmountJSON `json:"minAmount"`
	FeePercentage uint32     `json:"feePercentage"`
	RedeemDelay   uint32     `json:"redeemDelay"`
	Metadata      string     `json:"metadata"`
}

// rpcNetworkInfo keeps TokenPairs as nil (JSON null) when network is unknown (spec/08 §3.2)!
type rpcNetworkInfo struct {
	NetworkClass    uint32         `json:"networkClass"`
	ChainID         uint32         `json:"chainId"`
	Name            string         `json:"name"`
	ContractAddress string         `json:"contractAddress"`
	Metadata        string         `json:"metadata"`
	TokenPairs      []rpcTokenPair `json:"tokenPairs"`
}

type rpcNetworkInfoList struct {
	Count int              `json:"count"`
	List  []rpcNetworkInfo `json:"list"`
}

type rpcWrapTokenRequest struct {
	NetworkClass            uint32     `json:"networkClass"`
	ChainID                 uint32     `json:"chainId"`
	ID                      string     `json:"id"`
	ToAddress               string     `json:"toAddress"`
	TokenStandard           string     `json:"tokenStandard"`
	TokenAddress            string     `json:"tokenAddress"`
	Amount                  AmountJSON `json:"amount"`
	Fee                     AmountJSON `json:"fee"`
	Signature               string     `json:"signature"`
	CreationMomentumHeight  uint64     `json:"creationMomentumHeight"`
	Token                   *RPCToken  `json:"token"`
	ConfirmationsToFinality uint64     `json:"confirmationsToFinality"`
}

type rpcWrapTokenRequestList struct {
	Count int                   `json:"count"`
	List  []rpcWrapTokenRequest `json:"list"`
}

type rpcUnwrapTokenRequest struct {
	RegistrationMomentumHeight uint64     `json:"registrationMomentumHeight"`
	NetworkClass               uint32     `json:"networkClass"`
	ChainID                    uint32     `json:"chainId"`
	TransactionHash            string     `json:"transactionHash"`
	LogIndex                   uint32     `json:"logIndex"`
	ToAddress                  string     `json:"toAddress"`
	TokenAddress               string     `json:"tokenAddress"`
	TokenStandard              string     `json:"tokenStandard"`
	Amount                     AmountJSON `json:"amount"`
	Signature                  string     `json:"signature"`
	Redeemed                   uint8      `json:"redeemed"`
	Revoked                    uint8      `json:"revoked"`
	Token                      *RPCToken  `json:"token"`
	RedeemableIn               uint64     `json:"redeemableIn"`
}

type rpcUnwrapTokenRequestList struct {
	Count int                     `json:"count"`
	List  []rpcUnwrapTokenRequest `json:"list"`
}

type rpcFeeTokenPair struct {
	TokenStandard  string     `json:"tokenStandard"`
	AccumulatedFee AmountJSON `json:"accumulatedFee"`
}

func toRPCNetworkInfo(ni *bridge.NetworkInfo) rpcNetworkInfo {
	pairs := make([]rpcTokenPair, len(ni.TokenPairs))
	for i, tp := range ni.TokenPairs {
		pairs[i] = rpcTokenPair{
			TokenStandard: tp.TokenStandard.String(),
			TokenAddress:  tp.TokenAddress,
			Bridgeable:    tp.Bridgeable,
			Redeemable:    tp.Redeemable,
			Owned:         tp.Owned,
			MinAmount:     AmountJSON(tp.MinAmount),
			FeePercentage: tp.FeePercentage,
			RedeemDelay:   tp.RedeemDelay,
			Metadata:      tp.Metadata,
		}
	}
	return rpcNetworkInfo{
		NetworkClass:    ni.NetworkClass,
		ChainID:         ni.Id,
		Name:            ni.Name,
		ContractAddress: ni.ContractAddress,
		Metadata:        ni.Metadata,
		TokenPairs:      pairs,
	}
}

func countdownFrom(start uint64, delay uint32, height uint64) uint64 {
	if height >= start {
		if elapsed := height - start; elapsed < uint64(delay) {
			return uint64(delay) - elapsed
		}
		return 0
	}
	behind := start - height
	if behind > math.MaxUint64-uint64(delay) {
		return math.MaxUint64
	}
	return behind + uint64(delay)
}

func readBridgeConfirmationsToFinality(vctx abi_common.VmContext) (uint32, error) {
	oi, err := bridge.GetOrchestratorInfo(vctx)
	if errors.Is(err, vmerr.ErrDataNonExistent) || (err == nil && oi == nil) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return oi.ConfirmationsToFinality, nil
}

func resolveBridgeTokenContext(b *Backend, ms *chain.MomentumStore, vctx abi_common.VmContext) (abi_common.VmContext, error) {
	if b != nil {
		return b.contractVmContext(ms, types.TokenContract)
	}
	if ms == nil && vctx != nil {
		ms = vctx.GetMomentumStore()
	}
	var params *common.ProtocolParams
	var cons = (Backend{}).Consensus
	if vctx != nil {
		params = vctx.Params()
		cons = vctx.EpochStatsProvider()
	}
	if params == nil {
		params = common.AlphanetParams()
	}
	return newRPCVmContext(ms, types.TokenContract, params, cons)
}

func lookupBridgeTokenCached(tokCtx abi_common.VmContext, cache map[types.ZenonTokenStandard]*RPCToken, seen map[types.ZenonTokenStandard]bool, zts types.ZenonTokenStandard) (*RPCToken, error) {
	if seen[zts] {
		return cache[zts], nil
	}
	ti, err := token.GetTokenInfo(tokCtx, zts)
	if errors.Is(err, vmerr.ErrDataNonExistent) {
		seen[zts] = true
		cache[zts] = nil
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out *RPCToken
	if ti != nil {
		out = toRPCToken(ti)
	}
	seen[zts] = true
	cache[zts] = out
	return out, nil
}

func checkActiveBridgePair(vctx abi_common.VmContext, netClass, chainID uint32, tokenAddr string) (*bridge.TokenPair, error) {
	ni, err := bridge.GetNetworkInfo(vctx, netClass, chainID)
	if errors.Is(err, vmerr.ErrDataNonExistent) || errors.Is(err, vmerr.ErrUnknownNetwork) {
		return nil, vmerr.ErrUnknownNetwork
	}
	if err != nil {
		return nil, err
	}
	if ni == nil {
		return nil, vmerr.ErrUnknownNetwork
	}
	for i := range ni.TokenPairs {
		if ni.TokenPairs[i].TokenAddress == tokenAddr {
			cp := ni.TokenPairs[i]
			return &cp, nil
		}
	}
	return nil, vmerr.ErrTokenNotFound
}

func toRPCWrapRequest(w *bridge.WrapTokenRequest, tok *RPCToken, confirmationsToFinality uint64) rpcWrapTokenRequest {
	return rpcWrapTokenRequest{
		NetworkClass:            w.NetworkClass,
		ChainID:                 w.ChainId,
		ID:                      w.Id.String(),
		ToAddress:               w.ToAddress,
		TokenStandard:           w.TokenStandard.String(),
		TokenAddress:            w.TokenAddress,
		Amount:                  AmountJSON(w.Amount),
		Fee:                     AmountJSON(w.Fee),
		Signature:               w.Signature,
		CreationMomentumHeight:  w.CreationMomentumHeight,
		Token:                   tok,
		ConfirmationsToFinality: confirmationsToFinality,
	}
}

func toRPCUnwrapRequest(u *bridge.UnwrapTokenRequest, tok *RPCToken, redeemableIn uint64) rpcUnwrapTokenRequest {
	return rpcUnwrapTokenRequest{
		RegistrationMomentumHeight: u.RegistrationMomentumHeight,
		NetworkClass:               u.NetworkClass,
		ChainID:                    u.ChainId,
		TransactionHash:            u.TransactionHash.String(),
		LogIndex:                   u.LogIndex,
		ToAddress:                  u.ToAddress.String(),
		TokenAddress:               u.TokenAddress,
		TokenStandard:              u.TokenStandard.String(),
		Amount:                     AmountJSON(u.Amount),
		Signature:                  u.Signature,
		Redeemed:                   u.Redeemed,
		Revoked:                    u.Revoked,
		Token:                      tok,
		RedeemableIn:               redeemableIn,
	}
}

func enrichWrapRequests(b *Backend, ms *chain.MomentumStore, vctx abi_common.VmContext, raw []*bridge.WrapTokenRequest) ([]rpcWrapTokenRequest, error) {
	var frontierH uint64
	if f := vctx.FrontierMomentum(); f != nil {
		frontierH = f.Height
	}
	ctf, err := readBridgeConfirmationsToFinality(vctx)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return []rpcWrapTokenRequest{}, nil
	}
	tokCtx, err := resolveBridgeTokenContext(b, ms, vctx)
	if err != nil {
		return nil, err
	}
	tokCache := make(map[types.ZenonTokenStandard]*RPCToken, 4)
	tokSeen := make(map[types.ZenonTokenStandard]bool, 4)
	out := make([]rpcWrapTokenRequest, 0, len(raw))
	for _, r := range raw {
		tok, err := lookupBridgeTokenCached(tokCtx, tokCache, tokSeen, r.TokenStandard)
		if err != nil {
			return nil, err
		}
		rem := countdownFrom(r.CreationMomentumHeight, ctf, frontierH)
		out = append(out, toRPCWrapRequest(r, tok, rem))
	}
	return out, nil
}

// listAllBridgeNetworks lists every [0x05] network. ctx is polled before
// the iterator is opened (so a cancelled request fails even with no network
// stored), before every entry and once the walk has finished (LUP-194).
func listAllBridgeNetworks(ctx context.Context, vctx abi_common.VmContext) ([]rpcNetworkInfo, error) {
	if err := listCtxErr(ctx); err != nil {
		return nil, err
	}
	it, err := vctx.NewStorageIter([]byte{bridge.PrefixNetworkInfo})
	if err != nil {
		return nil, err
	}
	defer it.Close()

	var all []rpcNetworkInfo
	for it.First(); it.Valid(); it.Next() {
		if err := listCtxErr(ctx); err != nil {
			return nil, err
		}
		sub := it.Key()
		if len(sub) < 9 || sub[0] != bridge.PrefixNetworkInfo {
			continue
		}
		netClass := binary.BigEndian.Uint32(sub[1:5])
		chainID := binary.BigEndian.Uint32(sub[5:9])
		if ni, err := bridge.GetNetworkInfo(vctx, netClass, chainID); err == nil && ni != nil {
			all = append(all, toRPCNetworkInfo(ni))
		}
	}
	if err := it.Error(); err != nil {
		return nil, err
	}
	if err := listCtxErr(ctx); err != nil {
		return nil, err
	}
	return all, nil
}

type bridgeAPI struct {
	b *Backend
}

func registerEmbeddedBridgeAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.bridge")
	api := &bridgeAPI{b: b}
	d.RegisterMethod("embedded.bridge.getBridgeInfo", api.getBridgeInfo)
	d.RegisterMethod("embedded.bridge.getSecurityInfo", api.getSecurityInfo)
	d.RegisterMethod("embedded.bridge.getOrchestratorInfo", api.getOrchestratorInfo)
	d.RegisterMethod("embedded.bridge.getTimeChallengesInfo", api.getTimeChallengesInfo)
	d.RegisterMethod("embedded.bridge.getNetworkInfo", api.getNetworkInfo)
	d.RegisterMethod("embedded.bridge.getAllNetworks", api.getAllNetworks)
	d.RegisterMethod("embedded.bridge.getWrapTokenRequestById", api.getWrapTokenRequestById)
	d.RegisterMethod("embedded.bridge.getAllWrapTokenRequests", api.getAllWrapTokenRequests)
	d.RegisterMethod("embedded.bridge.getAllWrapTokenRequestsByToAddress", api.getAllWrapTokenRequestsByToAddress)
	d.RegisterMethod("embedded.bridge.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId", api.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId)
	d.RegisterMethod("embedded.bridge.getAllUnsignedWrapTokenRequests", api.getAllUnsignedWrapTokenRequests)
	d.RegisterMethod("embedded.bridge.getUnwrapTokenRequestByHashAndLog", api.getUnwrapTokenRequestByHashAndLog)
	d.RegisterMethod("embedded.bridge.getAllUnwrapTokenRequests", api.getAllUnwrapTokenRequests)
	d.RegisterMethod("embedded.bridge.getAllUnwrapTokenRequestsByToAddress", api.getAllUnwrapTokenRequestsByToAddress)
	d.RegisterMethod("embedded.bridge.getFeeTokenPair", api.getFeeTokenPair)
}

// 1. embedded.bridge.getBridgeInfo([])
func (api *bridgeAPI) getBridgeInfo(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	bi, err := bridge.GetBridgeInfo(vctx)
	if err != nil {
		return nil, err
	}
	return rpcBridgeInfo{
		Administrator:              bi.Administrator.String(),
		CompressedTssECDSAPubKey:   bi.CompressedTssECDSAPubKey,
		DecompressedTssECDSAPubKey: bi.DecompressedTssECDSAPubKey,
		AllowKeyGen:                bi.AllowKeyGen,
		Halted:                     bi.Halted,
		UnhaltedAt:                 bi.UnhaltedAt,
		UnhaltDurationInMomentums:  bi.UnhaltDurationInMomentums,
		TssNonce:                   bi.TssNonce,
		Metadata:                   bi.Metadata,
	}, nil
}

// 2. embedded.bridge.getSecurityInfo([])
func (api *bridgeAPI) getSecurityInfo(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	return querySecurityInfo(api.b, types.BridgeContract)
}

// 3. embedded.bridge.getOrchestratorInfo([])
func (api *bridgeAPI) getOrchestratorInfo(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	oi, err := bridge.GetOrchestratorInfo(vctx)
	if err != nil {
		return nil, err
	}
	return rpcOrchestratorInfo{
		WindowSize:              oi.WindowSize,
		KeyGenThreshold:         oi.KeyGenThreshold,
		ConfirmationsToFinality: oi.ConfirmationsToFinality,
		EstimatedMomentumTime:   oi.EstimatedMomentumTime,
		AllowKeyGenHeight:       oi.AllowKeyGenHeight,
	}, nil
}

// 4. embedded.bridge.getTimeChallengesInfo([]) -> PascalCase!
func (api *bridgeAPI) getTimeChallengesInfo(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	return queryTimeChallengesInfo(api.b, types.BridgeContract, bridgeTimeChallengeMethods)
}

// 5. embedded.bridge.getNetworkInfo([class, chainId]) -> tokenPairs: null if unknown!
func (api *bridgeAPI) getNetworkInfo(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 2, 2)
	if err != nil {
		return nil, err
	}
	netClass, err := decodeArg[uint32](params, 0)
	if err != nil {
		return nil, err
	}
	chainID, err := decodeArg[uint32](params, 1)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	ni, err := bridge.GetNetworkInfo(vctx, netClass, chainID)
	if err != nil || ni == nil {
		// Spec/08 §3.2 & P7-31: absent network emits zero networkClass/chainId,
		// metadata "{}", and tokenPairs: null!
		return rpcNetworkInfo{
			NetworkClass: 0,
			ChainID:      0,
			Metadata:     "{}",
			TokenPairs:   nil,
		}, nil
	}
	return toRPCNetworkInfo(ni), nil
}

// 6. embedded.bridge.getAllNetworks([pIdx, pSize<=1024])
func (api *bridgeAPI) getAllNetworks(ctx context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	all, err := listAllBridgeNetworks(ctx, vctx)
	if err != nil {
		return nil, err
	}
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcNetworkInfoList{Count: len(all), List: page}, nil
}

// 7. embedded.bridge.getWrapTokenRequestById([id])
func (api *bridgeAPI) getWrapTokenRequestById(_ context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	req, err := bridge.GetWrapTokenRequestById(vctx, id)
	if err != nil {
		return nil, toRPCError(err)
	}
	if req == nil {
		return nil, toRPCError(vmerr.ErrDataNonExistent)
	}
	enriched, err := enrichWrapRequests(api.b, ms, vctx, []*bridge.WrapTokenRequest{req})
	if err != nil {
		return nil, err
	}
	return enriched[0], nil
}

//  8. embedded.bridge.getAllWrapTokenRequests([pIdx, pSize])
//     LUP-194: storage key order is the response order, so only the page is
//     ABI-decoded; the rest of the prefix is counted by key.
func (api *bridgeAPI) getAllWrapTokenRequests(ctx context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	page, count, err := scanWrapRequestPage(ctx, api.b, ms, vctx, nil, nil, pIdx, pSize)
	if err != nil {
		return nil, err
	}
	return rpcWrapTokenRequestList{Count: count, List: page}, nil
}

//  9. embedded.bridge.getAllWrapTokenRequestsByToAddress([toAddr, pIdx, pSize])
//     go-zenon parity (#95): toAddr is lowercased; empty toAddr matches all requests.
func (api *bridgeAPI) getAllWrapTokenRequestsByToAddress(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 3, 3)
	if err != nil {
		return nil, err
	}
	toAddr, err := decodeArg[string](params, 0)
	if err != nil {
		return nil, err
	}
	pIdx, pSize, err := decodePageParams(params, 1, MaxPageSize)
	if err != nil {
		return nil, err
	}
	toAddr = strings.ToLower(toAddr)
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	var candidate func([]byte) bool
	var match func(*bridge.WrapTokenRequest) bool
	if toAddr != "" {
		candidate = containsBytes([]byte(toAddr))
		match = func(r *bridge.WrapTokenRequest) bool {
			return r.ToAddress == toAddr
		}
	}
	page, count, err := scanWrapRequestPage(ctx, api.b, ms, vctx, candidate, match, pIdx, pSize)
	if err != nil {
		return nil, err
	}
	return rpcWrapTokenRequestList{Count: count, List: page}, nil
}

//  10. embedded.bridge.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId([toAddr, class, chainId, pIdx, pSize])
//     go-zenon parity (#95): toAddr is lowercased; empty toAddr matches every request on (class, chainId).
func (api *bridgeAPI) getAllWrapTokenRequestsByToAddressNetworkClassAndChainId(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 5, 5)
	if err != nil {
		return nil, err
	}
	toAddr, err := decodeArg[string](params, 0)
	if err != nil {
		return nil, err
	}
	netClass, err := decodeArg[uint32](params, 1)
	if err != nil {
		return nil, err
	}
	chainID, err := decodeArg[uint32](params, 2)
	if err != nil {
		return nil, err
	}
	pIdx, pSize, err := decodePageParams(params, 3, MaxPageSize)
	if err != nil {
		return nil, err
	}
	toAddr = strings.ToLower(toAddr)
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	var candidate func([]byte) bool
	if toAddr != "" {
		candidate = containsBytes([]byte(toAddr))
	}
	match := func(r *bridge.WrapTokenRequest) bool {
		return r.NetworkClass == netClass && r.ChainId == chainID && (toAddr == "" || r.ToAddress == toAddr)
	}
	page, count, err := scanWrapRequestPage(ctx, api.b, ms, vctx, candidate, match, pIdx, pSize)
	if err != nil {
		return nil, err
	}
	return rpcWrapTokenRequestList{Count: count, List: page}, nil
}

// 11. embedded.bridge.getAllUnsignedWrapTokenRequests([pIdx, pSize]) -> OLDEST-FIRST (spec/08 §3.2)!
func (api *bridgeAPI) getAllUnsignedWrapTokenRequests(ctx context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	page, count, err := scanUnsignedWrapRequestPage(ctx, api.b, ms, vctx, pIdx, pSize)
	if err != nil {
		return nil, err
	}
	return rpcWrapTokenRequestList{Count: count, List: page}, nil
}

// 12. embedded.bridge.getUnwrapTokenRequestByHashAndLog([txHash, logIdx])
func (api *bridgeAPI) getUnwrapTokenRequestByHashAndLog(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 2, 2)
	if err != nil {
		return nil, err
	}
	txHash, err := decodeHashArg(params, 0)
	if err != nil {
		return nil, err
	}
	logIdx, err := decodeArg[uint32](params, 1)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	req, err := bridge.GetUnwrapTokenRequest(vctx, txHash, logIdx)
	if err != nil {
		return nil, toRPCError(err)
	}
	if req == nil {
		return nil, toRPCError(vmerr.ErrDataNonExistent)
	}
	pair, err := checkActiveBridgePair(vctx, req.NetworkClass, req.ChainId, req.TokenAddress)
	if err != nil {
		return nil, toRPCError(err)
	}
	tokCtx, err := resolveBridgeTokenContext(api.b, ms, vctx)
	if err != nil {
		return nil, err
	}
	tokCache := make(map[types.ZenonTokenStandard]*RPCToken, 1)
	tokSeen := make(map[types.ZenonTokenStandard]bool, 1)
	tok, err := lookupBridgeTokenCached(tokCtx, tokCache, tokSeen, req.TokenStandard)
	if err != nil {
		return nil, err
	}
	var frontierH uint64
	if f := vctx.FrontierMomentum(); f != nil {
		frontierH = f.Height
	}
	rem := countdownFrom(req.RegistrationMomentumHeight, pair.RedeemDelay, frontierH)
	return toRPCUnwrapRequest(req, tok, rem), nil
}

// 13. embedded.bridge.getAllUnwrapTokenRequests([pIdx, pSize])
func (api *bridgeAPI) getAllUnwrapTokenRequests(ctx context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	page, count, err := scanUnwrapRequestPage(ctx, api.b, ms, vctx, nil, nil, pIdx, pSize)
	if err != nil {
		return nil, err
	}
	return rpcUnwrapTokenRequestList{Count: count, List: page}, nil
}

//  14. embedded.bridge.getAllUnwrapTokenRequestsByToAddress([toAddr, pIdx, pSize])
//     go-zenon parity (#95): empty toAddr matches every active unwrap request;
//     unparseable non-empty toAddr still scans storage (returning empty list if valid).
func (api *bridgeAPI) getAllUnwrapTokenRequestsByToAddress(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 3, 3)
	if err != nil {
		return nil, err
	}
	toAddrStr, err := decodeArg[string](params, 0)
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
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	if toAddrStr == "" {
		page, count, err := scanUnwrapRequestPage(ctx, api.b, ms, vctx, nil, nil, pIdx, pSize)
		if err != nil {
			return nil, err
		}
		return rpcUnwrapTokenRequestList{Count: count, List: page}, nil
	}
	var candidate func([]byte) bool
	if toAddr, parseErr := types.ParseAddress(toAddrStr); parseErr == nil {
		candidate = containsBytes(toAddr[:])
	}
	matchToAddr := func(addr types.Address) bool {
		return addr.String() == toAddrStr
	}
	page, count, err := scanUnwrapRequestPage(ctx, api.b, ms, vctx, candidate, matchToAddr, pIdx, pSize)
	if err != nil {
		return nil, err
	}
	return rpcUnwrapTokenRequestList{Count: count, List: page}, nil
}

// 15. embedded.bridge.getFeeTokenPair([zts]) -> {"tokenStandard","accumulatedFee"}
func (api *bridgeAPI) getFeeTokenPair(_ context.Context, raw json.RawMessage) (any, error) {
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
	vctx, err := api.b.contractVmContext(ms, types.BridgeContract)
	if err != nil {
		return nil, err
	}
	ftp, err := bridge.GetFeeTokenPair(vctx, zts)
	if errors.Is(err, vmerr.ErrDataNonExistent) || (err == nil && ftp == nil) {
		return rpcFeeTokenPair{
			TokenStandard:  zts.String(),
			AccumulatedFee: AmountJSON(common.ZeroUint256()),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	return rpcFeeTokenPair{
		TokenStandard:  ftp.TokenStandard.String(),
		AccumulatedFee: AmountJSON(ftp.AccumulatedFee),
	}, nil
}
