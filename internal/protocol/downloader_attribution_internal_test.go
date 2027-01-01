package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon/internal/common"
	"github.com/zenon-network/go-zenon/internal/consensus/engine"
	"github.com/zenon-network/go-zenon/internal/nom"
	"github.com/zenon-network/go-zenon/internal/p2p"
	"github.com/zenon-network/go-zenon/internal/types"
	"github.com/zenon-network/go-zenon/internal/vm/vmerr"
)

// LUP-184 regression tests for Downloader.DeliverBlocks: a BlocksMsg item is
// taken only when the delivering peer was asked for its hash, a requested item
// that is not what its hash names is held against its deliverer alone, and
// hedged duplicate deliveries from two requested peers keep working.

type attrStubPeer struct {
	id p2p.NodeID

	mu     sync.Mutex
	disc   bool
	reason p2p.DiscReason
}

func newAttrStubPeer(n uint64) *attrStubPeer { return &attrStubPeer{id: attrNodeID(n)} }

func (p *attrStubPeer) ID() p2p.NodeID                               { return p.id }
func (p *attrStubPeer) Head() (types.Hash, uint64)                   { return types.ZeroHash, 1_000 }
func (p *attrStubPeer) RequestHashesFromNumber(uint64, uint64) error { return nil }
func (p *attrStubPeer) RequestHashes(types.Hash, uint64) error       { return nil }
func (p *attrStubPeer) RequestBlocks([]types.Hash) error             { return nil }
func (p *attrStubPeer) String() string                               { return p.id.ShortHex() }

func (p *attrStubPeer) Disconnect(reason p2p.DiscReason) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.disc, p.reason = true, reason
}

func (p *attrStubPeer) disconnected() (bool, p2p.DiscReason) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.disc, p.reason
}

func (p *attrStubPeer) mustBeConnected(t *testing.T, what string) {
	t.Helper()
	p.expectDisc(t, what, false)
}

func (p *attrStubPeer) mustBeDropped(t *testing.T, what string) {
	t.Helper()
	p.expectDisc(t, what, true)
}

func (p *attrStubPeer) expectDisc(t *testing.T, what string, want bool) {
	t.Helper()
	got, reason := p.disconnected()
	if got != want {
		t.Fatalf("%s: %s disconnected = %v (reason %v), want %v", what, p, got, reason, want)
	}
	if want && reason != p2p.DiscUselessPeer {
		t.Fatalf("%s: %s disconnect reason = %v, want DiscUselessPeer", what, p, reason)
	}
}

func attrNodeID(n uint64) p2p.NodeID {
	var id p2p.NodeID
	id[0] = 0xa7
	binary.BigEndian.PutUint64(id[56:64], n)
	return id
}

// attrChain returns count momentums at heights 2.. that are each what their
// hash names, each committing to one account block it carries.
func attrChain(count int) []*nom.DetailedMomentum {
	prev := types.Hash{0x01}
	out := make([]*nom.DetailedMomentum, 0, count)
	for i := 0; i < count; i++ {
		blk := &nom.AccountBlock{Address: types.Address{0x11, byte(i)}, Height: 1, Hash: types.Hash{0x22, byte(i)}}
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 3,
			Height:          uint64(2 + i),
			PreviousHash:    prev,
			TimestampUnix:   uint64(1_000 + 10*i),
			Content:         nom.MomentumContent{blk.Header()},
		}
		m.Hash = m.ComputeHash()
		out = append(out, &nom.DetailedMomentum{Momentum: m, AccountBlocks: []*nom.AccountBlock{blk}})
		prev = m.Hash
	}
	return out
}

// forgedUnder returns bytes that claim dm's hash but are a different momentum.
func forgedUnder(dm *nom.DetailedMomentum) *nom.DetailedMomentum {
	m := dm.Momentum.Copy()
	m.PreviousHash = types.Hash{0xde, 0xad}
	return &nom.DetailedMomentum{Momentum: m, AccountBlocks: dm.AccountBlocks}
}

// bodyNotContent returns dm's genuine header with a body that is not the
// content the header commits to: a different account block in its place.
func bodyNotContent(dm *nom.DetailedMomentum) *nom.DetailedMomentum {
	other := &nom.AccountBlock{Address: types.Address{0x99}, Height: 1, Hash: types.Hash{0x99}}
	return &nom.DetailedMomentum{Momentum: dm.Momentum.Copy(), AccountBlocks: []*nom.AccountBlock{other}}
}

type attrFixture struct {
	t      *testing.T
	d      *Downloader
	q      *PeerQuarantine
	clk    *common.MockClock
	chain  []*nom.DetailedMomentum
	origin *attrStubPeer

	mu      sync.Mutex
	dropped []p2p.NodeID
}

func newAttrFixture(t *testing.T, chainLen int, origin *attrStubPeer, others ...*attrStubPeer) *attrFixture {
	t.Helper()
	clk := common.NewMockClock(time.Unix(1_700_000_000, 0).UTC())
	f := &attrFixture{t: t, clk: clk, chain: attrChain(chainLen), origin: origin}
	f.q = NewPeerQuarantine(PeerQuarantineTTL, PeerQuarantineCap, clk)
	f.d = NewDownloader(DownloaderConfig{
		Quarantine: f.q,
		OnDropPeer: func(id p2p.NodeID, _ p2p.DiscReason) {
			f.mu.Lock()
			f.dropped = append(f.dropped, id)
			f.mu.Unlock()
		},
		Clock: clk,
	})
	f.d.RegisterPeer(origin)
	for _, p := range others {
		f.d.RegisterPeer(p)
	}

	// A session anchored on origin with every chain hash queued, as after
	// DeliverHashes from origin.
	f.d.mu.Lock()
	f.d.syncing = true
	f.d.sessionOrigin = origin.id
	f.d.sessionOriginPeer = origin
	f.d.sessionProgress = clk.Now()
	for _, dm := range f.chain {
		if f.d.insertOrderedHashLocked(dm.Momentum.Hash, dm.Momentum.Height) {
			f.d.hashQueueSet[dm.Momentum.Hash] = dm.Momentum.Height
		}
	}
	f.d.mu.Unlock()
	return f
}

