package pillar_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math/big"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type mockEpochStats struct {
	ticker      election.Ticker
	stats       map[uint64]*engine.EpochStats
	delegations map[uint64]map[string]*engine.PillarDelegationDetail
}

func (m *mockEpochStats) EpochTicker() election.Ticker { return m.ticker }
func (m *mockEpochStats) GetPillarWeights(*chain.MomentumStore) (map[string]common.Uint256, error) {
	return nil, nil
}
func (m *mockEpochStats) EpochStats(_ *chain.MomentumStore, epoch uint64) (*engine.EpochStats, error) {
	if st, ok := m.stats[epoch]; ok {
		return st, nil
	}
	return m.stats[0], nil
}
func (m *mockEpochStats) GetPillarDelegationsByEpoch(_ *chain.MomentumStore, epoch uint64) (map[string]*engine.PillarDelegationDetail, error) {
	if d, ok := m.delegations[epoch]; ok {
		return d, nil
	}
	return m.delegations[0], nil
}

type pillarTestCtx struct {
	overlay  *storage.FlatOverlay
	as       *chain.AccountStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
	provider engine.EpochStatsProvider
}

func newPillarTestCtx(height, tsUnix uint64, params *common.ProtocolParams) *pillarTestCtx {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &pillarTestCtx{
		overlay:  ov,
		as:       chain.NewAccountStoreOverlay(types.PillarContract, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: tsUnix},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *pillarTestCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *pillarTestCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *pillarTestCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *pillarTestCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *pillarTestCtx) Params() *common.ProtocolParams                { return c.params }
func (c *pillarTestCtx) EpochStatsProvider() engine.EpochStatsProvider { return c.provider }
func (c *pillarTestCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *pillarTestCtx) SporkMask() uint8                              { return 0 }
func (c *pillarTestCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *pillarTestCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *pillarTestCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *pillarTestCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *pillarTestCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *pillarTestCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *pillarTestCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *pillarTestCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.PillarContract, to, zts, amount, data)
}

func TestPillarSelectorsAndStorageKeyEndianness(t *testing.T) {
	t.Parallel()

	a := pillar.ABI()
	contract := pillar.NewContract(common.AlphanetParams())
	if contract.Address() != types.PillarContract {
		t.Fatalf("address mismatch")
	}

	checks := []struct {
		name string
		sig  string
		want [4]byte
	}{
		{"Register", "Register(string,address,address,uint8,uint8)", pillar.SelectorRegister},
		{"RegisterLegacy", "RegisterLegacy(string,address,address,uint8,uint8,string,string)", pillar.SelectorRegisterLegacy},
		{"UpdatePillar", "UpdatePillar(string,address,address,uint8,uint8)", pillar.SelectorUpdatePillar},
		{"Revoke", "Revoke(string)", pillar.SelectorRevoke},
		{"Delegate", "Delegate(string)", pillar.SelectorDelegate},
		{"Undelegate", "Undelegate()", pillar.SelectorUndelegate},
		{"DepositQsr", "DepositQsr()", pillar.SelectorDepositQsr},
		{"WithdrawQsr", "WithdrawQsr()", pillar.SelectorWithdrawQsr},
		{"CollectReward", "CollectReward()", pillar.SelectorCollectReward},
		{"Update", "Update()", pillar.SelectorUpdate},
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
		if _, found := contract.GetMethod(tc.want); !found {
			t.Fatalf("contract missing method %s", tc.name)
		}
	}

	// CRITICAL spec/06 §3.1 endianness test:
	// 0x05 pillarEpochHistory = [0x05] || le_u64(epoch) || raw_bytes(name)
	// 0x06 pillarEpochTerms   = [0x06] || SHA3_256(name)[32] || be_u64(effectiveEpoch)
	const ep uint64 = 0x0102030405060708
	const pName = "PillarOne"

	k05 := pillar.PillarEpochHistoryKey(ep, pName)
	if len(k05) != 1+8+len(pName) || k05[0] != 0x05 {
		t.Fatalf("k05 header/len invalid: %x", k05)
	}
	wantLE := []byte{0x08, 0x07, 0x06, 0x05, 0x04, 0x03, 0x02, 0x01}
	if !bytes.Equal(k05[1:9], wantLE) || string(k05[9:]) != pName {
		t.Fatalf("k05 = %x, want LE epoch %x + raw %q", k05, wantLE, pName)
	}
	if binary.LittleEndian.Uint64(k05[1:9]) != ep {
		t.Fatalf("k05 LE decode failed")
	}

	k06 := pillar.PillarEpochTermsKey(pName, ep)
	nameHash := crypto.SHA3256([]byte(pName))
	wantBE := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}
	if len(k06) != 41 || k06[0] != 0x06 || !bytes.Equal(k06[1:33], nameHash[:]) || !bytes.Equal(k06[33:41], wantBE) {
		t.Fatalf("k06 = %x, want 0x06 || SHA3(name) || BE epoch %x", k06, wantBE)
	}
	if binary.BigEndian.Uint64(k06[33:41]) != ep {
		t.Fatalf("k06 BE decode failed")
	}
}

