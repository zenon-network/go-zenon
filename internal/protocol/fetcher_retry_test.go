package protocol_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-186 (#49): several peers announcing one hash are all remembered (within
// bounds), and a request that times out or whose peer disconnects is retried
// against the next announcer instead of dropping the hash.

type fetchCall struct {
	peer   p2p.NodeID
	hashes []types.Hash
}

// peerLabel and hashLabel name the IDs built by makeNodeID and makeHash, whose
// ShortHex prefixes are all identical.
func peerLabel(id p2p.NodeID) string {
	return fmt.Sprintf("node#%d", binary.BigEndian.Uint64(id[56:64]))
}

func peerLabels(ids []p2p.NodeID) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = peerLabel(id)
	}
	return "[" + strings.Join(out, " ") + "]"
}

func hashLabel(h types.Hash) string {
	return fmt.Sprintf("hash#%d", binary.BigEndian.Uint64(h[24:32]))
}

func (c fetchCall) String() string {
	hs := make([]string, len(c.hashes))
	for i, h := range c.hashes {
		hs[i] = hashLabel(h)
	}
	return peerLabel(c.peer) + "<-[" + strings.Join(hs, " ") + "]"
}

var errTestPeerGone = errors.New("protocol: peer not found")

// fetchRecorder stands in for FetcherConfig.RequestBlocks, i.e. the transport
// write. It logs every write in the order RequestBlocks is entered, so tests
// assert the exact requests, their order and their count. Writes to a gated
// peer block until the test releases them.
type fetchRecorder struct {
	mu        sync.Mutex
	calls     []fetchCall
	fail      map[p2p.NodeID]bool
	gates     map[p2p.NodeID]chan error
	entered   chan fetchCall
	active    int
	maxActive int
	sealed    bool
	late      []fetchCall
}

func (r *fetchRecorder) request(peer p2p.NodeID, hashes []types.Hash) error {
	call := fetchCall{peer: peer, hashes: slices.Clone(hashes)}
	r.mu.Lock()
	r.calls = append(r.calls, call)
	if r.sealed {
		r.late = append(r.late, call)
	}
	r.active++
	r.maxActive = max(r.maxActive, r.active)
	release, fail := r.gates[peer], r.fail[peer]
	entered := r.entered
	r.mu.Unlock()

	var err error
	if release != nil {
		entered <- call
		err = <-release
	}
	if err == nil && fail {
		err = errTestPeerGone
	}

	r.mu.Lock()
	r.active--
	r.mu.Unlock()
	return err
}

// gate makes writes to peer block until a result is sent on the returned
// channel. Each blocked write is announced on r.entered first.
func (r *fetchRecorder) gate(peer p2p.NodeID) chan error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gates == nil {
		r.gates = make(map[p2p.NodeID]chan error)
		r.entered = make(chan fetchCall, 1024)
	}
	release := make(chan error, 1024)
	r.gates[peer] = release
	return release
}

// ungateAll lets every gated write, current and future, through with a nil
// error. Tests call it on cleanup so a stuck write cannot hang Stop.
func (r *fetchRecorder) ungateAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for peer, release := range r.gates {
		close(release)
		delete(r.gates, peer)
	}
}

// snapshot returns a copy of the writes recorded so far.
func (r *fetchRecorder) snapshot() []fetchCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// awaitEntered waits for the next gated write and checks it is want.
func (r *fetchRecorder) awaitEntered(t *testing.T, want fetchCall) {
	t.Helper()
	select {
	case got := <-r.entered:
		if got.peer != want.peer || !slices.Equal(got.hashes, want.hashes) {
			t.Fatalf("gated RequestBlocks = %v, want %v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no gated RequestBlocks %v within 5s", want)
	}
}

// seal marks the point after which no write may happen; later writes are
// collected in r.late.
func (r *fetchRecorder) seal() {
	r.mu.Lock()
	r.sealed = true
	r.mu.Unlock()
}

func (r *fetchRecorder) lateCalls() []fetchCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.late)
}

func (r *fetchRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *fetchRecorder) concurrency() (active, maxActive int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active, r.maxActive
}

func (r *fetchRecorder) failFor(peer p2p.NodeID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail == nil {
		r.fail = make(map[p2p.NodeID]bool)
	}
	r.fail[peer] = true
}

// take returns and clears the calls recorded so far.
func (r *fetchRecorder) take() []fetchCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.calls
	r.calls = nil
	return out
}

