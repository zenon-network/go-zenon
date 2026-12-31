package libp2p

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

type libp2pPeer struct {
	stream        network.Stream
	peerID        peer.ID
	id            p2p.NodeID
	name          string
	remoteAddr    string
	listenPort    uint16
	inbound       bool
	origin        string
	countedOrigin bool
	admittedAt    time.Time
	clock         common.Clock
	canCloseConn  func() bool
	caps          []p2p.Cap
	protocols     []p2p.Protocol

	writeMu       sync.Mutex
	tg            *common.TaskGroup
	writeCh       chan p2p.Msg
	readCh        chan queuedReadMsg
	readBudget    *readByteBudget
	done          chan struct{}
	discOnce      sync.Once
	discReason    atomic.Uint32
	disconnecting atomic.Bool
	superseded    atomic.Bool
}

func newLibp2pPeer(
	parent context.Context,
	stream network.Stream,
	pid peer.ID,
	hs p2p.ProtoHandshake,
	remoteAddr string,
	inbound bool,
	origin string,
	protocols []p2p.Protocol,
) *libp2pPeer {
	var listenPort uint16
	if hs.ListenPort <= 0xffff {
		listenPort = uint16(hs.ListenPort)
	}
	lp := &libp2pPeer{
		stream:     stream,
		peerID:     pid,
		id:         hs.ID,
		name:       hs.Name,
		remoteAddr: remoteAddr,
		listenPort: listenPort,
		inbound:    inbound,
		origin:     origin,
		caps:       append([]p2p.Cap(nil), hs.Caps...),
		protocols:  protocols,
		tg:         common.NewTaskGroup(parent),
		writeCh:    make(chan p2p.Msg, libp2pWriteQueueSize),
		readCh:     make(chan queuedReadMsg, libp2pReadQueueSize),
		readBudget: newReadByteBudget(libp2pReadQueueByteCap),
		done:       make(chan struct{}),
	}
	lp.discReason.Store(uint32(p2p.DiscRequested))
	return lp
}

func (p *libp2pPeer) ID() p2p.NodeID     { return p.id }
func (p *libp2pPeer) Name() string       { return p.name }
func (p *libp2pPeer) RemoteAddr() string { return p.remoteAddr }
func (p *libp2pPeer) Inbound() bool      { return p.inbound }
func (p *libp2pPeer) Legacy() bool       { return false }

func (p *libp2pPeer) info() p2p.PeerInfo {
	return p2p.PeerInfo{
		ID:         p.id,
		Name:       p.name,
		RemoteAddr: p.remoteAddr,
		ListenPort: p.listenPort,
		Inbound:    p.inbound,
		Caps:       append([]p2p.Cap(nil), p.caps...),
	}
}

func (p *libp2pPeer) isDisconnectingBadPeer() bool {
	return p.disconnecting.Load() && isBadPeerDiscReason(p2p.DiscReason(p.discReason.Load()))
}

func (p *libp2pPeer) writeRawWithTimeout(msg p2p.Msg, timeout time.Duration) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_ = p.stream.SetWriteDeadline(time.Now().Add(timeout))
	return WriteStreamFrame(p.stream, msg, p2p.MaxMsgSize)
}

func (p *libp2pPeer) writeRaw(msg p2p.Msg) error {
	return p.writeRawWithTimeout(msg, StreamWriteTimeout)
}

func (p *libp2pPeer) shouldCloseConn(reason p2p.DiscReason) bool {
	if p.superseded.Load() || reason == p2p.DiscAlreadyConnected {
		return false
	}
	// During the simultaneous-dial grace window, a stream-level EOF/reset
	// (DiscNetworkError) may come from the remote retiring our losing duplicate
	// stream while the winning stream rides the same Yamux connection; preserve
	// the underlying connection.
	if reason == p2p.DiscNetworkError && p.clock != nil {
		age := p.clock.Now().Sub(p.admittedAt)
		if age >= 0 && age <= simultaneousDialWindow {
			return false
		}
	}
	if p.canCloseConn != nil {
		return p.canCloseConn()
	}
	return true
}

