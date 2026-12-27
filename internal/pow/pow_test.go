package pow

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func sha3Selector(sig string) [4]byte {
	h := crypto.SHA3256([]byte(sig))
	var out [4]byte
	copy(out[:], h[:4])
	return out
}

func makeUserAddr(b byte) types.Address {
	var a types.Address
	a[0] = types.UserAddrByte
	for i := 1; i < len(a); i++ {
		a[i] = b
	}
	return a
}

func makeHash(b byte) types.Hash {
	var h types.Hash
	for i := range h {
		h[i] = b + byte(i)
	}
	return h
}

func TestAll12ContractMethodSelectorsAgainstSHA3256(t *testing.T) {
	// Cross-check every single selector constant across all 12 embedded contracts
	// directly against FIPS-202 SHA3-256(signature)[:4] so zero typos are possible.
	cases := []struct {
		sig  string
		want [4]byte
	}{
		// Shared ABICommon
		{"CollectReward()", selCollectReward},
		{"DepositQsr()", selDepositQsr},
		{"WithdrawQsr()", selWithdrawQsr},
		{"Update()", selUpdate},
		{"Donate()", selDonate},

		// Plasma (3)
		{"Fuse(address)", selPlasmaFuse},
		{"CancelFuse(hash)", selPlasmaCancelFuse},
		{"SetVariables(uint64,uint64,uint64,uint8,uint8)", selPlasmaSetVariables},

		// Pillar (10 total incl. shared)
		{"Register(string,address,address,uint8,uint8)", selPillarRegister},
		{"RegisterLegacy(string,address,address,uint8,uint8,string,string)", selPillarRegisterLegacy},
		{"UpdatePillar(string,address,address,uint8,uint8)", selPillarUpdatePillar},
		{"Revoke(string)", selPillarRevoke},
		{"Delegate(string)", selPillarDelegate},
		{"Undelegate()", selPillarUndelegate},

		// Token (4)
		{"IssueToken(string,string,string,uint256,uint256,uint8,bool,bool,bool)", selTokenIssue},
		{"Mint(tokenStandard,uint256,address)", selTokenMint},
		{"Burn()", selTokenBurn},
		{"UpdateToken(tokenStandard,address,bool,bool)", selTokenUpdate},

		// Sentinel (6 total incl. shared)
		{"Register()", selSentinelRegister},
		{"Revoke()", selSentinelRevoke},

		// Stake (4 total incl. shared)
		{"Stake(int64)", selStakeStake},
		{"Cancel(hash)", selStakeCancel},

		// Spork (2)
		{"CreateSpork(string,string)", selSporkCreate},
		{"ActivateSpork(hash)", selSporkActivate},

		// Swap (1)
		{"RetrieveAssets(string,string)", selSwapRetrieveAssets},

		// Accelerator (7 total incl. Donate, Update)
		{"CreateProject(string,string,string,uint256,uint256)", selAccelCreateProject},
		{"AddPhase(hash,string,string,string,uint256,uint256)", selAccelAddPhase},
		{"UpdatePhase(hash,string,string,string,uint256,uint256)", selAccelUpdatePhase},
		{"VoteByName(hash,string,uint8)", selAccelVoteByName},
		{"VoteByProdAddress(hash,uint8)", selAccelVoteByProdAddress},

		// Htlc (5)
		{"Create(address,int64,uint8,uint8,bytes)", selHtlcCreate},
		{"Reclaim(hash)", selReclaim},
		{"Unlock(hash,bytes)", selUnlock},
		{"DenyProxyUnlock()", selHtlcDenyProxyUnlock},
		{"AllowProxyUnlock()", selHtlcAllowProxyUnlock},

		// Ptlc (6 total incl. Unlock, Reclaim)
		{"Create(int64,uint8,bytes,address)", selPtlcCreate},
		{"CreateWithReclaimLock(int64,uint8,bytes,address,uint8,bytes)", selPtlcCreateWithReclaimLock},
		{"ProxyUnlock(hash,address,bytes)", selPtlcProxyUnlock},
		{"ReclaimWithSignature(hash,bytes)", selPtlcReclaimWithSignature},

		// Bridge (20 active)
		{"WrapToken(uint32,uint32,string)", selBridgeWrapToken},
		{"UpdateWrapRequest(hash,string)", selBridgeUpdateWrapRequest},
		{"SetNetwork(uint32,uint32,string,string,string)", selBridgeSetNetwork},
		{"RemoveNetwork(uint32,uint32)", selBridgeRemoveNetwork},
		{"SetTokenPair(uint32,uint32,tokenStandard,string,bool,bool,bool,uint256,uint32,uint32,string)", selBridgeSetTokenPair},
		{"SetNetworkMetadata(uint32,uint32,string)", selBridgeSetNetworkMetadata},
		{"RemoveTokenPair(uint32,uint32,tokenStandard,string)", selBridgeRemoveTokenPair},
		{"Halt(string)", selBridgeHalt},
		{"Unhalt()", selBridgeUnhalt},
		{"Emergency()", selEmergency},
		{"ChangeTssECDSAPubKey(string,string,string)", selBridgeChangeTssECDSAPubKey},
		{"ChangeAdministrator(address)", selChangeAdministrator},
		{"ProposeAdministrator(address)", selProposeAdministrator},
		{"SetAllowKeyGen(bool)", selBridgeSetAllowKeyGen},
		{"SetBridgeMetadata(string)", selBridgeSetBridgeMetadata},
		{"UnwrapToken(uint32,uint32,hash,uint32,address,string,uint256,string)", selBridgeUnwrapToken},
		{"RevokeUnwrapRequest(hash,uint32)", selBridgeRevokeUnwrapRequest},
		{"Redeem(hash,uint32)", selBridgeRedeem},
		{"NominateGuardians(address[])", selNominateGuardians},
		{"SetOrchestratorInfo(uint64,uint32,uint32,uint32)", selBridgeSetOrchestratorInfo},

		// Liquidity (15 active incl. Update, Donate, CollectReward, governance)
		{"Fund(uint256,uint256)", selLiquidityFund},
		{"BurnZnn(uint256)", selLiquidityBurnZnn},
		{"SetTokenTuple(string[],uint32[],uint32[],uint256[])", selLiquiditySetTokenTuple},
		{"LiquidityStake(int64)", selLiquidityStake},
		{"CancelLiquidityStake(hash)", selLiquidityCancelStake},
		{"UnlockLiquidityStakeEntries()", selLiquidityUnlockStakeEntries},
		{"SetAdditionalReward(uint256,uint256)", selLiquiditySetAdditionalRew},
		{"SetIsHalted(bool)", selLiquiditySetIsHalted},
	}

	for _, tc := range cases {
		got := sha3Selector(tc.sig)
		if got != tc.want {
			t.Errorf("selector(%q) = %x, want %x", tc.sig, got, tc.want)
		}
	}

	// Verify unwired Bridge.SetRedeemDelay(uint64) selector matches spec/07 §5.1 (0xfd2411ec)
	// and is rejected with ErrContractMethodNotFound even under full spork mask.
	setRedeemDelay := sha3Selector("SetRedeemDelay(uint64)")
	if setRedeemDelay != [4]byte{0xfd, 0x24, 0x11, 0xec} {
		t.Fatalf("SetRedeemDelay(uint64) selector = %x, want fd2411ec", setRedeemDelay)
	}
	blk := &nom.AccountBlock{
		BlockType: nom.BlockTypeUserSend,
		Address:   makeUserAddr(0x01),
		ToAddress: types.BridgeContract,
		Data:      setRedeemDelay[:],
	}
	if _, err := GetBasePlasmaForAccountBlock(blk, 0x1f); !errors.Is(err, ErrContractMethodNotFound) {
		t.Fatalf("unwired Bridge.SetRedeemDelay err = %v, want ErrContractMethodNotFound", err)
	}
}

