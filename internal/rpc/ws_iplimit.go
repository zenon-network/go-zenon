package rpc

import (
	"context"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

// Bounds on the work spent refusing a connection over MaxWSConnectionsPerIP
// (#70, LUP-209).
const (
	// wsPerIPRefusalBudget bounds how long a refused connection is held to
	// write its 429 and read the client's request before it is closed.
	wsPerIPRefusalBudget = 1 * time.Second
	// wsPerIPRefusalDrainBytes bounds how much of a refused client's request
	// is read (and discarded) so closing the socket does not reset it before
	// the client has read the 429.
	wsPerIPRefusalDrainBytes = 64 << 10
	// maxPendingWSPerIPRefusals bounds how many refused connections are held
	// open for a 429 at once, across all IPs.
	maxPendingWSPerIPRefusals = 64
	// maxWSPerIPRefusalsPerIP bounds how many refused connections of one IP
	// are held open for a 429 at once, so one IP holds at most
	// MaxWSConnectionsPerIP + maxWSPerIPRefusalsPerIP sockets.
	maxWSPerIPRefusalsPerIP = 1
	// wsRefusalFreeSlots is how many MaxWSConnections slots must stay free
	// after a refused connection takes one for its 429, beyond the slot the
	// accept loop already holds for the next connection. Refusals therefore
	// never take the last slots, and the next two eligible connections are
	// admitted at once however many refusals are in flight.
	wsRefusalFreeSlots = 1
)

const wsPerIPRefusalBody = "too many websocket connections from this IP\n"

// wsPerIPRefusalResponse is the complete HTTP/1.1 reply written to a
// connection refused at Accept for exceeding MaxWSConnectionsPerIP. It is the
// response http.Error(w, ..., 429) produces on a server with keep-alives
// disabled.
var wsPerIPRefusalResponse = []byte("HTTP/1.1 429 Too Many Requests\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"X-Content-Type-Options: nosniff\r\n" +
	"Connection: close\r\n" +
	"Content-Length: " + strconv.Itoa(len(wsPerIPRefusalBody)) + "\r\n" +
	"\r\n" +
	wsPerIPRefusalBody)

// wsIPLimitListener enforces both MaxWSConnections and MaxWSConnectionsPerIP
// on the WebSocket port (#70, LUP-209), at the TCP Accept layer, before
// http.Server reads a single byte of a request. It replaces limitListener
// when MaxWSConnectionsPerIP > 0.
//
// Global limit: sem holds one token for every open socket it accepted, plus
// the one Accept holds while it waits for the next connection, and has
// MaxWSConnections of them. So the admitted sockets and the sockets kept open
// to answer a refusal never add up to more than MaxWSConnections.
//
// Per-IP limit: every admitted connection takes one slot of its peer IP for
// its whole lifetime: while http.Server reads headers, while the handler
// runs, and, after the upgrade hijacks it, for as long as the WebSocket stays
// open. Closing the connection gives back its IP slot and its global token,
// once. A connection that would take its IP past the limit is never handed to
// http.Server. It receives the 429 in wsPerIPRefusalResponse from a
// deadline-limited goroutine if the refusal can take a global token of its
// own without blocking (see beginRefusal), and is closed at once otherwise.
// The token Accept held for it then serves the next connection, so a flood
// of refused connections never stalls Accept and cannot hold the slots other
// IPs need.
type wsIPLimitListener struct {
	net.Listener
	maxPerIP int
	// spawn runs a refusal in a goroutine owned by the WSServer's TaskGroup
	// (so Stop joins it) and reports whether it was started.
	spawn func(fn func(ctx context.Context)) bool
	// refusalBudget is wsPerIPRefusalBudget; internal tests may change it
	// before the first Accept.
	refusalBudget time.Duration

	sem       chan struct{}
	done      chan struct{}
	closeOnce sync.Once

	mu           sync.Mutex
	counts       map[netip.Addr]int
	refusing     int
	refusingByIP map[netip.Addr]int
}

func newWSIPLimitListener(ln net.Listener, maxConns, maxPerIP int, spawn func(fn func(ctx context.Context)) bool) *wsIPLimitListener {
	if maxConns <= 0 {
		maxConns = DefaultMaxWSConnections
	}
	return &wsIPLimitListener{
		Listener:      ln,
		maxPerIP:      maxPerIP,
		spawn:         spawn,
		refusalBudget: wsPerIPRefusalBudget,
		sem:           make(chan struct{}, maxConns),
		done:          make(chan struct{}),
		counts:        make(map[netip.Addr]int, 32),
		refusingByIP:  make(map[netip.Addr]int, 8),
	}
}

// Accept waits for a free global slot, then returns the next connection
// whose peer IP is under its limit, holding that slot until it is closed.
// Connections over the limit are refused without blocking.
func (l *wsIPLimitListener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case l.sem <- struct{}{}:
	}
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			<-l.sem
			return nil, err
		}
		ip := wsPeerIP(c.RemoteAddr())
		if l.acquire(ip) {
			return &wsIPLimitConn{Conn: c, l: l, ip: ip}, nil
		}
		// c is closed, or handed to a refusal with a token of its own;
		// either way this token is free for the next connection.
		l.refuse(c, ip)
	}
}

// Close stops Accept, including one waiting for a global slot.
func (l *wsIPLimitListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

func (l *wsIPLimitListener) acquire(ip netip.Addr) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.counts[ip] >= l.maxPerIP {
		return false
	}
	l.counts[ip]++
	return true
}

