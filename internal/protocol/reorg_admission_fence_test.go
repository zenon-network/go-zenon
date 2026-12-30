package protocol_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
)

// LUP-196 (#59): account-block admissions racing a failing momentum reorg.

// pausingSealVerifier accepts every seal, but parks the ReorgManager inside
// its reorg window (after rollback + partial side-chain import, before the
// failing momentum) when the side-chain momentum pauseHash is executed. With
// panicOnRelease set it panics once released (a crash inside the window).
type pausingSealVerifier struct {
	pauseHash      types.Hash
	panicOnRelease bool
	entered        chan struct{}
	release        chan struct{}
	once           sync.Once
	releaseOnce    sync.Once
}

// Release unparks the reorg (idempotent; also used as a failure-path cleanup).
func (v *pausingSealVerifier) Release() { v.releaseOnce.Do(func() { close(v.release) }) }

func newPausingSealVerifier(pause types.Hash) *pausingSealVerifier {
	return &pausingSealVerifier{
		pauseHash: pause,
		entered:   make(chan struct{}),
		release:   make(chan struct{}),
	}
}

func (v *pausingSealVerifier) VerifySeal(_ *chain.MomentumStore, m *nom.Momentum) error {
	if m != nil && m.Hash == v.pauseHash {
		v.once.Do(func() { close(v.entered) })
		<-v.release
		if v.panicOnRelease {
			panic("injected seal-verifier panic inside the reorg window")
		}
	}
	return nil
}

// joinWithin waits for wg (all goroutines touching env) so storage is never
// closed under a running worker; it reports workers still running after d and
// then keeps waiting (a hang surfaces as a -timeout stack dump, never as a
// use-after-close).
func joinWithin(t *testing.T, wg *sync.WaitGroup, d time.Duration, what string) {
	t.Helper()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Errorf("%s still running after %v", what, d)
		<-done
	}
}

// recvWithin reads one result from ch within d.
func recvWithin(t *testing.T, name string, ch <-chan error, d time.Duration) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(d):
		t.Fatalf("%s did not complete within %v", name, d)
		return nil
	}
}

// startPausedReorg starts rm.ApplyBatch(side) on a tracked goroutine and waits
// (bounded) until it parks inside its reorg window at the pausing verifier.
// Panics escaping ApplyBatch are recovered and reported on panicCh.
func startPausedReorg(t *testing.T, wg *sync.WaitGroup, rm *protocol.ReorgManager, seal *pausingSealVerifier, origin uint64, side []*nom.DetailedMomentum) (errCh chan error, panicCh chan any) {
	t.Helper()
	errCh = make(chan error, 1)
	panicCh = make(chan any, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			if r := recover(); r != nil {
				panicCh <- r
			}
		}()
		_, err := rm.ApplyBatch(context.Background(), makeNodeID(origin), side)
		errCh <- err
	}()
	select {
	case <-seal.entered:
	case err := <-errCh:
		t.Fatalf("reorg finished before reaching the pause point: %v", err)
	case r := <-panicCh:
		t.Fatalf("reorg panicked before reaching the pause point: %v", r)
	case <-time.After(20 * time.Second):
		t.Fatalf("reorg never reached the side-chain pause point")
	}
	return errCh, panicCh
}

func (*pausingSealVerifier) MaxReorgDepth(frontier, finalized uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontier, finalized)
}

// buildFailingSideChain forks at parent and builds 4 momentums whose third
// carries a corrupt ChangesHash, so the side chain imports 2 momentums (a real
// rollback + transient side-chain frontier) and then fails before surpassing a
// canonical frontier at parent.Height+3.
func buildFailingSideChain(t *testing.T, env *protoTestEnv, parent *nom.Momentum, tsStep uint64) []*nom.DetailedMomentum {
	t.Helper()
	side := buildForkChain(t, env.producer, env.params.ChainIdentifier(), parent, 4, tsStep)
	side[2].Momentum.ChangesHash[0] ^= 0xff
	side[2].Momentum.Hash = side[2].Momentum.ComputeHash()
	side[2].Momentum.Signature = ed25519.Sign(env.producer.priv, side[2].Momentum.Hash[:])
	side[3].Momentum.PreviousHash = side[2].Momentum.Hash
	side[3].Momentum.Hash = side[3].Momentum.ComputeHash()
	side[3].Momentum.Signature = ed25519.Sign(env.producer.priv, side[3].Momentum.Hash[:])
	return side
}

func fenceUserSend(t *testing.T, env *protoTestEnv, k pKey, to types.Address, height uint64, prev types.Hash, ma types.HashHeight) *nom.AccountBlock {
	t.Helper()
	return signPUserBlock(t, k, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         prev,
		Height:               height,
		MomentumAcknowledged: ma,
		Address:              k.addr,
		ToAddress:            to,
		Amount:               common.FromUint64(1),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	})
}

