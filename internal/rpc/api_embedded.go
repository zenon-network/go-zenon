package rpc

import (
	"context"
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// Shared Embedded Contract JSON Schemas (Rewards, QSR Deposits, TimeChallenges)
// -----------------------------------------------------------------------------

type rpcUncollectedReward struct {
	Address   string     `json:"address"`
	ZnnAmount AmountJSON `json:"znnAmount"`
	QsrAmount AmountJSON `json:"qsrAmount"`
}

type rpcRewardHistoryEntry struct {
	Epoch     uint64     `json:"epoch"`
	ZnnAmount AmountJSON `json:"znnAmount"`
	QsrAmount AmountJSON `json:"qsrAmount"`
}

type rpcRewardHistoryList struct {
	Count int64                   `json:"count"`
	List  []rpcRewardHistoryEntry `json:"list"`
}

func queryDepositedQsr(b *Backend, contractAddr types.Address, addr types.Address) (AmountJSON, error) {
	ms, rel, err := requireMomentumStore(b)
	if err != nil {
		return AmountJSON(common.ZeroUint256()), err
	}
	defer rel()
	vctx, err := b.contractVmContext(ms, contractAddr)
	if err != nil {
		return AmountJSON(common.ZeroUint256()), err
	}
	dep, err := abi_common.GetQsrDeposit(vctx, addr)
	if err != nil {
		return AmountJSON(common.ZeroUint256()), err
	}
	return AmountJSON(dep.Qsr), nil
}

func queryUncollectedReward(b *Backend, contractAddr types.Address, addr types.Address) (rpcUncollectedReward, error) {
	ms, rel, err := requireMomentumStore(b)
	if err != nil {
		return rpcUncollectedReward{}, err
	}
	defer rel()
	vctx, err := b.contractVmContext(ms, contractAddr)
	if err != nil {
		return rpcUncollectedReward{}, err
	}
	dep, err := abi_common.GetRewardDeposit(vctx, addr)
	if err != nil {
		return rpcUncollectedReward{}, err
	}
	return rpcUncollectedReward{
		Address:   addr.String(),
		ZnnAmount: AmountJSON(dep.Znn),
		QsrAmount: AmountJSON(dep.Qsr),
	}, nil
}

// queryRewardHistoryByPage serves the four getFrontierRewardByPage endpoints
// with exact go-zenon getFrontierRewardByPage semantics (#92):
//   - Count is lastEpochUpdate.LastEpoch + 1 (0 before any epoch update).
//   - Starting at epoch = LastEpoch - int64(pageIndex)*int64(pageSize), walks
//     down at most pageSize epochs >= 0 via exact-key point lookups (zero-filling
//     epochs with no stored reward record).
func queryRewardHistoryByPage(ctx context.Context, b *Backend, contractAddr types.Address, addr types.Address, pageIndex, pageSize uint32) (rpcRewardHistoryList, error) {
	if ctx != nil && ctx.Err() != nil {
		return rpcRewardHistoryList{}, ctx.Err()
	}
	ms, rel, err := requireMomentumStore(b)
	if err != nil {
		return rpcRewardHistoryList{}, err
	}
	defer rel()
	vctx, err := b.contractVmContext(ms, contractAddr)
	if err != nil {
		return rpcRewardHistoryList{}, err
	}

	le, err := abi_common.GetLastEpochUpdate(vctx)
	if err != nil {
		return rpcRewardHistoryList{}, err
	}
	epoch := int64(-1)
	if le.LastEpoch >= 0 {
		epoch = le.LastEpoch - int64(pageIndex)*int64(pageSize)
	}
	n := 0
	if epoch >= 0 {
		n = int(pageSize)
		if epoch < int64(pageSize) {
			n = int(epoch) + 1
		}
	}
	out := rpcRewardHistoryList{
		Count: le.LastEpoch + 1,
		List:  make([]rpcRewardHistoryEntry, 0, n),
	}
	for remaining := pageSize; remaining > 0 && epoch >= 0; remaining-- {
		if ctx != nil && ctx.Err() != nil {
			return rpcRewardHistoryList{}, ctx.Err()
		}
		e := uint64(epoch)
		rec, err := abi_common.GetRewardDepositHistory(vctx, addr, e)
		if err != nil {
			return rpcRewardHistoryList{}, err
		}
		out.List = append(out.List, rpcRewardHistoryEntry{
			Epoch:     e,
			ZnnAmount: AmountJSON(rec.Znn),
			QsrAmount: AmountJSON(rec.Qsr),
		})
		epoch--
	}
	return out, nil
}

func computeRevokeWindow(regTime, nowUnix, lockTime, revokeThresh int64) (isRevocable bool, cooldown int64) {
	if lockTime <= 0 || nowUnix < regTime {
		return false, revokeThresh
	}
	mod := (nowUnix - regTime) % lockTime
	if mod >= revokeThresh {
		return true, lockTime - mod
	}
	return false, revokeThresh - mod
}

func registerEmbeddedCoreAPIs(d *Dispatcher, b *Backend, enabled map[string]bool) {
	if enabled["embedded.pillar"] {
		registerEmbeddedPillarAPI(d, b)
	}
	if enabled["embedded.plasma"] {
		registerEmbeddedPlasmaAPI(d, b)
	}
	if enabled["embedded.sentinel"] {
		registerEmbeddedSentinelAPI(d, b)
	}
	if enabled["embedded.stake"] {
		registerEmbeddedStakeAPI(d, b)
	}
	if enabled["embedded.token"] {
		registerEmbeddedTokenAPI(d, b)
	}
	if enabled["embedded.spork"] {
		registerEmbeddedSporkAPI(d, b)
	}
}

func registerEmbeddedExtAPIs(d *Dispatcher, b *Backend, enabled map[string]bool) {
	if enabled["embedded.swap"] {
		registerEmbeddedSwapAPI(d, b)
	}
	if enabled["embedded.accelerator"] {
		registerEmbeddedAcceleratorAPI(d, b)
	}
	if enabled["embedded.htlc"] {
		registerEmbeddedHTLCAPI(d, b)
	}
	if enabled["embedded.ptlc"] {
		registerEmbeddedPTLCAPI(d, b)
	}
	if enabled["embedded.bridge"] {
		registerEmbeddedBridgeAPI(d, b)
	}
	if enabled["embedded.liquidity"] {
		registerEmbeddedLiquidityAPI(d, b)
	}
}

// -----------------------------------------------------------------------------
// Shared SecurityInfo & TimeChallengesInfo (PascalCase!) for Bridge & Liquidity
// -----------------------------------------------------------------------------

type rpcSecurityInfo struct {
	Guardians          []string `json:"guardians"`
	GuardiansVotes     []string `json:"guardiansVotes"`
	AdministratorDelay uint64   `json:"administratorDelay"`
	SoftDelay          uint64   `json:"softDelay"`
}

// RPCTimeChallengeList wraps PascalCase TimeChallengeInfo items in
// {"count": len, "list": [...]} for Bridge and Liquidity getTimeChallengesInfo (P7-10).
type RPCTimeChallengeList struct {
	Count int                    `json:"count"`
	List  []RPCTimeChallengeInfo `json:"list"`
}

func querySecurityInfo(b *Backend, contractAddr types.Address) (rpcSecurityInfo, error) {
	ms, rel, err := requireMomentumStore(b)
	if err != nil {
		return rpcSecurityInfo{}, err
	}
	defer rel()
	vctx, err := b.contractVmContext(ms, contractAddr)
	if err != nil {
		return rpcSecurityInfo{}, err
	}
	si, err := abi_common.GetSecurityInfo(vctx)
	if err != nil {
		return rpcSecurityInfo{}, err
	}
	guardians := make([]string, len(si.Guardians))
	for i, g := range si.Guardians {
		guardians[i] = g.String()
	}
	votes := make([]string, len(si.GuardiansVotes))
	for i, v := range si.GuardiansVotes {
		votes[i] = v.String()
	}
	return rpcSecurityInfo{
		Guardians:          guardians,
		GuardiansVotes:     votes,
		AdministratorDelay: si.AdministratorDelay,
		SoftDelay:          si.SoftDelay,
	}, nil
}

var (
	bridgeTimeChallengeMethods    = []string{"NominateGuardians", "ChangeTssECDSAPubKey", "ChangeAdministrator", "SetTokenPair"}
	liquidityTimeChallengeMethods = []string{"NominateGuardians", "SetTokenTuple", "ChangeAdministrator", "SetAdditionalReward"}
)

// queryTimeChallengesInfo returns {"count": len, "list": [...]} with PascalCase
// RPCTimeChallengeInfo entries in exact go-zenon method order (P7-10, spec/08 §3.1–§3.2)!
func queryTimeChallengesInfo(b *Backend, contractAddr types.Address, methods []string) (RPCTimeChallengeList, error) {
	ms, rel, err := requireMomentumStore(b)
	if err != nil {
		return RPCTimeChallengeList{}, err
	}
	defer rel()
	vctx, err := b.contractVmContext(ms, contractAddr)
	if err != nil {
		return RPCTimeChallengeList{}, err
	}

	out := make([]RPCTimeChallengeInfo, 0, len(methods))
	for _, mName := range methods {
		tc, err := abi_common.GetTimeChallengeInfo(vctx, mName)
		if errors.Is(err, vmerr.ErrDataNonExistent) {
			continue
		}
		if err != nil {
			return RPCTimeChallengeList{}, err
		}
		if tc == nil || (tc.ChallengeStartHeight == 0 && tc.ParamsHash == types.ZeroHash) {
			continue
		}
		out = append(out, RPCTimeChallengeInfo{
			MethodName:           tc.MethodName,
			ParamsHash:           tc.ParamsHash.String(),
			ChallengeStartHeight: tc.ChallengeStartHeight,
		})
	}
	return RPCTimeChallengeList{
		Count: len(out),
		List:  out,
	}, nil
}
