package bridge

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// Minimal In-Memory VmContext Harness for BridgeContract Tests
// -----------------------------------------------------------------------------

type testVmCtx struct {
	as       *chain.AccountStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
}

func newTestVmCtx(height, ts uint64, params *common.ProtocolParams) *testVmCtx {
	if params == nil {
		params = common.AlphanetParams().WithGenesis(1_700_000_000, types.DefaultSporkAddress)
	}
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &testVmCtx{
		as:       chain.NewAccountStoreOverlay(types.BridgeContract, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: ts},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *testVmCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *testVmCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *testVmCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *testVmCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *testVmCtx) Params() *common.ProtocolParams                { return c.params }
func (c *testVmCtx) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (c *testVmCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *testVmCtx) SporkMask() uint8                              { return 0 }
func (c *testVmCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *testVmCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *testVmCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *testVmCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *testVmCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *testVmCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *testVmCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *testVmCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.BridgeContract, to, zts, amount, data)
}

func makeAddr(n uint64) types.Address {
	var a types.Address
	a[0] = 0x00
	binary.BigEndian.PutUint64(a[12:20], n)
	return a
}

func makeHash(n uint64) types.Hash {
	var h types.Hash
	h[0] = 0xab
	binary.BigEndian.PutUint64(h[24:32], n)
	return h
}

func makeZTS(n byte) types.ZenonTokenStandard {
	var z types.ZenonTokenStandard
	z[0] = 0x01
	z[9] = n
	return z
}

func makeTSSKey(t *testing.T, privByte byte) (priv [32]byte, pub33 [33]byte, pubB64 string) {
	t.Helper()
	priv[31] = privByte
	pub33, err := crypto.ScalarBaseMultCompressed(priv)
	if err != nil {
		t.Fatalf("ScalarBaseMultCompressed: %v", err)
	}
	return priv, pub33, base64.StdEncoding.EncodeToString(pub33[:])
}

func signTSS(t *testing.T, priv [32]byte, hash types.Hash) string {
	t.Helper()
	sig, err := crypto.SignRecoverable(hash[:], priv[:])
	if err != nil {
		t.Fatalf("SignRecoverable: %v", err)
	}
	return base64.StdEncoding.EncodeToString(sig[:])
}

func execMethod(t *testing.T, c *Contract, ctx *testVmCtx, sel [4]byte, blk *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	t.Helper()
	m, ok := c.GetMethod(sel)
	if !ok {
		t.Fatalf("selector %x not registered", sel)
	}
	return m.ReceiveBlock(ctx, blk)
}

// bootstrapBridge configures guardians, orchestrator info, and TSS pubkey on ctx
// at a height well past UnhaltDurationInMomentums so CanPerformAction passes.
func bootstrapBridge(t *testing.T, c *Contract, ctx *testVmCtx, tssPrivByte byte) (admin types.Address, guardians []types.Address, tssPriv [32]byte, tssPub33 [33]byte) {
	t.Helper()
	admin = types.InitialBridgeAdministrator
	guardians = []types.Address{makeAddr(50), makeAddr(10), makeAddr(40), makeAddr(20), makeAddr(30)}
	var pubB64 string
	tssPriv, tssPub33, pubB64 = makeTSSKey(t, tssPrivByte)

	// Configure short delays via SecurityInfo? Test TimeChallenge directly with default delays!
	// Advance frontier heights past AdministratorDelay (17280) and SoftDelay (8640).
	ctx.frontier.Height = 10_000

	// 1. NominateGuardians (2-step TimeChallenge)
	nomData, err := ABI().PackMethod("NominateGuardians", guardians)
	if err != nil {
		t.Fatalf("pack NominateGuardians: %v", err)
	}
	if _, err := execMethod(t, c, ctx, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nomData}); err != nil {
		t.Fatalf("NominateGuardians start: %v", err)
	}
	// Exact boundary start + delay == frontier MUST fail strict '<' check!
	ctx.frontier.Height = 10_000 + abi_common.DefaultAdministratorDelay
	if _, err := execMethod(t, c, ctx, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nomData}); !errors.Is(err, vmerr.ErrTimeChallengeNotDue) {
		t.Fatalf("NominateGuardians at exact delay boundary err = %v, want ErrTimeChallengeNotDue", err)
	}
	ctx.frontier.Height = 10_000 + abi_common.DefaultAdministratorDelay + 1
	if _, err := execMethod(t, c, ctx, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nomData}); err != nil {
		t.Fatalf("NominateGuardians finalize: %v", err)
	}

	// 2. SetOrchestratorInfo
	orchData, err := ABI().PackMethod("SetOrchestratorInfo", uint64(360), uint32(15), uint32(3), uint32(10))
	if err != nil {
		t.Fatalf("pack SetOrchestratorInfo: %v", err)
	}
	if _, err := execMethod(t, c, ctx, SelectorSetOrchestratorInfo, &nom.AccountBlock{Address: admin, Data: orchData}); err != nil {
		t.Fatalf("SetOrchestratorInfo: %v", err)
	}

	// 3. ChangeTssECDSAPubKey via admin (2-step SoftDelay TimeChallenge)
	tssData, err := ABI().PackMethod("ChangeTssECDSAPubKey", pubB64, "", "")
	if err != nil {
		t.Fatalf("pack ChangeTssECDSAPubKey: %v", err)
	}
	startH := ctx.frontier.Height
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: admin, Data: tssData}); err != nil {
		t.Fatalf("ChangeTss start: %v", err)
	}
	ctx.frontier.Height = startH + abi_common.DefaultSoftDelay + 1
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: admin, Data: tssData}); err != nil {
		t.Fatalf("ChangeTss finalize: %v", err)
	}

	return admin, guardians, tssPriv, tssPub33
}

// -----------------------------------------------------------------------------
// 1. All 20 Active Selectors Verified Against SHA3-256 & SetRedeemDelay Unwired
// -----------------------------------------------------------------------------

func TestBridgeSelectorsAndUnwiredSetRedeemDelay(t *testing.T) {
	c := NewContract(nil)
	cases := []struct {
		sig string
		sel [4]byte
	}{
		{"WrapToken(uint32,uint32,string)", SelectorWrapToken},
		{"UpdateWrapRequest(hash,string)", SelectorUpdateWrapRequest},
		{"SetNetwork(uint32,uint32,string,string,string)", SelectorSetNetwork},
		{"RemoveNetwork(uint32,uint32)", SelectorRemoveNetwork},
		{"SetTokenPair(uint32,uint32,tokenStandard,string,bool,bool,bool,uint256,uint32,uint32,string)", SelectorSetTokenPair},
		{"SetNetworkMetadata(uint32,uint32,string)", SelectorSetNetworkMetadata},
		{"RemoveTokenPair(uint32,uint32,tokenStandard,string)", SelectorRemoveTokenPair},
		{"Halt(string)", SelectorHalt},
		{"Unhalt()", SelectorUnhalt},
		{"Emergency()", SelectorEmergency},
		{"ChangeTssECDSAPubKey(string,string,string)", SelectorChangeTssECDSAPubKey},
		{"ChangeAdministrator(address)", SelectorChangeAdministrator},
		{"ProposeAdministrator(address)", SelectorProposeAdministrator},
		{"SetAllowKeyGen(bool)", SelectorSetAllowKeyGen},
		{"SetBridgeMetadata(string)", SelectorSetBridgeMetadata},
		{"UnwrapToken(uint32,uint32,hash,uint32,address,string,uint256,string)", SelectorUnwrapToken},
		{"RevokeUnwrapRequest(hash,uint32)", SelectorRevokeUnwrapRequest},
		{"Redeem(hash,uint32)", SelectorRedeem},
		{"NominateGuardians(address[])", SelectorNominateGuardians},
		{"SetOrchestratorInfo(uint64,uint32,uint32,uint32)", SelectorSetOrchestratorInfo},
	}

	if len(c.methods) != 20 {
		t.Fatalf("BridgeContract registered %d methods, want 20", len(c.methods))
	}
	for _, tc := range cases {
		h := crypto.SHA3256([]byte(tc.sig))
		var got [4]byte
		copy(got[:], h[:4])
		if got != tc.sel {
			t.Fatalf("selector(%s) = %x, want %x", tc.sig, got, tc.sel)
		}
		if _, ok := c.GetMethod(tc.sel); !ok {
			t.Fatalf("selector %x (%s) missing from BridgeContract", tc.sel, tc.sig)
		}
	}

	// SetRedeemDelay(uint64) 0xfd2411ec MUST be unwired!
	unwiredHash := crypto.SHA3256([]byte("SetRedeemDelay(uint64)"))
	if !bytes.Equal(unwiredHash[:4], SelectorSetRedeemDelay[:]) {
		t.Fatalf("SetRedeemDelay hash mismatch: %x vs %x", unwiredHash[:4], SelectorSetRedeemDelay)
	}
	if _, ok := c.GetMethod(SelectorSetRedeemDelay); ok {
		t.Fatalf("SetRedeemDelay (0xfd2411ec) must NOT be wired on BridgeContract")
	}
}

// -----------------------------------------------------------------------------
// 2. CanPerformAction Exact 4-Step Order & Halt/Unhalt Cooldown
// -----------------------------------------------------------------------------

func TestBridgeCanPerformActionOrderAndCooldown(t *testing.T) {
	c := NewContract(nil)
	ctx := newTestVmCtx(5000, 1_700_050_000, nil)
	admin := types.InitialBridgeAdministrator

	// Step 1: TSS uninitialized -> ErrBridgeNotInitialized
	if _, err := CanPerformAction(ctx); !errors.Is(err, vmerr.ErrBridgeNotInitialized) {
		t.Fatalf("step 1 err = %v, want ErrBridgeNotInitialized", err)
	}

	// Seed TSS pubkey, leave guardians empty -> Step 2 ErrSecurityNotInitialized
	_, _, pubB64 := makeTSSKey(t, 7)
	bi, _ := GetBridgeInfo(ctx)
	bi.CompressedTssECDSAPubKey = pubB64
	_ = SaveBridgeInfo(ctx, bi)
	if _, err := CanPerformAction(ctx); !errors.Is(err, vmerr.ErrSecurityNotInitialized) {
		t.Fatalf("step 2 err = %v, want ErrSecurityNotInitialized", err)
	}

	// Seed 5 guardians, halt bridge -> Step 3 ErrBridgeHalted
	si := abi_common.DefaultSecurityInfo(ctx.Params())
	si.Guardians = []types.Address{makeAddr(1), makeAddr(2), makeAddr(3), makeAddr(4), makeAddr(5)}
	si.GuardiansVotes = make([]types.Address, 5)
	_ = abi_common.SaveSecurityInfo(ctx, si)
	bi.Halted = true
	_ = SaveBridgeInfo(ctx, bi)
	if _, err := CanPerformAction(ctx); !errors.Is(err, vmerr.ErrBridgeHalted) {
		t.Fatalf("step 3 (halted) err = %v, want ErrBridgeHalted", err)
	}

	// Unhalt at height 5000 -> cooldown requires 5000 + 2160 < frontier (i.e. >= 7161!)
	unhaltData := SelectorUnhalt[:]
	if _, err := execMethod(t, c, ctx, SelectorUnhalt, &nom.AccountBlock{Address: admin, Data: unhaltData}); err != nil {
		t.Fatalf("Unhalt: %v", err)
	}
	ctx.frontier.Height = 5000 + 2160 // exact boundary -> still halted!
	if _, err := CanPerformAction(ctx); !errors.Is(err, vmerr.ErrBridgeHalted) {
		t.Fatalf("step 3 (cooldown boundary) err = %v, want ErrBridgeHalted", err)
	}

	// Height 7161 clears cooldown -> Step 4 ErrOrchestratorNotInitialized
	ctx.frontier.Height = 5000 + 2160 + 1
	if _, err := CanPerformAction(ctx); !errors.Is(err, vmerr.ErrOrchestratorNotInitialized) {
		t.Fatalf("step 4 err = %v, want ErrOrchestratorNotInitialized", err)
	}

	// Set orchestrator info -> passes!
	_ = SaveOrchestratorInfo(ctx, &OrchestratorInfo{WindowSize: 10, KeyGenThreshold: 5, ConfirmationsToFinality: 3, EstimatedMomentumTime: 10})
	if _, err := CanPerformAction(ctx); err != nil {
		t.Fatalf("CanPerformAction after full init: %v", err)
	}
}

// -----------------------------------------------------------------------------
// 3. WrapToken (Complemented 0x01 Key Order, Fee, Owned Burn vs Unowned Lock)
//    & UpdateWrapRequest (EVM Class 2 Keccak Personal-Sign + ErrTokenInvalidAmount)
// -----------------------------------------------------------------------------

