package libp2p

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

const (
	budgetWaitTimeout = 20 * time.Second
	maxFrame          = int64(p2p.MaxMsgSize)
)

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(budgetWaitTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", budgetWaitTimeout, what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// testCtx is a context that ends with the test, or after budgetWaitTimeout,
// so an acquire that is never woken fails the test instead of hanging it.
func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), budgetWaitTimeout)
	t.Cleanup(cancel)
	return ctx
}

// recvWithin receives one value from ch, failing the test if none arrives
// within budgetWaitTimeout.
func recvWithin[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	timer := time.NewTimer(budgetWaitTimeout)
	defer timer.Stop()
	select {
	case v := <-ch:
		return v
	case <-timer.C:
		t.Fatalf("timed out after %v waiting for %s", budgetWaitTimeout, what)
		panic("unreachable")
	}
}

// --- readByteBudget unit tests ---

type acquireResult struct {
	waited time.Duration
	err    error
}

// acquireAsync runs b.acquire(ctx, n) on its own goroutine and delivers the
// result on the returned channel.
func acquireAsync(ctx context.Context, b *readByteBudget, n int64) <-chan acquireResult {
	got := make(chan acquireResult, 1)
	go func() {
		w, err := b.acquire(ctx, n)
		got <- acquireResult{w, err}
	}()
	return got
}

func TestReadByteBudgetAdmissionWaitAndExactRelease(t *testing.T) {
	t.Parallel()
	ctx := testCtx(t)
	b := newReadByteBudget(100)

	if waited, err := b.acquire(ctx, 60); err != nil || waited != 0 {
		t.Fatalf("acquire(60) on empty budget: waited=%v err=%v", waited, err)
	}
	if waited, err := b.acquire(ctx, 0); err != nil || waited != 0 {
		t.Fatalf("acquire(0): waited=%v err=%v", waited, err)
	}
	if waited, err := b.acquire(ctx, 40); err != nil || waited != 0 {
		t.Fatalf("acquire(40) filling budget exactly to its limit: waited=%v err=%v", waited, err)
	}
	if used, waiting := b.snapshot(); used != 100 || waiting {
		t.Fatalf("snapshot = (%d, %v), want (100, false)", used, waiting)
	}

	// Over the limit: acquire parks until enough is released.
	got := acquireAsync(ctx, b, 50)
	waitUntil(t, "acquire(50) to park", func() bool { _, w := b.snapshot(); return w })
	parkSeen := time.Now()
	b.release(40) // 60 + 50 > 100: still parked
	time.Sleep(20 * time.Millisecond)
	select {
	case r := <-got:
		t.Fatalf("acquire(50) admitted with 60/100 held: %+v", r)
	default:
	}
	releasedAt := time.Now()
	b.release(60)
	r := recvWithin(t, "acquire(50) to be woken by release", got)
	if r.err != nil {
		t.Fatalf("parked acquire(50): err=%v", r.err)
	}
	// waited covers at least every instant the test saw acquire parked.
	if min := releasedAt.Sub(parkSeen); r.waited < min {
		t.Fatalf("parked acquire(50) reported waited=%v, but was seen parked for at least %v", r.waited, min)
	}
	if used, waiting := b.snapshot(); used != 50 || waiting {
		t.Fatalf("snapshot = (%d, %v), want (50, false)", used, waiting)
	}

	// An empty budget admits even a reservation larger than the limit, so a
	// frame can never deadlock the peer.
	b.release(50)
	if waited, err := b.acquire(ctx, 150); err != nil || waited != 0 {
		t.Fatalf("oversize acquire on empty budget: waited=%v err=%v", waited, err)
	}
	got = acquireAsync(ctx, b, 1)
	waitUntil(t, "acquire(1) to park behind oversize hold", func() bool { _, w := b.snapshot(); return w })
	b.release(150)
	if r := recvWithin(t, "acquire(1) after oversize release", got); r.err != nil || r.waited <= 0 {
		t.Fatalf("acquire(1) after oversize release: %+v", r)
	}
	b.release(1)
	if used, _ := b.snapshot(); used != 0 {
		t.Fatalf("used = %d after releasing everything, want 0", used)
	}
}

