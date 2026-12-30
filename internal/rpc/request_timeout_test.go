package rpc_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
)

// TestLUP65DeepBridgeListScansAvoidRedundantABIDecodes verifies that multi-pass
// deep pages on unsigned wrap and unwrap bridge listings do not re-decode the
// entire prefix on every pass: pass 1 decodes each candidate once, skip passes
// decode zero entries, and the final page pass decodes only the returned page.
func TestLUP65DeepBridgeListScansAvoidRedundantABIDecodes(t *testing.T) {
	e := newLUP194Env(t)
	t.Cleanup(rpc.SetBridgeListWindowCapForTest(0))
	rpc.SetBridgeListWindowCapForTest(2)

	var stats lup194SelectStats
	stats.install(t)

	unwrapTo := e.fix.unwrapAddrs[0]
	unwrapCandidates := 0
	for _, u := range e.fix.unwraps {
		if bytes.Contains(u.value, unwrapTo[:]) {
			unwrapCandidates++
		}
	}

	cases := []struct {
		name         string
		call         lup194Call
		prefix       byte
		pass1Decodes int
	}{
		{
			name:         "unsigned_wrap_deep_page",
			call:         lup194WrapUnsigned(5, 2), // offset 10, cap 2 -> 6 passes
			prefix:       bridge.PrefixWrapRequest,
			pass1Decodes: len(e.fix.wraps),
		},
		{
			name:         "unwrap_all_deep_page",
			call:         lup194UnwrapAll(7, 3), // offset 21, cap 2 -> 12 passes
			prefix:       bridge.PrefixUnwrapRequest,
			pass1Decodes: len(e.fix.unwraps),
		},
		{
			name:         "unwrap_by_to_deep_page",
			call:         lup194UnwrapByTo(unwrapTo.String(), 3, 2), // offset 6, cap 2 -> 4 passes
			prefix:       bridge.PrefixUnwrapRequest,
			pass1Decodes: unwrapCandidates,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dlog lup194DecodeLog
			dlog.install(t, tc.prefix)
			stats.take()

			got, rpcErr := callRPC(t, e.d, tc.call.method, tc.call.params)
			if rpcErr != nil {
				t.Fatalf("%s: unexpected error %v", tc.call, rpcErr)
			}
			selects, passes, peak := stats.take()
			decodes := len(dlog.take())

			legacy, err := tc.call.legacy(e.vctx)
			if err != nil {
				t.Fatalf("%s: legacy: %v", tc.call, err)
			}
			want, err := json.Marshal(legacy)
			if err != nil {
				t.Fatalf("%s: marshal legacy: %v", tc.call, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("%s: response diverges from legacy\n got: %s\nwant: %s", tc.call, got, want)
			}
			var page lup194Page
			if err := json.Unmarshal(got, &page); err != nil {
				t.Fatalf("%s: unmarshal: %v", tc.call, err)
			}
			if selects != 1 || passes < 4 {
				t.Fatalf("%s: selects=%d passes=%d, want 1 selection with >=4 passes", tc.call, selects, passes)
			}
			if bound := max(2, int(tc.call.pSize)); peak > bound {
				t.Fatalf("%s: peak=%d exceeds bound %d", tc.call, peak, bound)
			}
			wantDecodes := tc.pass1Decodes + len(page.List)
			if decodes != wantDecodes {
				t.Fatalf("%s (%d passes): decoded %d entries, want exactly %d (pass1=%d + page=%d; old quadratic was %d)",
					tc.call, passes, decodes, wantDecodes, tc.pass1Decodes, len(page.List), passes*tc.pass1Decodes)
			}
		})
	}
}

func TestLUP65RequestTimeoutDefaults(t *testing.T) {
	cfg := rpc.DefaultConfig()
	if cfg.RequestTimeout != rpc.DefaultRequestTimeout {
		t.Fatalf("DefaultConfig().RequestTimeout = %v, want %v", cfg.RequestTimeout, rpc.DefaultRequestTimeout)
	}
	if rpc.DefaultRequestTimeout <= 0 || rpc.DefaultRequestTimeout >= rpc.HTTPWriteTimeout {
		t.Fatalf("DefaultRequestTimeout = %v must be in (0, HTTPWriteTimeout=%v)", rpc.DefaultRequestTimeout, rpc.HTTPWriteTimeout)
	}
	if rpc.DefaultPublishReorgWaitBudget >= rpc.DefaultRequestTimeout {
		t.Fatalf("DefaultPublishReorgWaitBudget = %v must stay below DefaultRequestTimeout = %v",
			rpc.DefaultPublishReorgWaitBudget, rpc.DefaultRequestTimeout)
	}
}

