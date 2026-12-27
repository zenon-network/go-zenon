// Package rpc implements Zenon's pure-stdlib HTTP and RFC 6455 WebSocket
// JSON-RPC 2.0 server and all 15 namespaces / 78+ methods specified in
// spec/08 §3.1–§3.2, spec/02 §6–§7, spec/09 §3.8, and OWNERSHIP.tsv.
package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
)

// Server defaults, timeouts, and security/DoS caps (spec/08 §3.1, spec/02 §7, OWNERSHIP.tsv).
const (
	DefaultHTTPHost = "127.0.0.1"
	DefaultHTTPPort = 35997
	DefaultWSHost   = "127.0.0.1"
	DefaultWSPort   = 35998

	HTTPReadTimeout       = 30 * time.Second
	HTTPWriteTimeout      = 30 * time.Second
	HTTPIdleTimeout       = 120 * time.Second
	DefaultRequestTimeout = 25 * time.Second
	ShutdownTimeout       = 5 * time.Second

	MaxHTTPBodySize                  = 5 * 1024 * 1024  // 5 MiB -> HTTP 413
	DefaultMaxConcurrentHTTPRequests = 256              // -> HTTP 503 + -32005
	DefaultMaxConcurrentWSRequests   = 256              // in-flight WS calls across all conns -> -32005 (LUP-205)
	DefaultMaxHTTPConnections        = 1024             // TCP conn cap
	DefaultMaxWSConnections          = 1024             // TCP conn cap
	MaxBatchCalls                    = 1000             // 1..1,000 -> -32600
	MaxBatchResponseBytes            = 25_000_000       // 25 MB -> tail -32003
	MaxDetailedMomentumResponseBytes = 10_000_000       // 10 MB cap + more:true
	MaxWSFrameSize                   = 15 * 1024 * 1024 // 15 MiB
	WSPingInterval                   = 60 * time.Second
	WSFrameReadTimeout               = 30 * time.Second
	MaxWSCallsPerConn                = 64
	DefaultMaxSubsPerConn            = 64
	DefaultMaxSubsGlobal             = 4096

	// ledger.publishRawTransaction momentum-reorg admission bounds (LUP-196):
	// one end-to-end parking budget per publish, well below HTTPWriteTimeout
	// so clients reliably receive the retryable -32000 verdict, and a cap on
	// concurrently parked publishes so a reorg stall cannot exhaust the HTTP
	// request semaphore or per-connection WS call slots.
	DefaultPublishReorgWaitBudget = 5 * time.Second
	DefaultMaxParkedPublishes     = 64

	// Pagination & parameter caps (spec/08 §3.2).
	MaxPageSize           = 1024
	MaxUnreceivedPageSize = 50
	MaxUnreceivedOffset   = 10_000
	MaxPillarNameLen      = 40
	MaxPillarVoteHashes   = 1024
)

// JSON-RPC 2.0 and Zenon server error codes.
const (
	ErrCodeParseError       = common.ErrCodeParseError       // -32700
	ErrCodeInvalidRequest   = common.ErrCodeInvalidRequest   // -32600
	ErrCodeMethodNotFound   = common.ErrCodeMethodNotFound   // -32601
	ErrCodeInvalidParams    = common.ErrCodeInvalidParams    // -32602
	ErrCodeInternalError    = -32603                         // -32603
	ErrCodeDefault          = common.ErrCodeDefault          // -32000
	ErrCodeResponseTooLarge = common.ErrCodeResponseTooLarge // -32003
	ErrCodeLimitExceeded    = common.ErrCodeLimitExceeded    // -32005
)

// RPCError is the JSON-RPC 2.0 wire error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Error implements error.
func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("rpc error (%d): %s", e.Code, e.Message)
}

// RPCRequest is a parsed JSON-RPC 2.0 request envelope.
type RPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// RPCResponse is a JSON-RPC 2.0 response envelope.
type RPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// MarshalJSON ensures Result is emitted as JSON null when Error == nil && Result == nil
// (e.g. ledger.publishRawTransaction -> {"jsonrpc":"2.0","id":1,"result":null}).
func (r RPCResponse) MarshalJSON() ([]byte, error) {
	id := r.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	if r.Error != nil {
		type errEnv struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Error   *RPCError       `json:"error"`
		}
		return json.Marshal(errEnv{
			JSONRPC: "2.0",
			ID:      id,
			Error:   r.Error,
		})
	}
	type okEnv struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result"`
	}
	return json.Marshal(okEnv{
		JSONRPC: "2.0",
		ID:      id,
		Result:  r.Result,
	})
}

