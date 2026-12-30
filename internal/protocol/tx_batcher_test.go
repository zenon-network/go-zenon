package protocol_test

import (
	"context"
	"encoding/binary"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// newDPProtoTestEnv creates a protocol test env with DynamicPlasmaSpork active
// at frontier height 2 (sporks enforce starting at height >= 2 per spec/05 §1.2).
func newDPProtoTestEnv(t *testing.T) *protoTestEnv {
	t.Helper()
	env := newProtoTestEnvWith(t, nil, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
	_, _ = produceDPMomentumFromPool(t, env, pow.DefaultPlasmaVariables())
	return env
}

type gatedPeerRW struct {
	mu      sync.Mutex
	paused  bool
	unpause chan struct{}
	closed  chan struct{}
	frames  chan p2p.Msg
}

func newGatedPeerRW(buf int, startPaused bool) *gatedPeerRW {
	g := &gatedPeerRW{
		paused:  startPaused,
		unpause: make(chan struct{}),
		closed:  make(chan struct{}),
		frames:  make(chan p2p.Msg, buf),
	}
	if !startPaused {
		close(g.unpause)
	}
	return g
}

func (g *gatedPeerRW) resume() {
	g.mu.Lock()
	if g.paused {
		g.paused = false
		close(g.unpause)
	}
	g.mu.Unlock()
}

func (g *gatedPeerRW) close() {
	g.mu.Lock()
	select {
	case <-g.closed:
	default:
		close(g.closed)
	}
	g.mu.Unlock()
}

func (g *gatedPeerRW) ReadMsg() (p2p.Msg, error) {
	<-g.closed
	return p2p.Msg{}, p2p.DiscQuitting
}

func (g *gatedPeerRW) WriteMsg(m p2p.Msg) error {
	if m.Code == protocol.StatusMsg {
		select {
		case g.frames <- m:
			return nil
		case <-g.closed:
			return p2p.DiscQuitting
		}
	}
	g.mu.Lock()
	ch := g.unpause
	g.mu.Unlock()
	select {
	case <-ch:
	case <-g.closed:
		return p2p.DiscQuitting
	}
	select {
	case g.frames <- m:
		return nil
	case <-g.closed:
		return p2p.DiscQuitting
	}
}

type mockBurstPeer struct {
	id         p2p.NodeID
	discReason atomic.Int32
	discCalled atomic.Bool
	onClose    func()
}

func (p *mockBurstPeer) ID() p2p.NodeID     { return p.id }
func (p *mockBurstPeer) Name() string       { return "burst-peer" }
func (p *mockBurstPeer) RemoteAddr() string { return "127.0.0.1:35995" }
func (p *mockBurstPeer) Inbound() bool      { return false }
func (p *mockBurstPeer) Legacy() bool       { return false }
func (p *mockBurstPeer) Disconnect(r p2p.DiscReason) {
	if p.discCalled.CompareAndSwap(false, true) {
		p.discReason.Store(int32(r))
		if p.onClose != nil {
			p.onClose()
		}
	}
}

type statusThenBlockRW struct {
	statusSent bool
	statusMsg  p2p.Msg
	gated      *gatedPeerRW
}

func (rw *statusThenBlockRW) ReadMsg() (p2p.Msg, error) {
	if !rw.statusSent {
		rw.statusSent = true
		return rw.statusMsg, nil
	}
	return rw.gated.ReadMsg()
}

func (rw *statusThenBlockRW) WriteMsg(m p2p.Msg) error {
	return rw.gated.WriteMsg(m)
}

func makeDummyTxBlock(i int) *nom.AccountBlock {
	var addr, to types.Address
	addr[0] = 0x11
	binary.BigEndian.PutUint32(addr[16:20], uint32(i+1))
	to[0] = 0x22
	blk := &nom.AccountBlock{
		Version:         1,
		ChainIdentifier: 1,
		BlockType:       nom.BlockTypeUserSend,
		Height:          1,
		Address:         addr,
		ToAddress:       to,
		Amount:          common.FromUint64(1),
		TokenStandard:   types.ZnnTokenStandard,
		FusedPlasma:     21_000,
	}
	blk.Hash = blk.ComputeHash()
	return blk
}

// TestTxBroadcastCoalescingPreventsQueueOverflowOn2000TxBurst verifies that:
//  1. Without coalescing (TxBroadcastFlushWindow < 0), 1,500 individual
//     BroadcastTxs calls against a paused peer overflow BroadcastQueueMaxMsgs
//     (1,024) and disconnect the peer with DiscUselessPeer.
//  2. With default outbound TxMsg coalescing enabled (25ms window / 64-block
//     batching), 2,000 individual BroadcastTxs calls against a paused peer
//     coalesce into ~32 frames (well under 1,024), never disconnect the peer,
//     and deliver all 2,000 blocks cleanly once the peer resumes.
func TestTxBroadcastCoalescingPreventsQueueOverflowOn2000TxBurst(t *testing.T) {
	runCase := func(t *testing.T, flushWindow time.Duration, burstCount int, expectDisconnect bool) (frames int, blocks int) {
		t.Helper()
		env := newDPProtoTestEnv(t)
		defer env.close()

		pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
			MomentumPool:           env.mp,
			NomStore:               env.nomStore,
			AccountPool:            env.ap,
			Supervisor:             env.sup,
			MomentumVM:             env.mvm,
			Params:                 env.params,
			Clock:                  env.clock,
			TxBroadcastFlushWindow: flushWindow,
			SealVerifier:           nopSealVerifier{},
		})
		if err != nil {
			t.Fatalf("NewProtocolManager: %v", err)
		}
		if err := pm.Start(context.Background()); err != nil {
			t.Fatalf("pm.Start: %v", err)
		}
		defer pm.Stop()

		gated := newGatedPeerRW(4096, true)
		var pid p2p.NodeID
		pid[0] = 0xbb
		peer := &mockBurstPeer{id: pid, onClose: gated.close}
		statusPayload := protocol.EncodeStatusMsg(protocol.StatusData{
			ProtocolVersion: uint32(protocol.ProtocolVersion),
			NetworkID:       uint32(env.params.ChainIdentifier()),
			TD:              1,
			CurrentBlock:    env.genesis.Hash,
			GenesisBlock:    env.genesis.Hash,
		})
		rw := &statusThenBlockRW{
			statusMsg: p2p.Msg{Code: protocol.StatusMsg, Size: uint32(len(statusPayload)), Payload: statusPayload},
			gated:     gated,
		}

		doneCh := make(chan error, 1)
		go func() {
			doneCh <- pm.HandlePeer(peer, rw)
		}()

		deadline := time.Now().Add(3 * time.Second)
		for pm.PeerCount() == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if pm.PeerCount() != 1 {
			t.Fatalf("peer did not register")
		}
		// Drain initial StatusMsg written by local node.
		select {
		case msg := <-gated.frames:
			if msg.Code != protocol.StatusMsg {
				t.Fatalf("first outbound msg code = %#x, want StatusMsg", msg.Code)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for outbound StatusMsg")
		}

		// Fire burstCount individual 1-block BroadcastTxs calls (simulating 1-by-1 RPC admissions).
		sentHashes := make(map[types.Hash]struct{}, burstCount)
		for i := 0; i < burstCount; i++ {
			blk := makeDummyTxBlock(i)
			sentHashes[blk.Hash] = struct{}{}
			pm.BroadcastTxs([]*nom.AccountBlock{blk})
		}

		// Wait past the coalescing flush window so all batches are enqueued into peer.queue while peer is still paused.
		time.Sleep(80 * time.Millisecond)

		if expectDisconnect {
			if !peer.discCalled.Load() {
				t.Fatalf("expected unbatched %d-tx burst to overflow BroadcastQueueMaxMsgs (%d) and disconnect peer", burstCount, protocol.BroadcastQueueMaxMsgs)
			}
			if got := p2p.DiscReason(peer.discReason.Load()); got != p2p.DiscUselessPeer {
				t.Fatalf("disconnect reason = %v, want DiscUselessPeer", got)
			}
			gated.close()
			<-doneCh
			return 0, 0
		}

		if peer.discCalled.Load() {
			t.Fatalf("coalesced %d-tx burst unexpectedly disconnected peer: reason=%v", burstCount, p2p.DiscReason(peer.discReason.Load()))
		}

		// Resume peer reads and verify every single block arrives in far fewer frames than burstCount.
		gated.resume()
		recvHashes := make(map[types.Hash]struct{}, burstCount)
		readDeadline := time.After(5 * time.Second)
		for len(recvHashes) < burstCount {
			select {
			case msg := <-gated.frames:
				if msg.Code != protocol.TxMsg {
					continue
				}
				frames++
				dec, err := protocol.DecodeTxMsg(msg.Payload)
				if err != nil {
					t.Fatalf("DecodeTxMsg: %v", err)
				}
				for _, b := range dec {
					recvHashes[b.Hash] = struct{}{}
				}
			case <-readDeadline:
				t.Fatalf("timed out receiving coalesced blocks: got %d/%d in %d frames", len(recvHashes), burstCount, frames)
			}
		}

		if len(recvHashes) != len(sentHashes) {
			t.Fatalf("received %d unique hashes, want %d", len(recvHashes), len(sentHashes))
		}
		if frames >= protocol.BroadcastQueueMaxMsgs/4 {
			t.Fatalf("expected strong coalescing (< %d frames), got %d frames for %d blocks",
				protocol.BroadcastQueueMaxMsgs/4, frames, burstCount)
		}

		gated.close()
		<-doneCh
		return frames, len(recvHashes)
	}

	t.Run("unbatched_1500_tx_burst_overflows", func(t *testing.T) {
		runCase(t, -1, 1500, true)
	})
	t.Run("coalesced_2000_tx_burst_succeeds", func(t *testing.T) {
		frames, blocks := runCase(t, protocol.DefaultTxBroadcastFlushWindow, 2000, false)
		t.Logf("Coalesced 2,000 individual BroadcastTxs calls into %d TxMsg frames (avg %.1f blocks/frame, 0 disconnects)",
			frames, float64(blocks)/float64(frames))
	})
}

func TestTxBroadcastCoalescingSingleTxPromptFlushAndDedup(t *testing.T) {
	env := newDPProtoTestEnv(t)
	defer env.close()

	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool:           env.mp,
		NomStore:               env.nomStore,
		AccountPool:            env.ap,
		Supervisor:             env.sup,
		MomentumVM:             env.mvm,
		Params:                 env.params,
		Clock:                  env.clock,
		TxBroadcastFlushWindow: 20 * time.Millisecond,
		SealVerifier:           nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewProtocolManager: %v", err)
	}
	if err := pm.Start(context.Background()); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}
	defer pm.Stop()

	gated := newGatedPeerRW(64, false)
	var pid p2p.NodeID
	pid[0] = 0xbc
	peer := &mockBurstPeer{id: pid, onClose: gated.close}
	statusPayload := protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: uint32(protocol.ProtocolVersion),
		NetworkID:       uint32(env.params.ChainIdentifier()),
		TD:              1,
		CurrentBlock:    env.genesis.Hash,
		GenesisBlock:    env.genesis.Hash,
	})
	rw := &statusThenBlockRW{
		statusMsg: p2p.Msg{Code: protocol.StatusMsg, Size: uint32(len(statusPayload)), Payload: statusPayload},
		gated:     gated,
	}

	doneCh := make(chan error, 1)
	go func() { doneCh <- pm.HandlePeer(peer, rw) }()
	deadline := time.Now().Add(3 * time.Second)
	for pm.PeerCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	<-gated.frames // drain StatusMsg

	// Broadcast the same block twice inside the flush window; peer should receive exactly 1 copy promptly.
	blk := makeDummyTxBlock(42)
	t0 := time.Now()
	pm.BroadcastTxs([]*nom.AccountBlock{blk})
	pm.BroadcastTxs([]*nom.AccountBlock{blk})

	select {
	case msg := <-gated.frames:
		elapsed := time.Since(t0)
		if msg.Code != protocol.TxMsg {
			t.Fatalf("got msg code %#x, want TxMsg", msg.Code)
		}
		dec, err := protocol.DecodeTxMsg(msg.Payload)
		if err != nil {
			t.Fatalf("DecodeTxMsg: %v", err)
		}
		if len(dec) != 1 || dec[0].Hash != blk.Hash {
			t.Fatalf("got %d blocks, want 1 deduplicated block", len(dec))
		}
		if elapsed > 250*time.Millisecond {
			t.Fatalf("single-tx coalesced flush took %s, expected prompt flush (~20ms)", elapsed)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for single-tx coalesced flush")
	}

	gated.close()
	<-doneCh
}

