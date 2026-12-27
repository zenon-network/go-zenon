package rpc

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// RFC 6455 WebSocket constants.
const (
	wsMagicGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

	wsOpContinuation byte = 0x0
	wsOpText         byte = 0x1
	wsOpBinary       byte = 0x2
	wsOpClose        byte = 0x8
	wsOpPing         byte = 0x9
	wsOpPong         byte = 0xA

	wsCloseNormal     uint16 = 1000
	wsCloseGoingAway  uint16 = 1001
	wsCloseProtoError uint16 = 1002
	wsCloseTooBig     uint16 = 1009

	wsOutboundQueueCap  = 256
	wsCloseWriteBudget  = 200 * time.Millisecond
	wsReadGrace         = 15 * time.Second
	wsInitialChunkBytes = 64 * 1024
)

// wsCallBackpressureTimeout bounds how long a pipelined WebSocket RPC call
// waits, in total, for one of the 64 per-connection worker slots and one of the
// MaxConcurrentWSRequests server-wide slots before returning -32005 with the
// caller's exact request id (P7-12, LUP-205). Overridable in tests.
var wsCallBackpressureTimeout = 500 * time.Millisecond

// wsWriteTimeout bounds each server frame write; a client that reads nothing
// for this long is disconnected. Overridable in tests.
var wsWriteTimeout = 10 * time.Second

// wsOverloadMsg is the -32005 message for calls refused by the per-connection
// or server-wide WS call limit.
const wsOverloadMsg = "too many concurrent websocket calls"

// wsInternalErrorMsg is the -32603 message for the calls of a payload whose
// dispatch panicked outside any handler.
const wsInternalErrorMsg = "internal error"

// Subscription stream identifiers for ledger.subscribe (spec/08 §3.2).
const (
	SubStreamMomentums            = "momentums"
	SubStreamAllAccountBlocks     = "allAccountBlocks"
	SubStreamAccountBlocksByAddr  = "accountBlocksByAddress"
	SubStreamUnreceivedBlocksAddr = "unreceivedAccountBlocksByAddress"
)

// SubMomentumEvent is the JSON payload pushed on the "momentums" stream.
type SubMomentumEvent struct {
	Hash   string `json:"hash"`
	Height uint64 `json:"height"`
}

// SubAccountBlockEvent is the JSON payload pushed on the 3 account-block streams.
type SubAccountBlockEvent struct {
	BlockType uint64 `json:"blockType"`
	Hash      string `json:"hash"`
	Height    uint64 `json:"height"`
	Address   string `json:"address"`
	ToAddress string `json:"toAddress"`
	FromHash  string `json:"fromHash"`
}

type wsNotification struct {
	JSONRPC string                 `json:"jsonrpc"`
	Method  string                 `json:"method"`
	Params  wsNotificationEnvelope `json:"params"`
}

type wsNotificationEnvelope struct {
	Subscription string `json:"subscription"`
	Result       any    `json:"result"`
}

type subEntry struct {
	id     string
	connID uint64
	stream string
	addr   types.Address
	send   func(payload []byte)
}

// SubscriptionManager manages WebSocket ledger.subscribe / ledger.unsubscribe
// subscriptions across all connections with strict per-connection (64) and
// global (4,096) caps (spec/08 §3.1, OWNERSHIP.tsv lock rank L2 rpcSubMu).
//
// Implements chain.ChainEventListener, chain.DetailedChainEventListener, and
// chain.AccountEventListener with strict Unlock-Before-Callback discipline:
// rpcSubMu is ALWAYS released before writing to subscriber channels!
type SubscriptionManager struct {
	maxPerConn int
	maxGlobal  int

	mu         sync.RWMutex // lock rank L2 (rpcSubMu)
	subs       map[string]*subEntry
	byConn     map[uint64]map[string]struct{}
	momSubs    map[string]*subEntry
	allBlkSubs map[string]*subEntry
	addrSubs   map[types.Address]map[string]*subEntry
	unrecvSubs map[types.Address]map[string]*subEntry
}

// Compile-time checks against chain listener interfaces.
var (
	_ chain.ChainEventListener         = (*SubscriptionManager)(nil)
	_ chain.DetailedChainEventListener = (*SubscriptionManager)(nil)
	_ chain.AccountEventListener       = (*SubscriptionManager)(nil)
)

// NewSubscriptionManager creates a SubscriptionManager enforcing maxPerConn (64)
// and maxGlobal (4,096).
func NewSubscriptionManager(maxPerConn, maxGlobal int) *SubscriptionManager {
	if maxPerConn <= 0 {
		maxPerConn = DefaultMaxSubsPerConn
	}
	if maxGlobal <= 0 {
		maxGlobal = DefaultMaxSubsGlobal
	}
	return &SubscriptionManager{
		maxPerConn: maxPerConn,
		maxGlobal:  maxGlobal,
		subs:       make(map[string]*subEntry, 64),
		byConn:     make(map[uint64]map[string]struct{}, 16),
		momSubs:    make(map[string]*subEntry, 16),
		allBlkSubs: make(map[string]*subEntry, 16),
		addrSubs:   make(map[types.Address]map[string]*subEntry, 16),
		unrecvSubs: make(map[types.Address]map[string]*subEntry, 16),
	}
}

// Stats returns (totalGlobalSubs, subsForConn).
func (sm *SubscriptionManager) Stats(connID uint64) (global int, perConn int) {
	sm.mu.RLock()
	global = len(sm.subs)
	perConn = len(sm.byConn[connID])
	sm.mu.RUnlock()
	return global, perConn
}

func generateSubID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	trimmed := strings.TrimLeft(hex.EncodeToString(raw[:]), "0")
	if trimmed == "" {
		trimmed = "0"
	}
	return "0x" + trimmed, nil
}