func inPool(ap *chain.AccountPool, blk *nom.AccountBlock) bool {
	for _, b := range ap.GetUncommittedAccountBlocksByAddress(blk.Address) {
		if b.Hash == blk.Hash {
			return true
		}
	}
	return false
}

func waitParked(t *testing.T, ap *chain.AccountPool, want int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for ap.AdmissionsWaitingOnReorg() < want {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d admitters parked on the reorg fence (have %d)", want, ap.AdmissionsWaitingOnReorg())
		}
		time.Sleep(time.Millisecond)
	}
}

func newFenceTestPM(t *testing.T, env *protoTestEnv) *protocol.ProtocolManager {
	t.Helper()
	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		HotCache:     env.hotCache,
		AccountPool:  env.ap,
		Supervisor:   env.sup,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewProtocolManager: %v", err)
	}
	return pm
}

func newFenceTestRM(t *testing.T, env *protoTestEnv, seal *pausingSealVerifier) *protocol.ReorgManager {
	t.Helper()
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		AccountPool:  env.ap,
		MomentumVM:   env.mvm,
		SealVerifier: seal,
		Params:       env.params,
		Clock:        env.clock,
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}
	return rm
}

// TestReorgAdmissionFenceFailedReorgNeverLosesOrTransientlyValidatesBlocks
// parks a failing side-chain reorg inside its window (canonical chain rolled
// back to 3 and side-chain momentum 4' committed) and races admissions
// through the production P2P/RPC path (ProtocolManager.AdmitAccountBlock) and
// a ticketed AccountPool admission whose validation straddles the window
// start. It proves:
//   - a block admitted before the window survives the failed-reorg restore;
//   - no admission can insert inside the window (it would be silently wiped);
//   - a block valid ONLY on the transient side-chain state is never admitted;
//   - a block valid on the canonical chain is validated after the restore
//     and admitted, i.e. every success is durable;
//   - a validation taken before the window but inserted inside it is
//     discarded and re-validated against the restored canonical chain.
func TestReorgAdmissionFenceFailedReorgNeverLosesOrTransientlyValidatesBlocks(t *testing.T) {
	alice, bob, carol := makePKey(80), makePKey(81), makePKey(82)
	dave, erin, frank := makePKey(83), makePKey(84), makePKey(85)
	env := newProtoTestEnv(t, []pKey{alice, bob, carol, dave, erin, frank})
	defer env.close()

	moms := []*nom.Momentum{env.genesis}
	for i := 0; i < 5; i++ {
		moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
	}
	canonFrontier := moms[5].Identifier()
	preHash, preHeight := env.mp.Hash(), env.mp.Height()
	pm := newFenceTestPM(t, env)
	ctx, cancel := context.WithCancel(context.Background())

	// Every goroutine below touches env: join them all (after unparking the
	// reorg and the staged admission) BEFORE env.close runs.
	var wg sync.WaitGroup
	var seal *pausingSealVerifier
	erinGo := make(chan struct{})
	var erinGoOnce sync.Once
	releaseErin := func() { erinGoOnce.Do(func() { close(erinGo) }) }
	defer func() {
		if seal != nil {
			seal.Release()
		}
		releaseErin()
		cancel()
		joinWithin(t, &wg, 30*time.Second, "reorg/admission goroutines")
	}()

	// (1) Admitted before the reorg window: MUST survive the failed restore.
	aliceBlk := fenceUserSend(t, env, alice, bob.addr, 1, types.ZeroHash, canonFrontier)
	if err := pm.AdmitAccountBlock(ctx, aliceBlk); err != nil {
		t.Fatalf("pre-window AdmitAccountBlock: %v", err)
	}

	side := buildFailingSideChain(t, env, moms[2], 13)
	seal = newPausingSealVerifier(side[1].Momentum.Hash)
	rm := newFenceTestRM(t, env, seal)

	// (5) Ticketed admission whose validation runs BEFORE the window and whose
	// insert lands INSIDE it.
	erinBlk := fenceUserSend(t, env, erin, bob.addr, 1, types.ZeroHash, canonFrontier)
	type attemptRec struct {
		frontier types.Hash
		admitErr error
	}
	var (
		erinAttempts []attemptRec
		erinErr      = make(chan error, 1)
		erinVal      = make(chan struct{})
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		erinErr <- env.ap.AdmitAccountBlockTransaction(ctx, func(admit chain.AdmitFunc) error {
			ms, rel := env.mp.GetFrontierMomentumStore()
			if ms == nil {
				return chain.ErrMomentumPoolClosed
			}
			defer rel()
			fm, err := ms.Frontier()
			if err != nil {
				return err
			}
			tx, err := env.sup.ApplyBlock(verifier.NewPoolContext(env.mp, env.ap, env.params), erinBlk, supervisor.ApplyOptions{
				StrictPoW:     true,
				External:      true,
				MomentumStore: ms,
				StoreLoader:   env.mp.GetMomentumStoreAt,
			})
			if err != nil {
				return err
			}
			if len(erinAttempts) == 0 {
				close(erinVal)
				<-erinGo
			}
			rec := attemptRec{frontier: fm.Hash}
			rec.admitErr = admit(tx, false, pow.MinResourcePrice, pow.MinResourcePrice)
			erinAttempts = append(erinAttempts, rec)
			return rec.admitErr
		})
	}()
	select {
	case <-erinVal:
	case err := <-erinErr:
		t.Fatalf("staged admission finished before validating: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatalf("staged admission never validated")
	}

	// Start the failing reorg and park it inside its window.
	reorgErr, reorgPanic := startPausedReorg(t, &wg, rm, seal, 5_900, side)
	if !env.ap.ReorgWindowOpen() {
		t.Fatalf("AccountPool reorg fence must be open while the side chain is imported")
	}
	if env.mp.Height() != 4 || env.mp.Hash() != side[0].Momentum.Hash {
		t.Fatalf("expected transient side-chain frontier 4'=%s, got (%d,%s)", side[0].Momentum.Hash, env.mp.Height(), env.mp.Hash())
	}

	// (2) A direct insert inside the window is refused (never "success then wiped").
	frankBlk := fenceUserSend(t, env, frank, bob.addr, 1, types.ZeroHash, canonFrontier)
	if err := env.ap.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: frankBlk}, false, 0, 0); !errors.Is(err, chain.ErrAccountPoolReorgInProgress) {
		t.Fatalf("in-window direct insert err = %v, want ErrAccountPoolReorgInProgress", err)
	}

	// (3) Valid ONLY against the transient side chain (acknowledges 4').
	carolBlk := fenceUserSend(t, env, carol, bob.addr, 1, types.ZeroHash, side[0].Momentum.Identifier())
	// (4) Valid ONLY against the canonical chain (acknowledges canonical 6).
	daveBlk := fenceUserSend(t, env, dave, bob.addr, 1, types.ZeroHash, canonFrontier)
	carolErr := make(chan error, 1)
	daveErr := make(chan error, 1)
	wg.Add(2)
	go func() { defer wg.Done(); carolErr <- pm.AdmitAccountBlock(ctx, carolBlk) }()
	go func() { defer wg.Done(); daveErr <- pm.AdmitAccountBlock(ctx, daveBlk) }()
	releaseErin() // erin's pre-window validation now tries to insert inside the window

	// carol + dave park before validating; erin's fenced insert is discarded
	// and its re-validation parks too.
	waitParked(t, env.ap, 3)
	for name, ch := range map[string]chan error{"carol": carolErr, "dave": daveErr, "erin": erinErr} {
		select {
		case err := <-ch:
			t.Fatalf("%s admission returned inside the reorg window: %v", name, err)
		default:
		}
	}
	for _, b := range []*nom.AccountBlock{carolBlk, daveBlk, erinBlk, frankBlk} {
		if inPool(env.ap, b) {
			t.Fatalf("block %s entered the pool inside the reorg window", b.Address)
		}
	}

	seal.Release()
	select {
	case err := <-reorgErr:
		if _, ok := protocol.IsSideChainRejected(err); !ok {
			t.Fatalf("expected *SideChainRejected from failing side chain, got %v", err)
		}
	case r := <-reorgPanic:
		t.Fatalf("reorg panicked: %v", r)
	case <-time.After(20 * time.Second):
		t.Fatalf("reorg did not finish after release")
	}
	if env.mp.Height() != preHeight || env.mp.Hash() != preHash {
		t.Fatalf("canonical frontier not restored: (%d,%s), want (%d,%s)", env.mp.Height(), env.mp.Hash(), preHeight, preHash)
	}

	errCarol := recvWithin(t, "carol admission", carolErr, 20*time.Second)
	errDave := recvWithin(t, "dave admission", daveErr, 20*time.Second)
	errErin := recvWithin(t, "erin admission", erinErr, 20*time.Second)

	if !inPool(env.ap, aliceBlk) {
		t.Fatalf("block admitted before the window was silently discarded by the failed-reorg restore")
	}
	if errCarol == nil || errors.Is(errCarol, chain.ErrAccountPoolReorgInProgress) || inPool(env.ap, carolBlk) {
		t.Fatalf("block valid only on transient side-chain state: err=%v inPool=%v; want a validation rejection after restore",
			errCarol, inPool(env.ap, carolBlk))
	}
	if errDave != nil || !inPool(env.ap, daveBlk) {
		t.Fatalf("canonical block admitted during the window: err=%v inPool=%v; want success and durable", errDave, inPool(env.ap, daveBlk))
	}
	if errErin != nil || !inPool(env.ap, erinBlk) {
		t.Fatalf("straddling admission: err=%v inPool=%v; want success after re-validation", errErin, inPool(env.ap, erinBlk))
	}
	if len(erinAttempts) != 2 ||
		!errors.Is(erinAttempts[0].admitErr, chain.ErrAccountPoolReorgInProgress) ||
		erinAttempts[1].admitErr != nil || erinAttempts[1].frontier != preHash {
		t.Fatalf("straddling admission attempts = %+v; want fenced insert then success re-validated at restored frontier %s",
			erinAttempts, preHash)
	}
	if inPool(env.ap, frankBlk) || env.ap.ReorgWindowOpen() || env.ap.AdmissionsWaitingOnReorg() != 0 {
		t.Fatalf("unexpected final fence state: frank=%v open=%v waiters=%d",
			inPool(env.ap, frankBlk), env.ap.ReorgWindowOpen(), env.ap.AdmissionsWaitingOnReorg())
	}
}