func TestPillarRegisterRevokeDelegateAndChainParity(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	params := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	contract := pillar.NewContract(params)
	regM, _ := contract.GetMethod(pillar.SelectorRegister)
	revM, _ := contract.GetMethod(pillar.SelectorRevoke)
	delM, _ := contract.GetMethod(pillar.SelectorDelegate)
	undelM, _ := contract.GetMethod(pillar.SelectorUndelegate)
	depQsrM, _ := contract.GetMethod(pillar.SelectorDepositQsr)

	ctx := newPillarTestCtx(10, t0, params)
	owner1 := types.Address{0x00, 0x01}
	prod1 := types.Address{0x00, 0x11}
	rew1 := types.Address{0x00, 0x21}
	owner2 := types.Address{0x00, 0x02}
	prod2 := types.Address{0x00, 0x12}
	backer := types.Address{0x00, 0x31}
	regZnn := common.FromUint64(1_500_000_000_000) // 15,000 ZNN

	// Name & percentage checks on Send.
	badNameData, _ := pillar.ABI().PackMethod("Register", "-bad", prod1, rew1, uint8(10), uint8(20))
	if err := regM.ValidateSendBlock(&nom.AccountBlock{Address: owner1, TokenStandard: types.ZnnTokenStandard, Amount: regZnn, Data: badNameData}); !errors.Is(err, vmerr.ErrInvalidName) {
		t.Fatalf("bad name = %v, want ErrInvalidName", err)
	}
	badPctData, _ := pillar.ABI().PackMethod("Register", "Alpha", prod1, rew1, uint8(101), uint8(20))
	if err := regM.ValidateSendBlock(&nom.AccountBlock{Address: owner1, TokenStandard: types.ZnnTokenStandard, Amount: regZnn, Data: badPctData}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("pct 101 = %v, want ErrForbiddenParam", err)
	}

	// Deposit 150,000 QSR for owner1 and register Pillar 1 (cost = 150,000 QSR).
	qsr150k := common.FromUint64(15_000_000_000_000)
	if _, err := depQsrM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner1, TokenStandard: types.QsrTokenStandard, Amount: qsr150k, Data: abi_common.PackDepositQsr()}); err != nil {
		t.Fatalf("DepositQsr: %v", err)
	}
	reg1Data, _ := pillar.ABI().PackMethod("Register", "Alpha", prod1, rew1, uint8(20), uint8(80))
	out, err := regM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner1, TokenStandard: types.ZnnTokenStandard, Amount: regZnn, Data: reg1Data})
	if err != nil {
		t.Fatalf("Register Alpha: %v", err)
	}
	if len(out) != 1 || out[0].ToAddress != types.TokenContract || out[0].TokenStandard != types.QsrTokenStandard || out[0].Amount != qsr150k || !bytes.Equal(out[0].Data, abi_common.PackTokenBurn()) {
		t.Fatalf("Register burn output = %+v", out)
	}

	// Verify [0x01] pillarInfo is byte-identical to chain.PillarInfoRecord.EncodeABI()!
	k01 := pillar.PillarInfoKey("Alpha")
	raw01, ok, _ := ctx.as.GetStorage(k01[:])
	if !ok {
		t.Fatalf("missing [0x01] Alpha")
	}
	chainRec, err := chain.DecodePillarInfo(raw01)
	if err != nil || chainRec.Name != "Alpha" || chainRec.PillarType != 2 || chainRec.GiveBlockRewardPercentage != 20 || chainRec.GiveDelegateRewardPercentage != 80 {
		t.Fatalf("chain.DecodePillarInfo = (%+v, %v)", chainRec, err)
	}
	chainEnc, _ := chainRec.EncodeABI()
	if !bytes.Equal(raw01, chainEnc) {
		t.Fatalf("pillarInfo ABI bytes differ from chain.PillarInfoRecord.EncodeABI()")
	}

	// Dynamic QSR cost for 2nd normal pillar must now be 160,000 QSR!
	qsr160k := common.FromUint64(16_000_000_000_000)
	if gotCost, err := pillar.GetPillarQsrCost(ctx, params); err != nil || gotCost != qsr160k {
		t.Fatalf("2nd pillar cost = (%s, %v), want %s", gotCost, err, qsr160k)
	}

	// Duplicate producing address for a different name -> ErrNotUnique.
	if _, err := depQsrM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner2, TokenStandard: types.QsrTokenStandard, Amount: qsr160k, Data: abi_common.PackDepositQsr()}); err != nil {
		t.Fatalf("DepositQsr owner2: %v", err)
	}
	dupProdData, _ := pillar.ABI().PackMethod("Register", "Beta", prod1, rew1, uint8(0), uint8(0))
	if _, err := regM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner2, TokenStandard: types.ZnnTokenStandard, Amount: regZnn, Data: dupProdData}); !errors.Is(err, vmerr.ErrNotUnique) {
		t.Fatalf("dup producing address = %v, want ErrNotUnique", err)
	}

	// Register Beta with prod2 -> burns 160,000 QSR.
	reg2Data, _ := pillar.ABI().PackMethod("Register", "Beta", prod2, rew1, uint8(0), uint8(0))
	out2, err := regM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner2, TokenStandard: types.ZnnTokenStandard, Amount: regZnn, Data: reg2Data})
	if err != nil || len(out2) != 1 || out2[0].Amount != qsr160k {
		t.Fatalf("Register Beta = (%+v, %v), want 160k QSR burn", out2, err)
	}

	// Delegate backer -> Alpha and verify byte parity with chain.EncodeDelegationInfo!
	delData, _ := pillar.ABI().PackMethod("Delegate", "Alpha")
	if _, err := delM.ReceiveBlock(ctx, &nom.AccountBlock{Address: backer, Data: delData}); err != nil {
		t.Fatalf("Delegate Alpha: %v", err)
	}
	k04 := pillar.DelegationInfoKey(backer)
	raw04, ok, _ := ctx.as.GetStorage(k04[:])
	wantDel, _ := chain.EncodeDelegationInfo("Alpha")
	if !ok || !bytes.Equal(raw04, wantDel) {
		t.Fatalf("delegationInfo ABI bytes differ from chain.EncodeDelegationInfo")
	}

	// Revoke window boundaries: 7_171_199 -> ErrRevokeNotDue; 7_171_200 -> OK; 7_776_000 -> ErrRevokeNotDue!
	revAlphaData, _ := pillar.ABI().PackMethod("Revoke", "Alpha")
	ctx.frontier.TimestampUnix = t0 + 7_171_199
	if _, err := revM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner1, Data: revAlphaData}); !errors.Is(err, vmerr.ErrRevokeNotDue) {
		t.Fatalf("Revoke at +7171199 = %v, want ErrRevokeNotDue", err)
	}
	ctx.frontier.TimestampUnix = t0 + 7_776_000
	if _, err := revM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner1, Data: revAlphaData}); !errors.Is(err, vmerr.ErrRevokeNotDue) {
		t.Fatalf("Revoke at +7776000 (new cycle) = %v, want ErrRevokeNotDue", err)
	}
	ctx.frontier.TimestampUnix = t0 + 7_171_200
	revOut, err := revM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner1, Data: revAlphaData})
	if err != nil || len(revOut) != 1 || revOut[0].ToAddress != owner1 || revOut[0].TokenStandard != types.ZnnTokenStandard || revOut[0].Amount != regZnn {
		t.Fatalf("Revoke at +7171200 = (%+v, %v)", revOut, err)
	}

	// After Revoke: [0x02] and [0x04] remain untouched, dynamic QSR cost drops back to 160k (1 active normal left),
	// and new Delegate to revoked Alpha fails with ErrNotActive!
	if name, ok, _ := pillar.GetProducingPillarName(ctx, prod1); !ok || name != "Alpha" {
		t.Fatalf("[0x02] must remain intact after Revoke")
	}
	if name, err := pillar.GetDelegationInfo(ctx, backer); err != nil || name != "Alpha" {
		t.Fatalf("[0x04] must remain intact after Revoke")
	}
	if gotCost, _ := pillar.GetPillarQsrCost(ctx, params); gotCost != qsr160k {
		t.Fatalf("QSR cost after revoking 1 of 2 normal pillars = %s, want %s", gotCost, qsr160k)
	}
	if _, err := delM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner2, Data: delData}); !errors.Is(err, vmerr.ErrNotActive) {
		t.Fatalf("Delegate to revoked pillar = %v, want ErrNotActive", err)
	}
	// Backer can still Undelegate, deleting [0x04].
	undelData := pillar.SelectorUndelegate
	if _, err := undelM.ReceiveBlock(ctx, &nom.AccountBlock{Address: backer, Data: undelData[:]}); err != nil {
		t.Fatalf("Undelegate: %v", err)
	}
	if _, err := pillar.GetDelegationInfo(ctx, backer); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("[0x04] should be deleted after Undelegate")
	}
}