func TestBridgeWrapAndUpdateWrapRequestEVMClass2(t *testing.T) {
	c := NewContract(nil)
	ctx := newTestVmCtx(10_000, 1_700_100_000, nil)
	ctx.sporks[types.DynamicPlasmaSpork] = true
	admin, _, tssPriv, _ := bootstrapBridge(t, c, ctx, 11)

	netContract := "0x1111111111111111111111111111111111111111"
	tokOwnedAddr := "0xAaBbCcDdEeFf0011223344556677889900AaBbCc"
	tokUnownedAddr := "0x2222222222222222222222222222222222222222"
	ownedZTS := makeZTS(0x77)

	// SetNetwork (class 2 = EVM, chainId = 1)
	snData, _ := ABI().PackMethod("SetNetwork", NetworkClassEVM, uint32(1), "Ethereum", netContract, `{"chain":"eth"}`)
	if _, err := execMethod(t, c, ctx, SelectorSetNetwork, &nom.AccountBlock{Address: admin, Data: snData}); err != nil {
		t.Fatalf("SetNetwork: %v", err)
	}

	// SetTokenPair rejects Owned ZNN / QSR
	badOwnedZnn, _ := ABI().PackMethod("SetTokenPair", NetworkClassEVM, uint32(1), types.ZnnTokenStandard, tokUnownedAddr, true, true, true, common.FromUint64(100), uint32(100), uint32(5), `{}`)
	if _, err := execMethod(t, c, ctx, SelectorSetTokenPair, &nom.AccountBlock{Address: admin, Data: badOwnedZnn}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("SetTokenPair(owned ZNN) err = %v, want ErrForbiddenParam", err)
	}

	// Helper to run 2-step SetTokenPair
	addPair := func(zts types.ZenonTokenStandard, addr string, owned bool, minAmt uint64, feePct, delay uint32) {
		t.Helper()
		tpData, err := ABI().PackMethod("SetTokenPair", NetworkClassEVM, uint32(1), zts, addr, true, true, owned, common.FromUint64(minAmt), feePct, delay, `{}`)
		if err != nil {
			t.Fatalf("pack SetTokenPair: %v", err)
		}
		if _, err := execMethod(t, c, ctx, SelectorSetTokenPair, &nom.AccountBlock{Address: admin, Data: tpData}); err != nil {
			t.Fatalf("SetTokenPair start: %v", err)
		}
		ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
		if _, err := execMethod(t, c, ctx, SelectorSetTokenPair, &nom.AccountBlock{Address: admin, Data: tpData}); err != nil {
			t.Fatalf("SetTokenPair finalize: %v", err)
		}
	}

	// Pair 1: Owned custom ZTS (fee 250 bps = 2.5%, min 1000)
	addPair(ownedZTS, tokOwnedAddr, true, 1000, 250, 5)
	// Pair 2: Unowned ZNN (fee 100 bps = 1%, min 1000)
	addPair(types.ZnnTokenStandard, tokUnownedAddr, false, 1000, 100, 5)

	// Verify bridging two distinct pairs is forbidden!
	bridgeTwoData, _ := ABI().PackMethod("SetTokenPair", NetworkClassEVM, uint32(1), ownedZTS, tokUnownedAddr, true, true, true, common.FromUint64(1000), uint32(100), uint32(5), `{}`)
	if _, err := execMethod(t, c, ctx, SelectorSetTokenPair, &nom.AccountBlock{Address: admin, Data: bridgeTwoData}); err != nil {
		t.Fatalf("bridgeTwo start: %v", err)
	}
	ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
	if _, err := execMethod(t, c, ctx, SelectorSetTokenPair, &nom.AccountBlock{Address: admin, Data: bridgeTwoData}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("SetTokenPair bridging two distinct pairs err = %v, want ErrForbiddenParam", err)
	}

	// Wrap #1 (earlier height): Owned ZTS -> emits Token.Burn for Amount - Fee!
	h1 := ctx.frontier.Height
	id1 := makeHash(1)
	wrapData, _ := ABI().PackMethod("WrapToken", NetworkClassEVM, uint32(1), "0xAbCdEf0123456789AbCdEf0123456789AbCdEf01")
	emitted1, err := execMethod(t, c, ctx, SelectorWrapToken, &nom.AccountBlock{
		Hash:          id1,
		Address:       makeAddr(500),
		TokenStandard: ownedZTS,
		Amount:        common.FromUint64(10_000),
		Data:          wrapData,
	})
	if err != nil {
		t.Fatalf("WrapToken(owned): %v", err)
	}
	if len(emitted1) != 1 || emitted1[0].ToAddress != types.TokenContract ||
		emitted1[0].TokenStandard != ownedZTS || emitted1[0].Amount != common.FromUint64(9_750) ||
		!bytes.Equal(emitted1[0].Data, abi_common.PackTokenBurn()) {
		t.Fatalf("WrapToken(owned) emitted unexpected burn block: %+v", emitted1)
	}
	fpOwned, _ := GetFeeTokenPair(ctx, ownedZTS)
	if fpOwned.AccumulatedFee != common.FromUint64(250) {
		t.Fatalf("accumulated fee = %s, want 250", fpOwned.AccumulatedFee)
	}

	// Wrap #2 (later height): Unowned ZNN -> locks full amount (0 descendants)!
	ctx.frontier.Height = h1 + 50
	id2 := makeHash(2)
	emitted2, err := execMethod(t, c, ctx, SelectorWrapToken, &nom.AccountBlock{
		Hash:          id2,
		Address:       makeAddr(501),
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.FromUint64(20_000),
		Data:          wrapData,
	})
	if err != nil {
		t.Fatalf("WrapToken(unowned): %v", err)
	}
	if len(emitted2) != 0 {
		t.Fatalf("WrapToken(unowned) emitted %d blocks, want 0", len(emitted2))
	}

	// Verify complemented 52B 0x01 key sort order: id2 (newer height) comes BEFORE id1!
	k1 := WrapRequestKey(h1, id1)
	if len(k1) != 52 {
		t.Fatalf("WrapRequestKey len = %d, want 52", len(k1))
	}
	reqs, err := ListWrapTokenRequests(ctx)
	if err != nil || len(reqs) != 2 || reqs[0].Id != id2 || reqs[1].Id != id1 {
		t.Fatalf("ListWrapTokenRequests newest-first order failed: %+v (err=%v)", reqs, err)
	}
	if reqs[1].ToAddress != "0xabcdef0123456789abcdef0123456789abcdef01" {
		t.Fatalf("ToAddress not lowercased: %q", reqs[1].ToAddress)
	}

	// UpdateWrapRequest: non-zero amount MUST return ErrTokenInvalidAmount!
	net, _ := GetNetworkInfo(ctx, NetworkClassEVM, 1)
	msgHash, err := WrapMessageHash(net, reqs[1])
	if err != nil {
		t.Fatalf("WrapMessageHash: %v", err)
	}
	sig := signTSS(t, tssPriv, msgHash)
	updData, _ := ABI().PackMethod("UpdateWrapRequest", id1, sig)
	if _, err := execMethod(t, c, ctx, SelectorUpdateWrapRequest, &nom.AccountBlock{
		Address: makeAddr(600),
		Amount:  common.FromUint64(1),
		Data:    updData,
	}); !errors.Is(err, vmerr.ErrTokenInvalidAmount) {
		t.Fatalf("UpdateWrapRequest(amount!=0) err = %v, want ErrTokenInvalidAmount", err)
	}

	// Valid EVM Class-2 TSS signature succeeds!
	if _, err := execMethod(t, c, ctx, SelectorUpdateWrapRequest, &nom.AccountBlock{
		Address: makeAddr(600),
		Data:    updData,
	}); err != nil {
		t.Fatalf("UpdateWrapRequest(valid EVM class-2 sig): %v", err)
	}
	gotReq, _ := GetWrapTokenRequestById(ctx, id1)
	if gotReq.Signature != sig {
		t.Fatalf("wrap signature not persisted")
	}

	// RemoveTokenPair matches TokenAddress CASE-SENSITIVELY against stored lowercased hex!
	rmMixed, _ := ABI().PackMethod("RemoveTokenPair", NetworkClassEVM, uint32(1), ownedZTS, tokOwnedAddr)
	if _, err := execMethod(t, c, ctx, SelectorRemoveTokenPair, &nom.AccountBlock{Address: admin, Data: rmMixed}); !errors.Is(err, vmerr.ErrTokenNotFound) {
		t.Fatalf("RemoveTokenPair(mixed-case) err = %v, want ErrTokenNotFound", err)
	}
	rmLower, _ := ABI().PackMethod("RemoveTokenPair", NetworkClassEVM, uint32(1), ownedZTS, strings.ToLower(tokOwnedAddr))
	if _, err := execMethod(t, c, ctx, SelectorRemoveTokenPair, &nom.AccountBlock{Address: admin, Data: rmLower}); err != nil {
		t.Fatalf("RemoveTokenPair(exact lowercase): %v", err)
	}

	// SetNetwork resets TokenPairs = []!
	if _, err := execMethod(t, c, ctx, SelectorSetNetwork, &nom.AccountBlock{Address: admin, Data: snData}); err != nil {
		t.Fatalf("SetNetwork reset: %v", err)
	}
	netAfter, _ := GetNetworkInfo(ctx, NetworkClassEVM, 1)
	if len(netAfter.TokenPairs) != 0 {
		t.Fatalf("SetNetwork did not reset TokenPairs: len=%d", len(netAfter.TokenPairs))
	}
}

// -----------------------------------------------------------------------------
// 4. UnwrapToken, RevokeUnwrapRequest (Loads [0x02] Before Admin Check!), & Redeem
// -----------------------------------------------------------------------------

