package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/p2p/libp2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/accelerator"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/htlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/liquidity"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/ptlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/sentinel"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/swap"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
)

func runPhase4(c *MixedCluster, seed int64, abiFuzzRounds int) error {
	const phase = "Phase4-PR-Regressions-ABIFuzz-RPCFuzz"
	fmt.Printf("\n=== %s (seed=%d, abi_rounds=%d) ===\n", phase, seed, abiFuzzRounds)
	ref := c.Ref1()
	v1 := c.V1_1()
	rng := rand.New(rand.NewSource(seed))

	a := c.Users[7]
	b := c.Users[8]
	unseen := c.Users[17]

	// Seed confirmed frontier for `a` and `b`
	seedSend, _, err := a.SendAndConfirmBoth(ref, v1, b.Address, ZNN(), Coins(2), nil, confirmTimeout)
	if err != nil {
		return err
	}
	seedRecv, err := b.Receive(v1, seedSend.Hash, nil)
	if err != nil {
		return err
	}
	if _, err := ref.WaitConfirmed(seedRecv.Hash, confirmTimeout); err != nil {
		return err
	}

	checkRefused := func(res DiffPublishResult, label string) error {
		if res.Diverged() {
			c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Differential accept/reject divergence on %s", label),
				fmt.Sprintf("ref=%v vs v1=%v", res.RefErr, res.V1Err))
			return fmt.Errorf("%s: divergence on %s", phase, label)
		}
		if !res.BothRejected() {
			c.RecordFinding("HIGH", phase, fmt.Sprintf("Adversarial block accepted by BOTH nodes: %s", label), "expected refusal")
			return fmt.Errorf("%s: expected refusal on %s", phase, label)
		}
		return nil
	}

	// --- 4A. Verifier Account Block Adversarial Matrix ---
	sendForB, _, err := a.SendAndConfirmBoth(v1, ref, b.Address, ZNN(), Coins(1), nil, confirmTimeout)
	if err != nil {
		return err
	}
	frontierA, err := ref.FrontierAccountBlock(a.Address)
	if err != nil || frontierA == nil {
		return fmt.Errorf("%s: missing frontier for user-7: %v", phase, err)
	}
	aPrevAck := uint64(2)
	if ma, ok := frontierA["momentumAcknowledged"].(map[string]any); ok {
		if h, ok := ma["height"].(float64); ok && h >= 2 {
			aPrevAck = uint64(h)
		}
	}
	olderM, err := ref.MomentumAt(aPrevAck - 1)
	if err != nil {
		return err
	}
	olderMHash, _ := types.ParseHash(olderM.Hash)

	// B-10 negative amount (via JSON since Uint256 is unsigned)
	negTemplate, err := a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	negWireMap := make(map[string]any)
	negBytes, _ := json.Marshal(negTemplate)
	_ = json.Unmarshal(negBytes, &negWireMap)
	negWireMap["amount"] = "-100000000"
	negWire, _ := json.Marshal(negWireMap)
	resNeg, err := PublishDifferentialJSON(ref, v1, negWire)
	if err != nil {
		return err
	}
	if err := checkRefused(resNeg, "B-10 negative amount"); err != nil {
		return err
	}

	type vCase struct {
		label string
		blk   *nom.AccountBlock
	}
	var cases []vCase
	addCase := func(label string, build func() (*nom.AccountBlock, error)) error {
		blk, err := build()
		if err != nil {
			return err
		}
		cases = append(cases, vCase{label, blk})
		return nil
	}

	var hash55, hash99, hash77, hash12, hash33 types.Hash
	for i := range hash55 {
		hash55[i], hash99[i], hash77[i], hash12[i], hash33[i] = 0x55, 0x99, 0x77, 0x12, 0x33
	}
	unknownZTS, _ := types.BytesToZTS([]byte{0xDE, 0xAD, 0xBE, 0xEF, 1, 2, 3, 4, 5, 6})

	if err := addCase("B-10 zero ZTS", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, types.ZeroTokenStandard, Coins(1), nil, types.ZeroHash, nil)
	}); err != nil {
		return err
	}
	if err := addCase("B-10 non-zero FromBlockHash on send", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, hash55, nil)
	}); err != nil {
		return err
	}
	if err := addCase("B-11 MA gap (older than previous)", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
			BeforeHash: func(blk *nom.AccountBlock) {
				blk.MomentumAcknowledged = types.HashHeight{Hash: olderMHash, Height: olderM.Height}
			},
		})
	}); err != nil {
		return err
	}
	if err := addCase("B-5a double receive", func() (*nom.AccountBlock, error) {
		return b.BuildBlock(ref, nom.BlockTypeUserReceive, types.ZeroAddress, types.ZeroTokenStandard, common.ZeroUint256(), nil, seedSend.Hash, nil)
	}); err != nil {
		return err
	}
	if err := addCase("B-5b receive unknown send", func() (*nom.AccountBlock, error) {
		return b.BuildBlock(ref, nom.BlockTypeUserReceive, types.ZeroAddress, types.ZeroTokenStandard, common.ZeroUint256(), nil, hash99, nil)
	}); err != nil {
		return err
	}
	if err := addCase("B-4/PR#182 receive by wrong recipient", func() (*nom.AccountBlock, error) {
		return c.Users[9].BuildBlock(ref, nom.BlockTypeUserReceive, types.ZeroAddress, types.ZeroTokenStandard, common.ZeroUint256(), nil, sendForB.Hash, nil)
	}); err != nil {
		return err
	}
	if err := addCase("B-5c wrong PreviousHash", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
			BeforeHash: func(blk *nom.AccountBlock) { blk.PreviousHash = hash77 },
		})
	}); err != nil {
		return err
	}
	if err := addCase("B-5d wrong Height", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
			BeforeHash: func(blk *nom.AccountBlock) { blk.Height += 5 },
		})
	}); err != nil {
		return err
	}
	if err := addCase("PR#248 unseen account Height>1", func() (*nom.AccountBlock, error) {
		return unseen.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
			BeforeHash: func(blk *nom.AccountBlock) {
				blk.Height = 2
				blk.PreviousHash = hash12
			},
		})
	}); err != nil {
		return err
	}
	if err := addCase("B-5e bad signature", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
			AfterSign: func(blk *nom.AccountBlock) {
				if len(blk.Signature) > 0 {
					blk.Signature[0] ^= 0xFF
				}
			},
		})
	}); err != nil {
		return err
	}
	for _, badLen := range []int{0, 1, 31, 33, 64} {
		bl := badLen
		if err := addCase(fmt.Sprintf("bad AccountBlock pubkey len %d", bl), func() (*nom.AccountBlock, error) {
			return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
				AfterSign: func(blk *nom.AccountBlock) {
					pk := make([]byte, bl)
					for i := range pk {
						pk[i] = 0xAB
					}
					blk.PublicKey = pk
				},
			})
		}); err != nil {
			return err
		}
	}
	if err := addCase("B-5f wrong ChainIdentifier", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
			BeforeHash: func(blk *nom.AccountBlock) { blk.ChainIdentifier = 1 },
		})
	}); err != nil {
		return err
	}
	if err := addCase("B-5g amount above balance", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(999_999_999), nil, types.ZeroHash, nil)
	}); err != nil {
		return err
	}
	if err := addCase("B-5h unknown ZTS", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, unknownZTS, Coins(1), nil, types.ZeroHash, nil)
	}); err != nil {
		return err
	}
	if err := addCase("B-5i hash mismatch", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
			AfterSign: func(blk *nom.AccountBlock) { blk.Hash = hash33 },
		})
	}); err != nil {
		return err
	}
	for _, bv := range []uint64{0, 2} {
		badVer := bv
		if err := addCase(fmt.Sprintf("B-5j bad version %d", badVer), func() (*nom.AccountBlock, error) {
			return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
				BeforeHash: func(blk *nom.AccountBlock) { blk.Version = badVer },
			})
		}); err != nil {
			return err
		}
	}
	for _, ct := range []uint64{nom.BlockTypeContractSend, nom.BlockTypeContractReceive} {
		ctype := ct
		if err := addCase(fmt.Sprintf("B-5k forged contract blockType %d", ctype), func() (*nom.AccountBlock, error) {
			return a.BuildBlock(ref, ctype, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, nil)
		}); err != nil {
			return err
		}
	}
	if err := addCase("B-5n/PR#327 embedded Address refused", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
			BeforeHash: func(blk *nom.AccountBlock) { blk.Address = types.PlasmaContract },
		})
	}); err != nil {
		return err
	}
	childH := uint64(1)
	if hf, ok := frontierA["height"].(float64); ok {
		childH = uint64(hf) + 1
	}
	childPrev, _ := types.ParseHash(frontierA["hash"].(string))
	if err := addCase("B-14 DescendantBlocks on user send", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
			BeforeHash: func(blk *nom.AccountBlock) {
				child := blk.Copy()
				child.Height = childH
				child.PreviousHash = childPrev
				child.Hash = child.ComputeHash()
				blk.Height = childH + 1
				blk.PreviousHash = child.Hash
				blk.DescendantBlocks = []*nom.AccountBlock{child}
			},
		})
	}); err != nil {
		return err
	}
	if err := addCase("B-2e difficulty without valid PoW nonce", func() (*nom.AccountBlock, error) {
		return c.Users[18].BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{
			SkipPoW: true,
			BeforeHash: func(blk *nom.AccountBlock) {
				blk.Difficulty = 100_000_000
				blk.Nonce = nom.Nonce{}
			},
		})
	}); err != nil {
		return err
	}
	overData := make([]byte, 16_385)
	for i := range overData {
		overData[i] = 0x42
	}
	if err := addCase("B-3b data over MaxDataSize", func() (*nom.AccountBlock, error) {
		return a.BuildBlock(ref, nom.BlockTypeUserSend, b.Address, ZNN(), Coins(1), overData, types.ZeroHash, &BlockMutator{SkipPoW: true})
	}); err != nil {
		return err
	}

	for _, vc := range cases {
		res, err := PublishDifferential(ref, v1, vc.blk)
		if err != nil {
			return err
		}
		if err := checkRefused(res, vc.label); err != nil {
			return err
		}
	}
	fmt.Printf("  [OK] %d/%d Verifier account-block adversarial rules matched 100%%.\n", len(cases)+1, len(cases)+1)

	// --- 4B. Deterministic ABI & Re-pack Mutation Fuzzer (ALL 12 contracts × 10 mutation classes!) ---
	type seedPayload struct {
		target types.Address
		tok    types.ZenonTokenStandard
		amt    common.Uint256
		data   []byte
	}
	mustP := func(b []byte, err error) []byte {
		if err != nil {
			panic(err)
		}
		return b
	}
	seeds := []seedPayload{
		{types.PlasmaContract, QSR(), Coins(10), mustP(plasma.ABI().PackMethod("Fuse", b.Address))},
		{types.TokenContract, ZNN(), Coins(1), mustP(token.ABI().PackMethod("IssueToken", "Mut", "MUT", "mut.dev", Coins(10), Coins(100), uint8(8), true, true, true))},
		{types.PillarContract, ZNN(), common.ZeroUint256(), mustP(pillar.ABI().PackMethod("Delegate", c.Nodes[0].PillarName))},
		{types.StakeContract, ZNN(), Coins(1), mustP(stake.ABI().PackMethod("Stake", int64(30*86400)))},
		{types.HtlcContract, ZNN(), Coins(1), mustP(htlc.ABI().PackMethod("Create", b.Address, int64(2_000_000_000), uint8(0), uint8(32), make([]byte, 32)))},
		{types.PtlcContract, ZNN(), Coins(1), mustP(ptlc.ABI().PackMethod("Create", int64(2_000_000_000), ptlc.PointTypeEd25519, []byte(b.KeyPair.Public), b.Address))},
		{types.SentinelContract, ZNN(), common.ZeroUint256(), mustP(sentinel.ABI().PackMethod("Register"))},
		{types.AcceleratorContract, ZNN(), Coins(10), mustP(accelerator.ABI().PackMethod("Donate"))},
		{types.SporkContract, ZNN(), common.ZeroUint256(), mustP(spork.ABI().PackMethod("CreateSpork", "x", "y"))},
		{types.SwapContract, ZNN(), common.ZeroUint256(), mustP(swap.ABI().PackMethod("RetrieveAssets", "a", "b"))},
		{types.BridgeContract, ZNN(), common.ZeroUint256(), mustP(bridge.ABI().PackMethod("NominateGuardians", []types.Address{b.Address, a.Address}))},
		{types.LiquidityContract, ZNN(), common.ZeroUint256(), mustP(liquidity.ABI().PackMethod("SetTokenTuple", []string{ZNN().String()}, []uint32{5000}, []uint32{5000}, []common.Uint256{Coins(1)}))},
	}

	abiRejected, abiAccepted := 0, 0
	fuzzAcct := c.Users[10]
	for round := 0; round < abiFuzzRounds; round++ {
		sp := seeds[round%len(seeds)]
		mut := append([]byte(nil), sp.data...)
		switch round % 10 {
		case 0: // PR #339 non-canonical upper padding byte
			if len(mut) >= 36 {
				mut[4] ^= 0x80
			}
		case 1: // random truncation
			if len(mut) > 0 {
				mut = mut[:rng.Intn(len(mut))]
			}
		case 2: // trailing garbage (1..65 bytes)
			extra := 1 + rng.Intn(65)
			for i := 0; i < extra; i++ {
				mut = append(mut, byte(rng.Intn(256)))
			}
		case 3: // bit flips preserving 4-byte selector
			if len(mut) > 4 {
				flips := 1 + rng.Intn(4)
				for i := 0; i < flips; i++ {
					pos := 4 + rng.Intn(len(mut)-4)
					mut[pos] ^= 1 << uint(rng.Intn(8))
				}
			}
		case 4: // PR #205/#273 huge dynamic offset/length bomb 0x7fff...
			if len(mut) >= 36 {
				words := (len(mut) - 4) / 32
				if words < 1 {
					words = 1
				}
				ws := 4 + rng.Intn(words)*32
				if ws+32 <= len(mut) {
					for i := ws; i < ws+32; i++ {
						mut[i] = 0xFF
					}
					mut[ws] = 0x7F
				}
			}
		case 5: // random unknown selector + random body
			mut = make([]byte, rng.Intn(129))
			for i := range mut {
				mut[i] = byte(rng.Intn(256))
			}
		case 6: // empty calldata
			mut = nil
		case 7: // 1..3 bytes (< 4-byte selector)
			mut = make([]byte, 1+rng.Intn(3))
			for i := range mut {
				mut[i] = byte(rng.Intn(256))
			}
		case 8: // corrupted UTF-8 in dynamic tail
			if len(mut) > 68 {
				mut[68+rng.Intn(len(mut)-68)] = 0xFE
			} else {
				mut = append(mut, 0xFF, 0xFE, 0xFD, 0x80)
			}
		default: // Issue #269 aliased dynamic slice offset bomb (all element offsets -> 0)
			if len(mut) >= 68 {
				for i := 36; i < len(mut) && i < 100; i++ {
					mut[i] = 0x00
				}
				if len(mut) >= 68 {
					mut[67] = 0x20
				}
			}
		}

		blk, err := fuzzAcct.BuildBlock(ref, nom.BlockTypeUserSend, sp.target, sp.tok, sp.amt, mut, types.ZeroHash, nil)
		if err != nil {
			return err
		}
		res, err := PublishDifferential(ref, v1, blk)
		if err != nil {
			return err
		}
		if res.Diverged() {
			c.RecordFinding("CRITICAL", phase, fmt.Sprintf("ABI FUZZ DIVERGENCE at round %d (target=%s)", round, sp.target),
				fmt.Sprintf("data_hex=%s ref=%v vs v1=%v", hex.EncodeToString(mut), res.RefErr, res.V1Err))
			return fmt.Errorf("%s: ABI fuzz divergence at round %d", phase, round)
		}
		if res.BothRejected() {
			abiRejected++
		} else {
			abiAccepted++
			if _, err := ref.WaitConfirmed(blk.Hash, 45*time.Second); err != nil {
				return err
			}
			if _, err := v1.WaitConfirmed(blk.Hash, 45*time.Second); err != nil {
				return err
			}
		}
	}
	fmt.Printf("  [OK] %d/%d ABI mutation fuzz rounds matched 100%% (both_rejected=%d, both_accepted=%d).\n",
		abiFuzzRounds, abiFuzzRounds, abiRejected, abiAccepted)

	// --- 4C. Exhaustive All-RPC Differential Fuzzer & JSON-RPC Boundary/Batch Attacks ---
	// PR #190: null in descendantBlocks
	nullDesc, _ := json.Marshal(map[string]any{
		"version": 1, "chainIdentifier": ChainID, "blockType": 2,
		"hash": types.ZeroHash.String(), "previousHash": types.ZeroHash.String(), "height": 1,
		"momentumAcknowledged": map[string]any{"hash": types.ZeroHash.String(), "height": 1},
		"address":              a.Address.String(), "toAddress": b.Address.String(), "amount": "1",
		"tokenStandard": ZNN().String(), "fromBlockHash": types.ZeroHash.String(),
		"descendantBlocks": []any{nil}, "data": "", "fusedPlasma": 0, "difficulty": 0,
		"nonce": "0000000000000000", "publicKey": "", "signature": "",
	})
	resNull, err := PublishDifferentialJSON(ref, v1, nullDesc)
	if err != nil {
		return err
	}
	if err := checkRefused(resNull, "PR#190 null in descendantBlocks"); err != nil {
		return err
	}

	// PR #251: 1000-digit amount string
	hugeAmt, _ := json.Marshal(map[string]any{
		"version": 1, "chainIdentifier": ChainID, "blockType": 2,
		"hash": types.ZeroHash.String(), "previousHash": types.ZeroHash.String(), "height": 1,
		"momentumAcknowledged": map[string]any{"hash": types.ZeroHash.String(), "height": 1},
		"address":              a.Address.String(), "toAddress": b.Address.String(), "amount": strings.Repeat("9", 1000),
		"tokenStandard": ZNN().String(), "fromBlockHash": types.ZeroHash.String(),
		"descendantBlocks": []any{}, "data": "", "fusedPlasma": 0, "difficulty": 0,
		"nonce": "0000000000000000", "publicKey": "", "signature": "",
	})
	resHuge, err := PublishDifferentialJSON(ref, v1, hugeAmt)
	if err != nil {
		return err
	}
	if err := checkRefused(resHuge, "PR#251 oversized amount string"); err != nil {
		return err
	}

	// Brute-force EVERY read/query RPC method (valid + boundary + extreme paging + invalid args)!
	rpcProbes := []struct {
		method string
		params any
	}{
		{"ledger.getFrontierMomentum", []any{}},
		{"ledger.getMomentumBeforeTime", []any{time.Now().Unix()}},
		{"ledger.getMomentumByHash", []any{c.GenesisHash.String()}},
		{"ledger.getMomentumByHash", []any{types.ZeroHash.String()}},
		{"ledger.getMomentumsByHeight", []any{uint64(1), uint64(5)}},
		{"ledger.getMomentumsByHeight", []any{uint64(math.MaxUint64), uint64(10)}},
		{"ledger.getMomentumsByHeight", []any{uint64(1), uint64(10_000)}},
		{"ledger.getMomentumsByPage", []any{uint32(0), uint32(10)}},
		{"ledger.getMomentumsByPage", []any{uint32(math.MaxUint32), uint32(50)}},
		{"ledger.getDetailedMomentumsByHeight", []any{uint64(1), uint64(2)}},
		{"ledger.getAccountInfoByAddress", []any{a.Address.String()}},
		{"ledger.getAccountInfoByAddress", []any{unseen.Address.String()}},
		{"ledger.getFrontierAccountBlock", []any{a.Address.String()}},
		{"ledger.getAccountBlockByHash", []any{seedSend.Hash.String()}},
		{"ledger.getAccountBlockByHash", []any{types.ZeroHash.String()}},
		{"ledger.getAccountBlocksByHeight", []any{a.Address.String(), uint64(1), uint64(10)}},
		{"ledger.getAccountBlocksByPage", []any{a.Address.String(), uint32(0), uint32(10)}},
		{"ledger.getAccountBlocksByPage", []any{a.Address.String(), uint32(math.MaxUint32), uint32(50)}},
		{"ledger.getUnconfirmedBlocksByAddress", []any{a.Address.String(), uint32(0), uint32(10)}},
		{"ledger.getUnconfirmedBlocksByAddress", []any{a.Address.String(), uint32(math.MaxUint32), uint32(50)}},
		{"ledger.getUnreceivedBlocksByAddress", []any{b.Address.String(), uint32(0), uint32(10)}},
		{"embedded.plasma.get", []any{a.Address.String()}},
		{"embedded.plasma.getEntriesByAddress", []any{a.Address.String(), uint32(0), uint32(50)}},
		{"embedded.pillar.getAll", []any{uint32(0), uint32(100)}},
		{"embedded.pillar.getAll", []any{uint32(math.MaxUint32), uint32(100)}},
		{"embedded.pillar.getByOwner", []any{c.Nodes[0].OwnerAccount.Address.String()}},
		{"embedded.pillar.getByName", []any{c.Nodes[0].PillarName}},
		{"embedded.pillar.getByName", []any{strings.Repeat("X", 10_000)}},
		{"embedded.pillar.checkNameAvailability", []any{c.Nodes[0].PillarName}},
		{"embedded.pillar.getDelegatedPillar", []any{a.Address.String()}},
		{"embedded.pillar.getDepositedQsr", []any{a.Address.String()}},
		{"embedded.pillar.getUncollectedReward", []any{c.Nodes[0].OwnerAccount.Address.String()}},
		{"embedded.pillar.getFrontierRewardByPage", []any{c.Nodes[0].OwnerAccount.Address.String(), uint32(0), uint32(10)}},
		{"embedded.pillar.getQsrRegistrationCost", []any{}},
		{"embedded.token.getAll", []any{uint32(0), uint32(100)}},
		{"embedded.token.getByOwner", []any{types.TokenContract.String(), uint32(0), uint32(50)}},
		{"embedded.token.getByZts", []any{ZNN().String()}},
		{"embedded.sentinel.getAllActive", []any{uint32(0), uint32(100)}},
		{"embedded.sentinel.getByOwner", []any{c.Users[6].Address.String()}},
		{"embedded.sentinel.getDepositedQsr", []any{c.Users[6].Address.String()}},
		{"embedded.sentinel.getUncollectedReward", []any{c.Users[6].Address.String()}},
		{"embedded.sentinel.getFrontierRewardByPage", []any{c.Users[6].Address.String(), uint32(0), uint32(10)}},
		{"embedded.stake.getEntriesByAddress", []any{c.Users[4].Address.String(), uint32(0), uint32(50)}},
		{"embedded.stake.getUncollectedReward", []any{c.Users[4].Address.String()}},
		{"embedded.stake.getFrontierRewardByPage", []any{c.Users[4].Address.String(), uint32(0), uint32(10)}},
		{"embedded.spork.getAll", []any{uint32(0), uint32(100)}},
		{"embedded.swap.getAssets", []any{}},
		{"embedded.swap.getAssetsByKeyIdHash", []any{c.SwapEntries[0].KeyIDHash.String()}},
		{"embedded.swap.getLegacyPillars", []any{}},
		{"embedded.accelerator.getAll", []any{uint32(0), uint32(100)}},
		{"embedded.accelerator.getProjectById", []any{types.ZeroHash.String()}},
		{"embedded.accelerator.getPhaseById", []any{types.ZeroHash.String()}},
		{"embedded.accelerator.getVoteBreakdown", []any{types.ZeroHash.String()}},
		{"embedded.accelerator.getPillarVotes", []any{c.Nodes[0].PillarName, []string{types.ZeroHash.String()}}},
		{"embedded.htlc.getById", []any{types.ZeroHash.String()}},
		{"embedded.htlc.getProxyUnlockStatus", []any{c.Users[3].Address.String()}},
		{"embedded.ptlc.getById", []any{types.ZeroHash.String()}},
		{"embedded.bridge.getBridgeInfo", []any{}},
		{"embedded.bridge.getSecurityInfo", []any{}},
		{"embedded.bridge.getTimeChallengesInfo", []any{}},
		{"embedded.bridge.getAllNetworks", []any{uint32(0), uint32(50)}},
		{"embedded.bridge.getAllWrapTokenRequests", []any{uint32(0), uint32(50)}},
		{"embedded.bridge.getAllUnwrapTokenRequests", []any{uint32(0), uint32(50)}},
		{"embedded.liquidity.getLiquidityInfo", []any{}},
		{"embedded.liquidity.getSecurityInfo", []any{}},
		{"embedded.liquidity.getTimeChallengesInfo", []any{}},
		{"embedded.liquidity.getLiquidityStakeEntriesByAddress", []any{a.Address.String(), uint32(0), uint32(50)}},
		{"embedded.liquidity.getUncollectedReward", []any{a.Address.String()}},
		{"embedded.liquidity.getFrontierRewardByPage", []any{a.Address.String(), uint32(0), uint32(10)}},
		{"stats.processInfo", []any{}},
		{"stats.networkInfo", []any{}},
		{"stats.syncInfo", []any{}},
	}
	rpcParityDiffs := 0
	for _, p := range rpcProbes {
		_, gRPCErr, gErr := ref.CallRaw(p.method, p.params)
		_, vRPCErr, vErr := v1.CallRaw(p.method, p.params)
		if gErr != nil || vErr != nil {
			c.RecordFinding("HIGH", phase, fmt.Sprintf("RPC transport failure on %s", p.method),
				fmt.Sprintf("ref=%v v1=%v", gErr, vErr))
			continue
		}
		if (gRPCErr == nil) != (vRPCErr == nil) {
			rpcParityDiffs++
			c.RecordFinding("MEDIUM", phase, fmt.Sprintf("RPC error/ok parity diff on %s", p.method),
				fmt.Sprintf("params=%v refErr=%v v1Err=%v", p.params, gRPCErr, vRPCErr))
		}
	}

	// PR #89: Huge 500-call JSON-RPC batch attack!
	hugeBatch := make([]map[string]any, 500)
	for i := range hugeBatch {
		hugeBatch[i] = map[string]any{"jsonrpc": "2.0", "id": i, "method": "ledger.getFrontierMomentum", "params": []any{}}
	}
	batchBody, _ := json.Marshal(hugeBatch)
	gSt, _, err := ref.PostRawBody(string(batchBody))
	if err != nil {
		return err
	}
	vSt, _, err := v1.PostRawBody(string(batchBody))
	if err != nil {
		return err
	}
	fmt.Printf("  [OK] %d RPC boundary/method probes complete (err-class diffs=%d; 500-call batch HTTP ref=%d, v1=%d).\n",
		len(rpcProbes), rpcParityDiffs, gSt, vSt)

	// --- 4D. PR #351/#355/#357 Probe: accountPool Lookup-Miss RSS Amplification ---
	// Warm the 50-way concurrent HTTP/RPC handler pool, Go GOGC heap target, and
	// any OS-compressed pages using a small fixed pool of unseen addresses before
	// sampling the baseline RSS. Using only 50 unique addresses during warmup
	// prevents cold-RSS false positives while preserving full sensitivity to both
	// unbounded and bounded lookup-miss cache leaks across the 2,000 fresh
	// distinct addresses in the measured pass.
	v1Idx := c.V1_1Idx()
	probeCfg := defaultAccountPoolRSSProbeConfig()
	probeRes := runAccountPoolLookupMissProbe(rng, probeCfg, func(ad types.Address) {
		_, _ = v1.AccountInfo(ad)
		_, _ = v1.UnconfirmedBlocks(ad)
		_, _ = v1.PlasmaInfo(ad)
	}, func() uint64 {
		return c.NodeRSSKiB(v1Idx)
	})
	evaluateAccountPoolLookupMissProbe(c, phase, c.Nodes[v1Idx].Name, probeCfg, probeRes)

	if _, err := c.AssertNoChainSplit(phase, allSix, nil); err != nil {
		return err
	}
	return c.AssertEmbeddedStateParity(phase)
}

