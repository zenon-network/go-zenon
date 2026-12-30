package rpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

func TestReadWSMessageIncrementalAllocCap64KiBOn15MiBHeader(t *testing.T) {
	// Build a 14-byte masked RFC 6455 header claiming payloadLen = 15 MiB (MaxWSFrameSize)
	// followed by 0 body bytes (immediate EOF). Incremental allocation MUST allocate at
	// most 64 KiB instead of 15 MiB upfront!
	var hdr [14]byte
	hdr[0] = 0x81 // FIN=1, opcode=wsOpText
	hdr[1] = 0x80 | 127
	binary.BigEndian.PutUint64(hdr[2:10], uint64(MaxWSFrameSize))
	hdr[10], hdr[11], hdr[12], hdr[13] = 0x11, 0x22, 0x33, 0x44

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	_, _, err := readWSMessage(bytes.NewReader(hdr[:]), MaxWSFrameSize, nil)
	if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected EOF/ErrUnexpectedEOF on truncated 15 MiB frame, got %v", err)
	}

	runtime.ReadMemStats(&after)
	allocDelta := after.TotalAlloc - before.TotalAlloc
	const maxAllowedDelta = 512 * 1024 // 512 KiB generous ceiling vs 15 MiB upfront bug
	if allocDelta > maxAllowedDelta {
		t.Fatalf("15 MiB 0-body WS header allocated %d bytes (> %d); upfront 15 MiB alloc regression!",
			allocDelta, maxAllowedDelta)
	}

	// Also verify multi-chunk (> 64 KiB) masked payload round-trips accurately via doubling!
	const bigLen = 200 * 1024
	want := make([]byte, bigLen)
	for i := range want {
		want[i] = byte((i*31 + 7) & 0xff)
	}
	var wire bytes.Buffer
	if err := writeWSFrame(&wire, wsOpBinary, want, true); err != nil {
		t.Fatalf("writeWSFrame(200KiB): %v", err)
	}
	op, got, err := readWSMessage(&wire, MaxWSFrameSize, nil)
	if err != nil {
		t.Fatalf("readWSMessage(200KiB): %v", err)
	}
	if op != wsOpBinary || !bytes.Equal(got, want) {
		t.Fatalf("200KiB round-trip mismatch: op=%d len=%d", op, len(got))
	}
}

