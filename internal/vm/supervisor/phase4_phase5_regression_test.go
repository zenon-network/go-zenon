package supervisor

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/liquidity"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

func seedSporkInStore(t *testing.T, ms *chain.MomentumStore, id types.Hash, name string, activated bool, enfHeight uint64) {
	t.Helper()
	rec := chain.SporkRecord{
		ID:                id,
		Name:              name,
		Description:       name,
		Activated:         activated,
		EnforcementHeight: enfHeight,
	}
	raw, err := rec.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI spork: %v", err)
	}
	var key [1 + types.HashSize]byte
	key[0] = sporkInfoStoragePrefix
	copy(key[1:], id[:])
	if err := ms.GetAccountStore(types.SporkContract).SetStorage(key[:], raw); err != nil {
		t.Fatalf("SetStorage spork: %v", err)
	}
}

func seedFusedQsr(t *testing.T, ms *chain.MomentumStore, addr types.Address, qsr uint64) {
	t.Helper()
	key := plasma.FusedAmountKey(addr)
	b32 := common.FromUint64(qsr).ToBytes32()
	if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(key[:], b32[:]); err != nil {
		t.Fatalf("seedFusedQsr: %v", err)
	}
}

func assertZeroZTSBalanceEntryInPatch(t *testing.T, label string, patch *storage.Patch) {
	t.Helper()
	if patch == nil {
		t.Fatalf("%s: nil patch", label)
	}
	wantKey := make([]byte, 1+len(types.ZeroTokenStandard))
	wantKey[0] = chain.PrefixAccountBalance // [0x03] || zts[10]
	wantVal := make([]byte, 32)
	entry, ok := patch.Get(wantKey)
	if !ok {
		t.Fatalf("%s: expected [0x03]||ZeroTokenStandard -> 0x00*32 in tx.Changes, not found", label)
	}
	if entry.Deleted {
		t.Fatalf("%s: [0x03]||ZeroZTS was deleted instead of written as 32 zero bytes", label)
	}
	if !bytes.Equal(entry.Value, wantVal) {
		t.Fatalf("%s: [0x03]||ZeroZTS value = %x, want 32 zero bytes", label, entry.Value)
	}
}

func peekSequencerFront(t *testing.T, ms *chain.MomentumStore, addr types.Address) *types.AccountHeader {
	t.Helper()
	cursor, err := ms.GetAccountStore(addr).SequencerCursor()
	if err != nil {
		t.Fatalf("SequencerCursor(%s): %v", addr, err)
	}
	front, err := ms.GetAccountMailbox(addr).SequencerFront(cursor)
	if err != nil || front == nil {
		t.Fatalf("SequencerFront(%s, cursor=%d): (%v, %v)", addr, cursor, front, err)
	}
	return front
}

// TestP4_01_ZeroTokenStandardAlwaysWritesBalanceEntry verifies P4-01 (height
// 27,048 parity vector): UserSend, UserReceive, GenerateEmbeddedReceive
// (steps 2 & 4), and rollbackEmbedded ALL unconditionally persist
// [0x03] || ZeroTokenStandard -> 0x00*32 into Changes / ChangesHash, while
// ApplyTransfer still rejects non-zero ZTS overspend with ErrInsufficientBalance.
func TestP4_01_ZeroTokenStandardAlwaysWritesBalanceEntry(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0x31)
	bob := newKP(0x32)

	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedFusedQsr(t, ms, alice.addr, 10_000_000_000)
		seedFusedQsr(t, ms, bob.addr, 10_000_000_000)
		seedFusedQsr(t, ms, h.sporkKP.addr, 10_000_000_000)
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewFullRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)

	// 1. UserSend with ZeroTokenStandard, Amount == 0 -> must write [0x03]||0x00*10 -> 0x00*32.
	sendZero := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: m1.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		TokenStandard:        types.ZeroTokenStandard,
		Amount:               common.ZeroUint256(),
		FusedPlasma:          21_000,
	}
	signAB(sendZero, alice)

	vctx1 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	txSend, err := sup.ApplyBlock(vctx1, sendZero, ApplyOptions{External: true})
	if err != nil {
		t.Fatalf("ApplyBlock(UserSend zero ZTS): %v", err)
	}
	assertZeroZTSBalanceEntryInPatch(t, "UserSend(ZeroZTS)", txSend.Changes)

	// 1b. Non-zero ZTS overspend MUST still return ErrInsufficientBalance!
	overspend := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: m1.Identifier(),
		Address:              alice.addr,
		ToAddress:            bob.addr,
		TokenStandard:        types.ZnnTokenStandard,
		Amount:               common.FromUint64(1),
		FusedPlasma:          21_000,
	}
	signAB(overspend, alice)
	if _, err := sup.ApplyBlock(vctx1, overspend, ApplyOptions{External: true}); !errors.Is(err, vmerr.ErrInsufficientBalance) {
		t.Fatalf("non-zero ZTS overspend: got %v, want ErrInsufficientBalance", err)
	}

	// Build two zero-ZTS contract calls to SporkContract from sporkKP:
	// - Valid CreateSpork (Step 4 success path).
	// - ActivateSpork(nonexistent) (passes ValidateSendBlock, fails ReceiveBlock -> rollbackEmbedded path!).
	createData, _ := spork.ABI().PackMethod("CreateSpork", "ZeroZtsTest", "Desc")
	sporkOkSend := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: h.sporkKP.addr, ToAddress: types.SporkContract,
		TokenStandard: types.ZeroTokenStandard, Amount: common.ZeroUint256(),
		Data: createData, FusedPlasma: 52_500,
	}
	signAB(sporkOkSend, h.sporkKP)

	activateMissingData, _ := spork.ABI().PackMethod("ActivateSpork", types.Hash{0x99, 0x88})
	sporkFailSend := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 2, PreviousHash: sporkOkSend.Hash, MomentumAcknowledged: m1.Identifier(),
		Address: h.sporkKP.addr, ToAddress: types.SporkContract,
		TokenStandard: types.ZeroTokenStandard, Amount: common.ZeroUint256(),
		Data: activateMissingData, FusedPlasma: 52_500,
	}
	signAB(sporkFailSend, h.sporkKP)

	m2Blocks := sortAccountBlocks([]*nom.AccountBlock{sendZero, sporkOkSend, sporkFailSend})
	ms1, rel1 := h.mp.GetFrontierMomentumStore()
	m2Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m1.Hash, Height: 2, TimestampUnix: 1_700_000_010,
		Content: nom.NewMomentumContent(m2Blocks),
	}
	m2Tx, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{Momentum: m2Cand, AccountBlocks: m2Blocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_015, BuildChangesHash: true,
	})
	rel1()
	if err != nil {
		t.Fatalf("ApplyMomentum m2: %v", err)
	}
	signMom(m2Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m2Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m2: %v", err)
	}
	m2 := m2Tx.Detailed.Momentum

	// 2. UserReceive of sendZero -> must write [0x03]||0x00*10 -> 0x00*32.
	recvZero := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserReceive,
		Height: 1, MomentumAcknowledged: m2.Identifier(),
		Address: bob.addr, FromBlockHash: sendZero.Hash,
		FusedPlasma: 21_000,
	}
	signAB(recvZero, bob)
	vctx2 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	txRecv, err := sup.ApplyBlock(vctx2, recvZero, ApplyOptions{External: true})
	if err != nil {
		t.Fatalf("ApplyBlock(UserReceive zero ZTS): %v", err)
	}
	assertZeroZTSBalanceEntryInPatch(t, "UserReceive(ZeroZTS)", txRecv.Changes)

	// 3. Embedded ContractReceive Step 4 (success) + rollbackEmbedded (unauthorized) -> BOTH write [0x03]||ZeroZTS!
	ms2, rel2 := h.mp.GetFrontierMomentumStore()
	front1 := peekSequencerFront(t, ms2, types.SporkContract)
	rel2()
	cr1, rb1, f1 := sup.GenerateContractReceive(vctx2, types.SporkContract, front1.Hash, m2.Identifier(), nil)
	if f1 != nil || cr1 == nil {
		t.Fatalf("GenerateContractReceive #1: rb=%v err=%v", rb1, f1)
	}
	assertZeroZTSBalanceEntryInPatch(t, "ContractReceive #1 (ZeroZTS)", cr1.Changes)

	// Commit cr1 so sequencer advances to the second send.
	m3Blocks := []*nom.AccountBlock{cr1.Block}
	ms2b, rel2b := h.mp.GetFrontierMomentumStore()
	m3Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m2.Hash, Height: 3, TimestampUnix: 1_700_000_020,
		Content: nom.NewMomentumContent(m3Blocks),
	}
	m3Tx, err := mvm.ApplyMomentum(ms2b, &nom.DetailedMomentum{Momentum: m3Cand, AccountBlocks: m3Blocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_025, BuildChangesHash: true,
	})
	rel2b()
	if err != nil {
		t.Fatalf("ApplyMomentum m3: %v", err)
	}
	signMom(m3Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m3Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m3: %v", err)
	}

	ms3, rel3 := h.mp.GetFrontierMomentumStore()
	front2 := peekSequencerFront(t, ms3, types.SporkContract)
	rel3()
	vctx3 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	cr2, rb2, f2 := sup.GenerateContractReceive(vctx3, types.SporkContract, front2.Hash, m2.Identifier(), nil)
	if f2 != nil || cr2 == nil {
		t.Fatalf("GenerateContractReceive #2: rb=%v err=%v", rb2, f2)
	}
	assertZeroZTSBalanceEntryInPatch(t, "ContractReceive #2 (ZeroZTS)", cr2.Changes)
	if (rb1 == nil) == (rb2 == nil) {
		t.Fatalf("expected one Step-4 success and one rollbackEmbedded, got rb1=%v rb2=%v", rb1, rb2)
	}

	// 4. Step 2 post-EmbeddedRefundSpork contract-to-contract empty-data deposit with ZeroZTS -> writes [0x03]||ZeroZTS!
	var step2Send *nom.AccountBlock
	m4 := h.commitCustomMomentum(1_700_000_030, 1, 0, 0, func(ms *chain.MomentumStore) {
		seedSporkInStore(t, ms, types.EmbeddedRefundSpork, "EmbeddedRefund", true, 0)
		step2Send = &nom.AccountBlock{
			Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeContractSend,
			Height: 1, MomentumAcknowledged: m3Tx.Detailed.Momentum.Identifier(),
			Address: types.TokenContract, ToAddress: types.PlasmaContract,
			TokenStandard: types.ZeroTokenStandard, Amount: common.ZeroUint256(),
		}
		step2Send.Hash = step2Send.ComputeHash()
		tokOv := storage.NewFlatOverlay(nil, nil, nil)
		tokAS := chain.NewAccountStoreOverlay(types.TokenContract, tokOv)
		if err := tokAS.SetFrontier(step2Send); err != nil {
			t.Fatalf("SetFrontier step2Send: %v", err)
		}
		if err := ms.ApplyAccountBlockCommit(step2Send, tokOv.Changes(), 4); err != nil {
			t.Fatalf("ApplyAccountBlockCommit step2Send: %v", err)
		}
	})
	vctx4 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	crStep2, rbStep2, fStep2 := sup.GenerateContractReceive(vctx4, types.PlasmaContract, step2Send.Hash, m4.Identifier(), nil)
	if fStep2 != nil || rbStep2 != nil || crStep2 == nil {
		t.Fatalf("GenerateContractReceive Step 2: rb=%v err=%v", rbStep2, fStep2)
	}
	assertZeroZTSBalanceEntryInPatch(t, "ContractReceive Step 2 (ZeroZTS)", crStep2.Changes)
}

