package rpc

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"sync/atomic"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// Bounded, cancellable embedded.bridge list scans (LUP-194).
//
// Every scan here streams the bridge storage prefix, polls the request
// context before opening it, before each entry and again once a pass over
// it has finished, and retains a number of decoded entries that does not
// depend on the page index, instead of materializing the whole history
// before paginating. The lists whose response order is storage order keep
// only the page. The lists sorted by a decoded field select their page with
// selectSortedPage, which keeps at most max(bridgeListWindowCap(), pageSize)
// entries at once. Counts, page contents and page order are identical to
// building the full sorted list and applying paginateSlice to it.

// defaultBridgeListWindowCap is how many decoded entries selectSortedPage
// keeps at once while walking towards a deep page (and so the largest page
// end it selects in a single pass). It is at least MaxPageSize.
const defaultBridgeListWindowCap = 4096

// bridgeListWindowOverride, when positive, replaces
// defaultBridgeListWindowCap. Test-only.
var bridgeListWindowOverride atomic.Int64

func bridgeListWindowCap() uint64 {
	if v := bridgeListWindowOverride.Load(); v > 0 {
		return uint64(v)
	}
	return defaultBridgeListWindowCap
}

// bridgeListSelectHook is an optional test-only callback invoked once per
// selectSortedPage call, when it returns, with the number of storage passes
// it made and the most entries its heap retained at once.
var bridgeListSelectHook atomic.Pointer[func(passes, peak int)]

// errBridgeListScanUnstable fails a multi-pass selection whose passes did
// not see the same entries. The scans re-walk one pinned MVCC snapshot, so
// it is unreachable short of a storage bug; it exists so such a bug cannot
// turn into an endless loop.
var errBridgeListScanUnstable = errors.New("bridge list scan: storage changed between passes")

// listCtxErr is ctx.Err(), or nil for a nil ctx.
func listCtxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// bridgeListDecodeHook is an optional test-only callback invoked once per
// wrap or unwrap request ABI decode performed by the embedded.bridge list
// scans, with the storage prefix of the entry (bridge.PrefixWrapRequest or
// bridge.PrefixUnwrapRequest) and its id (wrap request id, or unwrap source
// transaction hash).
var bridgeListDecodeHook atomic.Pointer[func(prefix byte, id types.Hash)]

func decodeWrapForList(id types.Hash, value []byte) (*bridge.WrapTokenRequest, error) {
	if hook := bridgeListDecodeHook.Load(); hook != nil {
		(*hook)(bridge.PrefixWrapRequest, id)
	}
	return bridge.DecodeWrapTokenRequest(id, value)
}

func decodeUnwrapForList(txHash types.Hash, logIndex uint32, value []byte) (*bridge.UnwrapTokenRequest, error) {
	if hook := bridgeListDecodeHook.Load(); hook != nil {
		(*hook)(bridge.PrefixUnwrapRequest, txHash)
	}
	return bridge.DecodeUnwrapTokenRequest(txHash, logIndex, value)
}

// pageWindow is the [start, end) range of list positions paginateSlice
// returns for page pageIndex of size pageSize, computed before the list
// length is known. Positions at or past the end of the list never occur, so
// the clamping paginateSlice applies is implied, and a pageSize of 0 yields
// an empty window. The uint64 product of two uint32 values cannot wrap.
type pageWindow struct{ start, end uint64 }

func newPageWindow(pageIndex, pageSize uint32) pageWindow {
	start := uint64(pageIndex) * uint64(pageSize)
	return pageWindow{start: start, end: start + uint64(pageSize)}
}

func (w pageWindow) contains(position int) bool {
	p := uint64(position)
	return p >= w.start && p < w.end
}

func (w pageWindow) empty() bool { return w.end <= w.start }

// containsBytes returns a raw-value prefilter passing only the packed values
// that contain needle. The bridge ABI decoder copies string fields
// (string(output[begin:begin+length])) and address fields
// (output[index+12:index+32]) verbatim out of one contiguous region of the
// packed value, so a value that does not contain needle can never decode to
// a request whose such field equals needle: skipping it undecoded cannot
// change which requests match. needle must be non-empty.
func containsBytes(needle []byte) func([]byte) bool {
	return func(value []byte) bool {
		return bytes.Contains(value, needle)
	}
}