func TestBridgeUnwrapRevokeAndRedeem(t *testing.T) {
	c := NewContract(nil)
	ctx := newTestVmCtx(10_000, 1_700_100_000, nil)
	ctx.sporks[types.DynamicPlasmaSpork] = true
	admin, _, tssPriv, _ := bootstrapBridge(t, c, ctx, 23)

	ownedZTS := makeZTS(0x88)
	ownedHex := "0x3333333333333333333333333333333333333333"
	unownedHex := "0x4444444444444444444444444444444444444444"

	snData, _ := ABI().PackMethod("SetNetwork", NetworkClassEVM, uint32(1), "Ethereum", "0x1111111111111111111111111111111111111111", `{}`)
	if _, err := execMethod(t, c, ctx, SelectorSetNetwork, &nom.AccountBlock{Address: admin, Data: snData}); err != nil {
		t.Fatalf("SetNetwork: %v", err)
	}
	addPair := func(zts types.ZenonTokenStandard, addr string, owned bool, delay uint32) {
		tpData, _ := ABI().PackMethod("SetTokenPair", NetworkClassEVM, uint32(1), zts, addr, true, true, owned, common.FromUint64(100), uint32(0), delay, `{}`)
		_, _ = execMethod(t, c, ctx, SelectorSetTokenPair, &nom.AccountBlock{Address: admin, Data: tpData})
		ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
		if _, err := execMethod(t, c, ctx, SelectorSetTokenPair, &nom.AccountBlock{Address: admin, Data: tpData}); err != nil {
			t.Fatalf("SetTokenPair: %v", err)
		}
	}
	addPair(ownedZTS, ownedHex, true, 10)
	addPair(types.ZnnTokenStandard, unownedHex, false, 10)

	// RevokeUnwrapRequest MUST load [0x02] (ErrDataNonExistent) BEFORE admin check!
	nonAdmin := makeAddr(999)
	revMissing, _ := ABI().PackMethod("RevokeUnwrapRequest", makeHash(99), uint32(0))
	if _, err := execMethod(t, c, ctx, SelectorRevokeUnwrapRequest, &nom.AccountBlock{Address: nonAdmin, Data: revMissing}); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("RevokeUnwrapRequest(missing, non-admin) err = %v, want ErrDataNonExistent", err)
	}

	// Unwrap #1 (owned -> Redeem mints!)
	tx1 := makeHash(101)
	recv1 := makeAddr(701)
	amt1 := common.FromUint64(5_000)
	h1, _ := UnwrapMessageHash(NetworkClassEVM, 1, tx1, 7, recv1, ownedHex, amt1)
	sig1 := signTSS(t, tssPriv, h1)
	unw1, _ := ABI().PackMethod("UnwrapToken", NetworkClassEVM, uint32(1), tx1, uint32(7), recv1, ownedHex, amt1, sig1)
	if _, err := execMethod(t, c, ctx, SelectorUnwrapToken, &nom.AccountBlock{Address: recv1, Data: unw1}); err != nil {
		t.Fatalf("UnwrapToken #1: %v", err)
	}
	// Duplicate (txHash, logIndex) -> ErrInvalidTransactionHash
	if _, err := execMethod(t, c, ctx, SelectorUnwrapToken, &nom.AccountBlock{Address: recv1, Data: unw1}); !errors.Is(err, vmerr.ErrInvalidTransactionHash) {
		t.Fatalf("duplicate UnwrapToken err = %v, want ErrInvalidTransactionHash", err)
	}

	// Redeem before delay -> ErrInvalidRedeemPeriod
	red1, _ := ABI().PackMethod("Redeem", tx1, uint32(7))
	ctx.frontier.Height += 9
	if _, err := execMethod(t, c, ctx, SelectorRedeem, &nom.AccountBlock{Address: recv1, Data: red1}); !errors.Is(err, vmerr.ErrInvalidRedeemPeriod) {
		t.Fatalf("Redeem(delay-1) err = %v, want ErrInvalidRedeemPeriod", err)
	}

	// Redeem at exact delay -> mints ownedZTS via TokenContract!
	ctx.frontier.Height += 1
	emitted, err := execMethod(t, c, ctx, SelectorRedeem, &nom.AccountBlock{Address: recv1, Data: red1})
	if err != nil {
		t.Fatalf("Redeem(owned): %v", err)
	}
	wantMint, _ := abi_common.PackTokenMint(ownedZTS, amt1, recv1)
	if len(emitted) != 1 || emitted[0].ToAddress != types.TokenContract ||
		emitted[0].TokenStandard != ownedZTS || !emitted[0].Amount.IsZero() || !bytes.Equal(emitted[0].Data, wantMint) {
		t.Fatalf("Redeem(owned) emitted unexpected block: %+v", emitted)
	}
	// Second redeem -> ErrInvalidRedeemRequest
	if _, err := execMethod(t, c, ctx, SelectorRedeem, &nom.AccountBlock{Address: recv1, Data: red1}); !errors.Is(err, vmerr.ErrInvalidRedeemRequest) {
		t.Fatalf("second Redeem err = %v, want ErrInvalidRedeemRequest", err)
	}

	// Unwrap #2 (unowned -> Redeem sends from contract balance, fails if insufficient!)
	tx2 := makeHash(102)
	amt2 := common.FromUint64(3_000)
	h2, _ := UnwrapMessageHash(NetworkClassEVM, 1, tx2, 0, recv1, unownedHex, amt2)
	sig2 := signTSS(t, tssPriv, h2)
	unw2, _ := ABI().PackMethod("UnwrapToken", NetworkClassEVM, uint32(1), tx2, uint32(0), recv1, unownedHex, amt2, sig2)
	if _, err := execMethod(t, c, ctx, SelectorUnwrapToken, &nom.AccountBlock{Address: recv1, Data: unw2}); err != nil {
		t.Fatalf("UnwrapToken #2: %v", err)
	}
	// Non-admin revoke on existing request -> ErrPermissionDenied
	rev2, _ := ABI().PackMethod("RevokeUnwrapRequest", tx2, uint32(0))
	if _, err := execMethod(t, c, ctx, SelectorRevokeUnwrapRequest, &nom.AccountBlock{Address: nonAdmin, Data: rev2}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("RevokeUnwrapRequest(non-admin) err = %v, want ErrPermissionDenied", err)
	}
	ctx.frontier.Height += 10
	red2, _ := ABI().PackMethod("Redeem", tx2, uint32(0))
	if _, err := execMethod(t, c, ctx, SelectorRedeem, &nom.AccountBlock{Address: recv1, Data: red2}); !errors.Is(err, vmerr.ErrInsufficientBalance) {
		t.Fatalf("Redeem(unowned, empty balance) err = %v, want ErrInsufficientBalance", err)
	}
	_ = ctx.AddBalance(types.ZnnTokenStandard, amt2)
	emitted2, err := execMethod(t, c, ctx, SelectorRedeem, &nom.AccountBlock{Address: recv1, Data: red2})
	if err != nil {
		t.Fatalf("Redeem(unowned, funded): %v", err)
	}
	if len(emitted2) != 1 || emitted2[0].ToAddress != recv1 ||
		emitted2[0].TokenStandard != types.ZnnTokenStandard || emitted2[0].Amount != amt2 {
		t.Fatalf("Redeem(unowned) emitted unexpected block: %+v", emitted2)
	}
}

// -----------------------------------------------------------------------------
// 5. PR #347 ChangeTssECDSAPubKey (65B Post-DP vs Minimal Pre-DP) & Non-Admin Rotation
// -----------------------------------------------------------------------------

func TestBridgePR347DecompressedPubKeyAndNonAdminRotation(t *testing.T) {
	// Find a deterministic secp256k1 key whose X or Y starts with a 0x00 byte
	// so pre-DP minimal encoding (< 65B) strictly differs from post-DP 65B padded!
	var leadingZeroPriv [32]byte
	var leadingZeroPub33 [33]byte
	found := false
	for k := uint64(1); k < 10_000; k++ {
		var p [32]byte
		binary.BigEndian.PutUint64(p[24:32], k)
		pub65, err := crypto.ScalarBaseMult(p)
		if err != nil {
			continue
		}
		if pub65[1] == 0x00 || pub65[33] == 0x00 {
			leadingZeroPriv = p
			leadingZeroPub33, _ = crypto.CompressPubkey(pub65[:])
			found = true
			break
		}
	}
	if !found {
		t.Fatal("failed to find secp256k1 key with leading 0x00 coordinate byte")
	}
	newPubB64 := base64.StdEncoding.EncodeToString(leadingZeroPub33[:])

	c := NewContract(nil)
	// Case A: Pre-DP minimal encoding (< 65B)
	ctxPre := newTestVmCtx(10_000, 1_700_100_000, nil)
	ctxPre.sporks[types.DynamicPlasmaSpork] = false
	admin, _, oldPriv, _ := bootstrapBridge(t, c, ctxPre, 31)

	// Enable AllowKeyGen and perform non-admin TSS rotation!
	akgData, _ := ABI().PackMethod("SetAllowKeyGen", true)
	if _, err := execMethod(t, c, ctxPre, SelectorSetAllowKeyGen, &nom.AccountBlock{Address: admin, Data: akgData}); err != nil {
		t.Fatalf("SetAllowKeyGen: %v", err)
	}
	oi, _ := GetOrchestratorInfo(ctxPre)
	if oi.AllowKeyGenHeight != ctxPre.frontier.Height {
		t.Fatalf("AllowKeyGenHeight = %d, want %d", oi.AllowKeyGenHeight, ctxPre.frontier.Height)
	}

	biPre, _ := GetBridgeInfo(ctxPre)
	msgH, err := ChangeTssMessageHash(1, biPre.TssNonce, leadingZeroPub33[:])
	if err != nil {
		t.Fatalf("ChangeTssMessageHash: %v", err)
	}
	oldSig := signTSS(t, oldPriv, msgH)
	newSig := signTSS(t, leadingZeroPriv, msgH)
	rotData, _ := ABI().PackMethod("ChangeTssECDSAPubKey", newPubB64, oldSig, newSig)
	// P5-03: Pre-DP non-admin rotation to a leading-zero key (<65B minimal dPubKeyBytes)
	// MUST fail strict 65-byte new-key verification with ErrInvalidECDSASignature!
	if _, err := execMethod(t, c, ctxPre, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: makeAddr(800), Data: rotData}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("ChangeTss(pre-DP non-admin leading-zero) err = %v, want ErrInvalidECDSASignature", err)
	}
	// Pre-DP admin rotation via SoftDelay TimeChallenge installs the <65B minimal DecompressedTssECDSAPubKey.
	if _, err := execMethod(t, c, ctxPre, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: admin, Data: rotData}); err != nil {
		t.Fatalf("ChangeTss(pre-DP admin start): %v", err)
	}
	ctxPre.frontier.Height += abi_common.DefaultSoftDelay + 1
	if _, err := execMethod(t, c, ctxPre, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: admin, Data: rotData}); err != nil {
		t.Fatalf("ChangeTss(pre-DP admin finalize): %v", err)
	}
	biAfterPre, _ := GetBridgeInfo(ctxPre)
	decPre, _ := base64.StdEncoding.DecodeString(biAfterPre.DecompressedTssECDSAPubKey)
	if len(decPre) >= 65 {
		t.Fatalf("pre-DP DecompressedTssECDSAPubKey len = %d, want < 65 (minimal BE)", len(decPre))
	}
	if biAfterPre.AllowKeyGen {
		t.Fatalf("pre-DP admin rotation must clear AllowKeyGen")
	}
	// P5-03: Once a <65B minimal key is stored, TSS Halt verification MUST reject it with ErrInvalidECDSASignature!
	haltHashPre, _ := HaltMessageHash(1, biAfterPre.TssNonce)
	haltDataPre, _ := ABI().PackMethod("Halt", signTSS(t, leadingZeroPriv, haltHashPre))
	if _, err := execMethod(t, c, ctxPre, SelectorHalt, &nom.AccountBlock{Address: makeAddr(802), Data: haltDataPre}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("Halt with 64-byte pre-DP stored key err = %v, want ErrInvalidECDSASignature", err)
	}

	// Case B: Post-DP padded encoding (exact 65B!)
	ctxPost := newTestVmCtx(10_000, 1_700_100_000, nil)
	ctxPost.sporks[types.DynamicPlasmaSpork] = true
	admin2, _, oldPriv2, _ := bootstrapBridge(t, c, ctxPost, 31)
	if _, err := execMethod(t, c, ctxPost, SelectorSetAllowKeyGen, &nom.AccountBlock{Address: admin2, Data: akgData}); err != nil {
		t.Fatalf("SetAllowKeyGen post-DP: %v", err)
	}
	biPost, _ := GetBridgeInfo(ctxPost)
	msgH2, _ := ChangeTssMessageHash(1, biPost.TssNonce, leadingZeroPub33[:])
	rotData2, _ := ABI().PackMethod("ChangeTssECDSAPubKey", newPubB64, signTSS(t, oldPriv2, msgH2), signTSS(t, leadingZeroPriv, msgH2))
	if _, err := execMethod(t, c, ctxPost, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: makeAddr(801), Data: rotData2}); err != nil {
		t.Fatalf("ChangeTss(post-DP non-admin): %v", err)
	}
	biAfterPost, _ := GetBridgeInfo(ctxPost)
	decPost, _ := base64.StdEncoding.DecodeString(biAfterPost.DecompressedTssECDSAPubKey)
	if len(decPost) != 65 || decPost[0] != 0x04 {
		t.Fatalf("post-DP DecompressedTssECDSAPubKey len = %d (prefix 0x%x), want 65 (0x04)", len(decPost), decPost[0])
	}

	// Invalid off-curve 33-byte key -> ErrInvalidCompressedECDSAPubKey BEFORE security/orchestrator checks!
	badCurve := make([]byte, 33)
	badCurve[0] = 0x02 // X == 0 -> not on secp256k1
	badCurveData, _ := ABI().PackMethod("ChangeTssECDSAPubKey", base64.StdEncoding.EncodeToString(badCurve), "", "")
	emptyCtx := newTestVmCtx(10_000, 1_700_100_000, nil)
	if _, err := execMethod(t, c, emptyCtx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: admin, Data: badCurveData}); !errors.Is(err, vmerr.ErrInvalidCompressedECDSAPubKey) {
		t.Fatalf("off-curve key err = %v, want ErrInvalidCompressedECDSAPubKey", err)
	}
}

// -----------------------------------------------------------------------------
// 6. Bech32-Sorted NominateGuardians, Emergency, Strict Majority ProposeAdmin,
//    Halt by TSS Non-Admin, and Admin-Before-Security Order on ChangeAdministrator
// -----------------------------------------------------------------------------

