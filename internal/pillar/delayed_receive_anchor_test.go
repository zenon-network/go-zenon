package pillar

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/accelerator"
	pillarcontract "github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

// Issue #74 / LUP-225: an embedded ContractReceive executes at the momentum
// that confirmed its send (MomentumAcknowledged), exactly like go-zenon's
// Supervisor.newEmbeddedBlockContext (GetMomentumStore(block.MomentumAcknowledged)).
// When that momentum is below the pillar's build parent, every cross-account
// MomentumStore read (here: Accelerator.VoteByName reading PillarContract) MUST
// see the acknowledged snapshot, not the newer frontier.
//
// The scenario below makes the two snapshots disagree:
//
//	h2: voter funded, AcceleratorSpork active, votable project id, pillar
//	    "AnchorPillar" ACTIVE with StakeAddress == voter.
//	h3: two VoteByName(id, "AnchorPillar") sends from voter to Accelerator are
//	    confirmed (=> both receives acknowledge h3).
//	h4: "AnchorPillar" is REVOKED (frontier / build parent).
//
// Under go-zenon semantics both receives succeed (pillar active at h3). Executed
// against h4 they roll back (pillar revoked), which is the LUP-225 divergence.

const delayedVotePillarName = "AnchorPillar"

type delayedVoteScenario struct {
	tl        *testLedger
	voter     *wallet.KeyPair
	projectID types.Hash
	sendMA    types.HashHeight // h3: momentum confirming both VoteByName sends
	parent    types.HashHeight // h4: frontier after the pillar was revoked
}

func putContractStorage(p *storage.Patch, addr types.Address, key, value []byte) {
	pref := chain.AccountStorePrefix(addr)
	full := make([]byte, 0, len(pref)+1+len(key))
	full = append(full, pref[:]...)
	full = append(full, chain.PrefixAccountContractStorage)
	full = append(full, key...)
	p.Put(full, value)
}

func (tl *testLedger) putPillarInfo(p *storage.Patch, info pillarcontract.PillarInfo) {
	tl.t.Helper()
	packed, err := pillarcontract.ABI().PackVariable(
		"pillarInfo",
		info.Name,
		info.BlockProducingAddress,
		info.RewardWithdrawAddress,
		info.StakeAddress,
		info.Amount,
		info.RegistrationTime,
		info.RevokeTime,
		info.GiveBlockRewardPercentage,
		info.GiveDelegateRewardPercentage,
		info.PillarType,
	)
	if err != nil {
		tl.t.Fatalf("PackVariable pillarInfo: %v", err)
	}
	k := pillarcontract.PillarInfoKey(info.Name)
	putContractStorage(p, types.PillarContract, k[:], packed)
}

