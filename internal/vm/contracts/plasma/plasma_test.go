package plasma_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type plasmaTestCtx struct {
	overlay  *storage.FlatOverlay
	as       *chain.AccountStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
}

func newPlasmaTestCtx(height uint64, params *common.ProtocolParams) *plasmaTestCtx {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &plasmaTestCtx{
		overlay:  ov,
		as:       chain.NewAccountStoreOverlay(types.PlasmaContract, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: 1_700_000_000},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *plasmaTestCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *plasmaTestCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *plasmaTestCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *plasmaTestCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *plasmaTestCtx) Params() *common.ProtocolParams                { return c.params }
func (c *plasmaTestCtx) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (c *plasmaTestCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *plasmaTestCtx) SporkMask() uint8                              { return 0 }
func (c *plasmaTestCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *plasmaTestCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *plasmaTestCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *plasmaTestCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *plasmaTestCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *plasmaTestCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *plasmaTestCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *plasmaTestCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.PlasmaContract, to, zts, amount, data)
}

func TestPlasmaSelectorsAndSporkVariant(t *testing.T) {
	t.Parallel()

	a := plasma.ABI()
	checks := []struct {
		name string
		sig  string
		want [4]byte
	}{
		{"Fuse", "Fuse(address)", plasma.SelectorFuse},
		{"CancelFuse", "CancelFuse(hash)", plasma.SelectorCancelFuse},
		{"SetVariables", "SetVariables(uint64,uint64,uint64,uint8,uint8)", plasma.SelectorSetVariables},
	}
	for _, tc := range checks {
		m, ok := a.Methods[tc.name]
		if !ok || m.Sig() != tc.sig {
			t.Fatalf("method %s sig = %q, want %q", tc.name, m.Sig(), tc.sig)
		}
		sum := crypto.SHA3256([]byte(tc.sig))
		var h4 [4]byte
		copy(h4[:], sum[:4])
		if m.Id() != tc.want || h4 != tc.want {
			t.Fatalf("method %s selector = %x, want %x", tc.name, m.Id(), tc.want)
		}
	}

	preDP := plasma.NewContract(common.AlphanetParams(), false)
	if preDP.Address() != types.PlasmaContract {
		t.Fatalf("address mismatch")
	}
	if _, ok := preDP.GetMethod(plasma.SelectorFuse); !ok {
		t.Fatalf("pre-DP missing Fuse")
	}
	if _, ok := preDP.GetMethod(plasma.SelectorCancelFuse); !ok {
		t.Fatalf("pre-DP missing CancelFuse")
	}
	if _, ok := preDP.GetMethod(plasma.SelectorSetVariables); ok {
		t.Fatalf("pre-DP MUST NOT expose SetVariables")
	}

	postDP := plasma.NewContract(common.AlphanetParams(), true)
	if _, ok := postDP.GetMethod(plasma.SelectorSetVariables); !ok {
		t.Fatalf("post-DP missing SetVariables")
	}
}

