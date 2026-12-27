package supervisor

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/liquidity"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/ptlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type parityVmCtx struct {
	addr          types.Address
	as            *chain.AccountStore
	frontier      *nom.Momentum
	params        *common.ProtocolParams
	sporks        map[types.Hash]bool
	statsProvider engine.EpochStatsProvider
}

func newParityVmCtx(addr types.Address, height, ts uint64, params *common.ProtocolParams) *parityVmCtx {
	if params == nil {
		params = common.AlphanetParams().WithGenesis(1_700_000_000, types.DefaultSporkAddress)
	}
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &parityVmCtx{
		addr:     addr,
		as:       chain.NewAccountStoreOverlay(addr, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: ts},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *parityVmCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *parityVmCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *parityVmCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *parityVmCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *parityVmCtx) Params() *common.ProtocolParams                { return c.params }
func (c *parityVmCtx) EpochStatsProvider() engine.EpochStatsProvider { return c.statsProvider }
func (c *parityVmCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *parityVmCtx) SporkMask() uint8                              { return 0 }
func (c *parityVmCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *parityVmCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *parityVmCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *parityVmCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *parityVmCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *parityVmCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *parityVmCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *parityVmCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(c.addr, to, zts, amount, data)
}

func TestGoZenonParity_BridgeRedeemQuirks(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams().WithGenesis(1_700_000_000, types.DefaultSporkAddress)
	contract := bridge.NewContract(params)
	redeemM, _ := contract.GetMethod(bridge.SelectorRedeem)

	// 1. Redeemable=false is NOT checked on Redeem, OR-matching pair.TokenAddress
	//    pays out pair.TokenStandard, and uint64 height subtraction wraps when
	//    frontier.Height < req.RegistrationMomentumHeight (go-zenon bridge.go:2038-2122).
	ctx := newParityVmCtx(types.BridgeContract, 10, 1_700_000_100, params)
	if err := bridge.SaveBridgeInfo(ctx, &bridge.BridgeInfo{
		Administrator:            newKP(1).addr,
		CompressedTssECDSAPubKey: "02" + "1111111111111111111111111111111111111111111111111111111111111111",
		Halted:                   false,
	}); err != nil {
		t.Fatalf("SaveBridgeInfo: %v", err)
	}
	if err := bridge.SaveOrchestratorInfo(ctx, &bridge.OrchestratorInfo{
		WindowSize:              10,
		KeyGenThreshold:         1,
		ConfirmationsToFinality: 1,
		EstimatedMomentumTime:   10,
	}); err != nil {
		t.Fatalf("SaveOrchestratorInfo: %v", err)
	}
	minG := params.Config().MinGuardians
	gList := make([]types.Address, minG)
	for i := range gList {
		gList[i] = newKP(byte(0x10 + i)).addr
	}
	if err := abi_common.SaveSecurityInfo(ctx, &abi_common.SecurityInfo{
		Guardians:      gList,
		GuardiansVotes: make([]types.Address, minG),
	}); err != nil {
		t.Fatalf("SaveSecurityInfo: %v", err)
	}

	pairZTS := types.QsrTokenStandard
	reqZTS := types.ZnnTokenStandard // differs from pairZTS, matched via || on TokenAddress!
	tokAddr := "0x1111111111111111111111111111111111111111"
	pairRaw, err := bridge.ABI().PackVariable("tokenPair",
		pairZTS, tokAddr, true, false /* Redeemable=false! */, false, /* Owned=false */
		common.FromUint64(1), uint32(0), uint32(5) /* RedeemDelay=5 */, "{}",
	)
	if err != nil {
		t.Fatalf("pack tokenPair: %v", err)
	}
	netRaw, err := bridge.ABI().PackVariable("networkInfo",
		uint32(2), uint32(1), "eth", "0xbridge", "{}", [][]byte{pairRaw},
	)
	if err != nil {
		t.Fatalf("pack networkInfo: %v", err)
	}
	nk := bridge.NetworkInfoKey(2, 1)
	if err := ctx.SetStorage(nk[:], netRaw); err != nil {
		t.Fatalf("set networkInfo: %v", err)
	}
	if err := ctx.AddBalance(pairZTS, common.FromUint64(1000)); err != nil {
		t.Fatalf("AddBalance: %v", err)
	}

	recipient := newKP(2).addr
	txHash := types.NewHash([]byte("parity-redeem-tx"))
	// RegistrationMomentumHeight = 20 > frontier.Height (10): uint64(10) - uint64(20) wraps >= 5!
	if err := bridge.SaveUnwrapTokenRequest(ctx, &bridge.UnwrapTokenRequest{
		RegistrationMomentumHeight: 20,
		NetworkClass:               2,
		ChainId:                    1,
		TransactionHash:            txHash,
		LogIndex:                   0,
		ToAddress:                  recipient,
		TokenAddress:               tokAddr,
		TokenStandard:              reqZTS,
		Amount:                     common.FromUint64(777),
		Signature:                  "sig",
	}); err != nil {
		t.Fatalf("SaveUnwrapTokenRequest: %v", err)
	}

	callData, err := bridge.ABI().PackMethod("Redeem", txHash, uint32(0))
	if err != nil {
		t.Fatalf("PackMethod Redeem: %v", err)
	}
	out, err := redeemM.ReceiveBlock(ctx, &nom.AccountBlock{
		Address:       recipient,
		ToAddress:     types.BridgeContract,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          callData,
	})
	if err != nil {
		t.Fatalf("Redeem failed = %v, want success matching go-zenon", err)
	}
	if len(out) != 1 || out[0].ToAddress != recipient || out[0].TokenStandard != pairZTS || out[0].Amount != common.FromUint64(777) {
		t.Fatalf("Redeem payout = %+v, want 777 of pair.TokenStandard (%s)", out, pairZTS)
	}
}

func TestGoZenonParity_ProposeAdminUint8ThresholdTruncation(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams().WithGenesis(1_700_000_000, types.DefaultSporkAddress)
	guardians := make([]types.Address, 512)
	votes := make([]types.Address, 512)
	for i := range guardians {
		var a types.Address
		a[0] = 0x01
		a[18] = byte(i >> 8)
		a[19] = byte(i)
		guardians[i] = a
	}
	candidate := newKP(0x33).addr

	// Pre-DynamicPlasma: uint8(512/2) = uint8(256) = 0 -> 1st guardian vote (> 0) elects candidate!
	bCtx := newParityVmCtx(types.BridgeContract, 50, 1_700_000_500, params)
	if err := bridge.SaveBridgeInfo(bCtx, &bridge.BridgeInfo{
		Administrator: types.ZeroAddress, // emergency mode
		Halted:        true,
	}); err != nil {
		t.Fatalf("SaveBridgeInfo: %v", err)
	}
	if err := abi_common.SaveSecurityInfo(bCtx, &abi_common.SecurityInfo{
		Guardians:      guardians,
		GuardiansVotes: append([]types.Address(nil), votes...),
	}); err != nil {
		t.Fatalf("SaveSecurityInfo bridge: %v", err)
	}
	bPropM, _ := bridge.NewContract(params).GetMethod(bridge.SelectorProposeAdministrator)
	propData, _ := bridge.ABI().PackMethod("ProposeAdministrator", candidate)
	if _, err := bPropM.ReceiveBlock(bCtx, &nom.AccountBlock{
		Address: guardians[0], ToAddress: types.BridgeContract,
		TokenStandard: types.ZnnTokenStandard, Data: propData,
	}); err != nil {
		t.Fatalf("Bridge.ProposeAdministrator pre-DP: %v", err)
	}
	bi, err := bridge.GetBridgeInfo(bCtx)
	if err != nil || bi.Administrator != candidate {
		t.Fatalf("Bridge pre-DP Administrator = %v (%v), want %s (uint8(256)==0 threshold)", bi, err, candidate)
	}

	// Post-DynamicPlasma: int threshold = 256 -> 1st vote does NOT elect candidate!
	bCtxPost := newParityVmCtx(types.BridgeContract, 50, 1_700_000_500, params)
	bCtxPost.sporks[types.DynamicPlasmaSpork] = true
	_ = bridge.SaveBridgeInfo(bCtxPost, &bridge.BridgeInfo{Administrator: types.ZeroAddress, Halted: true})
	_ = abi_common.SaveSecurityInfo(bCtxPost, &abi_common.SecurityInfo{
		Guardians:      guardians,
		GuardiansVotes: append([]types.Address(nil), votes...),
	})
	if _, err := bPropM.ReceiveBlock(bCtxPost, &nom.AccountBlock{
		Address: guardians[0], ToAddress: types.BridgeContract,
		TokenStandard: types.ZnnTokenStandard, Data: propData,
	}); err != nil {
		t.Fatalf("Bridge.ProposeAdministrator post-DP: %v", err)
	}
	if biPost, _ := bridge.GetBridgeInfo(bCtxPost); biPost.Administrator != types.ZeroAddress {
		t.Fatalf("Bridge post-DP Administrator = %s, want ZeroAddress after 1 of 512 votes", biPost.Administrator)
	}

	// Liquidity pre-DynamicPlasma: same uint8(512/2) == 0 threshold!
	lCtx := newParityVmCtx(types.LiquidityContract, 50, 1_700_000_500, params)
	if err := liquidity.SaveLiquidityInfo(lCtx, &liquidity.LiquidityInfo{
		Administrator: types.ZeroAddress,
		IsHalted:      true,
	}); err != nil {
		t.Fatalf("SaveLiquidityInfo: %v", err)
	}
	_ = abi_common.SaveSecurityInfo(lCtx, &abi_common.SecurityInfo{
		Guardians:      guardians,
		GuardiansVotes: append([]types.Address(nil), votes...),
	})
	lPropM, _ := liquidity.NewFullContract(params).GetMethod(liquidity.SelectorProposeAdministrator)
	lPropData, _ := liquidity.ABI().PackMethod("ProposeAdministrator", candidate)
	if _, err := lPropM.ReceiveBlock(lCtx, &nom.AccountBlock{
		Address: guardians[0], ToAddress: types.LiquidityContract,
		TokenStandard: types.ZnnTokenStandard, Data: lPropData,
	}); err != nil {
		t.Fatalf("Liquidity.ProposeAdministrator pre-DP: %v", err)
	}
	if li, _ := liquidity.GetLiquidityInfo(lCtx); li.Administrator != candidate {
		t.Fatalf("Liquidity pre-DP Administrator = %s, want %s", li.Administrator, candidate)
	}
}

func TestGoZenonParity_MathWrapTimeChallengeBIP340AndWithGenesisZeroSpork(t *testing.T) {
	t.Parallel()

	// 1. WithGenesis(ts, ZeroAddress) preserves ZeroAddress instead of substituting DefaultSporkAddress!
	zeroParams := common.AlphanetParams().WithGenesis(1_700_000_000, types.ZeroAddress)
	if got := zeroParams.SporkAddress(); got != types.ZeroAddress {
		t.Fatalf("WithGenesis(ZeroAddress).SporkAddress() = %s, want ZeroAddress", got)
	}

	// 2. pow.NextResourcePrice saturates at math.MaxUint64 on > MaxUint64 step-up (#159)!
	cur := uint64(math.MaxUint64)
	vars := pow.DefaultPlasmaVariables()
	gotPrice := pow.NextResourcePrice(cur, vars.FusedPlasmaTarget*2, vars.FusedPlasmaTarget, vars)
	if gotPrice != math.MaxUint64 {
		t.Fatalf("NextResourcePrice(MaxUint64 step-up) = %d, want MaxUint64 (%d)", gotPrice, uint64(math.MaxUint64))
	}

	// 3. Token.Burn, Plasma.CancelFuse, AddReward, and DepositQsr wrap modulo 2^256!
	params := common.AlphanetParams().WithGenesis(1_700_000_000, types.DefaultSporkAddress)
	tokCtx := newParityVmCtx(types.TokenContract, 10, 1_700_000_100, params)
	owner := newKP(0x41).addr
	zts := types.ZnnTokenStandard
	if err := token.SaveTokenInfo(tokCtx, &token.TokenInfo{
		Owner:         owner,
		TokenName:     "Zenon",
		TokenSymbol:   "ZNN",
		TokenDomain:   "zenon.network",
		TotalSupply:   common.FromUint64(5),
		MaxSupply:     common.FromUint64(3), // TotalSupply > MaxSupply / Burn > MaxSupply
		Decimals:      8,
		IsMintable:    false, // non-mintable decrements MaxSupply too!
		IsBurnable:    true,
		IsUtility:     true,
		TokenStandard: zts,
	}); err != nil {
		t.Fatalf("SaveTokenInfo: %v", err)
	}
	_ = tokCtx.AddBalance(zts, common.FromUint64(4))
	burnM, _ := token.NewContract(params).GetMethod(token.SelectorBurn)
	if _, err := burnM.ReceiveBlock(tokCtx, &nom.AccountBlock{
		Address: owner, ToAddress: types.TokenContract,
		TokenStandard: zts, Amount: common.FromUint64(4), Data: abi_common.PackTokenBurn(),
	}); err != nil {
		t.Fatalf("Token.Burn underflow should wrap mod 2^256 (go-zenon math.U256), got %v", err)
	}
	ti, _ := token.GetTokenInfo(tokCtx, zts)
	wantMax, _ := common.FromUint64(3).Sub(common.FromUint64(4))
	if ti.TotalSupply != common.FromUint64(1) || ti.MaxSupply != wantMax {
		t.Fatalf("Token.Burn supplies = (%s, %s), want (1, %s)", ti.TotalSupply, ti.MaxSupply, wantMax)
	}

	plCtx := newParityVmCtx(types.PlasmaContract, 100, 1_700_001_000, params)
	fuseID := types.NewHash([]byte("parity-fuse-id"))
	benef := newKP(0x42).addr
	fRaw, _ := plasma.ABI().PackVariable("fusionInfo", common.FromUint64(50), uint64(10), benef)
	fk := plasma.FusionInfoKey(owner, fuseID)
	_ = plCtx.SetStorage(fk[:], fRaw)
	faRaw, _ := plasma.ABI().PackVariable("fusedAmount", common.FromUint64(20))
	fak := plasma.FusedAmountKey(benef)
	_ = plCtx.SetStorage(fak[:], faRaw)
	_ = plCtx.AddBalance(types.QsrTokenStandard, common.FromUint64(50))
	cancelM, _ := plasma.NewContract(params, false).GetMethod(plasma.SelectorCancelFuse)
	cancelData, _ := plasma.ABI().PackMethod("CancelFuse", fuseID)
	if _, err := cancelM.ReceiveBlock(plCtx, &nom.AccountBlock{
		Address: owner, ToAddress: types.PlasmaContract,
		TokenStandard: types.ZnnTokenStandard, Data: cancelData,
	}); err != nil {
		t.Fatalf("Plasma.CancelFuse underflow should wrap mod 2^256, got %v", err)
	}

	maxU256 := common.MaxUint256()
	rewCtx := newParityVmCtx(types.PillarContract, 10, 1_700_000_100, params)
	if err := abi_common.AddReward(rewCtx, 0, owner, maxU256, common.ZeroUint256()); err != nil {
		t.Fatalf("AddReward 1: %v", err)
	}
	if err := abi_common.AddReward(rewCtx, 0, owner, common.FromUint64(2), common.ZeroUint256()); err != nil {
		t.Fatalf("AddReward wrap: %v", err)
	}
	if dep, _ := abi_common.GetRewardDeposit(rewCtx, owner); dep.Znn != common.FromUint64(1) {
		t.Fatalf("AddReward wrapped Znn = %s, want 1", dep.Znn)
	}

	// 4. TimeChallenge uint64 ChallengeStartHeight + delay addition overflow!
	tcCtx := newParityVmCtx(types.BridgeContract, 100, 1_700_000_100, params)
	ph := types.NewHash([]byte("tc-params"))
	_ = abi_common.SaveTimeChallengeInfo(tcCtx, &abi_common.TimeChallengeInfo{
		MethodName:           "ChangeAdministrator",
		ParamsHash:           ph,
		ChallengeStartHeight: math.MaxUint64 - 5,
	})
	// (MaxUint64 - 5) + 10 wraps to 4 < 100 -> challenge passes!
	challenged, err := abi_common.TimeChallenge(tcCtx, "ChangeAdministrator", ph, 10)
	if err != nil || challenged {
		t.Fatalf("TimeChallenge overflow = (challenged=%v, err=%v), want (false, nil)", challenged, err)
	}

	// 5. BIP-340 VerifyBIP340 rejects challenge hash e >= secp256k1.N!
	// Construct a valid point R = 1*G, P = 1*G and verify pre-spork BIP-340 signing & verification
	// (explicit e >= N rejection is covered in internal/crypto/bip340_test.go and test/cryptodiff).
	var skOne [32]byte
	skOne[31] = 1
	pub65, err := crypto.ScalarBaseMult(skOne)
	if err != nil {
		t.Fatalf("ScalarBaseMult: %v", err)
	}
	var xOnly [32]byte
	copy(xOnly[:], pub65[1:33])
	// Verify normal message signs & verifies cleanly.
	msg32 := sha256.Sum256([]byte("normal-bip340-msg"))
	var aux [32]byte
	sig64, err := crypto.SignBIP340(skOne[:], msg32[:], aux[:])
	if err != nil || !crypto.VerifyBIP340(xOnly[:], msg32[:], sig64[:]) {
		t.Fatalf("SignBIP340/VerifyBIP340 valid message failed: %v", err)
	}
}

func TestGoZenonParity_PillarRegisterLegacyWrapAndRevokeFixed15kRefund(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	params := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	pContract := pillar.NewContract(params)
	regLegM, _ := pContract.GetMethod(pillar.SelectorRegisterLegacy)
	revM, _ := pContract.GetMethod(pillar.SelectorRevoke)
	depQsrM, _ := pContract.GetMethod(pillar.SelectorDepositQsr)

	ctx := newParityVmCtx(types.PillarContract, 10, t0, params)
	owner := newKP(0x51).addr
	prod := newKP(0x52).addr
	rew := newKP(0x53).addr

	// Seed LegacyPillarEntry with PillarCount == 0!
	var secpPriv [32]byte
	secpPriv[31] = 7
	pub65, _ := crypto.ScalarBaseMult(secpPriv)
	pubStr := base64.StdEncoding.EncodeToString(pub65[:])
	body := "ZNN swap retrieve legacy pillar " + pubStr + " " + owner.String()
	hdr := "Zenon secp256k1 signature:"
	preimage := make([]byte, 0, 1+len(hdr)+1+len(body))
	preimage = append(preimage, byte(len(hdr)))
	preimage = append(preimage, hdr...)
	preimage = append(preimage, uint8(len(body)&0xff))
	preimage = append(preimage, body...)
	h1 := sha256.Sum256(preimage)
	digest := sha256.Sum256(h1[:])
	recSig, _ := crypto.SignRecoverable(digest[:], secpPriv[:])
	var btcSig [65]byte
	btcSig[0] = 31 + recSig[64]
	copy(btcSig[1:65], recSig[0:64])
	sigStr := base64.StdEncoding.EncodeToString(btcSig[:])
	comp33, _ := crypto.CompressPubkey(pub65[:])
	h160 := crypto.Hash160(comp33[:])
	keyID := types.Hash(sha256.Sum256(h160[:]))

	lpeZeroRaw, err := pillar.ABI().PackVariable("LegacyPillarEntry", uint8(0))
	if err != nil {
		t.Fatalf("pack LegacyPillarEntry(0): %v", err)
	}
	lpeKey := pillar.LegacyPillarEntryKey(keyID)
	if err := ctx.SetStorage(lpeKey[:], lpeZeroRaw); err != nil {
		t.Fatalf("SetStorage LegacyPillarEntry(0): %v", err)
	}
	qsr150k := common.FromUint64(15_000_000_000_000)
	reg15k := common.FromUint64(1_500_000_000_000)
	_, _ = depQsrM.ReceiveBlock(ctx, &nom.AccountBlock{
		Address: owner, TokenStandard: types.QsrTokenStandard, Amount: qsr150k, Data: abi_common.PackDepositQsr(),
	})
	regData, _ := pillar.ABI().PackMethod("RegisterLegacy", "LegZero", prod, rew, uint8(10), uint8(20), pubStr, sigStr)
	if _, err := regLegM.ReceiveBlock(ctx, &nom.AccountBlock{
		Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: reg15k, Data: regData,
	}); err != nil {
		t.Fatalf("RegisterLegacy with PillarCount=0 failed = %v, want uint8(0)->255 wrap", err)
	}
	lpe, err := pillar.GetLegacyPillarEntry(ctx, keyID)
	if err != nil || lpe.PillarCount != 255 {
		t.Fatalf("LegacyPillarEntry after uint8(0)-1 = (%+v, %v), want PillarCount=255", lpe, err)
	}

	// Mutate stored PillarInfo.Amount to 99,999 ZNN and advance into revocation window:
	// Revoke MUST refund fixed PillarRegisterZnnAmount (15,000 ZNN), matching go-zenon!
	_ = ctx.AddBalance(types.ZnnTokenStandard, common.FromUint64(9_999_900_000_000))
	pi, _ := pillar.GetPillarInfo(ctx, "LegZero")
	pi.Amount = common.FromUint64(9_999_900_000_000)
	_ = pillar.SavePillarInfo(ctx, pi)

	// Revocable window on Alphanet: (epochDuration*84) elapsed -> t0 + 84*86400 + 100
	ctx.frontier.TimestampUnix = t0 + 84*86400 + 100
	revData, _ := pillar.ABI().PackMethod("Revoke", "LegZero")
	revOut, err := revM.ReceiveBlock(ctx, &nom.AccountBlock{
		Address: owner, TokenStandard: types.ZnnTokenStandard, Data: revData,
	})
	if err != nil || len(revOut) != 1 || revOut[0].Amount != reg15k {
		t.Fatalf("Revoke refund = (%+v, %v), want fixed 15,000 ZNN (%s)", revOut, err, reg15k)
	}
}

func TestGoZenonParity_AccountPoolPruneAfterRollbackEvictsEmbeddedReceive(t *testing.T) {
	t.Parallel()

	h := newSupHarness(t, nil)
	m1 := h.commitGenesis(nil)
	m2 := h.commitCustomMomentum(m1.TimestampUnix+10, 1, 0, 0, nil)
	sendHash := types.NewHash([]byte("reorg-orphaned-send"))

	// Stage an uncommitted embedded ContractReceive in AccountPool referencing sendHash & acknowledging M2!
	embRecv := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeContractReceive,
		Height:               1,
		MomentumAcknowledged: m2.Identifier(),
		Address:              types.StakeContract,
		FromBlockHash:        sendHash,
	}
	embRecv.Hash = embRecv.ComputeHash()
	p := storage.NewPatch()
	if err := h.ap.ForceAddAccountBlockTransaction(&chain.AccountBlockTransaction{
		Block:   embRecv,
		Changes: p,
	}); err != nil {
		t.Fatalf("ForceAddAccountBlockTransaction(embRecv): %v", err)
	}
	if len(h.ap.GetUncommittedAccountBlocksByAddress(types.StakeContract)) != 1 {
		t.Fatalf("expected 1 staged StakeContract receive before rollback")
	}

	// Pop M2 back to M1 -> PruneAfterRollbackDeferred MUST evict embRecv (both orphaned FromBlockHash and MomentumAcknowledged)!
	if err := h.mp.Pop(); err != nil {
		t.Fatalf("mp.Pop(): %v", err)
	}
	if got := h.ap.GetUncommittedAccountBlocksByAddress(types.StakeContract); len(got) != 0 {
		t.Fatalf("stale embedded ContractReceive survived rollback: %+v", got)
	}
}

