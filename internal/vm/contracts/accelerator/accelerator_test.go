package accelerator_test

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/accelerator"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type accelTestCtx struct {
	momOverlay *storage.FlatOverlay
	ms         *chain.MomentumStore
	as         *chain.AccountStore
	frontier   *nom.Momentum
	params     *common.ProtocolParams
	sporks     map[types.Hash]bool
}

func newAccelTestCtx(height, tsUnix uint64, params *common.ProtocolParams) *accelTestCtx {
	momOv := storage.NewFlatOverlay(nil, nil, nil)
	ms := chain.NewMomentumStoreOverlay(momOv, nil, nil)
	as := ms.GetAccountStore(types.AcceleratorContract)
	return &accelTestCtx{
		momOverlay: momOv,
		ms:         ms,
		as:         as,
		frontier:   &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: tsUnix},
		params:     params,
		sporks:     make(map[types.Hash]bool),
	}
}

func (c *accelTestCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *accelTestCtx) GetMomentumStore() *chain.MomentumStore        { return c.ms }
func (c *accelTestCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *accelTestCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *accelTestCtx) Params() *common.ProtocolParams                { return c.params }
func (c *accelTestCtx) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (c *accelTestCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *accelTestCtx) SporkMask() uint8                              { return 0 }
func (c *accelTestCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *accelTestCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *accelTestCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *accelTestCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *accelTestCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *accelTestCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *accelTestCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *accelTestCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.AcceleratorContract, to, zts, amount, data)
}

func seedPillar(t *testing.T, ctx *accelTestCtx, info *pillar.PillarInfo) {
	t.Helper()
	packed, err := pillar.ABI().PackVariable(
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
		t.Fatalf("PackVariable pillarInfo: %v", err)
	}
	k := pillar.PillarInfoKey(info.Name)
	if err := ctx.ms.GetAccountStore(types.PillarContract).SetStorage(k[:], packed); err != nil {
		t.Fatalf("SetStorage pillarInfo: %v", err)
	}
}

func testAddr(seed byte) types.Address {
	var a types.Address
	a[0] = 0x00
	for i := 1; i < types.AddressSize; i++ {
		a[i] = seed + byte(i*9)
	}
	return a
}

func TestAcceleratorSelectorsAndSporkVariantGating(t *testing.T) {
	t.Parallel()
	params := common.AlphanetParams()

	// Origin (acceleratorActive == false): ONLY Donate() exists!
	cOrigin := accelerator.NewContract(params, false)
	if cOrigin.Address() != types.AcceleratorContract {
		t.Fatalf("Address = %s, want %s", cOrigin.Address(), types.AcceleratorContract)
	}
	if m, ok := cOrigin.GetMethod(accelerator.SelectorDonate); !ok || m.Name() != "Donate" {
		t.Fatalf("origin Donate missing: ok=%v m=%v", ok, m)
	}
	if _, ok := cOrigin.GetMethod(accelerator.SelectorCreateProject); ok {
		t.Fatalf("CreateProject must be absent before AcceleratorSpork")
	}

	// Post-AcceleratorSpork: all 7 methods exist with exact SHA3-256 selectors!
	cFull := accelerator.NewContract(params, true)
	checks := []struct {
		name string
		sig  string
		want [4]byte
	}{
		{"Donate", "Donate()", accelerator.SelectorDonate},
		{"Update", "Update()", accelerator.SelectorUpdate},
		{"CreateProject", "CreateProject(string,string,string,uint256,uint256)", accelerator.SelectorCreateProject},
		{"AddPhase", "AddPhase(hash,string,string,string,uint256,uint256)", accelerator.SelectorAddPhase},
		{"UpdatePhase", "UpdatePhase(hash,string,string,string,uint256,uint256)", accelerator.SelectorUpdatePhase},
		{"VoteByName", "VoteByName(hash,string,uint8)", accelerator.SelectorVoteByName},
		{"VoteByProdAddress", "VoteByProdAddress(hash,uint8)", accelerator.SelectorVoteByProdAddress},
	}
	for _, tc := range checks {
		h := crypto.SHA3256([]byte(tc.sig))
		var got [4]byte
		copy(got[:], h[:4])
		if got != tc.want {
			t.Fatalf("%s selector = %x, want %x", tc.name, got, tc.want)
		}
		m, ok := cFull.GetMethod(tc.want)
		if !ok || m.Name() != tc.name || m.ABI().Id() != tc.want {
			t.Fatalf("GetMethod(%s) mismatch: ok=%v m=%v", tc.name, ok, m)
		}
	}
}

