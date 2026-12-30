package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
)

func runPhase7(c *MixedCluster) error {
	const phase = "Phase7-Crash-Halt-Restart"
	fmt.Printf("\n=== %s ===\n", phase)
	ref := c.Ref1()
	v1 := c.V1_1()

	sporksBefore, err := v1.Sporks()
	if err != nil {
		return err
	}
	sporksBeforeJSON, _ := json.Marshal(sporksBefore)

	// --- 7A. Abrupt SIGKILL Crash of Active Validators (idx 1 & idx 4) ---
	fmt.Printf("  [7A] Abruptly SIGKILLing %s and %s mid-flight...\n", c.Nodes[1].Name, c.Nodes[4].Name)
	c.Nodes[1].CrashKill9()
	c.Nodes[4].CrashKill9()

	survivors := []int{0, 2, 3, 5}
	fmAfterKill, err := ref.FrontierMomentum()
	if err != nil {
		return err
	}
	liveTx, _, err := c.Users[0].SendAndConfirm(v1, c.Users[1].Address, ZNN(), Coins(1), []byte("during-kill9"), confirmTimeout)
	if err != nil {
		return err
	}
	if _, err := c.WaitAllHeight(survivors, fmAfterKill.Height+3, 150*time.Second); err != nil {
		return err
	}
	if _, err := c.AssertNoChainSplit(phase, survivors, nil); err != nil {
		return err
	}

	if err := c.Nodes[1].Start(); err != nil {
		return err
	}
	if err := c.Nodes[4].Start(); err != nil {
		return err
	}
	if err := c.WaitReady(allSix, 3, 90*time.Second); err != nil {
		return err
	}
	fmNow, err := ref.FrontierMomentum()
	if err != nil {
		return err
	}
	targetH := fmNow.Height + 2
	if _, err := c.WaitAllHeight(allSix, targetH, 90*time.Second); err != nil {
		return err
	}
	if _, err := c.AssertNoChainSplit(phase, allSix, nil); err != nil {
		return err
	}
	if blk, err := c.Nodes[4].RPC.BlockByHash(liveTx.Hash); err != nil || blk == nil {
		return fmt.Errorf("%s: recovered %s missing tx confirmed during crash (err=%v)", phase, c.Nodes[4].Name, err)
	}
	fmt.Printf("  [OK] 7A SIGKILL crash & WAL recovery passed — all 6 validators converged at h=%d.\n", targetH)

	// --- 7B. Full 6-Node Chain Halt & Staggered Cold Restart (S-5) ---
	fmt.Println("  [7B] Halting ALL 6 nodes cleanly for 25s (skipping election slots)...")
	haltFM, err := ref.FrontierMomentum()
	if err != nil {
		return err
	}
	c.StopAll()
	time.Sleep(25 * time.Second)

	for _, idx := range []int{3, 4, 5} {
		if err := c.Nodes[idx].Start(); err != nil {
			return err
		}
	}
	time.Sleep(5 * time.Second)
	for _, idx := range []int{0, 1, 2} {
		if err := c.Nodes[idx].Start(); err != nil {
			return err
		}
	}
	if err := c.WaitReady(allSix, 3, 90*time.Second); err != nil {
		return err
	}
	if _, err := c.WaitAllHeight(allSix, haltFM.Height+4, 90*time.Second); err != nil {
		return err
	}
	if _, err := c.AssertNoChainSplit(phase, allSix, nil); err != nil {
		return err
	}
	spAfterRef, err := ref.Sporks()
	if err != nil {
		return err
	}
	spAfterV1, err := v1.Sporks()
	if err != nil {
		return err
	}
	spRefJSON, _ := json.Marshal(spAfterRef)
	spV1JSON, _ := json.Marshal(spAfterV1)
	if !jsonEqualBytes(sporksBeforeJSON, spRefJSON) || !jsonEqualBytes(sporksBeforeJSON, spV1JSON) {
		c.RecordFinding("CRITICAL", phase, "S-5 Spork table changed after full network restart",
			fmt.Sprintf("before=%s ref=%s v1=%s", string(sporksBeforeJSON), string(spRefJSON), string(spV1JSON)))
		return fmt.Errorf("%s: spork table mismatch after restart", phase)
	}
	fmt.Printf("  [OK] 7B Full 6-node halt & staggered restart succeeded (S-5 spork table preserved, resumed past h=%d).\n", haltFM.Height)

	// --- 7C. Minority-Below-Quorum Stall & Recovery ---
	fmt.Println("  [7C] Stopping 4 validators (leaving only 2 < MinConnectedPeers=3) to test stall & recovery...")
	for _, idx := range []int{1, 2, 4, 5} {
		c.Nodes[idx].StopGraceful()
	}
	time.Sleep(18 * time.Second)
	hRefStall, _ := ref.FrontierMomentum()
	hV1Stall, _ := c.Nodes[3].RPC.FrontierMomentum()
	fmt.Printf("  During 2-node stall: %s h=%d, %s h=%d (restarting remaining 4 validators...).\n",
		c.Nodes[0].Name, hRefStall.Height, c.Nodes[3].Name, hV1Stall.Height)
	for _, idx := range []int{1, 2, 4, 5} {
		if err := c.Nodes[idx].Start(); err != nil {
			return err
		}
	}
	if err := c.WaitReady(allSix, 3, 90*time.Second); err != nil {
		return err
	}
	resumeTarget := hRefStall.Height
	if hV1Stall.Height > resumeTarget {
		resumeTarget = hV1Stall.Height
	}
	resumeTarget += 3
	if _, err := c.WaitAllHeight(allSix, resumeTarget, 90*time.Second); err != nil {
		return err
	}
	if _, err := c.AssertNoChainSplit(phase, allSix, nil); err != nil {
		return err
	}
	if err := c.AssertEmbeddedStateParity(phase); err != nil {
		return err
	}
	fmt.Printf("  [OK] 7C Quorum loss & recovery converged cleanly at h=%d.\n", resumeTarget)
	return nil
}

