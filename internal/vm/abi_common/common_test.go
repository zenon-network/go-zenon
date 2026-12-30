package abi_common_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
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
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type mockVmContext struct {
	addr     types.Address
	overlay  *storage.FlatOverlay
	as       *chain.AccountStore
	ms       *chain.MomentumStore
	frontier *nom.Momentum
	block    *nom.AccountBlock
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
	mask     uint8
}

func newMockVmContext(addr types.Address, frontier *nom.Momentum, params *common.ProtocolParams) *mockVmContext {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &mockVmContext{
		addr:     addr,
		overlay:  ov,
		as:       chain.NewAccountStoreOverlay(addr, ov),
		frontier: frontier,
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (m *mockVmContext) GetAccountStore() *chain.AccountStore          { return m.as }
func (m *mockVmContext) GetMomentumStore() *chain.MomentumStore        { return m.ms }
func (m *mockVmContext) FrontierMomentum() *nom.Momentum               { return m.frontier }
func (m *mockVmContext) GetBlock() *nom.AccountBlock                   { return m.block }
func (m *mockVmContext) Params() *common.ProtocolParams                { return m.params }
func (m *mockVmContext) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (m *mockVmContext) IsSporkActive(id types.Hash) bool              { return m.sporks[id] }
func (m *mockVmContext) SporkMask() uint8                              { return m.mask }

func (m *mockVmContext) GetStorage(key []byte) ([]byte, error) {
	val, ok, err := m.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return val, nil
}

func (m *mockVmContext) SetStorage(key, val []byte) error { return m.as.SetStorage(key, val) }
func (m *mockVmContext) DeleteStorage(key []byte) error   { return m.as.DeleteStorage(key) }
func (m *mockVmContext) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return m.as.NewStorageIter(prefix)
}

func (m *mockVmContext) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return m.as.GetBalance(zts)
}
func (m *mockVmContext) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return m.as.AddBalance(zts, delta)
}
func (m *mockVmContext) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return m.as.SubBalance(zts, delta)
}
func (m *mockVmContext) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(m.addr, to, zts, amount, data)
}

func TestCommonSelectorsMatchSHA3(t *testing.T) {
	t.Parallel()

	a := abi_common.CommonABI()
	cases := []struct {
		name string
		sig  string
		want [4]byte
	}{
		{"CollectReward", "CollectReward()", abi_common.SelectorCollectReward},
		{"DepositQsr", "DepositQsr()", abi_common.SelectorDepositQsr},
		{"WithdrawQsr", "WithdrawQsr()", abi_common.SelectorWithdrawQsr},
		{"Update", "Update()", abi_common.SelectorUpdate},
		{"Donate", "Donate()", abi_common.SelectorDonate},
		{"Mint", "Mint(tokenStandard,uint256,address)", abi_common.SelectorTokenMint},
		{"Burn", "Burn()", abi_common.SelectorTokenBurn},
	}

	for _, tc := range cases {
		m, ok := a.Methods[tc.name]
		if !ok {
			t.Fatalf("missing method %s in CommonABI", tc.name)
		}
		if m.Sig() != tc.sig {
			t.Fatalf("%s sig = %q, want %q", tc.name, m.Sig(), tc.sig)
		}
		h := crypto.SHA3256([]byte(tc.sig))
		var h4 [4]byte
		copy(h4[:], h[:4])
		if m.Id() != tc.want || h4 != tc.want {
			t.Fatalf("%s selector = %x (sha3=%x), want %x", tc.name, m.Id(), h4, tc.want)
		}
	}
}

