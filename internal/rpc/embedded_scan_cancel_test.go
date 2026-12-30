package rpc_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
)

// #54 also names two sibling scans: embedded.pillar.getPillarsHistoryByEpoch
// and the four embedded.*.getFrontierRewardByPage endpoints. They still scan
// every matching record (their paging is out of scope here), but a canceled
// or timed-out request must fail before acquiring the view and stop between
// records.

func callMethodCtx(t *testing.T, d *rpc.Dispatcher, ctx context.Context, method string, params ...any) (json.RawMessage, *rpc.RPCError) {
	t.Helper()
	req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := d.HandlePayload(ctx, req)
	if !ok {
		t.Fatalf("%s: no response", method)
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *rpc.RPCError   `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	return env.Result, env.Error
}

// scanCancelCase drives one scanning endpoint through a live call, calls
// canceled or expired before they start, and a call canceled mid-scan.
type scanCancelCase struct {
	method    string
	params    []any // a request that scans `records` records
	emptyPage []any // a request whose page is empty (pageSize 0)
	records   int
}

func runScanCancelCase(t *testing.T, d *rpc.Dispatcher, probe *storageProbe, tc scanCancelCase) {
	t.Helper()

	// A live call opens one iterator and steps through every record: First,
	// then Next after each record.
	raw, rpcErr := callMethodCtx(t, d, context.Background(), tc.method, tc.params...)
	if rpcErr != nil {
		t.Fatalf("live: %v", rpcErr)
	}
	var page struct {
		Count int64 `json:"count"`
	}
	if err := json.Unmarshal(raw, &page); err != nil || page.Count != int64(tc.records) {
		t.Fatalf("live = %s, want count %d", raw, tc.records)
	}
	if s := probe.take(); s.views != 1 || s.iters != 1 || s.steps != tc.records+1 {
		t.Fatalf("live: views %d, iterators %d, steps %d; want 1, 1, %d", s.views, s.iters, s.steps, tc.records+1)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	for _, pre := range []struct {
		label  string
		ctx    context.Context
		params []any
		want   error
	}{
		{"canceled", canceled, tc.params, context.Canceled},
		{"canceled, empty page", canceled, tc.emptyPage, context.Canceled},
		{"deadline passed", expired, tc.params, context.DeadlineExceeded},
	} {
		raw, rpcErr := callMethodCtx(t, d, pre.ctx, tc.method, pre.params...)
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != pre.want.Error() {
			t.Fatalf("%s = (%s, %v), want -32000 %q", pre.label, raw, rpcErr, pre.want)
		}
		if s := probe.take(); s.views != 0 || s.iters != 0 || s.steps != 0 || len(s.reads) != 0 {
			t.Fatalf("%s touched storage: %+v", pre.label, s)
		}
	}

	// Cancel during the third positioning call: the loop sees it before
	// handling the third record and stops.
	ctx, cancelMid := context.WithCancel(context.Background())
	defer cancelMid()
	probe.setOnStep(func(n int) {
		if n == 3 {
			cancelMid()
		}
	})
	defer probe.setOnStep(nil)
	raw, rpcErr = callMethodCtx(t, d, ctx, tc.method, tc.params...)
	if rpcErr == nil || rpcErr.Message != context.Canceled.Error() {
		t.Fatalf("mid-scan = (%s, %v), want %q", raw, rpcErr, context.Canceled)
	}
	if s := probe.take(); s.views != 1 || s.iters != 1 || s.steps != 3 {
		t.Fatalf("mid-scan: views %d, iterators %d, steps %d; want 1, 1, 3 of %d", s.views, s.iters, s.steps, tc.records+1)
	}
}

func TestPillarsHistoryByEpochCancellation(t *testing.T) {
	const records = 50
	f := &pehFixture{}
	for i := 0; i < records; i++ {
		f.add(7, fmt.Sprintf("P%02d", i), pehRec(uint64(i)))
	}
	f.add(8, "Other", pehRec(8)) // another epoch: outside the scan
	env := newRPCTestEnv(t, nil, f.patch(t))
	defer env.close()
	probe := newStorageProbe(t, &env.backend, true)
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	runScanCancelCase(t, d, probe, scanCancelCase{
		method:    "embedded.pillar.getPillarsHistoryByEpoch",
		params:    []any{7, 0, 10},
		emptyPage: []any{7, 0, 0},
		records:   records,
	})
}

func TestFrontierRewardByPageCancellation(t *testing.T) {
	const records = 30
	holder := makeKey(0x54).addr
	other := makeKey(0x55).addr
	contracts := []struct {
		ns   string
		addr types.Address
	}{
		{"pillar", types.PillarContract},
		{"sentinel", types.SentinelContract},
		{"stake", types.StakeContract},
		{"liquidity", types.LiquidityContract},
	}
	p := storage.NewPatch()
	put := func(contract, addr types.Address, epoch uint64) {
		raw, err := abi_common.CommonABI().PackVariable("rewardDepositHistory", common.FromUint64(epoch+1), common.FromUint64(epoch+2))
		if err != nil {
			t.Fatalf("pack rewardDepositHistory: %v", err)
		}
		k := abi_common.RewardDepositHistoryKey(addr, epoch)
		p.Put(contractStorageKey(contract, k[:]), raw)
	}
	leRaw, err := abi_common.CommonABI().PackVariable("lastEpochUpdate", int64(records-1))
	if err != nil {
		t.Fatalf("pack lastEpochUpdate: %v", err)
	}
	leKey := abi_common.LastEpochUpdateKey()
	for _, c := range contracts {
		p.Put(contractStorageKey(c.addr, leKey[:]), leRaw)
		for e := uint64(0); e < records; e++ {
			put(c.addr, holder, e)
		}
		put(c.addr, other, 0) // another address: outside the point lookups
	}
	env := newRPCTestEnv(t, nil, p)
	defer env.close()
	// #92: getFrontierRewardByPage uses exact-key point lookups (no iterator).
	probe := newStorageProbe(t, &env.backend, false)
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()

	for _, c := range contracts {
		t.Run(c.ns, func(t *testing.T) {
			method := "embedded." + c.ns + ".getFrontierRewardByPage"
			params := []any{holder.String(), 0, 10}
			emptyPage := []any{holder.String(), 0, 0}

			// Live call: 1 view, 0 iterators, 11 reads (lastEpochUpdate + 10 epochs).
			raw, rpcErr := callMethodCtx(t, d, context.Background(), method, params...)
			if rpcErr != nil {
				t.Fatalf("live: %v", rpcErr)
			}
			var page struct {
				Count int64 `json:"count"`
			}
			if err := json.Unmarshal(raw, &page); err != nil || page.Count != records {
				t.Fatalf("live = %s, want count %d", raw, records)
			}
			if s := probe.take(); s.views != 1 || s.iters != 0 || len(s.reads) != 1+10 {
				t.Fatalf("live: views %d, iterators %d, reads %d; want 1, 0, 11", s.views, s.iters, len(s.reads))
			}

			// Pre-canceled / expired: 0 views, 0 reads.
			canceled, cancel := context.WithCancel(context.Background())
			cancel()
			expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancelExpired()
			for _, pre := range []struct {
				label  string
				ctx    context.Context
				params []any
				want   error
			}{
				{"canceled", canceled, params, context.Canceled},
				{"canceled, empty page", canceled, emptyPage, context.Canceled},
				{"deadline passed", expired, params, context.DeadlineExceeded},
			} {
				raw, rpcErr := callMethodCtx(t, d, pre.ctx, method, pre.params...)
				if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != pre.want.Error() {
					t.Fatalf("%s = (%s, %v), want -32000 %q", pre.label, raw, rpcErr, pre.want)
				}
				if s := probe.take(); s.views != 0 || s.iters != 0 || s.steps != 0 || len(s.reads) != 0 {
					t.Fatalf("%s touched storage: %+v", pre.label, s)
				}
			}

			// Mid-page cancellation during the 4th read (marker + 3 epochs).
			ctx, cancelMid := context.WithCancel(context.Background())
			defer cancelMid()
			probe.setOnRead(func(n int) {
				if n == 4 {
					cancelMid()
				}
			})
			defer probe.setOnRead(nil)
			raw, rpcErr = callMethodCtx(t, d, ctx, method, params...)
			if rpcErr == nil || rpcErr.Message != context.Canceled.Error() {
				t.Fatalf("mid-page = (%s, %v), want %q", raw, rpcErr, context.Canceled)
			}
			if s := probe.take(); s.views != 1 || s.iters != 0 || len(s.reads) != 4 {
				t.Fatalf("mid-page: views %d, iterators %d, reads %d; want 1, 0, 4", s.views, s.iters, len(s.reads))
			}
		})
	}
}