// Subscribe registers a subscription for connID on stream (and optional addr),
// returning its "0x<32-hex>" ID, -32601 on unknown streams, or -32000 when
// per-conn or global caps are reached (P7-13).
func (sm *SubscriptionManager) Subscribe(connID uint64, stream string, addr types.Address, send func([]byte)) (string, error) {
	switch stream {
	case SubStreamMomentums, SubStreamAllAccountBlocks, SubStreamAccountBlocksByAddr, SubStreamUnreceivedBlocksAddr:
	default:
		return "", &RPCError{Code: ErrCodeMethodNotFound, Message: fmt.Sprintf("unknown subscription stream %q", truncateForEcho(stream, maxEchoBytes))}
	}
	id, err := generateSubID()
	if err != nil {
		return "", &RPCError{Code: ErrCodeInternalError, Message: fmt.Sprintf("generate subscription id: %v", err)}
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	if len(sm.subs) >= sm.maxGlobal {
		return "", &RPCError{Code: ErrCodeDefault, Message: "global subscription limit reached"}
	}
	connMap := sm.byConn[connID]
	if len(connMap) >= sm.maxPerConn {
		return "", &RPCError{Code: ErrCodeDefault, Message: "per-connection subscription limit reached"}
	}
	if connMap == nil {
		connMap = make(map[string]struct{}, 4)
		sm.byConn[connID] = connMap
	}

	ent := &subEntry{
		id:     id,
		connID: connID,
		stream: stream,
		addr:   addr,
		send:   send,
	}
	sm.subs[id] = ent
	connMap[id] = struct{}{}

	switch stream {
	case SubStreamMomentums:
		sm.momSubs[id] = ent
	case SubStreamAllAccountBlocks:
		sm.allBlkSubs[id] = ent
	case SubStreamAccountBlocksByAddr:
		m := sm.addrSubs[addr]
		if m == nil {
			m = make(map[string]*subEntry, 2)
			sm.addrSubs[addr] = m
		}
		m[id] = ent
	case SubStreamUnreceivedBlocksAddr:
		m := sm.unrecvSubs[addr]
		if m == nil {
			m = make(map[string]*subEntry, 2)
			sm.unrecvSubs[addr] = m
		}
		m[id] = ent
	}
	return id, nil
}

// Unsubscribe removes subscription id owned by connID. Returns false when not found.
func (sm *SubscriptionManager) Unsubscribe(connID uint64, id string) bool {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	ent, ok := sm.subs[id]
	if !ok || (connID != 0 && ent.connID != connID) {
		return false
	}
	sm.removeLocked(ent)
	return true
}

// RemoveConnection unsubscribes all subscriptions owned by connID.
func (sm *SubscriptionManager) RemoveConnection(connID uint64) {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	connMap := sm.byConn[connID]
	for id := range connMap {
		if ent, ok := sm.subs[id]; ok {
			sm.removeLocked(ent)
		}
	}
	delete(sm.byConn, connID)
}

func (sm *SubscriptionManager) removeLocked(ent *subEntry) {
	delete(sm.subs, ent.id)
	if cm := sm.byConn[ent.connID]; cm != nil {
		delete(cm, ent.id)
		if len(cm) == 0 {
			delete(sm.byConn, ent.connID)
		}
	}
	switch ent.stream {
	case SubStreamMomentums:
		delete(sm.momSubs, ent.id)
	case SubStreamAllAccountBlocks:
		delete(sm.allBlkSubs, ent.id)
	case SubStreamAccountBlocksByAddr:
		if m := sm.addrSubs[ent.addr]; m != nil {
			delete(m, ent.id)
			if len(m) == 0 {
				delete(sm.addrSubs, ent.addr)
			}
		}
	case SubStreamUnreceivedBlocksAddr:
		if m := sm.unrecvSubs[ent.addr]; m != nil {
			delete(m, ent.id)
			if len(m) == 0 {
				delete(sm.unrecvSubs, ent.addr)
			}
		}
	}
}

// InsertMomentum pushes a momentum notification to all "momentums" subscribers
// strictly outside rpcSubMu (Unlock-Before-Callback Law).
func (sm *SubscriptionManager) InsertMomentum(m *nom.Momentum) {
	if m == nil {
		return
	}
	sm.mu.RLock()
	targets := make([]*subEntry, 0, len(sm.momSubs))
	for _, ent := range sm.momSubs {
		targets = append(targets, ent)
	}
	sm.mu.RUnlock()

	if len(targets) == 0 {
		return
	}
	ev := []SubMomentumEvent{{Hash: m.Hash.String(), Height: m.Height}}
	for _, ent := range targets {
		payload, err := json.Marshal(wsNotification{
			JSONRPC: "2.0",
			Method:  "ledger.subscription",
			Params: wsNotificationEnvelope{
				Subscription: ent.id,
				Result:       ev,
			},
		})
		if err == nil && ent.send != nil {
			ent.send(payload)
		}
	}
}

// DeleteMomentum satisfies chain.ChainEventListener.
func (sm *SubscriptionManager) DeleteMomentum(_ *nom.Momentum) {}

func flattenCommittedBlocks(roots []*nom.AccountBlock) []*nom.AccountBlock {
	if len(roots) == 0 {
		return nil
	}
	type walkFrame struct {
		blocks []*nom.AccountBlock
		idx    int
	}
	out := make([]*nom.AccountBlock, 0, len(roots))
	stack := []walkFrame{{blocks: roots, idx: 0}}
	var seen map[types.Hash]struct{}
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.idx >= len(top.blocks) {
			stack = stack[:len(stack)-1]
			continue
		}
		blk := top.blocks[top.idx]
		top.idx++
		if blk == nil {
			continue
		}
		if blk.Hash != types.ZeroHash {
			if seen == nil {
				seen = make(map[types.Hash]struct{}, len(roots))
			}
			if _, dup := seen[blk.Hash]; dup {
				continue
			}
			seen[blk.Hash] = struct{}{}
		}
		out = append(out, blk)
		if len(blk.DescendantBlocks) > 0 && len(stack) <= nom.MaxDescendantDepth {
			stack = append(stack, walkFrame{blocks: blk.DescendantBlocks, idx: 0})
		}
	}
	return out
}

// InsertAccountBlock satisfies chain.AccountEventListener as a no-op (P7-04):
// all account-block subscriptions ("allAccountBlocks", "accountBlocksByAddress",
// and "unreceivedAccountBlocksByAddress") fire strictly on confirmed momentums
// via InsertDetailedMomentum, never on uncommitted AccountPool admission.
func (sm *SubscriptionManager) InsertAccountBlock(_ types.Address, _ *nom.AccountBlock) {}

// InsertDetailedMomentum walks every committed block in dm.AccountBlocks and
// its descendants (including BlockTypeContractSend payouts), delivering ONE
// momentum-batched notification per matching subscription across all three
// account-block streams ("allAccountBlocks", "accountBlocksByAddress", and
// "unreceivedAccountBlocksByAddress") strictly after confirmation (P7-04).
//
// Strictly releases rpcSubMu BEFORE marshaling or writing to subscriber channels.
func (sm *SubscriptionManager) InsertDetailedMomentum(dm *nom.DetailedMomentum) {
	if dm == nil || len(dm.AccountBlocks) == 0 {
		return
	}
	committed := flattenCommittedBlocks(dm.AccountBlocks)
	if len(committed) == 0 {
		return
	}

	events := make([]SubAccountBlockEvent, len(committed))
	for i, blk := range committed {
		events[i] = SubAccountBlockEvent{
			BlockType: blk.BlockType,
			Hash:      blk.Hash.String(),
			Height:    blk.Height,
			Address:   blk.Address.String(),
			ToAddress: blk.ToAddress.String(),
			FromHash:  blk.FromBlockHash.String(),
		}
	}

	type pendingNotification struct {
		sub    *subEntry
		events []SubAccountBlockEvent
	}

	sm.mu.RLock()
	var notifications []pendingNotification
	if len(sm.allBlkSubs) > 0 {
		notifications = make([]pendingNotification, 0, len(sm.allBlkSubs))
		for _, ent := range sm.allBlkSubs {
			notifications = append(notifications, pendingNotification{sub: ent, events: events})
		}
	}

	var addrSubEvents map[*subEntry][]SubAccountBlockEvent
	var unrecvSubEvents map[*subEntry][]SubAccountBlockEvent
	for i, blk := range committed {
		ev := events[i]
		if m := sm.addrSubs[blk.Address]; len(m) > 0 {
			if addrSubEvents == nil {
				addrSubEvents = make(map[*subEntry][]SubAccountBlockEvent, len(m))
			}
			for _, ent := range m {
				addrSubEvents[ent] = append(addrSubEvents[ent], ev)
			}
		}
		isSend := blk.BlockType == nom.BlockTypeUserSend || blk.BlockType == nom.BlockTypeContractSend
		if isSend && blk.ToAddress != types.ZeroAddress {
			if m := sm.unrecvSubs[blk.ToAddress]; len(m) > 0 {
				if unrecvSubEvents == nil {
					unrecvSubEvents = make(map[*subEntry][]SubAccountBlockEvent, len(m))
				}
				for _, ent := range m {
					unrecvSubEvents[ent] = append(unrecvSubEvents[ent], ev)
				}
			}
		}
	}
	for ent, evs := range addrSubEvents {
		notifications = append(notifications, pendingNotification{sub: ent, events: evs})
	}
	for ent, evs := range unrecvSubEvents {
		notifications = append(notifications, pendingNotification{sub: ent, events: evs})
	}
	sm.mu.RUnlock()

	for _, n := range notifications {
		if n.sub == nil || n.sub.send == nil || len(n.events) == 0 {
			continue
		}
		payload, err := json.Marshal(wsNotification{
			JSONRPC: "2.0",
			Method:  "ledger.subscription",
			Params: wsNotificationEnvelope{
				Subscription: n.sub.id,
				Result:       n.events,
			},
		})
		if err == nil {
			n.sub.send(payload)
		}
	}
}