// toRPCError converts any Go error into a JSON-RPC 2.0 *RPCError preserving
// common.CodedError / *RPCError codes and defaulting others to -32000.
func toRPCError(err error) *RPCError {
	if err == nil {
		return nil
	}
	var re *RPCError
	if errors.As(err, &re) {
		code := re.Code
		if code == 0 {
			code = ErrCodeDefault
		}
		return &RPCError{Code: code, Message: re.Message}
	}
	var ce common.CodedError
	if errors.As(err, &ce) {
		return &RPCError{Code: ce.Code(), Message: ce.Error()}
	}
	return &RPCError{Code: ErrCodeDefault, Message: err.Error()}
}

// PeerNetworkInfo describes one connected P2P peer for stats.networkInfo.
type PeerNetworkInfo struct {
	PublicKey string `json:"publicKey"`
	IP        string `json:"ip"`
	Name      string `json:"name"`
}

// NetworkInfoResponse matches stats.networkInfo (spec/08 §3.2).
type NetworkInfoResponse struct {
	NumPeers int               `json:"numPeers"`
	Peers    []PeerNetworkInfo `json:"peers"`
	Self     PeerNetworkInfo   `json:"self"`
}

// NetworkProvider supplies live P2P peer info to stats.networkInfo.
type NetworkProvider interface {
	NetworkInfo() NetworkInfoResponse
}

// SyncProvider supplies live sync status to stats.syncInfo.
type SyncProvider interface {
	SyncInfo() protocol.SyncInfo
}

// ProcessInfo identifies the running node binary for stats.processInfo.
type ProcessInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// Backend aggregates the read-only chain, mempool, consensus, supervisor,
// network, and tx-submission dependencies consumed by all 15 RPC namespaces.
type Backend struct {
	MomentumPool *chain.MomentumPool
	AccountPool  *chain.AccountPool
	ChainCache   *cache.ChainCache
	Consensus    engine.EpochStatsProvider
	Supervisor   *supervisor.Supervisor
	Params       *common.ProtocolParams
	Network      NetworkProvider
	Sync         SyncProvider
	SubmitTx     func(ctx context.Context, blk *nom.AccountBlock) error
	Process      ProcessInfo
	Clock        common.Clock

	// vmContextWrap, when non-nil, wraps every contract VmContext built by
	// contractVmContext. It is a per-Backend test seam, set only from
	// export_test.go to count storage reads and forbid iterator scans; it is
	// always nil in production.
	vmContextWrap func(abi_common.VmContext) abi_common.VmContext
}

// contractVmContext builds the read-only VmContext of contract over ms (plus
// any uncommitted AccountPool frontier state on b.AccountPool), wrapped by
// b.vmContextWrap when a test has installed one.
func (b *Backend) contractVmContext(ms *chain.MomentumStore, contract types.Address) (abi_common.VmContext, error) {
	var ap *chain.AccountPool
	if b != nil {
		ap = b.AccountPool
	}
	vctx, err := newRPCVmContextWithPool(ms, ap, contract, b.params(), b.Consensus)
	if err != nil {
		return nil, err
	}
	if b != nil && b.vmContextWrap != nil {
		return b.vmContextWrap(vctx), nil
	}
	return vctx, nil
}

// committedContractVmContext builds the read-only VmContext of contract over
// ms's committed state only (excluding uncommitted AccountPool blocks), wrapped
// by b.vmContextWrap when a test has installed one.
func (b *Backend) committedContractVmContext(ms *chain.MomentumStore, contract types.Address) (abi_common.VmContext, error) {
	vctx, err := newRPCVmContext(ms, contract, b.params(), b.Consensus)
	if err != nil {
		return nil, err
	}
	if b != nil && b.vmContextWrap != nil {
		return b.vmContextWrap(vctx), nil
	}
	return vctx, nil
}

func (b *Backend) params() *common.ProtocolParams {
	if b != nil && b.Params != nil {
		return b.Params
	}
	if b != nil && b.Supervisor != nil && b.Supervisor.Params() != nil {
		return b.Supervisor.Params()
	}
	return common.AlphanetParams()
}

func (b *Backend) clock() common.Clock {
	if b != nil && b.Clock != nil {
		return b.Clock
	}
	return common.RealClock{}
}