// TestReorgAdmissionFenceConcurrentAdmissionsDuringRepeatedFailedReorgs runs
// continuous P2P/RPC-path admissions from several accounts while failing
// side-chain reorgs repeatedly roll the canonical chain back and restore it.
// Every admission that returned success MUST remain in the pool, in order, and
// no admission may fail validation because it observed transient state.
func TestReorgAdmissionFenceConcurrentAdmissionsDuringRepeatedFailedReorgs(t *testing.T) {
	const (
		accounts = 5
		rounds   = 6
		maxH     = 40
	)
	keys := make([]pKey, accounts)
	funded := make([]pKey, 0, accounts+1)
	sink := makePKey(90)
	funded = append(funded, sink)
	for i := range keys {
		keys[i] = makePKey(byte(91 + i))
		funded = append(funded, keys[i])
	}
	env := newProtoTestEnv(t, funded)
	defer env.close()

	moms := []*nom.Momentum{env.genesis}
	for i := 0; i < 5; i++ {
		moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
	}
	canonFrontier := moms[5].Identifier()
	preHash, preHeight := env.mp.Hash(), env.mp.Height()
	pm := newFenceTestPM(t, env)

	var stop atomic.Bool
	var active atomic.Int64
	admitted := make([][]types.Hash, accounts)
	// wg tracks every goroutine touching env (admitters AND reorgs); the
	// deferred join runs after all deferred seal releases and before env.close.
	var wg sync.WaitGroup
	defer func() {
		stop.Store(true)
		joinWithin(t, &wg, 30*time.Second, "admitters/reorgs")
	}()
	for i := range keys {
		wg.Add(1)
		active.Add(1)
		go func(i int) {
			defer wg.Done()
			defer active.Add(-1)
			prev := types.ZeroHash
			for h := uint64(1); h <= maxH && !stop.Load(); {
				blk := fenceUserSend(t, env, keys[i], sink.addr, h, prev, canonFrontier)
				err := pm.AdmitAccountBlock(context.Background(), blk)
				switch {
				case err == nil:
					admitted[i] = append(admitted[i], blk.Hash)
					prev = blk.Hash
					h++
				case errors.Is(err, chain.ErrAccountPoolReorgInProgress):
					// Not admitted; retry the same block.
				default:
					t.Errorf("account %d height %d: admission failed (validated against transient state?): %v", i, h, err)
					return
				}
			}
		}(i)
	}

	parkedTotal := 0
	for r := 0; r < rounds && !t.Failed(); r++ {
		side := buildFailingSideChain(t, env, moms[2], uint64(13+r))
		seal := newPausingSealVerifier(side[1].Momentum.Hash)
		rm := newFenceTestRM(t, env, seal)
		defer seal.Release()
		reorgErr, reorgPanic := startPausedReorg(t, &wg, rm, seal, uint64(6_000+r), side)
		// Barrier: keep the window open until every still-active admitter is
		// provably parked on it (none can complete while it is open), so
		// every round overlaps all live admissions.
		deadline := time.Now().Add(20 * time.Second)
		for int64(env.ap.AdmissionsWaitingOnReorg()) < active.Load() {
			if time.Now().After(deadline) {
				t.Fatalf("round %d: only %d of %d active admitters parked on the reorg window", r, env.ap.AdmissionsWaitingOnReorg(), active.Load())
			}
			time.Sleep(100 * time.Microsecond)
		}
		parkedTotal += env.ap.AdmissionsWaitingOnReorg()
		seal.Release()
		select {
		case err := <-reorgErr:
			if _, ok := protocol.IsSideChainRejected(err); !ok {
				t.Fatalf("round %d: expected *SideChainRejected, got %v", r, err)
			}
		case p := <-reorgPanic:
			t.Fatalf("round %d: reorg panicked: %v", r, p)
		case <-time.After(20 * time.Second):
			t.Fatalf("round %d: reorg did not finish", r)
		}
		if env.mp.Height() != preHeight || env.mp.Hash() != preHash {
			t.Fatalf("round %d: canonical frontier not restored", r)
		}
	}
	stop.Store(true)
	joinWithin(t, &wg, 30*time.Second, "admitters")

	for i := range keys {
		got := env.ap.GetUncommittedAccountBlocksByAddress(keys[i].addr)
		if len(got) != len(admitted[i]) {
			t.Fatalf("account %d: pool holds %d blocks but %d admissions reported success", i, len(got), len(admitted[i]))
		}
		for j := range got {
			if got[j].Hash != admitted[i][j] {
				t.Fatalf("account %d: pool block %d = %s, admitted %s", i, j, got[j].Hash, admitted[i][j])
			}
		}
	}
	if parkedTotal == 0 {
		t.Fatalf("no admission ever overlapped a reorg window; the race was not exercised")
	}
	t.Logf("admissions parked across %d failed reorg windows: %d", rounds, parkedTotal)
}