// closeStreamOnly tears down only this peer's stream without closing the
// underlying libp2p connection, used when retiring the losing stream of a
// simultaneous dial that may share a Yamux connection with the winning stream.
// Best-effort writes the disconnect frame and closes the write half when
// writeMu is uncontended, then calls CloseRead (local-only, no wire RST) so
// readLoop exits promptly while preserving the disconnect frame and shared
// connection. When writeMu is held by an in-flight write, falls back to a
// stream-only Reset so writeLoop cannot stall replacement admission.
func (p *libp2pPeer) closeStreamOnly(reason p2p.DiscReason) {
	p.discOnce.Do(func() {
		p.discReason.Store(uint32(reason))
		p.disconnecting.Store(true)
		if p.writeMu.TryLock() {
			writeStreamDisc(p.stream, reason, discWriteTimeout)
			_ = p.stream.CloseWrite()
			p.writeMu.Unlock()
			p.tg.Cancel()
			_ = p.stream.CloseRead()
		} else {
			p.tg.Cancel()
			_ = p.stream.Reset()
		}
	})
}

func (p *libp2pPeer) Disconnect(reason p2p.DiscReason) {
	p.discOnce.Do(func() {
		p.discReason.Store(uint32(reason))
		p.disconnecting.Store(true)
		p.tg.Cancel()
		// Non-blocking best-effort disconnect frame: skips if writeLoop is already blocked
		// holding writeMu so Disconnect/Stop never stalls behind a 20s stream write.
		if p.writeMu.TryLock() {
			writeStreamDisc(p.stream, reason, discWriteTimeout)
			p.writeMu.Unlock()
		}
		_ = p.stream.Reset()
		if p.shouldCloseConn(reason) {
			if conn := p.stream.Conn(); conn != nil {
				_ = conn.Close()
			}
		}
	})
}

func (p *libp2pPeer) WriteMsg(msg p2p.Msg) error {
	if uint64(len(msg.Payload)) > uint64(p2p.MaxMsgSize) {
		return p2p.ErrMsgTooLarge
	}
	select {
	case p.writeCh <- msg:
		return nil
	case <-p.tg.Context().Done():
		return p2p.ErrServerStopped
	}
}

func (p *libp2pPeer) ReadMsg() (p2p.Msg, error) {
	select {
	case q := <-p.readCh:
		p.readBudget.release(q.reserved)
		return q.msg, nil
	case <-p.tg.Context().Done():
		return p2p.Msg{}, p2p.ErrServerStopped
	}
}

// drainReadQueue drops every message still queued in readCh and returns its
// byte reservation. run calls it after the task group has stopped, when
// readLoop can no longer enqueue.
func (p *libp2pPeer) drainReadQueue() {
	for {
		select {
		case q := <-p.readCh:
			p.readBudget.release(q.reserved)
		default:
			return
		}
	}
}

func (p *libp2pPeer) run() {
	p.tg.Go(p.readLoop)
	p.tg.Go(p.writeLoop)
	p.tg.Go(p.pingLoop)

	for _, proto := range p.protocols {
		pr := proto
		if pr.Run == nil {
			continue
		}
		p.tg.Go(func(context.Context) {
			err := pr.Run(p, p)
			reason := p2p.DiscSubprotocolError
			var dr p2p.DiscReason
			if err == nil {
				reason = p2p.DiscRequested
			} else if errors.As(err, &dr) {
				reason = dr
			}
			p.Disconnect(reason)
		})
	}

	<-p.tg.Context().Done()
	if p.superseded.Load() {
		_ = p.stream.CloseRead()
	} else {
		_ = p.stream.Reset()
	}
	p.tg.Stop()
	if p.superseded.Load() {
		p.writeMu.Lock()
		_ = p.stream.CloseWrite()
		p.writeMu.Unlock()
	}
	p.drainReadQueue()
}