type stubEpochStatsProvider struct {
	ticker      election.Ticker
	stats       map[uint64]*engine.EpochStats
	delegations map[uint64]map[string]*engine.PillarDelegationDetail
}

func (s *stubEpochStatsProvider) EpochTicker() election.Ticker { return s.ticker }
func (s *stubEpochStatsProvider) GetPillarWeights(*chain.MomentumStore) (map[string]common.Uint256, error) {
	return nil, nil
}
func (s *stubEpochStatsProvider) EpochStats(_ *chain.MomentumStore, epoch uint64) (*engine.EpochStats, error) {
	return s.stats[epoch], nil
}
func (s *stubEpochStatsProvider) GetPillarDelegationsByEpoch(_ *chain.MomentumStore, epoch uint64) (map[string]*engine.PillarDelegationDetail, error) {
	return s.delegations[epoch], nil
}

// TestConsensusHardeningSpork_PostActivationParity verifies that once
// DynamicPlasmaSpork activates IsConsensusHardeningEnforced(ctx), go-zenon-v1
// enforces every 0.0.11 consensus-hardening fix identically to go-zenon (#167).
func TestConsensusHardeningSpork_PostActivationParity(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	params := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	bContract := bridge.NewContract(params)

	newPostSporkCtx := func(addr types.Address, height, ts uint64) *parityVmCtx {
		ctx := newParityVmCtx(addr, height, ts, params)
		ctx.sporks[types.DynamicPlasmaSpork] = true
		return ctx
	}

	// 1. #151: Bridge.RemoveTokenPair rejects ZeroTokenStandard on both send and receive.
	remData, err := bridge.ABI().PackMethod(
		"RemoveTokenPair",
		uint32(1),
		uint32(1),
		types.ZeroTokenStandard,
		"0x1111111111111111111111111111111111111111",
	)
	if err != nil {
		t.Fatal(err)
	}
	sendRemBlk := &nom.AccountBlock{
		Address:       newKP(1).addr,
		ToAddress:     types.BridgeContract,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          remData,
	}
	if err := checkSporkGatedSendRules(sendRemBlk); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("checkSporkGatedSendRules(RemoveTokenPair ZeroZTS) = %v, want ErrForbiddenParam", err)
	}
	remM, _ := bContract.GetMethod(bridge.SelectorRemoveTokenPair)
	if _, err := remM.ReceiveBlock(newPostSporkCtx(types.BridgeContract, 10, t0+100), sendRemBlk); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("RemoveTokenPair.ReceiveBlock(ZeroZTS) post-spork = %v, want ErrForbiddenParam", err)
	}

	// 2. #156: UpdateWrapRequest & UnwrapToken reject > 88-char signature strings in ReceiveBlock.
	longSig := base64.StdEncoding.EncodeToString(make([]byte, 65)) + strings.Repeat("\n", 8)
	updM, _ := bContract.GetMethod(bridge.SelectorUpdateWrapRequest)
	updData, _ := bridge.ABI().PackMethod("UpdateWrapRequest", types.NewHash([]byte("w1")), longSig)
	if _, err := updM.ReceiveBlock(newPostSporkCtx(types.BridgeContract, 10, t0+100), &nom.AccountBlock{
		Address: newKP(1).addr, ToAddress: types.BridgeContract, TokenStandard: types.ZnnTokenStandard, Data: updData,
	}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("UpdateWrapRequest.ReceiveBlock(longSig) post-spork = %v, want ErrInvalidECDSASignature", err)
	}
	unwM, _ := bContract.GetMethod(bridge.SelectorUnwrapToken)
	unwData, _ := bridge.ABI().PackMethod(
		"UnwrapToken",
		uint32(1), uint32(1), types.NewHash([]byte("u1")), uint32(0),
		newKP(2).addr, "0x1111111111111111111111111111111111111111", common.FromUint64(100), longSig,
	)
	if _, err := unwM.ReceiveBlock(newPostSporkCtx(types.BridgeContract, 10, t0+100), &nom.AccountBlock{
		Address: newKP(1).addr, ToAddress: types.BridgeContract, TokenStandard: types.ZnnTokenStandard, Data: unwData,
	}); !errors.Is(err, vmerr.ErrInvalidECDSASignature) {
		t.Fatalf("UnwrapToken.ReceiveBlock(longSig) post-spork = %v, want ErrInvalidECDSASignature", err)
	}

	// 3. #154 & #155: Bridge.Redeem enforces && pair match, Redeemable, and safe height delta.
	seedReadyBridge := func(ctx *parityVmCtx, pairZTS types.ZenonTokenStandard, tokAddr string, redeemable bool) {
		_ = bridge.SaveBridgeInfo(ctx, &bridge.BridgeInfo{
			Administrator:            newKP(1).addr,
			CompressedTssECDSAPubKey: "02" + "1111111111111111111111111111111111111111111111111111111111111111",
		})
		_ = bridge.SaveOrchestratorInfo(ctx, &bridge.OrchestratorInfo{
			WindowSize: 10, KeyGenThreshold: 1, ConfirmationsToFinality: 1, EstimatedMomentumTime: 10,
		})
		minG := params.Config().MinGuardians
		gList := make([]types.Address, minG)
		for i := range gList {
			gList[i] = newKP(byte(0x10 + i)).addr
		}
		_ = abi_common.SaveSecurityInfo(ctx, &abi_common.SecurityInfo{
			Guardians: gList, GuardiansVotes: make([]types.Address, minG),
		})
		pairRaw, _ := bridge.ABI().PackVariable("tokenPair",
			pairZTS, tokAddr, true, redeemable, false, common.FromUint64(1), uint32(0), uint32(5), "{}",
		)
		netRaw, _ := bridge.ABI().PackVariable("networkInfo",
			uint32(2), uint32(1), "eth", "0xbridge", "{}", [][]byte{pairRaw},
		)
		nk := bridge.NetworkInfoKey(2, 1)
		_ = ctx.SetStorage(nk[:], netRaw)
		_ = ctx.AddBalance(pairZTS, common.FromUint64(1000))
	}

	redeemM, _ := bContract.GetMethod(bridge.SelectorRedeem)
	tokAddr := "0x1111111111111111111111111111111111111111"
	txHash := types.NewHash([]byte("post-spork-redeem"))
	redeemCall, _ := bridge.ABI().PackMethod("Redeem", txHash, uint32(0))
	recipient := newKP(3).addr

	// 3a. Mismatched ZTS with same TokenAddress -> ErrTokenNotFound under && match.
	ctxAnd := newPostSporkCtx(types.BridgeContract, 20, t0+200)
	seedReadyBridge(ctxAnd, types.QsrTokenStandard, tokAddr, true)
	_ = bridge.SaveUnwrapTokenRequest(ctxAnd, &bridge.UnwrapTokenRequest{
		RegistrationMomentumHeight: 10, NetworkClass: 2, ChainId: 1, TransactionHash: txHash,
		ToAddress: recipient, TokenAddress: tokAddr, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(100),
	})
	if _, err := redeemM.ReceiveBlock(ctxAnd, &nom.AccountBlock{
		Address: recipient, ToAddress: types.BridgeContract, TokenStandard: types.ZnnTokenStandard, Data: redeemCall,
	}); !errors.Is(err, vmerr.ErrTokenNotFound) {
		t.Fatalf("Redeem && mismatch post-spork = %v, want ErrTokenNotFound", err)
	}

	// 3b. Redeemable=false -> ErrTokenNotRedeemable.
	ctxNotRed := newPostSporkCtx(types.BridgeContract, 20, t0+200)
	seedReadyBridge(ctxNotRed, types.ZnnTokenStandard, tokAddr, false)
	_ = bridge.SaveUnwrapTokenRequest(ctxNotRed, &bridge.UnwrapTokenRequest{
		RegistrationMomentumHeight: 10, NetworkClass: 2, ChainId: 1, TransactionHash: txHash,
		ToAddress: recipient, TokenAddress: tokAddr, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(100),
	})
	if _, err := redeemM.ReceiveBlock(ctxNotRed, &nom.AccountBlock{
		Address: recipient, ToAddress: types.BridgeContract, TokenStandard: types.ZnnTokenStandard, Data: redeemCall,
	}); !errors.Is(err, vmerr.ErrTokenNotRedeemable) {
		t.Fatalf("Redeem Redeemable=false post-spork = %v, want ErrTokenNotRedeemable", err)
	}

	// 3c. frontier.Height < RegistrationMomentumHeight -> ErrInvalidRedeemPeriod.
	ctxUnder := newPostSporkCtx(types.BridgeContract, 5, t0+200)
	seedReadyBridge(ctxUnder, types.ZnnTokenStandard, tokAddr, true)
	_ = bridge.SaveUnwrapTokenRequest(ctxUnder, &bridge.UnwrapTokenRequest{
		RegistrationMomentumHeight: 10, NetworkClass: 2, ChainId: 1, TransactionHash: txHash,
		ToAddress: recipient, TokenAddress: tokAddr, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(100),
	})
	if _, err := redeemM.ReceiveBlock(ctxUnder, &nom.AccountBlock{
		Address: recipient, ToAddress: types.BridgeContract, TokenStandard: types.ZnnTokenStandard, Data: redeemCall,
	}); !errors.Is(err, vmerr.ErrInvalidRedeemPeriod) {
		t.Fatalf("Redeem height underflow post-spork = %v, want ErrInvalidRedeemPeriod", err)
	}

	// 4. #160: Token.Burn, Plasma.CancelFuse, DepositQsr, and AddReward reject underflow/overflow.
	owner := newKP(0x41).addr
	tokCtx := newPostSporkCtx(types.TokenContract, 10, t0+100)
	_ = token.SaveTokenInfo(tokCtx, &token.TokenInfo{
		Owner: owner, TokenName: "Zenon", TokenSymbol: "ZNN", TokenDomain: "zenon.network",
		TotalSupply: common.FromUint64(5), MaxSupply: common.FromUint64(3), Decimals: 8,
		IsMintable: false, IsBurnable: true, IsUtility: true, TokenStandard: types.ZnnTokenStandard,
	})
	burnM, _ := token.NewContract(params).GetMethod(token.SelectorBurn)
	if _, err := burnM.ReceiveBlock(tokCtx, &nom.AccountBlock{
		Address: owner, ToAddress: types.TokenContract, TokenStandard: types.ZnnTokenStandard,
		Amount: common.FromUint64(4), Data: abi_common.PackTokenBurn(),
	}); !errors.Is(err, vmerr.ErrTokenInvalidAmount) {
		t.Fatalf("Token.Burn supply underflow post-spork = %v, want ErrTokenInvalidAmount", err)
	}

	plCtx := newPostSporkCtx(types.PlasmaContract, 100, t0+1000)
	fuseID := types.NewHash([]byte("post-fuse-id"))
	benef := newKP(0x42).addr
	fRaw, _ := plasma.ABI().PackVariable("fusionInfo", common.FromUint64(50), uint64(10), benef)
	fk := plasma.FusionInfoKey(owner, fuseID)
	_ = plCtx.SetStorage(fk[:], fRaw)
	faRaw, _ := plasma.ABI().PackVariable("fusedAmount", common.FromUint64(20))
	fak := plasma.FusedAmountKey(benef)
	_ = plCtx.SetStorage(fak[:], faRaw)
	cancelM, _ := plasma.NewContract(params, true).GetMethod(plasma.SelectorCancelFuse)
	cancelData, _ := plasma.ABI().PackMethod("CancelFuse", fuseID)
	if _, err := cancelM.ReceiveBlock(plCtx, &nom.AccountBlock{
		Address: owner, ToAddress: types.PlasmaContract, TokenStandard: types.ZnnTokenStandard, Data: cancelData,
	}); !errors.Is(err, vmerr.ErrInsufficientBalance) {
		t.Fatalf("Plasma.CancelFuse underflow post-spork = %v, want ErrInsufficientBalance", err)
	}

	rewCtx := newPostSporkCtx(types.PillarContract, 10, t0+100)
	_ = abi_common.SaveQsrDeposit(rewCtx, owner, common.MaxUint256())
	depQsrM, _ := pillar.NewContract(params).GetMethod(pillar.SelectorDepositQsr)
	if _, err := depQsrM.ReceiveBlock(rewCtx, &nom.AccountBlock{
		Address: owner, ToAddress: types.PillarContract, TokenStandard: types.QsrTokenStandard,
		Amount: common.FromUint64(1), Data: abi_common.PackDepositQsr(),
	}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("DepositQsr uint256 overflow post-spork = %v, want ErrInvalidTokenOrAmount", err)
	}
	_ = abi_common.AddReward(rewCtx, 0, owner, common.MaxUint256(), common.ZeroUint256())
	if err := abi_common.AddReward(rewCtx, 0, owner, common.FromUint64(1), common.ZeroUint256()); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("AddReward deposit ZNN overflow post-spork = %v, want ErrInvalidTokenOrAmount", err)
	}
	// History-only QSR overflow must fail BEFORE mutating RewardDeposit.
	histOnlyAddr := newKP(0x49).addr
	_ = abi_common.SaveRewardDepositHistory(rewCtx, &abi_common.RewardDepositHistory{
		Address: histOnlyAddr, Epoch: 3, Znn: common.ZeroUint256(), Qsr: common.MaxUint256(),
	})
	if err := abi_common.AddReward(rewCtx, 3, histOnlyAddr, common.ZeroUint256(), common.FromUint64(1)); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("AddReward history-only QSR overflow post-spork = %v, want ErrInvalidTokenOrAmount", err)
	}
	if depAfter, _ := abi_common.GetRewardDeposit(rewCtx, histOnlyAddr); !depAfter.Qsr.IsZero() {
		t.Fatalf("AddReward mutated RewardDeposit.Qsr (%s) before history overflow rejection", depAfter.Qsr)
	}

	// 5. #161: RegisterLegacy rejects PillarCount == 0 with ErrNotEnoughSlots.
	legCtx := newPostSporkCtx(types.PillarContract, 10, t0+100)
	var secpPriv [32]byte
	secpPriv[31] = 7
	pub65, _ := crypto.ScalarBaseMult(secpPriv)
	pubStr := base64.StdEncoding.EncodeToString(pub65[:])
	body := "ZNN swap retrieve legacy pillar " + pubStr + " " + owner.String()
	hdr := "Zenon secp256k1 signature:"
	preimage := append([]byte{byte(len(hdr))}, hdr...)
	preimage = append(preimage, uint8(len(body)&0xff))
	preimage = append(preimage, body...)
	h1 := sha256.Sum256(preimage)
	digest := sha256.Sum256(h1[:])
	recSig, _ := crypto.SignRecoverable(digest[:], secpPriv[:])
	var btcSig [65]byte
	btcSig[0] = 31 + recSig[64]
	copy(btcSig[1:65], recSig[0:64])
	sigStr := base64.StdEncoding.EncodeToString(btcSig[:])
	comp33, _ := crypto.CompressPubkey(pub65[:])
	h160 := crypto.Hash160(comp33[:])
	keyID := types.Hash(sha256.Sum256(h160[:]))
	lpeZeroRaw, _ := pillar.ABI().PackVariable("LegacyPillarEntry", uint8(0))
	lpeKey := pillar.LegacyPillarEntryKey(keyID)
	_ = legCtx.SetStorage(lpeKey[:], lpeZeroRaw)
	_ = abi_common.SaveQsrDeposit(legCtx, owner, common.FromUint64(15_000_000_000_000))
	regLegM, _ := pillar.NewContract(params).GetMethod(pillar.SelectorRegisterLegacy)
	regData, _ := pillar.ABI().PackMethod("RegisterLegacy", "LegPost", newKP(0x52).addr, newKP(0x53).addr, uint8(0), uint8(0), pubStr, sigStr)
	if _, err := regLegM.ReceiveBlock(legCtx, &nom.AccountBlock{
		Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(1_500_000_000_000), Data: regData,
	}); !errors.Is(err, vmerr.ErrNotEnoughSlots) {
		t.Fatalf("RegisterLegacy(PillarCount=0) post-spork = %v, want ErrNotEnoughSlots", err)
	}

	// 6. #162: TimeChallenge rejects uint64 ChallengeStartHeight + delay overflow.
	tcCtx := newPostSporkCtx(types.BridgeContract, 100, t0+100)
	ph := types.NewHash([]byte("tc-post"))
	_ = abi_common.SaveTimeChallengeInfo(tcCtx, &abi_common.TimeChallengeInfo{
		MethodName: "ChangeAdministrator", ParamsHash: ph, ChallengeStartHeight: math.MaxUint64 - 5,
	})
	if _, err := abi_common.TimeChallenge(tcCtx, "ChangeAdministrator", ph, 10); !errors.Is(err, vmerr.ErrTimeChallengeNotDue) {
		t.Fatalf("TimeChallenge overflow post-spork = %v, want ErrTimeChallengeNotDue", err)
	}

	// 7. #163: PTLC VerifyWitnessWithMode exercises strict BIP-340 verification & error precedence.
	vecPK, _ := hex.DecodeString("F9308A019258C31049344F85F89D5229B531C845836F99B08601F113BCE036F9")
	var vecMsg [32]byte
	vecSig, _ := hex.DecodeString("E907831F80848D1069A5371B402410364BDF1C5F8307B0084C55F1CE2DCA821525F66A4A85EA8B71E482A74F382D2CE5EBEEE8FDB2172F477DF4900D310536C0")
	if err := ptlc.VerifyWitnessWithMode(ptlc.PointTypeBIP340, vecPK, vecMsg, vecSig, true); err != nil {
		t.Fatalf("VerifyWitnessWithMode(strict=true) = %v, want nil", err)
	}
	badSigRGeP, _ := hex.DecodeString("FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEFFFFFC2F69E89B4C5564D00349106B8497785DD7D1D713A8AE82B32FA79D5F7FC407D39B")
	badPubKey, _ := hex.DecodeString("EEFDEA4CDB677750A420FEE807EACF21EB9898AE79B9768766E4FAA04A2D4A34")
	if err := ptlc.VerifyWitnessWithMode(ptlc.PointTypeBIP340, badPubKey, vecMsg, badSigRGeP, true); !errors.Is(err, vmerr.ErrInvalidPointSignature) {
		t.Fatalf("VerifyWitnessWithMode(r>=p + invalid lock) = %v, want ErrInvalidPointSignature", err)
	}

	// 8. #165: Pillar.Update refunds exact toGive to RewardWithdrawAddress when delegation
	//    detail is absent or nil post-spork, and aligns nil EpochStats failure class.
	delPerMom, prodPerMom := params.PillarRewardPerMomentum(0)
	del10, _ := delPerMom.Mul(common.FromUint64(10))
	prod10, _ := prodPerMom.Mul(common.FromUint64(10))
	wantEpochTotal, _ := del10.Add(prod10)
	updPillarM, _ := pillar.NewContract(params).GetMethod(pillar.SelectorUpdate)

	for _, tc := range []struct {
		name        string
		delegations map[string]*engine.PillarDelegationDetail
	}{
		{"missing_key", map[string]*engine.PillarDelegationDetail{}},
		{"nil_entry", map[string]*engine.PillarDelegationDetail{"SoloPillar": nil}},
	} {
		for _, enforced := range []bool{false, true} {
			uCtx := newParityVmCtx(types.PillarContract, 500, t0+86400+3600+10, params)
			uCtx.sporks[types.DynamicPlasmaSpork] = enforced
			uCtx.statsProvider = &stubEpochStatsProvider{
				ticker: election.NewTicker(t0),
				stats: map[uint64]*engine.EpochStats{
					0: {
						Epoch:       0,
						TotalWeight: common.FromUint64(1000),
						Pillars: map[string]*engine.PillarEpochStat{
							"SoloPillar": {
								Name:             "SoloPillar",
								ProducedBlockNum: 10,
								ExpectedBlockNum: 10,
								Weight:           common.FromUint64(1000),
							},
						},
					},
				},
				delegations: map[uint64]map[string]*engine.PillarDelegationDetail{
					0: tc.delegations,
				},
			}
			rewAddr := newKP(0x66).addr
			_ = pillar.SavePillarInfo(uCtx, &pillar.PillarInfo{
				Name:                         "SoloPillar",
				BlockProducingAddress:        newKP(0x65).addr,
				RewardWithdrawAddress:        rewAddr,
				StakeAddress:                 owner,
				Amount:                       common.FromUint64(1_500_000_000_000),
				RegistrationTime:             int64(t0),
				GiveBlockRewardPercentage:    100,
				GiveDelegateRewardPercentage: 100,
				PillarType:                   pillar.PillarTypeNormal,
			})
			if _, err := updPillarM.ReceiveBlock(uCtx, &nom.AccountBlock{
				Address: owner, ToAddress: types.PillarContract, TokenStandard: types.ZnnTokenStandard, Data: abi_common.PackUpdate(),
			}); err != nil {
				t.Fatalf("Pillar.Update(%s, enforced=%v): %v", tc.name, enforced, err)
			}
			dep, _ := abi_common.GetRewardDeposit(uCtx, rewAddr)
			hist, _ := abi_common.GetRewardDepositHistory(uCtx, rewAddr, 0)
			if !enforced {
				if !dep.Znn.IsZero() || !hist.Znn.IsZero() {
					t.Fatalf("pre-spork (%s) expected 0 ZNN deposit/history, got dep=%s hist=%s", tc.name, dep.Znn, hist.Znn)
				}
			} else {
				if dep.Znn != wantEpochTotal || hist.Znn != wantEpochTotal {
					t.Fatalf("post-spork (%s) expected exact %s in deposit (%s) and history (%s)", tc.name, wantEpochTotal, dep.Znn, hist.Znn)
				}
			}
		}
	}

	// Nil EpochStats: pre-spork returns vmerr.InternalError (fatal, matching v0.0.10.x);
	// post-spork returns a plain non-internal rollback error (matching go-zenon).
	for _, enforced := range []bool{false, true} {
		nilCtx := newParityVmCtx(types.PillarContract, 500, t0+86400+3600+10, params)
		nilCtx.sporks[types.DynamicPlasmaSpork] = enforced
		nilCtx.statsProvider = &stubEpochStatsProvider{
			ticker: election.NewTicker(t0),
			stats:  map[uint64]*engine.EpochStats{0: nil},
		}
		_, err := updPillarM.ReceiveBlock(nilCtx, &nom.AccountBlock{
			Address: owner, ToAddress: types.PillarContract, TokenStandard: types.ZnnTokenStandard, Data: abi_common.PackUpdate(),
		})
		if err == nil {
			t.Fatalf("nil EpochStats (enforced=%v) expected error, got nil", enforced)
		}
		if !enforced && !vmerr.IsInternalError(err) {
			t.Fatalf("pre-spork nil EpochStats expected InternalError, got %v", err)
		}
		if enforced && vmerr.IsInternalError(err) {
			t.Fatalf("post-spork nil EpochStats expected non-internal rollback error, got %v", err)
		}
	}
}