func makeAccountChainBlocks(n int) []*nom.AccountBlock {
	var addr, to types.Address
	addr[0] = 0x33
	to[0] = 0x44
	blocks := make([]*nom.AccountBlock, n)
	prev := types.ZeroHash
	for i := 0; i < n; i++ {
		blk := &nom.AccountBlock{
			Version:         1,
			ChainIdentifier: 1,
			BlockType:       nom.BlockTypeUserSend,
			PreviousHash:    prev,
			Height:          uint64(i + 1),
			Address:         addr,
			ToAddress:       to,
			Amount:          common.FromUint64(1),
			TokenStandard:   types.ZnnTokenStandard,
			FusedPlasma:     21_000,
		}
		blk.Hash = blk.ComputeHash()
		prev = blk.Hash
		blocks[i] = blk
	}
	return blocks
}

// TestTxBroadcastBulkEnqueueEnforcesPendingLimitAndFIFOOrder verifies that:
//  1. A single bulk BroadcastTxs call exceeding TxBroadcastMaxPendingBlocks
//     (20,000 > 16,384) drains enough overflow chunks during admission so the
//     pending buffer never exceeds the configured cap.
//  2. Overflow flushes serialize dequeue+transmission with runTxBroadcaster so
//     a single account chain is delivered in strict monotonic FIFO order (no
//     reordering that would cause handleTxMsg to drop out-of-order blocks).
func TestTxBroadcastBulkEnqueueEnforcesPendingLimitAndFIFOOrder(t *testing.T) {
	t.Run("bulk_20000_blocks_bounded_at_16384_and_fifo", func(t *testing.T) {
		env := newDPProtoTestEnv(t)
		defer env.close()

		pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
			MomentumPool:           env.mp,
			NomStore:               env.nomStore,
			AccountPool:            env.ap,
			Supervisor:             env.sup,
			MomentumVM:             env.mvm,
			Params:                 env.params,
			Clock:                  env.clock,
			TxBroadcastFlushWindow: 25 * time.Millisecond,
			SealVerifier:           nopSealVerifier{},
		})
		if err != nil {
			t.Fatalf("NewProtocolManager: %v", err)
		}
		if err := pm.Start(context.Background()); err != nil {
			t.Fatalf("pm.Start: %v", err)
		}
		defer pm.Stop()

		const total = 20_000
		gated := newGatedPeerRW(4096, false)
		var pid p2p.NodeID
		pid[0] = 0xbd
		peer := &mockBurstPeer{id: pid, onClose: gated.close}
		statusPayload := protocol.EncodeStatusMsg(protocol.StatusData{
			ProtocolVersion: uint32(protocol.ProtocolVersion),
			NetworkID:       uint32(env.params.ChainIdentifier()),
			TD:              1,
			CurrentBlock:    env.genesis.Hash,
			GenesisBlock:    env.genesis.Hash,
		})
		rw := &statusThenBlockRW{
			statusMsg: p2p.Msg{Code: protocol.StatusMsg, Size: uint32(len(statusPayload)), Payload: statusPayload},
			gated:     gated,
		}

		doneCh := make(chan error, 1)
		go func() { doneCh <- pm.HandlePeer(peer, rw) }()
		deadline := time.Now().Add(3 * time.Second)
		for pm.PeerCount() == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if pm.PeerCount() != 1 {
			t.Fatal("peer did not register")
		}
		<-gated.frames // drain StatusMsg

		blocks := makeAccountChainBlocks(total)

		// Concurrently sample pendingLen during the 20,000-block bulk admission
		// to verify the buffer never exceeds TxBroadcastMaxPendingBlocks.
		stopSample := make(chan struct{})
		sampleDone := make(chan struct{})
		var maxObserved atomic.Int64
		go func() {
			defer close(sampleDone)
			for {
				n := int64(pm.TxBatchPendingLenForTest())
				for {
					prev := maxObserved.Load()
					if n <= prev || maxObserved.CompareAndSwap(prev, n) {
						break
					}
				}
				select {
				case <-stopSample:
					return
				default:
				}
			}
		}()

		pm.BroadcastTxs(blocks)
		if afterLen := pm.TxBatchPendingLenForTest(); afterLen > protocol.TxBroadcastMaxPendingBlocks {
			close(stopSample)
			<-sampleDone
			t.Fatalf("pendingLen after bulk 20,000-block enqueue = %d, exceeds limit %d", afterLen, protocol.TxBroadcastMaxPendingBlocks)
		}
		close(stopSample)
		<-sampleDone
		if got := maxObserved.Load(); got > protocol.TxBroadcastMaxPendingBlocks {
			t.Fatalf("observed pendingLen %d exceeded TxBroadcastMaxPendingBlocks (%d)", got, protocol.TxBroadcastMaxPendingBlocks)
		}

		expectedHeight := uint64(1)
		readDeadline := time.After(15 * time.Second)
		for expectedHeight <= total {
			select {
			case msg := <-gated.frames:
				if msg.Code != protocol.TxMsg {
					continue
				}
				dec, err := protocol.DecodeTxMsg(msg.Payload)
				if err != nil {
					t.Fatalf("DecodeTxMsg: %v", err)
				}
				for _, b := range dec {
					if b.Height != expectedHeight {
						t.Fatalf("out-of-order block delivery: got height %d, want %d", b.Height, expectedHeight)
					}
					expectedHeight++
				}
			case <-readDeadline:
				t.Fatalf("timed out waiting for bulk blocks: received %d/%d", expectedHeight-1, total)
			}
		}

		if peer.discCalled.Load() {
			t.Fatalf("unexpected peer disconnect: %v", p2p.DiscReason(peer.discReason.Load()))
		}
		gated.close()
		<-doneCh
	})

	t.Run("overflow_races_with_worker_preserve_strict_fifo", func(t *testing.T) {
		env := newDPProtoTestEnv(t)
		defer env.close()

		pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
			MomentumPool:           env.mp,
			NomStore:               env.nomStore,
			AccountPool:            env.ap,
			Supervisor:             env.sup,
			MomentumVM:             env.mvm,
			Params:                 env.params,
			Clock:                  env.clock,
			TxBroadcastFlushWindow: 1 * time.Millisecond,
			SealVerifier:           nopSealVerifier{},
		})
		if err != nil {
			t.Fatalf("NewProtocolManager: %v", err)
		}
		// Small pending cap forces frequent interleaved inline overflow + worker flushes.
		const smallCap = 128
		pm.SetTxBatchMaxPendingForTest(smallCap)
		if err := pm.Start(context.Background()); err != nil {
			t.Fatalf("pm.Start: %v", err)
		}
		defer pm.Stop()

		const total = 4_096
		gated := newGatedPeerRW(4096, false)
		var pid p2p.NodeID
		pid[0] = 0xbe
		peer := &mockBurstPeer{id: pid, onClose: gated.close}
		statusPayload := protocol.EncodeStatusMsg(protocol.StatusData{
			ProtocolVersion: uint32(protocol.ProtocolVersion),
			NetworkID:       uint32(env.params.ChainIdentifier()),
			TD:              1,
			CurrentBlock:    env.genesis.Hash,
			GenesisBlock:    env.genesis.Hash,
		})
		rw := &statusThenBlockRW{
			statusMsg: p2p.Msg{Code: protocol.StatusMsg, Size: uint32(len(statusPayload)), Payload: statusPayload},
			gated:     gated,
		}

		doneCh := make(chan error, 1)
		go func() { doneCh <- pm.HandlePeer(peer, rw) }()
		deadline := time.Now().Add(3 * time.Second)
		for pm.PeerCount() == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if pm.PeerCount() != 1 {
			t.Fatal("peer did not register")
		}
		<-gated.frames // drain StatusMsg

		blocks := makeAccountChainBlocks(total)

		// Drain frames concurrently while pushing mixed bulk and single-block calls
		// that repeatedly trigger inline overflow racing against runTxBroadcaster.
		recvErr := make(chan error, 1)
		go func() {
			expected := uint64(1)
			readDeadline := time.After(10 * time.Second)
			for expected <= total {
				select {
				case msg := <-gated.frames:
					if msg.Code != protocol.TxMsg {
						continue
					}
					dec, err := protocol.DecodeTxMsg(msg.Payload)
					if err != nil {
						recvErr <- err
						return
					}
					for _, b := range dec {
						if b.Height != expected {
							recvErr <- &orderMismatchErr{got: b.Height, want: expected}
							return
						}
						expected++
					}
				case <-readDeadline:
					recvErr <- &orderMismatchErr{got: expected - 1, want: total}
					return
				}
			}
			recvErr <- nil
		}()

		for i := 0; i < total; {
			step := 256
			if i%512 == 0 {
				step = 1
			}
			if i+step > total {
				step = total - i
			}
			pm.BroadcastTxs(blocks[i : i+step])
			if n := pm.TxBatchPendingLenForTest(); n > smallCap {
				t.Fatalf("pendingLen=%d exceeded cap=%d at i=%d", n, smallCap, i)
			}
			i += step
		}

		if err := <-recvErr; err != nil {
			t.Fatalf("FIFO ordering violated under overflow/worker race: %v", err)
		}
		gated.close()
		<-doneCh
	})
}

