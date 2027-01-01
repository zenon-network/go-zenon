package supervisor

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon/internal/chain"
	"github.com/zenon-network/go-zenon/internal/chain/cache"
	"github.com/zenon-network/go-zenon/internal/codec/abi"
	"github.com/zenon-network/go-zenon/internal/common"
	"github.com/zenon-network/go-zenon/internal/consensus/engine"
	"github.com/zenon-network/go-zenon/internal/crypto"
	"github.com/zenon-network/go-zenon/internal/nom"
	"github.com/zenon-network/go-zenon/internal/pow"
	"github.com/zenon-network/go-zenon/internal/storage"
	"github.com/zenon-network/go-zenon/internal/types"
	"github.com/zenon-network/go-zenon/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon/internal/vm/contracts/accelerator"
	"github.com/zenon-network/go-zenon/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon/internal/vm/verifier"
	"github.com/zenon-network/go-zenon/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// Test Helpers
// -----------------------------------------------------------------------------

type testKP struct {
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
	addr types.Address
}

func sortAccountBlocks(blocks []*nom.AccountBlock) []*nom.AccountBlock {
	out := make([]*nom.AccountBlock, len(blocks))
	copy(out, blocks)
	slices.SortFunc(out, func(a, b *nom.AccountBlock) int {
		return a.Header().Cmp(b.Header())
	})
	return out
}

func newKP(seedByte byte) testKP {
	var seed [ed25519.SeedSize]byte
	for i := range seed {
		seed[i] = seedByte + byte(i*11)
	}
	priv := ed25519.NewKeyFromSeed(seed[:])
	pub := priv.Public().(ed25519.PublicKey)
	return testKP{priv: priv, pub: pub, addr: types.PubKeyToAddress(pub)}
}

func signAB(b *nom.AccountBlock, kp testKP) {
	b.Hash = b.ComputeHash()
	b.PublicKey = append([]byte(nil), kp.pub...)
	b.Signature = ed25519.Sign(kp.priv, b.Hash[:])
}

func signMom(m *nom.Momentum, kp testKP) {
	m.Hash = m.ComputeHash()
	m.PublicKey = append([]byte(nil), kp.pub...)
	m.Signature = ed25519.Sign(kp.priv, m.Hash[:])
}

type mockMethod struct {
	name     string
	selector [4]byte
	abiMeth  *abi.Method
	validate func(*nom.AccountBlock) error
	receive  func(abi_common.VmContext, *nom.AccountBlock) ([]*nom.AccountBlock, error)
}

func (m *mockMethod) Name() string      { return m.name }
func (m *mockMethod) Selector() [4]byte { return m.selector }
func (m *mockMethod) ABI() *abi.Method  { return m.abiMeth }
func (m *mockMethod) ValidateSendBlock(b *nom.AccountBlock) error {
	if m.validate != nil {
		return m.validate(b)
	}
	return nil
}
func (m *mockMethod) ReceiveBlock(ctx abi_common.VmContext, sb *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if m.receive != nil {
		return m.receive(ctx, sb)
	}
	return nil, nil
}

type supHarness struct {
	t          *testing.T
	nomStore   *storage.VersionedStore
	chainCache *cache.ChainCache
	mp         *chain.MomentumPool
	ap         *chain.AccountPool
	params     *common.ProtocolParams
	producer   testKP
	sporkKP    testKP
}

func newSupHarness(t *testing.T, customParams *common.ProtocolParams) *supHarness {
	t.Helper()
	sporkKP := newKP(0x99)
	params := customParams
	if params == nil {
		params = common.AlphanetParams().WithGenesis(1_700_000_000, [20]byte(sporkKP.addr))
	}

	nomMem := storage.NewMemEngine()
	vs, err := storage.NewVersionedStore(nomMem, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	t.Cleanup(func() { _ = vs.Close() })

	cacheMem := storage.NewMemEngine()
	cc, err := cache.NewChainCache(cacheMem)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	t.Cleanup(func() { _ = cc.Close() })

	ap := chain.NewAccountPool(vs)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    vs,
		ChainCache:  cc,
		AccountPool: ap,
		Params:      params,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	t.Cleanup(func() { _ = mp.Close() })

	h := &supHarness{
		t:          t,
		nomStore:   vs,
		chainCache: cc,
		mp:         mp,
		ap:         ap,
		params:     params,
		producer:   newKP(0x55),
		sporkKP:    sporkKP,
	}
	return h
}

func (h *supHarness) commitGenesis(seed func(ms *chain.MomentumStore)) *nom.Momentum {
	h.t.Helper()
	view := h.nomStore.AcquireView()
	defer view.Release()
	ov := storage.NewFlatOverlay(view, nil, nil)
	ms := chain.NewMomentumStoreOverlay(ov, nil, nil)

	// Seed default ZNN & QSR TokenInfo in TokenContract storage.
	if seed != nil {
		seed(ms)
	}
	changes := ms.MomentumChanges()
	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: h.params.ChainIdentifier(),
		Height:          1,
		TimestampUnix:   1_700_000_000,
		ChangesHash:     changes.PatchHash(),
	}
	signMom(m, h.producer)
	if err := h.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m},
		Changes:  changes,
	}); err != nil {
		h.t.Fatalf("commitGenesis: %v", err)
	}
	return m
}

func (h *supHarness) commitCustomMomentum(
	ts uint64,
	version uint64,
	nextFusion, nextWork uint64,
	mutate func(ms *chain.MomentumStore),
) *nom.Momentum {
	h.t.Helper()
	prev, err := h.mp.Frontier()
	if err != nil || prev == nil {
		h.t.Fatalf("Frontier: %v", err)
	}
	view := h.nomStore.AcquireView()
	defer view.Release()
	ov := storage.NewFlatOverlay(view, nil, nil)
	ms := chain.NewMomentumStoreOverlay(ov, nil, nil)
	if mutate != nil {
		mutate(ms)
	}
	changes := ms.MomentumChanges()
	m := &nom.Momentum{
		Version:         version,
		ChainIdentifier: h.params.ChainIdentifier(),
		PreviousHash:    prev.Hash,
		Height:          prev.Height + 1,
		TimestampUnix:   ts,
		ChangesHash:     changes.PatchHash(),
		NextFusionPrice: nextFusion,
		NextWorkPrice:   nextWork,
	}
	signMom(m, h.producer)
	if err := h.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m},
		Changes:  changes,
	}); err != nil {
		h.t.Fatalf("commitCustomMomentum(h=%d): %v", m.Height, err)
	}
	return m
}

func seedBalance(t *testing.T, ms *chain.MomentumStore, addr types.Address, zts types.ZenonTokenStandard, amt common.Uint256) {
	t.Helper()
	if err := ms.GetAccountStore(addr).SetBalance(zts, amt); err != nil {
		t.Fatalf("SetBalance: %v", err)
	}
	if zts == types.ZnnTokenStandard {
		if err := ms.SetZnnBalance(addr, amt); err != nil {
			t.Fatalf("SetZnnBalance: %v", err)
		}
	}
}

func seedSpork(t *testing.T, ms *chain.MomentumStore, id types.Hash, name string, activated bool, enfHeight uint64) {
	t.Helper()
	raw, err := (chain.SporkRecord{
		ID:                id,
		Name:              name,
		Description:       name,
		Activated:         activated,
		EnforcementHeight: enfHeight,
	}).EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI spork: %v", err)
	}
	var key [1 + types.HashSize]byte
	key[0] = sporkInfoStoragePrefix
	copy(key[1:], id[:])
	if err := ms.GetAccountStore(types.SporkContract).SetStorage(key[:], raw); err != nil {
		t.Fatalf("SetStorage spork: %v", err)
	}
}

func seedTokenInfo(t *testing.T, ms *chain.MomentumStore, info token.TokenInfo) {
	t.Helper()
	packed, err := token.ABI().PackVariable(
		"tokenInfo",
		info.Owner,
		info.TokenName,
		info.TokenSymbol,
		info.TokenDomain,
		info.TotalSupply,
		info.MaxSupply,
		info.Decimals,
		info.IsMintable,
		info.IsBurnable,
		info.IsUtility,
	)
	if err != nil {
		t.Fatalf("PackVariable tokenInfo: %v", err)
	}
	key := token.TokenInfoKey(info.TokenStandard)
	if err := ms.GetAccountStore(types.TokenContract).SetStorage(key[:], packed); err != nil {
		t.Fatalf("SetStorage tokenInfo: %v", err)
	}
}

// -----------------------------------------------------------------------------
// 1. ContractRegistry: All 32 Variants & Downward Closure
// -----------------------------------------------------------------------------

func TestContractRegistry32VariantsDownwardClosure(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	accelMethod := &mockMethod{name: "AccelMethod", selector: [4]byte{0xaa, 0x01, 0x02, 0x03}}
	bridgeMethod := &mockMethod{name: "BridgeMethod", selector: [4]byte{0xbb, 0x01, 0x02, 0x03}}
	htlcMethod := &mockMethod{name: "HtlcMethod", selector: [4]byte{0xcc, 0x01, 0x02, 0x03}}
	legacyUpdate := &mockMethod{name: "LegacyUpdate", selector: [4]byte{0x20, 0x09, 0x3e, 0xa6}}
	sporkUpdate := &mockMethod{name: "SporkUpdate", selector: [4]byte{0x20, 0x09, 0x3e, 0xa6}}

	// Register override BEFORE origin to verify deterministic precedence by spork popcount.
	b := NewDefaultRegistryBuilder(params)
	b.RegisterOverride(types.LiquidityContract, uint8(pow.SporkBitBridgeAndLiquidity), sporkUpdate)
	b.RegisterMethod(types.LiquidityContract, 0, legacyUpdate)
	b.RegisterMethod(types.AcceleratorContract, uint8(pow.SporkBitAccelerator), accelMethod)
	b.RegisterMethod(types.BridgeContract, uint8(pow.SporkBitBridgeAndLiquidity), bridgeMethod)
	b.RegisterMethod(types.HtlcContract, uint8(pow.SporkBitHtlc), htlcMethod)
	reg := b.Build()

	// Non-contract address -> ErrNotContractAddress.
	user := newKP(0x01).addr
	if _, err := reg.GetMethod(0, user, []byte{1, 2, 3, 4}); !errors.Is(err, vmerr.ErrNotContractAddress) {
		t.Fatalf("user address: got %v, want ErrNotContractAddress", err)
	}

	// Short data (<4B) -> ErrContractMethodNotFound.
	if _, err := reg.GetMethod(0, types.TokenContract, []byte{1, 2, 3}); !errors.Is(err, vmerr.ErrContractMethodNotFound) {
		t.Fatalf("short data: got %v, want ErrContractMethodNotFound", err)
	}

	// Verify downward closure across ALL 32 raw variant slots:
	// Bit 4 (Htlc) -> implies Bit 2 (BridgeAndLiquidity) -> implies Bit 1 (Accelerator).
	for raw := uint8(0); raw < NumSporkVariants; raw++ {
		norm := pow.NormalizeSporkMask(raw)
		hasAccel := norm&uint8(pow.SporkBitAccelerator) != 0
		hasBridge := norm&uint8(pow.SporkBitBridgeAndLiquidity) != 0
		hasHtlc := norm&uint8(pow.SporkBitHtlc) != 0
		hasDP := norm&uint8(pow.SporkBitDynamicPlasma) != 0

		// Plasma.SetVariables exists ONLY when DynamicPlasmaSpork bit is active.
		_, err := reg.GetMethod(raw, types.PlasmaContract, plasma.SelectorSetVariables[:])
		if hasDP && err != nil {
			t.Fatalf("mask=%d (norm=%d): Plasma.SetVariables should exist, got %v", raw, norm, err)
		}
		if !hasDP && !errors.Is(err, vmerr.ErrContractMethodNotFound) {
			t.Fatalf("mask=%d (norm=%d): Plasma.SetVariables should be absent, got %v", raw, norm, err)
		}

		// Accelerator deployed whenever Accelerator, BridgeAndLiquidity, or Htlc is set!
		_, err = reg.GetMethod(raw, types.AcceleratorContract, accelMethod.selector[:])
		if hasAccel && err != nil {
			t.Fatalf("mask=%d (norm=%d): Accelerator should exist via downward closure, got %v", raw, norm, err)
		}
		if !hasAccel && !errors.Is(err, vmerr.ErrContractDoesntExist) {
			t.Fatalf("mask=%d (norm=%d): Accelerator should be absent, got %v", raw, norm, err)
		}

		// Bridge deployed whenever BridgeAndLiquidity or Htlc is set!
		_, err = reg.GetMethod(raw, types.BridgeContract, bridgeMethod.selector[:])
		if hasBridge && err != nil {
			t.Fatalf("mask=%d (norm=%d): Bridge should exist via downward closure, got %v", raw, norm, err)
		}
		if !hasBridge && !errors.Is(err, vmerr.ErrContractDoesntExist) {
			t.Fatalf("mask=%d (norm=%d): Bridge should be absent, got %v", raw, norm, err)
		}

		// Htlc deployed ONLY when Htlc bit is set.
		_, err = reg.GetMethod(raw, types.HtlcContract, htlcMethod.selector[:])
		if hasHtlc && err != nil {
			t.Fatalf("mask=%d: Htlc should exist, got %v", raw, err)
		}
		if !hasHtlc && !errors.Is(err, vmerr.ErrContractDoesntExist) {
			t.Fatalf("mask=%d: Htlc should be absent, got %v", raw, err)
		}

		// Liquidity.Update switches from LegacyUpdate -> SporkUpdate whenever BridgeAndLiquidity (or Htlc!) is active.
		m, err := reg.GetMethod(raw, types.LiquidityContract, legacyUpdate.selector[:])
		if err != nil {
			t.Fatalf("mask=%d: Liquidity.Update missing: %v", raw, err)
		}
		wantName := "LegacyUpdate"
		if hasBridge {
			wantName = "SporkUpdate"
		}
		if m.Name() != wantName {
			t.Fatalf("mask=%d (norm=%d): Liquidity.Update = %q, want %q", raw, norm, m.Name(), wantName)
		}
	}
}

// -----------------------------------------------------------------------------
// 2. EnoughPlasma & Rolling ChainCache Window
// -----------------------------------------------------------------------------

