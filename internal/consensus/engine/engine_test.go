package engine

import (
	"context"
	"crypto/ed25519"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/points"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

type testPillarSpec struct {
	name   string
	pub    ed25519.PublicKey
	addr   types.Address
	backer types.Address
	weight uint64
}

type testEngineMomSpec struct {
	tsUnix        uint64
	pub           ed25519.PublicKey
	salt          byte
	weightUpdates map[int]uint64 // pillar index -> new backer ZNN balance at this height
}

func makePillarSpec(id byte, name string, weight uint64) testPillarSpec {
	var seed [32]byte
	seed[0] = id
	seed[31] = 0xa5
	priv := ed25519.NewKeyFromSeed(seed[:])
	pub := priv.Public().(ed25519.PublicKey)
	var backer types.Address
	backer[0] = 0x00
	backer[1] = 0xbb
	backer[19] = id
	return testPillarSpec{
		name:   name,
		pub:    pub,
		addr:   types.PubKeyToAddress(pub),
		backer: backer,
		weight: weight,
	}
}

func buildEngineTestPool(
	t *testing.T,
	genesisTs uint64,
	pillars []testPillarSpec,
	moms []testEngineMomSpec,
	sporkRec *chain.SporkRecord,
) (*chain.MomentumPool, *chain.MomentumStore, func()) {
	t.Helper()

	nomKV := storage.NewMemEngine()
	vs, err := storage.NewVersionedStore(nomKV, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}

	impl := chain.ImplementedSporksMap()
	if sporkRec != nil {
		impl[sporkRec.ID] = true
	}
	sporkIdx := chain.NewSporkIndexWithImplemented(impl)

	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:   vs,
		SporkIndex: sporkIdx,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}

	var prevHash types.Hash
	for i, spec := range moms {
		h := uint64(i + 1)
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			PreviousHash:    prevHash,
			Height:          h,
			TimestampUnix:   spec.tsUnix,
			Data:            []byte{spec.salt},
			PublicKey:       append([]byte(nil), spec.pub...),
		}
		m.Hash = m.ComputeHash()

		patch := storage.NewPatch()
		if h == 1 {
			for _, p := range pillars {
				rec := chain.PillarInfoRecord{
					Name:                  p.name,
					BlockProducingAddress: p.addr,
					RewardWithdrawAddress: p.addr,
					StakeAddress:          p.addr,
					Amount:                common.FromUint64(1_500_000_000_000),
					RegistrationTime:      int64(genesisTs),
					RevokeTime:            0,
				}
				encP, err := rec.EncodeABI()
				if err != nil {
					t.Fatalf("EncodeABI pillar: %v", err)
				}
				nameHash := crypto.SHA3256([]byte(p.name))
				pKey := make([]byte, 0, 55)
				pKey = append(pKey, chain.PrefixMomentumAccountStore)
				pKey = append(pKey, types.PillarContract[:]...)
				pKey = append(pKey, chain.PrefixAccountContractStorage, 0x01)
				pKey = append(pKey, nameHash[:]...)
				patch.Put(pKey, encP)

				encD, err := chain.EncodeDelegationInfo(p.name)
				if err != nil {
					t.Fatalf("EncodeDelegationInfo: %v", err)
				}
				dKey := make([]byte, 0, 43)
				dKey = append(dKey, chain.PrefixMomentumAccountStore)
				dKey = append(dKey, types.PillarContract[:]...)
				dKey = append(dKey, chain.PrefixAccountContractStorage, 0x04)
				dKey = append(dKey, p.backer[:]...)
				patch.Put(dKey, encD)

				zKey := make([]byte, 0, 21)
				zKey = append(zKey, chain.PrefixMomentumZnnBalance)
				zKey = append(zKey, p.backer[:]...)
				b32 := common.FromUint64(p.weight).ToBytes32()
				patch.Put(zKey, b32[:])
			}
		}

		for idx, newW := range spec.weightUpdates {
			zKey := make([]byte, 0, 21)
			zKey = append(zKey, chain.PrefixMomentumZnnBalance)
			zKey = append(zKey, pillars[idx].backer[:]...)
			b32 := common.FromUint64(newW).ToBytes32()
			patch.Put(zKey, b32[:])
		}

		if sporkRec != nil && h == 2 {
			encSpork, err := sporkRec.EncodeABI()
			if err != nil {
				t.Fatalf("SporkRecord.EncodeABI: %v", err)
			}
			sKey := make([]byte, 0, 55)
			sKey = append(sKey, chain.PrefixMomentumAccountStore)
			sKey = append(sKey, types.SporkContract[:]...)
			sKey = append(sKey, chain.PrefixAccountContractStorage, 0x01)
			sKey = append(sKey, sporkRec.ID[:]...)
			patch.Put(sKey, encSpork)
		}

		tx := &chain.MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  patch,
		}
		if err := mp.AddMomentumTransaction(tx); err != nil {
			t.Fatalf("AddMomentumTransaction(%d): %v", h, err)
		}
		prevHash = m.Hash
	}

	ms, release := mp.GetFrontierMomentumStore()
	return mp, ms, func() {
		release()
		_ = mp.Close()
		_ = vs.Close()
		_ = nomKV.Close()
	}
}

// -----------------------------------------------------------------------------
// 1. FinalityWatermark EffectiveMaxReorgDepth Clamping Tests
// -----------------------------------------------------------------------------