func TestAcceleratorStaticMetadataAndAddUpdatePhaseNoAmountCheck(t *testing.T) {
	t.Parallel()
	params := common.AlphanetParams()
	c := accelerator.NewContract(params, true)
	createM, _ := c.GetMethod(accelerator.SelectorCreateProject)
	addPhaseM, _ := c.GetMethod(accelerator.SelectorAddPhase)
	updatePhaseM, _ := c.GetMethod(accelerator.SelectorUpdatePhase)

	owner := testAddr(0x01)
	znnMax := params.Config().AcceleratorProjectMaxZnnFunds
	qsrMax := params.Config().AcceleratorProjectMaxQsrFunds
	overZnn, _ := znnMax.Add(common.FromUint64(1))
	overQsr, _ := qsrMax.Add(common.FromUint64(1))

	// Ordered 4-step CheckMetaDataStatic:
	// 1) Name > 30 -> ErrInvalidName (even if description & url & funds are also invalid!)
	if err := accelerator.CheckMetaDataStatic(strings.Repeat("a", 31), "", "bad", overZnn, overQsr, params); !errors.Is(err, vmerr.ErrInvalidName) {
		t.Fatalf("step 1 name>30: got %v, want ErrInvalidName", err)
	}
	// 2) Description > 240 -> ErrInvalidDescription
	if err := accelerator.CheckMetaDataStatic("Valid", strings.Repeat("b", 241), "bad", overZnn, overQsr, params); !errors.Is(err, vmerr.ErrInvalidDescription) {
		t.Fatalf("step 2 desc>240: got %v, want ErrInvalidDescription", err)
	}
	// 3) Bad URL -> ErrForbiddenParam
	if err := accelerator.CheckMetaDataStatic("Valid", "Desc", "not a url", overZnn, overQsr, params); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("step 3 bad URL: got %v, want ErrForbiddenParam", err)
	}
	// 4) Funds > max -> ErrAcceleratorInvalidFunds
	if err := accelerator.CheckMetaDataStatic("Valid", "Desc", "https://zenon.network/project-1", overZnn, qsrMax, params); !errors.Is(err, vmerr.ErrAcceleratorInvalidFunds) {
		t.Fatalf("step 4 over ZNN: got %v, want ErrAcceleratorInvalidFunds", err)
	}
	if err := accelerator.CheckMetaDataStatic("Valid", "Desc", "zenon.network/path?a=1", znnMax, overQsr, params); !errors.Is(err, vmerr.ErrAcceleratorInvalidFunds) {
		t.Fatalf("step 4 over QSR: got %v, want ErrAcceleratorInvalidFunds", err)
	}

	// CreateProject requires exact 1 ZNN fee.
	cpData, _ := accelerator.ABI().PackMethod("CreateProject", "Proj1", "Desc", "https://zenon.network", common.FromUint64(100), common.FromUint64(200))
	if err := createM.ValidateSendBlock(&nom.AccountBlock{
		Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(99_999_999), Data: cpData,
	}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("CreateProject wrong fee: got %v, want ErrInvalidTokenOrAmount", err)
	}

	// AddPhase & UpdatePhase MUST perform NO token/amount check on send (spec/07 §1.2)!
	apData, _ := accelerator.ABI().PackMethod("AddPhase", types.Hash{1}, "Phase1", "Desc", "https://zenon.network", common.FromUint64(50), common.FromUint64(0))
	if err := addPhaseM.ValidateSendBlock(&nom.AccountBlock{
		Address: owner, TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(12345), Data: apData,
	}); err != nil {
		t.Fatalf("AddPhase must allow arbitrary send token/amount, got %v", err)
	}
	upData, _ := accelerator.ABI().PackMethod("UpdatePhase", types.Hash{1}, "Phase1b", "Desc", "https://zenon.network", common.FromUint64(50), common.FromUint64(0))
	if err := updatePhaseM.ValidateSendBlock(&nom.AccountBlock{
		Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(99999), Data: upData,
	}); err != nil {
		t.Fatalf("UpdatePhase must allow arbitrary send token/amount, got %v", err)
	}

	// Donate requires Amount > 0 and accepts non-zero donations on ReceiveBlock.
	donateM, _ := c.GetMethod(accelerator.SelectorDonate)
	if err := donateM.ValidateSendBlock(&nom.AccountBlock{Address: owner, Data: abi_common.PackDonate()}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("Donate zero amount: got %v, want ErrInvalidTokenOrAmount", err)
	}
	donateBlk := &nom.AccountBlock{
		Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(100), Data: abi_common.PackDonate(),
	}
	if err := donateM.ValidateSendBlock(donateBlk); err != nil {
		t.Fatalf("Donate valid ValidateSendBlock: %v", err)
	}
	if emitted, err := donateM.ReceiveBlock(newAccelTestCtx(1, 1_700_000_000, params), donateBlk); err != nil || len(emitted) != 0 {
		t.Fatalf("Donate valid ReceiveBlock: emitted=%d err=%v", len(emitted), err)
	}
}