func TestEnoughPlasmaAndRollingWindow(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0x11)
	bob := newKP(0x12)

	// Fuse 20 QSR for alice at genesis -> 20 * 2,100 = 42,000 fusion plasma!
	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.ZnnTokenStandard, common.FromUint64(1_000_000_000))
		key := plasma.FusedAmountKey(alice.addr)
		b32 := common.FromUint64(2_000_000_000).ToBytes32() // 20 QSR
		if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(key[:], b32[:]); err != nil {
			t.Fatalf("seed fusedAmount: %v", err)
		}
	})

	vm := NewVM(NewDefaultRegistry(h.params))
	ms, rel := h.mp.GetFrontierMomentumStore()
	defer rel()

	// Embedded block -> 0 plasma no-op.
	embCtx := NewAccountVmContext(AccountVmContextConfig{
		Address:       types.PlasmaContract,
		MomentumStore: ms,
		SporkHeight:   m1.Height,
		Params:        h.params,
		ChainCache:    h.chainCache,
	})
	embBlk := &nom.AccountBlock{Address: types.PlasmaContract, BasePlasma: 99, TotalPlasma: 99}
	if err := vm.EnoughPlasma(embCtx, embBlk); err != nil {
		t.Fatalf("embedded EnoughPlasma: %v", err)
	}
	if embBlk.BasePlasma != 0 || embBlk.TotalPlasma != 0 {
		t.Fatalf("embedded plasma not zeroed: base=%d total=%d", embBlk.BasePlasma, embBlk.TotalPlasma)
	}

	// User block exceeding available fused plasma (42,001 > 42,000) -> ErrNotEnoughPlasma.
	mkCtx := func(baseAS *chain.AccountStore) *AccountVmContext {
		return NewAccountVmContext(AccountVmContextConfig{
			Address:          alice.addr,
			BaseAccountStore: baseAS,
			MomentumStore:    ms,
			SporkHeight:      m1.Height,
			Params:           h.params,
			ChainCache:       h.chainCache,
		})
	}
	uBlk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: m1.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(10),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          42_001,
	}
	if err := vm.EnoughPlasma(mkCtx(nil), uBlk.Copy()); !errors.Is(err, vmerr.ErrNotEnoughPlasma) {
		t.Fatalf("FusedPlasma > available: got %v, want ErrNotEnoughPlasma", err)
	}

	// TotalPlasma < BasePlasma (20,999 < 21,000) -> ErrNotEnoughTotalPlasma.
	uLow := uBlk.Copy()
	uLow.FusedPlasma = 20_999
	if err := vm.EnoughPlasma(mkCtx(nil), uLow); !errors.Is(err, vmerr.ErrNotEnoughTotalPlasma) {
		t.Fatalf("TotalPlasma < BasePlasma: got %v, want ErrNotEnoughTotalPlasma", err)
	}

	// Valid block spending 21,000 fused plasma succeeds and advances [0x05] ChainPlasma!
	ctx1 := mkCtx(nil)
	uOK1 := uBlk.Copy()
	uOK1.FusedPlasma = 21_000
	if err := vm.EnoughPlasma(ctx1, uOK1); err != nil {
		t.Fatalf("valid block 1 EnoughPlasma: %v", err)
	}
	if uOK1.BasePlasma != 21_000 || uOK1.TotalPlasma != 21_000 {
		t.Fatalf("unexpected plasma fields: base=%d total=%d", uOK1.BasePlasma, uOK1.TotalPlasma)
	}
	cp1, err := ctx1.GetAccountStore().ChainPlasma()
	if err != nil || cp1 != common.FromUint64(21_000) {
		t.Fatalf("ChainPlasma after block 1 = (%s, %v), want 21000", cp1, err)
	}

	// Second block in SAME momentum window (still acknowledging m1) has only 21,000 left!
	uOK2TooBig := uBlk.Copy()
	uOK2TooBig.Height = 2
	uOK2TooBig.FusedPlasma = 21_001
	if err := vm.EnoughPlasma(mkCtx(ctx1.GetAccountStore()), uOK2TooBig); !errors.Is(err, vmerr.ErrNotEnoughPlasma) {
		t.Fatalf("block 2 exceeding remaining window: got %v, want ErrNotEnoughPlasma", err)
	}
	uOK2 := uBlk.Copy()
	uOK2.Height = 2
	uOK2.FusedPlasma = 21_000
	if err := vm.EnoughPlasma(mkCtx(ctx1.GetAccountStore()), uOK2); err != nil {
		t.Fatalf("block 2 using exact remaining 21,000 failed: %v", err)
	}

	// Block exceeding MaxPlasmaForAccountBlock (pre-DP 10,500,000): fuse 5,000 QSR (10,500,000 plasma) + 1 PoW plasma -> ErrBlockPlasmaLimitReached!
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms2 *chain.MomentumStore) {
		key := plasma.FusedAmountKey(bob.addr)
		b32 := common.FromUint64(500_000_000_000).ToBytes32() // 5,000 QSR = 10,500,000 plasma
		if err := ms2.GetAccountStore(types.PlasmaContract).SetStorage(key[:], b32[:]); err != nil {
			t.Fatalf("seed bob fusedAmount: %v", err)
		}
	})
	ms2, rel2 := h.mp.GetFrontierMomentumStore()
	defer rel2()
	bobCtx := NewAccountVmContext(AccountVmContextConfig{
		Address:       bob.addr,
		MomentumStore: ms2,
		SporkHeight:   m2.Height,
		Params:        h.params,
		ChainCache:    h.chainCache,
	})
	bobOverCap := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: m2.Identifier(),
		Address:              bob.addr,
		ToAddress:            alice.addr,
		FusedPlasma:          pow.PreDPMaxPlasmaForAccountBlock,
		Difficulty:           pow.PoWDifficultyPerPlasma, // +1 PoW plasma -> 10,500,001 > 10,500,000
	}
	if err := vm.EnoughPlasma(bobCtx, bobOverCap); !errors.Is(err, vmerr.ErrBlockPlasmaLimitReached) {
		t.Fatalf("TotalPlasma > MaxPlasmaForAccountBlock: got %v, want ErrBlockPlasmaLimitReached", err)
	}
}

// -----------------------------------------------------------------------------
// 3. ApplySend: PL-8 Trailing Bytes, Dirty Padding Hash Re-Check & All 5 Rules
// -----------------------------------------------------------------------------

func TestApplySendTrailingBytesDirtyPaddingAndAll5SporkGatedRules(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0x21)
	bob := newKP(0x22)

	// Genesis: fund alice with ZNN & QSR, fuse QSR for alice, activate all sporks at height 3.
	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.ZnnTokenStandard, common.FromUint64(100_000_000_000))
		seedBalance(t, ms, alice.addr, types.QsrTokenStandard, common.FromUint64(100_000_000_000))
		key := plasma.FusedAmountKey(alice.addr)
		b32 := common.FromUint64(100_000_000_000).ToBytes32()
		if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(key[:], b32[:]); err != nil {
			t.Fatalf("seed fused: %v", err)
		}
	})
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		seedSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 3)
		seedSpork(t, ms, types.BridgeAndLiquiditySpork, "BridgeAndLiquiditySpork", true, 3)
		seedSpork(t, ms, types.HtlcSpork, "HtlcSpork", true, 3)
	})

	// Register stub methods for Liquidity, Htlc, Bridge on top of default registry so
	// ApplySend exercises all 5 checkSporkGatedSendRules end-to-end!
	schema := sporkGatedSendABIOnce()
	mkABI := func(name string) *abi.Method {
		m := schema.Methods[name]
		return &m
	}
	rb := NewDefaultRegistryBuilder(h.params)
	rb.RegisterMethod(types.LiquidityContract, uint8(pow.SporkBitBridgeAndLiquidity), &mockMethod{
		name: "SetTokenTuple", selector: selLiquiditySetTokenTuple, abiMeth: mkABI("SetTokenTuple"),
	})
	rb.RegisterMethod(types.HtlcContract, uint8(pow.SporkBitHtlc), &mockMethod{
		name: "Unlock", selector: selHtlcUnlock, abiMeth: mkABI("Unlock"),
	})
	rb.RegisterMethod(types.BridgeContract, uint8(pow.SporkBitBridgeAndLiquidity), &mockMethod{
		name: "UpdateWrapRequest", selector: selBridgeUpdateWrapRequest, abiMeth: mkABI("UpdateWrapRequest"),
	})
	rb.RegisterMethod(types.BridgeContract, uint8(pow.SporkBitBridgeAndLiquidity), &mockMethod{
		name: "UnwrapToken", selector: selBridgeUnwrapToken, abiMeth: mkABI("UnwrapToken"),
	})
	rb.RegisterMethod(types.BridgeContract, uint8(pow.SporkBitBridgeAndLiquidity), &mockMethod{
		name: "NominateGuardians", selector: selNominateGuardians, abiMeth: mkABI("NominateGuardians"),
	})
	rb.RegisterMethod(types.LiquidityContract, uint8(pow.SporkBitBridgeAndLiquidity), &mockMethod{
		name: "NominateGuardians", selector: selNominateGuardians, abiMeth: mkABI("NominateGuardians"),
	})
	rb.RegisterMethod(types.BridgeContract, uint8(pow.SporkBitBridgeAndLiquidity), &mockMethod{
		name: "ChangeTssECDSAPubKey", selector: selBridgeChangeTssECDSAPubKey, abiMeth: mkABI("ChangeTssECDSAPubKey"),
	})
	sup := NewSupervisor(SupervisorConfig{
		Registry:   rb.Build(),
		Params:     h.params,
		ChainCache: h.chainCache,
	})

	// Pre-DP (m2, height 2 < 3):
	// 1) Dirty scalar left-padding in Plasma.Fuse(bob) -> ValidateSendBlock repacks -> ErrABHashInvalid!
	cleanFuseData, err := plasma.ABI().PackMethod("Fuse", bob.addr)
	if err != nil {
		t.Fatalf("PackMethod Fuse: %v", err)
	}
	dirtyPadData := append([]byte(nil), cleanFuseData...)
	dirtyPadData[4] = 0x7f // dirty non-zero upper padding byte of 32-byte address word!
	dirtyPadBlk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: m2.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.PlasmaContract,
		Amount:               common.FromUint64(1_000_000_000), // 10 QSR
		TokenStandard:        types.QsrTokenStandard,
		Data:                 dirtyPadData,
		FusedPlasma:          52_500,
	}
	signAB(dirtyPadBlk, alice)
	vctxPre := verifier.NewPoolContext(h.mp, h.ap, h.params)
	if _, err := sup.ApplyBlock(vctxPre, dirtyPadBlk, DefaultApplyOptions()); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("pre-DP dirty scalar padding: got %v, want ErrABHashInvalid", err)
	}

	// 2) Pre-DP trailing 32B ABI word -> ValidateSendBlock unpacks & strips trailing word -> ErrABHashInvalid!
	trailingWord := make([]byte, 32)
	trailingWord[31] = 0x42
	trailingFuseData := append(append([]byte(nil), cleanFuseData...), trailingWord...)
	preDPTrailing := dirtyPadBlk.Copy()
	preDPTrailing.Data = trailingFuseData
	signAB(preDPTrailing, alice)
	if _, err := sup.ApplyBlock(vctxPre, preDPTrailing, DefaultApplyOptions()); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("pre-DP trailing bytes: got %v, want ErrABHashInvalid", err)
	}

	// Now advance to height 3 (DynamicPlasmaSpork, BridgeAndLiquiditySpork, HtlcSpork all active!).
	m3 := h.commitCustomMomentum(1_700_000_020, 2, 1000, 1000, nil)
	vctxPost := verifier.NewPoolContext(h.mp, h.ap, h.params)

	// Post-DP PL-8 trailing bytes -> ErrABDataTrailingBytes!
	postDPTrailing := preDPTrailing.Copy()
	postDPTrailing.MomentumAcknowledged = m3.Identifier()
	postDPTrailing.FusedPlasma = 100_000
	signAB(postDPTrailing, alice)
	if _, err := sup.ApplyBlock(vctxPost, postDPTrailing, DefaultApplyOptions()); !errors.Is(err, vmerr.ErrABDataTrailingBytes) {
		t.Fatalf("post-DP PL-8 trailing bytes: got %v, want ErrABDataTrailingBytes", err)
	}

	// Post-DP dirty scalar padding (exact 36B len, no trailing bytes) -> ErrABHashInvalid!
	postDPDirty := dirtyPadBlk.Copy()
	postDPDirty.MomentumAcknowledged = m3.Identifier()
	postDPDirty.FusedPlasma = 100_000
	signAB(postDPDirty, alice)
	if _, err := sup.ApplyBlock(vctxPost, postDPDirty, DefaultApplyOptions()); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("post-DP dirty scalar padding: got %v, want ErrABHashInvalid", err)
	}

	// Helper to run ApplySend directly against post-DP m3 context.
	ms3, rel3 := h.mp.GetFrontierMomentumStore()
	defer rel3()
	runPostDPSend := func(to types.Address, data []byte) error {
		vmCtx := NewAccountVmContext(AccountVmContextConfig{
			Address:       alice.addr,
			MomentumStore: ms3,
			SporkHeight:   m3.Height,
			Params:        h.params,
			ChainCache:    h.chainCache,
		})
		blk := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      1,
			BlockType:            nom.BlockTypeUserSend,
			Height:               1,
			MomentumAcknowledged: m3.Identifier(),
			Address:              alice.addr,
			ToAddress:            to,
			Data:                 data,
		}
		return sup.VM().ApplySend(vmCtx, blk)
	}

	// Rule 1: Liquidity.SetTokenTuple (% > 10_000 or uint32 overflow -> ErrInvalidPercentages).
	badTupleOver, _ := schema.PackMethod("SetTokenTuple", []string{"zts1"}, []uint32{10_001}, []uint32{10_000}, []common.Uint256{common.FromUint64(1)})
	if err := runPostDPSend(types.LiquidityContract, badTupleOver); !errors.Is(err, vmerr.ErrInvalidPercentages) {
		t.Fatalf("Rule 1 pct>10000: got %v, want ErrInvalidPercentages", err)
	}
	goodTuple, _ := schema.PackMethod("SetTokenTuple", []string{"zts1", "zts2"}, []uint32{4_000, 6_000}, []uint32{5_000, 5_000}, []common.Uint256{common.FromUint64(1), common.FromUint64(1)})
	if err := runPostDPSend(types.LiquidityContract, goodTuple); err != nil {
		t.Fatalf("Rule 1 valid tuple failed: %v", err)
	}

	// Rule 2: Htlc.Unlock (len(preimage) > 255 -> ErrInvalidPreimage).
	badUnlock, _ := schema.PackMethod("Unlock", types.Hash{1}, make([]byte, 256))
	if err := runPostDPSend(types.HtlcContract, badUnlock); !errors.Is(err, vmerr.ErrInvalidPreimage) {
		t.Fatalf("Rule 2 preimage 256B: got %v, want ErrInvalidPreimage", err)
	}
	goodUnlock, _ := schema.PackMethod("Unlock", types.Hash{1}, make([]byte, 255))
	if err := runPostDPSend(types.HtlcContract, goodUnlock); err != nil {
		t.Fatalf("Rule 2 preimage 255B failed: %v", err)
	}

	// Rule 3: Bridge.UpdateWrapRequest & Bridge.UnwrapToken (len(sig) > 88 -> ErrInvalidECDSASignature).
	sig89 := string(make([]byte, 89))
	sig88 := string(make([]byte, 88))
	badWrapUpd, _ := schema.PackMethod("UpdateWrapRequest", types.Hash{1}, sig89)
	if err := runPostDPSend(types.BridgeContract, badWrapUpd); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("Rule 3a UpdateWrapRequest 89B sig: got %v, want ErrInvalidECDSASignature", err)
	}
	goodWrapUpd, _ := schema.PackMethod("UpdateWrapRequest", types.Hash{1}, sig88)
	if err := runPostDPSend(types.BridgeContract, goodWrapUpd); err != nil {
		t.Fatalf("Rule 3a UpdateWrapRequest 88B sig failed: %v", err)
	}
	badUnwrap, _ := schema.PackMethod("UnwrapToken", uint32(1), uint32(1), types.Hash{1}, uint32(0), bob.addr, "0x0", common.FromUint64(1), sig89)
	if err := runPostDPSend(types.BridgeContract, badUnwrap); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("Rule 3b UnwrapToken 89B sig: got %v, want ErrInvalidECDSASignature", err)
	}
	goodUnwrap, _ := schema.PackMethod("UnwrapToken", uint32(1), uint32(1), types.Hash{1}, uint32(0), bob.addr, "0x0", common.FromUint64(1), sig88)
	if err := runPostDPSend(types.BridgeContract, goodUnwrap); err != nil {
		t.Fatalf("Rule 3b UnwrapToken 88B sig failed: %v", err)
	}

	// Rule 4: Bridge/Liquidity.NominateGuardians (len < 5 || len > 30 || duplicate -> ErrInvalidGuardians).
	mkAddrs := func(n int) []types.Address {
		out := make([]types.Address, n)
		for i := 0; i < n; i++ {
			out[i] = newKP(byte(0x40 + i)).addr
		}
		return out
	}
	g4, _ := schema.PackMethod("NominateGuardians", mkAddrs(4))
	g31, _ := schema.PackMethod("NominateGuardians", mkAddrs(31))
	dupList := mkAddrs(5)
	dupList[4] = dupList[1]
	gDup, _ := schema.PackMethod("NominateGuardians", dupList)
	g5, _ := schema.PackMethod("NominateGuardians", mkAddrs(5))
	for _, contractAddr := range []types.Address{types.BridgeContract, types.LiquidityContract} {
		for _, badData := range [][]byte{g4, g31, gDup} {
			if err := runPostDPSend(contractAddr, badData); !errors.Is(err, vmerr.ErrInvalidGuardians) {
				t.Fatalf("Rule 4 (%s) invalid guardians: got %v, want ErrInvalidGuardians", contractAddr, err)
			}
		}
		if err := runPostDPSend(contractAddr, g5); err != nil {
			t.Fatalf("Rule 4 (%s) 5 distinct guardians failed: %v", contractAddr, err)
		}
	}

	// Rule 5: Bridge.ChangeTssECDSAPubKey (PR #347: 33B secp256k1 point check).
	badB64, _ := schema.PackMethod("ChangeTssECDSAPubKey", "!!!not-base64!!!", "", "")
	if err := runPostDPSend(types.BridgeContract, badB64); !errors.Is(err, vmerr.ErrInvalidB64Decode) {
		t.Fatalf("Rule 5 bad b64: got %v, want ErrInvalidB64Decode", err)
	}
	badLen32, _ := schema.PackMethod("ChangeTssECDSAPubKey", base64.StdEncoding.EncodeToString(make([]byte, 32)), "", "")
	if err := runPostDPSend(types.BridgeContract, badLen32); !errors.Is(err, vmerr.ErrInvalidCompressedECDSAPubKeyLength) {
		t.Fatalf("Rule 5 32B pubkey: got %v, want ErrInvalidCompressedECDSAPubKeyLength", err)
	}
	// 33 bytes with invalid prefix 0x05 (not on secp256k1).
	offCurve := make([]byte, 33)
	offCurve[0] = 0x05
	offCurve[32] = 1
	badCurve, _ := schema.PackMethod("ChangeTssECDSAPubKey", base64.StdEncoding.EncodeToString(offCurve), "", "")
	if err := runPostDPSend(types.BridgeContract, badCurve); !errors.Is(err, vmerr.ErrInvalidCompressedECDSAPubKey) {
		t.Fatalf("Rule 5 off-curve 33B pubkey: got %v, want ErrInvalidCompressedECDSAPubKey", err)
	}
	// Valid compressed secp256k1 point derived from scalar k = 7.
	var priv32 [32]byte
	priv32[31] = 7
	uncomp65, err := crypto.ScalarBaseMult(priv32)
	if err != nil {
		t.Fatalf("ScalarBaseMult: %v", err)
	}
	comp33, err := crypto.CompressPubkey(uncomp65[:])
	if err != nil {
		t.Fatalf("CompressPubkey: %v", err)
	}
	goodCurve, _ := schema.PackMethod("ChangeTssECDSAPubKey", base64.StdEncoding.EncodeToString(comp33[:]), "", "")
	if err := runPostDPSend(types.BridgeContract, goodCurve); err != nil {
		t.Fatalf("Rule 5 valid 33B secp256k1 pubkey failed: %v", err)
	}

	// ApplyTransfer: insufficient balance -> ErrInsufficientBalance; exact balance -> 32 zero bytes written!
	vmCtxBal := NewAccountVmContext(AccountVmContextConfig{
		Address:       alice.addr,
		MomentumStore: ms3,
		SporkHeight:   m3.Height,
		Params:        h.params,
	})
	overSend := &nom.AccountBlock{
		BlockType:     nom.BlockTypeUserSend,
		Address:       alice.addr,
		ToAddress:     bob.addr,
		Amount:        common.FromUint64(100_000_000_001),
		TokenStandard: types.ZnnTokenStandard,
	}
	if err := sup.VM().ApplyTransfer(vmCtxBal, overSend); !errors.Is(err, vmerr.ErrInsufficientBalance) {
		t.Fatalf("overspend: got %v, want ErrInsufficientBalance", err)
	}
	exactSend := overSend.Copy()
	exactSend.Amount = common.FromUint64(100_000_000_000)
	if err := sup.VM().ApplyTransfer(vmCtxBal, exactSend); err != nil {
		t.Fatalf("exact spend failed: %v", err)
	}
	// Verify exact 32 zero bytes written in Changes() (NEVER deleted!).
	patch := vmCtxBal.Changes()
	var znnKey [1 + types.ZTSSize]byte
	znnKey[0] = chain.PrefixAccountBalance
	copy(znnKey[1:], types.ZnnTokenStandard[:])
	foundZero := false
	for _, e := range patch.Entries() {
		if len(e.Key) == len(znnKey) && string(e.Key) == string(znnKey[:]) {
			if e.Deleted || len(e.Value) != 32 {
				t.Fatalf("zero balance entry must be 32 zero bytes (not deleted), got deleted=%v len=%d", e.Deleted, len(e.Value))
			}
			for _, b := range e.Value {
				if b != 0 {
					t.Fatalf("expected 32 zero bytes, got %x", e.Value)
				}
			}
			foundZero = true
		}
	}
	if !foundZero {
		t.Fatalf("expected 32-byte zero balance mutation in Changes() for exact spend")
	}
	_ = m1
}

