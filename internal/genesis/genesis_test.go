package genesis

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func testUserAddr(tag byte) types.Address {
	var a types.Address
	a[0] = types.UserAddrByte
	for i := 1; i < len(a); i++ {
		a[i] = tag
	}
	return a
}

func testHash(tag byte) types.Hash {
	var h types.Hash
	for i := range h {
		h[i] = tag + byte(i)
	}
	return h
}

func makeValidConfig(withSporks bool) *GenesisConfig {
	p1Prod := testUserAddr(0x11)
	p1Reward := testUserAddr(0x12)
	p1Stake := testUserAddr(0x13)
	p2Prod := testUserAddr(0x21)
	p2Reward := testUserAddr(0x22)
	p2Stake := testUserAddr(0x23)

	alice := testUserAddr(0xA1)
	bob := testUserAddr(0xB2)

	// 2 pillars * 15,000 ZNN = 30,000 ZNN; alice = 5,000 ZNN -> total ZNN = 35,000 ZNN.
	pillarZnn := common.FromUint64(2 * PillarStakeAmount)
	aliceZnn := common.FromUint64(5_000 * 100_000_000)
	totalZnn, _ := pillarZnn.Add(aliceZnn)

	// 3 fusions: 10 QSR + 20 QSR (both to alice = 30 QSR) + 15 QSR (to bob) = 45 QSR;
	// bob balance = 5 QSR -> total QSR = 50 QSR.
	f1Amt := common.FromUint64(10 * pow.CostPerFusionUnit)
	f2Amt := common.FromUint64(20 * pow.CostPerFusionUnit)
	f3Amt := common.FromUint64(15 * pow.CostPerFusionUnit)
	plasmaQsr := common.FromUint64(45 * pow.CostPerFusionUnit)
	bobQsr := common.FromUint64(5 * pow.CostPerFusionUnit)
	totalQsr, _ := plasmaQsr.Add(bobQsr)

	sporkAddr := types.DefaultSporkAddress
	cfg := &GenesisConfig{
		ChainIdentifier:     1,
		ExtraData:           "zenon-genesis",
		GenesisTimestampSec: 1637755200,
		SporkAddress:        &sporkAddr,
		PillarConfig: &PillarGenesisConfig{
			Pillars: []*PillarGenesisInfo{
				{
					Name:                         "PillarOne",
					BlockProducingAddress:        p1Prod,
					RewardWithdrawAddress:        p1Reward,
					StakeAddress:                 p1Stake,
					Amount:                       common.FromUint64(PillarStakeAmount),
					RegistrationTime:             1637755200,
					RevokeTime:                   0,
					GiveBlockRewardPercentage:    0,
					GiveDelegateRewardPercentage: 100,
					PillarType:                   1,
				},
				{
					Name:                         "PillarTwo",
					BlockProducingAddress:        p2Prod,
					RewardWithdrawAddress:        p2Reward,
					StakeAddress:                 p2Stake,
					Amount:                       common.FromUint64(PillarStakeAmount),
					RegistrationTime:             1637755200,
					RevokeTime:                   0,
					GiveBlockRewardPercentage:    10,
					GiveDelegateRewardPercentage: 90,
					PillarType:                   2,
				},
			},
			Delegations: []*DelegationGenesisInfo{
				{Name: "PillarOne", Backer: alice},
			},
			LegacyPillars: []*LegacyPillarGenesisInfo{
				{KeyIdHash: testHash(0x31), PillarCount: 2},
			},
		},
		TokenConfig: &TokenGenesisConfig{
			Tokens: []*TokenGenesisInfo{
				{
					Owner:         types.TokenContract,
					TokenName:     "ZNN",
					TokenSymbol:   "ZNN",
					TokenDomain:   "zenon.network",
					TotalSupply:   totalZnn,
					MaxSupply:     totalZnn,
					Decimals:      8,
					IsMintable:    true,
					IsBurnable:    true,
					IsUtility:     true,
					TokenStandard: types.ZnnTokenStandard,
				},
				{
					Owner:         types.TokenContract,
					TokenName:     "QSR",
					TokenSymbol:   "QSR",
					TokenDomain:   "zenon.network",
					TotalSupply:   totalQsr,
					MaxSupply:     totalQsr,
					Decimals:      8,
					IsMintable:    true,
					IsBurnable:    true,
					IsUtility:     true,
					TokenStandard: types.QsrTokenStandard,
				},
			},
		},
		PlasmaConfig: &PlasmaGenesisConfig{
			Fusions: []*FusionGenesisInfo{
				{Owner: alice, Id: testHash(0x41), Amount: f1Amt, ExpirationHeight: 3600, Beneficiary: alice},
				{Owner: bob, Id: testHash(0x42), Amount: f2Amt, ExpirationHeight: 3600, Beneficiary: alice},
				{Owner: bob, Id: testHash(0x43), Amount: f3Amt, ExpirationHeight: 3600, Beneficiary: bob},
			},
		},
		SwapConfig: &SwapGenesisConfig{
			Entries: []*SwapGenesisEntry{
				{KeyIdHash: testHash(0x51), Znn: common.FromUint64(100_000_000), Qsr: common.FromUint64(200_000_000)},
				{KeyIdHash: testHash(0x52), Znn: common.FromUint64(300_000_000), Qsr: common.ZeroUint256()},
			},
		},
		GenesisBlocks: []*GenesisBlockConfig{
			{
				Address:     types.PillarContract,
				BalanceList: map[types.ZenonTokenStandard]common.Uint256{types.ZnnTokenStandard: pillarZnn},
			},
			{
				Address:     types.PlasmaContract,
				BalanceList: map[types.ZenonTokenStandard]common.Uint256{types.QsrTokenStandard: plasmaQsr},
			},
			{
				Address: types.SwapContract,
				BalanceList: map[types.ZenonTokenStandard]common.Uint256{
					types.ZnnTokenStandard: common.ZeroUint256(),
					types.QsrTokenStandard: common.ZeroUint256(),
				},
			},
			{
				Address:     alice,
				BalanceList: map[types.ZenonTokenStandard]common.Uint256{types.ZnnTokenStandard: aliceZnn},
			},
			{
				Address:     bob,
				BalanceList: map[types.ZenonTokenStandard]common.Uint256{types.QsrTokenStandard: bobQsr},
			},
		},
	}

	if withSporks {
		cfg.SporkConfig = &SporkGenesisConfig{
			Sporks: []*SporkGenesisInfo{
				{
					Id:                types.DynamicPlasmaSpork,
					Name:              "DynamicPlasma",
					Description:       "Dynamic Plasma pricing",
					Activated:         true,
					EnforcementHeight: 1,
				},
			},
		}
	}
	return cfg
}