func TestEpochTickerAndEmissionsTable(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_637_755_200
	tk := election.NewTicker(t0)

	// ToEpochClamped: <= T0 returns 0; else floor((t - T0)/86400).
	if got := tk.ToEpochClamped(t0 - 100); got != 0 {
		t.Fatalf("ToEpochClamped(t0-100) = %d, want 0", got)
	}
	if got := tk.ToEpochClamped(t0); got != 0 {
		t.Fatalf("ToEpochClamped(t0) = %d, want 0", got)
	}
	if got := tk.ToEpochClamped(t0 + 86_399); got != 0 {
		t.Fatalf("ToEpochClamped(t0+86399) = %d, want 0", got)
	}
	if got := tk.ToEpochClamped(t0 + 86_400); got != 1 {
		t.Fatalf("ToEpochClamped(t0+86400) = %d, want 1", got)
	}
	start, end := tk.EpochBoundsInt64(3)
	if start != int64(t0+3*86_400) || end != int64(t0+4*86_400) {
		t.Fatalf("EpochBoundsInt64(3) = [%d, %d), want [%d, %d)", start, end, t0+3*86_400, t0+4*86_400)
	}

	// Extreme-epoch CheckAndPerformUpdateEpochRecord never wraps negative or overflows.
	paramsExtreme := common.AlphanetParams().WithGenesis(int64(t0), types.DefaultSporkAddress)
	ctxExtreme := newMockVmContext(types.StakeContract, &nom.Momentum{Height: 500, TimestampUnix: math.MaxUint64}, paramsExtreme)
	leMax := &abi_common.LastEpochUpdate{LastEpoch: math.MaxInt64}
	if err := abi_common.CheckAndPerformUpdateEpochRecord(ctxExtreme, leMax); !errors.Is(err, vmerr.ErrEpochUpdateTooRecent) {
		t.Fatalf("CheckAndPerformUpdateEpochRecord(MaxInt64) = %v, want ErrEpochUpdateTooRecent", err)
	}
	// Epoch whose end timestamp exceeds MaxUint64 must NOT appear due even at now=MaxUint64.
	leHuge := &abi_common.LastEpochUpdate{LastEpoch: math.MaxInt64 / 100}
	if err := abi_common.CheckAndPerformUpdateEpochRecord(ctxExtreme, leHuge); !errors.Is(err, vmerr.ErrEpochUpdateTooRecent) {
		t.Fatalf("CheckAndPerformUpdateEpochRecord(huge epoch) = %v, want ErrEpochUpdateTooRecent", err)
	}

	// EpochTickerFromContext preserves custom EpochDurationSec even when GenesisTimestampSec == 0.
	customDurParams, err := common.AlphanetParams().With(func(c *common.ProtocolParamsConfig) {
		c.GenesisTimestampSec = 0
		c.EpochDurationSec = 7_200
		c.TicksPerEpoch = 24
		c.MomentumsPerEpoch = 720
	})
	if err != nil {
		t.Fatalf("params.With: %v", err)
	}
	ctxZeroGen := newMockVmContext(types.StakeContract, &nom.Momentum{Height: 1, TimestampUnix: 10_000}, customDurParams)
	resolvedTk, err := abi_common.EpochTickerFromContext(ctxZeroGen)
	if err != nil || resolvedTk.GenesisTs != 0 || resolvedTk.EpochDuration != 7_200 {
		t.Fatalf("EpochTickerFromContext(zero genesis, custom dur) = (%+v, %v), want GenesisTs=0 EpochDuration=7200", resolvedTk, err)
	}

	// Spot-check exact ZNN & QSR emissions across all schedule boundaries (spec/06 §1.1).
	spotChecks := []struct {
		epoch   uint64
		wantZnn uint64
		wantQsr uint64
	}{
		{0, 1_440_000_000_000, 2_000_000_000_000},
		{29, 1_440_000_000_000, 2_000_000_000_000},
		{30, 864_000_000_000, 2_000_000_000_000},
		{59, 864_000_000_000, 2_000_000_000_000},
		{60, 720_000_000_000, 2_000_000_000_000},
		{89, 720_000_000_000, 2_000_000_000_000},
		{90, 1_008_000_000_000, 2_000_000_000_000},
		{119, 1_008_000_000_000, 2_000_000_000_000},
		{120, 720_000_000_000, 1_500_000_000_000},
		{149, 720_000_000_000, 1_500_000_000_000},
		{150, 576_000_000_000, 1_500_000_000_000},
		{179, 576_000_000_000, 1_500_000_000_000},
		{180, 1_008_000_000_000, 1_500_000_000_000},
		{209, 1_008_000_000_000, 1_500_000_000_000},
		{210, 576_000_000_000, 500_000_000_000},
		{239, 576_000_000_000, 500_000_000_000},
		{240, 432_000_000_000, 500_000_000_000},
		{269, 432_000_000_000, 500_000_000_000},
		{270, 1_008_000_000_000, 500_000_000_000},
		{299, 1_008_000_000_000, 500_000_000_000},
		{300, 432_000_000_000, 500_000_000_000},
		{999, 432_000_000_000, 500_000_000_000},
	}

	params := common.AlphanetParams()
	for _, tc := range spotChecks {
		znn := abi_common.ZnnRewardForEpoch(tc.epoch)
		qsr := abi_common.QsrRewardForEpoch(tc.epoch)
		if znn != common.FromUint64(tc.wantZnn) {
			t.Fatalf("epoch %d ZNN = %s, want %d", tc.epoch, znn, tc.wantZnn)
		}
		if qsr != common.FromUint64(tc.wantQsr) {
			t.Fatalf("epoch %d QSR = %s, want %d", tc.epoch, qsr, tc.wantQsr)
		}
		// Cross-check per-contract allocations match ProtocolParams and TruncDiv.
		delMom, prodMom := abi_common.PillarRewardPerMomentum(tc.epoch)
		pDelMom, pProdMom := params.PillarRewardPerMomentum(tc.epoch)
		if delMom != pDelMom || prodMom != pProdMom {
			t.Fatalf("epoch %d PillarRewardPerMomentum mismatch", tc.epoch)
		}
		sZ, sQ := abi_common.SentinelRewardForEpoch(tc.epoch)
		lZ, lQ := abi_common.LiquidityRewardForEpoch(tc.epoch)
		stQ := abi_common.StakeQsrRewardPerEpoch(tc.epoch)
		if sZ != lZ || sQ != lQ {
			t.Fatalf("epoch %d Sentinel vs Liquidity pool mismatch", tc.epoch)
		}
		if stQ != common.FromUint64((tc.wantQsr*50)/100) {
			t.Fatalf("epoch %d StakeQSR = %s, want %d", tc.epoch, stQ, (tc.wantQsr*50)/100)
		}
		// Verify conservation: 50% + 24% + 13% + 13% = 100% ZNN; 25% + 25% + 50% = 100% QSR.
		if sZ != common.FromUint64((tc.wantZnn*13)/100) || sQ != common.FromUint64((tc.wantQsr*25)/100) {
			t.Fatalf("epoch %d Sentinel pool = (%s, %s)", tc.epoch, sZ, sQ)
		}
	}

	// Verify exact TruncDiv on epoch 0 Pillar producing reward: 720_000_000_000 / 8640 = 83_333_333.
	del0, prod0 := abi_common.PillarRewardPerMomentum(0)
	if del0 != common.FromUint64(40_000_000) || prod0 != common.FromUint64(83_333_333) {
		t.Fatalf("epoch 0 PillarRewardPerMomentum = (%s, %s), want (40000000, 83333333)", del0, prod0)
	}
}