func TestPlasmaFuseAndCancelFuseLifecycle(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	contract := plasma.NewContract(params, false)
	fuseM, _ := contract.GetMethod(plasma.SelectorFuse)
	cancelM, _ := contract.GetMethod(plasma.SelectorCancelFuse)

	owner := types.Address{0x00, 0x10}
	ben := types.Address{0x00, 0x20}
	fuseData, err := plasma.ABI().PackMethod("Fuse", ben)
	if err != nil {
		t.Fatalf("pack Fuse: %v", err)
	}

	// Send checks: bad data, wrong token, < 10 QSR, non-multiple of 1 QSR, dirty padding repack.
	if err := fuseM.ValidateSendBlock(&nom.AccountBlock{Address: owner, TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(1_000_000_000), Data: []byte{1, 2}}); !errors.Is(err, vmerr.ErrUnpackError) {
		t.Fatalf("bad Fuse data = %v, want ErrUnpackError", err)
	}
	if err := fuseM.ValidateSendBlock(&nom.AccountBlock{Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(1_000_000_000), Data: fuseData}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("ZNN Fuse = %v, want ErrInvalidTokenOrAmount", err)
	}
	if err := fuseM.ValidateSendBlock(&nom.AccountBlock{Address: owner, TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(999_999_999), Data: fuseData}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("<10 QSR Fuse = %v, want ErrInvalidTokenOrAmount", err)
	}
	if err := fuseM.ValidateSendBlock(&nom.AccountBlock{Address: owner, TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(1_050_000_000), Data: fuseData}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("non-multiple 1 QSR Fuse = %v, want ErrInvalidTokenOrAmount", err)
	}

	// Dirty high address padding bytes must be scrubbed on ValidateSendBlock repack (Quirk 3/6).
	dirtyFuse := append([]byte(nil), fuseData...)
	dirtyFuse[4] = 0xff
	blkDirty := &nom.AccountBlock{Address: owner, TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(1_000_000_000), Data: dirtyFuse}
	if err := fuseM.ValidateSendBlock(blkDirty); err != nil {
		t.Fatalf("dirty Fuse ValidateSendBlock: %v", err)
	}
	if !bytes.Equal(blkDirty.Data, fuseData) {
		t.Fatalf("Fuse did not canonically repack dirty padding")
	}

	// Execute Fuse at height 100 -> expirationHeight = 3700.
	ctx := newPlasmaTestCtx(100, params)
	id1 := types.Hash{0xaa, 0x01}
	send1 := &nom.AccountBlock{
		Hash:          id1,
		Address:       owner,
		TokenStandard: types.QsrTokenStandard,
		Amount:        common.FromUint64(1_500_000_000), // 15 QSR
		Data:          fuseData,
	}
	if out, err := fuseM.ReceiveBlock(ctx, send1); err != nil || len(out) != 0 {
		t.Fatalf("Fuse ReceiveBlock: (%+v, %v)", out, err)
	}

	fi, err := plasma.GetFusionInfo(ctx, owner, id1)
	if err != nil || fi.ExpirationHeight != 3700 || fi.Beneficiary != ben || fi.Amount != common.FromUint64(1_500_000_000) {
		t.Fatalf("GetFusionInfo = (%+v, %v)", fi, err)
	}
	fused, err := plasma.GetFusedAmount(ctx, ben)
	if err != nil || fused != common.FromUint64(1_500_000_000) {
		t.Fatalf("GetFusedAmount = (%s, %v), want 1500000000", fused, err)
	}

	// Verify [0x02] || ben value is exact 32-byte BE compatible with ChainCache extractor!
	k02 := plasma.FusedAmountKey(ben)
	raw02, ok, err := ctx.as.GetStorage(k02[:])
	if err != nil || !ok || len(raw02) != 32 {
		t.Fatalf("raw [0x02] len = %d ok=%v err=%v, want 32", len(raw02), ok, err)
	}
	nomPatch := storage.NewPatch()
	nomKey := cache.NomBeneficiaryQsrKey(ben)
	nomPatch.Put(nomKey[:], raw02)
	if _, err := cache.ExtractPatch(100, nomPatch); err != nil {
		t.Fatalf("ChainCache ExtractPatch rejected fusedAmount encoding: %v", err)
	}

	// CancelFuse validation & early cancel -> ErrRevokeNotDue; wrong owner -> ErrDataNonExistent.
	cancelData, err := plasma.ABI().PackMethod("CancelFuse", id1)
	if err != nil {
		t.Fatalf("pack CancelFuse: %v", err)
	}
	if err := cancelM.ValidateSendBlock(&nom.AccountBlock{Address: owner, Amount: common.FromUint64(1), Data: cancelData}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("nonzero CancelFuse = %v, want ErrInvalidTokenOrAmount", err)
	}
	if _, err := cancelM.ReceiveBlock(ctx, &nom.AccountBlock{Address: ben, Data: cancelData}); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("non-owner CancelFuse = %v, want ErrDataNonExistent", err)
	}
	ctx.frontier.Height = 3699
	if _, err := cancelM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: cancelData}); !errors.Is(err, vmerr.ErrRevokeNotDue) {
		t.Fatalf("early CancelFuse at 3699 = %v, want ErrRevokeNotDue", err)
	}

	// CancelFuse at exact expiration height 3700 -> succeeds, deletes [0x01] AND [0x02], emits 15 QSR refund!
	ctx.frontier.Height = 3700
	out, err := cancelM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: cancelData})
	if err != nil {
		t.Fatalf("CancelFuse at 3700: %v", err)
	}
	if len(out) != 1 || out[0].ToAddress != owner || out[0].TokenStandard != types.QsrTokenStandard || out[0].Amount != common.FromUint64(1_500_000_000) || len(out[0].Data) != 0 {
		t.Fatalf("CancelFuse emitted = %+v", out)
	}
	if _, err := plasma.GetFusionInfo(ctx, owner, id1); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("[0x01] should be deleted after CancelFuse")
	}
	if _, ok, _ := ctx.as.GetStorage(k02[:]); ok {
		t.Fatalf("[0x02] MUST be deleted when beneficiary fusedAmount hits 0")
	}

	// Multiple fusions to same beneficiary: partial cancel keeps [0x02], final cancel deletes [0x02].
	idA := types.Hash{0xbb, 0x01}
	idB := types.Hash{0xbb, 0x02}
	ctx.frontier.Height = 5000
	if _, err := fuseM.ReceiveBlock(ctx, &nom.AccountBlock{Hash: idA, Address: owner, TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(1_000_000_000), Data: fuseData}); err != nil {
		t.Fatalf("Fuse A: %v", err)
	}
	if _, err := fuseM.ReceiveBlock(ctx, &nom.AccountBlock{Hash: idB, Address: owner, TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(2_000_000_000), Data: fuseData}); err != nil {
		t.Fatalf("Fuse B: %v", err)
	}
	if got, _ := plasma.GetFusedAmount(ctx, ben); got != common.FromUint64(3_000_000_000) {
		t.Fatalf("combined fused = %s, want 3000000000", got)
	}
	ctx.frontier.Height = 8600
	cancelA, _ := plasma.ABI().PackMethod("CancelFuse", idA)
	if _, err := cancelM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: cancelA}); err != nil {
		t.Fatalf("CancelFuse A: %v", err)
	}
	if got, _ := plasma.GetFusedAmount(ctx, ben); got != common.FromUint64(2_000_000_000) {
		t.Fatalf("post-partial-cancel fused = %s, want 2000000000", got)
	}
	if _, ok, _ := ctx.as.GetStorage(k02[:]); !ok {
		t.Fatalf("[0x02] must remain present while fusedAmount > 0")
	}
	cancelB, _ := plasma.ABI().PackMethod("CancelFuse", idB)
	if _, err := cancelM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: cancelB}); err != nil {
		t.Fatalf("CancelFuse B: %v", err)
	}
	if _, ok, _ := ctx.as.GetStorage(k02[:]); ok {
		t.Fatalf("[0x02] must be deleted once final fusion is canceled")
	}
}