func TestAcceleratorFullLifecycleUpdatePhaseActiveOnlyTallyAndPayout(t *testing.T) {
	t.Parallel()

	const genesisTs = int64(1_700_000_000)
	params := common.AlphanetParams().WithGenesis(genesisTs, [20]byte{})
	c := accelerator.NewContract(params, true)

	createM, _ := c.GetMethod(accelerator.SelectorCreateProject)
	addPhaseM, _ := c.GetMethod(accelerator.SelectorAddPhase)
	updatePhaseM, _ := c.GetMethod(accelerator.SelectorUpdatePhase)
	voteByNameM, _ := c.GetMethod(accelerator.SelectorVoteByName)
	voteByProdM, _ := c.GetMethod(accelerator.SelectorVoteByProdAddress)
	updateM, _ := c.GetMethod(accelerator.SelectorUpdate)

	owner := testAddr(0x10)
	p1Stake, p1Prod := testAddr(0x11), testAddr(0x21)
	p2Stake, p2Prod := testAddr(0x12), testAddr(0x22)
	p3Stake, p3Prod := testAddr(0x13), testAddr(0x23)
	p4Stake, p4Prod := testAddr(0x14), testAddr(0x24)

	ctx := newAccelTestCtx(300, uint64(genesisTs+1000), params)
	// Seed 4 pillars: P1, P2, P3 active; P4 revoked (RevokeTime != 0).
	for i, cfg := range []struct {
		name   string
		stake  types.Address
		prod   types.Address
		revoke int64
	}{
		{"P1", p1Stake, p1Prod, 0},
		{"P2", p2Stake, p2Prod, 0},
		{"P3", p3Stake, p3Prod, 0},
		{"P4", p4Stake, p4Prod, genesisTs + 500},
	} {
		seedPillar(t, ctx, &pillar.PillarInfo{
			Name:                  cfg.name,
			BlockProducingAddress: cfg.prod,
			RewardWithdrawAddress: cfg.stake,
			StakeAddress:          cfg.stake,
			Amount:                params.Config().PillarRegisterZnnAmount,
			RegistrationTime:      genesisTs + int64(i),
			RevokeTime:            cfg.revoke,
			PillarType:            pillar.PillarTypeNormal,
		})
	}
	// Fund AcceleratorContract treasury so phase payouts succeed.
	if err := ctx.AddBalance(types.ZnnTokenStandard, common.FromUint64(10_000_000_000)); err != nil {
		t.Fatalf("AddBalance ZNN: %v", err)
	}
	if err := ctx.AddBalance(types.QsrTokenStandard, common.FromUint64(50_000_000_000)); err != nil {
		t.Fatalf("AddBalance QSR: %v", err)
	}

	// 1. CreateProject (100 ZNN, 0 QSR -> tests 0-QSR second ContractSend emission!).
	projID := types.Hash{0xaa}
	cpData, _ := accelerator.ABI().PackMethod("CreateProject", "CleanRoomProj", "Test project", "https://zenon.network", common.FromUint64(100), common.FromUint64(0))
	if _, err := createM.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash: projID, Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: params.Config().AcceleratorProjectCreationFeeZnn, Data: cpData,
	}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Revoked pillar P4 cannot vote -> ErrForbiddenParam.
	revokedVote, _ := accelerator.ABI().PackMethod("VoteByName", projID, "P4", accelerator.VoteYes)
	if _, err := voteByNameM.ReceiveBlock(ctx, &nom.AccountBlock{Address: p4Stake, Data: revokedVote}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("revoked pillar vote: got %v, want ErrForbiddenParam", err)
	}

	// Active P1 votes Yes via VoteByName, P2 votes Yes via VoteByProdAddress.
	// With N=3 active pillars: 2*100 = 200 > 3*33 = 99 and Yes(2) > No(0).
	v1Data, _ := accelerator.ABI().PackMethod("VoteByName", projID, "P1", accelerator.VoteYes)
	if _, err := voteByNameM.ReceiveBlock(ctx, &nom.AccountBlock{Address: p1Stake, Data: v1Data}); err != nil {
		t.Fatalf("VoteByName P1: %v", err)
	}
	v2Data, _ := accelerator.ABI().PackMethod("VoteByProdAddress", projID, accelerator.VoteYes)
	if _, err := voteByProdM.ReceiveBlock(ctx, &nom.AccountBlock{Address: p2Prod, Data: v2Data}); err != nil {
		t.Fatalf("VoteByProdAddress P2: %v", err)
	}

	// Update() at height 300 accepts project -> Status = StatusActive (1) and MUST preserve [0x86] (P5-02)!
	if _, err := updateM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("Update #1 (accept project): %v", err)
	}
	proj, err := accelerator.GetProject(ctx, projID)
	if err != nil || proj.Status != accelerator.StatusActive {
		t.Fatalf("project after Update #1 = (%+v, %v), want StatusActive", proj, err)
	}
	if _, err := abi_common.GetVotableHash(ctx, projID); err != nil {
		t.Fatalf("Update #1 must NOT delete project [0x86] votableHash (P5-02): %v", err)
	}

	// 2. AddPhase #1 (60 ZNN, 0 QSR) at ts = genesisTs + 2000.
	ctx.frontier.TimestampUnix = uint64(genesisTs + 2000)
	ph1OldID := types.Hash{0xb1}
	ap1Data, _ := accelerator.ABI().PackMethod("AddPhase", projID, "Phase1", "Initial", "https://zenon.network", common.FromUint64(60), common.FromUint64(0))
	if _, err := addPhaseM.ReceiveBlock(ctx, &nom.AccountBlock{Hash: ph1OldID, Address: owner, Data: ap1Data}); err != nil {
		t.Fatalf("AddPhase #1: %v", err)
	}
	projAfterAdd, _ := accelerator.GetProject(ctx, projID)
	origLastUpdate := projAfterAdd.LastUpdateTimestamp
	if origLastUpdate != genesisTs+2000 {
		t.Fatalf("LastUpdateTimestamp after AddPhase = %d, want %d", origLastUpdate, genesisTs+2000)
	}

	// Cast a vote on ph1OldID, then replace via UpdatePhase at ts = genesisTs + 3000!
	vOld, _ := accelerator.ABI().PackMethod("VoteByName", ph1OldID, "P1", accelerator.VoteYes)
	if _, err := voteByNameM.ReceiveBlock(ctx, &nom.AccountBlock{Address: p1Stake, Data: vOld}); err != nil {
		t.Fatalf("vote on old phase: %v", err)
	}
	ctx.frontier.TimestampUnix = uint64(genesisTs + 3000)
	ph1NewID := types.Hash{0xb2}
	up1Data, _ := accelerator.ABI().PackMethod("UpdatePhase", projID, "Phase1v2", "Updated", "https://zenon.network", common.FromUint64(100), common.FromUint64(0))
	if _, err := updatePhaseM.ReceiveBlock(ctx, &nom.AccountBlock{Hash: ph1NewID, Address: owner, Data: up1Data}); err != nil {
		t.Fatalf("UpdatePhase #1: %v", err)
	}

	// Verify UpdatePhase deleted oldPhase [0x0d], [0x85] votes, [0x86] votableHash,
	// AND left proj.LastUpdateTimestamp UNCHANGED (spec/07 §1.2)!
	if _, err := accelerator.GetPhase(ctx, ph1OldID); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("oldPhase [0x0d] must be deleted, got %v", err)
	}
	if _, err := abi_common.GetPillarVote(ctx, ph1OldID, "P1"); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("oldPhase [0x85] vote must be deleted, got %v", err)
	}
	if _, err := abi_common.GetVotableHash(ctx, ph1OldID); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("oldPhase [0x86] must be deleted, got %v", err)
	}
	projAfterUp, _ := accelerator.GetProject(ctx, projID)
	if projAfterUp.LastUpdateTimestamp != origLastUpdate {
		t.Fatalf("UpdatePhase MUST leave LastUpdateTimestamp unchanged: got %d, want %d", projAfterUp.LastUpdateTimestamp, origLastUpdate)
	}

	// 3. Test post-DP active-pillars-only tally on ph1NewID!
	// Inject a historical vote from revoked pillar P4 (Yes) + active pillar P1 (Yes) + P2 (No):
	//   - Pre-DP: 2 Yes vs 1 No -> would PASS!
	//   - Post-DP: P4 ignored -> 1 Yes vs 1 No -> MUST NOT PASS!
	if err := abi_common.SavePillarVote(ctx, &abi_common.PillarVote{Id: ph1NewID, Name: "P4", Vote: accelerator.VoteYes}); err != nil {
		t.Fatalf("seed revoked vote P4: %v", err)
	}
	vNewP1, _ := accelerator.ABI().PackMethod("VoteByName", ph1NewID, "P1", accelerator.VoteYes)
	if _, err := voteByNameM.ReceiveBlock(ctx, &nom.AccountBlock{Address: p1Stake, Data: vNewP1}); err != nil {
		t.Fatalf("Vote P1 on ph1New: %v", err)
	}
	vNewP2, _ := accelerator.ABI().PackMethod("VoteByProdAddress", ph1NewID, accelerator.VoteNo)
	if _, err := voteByProdM.ReceiveBlock(ctx, &nom.AccountBlock{Address: p2Prod, Data: vNewP2}); err != nil {
		t.Fatalf("Vote P2 No on ph1New: %v", err)
	}

	ctx.sporks[types.DynamicPlasmaSpork] = true
	ctx.frontier.Height = 600
	emittedPostDP, err := updateM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: abi_common.PackUpdate()})
	if err != nil {
		t.Fatalf("Update #2 post-DP tied active votes: %v", err)
	}
	if len(emittedPostDP) != 0 {
		t.Fatalf("post-DP must ignore revoked P4 vote (1 Yes == 1 No), emitted %d blocks", len(emittedPostDP))
	}

	// Now active P3 votes Yes -> 2 Yes vs 1 No (total=3, 300 > 99) -> Update pays Phase AND marks Project Completed (Status=4)!
	vNewP3, _ := accelerator.ABI().PackMethod("VoteByProdAddress", ph1NewID, accelerator.VoteYes)
	if _, err := voteByProdM.ReceiveBlock(ctx, &nom.AccountBlock{Address: p3Prod, Data: vNewP3}); err != nil {
		t.Fatalf("Vote P3 Yes on ph1New: %v", err)
	}
	ctx.frontier.Height = 900
	ctx.frontier.TimestampUnix = uint64(genesisTs + 5000)
	emittedPay, err := updateM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: abi_common.PackUpdate()})
	if err != nil {
		t.Fatalf("Update #3 phase payout: %v", err)
	}
	// Must emit EXACTLY 2 ContractSends (ZNN then QSR, even though QSR == 0!) with Data = ph1NewID[32]!
	if len(emittedPay) != 2 {
		t.Fatalf("phase payout emitted %d blocks, want 2 (ZNN then QSR even if 0)", len(emittedPay))
	}
	if emittedPay[0].ToAddress != owner || emittedPay[0].TokenStandard != types.ZnnTokenStandard ||
		emittedPay[0].Amount != common.FromUint64(100) || !bytes.Equal(emittedPay[0].Data, ph1NewID[:]) {
		t.Fatalf("emittedPay[0] (ZNN) unexpected: %+v", emittedPay[0])
	}
	if emittedPay[1].ToAddress != owner || emittedPay[1].TokenStandard != types.QsrTokenStandard ||
		!emittedPay[1].Amount.IsZero() || !bytes.Equal(emittedPay[1].Data, ph1NewID[:]) {
		t.Fatalf("emittedPay[1] (0 QSR) unexpected: %+v", emittedPay[1])
	}

	finalProj, _ := accelerator.GetProject(ctx, projID)
	finalPhase, _ := accelerator.GetPhase(ctx, ph1NewID)
	if finalPhase.Status != accelerator.StatusPaid || finalPhase.AcceptedTimestamp != genesisTs+5000 {
		t.Fatalf("finalPhase = %+v, want StatusPaid & AcceptedTimestamp=%d", finalPhase, genesisTs+5000)
	}
	if finalProj.Status != accelerator.StatusCompleted || finalProj.LastUpdateTimestamp != genesisTs+5000 {
		t.Fatalf("finalProj = %+v, want StatusCompleted", finalProj)
	}
}