// dispatch records an in-flight GetBlocksMsg to p for the chain momentums at
// the given indexes, as SynchroniseWith step 5 does.
func (f *attrFixture) dispatch(p *attrStubPeer, idx ...int) *blockReq {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	req := &blockReq{peerID: p.id, sentAt: f.clk.Now()}
	for _, i := range idx {
		req.hashes = append(req.hashes, f.chain[i].Momentum.Hash)
	}
	f.d.peerBlockReqs[p.id] = append(f.d.peerBlockReqs[p.id], req)
	for _, h := range req.hashes {
		f.d.pendingBlocks[h] = req
	}
	return req
}

func (f *attrFixture) hash(i int) types.Hash { return f.chain[i].Momentum.Hash }

func (f *attrFixture) expectCached(i int, from *attrStubPeer, what string) {
	f.t.Helper()
	f.d.mu.Lock()
	cb, ok := f.d.blockCache[f.hash(i)]
	f.d.mu.Unlock()
	if !ok {
		f.t.Fatalf("%s: height %d not cached", what, f.chain[i].Momentum.Height)
	}
	if cb.origin != from.id {
		f.t.Fatalf("%s: height %d attributed to %s, want %s", what, f.chain[i].Momentum.Height, cb.origin.ShortHex(), from)
	}
	if cb.dm != f.chain[i] {
		f.t.Fatalf("%s: height %d cached bytes are not the momentum its hash names", what, f.chain[i].Momentum.Height)
	}
}

func (f *attrFixture) expectNotCached(i int, what string) {
	f.t.Helper()
	f.d.mu.Lock()
	_, ok := f.d.blockCache[f.hash(i)]
	f.d.mu.Unlock()
	if ok {
		f.t.Fatalf("%s: height %d must not be cached", what, f.chain[i].Momentum.Height)
	}
}

func (f *attrFixture) expectPending(i int, req *blockReq, what string) {
	f.t.Helper()
	f.d.mu.Lock()
	got := f.d.pendingBlocks[f.hash(i)]
	f.d.mu.Unlock()
	if got != req {
		f.t.Fatalf("%s: pendingBlocks[height %d] = %p, want %p", what, f.chain[i].Momentum.Height, got, req)
	}
}

func (f *attrFixture) expectInFlight(p *attrStubPeer, want int, what string) {
	f.t.Helper()
	f.d.mu.Lock()
	got := len(f.d.peerBlockReqs[p.id])
	f.d.mu.Unlock()
	if got != want {
		f.t.Fatalf("%s: %s has %d in-flight requests, want %d", what, p, got, want)
	}
}

func (f *attrFixture) lastDelivered(p *attrStubPeer) time.Time {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	return f.d.peers[p.id].lastDeliveredAt
}

func (f *attrFixture) expectUntouched(p *attrStubPeer, what string) {
	f.t.Helper()
	p.mustBeConnected(f.t, what)
	if f.q.IsQuarantined(p.id) {
		f.t.Fatalf("%s: %s must not be quarantined", what, p)
	}
	if f.d.IsUnproductive(p.id) {
		f.t.Fatalf("%s: %s must not be marked unproductive", what, p)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range f.dropped {
		if id == p.id {
			f.t.Fatalf("%s: %s must not be dropped", what, p)
		}
	}
}

func (f *attrFixture) expectRejected(p *attrStubPeer, what string) {
	f.t.Helper()
	p.mustBeDropped(f.t, what)
	if !f.q.IsQuarantined(p.id) {
		f.t.Fatalf("%s: %s must be quarantined", what, p)
	}
	if !f.d.IsUnproductive(p.id) {
		f.t.Fatalf("%s: %s must be marked unproductive", what, p)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.dropped) != 1 || f.dropped[0] != p.id {
		f.t.Fatalf("%s: dropped = %v, want exactly [%s]", what, f.dropped, p)
	}
}

// (a) Blocks nobody asked their deliverer for are ignored: they are never
// cached under a queued hash, never clear the requester's pending entry,
// never consume the deliverer's own unrelated request and never feed its
// metrics. That holds for forged and for genuine bytes alike.
func TestDeliverBlocks_LUP184_UnsolicitedBlocksDoNotPoisonQueuedHashes(t *testing.T) {
	origin, helper, stranger := newAttrStubPeer(1), newAttrStubPeer(2), newAttrStubPeer(3)
	f := newAttrFixture(t, 4, origin, helper, stranger)
	originReq := f.dispatch(origin, 0, 1)
	helperReq := f.dispatch(helper, 2, 3)

	unsolicited := []struct {
		name   string
		from   *attrStubPeer
		blocks []*nom.DetailedMomentum
	}{
		{"stranger: forged bytes under a hash queued for origin", stranger, []*nom.DetailedMomentum{forgedUnder(f.chain[0])}},
		{"stranger: genuine bytes under a hash queued for origin", stranger, []*nom.DetailedMomentum{f.chain[0], f.chain[1]}},
		{"stranger: genuine bytes under a hash requested from helper", stranger, []*nom.DetailedMomentum{f.chain[2]}},
		{"helper: forged bytes under a hash requested from origin", helper, []*nom.DetailedMomentum{forgedUnder(f.chain[0])}},
		{"helper: genuine bytes under a hash requested from origin", helper, []*nom.DetailedMomentum{f.chain[0], f.chain[1]}},
		{"origin: genuine bytes under a hash requested from helper", origin, []*nom.DetailedMomentum{f.chain[3]}},
	}
	for _, tc := range unsolicited {
		if n := f.d.DeliverBlocks(tc.from.id, tc.blocks); n != 0 {
			t.Fatalf("%s: DeliverBlocks = %d, want 0", tc.name, n)
		}
		for i := range f.chain {
			f.expectNotCached(i, tc.name)
		}
		f.expectPending(0, originReq, tc.name)
		f.expectPending(1, originReq, tc.name)
		f.expectPending(2, helperReq, tc.name)
		f.expectPending(3, helperReq, tc.name)
		f.expectInFlight(origin, 1, tc.name)
		f.expectInFlight(helper, 1, tc.name)
		for _, p := range []*attrStubPeer{origin, helper, stranger} {
			f.expectUntouched(p, tc.name)
			if !f.lastDelivered(p).IsZero() {
				t.Fatalf("%s: unsolicited delivery fed %s metrics", tc.name, p)
			}
		}
	}

	// helper answers its own request and pads it with a block it was not
	// asked for: only the requested block is taken.
	if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{f.chain[2], f.chain[0]}); n != 1 {
		t.Fatalf("helper reply with one requested block: DeliverBlocks = %d, want 1", n)
	}
	f.expectCached(2, helper, "helper reply")
	f.expectNotCached(0, "helper padding")
	f.expectPending(0, originReq, "helper padding")
	f.expectPending(3, nil, "helper tail reclaimed")
	f.expectInFlight(helper, 0, "helper reply consumed")
	f.expectInFlight(origin, 1, "helper reply")

	// The requested deliverer of the queued hashes is the one credited.
	if n := f.d.DeliverBlocks(origin.id, []*nom.DetailedMomentum{f.chain[0], f.chain[1]}); n != 2 {
		t.Fatalf("origin reply: DeliverBlocks = %d, want 2", n)
	}
	f.expectCached(0, origin, "origin reply")
	f.expectCached(1, origin, "origin reply")
	f.expectInFlight(origin, 0, "origin reply consumed")
	for _, p := range []*attrStubPeer{origin, helper, stranger} {
		f.expectUntouched(p, "after legitimate replies")
	}
}

