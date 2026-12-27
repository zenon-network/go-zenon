package stake_test

import (
	"bytes"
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
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type stakeTestCtx struct {
	overlay  *storage.FlatOverlay
	as       *chain.AccountStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
}

func newStakeTestCtx(height, tsUnix uint64, params *common.ProtocolParams) *stakeTestCtx {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &stakeTestCtx{
		overlay:  ov,
		as:       chain.NewAccountStoreOverlay(types.StakeContract, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: tsUnix},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *stakeTestCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *stakeTestCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *stakeTestCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *stakeTestCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *stakeTestCtx) Params() *common.ProtocolParams                { return c.params }
func (c *stakeTestCtx) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (c *stakeTestCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *stakeTestCtx) SporkMask() uint8                              { return 0 }
func (c *stakeTestCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *stakeTestCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *stakeTestCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *stakeTestCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *stakeTestCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *stakeTestCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *stakeTestCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *stakeTestCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.StakeContract, to, zts, amount, data)
}

func TestStakeSelectorsMatchSHA3(t *testing.T) {
	t.Parallel()

	a := stake.ABI()
	contract := stake.NewContract(common.AlphanetParams())
	if contract.Address() != types.StakeContract {
		t.Fatalf("address mismatch")
	}

	checks := []struct {
		name string
		sig  string
		want [4]byte
	}{
		{"Stake", "Stake(int64)", stake.SelectorStake},
		{"Cancel", "Cancel(hash)", stake.SelectorCancel},
		{"Update", "Update()", stake.SelectorUpdate},
		{"CollectReward", "CollectReward()", stake.SelectorCollectReward},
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

func TestStakeWeightingAndPreVsPostDPCancel(t *testing.T) {
	t.Parallel()

	const (
		t0    uint64 = 1_700_000_000
		month int64  = 2_592_000
	)
	params := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	contract := stake.NewContract(params)
	stakeM, _ := contract.GetMethod(stake.SelectorStake)
	cancelM, _ := contract.GetMethod(stake.SelectorCancel)

	user := types.Address{0x00, 0xaa}
	amt := common.FromUint64(1_000_000_000) // 10 ZNN

	// Period validation checks: 0, <1 month, non-multiple, >12 months -> ErrInvalidStakingPeriod.
	for _, badDur := range []int64{0, month - 1, month + 1, 13 * month, -month} {
		d, _ := stake.ABI().PackMethod("Stake", badDur)
		if err := stakeM.ValidateSendBlock(&nom.AccountBlock{Address: user, TokenStandard: types.ZnnTokenStandard, Amount: amt, Data: d}); !errors.Is(err, vmerr.ErrInvalidStakingPeriod) {
			t.Fatalf("badDur=%d got %v, want ErrInvalidStakingPeriod", badDur, err)
		}
	}
	// Amount < 1 ZNN or wrong token -> ErrInvalidTokenOrAmount.
	d1m, _ := stake.ABI().PackMethod("Stake", month)
	if err := stakeM.ValidateSendBlock(&nom.AccountBlock{Address: user, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(99_999_999), Data: d1m}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("<1 ZNN got %v, want ErrInvalidTokenOrAmount", err)
	}
	if err := stakeM.ValidateSendBlock(&nom.AccountBlock{Address: user, TokenStandard: types.QsrTokenStandard, Amount: amt, Data: d1m}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("QSR stake got %v, want ErrInvalidTokenOrAmount", err)
	}

	// Verify WeightedAmount = ((9 + months) * Amount) / 10 for 1m (1.0x), 6m (1.5x), 12m (2.1x).
	ctx := newStakeTestCtx(10, t0, params)
	id1 := types.Hash{0x01}
	id6 := types.Hash{0x06}
	id12 := types.Hash{0x12}

	d6m, _ := stake.ABI().PackMethod("Stake", 6*month)
	d12m, _ := stake.ABI().PackMethod("Stake", 12*month)
	for _, tc := range []struct {
		id     types.Hash
		data   []byte
		wantW  uint64
		wantEx int64
	}{
		{id1, d1m, 1_000_000_000, int64(t0) + month},
		{id6, d6m, 1_500_000_000, int64(t0) + 6*month},
		{id12, d12m, 2_100_000_000, int64(t0) + 12*month},
	} {
		if _, err := stakeM.ReceiveBlock(ctx, &nom.AccountBlock{Hash: tc.id, Address: user, TokenStandard: types.ZnnTokenStandard, Amount: amt, Data: tc.data}); err != nil {
			t.Fatalf("Stake %x: %v", tc.id[0], err)
		}
		info, err := stake.GetStakeInfo(ctx, user, tc.id)
		if err != nil || info.WeightedAmount != common.FromUint64(tc.wantW) || info.ExpirationTime != tc.wantEx || info.RevokeTime != 0 {
			t.Fatalf("Stake %x info = (%+v, %v), want W=%d Exp=%d", tc.id[0], info, err, tc.wantW, tc.wantEx)
		}
	}

	// Early Cancel -> ErrRevokeNotDue.
	cancel1Data, _ := stake.ABI().PackMethod("Cancel", id1)
	ctx.frontier.TimestampUnix = t0 + uint64(month) - 1
	if _, err := cancelM.ReceiveBlock(ctx, &nom.AccountBlock{Address: user, Data: cancel1Data}); !errors.Is(err, vmerr.ErrRevokeNotDue) {
		t.Fatalf("early Cancel = %v, want ErrRevokeNotDue", err)
	}

	// Cancel at exact ExpirationTime -> succeeds, refunds 10 ZNN, sets Amount=0, RevokeTime=now (entry NOT deleted!).
	ctx.frontier.TimestampUnix = t0 + uint64(month)
	out, err := cancelM.ReceiveBlock(ctx, &nom.AccountBlock{Address: user, Data: cancel1Data})
	if err != nil || len(out) != 1 || out[0].ToAddress != user || out[0].TokenStandard != types.ZnnTokenStandard || out[0].Amount != amt {
		t.Fatalf("first Cancel = (%+v, %v)", out, err)
	}

	// Pre-DP re-Cancel overwrites RevokeTime and emits 0 ZNN ContractSend block (spec/06 §6)!
	ctx.frontier.TimestampUnix = t0 + uint64(month) + 500
	out2, err := cancelM.ReceiveBlock(ctx, &nom.AccountBlock{Address: user, Data: cancel1Data})
	if err != nil || len(out2) != 1 || !out2[0].Amount.IsZero() {
		t.Fatalf("pre-DP re-Cancel = (%+v, %v), want 0 ZNN block", out2, err)
	}
	infoAfterPre, _ := stake.GetStakeInfo(ctx, user, id1)
	if infoAfterPre.RevokeTime != int64(t0)+month+500 {
		t.Fatalf("pre-DP re-Cancel did not overwrite RevokeTime: %d", infoAfterPre.RevokeTime)
	}

	// Post-DP re-Cancel MUST return ErrStakeAlreadyRevoked!
	ctx.sporks[types.DynamicPlasmaSpork] = true
	if _, err := cancelM.ReceiveBlock(ctx, &nom.AccountBlock{Address: user, Data: cancel1Data}); !errors.Is(err, vmerr.ErrStakeAlreadyRevoked) {
		t.Fatalf("post-DP re-Cancel = %v, want ErrStakeAlreadyRevoked", err)
	}
}

func TestStakeUpdateWeightsZeroRewardWritesPruningAndCap50(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	params := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	contract := stake.NewContract(params)
	updM, _ := contract.GetMethod(stake.SelectorUpdate)

	u1 := types.Address{0x00, 0x01}
	u2 := types.Address{0x00, 0x02}
	u3 := types.Address{0x00, 0x03}
	u4 := types.Address{0x00, 0x04}

	// Epoch 0 = [t0, t0 + 86_400). Epoch 0 Stake QSR pool = 50% of 20,000 QSR = 1_000_000_000_000.
	//   u1: full epoch (86400s), W = 300 -> w1 = 86400 * 300
	//   u2: half epoch (revoked at t0 + 43200 < E!), W = 200 -> w2 = 43200 * 200 = 86400 * 100 (deleted after epoch 0!)
	//   u3: starts AFTER epoch 0 (t0 + 90_000) -> w3 = 0, MUST STILL get AddReward(0, u3, 0, 0)!
	//   u4: revoked at EXACT boundary E = t0 + 86_400 (NOT strictly < E!) -> w4 = 86400 * 100, MUST NOT be deleted in epoch 0!
	// Total w = 86400 * (300 + 100 + 0 + 100) = 86400 * 500 -> u1=60%, u2=20%, u3=0%, u4=20%.
	ctx := newStakeTestCtx(300, t0+86_400+3_600, params)
	_ = stake.SaveStakeInfo(ctx, &stake.StakeInfo{StakeAddress: u1, Id: types.Hash{1}, WeightedAmount: common.FromUint64(300), StartTime: int64(t0)})
	_ = stake.SaveStakeInfo(ctx, &stake.StakeInfo{StakeAddress: u2, Id: types.Hash{2}, WeightedAmount: common.FromUint64(200), StartTime: int64(t0), RevokeTime: int64(t0 + 43_200)})
	_ = stake.SaveStakeInfo(ctx, &stake.StakeInfo{StakeAddress: u3, Id: types.Hash{3}, WeightedAmount: common.FromUint64(500), StartTime: int64(t0 + 90_000)})
	_ = stake.SaveStakeInfo(ctx, &stake.StakeInfo{StakeAddress: u4, Id: types.Hash{4}, WeightedAmount: common.FromUint64(100), StartTime: int64(t0), RevokeTime: int64(t0 + 86_400)})

	if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: u1, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("Stake.Update(): %v", err)
	}

	r1, _ := abi_common.GetRewardDeposit(ctx, u1)
	r2, _ := abi_common.GetRewardDeposit(ctx, u2)
	r4, _ := abi_common.GetRewardDeposit(ctx, u4)
	if r1.Qsr != common.FromUint64(600_000_000_000) || r2.Qsr != common.FromUint64(200_000_000_000) || r4.Qsr != common.FromUint64(200_000_000_000) {
		t.Fatalf("rewards = (%s, %s, %s), want (600B, 200B, 200B)", r1.Qsr, r2.Qsr, r4.Qsr)
	}

	// Verify u3 (w3 == 0) STILL had [0x80] & [0x84] persisted with (0, 0) (spec/06 §6 quirk!).
	k80u3 := abi_common.RewardDepositKey(u3)
	if _, ok, _ := ctx.as.GetStorage(k80u3[:]); !ok {
		t.Fatalf("u3 with 0 share MUST still have [0x80] written by AddReward")
	}
	k84u3 := abi_common.RewardDepositHistoryKey(u3, 0)
	if _, ok, _ := ctx.as.GetStorage(k84u3[:]); !ok {
		t.Fatalf("u3 with 0 share MUST still have [0x84] written by AddReward")
	}

	// Verify deletion rules: u2 (RevokeTime < E) deleted; u4 (RevokeTime == E) kept!
	if _, err := stake.GetStakeInfo(ctx, u2, types.Hash{2}); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("u2 with RevokeTime < E should have been deleted")
	}
	if _, err := stake.GetStakeInfo(ctx, u4, types.Hash{4}); err != nil {
		t.Fatalf("u4 with RevokeTime == E must NOT be deleted in epoch 0: %v", err)
	}

	// sum_w == 0 pruning difference: pre-DP no-op vs post-DP deletes expired revoked entries!
	expiredEntry := &stake.StakeInfo{
		StakeAddress: u2, Id: types.Hash{0xee}, WeightedAmount: common.FromUint64(100),
		StartTime: int64(t0 - 10_000), RevokeTime: int64(t0 - 100), // revoked BEFORE epoch 0 start -> w_i == 0, RevokeTime < E!
	}
	ctxPreZero := newStakeTestCtx(300, t0+86_400+3_600, params)
	_ = stake.SaveStakeInfo(ctxPreZero, expiredEntry)
	if _, err := updM.ReceiveBlock(ctxPreZero, &nom.AccountBlock{Address: u1, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("pre-DP sum_w==0 Update: %v", err)
	}
	if _, err := stake.GetStakeInfo(ctxPreZero, u2, types.Hash{0xee}); err != nil {
		t.Fatalf("pre-DP sum_w==0 MUST NOT delete expired entry: %v", err)
	}

	ctxPostZero := newStakeTestCtx(300, t0+86_400+3_600, params)
	ctxPostZero.sporks[types.DynamicPlasmaSpork] = true
	_ = stake.SaveStakeInfo(ctxPostZero, expiredEntry)
	if _, err := updM.ReceiveBlock(ctxPostZero, &nom.AccountBlock{Address: u1, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("post-DP sum_w==0 Update: %v", err)
	}
	if _, err := stake.GetStakeInfo(ctxPostZero, u2, types.Hash{0xee}); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("post-DP sum_w==0 MUST delete expired revoked entry")
	}

	// Post-DP MaxRewardEpochsPerCall = 50 cap vs pre-DP uncapped!
	ctxCap := newStakeTestCtx(300, t0+60*86_400+3_600, params)
	ctxCap.sporks[types.DynamicPlasmaSpork] = true
	if _, err := updM.ReceiveBlock(ctxCap, &nom.AccountBlock{Address: u1, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("post-DP Update(60 due): %v", err)
	}
	if le, _ := abi_common.GetLastEpochUpdate(ctxCap); le.LastEpoch != 49 {
		t.Fatalf("post-DP LastEpoch = %d, want 49", le.LastEpoch)
	}

	ctxPre := newStakeTestCtx(300, t0+60*86_400+3_600, params)
	if _, err := updM.ReceiveBlock(ctxPre, &nom.AccountBlock{Address: u1, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("pre-DP Update(60 due): %v", err)
	}
	if le, _ := abi_common.GetLastEpochUpdate(ctxPre); le.LastEpoch != 59 {
		t.Fatalf("pre-DP LastEpoch = %d, want 59", le.LastEpoch)
	}

	// Custom injected ProtocolParams emission schedule must be respected by Update().
	customParams, err := params.With(func(c *common.ProtocolParamsConfig) {
		c.NetworkQsrRewardConfig[0] = common.FromUint64(8_000_000_000)
	})
	if err != nil {
		t.Fatalf("params.With: %v", err)
	}
	ctxCustom := newStakeTestCtx(300, t0+86_400+3_600, customParams)
	_ = stake.SaveStakeInfo(ctxCustom, &stake.StakeInfo{StakeAddress: u1, Id: types.Hash{0xaa}, WeightedAmount: common.FromUint64(100), StartTime: int64(t0)})
	if _, err := updM.ReceiveBlock(ctxCustom, &nom.AccountBlock{Address: u1, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("custom params Stake.Update(): %v", err)
	}
	depCustom, _ := abi_common.GetRewardDeposit(ctxCustom, u1)
	if depCustom.Qsr != common.FromUint64(4_000_000_000) {
		t.Fatalf("custom params Stake reward = %s, want 4000000000", depCustom.Qsr)
	}
}

type stakeIterSpyCtx struct {
	*stakeTestCtx
	lastPrefix  []byte
	visitedKeys [][]byte
}

type stakeSpyIter struct {
	storage.KVIterator
	spy *stakeIterSpyCtx
}

func (it *stakeSpyIter) First() bool {
	ok := it.KVIterator.First()
	if ok {
		it.spy.visitedKeys = append(it.spy.visitedKeys, append([]byte(nil), it.Key()...))
	}
	return ok
}

func (it *stakeSpyIter) Next() bool {
	ok := it.KVIterator.Next()
	if ok {
		it.spy.visitedKeys = append(it.spy.visitedKeys, append([]byte(nil), it.Key()...))
	}
	return ok
}

func (c *stakeIterSpyCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	c.lastPrefix = append([]byte(nil), prefix...)
	c.visitedKeys = nil
	it, err := c.stakeTestCtx.NewStorageIter(prefix)
	if err != nil {
		return nil, err
	}
	return &stakeSpyIter{KVIterator: it, spy: c}, nil
}

func TestListStakeEntriesByAddressBoundedPrefix(t *testing.T) {
	t.Parallel()
	ctx := newStakeTestCtx(10, 1_700_000_000, common.AlphanetParams())

	var addrBefore, targetAddr, addrAfter, unseenAddr types.Address
	addrBefore[19] = 0x19
	targetAddr[19] = 0x1a
	addrAfter[19] = 0x1b
	unseenAddr[19] = 0x99

	// Seed 2 valid entries on targetAddr (out of order by ID to verify ascending key order).
	idB := types.Hash{0x02}
	idA := types.Hash{0x01}
	if err := stake.SaveStakeInfo(ctx, &stake.StakeInfo{
		StakeAddress: targetAddr, Id: idB, Amount: common.FromUint64(200), WeightedAmount: common.FromUint64(220), StartTime: 100, ExpirationTime: 200,
	}); err != nil {
		t.Fatalf("SaveStakeInfo B: %v", err)
	}
	if err := stake.SaveStakeInfo(ctx, &stake.StakeInfo{
		StakeAddress: targetAddr, Id: idA, Amount: common.FromUint64(100), WeightedAmount: common.FromUint64(100), StartTime: 100, ExpirationTime: 200,
	}); err != nil {
		t.Fatalf("SaveStakeInfo A: %v", err)
	}

	// Seed corrupt non-ABI values on immediately adjacent addresses addrBefore (0x19) and addrAfter (0x1b):
	// full [0x01] scan MUST fail decoding them, while ListStakeEntriesByAddress(targetAddr) MUST NOT touch them!
	kBefore := stake.StakeInfoKey(addrBefore, types.Hash{0xff})
	kAfter := stake.StakeInfoKey(addrAfter, types.Hash{0x00})
	if err := ctx.SetStorage(kBefore[:], []byte("corrupt-before")); err != nil {
		t.Fatalf("SetStorage before: %v", err)
	}
	if err := ctx.SetStorage(kAfter[:], []byte("corrupt-after")); err != nil {
		t.Fatalf("SetStorage after: %v", err)
	}
	if _, err := stake.ListStakeEntries(ctx); err == nil {
		t.Fatalf("expected global ListStakeEntries to fail on corrupt neighbor entries")
	}

	spy := &stakeIterSpyCtx{stakeTestCtx: ctx}
	got, err := stake.ListStakeEntriesByAddress(spy, targetAddr)
	if err != nil {
		t.Fatalf("ListStakeEntriesByAddress(targetAddr) unexpectedly touched neighbor entry: %v", err)
	}
	wantPrefix := append([]byte{stake.PrefixStakeInfo}, targetAddr[:]...)
	if !bytes.Equal(spy.lastPrefix, wantPrefix) {
		t.Fatalf("iterator prefix = %x, want %x", spy.lastPrefix, wantPrefix)
	}
	if len(spy.visitedKeys) != 2 || len(got) != 2 {
		t.Fatalf("visited=%d got=%d, want 2 exact matches", len(spy.visitedKeys), len(got))
	}
	if got[0].StakeAddress != targetAddr || got[0].Id != idA || got[0].Amount != common.FromUint64(100) ||
		got[1].StakeAddress != targetAddr || got[1].Id != idB || got[1].Amount != common.FromUint64(200) {
		t.Fatalf("unexpected entries: %+v, %+v", got[0], got[1])
	}

	empty, err := stake.ListStakeEntriesByAddress(spy, unseenAddr)
	if err != nil || len(empty) != 0 || len(spy.visitedKeys) != 0 {
		t.Fatalf("unseenAddr: empty=%d visited=%d err=%v, want 0/0/nil", len(empty), len(spy.visitedKeys), err)
	}
}

func TestStakeWeightedAmountOverflowPolicy(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	c := stake.NewContract(params)
	stakeM, _ := c.GetMethod(stake.SelectorStake)
	user := types.Address{0x00, 0x91}
	dur12 := 12 * params.Config().StakeTimeUnitSec
	data12, err := stake.ABI().PackMethod("Stake", dur12)
	if err != nil {
		t.Fatalf("PackMethod Stake: %v", err)
	}

	// 2^255 - 1 is within signed-255 max amount, while (21 * (2^255 - 1)) / 10 >= 2^256.
	max255 := common.Uint256{^uint64(0), ^uint64(0), ^uint64(0), (uint64(1) << 63) - 1}
	wantWrapped, ov, err := max255.MulDivWrap(common.FromUint64(21), common.FromUint64(10))
	if err != nil || !ov {
		t.Fatalf("expected (21 * (2^255-1)) / 10 to overflow Uint256, got ov=%v err=%v", ov, err)
	}

	blk := &nom.AccountBlock{
		Hash:          types.Hash{0x91},
		Address:       user,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        max255,
		Data:          data12,
	}

	// Both pre- and post-DynamicPlasmaSpork, Stake weighted amount wraps mod 2^256 (matching go-zenon PR #359).
	if gotFn, err := stake.ComputeWeightedAmount(max255, 12); err != nil || gotFn != wantWrapped {
		t.Fatalf("ComputeWeightedAmount(2^255-1, 12) = (%s, %v), want (%s, nil)", gotFn, err, wantWrapped)
	}
	for _, hardened := range []bool{false, true} {
		ctx := newStakeTestCtx(100, 1_700_000_000, params)
		if hardened {
			ctx.sporks[types.DynamicPlasmaSpork] = true
		}
		if _, err := stakeM.ReceiveBlock(ctx, blk); err != nil {
			t.Fatalf("Stake weighted overflow (hardened=%v) = %v, want wrap nil", hardened, err)
		}
		info, err := stake.GetStakeInfo(ctx, user, types.Hash{0x91})
		if err != nil || info.WeightedAmount != wantWrapped {
			t.Fatalf("WeightedAmount (hardened=%v) = (%s, %v), want %s", hardened, info.WeightedAmount, err, wantWrapped)
		}
	}
}