// release gives back the IP slot and the global token of an admitted
// connection whose socket is closed.
func (l *wsIPLimitListener) release(ip netip.Addr) {
	l.mu.Lock()
	if n := l.counts[ip]; n <= 1 {
		delete(l.counts, ip)
	} else {
		l.counts[ip] = n - 1
	}
	l.mu.Unlock()
	<-l.sem
}

// refuse answers c with a 429 in a bounded goroutine, or closes it at once
// when beginRefusal finds no room or the server is stopping. It never blocks.
func (l *wsIPLimitListener) refuse(c net.Conn, ip netip.Addr) {
	if !l.beginRefusal(ip) {
		_ = c.Close()
		return
	}
	started := l.spawn != nil && l.spawn(func(ctx context.Context) {
		defer l.endRefusal(ip)
		writeWSPerIPRefusal(ctx, c, l.refusalBudget)
	})
	if !started {
		_ = c.Close()
		l.endRefusal(ip)
	}
}

// beginRefusal reserves what a 429 responder for a connection of ip needs, or
// reports that the connection must be closed without a reply. A responder
// holds a global token of its own, taken without blocking and only if
// wsRefusalFreeSlots tokens stay free afterwards; at most
// maxPendingWSPerIPRefusals responders run at once, at most
// maxWSPerIPRefusalsPerIP of them for one IP.
func (l *wsIPLimitListener) beginRefusal(ip netip.Addr) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.refusing >= maxPendingWSPerIPRefusals || l.refusingByIP[ip] >= maxWSPerIPRefusalsPerIP {
		return false
	}
	select {
	case l.sem <- struct{}{}:
	default:
		return false
	}
	// The token itself enforces MaxWSConnections. This headroom check is
	// exact while one goroutine calls Accept, as http.Server does: tokens
	// are taken only by Accept and here (called from Accept), so the free
	// count cannot shrink before the responder starts.
	if cap(l.sem)-len(l.sem) < wsRefusalFreeSlots {
		<-l.sem
		return false
	}
	l.refusing++
	l.refusingByIP[ip]++
	return true
}

// endRefusal gives back what beginRefusal reserved, after the refused socket
// is closed.
func (l *wsIPLimitListener) endRefusal(ip netip.Addr) {
	<-l.sem
	l.mu.Lock()
	l.refusing--
	if n := l.refusingByIP[ip]; n <= 1 {
		delete(l.refusingByIP, ip)
	} else {
		l.refusingByIP[ip] = n - 1
	}
	l.mu.Unlock()
}

// count returns the slots ip currently holds.
func (l *wsIPLimitListener) count(ip netip.Addr) int {
	l.mu.Lock()
	n := l.counts[ip]
	l.mu.Unlock()
	return n
}

// trackedIPs returns how many distinct IPs currently hold a slot.
func (l *wsIPLimitListener) trackedIPs() int {
	l.mu.Lock()
	n := len(l.counts)
	l.mu.Unlock()
	return n
}

// refusals returns how many refused connections are held open for a 429.
func (l *wsIPLimitListener) refusals() int {
	l.mu.Lock()
	n := l.refusing
	l.mu.Unlock()
	return n
}

// inUse returns the global tokens held: admitted connections, refusals in
// flight, and the one a pending Accept holds.
func (l *wsIPLimitListener) inUse() int {
	return len(l.sem)
}

// writeWSPerIPRefusal writes the 429, half-closes, and reads the client's
// request until the client closes, wsPerIPRefusalDrainBytes have been read,
// budget elapses, or ctx is canceled, then closes c. Reading before the close
// keeps the kernel from answering unread request bytes with a reset that
// could discard the 429 before the client reads it.
func writeWSPerIPRefusal(ctx context.Context, c net.Conn, budget time.Duration) {
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer func() {
		stop()
		_ = c.Close()
	}()
	_ = c.SetDeadline(time.Now().Add(budget))
	if _, err := c.Write(wsPerIPRefusalResponse); err != nil {
		return
	}
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(c, wsPerIPRefusalDrainBytes))
}

// wsIPLimitConn gives back its IP slot and global token exactly once when
// closed, whether http.Server closes it or the WebSocket that hijacked it
// does.
type wsIPLimitConn struct {
	net.Conn
	l    *wsIPLimitListener
	ip   netip.Addr
	once sync.Once
}

func (c *wsIPLimitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { c.l.release(c.ip) })
	return err
}

// wsPeerIP returns the per-IP bucket of a peer address: its IP with any
// IPv4-mapped IPv6 form unmapped, so ::ffff:192.0.2.1 and 192.0.2.1 share
// one bucket. An IPv6 zone is kept, since it names the link the peer is on.
// Every address that cannot be parsed (never the case for the TCP listener
// the WSServer uses) shares the invalid netip.Addr bucket, so such peers are
// limited together rather than exempted.
func wsPeerIP(addr net.Addr) netip.Addr {
	switch a := addr.(type) {
	case nil:
		return netip.Addr{}
	case *net.TCPAddr:
		if a == nil {
			return netip.Addr{}
		}
		return a.AddrPort().Addr().Unmap()
	}
	s := addr.String()
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap()
	}
	if ip, err := netip.ParseAddr(s); err == nil {
		return ip.Unmap()
	}
	return netip.Addr{}
}