func TestReadByteBudgetCancelWhileParked(t *testing.T) {
	t.Parallel()
	b := newReadByteBudget(10)
	if _, err := b.acquire(testCtx(t), 10); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(testCtx(t))
	defer cancel()
	got := acquireAsync(ctx, b, 1)
	waitUntil(t, "acquire to park", func() bool { _, w := b.snapshot(); return w })
	cancel()
	r := recvWithin(t, "cancel to unblock parked acquire", got)
	if !errors.Is(r.err, context.Canceled) {
		t.Fatalf("cancelled acquire returned %v, want context.Canceled", r.err)
	}
	if r.waited <= 0 {
		t.Fatalf("cancelled acquire reported waited=%v, want > 0", r.waited)
	}
	// A cancelled acquire reserves nothing.
	if used, waiting := b.snapshot(); used != 10 || waiting {
		t.Fatalf("snapshot = (%d, %v) after cancelled acquire, want (10, false)", used, waiting)
	}
	// A stale wake-up token from releases while nobody waits must not break
	// later accounting.
	b.release(10)
	b.release(0)
	if waited, err := b.acquire(testCtx(t), 10); err != nil || waited != 0 {
		t.Fatalf("acquire after cancel: waited=%v err=%v", waited, err)
	}
	b.release(10)
	if used, _ := b.snapshot(); used != 0 {
		t.Fatalf("used = %d, want 0", used)
	}
}

// One producer (like readLoop) and several consumers (like ReadMsg callers and
// the teardown drain) race on the budget. The cap must hold at every instant
// and every byte must come back.
func TestReadByteBudgetConcurrentProducerConsumersNeverExceedLimit(t *testing.T) {
	t.Parallel()
	const (
		limit     = 1 << 16
		frames    = 4000
		consumers = 4
	)
	ctx := testCtx(t)
	b := newReadByteBudget(limit)
	queue := make(chan int64, libp2pReadQueueSize)
	// Close the queue on every exit path, so a failing producer never leaves
	// the consumers blocked.
	var closeOnce sync.Once
	closeQueue := func() { closeOnce.Do(func() { close(queue) }) }
	defer closeQueue()
	var (
		mu       sync.Mutex
		released int64
		over     int64
	)
	checkCap := func() {
		if used, _ := b.snapshot(); used > limit {
			mu.Lock()
			over = used
			mu.Unlock()
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < consumers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range queue {
				checkCap()
				b.release(n)
				mu.Lock()
				released += n
				mu.Unlock()
			}
		}()
	}
	rng := rand.New(rand.NewSource(42))
	var acquired int64
	for i := 0; i < frames; i++ {
		n := rng.Int63n(limit + 1) // includes 0 and exactly limit
		if _, err := b.acquire(ctx, n); err != nil {
			t.Fatalf("acquire #%d (%d bytes): %v", i, n, err)
		}
		checkCap()
		acquired += n
		select {
		case queue <- n:
		case <-ctx.Done():
			t.Fatalf("enqueue #%d: %v", i, ctx.Err())
		}
	}
	closeQueue()
	consumersDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(consumersDone)
	}()
	recvWithin(t, "consumers to drain the queue", consumersDone)

	if over != 0 {
		t.Fatalf("budget exceeded its limit: observed used=%d > %d", over, limit)
	}
	if released != acquired {
		t.Fatalf("released %d bytes, acquired %d", released, acquired)
	}
	if used, waiting := b.snapshot(); used != 0 || waiting {
		t.Fatalf("final snapshot = (%d, %v), want (0, false)", used, waiting)
	}
}

// --- libp2pPeer read path over a real noise+yamux stream pair ---

// recordingStream wraps the libp2pPeer's end of the stream and records what
// readLoop does with it: every byte it reads, whether a Read is in progress,
// and every read deadline it sets.
type recordingStream struct {
	network.Stream

	mu        sync.Mutex
	bytesRead int64
	inRead    int
	deadlines []deadlineRecord
}

type deadlineRecord struct {
	at       time.Time // when SetReadDeadline was called
	deadline time.Time // the deadline it set
}

func (s *recordingStream) Read(b []byte) (int, error) {
	s.mu.Lock()
	s.inRead++
	s.mu.Unlock()
	n, err := s.Stream.Read(b)
	s.mu.Lock()
	s.inRead--
	s.bytesRead += int64(n)
	s.mu.Unlock()
	return n, err
}

func (s *recordingStream) SetReadDeadline(d time.Time) error {
	s.mu.Lock()
	s.deadlines = append(s.deadlines, deadlineRecord{at: time.Now(), deadline: d})
	s.mu.Unlock()
	return s.Stream.SetReadDeadline(d)
}

func (s *recordingStream) reads() (bytesRead int64, inRead int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bytesRead, s.inRead
}

func (s *recordingStream) deadlineLog() []deadlineRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]deadlineRecord(nil), s.deadlines...)
}

