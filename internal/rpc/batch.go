package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// HandlerFunc handles one JSON-RPC 2.0 method call.
type HandlerFunc func(ctx context.Context, params json.RawMessage) (any, error)

// ConcurrencyGate is a lock-free atomic admission semaphore enforcing a strict
// upper bound on concurrent in-flight RPC calls (e.g. 256 concurrent HTTP
// requests, spec/08 §3.1, spec/09 §3.8).
type ConcurrencyGate struct {
	limit    int64
	inFlight atomic.Int64
}

// NewConcurrencyGate creates a ConcurrencyGate permitting at most limit
// simultaneous callers.
func NewConcurrencyGate(limit int) *ConcurrencyGate {
	if limit <= 0 {
		limit = DefaultMaxConcurrentHTTPRequests
	}
	return &ConcurrencyGate{limit: int64(limit)}
}

// Limit returns the maximum permitted concurrent holders.
func (g *ConcurrencyGate) Limit() int {
	return int(g.limit)
}

// InFlight returns the current number of active holders.
func (g *ConcurrencyGate) InFlight() int {
	return int(g.inFlight.Load())
}

// TryAcquire atomically reserves one slot if InFlight() < Limit().
func (g *ConcurrencyGate) TryAcquire() bool {
	for {
		cur := g.inFlight.Load()
		if cur >= g.limit {
			return false
		}
		if g.inFlight.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

// Release releases one previously acquired slot.
func (g *ConcurrencyGate) Release() {
	for {
		cur := g.inFlight.Load()
		if cur <= 0 {
			return
		}
		if g.inFlight.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}

// Dispatcher registers all enabled JSON-RPC 2.0 namespaces and methods and
// executes single and batch payloads with exact spec/08 §3.1 caps.
type Dispatcher struct {
	mu           sync.RWMutex
	handlers     map[string]HandlerFunc
	modules      map[string]string
	logger       common.Logger // optional; reports recovered handler panics
	maxBatch     int
	maxRespBytes int
}

// NewDispatcher creates a Dispatcher enforcing maxBatchCalls (default 1,000)
// and maxBatchRespBytes (default 25,000,000 B).
func NewDispatcher(maxBatchCalls, maxBatchRespBytes int) *Dispatcher {
	if maxBatchCalls <= 0 {
		maxBatchCalls = MaxBatchCalls
	}
	if maxBatchRespBytes <= 0 {
		maxBatchRespBytes = MaxBatchResponseBytes
	}
	return &Dispatcher{
		handlers:     make(map[string]HandlerFunc, 96),
		modules:      make(map[string]string, 16),
		maxBatch:     maxBatchCalls,
		maxRespBytes: maxBatchRespBytes,
	}
}

// SetLogger sets the logger that reports recovered handler panics. A nil
// logger, the default, reports nothing.
func (d *Dispatcher) SetLogger(logger common.Logger) {
	d.mu.Lock()
	d.logger = logger
	d.mu.Unlock()
}

func (d *Dispatcher) panicLogger() common.Logger {
	d.mu.RLock()
	logger := d.logger
	d.mu.RUnlock()
	return logger
}

// RegisterModule records a namespace in rpc.modules (version "1.0").
func (d *Dispatcher) RegisterModule(namespace string) {
	d.mu.Lock()
	d.modules[namespace] = "1.0"
	d.mu.Unlock()
}

// RegisterMethod registers a full method name (e.g. "ledger.getFrontierMomentum").
func (d *Dispatcher) RegisterMethod(method string, fn HandlerFunc) {
	d.mu.Lock()
	d.handlers[method] = fn
	d.mu.Unlock()
}

// Modules returns a fresh copy of the enabled module map for rpc.modules.
func (d *Dispatcher) Modules() map[string]string {
	d.mu.RLock()
	out := make(map[string]string, len(d.modules))
	for k, v := range d.modules {
		out[k] = v
	}
	d.mu.RUnlock()
	return out
}

// MethodNames returns all registered method names sorted lexicographically.
func (d *Dispatcher) MethodNames() []string {
	d.mu.RLock()
	out := make([]string, 0, len(d.handlers))
	for k := range d.handlers {
		out = append(out, k)
	}
	d.mu.RUnlock()
	slices.Sort(out)
	return out
}

func (d *Dispatcher) lookup(method string) (HandlerFunc, bool) {
	d.mu.RLock()
	fn, ok := d.handlers[method]
	d.mu.RUnlock()
	return fn, ok
}

// MarshalErrorResponse encodes a standalone JSON-RPC 2.0 error response.
func MarshalErrorResponse(id json.RawMessage, code int, msg string) []byte {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	b, _ := json.Marshal(RPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &RPCError{Code: code, Message: msg},
	})
	return b
}

// extractFirstJSONValue isolates and validates the first complete top-level
// JSON value in trimmed with O(1) Go stack depth, allowing trailing tokens
// after a valid JSON object or array (P7-18) while still enforcing RFC 8259
// syntax and jsonx.MaxDescendantDepth on that value.
func extractFirstJSONValue(trimmed []byte, maxDepth int) ([]byte, error) {
	if len(trimmed) == 0 {
		return nil, jsonx.ErrInvalidJSON
	}
	if trimmed[0] != '{' && trimmed[0] != '[' {
		var rawVal json.RawMessage
		if err := json.NewDecoder(bytes.NewReader(trimmed)).Decode(&rawVal); err != nil {
			return nil, err
		}
		return rawVal, nil
	}
	inString := false
	escaped := false
	depth := 0
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{', '[':
			depth++
			if depth > maxDepth {
				return nil, jsonx.ErrMaxDepthExceeded
			}
		case '}', ']':
			depth--
			if depth < 0 {
				return nil, jsonx.ErrInvalidJSON
			}
			if depth == 0 {
				firstVal := trimmed[:i+1]
				if err := jsonx.CheckDepth(firstVal, maxDepth); err != nil {
					return nil, err
				}
				return firstVal, nil
			}
		}
	}
	return nil, jsonx.ErrInvalidJSON
}

// callRunner produces the outcome of one well-formed call to the registered
// method named method. HandlePayload runs the handler; rejectPayload
// substitutes a fixed error without running anything.
type callRunner func(ctx context.Context, method string, fn HandlerFunc, params json.RawMessage) (any, error)

// errHandlerCrashed is the outcome of a call whose handler panicked. It is a
// plain error, so toRPCError reports it with the default code -32000, as
// upstream go-zenon does (rpc/server/service.go callback.call, json.go
// errorMessage).
var errHandlerCrashed = errors.New("method handler crashed")

// invokeHandler runs the handler of one call and recovers a panic in it for
// that call alone, as upstream go-zenon's callback.call does: the panic is
// logged with the method name and stack, and the call fails with
// errHandlerCrashed. Every other call of the same batch still runs and keeps
// its own reply, over HTTP and WS alike. If ctx is already done (e.g. an HTTP
// body arrived after RequestTimeout), the handler is not invoked (LUP-65).
func (d *Dispatcher) invokeHandler(ctx context.Context, method string, fn HandlerFunc, params json.RawMessage) (result any, err error) {
	if ctx != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
	}
	defer func() {
		if r := recover(); r != nil {
			logRecoveredPanic(d.panicLogger(), "RPC method crashed", r, "method", method)
			result, err = nil, errHandlerCrashed
		}
	}()
	return fn(ctx, params)
}

// maxPanicLogStackBytes and maxPanicLogValueBytes bound what one recovered
// panic adds to the log: its stack (64 KiB, as upstream) and its value.
const (
	maxPanicLogStackBytes = 64 << 10
	maxPanicLogValueBytes = 4 << 10
)

// logRecoveredPanic logs the recovered panic value r at error level with the
// stack of the calling goroutine. Call it from the deferred function that
// recovered r, so the panicking frames are still on the stack. A nil logger
// logs nothing, and a panic while logging is swallowed: reporting a crash
// must not cause another.
func logRecoveredPanic(logger common.Logger, msg string, r any, keyvals ...any) {
	if logger == nil {
		return
	}
	defer func() { _ = recover() }()
	stack := make([]byte, maxPanicLogStackBytes)
	stack = stack[:runtime.Stack(stack, false)]
	logger.Error(msg, append(keyvals,
		"panic", truncateForEcho(fmt.Sprint(r), maxPanicLogValueBytes),
		"stack", string(stack))...)
}

// HandlePayload parses and executes a single or batch JSON-RPC 2.0 payload.
// Returns (responseJSON, hasResponse). Notifications return (nil, false).
func (d *Dispatcher) HandlePayload(ctx context.Context, raw []byte) ([]byte, bool) {
	return d.handlePayload(ctx, raw, d.invokeHandler)
}

// rejectPayload returns the reply HandlePayload would give for raw if every
// call that would run a handler failed with code/msg instead, without running
// any handler. It applies the same envelope classification and batch limits:
// notifications and incoming response envelopes stay silent, an "id":null call
// is answered with id null, malformed requests and empty or over-limit batches
// get the usual -32600/-32601 errors, and a batch reply honours maxRespBytes
// (-32003 on the tail).
func (d *Dispatcher) rejectPayload(raw []byte, code int, msg string) ([]byte, bool) {
	rejection := &RPCError{Code: code, Message: msg}
	return d.handlePayload(context.Background(), raw, func(context.Context, string, HandlerFunc, json.RawMessage) (any, error) {
		return nil, rejection
	})
}

func (d *Dispatcher) handlePayload(ctx context.Context, raw []byte, run callRunner) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return MarshalErrorResponse(nil, ErrCodeParseError, "empty request body"), true
	}
	// Iterative nesting depth & RFC 8259 syntax validation (O(1) Go stack depth),
	// decoding the first complete JSON value even if trailing tokens follow (P7-18).
	firstVal, err := extractFirstJSONValue(trimmed, jsonx.MaxDescendantDepth)
	if err != nil {
		return MarshalErrorResponse(nil, ErrCodeParseError, fmt.Sprintf("parse error: %v", err)), true
	}

	switch firstVal[0] {
	case '{':
		resp, hasResp := d.executeOneRaw(ctx, firstVal, run)
		if !hasResp {
			return nil, false
		}
		out, err := json.Marshal(resp)
		if err != nil {
			return MarshalErrorResponse(resp.ID, ErrCodeInternalError, fmt.Sprintf("marshal response: %v", err)), true
		}
		return out, true

	case '[':
		return d.executeBatchRaw(ctx, firstVal, run)

	default:
		return MarshalErrorResponse(nil, ErrCodeInvalidRequest, "invalid request: expected JSON object or array"), true
	}
}