func TestEffectiveMaxReorgDepthClamping(t *testing.T) {
	cases := []struct {
		frontier  uint64
		finalized uint64
		want      uint64
	}{
		{100, 0, 30},
		{100, 69, 30},
		{100, 70, 30},
		{100, 85, 15},
		{100, 99, 1},
		{100, 100, 0},
		{50, 100, 0},
		{10, 0, 10},
		{0, 0, 0},
	}
	for _, tc := range cases {
		if got := EffectiveMaxReorgDepth(tc.frontier, tc.finalized); got != tc.want {
			t.Fatalf("EffectiveMaxReorgDepth(%d, %d) = %d, want %d", tc.frontier, tc.finalized, got, tc.want)
		}
	}
}

// -----------------------------------------------------------------------------
// 2. LegacyDposV1 VerifySeal, Historical Proof-Block Isolation, Fail-Closed
//    Without histStores, Future Epochs & TruncDiv Averaging
// -----------------------------------------------------------------------------

func TestLegacyDposV1VerifySealHistoricalWeightsAndEpochProviders(t *testing.T) {
	const T0 uint64 = 1_700_000_000
	tk := election.Ticker{
		GenesisTs:     T0,
		TickDuration:  300,
		BlockTime:     10,
		NodeCount:     30,
		RandCount:     15,
		EpochDuration: 1200, // 4 ticks per epoch
	}

	pA := makePillarSpec(1, "alpha", 301)
	pB := makePillarSpec(2, "beta", 200)
	pillars := []testPillarSpec{pA, pB}

	// Mutate alpha's backer ZNN balance after proofBlock height 1:
	//   h=1 (T0):     alpha=301 (proofBlock for ticks 0 and 1!)
	//   h=2 (T0+100): alpha=303 (proofBlock for tick 2!)
	//   h=3 (T0+350): alpha=9999 (frontier weight in tick 1)
	//   h=4 (T0+650): alpha=9999 (in tick 2; unfinished epoch 0 with 3 started ticks: 0, 1, 2; tick 3 unstarted!)
	moms := []testEngineMomSpec{
		{tsUnix: T0, pub: pA.pub, salt: 1},
		{tsUnix: T0 + 100, pub: pB.pub, salt: 2, weightUpdates: map[int]uint64{0: 303}},
		{tsUnix: T0 + 350, pub: pA.pub, salt: 3, weightUpdates: map[int]uint64{0: 9999}},
		{tsUnix: T0 + 650, pub: pA.pub, salt: 4},
	}

	mp, ms, cleanup := buildEngineTestPool(t, T0, pillars, moms, nil)
	defer cleanup()

	// (a) Fail-closed without histStores when proofHH != msHH (and does not poison [0x0a]).
	consDBNoHist := storage.NewMemEngine()
	defer consDBNoHist.Close()
	elNoHist, _ := election.NewElectionStore(consDBNoHist, 16)
	ptNoHist, _ := points.NewPointStore(consDBNoHist, elNoHist, tk, mp.DelegationIndex(), nil, 16)
	dposNoHist, err := NewLegacyDposV1(elNoHist, ptNoHist, tk, mp.DelegationIndex(), mp.DelegationIndex(), nil)
	if err != nil {
		t.Fatalf("NewLegacyDposV1(no hist): %v", err)
	}
	probeMom := &nom.Momentum{Height: 5, TimestampUnix: tk.SlotStart(0, 0), PublicKey: pA.pub}
	if err := dposNoHist.VerifySeal(ms, probeMom); !errors.Is(err, points.ErrHistoricalStoreUnavailable) {
		t.Fatalf("VerifySeal without histStores err = %v, want ErrHistoricalStoreUnavailable", err)
	}
	if _, err := dposNoHist.GetPillarDelegationsByEpoch(ms, 0); !errors.Is(err, points.ErrHistoricalStoreUnavailable) {
		t.Fatalf("GetPillarDelegationsByEpoch without histStores err = %v, want ErrHistoricalStoreUnavailable", err)
	}
	h1Mom, _ := ms.ByHeight(1)
	if _, found, err := elNoHist.Get(h1Mom.Hash); err != nil || found {
		t.Fatalf("failed VerifySeal poisoned [0x0a]: found=%v err=%v", found, err)
	}

	// (b) Full LegacyDposV1 with real MomentumPool histStores wired.
	consDB := storage.NewMemEngine()
	defer consDB.Close()
	elStore, _ := election.NewElectionStore(consDB, 32)
	ptStore, _ := points.NewPointStore(consDB, elStore, tk, mp.DelegationIndex(), mp, 32)
	dpos, err := NewLegacyDposV1(elStore, ptStore, tk, mp.DelegationIndex(), mp.DelegationIndex(), mp)
	if err != nil {
		t.Fatalf("NewLegacyDposV1: %v", err)
	}
	if err := dpos.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = dpos.Stop() }()

	if dpos.Name() != "legacy-dpos-v1" || dpos.Version() != 1 {
		t.Fatalf("unexpected identity: name=%q version=%d", dpos.Name(), dpos.Version())
	}
	if dpos.MaxReorgDepth(100, 85) != 15 || dpos.MaxReorgDepth(100, 100) != 0 {
		t.Fatal("LegacyDposV1.MaxReorgDepth did not apply FinalityWatermark clamping")
	}

	// Resolve tick 0 election to locate exact elected producer for slot 0.
	ed, _, err := ptStore.ResolveElection(ms, 0)
	if err != nil || ed == nil {
		t.Fatalf("ResolveElection(0) = (%v, %v)", ed, err)
	}
	var validPub, wrongPub ed25519.PublicKey
	if ed.Producers[0] == pA.addr {
		validPub, wrongPub = pA.pub, pB.pub
	} else {
		validPub, wrongPub = pB.pub, pA.pub
	}

	// 1. Valid on-grid slot timestamp + matching producer -> nil.
	validMom := &nom.Momentum{Height: 5, TimestampUnix: tk.SlotStart(0, 0), PublicKey: validPub}
	if err := dpos.VerifySeal(ms, validMom); err != nil {
		t.Fatalf("VerifySeal(valid slot) failed: %v", err)
	}
	// 2. Wrong producer -> ErrMProducerInvalid.
	if err := dpos.VerifySeal(ms, &nom.Momentum{Height: 5, TimestampUnix: tk.SlotStart(0, 0), PublicKey: wrongPub}); !errors.Is(err, ErrMProducerInvalid) {
		t.Fatalf("VerifySeal(wrong producer) err = %v, want ErrMProducerInvalid", err)
	}
	// 3. Every off-grid offset +1s..+9s -> ErrMProducerInvalid.
	for off := uint64(1); off < tk.BlockTime; off++ {
		offGrid := &nom.Momentum{Height: 5, TimestampUnix: tk.SlotStart(0, 0) + off, PublicKey: validPub}
		if err := dpos.VerifySeal(ms, offGrid); !errors.Is(err, ErrMProducerInvalid) {
			t.Fatalf("VerifySeal(off-grid +%ds) err = %v, want ErrMProducerInvalid", off, err)
		}
	}
	// 4. Pre-genesis timestamp -> ErrElectionBeforeGenesis (non-validation error, matching go-zenon).
	if err := dpos.VerifySeal(ms, &nom.Momentum{Height: 5, TimestampUnix: T0 - 1, PublicKey: validPub}); !errors.Is(err, election.ErrElectionBeforeGenesis) || errors.Is(err, ErrMProducerInvalid) {
		t.Fatalf("VerifySeal(pre-genesis) err = %v, want ErrElectionBeforeGenesis (not ErrMProducerInvalid)", err)
	}
	// 5. Bad Ed25519 pubkey lengths (0, 31, 33) -> ErrMProducerInvalid (PR #350).
	for _, badLen := range []int{0, 31, 33} {
		badKeyMom := &nom.Momentum{Height: 5, TimestampUnix: tk.SlotStart(0, 0), PublicKey: make([]byte, badLen)}
		if err := dpos.VerifySeal(ms, badKeyMom); !errors.Is(err, ErrMProducerInvalid) {
			t.Fatalf("VerifySeal(pubLen=%d) err = %v, want ErrMProducerInvalid", badLen, err)
		}
	}

	// 6. GetPillarWeights returns period point weights for last completed tick
	//    max(tick(frontier) - 1, 0) = max(2 - 1, 0) = 1 -> alpha=301, beta=200 (NOT frontier 9999; P3-02).
	weights, err := dpos.GetPillarWeights(ms)
	if err != nil {
		t.Fatalf("GetPillarWeights: %v", err)
	}
	if weights["alpha"] != common.FromUint64(301) || weights["beta"] != common.FromUint64(200) {
		t.Fatalf("unexpected period-point GetPillarWeights: %+v, want alpha=301 beta=200", weights)
	}

	// 7. EpochStats on live unfinished epoch 0 averages the 3 present ticks
	//    (301 + 301 + 303 = 905 -> TruncDiv(905, 3) = 301), while
	//    GetPillarDelegationsByEpoch evaluates all TicksPerEpoch = 4 ticks
	//    (tick 0: 301, tick 1: 301, tick 2: 303, tick 3 proofBlock=h3: 9999 ->
	//    TruncDiv(10904, 4) = 2726; P3-05).
	stats, err := dpos.EpochStats(ms, 0)
	if err != nil || stats == nil {
		t.Fatalf("EpochStats(0) = (%v, %v)", stats, err)
	}
	if stats.Pillars["alpha"].Weight != common.FromUint64(301) || stats.Pillars["beta"].Weight != common.FromUint64(200) || stats.TotalWeight != common.FromUint64(501) {
		t.Fatalf("unexpected historical EpochStats(0): %+v", stats)
	}
	epDels, err := dpos.GetPillarDelegationsByEpoch(ms, 0)
	if err != nil || epDels == nil {
		t.Fatalf("GetPillarDelegationsByEpoch(0) = (%v, %v)", epDels, err)
	}
	if epDels["alpha"].Weight != common.FromUint64(2726) || epDels["alpha"].Backers[pA.backer] != common.FromUint64(2726) {
		t.Fatalf("alpha epoch delegation unexpected: %+v, want 2726", epDels["alpha"])
	}
	if epDels["beta"].Weight != common.FromUint64(200) || epDels["beta"].Backers[pB.backer] != common.FromUint64(200) {
		t.Fatalf("beta epoch delegation unexpected: %+v", epDels["beta"])
	}

	// 8. Future epochs MUST return (nil, nil) cleanly.
	if fe, err := dpos.EpochStats(ms, 999); err != nil || fe != nil {
		t.Fatalf("EpochStats(999) = (%v, %v), want (nil, nil)", fe, err)
	}
	if fd, err := dpos.GetPillarDelegationsByEpoch(ms, 999); err != nil || fd != nil {
		t.Fatalf("GetPillarDelegationsByEpoch(999) = (%v, %v), want (nil, nil)", fd, err)
	}
}