func makeLegacySwapSig(t *testing.T, priv [32]byte, sender types.Address, highS bool) (pubStr, sigStr string, keyIdHash types.Hash) {
	t.Helper()

	pub65, err := crypto.ScalarBaseMult(priv)
	if err != nil {
		t.Fatalf("ScalarBaseMult: %v", err)
	}
	pubStr = base64.StdEncoding.EncodeToString(pub65[:])

	body := "ZNN swap retrieve legacy pillar " + pubStr + " " + sender.String()
	hdr := "Zenon secp256k1 signature:"
	preimage := make([]byte, 0, 1+len(hdr)+1+len(body))
	preimage = append(preimage, byte(len(hdr)))
	preimage = append(preimage, hdr...)
	preimage = append(preimage, uint8(len(body)&0xff))
	preimage = append(preimage, body...)
	h1 := sha256.Sum256(preimage)
	digest := sha256.Sum256(h1[:])

	recSig, err := crypto.SignRecoverable(digest[:], priv[:])
	if err != nil {
		t.Fatalf("SignRecoverable: %v", err)
	}
	if highS {
		// Flip S -> n - S and toggle recovery parity bit v ^= 1 to construct a valid high-S signature!
		secpN, _ := new(big.Int).SetString("FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEBAAEDCE6AF48A03BBFD25E8CD0364141", 16)
		s := new(big.Int).SetBytes(recSig[32:64])
		sHigh := new(big.Int).Sub(secpN, s)
		var sBuf [32]byte
		sHigh.FillBytes(sBuf[:])
		copy(recSig[32:64], sBuf[:])
		recSig[64] ^= 1
	}

	var btcSig [65]byte
	btcSig[0] = 31 + recSig[64]
	copy(btcSig[1:65], recSig[0:64])
	sigStr = base64.StdEncoding.EncodeToString(btcSig[:])

	comp33, err := crypto.CompressPubkey(pub65[:])
	if err != nil {
		t.Fatalf("CompressPubkey: %v", err)
	}
	h160 := crypto.Hash160(comp33[:])
	keyIdHash = types.Hash(sha256.Sum256(h160[:]))
	return pubStr, sigStr, keyIdHash
}

func TestPillarRegisterLegacySecp256k1HighSAndSlots(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	params := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	contract := pillar.NewContract(params)
	regLegM, _ := contract.GetMethod(pillar.SelectorRegisterLegacy)
	depQsrM, _ := contract.GetMethod(pillar.SelectorDepositQsr)

	ctx := newPillarTestCtx(20, t0, params)
	sender := types.Address{0x00, 0x55, 0x66, 0x77}
	prod1 := types.Address{0x00, 0x81}
	prod2 := types.Address{0x00, 0x82}
	rew := types.Address{0x00, 0x83}
	regZnn := common.FromUint64(1_500_000_000_000)
	flatQsr := common.FromUint64(15_000_000_000_000) // 150,000 QSR

	var priv [32]byte
	priv[31] = 0x2a

	// Test BOTH low-S and high-S signatures!
	pubLow, sigLow, keyIdHash := makeLegacySwapSig(t, priv, sender, false)
	pubHigh, sigHigh, keyIdHash2 := makeLegacySwapSig(t, priv, sender, true)
	if keyIdHash != keyIdHash2 {
		t.Fatalf("keyIdHash mismatch")
	}

	// Bad base64 pubkey -> ErrInvalidB64Decode; bad sig length -> ErrInvalidSignature.
	badB64Data, _ := pillar.ABI().PackMethod("RegisterLegacy", "Leg1", prod1, rew, uint8(0), uint8(0), "not-valid-b64!!!", sigLow)
	if err := regLegM.ValidateSendBlock(&nom.AccountBlock{Address: sender, TokenStandard: types.ZnnTokenStandard, Amount: regZnn, Data: badB64Data}); !errors.Is(err, vmerr.ErrInvalidB64Decode) {
		t.Fatalf("bad b64 pubkey = %v, want ErrInvalidB64Decode", err)
	}
	shortSig := base64.StdEncoding.EncodeToString([]byte{1, 2, 3})
	badSigLenData, _ := pillar.ABI().PackMethod("RegisterLegacy", "Leg1", prod1, rew, uint8(0), uint8(0), pubLow, shortSig)
	if err := regLegM.ValidateSendBlock(&nom.AccountBlock{Address: sender, TokenStandard: types.ZnnTokenStandard, Amount: regZnn, Data: badSigLenData}); !errors.Is(err, vmerr.ErrInvalidSignature) {
		t.Fatalf("short sig = %v, want ErrInvalidSignature", err)
	}

	// Seed 2 legacy slots and 300,000 QSR deposit (2 * 150,000 flat QSR).
	if err := pillar.SaveLegacyPillarEntry(ctx, keyIdHash, 2); err != nil {
		t.Fatalf("seed legacy slots: %v", err)
	}
	if _, err := depQsrM.ReceiveBlock(ctx, &nom.AccountBlock{Address: sender, TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(30_000_000_000_000), Data: abi_common.PackDepositQsr()}); err != nil {
		t.Fatalf("DepositQsr: %v", err)
	}

	// First RegisterLegacy with LOW-S signature -> slot 2 -> 1, burns flat 150k QSR.
	leg1Data, _ := pillar.ABI().PackMethod("RegisterLegacy", "LegacyOne", prod1, rew, uint8(10), uint8(20), pubLow, sigLow)
	out1, err := regLegM.ReceiveBlock(ctx, &nom.AccountBlock{Address: sender, TokenStandard: types.ZnnTokenStandard, Amount: regZnn, Data: leg1Data})
	if err != nil || len(out1) != 1 || out1[0].Amount != flatQsr {
		t.Fatalf("RegisterLegacy #1 (low-S) = (%+v, %v)", out1, err)
	}
	entry, _ := pillar.GetLegacyPillarEntry(ctx, keyIdHash)
	if entry == nil || entry.PillarCount != 1 {
		t.Fatalf("remaining slots = %+v, want 1", entry)
	}

	// Legacy pillar does NOT increase normal pillar dynamic QSR cost!
	if cost, _ := pillar.GetPillarQsrCost(ctx, params); cost != flatQsr {
		t.Fatalf("normal QSR cost after legacy pillar = %s, want %s", cost, flatQsr)
	}

	// Second RegisterLegacy with HIGH-S signature -> slot 1 -> 0 (key deleted!), burns flat 150k QSR!
	leg2Data, _ := pillar.ABI().PackMethod("RegisterLegacy", "LegacyTwo", prod2, rew, uint8(10), uint8(20), pubHigh, sigHigh)
	out2, err := regLegM.ReceiveBlock(ctx, &nom.AccountBlock{Address: sender, TokenStandard: types.ZnnTokenStandard, Amount: regZnn, Data: leg2Data})
	if err != nil || len(out2) != 1 || out2[0].Amount != flatQsr {
		t.Fatalf("RegisterLegacy #2 (high-S) = (%+v, %v)", out2, err)
	}
	k03 := pillar.LegacyPillarEntryKey(keyIdHash)
	if _, ok, _ := ctx.as.GetStorage(k03[:]); ok {
		t.Fatalf("[0x03] MUST be deleted when pillarCount reaches 0")
	}

	// Third RegisterLegacy -> ErrNotEnoughSlots!
	leg3Data, _ := pillar.ABI().PackMethod("RegisterLegacy", "LegacyThree", types.Address{0x00, 0x89}, rew, uint8(10), uint8(20), pubLow, sigLow)
	if _, err := regLegM.ReceiveBlock(ctx, &nom.AccountBlock{Address: sender, TokenStandard: types.ZnnTokenStandard, Amount: regZnn, Data: leg3Data}); !errors.Is(err, vmerr.ErrNotEnoughSlots) {
		t.Fatalf("RegisterLegacy #3 = %v, want ErrNotEnoughSlots", err)
	}
}