// fencePeerSession is a client-side "eth"/61 session against pm.HandlePeer
// over an in-memory pipe.
type fencePeerSession struct {
	rw      *memMsgRW
	closeFn func()
	msgs    chan p2p.Msg
	handled chan error
}

func startFencePeerSession(t *testing.T, wg *sync.WaitGroup, env *protoTestEnv, pm *protocol.ProtocolManager, id uint64) *fencePeerSession {
	t.Helper()
	_, rwServer, peerRemote, rwClient, closePipe := newMemPipe(makeNodeID(id), makeNodeID(id+1))
	s := &fencePeerSession{rw: rwClient, closeFn: closePipe, msgs: make(chan p2p.Msg, 64), handled: make(chan error, 1)}
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.handled <- pm.HandlePeer(peerRemote, rwServer)
	}()
	go func() {
		defer wg.Done()
		defer close(s.msgs)
		for {
			m, err := rwClient.ReadMsg()
			if err != nil {
				return
			}
			s.msgs <- m
		}
	}()
	st := protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: 61,
		NetworkID:       uint32(env.params.ChainIdentifier()),
		TD:              1,
		CurrentBlock:    env.genesis.Hash,
		GenesisBlock:    env.genesis.Hash,
	})
	s.send(t, protocol.StatusMsg, st)
	s.expect(t, protocol.StatusMsg, 5*time.Second)
	return s
}