// -----------------------------------------------------------------------------
// 4. ContractReceive: Rollback, Reset Preserving SequencerPopFront,
//    Pre/Post EmbeddedRefundSpork, AutoReceiveMismatch (Issue #239) & Panic
// -----------------------------------------------------------------------------

func TestContractReceiveRollbackRefundSporkAndIssue239(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0x31)

	// Custom contract methods on PlasmaContract / SentinelContract for rollback testing:
	// - DirtyFail: writes storage key [0x09] BEFORE returning ErrPermissionDenied.
	// - Step5Fail: writes storage key [0x0a] and emits 2 descendants where d1 overspends balance!
	// - PanicRecv: panics inside ReceiveBlock -> recovered as ErrVmRunPanic.
	selDirtyFail := [4]byte{0xd1, 0x01, 0x02, 0x03}
	selStep5Fail := [4]byte{0xd2, 0x01, 0x02, 0x03}
	selPanicRecv := [4]byte{0xd3, 0x01, 0x02, 0x03}
	selPanicSend := [4]byte{0x4d, 0xd2, 0x35, 0x17} // Sentinel.Register() so EnoughPlasma resolves canonical 52,500 base plasma

	rb := NewDefaultRegistryBuilder(h.params)
	rb.RegisterMethod(types.SentinelContract, 0, &mockMethod{
		name: "DirtyFail", selector: selDirtyFail,
		receive: func(ctx abi_common.VmContext, sb *nom.AccountBlock) ([]*nom.AccountBlock, error) {
			if err := ctx.SetStorage([]byte{0x09}, []byte("must-rewind")); err != nil {
				return nil, err
			}
			return nil, vmerr.ErrPermissionDenied
		},
	})
	rb.RegisterMethod(types.SentinelContract, 0, &mockMethod{
		name: "Step5Fail", selector: selStep5Fail,
		receive: func(ctx abi_common.VmContext, sb *nom.AccountBlock) ([]*nom.AccountBlock, error) {
			if err := ctx.SetStorage([]byte{0x0a}, []byte("step4-must-rewind")); err != nil {
				return nil, err
			}
			d0 := ctx.EmitContractSend(alice.addr, types.ZnnTokenStandard, common.FromUint64(10), nil)
			d1 := ctx.EmitContractSend(alice.addr, types.ZnnTokenStandard, common.FromUint64(9_999_999), nil) // overspends!
			return []*nom.AccountBlock{d0, d1}, nil
		},
	})
	rb.RegisterMethod(types.SentinelContract, 0, &mockMethod{
		name: "PanicRecv", selector: selPanicRecv,
		receive: func(abi_common.VmContext, *nom.AccountBlock) ([]*nom.AccountBlock, error) {
			panic("boom inside ReceiveBlock")
		},
	})
	rb.RegisterMethod(types.SentinelContract, 0, &mockMethod{
		name: "PanicSend", selector: selPanicSend,
		validate: func(*nom.AccountBlock) error {
			panic("boom inside ValidateSendBlock")
		},
	})
	// Register LiquidityContract with a dummy method so it exists in Origin variant.
	rb.RegisterMethod(types.LiquidityContract, 0, &mockMethod{
		name: "Dummy", selector: [4]byte{0x01, 0x02, 0x03, 0x04},
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   rb.Build(),
		Params:     h.params,
		ChainCache: h.chainCache,
	})

	// Seed genesis + a non-burnable ZNN token (owned by sporkKP, IsBurnable=false)
	// so LiquidityContract calling Token.Burn() fails ReceiveBlock with ErrPermissionDenied!
	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.ZnnTokenStandard, common.FromUint64(100_000_000))
		seedTokenInfo(t, ms, token.TokenInfo{
			TokenStandard: types.ZnnTokenStandard,
			Owner:         h.sporkKP.addr,
			TokenName:     "Zenon",
			TokenSymbol:   "ZNN",
			TokenDomain:   "zenon.network",
			TotalSupply:   common.FromUint64(1_000_000_000_000),
			MaxSupply:     common.FromUint64(1_000_000_000_000),
			Decimals:      8,
			IsMintable:    true,
			IsBurnable:    false, // causes embedded Token.Burn() to fail!
		})
	})

	// Test Panic recovery in ValidateSendBlock -> ErrVmRunPanic!
	// Use fused QSR plasma (skipping expensive PoW mining in unit tests).
	panicSendBlk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: m1.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.SentinelContract,
		Data:                 selPanicSend[:],
		FusedPlasma:          0,
		Difficulty:           60_000 * pow.PoWDifficultyPerPlasma,
	}
	signAB(panicSendBlk, alice)
	vctx1 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	if _, err := sup.ApplyBlock(vctx1, panicSendBlk, ApplyOptions{SkipVerify: true, External: false}); !errors.Is(err, vmerr.ErrVmRunPanic) {
		t.Fatalf("ValidateSendBlock panic: got %v, want ErrVmRunPanic", err)
	}

	// Commit 4 confirmed sends to SentinelContract (in FIFO slots 0..3) and
	// 1 embedded ContractSend from LiquidityContract -> TokenContract calling Token.Burn()!
	sDirty := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend, Height: 1,
		MomentumAcknowledged: m1.Identifier(), Address: alice.addr, ToAddress: types.SentinelContract,
		Amount: common.FromUint64(500), TokenStandard: types.ZnnTokenStandard, Data: selDirtyFail[:],
	}
	signAB(sDirty, alice)

	sStep5 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend, Height: 2, PreviousHash: sDirty.Hash,
		MomentumAcknowledged: m1.Identifier(), Address: alice.addr, ToAddress: types.SentinelContract,
		Amount: common.FromUint64(600), TokenStandard: types.ZnnTokenStandard, Data: selStep5Fail[:],
	}
	signAB(sStep5, alice)

	sUnknown := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend, Height: 3, PreviousHash: sStep5.Hash,
		MomentumAcknowledged: m1.Identifier(), Address: alice.addr, ToAddress: types.SentinelContract,
		Amount: common.FromUint64(700), TokenStandard: types.ZnnTokenStandard, Data: []byte{0xfe, 0xed, 0xfa, 0xce},
	}
	signAB(sUnknown, alice)

	sPanic := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend, Height: 4, PreviousHash: sUnknown.Hash,
		MomentumAcknowledged: m1.Identifier(), Address: alice.addr, ToAddress: types.SentinelContract,
		Amount: common.FromUint64(800), TokenStandard: types.ZnnTokenStandard, Data: selPanicRecv[:],
	}
	signAB(sPanic, alice)

	// Embedded LiquidityContract -> TokenContract calling Token.Burn() (0x3395ab94).
	embBurn := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeContractSend, Height: 1,
		MomentumAcknowledged: m1.Identifier(), Address: types.LiquidityContract, ToAddress: types.TokenContract,
		Amount: common.FromUint64(1_000), TokenStandard: types.ZnnTokenStandard, Data: append([]byte(nil), vmerr.TokenBurnSelector[:]...),
	}
	embBurn.Hash = embBurn.ComputeHash()

	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		for _, b := range []*nom.AccountBlock{sDirty, sStep5, sUnknown, sPanic, embBurn} {
			if err := ms.GetAccountStore(b.Address).SetFrontier(b); err != nil {
				t.Fatalf("SetFrontier: %v", err)
			}
			if err := ms.ApplyAccountBlockCommit(b, nil, 2); err != nil {
				t.Fatalf("ApplyAccountBlockCommit: %v", err)
			}
		}
	})

	// --- Test A: DirtyFail rollback (Step 4) ---
	// Must rewind [0x09], preserve SequencerCursor=1, emit 1 refund ContractSend of 500 ZNN, Data=be_u64(2)!
	vctx2 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	txDirty, rbCause, fatalErr := sup.GenerateContractReceive(vctx2, types.SentinelContract, sDirty.Hash, m2.Identifier(), nil)
	if fatalErr != nil || !errors.Is(rbCause, vmerr.ErrPermissionDenied) || txDirty == nil {
		t.Fatalf("DirtyFail GenerateContractReceive: tx=%v rbCause=%v fatalErr=%v", txDirty, rbCause, fatalErr)
	}
	if binary.BigEndian.Uint64(txDirty.Block.Data) != 2 {
		t.Fatalf("DirtyFail status = %x, want be_u64(2)", txDirty.Block.Data)
	}
	if len(txDirty.Block.DescendantBlocks) != 1 || txDirty.Block.DescendantBlocks[0].Amount != common.FromUint64(500) || txDirty.Block.DescendantBlocks[0].ToAddress != alice.addr {
		t.Fatalf("DirtyFail expected 1 refund of 500 ZNN to alice, got %+v", txDirty.Block.DescendantBlocks)
	}
	// Verify dirty storage key [0x04, 0x09] is NOT present in Changes, while [0x07] (SequencerCursor=1) IS present!
	var sawCursor, sawDirty bool
	for _, e := range txDirty.Changes.Entries() {
		if len(e.Key) == 1 && e.Key[0] == chain.KeyAccountSequencerCursor && binary.BigEndian.Uint64(e.Value) == 1 {
			sawCursor = true
		}
		if len(e.Key) == 2 && e.Key[0] == chain.PrefixAccountContractStorage && e.Key[1] == 0x09 {
			sawDirty = true
		}
	}
	if !sawCursor || sawDirty {
		t.Fatalf("DirtyFail rollback invariant violated: sawCursor=%v (want true), sawDirty=%v (want false)", sawCursor, sawDirty)
	}

	// Verify matching external ContractReceive passes VerifyAndApplyContractReceive!
	if _, err := sup.VerifyAndApplyContractReceive(vctx2, txDirty.Block, DefaultApplyOptions()); err != nil {
		t.Fatalf("matching external ContractReceive failed: %v", err)
	}

	// --- Test B: Issue #239 rollback mismatch (rbCause != nil -> AutoReceiveFailedGenerationMismatchError, IsValidationError == false) ---
	badCH := txDirty.Block.Copy()
	badCH.ChangesHash[0] ^= 0xff
	err := func() error { _, e := sup.VerifyAndApplyContractReceive(vctx2, badCH, DefaultApplyOptions()); return e }()
	var failedGenDirty *vmerr.AutoReceiveFailedGenerationMismatchError
	if !errors.As(err, &failedGenDirty) || !errors.Is(err, vmerr.ErrPermissionDenied) || vmerr.IsValidationError(err) {
		t.Fatalf("tampered ChangesHash on rolled-back receive: got %v, want non-validation AutoReceiveFailedGenerationMismatchError(ErrPermissionDenied)", err)
	}

	badRawH := txDirty.Block.Copy()
	badRawH.Hash[0] ^= 0xff
	err = func() error {
		_, e := sup.VerifyAndApplyContractReceive(vctx2, badRawH, DefaultApplyOptions())
		return e
	}()
	if !errors.Is(err, vmerr.ErrABHashInvalid) || !vmerr.IsValidationError(err) {
		t.Fatalf("inconsistent raw Hash: got %v, want ErrABHashInvalid", err)
	}

	badH := txDirty.Block.Copy()
	badH.Data = []byte{0, 0, 0, 0, 0, 0, 0, 1} // self-consistent Hash, matching ChangesHash, differing Data -> differing Hash!
	badH.Hash = badH.ComputeHash()
	err = func() error { _, e := sup.VerifyAndApplyContractReceive(vctx2, badH, DefaultApplyOptions()); return e }()
	// Issue #373: a hash-authentic block whose local deterministic re-execution
	// refused with a deterministic contract refusal is a validation mismatch:
	// Refusal carries ErrPermissionDenied so protocol can remember the momentum
	// hash and quarantine the serving peer.
	var refusalMismatchErr *vmerr.AutoReceiveMismatchError
	if !errors.As(err, &refusalMismatchErr) || !errors.Is(err, vmerr.ErrAutoReceiveHashMismatch) ||
		!vmerr.IsValidationError(err) || !errors.Is(refusalMismatchErr.Refusal, vmerr.ErrPermissionDenied) ||
		!vmerr.IsDeterministicRefusalMismatch(err) {
		t.Fatalf("tampered Hash on rolled-back refusal receive: got %v, want validation AutoReceiveMismatchError with Refusal=ErrPermissionDenied (issue #373)", err)
	}

	// Commit txDirty into momentum 3 so cursor advances to 1 for Step5Fail!
	mvm := NewMomentumVM(sup)
	ms2, rel2 := h.mp.GetFrontierMomentumStore()
	m3Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m2.Hash, Height: 3, TimestampUnix: 1_700_000_020,
		Content: nom.NewMomentumContent([]*nom.AccountBlock{txDirty.Block}),
	}
	m3Tx, err := mvm.ApplyMomentum(ms2, &nom.DetailedMomentum{Momentum: m3Cand, AccountBlocks: []*nom.AccountBlock{txDirty.Block}}, ApplyMomentumOptions{
		BuildChangesHash: true, SkipHeaderVerify: true,
	})
	rel2()
	if err != nil {
		t.Fatalf("ApplyMomentum m3: %v", err)
	}
	signMom(m3Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m3Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m3: %v", err)
	}

	// --- Test C: Step 5 descendant failure rollback ---
	vctx3 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	txStep5, rbCause5, fatalErr5 := sup.GenerateContractReceive(vctx3, types.SentinelContract, sStep5.Hash, m2.Identifier(), nil)
	if fatalErr5 != nil || !errors.Is(rbCause5, vmerr.ErrInsufficientBalance) || txStep5 == nil {
		t.Fatalf("Step5Fail: tx=%v rbCause=%v fatalErr=%v", txStep5, rbCause5, fatalErr5)
	}
	if binary.BigEndian.Uint64(txStep5.Block.Data) != 2 || len(txStep5.Block.DescendantBlocks) != 1 || txStep5.Block.DescendantBlocks[0].Amount != common.FromUint64(600) {
		t.Fatalf("Step5Fail must roll back d0+storage and emit 600 ZNN refund, got %+v", txStep5.Block)
	}
	for _, e := range txStep5.Changes.Entries() {
		if len(e.Key) == 2 && e.Key[0] == chain.PrefixAccountContractStorage && e.Key[1] == 0x0a {
			t.Fatalf("Step5Fail did not rewind [0x0a] storage key!")
		}
	}

	// Commit txStep5 into m4 (cursor -> 2) to test Step 3 ErrContractMethodNotFound BEFORE Save()!
	ms3, rel3 := h.mp.GetFrontierMomentumStore()
	m4Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m3Tx.Detailed.Momentum.Hash, Height: 4, TimestampUnix: 1_700_000_030,
		Content: nom.NewMomentumContent([]*nom.AccountBlock{txStep5.Block}),
	}
	// txStep5 acknowledges m2 while the parent is m3: the delayed receive MUST be
	// re-executed at its m2 snapshot (issue #74 / LUP-225), as every production
	// ApplyMomentum caller wires.
	m4Tx, err := mvm.ApplyMomentum(ms3, &nom.DetailedMomentum{Momentum: m4Cand, AccountBlocks: []*nom.AccountBlock{txStep5.Block}}, ApplyMomentumOptions{
		BuildChangesHash: true, SkipHeaderVerify: true, StoreLoader: h.mp.GetMomentumStoreAt,
	})
	rel3()
	if err != nil {
		t.Fatalf("ApplyMomentum m4: %v", err)
	}
	signMom(m4Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m4Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m4: %v", err)
	}

	// --- Test D: Step 3 GetMethod ErrContractMethodNotFound BEFORE Save() ---
	vctx4 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	txUnk, rbCauseUnk, fatalErrUnk := sup.GenerateContractReceive(vctx4, types.SentinelContract, sUnknown.Hash, m2.Identifier(), nil)
	if fatalErrUnk != nil || !errors.Is(rbCauseUnk, vmerr.ErrContractMethodNotFound) || txUnk == nil {
		t.Fatalf("Step 3 unknown method: tx=%v rbCause=%v fatalErr=%v", txUnk, rbCauseUnk, fatalErrUnk)
	}
	if binary.BigEndian.Uint64(txUnk.Block.Data) != 2 || len(txUnk.Block.DescendantBlocks) != 1 || txUnk.Block.DescendantBlocks[0].Amount != common.FromUint64(700) {
		t.Fatalf("Step 3 unknown method must advance cursor and refund 700 ZNN, got %+v", txUnk.Block)
	}

	// Commit txUnk into m5 (cursor -> 3) to test PanicRecv & Issue #239 AutoReceiveFailedGenerationMismatchError!
	ms4, rel4 := h.mp.GetFrontierMomentumStore()
	m5Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m4Tx.Detailed.Momentum.Hash, Height: 5, TimestampUnix: 1_700_000_040,
		Content: nom.NewMomentumContent([]*nom.AccountBlock{txUnk.Block}),
	}
	// txUnk acknowledges m2 while the parent is m4 (issue #74 / LUP-225).
	m5Tx, err := mvm.ApplyMomentum(ms4, &nom.DetailedMomentum{Momentum: m5Cand, AccountBlocks: []*nom.AccountBlock{txUnk.Block}}, ApplyMomentumOptions{
		BuildChangesHash: true, SkipHeaderVerify: true, StoreLoader: h.mp.GetMomentumStoreAt,
	})
	rel4()
	if err != nil {
		t.Fatalf("ApplyMomentum m5: %v", err)
	}
	signMom(m5Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m5Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m5: %v", err)
	}

	// --- Test E: ReceiveBlock panic recovered as ErrVmRunPanic AND Issue #239 non-validation classification ---
	vctx5 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	if _, _, fErr := sup.GenerateContractReceive(vctx5, types.SentinelContract, sPanic.Hash, m2.Identifier(), nil); !errors.Is(fErr, vmerr.ErrVmRunPanic) {
		t.Fatalf("ReceiveBlock panic: got %v, want ErrVmRunPanic", fErr)
	}
	extPanic := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeContractReceive,
		Height: txUnk.Block.Height + 1, PreviousHash: txUnk.Block.Hash,
		MomentumAcknowledged: m2.Identifier(), Address: types.SentinelContract, FromBlockHash: sPanic.Hash,
	}
	extPanic.Hash = extPanic.ComputeHash()
	_, err = sup.VerifyAndApplyContractReceive(vctx5, extPanic, ApplyOptions{SkipVerify: true})
	var failedGen *vmerr.AutoReceiveFailedGenerationMismatchError
	if !errors.As(err, &failedGen) || !errors.Is(err, vmerr.ErrVmRunPanic) || vmerr.IsValidationError(err) {
		t.Fatalf("Issue #239 failed generation mismatch: got %v, want non-validation AutoReceiveFailedGenerationMismatchError(ErrVmRunPanic)", err)
	}

	// --- Test F: Pre-EmbeddedRefundSpork contract-to-contract stall vs Post-EmbeddedRefundSpork recovery + empty-data deposit ---
	// Pre-spork: TokenContract rolls back LiquidityContract's Token.Burn() -> ApplySend to LiquidityContract with Data=[] fails with ErrContractMethodNotFound!
	if _, _, fErr := sup.GenerateContractReceive(vctx5, types.TokenContract, embBurn.Hash, m2.Identifier(), nil); !errors.Is(fErr, vmerr.ErrContractMethodNotFound) {
		t.Fatalf("pre-EmbeddedRefundSpork contract-to-contract rollback must stall with ErrContractMethodNotFound, got %v", fErr)
	}

	// Activate EmbeddedRefundSpork at height 7!
	h.commitCustomMomentum(1_700_000_050, 1, 0, 0, func(ms *chain.MomentumStore) {
		seedSpork(t, ms, types.EmbeddedRefundSpork, "EmbeddedRefundSpork", true, 7)
	})
	m7 := h.commitCustomMomentum(1_700_000_060, 1, 0, 0, nil)

	// Post-EmbeddedRefundSpork: GenerateContractReceive resolves EmbeddedRefundRecoveryHeight = 7 automatically,
	// uses direct ApplyTransfer for the refund ContractSend back to LiquidityContract, and succeeds!
	vctx7 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	txRecov, rbCauseRecov, fatalErrRecov := sup.GenerateContractReceive(vctx7, types.TokenContract, embBurn.Hash, types.ZeroHashHeight, nil)
	if fatalErrRecov != nil || !errors.Is(rbCauseRecov, vmerr.ErrPermissionDenied) || txRecov == nil {
		t.Fatalf("post-EmbeddedRefundSpork recovery failed: tx=%v rbCause=%v fatalErr=%v", txRecov, rbCauseRecov, fatalErrRecov)
	}
	if txRecov.Block.MomentumAcknowledged != m7.Identifier() {
		t.Fatalf("recovery MA = %+v, want m7 (%+v)", txRecov.Block.MomentumAcknowledged, m7.Identifier())
	}
	if binary.BigEndian.Uint64(txRecov.Block.Data) != 2 || len(txRecov.Block.DescendantBlocks) != 1 {
		t.Fatalf("expected rolled-back ContractReceive with 1 refund descendant, got %+v", txRecov.Block)
	}
	refundCS := txRecov.Block.DescendantBlocks[0]
	if refundCS.ToAddress != types.LiquidityContract || refundCS.Amount != common.FromUint64(1_000) || len(refundCS.Data) != 0 {
		t.Fatalf("unexpected refund ContractSend: %+v", refundCS)
	}
	// Verify txRecov passes full verifier checks!
	if _, err := sup.VerifyAndApplyContractReceive(vctx7, txRecov.Block, DefaultApplyOptions()); err != nil {
		t.Fatalf("recovery ContractReceive failed VerifyAndApplyContractReceive: %v", err)
	}

	// Commit txRecov in momentum 8 so refundCS enters LiquidityContract's FIFO mailbox!
	ms7, rel7 := h.mp.GetFrontierMomentumStore()
	m8Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m7.Hash, Height: 8, TimestampUnix: 1_700_000_070,
		Content: nom.NewMomentumContent([]*nom.AccountBlock{txRecov.Block}),
	}
	m8Tx, err := mvm.ApplyMomentum(ms7, &nom.DetailedMomentum{Momentum: m8Cand, AccountBlocks: []*nom.AccountBlock{txRecov.Block}}, ApplyMomentumOptions{
		BuildChangesHash: true, NowUnix: 1_700_000_075,
	})
	rel7()
	if err != nil {
		t.Fatalf("ApplyMomentum m8: %v", err)
	}
	signMom(m8Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m8Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m8: %v", err)
	}

	// Step 2: LiquidityContract receives empty-data refundCS post-EmbeddedRefundSpork ->
	// credits 1,000 ZNN directly and succeeds with Data = be_u64(1) and 0 descendants!
	vctx8 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	txDeposit, rbDep, fErrDep := sup.GenerateContractReceive(vctx8, types.LiquidityContract, refundCS.Hash, m8Tx.Detailed.Momentum.Identifier(), nil)
	if fErrDep != nil || rbDep != nil || txDeposit == nil {
		t.Fatalf("post-EmbeddedRefundSpork empty-data deposit failed: tx=%v rb=%v err=%v", txDeposit, rbDep, fErrDep)
	}
	if binary.BigEndian.Uint64(txDeposit.Block.Data) != 1 || len(txDeposit.Block.DescendantBlocks) != 0 {
		t.Fatalf("expected clean deposit Data=be_u64(1) & 0 descendants, got data=%x desc=%d", txDeposit.Block.Data, len(txDeposit.Block.DescendantBlocks))
	}
	// On a successful receive (rbCause == nil), tampered ChangesHash returns validation AutoReceiveMismatchError!
	badDepCH := txDeposit.Block.Copy()
	badDepCH.ChangesHash[0] ^= 0xff
	if _, err := sup.VerifyAndApplyContractReceive(vctx8, badDepCH, DefaultApplyOptions()); !errors.Is(err, vmerr.ErrAutoReceiveChangesHashMismatch) || !vmerr.IsValidationError(err) {
		t.Fatalf("tampered ChangesHash on succeeded receive: got %v, want validation AutoReceiveMismatchError(ChangesHash)", err)
	}
}