// TestExecuteMomentumOversizedExecProtoIsBodyDeliveryError verifies that a v2
// momentum whose executed AccountBlocks exceed MaxMomentumContentBytes fails
// with ErrMContentTooBig wrapped as an uncommitted-body delivery error so
// ReorgManager does not blacklist a valid canonical momentum hash.
func TestExecuteMomentumOversizedExecProtoIsBodyDeliveryError(t *testing.T) {
	t.Parallel()

	alice := newKP(0x31)
	bob := newKP(0x32)

	baseParams := common.AlphanetParams().WithGenesis(1_700_000_000, [20]byte(newKP(0x99).addr))
	h := newSupHarness(t, baseParams)
	gen := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.ZnnTokenStandard, common.FromUint64(1_000_000_000))
		// Fuse 20 QSR for alice so the user send executes without PoW.
		fKey := plasma.FusedAmountKey(alice.addr)
		fVal := common.FromUint64(2_000_000_000).ToBytes32()
		if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(fKey[:], fVal[:]); err != nil {
			t.Fatalf("seed fusedAmount: %v", err)
		}
		// Activate DynamicPlasmaSpork at height 1 so v2 momentum executes post-DP.
		seedSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 1)
	})

	// Commit m2 (v1, height 2) so DynamicPlasmaSpork (EnforcementHeight=1) is
	// enforced at parent m2 (height 2) and m3 (height 3) MUST be v2.
	m2 := h.commitCustomMomentum(gen.TimestampUnix+10, 1, 0, 0, nil)

	// Build a valid post-DP user send whose wire proto omits BasePlasma/UsedPlasma.
	send := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Height:               1,
		Amount:               common.FromUint64(10),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
		MomentumAcknowledged: m2.Identifier(),
	}
	signAB(send, alice)

	wireRaw, err := send.SerializeProto()
	if err != nil {
		t.Fatalf("SerializeProto(wire): %v", err)
	}
	// Cap right at len(wireRaw)+1: passes the upfront wire-size check in VerifyMomentum,
	// then fails the post-execution serialized proto check once execution populates
	// BasePlasma, UsedPlasma, and FusedPlasma.
	tightParams, err := baseParams.With(func(c *common.ProtocolParamsConfig) {
		c.MaxMomentumContentBytes = len(wireRaw) + 1
	})
	if err != nil {
		t.Fatalf("With(MaxMomentumContentBytes): %v", err)
	}

	parentView := h.nomStore.AcquireView()
	defer parentView.Release()
	parentMS := chain.NewMomentumStoreReader(parentView, nil, nil, nil)

	m3 := &nom.Momentum{
		Version:         tightParams.Config().MomentumVersionV2,
		ChainIdentifier: 1,
		Height:          3,
		TimestampUnix:   m2.TimestampUnix + 10,
		PreviousHash:    m2.Hash,
		Content:         nom.NewMomentumContent([]*nom.AccountBlock{send}),
		NextFusionPrice: 1000,
		NextWorkPrice:   1000,
	}
	signMom(m3, h.producer)

	mvm := NewMomentumVM(NewSupervisor(SupervisorConfig{Params: tightParams}))
	_, execErr := mvm.ApplyMomentum(parentMS, &nom.DetailedMomentum{
		Momentum:      m3,
		AccountBlocks: []*nom.AccountBlock{send},
	}, ApplyMomentumOptions{
		NowUnix: m2.TimestampUnix + 10,
	})
	if !errors.Is(execErr, vmerr.ErrMContentTooBig) {
		t.Fatalf("ApplyMomentum oversized executed proto = %v, want ErrMContentTooBig", execErr)
	}
	if !vmerr.IsBodyDeliveryError(execErr) {
		t.Fatalf("ApplyMomentum oversized executed proto error %v must satisfy IsBodyDeliveryError", execErr)
	}
}

