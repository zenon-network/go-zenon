package ptlc_test

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/htlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/ptlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type ptlcTestCtx struct {
	overlay  *storage.FlatOverlay
	as       *chain.AccountStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
}

func newPtlcTestCtx(height, tsUnix uint64, params *common.ProtocolParams) *ptlcTestCtx {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &ptlcTestCtx{
		overlay:  ov,
		as:       chain.NewAccountStoreOverlay(types.PtlcContract, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: tsUnix},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *ptlcTestCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *ptlcTestCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *ptlcTestCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *ptlcTestCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *ptlcTestCtx) Params() *common.ProtocolParams                { return c.params }
func (c *ptlcTestCtx) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (c *ptlcTestCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *ptlcTestCtx) SporkMask() uint8                              { return 0 }
func (c *ptlcTestCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *ptlcTestCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *ptlcTestCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *ptlcTestCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *ptlcTestCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *ptlcTestCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *ptlcTestCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *ptlcTestCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.PtlcContract, to, zts, amount, data)
}

func testAddr(seed byte) types.Address {
	var a types.Address
	a[0] = 0x00
	for i := 1; i < types.AddressSize; i++ {
		a[i] = seed + byte(i*7)
	}
	return a
}

func edKP(seedByte byte) (ed25519.PublicKey, ed25519.PrivateKey) {
	var seed [ed25519.SeedSize]byte
	for i := range seed {
		seed[i] = seedByte + byte(i*13)
	}
	priv := ed25519.NewKeyFromSeed(seed[:])
	return priv.Public().(ed25519.PublicKey), priv
}

func TestPtlcSelectorsMatchSHA3AndNoProxyToggles(t *testing.T) {
	t.Parallel()
	c := ptlc.NewContract(common.AlphanetParams())
	if c.Address() != types.PtlcContract {
		t.Fatalf("Address = %s, want %s", c.Address(), types.PtlcContract)
	}

	checks := []struct {
		name string
		sig  string
		want [4]byte
	}{
		{"Create", "Create(int64,uint8,bytes,address)", ptlc.SelectorCreate},
		{"CreateWithReclaimLock", "CreateWithReclaimLock(int64,uint8,bytes,address,uint8,bytes)", ptlc.SelectorCreateWithReclaimLock},
		{"Unlock", "Unlock(hash,bytes)", ptlc.SelectorUnlock},
		{"ProxyUnlock", "ProxyUnlock(hash,address,bytes)", ptlc.SelectorProxyUnlock},
		{"Reclaim", "Reclaim(hash)", ptlc.SelectorReclaim},
		{"ReclaimWithSignature", "ReclaimWithSignature(hash,bytes)", ptlc.SelectorReclaimWithSignature},
	}
	for _, tc := range checks {
		h := crypto.SHA3256([]byte(tc.sig))
		var got [4]byte
		copy(got[:], h[:4])
		if got != tc.want {
			t.Fatalf("%s selector = %x, want %x", tc.name, got, tc.want)
		}
		m, ok := c.GetMethod(tc.want)
		if !ok || m.Name() != tc.name || m.ABI().Id() != tc.want {
			t.Fatalf("GetMethod(%s) mismatch: ok=%v m=%v", tc.name, ok, m)
		}
	}

	// PTLC MUST NOT expose HTLC's Allow/DenyProxyUnlock selectors!
	if _, ok := c.GetMethod(htlc.SelectorDenyProxyUnlock); ok {
		t.Fatalf("PtlcContract must not expose DenyProxyUnlock")
	}
	if _, ok := c.GetMethod(htlc.SelectorAllowProxyUnlock); ok {
		t.Fatalf("PtlcContract must not expose AllowProxyUnlock")
	}
}