// -----------------------------------------------------------------------------
// 5. MomentumVM End-to-End With Plasma, Token, and Spork Contracts
// -----------------------------------------------------------------------------

type testSealVerifier struct {
	err error
}

func (s testSealVerifier) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return s.err }
func (s testSealVerifier) MaxReorgDepth(uint64, uint64) uint64                  { return 30 }

func TestMomentumVMEndToEndWithPlasmaTokenSpork(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0x71)
	bob := newKP(0x72)

	// Genesis: fund Alice with 100 ZNN + 100 QSR and initial fused QSR (100 QSR = 210,000 plasma),
	// and SporkAddress with 50 QSR fused (105,000 plasma). Bob starts with ZERO fused QSR!
	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.ZnnTokenStandard, common.FromUint64(10_000_000_000)) // 100 ZNN
		seedBalance(t, ms, alice.addr, types.QsrTokenStandard, common.FromUint64(10_000_000_000)) // 100 QSR
		seedBalance(t, ms, h.sporkKP.addr, types.ZnnTokenStandard, common.FromUint64(1_000_000_000))

		aliceFusedKey := plasma.FusedAmountKey(alice.addr)
		aliceFused := common.FromUint64(10_000_000_000).ToBytes32() // 100 QSR -> 210,000 plasma
		if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(aliceFusedKey[:], aliceFused[:]); err != nil {
			t.Fatalf("seed alice fused: %v", err)
		}
		sporkFusedKey := plasma.FusedAmountKey(h.sporkKP.addr)
		sporkFused := common.FromUint64(5_000_000_000).ToBytes32() // 50 QSR -> 105,000 plasma
		if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(sporkFusedKey[:], sporkFused[:]); err != nil {
			t.Fatalf("seed spork fused: %v", err)
		}
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewDefaultRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)

	// --- Momentum 2: Alice sends 2 contiguous user blocks in the SAME momentum! ---
	// 1) Plasma.Fuse(bob) with 20 QSR (52,500 fused plasma) -> gives Bob 42,000 plasma!
	fuseData, err := plasma.ABI().PackMethod("Fuse", bob.addr)
	if err != nil {
		t.Fatalf("PackMethod Fuse: %v", err)
	}
	bFuse := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: types.PlasmaContract,
		Amount: common.FromUint64(2_000_000_000), TokenStandard: types.QsrTokenStandard,
		Data: fuseData, FusedPlasma: 52_500,
	}
	signAB(bFuse, alice)

	// 2) Token.IssueToken with 1 ZNN fee (73,500 fused plasma), chaining directly onto bFuse in SAME momentum!
	issueData, err := token.ABI().PackMethod(
		"IssueToken",
		"ZenonTest", "ZTST", "test.zenon.network",
		common.FromUint64(1_000_000), common.FromUint64(10_000_000),
		uint8(8), true, true, true,
	)
	if err != nil {
		t.Fatalf("PackMethod IssueToken: %v", err)
	}
	bIssue := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 2, PreviousHash: bFuse.Hash, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: types.TokenContract,
		Amount: common.FromUint64(100_000_000), TokenStandard: types.ZnnTokenStandard, // 1 ZNN fee
		Data: issueData, FusedPlasma: 73_500,
	}
	signAB(bIssue, alice)

	// 3) Spork.CreateSpork from genesis SporkAddress (52,500 fused plasma)!
	createSporkData, err := spork.ABI().PackMethod("CreateSpork", "TestSpork", "Clean-room MomentumVM test spork")
	if err != nil {
		t.Fatalf("PackMethod CreateSpork: %v", err)
	}
	bCreateSpork := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: h.sporkKP.addr, ToAddress: types.SporkContract,
		Data: createSporkData, FusedPlasma: 52_500,
	}
	signAB(bCreateSpork, h.sporkKP)

	m2Blocks := sortAccountBlocks([]*nom.AccountBlock{bFuse, bIssue, bCreateSpork})
	m2Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m1.Hash, Height: 2, TimestampUnix: 1_700_000_010,
		Content: nom.NewMomentumContent(m2Blocks),
	}

	ms1, rel1 := h.mp.GetFrontierMomentumStore()
	m2Tx, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{Momentum: m2Cand, AccountBlocks: m2Blocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_015, BuildChangesHash: true,
	})
	if err != nil {
		rel1()
		t.Fatalf("ApplyMomentum m2 (build): %v", err)
	}
	signMom(m2Tx.Detailed.Momentum, h.producer)

	// Re-verify m2 with BuildChangesHash=false + SealVerifier!
	if _, err := mvm.ApplyMomentum(ms1, m2Tx.Detailed, ApplyMomentumOptions{
		NowUnix: 1_700_000_015, SealVerifier: testSealVerifier{err: nil},
	}); err != nil {
		rel1()
		t.Fatalf("ApplyMomentum m2 (verify): %v", err)
	}
	// Single-bit tampered ChangesHash MUST fail with ErrMChangesHashInvalid!
	badM2 := m2Tx.Detailed.Momentum.Copy()
	badM2.ChangesHash[0] ^= 1
	if _, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{Momentum: badM2, AccountBlocks: m2Blocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_015,
	}); !errors.Is(err, vmerr.ErrMChangesHashInvalid) {
		rel1()
		t.Fatalf("tampered Momentum.ChangesHash: got %v, want ErrMChangesHashInvalid", err)
	}
	// Invalid producer seal MUST fail with vmerr.ErrMProducerInvalid!
	if _, err := mvm.ApplyMomentum(ms1, m2Tx.Detailed, ApplyMomentumOptions{
		NowUnix: 1_700_000_015, SealVerifier: testSealVerifier{err: engine.ErrMProducerInvalid},
	}); !errors.Is(err, vmerr.ErrMProducerInvalid) {
		rel1()
		t.Fatalf("invalid producer seal: got %v, want ErrMProducerInvalid", err)
	}
	rel1()

	if err := h.mp.AddMomentumTransaction(m2Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m2: %v", err)
	}

	// Verify MomentumStore mirrored Alice's debited ZNN balance (99 ZNN) into [0x08] || alice!
	ms2, rel2 := h.mp.GetFrontierMomentumStore()
	znnMirror, err := ms2.GetZnnBalance(alice.addr)
	if err != nil || znnMirror != common.FromUint64(9_900_000_000) {
		rel2()
		t.Fatalf("MomentumStore [0x08] ZNN mirror = (%s, %v), want 9900000000", znnMirror, err)
	}

	// --- Momentum 3: Generate & commit ContractReceives for Plasma, Token, and Spork! ---
	vctx2 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	crPlasma, rb1, f1 := sup.GenerateContractReceive(vctx2, types.PlasmaContract, bFuse.Hash, m2Tx.Detailed.Momentum.Identifier(), nil)
	crToken, rb2, f2 := sup.GenerateContractReceive(vctx2, types.TokenContract, bIssue.Hash, m2Tx.Detailed.Momentum.Identifier(), nil)
	crSpork, rb3, f3 := sup.GenerateContractReceive(vctx2, types.SporkContract, bCreateSpork.Hash, m2Tx.Detailed.Momentum.Identifier(), nil)
	if f1 != nil || rb1 != nil || f2 != nil || rb2 != nil || f3 != nil || rb3 != nil {
		rel2()
		t.Fatalf("ContractReceive generation failed: plasma=(%v,%v) token=(%v,%v) spork=(%v,%v)", rb1, f1, rb2, f2, rb3, f3)
	}
	if len(crToken.Block.DescendantBlocks) != 1 {
		rel2()
		t.Fatalf("Token.IssueToken expected 1 mint descendant, got %d", len(crToken.Block.DescendantBlocks))
	}
	mintDesc := crToken.Block.DescendantBlocks[0]

	m3Blocks := sortAccountBlocks([]*nom.AccountBlock{crPlasma.Block, crToken.Block, crSpork.Block})
	m3Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m2Tx.Detailed.Momentum.Hash, Height: 3, TimestampUnix: 1_700_000_020,
		Content: nom.NewMomentumContent(m3Blocks),
	}
	m3Tx, err := mvm.ApplyMomentum(ms2, &nom.DetailedMomentum{Momentum: m3Cand, AccountBlocks: m3Blocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_025, BuildChangesHash: true,
	})
	rel2()
	if err != nil {
		t.Fatalf("ApplyMomentum m3: %v", err)
	}
	signMom(m3Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m3Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m3: %v", err)
	}

	// Verify ChainCache mirrored Bob's newly fused 20 QSR at height 3!
	cachedQsr, err := h.chainCache.GetBeneficiaryFusedQsr(bob.addr, 3)
	if err != nil || cachedQsr != common.FromUint64(2_000_000_000) {
		t.Fatalf("ChainCache BeneficiaryFusedQsr(bob, 3) = (%s, %v), want 2000000000", cachedQsr, err)
	}

	// --- Momentum 4: Alice receives her newly minted custom ZTS, AND Bob (who started with 0 plasma!)
	// spends his newly fused plasma (Difficulty=0, FusedPlasma=21,000) to send a 0-value message to Alice! ---
	bRecvZts := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserReceive,
		Height: 3, PreviousHash: bIssue.Hash, MomentumAcknowledged: m3Tx.Detailed.Momentum.Identifier(),
		Address: alice.addr, FromBlockHash: mintDesc.Hash,
		FusedPlasma: 21_000,
	}
	signAB(bRecvZts, alice)

	bBobSend := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m3Tx.Detailed.Momentum.Identifier(),
		Address: bob.addr, ToAddress: alice.addr,
		FusedPlasma: 21_000, // zero PoW — paid strictly from Bob's newly fused 20 QSR!
	}
	signAB(bBobSend, bob)

	m4Blocks := sortAccountBlocks([]*nom.AccountBlock{bRecvZts, bBobSend})
	ms3, rel3 := h.mp.GetFrontierMomentumStore()
	m4Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m3Tx.Detailed.Momentum.Hash, Height: 4, TimestampUnix: 1_700_000_030,
		Content: nom.NewMomentumContent(m4Blocks),
	}
	m4Tx, err := mvm.ApplyMomentum(ms3, &nom.DetailedMomentum{Momentum: m4Cand, AccountBlocks: m4Blocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_035, BuildChangesHash: true,
	})
	rel3()
	if err != nil {
		t.Fatalf("ApplyMomentum m4 (UserReceive + Bob newly fused plasma): %v", err)
	}
	signMom(m4Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m4Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m4: %v", err)
	}

	// Verify Alice holds 1,000,000 of the newly issued custom ZTS token + MarkAsReceived persisted,
	// and ChainCache recorded Bob's 21,000 ChainPlasma at height 4!
	ms4, rel4 := h.mp.GetFrontierMomentumStore()
	defer rel4()
	aliceStore := ms4.GetAccountStore(alice.addr)
	gotZtsBal, err := aliceStore.GetBalance(mintDesc.TokenStandard)
	if err != nil || gotZtsBal != common.FromUint64(1_000_000) {
		t.Fatalf("Alice custom ZTS balance = (%s, %v), want 1000000", gotZtsBal, err)
	}
	received, err := aliceStore.IsReceived(mintDesc.Hash)
	if err != nil || !received {
		t.Fatalf("Alice IsReceived(mintDesc) = (%v, %v), want (true, nil)", received, err)
	}
	bobCP, err := h.chainCache.GetChainPlasma(bob.addr, 4)
	if err != nil || bobCP != common.FromUint64(21_000) {
		t.Fatalf("ChainCache ChainPlasma(bob, 4) = (%s, %v), want 21000", bobCP, err)
	}

	// Regression: even with ChainCache == nil, two contiguous user blocks for Bob
	// in the SAME momentum MUST enforce the rolling plasma window against immutable
	// parentStore (Bob has 42,000 total plasma -> 21,000 + 21,001 MUST fail ErrNotEnoughPlasma!).
	supNoCache := NewSupervisor(SupervisorConfig{
		Registry:   NewDefaultRegistry(h.params),
		Params:     h.params,
		ChainCache: nil,
	})
	mvmNoCache := NewMomentumVM(supNoCache)
	bBob2 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 2, PreviousHash: bBobSend.Hash, MomentumAcknowledged: m4Tx.Detailed.Momentum.Identifier(),
		Address: bob.addr, ToAddress: alice.addr,
		FusedPlasma: 21_000,
	}
	signAB(bBob2, bob)
	bBob3Over := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 3, PreviousHash: bBob2.Hash, MomentumAcknowledged: m4Tx.Detailed.Momentum.Identifier(),
		Address: bob.addr, ToAddress: alice.addr,
		FusedPlasma: 21_001, // exceeds remaining 42,000 - 21,000 = 21,000!
	}
	signAB(bBob3Over, bob)
	m5Blocks := sortAccountBlocks([]*nom.AccountBlock{bBob2, bBob3Over})
	m5Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m4Tx.Detailed.Momentum.Hash, Height: 5, TimestampUnix: 1_700_000_040,
		Content: nom.NewMomentumContent(m5Blocks),
	}
	if _, err := mvmNoCache.ApplyMomentum(ms4, &nom.DetailedMomentum{Momentum: m5Cand, AccountBlocks: m5Blocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_045, BuildChangesHash: true,
	}); !errors.Is(err, vmerr.ErrNotEnoughPlasma) {
		t.Fatalf("same-momentum plasma double-spend with ChainCache==nil: got %v, want ErrNotEnoughPlasma", err)
	}
}