func TestStatsOSInfo1sMemStatsTTLCacheOn1000CallBatch(t *testing.T) {
	var calls atomic.Int64
	orig := readSystemMemory
	readSystemMemory = func() (uint64, uint64) {
		calls.Add(1)
		return orig()
	}
	defer func() { readSystemMemory = orig }()

	clk := common.NewMockClock(time.Unix(1_700_000_000, 0))
	d := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	registerStatsAPI(d, &Backend{Clock: clk})

	// Build a 1,000-call stats.osInfo JSON-RPC batch.
	var batch []map[string]any
	for i := 0; i < MaxBatchCalls; i++ {
		batch = append(batch, map[string]any{
			"jsonrpc": "2.0",
			"id":      i + 1,
			"method":  "stats.osInfo",
			"params":  []any{},
		})
	}
	rawBatch, err := json.Marshal(batch)
	if err != nil {
		t.Fatalf("marshal 1000-call batch: %v", err)
	}

	respBytes, hasResp := d.HandlePayload(context.Background(), rawBatch)
	if !hasResp || len(respBytes) == 0 {
		t.Fatalf("expected non-empty batch response")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("1,000-call stats.osInfo batch triggered %d system memory calls, want 1", got)
	}

	// Within 1s TTL (e.g. +999ms), still serves cached value with 0 extra calls.
	clk.Advance(999 * time.Millisecond)
	_, _ = d.HandlePayload(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"stats.osInfo","params":[]}`))
	if got := calls.Load(); got != 1 {
		t.Fatalf("stats.osInfo at +999ms triggered %d system memory calls, want 1", got)
	}

	// Past 1s TTL (+2ms -> 1.001s), refreshes cache cleanly.
	clk.Advance(2 * time.Millisecond)
	_, _ = d.HandlePayload(context.Background(), []byte(`{"jsonrpc":"2.0","id":2,"method":"stats.osInfo","params":[]}`))
	if got := calls.Load(); got != 2 {
		t.Fatalf("stats.osInfo past 1s TTL triggered %d system memory calls, want 2", got)
	}
}

func TestParseLinuxOSReleaseAndProcMeminfo(t *testing.T) {
	p, fam, ver := parseOSRelease("NAME=\"Ubuntu\"\nID=ubuntu\nID_LIKE=\"debian\"\nVERSION_ID=\"24.04\"\n")
	if p != "ubuntu" || fam != "debian" || ver != "24.04" {
		t.Fatalf("parseOSRelease(ubuntu) = (%q, %q, %q), want (ubuntu, debian, 24.04)", p, fam, ver)
	}
	p, fam, ver = parseOSRelease("ID=debian\nVERSION_ID=\"12\"\n")
	if p != "debian" || fam != "debian" || ver != "12" {
		t.Fatalf("parseOSRelease(debian) = (%q, %q, %q), want (debian, debian, 12)", p, fam, ver)
	}

	tot, free := parseProcMeminfo("MemTotal:       16384000 kB\nMemFree:         2000000 kB\nMemAvailable:    8192000 kB\n")
	if tot != 16384000*1024 || free != 8192000*1024 {
		t.Fatalf("parseProcMeminfo(available) = (%d, %d)", tot, free)
	}
	tot, free = parseProcMeminfo("MemTotal:       8000000 kB\nMemFree:        1234567 kB\n")
	if tot != 8000000*1024 || free != 1234567*1024 {
		t.Fatalf("parseProcMeminfo(fallback MemFree) = (%d, %d)", tot, free)
	}

	// P7-33: macOS vm_stat parser computes (free + inactive + speculative) * pageSize.
	sampleVMStat := `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                                   250000.
Pages active:                                 800000.
Pages inactive:                               750000.
Pages speculative:                            100000.
Pages wired down:                             300000.
`
	avail, ok := parseDarwinVMStat(sampleVMStat, 4096)
	wantAvail := uint64(250000+750000+100000) * 16384
	if !ok || avail != wantAvail {
		t.Fatalf("parseDarwinVMStat = (%d, %v), want (%d, true)", avail, ok, wantAvail)
	}
	if _, ok := parseDarwinVMStat("garbage output", 0); ok {
		t.Fatalf("parseDarwinVMStat(garbage) should return ok=false")
	}
}

func TestWSPipelinedOverloadPreservesExactIDs(t *testing.T) {
	// Shorten backpressure wait so this overload test executes quickly.
	origTimeout := wsCallBackpressureTimeout
	wsCallBackpressureTimeout = 40 * time.Millisecond
	defer func() { wsCallBackpressureTimeout = origTimeout }()

	releaseGate := make(chan struct{})
	var inHandler atomic.Int64
	allBlocked := make(chan struct{})
	var onceBlocked sync.Once

	disp := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	disp.RegisterModule("test")
	disp.RegisterMethod("test.hold", func(ctx context.Context, _ json.RawMessage) (any, error) {
		if inHandler.Add(1) == MaxWSCallsPerConn {
			onceBlocked.Do(func() { close(allBlocked) })
		}
		select {
		case <-releaseGate:
			return "released", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})

	cfg := DefaultConfig()
	cfg.EnableHTTP = false
	cfg.WSPort = 0
	subs := NewSubscriptionManager(DefaultMaxSubsPerConn, DefaultMaxSubsGlobal)
	wsSrv := NewWSServer(cfg, disp, subs)
	if err := wsSrv.Start(context.Background()); err != nil {
		t.Fatalf("WSServer.Start: %v", err)
	}
	defer func() { _ = wsSrv.Stop() }()

	// Perform RFC 6455 upgrade handshake.
	conn, err := net.DialTimeout("tcp", wsSrv.Addr(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial WS: %v", err)
	}
	defer func() { _ = conn.Close() }()
	handshake := "GET / HTTP/1.1\r\n" +
		"Host: " + wsSrv.Addr() + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(handshake)); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("WS upgrade failed: resp=%v err=%v", resp, err)
	}

	// Fill all 64 worker slots with blocking calls (ids 1..64).
	for i := 1; i <= MaxWSCallsPerConn; i++ {
		req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"test.hold"}`, i)
		if err := writeWSFrame(conn, wsOpText, []byte(req), true); err != nil {
			t.Fatalf("write hold %d: %v", i, err)
		}
	}
	select {
	case <-allBlocked:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for all %d WS worker slots to saturate (got %d)", MaxWSCallsPerConn, inHandler.Load())
	}

	// Send overloaded calls while all 64 slots remain held:
	// - single numeric id
	// - single string id
	// - single boolean id
	// - notification (must produce NO error response!)
	// - batch with numeric + string + notification
	overloadReqs := []string{
		`{"jsonrpc":"2.0","id":9001,"method":"test.hold"}`,
		`{"jsonrpc":"2.0","id":"req-str-9002","method":"test.hold"}`,
		`{"jsonrpc":"2.0","id":true,"method":"test.hold"}`,
		`{"jsonrpc":"2.0","method":"test.hold"}`,
		`[{"jsonrpc":"2.0","id":9003,"method":"test.hold"},{"jsonrpc":"2.0","method":"test.hold"},{"jsonrpc":"2.0","id":"batch-9004","method":"test.hold"}]`,
	}
	for _, r := range overloadReqs {
		if err := writeWSFrame(conn, wsOpText, []byte(r), true); err != nil {
			t.Fatalf("write overload req: %v", err)
		}
	}

	readFrame := func() []byte {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, data, err := readWSMessageMode(br, MaxWSFrameSize, false, nil, nil, nil)
		if err != nil {
			t.Fatalf("readServerFrame: %v", err)
		}
		return data
	}

	// Expect 4 overload frames (notification produces 0 responses!).
	f1 := readFrame()
	if !strings.Contains(string(f1), `"id":9001`) || !strings.Contains(string(f1), fmt.Sprintf(`"code":%d`, ErrCodeLimitExceeded)) {
		t.Fatalf("numeric overload frame = %s, want id=9001 code=-32005", f1)
	}
	f2 := readFrame()
	if !strings.Contains(string(f2), `"id":"req-str-9002"`) || !strings.Contains(string(f2), fmt.Sprintf(`"code":%d`, ErrCodeLimitExceeded)) {
		t.Fatalf("string overload frame = %s, want id=\"req-str-9002\" code=-32005", f2)
	}
	f3 := readFrame()
	if !strings.Contains(string(f3), `"id":true`) || !strings.Contains(string(f3), fmt.Sprintf(`"code":%d`, ErrCodeLimitExceeded)) {
		t.Fatalf("bool overload frame = %s, want id=true code=-32005", f3)
	}
	f4 := readFrame()
	var batchErrs []RPCResponse
	if err := json.Unmarshal(f4, &batchErrs); err != nil || len(batchErrs) != 2 {
		t.Fatalf("batch overload frame = %s (err=%v), want 2-element array skipping notification", f4, err)
	}
	if string(batchErrs[0].ID) != "9003" || batchErrs[0].Error == nil || batchErrs[0].Error.Code != ErrCodeLimitExceeded {
		t.Fatalf("batch overload[0] = %+v", batchErrs[0])
	}
	if string(batchErrs[1].ID) != `"batch-9004"` || batchErrs[1].Error == nil || batchErrs[1].Error.Code != ErrCodeLimitExceeded {
		t.Fatalf("batch overload[1] = %+v", batchErrs[1])
	}

	// Unblock all 64 held calls and verify EVERY SINGLE ONE completes without drops!
	close(releaseGate)
	seen := make(map[int]bool, MaxWSCallsPerConn)
	for i := 0; i < MaxWSCallsPerConn; i++ {
		raw := readFrame()
		var r struct {
			ID     int    `json:"id"`
			Result string `json:"result"`
		}
		if err := json.Unmarshal(raw, &r); err != nil || r.Result != "released" {
			t.Fatalf("held response %d = %s (err=%v)", i, raw, err)
		}
		seen[r.ID] = true
	}
	if len(seen) != MaxWSCallsPerConn {
		t.Fatalf("received %d distinct responses, want %d", len(seen), MaxWSCallsPerConn)
	}
}