func TestStorageKeysEndiannessAndDefaults(t *testing.T) {
	t.Parallel()

	ctx := newMockVmContext(types.PillarContract, &nom.Momentum{Height: 1, TimestampUnix: 1000}, common.AlphanetParams())
	addr := types.Address{0x00, 0xaa, 0xbb, 0xcc, 0x01, 0x02, 0x03, 0x04}

	// 1. 0x84 key MUST encode epoch in LITTLE-ENDIAN uint64 (spec/06 §1.2, spec/10 §3 #6).
	const epoch uint64 = 0x0102030405060708
	hk := abi_common.RewardDepositHistoryKey(addr, epoch)
	if len(hk) != 29 {
		t.Fatalf("RewardDepositHistoryKey len = %d, want 29", len(hk))
	}
	if hk[0] != 0x84 {
		t.Fatalf("prefix = 0x%02x, want 0x84", hk[0])
	}
	if !bytes.Equal(hk[1:21], addr[:]) {
		t.Fatalf("address segment mismatch")
	}
	wantLE := []byte{0x08, 0x07, 0x06, 0x05, 0x04, 0x03, 0x02, 0x01}
	if !bytes.Equal(hk[21:29], wantLE) {
		t.Fatalf("epoch bytes = %x, want little-endian %x", hk[21:29], wantLE)
	}
	if binary.LittleEndian.Uint64(hk[21:29]) != epoch {
		t.Fatalf("little-endian decode failed")
	}

	// 2. Absent defaults across 0x80..0x88.
	rd, err := abi_common.GetRewardDeposit(ctx, addr)
	if err != nil || !rd.Znn.IsZero() || !rd.Qsr.IsZero() {
		t.Fatalf("absent rewardDeposit = (%+v, %v), want (0,0)", rd, err)
	}
	lu, err := abi_common.GetLastUpdate(ctx)
	if err != nil || lu.Height != 0 {
		t.Fatalf("absent lastUpdate = (%+v, %v), want Height=0", lu, err)
	}
	qd, err := abi_common.GetQsrDeposit(ctx, addr)
	if err != nil || !qd.Qsr.IsZero() {
		t.Fatalf("absent qsrDeposit = (%+v, %v), want 0", qd, err)
	}
	le, err := abi_common.GetLastEpochUpdate(ctx)
	if err != nil || le.LastEpoch != -1 {
		t.Fatalf("absent lastEpochUpdate = (%+v, %v), want LastEpoch=-1", le, err)
	}
	hist, err := abi_common.GetRewardDepositHistory(ctx, addr, epoch)
	if err != nil || !hist.Znn.IsZero() || !hist.Qsr.IsZero() {
		t.Fatalf("absent rewardDepositHistory = (%+v, %v), want (0,0)", hist, err)
	}
	id := types.Hash{0x11, 0x22}
	if _, err := abi_common.GetPillarVote(ctx, id, "P1"); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("absent pillarVote err = %v, want ErrDataNonExistent", err)
	}
	if _, err := abi_common.GetVotableHash(ctx, id); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("absent votableHash err = %v, want ErrDataNonExistent", err)
	}
	tc, err := abi_common.GetTimeChallengeInfo(ctx, "ChangeAdministrator")
	if err != nil || tc != nil {
		t.Fatalf("absent timeChallengeInfo = (%+v, %v), want (nil, nil)", tc, err)
	}
	si, err := abi_common.GetSecurityInfo(ctx)
	if err != nil || len(si.Guardians) != 0 || len(si.GuardiansVotes) != 0 ||
		si.AdministratorDelay != 17_280 || si.SoftDelay != 8_640 {
		t.Fatalf("absent securityInfo = (%+v, %v), want ([], [], 17280, 8640)", si, err)
	}

	// 3. Round-trip 0x85..0x88.
	pv := &abi_common.PillarVote{Id: id, Name: "Alpha", Vote: 1}
	if err := abi_common.SavePillarVote(ctx, pv); err != nil {
		t.Fatalf("SavePillarVote: %v", err)
	}
	gotPV, err := abi_common.GetPillarVote(ctx, id, "Alpha")
	if err != nil || *gotPV != *pv {
		t.Fatalf("GetPillarVote = (%+v, %v), want %+v", gotPV, err, pv)
	}
	if err := abi_common.SaveVotableHash(ctx, id); err != nil {
		t.Fatalf("SaveVotableHash: %v", err)
	}
	gotVH, err := abi_common.GetVotableHash(ctx, id)
	if err != nil || !gotVH.Exists {
		t.Fatalf("GetVotableHash = (%+v, %v), want Exists=true", gotVH, err)
	}
	si.Guardians = []types.Address{{1}, {2}, {3}, {4}, {5}}
	si.GuardiansVotes = []types.Address{types.ZeroAddress, types.ZeroAddress, types.ZeroAddress, types.ZeroAddress, types.ZeroAddress}
	if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
		t.Fatalf("SaveSecurityInfo: %v", err)
	}
	gotSI, err := abi_common.CheckSecurityInitialized(ctx)
	if err != nil || len(gotSI.Guardians) != 5 {
		t.Fatalf("CheckSecurityInitialized = (%+v, %v)", gotSI, err)
	}
}