// -----------------------------------------------------------------------------
// 6. Regressions for #138 (Fail-Closed Historical Plasma, targetMA Validation,
//    Zero-Value ApplyMomentumOptions, PreverifiedMomentum Pointer Binding,
//    prefixAddIterator SeekGE/SeekLT & Non-ContractReceive Guard)
// -----------------------------------------------------------------------------

func TestHistoricalPlasmaFailClosedAndStoreLoader(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0x81)
	bob := newKP(0x82)

	// Height 1: Alice has 0 fused QSR.
	m1 := h.commitGenesis(nil)
	// Height 2: Alice gets 20 QSR fused (42,000 plasma).
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		key := plasma.FusedAmountKey(alice.addr)
		b32 := common.FromUint64(2_000_000_000).ToBytes32()
		if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(key[:], b32[:]); err != nil {
			t.Fatalf("seed fused: %v", err)
		}
	})
	// Height 3: empty momentum so frontier is m3 (both m1 and m2 are historical!).
	_ = h.commitCustomMomentum(1_700_000_020, 1, 0, 0, nil)

	ms3, rel3 := h.mp.GetFrontierMomentumStore()
	defer rel3()

	vm := NewVM(NewDefaultRegistry(h.params))

	// 1) Zero MA -> ErrABMAMustNotBeZero.
	ctxNoSrc := NewAccountVmContext(AccountVmContextConfig{
		Address:       alice.addr,
		MomentumStore: ms3,
		Params:        h.params,
	})
	blkZeroMA := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, Address: alice.addr, ToAddress: bob.addr, FusedPlasma: 21_000,
	}
	if err := vm.EnoughPlasma(ctxNoSrc, blkZeroMA); !errors.Is(err, vmerr.ErrABMAMustNotBeZero) {
		t.Fatalf("zero MA: got %v, want ErrABMAMustNotBeZero", err)
	}

	// 2) Non-canonical historical MA -> ErrABMAMissing.
	blkNonCanon := blkZeroMA.Copy()
	blkNonCanon.MomentumAcknowledged = types.HashHeight{Hash: types.Hash{0xaa}, Height: 1}
	if err := vm.EnoughPlasma(ctxNoSrc, blkNonCanon); !errors.Is(err, vmerr.ErrABMAMissing) {
		t.Fatalf("non-canonical MA: got %v, want ErrABMAMissing", err)
	}

	// 3) Canonical historical ma = m1 with ChainCache==nil && StoreLoader==nil ->
	// MUST fail closed (ErrVerifierInternal / ErrMomentumNotFound), NEVER silently read frontier ms3's 20 QSR!
	blkHistM1 := blkZeroMA.Copy()
	blkHistM1.MomentumAcknowledged = m1.Identifier()
	err := vm.EnoughPlasma(ctxNoSrc, blkHistM1)
	if !errors.Is(err, vmerr.ErrVerifierInternal) || !errors.Is(err, chain.ErrMomentumNotFound) {
		t.Fatalf("historical ma without cache or StoreLoader MUST fail closed, got %v", err)
	}

	// 4) Out-of-sync ChainCache (separate empty cache at height 0 != 3) && StoreLoader==nil -> MUST also fail closed!
	staleCache, err := cache.NewChainCache(storage.NewMemEngine())
	if err != nil {
		t.Fatalf("staleCache: %v", err)
	}
	defer staleCache.Close()
	ctxStaleCache := NewAccountVmContext(AccountVmContextConfig{
		Address:       alice.addr,
		MomentumStore: ms3,
		Params:        h.params,
		ChainCache:    staleCache,
	})
	if err := vm.EnoughPlasma(ctxStaleCache, blkHistM1.Copy()); !errors.Is(err, vmerr.ErrVerifierInternal) {
		t.Fatalf("out-of-sync ChainCache without StoreLoader MUST fail closed, got %v", err)
	}

	// 5) With StoreLoader = mp.GetMomentumStoreAt:
	// - At m1 (0 fused QSR): FusedPlasma=21,000 MUST be rejected with ErrNotEnoughPlasma!
	// - At m2 (20 fused QSR = 42,000 plasma): FusedPlasma=21,000 MUST succeed!
	ctxWithLoader := NewAccountVmContext(AccountVmContextConfig{
		Address:       alice.addr,
		MomentumStore: ms3,
		Params:        h.params,
		StoreLoader:   h.mp.GetMomentumStoreAt,
	})
	if err := vm.EnoughPlasma(ctxWithLoader, blkHistM1.Copy()); !errors.Is(err, vmerr.ErrNotEnoughPlasma) {
		t.Fatalf("historical m1 (0 QSR) via StoreLoader: got %v, want ErrNotEnoughPlasma", err)
	}
	blkHistM2 := blkZeroMA.Copy()
	blkHistM2.MomentumAcknowledged = m2.Identifier()
	if err := vm.EnoughPlasma(ctxWithLoader, blkHistM2); err != nil {
		t.Fatalf("historical m2 (20 QSR) via StoreLoader failed: %v", err)
	}
}

func TestGenerateEmbeddedReceiveTargetMAAndDirectNonContractGuard(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0x83)
	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.QsrTokenStandard, common.FromUint64(5_000_000_000))
	})

	fuseData, _ := plasma.ABI().PackMethod("Fuse", alice.addr)
	send := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: types.PlasmaContract,
		Amount: common.FromUint64(1_000_000_000), TokenStandard: types.QsrTokenStandard,
		Data: fuseData,
	}
	signAB(send, alice)
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		if err := ms.GetAccountStore(alice.addr).SetFrontier(send); err != nil {
			t.Fatalf("SetFrontier: %v", err)
		}
		if err := ms.ApplyAccountBlockCommit(send, nil, 2); err != nil {
			t.Fatalf("ApplyAccountBlockCommit: %v", err)
		}
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewDefaultRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	vctx := verifier.NewPoolContext(h.mp, h.ap, h.params)

	// Non-canonical targetMA (wrong hash at valid height 2) -> ErrABMAMissing!
	badHashMA := types.HashHeight{Hash: types.Hash{0xbb}, Height: m2.Height}
	if _, _, err := sup.GenerateContractReceive(vctx, types.PlasmaContract, send.Hash, badHashMA, nil); !errors.Is(err, vmerr.ErrABMAMissing) {
		t.Fatalf("non-canonical targetMA hash: got %v, want ErrABMAMissing", err)
	}
	// Out-of-range targetMA height -> ErrABMAMissing!
	badHeightMA := types.HashHeight{Hash: m2.Hash, Height: 99}
	if _, _, err := sup.GenerateContractReceive(vctx, types.PlasmaContract, send.Hash, badHeightMA, nil); !errors.Is(err, vmerr.ErrABMAMissing) {
		t.Fatalf("future targetMA height: got %v, want ErrABMAMissing", err)
	}
	// Canonical targetMA earlier than sendConfHeight (m1 height 1 < confHeight 2) -> ErrABFromBlockMissing!
	if _, _, err := sup.GenerateContractReceive(vctx, types.PlasmaContract, send.Hash, m1.Identifier(), nil); !errors.Is(err, vmerr.ErrABFromBlockMissing) {
		t.Fatalf("targetMA < sendConfHeight: got %v, want ErrABFromBlockMissing", err)
	}
	// Direct call to VerifyAndApplyContractReceive with non-ContractReceive MUST be rejected!
	if _, err := sup.VerifyAndApplyContractReceive(vctx, send, ApplyOptions{SkipVerify: true}); !errors.Is(err, vmerr.ErrABTypeMustBeContract) {
		t.Fatalf("VerifyAndApplyContractReceive on UserSend: got %v, want ErrABTypeMustBeContract", err)
	}
	cs := &nom.AccountBlock{BlockType: nom.BlockTypeContractSend}
	if _, err := sup.VerifyAndApplyContractReceive(vctx, cs, ApplyOptions{SkipVerify: true}); !errors.Is(err, vmerr.ErrABTypeInvalidExternal) {
		t.Fatalf("VerifyAndApplyContractReceive on ContractSend: got %v, want ErrABTypeInvalidExternal", err)
	}
}