func TestBridgeGovernanceEmergencyAndTSSHalt(t *testing.T) {
	c := NewContract(nil)
	ctx := newTestVmCtx(10_000, 1_700_100_000, nil)
	ctx.sporks[types.DynamicPlasmaSpork] = true

	// ChangeAdministrator checks admin BEFORE CheckSecurityInitialized!
	newAdmin := makeAddr(777)
	chgData, _ := ABI().PackMethod("ChangeAdministrator", newAdmin)
	if _, err := execMethod(t, c, ctx, SelectorChangeAdministrator, &nom.AccountBlock{Address: makeAddr(123), Data: chgData}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("Bridge.ChangeAdministrator(non-admin, no security) err = %v, want ErrPermissionDenied", err)
	}
	if _, err := execMethod(t, c, ctx, SelectorChangeAdministrator, &nom.AccountBlock{Address: types.InitialBridgeAdministrator, Data: chgData}); !errors.Is(err, vmerr.ErrSecurityNotInitialized) {
		t.Fatalf("Bridge.ChangeAdministrator(admin, no security) err = %v, want ErrSecurityNotInitialized", err)
	}

	admin, guardians, tssPriv, _ := bootstrapBridge(t, c, ctx, 41)

	// Verify stored guardians are sorted strictly ascending by Bech32 addr.String()!
	si, _ := abi_common.GetSecurityInfo(ctx)
	wantSorted := append([]types.Address(nil), guardians...)
	slices.SortFunc(wantSorted, func(a, b types.Address) int { return strings.Compare(a.String(), b.String()) })
	if !slices.Equal(si.Guardians, wantSorted) {
		t.Fatalf("guardians not Bech32-sorted:\ngot  %v\nwant %v", si.Guardians, wantSorted)
	}

	// Non-admin Halt via valid TSS signature increments TssNonce & halts bridge!
	bi0, _ := GetBridgeInfo(ctx)
	haltHash, _ := HaltMessageHash(1, bi0.TssNonce)
	haltData, _ := ABI().PackMethod("Halt", signTSS(t, tssPriv, haltHash))
	if _, err := execMethod(t, c, ctx, SelectorHalt, &nom.AccountBlock{Address: makeAddr(900), Data: haltData}); err != nil {
		t.Fatalf("TSS Halt: %v", err)
	}
	bi1, _ := GetBridgeInfo(ctx)
	if !bi1.Halted || bi1.TssNonce != bi0.TssNonce+1 {
		t.Fatalf("post-TSS Halt state: halted=%v nonce=%d", bi1.Halted, bi1.TssNonce)
	}
	// Halt when already halted -> ErrBridgeHalted
	if _, err := execMethod(t, c, ctx, SelectorHalt, &nom.AccountBlock{Address: admin, Data: haltData}); !errors.Is(err, vmerr.ErrBridgeHalted) {
		t.Fatalf("double Halt err = %v, want ErrBridgeHalted", err)
	}

	// ProposeAdministrator outside emergency -> ErrNotEmergency
	propData, _ := ABI().PackMethod("ProposeAdministrator", newAdmin)
	if _, err := execMethod(t, c, ctx, SelectorProposeAdministrator, &nom.AccountBlock{Address: si.Guardians[0], Data: propData}); !errors.Is(err, vmerr.ErrNotEmergency) {
		t.Fatalf("ProposeAdministrator(not emergency) err = %v, want ErrNotEmergency", err)
	}

	// Emergency zeroes admin + TSS keys and sets Halted = true
	if _, err := execMethod(t, c, ctx, SelectorEmergency, &nom.AccountBlock{Address: admin, Data: SelectorEmergency[:]}); err != nil {
		t.Fatalf("Emergency: %v", err)
	}
	biEm, _ := GetBridgeInfo(ctx)
	if biEm.Administrator != types.ZeroAddress || biEm.CompressedTssECDSAPubKey != "" || !biEm.Halted {
		t.Fatalf("Emergency state wrong: %+v", biEm)
	}

	// Strict majority of 5 guardians requires 3 votes (2 votes NOT enough!)
	for i := 0; i < 2; i++ {
		if _, err := execMethod(t, c, ctx, SelectorProposeAdministrator, &nom.AccountBlock{Address: si.Guardians[i], Data: propData}); err != nil {
			t.Fatalf("vote %d: %v", i, err)
		}
	}
	biMid, _ := GetBridgeInfo(ctx)
	if biMid.Administrator != types.ZeroAddress {
		t.Fatalf("2/5 votes should not elect administrator yet")
	}
	// 3rd vote elects newAdmin and clears GuardiansVotes!
	if _, err := execMethod(t, c, ctx, SelectorProposeAdministrator, &nom.AccountBlock{Address: si.Guardians[2], Data: propData}); err != nil {
		t.Fatalf("vote 3: %v", err)
	}
	biEnd, _ := GetBridgeInfo(ctx)
	if biEnd.Administrator != newAdmin {
		t.Fatalf("3/5 votes did not elect newAdmin: got %s", biEnd.Administrator)
	}
	siEnd, _ := abi_common.GetSecurityInfo(ctx)
	for i, v := range siEnd.GuardiansVotes {
		if v != types.ZeroAddress {
			t.Fatalf("GuardiansVotes[%d] not cleared after election: %s", i, v)
		}
	}
}

// -----------------------------------------------------------------------------
// 7. NetworkClass 1 (SHA3-256), Metadata/RemoveNetwork, Admin Revoke, & Repack
// -----------------------------------------------------------------------------

func TestBridgeNoMClass1MetadataRevokeAndCanonicalRepack(t *testing.T) {
	c := NewContract(nil)
	ctx := newTestVmCtx(10_000, 1_700_100_000, nil)
	ctx.sporks[types.DynamicPlasmaSpork] = true
	admin, _, tssPriv, _ := bootstrapBridge(t, c, ctx, 57)

	// SetBridgeMetadata (invalid JSON rejected, valid JSON persisted)
	badMeta, _ := ABI().PackMethod("SetBridgeMetadata", `{not-json`)
	if _, err := execMethod(t, c, ctx, SelectorSetBridgeMetadata, &nom.AccountBlock{Address: admin, Data: badMeta}); !errors.Is(err, vmerr.ErrInvalidJsonContent) {
		t.Fatalf("SetBridgeMetadata(bad json) err = %v, want ErrInvalidJsonContent", err)
	}
	goodMeta, _ := ABI().PackMethod("SetBridgeMetadata", `{"v":2}`)
	if _, err := execMethod(t, c, ctx, SelectorSetBridgeMetadata, &nom.AccountBlock{Address: admin, Data: goodMeta}); err != nil {
		t.Fatalf("SetBridgeMetadata(good): %v", err)
	}
	bi, _ := GetBridgeInfo(ctx)
	if bi.Metadata != `{"v":2}` {
		t.Fatalf("BridgeInfo.Metadata = %q, want {\"v\":2}", bi.Metadata)
	}

	// SetNetwork for NetworkClass 1 (SHA3-256)
	netAddr := "0x5555555555555555555555555555555555555555"
	tokAddr := "0x6666666666666666666666666666666666666666"
	snData, _ := ABI().PackMethod("SetNetwork", NetworkClassNoM, uint32(2), "Supernova", netAddr, `{"v":1}`)
	if _, err := execMethod(t, c, ctx, SelectorSetNetwork, &nom.AccountBlock{Address: admin, Data: snData}); err != nil {
		t.Fatalf("SetNetwork(class 1): %v", err)
	}
	tpData, _ := ABI().PackMethod("SetTokenPair", NetworkClassNoM, uint32(2), types.ZnnTokenStandard, tokAddr, true, true, false, common.FromUint64(10), uint32(0), uint32(2), `{}`)
	_, _ = execMethod(t, c, ctx, SelectorSetTokenPair, &nom.AccountBlock{Address: admin, Data: tpData})
	ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
	if _, err := execMethod(t, c, ctx, SelectorSetTokenPair, &nom.AccountBlock{Address: admin, Data: tpData}); err != nil {
		t.Fatalf("SetTokenPair(class 1): %v", err)
	}

	// SetNetworkMetadata preserves existing TokenPairs!
	nmData, _ := ABI().PackMethod("SetNetworkMetadata", NetworkClassNoM, uint32(2), `{"v":3}`)
	if _, err := execMethod(t, c, ctx, SelectorSetNetworkMetadata, &nom.AccountBlock{Address: admin, Data: nmData}); err != nil {
		t.Fatalf("SetNetworkMetadata: %v", err)
	}
	net, _ := GetNetworkInfo(ctx, NetworkClassNoM, 2)
	if net.Metadata != `{"v":3}` || len(net.TokenPairs) != 1 {
		t.Fatalf("SetNetworkMetadata failed to preserve pairs: meta=%q pairs=%d", net.Metadata, len(net.TokenPairs))
	}

	// Unwrap on NetworkClass 1 verifies SHA3-256 preimage, then Admin revokes it -> Redeem fails!
	txH := makeHash(201)
	recv := makeAddr(808)
	amt := common.FromUint64(500)
	msgH, err := UnwrapMessageHash(NetworkClassNoM, 2, txH, 3, recv, tokAddr, amt)
	if err != nil {
		t.Fatalf("UnwrapMessageHash(class 1): %v", err)
	}
	unwData, _ := ABI().PackMethod("UnwrapToken", NetworkClassNoM, uint32(2), txH, uint32(3), recv, tokAddr, amt, signTSS(t, tssPriv, msgH))
	if _, err := execMethod(t, c, ctx, SelectorUnwrapToken, &nom.AccountBlock{Address: recv, Data: unwData}); err != nil {
		t.Fatalf("UnwrapToken(class 1): %v", err)
	}
	revData, _ := ABI().PackMethod("RevokeUnwrapRequest", txH, uint32(3))
	if _, err := execMethod(t, c, ctx, SelectorRevokeUnwrapRequest, &nom.AccountBlock{Address: admin, Data: revData}); err != nil {
		t.Fatalf("RevokeUnwrapRequest(admin): %v", err)
	}
	ctx.frontier.Height += 5
	redData, _ := ABI().PackMethod("Redeem", txH, uint32(3))
	if _, err := execMethod(t, c, ctx, SelectorRedeem, &nom.AccountBlock{Address: recv, Data: redData}); !errors.Is(err, vmerr.ErrInvalidRedeemRequest) {
		t.Fatalf("Redeem(revoked) err = %v, want ErrInvalidRedeemRequest", err)
	}

	// RemoveNetwork deletes [0x05]
	rmNet, _ := ABI().PackMethod("RemoveNetwork", NetworkClassNoM, uint32(2))
	if _, err := execMethod(t, c, ctx, SelectorRemoveNetwork, &nom.AccountBlock{Address: admin, Data: rmNet}); err != nil {
		t.Fatalf("RemoveNetwork: %v", err)
	}
	if _, err := GetNetworkInfo(ctx, NetworkClassNoM, 2); !errors.Is(err, vmerr.ErrUnknownNetwork) {
		t.Fatalf("GetNetworkInfo after RemoveNetwork err = %v, want ErrUnknownNetwork", err)
	}

	// TokenPairParam.Hash() normalizes TokenAddress to lowercase
	pLower := SetTokenPairParam{NetworkClass: 2, ChainId: 1, TokenStandard: types.ZnnTokenStandard, TokenAddress: "0xabcdef0123456789abcdef0123456789abcdef01", Bridgeable: true, Redeemable: true, MinAmount: common.FromUint64(1), FeePercentage: 50, RedeemDelay: 10, Metadata: `{}`}
	pUpper := pLower
	pUpper.TokenAddress = "0xABCDEF0123456789ABCDEF0123456789ABCDEF01"
	if pLower.Hash() != pUpper.Hash() {
		t.Fatalf("TokenPairParam.Hash() must lowercase TokenAddress")
	}

	// ValidateSendBlock canonical repacking strips trailing 32-byte words
	m, _ := c.GetMethod(SelectorSetAllowKeyGen)
	dirty := append([]byte(nil), SelectorSetAllowKeyGen[:]...)
	word := make([]byte, 32)
	word[31] = 1
	dirty = append(dirty, word...)
	extra := make([]byte, 32)
	extra[0] = 0xaa
	dirty = append(dirty, extra...)
	blk := &nom.AccountBlock{Address: admin, Data: dirty}
	if err := m.ValidateSendBlock(blk); err != nil {
		t.Fatalf("ValidateSendBlock(SetAllowKeyGen): %v", err)
	}
	wantPacked, _ := ABI().PackMethod("SetAllowKeyGen", true)
	if !bytes.Equal(blk.Data, wantPacked) {
		t.Fatalf("ValidateSendBlock did not canonically repack Data")
	}
}

func TestBridgeCustomCtxParamsOverrides(t *testing.T) {
	// Contract constructed with default Alphanet params (MinGuardians=5, BasisPointsDenominator=10_000),
	// while ctx.Params() overrides MinGuardians=3, MaxGuardiansPostDP=4, BasisPointsDenominator=1_000!
	c := NewContract(nil)
	custom, err := common.AlphanetParams().With(func(cfg *common.ProtocolParamsConfig) {
		cfg.MinGuardians = 3
		cfg.MaxGuardiansPostDP = 4
		cfg.BasisPointsDenominator = 1_000
	})
	if err != nil {
		t.Fatalf("custom params: %v", err)
	}
	ctx := newTestVmCtx(10_000, 1_700_100_000, custom)
	ctx.sporks[types.DynamicPlasmaSpork] = true
	admin := types.InitialBridgeAdministrator

	// NominateGuardians accepts 3 guardians under ctx.Params() (would fail default MinGuardians=5)
	// and rejects 5 guardians (exceeding MaxGuardiansPostDP=4)!
	threeGs := []types.Address{makeAddr(1), makeAddr(2), makeAddr(3)}
	nom3, _ := ABI().PackMethod("NominateGuardians", threeGs)
	if _, err := execMethod(t, c, ctx, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nom3}); err != nil {
		t.Fatalf("NominateGuardians(3, custom MinGuardians=3) start: %v", err)
	}
	ctx.frontier.Height += abi_common.DefaultAdministratorDelay + 1
	if _, err := execMethod(t, c, ctx, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nom3}); err != nil {
		t.Fatalf("NominateGuardians(3, custom MinGuardians=3) finalize: %v", err)
	}
	if _, err := abi_common.CheckSecurityInitialized(ctx); err != nil {
		t.Fatalf("CheckSecurityInitialized(3): %v", err)
	}

	fiveGs := []types.Address{makeAddr(1), makeAddr(2), makeAddr(3), makeAddr(4), makeAddr(5)}
	nom5, _ := ABI().PackMethod("NominateGuardians", fiveGs)
	if _, err := execMethod(t, c, ctx, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nom5}); !errors.Is(err, vmerr.ErrInvalidGuardians) {
		t.Fatalf("NominateGuardians(5, custom MaxGuardiansPostDP=4) err = %v, want ErrInvalidGuardians", err)
	}

	// SetTokenPair enforces custom ctx.Params() BasisPointsDenominator=1_000 (rejecting fee=1_001).
	badFee, _ := ABI().PackMethod("SetTokenPair", NetworkClassEVM, uint32(1), types.ZnnTokenStandard, "0x1111111111111111111111111111111111111111", true, true, false, common.FromUint64(1), uint32(1_001), uint32(5), `{}`)
	if _, err := execMethod(t, c, ctx, SelectorSetTokenPair, &nom.AccountBlock{Address: admin, Data: badFee}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("SetTokenPair(fee=1001, custom denom=1000) err = %v, want ErrForbiddenParam", err)
	}

	// Also verify fallback to m.params when ctx.Params() == nil!
	cCustom := NewContract(custom)
	ctxNilParams := newTestVmCtx(10_000, 1_700_100_000, custom)
	ctxNilParams.params = nil
	ctxNilParams.sporks[types.DynamicPlasmaSpork] = true
	if _, err := execMethod(t, cCustom, ctxNilParams, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nom5}); !errors.Is(err, vmerr.ErrInvalidGuardians) {
		t.Fatalf("NominateGuardians(ctx.Params()==nil, m.params Max=4) err = %v, want ErrInvalidGuardians", err)
	}
}