// TestWSCallSlotAdmissionNeverLeaksSlots covers acquireCallSlot and runCall
// directly (LUP-205): an admitted call holds exactly one per-connection and one
// global slot, a refused call holds neither, both stages share one
// backpressure window, and a panicking handler is answered with -32000 while
// every slot and the reply reservation come back.
func TestWSCallSlotAdmissionNeverLeaksSlots(t *testing.T) {
	origTimeout := wsCallBackpressureTimeout
	defer func() { wsCallBackpressureTimeout = origTimeout }()
	wsCallBackpressureTimeout = 30 * time.Millisecond

	newConn := func(perConn, global int) *wsConn {
		return &wsConn{
			respCh:    make(chan []byte, 4),
			respSlots: make(chan struct{}, 4),
			callSem:   make(chan struct{}, perConn),
			closedCh:  make(chan struct{}),
			server:    &WSServer{callGate: make(chan struct{}, global)},
		}
	}
	held := func(c *wsConn) (int, int) { return len(c.callSem), len(c.server.callGate) }
	ctx := context.Background()

	// Admitted, then refused by the full global gate: only the first call's slots stay held.
	c := newConn(2, 1)
	if admitted, alive := c.acquireCallSlot(ctx); !admitted || !alive {
		t.Fatalf("first acquire = (%v, %v), want (true, true)", admitted, alive)
	}
	if conn, global := held(c); conn != 1 || global != 1 {
		t.Fatalf("after admit held = (%d, %d), want (1, 1)", conn, global)
	}
	if admitted, alive := c.acquireCallSlot(ctx); admitted || !alive {
		t.Fatalf("acquire with full global gate = (%v, %v), want (false, true)", admitted, alive)
	}
	if conn, global := held(c); conn != 1 || global != 1 {
		t.Fatalf("global-gate timeout leaked slots: held = (%d, %d), want (1, 1)", conn, global)
	}
	c.releaseCallSlots()
	if conn, global := held(c); conn != 0 || global != 0 {
		t.Fatalf("after release held = (%d, %d), want (0, 0)", conn, global)
	}

	// Refused by the full per-connection quota: the global gate is never touched.
	c = newConn(1, 4)
	c.callSem <- struct{}{}
	if admitted, alive := c.acquireCallSlot(ctx); admitted || !alive {
		t.Fatalf("acquire with full per-conn quota = (%v, %v), want (false, true)", admitted, alive)
	}
	if conn, global := held(c); conn != 1 || global != 0 {
		t.Fatalf("per-conn timeout held = (%d, %d), want (1, 0)", conn, global)
	}

	// Connection closed, or its context cancelled, while waiting for the
	// global slot: not alive, and the per-connection slot is returned.
	wsCallBackpressureTimeout = time.Minute
	c = newConn(2, 1)
	c.server.callGate <- struct{}{}
	close(c.closedCh)
	if admitted, alive := c.acquireCallSlot(ctx); admitted || alive {
		t.Fatalf("acquire on closed conn = (%v, %v), want (false, false)", admitted, alive)
	}
	if conn, _ := held(c); conn != 0 {
		t.Fatalf("closed-conn refusal leaked %d per-conn slots", conn)
	}
	c = newConn(2, 1)
	c.server.callGate <- struct{}{}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if admitted, alive := c.acquireCallSlot(cancelled); admitted || alive {
		t.Fatalf("acquire with cancelled ctx = (%v, %v), want (false, false)", admitted, alive)
	}
	if conn, _ := held(c); conn != 0 {
		t.Fatalf("cancelled-ctx refusal leaked %d per-conn slots", conn)
	}

	// Both stages share one window: waiting 300 ms for the per-conn slot
	// leaves only ~100 ms of a 400 ms budget for the global slot.
	wsCallBackpressureTimeout = 400 * time.Millisecond
	c = newConn(1, 1)
	c.callSem <- struct{}{}
	c.server.callGate <- struct{}{}
	freed := make(chan struct{})
	go func() {
		defer close(freed)
		time.Sleep(300 * time.Millisecond)
		<-c.callSem
	}()
	start := time.Now()
	admitted, alive := c.acquireCallSlot(ctx)
	elapsed := time.Since(start)
	<-freed
	if admitted || !alive {
		t.Fatalf("acquire with shared budget = (%v, %v), want (false, true)", admitted, alive)
	}
	if elapsed >= 650*time.Millisecond {
		t.Fatalf("acquire took %v; per-conn and global waits must share one 400ms budget", elapsed)
	}
	if conn, global := held(c); conn != 0 || global != 1 {
		t.Fatalf("shared-budget timeout held = (%d, %d), want (0, 1)", conn, global)
	}

	// A panicking handler is recovered by the dispatcher inside runCall, as
	// serveConn runs it: the call gets -32000 with its id and nothing leaks.
	wsCallBackpressureTimeout = 30 * time.Millisecond
	disp := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	disp.RegisterMethod("test.panic", func(context.Context, json.RawMessage) (any, error) {
		panic("handler panic")
	})
	c = newConn(1, 1)
	c.dispatcher = disp
	if !c.reserveResponseSlot(ctx) {
		t.Fatalf("reserve reply slot before panic failed")
	}
	if admitted, alive := c.acquireCallSlot(ctx); !admitted || !alive {
		t.Fatalf("acquire before panic = (%v, %v), want (true, true)", admitted, alive)
	}
	func() {
		defer c.releaseCallSlots()
		c.runCall(ctx, []byte(`{"jsonrpc":"2.0","id":1,"method":"test.panic"}`))
	}()
	if conn, global := held(c); conn != 0 || global != 0 {
		t.Fatalf("panicking handler leaked slots: held = (%d, %d), want (0, 0)", conn, global)
	}
	select {
	case raw := <-c.respCh:
		c.releaseResponseSlot() // what the writer does on dequeue
		var resp RPCResponse
		if err := json.Unmarshal(raw, &resp); err != nil || resp.Error == nil ||
			resp.Error.Code != ErrCodeDefault || resp.Error.Message != "method handler crashed" || string(resp.ID) != "1" {
			t.Fatalf("panic reply = %s (err=%v), want -32000 \"method handler crashed\" with id 1", raw, err)
		}
	default:
		t.Fatalf("panicking handler queued no -32000 reply")
	}
	if n := len(c.respSlots); n != 0 {
		t.Fatalf("panicking handler leaked %d reply reservations", n)
	}

	// A conn without a server (unit-test construction) only uses its own quota.
	bare := &wsConn{callSem: make(chan struct{}, 1), closedCh: make(chan struct{})}
	if admitted, alive := bare.acquireCallSlot(ctx); !admitted || !alive {
		t.Fatalf("serverless acquire = (%v, %v), want (true, true)", admitted, alive)
	}
	bare.releaseCallSlots()
	if len(bare.callSem) != 0 {
		t.Fatalf("serverless release left %d per-conn slots held", len(bare.callSem))
	}
}