func TestMomentumVMZeroValueOptionsAndPreverifiedPointerBinding(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	m1 := h.commitGenesis(nil)
	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewDefaultRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)

	ms1, rel1 := h.mp.GetFrontierMomentumStore()
	defer rel1()

	// Regression #138-3: zero-value ApplyMomentumOptions{} MUST still run verifier.VerifyMomentum!
	invalidHeaderMom := &nom.Momentum{
		Version:         99, // invalid version!
		ChainIdentifier: 1,
		PreviousHash:    m1.Hash,
		Height:          2,
		TimestampUnix:   1_700_000_010,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	signMom(invalidHeaderMom, h.producer)
	if _, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{Momentum: invalidHeaderMom}, ApplyMomentumOptions{}); !errors.Is(err, vmerr.ErrMVersionInvalid) {
		t.Fatalf("ApplyMomentumOptions{} MUST run VerifyMomentum: got %v, want ErrMVersionInvalid", err)
	}

	// Regression #138-4: PreverifiedMomentum pointer-bound to detailed.Momentum MUST hit on VerifyMomentumTransaction!
	validMom := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    m1.Hash,
		Height:          2,
		TimestampUnix:   1_700_000_010,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	signMom(validMom, h.producer)

	// Flip signature so uncached MomentumStatic fails, then construct a PreverifiedMomentum
	// bound strictly to validMom proving ApplyMomentum preserves validMom's pointer for
	// VerifyMomentumTransaction instead of passing a copy!
	tamperedMom := validMom.Copy()
	tamperedMom.Signature[0] ^= 0xff
	if err := verifier.VerifyMomentumStatic(tamperedMom); !errors.Is(err, vmerr.ErrMSignatureInvalid) {
		t.Fatalf("expected tamperedMom to fail uncached MomentumStatic, got %v", err)
	}
	// Verify with real PreverifyMomentum(validMom): validMom passes, tamperedMom fails.
	pmValid := verifier.PreverifyMomentum(validMom)
	if _, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{Momentum: validMom}, ApplyMomentumOptions{
		NowUnix:      1_700_000_015,
		Preverified:  pmValid,
		SealVerifier: testSealVerifier{err: nil},
	}); err != nil {
		t.Fatalf("ApplyMomentum with PreverifiedMomentum on validMom failed: %v", err)
	}
	if _, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{Momentum: tamperedMom}, ApplyMomentumOptions{
		NowUnix:      1_700_000_015,
		Preverified:  pmValid, // bound to validMom, NOT tamperedMom!
		SealVerifier: testSealVerifier{err: nil},
	}); !errors.Is(err, vmerr.ErrMSignatureInvalid) {
		t.Fatalf("ApplyMomentum with validMom's PreverifiedMomentum on tamperedMom MUST fail: got %v", err)
	}
}

func TestPrefixAddIteratorSeekBoundsAndFlatOverlay(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	h.commitGenesis(func(ms *chain.MomentumStore) {
		as := ms.GetAccountStore(types.PlasmaContract)
		if err := as.SetStorage([]byte{0x01, 'a'}, []byte("va")); err != nil {
			t.Fatalf("SetStorage a: %v", err)
		}
		if err := as.SetStorage([]byte{0x01, 'c'}, []byte("vc")); err != nil {
			t.Fatalf("SetStorage c: %v", err)
		}
		if err := as.SetStorage([]byte{0x02, 'z'}, []byte("vz")); err != nil {
			t.Fatalf("SetStorage z: %v", err)
		}
	})

	ms, rel := h.mp.GetFrontierMomentumStore()
	defer rel()
	baseReader := &accountStoreKVReader{as: ms.GetAccountStore(types.PlasmaContract)}

	// Direct prefixAddIterator test: SeekGE / SeekLT across prefix boundaries MUST invalidate Valid()!
	rawIt, err := baseReader.NewIter([]byte{chain.PrefixAccountContractStorage, 0x01}, []byte{chain.PrefixAccountContractStorage, 0x02})
	if err != nil {
		t.Fatalf("NewIter: %v", err)
	}
	defer rawIt.Close()

	if !rawIt.First() || !rawIt.Valid() || string(rawIt.Key()) != string([]byte{0x04, 0x01, 'a'}) {
		t.Fatalf("First failed: valid=%v key=%x", rawIt.Valid(), rawIt.Key())
	}
	// SeekGE past prefix (0x05) MUST return false AND leave Valid()==false, Key()==nil, Next()==false!
	if rawIt.SeekGE([]byte{0x05}) || rawIt.Valid() || rawIt.Key() != nil || rawIt.Next() {
		t.Fatalf("out-of-prefix SeekGE left iterator stale: valid=%v key=%x", rawIt.Valid(), rawIt.Key())
	}
	if !rawIt.Last() || !rawIt.Valid() || string(rawIt.Key()) != string([]byte{0x04, 0x01, 'c'}) {
		t.Fatalf("Last failed: valid=%v key=%x", rawIt.Valid(), rawIt.Key())
	}
	// SeekLT before prefix (0x03) MUST return false AND leave Valid()==false, Key()==nil, Prev()==false!
	if rawIt.SeekLT([]byte{0x03}) || rawIt.Valid() || rawIt.Key() != nil || rawIt.Prev() {
		t.Fatalf("out-of-prefix SeekLT left iterator stale: valid=%v key=%x", rawIt.Valid(), rawIt.Key())
	}
	// SeekLT at exact lower bound MUST return false and leave Valid()==false!
	if !rawIt.First() {
		t.Fatalf("First failed")
	}
	if rawIt.SeekLT([]byte{0x04, 0x01}) || rawIt.Valid() || rawIt.Key() != nil {
		t.Fatalf("SeekLT at lower bound left iterator stale: valid=%v key=%x", rawIt.Valid(), rawIt.Key())
	}

	// Full FlatOverlay.NewIter integration test (where overlayIterator polls baseIter.Valid()):
	ov := storage.NewFlatOverlay(baseReader, nil, nil)
	ov.Put([]byte{0x04, 0x01, 'b'}, []byte("vb"))
	ovIt, err := ov.NewIter([]byte{0x04, 0x01}, []byte{0x04, 0x02})
	if err != nil {
		t.Fatalf("FlatOverlay.NewIter: %v", err)
	}
	defer ovIt.Close()

	var keys []string
	for ok := ovIt.First(); ok; ok = ovIt.Next() {
		keys = append(keys, string(ovIt.Key()))
	}
	if len(keys) != 3 ||
		keys[0] != string([]byte{0x04, 0x01, 'a'}) ||
		keys[1] != string([]byte{0x04, 0x01, 'b'}) ||
		keys[2] != string([]byte{0x04, 0x01, 'c'}) {
		t.Fatalf("merged overlay keys = %x, want [040161 040162 040163]", keys)
	}
	// SeekGE past upper bound in FlatOverlay MUST return false and NOT leak stale base key!
	if !ovIt.First() {
		t.Fatalf("ovIt.First failed")
	}
	if ovIt.SeekGE([]byte{0x05}) || ovIt.Valid() {
		t.Fatalf("FlatOverlay SeekGE(0x05) leaked stale key=%x valid=%v", ovIt.Key(), ovIt.Valid())
	}
	// SeekLT before lower bound in FlatOverlay MUST return false and NOT leak stale base key!
	if !ovIt.Last() {
		t.Fatalf("ovIt.Last failed")
	}
	if ovIt.SeekLT([]byte{0x03}) || ovIt.Valid() {
		t.Fatalf("FlatOverlay SeekLT(0x03) leaked stale key=%x valid=%v", ovIt.Key(), ovIt.Valid())
	}
}

// -----------------------------------------------------------------------------
// 7. Remediations: Cross-Account targetMA Anchor (M_100 -> M_102 -> M_105),
//    Internal Receive Error Guard (Issue #239), O(1) Pre-Checks, Canonical
//    ContractReceive Block & Chained Uncommitted AccountPool Lookup
// -----------------------------------------------------------------------------

func writePillarInfo(t *testing.T, ms *chain.MomentumStore, info pillar.PillarInfo) {
	t.Helper()
	packed, err := pillar.ABI().PackVariable(
		"pillarInfo",
		info.Name,
		info.BlockProducingAddress,
		info.RewardWithdrawAddress,
		info.StakeAddress,
		info.Amount,
		info.RegistrationTime,
		info.RevokeTime,
		info.GiveBlockRewardPercentage,
		info.GiveDelegateRewardPercentage,
		info.PillarType,
	)
	if err != nil {
		t.Fatalf("PackVariable pillarInfo: %v", err)
	}
	key := pillar.PillarInfoKey(info.Name)
	if err := ms.GetAccountStore(types.PillarContract).SetStorage(key[:], packed); err != nil {
		t.Fatalf("SetStorage pillarInfo: %v", err)
	}
}

