package bridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-194 (#57): raw, cancellable bridge request scans.

// pollCtx reports no error for its first allow Err() polls and
// context.Canceled from then on.
type pollCtx struct {
	context.Context
	allow, polls int
}

func (c *pollCtx) Err() error {
	c.polls++
	if c.polls > c.allow {
		return context.Canceled
	}
	return nil
}

func seedLUP194Wraps(t *testing.T, ctx *testVmCtx, n int) []*WrapTokenRequest {
	t.Helper()
	var reqs []*WrapTokenRequest
	for i := 0; i < n; i++ {
		req := &WrapTokenRequest{
			Id:                     types.NewHash([]byte("lup194-scan-wrap"), []byte{byte(i)}),
			NetworkClass:           2,
			ChainId:                uint32(1 + i%2),
			ToAddress:              fmt.Sprintf("0x%040x", i),
			TokenStandard:          types.ZnnTokenStandard,
			TokenAddress:           "0x" + fmt.Sprintf("%040d", 7),
			Amount:                 common.FromUint64(uint64(100 + i)),
			Fee:                    common.FromUint64(uint64(i)),
			CreationMomentumHeight: uint64(10 + (i*3)%5),
		}
		if i%3 == 0 {
			req.Signature = fmt.Sprintf("sig-%d", i)
		}
		if err := SaveWrapTokenRequest(ctx, req); err != nil {
			t.Fatalf("SaveWrapTokenRequest %d: %v", i, err)
		}
		reqs = append(reqs, req)
	}
	return reqs
}

func TestLUP194ScanWrapTokenRequestsMatchesListOrderAndSkipsShortKeys(t *testing.T) {
	ctx := newTestVmCtx(100, 1_700_000_000, nil)
	seeded := seedLUP194Wraps(t, ctx, 17)
	// Too short to hold an id: skipped, never handed to visit.
	if err := ctx.SetStorage([]byte{PrefixWrapRequest, '9'}, []byte{0xde, 0xad}); err != nil {
		t.Fatalf("SetStorage: %v", err)
	}

	listed, err := ListWrapTokenRequests(ctx)
	if err != nil {
		t.Fatalf("ListWrapTokenRequests: %v", err)
	}
	if len(listed) != len(seeded) {
		t.Fatalf("listed %d requests, want %d", len(listed), len(seeded))
	}
	// Canonical order is ascending storage key ([0x01] || dec(MaxInt64-h) || id).
	wantKeys := make([][]byte, 0, len(seeded))
	for _, r := range seeded {
		wantKeys = append(wantKeys, WrapRequestKey(r.CreationMomentumHeight, r.Id))
	}
	slices.SortFunc(wantKeys, bytes.Compare)
	for i, r := range listed {
		if !bytes.Equal(WrapRequestKey(r.CreationMomentumHeight, r.Id), wantKeys[i]) {
			t.Fatalf("listed[%d] = %s out of key order", i, r.Id)
		}
	}

	var scanned []*WrapTokenRequest
	err = ScanWrapTokenRequests(context.Background(), ctx, func(id types.Hash, value []byte) error {
		req, err := DecodeWrapTokenRequest(id, value)
		if err != nil {
			return err
		}
		scanned = append(scanned, req)
		return nil
	})
	if err != nil {
		t.Fatalf("ScanWrapTokenRequests: %v", err)
	}
	if !reflect.DeepEqual(scanned, listed) {
		t.Fatalf("scan+decode diverges from ListWrapTokenRequests:\n got %+v\nwant %+v", scanned, listed)
	}
	for _, r := range listed {
		byID, err := GetWrapTokenRequestById(ctx, r.Id)
		if err != nil || !reflect.DeepEqual(byID, r) {
			t.Fatalf("GetWrapTokenRequestById(%s) = %+v, %v; want %+v", r.Id, byID, err, r)
		}
	}
}

func TestLUP194ScanWrapTokenRequestsCancellationAndVisitErrors(t *testing.T) {
	ctx := newTestVmCtx(100, 1_700_000_000, nil)
	seedLUP194Wraps(t, ctx, 9)
	count := func(cctx context.Context) (int, error) {
		visits := 0
		err := ScanWrapTokenRequests(cctx, ctx, func(types.Hash, []byte) error {
			visits++
			return nil
		})
		return visits, err
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if n, err := count(cancelled); !errors.Is(err, context.Canceled) || n != 0 {
		t.Fatalf("cancelled ctx: visits=%d err=%v, want 0, context.Canceled", n, err)
	}
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	if n, err := count(expired); !errors.Is(err, context.DeadlineExceeded) || n != 0 {
		t.Fatalf("expired ctx: visits=%d err=%v, want 0, context.DeadlineExceeded", n, err)
	}
	// One poll before the iterator is opened, then one before every entry.
	for allow := 0; allow <= 10; allow++ {
		pc := &pollCtx{Context: context.Background(), allow: allow}
		n, err := count(pc)
		if allow < 10 {
			want := max(allow-1, 0)
			if !errors.Is(err, context.Canceled) || n != want || pc.polls != allow+1 {
				t.Fatalf("allow=%d: visits=%d polls=%d err=%v; want visits=%d polls=%d context.Canceled", allow, n, pc.polls, err, want, allow+1)
			}
		} else if err != nil || n != 9 || pc.polls != 10 {
			t.Fatalf("allow=%d: visits=%d polls=%d err=%v, want all 9 visited after 10 polls", allow, n, pc.polls, err)
		}
	}
	var nilCtx context.Context // documented: a nil ctx never cancels
	if n, err := count(nilCtx); err != nil || n != 9 {
		t.Fatalf("nil ctx: visits=%d err=%v", n, err)
	}

	stop := errors.New("stop")
	visits := 0
	err := ScanWrapTokenRequests(context.Background(), ctx, func(types.Hash, []byte) error {
		visits++
		if visits == 3 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || visits != 3 {
		t.Fatalf("visit error: visits=%d err=%v, want 3, stop", visits, err)
	}
}

// ListWrapTokenRequests still fails the whole listing on an undecodable
// value, as before LUP-194.
func TestLUP194ListWrapTokenRequestsFailsOnUndecodableValue(t *testing.T) {
	ctx := newTestVmCtx(100, 1_700_000_000, nil)
	seedLUP194Wraps(t, ctx, 4)
	if err := ctx.SetStorage(WrapRequestKey(12, makeHash(77)), []byte{1, 2, 3}); err != nil {
		t.Fatalf("SetStorage: %v", err)
	}
	if reqs, err := ListWrapTokenRequests(ctx); err == nil {
		t.Fatalf("ListWrapTokenRequests = %d requests, want a decode error", len(reqs))
	}
}

func TestLUP194ScanUnwrapTokenRequestsOrderSkipsAndCancellation(t *testing.T) {
	ctx := newTestVmCtx(100, 1_700_000_000, nil)
	type key struct {
		tx  types.Hash
		log uint32
	}
	var want []key
	for i := 0; i < 12; i++ {
		req := &UnwrapTokenRequest{
			TransactionHash:            types.NewHash([]byte("lup194-scan-unwrap"), []byte{byte(i / 3)}),
			LogIndex:                   uint32(300 - 100*(i%3)),
			RegistrationMomentumHeight: uint64(50 + i%4),
			NetworkClass:               2,
			ChainId:                    1,
			ToAddress:                  makeAddr(uint64(i)),
			TokenAddress:               "0x" + fmt.Sprintf("%040d", 9),
			TokenStandard:              types.ZnnTokenStandard,
			Amount:                     common.FromUint64(uint64(1000 + i)),
			Signature:                  fmt.Sprintf("u-%d", i),
			Redeemed:                   uint8(i % 2),
		}
		if err := SaveUnwrapTokenRequest(ctx, req); err != nil {
			t.Fatalf("SaveUnwrapTokenRequest %d: %v", i, err)
		}
		want = append(want, key{req.TransactionHash, req.LogIndex})
	}
	// Too-short key: skipped.
	if err := ctx.SetStorage([]byte{PrefixUnwrapRequest, 1, 2, 3}, []byte{9}); err != nil {
		t.Fatalf("SetStorage short: %v", err)
	}
	// Overlong key: visited, hash and log index read from the first 37 bytes.
	longTx := types.NewHash([]byte("lup194-scan-unwrap-long"))
	lk := UnwrapRequestKey(longTx, 5)
	if err := ctx.SetStorage(append(lk[:], 0xee), []byte{7, 7}); err != nil {
		t.Fatalf("SetStorage long: %v", err)
	}
	want = append(want, key{longTx, 5})
	slices.SortFunc(want, func(a, b key) int {
		if c := bytes.Compare(a.tx[:], b.tx[:]); c != 0 {
			return c
		}
		return int(a.log) - int(b.log)
	})

	var got []key
	err := ScanUnwrapTokenRequests(context.Background(), ctx, func(tx types.Hash, log uint32, value []byte) error {
		got = append(got, key{tx, log})
		if tx == longTx {
			return nil
		}
		dec, err := DecodeUnwrapTokenRequest(tx, log, value)
		if err != nil {
			return err
		}
		byKey, err := GetUnwrapTokenRequest(ctx, tx, log)
		if err != nil || !reflect.DeepEqual(dec, byKey) {
			return fmt.Errorf("decode %s/%d = %+v, GetUnwrapTokenRequest = %+v (%v)", tx, log, dec, byKey, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ScanUnwrapTokenRequests: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("scan order:\n got %v\nwant %v", got, want)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	visits := 0
	err = ScanUnwrapTokenRequests(cancelled, ctx, func(types.Hash, uint32, []byte) error { visits++; return nil })
	if !errors.Is(err, context.Canceled) || visits != 0 {
		t.Fatalf("cancelled ctx: visits=%d err=%v", visits, err)
	}
	pc := &pollCtx{Context: context.Background(), allow: 4}
	visits = 0
	err = ScanUnwrapTokenRequests(pc, ctx, func(types.Hash, uint32, []byte) error { visits++; return nil })
	if !errors.Is(err, context.Canceled) || pc.polls != 5 {
		t.Fatalf("mid-scan cancel: visits=%d polls=%d err=%v, want stop at poll 5", visits, pc.polls, err)
	}
	if visits > 4 {
		t.Fatalf("mid-scan cancel: %d visits after 4 allowed polls", visits)
	}
	stop := errors.New("stop")
	visits = 0
	err = ScanUnwrapTokenRequests(context.Background(), ctx, func(types.Hash, uint32, []byte) error {
		visits++
		if visits == 2 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || visits != 2 {
		t.Fatalf("visit error: visits=%d err=%v", visits, err)
	}
}

// An already-cancelled or expired context fails both scans even when the
// prefix holds no entry, so no per-entry poll ever runs.
func TestLUP194ScansCancelledOnEmptyPrefix(t *testing.T) {
	ctx := newTestVmCtx(100, 1_700_000_000, nil)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	for _, tc := range []struct {
		cctx context.Context
		want error
	}{
		{context.Background(), nil},
		{cancelled, context.Canceled},
		{expired, context.DeadlineExceeded},
	} {
		visits := 0
		err := ScanWrapTokenRequests(tc.cctx, ctx, func(types.Hash, []byte) error { visits++; return nil })
		if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) || visits != 0 {
			t.Fatalf("wrap scan over empty prefix: visits=%d err=%v, want %v", visits, err, tc.want)
		}
		err = ScanUnwrapTokenRequests(tc.cctx, ctx, func(types.Hash, uint32, []byte) error { visits++; return nil })
		if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) || visits != 0 {
			t.Fatalf("unwrap scan over empty prefix: visits=%d err=%v, want %v", visits, err, tc.want)
		}
	}
}

// An empty [0x01] value fails the wrap scan before visit sees it, with the
// error decoding it returns (what ListWrapTokenRequests returns for it),
// even for a visitor that would not decode it; entries before it in key
// order are still visited.
func TestLUP194ScanWrapTokenRequestsFailsOnEmptyValue(t *testing.T) {
	ctx := newTestVmCtx(100, 1_700_000_000, nil)
	seeded := seedLUP194Wraps(t, ctx, 6) // heights 10..14
	emptyID := makeHash(78)
	if err := ctx.SetStorage(WrapRequestKey(12, emptyID), []byte{}); err != nil {
		t.Fatalf("SetStorage: %v", err)
	}
	_, wantErr := DecodeWrapTokenRequest(emptyID, nil)
	if wantErr == nil {
		t.Fatal("decoding an empty value unexpectedly succeeds")
	}
	newer := 0 // entries before the empty one in key order (newest first)
	for _, r := range seeded {
		if bytes.Compare(WrapRequestKey(r.CreationMomentumHeight, r.Id), WrapRequestKey(12, emptyID)) < 0 {
			newer++
		}
	}
	if newer == 0 || newer == len(seeded) {
		t.Fatalf("empty entry at position %d of %d; want it in the middle", newer, len(seeded)+1)
	}

	var visited []types.Hash
	err := ScanWrapTokenRequests(context.Background(), ctx, func(id types.Hash, value []byte) error {
		if len(value) == 0 {
			t.Fatalf("visit saw the empty value of %s", id)
		}
		visited = append(visited, id)
		return nil
	})
	if err == nil || err.Error() != wantErr.Error() || len(visited) != newer {
		t.Fatalf("scan: visited %d, err=%v; want %d visited then %q", len(visited), err, newer, wantErr)
	}
	if _, err := ListWrapTokenRequests(ctx); err == nil || err.Error() != wantErr.Error() {
		t.Fatalf("ListWrapTokenRequests err=%v, want %q", err, wantErr)
	}
}
