package swap_test

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math"
	"math/big"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/swap"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type swapTestCtx struct {
	overlay  *storage.FlatOverlay
	as       *chain.AccountStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
}

func newSwapTestCtx(height, tsUnix uint64, params *common.ProtocolParams) *swapTestCtx {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &swapTestCtx{
		overlay:  ov,
		as:       chain.NewAccountStoreOverlay(types.SwapContract, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: tsUnix},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *swapTestCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *swapTestCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *swapTestCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *swapTestCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *swapTestCtx) Params() *common.ProtocolParams                { return c.params }
func (c *swapTestCtx) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (c *swapTestCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *swapTestCtx) SporkMask() uint8                              { return 0 }
func (c *swapTestCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *swapTestCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *swapTestCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *swapTestCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *swapTestCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *swapTestCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *swapTestCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *swapTestCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.SwapContract, to, zts, amount, data)
}

func testAddr(seed byte) types.Address {
	var a types.Address
	a[0] = 0x00
	for i := 1; i < types.AddressSize; i++ {
		a[i] = seed + byte(i*3)
	}
	return a
}

// signSwap creates a recoverable secp256k1 swap signature (optionally flipped to high-S)
// over the exact Bitcoin-style double-SHA256 preimage (spec/07 §2).
func signSwap(t *testing.T, priv32 [32]byte, sender types.Address, pubKeyStrOverride string, highS bool) (pubKeyStr, sigStr string, keyIdHash types.Hash) {
	t.Helper()
	pub65, err := crypto.ScalarBaseMult(priv32)
	if err != nil {
		t.Fatalf("ScalarBaseMult: %v", err)
	}
	pubKeyStr = base64.StdEncoding.EncodeToString(pub65[:])
	if pubKeyStrOverride != "" {
		pubKeyStr = pubKeyStrOverride
	}

	const header = "Zenon secp256k1 signature:"
	body := "ZNN swap retrieve assets " + pubKeyStr + " " + sender.String()
	preimage := make([]byte, 0, 1+len(header)+1+len(body))
	preimage = append(preimage, byte(len(header)))
	preimage = append(preimage, header...)
	preimage = append(preimage, uint8(len(body)&0xff))
	preimage = append(preimage, body...)
	h1 := sha256.Sum256(preimage)
	digest := sha256.Sum256(h1[:])

	recSig, err := crypto.SignRecoverable(digest[:], priv32[:])
	if err != nil {
		t.Fatalf("SignRecoverable: %v", err)
	}

	if highS {
		// Negate s -> n - s and flip recovery parity bit v ^= 1.
		secpN, _ := new(big.Int).SetString("FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEBAAEDCE6AF48A03BBFD25E8CD0364141", 16)
		s := new(big.Int).SetBytes(recSig[32:64])
		sHigh := new(big.Int).Sub(secpN, s)
		sHigh.FillBytes(recSig[32:64])
		recSig[64] ^= 1
	}

	var wireSig [65]byte
	wireSig[0] = recSig[64] + 31
	copy(wireSig[1:65], recSig[0:64])
	sigStr = base64.StdEncoding.EncodeToString(wireSig[:])

	comp33, err := crypto.CompressPubkey(pub65[:])
	if err != nil {
		t.Fatalf("CompressPubkey: %v", err)
	}
	h160 := crypto.Hash160(comp33[:])
	keyIdHash = types.Hash(sha256.Sum256(h160[:]))
	return pubKeyStr, sigStr, keyIdHash
}

func TestSwapSelectorMatchesSHA3(t *testing.T) {
	t.Parallel()
	c := swap.NewContract(common.AlphanetParams())
	if c.Address() != types.SwapContract {
		t.Fatalf("Address = %s, want %s", c.Address(), types.SwapContract)
	}
	h := crypto.SHA3256([]byte("RetrieveAssets(string,string)"))
	var want [4]byte
	copy(want[:], h[:4])
	if swap.SelectorRetrieveAssets != want {
		t.Fatalf("SelectorRetrieveAssets = %x, want %x", swap.SelectorRetrieveAssets, want)
	}
	m, ok := c.GetMethod(swap.SelectorRetrieveAssets)
	if !ok || m.Name() != "RetrieveAssets" || m.ABI().Id() != want {
		t.Fatalf("GetMethod(RetrieveAssets) mismatch: ok=%v m=%v", ok, m)
	}
}