func (d *Dispatcher) executeOneRaw(ctx context.Context, raw json.RawMessage, run callRunner) (RPCResponse, bool) {
	var req struct {
		ID     json.RawMessage `json:"id,omitempty"`
		Method json.RawMessage `json:"method,omitempty"`
		Params json.RawMessage `json:"params,omitempty"`
		Result json.RawMessage `json:"result,omitempty"`
		Error  json.RawMessage `json:"error,omitempty"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return RPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &RPCError{Code: ErrCodeInvalidRequest, Message: fmt.Sprintf("invalid request: %s", sanitizeJSONErr(err))},
		}, true
	}
	// P7-39 & P7-44: ignore "jsonrpc" field value completely; treat as a silent
	// response (HTTP 200, empty body) iff ALL 3 hold:
	//   1. "method" is absent, "", or null,
	//   2. "id" key is present AND its value is NOT an object {...} or array [...],
	//   3. "result" key is present with ANY value (including null) OR "error" key
	//      is present and NOT null.
	methodTrimmed := bytes.TrimSpace(req.Method)
	var method string
	methodAbsentEmptyOrNull := false
	if len(methodTrimmed) == 0 || bytes.Equal(methodTrimmed, []byte("null")) {
		methodAbsentEmptyOrNull = true
	} else {
		if err := json.Unmarshal(methodTrimmed, &method); err != nil {
			respID := json.RawMessage("null")
			if isValidRPCID(req.ID) {
				respID = req.ID
			}
			return RPCResponse{
				JSONRPC: "2.0",
				ID:      respID,
				Error:   &RPCError{Code: ErrCodeInvalidRequest, Message: fmt.Sprintf("invalid request: %s", sanitizeJSONErr(err))},
			}, true
		}
		if method == "" {
			methodAbsentEmptyOrNull = true
		}
	}
	if methodAbsentEmptyOrNull {
		resultPresent := len(bytes.TrimSpace(req.Result)) > 0
		errTrimmed := bytes.TrimSpace(req.Error)
		errorPresentNonNull := len(errTrimmed) > 0 && !bytes.Equal(errTrimmed, []byte("null"))
		if isValidRPCID(req.ID) && (resultPresent || errorPresentNonNull) {
			return RPCResponse{}, false
		}
		respID := json.RawMessage("null")
		if isValidRPCID(req.ID) {
			respID = req.ID
		}
		return RPCResponse{
			JSONRPC: "2.0",
			ID:      respID,
			Error:   &RPCError{Code: ErrCodeInvalidRequest, Message: "missing method"},
		}, true
	}
	isNotification := len(bytes.TrimSpace(req.ID)) == 0
	if !isNotification && !isValidRPCID(req.ID) {
		return RPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &RPCError{Code: ErrCodeInvalidRequest, Message: "invalid request id"},
		}, true
	}

	fn, ok := d.lookup(method)
	if !ok {
		if isNotification {
			return RPCResponse{}, false
		}
		// LUP-199: bound the echoed client-supplied method name; every real
		// method name fits maxEchoBytes and is echoed unchanged.
		return RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: ErrCodeMethodNotFound, Message: fmt.Sprintf("the method %s does not exist/is not available", truncateForEcho(method, maxEchoBytes))},
		}, true
	}

	result, err := run(ctx, method, fn, req.Params)
	if isNotification {
		return RPCResponse{}, false
	}
	if err != nil {
		return RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   toRPCError(err),
		}, true
	}
	return RPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result:  result,
	}, true
}

// errNegativeElementLimit rejects a negative scanJSONArray limit, which would
// otherwise never match the element count and silently disable the bound.
var errNegativeElementLimit = errors.New("negative JSON array element limit")

// scanJSONArray returns the elements of the JSON array raw and stops at
// element limit+1, so an oversized array costs O(limit) allocations however
// many elements follow (LUP-197, #60). It reports over=true, with no elements,
// when raw holds more than limit elements. Otherwise elems holds every element
// in order, empty for "[]". Data after the closing ']' is an error, and so is
// a negative limit.
//
// Each element is a subslice of raw, never a copy, so an element's size costs
// scan time but no allocation, wherever it sits in the array. Elements carry
// no surrounding whitespace, exactly as json.Unmarshal into
// []json.RawMessage returns them. The scan uses the same jsonx grammar as
// extractFirstJSONValue, so it accepts exactly the arrays that check accepted.
//
// The scan never reads past element limit+1, so it cannot report a syntax
// error that comes later. A caller that wants a parse error (-32700) to take
// precedence over the count check (-32600) must validate raw first, as
// HandlePayload and marshalWSOverloadError do via extractFirstJSONValue.
func scanJSONArray(raw []byte, limit int) (elems []json.RawMessage, over bool, err error) {
	if limit < 0 {
		return nil, false, errNegativeElementLimit
	}
	c, err := jsonx.NewCursor(raw, jsonx.MaxDescendantDepth)
	if err != nil {
		return nil, false, err
	}
	if err := c.BeginArray(); err != nil {
		return nil, false, err
	}
	for {
		more, err := c.MoreArray()
		if err != nil {
			return nil, false, err
		}
		if !more {
			break
		}
		// Counted before the next element is scanned (as upstream go-zenon's
		// parseMessage does), so nothing past element limit is touched.
		if len(elems) == limit {
			return nil, true, nil
		}
		elem, err := c.ReadRawValue()
		if err != nil {
			return nil, false, err
		}
		elems = append(elems, trimRightJSONSpace(elem))
	}
	if err := c.Finish(); err != nil {
		return nil, false, err
	}
	return elems, false, nil
}

// trimRightJSONSpace drops the RFC 8259 whitespace jsonx.Cursor.ReadRawValue
// leaves after a value. No JSON value ends in whitespace, so this removes
// only the separator before the next ',' or ']'.
func trimRightJSONSpace(b []byte) []byte {
	for len(b) > 0 {
		switch b[len(b)-1] {
		case ' ', '\t', '\r', '\n':
			b = b[:len(b)-1]
		default:
			return b
		}
	}
	return b
}

// splitBatch applies the spec/08 §3.1 batch admission rule to raw, a batch
// extractFirstJSONValue has already isolated and validated. It returns the
// batch's elements, or, when the batch is rejected as a whole, the single
// null-id error response HandlePayload sends for it: -32600 for an empty
// batch or one with more than d.maxBatch elements. The WS overload reply uses
// it too, so a batch-size error never depends on whether a call slot was free.
func (d *Dispatcher) splitBatch(raw []byte) (items []json.RawMessage, errResp []byte) {
	items, over, err := scanJSONArray(raw, d.maxBatch)
	switch {
	case err != nil:
		// Unreachable after extractFirstJSONValue; kept as a defensive -32700.
		return nil, MarshalErrorResponse(nil, ErrCodeParseError, fmt.Sprintf("parse batch: %s", sanitizeJSONErr(err)))
	case over:
		return nil, MarshalErrorResponse(nil, ErrCodeInvalidRequest, fmt.Sprintf("batch exceeds maximum of %d calls", d.maxBatch))
	case len(items) == 0:
		return nil, MarshalErrorResponse(nil, ErrCodeInvalidRequest, "empty batch request")
	}
	return items, nil
}

// deadlineExceededRunner answers remaining calls in a batch with
// context.DeadlineExceeded without invoking their handlers once the batch's
// per-request deadline has expired (LUP-65).
func deadlineExceededRunner(context.Context, string, HandlerFunc, json.RawMessage) (any, error) {
	return nil, context.DeadlineExceeded
}

func (d *Dispatcher) executeBatchRaw(ctx context.Context, raw []byte, run callRunner) ([]byte, bool) {
	// Spec/08 §3.1: batch call count must be in [1..maxBatch] (-32600 otherwise).
	// raw has already passed extractFirstJSONValue, so a malformed batch was
	// answered with -32700 before this point and the bounded scan below cannot
	// reorder that precedence.
	rawItems, errResp := d.splitBatch(raw)
	if errResp != nil {
		return errResp, true
	}

	var buf bytes.Buffer
	buf.WriteByte('[')
	usedBytes := 2 // '[' + ']'
	emitted := 0
	truncated := false

	for _, item := range rawItems {
		if ctx != nil && ctx.Err() != nil {
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				break // client disconnected or server shutting down
			}
			// Per-request deadline expired while the client is still connected:
			// stop executing handlers, but answer every remaining call ID so
			// batch clients never hang waiting for missing IDs (LUP-65).
			run = deadlineExceededRunner
		}
		itemTrimmed := bytes.TrimSpace(item)
		if len(itemTrimmed) == 0 || itemTrimmed[0] != '{' {
			errBytes := MarshalErrorResponse(nil, ErrCodeInvalidRequest, "invalid batch element")
			comma := 0
			if emitted > 0 {
				comma = 1
			}
			if truncated || usedBytes+comma+len(errBytes) > d.maxRespBytes {
				truncated = true
				errBytes = MarshalErrorResponse(nil, ErrCodeResponseTooLarge, "response too large")
			}
			if emitted > 0 {
				buf.WriteByte(',')
			}
			buf.Write(errBytes)
			usedBytes += comma + len(errBytes)
			emitted++
			continue
		}

		// Extract ID cheaply so tail truncation preserves each item's ID even
		// without executing the handler.
		var idProbe struct {
			ID json.RawMessage `json:"id,omitempty"`
		}
		_ = json.Unmarshal(itemTrimmed, &idProbe)
		isNotif := len(bytes.TrimSpace(idProbe.ID)) == 0

		if truncated {
			if isNotif {
				continue
			}
			id := idProbe.ID
			if !isValidRPCID(id) {
				id = json.RawMessage("null")
			}
			errBytes := MarshalErrorResponse(id, ErrCodeResponseTooLarge, "response too large")
			if emitted > 0 {
				buf.WriteByte(',')
				usedBytes++
			}
			buf.Write(errBytes)
			usedBytes += len(errBytes)
			emitted++
			continue
		}

		resp, hasResp := d.executeOneRaw(ctx, itemTrimmed, run)
		if !hasResp {
			continue
		}
		respBytes, err := json.Marshal(resp)
		if err != nil {
			respBytes = MarshalErrorResponse(resp.ID, ErrCodeInternalError, fmt.Sprintf("marshal response: %v", err))
		}

		comma := 0
		if emitted > 0 {
			comma = 1
		}
		// Spec/08 §3.1 & spec/09 §3.8 (rpc_batch_response_cap_truncates_tail_with_32003):
		// once cumulative serialized size would exceed MaxBatchResponseBytes (25,000,000 B),
		// emit -32003 for this item AND truncate all remaining items in the batch with -32003!
		if usedBytes+comma+len(respBytes) > d.maxRespBytes {
			truncated = true
			respBytes = MarshalErrorResponse(resp.ID, ErrCodeResponseTooLarge, "response too large")
		}

		if emitted > 0 {
			buf.WriteByte(',')
		}
		buf.Write(respBytes)
		usedBytes += comma + len(respBytes)
		emitted++
	}

	if emitted == 0 {
		return nil, false
	}
	buf.WriteByte(']')
	return buf.Bytes(), true
}

func isValidRPCID(raw json.RawMessage) bool {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 {
		return false
	}
	switch b[0] {
	case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return true
	case 'n':
		return string(b) == "null"
	case 't':
		return string(b) == "true"
	case 'f':
		return string(b) == "false"
	default:
		return false
	}
}

// ParseEnabledNamespaces resolves Config.Endpoints into a set of enabled
// namespaces. When endpoints is empty, all 15 standard Zenon namespaces are enabled.
func ParseEnabledNamespaces(endpoints []string) map[string]bool {
	all := AllNamespaces()
	if len(endpoints) == 0 {
		out := make(map[string]bool, len(all))
		for _, ns := range all {
			out[ns] = true
		}
		return out
	}
	out := make(map[string]bool, len(endpoints)+1)
	out["rpc"] = true // rpc.modules is always available
	for _, ep := range endpoints {
		ns := strings.TrimSpace(ep)
		if ns != "" {
			out[ns] = true
		}
	}
	return out
}
