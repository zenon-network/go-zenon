package htlc_test

import (
	"crypto/sha256"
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
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type htlcTestCtx struct {
	overlay  *storage.FlatOverlay
	as       *chain.AccountStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
}

func newHtlcTestCtx(height, tsUnix uint64, params *common.ProtocolParams) *htlcTestCtx {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &htlcTestCtx{
		overlay:  ov,
		as:       chain.NewAccountStoreOverlay(types.HtlcContract, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: tsUnix},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *htlcTestCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *htlcTestCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *htlcTestCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *htlcTestCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *htlcTestCtx) Params() *common.ProtocolParams                { return c.params }
func (c *htlcTestCtx) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (c *htlcTestCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *htlcTestCtx) SporkMask() uint8                              { return 0 }
func (c *htlcTestCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *htlcTestCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *htlcTestCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *htlcTestCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *htlcTestCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *htlcTestCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *htlcTestCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *htlcTestCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.HtlcContract, to, zts, amount, data)
}

func testAddr(seed byte) types.Address {
	var a types.Address
	a[0] = 0x00
	for i := 1; i < types.AddressSize; i++ {
		a[i] = seed + byte(i*5)
	}
	return a
}

func TestHtlcSelectorsMatchSHA3(t *testing.T) {
	t.Parallel()
	c := htlc.NewContract(common.AlphanetParams(), false)
	if c.Address() != types.HtlcContract {
		t.Fatalf("Address = %s, want %s", c.Address(), types.HtlcContract)
	}

	checks := []struct {
		name string
		sig  string
		want [4]byte
	}{
		{"Create", "Create(address,int64,uint8,uint8,bytes)", htlc.SelectorCreate},
		{"Reclaim", "Reclaim(hash)", htlc.SelectorReclaim},
		{"Unlock", "Unlock(hash,bytes)", htlc.SelectorUnlock},
		{"DenyProxyUnlock", "DenyProxyUnlock()", htlc.SelectorDenyProxyUnlock},
		{"AllowProxyUnlock", "AllowProxyUnlock()", htlc.SelectorAllowProxyUnlock},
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
}

func TestHtlcCreateUnlock3StateProxyAndPostDPSizeGate(t *testing.T) {
	t.Parallel()
	params := common.AlphanetParams()
	cPre := htlc.NewContract(params, false)
	cPost := htlc.NewContract(params, true)

	createM, _ := cPre.GetMethod(htlc.SelectorCreate)
	unlockPre, _ := cPre.GetMethod(htlc.SelectorUnlock)
	unlockPost, _ := cPost.GetMethod(htlc.SelectorUnlock)
	denyM, _ := cPre.GetMethod(htlc.SelectorDenyProxyUnlock)
	allowM, _ := cPre.GetMethod(htlc.SelectorAllowProxyUnlock)

	alice := testAddr(0x01)
	bob := testAddr(0x02)
	carol := testAddr(0x03)

	secret := []byte("zenon-htlc-secret-preimage")
	sha3Lock := crypto.SHA3256(secret)
	sha256Lock := sha256.Sum256(secret)

	// Send validation errors on Create:
	badHashType, _ := htlc.ABI().PackMethod("Create", bob, int64(2000), uint8(2), uint8(32), sha3Lock[:])
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: alice, Amount: common.FromUint64(10), Data: badHashType}); !errors.Is(err, vmerr.ErrInvalidHashType) {
		t.Fatalf("hashType=2: got %v, want ErrInvalidHashType", err)
	}
	badDigestLen, _ := htlc.ABI().PackMethod("Create", bob, int64(2000), htlc.HashTypeSHA3, uint8(32), make([]byte, 31))
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: alice, Amount: common.FromUint64(10), Data: badDigestLen}); !errors.Is(err, vmerr.ErrInvalidHashDigest) {
		t.Fatalf("31B hashLock: got %v, want ErrInvalidHashDigest", err)
	}
	goodCreateData, _ := htlc.ABI().PackMethod("Create", bob, int64(2000), htlc.HashTypeSHA3, uint8(32), sha3Lock[:])
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: alice, Amount: common.ZeroUint256(), Data: goodCreateData}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("0 amount Create: got %v, want ErrInvalidTokenOrAmount", err)
	}

	// Post-DP send gate on Unlock: len(preimage) == 256 rejected post-DP, tolerated pre-DP!
	over256, _ := htlc.ABI().PackMethod("Unlock", types.Hash{1}, make([]byte, 256))
	if err := unlockPre.ValidateSendBlock(&nom.AccountBlock{Address: bob, Data: append([]byte(nil), over256...)}); err != nil {
		t.Fatalf("pre-DP 256B Unlock send should pass ValidateSendBlock, got %v", err)
	}
	if err := unlockPost.ValidateSendBlock(&nom.AccountBlock{Address: bob, Data: append([]byte(nil), over256...)}); !errors.Is(err, vmerr.ErrInvalidPreimage) {
		t.Fatalf("post-DP 256B Unlock send: got %v, want ErrInvalidPreimage", err)
	}
	exact255, _ := htlc.ABI().PackMethod("Unlock", types.Hash{1}, make([]byte, 255))
	if err := unlockPost.ValidateSendBlock(&nom.AccountBlock{Address: bob, Data: exact255}); err != nil {
		t.Fatalf("post-DP 255B Unlock send failed: %v", err)
	}

	ctx := newHtlcTestCtx(10, 1000, params)

	// Receive Create with now >= ExpirationTime -> ErrInvalidExpirationTime.
	expAtNow, _ := htlc.ABI().PackMethod("Create", bob, int64(1000), htlc.HashTypeSHA3, uint8(32), sha3Lock[:])
	if _, err := createM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: types.Hash{0xaa}, Address: alice, Amount: common.FromUint64(500), TokenStandard: types.ZnnTokenStandard, Data: expAtNow,
	}); !errors.Is(err, vmerr.ErrInvalidExpirationTime) {
		t.Fatalf("Create expiration == now: got %v, want ErrInvalidExpirationTime", err)
	}

	// Create HTLC #1 (SHA3-256, expires at 2000).
	id1 := types.Hash{0x01}
	createSend1 := &nom.AccountBlock{
		Hash: id1, Address: alice, ToAddress: types.HtlcContract,
		Amount: common.FromUint64(500), TokenStandard: types.ZnnTokenStandard, Data: goodCreateData,
	}
	if _, err := createM.ReceiveBlock(ctx, createSend1); err != nil {
		t.Fatalf("Create #1: %v", err)
	}

	// State 0 (absent [0x02] || bob -> defaults to true!): Carol can proxy-unlock for Bob!
	if allowed, err := htlc.GetProxyUnlockStatus(ctx, bob); err != nil || !allowed {
		t.Fatalf("default proxy status = (%v, %v), want (true, nil)", allowed, err)
	}
	// Check exact Unlock step order:
	// - Step 4 (len > KeyMaxSize) vs Step 5 (bad digest):
	tooLongPreimage, _ := htlc.ABI().PackMethod("Unlock", id1, make([]byte, 33))
	if _, err := unlockPre.ReceiveBlock(ctx, &nom.AccountBlock{Address: carol, Data: tooLongPreimage}); !errors.Is(err, vmerr.ErrInvalidPreimage) {
		t.Fatalf("preimage > KeyMaxSize: got %v, want ErrInvalidPreimage", err)
	}
	wrongPreimage, _ := htlc.ABI().PackMethod("Unlock", id1, []byte("wrong-secret"))
	if _, err := unlockPre.ReceiveBlock(ctx, &nom.AccountBlock{Address: carol, Data: wrongPreimage}); !errors.Is(err, vmerr.ErrInvalidPreimage) {
		t.Fatalf("wrong preimage: got %v, want ErrInvalidPreimage", err)
	}
	// Valid proxy unlock by Carol pays Bob (HashLocked) and deletes [0x01] || id1!
	validUnlock1, _ := htlc.ABI().PackMethod("Unlock", id1, secret)
	emitted1, err := unlockPre.ReceiveBlock(ctx, &nom.AccountBlock{Address: carol, Data: validUnlock1})
	if err != nil || len(emitted1) != 1 {
		t.Fatalf("proxy unlock #1: emitted=%d err=%v", len(emitted1), err)
	}
	if emitted1[0].ToAddress != bob || emitted1[0].Amount != common.FromUint64(500) || emitted1[0].TokenStandard != types.ZnnTokenStandard {
		t.Fatalf("unexpected payout #1: %+v", emitted1[0])
	}
	// Unlock pays once: second unlock -> ErrDataNonExistent!
	if _, err := unlockPre.ReceiveBlock(ctx, &nom.AccountBlock{Address: bob, Data: validUnlock1}); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("double unlock: got %v, want ErrDataNonExistent", err)
	}

	// State 1: Bob calls DenyProxyUnlock() -> [0x02] || bob = false!
	if _, err := denyM.ReceiveBlock(ctx, &nom.AccountBlock{Address: bob, Data: htlc.SelectorDenyProxyUnlock[:]}); err != nil {
		t.Fatalf("DenyProxyUnlock: %v", err)
	}
	if allowed, err := htlc.GetProxyUnlockStatus(ctx, bob); err != nil || allowed {
		t.Fatalf("after DenyProxyUnlock status = (%v, %v), want (false, nil)", allowed, err)
	}

	// Create HTLC #2 (SHA-256, expires at 2000).
	id2 := types.Hash{0x02}
	createData2, _ := htlc.ABI().PackMethod("Create", bob, int64(2000), htlc.HashTypeSHA256, uint8(64), sha256Lock[:])
	if _, err := createM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: id2, Address: alice, Amount: common.FromUint64(700), TokenStandard: types.QsrTokenStandard, Data: createData2,
	}); err != nil {
		t.Fatalf("Create #2: %v", err)
	}

	// With DenyProxyUnlock active, Carol is rejected with ErrPermissionDenied EVEN AT EXPIRY (step 2 BEFORE step 3)!
	ctx.frontier.TimestampUnix = 2000
	unlock2Data, _ := htlc.ABI().PackMethod("Unlock", id2, secret)
	if _, err := unlockPre.ReceiveBlock(ctx, &nom.AccountBlock{Address: carol, Data: unlock2Data}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("denied proxy at expiry must return ErrPermissionDenied (step 2 before step 3), got %v", err)
	}
	// Bob at exact ExpirationTime (now == 2000) gets ErrExpired (step 3)!
	if _, err := unlockPre.ReceiveBlock(ctx, &nom.AccountBlock{Address: bob, Data: unlock2Data}); !errors.Is(err, vmerr.ErrExpired) {
		t.Fatalf("unlock at exact expiration: got %v, want ErrExpired", err)
	}

	// State 2: Bob calls AllowProxyUnlock() -> [0x02] || bob = true (persisted, NOT deleted!).
	ctx.frontier.TimestampUnix = 1500
	if _, err := allowM.ReceiveBlock(ctx, &nom.AccountBlock{Address: bob, Data: htlc.SelectorAllowProxyUnlock[:]}); err != nil {
		t.Fatalf("AllowProxyUnlock: %v", err)
	}
	pk := htlc.HtlcProxyUnlockKey(bob)
	if raw, ok, err := ctx.as.GetStorage(pk[:]); err != nil || !ok || len(raw) == 0 {
		t.Fatalf("AllowProxyUnlock must remain stored (never deleted): ok=%v len=%d err=%v", ok, len(raw), err)
	}
	// Carol can now unlock SHA-256 HTLC #2 and pay Bob!
	emitted2, err := unlockPre.ReceiveBlock(ctx, &nom.AccountBlock{Address: carol, Data: unlock2Data})
	if err != nil || len(emitted2) != 1 || emitted2[0].ToAddress != bob || emitted2[0].Amount != common.FromUint64(700) {
		t.Fatalf("proxy unlock #2 after AllowProxyUnlock: emitted=%+v err=%v", emitted2, err)
	}
}