// Config configures the HTTP and WebSocket JSON-RPC 2.0 servers (spec/08 §3.1, §4.1).
//
// MaxWSConnectionsPerIP bounds the TCP connections one peer IP may hold open
// on the WebSocket port (IPv4-mapped IPv6 counts as IPv4). Every admitted
// connection counts from Accept until it closes, whether it is still sending
// its upgrade request or is an established WebSocket (#70, LUP-209).
//
// The admission decision is made when the connection is accepted, before
// any of its request is read. A connection over the limit is never handed to
// the HTTP server; its 429 reply is best effort. A bounded responder writes
// the 429, reads and discards whatever request bytes the client already sent
// (at most 64 KiB, for at most 1s, so that closing does not reset the reply
// away), and closes the connection. Responders count against
// MaxWSConnections, never take its last free slots, and are limited to 64 in
// total and one per IP; when none is available the connection is closed at
// once without a reply.
//
// Zero, the default (as upstream), disables the limit, since a node behind a
// reverse proxy sees every client at the proxy's address.
type Config struct {
	EnableHTTP               bool
	EnableWS                 bool
	HTTPHost                 string
	HTTPPort                 int
	WSHost                   string
	WSPort                   int
	Endpoints                []string // optional namespace allowlist; empty enables all 15
	HTTPVirtualHosts         []string
	HTTPCors                 []string
	WSOrigins                []string
	MaxSubscriptionsPerConn  int
	MaxSubscriptions         int
	MaxWSConnectionsPerIP    int
	MaxConcurrentHTTPRequest int
	MaxConcurrentWSRequests  int
	MaxHTTPConnections       int
	MaxWSConnections         int
	MaxBatchCalls            int
	MaxBatchResponseBytes    int
	WSPingInterval           time.Duration
	WSFrameReadTimeout       time.Duration
	// RequestTimeout bounds the execution of a single HTTP or WebSocket
	// JSON-RPC payload (single call or batch) via context deadline
	// (<= 0: DefaultRequestTimeout). On HTTP the budget starts at handler entry
	// (including reading r.Body); on WebSocket it starts when the call runs.
	RequestTimeout time.Duration
	// Logger, when set, reports RPC panics the servers recover from.
	Logger common.Logger
	// PublishReorgWaitBudget is the single end-to-end budget one
	// ledger.publishRawTransaction may spend parked on momentum reorg windows
	// (<= 0: DefaultPublishReorgWaitBudget).
	PublishReorgWaitBudget time.Duration
	// MaxParkedPublishes caps publishRawTransaction calls parked on a reorg
	// window at once; further publishes fail fast with a retryable -32000
	// (<= 0: DefaultMaxParkedPublishes).
	MaxParkedPublishes int
}

// DefaultConfig returns a Config populated with spec/08 §3.1 / §4.1 defaults.
func DefaultConfig() Config {
	return Config{
		EnableHTTP:               true,
		EnableWS:                 true,
		HTTPHost:                 DefaultHTTPHost,
		HTTPPort:                 DefaultHTTPPort,
		WSHost:                   DefaultWSHost,
		WSPort:                   DefaultWSPort,
		HTTPVirtualHosts:         []string{"localhost"},
		MaxSubscriptionsPerConn:  DefaultMaxSubsPerConn,
		MaxSubscriptions:         DefaultMaxSubsGlobal,
		MaxWSConnectionsPerIP:    0,
		MaxConcurrentHTTPRequest: DefaultMaxConcurrentHTTPRequests,
		MaxConcurrentWSRequests:  DefaultMaxConcurrentWSRequests,
		MaxHTTPConnections:       DefaultMaxHTTPConnections,
		MaxWSConnections:         DefaultMaxWSConnections,
		MaxBatchCalls:            MaxBatchCalls,
		MaxBatchResponseBytes:    MaxBatchResponseBytes,
		WSPingInterval:           WSPingInterval,
		RequestTimeout:           DefaultRequestTimeout,
		PublishReorgWaitBudget:   DefaultPublishReorgWaitBudget,
		MaxParkedPublishes:       DefaultMaxParkedPublishes,
	}
}

func (c Config) withDefaults() Config {
	if c.HTTPHost == "" {
		c.HTTPHost = DefaultHTTPHost
	}
	if c.WSHost == "" {
		c.WSHost = DefaultWSHost
	}
	// Preserve explicit empty slice []string{} (rejects non-IP hosts); only
	// default to ["localhost"] when HTTPVirtualHosts is nil (unspecified).
	if c.HTTPVirtualHosts == nil {
		c.HTTPVirtualHosts = []string{"localhost"}
	}
	if c.MaxSubscriptionsPerConn <= 0 {
		c.MaxSubscriptionsPerConn = DefaultMaxSubsPerConn
	}
	if c.MaxSubscriptions <= 0 {
		c.MaxSubscriptions = DefaultMaxSubsGlobal
	}
	if c.MaxConcurrentHTTPRequest <= 0 {
		c.MaxConcurrentHTTPRequest = DefaultMaxConcurrentHTTPRequests
	}
	if c.MaxConcurrentWSRequests <= 0 {
		c.MaxConcurrentWSRequests = DefaultMaxConcurrentWSRequests
	}
	if c.MaxHTTPConnections <= 0 {
		c.MaxHTTPConnections = DefaultMaxHTTPConnections
	}
	if c.MaxWSConnections <= 0 {
		c.MaxWSConnections = DefaultMaxWSConnections
	}
	if c.MaxBatchCalls <= 0 {
		c.MaxBatchCalls = MaxBatchCalls
	}
	if c.MaxBatchResponseBytes <= 0 {
		c.MaxBatchResponseBytes = MaxBatchResponseBytes
	}
	if c.WSPingInterval <= 0 {
		c.WSPingInterval = WSPingInterval
	}
	if c.RequestTimeout <= 0 {
		c.RequestTimeout = DefaultRequestTimeout
	}
	if c.PublishReorgWaitBudget <= 0 {
		c.PublishReorgWaitBudget = DefaultPublishReorgWaitBudget
	}
	if c.MaxParkedPublishes <= 0 {
		c.MaxParkedPublishes = DefaultMaxParkedPublishes
	}
	return c
}