func expectFetchCalls(t *testing.T, rec *fetchRecorder, want ...fetchCall) {
	t.Helper()
	got := rec.take()
	if len(got) != len(want) {
		t.Fatalf("RequestBlocks calls = %d (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i].peer != want[i].peer || !slices.Equal(got[i].hashes, want[i].hashes) {
			t.Fatalf("RequestBlocks call %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func expectAnnouncers(t *testing.T, f *protocol.Fetcher, h types.Hash, wantCur p2p.NodeID, wantAlts ...p2p.NodeID) {
	t.Helper()
	cur, alts, ok := f.AnnouncersForTest(h)
	if !ok {
		t.Fatalf("%s not tracked, want in flight to %s", hashLabel(h), peerLabel(wantCur))
	}
	if cur != wantCur || !slices.Equal(alts, wantAlts) {
		t.Fatalf("announcers of %s = (%s, alternates %s), want (%s, alternates %s)",
			hashLabel(h), peerLabel(cur), peerLabels(alts), peerLabel(wantCur), peerLabels(wantAlts))
	}
}

func expectAnnounceState(t *testing.T, f *protocol.Fetcher, wantTracked int, wantPerPeer map[p2p.NodeID]int) {
	t.Helper()
	tracked, perPeer := f.AnnounceStateForTest()
	if tracked != wantTracked {
		t.Fatalf("tracked hashes = %d, want %d", tracked, wantTracked)
	}
	if len(perPeer) != len(wantPerPeer) {
		t.Fatalf("per-peer counters = %d entries, want %d", len(perPeer), len(wantPerPeer))
	}
	for id, want := range wantPerPeer {
		if perPeer[id] != want {
			t.Fatalf("per-peer counter for %s = %d, want %d", peerLabel(id), perPeer[id], want)
		}
	}
}

type retryFetcherEnv struct {
	f      *protocol.Fetcher
	rec    *fetchRecorder
	clk    *common.MockClock
	head   types.Hash
	mu     sync.Mutex
	known  map[types.Hash]bool
	synced bool
}

func newRetryFetcherEnv() *retryFetcherEnv { return newRetryFetcherEnvWith(nil) }

// newRetryFetcherEnvWith builds a synced Fetcher whose head is at height 10.
// tweak, when set, may adjust the config before the Fetcher is built.
func newRetryFetcherEnvWith(tweak func(*protocol.FetcherConfig)) *retryFetcherEnv {
	e := &retryFetcherEnv{
		rec:    &fetchRecorder{},
		clk:    common.NewMockClock(time.Unix(1_700_000_000, 0)),
		head:   makeHash(4900),
		known:  make(map[types.Hash]bool),
		synced: true,
	}
	cfg := protocol.FetcherConfig{
		IsSynced: func() bool {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.synced
		},
		CurrentHead: func() (types.Hash, uint64) { return e.head, 10 },
		HasMomentum: func(h types.Hash) bool {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.known[h]
		},
		RequestBlocks: e.rec.request,
		Clock:         e.clk,
	}
	if tweak != nil {
		tweak(&cfg)
	}
	e.f = protocol.NewFetcher(cfg)
	return e
}

func (e *retryFetcherEnv) markKnown(h types.Hash) {
	e.mu.Lock()
	e.known[h] = true
	e.mu.Unlock()
}

func (e *retryFetcherEnv) setSynced(v bool) {
	e.mu.Lock()
	e.synced = v
	e.mu.Unlock()
}

// tipMomentum returns a direct child of the env head whose hash field is h.
func (e *retryFetcherEnv) tipMomentum(h types.Hash) *nom.DetailedMomentum {
	return &nom.DetailedMomentum{Momentum: &nom.Momentum{Height: 11, PreviousHash: e.head, Hash: h}}
}

// chainOf returns n consecutive momentums on top of the env head, hashed
// makeHash(base), makeHash(base+1), ..., each carrying dataSize bytes of Data.
func (e *retryFetcherEnv) chainOf(n int, base uint64, dataSize int) ([]types.Hash, []*nom.DetailedMomentum) {
	hs := make([]types.Hash, n)
	dms := make([]*nom.DetailedMomentum, n)
	prev := e.head
	for i := range n {
		hs[i] = makeHash(base + uint64(i))
		dms[i] = &nom.DetailedMomentum{Momentum: &nom.Momentum{
			Height:       11 + uint64(i),
			PreviousHash: prev,
			Hash:         hs[i],
			Data:         make([]byte, dataSize),
		}}
		prev = hs[i]
	}
	return hs, dms
}

// (a) A malicious first announcer that never answers no longer blackholes the
// hash: once its request times out, the honest second announcer is asked and
// its delivery is admitted.
func TestFetcherRetriesAlternateAnnouncerAfterTimeout(t *testing.T) {
	e := newRetryFetcherEnv()
	f, rec := e.f, e.rec
	h := makeHash(4901)
	mal, honest := makeNodeID(4901), makeNodeID(4902)

	if n := f.Notify(mal, []types.Hash{h}); n != 1 {
		t.Fatalf("Notify(first announcer) requested %d, want 1", n)
	}
	if n := f.Notify(honest, []types.Hash{h}); n != 0 {
		t.Fatalf("Notify(second announcer) requested %d, want 0 (already in flight)", n)
	}
	expectFetchCalls(t, rec, fetchCall{mal, []types.Hash{h}})
	expectAnnouncers(t, f, h, mal, honest)
	expectAnnounceState(t, f, 1, map[p2p.NodeID]int{mal: 1, honest: 1})

	// Nothing changes before the request has been outstanding for the full timeout.
	e.clk.Advance(protocol.FetcherAnnounceFetchTimeout - time.Millisecond)
	f.ExpireAnnouncesForTest()
	expectFetchCalls(t, rec)
	expectAnnouncers(t, f, h, mal, honest)

	// Timeout: the hash is re-requested from the honest announcer, not dropped.
	e.clk.Advance(time.Millisecond)
	f.ExpireAnnouncesForTest()
	expectFetchCalls(t, rec, fetchCall{honest, []types.Hash{h}})
	expectAnnouncers(t, f, h, honest)
	expectAnnounceState(t, f, 1, map[p2p.NodeID]int{honest: 1})

	// The silent peer cannot queue itself up again for a hash it already failed.
	if n := f.Notify(mal, []types.Hash{h}); n != 0 {
		t.Fatalf("re-announce by timed-out peer requested %d, want 0", n)
	}
	expectAnnouncers(t, f, h, honest)
	expectAnnounceState(t, f, 1, map[p2p.NodeID]int{honest: 1})

	// The retried request gets a full timeout of its own.
	e.clk.Advance(protocol.FetcherAnnounceFetchTimeout - time.Millisecond)
	f.ExpireAnnouncesForTest()
	expectFetchCalls(t, rec)
	expectAnnouncers(t, f, h, honest)

	// The honest peer delivers: the momentum is admitted and tracking is cleared.
	if ok, err := f.EnqueueRequested(honest, e.tipMomentum(h)); !ok || err != nil {
		t.Fatalf("Enqueue(honest delivery) = (%v, %v), want (true, nil)", ok, err)
	}
	if got := f.QueuedLen(); got != 1 {
		t.Fatalf("QueuedLen = %d, want 1", got)
	}
	expectAnnounceState(t, f, 0, nil)

	e.clk.Advance(2 * protocol.FetcherAnnounceFetchTimeout)
	f.ExpireAnnouncesForTest()
	expectFetchCalls(t, rec)
}

// (b) When the peer a hash is in flight to disconnects, the remaining announcer
// is asked at once, without waiting for the timeout.
func TestFetcherFallsBackToRemainingAnnouncerOnDisconnect(t *testing.T) {
	t.Run("in-flight peer drops", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		h := makeHash(4911)
		mal, honest, other := makeNodeID(4911), makeNodeID(4912), makeNodeID(4913)

		f.Notify(mal, []types.Hash{h})
		f.Notify(honest, []types.Hash{h})
		f.Notify(other, []types.Hash{h})
		expectFetchCalls(t, rec, fetchCall{mal, []types.Hash{h}})
		expectAnnouncers(t, f, h, mal, honest, other)

		// Dropping an alternate only forgets it.
		f.UnregisterPeer(other)
		expectFetchCalls(t, rec)
		expectAnnouncers(t, f, h, mal, honest)
		expectAnnounceState(t, f, 1, map[p2p.NodeID]int{mal: 1, honest: 1})

		// Dropping the in-flight peer re-requests from the remaining announcer
		// immediately (the clock has not moved).
		f.UnregisterPeer(mal)
		expectFetchCalls(t, rec, fetchCall{honest, []types.Hash{h}})
		expectAnnouncers(t, f, h, honest)
		expectAnnounceState(t, f, 1, map[p2p.NodeID]int{honest: 1})

		// Unregistering an unknown or already-removed peer is a no-op.
		f.UnregisterPeer(mal)
		f.UnregisterPeer(makeNodeID(4919))
		expectFetchCalls(t, rec)
		expectAnnouncers(t, f, h, honest)

		if ok, err := f.EnqueueRequested(honest, e.tipMomentum(h)); !ok || err != nil {
			t.Fatalf("Enqueue(honest delivery) = (%v, %v), want (true, nil)", ok, err)
		}
		expectAnnounceState(t, f, 0, nil)
	})

	t.Run("unreachable alternate is skipped", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		h := makeHash(4921)
		a, gone, c := makeNodeID(4921), makeNodeID(4922), makeNodeID(4923)

		f.Notify(a, []types.Hash{h})
		f.Notify(gone, []types.Hash{h})
		f.Notify(c, []types.Hash{h})
		rec.take()

		// The first alternate can no longer be written to: the fetcher moves on
		// to the next announcer within the same failover.
		rec.failFor(gone)
		f.UnregisterPeer(a)
		expectFetchCalls(t, rec, fetchCall{gone, []types.Hash{h}}, fetchCall{c, []types.Hash{h}})
		expectAnnouncers(t, f, h, c)
		expectAnnounceState(t, f, 1, map[p2p.NodeID]int{c: 1})

		// The last announcer dropping forgets the hash.
		f.UnregisterPeer(c)
		expectFetchCalls(t, rec)
		expectAnnounceState(t, f, 0, nil)
	})

	t.Run("failed first request frees the hash", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		h := makeHash(4931)
		gone, honest := makeNodeID(4931), makeNodeID(4932)

		rec.failFor(gone)
		if n := f.Notify(gone, []types.Hash{h}); n != 0 {
			t.Fatalf("Notify with failing RequestBlocks requested %d, want 0", n)
		}
		expectAnnounceState(t, f, 0, nil)
		rec.take()

		if n := f.Notify(honest, []types.Hash{h}); n != 1 {
			t.Fatalf("Notify(later announcer) requested %d, want 1", n)
		}
		expectFetchCalls(t, rec, fetchCall{honest, []types.Hash{h}})
	})
}