// DeleteAccountBlock satisfies chain.AccountEventListener.
func (sm *SubscriptionManager) DeleteAccountBlock(_ types.Address, _ *nom.AccountBlock) {}

// -----------------------------------------------------------------------------
// Pure-Stdlib RFC 6455 WebSocket Server
// -----------------------------------------------------------------------------

type wsConn struct {
	id         uint64
	remoteIP   string
	conn       net.Conn
	br         *bufio.Reader
	writeMu    sync.Mutex
	respCh     chan []byte   // RPC responses (never dropped, P7-12); every entry holds a respSlots token
	respSlots  chan struct{} // Reserved respCh capacity: taken before a call is admitted, returned when the writer dequeues its reply
	subCh      chan []byte   // Subscription notifications: non-blocking drop for slow subscribers
	callSem    chan struct{} // Bounded 64 concurrent calls/conn with backpressure wait
	closeOnce  sync.Once
	closedCh   chan struct{}
	server     *WSServer
	dispatcher *Dispatcher
	subs       *SubscriptionManager
}

// reserveResponseSlot reserves room in respCh for one reply, waiting until
// the writer frees some or the connection goes away. It is the connection's
// outbound backpressure point and runs before the call takes any call slot or
// worker goroutine, so a client that stops reading stalls only its own read
// loop (LUP-205).
func (c *wsConn) reserveResponseSlot(ctx context.Context) bool {
	select {
	case c.respSlots <- struct{}{}:
		return true
	case <-c.closedCh:
		return false
	case <-ctx.Done():
		return false
	}
}

// releaseResponseSlot returns a reservation that will not carry a reply.
func (c *wsConn) releaseResponseSlot() {
	<-c.respSlots
}

// sendReserved queues payload for the writer using the caller's reservation
// and never blocks: each queued reply holds its reservation until the writer
// dequeues it, and there are only cap(respCh) reservations, so respCh always
// has room for the caller's reply.
func (c *wsConn) sendReserved(payload []byte) {
	cp := append([]byte(nil), payload...)
	select {
	case c.respCh <- cp:
	default:
		// Unreachable while the invariant above holds; fail loudly, never block.
		c.releaseResponseSlot()
		c.closeNow()
	}
}

func (c *wsConn) enqueueSub(payload []byte) {
	select {
	case <-c.closedCh:
		return
	default:
	}
	cp := append([]byte(nil), payload...)
	select {
	case c.subCh <- cp:
	default:
		// Slow subscriber drop protects chain listeners and RPC responses.
	}
}

// wsBackpressureBudget is the single wsCallBackpressureTimeout window shared by
// both admission stages of one WS call. The timer is created lazily, so the
// uncontended fast path allocates nothing.
type wsBackpressureBudget struct {
	timer *time.Timer
}

func (b *wsBackpressureBudget) expired() <-chan time.Time {
	if b.timer == nil {
		b.timer = time.NewTimer(wsCallBackpressureTimeout)
	}
	return b.timer.C
}

func (b *wsBackpressureBudget) stop() {
	if b.timer != nil {
		b.timer.Stop()
	}
}

// waitSlot takes one token from sem, waiting at most until the shared budget
// expires. alive is false when the connection or its context is gone.
func (c *wsConn) waitSlot(ctx context.Context, sem chan struct{}, budget *wsBackpressureBudget) (admitted bool, alive bool) {
	select {
	case sem <- struct{}{}:
		return true, true
	default:
	}
	select {
	case sem <- struct{}{}:
		return true, true
	case <-c.closedCh:
		return false, false
	case <-ctx.Done():
		return false, false
	case <-budget.expired():
		return false, true
	}
}

// marshalWSOverloadError builds the reply to a WS message refused by the
// per-connection or server-wide call limit, without running any handler:
// -32005 with the exact request id for every call that would have run, and
// otherwise exactly what d.HandlePayload answers. In particular a batch that
// d rejects as a whole (empty, or more than d's configured call cap) gets d's
// own -32600 reply, byte for byte and after the same bounded scan, so the
// batch-size error is the same whether or not a slot was free (spec/08 §3.1,
// LUP-197).
func marshalWSOverloadError(d *Dispatcher, payload []byte) ([]byte, bool) {
	return d.rejectPayload(payload, ErrCodeLimitExceeded, wsOverloadMsg)
}

// globalCallGate returns the server-wide WS call semaphore, or nil when the
// connection has no server (unit tests).
func (c *wsConn) globalCallGate() chan struct{} {
	if c.server == nil {
		return nil
	}
	return c.server.callGate
}

// acquireCallSlot admits one WS call. It takes a per-connection slot
// (MaxWSCallsPerConn, P7-12) and then a server-wide slot
// (Config.MaxConcurrentWSRequests, LUP-205), both within one shared
// wsCallBackpressureTimeout window. The caller must already hold a response
// reservation, so admission never waits on a slow reader while holding a
// slot. When admitted, the caller holds both slots and returns them with
// releaseCallSlots once the call's goroutine is done. When not admitted, it
// holds neither.
func (c *wsConn) acquireCallSlot(ctx context.Context) (admitted bool, alive bool) {
	var budget wsBackpressureBudget
	defer budget.stop()

	if admitted, alive = c.waitSlot(ctx, c.callSem, &budget); !admitted {
		return false, alive
	}
	gate := c.globalCallGate()
	if gate == nil {
		return true, true
	}
	if admitted, alive = c.waitSlot(ctx, gate, &budget); !admitted {
		c.releaseConnCallSlot()
		return false, alive
	}
	return true, true
}