// -----------------------------------------------------------------------------
// Context helpers for transport identification (HTTP vs WS)
// -----------------------------------------------------------------------------

type ctxKey uint8

const (
	ctxKeyWSConn ctxKey = iota + 1
)

func withWSConn(ctx context.Context, conn *wsConn) context.Context {
	return context.WithValue(ctx, ctxKeyWSConn, conn)
}

func wsConnFromContext(ctx context.Context) (*wsConn, bool) {
	if ctx == nil {
		return nil, false
	}
	c, ok := ctx.Value(ctxKeyWSConn).(*wsConn)
	return c, ok && c != nil
}

// -----------------------------------------------------------------------------
// Read-only abi_common.VmContext over MVCC MomentumStore (Zero-Mutation Reads!)
// -----------------------------------------------------------------------------

var errReadOnlyContext = errors.New("rpc: read-only vm context")

// rpcVmContext adapts a pinned read-only MVCC MomentumStore + contract
// AccountStore into abi_common.VmContext so all 12 embedded contract getters
// execute directly against live MVCC snapshots with zero mutations.
type rpcVmContext struct {
	ms           *chain.MomentumStore
	as           *chain.AccountStore
	frontierOnce sync.Once
	frontier     *nom.Momentum
	params       *common.ProtocolParams
	cons         engine.EpochStatsProvider
}

func newRPCVmContext(ms *chain.MomentumStore, contractAddr types.Address, params *common.ProtocolParams, cons engine.EpochStatsProvider) (*rpcVmContext, error) {
	return newRPCVmContextWithPool(ms, nil, contractAddr, params, cons)
}

func newRPCVmContextWithPool(ms *chain.MomentumStore, ap *chain.AccountPool, contractAddr types.Address, params *common.ProtocolParams, cons engine.EpochStatsProvider) (*rpcVmContext, error) {
	if ms == nil {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "momentum store unavailable"}
	}
	var as *chain.AccountStore
	if ap != nil {
		var err error
		as, err = ap.FrontierAccountStoreOverMomentumStoreErr(ms, contractAddr)
		if err != nil {
			return nil, err
		}
	} else {
		as = ms.GetAccountStore(contractAddr)
	}
	return &rpcVmContext{
		ms:     ms,
		as:     as,
		params: params,
		cons:   cons,
	}, nil
}

func (c *rpcVmContext) GetAccountStore() *chain.AccountStore   { return c.as }
func (c *rpcVmContext) GetMomentumStore() *chain.MomentumStore { return c.ms }
func (c *rpcVmContext) FrontierMomentum() *nom.Momentum {
	c.frontierOnce.Do(func() {
		if m, err := c.ms.FrontierHeader(); err == nil {
			c.frontier = m
		}
	})
	return c.frontier
}
func (c *rpcVmContext) GetBlock() *nom.AccountBlock                   { return nil }
func (c *rpcVmContext) Params() *common.ProtocolParams                { return c.params }
func (c *rpcVmContext) EpochStatsProvider() engine.EpochStatsProvider { return c.cons }
func (c *rpcVmContext) IsSporkActive(id types.Hash) bool              { return c.ms.IsSporkActive(id) }
func (c *rpcVmContext) SporkMask() uint8                              { return c.ms.SporkMask() }
func (c *rpcVmContext) SetStorage(_, _ []byte) error                  { return errReadOnlyContext }
func (c *rpcVmContext) DeleteStorage(_ []byte) error                  { return errReadOnlyContext }
func (c *rpcVmContext) AddBalance(_ types.ZenonTokenStandard, _ common.Uint256) error {
	return errReadOnlyContext
}
func (c *rpcVmContext) SubBalance(_ types.ZenonTokenStandard, _ common.Uint256) error {
	return errReadOnlyContext
}
func (c *rpcVmContext) EmitContractSend(_ types.Address, _ types.ZenonTokenStandard, _ common.Uint256, _ []byte) *nom.AccountBlock {
	return nil
}