// TestApplyMomentumInflatedWireDerivedPlasmaAcceptedWhenExecutedFits is the
// inverse of TestExecuteMomentumOversizedExecProtoIsBodyDeliveryError (M1):
// incoming BasePlasma/TotalPlasma are not hash-committed and are recomputed
// during execution, so inflated wire varints that push wire SerializeProto()
// over MaxMomentumContentBytes MUST still be accepted when the canonical
// post-execution proto fits.
func TestApplyMomentumInflatedWireDerivedPlasmaAcceptedWhenExecutedFits(t *testing.T) {
	t.Parallel()

	alice := newKP(0x33)
	bob := newKP(0x34)

	baseParams := common.AlphanetParams().WithGenesis(1_700_000_000, [20]byte(newKP(0x99).addr))
	h := newSupHarness(t, baseParams)
	gen := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.ZnnTokenStandard, common.FromUint64(1_000_000_000))
		fKey := plasma.FusedAmountKey(alice.addr)
		fVal := common.FromUint64(2_000_000_000).ToBytes32()
		if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(fKey[:], fVal[:]); err != nil {
			t.Fatalf("seed fusedAmount: %v", err)
		}
		seedSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 1)
	})
	m2 := h.commitCustomMomentum(gen.TimestampUnix+10, 1, 0, 0, nil)

	send := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Height:               1,
		Amount:               common.FromUint64(10),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
		MomentumAcknowledged: m2.Identifier(),
	}
	signAB(send, alice)

	// First execute with generous cap to discover exact canonical executed proto size.
	parentView := h.nomStore.AcquireView()
	defer parentView.Release()
	parentMS := chain.NewMomentumStoreReader(parentView, nil, nil, nil)

	probeMom := &nom.Momentum{
		Version:         baseParams.Config().MomentumVersionV2,
		ChainIdentifier: 1,
		Height:          3,
		TimestampUnix:   m2.TimestampUnix + 10,
		PreviousHash:    m2.Hash,
		Content:         nom.NewMomentumContent([]*nom.AccountBlock{send}),
		NextFusionPrice: 1000,
		NextWorkPrice:   1000,
	}
	signMom(probeMom, h.producer)

	probeMVM := NewMomentumVM(NewSupervisor(SupervisorConfig{Params: baseParams}))
	probeTx, err := probeMVM.ApplyMomentum(parentMS, &nom.DetailedMomentum{
		Momentum:      probeMom,
		AccountBlocks: []*nom.AccountBlock{send},
	}, ApplyMomentumOptions{
		NowUnix:          m2.TimestampUnix + 10,
		BuildChangesHash: true,
	})
	if err != nil {
		t.Fatalf("probe ApplyMomentum: %v", err)
	}
	execRaw, err := probeTx.Detailed.AccountBlocks[0].SerializeProto()
	if err != nil {
		t.Fatalf("SerializeProto(exec): %v", err)
	}

	// Now cap MaxMomentumContentBytes at exact canonical executed size, and inflate
	// wire BasePlasma & TotalPlasma to math.MaxUint64 so raw wire size > cap.
	inflated := send.Copy()
	inflated.BasePlasma = math.MaxUint64
	inflated.TotalPlasma = math.MaxUint64
	inflatedWire, err := inflated.SerializeProto()
	if err != nil {
		t.Fatalf("SerializeProto(inflated): %v", err)
	}
	if len(inflatedWire) <= len(execRaw) {
		t.Fatalf("expected inflated wire size (%d) > canonical executed size (%d)", len(inflatedWire), len(execRaw))
	}

	exactParams, err := baseParams.With(func(c *common.ProtocolParamsConfig) {
		c.MaxMomentumContentBytes = len(execRaw)
	})
	if err != nil {
		t.Fatalf("With(MaxMomentumContentBytes): %v", err)
	}
	m3 := probeTx.Detailed.Momentum.Copy()
	m3.Hash = m3.ComputeHash()
	signMom(m3, h.producer)

	exactMVM := NewMomentumVM(NewSupervisor(SupervisorConfig{Params: exactParams}))
	gotTx, err := exactMVM.ApplyMomentum(parentMS, &nom.DetailedMomentum{
		Momentum:      m3,
		AccountBlocks: []*nom.AccountBlock{inflated},
	}, ApplyMomentumOptions{
		NowUnix: m2.TimestampUnix + 10,
	})
	if err != nil {
		t.Fatalf("ApplyMomentum rejected inflated wire BasePlasma/TotalPlasma whose executed proto fits: %v", err)
	}
	if gotTx.Detailed.AccountBlocks[0].BasePlasma == math.MaxUint64 || gotTx.Detailed.AccountBlocks[0].TotalPlasma == math.MaxUint64 {
		t.Fatalf("ApplyMomentum did not recompute canonical plasma fields: base=%d total=%d",
			gotTx.Detailed.AccountBlocks[0].BasePlasma, gotTx.Detailed.AccountBlocks[0].TotalPlasma)
	}
}

