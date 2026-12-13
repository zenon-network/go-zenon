package vm_context

import (
	"github.com/zenon-network/go-zenon/common"
	"github.com/zenon-network/go-zenon/common/types"
)

func (ctx *accountVmContext) IsAcceleratorSporkEnforced() bool {
	active, err := ctx.cacheStore.IsSporkActive(types.AcceleratorSpork)
	common.DealWithErr(err)
	return active
}

func (ctx *accountVmContext) IsHtlcSporkEnforced() bool {
	active, err := ctx.cacheStore.IsSporkActive(types.HtlcSpork)
	common.DealWithErr(err)
	return active
}

func (ctx *accountVmContext) IsBridgeAndLiquiditySporkEnforced() bool {
	active, err := ctx.cacheStore.IsSporkActive(types.BridgeAndLiquiditySpork)
	common.DealWithErr(err)
	return active
}

func (ctx *accountVmContext) IsDynamicPlasmaSporkEnforced() bool {
	active, err := ctx.cacheStore.IsSporkActive(types.DynamicPlasmaSpork)
	common.DealWithErr(err)
	return active
}

func (ctx *accountVmContext) IsPtlcSporkEnforced() bool {
	active, err := ctx.cacheStore.IsSporkActive(types.PtlcSpork)
	common.DealWithErr(err)
	return active
}

// IsConsensusHardeningEnforced reports whether the 0.0.11 consensus bug-fix
// rules (zenon-network/go-zenon#358 / 0x3639/go-zenon-v1#167: #151, #154-#157,
// #160-#165) are enforced at ctx's momentum. It shares on-chain activation
// with DynamicPlasmaSpork while keeping consensus-hardening call sites
// distinct from Dynamic Plasma pricing math and leaving AccountVmContext test
// doubles unchanged.
func IsConsensusHardeningEnforced(ctx AccountVmContext) bool {
	return ctx != nil && ctx.IsDynamicPlasmaSporkEnforced()
}