// (c) Per-hash announcer tracking is bounded and every path that ends a fetch
// (delivery, expiry, peer drop, import by other means) releases it.
func TestFetcherAnnouncerTrackingIsBounded(t *testing.T) {
	t.Run("per-hash bound and expiry chain", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		h := makeHash(4941)
		const limit = protocol.FetcherMaxAnnouncersPerHash

		peers := make([]p2p.NodeID, 3*limit)
		for i := range peers {
			peers[i] = makeNodeID(uint64(49400 + i))
		}
		// Every peer announces twice: duplicates and peers past the bound are ignored.
		for round := 0; round < 2; round++ {
			for _, p := range peers {
				f.Notify(p, []types.Hash{h})
			}
		}
		expectFetchCalls(t, rec, fetchCall{peers[0], []types.Hash{h}})
		expectAnnouncers(t, f, h, peers[0], peers[1:limit]...)
		want := make(map[p2p.NodeID]int, limit)
		for _, p := range peers[:limit] {
			want[p] = 1
		}
		expectAnnounceState(t, f, 1, want)

		// Each timeout asks the next announcer, in announcement order.
		for i := 1; i < limit; i++ {
			e.clk.Advance(protocol.FetcherAnnounceFetchTimeout)
			f.ExpireAnnouncesForTest()
			expectFetchCalls(t, rec, fetchCall{peers[i], []types.Hash{h}})
			delete(want, peers[i-1])
			expectAnnounceState(t, f, 1, want)
		}

		// Late announcers cannot extend the chain past the bound.
		for _, p := range peers[limit:] {
			f.Notify(p, []types.Hash{h})
		}
		expectAnnouncers(t, f, h, peers[limit-1])

		// After the last announcer times out the hash is forgotten.
		e.clk.Advance(protocol.FetcherAnnounceFetchTimeout)
		f.ExpireAnnouncesForTest()
		expectFetchCalls(t, rec)
		expectAnnounceState(t, f, 0, nil)
	})

	t.Run("alternates count against the per-peer allowance", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		heavy, other := makeNodeID(4951), makeNodeID(4952)

		owned := make([]types.Hash, protocol.FetcherMaxAnnouncesPerPeer)
		for i := range owned {
			owned[i] = makeHash(uint64(495000 + i))
		}
		if n := f.Notify(heavy, owned); n != protocol.FetcherMaxAnnouncesPerPeer {
			t.Fatalf("Notify(heavy) requested %d, want %d", n, protocol.FetcherMaxAnnouncesPerPeer)
		}
		g := makeHash(4952)
		f.Notify(other, []types.Hash{g})
		rec.take()

		// heavy is at its allowance, so it is not remembered as an alternate.
		f.Notify(heavy, []types.Hash{g})
		expectAnnouncers(t, f, g, other)
		expectAnnounceState(t, f, protocol.FetcherMaxAnnouncesPerPeer+1, map[p2p.NodeID]int{
			heavy: protocol.FetcherMaxAnnouncesPerPeer,
			other: 1,
		})

		// Dropping heavy forgets every hash only it announced.
		f.UnregisterPeer(heavy)
		expectFetchCalls(t, rec)
		expectAnnounceState(t, f, 1, map[p2p.NodeID]int{other: 1})

		// Once released, heavy may be an alternate again.
		f.Notify(heavy, []types.Hash{g})
		expectAnnouncers(t, f, g, other, heavy)
		expectAnnounceState(t, f, 1, map[p2p.NodeID]int{other: 1, heavy: 1})
	})

	t.Run("delivery releases every announcer", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f := e.f
		h := makeHash(4961)
		a, b, c := makeNodeID(4961), makeNodeID(4962), makeNodeID(4963)
		for _, p := range []p2p.NodeID{a, b, c} {
			f.Notify(p, []types.Hash{h})
		}
		expectAnnounceState(t, f, 1, map[p2p.NodeID]int{a: 1, b: 1, c: 1})

		// A delivery from any announcer (here an alternate) ends the fetch.
		if ok, err := f.EnqueueRequested(c, e.tipMomentum(h)); !ok || err != nil {
			t.Fatalf("Enqueue = (%v, %v), want (true, nil)", ok, err)
		}
		expectAnnounceState(t, f, 0, nil)

		// While the momentum is queued, new announcements of it are ignored.
		f.Notify(b, []types.Hash{h})
		expectAnnounceState(t, f, 0, nil)
	})

	t.Run("expiry forgets hashes imported elsewhere", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		h := makeHash(4971)
		a, b := makeNodeID(4971), makeNodeID(4972)
		f.Notify(a, []types.Hash{h})
		f.Notify(b, []types.Hash{h})
		rec.take()

		// e.g. the downloader imported h while a's request was outstanding.
		e.markKnown(h)
		e.clk.Advance(protocol.FetcherAnnounceFetchTimeout)
		f.ExpireAnnouncesForTest()
		expectFetchCalls(t, rec)
		expectAnnounceState(t, f, 0, nil)
	})
}