func TestHtlcReclaimBoundariesAndMakerOnly(t *testing.T) {
	t.Parallel()
	params := common.AlphanetParams()
	c := htlc.NewContract(params, true)
	createM, _ := c.GetMethod(htlc.SelectorCreate)
	reclaimM, _ := c.GetMethod(htlc.SelectorReclaim)

	alice := testAddr(0x11)
	bob := testAddr(0x12)
	lock := crypto.SHA3256([]byte("reclaim-secret"))

	ctx := newHtlcTestCtx(10, 1000, params)
	id := types.Hash{0x55}
	createData, _ := htlc.ABI().PackMethod("Create", bob, int64(2000), htlc.HashTypeSHA3, uint8(32), lock[:])
	if _, err := createM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: id, Address: alice, Amount: common.FromUint64(999), TokenStandard: types.ZnnTokenStandard, Data: createData,
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	reclaimData, _ := htlc.ABI().PackMethod("Reclaim", id)
	// Non-maker (Bob) -> ErrPermissionDenied even after expiry.
	ctx.frontier.TimestampUnix = 2500
	if _, err := reclaimM.ReceiveBlock(ctx, &nom.AccountBlock{Address: bob, Data: reclaimData}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("non-maker reclaim: got %v, want ErrPermissionDenied", err)
	}

	// Maker (Alice) at ExpirationTime - 1 (1999) -> ErrReclaimNotDue.
	ctx.frontier.TimestampUnix = 1999
	if _, err := reclaimM.ReceiveBlock(ctx, &nom.AccountBlock{Address: alice, Data: reclaimData}); !errors.Is(err, vmerr.ErrReclaimNotDue) {
		t.Fatalf("early reclaim at 1999: got %v, want ErrReclaimNotDue", err)
	}

	// Maker (Alice) at exact ExpirationTime (2000) -> succeeds & deletes entry!
	ctx.frontier.TimestampUnix = 2000
	emitted, err := reclaimM.ReceiveBlock(ctx, &nom.AccountBlock{Address: alice, Data: reclaimData})
	if err != nil || len(emitted) != 1 || emitted[0].ToAddress != alice || emitted[0].Amount != common.FromUint64(999) {
		t.Fatalf("reclaim at exact expiry: emitted=%+v err=%v", emitted, err)
	}
	// Second reclaim -> ErrDataNonExistent!
	if _, err := reclaimM.ReceiveBlock(ctx, &nom.AccountBlock{Address: alice, Data: reclaimData}); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("double reclaim: got %v, want ErrDataNonExistent", err)
	}
}