// boundedHeap keeps the limit smallest items offered to it under cmp, in a
// max-heap (items[0] is the largest kept item). cmp must be a strict total
// order over the offered items (no two compare equal), so the kept set does
// not depend on the order the items are offered in.
type boundedHeap[T any] struct {
	cmp   func(a, b T) int
	limit uint64
	items []T
}

// reset empties the heap, dropping its references to the kept items, and
// sets how many items it keeps from now on.
func (h *boundedHeap[T]) reset(limit uint64) {
	clear(h.items)
	h.items = h.items[:0]
	h.limit = limit
}

func (h *boundedHeap[T]) offer(x T) {
	if uint64(len(h.items)) < h.limit {
		h.items = append(h.items, x)
		h.siftUp(len(h.items) - 1)
		return
	}
	if len(h.items) > 0 && h.cmp(x, h.items[0]) < 0 {
		h.items[0] = x
		h.siftDown(0)
	}
}

func (h *boundedHeap[T]) siftUp(i int) {
	for i > 0 {
		parent := (i - 1) / 2
		if h.cmp(h.items[i], h.items[parent]) <= 0 {
			return
		}
		h.items[i], h.items[parent] = h.items[parent], h.items[i]
		i = parent
	}
}

func (h *boundedHeap[T]) siftDown(i int) {
	n := len(h.items)
	for {
		largest := i
		if l := 2*i + 1; l < n && h.cmp(h.items[l], h.items[largest]) > 0 {
			largest = l
		}
		if r := 2*i + 2; r < n && h.cmp(h.items[r], h.items[largest]) > 0 {
			largest = r
		}
		if largest == i {
			return
		}
		h.items[i], h.items[largest] = h.items[largest], h.items[i]
		i = largest
	}
}

// sorted sorts the kept items in cmp order, in place, and returns them. The
// heap must be reset before it is offered anything else.
func (h *boundedHeap[T]) sorted() []T {
	slices.SortFunc(h.items, h.cmp)
	return h.items
}

// sortedScanPass describes the current pass of selectSortedPageKeyed.
//
// On pass 1 (counting=true) the scan counts every matching item and validates
// candidates; on passes 2+ (counting=false) skip reports whether a sort key is
// behind floor or >= the full heap's ceiling, letting callers avoid redundant
// full ABI decoding. wantPayload is true only when items kept by this pass
// will be returned as the requested page (pass 1 when window.end <= limit, or
// the final page pass).
type sortedScanPass[K any] struct {
	counting    bool
	wantPayload bool
	skip        func(K) bool
}

type keyedItem[K, V any] struct {
	key K
	val V
}

// selectSortedPage returns the items on window of the stream scan yields,
// in cmp order, plus the stream length: exactly what sorting the whole
// stream and applying paginateSlice to it returns. scan must yield the same
// items on every call (each call re-walks one pinned storage snapshot), and
// cmp must be a strict total order over them.
//
// The heap never holds more than max(bridgeListWindowCap(), page size)
// items, whatever window.start is; across passes it also carries one
// boundary item.
//
//   - The first pass counts the stream. When the page ends within the first
//     bridgeListWindowCap() positions it keeps the window.end smallest items,
//     whose tail is the page: one pass.
//   - A page at or past the end of the stream is [] as soon as the first
//     pass has counted it, with no further pass.
//   - A deeper page is reached by walking the sorted stream in windows of at
//     most bridgeListWindowCap() positions: each pass keeps the smallest
//     items strictly greater (under cmp) than the last item of the previous
//     window. cmp being a strict total order, the windows partition the
//     sorted stream with no item skipped or repeated. Once the windows cover
//     every position before the page, a last pass keeps the page itself. A
//     deep page costs ceil(window.start/bridgeListWindowCap())+1 passes; the
//     request context bounds them.
//
// ctx is polled after every pass as well as during it, so a request
// cancelled while the last entry is being decoded fails before anything is
// sorted or returned.
func selectSortedPage[T any](
	ctx context.Context,
	window pageWindow,
	cmp func(a, b T) int,
	scan func(yield func(T)) error,
) ([]T, int, error) {
	items, total, err := selectSortedPageKeyed[T, struct{}](ctx, window, cmp, func(_ sortedScanPass[T], yield func(T, struct{})) error {
		return scan(func(x T) {
			yield(x, struct{}{})
		})
	})
	if err != nil {
		return nil, 0, err
	}
	out := make([]T, len(items))
	for i, it := range items {
		out[i] = it.key
	}
	return out, total, nil
}