// (b) A requested block that is not what its hash names is held against the
// peer that delivered it, and only that peer: its reply is discarded, its
// earlier deliveries purged, its requests reclaimed for re-dispatch, and it
// is quarantined and dropped. The honest origin is neither dropped,
// quarantined, backed off nor rejected, and its pending request is intact.
func TestDeliverBlocks_LUP184_ForgedHelperBlockBlamesOnlyItsDeliverer(t *testing.T) {
	forgeries := []struct {
		name  string
		forge func(*nom.DetailedMomentum) *nom.DetailedMomentum
	}{
		{"header-does-not-hash-to-listed-hash", forgedUnder},
		{"body-is-not-the-committed-content", bodyNotContent},
		{"height-zero-under-listed-hash", func(dm *nom.DetailedMomentum) *nom.DetailedMomentum {
			m := dm.Momentum.Copy()
			m.Height = 0
			return &nom.DetailedMomentum{Momentum: m, AccountBlocks: dm.AccountBlocks}
		}},
	}
	for _, fc := range forgeries {
		t.Run(fc.name, func(t *testing.T) {
			origin, helper := newAttrStubPeer(1), newAttrStubPeer(2)
			f := newAttrFixture(t, 5, origin, helper)
			originReq := f.dispatch(origin, 0, 1)
			f.dispatch(helper, 4)
			if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{f.chain[4]}); n != 1 {
				t.Fatalf("helper's first genuine reply: DeliverBlocks = %d, want 1", n)
			}
			f.expectCached(4, helper, "helper's first reply")
			f.dispatch(helper, 2, 3)

			forged := fc.forge(f.chain[2])
			if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{forged, f.chain[3]}); n != 0 {
				t.Fatalf("forged helper reply: DeliverBlocks = %d, want 0", n)
			}
			for i := 2; i <= 4; i++ {
				f.expectNotCached(i, "after forged helper reply")
				f.expectPending(i, nil, "helper hashes reclaimed")
			}
			f.expectInFlight(helper, 0, "helper requests reclaimed")
			f.expectRejected(helper, "forged helper reply")

			f.expectUntouched(origin, "forged helper reply")
			f.expectPending(0, originReq, "origin request")
			f.expectPending(1, originReq, "origin request")
			f.expectInFlight(origin, 1, "origin request")
			f.d.mu.Lock()
			rejected := f.d.originRejected
			f.d.mu.Unlock()
			if rejected {
				t.Fatalf("a helper's forged delivery must not reject the session origin")
			}

			// Anything the dropped helper sends afterwards is unsolicited.
			if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{f.chain[2]}); n != 0 {
				t.Fatalf("late reply from rejected helper: DeliverBlocks = %d, want 0", n)
			}
			// The origin's reply is taken as usual.
			if n := f.d.DeliverBlocks(origin.id, []*nom.DetailedMomentum{f.chain[0], f.chain[1]}); n != 2 {
				t.Fatalf("origin reply: DeliverBlocks = %d, want 2", n)
			}
			f.expectCached(0, origin, "origin reply")
			f.expectCached(1, origin, "origin reply")
		})
	}
}

// The session origin is not exempt: a forged reply from it rejects the
// session origin.
func TestDeliverBlocks_LUP184_ForgedOriginBlockRejectsOrigin(t *testing.T) {
	origin, helper := newAttrStubPeer(1), newAttrStubPeer(2)
	f := newAttrFixture(t, 3, origin, helper)
	f.dispatch(origin, 0, 1)
	helperReq := f.dispatch(helper, 2)

	if n := f.d.DeliverBlocks(origin.id, []*nom.DetailedMomentum{forgedUnder(f.chain[0]), f.chain[1]}); n != 0 {
		t.Fatalf("forged origin reply: DeliverBlocks = %d, want 0", n)
	}
	f.expectRejected(origin, "forged origin reply")
	f.expectUntouched(helper, "forged origin reply")
	f.expectPending(2, helperReq, "helper request")
	f.d.mu.Lock()
	rejected := f.d.originRejected
	f.d.mu.Unlock()
	if !rejected {
		t.Fatalf("a forged delivery from the session origin must reject the session")
	}
}

// (c) A hedged hash requested from two peers is taken from whichever answers
// first, and the second requested answer is a harmless duplicate: both
// requests complete, neither peer is penalised, and the block stays
// attributed to its first deliverer.
func TestDeliverBlocks_LUP184_HedgedDuplicateFromBothRequestedPeers(t *testing.T) {
	for _, slowFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("slow-peer-answers-first=%v", slowFirst), func(t *testing.T) {
			origin, slow, fast := newAttrStubPeer(1), newAttrStubPeer(2), newAttrStubPeer(3)
			f := newAttrFixture(t, 3, origin, slow, fast)
			f.dispatch(slow, 1, 2)
			f.clk.Advance(BlockSoftTTL)
			hedge := f.dispatch(fast, 1, 2) // BlockSoftTTL re-dispatch
			f.expectPending(1, hedge, "hedged")

			first, second := slow, fast
			if !slowFirst {
				first, second = fast, slow
			}
			reply := []*nom.DetailedMomentum{f.chain[1], f.chain[2]}
			if n := f.d.DeliverBlocks(first.id, reply); n != 2 {
				t.Fatalf("first requested reply: DeliverBlocks = %d, want 2", n)
			}
			// The hedged hashes are the newer request's: the slow peer
			// answering first must not clear them, while the hedge
			// answering first completes them.
			var stillPending *blockReq
			if first == slow {
				stillPending = hedge
			}
			f.expectPending(1, stillPending, "after the first requested reply")
			f.expectPending(2, stillPending, "after the first requested reply")
			if n := f.d.DeliverBlocks(second.id, reply); n != 0 {
				t.Fatalf("duplicate requested reply: DeliverBlocks = %d, want 0", n)
			}
			f.expectCached(1, first, "hedged")
			f.expectCached(2, first, "hedged")
			f.expectPending(1, nil, "hedged")
			f.expectPending(2, nil, "hedged")
			for _, p := range []*attrStubPeer{origin, slow, fast} {
				f.expectInFlight(p, 0, "hedged")
				f.expectUntouched(p, "hedged")
			}
			for _, p := range []*attrStubPeer{slow, fast} {
				if f.lastDelivered(p).IsZero() {
					t.Fatalf("requested reply from %s must count as a delivery", p)
				}
			}
		})
	}
}