func (c *rpcVmContext) GetStorage(key []byte) ([]byte, error) {
	val, ok, err := c.as.GetStorage(key)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return val, nil
}

func (c *rpcVmContext) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}

func (c *rpcVmContext) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}

// Compile-time check that *rpcVmContext implements abi_common.VmContext.
var _ abi_common.VmContext = (*rpcVmContext)(nil)

// -----------------------------------------------------------------------------
// Parameter decoding & pagination helpers
// -----------------------------------------------------------------------------

func isJSONNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

// maxEchoBytes caps how many bytes of an untrusted, client-supplied string
// (an unknown method name, an unknown subscription stream name, or a JSON
// literal quoted by encoding/json) are echoed back in an RPC error message
// (LUP-199). The longest real Zenon RPC method name is 72 bytes
// ("embedded.bridge.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId")
// and the longest subscription stream name is 32 bytes, so every legitimate
// name is still echoed byte-for-byte.
const maxEchoBytes = 128

// echoTruncationSuffix marks an echoed string that truncateForEcho shortened.
// It is plain ASCII so encoding/json never escapes or expands it.
const echoTruncationSuffix = "..."

// truncateForEcho bounds an untrusted string before it is echoed in an error
// message (LUP-199).
//
// When len(s) <= maxBytes, s is returned unchanged, byte for byte. Otherwise
// the result is the longest prefix of s that fits in maxBytes bytes and ends
// on a rune boundary, followed by echoTruncationSuffix. The prefix never splits
// a multi-byte rune. Each invalid UTF-8 byte inside it is replaced by U+FFFD
// (counted at its 3-byte encoded width), which is what encoding/json does to
// such bytes anyway. A truncated result is therefore always valid UTF-8, at
// most max(maxBytes, 0)+len(echoTruncationSuffix) bytes long, and costs
// O(maxBytes) work however long s is. A negative maxBytes is treated as 0, so
// any non-empty s becomes just the suffix and "" stays "".
func truncateForEcho(s string, maxBytes int) string {
	if maxBytes < 0 {
		maxBytes = 0
	}
	if len(s) <= maxBytes {
		return s
	}
	var b strings.Builder
	b.Grow(maxBytes + len(echoTruncationSuffix))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		piece := s[i : i+size]
		if r == utf8.RuneError && size == 1 {
			piece = string(utf8.RuneError)
		}
		if b.Len()+len(piece) > maxBytes {
			break
		}
		b.WriteString(piece)
		i += size
	}
	b.WriteString(echoTruncationSuffix)
	return b.String()
}

// sanitizeJSONErr formats encoding/json unmarshal errors without leaking
// internal Go struct or package type names (P7-22). UnmarshalTypeError.Value
// may hold an arbitrarily long client-supplied number literal
// ("number <literal>"), so it is bounded by truncateForEcho (LUP-199).
func sanitizeJSONErr(err error) string {
	if err == nil {
		return ""
	}
	var ut *json.UnmarshalTypeError
	if errors.As(err, &ut) {
		value := truncateForEcho(ut.Value, maxEchoBytes)
		if ut.Field != "" {
			return fmt.Sprintf("cannot unmarshal %s into field %s", value, ut.Field)
		}
		return fmt.Sprintf("cannot unmarshal %s into expected type", value)
	}
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return "invalid JSON syntax"
	}
	return err.Error()
}