func TestPlasmaSetVariablesOrderBoundsAndAuthority(t *testing.T) {
	t.Parallel()

	sporkAddr := types.Address{0x00, 0xaa, 0xbb, 0xcc}
	params := common.AlphanetParams().WithGenesis(1000, sporkAddr)
	contract := plasma.NewContract(params, true)
	setVarsM, _ := contract.GetMethod(plasma.SelectorSetVariables)

	pack := func(maxBase, fusedT, powT uint64, maxPct, denom uint8) []byte {
		b, err := plasma.ABI().PackMethod("SetVariables", maxBase, fusedT, powT, maxPct, denom)
		if err != nil {
			t.Fatalf("pack SetVariables: %v", err)
		}
		return b
	}

	// Exact send check precedence: 1) sender, 2) unpack, 3) amount, 4..8) bounds.
	badUser := types.Address{0x00, 0x99}
	if err := setVarsM.ValidateSendBlock(&nom.AccountBlock{Address: badUser, Amount: common.FromUint64(5), Data: []byte{0x01}}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("unauthorized+badData+nonzero = %v, want ErrPermissionDenied", err)
	}
	if err := setVarsM.ValidateSendBlock(&nom.AccountBlock{Address: sporkAddr, Amount: common.FromUint64(5), Data: []byte{0x01}}); !errors.Is(err, vmerr.ErrUnpackError) {
		t.Fatalf("auth+badData+nonzero = %v, want ErrUnpackError", err)
	}
	if err := setVarsM.ValidateSendBlock(&nom.AccountBlock{Address: sporkAddr, Amount: common.FromUint64(5), Data: pack(1, 0, 0, 0, 0)}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("auth+validData+nonzero+badBounds = %v, want ErrInvalidTokenOrAmount", err)
	}

	// Bounds checks 4..8 -> ErrForbiddenParam.
	badVars := [][5]uint64{
		{209_999, 100_000, 100_000, 10, 20},        // maxBase < 210_000
		{2_100_000_001, 100_000, 100_000, 10, 20},  // maxBase > 2_100_000_000
		{4_200_000, 4_200_001, 1, 10, 20},          // fusedTarget > maxBase
		{4_200_000, 2_200_000, 2_000_001, 10, 20},  // fusedTarget + powTarget > maxBase
		{4_200_000, 0, 1_000_000, 10, 20},          // fusedTarget < 1
		{4_200_000, 1_000_000, 0, 10, 20},          // powTarget < 1
		{4_200_000, 1_000_000, 1_000_000, 0, 20},   // maxPct < 1
		{4_200_000, 1_000_000, 1_000_000, 101, 20}, // maxPct > 100
		{4_200_000, 1_000_000, 1_000_000, 10, 0},   // denom < 1
		{4_200_000, 1_000_000, 1_000_000, 10, 101}, // denom > 100
	}
	for i, bv := range badVars {
		err := setVarsM.ValidateSendBlock(&nom.AccountBlock{
			Address: sporkAddr,
			Data:    pack(bv[0], bv[1], bv[2], uint8(bv[3]), uint8(bv[4])),
		})
		if !errors.Is(err, vmerr.ErrForbiddenParam) {
			t.Fatalf("badVars[%d] = %v, want ErrForbiddenParam", i, err)
		}
	}

	// Default plasmaVariables before any SetVariables call.
	ctx := newPlasmaTestCtx(10_109_239, params)
	gotDef, err := plasma.GetPlasmaVariables(ctx)
	if err != nil || gotDef != pow.DefaultPlasmaVariables() {
		t.Fatalf("default GetPlasmaVariables = (%+v, %v)", gotDef, err)
	}

	// CommunitySporkAddress denied at 10_109_239, allowed at 10_109_240!
	wantVars := pow.PlasmaVariables{
		MaxBasePlasmaInMomentum: 8_400_000,
		FusedPlasmaTarget:       2_100_000,
		PowPlasmaTarget:         2_100_000,
		MaxPriceChangePercent:   15,
		PriceChangeDenominator:  25,
	}
	commSend := &nom.AccountBlock{
		Address: vmerr.CommunitySporkAddress,
		Data:    pack(wantVars.MaxBasePlasmaInMomentum, wantVars.FusedPlasmaTarget, wantVars.PowPlasmaTarget, wantVars.MaxPriceChangePercent, wantVars.PriceChangeDenominator),
	}
	if _, err := setVarsM.ReceiveBlock(ctx, commSend); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("community SetVariables at 10_109_239 = %v, want ErrPermissionDenied", err)
	}
	ctx.frontier.Height = 10_109_240
	if _, err := setVarsM.ReceiveBlock(ctx, commSend); err != nil {
		t.Fatalf("community SetVariables at 10_109_240 = %v", err)
	}

	// Verify stored [0x03] matches pow.PlasmaVariables.EncodeABI() byte-for-byte!
	k03 := plasma.PlasmaVariablesKey()
	raw03, ok, err := ctx.as.GetStorage(k03[:])
	if err != nil || !ok {
		t.Fatalf("missing [0x03]: ok=%v err=%v", ok, err)
	}
	if !bytes.Equal(raw03, wantVars.EncodeABI()) {
		t.Fatalf("[0x03] ABI bytes differ from pow.PlasmaVariables.EncodeABI()")
	}
	decoded, err := pow.DecodeABI(raw03)
	if err != nil || decoded != wantVars {
		t.Fatalf("pow.DecodeABI = (%+v, %v), want %+v", decoded, err, wantVars)
	}
	gotVars, err := plasma.GetPlasmaVariables(ctx)
	if err != nil || gotVars != wantVars {
		t.Fatalf("GetPlasmaVariables = (%+v, %v), want %+v", gotVars, err, wantVars)
	}
}