// rawEthPeer is a test-driven "eth"/61 peer attached to a ProtocolManager.
type rawEthPeer struct {
	id        p2p.NodeID
	rw        *memMsgRW
	close     func()
	tg        *common.TaskGroup
	getBlocks chan []types.Hash
}

func connectRawEthPeer(t *testing.T, pm *protocol.ProtocolManager, env *protoTestEnv, id p2p.NodeID) *rawEthPeer {
	t.Helper()
	_, rwServer, remote, rwClient, closePipe := newMemPipe(makeNodeID(4999), id)
	rp := &rawEthPeer{
		id:        id,
		rw:        rwClient,
		close:     closePipe,
		tg:        common.NewTaskGroup(context.Background()),
		getBlocks: make(chan []types.Hash, 16),
	}
	rp.tg.Go(func(context.Context) { _ = pm.HandlePeer(remote, rwServer) })

	rp.send(t, protocol.StatusMsg, protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: 61,
		NetworkID:       uint32(env.params.ChainIdentifier()),
		TD:              1,
		CurrentBlock:    env.genesis.Hash,
		GenesisBlock:    env.genesis.Hash,
	}))
	if msg, err := rwClient.ReadMsg(); err != nil || msg.Code != protocol.StatusMsg {
		t.Fatalf("peer %s status handshake: code=%d err=%v", peerLabel(id), msg.Code, err)
	}

	// Record every GetBlocksMsg the manager sends; ignore everything else.
	rp.tg.Go(func(ctx context.Context) {
		for {
			msg, err := rwClient.ReadMsg()
			if err != nil {
				return
			}
			if msg.Code != protocol.GetBlocksMsg {
				continue
			}
			hs, err := protocol.DecodeHashListMsg(msg.Payload, protocol.MaxBlockFetch)
			if err != nil {
				continue
			}
			select {
			case rp.getBlocks <- hs:
			case <-ctx.Done():
				return
			}
		}
	})
	return rp
}