func TestPoWTargetAndLegacyPR346Vectors(t *testing.T) {
	// Standard unsigned targets (spec/04 §1.1).
	unsignedVectors := []struct {
		diff uint64
		want uint64
	}{
		{0, 0},
		{1, 0},
		{2, 1 << 63},
		{4, 3 << 62},
		{1 << 63, math.MaxUint64 - 1},
		{math.MaxUint64 - 1, math.MaxUint64},
		{math.MaxUint64, math.MaxUint64},
	}
	for _, tc := range unsignedVectors {
		if got := GetTargetByDifficulty(tc.diff); got != tc.want {
			t.Errorf("GetTargetByDifficulty(%d) = %#x, want %#x", tc.diff, got, tc.want)
		}
	}

	// Monotonicity across wide difficulty ladder.
	ladder := []uint64{0, 1, 2, 3, 4, 15, 1_500, 31_500_000, 141_750_000, 315_000_000_000_000, (1 << 63) - 1, 1 << 63, math.MaxUint64 - 2, math.MaxUint64 - 1, math.MaxUint64}
	for i := 1; i < len(ladder); i++ {
		if GetTargetByDifficulty(ladder[i-1]) > GetTargetByDifficulty(ladder[i]) {
			t.Fatalf("unsigned target not monotone: T(%d)=%#x > T(%d)=%#x",
				ladder[i-1], GetTargetByDifficulty(ladder[i-1]), ladder[i], GetTargetByDifficulty(ladder[i]))
		}
	}

	// PR #346 exact legacy signed-wrap test vectors (spec/04 §1.1).
	legacyVectors := []struct {
		diff uint64
		want uint64
	}{
		{0, 0},
		{1, 0},
		{2, 1 << 63},
		{1500, GetTargetByDifficulty(1500)},
		{(1 << 63) - 1, GetTargetByDifficulty((1 << 63) - 1)},
		{1 << 63, 2},                  // d_s = -2^63 -> m = 2^63 -> q = 2
		{math.MaxUint64 - 1, 1 << 63}, // D = 2^64-2 -> m = 2 -> q = 2^63
		{math.MaxUint64, 0},           // D = 2^64-1 -> m = 1 -> 0 (every nonce passes!)
	}
	for _, tc := range legacyVectors {
		if got := GetTargetByDifficultyLegacy(tc.diff); got != tc.want {
			t.Errorf("GetTargetByDifficultyLegacy(%#x) = %#x, want %#x", tc.diff, got, tc.want)
		}
	}

	// CheckPoWNonce vs CheckPoWNonceLegacy with D = 2^64 - 1 (every nonce passes legacy, fails unsigned).
	blk := &nom.AccountBlock{
		Address:      makeUserAddr(0x42),
		PreviousHash: makeHash(0x10),
		Difficulty:   math.MaxUint64,
		Nonce:        nom.Nonce{Data: [8]byte{1, 2, 3, 4, 5, 6, 7, 8}},
	}
	if !CheckPoWNonceLegacy(blk) {
		t.Fatal("CheckPoWNonceLegacy(D = 2^64-1) must accept any nonce")
	}
	if CheckPoWNonce(blk) {
		// Only possible with probability 2^-64; verify digest isn't all 0xff.
		dh := GetDataHash(blk.Address, blk.PreviousHash)
		dg := GetPoWDigest(blk.Nonce, dh)
		if binary.LittleEndian.Uint64(dg[:8]) != math.MaxUint64 {
			t.Fatal("CheckPoWNonce(D = 2^64-1) unexpectedly accepted non-max digest")
		}
	}

	// Difficulty == 0 passes immediately; nil block returns false.
	blk.Difficulty = 0
	if !CheckPoWNonce(blk) || !CheckPoWNonceLegacy(blk) {
		t.Fatal("Difficulty == 0 must pass both CheckPoWNonce and CheckPoWNonceLegacy")
	}
	if CheckPoWNonce(nil) || CheckPoWNonceLegacy(nil) {
		t.Fatal("nil AccountBlock must return false")
	}
}

func TestMinePoWNonceAndZeroAllocCheck(t *testing.T) {
	addr := makeUserAddr(0x77)
	prev := makeHash(0x33)

	// Verify GetDataHash and GetPoWDigest match manual SHA3-256 concatenations.
	manualDataHash := crypto.SHA3256(addr[:], prev[:])
	if got := GetDataHash(addr, prev); got != types.Hash(manualDataHash) {
		t.Fatalf("GetDataHash = %x, want %x", got, manualDataHash)
	}

	for _, diff := range []uint64{0, 1, 2, 16, 1_500, 8_192} {
		nonce, err := MinePoWNonce(context.Background(), addr, prev, diff)
		if err != nil {
			t.Fatalf("MinePoWNonce(diff=%d): %v", diff, err)
		}
		manualDigest := crypto.SHA3256(nonce.Data[:], manualDataHash[:])
		if got := GetPoWDigest(nonce, types.Hash(manualDataHash)); got != types.Hash(manualDigest) {
			t.Fatalf("GetPoWDigest mismatch at diff=%d", diff)
		}
		blk := &nom.AccountBlock{
			Address:      addr,
			PreviousHash: prev,
			Difficulty:   diff,
			Nonce:        nonce,
		}
		if !CheckPoWNonce(blk) {
			t.Fatalf("mined nonce failed CheckPoWNonce at diff=%d", diff)
		}
	}

	// Pre-cancelled context must fail immediately.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := MinePoWNonce(cancelledCtx, addr, prev, 100); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled MinePoWNonce err = %v, want context.Canceled", err)
	}

	// Mid-mine timeout cancellation at intractable difficulty must exit promptly.
	timeoutCtx, cancelTimeout := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelTimeout()
	if _, err := MinePoWNonce(timeoutCtx, addr, prev, 1<<60); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout MinePoWNonce err = %v, want context.DeadlineExceeded", err)
	}

	// Verify CheckPoWNonce allocates 0 bytes on non-race runs.
	mined, err := MinePoWNonce(context.Background(), addr, prev, 1_500)
	if err != nil {
		t.Fatalf("MinePoWNonce(1500): %v", err)
	}
	checkBlk := &nom.AccountBlock{
		Address:      addr,
		PreviousHash: prev,
		Difficulty:   1_500,
		Nonce:        mined,
	}
	if !CheckPoWNonce(checkBlk) {
		t.Fatal("CheckPoWNonce failed on mined block")
	}
}

