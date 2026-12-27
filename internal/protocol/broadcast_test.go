package protocol_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-183 (#46): a rejected enqueue (closed queue, message cap, byte cap) must
// not clone the payload. Each case uses a MaxMessageSize (10 MiB) payload so
// the pre-fix code, which cloned before checking, allocates on every call.
func TestBroadcastQueueRejectedEnqueueDoesNotAllocate(t *testing.T) {
	big := bytes.Repeat([]byte{0xab}, protocol.MaxMessageSize)

	cases := []struct {
		name    string
		setup   func(t *testing.T) *protocol.BroadcastQueue
		wantErr error
	}{
		{
			name: "closed",
			setup: func(t *testing.T) *protocol.BroadcastQueue {
				q := protocol.NewBroadcastQueue(0, 0)
				q.Close()
				return q
			},
			wantErr: protocol.ErrQueueClosed,
		},
		{
			// One queued byte fills maxMsgs=1 while 1+10 MiB stays under
			// 16 MiB, so only the message cap rejects.
			name: "maxMsgs",
			setup: func(t *testing.T) *protocol.BroadcastQueue {
				q := protocol.NewBroadcastQueue(1, protocol.BroadcastQueueMaxBytes)
				if err := q.EnqueueTx(nil, []byte{0x01}); err != nil {
					t.Fatalf("seed EnqueueTx: %v", err)
				}
				return q
			},
			wantErr: protocol.ErrTxQueueOverflow,
		},
		{
			// 8 MiB queued + 10 MiB > 16 MiB with 1 of 1,024 messages used,
			// so only the byte cap rejects.
			name: "maxBytes",
			setup: func(t *testing.T) *protocol.BroadcastQueue {
				q := protocol.NewBroadcastQueue(protocol.BroadcastQueueMaxMsgs, protocol.BroadcastQueueMaxBytes)
				if err := q.EnqueueTx(nil, make([]byte, 8<<20)); err != nil {
					t.Fatalf("seed EnqueueTx: %v", err)
				}
				return q
			},
			wantErr: protocol.ErrTxQueueOverflow,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/EnqueueTx", func(t *testing.T) {
			q := tc.setup(t)
			wantMsgs, wantBytes := q.Stats()
			h := makeHash(0x4601)
			hashes := []types.Hash{h}

			var err error
			allocs := testing.AllocsPerRun(20, func() {
				err = q.EnqueueTx(hashes, big)
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("EnqueueTx err = %v, want %v", err, tc.wantErr)
			}
			if allocs != 0 {
				t.Fatalf("rejected EnqueueTx allocated %.1f allocs/op, want 0", allocs)
			}
			if msgs, b := q.Stats(); msgs != wantMsgs || b != wantBytes {
				t.Fatalf("rejected EnqueueTx changed Stats to (%d, %d), want (%d, %d)", msgs, b, wantMsgs, wantBytes)
			}
			if q.KnownTxs().Has(h) {
				t.Fatalf("rejected EnqueueTx marked its hash known")
			}
		})

		t.Run(tc.name+"/EnqueueMomentum", func(t *testing.T) {
			q := tc.setup(t)
			wantMsgs, wantBytes := q.Stats()
			h := makeHash(0x4602)

			ok := true
			allocs := testing.AllocsPerRun(20, func() {
				ok = q.EnqueueMomentum(protocol.NewBlockMsg, h, big)
			})
			if ok {
				t.Fatalf("EnqueueMomentum accepted on a %s queue", tc.name)
			}
			if allocs != 0 {
				t.Fatalf("rejected EnqueueMomentum allocated %.1f allocs/op, want 0", allocs)
			}
			if msgs, b := q.Stats(); msgs != wantMsgs || b != wantBytes {
				t.Fatalf("rejected EnqueueMomentum changed Stats to (%d, %d), want (%d, %d)", msgs, b, wantMsgs, wantBytes)
			}
			if q.KnownBlocks().Has(h) {
				t.Fatalf("rejected EnqueueMomentum marked its hash known")
			}
		})
	}
}

// An accepted payload is the queue's own copy: mutating the caller's slice
// after Enqueue* returns cannot change what the writer sends, and a payload
// shared across peers (as BroadcastMomentum does) is not aliased between
// their queues.
func TestBroadcastQueueAcceptedPayloadIsIsolated(t *testing.T) {
	orig := []byte{0x01, 0x02, 0x03, 0x04, 0x05}

	t.Run("EnqueueTx", func(t *testing.T) {
		q := protocol.NewBroadcastQueue(0, 0)
		buf := bytes.Clone(orig)
		if err := q.EnqueueTx([]types.Hash{makeHash(0x4610)}, buf); err != nil {
			t.Fatalf("EnqueueTx: %v", err)
		}
		for i := range buf {
			buf[i] = 0xff
		}
		msg, ok := q.Pop()
		if !ok {
			t.Fatalf("Pop: queue empty")
		}
		if msg.Code != protocol.TxMsg || msg.Size != uint32(len(orig)) || !bytes.Equal(msg.Payload, orig) {
			t.Fatalf("Pop = {Code %#x, Size %d, Payload %x}, want {%#x, %d, %x}",
				msg.Code, msg.Size, msg.Payload, protocol.TxMsg, len(orig), orig)
		}
	})

	t.Run("EnqueueMomentum", func(t *testing.T) {
		q := protocol.NewBroadcastQueue(0, 0)
		buf := bytes.Clone(orig)
		if !q.EnqueueMomentum(protocol.NewBlockHashesMsg, makeHash(0x4611), buf) {
			t.Fatalf("EnqueueMomentum rejected on an empty queue")
		}
		for i := range buf {
			buf[i] = 0xff
		}
		msg, ok := q.Pop()
		if !ok {
			t.Fatalf("Pop: queue empty")
		}
		if msg.Code != protocol.NewBlockHashesMsg || msg.Size != uint32(len(orig)) || !bytes.Equal(msg.Payload, orig) {
			t.Fatalf("Pop = {Code %#x, Size %d, Payload %x}, want {%#x, %d, %x}",
				msg.Code, msg.Size, msg.Payload, protocol.NewBlockHashesMsg, len(orig), orig)
		}
	})

	t.Run("SharedAcrossQueues", func(t *testing.T) {
		shared := bytes.Clone(orig)
		q1 := protocol.NewBroadcastQueue(0, 0)
		q2 := protocol.NewBroadcastQueue(0, 0)
		mh := makeHash(0x4612)
		if !q1.EnqueueMomentum(protocol.NewBlockMsg, mh, shared) || !q2.EnqueueMomentum(protocol.NewBlockMsg, mh, shared) {
			t.Fatalf("EnqueueMomentum rejected on an empty queue")
		}
		m1, _ := q1.Pop()
		m2, _ := q2.Pop()
		m1.Payload[0] = 0xee
		if !bytes.Equal(m2.Payload, orig) || !bytes.Equal(shared, orig) {
			t.Fatalf("queues alias each other or the caller: q2 %x, caller %x, want %x", m2.Payload, shared, orig)
		}
	})

	// The pre-fix append([]byte(nil), payload...) queued nil for both a nil and
	// an empty payload; keep that.
	t.Run("EmptyPayloadIsNil", func(t *testing.T) {
		q := protocol.NewBroadcastQueue(0, 0)
		if err := q.EnqueueTx(nil, nil); err != nil {
			t.Fatalf("EnqueueTx(nil): %v", err)
		}
		if !q.EnqueueMomentum(protocol.NewBlockHashesMsg, types.ZeroHash, []byte{}) {
			t.Fatalf("EnqueueMomentum(empty) rejected")
		}
		for i := 0; i < 2; i++ {
			msg, ok := q.Pop()
			if !ok || msg.Payload != nil || msg.Size != 0 {
				t.Fatalf("Pop #%d = (%+v, %v), want a nil zero-size payload", i, msg, ok)
			}
		}
	})
}

// Exact boundaries of both caps: filling to exactly maxMsgs / maxBytes is
// admitted, one more message or byte is not, and Pop frees capacity again.
func TestBroadcastQueueCapBoundaries(t *testing.T) {
	q := protocol.NewBroadcastQueue(4, 10)

	if err := q.EnqueueTx(nil, make([]byte, 11)); !errors.Is(err, protocol.ErrTxQueueOverflow) {
		t.Fatalf("payload > maxBytes on an empty queue: err = %v, want ErrTxQueueOverflow", err)
	}
	if err := q.EnqueueTx(nil, make([]byte, 6)); err != nil {
		t.Fatalf("6/10 bytes: %v", err)
	}
	if !q.EnqueueMomentum(protocol.NewBlockMsg, types.ZeroHash, make([]byte, 4)) {
		t.Fatalf("exactly maxBytes (10/10) must be admitted")
	}
	if err := q.EnqueueTx(nil, []byte{0}); !errors.Is(err, protocol.ErrTxQueueOverflow) {
		t.Fatalf("11/10 bytes: err = %v, want ErrTxQueueOverflow", err)
	}
	if q.EnqueueMomentum(protocol.NewBlockMsg, types.ZeroHash, []byte{0}) {
		t.Fatalf("11/10 bytes: momentum admitted")
	}
	// A zero-byte message fits a full byte budget while messages remain.
	if err := q.EnqueueTx(nil, nil); err != nil {
		t.Fatalf("empty payload at 10/10 bytes, 3/4 msgs: %v", err)
	}
	if !q.EnqueueMomentum(protocol.NewBlockHashesMsg, types.ZeroHash, nil) {
		t.Fatalf("empty payload at 10/10 bytes, 4/4 msgs: momentum rejected")
	}
	if msgs, b := q.Stats(); msgs != 4 || b != 10 {
		t.Fatalf("Stats = (%d, %d), want (4, 10)", msgs, b)
	}
	if err := q.EnqueueTx(nil, nil); !errors.Is(err, protocol.ErrTxQueueOverflow) {
		t.Fatalf("5/4 msgs: err = %v, want ErrTxQueueOverflow", err)
	}
	if q.EnqueueMomentum(protocol.NewBlockHashesMsg, types.ZeroHash, nil) {
		t.Fatalf("5/4 msgs: momentum admitted")
	}

	// Popping the 6-byte head frees one message and 6 bytes.
	if msg, ok := q.Pop(); !ok || msg.Code != protocol.TxMsg || len(msg.Payload) != 6 {
		t.Fatalf("Pop = (%+v, %v), want the 6-byte TxMsg", msg, ok)
	}
	if err := q.EnqueueTx(nil, make([]byte, 7)); !errors.Is(err, protocol.ErrTxQueueOverflow) {
		t.Fatalf("4+7/10 bytes: err = %v, want ErrTxQueueOverflow", err)
	}
	if err := q.EnqueueTx(nil, make([]byte, 6)); err != nil {
		t.Fatalf("4+6/10 bytes after Pop: %v", err)
	}
	if msgs, b := q.Stats(); msgs != 4 || b != 10 {
		t.Fatalf("Stats = (%d, %d), want (4, 10)", msgs, b)
	}

	q.Close()
	if err := q.EnqueueTx(nil, nil); !errors.Is(err, protocol.ErrQueueClosed) {
		t.Fatalf("closed: err = %v, want ErrQueueClosed", err)
	}
	if msgs, b := q.Stats(); msgs != 0 || b != 0 {
		t.Fatalf("closed Stats = (%d, %d), want (0, 0)", msgs, b)
	}
}

func TestKnownSetDelete(t *testing.T) {
	ks := protocol.NewKnownSet(3)
	h1, h2, h3, h4 := makeHash(0x9001), makeHash(0x9002), makeHash(0x9003), makeHash(0x9004)
	ks.Add(h1)
	ks.Add(h2)
	ks.Add(h3)

	if !ks.Delete(h2) {
		t.Fatal("Delete(h2) = false, want true")
	}
	if ks.Delete(h2) {
		t.Fatal("second Delete(h2) = true, want false")
	}
	if ks.Has(h2) || ks.Len() != 2 {
		t.Fatalf("after Delete(h2): has=%v len=%d, want false, 2", ks.Has(h2), ks.Len())
	}
	// Adding h4 now fits without evicting h1 because h2 freed a slot.
	ks.Add(h4)
	if !ks.Has(h1) || !ks.Has(h3) || !ks.Has(h4) || ks.Len() != 3 {
		t.Fatalf("after Add(h4): h1=%v h3=%v h4=%v len=%d", ks.Has(h1), ks.Has(h3), ks.Has(h4), ks.Len())
	}
}

func TestBroadcastQueueEnqueueTxBestEffort(t *testing.T) {
	q := protocol.NewBroadcastQueue(4, 20)
	h1, h2, h3 := makeHash(0x9101), makeHash(0x9102), makeHash(0x9103)

	// Soft cap (2 msgs, 10 bytes): first 6-byte enqueue succeeds & marks known.
	buf := []byte{1, 2, 3, 4, 5, 6}
	if !q.EnqueueTxBestEffort([]types.Hash{h1}, buf, 2, 10) {
		t.Fatal("first EnqueueTxBestEffort failed unexpectedly")
	}
	// Mutating caller's buffer must not affect queued copy.
	buf[0] = 0xff
	if !q.KnownTxs().Has(h1) {
		t.Fatal("EnqueueTxBestEffort did not mark h1 known")
	}

	// Second enqueue exceeding softMaxBytes (6+5 > 10) is refused with 0 allocs
	// and WITHOUT closing the queue or marking h2 known.
	five := []byte{1, 2, 3, 4, 5}
	h2Slice := []types.Hash{h2}
	var ok bool
	allocs := testing.AllocsPerRun(20, func() {
		ok = q.EnqueueTxBestEffort(h2Slice, five, 2, 10)
	})
	if ok {
		t.Fatal("EnqueueTxBestEffort accepted payload exceeding softMaxBytes")
	}
	if allocs != 0 {
		t.Fatalf("refused EnqueueTxBestEffort allocated %.1f allocs/op, want 0", allocs)
	}
	if q.KnownTxs().Has(h2) || q.IsClosed() {
		t.Fatalf("refused EnqueueTxBestEffort mutated knownTxs (%v) or closed queue (%v)", q.KnownTxs().Has(h2), q.IsClosed())
	}

	// Normal EnqueueTx pushes queue bytes above softMaxBytes (6+8=14 > 10):
	// best-effort must safely refuse (no signed underflow on limitBytes-q.bytes!).
	if err := q.EnqueueTx([]types.Hash{h2}, make([]byte, 8)); err != nil {
		t.Fatalf("normal EnqueueTx: %v", err)
	}
	if q.EnqueueTxBestEffort([]types.Hash{h3}, []byte{1}, 4, 10) {
		t.Fatal("EnqueueTxBestEffort accepted when queued bytes already exceeded softMaxBytes")
	}
	if q.KnownTxs().Has(h3) {
		t.Fatal("refused EnqueueTxBestEffort marked h3 known")
	}

	// Verify first message payload remained isolated from caller mutation.
	msg, popped := q.Pop()
	if !popped || msg.Code != protocol.TxMsg || !bytes.Equal(msg.Payload, []byte{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("Pop = (%+v, %v), want original 6-byte payload", msg, popped)
	}

	q.Close()
	if q.EnqueueTxBestEffort([]types.Hash{h3}, []byte{1}, 2, 10) {
		t.Fatal("EnqueueTxBestEffort succeeded on closed queue")
	}
}

// Differential check of the admission, FIFO, byte accounting, known-marking
// and Close semantics against a model of the pre-fix predicate
// (closed || len+1 > maxMsgs || bytes+size > maxBytes) over a long random
// sequence of operations. The caller's buffer is scribbled after every enqueue.
func TestBroadcastQueueMatchesPreFixModel(t *testing.T) {
	const (
		maxMsgs  = 6
		maxBytes = 96
		ops      = 50_000
	)
	type modelMsg struct {
		code    uint64
		payload []byte
	}

	rng := rand.New(rand.NewPCG(46, 183))
	var (
		q      *protocol.BroadcastQueue
		model  []modelMsg
		mBytes int
		closed bool
		nextID uint64
	)
	reset := func() {
		q = protocol.NewBroadcastQueue(maxMsgs, maxBytes)
		model, mBytes, closed = nil, 0, false
	}
	reset()

	randPayload := func() []byte {
		switch rng.IntN(10) {
		case 0:
			return nil
		case 1:
			return []byte{}
		}
		p := make([]byte, rng.IntN(40))
		for i := range p {
			p[i] = byte(rng.Uint32())
		}
		return p
	}
	admit := func(size int) bool {
		return !closed && len(model)+1 <= maxMsgs && mBytes+size <= maxBytes
	}

	for i := 0; i < ops; i++ {
		switch r := rng.IntN(100); {
		case r < 40: // EnqueueTx
			buf := randPayload()
			want := bytes.Clone(buf)
			nextID++
			h := makeHash(0x46_0000_0000 + nextID)
			wantOK := admit(len(buf))
			err := q.EnqueueTx([]types.Hash{h}, buf)
			for j := range buf {
				buf[j] ^= 0xff
			}
			switch {
			case closed:
				if !errors.Is(err, protocol.ErrQueueClosed) {
					t.Fatalf("op %d: closed EnqueueTx err = %v", i, err)
				}
			case !wantOK:
				if !errors.Is(err, protocol.ErrTxQueueOverflow) {
					t.Fatalf("op %d: EnqueueTx(%d B) at (%d msgs, %d B) err = %v, want overflow", i, len(want), len(model), mBytes, err)
				}
			default:
				if err != nil {
					t.Fatalf("op %d: EnqueueTx(%d B) at (%d msgs, %d B) err = %v, want nil", i, len(want), len(model), mBytes, err)
				}
				model = append(model, modelMsg{protocol.TxMsg, want})
				mBytes += len(want)
			}
			if q.KnownTxs().Has(h) != wantOK {
				t.Fatalf("op %d: KnownTxs().Has = %v, want %v", i, !wantOK, wantOK)
			}

		case r < 75: // EnqueueMomentum
			buf := randPayload()
			want := bytes.Clone(buf)
			code := protocol.NewBlockMsg
			if rng.IntN(2) == 0 {
				code = protocol.NewBlockHashesMsg
			}
			h := types.ZeroHash
			if rng.IntN(8) != 0 {
				nextID++
				h = makeHash(0x46_0000_0000 + nextID)
			}
			wantOK := admit(len(buf))
			ok := q.EnqueueMomentum(code, h, buf)
			for j := range buf {
				buf[j] ^= 0xff
			}
			if ok != wantOK {
				t.Fatalf("op %d: EnqueueMomentum(%d B) at (%d msgs, %d B, closed=%v) = %v, want %v", i, len(want), len(model), mBytes, closed, ok, wantOK)
			}
			if ok {
				model = append(model, modelMsg{code, want})
				mBytes += len(want)
			}
			if h != types.ZeroHash && q.KnownBlocks().Has(h) != wantOK {
				t.Fatalf("op %d: KnownBlocks().Has = %v, want %v", i, !wantOK, wantOK)
			}

		case r < 98: // Pop
			msg, ok := q.Pop()
			if ok != (len(model) > 0) {
				t.Fatalf("op %d: Pop ok = %v with %d modelled msgs", i, ok, len(model))
			}
			if ok {
				w := model[0]
				model = model[1:]
				mBytes -= len(w.payload)
				if msg.Code != w.code || msg.Size != uint32(len(w.payload)) || !bytes.Equal(msg.Payload, w.payload) {
					t.Fatalf("op %d: Pop = {%#x, %d, %x}, want {%#x, %d, %x}", i, msg.Code, msg.Size, msg.Payload, w.code, len(w.payload), w.payload)
				}
				if len(w.payload) == 0 && msg.Payload != nil {
					t.Fatalf("op %d: empty payload popped as non-nil", i)
				}
			}

		default: // Close, then start a fresh queue a few ops later.
			if closed {
				reset()
				break
			}
			q.Close()
			model, mBytes, closed = nil, 0, true
			if !q.IsClosed() {
				t.Fatalf("op %d: IsClosed = false after Close", i)
			}
		}

		if msgs, b := q.Stats(); msgs != len(model) || b != mBytes {
			t.Fatalf("op %d: Stats = (%d, %d), model (%d, %d)", i, msgs, b, len(model), mBytes)
		}
		if q.KnownBlocks().Has(types.ZeroHash) {
			t.Fatalf("op %d: ZeroHash marked known", i)
		}
	}
}

// Concurrent producers (TxMsg and momentum) reuse and scribble one buffer each,
// a runWriter-style consumer drains via Notify, and Close lands mid-stream:
// producers only stop once an enqueue of theirs is refused by the closed queue,
// so Close always races live enqueues and Pops. Run under -race. Checks: every
// popped payload is intact, each producer's messages pop in its enqueue order,
// the caps are never exceeded, accepted (only) tx hashes are marked known, and
// after Close everything is rejected.
func TestBroadcastQueueConcurrentEnqueuePopClose(t *testing.T) {
	const (
		producers = 8
		maxSeq    = 1 << 20 // per producer; bounds hashOf and the run if Close never lands
		maxMsgs   = 16
		maxBytes  = 2048
		closeAt   = 2000 // pops before Close
		hdr       = 9    // kind(1) | producer(4) | seq(4)
	)
	q := protocol.NewBroadcastQueue(maxMsgs, maxBytes)

	hashOf := func(p, seq int) types.Hash { return makeHash(0x46_0000_0000 + uint64(p)<<20 + uint64(seq)) }
	fill := func(p, seq int) byte { return byte(p*31 + seq) }
	codeOf := func(p, seq int) uint64 {
		if p%2 == 0 {
			return protocol.TxMsg
		}
		if seq%2 == 0 {
			return protocol.NewBlockMsg
		}
		return protocol.NewBlockHashesMsg
	}

	var (
		closeOnce sync.Once
		closeNow  = make(chan struct{})
		popped    atomic.Int64
		failures  = make(chan string, 64)
	)
	triggerClose := func() { closeOnce.Do(func() { close(closeNow) }) }
	// fail records s and closes the queue, so producers stop at their next
	// refused enqueue instead of running on to maxSeq.
	fail := func(s string) {
		select {
		case failures <- s:
		default:
		}
		triggerClose()
	}

	var closerWG sync.WaitGroup
	closerWG.Add(1)
	go func() {
		defer closerWG.Done()
		<-closeNow
		q.Close()
	}()

	// Watches the caps while everything else runs.
	stopWatch := make(chan struct{})
	var watchWG sync.WaitGroup
	watchWG.Add(1)
	go func() {
		defer watchWG.Done()
		for {
			select {
			case <-stopWatch:
				return
			default:
			}
			if msgs, b := q.Stats(); msgs < 0 || msgs > maxMsgs || b < 0 || b > maxBytes {
				fail("Stats out of bounds")
				return
			}
			runtime.Gosched()
		}
	}()

	// Consumer, shaped like ProtocolPeer.runWriter.
	var consWG sync.WaitGroup
	consWG.Add(1)
	go func() {
		defer consWG.Done()
		lastSeq := make([]int, producers)
		for i := range lastSeq {
			lastSeq[i] = -1
		}
		for {
			for {
				msg, ok := q.Pop()
				if !ok {
					break
				}
				pl := msg.Payload
				if len(pl) < hdr || int(msg.Size) != len(pl) {
					fail("short or mis-sized payload")
					return
				}
				p := int(binary.BigEndian.Uint32(pl[1:5]))
				seq := int(binary.BigEndian.Uint32(pl[5:9]))
				if p >= producers || pl[0] != byte(p) || msg.Code != codeOf(p, seq) {
					fail("corrupt header or code")
					return
				}
				for _, c := range pl[hdr:] {
					if c != fill(p, seq) {
						fail("payload body corrupted after enqueue")
						return
					}
				}
				if seq <= lastSeq[p] {
					fail("per-producer FIFO violated")
					return
				}
				lastSeq[p] = seq
				if popped.Add(1) == closeAt {
					triggerClose()
				}
			}
			if q.IsClosed() {
				return
			}
			<-q.Notify()
		}
	}()

	accepted := make([][]int, producers)
	rejected := make([][]int, producers)
	var prodWG sync.WaitGroup
	for p := 0; p < producers; p++ {
		prodWG.Add(1)
		go func(p int) {
			defer prodWG.Done()
			buf := make([]byte, 0, hdr+256)
			for seq := 0; ; seq++ {
				if seq == maxSeq {
					fail("Close never landed while producers were running")
					return
				}
				buf = buf[:hdr+(seq*7+p)%200]
				buf[0] = byte(p)
				binary.BigEndian.PutUint32(buf[1:5], uint32(p))
				binary.BigEndian.PutUint32(buf[5:9], uint32(seq))
				for i := hdr; i < len(buf); i++ {
					buf[i] = fill(p, seq)
				}
				var ok, closed bool
				if p%2 == 0 {
					err := q.EnqueueTx([]types.Hash{hashOf(p, seq)}, buf)
					if err != nil && !errors.Is(err, protocol.ErrTxQueueOverflow) && !errors.Is(err, protocol.ErrQueueClosed) {
						fail("unexpected EnqueueTx error: " + err.Error())
					}
					ok, closed = err == nil, errors.Is(err, protocol.ErrQueueClosed)
				} else {
					ok = q.EnqueueMomentum(codeOf(p, seq), hashOf(p, seq), buf)
					// IsClosed is checked after the refusal, so a refusal that
					// was an overflow can also end the loop; either way Close
					// had landed while this producer was still enqueueing.
					closed = !ok && q.IsClosed()
				}
				// The caller reuses its buffer immediately.
				for i := range buf {
					buf[i] = 0xee
				}
				if ok {
					accepted[p] = append(accepted[p], seq)
					continue
				}
				rejected[p] = append(rejected[p], seq)
				if closed {
					return
				}
				runtime.Gosched() // let the consumer drain
			}
		}(p)
	}

	prodWG.Wait()
	closerWG.Wait()
	consWG.Wait()
	close(stopWatch)
	watchWG.Wait()
	close(failures)
	for f := range failures {
		t.Error(f)
	}
	if t.Failed() {
		t.FailNow()
	}

	if msgs, b := q.Stats(); msgs != 0 || b != 0 {
		t.Fatalf("Stats after Close = (%d, %d), want (0, 0)", msgs, b)
	}
	if _, ok := q.Pop(); ok {
		t.Fatalf("Pop after Close returned a message")
	}
	if err := q.EnqueueTx(nil, []byte{1}); !errors.Is(err, protocol.ErrQueueClosed) {
		t.Fatalf("EnqueueTx after Close err = %v, want ErrQueueClosed", err)
	}
	if q.EnqueueMomentum(protocol.NewBlockMsg, types.ZeroHash, []byte{1}) {
		t.Fatalf("EnqueueMomentum after Close admitted")
	}

	var nAccepted, nRejected int
	for p := 0; p < producers; p++ {
		nAccepted += len(accepted[p])
		nRejected += len(rejected[p])
		for _, seq := range rejected[p] {
			h := hashOf(p, seq)
			if q.KnownTxs().Has(h) || q.KnownBlocks().Has(h) {
				t.Fatalf("producer %d seq %d rejected but marked known", p, seq)
			}
		}
		if p%2 == 0 {
			for _, seq := range accepted[p] {
				if !q.KnownTxs().Has(hashOf(p, seq)) {
					t.Fatalf("producer %d seq %d accepted but tx hash not known", p, seq)
				}
			}
		}
	}
	if nAccepted == 0 || nRejected == 0 {
		t.Fatalf("degenerate run: %d accepted, %d rejected; want both paths exercised", nAccepted, nRejected)
	}
	// Every accepted message was either popped or still queued when Close
	// discarded the queue, which holds at most maxMsgs.
	if n := int64(nAccepted) - popped.Load(); n < 0 || n > maxMsgs {
		t.Fatalf("accepted %d, popped %d: %d unaccounted for, want 0..%d", nAccepted, popped.Load(), n, maxMsgs)
	}
	t.Logf("accepted %d, rejected %d, popped %d", nAccepted, nRejected, popped.Load())
}