func TestBatchAttribution_LUP184_Culprit(t *testing.T) {
	session, helper := attrNodeID(1), attrNodeID(2)
	chain := attrChain(3)
	signedBad := attrChain(3)
	signedBad[1].Momentum.Data = []byte{0x01}
	signedBad[1].Momentum.Hash = signedBad[1].Momentum.ComputeHash()
	forged := []*nom.DetailedMomentum{chain[0], forgedUnder(chain[1]), chain[2]}
	notChaining := []*nom.DetailedMomentum{chain[0], chain[2]}
	attr := BatchAttribution{Session: session, Deliverers: []p2p.NodeID{session, helper, session}}

	// Issue #373: an authenticated deterministic-refusal mismatch is decided
	// by the listed hash (which names bytes every honest node refuses), so the
	// session that listed it is answerable, not the peer that delivered the
	// batch.
	refusalMismatch := vmerr.NewAutoReceiveMismatchError(vmerr.ErrAutoReceiveHashMismatch, "test: deterministic refusal")
	refusalMismatch.Refusal = vmerr.ErrPermissionDenied

	cases := []struct {
		name  string
		attr  BatchAttribution
		batch []*nom.DetailedMomentum
		idx   int
		err   error
		want  p2p.NodeID
	}{
		{"bytes not what their hash names", attr, forged, 1, vmerr.ErrMHashInvalid, helper},
		{"signature over genuine header", attr, chain, 1, vmerr.ErrMSignatureInvalid, helper},
		{"producer of genuine header", attr, chain, 1, engine.ErrMProducerInvalid, helper},
		{"uncommitted body", attr, chain, 1, vmerr.UncommittedBodyError(vmerr.ErrMDataMustBeZero), helper},
		{"pure hash-committed header verdict", attr, signedBad, 1, vmerr.ErrMDataMustBeZero, session},
		{"authenticated deterministic-refusal mismatch", attr, chain, 1, refusalMismatch, session},
		{"remembered rejected hash", attr, chain, 1, ErrBatchRejectedCandidate, session},
		{"hash list does not chain", BatchAttribution{Session: session, Deliverers: []p2p.NodeID{helper, helper}}, notChaining, 1, ErrBatchNonContiguous, session},
		{"does not chain because of forged bytes", attr, forged, 2, ErrBatchNonContiguous, helper},
		{"no deliverer recorded", BatchAttribution{Session: session}, chain, 1, vmerr.ErrMSignatureInvalid, session},
		{"index out of range", attr, chain, 7, vmerr.ErrMSignatureInvalid, session},
	}
	for _, tc := range cases {
		if got := tc.attr.culprit(tc.batch, tc.idx, tc.err); got != tc.want {
			t.Errorf("%s: culprit = %s, want %s", tc.name, got.ShortHex(), tc.want.ShortHex())
		}
	}

	if got := attr.from(1).DelivererAt(0); got != helper {
		t.Errorf("from(1).DelivererAt(0) = %s, want helper", got.ShortHex())
	}
	if got := attr.from(5).DelivererAt(0); got != session {
		t.Errorf("from(5).DelivererAt(0) = %s, want session", got.ShortHex())
	}
}

func TestImportFailureCulprit_LUP184(t *testing.T) {
	origin, helper := attrNodeID(1), attrNodeID(2)
	cases := []struct {
		name string
		err  error
		want p2p.NodeID
	}{
		{"rejection belongs to helper", &SideChainRejected{OriginPeer: helper, Cause: vmerr.ErrMSignatureInvalid}, helper},
		{"rejection belongs to origin", &SideChainRejected{OriginPeer: origin, Cause: vmerr.ErrMDataMustBeZero}, origin},
		{"misplaced hash list", ErrBatchMisplaced, origin},
		{"inconclusive hash list", fmt.Errorf("%w: tail 5 <= frontier 7", ErrBatchInconclusive), origin},
		// Nobody is answerable for these, whoever delivered the chunk.
		{"chunk already canonical", ErrBatchAlreadyCanonical, p2p.NodeID{}},
		{"local store failure", errors.New("local store failure"), p2p.NodeID{}},
		{"local I/O failure", fmt.Errorf("pebble: %w", io.ErrUnexpectedEOF), p2p.NodeID{}},
		{"verifier internal error", fmt.Errorf("apply: %w", vmerr.ErrVerifierInternal), p2p.NodeID{}},
		{"rejection naming nobody", &SideChainRejected{Cause: vmerr.ErrMSignatureInvalid}, p2p.NodeID{}},
	}
	for _, tc := range cases {
		if got := importFailureCulprit(origin, tc.err); got != tc.want {
			t.Errorf("%s: culprit = %s, want %s", tc.name, got.ShortHex(), tc.want.ShortHex())
		}
	}
}

// countVerifications replaces the delivery check with one that counts the
// items it is asked to verify.
func (f *attrFixture) countVerifications() *int {
	n := new(int)
	f.d.verifyDelivered = func(dm *nom.DetailedMomentum) error {
		*n++
		return verifyDeliveredMomentum(dm)
	}
	return n
}

func (f *attrFixture) peerRecord(p *attrStubPeer) peerRecord {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	return *f.d.peers[p.id]
}