const (
	accountPoolProbeWarmupPoolSize = 50
	accountPoolProbeWarmupCalls    = 2_000
	accountPoolProbeMeasureAddrs   = 2_000
	accountPoolProbeConcurrency    = 50
	accountPoolProbeMaxDeltaMB     = 30.0
)

type accountPoolRSSProbeConfig struct {
	WarmupPoolSize int
	WarmupCalls    int
	MeasureAddrs   int
	Concurrency    int
	MaxDeltaMB     float64
}

func defaultAccountPoolRSSProbeConfig() accountPoolRSSProbeConfig {
	return accountPoolRSSProbeConfig{
		WarmupPoolSize: accountPoolProbeWarmupPoolSize,
		WarmupCalls:    accountPoolProbeWarmupCalls,
		MeasureAddrs:   accountPoolProbeMeasureAddrs,
		Concurrency:    accountPoolProbeConcurrency,
		MaxDeltaMB:     accountPoolProbeMaxDeltaMB,
	}
}

type accountPoolRSSProbeResult struct {
	ColdRSSKiB      uint64
	WarmRSSKiB      uint64
	AfterRSSKiB     uint64
	MeasuredDeltaMB float64
}

func randomUniqueUserAddresses(rng *rand.Rand, n int, seen map[types.Address]struct{}) []types.Address {
	if n <= 0 {
		return nil
	}
	if seen == nil {
		seen = make(map[types.Address]struct{}, n)
	}
	out := make([]types.Address, 0, n)
	for len(out) < n {
		var raw [20]byte
		raw[0] = types.UserAddrByte
		for j := 1; j < len(raw); j++ {
			raw[j] = byte(rng.Intn(256))
		}
		addr := types.Address(raw)
		if addr == types.ZeroAddress || types.IsEmbeddedAddress(addr) {
			continue
		}
		if _, dup := seen[addr]; dup {
			continue
		}
		seen[addr] = struct{}{}
		out = append(out, addr)
	}
	return out
}