// primerLen is the size of the Pong primer every harness sends first, which
// readLoop reads before any frame a test sends.
var primerLen = int64(8 + len(p2p.EmptyListRLP))

type budgetPeerHarness struct {
	lp     *libp2pPeer
	rec    *recordingStream // lp.stream
	remote network.Stream   // the sending side of lp.stream
	cancel context.CancelFunc
	done   chan struct{} // closed when lp.run returns
}

// newBudgetPeerHarness connects two raw hosts, wraps the accepting end of an
// /znn/eth/1 stream in a running libp2pPeer with no subprotocols (the test
// drives ReadMsg itself), and returns the dialing end for the test to write
// frames on.
func newBudgetPeerHarness(t *testing.T) *budgetPeerHarness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	senderKey, ownerKey := mustKey(t), mustKey(t)
	sender := newRawSecp256k1Host(t, senderKey)
	owner := newRawSecp256k1Host(t, ownerKey)

	accepted := make(chan network.Stream, 1)
	owner.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) { accepted <- s })
	if err := sender.Connect(ctx, peer.AddrInfo{ID: owner.ID(), Addrs: owner.Addrs()}); err != nil {
		cancel()
		t.Fatalf("Connect: %v", err)
	}
	remote, err := sender.NewStream(ctx, owner.ID(), EthStreamProtocolID)
	if err != nil {
		cancel()
		t.Fatalf("NewStream: %v", err)
	}
	// Protocol negotiation may be lazy; a Pong primer makes the owner accept
	// the stream. readLoop consumes it inline without touching the budget.
	if err := WriteStreamFrame(remote, p2p.Msg{Code: p2p.PongMsgCode, Payload: p2p.EmptyListRLP}, p2p.MaxMsgSize); err != nil {
		cancel()
		t.Fatalf("write primer: %v", err)
	}
	var local network.Stream
	select {
	case local = <-accepted:
	case <-time.After(budgetWaitTimeout):
		cancel()
		t.Fatal("owner never accepted the stream")
	}

	rec := &recordingStream{Stream: local}
	hs := p2p.ProtoHandshake{Version: p2p.BaseProtocolVersion, Name: "budget-sender", ID: senderKey.NodeID()}
	lp := newLibp2pPeer(ctx, rec, sender.ID(), hs, "test", true, "test", nil)
	h := &budgetPeerHarness{lp: lp, rec: rec, remote: remote, cancel: cancel, done: make(chan struct{})}
	go func() {
		lp.run()
		close(h.done)
	}()
	t.Cleanup(func() {
		lp.Disconnect(p2p.DiscRequested)
		_ = remote.Reset()
		cancel()
		select {
		case <-h.done:
		case <-time.After(budgetWaitTimeout):
			t.Errorf("libp2pPeer.run did not return on cleanup")
		}
	})
	return h
}

// send writes frames on the remote end from a goroutine, since the writes
// block once the owner applies backpressure. The returned channel yields the
// first write error (or nil) once the goroutine is done.
func (h *budgetPeerHarness) send(frames ...p2p.Msg) <-chan error {
	errCh := make(chan error, 1)
	go func() {
		for _, f := range frames {
			if err := WriteStreamFrame(h.remote, f, p2p.MaxMsgSize); err != nil {
				errCh <- err
				return
			}
		}
		errCh <- nil
	}()
	return errCh
}

// waitSent waits for a send goroutine to finish and fails on a write error.
func (h *budgetPeerHarness) waitSent(t *testing.T, sent <-chan error) {
	t.Helper()
	if err := recvWithin(t, "remote send to complete", sent); err != nil {
		t.Fatalf("send: %v", err)
	}
}

// waitDone waits for lp.run to return and checks that every peer goroutine
// has exited.
func (h *budgetPeerHarness) waitDone(t *testing.T) {
	t.Helper()
	select {
	case <-h.done:
	case <-time.After(budgetWaitTimeout):
		t.Fatalf("libp2pPeer.run did not return within %v", budgetWaitTimeout)
	}
	if n := h.lp.tg.Active(); n != 0 {
		t.Fatalf("%d peer goroutines still running after run returned", n)
	}
}

func (h *budgetPeerHarness) discReason() p2p.DiscReason {
	return p2p.DiscReason(h.lp.discReason.Load())
}

func (h *budgetPeerHarness) budget() (used int64, waiting bool, queued int) {
	used, waiting = h.lp.readBudget.snapshot()
	return used, waiting, len(h.lp.readCh)
}

