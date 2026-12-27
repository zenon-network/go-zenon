package pillar

import (
	"bytes"
	"context"
	"errors"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

// Compile-time checks verifying *protocol.ProtocolManager and *ContentSelector
// satisfy PillarWorker's interfaces directly without adapters.
var (
	_ MomentumBroadcaster = (*protocol.ProtocolManager)(nil)
	_ TxBroadcaster       = (*protocol.ProtocolManager)(nil)
	_ MomentumBuilder     = (*ContentSelector)(nil)
)

// -----------------------------------------------------------------------------
// Test Helpers
// -----------------------------------------------------------------------------

func testKeyPair(t *testing.T, seedByte byte) *wallet.KeyPair {
	t.Helper()
	var seed [32]byte
	for i := range seed {
		seed[i] = seedByte + byte(i)
	}
	pub, priv, err := crypto.Ed25519KeyPairFromSeed(seed[:])
	if err != nil {
		t.Fatalf("Ed25519KeyPairFromSeed: %v", err)
	}
	return &wallet.KeyPair{
		Public:  pub,
		Private: priv,
		Address: types.PubKeyToAddress(pub),
	}
}

func testUserAddr(seed byte) types.Address {
	var seedBuf [32]byte
	for i := range seedBuf {
		seedBuf[i] = seed ^ byte(i*17+3)
	}
	pub, _, _ := crypto.Ed25519KeyPairFromSeed(seedBuf[:])
	return types.PubKeyToAddress(pub)
}

func makeSyntheticUserBlock(
	addr types.Address,
	prev types.HashHeight,
	fusedPlasma uint64,
	basePlasma uint64,
	data []byte,
) *nom.AccountBlock {
	b := &nom.AccountBlock{
		Version:         1,
		ChainIdentifier: 1,
		BlockType:       nom.BlockTypeUserSend,
		PreviousHash:    prev.Hash,
		Height:          prev.Height + 1,
		Address:         addr,
		ToAddress:       testUserAddr(0xee),
		TokenStandard:   types.ZnnTokenStandard,
		Amount:          common.FromUint64(1),
		Data:            data,
		FusedPlasma:     fusedPlasma,
		BasePlasma:      basePlasma,
		TotalPlasma:     fusedPlasma,
	}
	b.Hash = b.ComputeHash()
	return b
}

func makeSyntheticContractBlock(
	addr types.Address,
	blockType uint64,
	prev types.HashHeight,
	fromHash types.Hash,
	data []byte,
) *nom.AccountBlock {
	b := &nom.AccountBlock{
		Version:         1,
		ChainIdentifier: 1,
		BlockType:       blockType,
		PreviousHash:    prev.Hash,
		Height:          prev.Height + 1,
		Address:         addr,
		Data:            data,
	}
	if blockType == nom.BlockTypeContractSend {
		b.ToAddress = testUserAddr(0xdd)
		b.TokenStandard = types.ZnnTokenStandard
		b.Amount = common.FromUint64(10)
	} else {
		b.FromBlockHash = fromHash
	}
	b.Hash = b.ComputeHash()
	return b
}

type testLedger struct {
	t        *testing.T
	params   *common.ProtocolParams
	eng      storage.KVEngine
	nomStore *storage.VersionedStore
	mp       *chain.MomentumPool
	ap       *chain.AccountPool
	sup      *supervisor.Supervisor
	mvm      *supervisor.MomentumVM
	producer *wallet.KeyPair
}

func newTestLedger(t *testing.T, params *common.ProtocolParams, genesisTs uint64) *testLedger {
	t.Helper()
	if params == nil {
		params = common.AlphanetParams()
	}
	eng := storage.NewMemEngine()
	t.Cleanup(func() { _ = eng.Close() })

	nomStore, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	ap := chain.NewAccountPool(nomStore)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    nomStore,
		AccountPool: ap,
		Params:      params,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	t.Cleanup(func() { _ = mp.Close() })

	sup := supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Registry: supervisor.NewFullRegistry(params),
		Params:   params,
	})
	mvm := supervisor.NewMomentumVM(sup)
	producer := testKeyPair(t, 0x01)

	tl := &testLedger{
		t:        t,
		params:   params,
		eng:      eng,
		nomStore: nomStore,
		mp:       mp,
		ap:       ap,
		sup:      sup,
		mvm:      mvm,
		producer: producer,
	}
	tl.commitGenesis(genesisTs, nil)
	return tl
}

func (tl *testLedger) commitGenesis(genesisTs uint64, initPatchFn func(p *storage.Patch)) {
	tl.t.Helper()
	p := storage.NewPatch()
	if initPatchFn != nil {
		initPatchFn(p)
	}
	m := &nom.Momentum{
		Version:         tl.params.Config().MomentumVersionV1,
		ChainIdentifier: tl.params.ChainIdentifier(),
		Height:          1,
		TimestampUnix:   genesisTs,
		ChangesHash:     p.PatchHash(),
		PublicKey:       append([]byte(nil), tl.producer.Public...),
	}
	m.Hash = m.ComputeHash()
	sig, err := tl.producer.Sign(m.Hash[:])
	if err != nil {
		tl.t.Fatalf("sign genesis: %v", err)
	}
	m.Signature = sig[:]

	tx := &chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m},
		Changes:  p,
	}
	if err := tl.mp.AddMomentumTransaction(tx); err != nil {
		tl.t.Fatalf("AddMomentumTransaction genesis: %v", err)
	}
}

func (tl *testLedger) commitStatePatch(ts uint64, isDP bool, nextF, nextW uint64, mutFn func(p *storage.Patch)) *nom.Momentum {
	tl.t.Helper()
	parent, err := tl.mp.Frontier()
	if err != nil {
		tl.t.Fatalf("Frontier: %v", err)
	}
	p := storage.NewPatch()
	if mutFn != nil {
		mutFn(p)
	}
	ver := tl.params.Config().MomentumVersionV1
	if isDP {
		ver = tl.params.Config().MomentumVersionV2
	}
	m := &nom.Momentum{
		Version:         ver,
		ChainIdentifier: parent.ChainIdentifier,
		PreviousHash:    parent.Hash,
		Height:          parent.Height + 1,
		TimestampUnix:   ts,
		ChangesHash:     p.PatchHash(),
		PublicKey:       append([]byte(nil), tl.producer.Public...),
		NextFusionPrice: nextF,
		NextWorkPrice:   nextW,
	}
	m.Hash = m.ComputeHash()
	sig, err := tl.producer.Sign(m.Hash[:])
	if err != nil {
		tl.t.Fatalf("sign momentum: %v", err)
	}
	m.Signature = sig[:]

	tx := &chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m},
		Changes:  p,
	}
	if err := tl.mp.AddMomentumTransaction(tx); err != nil {
		tl.t.Fatalf("AddMomentumTransaction h=%d: %v", m.Height, err)
	}
	return m
}

func (tl *testLedger) putFusedQsr(p *storage.Patch, beneficiary types.Address, qsrAmount common.Uint256) {
	tl.t.Helper()
	packed, err := plasma.ABI().PackVariable("fusedAmount", qsrAmount)
	if err != nil {
		tl.t.Fatalf("PackVariable fusedAmount: %v", err)
	}
	k := plasma.FusedAmountKey(beneficiary)
	pref := chain.AccountStorePrefix(types.PlasmaContract)
	full := make([]byte, 0, len(pref)+1+len(k))
	full = append(full, pref[:]...)
	full = append(full, chain.PrefixAccountContractStorage)
	full = append(full, k[:]...)
	p.Put(full, packed)
}

func (tl *testLedger) putBalance(p *storage.Patch, addr types.Address, zts types.ZenonTokenStandard, amount common.Uint256) {
	tl.t.Helper()
	b32 := amount.ToBytes32()
	pref := chain.AccountStorePrefix(addr)
	full := make([]byte, 0, len(pref)+1+types.ZTSSize)
	full = append(full, pref[:]...)
	full = append(full, chain.PrefixAccountBalance)
	full = append(full, zts[:]...)
	p.Put(full, b32[:])
	if zts == types.ZnnTokenStandard {
		var znnKey [1 + types.AddressSize]byte
		znnKey[0] = chain.PrefixMomentumZnnBalance
		copy(znnKey[1:], addr[:])
		p.Put(znnKey[:], b32[:])
	}
}

func (tl *testLedger) putActiveSpork(p *storage.Patch, id types.Hash, name string, enforcementHeight uint64) {
	tl.t.Helper()
	packed, err := spork.ABI().PackVariable("sporkInfo", id, name, "test spork", true, enforcementHeight)
	if err != nil {
		tl.t.Fatalf("PackVariable sporkInfo: %v", err)
	}
	var key [1 + types.AddressSize + 1 + 1 + types.HashSize]byte
	pref := chain.AccountStorePrefix(types.SporkContract)
	copy(key[:], pref[:])
	key[len(pref)] = chain.PrefixAccountContractStorage
	key[len(pref)+1] = spork.PrefixSporkInfo
	copy(key[len(pref)+2:], id[:])
	p.Put(key[:], packed)
}

func (tl *testLedger) signAndPoolUserSend(
	kp *wallet.KeyPair,
	to types.Address,
	zts types.ZenonTokenStandard,
	amount common.Uint256,
	data []byte,
	fusedPlasma uint64,
	ma types.HashHeight,
) *nom.AccountBlock {
	tl.t.Helper()
	as, releaseAS := tl.ap.GetFrontierAccountStore(kp.Address)
	prevHH, err := as.Identifier()
	releaseAS()
	if err != nil {
		tl.t.Fatalf("GetFrontierAccountStore: %v", err)
	}

	ms, releaseMS := tl.mp.GetFrontierMomentumStore()
	frontier, err := ms.Frontier()
	if err != nil {
		releaseMS()
		tl.t.Fatalf("Frontier: %v", err)
	}
	isDP := frontier.Height > 1 && ms.IsSporkActive(types.DynamicPlasmaSpork)
	pF, pW := pow.ActivePrices(frontier.Version, frontier.NextFusionPrice, frontier.NextWorkPrice)

	if ma == types.ZeroHashHeight {
		ma = frontier.Identifier()
	}

	blk := &nom.AccountBlock{
		Version:              tl.params.Config().AccountBlockVersion,
		ChainIdentifier:      frontier.ChainIdentifier,
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         prevHH.Hash,
		Height:               prevHH.Height + 1,
		MomentumAcknowledged: ma,
		Address:              kp.Address,
		ToAddress:            to,
		TokenStandard:        zts,
		Amount:               amount,
		Data:                 data,
		FusedPlasma:          fusedPlasma,
		PublicKey:            append([]byte(nil), kp.Public...),
	}
	blk.Hash = blk.ComputeHash()
	sig, err := kp.Sign(blk.Hash[:])
	if err != nil {
		releaseMS()
		tl.t.Fatalf("sign user block: %v", err)
	}
	blk.Signature = sig[:]

	vctx := verifier.NewStoreContext(ms, tl.mp, tl.ap, tl.params)
	tx, err := tl.sup.ApplyBlock(vctx, blk, supervisor.ApplyOptions{
		StrictPoW:            true,
		ContractReceiveRules: true,
		External:             true,
		MomentumStore:        ms,
	})
	releaseMS()
	if err != nil {
		tl.t.Fatalf("ApplyBlock user send: %v", err)
	}

	if err := tl.ap.AddAccountBlockTransaction(tx, isDP, pF, pW); err != nil {
		tl.t.Fatalf("AddAccountBlockTransaction: %v", err)
	}
	return tx.Block
}

// -----------------------------------------------------------------------------
// 1. Contracts Precede Users
// -----------------------------------------------------------------------------

func TestContentSelector_ContractsPrecedeUsers(t *testing.T) {
	cAddr := types.StakeContract
	uAddr := testUserAddr(0x11)

	cRecv := makeSyntheticContractBlock(cAddr, nom.BlockTypeContractReceive, types.ZeroHashHeight, types.Hash{0xaa}, []byte{0, 0, 0, 0, 0, 0, 0, 1})
	// User bids an enormous plasma price; embedded contract block must STILL precede it.
	uHigh := makeSyntheticUserBlock(uAddr, types.ZeroHashHeight, 2_000_000, pow.AccountBlockBasePlasma, nil)

	res := SelectCandidates(context.Background(), SelectionRequest{
		Budgets:     ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil),
		IsDP:        true,
		FusionPrice: pow.MinResourcePrice,
		WorkPrice:   pow.MinResourcePrice,
		ContractQueues: []CandidateQueue{
			{Address: cAddr, Frontier: types.ZeroHashHeight, Blocks: []*nom.AccountBlock{cRecv}},
		},
		UserQueues: []CandidateQueue{
			{Address: uAddr, Frontier: types.ZeroHashHeight, Blocks: []*nom.AccountBlock{uHigh}},
		},
	})

	if len(res.Selected) != 2 {
		t.Fatalf("got %d selected blocks, want 2", len(res.Selected))
	}
	if res.Selected[0].Hash != cRecv.Hash {
		t.Fatalf("expected embedded contract block first, got %s", res.Selected[0].Address)
	}
	if res.Selected[1].Hash != uHigh.Hash {
		t.Fatalf("expected user block second, got %s", res.Selected[1].Address)
	}
	if res.UsedContractBlocks != 1 || res.UsedAccountBlocks != 2 {
		t.Fatalf("unexpected counts: contracts=%d total=%d", res.UsedContractBlocks, res.UsedAccountBlocks)
	}
	if res.UsedUserPlasma != pow.AccountBlockBasePlasma {
		t.Fatalf("embedded contract block must contribute 0 user plasma: got %d, want %d", res.UsedUserPlasma, pow.AccountBlockBasePlasma)
	}
}

// -----------------------------------------------------------------------------
// 2. Atomic Embedded Contract Batch All-or-Nothing
// -----------------------------------------------------------------------------