// -----------------------------------------------------------------------------
// 3. ConsensusSwitcher: Pre-Cutover vs Post-Cutover Seal & Epoch Dispatch
//    on a Post-Cutover Frontier, Historical Replay, and Fail-Closed V2
// -----------------------------------------------------------------------------

type mockBftV2Engine struct {
	ticker          election.Ticker
	verifyCalls     atomic.Int64
	epochStatsCalls atomic.Int64
	epochDelsCalls  atomic.Int64
	started         atomic.Bool
}

var _ ConsensusEngine = (*mockBftV2Engine)(nil)

func (m *mockBftV2Engine) Name() string    { return "mock-narwhal-tusk-v2" }
func (m *mockBftV2Engine) Version() uint64 { return MomentumVersionV3 }
func (m *mockBftV2Engine) Start(ctx context.Context) error {
	m.started.Store(true)
	return nil
}
func (m *mockBftV2Engine) Stop() error {
	m.started.Store(false)
	return nil
}
func (m *mockBftV2Engine) EpochTicker() election.Ticker { return m.ticker }
func (m *mockBftV2Engine) VerifySeal(_ *chain.MomentumStore, mom *nom.Momentum) error {
	m.verifyCalls.Add(1)
	if mom == nil || mom.Version != MomentumVersionV3 {
		return ErrMProducerInvalid
	}
	return nil
}
func (m *mockBftV2Engine) MaxReorgDepth(_, _ uint64) uint64 { return 0 }
func (m *mockBftV2Engine) GetPillarWeights(_ *chain.MomentumStore) (map[string]common.Uint256, error) {
	return map[string]common.Uint256{"v2-validator": common.FromUint64(999)}, nil
}
func (m *mockBftV2Engine) EpochStats(_ *chain.MomentumStore, epoch uint64) (*EpochStats, error) {
	m.epochStatsCalls.Add(1)
	return &EpochStats{
		Epoch:       epoch,
		TotalWeight: common.FromUint64(999),
		Pillars: map[string]*PillarEpochStat{
			"v2-validator": {Name: "v2-validator", ProducedBlockNum: 100, ExpectedBlockNum: 100, Weight: common.FromUint64(999)},
		},
	}, nil
}
func (m *mockBftV2Engine) GetPillarDelegationsByEpoch(_ *chain.MomentumStore, _ uint64) (map[string]*PillarDelegationDetail, error) {
	m.epochDelsCalls.Add(1)
	return map[string]*PillarDelegationDetail{
		"v2-validator": {Name: "v2-validator", Weight: common.FromUint64(999)},
	}, nil
}