func selectSortedPageKeyed[K, V any](
	ctx context.Context,
	window pageWindow,
	cmpKey func(a, b K) int,
	scan func(pass sortedScanPass[K], yield func(K, V)) error,
) ([]keyedItem[K, V], int, error) {
	limit := bridgeListWindowCap()
	passes, peak := 0, 0
	if hook := bridgeListSelectHook.Load(); hook != nil {
		defer func() { (*hook)(passes, peak) }()
	}

	h := &boundedHeap[keyedItem[K, V]]{
		cmp: func(a, b keyedItem[K, V]) int { return cmpKey(a.key, b.key) },
	}
	var floor K // last key of the previous window, once hasFloor
	hasFloor := false
	total := 0
	runPass := func(counting, wantPayload bool) error {
		passes++
		skip := func(k K) bool {
			if hasFloor && cmpKey(k, floor) <= 0 {
				return true
			}
			if !counting && uint64(len(h.items)) >= h.limit {
				if h.limit == 0 || cmpKey(k, h.items[0].key) >= 0 {
					return true
				}
			}
			return false
		}
		err := scan(sortedScanPass[K]{
			counting:    counting,
			wantPayload: wantPayload,
			skip:        skip,
		}, func(k K, v V) {
			if counting {
				total++
			}
			if hasFloor && cmpKey(k, floor) <= 0 {
				return
			}
			h.offer(keyedItem[K, V]{key: k, val: v})
			peak = max(peak, len(h.items))
		})
		if err != nil {
			return err
		}
		return listCtxErr(ctx)
	}

	wantFirstPayload := false
	switch {
	case window.empty():
		h.reset(0)
	case window.end <= limit:
		h.reset(window.end)
		wantFirstPayload = true
	default:
		h.reset(min(window.start, limit))
	}
	if err := runPass(true, wantFirstPayload); err != nil {
		return nil, 0, err
	}
	if window.empty() || window.start >= uint64(total) {
		return []keyedItem[K, V]{}, total, nil
	}
	if window.end <= limit {
		// h holds the min(window.end, total) smallest items.
		return slices.Clone(h.sorted()[window.start:]), total, nil
	}

	// Deep page: window.start < total and window.end > limit.
	covered := uint64(0) // sorted positions [0, covered) are behind floor
	for {
		kept := h.sorted()
		if len(kept) > 0 {
			covered += uint64(len(kept))
			floor, hasFloor = kept[len(kept)-1].key, true
		}
		if covered >= window.start {
			break
		}
		if len(kept) == 0 {
			return nil, 0, errBridgeListScanUnstable
		}
		h.reset(min(window.start-covered, limit))
		if err := runPass(false, false); err != nil {
			return nil, 0, err
		}
	}
	h.reset(min(window.end, uint64(total)) - window.start)
	if err := runPass(false, true); err != nil {
		return nil, 0, err
	}
	return h.sorted(), total, nil
}