func newDelayedVoteScenario(t *testing.T) *delayedVoteScenario {
	t.Helper()
	const genesisTs = uint64(1_700_000_000)
	tl := newTestLedger(t, nil, genesisTs)

	voter := testKeyPair(t, 0x74)
	projectID := types.Hash{0x74, 0x22, 0x5a}
	qsrLarge, _ := common.FromUint64(500).Mul(tl.params.Config().OneCoin)
	pillarInfo := pillarcontract.PillarInfo{
		Name:                  delayedVotePillarName,
		BlockProducingAddress: testUserAddr(0x75),
		RewardWithdrawAddress: voter.Address,
		StakeAddress:          voter.Address,
		Amount:                common.FromUint64(1_500_000_000_000),
		RegistrationTime:      int64(genesisTs),
		PillarType:            pillarcontract.PillarTypeNormal,
	}

	// h2: funding, AcceleratorSpork, votable project id and an ACTIVE pillar.
	tl.commitStatePatch(genesisTs+10, false, 0, 0, func(p *storage.Patch) {
		tl.putBalance(p, voter.Address, types.QsrTokenStandard, qsrLarge)
		tl.putFusedQsr(p, voter.Address, qsrLarge)
		tl.putActiveSpork(p, types.AcceleratorSpork, "accelerator", 0)
		votable, err := abi_common.CommonABI().PackVariable("votableHash", true)
		if err != nil {
			t.Fatalf("PackVariable votableHash: %v", err)
		}
		vk := abi_common.VotableHashKey(projectID)
		putContractStorage(p, types.AcceleratorContract, vk[:], votable)
		tl.putPillarInfo(p, pillarInfo)
	})

	// h3: confirm two VoteByName sends (the second receive is chained on the
	// first one's uncommitted state by the AutoReceiver).
	accelMask := common.SporkVariantKey(true, false, false, false, false)
	for _, vote := range []uint8{accelerator.VoteYes, accelerator.VoteNo} {
		data, err := accelerator.ABI().PackMethod("VoteByName", projectID, delayedVotePillarName, vote)
		if err != nil {
			t.Fatalf("PackMethod VoteByName: %v", err)
		}
		base, err := pow.GetBasePlasmaForAccountBlock(&nom.AccountBlock{
			BlockType: nom.BlockTypeUserSend,
			Address:   voter.Address,
			ToAddress: types.AcceleratorContract,
			Data:      data,
		}, accelMask)
		if err != nil {
			t.Fatalf("GetBasePlasmaForAccountBlock(VoteByName): %v", err)
		}
		tl.signAndPoolUserSend(voter, types.AcceleratorContract, types.ZnnTokenStandard, common.ZeroUint256(), data, base, types.ZeroHashHeight)
	}
	cs := NewContentSelector(ContentSelectorConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		MomentumVM:   tl.mvm,
		Params:       tl.params,
	})
	tl.mp.AcquireInsert()
	res3, err := cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
		SlotStartTime: time.Unix(int64(genesisTs+20), 0).UTC(),
		ProducerKey:   tl.producer,
		NowUnix:       genesisTs + 20,
	})
	if err != nil {
		tl.mp.ReleaseInsert()
		t.Fatalf("build h3 with VoteByName sends: %v", err)
	}
	if got := len(res3.Tx.Detailed.AccountBlocks); got != 2 {
		tl.mp.ReleaseInsert()
		t.Fatalf("h3 confirmed %d blocks, want 2 VoteByName sends", got)
	}
	ev3, err := tl.mp.AddMomentumTransactionDeferred(res3.Tx)
	tl.mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("commit h3: %v", err)
	}
	ev3.Notify()
	sendMA := res3.Tx.Detailed.Momentum.Identifier()

	// h4: revoke the pillar so the frontier disagrees with the acknowledged h3.
	revoked := pillarInfo
	revoked.RevokeTime = int64(genesisTs + 30)
	m4 := tl.commitStatePatch(genesisTs+30, false, 0, 0, func(p *storage.Patch) {
		tl.putPillarInfo(p, revoked)
	})

	return &delayedVoteScenario{
		tl:        tl,
		voter:     voter,
		projectID: projectID,
		sendMA:    sendMA,
		parent:    m4.Identifier(),
	}
}

func receiveStatus(t *testing.T, b *nom.AccountBlock) uint64 {
	t.Helper()
	if b == nil || len(b.Data) != 8 {
		t.Fatalf("ContractReceive has malformed status data: %+v", b)
	}
	return binary.BigEndian.Uint64(b.Data)
}

func (s *delayedVoteScenario) assertAnchoredVoteReceives(t *testing.T, label string, blocks []*nom.AccountBlock) {
	t.Helper()
	var receives []*nom.AccountBlock
	for _, b := range blocks {
		if b != nil && b.Address == types.AcceleratorContract && b.BlockType == nom.BlockTypeContractReceive {
			receives = append(receives, b)
		}
	}
	if len(receives) != 2 {
		t.Fatalf("%s: got %d Accelerator ContractReceives, want 2", label, len(receives))
	}
	for i, r := range receives {
		if r.Height != uint64(i+1) {
			t.Fatalf("%s: receive[%d].Height = %d, want %d", label, i, r.Height, i+1)
		}
		if r.MomentumAcknowledged != s.sendMA {
			t.Fatalf("%s: receive[%d].MomentumAcknowledged = %v, want send confirmation %v", label, i, r.MomentumAcknowledged, s.sendMA)
		}
		// be_u64(1) == method succeeded (pillar active at h3); be_u64(2) == rollback
		// (pillar read from the revoked h4 frontier instead).
		if st := receiveStatus(t, r); st != 1 {
			t.Fatalf("%s: receive[%d] (height %d) status = %d, want 1: VoteByName executed against frontier %v instead of acknowledged momentum %v",
				label, i, r.Height, st, s.parent, s.sendMA)
		}
	}
}