func runAddressProbeBatch(addrs []types.Address, concurrency int, probeAddr func(types.Address)) {
	if len(addrs) == 0 || probeAddr == nil {
		return
	}
	if concurrency <= 0 {
		concurrency = 1
	}
	for start := 0; start < len(addrs); start += concurrency {
		end := start + concurrency
		if end > len(addrs) {
			end = len(addrs)
		}
		var wg sync.WaitGroup
		for _, addr := range addrs[start:end] {
			wg.Add(1)
			go func(ad types.Address) {
				defer wg.Done()
				probeAddr(ad)
			}(addr)
		}
		wg.Wait()
	}
}

func runAccountPoolLookupMissProbe(
	rng *rand.Rand,
	cfg accountPoolRSSProbeConfig,
	probeAddr func(types.Address),
	sampleRSS func() uint64,
) accountPoolRSSProbeResult {
	seen := make(map[types.Address]struct{}, cfg.WarmupPoolSize+cfg.MeasureAddrs)
	warmupPool := randomUniqueUserAddresses(rng, cfg.WarmupPoolSize, seen)
	measureAddrs := randomUniqueUserAddresses(rng, cfg.MeasureAddrs, seen)

	coldRSS := sampleRSS()
	if cfg.WarmupCalls > 0 && len(warmupPool) > 0 {
		warmupSeq := make([]types.Address, cfg.WarmupCalls)
		for i := range warmupSeq {
			warmupSeq[i] = warmupPool[i%len(warmupPool)]
		}
		runAddressProbeBatch(warmupSeq, cfg.Concurrency, probeAddr)
	}
	warmRSS := sampleRSS()
	runAddressProbeBatch(measureAddrs, cfg.Concurrency, probeAddr)
	afterRSS := sampleRSS()

	deltaMB := 0.0
	if afterRSS > warmRSS {
		deltaMB = float64(afterRSS-warmRSS) / 1024.0
	}
	return accountPoolRSSProbeResult{
		ColdRSSKiB:      coldRSS,
		WarmRSSKiB:      warmRSS,
		AfterRSSKiB:     afterRSS,
		MeasuredDeltaMB: deltaMB,
	}
}