func runPhase8(c *MixedCluster) error {
	const phase = "Phase8-3v3-Partition-Reorg"
	fmt.Printf("\n=== %s ===\n", phase)

	islandA := []int{0, 1, 2}
	islandB := []int{3, 4, 5}

	for roundIdx, bWins := range []bool{false, true} {
		dirLabel := "8A: IslandA-longer -> IslandB (v1) reorgs onto IslandA (ref)"
		if bWins {
			dirLabel = "8B: IslandB-longer -> IslandA (ref) reorgs onto IslandB (v1)"
		}
		fmt.Printf("  [%s] Partitioning into Island A (0..2) vs Island B (3..5)...\n", dirLabel)

		forkBaseH, err := c.AssertNoChainSplit(phase, allSix, nil)
		if err != nil {
			return err
		}

		c.StopAll()
		if err := c.Configure3v3Partition(2); err != nil {
			return err
		}
		if err := c.StartAll(); err != nil {
			return err
		}
		if err := c.WaitReady(islandA, 2, 60*time.Second); err != nil {
			return err
		}
		if err := c.WaitReady(islandB, 2, 60*time.Second); err != nil {
			return err
		}

		aRPC := c.Nodes[0].RPC
		bRPC := c.Nodes[3].RPC
		aPeers, _ := aRPC.NetworkInfo()
		bPeers, _ := bRPC.NetworkInfo()
		fmt.Printf("    Partition active at base h=%d: %s peers=%d, %s peers=%d.\n",
			forkBaseH, c.Nodes[0].Name, aPeers.NumPeers, c.Nodes[3].Name, bPeers.NumPeers)

		// Inject CONFLICTING double-spends from the same account onto Island A vs Island B!
		splitAcct := c.Users[14+roundIdx]
		txA, err := splitAcct.Send(aRPC, c.Users[1].Address, ZNN(), Coins(7), []byte(fmt.Sprintf("fork-a-round-%d", roundIdx+1)))
		if err != nil {
			return err
		}
		txB, err := splitAcct.Send(bRPC, c.Users[2].Address, ZNN(), Coins(9), []byte(fmt.Sprintf("fork-b-round-%d", roundIdx+1)))
		if err != nil {
			return err
		}
		if txA.Height != txB.Height || txA.Hash == txB.Hash {
			return fmt.Errorf("%s: invalid conflicting fork txs (hA=%d hB=%d)", phase, txA.Height, txB.Height)
		}

		if _, err := c.WaitAllHeight(islandA, forkBaseH+2, 240*time.Second); err != nil {
			return fmt.Errorf("%s (%s): Island A failed to advance: %w", phase, dirLabel, err)
		}
		if _, err := c.WaitAllHeight(islandB, forkBaseH+2, 240*time.Second); err != nil {
			return fmt.Errorf("%s (%s): Island B failed to advance: %w", phase, dirLabel, err)
		}
		if _, err := aRPC.WaitConfirmed(txA.Hash, 60*time.Second); err != nil {
			return fmt.Errorf("%s (%s): txA not confirmed on Island A: %w", phase, dirLabel, err)
		}
		if _, err := bRPC.WaitConfirmed(txB.Hash, 60*time.Second); err != nil {
			return fmt.Errorf("%s (%s): txB not confirmed on Island B: %w", phase, dirLabel, err)
		}

		loserIdx, winnerIdx := islandB, islandA
		if bWins {
			loserIdx, winnerIdx = islandA, islandB
		}
		var loserH uint64
		var loserHash string
		for _, i := range loserIdx {
			fm, err := c.Nodes[i].RPC.FrontierMomentum()
			if err != nil {
				return err
			}
			if fm.Height >= loserH {
				loserH = fm.Height
				loserHash = fm.Hash
			}
		}
		for _, i := range loserIdx {
			c.Nodes[i].SignalTERM()
		}
		for _, i := range loserIdx {
			c.Nodes[i].StopGraceful()
		}

		winnerTarget := loserH + 6
		winnerH, err := c.WaitAllHeight(winnerIdx, winnerTarget, 360*time.Second)
		if err != nil {
			return err
		}
		winnerFM, err := c.Nodes[winnerIdx[0]].RPC.FrontierMomentum()
		if err != nil {
			return err
		}
		winnerHash := winnerFM.Hash
		fmt.Printf("    Competing forks built! Loser stopped at h=%d (%s..), Winner reached h=%d (%s..).\n",
			loserH, loserHash[:12], winnerH, winnerHash[:12])

		winnerAtLoser, err := c.Nodes[winnerIdx[0]].RPC.MomentumAt(loserH)
		if err != nil {
			return err
		}
		if winnerAtLoser.Hash == loserHash {
			return fmt.Errorf("%s (%s): competing fork not established at h=%d", phase, dirLabel, loserH)
		}
		fmt.Printf("    Confirmed TRUE COMPETING FORK at h=%d: loser=%s.. vs winner=%s..!\n",
			loserH, loserHash[:12], winnerAtLoser.Hash[:12])

		// Heal the partition!
		c.StopAll()
		if err := c.ConfigureFullMesh(3, ""); err != nil {
			return err
		}
		if err := c.StartAll(); err != nil {
			return err
		}
		if err := c.WaitReady(allSix, 3, 90*time.Second); err != nil {
			return err
		}
		healTarget := winnerH + 3
		if _, err := c.WaitAllHeight(allSix, healTarget, 120*time.Second); err != nil {
			return err
		}
		h1 := uint64(1)
		if _, err := c.AssertNoChainSplit(phase, allSix, &h1); err != nil {
			return err
		}
		if err := c.AssertEmbeddedStateParity(phase); err != nil {
			return err
		}

		canonAtWinner, err := aRPC.MomentumAt(winnerH)
		if err != nil {
			return err
		}
		bAtWinner, err := bRPC.MomentumAt(winnerH)
		if err != nil {
			return err
		}
		aHasA, _ := aRPC.BlockByHash(txA.Hash)
		aHasB, _ := aRPC.BlockByHash(txB.Hash)
		bHasA, _ := bRPC.BlockByHash(txA.Hash)
		bHasB, _ := bRPC.BlockByHash(txB.Hash)
		expectA, expectB := !bWins, bWins
		if canonAtWinner.Hash != winnerHash || bAtWinner.Hash != winnerHash ||
			(aHasA != nil) != expectA || (bHasA != nil) != expectA ||
			(aHasB != nil) != expectB || (bHasB != nil) != expectB {
			c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Post-reorg winner mismatch (%s)", dirLabel),
				fmt.Sprintf("expect=(A:%v,B:%v,hash:%s) got A=(%v,%v) B=(%v,%v) canon=%s",
					expectA, expectB, winnerHash, aHasA != nil, aHasB != nil, bHasA != nil, bHasB != nil, canonAtWinner.Hash))
			return fmt.Errorf("post-reorg winner mismatch in %s", dirLabel)
		}
		fmt.Printf("  [OK] %s: ALL 6 nodes reorged & converged onto expected winner at h=%d (txA=%v, txB=%v).\n",
			dirLabel, healTarget, aHasA != nil, aHasB != nil)
	}
	return nil
}