func TestAcceleratorTargetMACrossAccountAnchor(t *testing.T) {
	t.Parallel()
	sporkKP := newKP(0x99)
	customParams, err := common.AlphanetParams().WithGenesis(1_700_000_000, [20]byte(sporkKP.addr)).With(func(c *common.ProtocolParamsConfig) {
		c.UpdateMinMomentumHeightDiff = 10
	})
	if err != nil {
		t.Fatalf("customParams: %v", err)
	}
	h := newSupHarness(t, customParams)
	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewFullRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)

	owner := newKP(0xa1)
	stakeKP1 := newKP(0xa2)
	prodKP1 := newKP(0xa3)
	stakeKP2 := newKP(0xa4)
	prodKP2 := newKP(0xa5)

	// Genesis M_1: activate AcceleratorSpork & DynamicPlasmaSpork at height 2,
	// seed PillarOne as the sole active pillar, and fund owner for CreateProject.
	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedSpork(t, ms, types.AcceleratorSpork, "AcceleratorSpork", true, 2)
		seedSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 2)
		seedBalance(t, ms, owner.addr, types.ZnnTokenStandard, common.FromUint64(1_000_000_000_000))
		writePillarInfo(t, ms, pillar.PillarInfo{
			Name:                  "PillarOne",
			BlockProducingAddress: prodKP1.addr,
			RewardWithdrawAddress: stakeKP1.addr,
			StakeAddress:          stakeKP1.addr,
			Amount:                common.FromUint64(1_500_000_000_000),
			RegistrationTime:      1_700_000_000,
			RevokeTime:            0,
			PillarType:            pillar.PillarTypeNormal,
		})
	})

	// Advance empty momentums up to M_97.
	var curMom = m1
	for curMom.Height < 97 {
		curMom = h.commitCustomMomentum(1_700_000_000+curMom.Height*10, 2, 1000, 1000, nil)
	}

	// M_98: Owner sends Accelerator.CreateProject (fee = 1 ZNN).
	fee := h.params.Config().AcceleratorProjectCreationFeeZnn
	cpData, err := accelerator.ABI().PackMethod(
		"CreateProject",
		"ZenonSDK",
		"Deterministic cross-account targetMA test project",
		"https://zenon.network",
		common.FromUint64(10_000_000_000),
		common.FromUint64(0),
	)
	if err != nil {
		t.Fatalf("PackMethod CreateProject: %v", err)
	}
	bCreateProj := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: curMom.Identifier(),
		Address: owner.addr, ToAddress: types.AcceleratorContract,
		Amount: fee, TokenStandard: types.ZnnTokenStandard, Data: cpData,
	}
	signAB(bCreateProj, owner)
	m98 := h.commitCustomMomentum(1_700_000_980, 2, 1000, 1000, func(ms *chain.MomentumStore) {
		if err := ms.GetAccountStore(owner.addr).SetFrontier(bCreateProj); err != nil {
			t.Fatalf("SetFrontier: %v", err)
		}
		if err := ms.ApplyAccountBlockCommit(bCreateProj, nil, 98); err != nil {
			t.Fatalf("ApplyAccountBlockCommit: %v", err)
		}
	})

	// M_99: Confirm Accelerator's ContractReceive for CreateProject so project enters StatusVoting!
	vctx98 := verifier.NewPoolContext(h.mp, h.ap, h.params).WithMomentumStoreLoader(h.mp.GetMomentumStoreAt)
	crCreate, rbCreate, fErrCreate := sup.GenerateContractReceive(vctx98, types.AcceleratorContract, bCreateProj.Hash, m98.Identifier(), h.mp.GetMomentumStoreAt)
	if fErrCreate != nil || rbCreate != nil || crCreate == nil {
		t.Fatalf("CreateProject ContractReceive failed: rb=%v err=%v", rbCreate, fErrCreate)
	}
	ms98, rel98 := h.mp.GetFrontierMomentumStore()
	m99Cand := &nom.Momentum{
		Version: 2, ChainIdentifier: 1, PreviousHash: m98.Hash, Height: 99, TimestampUnix: 1_700_000_990,
		NextFusionPrice: 1000, NextWorkPrice: 1000,
		Content: nom.NewMomentumContent([]*nom.AccountBlock{crCreate.Block}),
	}
	m99Tx, err := mvm.ApplyMomentum(ms98, &nom.DetailedMomentum{Momentum: m99Cand, AccountBlocks: []*nom.AccountBlock{crCreate.Block}}, ApplyMomentumOptions{
		BuildChangesHash: true, SkipHeaderVerify: true, StoreLoader: h.mp.GetMomentumStoreAt,
	})
	rel98()
	if err != nil {
		t.Fatalf("ApplyMomentum M_99: %v", err)
	}
	signMom(m99Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m99Tx); err != nil {
		t.Fatalf("AddMomentumTransaction M_99: %v", err)
	}
	m99 := m99Tx.Detailed.Momentum

	// M_100: Confirm Accelerator.VoteByName(projID, "PillarOne", VoteYes) from stakeKP1,
	// Accelerator.VoteByProdAddress(projID, VoteYes) from prodKP1, and Accelerator.Update()!
	voteByNameData, err := accelerator.ABI().PackMethod("VoteByName", bCreateProj.Hash, "PillarOne", accelerator.VoteYes)
	if err != nil {
		t.Fatalf("PackMethod VoteByName: %v", err)
	}
	bVoteName := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m99.Identifier(),
		Address: stakeKP1.addr, ToAddress: types.AcceleratorContract, Data: voteByNameData,
	}
	signAB(bVoteName, stakeKP1)

	voteByProdData, err := accelerator.ABI().PackMethod("VoteByProdAddress", bCreateProj.Hash, accelerator.VoteYes)
	if err != nil {
		t.Fatalf("PackMethod VoteByProdAddress: %v", err)
	}
	bVoteProd := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m99.Identifier(),
		Address: prodKP1.addr, ToAddress: types.AcceleratorContract, Data: voteByProdData,
	}
	signAB(bVoteProd, prodKP1)

	bUpdate := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 2, PreviousHash: bCreateProj.Hash, MomentumAcknowledged: m99.Identifier(),
		Address: owner.addr, ToAddress: types.AcceleratorContract, Data: abi_common.PackUpdate(),
	}
	signAB(bUpdate, owner)

	m100 := h.commitCustomMomentum(1_700_005_000, 2, 1000, 1000, func(ms *chain.MomentumStore) {
		for _, b := range []*nom.AccountBlock{bVoteName, bVoteProd, bUpdate} {
			if err := ms.GetAccountStore(b.Address).SetFrontier(b); err != nil {
				t.Fatalf("SetFrontier: %v", err)
			}
			if err := ms.ApplyAccountBlockCommit(b, nil, 100); err != nil {
				t.Fatalf("ApplyAccountBlockCommit: %v", err)
			}
		}
	})
	if m100.Height != 100 {
		t.Fatalf("expected M_100 height 100, got %d", m100.Height)
	}

	// Generate ALL THREE ContractReceives (VoteByName -> VoteByProdAddress -> Update) AT M_100 (targetMA = M_100),
	// recording their exact M_100 ChangesHash and Hash, then restore AccountPool so M_105 re-generates & verifies them from scratch!
	vctx100 := verifier.NewPoolContext(h.mp, h.ap, h.params).WithMomentumStoreLoader(h.mp.GetMomentumStoreAt)
	emptyPoolSnap := h.ap.SnapshotUncommitted()

	crVoteAt100, rbV100, fErrV100 := sup.GenerateContractReceive(vctx100, types.AcceleratorContract, bVoteName.Hash, m100.Identifier(), h.mp.GetMomentumStoreAt)
	if fErrV100 != nil || rbV100 != nil || crVoteAt100 == nil || binary.BigEndian.Uint64(crVoteAt100.Block.Data) != 1 {
		t.Fatalf("GenerateContractReceive(VoteByName) at M_100: rb=%v err=%v", rbV100, fErrV100)
	}
	if err := h.ap.AddAccountBlockTransaction(crVoteAt100, true, 1000, 1000); err != nil {
		t.Fatalf("AddAccountBlockTransaction(crVoteAt100): %v", err)
	}

	crVoteProdAt100, rbVP100, fErrVP100 := sup.GenerateContractReceive(vctx100, types.AcceleratorContract, bVoteProd.Hash, m100.Identifier(), h.mp.GetMomentumStoreAt)
	if fErrVP100 != nil || rbVP100 != nil || crVoteProdAt100 == nil || binary.BigEndian.Uint64(crVoteProdAt100.Block.Data) != 1 {
		t.Fatalf("GenerateContractReceive(VoteByProdAddress) at M_100: rb=%v err=%v", rbVP100, fErrVP100)
	}
	if err := h.ap.AddAccountBlockTransaction(crVoteProdAt100, true, 1000, 1000); err != nil {
		t.Fatalf("AddAccountBlockTransaction(crVoteProdAt100): %v", err)
	}

	crUpdateAt100, rbUpd100, fErrUpd100 := sup.GenerateContractReceive(vctx100, types.AcceleratorContract, bUpdate.Hash, m100.Identifier(), h.mp.GetMomentumStoreAt)
	if fErrUpd100 != nil || rbUpd100 != nil || crUpdateAt100 == nil || binary.BigEndian.Uint64(crUpdateAt100.Block.Data) != 1 {
		t.Fatalf("GenerateContractReceive(Update) at M_100: rb=%v err=%v", rbUpd100, fErrUpd100)
	}
	h.ap.RestoreUncommitted(emptyPoolSnap)

	// Advance M_101 (empty), then M_102 where PillarOne is REVOKED and 3 new active pillars
	// are registered in PillarContract, then empty momentums M_103, M_104, M_105!
	_ = h.commitCustomMomentum(1_700_005_010, 2, 1000, 1000, nil) // M_101
	m102 := h.commitCustomMomentum(1_700_005_020, 2, 1000, 1000, func(ms *chain.MomentumStore) {
		writePillarInfo(t, ms, pillar.PillarInfo{
			Name:                  "PillarOne",
			BlockProducingAddress: prodKP1.addr,
			RewardWithdrawAddress: stakeKP1.addr,
			StakeAddress:          stakeKP1.addr,
			Amount:                common.FromUint64(1_500_000_000_000),
			RegistrationTime:      1_700_000_000,
			RevokeTime:            1_700_005_020, // REVOKED at M_102!
			PillarType:            pillar.PillarTypeNormal,
		})
		for _, pName := range []string{"PillarTwo", "PillarThree", "PillarFour"} {
			writePillarInfo(t, ms, pillar.PillarInfo{
				Name:                  pName,
				BlockProducingAddress: prodKP2.addr,
				RewardWithdrawAddress: stakeKP2.addr,
				StakeAddress:          stakeKP2.addr,
				Amount:                common.FromUint64(1_500_000_000_000),
				RegistrationTime:      1_700_005_020,
				RevokeTime:            0,
				PillarType:            pillar.PillarTypeNormal,
			})
		}
	})
	if m102.Height != 102 {
		t.Fatalf("expected M_102 height 102, got %d", m102.Height)
	}
	_ = h.commitCustomMomentum(1_700_005_030, 2, 1000, 1000, nil) // M_103
	_ = h.commitCustomMomentum(1_700_005_040, 2, 1000, 1000, nil) // M_104
	m105 := h.commitCustomMomentum(1_700_005_050, 2, 1000, 1000, nil)
	if m105.Height != 105 {
		t.Fatalf("expected M_105 height 105, got %d", m105.Height)
	}

	// At frontier M_105 (after PillarOne was revoked at M_102!), re-generating AND verifying
	// VoteByName (targetMA = M_100) MUST produce the IDENTICAL ChangesHash and Hash!
	vctx105 := verifier.NewPoolContext(h.mp, h.ap, h.params).WithMomentumStoreLoader(h.mp.GetMomentumStoreAt)
	crVoteAt105, rbV105, fErrV105 := sup.GenerateContractReceive(vctx105, types.AcceleratorContract, bVoteName.Hash, m100.Identifier(), h.mp.GetMomentumStoreAt)
	if fErrV105 != nil || rbV105 != nil || crVoteAt105 == nil {
		t.Fatalf("GenerateContractReceive(VoteByName) at M_105: rb=%v err=%v", rbV105, fErrV105)
	}
	if crVoteAt105.Block.ChangesHash != crVoteAt100.Block.ChangesHash || crVoteAt105.Block.Hash != crVoteAt100.Block.Hash {
		t.Fatalf("VoteByName drift across M_100->M_105: ch=(%s vs %s) hash=(%s vs %s)",
			crVoteAt100.Block.ChangesHash, crVoteAt105.Block.ChangesHash, crVoteAt100.Block.Hash, crVoteAt105.Block.Hash)
	}
	opts105 := DefaultApplyOptions()
	opts105.StoreLoader = h.mp.GetMomentumStoreAt
	if _, err := sup.VerifyAndApplyContractReceive(vctx105, crVoteAt100.Block, opts105); err != nil {
		t.Fatalf("VerifyAndApplyContractReceive(VoteByName, targetMA=M_100) at M_105 failed: %v", err)
	}

	// Chain uncommitted VoteByName -> VoteByProdAddress -> Update (all with targetMA = M_100)
	// at M_105! At M_100 PillarOne was active (1/1 = 100% > 33% quorum -> StatusActive!),
	// whereas at M_105 PillarOne is revoked and 3 other pillars are active (0/3 = 0% post-DP!).
	if err := h.ap.AddAccountBlockTransaction(crVoteAt105, true, 1000, 1000); err != nil {
		t.Fatalf("AddAccountBlockTransaction(crVoteAt105): %v", err)
	}
	crVoteProdAt105, rbVP, fErrVP := sup.GenerateContractReceive(vctx105, types.AcceleratorContract, bVoteProd.Hash, m100.Identifier(), h.mp.GetMomentumStoreAt)
	if fErrVP != nil || rbVP != nil || crVoteProdAt105 == nil || binary.BigEndian.Uint64(crVoteProdAt105.Block.Data) != 1 {
		t.Fatalf("VoteByProdAddress(targetMA=M_100) at M_105 failed: rb=%v err=%v", rbVP, fErrVP)
	}
	if crVoteProdAt105.Block.ChangesHash != crVoteProdAt100.Block.ChangesHash || crVoteProdAt105.Block.Hash != crVoteProdAt100.Block.Hash {
		t.Fatalf("VoteByProdAddress drift across M_100->M_105")
	}
	if _, err := sup.VerifyAndApplyContractReceive(vctx105, crVoteProdAt100.Block, opts105); err != nil {
		t.Fatalf("VerifyAndApplyContractReceive(VoteByProdAddress, targetMA=M_100) at M_105 failed: %v", err)
	}
	if err := h.ap.AddAccountBlockTransaction(crVoteProdAt105, true, 1000, 1000); err != nil {
		t.Fatalf("AddAccountBlockTransaction(crVoteProdAt105): %v", err)
	}

	crUpdateAt105, rbUpd, fErrUpd := sup.GenerateContractReceive(vctx105, types.AcceleratorContract, bUpdate.Hash, m100.Identifier(), h.mp.GetMomentumStoreAt)
	if fErrUpd != nil || rbUpd != nil || crUpdateAt105 == nil || binary.BigEndian.Uint64(crUpdateAt105.Block.Data) != 1 {
		t.Fatalf("Update(targetMA=M_100) at M_105 failed: rb=%v err=%v", rbUpd, fErrUpd)
	}
	if crUpdateAt105.Block.ChangesHash != crUpdateAt100.Block.ChangesHash || crUpdateAt105.Block.Hash != crUpdateAt100.Block.Hash {
		t.Fatalf("Update drift across M_100->M_105: ch=(%s vs %s) hash=(%s vs %s)",
			crUpdateAt100.Block.ChangesHash, crUpdateAt105.Block.ChangesHash, crUpdateAt100.Block.Hash, crUpdateAt105.Block.Hash)
	}
	if _, err := sup.VerifyAndApplyContractReceive(vctx105, crUpdateAt100.Block, opts105); err != nil {
		t.Fatalf("VerifyAndApplyContractReceive(Update, targetMA=M_100) at M_105 failed: %v", err)
	}
	// Verify Update() at targetMA=M_100 transitioned project [0x0c] to StatusActive
	// AND did NOT delete [0x86] votableHash (P5-02)!
	sawProjectActive := false
	sawVotableDelete := false
	projKey := accelerator.ProjectKey(bCreateProj.Hash)
	votableKey := abi_common.VotableHashKey(bCreateProj.Hash)
	for _, e := range crUpdateAt105.Changes.Entries() {
		if !e.Deleted && len(e.Key) == 1+len(projKey) && e.Key[0] == chain.PrefixAccountContractStorage && string(e.Key[1:]) == string(projKey[:]) {
			var decoded accelerator.Project
			if err := accelerator.ABI().UnpackVariable(&decoded, "project", e.Value); err != nil {
				t.Fatalf("unpack updated project: %v", err)
			}
			if decoded.Status == accelerator.StatusActive {
				sawProjectActive = true
			}
		}
		if e.Deleted && len(e.Key) == 1+len(votableKey) && e.Key[0] == chain.PrefixAccountContractStorage && string(e.Key[1:]) == string(votableKey[:]) {
			sawVotableDelete = true
		}
	}
	if !sawProjectActive {
		t.Fatalf("expected Accelerator.Update(targetMA=M_100) to pass quorum using M_100 PillarContract snapshot and transition project to StatusActive")
	}
	if sawVotableDelete {
		t.Fatalf("Accelerator.Update MUST NOT delete [0x86] votableHash (P5-02)")
	}
}

func TestContractReceiveInternalErrorGuardIssue239(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0xb1)

	selMomMissing := [4]byte{0xe1, 0x01, 0x02, 0x03}
	selInternalWrap := [4]byte{0xe2, 0x01, 0x02, 0x03}
	selStoreClosed := [4]byte{0xe3, 0x01, 0x02, 0x03}
	selNormalContractErr := [4]byte{0xe4, 0x01, 0x02, 0x03}

	rb := NewDefaultRegistryBuilder(h.params)
	rb.RegisterMethod(types.SentinelContract, 0, &mockMethod{
		name: "MomMissing", selector: selMomMissing,
		receive: func(ctx abi_common.VmContext, _ *nom.AccountBlock) ([]*nom.AccountBlock, error) {
			_ = ctx.SetStorage([]byte{0x55}, []byte("transient"))
			return nil, chain.ErrMomentumNotFound
		},
	})
	rb.RegisterMethod(types.SentinelContract, 0, &mockMethod{
		name: "InternalWrap", selector: selInternalWrap,
		receive: func(ctx abi_common.VmContext, _ *nom.AccountBlock) ([]*nom.AccountBlock, error) {
			_ = ctx.SetStorage([]byte{0x56}, []byte("transient"))
			return nil, vmerr.InternalError(errors.New("pebble i/o error"))
		},
	})
	rb.RegisterMethod(types.SentinelContract, 0, &mockMethod{
		name: "StoreClosed", selector: selStoreClosed,
		receive: func(_ abi_common.VmContext, _ *nom.AccountBlock) ([]*nom.AccountBlock, error) {
			return nil, storage.ErrClosed
		},
	})
	rb.RegisterMethod(types.SentinelContract, 0, &mockMethod{
		name: "NormalErr", selector: selNormalContractErr,
		receive: func(_ abi_common.VmContext, _ *nom.AccountBlock) ([]*nom.AccountBlock, error) {
			return nil, vmerr.ErrPermissionDenied
		},
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   rb.Build(),
		Params:     h.params,
		ChainCache: h.chainCache,
	})

	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.ZnnTokenStandard, common.FromUint64(10_000_000))
	})

	mkSend := func(height uint64, prev types.Hash, sel [4]byte) *nom.AccountBlock {
		b := &nom.AccountBlock{
			Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
			Height: height, PreviousHash: prev, MomentumAcknowledged: m1.Identifier(),
			Address: alice.addr, ToAddress: types.SentinelContract,
			Amount: common.FromUint64(100), TokenStandard: types.ZnnTokenStandard, Data: sel[:],
		}
		signAB(b, alice)
		return b
	}

	s1 := mkSend(1, types.ZeroHash, selMomMissing)
	s2 := mkSend(2, s1.Hash, selInternalWrap)
	s3 := mkSend(3, s2.Hash, selStoreClosed)
	s4 := mkSend(4, s3.Hash, selNormalContractErr)

	// Put s1 first at height 2.
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		if err := ms.GetAccountStore(alice.addr).SetFrontier(s1); err != nil {
			t.Fatalf("SetFrontier: %v", err)
		}
		if err := ms.ApplyAccountBlockCommit(s1, nil, 2); err != nil {
			t.Fatalf("ApplyAccountBlockCommit: %v", err)
		}
	})

	vctx := verifier.NewPoolContext(h.mp, h.ap, h.params)

	// 1. ErrMomentumNotFound during ReceiveBlock MUST NOT produce a rolled-back block:
	// GenerateContractReceive returns tx == nil, IsInternalError(fatalErr) == true;
	// VerifyAndApplyContractReceive returns AutoReceiveFailedGenerationMismatchError (IsValidationError == false)!
	txGen1, rb1, fErr1 := sup.GenerateContractReceive(vctx, types.SentinelContract, s1.Hash, m2.Identifier(), nil)
	if txGen1 != nil || !errors.Is(rb1, chain.ErrMomentumNotFound) || !vmerr.IsInternalError(fErr1) {
		t.Fatalf("ErrMomentumNotFound GenerateContractReceive: tx=%v rb=%v fatal=%v", txGen1, rb1, fErr1)
	}

	extPeerBlock := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeContractReceive,
		Height: 1, MomentumAcknowledged: m2.Identifier(),
		Address: types.SentinelContract, FromBlockHash: s1.Hash,
		Data: []byte{0, 0, 0, 0, 0, 0, 0, 1},
	}
	extPeerBlock.Hash = extPeerBlock.ComputeHash()

	_, verifyErr1 := sup.VerifyAndApplyContractReceive(vctx, extPeerBlock, DefaultApplyOptions())
	var failedGen *vmerr.AutoReceiveFailedGenerationMismatchError
	var validationMismatch *vmerr.AutoReceiveMismatchError
	if !errors.As(verifyErr1, &failedGen) || errors.As(verifyErr1, &validationMismatch) || vmerr.IsValidationError(verifyErr1) {
		t.Fatalf("ErrMomentumNotFound VerifyAndApplyContractReceive: got %v, want non-validation AutoReceiveFailedGenerationMismatchError", verifyErr1)
	}
	if !errors.Is(verifyErr1, chain.ErrMomentumNotFound) {
		t.Fatalf("expected AutoReceiveFailedGenerationMismatchError to unwrap to ErrMomentumNotFound, got %v", verifyErr1)
	}

	// 2. Test InternalError and storage.ErrClosed on pinned stores for s2, s3, and verify s4 normal contract error STILL rolls back cleanly!
	for _, tc := range []struct {
		name       string
		blk        *nom.AccountBlock
		wantFatal  bool
		wantErrSub error
	}{
		{"InternalError", s2, true, vmerr.ErrVerifierInternal},
		{"StorageClosed", s3, true, storage.ErrClosed},
		{"NormalContractErr", s4, false, vmerr.ErrPermissionDenied},
	} {
		view := h.nomStore.AcquireView()
		ov := storage.NewFlatOverlay(view, nil, nil)
		msOv := chain.NewMomentumStoreOverlay(ov, nil, nil)
		if err := msOv.GetAccountStore(alice.addr).SetFrontier(tc.blk); err != nil {
			view.Release()
			t.Fatalf("SetFrontier: %v", err)
		}
		if err := msOv.ApplyAccountBlockCommit(tc.blk, nil, 2); err != nil {
			view.Release()
			t.Fatalf("ApplyAccountBlockCommit(%s): %v", tc.name, err)
		}
		// Advance cursor past slot 0 (which was s1) to slot 1 (tc.blk)!
		if _, err := msOv.GetAccountStore(types.SentinelContract).SequencerPopFront(msOv.GetAccountMailbox(types.SentinelContract)); err != nil {
			view.Release()
			t.Fatalf("SequencerPopFront: %v", err)
		}
		tcVctx := verifier.NewStoreContext(msOv, nil, nil, h.params)
		genTx, rbErr, fErr := sup.GenerateContractReceive(tcVctx, types.SentinelContract, tc.blk.Hash, m2.Identifier(), nil)
		if tc.wantFatal {
			if genTx != nil || !vmerr.IsInternalError(fErr) || !errors.Is(fErr, tc.wantErrSub) {
				view.Release()
				t.Fatalf("%s: expected fatal InternalError(%v), got tx=%v fErr=%v", tc.name, tc.wantErrSub, genTx, fErr)
			}
			ext := extPeerBlock.Copy()
			ext.FromBlockHash = tc.blk.Hash
			ext.Hash = ext.ComputeHash()
			_, vErr := sup.VerifyAndApplyContractReceive(tcVctx, ext, DefaultApplyOptions())
			if !errors.As(vErr, &failedGen) || vmerr.IsValidationError(vErr) {
				view.Release()
				t.Fatalf("%s: expected non-validation AutoReceiveFailedGenerationMismatchError, got %v", tc.name, vErr)
			}
		} else {
			if fErr != nil || genTx == nil || binary.BigEndian.Uint64(genTx.Block.Data) != 2 || !errors.Is(rbErr, tc.wantErrSub) {
				view.Release()
				t.Fatalf("%s: expected clean rollback Data=be_u64(2), got tx=%v rbErr=%v fErr=%v", tc.name, genTx, rbErr, fErr)
			}
		}
		view.Release()
	}
}