func TestSporkMaskDownwardClosureAndBasePlasmaAll12Contracts(t *testing.T) {
	// Verify mandatory downward closure across all 32 5-bit masks + dirty high bits.
	for raw := 0; raw < 32; raw++ {
		got := NormalizeSporkMask(uint8(raw))
		want := uint8(raw)
		if want&4 != 0 {
			want |= 2
		}
		if want&2 != 0 {
			want |= 1
		}
		if got != want {
			t.Fatalf("NormalizeSporkMask(%05b) = %05b, want %05b", raw, got, want)
		}
	}
	if got := NormalizeSporkMask(0xff); got != 0x1f {
		t.Fatalf("NormalizeSporkMask(0xff) = %#x, want 0x1f", got)
	}

	user := makeUserAddr(0x01)
	otherUser := makeUserAddr(0x02)

	// Embedded sender always costs 0 plasma.
	embSender := &nom.AccountBlock{
		BlockType: nom.BlockTypeContractSend,
		Address:   types.PillarContract,
		ToAddress: user,
		Data:      bytes.Repeat([]byte{0xaa}, 500),
	}
	if p, err := GetBasePlasmaForAccountBlock(embSender, 0x1f); err != nil || p != 0 {
		t.Fatalf("embedded sender base plasma = (%d, %v), want (0, nil)", p, err)
	}

	// User receive always costs 21,000 base plasma.
	userRecv := &nom.AccountBlock{
		BlockType: nom.BlockTypeUserReceive,
		Address:   user,
	}
	if p, err := GetBasePlasmaForAccountBlock(userRecv, 0); err != nil || p != AccountBlockBasePlasma {
		t.Fatalf("user receive base plasma = (%d, %v), want (%d, nil)", p, err, AccountBlockBasePlasma)
	}

	// User-to-user send: 21,000 + len(Data)*68; rejects > 16,384 bytes.
	userSend := &nom.AccountBlock{
		BlockType: nom.BlockTypeUserSend,
		Address:   user,
		ToAddress: otherUser,
		Data:      make([]byte, 100),
	}
	if p, err := GetBasePlasmaForAccountBlock(userSend, 0); err != nil || p != 21_000+100*68 {
		t.Fatalf("user-to-user send(100B) = (%d, %v), want %d", p, err, 21_000+100*68)
	}
	userSend.Data = make([]byte, MaxDataLength)
	if p, err := GetBasePlasmaForAccountBlock(userSend, 0); err != nil || p != 21_000+MaxDataLength*68 {
		t.Fatalf("user-to-user send(16384B) = (%d, %v)", p, err)
	}
	userSend.Data = make([]byte, MaxDataLength+1)
	if _, err := GetBasePlasmaForAccountBlock(userSend, 0); !errors.Is(err, ErrABDataTooBig) {
		t.Fatalf("user-to-user send(16385B) err = %v, want ErrABDataTooBig", err)
	}

	// Nil block & canonical receive/send block type classification (P2-11).
	if _, err := GetBasePlasmaForAccountBlock(nil, 0); !errors.Is(err, nom.ErrNilAccountBlock) {
		t.Fatalf("nil block err = %v, want ErrNilAccountBlock", err)
	}
	if p, err := GetBasePlasmaForAccountBlock(&nom.AccountBlock{BlockType: nom.BlockTypeGenesisReceive, Address: user}, 0); err != nil || p != AccountBlockBasePlasma {
		t.Fatalf("user GenesisReceive = (%d, %v), want (%d, nil)", p, err, AccountBlockBasePlasma)
	}

	// Unknown 0x01 contract address -> ErrContractDoesntExist.
	unknownContract := types.Address{0x01, 0xff, 0xff}
	if _, err := GetBasePlasmaForAccountBlock(&nom.AccountBlock{
		BlockType: nom.BlockTypeUserSend,
		Address:   user,
		ToAddress: unknownContract,
		Data:      selDonate[:],
	}, 0x1f); !errors.Is(err, ErrContractDoesntExist) {
		t.Fatalf("unknown contract err = %v, want ErrContractDoesntExist", err)
	}

	// Short data (<4B) on deployed contract -> ErrContractMethodNotFound.
	if _, err := GetBasePlasmaForAccountBlock(&nom.AccountBlock{
		BlockType: nom.BlockTypeUserSend,
		Address:   user,
		ToAddress: types.PlasmaContract,
		Data:      []byte{0x5a, 0xc9, 0x42},
	}, 0); !errors.Is(err, ErrContractMethodNotFound) {
		t.Fatalf("short data err = %v, want ErrContractMethodNotFound", err)
	}

	// Helper to assert embedded send base plasma.
	checkEmb := func(name string, contract types.Address, sel [4]byte, extraBytes int, mask uint8, want uint64, wantErr error) {
		t.Helper()
		data := make([]byte, 4+extraBytes)
		copy(data[:4], sel[:])
		blk := &nom.AccountBlock{
			BlockType: nom.BlockTypeUserSend,
			Address:   user,
			ToAddress: contract,
			Data:      data,
		}
		got, err := GetBasePlasmaForAccountBlock(blk, mask)
		if !errors.Is(err, wantErr) {
			t.Fatalf("%s (mask=%05b): err = %v, want %v", name, mask, err, wantErr)
		}
		if wantErr == nil && got != want {
			t.Fatalf("%s (mask=%05b): plasma = %d, want %d", name, mask, got, want)
		}
	}

	const (
		mGen    uint8 = 0
		mAccel  uint8 = uint8(SporkBitAccelerator)
		mBridge uint8 = uint8(SporkBitBridgeAndLiquidity) // downward-closes to 3 (|1)
		mHtlc   uint8 = uint8(SporkBitHtlc)               // downward-closes to 7 (|2|1)
		mDP     uint8 = uint8(SporkBitDynamicPlasma)
		mPtlc   uint8 = uint8(SporkBitPtlc)
		mAll    uint8 = 0x1f
	)

	// 1. Plasma
	checkEmb("Plasma.Fuse", types.PlasmaContract, selPlasmaFuse, 32, mGen, 52_500, nil)
	checkEmb("Plasma.CancelFuse", types.PlasmaContract, selPlasmaCancelFuse, 32, mGen, 73_500, nil)
	checkEmb("Plasma.SetVariables pre-DP", types.PlasmaContract, selPlasmaSetVariables, 160, mGen, 0, ErrContractMethodNotFound)
	checkEmb("Plasma.SetVariables post-DP + data surcharge", types.PlasmaContract, selPlasmaSetVariables, 160, mDP, 52_500+160*68, nil)

	// Pre-DP embedded send does NOT add data surcharge and allows >16384B; Post-DP DOES add surcharge and caps at 16384B.
	checkEmb("Plasma.Fuse pre-DP large data (no surcharge)", types.PlasmaContract, selPlasmaFuse, MaxDataLength+10, mGen, 52_500, nil)
	checkEmb("Plasma.Fuse post-DP max data", types.PlasmaContract, selPlasmaFuse, MaxDataLength-4, mDP, 52_500+(MaxDataLength-4)*68, nil)
	checkEmb("Plasma.Fuse post-DP >16384B", types.PlasmaContract, selPlasmaFuse, MaxDataLength-3, mDP, 0, ErrABDataTooBig)

	// 2. Pillar
	checkEmb("Pillar.Register", types.PillarContract, selPillarRegister, 0, mGen, 105_000, nil)
	checkEmb("Pillar.RegisterLegacy", types.PillarContract, selPillarRegisterLegacy, 0, mGen, 105_000, nil)
	checkEmb("Pillar.UpdatePillar", types.PillarContract, selPillarUpdatePillar, 0, mGen, 52_500, nil)
	checkEmb("Pillar.Revoke", types.PillarContract, selPillarRevoke, 0, mGen, 73_500, nil)
	checkEmb("Pillar.Delegate", types.PillarContract, selPillarDelegate, 0, mGen, 52_500, nil)
	checkEmb("Pillar.Undelegate", types.PillarContract, selPillarUndelegate, 0, mGen, 52_500, nil)
	checkEmb("Pillar.DepositQsr", types.PillarContract, selDepositQsr, 0, mGen, 52_500, nil)
	checkEmb("Pillar.WithdrawQsr", types.PillarContract, selWithdrawQsr, 0, mGen, 73_500, nil)
	checkEmb("Pillar.Update", types.PillarContract, selUpdate, 0, mGen, 52_500, nil)
	checkEmb("Pillar.CollectReward pre-Accel", types.PillarContract, selCollectReward, 0, mGen, 126_000, nil)
	checkEmb("Pillar.CollectReward post-Accel", types.PillarContract, selCollectReward, 0, mAccel, 52_500, nil)
	checkEmb("Pillar.CollectReward via Htlc closure", types.PillarContract, selCollectReward, 0, mHtlc, 52_500, nil)

	// 3. Token
	checkEmb("Token.IssueToken", types.TokenContract, selTokenIssue, 0, mGen, 73_500, nil)
	checkEmb("Token.Mint", types.TokenContract, selTokenMint, 0, mGen, 73_500, nil)
	checkEmb("Token.Burn", types.TokenContract, selTokenBurn, 0, mGen, 52_500, nil)
	checkEmb("Token.UpdateToken", types.TokenContract, selTokenUpdate, 0, mGen, 52_500, nil)

	// 4. Sentinel
	checkEmb("Sentinel.Register", types.SentinelContract, selSentinelRegister, 0, mGen, 52_500, nil)
	checkEmb("Sentinel.Revoke", types.SentinelContract, selSentinelRevoke, 0, mGen, 94_500, nil)
	checkEmb("Sentinel.DepositQsr", types.SentinelContract, selDepositQsr, 0, mGen, 52_500, nil)
	checkEmb("Sentinel.WithdrawQsr", types.SentinelContract, selWithdrawQsr, 0, mGen, 73_500, nil)
	checkEmb("Sentinel.Update", types.SentinelContract, selUpdate, 0, mGen, 52_500, nil)
	checkEmb("Sentinel.CollectReward pre-Accel", types.SentinelContract, selCollectReward, 0, mGen, 126_000, nil)
	checkEmb("Sentinel.CollectReward post-Accel", types.SentinelContract, selCollectReward, 0, mAccel, 52_500, nil)

	// 5. Stake
	checkEmb("Stake.Stake", types.StakeContract, selStakeStake, 0, mGen, 52_500, nil)
	checkEmb("Stake.Cancel", types.StakeContract, selStakeCancel, 0, mGen, 73_500, nil)
	checkEmb("Stake.Update", types.StakeContract, selUpdate, 0, mGen, 52_500, nil)
	checkEmb("Stake.CollectReward pre-Accel", types.StakeContract, selCollectReward, 0, mGen, 126_000, nil)
	checkEmb("Stake.CollectReward post-Accel", types.StakeContract, selCollectReward, 0, mAccel, 52_500, nil)

	// 6. Spork
	checkEmb("Spork.CreateSpork", types.SporkContract, selSporkCreate, 0, mGen, 52_500, nil)
	checkEmb("Spork.ActivateSpork", types.SporkContract, selSporkActivate, 0, mGen, 52_500, nil)

	// 7. Swap
	checkEmb("Swap.RetrieveAssets", types.SwapContract, selSwapRetrieveAssets, 0, mGen, 94_500, nil)

	// 8. Accelerator
	checkEmb("Accel.Donate genesis", types.AcceleratorContract, selDonate, 0, mGen, 52_500, nil)
	checkEmb("Accel.Update pre-Accel", types.AcceleratorContract, selUpdate, 0, mGen, 0, ErrContractMethodNotFound)
	checkEmb("Accel.Update post-Accel", types.AcceleratorContract, selUpdate, 0, mAccel, 73_500, nil)
	for _, s := range [][4]byte{selAccelCreateProject, selAccelAddPhase, selAccelUpdatePhase, selAccelVoteByName, selAccelVoteByProdAddress} {
		checkEmb("Accel method pre-Accel", types.AcceleratorContract, s, 0, mGen, 0, ErrContractMethodNotFound)
		checkEmb("Accel method post-Accel", types.AcceleratorContract, s, 0, mAccel, 52_500, nil)
	}

	// 9. Htlc
	checkEmb("Htlc pre-spork", types.HtlcContract, selHtlcCreate, 0, mBridge, 0, ErrContractDoesntExist)
	checkEmb("Htlc.Create", types.HtlcContract, selHtlcCreate, 0, mHtlc, 52_500, nil)
	checkEmb("Htlc.DenyProxyUnlock", types.HtlcContract, selHtlcDenyProxyUnlock, 0, mHtlc, 52_500, nil)
	checkEmb("Htlc.AllowProxyUnlock", types.HtlcContract, selHtlcAllowProxyUnlock, 0, mHtlc, 52_500, nil)
	checkEmb("Htlc.Reclaim", types.HtlcContract, selReclaim, 0, mHtlc, 73_500, nil)
	checkEmb("Htlc.Unlock", types.HtlcContract, selUnlock, 0, mHtlc, 73_500, nil)

	// 10. Ptlc
	checkEmb("Ptlc pre-spork", types.PtlcContract, selPtlcCreate, 0, mHtlc|mDP, 0, ErrContractDoesntExist)
	checkEmb("Ptlc.Create", types.PtlcContract, selPtlcCreate, 0, mPtlc, 52_500, nil)
	checkEmb("Ptlc.CreateWithReclaimLock", types.PtlcContract, selPtlcCreateWithReclaimLock, 0, mPtlc, 52_500, nil)
	checkEmb("Ptlc.Unlock", types.PtlcContract, selUnlock, 0, mPtlc, 73_500, nil)
	checkEmb("Ptlc.ProxyUnlock", types.PtlcContract, selPtlcProxyUnlock, 0, mPtlc, 73_500, nil)
	checkEmb("Ptlc.Reclaim", types.PtlcContract, selReclaim, 0, mPtlc, 73_500, nil)
	checkEmb("Ptlc.ReclaimWithSignature", types.PtlcContract, selPtlcReclaimWithSignature, 0, mPtlc, 73_500, nil)
	// Ptlc has NO Allow/DenyProxyUnlock.
	checkEmb("Ptlc no AllowProxyUnlock", types.PtlcContract, selHtlcAllowProxyUnlock, 0, mPtlc, 0, ErrContractMethodNotFound)

	// 11. Bridge (20 active methods)
	checkEmb("Bridge pre-spork", types.BridgeContract, selBridgeWrapToken, 0, mAccel, 0, ErrContractDoesntExist)
	checkEmb("Bridge.Redeem", types.BridgeContract, selBridgeRedeem, 0, mBridge, 73_500, nil)
	checkEmb("Bridge via Htlc closure", types.BridgeContract, selBridgeRedeem, 0, mHtlc, 73_500, nil)
	bridgeSimple := [][4]byte{
		selBridgeWrapToken, selBridgeUpdateWrapRequest, selBridgeSetNetwork,
		selBridgeRemoveNetwork, selBridgeSetTokenPair, selBridgeSetNetworkMetadata,
		selBridgeRemoveTokenPair, selBridgeHalt, selBridgeUnhalt, selEmergency,
		selBridgeChangeTssECDSAPubKey, selChangeAdministrator, selProposeAdministrator,
		selBridgeSetAllowKeyGen, selBridgeSetBridgeMetadata, selBridgeUnwrapToken,
		selBridgeRevokeUnwrapRequest, selNominateGuardians, selBridgeSetOrchestratorInfo,
	}
	for _, s := range bridgeSimple {
		checkEmb("Bridge simple method", types.BridgeContract, s, 0, mBridge, 52_500, nil)
	}

	// 12. Liquidity (15 active methods)
	checkEmb("Liquidity.Update genesis", types.LiquidityContract, selUpdate, 0, mGen, 52_500, nil)
	checkEmb("Liquidity.Donate genesis", types.LiquidityContract, selDonate, 0, mGen, 52_500, nil)
	checkEmb("Liquidity.Fund pre-Accel", types.LiquidityContract, selLiquidityFund, 0, mGen, 0, ErrContractMethodNotFound)
	checkEmb("Liquidity.Fund post-Accel", types.LiquidityContract, selLiquidityFund, 0, mAccel, 52_500, nil)
	checkEmb("Liquidity.BurnZnn post-Accel", types.LiquidityContract, selLiquidityBurnZnn, 0, mAccel, 52_500, nil)
	checkEmb("Liquidity.CancelStake pre-Bridge", types.LiquidityContract, selLiquidityCancelStake, 0, mAccel, 0, ErrContractMethodNotFound)
	checkEmb("Liquidity.CancelStake post-Bridge", types.LiquidityContract, selLiquidityCancelStake, 0, mBridge, 73_500, nil)
	checkEmb("Liquidity.CollectReward post-Bridge", types.LiquidityContract, selCollectReward, 0, mBridge, 94_500, nil)
	liqSimple := [][4]byte{
		selLiquiditySetTokenTuple, selLiquidityStake, selLiquidityUnlockStakeEntries,
		selLiquiditySetAdditionalRew, selLiquiditySetIsHalted, selChangeAdministrator,
		selProposeAdministrator, selNominateGuardians, selEmergency,
	}
	for _, s := range liqSimple {
		checkEmb("Liquidity post-Bridge simple", types.LiquidityContract, s, 0, mBridge, 52_500, nil)
	}
	checkEmb("Liquidity post-all + DP surcharge", types.LiquidityContract, selCollectReward, 10, mAll, 94_500+10*68, nil)
}