func TestPtlcEd25519TorsionRejectionAndWildcardProxyUnlock(t *testing.T) {
	t.Parallel()
	params := common.AlphanetParams()
	c := ptlc.NewContract(params)
	createM, _ := c.GetMethod(ptlc.SelectorCreate)
	proxyUnlockM, _ := c.GetMethod(ptlc.SelectorProxyUnlock)

	alice := testAddr(0x01)
	bob := testAddr(0x02)
	relayer := testAddr(0x03)

	// All 8 Ed25519 small-order torsion points MUST be rejected with ErrInvalidPointLock!
	torsionHex := []string{
		"0100000000000000000000000000000000000000000000000000000000000000", // Identity (0, 1)
		"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // Order 2 (0, -1)
		"0000000000000000000000000000000000000000000000000000000000000000", // Order 4
		"0000000000000000000000000000000000000000000000000000000000000080", // Order 4
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a", // Order 8
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac03fa", // Order 8
		"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05", // Order 8
		"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc85", // Order 8
	}
	for i, hx := range torsionHex {
		pt, err := hex.DecodeString(hx)
		if err != nil {
			t.Fatalf("decode torsion[%d]: %v", i, err)
		}
		if err := ptlc.ValidatePointLock(ptlc.PointTypeEd25519, pt, true); !errors.Is(err, vmerr.ErrInvalidPointLock) {
			t.Fatalf("torsion[%d] (%s): got %v, want ErrInvalidPointLock", i, hx, err)
		}
		data, _ := ptlc.ABI().PackMethod("Create", int64(2000), ptlc.PointTypeEd25519, pt, types.ZeroAddress)
		if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: alice, Amount: common.FromUint64(10), Data: data}); !errors.Is(err, vmerr.ErrInvalidPointLock) {
			t.Fatalf("Create with torsion[%d]: got %v, want ErrInvalidPointLock", i, err)
		}
	}

	// Embedded contract address as destination -> ErrInvalidDestination.
	pub, priv := edKP(0x41)
	badDestData, _ := ptlc.ABI().PackMethod("Create", int64(2000), ptlc.PointTypeEd25519, []byte(pub), types.PlasmaContract)
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: alice, Amount: common.FromUint64(10), Data: badDestData}); !errors.Is(err, vmerr.ErrInvalidDestination) {
		t.Fatalf("embedded contract destination: got %v, want ErrInvalidDestination", err)
	}

	// Valid Ed25519 PTLC with wildcard Destination = ZeroAddress -> relayer ProxyUnlocks paying Bob!
	ctx := newPtlcTestCtx(10, 1000, params)
	id := types.Hash{0x11}
	createData, _ := ptlc.ABI().PackMethod("Create", int64(2000), ptlc.PointTypeEd25519, []byte(pub), types.ZeroAddress)
	if _, err := createM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: id, ChainIdentifier: 1, Address: alice, Amount: common.FromUint64(800), TokenStandard: types.ZnnTokenStandard, Data: createData,
	}); err != nil {
		t.Fatalf("Create Ed25519: %v", err)
	}

	msg32 := ptlc.UnlockMessageHash(1, ptlc.PointTypeEd25519, id, bob)
	sig := ed25519.Sign(priv, msg32[:])

	// Wrong destination in ProxyUnlock (signed for Bob, submitted for Relayer) -> ErrInvalidPointSignature!
	badProxyData, _ := ptlc.ABI().PackMethod("ProxyUnlock", id, relayer, sig)
	if _, err := proxyUnlockM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: relayer, Data: badProxyData}); !errors.Is(err, vmerr.ErrInvalidPointSignature) {
		t.Fatalf("ProxyUnlock wrong dest sig: got %v, want ErrInvalidPointSignature", err)
	}

	// Correct destination (Bob) via Relayer succeeds and pays Bob!
	goodProxyData, _ := ptlc.ABI().PackMethod("ProxyUnlock", id, bob, sig)
	emitted, err := proxyUnlockM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: relayer, Data: goodProxyData})
	if err != nil || len(emitted) != 1 || emitted[0].ToAddress != bob || emitted[0].Amount != common.FromUint64(800) {
		t.Fatalf("ProxyUnlock valid: emitted=%+v err=%v", emitted, err)
	}
	// Double unlock -> ErrDataNonExistent.
	if _, err := proxyUnlockM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: relayer, Data: goodProxyData}); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("double ProxyUnlock: got %v, want ErrDataNonExistent", err)
	}
}