// TestP4_04_ApplyMomentumSkipHeaderVerifyAndDuplicateContractSend verifies P4-04
// in MomentumVM:
//  1. ApplyMomentum with SkipHeaderVerify=true still rejects permuted AccountBlocks
//     with a plain non-verdict error (never ErrMHashInvalid / ErrMChangesHashInvalid).
//  2. Duplicate standalone BlockTypeContractSend blocks matching a single parent
//     ContractReceive descendant are rejected.
func TestP4_04_ApplyMomentumSkipHeaderVerifyAndDuplicateContractSend(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0x41)
	bob := newKP(0x42)

	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedFusedQsr(t, ms, alice.addr, 10_000_000_000)
		seedFusedQsr(t, ms, bob.addr, 10_000_000_000)
		_ = ms.GetAccountStore(alice.addr).AddBalance(types.ZnnTokenStandard, common.FromUint64(500_000_000))
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewDefaultRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)

	b1 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: bob.addr, FusedPlasma: 21_000,
	}
	signAB(b1, alice)
	b2 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: bob.addr, ToAddress: alice.addr, FusedPlasma: 21_000,
	}
	signAB(b2, bob)

	sorted := sortAccountBlocks([]*nom.AccountBlock{b1, b2})
	permuted := []*nom.AccountBlock{sorted[1], sorted[0]}
	m2Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m1.Hash, Height: 2, TimestampUnix: 1_700_000_010,
		Content: nom.NewMomentumContent(sorted),
	}

	ms1, rel1 := h.mp.GetFrontierMomentumStore()
	defer rel1()
	_, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{Momentum: m2Cand, AccountBlocks: permuted}, ApplyMomentumOptions{
		SkipHeaderVerify: true, BuildChangesHash: true,
	})
	if err == nil {
		t.Fatalf("ApplyMomentum(SkipHeaderVerify=true) accepted permuted AccountBlocks")
	}
	if vmerr.IsValidationError(err) || errors.Is(err, vmerr.ErrMHashInvalid) || errors.Is(err, vmerr.ErrMChangesHashInvalid) {
		t.Fatalf("permuted AccountBlocks returned verdict error %v; want plain non-verdict error", err)
	}

	// Duplicate standalone ContractSend check via verifyDetailedAccountBlockCommitments.
	desc := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeContractSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: types.TokenContract, ToAddress: alice.addr,
		TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(10),
	}
	desc.Hash = desc.ComputeHash()
	parent := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeContractReceive,
		Height: 2, PreviousHash: desc.Hash, MomentumAcknowledged: m1.Identifier(),
		Address: types.TokenContract, FromBlockHash: b1.Hash,
		DescendantBlocks: []*nom.AccountBlock{desc},
	}
	parent.Hash = parent.ComputeHash()

	if err := verifyDetailedAccountBlockCommitments([]*nom.AccountBlock{desc.Copy(), parent}, true); err != nil {
		t.Fatalf("single standalone ContractSend + parent should pass, got: %v", err)
	}
	if err := verifyDetailedAccountBlockCommitments([]*nom.AccountBlock{desc.Copy(), desc.Copy(), parent}, true); !errors.Is(err, vmerr.ErrABTypeInvalidExternal) {
		t.Fatalf("duplicate standalone ContractSend: got %v, want ErrABTypeInvalidExternal", err)
	}
}

// sporkFailKVReader wraps a KVReader and injects a deterministic I/O error on
// every Get/NewIter targeting SporkContract storage ([0x03]||SporkContract).
type sporkFailKVReader struct {
	base   storage.KVReader
	prefix [21]byte
	err    error
}

func (r *sporkFailKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	if bytes.HasPrefix(key, r.prefix[:]) {
		return nil, nil, r.err
	}
	return r.base.Get(key)
}

func (r *sporkFailKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	if bytes.HasPrefix(lower, r.prefix[:]) {
		return nil, r.err
	}
	return r.base.NewIter(lower, upper)
}