func (h *budgetPeerHarness) waitBudget(t *testing.T, wantUsed int64, wantWaiting bool, wantQueued int) {
	t.Helper()
	waitUntil(t, "budget state", func() bool {
		used, waiting, queued := h.budget()
		return used == wantUsed && waiting == wantWaiting && queued == wantQueued
	})
}

func (h *budgetPeerHarness) assertBudget(t *testing.T, wantUsed int64, wantWaiting bool, wantQueued int) {
	t.Helper()
	if used, waiting, queued := h.budget(); used != wantUsed || waiting != wantWaiting || queued != wantQueued {
		t.Fatalf("budget = (used %d, waiting %v, queued %d), want (%d, %v, %d)",
			used, waiting, queued, wantUsed, wantWaiting, wantQueued)
	}
}

// waitReads waits until readLoop has read exactly want bytes from the stream.
func (h *budgetPeerHarness) waitReads(t *testing.T, want int64) {
	t.Helper()
	waitUntil(t, "stream bytes read", func() bool { n, _ := h.rec.reads(); return n == want })
}

// assertReads checks the bytes readLoop has read from the stream and whether
// a Read is in progress right now.
func (h *budgetPeerHarness) assertReads(t *testing.T, wantBytes int64, wantInRead int) {
	t.Helper()
	if n, in := h.rec.reads(); n != wantBytes || in != wantInRead {
		t.Fatalf("stream reads = (%d bytes, %d in progress), want (%d, %d)", n, in, wantBytes, wantInRead)
	}
}

// readMsg calls ReadMsg, failing the test instead of hanging if nothing
// arrives within budgetWaitTimeout. On timeout the ReadMsg goroutine is
// released by the harness cleanup's Disconnect.
func (h *budgetPeerHarness) readMsg(t *testing.T) p2p.Msg {
	t.Helper()
	type result struct {
		msg p2p.Msg
		err error
	}
	got := make(chan result, 1)
	go func() {
		msg, err := h.lp.ReadMsg()
		got <- result{msg, err}
	}()
	r := recvWithin(t, "ReadMsg", got)
	if r.err != nil {
		t.Fatalf("ReadMsg: %v", r.err)
	}
	return r.msg
}

// readExpect calls ReadMsg and checks it returned want, byte for byte.
func (h *budgetPeerHarness) readExpect(t *testing.T, want p2p.Msg) {
	t.Helper()
	got := h.readMsg(t)
	if got.Code != want.Code || int(got.Size) != len(want.Payload) || !bytes.Equal(got.Payload, want.Payload) {
		t.Fatalf("ReadMsg = code 0x%x size %d len %d, want code 0x%x len %d (or payload mismatch)",
			got.Code, got.Size, len(got.Payload), want.Code, len(want.Payload))
	}
}

// expectPong reads what the peer under test sends back on the remote end until
// a Pong arrives, skipping any keepalive Ping from its pingLoop.
func (h *budgetPeerHarness) expectPong(t *testing.T) {
	t.Helper()
	_ = h.remote.SetReadDeadline(time.Now().Add(budgetWaitTimeout))
	defer func() { _ = h.remote.SetReadDeadline(time.Time{}) }()
	for {
		msg, err := ReadStreamFrame(h.remote, p2p.MaxMsgSize)
		if err != nil {
			t.Fatalf("waiting for Pong: %v", err)
		}
		switch msg.Code {
		case p2p.PongMsgCode:
			return
		case p2p.PingMsgCode:
		default:
			t.Fatalf("got frame code 0x%x while waiting for Pong", msg.Code)
		}
	}
}

func dataFrame(code uint64, size int64, seed byte) p2p.Msg {
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte(i*31) ^ seed
	}
	if size == 0 {
		payload = nil
	}
	return p2p.Msg{Code: code, Payload: payload}
}

func frameLen(msgs ...p2p.Msg) int64 {
	var n int64
	for _, m := range msgs {
		n += 8 + int64(len(m.Payload))
	}
	return n
}

// fillToCap sends a 6 MiB and a 10 MiB data frame and waits until both are
// queued, so the budget holds exactly libp2pReadQueueByteCap with nothing
// taken by ReadMsg and readLoop blocked on the next header. It returns the
// stream bytes read so far.
func (h *budgetPeerHarness) fillToCap(t *testing.T) int64 {
	t.Helper()
	x := dataFrame(0x10, int64(libp2pReadQueueByteCap)-maxFrame, 0x01)
	m := dataFrame(0x11, maxFrame, 0x02)
	h.waitSent(t, h.send(x, m))
	h.waitBudget(t, libp2pReadQueueByteCap, false, 2)
	read := primerLen + frameLen(x, m)
	h.waitReads(t, read)
	return read
}