func TestPtlcBIP340Raw32MsgSigOrderAndReclaimWithSignature(t *testing.T) {
	t.Parallel()
	params := common.AlphanetParams()
	c := ptlc.NewContract(params)
	createRLM, _ := c.GetMethod(ptlc.SelectorCreateWithReclaimLock)
	unlockM, _ := c.GetMethod(ptlc.SelectorUnlock)
	reclaimM, _ := c.GetMethod(ptlc.SelectorReclaim)
	reclaimSigM, _ := c.GetMethod(ptlc.SelectorReclaimWithSignature)

	alice := testAddr(0x21)
	bob := testAddr(0x22)

	var unlockPriv [32]byte
	unlockPriv[31] = 0x17
	unlockXOnly, err := crypto.BIP340Pubkey(unlockPriv[:])
	if err != nil {
		t.Fatalf("BIP340Pubkey unlock: %v", err)
	}
	var reclaimPriv [32]byte
	reclaimPriv[31] = 0x29
	reclaimXOnly, err := crypto.BIP340Pubkey(reclaimPriv[:])
	if err != nil {
		t.Fatalf("BIP340Pubkey reclaim: %v", err)
	}
	var auxRand [32]byte
	auxRand[0] = 0x42

	// BIP-340 signature parse (r >= p or s >= n) MUST return ErrInvalidPointSignature
	// BEFORE lift_x returns ErrInvalidPointLock (spec/07 §4)!
	badPointLock := make([]byte, 32)
	for i := range badPointLock {
		badPointLock[i] = 0xff // >= secp256k1 p -> fails lift_x
	}
	badRSig := make([]byte, 64)
	for i := 0; i < 32; i++ {
		badRSig[i] = 0xff // r >= p
	}
	if err := ptlc.VerifyWitness(ptlc.PointTypeBIP340, badPointLock, [32]byte{1}, badRSig); !errors.Is(err, vmerr.ErrInvalidPointSignature) {
		t.Fatalf("BIP-340 r>=p with bad lock: got %v, want ErrInvalidPointSignature BEFORE ErrInvalidPointLock", err)
	}
	badSSig := make([]byte, 64)
	badSSig[31] = 1 // r = 1 < p
	for i := 32; i < 64; i++ {
		badSSig[i] = 0xff // s >= n
	}
	if err := ptlc.VerifyWitness(ptlc.PointTypeBIP340, badPointLock, [32]byte{1}, badSSig); !errors.Is(err, vmerr.ErrInvalidPointSignature) {
		t.Fatalf("BIP-340 s>=n with bad lock: got %v, want ErrInvalidPointSignature BEFORE ErrInvalidPointLock", err)
	}
	goodParseSig := make([]byte, 64)
	goodParseSig[31] = 1
	goodParseSig[63] = 1
	if err := ptlc.VerifyWitness(ptlc.PointTypeBIP340, badPointLock, [32]byte{1}, goodParseSig); !errors.Is(err, vmerr.ErrInvalidPointLock) {
		t.Fatalf("BIP-340 valid sig parse with bad lock: got %v, want ErrInvalidPointLock", err)
	}

	// CreateWithReclaimLock with Secp256k1Point as reclaim lock MUST fail with ErrInvalidPointType!
	secpLock33, _ := crypto.ScalarBaseMultCompressed(reclaimPriv)
	badSecpRL, _ := ptlc.ABI().PackMethod("CreateWithReclaimLock", int64(2000), ptlc.PointTypeBIP340, unlockXOnly[:], bob, ptlc.PointTypeSecp256k1Point, secpLock33[:])
	if err := createRLM.ValidateSendBlock(&nom.AccountBlock{Address: alice, Amount: common.FromUint64(100), Data: badSecpRL}); !errors.Is(err, vmerr.ErrInvalidPointType) {
		t.Fatalf("Secp256k1Point as reclaim lock: got %v, want ErrInvalidPointType", err)
	}

	// Create BIP-340 PTLC #1 (fixed destination = Bob, with BIP-340 reclaim lock).
	ctx := newPtlcTestCtx(10, 1000, params)
	id1 := types.Hash{0x21}
	createRLData, _ := ptlc.ABI().PackMethod("CreateWithReclaimLock", int64(2000), ptlc.PointTypeBIP340, unlockXOnly[:], bob, ptlc.PointTypeBIP340, reclaimXOnly[:])
	if _, err := createRLM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: id1, ChainIdentifier: 1, Address: alice, Amount: common.FromUint64(1_000), TokenStandard: types.QsrTokenStandard, Data: createRLData,
	}); err != nil {
		t.Fatalf("CreateWithReclaimLock #1: %v", err)
	}

	// Fixed destination mismatch: Alice calling Unlock gets ErrPermissionDenied!
	msgAlice := ptlc.UnlockMessageHash(1, ptlc.PointTypeBIP340, id1, alice)
	sigAlice, _ := crypto.SignBIP340(unlockPriv[:], msgAlice[:], auxRand[:])
	unlockAliceData, _ := ptlc.ABI().PackMethod("Unlock", id1, sigAlice[:])
	if _, err := unlockM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: alice, Data: unlockAliceData}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("wrong fixed destination Unlock: got %v, want ErrPermissionDenied", err)
	}

	// Bob unlocks with BIP-340 Schnorr over RAW 32B SHA3-256 unlock digest -> deletes BOTH [0x01] and [0x02]!
	msgBob := ptlc.UnlockMessageHash(1, ptlc.PointTypeBIP340, id1, bob)
	sigBob, err := crypto.SignBIP340(unlockPriv[:], msgBob[:], auxRand[:])
	if err != nil {
		t.Fatalf("SignBIP340 unlock: %v", err)
	}
	unlockBobData, _ := ptlc.ABI().PackMethod("Unlock", id1, sigBob[:])
	emitted1, err := unlockM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: bob, Data: unlockBobData})
	if err != nil || len(emitted1) != 1 || emitted1[0].ToAddress != bob || emitted1[0].Amount != common.FromUint64(1_000) {
		t.Fatalf("BIP-340 Unlock: emitted=%+v err=%v", emitted1, err)
	}
	if _, hasRL, err := ptlc.GetPtlcReclaimLock(ctx, id1); err != nil || hasRL {
		t.Fatalf("[0x02] reclaim lock must be deleted on Unlock: hasRL=%v err=%v", hasRL, err)
	}

	// Create BIP-340 PTLC #2 with reclaim lock -> test Reclaim vs ReclaimWithSignature!
	id2 := types.Hash{0x22}
	if _, err := createRLM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: id2, ChainIdentifier: 1, Address: alice, Amount: common.FromUint64(2_000), TokenStandard: types.ZnnTokenStandard, Data: createRLData,
	}); err != nil {
		t.Fatalf("CreateWithReclaimLock #2: %v", err)
	}

	// After expiry (now == 2000): plain Reclaim MUST fail with ErrReclaimSignatureRequired!
	ctx.frontier.TimestampUnix = 2000
	reclaimPlainData, _ := ptlc.ABI().PackMethod("Reclaim", id2)
	if _, err := reclaimM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: alice, Data: reclaimPlainData}); !errors.Is(err, vmerr.ErrReclaimSignatureRequired) {
		t.Fatalf("plain Reclaim with [0x02]: got %v, want ErrReclaimSignatureRequired", err)
	}

	// ReclaimWithSignature signed with BIP-340 reclaim key succeeds and deletes [0x01] & [0x02]!
	entry2, err := ptlc.GetPtlcInfo(ctx, id2)
	if err != nil {
		t.Fatalf("GetPtlcInfo #2: %v", err)
	}
	reclaimDigest := ptlc.ReclaimMessageHash(1, ptlc.PointTypeBIP340, entry2)
	reclaimSig, err := crypto.SignBIP340(reclaimPriv[:], reclaimDigest[:], auxRand[:])
	if err != nil {
		t.Fatalf("SignBIP340 reclaim: %v", err)
	}
	reclaimSigData, _ := ptlc.ABI().PackMethod("ReclaimWithSignature", id2, reclaimSig[:])
	emitted2, err := reclaimSigM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: alice, Data: reclaimSigData})
	if err != nil || len(emitted2) != 1 || emitted2[0].ToAddress != alice || emitted2[0].Amount != common.FromUint64(2_000) {
		t.Fatalf("ReclaimWithSignature valid: emitted=%+v err=%v", emitted2, err)
	}
	if _, hasRL, err := ptlc.GetPtlcReclaimLock(ctx, id2); err != nil || hasRL {
		t.Fatalf("[0x02] reclaim lock must be deleted on ReclaimWithSignature: hasRL=%v err=%v", hasRL, err)
	}
}