func (rp *rawEthPeer) send(t *testing.T, code uint64, payload []byte) {
	t.Helper()
	if err := rp.rw.WriteMsg(p2p.Msg{Code: code, Size: uint32(len(payload)), Payload: payload}); err != nil {
		t.Fatalf("peer %s write code %d: %v", peerLabel(rp.id), code, err)
	}
}

func (rp *rawEthPeer) announce(t *testing.T, hs ...types.Hash) {
	t.Helper()
	payload, err := protocol.EncodeHashListMsg(hs)
	if err != nil {
		t.Fatalf("EncodeHashListMsg: %v", err)
	}
	rp.send(t, protocol.NewBlockHashesMsg, payload)
}

// deliver sends dms in one BlocksMsg.
func (rp *rawEthPeer) deliver(t *testing.T, dms ...*nom.DetailedMomentum) {
	t.Helper()
	payload, err := protocol.EncodeBlocksMsg(dms)
	if err != nil {
		t.Fatalf("EncodeBlocksMsg: %v", err)
	}
	rp.send(t, protocol.BlocksMsg, payload)
}

// expectGetBlocks waits for the next GetBlocksMsg to rp and checks it asks
// for exactly want, in order.
func (rp *rawEthPeer) expectGetBlocks(t *testing.T, within time.Duration, want ...types.Hash) {
	t.Helper()
	select {
	case hs := <-rp.getBlocks:
		if !slices.Equal(hs, want) {
			t.Fatalf("peer %s GetBlocksMsg = %v, want %v", peerLabel(rp.id), hs, want)
		}
	case <-time.After(within):
		t.Fatalf("peer %s received no GetBlocksMsg for %v within %v", peerLabel(rp.id), want, within)
	}
}

func (rp *rawEthPeer) expectNoGetBlocks(t *testing.T) {
	t.Helper()
	select {
	case hs := <-rp.getBlocks:
		t.Fatalf("peer %s received unexpected GetBlocksMsg %v", peerLabel(rp.id), hs)
	default:
	}
}

func (rp *rawEthPeer) disconnect() {
	rp.close()
	rp.tg.Stop()
}

func waitForCondition(t *testing.T, within time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", within, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startRetryManager(t *testing.T, env *protoTestEnv, minPeers int) *protocol.ProtocolManager {
	t.Helper()
	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		HotCache:     env.hotCache,
		AccountPool:  env.ap,
		Supervisor:   env.sup,
		MomentumVM:   env.mvm,
		Params:       env.params,
		MinPeers:     minPeers,
		Clock:        env.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewProtocolManager: %v", err)
	}
	if err := pm.Start(context.Background()); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}
	return pm
}

// End to end through ProtocolManager: a silent first announcer, whether it
// stays connected until the timeout or disconnects, no longer stops the node
// from importing a momentum that an honest peer also announced.
func TestProtocolManagerRetriesAnnouncedHashFromAlternatePeer(t *testing.T) {
	for _, tc := range []struct {
		name      string
		abandonFn func(env *protoTestEnv, mal *rawEthPeer)
	}{
		{"timeout", func(env *protoTestEnv, _ *rawEthPeer) {
			env.clock.Advance(protocol.FetcherAnnounceFetchTimeout)
		}},
		{"disconnect", func(_ *protoTestEnv, mal *rawEthPeer) {
			mal.disconnect()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newProtoTestEnv(t, nil)
			defer env.close()
			pm := startRetryManager(t, env, 0)
			defer pm.Stop()

			dm := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 1, 10)[0]
			h := dm.Momentum.Hash

			mal := connectRawEthPeer(t, pm, env, makeNodeID(4981))
			defer mal.disconnect()
			honest := connectRawEthPeer(t, pm, env, makeNodeID(4982))
			defer honest.disconnect()

			// The malicious peer announces first and is asked; it never answers.
			mal.announce(t, h)
			mal.expectGetBlocks(t, 5*time.Second, h)

			honest.announce(t, h)
			waitForCondition(t, 5*time.Second, "honest peer to be tracked as an alternate", func() bool {
				_, alts, ok := pm.Fetcher().AnnouncersForTest(h)
				return ok && slices.Equal(alts, []p2p.NodeID{honest.id})
			})
			honest.expectNoGetBlocks(t)

			tc.abandonFn(env, mal)

			// The honest announcer is asked and its delivery is imported.
			honest.expectGetBlocks(t, 5*time.Second, h)
			honest.deliver(t, dm)
			waitForCondition(t, 5*time.Second, "momentum import", func() bool {
				return env.mp.Height() == 2 && env.mp.Hash() == h
			})
			waitForCondition(t, 5*time.Second, "announce tracking to clear", func() bool {
				tracked, perPeer := pm.Fetcher().AnnounceStateForTest()
				return tracked == 0 && len(perPeer) == 0
			})
		})
	}
}