func evaluateAccountPoolLookupMissProbe(
	c *MixedCluster,
	phase, nodeName string,
	cfg accountPoolRSSProbeConfig,
	res accountPoolRSSProbeResult,
) {
	fmt.Printf("  [PROBE] PR #351/#355/#357 accountPool lookup-miss probe (%d warmup calls over %d addrs + %d measured unseen addrs × 3 RPCs): %s RSS cold=%.1f -> warm=%.1f -> after=%.1f MiB (measured delta +%.1f MiB).\n",
		cfg.WarmupCalls, cfg.WarmupPoolSize, cfg.MeasureAddrs,
		nodeName,
		float64(res.ColdRSSKiB)/1024.0,
		float64(res.WarmRSSKiB)/1024.0,
		float64(res.AfterRSSKiB)/1024.0,
		res.MeasuredDeltaMB)
	if res.MeasuredDeltaMB > cfg.MaxDeltaMB {
		c.RecordFinding("HIGH", phase, "PR #351/#355/#357 accountPool lookup-miss memory amplification on go-zenon-v1",
			fmt.Sprintf("%d post-warmup unseen-address read misses increased %s RSS by +%.1f MiB (cold=%.1f -> warm=%.1f -> after=%.1f MiB)",
				cfg.MeasureAddrs, nodeName, res.MeasuredDeltaMB,
				float64(res.ColdRSSKiB)/1024.0,
				float64(res.WarmRSSKiB)/1024.0,
				float64(res.AfterRSSKiB)/1024.0))
	} else {
		fmt.Printf("  [OK] PR #351/#355/#357 accountPool RSS delta remained bounded (+%.1f MiB <= %.1f MiB).\n",
			res.MeasuredDeltaMB, cfg.MaxDeltaMB)
	}
}