func TestBridgeIsJSONFloatOverflowAndInitialOrEmergencyNonAdminChangeTss(t *testing.T) {
	t.Parallel()
	c := NewContract(nil)
	admin := types.InitialBridgeAdministrator

	// 1. IsJSON uses jsonx.IsValidJSON: rejects float64-overflowing numbers (spec/03 §3.3).
	for _, bad := range []string{"", `{"a":1e309}`, `{"a":-1e309}`, `[1e500]`, `{}` + `{}`} {
		if IsJSON(bad) {
			t.Fatalf("IsJSON(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{`{}`, `{"decimals":18,"symbol":"wZNN"}`, `{"max":1e308}`} {
		if !IsJSON(good) {
			t.Fatalf("IsJSON(%q) = false, want true", good)
		}
	}

	setNetM, _ := c.GetMethod(SelectorSetNetwork)
	setNetMetaM, _ := c.GetMethod(SelectorSetNetworkMetadata)
	setPairM, _ := c.GetMethod(SelectorSetTokenPair)
	setBridgeMetaM, _ := c.GetMethod(SelectorSetBridgeMetadata)

	badNetData, _ := ABI().PackMethod("SetNetwork", NetworkClassEVM, uint32(1), "EthMain", "0x1111111111111111111111111111111111111111", `{"a":1e309}`)
	if err := setNetM.ValidateSendBlock(&nom.AccountBlock{Address: admin, Data: badNetData}); !errors.Is(err, vmerr.ErrInvalidJsonContent) {
		t.Fatalf("SetNetwork ValidateSendBlock(1e309) = %v, want ErrInvalidJsonContent", err)
	}
	badNetMetaData, _ := ABI().PackMethod("SetNetworkMetadata", NetworkClassEVM, uint32(1), `{"a":1e309}`)
	if err := setNetMetaM.ValidateSendBlock(&nom.AccountBlock{Address: admin, Data: badNetMetaData}); !errors.Is(err, vmerr.ErrInvalidJsonContent) {
		t.Fatalf("SetNetworkMetadata ValidateSendBlock(1e309) = %v, want ErrInvalidJsonContent", err)
	}
	badPairData, _ := ABI().PackMethod("SetTokenPair", NetworkClassEVM, uint32(1), types.ZnnTokenStandard, "0x1111111111111111111111111111111111111111", true, true, false, common.FromUint64(1), uint32(100), uint32(5), `{"a":1e309}`)
	if err := setPairM.ValidateSendBlock(&nom.AccountBlock{Address: admin, Data: badPairData}); !errors.Is(err, vmerr.ErrInvalidJsonContent) {
		t.Fatalf("SetTokenPair ValidateSendBlock(1e309) = %v, want ErrInvalidJsonContent", err)
	}
	badBridgeMetaData, _ := ABI().PackMethod("SetBridgeMetadata", `{"a":1e309}`)
	if err := setBridgeMetaM.ValidateSendBlock(&nom.AccountBlock{Address: admin, Data: badBridgeMetaData}); !errors.Is(err, vmerr.ErrInvalidJsonContent) {
		t.Fatalf("SetBridgeMetadata ValidateSendBlock(1e309) = %v, want ErrInvalidJsonContent", err)
	}

	// 2. Initial non-admin ChangeTssECDSAPubKey when CompressedTssECDSAPubKey == "" after SetAllowKeyGen(true).
	ctx := newTestVmCtx(20_000, 1_700_200_000, nil)
	ctx.sporks[types.DynamicPlasmaSpork] = true
	guardians := []types.Address{makeAddr(1), makeAddr(2), makeAddr(3), makeAddr(4), makeAddr(5)}
	nomData, _ := ABI().PackMethod("NominateGuardians", guardians)
	if _, err := execMethod(t, c, ctx, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nomData}); err != nil {
		t.Fatalf("NominateGuardians start: %v", err)
	}
	ctx.frontier.Height += abi_common.DefaultAdministratorDelay + 1
	if _, err := execMethod(t, c, ctx, SelectorNominateGuardians, &nom.AccountBlock{Address: admin, Data: nomData}); err != nil {
		t.Fatalf("NominateGuardians finalize: %v", err)
	}
	orchData, _ := ABI().PackMethod("SetOrchestratorInfo", uint64(360), uint32(15), uint32(3), uint32(10))
	if _, err := execMethod(t, c, ctx, SelectorSetOrchestratorInfo, &nom.AccountBlock{Address: admin, Data: orchData}); err != nil {
		t.Fatalf("SetOrchestratorInfo: %v", err)
	}

	tssPriv1, tssPub1, pub1B64 := makeTSSKey(t, 0x11)
	relayer := makeAddr(900)
	msgH0, err := ChangeTssMessageHash(1, 0, tssPub1[:])
	if err != nil {
		t.Fatalf("ChangeTssMessageHash(0): %v", err)
	}
	initKeyGenData, _ := ABI().PackMethod("ChangeTssECDSAPubKey", pub1B64, "", signTSS(t, tssPriv1, msgH0))

	// Without AllowKeyGen -> ErrNotAllowedToChangeTss.
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: relayer, Data: initKeyGenData}); !errors.Is(err, vmerr.ErrNotAllowedToChangeTss) {
		t.Fatalf("ChangeTss without AllowKeyGen = %v, want ErrNotAllowedToChangeTss", err)
	}

	akgTrue, _ := ABI().PackMethod("SetAllowKeyGen", true)
	if _, err := execMethod(t, c, ctx, SelectorSetAllowKeyGen, &nom.AccountBlock{Address: admin, Data: akgTrue}); err != nil {
		t.Fatalf("SetAllowKeyGen(true) initial: %v", err)
	}

	// Bad NewPubKeySignature must still fail even when OldPubKeySignature is skipped.
	badInitData, _ := ABI().PackMethod("ChangeTssECDSAPubKey", pub1B64, "", "")
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: relayer, Data: badInitData}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("initial ChangeTss with empty new sig = %v, want ErrInvalidECDSASignature", err)
	}

	// P5-03: Non-admin ChangeTssECDSAPubKey NEVER skips old-key verification even
	// when AllowKeyGen == true and no TSS key is installed (fails ErrInvalidECDSASignature!).
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: relayer, Data: initKeyGenData}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("initial non-admin ChangeTss with empty stored key = %v, want ErrInvalidECDSASignature", err)
	}

	// Admin installs initial TSS key via SoftDelay TimeChallenge.
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: admin, Data: initKeyGenData}); err != nil {
		t.Fatalf("initial admin ChangeTss start: %v", err)
	}
	ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: admin, Data: initKeyGenData}); err != nil {
		t.Fatalf("initial admin ChangeTss finalize: %v", err)
	}
	bi1, err := GetBridgeInfo(ctx)
	if err != nil {
		t.Fatalf("GetBridgeInfo: %v", err)
	}
	if bi1.CompressedTssECDSAPubKey != pub1B64 || bi1.AllowKeyGen {
		t.Fatalf("post-initial BridgeInfo = %+v, want pub=%s allowKeyGen=false", bi1, pub1B64)
	}
	if _, err := CanPerformAction(ctx); err != nil {
		t.Fatalf("CanPerformAction after initial admin keygen: %v", err)
	}

	// 3. Post-Emergency() recovery: Compressed/Decompressed TSS keys are cleared to "".
	// Non-admin ChangeTss MUST still fail ErrInvalidECDSASignature when no key is installed!
	emgData, _ := ABI().PackMethod("Emergency")
	if _, err := execMethod(t, c, ctx, SelectorEmergency, &nom.AccountBlock{Address: admin, Data: emgData}); err != nil {
		t.Fatalf("Emergency: %v", err)
	}
	newAdmin := makeAddr(901)
	propData, _ := ABI().PackMethod("ProposeAdministrator", newAdmin)
	for _, g := range guardians[:3] {
		if _, err := execMethod(t, c, ctx, SelectorProposeAdministrator, &nom.AccountBlock{Address: g, Data: propData}); err != nil {
			t.Fatalf("ProposeAdministrator(%s): %v", g, err)
		}
	}
	unhaltData, _ := ABI().PackMethod("Unhalt")
	if _, err := execMethod(t, c, ctx, SelectorUnhalt, &nom.AccountBlock{Address: newAdmin, Data: unhaltData}); err != nil {
		t.Fatalf("Unhalt: %v", err)
	}
	biEmg, _ := GetBridgeInfo(ctx)
	ctx.frontier.Height += biEmg.UnhaltDurationInMomentums + 1

	if _, err := execMethod(t, c, ctx, SelectorSetAllowKeyGen, &nom.AccountBlock{Address: newAdmin, Data: akgTrue}); err != nil {
		t.Fatalf("SetAllowKeyGen(true) post-Emergency: %v", err)
	}

	tssPriv2, tssPub2, pub2B64 := makeTSSKey(t, 0x22)
	msgH0b, err := ChangeTssMessageHash(1, 0, tssPub2[:])
	if err != nil {
		t.Fatalf("ChangeTssMessageHash(0): %v", err)
	}
	recovKeyGenData, _ := ABI().PackMethod("ChangeTssECDSAPubKey", pub2B64, "", signTSS(t, tssPriv2, msgH0b))
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: relayer, Data: recovKeyGenData}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("post-Emergency non-admin ChangeTss with empty key = %v, want ErrInvalidECDSASignature", err)
	}
	// Admin reinstalls key via SoftDelay TimeChallenge.
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: newAdmin, Data: recovKeyGenData}); err != nil {
		t.Fatalf("post-Emergency admin ChangeTss start: %v", err)
	}
	ctx.frontier.Height += abi_common.DefaultSoftDelay + 1
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: newAdmin, Data: recovKeyGenData}); err != nil {
		t.Fatalf("post-Emergency admin ChangeTss finalize: %v", err)
	}
	bi2, _ := GetBridgeInfo(ctx)
	if bi2.CompressedTssECDSAPubKey != pub2B64 || bi2.AllowKeyGen {
		t.Fatalf("post-Emergency BridgeInfo = %+v, want pub=%s allowKeyGen=false", bi2, pub2B64)
	}

	// 4. Once a 65-byte DecompressedTssECDSAPubKey is installed, non-admin rotation requires both old + new sigs!
	if _, err := execMethod(t, c, ctx, SelectorSetAllowKeyGen, &nom.AccountBlock{Address: newAdmin, Data: akgTrue}); err != nil {
		t.Fatalf("SetAllowKeyGen(true) rotation: %v", err)
	}
	tssPriv3, tssPub3, pub3B64 := makeTSSKey(t, 0x33)
	msgHRot, err := ChangeTssMessageHash(1, bi2.TssNonce, tssPub3[:])
	if err != nil {
		t.Fatalf("ChangeTssMessageHash: %v", err)
	}
	missingOldSigData, _ := ABI().PackMethod("ChangeTssECDSAPubKey", pub3B64, "", signTSS(t, tssPriv3, msgHRot))
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: relayer, Data: missingOldSigData}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("rotation with missing OldPubKeySignature = %v, want ErrInvalidECDSASignature", err)
	}
	withOldSigData, _ := ABI().PackMethod("ChangeTssECDSAPubKey", pub3B64, signTSS(t, tssPriv2, msgHRot), signTSS(t, tssPriv3, msgHRot))
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: relayer, Data: withOldSigData}); err != nil {
		t.Fatalf("rotation with valid OldPubKeySignature + NewPubKeySignature failed: %v", err)
	}
}