func TestAddRewardZeroPersistenceAndCollectReward(t *testing.T) {
	t.Parallel()

	ctx := newMockVmContext(types.PillarContract, &nom.Momentum{Height: 100, TimestampUnix: 2000}, common.AlphanetParams())
	user := types.Address{0x00, 0x42, 0x99}

	// CONSENSUS QUIRK: AddReward(0, 0) MUST write BOTH [0x80] and [0x84] keys!
	if err := abi_common.AddReward(ctx, 7, user, common.ZeroUint256(), common.ZeroUint256()); err != nil {
		t.Fatalf("AddReward(0,0): %v", err)
	}
	k80 := abi_common.RewardDepositKey(user)
	raw80, ok80, err := ctx.as.GetStorage(k80[:])
	if err != nil || !ok80 || len(raw80) != 64 {
		t.Fatalf("AddReward(0,0) did not persist [0x80]: ok=%v len=%d err=%v", ok80, len(raw80), err)
	}
	k84 := abi_common.RewardDepositHistoryKey(user, 7)
	raw84, ok84, err := ctx.as.GetStorage(k84[:])
	if err != nil || !ok84 || len(raw84) != 64 {
		t.Fatalf("AddReward(0,0) did not persist [0x84]: ok=%v len=%d err=%v", ok84, len(raw84), err)
	}

	// CollectReward with (0, 0) returns ErrNothingToWithdraw.
	collect := abi_common.CollectRewardMethod{}
	sendBlk := &nom.AccountBlock{
		Address: user,
		Data:    abi_common.PackCollectReward(),
	}
	if err := collect.ValidateSendBlock(sendBlk); err != nil {
		t.Fatalf("CollectReward ValidateSendBlock: %v", err)
	}
	if _, err := collect.ReceiveBlock(ctx, sendBlk); !errors.Is(err, vmerr.ErrNothingToWithdraw) {
		t.Fatalf("CollectReward(0,0) = %v, want ErrNothingToWithdraw", err)
	}

	// Non-zero amount on send -> ErrInvalidTokenOrAmount; bad data -> ErrUnpackError.
	if err := collect.ValidateSendBlock(&nom.AccountBlock{Address: user, Data: []byte{1, 2, 3}}); !errors.Is(err, vmerr.ErrUnpackError) {
		t.Fatalf("bad data = %v, want ErrUnpackError", err)
	}
	if err := collect.ValidateSendBlock(&nom.AccountBlock{Address: user, Amount: common.FromUint64(1), Data: abi_common.PackCollectReward()}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("nonzero amount = %v, want ErrInvalidTokenOrAmount", err)
	}

	// Credit both ZNN and QSR and collect -> 2 ContractSends, BOTH with TokenStandard == ZnnTokenStandard!
	znnAmt := common.FromUint64(123_456)
	qsrAmt := common.FromUint64(789_012)
	if err := abi_common.AddReward(ctx, 7, user, znnAmt, qsrAmt); err != nil {
		t.Fatalf("AddReward: %v", err)
	}
	emitted, err := collect.ReceiveBlock(ctx, sendBlk)
	if err != nil {
		t.Fatalf("CollectReward ReceiveBlock: %v", err)
	}
	if len(emitted) != 2 {
		t.Fatalf("emitted len = %d, want 2", len(emitted))
	}
	for i, blk := range emitted {
		if blk.BlockType != nom.BlockTypeContractSend {
			t.Fatalf("emitted[%d] BlockType = %d, want ContractSend", i, blk.BlockType)
		}
		if blk.ToAddress != types.TokenContract {
			t.Fatalf("emitted[%d] ToAddress = %s, want TokenContract", i, blk.ToAddress)
		}
		if !blk.Amount.IsZero() {
			t.Fatalf("emitted[%d] Amount = %s, want 0", i, blk.Amount)
		}
		if blk.TokenStandard != types.ZnnTokenStandard {
			t.Fatalf("emitted[%d] TokenStandard = %s, want ZnnTokenStandard on BOTH blocks", i, blk.TokenStandard)
		}
	}
	wantMintZnn, _ := abi_common.PackTokenMint(types.ZnnTokenStandard, znnAmt, user)
	wantMintQsr, _ := abi_common.PackTokenMint(types.QsrTokenStandard, qsrAmt, user)
	if !bytes.Equal(emitted[0].Data, wantMintZnn) {
		t.Fatalf("emitted[0].Data mismatch")
	}
	if !bytes.Equal(emitted[1].Data, wantMintQsr) {
		t.Fatalf("emitted[1].Data mismatch")
	}

	// [0x80] was deleted, so a second CollectReward returns ErrNothingToWithdraw!
	if _, ok, _ := ctx.as.GetStorage(k80[:]); ok {
		t.Fatalf("[0x80] should be deleted after CollectReward")
	}
	if _, err := collect.ReceiveBlock(ctx, sendBlk); !errors.Is(err, vmerr.ErrNothingToWithdraw) {
		t.Fatalf("second CollectReward = %v, want ErrNothingToWithdraw", err)
	}

	// QSR-only claim still emits 1 ContractSend with outer TokenStandard == ZnnTokenStandard!
	if err := abi_common.AddReward(ctx, 8, user, common.ZeroUint256(), qsrAmt); err != nil {
		t.Fatalf("AddReward QSR only: %v", err)
	}
	emittedQsrOnly, err := collect.ReceiveBlock(ctx, sendBlk)
	if err != nil || len(emittedQsrOnly) != 1 || emittedQsrOnly[0].TokenStandard != types.ZnnTokenStandard {
		t.Fatalf("QSR-only CollectReward = (%+v, %v), want 1 block with outer ZnnTokenStandard", emittedQsrOnly, err)
	}
}