func TestConsensusSwitcherCutoverReplayEpochDispatchAndFailClosed(t *testing.T) {
	const T0 uint64 = 1_700_000_000
	const cutoverHeight uint64 = 6
	// 2-tick epoch (600s/epoch):
	//   Epoch 0 [T0, T0+600):     h=1..4 (endBlock.Height == 4 < cutoverHeight=6 -> LegacyDposV1!)
	//   Epoch 1 [T0+600, T0+1200): h=5..8 (endBlock.Height == 8 >= cutoverHeight=6 -> v2!)
	tk := election.Ticker{
		GenesisTs:     T0,
		TickDuration:  300,
		BlockTime:     10,
		NodeCount:     30,
		RandCount:     15,
		EpochDuration: 600,
	}

	pA := makePillarSpec(10, "pillar-one", 1_000)
	sporkID := types.NewHash([]byte("ConsensusV2Spork-test"))
	sporkRec := &chain.SporkRecord{
		ID:                sporkID,
		Name:              "consensus-v2",
		Description:       "Narwhal & Tusk cutover test",
		Activated:         true,
		EnforcementHeight: cutoverHeight,
	}

	moms := []testEngineMomSpec{
		{tsUnix: T0, pub: pA.pub, salt: 1},        // h=1, epoch 0 tick 0
		{tsUnix: T0 + 100, pub: pA.pub, salt: 2},  // h=2, epoch 0 tick 0 (installs spork eh=6)
		{tsUnix: T0 + 350, pub: pA.pub, salt: 3},  // h=3, epoch 0 tick 1
		{tsUnix: T0 + 500, pub: pA.pub, salt: 4},  // h=4, epoch 0 tick 1 (endBlock of epoch 0 -> h=4 < 6!)
		{tsUnix: T0 + 650, pub: pA.pub, salt: 5},  // h=5, epoch 1 tick 2
		{tsUnix: T0 + 750, pub: pA.pub, salt: 6},  // h=6, epoch 1 tick 2 (CUTOVER HEIGHT!)
		{tsUnix: T0 + 950, pub: pA.pub, salt: 7},  // h=7, epoch 1 tick 3
		{tsUnix: T0 + 1050, pub: pA.pub, salt: 8}, // h=8, epoch 1 tick 3 (endBlock of epoch 1 -> h=8 >= 6!)
	}

	mp, ms, cleanup := buildEngineTestPool(t, T0, []testPillarSpec{pA}, moms, sporkRec)
	defer cleanup()

	consDB := storage.NewMemEngine()
	defer consDB.Close()
	elStore, _ := election.NewElectionStore(consDB, 16)
	ptStore, _ := points.NewPointStore(consDB, elStore, tk, mp.DelegationIndex(), mp, 16)
	v1, err := NewLegacyDposV1(elStore, ptStore, tk, mp.DelegationIndex(), mp.DelegationIndex(), mp)
	if err != nil {
		t.Fatalf("NewLegacyDposV1: %v", err)
	}

	if _, err := NewConsensusSwitcher(nil, sporkID, mp.SporkIndex()); !errors.Is(err, ErrConsensusEngineUnavailable) {
		t.Fatalf("NewConsensusSwitcher(nil) err = %v, want ErrConsensusEngineUnavailable", err)
	}

	// 1. Fail-closed when ConsensusV2Spork is active WITHOUT v2 registered:
	//    - Pre-cutover seal (h=5) AND pre-cutover epoch 0 (endBlock.Height=4 < 6) STILL route to v1!
	//    - Post-cutover seal (h=6) AND post-cutover epoch 1 (endBlock.Height=8 >= 6) fail closed!
	sw, err := NewConsensusSwitcher(v1, sporkID, mp.SporkIndex())
	if err != nil {
		t.Fatalf("NewConsensusSwitcher: %v", err)
	}
	preMom := &nom.Momentum{Version: 1, Height: cutoverHeight - 1, TimestampUnix: tk.SlotStart(0, 0), PublicKey: pA.pub}
	postMom := &nom.Momentum{Version: MomentumVersionV3, Height: cutoverHeight, TimestampUnix: tk.SlotStart(0, 0) + 3, PublicKey: pA.pub}

	if err := sw.VerifySeal(ms, preMom); err != nil {
		t.Fatalf("pre-cutover h=%d VerifySeal failed: %v", preMom.Height, err)
	}
	if err := sw.VerifySeal(ms, postMom); !errors.Is(err, ErrConsensusV2NotConfigured) {
		t.Fatalf("post-cutover without v2 err = %v, want ErrConsensusV2NotConfigured", err)
	}
	if ep0Stats, err := sw.EpochStats(ms, 0); err != nil || ep0Stats == nil || ep0Stats.Pillars["pillar-one"] == nil {
		t.Fatalf("pre-cutover epoch 0 on post-cutover ms failed: (%+v, %v)", ep0Stats, err)
	}
	if ep0Dels, err := sw.GetPillarDelegationsByEpoch(ms, 0); err != nil || ep0Dels == nil || ep0Dels["pillar-one"] == nil {
		t.Fatalf("pre-cutover epoch 0 delegations on post-cutover ms failed: (%+v, %v)", ep0Dels, err)
	}
	if _, err := sw.EpochStats(ms, 1); !errors.Is(err, ErrConsensusV2NotConfigured) {
		t.Fatalf("post-cutover epoch 1 without v2 err = %v, want ErrConsensusV2NotConfigured", err)
	}
	if _, err := sw.GetPillarDelegationsByEpoch(ms, 1); !errors.Is(err, ErrConsensusV2NotConfigured) {
		t.Fatalf("post-cutover epoch 1 delegations without v2 err = %v, want ErrConsensusV2NotConfigured", err)
	}
	if got := sw.MaxReorgDepth(cutoverHeight-1, 0); got != cutoverHeight-1 {
		t.Fatalf("pre-cutover MaxReorgDepth = %d, want %d", got, cutoverHeight-1)
	}
	if got := sw.MaxReorgDepth(cutoverHeight, 0); got != 0 {
		t.Fatalf("post-cutover fail-closed MaxReorgDepth = %d, want 0", got)
	}

	// 2. Register mock v2 BFT engine -> pre-cutover epoch 0 still routes to v1 (0 calls to v2!),
	//    post-cutover epoch 1 routes to v2, future epoch 999 returns (nil, nil), MaxReorgDepth == 0.
	v2 := &mockBftV2Engine{ticker: tk}
	sw.RegisterV2Engine(v2)
	if err := sw.Start(context.Background()); err != nil {
		t.Fatalf("switcher.Start: %v", err)
	}
	if !v2.started.Load() {
		t.Fatal("expected v2 engine Start() to be called")
	}

	// Pre-cutover epoch 0 on post-cutover frontier ms (h=8) MUST dispatch to v1!
	ep0Stats, err := sw.EpochStats(ms, 0)
	if err != nil || ep0Stats == nil || ep0Stats.Pillars["pillar-one"] == nil {
		t.Fatalf("EpochStats(0) post-cutover failed: (%+v, %v)", ep0Stats, err)
	}
	ep0Dels, err := sw.GetPillarDelegationsByEpoch(ms, 0)
	if err != nil || ep0Dels == nil || ep0Dels["pillar-one"] == nil {
		t.Fatalf("GetPillarDelegationsByEpoch(0) post-cutover failed: (%+v, %v)", ep0Dels, err)
	}
	if v2.epochStatsCalls.Load() != 0 || v2.epochDelsCalls.Load() != 0 {
		t.Fatalf("v2 was unexpectedly called for pre-cutover epoch 0 (stats=%d dels=%d)",
			v2.epochStatsCalls.Load(), v2.epochDelsCalls.Load())
	}

	// Post-cutover epoch 1 MUST dispatch to v2!
	ep1Stats, err := sw.EpochStats(ms, 1)
	if err != nil || ep1Stats == nil || ep1Stats.Pillars["v2-validator"] == nil {
		t.Fatalf("EpochStats(1) post-cutover did not route to v2: (%+v, %v)", ep1Stats, err)
	}
	ep1Dels, err := sw.GetPillarDelegationsByEpoch(ms, 1)
	if err != nil || ep1Dels == nil || ep1Dels["v2-validator"] == nil {
		t.Fatalf("GetPillarDelegationsByEpoch(1) post-cutover did not route to v2: (%+v, %v)", ep1Dels, err)
	}
	if v2.epochStatsCalls.Load() != 1 || v2.epochDelsCalls.Load() != 1 {
		t.Fatalf("expected 1 v2 call each for epoch 1, got stats=%d dels=%d",
			v2.epochStatsCalls.Load(), v2.epochDelsCalls.Load())
	}

	// Future epoch 999 returns (nil, nil) cleanly.
	if fe, err := sw.EpochStats(ms, 999); err != nil || fe != nil {
		t.Fatalf("switcher EpochStats(999) = (%v, %v), want (nil, nil)", fe, err)
	}
	if fd, err := sw.GetPillarDelegationsByEpoch(ms, 999); err != nil || fd != nil {
		t.Fatalf("switcher GetPillarDelegationsByEpoch(999) = (%v, %v), want (nil, nil)", fd, err)
	}

	// Historical seal replay across cutover: h=5 -> v1, h=6 -> v2.
	if err := sw.VerifySeal(ms, preMom); err != nil {
		t.Fatalf("historical replay h=5 failed: %v", err)
	}
	if v2.verifyCalls.Load() != 0 {
		t.Fatalf("v2 unexpectedly called for pre-cutover h=5 (calls=%d)", v2.verifyCalls.Load())
	}
	if err := sw.VerifySeal(ms, postMom); err != nil {
		t.Fatalf("post-cutover h=6 VerifySeal failed: %v", err)
	}
	if v2.verifyCalls.Load() != 1 {
		t.Fatalf("expected v2.VerifySeal called once at h=6, got %d", v2.verifyCalls.Load())
	}
	if got := sw.MaxReorgDepth(100, 0); got != 0 {
		t.Fatalf("post-cutover BFT MaxReorgDepth(100, 0) = %d, want 0", got)
	}

	// 3. Store-backed spork check when sporks == nil.
	swNoIdx, err := NewConsensusSwitcher(v1, sporkID, nil)
	if err != nil {
		t.Fatalf("NewConsensusSwitcher(nil sporks): %v", err)
	}
	// MaxReorgDepth MUST fail closed (0) when sporkID != ZeroHash && sporks == nil!
	if got := swNoIdx.MaxReorgDepth(100, 0); got != 0 {
		t.Fatalf("swNoIdx.MaxReorgDepth(100, 0) with sporks==nil = %d, want 0 (fail-closed)", got)
	}
	swZeroSpork, err := NewConsensusSwitcher(v1, types.ZeroHash, nil)
	if err != nil {
		t.Fatalf("NewConsensusSwitcher(ZeroHash, nil): %v", err)
	}
	if got := swZeroSpork.MaxReorgDepth(100, 0); got != 30 {
		t.Fatalf("swZeroSpork.MaxReorgDepth(100, 0) = %d, want 30", got)
	}
	if err := swNoIdx.VerifySeal(ms, preMom); err != nil {
		t.Fatalf("store-backed pre-cutover h=5 failed: %v", err)
	}
	if err := swNoIdx.VerifySeal(ms, postMom); !errors.Is(err, ErrConsensusV2NotConfigured) {
		t.Fatalf("store-backed post-cutover h=6 err = %v, want ErrConsensusV2NotConfigured", err)
	}
	swNoIdx.RegisterV2Engine(v2)
	if err := swNoIdx.VerifySeal(ms, postMom); err != nil {
		t.Fatalf("store-backed post-cutover h=6 with v2 failed: %v", err)
	}

	// 4. Concurrent -race stress.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				_ = sw.VerifySeal(ms, preMom)
				_ = sw.VerifySeal(ms, postMom)
				_, _ = sw.EpochStats(ms, uint64(i%2))
				_ = sw.MaxReorgDepth(cutoverHeight+uint64(i), 0)
				if id == 0 && i%10 == 0 {
					sw.RegisterV2Engine(v2)
				}
			}
		}(g)
	}
	wg.Wait()

	if err := sw.Stop(); err != nil {
		t.Fatalf("switcher.Stop: %v", err)
	}
	if v2.started.Load() {
		t.Fatal("expected v2 engine Stop() to be called")
	}
}