func TestContentSelector_AtomicContractBatchAllOrNothing(t *testing.T) {
	t.Run("flat_batch_refuses_split_when_budget_fits_only_descendants", func(t *testing.T) {
		cA := types.PillarContract
		cB := types.StakeContract

		// Contract A has an atomic 3-block batch [ContractSend, ContractSend, ContractReceive].
		s1 := makeSyntheticContractBlock(cA, nom.BlockTypeContractSend, types.ZeroHashHeight, types.ZeroHash, nil)
		s2 := makeSyntheticContractBlock(cA, nom.BlockTypeContractSend, s1.Identifier(), types.ZeroHash, nil)
		rA := makeSyntheticContractBlock(cA, nom.BlockTypeContractReceive, s2.Identifier(), types.Hash{0x01}, []byte{0, 0, 0, 0, 0, 0, 0, 1})

		// Contract B has a 1-block batch [ContractReceive].
		rB := makeSyntheticContractBlock(cB, nom.BlockTypeContractReceive, types.ZeroHashHeight, types.Hash{0x02}, []byte{0, 0, 0, 0, 0, 0, 0, 1})

		// MaxContractBlocks = 2 fits s1+s2 (2 blocks) but NOT the full 3-block batch [s1, s2, rA]!
		budgets := ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil)
		budgets.MaxContractBlocks = 2

		res := SelectCandidates(context.Background(), SelectionRequest{
			Budgets:     budgets,
			IsDP:        true,
			FusionPrice: pow.MinResourcePrice,
			WorkPrice:   pow.MinResourcePrice,
			ContractQueues: []CandidateQueue{
				{Address: cA, Frontier: types.ZeroHashHeight, Blocks: []*nom.AccountBlock{s1, s2, rA}},
				{Address: cB, Frontier: types.ZeroHashHeight, Blocks: []*nom.AccountBlock{rB}},
			},
		})

		// Contract A's batch MUST NOT be split: ZERO blocks from cA; cB's 1-block batch IS selected.
		if len(res.Selected) != 1 || res.Selected[0].Hash != rB.Hash {
			t.Fatalf("expected only cB's atomic batch selected, got %d blocks", len(res.Selected))
		}
		if res.SkippedAddresses[cA] != SkipContractBlocks {
			t.Fatalf("expected cA skipped with %q, got %q", SkipContractBlocks, res.SkippedAddresses[cA])
		}
	})

	t.Run("nested_descendants_contract_receive_atomic_on_wire_budget", func(t *testing.T) {
		cA := types.TokenContract
		desc := makeSyntheticContractBlock(cA, nom.BlockTypeContractSend, types.ZeroHashHeight, types.ZeroHash, bytes.Repeat([]byte{0x42}, 512))
		recv := makeSyntheticContractBlock(cA, nom.BlockTypeContractReceive, desc.Identifier(), types.Hash{0x09}, []byte{0, 0, 0, 0, 0, 0, 0, 1})
		recv.DescendantBlocks = []*nom.AccountBlock{desc}
		recv.Hash = recv.ComputeHash()

		rlpRaw, err := recv.EncodeRLP()
		if err != nil {
			t.Fatalf("EncodeRLP: %v", err)
		}
		exactWire := MomentumWireBaseBytes + uint64(len(rlpRaw)) + AccountBlockWireOverhead

		// 1 byte below exact wire size: reject entire ContractReceive + DescendantBlocks atomically.
		bUnder := ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil)
		bUnder.MaxWireBytes = exactWire - 1
		resUnder := SelectCandidates(context.Background(), SelectionRequest{
			Budgets: bUnder,
			IsDP:    true,
			ContractQueues: []CandidateQueue{
				{Address: cA, Frontier: types.ZeroHashHeight, Blocks: []*nom.AccountBlock{recv}},
			},
		})
		if len(resUnder.Selected) != 0 || resUnder.SkippedAddresses[cA] != SkipWireBudget {
			t.Fatalf("expected atomic reject under wire budget: selected=%d skip=%q", len(resUnder.Selected), resUnder.SkippedAddresses[cA])
		}

		// Exact wire size: accept entire ContractReceive with DescendantBlocks intact.
		bExact := ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil)
		bExact.MaxWireBytes = exactWire
		resExact := SelectCandidates(context.Background(), SelectionRequest{
			Budgets: bExact,
			IsDP:    true,
			ContractQueues: []CandidateQueue{
				{Address: cA, Frontier: types.ZeroHashHeight, Blocks: []*nom.AccountBlock{recv}},
			},
		})
		if len(resExact.Selected) != 1 || len(resExact.Selected[0].DescendantBlocks) != 1 {
			t.Fatalf("expected atomic accept at exact wire budget: selected=%d", len(resExact.Selected))
		}
	})

	t.Run("orphan_contract_send_without_parent_receive_never_selected", func(t *testing.T) {
		cA := types.BridgeContract
		orphanSend := makeSyntheticContractBlock(cA, nom.BlockTypeContractSend, types.ZeroHashHeight, types.ZeroHash, nil)

		res := SelectCandidates(context.Background(), SelectionRequest{
			Budgets: ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil),
			IsDP:    true,
			ContractQueues: []CandidateQueue{
				{Address: cA, Frontier: types.ZeroHashHeight, Blocks: []*nom.AccountBlock{orphanSend}},
			},
		})
		if len(res.Selected) != 0 || res.SkippedAddresses[cA] != SkipIncompleteBatch {
			t.Fatalf("orphan ContractSend must never be selected: selected=%d skip=%q", len(res.Selected), res.SkippedAddresses[cA])
		}
	})
}

// -----------------------------------------------------------------------------
// 3. Skipped-Address Height Contiguity
// -----------------------------------------------------------------------------

func TestContentSelector_SkippedAddressPreservesHeightContiguity(t *testing.T) {
	addrA := testUserAddr(0x21)
	addrB := testUserAddr(0x22)

	makeChain := func(addr types.Address, prices [3]uint64, datas [3][]byte) []*nom.AccountBlock {
		b1 := makeSyntheticUserBlock(addr, types.ZeroHashHeight, prices[0], pow.AccountBlockBasePlasma+uint64(len(datas[0]))*pow.ABByteDataPlasma, datas[0])
		b2 := makeSyntheticUserBlock(addr, b1.Identifier(), prices[1], pow.AccountBlockBasePlasma+uint64(len(datas[1]))*pow.ABByteDataPlasma, datas[1])
		b3 := makeSyntheticUserBlock(addr, b2.Identifier(), prices[2], pow.AccountBlockBasePlasma+uint64(len(datas[2]))*pow.ABByteDataPlasma, datas[2])
		return []*nom.AccountBlock{b1, b2, b3}
	}

	cases := []struct {
		name         string
		wantReason   SkipReason
		buildRequest func() (SelectionRequest, []*nom.AccountBlock, []*nom.AccountBlock)
	}{
		{
			name:       "recency_failure_at_h2_blocks_h3_while_B_continues",
			wantReason: SkipRecency,
			buildRequest: func() (SelectionRequest, []*nom.AccountBlock, []*nom.AccountBlock) {
				a := makeChain(addrA, [3]uint64{42_000, 42_000, 200_000}, [3][]byte{})
				b := makeChain(addrB, [3]uint64{21_000, 21_000, 21_000}, [3][]byte{})
				return SelectionRequest{
					Budgets:     ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil),
					IsDP:        true,
					FusionPrice: 1_000,
					WorkPrice:   1_000,
					UserQueues: []CandidateQueue{
						{Address: addrA, Blocks: a},
						{Address: addrB, Blocks: b},
					},
					CheckRecency: func(blk *nom.AccountBlock) error {
						if blk.Hash == a[1].Hash {
							return chain.ErrABMAStale
						}
						return nil
					},
				}, a, b
			},
		},
		{
			name:       "underpriced_at_h2_blocks_high_priced_h3_while_B_continues",
			wantReason: SkipPrice,
			buildRequest: func() (SelectionRequest, []*nom.AccountBlock, []*nom.AccountBlock) {
				// pF = 2000 requires fused >= 42,000 for base 21,000. a[1] bids only 21,000; a[2] bids 500,000.
				a := makeChain(addrA, [3]uint64{84_000, 21_000, 500_000}, [3][]byte{})
				b := makeChain(addrB, [3]uint64{42_000, 42_000, 42_000}, [3][]byte{})
				return SelectionRequest{
					Budgets:     ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil),
					IsDP:        true,
					FusionPrice: 2_000,
					WorkPrice:   1_000,
					UserQueues: []CandidateQueue{
						{Address: addrA, Blocks: a},
						{Address: addrB, Blocks: b},
					},
				}, a, b
			},
		},
		{
			name:       "validation_failure_at_h2_blocks_h3_while_B_continues",
			wantReason: SkipValidation,
			buildRequest: func() (SelectionRequest, []*nom.AccountBlock, []*nom.AccountBlock) {
				a := makeChain(addrA, [3]uint64{42_000, 42_000, 200_000}, [3][]byte{})
				b := makeChain(addrB, [3]uint64{21_000, 21_000, 21_000}, [3][]byte{})
				return SelectionRequest{
					Budgets:     ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil),
					IsDP:        true,
					FusionPrice: 1_000,
					WorkPrice:   1_000,
					UserQueues: []CandidateQueue{
						{Address: addrA, Blocks: a},
						{Address: addrB, Blocks: b},
					},
					ValidateBlock: func(blk *nom.AccountBlock) error {
						if blk.Hash == a[1].Hash {
							return errors.New("simulated VM failure")
						}
						return nil
					},
				}, a, b
			},
		},
		{
			name:       "budget_overflow_at_h2_blocks_smaller_h3_while_B_continues",
			wantReason: SkipUserPlasma,
			buildRequest: func() (SelectionRequest, []*nom.AccountBlock, []*nom.AccountBlock) {
				// a[1] carries large data (basePlasma > 60,000), overflowing remaining budget;
				// a[2] is tiny (21,000) and WOULD fit if contiguity weren't enforced!
				bigData := bytes.Repeat([]byte{0x77}, 1_000) // +68,000 basePlasma -> 89,000 total base
				a := makeChain(addrA, [3]uint64{200_000, 200_000, 200_000}, [3][]byte{nil, bigData, nil})
				b := makeChain(addrB, [3]uint64{21_000, 21_000, 21_000}, [3][]byte{})
				budgets := ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil)
				budgets.MaxUserPlasma = 4 * pow.AccountBlockBasePlasma // fits a[0] + b[0] + b[1] + b[2] = 84,000, NOT a[1] (89,000)
				return SelectionRequest{
					Budgets:     budgets,
					IsDP:        true,
					FusionPrice: 1_000,
					WorkPrice:   1_000,
					UserQueues: []CandidateQueue{
						{Address: addrA, Blocks: a},
						{Address: addrB, Blocks: b},
					},
				}, a, b
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, a, b := tc.buildRequest()
			res := SelectCandidates(context.Background(), req)

			if res.SkippedAddresses[addrA] != tc.wantReason {
				t.Fatalf("addrA skip reason = %q, want %q", res.SkippedAddresses[addrA], tc.wantReason)
			}
			if _, skippedB := res.SkippedAddresses[addrB]; skippedB {
				t.Fatalf("addrB should not be skipped, got %q", res.SkippedAddresses[addrB])
			}

			// Must contain a[0], b[0], b[1], b[2] and MUST NOT contain a[1] or a[2].
			seen := make(map[types.Hash]bool, len(res.Selected))
			for _, blk := range res.Selected {
				seen[blk.Hash] = true
			}
			if !seen[a[0].Hash] {
				t.Fatalf("a[0] (height 1) should have been selected")
			}
			if seen[a[1].Hash] || seen[a[2].Hash] {
				t.Fatalf("contiguity violated: a[1]=%v a[2]=%v (neither may be selected)", seen[a[1].Hash], seen[a[2].Hash])
			}
			for i, bb := range b {
				if !seen[bb.Hash] {
					t.Fatalf("b[%d] should have been selected to fill remaining capacity", i)
				}
			}
		})
	}
}

// -----------------------------------------------------------------------------
// 4. All 5 Budgets Enforced Individually (Post-DP & Pre-DP 100 Cap)
// -----------------------------------------------------------------------------