func (s *fencePeerSession) send(t *testing.T, code uint64, payload []byte) {
	t.Helper()
	if err := s.rw.WriteMsg(p2p.Msg{Code: code, Size: uint32(len(payload)), Payload: payload}); err != nil {
		t.Fatalf("client write msg 0x%x: %v", code, err)
	}
}

func (s *fencePeerSession) expect(t *testing.T, code uint64, d time.Duration) p2p.Msg {
	t.Helper()
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case m, ok := <-s.msgs:
			if !ok {
				t.Fatalf("session closed while waiting for msg 0x%x", code)
			}
			if m.Code == code {
				return m
			}
		case <-timer.C:
			t.Fatalf("no msg 0x%x from the peer read loop within %v", code, d)
		}
	}
}

// buildSideMomentumWithBlocks executes blocks on top of the canonical
// momentum parent and returns the signed side-chain momentum carrying them.
func buildSideMomentumWithBlocks(t *testing.T, env *protoTestEnv, parent *nom.Momentum, blocks []*nom.AccountBlock, tsStep uint64) *nom.DetailedMomentum {
	t.Helper()
	ms, rel, err := env.mp.GetMomentumStoreAt(parent.Identifier())
	if err != nil {
		t.Fatalf("GetMomentumStoreAt(%d): %v", parent.Height, err)
	}
	content := make([]types.AccountHeader, len(blocks))
	for i, b := range blocks {
		content[i] = b.Header()
	}
	tx, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{
		Momentum: &nom.Momentum{
			Version:         1,
			ChainIdentifier: env.params.ChainIdentifier(),
			PreviousHash:    parent.Hash,
			Height:          parent.Height + 1,
			TimestampUnix:   parent.TimestampUnix + tsStep,
			Content:         content,
			PublicKey:       append([]byte(nil), env.producer.pub...),
		},
		AccountBlocks: blocks,
	}, supervisor.ApplyMomentumOptions{
		BuildChangesHash: true,
		SkipHeaderVerify: true,
		NowUnix:          uint64(env.clock.Now().Unix()),
		StoreLoader:      env.mp.GetMomentumStoreAt,
	})
	rel()
	if err != nil {
		t.Fatalf("ApplyMomentum side %d: %v", parent.Height+1, err)
	}
	m := tx.Detailed.Momentum
	m.Hash = m.ComputeHash()
	m.Signature = ed25519.Sign(env.producer.priv, m.Hash[:])
	out := &nom.DetailedMomentum{Momentum: m, AccountBlocks: tx.Detailed.AccountBlocks}
	if len(out.AccountBlocks) == 0 {
		out.AccountBlocks = blocks
	}
	return out
}