func TestAcceleratorPreVsPostDPExpiredProjectTallyAndVotingCutoff(t *testing.T) {
	t.Parallel()

	const genesisTs = int64(1_700_000_000)
	params := common.AlphanetParams().WithGenesis(genesisTs, [20]byte{})
	votingPeriod := params.Config().AcceleratorProjectVotingPeriodSec // 1_209_600
	c := accelerator.NewContract(params, true)
	createM, _ := c.GetMethod(accelerator.SelectorCreateProject)
	voteByNameM, _ := c.GetMethod(accelerator.SelectorVoteByName)
	updateM, _ := c.GetMethod(accelerator.SelectorUpdate)

	owner := testAddr(0x41)
	p1Stake, p1Prod := testAddr(0x42), testAddr(0x43)

	setupExpiredProject := func(isDP bool) (*accelTestCtx, types.Hash) {
		ctx := newAccelTestCtx(100, uint64(genesisTs+1000), params)
		ctx.sporks[types.DynamicPlasmaSpork] = isDP
		seedPillar(t, ctx, &pillar.PillarInfo{
			Name:                  "SoloPillar",
			BlockProducingAddress: p1Prod,
			RewardWithdrawAddress: p1Stake,
			StakeAddress:          p1Stake,
			Amount:                params.Config().PillarRegisterZnnAmount,
			PillarType:            pillar.PillarTypeNormal,
		})
		pid := types.Hash{0xee}
		cpData, _ := accelerator.ABI().PackMethod("CreateProject", "ExpProj", "Desc", "https://zenon.network", common.FromUint64(10), common.FromUint64(0))
		if _, err := createM.ReceiveBlock(ctx, &nom.AccountBlock{
			Hash: pid, Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: params.Config().AcceleratorProjectCreationFeeZnn, Data: cpData,
		}); err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
		// SoloPillar votes Yes BEFORE expiry (1/1 -> quorum passed!).
		vData, _ := accelerator.ABI().PackMethod("VoteByName", pid, "SoloPillar", accelerator.VoteYes)
		if _, err := voteByNameM.ReceiveBlock(ctx, &nom.AccountBlock{Address: p1Stake, Data: vData}); err != nil {
			t.Fatalf("VoteByName: %v", err)
		}
		// Advance past expiry (CreationTimestamp + 1_209_600 + 1).
		ctx.frontier.Height = 400
		ctx.frontier.TimestampUnix = uint64(genesisTs + 1000 + votingPeriod + 1)
		return ctx, pid
	}

	// Pre-DP: Update unconditionally closes expired project (Status = 3) EVEN WITH passing votes!
	ctxPre, pidPre := setupExpiredProject(false)
	if _, err := updateM.ReceiveBlock(ctxPre, &nom.AccountBlock{Address: owner, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("pre-DP Update expired: %v", err)
	}
	pPre, _ := accelerator.GetProject(ctxPre, pidPre)
	if pPre.Status != accelerator.StatusClosed {
		t.Fatalf("pre-DP expired project status = %d, want StatusClosed (3)", pPre.Status)
	}

	// Post-DP:
	// 1) Voting after expiry MUST be rejected with ErrDataNonExistent!
	ctxPost, pidPost := setupExpiredProject(true)
	lateVote, _ := accelerator.ABI().PackMethod("VoteByName", pidPost, "SoloPillar", accelerator.VoteNo)
	if _, err := voteByNameM.ReceiveBlock(ctxPost, &nom.AccountBlock{Address: p1Stake, Data: lateVote}); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("post-DP late vote on expired project: got %v, want ErrDataNonExistent", err)
	}
	// 2) Update runs final tally on existing votes -> accepts project (Status = 1)!
	if _, err := updateM.ReceiveBlock(ctxPost, &nom.AccountBlock{Address: owner, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("post-DP Update expired: %v", err)
	}
	pPost, _ := accelerator.GetProject(ctxPost, pidPost)
	if pPost.Status != accelerator.StatusActive {
		t.Fatalf("post-DP expired project with passing final tally status = %d, want StatusActive (1)", pPost.Status)
	}
}

func TestAcceleratorEndedAnd40BlockUpdateCap(t *testing.T) {
	t.Parallel()

	const genesisTs = int64(1_700_000_000)
	params := common.AlphanetParams().WithGenesis(genesisTs, [20]byte{})
	c := accelerator.NewContract(params, true)
	createM, _ := c.GetMethod(accelerator.SelectorCreateProject)
	updateM, _ := c.GetMethod(accelerator.SelectorUpdate)
	owner := testAddr(0x51)

	// 1. IsAcceleratorRunning: frontierTs > genesisTs + 622_080_000 -> ErrAcceleratorEnded!
	endedTs := uint64(genesisTs + params.Config().AcceleratorDurationSec + 1)
	ctxEnded := newAccelTestCtx(500, endedTs, params)
	cpData, _ := accelerator.ABI().PackMethod("CreateProject", "LateProj", "Desc", "https://zenon.network", common.FromUint64(1), common.FromUint64(0))
	if _, err := createM.ReceiveBlock(ctxEnded, &nom.AccountBlock{
		Hash: types.Hash{1}, Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: params.Config().AcceleratorProjectCreationFeeZnn, Data: cpData,
	}); !errors.Is(err, vmerr.ErrAcceleratorEnded) {
		t.Fatalf("CreateProject after end: got %v, want ErrAcceleratorEnded", err)
	}
	if _, err := updateM.ReceiveBlock(ctxEnded, &nom.AccountBlock{Address: owner, Data: abi_common.PackUpdate()}); !errors.Is(err, vmerr.ErrAcceleratorEnded) {
		t.Fatalf("Update after end: got %v, want ErrAcceleratorEnded", err)
	}

	// 2. Cap len(blocks) < 40 (at most 20 phases paid per Update) + stable phase-timestamp order!
	ctxCap := newAccelTestCtx(400, uint64(genesisTs+10_000), params)
	pStake := testAddr(0x52)
	seedPillar(t, ctxCap, &pillar.PillarInfo{
		Name:                  "Solo",
		BlockProducingAddress: testAddr(0x53),
		RewardWithdrawAddress: pStake,
		StakeAddress:          pStake,
		Amount:                params.Config().PillarRegisterZnnAmount,
		PillarType:            pillar.PillarTypeNormal,
	})
	_ = ctxCap.AddBalance(types.ZnnTokenStandard, common.FromUint64(1_000_000))
	_ = ctxCap.AddBalance(types.QsrTokenStandard, common.FromUint64(1_000_000))

	// Seed 22 active projects each with 1 passing voting phase; reverse creation timestamps so
	// project #21 has the EARLIEST phase timestamp and project #0 has the LATEST!
	for i := 0; i < 22; i++ {
		var pid, phid types.Hash
		pid[0] = byte(i + 1)
		phid[0] = byte(i + 100)
		proj := &accelerator.Project{
			Id:                  pid,
			Owner:               owner,
			Name:                fmt.Sprintf("P%d", i),
			Description:         "D",
			Url:                 "https://zenon.network",
			ZnnFundsNeeded:      common.FromUint64(10),
			QsrFundsNeeded:      common.FromUint64(20),
			CreationTimestamp:   genesisTs + 100,
			LastUpdateTimestamp: genesisTs + 100,
			Status:              accelerator.StatusActive,
			PhaseIds:            []types.Hash{phid},
		}
		ph := &accelerator.Phase{
			Id:                phid,
			ProjectId:         pid,
			Name:              "Ph",
			Description:       "D",
			Url:               "https://zenon.network",
			ZnnFundsNeeded:    common.FromUint64(10),
			QsrFundsNeeded:    common.FromUint64(20),
			CreationTimestamp: genesisTs + int64(2000-i*10), // i=21 is earliest, i=0 and i=1 are latest!
			Status:            accelerator.StatusVoting,
		}
		if err := accelerator.SaveProject(ctxCap, proj); err != nil {
			t.Fatalf("SaveProject %d: %v", i, err)
		}
		if err := accelerator.SavePhase(ctxCap, ph); err != nil {
			t.Fatalf("SavePhase %d: %v", i, err)
		}
		if err := abi_common.SaveVotableHash(ctxCap, phid); err != nil {
			t.Fatalf("SaveVotableHash %d: %v", i, err)
		}
		if err := abi_common.SavePillarVote(ctxCap, &abi_common.PillarVote{Id: phid, Name: "Solo", Vote: accelerator.VoteYes}); err != nil {
			t.Fatalf("SavePillarVote %d: %v", i, err)
		}
	}

	emitted, err := updateM.ReceiveBlock(ctxCap, &nom.AccountBlock{Address: owner, Data: abi_common.PackUpdate()})
	if err != nil {
		t.Fatalf("Update cap test: %v", err)
	}
	if len(emitted) != 40 {
		t.Fatalf("Update emitted %d blocks, want exact cap 40 (20 phases x 2)", len(emitted))
	}
	// Earliest phase (i=21, phid[0]=121) MUST be paid first; latest two (i=0, i=1) MUST remain Voting!
	var phEarliest, phLatest types.Hash
	phEarliest[0] = 121
	phLatest[0] = 100
	if !bytes.Equal(emitted[0].Data, phEarliest[:]) {
		t.Fatalf("emitted[0].Data = %x, want earliest phase %x", emitted[0].Data, phEarliest)
	}
	if ph, err := accelerator.GetPhase(ctxCap, phLatest); err != nil || ph.Status != accelerator.StatusVoting {
		t.Fatalf("latest phase beyond 40-block cap should remain StatusVoting, got (%+v, %v)", ph, err)
	}
}

// TestP5_02_UpdatePreservesVotableHashAcrossAllTransitions verifies P5-02:
// Accelerator.Update NEVER deletes [0x86] || id on project acceptance (StatusActive),
// project expiry close (StatusClosed), or phase payout (StatusPaid); only
// Accelerator.UpdatePhase deletes [0x86] || oldPhase.Id.
func TestP5_02_UpdatePreservesVotableHashAcrossAllTransitions(t *testing.T) {
	t.Parallel()
	const genesisTs = int64(1_700_000_000)
	params := common.AlphanetParams().WithGenesis(genesisTs, types.DefaultSporkAddress)
	c := accelerator.NewContract(params, true)
	updateM, _ := c.GetMethod(abi_common.SelectorUpdate)
	updatePhaseM, _ := c.GetMethod(accelerator.SelectorUpdatePhase)

	var pStake, owner types.Address
	pStake[19], owner[19] = 0x11, 0x22

	// Frontier timestamp is after AcceleratorProjectVotingPeriodSec so expired project closes.
	votingPeriod := params.Config().AcceleratorProjectVotingPeriodSec
	ctx := newAccelTestCtx(400, uint64(genesisTs+votingPeriod+1_000), params)
	seedPillar(t, ctx, &pillar.PillarInfo{
		Name:                  "SoloPillar",
		BlockProducingAddress: pStake,
		RewardWithdrawAddress: pStake,
		StakeAddress:          pStake,
		Amount:                params.Config().PillarRegisterZnnAmount,
		PillarType:            pillar.PillarTypeNormal,
	})
	_ = ctx.AddBalance(types.ZnnTokenStandard, common.FromUint64(1_000_000))
	_ = ctx.AddBalance(types.QsrTokenStandard, common.FromUint64(1_000_000))

	projAcceptID := types.Hash{0x01}
	projExpireID := types.Hash{0x02}
	projPaidID := types.Hash{0x03}
	phasePaidID := types.Hash{0x04}
	projReplaceID := types.Hash{0x05}
	phaseReplaceID := types.Hash{0x06}

	// 1. Voting project that passes quorum -> StatusActive.
	_ = accelerator.SaveProject(ctx, &accelerator.Project{
		Id: projAcceptID, Owner: owner, Name: "Accept", Description: "D", Url: "https://zenon.network",
		ZnnFundsNeeded: common.FromUint64(100), QsrFundsNeeded: common.FromUint64(100),
		CreationTimestamp: genesisTs + votingPeriod + 500, LastUpdateTimestamp: genesisTs + votingPeriod + 500,
		Status: accelerator.StatusVoting,
	})
	_ = abi_common.SaveVotableHash(ctx, projAcceptID)
	_ = abi_common.SavePillarVote(ctx, &abi_common.PillarVote{Id: projAcceptID, Name: "SoloPillar", Vote: accelerator.VoteYes})

	// 2. Expired voting project with no quorum -> StatusClosed.
	_ = accelerator.SaveProject(ctx, &accelerator.Project{
		Id: projExpireID, Owner: owner, Name: "Expire", Description: "D", Url: "https://zenon.network",
		ZnnFundsNeeded: common.FromUint64(100), QsrFundsNeeded: common.FromUint64(100),
		CreationTimestamp: genesisTs + 100, LastUpdateTimestamp: genesisTs + 100,
		Status: accelerator.StatusVoting,
	})
	_ = abi_common.SaveVotableHash(ctx, projExpireID)

	// 3. Active project with passing voting phase -> StatusPaid.
	_ = accelerator.SaveProject(ctx, &accelerator.Project{
		Id: projPaidID, Owner: owner, Name: "Pay", Description: "D", Url: "https://zenon.network",
		ZnnFundsNeeded: common.FromUint64(100), QsrFundsNeeded: common.FromUint64(100),
		CreationTimestamp: genesisTs + 100, LastUpdateTimestamp: genesisTs + 100,
		Status: accelerator.StatusActive, PhaseIds: []types.Hash{phasePaidID},
	})
	_ = accelerator.SavePhase(ctx, &accelerator.Phase{
		Id: phasePaidID, ProjectId: projPaidID, Name: "Ph1", Description: "D", Url: "https://zenon.network",
		ZnnFundsNeeded: common.FromUint64(10), QsrFundsNeeded: common.FromUint64(20),
		CreationTimestamp: genesisTs + 200, Status: accelerator.StatusVoting,
	})
	_ = abi_common.SaveVotableHash(ctx, phasePaidID)
	_ = abi_common.SavePillarVote(ctx, &abi_common.PillarVote{Id: phasePaidID, Name: "SoloPillar", Vote: accelerator.VoteYes})

	// 4. Separate active project + voting phase for UpdatePhase deletion check.
	_ = accelerator.SaveProject(ctx, &accelerator.Project{
		Id: projReplaceID, Owner: owner, Name: "Replace", Description: "D", Url: "https://zenon.network",
		ZnnFundsNeeded: common.FromUint64(100), QsrFundsNeeded: common.FromUint64(100),
		CreationTimestamp: genesisTs + 100, LastUpdateTimestamp: genesisTs + 100,
		Status: accelerator.StatusActive, PhaseIds: []types.Hash{phaseReplaceID},
	})
	_ = accelerator.SavePhase(ctx, &accelerator.Phase{
		Id: phaseReplaceID, ProjectId: projReplaceID, Name: "OldPh", Description: "D", Url: "https://zenon.network",
		ZnnFundsNeeded: common.FromUint64(10), QsrFundsNeeded: common.FromUint64(20),
		CreationTimestamp: genesisTs + 300, Status: accelerator.StatusVoting,
	})
	_ = abi_common.SaveVotableHash(ctx, phaseReplaceID)

	if _, err := updateM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: abi_common.PackUpdate()}); err != nil {
		t.Fatalf("Accelerator.Update: %v", err)
	}

	// Verify all 3 transitions occurred AND all 3 [0x86] votable hashes were PRESERVED!
	if p, _ := accelerator.GetProject(ctx, projAcceptID); p == nil || p.Status != accelerator.StatusActive {
		t.Fatalf("projAccept status = %+v, want StatusActive", p)
	}
	if p, _ := accelerator.GetProject(ctx, projExpireID); p == nil || p.Status != accelerator.StatusClosed {
		t.Fatalf("projExpire status = %+v, want StatusClosed", p)
	}
	if ph, _ := accelerator.GetPhase(ctx, phasePaidID); ph == nil || ph.Status != accelerator.StatusPaid {
		t.Fatalf("phasePaid status = %+v, want StatusPaid", ph)
	}
	for _, tc := range []struct {
		label string
		id    types.Hash
	}{
		{"StatusActive project", projAcceptID},
		{"StatusClosed project", projExpireID},
		{"StatusPaid phase", phasePaidID},
	} {
		vh, err := abi_common.GetVotableHash(ctx, tc.id)
		if err != nil || vh == nil {
			t.Fatalf("P5-02: %s must preserve [0x86] votable hash, got (%v, %v)", tc.label, vh, err)
		}
	}

	// Contrast: UpdatePhase MUST delete old phase's [0x86] votable hash and save new phase's [0x86].
	updData, err := accelerator.ABI().PackMethod("UpdatePhase", projReplaceID, "NewPh", "NewD", "https://zenon.network", common.FromUint64(10), common.FromUint64(20))
	if err != nil {
		t.Fatalf("PackMethod UpdatePhase: %v", err)
	}
	newPhaseHash := types.Hash{0x99}
	if _, err := updatePhaseM.ReceiveBlock(ctx, &nom.AccountBlock{Hash: newPhaseHash, Address: owner, Data: updData}); err != nil {
		t.Fatalf("UpdatePhase: %v", err)
	}
	if vh, err := abi_common.GetVotableHash(ctx, phaseReplaceID); !errors.Is(err, vmerr.ErrDataNonExistent) || vh != nil {
		t.Fatalf("UpdatePhase must delete old phase [0x86], got (%v, %v)", vh, err)
	}
	if vh, err := abi_common.GetVotableHash(ctx, newPhaseHash); err != nil || vh == nil {
		t.Fatalf("UpdatePhase must save new phase [0x86], got (%v, %v)", vh, err)
	}
}