// An empty BlocksMsg names no hash. From a peer with one request in flight it
// answers that request; from a peer with several it could answer any of them
// (replies need not arrive in request order), so no request is popped and a
// valid reply to a later request is still taken.
func TestDeliverBlocks_LUP184_AmbiguousEmptyReplyPopsNothing(t *testing.T) {
	origin, helper := newAttrStubPeer(1), newAttrStubPeer(2)
	f := newAttrFixture(t, 4, origin, helper)
	req0 := f.dispatch(helper, 0, 1)
	req1 := f.dispatch(helper, 2, 3)

	// The empty reply is req1's, out of order: req0 must survive it.
	if n := f.d.DeliverBlocks(helper.id, nil); n != 0 {
		t.Fatalf("empty reply: DeliverBlocks = %d, want 0", n)
	}
	f.expectInFlight(helper, 2, "ambiguous empty reply")
	f.expectPending(0, req0, "ambiguous empty reply")
	f.expectPending(1, req0, "ambiguous empty reply")
	f.expectPending(2, req1, "ambiguous empty reply")
	f.expectPending(3, req1, "ambiguous empty reply")
	f.d.mu.Lock()
	retry := len(f.d.retryOnOrigin)
	f.d.mu.Unlock()
	if retry != 0 {
		t.Fatalf("ambiguous empty reply re-routed %d hashes to the origin, want 0", retry)
	}
	if got := f.peerRecord(helper).maxInflight; got != 1 {
		t.Fatalf("helper maxInflight after an empty reply = %d, want 1", got)
	}

	// req0's valid reply is still taken in full.
	if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{f.chain[0], f.chain[1]}); n != 2 {
		t.Fatalf("req0 reply after the ambiguous empty reply: DeliverBlocks = %d, want 2", n)
	}
	f.expectCached(0, helper, "req0 reply")
	f.expectCached(1, helper, "req0 reply")
	f.expectInFlight(helper, 1, "req0 reply")
	f.expectPending(2, req1, "req0 reply")

	// With one request left, an empty reply is unambiguous and pops it.
	if n := f.d.DeliverBlocks(helper.id, nil); n != 0 {
		t.Fatalf("unambiguous empty reply: DeliverBlocks = %d, want 0", n)
	}
	f.expectInFlight(helper, 0, "unambiguous empty reply")
	f.expectPending(2, nil, "unambiguous empty reply")
	f.expectPending(3, nil, "unambiguous empty reply")
	f.expectUntouched(helper, "empty replies")
	f.expectUntouched(origin, "empty replies")
}

// The reverse order: the empty reply is req0's and req1's valid reply follows.
func TestDeliverBlocks_LUP184_EmptyThenLaterRequestReply(t *testing.T) {
	origin, helper := newAttrStubPeer(1), newAttrStubPeer(2)
	f := newAttrFixture(t, 4, origin, helper)
	req0 := f.dispatch(helper, 0, 1)
	f.dispatch(helper, 2, 3)

	f.d.DeliverBlocks(helper.id, nil)
	if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{f.chain[2], f.chain[3]}); n != 2 {
		t.Fatalf("req1 reply: DeliverBlocks = %d, want 2", n)
	}
	f.expectCached(2, helper, "req1 reply")
	f.expectCached(3, helper, "req1 reply")
	// req0 is left to BlockHardTTL (or a reply of its own), not guessed away.
	f.expectInFlight(helper, 1, "req1 reply")
	f.expectPending(0, req0, "req1 reply")
	f.expectUntouched(helper, "empty then valid reply")
}

// A reply is matched to a request by the hashes its items claim before any
// item is hashed or verified: a reply from a peer with nothing in flight, or
// naming nothing it was asked for, costs no verification at all, and each
// requested hash is verified once however many copies the reply carries.
func TestDeliverBlocks_LUP184_UnsolicitedRepliesCostNoVerification(t *testing.T) {
	origin, helper, stranger := newAttrStubPeer(1), newAttrStubPeer(2), newAttrStubPeer(3)
	f := newAttrFixture(t, 6, origin, helper, stranger)
	verified := f.countVerifications()
	f.dispatch(origin, 0, 1)
	f.dispatch(helper, 2, 3)

	spam := make([]*nom.DetailedMomentum, 0, 4*len(f.chain))
	for i := 0; i < 4; i++ {
		spam = append(spam, f.chain...)
		for _, dm := range f.chain {
			spam = append(spam, forgedUnder(dm))
		}
	}
	unsolicited := []struct {
		name   string
		from   *attrStubPeer
		blocks []*nom.DetailedMomentum
	}{
		{"peer with nothing in flight", stranger, spam},
		{"peer with nothing in flight, empty reply", stranger, nil},
		{"hashes requested from another peer", helper, []*nom.DetailedMomentum{f.chain[0], forgedUnder(f.chain[1])}},
		{"hashes requested from nobody", helper, []*nom.DetailedMomentum{f.chain[4], forgedUnder(f.chain[5])}},
		{"nil items", helper, []*nom.DetailedMomentum{nil, {}}},
	}
	for _, tc := range unsolicited {
		if n := f.d.DeliverBlocks(tc.from.id, tc.blocks); n != 0 {
			t.Fatalf("%s: DeliverBlocks = %d, want 0", tc.name, n)
		}
		if *verified != 0 {
			t.Fatalf("%s: verified %d items, want 0", tc.name, *verified)
		}
		f.expectInFlight(helper, 1, tc.name)
		f.expectInFlight(origin, 1, tc.name)
		for _, p := range []*attrStubPeer{origin, helper, stranger} {
			f.expectUntouched(p, tc.name)
		}
	}

	// A requested reply padded with copies and unrequested items verifies
	// each requested hash once.
	padded := append([]*nom.DetailedMomentum(nil), spam...)
	padded = append(padded, f.chain[2], f.chain[3])
	if n := f.d.DeliverBlocks(helper.id, padded); n != 2 {
		t.Fatalf("padded requested reply: DeliverBlocks = %d, want 2", n)
	}
	if *verified != 2 {
		t.Fatalf("padded requested reply: verified %d items, want 2", *verified)
	}
	f.expectCached(2, helper, "padded requested reply")
	f.expectCached(3, helper, "padded requested reply")

	f.d.mu.Lock()
	f.d.syncing = false
	f.d.mu.Unlock()
	if n := f.d.DeliverBlocks(origin.id, []*nom.DetailedMomentum{f.chain[0], f.chain[1]}); n != 0 || *verified != 2 {
		t.Fatalf("reply outside a session: DeliverBlocks = %d after %d verifications, want 0 after 2", n, *verified)
	}
}