// scanWrapRequestPage walks the wrap requests in storage key order — the
// order bridge.ListWrapTokenRequests returns, newest creation height first —
// and returns the ones on page pageIndex of size pageSize among those match
// accepts, plus how many match accepts.
//
// A nil match accepts every request: then only the requests on the page are
// ABI-decoded and the rest are counted by key. Otherwise every request is
// decoded to test it, except that entries a non-nil candidate rejects are
// skipped undecoded; candidate must pass every value whose request match
// accepts. A request that is decoded and fails to decode fails the scan, as
// it fails bridge.ListWrapTokenRequests, and so does any empty value, decoded
// or not (bridge.ScanWrapTokenRequests rejects it). At most one page of
// requests is retained.
func scanWrapRequestPage(
	ctx context.Context,
	b *Backend,
	ms *chain.MomentumStore,
	vctx abi_common.VmContext,
	candidate func([]byte) bool,
	match func(*bridge.WrapTokenRequest) bool,
	pageIndex, pageSize uint32,
) ([]rpcWrapTokenRequest, int, error) {
	window := newPageWindow(pageIndex, pageSize)
	var rawPage []*bridge.WrapTokenRequest
	count := 0
	err := bridge.ScanWrapTokenRequests(ctx, vctx, func(id types.Hash, value []byte) error {
		if candidate != nil && !candidate(value) {
			return nil
		}
		onPage := window.contains(count)
		if match == nil && !onPage {
			count++
			return nil
		}
		req, err := decodeWrapForList(id, value)
		if err != nil {
			return err
		}
		if match != nil && !match(req) {
			return nil
		}
		if onPage {
			rawPage = append(rawPage, req)
		}
		count++
		return nil
	})
	if err == nil {
		err = listCtxErr(ctx)
	}
	if err != nil {
		return nil, 0, err
	}
	page, err := enrichWrapRequests(b, ms, vctx, rawPage)
	if err != nil {
		return nil, 0, err
	}
	return page, count, nil
}

const (
	abiWordSize            = 32
	wrapRequestHeadBytes   = 9 * abiWordSize  // 9 fixed head words in bridge wrapRequest ABI
	unwrapRequestHeadBytes = 10 * abiWordSize // 10 fixed head words in bridge unwrapRequest ABI
)

// readABIWordOffsetOrLen decodes a 32-byte ABI offset/length word matching
// internal/codec/abi.readOffsetOrLen (high 24 bytes zero, uint64 <= MaxInt).
func readABIWordOffsetOrLen(word []byte) (int, bool) {
	if len(word) < abiWordSize {
		return 0, false
	}
	for i := 0; i < 24; i++ {
		if word[i] != 0 {
			return 0, false
		}
	}
	u := binary.BigEndian.Uint64(word[24:32])
	if u > uint64(math.MaxInt) {
		return 0, false
	}
	return int(u), true
}

// extractWrapUnsignedHeader reads creationMomentumHeight (word 8) and whether
// signature (word 7 dynamic string) is empty directly from packed wrapRequest
// ABI bytes, matching internal/codec/abi.UnpackVariable without reflection or
// allocations. Returns ok=false on malformed data so callers fall back to full
// ABI decoding.
func extractWrapUnsignedHeader(value []byte) (creationHeight uint64, sigEmpty bool, ok bool) {
	if len(value) < wrapRequestHeadBytes {
		return 0, false, false
	}
	sigOff, validOff := readABIWordOffsetOrLen(value[7*abiWordSize : 8*abiWordSize])
	if !validOff || sigOff > len(value)-abiWordSize {
		return 0, false, false
	}
	sigLen, validLen := readABIWordOffsetOrLen(value[sigOff : sigOff+abiWordSize])
	if !validLen || sigLen > len(value)-(sigOff+abiWordSize) {
		return 0, false, false
	}
	creationHeight = binary.BigEndian.Uint64(value[8*abiWordSize+24 : 9*abiWordSize])
	return creationHeight, sigLen == 0, true
}

// extractUnwrapHeight reads registrationMomentumHeight (word 0, uint64) directly
// from packed unwrapRequest ABI bytes.
func extractUnwrapHeight(value []byte) (uint64, bool) {
	if len(value) < unwrapRequestHeadBytes {
		return 0, false
	}
	return binary.BigEndian.Uint64(value[24:32]), true
}