// TestP5_16_UpdatePhaseDoesNotRequireProjectStatusActive verifies P5-16:
// Accelerator.UpdatePhase follows spec/07 §1.2 check order (project exists ->
// owner -> has phases -> current phase is Voting -> funds) without an extra
// project.Status == StatusActive gate.
func TestP5_16_UpdatePhaseDoesNotRequireProjectStatusActive(t *testing.T) {
	t.Parallel()
	const genesisTs = int64(1_700_000_000)
	params := common.AlphanetParams().WithGenesis(genesisTs, types.DefaultSporkAddress)
	c := accelerator.NewContract(params, true)
	updatePhaseM, _ := c.GetMethod(accelerator.SelectorUpdatePhase)

	var owner, other types.Address
	owner[19], other[19] = 0x41, 0x42
	ctx := newAccelTestCtx(100, uint64(genesisTs+500), params)

	projID := types.Hash{0x61}
	oldPhaseID := types.Hash{0x62}
	// Project with Status != StatusActive (e.g., StatusClosed) but owned by sender with a Voting phase.
	_ = accelerator.SaveProject(ctx, &accelerator.Project{
		Id: projID, Owner: owner, Name: "NonActive", Description: "D", Url: "https://zenon.network",
		ZnnFundsNeeded: common.FromUint64(100), QsrFundsNeeded: common.FromUint64(100),
		CreationTimestamp: genesisTs + 100, LastUpdateTimestamp: genesisTs + 100,
		Status: accelerator.StatusClosed, PhaseIds: []types.Hash{oldPhaseID},
	})
	_ = accelerator.SavePhase(ctx, &accelerator.Phase{
		Id: oldPhaseID, ProjectId: projID, Name: "Ph1", Description: "D", Url: "https://zenon.network",
		ZnnFundsNeeded: common.FromUint64(10), QsrFundsNeeded: common.FromUint64(20),
		CreationTimestamp: genesisTs + 200, Status: accelerator.StatusVoting,
	})
	_ = abi_common.SaveVotableHash(ctx, oldPhaseID)

	updData, _ := accelerator.ABI().PackMethod("UpdatePhase", projID, "Ph1New", "NewD", "https://zenon.network", common.FromUint64(10), common.FromUint64(20))
	// Non-owner still rejected with ErrPermissionDenied.
	if _, err := updatePhaseM.ReceiveBlock(ctx, &nom.AccountBlock{Hash: types.Hash{0x63}, Address: other, Data: updData}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("UpdatePhase non-owner: got %v, want ErrPermissionDenied", err)
	}
	// Owner succeeds even though project.Status != StatusActive!
	newPhaseID := types.Hash{0x64}
	if _, err := updatePhaseM.ReceiveBlock(ctx, &nom.AccountBlock{Hash: newPhaseID, Address: owner, Data: updData}); err != nil {
		t.Fatalf("P5-16 UpdatePhase on non-Active project with Voting phase failed: %v", err)
	}
	gotProj, _ := accelerator.GetProject(ctx, projID)
	if gotProj == nil || len(gotProj.PhaseIds) != 1 || gotProj.PhaseIds[0] != newPhaseID {
		t.Fatalf("updated project phases = %+v, want [%s]", gotProj, newPhaseID)
	}
}

