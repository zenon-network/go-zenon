package supervisor

import (
	"bytes"
	"context"
	"math/rand"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
)

// TestVerifierAcceptedBlocksPreserveInvariants is a randomized Go property test
// over blocks accepted by the real Supervisor + Verifier stack (complementing
// crash-only fuzzing and matching the Bend `verify_accept_implies_invariants` law).
//
// Across both pre-DP and post-DP eras, it submits a mix of valid and adversarial
// send/receive candidates through `Supervisor.ApplyBlock` (with DefaultApplyOptions)
// and verifies that EVERY accepted block satisfies:
//  1. Strict account-chain height and previous-hash contiguity.
//  2. Plasma sufficiency (TotalPlasma >= BasePlasma) and fused plasma <= available cap.
//  3. Valid PoW nonce whenever Difficulty > 0.
//  4. Canonical MomentumAcknowledged in every era, and spork-recent when post-DP.
//  5. Strict ZNN value conservation (sum of account balances + unreceived in-flight sends).
//  6. Rejected blocks return an error and never mutate committed state.
func TestVerifierAcceptedBlocksPreserveInvariants(t *testing.T) {
	t.Parallel()

	for _, postDP := range []bool{false, true} {
		name := "pre_dp"
		if postDP {
			name = "post_dp"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runVerifierSoundnessProperty(t, postDP)
		})
	}
}