// extractUnwrapFilterFields reads networkClass (word 1), chainId (word 2),
// toAddress (word 3), and tokenAddress bytes (word 4 dynamic string) directly
// from packed unwrapRequest ABI bytes, matching internal/codec/abi.UnpackVariable.
func extractUnwrapFilterFields(value []byte) (netClass, chainID uint32, toAddr types.Address, tokBytes []byte, ok bool) {
	if len(value) < unwrapRequestHeadBytes {
		return 0, 0, types.Address{}, nil, false
	}
	netClass = binary.BigEndian.Uint32(value[1*abiWordSize+28 : 2*abiWordSize])
	chainID = binary.BigEndian.Uint32(value[2*abiWordSize+28 : 3*abiWordSize])
	copy(toAddr[:], value[3*abiWordSize+12:4*abiWordSize])
	tokOff, validOff := readABIWordOffsetOrLen(value[4*abiWordSize : 5*abiWordSize])
	if !validOff || tokOff > len(value)-abiWordSize {
		return 0, 0, types.Address{}, nil, false
	}
	tokLen, validLen := readABIWordOffsetOrLen(value[tokOff : tokOff+abiWordSize])
	if !validLen || tokLen > len(value)-(tokOff+abiWordSize) {
		return 0, 0, types.Address{}, nil, false
	}
	begin := tokOff + abiWordSize
	return netClass, chainID, toAddr, value[begin : begin+tokLen], true
}

// unsignedWrapSortKey is the strict total-order sort key for unsigned wrap
// requests (ascending CreationMomentumHeight, descending id, descending seq).
type unsignedWrapSortKey struct {
	creationMomentumHeight uint64
	id                     types.Hash
	seq                    int
}

type unsignedWrapPayload struct {
	req *bridge.WrapTokenRequest // populated on single-pass queries
	raw []byte                   // cloned packed bytes on deep final page pass
}

// compareUnsignedWrapSortKeys is the embedded.bridge.getAllUnsignedWrapTokenRequests
// response order (go-zenon selectUnsignedWrapRequests backwards over storage keys):
// ascending CreationMomentumHeight, then descending id (since storage keys are
// [0x01]||(MaxInt64-h)||id ascending and go-zenon walks them backwards!).
func compareUnsignedWrapSortKeys(a, b unsignedWrapSortKey) int {
	if c := cmp.Compare(a.creationMomentumHeight, b.creationMomentumHeight); c != 0 {
		return c
	}
	if c := bytes.Compare(b.id[:], a.id[:]); c != 0 {
		return c
	}
	return cmp.Compare(b.seq, a.seq)
}

// scanUnsignedWrapRequestPage returns page pageIndex of size pageSize of the
// wrap requests with an empty signature, oldest first, plus their count.
//
// Pass 1 decodes every entry to validate storage and count matches. On deep
// pages (passes 2+), sort keys and the empty-signature filter are extracted
// directly from the fixed ABI header words so skip passes perform zero ABI
// decodes and the final pass decodes only the returned page entries (LUP-65).
func scanUnsignedWrapRequestPage(ctx context.Context, b *Backend, ms *chain.MomentumStore, vctx abi_common.VmContext, pageIndex, pageSize uint32) ([]rpcWrapTokenRequest, int, error) {
	scan := func(pass sortedScanPass[unsignedWrapSortKey], yield func(unsignedWrapSortKey, unsignedWrapPayload)) error {
		seq := 0
		return bridge.ScanWrapTokenRequests(ctx, vctx, func(id types.Hash, value []byte) error {
			pos := seq
			seq++
			if !pass.counting {
				if h, sigEmpty, ok := extractWrapUnsignedHeader(value); ok {
					if !sigEmpty {
						return nil
					}
					k := unsignedWrapSortKey{creationMomentumHeight: h, id: id, seq: pos}
					if pass.skip(k) {
						return nil
					}
					var payload unsignedWrapPayload
					if pass.wantPayload {
						payload.raw = bytes.Clone(value)
					}
					yield(k, payload)
					return nil
				}
			}
			req, err := decodeWrapForList(id, value)
			if err != nil {
				return err
			}
			if req.Signature == "" {
				k := unsignedWrapSortKey{creationMomentumHeight: req.CreationMomentumHeight, id: id, seq: pos}
				var payload unsignedWrapPayload
				if pass.wantPayload {
					payload.req = req
				}
				yield(k, payload)
			}
			return nil
		})
	}
	entries, count, err := selectSortedPageKeyed(ctx, newPageWindow(pageIndex, pageSize), compareUnsignedWrapSortKeys, scan)
	if err != nil {
		return nil, 0, err
	}
	rawPage := make([]*bridge.WrapTokenRequest, len(entries))
	for i, e := range entries {
		if e.val.req != nil {
			rawPage[i] = e.val.req
			continue
		}
		if err := listCtxErr(ctx); err != nil {
			return nil, 0, err
		}
		req, err := decodeWrapForList(e.key.id, e.val.raw)
		if err != nil {
			return nil, 0, err
		}
		rawPage[i] = req
	}
	if err := listCtxErr(ctx); err != nil {
		return nil, 0, err
	}
	page, err := enrichWrapRequests(b, ms, vctx, rawPage)
	if err != nil {
		return nil, 0, err
	}
	return page, count, nil
}