// decodeParams splits a positional JSON-RPC params array into its elements and
// enforces the handler's argument-count bounds (maxCount < 0 means unbounded).
//
// For every input it returns what json.Unmarshal(raw, &[]json.RawMessage)
// followed by the minCount and maxCount checks returned, with the same error
// codes, messages and precedence. Only the cost of a rejected array differs.
// Decoding the whole array first allocated one RawMessage per element, so a
// 15 MiB `[0,0,…]` WebSocket frame cost about 976 MiB just to be rejected
// (LUP-202, #65). Now the walk stops at the first element past
// max(minCount, maxCount), and elements are copied out of raw only after both
// count checks pass, so an array rejected as too long or too short copies none
// of its elements. The only full pass over an oversized array is json.Valid's
// syntax check, which json.Unmarshal also ran.
func decodeParams(raw json.RawMessage, minCount, maxCount int) ([]json.RawMessage, error) {
	if isJSONNull(raw) {
		if minCount > 0 {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("too few arguments, want at least %d", minCount)}
		}
		return nil, nil
	}
	// json.Valid runs the scanner json.Unmarshal runs before it decodes
	// anything: RFC 8259 syntax, exactly one top-level value and nesting depth
	// <= 10,000. It decodes and copies nothing: apart from a pooled scanner,
	// its only allocation is that scanner's nesting stack, which grows with
	// depth (bounded by the 10,000 limit), not with the length or element
	// count of raw. Null is handled
	// above, so a valid value decodes into []json.RawMessage exactly when it
	// is an array. These two checks reject what json.Unmarshal rejected:
	// malformed JSON, trailing tokens after the array, and objects, strings,
	// numbers and booleans.
	if !json.Valid(raw) || bytes.TrimLeft(raw, " \t\r\n")[0] != '[' {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid params: expected JSON array"}
	}
	// Past max(minCount, maxCount) elements, "too few" can no longer apply and
	// "too many" must, so nothing after that point can change the result.
	limit := -1
	if maxCount >= 0 {
		limit = max(minCount, maxCount)
	}
	params, over, err := splitJSONArray(raw, limit)
	if err != nil {
		// Unreachable: raw is a valid JSON array.
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid params: expected JSON array"}
	}
	if over {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("too many arguments, want at most %d", maxCount)}
	}
	if len(params) < minCount {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("too few arguments, want at least %d", minCount)}
	}
	if maxCount >= 0 && len(params) > maxCount {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("too many arguments, want at most %d", maxCount)}
	}
	// The array is accepted. Copy each element out of raw, as json.Unmarshal
	// did, so params never alias the request buffer.
	for i, p := range params {
		params[i] = append(json.RawMessage(nil), p...)
	}
	return params, nil
}

// maxParamsPrealloc caps the capacity splitJSONArray reserves from its limit.
// No handler takes more than 5 arguments. Past this cap the slice grows by
// append as elements arrive, so an extreme count bound such as math.MaxInt
// can neither inflate the up-front allocation nor make it panic.
const maxParamsPrealloc = 8

// splitJSONArray returns the top-level elements of raw, which must already be
// known to be a valid JSON array, as subslices of raw: it copies no element
// bytes, and the caller must copy any element it keeps. With limit >= 0 it
// returns over=true as soon as an element after the first limit appears,
// without reading that element or anything after it.
//
// It walks raw in place with jsonx.Cursor rather than json.Decoder because the
// decoder copies its input into an internal buffer that grows by doubling, so
// a single large argument would cost several times its own size.
func splitJSONArray(raw []byte, limit int) (elems []json.RawMessage, over bool, err error) {
	c, err := jsonx.NewCursor(raw, jsonx.MaxDescendantDepth)
	if err != nil {
		return nil, false, err
	}
	if err := c.BeginArray(); err != nil {
		return nil, false, err
	}
	// Even with zero capacity, make returns a non-nil empty slice, which is
	// what json.Unmarshal returns for `[]`.
	elems = make([]json.RawMessage, 0, min(max(limit, 0), maxParamsPrealloc))
	for {
		more, err := c.MoreArray()
		if err != nil {
			return nil, false, err
		}
		if !more {
			break
		}
		if limit >= 0 && len(elems) == limit {
			return nil, true, nil
		}
		elem, err := c.ReadRawValue()
		if err != nil {
			return nil, false, err
		}
		// ReadRawValue's span runs to the next token, so it can carry the
		// whitespace before a ',' or ']'. No JSON value ends in whitespace, so
		// trimming it leaves exactly the bytes json.Unmarshal returned.
		elems = append(elems, bytes.TrimRight(elem, " \t\r\n"))
	}
	if err := c.Finish(); err != nil {
		return nil, false, err
	}
	return elems, false, nil
}

func decodeArg[T any](params []json.RawMessage, idx int) (T, error) {
	var v T
	if idx < 0 || idx >= len(params) || isJSONNull(params[idx]) {
		return v, nil
	}
	if err := json.Unmarshal(params[idx], &v); err != nil {
		return v, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument %d: %s", idx, sanitizeJSONErr(err))}
	}
	return v, nil
}

func decodeAddressArg(params []json.RawMessage, idx int) (types.Address, error) {
	if idx < 0 || idx >= len(params) || isJSONNull(params[idx]) {
		return types.ZeroAddress, nil
	}
	s, err := decodeArg[string](params, idx)
	if err != nil {
		return types.ZeroAddress, err
	}
	addr, err := types.ParseAddress(s)
	if err != nil {
		return types.ZeroAddress, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument %d: invalid address: %v", idx, err)}
	}
	return addr, nil
}

func decodeHashArg(params []json.RawMessage, idx int) (types.Hash, error) {
	if idx < 0 || idx >= len(params) || isJSONNull(params[idx]) {
		return types.ZeroHash, nil
	}
	s, err := decodeArg[string](params, idx)
	if err != nil {
		return types.ZeroHash, err
	}
	h, err := types.HexToHash(s)
	if err != nil {
		return types.ZeroHash, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument %d: invalid hash: %v", idx, err)}
	}
	return h, nil
}