func TestPtlcSecp256k1ScalarRulesAndNoReclaimLock(t *testing.T) {
	t.Parallel()
	params := common.AlphanetParams()
	c := ptlc.NewContract(params)
	createM, _ := c.GetMethod(ptlc.SelectorCreate)
	unlockM, _ := c.GetMethod(ptlc.SelectorUnlock)
	reclaimM, _ := c.GetMethod(ptlc.SelectorReclaim)
	reclaimSigM, _ := c.GetMethod(ptlc.SelectorReclaimWithSignature)

	alice := testAddr(0x31)
	bob := testAddr(0x32)

	var scalar [32]byte
	scalar[31] = 0x77
	point33, err := crypto.ScalarBaseMultCompressed(scalar)
	if err != nil {
		t.Fatalf("ScalarBaseMultCompressed: %v", err)
	}

	// Secp256k1Point with ZeroAddress destination -> ErrInvalidDestination!
	zeroDestData, _ := ptlc.ABI().PackMethod("Create", int64(2000), ptlc.PointTypeSecp256k1Point, point33[:], types.ZeroAddress)
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: alice, Amount: common.FromUint64(50), Data: zeroDestData}); !errors.Is(err, vmerr.ErrInvalidDestination) {
		t.Fatalf("Secp256k1Point with zero destination: got %v, want ErrInvalidDestination", err)
	}

	// Valid Secp256k1Point PTLC #1 (fixed destination = Bob, NO reclaim lock).
	ctx := newPtlcTestCtx(10, 1000, params)
	id1 := types.Hash{0x31}
	createData, _ := ptlc.ABI().PackMethod("Create", int64(2000), ptlc.PointTypeSecp256k1Point, point33[:], bob)
	if _, err := createM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: id1, ChainIdentifier: 1, Address: alice, Amount: common.FromUint64(333), TokenStandard: types.ZnnTokenStandard, Data: createData,
	}); err != nil {
		t.Fatalf("Create Secp256k1Point #1: %v", err)
	}

	// Wrong witness length (64B), zero scalar (32B of 0s), overflow scalar (>= n), and wrong scalar
	// MUST ALL return ErrInvalidPointScalar (spec/07 §4)!
	zeroScalar := make([]byte, 32)
	overflowScalar := make([]byte, 32)
	for i := range overflowScalar {
		overflowScalar[i] = 0xff
	}
	wrongScalar := scalar
	wrongScalar[31] ^= 0x01
	for name, wit := range map[string][]byte{
		"len64":    make([]byte, 64),
		"zero":     zeroScalar,
		"overflow": overflowScalar,
		"mismatch": wrongScalar[:],
	} {
		ud, _ := ptlc.ABI().PackMethod("Unlock", id1, wit)
		if _, err := unlockM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: bob, Data: ud}); !errors.Is(err, vmerr.ErrInvalidPointScalar) {
			t.Fatalf("Secp256k1Point bad witness (%s): got %v, want ErrInvalidPointScalar", name, err)
		}
	}

	// Valid 32B scalar succeeds!
	goodUnlock, _ := ptlc.ABI().PackMethod("Unlock", id1, scalar[:])
	emitted, err := unlockM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: bob, Data: goodUnlock})
	if err != nil || len(emitted) != 1 || emitted[0].ToAddress != bob || emitted[0].Amount != common.FromUint64(333) {
		t.Fatalf("Secp256k1Point valid Unlock: emitted=%+v err=%v", emitted, err)
	}

	// Create PTLC #2 WITHOUT reclaim lock -> ReclaimWithSignature MUST fail with ErrNoReclaimLock,
	// then plain Reclaim succeeds!
	id2 := types.Hash{0x32}
	if _, err := createM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: id2, ChainIdentifier: 1, Address: alice, Amount: common.FromUint64(444), TokenStandard: types.ZnnTokenStandard, Data: createData,
	}); err != nil {
		t.Fatalf("Create Secp256k1Point #2: %v", err)
	}
	ctx.frontier.TimestampUnix = 2000
	rsData, _ := ptlc.ABI().PackMethod("ReclaimWithSignature", id2, make([]byte, 64))
	if _, err := reclaimSigM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: alice, Data: rsData}); !errors.Is(err, vmerr.ErrNoReclaimLock) {
		t.Fatalf("ReclaimWithSignature without [0x02]: got %v, want ErrNoReclaimLock", err)
	}
	rData, _ := ptlc.ABI().PackMethod("Reclaim", id2)
	emitted2, err := reclaimM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: alice, Data: rData})
	if err != nil || len(emitted2) != 1 || emitted2[0].ToAddress != alice || emitted2[0].Amount != common.FromUint64(444) {
		t.Fatalf("plain Reclaim without [0x02]: emitted=%+v err=%v", emitted2, err)
	}
}