func runPhase5(c *MixedCluster, seed int64, dsRounds int) error {
	const phase = "Phase5-Chaos-DoubleSpend-Congestion"
	fmt.Printf("\n=== %s (seed=%d, double_spend_rounds=%d) ===\n", phase, seed, dsRounds)
	ref := c.Ref1()
	v1 := c.V1_1()

	// --- 5A. Simultaneous Cross-Impl Double-Spend Races ---
	dsConfirmed, dsNeither := 0, 0
	for round := 0; round < dsRounds; round++ {
		sender := c.Users[11+(round%4)]
		recvA := c.Users[1].Address
		recvB := c.Users[2].Address
		nodeA := c.Nodes[round%3].RPC
		nodeB := c.Nodes[3+(round%3)].RPC

		txA, err := sender.BuildBlock(nodeA, nom.BlockTypeUserSend, recvA, ZNN(), Coins(1+uint64(round)), []byte(fmt.Sprintf("ds-a-%d", round)), types.ZeroHash, nil)
		if err != nil {
			return err
		}
		txB, err := sender.BuildBlock(nodeA, nom.BlockTypeUserSend, recvB, ZNN(), Coins(2+uint64(round)), []byte(fmt.Sprintf("ds-b-%d", round)), types.ZeroHash, nil)
		if err != nil {
			return err
		}
		if txA.Height != txB.Height || txA.PreviousHash != txB.PreviousHash || txA.Hash == txB.Hash {
			return fmt.Errorf("%s: invalid double-spend pair in round %d", phase, round)
		}

		var wg sync.WaitGroup
		var errA, errB *RPCErrorObj
		wg.Add(2)
		go func() { defer wg.Done(); errA, _ = nodeA.PublishBlock(txA) }()
		go func() { defer wg.Done(); errB, _ = nodeB.PublishBlock(txB) }()
		wg.Wait()

		fm, err := ref.FrontierMomentum()
		if err != nil {
			return err
		}
		if _, err := c.WaitAllHeight(allSix, fm.Height+2, 45*time.Second); err != nil {
			return err
		}

		isConfirmed := func(m map[string]any) bool {
			if m == nil {
				return false
			}
			cd, ok := m["confirmationDetail"]
			return ok && cd != nil
		}
		type outcome struct {
			idx        int
			hasA, hasB bool
		}
		outcomes := make([]outcome, 6)
		for i, n := range c.Nodes {
			var page struct {
				List []map[string]any `json:"list"`
			}
			if err := n.RPC.Call("ledger.getAccountBlocksByHeight", []any{txA.Address.String(), txA.Height, uint64(1)}, &page); err != nil {
				return err
			}
			canonHash := ""
			if len(page.List) > 0 && isConfirmed(page.List[0]) {
				canonHash, _ = page.List[0]["hash"].(string)
			}
			blkA, _ := n.RPC.BlockByHash(txA.Hash)
			blkB, _ := n.RPC.BlockByHash(txB.Hash)
			confA, confB := isConfirmed(blkA), isConfirmed(blkB)
			if confA && confB {
				c.RecordFinding("CRITICAL", phase, fmt.Sprintf("DOUBLE SPEND CONFIRMED on %s in round %d", n.Name, round),
					fmt.Sprintf("confirmed both %s and %s", txA.Hash, txB.Hash))
				return fmt.Errorf("DOUBLE SPEND CONFIRMED on %s", n.Name)
			}
			outcomes[i] = outcome{i, canonHash == txA.Hash.String() && confA, canonHash == txB.Hash.String() && confB}
		}
		for _, o := range outcomes[1:] {
			if o.hasA != outcomes[0].hasA || o.hasB != outcomes[0].hasB {
				c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Double-spend resolution diverged (round %d)", round),
					fmt.Sprintf("outcomes=%+v pub=(%v,%v)", outcomes, errA == nil, errB == nil))
				return fmt.Errorf("double-spend resolution diverged in round %d", round)
			}
		}
		if outcomes[0].hasA || outcomes[0].hasB {
			dsConfirmed++
		} else {
			dsNeither++
		}
	}
	fmt.Printf("  [OK] %d/%d simultaneous double-spend races resolved identically across all 6 nodes (1-winner=%d, neither=%d).\n",
		dsRounds, dsRounds, dsConfirmed, dsNeither)

	// --- 5B. Concurrent Duplicate Token Issuance Race ---
	racer1, racer2 := c.Users[11], c.Users[12]
	tokData1, _ := packABI(token.ABI(), "IssueToken", "RaceToken", "RACE", "race.zenon.dev", Coins(100), Coins(1_000), uint8(8), true, true, true)
	tokData2, _ := packABI(token.ABI(), "IssueToken", "RaceToken", "RACE", "race.zenon.dev", Coins(200), Coins(2_000), uint8(8), true, true, true)
	dup1, err := racer1.BuildBlock(ref, nom.BlockTypeUserSend, types.TokenContract, ZNN(), Coins(1), tokData1, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	dup2, err := racer2.BuildBlock(v1, nom.BlockTypeUserSend, types.TokenContract, ZNN(), Coins(1), tokData2, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	var tokErr1, tokErr2 *RPCErrorObj
	wg.Add(2)
	go func() { defer wg.Done(); tokErr1, _ = ref.PublishBlock(dup1) }()
	go func() { defer wg.Done(); tokErr2, _ = v1.PublishBlock(dup2) }()
	wg.Wait()
	if tokErr1 != nil && tokErr2 != nil {
		return fmt.Errorf("%s: both duplicate-token publishes failed: %v / %v", phase, tokErr1, tokErr2)
	}
	fmTok, err := ref.FrontierMomentum()
	if err != nil {
		return err
	}
	if _, err := c.WaitAllHeight(allSix, fmTok.Height+3, 60*time.Second); err != nil {
		return err
	}
	if _, err := c.AssertNoChainSplit(phase, allSix, nil); err != nil {
		return err
	}
	fmt.Printf("  [OK] Concurrent duplicate-token race settled cleanly across all 6 nodes (pub=(%v,%v)).\n", tokErr1 == nil, tokErr2 == nil)

	// --- 5C. 72-Block Dynamic Plasma Congestion Burst (6 accounts × 12 chained 1-KiB blocks) ---
	baseFM, err := ref.FrontierMomentum()
	if err != nil {
		return err
	}
	baseFP := optU64(baseFM.NextFusionPrice)
	hBefore := baseFM.Height

	var burstMu sync.Mutex
	var burstHashes []types.Hash
	var burstErr error
	wg.Add(6)
	for worker := 0; worker < 6; worker++ {
		go func(w int) {
			defer wg.Done()
			acct := c.Users[10+w]
			targetAddr := c.Users[w].Address
			nodeRPC := c.Nodes[w].RPC
			height, prevHash, err := acct.NextChainTip(nodeRPC)
			if err != nil {
				burstMu.Lock()
				burstErr = err
				burstMu.Unlock()
				return
			}
			fm, err := nodeRPC.FrontierMomentum()
			if err != nil {
				burstMu.Lock()
				burstErr = err
				burstMu.Unlock()
				return
			}
			fmH, _ := types.ParseHash(fm.Hash)
			ack := types.HashHeight{Hash: fmH, Height: fm.Height}
			var local []types.Hash
			for k := uint64(0); k < 12; k++ {
				payload := make([]byte, 1024)
				for i := range payload {
					payload[i] = byte(w) ^ byte(k)
				}
				fused := uint64(21_000 + 1024*68)
				if q, qErr := nodeRPC.RequiredPoW(acct.Address, nom.BlockTypeUserSend, targetAddr, payload); qErr == nil {
					if q.RequiredFusedPlasma > 0 {
						fused = q.RequiredFusedPlasma
					} else if q.BasePlasma > 0 {
						fused = q.BasePlasma
					}
				}
				pubCopy := append([]byte(nil), acct.KeyPair.Public...)
				blk := &nom.AccountBlock{
					Version:              1,
					ChainIdentifier:      ChainID,
					BlockType:            nom.BlockTypeUserSend,
					Address:              acct.Address,
					ToAddress:            targetAddr,
					Amount:               common.FromUint64(1000 + k),
					TokenStandard:        ZNN(),
					Height:               height,
					PreviousHash:         prevHash,
					MomentumAcknowledged: ack,
					Data:                 payload,
					FusedPlasma:          fused,
					PublicKey:            pubCopy,
				}
				blk.Hash = blk.ComputeHash()
				sig, err := acct.KeyPair.Sign(blk.Hash[:])
				if err != nil {
					break
				}
				blk.Signature = sig[:]
				rpcErr, netErr := nodeRPC.PublishBlock(blk)
				if netErr == nil && rpcErr == nil {
					prevHash = blk.Hash
					height++
					local = append(local, blk.Hash)
				} else {
					break
				}
			}
			burstMu.Lock()
			burstHashes = append(burstHashes, local...)
			burstMu.Unlock()
		}(worker)
	}
	wg.Wait()
	if burstErr != nil {
		return burstErr
	}
	if len(burstHashes) == 0 {
		return fmt.Errorf("%s: congestion burst submitted 0 blocks", phase)
	}
	fmAfter, err := ref.FrontierMomentum()
	if err != nil {
		return err
	}
	targetBurstH := fmAfter.Height
	if hBefore > targetBurstH {
		targetBurstH = hBefore
	}
	fmt.Printf("  Submitted %d chained 1-KiB congestion-burst blocks across all 6 validators; waiting for confirmation...\n", len(burstHashes))
	if _, err := c.WaitAllHeight(allSix, targetBurstH+3, 75*time.Second); err != nil {
		return err
	}

	confirmedBurst := 0
	deadline := time.Now().Add(30 * time.Second)
	for _, bh := range burstHashes {
		bRef, _ := ref.BlockByHash(bh)
		bV1, _ := v1.BlockByHash(bh)
		for (bRef != nil) != (bV1 != nil) && time.Now().Before(deadline) {
			time.Sleep(500 * time.Millisecond)
			bRef, _ = ref.BlockByHash(bh)
			bV1, _ = v1.BlockByHash(bh)
		}
		if (bRef != nil) != (bV1 != nil) {
			c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Congestion burst confirmation diverged on %s", bh),
				fmt.Sprintf("onRef=%v vs onV1=%v", bRef != nil, bV1 != nil))
			return fmt.Errorf("%s: congestion burst mismatch on %s", phase, bh)
		}
		if bRef != nil {
			confirmedBurst++
		}
	}
	curH, err := c.AssertNoChainSplit(phase, allSix, nil)
	if err != nil {
		return err
	}
	peakFP := baseFP
	for h := hBefore; h <= curH; h++ {
		if m, err := ref.MomentumAt(h); err == nil {
			if p := optU64(m.NextFusionPrice); p > peakFP {
				peakFP = p
			}
		}
	}
	fmt.Printf("  [OK] Congestion burst settled (%d/%d blocks confirmed, 0 splits, nextFusionPrice %d -> peak %d).\n",
		confirmedBurst, len(burstHashes), baseFP, peakFP)
	return c.AssertEmbeddedStateParity(phase)
}

