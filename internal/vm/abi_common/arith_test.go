package abi_common_test

import (
	"errors"
	"math/big"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

func TestUint256ConsensusArithHelpers(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	frontier := &nom.Momentum{Height: 100, TimestampUnix: 1_700_000_000}
	ctxPre := newMockVmContext(types.PlasmaContract, frontier, params)
	ctxPost := newMockVmContext(types.PlasmaContract, frontier, params)
	ctxPost.sporks[types.DynamicPlasmaSpork] = true

	maxU := common.MaxUint256()
	one := common.OneUint256()
	two := common.FromUint64(2)

	// AddUint256 (spork-gated)
	if got, err := abi_common.AddUint256(ctxPre, maxU, one, vmerr.ErrTokenInvalidAmount); err != nil || got != common.ZeroUint256() {
		t.Fatalf("pre AddUint256(max,1) = (%s, %v), want (0, nil)", got, err)
	}
	if _, err := abi_common.AddUint256(ctxPost, maxU, one, vmerr.ErrTokenInvalidAmount); !errors.Is(err, vmerr.ErrTokenInvalidAmount) {
		t.Fatalf("post AddUint256(max,1) = %v, want ErrTokenInvalidAmount", err)
	}
	if _, err := abi_common.AddUint256(ctxPost, maxU, one, nil); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("post AddUint256(nil err) = %v, want default ErrInvalidTokenOrAmount", err)
	}

	// SubUint256 (spork-gated)
	if got, err := abi_common.SubUint256(ctxPre, common.ZeroUint256(), one, vmerr.ErrInsufficientBalance); err != nil || got != maxU {
		t.Fatalf("pre SubUint256(0,1) = (%s, %v), want (max, nil)", got, err)
	}
	if _, err := abi_common.SubUint256(ctxPost, common.ZeroUint256(), one, vmerr.ErrInsufficientBalance); !errors.Is(err, vmerr.ErrInsufficientBalance) {
		t.Fatalf("post SubUint256(0,1) = %v, want ErrInsufficientBalance", err)
	}

	// FromBigIntUint256 (spork-gated, rejects nil)
	if _, err := abi_common.FromBigIntUint256(ctxPre, nil, vmerr.ErrInvalidTokenOrAmount); !errors.Is(err, common.ErrNilBigInt) {
		t.Fatalf("pre FromBigIntUint256(nil) = %v, want ErrNilBigInt", err)
	}
	if _, err := abi_common.FromBigIntUint256(ctxPost, nil, vmerr.ErrInvalidTokenOrAmount); !errors.Is(err, common.ErrNilBigInt) {
		t.Fatalf("post FromBigIntUint256(nil) = %v, want ErrNilBigInt", err)
	}
	two256Plus7 := new(big.Int).Add(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(7))
	if got, err := abi_common.FromBigIntUint256(ctxPre, two256Plus7, vmerr.ErrInvalidTokenOrAmount); err != nil || got != common.FromUint64(7) {
		t.Fatalf("pre FromBigIntUint256(2^256+7) = (%s, %v), want (7, nil)", got, err)
	}
	if got, err := abi_common.FromBigIntUint256(ctxPre, big.NewInt(-1), vmerr.ErrInvalidTokenOrAmount); err != nil || got != maxU {
		t.Fatalf("pre FromBigIntUint256(-1) = (%s, %v), want (max, nil)", got, err)
	}
	if _, err := abi_common.FromBigIntUint256(ctxPost, two256Plus7, vmerr.ErrInvalidTokenOrAmount); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("post FromBigIntUint256(2^256+7) = %v, want ErrInvalidTokenOrAmount", err)
	}
	if _, err := abi_common.FromBigIntUint256(ctxPost, big.NewInt(-1), vmerr.ErrInvalidTokenOrAmount); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("post FromBigIntUint256(-1) = %v, want ErrInvalidTokenOrAmount", err)
	}

	// Unconditional legacy math.U256 wrap helpers
	if got := abi_common.WrapAddUint256(maxU, one); got != common.ZeroUint256() {
		t.Fatalf("WrapAddUint256(max,1) = %s, want 0", got)
	}
	wantMul, _ := maxU.Mul(two)
	if got := abi_common.WrapMulUint256(maxU, two); got != wantMul {
		t.Fatalf("WrapMulUint256(max,2) = %s, want %s", got, wantMul)
	}
	if _, err := abi_common.WrapMulDivUint256(one, one, common.ZeroUint256()); !errors.Is(err, common.ErrDivisionByZero) {
		t.Fatalf("WrapMulDivUint256(/0) = %v, want ErrDivisionByZero", err)
	}
	wantMD, _, _ := maxU.MulDivWrap(common.FromUint64(21), common.FromUint64(10))
	if got, err := abi_common.WrapMulDivUint256(maxU, common.FromUint64(21), common.FromUint64(10)); err != nil || got != wantMD {
		t.Fatalf("WrapMulDivUint256 overflow = (%s, %v), want (%s, nil)", got, err, wantMD)
	}
	if _, err := abi_common.WrapFromBigIntUint256(nil); !errors.Is(err, common.ErrNilBigInt) {
		t.Fatalf("WrapFromBigIntUint256(nil) = %v, want ErrNilBigInt", err)
	}
	if got, err := abi_common.WrapFromBigIntUint256(two256Plus7); err != nil || got != common.FromUint64(7) {
		t.Fatalf("WrapFromBigIntUint256(2^256+7) = (%s, %v), want (7, nil)", got, err)
	}
	if got, err := abi_common.WrapFromBigIntUint256(big.NewInt(-1)); err != nil || got != maxU {
		t.Fatalf("WrapFromBigIntUint256(-1) = (%s, %v), want (max, nil)", got, err)
	}
}

