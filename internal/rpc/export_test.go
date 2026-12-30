package rpc

import (
	"fmt"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
)

// SetDetailedMomentumScanHook installs a test-only callback invoked once per
// uncached momentum scan in ledger.getDetailedMomentumsByHeight and returns a
// restore function (P7-49).
func SetDetailedMomentumScanHook(fn func(height uint64, hash types.Hash)) func() {
	var prev *func(height uint64, hash types.Hash)
	if fn != nil {
		f := fn
		prev = detailedMomentumScanHook.Swap(&f)
	} else {
		prev = detailedMomentumScanHook.Swap(nil)
	}
	return func() {
		detailedMomentumScanHook.Store(prev)
	}
}

// WSOutboundQueueCap exposes the per-connection RPC response queue depth.
const WSOutboundQueueCap = wsOutboundQueueCap

// SetWSCallBackpressureTimeout overrides how long a WS call waits for
// admission and returns a restore function. Register the restore with
// t.Cleanup before starting a server so it runs after the server stops.
// Callers must not use t.Parallel.
func SetWSCallBackpressureTimeout(d time.Duration) func() {
	prev := wsCallBackpressureTimeout
	wsCallBackpressureTimeout = d
	return func() { wsCallBackpressureTimeout = prev }
}

// SetWSWriteTimeout overrides the per-frame WS write deadline and returns a
// restore function. Register the restore before starting a server so it runs
// after the server stops. Callers must not use t.Parallel.
func SetWSWriteTimeout(d time.Duration) func() {
	prev := wsWriteTimeout
	wsWriteTimeout = d
	return func() { wsWriteTimeout = prev }
}

// WSGlobalCallsInFlight reports how many server-wide WS call slots are held.
func WSGlobalCallsInFlight(s *WSServer) int { return len(s.callGate) }

// WSGlobalCallCap reports the effective MaxConcurrentWSRequests of s.
func WSGlobalCallCap(s *WSServer) int { return cap(s.callGate) }

// SetVmContextWrapper makes b wrap every contract VmContext that its handlers
// build through contractVmContext (LUP-191). It only changes b, so each test
// can count the storage reads of its own Backend. Set it before passing b to
// NewServer, which copies the Backend.
func SetVmContextWrapper(b *Backend, wrap func(abi_common.VmContext) abi_common.VmContext) {
	b.vmContextWrap = wrap
}

// SetBridgeListDecodeHook installs a test-only callback invoked once per wrap
// or unwrap request ABI decode performed by the embedded.bridge list scans
// (LUP-194), with the entry's storage prefix and id, and returns a restore
// function.
func SetBridgeListDecodeHook(fn func(prefix byte, id types.Hash)) func() {
	var prev *func(prefix byte, id types.Hash)
	if fn != nil {
		f := fn
		prev = bridgeListDecodeHook.Swap(&f)
	} else {
		prev = bridgeListDecodeHook.Swap(nil)
	}
	return func() {
		bridgeListDecodeHook.Store(prev)
	}
}

// SetBridgeListWindowCapForTest makes the sorted embedded.bridge list
// selections (LUP-194) keep at most n decoded entries at once while walking
// towards a deep page, instead of the production default, and returns a
// restore function. n <= 0 restores the default.
func SetBridgeListWindowCapForTest(n int) func() {
	prev := bridgeListWindowOverride.Swap(int64(n))
	return func() {
		bridgeListWindowOverride.Store(prev)
	}
}

// BridgeListWindowCap is the window cap the sorted embedded.bridge list
// selections currently use.
func BridgeListWindowCap() int { return int(bridgeListWindowCap()) }

// SetBridgeListSelectHook installs a test-only callback invoked once per
// sorted embedded.bridge list selection (LUP-194) with the number of storage
// passes it made and the most entries its heap retained at once, and returns
// a restore function.
func SetBridgeListSelectHook(fn func(passes, peak int)) func() {
	var prev *func(passes, peak int)
	if fn != nil {
		f := fn
		prev = bridgeListSelectHook.Swap(&f)
	} else {
		prev = bridgeListSelectHook.Swap(nil)
	}
	return func() {
		bridgeListSelectHook.Store(prev)
	}
}

// ErrorLogRecord is one error-level log record: its message and its key/value
// fields formatted as strings.
type ErrorLogRecord struct {
	Msg    string
	Fields map[string]string
}

// ErrorLogRecorder is a common.Logger for tests that keeps every error-level
// record and drops the other levels.
type ErrorLogRecorder struct {
	mu      sync.Mutex
	records []ErrorLogRecord
}

func (l *ErrorLogRecorder) Error(msg string, keyvals ...any) {
	rec := ErrorLogRecord{Msg: msg, Fields: make(map[string]string, len(keyvals)/2)}
	for i := 0; i+1 < len(keyvals); i += 2 {
		rec.Fields[fmt.Sprint(keyvals[i])] = fmt.Sprint(keyvals[i+1])
	}
	l.mu.Lock()
	l.records = append(l.records, rec)
	l.mu.Unlock()
}

func (l *ErrorLogRecorder) Crit(string, ...any)       {}
func (l *ErrorLogRecorder) Warn(string, ...any)       {}
func (l *ErrorLogRecorder) Info(string, ...any)       {}
func (l *ErrorLogRecorder) Debug(string, ...any)      {}
func (l *ErrorLogRecorder) With(...any) common.Logger { return l }

// Take returns the error records logged so far and forgets them.
func (l *ErrorLogRecorder) Take() []ErrorLogRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.records
	l.records = nil
	return out
}

// ComputeAllPillarsRankedNamesForTest calls computeAllPillarsRanked directly
// with the requested includePool mode and returns the ranked pillar names so
// tests can assert committed-only vs pool-aware ranking isolation directly (L3).
func ComputeAllPillarsRankedNamesForTest(b *Backend, ms *chain.MomentumStore, includePool bool) ([]string, error) {
	list, err := computeAllPillarsRanked(b, ms, includePool)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(list))
	for i, p := range list {
		names[i] = p.Name
	}
	return names, nil
}