func TestDepositWithdrawAndConsumeQsr(t *testing.T) {
	t.Parallel()

	ctx := newMockVmContext(types.PillarContract, &nom.Momentum{Height: 10}, common.AlphanetParams())
	user := types.Address{0x00, 0x11, 0x22}

	depM := abi_common.DepositQsrMethod{}
	wdM := abi_common.WithdrawQsrMethod{}

	// Reject wrong token or 0 amount on DepositQsr.
	if err := depM.ValidateSendBlock(&nom.AccountBlock{Address: user, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(10), Data: abi_common.PackDepositQsr()}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("ZNN deposit err = %v, want ErrInvalidTokenOrAmount", err)
	}
	if err := depM.ValidateSendBlock(&nom.AccountBlock{Address: user, TokenStandard: types.QsrTokenStandard, Amount: common.ZeroUint256(), Data: abi_common.PackDepositQsr()}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("zero QSR deposit err = %v, want ErrInvalidTokenOrAmount", err)
	}

	// Deposit 100 QSR, consume 60 -> 40 left, consume 50 -> ErrNotEnoughDepositedQsr, consume 40 -> key deleted!
	depSend := &nom.AccountBlock{Address: user, TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(100), Data: abi_common.PackDepositQsr()}
	if _, err := depM.ReceiveBlock(ctx, depSend); err != nil {
		t.Fatalf("DepositQsr: %v", err)
	}
	if err := abi_common.CheckAndConsumeQsr(ctx, user, common.FromUint64(60)); err != nil {
		t.Fatalf("CheckAndConsumeQsr(60): %v", err)
	}
	if err := abi_common.CheckAndConsumeQsr(ctx, user, common.FromUint64(50)); !errors.Is(err, vmerr.ErrNotEnoughDepositedQsr) {
		t.Fatalf("CheckAndConsumeQsr(50) = %v, want ErrNotEnoughDepositedQsr", err)
	}
	if err := abi_common.CheckAndConsumeQsr(ctx, user, common.FromUint64(40)); err != nil {
		t.Fatalf("CheckAndConsumeQsr(40): %v", err)
	}
	k82 := abi_common.QsrDepositKey(user)
	if _, ok, _ := ctx.as.GetStorage(k82[:]); ok {
		t.Fatalf("[0x82] MUST be deleted when QSR deposit reaches 0")
	}

	// Withdraw when empty -> ErrNothingToWithdraw; deposit 75 -> withdraw emits 1 ContractSend and deletes [0x82].
	wdSend := &nom.AccountBlock{Address: user, Data: abi_common.PackWithdrawQsr()}
	if _, err := wdM.ReceiveBlock(ctx, wdSend); !errors.Is(err, vmerr.ErrNothingToWithdraw) {
		t.Fatalf("empty WithdrawQsr = %v, want ErrNothingToWithdraw", err)
	}
	depSend.Amount = common.FromUint64(75)
	if _, err := depM.ReceiveBlock(ctx, depSend); err != nil {
		t.Fatalf("DepositQsr(75): %v", err)
	}
	out, err := wdM.ReceiveBlock(ctx, wdSend)
	if err != nil || len(out) != 1 || out[0].ToAddress != user || out[0].TokenStandard != types.QsrTokenStandard || out[0].Amount != common.FromUint64(75) || len(out[0].Data) != 0 {
		t.Fatalf("WithdrawQsr = (%+v, %v)", out, err)
	}
	if _, ok, _ := ctx.as.GetStorage(k82[:]); ok {
		t.Fatalf("[0x82] MUST be deleted after WithdrawQsr")
	}
}