func runPhase9(c *MixedCluster, basePort uint16) error {
	const phase = "Phase9-ColdCrossSync"
	fmt.Printf("\n=== %s ===\n", phase)

	ref := c.Ref1()
	tipFM, err := ref.FrontierMomentum()
	if err != nil {
		return err
	}
	tip := tipFM.Height
	fmt.Printf("  Launching v1-cold (syncing ONLY from ref1) and ref-cold (syncing ONLY from v1_1) from genesis -> h=%d...\n", tip)

	v1Cold, err := c.SpawnColdSyncNode("v1-cold", ImplV1, c.Ref1Idx(), basePort+70, basePort+71, basePort+72)
	if err != nil {
		return err
	}
	refCold, err := c.SpawnColdSyncNode("ref-cold", ImplRef, c.V1_1Idx(), basePort+80, basePort+81, basePort+82)
	if err != nil {
		return err
	}
	defer c.StopColdNodes()

	v1M, err := v1Cold.WaitHeight(tip, 120*time.Second)
	if err != nil {
		return err
	}
	refM, err := refCold.WaitHeight(tip, 120*time.Second)
	if err != nil {
		return err
	}
	fmt.Printf("  Cold nodes caught up: v1-cold h=%d, ref-cold h=%d. Verifying EVERY momentum 1..%d...\n", v1M.Height, refM.Height, tip)

	for h := uint64(1); h <= tip; {
		count := tip - h + 1
		if count > 100 {
			count = 100
		}
		refList, err := ref.MomentumsByHeight(h, count)
		if err != nil {
			return err
		}
		v1List, err := v1Cold.MomentumsByHeight(h, count)
		if err != nil {
			return err
		}
		rcList, err := refCold.MomentumsByHeight(h, count)
		if err != nil {
			return err
		}
		for i := range refList {
			if !refList[i].Equal(v1List[i]) {
				c.RecordFinding("CRITICAL", phase, fmt.Sprintf("v1-cold diverged from ref1 at h=%d", refList[i].Height),
					fmt.Sprintf("ref1=%s vs v1-cold=%s", refList[i].Hash, v1List[i].Hash))
				return fmt.Errorf("%s: v1-cold mismatch at h=%d", phase, refList[i].Height)
			}
			if !refList[i].Equal(rcList[i]) {
				c.RecordFinding("CRITICAL", phase, fmt.Sprintf("ref-cold diverged from ref1 at h=%d", refList[i].Height),
					fmt.Sprintf("ref1=%s vs ref-cold=%s", refList[i].Hash, rcList[i].Hash))
				return fmt.Errorf("%s: ref-cold mismatch at h=%d", phase, refList[i].Height)
			}
		}
		h += count
	}

	stripLivePillar := func(raw json.RawMessage) json.RawMessage {
		var obj map[string]any
		if json.Unmarshal(raw, &obj) != nil {
			return raw
		}
		if list, ok := obj["list"].([]any); ok {
			for _, item := range list {
				if m, ok := item.(map[string]any); ok {
					delete(m, "currentStats")
					delete(m, "weight")
				}
			}
			sort.Slice(list, func(i, j int) bool {
				mi, _ := list[i].(map[string]any)
				mj, _ := list[j].(map[string]any)
				ni, _ := mi["name"].(string)
				nj, _ := mj["name"].(string)
				return ni < nj
			})
		}
		b, _ := json.Marshal(obj)
		return b
	}

	for _, method := range []string{"embedded.spork.getAll", "embedded.pillar.getAll", "embedded.token.getAll"} {
		rRef, _, err := ref.CallRaw(method, []any{0, 100})
		if err != nil {
			return err
		}
		rV1, _, err := v1Cold.CallRaw(method, []any{0, 100})
		if err != nil {
			return err
		}
		rRC, _, err := refCold.CallRaw(method, []any{0, 100})
		if err != nil {
			return err
		}
		if method == "embedded.pillar.getAll" {
			rRef = stripLivePillar(rRef)
			rV1 = stripLivePillar(rV1)
			rRC = stripLivePillar(rRC)
		}
		if !jsonEqualBytes(rRef, rV1) || !jsonEqualBytes(rRef, rRC) {
			c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Cold sync embedded state mismatch on %s", method),
				fmt.Sprintf("ref==v1Cold:%v ref==refCold:%v", jsonEqualBytes(rRef, rV1), jsonEqualBytes(rRef, rRC)))
			return fmt.Errorf("%s: cold sync state mismatch on %s", phase, method)
		}
	}

	fmt.Printf("  [OK] BOTH cold cross-impl nodes (v1-cold<-ref1 and ref-cold<-v1_1) synced 100%% bit-for-bit across 1..%d!\n", tip)
	return nil
}