func TestDepositQsrOverflowPolicy(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	frontier := &nom.Momentum{Height: 100, TimestampUnix: 1_700_000_000}
	user := types.Address{0x00, 0xa1}
	maxU := common.MaxUint256()
	depM := abi_common.DepositQsrMethod{}
	sendBlk := &nom.AccountBlock{
		Address:       user,
		TokenStandard: types.QsrTokenStandard,
		Amount:        common.FromUint64(10),
		Data:          abi_common.PackDepositQsr(),
	}

	// Pre-spork: DepositQsr wraps modulo 2^256 (matching legacy math.U256).
	ctxPre := newMockVmContext(types.PillarContract, frontier, params)
	if err := abi_common.SaveQsrDeposit(ctxPre, user, maxU); err != nil {
		t.Fatalf("SaveQsrDeposit(pre): %v", err)
	}
	if _, err := depM.ReceiveBlock(ctxPre, sendBlk); err != nil {
		t.Fatalf("pre-spork DepositQsr overflow = %v, want wrap nil", err)
	}
	gotPre, err := abi_common.GetQsrDeposit(ctxPre, user)
	if err != nil || gotPre.Qsr != common.FromUint64(9) {
		t.Fatalf("pre-spork QsrDeposit = (%+v, %v), want 9", gotPre, err)
	}

	// Post-spork: DepositQsr rejects overflow with ErrInvalidTokenOrAmount and leaves storage untouched.
	ctxPost := newMockVmContext(types.PillarContract, frontier, params)
	ctxPost.sporks[types.DynamicPlasmaSpork] = true
	if err := abi_common.SaveQsrDeposit(ctxPost, user, maxU); err != nil {
		t.Fatalf("SaveQsrDeposit(post): %v", err)
	}
	if _, err := depM.ReceiveBlock(ctxPost, sendBlk); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("post-spork DepositQsr overflow = %v, want ErrInvalidTokenOrAmount", err)
	}
	gotPost, err := abi_common.GetQsrDeposit(ctxPost, user)
	if err != nil || gotPost.Qsr != maxU {
		t.Fatalf("post-spork QsrDeposit mutated = (%+v, %v), want %s", gotPost, err, maxU)
	}
}