type rogueReport struct {
	sessionEstablished      bool
	servedBadBlock          bool
	droppedOnBadPK          bool
	confirmedStillConnected bool
	sentCount               int
	failedWrites            int
}

func runPhase6(c *MixedCluster) error {
	const phase = "Phase6-Rogue-P2P-WireFuzz"
	fmt.Printf("\n=== %s ===\n", phase)

	findingsBefore := len(c.Findings)
	wireComplete := true
	v1Idx := c.V1_1Idx()

	for _, targetIdx := range []int{v1Idx, c.Ref1Idx()} {
		target := c.Nodes[targetIdx]
		fm, err := target.RPC.FrontierMomentum()
		if err != nil {
			return err
		}
		headHash, _ := types.ParseHash(fm.Hash)
		changesHash, _ := types.ParseHash(fm.ChangesHash)
		wrongKP := c.Nodes[0].ProducerAccount.KeyPair

		// 1. PR #350: Bad Ed25519 pubkey lengths (1, 31, 33, 64 bytes)
		var badPKMoms []*nom.DetailedMomentum
		for _, badLen := range []int{1, 31, 33, 64} {
			pk := make([]byte, badLen)
			for i := range pk {
				pk[i] = 0xAA
			}
			sig := make([]byte, 64)
			for i := range sig {
				sig[i] = 0xBB
			}
			m := &nom.Momentum{
				Version:         2,
				ChainIdentifier: ChainID,
				PreviousHash:    headHash,
				Height:          fm.Height + 1,
				TimestampUnix:   uint64(fm.Timestamp + 10),
				ChangesHash:     changesHash,
				PublicKey:       pk,
				Signature:       sig,
				NextFusionPrice: maxU64(optU64(fm.NextFusionPrice), 10_000),
				NextWorkPrice:   maxU64(optU64(fm.NextWorkPrice), 10_000),
			}
			m.Hash = m.ComputeHash()
			badPKMoms = append(badPKMoms, &nom.DetailedMomentum{Momentum: m})
		}

		// 2. Tampered ChangesHash signed by a real Pillar key
		var badCH types.Hash
		for i := range badCH {
			badCH[i] = 0xDE
		}
		tampM := &nom.Momentum{
			Version:         2,
			ChainIdentifier: ChainID,
			PreviousHash:    headHash,
			Height:          fm.Height + 1,
			TimestampUnix:   uint64(fm.Timestamp + 10),
			ChangesHash:     badCH,
			PublicKey:       append([]byte(nil), wrongKP.Public...),
			NextFusionPrice: maxU64(optU64(fm.NextFusionPrice), 10_000),
			NextWorkPrice:   maxU64(optU64(fm.NextWorkPrice), 10_000),
		}
		tampM.Hash = tampM.ComputeHash()
		tSig, _ := wrongKP.Sign(tampM.Hash[:])
		tampM.Signature = tSig[:]
		tampDM := &nom.DetailedMomentum{Momentum: tampM}

		// 3. Invalid 3-block competing side-chain off headHeight-2 (PR #83/#175/#244)
		ancH := uint64(1)
		if fm.Height > 2 {
			ancH = fm.Height - 2
		}
		anc, err := target.RPC.MomentumAt(ancH)
		if err != nil {
			return err
		}
		sidePrev, _ := types.ParseHash(anc.Hash)
		var sideHashes []types.Hash
		var eeHash types.Hash
		for i := range eeHash {
			eeHash[i] = 0xEE
		}
		for step := uint64(1); step <= 3; step++ {
			sm := &nom.Momentum{
				Version:         2,
				ChainIdentifier: ChainID,
				PreviousHash:    sidePrev,
				Height:          anc.Height + step,
				TimestampUnix:   uint64(anc.Timestamp) + step*10,
				ChangesHash:     eeHash,
				PublicKey:       append([]byte(nil), wrongKP.Public...),
				NextFusionPrice: 10_000,
				NextWorkPrice:   10_000,
			}
			sm.Hash = sm.ComputeHash()
			ss, _ := wrongKP.Sign(sm.Hash[:])
			sm.Signature = ss[:]
			sidePrev = sm.Hash
			sideHashes = append(sideHashes, sm.Hash)
		}

		rep, err := runRogueLibp2pSession(target.Multiaddr, c.GenesisHash, headHash, fm.Height, badPKMoms, tampDM, sideHashes)
		if err != nil {
			return err
		}
		fmt.Printf("  [WIRE] Rogue libp2p peer -> %s: session=%v served_bad_pk=%v sent=%d failed_writes=%d peer_dropped=%v still_connected=%v.\n",
			target.Name, rep.sessionEstablished, rep.servedBadBlock, rep.sentCount, rep.failedWrites, rep.droppedOnBadPK, rep.confirmedStillConnected)

		if !rep.sessionEstablished || !rep.servedBadBlock || (rep.failedWrites > 0 && !rep.droppedOnBadPK) {
			wireComplete = false
			c.RecordFinding("MEDIUM", phase, fmt.Sprintf("Incomplete rogue libp2p wire coverage against %s", target.Name),
				fmt.Sprintf("%+v", rep))
		} else if targetIdx == v1Idx && !rep.droppedOnBadPK && rep.confirmedStillConnected {
			c.RecordFinding("HIGH", phase, "Rogue peer remained connected after serving bad Ed25519 pubkey momentum to go-zenon-v1",
				"Target replied to post-attack GetBlockHashesMsg without quarantining/disconnecting rogue peer")
		}
	}

	// Raw TCP junk burst directly to v1_1's libp2p listener (PR #252)!
	if conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", c.Nodes[v1Idx].P2PPort), 2*time.Second); err == nil {
		junk := make([]byte, 2048)
		for i := range junk {
			junk[i] = 0xFF
		}
		_, _ = conn.Write(junk)
		_ = conn.Close()
	}

	fmNow, err := c.Ref1().FrontierMomentum()
	if err != nil {
		return err
	}
	if _, err := c.WaitAllHeight(allSix, fmNow.Height+2, 60*time.Second); err != nil {
		return err
	}
	if _, err := c.AssertNoChainSplit(phase, allSix, nil); err != nil {
		return err
	}
	if err := c.AssertEmbeddedStateParity(phase); err != nil {
		return err
	}
	panicFound := false
	for _, f := range c.Findings[findingsBefore:] {
		if strings.Contains(strings.ToLower(f.Title), "panic") {
			panicFound = true
		}
	}
	if wireComplete && !panicFound {
		fmt.Println("  [OK] All 6 validators survived rogue P2P wire fuzzing with 0 panics & 0 chain splits.")
	} else {
		fmt.Printf("  [WARN] 0 chain splits, but Phase 6 recorded findings (wireComplete=%v panic=%v).\n", wireComplete, panicFound)
	}
	return nil
}