func runPhase10(c *MixedCluster) error {
	const phase = "Phase10-UnknownSporkHalt"
	fmt.Printf("\n=== %s ===\n", phase)
	ref := c.Ref1()
	v1 := c.V1_1()

	createData, err := packABI(spork.ABI(), "CreateSpork", "adversarial-unknown", "Unimplemented spork to verify identical emergency halt")
	if err != nil {
		return err
	}
	createBlk, createH, err := c.SporkAccount.SendAndConfirmBoth(v1, ref, types.SporkContract, ZNN(), common.ZeroUint256(), createData, confirmTimeout)
	if err != nil {
		return err
	}
	unknownID := createBlk.Hash
	fmt.Printf("  Created unknown spork %s at h=%d.\n", unknownID, createH)

	actData, err := packABI(spork.ABI(), "ActivateSpork", unknownID)
	if err != nil {
		return err
	}
	_, actH, err := c.SporkAccount.SendAndConfirmBoth(ref, v1, types.SporkContract, ZNN(), common.ZeroUint256(), actData, confirmTimeout)
	if err != nil {
		return err
	}

	var haltEnf uint64
	for attempt := 0; attempt < 90; attempt++ {
		if sporks, err := ref.Sporks(); err == nil {
			for _, s := range sporks {
				idStr, _ := s["id"].(string)
				act, _ := s["activated"].(bool)
				if idStr == unknownID.String() && act {
					if ef, ok := s["enforcementHeight"].(float64); ok && ef > 0 {
						haltEnf = uint64(ef)
						break
					}
				}
			}
		}
		if haltEnf > 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	fmt.Printf("  Activated unknown spork at h=%d -> scheduled emergency halt at h=%d. Waiting for all 6 nodes...\n", actH, haltEnf)

	deadline := time.Now().Add(90 * time.Second)
	var maxSeen [6]uint64
	var exited [6]bool
	for time.Now().Before(deadline) {
		allEx := true
		for _, i := range allSix {
			if !c.Nodes[i].IsRunning() {
				exited[i] = true
			} else {
				allEx = false
				if fm, err := c.Nodes[i].RPC.FrontierMomentum(); err == nil && fm.Height > maxSeen[i] {
					maxSeen[i] = fm.Height
				}
			}
		}
		if allEx {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	fmt.Printf("  Post-enforcement status (haltEnf=%d): exited=%v, maxHeights=%v\n", haltEnf, exited, maxSeen)

	expectedPreHalt := haltEnf - 1
	for _, i := range allSix {
		if maxSeen[i] > haltEnf {
			c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Node %s advanced PAST unknown spork enforcement height", c.Nodes[i].Name),
				fmt.Sprintf("haltEnf=%d maxSeen=%d", haltEnf, maxSeen[i]))
			return fmt.Errorf("%s: %s passed haltEnf=%d", phase, c.Nodes[i].Name, haltEnf)
		}
		if !exited[i] && maxSeen[i] < expectedPreHalt {
			return fmt.Errorf("%s: %s never reached halt boundary (maxSeen=%d, want >=%d)", phase, c.Nodes[i].Name, maxSeen[i], expectedPreHalt)
		}
	}

	anyAlive := false
	for _, e := range exited {
		if !e {
			anyAlive = true
		}
	}
	if anyAlive {
		time.Sleep(15 * time.Second)
		for _, i := range allSix {
			if !c.Nodes[i].IsRunning() {
				exited[i] = true
				continue
			}
			fm, err := c.Nodes[i].RPC.FrontierMomentum()
			if err != nil {
				// Allow clean fail-stop exit racing with the RPC poll (spec/02 §7).
				time.Sleep(500 * time.Millisecond)
				if !c.Nodes[i].IsRunning() {
					exited[i] = true
					continue
				}
				return fmt.Errorf("%s: post-halt RPC failed on running %s: %w", phase, c.Nodes[i].Name, err)
			}
			if fm.Height > maxSeen[i] || fm.Height >= haltEnf {
				c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Node %s failed to halt at unknown spork boundary", c.Nodes[i].Name),
					fmt.Sprintf("before=%d after=%d haltEnf=%d", maxSeen[i], fm.Height, haltEnf))
				return fmt.Errorf("%s: %s kept advancing past halt window", phase, c.Nodes[i].Name)
			}
		}
	}

	for _, i := range allSix {
		if maxSeen[i] >= haltEnf {
			c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Node %s crossed unknown spork height", c.Nodes[i].Name),
				fmt.Sprintf("maxSeen=%d haltEnf=%d", maxSeen[i], haltEnf))
			return fmt.Errorf("%s: %s crossed unknown spork height %d", phase, c.Nodes[i].Name, haltEnf)
		}
		if !exited[i] && maxSeen[i] != expectedPreHalt {
			c.RecordFinding("HIGH", phase, "Running validator halted at unexpected height",
				fmt.Sprintf("node=%s maxSeen=%d want=%d exited=%v", c.Nodes[i].Name, maxSeen[i], expectedPreHalt, exited))
			return fmt.Errorf("%s: %s halted at h=%d, want %d", phase, c.Nodes[i].Name, maxSeen[i], expectedPreHalt)
		}
	}
	fmt.Printf("  [OK] All 6 validators halted cleanly before unknown spork h=%d (maxHeights=%v, exited=%v).\n", haltEnf, maxSeen, exited)

	// S-4c: Post-halt restart check — NEITHER ref1 NOR v1_1 may advance past haltEnf-1!
	c.StopAll()
	if err := c.Nodes[c.Ref1Idx()].Start(); err != nil {
		return err
	}
	if err := c.Nodes[c.V1_1Idx()].Start(); err != nil {
		return err
	}
	time.Sleep(12 * time.Second)
	refAlive := c.Nodes[c.Ref1Idx()].IsRunning()
	v1Alive := c.Nodes[c.V1_1Idx()].IsRunning()
	refAfter := uint64(0)
	if fm, err := ref.FrontierMomentum(); err == nil {
		refAfter = fm.Height
	}
	v1After := uint64(0)
	if fm, err := v1.FrontierMomentum(); err == nil {
		v1After = fm.Height
	}
	fmt.Printf("  [S-4c] Post-halt restart check: ref1 alive=%v (h=%d), v1_1 alive=%v (h=%d) (haltEnf=%d).\n",
		refAlive, refAfter, v1Alive, v1After, haltEnf)

	if refAfter >= haltEnf || v1After >= haltEnf {
		c.RecordFinding("CRITICAL", phase, "S-4c Post-halt restart advanced past unknown spork height",
			fmt.Sprintf("haltEnf=%d ref1(alive=%v,h=%d) v1_1(alive=%v,h=%d)", haltEnf, refAlive, refAfter, v1Alive, v1After))
		return fmt.Errorf("%s: S-4c post-halt restart crossed haltEnf=%d", phase, haltEnf)
	}
	if refAlive && refAfter != expectedPreHalt {
		c.RecordFinding("HIGH", phase, "S-4c ref1 unexpected post-restart height",
			fmt.Sprintf("got=%d want=%d", refAfter, expectedPreHalt))
		return fmt.Errorf("%s: S-4c ref1 height=%d, want %d", phase, refAfter, expectedPreHalt)
	}
	if v1Alive && v1After != expectedPreHalt {
		c.RecordFinding("HIGH", phase, "S-4c v1_1 unexpected post-restart height",
			fmt.Sprintf("got=%d want=%d", v1After, expectedPreHalt))
		return fmt.Errorf("%s: S-4c v1_1 height=%d, want %d", phase, v1After, expectedPreHalt)
	}
	fmt.Println("  [OK] Unknown spork emergency halt & S-4c post-halt refusal verified identically!")
	c.StopAll()
	return nil
}