func TestCheckGenesisConservationAndValidation(t *testing.T) {
	if err := CheckGenesis(makeValidConfig(false)); err != nil {
		t.Fatalf("valid config (no sporks) failed CheckGenesis: %v", err)
	}
	if err := CheckGenesis(makeValidConfig(true)); err != nil {
		t.Fatalf("valid config (with sporks) failed CheckGenesis: %v", err)
	}
	if err := CheckGenesis(nil); !errors.Is(err, ErrNilGenesisConfig) {
		t.Fatalf("nil config err = %v, want ErrNilGenesisConfig", err)
	}

	// P2-04: canonical CheckGenesis permits ChainIdentifier==0, negative timestamps,
	// duplicate/zero fusion IDs, duplicate pillar names, percentages > 100, and
	// delegations referencing unknown pillars.
	allowedCases := []struct {
		name   string
		mutate func(c *GenesisConfig)
	}{
		{name: "zero chain id", mutate: func(c *GenesisConfig) { c.ChainIdentifier = 0 }},
		{name: "negative timestamp", mutate: func(c *GenesisConfig) { c.GenesisTimestampSec = -1 }},
		{name: "duplicate fusion ID", mutate: func(c *GenesisConfig) { c.PlasmaConfig.Fusions[1].Id = c.PlasmaConfig.Fusions[0].Id }},
		{name: "duplicate pillar name", mutate: func(c *GenesisConfig) { c.PillarConfig.Pillars[1].Name = c.PillarConfig.Pillars[0].Name }},
		{name: "pillar reward percentage > 100", mutate: func(c *GenesisConfig) { c.PillarConfig.Pillars[0].GiveBlockRewardPercentage = 101 }},
		{name: "delegation unknown pillar", mutate: func(c *GenesisConfig) { c.PillarConfig.Delegations[0].Name = "GhostPillar" }},
	}
	for _, tc := range allowedCases {
		cfg := makeValidConfig(true)
		tc.mutate(cfg)
		if err := CheckGenesis(cfg); err != nil {
			t.Fatalf("CheckGenesis(%s) unexpectedly failed: %v", tc.name, err)
		}
	}

	cases := []struct {
		name    string
		mutate  func(c *GenesisConfig)
		wantErr error
	}{
		{
			name:    "missing spork address",
			mutate:  func(c *GenesisConfig) { c.SporkAddress = nil },
			wantErr: ErrMissingSporkAddress,
		},
		{
			name:    "missing swap config",
			mutate:  func(c *GenesisConfig) { c.SwapConfig = nil },
			wantErr: ErrMissingSwapConfig,
		},
		{
			name:    "fusion below 10 QSR",
			mutate:  func(c *GenesisConfig) { c.PlasmaConfig.Fusions[0].Amount = common.FromUint64(pow.FuseMinAmount - 1) },
			wantErr: ErrInvalidFusionAmount,
		},
		{
			name:    "fusion not multiple of 1 QSR",
			mutate:  func(c *GenesisConfig) { c.PlasmaConfig.Fusions[0].Amount = common.FromUint64(pow.FuseMinAmount + 1) },
			wantErr: ErrInvalidFusionAmount,
		},
		{
			name:    "zero fusion beneficiary",
			mutate:  func(c *GenesisConfig) { c.PlasmaConfig.Fusions[0].Beneficiary = types.ZeroAddress },
			wantErr: ErrInvalidFusion,
		},
		{
			name: "mismatched PlasmaContract QSR sum",
			mutate: func(c *GenesisConfig) {
				c.GenesisBlocks[1].BalanceList[types.QsrTokenStandard] = common.FromUint64(10 * pow.CostPerFusionUnit)
			},
			wantErr: ErrPlasmaBalanceMismatch,
		},
		{
			name:    "pillar stake != 15000 ZNN",
			mutate:  func(c *GenesisConfig) { c.PillarConfig.Pillars[0].Amount = common.FromUint64(PillarStakeAmount - 1) },
			wantErr: ErrInvalidPillarAmount,
		},
		{
			name: "duplicate pillar producer",
			mutate: func(c *GenesisConfig) {
				c.PillarConfig.Pillars[1].BlockProducingAddress = c.PillarConfig.Pillars[0].BlockProducingAddress
			},
			wantErr: ErrDuplicatePillarProducer,
		},
		{
			name: "duplicate delegation backer",
			mutate: func(c *GenesisConfig) {
				c.PillarConfig.Delegations = append(c.PillarConfig.Delegations, &DelegationGenesisInfo{
					Name:   "PillarTwo",
					Backer: c.PillarConfig.Delegations[0].Backer,
				})
			},
			wantErr: ErrDuplicateDelegation,
		},
		{
			name:    "legacy pillar zero count",
			mutate:  func(c *GenesisConfig) { c.PillarConfig.LegacyPillars[0].PillarCount = 0 },
			wantErr: ErrInvalidLegacyPillar,
		},
		{
			name: "mismatched PillarContract ZNN sum",
			mutate: func(c *GenesisConfig) {
				c.GenesisBlocks[0].BalanceList[types.ZnnTokenStandard] = common.FromUint64(PillarStakeAmount)
			},
			wantErr: ErrPillarBalanceMismatch,
		},
		{
			name: "non-zero SwapContract ZNN balance",
			mutate: func(c *GenesisConfig) {
				c.GenesisBlocks[2].BalanceList[types.ZnnTokenStandard] = common.FromUint64(1)
			},
			wantErr: ErrSwapBalanceNonZero,
		},
		{
			name: "non-zero SwapContract QSR balance",
			mutate: func(c *GenesisConfig) {
				c.GenesisBlocks[2].BalanceList[types.QsrTokenStandard] = common.FromUint64(1)
			},
			wantErr: ErrSwapBalanceNonZero,
		},
		{
			name:    "duplicate swap keyIdHash",
			mutate:  func(c *GenesisConfig) { c.SwapConfig.Entries[1].KeyIdHash = c.SwapConfig.Entries[0].KeyIdHash },
			wantErr: ErrDuplicateSwapEntry,
		},
		{
			name: "duplicate spork id",
			mutate: func(c *GenesisConfig) {
				c.SporkConfig.Sporks = append(c.SporkConfig.Sporks, &SporkGenesisInfo{
					Id: c.SporkConfig.Sporks[0].Id,
				})
			},
			wantErr: ErrDuplicateSporkID,
		},
		{
			name: "token totalSupply exceeds maxSupply",
			mutate: func(c *GenesisConfig) {
				c.TokenConfig.Tokens[0].MaxSupply = common.FromUint64(1)
			},
			wantErr: ErrTokenSupplyExceedsMax,
		},
		{
			name: "token totalSupply mismatch",
			mutate: func(c *GenesisConfig) {
				c.TokenConfig.Tokens[0].TotalSupply, _ = c.TokenConfig.Tokens[0].TotalSupply.Add(common.OneUint256())
				c.TokenConfig.Tokens[0].MaxSupply = c.TokenConfig.Tokens[0].TotalSupply
			},
			wantErr: ErrTokenSupplyMismatch,
		},
		{
			name: "duplicate token standard",
			mutate: func(c *GenesisConfig) {
				c.TokenConfig.Tokens = append(c.TokenConfig.Tokens, &TokenGenesisInfo{
					TokenStandard: types.ZnnTokenStandard,
					TotalSupply:   c.TokenConfig.Tokens[0].TotalSupply,
					MaxSupply:     c.TokenConfig.Tokens[0].MaxSupply,
				})
			},
			wantErr: ErrDuplicateTokenStandard,
		},
		{
			name: "undeclared ZTS in genesis block",
			mutate: func(c *GenesisConfig) {
				customZTS := types.NewZenonTokenStandard([]byte("undeclared"))
				c.GenesisBlocks[3].BalanceList[customZTS] = common.FromUint64(42)
			},
			wantErr: ErrUndeclaredTokenStandard,
		},
		{
			name: "duplicate genesis block address",
			mutate: func(c *GenesisConfig) {
				c.GenesisBlocks = append(c.GenesisBlocks, &GenesisBlockConfig{
					Address:     c.GenesisBlocks[3].Address,
					BalanceList: map[types.ZenonTokenStandard]common.Uint256{},
				})
			},
			wantErr: ErrDuplicateGenesisAddress,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := makeValidConfig(true)
			tc.mutate(cfg)
			err := CheckGenesis(cfg)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("CheckGenesis() err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestBuildGenesisSporkNilVsNonNilAndExactStorageLayout(t *testing.T) {
	// SporkConfig == nil omits SporkContract genesis block (4 core contracts + 2 users = 6 blocks).
	cfgNoSpork := makeValidConfig(false)
	resNoSpork, err := BuildGenesis(cfgNoSpork)
	if err != nil {
		t.Fatalf("BuildGenesis(no sporks): %v", err)
	}
	if got := len(resNoSpork.Detailed.AccountBlocks); got != 6 {
		t.Fatalf("no-spork block count = %d, want 6", got)
	}
	if _, hasSpork := resNoSpork.AccountPatches[types.SporkContract]; hasSpork {
		t.Fatal("SporkContract block must be omitted when SporkConfig == nil")
	}

	// SporkConfig != nil includes SporkContract genesis block (5 contracts + 2 users = 7 blocks).
	cfgWithSpork := makeValidConfig(true)
	res, err := BuildGenesis(cfgWithSpork)
	if err != nil {
		t.Fatalf("BuildGenesis(with sporks): %v", err)
	}
	if got := len(res.Detailed.AccountBlocks); got != 7 {
		t.Fatalf("with-spork block count = %d, want 7", got)
	}
	if _, hasSpork := res.AccountPatches[types.SporkContract]; !hasSpork {
		t.Fatal("SporkContract block missing when SporkConfig != nil")
	}
	if resNoSpork.GenesisHash == res.GenesisHash {
		t.Fatal("adding SporkConfig must change height-1 GenesisHash")
	}

	m := res.Detailed.Momentum
	if m.Version != 1 || m.Height != 1 || m.PreviousHash != types.ZeroHash || m.ChainIdentifier != 1 {
		t.Fatalf("unexpected momentum header: %+v", m)
	}
	if m.Hash != m.ComputeHash() || m.Hash != res.GenesisHash {
		t.Fatal("Momentum.Hash != Momentum.ComputeHash() or GenesisHash")
	}

	// Verify Momentum.Content is strictly ascending by 60-byte AccountHeader.Bytes() and aligned 1:1.
	if len(m.Content) != len(res.Detailed.AccountBlocks) {
		t.Fatalf("len(Content)=%d != len(AccountBlocks)=%d", len(m.Content), len(res.Detailed.AccountBlocks))
	}
	for i, blk := range res.Detailed.AccountBlocks {
		if blk.BlockType != nom.BlockTypeGenesisReceive || blk.Height != 1 || blk.PreviousHash != types.ZeroHash {
			t.Fatalf("block[%d] invalid genesis fields", i)
		}
		if blk.Hash != blk.ComputeHash() {
			t.Fatalf("block[%d] Hash != ComputeHash()", i)
		}
		if m.Content[i] != blk.Header() {
			t.Fatalf("Content[%d] != AccountBlocks[%d].Header()", i, i)
		}
		if i > 0 && m.Content[i-1].Cmp(m.Content[i]) >= 0 {
			t.Fatalf("Content not strictly sorted at index %d", i)
		}

		// Verify AccountBlock.ChangesHash excludes its own 3 SetFrontier keys ([0x00], [0x01]||hash, [0x02]||1).
		acctPatch := res.AccountPatches[blk.Address]
		var hKey [1 + types.HashSize]byte
		hKey[0] = storeHeightByHashPrefix
		copy(hKey[1:], blk.Hash[:])
		var eKey [9]byte
		eKey[0] = storeEntryByHeightPrefix
		binary.BigEndian.PutUint64(eKey[1:9], 1)
		preFrontier := acctPatch.ExcludeKeys([]byte{storeFrontierKeyByte}, hKey[:], eKey[:])
		if preFrontier.PatchHash() != blk.ChangesHash {
			t.Fatalf("block %s ChangesHash mismatch excluding SetFrontier", blk.Address)
		}
	}

	// Verify Momentum.ChangesHash excludes Momentum's own 3 SetFrontier keys.
	var mHashKey [1 + types.HashSize]byte
	mHashKey[0] = storeHeightByHashPrefix
	copy(mHashKey[1:], m.Hash[:])
	var mEntryKey [9]byte
	mEntryKey[0] = storeEntryByHeightPrefix
	binary.BigEndian.PutUint64(mEntryKey[1:9], 1)
	momPreFrontier := res.MomentumPatch.ExcludeKeys([]byte{storeFrontierKeyByte}, mHashKey[:], mEntryKey[:])
	if momPreFrontier.PatchHash() != m.ChangesHash {
		t.Fatal("Momentum.ChangesHash mismatch excluding own SetFrontier")
	}

	// Commit res.MomentumPatch directly into a real VersionedStore and verify exact storage layout!
	eng := storage.NewMemEngine()
	defer func() { _ = eng.Close() }()
	store, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.Add(1, m.Hash, res.MomentumPatch); err != nil {
		t.Fatalf("VersionedStore.Add(height=1): %v", err)
	}
	view := store.AcquireView()
	defer view.Release()

	// Check Momentum [0x00], [0x01]||m.Hash, [0x02]||be_u64(1).
	rawHH, ok, err := view.GetBytes([]byte{storeFrontierKeyByte})
	if err != nil || !ok {
		t.Fatalf("missing momentum [0x00]: ok=%v err=%v", ok, err)
	}
	gotHH, err := nom.DeserializeHashHeightProto(rawHH)
	if err != nil || gotHH != m.Identifier() {
		t.Fatalf("momentum [0x00] = (%+v, %v), want %+v", gotHH, err, m.Identifier())
	}
	rawMom, ok, err := view.GetBytes(mEntryKey[:])
	if err != nil || !ok {
		t.Fatalf("missing momentum [0x02]||1: ok=%v err=%v", ok, err)
	}
	gotMom, err := nom.DeserializeMomentumProto(rawMom)
	if err != nil || gotMom.Hash != m.Hash || gotMom.ChangesHash != m.ChangesHash {
		t.Fatalf("momentum [0x02]||1 round-trip mismatch: err=%v", err)
	}

	// Check SwapContract bare 32B storage key [0x03]||SwapContract||[0x04]||keyIdHash[32] (54 bytes!)
	// AND zero-padded 32B ZNN balance at [0x08]||SwapContract.
	swapKey := make([]byte, 0, 1+types.AddressSize+1+types.HashSize)
	swapKey = append(swapKey, momAccountPrefix)
	swapKey = append(swapKey, types.SwapContract[:]...)
	swapKey = append(swapKey, acctStoragePrefix)
	swapKey = append(swapKey, cfgWithSpork.SwapConfig.Entries[0].KeyIdHash[:]...)
	rawSwap, ok, err := view.GetBytes(swapKey)
	if err != nil || !ok || len(rawSwap) != 64 {
		t.Fatalf("SwapContract bare 32B entry: ok=%v len=%d err=%v", ok, len(rawSwap), err)
	}
	gABI, err := getGenesisABI()
	if err != nil {
		t.Fatalf("getGenesisABI: %v", err)
	}
	var swapVals struct {
		Znn common.Uint256
		Qsr common.Uint256
	}
	if err := gABI.UnpackVariable(&swapVals, "swapEntry", rawSwap); err != nil {
		t.Fatalf("UnpackVariable(swapEntry): %v", err)
	}
	if swapVals.Znn.Cmp(common.FromUint64(100_000_000)) != 0 || swapVals.Qsr.Cmp(common.FromUint64(200_000_000)) != 0 {
		t.Fatalf("swapEntry decoded = %+v, want (100000000, 200000000)", swapVals)
	}

	// SwapContract explicitly had ZNN: 0 in BalanceList -> [0x08]||SwapContract must be 32 zero bytes!
	var kSwapZnn [1 + types.AddressSize]byte
	kSwapZnn[0] = momZnnBalancePrefix
	copy(kSwapZnn[1:], types.SwapContract[:])
	rawSwapZnn, ok, err := view.GetBytes(kSwapZnn[:])
	if err != nil || !ok || !bytes.Equal(rawSwapZnn, make([]byte, 32)) {
		t.Fatalf("[0x08]||SwapContract = (%x, %v, %v), want 32 zero bytes", rawSwapZnn, ok, err)
	}

	// Bob had ONLY QSR in BalanceList -> [0x08]||bob must still be unconditionally
	// written as 32 zero bytes (matching go-zenon ledger_store.go setZnnBalance).
	bob := testUserAddr(0xB2)
	var kBobZnn [1 + types.AddressSize]byte
	kBobZnn[0] = momZnnBalancePrefix
	copy(kBobZnn[1:], bob[:])
	if rawBobZnn, ok, err := view.GetBytes(kBobZnn[:]); err != nil || !ok || !bytes.Equal(rawBobZnn, make([]byte, 32)) {
		t.Fatalf("[0x08]||bob = (%x, %v, %v), want 32 zero bytes", rawBobZnn, ok, err)
	}

	// PlasmaContract [0x04, 0x02]||alice must equal sum of f1 + f2 = 30 QSR!
	alice := testUserAddr(0xA1)
	kFusedAlice := make([]byte, 0, 1+types.AddressSize+2+types.AddressSize)
	kFusedAlice = append(kFusedAlice, momAccountPrefix)
	kFusedAlice = append(kFusedAlice, types.PlasmaContract[:]...)
	kFusedAlice = append(kFusedAlice, acctStoragePrefix, plasmaFusedAmountPrefix)
	kFusedAlice = append(kFusedAlice, alice[:]...)
	rawFused, ok, err := view.GetBytes(kFusedAlice)
	if err != nil || !ok {
		t.Fatalf("missing PlasmaContract fusedAmount for alice: ok=%v err=%v", ok, err)
	}
	var fusedAmt common.Uint256
	if err := gABI.UnpackVariable(&fusedAmt, "fusedAmount", rawFused); err != nil {
		t.Fatalf("UnpackVariable(fusedAmount): %v", err)
	}
	if fusedAmt.Cmp(common.FromUint64(30*pow.CostPerFusionUnit)) != 0 {
		t.Fatalf("alice fusedAmount = %s, want 30 QSR", fusedAmt)
	}

	// PillarContract [0x04, 0x01]||SHA3_256("PillarOne") must exist and unpack cleanly.
	p1NameHash := crypto.SHA3256([]byte("PillarOne"))
	kP1 := make([]byte, 0, 1+types.AddressSize+2+types.HashSize)
	kP1 = append(kP1, momAccountPrefix)
	kP1 = append(kP1, types.PillarContract[:]...)
	kP1 = append(kP1, acctStoragePrefix, pillarInfoPrefix)
	kP1 = append(kP1, p1NameHash[:]...)
	if rawP1, ok, err := view.GetBytes(kP1); err != nil || !ok || len(rawP1) == 0 {
		t.Fatalf("missing PillarOne pillarInfo: ok=%v err=%v", ok, err)
	}

	// Check [0x05]||blockHash -> be_u64(1) and [0x09]||blockHash -> AccountHeaderProto.
	firstBlk := res.Detailed.AccountBlocks[0]
	var kConf [1 + types.HashSize]byte
	kConf[0] = momBlockConfHeightPrefix
	copy(kConf[1:], firstBlk.Hash[:])
	rawConf, ok, err := view.GetBytes(kConf[:])
	if err != nil || !ok || len(rawConf) != 8 || binary.BigEndian.Uint64(rawConf) != 1 {
		t.Fatalf("[0x05]||blockHash = (%x, %v, %v), want be_u64(1)", rawConf, ok, err)
	}

	var kHdr [1 + types.HashSize]byte
	kHdr[0] = momAccountHeaderByHashPrefix
	copy(kHdr[1:], firstBlk.Hash[:])
	rawHdr, ok, err := view.GetBytes(kHdr[:])
	if err != nil || !ok {
		t.Fatalf("missing [0x09]||blockHash: ok=%v err=%v", ok, err)
	}
	gotHdr, err := nom.DeserializeAccountHeaderProto(rawHdr)
	if err != nil || gotHdr != firstBlk.Header() {
		t.Fatalf("[0x09]||blockHash = (%+v, %v), want %+v", gotHdr, err, firstBlk.Header())
	}
}

func TestBuildGenesisDeterministicUnderShuffledJSONAndParsingGuards(t *testing.T) {
	znn := types.ZnnTokenStandard.String()
	qsr := types.QsrTokenStandard.String()
	pillarAddr := types.PillarContract.String()
	plasmaAddr := types.PlasmaContract.String()
	tokAddr := types.TokenContract.String()
	alice := testUserAddr(0xA1).String()
	bob := testUserAddr(0xB2).String()
	prod1 := testUserAddr(0x11).String()
	prod2 := testUserAddr(0x21).String()
	h1 := testHash(0x51).String()
	h2 := testHash(0x52).String()
	f1 := testHash(0x41).String()
	f2 := testHash(0x42).String()

	// JSON A: PascalCase, array GenesisBlocks, array SwapConfig.Entries, forward order, string amounts.
	jsonA := `{
		"ChainIdentifier": 77,
		"ExtraData": "determinism",
		"GenesisTimestampSec": 1700000100,
		"SporkAddress": "` + types.DefaultSporkAddress.String() + `",
		"PillarConfig": {
			"Pillars": [
				{"Name":"Alpha","BlockProducingAddress":"` + prod1 + `","RewardWithdrawAddress":"` + alice + `","StakeAddress":"` + alice + `","Amount":"1500000000000","RegistrationTime":1700000100,"RevokeTime":0,"GiveBlockRewardPercentage":0,"GiveDelegateRewardPercentage":100,"PillarType":1},
				{"Name":"Beta","BlockProducingAddress":"` + prod2 + `","RewardWithdrawAddress":"` + bob + `","StakeAddress":"` + bob + `","Amount":"1500000000000","RegistrationTime":1700000100,"RevokeTime":0,"GiveBlockRewardPercentage":5,"GiveDelegateRewardPercentage":95,"PillarType":2}
			],
			"Delegations": [{"Name":"Alpha","Backer":"` + alice + `"}, {"Name":"Beta","Backer":"` + bob + `"}]
		},
		"TokenConfig": {
			"Tokens": [
				{"Owner":"` + tokAddr + `","TokenName":"ZNN","TokenSymbol":"ZNN","TokenDomain":"zenon.network","TotalSupply":"3000000000000","MaxSupply":"3000000000000","Decimals":8,"IsMintable":true,"IsBurnable":true,"IsUtility":true,"TokenStandard":"` + znn + `"},
				{"Owner":"` + tokAddr + `","TokenName":"QSR","TokenSymbol":"QSR","TokenDomain":"zenon.network","TotalSupply":"3000000000","MaxSupply":"3000000000","Decimals":8,"IsMintable":true,"IsBurnable":true,"IsUtility":true,"TokenStandard":"` + qsr + `"}
			]
		},
		"PlasmaConfig": {
			"Fusions": [
				{"Owner":"` + alice + `","Id":"` + f1 + `","Amount":"1000000000","ExpirationHeight":3600,"Beneficiary":"` + alice + `"},
				{"Owner":"` + bob + `","Id":"` + f2 + `","Amount":"2000000000","ExpirationHeight":3600,"Beneficiary":"` + alice + `"}
			]
		},
		"SwapConfig": {
			"Entries": [
				{"KeyIdHash":"` + h1 + `","Znn":"100","Qsr":"200"},
				{"KeyIdHash":"` + h2 + `","Znn":"300","Qsr":"400"}
			]
		},
		"GenesisBlocks": [
			{"Address":"` + pillarAddr + `","BalanceList":{"` + znn + `":"3000000000000"}},
			{"Address":"` + plasmaAddr + `","BalanceList":{"` + qsr + `":"3000000000"}}
		]
	}`

	// JSON B: camelCase, {"Blocks":[...]} wrapper, canonical withdrawHeight/beneficiaryAddress, map SwapConfig.Entries, reversed order, bare integer amounts.
	jsonB := `{
		"chainIdentifier": 77,
		"extraData": "determinism",
		"genesisTimestampSec": 1700000100,
		"sporkAddress": "` + types.DefaultSporkAddress.String() + `",
		"pillarConfig": {
			"pillars": [
				{"name":"Beta","blockProducingAddress":"` + prod2 + `","rewardWithdrawAddress":"` + bob + `","stakeAddress":"` + bob + `","amount":1500000000000,"registrationTime":1700000100,"revokeTime":0,"giveBlockRewardPercentage":5,"giveDelegateRewardPercentage":95,"pillarType":2},
				{"name":"Alpha","blockProducingAddress":"` + prod1 + `","rewardWithdrawAddress":"` + alice + `","stakeAddress":"` + alice + `","amount":1500000000000,"registrationTime":1700000100,"revokeTime":0,"giveBlockRewardPercentage":0,"giveDelegateRewardPercentage":100,"pillarType":1}
			],
			"delegations": [{"name":"Beta","backer":"` + bob + `"}, {"name":"Alpha","backer":"` + alice + `"}]
		},
		"tokenConfig": {
			"tokens": [
				{"owner":"` + tokAddr + `","tokenName":"QSR","tokenSymbol":"QSR","tokenDomain":"zenon.network","totalSupply":3000000000,"maxSupply":3000000000,"decimals":8,"isMintable":true,"isBurnable":true,"isUtility":true,"tokenStandard":"` + qsr + `"},
				{"owner":"` + tokAddr + `","tokenName":"ZNN","tokenSymbol":"ZNN","tokenDomain":"zenon.network","totalSupply":3000000000000,"maxSupply":3000000000000,"decimals":8,"isMintable":true,"isBurnable":true,"isUtility":true,"tokenStandard":"` + znn + `"}
			]
		},
		"plasmaConfig": {
			"fusions": [
				{"owner":"` + bob + `","id":"` + f2 + `","amount":2000000000,"withdrawHeight":3600,"beneficiaryAddress":"` + alice + `"},
				{"owner":"` + alice + `","id":"` + f1 + `","amount":1000000000,"withdrawHeight":3600,"beneficiaryAddress":"` + alice + `"}
			]
		},
		"swapConfig": {
			"entries": {
				"` + h2 + `": {"znn": 300, "qsr": 400},
				"` + h1 + `": {"znn": 100, "qsr": 200}
			}
		},
		"genesisBlocks": {
			"blocks": [
				{"address":"` + plasmaAddr + `","balanceList":{"` + qsr + `":3000000000}},
				{"address":"` + pillarAddr + `","balanceList":{"` + znn + `":3000000000000}}
			]
		}
	}`

	cfgA, err := ParseGenesisJSON([]byte(jsonA))
	if err != nil {
		t.Fatalf("ParseGenesisJSON(A): %v", err)
	}
	cfgB, err := ParseGenesisJSON([]byte(jsonB))
	if err != nil {
		t.Fatalf("ParseGenesisJSON(B): %v", err)
	}
	resA, err := BuildGenesis(cfgA)
	if err != nil {
		t.Fatalf("BuildGenesis(A): %v", err)
	}
	resB, err := BuildGenesis(cfgB)
	if err != nil {
		t.Fatalf("BuildGenesis(B): %v", err)
	}

	if resA.GenesisHash != resB.GenesisHash {
		t.Fatalf("shuffled JSON produced different GenesisHash: %s vs %s", resA.GenesisHash, resB.GenesisHash)
	}
	if resA.Detailed.Momentum.ChangesHash != resB.Detailed.Momentum.ChangesHash {
		t.Fatal("shuffled JSON produced different Momentum.ChangesHash")
	}
	if !bytes.Equal(resA.MomentumPatch.Dump(), resB.MomentumPatch.Dump()) {
		t.Fatal("shuffled JSON produced different MomentumPatch.Dump()")
	}

	// Reject > 77-digit amounts (DoS guard), negative amounts, trailing garbage, and deep nesting.
	tooManyDigits := strings.Repeat("9", 78)
	badJSONs := []string{
		`{"ChainIdentifier":1,"GenesisBlocks":[{"Address":"` + alice + `","BalanceList":{"` + znn + `":"` + tooManyDigits + `"}}]}`,
		`{"ChainIdentifier":1,"GenesisBlocks":[{"Address":"` + alice + `","BalanceList":{"` + znn + `":"-1"}}]}`,
		`{"ChainIdentifier":1} {"extra":true}`,
		strings.Repeat(`{"a":`, 70) + `1` + strings.Repeat(`}`, 70),
	}
	for i, bad := range badJSONs {
		if _, err := ParseGenesisJSON([]byte(bad)); err == nil {
			t.Errorf("badJSONs[%d] unexpectedly succeeded", i)
		}
	}
}

func TestBindGenesisSporkAddressIdempotentAndMismatch(t *testing.T) {
	eng := storage.NewMemEngine()
	defer func() { _ = eng.Close() }()
	store, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := BindGenesisSporkAddress(nil, types.DefaultSporkAddress); !errors.Is(err, ErrNilVersionedStore) {
		t.Fatalf("BindGenesisSporkAddress(nil) err = %v, want ErrNilVersionedStore", err)
	}

	// EffectiveSporkAddress defaults to DefaultSporkAddress when unset.
	cfg := makeValidConfig(false)
	if got := EffectiveSporkAddress(cfg); got != types.DefaultSporkAddress {
		t.Fatalf("EffectiveSporkAddress(nil) = %s, want %s", got, types.DefaultSporkAddress)
	}
	customSpork := testUserAddr(0x99)
	cfg.SporkAddress = &customSpork
	if got := EffectiveSporkAddress(cfg); got != customSpork {
		t.Fatalf("EffectiveSporkAddress(custom) = %s, want %s", got, customSpork)
	}

	// First bind writes metadata key "genesis-spork-address" -> 20B address.
	if err := BindGenesisSporkAddress(store, customSpork); err != nil {
		t.Fatalf("first BindGenesisSporkAddress: %v", err)
	}
	raw, err := store.GetMetadata([]byte(GenesisSporkAddressMetaKey))
	if err != nil || !bytes.Equal(raw, customSpork[:]) {
		t.Fatalf("stored metadata = (%x, %v), want %x", raw, err, customSpork[:])
	}

	// Re-binding same address is idempotent.
	if err := BindGenesisSporkAddress(store, customSpork); err != nil {
		t.Fatalf("idempotent BindGenesisSporkAddress: %v", err)
	}

	// Re-binding a different address fails closed with ErrSporkAddressMismatch.
	other := testUserAddr(0x88)
	if err := BindGenesisSporkAddress(store, other); !errors.Is(err, ErrSporkAddressMismatch) {
		t.Fatalf("mismatch BindGenesisSporkAddress err = %v, want ErrSporkAddressMismatch", err)
	}
}

func TestMarshalGenesisJSONRoundTripAndAlphanetCompatibility(t *testing.T) {
	// 1. Lossless round-trip: MarshalGenesisJSON -> ParseGenesisJSON -> BuildGenesis!
	orig := makeValidConfig(true)
	customSpork := testUserAddr(0x77)
	orig.SporkAddress = &customSpork

	rawJSON, err := MarshalGenesisJSON(orig)
	if err != nil {
		t.Fatalf("MarshalGenesisJSON: %v", err)
	}
	parsed, err := ParseGenesisJSON(rawJSON)
	if err != nil {
		t.Fatalf("ParseGenesisJSON(MarshalGenesisJSON): %v", err)
	}
	if EffectiveSporkAddress(parsed) != customSpork {
		t.Fatalf("round-trip SporkAddress = %s, want %s", EffectiveSporkAddress(parsed), customSpork)
	}
	resOrig, err := BuildGenesis(orig)
	if err != nil {
		t.Fatalf("BuildGenesis(orig): %v", err)
	}
	resParsed, err := BuildGenesis(parsed)
	if err != nil {
		t.Fatalf("BuildGenesis(parsed): %v", err)
	}
	if resOrig.GenesisHash != resParsed.GenesisHash ||
		!bytes.Equal(resOrig.MomentumPatch.Dump(), resParsed.MomentumPatch.Dump()) {
		t.Fatalf("MarshalGenesisJSON -> ParseGenesisJSON round-trip drifted GenesisHash (%s vs %s)",
			resOrig.GenesisHash, resParsed.GenesisHash)
	}

	// Re-marshaling parsed config produces byte-identical canonical JSON when BalanceList has deterministic keys.
	// Also verify nil config, nil slice entries, and >77-digit Uint256 amounts fail closed!
	if _, err := MarshalGenesisJSON(nil); !errors.Is(err, ErrNilGenesisConfig) {
		t.Fatalf("MarshalGenesisJSON(nil) err = %v, want ErrNilGenesisConfig", err)
	}
	nilEntryCfg := makeValidConfig(false)
	nilEntryCfg.GenesisBlocks = append(nilEntryCfg.GenesisBlocks, nil)
	if _, err := MarshalGenesisJSON(nilEntryCfg); !errors.Is(err, ErrNilGenesisBlock) {
		t.Fatalf("MarshalGenesisJSON(nil block) err = %v, want ErrNilGenesisBlock", err)
	}
	hugeAmtCfg := makeValidConfig(false)
	hugeAmtCfg.GenesisBlocks[3].BalanceList[types.ZnnTokenStandard] = common.MaxUint256() // 78 digits!
	if _, err := MarshalGenesisJSON(hugeAmtCfg); !errors.Is(err, ErrInvalidAmount) {
		t.Fatalf("MarshalGenesisJSON(78-digit MaxUint256) err = %v, want ErrInvalidAmount", err)
	}

	// 2. Alphanet compatibility:
	//    - "NumPillars" / "numPillars" alias for "PillarCount" in LegacyPillarGenesisInfo
	//    - Nested "SporkAddress" inside {"Blocks": [...], "SporkAddress": "..."} when top-level SporkAddress is nil
	//    - Duplicate hex keys in SwapConfig.Entries map form deduplicated with last-occurrence-wins (spec/03 §3.3 #3)
	znn := types.ZnnTokenStandard.String()
	tokAddr := types.TokenContract.String()
	pillarAddr := types.PillarContract.String()
	plasmaAddr := types.PlasmaContract.String()
	alice := testUserAddr(0xA1).String()
	nestedSpork := testUserAddr(0xC3)
	topSpork := testUserAddr(0xD4)
	lpHash1 := testHash(0x31).String()
	lpHash2 := testHash(0x32).String()
	dupSwapLo := strings.ToLower(testHash(0x61).String())
	dupSwapHi := strings.ToUpper(dupSwapLo)
	otherSwap := testHash(0x62).String()

	alphanetStyleJSON := `{
		"ChainIdentifier": 1,
		"ExtraData": "alphanet-compat",
		"GenesisTimestampSec": 1637755200,
		"PillarConfig": {
			"Pillars": [],
			"LegacyPillars": [
				{"KeyIdHash": "` + lpHash1 + `", "NumPillars": 4},
				{"keyIdHash": "` + lpHash2 + `", "numPillars": 7}
			]
		},
		"TokenConfig": {
			"Tokens": [
				{"Owner":"` + tokAddr + `","TokenName":"ZNN","TokenSymbol":"ZNN","TokenDomain":"zenon.network","TotalSupply":"500","MaxSupply":"1000","Decimals":8,"IsMintable":true,"IsBurnable":true,"IsUtility":true,"TokenStandard":"` + znn + `"}
			]
		},
		"PlasmaConfig": {},
		"SwapConfig": {
			"Entries": {
				"` + dupSwapLo + `": {"Znn": "111", "Qsr": "222"},
				"` + otherSwap + `": {"Znn": "10", "Qsr": "20"},
				"` + dupSwapHi + `": {"Znn": "999", "Qsr": "888"}
			}
		},
		"GenesisBlocks": {
			"SporkAddress": "` + nestedSpork.String() + `",
			"Blocks": [
				{"Address": "` + pillarAddr + `", "BalanceList": {}},
				{"Address": "` + plasmaAddr + `", "BalanceList": {}},
				{"Address": "` + alice + `", "BalanceList": {"` + znn + `": "500"}}
			]
		}
	}`

	compatCfg, err := ParseGenesisJSON([]byte(alphanetStyleJSON))
	if err != nil {
		t.Fatalf("ParseGenesisJSON(alphanetStyleJSON): %v", err)
	}
	if err := CheckGenesis(compatCfg); err != nil {
		t.Fatalf("CheckGenesis(compatCfg): %v", err)
	}

	// Verify NumPillars alias populated PillarCount.
	if len(compatCfg.PillarConfig.LegacyPillars) != 2 ||
		compatCfg.PillarConfig.LegacyPillars[0].PillarCount != 4 ||
		compatCfg.PillarConfig.LegacyPillars[1].PillarCount != 7 {
		t.Fatalf("NumPillars alias mismatch: %+v", compatCfg.PillarConfig.LegacyPillars)
	}

	// Verify nested SporkAddress populated top-level SporkAddress when top-level was nil.
	if compatCfg.SporkAddress == nil || *compatCfg.SporkAddress != nestedSpork {
		t.Fatalf("nested SporkAddress = %v, want %s", compatCfg.SporkAddress, nestedSpork)
	}

	// Verify duplicate map keys deduplicated to 2 entries with last-occurrence-wins (999 / 888).
	if len(compatCfg.SwapConfig.Entries) != 2 {
		t.Fatalf("SwapConfig.Entries count = %d, want 2", len(compatCfg.SwapConfig.Entries))
	}
	var gotDup *SwapGenesisEntry
	for _, e := range compatCfg.SwapConfig.Entries {
		if e.KeyIdHash == testHash(0x61) {
			gotDup = e
		}
	}
	if gotDup == nil || gotDup.Znn.Cmp(common.FromUint64(999)) != 0 || gotDup.Qsr.Cmp(common.FromUint64(888)) != 0 {
		t.Fatalf("duplicate swap key last-occurrence-wins mismatch: %+v", gotDup)
	}

	// Verify top-level SporkAddress still takes precedence when explicitly present alongside nested SporkAddress.
	withTopJSON := `{"SporkAddress":"` + topSpork.String() + `",` + alphanetStyleJSON[1:]
	topCfg, err := ParseGenesisJSON([]byte(withTopJSON))
	if err != nil {
		t.Fatalf("ParseGenesisJSON(withTopJSON): %v", err)
	}
	if EffectiveSporkAddress(topCfg) != topSpork {
		t.Fatalf("top-level SporkAddress should win over nested: got %s, want %s",
			EffectiveSporkAddress(topCfg), topSpork)
	}
}

func TestGenesisPlasmaConfigVariablesRoundTripAndValidation(t *testing.T) {
	flatVars, ok := pow.PlasmaVariablesForProfile(pow.PlasmaProfileFlat)
	if !ok {
		t.Fatal("missing flat plasma profile")
	}

	// Base non-Alphanet genesis without Variables produces a distinct hash from
	// one with Variables, and omitting Variables keeps JSON clean.
	baseCfg := makeValidConfig(true)
	baseCfg.ChainIdentifier = 73404
	baseRes, err := BuildGenesis(baseCfg)
	if err != nil {
		t.Fatalf("BuildGenesis(base): %v", err)
	}
	baseJSON, err := MarshalGenesisJSON(baseCfg)
	if err != nil {
		t.Fatalf("MarshalGenesisJSON(base): %v", err)
	}
	if strings.Contains(string(baseJSON), `"Variables"`) {
		t.Fatalf("expected omitted Variables when nil, got JSON: %s", string(baseJSON))
	}

	// Adding valid PlasmaConfig.Variables on a non-Alphanet chain passes
	// CheckGenesis, writes canonical [0x04, 0x03] 160B ABI into PlasmaContract
	// genesis storage, and round-trips JSON.
	highCfg := makeValidConfig(true)
	highCfg.ChainIdentifier = 73404
	highCfg.PlasmaConfig.Variables = PlasmaVariablesGenesisFromPow(flatVars)
	if err := CheckGenesis(highCfg); err != nil {
		t.Fatalf("CheckGenesis(highCfg): %v", err)
	}
	highRes, err := BuildGenesis(highCfg)
	if err != nil {
		t.Fatalf("BuildGenesis(highCfg): %v", err)
	}
	if highRes.GenesisHash == baseRes.GenesisHash {
		t.Fatalf("expected PlasmaConfig.Variables to commit into GenesisHash")
	}

	// Defense in depth (L4): PlasmaConfig.Variables is forbidden on Alphanet (chainID == 1).
	alphanetVarsCfg := makeValidConfig(true)
	alphanetVarsCfg.ChainIdentifier = 1
	alphanetVarsCfg.PlasmaConfig.Variables = PlasmaVariablesGenesisFromPow(flatVars)
	if err := CheckGenesis(alphanetVarsCfg); !errors.Is(err, ErrInvalidPlasmaVariables) {
		t.Fatalf("CheckGenesis(alphanet + Variables) = %v, want ErrInvalidPlasmaVariables", err)
	}
	if _, err := BuildGenesis(alphanetVarsCfg); !errors.Is(err, ErrInvalidPlasmaVariables) {
		t.Fatalf("BuildGenesis(alphanet + Variables) = %v, want ErrInvalidPlasmaVariables", err)
	}

	// Verify [0x03] || PlasmaContract || [0x04, 0x03] contains exact 160B ABI.
	var wantKey [1 + types.AddressSize + 2]byte
	wantKey[0] = momAccountPrefix
	copy(wantKey[1:1+types.AddressSize], types.PlasmaContract[:])
	wantKey[1+types.AddressSize] = acctStoragePrefix
	wantKey[1+types.AddressSize+1] = plasmaVariablesPrefix
	rawVars, found := highRes.MomentumPatch.Get(wantKey[:])
	if !found {
		t.Fatalf("PlasmaContract[0x03] not written into genesis patch")
	}
	decoded, err := pow.DecodeABI(rawVars.Value)
	if err != nil || decoded != flatVars {
		t.Fatalf("decoded genesis PlasmaVariables = (%+v, %v), want %+v", decoded, err, flatVars)
	}

	// MarshalGenesisJSON -> ParseGenesisJSON preserves Variables and identical GenesisHash.
	rawJSON, err := MarshalGenesisJSON(highCfg)
	if err != nil {
		t.Fatalf("MarshalGenesisJSON(highCfg): %v", err)
	}
	parsed, err := ParseGenesisJSON(rawJSON)
	if err != nil {
		t.Fatalf("ParseGenesisJSON(highCfg): %v", err)
	}
	if parsed.PlasmaConfig == nil || parsed.PlasmaConfig.Variables == nil ||
		parsed.PlasmaConfig.Variables.ToPowVariables() != flatVars {
		t.Fatalf("round-tripped PlasmaConfig.Variables = %+v, want %+v", parsed.PlasmaConfig, flatVars)
	}
	parsedRes, err := BuildGenesis(parsed)
	if err != nil || parsedRes.GenesisHash != highRes.GenesisHash {
		t.Fatalf("round-trip GenesisHash mismatch: got %s (err=%v), want %s", parsedRes.GenesisHash, err, highRes.GenesisHash)
	}

	// Invalid PlasmaConfig.Variables fails closed in both CheckGenesis and BuildGenesis.
	badCfg := makeValidConfig(true)
	badCfg.PlasmaConfig.Variables = &PlasmaVariablesGenesisInfo{
		MaxBasePlasmaInMomentum: 100, // below MinMaxBasePlasmaInMomentum (210,000)
		FusedPlasmaTarget:       50,
		PowPlasmaTarget:         50,
		MaxPriceChangePercent:   10,
		PriceChangeDenominator:  20,
	}
	if err := CheckGenesis(badCfg); !errors.Is(err, ErrInvalidPlasmaVariables) {
		t.Fatalf("CheckGenesis(badCfg) = %v, want ErrInvalidPlasmaVariables", err)
	}
	if _, err := BuildGenesis(badCfg); !errors.Is(err, ErrInvalidPlasmaVariables) {
		t.Fatalf("BuildGenesis(badCfg) = %v, want ErrInvalidPlasmaVariables", err)
	}
}