func runRogueLibp2pSession(
	targetMultiaddr string,
	genesisHash types.Hash,
	headHash types.Hash,
	headHeight uint64,
	badPKMoms []*nom.DetailedMomentum,
	tamperedDM *nom.DetailedMomentum,
	sideHashes []types.Hash,
) (rogueReport, error) {
	var (
		sessionEst   atomic.Bool
		servedBad    atomic.Bool
		droppedBadPK atomic.Bool
		stillConn    atomic.Bool
		sentCnt      atomic.Int64
		failCnt      atomic.Int64
	)
	doneCh := make(chan struct{})
	var closeOnce sync.Once
	markDone := func() { closeOnce.Do(func() { close(doneCh) }) }

	writeRaw := func(rw p2p.MsgReadWriter, code uint64, payload []byte) error {
		return rw.WriteMsg(p2p.Msg{Code: code, Size: uint32(len(payload)), Payload: payload})
	}
	readWithTimeout := func(rw p2p.MsgReadWriter, d time.Duration) (p2p.Msg, error, bool) {
		type res struct {
			m   p2p.Msg
			err error
		}
		ch := make(chan res, 1)
		go func() {
			m, err := rw.ReadMsg()
			ch <- res{m, err}
		}()
		select {
		case r := <-ch:
			return r.m, r.err, false
		case <-time.After(d):
			return p2p.Msg{}, nil, true
		}
	}

	proto := p2p.Protocol{
		Name:    protocol.ProtocolName,
		Version: protocol.ProtocolVersion,
		Length:  protocol.ProtocolLength,
		Run: func(_ p2p.Peer, rw p2p.MsgReadWriter) error {
			defer markDone()
			badHead := badPKMoms[0].Momentum.Hash
			stPayload := protocol.EncodeStatusMsg(protocol.StatusData{
				ProtocolVersion: uint32(protocol.ProtocolVersion),
				NetworkID:       uint32(ChainID),
				TD:              headHeight + 2,
				CurrentBlock:    badHead,
				GenesisBlock:    genesisHash,
			})
			if err := writeRaw(rw, protocol.StatusMsg, stPayload); err != nil {
				failCnt.Add(1)
				return nil
			}
			if _, err, timedOut := readWithTimeout(rw, 5*time.Second); err != nil || timedOut {
				return nil
			}
			sessionEst.Store(true)

			// Attack 1 (PR #350): serve bad Ed25519 pubkey momentum via sync AND gossip
			serveEnd := time.Now().Add(5 * time.Second)
			localServed := false
			for time.Now().Before(serveEnd) {
				msg, err, timedOut := readWithTimeout(rw, 600*time.Millisecond)
				if timedOut {
					if localServed {
						break
					}
					continue
				}
				if err != nil {
					if localServed {
						droppedBadPK.Store(true)
					}
					break
				}
				switch msg.Code {
				case protocol.GetBlockHashesMsg, protocol.GetBlockHashesFromNumberMsg:
					bhBuf, _ := protocol.EncodeHashListMsg([]types.Hash{badHead, headHash})
					if err := writeRaw(rw, protocol.BlockHashesMsg, bhBuf); err != nil {
						failCnt.Add(1)
						if localServed {
							droppedBadPK.Store(true)
						}
						return nil
					}
					sentCnt.Add(1)
				case protocol.GetBlocksMsg:
					enc, err := protocol.EncodeBlocksMsg(badPKMoms[:1])
					if err == nil {
						if err := writeRaw(rw, protocol.BlocksMsg, enc); err != nil {
							failCnt.Add(1)
							if localServed {
								droppedBadPK.Store(true)
							}
							return nil
						}
						localServed = true
						servedBad.Store(true)
						sentCnt.Add(1)
					}
				}
			}

			for _, dm := range badPKMoms {
				enc, err := protocol.EncodeNewBlockMsg(protocol.NewBlockData{Momentum: dm.Momentum, AccountBlocks: dm.AccountBlocks})
				if err == nil {
					if err := writeRaw(rw, protocol.NewBlockMsg, enc); err != nil {
						failCnt.Add(1)
						if localServed {
							droppedBadPK.Store(true)
						}
						break
					}
					localServed = true
					servedBad.Store(true)
					sentCnt.Add(1)
				}
			}

			// Attack 2: Tampered ChangesHash
			if enc, err := protocol.EncodeNewBlockMsg(protocol.NewBlockData{Momentum: tamperedDM.Momentum}); err == nil {
				if err := writeRaw(rw, protocol.NewBlockMsg, enc); err == nil {
					sentCnt.Add(1)
				} else {
					failCnt.Add(1)
				}
			}

			// Attack 3 (PR #84/#129): Oversized GetBlocksMsg (1,024 duplicate hashes)
			dup := make([]types.Hash, 1024)
			for i := range dup {
				dup[i] = headHash
			}
			if dupEnc, err := protocol.EncodeHashListMsg(dup); err == nil {
				if err := writeRaw(rw, protocol.GetBlocksMsg, dupEnc); err == nil {
					sentCnt.Add(1)
				} else {
					failCnt.Add(1)
				}
			}

			// Attack 4 (PR #83/#175/#244): Bogus side-chain hashes via NewBlockHashesMsg
			if shEnc, err := protocol.EncodeHashListMsg(sideHashes); err == nil {
				if err := writeRaw(rw, protocol.NewBlockHashesMsg, shEnc); err == nil {
					sentCnt.Add(1)
				} else {
					failCnt.Add(1)
				}
			}

			// Attack 5 (PR #141/#154): Corrupted/truncated Protobuf payloads
			for _, g := range []struct {
				code uint64
				data []byte
			}{
				{protocol.NewBlockMsg, []byte{0xC4, 0x83, 0xFF, 0xFF, 0xFF}},
				{protocol.BlocksMsg, []byte{0xF8, 0x05, 0x84, 0x08, 0xFF, 0xFF, 0xFF}},
				{protocol.TxMsg, []byte{0xC3, 0x82, 0xFF, 0x00}},
			} {
				if err := writeRaw(rw, g.code, g.data); err == nil {
					sentCnt.Add(1)
				} else {
					failCnt.Add(1)
				}
			}

			// Post-attack liveness probe
			time.Sleep(500 * time.Millisecond)
			if localServed && !droppedBadPK.Load() {
				probe := protocol.EncodeGetBlockHashesMsg(protocol.GetBlockHashesData{Origin: headHash, Amount: 1})
				if err := writeRaw(rw, protocol.GetBlockHashesMsg, probe); err != nil {
					droppedBadPK.Store(true)
				} else {
					pEnd := time.Now().Add(800 * time.Millisecond)
					for time.Now().Before(pEnd) {
						msg, err, timedOut := readWithTimeout(rw, 300*time.Millisecond)
						if timedOut {
							break
						}
						if err != nil {
							droppedBadPK.Store(true)
							break
						}
						if msg.Code == protocol.BlockHashesMsg {
							stillConn.Store(true)
							break
						}
					}
				}
			}
			return nil
		},
	}

	rogueKey, err := p2p.GeneratePrivateKey()
	if err != nil {
		return rogueReport{}, err
	}
	srv, err := libp2p.NewServer(libp2p.ServerConfig{
		Key:               rogueKey,
		Name:              "rogue-fuzzer-peer",
		ListenAddr:        "127.0.0.1:0",
		Protocols:         []p2p.Protocol{proto},
		BootstrapPeers:    []string{targetMultiaddr},
		MinConnectedPeers: 1,
		MaxPeers:          4,
		DialLoopInterval:  500 * time.Millisecond,
		DisableDHT:        true,
	})
	if err != nil {
		return rogueReport{}, fmt.Errorf("create rogue libp2p server: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := srv.Start(ctx); err != nil {
		return rogueReport{}, fmt.Errorf("start rogue libp2p server: %w", err)
	}
	select {
	case <-doneCh:
	case <-time.After(12 * time.Second):
	}
	_ = srv.Stop()

	return rogueReport{
		sessionEstablished:      sessionEst.Load(),
		servedBadBlock:          servedBad.Load(),
		droppedOnBadPK:          droppedBadPK.Load(),
		confirmedStillConnected: stillConn.Load(),
		sentCount:               int(sentCnt.Load()),
		failedWrites:            int(failCnt.Load()),
	}, nil
}

func maxU64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}