func TestPillarUpdateRewardsEpochTermsZeroBackerFallbackAndCap50(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	params := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	contract := pillar.NewContract(params)
	updPillarM, _ := contract.GetMethod(pillar.SelectorUpdatePillar)
	updM, _ := contract.GetMethod(pillar.SelectorUpdate)

	ctx := newPillarTestCtx(300, t0+5*86_400+4000, params)
	ctx.sporks[types.EpochRewardTermsSpork] = true

	stake1 := types.Address{0x00, 0x01}
	prod1 := types.Address{0x00, 0x11}
	rew1 := types.Address{0x00, 0x21}
	stake2 := types.Address{0x00, 0x02}
	prod2 := types.Address{0x00, 0x12}
	rew2 := types.Address{0x00, 0x22}
	backerA := types.Address{0x00, 0x41}
	backerB := types.Address{0x00, 0x42}

	// Seed 2 active pillars:
	//   P1: initial terms (10% block, 50% delegate), has 2 backers (weight 300 & 100).
	//   P2: initial terms (40% block, 60% delegate), has ZERO backers -> fallback to rew2!
	_ = pillar.SavePillarInfo(ctx, &pillar.PillarInfo{
		Name: "P1", BlockProducingAddress: prod1, RewardWithdrawAddress: rew1, StakeAddress: stake1,
		Amount: common.FromUint64(1_500_000_000_000), RegistrationTime: int64(t0),
		GiveBlockRewardPercentage: 10, GiveDelegateRewardPercentage: 50, PillarType: pillar.PillarTypeNormal,
	})
	_ = pillar.SaveProducingPillarName(ctx, prod1, "P1")
	_ = pillar.SavePillarInfo(ctx, &pillar.PillarInfo{
		Name: "P2", BlockProducingAddress: prod2, RewardWithdrawAddress: rew2, StakeAddress: stake2,
		Amount: common.FromUint64(1_500_000_000_000), RegistrationTime: int64(t0),
		GiveBlockRewardPercentage: 40, GiveDelegateRewardPercentage: 60, PillarType: pillar.PillarTypeNormal,
	})
	_ = pillar.SaveProducingPillarName(ctx, prod2, "P2")

	// Set up EpochStatsProvider: every epoch P1 & P2 each produce 10/10 blocks; weights 400 and 100 (total 500).
	prov := &mockEpochStats{
		ticker: election.NewTicker(t0),
		stats: map[uint64]*engine.EpochStats{
			0: {
				TotalWeight: common.FromUint64(500),
				Pillars: map[string]*engine.PillarEpochStat{
					"P1": {Name: "P1", ProducedBlockNum: 10, ExpectedBlockNum: 10, Weight: common.FromUint64(400)},
					"P2": {Name: "P2", ProducedBlockNum: 10, ExpectedBlockNum: 10, Weight: common.FromUint64(100)},
				},
			},
		},
		delegations: map[uint64]map[string]*engine.PillarDelegationDetail{
			0: {
				"P1": {
					Name:   "P1",
					Weight: common.FromUint64(400),
					Backers: map[types.Address]common.Uint256{
						backerA: common.FromUint64(300),
						backerB: common.FromUint64(100),
					},
				},
				"P2": {
					Name:    "P2",
					Weight:  common.ZeroUint256(),
					Backers: nil, // ZERO backers -> fallback to rew2!
				},
			},
		},
	}
	ctx.provider = prov

	// During epoch 1 (while epoch 0 is still unsettled, LastEpoch == -1), P1 updates terms to (90, 90)!
	// EpochRewardTermsSpork MUST protect unsettled epochs 0 & 1 with baseline (10, 50) at EffectiveEpoch=0,
	// and apply (90, 90) starting at EffectiveEpoch = currentEpoch + 1 = 2!
	ctx.frontier.TimestampUnix = t0 + 1*86_400 + 5_000 // currentEpoch == 1, epoch 0 is due (end + 3600 = t0 + 90000 <= t0 + 91400)
	updP1Data, _ := pillar.ABI().PackMethod("UpdatePillar", "P1", prod1, rew1, uint8(90), uint8(90))
	if _, err := updPillarM.ReceiveBlock(ctx, &nom.AccountBlock{Address: stake1, Data: updP1Data}); err != nil {
		t.Fatalf("UpdatePillar P1: %v", err)
	}
	terms, err := pillar.ListPillarEpochTerms(ctx, "P1")
	if err != nil || len(terms) != 2 || terms[0].EffectiveEpoch != 0 || terms[0].GiveBlockRewardPercentage != 10 || terms[1].EffectiveEpoch != 2 || terms[1].GiveBlockRewardPercentage != 90 {
		t.Fatalf("P1 epoch terms = %+v, want [0:(10,50), 2:(90,90)]", terms)
	}

	// Now advance to epoch 3 + grace (so epochs 0, 1, 2 are ALL due) and run Pillar.Update()!
	ctx.frontier.Height = 300
	ctx.frontier.TimestampUnix = t0 + 3*86_400 + 3_600
	if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: stake1, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("Pillar.Update(): %v", err)
	}

	// Verify [0x05] history records: epochs 0 & 1 used protected (10, 50); epoch 2 used new (90, 90)!
	h0, err := pillar.GetPillarEpochHistory(ctx, 0, "P1")
	if err != nil || h0.GiveBlockRewardPercentage != 10 || h0.GiveDelegateRewardPercentage != 50 {
		t.Fatalf("epoch 0 P1 history = (%+v, %v), want (10, 50)", h0, err)
	}
	h1, err := pillar.GetPillarEpochHistory(ctx, 1, "P1")
	if err != nil || h1.GiveBlockRewardPercentage != 10 || h1.GiveDelegateRewardPercentage != 50 {
		t.Fatalf("epoch 1 P1 history = (%+v, %v), want (10, 50)", h1, err)
	}
	h2, err := pillar.GetPillarEpochHistory(ctx, 2, "P1")
	if err != nil || h2.GiveBlockRewardPercentage != 90 || h2.GiveDelegateRewardPercentage != 90 {
		t.Fatalf("epoch 2 P1 history = (%+v, %v), want (90, 90)", h2, err)
	}
	// Pruning check: once epoch 2 settled using EffectiveEpoch=2, EffectiveEpoch=0 MUST have been pruned!
	termsAfter, _ := pillar.ListPillarEpochTerms(ctx, "P1")
	if len(termsAfter) != 1 || termsAfter[0].EffectiveEpoch != 2 {
		t.Fatalf("P1 epoch terms after epoch 2 settlement = %+v, want only EffectiveEpoch=2", termsAfter)
	}

	// Exact math verification on epoch 0:
	//   delPerMom = 40_000_000, prodPerMom = 83_333_333, B_exp_total = 20, W_total = 500
	//   P1: BlockReward = 833_333_330
	//       DelReward   = ((40_000_000 * 10 * 400 * 20) / 10) / 500 = 640_000_000
	//       Total       = 1_473_333_330
	//       toGive      = (10*833_333_330 + 50*640_000_000) / 100 = 403_333_333
	//       pillarShare = 1_473_333_330 - 403_333_333 = 1_069_999_997
	//       backerA (300/400) = 302_499_999; backerB (100/400) = 100_833_333
	//   P2 (ZERO BACKERS -> ALL to rew2!):
	//       BlockReward = 833_333_330
	//       DelReward   = ((40_000_000 * 10 * 100 * 20) / 10) / 500 = 160_000_000
	//       Total       = 993_333_330 -> 100% credited to rew2!
	rP1e0, _ := abi_common.GetRewardDepositHistory(ctx, rew1, 0)
	if rP1e0.Znn != common.FromUint64(1_069_999_997) {
		t.Fatalf("P1 epoch 0 withdraw reward = %s, want 1069999997", rP1e0.Znn)
	}
	rA0, _ := abi_common.GetRewardDepositHistory(ctx, backerA, 0)
	rB0, _ := abi_common.GetRewardDepositHistory(ctx, backerB, 0)
	if rA0.Znn != common.FromUint64(302_499_999) || rB0.Znn != common.FromUint64(100_833_333) {
		t.Fatalf("backers epoch 0 = (%s, %s), want (302499999, 100833333)", rA0.Znn, rB0.Znn)
	}
	rP2e0, _ := abi_common.GetRewardDepositHistory(ctx, rew2, 0)
	if rP2e0.Znn != common.FromUint64(993_333_330) {
		t.Fatalf("P2 zero-backer fallback epoch 0 = %s, want 993333330", rP2e0.Znn)
	}

	// Post-DP MaxRewardEpochsPerCall = 50 cap test vs pre-DP uncapped!
	seedPillarsP1P2 := func(target abi_common.VmContext) {
		_ = pillar.SavePillarInfo(target, &pillar.PillarInfo{
			Name: "P1", BlockProducingAddress: prod1, RewardWithdrawAddress: rew1, StakeAddress: stake1,
			Amount: common.FromUint64(1_500_000_000_000), RegistrationTime: int64(t0),
			GiveBlockRewardPercentage: 10, GiveDelegateRewardPercentage: 50, PillarType: pillar.PillarTypeNormal,
		})
		_ = pillar.SavePillarInfo(target, &pillar.PillarInfo{
			Name: "P2", BlockProducingAddress: prod2, RewardWithdrawAddress: rew2, StakeAddress: stake2,
			Amount: common.FromUint64(1_500_000_000_000), RegistrationTime: int64(t0),
			GiveBlockRewardPercentage: 40, GiveDelegateRewardPercentage: 60, PillarType: pillar.PillarTypeNormal,
		})
	}
	ctxCap := newPillarTestCtx(300, t0+65*86_400+3_600, params)
	seedPillarsP1P2(ctxCap)
	ctxCap.provider = prov
	ctxCap.sporks[types.DynamicPlasmaSpork] = true
	if _, err := updM.ReceiveBlock(ctxCap, &nom.AccountBlock{Address: stake1, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("post-DP Update(65 due): %v", err)
	}
	lePost, _ := abi_common.GetLastEpochUpdate(ctxCap)
	if lePost.LastEpoch != 49 { // settled epochs 0..49 = exactly 50 epochs!
		t.Fatalf("post-DP LastEpoch = %d, want 49 (50 epochs max)", lePost.LastEpoch)
	}

	ctxPre := newPillarTestCtx(300, t0+65*86_400+3_600, params)
	seedPillarsP1P2(ctxPre)
	ctxPre.provider = prov
	if _, err := updM.ReceiveBlock(ctxPre, &nom.AccountBlock{Address: stake1, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("pre-DP Update(65 due): %v", err)
	}
	lePre, _ := abi_common.GetLastEpochUpdate(ctxPre)
	if lePre.LastEpoch != 64 { // settled all 65 epochs 0..64!
		t.Fatalf("pre-DP LastEpoch = %d, want 64 (all 65 epochs)", lePre.LastEpoch)
	}

	// Custom injected ProtocolParams emission schedule (2x ZNN on tick 0) must be respected by Update().
	doubleZnnParams, err := params.With(func(c *common.ProtocolParamsConfig) {
		c.NetworkZnnRewardConfig[0] = common.FromUint64(2_880_000_000_000)
	})
	if err != nil {
		t.Fatalf("params.With: %v", err)
	}
	ctxCustom := newPillarTestCtx(300, t0+86_400+3_600, doubleZnnParams)
	ctxCustom.provider = prov
	_ = pillar.SavePillarInfo(ctxCustom, &pillar.PillarInfo{
		Name: "P1", BlockProducingAddress: prod1, RewardWithdrawAddress: rew1, StakeAddress: stake1,
		Amount: common.FromUint64(1_500_000_000_000), RegistrationTime: int64(t0),
		GiveBlockRewardPercentage: 10, GiveDelegateRewardPercentage: 50, PillarType: pillar.PillarTypeNormal,
	})
	_ = pillar.SavePillarInfo(ctxCustom, &pillar.PillarInfo{
		Name: "P2", BlockProducingAddress: prod2, RewardWithdrawAddress: rew2, StakeAddress: stake2,
		Amount: common.FromUint64(1_500_000_000_000), RegistrationTime: int64(t0),
		GiveBlockRewardPercentage: 0, GiveDelegateRewardPercentage: 0, PillarType: pillar.PillarTypeNormal,
	})
	if _, err := updM.ReceiveBlock(ctxCustom, &nom.AccountBlock{Address: stake2, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("custom params Pillar.Update(): %v", err)
	}
	// At 2x ZNN (2,880,000,000,000): prodPerMom = 166_666_666, delPerMom = 80_000_000.
	// P2 (B=10, E=10, W=100/500, B_exp_total=20): Block=1_666_666_660 + Del=320_000_000 = 1_986_666_660.
	rCustom, _ := abi_common.GetRewardDepositHistory(ctxCustom, rew2, 0)
	if rCustom.Znn != common.FromUint64(1_986_666_660) {
		t.Fatalf("custom params P2 reward = %s, want 1986666660", rCustom.Znn)
	}
}

// TestP4_02_PillarUpdateZeroWeightAndZeroToGiveBackersWriteRewardRecords verifies
// P4-02 (height 27,071 parity vector): Pillar.Update calls AddReward for EVERY
// epoch backer even when backer weight is 0 or toGive == 0 (persisting the
// 64-byte [0x80] and [0x84] zero reward records into ChangesHash), while
// preserving the backersTotal == 0 fallback to RewardWithdrawAddress.
// Also verifies P4-09 custom DynamicPlasmaSporkID routing in Pillar.Update.
func TestP4_02_PillarUpdateZeroWeightAndZeroToGiveBackersWriteRewardRecords(t *testing.T) {
	t.Parallel()
	const t0 = uint64(1_700_000_000)
	params := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)

	var prod1, rew1, stake1, backerPos, backerZero types.Address
	prod1[19], rew1[19], stake1[19], backerPos[19], backerZero[19] = 1, 2, 3, 4, 5
	var prod2, rew2, stake2, backerZeroShare types.Address
	prod2[19], rew2[19], stake2[19], backerZeroShare[19] = 11, 12, 13, 14
	var prod3, rew3, stake3, backerAllZero types.Address
	prod3[19], rew3[19], stake3[19], backerAllZero[19] = 21, 22, 23, 24

	ticker := election.NewTicker(t0)
	prov := &mockEpochStats{
		ticker: ticker,
		stats: map[uint64]*engine.EpochStats{
			0: {
				TotalWeight: common.FromUint64(300),
				Pillars: map[string]*engine.PillarEpochStat{
					"P1": {Name: "P1", ProducedBlockNum: 10, ExpectedBlockNum: 10, Weight: common.FromUint64(100)},
					"P2": {Name: "P2", ProducedBlockNum: 10, ExpectedBlockNum: 10, Weight: common.FromUint64(100)},
					"P3": {Name: "P3", ProducedBlockNum: 10, ExpectedBlockNum: 10, Weight: common.FromUint64(100)},
				},
			},
		},
		delegations: map[uint64]map[string]*engine.PillarDelegationDetail{
			0: {
				"P1": {
					Name:   "P1",
					Weight: common.FromUint64(100),
					Backers: map[types.Address]common.Uint256{
						backerPos:  common.FromUint64(100),
						backerZero: common.ZeroUint256(), // 0-weight backer alongside positive backer!
					},
				},
				"P2": {
					Name:   "P2",
					Weight: common.FromUint64(100),
					Backers: map[types.Address]common.Uint256{
						backerZeroShare: common.FromUint64(100), // giveBlock=0, giveDelegate=0 -> toGive == 0!
					},
				},
				"P3": {
					Name:   "P3",
					Weight: common.FromUint64(100),
					Backers: map[types.Address]common.Uint256{
						backerAllZero: common.ZeroUint256(), // backersTotal == 0 fallback!
					},
				},
			},
		},
	}

	ctx := newPillarTestCtx(400, t0+86_400+3_600, params)
	ctx.provider = prov
	_ = pillar.SavePillarInfo(ctx, &pillar.PillarInfo{
		Name: "P1", BlockProducingAddress: prod1, RewardWithdrawAddress: rew1, StakeAddress: stake1,
		Amount: common.FromUint64(1_500_000_000_000), RegistrationTime: int64(t0),
		GiveBlockRewardPercentage: 0, GiveDelegateRewardPercentage: 100, PillarType: pillar.PillarTypeNormal,
	})
	_ = pillar.SavePillarInfo(ctx, &pillar.PillarInfo{
		Name: "P2", BlockProducingAddress: prod2, RewardWithdrawAddress: rew2, StakeAddress: stake2,
		Amount: common.FromUint64(1_500_000_000_000), RegistrationTime: int64(t0),
		GiveBlockRewardPercentage: 0, GiveDelegateRewardPercentage: 0, PillarType: pillar.PillarTypeNormal,
	})
	_ = pillar.SavePillarInfo(ctx, &pillar.PillarInfo{
		Name: "P3", BlockProducingAddress: prod3, RewardWithdrawAddress: rew3, StakeAddress: stake3,
		Amount: common.FromUint64(1_500_000_000_000), RegistrationTime: int64(t0),
		GiveBlockRewardPercentage: 50, GiveDelegateRewardPercentage: 50, PillarType: pillar.PillarTypeNormal,
	})

	contract := pillar.NewContract(params)
	updM, _ := contract.GetMethod(abi_common.SelectorUpdate)
	if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: stake1, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("Pillar.Update: %v", err)
	}

	zero64 := make([]byte, 64)
	checkZeroRecordWritten := func(label string, addr types.Address) {
		t.Helper()
		depKey := abi_common.RewardDepositKey(addr)
		depRaw, err := ctx.GetStorage(depKey[:])
		if err != nil || !bytes.Equal(depRaw, zero64) {
			t.Fatalf("%s [0x80] RewardDeposit raw = (%x, %v), want 64 zero bytes written", label, depRaw, err)
		}
		histKey := abi_common.RewardDepositHistoryKey(addr, 0)
		histRaw, err := ctx.GetStorage(histKey[:])
		if err != nil || !bytes.Equal(histRaw, zero64) {
			t.Fatalf("%s [0x84] RewardDepositHistory raw = (%x, %v), want 64 zero bytes written", label, histRaw, err)
		}
	}

	// Case A: zero-weight backer on P1 MUST have both [0x80] and [0x84] zero records written.
	checkZeroRecordWritten("P1 zero-weight backer", backerZero)
	rPos, err := abi_common.GetRewardDepositHistory(ctx, backerPos, 0)
	if err != nil || rPos.Znn.IsZero() {
		t.Fatalf("P1 positive backer reward = (%s, %v), want > 0", rPos.Znn, err)
	}

	// Case B: backer on P2 (toGive == 0) MUST still have both [0x80] and [0x84] zero records written!
	checkZeroRecordWritten("P2 zero-toGive backer", backerZeroShare)

	// Case C: P3 (backersTotal == 0 with toGive > 0) MUST credit full reward (including fallback) to rew3!
	rP2, _ := abi_common.GetRewardDepositHistory(ctx, rew2, 0)
	rP3, _ := abi_common.GetRewardDepositHistory(ctx, rew3, 0)
	if rP3.Znn != rP2.Znn || rP3.Znn.IsZero() {
		t.Fatalf("P3 backersTotal==0 fallback reward = %s, want equal to P2 full reward %s", rP3.Znn, rP2.Znn)
	}

	// P4-09: custom DynamicPlasmaSporkID in ProtocolParams controls 50-epoch cap!
	customDP := types.Hash{0xbb, 0x05}
	cfg := params.Config()
	cfg.DynamicPlasmaSporkID = customDP
	cfg.ImplementedSporks[5].ID = customDP
	customParams, err := common.NewProtocolParams(cfg)
	if err != nil {
		t.Fatalf("NewProtocolParams: %v", err)
	}
	ctxCustomDP := newPillarTestCtx(300, t0+65*86_400+3_600, customParams)
	for _, nm := range []string{"P1", "P2", "P3"} {
		info, _ := pillar.GetPillarInfo(ctx, nm)
		if info != nil {
			_ = pillar.SavePillarInfo(ctxCustomDP, info)
		}
	}
	ctxCustomDP.provider = prov
	ctxCustomDP.sporks[customDP] = true // ONLY custom ID active, NOT default global!
	if _, err := pillar.NewContract(customParams).GetMethod(abi_common.SelectorUpdate); !err {
		t.Fatalf("missing Update method")
	}
	updCustom, _ := pillar.NewContract(customParams).GetMethod(abi_common.SelectorUpdate)
	if _, err := updCustom.ReceiveBlock(ctxCustomDP, &nom.AccountBlock{Address: stake1, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("custom DP Update: %v", err)
	}
	le, _ := abi_common.GetLastEpochUpdate(ctxCustomDP)
	if le.LastEpoch != 49 {
		t.Fatalf("custom DP LastEpoch = %d, want 49 (50-epoch cap via custom ProtocolParams.DynamicPlasmaSporkID)", le.LastEpoch)
	}
}

// TestPillarGiveSplitVectorsThroughProductionUpdate verifies Pillar reward split
// boundary vectors ((0,0), (100,0), (0,100), (100,100)) AND fractional combined-numerator
// flooring ((gb*blockReward + gd*delReward)/100, NOT floor(gb*blockReward/100)+floor(gd*delReward/100))
// directly through production Pillar.Update().
func TestPillarGiveSplitVectorsThroughProductionUpdate(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000

	runSplitCase := func(
		t *testing.T,
		params *common.ProtocolParams,
		gb, gd uint8,
		produced, expected uint32,
		pillarWeight, totalWeight uint64,
		wantGive, wantOwner uint64,
	) {
		t.Helper()
		contract := pillar.NewContract(params)
		updM, ok := contract.GetMethod(pillar.SelectorUpdate)
		if !ok {
			t.Fatalf("missing Pillar.Update method")
		}
		ctx := newPillarTestCtx(300, t0+1*86_400+3_600, params)
		stakeAddr := types.Address{0x00, 0xa1}
		prodAddr := types.Address{0x00, 0xa2}
		rewAddr := types.Address{0x00, 0xa3}
		backerAddr := types.Address{0x00, 0xa4}

		if err := pillar.SavePillarInfo(ctx, &pillar.PillarInfo{
			Name:                         "SplitP",
			BlockProducingAddress:        prodAddr,
			RewardWithdrawAddress:        rewAddr,
			StakeAddress:                 stakeAddr,
			Amount:                       common.FromUint64(1_500_000_000_000),
			RegistrationTime:             int64(t0),
			GiveBlockRewardPercentage:    gb,
			GiveDelegateRewardPercentage: gd,
			PillarType:                   pillar.PillarTypeNormal,
		}); err != nil {
			t.Fatalf("SavePillarInfo: %v", err)
		}
		ctx.provider = &mockEpochStats{
			ticker: election.NewTicker(t0),
			stats: map[uint64]*engine.EpochStats{
				0: {
					TotalWeight: common.FromUint64(totalWeight),
					Pillars: map[string]*engine.PillarEpochStat{
						"SplitP": {
							Name:             "SplitP",
							ProducedBlockNum: produced,
							ExpectedBlockNum: expected,
							Weight:           common.FromUint64(pillarWeight),
						},
					},
				},
			},
			delegations: map[uint64]map[string]*engine.PillarDelegationDetail{
				0: {
					"SplitP": {
						Name:   "SplitP",
						Weight: common.FromUint64(pillarWeight),
						Backers: map[types.Address]common.Uint256{
							backerAddr: common.FromUint64(pillarWeight),
						},
					},
				},
			},
		}

		if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: stakeAddr, Data: abi_common.PackUpdate()}); err != nil {
			t.Fatalf("Pillar.Update(gb=%d, gd=%d): %v", gb, gd, err)
		}
		ownerRec, err := abi_common.GetRewardDepositHistory(ctx, rewAddr, 0)
		if err != nil {
			t.Fatalf("GetRewardDepositHistory(owner): %v", err)
		}
		backerRec, err := abi_common.GetRewardDepositHistory(ctx, backerAddr, 0)
		if err != nil {
			t.Fatalf("GetRewardDepositHistory(backer): %v", err)
		}
		gotOwner, _ := ownerRec.Znn.Uint64()
		gotGive, _ := backerRec.Znn.Uint64()
		if gotGive != wantGive || gotOwner != wantOwner {
			t.Fatalf("give(%d,%d) through Pillar.Update = (give=%d, owner=%d), want (give=%d, owner=%d)",
				gb, gd, gotGive, gotOwner, wantGive, wantOwner)
		}
	}

	// 1. Alphanet epoch 0: prodPerMom = 83_333_333 (odd), delPerMom = 40_000_000.
	//    With produced=1, expected=1, weight=1, totalWeight=1 => blockReward=83_333_333, delReward=40_000_000.
	alphanet := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	const alphaBR, alphaDR uint64 = 83_333_333, 40_000_000
	boundaryCases := []struct {
		name      string
		gb, gd    uint8
		wantGive  uint64
		wantOwner uint64
	}{
		{"0_0", 0, 0, 0, alphaBR + alphaDR},
		{"100_0", 100, 0, alphaBR, alphaDR},
		{"0_100", 0, 100, alphaDR, alphaBR},
		{"100_100", 100, 100, alphaBR + alphaDR, 0},
	}
	for _, tc := range boundaryCases {
		t.Run("alphanet_"+tc.name, func(t *testing.T) {
			runSplitCase(t, alphanet, tc.gb, tc.gd, 1, 1, 1, 1, tc.wantGive, tc.wantOwner)
		})
	}

	// 2. Alphanet odd-reward fractional case:
	//    weight=1, totalWeight=40_000_000 => blockReward=83_333_333, delReward=1.
	//    At (50, 50): combined floor((50*83_333_333 + 50*1)/100) = 41_666_667 (owner = 41_666_667),
	//    whereas separate flooring would erroneously yield 41_666_666!
	t.Run("alphanet_fractional_50_50", func(t *testing.T) {
		runSplitCase(t, alphanet, 50, 50, 1, 1, 1, 40_000_000, 41_666_667, 41_666_667)
	})

	// 3. Minimal unit fractional case: blockReward=1, delReward=1 at (50%, 50%) => toGive=1, owner=1
	//    (separate flooring would give 0 toGive and 2 to owner).
	unitParams, err := alphanet.With(func(c *common.ProtocolParamsConfig) {
		c.PillarProducingZnnSharePct = 37
		c.PillarDelegationZnnSharePct = 37
		c.SentinelZnnSharePct = 13
		c.LiquidityZnnSharePct = 13
		c.NetworkZnnRewardConfig[0] = common.FromUint64(3 * c.MomentumsPerEpoch)
	})
	if err != nil {
		t.Fatalf("custom unitParams: %v", err)
	}
	delU, prodU := unitParams.PillarRewardPerMomentum(0)
	if delU != common.OneUint256() || prodU != common.OneUint256() {
		t.Fatalf("unitParams PillarRewardPerMomentum(0) = (%s, %s), want (1, 1)", delU, prodU)
	}
	t.Run("unit_1_1_fractional_50_50", func(t *testing.T) {
		runSplitCase(t, unitParams, 50, 50, 1, 1, 1, 1, 1, 1)
	})
}