// encodePanicResult is a handler result whose JSON encoding panics.
type encodePanicResult struct{}

func (encodePanicResult) MarshalJSON() ([]byte, error) { panic("encode panic") }

// TestWSDispatchPanicSafetyNetSettlesReservation covers runCall's safety net
// for a panic outside any handler directly. While the payload can still be
// classified, its call gets -32603 through the reply reservation. When even
// that panics (a nil dispatcher here), the call gets no reply, the reservation
// is returned and the connection is closed. Both are logged and neither
// panic leaves runCall.
func TestWSDispatchPanicSafetyNetSettlesReservation(t *testing.T) {
	logger := new(ErrorLogRecorder)
	newConn := func(d *Dispatcher) (*wsConn, net.Conn) {
		serverSide, clientSide := net.Pipe()
		t.Cleanup(func() { _ = serverSide.Close(); _ = clientSide.Close() })
		return &wsConn{
			id:         7,
			conn:       serverSide,
			respCh:     make(chan []byte, 2),
			respSlots:  make(chan struct{}, 2),
			callSem:    make(chan struct{}, 1),
			closedCh:   make(chan struct{}),
			server:     &WSServer{cfg: Config{Logger: logger}, callGate: make(chan struct{}, 1)},
			dispatcher: d,
		}, clientSide
	}
	run := func(c *wsConn, payload string) {
		t.Helper()
		ctx := context.Background()
		if !c.reserveResponseSlot(ctx) {
			t.Fatalf("reserve reply slot failed")
		}
		if admitted, alive := c.acquireCallSlot(ctx); !admitted || !alive {
			t.Fatalf("acquire = (%v, %v), want (true, true)", admitted, alive)
		}
		func() {
			defer c.releaseCallSlots()
			c.runCall(ctx, []byte(payload))
		}()
		if len(c.callSem) != 0 || len(c.server.callGate) != 0 {
			t.Fatalf("dispatch panic leaked call slots: conn=%d global=%d", len(c.callSem), len(c.server.callGate))
		}
	}
	closed := func(c *wsConn) bool {
		select {
		case <-c.closedCh:
			return true
		default:
			return false
		}
	}

	// The result's encoding panics: -32603 for the call, connection kept.
	disp := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	disp.RegisterMethod("test.badresult", func(context.Context, json.RawMessage) (any, error) {
		return encodePanicResult{}, nil
	})
	c, _ := newConn(disp)
	run(c, `{"jsonrpc":"2.0","id":1,"method":"test.badresult"}`)
	select {
	case raw := <-c.respCh:
		if want := `{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"internal error"}}`; string(raw) != want {
			t.Fatalf("dispatch panic reply = %s, want %s", raw, want)
		}
		if n := len(c.respSlots); n != 1 {
			t.Fatalf("queued reply holds %d reservations, want 1", n)
		}
		c.releaseResponseSlot() // what the writer does on dequeue
	default:
		t.Fatalf("dispatch panic queued no -32603 reply")
	}
	if closed(c) {
		t.Fatalf("an answered dispatch panic closed the connection")
	}
	records := logger.Take()
	if len(records) != 1 || records[0].Msg != "WS RPC dispatch crashed outside a method handler" ||
		records[0].Fields["conn"] != "7" || records[0].Fields["panic"] != "encode panic" ||
		!strings.Contains(records[0].Fields["stack"], "encodePanicResult") {
		t.Fatalf("dispatch panic log = %+v", records)
	}

	// Classifying the payload panics as well: no reply, reservation returned,
	// connection closed.
	c, clientSide := newConn(nil)
	run(c, `{"jsonrpc":"2.0","id":2,"method":"test.badresult"}`)
	if n := len(c.respCh); n != 0 {
		t.Fatalf("unanswerable dispatch panic queued %d replies", n)
	}
	if n := len(c.respSlots); n != 0 {
		t.Fatalf("unanswerable dispatch panic leaked %d reply reservations", n)
	}
	if !closed(c) {
		t.Fatalf("unanswerable dispatch panic left the connection open")
	}
	_ = clientSide.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := clientSide.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("client read after unanswerable dispatch panic = %v, want EOF", err)
	}
	records = logger.Take()
	if len(records) != 2 || records[0].Msg != "WS RPC dispatch crashed outside a method handler" ||
		records[1].Msg != "WS RPC internal error reply crashed; closing connection" || records[1].Fields["conn"] != "7" {
		t.Fatalf("unanswerable dispatch panic log = %+v", records)
	}
}