// releaseGlobalCallSlot returns the server-wide slot taken by acquireCallSlot.
func (c *wsConn) releaseGlobalCallSlot() {
	if gate := c.globalCallGate(); gate != nil {
		<-gate
	}
}

// releaseConnCallSlot returns the per-connection slot taken by acquireCallSlot.
func (c *wsConn) releaseConnCallSlot() {
	<-c.callSem
}

// releaseCallSlots returns both slots taken by a successful acquireCallSlot.
func (c *wsConn) releaseCallSlots() {
	c.releaseConnCallSlot()
	c.releaseGlobalCallSlot()
}

func (c *wsConn) callTimeout() time.Duration {
	if c.server != nil && c.server.cfg.RequestTimeout > 0 {
		return c.server.cfg.RequestTimeout
	}
	return DefaultRequestTimeout
}

// runCall executes one admitted call: it runs the handler(s) under a bounded
// per-request deadline and hands the reply to the writer through the call's
// response reservation, which never blocks, so it returns as soon as the
// handler does however slowly the client reads. The caller keeps the call's
// per-connection and server-wide slots until runCall returns, which bounds live
// call goroutines across all connections by MaxConcurrentWSRequests (LUP-205,
// LUP-65).
func (c *wsConn) runCall(ctx context.Context, payload []byte) {
	callCtx, cancel := context.WithTimeout(ctx, c.callTimeout())
	defer cancel()
	if resp, hasResp := c.dispatchCall(callCtx, payload); hasResp {
		c.sendReserved(resp)
	} else {
		c.releaseResponseSlot()
	}
}

// dispatchCall runs payload through the dispatcher. A handler panic never
// reaches it: the dispatcher recovers each call on its own and answers that
// call with -32000 "method handler crashed", as upstream go-zenon does, while
// the rest of a batch still runs (Dispatcher.invokeHandler). The recover here
// is only a safety net for a panic outside any handler, such as a result whose
// encoding panics, which upstream does not survive: it is logged, and the
// payload is answered with -32603 for every call that expects a reply, so the
// call's reply reservation is always settled and the node stays up.
func (c *wsConn) dispatchCall(ctx context.Context, payload []byte) (resp []byte, hasResp bool) {
	defer func() {
		if r := recover(); r != nil {
			logRecoveredPanic(c.panicLogger(), "WS RPC dispatch crashed outside a method handler", r, "conn", c.id)
			resp, hasResp = c.internalErrorReply(payload)
		}
	}()
	return c.dispatcher.HandlePayload(withWSConn(ctx, c), payload)
}

// internalErrorReply builds the -32603 reply to a payload whose dispatch
// panicked outside any handler. It runs no handler. If classifying the
// payload panics as well, there is nothing left to answer with: that is
// logged too, the call gets no reply and the connection is closed, so its
// client is not left waiting.
func (c *wsConn) internalErrorReply(payload []byte) (resp []byte, hasResp bool) {
	defer func() {
		if r := recover(); r != nil {
			logRecoveredPanic(c.panicLogger(), "WS RPC internal error reply crashed; closing connection", r, "conn", c.id)
			resp, hasResp = nil, false
			c.closeNow()
		}
	}()
	return c.dispatcher.rejectPayload(payload, ErrCodeInternalError, wsInternalErrorMsg)
}

// panicLogger returns the server's logger for recovered panics, or nil when
// there is none or the connection has no server (unit tests).
func (c *wsConn) panicLogger() common.Logger {
	if c.server == nil {
		return nil
	}
	return c.server.cfg.Logger
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	return writeWSFrame(c.conn, opcode, payload, false)
}

func (c *wsConn) closeWithCode(code uint16) {
	c.closeOnce.Do(func() {
		// Best-effort RFC 6455 close frame without blocking behind a stalled write.
		if c.writeMu.TryLock() {
			var buf [2]byte
			binary.BigEndian.PutUint16(buf[:], code)
			_ = c.conn.SetWriteDeadline(time.Now().Add(wsCloseWriteBudget))
			_ = writeWSFrame(c.conn, wsOpClose, buf[:], false)
			c.writeMu.Unlock()
		}
		close(c.closedCh)
		_ = c.conn.Close()
	})
}

// writeErrorAndClose writes a final JSON-RPC text frame (e.g. -32700 parse
// error) followed immediately by an RFC 6455 close frame under writeMu before
// closing the underlying connection (P7-39).
func (c *wsConn) writeErrorAndClose(errPayload []byte, code uint16) {
	c.closeOnce.Do(func() {
		c.writeMu.Lock()
		_ = c.conn.SetWriteDeadline(time.Now().Add(wsCloseWriteBudget))
		_ = writeWSFrame(c.conn, wsOpText, errPayload, false)
		var buf [2]byte
		binary.BigEndian.PutUint16(buf[:], code)
		_ = c.conn.SetWriteDeadline(time.Now().Add(wsCloseWriteBudget))
		_ = writeWSFrame(c.conn, wsOpClose, buf[:], false)
		c.writeMu.Unlock()
		close(c.closedCh)
		_ = c.conn.Close()
	})
}

func (c *wsConn) closeNow() {
	c.closeOnce.Do(func() {
		close(c.closedCh)
		_ = c.conn.Close()
	})
}

// WSServer serves Zenon JSON-RPC 2.0 and ledger.subscribe over pure-stdlib
// RFC 6455 WebSockets (spec/08 §3.1, OWNERSHIP.tsv).
type WSServer struct {
	cfg        Config
	dispatcher *Dispatcher
	subs       *SubscriptionManager
	lc         *rpcLifecycle
	callGate   chan struct{} // WS call goroutines across all conns (MaxConcurrentWSRequests, LUP-205); held from admission until runCall returns
	nextConnID atomic.Uint64

	mu       sync.Mutex
	listener net.Listener
	ipLimit  *wsIPLimitListener // nil unless MaxWSConnectionsPerIP > 0
	srv      *http.Server
	tg       *common.TaskGroup
	addr     string
	conns    map[uint64]*wsConn
	// stopDone is closed once the Stop that shut down the running server has
	// joined every goroutine of its TaskGroup, so every concurrent Stop
	// caller can wait for that, not only the first.
	stopDone chan struct{}

	// listenerHook, when set (tests only), wraps the raw TCP listener before
	// the per-IP and global limits, e.g. to model distinct peer IPs over
	// loopback.
	listenerHook func(net.Listener) net.Listener
	// ipLimitHook, when set (tests only), sees the per-IP listener before
	// the server starts accepting.
	ipLimitHook func(*wsIPLimitListener)
	// requestReadTimeout, when set (tests only), replaces HTTPReadTimeout as
	// the bound on reading an upgrade request.
	requestReadTimeout time.Duration
}

// NewWSServer constructs a pure-stdlib RFC 6455 WSServer.
func NewWSServer(cfg Config, dispatcher *Dispatcher, subs *SubscriptionManager) *WSServer {
	cfg = cfg.withDefaults()
	return &WSServer{
		cfg:        cfg,
		dispatcher: dispatcher,
		subs:       subs,
		lc:         newRPCLifecycle(),
		callGate:   make(chan struct{}, cfg.MaxConcurrentWSRequests),
		conns:      make(map[uint64]*wsConn, 32),
	}
}