// End to end through ProtocolManager (Codex #1): two hashes that expire
// together are asked from the alternate in one GetBlocksMsg, and its
// two-momentum BlocksMsg reply is routed to the Fetcher block by block and
// imported whole. This holds whether or not the node is SyncDone; before,
// such a reply went to the downloader and was dropped, or only its first
// momentum was admitted.
func TestProtocolManagerRetriesMultiBlockReplyFromAlternate(t *testing.T) {
	for _, tc := range []struct {
		name     string
		minPeers int
	}{
		{"synced", 0},
		// Two peers short of MinPeers keep the node out of SyncDone.
		{"not synced", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newProtoTestEnv(t, nil)
			defer env.close()
			pm := startRetryManager(t, env, tc.minPeers)
			defer pm.Stop()

			dms := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 2, 10)
			h2, h3 := dms[0].Momentum.Hash, dms[1].Momentum.Hash

			mal := connectRawEthPeer(t, pm, env, makeNodeID(4985))
			defer mal.disconnect()
			honest := connectRawEthPeer(t, pm, env, makeNodeID(4986))
			defer honest.disconnect()
			if tc.minPeers > 0 {
				if st := pm.SyncInfo().State; st == protocol.SyncStateSyncDone {
					t.Fatalf("sync state = %v, want not SyncDone", st)
				}
			}

			mal.announce(t, h2, h3)
			mal.expectGetBlocks(t, 5*time.Second, h2, h3)
			honest.announce(t, h2, h3)
			waitForCondition(t, 5*time.Second, "honest peer to be tracked as an alternate of both hashes", func() bool {
				for _, h := range []types.Hash{h2, h3} {
					_, alts, ok := pm.Fetcher().AnnouncersForTest(h)
					if !ok || !slices.Equal(alts, []p2p.NodeID{honest.id}) {
						return false
					}
				}
				return true
			})

			// Both requests to the silent peer expire in the same sweep: the
			// alternate gets one GetBlocksMsg carrying both hashes.
			env.clock.Advance(protocol.FetcherAnnounceFetchTimeout)
			honest.expectGetBlocks(t, 5*time.Second, h2, h3)
			honest.deliver(t, dms[0], dms[1])

			waitForCondition(t, 5*time.Second, "both momentums to import", func() bool {
				return env.mp.Height() == 3 && env.mp.Hash() == h3
			})
			waitForCondition(t, 5*time.Second, "announce tracking to clear", func() bool {
				tracked, perPeer := pm.Fetcher().AnnounceStateForTest()
				return tracked == 0 && len(perPeer) == 0
			})
		})
	}
}

func expectFetchState(t *testing.T, f *protocol.Fetcher, h types.Hash, wantState string, wantAttempt uint32) {
	t.Helper()
	state, attempt, ok := f.FetchStateForTest(h)
	if !ok {
		t.Fatalf("%s not tracked, want %s (attempt %d)", hashLabel(h), wantState, wantAttempt)
	}
	if state != wantState || attempt != wantAttempt {
		t.Fatalf("%s request = %s (attempt %d), want %s (attempt %d)", hashLabel(h), state, attempt, wantState, wantAttempt)
	}
}

func momentumLabels(dms []*nom.DetailedMomentum) string {
	out := make([]string, len(dms))
	for i, dm := range dms {
		out[i] = hashLabel(dm.Momentum.Hash)
	}
	return "[" + strings.Join(out, " ") + "]"
}

func expectMomentums(t *testing.T, what string, got, want []*nom.DetailedMomentum) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %s, want %s", what, momentumLabels(got), momentumLabels(want))
	}
}

// filterAndEnqueue feeds a reply from origin through Filter and
// EnqueueRequested the way ProtocolManager does, and requires every momentum
// to be requested and admitted.
func filterAndEnqueue(t *testing.T, f *protocol.Fetcher, origin p2p.NodeID, reply []*nom.DetailedMomentum) {
	t.Helper()
	requested, rest := f.Filter(origin, reply, nil)
	if len(rest) != 0 || len(requested) != len(reply) {
		t.Fatalf("Filter(%s) = requested %s, rest %s; want all %d requested",
			peerLabel(origin), momentumLabels(requested), momentumLabels(rest), len(reply))
	}
	for _, dm := range requested {
		if ok, err := f.EnqueueRequested(origin, dm); !ok || err != nil {
			t.Fatalf("EnqueueRequested(%s) = (%v, %v), want (true, nil)", hashLabel(dm.Momentum.Hash), ok, err)
		}
	}
}