// TestPillarUpdateSkipsExtraNilDelegationDetail verifies L2 parity with go-zenon:
// a synthetic nil entry in GetPillarDelegationsByEpoch for a pillar absent from
// EpochStats is ignored in both pre-spork and post-spork modes, while a non-nil
// extra entry still fails settlement.
func TestPillarUpdateSkipsExtraNilDelegationDetail(t *testing.T) {
	t.Parallel()
	const t0 uint64 = 1_700_000_000
	params := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	owner := newKP(0x71).addr
	updM, _ := pillar.NewContract(params).GetMethod(pillar.SelectorUpdate)

	for _, enforced := range []bool{false, true} {
		// Extra nil entry -> ignored, update succeeds.
		ctxNil := newParityVmCtx(types.PillarContract, 500, t0+86400+3600+10, params)
		ctxNil.sporks[types.DynamicPlasmaSpork] = enforced
		ctxNil.statsProvider = &stubEpochStatsProvider{
			ticker: election.NewTicker(t0),
			stats: map[uint64]*engine.EpochStats{
				0: {Epoch: 0, Pillars: map[string]*engine.PillarEpochStat{}},
			},
			delegations: map[uint64]map[string]*engine.PillarDelegationDetail{
				0: {"UnusedNilPillar": nil},
			},
		}
		if _, err := updM.ReceiveBlock(ctxNil, &nom.AccountBlock{
			Address: owner, ToAddress: types.PillarContract, TokenStandard: types.ZnnTokenStandard, Data: abi_common.PackUpdate(),
		}); err != nil {
			t.Fatalf("extra nil delegation (enforced=%v) = %v, want nil", enforced, err)
		}

		// Extra non-nil entry -> rejected.
		ctxNonNil := newParityVmCtx(types.PillarContract, 500, t0+86400+3600+10, params)
		ctxNonNil.sporks[types.DynamicPlasmaSpork] = enforced
		ctxNonNil.statsProvider = &stubEpochStatsProvider{
			ticker: election.NewTicker(t0),
			stats: map[uint64]*engine.EpochStats{
				0: {Epoch: 0, Pillars: map[string]*engine.PillarEpochStat{}},
			},
			delegations: map[uint64]map[string]*engine.PillarDelegationDetail{
				0: {"GhostPillar": {Name: "GhostPillar"}},
			},
		}
		if _, err := updM.ReceiveBlock(ctxNonNil, &nom.AccountBlock{
			Address: owner, ToAddress: types.PillarContract, TokenStandard: types.ZnnTokenStandard, Data: abi_common.PackUpdate(),
		}); err == nil {
			t.Fatalf("extra non-nil delegation (enforced=%v) = nil, want error", enforced)
		}
	}
}