// TestP4_05_SporkEnforcementZeroFailClosedIOAndMultiBlockWithReader verifies
// P4-05, P2-02, P2-06, and #287:
//  1. EnforcementHeight=0 spork is inactive at h=1 and active at h=2 in AccountVmContext.
//  2. Storage I/O errors during spork reads propagate via IsSporkActiveErr / SporkMaskErr /
//     SporkErr and fail closed inside VM.EnoughPlasma and VM.ApplySend.
//  3. Multi-block same-account momentums inherit parentStore's indexes via parentStore.WithReader.
func TestP4_05_SporkEnforcementZeroFailClosedIOAndMultiBlockWithReader(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0x51)
	bob := newKP(0x52)

	h.commitGenesis(func(ms *chain.MomentumStore) {
		seedFusedQsr(t, ms, alice.addr, 10_000_000_000)
	})
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		seedSporkInStore(t, ms, types.DynamicPlasmaSpork, "DynamicPlasma", true, 0)
	})
	m3 := h.commitCustomMomentum(1_700_000_020, 2, pow.MinResourcePrice, pow.MinResourcePrice, nil)

	// 1. AccountVmContext EnforcementHeight == 0: inactive at h=1, active at h=2!
	ms3, rel3 := h.mp.GetFrontierMomentumStore()
	defer rel3()

	ctxH1 := NewAccountVmContext(AccountVmContextConfig{
		Address: alice.addr, MomentumStore: ms3, Params: h.params, SporkHeight: 1,
	})
	defer ctxH1.Release()
	if active, err := ctxH1.IsSporkActiveErr(types.DynamicPlasmaSpork); err != nil || active {
		t.Fatalf("h=1 enf=0 IsSporkActiveErr = (%v, %v), want (false, nil)", active, err)
	}
	ctxH2 := NewAccountVmContext(AccountVmContextConfig{
		Address: alice.addr, MomentumStore: ms3, Params: h.params, SporkHeight: 2,
	})
	defer ctxH2.Release()
	if active, err := ctxH2.IsSporkActiveErr(types.DynamicPlasmaSpork); err != nil || !active {
		t.Fatalf("h=2 enf=0 IsSporkActiveErr = (%v, %v), want (true, nil)", active, err)
	}

	// 2. Fail-closed spork storage I/O error propagation!
	ioErr := errors.New("simulated pebble spork I/O error")
	failReader := &sporkFailKVReader{
		base:   &momentumStoreKVReader{ms: ms3},
		prefix: chain.AccountStorePrefix(types.SporkContract),
		err:    ioErr,
	}
	// Bare reader store (no SporkIndex):
	// (a) Querying historical SporkHeight=2 (< frontier 3) fails closed with ErrHistoricalSporkStateUnavailable.
	failMS := chain.NewMomentumStoreReader(failReader, nil, nil, nil)
	ctxBareHist := NewAccountVmContext(AccountVmContextConfig{
		Address: alice.addr, MomentumStore: failMS, Params: h.params, SporkHeight: 2,
	})
	defer ctxBareHist.Release()
	if _, err := ctxBareHist.IsSporkActiveErr(types.DynamicPlasmaSpork); !errors.Is(err, chain.ErrHistoricalSporkStateUnavailable) {
		t.Fatalf("bare historical IsSporkActiveErr: got %v, want ErrHistoricalSporkStateUnavailable", err)
	}

	// (b) Querying frontier SporkHeight=3 hits storage through failReader and propagates ioErr!
	ctxFail := NewAccountVmContext(AccountVmContextConfig{
		Address: alice.addr, MomentumStore: failMS, Params: h.params, SporkHeight: 3,
	})
	defer ctxFail.Release()

	if _, err := ctxFail.IsSporkActiveErr(types.DynamicPlasmaSpork); !errors.Is(err, ioErr) {
		t.Fatalf("IsSporkActiveErr on I/O fault: got %v, want %v", err, ioErr)
	}
	if _, err := ctxFail.SporkMaskErr(); !errors.Is(err, ioErr) {
		t.Fatalf("SporkMaskErr on I/O fault: got %v, want %v", err, ioErr)
	}
	// Non-error-returning interface methods latch SporkErr() for fail-closed VM checks!
	if ctxFail.IsSporkActive(types.DynamicPlasmaSpork) {
		t.Fatalf("IsSporkActive on I/O fault must return false")
	}
	if !errors.Is(ctxFail.SporkErr(), ioErr) {
		t.Fatalf("SporkErr() = %v, want %v", ctxFail.SporkErr(), ioErr)
	}

	vm := NewVM(NewFullRegistry(h.params))
	ctxFail2 := NewAccountVmContext(AccountVmContextConfig{
		Address: alice.addr, MomentumStore: failMS, Params: h.params, SporkHeight: 3, ChainCache: h.chainCache,
	})
	defer ctxFail2.Release()
	blk := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m3.Identifier(),
		Address: alice.addr, ToAddress: bob.addr, FusedPlasma: 21_000,
	}
	signAB(blk, alice)
	if err := vm.EnoughPlasma(ctxFail2, blk); !vmerr.IsInternalError(err) || !errors.Is(err, ioErr) {
		t.Fatalf("VM.EnoughPlasma on spork I/O fault: got %v, want InternalError(%v)", err, ioErr)
	}

	ctxFail3 := NewAccountVmContext(AccountVmContextConfig{
		Address: alice.addr, MomentumStore: failMS, Params: h.params, SporkHeight: 3,
	})
	defer ctxFail3.Release()
	blkToContract := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m3.Identifier(),
		Address: alice.addr, ToAddress: types.PlasmaContract,
		Data: []byte{0x01, 0x02, 0x03, 0x04}, FusedPlasma: 52_500,
	}
	if err := vm.ApplySend(ctxFail3, blkToContract); !vmerr.IsInternalError(err) || !errors.Is(err, ioErr) {
		t.Fatalf("VM.ApplySend on spork I/O fault: got %v, want InternalError(%v)", err, ioErr)
	}
	_ = m2

	// 3. Multi-block same-account momentum inherits parentStore indexes via parentStore.WithReader (#287)!
	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewFullRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)
	b1 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m3.Identifier(),
		Address: alice.addr, ToAddress: bob.addr, FusedPlasma: 21_000,
	}
	signAB(b1, alice)
	b2 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 2, PreviousHash: b1.Hash, MomentumAcknowledged: m3.Identifier(),
		Address: alice.addr, ToAddress: bob.addr, FusedPlasma: 21_000,
	}
	signAB(b2, alice)
	m4Blocks := sortAccountBlocks([]*nom.AccountBlock{b1, b2})
	vars := pow.DefaultPlasmaVariables()
	m4Cand := &nom.Momentum{
		Version: 2, ChainIdentifier: 1, PreviousHash: m3.Hash, Height: 4, TimestampUnix: 1_700_000_030,
		Content:         nom.NewMomentumContent(m4Blocks),
		NextFusionPrice: pow.NextResourcePrice(pow.MinResourcePrice, 42_000, vars.FusedPlasmaTarget, vars),
		NextWorkPrice:   pow.NextResourcePrice(pow.MinResourcePrice, 0, vars.PowPlasmaTarget, vars),
	}
	if _, err := mvm.ApplyMomentum(ms3, &nom.DetailedMomentum{Momentum: m4Cand, AccountBlocks: m4Blocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_035, BuildChangesHash: true, StoreLoader: h.mp.GetMomentumStoreAt,
	}); err != nil {
		t.Fatalf("multi-block same-account post-DP momentum must inherit parentStore indexes via WithReader, got: %v", err)
	}
}

// TestP4_06_ExternalApplyBlockVerifiesTransactionBeforeVMAndPostExecHash verifies
// P4-06 and P0-01:
//  1. External ApplyBlock rejects bad signature, bad hash, and wrong producer BEFORE VM
//     (even when block has 0 plasma and invalid contract method data).
//  2. Dirty ABI padding that mutates block.Data on ValidateSendBlock triggers post-exec
//     VerifyAccountBlockTransaction -> ErrABHashInvalid.
//  3. Post-DP 1-byte stray trailing byte returns ErrABDataTrailingBytes (P0-01).
func TestP4_06_ExternalApplyBlockVerifiesTransactionBeforeVMAndPostExecHash(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0x61)
	bob := newKP(0x62)

	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedFusedQsr(t, ms, alice.addr, 10_000_000_000)
		_ = ms.GetAccountStore(alice.addr).AddBalance(types.QsrTokenStandard, common.FromUint64(5_000_000_000))
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewFullRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	vctx := verifier.NewPoolContext(h.mp, h.ap, h.params)

	// 1a. Bad signature + 0 plasma + invalid contract selector -> ErrABSignatureInvalid BEFORE VM!
	badSig := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: types.TokenContract,
		Data: []byte{0xde, 0xad, 0xbe, 0xef}, FusedPlasma: 0,
	}
	signAB(badSig, alice)
	badSig.Signature[0] ^= 0xff
	if _, err := sup.ApplyBlock(vctx, badSig, ApplyOptions{External: true}); !errors.Is(err, vmerr.ErrABSignatureInvalid) {
		t.Fatalf("bad signature before VM: got %v, want ErrABSignatureInvalid", err)
	}

	// 1b. Bad hash + 0 plasma -> ErrABHashInvalid BEFORE VM!
	badHash := badSig.Copy()
	signAB(badHash, alice)
	badHash.Hash[0] ^= 0x01
	if _, err := sup.ApplyBlock(vctx, badHash, ApplyOptions{External: true}); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("bad hash before VM: got %v, want ErrABHashInvalid", err)
	}

	// 1c. Wrong producer (signed by Bob for Alice's Address) + 0 plasma -> ErrABPublicKeyWrongAddress BEFORE VM!
	wrongProd := badSig.Copy()
	signAB(wrongProd, bob)
	if _, err := sup.ApplyBlock(vctx, wrongProd, ApplyOptions{External: true}); !errors.Is(err, vmerr.ErrABPublicKeyWrongAddress) {
		t.Fatalf("wrong producer before VM: got %v, want ErrABPublicKeyWrongAddress", err)
	}

	// 2. Dirty ABI padding (non-zero upper byte in address slot of Plasma.Fuse(bob)):
	// ValidateSendBlock repacks Data canonically, mutating ComputeHash() != preExecHash ->
	// post-exec VerifyAccountBlockTransaction rejects ErrABHashInvalid!
	fuseData, err := plasma.ABI().PackMethod("Fuse", bob.addr)
	if err != nil {
		t.Fatalf("PackMethod Fuse: %v", err)
	}
	dirtyFuseData := append([]byte(nil), fuseData...)
	dirtyFuseData[4] = 0x7f
	dirtyBlk := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: types.PlasmaContract,
		TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(1_000_000_000),
		Data: dirtyFuseData, FusedPlasma: 52_500,
	}
	signAB(dirtyBlk, alice)
	if _, err := sup.ApplyBlock(vctx, dirtyBlk, ApplyOptions{External: true}); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("dirty ABI padding repacked post-exec: got %v, want ErrABHashInvalid", err)
	}

	// 3. Post-DP 1-byte stray trailing byte (P0-01) -> ErrABDataTrailingBytes!
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		seedSporkInStore(t, ms, types.DynamicPlasmaSpork, "DynamicPlasma", true, 0)
	})
	vctx2 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	trailing1 := append(append([]byte(nil), fuseData...), 0x00)
	trailBlk := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m2.Identifier(),
		Address: alice.addr, ToAddress: types.PlasmaContract,
		TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(1_000_000_000),
		Data: trailing1, FusedPlasma: 73_500,
	}
	signAB(trailBlk, alice)
	if _, err := sup.ApplyBlock(vctx2, trailBlk, ApplyOptions{External: true}); !errors.Is(err, vmerr.ErrABDataTrailingBytes) {
		t.Fatalf("post-DP 1-byte stray trailing byte: got %v, want ErrABDataTrailingBytes", err)
	}
}