func waitInPool(t *testing.T, ap *chain.AccountPool, blk *nom.AccountBlock, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !inPool(ap, blk) {
		if time.Now().After(deadline) {
			t.Fatalf("block %s (h=%d) never admitted", blk.Address, blk.Height)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestReorgAdmissionFenceTxMsgReaderNeverStallsAndFiltersUnderTicket drives
// gossiped TxMsg through ProtocolManager.HandlePeer while a failing reorg is
// parked inside its window, with the transient side chain having committed a
// block X that the canonical chain never contains. It proves:
//   - the peer read loop never parks on the fence: a GetBlocksMsg sent right
//     after the TxMsg is answered while the reorg window is still open;
//   - the TxMsg tail is handed to the peer's deferred admission worker, which
//     parks instead of the read loop;
//   - the spec/08 "already committed" gossip filter is evaluated under the
//     admission ticket: X, committed only on the losing side chain, is NOT
//     skipped but re-evaluated against the restored canonical chain and
//     admitted, as is a canonical-only block Y from the same message;
//   - a peer disconnect releases a parked deferred worker immediately.
func TestReorgAdmissionFenceTxMsgReaderNeverStallsAndFiltersUnderTicket(t *testing.T) {
	alice, bob, carol := makePKey(110), makePKey(111), makePKey(112)
	env := newProtoTestEnv(t, []pKey{alice, bob, carol})
	defer env.close()

	moms := []*nom.Momentum{env.genesis}
	for i := 0; i < 5; i++ {
		moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
	}
	canonFrontier := moms[5].Identifier()
	preHash, preHeight := env.mp.Hash(), env.mp.Height()

	pm := newFenceTestPM(t, env)
	if err := pm.Start(context.Background()); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}
	var wg sync.WaitGroup
	var seal *pausingSealVerifier
	var sess *fencePeerSession
	defer func() {
		if seal != nil {
			seal.Release()
		}
		if sess != nil {
			sess.closeFn()
		}
		joinWithin(t, &wg, 30*time.Second, "peer session / reorg goroutines")
		pm.Stop()
	}()
	sess = startFencePeerSession(t, &wg, env, pm, 7_000)

	// X: valid at fork parent 3 AND on the canonical chain (acks height 3),
	// committed transiently by side momentum 4'. Y: canonical-only (acks 6).
	xBlk := fenceUserSend(t, env, alice, bob.addr, 1, types.ZeroHash, moms[2].Identifier())
	yBlk := fenceUserSend(t, env, carol, bob.addr, 1, types.ZeroHash, canonFrontier)
	s4 := buildSideMomentumWithBlocks(t, env, moms[2], []*nom.AccountBlock{xBlk}, 13)
	rest := buildForkChain(t, env.producer, env.params.ChainIdentifier(), s4.Momentum, 3, 13)
	rest[1].Momentum.ChangesHash[0] ^= 0xff // 6' fails
	rest[1].Momentum.Hash = rest[1].Momentum.ComputeHash()
	rest[1].Momentum.Signature = ed25519.Sign(env.producer.priv, rest[1].Momentum.Hash[:])
	rest[2].Momentum.PreviousHash = rest[1].Momentum.Hash
	rest[2].Momentum.Hash = rest[2].Momentum.ComputeHash()
	rest[2].Momentum.Signature = ed25519.Sign(env.producer.priv, rest[2].Momentum.Hash[:])
	side := append([]*nom.DetailedMomentum{s4}, rest...)

	seal = newPausingSealVerifier(rest[0].Momentum.Hash) // park after 4'(X) committed
	rm := newFenceTestRM(t, env, seal)
	reorgErr, reorgPanic := startPausedReorg(t, &wg, rm, seal, 7_100, side)

	ms, rel := env.mp.GetFrontierMomentumStore()
	hdr, hErr := ms.GetAccountHeaderByHash(xBlk.Hash)
	rel()
	if hErr != nil || hdr == nil || env.mp.Height() != 4 {
		t.Fatalf("expected X committed on the transient side chain at 4' (height=%d, hdr=%v, err=%v)", env.mp.Height(), hdr, hErr)
	}

	txPayload, err := protocol.EncodeTxMsg([]*nom.AccountBlock{xBlk, yBlk})
	if err != nil {
		t.Fatalf("EncodeTxMsg: %v", err)
	}
	getBlocks, err := protocol.EncodeHashListMsg([]types.Hash{moms[1].Hash})
	if err != nil {
		t.Fatalf("EncodeHashListMsg: %v", err)
	}
	sess.send(t, protocol.TxMsg, txPayload)
	sess.send(t, protocol.GetBlocksMsg, getBlocks)
	// The read loop answers the sync request while the window is still open.
	sess.expect(t, protocol.BlocksMsg, 3*time.Second)
	if !env.ap.ReorgWindowOpen() {
		t.Fatalf("reorg window closed before the read-loop liveness check completed")
	}
	waitParked(t, env.ap, 1) // the deferred worker (not the read loop) parks
	if inPool(env.ap, xBlk) || inPool(env.ap, yBlk) {
		t.Fatalf("gossiped block entered the pool inside the reorg window")
	}

	seal.Release()
	select {
	case err := <-reorgErr:
		if _, ok := protocol.IsSideChainRejected(err); !ok {
			t.Fatalf("expected *SideChainRejected from failing side chain, got %v", err)
		}
	case r := <-reorgPanic:
		t.Fatalf("reorg panicked: %v", r)
	case <-time.After(20 * time.Second):
		t.Fatalf("reorg did not finish after release")
	}
	if env.mp.Height() != preHeight || env.mp.Hash() != preHash {
		t.Fatalf("canonical frontier not restored")
	}
	waitInPool(t, env.ap, xBlk, 10*time.Second)
	waitInPool(t, env.ap, yBlk, 10*time.Second)

	// Disconnect releases a deferred worker parked on a (still open) window.
	snap := env.ap.BeginReorgWindow()
	zBlk := fenceUserSend(t, env, carol, bob.addr, 2, yBlk.Hash, canonFrontier)
	zPayload, err := protocol.EncodeTxMsg([]*nom.AccountBlock{zBlk})
	if err != nil {
		t.Fatalf("EncodeTxMsg: %v", err)
	}
	sess.send(t, protocol.TxMsg, zPayload)
	waitParked(t, env.ap, 1)
	start := time.Now()
	sess.closeFn()
	select {
	case <-sess.handled:
	case <-time.After(chain.MaxAdmissionReorgWait):
		t.Fatalf("HandlePeer did not return after disconnect while its deferred worker was parked")
	}
	if el := time.Since(start); el >= chain.MaxAdmissionReorgWait/2 {
		t.Fatalf("disconnect took %v to release the parked deferred worker", el)
	}
	if n := env.ap.AdmissionsWaitingOnReorg(); n != 0 {
		t.Fatalf("waiters after disconnect = %d, want 0", n)
	}
	env.ap.EndReorgWindow(snap)
	time.Sleep(20 * time.Millisecond)
	if inPool(env.ap, zBlk) {
		t.Fatalf("block deferred by a disconnected peer was admitted after its session ended")
	}
}

// TestReorgAdmissionFenceRestoreFailurePoisonsAdmissions makes the canonical
// restore of a failing reorg fail (the MomentumPool is closed while the reorg
// is parked in its window) with an admission already parked on the fence: the
// admission must be woken with the terminal halted error, and nothing may be
// admitted afterwards, instead of reopening admission on a partially restored
// chain.
func TestReorgAdmissionFenceRestoreFailurePoisonsAdmissions(t *testing.T) {
	alice, bob := makePKey(120), makePKey(121)
	env := newProtoTestEnv(t, []pKey{alice, bob})
	defer env.close()

	moms := []*nom.Momentum{env.genesis}
	for i := 0; i < 5; i++ {
		moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
	}
	canonFrontier := moms[5].Identifier()
	pm := newFenceTestPM(t, env)

	var wg sync.WaitGroup
	side := buildFailingSideChain(t, env, moms[2], 13)
	seal := newPausingSealVerifier(side[1].Momentum.Hash)
	defer func() {
		seal.Release()
		joinWithin(t, &wg, 30*time.Second, "reorg/admission goroutines")
	}()
	rm := newFenceTestRM(t, env, seal)
	reorgErr, reorgPanic := startPausedReorg(t, &wg, rm, seal, 7_200, side)

	parkedBlk := fenceUserSend(t, env, alice, bob.addr, 1, types.ZeroHash, canonFrontier)
	parkedErr := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		parkedErr <- pm.AdmitAccountBlock(context.Background(), parkedBlk)
	}()
	waitParked(t, env.ap, 1)

	// Canonical restore will fail: the pool is closed under the parked reorg.
	if err := env.mp.Close(); err != nil {
		t.Fatalf("MomentumPool.Close: %v", err)
	}
	seal.Release()

	var fatal error
	select {
	case fatal = <-reorgErr:
	case r := <-reorgPanic:
		fatal = fmt.Errorf("panic: %v", r)
	case <-time.After(20 * time.Second):
		t.Fatalf("reorg did not finish after release")
	}
	if !errors.Is(fatal, chain.ErrCanonicalStateUncertain) {
		t.Fatalf("reorg err = %v, want ErrCanonicalStateUncertain (failed canonical restore)", fatal)
	}

	isHalted := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, chain.ErrAccountPoolAdmissionHalted) || !errors.Is(err, chain.ErrCanonicalStateUncertain) ||
			errors.Is(err, chain.ErrAccountPoolReorgInProgress) {
			t.Fatalf("%s err = %v, want terminal ErrAccountPoolAdmissionHalted + ErrCanonicalStateUncertain", name, err)
		}
	}
	isHalted("parked admission", recvWithin(t, "parked admission", parkedErr, 10*time.Second))
	isHalted("AdmissionHaltedError", env.ap.AdmissionHaltedError())
	if env.ap.ReorgWindowOpen() || env.ap.AdmissionsWaitingOnReorg() != 0 || inPool(env.ap, parkedBlk) {
		t.Fatalf("unexpected fence state after failed restore: open=%v waiters=%d inPool=%v",
			env.ap.ReorgWindowOpen(), env.ap.AdmissionsWaitingOnReorg(), inPool(env.ap, parkedBlk))
	}
	isHalted("later admission", pm.AdmitAccountBlock(context.Background(), parkedBlk))
	_, err := env.ap.AwaitAdmissionTicket(context.Background())
	isHalted("later ticket", err)
}