// maxQuotedHashLen is the longest JSON string token, quotes included, that
// can still decode to a hash. types.HexToHash accepts exactly 2*types.HashSize
// ASCII hex digits, with no 0x prefix. In a JSON string each such digit is
// spelled either as itself (1 byte) or as a \u00XX escape (6 bytes), and every
// other source unit (a two-byte escape such as \n, a surrogate pair, a
// non-ASCII or invalid UTF-8 byte) decodes to non-hex bytes. So a token that
// decodes to a hash is at most 64*6 bytes plus its 2 quotes, 386, and any
// longer token is an invalid hash whatever it contains.
const maxQuotedHashLen = 2*types.HashSize*len(`\u0030`) + 2

// jsonSpace is the whitespace set of RFC 8259 section 2.
const jsonSpace = " \t\r\n"

// decodeHashListArg decodes params[idx] as a JSON array of at most maxCount hex
// hash strings, where a JSON null entry decodes to types.ZeroHash. An absent or
// null argument yields a nil slice; [] yields an empty non-nil slice. maxCount
// must not be negative: there is no unbounded mode, and a negative cap is a
// caller bug reported as -32603.
//
// Memory is O(maxCount) at any argument size, and nothing in it scales with
// the argument's length, its element count, or the size or nesting of any one
// element (LUP-203, #66). The decodeArg[[]json.RawMessage] call this replaces
// allocated one RawMessage per element before checking the cap, which came to
// 976 MiB for a 15 MiB `[0,0,...]` WebSocket frame. Here:
//   - json.Valid checks syntax without decoding anything;
//   - a non-array is classified from its first byte, so a 15 MiB string is
//     never unescaped just to report a type mismatch;
//   - scanValidJSONArray counts every element and keeps sub-slice spans of
//     the first maxCount in one pass with O(1) scanner state (no per-element
//     depth stack), so the over-cap error still reports the exact total;
//   - a non-string entry is classified from its first byte, and a string entry
//     longer than maxQuotedHashLen is rejected before json.Unmarshal, so only
//     entries of at most 386 bytes are ever unescaped.
//
// Error codes, messages and precedence match v1's earlier decodeArg path
// exactly (FuzzDecodeHashListArgMatchesLegacy holds that):
//  1. malformed JSON or trailing tokens: -32602 "invalid argument <idx>: invalid JSON syntax";
//  2. a non-array value: -32602 "invalid argument <idx>: cannot unmarshal <kind> into expected type";
//  3. more than maxCount entries: -32000 "hashes count <n> exceeds max <maxCount>";
//  4. the first bad entry, in array order: a non-string entry gives
//     -32602 "invalid argument <idx>: cannot unmarshal <kind> into expected type",
//     and a string that is not a hash gives
//     -32602 "invalid argument <idx>: invalid hash at index <i>: <err>".
//
// Mixed-error precedence is a deliberate local compatibility choice, not
// upstream's. go-zenon's RPC layer decodes the whole []types.Hash (via
// UnmarshalText) before GetPillarVotes runs, so there an invalid entry anywhere
// outranks both the pillar-name check and the list-size check. v1 has always
// checked the pillar name, then the count (3), then the entries (4), and this
// function keeps that order: a request with 1,025 entries whose first entry is
// bad gets the count error here and a hash error upstream. The order only
// matters for requests with more than one error.
func decodeHashListArg(params []json.RawMessage, idx, maxCount int) ([]types.Hash, error) {
	if maxCount < 0 {
		return nil, &RPCError{Code: ErrCodeInternalError, Message: fmt.Sprintf("hash list cap %d is negative", maxCount)}
	}
	if idx < 0 || idx >= len(params) || isJSONNull(params[idx]) {
		return nil, nil
	}
	raw := params[idx]
	argErr := func(msg string) error {
		return &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument %d: %s", idx, msg)}
	}

	// encoding/json validates the whole value before decoding any of it, so a
	// syntax error anywhere, including trailing tokens, outranks every other
	// error. json.Valid runs that same validator without building any values.
	if !json.Valid(raw) {
		return nil, argErr("invalid JSON syntax")
	}
	// raw is valid and not null, so it has a first non-space byte.
	if lead := bytes.TrimLeft(raw, jsonSpace)[0]; lead != '[' {
		return nil, argErr(jsonTypeMismatch(lead))
	}

	// An array of n elements needs at least 2n+1 bytes, so this capacity is
	// never outgrown and the scan below never reallocates spans.
	spans, count := scanValidJSONArray(raw, make([][]byte, 0, min(maxCount, len(raw)/2)), maxCount)
	if count > maxCount {
		return nil, &RPCError{Code: ErrCodeDefault, Message: fmt.Sprintf("hashes count %d exceeds max %d", count, maxCount)}
	}

	hashes := make([]types.Hash, len(spans))
	for i, elem := range spans {
		switch elem[0] {
		case 'n':
			continue // null: hashes[i] is already types.ZeroHash
		case '"':
		default:
			return nil, argErr(jsonTypeMismatch(elem[0]))
		}
		if len(elem) > maxQuotedHashLen {
			return nil, argErr(fmt.Sprintf("invalid hash at index %d: %v", i, types.ErrInvalidHashHex))
		}
		var s string
		if err := json.Unmarshal(elem, &s); err != nil {
			// Unreachable: json.Valid has already accepted this string token.
			return nil, argErr(sanitizeJSONErr(err))
		}
		h, err := types.HexToHash(s)
		if err != nil {
			return nil, argErr(fmt.Sprintf("invalid hash at index %d: %v", i, err))
		}
		hashes[i] = h
	}
	return hashes, nil
}