func TestVerifyAndApplyContractReceivePreChecksCanonicalBlockAndChainedPool(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0xc1)

	var vmExecCount atomic.Int64
	selCounted := [4]byte{0xf1, 0x02, 0x03, 0x04}

	rb := NewDefaultRegistryBuilder(h.params)
	rb.RegisterMethod(types.PillarContract, 0, &mockMethod{
		name: "CountedUpdate", selector: selCounted,
		receive: func(ctx abi_common.VmContext, sb *nom.AccountBlock) ([]*nom.AccountBlock, error) {
			vmExecCount.Add(1)
			raw, err := ctx.GetStorage([]byte{0x77})
			if err != nil && !errors.Is(err, storage.ErrNotFound) {
				return nil, err
			}
			var cur uint64
			if len(raw) == 8 {
				cur = binary.BigEndian.Uint64(raw)
			}
			var buf [8]byte
			binary.BigEndian.PutUint64(buf[:], cur+1)
			if err := ctx.SetStorage([]byte{0x77}, buf[:]); err != nil {
				return nil, err
			}
			return nil, nil
		},
	})
	sup := NewSupervisor(SupervisorConfig{
		Registry:   rb.Build(),
		Params:     h.params,
		ChainCache: h.chainCache,
	})

	m1 := h.commitGenesis(nil)
	s1 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: types.PillarContract, Data: selCounted[:],
	}
	signAB(s1, alice)
	s2 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 2, PreviousHash: s1.Hash, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: types.PillarContract, Data: selCounted[:],
	}
	signAB(s2, alice)

	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		for _, b := range []*nom.AccountBlock{s1, s2} {
			if err := ms.GetAccountStore(alice.addr).SetFrontier(b); err != nil {
				t.Fatalf("SetFrontier: %v", err)
			}
			if err := ms.ApplyAccountBlockCommit(b, nil, 2); err != nil {
				t.Fatalf("ApplyAccountBlockCommit: %v", err)
			}
		}
	})

	vctx := verifier.NewPoolContext(h.mp, h.ap, h.params)
	gen1, rb1, fErr1 := sup.GenerateContractReceive(vctx, types.PillarContract, s1.Hash, m2.Identifier(), nil)
	if fErr1 != nil || rb1 != nil || gen1 == nil {
		t.Fatalf("GenerateContractReceive #1: rb=%v err=%v", rb1, fErr1)
	}

	// Reset counter to 0 and verify ALL 5 O(1) static pre-checks reject forged ContractReceives
	// BEFORE GenerateEmbeddedReceive is ever invoked (vmExecCount MUST remain 0)!
	vmExecCount.Store(0)

	zeroHashBlk := gen1.Block.Copy()
	zeroHashBlk.Hash = types.ZeroHash
	if _, err := sup.VerifyAndApplyContractReceive(vctx, zeroHashBlk, DefaultApplyOptions()); !errors.Is(err, vmerr.ErrABHashMissing) {
		t.Fatalf("ZeroHash pre-check: got %v, want ErrABHashMissing", err)
	}

	badHashBlk := gen1.Block.Copy()
	badHashBlk.Hash[31] ^= 0x01
	if _, err := sup.VerifyAndApplyContractReceive(vctx, badHashBlk, DefaultApplyOptions()); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("InvalidHash pre-check: got %v, want ErrABHashInvalid", err)
	}

	pubBlk := gen1.Block.Copy()
	pubBlk.PublicKey = []byte{0x01}
	if _, err := sup.VerifyAndApplyContractReceive(vctx, pubBlk, DefaultApplyOptions()); !errors.Is(err, vmerr.ErrABPublicKeyMustBeZero) {
		t.Fatalf("NonZeroPublicKey pre-check: got %v, want ErrABPublicKeyMustBeZero", err)
	}

	sigBlk := gen1.Block.Copy()
	sigBlk.Signature = []byte{0x02}
	if _, err := sup.VerifyAndApplyContractReceive(vctx, sigBlk, DefaultApplyOptions()); !errors.Is(err, vmerr.ErrABSignatureMustBeZero) {
		t.Fatalf("NonZeroSignature pre-check: got %v, want ErrABSignatureMustBeZero", err)
	}

	basePlasmaBlk := gen1.Block.Copy()
	basePlasmaBlk.BasePlasma = 21_000
	if _, err := sup.VerifyAndApplyContractReceive(vctx, basePlasmaBlk, DefaultApplyOptions()); !errors.Is(err, vmerr.ErrABPlasmaMustBeZero) {
		t.Fatalf("BasePlasma!=0 pre-check: got %v, want ErrABPlasmaMustBeZero", err)
	}

	totalPlasmaBlk := gen1.Block.Copy()
	totalPlasmaBlk.TotalPlasma = 21_000
	if _, err := sup.VerifyAndApplyContractReceive(vctx, totalPlasmaBlk, DefaultApplyOptions()); !errors.Is(err, vmerr.ErrABPlasmaMustBeZero) {
		t.Fatalf("TotalPlasma!=0 pre-check: got %v, want ErrABPlasmaMustBeZero", err)
	}

	if gotExecs := vmExecCount.Load(); gotExecs != 0 {
		t.Fatalf("forged ContractReceive pre-checks MUST NOT execute VM: got %d VM executions, want 0", gotExecs)
	}

	// Pre-14,567,887 (ContractReceiveRules == false): non-zero plasma is permitted and preserved in tx.Block.
	preGateOpts := DefaultApplyOptions()
	preGateOpts.ContractReceiveRules = false
	preTx, err := sup.VerifyAndApplyContractReceive(vctx, basePlasmaBlk, preGateOpts)
	if err != nil || preTx.Block.BasePlasma != 21_000 {
		t.Fatalf("ContractReceiveRules=false should accept & preserve BasePlasma=21000, got tx=%+v err=%v", preTx, err)
	}

	// Post-14,567,887 (ContractReceiveRules == true): tx.Block is canonical generated.Block.Copy() with zeroed plasma!
	postTx, err := sup.VerifyAndApplyContractReceive(vctx, gen1.Block, DefaultApplyOptions())
	if err != nil {
		t.Fatalf("valid VerifyAndApplyContractReceive: %v", err)
	}
	if postTx.Block.BasePlasma != 0 || postTx.Block.TotalPlasma != 0 || !postTx.Block.EqualBytes(gen1.Block) {
		t.Fatalf("ContractReceiveRules=true must return canonical generated.Block.Copy()")
	}

	// Chained uncommitted GenerateContractReceive via vctx.AccountPool():
	// Insert postTx into AccountPool WITHOUT committing a momentum, then generate s2!
	if err := h.ap.AddAccountBlockTransaction(postTx, false, 1, 1); err != nil {
		t.Fatalf("AddAccountBlockTransaction #1: %v", err)
	}
	gen2, rb2, fErr2 := sup.GenerateContractReceive(vctx, types.PillarContract, s2.Hash, m2.Identifier(), nil)
	if fErr2 != nil || rb2 != nil || gen2 == nil {
		t.Fatalf("chained uncommitted GenerateContractReceive #2: rb=%v err=%v", rb2, fErr2)
	}
	if gen2.Block.Height != postTx.Block.Height+1 || gen2.Block.PreviousHash != postTx.Block.Hash {
		t.Fatalf("chained GenerateContractReceive #2 height/prev = (%d, %s), want (%d, %s)",
			gen2.Block.Height, gen2.Block.PreviousHash, postTx.Block.Height+1, postTx.Block.Hash)
	}
	if _, err := sup.VerifyAndApplyContractReceive(vctx, gen2.Block, DefaultApplyOptions()); err != nil {
		t.Fatalf("VerifyAndApplyContractReceive on chained uncommitted #2 failed: %v", err)
	}
}

func TestExternalUserBlockChangesHashAndStandaloneContractSend(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0xc1)
	bob := newKP(0xc2)

	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.ZnnTokenStandard, common.FromUint64(500_000_000))
		seedBalance(t, ms, alice.addr, types.QsrTokenStandard, common.FromUint64(5_000_000_000))
		aliceFusedKey := plasma.FusedAmountKey(alice.addr)
		aliceFused := common.FromUint64(10_000_000_000).ToBytes32()
		if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(aliceFusedKey[:], aliceFused[:]); err != nil {
			t.Fatalf("seed alice fused: %v", err)
		}
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewDefaultRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)

	// 1. External user block MUST preserve authored ChangesHash (ZeroHash),
	//    while local authoring (!External) populates ChangesHash = PatchHash(Changes).
	userSend := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: bob.addr,
		Amount: common.FromUint64(1_000), TokenStandard: types.ZnnTokenStandard,
		FusedPlasma: 21_000,
	}
	signAB(userSend, alice)

	ms1, rel1 := h.mp.GetFrontierMomentumStore()
	vctx1 := verifier.NewStoreContext(ms1, h.mp, h.ap, h.params)

	extOpts := DefaultApplyOptions()
	extOpts.External = true
	extTx, err := sup.ApplyBlock(vctx1, userSend, extOpts)
	if err != nil {
		rel1()
		t.Fatalf("ApplyBlock(External=true): %v", err)
	}
	if extTx.Block.ChangesHash != types.ZeroHash {
		rel1()
		t.Fatalf("External=true mutated authored ChangesHash: got %s, want ZeroHash", extTx.Block.ChangesHash)
	}
	if extTx.Changes == nil || extTx.Changes.Len() == 0 {
		rel1()
		t.Fatalf("External=true must still return non-empty VM Changes patch")
	}

	locOpts := DefaultApplyOptions()
	locOpts.External = false
	locTx, err := sup.ApplyBlock(vctx1, userSend, locOpts)
	if err != nil {
		rel1()
		t.Fatalf("ApplyBlock(External=false): %v", err)
	}
	if locTx.Block.ChangesHash != locTx.Changes.PatchHash() || locTx.Block.ChangesHash == types.ZeroHash {
		rel1()
		t.Fatalf("External=false should compute ChangesHash = PatchHash(Changes), got %s", locTx.Block.ChangesHash)
	}

	// 2. Standalone BlockTypeContractSend alongside its parent ContractReceive
	//    (canonical Alphanet DetailedMomentum format, e.g. height 19,397):
	//    Alice sends Token.IssueToken -> ContractReceive emits a ContractSend descendant!
	issueData, err := token.ABI().PackMethod(
		"IssueToken",
		"StandaloneTest", "STST", "standalone.zenon.network",
		common.FromUint64(1_000_000), common.FromUint64(10_000_000),
		uint8(8), true, true, true,
	)
	if err != nil {
		rel1()
		t.Fatalf("PackMethod IssueToken: %v", err)
	}
	bIssue := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: types.TokenContract,
		Amount: common.FromUint64(100_000_000), TokenStandard: types.ZnnTokenStandard,
		Data: issueData, FusedPlasma: 73_500,
	}
	signAB(bIssue, alice)

	m2Blocks := []*nom.AccountBlock{bIssue}
	m2Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m1.Hash, Height: 2, TimestampUnix: 1_700_000_010,
		Content: nom.NewMomentumContent(m2Blocks),
	}
	m2Tx, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{Momentum: m2Cand, AccountBlocks: m2Blocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_015, BuildChangesHash: true,
	})
	rel1()
	if err != nil {
		t.Fatalf("ApplyMomentum m2: %v", err)
	}
	signMom(m2Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m2Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m2: %v", err)
	}

	// Generate TokenContract ContractReceive with its ContractSend descendant.
	ms2, rel2 := h.mp.GetFrontierMomentumStore()
	defer rel2()
	vctx2 := verifier.NewStoreContext(ms2, h.mp, h.ap, h.params)
	crTx, rbErr, fErr := sup.GenerateContractReceive(vctx2, types.TokenContract, bIssue.Hash, m2Tx.Detailed.Momentum.Identifier(), nil)
	if fErr != nil || rbErr != nil || crTx == nil || len(crTx.Block.DescendantBlocks) != 1 {
		t.Fatalf("GenerateContractReceive(IssueToken): tx=%v rb=%v err=%v", crTx, rbErr, fErr)
	}
	descSend := crTx.Block.DescendantBlocks[0].Copy()
	if descSend.BlockType != nom.BlockTypeContractSend {
		t.Fatalf("expected BlockTypeContractSend descendant, got %d", descSend.BlockType)
	}

	// Build DetailedMomentum containing BOTH standalone ContractSend AND parent ContractReceive.
	m3Blocks := sortAccountBlocks([]*nom.AccountBlock{descSend, crTx.Block})
	m3Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m2Tx.Detailed.Momentum.Hash, Height: 3, TimestampUnix: 1_700_000_020,
		Content: nom.NewMomentumContent(m3Blocks),
	}
	m3Tx, err := mvm.ApplyMomentum(ms2, &nom.DetailedMomentum{Momentum: m3Cand, AccountBlocks: m3Blocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_025, BuildChangesHash: true,
	})
	if err != nil {
		t.Fatalf("ApplyMomentum m3 with standalone ContractSend + parent ContractReceive failed: %v", err)
	}
	signMom(m3Tx.Detailed.Momentum, h.producer)
	// Full verification pass (BuildChangesHash=false) MUST succeed cleanly!
	if _, err := mvm.ApplyMomentum(ms2, m3Tx.Detailed, ApplyMomentumOptions{
		NowUnix: 1_700_000_025, SealVerifier: testSealVerifier{err: nil},
	}); err != nil {
		t.Fatalf("ApplyMomentum m3 verify with standalone ContractSend failed: %v", err)
	}

	// 3. Orphan standalone BlockTypeContractSend (without its parent ContractReceive) MUST be rejected!
	orphanBlocks := []*nom.AccountBlock{descSend}
	orphanCand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m2Tx.Detailed.Momentum.Hash, Height: 3, TimestampUnix: 1_700_000_020,
		Content: nom.NewMomentumContent(orphanBlocks),
	}
	if _, err := mvm.ApplyMomentum(ms2, &nom.DetailedMomentum{Momentum: orphanCand, AccountBlocks: orphanBlocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_025, BuildChangesHash: true,
	}); !errors.Is(err, vmerr.ErrABTypeInvalidExternal) {
		t.Fatalf("orphan standalone ContractSend must fail with ErrABTypeInvalidExternal, got %v", err)
	}

	// 4. User block mislabeled as BlockTypeContractSend (retaining original Hash) MUST fail with ErrABHashInvalid!
	mislabeled := userSend.Copy()
	mislabeled.Height = 2
	mislabeled.PreviousHash = bIssue.Hash
	signAB(mislabeled, alice)
	mislabeled.BlockType = nom.BlockTypeContractSend // keeps original hash -> body commitment mismatch!
	misBlocks := []*nom.AccountBlock{mislabeled}
	misCand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m2Tx.Detailed.Momentum.Hash, Height: 3, TimestampUnix: 1_700_000_020,
		Content: nom.NewMomentumContent(misBlocks),
	}
	if _, err := mvm.ApplyMomentum(ms2, &nom.DetailedMomentum{Momentum: misCand, AccountBlocks: misBlocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_025, BuildChangesHash: true,
	}); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("mislabeled ContractSend must fail with ErrABHashInvalid, got %v", err)
	}
}