func TestPtlcResolveChainIDPrefersFrontierMomentum(t *testing.T) {
	t.Parallel()
	// Construct Contract with default AlphanetParams (ChainIdentifier == 1),
	// ctx.Params() == AlphanetParams (ChainIdentifier == 1), and sendBlock.ChainIdentifier == 1,
	// while ctx.FrontierMomentum().ChainIdentifier == 321!
	c := ptlc.NewContract(nil)
	createM, _ := c.GetMethod(ptlc.SelectorCreate)
	createRLM, _ := c.GetMethod(ptlc.SelectorCreateWithReclaimLock)
	unlockM, _ := c.GetMethod(ptlc.SelectorUnlock)
	proxyUnlockM, _ := c.GetMethod(ptlc.SelectorProxyUnlock)
	reclaimSigM, _ := c.GetMethod(ptlc.SelectorReclaimWithSignature)

	alice := testAddr(0x51)
	bob := testAddr(0x52)
	relayer := testAddr(0x53)
	pub, priv := edKP(0x61)
	recPub, recPriv := edKP(0x62)

	ctx := newPtlcTestCtx(10, 1000, common.AlphanetParams())
	ctx.frontier.ChainIdentifier = 321

	// 1. Unlock honors FrontierMomentum.ChainIdentifier (321) over Params (1).
	id1 := types.Hash{0x71}
	cData1, _ := ptlc.ABI().PackMethod("Create", int64(2000), ptlc.PointTypeEd25519, []byte(pub), bob)
	if _, err := createM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: id1, ChainIdentifier: 1, Address: alice, Amount: common.FromUint64(100), TokenStandard: types.ZnnTokenStandard, Data: cData1,
	}); err != nil {
		t.Fatalf("Create #1: %v", err)
	}
	sigChain1 := ed25519.Sign(priv, Slice32(ptlc.UnlockMessageHash(1, ptlc.PointTypeEd25519, id1, bob)))
	badUnlock, _ := ptlc.ABI().PackMethod("Unlock", id1, sigChain1)
	if _, err := unlockM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: bob, Data: badUnlock}); !errors.Is(err, vmerr.ErrInvalidPointSignature) {
		t.Fatalf("Unlock with chainID=1 sig when frontier.ChainIdentifier=321: got %v, want ErrInvalidPointSignature", err)
	}
	sigChain321 := ed25519.Sign(priv, Slice32(ptlc.UnlockMessageHash(321, ptlc.PointTypeEd25519, id1, bob)))
	goodUnlock, _ := ptlc.ABI().PackMethod("Unlock", id1, sigChain321)
	if _, err := unlockM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: bob, Data: goodUnlock}); err != nil {
		t.Fatalf("Unlock with frontier.ChainIdentifier=321 sig failed: %v", err)
	}

	// 2. ProxyUnlock honors FrontierMomentum.ChainIdentifier (321).
	id2 := types.Hash{0x72}
	cData2, _ := ptlc.ABI().PackMethod("Create", int64(2000), ptlc.PointTypeEd25519, []byte(pub), types.ZeroAddress)
	if _, err := createM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: id2, ChainIdentifier: 1, Address: alice, Amount: common.FromUint64(200), TokenStandard: types.ZnnTokenStandard, Data: cData2,
	}); err != nil {
		t.Fatalf("Create #2: %v", err)
	}
	proxySig321 := ed25519.Sign(priv, Slice32(ptlc.UnlockMessageHash(321, ptlc.PointTypeEd25519, id2, bob)))
	goodProxy, _ := ptlc.ABI().PackMethod("ProxyUnlock", id2, bob, proxySig321)
	if _, err := proxyUnlockM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: relayer, Data: goodProxy}); err != nil {
		t.Fatalf("ProxyUnlock with frontier.ChainIdentifier=321 sig failed: %v", err)
	}

	// 3. ReclaimWithSignature honors FrontierMomentum.ChainIdentifier (321), and falls back to ctx.Params() when FrontierMomentum.ChainIdentifier == 0.
	id3 := types.Hash{0x73}
	cData3, _ := ptlc.ABI().PackMethod("CreateWithReclaimLock", int64(2000), ptlc.PointTypeEd25519, []byte(pub), bob, ptlc.PointTypeEd25519, []byte(recPub))
	if _, err := createRLM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: id3, ChainIdentifier: 1, Address: alice, Amount: common.FromUint64(300), TokenStandard: types.ZnnTokenStandard, Data: cData3,
	}); err != nil {
		t.Fatalf("CreateWithReclaimLock #3: %v", err)
	}
	ctx.frontier.TimestampUnix = 2000
	entry3, err := ptlc.GetPtlcInfo(ctx, id3)
	if err != nil {
		t.Fatalf("GetPtlcInfo #3: %v", err)
	}
	recSigChain1 := ed25519.Sign(recPriv, Slice32(ptlc.ReclaimMessageHash(1, ptlc.PointTypeEd25519, entry3)))
	badRec, _ := ptlc.ABI().PackMethod("ReclaimWithSignature", id3, recSigChain1)
	if _, err := reclaimSigM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: alice, Data: badRec}); !errors.Is(err, vmerr.ErrInvalidPointSignature) {
		t.Fatalf("ReclaimWithSignature chainID=1 sig when frontier=321: got %v, want ErrInvalidPointSignature", err)
	}
	recSigChain321 := ed25519.Sign(recPriv, Slice32(ptlc.ReclaimMessageHash(321, ptlc.PointTypeEd25519, entry3)))
	goodRec, _ := ptlc.ABI().PackMethod("ReclaimWithSignature", id3, recSigChain321)
	if _, err := reclaimSigM.ReceiveBlock(ctx, &nom.AccountBlock{ChainIdentifier: 1, Address: alice, Data: goodRec}); err != nil {
		t.Fatalf("ReclaimWithSignature with frontier.ChainIdentifier=321 sig failed: %v", err)
	}

	// Fallback check: when frontier.ChainIdentifier == 0, ctx.Params() (custom chainID 777) wins.
	custom777, _ := common.AlphanetParams().With(func(cfg *common.ProtocolParamsConfig) {
		cfg.ChainIdentifier = 777
	})
	ctxFallback := newPtlcTestCtx(10, 1000, custom777)
	ctxFallback.frontier.ChainIdentifier = 0
	id4 := types.Hash{0x74}
	if _, err := createM.ReceiveBlock(ctxFallback, &nom.AccountBlock{
		Hash: id4, ChainIdentifier: 1, Address: alice, Amount: common.FromUint64(400), TokenStandard: types.ZnnTokenStandard, Data: cData1,
	}); err != nil {
		t.Fatalf("Create #4: %v", err)
	}
	sig777 := ed25519.Sign(priv, Slice32(ptlc.UnlockMessageHash(777, ptlc.PointTypeEd25519, id4, bob)))
	u777, _ := ptlc.ABI().PackMethod("Unlock", id4, sig777)
	if _, err := unlockM.ReceiveBlock(ctxFallback, &nom.AccountBlock{ChainIdentifier: 1, Address: bob, Data: u777}); err != nil {
		t.Fatalf("Unlock fallback to ctx.Params().ChainIdentifier(777) failed: %v", err)
	}
}