// jsonTypeMismatch returns the sanitizeJSONErr text for decoding the JSON
// value whose first byte is lead into a Go string or slice, naming the value
// kind as encoding/json's UnmarshalTypeError.Value does. lead must start a
// valid non-null JSON value of the wrong kind.
func jsonTypeMismatch(lead byte) string {
	kind := "number" // '-' or a digit
	switch lead {
	case '"':
		kind = "string"
	case '[':
		kind = "array"
	case '{':
		kind = "object"
	case 't', 'f':
		kind = "bool"
	}
	return "cannot unmarshal " + kind + " into expected type"
}

// scanValidJSONArray walks raw, a JSON array that json.Valid has accepted, in
// one linear pass. It returns the number of top-level elements and appends the
// first limit of them to spans as whitespace-trimmed sub-slices of raw (no
// copies); later elements are counted but not kept. Because raw is known to be
// valid, an integer depth and a string flag are all the state the scan needs,
// so it allocates nothing beyond spans whatever the element shapes or nesting.
func scanValidJSONArray(raw []byte, spans [][]byte, limit int) ([][]byte, int) {
	depth, count, start := 0, 0, -1 // start: offset of the open element, or -1
	inString, escaped := false, false
	for i, c := range raw {
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case ' ', '\t', '\r', '\n':
			continue
		}
		// Between elements, the next non-space byte at depth 1 starts an
		// element, unless it is the ']' of an empty array.
		if depth == 1 && start < 0 && c != ']' {
			start, count = i, count+1
		}
		switch c {
		case '"':
			inString = true
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		}
		// A depth-1 comma or the outer ']' (back at depth 0) ends the open
		// element.
		if start >= 0 && (depth == 0 || depth == 1 && c == ',') {
			if len(spans) < limit {
				spans = append(spans, bytes.TrimRight(raw[start:i], jsonSpace))
			}
			start = -1
		}
	}
	return spans, count
}

func decodeZTSArg(params []json.RawMessage, idx int) (types.ZenonTokenStandard, error) {
	if idx < 0 || idx >= len(params) || isJSONNull(params[idx]) {
		return types.ZeroTokenStandard, nil
	}
	s, err := decodeArg[string](params, idx)
	if err != nil {
		return types.ZeroTokenStandard, err
	}
	zts, err := types.ParseZTS(s)
	if err != nil {
		return types.ZeroTokenStandard, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument %d: invalid token standard: %v", idx, err)}
	}
	return zts, nil
}

func decodePageParams(params []json.RawMessage, idxOffset int, maxPageSize uint32) (pageIndex, pageSize uint32, err error) {
	pIdx, err := decodeArg[uint32](params, idxOffset)
	if err != nil {
		return 0, 0, err
	}
	pSize, err := decodeArg[uint32](params, idxOffset+1)
	if err != nil {
		return 0, 0, err
	}
	if pSize > maxPageSize {
		return 0, 0, &RPCError{Code: ErrCodeDefault, Message: fmt.Sprintf("pageSize %d exceeds max %d", pSize, maxPageSize)}
	}
	return pIdx, pSize, nil
}

func paginateSlice[T any](all []T, pageIndex, pageSize uint32) (page []T, more bool) {
	if pageSize == 0 || len(all) == 0 {
		return []T{}, false
	}
	start64 := uint64(pageIndex) * uint64(pageSize)
	if start64 >= uint64(len(all)) || start64 > uint64(math.MaxInt) {
		return []T{}, false
	}
	start := int(start64)
	end64 := start64 + uint64(pageSize)
	if end64 > uint64(len(all)) {
		end64 = uint64(len(all))
	}
	end := int(end64)
	out := make([]T, end-start)
	copy(out, all[start:end])
	return out, end < len(all)
}