func TestUpdateEpochAndTimeChallengeBoundaries(t *testing.T) {
	t.Parallel()

	const t0 int64 = 1_700_000_000
	params := common.AlphanetParams().WithGenesis(t0, types.DefaultSporkAddress)
	ctx := newMockVmContext(types.PillarContract, &nom.Momentum{Height: 299, TimestampUnix: uint64(t0 + 89_999)}, params)

	// CheckAndPerformUpdate: height 299 < 0 + 300 -> ErrUpdateTooRecent; height 300 -> OK!
	if err := abi_common.CheckAndPerformUpdate(ctx, 0); !errors.Is(err, vmerr.ErrUpdateTooRecent) {
		t.Fatalf("Update at 299 = %v, want ErrUpdateTooRecent", err)
	}
	ctx.frontier.Height = 300
	if err := abi_common.CheckAndPerformUpdate(ctx, 0); err != nil {
		t.Fatalf("Update at 300 = %v, want nil", err)
	}
	ctx.frontier.Height = 599
	if err := abi_common.CheckAndPerformUpdate(ctx, 0); !errors.Is(err, vmerr.ErrUpdateTooRecent) {
		t.Fatalf("Update at 599 = %v, want ErrUpdateTooRecent", err)
	}
	ctx.frontier.Height = 600
	if err := abi_common.CheckAndPerformUpdate(ctx, 0); err != nil {
		t.Fatalf("Update at 600 = %v, want nil", err)
	}

	// CheckAndPerformUpdateEpoch: epoch 0 ends at t0 + 86400; grace +3600 = t0 + 90000.
	if _, err := abi_common.CheckAndPerformUpdateEpoch(ctx); !errors.Is(err, vmerr.ErrEpochUpdateTooRecent) {
		t.Fatalf("UpdateEpoch at t0+89999 = %v, want ErrEpochUpdateTooRecent", err)
	}
	ctx.frontier.TimestampUnix = uint64(t0 + 90_000)
	ep, err := abi_common.CheckAndPerformUpdateEpoch(ctx)
	if err != nil || ep != 0 {
		t.Fatalf("UpdateEpoch at t0+90000 = (%d, %v), want (0, nil)", ep, err)
	}
	// Second immediate call tries epoch 1 (ends t0 + 172800 + 3600) -> ErrEpochUpdateTooRecent.
	if _, err := abi_common.CheckAndPerformUpdateEpoch(ctx); !errors.Is(err, vmerr.ErrEpochUpdateTooRecent) {
		t.Fatalf("UpdateEpoch epoch 1 early = %v, want ErrEpochUpdateTooRecent", err)
	}

	// TimeChallenge strict '<' boundary: start + delay < frontierHeight.
	pHash := types.Hash{0xaa, 0xbb}
	ctx.frontier.Height = 1000
	started, err := abi_common.TimeChallenge(ctx, "ChangeAdministrator", pHash, 100)
	if err != nil || !started {
		t.Fatalf("first TimeChallenge = (%v, %v), want (true, nil)", started, err)
	}
	// At height 1100 (1000 + 100 == 1100, NOT strictly '<') -> ErrTimeChallengeNotDue!
	ctx.frontier.Height = 1100
	if _, err := abi_common.TimeChallenge(ctx, "ChangeAdministrator", pHash, 100); !errors.Is(err, vmerr.ErrTimeChallengeNotDue) {
		t.Fatalf("TimeChallenge at start+delay = %v, want ErrTimeChallengeNotDue", err)
	}
	// At height 1101 -> passes and clears ParamsHash!
	ctx.frontier.Height = 1101
	started, err = abi_common.TimeChallenge(ctx, "ChangeAdministrator", pHash, 100)
	if err != nil || started {
		t.Fatalf("TimeChallenge at start+delay+1 = (%v, %v), want (false, nil)", started, err)
	}
	info, err := abi_common.GetTimeChallengeInfo(ctx, "ChangeAdministrator")
	if err != nil || info == nil || info.ParamsHash != types.ZeroHash {
		t.Fatalf("TimeChallenge did not zero ParamsHash: %+v", info)
	}
}

