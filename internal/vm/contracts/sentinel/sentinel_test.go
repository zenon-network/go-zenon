package sentinel_test

import (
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
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/sentinel"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type sentinelTestCtx struct {
	overlay  *storage.FlatOverlay
	as       *chain.AccountStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
}

func newSentinelTestCtx(height, tsUnix uint64, params *common.ProtocolParams) *sentinelTestCtx {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &sentinelTestCtx{
		overlay:  ov,
		as:       chain.NewAccountStoreOverlay(types.SentinelContract, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: tsUnix},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *sentinelTestCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *sentinelTestCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *sentinelTestCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *sentinelTestCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *sentinelTestCtx) Params() *common.ProtocolParams                { return c.params }
func (c *sentinelTestCtx) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (c *sentinelTestCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *sentinelTestCtx) SporkMask() uint8                              { return 0 }
func (c *sentinelTestCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *sentinelTestCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *sentinelTestCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *sentinelTestCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *sentinelTestCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *sentinelTestCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *sentinelTestCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *sentinelTestCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.SentinelContract, to, zts, amount, data)
}

func TestSentinelSelectorsMatchSHA3(t *testing.T) {
	t.Parallel()

	a := sentinel.ABI()
	contract := sentinel.NewContract(common.AlphanetParams())
	if contract.Address() != types.SentinelContract {
		t.Fatalf("address mismatch")
	}

	checks := []struct {
		name string
		sig  string
		want [4]byte
	}{
		{"Register", "Register()", sentinel.SelectorRegister},
		{"Revoke", "Revoke()", sentinel.SelectorRevoke},
		{"Update", "Update()", sentinel.SelectorUpdate},
		{"DepositQsr", "DepositQsr()", sentinel.SelectorDepositQsr},
		{"WithdrawQsr", "WithdrawQsr()", sentinel.SelectorWithdrawQsr},
		{"CollectReward", "CollectReward()", sentinel.SelectorCollectReward},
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
}

func TestSentinelRegisterRevokeAndNoReRegister(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	params := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	contract := sentinel.NewContract(params)
	regM, _ := contract.GetMethod(sentinel.SelectorRegister)
	revM, _ := contract.GetMethod(sentinel.SelectorRevoke)
	depQsrM, _ := contract.GetMethod(sentinel.SelectorDepositQsr)

	ctx := newSentinelTestCtx(10, t0, params)
	owner := types.Address{0x00, 0x10, 0x20}
	znn5k := common.FromUint64(500_000_000_000)    // 5,000 ZNN
	qsr50k := common.FromUint64(5_000_000_000_000) // 50,000 QSR
	regData := sentinel.SelectorRegister
	revData := sentinel.SelectorRevoke

	// Wrong ZNN amount -> ErrInvalidTokenOrAmount.
	if err := regM.ValidateSendBlock(&nom.AccountBlock{Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(1), Data: regData[:]}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("wrong ZNN = %v, want ErrInvalidTokenOrAmount", err)
	}
	// Missing QSR deposit -> ErrNotEnoughDepositedQsr.
	if _, err := regM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: znn5k, Data: regData[:]}); !errors.Is(err, vmerr.ErrNotEnoughDepositedQsr) {
		t.Fatalf("missing QSR deposit = %v, want ErrNotEnoughDepositedQsr", err)
	}

	// Deposit exact 50,000 QSR and Register -> consumes QSR (kept in contract, zero burn blocks!).
	if _, err := depQsrM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, TokenStandard: types.QsrTokenStandard, Amount: qsr50k, Data: abi_common.PackDepositQsr()}); err != nil {
		t.Fatalf("DepositQsr: %v", err)
	}
	out, err := regM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: znn5k, Data: regData[:]})
	if err != nil || len(out) != 0 {
		t.Fatalf("Register = (%+v, %v), want (nil, nil) since QSR is kept not burned", out, err)
	}
	k82 := abi_common.QsrDepositKey(owner)
	if _, ok, _ := ctx.as.GetStorage(k82[:]); ok {
		t.Fatalf("[0x82] must be deleted when QSR deposit hits 0")
	}

	// Duplicate Register while active -> ErrAlreadyRegistered.
	if _, err := regM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: znn5k, Data: regData[:]}); !errors.Is(err, vmerr.ErrAlreadyRegistered) {
		t.Fatalf("duplicate Register = %v, want ErrAlreadyRegistered", err)
	}

	// Revoke window boundaries: 2_332_799 -> ErrRevokeNotDue; 2_592_000 -> ErrRevokeNotDue; 2_332_800 -> OK!
	ctx.frontier.TimestampUnix = t0 + 2_332_799
	if _, err := revM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: revData[:]}); !errors.Is(err, vmerr.ErrRevokeNotDue) {
		t.Fatalf("Revoke at +2332799 = %v, want ErrRevokeNotDue", err)
	}
	ctx.frontier.TimestampUnix = t0 + 2_592_000
	if _, err := revM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: revData[:]}); !errors.Is(err, vmerr.ErrRevokeNotDue) {
		t.Fatalf("Revoke at +2592000 = %v, want ErrRevokeNotDue", err)
	}
	ctx.frontier.TimestampUnix = t0 + 2_332_800
	revOut, err := revM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: revData[:]})
	if err != nil || len(revOut) != 2 {
		t.Fatalf("Revoke at +2332800 = (%+v, %v), want 2 refund blocks", revOut, err)
	}
	if revOut[0].TokenStandard != types.ZnnTokenStandard || revOut[0].Amount != znn5k ||
		revOut[1].TokenStandard != types.QsrTokenStandard || revOut[1].Amount != qsr50k {
		t.Fatalf("Revoke refunds = (%+v, %+v)", revOut[0], revOut[1])
	}

	// Double Revoke -> ErrAlreadyRevoked.
	if _, err := revM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: revData[:]}); !errors.Is(err, vmerr.ErrAlreadyRevoked) {
		t.Fatalf("double Revoke = %v, want ErrAlreadyRevoked", err)
	}

	// Re-registering AFTER Revoke MUST STILL return ErrAlreadyRegistered (sentinelInfo never deleted)!
	if _, err := depQsrM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, TokenStandard: types.QsrTokenStandard, Amount: qsr50k, Data: abi_common.PackDepositQsr()}); err != nil {
		t.Fatalf("DepositQsr 2: %v", err)
	}
	if _, err := regM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: znn5k, Data: regData[:]}); !errors.Is(err, vmerr.ErrAlreadyRegistered) {
		t.Fatalf("re-Register after Revoke = %v, want ErrAlreadyRegistered", err)
	}
}