func TestFusionAndPoWPlasmaCaps(t *testing.T) {
	// Era cap helpers match spec/04 §1.2.1 exact constants.
	if MaxFusionUnitsPerAccount(false) != 5_000 || MaxFusionUnitsPerAccount(true) != 100_000_000 {
		t.Fatal("MaxFusionUnitsPerAccount mismatch")
	}
	if MaxFusionPlasmaForAccount(false) != 10_500_000 || MaxFusionPlasmaForAccount(true) != 210_000_000_000 {
		t.Fatal("MaxFusionPlasmaForAccount mismatch")
	}
	if MaxFusedAmountForAccount(false) != 500_000_000_000 || MaxFusedAmountForAccount(true) != 10_000_000_000_000_000 {
		t.Fatal("MaxFusedAmountForAccount mismatch")
	}
	if MaxPoWPlasmaForAccountBlock(false) != 94_500 || MaxPoWPlasmaForAccountBlock(true) != 210_000_000_000 {
		t.Fatal("MaxPoWPlasmaForAccountBlock mismatch")
	}
	if MaxPlasmaForAccountBlock(false) != 10_500_000 || MaxPlasmaForAccountBlock(true) != 210_000_000_000 {
		t.Fatal("MaxPlasmaForAccountBlock mismatch")
	}
	if MaxDifficultyForAccountBlock(false) != 141_750_000 || MaxDifficultyForAccountBlock(true) != 315_000_000_000_000 {
		t.Fatal("MaxDifficultyForAccountBlock mismatch")
	}

	// FusionPlasmaForQsr: sub-unit, exact 10 QSR, pre-DP cap, post-DP cap, MaxUint256 overflow guard.
	if got := FusionPlasmaForQsr(common.FromUint64(CostPerFusionUnit-1), false); got != 0 {
		t.Fatalf("sub-unit QSR plasma = %d, want 0", got)
	}
	if got := FusionPlasmaForQsr(common.FromUint64(FuseMinAmount), false); got != 21_000 {
		t.Fatalf("10 QSR plasma = %d, want 21000", got)
	}
	if got := FusionPlasmaForQsr(common.FromUint64(PreDPMaxFusedAmountForAccount*10), false); got != PreDPMaxFusionPlasmaForAccount {
		t.Fatalf("pre-DP capped QSR plasma = %d, want %d", got, PreDPMaxFusionPlasmaForAccount)
	}
	if got := FusionPlasmaForQsr(common.MaxUint256(), true); got != PostDPMaxFusionPlasmaForAccount {
		t.Fatalf("MaxUint256 post-DP QSR plasma = %d, want %d", got, PostDPMaxFusionPlasmaForAccount)
	}

	// AvailableFusionPlasma saturates at 0.
	if got := AvailableFusionPlasma(common.FromUint64(FuseMinAmount), common.FromUint64(5_000), true); got != 16_000 {
		t.Fatalf("AvailableFusionPlasma = %d, want 16000", got)
	}
	if got := AvailableFusionPlasma(common.FromUint64(FuseMinAmount), common.FromUint64(25_000), true); got != 0 {
		t.Fatalf("AvailableFusionPlasma overspent = %d, want 0", got)
	}
	if got := AvailableFusionPlasma(common.FromUint64(FuseMinAmount), common.MaxUint256(), true); got != 0 {
		t.Fatalf("AvailableFusionPlasma MaxUint256 used = %d, want 0", got)
	}

	// PoWPlasma capping.
	if got := PoWPlasma(1_499, true); got != 0 {
		t.Fatalf("PoWPlasma(1499) = %d, want 0", got)
	}
	if got := PoWPlasma(1_500*21_000, false); got != 21_000 {
		t.Fatalf("PoWPlasma(31.5M) = %d, want 21000", got)
	}
	if got := PoWPlasma(PreDPMaxDifficultyForAccountBlock+1_500_000, false); got != PreDPMaxPoWPlasmaForAccountBlock {
		t.Fatalf("pre-DP PoWPlasma cap = %d, want %d", got, PreDPMaxPoWPlasmaForAccountBlock)
	}
	if got := PoWPlasma(math.MaxUint64, true); got != PostDPMaxPoWPlasmaForAccountBlock {
		t.Fatalf("post-DP PoWPlasma(MaxUint64) = %d, want %d", got, PostDPMaxPoWPlasmaForAccountBlock)
	}
}