func TestLibp2pPeerReadByteCapAdmitsSingleMaxSizeFrame(t *testing.T) {
	t.Parallel()
	h := newBudgetPeerHarness(t)
	m := dataFrame(0x10, maxFrame, 0x5a)
	sent := h.send(m)

	h.waitBudget(t, maxFrame, false, 1)
	h.readExpect(t, m)
	h.assertBudget(t, 0, false, 0)
	h.waitSent(t, sent)
}

// A frame that would push held bytes over the cap parks readLoop before its
// payload is read. It stays parked, with nothing further read or queued, until
// ReadMsg releases enough.
func TestLibp2pPeerReadByteCapStallsReadLoopUntilReadMsg(t *testing.T) {
	t.Parallel()
	h := newBudgetPeerHarness(t)
	a := dataFrame(0x10, maxFrame, 0xa1)
	b := dataFrame(0x11, maxFrame, 0xb2)
	c := dataFrame(0x12, 1, 0xc3)
	sent := h.send(a, b, c)

	// a admitted; b's header read and parked: 10 MiB + 10 MiB > 16 MiB.
	h.waitBudget(t, maxFrame, true, 1)
	time.Sleep(200 * time.Millisecond)
	h.assertBudget(t, maxFrame, true, 1)

	h.readExpect(t, a)
	// b is admitted, then c fits beside it: 10 MiB + 1 <= 16 MiB.
	h.waitBudget(t, maxFrame+1, false, 2)
	h.readExpect(t, b)
	h.assertBudget(t, 1, false, 1)
	h.readExpect(t, c)
	h.assertBudget(t, 0, false, 0)
	h.waitSent(t, sent)
}

// While readLoop is parked on the byte cap it has read the parked frame's
// 8-byte header and not one payload byte, and it is not reading the stream at
// all. The payload is read only once ReadMsg frees room for it.
func TestLibp2pPeerReadByteCapReadsNoPayloadBeforeAdmission(t *testing.T) {
	t.Parallel()
	h := newBudgetPeerHarness(t)
	a := dataFrame(0x10, maxFrame, 0xa1)
	b := dataFrame(0x11, maxFrame, 0xb2)
	sent := h.send(a, b)

	h.waitBudget(t, maxFrame, true, 1)
	parked := primerLen + frameLen(a) + 8 // all of a, then b's header only
	h.assertReads(t, parked, 0)
	// The sender has the rest of b ready; readLoop must still not touch it.
	time.Sleep(200 * time.Millisecond)
	h.assertReads(t, parked, 0)
	h.assertBudget(t, maxFrame, true, 1)

	h.readExpect(t, a)
	h.waitBudget(t, maxFrame, false, 1)
	h.waitReads(t, primerLen+frameLen(a, b))
	h.readExpect(t, b)
	h.assertBudget(t, 0, false, 0)
	h.waitSent(t, sent)
}

// An admitted frame whose payload ends early (EOF mid-payload) gives back its
// whole reservation, and the teardown drain refunds what was still queued.
func TestLibp2pPeerTruncatedAdmittedPayloadRefundsReservation(t *testing.T) {
	t.Parallel()
	h := newBudgetPeerHarness(t)
	q := dataFrame(0x10, 4<<20, 0x11)
	h.waitSent(t, h.send(q))
	h.waitBudget(t, 4<<20, false, 1)

	const claimed, partial = 1 << 20, 1000
	raw := make([]byte, 8+partial)
	binary.BigEndian.PutUint32(raw[0:4], 0x11)
	binary.BigEndian.PutUint32(raw[4:8], claimed)
	if _, err := h.remote.Write(raw); err != nil {
		t.Fatalf("write truncated frame: %v", err)
	}
	// The full claimed size is reserved while the payload is being read.
	h.waitReads(t, primerLen+frameLen(q)+8+partial)
	h.assertBudget(t, 4<<20+claimed, false, 1)

	if err := h.remote.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}
	h.waitDone(t)
	if got := h.discReason(); got != p2p.DiscNetworkError {
		t.Fatalf("disc reason = %v, want %v", got, p2p.DiscNetworkError)
	}
	h.assertBudget(t, 0, false, 0)
}