// TestP5_15_ReclaimChecksLockPresenceBeforeExpiry verifies P5-15:
// both Ptlc.Reclaim and Ptlc.ReclaimWithSignature enforce check order:
// entry exists -> sender == TimeLocked -> reclaim-lock presence -> expiry.
func TestP5_15_ReclaimChecksLockPresenceBeforeExpiry(t *testing.T) {
	t.Parallel()
	c := ptlc.NewContract(nil)
	createM, _ := c.GetMethod(ptlc.SelectorCreate)
	createRLM, _ := c.GetMethod(ptlc.SelectorCreateWithReclaimLock)
	reclaimM, _ := c.GetMethod(ptlc.SelectorReclaim)
	reclaimSigM, _ := c.GetMethod(ptlc.SelectorReclaimWithSignature)

	pub, _, _ := ed25519.GenerateKey(nil)
	recPub, _, _ := ed25519.GenerateKey(nil)
	alice := testAddr(0xa1)
	bob := testAddr(0xb1)

	ctx := newPtlcTestCtx(10, 1000, nil) // now=1000 < expiration=2000 (unexpired!)

	// 1. PTLC WITH reclaim lock, unexpired:
	idWithLock := types.Hash{0x91}
	cDataWithLock, _ := ptlc.ABI().PackMethod("CreateWithReclaimLock", int64(2000), ptlc.PointTypeEd25519, []byte(pub), bob, ptlc.PointTypeEd25519, []byte(recPub))
	if _, err := createRLM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: idWithLock, ChainIdentifier: 1, Address: alice, Amount: common.FromUint64(100), TokenStandard: types.ZnnTokenStandard, Data: cDataWithLock,
	}); err != nil {
		t.Fatalf("CreateWithReclaimLock: %v", err)
	}
	// Plain Reclaim MUST return ErrReclaimSignatureRequired BEFORE ErrReclaimNotDue!
	reclaimData, _ := ptlc.ABI().PackMethod("Reclaim", idWithLock)
	if _, err := reclaimM.ReceiveBlock(ctx, &nom.AccountBlock{Address: alice, Data: reclaimData}); !errors.Is(err, vmerr.ErrReclaimSignatureRequired) {
		t.Fatalf("P5-15 Reclaim(unexpired, hasLock): got %v, want ErrReclaimSignatureRequired", err)
	}
	// ReclaimWithSignature on unexpired PTLC with lock passes lock presence and returns ErrReclaimNotDue!
	dummySig := make([]byte, 64)
	reclaimSigData, _ := ptlc.ABI().PackMethod("ReclaimWithSignature", idWithLock, dummySig)
	if _, err := reclaimSigM.ReceiveBlock(ctx, &nom.AccountBlock{Address: alice, Data: reclaimSigData}); !errors.Is(err, vmerr.ErrReclaimNotDue) {
		t.Fatalf("P5-15 ReclaimWithSignature(unexpired, hasLock): got %v, want ErrReclaimNotDue", err)
	}

	// 2. PTLC WITHOUT reclaim lock, unexpired:
	idNoLock := types.Hash{0x92}
	cDataNoLock, _ := ptlc.ABI().PackMethod("Create", int64(2000), ptlc.PointTypeEd25519, []byte(pub), bob)
	if _, err := createM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: idNoLock, ChainIdentifier: 1, Address: alice, Amount: common.FromUint64(100), TokenStandard: types.ZnnTokenStandard, Data: cDataNoLock,
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	// ReclaimWithSignature MUST return ErrNoReclaimLock BEFORE ErrReclaimNotDue!
	reclaimSigNoLock, _ := ptlc.ABI().PackMethod("ReclaimWithSignature", idNoLock, dummySig)
	if _, err := reclaimSigM.ReceiveBlock(ctx, &nom.AccountBlock{Address: alice, Data: reclaimSigNoLock}); !errors.Is(err, vmerr.ErrNoReclaimLock) {
		t.Fatalf("P5-15 ReclaimWithSignature(unexpired, noLock): got %v, want ErrNoReclaimLock", err)
	}
	// Plain Reclaim on unexpired PTLC without lock passes lock presence and returns ErrReclaimNotDue!
	reclaimNoLock, _ := ptlc.ABI().PackMethod("Reclaim", idNoLock)
	if _, err := reclaimM.ReceiveBlock(ctx, &nom.AccountBlock{Address: alice, Data: reclaimNoLock}); !errors.Is(err, vmerr.ErrReclaimNotDue) {
		t.Fatalf("P5-15 Reclaim(unexpired, noLock): got %v, want ErrReclaimNotDue", err)
	}
}

func Slice32(b [32]byte) []byte { return b[:] }