// plainHistResolver hides OpenHistoricalStepper so baseline LegacyDposV1 uses
// per-tick GetMomentumStoreAt + full scans as an independent reference oracle.
type plainHistResolver struct {
	mp    *chain.MomentumPool
	calls atomic.Int64
}

func (r *plainHistResolver) GetMomentumStoreAt(hh types.HashHeight) (*chain.MomentumStore, func(), error) {
	r.calls.Add(1)
	ms, rel, err := r.mp.GetMomentumStoreAt(hh)
	if err != nil {
		return nil, rel, err
	}
	// Return a copy without DelegationIndex would require internal fields; passing
	// nil BackerResolver on baseline still exercises non-stepper GetMomentumStoreAt!
	return ms, rel, nil
}

func assertEpochDelegationsIdentical(
	t *testing.T,
	label string,
	got, want map[string]*PillarDelegationDetail,
) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: pillar count = %d, want %d", label, len(got), len(want))
	}
	for name, wDet := range want {
		gDet, ok := got[name]
		if !ok || gDet == nil {
			t.Fatalf("%s: missing pillar %q", label, name)
		}
		if gDet.Name != wDet.Name || gDet.Weight != wDet.Weight {
			t.Fatalf("%s: pillar %q weight = %s, want %s", label, name, gDet.Weight.String(), wDet.Weight.String())
		}
		if len(gDet.Backers) != len(wDet.Backers) {
			t.Fatalf("%s: pillar %q backer count = %d, want %d", label, name, len(gDet.Backers), len(wDet.Backers))
		}
		for addr, wBal := range wDet.Backers {
			gBal, ok := gDet.Backers[addr]
			if !ok || gBal != wBal {
				t.Fatalf("%s: pillar %q backer %s = (%s, %v), want %s", label, name, addr, gBal.String(), ok, wBal.String())
			}
		}
	}
}