// The request a reply is matched to must still be live, in the same session,
// once its items are verified: a request made while they were being verified
// does not authorize the earlier delivery.
func TestDeliverBlocks_LUP184_RequestMustOutliveVerification(t *testing.T) {
	t.Run("request reclaimed and re-issued during verification", func(t *testing.T) {
		origin, helper := newAttrStubPeer(1), newAttrStubPeer(2)
		f := newAttrFixture(t, 4, origin, helper)
		f.dispatch(helper, 2, 3)
		var reissued *blockReq
		f.d.verifyDelivered = func(dm *nom.DetailedMomentum) error {
			if reissued == nil {
				// BlockHardTTL reclaims the request and the same hashes
				// are dispatched to helper again.
				f.d.mu.Lock()
				f.d.reclaimPeerRequestsLocked(helper.id)
				f.d.mu.Unlock()
				reissued = f.dispatch(helper, 2, 3)
			}
			return verifyDeliveredMomentum(dm)
		}
		if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{f.chain[2], f.chain[3]}); n != 0 {
			t.Fatalf("reply to a reclaimed request: DeliverBlocks = %d, want 0", n)
		}
		f.expectNotCached(2, "reply to a reclaimed request")
		f.expectNotCached(3, "reply to a reclaimed request")
		f.expectPending(2, reissued, "re-issued request")
		f.expectPending(3, reissued, "re-issued request")
		f.expectInFlight(helper, 1, "re-issued request")
		if !f.lastDelivered(helper).IsZero() {
			t.Fatalf("a reply to a reclaimed request fed helper's metrics")
		}
		// The re-issued request is answered by its own reply.
		if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{f.chain[2], f.chain[3]}); n != 2 {
			t.Fatalf("reply to the re-issued request: DeliverBlocks = %d, want 2", n)
		}
		f.expectInFlight(helper, 0, "re-issued request answered")
	})

	t.Run("session reset during verification", func(t *testing.T) {
		origin, helper := newAttrStubPeer(1), newAttrStubPeer(2)
		f := newAttrFixture(t, 4, origin, helper)
		req := f.dispatch(helper, 2, 3)
		reset := false
		f.d.verifyDelivered = func(dm *nom.DetailedMomentum) error {
			if !reset {
				reset = true
				// The session's queues are reset (rewind or a new session)
				// and, as an adversarial worst case, the very same request
				// object is back in flight for the same hashes.
				f.d.mu.Lock()
				f.d.clearSessionQueuesLocked()
				for _, dm := range f.chain {
					if f.d.insertOrderedHashLocked(dm.Momentum.Hash, dm.Momentum.Height) {
						f.d.hashQueueSet[dm.Momentum.Hash] = dm.Momentum.Height
					}
				}
				f.d.peerBlockReqs[helper.id] = []*blockReq{req}
				for _, h := range req.hashes {
					f.d.pendingBlocks[h] = req
				}
				f.d.mu.Unlock()
			}
			return verifyDeliveredMomentum(dm)
		}
		if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{f.chain[2], f.chain[3]}); n != 0 {
			t.Fatalf("reply verified across a session reset: DeliverBlocks = %d, want 0", n)
		}
		f.expectNotCached(2, "reply verified across a session reset")
		f.expectPending(2, req, "reply verified across a session reset")
		f.expectInFlight(helper, 1, "reply verified across a session reset")
	})
}

// DeliverBlocksClaimed names the session's momentums in every reply, taken or
// not. A reply the session ignores as unsolicited, discards as forged, or
// drops because its request ended while it was verified still carries hashes
// the session imports itself, so the caller keeps them from the Fetcher
// (LUP-186): otherwise a peer could announce those hashes, have the Fetcher
// ask it for them, and get them imported behind the session's back by
// answering with a reply the Downloader does not take.
func TestDeliverBlocksClaimed_LUP184_ClaimsRepliesItDoesNotTake(t *testing.T) {
	origin, helper, stranger := newAttrStubPeer(1), newAttrStubPeer(2), newAttrStubPeer(3)
	f := newAttrFixture(t, 6, origin, helper, stranger)
	stray := attrChain(8)[7] // height 9: not queued by the session
	f.dispatch(origin, 0, 1)
	f.dispatch(helper, 2, 3)

	expect := func(what string, from *attrStubPeer, blocks []*nom.DetailedMomentum, wantAdded int, want ...int) {
		t.Helper()
		added, claimed := f.d.DeliverBlocksClaimed(from.id, blocks)
		if added != wantAdded {
			t.Fatalf("%s: added = %d, want %d", what, added, wantAdded)
		}
		if len(claimed) != len(want) {
			t.Fatalf("%s: claimed %d momentums, want %d", what, len(claimed), len(want))
		}
		for _, i := range want {
			if _, ok := claimed[f.hash(i)]; !ok {
				t.Fatalf("%s: height %d, queued by the session, was not claimed", what, f.chain[i].Momentum.Height)
			}
		}
	}

	expect("peer with nothing in flight", stranger,
		[]*nom.DetailedMomentum{forgedUnder(f.chain[0]), f.chain[2], nil, stray}, 0, 0, 2)
	expect("peer asked for other hashes", helper,
		[]*nom.DetailedMomentum{f.chain[0], f.chain[4], stray}, 0, 0, 4)
	expect("only momentums the session does not hold", helper, []*nom.DetailedMomentum{stray}, 0)
	f.expectInFlight(helper, 1, "unsolicited replies")
	f.expectUntouched(helper, "unsolicited replies")

	// A reply whose request is reclaimed while its items are verified.
	f.d.verifyDelivered = func(dm *nom.DetailedMomentum) error {
		f.d.mu.Lock()
		f.d.reclaimPeerRequestsLocked(helper.id)
		f.d.mu.Unlock()
		return verifyDeliveredMomentum(dm)
	}
	expect("request ended during verification", helper,
		[]*nom.DetailedMomentum{f.chain[2], f.chain[3], stray}, 0, 2, 3)
	f.d.verifyDelivered = verifyDeliveredMomentum
	f.expectNotCached(2, "request ended during verification")

	// A forged reply: discarded, its deliverer rejected, its hashes still the
	// session's.
	f.dispatch(helper, 2, 3)
	expect("forged reply", helper,
		[]*nom.DetailedMomentum{forgedUnder(f.chain[2]), f.chain[3], stray}, 0, 2, 3)
	f.expectRejected(helper, "forged reply")
	f.expectNotCached(2, "forged reply")
	f.expectNotCached(3, "forged reply")

	// A taken reply claims what it cached, and momentums cached before.
	expect("taken reply", origin, []*nom.DetailedMomentum{f.chain[0], f.chain[1], stray}, 2, 0, 1)
	expect("cached momentums from a peer that was not asked", stranger,
		[]*nom.DetailedMomentum{f.chain[1], f.chain[5]}, 0, 1, 5)

	// No session: nothing is claimed.
	f.d.mu.Lock()
	f.d.resetSessionLocked()
	f.d.mu.Unlock()
	expect("no session", origin, []*nom.DetailedMomentum{f.chain[0], f.chain[1]}, 0)
}