// TestReorgAdmissionFencePanicInsideWindowPoisonsAdmissions panics inside the
// reorg window after the canonical chain was rolled back and a side-chain
// momentum committed, with an admission already parked on the fence. The
// panic must propagate (after L1 is released) and the fence must be poisoned
// rather than reopened on the partially reorganized chain.
func TestReorgAdmissionFencePanicInsideWindowPoisonsAdmissions(t *testing.T) {
	alice, bob := makePKey(130), makePKey(131)
	env := newProtoTestEnv(t, []pKey{alice, bob})
	defer env.close()

	moms := []*nom.Momentum{env.genesis}
	for i := 0; i < 5; i++ {
		moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
	}
	canonFrontier := moms[5].Identifier()
	pm := newFenceTestPM(t, env)

	var wg sync.WaitGroup
	side := buildFailingSideChain(t, env, moms[2], 13)
	seal := newPausingSealVerifier(side[1].Momentum.Hash)
	seal.panicOnRelease = true
	defer func() {
		seal.Release()
		joinWithin(t, &wg, 30*time.Second, "reorg/admission goroutines")
	}()
	rm := newFenceTestRM(t, env, seal)
	reorgErr, reorgPanic := startPausedReorg(t, &wg, rm, seal, 7_300, side)

	parkedBlk := fenceUserSend(t, env, alice, bob.addr, 1, types.ZeroHash, canonFrontier)
	parkedErr := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		parkedErr <- pm.AdmitAccountBlock(context.Background(), parkedBlk)
	}()
	waitParked(t, env.ap, 1)
	seal.Release()

	select {
	case r := <-reorgPanic:
		if !strings.Contains(fmt.Sprint(r), "injected seal-verifier panic") {
			t.Fatalf("unexpected panic value: %v", r)
		}
	case err := <-reorgErr:
		t.Fatalf("reorg returned %v; want the injected panic to propagate", err)
	case <-time.After(20 * time.Second):
		t.Fatalf("reorg did not finish after release")
	}

	// L1 was released despite the panic.
	l1 := make(chan struct{})
	go func() {
		env.mp.AcquireInsert()
		env.mp.ReleaseInsert()
		close(l1)
	}()
	select {
	case <-l1:
	case <-time.After(5 * time.Second):
		t.Fatalf("L1 still held after the reorg panicked")
	}

	err := recvWithin(t, "parked admission", parkedErr, 10*time.Second)
	if !errors.Is(err, chain.ErrAccountPoolAdmissionHalted) || !errors.Is(err, chain.ErrCanonicalStateUncertain) {
		t.Fatalf("parked admission err = %v, want terminal halted error after an in-window panic", err)
	}
	if inPool(env.ap, parkedBlk) || env.ap.ReorgWindowOpen() || env.ap.AdmissionsWaitingOnReorg() != 0 {
		t.Fatalf("unexpected fence state after in-window panic")
	}
	if err := pm.AdmitAccountBlock(context.Background(), parkedBlk); !errors.Is(err, chain.ErrAccountPoolAdmissionHalted) {
		t.Fatalf("admission after in-window panic err = %v, want ErrAccountPoolAdmissionHalted", err)
	}
}