// TestP4_08_ZeroFusedPlasmaSkipsSnapshotReadAndLazyFrontierAndPooledRelease verifies
// P4-08 hot-path optimizations:
//  1. UserSend with FusedPlasma == 0 (PoW-paid) acknowledging historical m1 while frontier
//     is m3 succeeds even with ChainCache == nil and StoreLoader == nil (proving
//     resolvePlasmaSnapshot is skipped) while STILL writing [0x05] chain plasma.
//  2. AccountVmContext resolves FrontierMomentum lazily (not decoded during construction).
//  3. AccountVmContext.Release() returns pooled overlay safely and is idempotent.
func TestP4_08_ZeroFusedPlasmaSkipsSnapshotReadAndLazyFrontierAndPooledRelease(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0x71)
	bob := newKP(0x72)

	m1 := h.commitGenesis(nil)
	h.commitCustomMomentum(1_700_000_010, 1, 0, 0, nil)
	h.commitCustomMomentum(1_700_000_020, 1, 0, 0, nil)

	// Pure PoW block (FusedPlasma == 0) acknowledging historical m1!
	powBlk := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: bob.addr,
		FusedPlasma: 0,
		Difficulty:  pow.AccountBlockBasePlasma * pow.PoWDifficultyPerPlasma,
	}
	signAB(powBlk, alice)

	// Supervisor with ChainCache == nil and StoreLoader == nil: if resolvePlasmaSnapshot
	// ran on historical m1, it would fail closed with ErrHistoricalPlasmaUnavailable!
	supNoCache := NewSupervisor(SupervisorConfig{
		Registry:   NewFullRegistry(h.params),
		Params:     h.params,
		ChainCache: nil,
	})
	ms3, rel3 := h.mp.GetFrontierMomentumStore()
	defer rel3()

	vctx := verifier.NewStoreContext(ms3, nil, nil, h.params)
	tx, err := supNoCache.ApplyBlock(vctx, powBlk, ApplyOptions{External: false, SkipVerify: true})
	if err != nil {
		t.Fatalf("FusedPlasma==0 PoW block with nil ChainCache/StoreLoader on historical MA failed: %v", err)
	}
	if _, ok := tx.Changes.Get([]byte{chain.KeyAccountChainPlasma}); !ok {
		t.Fatalf("FusedPlasma==0 UserSend must still write [0x05] chain plasma key in Changes")
	}

	// Lazy FrontierMomentum + idempotent Release() on AccountVmContext.
	ctx := NewAccountVmContext(AccountVmContextConfig{
		Address: alice.addr, MomentumStore: ms3, Params: h.params, SporkHeight: m1.Height,
	})
	if ctx.frontierResolved {
		ctx.Release()
		t.Fatalf("NewAccountVmContext eagerly resolved FrontierMomentum; expected lazy resolution")
	}
	fm := ctx.FrontierMomentum()
	if fm == nil || fm.Height != m1.Height || !ctx.frontierResolved {
		ctx.Release()
		t.Fatalf("lazy FrontierMomentum = (%v, resolved=%v), want height %d and resolved=true", fm, ctx.frontierResolved, m1.Height)
	}
	ctx.Release()
	ctx.Release() // idempotent second release must not panic
}

// TestP4_09_CustomProtocolParamsSporkIDsInSupervisorAndStake verifies P4-09:
// AccountVmContext.SporkMaskErr and Stake.CancelMethod route spork IDs through
// ProtocolParams rather than mutable package-level globals.
func TestP4_09_CustomProtocolParamsSporkIDsInSupervisorAndStake(t *testing.T) {
	t.Parallel()
	customDP := types.Hash{0xd4, 0x05}
	customAccel := types.Hash{0xd4, 0x01}
	cfg := common.AlphanetParams().WithGenesis(1_700_000_000, types.DefaultSporkAddress).Config()
	cfg.AcceleratorSporkID = customAccel
	cfg.DynamicPlasmaSporkID = customDP
	cfg.ImplementedSporks[0].ID = customAccel
	cfg.ImplementedSporks[5].ID = customDP
	params, err := common.NewProtocolParams(cfg)
	if err != nil {
		t.Fatalf("NewProtocolParams: %v", err)
	}

	ov := storage.NewFlatOverlay(nil, nil, nil)
	ms := chain.NewMomentumStoreOverlay(ov, nil, nil)
	if err := ms.SetFrontier(&nom.Momentum{Version: 1, ChainIdentifier: 1, Height: 10, TimestampUnix: 1_700_000_100}); err != nil {
		t.Fatalf("SetFrontier: %v", err)
	}
	// Activate ONLY customDP (NOT default global types.DynamicPlasmaSpork).
	seedSporkInStore(t, ms, customDP, "CustomDP", true, 2)

	ctx := NewAccountVmContext(AccountVmContextConfig{
		Address: types.StakeContract, MomentumStore: ms, Params: params, SporkHeight: 10,
	})
	defer ctx.Release()
	mask, err := ctx.SporkMaskErr()
	if err != nil {
		t.Fatalf("SporkMaskErr: %v", err)
	}
	wantMask := common.SporkVariantKey(false, false, false, true, false)
	if mask != wantMask {
		t.Fatalf("SporkMaskErr with customDP = %d, want %d", mask, wantMask)
	}

	// Verify Stake.CancelMethod enforces post-DP ErrStakeAlreadyRevoked using customDP!
	staker := newKP(0x88).addr
	stakeID := types.Hash{0xaa, 0xbb}
	if err := stake.SaveStakeInfo(ctx, &stake.StakeInfo{
		Amount:         common.FromUint64(100_000_000),
		WeightedAmount: common.FromUint64(100_000_000),
		StartTime:      1_700_000_000,
		RevokeTime:     1_700_000_050, // already revoked!
		ExpirationTime: 1_700_000_050,
		StakeAddress:   staker,
		Id:             stakeID,
	}); err != nil {
		t.Fatalf("SaveStakeInfo: %v", err)
	}
	c := stake.NewContract(params)
	cancelM, _ := c.GetMethod(stake.SelectorCancel)
	cancelData, _ := stake.ABI().PackMethod("Cancel", stakeID)
	if _, err := cancelM.ReceiveBlock(ctx, &nom.AccountBlock{Address: staker, Data: cancelData}); !errors.Is(err, vmerr.ErrStakeAlreadyRevoked) {
		t.Fatalf("Stake.Cancel with customDP active: got %v, want ErrStakeAlreadyRevoked", err)
	}
}