func TestVoteByProdAddressDeterministicSelectionOrder(t *testing.T) {
	t.Parallel()

	const genesisTs = int64(1_700_000_000)
	params := common.AlphanetParams().WithGenesis(genesisTs, types.DefaultSporkAddress)
	c := accelerator.NewContract(params, true)
	voteProdM, _ := c.GetMethod(accelerator.SelectorVoteByProdAddress)
	voteNameM, _ := c.GetMethod(accelerator.SelectorVoteByName)

	sharedProd := testAddr(0x88)
	candidates := []string{"PillarA", "PillarB", "PillarC", "PillarD", "PillarE"}

	// Identify which candidate has the smallest [0x01] || SHA3_256(name) key,
	// and mark that one revoked so the runner-up active pillar must always win.
	type keyNamed struct {
		name string
		key  [1 + types.HashSize]byte
	}
	ordered := make([]keyNamed, len(candidates))
	for i, nm := range candidates {
		ordered[i] = keyNamed{name: nm, key: pillar.PillarInfoKey(nm)}
	}
	for i := 0; i < len(ordered); i++ {
		for j := i + 1; j < len(ordered); j++ {
			if bytes.Compare(ordered[j].key[:], ordered[i].key[:]) < 0 {
				ordered[i], ordered[j] = ordered[j], ordered[i]
			}
		}
	}
	revokedFirst := ordered[0].name
	wantWinner := ordered[1].name

	// Run 50 fresh iterations to verify zero Go-map iteration nondeterminism.
	for iter := 0; iter < 50; iter++ {
		ctx := newAccelTestCtx(100, uint64(genesisTs+500), params)
		projID := types.Hash{0x77, byte(iter)}
		if err := abi_common.SaveVotableHash(ctx, projID); err != nil {
			t.Fatalf("SaveVotableHash: %v", err)
		}
		for i, nm := range candidates {
			revokeTs := int64(0)
			if nm == revokedFirst {
				revokeTs = genesisTs + 10
			}
			seedPillar(t, ctx, &pillar.PillarInfo{
				Name:                  nm,
				BlockProducingAddress: sharedProd,
				RewardWithdrawAddress: testAddr(byte(0x90 + i)),
				StakeAddress:          testAddr(byte(0xa0 + i)),
				Amount:                params.Config().PillarRegisterZnnAmount,
				RegistrationTime:      genesisTs,
				RevokeTime:            revokeTs,
				PillarType:            pillar.PillarTypeNormal,
			})
		}

		voteData, err := accelerator.ABI().PackMethod("VoteByProdAddress", projID, accelerator.VoteYes)
		if err != nil {
			t.Fatalf("PackMethod VoteByProdAddress: %v", err)
		}
		if _, err := voteProdM.ReceiveBlock(ctx, &nom.AccountBlock{
			Address: sharedProd,
			Data:    voteData,
		}); err != nil {
			t.Fatalf("iter %d VoteByProdAddress: %v", iter, err)
		}
		gotVote, err := abi_common.GetPillarVote(ctx, projID, wantWinner)
		if err != nil || gotVote == nil || gotVote.Name != wantWinner || gotVote.Vote != accelerator.VoteYes {
			t.Fatalf("iter %d vote for winner %s = (%+v, %v), want deterministic selection of smallest-key active pillar", iter, wantWinner, gotVote, err)
		}
		for _, other := range ordered[2:] {
			if v, err := abi_common.GetPillarVote(ctx, projID, other.name); err == nil && v != nil {
				t.Fatalf("iter %d unexpectedly recorded vote under non-winning pillar %s", iter, other.name)
			}
		}
	}

	// Corrupt PillarContract record surfaces as vmerr.InternalError (not a contract error).
	ctxCorrupt := newAccelTestCtx(100, uint64(genesisTs+500), params)
	projID := types.Hash{0x78}
	_ = abi_common.SaveVotableHash(ctxCorrupt, projID)
	badKey := pillar.PillarInfoKey("Corrupt")
	if err := ctxCorrupt.ms.GetAccountStore(types.PillarContract).SetStorage(badKey[:], []byte("not-valid-abi")); err != nil {
		t.Fatalf("SetStorage corrupt pillar: %v", err)
	}
	voteProdData, _ := accelerator.ABI().PackMethod("VoteByProdAddress", projID, accelerator.VoteYes)
	if _, err := voteProdM.ReceiveBlock(ctxCorrupt, &nom.AccountBlock{Address: sharedProd, Data: voteProdData}); !vmerr.IsInternalError(err) {
		t.Fatalf("VoteByProdAddress on corrupt PillarContract = %v, want InternalError", err)
	}
	voteNameData, _ := accelerator.ABI().PackMethod("VoteByName", projID, "Corrupt", accelerator.VoteYes)
	if _, err := voteNameM.ReceiveBlock(ctxCorrupt, &nom.AccountBlock{Address: sharedProd, Data: voteNameData}); !vmerr.IsInternalError(err) {
		t.Fatalf("VoteByName on corrupt PillarContract = %v, want InternalError", err)
	}
}