// TestP5_03_Strict65ByteDecompressedTSSKeyVerification verifies P5-03:
// Halt, UpdateWrapRequest, UnwrapToken, and non-admin ChangeTssECDSAPubKey all
// verify TSS signatures strictly against 65-byte uncompressed keys, rejecting
// pre-DP 64-byte minimal encodings (and empty keys) with ErrInvalidECDSASignature.
func TestP5_03_Strict65ByteDecompressedTSSKeyVerification(t *testing.T) {
	t.Parallel()
	c := NewContract(nil)
	ctx := newTestVmCtx(100, 1_700_000_000, nil)
	relayer := makeAddr(2)
	user := makeAddr(3)
	_, _, tssPriv, tssPub33 := bootstrapBridge(t, c, ctx, 0x41)
	tssPubB64 := base64.StdEncoding.EncodeToString(tssPub33[:])

	// Find a real secp256k1 keypair whose uncompressed X coordinate has a leading 0x00 byte
	// so pre-DP crypto.DecompressPubkeyMinimal produces 64 bytes instead of 65 bytes.
	var leadZeroPriv [32]byte
	var leadZeroPub33 [33]byte
	foundLeadZero := false
	for k := uint64(1); k < 100_000; k++ {
		var cand [32]byte
		binary.BigEndian.PutUint64(cand[24:32], k)
		p33, err := crypto.ScalarBaseMultCompressed(cand)
		if err != nil {
			continue
		}
		minBytes, err := crypto.DecompressPubkeyLegacyMinimal(p33[:])
		if err != nil {
			continue
		}
		if len(minBytes) == 64 {
			leadZeroPriv = cand
			leadZeroPub33 = p33
			foundLeadZero = true
			break
		}
	}
	if !foundLeadZero {
		t.Fatalf("failed to find secp256k1 key with 64-byte minimal uncompressed encoding")
	}

	// Verify 64-byte DecompressedTssECDSAPubKey fails ALL 4 methods!
	u65, err := crypto.DecompressPubkey(tssPub33[:])
	if err != nil {
		t.Fatalf("DecompressPubkey: %v", err)
	}
	bi, _ := GetBridgeInfo(ctx)
	bi.CompressedTssECDSAPubKey = tssPubB64
	bi.DecompressedTssECDSAPubKey = base64.StdEncoding.EncodeToString(u65[1:]) // 64 bytes!
	bi.AllowKeyGen = true
	if err := SaveBridgeInfo(ctx, bi); err != nil {
		t.Fatalf("SaveBridgeInfo: %v", err)
	}

	// Seed network + token pair + wrap request for UpdateWrapRequest & UnwrapToken checks.
	zts := makeZTS(0x77)
	net := &NetworkInfo{
		NetworkClass: 1, Id: 1, Name: "ETH", ContractAddress: "0x0000000000000000000000000000000000000001",
		TokenPairs: []TokenPair{
			{
				TokenStandard: zts, TokenAddress: "0x00000000000000000000000000000000000000aa",
				Bridgeable: true, Redeemable: true, Owned: true, MinAmount: common.FromUint64(1),
			},
		},
	}
	if err := SaveNetworkInfo(ctx, net); err != nil {
		t.Fatalf("SaveNetworkInfo: %v", err)
	}
	wrapID := makeHash(555)
	if err := SaveWrapTokenRequest(ctx, &WrapTokenRequest{
		NetworkClass: 1, ChainId: 1, Id: wrapID, ToAddress: "0x00000000000000000000000000000000000000bb",
		TokenStandard: zts, TokenAddress: "0x00000000000000000000000000000000000000aa",
		Amount: common.FromUint64(100), Fee: common.ZeroUint256(),
	}); err != nil {
		t.Fatalf("SaveWrapTokenRequest: %v", err)
	}

	// 1. Halt with 64B DecompressedTssECDSAPubKey -> ErrInvalidECDSASignature (even with valid sig!).
	haltHash, _ := HaltMessageHash(1, bi.TssNonce)
	haltData, _ := ABI().PackMethod("Halt", signTSS(t, tssPriv, haltHash))
	if _, err := execMethod(t, c, ctx, SelectorHalt, &nom.AccountBlock{Address: relayer, Data: haltData}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("Halt with 64B decompressed key: got %v, want ErrInvalidECDSASignature", err)
	}

	// 2. UpdateWrapRequest with 64B DecompressedTssECDSAPubKey -> ErrInvalidECDSASignature.
	wrapReq, _ := GetWrapTokenRequestById(ctx, wrapID)
	wrapHash, _ := WrapMessageHash(net, wrapReq)
	uwrData, _ := ABI().PackMethod("UpdateWrapRequest", wrapID, signTSS(t, tssPriv, wrapHash))
	if _, err := execMethod(t, c, ctx, SelectorUpdateWrapRequest, &nom.AccountBlock{Address: relayer, Data: uwrData}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("UpdateWrapRequest with 64B decompressed key: got %v, want ErrInvalidECDSASignature", err)
	}

	// 3. UnwrapToken with 64B DecompressedTssECDSAPubKey -> ErrInvalidECDSASignature.
	txH := makeHash(777)
	unwrapHash, _ := UnwrapMessageHash(1, 1, txH, 0, user, "0x00000000000000000000000000000000000000aa", common.FromUint64(10))
	unwrapData, _ := ABI().PackMethod("UnwrapToken", uint32(1), uint32(1), txH, uint32(0), user, "0x00000000000000000000000000000000000000aa", common.FromUint64(10), signTSS(t, tssPriv, unwrapHash))
	if _, err := execMethod(t, c, ctx, SelectorUnwrapToken, &nom.AccountBlock{Address: relayer, Data: unwrapData}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("UnwrapToken with 64B decompressed key: got %v, want ErrInvalidECDSASignature", err)
	}

	// 4. Non-admin ChangeTssECDSAPubKey with 64B stored old DecompressedTssECDSAPubKey -> ErrInvalidECDSASignature.
	newPriv, newPub33, newPubB64 := makeTSSKey(t, 0x42)
	rotHash, _ := ChangeTssMessageHash(1, bi.TssNonce, newPub33[:])
	rotData, _ := ABI().PackMethod("ChangeTssECDSAPubKey", newPubB64, signTSS(t, tssPriv, rotHash), signTSS(t, newPriv, rotHash))
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: relayer, Data: rotData}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("ChangeTss with 64B stored old key: got %v, want ErrInvalidECDSASignature", err)
	}

	// 5. With valid 65B stored old key, pre-DP leading-zero NewPubKey (DecompressPubkeyMinimal == 64B)
	// MUST fail NewPubKeySignature verification with ErrInvalidECDSASignature (strictly 65B required)!
	bi.DecompressedTssECDSAPubKey = base64.StdEncoding.EncodeToString(u65[:]) // valid 65 bytes
	_ = SaveBridgeInfo(ctx, bi)
	lzPubB64 := base64.StdEncoding.EncodeToString(leadZeroPub33[:])
	lzRotHash, _ := ChangeTssMessageHash(1, bi.TssNonce, leadZeroPub33[:])
	lzRotData, _ := ABI().PackMethod("ChangeTssECDSAPubKey", lzPubB64, signTSS(t, tssPriv, lzRotHash), signTSS(t, leadZeroPriv, lzRotHash))
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: relayer, Data: lzRotData}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("pre-DP ChangeTss to 64B minimal leading-zero NewPubKey: got %v, want ErrInvalidECDSASignature", err)
	}
	// Post-DP, crypto.DecompressPubkey returns full 65B (padded X), so the exact same rotation SUCCEEDS!
	ctx.sporks[types.DynamicPlasmaSpork] = true
	if _, err := execMethod(t, c, ctx, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{Address: relayer, Data: lzRotData}); err != nil {
		t.Fatalf("post-DP ChangeTss to 65B padded leading-zero NewPubKey failed: %v", err)
	}
}

// TestP5_04_RedeemOwnedMintUsesReqTokenStandard verifies P5-04: Bridge.Redeem on
// an owned custom ZTS emits the Token.Mint descendant carrying req.TokenStandard
// (not ZnnTokenStandard) with Amount == 0.
func TestP5_04_RedeemOwnedMintUsesReqTokenStandard(t *testing.T) {
	t.Parallel()
	c := NewContract(nil)
	ctx := newTestVmCtx(500, 1_700_000_000, nil)
	user := makeAddr(2)
	bootstrapBridge(t, c, ctx, 0x44)

	customZTS := makeZTS(0x99)
	_ = SaveNetworkInfo(ctx, &NetworkInfo{
		NetworkClass: 1, Id: 1, Name: "ETH", ContractAddress: "0x0000000000000000000000000000000000000001",
		TokenPairs: []TokenPair{
			{
				TokenStandard: customZTS, TokenAddress: "0x00000000000000000000000000000000000000aa",
				Bridgeable: true, Redeemable: true, Owned: true, RedeemDelay: 10, MinAmount: common.FromUint64(1),
			},
		},
	})
	txH := makeHash(808)
	_ = SaveUnwrapTokenRequest(ctx, &UnwrapTokenRequest{
		RegistrationMomentumHeight: 100, NetworkClass: 1, ChainId: 1, TransactionHash: txH, LogIndex: 0,
		ToAddress: user, TokenAddress: "0x00000000000000000000000000000000000000aa",
		TokenStandard: customZTS, Amount: common.FromUint64(500),
	})

	redeemData, _ := ABI().PackMethod("Redeem", txH, uint32(0))
	descs, err := execMethod(t, c, ctx, SelectorRedeem, &nom.AccountBlock{Address: user, Data: redeemData})
	if err != nil {
		t.Fatalf("Redeem(owned custom ZTS): %v", err)
	}
	if len(descs) != 1 {
		t.Fatalf("expected 1 mint descendant, got %d", len(descs))
	}
	if descs[0].ToAddress != types.TokenContract || descs[0].TokenStandard != customZTS || !descs[0].Amount.IsZero() {
		t.Fatalf("P5-04 mint descendant = (to=%s zts=%s amt=%s), want (TokenContract, %s, 0)",
			descs[0].ToAddress, descs[0].TokenStandard, descs[0].Amount, customZTS)
	}
}

// TestP5_05_SetTokenPairUnknownNetworkBeforeTimeChallenge verifies P5-05:
// Bridge.SetTokenPair checks GetNetworkInfo BEFORE TimeChallenge so calling
// SetTokenPair on an unknown network returns ErrUnknownNetwork without writing
// a [0x87] TimeChallenge entry.
func TestP5_05_SetTokenPairUnknownNetworkBeforeTimeChallenge(t *testing.T) {
	t.Parallel()
	c := NewContract(nil)
	ctx := newTestVmCtx(100, 1_700_000_000, nil)
	admin, _, _, _ := bootstrapBridge(t, c, ctx, 0x45)

	data, _ := ABI().PackMethod("SetTokenPair",
		uint32(1), uint32(999), makeZTS(0x11), "0x00000000000000000000000000000000000000aa",
		true, true, true, common.FromUint64(1), uint32(100), uint32(10), "{}",
	)
	if _, err := execMethod(t, c, ctx, SelectorSetTokenPair, &nom.AccountBlock{Address: admin, Data: data}); !errors.Is(err, vmerr.ErrUnknownNetwork) {
		t.Fatalf("SetTokenPair unknown network: got %v, want ErrUnknownNetwork", err)
	}
	tc, err := abi_common.GetTimeChallengeInfo(ctx, "SetTokenPair")
	if err != nil {
		t.Fatalf("GetTimeChallengeInfo: %v", err)
	}
	if tc != nil {
		t.Fatalf("P5-05: SetTokenPair must NOT write [0x87] TimeChallenge on unknown network, got %+v", tc)
	}
}

// TestP5_06_RevokeUnwrapRequestIdempotentOnRevokedAndRedeemed verifies P5-06:
// Bridge.RevokeUnwrapRequest succeeds idempotently on already-revoked AND
// already-redeemed unwrap requests.
func TestP5_06_RevokeUnwrapRequestIdempotentOnRevokedAndRedeemed(t *testing.T) {
	t.Parallel()
	c := NewContract(nil)
	ctx := newTestVmCtx(200, 1_700_000_000, nil)
	user := makeAddr(2)
	admin, _, _, _ := bootstrapBridge(t, c, ctx, 0x46)

	txRevoked := makeHash(901)
	_ = SaveUnwrapTokenRequest(ctx, &UnwrapTokenRequest{
		RegistrationMomentumHeight: 100, NetworkClass: 1, ChainId: 1, TransactionHash: txRevoked, LogIndex: 0,
		ToAddress: user, TokenStandard: makeZTS(0x22), Amount: common.FromUint64(10), Revoked: 1,
	})
	txRedeemed := makeHash(902)
	_ = SaveUnwrapTokenRequest(ctx, &UnwrapTokenRequest{
		RegistrationMomentumHeight: 100, NetworkClass: 1, ChainId: 1, TransactionHash: txRedeemed, LogIndex: 0,
		ToAddress: user, TokenStandard: makeZTS(0x22), Amount: common.FromUint64(10), Redeemed: 1,
	})

	d1, _ := ABI().PackMethod("RevokeUnwrapRequest", txRevoked, uint32(0))
	if _, err := execMethod(t, c, ctx, SelectorRevokeUnwrapRequest, &nom.AccountBlock{Address: admin, Data: d1}); err != nil {
		t.Fatalf("RevokeUnwrapRequest on already-revoked request failed: %v", err)
	}
	d2, _ := ABI().PackMethod("RevokeUnwrapRequest", txRedeemed, uint32(0))
	if _, err := execMethod(t, c, ctx, SelectorRevokeUnwrapRequest, &nom.AccountBlock{Address: admin, Data: d2}); err != nil {
		t.Fatalf("RevokeUnwrapRequest on already-redeemed request failed: %v", err)
	}
	got2, _ := GetUnwrapTokenRequest(ctx, txRedeemed, 0)
	if got2 == nil || got2.Revoked != 1 || got2.Redeemed != 1 {
		t.Fatalf("post-revoke redeemed request = %+v, want Revoked=1 Redeemed=1", got2)
	}
}