// The read deadline covers remote-attributable time only. A frame that does
// not wait keeps the deadline set before its header; a frame that waits on the
// byte cap has that deadline pushed back by exactly the wait, not reset to a
// fresh StreamReadTimeout.
func TestLibp2pPeerReadDeadlineExtendedOnlyByAdmissionWait(t *testing.T) {
	t.Parallel()
	const idle = 300 * time.Millisecond
	h := newBudgetPeerHarness(t)
	a := dataFrame(0x10, maxFrame, 0xa1)
	b := dataFrame(0x11, maxFrame, 0xb2)
	h.waitSent(t, h.send(a))
	h.waitBudget(t, maxFrame, false, 1)
	// readLoop has set b's deadline and is blocked reading b's header.
	waitUntil(t, "readLoop blocked on the next header", func() bool { _, in := h.rec.reads(); return in == 1 })
	log := h.rec.deadlineLog()
	// One deadline per frame: the primer, a (admitted at once, no extension),
	// and the one now covering b's header.
	if len(log) != 3 {
		t.Fatalf("%d read deadlines set before b, want 3", len(log))
	}
	d1 := log[2]

	// Idle remote time between the deadline and b's header counts against
	// the remote and must not be given back.
	time.Sleep(idle)
	sendB := time.Now()
	sent := h.send(b)
	h.waitBudget(t, maxFrame, true, 1)
	parkSeen := time.Now()
	time.Sleep(200 * time.Millisecond)
	releasedAt := time.Now()
	h.readExpect(t, a)
	waitUntil(t, "deadline extension", func() bool { return len(h.rec.deadlineLog()) > 3 })
	ext := h.rec.deadlineLog()[3]

	if !ext.at.After(releasedAt) {
		t.Fatalf("deadline reset at %v, before the wait ended at %v", ext.at, releasedAt)
	}
	extension := ext.deadline.Sub(d1.deadline)
	// At least the time the test saw readLoop parked.
	if min := releasedAt.Sub(parkSeen); extension < min {
		t.Fatalf("deadline extended by %v, less than the %v readLoop was seen parked", extension, min)
	}
	// At most the time from b's header being sent to the extension. A fresh
	// StreamReadTimeout from admission would also give back the idle time
	// before b and fail this.
	if max := ext.at.Sub(sendB); extension > max {
		t.Fatalf("deadline extended by %v, more than the %v between sending b and admission (fresh timeout instead of the wait?)",
			extension, max)
	}

	h.readExpect(t, b)
	h.assertBudget(t, 0, false, 0)
	h.waitSent(t, sent)
}

// With the data queue holding exactly the byte cap and nothing taken by
// ReadMsg, control frames are still consumed at once: Pings, even max-size
// ones, are answered with a Pong, a Pong is absorbed, none of them reserves a
// byte, and a Disc ends the peer cleanly.
func TestLibp2pPeerControlFramesBypassFullByteCap(t *testing.T) {
	t.Parallel()
	h := newBudgetPeerHarness(t)
	read := h.fillToCap(t)

	ping := p2p.Msg{Code: p2p.PingMsgCode, Payload: p2p.EmptyListRLP}
	h.waitSent(t, h.send(ping))
	h.expectPong(t)
	read += frameLen(ping)
	h.waitReads(t, read)
	h.assertBudget(t, libp2pReadQueueByteCap, false, 2)

	bigPing := dataFrame(p2p.PingMsgCode, maxFrame, 0x03)
	h.waitSent(t, h.send(bigPing))
	h.expectPong(t)
	read += frameLen(bigPing)
	h.waitReads(t, read)
	h.assertBudget(t, libp2pReadQueueByteCap, false, 2)

	bigPong := dataFrame(p2p.PongMsgCode, 1<<20, 0x04)
	h.waitSent(t, h.send(bigPong))
	read += frameLen(bigPong)
	h.waitReads(t, read)
	h.assertBudget(t, libp2pReadQueueByteCap, false, 2)

	h.waitSent(t, h.send(p2p.Msg{Code: p2p.DiscMsgCode, Payload: p2p.EncodeDiscReason(p2p.DiscQuitting)}))
	h.waitDone(t)
	if got := h.discReason(); got != p2p.DiscQuitting {
		t.Fatalf("disc reason = %v, want %v", got, p2p.DiscQuitting)
	}
	h.assertBudget(t, 0, false, 0)
	if _, err := h.lp.ReadMsg(); !errors.Is(err, p2p.ErrServerStopped) {
		t.Fatalf("ReadMsg after remote Disc = %v, want ErrServerStopped", err)
	}
}