func TestSwapDecayExactBoundaries(t *testing.T) {
	t.Parallel()
	params := common.AlphanetParams()
	cases := []struct {
		epoch uint64
		want  uint64
	}{
		{0, 100},
		{89, 100},
		{90, 100},
		{118, 100},
		{119, 90},
		{148, 90},
		{149, 80},
		{178, 80},
		{179, 70},
		{208, 70},
		{209, 60},
		{238, 60},
		{239, 50},
		{268, 50},
		{269, 40},
		{298, 40},
		{299, 30},
		{328, 30},
		{329, 20},
		{358, 20},
		{359, 10},
		{388, 10},
		{389, 0},
		{390, 0},
		{1000, 0},
		{math.MaxUint64, 0},
	}
	for _, tc := range cases {
		if got := swap.DecayPercentage(tc.epoch, params); got != tc.want {
			t.Fatalf("DecayPercentage(epoch=%d) = %d, want %d", tc.epoch, got, tc.want)
		}
	}

	znn, qsr := swap.ApplyDecay(119, common.FromUint64(1_000), common.FromUint64(5_005), params)
	if znn != common.FromUint64(900) || qsr != common.FromUint64(4_504) {
		t.Fatalf("ApplyDecay(119) = (%s, %s), want (900, 4504)", znn, qsr)
	}
}