// Codex #1: Filter hands every momentum of a reply that the Fetcher requested
// back individually, in height order, and EnqueueRequested admits a run of
// them on top of the head even while the node is not SyncDone. Momentums the
// Fetcher did not request are left for the downloader.
func TestFetcherFilterRoutesRequestedBlocksIndividually(t *testing.T) {
	e := newRetryFetcherEnv()
	e.setSynced(false)
	f, rec := e.f, e.rec
	hs, dms := e.chainOf(4, 5001, 0)
	mal, honest := makeNodeID(5001), makeNodeID(5002)

	f.Notify(mal, hs[:2])
	f.Notify(honest, hs[:2])
	expectFetchCalls(t, rec, fetchCall{mal, hs[:2]})

	// Both requests expire in one sweep: one GetBlocksMsg to the alternate
	// carries both hashes.
	e.clk.Advance(protocol.FetcherAnnounceFetchTimeout)
	f.ExpireAnnouncesForTest()
	expectFetchCalls(t, rec, fetchCall{honest, hs[:2]})

	// The reply carries both, out of order, next to one nobody asked for.
	requested, rest := f.Filter(honest, []*nom.DetailedMomentum{dms[1], dms[3], dms[0]}, nil)
	expectMomentums(t, "requested", requested, dms[:2])
	expectMomentums(t, "rest", rest, dms[3:])
	for _, dm := range requested {
		if ok, err := f.EnqueueRequested(honest, dm); !ok || err != nil {
			t.Fatalf("EnqueueRequested(%s) while not synced = (%v, %v), want (true, nil)", hashLabel(dm.Momentum.Hash), ok, err)
		}
	}
	if got := f.QueuedLen(); got != 2 {
		t.Fatalf("QueuedLen = %d, want 2", got)
	}
	expectAnnounceState(t, f, 0, nil)
	// The reply answered the whole request: nothing is re-requested.
	expectFetchCalls(t, rec)

	// Only requested momentums may extend a queued parent while not synced:
	// gossip still needs SyncDone or the head as parent.
	if ok, err := f.Enqueue(honest, dms[2]); ok || !errors.Is(err, protocol.ErrFetcherNotSynced) {
		t.Fatalf("Enqueue(gossiped child of queued momentum) = (%v, %v), want ErrFetcherNotSynced", ok, err)
	}
	// And a requested momentum that does not connect is refused too.
	if ok, err := f.EnqueueRequested(honest, dms[3]); ok || !errors.Is(err, protocol.ErrFetcherNotSynced) {
		t.Fatalf("EnqueueRequested(unconnected) = (%v, %v), want ErrFetcherNotSynced", ok, err)
	}
	// A reply with nothing the Fetcher requested passes through untouched.
	requested, rest = f.Filter(honest, dms[2:], nil)
	expectMomentums(t, "requested", requested, nil)
	expectMomentums(t, "rest", rest, dms[2:])
}

// serveBlocks answers a GetBlocksMsg the way BuildBlocksResponse does:
// momentums in request order, hashes the server lacks skipped, stopping once
// MaxBlocksResponse momentums were emitted or the encoded body exceeds
// SoftResponseLimit after an append.
func serveBlocks(t *testing.T, have map[types.Hash]*nom.DetailedMomentum, req []types.Hash) []*nom.DetailedMomentum {
	t.Helper()
	var out []*nom.DetailedMomentum
	body := 0
	for _, h := range req {
		dm, ok := have[h]
		if !ok {
			continue
		}
		enc, err := dm.EncodeBlocksMsgWireRLP()
		if err != nil {
			t.Fatalf("EncodeBlocksMsgWireRLP: %v", err)
		}
		out = append(out, dm)
		body += len(enc)
		if len(out) >= protocol.MaxBlocksResponse || body > protocol.SoftResponseLimit {
			break
		}
	}
	return out
}

func momentumsByHash(dms []*nom.DetailedMomentum) map[types.Hash]*nom.DetailedMomentum {
	m := make(map[types.Hash]*nom.DetailedMomentum, len(dms))
	for _, dm := range dms {
		m[dm.Momentum.Hash] = dm
	}
	return m
}

// Codex #2: a legal partial reply never costs the announcer the hashes it had
// no chance to return.
func TestFetcherPartialRepliesKeepTheAnnouncer(t *testing.T) {
	t.Run("count cap: more than 128 hashes are asked in batches a 128-block reply answers whole", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		const n = 200
		hs, dms := e.chainOf(n, 510000, 0)
		have := momentumsByHash(dms)
		p, q := makeNodeID(5101), makeNodeID(5102)

		// One GetBlocksMsg for all 200 would be cut at 128 by the server.
		if got := len(serveBlocks(t, have, hs)); got != protocol.MaxBlocksResponse {
			t.Fatalf("server reply to %d hashes = %d momentums, want %d", n, got, protocol.MaxBlocksResponse)
		}

		if got := f.Notify(p, hs); got != n {
			t.Fatalf("Notify(p) scheduled %d, want %d", got, n)
		}
		f.Notify(q, hs)
		expectFetchCalls(t, rec,
			fetchCall{p, hs[:protocol.FetcherMaxRequestBatch]},
			fetchCall{p, hs[protocol.FetcherMaxRequestBatch:]})

		filterAndEnqueue(t, f, p, serveBlocks(t, have, hs[:protocol.FetcherMaxRequestBatch]))
		filterAndEnqueue(t, f, p, serveBlocks(t, have, hs[protocol.FetcherMaxRequestBatch:]))
		if got := f.QueuedLen(); got != n {
			t.Fatalf("QueuedLen = %d, want %d", got, n)
		}
		// The alternate was never needed.
		expectFetchCalls(t, rec)
		expectAnnounceState(t, f, 0, nil)
	})

	t.Run("byte cap: the tail of a reply cut at 2 MiB is asked from the same announcer", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		// 600 KiB momentums: a 2 MiB reply holds 4 of them.
		hs, dms := e.chainOf(10, 520000, 600<<10)
		have := momentumsByHash(dms)
		p, q := makeNodeID(5201), makeNodeID(5202)

		f.Notify(p, hs)
		f.Notify(q, hs)
		expectFetchCalls(t, rec, fetchCall{p, hs})

		reply := serveBlocks(t, have, hs)
		expectMomentums(t, "first reply", reply, dms[:4])
		filterAndEnqueue(t, f, p, reply)
		expectFetchCalls(t, rec, fetchCall{p, hs[4:]})
		expectAnnouncers(t, f, hs[9], p, q)
		expectFetchState(t, f, hs[9], "in-flight", 2)

		// The follow-up gets a full timeout of its own.
		e.clk.Advance(protocol.FetcherAnnounceFetchTimeout - time.Millisecond)
		f.ExpireAnnouncesForTest()
		expectFetchCalls(t, rec)

		reply = serveBlocks(t, have, hs[4:])
		expectMomentums(t, "second reply", reply, dms[4:8])
		filterAndEnqueue(t, f, p, reply)
		expectFetchCalls(t, rec, fetchCall{p, hs[8:]})

		filterAndEnqueue(t, f, p, serveBlocks(t, have, hs[8:]))
		expectFetchCalls(t, rec)
		if got := f.QueuedLen(); got != len(hs) {
			t.Fatalf("QueuedLen = %d, want %d", got, len(hs))
		}
		expectAnnounceState(t, f, 0, nil)
	})

	t.Run("a hash the reply skipped waits for its timeout, then goes to the alternate", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		hs, dms := e.chainOf(4, 530000, 0)
		p, q := makeNodeID(5301), makeNodeID(5302)

		f.Notify(p, hs)
		f.Notify(q, hs)
		expectFetchCalls(t, rec, fetchCall{p, hs})

		// p lacks hs[1] and its reply stops after hs[2]: only the tail after
		// the last answered hash is asked again.
		filterAndEnqueue(t, f, p, []*nom.DetailedMomentum{dms[0], dms[2]})
		expectFetchCalls(t, rec, fetchCall{p, hs[3:]})
		expectFetchState(t, f, hs[1], "in-flight", 1)
		expectAnnouncers(t, f, hs[1], p, q)

		filterAndEnqueue(t, f, p, dms[3:])
		expectFetchCalls(t, rec)

		e.clk.Advance(protocol.FetcherAnnounceFetchTimeout)
		f.ExpireAnnouncesForTest()
		expectFetchCalls(t, rec, fetchCall{q, hs[1:2]})
		expectAnnouncers(t, f, hs[1], q)
	})

	t.Run("a trickling announcer gets a bounded number of follow-ups", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		const n = protocol.FetcherMaxPartialResends + 3
		hs, dms := e.chainOf(n, 540000, 0)
		p, q := makeNodeID(5401), makeNodeID(5402)

		f.Notify(p, hs)
		f.Notify(q, hs)
		expectFetchCalls(t, rec, fetchCall{p, hs})

		// p answers every request with its first momentum only. Each answer
		// earns the rest one follow-up, until the follow-ups are used up.
		for i := range protocol.FetcherMaxPartialResends {
			filterAndEnqueue(t, f, p, dms[i:i+1])
			expectFetchCalls(t, rec, fetchCall{p, hs[i+1:]})
			expectFetchState(t, f, hs[n-1], "in-flight", uint32(i+2))
		}
		filterAndEnqueue(t, f, p, dms[protocol.FetcherMaxPartialResends:protocol.FetcherMaxPartialResends+1])
		expectFetchCalls(t, rec, fetchCall{q, hs[protocol.FetcherMaxPartialResends+1:]})
		expectAnnouncers(t, f, hs[n-1], q)
	})
}