// discPayloadOfSize builds a Disc payload RLP([reason, <padding>]) of exactly
// size bytes. DecodeDiscReason accepts trailing list items, so it decodes to
// reason.
func discPayloadOfSize(t *testing.T, reason p2p.DiscReason, size int) []byte {
	t.Helper()
	for pad := size; pad >= 0; pad-- {
		p := rlp.AppendList(nil, rlp.AppendBytes(rlp.AppendUint64(nil, uint64(reason)), make([]byte, pad)))
		if len(p) == size {
			if got, err := p2p.DecodeDiscReason(p); err != nil || got != reason {
				t.Fatalf("DecodeDiscReason(%d-byte payload) = %v, %v", size, got, err)
			}
			return p
		}
	}
	t.Fatalf("no %d-byte Disc payload", size)
	return nil
}

// Every terminal base-protocol frame ends the peer at once with the data
// queue full, reading at most maxDiscPayloadSize payload bytes.
func TestLibp2pPeerTerminalControlFramesAtFullByteCap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		frame       p2p.Msg
		wantReason  p2p.DiscReason
		payloadRead bool // whether readLoop reads the payload
	}{
		{
			name:        "disc-canonical",
			frame:       p2p.Msg{Code: p2p.DiscMsgCode, Payload: p2p.EncodeDiscReason(p2p.DiscTooManyPeers)},
			wantReason:  p2p.DiscTooManyPeers,
			payloadRead: true,
		},
		{
			name:        "disc-at-payload-bound",
			frame:       p2p.Msg{Code: p2p.DiscMsgCode, Payload: discPayloadOfSize(t, p2p.DiscQuitting, maxDiscPayloadSize)},
			wantReason:  p2p.DiscQuitting,
			payloadRead: true,
		},
		{
			name:       "disc-over-payload-bound",
			frame:      p2p.Msg{Code: p2p.DiscMsgCode, Payload: discPayloadOfSize(t, p2p.DiscQuitting, maxDiscPayloadSize+1)},
			wantReason: p2p.DiscProtocolError,
		},
		{
			name:       "unknown-base-code",
			frame:      dataFrame(0x05, maxFrame, 0x06),
			wantReason: p2p.DiscProtocolError,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBudgetPeerHarness(t)
			read := h.fillToCap(t)
			// Not waited on: readLoop may stop reading before the payload
			// is through; the harness cleanup resets the remote.
			h.send(tc.frame)
			h.waitDone(t)
			if got := h.discReason(); got != tc.wantReason {
				t.Fatalf("disc reason = %v, want %v", got, tc.wantReason)
			}
			read += 8
			if tc.payloadRead {
				read += int64(len(tc.frame.Payload))
			}
			h.assertReads(t, read, 0)
			h.assertBudget(t, 0, false, 0)
		})
	}
}

// Fill the budget to exactly the cap with a max-size frame, then check the
// boundary on both sides and that a max-size frame gets in as soon as it fits.
func TestLibp2pPeerReadByteCapExactBoundaryAndMaxFrameReadmission(t *testing.T) {
	t.Parallel()
	h := newBudgetPeerHarness(t)
	rest := int64(libp2pReadQueueByteCap) - maxFrame // 6 MiB
	x := dataFrame(0x10, rest, 0x01)
	m1 := dataFrame(0x11, maxFrame, 0x02)
	y := dataFrame(0x12, 1, 0x03)
	m2 := dataFrame(0x13, maxFrame, 0x04)
	sent := h.send(x, m1, y, m2)

	// x + m1 == cap exactly: admitted. y would make it cap+1: parked.
	h.waitBudget(t, libp2pReadQueueByteCap, true, 2)
	h.readExpect(t, x)
	// y admitted (10 MiB + 1); m2 parked (20 MiB + 1 > cap).
	h.waitBudget(t, maxFrame+1, true, 2)
	h.readExpect(t, m1)
	// 1 + 10 MiB fits: m2 admitted beside y.
	h.waitBudget(t, maxFrame+1, false, 2)
	h.readExpect(t, y)
	h.assertBudget(t, maxFrame, false, 1)
	h.readExpect(t, m2)
	h.assertBudget(t, 0, false, 0)
	h.waitSent(t, sent)
}