// TestP5_07_BridgeWrapTokenOwned100PctFeeRollsBackInVMStep5 verifies P5-07 end-to-end
// through Supervisor.GenerateContractReceive: Bridge.WrapToken on an owned token with
// feePercentage == 10000 emits a 0-amount Token.Burn descendant, which VM Step 5
// rejects with ErrInvalidTokenOrAmount and cleanly rolls back with a refund descendant.
func TestP5_07_BridgeWrapTokenOwned100PctFeeRollsBackInVMStep5(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	user := newKP(0x91)
	customZTS := types.ZenonTokenStandard{0x01, 0, 0, 0, 0, 0, 0, 0, 0, 0x77}

	h.commitGenesis(func(ms *chain.MomentumStore) {
		seedFusedQsr(t, ms, user.addr, 10_000_000_000)
		_ = ms.GetAccountStore(user.addr).AddBalance(customZTS, common.FromUint64(1_000))

		// Seed Bridge initialized + network + owned token pair with 100% fee (10_000 bps).
		bCtx := NewAccountVmContext(AccountVmContextConfig{
			Address: types.BridgeContract, MomentumStore: ms, Params: h.params, SporkHeight: 1,
		})
		defer bCtx.Release()
		si := abi_common.DefaultSecurityInfo(h.params)
		si.Guardians = []types.Address{{1}, {2}, {3}, {4}, {5}}
		si.GuardiansVotes = make([]types.Address, 5)
		if err := abi_common.SaveSecurityInfo(bCtx, si); err != nil {
			t.Fatalf("SaveSecurityInfo: %v", err)
		}
		bi := bridge.DefaultBridgeInfo(h.params)
		bi.CompressedTssECDSAPubKey = "AgAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		bi.DecompressedTssECDSAPubKey = "BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
		bi.Halted = false
		bi.UnhaltedAt = 0
		bi.UnhaltDurationInMomentums = 0
		if err := bridge.SaveBridgeInfo(bCtx, bi); err != nil {
			t.Fatalf("SaveBridgeInfo: %v", err)
		}
		if err := bridge.SaveOrchestratorInfo(bCtx, &bridge.OrchestratorInfo{
			WindowSize: 360, KeyGenThreshold: 15, ConfirmationsToFinality: 3, EstimatedMomentumTime: 10,
		}); err != nil {
			t.Fatalf("SaveOrchestratorInfo: %v", err)
		}
		if err := bridge.SaveNetworkInfo(bCtx, &bridge.NetworkInfo{
			NetworkClass: 1, Id: 1, Name: "ETH", ContractAddress: "0x0000000000000000000000000000000000000001",
			TokenPairs: []bridge.TokenPair{{
				TokenStandard: customZTS, TokenAddress: "0x00000000000000000000000000000000000000aa",
				Bridgeable: true, Redeemable: true, Owned: true, MinAmount: common.FromUint64(1), FeePercentage: 10_000,
			}},
		}); err != nil {
			t.Fatalf("SaveNetworkInfo: %v", err)
		}
		for _, entry := range bCtx.Changes().Entries() {
			if !entry.Deleted {
				if err := ms.GetAccountStore(types.BridgeContract).SetStorage(entry.Key[1:], entry.Value); err != nil {
					t.Fatalf("copy bridge storage: %v", err)
				}
			}
		}

		// Seed TokenInfo for customZTS so TokenContract recognizes it.
		tCtx := NewAccountVmContext(AccountVmContextConfig{
			Address: types.TokenContract, MomentumStore: ms, Params: h.params, SporkHeight: 1,
		})
		defer tCtx.Release()
		_ = token.SaveTokenInfo(tCtx, &token.TokenInfo{
			Owner: types.BridgeContract, TokenName: "Wrapped", TokenSymbol: "WZT", TokenDomain: "zenon.network",
			TotalSupply: common.FromUint64(1_000), MaxSupply: common.FromUint64(1_000_000),
			Decimals: 8, IsBurnable: true, IsMintable: true, TokenStandard: customZTS,
		})
		for _, entry := range tCtx.Changes().Entries() {
			if !entry.Deleted {
				_ = ms.GetAccountStore(types.TokenContract).SetStorage(entry.Key[1:], entry.Value)
			}
		}
	})

	// Activate BridgeAndLiquiditySpork at height 2 (enf=0 -> active at h >= 2).
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		seedSporkInStore(t, ms, types.BridgeAndLiquiditySpork, "BridgeAndLiquidity", true, 0)
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewFullRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)

	wrapData, _ := bridge.ABI().PackMethod("WrapToken", uint32(1), uint32(1), "0x00000000000000000000000000000000000000bb")
	wrapSend := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m2.Identifier(),
		Address: user.addr, ToAddress: types.BridgeContract,
		TokenStandard: customZTS, Amount: common.FromUint64(100),
		Data: wrapData, FusedPlasma: 73_500,
	}
	signAB(wrapSend, user)

	ms2, rel2 := h.mp.GetFrontierMomentumStore()
	m3Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m2.Hash, Height: 3, TimestampUnix: 1_700_000_020,
		Content: nom.NewMomentumContent([]*nom.AccountBlock{wrapSend}),
	}
	m3Tx, err := mvm.ApplyMomentum(ms2, &nom.DetailedMomentum{Momentum: m3Cand, AccountBlocks: []*nom.AccountBlock{wrapSend}}, ApplyMomentumOptions{
		NowUnix: 1_700_000_025, BuildChangesHash: true,
	})
	rel2()
	if err != nil {
		t.Fatalf("ApplyMomentum m3(WrapToken send): %v", err)
	}
	signMom(m3Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m3Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m3: %v", err)
	}

	vctx3 := verifier.NewPoolContext(h.mp, h.ap, h.params)
	crTx, rbCause, fErr := sup.GenerateContractReceive(vctx3, types.BridgeContract, wrapSend.Hash, m3Tx.Detailed.Momentum.Identifier(), nil)
	if fErr != nil || crTx == nil {
		t.Fatalf("GenerateContractReceive(WrapToken 100%% fee): fatal=%v tx=%v", fErr, crTx)
	}
	if !errors.Is(rbCause, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("P5-07 rollback cause = %v, want ErrInvalidTokenOrAmount (from VM Step 5 on 0-amount burn)", rbCause)
	}
	if len(crTx.Block.Data) != 8 || binary.BigEndian.Uint64(crTx.Block.Data) != 2 {
		t.Fatalf("P5-07 ContractReceive status = %x, want be_u64(2) rollback", crTx.Block.Data)
	}
	if len(crTx.Block.DescendantBlocks) != 1 || crTx.Block.DescendantBlocks[0].ToAddress != user.addr || crTx.Block.DescendantBlocks[0].Amount != common.FromUint64(100) {
		t.Fatalf("P5-07 expected 1 refund descendant returning 100 to user, got %+v", crTx.Block.DescendantBlocks)
	}
}