func TestSwapSignatureHighSBase64QuirksAndErrorOrder(t *testing.T) {
	t.Parallel()
	sender := testAddr(0x21)
	var priv [32]byte
	priv[31] = 0x19

	// 1. Standard low-S signature passes.
	pubStr, sigStr, wantHash := signSwap(t, priv, sender, "", false)
	gotHash, err := swap.CheckSwapSignature(swap.SwapCodeRetrieveAssets, sender, pubStr, sigStr)
	if err != nil || gotHash != wantHash {
		t.Fatalf("low-S CheckSwapSignature = (%s, %v), want (%s, nil)", gotHash, err, wantHash)
	}

	// 2. High-S signature MUST ALSO pass (spec/07 §2).
	pubStrHigh, sigStrHigh, wantHashHigh := signSwap(t, priv, sender, "", true)
	gotHashHigh, err := swap.CheckSwapSignature(swap.SwapCodeRetrieveAssets, sender, pubStrHigh, sigStrHigh)
	if err != nil || gotHashHigh != wantHashHigh {
		t.Fatalf("high-S CheckSwapSignature = (%s, %v), want (%s, nil)", gotHashHigh, err, wantHashHigh)
	}

	// 3. Base64 with \r\n newlines AND non-zero unused pad bits tolerated (signed over RAW pubKeyStr!).
	// 65 bytes = 87 base64 chars + "="; last data char has 2 unused low bits.
	b64Chars := []byte(pubStr)
	alphabet := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	idx := -1
	for i := 0; i < len(alphabet); i++ {
		if alphabet[i] == b64Chars[len(b64Chars)-2] {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatalf("unexpected base64 char %q", b64Chars[len(b64Chars)-2])
	}
	b64Chars[len(b64Chars)-2] = alphabet[idx^0x03] // set non-zero unused pad bits!
	quirkyPubStr := string(b64Chars[:20]) + "\r\n" + string(b64Chars[20:])
	_, quirkySigStr, quirkyWant := signSwap(t, priv, sender, quirkyPubStr, false)
	quirkyGot, err := swap.CheckSwapSignature(swap.SwapCodeRetrieveAssets, sender, quirkyPubStr, quirkySigStr)
	if err != nil || quirkyGot != quirkyWant {
		t.Fatalf("quirky base64 CheckSwapSignature = (%s, %v), want (%s, nil)", quirkyGot, err, quirkyWant)
	}

	// 4. Ordered error checks:
	// - Invalid swap code -> ErrInvalidSwapCode
	if _, err := swap.CheckSwapSignature(99, sender, pubStr, sigStr); !errors.Is(err, vmerr.ErrInvalidSwapCode) {
		t.Fatalf("bad swapCode: got %v, want ErrInvalidSwapCode", err)
	}
	// - Bad base64 pubKey -> ErrInvalidB64Decode
	if _, err := swap.CheckSwapSignature(1, sender, "!!!bad!!!", sigStr); !errors.Is(err, vmerr.ErrInvalidB64Decode) {
		t.Fatalf("bad pubKey b64: got %v, want ErrInvalidB64Decode", err)
	}
	// - Wrong length pubKey (33B instead of 65B) -> ErrInvalidB64Decode (spec/07 §2!)
	shortPub := base64.StdEncoding.EncodeToString(make([]byte, 33))
	if _, err := swap.CheckSwapSignature(1, sender, shortPub, sigStr); !errors.Is(err, vmerr.ErrInvalidB64Decode) {
		t.Fatalf("33B pubKey: got %v, want ErrInvalidB64Decode", err)
	}
	// - Bad base64 sig -> ErrInvalidB64Decode
	if _, err := swap.CheckSwapSignature(1, sender, pubStr, "!!!bad!!!"); !errors.Is(err, vmerr.ErrInvalidB64Decode) {
		t.Fatalf("bad sig b64: got %v, want ErrInvalidB64Decode", err)
	}
	// - Wrong length sig (64B instead of 65B) -> ErrInvalidSignature (spec/07 §2!)
	shortSig := base64.StdEncoding.EncodeToString(make([]byte, 64))
	if _, err := swap.CheckSwapSignature(1, sender, pubStr, shortSig); !errors.Is(err, vmerr.ErrInvalidSignature) {
		t.Fatalf("64B sig: got %v, want ErrInvalidSignature", err)
	}
	// - Wrong sender -> recovered pubkey != pubKeyBytes -> ErrInvalidSignature
	if _, err := swap.CheckSwapSignature(1, testAddr(0x99), pubStr, sigStr); !errors.Is(err, vmerr.ErrInvalidSignature) {
		t.Fatalf("wrong sender: got %v, want ErrInvalidSignature", err)
	}
}

func TestSwapRetrieveAssetsBareKeyDecayMintAndClaimOnce(t *testing.T) {
	t.Parallel()

	const genesisTs = int64(1_700_000_000)
	params := common.AlphanetParams().WithGenesis(genesisTs, [20]byte{})
	c := swap.NewContract(params)
	method, _ := c.GetMethod(swap.SelectorRetrieveAssets)

	sender := testAddr(0x33)
	var priv [32]byte
	priv[31] = 0x2a
	pubStr, sigStr, keyIdHash := signSwap(t, priv, sender, "", true) // high-S!

	data, err := swap.ABI().PackMethod("RetrieveAssets", pubStr, sigStr)
	if err != nil {
		t.Fatalf("PackMethod: %v", err)
	}

	// Non-zero send amount -> ErrInvalidTokenOrAmount.
	badAmtBlk := &nom.AccountBlock{
		Address:       sender,
		ToAddress:     types.SwapContract,
		Amount:        common.FromUint64(1),
		TokenStandard: types.ZnnTokenStandard,
		Data:          data,
	}
	if err := method.ValidateSendBlock(badAmtBlk); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("non-zero amount: got %v, want ErrInvalidTokenOrAmount", err)
	}

	// Epoch 119 -> 90% claimable (spec/07 §2).
	epoch119Ts := uint64(genesisTs + 119*86_400 + 10)
	ctx := newSwapTestCtx(100, epoch119Ts, params)

	// Missing entry -> ErrDataNonExistent.
	sendBlk := &nom.AccountBlock{
		Address:   sender,
		ToAddress: types.SwapContract,
		Data:      append([]byte(nil), data...),
	}
	if err := method.ValidateSendBlock(sendBlk); err != nil {
		t.Fatalf("ValidateSendBlock valid: %v", err)
	}
	if _, err := method.ReceiveBlock(ctx, sendBlk); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("missing swap entry: got %v, want ErrDataNonExistent", err)
	}

	// Seed entry at BARE 32-byte keyIdHash[32] (ZERO prefix byte!).
	if err := swap.SaveSwapEntry(ctx, &swap.SwapEntry{
		KeyIdHash: keyIdHash,
		Znn:       common.FromUint64(1_000_000_000), // 10 ZNN
		Qsr:       common.FromUint64(5_000_000_000), // 50 QSR
	}); err != nil {
		t.Fatalf("SaveSwapEntry: %v", err)
	}
	// Verify raw storage key is literally the 32-byte keyIdHash.
	rawVal, ok, err := ctx.as.GetStorage(keyIdHash[:])
	if err != nil || !ok || len(rawVal) != 64 {
		t.Fatalf("bare 32B storage key check failed: ok=%v len=%d err=%v", ok, len(rawVal), err)
	}

	// Claim at epoch 119 -> 90% = 9 ZNN & 45 QSR, both outer ContractSends use TokenStandard = ZNN!
	emitted, err := method.ReceiveBlock(ctx, sendBlk)
	if err != nil {
		t.Fatalf("ReceiveBlock valid claim: %v", err)
	}
	if len(emitted) != 2 {
		t.Fatalf("emitted %d blocks, want 2 (ZNN + QSR Mint)", len(emitted))
	}
	for i, blk := range emitted {
		if blk.ToAddress != types.TokenContract || blk.TokenStandard != types.ZnnTokenStandard || !blk.Amount.IsZero() {
			t.Fatalf("emitted[%d] outer header wrong: to=%s zts=%s amt=%s", i, blk.ToAddress, blk.TokenStandard, blk.Amount)
		}
		var mp token.MintParam
		if err := token.ABI().UnpackMethod(&mp, "Mint", blk.Data); err != nil {
			t.Fatalf("UnpackMethod Mint[%d]: %v", i, err)
		}
		if mp.ReceiveAddress != sender {
			t.Fatalf("Mint[%d] recipient = %s, want %s", i, mp.ReceiveAddress, sender)
		}
		if i == 0 && (mp.TokenStandard != types.ZnnTokenStandard || mp.Amount != common.FromUint64(900_000_000)) {
			t.Fatalf("Mint[0] = (%s, %s), want (ZNN, 900000000)", mp.TokenStandard, mp.Amount)
		}
		if i == 1 && (mp.TokenStandard != types.QsrTokenStandard || mp.Amount != common.FromUint64(4_500_000_000)) {
			t.Fatalf("Mint[1] = (%s, %s), want (QSR, 4500000000)", mp.TokenStandard, mp.Amount)
		}
	}

	// Claimed entry MUST be overwritten with (0, 0) and NEVER deleted!
	rawAfter, okAfter, err := ctx.as.GetStorage(keyIdHash[:])
	if err != nil || !okAfter || len(rawAfter) != 64 {
		t.Fatalf("claimed entry must remain stored as (0, 0), got ok=%v len=%d err=%v", okAfter, len(rawAfter), err)
	}
	afterEntry, err := swap.GetSwapEntry(ctx, keyIdHash)
	if err != nil || !afterEntry.Znn.IsZero() || !afterEntry.Qsr.IsZero() {
		t.Fatalf("afterEntry = (%+v, %v), want (0, 0)", afterEntry, err)
	}

	// Second claim MUST fail with ErrDataNonExistent!
	if _, err := method.ReceiveBlock(ctx, sendBlk); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("second claim: got %v, want ErrDataNonExistent", err)
	}

	// Epoch 389 (0% decay): non-zero pre-decay entry claims cleanly emitting 0 blocks and zeroes entry!
	var priv2 [32]byte
	priv2[31] = 0x2b
	pub2, sig2, key2 := signSwap(t, priv2, sender, "", false)
	data2, _ := swap.ABI().PackMethod("RetrieveAssets", pub2, sig2)
	epoch389Ts := uint64(genesisTs + 389*86_400 + 1)
	ctx389 := newSwapTestCtx(200, epoch389Ts, params)
	if err := swap.SaveSwapEntry(ctx389, &swap.SwapEntry{
		KeyIdHash: key2,
		Znn:       common.FromUint64(500),
		Qsr:       common.FromUint64(500),
	}); err != nil {
		t.Fatalf("SaveSwapEntry 389: %v", err)
	}
	send2 := &nom.AccountBlock{Address: sender, ToAddress: types.SwapContract, Data: data2}
	emitted389, err := method.ReceiveBlock(ctx389, send2)
	if err != nil || len(emitted389) != 0 {
		t.Fatalf("epoch 389 claim: emitted=%d err=%v, want (0, nil)", len(emitted389), err)
	}
	e389, err := swap.GetSwapEntry(ctx389, key2)
	if err != nil || !e389.Znn.IsZero() || !e389.Qsr.IsZero() {
		t.Fatalf("epoch 389 entry not zeroed: %+v %v", e389, err)
	}
	if _, err := method.ReceiveBlock(ctx389, send2); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("epoch 389 second claim: got %v, want ErrDataNonExistent", err)
	}
}