// A rejected deliverer is made ineligible in the same critical section that
// reclaims its requests and purges its cached blocks: by the time anything
// else can take mu it has no requests, no cached blocks, no byte budget and
// cannot be picked, and the blocks another peer delivered are untouched.
func TestDeliverBlocks_LUP184_ForgedHelperIneligibleAtOnceAndCacheBytesExact(t *testing.T) {
	origin, helper := newAttrStubPeer(1), newAttrStubPeer(2)
	f := newAttrFixture(t, 6, origin, helper)
	f.dispatch(origin, 0, 1)
	if n := f.d.DeliverBlocks(origin.id, []*nom.DetailedMomentum{f.chain[0], f.chain[1]}); n != 2 {
		t.Fatalf("origin reply: DeliverBlocks = %d, want 2", n)
	}
	f.dispatch(helper, 4, 5)
	if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{f.chain[4], f.chain[5]}); n != 2 {
		t.Fatalf("helper's genuine reply: DeliverBlocks = %d, want 2", n)
	}
	originBytes := estimateDetailedMomentumBytes(f.chain[0]) + estimateDetailedMomentumBytes(f.chain[1])
	helperBytes := estimateDetailedMomentumBytes(f.chain[4]) + estimateDetailedMomentumBytes(f.chain[5])
	f.d.mu.Lock()
	before := f.d.blockCacheBytes
	f.d.mu.Unlock()
	if before != originBytes+helperBytes {
		t.Fatalf("blockCacheBytes = %d, want %d", before, originBytes+helperBytes)
	}
	helperReq := f.dispatch(helper, 2, 3)

	// rejectPeer resolves the deliverer's address first thing after mu is
	// released: observe the state any other goroutine would see then.
	type snapshot struct {
		ineligible bool
		picked     SyncPeer
		inFlight   int
		pending    int
		helperHeld int
		bytes      int64
	}
	var seen *snapshot
	f.d.cfg.PeerAddr = func(id p2p.NodeID) string {
		if id != helper.id || seen != nil {
			return ""
		}
		f.d.mu.Lock()
		defer f.d.mu.Unlock()
		s := &snapshot{
			ineligible: f.d.clock.Now().Before(f.d.peers[helper.id].unproductiveUntil),
			inFlight:   len(f.d.peerBlockReqs[helper.id]),
			bytes:      f.d.blockCacheBytes,
		}
		s.picked, _ = f.d.nextHealthyPeerLocked(origin.id, 0)
		for _, req := range f.d.pendingBlocks {
			if req == helperReq {
				s.pending++
			}
		}
		for _, cb := range f.d.blockCache {
			if cb.origin == helper.id {
				s.helperHeld++
			}
		}
		seen = s
		return "198.51.100.7:35995"
	}

	if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{bodyNotContent(f.chain[2]), f.chain[3]}); n != 0 {
		t.Fatalf("forged helper reply: DeliverBlocks = %d, want 0", n)
	}
	if seen == nil {
		t.Fatalf("rejectPeer never resolved the forger's address")
	}
	switch {
	case !seen.ineligible:
		t.Fatalf("forger was still eligible once mu was released")
	case seen.picked != nil:
		t.Fatalf("dispatch could still pick %v once mu was released", seen.picked.ID().ShortHex())
	case seen.inFlight != 0 || seen.pending != 0:
		t.Fatalf("forger still had %d requests / %d pending hashes once mu was released", seen.inFlight, seen.pending)
	case seen.helperHeld != 0:
		t.Fatalf("forger still had %d cached blocks once mu was released", seen.helperHeld)
	case seen.bytes != originBytes:
		t.Fatalf("blockCacheBytes once mu was released = %d, want exactly the origin's %d", seen.bytes, originBytes)
	}
	f.d.mu.Lock()
	after := f.d.blockCacheBytes
	var sum int64
	for _, cb := range f.d.blockCache {
		sum += cb.bytes
	}
	f.d.mu.Unlock()
	if after != originBytes || sum != originBytes {
		t.Fatalf("blockCacheBytes = %d (entries sum to %d), want %d", after, sum, originBytes)
	}
	f.expectCached(0, origin, "origin's blocks survive the helper's purge")
	f.expectCached(1, origin, "origin's blocks survive the helper's purge")
	f.expectRejected(helper, "forged helper reply")
	f.expectUntouched(origin, "forged helper reply")
}