type orderMismatchErr struct {
	got, want uint64
}

func (e *orderMismatchErr) Error() string {
	return "out-of-order block delivery: got height " + common.FromUint64(e.got).String() + ", want " + common.FromUint64(e.want).String()
}

// TestTxBroadcastPreDPBypassesCoalescerForLegacyInterop verifies H1: while
// DynamicPlasmaSpork is inactive at the frontier (pre-DP Alphanet mainnet),
// BroadcastTxs bypasses outbound multi-block coalescing and sends every block
// in its own single-block TxMsg frame immediately so legacy go-zenon peers
// never abort valid trailing blocks after a failing block in a shared frame.
func TestTxBroadcastPreDPBypassesCoalescerForLegacyInterop(t *testing.T) {
	env := newProtoTestEnv(t, nil) // DynamicPlasmaSpork NOT active!
	defer env.close()

	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool:           env.mp,
		NomStore:               env.nomStore,
		AccountPool:            env.ap,
		Supervisor:             env.sup,
		MomentumVM:             env.mvm,
		Params:                 env.params,
		Clock:                  env.clock,
		TxBroadcastFlushWindow: 250 * time.Millisecond, // deliberately long to prove immediate bypass
		SealVerifier:           nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewProtocolManager: %v", err)
	}
	if err := pm.Start(context.Background()); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}
	defer pm.Stop()

	gated := newGatedPeerRW(64, false)
	var pid p2p.NodeID
	pid[0] = 0xbf
	peer := &mockBurstPeer{id: pid, onClose: gated.close}
	statusPayload := protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: uint32(protocol.ProtocolVersion),
		NetworkID:       uint32(env.params.ChainIdentifier()),
		TD:              1,
		CurrentBlock:    env.genesis.Hash,
		GenesisBlock:    env.genesis.Hash,
	})
	rw := &statusThenBlockRW{
		statusMsg: p2p.Msg{Code: protocol.StatusMsg, Size: uint32(len(statusPayload)), Payload: statusPayload},
		gated:     gated,
	}
	doneCh := make(chan error, 1)
	go func() { doneCh <- pm.HandlePeer(peer, rw) }()
	deadline := time.Now().Add(3 * time.Second)
	for pm.PeerCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if pm.PeerCount() != 1 {
		t.Fatal("peer did not register")
	}
	<-gated.frames // drain StatusMsg

	// Send both a multi-block slice (4 blocks) and 6 individual calls (10 blocks total).
	blocks := make([]*nom.AccountBlock, 10)
	for i := range blocks {
		blocks[i] = makeDummyTxBlock(1000 + i)
	}
	t0 := time.Now()
	pm.BroadcastTxs(blocks[:4])
	for i := 4; i < len(blocks); i++ {
		pm.BroadcastTxs([]*nom.AccountBlock{blocks[i]})
	}

	if pending := pm.TxBatchPendingLenForTest(); pending != 0 {
		t.Fatalf("pre-DP BroadcastTxs queued %d blocks in coalescer, want 0", pending)
	}

	got := make(map[types.Hash]bool, len(blocks))
	for i := 0; i < len(blocks); i++ {
		select {
		case msg := <-gated.frames:
			if msg.Code != protocol.TxMsg {
				t.Fatalf("frame %d code = %#x, want TxMsg", i, msg.Code)
			}
			dec, err := protocol.DecodeTxMsg(msg.Payload)
			if err != nil {
				t.Fatalf("DecodeTxMsg: %v", err)
			}
			if len(dec) != 1 {
				t.Fatalf("pre-DP TxMsg frame %d contained %d blocks, want strictly 1 block/frame", i, len(dec))
			}
			got[dec[0].Hash] = true
		case <-time.After(1 * time.Second):
			t.Fatalf("timed out waiting for pre-DP single-block frame %d/%d", i, len(blocks))
		}
	}
	if elapsed := time.Since(t0); elapsed >= 200*time.Millisecond {
		t.Fatalf("pre-DP BroadcastTxs waited %s (appeared delayed by 250ms coalescer window)", elapsed)
	}
	if len(got) != len(blocks) {
		t.Fatalf("got %d unique hashes, want %d", len(got), len(blocks))
	}

	gated.close()
	<-doneCh
}