func TestLUP65HTTPRequestTimeoutEnforcedSingleAndBatch(t *testing.T) {
	const timeout = 60 * time.Millisecond

	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	var sawDeadline atomic.Bool
	disp.RegisterMethod("test.slow", func(ctx context.Context, _ json.RawMessage) (any, error) {
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= timeout+50*time.Millisecond {
			sawDeadline.Store(true)
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	var batchSteps atomic.Int32
	disp.RegisterMethod("test.batchStep", func(ctx context.Context, _ json.RawMessage) (any, error) {
		batchSteps.Add(1)
		timer := time.NewTimer(25 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return "ok", nil
		}
	})

	cfg := rpc.DefaultConfig()
	cfg.RequestTimeout = timeout
	httpSrv := rpc.NewHTTPServer(cfg, disp)

	// 1. Single call observes deadline and returns -32000 context deadline exceeded.
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.slow","params":[]}`))
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	start := time.Now()
	httpSrv.Handler().ServeHTTP(rec, req)
	elapsed := time.Since(start)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP single status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if !sawDeadline.Load() {
		t.Fatalf("HTTP handler did not receive a bounded context deadline")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("HTTP single call took %v, expected ~%v", elapsed, timeout)
	}
	var env struct {
		Error *rpc.RPCError `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error == nil {
		t.Fatalf("HTTP single response = %s (%v), want RPC error", rec.Body.String(), err)
	}
	if env.Error.Code != rpc.ErrCodeDefault || env.Error.Message != context.DeadlineExceeded.Error() {
		t.Fatalf("HTTP single error = %+v, want -32000 %q", env.Error, context.DeadlineExceeded.Error())
	}

	// 2. Batch of 50 calls stops executing handlers once RequestTimeout expires
	//    AND still answers every remaining ID with context deadline exceeded.
	const batchCount = 50
	items := make([]string, batchCount)
	for i := range items {
		items[i] = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"test.batchStep","params":[]}`, i+1)
	}
	batchBody := "[" + strings.Join(items, ",") + "]"
	breq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(batchBody))
	breq.Host = "localhost"
	breq.Header.Set("Content-Type", "application/json")
	brec := httptest.NewRecorder()
	start = time.Now()
	httpSrv.Handler().ServeHTTP(brec, breq)
	elapsed = time.Since(start)
	if brec.Code != http.StatusOK {
		t.Fatalf("HTTP batch status = %d, want 200", brec.Code)
	}
	if got := batchSteps.Load(); got == 0 || got >= batchCount {
		t.Fatalf("HTTP batch executed %d/%d steps, want early stop on RequestTimeout", got, batchCount)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("HTTP batch took %v, expected ~%v", elapsed, timeout)
	}
	var batchResp []struct {
		ID     int           `json:"id"`
		Result string        `json:"result"`
		Error  *rpc.RPCError `json:"error"`
	}
	if err := json.Unmarshal(brec.Body.Bytes(), &batchResp); err != nil {
		t.Fatalf("HTTP batch unmarshal %s: %v", brec.Body.String(), err)
	}
	if len(batchResp) != batchCount {
		t.Fatalf("HTTP batch answered %d/%d ids, want every id answered", len(batchResp), batchCount)
	}
	deadlineErrs := 0
	for i, item := range batchResp {
		if item.ID != i+1 {
			t.Fatalf("HTTP batch[%d].ID = %d, want %d", i, item.ID, i+1)
		}
		if item.Error != nil {
			if item.Error.Code != rpc.ErrCodeDefault || item.Error.Message != context.DeadlineExceeded.Error() {
				t.Fatalf("HTTP batch[%d].Error = %+v, want -32000 %q", i, item.Error, context.DeadlineExceeded.Error())
			}
			deadlineErrs++
		}
	}
	if deadlineErrs == 0 {
		t.Fatalf("HTTP batch had 0 deadline errors across %d responses", len(batchResp))
	}

	// 3. Notifications followed by a call with an ID: even if the notifications
	//    exhaust RequestTimeout, the trailing call still receives its error reply.
	notifBatch := `[{"jsonrpc":"2.0","method":"test.slow","params":[]},{"jsonrpc":"2.0","method":"test.batchStep","params":[]},{"jsonrpc":"2.0","id":77,"method":"test.batchStep","params":[]}]`
	nreq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(notifBatch))
	nreq.Host = "localhost"
	nreq.Header.Set("Content-Type", "application/json")
	nrec := httptest.NewRecorder()
	httpSrv.Handler().ServeHTTP(nrec, nreq)
	if nrec.Code != http.StatusOK {
		t.Fatalf("HTTP notif-then-call status = %d, want 200", nrec.Code)
	}
	var notifResp []struct {
		ID    int           `json:"id"`
		Error *rpc.RPCError `json:"error"`
	}
	if err := json.Unmarshal(nrec.Body.Bytes(), &notifResp); err != nil || len(notifResp) != 1 {
		t.Fatalf("HTTP notif-then-call body = %s (%v), want 1 response for id 77", nrec.Body.String(), err)
	}
	if notifResp[0].ID != 77 || notifResp[0].Error == nil || notifResp[0].Error.Message != context.DeadlineExceeded.Error() {
		t.Fatalf("HTTP notif-then-call[0] = %+v, want id=77 deadline error", notifResp[0])
	}
}

