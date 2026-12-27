package points

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/codec/proto"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func testHash(id uint64) types.Hash {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], id)
	return types.NewHash(b[:])
}

func testPillarKey(seedByte byte) (ed25519.PublicKey, types.Address) {
	var seed [32]byte
	seed[0] = seedByte
	seed[31] = 0x55
	priv := ed25519.NewKeyFromSeed(seed[:])
	pub := priv.Public().(ed25519.PublicKey)
	return pub, types.PubKeyToAddress(pub)
}

type testPillarInit struct {
	name   string
	pub    ed25519.PublicKey
	addr   types.Address
	weight uint64
}

type testMomentumSpec struct {
	tsUnix        uint64
	pub           ed25519.PublicKey
	salt          byte
	weightUpdates map[int]uint64 // optional pillar index -> new backer ZNN balance at this height
}

func buildTestChainPool(
	t *testing.T,
	genesisTs uint64,
	pillars []testPillarInit,
	momentums []testMomentumSpec,
) (*chain.MomentumPool, *chain.MomentumStore, func()) {
	t.Helper()

	nomKV := storage.NewMemEngine()
	vs, err := storage.NewVersionedStore(nomKV, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore: vs,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}

	backers := make([]types.Address, len(pillars))
	for idx := range pillars {
		backers[idx][0] = 0x00
		backers[idx][1] = 0xee
		binary.BigEndian.PutUint64(backers[idx][12:20], uint64(idx+1))
	}

	var prevHash types.Hash
	for i, spec := range momentums {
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
			for idx, p := range pillars {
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
					t.Fatalf("PillarInfoRecord.EncodeABI: %v", err)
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
				dKey = append(dKey, backers[idx][:]...)
				patch.Put(dKey, encD)

				zKey := make([]byte, 0, 21)
				zKey = append(zKey, chain.PrefixMomentumZnnBalance)
				zKey = append(zKey, backers[idx][:]...)
				b32 := common.FromUint64(p.weight).ToBytes32()
				patch.Put(zKey, b32[:])
			}
		}

		for idx, newWeight := range spec.weightUpdates {
			zKey := make([]byte, 0, 21)
			zKey = append(zKey, chain.PrefixMomentumZnnBalance)
			zKey = append(zKey, backers[idx][:]...)
			b32 := common.FromUint64(newWeight).ToBytes32()
			patch.Put(zKey, b32[:])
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
// 1. ProducerDetailProto fixed32 Wire Type 5 & ConsensusPointProto Codec Tests
// -----------------------------------------------------------------------------

func TestProducerDetailFixed32WireType5AndConsensusPointCodec(t *testing.T) {
	det := ProducerDetail{
		Name:        "pillar-alpha",
		FactualNum:  0x11223344,
		ExpectedNum: 0x55667788,
		Weight:      common.FromUint64(0x010203),
	}
	raw := EncodeProducerDetailProto(det)

	// Explicitly verify wire type 5 tags:
	//   tag 2 (factualNum):  (2<<3)|5 = 0x15 followed by 4-byte LE 0x44, 0x33, 0x22, 0x11
	//   tag 3 (expectedNum): (3<<3)|5 = 0x1d followed by 4-byte LE 0x88, 0x77, 0x66, 0x55
	wantFactual := []byte{0x15, 0x44, 0x33, 0x22, 0x11}
	wantExpected := []byte{0x1d, 0x88, 0x77, 0x66, 0x55}
	if !bytes.Contains(raw, wantFactual) {
		t.Fatalf("ProducerDetailProto missing fixed32 tag 0x15 LE payload: got %x", raw)
	}
	if !bytes.Contains(raw, wantExpected) {
		t.Fatalf("ProducerDetailProto missing fixed32 tag 0x1d LE payload: got %x", raw)
	}

	// Reject varint (wire type 0) masquerading as factualNum or expectedNum.
	badVarintFactual := proto.AppendTagVarint(nil, 2, 7)
	if _, err := DecodeProducerDetailProto(badVarintFactual); !errors.Is(err, ErrCorruptConsensusPoint) {
		t.Fatalf("varint factualNum err = %v, want ErrCorruptConsensusPoint", err)
	}
	badVarintExpected := proto.AppendTagVarint(nil, 3, 7)
	if _, err := DecodeProducerDetailProto(badVarintExpected); !errors.Is(err, ErrCorruptConsensusPoint) {
		t.Fatalf("varint expectedNum err = %v, want ErrCorruptConsensusPoint", err)
	}

	// Round-trip full ConsensusPointProto (including zero-weight omission and deterministic ordering).
	pt := &ConsensusPoint{
		PrevHash:    testHash(10),
		EndHash:     testHash(20),
		TotalWeight: common.FromUint64(500),
		Content: map[string]*ProducerDetail{
			"zeta":  {Name: "zeta", FactualNum: 0, ExpectedNum: 5, Weight: common.ZeroUint256()},
			"alpha": {Name: "alpha", FactualNum: 12, ExpectedNum: 15, Weight: common.FromUint64(500)},
		},
	}
	enc1 := EncodeConsensusPointProto(pt)
	enc2 := EncodeConsensusPointProto(pt)
	if !bytes.Equal(enc1, enc2) {
		t.Fatal("EncodeConsensusPointProto was not deterministic across repeated encodings")
	}

	dec, err := DecodeConsensusPointProto(enc1)
	if err != nil {
		t.Fatalf("DecodeConsensusPointProto: %v", err)
	}
	if dec.PrevHash != pt.PrevHash || dec.EndHash != pt.EndHash || dec.TotalWeight != pt.TotalWeight {
		t.Fatalf("decoded header mismatch: got %+v, want %+v", dec, pt)
	}
	if len(dec.Content) != 2 || *dec.Content["alpha"] != *pt.Content["alpha"] || *dec.Content["zeta"] != *pt.Content["zeta"] {
		t.Fatalf("decoded content mismatch: got %+v", dec.Content)
	}
}

// -----------------------------------------------------------------------------
// 2. LeftAppend Associativity & Broken Hash-Chain Rejection
// -----------------------------------------------------------------------------

func TestLeftAppendAssociativityAndContiguity(t *testing.T) {
	h0, h1, h2, h3 := testHash(0), testHash(1), testHash(2), testHash(3)
	a := &ConsensusPoint{
		PrevHash: h0, EndHash: h1, TotalWeight: common.FromUint64(100),
		Content: map[string]*ProducerDetail{
			"p1": {Name: "p1", FactualNum: 3, ExpectedNum: 5, Weight: common.FromUint64(100)},
		},
	}
	b := &ConsensusPoint{
		PrevHash: h1, EndHash: h2, TotalWeight: common.FromUint64(250),
		Content: map[string]*ProducerDetail{
			"p1": {Name: "p1", FactualNum: 4, ExpectedNum: 6, Weight: common.FromUint64(150)},
			"p2": {Name: "p2", FactualNum: 1, ExpectedNum: 2, Weight: common.FromUint64(100)},
		},
	}
	c := &ConsensusPoint{
		PrevHash: h2, EndHash: h3, TotalWeight: common.FromUint64(200),
		Content: map[string]*ProducerDetail{
			"p2": {Name: "p2", FactualNum: 2, ExpectedNum: 3, Weight: common.FromUint64(200)},
		},
	}

	cb, err := LeftAppend(c, b)
	if err != nil {
		t.Fatalf("LeftAppend(c, b): %v", err)
	}
	leftAssoc, err := LeftAppend(cb, a)
	if err != nil {
		t.Fatalf("LeftAppend(cb, a): %v", err)
	}

	ba, err := LeftAppend(b, a)
	if err != nil {
		t.Fatalf("LeftAppend(b, a): %v", err)
	}
	rightAssoc, err := LeftAppend(c, ba)
	if err != nil {
		t.Fatalf("LeftAppend(c, ba): %v", err)
	}

	if !bytes.Equal(EncodeConsensusPointProto(leftAssoc), EncodeConsensusPointProto(rightAssoc)) {
		t.Fatal("LeftAppend associativity violated")
	}
	if leftAssoc.PrevHash != h0 || leftAssoc.EndHash != h3 || leftAssoc.TotalWeight != common.FromUint64(550) {
		t.Fatalf("unexpected merged point: %+v", leftAssoc)
	}
	if leftAssoc.Content["p1"].FactualNum != 7 || leftAssoc.Content["p1"].ExpectedNum != 11 || leftAssoc.Content["p1"].Weight != common.FromUint64(250) {
		t.Fatalf("unexpected merged p1: %+v", leftAssoc.Content["p1"])
	}

	if _, err := LeftAppend(c, a); !errors.Is(err, ErrPointHashChainBroken) {
		t.Fatalf("discontinuous LeftAppend err = %v, want ErrPointHashChainBroken", err)
	}
}

// -----------------------------------------------------------------------------
// 3. Historical Proof-Block Isolation, Fail-Closed histStores==nil, Future Ticks,
//    Empty Stalled Past Ticks, Reorg Invalidation, and Partial-Epoch TruncDiv
// -----------------------------------------------------------------------------

func TestHistoricalProofStoreIsolationAndFailClosedWithoutResolver(t *testing.T) {
	const T0 uint64 = 1_700_000_000
	tk := election.Ticker{
		GenesisTs:     T0,
		TickDuration:  300,
		BlockTime:     10,
		NodeCount:     30,
		RandCount:     15,
		EpochDuration: 1200, // 4 ticks per epoch
	}

	pubA, addrA := testPillarKey(1)
	pubB, addrB := testPillarKey(2)
	pillars := []testPillarInit{
		{name: "pillar-A", pub: pubA, addr: addrA, weight: 101},
		{name: "pillar-B", pub: pubB, addr: addrB, weight: 50},
	}

	// Mutate pillar-A's ZNN balance AFTER height 1:
	//   h=1 (T0):     weight(A)=101 (proofBlock for ticks 0 and 1!)
	//   h=2 (T0+100): weight(A)=103 (proofBlock for tick 2!)
	//   h=3 (T0+350): weight(A)=999 (in tick 1; marks tick 0 FINISHED!)
	//   h=4 (T0+650): weight(A)=999 (in tick 2; tick 0 & 1 FINISHED, tick 2 UNFINISHED, tick 3 UNSTARTED!)
	moms := []testMomentumSpec{
		{tsUnix: T0, pub: pubA, salt: 1},
		{tsUnix: T0 + 100, pub: pubB, salt: 2, weightUpdates: map[int]uint64{0: 103}},
		{tsUnix: T0 + 350, pub: pubA, salt: 3, weightUpdates: map[int]uint64{0: 999}},
		{tsUnix: T0 + 650, pub: pubA, salt: 4},
	}

	mp, ms, cleanup := buildTestChainPool(t, T0, pillars, moms)
	defer cleanup()

	// (a) Fail-closed when histStores == nil and proofHH != msHH (MUST NOT poison [0x0a]!).
	consDBNoHist := storage.NewMemEngine()
	defer consDBNoHist.Close()
	elNoHist, _ := election.NewElectionStore(consDBNoHist, 16)
	psNoHist, err := NewPointStore(consDBNoHist, elNoHist, tk, mp.DelegationIndex(), nil, 16)
	if err != nil {
		t.Fatalf("NewPointStore(no hist): %v", err)
	}
	if _, _, err := psNoHist.ResolveElection(ms, 0); !errors.Is(err, ErrHistoricalStoreUnavailable) {
		t.Fatalf("ResolveElection(0) without histStores err = %v, want ErrHistoricalStoreUnavailable", err)
	}
	if _, err := psNoHist.GetPeriodPoint(ms, 0); !errors.Is(err, ErrHistoricalStoreUnavailable) {
		t.Fatalf("GetPeriodPoint(0) without histStores err = %v, want ErrHistoricalStoreUnavailable", err)
	}
	if _, err := psNoHist.GetCompoundPoint(ms, 0); !errors.Is(err, ErrHistoricalStoreUnavailable) {
		t.Fatalf("GetCompoundPoint(0) without histStores err = %v, want ErrHistoricalStoreUnavailable", err)
	}
	h1Mom, _ := ms.ByHeight(1)
	if _, found, err := elNoHist.Get(h1Mom.Hash); err != nil || found {
		t.Fatalf("failed ResolveElection poisoned [0x0a]: found=%v err=%v", found, err)
	}

	// (b) With histStores = mp (real MomentumPool), ResolveElection / GetPeriodPoint /
	//     GetCompoundPoint read proofBlock's exact historical weights (101, 101, 103 — NOT frontier 999!).
	consDB := storage.NewMemEngine()
	defer consDB.Close()
	elStore, _ := election.NewElectionStore(consDB, 16)
	ps, err := NewPointStore(consDB, elStore, tk, mp.DelegationIndex(), mp, 16)
	if err != nil {
		t.Fatalf("NewPointStore: %v", err)
	}

	p0, err := ps.GetPeriodPoint(ms, 0)
	if err != nil || p0 == nil {
		t.Fatalf("GetPeriodPoint(0) = (%v, %v)", p0, err)
	}
	if p0.Content["pillar-A"].Weight != common.FromUint64(101) {
		t.Fatalf("tick 0 read wrong weight %s, want historical h=1 weight 101 (not frontier 999)",
			p0.Content["pillar-A"].Weight.String())
	}
	p2, err := ps.GetPeriodPoint(ms, 2)
	if err != nil || p2 == nil {
		t.Fatalf("GetPeriodPoint(2) = (%v, %v)", p2, err)
	}
	if p2.Content["pillar-A"].Weight != common.FromUint64(103) {
		t.Fatalf("tick 2 read wrong weight %s, want historical h=2 weight 103 (not frontier 999)",
			p2.Content["pillar-A"].Weight.String())
	}
	// Tick 2 is UNFINISHED (frontier T0+650 < T0+900) -> MUST NOT be cached in LRU or DB!
	k2 := PeriodPointKey(2)
	if _, closer, err := consDB.Get(k2[:]); !errors.Is(err, storage.ErrNotFound) {
		if closer != nil {
			_ = closer.Close()
		}
		t.Fatalf("unfinished tick 2 MUST NOT be persisted to DB (got err=%v)", err)
	}

	// (c) Future unstarted tick (tick 3, tickStart=T0+900 > frontier T0+650) and future epochs
	//     MUST return (nil, nil) rather than fabricating zero-factual points!
	for _, futureTick := range []uint64{3, 4, 1_000_000} {
		if fp, err := ps.GetPeriodPoint(ms, futureTick); err != nil || fp != nil {
			t.Fatalf("future tick %d returned (%v, %v), want (nil, nil)", futureTick, fp, err)
		}
	}
	for _, futureEpoch := range []uint64{1, 999} {
		if fe, err := ps.GetCompoundPoint(ms, futureEpoch); err != nil || fe != nil {
			t.Fatalf("future epoch %d returned (%v, %v), want (nil, nil)", futureEpoch, fe, err)
		}
	}

	// (d) Live unfinished epoch 0 skips future tail tick 3:
	//     numPresent == 3 (ticks 0, 1, 2), ExpectedNum sum == 90 (NOT 120),
	//     pillar-A weight sum = 101 + 101 + 103 = 305 -> TruncDiv(305, 3) = 101 (NOT 305/4=76, NOT 999)!
	ep0, err := ps.GetCompoundPoint(ms, 0)
	if err != nil || ep0 == nil {
		t.Fatalf("GetCompoundPoint(0) = (%v, %v)", ep0, err)
	}
	if ps.EpochCacheLen() != 0 {
		t.Fatalf("unfinished epoch 0 polluted EpochCacheLen=%d, want 0", ps.EpochCacheLen())
	}
	ek0 := EpochPointKey(0)
	if _, closer, err := consDB.Get(ek0[:]); !errors.Is(err, storage.ErrNotFound) {
		if closer != nil {
			_ = closer.Close()
		}
		t.Fatalf("unfinished epoch 0 MUST NOT be persisted to DB (got err=%v)", err)
	}
	expSum := ep0.Content["pillar-A"].ExpectedNum + ep0.Content["pillar-B"].ExpectedNum
	if expSum != 90 {
		t.Fatalf("unfinished epoch 0 ExpectedNum sum = %d, want 90 (3 started ticks * 30)", expSum)
	}
	if ep0.Content["pillar-A"].Weight != common.FromUint64(101) || ep0.Content["pillar-B"].Weight != common.FromUint64(50) || ep0.TotalWeight != common.FromUint64(151) {
		t.Fatalf("unfinished epoch 0 TruncDiv weights wrong: A=%s B=%s total=%s",
			ep0.Content["pillar-A"].Weight.String(), ep0.Content["pillar-B"].Weight.String(), ep0.TotalWeight.String())
	}
}

func TestEmptyStalledPastTickReorgInvalidationAndConcurrency(t *testing.T) {
	const T0 uint64 = 1_700_000_000
	tk := election.Ticker{
		GenesisTs:     T0,
		TickDuration:  300,
		BlockTime:     10,
		NodeCount:     30,
		RandCount:     15,
		EpochDuration: 1500, // 5 ticks per epoch: [0..5)
	}

	pubA, addrA := testPillarKey(11)
	pubB, addrB := testPillarKey(12)
	pillars := []testPillarInit{
		{name: "pillar-A", pub: pubA, addr: addrA, weight: 100},
		{name: "pillar-B", pub: pubB, addr: addrB, weight: 50},
	}

	// Simulate an empty stalled tick 1 [T0+300, T0+600) with ZERO momentums produced,
	// followed by recovery in tick 2 and tick 5 finishing epoch 0:
	//   h=1 (T0):      tick 0 (weight A=100; proofBlock for ticks 0, 1, 2, 3)
	//   [tick 1 empty: zero momentums!]
	//   h=2 (T0+650):  tick 2 (weight A=107; proofBlock for tick 4 since T0+650 < GenProofTime(4)=T0+900!)
	//   h=3 (T0+1550): tick 5 (marks 5-tick epoch 0 FINISHED!)
	moms := []testMomentumSpec{
		{tsUnix: T0, pub: pubA, salt: 1},
		{tsUnix: T0 + 650, pub: pubB, salt: 2, weightUpdates: map[int]uint64{0: 107}},
		{tsUnix: T0 + 1550, pub: pubA, salt: 3},
	}

	mp, ms, cleanup := buildTestChainPool(t, T0, pillars, moms)
	defer cleanup()

	consDB := storage.NewMemEngine()
	defer consDB.Close()
	elStore, _ := election.NewElectionStore(consDB, 16)
	ps, err := NewPointStore(consDB, elStore, tk, mp.DelegationIndex(), mp, 16)
	if err != nil {
		t.Fatalf("NewPointStore: %v", err)
	}

	// 1. Empty stalled tick 1 in the past MUST return a contiguous zero-factual point
	//    with PrevHash == EndHash == h1.Hash and ExpectedNum == 30.
	h1, _ := ms.ByHeight(1)
	h2, _ := ms.ByHeight(2)
	p1, err := ps.GetPeriodPoint(ms, 1)
	if err != nil || p1 == nil {
		t.Fatalf("empty stalled past tick 1 = (%v, %v)", p1, err)
	}
	if p1.PrevHash != h1.Hash || p1.EndHash != h1.Hash {
		t.Fatalf("empty tick 1 hash chain mismatch: prev=%s end=%s want %s", p1.PrevHash, p1.EndHash, h1.Hash)
	}
	if p1.Content["pillar-A"].FactualNum != 0 || p1.Content["pillar-B"].FactualNum != 0 {
		t.Fatalf("empty tick 1 had non-zero factual counts: A=%d B=%d",
			p1.Content["pillar-A"].FactualNum, p1.Content["pillar-B"].FactualNum)
	}
	if p1.Content["pillar-A"].ExpectedNum+p1.Content["pillar-B"].ExpectedNum != 30 {
		t.Fatal("empty tick 1 ExpectedNum sum != 30")
	}

	// 2. Finished epoch 0 merges ticks 4 -> 3 -> 2 -> 1 (empty) -> 0 contiguously via LeftAppend:
	//    weights for pillar-A across ticks 0..4: 100, 100, 100, 100 (h1), 107 (h2)
	//    sum = 507, numPresent = 5 -> TruncDiv(507, 5) = 101!
	ep0, err := ps.GetCompoundPoint(ms, 0)
	if err != nil || ep0 == nil {
		t.Fatalf("GetCompoundPoint(0) = (%v, %v)", ep0, err)
	}
	// P3-03: genesis height 1 is excluded from tick 0 content, so epoch 0 PrevHash
	// anchors to genesisHash (h1.Hash) rather than ZeroHash.
	if ep0.PrevHash != h1.Hash || ep0.EndHash != h2.Hash {
		t.Fatalf("epoch 0 hash range = [%s -> %s], want [%s -> %s]", ep0.PrevHash, ep0.EndHash, h1.Hash, h2.Hash)
	}
	if ep0.Content["pillar-A"].Weight != common.FromUint64(101) || ep0.TotalWeight != common.FromUint64(151) {
		t.Fatalf("epoch 0 averaged weights wrong: A=%s total=%s",
			ep0.Content["pillar-A"].Weight.String(), ep0.TotalWeight.String())
	}
	if ps.EpochCacheLen() != 1 {
		t.Fatalf("finished epoch 0 EpochCacheLen = %d, want 1", ps.EpochCacheLen())
	}

	// 3. Reorg EndHash invalidation on both period point and epoch point.
	stalePeriod := p1.Clone()
	stalePeriod.EndHash = testHash(0xdeadbeef)
	stalePeriod.Content["pillar-A"].FactualNum = 777
	if err := ps.storePeriodPoint(1, stalePeriod); err != nil {
		t.Fatalf("storePeriodPoint stale: %v", err)
	}
	staleEpoch := ep0.Clone()
	staleEpoch.EndHash = testHash(0xbad00001)
	staleEpoch.TotalWeight = common.FromUint64(999_999)
	if err := ps.storeEpochPoint(0, staleEpoch); err != nil {
		t.Fatalf("storeEpochPoint stale: %v", err)
	}
	ps.ClearCaches()

	recompP1, err := ps.GetPeriodPoint(ms, 1)
	if err != nil || recompP1.EndHash != h1.Hash || recompP1.Content["pillar-A"].FactualNum != 0 {
		t.Fatalf("stale period point not invalidated: got (%+v, %v)", recompP1, err)
	}
	recompEp0, err := ps.GetCompoundPoint(ms, 0)
	if err != nil || recompEp0.EndHash != h2.Hash || recompEp0.TotalWeight != common.FromUint64(151) {
		t.Fatalf("stale epoch point not invalidated: got (%+v, %v)", recompEp0, err)
	}

	// 4. Broken hash chain in persisted period point rejected with ErrPointHashChainBroken.
	p3, err := ps.GetPeriodPoint(ms, 3)
	if err != nil || p3 == nil {
		t.Fatalf("GetPeriodPoint(3): %v", err)
	}
	brokenP3 := p3.Clone()
	brokenP3.PrevHash = testHash(0xdead1234) // preserves EndHash so load succeeds, breaks p2.EndHash == p3.PrevHash
	if err := ps.storePeriodPoint(3, brokenP3); err != nil {
		t.Fatalf("storePeriodPoint broken: %v", err)
	}
	ps.ClearCaches()
	ek0 := EpochPointKey(0)
	delBatch := consDB.NewBatch()
	_ = delBatch.Delete(ek0[:])
	_ = delBatch.Commit(false)
	_ = delBatch.Close()
	if _, err := ps.GetCompoundPoint(ms, 0); !errors.Is(err, ErrPointHashChainBroken) {
		t.Fatalf("broken period chain err = %v, want ErrPointHashChainBroken", err)
	}
	if err := ps.storePeriodPoint(3, p3); err != nil {
		t.Fatalf("restore clean tick 3: %v", err)
	}

	// 5. Concurrent -race stress across GetPeriodPoint, GetCompoundPoint, ClearCaches.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := ps.GetPeriodPoint(ms, uint64(i%4)); err != nil {
					t.Errorf("goroutine %d GetPeriodPoint: %v", id, err)
				}
				if _, err := ps.GetCompoundPoint(ms, 0); err != nil {
					t.Errorf("goroutine %d GetCompoundPoint: %v", id, err)
				}
				if i%7 == 0 {
					ps.ClearCaches()
				}
			}
		}(g)
	}
	wg.Wait()
}