func (s *WSServer) attachLifecycle(lc *rpcLifecycle) {
	if lc == nil {
		return
	}
	if s.lc != nil && s.lc != lc {
		s.lc.cancel()
	}
	s.lc = lc
}

// Addr returns the bound TCP address (host:port) after Start().
func (s *WSServer) Addr() string {
	s.mu.Lock()
	a := s.addr
	s.mu.Unlock()
	return a
}

// ActiveConnections returns the number of currently active WebSocket connections.
func (s *WSServer) ActiveConnections() int {
	s.mu.Lock()
	n := len(s.conns)
	s.mu.Unlock()
	return n
}

// Start binds TCP on WSHost:WSPort and serves RFC 6455 upgrades under common.TaskGroup.
func (s *WSServer) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv != nil {
		return nil
	}
	listenAddr := net.JoinHostPort(s.cfg.WSHost, fmt.Sprintf("%d", s.cfg.WSPort))
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	tg := common.NewTaskGroup(ctx)

	var base net.Listener = ln
	if s.listenerHook != nil {
		base = s.listenerHook(base)
	}
	// #70 / LUP-209: MaxWSConnectionsPerIP is enforced on accepted TCP
	// connections, by one listener that also enforces MaxWSConnections, so
	// one IP's slow or idle pre-upgrade sockets can neither exceed its own
	// cap nor hold the global slots other IPs need, and the sockets kept
	// open to answer refused connections count against MaxWSConnections.
	// Zero (the default) disables it.
	var limited net.Listener
	var ipLimit *wsIPLimitListener
	if s.cfg.MaxWSConnectionsPerIP > 0 {
		ipLimit = newWSIPLimitListener(base, s.cfg.MaxWSConnections, s.cfg.MaxWSConnectionsPerIP, tg.Go)
		if s.ipLimitHook != nil {
			s.ipLimitHook(ipLimit)
		}
		limited = ipLimit
	} else {
		limited = newLimitListener(base, s.cfg.MaxWSConnections)
	}
	readTimeout := HTTPReadTimeout
	if s.requestReadTimeout > 0 {
		readTimeout = s.requestReadTimeout
	}
	srv := &http.Server{
		Handler:     http.HandlerFunc(s.handleUpgrade),
		BaseContext: func(net.Listener) context.Context { return s.lc.ctx },
		// #70 / LUP-209: the whole request, body included, must arrive
		// within readTimeout, not only its headers. net/http clears this
		// deadline when the upgrade hijacks the connection, and the
		// WebSocket then sets its own.
		ReadHeaderTimeout: readTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       HTTPIdleTimeout,
		MaxHeaderBytes:    1 << 20,
	}
	// #70 / LUP-209: the WebSocket port serves one request per TCP
	// connection. A request that is refused (400/403/405/429/503) or is not an
	// upgrade closes its connection as soon as the reply is written instead of
	// idling in keep-alive for IdleTimeout while it holds a listener slot.
	srv.SetKeepAlivesEnabled(false)

	tg.Go(func(_ context.Context) {
		_ = srv.Serve(limited)
	})

	s.listener = limited
	s.ipLimit = ipLimit
	s.srv = srv
	s.tg = tg
	s.stopDone = nil
	s.addr = ln.Addr().String()
	return nil
}

// Stop gracefully closes the WebSocket listener, cancels active RPC handler
// contexts, sends RFC 6455 Going Away close frames to active clients, removes
// all subscriptions, and waits for every connection and RPC handler to exit
// cleanly. Idempotent (P7-24). Concurrent callers all return only once the
// server's goroutines, per-IP refusals included, have exited.
func (s *WSServer) Stop() error {
	s.lc.beginStop()
	err := s.stopNoWait()
	s.lc.wait()
	return err
}

func (s *WSServer) stopNoWait() error {
	s.mu.Lock()
	srv := s.srv
	tg := s.tg
	if srv == nil {
		// Not running, or another caller is stopping it: wait for that
		// caller to finish, if any.
		done := s.stopDone
		s.mu.Unlock()
		if done != nil {
			<-done
		}
		return nil
	}
	done := make(chan struct{})
	s.stopDone = done
	defer close(done)
	s.srv = nil
	s.tg = nil
	s.listener = nil
	s.ipLimit = nil
	active := make([]*wsConn, 0, len(s.conns))
	for _, c := range s.conns {
		active = append(active, c)
	}
	s.mu.Unlock()

	var err error
	if srv != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), httpGracefulShutdownTimeout)
		err = srv.Shutdown(shutCtx)
		cancel()
		if err != nil {
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			} else if errors.Is(err, context.DeadlineExceeded) {
				closeErr := srv.Close()
				if closeErr != nil && !errors.Is(closeErr, http.ErrServerClosed) && !errors.Is(closeErr, net.ErrClosed) {
					err = closeErr
				} else {
					err = nil
				}
			} else {
				_ = srv.Close()
			}
		}
	}
	for _, c := range active {
		c.closeWithCode(wsCloseGoingAway)
	}
	if tg != nil {
		tg.Stop()
	}
	return err
}

func (s *WSServer) idleReadTimeout() time.Duration {
	ping := s.cfg.WSPingInterval
	if ping <= 0 {
		ping = WSPingInterval
	}
	grace := min(ping, wsReadGrace)
	return 2*ping + grace
}

func (s *WSServer) frameBodyTimeout() time.Duration {
	if s.cfg.WSFrameReadTimeout > 0 {
		return s.cfg.WSFrameReadTimeout
	}
	return min(WSFrameReadTimeout, s.idleReadTimeout())
}

// isDefaultAllowedWSOrigin enforces the P7-26 default WSOrigins policy when
// WSOrigins is empty/absent: allow ONLY http://localhost[:port] or
// http://<os.Hostname()>[:port] (case-insensitive host). Rejects https,
// literal IPs (127.0.0.1, [::1]), Origin == r.Host (DNS rebinding), and
// external origins.
func isDefaultAllowedWSOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Host == "" {
		return false
	}
	if u.Scheme != "http" {
		return false
	}
	host := u.Host
	if strings.HasPrefix(host, "[") {
		return false
	}
	if strings.Contains(host, ":") {
		h, portStr, err := net.SplitHostPort(host)
		if err != nil || !isValidPort(portStr) {
			return false
		}
		host = h
	}
	if host == "" || net.ParseIP(host) != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if hn, err := os.Hostname(); err == nil && hn != "" && strings.EqualFold(host, hn) {
		return true
	}
	return false
}

func isValidPort(portStr string) bool {
	if portStr == "" {
		return false
	}
	p, err := strconv.Atoi(portStr)
	return err == nil && p >= 1 && p <= 65535
}