// Codex #7: a hash that is already canonical neither costs an announcer an
// allowance unit nor stays tracked.
func TestFetcherNotifySkipsCanonicalHashesBeforeCharging(t *testing.T) {
	e := newRetryFetcherEnv()
	f, rec := e.f, e.rec
	a, b := makeNodeID(5501), makeNodeID(5502)
	h, g := makeHash(5501), makeHash(5502)

	// b holds all but one unit of its allowance.
	filler := make([]types.Hash, protocol.FetcherMaxAnnouncesPerPeer-1)
	for i := range filler {
		filler[i] = makeHash(uint64(550000 + i))
	}
	f.Notify(b, filler)
	f.Notify(a, []types.Hash{h, g})
	rec.take()

	// h was imported meanwhile. Announcing [h g] must spend b's last unit on
	// g, not on h, and stop tracking h.
	e.markKnown(h)
	if n := f.Notify(b, []types.Hash{h, g}); n != 0 {
		t.Fatalf("Notify(b) scheduled %d, want 0", n)
	}
	expectFetchCalls(t, rec)
	if _, _, ok := f.AnnouncersForTest(h); ok {
		t.Fatalf("%s still tracked after it became canonical", hashLabel(h))
	}
	expectAnnouncers(t, f, g, a, b)
	expectAnnounceState(t, f, protocol.FetcherMaxAnnouncesPerPeer, map[p2p.NodeID]int{
		a: 1,
		b: protocol.FetcherMaxAnnouncesPerPeer,
	})
}

// Codex #9: retries that fail over together are written in a deterministic
// order, announcement order within a peer and peers in the order they were
// first given a hash, whatever Go's map iteration order.
func TestFetcherWritesRetriesInAnnouncementOrder(t *testing.T) {
	for range 20 {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		h1, h2, h3, h4 := makeHash(5601), makeHash(5602), makeHash(5603), makeHash(5604)
		a, b, c := makeNodeID(5601), makeNodeID(5602), makeNodeID(5603)

		f.Notify(a, []types.Hash{h1, h2, h3, h4})
		f.Notify(b, []types.Hash{h1, h3, h4})
		f.Notify(c, []types.Hash{h2})
		expectFetchCalls(t, rec, fetchCall{a, []types.Hash{h1, h2, h3, h4}})

		e.clk.Advance(protocol.FetcherAnnounceFetchTimeout)
		f.ExpireAnnouncesForTest()
		expectFetchCalls(t, rec,
			fetchCall{b, []types.Hash{h1, h3, h4}},
			fetchCall{c, []types.Hash{h2}})

		// Dropping b forgets the hashes only it had left.
		f.UnregisterPeer(b)
		expectFetchCalls(t, rec)
		expectAnnounceState(t, f, 1, map[p2p.NodeID]int{c: 1})
	}
}