func TestContentSelector_AllFiveBudgetsIndividually(t *testing.T) {
	t.Run("1_MaxDetailedMomentumWireSize", func(t *testing.T) {
		a1 := testUserAddr(0x31)
		a2 := testUserAddr(0x32)
		b1 := makeSyntheticUserBlock(a1, types.ZeroHashHeight, 50_000, pow.AccountBlockBasePlasma, []byte("payload-1"))
		b2 := makeSyntheticUserBlock(a2, types.ZeroHashHeight, 40_000, pow.AccountBlockBasePlasma, []byte("payload-2"))

		rlp1, _ := b1.EncodeRLP()
		rlp2, _ := b2.EncodeRLP()
		wire1 := MomentumWireBaseBytes + uint64(len(rlp1)) + AccountBlockWireOverhead
		wireBoth := wire1 + uint64(len(rlp2)) + AccountBlockWireOverhead

		budgets := ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil)
		budgets.MaxWireBytes = wireBoth - 1 // fits b1, rejects b2 by 1 byte!

		res := SelectCandidates(context.Background(), SelectionRequest{
			Budgets:     budgets,
			IsDP:        true,
			FusionPrice: 1_000,
			WorkPrice:   1_000,
			UserQueues: []CandidateQueue{
				{Address: a1, Blocks: []*nom.AccountBlock{b1}},
				{Address: a2, Blocks: []*nom.AccountBlock{b2}},
			},
		})
		if len(res.Selected) != 1 || res.Selected[0].Hash != b1.Hash {
			t.Fatalf("expected only b1 under wire cap, got %d", len(res.Selected))
		}
		if res.UsedWireBytes != wire1 {
			t.Fatalf("UsedWireBytes=%d, want %d", res.UsedWireBytes, wire1)
		}
		if res.SkippedAddresses[a2] != SkipWireBudget {
			t.Fatalf("a2 skip=%q, want %q", res.SkippedAddresses[a2], SkipWireBudget)
		}
	})

	t.Run("2_MaxMomentumContentBytes_Proto", func(t *testing.T) {
		a1 := testUserAddr(0x33)
		a2 := testUserAddr(0x34)
		b1 := makeSyntheticUserBlock(a1, types.ZeroHashHeight, 50_000, pow.AccountBlockBasePlasma, []byte("proto-1"))
		b2 := makeSyntheticUserBlock(a2, types.ZeroHashHeight, 40_000, pow.AccountBlockBasePlasma, []byte("proto-2"))

		p1, _ := b1.SerializeProto()
		p2, _ := b2.SerializeProto()

		budgets := ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil)
		budgets.MaxProtoBytes = uint64(len(p1)+len(p2)) - 1 // fits b1, rejects b2 by 1 byte!

		res := SelectCandidates(context.Background(), SelectionRequest{
			Budgets:     budgets,
			IsDP:        true,
			FusionPrice: 1_000,
			WorkPrice:   1_000,
			UserQueues: []CandidateQueue{
				{Address: a1, Blocks: []*nom.AccountBlock{b1}},
				{Address: a2, Blocks: []*nom.AccountBlock{b2}},
			},
		})
		if len(res.Selected) != 1 || res.Selected[0].Hash != b1.Hash {
			t.Fatalf("expected only b1 under proto cap, got %d", len(res.Selected))
		}
		if res.UsedProtoBytes != uint64(len(p1)) {
			t.Fatalf("UsedProtoBytes=%d, want %d", res.UsedProtoBytes, len(p1))
		}
		if res.SkippedAddresses[a2] != SkipProtoBudget {
			t.Fatalf("a2 skip=%q, want %q", res.SkippedAddresses[a2], SkipProtoBudget)
		}
	})

	t.Run("3_MaxUserPlasma", func(t *testing.T) {
		a1 := testUserAddr(0x35)
		a2 := testUserAddr(0x36)
		// b1 unit price = 90,000 / 30,000 = 3.0 > b2 unit price = 40,000 / 21,000 = 1.90
		b1 := makeSyntheticUserBlock(a1, types.ZeroHashHeight, 90_000, 30_000, nil)
		b2 := makeSyntheticUserBlock(a2, types.ZeroHashHeight, 40_000, 21_000, nil)

		budgets := ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil)
		budgets.MaxUserPlasma = 50_999 // fits b1 (30,000), rejects b2 (30,000+21,000 = 51,000)

		res := SelectCandidates(context.Background(), SelectionRequest{
			Budgets:     budgets,
			IsDP:        true,
			FusionPrice: 1_000,
			WorkPrice:   1_000,
			UserQueues: []CandidateQueue{
				{Address: a1, Blocks: []*nom.AccountBlock{b1}},
				{Address: a2, Blocks: []*nom.AccountBlock{b2}},
			},
		})
		if len(res.Selected) != 1 || res.Selected[0].Hash != b1.Hash {
			t.Fatalf("expected only b1 under MaxUserPlasma, got %d", len(res.Selected))
		}
		if res.SkippedAddresses[a2] != SkipUserPlasma {
			t.Fatalf("a2 skip=%q, want %q", res.SkippedAddresses[a2], SkipUserPlasma)
		}
	})

	t.Run("4_MaxContractBlocks", func(t *testing.T) {
		// MaxBasePlasmaInMomentum = 210,000 -> MaxContractBlocks = 210,000 / 52,500 = 4,
		// MaxAccountBlocks = 210,000 / 21,000 + 210,000 / 52,500 = 10 + 4 = 14.
		vars := pow.DefaultPlasmaVariables()
		vars.MaxBasePlasmaInMomentum = 210_000
		budgets := ComputeBudgets(true, vars, nil)
		if budgets.MaxContractBlocks != 4 || budgets.MaxAccountBlocks != 14 {
			t.Fatalf("unexpected budgets: contracts=%d accounts=%d", budgets.MaxContractBlocks, budgets.MaxAccountBlocks)
		}

		// Queue 6 contract blocks across 1 contract + 2 user blocks.
		cAddr := types.PlasmaContract
		var cBlocks []*nom.AccountBlock
		prev := types.ZeroHashHeight
		for i := 0; i < 6; i++ {
			blk := makeSyntheticContractBlock(cAddr, nom.BlockTypeContractReceive, prev, types.Hash{byte(i + 1)}, []byte{0, 0, 0, 0, 0, 0, 0, 1})
			cBlocks = append(cBlocks, blk)
			prev = blk.Identifier()
		}
		uAddr := testUserAddr(0x37)
		u1 := makeSyntheticUserBlock(uAddr, types.ZeroHashHeight, 21_000, 21_000, nil)
		u2 := makeSyntheticUserBlock(uAddr, u1.Identifier(), 21_000, 21_000, nil)

		res := SelectCandidates(context.Background(), SelectionRequest{
			Budgets:     budgets,
			IsDP:        true,
			FusionPrice: 1_000,
			WorkPrice:   1_000,
			ContractQueues: []CandidateQueue{
				{Address: cAddr, Blocks: cBlocks},
			},
			UserQueues: []CandidateQueue{
				{Address: uAddr, Blocks: []*nom.AccountBlock{u1, u2}},
			},
		})
		if res.UsedContractBlocks != 4 {
			t.Fatalf("UsedContractBlocks=%d, want 4", res.UsedContractBlocks)
		}
		if res.SkippedAddresses[cAddr] != SkipContractBlocks {
			t.Fatalf("cAddr skip=%q, want %q", res.SkippedAddresses[cAddr], SkipContractBlocks)
		}
		// User blocks still fill remaining account-block slots (4 contracts + 2 users = 6 <= 10).
		if res.UsedAccountBlocks != 6 {
			t.Fatalf("UsedAccountBlocks=%d, want 6", res.UsedAccountBlocks)
		}
	})

	t.Run("5a_MaxAccountBlocks_PostDP", func(t *testing.T) {
		vars := pow.DefaultPlasmaVariables()
		vars.MaxBasePlasmaInMomentum = 210_000 // MaxAccountBlocks = 10 + 4 = 14
		budgets := ComputeBudgets(true, vars, nil)
		if budgets.MaxAccountBlocks != 14 {
			t.Fatalf("MaxAccountBlocks=%d, want 14", budgets.MaxAccountBlocks)
		}
		budgets.MaxUserPlasma = math.MaxUint64 // isolate MaxAccountBlocks cap from MaxUserPlasma=210,000

		var queues []CandidateQueue
		for i := 0; i < 16; i++ {
			addr := testUserAddr(byte(0x40 + i))
			blk := makeSyntheticUserBlock(addr, types.ZeroHashHeight, 21_000, 21_000, nil)
			queues = append(queues, CandidateQueue{Address: addr, Blocks: []*nom.AccountBlock{blk}})
		}
		res := SelectCandidates(context.Background(), SelectionRequest{
			Budgets:     budgets,
			IsDP:        true,
			FusionPrice: 1_000,
			WorkPrice:   1_000,
			UserQueues:  queues,
		})
		if res.UsedAccountBlocks != 14 || len(res.Selected) != 14 {
			t.Fatalf("got %d selected, want 14", len(res.Selected))
		}
	})

	t.Run("5b_MaxAccountBlocks_PreDP_100", func(t *testing.T) {
		budgets := ComputeBudgets(false, pow.DefaultPlasmaVariables(), nil)
		if budgets.MaxAccountBlocks != 100 {
			t.Fatalf("pre-DP MaxAccountBlocks=%d, want 100", budgets.MaxAccountBlocks)
		}

		var queues []CandidateQueue
		for i := 0; i < 105; i++ {
			addr := testUserAddr(byte(0x60 + i))
			blk := makeSyntheticUserBlock(addr, types.ZeroHashHeight, 21_000, 21_000, nil)
			queues = append(queues, CandidateQueue{Address: addr, Blocks: []*nom.AccountBlock{blk}})
		}
		res := SelectCandidates(context.Background(), SelectionRequest{
			Budgets:    budgets,
			IsDP:       false,
			UserQueues: queues,
		})
		if res.UsedAccountBlocks != 100 || len(res.Selected) != 100 {
			t.Fatalf("pre-DP selected=%d, want exact 100", len(res.Selected))
		}
	})
}

// -----------------------------------------------------------------------------
// 5. Tie-Break Polarity Contrast: ContentSelector '>' vs AccountPool '<'
// -----------------------------------------------------------------------------

func TestContentSelector_TieBreakLargerHashVsAccountPoolSmallerHash(t *testing.T) {
	// Part A: ContentSelector MUST prefer strictly LARGER 32-byte Hash on an exact price tie.
	addr1 := testUserAddr(0x81)
	addr2 := testUserAddr(0x82)

	b1 := makeSyntheticUserBlock(addr1, types.ZeroHashHeight, 42_000, pow.AccountBlockBasePlasma, []byte("tie-a"))
	b2 := makeSyntheticUserBlock(addr2, types.ZeroHashHeight, 42_000, pow.AccountBlockBasePlasma, []byte("tie-b"))
	if b1.Hash == b2.Hash {
		t.Fatalf("unexpected hash collision")
	}

	var lowBlk, highBlk *nom.AccountBlock
	if bytes.Compare(b1.Hash[:], b2.Hash[:]) < 0 {
		lowBlk, highBlk = b1, b2
	} else {
		lowBlk, highBlk = b2, b1
	}

	// Verify CompareUserPriority explicitly picks highBlk (>).
	if cmp := CompareUserPriority(highBlk, pow.AccountBlockBasePlasma, 1, lowBlk, pow.AccountBlockBasePlasma, 0, true, 1_000, 1_000); cmp <= 0 {
		t.Fatalf("CompareUserPriority must prefer larger hash even with higher groupIdx, got %d", cmp)
	}

	// With MaxAccountBlocks=1, ContentSelector MUST select highBlk and skip lowBlk.
	budgets := ComputeBudgets(true, pow.DefaultPlasmaVariables(), nil)
	budgets.MaxAccountBlocks = 1
	res := SelectCandidates(context.Background(), SelectionRequest{
		Budgets:     budgets,
		IsDP:        true,
		FusionPrice: 1_000,
		WorkPrice:   1_000,
		UserQueues: []CandidateQueue{
			{Address: lowBlk.Address, Blocks: []*nom.AccountBlock{lowBlk}},
			{Address: highBlk.Address, Blocks: []*nom.AccountBlock{highBlk}},
		},
	})
	if len(res.Selected) != 1 || res.Selected[0].Hash != highBlk.Hash {
		t.Fatalf("ContentSelector must select larger hash %s, got %v", highBlk.Hash, res.Selected)
	}

	// Verify Tie-breaker #2: identical price AND identical hash breaks by ascending groupIdx.
	if cmp := CompareUserPriority(lowBlk, pow.AccountBlockBasePlasma, 0, lowBlk, pow.AccountBlockBasePlasma, 1, true, 1_000, 1_000); cmp <= 0 {
		t.Fatalf("CompareUserPriority must prefer ascending groupIdx on identical hash, got %d", cmp)
	}

	// Part B: Contrast directly against chain.AccountPool, which MUST prefer strictly SMALLER Hash (<)!
	ap := chain.NewAccountPool(nil)
	sameAddr := testUserAddr(0x83)
	forkA := makeSyntheticUserBlock(sameAddr, types.ZeroHashHeight, 42_000, pow.AccountBlockBasePlasma, []byte("fork-alpha"))
	forkB := makeSyntheticUserBlock(sameAddr, types.ZeroHashHeight, 42_000, pow.AccountBlockBasePlasma, []byte("fork-beta"))

	var poolLow, poolHigh *nom.AccountBlock
	if bytes.Compare(forkA.Hash[:], forkB.Hash[:]) < 0 {
		poolLow, poolHigh = forkA, forkB
	} else {
		poolLow, poolHigh = forkB, forkA
	}

	// Insert poolHigh first, then poolLow -> AccountPool MUST replace poolHigh with poolLow (<)!
	if err := ap.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: poolHigh}, true, 1_000, 1_000); err != nil {
		t.Fatalf("AccountPool insert poolHigh: %v", err)
	}
	if err := ap.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: poolLow}, true, 1_000, 1_000); err != nil {
		t.Fatalf("AccountPool must accept smaller hash %s over larger hash %s: %v", poolLow.Hash, poolHigh.Hash, err)
	}
	gotPool := ap.GetUncommittedAccountBlocksByAddress(sameAddr)
	if len(gotPool) != 1 || gotPool[0].Hash != poolLow.Hash {
		t.Fatalf("AccountPool frontier must be smaller hash %s, got %v", poolLow.Hash, gotPool)
	}
	// Attempting to re-insert poolHigh over poolLow MUST fail with ErrForkLostTieBreak!
	if err := ap.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: poolHigh}, true, 1_000, 1_000); !errors.Is(err, chain.ErrForkLostTieBreak) {
		t.Fatalf("AccountPool must reject larger hash over smaller hash with ErrForkLostTieBreak, got %v", err)
	}
}

// -----------------------------------------------------------------------------
// 6. Full SelectAndBuildMomentum (Pre-DP v1 & Post-DP v2 Prices + Signing)
// -----------------------------------------------------------------------------

