package main

import (
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/accelerator"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/htlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/liquidity"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/ptlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/sentinel"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/swap"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
)

func TestFuzzerABIPackSanity(t *testing.T) {
	var raw [20]byte
	raw[19] = 1
	addr := types.Address(raw)
	pub := make([]byte, 32)
	pub[0] = 7
	monthSec := int64(30 * 86400)

	cases := []struct {
		name   string
		a      abi.ABI
		method string
		args   []any
	}{
		// Phase 3 Bridge (all 20 methods)
		{"Bridge.WrapToken", bridge.ABI(), "WrapToken", []any{uint32(2), uint32(1), "0x0000000000000000000000000000000000000001"}},
		{"Bridge.UpdateWrapRequest", bridge.ABI(), "UpdateWrapRequest", []any{types.ZeroHash, "AAAA"}},
		{"Bridge.SetNetwork", bridge.ABI(), "SetNetwork", []any{uint32(2), uint32(1), "eth", "0x1", "{}"}},
		{"Bridge.RemoveNetwork", bridge.ABI(), "RemoveNetwork", []any{uint32(2), uint32(1)}},
		{"Bridge.SetTokenPair", bridge.ABI(), "SetTokenPair", []any{uint32(2), uint32(1), ZNN(), "0x1", true, true, true, Coins(1), uint32(10), uint32(10), "{}"}},
		{"Bridge.SetNetworkMetadata", bridge.ABI(), "SetNetworkMetadata", []any{uint32(2), uint32(1), "{}"}},
		{"Bridge.RemoveTokenPair", bridge.ABI(), "RemoveTokenPair", []any{uint32(2), uint32(1), ZNN(), "0x1"}},
		{"Bridge.Halt", bridge.ABI(), "Halt", []any{""}},
		{"Bridge.Unhalt", bridge.ABI(), "Unhalt", nil},
		{"Bridge.Emergency", bridge.ABI(), "Emergency", nil},
		{"Bridge.ChangeTssECDSAPubKey", bridge.ABI(), "ChangeTssECDSAPubKey", []any{"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "AAAA", "AAAA"}},
		{"Bridge.ChangeAdministrator", bridge.ABI(), "ChangeAdministrator", []any{addr}},
		{"Bridge.ProposeAdministrator", bridge.ABI(), "ProposeAdministrator", []any{addr}},
		{"Bridge.SetAllowKeyGen", bridge.ABI(), "SetAllowKeyGen", []any{true}},
		{"Bridge.SetBridgeMetadata", bridge.ABI(), "SetBridgeMetadata", []any{"{}"}},
		{"Bridge.UnwrapToken", bridge.ABI(), "UnwrapToken", []any{uint32(2), uint32(1), types.ZeroHash, uint32(0), addr, "0x1", Coins(1), "AAAA"}},
		{"Bridge.RevokeUnwrapRequest", bridge.ABI(), "RevokeUnwrapRequest", []any{types.ZeroHash, uint32(0)}},
		{"Bridge.Redeem", bridge.ABI(), "Redeem", []any{types.ZeroHash, uint32(0)}},
		{"Bridge.NominateGuardians", bridge.ABI(), "NominateGuardians", []any{[]types.Address{addr}}},
		{"Bridge.SetOrchestratorInfo", bridge.ABI(), "SetOrchestratorInfo", []any{uint64(10), uint32(5), uint32(5), uint32(5)}},

		// Phase 3 Liquidity (all 15 methods)
		{"Liquidity.Update", liquidity.ABI(), "Update", nil},
		{"Liquidity.Donate", liquidity.ABI(), "Donate", nil},
		{"Liquidity.Fund", liquidity.ABI(), "Fund", []any{Coins(1), Coins(1)}},
		{"Liquidity.BurnZnn", liquidity.ABI(), "BurnZnn", []any{Coins(1)}},
		{"Liquidity.SetTokenTuple", liquidity.ABI(), "SetTokenTuple", []any{[]string{ZNN().String()}, []uint32{5000}, []uint32{5000}, []common.Uint256{Coins(1)}}},
		{"Liquidity.SetIsHalted", liquidity.ABI(), "SetIsHalted", []any{true}},
		{"Liquidity.SetAdditionalReward", liquidity.ABI(), "SetAdditionalReward", []any{Coins(1), Coins(1)}},
		{"Liquidity.NominateGuardians", liquidity.ABI(), "NominateGuardians", []any{[]types.Address{addr}}},
		{"Liquidity.ProposeAdministrator", liquidity.ABI(), "ProposeAdministrator", []any{addr}},
		{"Liquidity.ChangeAdministrator", liquidity.ABI(), "ChangeAdministrator", []any{addr}},
		{"Liquidity.Emergency", liquidity.ABI(), "Emergency", nil},
		{"Liquidity.LiquidityStake", liquidity.ABI(), "LiquidityStake", []any{monthSec}},
		{"Liquidity.CancelLiquidityStake", liquidity.ABI(), "CancelLiquidityStake", []any{types.ZeroHash}},
		{"Liquidity.UnlockLiquidityStakeEntries", liquidity.ABI(), "UnlockLiquidityStakeEntries", nil},
		{"Liquidity.CollectReward", liquidity.ABI(), "CollectReward", nil},

		// Phase 4B all 12 contract ABI fuzz seeds
		{"Seed.Plasma", plasma.ABI(), "Fuse", []any{addr}},
		{"Seed.Token", token.ABI(), "IssueToken", []any{"Mut", "MUT", "mut.dev", Coins(10), Coins(100), uint8(8), true, true, true}},
		{"Seed.Pillar", pillar.ABI(), "Delegate", []any{"Pillar1"}},
		{"Seed.Stake", stake.ABI(), "Stake", []any{monthSec}},
		{"Seed.Htlc", htlc.ABI(), "Create", []any{addr, int64(2_000_000_000), uint8(0), uint8(32), make([]byte, 32)}},
		{"Seed.Ptlc", ptlc.ABI(), "Create", []any{int64(2_000_000_000), ptlc.PointTypeEd25519, pub, addr}},
		{"Seed.Sentinel", sentinel.ABI(), "Register", nil},
		{"Seed.Accelerator", accelerator.ABI(), "Donate", nil},
		{"Seed.Spork", spork.ABI(), "CreateSpork", []any{"x", "y"}},
		{"Seed.Swap", swap.ABI(), "RetrieveAssets", []any{"a", "b"}},
	}

	for _, tc := range cases {
		b, err := packABI(tc.a, tc.method, tc.args...)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(b) < 4 {
			t.Fatalf("%s: packed len %d < 4", tc.name, len(b))
		}
	}
}