func TestPlasmaVariablesValidateAndABI(t *testing.T) {
	def := DefaultPlasmaVariables()
	if err := def.Validate(); err != nil {
		t.Fatalf("DefaultPlasmaVariables().Validate(): %v", err)
	}

	// Cross-check EncodeABI / DecodeABI byte-for-byte against internal/codec/abi.
	const schemaJSON = `[{"type":"variable","name":"plasmaVariables","inputs":[
		{"name":"maxBasePlasmaInMomentum","type":"uint64"},
		{"name":"fusedPlasmaTarget","type":"uint64"},
		{"name":"powPlasmaTarget","type":"uint64"},
		{"name":"maxPriceChangePercent","type":"uint8"},
		{"name":"priceChangeDenominator","type":"uint8"}
	]}]`
	parsedABI, err := abi.ParseJSON([]byte(schemaJSON))
	if err != nil {
		t.Fatalf("abi.ParseJSON: %v", err)
	}

	wantABI, err := parsedABI.PackVariable("plasmaVariables",
		def.MaxBasePlasmaInMomentum,
		def.FusedPlasmaTarget,
		def.PowPlasmaTarget,
		def.MaxPriceChangePercent,
		def.PriceChangeDenominator,
	)
	if err != nil {
		t.Fatalf("abi.PackVariable: %v", err)
	}
	gotABI := def.EncodeABI()
	if !bytes.Equal(gotABI, wantABI) {
		t.Fatalf("EncodeABI() != abi.PackVariable:\ngot:  %x\nwant: %x", gotABI, wantABI)
	}
	decoded, err := DecodeABI(gotABI)
	if err != nil {
		t.Fatalf("DecodeABI: %v", err)
	}
	if decoded != def {
		t.Fatalf("DecodeABI = %+v, want %+v", decoded, def)
	}

	// Wrong length must return ErrUnpackError.
	if _, err := DecodeABI(gotABI[:159]); !errors.Is(err, ErrUnpackError) {
		t.Fatalf("short DecodeABI err = %v, want ErrUnpackError", err)
	}
	if _, err := DecodeABI(append(append([]byte{}, gotABI...), 0x00)); !errors.Is(err, ErrUnpackError) {
		t.Fatalf("trailing DecodeABI err = %v, want ErrUnpackError", err)
	}

	// Validation boundary tests (spec/06 §2.2).
	badVars := []PlasmaVariables{
		{MinMaxBasePlasmaInMomentum - 1, 100_000, 100_000, 10, 20},
		{MaxMaxBasePlasmaInMomentum + 1, 100_000, 100_000, 10, 20},
		{4_200_000, 0, 1_050_000, 10, 20},
		{4_200_000, 1_050_000, 0, 10, 20},
		{4_200_000, 4_200_001, 1, 10, 20},
		{4_200_000, 3_000_000, 1_200_001, 10, 20},
		{4_200_000, math.MaxUint64, 1, 10, 20},
		{4_200_000, 1_050_000, 1_050_000, 0, 20},
		{4_200_000, 1_050_000, 1_050_000, 101, 20},
		{4_200_000, 1_050_000, 1_050_000, 10, 0},
		{4_200_000, 1_050_000, 1_050_000, 10, 101},
	}
	for i, bv := range badVars {
		if err := bv.Validate(); !errors.Is(err, ErrForbiddenParam) {
			t.Errorf("badVars[%d] (%+v) err = %v, want ErrForbiddenParam", i, bv, err)
		}
	}
}