func TestContentSelector_SelectAndBuildMomentum_V1AndV2PricesAndSigning(t *testing.T) {
	const genesisTs = uint64(1_700_000_000)
	tl := newTestLedger(t, nil, genesisTs)

	user1 := testKeyPair(t, 0x10)
	user2 := testKeyPair(t, 0x20)
	recv := testUserAddr(0x99)

	// Commit height 2 (pre-DP v1) funding user1 & user2 with ZNN and fused QSR.
	qsrLarge, _ := common.FromUint64(500).Mul(tl.params.Config().OneCoin)
	znnFund, _ := common.FromUint64(1000).Mul(tl.params.Config().OneCoin)
	tl.commitStatePatch(genesisTs+10, false, 0, 0, func(p *storage.Patch) {
		tl.putBalance(p, user1.Address, types.ZnnTokenStandard, znnFund)
		tl.putBalance(p, user2.Address, types.ZnnTokenStandard, znnFund)
		tl.putFusedQsr(p, user1.Address, qsrLarge)
		tl.putFusedQsr(p, user2.Address, qsrLarge)
	})

	// Pre-DP v1 selection & build at height 3.
	bPre := tl.signAndPoolUserSend(user1, recv, types.ZnnTokenStandard, common.FromUint64(5), nil, 21_000, types.ZeroHashHeight)

	cs := NewContentSelector(ContentSelectorConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		MomentumVM:   tl.mvm,
		Params:       tl.params,
	})

	tl.mp.AcquireInsert()
	v1Res, err := cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
		SlotStartTime: time.Unix(int64(genesisTs+20), 0).UTC(),
		ProducerKey:   tl.producer,
		NowUnix:       genesisTs + 20,
	})
	if err != nil {
		tl.mp.ReleaseInsert()
		t.Fatalf("v1 SelectAndBuildMomentum: %v", err)
	}
	v1Mom := v1Res.Tx.Detailed.Momentum
	if v1Mom.Version != 1 || v1Mom.NextFusionPrice != 0 || v1Mom.NextWorkPrice != 0 {
		tl.mp.ReleaseInsert()
		t.Fatalf("unexpected v1 header: ver=%d pF=%d pW=%d", v1Mom.Version, v1Mom.NextFusionPrice, v1Mom.NextWorkPrice)
	}
	if len(v1Res.Tx.Detailed.AccountBlocks) != 1 || v1Res.Tx.Detailed.AccountBlocks[0].Hash != bPre.Hash {
		tl.mp.ReleaseInsert()
		t.Fatalf("v1 blocks mismatch: got %d", len(v1Res.Tx.Detailed.AccountBlocks))
	}
	if err := verifier.VerifyMomentumStatic(v1Mom); err != nil {
		tl.mp.ReleaseInsert()
		t.Fatalf("v1 VerifyMomentumStatic: %v", err)
	}
	ev1, err := tl.mp.AddMomentumTransactionDeferred(v1Res.Tx)
	tl.mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("commit v1: %v", err)
	}
	ev1.Notify()

	// Activate DynamicPlasmaSpork enforced at height 4 (still at min price pF=1000),
	// pool user2's 21,000-plasma block while pF=1000, then advance to v2 height 5
	// raising NextFusionPrice=2000 so user2's pooled block becomes underpriced!
	m4 := tl.commitStatePatch(genesisTs+30, false, 0, 0, func(p *storage.Patch) {
		tl.putActiveSpork(p, types.DynamicPlasmaSpork, "dynamic-plasma", 4)
	})
	_ = tl.signAndPoolUserSend(user2, recv, types.ZnnTokenStandard, common.FromUint64(8), nil, 21_000, m4.Identifier())

	// Advance to v2 height 5 with NextFusionPrice=2000, NextWorkPrice=1000.
	m5 := tl.commitStatePatch(genesisTs+40, true, 2_000, 1_000, nil)

	// Queue user1 block at height 5 bidding 60,000 fused plasma (VALID at pF=2000 where floor=42,000);
	// user2's 21,000-plasma block from m4 is now UNDERPRICED at pF=2000 -> MUST be skipped!
	bValid := tl.signAndPoolUserSend(user1, recv, types.ZnnTokenStandard, common.FromUint64(7), nil, 60_000, m5.Identifier())

	tl.mp.AcquireInsert()
	v2Res, err := cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
		SlotStartTime: time.Unix(int64(genesisTs+50), 0).UTC(),
		ProducerKey:   tl.producer,
		NowUnix:       genesisTs + 50,
	})
	if err != nil {
		tl.mp.ReleaseInsert()
		t.Fatalf("v2 SelectAndBuildMomentum: %v", err)
	}
	v2Mom := v2Res.Tx.Detailed.Momentum
	if v2Mom.Version != 2 {
		tl.mp.ReleaseInsert()
		t.Fatalf("v2 version = %d, want 2", v2Mom.Version)
	}
	if len(v2Res.Tx.Detailed.AccountBlocks) != 1 || v2Res.Tx.Detailed.AccountBlocks[0].Hash != bValid.Hash {
		tl.mp.ReleaseInsert()
		t.Fatalf("expected only valid user1 block selected, got %d", len(v2Res.Tx.Detailed.AccountBlocks))
	}
	if v2Res.Selection.SkippedAddresses[user2.Address] != SkipPrice {
		tl.mp.ReleaseInsert()
		t.Fatalf("expected user2 skipped with %q, got %q", SkipPrice, v2Res.Selection.SkippedAddresses[user2.Address])
	}

	vars := pow.DefaultPlasmaVariables()
	wantNextF := pow.NextResourcePrice(2_000, pow.AccountBlockBasePlasma, vars.FusedPlasmaTarget, vars)
	wantNextW := pow.NextResourcePrice(1_000, 0, vars.PowPlasmaTarget, vars)
	if v2Mom.NextFusionPrice != wantNextF || v2Mom.NextWorkPrice != wantNextW {
		tl.mp.ReleaseInsert()
		t.Fatalf("v2 prices = (%d, %d), want (%d, %d)", v2Mom.NextFusionPrice, v2Mom.NextWorkPrice, wantNextF, wantNextW)
	}
	if err := verifier.VerifyMomentumStatic(v2Mom); err != nil {
		tl.mp.ReleaseInsert()
		t.Fatalf("v2 VerifyMomentumStatic: %v", err)
	}

	ev2, err := tl.mp.AddMomentumTransactionDeferred(v2Res.Tx)
	tl.mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("commit v2: %v", err)
	}
	ev2.Notify()

	// Confirmed user1 block must be pruned from AccountPool while underpriced user2 remains uncommitted.
	if tl.ap.HasUncommittedBlocks(user1.Address) {
		t.Fatalf("user1 uncommitted block should have been pruned on momentum commit")
	}
	if !tl.ap.HasUncommittedBlocks(user2.Address) {
		t.Fatalf("underpriced user2 block should remain uncommitted in AccountPool")
	}
}

// -----------------------------------------------------------------------------
// 7. Round-Robin Auto-Receive Across Embedded Contracts
// -----------------------------------------------------------------------------

func TestAutoReceiver_RoundRobinAcrossEmbeddedContracts(t *testing.T) {
	const genesisTs = uint64(1_700_000_000)
	tl := newTestLedger(t, nil, genesisTs)

	sender := testKeyPair(t, 0x33)
	qsrLarge, _ := common.FromUint64(500).Mul(tl.params.Config().OneCoin)
	tl.commitStatePatch(genesisTs+10, false, 0, 0, func(p *storage.Patch) {
		tl.putBalance(p, sender.Address, types.QsrTokenStandard, qsrLarge)
		tl.putFusedQsr(p, sender.Address, qsrLarge)
	})

	// Submit 2 Plasma.Fuse calls (to PlasmaContract) + 1 DepositQsr call (to PillarContract)
	// + 1 DepositQsr call (to SentinelContract) so multiple contracts have pending mailbox sends.
	fuseData, err := plasma.ABI().PackMethod("Fuse", sender.Address)
	if err != nil {
		t.Fatalf("PackMethod Fuse: %v", err)
	}
	tenQsr, _ := common.FromUint64(10).Mul(tl.params.Config().OneCoin)
	depData := abi_common.PackDepositQsr()

	tl.signAndPoolUserSend(sender, types.PlasmaContract, types.QsrTokenStandard, tenQsr, fuseData, pow.EmbeddedSimplePlasma, types.ZeroHashHeight)
	tl.signAndPoolUserSend(sender, types.PlasmaContract, types.QsrTokenStandard, tenQsr, fuseData, pow.EmbeddedSimplePlasma, types.ZeroHashHeight)
	tl.signAndPoolUserSend(sender, types.PillarContract, types.QsrTokenStandard, tenQsr, depData, pow.EmbeddedSimplePlasma, types.ZeroHashHeight)
	tl.signAndPoolUserSend(sender, types.SentinelContract, types.QsrTokenStandard, tenQsr, depData, pow.EmbeddedSimplePlasma, types.ZeroHashHeight)

	// Commit those 4 user sends in momentum height 3 so embedded mailboxes populate.
	cs := NewContentSelector(ContentSelectorConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		MomentumVM:   tl.mvm,
		Params:       tl.params,
	})
	tl.mp.AcquireInsert()
	bRes, err := cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
		SlotStartTime: time.Unix(int64(genesisTs+20), 0).UTC(),
		ProducerKey:   tl.producer,
		NowUnix:       genesisTs + 20,
	})
	if err != nil {
		tl.mp.ReleaseInsert()
		t.Fatalf("build momentum with contract sends: %v", err)
	}
	ev, err := tl.mp.AddMomentumTransactionDeferred(bRes.Tx)
	tl.mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("commit momentum with contract sends: %v", err)
	}
	ev.Notify()

	ar, err := NewAutoReceiver(AutoReceiverConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		Supervisor:   tl.sup,
	})
	if err != nil {
		t.Fatalf("NewAutoReceiver: %v", err)
	}

	// Pass 1 (cap = 3): fair round-robin MUST visit Plasma -> Pillar -> Sentinel (1 receive each),
	// NOT 2 from Plasma + 1 from Pillar!
	pass1, err := ar.GenerateRoundRobin(context.Background(), 3)
	if err != nil {
		t.Fatalf("GenerateRoundRobin pass1: %v", err)
	}
	if len(pass1) != 3 {
		t.Fatalf("pass1 generated %d blocks, want 3", len(pass1))
	}
	wantOrder := []types.Address{types.PlasmaContract, types.PillarContract, types.SentinelContract}
	for i, want := range wantOrder {
		if pass1[i].Address != want {
			t.Fatalf("pass1[%d].Address = %s, want %s (fair round-robin)", i, pass1[i].Address, want)
		}
		if pass1[i].BlockType != nom.BlockTypeContractReceive {
			t.Fatalf("pass1[%d].BlockType = %d, want ContractReceive", i, pass1[i].BlockType)
		}
	}

	// Pass 2: wraps around to PlasmaContract and chains its 2nd uncommitted ContractReceive!
	pass2, err := ar.GenerateRoundRobin(context.Background(), 10)
	if err != nil {
		t.Fatalf("GenerateRoundRobin pass2: %v", err)
	}
	if len(pass2) != 1 || pass2[0].Address != types.PlasmaContract || pass2[0].Height != 2 {
		t.Fatalf("expected chained 2nd receive on PlasmaContract (height 2), got %+v", pass2)
	}

	// Build & commit momentum height 4 containing all 4 generated ContractReceive blocks!
	tl.mp.AcquireInsert()
	bRes4, err := cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
		SlotStartTime: time.Unix(int64(genesisTs+30), 0).UTC(),
		ProducerKey:   tl.producer,
		NowUnix:       genesisTs + 30,
	})
	if err != nil {
		tl.mp.ReleaseInsert()
		t.Fatalf("build momentum height 4: %v", err)
	}
	if len(bRes4.Tx.Detailed.AccountBlocks) != 4 {
		tl.mp.ReleaseInsert()
		t.Fatalf("expected 4 ContractReceive blocks confirmed in height 4, got %d", len(bRes4.Tx.Detailed.AccountBlocks))
	}
	ev4, err := tl.mp.AddMomentumTransactionDeferred(bRes4.Tx)
	tl.mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("commit height 4: %v", err)
	}
	ev4.Notify()

	// Verify PlasmaContract sequencer cursor advanced to 2.
	ms, rel := tl.mp.GetFrontierMomentumStore()
	cur, err := ms.GetAccountStore(types.PlasmaContract).SequencerCursor()
	rel()
	if err != nil || cur != 2 {
		t.Fatalf("PlasmaContract sequencer cursor = %d (err=%v), want 2", cur, err)
	}
}

// -----------------------------------------------------------------------------
// 8. Dynamic Plasma Auto-Updater (2x Headroom & Underpriced Replacement)
// -----------------------------------------------------------------------------