// TestP5_08_P5_09_LiquidityFundAndBurnZnnInVMStep5 verifies P5-08 and P5-09
// end-to-end through Supervisor.ApplyBlock + GenerateContractReceive:
//  1. Liquidity.Fund(100, 0) and Fund(0, 100) with Amount > 0 pass send validation,
//     emit both Donate descendants, and roll back in VM Step 5 with ErrInvalidTokenOrAmount
//     plus a refund descendant returning Amount to sender.
//  2. Liquidity.Fund(100, 50) and Liquidity.BurnZnn(50) with Amount > 0 succeed cleanly!
func TestP5_08_P5_09_LiquidityFundAndBurnZnnInVMStep5(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)

	h.commitGenesis(func(ms *chain.MomentumStore) {
		seedFusedQsr(t, ms, h.sporkKP.addr, 50_000_000_000)
		_ = ms.GetAccountStore(h.sporkKP.addr).AddBalance(types.ZnnTokenStandard, common.FromUint64(1_000))
		_ = ms.GetAccountStore(types.LiquidityContract).AddBalance(types.ZnnTokenStandard, common.FromUint64(10_000))
		_ = ms.GetAccountStore(types.LiquidityContract).AddBalance(types.QsrTokenStandard, common.FromUint64(10_000))
	})
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		seedSporkInStore(t, ms, types.AcceleratorSpork, "Accelerator", true, 0)
		seedSporkInStore(t, ms, types.BridgeAndLiquiditySpork, "BridgeAndLiquidity", true, 0)
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewFullRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)

	d1, _ := liquidity.ABI().PackMethod("Fund", common.FromUint64(100), common.FromUint64(0))
	d2, _ := liquidity.ABI().PackMethod("Fund", common.FromUint64(0), common.FromUint64(100))
	d3, _ := liquidity.ABI().PackMethod("Fund", common.FromUint64(100), common.FromUint64(50))
	d4, _ := liquidity.ABI().PackMethod("BurnZnn", common.FromUint64(50))

	datas := [][]byte{d1, d2, d3, d4}
	sends := make([]*nom.AccountBlock, 0, 4)
	prevH := types.ZeroHash
	for i, d := range datas {
		blk := &nom.AccountBlock{
			Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
			Height: uint64(i + 1), PreviousHash: prevH, MomentumAcknowledged: m2.Identifier(),
			Address: h.sporkKP.addr, ToAddress: types.LiquidityContract,
			TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(5),
			Data: d, FusedPlasma: 73_500,
		}
		signAB(blk, h.sporkKP)
		prevH = blk.Hash
		sends = append(sends, blk)
	}

	ms2, rel2 := h.mp.GetFrontierMomentumStore()
	m3Blocks := sortAccountBlocks(sends)
	m3Cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m2.Hash, Height: 3, TimestampUnix: 1_700_000_020,
		Content: nom.NewMomentumContent(m3Blocks),
	}
	m3Tx, err := mvm.ApplyMomentum(ms2, &nom.DetailedMomentum{Momentum: m3Cand, AccountBlocks: m3Blocks}, ApplyMomentumOptions{
		NowUnix: 1_700_000_025, BuildChangesHash: true,
	})
	rel2()
	if err != nil {
		t.Fatalf("ApplyMomentum m3(Liquidity Fund/BurnZnn with Amount>0): %v", err)
	}
	signMom(m3Tx.Detailed.Momentum, h.producer)
	if err := h.mp.AddMomentumTransaction(m3Tx); err != nil {
		t.Fatalf("AddMomentumTransaction m3: %v", err)
	}

	prevMom := m3Tx.Detailed.Momentum
	ts := uint64(1_700_000_030)
	for i, sendBlk := range sends {
		vctx := verifier.NewPoolContext(h.mp, h.ap, h.params)
		crTx, rbCause, fErr := sup.GenerateContractReceive(vctx, types.LiquidityContract, sendBlk.Hash, m3Tx.Detailed.Momentum.Identifier(), nil)
		if fErr != nil || crTx == nil {
			t.Fatalf("send #%d GenerateContractReceive: fatal=%v tx=%v", i+1, fErr, crTx)
		}
		switch i {
		case 0, 1: // Fund(100,0) and Fund(0,100): Step 5 rollback + 5 ZNN refund!
			if !errors.Is(rbCause, vmerr.ErrInvalidTokenOrAmount) {
				t.Fatalf("P5-08 send #%d rollback cause = %v, want ErrInvalidTokenOrAmount", i+1, rbCause)
			}
			if len(crTx.Block.Data) != 8 || binary.BigEndian.Uint64(crTx.Block.Data) != 2 {
				t.Fatalf("P5-08 send #%d status = %x, want be_u64(2)", i+1, crTx.Block.Data)
			}
			if len(crTx.Block.DescendantBlocks) != 1 || crTx.Block.DescendantBlocks[0].ToAddress != h.sporkKP.addr || crTx.Block.DescendantBlocks[0].Amount != common.FromUint64(5) {
				t.Fatalf("P5-08 send #%d expected 1 refund descendant (5 ZNN), got %+v", i+1, crTx.Block.DescendantBlocks)
			}
		case 2: // Fund(100, 50) with Amount=5 ZNN: succeeds with 2 Donate descendants!
			if rbCause != nil || binary.BigEndian.Uint64(crTx.Block.Data) != 1 || len(crTx.Block.DescendantBlocks) != 2 {
				t.Fatalf("P5-09 Fund(100,50) with Amount=5 ZNN: rb=%v status=%x descs=%d", rbCause, crTx.Block.Data, len(crTx.Block.DescendantBlocks))
			}
		case 3: // BurnZnn(50) with Amount=5 ZNN: succeeds with 1 Burn descendant!
			if rbCause != nil || binary.BigEndian.Uint64(crTx.Block.Data) != 1 || len(crTx.Block.DescendantBlocks) != 1 {
				t.Fatalf("P5-09 BurnZnn(50) with Amount=5 ZNN: rb=%v status=%x descs=%d", rbCause, crTx.Block.Data, len(crTx.Block.DescendantBlocks))
			}
		}

		// Commit ContractReceive so LiquidityContract FIFO sequencer advances to the next send!
		msCur, relCur := h.mp.GetFrontierMomentumStore()
		cand := &nom.Momentum{
			Version: 1, ChainIdentifier: 1, PreviousHash: prevMom.Hash, Height: prevMom.Height + 1, TimestampUnix: ts,
			Content: nom.NewMomentumContent([]*nom.AccountBlock{crTx.Block}),
		}
		// Receives #2..#4 acknowledge m3 while the parent has advanced: delayed
		// receives MUST re-execute at their m3 snapshot (issue #74 / LUP-225).
		nextTx, err := mvm.ApplyMomentum(msCur, &nom.DetailedMomentum{Momentum: cand, AccountBlocks: []*nom.AccountBlock{crTx.Block}}, ApplyMomentumOptions{
			NowUnix: ts + 5, BuildChangesHash: true, StoreLoader: h.mp.GetMomentumStoreAt,
		})
		relCur()
		if err != nil {
			t.Fatalf("ApplyMomentum commit cr #%d: %v", i+1, err)
		}
		signMom(nextTx.Detailed.Momentum, h.producer)
		if err := h.mp.AddMomentumTransaction(nextTx); err != nil {
			t.Fatalf("AddMomentumTransaction cr #%d: %v", i+1, err)
		}
		prevMom = nextTx.Detailed.Momentum
		ts += 10
	}
}

// TestP4_04_UncommittedBodyTamperingMarkedBodyDeliveryError verifies P4-04
// residual: tampering with uncommitted AccountBlock body bytes (signature,
// pubkey, data/amount, ChangesHash) while keeping Momentum.Header & Content
// intact returns a validation verdict marked with IsBodyDeliveryError == true
// (so ReorgManager does NOT blacklist the canonical momentum hash), while
// empty-momentum ChangesHash, header defects, and seal errors remain unmarked.
func TestP4_04_UncommittedBodyTamperingMarkedBodyDeliveryError(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0xe1)
	bob := newKP(0xe2)

	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedFusedQsr(t, ms, alice.addr, 10_000_000_000)
		_ = ms.GetAccountStore(alice.addr).AddBalance(types.ZnnTokenStandard, common.FromUint64(500))
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewFullRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)

	blk := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m1.Identifier(),
		Address: alice.addr, ToAddress: bob.addr,
		TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(10),
		FusedPlasma: 21_000,
	}
	signAB(blk, alice)

	ms1, rel1 := h.mp.GetFrontierMomentumStore()
	defer rel1()

	cand := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m1.Hash, Height: 2, TimestampUnix: 1_700_000_010,
		Content: nom.NewMomentumContent([]*nom.AccountBlock{blk}),
	}
	builtTx, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{Momentum: cand, AccountBlocks: []*nom.AccountBlock{blk}}, ApplyMomentumOptions{
		NowUnix: 1_700_000_015, BuildChangesHash: true,
	})
	if err != nil {
		t.Fatalf("ApplyMomentum build: %v", err)
	}
	signMom(builtTx.Detailed.Momentum, h.producer)

	tamperCases := []struct {
		name   string
		mutate func(*nom.AccountBlock)
		want   error
	}{
		{
			name:   "flipped_signature",
			mutate: func(b *nom.AccountBlock) { b.Signature[0] ^= 0xff },
			want:   vmerr.ErrABSignatureInvalid,
		},
		{
			name:   "flipped_pubkey",
			mutate: func(b *nom.AccountBlock) { b.PublicKey[0] ^= 0xff },
			want:   vmerr.ErrABSignatureInvalid,
		},
		{
			name:   "altered_amount_same_hash",
			mutate: func(b *nom.AccountBlock) { b.Amount = common.FromUint64(99) },
			want:   vmerr.ErrABHashInvalid,
		},
		{
			name:   "altered_account_changes_hash",
			mutate: func(b *nom.AccountBlock) { b.ChangesHash[0] ^= 0x01 },
			want:   vmerr.ErrMChangesHashInvalid,
		},
	}

	for _, tc := range tamperCases {
		t.Run(tc.name, func(t *testing.T) {
			badBlk := builtTx.Detailed.AccountBlocks[0].Copy()
			tc.mutate(badBlk)
			_, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{
				Momentum:      builtTx.Detailed.Momentum,
				AccountBlocks: []*nom.AccountBlock{badBlk},
			}, ApplyMomentumOptions{NowUnix: 1_700_000_015})
			if !errors.Is(err, tc.want) {
				t.Fatalf("%s: got %v, want %v", tc.name, err, tc.want)
			}
			if !vmerr.IsBodyDeliveryError(err) || !vmerr.IsValidationError(err) {
				t.Fatalf("%s: IsBodyDeliveryError=%v IsValidationError=%v, want true/true",
					tc.name, vmerr.IsBodyDeliveryError(err), vmerr.IsValidationError(err))
			}
		})
	}

	// Contrast 1: empty momentum with wrong ChangesHash MUST NOT be marked body delivery!
	emptyBad := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m1.Hash, Height: 2, TimestampUnix: 1_700_000_010,
		ChangesHash: types.Hash{0xde, 0xad},
	}
	signMom(emptyBad, h.producer)
	if _, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{Momentum: emptyBad}, ApplyMomentumOptions{
		NowUnix: 1_700_000_015,
	}); !errors.Is(err, vmerr.ErrMChangesHashInvalid) || vmerr.IsBodyDeliveryError(err) {
		t.Fatalf("empty momentum bad ChangesHash: err=%v body=%v, want ErrMChangesHashInvalid + body=false",
			err, vmerr.IsBodyDeliveryError(err))
	}

	// Contrast 2: header defect (bad Version) and bad producer seal MUST NOT be marked body delivery!
	badVer := builtTx.Detailed.Momentum.Copy()
	badVer.Version = 99
	if _, err := mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{
		Momentum: badVer, AccountBlocks: builtTx.Detailed.AccountBlocks,
	}, ApplyMomentumOptions{NowUnix: 1_700_000_015}); !errors.Is(err, vmerr.ErrMVersionInvalid) || vmerr.IsBodyDeliveryError(err) {
		t.Fatalf("header bad Version: err=%v body=%v, want ErrMVersionInvalid + body=false",
			err, vmerr.IsBodyDeliveryError(err))
	}
	if _, err := mvm.ApplyMomentum(ms1, builtTx.Detailed, ApplyMomentumOptions{
		NowUnix: 1_700_000_015, SealVerifier: testSealVerifier{err: engine.ErrMProducerInvalid},
	}); !errors.Is(err, vmerr.ErrMProducerInvalid) || vmerr.IsBodyDeliveryError(err) {
		t.Fatalf("bad producer seal: err=%v body=%v, want vmerr.ErrMProducerInvalid + body=false",
			err, vmerr.IsBodyDeliveryError(err))
	}
}