func TestCheckSporkAuthorityWindows(t *testing.T) {
	t.Parallel()

	customSpork := types.Address{0x00, 0xde, 0xad, 0xbe, 0xef}
	params := common.AlphanetParams().WithGenesis(1000, customSpork)
	randomUser := types.Address{0x00, 0x01, 0x02, 0x03}

	// Primary SporkAddress allowed at all heights on any chain.
	if err := abi_common.CheckSporkAuthoritySend(params, customSpork); err != nil {
		t.Fatalf("primary send = %v", err)
	}
	if err := abi_common.CheckSporkAuthorityReceive(params, &nom.Momentum{ChainIdentifier: 1, Height: 1}, customSpork); err != nil {
		t.Fatalf("primary receive = %v", err)
	}
	// Random user rejected on send and receive.
	if err := abi_common.CheckSporkAuthoritySend(params, randomUser); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("random send = %v, want ErrPermissionDenied", err)
	}
	// CommunitySporkAddress allowed on send, height-gated on receive.
	if err := abi_common.CheckSporkAuthoritySend(params, vmerr.CommunitySporkAddress); err != nil {
		t.Fatalf("community send = %v", err)
	}

	windowTests := []struct {
		chainID uint64
		height  uint64
		wantOK  bool
	}{
		{1, 10_109_239, false},
		{1, 10_109_240, true},
		{1, 13_243_711, true},
		{1, 13_243_712, false},
		{1, 14_567_886, false},
		{1, 14_567_887, true},
		{1, 19_791_985, true},
		{1, 19_791_986, false},
		{2, 10_109_240, true},  // community spork windows apply regardless of chainID (P4-09)
		{2, 10_109_239, false}, // outside window on non-mainnet chainID
		{321, 14_567_887, true},
	}
	for _, tc := range windowTests {
		err := abi_common.CheckSporkAuthorityReceive(params, &nom.Momentum{ChainIdentifier: tc.chainID, Height: tc.height}, vmerr.CommunitySporkAddress)
		if tc.wantOK && err != nil {
			t.Fatalf("chain=%d h=%d got err %v, want nil", tc.chainID, tc.height, err)
		}
		if !tc.wantOK && !errors.Is(err, vmerr.ErrPermissionDenied) {
			t.Fatalf("chain=%d h=%d got %v, want ErrPermissionDenied", tc.chainID, tc.height, err)
		}
	}
}