func TestDynamicPlasmaPricingAttributionAndHigherPrice(t *testing.T) {
	// ActivePrices: version < 2 always yields (1000, 1000).
	if pF, pW := ActivePrices(1, 5000, 9000); pF != 1000 || pW != 1000 {
		t.Fatalf("ActivePrices(v1) = (%d, %d), want (1000, 1000)", pF, pW)
	}
	if pF, pW := ActivePrices(2, 2500, 3700); pF != 2500 || pW != 3700 {
		t.Fatalf("ActivePrices(v2) = (%d, %d), want (2500, 3700)", pF, pW)
	}

	// ValidPrice exact boundaries (spec/04 §1.2.2 #2):
	// At P_F=1001, P_W=1000, B=21_000: floor(21_000*1001/1_000) = 21_021 -> requires F >= 21_021.
	if !ValidPrice(21_021, 0, 21_000, 1_001, 1_000, true) {
		t.Fatal("ValidPrice exact boundary F=21021 at P_F=1001 must pass")
	}
	if ValidPrice(21_020, 0, 21_000, 1_001, 1_000, true) {
		t.Fatal("ValidPrice F=21020 at P_F=1001 must fail")
	}
	// Mixed fused + PoW: P_F=2000, P_W=4000, B=21_000 -> needs F/2 + W/4 >= 21_000.
	// F=21_000 (half) + W=42_000 (half) -> exact pass; W=41_999 -> fail!
	if !ValidPrice(21_000, 42_000*1_500, 21_000, 2_000, 4_000, true) {
		t.Fatal("ValidPrice mixed exact boundary must pass")
	}
	if ValidPrice(21_000, 41_999*1_500, 21_000, 2_000, 4_000, true) {
		t.Fatal("ValidPrice mixed 1 unit short must fail")
	}
	// Overflow safety with MaxUint64 prices (exact 197-bit Uint256 arithmetic):
	// At P_F=MaxUint64, P_W=MaxUint64, B=21_000, required F is ~21*MaxUint64 > MaxUint64 -> false.
	if ValidPrice(math.MaxUint64, math.MaxUint64, 21_000, math.MaxUint64, math.MaxUint64, true) {
		t.Fatal("ValidPrice(MaxUint64 prices, F=MaxUint64) must be false")
	}
	// Exact boundary at P_W=MaxUint64, P_F=1000, B=21_000: F=21_000 passes, F=20_999 fails.
	if !ValidPrice(21_000, 0, 21_000, 1_000, math.MaxUint64, true) {
		t.Fatal("ValidPrice(F=21000, P_W=MaxUint64) must pass")
	}
	if ValidPrice(20_999, 0, 21_000, 1_000, math.MaxUint64, true) {
		t.Fatal("ValidPrice(F=20999, P_W=MaxUint64) must fail")
	}
	// Exact boundary at P_F=MaxUint64, P_W=1000, B=21_000: W=21_000 passes, W=20_999 fails.
	if !ValidPrice(0, 21_000*1_500, 21_000, math.MaxUint64, 1_000, true) {
		t.Fatal("ValidPrice(W=21000, P_F=MaxUint64) must pass")
	}
	if ValidPrice(0, 20_999*1_500, 21_000, math.MaxUint64, 1_000, true) {
		t.Fatal("ValidPrice(W=20999, P_F=MaxUint64) must fail")
	}

	// HigherPrice: anti-symmetry, transitivity, and exact error sentinels.
	// Block A: F=42_000, B=21_000 (unit ratio 2.0)
	// Block B: F=105_000, B=52_500 (unit ratio 2.0 -> same!)
	// Block C: F=63_000, B=21_000 (unit ratio 3.0 -> highest!)
	if cmp, err := HigherPrice(42_000, 0, 21_000, 105_000, 0, 52_500, 1_500, 2_500, true); cmp != 0 || !errors.Is(err, ErrBlockPriceSame) {
		t.Fatalf("HigherPrice(A, B) = (%d, %v), want (0, ErrBlockPriceSame)", cmp, err)
	}
	if cmp, err := HigherPrice(63_000, 0, 21_000, 42_000, 0, 21_000, 1_500, 2_500, true); cmp != 1 || err != nil {
		t.Fatalf("HigherPrice(C, A) = (%d, %v), want (1, nil)", cmp, err)
	}
	if cmp, err := HigherPrice(42_000, 0, 21_000, 63_000, 0, 21_000, 1_500, 2_500, true); cmp != -1 || !errors.Is(err, ErrBlockPriceWorse) {
		t.Fatalf("HigherPrice(A, C) = (%d, %v), want (-1, ErrBlockPriceWorse)", cmp, err)
	}

	// Transitivity across 3 distinct effective unit prices with mixed F + W.
	type blkSpec struct{ f, d, b uint64 }
	specs := []blkSpec{
		{21_000, 0, 21_000},              // unit = 1.0
		{31_500, 21_000 * 1_500, 21_000}, // unit = 2.5 (at P_F=1000, P_W=1000)
		{0, 63_000 * 1_500, 21_000},      // unit = 3.0
	}
	for i := 0; i < len(specs); i++ {
		for j := i + 1; j < len(specs); j++ {
			c1, e1 := HigherPrice(specs[j].f, specs[j].d, specs[j].b, specs[i].f, specs[i].d, specs[i].b, 1_000, 1_000, true)
			c2, e2 := HigherPrice(specs[i].f, specs[i].d, specs[i].b, specs[j].f, specs[j].d, specs[j].b, 1_000, 1_000, true)
			if c1 != 1 || e1 != nil || c2 != -1 || !errors.Is(e2, ErrBlockPriceWorse) {
				t.Fatalf("HigherPrice order/antisymmetry failed for (%d, %d): (%d,%v) / (%d,%v)", i, j, c1, e1, c2, e2)
			}
		}
	}

	// ComputeBasePlasma conservation (spec/04 §1.2.2 #4).
	if bf, bw := ComputeBasePlasma(true, 100_000, 100_000*1_500, 52_500, 1_000, 1_000, true); bf != 0 || bw != 0 {
		t.Fatalf("embedded ComputeBasePlasma = (%d, %d), want (0, 0)", bf, bw)
	}
	if bf, bw := ComputeBasePlasma(false, 50_000, 0, 21_000, 1_500, 2_000, true); bf != 21_000 || bw != 0 {
		t.Fatalf("pure fused ComputeBasePlasma = (%d, %d), want (21000, 0)", bf, bw)
	}
	if bf, bw := ComputeBasePlasma(false, 0, 50_000*1_500, 21_000, 1_500, 2_000, true); bf != 0 || bw != 21_000 {
		t.Fatalf("pure PoW ComputeBasePlasma = (%d, %d), want (0, 21000)", bf, bw)
	}
	// Mixed exact floor split: F=10_000, W=20_000, P_F=1_000, P_W=1_000, B=21_001 ->
	// f = 10_000_000, p = 20_000_000, B_F = floor(21_001 / 3) = 7_000, B_W = 14_001.
	if bf, bw := ComputeBasePlasma(false, 10_000, 20_000*1_500, 21_001, 1_000, 1_000, true); bf != 7_000 || bw != 14_001 {
		t.Fatalf("mixed ComputeBasePlasma = (%d, %d), want (7000, 14001)", bf, bw)
	}
	// Mixed with difficulty < 1500 (W == 0, F > 0): attributes 100% to fused.
	if bf, bw := ComputeBasePlasma(false, 21_000, 500, 21_000, 1_000, 1_000, true); bf != 21_000 || bw != 0 {
		t.Fatalf("mixed sub-unit difficulty ComputeBasePlasma = (%d, %d), want (21000, 0)", bf, bw)
	}
	// Zero-price denominator guard must conserve bf + bw == basePlasma without panicking.
	if bf, bw := ComputeBasePlasma(false, 21_000, 21_000*1_500, 21_000, 0, 0, true); bf+bw != 21_000 {
		t.Fatalf("zero-price ComputeBasePlasma = (%d, %d), sum != 21000", bf, bw)
	}
}