// TestP6_09_ResolvePlasmaSnapshotUsesChainCacheWhenFrontierAhead verifies P6-09
// residual: during coalesced sync chunks where the staged MomentumStore frontier
// (h=5) is ahead of ChainCache (h=3), resolvePlasmaSnapshot still hits ChainCache
// in O(log H) for any canonical MA with ma.Height <= cc.Height() (avoiding
// StoreLoader rollback-patch walks), while refusing ChainCache if cc's tip is
// NOT canonical in ms.
func TestP6_09_ResolvePlasmaSnapshotUsesChainCacheWhenFrontierAhead(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0xf1)
	bob := newKP(0xf2)

	h.commitGenesis(nil) // h=1
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
		seedFusedQsr(t, ms, alice.addr, 2_000_000_000) // 20 QSR = 42,000 plasma at h=2!
	})
	m3 := h.commitCustomMomentum(1_700_000_020, 1, 0, 0, nil) // h=3: ChainCache tip is now (m3.Hash, 3)

	if h.chainCache.Height() != 3 || h.chainCache.Hash() != m3.Hash {
		t.Fatalf("expected ChainCache at h=3, got (%d, %s)", h.chainCache.Height(), h.chainCache.Hash())
	}

	// Stage heights 4 & 5 in a MomentumStore overlay on top of ms3 WITHOUT advancing ChainCache!
	ms3, rel3 := h.mp.GetFrontierMomentumStore()
	defer rel3()

	ov := storage.NewFlatOverlay(&momentumStoreKVReader{ms: ms3}, nil, nil)
	stagedMS := chain.NewMomentumStoreOverlay(ov, nil, nil)
	m4 := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m3.Hash, Height: 4, TimestampUnix: 1_700_000_030,
		ChangesHash: storage.NewPatch().PatchHash(),
	}
	signMom(m4, h.producer)
	if err := stagedMS.SetFrontier(m4); err != nil {
		t.Fatalf("SetFrontier m4: %v", err)
	}
	m5 := &nom.Momentum{
		Version: 1, ChainIdentifier: 1, PreviousHash: m4.Hash, Height: 5, TimestampUnix: 1_700_000_040,
		ChangesHash: storage.NewPatch().PatchHash(),
	}
	signMom(m5, h.producer)
	if err := stagedMS.SetFrontier(m5); err != nil {
		t.Fatalf("SetFrontier m5: %v", err)
	}

	// StoreLoader panics if called — proving Priority 2 ChainCache handled ma=m2 directly!
	storeLoaderCalled := false
	panicLoader := func(hh types.HashHeight) (*chain.MomentumStore, func(), error) {
		storeLoaderCalled = true
		return nil, nil, errors.New("StoreLoader must NOT be called when ChainCache tip is canonical ancestor")
	}

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewFullRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	blk := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m2.Identifier(), // h=2 <= cc.Height()=3 < stagedMS.Height=5
		Address: alice.addr, ToAddress: bob.addr,
		FusedPlasma: 21_000,
	}
	signAB(blk, alice)

	vctx := verifier.NewStoreContext(stagedMS, nil, nil, h.params).WithMomentumStoreLoader(panicLoader)
	if _, err := sup.ApplyBlock(vctx, blk, ApplyOptions{
		External: true, StoreLoader: panicLoader, MomentumStore: stagedMS,
	}); err != nil {
		t.Fatalf("P6-09 ApplyBlock with staged frontier h=5 > ChainCache h=3 failed: %v", err)
	}
	if storeLoaderCalled {
		t.Fatalf("P6-09 StoreLoader was unexpectedly called instead of O(log H) ChainCache")
	}
}

// TestPhase2_Finding3_SupervisorSporkAtAcknowledgedHeight verifies Phase 2
// Finding 3 in AccountVmContext: when a spork lands at height 5 with
// EnforcementHeight = 3, AccountVmContext anchored at SporkHeight = 3 or 4
// sees the spork as INACTIVE (mask 0), while SporkHeight = 5 sees it ACTIVE.
func TestPhase2_Finding3_SupervisorSporkAtAcknowledgedHeight(t *testing.T) {
	t.Parallel()
	h := newSupHarness(t, nil)
	alice := newKP(0xf5)

	h.commitGenesis(nil)                                // h=1
	h.commitCustomMomentum(1_700_000_010, 1, 0, 0, nil) // h=2
	h.commitCustomMomentum(1_700_000_020, 1, 0, 0, nil) // h=3
	h.commitCustomMomentum(1_700_000_030, 1, 0, 0, nil) // h=4
	h.commitCustomMomentum(1_700_000_040, 1, 0, 0, func(ms *chain.MomentumStore) {
		seedSporkInStore(t, ms, types.AcceleratorSpork, "Accelerator", true, 3)
		seedSporkInStore(t, ms, types.DynamicPlasmaSpork, "DynamicPlasma", true, 3)
	}) // h=5: landed at 5 with EnforcementHeight=3!

	ms5, rel5 := h.mp.GetFrontierMomentumStore()
	defer rel5()

	for _, ht := range []uint64{2, 3, 4} {
		ctx := NewAccountVmContext(AccountVmContextConfig{
			Address: alice.addr, MomentumStore: ms5, Params: h.params, SporkHeight: ht,
		})
		active, err := ctx.IsSporkActiveErr(types.DynamicPlasmaSpork)
		mask, mErr := ctx.SporkMaskErr()
		ctx.Release()
		if err != nil || active || mErr != nil || mask != 0 {
			t.Fatalf("h=%d (landed=5, enf=3): active=(%v,%v) mask=(%d,%v), want (false,nil)/(0,nil)",
				ht, active, err, mask, mErr)
		}
	}

	ctx5 := NewAccountVmContext(AccountVmContextConfig{
		Address: alice.addr, MomentumStore: ms5, Params: h.params, SporkHeight: 5,
	})
	defer ctx5.Release()
	active5, err := ctx5.IsSporkActiveErr(types.DynamicPlasmaSpork)
	mask5, mErr := ctx5.SporkMaskErr()
	wantMask := common.SporkVariantKey(true, false, false, true, false)
	if err != nil || !active5 || mErr != nil || mask5 != wantMask {
		t.Fatalf("h=5 (landed=5, enf=3): active=(%v,%v) mask=(%d,%v), want (true,nil)/(%d,nil)",
			active5, err, mask5, mErr, wantMask)
	}
}