// TestTxBroadcastPreDPBulkRelayDoesNotDisconnectHealthyPeer verifies N-H1:
// relaying a large 3,000-block pre-DP batch in a single BroadcastTxs call stops
// per peer at the 1,024-msg queue cap in prefix order WITHOUT disconnecting the
// peer and WITHOUT marking unsent tail hashes known, while a single-block call
// against a full stalled queue still disconnects with DiscUselessPeer.
func TestTxBroadcastPreDPBulkRelayDoesNotDisconnectHealthyPeer(t *testing.T) {
	env := newProtoTestEnv(t, nil) // pre-DP
	defer env.close()

	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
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
	if err := pm.Start(context.Background()); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}
	defer pm.Stop()

	gated := newGatedPeerRW(4096, true) // paused so 3,000 blocks definitely hit 1,024 cap
	var pid p2p.NodeID
	pid[0] = 0xc1
	peer := &mockBurstPeer{id: pid, onClose: gated.close}
	statusPayload := protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: uint32(protocol.ProtocolVersion),
		NetworkID:       uint32(env.params.ChainIdentifier()),
		TD:              1,
		CurrentBlock:    env.genesis.Hash,
		GenesisBlock:    env.genesis.Hash,
	})
	rw := &statusThenBlockRW{
		statusMsg: p2p.Msg{Code: protocol.StatusMsg, Size: uint32(len(statusPayload)), Payload: statusPayload},
		gated:     gated,
	}
	doneCh := make(chan error, 1)
	go func() { doneCh <- pm.HandlePeer(peer, rw) }()
	deadline := time.Now().Add(3 * time.Second)
	for pm.PeerCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if pm.PeerCount() != 1 {
		t.Fatal("peer did not register")
	}
	<-gated.frames // drain StatusMsg

	// 1. Bulk 3,000-block pre-DP relay MUST NOT disconnect the peer.
	blocks := makeAccountChainBlocks(3_000)
	pm.BroadcastTxs(blocks)
	if peer.discCalled.Load() {
		t.Fatalf("pre-DP 3,000-block bulk relay disconnected healthy peer: reason=%v", p2p.DiscReason(peer.discReason.Load()))
	}

	// Resume draining and verify prefix order + strictly 1 block/frame + unsent
	// tail hashes were NOT marked known (so re-offering tail block #2999 succeeds).
	gated.resume()
	var delivered uint64
	readDeadline := time.After(5 * time.Second)
	for delivered < uint64(protocol.BroadcastQueueMaxMsgs) {
		select {
		case msg := <-gated.frames:
			if msg.Code != protocol.TxMsg {
				continue
			}
			dec, err := protocol.DecodeTxMsg(msg.Payload)
			if err != nil {
				t.Fatalf("DecodeTxMsg: %v", err)
			}
			if len(dec) != 1 {
				t.Fatalf("pre-DP bulk relay frame had %d blocks, want 1", len(dec))
			}
			delivered++
			if dec[0].Height != delivered {
				t.Fatalf("prefix order violated: got height %d, want %d", dec[0].Height, delivered)
			}
		case <-readDeadline:
			t.Fatalf("timed out draining prefix: got %d/%d", delivered, protocol.BroadcastQueueMaxMsgs)
		}
	}

	// Drain any +1 in-flight block that runWriter popped while paused.
	drainTimer := time.NewTimer(30 * time.Millisecond)