func TestLegacyDposV1IncrementalEpochSettlementLRUCacheAndRevocations(t *testing.T) {
	const T0 uint64 = 1_700_000_000
	tk := election.Ticker{
		GenesisTs:     T0,
		TickDuration:  300,
		BlockTime:     10,
		NodeCount:     30,
		RandCount:     15,
		EpochDuration: 1800, // 6 ticks per epoch
	}

	pA := makePillarSpec(21, "alpha", 1_000)
	pB := makePillarSpec(22, "beta", 2_000)
	pC := makePillarSpec(23, "gamma", 1_500)
	extraBacker := types.Address{0x00, 0xcc, 19: 0x99}
	pillars := []testPillarSpec{pA, pB, pC}

	// Use tiny DelegationIndex undoWindow=4 so Epoch 0 (heights 1..12) falls OUTSIDE
	// undoWindow once Epoch 1 advances to height 20 — exercising BOTH DelegationIndex
	// undo reconstruction AND HistoricalStepper monotonic stepping!
	nomKV := storage.NewMemEngine()
	defer nomKV.Close()
	vs, err := storage.NewVersionedStore(nomKV, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	smallDelegIdx := chain.NewDelegationIndexWithUndoWindow(4)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:        vs,
		DelegationIndex: smallDelegIdx,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	putPillar := func(p *storage.Patch, spec testPillarSpec, revokeTime int64) {
		rec := chain.PillarInfoRecord{
			Name:                  spec.name,
			BlockProducingAddress: spec.addr,
			RewardWithdrawAddress: spec.addr,
			StakeAddress:          spec.addr,
			Amount:                common.FromUint64(15_000),
			RegistrationTime:      int64(T0),
			RevokeTime:            revokeTime,
		}
		enc, _ := rec.EncodeABI()
		k := chain.NomPillarInfoKey(spec.name)
		p.Put(k[:], enc)
	}
	putDel := func(p *storage.Patch, backer types.Address, name string) {
		enc, _ := chain.EncodeDelegationInfo(name)
		k := chain.NomDelegationInfoKey(backer)
		p.Put(k[:], enc)
	}
	putZnn := func(p *storage.Patch, addr types.Address, amt uint64) {
		k := chain.NomZnnBalanceKey(addr)
		b32 := common.FromUint64(amt).ToBytes32()
		p.Put(k[:], b32[:])
	}

	// Build 20 momentums across Epoch 0 [T0, T0+1800) and Epoch 1 [T0+1800, T0+3600)
	// with multi-tick ZNN transfers, re-delegations, new delegators, and pillar revocation!
	var prevHash types.Hash
	for i := uint64(0); i < 20; i++ {
		h := i + 1
		ts := T0 + i*120 // 120s spacing -> covers ticks 0..7 (finishing Epoch 0 at i=15, ts=T0+1800!)
		patch := storage.NewPatch()
		switch h {
		case 1:
			for _, sp := range pillars {
				putPillar(patch, sp, 0)
				putDel(patch, sp.backer, sp.name)
				putZnn(patch, sp.backer, sp.weight)
			}
		case 3:
			// Add extraBacker -> alpha (777 ZNN), transfer ZNN on beta's backer.
			putDel(patch, extraBacker, "alpha")
			putZnn(patch, extraBacker, 777)
			putZnn(patch, pB.backer, 2_505)
		case 6:
			// Re-delegate extraBacker alpha -> gamma, and adjust balance!
			putDel(patch, extraBacker, "gamma")
			putZnn(patch, extraBacker, 999)
		case 9:
			// Revoke gamma mid-Epoch 0!
			putPillar(patch, pC, int64(ts))
		case 12:
			// Credit alpha's backer and undelegate extraBacker.
			putZnn(patch, pA.backer, 3_333)
			dk := chain.NomDelegationInfoKey(extraBacker)
			patch.Delete(dk[:])
		case 17:
			// Epoch 1 mutation after Epoch 0 finished (must NOT affect Epoch 0!).
			putZnn(patch, pA.backer, 50_000)
		}

		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			Height:          h,
			PreviousHash:    prevHash,
			TimestampUnix:   ts,
			PublicKey:       append([]byte(nil), pA.pub...),
		}
		m.Hash = m.ComputeHash()
		if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  patch,
		}); err != nil {
			t.Fatalf("AddMomentumTransaction(%d): %v", h, err)
		}
		prevHash = m.Hash
	}

	msLive, relLive := mp.GetFrontierMomentumStore()
	defer relLive()

	// Engine 1 (Fast): MomentumPool HistoricalStepper + DelegationIndex + finished-epoch LRU cache.
	dbFast := storage.NewMemEngine()
	defer dbFast.Close()
	elFast, _ := election.NewElectionStore(dbFast, 64)
	ptFast, _ := points.NewPointStore(dbFast, elFast, tk, smallDelegIdx, mp, 64)
	dposFast, _ := NewLegacyDposV1(elFast, ptFast, tk, smallDelegIdx, smallDelegIdx, mp)

	// Engine 2 (Baseline Oracle): plain GetMomentumStoreAt resolver + full-scanComputePillarBackersFullScan!
	plainHist := &plainHistResolver{mp: mp}
	dbBase := storage.NewMemEngine()
	defer dbBase.Close()
	elBase, _ := election.NewElectionStore(dbBase, 64)
	ptBase, _ := points.NewPointStore(dbBase, elBase, tk, nil, plainHist, 64)
	dposBase, _ := NewLegacyDposV1(elBase, ptBase, tk, nil, backerFullScanOracle{}, plainHist)

	// 1. Finished Epoch 0 (older than undoWindow=4 -> steps HistoricalStepper across all 6 ticks!):
	//    MUST match baseline oracle 100% across every pillar and backer AND populate LRU cache!
	gotEp0, err := dposFast.GetPillarDelegationsByEpoch(msLive, 0)
	if err != nil || gotEp0 == nil {
		t.Fatalf("dposFast.GetPillarDelegationsByEpoch(0) = (%v, %v)", gotEp0, err)
	}
	wantEp0, err := dposBase.GetPillarDelegationsByEpoch(msLive, 0)
	if err != nil || wantEp0 == nil {
		t.Fatalf("dposBase.GetPillarDelegationsByEpoch(0) = (%v, %v)", wantEp0, err)
	}
	assertEpochDelegationsIdentical(t, "finished-epoch-0", gotEp0, wantEp0)
	if dposFast.EpochDelegationsCacheLen() != 1 {
		t.Fatalf("EpochDelegationsCacheLen after finished epoch 0 = %d, want 1", dposFast.EpochDelegationsCacheLen())
	}

	// Mutate caller's returned map and re-query -> LRU cache MUST return uncorrupted deep clone!
	gotEp0["alpha"].Weight = common.FromUint64(999_999_999)
	gotEp0["alpha"].Backers[pA.backer] = common.FromUint64(888_888_888)
	gotEp0Cached, err := dposFast.GetPillarDelegationsByEpoch(msLive, 0)
	if err != nil {
		t.Fatalf("cached GetPillarDelegationsByEpoch(0): %v", err)
	}
	assertEpochDelegationsIdentical(t, "cached-deep-clone-epoch-0", gotEp0Cached, wantEp0)

	// 2. Unfinished Epoch 1 (within undoWindow=4 -> hits DelegationIndex RAM undo lookup!):
	//    MUST match baseline oracle 100% AND MUST NOT be cached in EpochDelegationsCache!
	gotEp1, err := dposFast.GetPillarDelegationsByEpoch(msLive, 1)
	if err != nil || gotEp1 == nil {
		t.Fatalf("dposFast.GetPillarDelegationsByEpoch(1) = (%v, %v)", gotEp1, err)
	}
	wantEp1, err := dposBase.GetPillarDelegationsByEpoch(msLive, 1)
	if err != nil || wantEp1 == nil {
		t.Fatalf("dposBase.GetPillarDelegationsByEpoch(1) = (%v, %v)", wantEp1, err)
	}
	assertEpochDelegationsIdentical(t, "unfinished-epoch-1", gotEp1, wantEp1)
	if dposFast.EpochDelegationsCacheLen() != 1 {
		t.Fatalf("unfinished epoch 1 polluted EpochDelegationsCacheLen = %d, want 1", dposFast.EpochDelegationsCacheLen())
	}

	// 3. Reorg changing Epoch 0's lastEndBlockHash invalidates the cached entry automatically!
	if err := mp.RollbackTo(14); err != nil {
		t.Fatalf("RollbackTo(14): %v", err)
	}
	parent14, rel14 := mp.GetFrontierMomentumStore()
	m14, _ := parent14.Frontier()
	rel14()
	prevFork := m14.Hash
	for h := uint64(15); h <= 16; h++ {
		pFork := storage.NewPatch()
		if h == 15 {
			putZnn(pFork, pA.backer, 9_999)
		}
		mFork := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			Height:          h,
			PreviousHash:    prevFork,
			TimestampUnix:   T0 + (h-1)*120 + 5, // h=15 at T0+1685 (new endBlock of Epoch 0!), h=16 at T0+1805 (finishes Epoch 0!)
			PublicKey:       append([]byte(nil), pB.pub...),
		}
		mFork.Hash = mFork.ComputeHash()
		if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: mFork},
			Changes:  pFork,
		}); err != nil {
			t.Fatalf("Add fork(%d): %v", h, err)
		}
		prevFork = mFork.Hash
	}
	msFork, relFork := mp.GetFrontierMomentumStore()
	defer relFork()
	gotFork0, err := dposFast.GetPillarDelegationsByEpoch(msFork, 0)
	if err != nil {
		t.Fatalf("post-reorg dposFast.GetPillarDelegationsByEpoch(0): %v", err)
	}
	wantFork0, err := dposBase.GetPillarDelegationsByEpoch(msFork, 0)
	if err != nil {
		t.Fatalf("post-reorg dposBase.GetPillarDelegationsByEpoch(0): %v", err)
	}
	assertEpochDelegationsIdentical(t, "post-reorg-epoch-0", gotFork0, wantFork0)
	if dposFast.EpochDelegationsCacheLen() != 2 {
		t.Fatalf("EpochDelegationsCacheLen after fork = %d, want 2 (distinct endBlockHash key)", dposFast.EpochDelegationsCacheLen())
	}
}

type backerFullScanOracle struct{}

func (backerFullScanOracle) ComputePillarBackers(ms *chain.MomentumStore, pillarName string) (map[types.Address]common.Uint256, error) {
	return chain.ComputePillarBackersFullScan(ms, pillarName)
}