type unwrapPairCacheKey struct {
	networkClass uint32
	chainID      uint32
	tokenAddress string
}

// unwrapSortKey is the strict total-order sort key for unwrap requests
// (descending RegistrationMomentumHeight, ascending txHash, ascending logIndex,
// ascending seq).
type unwrapSortKey struct {
	registrationMomentumHeight uint64
	txHash                     types.Hash
	logIndex                   uint32
	seq                        int
}

type unwrapPayload struct {
	req  *bridge.UnwrapTokenRequest // populated on single-pass queries
	raw  []byte                     // cloned packed bytes on deep final page pass
	pair *bridge.TokenPair
}

// compareUnwrapSortKeys is the embedded.bridge.getAllUnwrapTokenRequests*
// response order: descending RegistrationMomentumHeight, then ascending
// transaction hash, then ascending log index.
func compareUnwrapSortKeys(a, b unwrapSortKey) int {
	if c := cmp.Compare(b.registrationMomentumHeight, a.registrationMomentumHeight); c != 0 {
		return c
	}
	if c := bytes.Compare(a.txHash[:], b.txHash[:]); c != 0 {
		return c
	}
	if c := cmp.Compare(a.logIndex, b.logIndex); c != 0 {
		return c
	}
	return cmp.Compare(a.seq, b.seq)
}