// TestAutoReceiver_ChainedDelayedReceiveUsesAcknowledgedMomentum covers the
// chained AutoReceiver path (GenerateEmbeddedReceive directly on top of an
// uncommitted receive) as wired in production (no explicit StoreLoader).
func TestAutoReceiver_ChainedDelayedReceiveUsesAcknowledgedMomentum(t *testing.T) {
	s := newDelayedVoteScenario(t)
	tl := s.tl

	ar, err := NewAutoReceiver(AutoReceiverConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		Supervisor:   tl.sup,
	})
	if err != nil {
		t.Fatalf("NewAutoReceiver: %v", err)
	}
	generated, err := ar.GenerateRoundRobin(context.Background(), 10)
	if err != nil {
		t.Fatalf("GenerateRoundRobin: %v", err)
	}
	s.assertAnchoredVoteReceives(t, "AutoReceiver", generated)

	// Every generated receive must also pass the anchored peer/admission path
	// (Supervisor.ApplyBlock over a pool-backed verifier context), otherwise the
	// gossiped block is rejected by honest peers as an AutoReceiveMismatch.
	ms, rel := tl.mp.GetFrontierMomentumStore()
	defer rel()
	vctx := verifier.NewStoreContext(ms, tl.mp, tl.ap, tl.params)
	for _, b := range generated {
		if _, err := tl.sup.ApplyBlock(vctx, b, supervisor.ApplyOptions{
			ContractReceiveRules: true,
			External:             true,
			MomentumStore:        ms,
		}); err != nil {
			t.Fatalf("anchored re-validation of receive height %d: %v", b.Height, err)
		}
	}
}

// TestPillarWorker_ProduceSlotAnchorsDelayedEmbeddedReceives drives the full
// production wiring (NewPillarWorker exactly as internal/node builds it, with no
// StoreLoader) through ProduceSlot: AutoReceiver (direct + chained) followed by
// ContentSelector.SelectAndBuildMomentum -> MomentumVM.ApplyMomentum.
func TestPillarWorker_ProduceSlotAnchorsDelayedEmbeddedReceives(t *testing.T) {
	s := newDelayedVoteScenario(t)
	tl := s.tl

	slotStart := time.Unix(int64(1_700_000_040), 0).UTC()
	w, err := NewPillarWorker(WorkerConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		MomentumVM:   tl.mvm,
		Supervisor:   tl.sup,
		ProducerKey:  tl.producer,
		Params:       tl.params,
		Clock:        common.NewMockClock(slotStart),
	})
	if err != nil {
		t.Fatalf("NewPillarWorker: %v", err)
	}

	parentStore, relParent := tl.mp.GetFrontierMomentumStore()
	defer relParent()
	if id, err := parentStore.Identifier(); err != nil || id != s.parent {
		t.Fatalf("parent store = %v (err=%v), want %v", id, err, s.parent)
	}

	res, err := w.ProduceSlot(context.Background(), SlotEvent{
		Producer:  tl.producer.Address,
		StartTime: slotStart,
		EndTime:   slotStart.Add(10 * time.Second),
	})
	if err != nil {
		t.Fatalf("ProduceSlot with delayed embedded receives: %v", err)
	}
	if res == nil || res.Detailed == nil {
		t.Fatalf("ProduceSlot produced no momentum (res=%+v)", res)
	}
	dm := res.Detailed
	if dm.Momentum.PreviousHash != s.parent.Hash || dm.Momentum.Height != s.parent.Height+1 {
		t.Fatalf("produced momentum %d/%s does not extend parent %v", dm.Momentum.Height, dm.Momentum.Hash, s.parent)
	}
	s.assertAnchoredVoteReceives(t, "produced momentum", dm.AccountBlocks)

	// The produced momentum must re-execute identically under the sync pipeline's
	// anchored semantics (historical StoreLoader, ChangesHash enforced).
	if _, err := tl.mvm.ApplyMomentum(parentStore, dm, supervisor.ApplyMomentumOptions{
		SkipHeaderVerify: true,
		StoreLoader:      tl.mp.GetMomentumStoreAt,
	}); err != nil {
		t.Fatalf("anchored re-execution of produced momentum: %v", err)
	}

	// The committed Accelerator state records the pillar's vote (go-zenon outcome).
	front, relFront := tl.mp.GetFrontierMomentumStore()
	defer relFront()
	if id, err := front.Identifier(); err != nil || id != dm.Momentum.Identifier() {
		t.Fatalf("frontier = %v (err=%v), want produced momentum %v", id, err, dm.Momentum.Identifier())
	}
	voteKey := abi_common.PillarVoteKey(s.projectID, delayedVotePillarName)
	raw, ok, err := front.GetAccountStore(types.AcceleratorContract).GetStorage(voteKey[:])
	if err != nil || !ok || len(raw) == 0 {
		t.Fatalf("pillar vote missing after commit (ok=%v err=%v)", ok, err)
	}
	var pv abi_common.PillarVote
	if err := abi_common.CommonABI().UnpackVariable(&pv, "pillarVote", raw); err != nil {
		t.Fatalf("unpack pillarVote: %v", err)
	}
	if pv.Name != delayedVotePillarName || pv.Vote != accelerator.VoteNo {
		t.Fatalf("committed pillar vote = %+v, want %s/VoteNo (last of the two receives)", pv, delayedVotePillarName)
	}
}