// TestP5_07_WrapTokenOwned100PctFeeEmitsZeroBurn verifies P5-07: Bridge.WrapToken
// on an owned token with feePercentage == 10000 (netAmt == 0) unconditionally
// emits the 0-amount Token.Burn descendant so VM Step 5 rolls back cleanly.
func TestP5_07_WrapTokenOwned100PctFeeEmitsZeroBurn(t *testing.T) {
	t.Parallel()
	c := NewContract(nil)
	ctx := newTestVmCtx(200, 1_700_000_000, nil)
	user := makeAddr(2)
	bootstrapBridge(t, c, ctx, 0x47)

	zts := makeZTS(0x33)
	_ = SaveNetworkInfo(ctx, &NetworkInfo{
		NetworkClass: 1, Id: 1, Name: "ETH", ContractAddress: "0x0000000000000000000000000000000000000001",
		TokenPairs: []TokenPair{
			{
				TokenStandard: zts, TokenAddress: "0x00000000000000000000000000000000000000aa",
				Bridgeable: true, Redeemable: true, Owned: true, MinAmount: common.FromUint64(1), FeePercentage: 10_000,
			},
		},
	})

	data, _ := ABI().PackMethod("WrapToken", uint32(1), uint32(1), "0x00000000000000000000000000000000000000bb")
	descs, err := execMethod(t, c, ctx, SelectorWrapToken, &nom.AccountBlock{
		Hash: makeHash(903), Address: user, TokenStandard: zts, Amount: common.FromUint64(100), Data: data,
	})
	if err != nil {
		t.Fatalf("WrapToken(owned, 100%% fee) should emit 0-amount burn for VM Step 5 rollback, got err: %v", err)
	}
	if len(descs) != 1 || descs[0].ToAddress != types.TokenContract || descs[0].TokenStandard != zts || !descs[0].Amount.IsZero() {
		t.Fatalf("P5-07 expected 1 zero-amount Token.Burn descendant, got %+v", descs)
	}
}

// TestP5_11_BridgeValidationPrecedence verifies P5-11 validation ordering in
// ChangeTssECDSAPubKey, SetAllowKeyGen, and Halt.
func TestP5_11_BridgeValidationPrecedence(t *testing.T) {
	t.Parallel()
	c := NewContract(nil)
	nonAdmin := makeAddr(2)

	// 1. SetAllowKeyGen: CheckSecurityInitialized + halt/unhalt checks run BEFORE Administrator check!
	ctxFresh := newTestVmCtx(100, 1_700_000_000, nil)
	akgData, _ := ABI().PackMethod("SetAllowKeyGen", true)
	if _, err := execMethod(t, c, ctxFresh, SelectorSetAllowKeyGen, &nom.AccountBlock{Address: nonAdmin, Data: akgData}); !errors.Is(err, vmerr.ErrSecurityNotInitialized) {
		t.Fatalf("SetAllowKeyGen non-admin before security init: got %v, want ErrSecurityNotInitialized", err)
	}
	admin, _, _, _ := bootstrapBridge(t, c, ctxFresh, 0x48)
	bi, _ := GetBridgeInfo(ctxFresh)
	bi.Halted = true
	_ = SaveBridgeInfo(ctxFresh, bi)
	if _, err := execMethod(t, c, ctxFresh, SelectorSetAllowKeyGen, &nom.AccountBlock{Address: nonAdmin, Data: akgData}); !errors.Is(err, vmerr.ErrBridgeHalted) {
		t.Fatalf("SetAllowKeyGen non-admin while halted: got %v, want ErrBridgeHalted", err)
	}
	bi.Halted = false
	_ = SaveBridgeInfo(ctxFresh, bi)
	if _, err := execMethod(t, c, ctxFresh, SelectorSetAllowKeyGen, &nom.AccountBlock{Address: nonAdmin, Data: akgData}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("SetAllowKeyGen non-admin after unhalt: got %v, want ErrPermissionDenied", err)
	}

	// 2. Halt: non-admin with empty DecompressedTssECDSAPubKey returns ErrInvalidECDSASignature (not ErrBridgeNotInitialized).
	bi.CompressedTssECDSAPubKey = ""
	bi.DecompressedTssECDSAPubKey = ""
	_ = SaveBridgeInfo(ctxFresh, bi)
	haltData, _ := ABI().PackMethod("Halt", "")
	if _, err := execMethod(t, c, ctxFresh, SelectorHalt, &nom.AccountBlock{Address: nonAdmin, Data: haltData}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("Halt non-admin with empty TSS key: got %v, want ErrInvalidECDSASignature", err)
	}

	// 3. ChangeTssECDSAPubKey: base64 & 33-byte length checks run BEFORE block.Amount == 0 check!
	badB64, _ := ABI().PackMethod("ChangeTssECDSAPubKey", "!!!not-base64!!!", "", "")
	if _, err := execMethod(t, c, ctxFresh, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{
		Address: admin, Amount: common.FromUint64(5), TokenStandard: types.ZnnTokenStandard, Data: badB64,
	}); !errors.Is(err, vmerr.ErrInvalidB64Decode) {
		t.Fatalf("ChangeTss invalid b64 with Amount>0: got %v, want ErrInvalidB64Decode", err)
	}
	badLen, _ := ABI().PackMethod("ChangeTssECDSAPubKey", base64.StdEncoding.EncodeToString([]byte{1, 2, 3}), "", "")
	if _, err := execMethod(t, c, ctxFresh, SelectorChangeTssECDSAPubKey, &nom.AccountBlock{
		Address: admin, Amount: common.FromUint64(5), TokenStandard: types.ZnnTokenStandard, Data: badLen,
	}); !errors.Is(err, vmerr.ErrInvalidCompressedECDSAPubKeyLength) {
		t.Fatalf("ChangeTss bad key len with Amount>0: got %v, want ErrInvalidCompressedECDSAPubKeyLength", err)
	}
}

// TestP5_14_P5_17_SetAllowKeyGenAndSetOrchestratorInfoOrder verifies P5-14 & P5-17:
//   - P5-14: Bridge.SetAllowKeyGen checks security -> halt/unhalt -> orchestrator -> admin.
//   - P5-17: Bridge.SetOrchestratorInfo validates all 4 non-zero params (ErrForbiddenParam)
//     BEFORE checking Amount == 0 (ErrInvalidTokenOrAmount).
func TestP5_14_P5_17_SetAllowKeyGenAndSetOrchestratorInfoOrder(t *testing.T) {
	t.Parallel()
	c := NewContract(nil)
	ctx := newTestVmCtx(100, 1_700_000_000, nil)
	nonAdmin := makeAddr(2)

	// P5-14: Seed security initialized & unhalted bridge, but leave OrchestratorInfo uninitialized!
	si := abi_common.DefaultSecurityInfo(ctx.Params())
	si.Guardians = []types.Address{makeAddr(10), makeAddr(11), makeAddr(12), makeAddr(13), makeAddr(14)}
	si.GuardiansVotes = make([]types.Address, 5)
	if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
		t.Fatalf("SaveSecurityInfo: %v", err)
	}
	bi := DefaultBridgeInfo(ctx.Params())
	bi.Halted = false
	bi.UnhaltedAt = 0
	bi.UnhaltDurationInMomentums = 0
	if err := SaveBridgeInfo(ctx, bi); err != nil {
		t.Fatalf("SaveBridgeInfo: %v", err)
	}

	akgData, _ := ABI().PackMethod("SetAllowKeyGen", true)
	if _, err := execMethod(t, c, ctx, SelectorSetAllowKeyGen, &nom.AccountBlock{Address: nonAdmin, Data: akgData}); !errors.Is(err, vmerr.ErrOrchestratorNotInitialized) {
		t.Fatalf("P5-14 SetAllowKeyGen non-admin before orchestrator init: got %v, want ErrOrchestratorNotInitialized", err)
	}
	// Once OrchestratorInfo is initialized, non-admin hits ErrPermissionDenied!
	if err := SaveOrchestratorInfo(ctx, &OrchestratorInfo{
		WindowSize: 360, KeyGenThreshold: 15, ConfirmationsToFinality: 3, EstimatedMomentumTime: 10,
	}); err != nil {
		t.Fatalf("SaveOrchestratorInfo: %v", err)
	}
	if _, err := execMethod(t, c, ctx, SelectorSetAllowKeyGen, &nom.AccountBlock{Address: nonAdmin, Data: akgData}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("P5-14 SetAllowKeyGen non-admin after orchestrator init: got %v, want ErrPermissionDenied", err)
	}

	// P5-17: SetOrchestratorInfo validates all 4 non-zero params BEFORE Amount == 0!
	orchM, _ := c.GetMethod(SelectorSetOrchestratorInfo)
	zeroCases := []struct {
		name string
		w    uint64
		k, f uint32
		e    uint32
	}{
		{"zero_window", 0, 15, 3, 10},
		{"zero_threshold", 360, 0, 3, 10},
		{"zero_confirmations", 360, 15, 0, 10},
		{"zero_momentum_time", 360, 15, 3, 0},
	}
	for _, tc := range zeroCases {
		d, _ := ABI().PackMethod("SetOrchestratorInfo", tc.w, tc.k, tc.f, tc.e)
		blk := &nom.AccountBlock{
			Address: bi.Administrator, Amount: common.FromUint64(5), TokenStandard: types.ZnnTokenStandard, Data: d,
		}
		if err := orchM.ValidateSendBlock(blk); !errors.Is(err, vmerr.ErrForbiddenParam) {
			t.Fatalf("P5-17 SetOrchestratorInfo(%s, Amount>0) ValidateSendBlock: got %v, want ErrForbiddenParam", tc.name, err)
		}
		if _, err := orchM.ReceiveBlock(ctx, blk); !errors.Is(err, vmerr.ErrForbiddenParam) {
			t.Fatalf("P5-17 SetOrchestratorInfo(%s, Amount>0) ReceiveBlock: got %v, want ErrForbiddenParam", tc.name, err)
		}
	}
	// With all 4 params valid and Amount > 0 -> ErrInvalidTokenOrAmount!
	okParams, _ := ABI().PackMethod("SetOrchestratorInfo", uint64(360), uint32(15), uint32(3), uint32(10))
	if err := orchM.ValidateSendBlock(&nom.AccountBlock{
		Address: bi.Administrator, Amount: common.FromUint64(5), TokenStandard: types.ZnnTokenStandard, Data: okParams,
	}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("SetOrchestratorInfo(valid params, Amount>0): got %v, want ErrInvalidTokenOrAmount", err)
	}
}