func TestListActivePillarsCanonicalOrderAndStoreLookup(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	ctx := newPillarTestCtx(100, 1_700_000_000, params)

	names := []string{"Alpha", "Beta", "Gamma", "Delta"}
	for i, name := range names {
		revokeTs := int64(0)
		if name == "Gamma" {
			revokeTs = 1_700_000_050
		}
		if err := pillar.SavePillarInfo(ctx, &pillar.PillarInfo{
			Name:                  name,
			BlockProducingAddress: types.Address{0x00, byte(0x10 + i)},
			RewardWithdrawAddress: types.Address{0x00, byte(0x20 + i)},
			StakeAddress:          types.Address{0x00, byte(0x30 + i)},
			Amount:                params.Config().PillarRegisterZnnAmount,
			RegistrationTime:      1_700_000_000,
			RevokeTime:            revokeTs,
			PillarType:            pillar.PillarTypeNormal,
		}); err != nil {
			t.Fatalf("SavePillarInfo(%s): %v", name, err)
		}
	}

	gotCtx, err := pillar.ListActivePillars(ctx)
	if err != nil {
		t.Fatalf("ListActivePillars: %v", err)
	}
	gotStore, err := pillar.ListActivePillarsFromStore(ctx.GetAccountStore())
	if err != nil {
		t.Fatalf("ListActivePillarsFromStore: %v", err)
	}
	if len(gotCtx) != 3 || len(gotStore) != 3 {
		t.Fatalf("active counts = (%d, %d), want (3, 3)", len(gotCtx), len(gotStore))
	}
	for i := range gotCtx {
		if gotCtx[i].Name != gotStore[i].Name {
			t.Fatalf("idx %d mismatch: ctx=%s store=%s", i, gotCtx[i].Name, gotStore[i].Name)
		}
		if gotCtx[i].Name == "Gamma" {
			t.Fatalf("revoked pillar Gamma must not appear in ListActivePillars")
		}
		if i > 0 {
			prevK := pillar.PillarInfoKey(gotCtx[i-1].Name)
			curK := pillar.PillarInfoKey(gotCtx[i].Name)
			if bytes.Compare(prevK[:], curK[:]) >= 0 {
				t.Fatalf("ListActivePillars not in ascending KV key order: %s (%x) >= %s (%x)",
					gotCtx[i-1].Name, prevK, gotCtx[i].Name, curK)
			}
		}
	}

	// GetPillarInfoFromStore matches existing records and returns ErrDataNonExistent for absent/nil.
	if info, err := pillar.GetPillarInfoFromStore(ctx.GetAccountStore(), "Alpha"); err != nil || info.Name != "Alpha" {
		t.Fatalf("GetPillarInfoFromStore(Alpha) = (%+v, %v), want Alpha", info, err)
	}
	if _, err := pillar.GetPillarInfoFromStore(ctx.GetAccountStore(), "Missing"); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("GetPillarInfoFromStore(Missing) = %v, want ErrDataNonExistent", err)
	}
	if _, err := pillar.GetPillarInfoFromStore(nil, "Alpha"); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("GetPillarInfoFromStore(nil) = %v, want ErrDataNonExistent", err)
	}
	if list, err := pillar.ListActivePillarsFromStore(nil); err != nil || len(list) != 0 {
		t.Fatalf("ListActivePillarsFromStore(nil) = (%v, %v), want (nil, nil)", list, err)
	}
	if _, err := pillar.ListActivePillars(nil); !vmerr.IsInternalError(err) {
		t.Fatalf("ListActivePillars(nil) = %v, want InternalError", err)
	}
}