func TestSentinelStrictOver90PctUptimeAndCap50(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	params := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	contract := sentinel.NewContract(params)
	updM, _ := contract.GetMethod(sentinel.SelectorUpdate)

	ctx := newSentinelTestCtx(300, t0+86_400+3_600, params)

	// Epoch 0 = [t0, t0 + 86_400).
	//   sIneligible: registered at t0 + 8640 -> active = 77_760s (exact 90.0%) -> NOT ELIGIBLE!
	//   sExactMin:   registered at t0 + 8639 -> active = 77_761s (> 90%)       -> ELIGIBLE!
	//   sRevInelig:  registered at t0, revoked at t0 + 77_760 -> active 77_760 -> NOT ELIGIBLE!
	//   sRevElig:    registered at t0, revoked at t0 + 77_761 -> active 77_761 -> ELIGIBLE!
	sInelig := types.Address{0x00, 0x01}
	sExactMin := types.Address{0x00, 0x02}
	sRevInelig := types.Address{0x00, 0x03}
	sRevElig := types.Address{0x00, 0x04}

	_ = sentinel.SaveSentinelInfo(ctx, &sentinel.SentinelInfo{Owner: sInelig, RegistrationTimestamp: int64(t0 + 8_640)})
	_ = sentinel.SaveSentinelInfo(ctx, &sentinel.SentinelInfo{Owner: sExactMin, RegistrationTimestamp: int64(t0 + 8_639)})
	_ = sentinel.SaveSentinelInfo(ctx, &sentinel.SentinelInfo{Owner: sRevInelig, RegistrationTimestamp: int64(t0), RevokeTimestamp: int64(t0 + 77_760)})
	_ = sentinel.SaveSentinelInfo(ctx, &sentinel.SentinelInfo{Owner: sRevElig, RegistrationTimestamp: int64(t0), RevokeTimestamp: int64(t0 + 77_761)})

	if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: sExactMin, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("Sentinel.Update(): %v", err)
	}

	// Epoch 0 Sentinel pool: 13% of 14,400 ZNN = 187_200_000_000; 25% of 20,000 QSR = 500_000_000_000.
	// Exactly 2 eligible sentinels -> each gets (93_600_000_000 ZNN, 250_000_000_000 QSR)!
	wantZ := common.FromUint64(93_600_000_000)
	wantQ := common.FromUint64(250_000_000_000)

	for _, ineligible := range []types.Address{sInelig, sRevInelig} {
		dep, _ := abi_common.GetRewardDeposit(ctx, ineligible)
		if !dep.Znn.IsZero() || !dep.Qsr.IsZero() {
			t.Fatalf("sentinel %s with 77760s MUST NOT be eligible, got (%s, %s)", ineligible, dep.Znn, dep.Qsr)
		}
	}
	for _, eligible := range []types.Address{sExactMin, sRevElig} {
		dep, _ := abi_common.GetRewardDeposit(ctx, eligible)
		if dep.Znn != wantZ || dep.Qsr != wantQ {
			t.Fatalf("sentinel %s with 77761s got (%s, %s), want (%s, %s)", eligible, dep.Znn, dep.Qsr, wantZ, wantQ)
		}
	}

	// Post-DP MaxRewardEpochsPerCall = 50 cap vs pre-DP uncapped!
	ctxPost := newSentinelTestCtx(300, t0+60*86_400+3_600, params)
	ctxPost.sporks[types.DynamicPlasmaSpork] = true
	if _, err := updM.ReceiveBlock(ctxPost, &nom.AccountBlock{Address: sExactMin, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("post-DP Update(60 due): %v", err)
	}
	lePost, _ := abi_common.GetLastEpochUpdate(ctxPost)
	if lePost.LastEpoch != 49 {
		t.Fatalf("post-DP LastEpoch = %d, want 49", lePost.LastEpoch)
	}

	ctxPre := newSentinelTestCtx(300, t0+60*86_400+3_600, params)
	if _, err := updM.ReceiveBlock(ctxPre, &nom.AccountBlock{Address: sExactMin, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("pre-DP Update(60 due): %v", err)
	}
	lePre, _ := abi_common.GetLastEpochUpdate(ctxPre)
	if lePre.LastEpoch != 59 {
		t.Fatalf("pre-DP LastEpoch = %d, want 59", lePre.LastEpoch)
	}

	// Custom injected ProtocolParams emission schedule must be respected by Update().
	customParams, err := params.With(func(c *common.ProtocolParamsConfig) {
		c.NetworkZnnRewardConfig[0] = common.FromUint64(1_000_000_000)
		c.NetworkQsrRewardConfig[0] = common.FromUint64(4_000_000_000)
	})
	if err != nil {
		t.Fatalf("params.With: %v", err)
	}
	ctxCustom := newSentinelTestCtx(300, t0+86_400+3_600, customParams)
	_ = sentinel.SaveSentinelInfo(ctxCustom, &sentinel.SentinelInfo{Owner: sExactMin, RegistrationTimestamp: int64(t0)})
	if _, err := updM.ReceiveBlock(ctxCustom, &nom.AccountBlock{Address: sExactMin, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("custom params Sentinel.Update(): %v", err)
	}
	depCustom, _ := abi_common.GetRewardDeposit(ctxCustom, sExactMin)
	if depCustom.Znn != common.FromUint64(130_000_000) || depCustom.Qsr != common.FromUint64(1_000_000_000) {
		t.Fatalf("custom params Sentinel reward = (%s, %s), want (130000000, 1000000000)", depCustom.Znn, depCustom.Qsr)
	}
}