type failingKeyKVReader struct {
	storage.KVReader
	match   func(key []byte) bool
	failErr error
}

func (r *failingKeyKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	if r.match != nil && r.match(key) {
		return nil, nil, r.failErr
	}
	return r.KVReader.Get(key)
}

type errDelegationsProvider struct {
	stubEpochStatsProvider
	statsErr error
	delErr   error
}

func (p *errDelegationsProvider) EpochStats(ms *chain.MomentumStore, epoch uint64) (*engine.EpochStats, error) {
	if p.statsErr != nil {
		return nil, p.statsErr
	}
	return p.stubEpochStatsProvider.EpochStats(ms, epoch)
}

func (p *errDelegationsProvider) GetPillarDelegationsByEpoch(ms *chain.MomentumStore, epoch uint64) (map[string]*engine.PillarDelegationDetail, error) {
	if p.delErr != nil {
		return nil, p.delErr
	}
	return p.stubEpochStatsProvider.GetPillarDelegationsByEpoch(ms, epoch)
}

// TestSupervisorGenerateEmbeddedReceiveStorageFaultAborts verifies H1 parity
// with go-zenon's common.DealWithErr: local storage/decode/provider failures
// during embedded receives abort GenerateEmbeddedReceive with tx == nil and
// vmerr.IsInternalError(fatalErr) == true (never emitting a status-2 failed
// receive block), in both pre-spork and post-spork modes.
func TestSupervisorGenerateEmbeddedReceiveStorageFaultAborts(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	ioErr := errors.New("injected local pebble I/O error")
	providerErr := errors.New("injected delegation provider failure")

	for _, enforced := range []bool{false, true} {
		mode := "pre_spork"
		if enforced {
			mode = "post_spork"
		}
		t.Run(mode, func(t *testing.T) {
			params := common.AlphanetParams().WithGenesis(int64(t0), [20]byte(newKP(0x99).addr))
			h := newSupHarness(t, params)
			alice := newKP(0x75)
			rewAddr := newKP(0x76).addr
			prodAddr := newKP(0x77).addr
			ztsCustom := types.ZenonTokenStandard{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a}
			fuseID := types.NewHash([]byte("fuse-h1-fault"))

			var sendPillarUpdate, sendTokenBurn, sendCancelFuse, sendDepositQsr *nom.AccountBlock
			sendPillarUpdate = &nom.AccountBlock{
				Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
				Address: alice.addr, ToAddress: types.PillarContract, Height: 1,
				TokenStandard: types.ZnnTokenStandard, Data: abi_common.PackUpdate(),
			}
			signAB(sendPillarUpdate, alice)

			sendTokenBurn = &nom.AccountBlock{
				Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
				Address: alice.addr, ToAddress: types.TokenContract, Height: 2, PreviousHash: sendPillarUpdate.Hash,
				TokenStandard: ztsCustom, Amount: common.FromUint64(5), Data: abi_common.PackTokenBurn(),
			}
			signAB(sendTokenBurn, alice)

			cancelData, _ := plasma.ABI().PackMethod("CancelFuse", fuseID)
			sendCancelFuse = &nom.AccountBlock{
				Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
				Address: alice.addr, ToAddress: types.PlasmaContract, Height: 3, PreviousHash: sendTokenBurn.Hash,
				TokenStandard: types.ZnnTokenStandard, Data: cancelData,
			}
			signAB(sendCancelFuse, alice)

			sendDepositQsr = &nom.AccountBlock{
				Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
				Address: alice.addr, ToAddress: types.PillarContract, Height: 4, PreviousHash: sendCancelFuse.Hash,
				TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(100), Data: abi_common.PackDepositQsr(),
			}
			signAB(sendDepositQsr, alice)

			gen := h.commitGenesis(func(ms *chain.MomentumStore) {
				if enforced {
					seedSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 1)
				}
				// Seed PillarInfo for SoloPillar.
				rawPI, _ := pillar.ABI().PackVariable("pillarInfo",
					"SoloPillar", prodAddr, alice.addr, rewAddr,
					common.FromUint64(15000_00000000), int64(t0), int64(0),
					uint8(0), uint8(0), pillar.PillarTypeNormal)
				piKey := pillar.PillarInfoKey("SoloPillar")
				_ = ms.GetAccountStore(types.PillarContract).SetStorage(piKey[:], rawPI)

				// Seed FusionInfo + FusedAmount on PlasmaContract for CancelFuse (expired at height 1)
				// so CancelFuse succeeds post-spork too and reaches Step 5 descendant balance check.
				rawFI, err := plasma.ABI().PackVariable("fusionInfo",
					common.FromUint64(100), uint64(1), alice.addr)
				if err != nil {
					t.Fatalf("PackVariable(fusionInfo): %v", err)
				}
				fiKey := plasma.FusionInfoKey(alice.addr, fuseID)
				_ = ms.GetAccountStore(types.PlasmaContract).SetStorage(fiKey[:], rawFI)
				faKey := plasma.FusedAmountKey(alice.addr)
				faVal := common.FromUint64(100).ToBytes32()
				_ = ms.GetAccountStore(types.PlasmaContract).SetStorage(faKey[:], faVal[:])
			})

			// Commit m2 at height 2 (> 300 momentums? Set height via genesis+m2 with enough ts;
			// CheckAndPerformUpdate requires frontier.Height >= 300, so seed LastUpdate=0 and commit m2 at height=2
			// won't pass CheckAndPerformUpdate unless UpdateMinMomentumHeightDiff=1).
			tightUpdateParams, err := params.With(func(c *common.ProtocolParamsConfig) {
				c.UpdateMinMomentumHeightDiff = 1
			})
			if err != nil {
				t.Fatalf("With(UpdateMinMomentumHeightDiff): %v", err)
			}

			// Commit m2 confirming all four send blocks (with their SetFrontier patches)
			// so they are stored and queued in each contract's mailbox.
			m2 := h.commitCustomMomentum(gen.TimestampUnix+86400+3600+10, 1, 0, 0, func(ms *chain.MomentumStore) {
				for _, sb := range []*nom.AccountBlock{sendPillarUpdate, sendTokenBurn, sendCancelFuse, sendDepositQsr} {
					ovTmp := storage.NewFlatOverlay(nil, nil, nil)
					asTmp := chain.NewAccountStoreOverlay(sb.Address, ovTmp)
					if err := asTmp.SetFrontier(sb); err != nil {
						t.Fatalf("SetFrontier(%s): %v", sb.Hash, err)
					}
					if err := ms.ApplyAccountBlockCommit(sb, ovTmp.Changes(), 2); err != nil {
						t.Fatalf("ApplyAccountBlockCommit(%s): %v", sb.Hash, err)
					}
				}
			})

			vm := NewVM(NewFullRegistry(tightUpdateParams))
			view := h.nomStore.AcquireView()
			defer view.Release()
			ms := chain.NewMomentumStoreReader(view, nil, nil, nil)

			runFaultedReceive := func(
				name string,
				contract types.Address,
				sendBlk *nom.AccountBlock,
				prov engine.EpochStatsProvider,
				wantCause error,
				matchFault func(key []byte) bool,
			) {
				t.Helper()
				baseReader := ms.GetAccountStore(contract).KVReader()
				var reader storage.KVReader = baseReader
				if matchFault != nil {
					reader = &failingKeyKVReader{KVReader: baseReader, match: matchFault, failErr: ioErr}
				}
				ov := storage.NewFlatOverlay(reader, nil, nil)
				ctx := NewAccountVmContext(AccountVmContextConfig{
					Address:          contract,
					Overlay:          ov,
					MomentumStore:    ms,
					FrontierMomentum: m2,
					Params:           tightUpdateParams,
					EpochStats:       prov,
				})
				tx, rbCause, fatalErr := vm.GenerateEmbeddedReceive(ctx, sendBlk.Hash, m2.Identifier())
				if tx != nil {
					t.Fatalf("%s (%s): generated receive block on storage/provider fault (data=%x, rollbackCause=%v), want nil tx", name, mode, tx.Block.Data, rbCause)
				}
				if fatalErr == nil || !vmerr.IsInternalError(fatalErr) {
					t.Fatalf("%s (%s): fatalErr = %v, want vmerr.InternalError", name, mode, fatalErr)
				}
				if wantCause != nil && !errors.Is(fatalErr, wantCause) {
					t.Fatalf("%s (%s): fatalErr = %v, want wrapped cause %v", name, mode, fatalErr, wantCause)
				}
			}

			baseStats := &stubEpochStatsProvider{
				ticker: election.NewTicker(t0),
				stats: map[uint64]*engine.EpochStats{
					0: {
						Epoch:       0,
						TotalWeight: common.FromUint64(1000),
						Pillars: map[string]*engine.PillarEpochStat{
							"SoloPillar": {
								Name:             "SoloPillar",
								ProducedBlockNum: 10,
								ExpectedBlockNum: 10,
								Weight:           common.FromUint64(1000),
							},
						},
					},
				},
				delegations: map[uint64]map[string]*engine.PillarDelegationDetail{0: {}},
			}

			// 1. Pillar.Update -> AddReward reward-history read I/O fault ([0x04][0x84]...).
			runFaultedReceive("Pillar.Update/AddRewardHistoryIO", types.PillarContract, sendPillarUpdate, baseStats, ioErr, func(key []byte) bool {
				return len(key) >= 2 && key[0] == chain.PrefixAccountContractStorage && key[1] == abi_common.PrefixRewardDepositHistory
			})

			// 2. Pillar.Update -> GetPillarDelegationsByEpoch provider error.
			runFaultedReceive("Pillar.Update/DelegationsProviderErr", types.PillarContract, sendPillarUpdate, &errDelegationsProvider{
				stubEpochStatsProvider: *baseStats,
				delErr:                 providerErr,
			}, providerErr, nil)

			// 2b. Pillar.Update -> nil EpochStatsProvider (local wiring error -> fatal InternalError).
			runFaultedReceive("Pillar.Update/NilProvider", types.PillarContract, sendPillarUpdate, nil, nil, nil)

			// 2c. Pillar.Update -> EpochStats provider error aborts as fatal InternalError
			//     (never emitting a status-2 rollback block on local storage/points-DB faults; #187).
			statsErr := errors.New("epoch stats storage fault")
			runFaultedReceive("Pillar.Update/EpochStatsErr", types.PillarContract, sendPillarUpdate, &errDelegationsProvider{
				stubEpochStatsProvider: *baseStats,
				statsErr:               statsErr,
			}, statsErr, nil)

			// 3. Token.Burn -> GetTokenInfo storage read I/O fault ([0x04][0x01]...).
			runFaultedReceive("Token.Burn/GetTokenInfoIO", types.TokenContract, sendTokenBurn, nil, ioErr, func(key []byte) bool {
				return len(key) >= 2 && key[0] == chain.PrefixAccountContractStorage && key[1] == token.PrefixTokenInfo
			})

			// 4. Plasma.CancelFuse -> GetFusedAmount storage read I/O fault ([0x04][0x02]...).
			runFaultedReceive("Plasma.CancelFuse/GetFusedAmountIO", types.PlasmaContract, sendCancelFuse, nil, ioErr, func(key []byte) bool {
				return len(key) >= 2 && key[0] == chain.PrefixAccountContractStorage && key[1] == plasma.PrefixFusedAmount
			})

			// 4b. Plasma.CancelFuse -> descendant ApplySend QSR balance read I/O fault ([0x03]||QSR)
			//     (ReceiveBlock succeeds and emits ContractSend, Step 5 ApplyTransfer fails reading balance).
			runFaultedReceive("Plasma.CancelFuse/DescendantBalanceIO", types.PlasmaContract, sendCancelFuse, nil, ioErr, func(key []byte) bool {
				return len(key) >= 1+len(types.QsrTokenStandard) &&
					key[0] == chain.PrefixAccountBalance &&
					string(key[1:1+len(types.QsrTokenStandard)]) == string(types.QsrTokenStandard[:])
			})

			// 5. DepositQsr & WithdrawQsr -> GetQsrDeposit storage read I/O fault ([0x04][0x82]...).
			for _, methodCase := range []struct {
				name   string
				amount common.Uint256
				zts    types.ZenonTokenStandard
				data   []byte
			}{
				{"DepositQsr", common.FromUint64(100), types.QsrTokenStandard, abi_common.PackDepositQsr()},
				{"WithdrawQsr", common.ZeroUint256(), types.ZnnTokenStandard, abi_common.PackWithdrawQsr()},
			} {
				hDep := newSupHarness(t, tightUpdateParams)
				hDep.commitGenesis(func(ms *chain.MomentumStore) {
					if enforced {
						seedSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 1)
					}
				})
				sbDep := &nom.AccountBlock{
					Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
					Address: alice.addr, ToAddress: types.PillarContract, Height: 1,
					TokenStandard: methodCase.zts, Amount: methodCase.amount, Data: methodCase.data,
				}
				signAB(sbDep, alice)
				m2Dep := hDep.commitCustomMomentum(gen.TimestampUnix+20, 1, 0, 0, func(ms *chain.MomentumStore) {
					ovTmp := storage.NewFlatOverlay(nil, nil, nil)
					asTmp := chain.NewAccountStoreOverlay(sbDep.Address, ovTmp)
					if err := asTmp.SetFrontier(sbDep); err != nil {
						t.Fatalf("SetFrontier(%s): %v", methodCase.name, err)
					}
					if err := ms.ApplyAccountBlockCommit(sbDep, ovTmp.Changes(), 2); err != nil {
						t.Fatalf("ApplyAccountBlockCommit(%s): %v", methodCase.name, err)
					}
				})
				vDep := hDep.nomStore.AcquireView()
				msDep := chain.NewMomentumStoreReader(vDep, nil, nil, nil)
				ovDep := storage.NewFlatOverlay(&failingKeyKVReader{
					KVReader: msDep.GetAccountStore(types.PillarContract).KVReader(),
					match: func(key []byte) bool {
						return len(key) >= 2 && key[0] == chain.PrefixAccountContractStorage && key[1] == abi_common.PrefixQsrDeposit
					},
					failErr: ioErr,
				}, nil, nil)
				ctxDep := NewAccountVmContext(AccountVmContextConfig{
					Address:          types.PillarContract,
					Overlay:          ovDep,
					MomentumStore:    msDep,
					FrontierMomentum: m2Dep,
					Params:           tightUpdateParams,
				})
				txDep, _, fatalDep := vm.GenerateEmbeddedReceive(ctxDep, sbDep.Hash, m2Dep.Identifier())
				vDep.Release()
				if txDep != nil || fatalDep == nil || !vmerr.IsInternalError(fatalDep) || !errors.Is(fatalDep, ioErr) {
					t.Fatalf("%s/GetQsrDepositIO (%s): tx=%v fatalErr=%v, want (nil, InternalError(%v))", methodCase.name, mode, txDep, fatalDep, ioErr)
				}
			}
		})
	}
}