// TestWSReplyReservationNeverBlocksCallWorkers covers the LUP-205 reply
// reservation directly: with every reply slot reserved and nothing draining
// the queue, admitted calls still finish and return their call slots; the next
// reservation (the read loop's backpressure point) waits while holding no call
// slot; and a call with no reply returns its reservation.
func TestWSReplyReservationNeverBlocksCallWorkers(t *testing.T) {
	const queueCap = 4
	disp := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	disp.RegisterMethod("test.ping", func(context.Context, json.RawMessage) (any, error) {
		return "pong", nil
	})
	c := &wsConn{
		respCh:     make(chan []byte, queueCap),
		respSlots:  make(chan struct{}, queueCap),
		callSem:    make(chan struct{}, MaxWSCallsPerConn),
		closedCh:   make(chan struct{}),
		server:     &WSServer{callGate: make(chan struct{}, 2)},
		dispatcher: disp,
	}
	ctx := context.Background()

	// Fill the whole queue with no writer running: every worker still exits.
	var workers sync.WaitGroup
	for id := 1; id <= queueCap; id++ {
		if !c.reserveResponseSlot(ctx) {
			t.Fatalf("reserve %d/%d failed", id, queueCap)
		}
		if admitted, alive := c.acquireCallSlot(ctx); !admitted || !alive {
			t.Fatalf("acquire %d = (%v, %v), want (true, true)", id, admitted, alive)
		}
		workers.Add(1)
		go func(id int) {
			defer workers.Done()
			defer c.releaseCallSlots()
			c.runCall(ctx, []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"test.ping"}`, id)))
		}(id)
	}
	done := make(chan struct{})
	go func() { workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("call workers blocked handing replies to a full, undrained queue")
	}
	if len(c.respCh) != queueCap || len(c.respSlots) != queueCap || len(c.callSem) != 0 || len(c.server.callGate) != 0 {
		t.Fatalf("after full queue: queued=%d reserved=%d conn=%d global=%d, want %d/%d/0/0",
			len(c.respCh), len(c.respSlots), len(c.callSem), len(c.server.callGate), queueCap, queueCap)
	}

	// The read loop's next reservation waits, holding no call slot, until the
	// writer dequeues a reply.
	waitCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	reserved := c.reserveResponseSlot(waitCtx)
	cancel()
	if reserved {
		t.Fatalf("reserved a reply slot beyond the queue capacity")
	}
	<-c.respCh
	c.releaseResponseSlot() // what the writer does on dequeue
	if !c.reserveResponseSlot(ctx) {
		t.Fatalf("reserve after the writer dequeued a reply failed")
	}

	// A call with no reply (notification) returns its reservation.
	c.releaseResponseSlot()
	before := len(c.respSlots)
	if !c.reserveResponseSlot(ctx) {
		t.Fatalf("reserve for notification failed")
	}
	if admitted, alive := c.acquireCallSlot(ctx); !admitted || !alive {
		t.Fatalf("acquire for notification = (%v, %v), want (true, true)", admitted, alive)
	}
	func() {
		defer c.releaseCallSlots()
		c.runCall(ctx, []byte(`{"jsonrpc":"2.0","method":"test.ping"}`))
	}()
	if got := len(c.respSlots); got != before {
		t.Fatalf("notification left %d reservations, want %d", got, before)
	}

	// A connection that closes while the read loop waits for room is not alive.
	c.respSlots <- struct{}{}
	close(c.closedCh)
	if c.reserveResponseSlot(ctx) {
		t.Fatalf("reserve on a full queue of a closed connection succeeded")
	}
}

// TestRejectPayloadMatchesDispatchClassification checks that rejectPayload,
// used for WS overload and internal-error replies, answers every payload exactly
// as HandlePayload does when each handler fails with the same error, without
// running any handler; and that its batch scan honours the configured
// MaxBatchCalls with bounded work and the configured MaxBatchResponseBytes.
func TestRejectPayloadMatchesDispatchClassification(t *testing.T) {
	const msg = "overloaded"
	ctx := context.Background()
	var ran atomic.Int64
	newDisp := func(maxBatch, maxRespBytes int) *Dispatcher {
		d := NewDispatcher(maxBatch, maxRespBytes)
		d.RegisterMethod("test.ping", func(context.Context, json.RawMessage) (any, error) {
			ran.Add(1)
			return nil, &RPCError{Code: ErrCodeLimitExceeded, Message: msg}
		})
		return d
	}
	check := func(d *Dispatcher, payload string) ([]byte, bool) {
		t.Helper()
		want, wantHas := d.HandlePayload(ctx, []byte(payload))
		ran.Store(0)
		got, gotHas := d.rejectPayload([]byte(payload), ErrCodeLimitExceeded, msg)
		if n := ran.Load(); n != 0 {
			t.Fatalf("rejectPayload(%.80s) ran %d handlers", payload, n)
		}
		if gotHas != wantHas || !bytes.Equal(got, want) {
			t.Fatalf("rejectPayload(%.80s) = (%s, %v), dispatch = (%s, %v)", payload, got, gotHas, want, wantHas)
		}
		return got, gotHas
	}
	single := func(raw []byte) RPCResponse {
		t.Helper()
		var resp RPCResponse
		if err := json.Unmarshal(raw, &resp); err != nil || resp.Error == nil {
			t.Fatalf("reply %s (err=%v), want one JSON-RPC error", raw, err)
		}
		return resp
	}

	d := newDisp(3, MaxBatchResponseBytes)
	for _, p := range []string{
		`{"jsonrpc":"2.0","id":"s","method":"test.ping"}`,
		`{"jsonrpc":"2.0","id":1}`,
		`{"jsonrpc":"2.0","id":{},"method":"test.ping"}`,
		`{"jsonrpc":"2.0","id":1,"method":"nope"}`,
		`{"jsonrpc":"2.0","id":1,"method":"test.ping"} trailing`,
		`123`,
		`[1,{"jsonrpc":"2.0","id":9,"method":"test.ping"}]`,
	} {
		check(d, p)
	}

	// The classification cases the overload path must get right.
	if raw, has := check(d, `{"jsonrpc":"2.0","id":1,"result":"ok"}`); has {
		t.Fatalf("incoming response envelope answered: %s", raw)
	}
	if raw, has := check(d, `{"jsonrpc":"2.0","id":1,"error":{"code":1,"message":"x"}}`); has {
		t.Fatalf("incoming error envelope answered: %s", raw)
	}
	if raw, has := check(d, `{"jsonrpc":"2.0","method":"test.ping"}`); has {
		t.Fatalf("notification answered: %s", raw)
	}
	raw, _ := check(d, `{"jsonrpc":"2.0","id":null,"method":"test.ping"}`)
	if resp := single(raw); resp.Error.Code != ErrCodeLimitExceeded || string(resp.ID) != "null" {
		t.Fatalf("id:null call reply = %s, want -32005 with id null", raw)
	}
	raw, _ = check(d, `[]`)
	if resp := single(raw); resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("empty batch reply = %s, want -32600", raw)
	}
	raw, _ = check(d, `[1,2,3,4]`)
	if resp := single(raw); resp.Error.Code != ErrCodeInvalidRequest || resp.Error.Message != "batch exceeds maximum of 3 calls" {
		t.Fatalf("over-limit batch reply = %s, want -32600 for the configured maximum of 3", raw)
	}
	raw, _ = check(d, `[{"jsonrpc":"2.0","id":1,"method":"test.ping"},{"jsonrpc":"2.0","method":"test.ping"},{"jsonrpc":"2.0","id":2,"result":"ok"}]`)
	var batch []RPCResponse
	if err := json.Unmarshal(raw, &batch); err != nil || len(batch) != 1 || batch[0].Error.Code != ErrCodeLimitExceeded || string(batch[0].ID) != "1" {
		t.Fatalf("mixed batch reply = %s (err=%v), want only id 1's -32005", raw, err)
	}
	if raw, has := check(d, `[{"jsonrpc":"2.0","method":"test.ping"},{"jsonrpc":"2.0","id":2,"result":"ok"}]`); has {
		t.Fatalf("batch of notifications and response envelopes answered: %s", raw)
	}

	// The batch reply honours MaxBatchResponseBytes: once the next -32005 would
	// cross it, that item and the rest get -32003, ids preserved.
	small := newDisp(MaxBatchCalls, 300)
	var calls []string
	for id := 1; id <= 10; id++ {
		calls = append(calls, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"test.ping"}`, id))
	}
	raw, _ = check(small, "["+strings.Join(calls, ",")+"]")
	batch = nil
	if err := json.Unmarshal(raw, &batch); err != nil || len(batch) != 10 {
		t.Fatalf("capped batch reply = %s (err=%v), want 10 errors", raw, err)
	}
	limited, truncatedAt := 0, -1
	for i, r := range batch {
		if string(r.ID) != fmt.Sprint(i+1) {
			t.Fatalf("capped batch reply[%d] id = %s, want %d", i, r.ID, i+1)
		}
		switch {
		case r.Error.Code == ErrCodeLimitExceeded && truncatedAt < 0:
			limited++
		case r.Error.Code == ErrCodeResponseTooLarge:
			if truncatedAt < 0 {
				truncatedAt = i
			}
		default:
			t.Fatalf("capped batch reply[%d] = %+v after truncation at %d", i, r.Error, truncatedAt)
		}
	}
	if limited == 0 || truncatedAt < 0 {
		t.Fatalf("capped batch reply = %s, want -32005 then -32003 once 300 B is reached", raw)
	}
	prefix, _ := json.Marshal(batch[:limited])
	if len(prefix) > 300 {
		t.Fatalf("-32005 part of the capped reply is %d B, over the 300 B cap", len(prefix))
	}

	// Over-limit batches are refused after bounded work: a 2,000,001-element
	// array allocates about as little as a 1,001-element one, where decoding
	// every element first would allocate well over 50 MB.
	huge := []byte("[" + strings.Repeat("0,", 2_000_000) + "0]")
	full := newDisp(MaxBatchCalls, MaxBatchResponseBytes)
	for name, run := range map[string]func() ([]byte, bool){
		"rejectPayload": func() ([]byte, bool) { return full.rejectPayload(huge, ErrCodeLimitExceeded, msg) },
		"HandlePayload": func() ([]byte, bool) { return full.HandlePayload(ctx, huge) },
	} {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		raw, has := run()
		runtime.ReadMemStats(&after)
		if !has {
			t.Fatalf("%s(huge batch) gave no reply", name)
		}
		if resp := single(raw); resp.Error.Code != ErrCodeInvalidRequest {
			t.Fatalf("%s(huge batch) = %s, want -32600", name, raw)
		}
		if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 4<<20 {
			t.Fatalf("%s(huge batch) allocated %d B, want bounded by MaxBatchCalls (< 4 MiB)", name, alloc)
		}
	}
}