func TestIsAcceleratorRunningExtremeTimestamps(t *testing.T) {
	t.Parallel()

	const genesisTs = int64(1_700_000_000)
	params := common.AlphanetParams().WithGenesis(genesisTs, types.DefaultSporkAddress)
	dur := uint64(params.Config().AcceleratorDurationSec)

	// Exact end boundary is inclusive; +1 is ended.
	ctxAtEnd := newAccelTestCtx(100, uint64(genesisTs)+dur, params)
	if ok, err := accelerator.IsAcceleratorRunning(ctxAtEnd, params); err != nil || !ok {
		t.Fatalf("IsAcceleratorRunning(at end) = (%v, %v), want (true, nil)", ok, err)
	}
	ctxAfterEnd := newAccelTestCtx(100, uint64(genesisTs)+dur+1, params)
	if ok, err := accelerator.IsAcceleratorRunning(ctxAfterEnd, params); err != nil || ok {
		t.Fatalf("IsAcceleratorRunning(after end) = (%v, %v), want (false, nil)", ok, err)
	}

	// Timestamps >= 2^63 must NOT wrap negative and falsely report running.
	for _, ts := range []uint64{1 << 63, math.MaxUint64} {
		ctxHigh := newAccelTestCtx(100, ts, params)
		if ok, err := accelerator.IsAcceleratorRunning(ctxHigh, params); err != nil || ok {
			t.Fatalf("IsAcceleratorRunning(ts=%d) = (%v, %v), want (false, nil)", ts, ok, err)
		}
	}
}