// TestP5_18_RetrieveAssetsValidatesSignatureBeforeAmount verifies P5-18:
// Swap.RetrieveAssets runs full base64 pubkey/signature validation BEFORE
// checking block.Amount == 0 (ErrInvalidTokenOrAmount).
func TestP5_18_RetrieveAssetsValidatesSignatureBeforeAmount(t *testing.T) {
	t.Parallel()
	const genesisTs = int64(1_700_000_000)
	params := common.AlphanetParams().WithGenesis(genesisTs, [20]byte{})
	c := swap.NewContract(params)
	method, _ := c.GetMethod(swap.SelectorRetrieveAssets)
	ctx := newSwapTestCtx(100, uint64(genesisTs+10), params)

	sender := testAddr(0x77)
	var priv [32]byte
	priv[31] = 0x3b
	pubStr, sigStr, _ := signSwap(t, priv, sender, "", false)

	// 1. Invalid base64 pubkey + Amount > 0 -> ErrInvalidB64Decode (NOT ErrInvalidTokenOrAmount!).
	badPubData, _ := swap.ABI().PackMethod("RetrieveAssets", "!!!bad-b64!!!", sigStr)
	badPubBlk := &nom.AccountBlock{
		Address: sender, ToAddress: types.SwapContract,
		Amount: common.FromUint64(5), TokenStandard: types.ZnnTokenStandard, Data: badPubData,
	}
	if err := method.ValidateSendBlock(badPubBlk); !errors.Is(err, vmerr.ErrInvalidB64Decode) {
		t.Fatalf("P5-18 bad pubkey b64 with Amount>0 ValidateSendBlock: got %v, want ErrInvalidB64Decode", err)
	}
	if _, err := method.ReceiveBlock(ctx, badPubBlk); !errors.Is(err, vmerr.ErrInvalidB64Decode) {
		t.Fatalf("P5-18 bad pubkey b64 with Amount>0 ReceiveBlock: got %v, want ErrInvalidB64Decode", err)
	}

	// 2. Valid base64 pubkey, bad signature + Amount > 0 -> ErrInvalidSignature (NOT ErrInvalidTokenOrAmount!).
	badSigData, _ := swap.ABI().PackMethod("RetrieveAssets", pubStr, base64.StdEncoding.EncodeToString(make([]byte, 64)))
	badSigBlk := &nom.AccountBlock{
		Address: sender, ToAddress: types.SwapContract,
		Amount: common.FromUint64(5), TokenStandard: types.ZnnTokenStandard, Data: badSigData,
	}
	if err := method.ValidateSendBlock(badSigBlk); !errors.Is(err, vmerr.ErrInvalidSignature) {
		t.Fatalf("P5-18 bad signature with Amount>0 ValidateSendBlock: got %v, want ErrInvalidSignature", err)
	}
	if _, err := method.ReceiveBlock(ctx, badSigBlk); !errors.Is(err, vmerr.ErrInvalidSignature) {
		t.Fatalf("P5-18 bad signature with Amount>0 ReceiveBlock: got %v, want ErrInvalidSignature", err)
	}

	// 3. Valid signature + Amount > 0 -> ErrInvalidTokenOrAmount!
	goodSigData, _ := swap.ABI().PackMethod("RetrieveAssets", pubStr, sigStr)
	goodSigBlk := &nom.AccountBlock{
		Address: sender, ToAddress: types.SwapContract,
		Amount: common.FromUint64(5), TokenStandard: types.ZnnTokenStandard, Data: goodSigData,
	}
	if err := method.ValidateSendBlock(goodSigBlk); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("P5-18 valid signature with Amount>0 ValidateSendBlock: got %v, want ErrInvalidTokenOrAmount", err)
	}
}