// splitHostPortWithScheme splits host[:port] from a URL authority (scheme://...),
// preserving explicit ports (without stripping :80 or :443), supporting bracketed
// IPv6 literals, lowercasing host, and rejecting whitespace or URL delimiters.
func splitHostPortWithScheme(hostport string) (host, port string, ok bool) {
	if hostport == "" || strings.TrimSpace(hostport) != hostport {
		return "", "", false
	}
	if strings.ContainsAny(hostport, " \t\r\n/?#@") {
		return "", "", false
	}
	if strings.HasPrefix(hostport, "[") {
		if strings.HasSuffix(hostport, "]") {
			host = hostport[1 : len(hostport)-1]
		} else {
			h, p, err := net.SplitHostPort(hostport)
			if err != nil || !isValidPort(p) {
				return "", "", false
			}
			host = h
			port = p
		}
	} else if strings.Contains(hostport, ":") {
		h, p, err := net.SplitHostPort(hostport)
		if err != nil || !isValidPort(p) {
			return "", "", false
		}
		host = h
		port = p
	} else {
		host = hostport
	}
	if host == "" {
		return "", "", false
	}
	return strings.ToLower(host), port, true
}

// splitBareRuleHostPort splits a scheme-less WSOrigins rule (e.g. "app.example.com",
// "App.Example.Com", "localhost:3000", "null") preserving exact host case and
// rejecting bracketed IPv6 literals such as "[::1]" (P7-47).
func splitBareRuleHostPort(hostport string) (host, port string, ok bool) {
	if hostport == "" || strings.TrimSpace(hostport) != hostport {
		return "", "", false
	}
	if strings.ContainsAny(hostport, " \t\r\n/?#@[]") {
		return "", "", false
	}
	if strings.Contains(hostport, ":") {
		h, p, err := net.SplitHostPort(hostport)
		if err != nil || !isValidPort(p) {
			return "", "", false
		}
		host = h
		port = p
	} else {
		host = hostport
	}
	if host == "" {
		return "", "", false
	}
	return host, port, true
}

// parseIncomingWSOrigin parses an incoming Origin header (with or without scheme,
// tolerating trailing '/' or path/query), lowercasing scheme and host while
// preserving any explicit port (P7-38, P7-47).
func parseIncomingWSOrigin(origin string) (scheme, host, port string, ok bool) {
	if origin == "" || strings.TrimSpace(origin) != origin {
		return "", "", "", false
	}
	if strings.Contains(origin, "://") {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil {
			return "", "", "", false
		}
		host, port, ok = splitHostPortWithScheme(u.Host)
		if !ok {
			return "", "", "", false
		}
		return strings.ToLower(u.Scheme), host, port, true
	}
	// Scheme-less incoming Origin (e.g. "app.example.com", "app.example.com/path", "null").
	authority := origin
	if cut := strings.IndexAny(authority, "/?#"); cut >= 0 {
		authority = authority[:cut]
	}
	host, port, ok = splitBareRuleHostPort(authority)
	if !ok {
		return "", "", "", false
	}
	return "", strings.ToLower(host), port, true
}

func hasNonEmptyWSOriginRule(origins []string) bool {
	for _, o := range origins {
		if o != "" {
			return true
		}
	}
	return false
}

// matchExplicitWSOriginRule matches a parsed incoming Origin against one
// explicit WSOrigins rule (P7-38, P7-47):
//   - Whitespace around rules is NOT trimmed (padded rules never match).
//   - Rules with a scheme ("https://app.example.com/foo?x=1") strip any
//     path/query/fragment and compare scheme+host case-insensitively.
//   - Scheme-less rules ("app.example.com", "App.Example.Com", "localhost:3000",
//     "null") keep exact case-sensitive host matching (not lowercased) and
//     reject bracketed IPv6 rules like "[::1]".
//   - Port-less rules match ANY port; rules with an explicit port require that
//     exact explicit port.
func matchExplicitWSOriginRule(rule, origScheme, origHost, origPort string) bool {
	if rule == "" || strings.TrimSpace(rule) != rule || strings.EqualFold(rule, "none") {
		return false
	}
	if strings.Contains(rule, "://") {
		u, err := url.Parse(rule)
		if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil {
			return false
		}
		ruleHost, rulePort, ok := splitHostPortWithScheme(u.Host)
		if !ok {
			return false
		}
		if !strings.EqualFold(u.Scheme, origScheme) || ruleHost != origHost {
			return false
		}
		if rulePort != "" {
			return origPort == rulePort
		}
		return true
	}
	rule = strings.TrimSuffix(rule, "/")
	if rule == "" {
		return false
	}
	ruleHost, rulePort, ok := splitBareRuleHostPort(rule)
	if !ok {
		return false
	}
	if ruleHost != origHost {
		return false
	}
	if rulePort != "" {
		return origPort == rulePort
	}
	return true
}

func (s *WSServer) isAllowedRequestOrigin(h http.Header) bool {
	vals := h.Values("Origin")
	if len(vals) == 0 {
		// P7-43: completely absent Origin header (non-browser SDKs/CLI clients)
		// is ALWAYS accepted under any WSOrigins policy.
		return true
	}
	return s.isAllowedOrigin(vals[0])
}

func (s *WSServer) isAllowedOrigin(origin string) bool {
	// Default WSOrigins policy when WSOrigins is empty or contains only empty
	// strings (P7-26, P7-47): allow ONLY "", http://localhost[:port], and
	// http://<os.Hostname()>[:port]; reject all DNS-rebinding vectors.
	if !hasNonEmptyWSOriginRule(s.cfg.WSOrigins) {
		if origin == "" {
			return true
		}
		trimmedOrigin := strings.TrimSpace(origin)
		if trimmedOrigin == "" {
			return false
		}
		return isDefaultAllowedWSOrigin(trimmedOrigin)
	}
	// Explicit non-empty WSOrigins (P7-38, P7-43, P7-47): exact "*" allows every
	// origin (including present-but-empty Origin:).
	for _, allowed := range s.cfg.WSOrigins {
		if allowed == "*" {
			return true
		}
	}
	// Without "*", present-but-empty Origin: MUST be rejected.
	origScheme, origHost, origPort, ok := parseIncomingWSOrigin(origin)
	if !ok {
		return false
	}
	for _, allowed := range s.cfg.WSOrigins {
		if matchExplicitWSOriginRule(allowed, origScheme, origHost, origPort) {
			return true
		}
	}
	return false
}