// TestContentSelector_DelayedReceiveBuildMatchesAnchoredValidation isolates the
// selector's momentum build: a receive generated (anchored) at its MA must not
// be re-executed against the newer build parent inside ApplyMomentum.
func TestContentSelector_DelayedReceiveBuildMatchesAnchoredValidation(t *testing.T) {
	s := newDelayedVoteScenario(t)
	tl := s.tl

	// Generate only the first receive through the anchored, non-chained path.
	vctx := verifier.NewPoolContext(tl.mp, tl.ap, tl.params)
	ms, rel := tl.mp.GetFrontierMomentumStore()
	front, err := ms.GetAccountMailbox(types.AcceleratorContract).SequencerFront(0)
	rel()
	if err != nil || front == nil {
		t.Fatalf("Accelerator mailbox front: %v (err=%v)", front, err)
	}
	tx, rb, fatal := tl.sup.GenerateContractReceive(vctx, types.AcceleratorContract, front.Hash, types.ZeroHashHeight, nil)
	if fatal != nil || rb != nil || tx == nil {
		t.Fatalf("anchored GenerateContractReceive: rb=%v fatal=%v", rb, fatal)
	}
	if st := receiveStatus(t, tx.Block); st != 1 || tx.Block.MomentumAcknowledged != s.sendMA {
		t.Fatalf("anchored receive status=%d MA=%v, want 1 @ %v", st, tx.Block.MomentumAcknowledged, s.sendMA)
	}
	if err := tl.ap.AddAccountBlockTransaction(tx, false, 0, 0); err != nil {
		t.Fatalf("AddAccountBlockTransaction: %v", err)
	}

	cs := NewContentSelector(ContentSelectorConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		MomentumVM:   tl.mvm,
		Params:       tl.params,
	})
	tl.mp.AcquireInsert()
	res, err := cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
		SlotStartTime: time.Unix(int64(1_700_000_040), 0).UTC(),
		ProducerKey:   tl.producer,
		NowUnix:       1_700_000_040,
	})
	tl.mp.ReleaseInsert()
	if err != nil {
		if vmerr.IsValidationError(err) {
			t.Fatalf("selector build classified its own anchored receive as invalid: %v", err)
		}
		t.Fatalf("selector build with delayed receive: %v", err)
	}
	if len(res.Tx.Detailed.AccountBlocks) != 1 || res.Tx.Detailed.AccountBlocks[0].Hash != tx.Block.Hash {
		t.Fatalf("selector build did not include the anchored receive verbatim: %+v", res.Tx.Detailed.AccountBlocks)
	}
}