func runVerifierSoundnessProperty(t *testing.T, postDP bool) {
	t.Helper()

	const numAccounts = 4
	const initBalance uint64 = 10_000
	const fusedQsr uint64 = 50_000_000_000 // 500 QSR => 1,050,000 fusion plasma
	const steps = 120

	kps := make([]testKP, numAccounts)
	for i := range kps {
		kps[i] = newKP(byte(0x70 + i))
	}

	params, err := common.AlphanetParams().With(func(c *common.ProtocolParamsConfig) {
		c.ReceiverMismatchEnforcementHeight = 1
	})
	if err != nil {
		t.Fatalf("custom params: %v", err)
	}
	h := newSupHarness(t, params)
	sup := NewSupervisor(SupervisorConfig{
		Params:     h.params,
		ChainCache: h.chainCache,
	})

	var sporkEnfHeight uint64
	mGenesis := h.commitGenesis(func(ms *chain.MomentumStore) {
		for _, kp := range kps {
			seedBalance(t, ms, kp.addr, types.ZnnTokenStandard, common.FromUint64(initBalance))
			key := plasma.FusedAmountKey(kp.addr)
			b32 := common.FromUint64(fusedQsr).ToBytes32()
			if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(key[:], b32[:]); err != nil {
				t.Fatalf("seed fusedAmount: %v", err)
			}
		}
		if postDP {
			sporkEnfHeight = 2
			seedSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, sporkEnfHeight)
		}
	})

	ts := mGenesis.TimestampUnix
	if postDP {
		// Advance to height 2 so DynamicPlasmaSpork is enforced, while mGenesis (h=1) is stale.
		ts += 10
		h.commitCustomMomentum(ts, 2, 1000, 1000, nil)
	}

	type pendingSend struct {
		hash     types.Hash
		to       types.Address
		amount   uint64
		received bool
	}

	rng := rand.New(rand.NewSource(20261208 + int64(map[bool]int{false: 0, true: 1}[postDP])))
	expectedTotalZnn := uint64(numAccounts) * initBalance
	var sends []*pendingSend
	acceptedSends := 0
	acceptedRecvs := 0
	rejectedCount := 0

	type kvEntry struct {
		key, val []byte
	}
	type accountMeta struct {
		frontierHash   types.Hash
		frontierHeight uint64
		chainPlasma    common.Uint256
	}
	type committedSnap struct {
		kv       []kvEntry
		accounts []accountMeta
	}
	captureCommittedState := func(step int, height uint64) committedSnap {
		t.Helper()
		view := h.nomStore.AcquireView()
		defer view.Release()
		it, err := view.NewIter(nil, nil)
		if err != nil {
			t.Fatalf("step %d: NewIter: %v", step, err)
		}
		var kvs []kvEntry
		for ok := it.First(); ok; ok = it.Next() {
			k := append([]byte(nil), it.Key()...)
			v := append([]byte(nil), it.Value()...)
			kvs = append(kvs, kvEntry{key: k, val: v})
		}
		if err := it.Error(); err != nil {
			_ = it.Close()
			t.Fatalf("step %d: iter error: %v", step, err)
		}
		if err := it.Close(); err != nil {
			t.Fatalf("step %d: iter close: %v", step, err)
		}

		msSnap, relSnap := h.mp.GetFrontierMomentumStore()
		defer relSnap()
		accts := make([]accountMeta, len(kps))
		for i, a := range kps {
			f, fErr := msSnap.GetAccountStore(a.addr).Frontier()
			if fErr != nil {
				t.Fatalf("step %d: Frontier(%s): %v", step, a.addr, fErr)
			}
			var meta accountMeta
			if f != nil {
				meta.frontierHash = f.Hash
				meta.frontierHeight = f.Height
			}
			cp, cpErr := h.chainCache.GetChainPlasma(a.addr, height)
			if cpErr != nil {
				t.Fatalf("step %d: GetChainPlasma(%s, %d): %v", step, a.addr, height, cpErr)
			}
			meta.chainPlasma = cp
			accts[i] = meta
		}
		return committedSnap{kv: kvs, accounts: accts}
	}
	assertCommittedStateEqual := func(step int, before, after committedSnap) {
		t.Helper()
		if len(before.kv) != len(after.kv) {
			t.Fatalf("step %d: rejected block mutated committed KV count: before=%d after=%d",
				step, len(before.kv), len(after.kv))
		}
		for i := range before.kv {
			if !bytes.Equal(before.kv[i].key, after.kv[i].key) || !bytes.Equal(before.kv[i].val, after.kv[i].val) {
				t.Fatalf("step %d: rejected block mutated committed KV entry %d: key %x->%x",
					step, i, before.kv[i].key, after.kv[i].key)
			}
		}
		for i := range before.accounts {
			if before.accounts[i] != after.accounts[i] {
				t.Fatalf("step %d: rejected block mutated account %d metadata: before=%+v after=%+v",
					step, i, before.accounts[i], after.accounts[i])
			}
		}
	}

	// Snapshot helper computing total ZNN across all accounts + unreceived sends.
	checkTotalValueConserved := func(step int) {
		t.Helper()
		ms, rel := h.mp.GetFrontierMomentumStore()
		defer rel()
		var balSum uint64
		for _, kp := range kps {
			bal, err := ms.GetAccountStore(kp.addr).GetBalance(types.ZnnTokenStandard)
			if err != nil {
				t.Fatalf("step %d: Balance(%s): %v", step, kp.addr, err)
			}
			v, ok := bal.Uint64()
			if !ok {
				t.Fatalf("step %d: balance overflowed uint64: %s", step, bal)
			}
			balSum += v
		}
		var inFlight uint64
		for _, s := range sends {
			if !s.received {
				inFlight += s.amount
			}
		}
		if balSum+inFlight != expectedTotalZnn {
			t.Fatalf("step %d: VALUE CONSERVATION VIOLATED: balances=%d + inFlight=%d != %d",
				step, balSum, inFlight, expectedTotalZnn)
		}
	}

	commitBlock := func(tx *chain.AccountBlockTransaction) {
		t.Helper()
		prev, err := h.mp.Frontier()
		if err != nil || prev == nil {
			t.Fatalf("Frontier: %v", err)
		}
		view := h.nomStore.AcquireView()
		defer view.Release()
		ov := storage.NewFlatOverlay(view, nil, nil)
		ms := chain.NewMomentumStoreOverlay(ov, nil, nil)
		nextH := prev.Height + 1
		if err := ms.GetAccountStore(tx.Block.Address).SetFrontier(tx.Block); err != nil {
			t.Fatalf("SetFrontier: %v", err)
		}
		if err := ms.ApplyAccountBlockCommit(tx.Block, tx.Changes, nextH); err != nil {
			t.Fatalf("ApplyAccountBlockCommit: %v", err)
		}
		changes := ms.MomentumChanges()
		ts += 10
		ver := uint64(1)
		nextF, nextW := uint64(0), uint64(0)
		if postDP {
			ver = 2
			nextF, nextW = 1000, 1000
		}
		m := &nom.Momentum{
			Version:         ver,
			ChainIdentifier: h.params.ChainIdentifier(),
			PreviousHash:    prev.Hash,
			Height:          nextH,
			TimestampUnix:   ts,
			Content:         nom.NewMomentumContent([]*nom.AccountBlock{tx.Block}),
			ChangesHash:     changes.PatchHash(),
			NextFusionPrice: nextF,
			NextWorkPrice:   nextW,
		}
		signMom(m, h.producer)
		if err := h.mp.AddMomentumTransaction(&chain.MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m, AccountBlocks: []*nom.AccountBlock{tx.Block}},
			Changes:  changes,
		}); err != nil {
			t.Fatalf("AddMomentumTransaction: %v", err)
		}
	}

	for step := 0; step < steps; step++ {
		frontier, err := h.mp.Frontier()
		if err != nil {
			t.Fatalf("Frontier: %v", err)
		}
		ms, rel := h.mp.GetFrontierMomentumStore()

		isReceive := len(sends) > 0 && rng.Intn(2) == 0
		var kp testKP
		var targetSend *pendingSend
		if isReceive {
			targetSend = sends[rng.Intn(len(sends))]
			// Pick correct recipient most of the time; sometimes pick an adversarial mismatch.
			kp = kps[rng.Intn(numAccounts)]
			if rng.Intn(4) != 0 {
				for _, cand := range kps {
					if cand.addr == targetSend.to {
						kp = cand
						break
					}
				}
			}
		} else {
			kp = kps[rng.Intn(numAccounts)]
		}

		prevBlk, err := ms.GetAccountStore(kp.addr).Frontier()
		if err != nil {
			rel()
			t.Fatalf("account Frontier: %v", err)
		}
		var prevH uint64
		var prevHash types.Hash
		if prevBlk != nil {
			prevH = prevBlk.Height
			prevHash = prevBlk.Hash
		}
		availBal, err := ms.GetAccountStore(kp.addr).GetBalance(types.ZnnTokenStandard)
		if err != nil {
			rel()
			t.Fatalf("Balance: %v", err)
		}
		availBal64, _ := availBal.Uint64()
		maxFusedCap := pow.FusionPlasmaForQsr(common.FromUint64(fusedQsr), postDP)
		rel()

		// Build a candidate block, randomly injecting mutations (~50% adversarial).
		blk := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      h.params.ChainIdentifier(),
			Height:               prevH + 1,
			PreviousHash:         prevHash,
			MomentumAcknowledged: frontier.Identifier(),
			Address:              kp.addr,
			FusedPlasma:          21_000,
		}
		if isReceive {
			blk.BlockType = nom.BlockTypeUserReceive
			blk.FromBlockHash = targetSend.hash
		} else {
			toKP := kps[rng.Intn(numAccounts)]
			amt := uint64(rng.Intn(250) + 1)
			if availBal64 > 0 && amt > availBal64 {
				amt = availBal64
			}
			blk.BlockType = nom.BlockTypeUserSend
			blk.ToAddress = toKP.addr
			blk.Amount = common.FromUint64(amt)
			blk.TokenStandard = types.ZnnTokenStandard
		}

		// Optionally exercise real mixed Fused+PoW mining (fast 1500 difficulty = 1 PoW plasma + 20,999 fused).
		usePoW := rng.Intn(5) == 0
		if usePoW {
			blk.FusedPlasma = 20_999
			blk.Difficulty = 1 * pow.PoWDifficultyPerPlasma
			nonce, err := pow.MinePoWNonce(context.Background(), blk.Address, blk.PreviousHash, blk.Difficulty)
			if err != nil {
				t.Fatalf("MinePoWNonce: %v", err)
			}
			blk.Nonce = nonce
		}

		// Inject adversarial faults on up to 50% of steps (8 of 16 outcomes) to stress verifier soundness.
		fault := rng.Intn(16)
		switch fault {
		case 0: // Height gap
			blk.Height = prevH + 2
		case 1: // Wrong previous hash
			blk.PreviousHash[0] ^= 0xff
		case 2: // Overspend (on send)
			if !isReceive {
				blk.Amount = common.FromUint64(availBal64 + 500)
			}
		case 3: // Over fused plasma cap
			blk.FusedPlasma = maxFusedCap + 10_000
			blk.Difficulty = 0
		case 4: // Insufficient / invalid PoW nonce
			blk.FusedPlasma = 0
			blk.Difficulty = 21_000 * pow.PoWDifficultyPerPlasma
			blk.Nonce = nom.Nonce{}
			if pow.CheckPoWNonce(blk) {
				blk.Nonce.Data[0] ^= 0x01
			}
		case 5: // Stale or non-canonical MA
			if postDP {
				blk.MomentumAcknowledged = mGenesis.Identifier()
			} else {
				blk.MomentumAcknowledged = types.HashHeight{Hash: types.Hash{0xde, 0xad}, Height: frontier.Height}
			}
		case 6: // Missing FromBlockHash target (on receive)
			if isReceive {
				blk.FromBlockHash = types.Hash{0xba, 0xad, byte(step)}
			}
		case 7: // Under-plasma (TotalPlasma < BasePlasma)
			blk.FusedPlasma = 1_000
			blk.Difficulty = 0
			blk.Nonce = nom.Nonce{}
		}

		signAB(blk, kp)

		preSnap := captureCommittedState(step, frontier.Height)
		vctx := verifier.NewPoolContext(h.mp, h.ap, h.params)
		tx, err := sup.ApplyBlock(vctx, blk, DefaultApplyOptions())
		if err != nil {
			rejectedCount++
			postSnap := captureCommittedState(step, frontier.Height)
			assertCommittedStateEqual(step, preSnap, postSnap)
			checkTotalValueConserved(step)
			continue
		}

		// Block ACCEPTED: assert EVERY consensus invariant holds!
		// 1. Strict height and previous-hash contiguity.
		if tx.Block.Height != prevH+1 {
			t.Fatalf("step %d: accepted non-contiguous height %d (prev %d)", step, tx.Block.Height, prevH)
		}
		if tx.Block.PreviousHash != prevHash {
			t.Fatalf("step %d: accepted mismatched PreviousHash", step)
		}
		// 2. Plasma within fused cap and meeting base plasma.
		if tx.Block.FusedPlasma > maxFusedCap {
			t.Fatalf("step %d: accepted FusedPlasma %d > max fused cap %d", step, tx.Block.FusedPlasma, maxFusedCap)
		}
		if tx.Block.TotalPlasma < tx.Block.BasePlasma {
			t.Fatalf("step %d: accepted TotalPlasma %d < BasePlasma %d", step, tx.Block.TotalPlasma, tx.Block.BasePlasma)
		}
		// 3. PoW target met when Difficulty > 0.
		if tx.Block.Difficulty > 0 && !pow.CheckPoWNonce(tx.Block) {
			t.Fatalf("step %d: accepted block with invalid PoW nonce (diff=%d)", step, tx.Block.Difficulty)
		}
		// 4. Canonical MA holds in every era; post-DP additionally requires MA.Height >= sporkEnfHeight.
		msChk, relChk := h.mp.GetFrontierMomentumStore()
		canon, mErr := msChk.IsCanonical(tx.Block.MomentumAcknowledged)
		relChk()
		if mErr != nil || !canon {
			t.Fatalf("step %d: accepted non-canonical MA %v (err=%v)", step, tx.Block.MomentumAcknowledged, mErr)
		}
		if postDP && tx.Block.MomentumAcknowledged.Height < sporkEnfHeight {
			t.Fatalf("step %d: accepted stale MA height %d < spork enforcement %d",
				step, tx.Block.MomentumAcknowledged.Height, sporkEnfHeight)
		}
		// 5. Send/Receive soundness invariants.
		if isReceive {
			if targetSend.received {
				t.Fatalf("step %d: verifier accepted DOUBLE RECEIVE of send %s", step, targetSend.hash)
			}
			if tx.Block.Address != targetSend.to {
				t.Fatalf("step %d: verifier accepted receiver mismatch: got %s want %s",
					step, tx.Block.Address, targetSend.to)
			}
			if tx.Block.FromBlockHash != targetSend.hash {
				t.Fatalf("step %d: verifier accepted unknown send hash %s", step, tx.Block.FromBlockHash)
			}
			targetSend.received = true
			acceptedRecvs++
		} else {
			amt64, _ := tx.Block.Amount.Uint64()
			if amt64 > availBal64 {
				t.Fatalf("step %d: verifier accepted OVERSPEND %d > %d", step, amt64, availBal64)
			}
			sends = append(sends, &pendingSend{
				hash:   tx.Block.Hash,
				to:     tx.Block.ToAddress,
				amount: amt64,
			})
			acceptedSends++
		}

		commitBlock(tx)
		checkTotalValueConserved(step)
	}

	if acceptedSends < 15 || acceptedRecvs < 5 || rejectedCount < 20 {
		t.Fatalf("insufficient property coverage: acceptedSends=%d acceptedRecvs=%d rejected=%d",
			acceptedSends, acceptedRecvs, rejectedCount)
	}
}