// scanUnwrapRequestPage returns page pageIndex of size pageSize of the unwrap
// requests matchToAddr accepts whose network and token pair still exist (#95),
// newest registration first, plus how many active matching requests exist.
// Corrupt entries propagate an error (matching go-zenon).
//
// Pass 1 decodes every candidate entry to validate storage, count matches, and
// warm the active-pair cache. On deep pages (passes 2+), sort keys and filter
// fields are read directly from fixed ABI header words so entries <= floor (or
// >= heap ceiling) are discarded before decoding and the final pass decodes
// only the returned page entries (LUP-65).
func scanUnwrapRequestPage(
	ctx context.Context,
	b *Backend,
	ms *chain.MomentumStore,
	vctx abi_common.VmContext,
	candidate func([]byte) bool,
	matchToAddr func(types.Address) bool,
	pageIndex, pageSize uint32,
) ([]rpcUnwrapTokenRequest, int, error) {
	pairs := make(map[unwrapPairCacheKey]*bridge.TokenPair)
	seenPairs := make(map[unwrapPairCacheKey]bool)
	lookupPair := func(netClass, chainID uint32, tokenAddr string) (*bridge.TokenPair, error) {
		pk := unwrapPairCacheKey{
			networkClass: netClass,
			chainID:      chainID,
			tokenAddress: tokenAddr,
		}
		if seenPairs[pk] {
			return pairs[pk], nil
		}
		p, pErr := checkActiveBridgePair(vctx, netClass, chainID, tokenAddr)
		if errors.Is(pErr, vmerr.ErrUnknownNetwork) || errors.Is(pErr, vmerr.ErrTokenNotFound) {
			p, pErr = nil, nil
		}
		if pErr != nil {
			return nil, pErr
		}
		seenPairs[pk] = true
		pairs[pk] = p
		return p, nil
	}

	scan := func(pass sortedScanPass[unwrapSortKey], yield func(unwrapSortKey, unwrapPayload)) error {
		seq := 0
		return bridge.ScanUnwrapTokenRequests(ctx, vctx, func(txHash types.Hash, logIndex uint32, value []byte) error {
			pos := seq
			seq++
			if candidate != nil && !candidate(value) {
				return nil
			}
			if !pass.counting {
				if regH, okH := extractUnwrapHeight(value); okH {
					k := unwrapSortKey{
						registrationMomentumHeight: regH,
						txHash:                     txHash,
						logIndex:                   logIndex,
						seq:                        pos,
					}
					if pass.skip(k) {
						return nil
					}
					if netClass, chainID, toAddr, tokBytes, okF := extractUnwrapFilterFields(value); okF {
						if matchToAddr != nil && !matchToAddr(toAddr) {
							return nil
						}
						pair, err := lookupPair(netClass, chainID, string(tokBytes))
						if err != nil {
							return err
						}
						if pair == nil {
							return nil
						}
						var payload unwrapPayload
						if pass.wantPayload {
							payload.raw = bytes.Clone(value)
							payload.pair = pair
						}
						yield(k, payload)
						return nil
					}
				}
			}
			req, err := decodeUnwrapForList(txHash, logIndex, value)
			if err != nil {
				return err
			}
			if matchToAddr != nil && !matchToAddr(req.ToAddress) {
				return nil
			}
			pair, err := lookupPair(req.NetworkClass, req.ChainId, req.TokenAddress)
			if err != nil {
				return err
			}
			if pair == nil {
				return nil
			}
			k := unwrapSortKey{
				registrationMomentumHeight: req.RegistrationMomentumHeight,
				txHash:                     txHash,
				logIndex:                   logIndex,
				seq:                        pos,
			}
			var payload unwrapPayload
			if pass.wantPayload {
				payload.req = req
				payload.pair = pair
			}
			yield(k, payload)
			return nil
		})
	}
	entries, count, err := selectSortedPageKeyed(ctx, newPageWindow(pageIndex, pageSize), compareUnwrapSortKeys, scan)
	if err != nil {
		return nil, 0, err
	}
	if len(entries) == 0 {
		return []rpcUnwrapTokenRequest{}, count, nil
	}
	decodedPage := make([]*bridge.UnwrapTokenRequest, len(entries))
	for i, e := range entries {
		if e.val.req != nil {
			decodedPage[i] = e.val.req
			continue
		}
		if err := listCtxErr(ctx); err != nil {
			return nil, 0, err
		}
		req, err := decodeUnwrapForList(e.key.txHash, e.key.logIndex, e.val.raw)
		if err != nil {
			return nil, 0, err
		}
		decodedPage[i] = req
	}
	if err := listCtxErr(ctx); err != nil {
		return nil, 0, err
	}
	var frontierH uint64
	if f := vctx.FrontierMomentum(); f != nil {
		frontierH = f.Height
	}
	tokCtx, err := resolveBridgeTokenContext(b, ms, vctx)
	if err != nil {
		return nil, 0, err
	}
	tokCache := make(map[types.ZenonTokenStandard]*RPCToken, 4)
	tokSeen := make(map[types.ZenonTokenStandard]bool, 4)
	page := make([]rpcUnwrapTokenRequest, 0, len(entries))
	for i, e := range entries {
		req := decodedPage[i]
		tok, err := lookupBridgeTokenCached(tokCtx, tokCache, tokSeen, req.TokenStandard)
		if err != nil {
			return nil, 0, err
		}
		rem := countdownFrom(req.RegistrationMomentumHeight, e.val.pair.RedeemDelay, frontierH)
		page = append(page, toRPCUnwrapRequest(req, tok, rem))
	}
	return page, count, nil
}