// TestAuditRemoveTokenPairZeroZTS verifies V-8 parity with go-zenon across
// mainnet-now (00111), mainnet+DP (01111), and all-sporks (11111): an
// unprivileged account's zero-amount, zero-ZTS Bridge.RemoveTokenPair send is
// admitted through Supervisor.ApplyBlock and MomentumVM.ApplyMomentum, then
// cleanly rolls back with ErrPermissionDenied on ContractReceive, while
// Bridge.SetTokenPair with zero ZTS remains rejected with ErrForbiddenParam
// (issue #151).
func TestAuditRemoveTokenPairZeroZTS(t *testing.T) {
	t.Parallel()

	const validTokenAddr = "0x1111111111111111111111111111111111111111"
	rmZeroData, err := bridge.ABI().PackMethod(
		"RemoveTokenPair",
		bridge.NetworkClassEVM, uint32(1), types.ZeroTokenStandard, validTokenAddr,
	)
	if err != nil {
		t.Fatalf("PackMethod RemoveTokenPair(ZeroZTS): %v", err)
	}
	setZeroData, err := bridge.ABI().PackMethod(
		"SetTokenPair",
		bridge.NetworkClassEVM, uint32(1), types.ZeroTokenStandard, validTokenAddr,
		true, true, false, common.FromUint64(1), uint32(0), uint32(1), `{}`,
	)
	if err != nil {
		t.Fatalf("PackMethod SetTokenPair(ZeroZTS): %v", err)
	}

	cases := []struct {
		name     string
		enableDP bool
		enablePT bool
		wantMask uint8
	}{
		{
			name:     "mask_00111_mainnet_now",
			enableDP: false,
			enablePT: false,
			wantMask: common.SporkVariantKey(true, true, true, false, false),
		},
		{
			name:     "mask_01111_mainnet_plus_dp",
			enableDP: true,
			enablePT: false,
			wantMask: common.SporkVariantKey(true, true, true, true, false),
		},
		{
			name:     "mask_11111_all_sporks",
			enableDP: true,
			enablePT: true,
			wantMask: common.SporkVariantKey(true, true, true, true, true),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSupHarness(t, nil)
			attacker := newKP(0xe8)

			h.commitGenesis(func(ms *chain.MomentumStore) {
				seedFusedQsr(t, ms, attacker.addr, 10_000_000_000)
			})
			m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, func(ms *chain.MomentumStore) {
				seedSporkInStore(t, ms, types.AcceleratorSpork, "Accelerator", true, 2)
				seedSporkInStore(t, ms, types.BridgeAndLiquiditySpork, "BridgeAndLiquidity", true, 2)
				seedSporkInStore(t, ms, types.HtlcSpork, "Htlc", true, 2)
				if tc.enableDP {
					seedSporkInStore(t, ms, types.DynamicPlasmaSpork, "DynamicPlasma", true, 2)
				}
				if tc.enablePT {
					seedSporkInStore(t, ms, types.PtlcSpork, "Ptlc", true, 2)
				}
			})

			// Confirm the seeded momentum store evaluates to the exact expected spork mask.
			ms2, rel2 := h.mp.GetFrontierMomentumStore()
			chkCtx := NewAccountVmContext(AccountVmContextConfig{
				Address: attacker.addr, MomentumStore: ms2, Params: h.params, SporkHeight: m2.Height,
			})
			gotMask, mErr := chkCtx.SporkMaskErr()
			chkCtx.Release()
			if mErr != nil || gotMask != tc.wantMask {
				rel2()
				t.Fatalf("spork mask = (%05b, %v), want (%05b, nil)", gotMask, mErr, tc.wantMask)
			}

			sup := NewSupervisor(SupervisorConfig{
				Registry:   NewFullRegistry(h.params),
				Params:     h.params,
				ChainCache: h.chainCache,
			})
			mvm := NewMomentumVM(sup)

			rmSend := &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      1,
				BlockType:            nom.BlockTypeUserSend,
				Height:               1,
				MomentumAcknowledged: m2.Identifier(),
				Address:              attacker.addr,
				ToAddress:            types.BridgeContract,
				TokenStandard:        types.ZeroTokenStandard,
				Amount:               common.ZeroUint256(),
				Data:                 append([]byte(nil), rmZeroData...),
			}
			rmBasePlasma, err := pow.GetBasePlasmaForAccountBlock(rmSend, tc.wantMask)
			if err != nil {
				rel2()
				t.Fatalf("GetBasePlasmaForAccountBlock(RemoveTokenPair): %v", err)
			}
			rmSend.FusedPlasma = rmBasePlasma
			signAB(rmSend, attacker)

			// 1. Pre-DynamicPlasmaSpork send admission accepts ZeroZTS; post-DynamicPlasmaSpork
			//    checkSporkGatedSendRules rejects ZeroZTS with ErrForbiddenParam (#151, #167).
			vctx1 := verifier.NewPoolContext(h.mp, h.ap, h.params)
			sendTx, err := sup.ApplyBlock(vctx1, rmSend, ApplyOptions{External: true})
			if tc.enableDP {
				if !errors.Is(err, vmerr.ErrForbiddenParam) {
					rel2()
					t.Fatalf("ApplyBlock(RemoveTokenPair ZeroZTS) post-DP: got %v, want ErrForbiddenParam", err)
				}
			} else {
				if err != nil {
					rel2()
					t.Fatalf("ApplyBlock(RemoveTokenPair ZeroZTS) pre-DP: got %v, want nil", err)
				}
				assertZeroZTSBalanceEntryInPatch(t, tc.name+"/RemoveTokenPair(ZeroZTS)", sendTx.Changes)
			}

			// 2. SetTokenPair with ZeroTokenStandard MUST always be rejected on send admission.
			setSend := &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      1,
				BlockType:            nom.BlockTypeUserSend,
				Height:               1,
				MomentumAcknowledged: m2.Identifier(),
				Address:              attacker.addr,
				ToAddress:            types.BridgeContract,
				TokenStandard:        types.ZeroTokenStandard,
				Amount:               common.ZeroUint256(),
				Data:                 append([]byte(nil), setZeroData...),
			}
			setBasePlasma, err := pow.GetBasePlasmaForAccountBlock(setSend, tc.wantMask)
			if err != nil {
				rel2()
				t.Fatalf("GetBasePlasmaForAccountBlock(SetTokenPair): %v", err)
			}
			setSend.FusedPlasma = setBasePlasma
			signAB(setSend, attacker)
			if _, err := sup.ApplyBlock(vctx1, setSend, ApplyOptions{External: true}); !errors.Is(err, vmerr.ErrForbiddenParam) {
				rel2()
				t.Fatalf("ApplyBlock(SetTokenPair ZeroZTS): got %v, want ErrForbiddenParam", err)
			}

			// 3. One-block momentum containing the zero-ZTS RemoveTokenPair send:
			//    valid pre-DP, rejected with ErrForbiddenParam post-DP.
			m3Blocks := []*nom.AccountBlock{rmSend}
			m3Cand := &nom.Momentum{
				Version:         1,
				ChainIdentifier: 1,
				PreviousHash:    m2.Hash,
				Height:          3,
				TimestampUnix:   1_700_000_020,
				Content:         nom.NewMomentumContent(m3Blocks),
			}
			if tc.enableDP {
				m3Cand.Version = 2
				m3Cand.NextFusionPrice = pow.MinResourcePrice
				m3Cand.NextWorkPrice = pow.MinResourcePrice
			}
			m3Tx, err := mvm.ApplyMomentum(ms2, &nom.DetailedMomentum{
				Momentum:      m3Cand,
				AccountBlocks: m3Blocks,
			}, ApplyMomentumOptions{
				NowUnix:          1_700_000_025,
				BuildChangesHash: true,
			})
			rel2()
			if tc.enableDP {
				if !errors.Is(err, vmerr.ErrForbiddenParam) {
					t.Fatalf("ApplyMomentum(1-block RemoveTokenPair ZeroZTS) post-DP: got %v, want ErrForbiddenParam", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ApplyMomentum(1-block RemoveTokenPair ZeroZTS) pre-DP: got %v, want nil", err)
			}
			signMom(m3Tx.Detailed.Momentum, h.producer)
			if err := h.mp.AddMomentumTransaction(m3Tx); err != nil {
				t.Fatalf("AddMomentumTransaction m3: %v", err)
			}

			// 4. Subsequent Bridge ContractReceive rolls back cleanly with ErrPermissionDenied.
			vctx2 := verifier.NewPoolContext(h.mp, h.ap, h.params)
			recvTx, rollbackCause, fatalErr := sup.GenerateContractReceive(
				vctx2,
				types.BridgeContract,
				rmSend.Hash,
				m3Tx.Detailed.Momentum.Identifier(),
				nil,
			)
			if fatalErr != nil {
				t.Fatalf("GenerateContractReceive fatalErr = %v, want nil", fatalErr)
			}
			if !errors.Is(rollbackCause, vmerr.ErrPermissionDenied) {
				t.Fatalf("GenerateContractReceive rollbackCause = %v, want ErrPermissionDenied", rollbackCause)
			}
			if recvTx == nil || recvTx.Block == nil || recvTx.Block.BlockType != nom.BlockTypeContractReceive {
				t.Fatalf("GenerateContractReceive returned unexpected tx: %+v", recvTx)
			}
		})
	}
}