func (p *libp2pPeer) readLoop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		// Each frame gets StreamReadTimeout of remote-attributable time for
		// its header and payload together.
		deadline := time.Now().Add(StreamReadTimeout)
		_ = p.stream.SetReadDeadline(deadline)
		code, plen, err := readStreamFrameHeader(p.stream, p2p.MaxMsgSize)
		if err != nil {
			p.Disconnect(p2p.DiscNetworkError)
			return
		}
		if uint64(code) < p2p.BaseProtocolLength {
			// Control frames never touch the byte budget, so a full data
			// queue cannot delay a Pong or a remote disconnect (LUP-178).
			if !p.handleControlFrame(ctx, uint64(code), plen) {
				return
			}
			continue
		}
		// Reserve the payload bytes before allocating or reading them (LUP-178).
		// If they would push this peer's held bytes past the cap, park without
		// reading the stream, so yamux/TCP flow control throttles the sender.
		// An empty budget always admits, so a max-size frame is never stuck.
		reserved := int64(plen)
		waited, err := p.readBudget.acquire(ctx, reserved)
		if err != nil {
			return // peer is shutting down; nothing was reserved
		}
		if waited > 0 {
			// The stall was ours, not the remote's: push the frame's
			// deadline back by exactly the time we spent parked, leaving
			// the remote only what it had left before the stall.
			deadline = deadline.Add(waited)
			_ = p.stream.SetReadDeadline(deadline)
		}
		msg, err := readStreamFramePayload(p.stream, code, plen)
		if err != nil {
			p.readBudget.release(reserved)
			p.Disconnect(p2p.DiscNetworkError)
			return
		}
		select {
		case p.readCh <- queuedReadMsg{msg: msg, reserved: reserved}:
			// ReadMsg or the teardown drain releases reserved.
		case <-ctx.Done():
			p.readBudget.release(reserved)
			return
		}
	}
}

// maxDiscPayloadSize bounds the Disc payload readLoop will read. A canonical
// reason, RLP([uint8]), is 2 or 3 bytes; anything longer than this is treated
// as a protocol violation instead of being buffered.
const maxDiscPayloadSize = 1024

// handleControlFrame consumes the payload of a base-protocol frame (code <
// p2p.BaseProtocolLength) whose header readLoop has just read, and acts on it.
// It never reserves from the read byte budget and holds at most
// maxDiscPayloadSize bytes of payload in memory: Ping and Pong payloads are
// discarded through io.Discard's small pooled buffer, however large they are.
// It reports whether readLoop should keep reading.
func (p *libp2pPeer) handleControlFrame(ctx context.Context, code uint64, plen uint32) bool {
	switch code {
	case p2p.DiscMsgCode:
		reason := p2p.DiscProtocolError
		if plen <= maxDiscPayloadSize {
			payload := make([]byte, plen)
			if _, err := io.ReadFull(p.stream, payload); err != nil {
				p.Disconnect(p2p.DiscNetworkError)
				return false
			}
			reason, _ = p2p.DecodeDiscReason(payload)
		}
		p.discOnce.Do(func() {
			p.discReason.Store(uint32(reason))
			p.disconnecting.Store(true)
			p.tg.Cancel()
			_ = p.stream.Reset()
		})
		return false
	case p2p.PingMsgCode, p2p.PongMsgCode:
		if _, err := io.CopyN(io.Discard, p.stream, int64(plen)); err != nil {
			p.Disconnect(p2p.DiscNetworkError)
			return false
		}
		if code == p2p.PingMsgCode {
			select {
			case p.writeCh <- p2p.Msg{Code: p2p.PongMsgCode, Payload: p2p.EmptyListRLP}:
			case <-ctx.Done():
				return false
			}
		}
		// A Pong is a keepalive reply; nothing more to do.
		return true
	default:
		// No other base-protocol code is valid after the handshake. Drop the
		// peer without reading a payload we would only throw away.
		p.Disconnect(p2p.DiscProtocolError)
		return false
	}
}

func (p *libp2pPeer) writeLoop(ctx context.Context) {
	for {
		select {
		case msg := <-p.writeCh:
			if err := p.writeRaw(msg); err != nil {
				p.Disconnect(p2p.DiscNetworkError)
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

func (p *libp2pPeer) pingLoop(ctx context.Context) {
	ticker := time.NewTicker(StreamPingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			select {
			case p.writeCh <- p2p.Msg{Code: p2p.PingMsgCode, Payload: p2p.EmptyListRLP}:
			case <-ctx.Done():
				return
			}
		case <-ctx.Done():
			return
		}
	}
}