func TestAddRewardAllFourFieldsOverflowPolicy(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	frontier := &nom.Momentum{Height: 100, TimestampUnix: 1_700_000_000}
	maxU := common.MaxUint256()
	one := common.OneUint256()
	zero := common.ZeroUint256()

	cases := []struct {
		name               string
		initDepZ, initDepQ common.Uint256
		initHstZ, initHstQ common.Uint256
		addZ, addQ         common.Uint256
		wantDepZ, wantDepQ common.Uint256
		wantHstZ, wantHstQ common.Uint256
	}{
		{
			name:     "dep.Znn",
			initDepZ: maxU, initDepQ: one, initHstZ: one, initHstQ: one,
			addZ: one, addQ: zero,
			wantDepZ: zero, wantDepQ: one, wantHstZ: common.FromUint64(2), wantHstQ: one,
		},
		{
			name:     "dep.Qsr",
			initDepZ: one, initDepQ: maxU, initHstZ: one, initHstQ: one,
			addZ: zero, addQ: one,
			wantDepZ: one, wantDepQ: zero, wantHstZ: one, wantHstQ: common.FromUint64(2),
		},
		{
			name:     "hist.Znn",
			initDepZ: one, initDepQ: one, initHstZ: maxU, initHstQ: one,
			addZ: one, addQ: zero,
			wantDepZ: common.FromUint64(2), wantDepQ: one, wantHstZ: zero, wantHstQ: one,
		},
		{
			name:     "hist.Qsr",
			initDepZ: one, initDepQ: one, initHstZ: one, initHstQ: maxU,
			addZ: zero, addQ: one,
			wantDepZ: one, wantDepQ: common.FromUint64(2), wantHstZ: one, wantHstQ: zero,
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr := types.Address{0x00, byte(0xb0 + i)}
			epoch := uint64(i + 1)

			// Pre-spork: wraps modulo 2^256 and updates both records.
			ctxPre := newMockVmContext(types.StakeContract, frontier, params)
			_ = abi_common.SaveRewardDeposit(ctxPre, &abi_common.RewardDeposit{Address: addr, Znn: tc.initDepZ, Qsr: tc.initDepQ})
			_ = abi_common.SaveRewardDepositHistory(ctxPre, &abi_common.RewardDepositHistory{Address: addr, Epoch: epoch, Znn: tc.initHstZ, Qsr: tc.initHstQ})
			if err := abi_common.AddReward(ctxPre, epoch, addr, tc.addZ, tc.addQ); err != nil {
				t.Fatalf("pre-spork AddReward(%s) = %v, want nil", tc.name, err)
			}
			depPre, err := abi_common.GetRewardDeposit(ctxPre, addr)
			if err != nil || depPre.Znn != tc.wantDepZ || depPre.Qsr != tc.wantDepQ {
				t.Fatalf("pre-spork dep = (%+v, %v), want (%s, %s)", depPre, err, tc.wantDepZ, tc.wantDepQ)
			}
			hstPre, err := abi_common.GetRewardDepositHistory(ctxPre, addr, epoch)
			if err != nil || hstPre.Znn != tc.wantHstZ || hstPre.Qsr != tc.wantHstQ {
				t.Fatalf("pre-spork hist = (%+v, %v), want (%s, %s)", hstPre, err, tc.wantHstZ, tc.wantHstQ)
			}

			// Post-spork: rejects with ErrInvalidTokenOrAmount and mutates NEITHER record.
			ctxPost := newMockVmContext(types.StakeContract, frontier, params)
			ctxPost.sporks[types.DynamicPlasmaSpork] = true
			_ = abi_common.SaveRewardDeposit(ctxPost, &abi_common.RewardDeposit{Address: addr, Znn: tc.initDepZ, Qsr: tc.initDepQ})
			_ = abi_common.SaveRewardDepositHistory(ctxPost, &abi_common.RewardDepositHistory{Address: addr, Epoch: epoch, Znn: tc.initHstZ, Qsr: tc.initHstQ})
			if err := abi_common.AddReward(ctxPost, epoch, addr, tc.addZ, tc.addQ); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
				t.Fatalf("post-spork AddReward(%s) = %v, want ErrInvalidTokenOrAmount", tc.name, err)
			}
			depPost, err := abi_common.GetRewardDeposit(ctxPost, addr)
			if err != nil || depPost.Znn != tc.initDepZ || depPost.Qsr != tc.initDepQ {
				t.Fatalf("post-spork dep mutated = (%+v, %v), want (%s, %s)", depPost, err, tc.initDepZ, tc.initDepQ)
			}
			hstPost, err := abi_common.GetRewardDepositHistory(ctxPost, addr, epoch)
			if err != nil || hstPost.Znn != tc.initHstZ || hstPost.Qsr != tc.initHstQ {
				t.Fatalf("post-spork hist mutated = (%+v, %v), want (%s, %s)", hstPost, err, tc.initHstZ, tc.initHstQ)
			}
		})
	}
}