// Delivery credit and adaptive limits count distinct requested hashes
// answered: copies of one hash in a reply earn nothing more.
func TestDeliverBlocks_LUP184_DuplicateCopiesEarnNoCredit(t *testing.T) {
	origin, padder, honest := newAttrStubPeer(1), newAttrStubPeer(2), newAttrStubPeer(3)
	f := newAttrFixture(t, 5, origin, padder, honest)
	verified := f.countVerifications()
	f.dispatch(padder, 0, 1)
	f.dispatch(honest, 2, 3)
	start := f.peerRecord(padder)

	copies := []*nom.DetailedMomentum{f.chain[0], f.chain[0], f.chain[0], f.chain[0]}
	if n := f.d.DeliverBlocks(padder.id, copies); n != 1 {
		t.Fatalf("four copies of one requested hash: DeliverBlocks = %d, want 1", n)
	}
	if *verified != 1 {
		t.Fatalf("four copies of one requested hash verified %d times, want 1", *verified)
	}
	got := f.peerRecord(padder)
	if got.maxInflight != start.maxInflight || got.batchCap != start.batchCap {
		t.Fatalf("padded half answer grew limits: maxInflight %d -> %d, batchCap %d -> %d",
			start.maxInflight, got.maxInflight, start.batchCap, got.batchCap)
	}
	// One distinct hash over the 1ms floor RTT.
	if want := start.rateEwma*0.7 + 1/0.001*0.3; got.rateEwma != want {
		t.Fatalf("padded reply rateEwma = %v, want %v (one distinct hash)", got.rateEwma, want)
	}
	f.expectPending(1, nil, "unanswered hash released")

	// A complete answer of distinct hashes does grow the pipelining limit.
	before := f.peerRecord(honest)
	if n := f.d.DeliverBlocks(honest.id, []*nom.DetailedMomentum{f.chain[2], f.chain[3]}); n != 2 {
		t.Fatalf("complete reply: DeliverBlocks = %d, want 2", n)
	}
	if after := f.peerRecord(honest); after.maxInflight != before.maxInflight+1 {
		t.Fatalf("complete reply: maxInflight %d -> %d, want +1", before.maxInflight, after.maxInflight)
	}
}

// wireGenesis returns a genesis momentum (height 1) that is what its hash
// names, and the copy of it a BlocksMsg carries: stripped of its content and
// account blocks (P6-13), so it no longer hashes to its hash.
func wireGenesis(t *testing.T) (genuine, wire *nom.DetailedMomentum) {
	t.Helper()
	blk := &nom.AccountBlock{Address: types.Address{0x0e}, Height: 1, Hash: types.Hash{0x0e}}
	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 3,
		Height:          1,
		TimestampUnix:   900,
		Content:         nom.MomentumContent{blk.Header()},
	}
	m.Hash = m.ComputeHash()
	genuine = &nom.DetailedMomentum{Momentum: m, AccountBlocks: []*nom.AccountBlock{blk}}
	payload, err := EncodeBlocksMsg([]*nom.DetailedMomentum{genuine})
	if err != nil {
		t.Fatalf("EncodeBlocksMsg(genesis): %v", err)
	}
	items, err := DecodeBlocksMsg(payload)
	if err != nil || len(items) != 1 {
		t.Fatalf("DecodeBlocksMsg(genesis) = (%d items, %v)", len(items), err)
	}
	wire = items[0]
	if wire.Momentum.Hash != m.Hash || len(wire.Momentum.Content) != 0 || len(wire.AccountBlocks) != 0 {
		t.Fatalf("wire genesis is not the stripped copy: hash %s content %d blocks %d",
			wire.Momentum.Hash, len(wire.Momentum.Content), len(wire.AccountBlocks))
	}
	if err := verifyDeliveredMomentum(wire); err == nil {
		t.Fatalf("wire genesis passes the delivery check; the regression below would prove nothing")
	}
	return genuine, wire
}

// Genesis is trusted local state: a hash list never queues it for download,
// and the content-stripped copy a BlocksMsg carries is ignored rather than
// taken for a forgery, so whoever sends it is never quarantined for it.
func TestDownloader_LUP184_WireGenesisIsNeverRequestedNorBlamed(t *testing.T) {
	gen, wire := wireGenesis(t)

	t.Run("hash list naming genesis at height 1", func(t *testing.T) {
		origin := newAttrStubPeer(1)
		f := newAttrFixture(t, 0, origin)
		next := attrChain(2)
		f.d.mu.Lock()
		f.d.headerQueue = append(f.d.headerQueue, &headerSlot{fromHeight: 1, count: 3, peerID: origin.id, sentAt: f.clk.Now()})
		f.d.mu.Unlock()
		// Newest first: heights 3, 2, 1.
		if n := f.d.DeliverHashes(origin.id, []types.Hash{next[1].Momentum.Hash, next[0].Momentum.Hash, gen.Momentum.Hash}); n != 2 {
			t.Fatalf("DeliverHashes = %d, want 2 (genesis skipped)", n)
		}
		f.d.mu.Lock()
		_, queued := f.d.hashQueueSet[gen.Momentum.Hash]
		order := append([]queuedHash(nil), f.d.blockOrder...)
		f.d.mu.Unlock()
		if queued || len(order) != 2 || order[0].height != 2 || order[1].height != 3 {
			t.Fatalf("queued genesis=%v blockOrder=%v, want heights [2 3] only", queued, order)
		}
		f.expectUntouched(origin, "hash list naming genesis")
	})

	t.Run("BlocksMsg carrying the wire genesis", func(t *testing.T) {
		origin, helper := newAttrStubPeer(1), newAttrStubPeer(2)
		f := newAttrFixture(t, 2, origin, helper)
		verified := f.countVerifications()
		// The worst case: a request somehow names the genesis hash.
		f.d.mu.Lock()
		req := &blockReq{peerID: helper.id, hashes: []types.Hash{gen.Momentum.Hash, f.hash(0)}, sentAt: f.clk.Now()}
		f.d.peerBlockReqs[helper.id] = []*blockReq{req}
		for _, h := range req.hashes {
			f.d.pendingBlocks[h] = req
		}
		f.d.mu.Unlock()

		if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{wire}); n != 0 {
			t.Fatalf("wire genesis alone: DeliverBlocks = %d, want 0", n)
		}
		if *verified != 0 {
			t.Fatalf("wire genesis was verified %d times, want 0", *verified)
		}
		f.expectUntouched(helper, "wire genesis alone")
		f.expectInFlight(helper, 1, "wire genesis alone")

		if n := f.d.DeliverBlocks(helper.id, []*nom.DetailedMomentum{wire, f.chain[0]}); n != 1 {
			t.Fatalf("wire genesis with a requested block: DeliverBlocks = %d, want 1", n)
		}
		if *verified != 1 {
			t.Fatalf("wire genesis with a requested block: verified %d items, want 1", *verified)
		}
		f.expectCached(0, helper, "wire genesis with a requested block")
		f.d.mu.Lock()
		_, cachedGen := f.d.blockCache[gen.Momentum.Hash]
		f.d.mu.Unlock()
		if cachedGen {
			t.Fatalf("wire genesis was cached")
		}
		f.expectUntouched(helper, "wire genesis with a requested block")
		f.expectUntouched(origin, "wire genesis with a requested block")
	})
}