func TestPlasmaFuseOverflowPolicy(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	c := plasma.NewContract(params, true)
	fuseM, _ := c.GetMethod(plasma.SelectorFuse)
	user := types.Address{0x00, 0x51}
	beneficiary := types.Address{0x00, 0x52}
	fuseData, err := plasma.ABI().PackMethod("Fuse", beneficiary)
	if err != nil {
		t.Fatalf("PackMethod Fuse: %v", err)
	}
	fuseAmt := params.Config().FuseMinAmount
	maxU := common.MaxUint256()

	// Both pre- and post-DynamicPlasmaSpork, Fuse wraps mod 2^256 (matching go-zenon PR #359).
	for _, hardened := range []bool{false, true} {
		ctx := newPlasmaTestCtx(100, params)
		if hardened {
			ctx.sporks[types.DynamicPlasmaSpork] = true
		}
		if err := plasma.SaveFusedAmount(ctx, beneficiary, maxU); err != nil {
			t.Fatalf("SaveFusedAmount(hardened=%v): %v", hardened, err)
		}
		if _, err := fuseM.ReceiveBlock(ctx, &nom.AccountBlock{
			Hash:          types.Hash{0xaa},
			Address:       user,
			TokenStandard: types.QsrTokenStandard,
			Amount:        fuseAmt,
			Data:          fuseData,
		}); err != nil {
			t.Fatalf("Plasma.Fuse overflow (hardened=%v) = %v, want wrap nil", hardened, err)
		}
		wantWrapped, _ := maxU.Add(fuseAmt)
		got, err := plasma.GetFusedAmount(ctx, beneficiary)
		if err != nil || got != wantWrapped {
			t.Fatalf("fused amount (hardened=%v) = (%s, %v), want %s", hardened, got, err, wantWrapped)
		}

		// Exact 2^256 wrap: curFused + fuseAmt == 2^256 (0 mod 2^256).
		// go-zenon Fuse ALWAYS writes [0x02]||beneficiary as 32 zero bytes (never deletes).
		exactComplement, _ := common.ZeroUint256().Sub(fuseAmt)
		ctxZero := newPlasmaTestCtx(100, params)
		if hardened {
			ctxZero.sporks[types.DynamicPlasmaSpork] = true
		}
		if err := plasma.SaveFusedAmount(ctxZero, beneficiary, exactComplement); err != nil {
			t.Fatalf("SaveFusedAmount(exact2^256, hardened=%v): %v", hardened, err)
		}
		if _, err := fuseM.ReceiveBlock(ctxZero, &nom.AccountBlock{
			Hash:          types.Hash{0xbb},
			Address:       user,
			TokenStandard: types.QsrTokenStandard,
			Amount:        fuseAmt,
			Data:          fuseData,
		}); err != nil {
			t.Fatalf("Plasma.Fuse exact 2^256 (hardened=%v) = %v, want nil", hardened, err)
		}
		k02 := plasma.FusedAmountKey(beneficiary)
		raw, ok, err := ctxZero.as.GetStorage(k02[:])
		if err != nil || !ok {
			t.Fatalf("exact 2^256 Fuse must write [0x02]||beneficiary (not delete): ok=%v err=%v", ok, err)
		}
		if !bytes.Equal(raw, make([]byte, 32)) {
			t.Fatalf("exact 2^256 Fuse stored %x, want 32 zero bytes", raw)
		}
		if gotZero, err := plasma.GetFusedAmount(ctxZero, beneficiary); err != nil || !gotZero.IsZero() {
			t.Fatalf("GetFusedAmount after exact 2^256 wrap = (%s, %v), want 0", gotZero, err)
		}
	}
}