type countingHistResolver struct {
	inner HistoricalStoreResolver
	calls atomic.Int64
}

func (c *countingHistResolver) GetMomentumStoreAt(hh types.HashHeight) (*chain.MomentumStore, func(), error) {
	c.calls.Add(1)
	return c.inner.GetMomentumStoreAt(hh)
}

func TestPointStoreCoalescedSyncStoreLoaderAndDelegationIndexWindowHit(t *testing.T) {
	const T0 uint64 = 1_700_000_000
	tk := election.NewTicker(T0)
	pubA, addrA := testPillarKey(11)
	pubB, addrB := testPillarKey(12)
	pillars := []testPillarInit{
		{name: "alpha", pub: pubA, addr: addrA, weight: 500},
		{name: "beta", pub: pubB, addr: addrB, weight: 300},
	}

	// Commit only height 1 (at T0) into MomentumPool; heights 2 and 3 will be uncommitted staged overlays!
	mp, _, cleanup := buildTestChainPool(t, T0, pillars, []testMomentumSpec{
		{tsUnix: T0, pub: pubA, salt: 1},
	})
	defer cleanup()

	// 1. Verify DelegationIndex window hit avoids calling histStores.GetMomentumStoreAt completely!
	mpAdv, msAdv, cleanupAdv := buildTestChainPool(t, T0, pillars, []testMomentumSpec{
		{tsUnix: T0, pub: pubA, salt: 1},
		{tsUnix: T0 + 100, pub: pubB, salt: 2, weightUpdates: map[int]uint64{0: 800}},
		{tsUnix: T0 + 400, pub: pubA, salt: 3},
	})
	defer cleanupAdv()

	counter := &countingHistResolver{inner: mpAdv}
	consDB := storage.NewMemEngine()
	defer consDB.Close()
	elStore, _ := election.NewElectionStore(consDB, 16)
	psFast, err := NewPointStore(consDB, elStore, tk, mpAdv.DelegationIndex(), counter, 16)
	if err != nil {
		t.Fatalf("NewPointStore: %v", err)
	}
	ed2, proof2, err := psFast.ResolveElection(msAdv, 2)
	if err != nil || ed2 == nil || proof2 == nil || proof2.Height != 2 {
		t.Fatalf("ResolveElection(2) = (%v, %v, %v)", ed2, proof2, err)
	}
	if counter.calls.Load() != 0 {
		t.Fatalf("DelegationIndex window hit still called GetMomentumStoreAt %d times, want 0", counter.calls.Load())
	}

	// 2. Stage-4 coalesced sync simulation ([CRIT-01]):
	//    Stage height 2 (T0+150, weight(alpha)=900) and height 3 (T0+620) in an uncommitted
	//    FlatOverlay BEFORE BatchCommitter.Commit so mp.GetMomentumStoreAt(h=2) returns ErrMomentumNotFound!
	baseMS, relBase := mp.GetFrontierMomentumStore()
	defer relBase()

	backerA := types.Address{0x00, 0xee}
	binary.BigEndian.PutUint64(backerA[12:20], 1)

	makeStagedStore := func(moms []*nom.Momentum, alphaW uint64) *chain.MomentumStore {
		tmpEng := storage.NewMemEngine()
		t.Cleanup(func() { _ = tmpEng.Close() })
		tmpVS, err := storage.NewVersionedStore(tmpEng, storage.DefaultVersionedOptions())
		if err != nil {
			t.Fatalf("NewVersionedStore: %v", err)
		}
		t.Cleanup(func() { _ = tmpVS.Close() })

		ov := storage.NewFlatOverlay(nil, nil, nil)
		wMS := chain.NewMomentumStoreOverlay(ov, nil, nil)
		// Copy genesis pillars & delegations from baseMS.
		for idx, p := range pillars {
			rec := chain.PillarInfoRecord{
				Name:                  p.name,
				BlockProducingAddress: p.addr,
				RewardWithdrawAddress: p.addr,
				StakeAddress:          p.addr,
				Amount:                common.FromUint64(1_500_000_000_000),
				RegistrationTime:      int64(T0),
			}
			encP, _ := rec.EncodeABI()
			pk := chain.NomPillarInfoKey(p.name)
			ov.Put(pk[:], encP)

			var bAddr types.Address
			bAddr[0] = 0x00
			bAddr[1] = 0xee
			binary.BigEndian.PutUint64(bAddr[12:20], uint64(idx+1))
			encD, _ := chain.EncodeDelegationInfo(p.name)
			dk := chain.NomDelegationInfoKey(bAddr)
			ov.Put(dk[:], encD)
			w := p.weight
			if idx == 0 {
				w = alphaW
			}
			_ = wMS.SetZnnBalance(bAddr, common.FromUint64(w))
		}
		for _, m := range moms {
			_ = wMS.SetFrontier(m)
		}
		last := moms[len(moms)-1]
		if err := tmpVS.Add(1, last.Hash, wMS.FullChanges()); err != nil {
			t.Fatalf("tmpVS.Add: %v", err)
		}
		v := tmpVS.AcquireView()
		t.Cleanup(v.Release)
		return chain.NewMomentumStoreReader(v, nil, nil, nil)
	}

	h1Mom, _ := baseMS.ByHeight(1)
	m2Staged := &nom.Momentum{Version: 1, ChainIdentifier: 1, Height: 2, PreviousHash: h1Mom.Hash, TimestampUnix: T0 + 150, PublicKey: pubB}
	m2Staged.Hash = m2Staged.ComputeHash()
	m3Staged := &nom.Momentum{Version: 1, ChainIdentifier: 1, Height: 3, PreviousHash: m2Staged.Hash, TimestampUnix: T0 + 620, PublicKey: pubA}
	m3Staged.Hash = m3Staged.ComputeHash()

	stagedH2 := makeStagedStore([]*nom.Momentum{h1Mom, m2Staged}, 900)
	stagedParent := makeStagedStore([]*nom.Momentum{h1Mom, m2Staged, m3Staged}, 1200)

	// Confirm mp.GetMomentumStoreAt(m2Staged) fails with ErrMomentumNotFound before commit.
	if _, _, err := mp.GetMomentumStoreAt(m2Staged.Identifier()); !errors.Is(err, chain.ErrMomentumNotFound) {
		t.Fatalf("expected uncommitted m2Staged to be absent from mp, got %v", err)
	}

	loaderReleased := false
	stagedParent.SetStoreLoader(func(hh types.HashHeight) (*chain.MomentumStore, func(), error) {
		if hh == m2Staged.Identifier() {
			return stagedH2, func() { loaderReleased = true }, nil
		}
		return mp.GetMomentumStoreAt(hh)
	})

	consDBSync := storage.NewMemEngine()
	defer consDBSync.Close()
	elSync, _ := election.NewElectionStore(consDBSync, 16)
	psSync, _ := NewPointStore(consDBSync, elSync, tk, mp.DelegationIndex(), mp, 16)

	// Tick 2 has GenProofTime(2) = T0 + 300 -> proofBlock is uncommitted m2Staged (height 2, alpha=900, NOT frontier 1200)!
	pt2, err := psSync.GetPeriodPoint(stagedParent, 2)
	if err != nil || pt2 == nil {
		t.Fatalf("Stage-4 GetPeriodPoint(2) via SetStoreLoader failed: (%v, %v)", pt2, err)
	}
	if pt2.Content["alpha"].Weight != common.FromUint64(900) {
		t.Fatalf("Stage-4 proofBlock weight(alpha) = %s, want 900", pt2.Content["alpha"].Weight.String())
	}
	if !loaderReleased {
		t.Fatal("staged storeLoader release function was not invoked")
	}
}