func TestContractUpdater_DynamicPlasmaHeadroomAndUnderpricedReplacement(t *testing.T) {
	// Part A: Pure ceiling & 2x headroom math checks.
	t.Run("ComputeUpdatePlasma_math", func(t *testing.T) {
		// Non-multiple price: base=52,500, pF=1,001 -> exact product 52,552,500 -> ceil(/1000) = 52,553!
		floor, desired := ComputeUpdatePlasma(52_500, 1_001, 5_000_000, true)
		if floor != 52_553 || desired != 105_106 {
			t.Fatalf("got (floor=%d, desired=%d), want (52553, 105106)", floor, desired)
		}
		if !pow.ValidPrice(floor, 0, 52_500, 1_001, 1_000, true) {
			t.Fatalf("floor=%d must satisfy pow.ValidPrice", floor)
		}

		// Capped by availableFusion when available < 2*floor.
		floor2, desired2 := ComputeUpdatePlasma(52_500, 2_000, 140_000, true)
		if floor2 != 105_000 || desired2 != 140_000 {
			t.Fatalf("available cap: got (%d, %d), want (105000, 140000)", floor2, desired2)
		}

		// Capped by PostDPMaxPlasmaForAccountBlock (210,000,000,000).
		// base=73,500, pF=2,000,000,000 -> floor=147,000,000,000, 2*floor=294,000,000,000 -> capped!
		floor3, desired3 := ComputeUpdatePlasma(73_500, 2_000_000_000, math.MaxUint64, true)
		if floor3 != 147_000_000_000 || desired3 != pow.MaxPlasmaForAccountBlock(true) {
			t.Fatalf("maxBlock cap: got (%d, %d), want (147000000000, %d)", floor3, desired3, pow.MaxPlasmaForAccountBlock(true))
		}
	})

	// Part B: Full live ledger test with UpdateMinMomentumHeightDiff = 2 so all 5 contracts become due quickly.
	cfg := common.AlphanetParams().Config()
	cfg.UpdateMinMomentumHeightDiff = 2
	params, err := common.NewProtocolParams(cfg)
	if err != nil {
		t.Fatalf("NewProtocolParams: %v", err)
	}

	const genesisTs = uint64(1_700_000_000)
	tl := newTestLedger(t, params, genesisTs)

	// Fuse generous QSR to producer coinbase (5,000 QSR = max post-DP fusion plasma 2,100,000)
	// and activate DynamicPlasmaSpork + AcceleratorSpork at height 2.
	qsrMax, _ := common.FromUint64(5_000).Mul(params.Config().OneCoin)
	tl.commitStatePatch(genesisTs+10, false, 0, 0, func(p *storage.Patch) {
		tl.putFusedQsr(p, tl.producer.Address, qsrMax)
		tl.putActiveSpork(p, types.DynamicPlasmaSpork, "dynamic-plasma", 2)
		tl.putActiveSpork(p, types.AcceleratorSpork, "accelerator", 2)
	})
	// Advance to v2 height 3 with NextFusionPrice = 1,500, NextWorkPrice = 1,000.
	// Since LastUpdate == 0 and height 3 - 0 >= 2, ALL 5 contracts are due!
	tl.commitStatePatch(genesisTs+20, true, 1_500, 1_000, nil)

	cu, err := NewContractUpdater(ContractUpdaterConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		Supervisor:   tl.sup,
		CoinbaseKey:  tl.producer,
		Params:       params,
	})
	if err != nil {
		t.Fatalf("NewContractUpdater: %v", err)
	}

	run1, err := cu.Run(context.Background())
	if err != nil {
		t.Fatalf("ContractUpdater.Run 1: %v", err)
	}
	if len(run1.Scheduled) != 5 {
		t.Fatalf("expected all 5 updatable contracts scheduled, got %d", len(run1.Scheduled))
	}

	// Verify exact spec order [Pillar, Stake, Sentinel, Liquidity, Accelerator]
	// and exact 2x fusion headroom (52,500*1.5*2 = 157,500; Accelerator: 73,500*1.5*2 = 220,500)!
	wantTargets := UpdatableContracts
	wantFused := [5]uint64{157_500, 157_500, 157_500, 157_500, 220_500}
	for i, blk := range run1.Scheduled {
		if blk.ToAddress != wantTargets[i] {
			t.Fatalf("scheduled[%d].ToAddress = %s, want %s", i, blk.ToAddress, wantTargets[i])
		}
		if !bytes.Equal(blk.Data, abi_common.PackUpdate()) {
			t.Fatalf("scheduled[%d].Data != PackUpdate()", i)
		}
		if blk.FusedPlasma != wantFused[i] {
			t.Fatalf("scheduled[%d] (%s) FusedPlasma = %d, want %d", i, blk.ToAddress, blk.FusedPlasma, wantFused[i])
		}
	}

	// Second Run at the same price MUST be idempotent (zero duplicates, zero replacements).
	runDup, err := cu.Run(context.Background())
	if err != nil {
		t.Fatalf("ContractUpdater.Run dup: %v", err)
	}
	if runDup.Replaced != nil || len(runDup.Scheduled) != 0 {
		t.Fatalf("expected idempotent no-op, got replaced=%v scheduled=%d", runDup.Replaced != nil, len(runDup.Scheduled))
	}

	// Now spike NextFusionPrice to 4,000 at height 4!
	// At pF = 4,000, floor for Pillar.Update (52,500) is 210,000 -> previous bid of 157,500 is UNDERPRICED!
	// Desired = 2 * 210,000 = 420,000!
	tl.commitStatePatch(genesisTs+30, true, 4_000, 1_000, nil)

	run2, err := cu.Run(context.Background())
	if err != nil {
		t.Fatalf("ContractUpdater.Run 2 (price spike): %v", err)
	}
	if run2.Replaced == nil {
		t.Fatalf("expected lowest underpriced coinbase Update() to be replaced")
	}
	if run2.Replaced.ToAddress != types.PillarContract || run2.Replaced.Height != 1 {
		t.Fatalf("expected PillarContract height 1 replaced, got (%s, h=%d)", run2.Replaced.ToAddress, run2.Replaced.Height)
	}
	if run2.Replaced.FusedPlasma != 420_000 {
		t.Fatalf("replaced FusedPlasma = %d, want 420000 (2x floor at pF=4000)", run2.Replaced.FusedPlasma)
	}
	if !pow.ValidPrice(run2.Replaced.FusedPlasma, 0, pow.EmbeddedSimplePlasma, 4_000, 1_000, true) {
		t.Fatalf("replaced block must pass pow.ValidPrice at pF=4000")
	}
	// Because AccountPool evicted heights 2..5 when replacing height 1, Step 2 re-schedules
	// Stake, Sentinel, Liquidity (and Accelerator if plasma remains) at the new price!
	uncommitted := tl.ap.GetUncommittedAccountBlocksByAddress(tl.producer.Address)
	if len(uncommitted) < 2 || uncommitted[0].Hash != run2.Replaced.Hash {
		t.Fatalf("AccountPool must hold replaced block at height 1 + rescheduled blocks, got %d", len(uncommitted))
	}
	for _, blk := range uncommitted {
		if !pow.ValidPrice(blk.FusedPlasma, blk.Difficulty, blk.BasePlasma, 4_000, 1_000, true) {
			t.Fatalf("uncommitted Update() at h=%d must be validly priced at pF=4000", blk.Height)
		}
	}
}

// -----------------------------------------------------------------------------
// 9. PillarWorker: EndTime - 250ms Deadline Supervisor Cancel
// -----------------------------------------------------------------------------

type hookBuilder struct {
	inner MomentumBuilder
	fn    func(ctx context.Context, req BuildRequest) (*BuildResult, error)
}

func (h *hookBuilder) SelectAndBuildMomentum(ctx context.Context, req BuildRequest) (*BuildResult, error) {
	if h.fn != nil {
		return h.fn(ctx, req)
	}
	return h.inner.SelectAndBuildMomentum(ctx, req)
}

func TestPillarWorker_DeadlineSupervisorCancelAtEndTimeMinus250ms(t *testing.T) {
	const genesisTs = uint64(1_700_000_000)
	tl := newTestLedger(t, nil, genesisTs)

	slotStart := time.Unix(int64(genesisTs+10), 0).UTC()
	slotEnd := slotStart.Add(10 * time.Second)
	hardDeadline := slotEnd.Add(-DeadlineMargin)

	// Subtest 1: Clock already at EndTime - 250ms rejects immediately without committing.
	t.Run("already_past_hard_deadline", func(t *testing.T) {
		clk := common.NewMockClock(hardDeadline)
		w, err := NewPillarWorker(WorkerConfig{
			MomentumPool: tl.mp,
			AccountPool:  tl.ap,
			MomentumVM:   tl.mvm,
			ProducerKey:  tl.producer,
			Clock:        clk,
		})
		if err != nil {
			t.Fatalf("NewPillarWorker: %v", err)
		}
		_, err = w.ProduceSlot(context.Background(), SlotEvent{
			Producer:  tl.producer.Address,
			StartTime: slotStart,
			EndTime:   slotEnd,
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got err=%v, want context.DeadlineExceeded", err)
		}
		if tl.mp.Height() != 1 {
			t.Fatalf("height=%d, want 1 (no commit)", tl.mp.Height())
		}
	})

	// Subtest 2: Clock advances across EndTime - 250ms mid-slot -> 100ms supervisor cancels ctx!
	t.Run("mid_slot_supervisor_cancels_at_EndTime_minus_250ms", func(t *testing.T) {
		clk := common.NewMockClock(slotStart)
		cancelledSeen := atomic.Bool{}

		w, err := NewPillarWorker(WorkerConfig{
			MomentumPool:       tl.mp,
			AccountPool:        tl.ap,
			MomentumVM:         tl.mvm,
			ProducerKey:        tl.producer,
			Clock:              clk,
			SupervisorInterval: 10 * time.Millisecond, // deterministic fast tick
			Builder: &hookBuilder{
				fn: func(ctx context.Context, _ BuildRequest) (*BuildResult, error) {
					// Advance clock right up to 1ms BEFORE hardDeadline: ctx MUST still be alive!
					clk.Set(hardDeadline.Add(-time.Millisecond))
					time.Sleep(25 * time.Millisecond)
					if ctx.Err() != nil {
						t.Errorf("ctx cancelled prematurely before EndTime-250ms: %v", ctx.Err())
					}

					// Advance clock to EXACT hardDeadline (EndTime - 250ms): supervisor MUST cancel ctx!
					clk.Set(hardDeadline)
					select {
					case <-ctx.Done():
						cancelledSeen.Store(true)
						return nil, ctx.Err()
					case <-time.After(time.Second):
						return nil, errors.New("deadline supervisor failed to cancel context")
					}
				},
			},
		})
		if err != nil {
			t.Fatalf("NewPillarWorker: %v", err)
		}

		_, err = w.ProduceSlot(context.Background(), SlotEvent{
			Producer:  tl.producer.Address,
			StartTime: slotStart,
			EndTime:   slotEnd,
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got err=%v, want context.DeadlineExceeded", err)
		}
		if !cancelledSeen.Load() {
			t.Fatalf("builder did not observe supervisor cancellation")
		}
		if tl.mp.Height() != 1 {
			t.Fatalf("cancelled slot must not commit momentum: height=%d", tl.mp.Height())
		}
	})
}

// -----------------------------------------------------------------------------
// 10. PillarWorker: StartTime + 3s Broadcast Lateness Gate
// -----------------------------------------------------------------------------

type recordingBroadcaster struct {
	mu       sync.Mutex
	calls    []*nom.DetailedMomentum
	onCalled func(dm *nom.DetailedMomentum, propagate bool)
}

func (rb *recordingBroadcaster) BroadcastMomentum(dm *nom.DetailedMomentum, propagate bool) {
	if rb.onCalled != nil {
		rb.onCalled(dm, propagate)
	}
	rb.mu.Lock()
	rb.calls = append(rb.calls, dm)
	rb.mu.Unlock()
}

func (rb *recordingBroadcaster) count() int {
	rb.mu.Lock()
	defer rb.mu.Unlock()
	return len(rb.calls)
}

func TestPillarWorker_BroadcastLatenessGate_StartTimePlus3s(t *testing.T) {
	const genesisTs = uint64(1_700_000_000)
	tl := newTestLedger(t, nil, genesisTs)

	// Case 1: now == StartTime + 3s (exact boundary <= StartTime + 3s) -> MUST broadcast!
	slot1Start := time.Unix(int64(genesisTs+10), 0).UTC()
	slot1End := slot1Start.Add(10 * time.Second)
	clk := common.NewMockClock(slot1Start.Add(3 * time.Second))
	rb := &recordingBroadcaster{}

	w, err := NewPillarWorker(WorkerConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		MomentumVM:   tl.mvm,
		ProducerKey:  tl.producer,
		Broadcaster:  rb,
		Clock:        clk,
	})
	if err != nil {
		t.Fatalf("NewPillarWorker: %v", err)
	}

	res1, err := w.ProduceSlot(context.Background(), SlotEvent{
		Producer:  tl.producer.Address,
		StartTime: slot1Start,
		EndTime:   slot1End,
	})
	if err != nil {
		t.Fatalf("ProduceSlot at exact +3s: %v", err)
	}
	if !res1.Broadcasted || rb.count() != 1 {
		t.Fatalf("expected broadcast at exact StartTime+3s: broadcasted=%v count=%d", res1.Broadcasted, rb.count())
	}
	if tl.mp.Height() != 2 {
		t.Fatalf("height=%d, want 2", tl.mp.Height())
	}

	// Case 2: now == StartTime + 3s + 1ms (> StartTime + 3s, still < EndTime - 250ms)
	// -> MUST NOT commit locally AND MUST NOT broadcast (LUP-181, go-zenon
	// pillar/worker.go parity: a too-late momentum is never inserted, so the
	// producer cannot self-fork onto an unbroadcast block).
	frontierHash := tl.mp.Hash()
	slot2Start := time.Unix(int64(genesisTs+20), 0).UTC()
	slot2End := slot2Start.Add(10 * time.Second)
	clk.Set(slot2Start.Add(3*time.Second + time.Millisecond))

	res2, err := w.ProduceSlot(context.Background(), SlotEvent{
		Producer:  tl.producer.Address,
		StartTime: slot2Start,
		EndTime:   slot2End,
	})
	if !errors.Is(err, ErrMomentumTooLate) {
		t.Fatalf("ProduceSlot at +3s+1ms: err=%v, want ErrMomentumTooLate", err)
	}
	if res2 == nil || res2.SkippedReason != "too_late" || res2.Detailed != nil {
		t.Fatalf("late slot result = %+v, want SkippedReason=too_late and no Detailed", res2)
	}
	if res2.Broadcasted || rb.count() != 1 {
		t.Fatalf("broadcast MUST be suppressed past StartTime+3s: broadcasted=%v count=%d", res2.Broadcasted, rb.count())
	}
	if tl.mp.Height() != 2 || tl.mp.Hash() != frontierHash {
		t.Fatalf("late momentum MUST NOT commit locally: height=%d hash=%s, want (2, %s)",
			tl.mp.Height(), tl.mp.Hash(), frontierHash)
	}
}

// lateBuildWorker wires a PillarWorker whose builder runs the real
// ContentSelector and then invokes afterBuild (to move the mock clock and/or
// inspect the built momentum) before returning it to the worker. A nil rb
// leaves the worker without a Broadcaster.
func lateBuildWorker(
	t *testing.T,
	tl *testLedger,
	clk *common.MockClock,
	rb MomentumBroadcaster,
	supervisorInterval time.Duration,
	afterBuild func(req BuildRequest, res *BuildResult),
) (*PillarWorker, *atomic.Int32) {
	t.Helper()
	cs := NewContentSelector(ContentSelectorConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		MomentumVM:   tl.mvm,
		Params:       tl.params,
	})
	var builds atomic.Int32
	w, err := NewPillarWorker(WorkerConfig{
		MomentumPool:       tl.mp,
		AccountPool:        tl.ap,
		MomentumVM:         tl.mvm,
		ProducerKey:        tl.producer,
		Params:             tl.params,
		Broadcaster:        rb,
		Clock:              clk,
		SupervisorInterval: supervisorInterval,
		Builder: &hookBuilder{
			fn: func(ctx context.Context, req BuildRequest) (*BuildResult, error) {
				builds.Add(1)
				res, err := cs.SelectAndBuildMomentum(ctx, req)
				if err == nil && afterBuild != nil {
					afterBuild(req, res)
				}
				return res, err
			},
		},
	})
	if err != nil {
		t.Fatalf("NewPillarWorker: %v", err)
	}
	return w, &builds
}

// lateBuildChainListener counts InsertMomentum callbacks (fired by
// DeferredChainEvents.Notify after a local commit) and optionally runs a hook.
type lateBuildChainListener struct {
	inserts  atomic.Int32
	onInsert func(m *nom.Momentum)
}

func (l *lateBuildChainListener) InsertMomentum(m *nom.Momentum) {
	l.inserts.Add(1)
	if l.onInsert != nil {
		l.onInsert(m)
	}
}