func (s *WSServer) handleUpgrade(w http.ResponseWriter, r *http.Request) {
	// #70 / LUP-209: after every reply that is not an upgrade, net/http
	// drains up to 256 KiB of an unread request body before closing the
	// connection, and only ReadTimeout bounds that read. Expire the read
	// deadline instead, so a client that declares a body and never sends it
	// gets its reply and loses the connection (after net/http's short
	// reset-avoidance pause) without holding a MaxWSConnections or per-IP
	// slot. A hijacked connection belongs to the WebSocket and is left alone.
	hijacked := false
	defer func() {
		if !hijacked {
			_ = http.NewResponseController(w).SetReadDeadline(time.Now())
		}
	}()
	if !s.lc.tryEnter() {
		http.Error(w, "websocket server shutting down", http.StatusServiceUnavailable)
		return
	}
	transferred := false
	defer func() {
		if !transferred {
			s.lc.leave()
		}
	}()

	// P7-33: upgrade request on non-root path -> HTTP 200 without upgrading.
	if r.URL.Path != "/" && r.URL.Path != "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.isAllowedRequestOrigin(r.Header) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if !headerContainsToken(r.Header.Get("Connection"), "upgrade") ||
		!strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") ||
		strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) != "13" {
		http.Error(w, "invalid websocket upgrade request", http.StatusBadRequest)
		return
	}
	wsKey := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if wsKey == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return
	}

	// MaxWSConnectionsPerIP (spec/08 §3.1, HTTP 429) is enforced by
	// wsIPLimitListener when the TCP connection is accepted, before any of
	// this request was read (#70, LUP-209). This connection already holds its
	// IP's slot, and keeps it after the hijack until the WebSocket closes.
	s.mu.Lock()
	stopping := s.tg == nil
	s.mu.Unlock()
	if stopping {
		http.Error(w, "websocket server shutting down", http.StatusServiceUnavailable)
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket hijacking unsupported", http.StatusInternalServerError)
		return
	}
	netConn, bufrw, err := hj.Hijack()
	if err != nil {
		return
	}
	hijacked = true

	acceptKey := computeWSAcceptKey(wsKey)
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + acceptKey + "\r\n\r\n"
	_ = netConn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	if _, err := bufrw.WriteString(resp); err != nil {
		_ = netConn.Close()
		return
	}
	if err := bufrw.Flush(); err != nil {
		_ = netConn.Close()
		return
	}
	_ = netConn.SetWriteDeadline(time.Time{})
	_ = netConn.SetReadDeadline(time.Now().Add(s.idleReadTimeout()))

	connID := s.nextConnID.Add(1)
	wc := &wsConn{
		id:         connID,
		remoteIP:   wsPeerIP(netConn.RemoteAddr()).String(),
		conn:       netConn,
		br:         bufrw.Reader,
		respCh:     make(chan []byte, wsOutboundQueueCap),
		respSlots:  make(chan struct{}, wsOutboundQueueCap),
		subCh:      make(chan []byte, wsOutboundQueueCap),
		callSem:    make(chan struct{}, MaxWSCallsPerConn),
		closedCh:   make(chan struct{}),
		server:     s,
		dispatcher: s.dispatcher,
		subs:       s.subs,
	}

	s.mu.Lock()
	if s.tg == nil {
		s.mu.Unlock()
		_ = netConn.Close()
		return
	}
	s.conns[connID] = wc
	started := s.tg.Go(func(srvCtx context.Context) {
		defer func() {
			wc.closeNow()
			s.subs.RemoveConnection(connID)
			s.mu.Lock()
			delete(s.conns, connID)
			s.mu.Unlock()
			s.lc.leave()
		}()
		s.serveConn(srvCtx, wc)
	})
	if !started {
		delete(s.conns, connID)
	}
	s.mu.Unlock()
	if started {
		transferred = true
	} else {
		_ = netConn.Close()
	}
}

func (s *WSServer) serveConn(srvCtx context.Context, wc *wsConn) {
	connCtx, cancelConn := s.lc.deriveContext(srvCtx)
	defer cancelConn()
	connTG := common.NewTaskGroup(connCtx)
	defer connTG.Stop()

	// Dedicated writer + 60s ping loop owned by connTG.
	connTG.Go(func(ctx context.Context) {
		pingTicker := time.NewTicker(s.cfg.WSPingInterval)
		defer pingTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				wc.closeWithCode(wsCloseGoingAway)
				return
			case <-wc.closedCh:
				return
			case msg := <-wc.respCh:
				wc.releaseResponseSlot()
				if err := wc.writeFrame(wsOpText, msg); err != nil {
					wc.closeNow()
					return
				}
			case msg := <-wc.subCh:
				if err := wc.writeFrame(wsOpText, msg); err != nil {
					wc.closeNow()
					return
				}
			case <-pingTicker.C:
				if err := wc.writeFrame(wsOpPing, nil); err != nil {
					wc.closeNow()
					return
				}
			}
		}
	})

	// Read loop: handles RFC 6455 framing, fragmentation, ping/pong/close, 15 MiB cap,
	// rolling idle/pong & 30s frame-body deadlines, and bounded 64-concurrent-calls dispatch!
	idleTimeout := s.idleReadTimeout()
	frameTimeout := s.frameBodyTimeout()
	setHeaderDeadline := func() {
		_ = wc.conn.SetReadDeadline(time.Now().Add(idleTimeout))
	}
	setBodyDeadline := func() {
		_ = wc.conn.SetReadDeadline(time.Now().Add(frameTimeout))
	}

	callCtx := withWSConn(connTG.Context(), wc)
	for {
		op, payload, err := readWSMessageWithDeadlines(wc.br, MaxWSFrameSize, setHeaderDeadline, setBodyDeadline, func(ctrlOp byte, ctrlPayload []byte) error {
			switch ctrlOp {
			case wsOpPing:
				return wc.writeFrame(wsOpPong, ctrlPayload)
			case wsOpPong:
				return nil
			case wsOpClose:
				wc.closeWithCode(wsCloseNormal)
				return io.EOF
			default:
				return nil
			}
		})
		if err != nil {
			if errors.Is(err, errWSFrameTooBig) {
				wc.closeWithCode(wsCloseTooBig)
			} else if errors.Is(err, errWSProtocolError) {
				wc.closeWithCode(wsCloseProtoError)
			} else {
				wc.closeNow()
			}
			return
		}
		if op != wsOpText && op != wsOpBinary {
			continue
		}

		// P7-33, P7-39, P7-45:
		// - Empty/whitespace-only frame -> close silently.
		// - Truncated / unexpected-EOF JSON frame ({, [, {"a":, "abc, 1e, ...) ->
		//   drop/close silently with NO reply.
		// - Syntactically invalid non-truncated JSON frame (BOM, trailing comma,
		//   xxx, etc.) -> send -32700 parse-error frame AND THEN close cleanly.
		// - Valid leading JSON token (including "01" -> leading 0) -> dispatch to
		//   HandlePayload (which returns -32600 for non-object/non-array and keeps
		//   the WS connection open).
		trimmed := bytes.TrimSpace(payload)
		if len(trimmed) == 0 {
			wc.closeWithCode(wsCloseNormal)
			return
		}
		if _, err := extractFirstJSONValue(trimmed, jsonx.MaxDescendantDepth); err != nil {
			if !errors.Is(err, jsonx.ErrMaxDepthExceeded) && isTruncatedJSON(trimmed) {
				wc.closeWithCode(wsCloseNormal)
				return
			}
			parseErr := MarshalErrorResponse(nil, ErrCodeParseError, fmt.Sprintf("parse error: %v", err))
			wc.writeErrorAndClose(parseErr, wsCloseNormal)
			return
		}

		// LUP-205: reserve room for this payload's reply first. A client
		// that stops reading blocks here holding no call slot and no worker.
		if !wc.reserveResponseSlot(callCtx) {
			return
		}
		// Enforce 64 concurrent calls/connection (P7-12) and
		// MaxConcurrentWSRequests across all connections (LUP-205) with
		// bounded backpressure; overload -> -32005 for each call that would
		// have run, classified exactly as HandlePayload would.
		admitted, alive := wc.acquireCallSlot(callCtx)
		if !alive {
			wc.releaseResponseSlot()
			return
		}
		if !admitted {
			if errBytes, hasResp := marshalWSOverloadError(wc.dispatcher, payload); hasResp {
				wc.sendReserved(errBytes)
			} else {
				wc.releaseResponseSlot()
			}
			continue
		}
		reqPayload := payload
		if !connTG.Go(func(ctx context.Context) {
			defer wc.releaseCallSlots()
			wc.runCall(ctx, reqPayload)
		}) {
			wc.releaseCallSlots()
			wc.releaseResponseSlot()
			return
		}
		if callCtx.Err() != nil {
			return
		}
	}
}

