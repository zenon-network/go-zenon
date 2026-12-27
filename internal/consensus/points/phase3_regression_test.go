package points

import (
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// TestPhase3_P303_Tick0ExcludesGenesisHeight1 verifies P3-03:
// Genesis momentum (height 1) is excluded from tick 0's period point content so
// tick 0's PrevHash anchors to genesisHash (NOT ZeroHash) and genesis is not
// counted as a produced momentum in tick 0.
func TestPhase3_P303_Tick0ExcludesGenesisHeight1(t *testing.T) {
	const T0 uint64 = 1_700_000_000
	tk := election.Ticker{
		GenesisTs:     T0,
		TickDuration:  300,
		BlockTime:     10,
		NodeCount:     30,
		RandCount:     15,
		EpochDuration: 600,
	}

	pubA, addrA := testPillarKey(1)
	pubB, addrB := testPillarKey(2)
	pA := testPillarInit{name: "alpha", pub: pubA, addr: addrA, weight: 100}
	pB := testPillarInit{name: "beta", pub: pubB, addr: addrB, weight: 50}
	moms := []testMomentumSpec{
		{tsUnix: T0, pub: pA.pub, salt: 1},       // h=1: genesis (MUST be excluded from tick 0 content!)
		{tsUnix: T0 + 10, pub: pA.pub, salt: 2},  // h=2: tick 0 produced by alpha
		{tsUnix: T0 + 20, pub: pB.pub, salt: 3},  // h=3: tick 0 produced by beta
		{tsUnix: T0 + 300, pub: pA.pub, salt: 4}, // h=4: tick 1 (closes tick 0)
	}

	mp, ms, cleanup := buildTestChainPool(t, T0, []testPillarInit{pA, pB}, moms)
	defer cleanup()

	consDB := storage.NewMemEngine()
	defer consDB.Close()
	elStore, err := election.NewElectionStore(consDB, 16)
	if err != nil {
		t.Fatalf("NewElectionStore: %v", err)
	}
	ps, err := NewPointStore(consDB, elStore, tk, mp.DelegationIndex(), mp, 16)
	if err != nil {
		t.Fatalf("NewPointStore: %v", err)
	}

	h1, _ := ms.ByHeight(1)
	h3, _ := ms.ByHeight(3)
	p0, err := ps.GetPeriodPoint(ms, 0)
	if err != nil || p0 == nil {
		t.Fatalf("GetPeriodPoint(0) = (%v, %v)", p0, err)
	}
	if p0.PrevHash != h1.Hash {
		t.Fatalf("tick 0 PrevHash = %s, want genesisHash %s (not ZeroHash)", p0.PrevHash, h1.Hash)
	}
	if p0.EndHash != h3.Hash {
		t.Fatalf("tick 0 EndHash = %s, want h3.Hash %s", p0.EndHash, h3.Hash)
	}
	if p0.Content["alpha"].FactualNum != 1 || p0.Content["beta"].FactualNum != 1 {
		t.Fatalf("tick 0 factual counts = (alpha=%d, beta=%d), want (1, 1) excluding genesis h=1",
			p0.Content["alpha"].FactualNum, p0.Content["beta"].FactualNum)
	}
	if p0.TotalWeight != common.FromUint64(150) {
		t.Fatalf("tick 0 TotalWeight = %s, want 150", p0.TotalWeight.String())
	}

	// Verify when tick 0 ONLY contains genesis height 1 (no height > 1 blocks yet),
	// PrevHash == EndHash == genesisHash and FactualNum == 0.
	mpOnlyGen, msOnlyGen, cleanupGen := buildTestChainPool(t, T0, []testPillarInit{pA}, []testMomentumSpec{
		{tsUnix: T0, pub: pA.pub, salt: 11},
	})
	defer cleanupGen()
	consDB2 := storage.NewMemEngine()
	defer consDB2.Close()
	el2, _ := election.NewElectionStore(consDB2, 8)
	ps2, _ := NewPointStore(consDB2, el2, tk, mpOnlyGen.DelegationIndex(), mpOnlyGen, 8)
	g1, _ := msOnlyGen.ByHeight(1)
	pg0, err := ps2.GetPeriodPoint(msOnlyGen, 0)
	if err != nil || pg0 == nil {
		t.Fatalf("genesis-only GetPeriodPoint(0) = (%v, %v)", pg0, err)
	}
	if pg0.PrevHash != g1.Hash || pg0.EndHash != g1.Hash || pg0.PrevHash == types.ZeroHash {
		t.Fatalf("genesis-only tick 0 hashes = [%s -> %s], want [%s -> %s]", pg0.PrevHash, pg0.EndHash, g1.Hash, g1.Hash)
	}
	if pg0.Content["alpha"].FactualNum != 0 {
		t.Fatalf("genesis-only tick 0 FactualNum = %d, want 0", pg0.Content["alpha"].FactualNum)
	}
}