// TestAddRewardUint256OverflowAndTimeChallengeOverflowSafe pins the post-
// DynamicPlasmaSpork PR #359 guards in abi_common (matching rewards Law 29 and
// bridge_swap Law 10):
//   - AddReward rejects Uint256 overflow in either pending deposit or epoch history;
//   - TimeChallenge uses overflow-safe subtraction (frontier - start <= delay)
//     so ChallengeStartHeight + delay wrapping uint64 never executes early.
func TestAddRewardUint256OverflowAndTimeChallengeOverflowSafe(t *testing.T) {
	t.Parallel()

	ctx := newMockVmContext(types.PillarContract, &nom.Momentum{Height: 100, TimestampUnix: 1_700_000_000}, nil)
	ctx.sporks[types.DynamicPlasmaSpork] = true
	addr := types.Address{0x00, 0x91}

	// 1. AddReward pending ZNN overflow leaves pending deposit untouched.
	maxU256 := common.MaxUint256()
	if err := abi_common.SaveRewardDeposit(ctx, &abi_common.RewardDeposit{
		Address: addr, Znn: maxU256, Qsr: common.ZeroUint256(),
	}); err != nil {
		t.Fatalf("SaveRewardDeposit: %v", err)
	}
	if err := abi_common.AddReward(ctx, 1, addr, common.OneUint256(), common.ZeroUint256()); err == nil {
		t.Fatalf("AddReward pending ZNN overflow unexpectedly succeeded")
	}
	dep, err := abi_common.GetRewardDeposit(ctx, addr)
	if err != nil || dep.Znn != maxU256 {
		t.Fatalf("pending deposit mutated on overflow: (%+v, %v)", dep, err)
	}

	// 2. AddReward history QSR overflow rejects (even when pending fits).
	addr2 := types.Address{0x00, 0x92}
	if err := abi_common.SaveRewardDepositHistory(ctx, &abi_common.RewardDepositHistory{
		Address: addr2, Epoch: 2, Znn: common.ZeroUint256(), Qsr: maxU256,
	}); err != nil {
		t.Fatalf("SaveRewardDepositHistory: %v", err)
	}
	if err := abi_common.AddReward(ctx, 2, addr2, common.ZeroUint256(), common.OneUint256()); err == nil {
		t.Fatalf("AddReward history QSR overflow unexpectedly succeeded")
	}
	hist, err := abi_common.GetRewardDepositHistory(ctx, addr2, 2)
	if err != nil || hist.Qsr != maxU256 {
		t.Fatalf("history deposit mutated on overflow: (%+v, %v)", hist, err)
	}

	// 3. TimeChallenge uint64 wrap: start = MaxUint64-5, delay = 20 wraps start+delay to 14,
	//    but frontier = MaxUint64-1 has frontier - start = 4 <= 20 -> ErrTimeChallengeNotDue!
	pHash := types.Hash{0xcc, 0xdd}
	const startH uint64 = math.MaxUint64 - 5
	const delay uint64 = 20
	ctx.frontier.Height = startH
	started, err := abi_common.TimeChallenge(ctx, "SetTokenPair", pHash, delay)
	if err != nil || !started {
		t.Fatalf("TimeChallenge start near MaxUint64 = (%v, %v), want (true, nil)", started, err)
	}
	ctx.frontier.Height = math.MaxUint64 - 1
	if _, err := abi_common.TimeChallenge(ctx, "SetTokenPair", pHash, delay); !errors.Is(err, vmerr.ErrTimeChallengeNotDue) {
		t.Fatalf("TimeChallenge under uint64 wrap = %v, want ErrTimeChallengeNotDue", err)
	}
	tcInfo, err := abi_common.GetTimeChallengeInfo(ctx, "SetTokenPair")
	if err != nil || tcInfo == nil || tcInfo.ParamsHash != pHash || tcInfo.ChallengeStartHeight != startH {
		t.Fatalf("TimeChallenge state mutated on wrapped not-due call: (%+v, %v)", tcInfo, err)
	}
}