// isTruncatedJSON reports whether a failed JSON frame failed due to truncation /
// unexpected EOF rather than a non-EOF syntax error (P7-45).
func isTruncatedJSON(trimmed []byte) bool {
	var raw json.RawMessage
	err := json.NewDecoder(bytes.NewReader(trimmed)).Decode(&raw)
	if err == nil {
		return false
	}
	return errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		strings.Contains(err.Error(), "unexpected end of JSON input")
}

// -----------------------------------------------------------------------------
// Pure-Stdlib RFC 6455 Wire Frame Codec (client & server reusable)
// -----------------------------------------------------------------------------

var (
	errWSFrameTooBig   = errors.New("rpc/ws: frame exceeds 15 MiB max size")
	errWSProtocolError = errors.New("rpc/ws: protocol violation")
)

func computeWSAcceptKey(clientKey string) string {
	sum := sha1.Sum([]byte(clientKey + wsMagicGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func headerContainsToken(header, token string) bool {
	for _, part := range strings.Split(header, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

// writeWSFrame writes one RFC 6455 frame. Server frames set masked=false;
// client frames set masked=true with a fresh 4-byte random masking key.
func writeWSFrame(w io.Writer, opcode byte, payload []byte, masked bool) error {
	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0f) // FIN=1
	n := len(payload)
	idx := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 0xffff:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		idx = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		idx = 10
	}
	var maskKey [4]byte
	if masked {
		hdr[1] |= 0x80
		if _, err := rand.Read(maskKey[:]); err != nil {
			return err
		}
		copy(hdr[idx:idx+4], maskKey[:])
		idx += 4
	}
	if _, err := w.Write(hdr[:idx]); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	if !masked {
		_, err := w.Write(payload)
		return err
	}
	maskedBuf := make([]byte, n)
	for i := 0; i < n; i++ {
		maskedBuf[i] = payload[i] ^ maskKey[i&3]
	}
	_, err := w.Write(maskedBuf)
	return err
}

// readWSMessage reads a complete (possibly fragmented) client->server RFC 6455
// message enforcing client masking and maxSize (15 MiB).
func readWSMessage(r io.Reader, maxSize int, onControl func(op byte, payload []byte) error) (byte, []byte, error) {
	return readWSMessageMode(r, maxSize, true, nil, nil, onControl)
}

func readWSMessageWithDeadlines(
	r io.Reader,
	maxSize int,
	beforeHeader func(),
	afterHeader func(),
	onControl func(op byte, payload []byte) error,
) (byte, []byte, error) {
	return readWSMessageMode(r, maxSize, true, beforeHeader, afterHeader, onControl)
}

// readWSPayloadBounded reads exactly total bytes from r starting with at most
// wsInitialChunkBytes (64 KiB) and doubling only after each buffer fills, so an
// oversized 14-byte header declaring 15 MiB with 0 body bytes allocates <= 64 KiB.
func readWSPayloadBounded(r io.Reader, total int) ([]byte, error) {
	if total <= 0 {
		return nil, nil
	}
	initCap := min(total, wsInitialChunkBytes)
	buf := make([]byte, initCap)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	read := initCap
	for read < total {
		nextCap := min(len(buf)*2, total)
		grown := make([]byte, nextCap)
		copy(grown, buf)
		buf = grown
		if _, err := io.ReadFull(r, buf[read:nextCap]); err != nil {
			return nil, err
		}
		read = nextCap
	}
	return buf, nil
}

func readWSMessageMode(
	r io.Reader,
	maxSize int,
	requireMask bool,
	beforeHeader func(),
	afterHeader func(),
	onControl func(op byte, payload []byte) error,
) (byte, []byte, error) {
	var (
		msgOp      byte
		msgBuf     []byte
		inFragment bool
	)
	for {
		if beforeHeader != nil {
			beforeHeader()
		}
		var hdr [2]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return 0, nil, err
		}
		if afterHeader != nil {
			afterHeader()
		}
		fin := (hdr[0] & 0x80) != 0
		rsv := hdr[0] & 0x70
		opcode := hdr[0] & 0x0f
		masked := (hdr[1] & 0x80) != 0
		if rsv != 0 {
			return 0, nil, errWSProtocolError
		}
		if requireMask && !masked {
			return 0, nil, errWSProtocolError
		}

		payloadLen := uint64(hdr[1] & 0x7f)
		switch payloadLen {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(r, ext[:]); err != nil {
				return 0, nil, err
			}
			payloadLen = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(r, ext[:]); err != nil {
				return 0, nil, err
			}
			if ext[0]&0x80 != 0 {
				return 0, nil, errWSProtocolError
			}
			payloadLen = binary.BigEndian.Uint64(ext[:])
		}

		isControl := opcode >= 0x8
		if isControl {
			if !fin || payloadLen > 125 {
				return 0, nil, errWSProtocolError
			}
		} else {
			if payloadLen > uint64(maxSize) || uint64(len(msgBuf))+payloadLen > uint64(maxSize) {
				return 0, nil, errWSFrameTooBig
			}
		}

		var maskKey [4]byte
		if masked {
			if _, err := io.ReadFull(r, maskKey[:]); err != nil {
				return 0, nil, err
			}
		}

		var data []byte
		if payloadLen > 0 {
			var err error
			data, err = readWSPayloadBounded(r, int(payloadLen))
			if err != nil {
				return 0, nil, err
			}
			if masked {
				for i := range data {
					data[i] ^= maskKey[i&3]
				}
			}
		}

		if isControl {
			if onControl != nil {
				if err := onControl(opcode, data); err != nil {
					return 0, nil, err
				}
			}
			continue
		}

		switch opcode {
		case wsOpText, wsOpBinary:
			if inFragment {
				return 0, nil, errWSProtocolError
			}
			if fin {
				return opcode, data, nil
			}
			msgOp = opcode
			msgBuf = append(msgBuf[:0], data...)
			inFragment = true

		case wsOpContinuation:
			if !inFragment {
				return 0, nil, errWSProtocolError
			}
			msgBuf = append(msgBuf, data...)
			if fin {
				return msgOp, msgBuf, nil
			}

		default:
			return 0, nil, errWSProtocolError
		}
	}
}
