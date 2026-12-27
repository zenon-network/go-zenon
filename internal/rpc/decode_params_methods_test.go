package rpc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/rpc"
)

// LUP-202 (#65): every registered method must answer a params array far past
// its argument limit byte-for-byte as it answers one just past it, without
// paying for every element. Before the fix the 512 KiB array below allocated
// about 33 MiB per call.

// zeroParams returns a JSON array of n zeros.
func zeroParams(n int) []byte {
	if n == 0 {
		return []byte("[]")
	}
	return []byte("[" + strings.Repeat("0,", n-1) + "0]")
}

// bigZeroParams is a 512 KiB `[0,0,…]`.
var bigZeroParams = zeroParams((512<<10 - 1) / 2)

// allocDuring returns the bytes the process allocated while fn ran. It does not
// force a GC: callers make the same call on a small input first, which fills
// the sync.Pools on that path, so a single measurement is not charged for
// refilling them.
func allocDuring(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func rpcErrorOf(t *testing.T, method string, resp []byte) *rpc.RPCError {
	t.Helper()
	var env struct {
		Error *rpc.RPCError `json:"error"`
	}
	if err := json.Unmarshal(resp, &env); err != nil {
		t.Fatalf("%s: unmarshal response %s: %v", method, resp, err)
	}
	return env.Error
}

func TestOversizedParamsArrayParityAcrossAllMethods(t *testing.T) {
	env := newRPCTestEnv(t, nil, nil)
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	// ledger.subscribe refuses HTTP calls before it reads params. Its
	// decodeParams(raw, 1, 2) is exercised over a real WebSocket by
	// TestOversizedParamsArrayLedgerSubscribeOverWebSocket.
	const httpRefusal = `{"jsonrpc":"2.0","id":7,"error":{"code":-32000,"message":"notifications not supported on HTTP"}}`
	paramsUnread := map[string]string{"ledger.subscribe": httpRefusal}

	request := func(method string, params []byte) []byte {
		return fmt.Appendf(nil, `{"jsonrpc":"2.0","id":7,"method":%q,"params":%s}`, method, params)
	}
	handle := func(method string, payload []byte) []byte {
		t.Helper()
		resp, ok := d.HandlePayload(context.Background(), payload)
		if !ok {
			t.Fatalf("%s: no response", method)
		}
		return resp
	}
	call := func(method string, params []byte) []byte {
		t.Helper()
		return handle(method, request(method, params))
	}

	const maxAlloc = 2*512<<10 + 256<<10 // the envelope's copy of params plus slack
	tooMany := regexp.MustCompile(`^too many arguments, want at most (\d+)$`)

	methods := d.MethodNames()
	sort.Strings(methods)
	if len(methods) != 82 {
		t.Fatalf("registered methods = %d, want 82", len(methods))
	}
	var worstAlloc uint64
	var worstMethod string
	defer func() {
		t.Logf("most allocated for %d-byte params: %d bytes (%s)", len(bigZeroParams), worstAlloc, worstMethod)
	}()
	for _, method := range methods {
		// The 64-element call takes the same path as the big one, so it also
		// warms the pools for the measurement that follows.
		ref := call(method, zeroParams(64))
		bigRequest := request(method, bigZeroParams)
		var got []byte
		alloc := allocDuring(func() { got = handle(method, bigRequest) })
		if !bytes.Equal(got, ref) {
			t.Fatalf("%s: %d-element params = %s, 64-element params = %s", method, (len(bigZeroParams)+1)/2, got, ref)
		}
		if alloc > worstAlloc {
			worstAlloc, worstMethod = alloc, method
		}
		if alloc > maxAlloc {
			t.Fatalf("%s: %d-byte params allocated %d bytes, want <= %d", method, len(bigZeroParams), alloc, maxAlloc)
		}

		if want, ok := paramsUnread[method]; ok {
			if string(ref) != want {
				t.Fatalf("%s: 64-element params = %s, want %s", method, ref, want)
			}
			continue
		}
		rpcErr := rpcErrorOf(t, method, ref)
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeInvalidParams {
			t.Fatalf("%s: 64-element params = %s, want -32602", method, ref)
		}
		m := tooMany.FindStringSubmatch(rpcErr.Message)
		if m == nil {
			t.Fatalf("%s: 64-element params = %s, want \"too many arguments\"", method, ref)
		}
		limit, _ := strconv.Atoi(m[1])
		if limit > 5 {
			t.Fatalf("%s: want at most %d, no handler accepts more than 5", method, limit)
		}

		// maxCount+1 is rejected exactly like the oversized array; maxCount
		// gets past the count check.
		if over := call(method, zeroParams(limit+1)); !bytes.Equal(over, ref) {
			t.Fatalf("%s: %d-element params = %s, want %s", method, limit+1, over, ref)
		}
		if atLimit := call(method, zeroParams(limit)); bytes.Contains(atLimit, []byte("too many arguments")) {
			t.Fatalf("%s: %d-element params = %s, want past the count check", method, limit, atLimit)
		}

		// Non-array params keep the same -32602 everywhere.
		for _, bad := range []string{`{}`, `"x"`, `7`, `true`} {
			resp := call(method, []byte(bad))
			e := rpcErrorOf(t, method, resp)
			if e == nil || e.Code != rpc.ErrCodeInvalidParams || e.Message != "invalid params: expected JSON array" {
				t.Fatalf("%s: params %s = %s, want -32602 expected JSON array", method, bad, resp)
			}
		}
	}
}

// ledger.subscribe reads its params only on a WebSocket connection, so its
// decodeParams(raw, 1, 2) is checked over one: an oversized array is answered
// exactly like three arguments, without paying for every element.
func TestOversizedParamsArrayLedgerSubscribeOverWebSocket(t *testing.T) {
	env := newRPCTestEnv(t, nil, nil)
	defer env.close()

	cfg := rpc.DefaultConfig()
	cfg.EnableHTTP = false
	cfg.WSPort = 0
	srv := rpc.NewServer(cfg, env.backend)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	ws, status, err := dialTestWS(srv.WSServer().Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dialTestWS: status=%d err=%v", status, err)
	}
	defer ws.close()

	request := func(params []byte) []byte {
		return fmt.Appendf(nil, `{"jsonrpc":"2.0","id":7,"method":"ledger.subscribe","params":%s}`, params)
	}
	roundTrip := func(req []byte) []byte {
		t.Helper()
		if err := ws.writeMaskedFrame(0x1, true, req); err != nil {
			t.Fatalf("ws write: %v", err)
		}
		op, resp, err := ws.readServerFrame(10 * time.Second)
		if err != nil || op != 0x1 {
			t.Fatalf("ws read: op=0x%x err=%v", op, err)
		}
		return resp
	}
	subscribe := func(params []byte) []byte {
		t.Helper()
		return roundTrip(request(params))
	}

	const tooMany = `{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"too many arguments, want at most 2"}}`
	for _, n := range []int{3, 64} {
		if resp := subscribe(zeroParams(n)); string(resp) != tooMany {
			t.Fatalf("ledger.subscribe over WS with %d-element params = %s, want %s", n, resp, tooMany)
		}
	}

	// The calls above warm the same path. Client and server share this
	// process, so the round trip pays for about four copies of the request:
	// the client's masked frame, the server's read buffer (which doubles up to
	// the frame size, so about two) and the envelope's copy of params. Legacy
	// added ~33 MiB, about 64 copies, on top of that.
	bigRequest := request(bigZeroParams)
	var resp []byte
	alloc := allocDuring(func() { resp = roundTrip(bigRequest) })
	if string(resp) != tooMany {
		t.Fatalf("ledger.subscribe over WS with %d-byte params = %s, want %s", len(bigZeroParams), resp, tooMany)
	}
	if maxAlloc := uint64(8*len(bigZeroParams) + 256<<10); alloc > maxAlloc {
		t.Fatalf("ledger.subscribe over WS with %d-byte params allocated %d bytes, want <= %d", len(bigZeroParams), alloc, maxAlloc)
	}
	t.Logf("ledger.subscribe over WS with %d-byte params: %d bytes allocated", len(bigZeroParams), alloc)

	// Two arguments get past the count check to the stream-name decode; zero
	// arguments and non-arrays fail decodeParams as everywhere else.
	if resp := subscribe(zeroParams(2)); bytes.Contains(resp, []byte("too many arguments")) || rpcErrorOf(t, "ledger.subscribe", resp) == nil {
		t.Fatalf("ledger.subscribe over WS with 2-element params = %s, want an error past the count check", resp)
	}
	const tooFew = `{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"too few arguments, want at least 1"}}`
	if resp := subscribe(zeroParams(0)); string(resp) != tooFew {
		t.Fatalf("ledger.subscribe over WS with [] = %s, want %s", resp, tooFew)
	}
	const notArray = `{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"invalid params: expected JSON array"}}`
	for _, bad := range []string{`{}`, `"momentums"`, `7`, `true`} {
		if resp := subscribe([]byte(bad)); string(resp) != notArray {
			t.Fatalf("ledger.subscribe over WS with params %s = %s, want %s", bad, resp, notArray)
		}
	}
}