// TestBridgeRedeemRequiresExactPairAndRedeemable pins the post-DynamicPlasmaSpork
// hardened Bridge.Redeem guard (matching bridge_swap Law 6):
//   - matching TokenStandard with changed TokenAddress returns ErrTokenNotFound
//     and leaves the unwrap request unredeemed;
//   - matching (TokenStandard, TokenAddress) with Redeemable=false returns
//     ErrTokenNotRedeemable and leaves the request unredeemed;
//   - restoring the exact matching redeemable pair succeeds and marks Redeemed=1.
func TestBridgeRedeemRequiresExactPairAndRedeemable(t *testing.T) {
	t.Parallel()

	c := NewContract(nil)
	ctx := newTestVmCtx(200, 1_700_000_000, nil)
	ctx.sporks[types.DynamicPlasmaSpork] = true
	bootstrapBridge(t, c, ctx, 0x57)

	user := makeAddr(0x61)
	zts := makeZTS(0x71)
	origAddr := "0x00000000000000000000000000000000000000aa"
	changedAddr := "0x00000000000000000000000000000000000000bb"
	txHash := makeHash(977)

	if err := SaveUnwrapTokenRequest(ctx, &UnwrapTokenRequest{
		RegistrationMomentumHeight: 100,
		NetworkClass:               1,
		ChainId:                    1,
		TransactionHash:            txHash,
		LogIndex:                   0,
		ToAddress:                  user,
		TokenAddress:               origAddr,
		TokenStandard:              zts,
		Amount:                     common.FromUint64(50),
	}); err != nil {
		t.Fatalf("SaveUnwrapTokenRequest: %v", err)
	}
	if err := ctx.AddBalance(zts, common.FromUint64(100)); err != nil {
		t.Fatalf("AddBalance: %v", err)
	}

	redeemData, _ := ABI().PackMethod("Redeem", txHash, uint32(0))
	redeemBlk := &nom.AccountBlock{Address: user, Data: redeemData}

	// 1. Address changed for same TokenStandard -> ErrTokenNotFound, request unchanged.
	if err := SaveNetworkInfo(ctx, &NetworkInfo{
		NetworkClass: 1,
		Id:           1,
		Name:         "eth",
		TokenPairs: []TokenPair{{
			TokenStandard: zts,
			TokenAddress:  changedAddr,
			Bridgeable:    true,
			Redeemable:    true,
			Owned:         false,
			RedeemDelay:   5,
		}},
	}); err != nil {
		t.Fatalf("SaveNetworkInfo(changedAddr): %v", err)
	}
	if _, err := execMethod(t, c, ctx, SelectorRedeem, redeemBlk); !errors.Is(err, vmerr.ErrTokenNotFound) {
		t.Fatalf("Redeem(changed TokenAddress) = %v, want ErrTokenNotFound", err)
	}
	req, err := GetUnwrapTokenRequest(ctx, txHash, 0)
	if err != nil || req.Redeemed != 0 {
		t.Fatalf("request after ErrTokenNotFound = (%+v, %v), want Redeemed=0", req, err)
	}

	// 2. Exact pair match with Redeemable=false -> ErrTokenNotRedeemable, request unchanged.
	if err := SaveNetworkInfo(ctx, &NetworkInfo{
		NetworkClass: 1,
		Id:           1,
		Name:         "eth",
		TokenPairs: []TokenPair{{
			TokenStandard: zts,
			TokenAddress:  origAddr,
			Bridgeable:    true,
			Redeemable:    false,
			Owned:         false,
			RedeemDelay:   5,
		}},
	}); err != nil {
		t.Fatalf("SaveNetworkInfo(unredeemable): %v", err)
	}
	if _, err := execMethod(t, c, ctx, SelectorRedeem, redeemBlk); !errors.Is(err, vmerr.ErrTokenNotRedeemable) {
		t.Fatalf("Redeem(Redeemable=false) = %v, want ErrTokenNotRedeemable", err)
	}
	req, err = GetUnwrapTokenRequest(ctx, txHash, 0)
	if err != nil || req.Redeemed != 0 {
		t.Fatalf("request after ErrTokenNotRedeemable = (%+v, %v), want Redeemed=0", req, err)
	}

	// 3. Exact pair match with Redeemable=true -> succeeds and marks Redeemed=1.
	if err := SaveNetworkInfo(ctx, &NetworkInfo{
		NetworkClass: 1,
		Id:           1,
		Name:         "eth",
		TokenPairs: []TokenPair{{
			TokenStandard: zts,
			TokenAddress:  origAddr,
			Bridgeable:    true,
			Redeemable:    true,
			Owned:         false,
			RedeemDelay:   5,
		}},
	}); err != nil {
		t.Fatalf("SaveNetworkInfo(redeemable): %v", err)
	}
	descs, err := execMethod(t, c, ctx, SelectorRedeem, redeemBlk)
	if err != nil || len(descs) != 1 || descs[0].Amount != common.FromUint64(50) {
		t.Fatalf("Redeem(exact redeemable pair) = (%+v, %v), want 1 payout descendant of 50", descs, err)
	}
	req, err = GetUnwrapTokenRequest(ctx, txHash, 0)
	if err != nil || req.Redeemed != 1 {
		t.Fatalf("request after valid Redeem = (%+v, %v), want Redeemed=1", req, err)
	}
}

// TestBridgeRemoveTokenPairZeroZTSParity verifies V-8 parity with go-zenon:
// RemoveTokenPair accepts types.ZeroTokenStandard on send admission (checking
// only IsHexAddress and Amount == 0), while SetTokenPair continues to reject
// types.ZeroTokenStandard with ErrForbiddenParam (issue #151).
func TestBridgeRemoveTokenPairZeroZTSParity(t *testing.T) {
	t.Parallel()
	c := NewContract(nil)
	ctx := newTestVmCtx(100, 1_700_000_000, nil)
	admin := DefaultBridgeInfo(ctx.Params()).Administrator
	nonAdmin := makeAddr(42)
	validAddr := "0x1111111111111111111111111111111111111111"

	rmMethod, ok := c.GetMethod(SelectorRemoveTokenPair)
	if !ok {
		t.Fatal("RemoveTokenPair method not registered")
	}
	setMethod, ok := c.GetMethod(SelectorSetTokenPair)
	if !ok {
		t.Fatal("SetTokenPair method not registered")
	}

	rmZeroZTS, err := ABI().PackMethod("RemoveTokenPair", NetworkClassEVM, uint32(1), types.ZeroTokenStandard, validAddr)
	if err != nil {
		t.Fatalf("PackMethod RemoveTokenPair(ZeroZTS): %v", err)
	}

	// 1. ValidateSendBlock MUST accept ZeroTokenStandard with Amount == 0 and valid hex address.
	sendBlk := &nom.AccountBlock{
		Address:       nonAdmin,
		ToAddress:     types.BridgeContract,
		TokenStandard: types.ZeroTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          append([]byte(nil), rmZeroZTS...),
	}
	if err := rmMethod.ValidateSendBlock(sendBlk); err != nil {
		t.Fatalf("RemoveTokenPair(ZeroZTS) ValidateSendBlock = %v, want nil", err)
	}
	if !bytes.Equal(sendBlk.Data, rmZeroZTS) {
		t.Fatalf("RemoveTokenPair(ZeroZTS) repacked data mismatch")
	}

	// 2. Invalid hex address and non-zero Amount must still be rejected on send.
	rmBadAddr, err := ABI().PackMethod("RemoveTokenPair", NetworkClassEVM, uint32(1), types.ZeroTokenStandard, "not-a-hex-address")
	if err != nil {
		t.Fatalf("PackMethod RemoveTokenPair(bad addr): %v", err)
	}
	if err := rmMethod.ValidateSendBlock(&nom.AccountBlock{
		Address: nonAdmin, Amount: common.ZeroUint256(), Data: rmBadAddr,
	}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("RemoveTokenPair(bad addr) ValidateSendBlock = %v, want ErrForbiddenParam", err)
	}
	if err := rmMethod.ValidateSendBlock(&nom.AccountBlock{
		Address: nonAdmin, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(1), Data: append([]byte(nil), rmZeroZTS...),
	}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("RemoveTokenPair(Amount>0) ValidateSendBlock = %v, want ErrInvalidTokenOrAmount", err)
	}

	// 3. ReceiveBlock handles ZeroTokenStandard normally: non-admin -> ErrPermissionDenied,
	// admin on unknown network -> ErrUnknownNetwork, admin on known network -> ErrTokenNotFound.
	if _, err := rmMethod.ReceiveBlock(ctx, sendBlk); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("RemoveTokenPair(ZeroZTS, non-admin) ReceiveBlock = %v, want ErrPermissionDenied", err)
	}
	adminSend := &nom.AccountBlock{
		Address:       admin,
		ToAddress:     types.BridgeContract,
		TokenStandard: types.ZeroTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          append([]byte(nil), rmZeroZTS...),
	}
	if _, err := rmMethod.ReceiveBlock(ctx, adminSend); !errors.Is(err, vmerr.ErrUnknownNetwork) {
		t.Fatalf("RemoveTokenPair(ZeroZTS, admin, unknown net) ReceiveBlock = %v, want ErrUnknownNetwork", err)
	}
	snData, err := ABI().PackMethod("SetNetwork", NetworkClassEVM, uint32(1), "Ethereum", validAddr, `{}`)
	if err != nil {
		t.Fatalf("PackMethod SetNetwork: %v", err)
	}
	if _, err := execMethod(t, c, ctx, SelectorSetNetwork, &nom.AccountBlock{Address: admin, Data: snData}); err != nil {
		t.Fatalf("SetNetwork: %v", err)
	}
	if _, err := rmMethod.ReceiveBlock(ctx, adminSend); !errors.Is(err, vmerr.ErrTokenNotFound) {
		t.Fatalf("RemoveTokenPair(ZeroZTS, admin, known net) ReceiveBlock = %v, want ErrTokenNotFound", err)
	}

	// 4. SetTokenPair MUST continue rejecting ZeroTokenStandard on send admission.
	setZeroZTS, err := ABI().PackMethod(
		"SetTokenPair",
		NetworkClassEVM, uint32(1), types.ZeroTokenStandard, validAddr,
		true, true, false, common.FromUint64(1), uint32(0), uint32(1), `{}`,
	)
	if err != nil {
		t.Fatalf("PackMethod SetTokenPair(ZeroZTS): %v", err)
	}
	if err := setMethod.ValidateSendBlock(&nom.AccountBlock{
		Address: admin, Amount: common.ZeroUint256(), Data: setZeroZTS,
	}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("SetTokenPair(ZeroZTS) ValidateSendBlock = %v, want ErrForbiddenParam", err)
	}
}

func TestBridgeWrapTokenFeeOverflowPolicy(t *testing.T) {
	t.Parallel()

	c := NewContract(nil)
	user := makeAddr(77)
	zts := makeZTS(77)
	maxU := common.MaxUint256()

	setupCtx := func(hardened bool) *testVmCtx {
		ctx := newTestVmCtx(10_000, 1_700_000_000, nil)
		if hardened {
			ctx.sporks[types.DynamicPlasmaSpork] = true
		}
		bi := DefaultBridgeInfo(ctx.Params())
		bi.Halted = false
		bi.CompressedTssECDSAPubKey = "02" + "1111111111111111111111111111111111111111111111111111111111111111"
		if err := SaveBridgeInfo(ctx, bi); err != nil {
			t.Fatalf("SaveBridgeInfo: %v", err)
		}
		si := abi_common.DefaultSecurityInfo(ctx.Params())
		si.Guardians = []types.Address{makeAddr(1), makeAddr(2), makeAddr(3), makeAddr(4), makeAddr(5)}
		si.GuardiansVotes = make([]types.Address, 5)
		if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
			t.Fatalf("SaveSecurityInfo: %v", err)
		}
		if err := SaveOrchestratorInfo(ctx, &OrchestratorInfo{
			WindowSize:              10,
			KeyGenThreshold:         1,
			ConfirmationsToFinality: 1,
			EstimatedMomentumTime:   10,
		}); err != nil {
			t.Fatalf("SaveOrchestratorInfo: %v", err)
		}
		if err := SaveNetworkInfo(ctx, &NetworkInfo{
			NetworkClass: NetworkClassEVM,
			Id:           1,
			Name:         "eth",
			TokenPairs: []TokenPair{{
				TokenStandard: zts,
				TokenAddress:  "0x1111111111111111111111111111111111111111",
				Bridgeable:    true,
				Redeemable:    true,
				Owned:         false,
				MinAmount:     common.FromUint64(1),
				FeePercentage: 1_000, // 10%
				RedeemDelay:   5,
			}},
		}); err != nil {
			t.Fatalf("SaveNetworkInfo: %v", err)
		}
		if err := SaveFeeTokenPair(ctx, &FeeTokenPair{
			TokenStandard:  zts,
			AccumulatedFee: maxU,
		}); err != nil {
			t.Fatalf("SaveFeeTokenPair: %v", err)
		}
		return ctx
	}

	wrapData, err := ABI().PackMethod("WrapToken", NetworkClassEVM, uint32(1), "0x2222222222222222222222222222222222222222")
	if err != nil {
		t.Fatalf("PackMethod WrapToken: %v", err)
	}
	blk := &nom.AccountBlock{
		Hash:          types.NewHash([]byte("wrap-overflow")),
		Address:       user,
		ToAddress:     types.BridgeContract,
		TokenStandard: zts,
		Amount:        common.FromUint64(100), // fee = 10
		Data:          wrapData,
	}

	// Both pre- and post-DynamicPlasmaSpork, AccumulatedFee wraps mod 2^256 (matching go-zenon PR #359).
	wantWrapped, _ := maxU.Add(common.FromUint64(10))
	for _, hardened := range []bool{false, true} {
		ctx := setupCtx(hardened)
		if _, err := execMethod(t, c, ctx, SelectorWrapToken, blk); err != nil {
			t.Fatalf("WrapToken fee overflow (hardened=%v) = %v, want wrap nil", hardened, err)
		}
		fp, err := GetFeeTokenPair(ctx, zts)
		if err != nil || fp.AccumulatedFee != wantWrapped {
			t.Fatalf("AccumulatedFee (hardened=%v) = (%s, %v), want %s", hardened, fp.AccumulatedFee, err, wantWrapped)
		}
	}
}