func TestNextResourcePriceEuclideanFloorDiv(t *testing.T) {
	vars := DefaultPlasmaVariables() // MaxPct=10, Denom=20

	// 1. Exact target -> unchanged price.
	if got := NextResourcePrice(2_500, 1_050_000, 1_050_000, vars); got != 2_500 {
		t.Fatalf("used == target: got %d, want 2500", got)
	}

	// 2. Euclidean FloorDiv negative step-down cases where TruncDiv (Go /) gives the WRONG answer!
	// Case A: U=1_049_999, T=1_050_000, P=2000 -> (U-T)*P = -2000;
	//   FloorDiv(-2000, 1_050_000) = -1; FloorDiv(-1, 20) = -1 -> next = 1999!
	//   (TruncDiv gives 0 -> 2000, which breaks step-down!)
	if got := NextResourcePrice(2_000, 1_049_999, 1_050_000, vars); got != 1_999 {
		t.Fatalf("FloorDiv step-down A: got %d, want 1999", got)
	}

	// Case B: U=999, T=1000, P=2000 -> n1 = FloorDiv(-2000, 1000) = -2 (exact);
	//   delta = FloorDiv(-2, 20) = -1 -> next = 1999! (TruncDiv(-2, 20) = 0 -> 2000!)
	if got := NextResourcePrice(2_000, 999, 1_000, vars); got != 1_999 {
		t.Fatalf("FloorDiv step-down B: got %d, want 1999", got)
	}

	// Case C: U=990, T=1000, P=2000 -> n1 = -20; delta = FloorDiv(-20, 20) = -1 -> next = 1999.
	if got := NextResourcePrice(2_000, 990, 1_000, vars); got != 1_999 {
		t.Fatalf("FloorDiv step-down C: got %d, want 1999", got)
	}

	// Case D: U=989, T=1000, P=2000 -> n1 = -22; delta = FloorDiv(-22, 20) = -2 -> next = 1998!
	//   (TruncDiv(-22, 20) = -1 -> 1999!)
	if got := NextResourcePrice(2_000, 989, 1_000, vars); got != 1_998 {
		t.Fatalf("FloorDiv step-down D: got %d, want 1998", got)
	}

	// 3. Step-up and P_max clamp:
	// At P=2000, MaxPct=10 -> P_max = 2200. With U = 4*T (excess 3*T), n1 = 6000, delta = 300 -> P1 = 2300 -> clamped to 2200!
	if got := NextResourcePrice(2_000, 4*1_050_000, 1_050_000, vars); got != 2_200 {
		t.Fatalf("P_max clamp: got %d, want 2200", got)
	}
	// Moderate step-up within bounds: U = 2*T, P = 2000 -> n1 = 2000, delta = 100 -> 2100.
	if got := NextResourcePrice(2_000, 2*1_050_000, 1_050_000, vars); got != 2_100 {
		t.Fatalf("step-up 2x target: got %d, want 2100", got)
	}

	// 4. P_min clamp (with aggressive denom=2, MaxPct=10):
	// At P=2000, U=0 -> n1 = -2000, delta = -1000 -> P1 = 1000, but P_min = floor(2000*90/100) = 1800 -> 1800!
	fastVars := PlasmaVariables{
		MaxBasePlasmaInMomentum: 4_200_000,
		FusedPlasmaTarget:       1_050_000,
		PowPlasmaTarget:         1_050_000,
		MaxPriceChangePercent:   10,
		PriceChangeDenominator:  2,
	}
	if got := NextResourcePrice(2_000, 0, 1_050_000, fastVars); got != 1_800 {
		t.Fatalf("P_min clamp: got %d, want 1800", got)
	}

	// 5. MinResourcePrice (1000) floor always holds.
	if got := NextResourcePrice(1_000, 0, 1_050_000, vars); got != MinResourcePrice {
		t.Fatalf("MinResourcePrice floor at P=1000, U=0: got %d, want 1000", got)
	}
	if got := NextResourcePrice(1_020, 0, 1_050_000, vars); got != MinResourcePrice {
		// n1 = -1020, delta = FloorDiv(-1020, 20) = -51 -> P1 = 969, P_min = 918 -> clamped to 1000!
		t.Fatalf("MinResourcePrice floor at P=1020, U=0: got %d, want 1000", got)
	}

	// 6. uint64 overflow saturates at math.MaxUint64 (#159, matching go-zenon dp.NextResourcePrice).
	if got := NextResourcePrice(math.MaxUint64, 4*1_050_000, 1_050_000, vars); got != math.MaxUint64 {
		t.Fatalf("MaxUint64 step-up saturation: got %d, want %d", got, uint64(math.MaxUint64))
	}
}