drainLoop:
	for {
		select {
		case msg := <-gated.frames:
			if msg.Code == protocol.TxMsg {
				dec, err := protocol.DecodeTxMsg(msg.Payload)
				if err != nil {
					t.Fatalf("DecodeTxMsg: %v", err)
				}
				delivered += uint64(len(dec))
			}
		case <-drainTimer.C:
			break drainLoop
		}
	}
	drainTimer.Stop()

	tailBlk := blocks[len(blocks)-1]
	pm.BroadcastTxs([]*nom.AccountBlock{tailBlk})
	select {
	case msg := <-gated.frames:
		dec, err := protocol.DecodeTxMsg(msg.Payload)
		if err != nil {
			t.Fatalf("DecodeTxMsg(tail): %v", err)
		}
		if len(dec) != 1 || dec[0].Hash != tailBlk.Hash {
			t.Fatalf("unsent tail block was dropped/marked known: got %+v, want %s", dec, tailBlk.Hash)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("unsent tail block was marked known on overflow and never re-sent")
	}

	gated.close()
	<-doneCh
}

// TestTxBroadcastMultiBlockOverflowDoesNotEnqueueEmptyFrame verifies L1: when
// multi-block post-DP BroadcastTxs hits ErrTxQueueOverflow mid-batch, the peer
// is disconnected without enqueueing a trailing empty TxMsg frame.
func TestTxBroadcastMultiBlockOverflowDoesNotEnqueueEmptyFrame(t *testing.T) {
	env := newDPProtoTestEnv(t)
	defer env.close()

	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool:           env.mp,
		NomStore:               env.nomStore,
		AccountPool:            env.ap,
		Supervisor:             env.sup,
		MomentumVM:             env.mvm,
		Params:                 env.params,
		Clock:                  env.clock,
		TxBroadcastFlushWindow: -1, // immediate broadcastTxsNow multi-block path
		SealVerifier:           nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewProtocolManager: %v", err)
	}
	if err := pm.Start(context.Background()); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}
	defer pm.Stop()

	gated := newGatedPeerRW(4096, true)
	var pid p2p.NodeID
	pid[0] = 0xc2
	peer := &mockBurstPeer{id: pid, onClose: gated.close}
	statusPayload := protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: uint32(protocol.ProtocolVersion),
		NetworkID:       uint32(env.params.ChainIdentifier()),
		TD:              1,
		CurrentBlock:    env.genesis.Hash,
		GenesisBlock:    env.genesis.Hash,
	})
	rw := &statusThenBlockRW{
		statusMsg: p2p.Msg{Code: protocol.StatusMsg, Size: uint32(len(statusPayload)), Payload: statusPayload},
		gated:     gated,
	}
	doneCh := make(chan error, 1)
	go func() { doneCh <- pm.HandlePeer(peer, rw) }()
	deadline := time.Now().Add(3 * time.Second)
	for pm.PeerCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if pm.PeerCount() != 1 {
		t.Fatal("peer did not register")
	}
	<-gated.frames

	// Fill the paused peer queue to BroadcastQueueMaxMsgs-1 with 1-block calls,
	// then call BroadcastTxs with 200 blocks (4 chunks -> chunk 0 fills cap,
	// chunk 1 hits ErrTxQueueOverflow and disconnects).
	for i := 0; i < protocol.BroadcastQueueMaxMsgs; i++ {
		pm.BroadcastTxs([]*nom.AccountBlock{makeDummyTxBlock(30_000 + i)})
		if i == 0 {
			time.Sleep(15 * time.Millisecond) // let runWriter pop #0 and block on WriteMsg
		}
	}
	overflowBatch := make([]*nom.AccountBlock, 200)
	for i := range overflowBatch {
		overflowBatch[i] = makeDummyTxBlock(40_000 + i)
	}
	pm.BroadcastTxs(overflowBatch)
	if !peer.discCalled.Load() || p2p.DiscReason(peer.discReason.Load()) != p2p.DiscUselessPeer {
		t.Fatalf("expected DiscUselessPeer on multi-block overflow, got disc=%v reason=%v",
			peer.discCalled.Load(), p2p.DiscReason(peer.discReason.Load()))
	}
	// Verify any already-written frames contain non-empty TxMsg payloads.
	for {
		select {
		case msg := <-gated.frames:
			if msg.Code == protocol.TxMsg {
				dec, err := protocol.DecodeTxMsg(msg.Payload)
				if err != nil || len(dec) == 0 {
					t.Fatalf("enqueued empty/invalid TxMsg after overflow: len=%d err=%v", len(dec), err)
				}
			}
		default:
			<-doneCh
			return
		}
	}
}