// Every ReadMsg refunds exactly its payload size, including empty messages,
// and base-protocol frames (consumed inline, never queued) reserve nothing.
func TestLibp2pPeerReadByteCapExactRefundMixedSizes(t *testing.T) {
	t.Parallel()
	h := newBudgetPeerHarness(t)
	sizes := []int64{0, 1, 7, 4096, 4097, 64 << 10, 64<<10 + 1, 1 << 20, 0, 3<<20 + 5}
	var frames, data []p2p.Msg
	var total int64
	// A large pong and a ping first: consumed inline without a reservation.
	frames = append(frames,
		p2p.Msg{Code: p2p.PongMsgCode, Payload: bytes.Repeat([]byte{0xc0}, 1<<20)},
		p2p.Msg{Code: p2p.PingMsgCode, Payload: p2p.EmptyListRLP},
	)
	for i, n := range sizes {
		m := dataFrame(p2p.BaseProtocolLength+uint64(i), n, byte(i))
		data = append(data, m)
		frames = append(frames, m)
		total += n
	}
	sent := h.send(frames...)

	h.waitBudget(t, total, false, len(data))
	for _, m := range data {
		before, _ := h.lp.readBudget.snapshot()
		h.readExpect(t, m)
		after, _ := h.lp.readBudget.snapshot()
		if before-after != int64(len(m.Payload)) {
			t.Fatalf("refund for %d-byte message = %d", len(m.Payload), before-after)
		}
	}
	h.assertBudget(t, 0, false, 0)
	h.waitSent(t, sent)
}

// Every way a peer goes down must unblock a readLoop parked on the byte cap,
// let run return (so every peer goroutine has exited), and refund every byte
// still queued.
func TestLibp2pPeerTeardownUnblocksStalledReadLoopAndRefundsQueue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		tail []p2p.Msg // frames sent after the one that parks readLoop
		stop func(t *testing.T, h *budgetPeerHarness)
	}{
		{name: "disconnect", stop: func(_ *testing.T, h *budgetPeerHarness) {
			h.lp.Disconnect(p2p.DiscRequested)
		}},
		{name: "parent-cancel", stop: func(_ *testing.T, h *budgetPeerHarness) {
			h.cancel()
		}},
		{
			name: "remote-disc-frame-after-readmsg",
			tail: []p2p.Msg{{Code: p2p.DiscMsgCode, Payload: p2p.EncodeDiscReason(p2p.DiscQuitting)}},
			stop: func(t *testing.T, h *budgetPeerHarness) {
				// Freeing 4 MiB lets the parked 10 MiB frame in (4+10 <= 16),
				// then readLoop reads the Disc frame and ends the peer with
				// 14 MiB still queued for the drain to refund.
				h.readMsg(t)
			},
		},
		{name: "remote-reset-then-readmsg", stop: func(t *testing.T, h *budgetPeerHarness) {
			// A parked readLoop cannot see the reset. Once ReadMsg frees the
			// cap it reads on, hits the reset, and disconnects.
			_ = h.remote.Reset()
			h.readMsg(t)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBudgetPeerHarness(t)
			// Two 4 MiB frames queue, then a max-size frame parks readLoop
			// (8 + 10 > 16 MiB).
			frames := append([]p2p.Msg{
				dataFrame(0x10, 4<<20, 0x11),
				dataFrame(0x11, 4<<20, 0x22),
				dataFrame(0x12, maxFrame, 0x33),
			}, tc.tail...)
			sent := h.send(frames...)
			h.waitBudget(t, 8<<20, true, 2)

			tc.stop(t, h)
			h.waitDone(t)
			h.assertBudget(t, 0, false, 0)
			if _, err := h.lp.ReadMsg(); !errors.Is(err, p2p.ErrServerStopped) {
				t.Fatalf("ReadMsg after teardown = %v, want ErrServerStopped", err)
			}
			_ = h.remote.Reset()
			recvWithin(t, "sender goroutine to exit after teardown", sent)
		})
	}
}

// A ReadMsg blocked on an empty queue returns ErrServerStopped when the peer is
// torn down.
func TestLibp2pPeerReadMsgUnblocksOnDisconnect(t *testing.T) {
	t.Parallel()
	h := newBudgetPeerHarness(t)
	errCh := make(chan error, 1)
	go func() {
		_, err := h.lp.ReadMsg()
		errCh <- err
	}()
	time.Sleep(20 * time.Millisecond)
	h.lp.Disconnect(p2p.DiscRequested)
	if err := recvWithin(t, "ReadMsg to be unblocked by Disconnect", errCh); !errors.Is(err, p2p.ErrServerStopped) {
		t.Fatalf("ReadMsg = %v, want ErrServerStopped", err)
	}
	h.waitDone(t)
	h.assertBudget(t, 0, false, 0)
}