func TestLUP65WSRequestTimeoutEnforcedSingleAndBatch(t *testing.T) {
	const timeout = 60 * time.Millisecond

	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	var sawDeadline atomic.Bool
	disp.RegisterMethod("test.slow", func(ctx context.Context, _ json.RawMessage) (any, error) {
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= timeout+50*time.Millisecond {
			sawDeadline.Store(true)
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	disp.RegisterMethod("test.fast", func(_ context.Context, _ json.RawMessage) (any, error) {
		return "pong", nil
	})
	var batchSteps atomic.Int32
	disp.RegisterMethod("test.batchStep", func(ctx context.Context, _ json.RawMessage) (any, error) {
		batchSteps.Add(1)
		timer := time.NewTimer(25 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return "ok", nil
		}
	})

	cfg := rpc.DefaultConfig()
	cfg.WSPort = 0
	cfg.RequestTimeout = timeout
	wsSrv := rpc.NewWSServer(cfg, disp, rpc.NewSubscriptionManager(cfg.MaxSubscriptionsPerConn, cfg.MaxSubscriptions))
	if err := wsSrv.Start(context.Background()); err != nil {
		t.Fatalf("WS Start: %v", err)
	}
	defer wsSrv.Stop()

	cli, status, err := dialTestWS(wsSrv.Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dialTestWS: status=%d err=%v", status, err)
	}
	defer cli.close()

	// 1. Single WS call hits per-request deadline and returns -32000 context deadline exceeded.
	if err := cli.writeMaskedFrame(0x1, true, []byte(`{"jsonrpc":"2.0","id":1,"method":"test.slow","params":[]}`)); err != nil {
		t.Fatalf("write slow: %v", err)
	}
	_, resp, err := cli.readServerFrame(3 * time.Second)
	if err != nil {
		t.Fatalf("read slow resp: %v", err)
	}
	if !sawDeadline.Load() {
		t.Fatalf("WS handler did not receive a bounded context deadline")
	}
	var env struct {
		Error *rpc.RPCError `json:"error"`
	}
	if err := json.Unmarshal(resp, &env); err != nil || env.Error == nil {
		t.Fatalf("WS slow resp = %s (%v), want RPC error", resp, err)
	}
	if env.Error.Code != rpc.ErrCodeDefault || env.Error.Message != context.DeadlineExceeded.Error() {
		t.Fatalf("WS slow error = %+v, want -32000 %q", env.Error, context.DeadlineExceeded.Error())
	}

	// 2. WS batch stops executing handlers once RequestTimeout expires AND still
	//    answers every single ID so WebSocket batch clients never hang.
	const batchCount = 50
	items := make([]string, batchCount)
	for i := range items {
		items[i] = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"test.batchStep","params":[]}`, i+1)
	}
	if err := cli.writeMaskedFrame(0x1, true, []byte("["+strings.Join(items, ",")+"]")); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	_, bresp, err := cli.readServerFrame(3 * time.Second)
	if err != nil {
		t.Fatalf("read batch resp: %v", err)
	}
	if got := batchSteps.Load(); got == 0 || got >= batchCount {
		t.Fatalf("WS batch executed %d/%d steps, want early stop on RequestTimeout", got, batchCount)
	}
	var batchResp []struct {
		ID    int           `json:"id"`
		Error *rpc.RPCError `json:"error"`
	}
	if err := json.Unmarshal(bresp, &batchResp); err != nil {
		t.Fatalf("WS batch unmarshal %s: %v", bresp, err)
	}
	if len(batchResp) != batchCount {
		t.Fatalf("WS batch answered %d/%d ids, want every id answered", len(batchResp), batchCount)
	}
	wsDeadlineErrs := 0
	for i, item := range batchResp {
		if item.ID != i+1 {
			t.Fatalf("WS batch[%d].ID = %d, want %d", i, item.ID, i+1)
		}
		if item.Error != nil {
			if item.Error.Code != rpc.ErrCodeDefault || item.Error.Message != context.DeadlineExceeded.Error() {
				t.Fatalf("WS batch[%d].Error = %+v, want -32000 %q", i, item.Error, context.DeadlineExceeded.Error())
			}
			wsDeadlineErrs++
		}
	}
	if wsDeadlineErrs == 0 {
		t.Fatalf("WS batch had 0 deadline errors across %d responses", len(batchResp))
	}

	// 3. WS notifications followed by a call with an ID still gets its reply.
	notifBatch := `[{"jsonrpc":"2.0","method":"test.slow","params":[]},{"jsonrpc":"2.0","method":"test.batchStep","params":[]},{"jsonrpc":"2.0","id":88,"method":"test.batchStep","params":[]}]`
	if err := cli.writeMaskedFrame(0x1, true, []byte(notifBatch)); err != nil {
		t.Fatalf("write notif batch: %v", err)
	}
	_, nresp, err := cli.readServerFrame(3 * time.Second)
	if err != nil {
		t.Fatalf("read notif batch resp: %v", err)
	}
	var wsNotifResp []struct {
		ID    int           `json:"id"`
		Error *rpc.RPCError `json:"error"`
	}
	if err := json.Unmarshal(nresp, &wsNotifResp); err != nil || len(wsNotifResp) != 1 {
		t.Fatalf("WS notif-then-call resp = %s (%v), want 1 response for id 88", nresp, err)
	}
	if wsNotifResp[0].ID != 88 || wsNotifResp[0].Error == nil || wsNotifResp[0].Error.Message != context.DeadlineExceeded.Error() {
		t.Fatalf("WS notif-then-call[0] = %+v, want id=88 deadline error", wsNotifResp[0])
	}

	// 4. Connection remains healthy for subsequent fast calls.
	if err := cli.writeMaskedFrame(0x1, true, []byte(`{"jsonrpc":"2.0","id":99,"method":"test.fast","params":[]}`)); err != nil {
		t.Fatalf("write fast: %v", err)
	}
	_, fresp, err := cli.readServerFrame(2 * time.Second)
	if err != nil {
		t.Fatalf("read fast resp: %v", err)
	}
	if !bytes.Contains(fresp, []byte(`"pong"`)) {
		t.Fatalf("WS fast resp = %s, want pong", fresp)
	}
}

func TestLUP65BridgeScanHonorsServerRequestTimeoutOverHTTPAndWS(t *testing.T) {
	const timeout = 50 * time.Millisecond

	e := newLUP194Env(t)
	// Slow each bridge ABI decode slightly so the scan deterministically crosses RequestTimeout.
	t.Cleanup(rpc.SetBridgeListDecodeHook(func(byte, types.Hash) {
		time.Sleep(10 * time.Millisecond)
	}))

	cfg := rpc.DefaultConfig()
	cfg.HTTPPort = 0
	cfg.WSPort = 0
	cfg.RequestTimeout = timeout
	srv := rpc.NewServer(cfg, e.env.backend)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("Server Start: %v", err)
	}
	defer srv.Stop()

	payload := `{"jsonrpc":"2.0","id":7,"method":"embedded.bridge.getAllUnsignedWrapTokenRequests","params":[0,10]}`

	// HTTP (over real TCP listener)
	httpResp, err := http.Post("http://"+srv.HTTPServer().Addr()+"/", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("HTTP POST: %v", err)
	}
	hBody, err := io.ReadAll(httpResp.Body)
	_ = httpResp.Body.Close()
	if err != nil {
		t.Fatalf("HTTP read body: %v", err)
	}
	var hEnv struct {
		Error *rpc.RPCError `json:"error"`
	}
	if err := json.Unmarshal(hBody, &hEnv); err != nil || hEnv.Error == nil {
		t.Fatalf("HTTP bridge scan resp = %s (%v), want deadline error", hBody, err)
	}
	if hEnv.Error.Code != rpc.ErrCodeDefault || hEnv.Error.Message != context.DeadlineExceeded.Error() {
		t.Fatalf("HTTP bridge scan error = %+v, want -32000 %q", hEnv.Error, context.DeadlineExceeded.Error())
	}

	// WS
	cli, status, err := dialTestWS(srv.WSServer().Addr(), "")
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("dialTestWS: status=%d err=%v", status, err)
	}
	defer cli.close()
	if err := cli.writeMaskedFrame(0x1, true, []byte(payload)); err != nil {
		t.Fatalf("WS write: %v", err)
	}
	_, wresp, err := cli.readServerFrame(3 * time.Second)
	if err != nil {
		t.Fatalf("WS read: %v", err)
	}
	var wEnv struct {
		Error *rpc.RPCError `json:"error"`
	}
	if err := json.Unmarshal(wresp, &wEnv); err != nil || wEnv.Error == nil {
		t.Fatalf("WS bridge scan resp = %s (%v), want deadline error", wresp, err)
	}
	if wEnv.Error.Code != rpc.ErrCodeDefault || wEnv.Error.Message != context.DeadlineExceeded.Error() {
		t.Fatalf("WS bridge scan error = %+v, want -32000 %q", wEnv.Error, context.DeadlineExceeded.Error())
	}
}

// TestLUP65DeepUnwrapMatchToAddrRejectsCandidateFalsePositives verifies that on
// multi-pass deep unwrap scans filtered by toAddress, an entry belonging to a
// DIFFERENT recipient whose signature contains the target address's raw bytes
// (passing the candidate prefilter) is still rejected by matchToAddr on passes 2+.
func TestLUP65DeepUnwrapMatchToAddrRejectsCandidateFalsePositives(t *testing.T) {
	t.Cleanup(rpc.SetBridgeListWindowCapForTest(0))
	rpc.SetBridgeListWindowCapForTest(2)

	targetAddr := makeKey(120).addr
	otherAddr := makeKey(121).addr

	p := storage.NewPatch()
	activePairRaw, err := bridge.ABI().PackVariable("tokenPair",
		types.ZnnTokenStandard, "0x"+strings.Repeat("22", 20),
		true, true, true, common.FromUint64(1), uint32(0), uint32(10), "{}",
	)
	if err != nil {
		t.Fatalf("pack tokenPair: %v", err)
	}
	netRaw, err := bridge.ABI().PackVariable("networkInfo", uint32(2), uint32(1), "net-2-1", "0xbridge", "{}", [][]byte{activePairRaw})
	if err != nil {
		t.Fatalf("pack networkInfo: %v", err)
	}
	nk := bridge.NetworkInfoKey(2, 1)
	p.Put(contractStorageKey(types.BridgeContract, nk[:]), netRaw)

	// 8 real matches for targetAddr at heights 100..107.
	for i := 0; i < 8; i++ {
		tx := types.NewHash([]byte("lup65-real"), []byte{byte(i)})
		raw, err := bridge.ABI().PackVariable("unwrapRequest",
			uint64(100+i), uint32(2), uint32(1), targetAddr, "0x"+strings.Repeat("22", 20),
			types.ZnnTokenStandard, common.FromUint64(uint64(100+i)), "sig", uint8(0), uint8(0),
		)
		if err != nil {
			t.Fatalf("pack real unwrap %d: %v", i, err)
		}
		k := bridge.UnwrapRequestKey(tx, 0)
		p.Put(contractStorageKey(types.BridgeContract, k[:]), raw)
	}
	// 4 false-positive entries addressed to otherAddr whose signature embeds
	// targetAddr[:] raw bytes at heights interleaved in the deep window.
	for i := 0; i < 4; i++ {
		tx := types.NewHash([]byte("lup65-decoy"), []byte{byte(i)})
		raw, err := bridge.ABI().PackVariable("unwrapRequest",
			uint64(102+i), uint32(2), uint32(1), otherAddr, "0x"+strings.Repeat("22", 20),
			types.ZnnTokenStandard, common.FromUint64(uint64(900+i)), string(targetAddr[:]), uint8(0), uint8(0),
		)
		if err != nil {
			t.Fatalf("pack decoy unwrap %d: %v", i, err)
		}
		k := bridge.UnwrapRequestKey(tx, 0)
		p.Put(contractStorageKey(types.BridgeContract, k[:]), raw)
	}

	env := newRPCTestEnv(t, nil, p)
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()
	ms, rel := env.mp.GetFrontierMomentumStore()
	defer rel()
	vctx, err := rpc.NewBridgeVmContextForTest(ms, env.params)
	if err != nil {
		t.Fatalf("vctx: %v", err)
	}

	// Walk every deep page (wcap=2, pageSize=2 -> pages 0..3 exercise multi-pass).
	for pIdx := uint32(0); pIdx < 4; pIdx++ {
		c := lup194UnwrapByTo(targetAddr.String(), pIdx, 2)
		got, rpcErr := callRPC(t, d, c.method, c.params)
		if rpcErr != nil {
			t.Fatalf("page %d: %v", pIdx, rpcErr)
		}
		legacy, err := c.legacy(vctx)
		if err != nil {
			t.Fatalf("page %d legacy: %v", pIdx, err)
		}
		want, _ := json.Marshal(legacy)
		if !bytes.Equal(got, want) {
			t.Fatalf("page %d diverges from legacy:\n got: %s\nwant: %s", pIdx, got, want)
		}
	}
}

// TestLUP65DeepPageFinalDecodeLoopStopsOnCancellation verifies that cancelling
// ctx during the first of multiple final-pass page decodes aborts before
// decoding the remaining page entries (covering the pre-decode listCtxErr check).
func TestLUP65DeepPageFinalDecodeLoopStopsOnCancellation(t *testing.T) {
	e := newLUP194Env(t)
	t.Cleanup(rpc.SetBridgeListWindowCapForTest(0))
	rpc.SetBridgeListWindowCapForTest(2)

	for _, tc := range []struct {
		name         string
		call         lup194Call
		pass1Decodes int64
	}{
		{"unsigned_wrap", lup194WrapUnsigned(5, 2), int64(len(e.fix.wraps))},
		{"unwrap_all", lup194UnwrapAll(7, 3), int64(len(e.fix.unwraps))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var decodes atomic.Int64
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			restore := rpc.SetBridgeListDecodeHook(func(byte, types.Hash) {
				// Cancel during the 1st final-pass page decode (right after pass 1).
				if decodes.Add(1) == tc.pass1Decodes+1 {
					cancel()
				}
			})
			defer restore()

			res, rpcErr := lup194Dispatch(t, e.d, ctx, tc.call.method, tc.call.params)
			if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != context.Canceled.Error() {
				t.Fatalf("%s: got (%s, %v), want %q", tc.name, res, rpcErr, context.Canceled)
			}
			// Must stop right after the 1st final-pass decode and NOT decode entry 2+.
			if got := decodes.Load(); got != tc.pass1Decodes+1 {
				t.Fatalf("%s: decoded %d entries after cancelling on final decode #1, want %d", tc.name, got, tc.pass1Decodes+1)
			}
		})
	}
}

type notifyFirstReadBody struct {
	io.ReadCloser
	started  chan struct{}
	notified atomic.Bool
}

func (b *notifyFirstReadBody) Read(p []byte) (int, error) {
	if b.notified.CompareAndSwap(false, true) {
		close(b.started)
	}
	return b.ReadCloser.Read(p)
}

// TestLUP65HTTPRequestDeadlineAnchoredAtHandlerEntry verifies over real TCP
// that RequestTimeout begins at serveHTTP entry (before reading r.Body): a
// client that stalls mid-body past RequestTimeout must not get a fresh budget
// once the body finishes arriving — zero handlers run for single calls,
// notifications (staying silent), and batches alike.
func TestLUP65HTTPRequestDeadlineAnchoredAtHandlerEntry(t *testing.T) {
	const timeout = 120 * time.Millisecond

	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	var called atomic.Int32
	disp.RegisterMethod("test.ok", func(_ context.Context, _ json.RawMessage) (any, error) {
		called.Add(1)
		return "ok", nil
	})

	cfg := rpc.DefaultConfig()
	cfg.RequestTimeout = timeout
	httpSrv := rpc.NewHTTPServer(cfg, disp)
	defer httpSrv.Stop()

	sendSlowBody := func(t *testing.T, body string) (int, []byte) {
		t.Helper()
		bodyReadStarted := make(chan struct{})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = &notifyFirstReadBody{
				ReadCloser: r.Body,
				started:    bodyReadStarted,
			}
			httpSrv.Handler().ServeHTTP(w, r)
		}))
		defer ts.Close()

		conn, err := net.DialTimeout("tcp", ts.Listener.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatalf("dial %s: %v", ts.Listener.Addr().String(), err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

		header := fmt.Sprintf("POST / HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", len(body))
		if _, err := conn.Write([]byte(header + body[:10])); err != nil {
			t.Fatalf("write headers + partial body: %v", err)
		}
		// Wait until serveHTTP has anchored reqDeadline at handler entry and
		// entered io.ReadAll(r.Body), then keep the remaining body pending
		// past RequestTimeout.
		select {
		case <-bodyReadStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for server to enter serveHTTP body read")
		}
		time.Sleep(timeout + 60*time.Millisecond)
		if _, err := conn.Write([]byte(body[10:])); err != nil {
			t.Fatalf("write remaining body: %v", err)
		}

		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		respBody, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read response body: %v", err)
		}
		return resp.StatusCode, respBody
	}

	t.Run("single_call", func(t *testing.T) {
		called.Store(0)
		status, respBody := sendSlowBody(t, `{"jsonrpc":"2.0","id":42,"method":"test.ok","params":[]}`)
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", status, respBody)
		}
		if got := called.Load(); got != 0 {
			t.Fatalf("single handler executed = %d after slow body exceeded RequestTimeout, want 0", got)
		}
		var env struct {
			ID    int           `json:"id"`
			Error *rpc.RPCError `json:"error"`
		}
		if err := json.Unmarshal(respBody, &env); err != nil {
			t.Fatalf("unmarshal %s: %v", respBody, err)
		}
		if env.ID != 42 || env.Error == nil || env.Error.Code != rpc.ErrCodeDefault || env.Error.Message != context.DeadlineExceeded.Error() {
			t.Fatalf("single resp = %+v, want id=42 -32000 %q", env, context.DeadlineExceeded.Error())
		}
	})

	t.Run("single_notification", func(t *testing.T) {
		called.Store(0)
		status, respBody := sendSlowBody(t, `{"jsonrpc":"2.0","method":"test.ok","params":[]}`)
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", status, respBody)
		}
		if got := called.Load(); got != 0 {
			t.Fatalf("notification handler executed = %d after slow body exceeded RequestTimeout, want 0", got)
		}
		if len(bytes.TrimSpace(respBody)) != 0 {
			t.Fatalf("expired notification returned body %q, want empty", respBody)
		}
	})

	t.Run("batch", func(t *testing.T) {
		called.Store(0)
		body := `[{"jsonrpc":"2.0","id":1,"method":"test.ok","params":[]},{"jsonrpc":"2.0","id":2,"method":"test.ok","params":[]},{"jsonrpc":"2.0","id":3,"method":"test.ok","params":[]}]`
		status, respBody := sendSlowBody(t, body)
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", status, respBody)
		}
		if got := called.Load(); got != 0 {
			t.Fatalf("handlers executed = %d after slow body exceeded RequestTimeout, want 0", got)
		}
		var batchResp []struct {
			ID    int           `json:"id"`
			Error *rpc.RPCError `json:"error"`
		}
		if err := json.Unmarshal(respBody, &batchResp); err != nil || len(batchResp) != 3 {
			t.Fatalf("respBody = %s (%v), want 3 deadline errors", respBody, err)
		}
		for i, item := range batchResp {
			if item.ID != i+1 || item.Error == nil || item.Error.Code != rpc.ErrCodeDefault || item.Error.Message != context.DeadlineExceeded.Error() {
				t.Fatalf("batchResp[%d] = %+v, want id=%d -32000 %q", i, item, i+1, context.DeadlineExceeded.Error())
			}
		}
	})
}