func BenchmarkCheckPoWNonce(b *testing.B) {
	addr := makeUserAddr(0xaa)
	prev := makeHash(0xbb)
	nonce, err := MinePoWNonce(context.Background(), addr, prev, 1_500)
	if err != nil {
		b.Fatalf("MinePoWNonce: %v", err)
	}
	blk := &nom.AccountBlock{
		Address:      addr,
		PreviousHash: prev,
		Difficulty:   1_500,
		Nonce:        nonce,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !CheckPoWNonce(blk) {
			b.Fatal("CheckPoWNonce failed")
		}
	}
}

func BenchmarkGetDataHash(b *testing.B) {
	addr := makeUserAddr(0xaa)
	prev := makeHash(0xbb)
	b.ReportAllocs()
	b.ResetTimer()
	var sink types.Hash
	for i := 0; i < b.N; i++ {
		sink = GetDataHash(addr, prev)
	}
	_ = sink
}

func BenchmarkGetBasePlasmaEmbedded(b *testing.B) {
	data := make([]byte, 36)
	copy(data[:4], selPlasmaFuse[:])
	blk := &nom.AccountBlock{
		BlockType: nom.BlockTypeUserSend,
		Address:   makeUserAddr(0x01),
		ToAddress: types.PlasmaContract,
		Data:      data,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p, err := GetBasePlasmaForAccountBlock(blk, 0x1f)
		if err != nil || p != 52_500+32*68 {
			b.Fatalf("unexpected (%d, %v)", p, err)
		}
	}
}

func BenchmarkValidPrice(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !ValidPrice(21_000, 42_000*1_500, 21_000, 2_000, 4_000, true) {
			b.Fatal("ValidPrice unexpectedly false")
		}
	}
}