func (l *lateBuildChainListener) DeleteMomentum(_ *nom.Momentum) {}

// TestPillarWorker_LateBuildDroppedWithoutCommit pins LUP-181 (#45): a
// momentum whose SelectAndBuildMomentum finishes past StartTime + 3s or past
// EndTime - 250ms MUST be dropped before AddMomentumTransactionDeferred, even
// when the 100ms deadline supervisor has not yet cancelled slotCtx. The clock
// is a MockClock moved from inside the builder, so every case is deterministic.
func TestPillarWorker_LateBuildDroppedWithoutCommit(t *testing.T) {
	const genesisTs = uint64(1_700_000_000)
	// A supervisor interval far longer than the test guarantees the ticker
	// never fires: only the explicit pre-commit clock check can reject.
	const neverTick = time.Hour

	slotStart := time.Unix(int64(genesisTs+10), 0).UTC()
	slotEnd := slotStart.Add(10 * time.Second)
	cutoff := slotStart.Add(BroadcastLatenessLimit)
	hardDeadline := slotEnd.Add(-DeadlineMargin)

	assertNoCommit := func(t *testing.T, tl *testLedger, frontier types.Hash, rb *recordingBroadcaster, listener *lateBuildChainListener) {
		t.Helper()
		if tl.mp.Height() != 1 || tl.mp.Hash() != frontier {
			t.Fatalf("late build MUST NOT commit: height=%d hash=%s, want (1, %s)", tl.mp.Height(), tl.mp.Hash(), frontier)
		}
		if n := rb.count(); n != 0 {
			t.Fatalf("late build MUST NOT broadcast: broadcasts=%d", n)
		}
		if n := listener.inserts.Load(); n != 0 {
			t.Fatalf("late build MUST NOT emit InsertMomentum: inserts=%d", n)
		}
	}

	newLedger := func(t *testing.T) (*testLedger, types.Hash, *lateBuildChainListener) {
		t.Helper()
		tl := newTestLedger(t, nil, genesisTs)
		listener := &lateBuildChainListener{}
		tl.mp.RegisterListener(listener)
		t.Cleanup(func() { tl.mp.UnregisterListener(listener) })
		return tl, tl.mp.Hash(), listener
	}

	t.Run("build_finishes_past_StartTime_plus_3s", func(t *testing.T) {
		tl, genesisHash, listener := newLedger(t)
		clk := common.NewMockClock(slotStart)
		rb := &recordingBroadcaster{}
		w, builds := lateBuildWorker(t, tl, clk, rb, neverTick, func(BuildRequest, *BuildResult) {
			// Past the 3s cutoff but well before EndTime - 250ms: the
			// supervisor would never cancel this build.
			clk.Set(cutoff.Add(time.Millisecond))
		})

		res, err := w.ProduceSlot(context.Background(), SlotEvent{
			Producer:  tl.producer.Address,
			StartTime: slotStart,
			EndTime:   slotEnd,
		})
		if !errors.Is(err, ErrMomentumTooLate) {
			t.Fatalf("err=%v, want ErrMomentumTooLate", err)
		}
		if res == nil || res.SkippedReason != "too_late" || res.Detailed != nil || res.Broadcasted {
			t.Fatalf("res=%+v, want SkippedReason=too_late, no Detailed, not broadcast", res)
		}
		if builds.Load() != 1 {
			t.Fatalf("builder calls=%d, want 1 (the late build itself)", builds.Load())
		}
		assertNoCommit(t, tl, genesisHash, rb, listener)
	})

	t.Run("late_slot_then_next_on_time_slot_on_same_running_worker_includes_pending_block", func(t *testing.T) {
		// Recovery on the SAME running worker, driven exactly as in production
		// (Start + SubmitSlot + OnSlotComplete): a late slot whose build is
		// dropped must leave the chain frontier AND the AccountPool untouched,
		// so the next on-time slot extends the original frontier and still
		// includes the pending account block the dropped build had selected.
		tl, _, listener := newLedger(t)
		user := testKeyPair(t, 0x45)
		recv := testUserAddr(0x46)
		qsrFund, _ := common.FromUint64(500).Mul(tl.params.Config().OneCoin)
		znnFund, _ := common.FromUint64(1000).Mul(tl.params.Config().OneCoin)
		tl.commitStatePatch(genesisTs+10, false, 0, 0, func(p *storage.Patch) {
			tl.putBalance(p, user.Address, types.ZnnTokenStandard, znnFund)
			tl.putFusedQsr(p, user.Address, qsrFund)
		})
		frontier := tl.mp.Hash() // height 2
		baseInserts := listener.inserts.Load()
		pending := tl.signAndPoolUserSend(user, recv, types.ZnnTokenStandard, common.FromUint64(5), nil, 21_000, types.ZeroHashHeight)

		lateStart := time.Unix(int64(genesisTs+20), 0).UTC()
		lateSlot := SlotEvent{Producer: tl.producer.Address, StartTime: lateStart, EndTime: lateStart.Add(10 * time.Second)}
		nextStart := lateStart.Add(10 * time.Second)
		nextSlot := SlotEvent{Producer: tl.producer.Address, StartTime: nextStart, EndTime: nextStart.Add(10 * time.Second)}

		hasPending := func(dm *nom.DetailedMomentum) bool {
			for _, b := range dm.AccountBlocks {
				if b.Hash == pending.Hash {
					return true
				}
			}
			return false
		}

		clk := common.NewMockClock(lateStart)
		rb := &recordingBroadcaster{}
		var lateBuildSelectedPending atomic.Bool
		w, builds := lateBuildWorker(t, tl, clk, rb, neverTick, func(req BuildRequest, res *BuildResult) {
			if !req.SlotStartTime.Equal(lateStart) {
				return
			}
			lateBuildSelectedPending.Store(hasPending(res.Tx.Detailed))
			clk.Set(lateStart.Add(BroadcastLatenessLimit + time.Millisecond))
		})

		type slotOutcome struct {
			slot SlotEvent
			res  *ProduceResult
			err  error
		}
		outcomes := make(chan slotOutcome, 2)
		w.onSlotComplete = func(slot SlotEvent, res *ProduceResult, err error) {
			outcomes <- slotOutcome{slot: slot, res: res, err: err}
		}
		if err := w.Start(context.Background(), nil); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer w.Stop()

		runSlot := func(slot SlotEvent) slotOutcome {
			t.Helper()
			if !w.SubmitSlot(slot) {
				t.Fatalf("SubmitSlot(%s) returned false while running", slot.StartTime)
			}
			select {
			case o := <-outcomes:
				if !o.slot.StartTime.Equal(slot.StartTime) {
					t.Fatalf("OnSlotComplete slot=%s, want %s", o.slot.StartTime, slot.StartTime)
				}
				return o
			case <-time.After(10 * time.Second):
				t.Fatalf("timed out waiting for OnSlotComplete(%s)", slot.StartTime)
			}
			return slotOutcome{}
		}

		// 1. Late slot: built (with the pending block), then dropped uncommitted.
		late := runSlot(lateSlot)
		if !errors.Is(late.err, ErrMomentumTooLate) {
			t.Fatalf("late slot OnSlotComplete err=%v, want ErrMomentumTooLate", late.err)
		}
		if late.res == nil || late.res.SkippedReason != "too_late" || late.res.Detailed != nil || late.res.Broadcasted {
			t.Fatalf("late slot OnSlotComplete res=%+v, want SkippedReason=too_late, no Detailed, not broadcast", late.res)
		}
		if !lateBuildSelectedPending.Load() {
			t.Fatalf("precondition: the dropped late build must have selected pending block %s", pending.Hash)
		}
		if tl.mp.Height() != 2 || tl.mp.Hash() != frontier || rb.count() != 0 || listener.inserts.Load() != baseInserts {
			t.Fatalf("late slot MUST NOT commit/broadcast: height=%d hash=%s broadcasts=%d inserts=%d, want (2, %s, 0, %d)",
				tl.mp.Height(), tl.mp.Hash(), rb.count(), listener.inserts.Load(), frontier, baseInserts)
		}
		if got := tl.ap.GetUncommittedAccountBlocksByAddress(user.Address); len(got) != 1 || got[0].Hash != pending.Hash {
			t.Fatalf("dropped build MUST leave the pending block in AccountPool: got %v", got)
		}

		// 2. Next on-time slot on the same running worker: extends the
		// original frontier, includes the pending block, commits, broadcasts.
		clk.Set(nextStart)
		next := runSlot(nextSlot)
		if next.err != nil {
			t.Fatalf("next on-time slot OnSlotComplete err=%v", next.err)
		}
		if next.res == nil || next.res.Detailed == nil || next.res.SkippedReason != "" || !next.res.Broadcasted {
			t.Fatalf("next slot OnSlotComplete res=%+v, want committed + broadcast", next.res)
		}
		m := next.res.Detailed.Momentum
		if m.Height != 3 || m.PreviousHash != frontier || m.TimestampUnix != uint64(nextStart.Unix()) {
			t.Fatalf("next momentum h=%d parent=%s ts=%d, want (3, %s, %d)", m.Height, m.PreviousHash, m.TimestampUnix, frontier, nextStart.Unix())
		}
		if !hasPending(next.res.Detailed) {
			t.Fatalf("next momentum MUST include pending block %s", pending.Hash)
		}
		if tl.mp.Height() != 3 || tl.mp.Hash() != m.Hash || rb.count() != 1 || listener.inserts.Load() != baseInserts+1 {
			t.Fatalf("height=%d hash=%s broadcasts=%d inserts=%d, want (3, %s, 1, %d)",
				tl.mp.Height(), tl.mp.Hash(), rb.count(), listener.inserts.Load(), m.Hash, baseInserts+1)
		}
		if got := tl.ap.GetUncommittedAccountBlocksByAddress(user.Address); len(got) != 0 {
			t.Fatalf("pending block MUST be committed by the next momentum: still uncommitted %v", got)
		}
		if builds.Load() != 2 {
			t.Fatalf("builder calls=%d, want 2 (late + next)", builds.Load())
		}
	})

	t.Run("build_finishes_at_exact_StartTime_plus_3s_commits_and_broadcasts", func(t *testing.T) {
		tl, genesisHash, listener := newLedger(t)
		clk := common.NewMockClock(slotStart)
		rb := &recordingBroadcaster{}
		w, _ := lateBuildWorker(t, tl, clk, rb, neverTick, func(BuildRequest, *BuildResult) {
			clk.Set(cutoff) // exact boundary is still on time (now <= StartTime + 3s)
		})

		res, err := w.ProduceSlot(context.Background(), SlotEvent{
			Producer:  tl.producer.Address,
			StartTime: slotStart,
			EndTime:   slotEnd,
		})
		if err != nil {
			t.Fatalf("ProduceSlot at exact cutoff: %v", err)
		}
		if !res.Broadcasted || rb.count() != 1 || tl.mp.Height() != 2 || listener.inserts.Load() != 1 {
			t.Fatalf("broadcasted=%v broadcasts=%d height=%d inserts=%d, want (true, 1, 2, 1)",
				res.Broadcasted, rb.count(), tl.mp.Height(), listener.inserts.Load())
		}
		if res.Detailed.Momentum.PreviousHash != genesisHash {
			t.Fatalf("parent=%s, want %s", res.Detailed.Momentum.PreviousHash, genesisHash)
		}
	})

	t.Run("build_finishes_past_EndTime_minus_250ms_before_supervisor_tick", func(t *testing.T) {
		tl, genesisHash, listener := newLedger(t)
		clk := common.NewMockClock(slotStart)
		rb := &recordingBroadcaster{}
		w, _ := lateBuildWorker(t, tl, clk, rb, neverTick, func(BuildRequest, *BuildResult) {
			clk.Set(hardDeadline) // supervisor has not ticked; slotCtx is still live
		})

		res, err := w.ProduceSlot(context.Background(), SlotEvent{
			Producer:  tl.producer.Address,
			StartTime: slotStart,
			EndTime:   slotEnd,
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err=%v, want context.DeadlineExceeded", err)
		}
		if res == nil || res.Detailed != nil || res.Broadcasted {
			t.Fatalf("res=%+v, want no Detailed and not broadcast", res)
		}
		assertNoCommit(t, tl, genesisHash, rb, listener)
	})

	t.Run("short_slot_hard_deadline_before_3s_cutoff", func(t *testing.T) {
		// EndTime - 250ms precedes StartTime + 3s: the hard deadline alone
		// must reject even though the 3s cutoff has not passed.
		tl, genesisHash, listener := newLedger(t)
		shortEnd := slotStart.Add(2 * time.Second)
		shortDeadline := shortEnd.Add(-DeadlineMargin)
		clk := common.NewMockClock(slotStart)
		rb := &recordingBroadcaster{}
		w, _ := lateBuildWorker(t, tl, clk, rb, neverTick, func(BuildRequest, *BuildResult) {
			clk.Set(shortDeadline)
		})

		_, err := w.ProduceSlot(context.Background(), SlotEvent{
			Producer:  tl.producer.Address,
			StartTime: slotStart,
			EndTime:   shortEnd,
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err=%v, want context.DeadlineExceeded", err)
		}
		assertNoCommit(t, tl, genesisHash, rb, listener)
	})

	t.Run("already_past_cutoff_rejected_before_L1_and_build", func(t *testing.T) {
		// An already-late slot is rejected BEFORE contending for L1: with
		// another holder (e.g. a sync-pipeline chunk import) sitting on
		// chainInsertMu, ProduceSlot must still return promptly instead of
		// waiting for L1 just to drop the slot.
		tl, genesisHash, listener := newLedger(t)
		clk := common.NewMockClock(cutoff.Add(time.Millisecond))
		rb := &recordingBroadcaster{}
		w, builds := lateBuildWorker(t, tl, clk, rb, neverTick, nil)

		tl.mp.AcquireInsert()
		var releaseOnce sync.Once
		releaseL1 := func() { releaseOnce.Do(tl.mp.ReleaseInsert) }
		defer releaseL1()

		type produceOut struct {
			res *ProduceResult
			err error
		}
		done := make(chan produceOut, 1)
		go func() {
			res, err := w.ProduceSlot(context.Background(), SlotEvent{
				Producer:  tl.producer.Address,
				StartTime: slotStart,
				EndTime:   slotEnd,
			})
			done <- produceOut{res: res, err: err}
		}()
		var out produceOut
		select {
		case out = <-done:
		case <-time.After(5 * time.Second):
			releaseL1()
			<-done
			t.Fatalf("already-late slot blocked on L1 instead of being rejected before AcquireInsert")
		}
		releaseL1()

		res, err := out.res, out.err
		if !errors.Is(err, ErrMomentumTooLate) || res == nil || res.SkippedReason != "too_late" {
			t.Fatalf("res=%+v err=%v, want too_late / ErrMomentumTooLate", res, err)
		}
		if builds.Load() != 0 {
			t.Fatalf("builder calls=%d, want 0 (L1 must not be held for a doomed build)", builds.Load())
		}
		assertNoCommit(t, tl, genesisHash, rb, listener)
	})

	t.Run("committed_without_broadcaster_reports_no_broadcast_attempt", func(t *testing.T) {
		// Broadcasted records a hand-off to a configured Broadcaster; with
		// none configured the momentum still commits but is not reported as
		// broadcast.
		tl, genesisHash, listener := newLedger(t)
		clk := common.NewMockClock(slotStart)
		w, _ := lateBuildWorker(t, tl, clk, nil, neverTick, nil)

		res, err := w.ProduceSlot(context.Background(), SlotEvent{
			Producer:  tl.producer.Address,
			StartTime: slotStart,
			EndTime:   slotEnd,
		})
		if err != nil {
			t.Fatalf("ProduceSlot: %v", err)
		}
		if res.Detailed == nil || res.Broadcasted {
			t.Fatalf("res=%+v, want committed (Detailed set) with Broadcasted=false", res)
		}
		if tl.mp.Height() != 2 || res.Detailed.Momentum.PreviousHash != genesisHash || listener.inserts.Load() != 1 {
			t.Fatalf("height=%d parent=%s inserts=%d, want (2, %s, 1)",
				tl.mp.Height(), res.Detailed.Momentum.PreviousHash, listener.inserts.Load(), genesisHash)
		}
	})

	t.Run("committed_momentum_is_always_broadcast_even_if_clock_crosses_cutoff_after_commit", func(t *testing.T) {
		// Once committed locally, a momentum MUST be broadcast: crossing the
		// cutoff during post-commit Notify() must not suppress it (that would
		// recreate the commit-without-broadcast self-fork).
		tl, _, listener := newLedger(t)
		clk := common.NewMockClock(slotStart)
		listener.onInsert = func(*nom.Momentum) { clk.Set(cutoff.Add(time.Second)) }
		rb := &recordingBroadcaster{}
		w, _ := lateBuildWorker(t, tl, clk, rb, neverTick, nil)

		res, err := w.ProduceSlot(context.Background(), SlotEvent{
			Producer:  tl.producer.Address,
			StartTime: slotStart,
			EndTime:   slotEnd,
		})
		if err != nil {
			t.Fatalf("ProduceSlot: %v", err)
		}
		if listener.inserts.Load() != 1 || tl.mp.Height() != 2 {
			t.Fatalf("inserts=%d height=%d, want (1, 2)", listener.inserts.Load(), tl.mp.Height())
		}
		if !res.Broadcasted || rb.count() != 1 {
			t.Fatalf("committed momentum MUST be broadcast: broadcasted=%v broadcasts=%d", res.Broadcasted, rb.count())
		}
	})
}

// -----------------------------------------------------------------------------
// 11. Unlock-L1-Before-Broadcast, ReadyToProduce Gate, Serialization & Stop
// -----------------------------------------------------------------------------

type l1CheckChainListener struct {
	mp      *chain.MomentumPool
	checked atomic.Bool
}

func (l *l1CheckChainListener) InsertMomentum(_ *nom.Momentum) {
	// Proves L1 MomentumPool.AcquireInsert() is NOT held during listener callbacks.
	l.mp.AcquireInsert()
	l.mp.ReleaseInsert()
	l.checked.Store(true)
}

func (l *l1CheckChainListener) DeleteMomentum(_ *nom.Momentum) {}

func TestPillarWorker_UnlockL1BeforeBroadcast_ReadyGate_AndLifecycle(t *testing.T) {
	const genesisTs = uint64(1_700_000_000)
	tl := newTestLedger(t, nil, genesisTs)

	// Register a chain listener that re-acquires L1 to prove DeferredChainEvents.Notify()
	// executes strictly OUTSIDE L1.
	listener := &l1CheckChainListener{mp: tl.mp}
	tl.mp.RegisterListener(listener)
	defer tl.mp.UnregisterListener(listener)

	broadcastL1Free := atomic.Bool{}
	rb := &recordingBroadcaster{
		onCalled: func(_ *nom.DetailedMomentum, propagate bool) {
			if !propagate {
				t.Errorf("expected propagate=true for newly produced momentum")
			}
			// Re-acquiring L1 on the SAME goroutine inside BroadcastMomentum would
			// immediately deadlock if PillarWorker still held L1 across broadcast!
			tl.mp.AcquireInsert()
			tl.mp.ReleaseInsert()
			broadcastL1Free.Store(true)
		},
	}

	ready := atomic.Bool{}
	clk := common.NewMockClock(time.Unix(int64(genesisTs+10), 0).UTC())

	// Track peak concurrency inside builder to verify working sync.Mutex enforces 1 slot at a time.
	var activeBuilds atomic.Int32
	var maxConcurrent atomic.Int32
	cs := NewContentSelector(ContentSelectorConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		MomentumVM:   tl.mvm,
		Params:       tl.params,
	})

	w, err := NewPillarWorker(WorkerConfig{
		MomentumPool:   tl.mp,
		AccountPool:    tl.ap,
		MomentumVM:     tl.mvm,
		ProducerKey:    tl.producer,
		Broadcaster:    rb,
		ReadyToProduce: ready.Load,
		Clock:          clk,
		Builder: &hookBuilder{
			fn: func(ctx context.Context, req BuildRequest) (*BuildResult, error) {
				cur := activeBuilds.Add(1)
				for {
					prev := maxConcurrent.Load()
					if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
				defer activeBuilds.Add(-1)
				return cs.SelectAndBuildMomentum(ctx, req)
			},
		},
	})
	if err != nil {
		t.Fatalf("NewPillarWorker: %v", err)
	}

	slot1 := SlotEvent{
		Producer:  tl.producer.Address,
		StartTime: time.Unix(int64(genesisTs+10), 0).UTC(),
		EndTime:   time.Unix(int64(genesisTs+20), 0).UTC(),
	}

	// ReadyToProduce() == false -> blocked cleanly.
	if _, err := w.ProduceSlot(context.Background(), slot1); !errors.Is(err, ErrNotReadyToProduce) {
		t.Fatalf("expected ErrNotReadyToProduce when not ready, got %v", err)
	}

	// Wrong producer address -> skipped cleanly without error.
	ready.Store(true)
	skipRes, err := w.ProduceSlot(context.Background(), SlotEvent{
		Producer:  testUserAddr(0xaa),
		StartTime: slot1.StartTime,
		EndTime:   slot1.EndTime,
	})
	if err != nil || skipRes.SkippedReason != "not_producer" {
		t.Fatalf("expected not_producer skip, got res=%+v err=%v", skipRes, err)
	}

	// Launch 2 concurrent ProduceSlot calls for consecutive slots: working sync.Mutex
	// must serialize them strictly (maxConcurrent == 1) and release L1 before broadcast!
	slot2 := SlotEvent{
		Producer:  tl.producer.Address,
		StartTime: time.Unix(int64(genesisTs+20), 0).UTC(),
		EndTime:   time.Unix(int64(genesisTs+30), 0).UTC(),
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = w.ProduceSlot(context.Background(), slot1)
	}()
	// Small stagger so slot1 enters working mutex first, then slot2 blocks on working mutex.
	// Keep clock at slot1.StartTime+2s (<= slot1.StartTime+3s AND <= slot2.StartTime+3s).
	time.Sleep(5 * time.Millisecond)
	go func() {
		defer wg.Done()
		_, errs[1] = w.ProduceSlot(context.Background(), slot2)
	}()
	wg.Wait()

	for i, e := range errs {
		if e != nil {
			t.Fatalf("concurrent ProduceSlot[%d] failed: %v", i, e)
		}
	}
	if maxConcurrent.Load() != 1 {
		t.Fatalf("working mutex failed to serialize slots: maxConcurrent=%d", maxConcurrent.Load())
	}
	if !listener.checked.Load() {
		t.Fatalf("chain listener did not run outside L1")
	}
	if !broadcastL1Free.Load() {
		t.Fatalf("Broadcaster did not verify L1 released before BroadcastMomentum")
	}
	if tl.mp.Height() != 3 || rb.count() != 2 {
		t.Fatalf("height=%d broadcasts=%d, want (3, 2)", tl.mp.Height(), rb.count())
	}

	// Background Start / SubmitSlot / Stop lifecycle + zero goroutine leaks.
	beforeG := runtime.NumGoroutine()
	doneCh := make(chan error, 1)
	w.onSlotComplete = func(_ SlotEvent, _ *ProduceResult, err error) {
		doneCh <- err
	}
	if err := w.Start(context.Background(), nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	slot3 := SlotEvent{
		Producer:  tl.producer.Address,
		StartTime: time.Unix(int64(genesisTs+30), 0).UTC(),
		EndTime:   time.Unix(int64(genesisTs+40), 0).UTC(),
	}
	clk.Set(slot3.StartTime)
	if !w.SubmitSlot(slot3) {
		t.Fatalf("SubmitSlot returned false while running")
	}
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("background slot3 failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for background slot3")
	}
	if tl.mp.Height() != 4 {
		t.Fatalf("height=%d, want 4 after background slot3", tl.mp.Height())
	}

	w.Stop()
	w.Stop() // idempotent
	if w.SubmitSlot(slot3) {
		t.Fatalf("SubmitSlot must return false after Stop")
	}

	// Allow runtime scheduler to settle and verify no leaked goroutines.
	time.Sleep(20 * time.Millisecond)
	afterG := runtime.NumGoroutine()
	if afterG > beforeG+2 {
		t.Fatalf("potential goroutine leak after Stop: before=%d after=%d", beforeG, afterG)
	}
}

type stubFatalBuilder struct {
	mu  sync.Mutex
	err error
}

func (b *stubFatalBuilder) setErr(err error) {
	b.mu.Lock()
	b.err = err
	b.mu.Unlock()
}

func (b *stubFatalBuilder) SelectAndBuildMomentum(_ context.Context, _ BuildRequest) (*BuildResult, error) {
	b.mu.Lock()
	err := b.err
	b.mu.Unlock()
	return nil, err
}

func TestPillarWorker_OnFatalErrorPropagation(t *testing.T) {
	const genesisTs = uint64(1_700_000_000)
	tl := newTestLedger(t, nil, genesisTs)
	clk := common.NewMockClock(time.Unix(int64(genesisTs+10), 0).UTC())

	builder := &stubFatalBuilder{}
	var (
		fatalMu   sync.Mutex
		fatalErrs []error
	)
	fatalCh := make(chan error, 4)

	w, err := NewPillarWorker(WorkerConfig{
		MomentumPool:   tl.mp,
		AccountPool:    tl.ap,
		MomentumVM:     tl.mvm,
		ProducerKey:    tl.producer,
		Builder:        builder,
		ReadyToProduce: func() bool { return true },
		Clock:          clk,
		OnFatalError: func(err error) {
			// Verify L1 AcquireInsert() is NOT held when OnFatalError fires!
			tl.mp.AcquireInsert()
			tl.mp.ReleaseInsert()
			fatalMu.Lock()
			fatalErrs = append(fatalErrs, err)
			fatalMu.Unlock()
			fatalCh <- err
		},
	})
	if err != nil {
		t.Fatalf("NewPillarWorker: %v", err)
	}

	slot := SlotEvent{
		Producer:  tl.producer.Address,
		StartTime: time.Unix(int64(genesisTs+10), 0).UTC(),
		EndTime:   time.Unix(int64(genesisTs+20), 0).UTC(),
	}

	// 1. Non-fatal error does NOT invoke OnFatalError.
	builder.setErr(ErrStaleSlotTimestamp)
	if _, err := w.ProduceSlot(context.Background(), slot); !errors.Is(err, ErrStaleSlotTimestamp) {
		t.Fatalf("ProduceSlot non-fatal err = %v, want ErrStaleSlotTimestamp", err)
	}
	fatalMu.Lock()
	if len(fatalErrs) != 0 {
		t.Fatalf("OnFatalError must NOT fire on non-fatal error, got %v", fatalErrs)
	}
	fatalMu.Unlock()

	// 2. Direct ProduceSlot wrapping ErrCanonicalStateUncertain invokes OnFatalError once.
	uncertainErr := errors.Join(chain.ErrCanonicalStateUncertain, errors.New("rollback i/o fault"))
	builder.setErr(uncertainErr)
	if _, err := w.ProduceSlot(context.Background(), slot); !errors.Is(err, chain.ErrCanonicalStateUncertain) {
		t.Fatalf("ProduceSlot uncertain err = %v", err)
	}
	select {
	case got := <-fatalCh:
		if !errors.Is(got, chain.ErrCanonicalStateUncertain) {
			t.Fatalf("OnFatalError got %v, want ErrCanonicalStateUncertain", got)
		}
	default:
		t.Fatalf("OnFatalError was not invoked for ErrCanonicalStateUncertain")
	}

	// 3. Background Start slot loop wrapping ErrUnknownActiveSpork invokes OnFatalError once (not ignored, not duplicated!).
	sporkErr := errors.Join(chain.ErrUnknownActiveSpork, errors.New("spork 0xdeadbeef"))
	builder.setErr(sporkErr)
	if err := w.Start(context.Background(), nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer w.Stop()

	if !w.SubmitSlot(slot) {
		t.Fatalf("SubmitSlot returned false")
	}
	select {
	case got := <-fatalCh:
		if !errors.Is(got, chain.ErrUnknownActiveSpork) {
			t.Fatalf("background OnFatalError got %v, want ErrUnknownActiveSpork", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for background OnFatalError")
	}

	time.Sleep(30 * time.Millisecond)
	fatalMu.Lock()
	defer fatalMu.Unlock()
	if len(fatalErrs) != 2 {
		t.Fatalf("OnFatalError count = %d, want exact 2 (1 direct + 1 background)", len(fatalErrs))
	}
}

// -----------------------------------------------------------------------------
// 12. P7-01 & P7-02 Regression Tests
// -----------------------------------------------------------------------------

func TestSporkMaskAtHeight_EnforcementHeightZeroAndParamsIDs(t *testing.T) {
	const genesisTs = uint64(1_700_000_000)

	t.Run("enforcement_height_zero_active_above_height_1", func(t *testing.T) {
		tl := newTestLedger(t, nil, genesisTs)

		// Pre-activate AcceleratorSpork and DynamicPlasmaSpork with EnforcementHeight == 0.
		tl.commitStatePatch(genesisTs+10, false, 0, 0, func(p *storage.Patch) {
			tl.putActiveSpork(p, types.AcceleratorSpork, "accelerator", 0)
			tl.putActiveSpork(p, types.DynamicPlasmaSpork, "dynamic-plasma", 0)
		})

		ms, rel := tl.mp.GetFrontierMomentumStore()
		defer rel()

		// Height <= 1 MUST still yield mask 0.
		for _, h := range []uint64{0, 1} {
			mask, err := sporkMaskAtHeight(ms, h, tl.params)
			if err != nil {
				t.Fatalf("sporkMaskAtHeight(%d): %v", h, err)
			}
			if mask != 0 {
				t.Fatalf("sporkMaskAtHeight(%d) = %d, want 0", h, mask)
			}
		}

		// Height == 2 MUST treat Activated && EnforcementHeight==0 as active (P7-01)!
		wantMask := common.SporkVariantKey(true, false, false, true, false)
		mask2, err := sporkMaskAtHeight(ms, 2, tl.params)
		if err != nil {
			t.Fatalf("sporkMaskAtHeight(2): %v", err)
		}
		if mask2 != wantMask {
			t.Fatalf("sporkMaskAtHeight(2) = %d, want %d (Accelerator+DynamicPlasma at EH=0)", mask2, wantMask)
		}
	})

	t.Run("uses_params_spork_ids_over_globals", func(t *testing.T) {
		customAccel := types.Hash{0xaa, 0x01}
		customDP := types.Hash{0xbb, 0x02}

		pCfg := common.AlphanetParams().Config()
		pCfg.AcceleratorSporkID = customAccel
		pCfg.DynamicPlasmaSporkID = customDP
		pCfg.ImplementedSporks[0] = common.SporkDef{Name: "AcceleratorSpork", ID: customAccel}
		pCfg.ImplementedSporks[5] = common.SporkDef{Name: "DynamicPlasmaSpork", ID: customDP}
		customParams, err := common.NewProtocolParams(pCfg)
		if err != nil {
			t.Fatalf("NewProtocolParams: %v", err)
		}

		tl := newTestLedger(t, customParams, genesisTs)
		tl.commitStatePatch(genesisTs+10, false, 0, 0, func(p *storage.Patch) {
			tl.putActiveSpork(p, customAccel, "custom-accel", 0)
			tl.putActiveSpork(p, customDP, "custom-dp", 0)
		})

		ms, rel := tl.mp.GetFrontierMomentumStore()
		defer rel()

		wantMask := common.SporkVariantKey(true, false, false, true, false)
		gotMask, err := sporkMaskAtHeight(ms, 2, customParams)
		if err != nil {
			t.Fatalf("sporkMaskAtHeight(custom): %v", err)
		}
		if gotMask != wantMask {
			t.Fatalf("sporkMaskAtHeight(custom) = %d, want %d", gotMask, wantMask)
		}

		// With default AlphanetParams, custom IDs must NOT match.
		defaultMask, err := sporkMaskAtHeight(ms, 2, common.AlphanetParams())
		if err != nil {
			t.Fatalf("sporkMaskAtHeight(default): %v", err)
		}
		if defaultMask != 0 {
			t.Fatalf("sporkMaskAtHeight(default) = %d, want 0 for non-default IDs", defaultMask)
		}
	})

	t.Run("later_activation_not_retroactively_active_before_activated_at", func(t *testing.T) {
		tl := newTestLedger(t, nil, genesisTs)

		// Commit empty momentums at heights 2, 3, 4 (no spork recorded yet).
		tl.commitStatePatch(genesisTs+10, false, 0, 0, nil) // height 2
		tl.commitStatePatch(genesisTs+20, false, 0, 0, nil) // height 3
		tl.commitStatePatch(genesisTs+30, false, 0, 0, nil) // height 4

		// At height 5 (activatedAt == 5), land AcceleratorSpork with an earlier
		// EnforcementHeight == 3 (activatedAt > H for H in {3, 4} even though
		// EnforcementHeight <= H!).
		tl.commitStatePatch(genesisTs+40, false, 0, 0, func(p *storage.Patch) {
			tl.putActiveSpork(p, types.AcceleratorSpork, "accelerator", 3)
		}) // height 5

		// Advance frontier to height 6 so heights 2..5 are all historical relative to frontier.
		tl.commitStatePatch(genesisTs+50, false, 0, 0, nil) // height 6

		ms, rel := tl.mp.GetFrontierMomentumStore()
		defer rel()

		wantAccel := common.SporkVariantKey(true, false, false, false, false)

		// Heights 1..4 MUST return mask 0 because the spork had not yet landed at
		// those heights (activatedAt == 5 > H), even for H in {3, 4} where
		// EnforcementHeight (3) <= H!
		for _, h := range []uint64{1, 2, 3, 4} {
			got, err := sporkMaskAtHeight(ms, h, tl.params)
			if err != nil {
				t.Fatalf("sporkMaskAtHeight(%d): %v", h, err)
			}
			if got != 0 {
				t.Fatalf("sporkMaskAtHeight(%d) = %d, want 0 (activatedAt=5 > %d despite EnforcementHeight=3)", h, got, h)
			}
		}

		// Heights >= activatedAt (5 and 6) MUST see AcceleratorSpork active.
		for _, h := range []uint64{5, 6} {
			got, err := sporkMaskAtHeight(ms, h, tl.params)
			if err != nil {
				t.Fatalf("sporkMaskAtHeight(%d): %v", h, err)
			}
			if got != wantAccel {
				t.Fatalf("sporkMaskAtHeight(%d) = %d, want %d (Accelerator active at height >= activatedAt=5)", h, got, wantAccel)
			}
		}
	})
}

func TestSelectAndBuildMomentum_AlignsAccountBlocksWithContent_MixedEmbeddedAndUsers(t *testing.T) {
	const genesisTs = uint64(1_700_000_000)
	tl := newTestLedger(t, nil, genesisTs)

	// Create 3 distinct user keypairs and sort them ascending by Address so we can
	// deliberately bid HIGHEST plasma on the LARGEST address (forcing ContentSelector's
	// selection order to differ from canonical Momentum.Content AccountHeader order!).
	users := []*wallet.KeyPair{
		testKeyPair(t, 0x61),
		testKeyPair(t, 0x62),
		testKeyPair(t, 0x63),
	}
	for i := 0; i < len(users); i++ {
		for j := i + 1; j < len(users); j++ {
			if users[j].Address.Cmp(users[i].Address) < 0 {
				users[i], users[j] = users[j], users[i]
			}
		}
	}
	userSmall, userMid, userLarge := users[0], users[1], users[2]
	recv := testUserAddr(0xef)

	qsrLarge, _ := common.FromUint64(500).Mul(tl.params.Config().OneCoin)
	znnLarge, _ := common.FromUint64(500).Mul(tl.params.Config().OneCoin)
	tl.commitStatePatch(genesisTs+10, false, 0, 0, func(p *storage.Patch) {
		for _, u := range users {
			tl.putBalance(p, u.Address, types.ZnnTokenStandard, znnLarge)
			tl.putBalance(p, u.Address, types.QsrTokenStandard, qsrLarge)
			tl.putFusedQsr(p, u.Address, qsrLarge)
		}
	})

	// Commit user sends to PlasmaContract & PillarContract in height 3 so embedded
	// mailboxes have pending receives to auto-generate in height 4.
	fuseData, err := plasma.ABI().PackMethod("Fuse", userSmall.Address)
	if err != nil {
		t.Fatalf("PackMethod Fuse: %v", err)
	}
	tenQsr, _ := common.FromUint64(10).Mul(tl.params.Config().OneCoin)
	depData := abi_common.PackDepositQsr()
	tl.signAndPoolUserSend(userSmall, types.PlasmaContract, types.QsrTokenStandard, tenQsr, fuseData, pow.EmbeddedSimplePlasma, types.ZeroHashHeight)
	tl.signAndPoolUserSend(userMid, types.PillarContract, types.QsrTokenStandard, tenQsr, depData, pow.EmbeddedSimplePlasma, types.ZeroHashHeight)

	cs := NewContentSelector(ContentSelectorConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		MomentumVM:   tl.mvm,
		Params:       tl.params,
	})
	tl.mp.AcquireInsert()
	prepRes, err := cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
		SlotStartTime: time.Unix(int64(genesisTs+20), 0).UTC(),
		ProducerKey:   tl.producer,
		NowUnix:       genesisTs + 20,
	})
	if err != nil {
		tl.mp.ReleaseInsert()
		t.Fatalf("prep SelectAndBuildMomentum: %v", err)
	}
	prepEv, err := tl.mp.AddMomentumTransactionDeferred(prepRes.Tx)
	tl.mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("commit height 3: %v", err)
	}
	prepEv.Notify()

	// Generate embedded ContractReceive blocks for PlasmaContract + PillarContract.
	ar, err := NewAutoReceiver(AutoReceiverConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		Supervisor:   tl.sup,
	})
	if err != nil {
		t.Fatalf("NewAutoReceiver: %v", err)
	}
	autoBlocks, err := ar.GenerateRoundRobin(context.Background(), 10)
	if err != nil || len(autoBlocks) != 2 {
		t.Fatalf("GenerateRoundRobin got %d blocks (err=%v), want 2", len(autoBlocks), err)
	}

	// Queue mixed user sends with strictly DESCENDING plasma relative to address order
	// (userLarge bids 90k, userMid bids 60k, userSmall bids 21k + a second contiguous height-2 block)
	// so sel.Selected puts userLarge BEFORE userMid BEFORE userSmall — opposite of Content order!
	tl.signAndPoolUserSend(userLarge, recv, types.ZnnTokenStandard, common.FromUint64(1), nil, 90_000, types.ZeroHashHeight)
	tl.signAndPoolUserSend(userMid, recv, types.ZnnTokenStandard, common.FromUint64(2), nil, 60_000, types.ZeroHashHeight)
	tl.signAndPoolUserSend(userSmall, recv, types.ZnnTokenStandard, common.FromUint64(3), nil, 21_000, types.ZeroHashHeight)
	tl.signAndPoolUserSend(userSmall, recv, types.ZnnTokenStandard, common.FromUint64(4), nil, 21_000, types.ZeroHashHeight)

	// Build & broadcast via PillarWorker.ProduceSlot to verify alignment BOTH before
	// MomentumVM.ApplyMomentum AND on the broadcasted DetailedMomentum!
	var broadcasted *nom.DetailedMomentum
	rb := &recordingBroadcaster{
		onCalled: func(dm *nom.DetailedMomentum, _ bool) {
			broadcasted = dm
		},
	}
	slotStart := time.Unix(int64(genesisTs+30), 0).UTC()
	clk := common.NewMockClock(slotStart)
	w, err := NewPillarWorker(WorkerConfig{
		MomentumPool: tl.mp,
		AccountPool:  tl.ap,
		MomentumVM:   tl.mvm,
		ProducerKey:  tl.producer,
		Params:       tl.params,
		Broadcaster:  rb,
		Clock:        clk,
	})
	if err != nil {
		t.Fatalf("NewPillarWorker: %v", err)
	}

	// Capture parent store before ProduceSlot so we can also run full verifier.VerifyMomentum.
	parentStore, relParent := tl.mp.GetFrontierMomentumStore()
	defer relParent()

	prodRes, err := w.ProduceSlot(context.Background(), SlotEvent{
		Producer:  tl.producer.Address,
		StartTime: slotStart,
		EndTime:   slotStart.Add(10 * time.Second),
	})
	if err != nil {
		t.Fatalf("ProduceSlot mixed embedded+user blocks: %v", err)
	}
	if !prodRes.Broadcasted || broadcasted == nil {
		t.Fatalf("expected momentum to be broadcasted")
	}

	dm := prodRes.Detailed
	if len(dm.AccountBlocks) != 6 || len(dm.Momentum.Content) != 6 {
		t.Fatalf("got %d blocks / %d headers, want 6 (2 embedded + 4 user)", len(dm.AccountBlocks), len(dm.Momentum.Content))
	}

	// Confirm selection order genuinely differed from Content order (so this test catches P7-02!).
	orderDiffered := false
	for i, b := range prodRes.Selection.Selected {
		if b.Header() != dm.Momentum.Content[i] {
			orderDiffered = true
			break
		}
	}
	if !orderDiffered {
		t.Fatalf("expected Selection.Selected order to differ from canonical Content order")
	}

	// Assert exact 1:1 positional alignment on BOTH produced AND broadcasted DetailedMomentum!
	for label, target := range map[string]*nom.DetailedMomentum{
		"produced":    dm,
		"broadcasted": broadcasted,
	} {
		if err := verifier.VerifyDetailedContentMatch(target); err != nil {
			t.Fatalf("%s VerifyDetailedContentMatch failed: %v", label, err)
		}
		for i, hdr := range target.Momentum.Content {
			if target.AccountBlocks[i].Header() != hdr {
				t.Fatalf("%s index %d misaligned: block=%+v header=%+v", label, i, target.AccountBlocks[i].Header(), hdr)
			}
		}
	}

	// Verify the produced DetailedMomentum passes full verifier.VerifyMomentum against parentStore.
	vctx := verifier.NewStoreContext(parentStore, nil, nil, tl.params)
	if err := verifier.VerifyMomentum(vctx, dm, genesisTs+30); err != nil {
		t.Fatalf("verifier.VerifyMomentum failed on produced mixed momentum: %v", err)
	}
}
