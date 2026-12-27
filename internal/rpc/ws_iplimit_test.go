package rpc

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// Regression tests for #70 / LUP-209: MaxWSConnectionsPerIP is enforced on
// accepted TCP connections, before http.Server reads any upgrade header, by
// a listener that also enforces MaxWSConnections and charges the sockets it
// keeps open for 429 replies against it; and the WebSocket http.Server
// closes every non-upgraded connection after one reply, without waiting for
// a request body, instead of idling it in keep-alive.

var (
	testIPA = netip.MustParseAddr("198.51.100.7")
	testIPB = netip.MustParseAddr("203.0.113.9")
	loopIP  = netip.MustParseAddr("127.0.0.1")
)

// fakePeerListener rewrites the RemoteAddr of accepted connections to the
// addresses queued with next, in accept order, so loopback tests can model
// distinct peer IPs (macOS has only 127.0.0.1 on lo0). Tests dial
// sequentially after queuing, and the kernel accept queue is FIFO, so the
// n-th queued address labels the n-th dialed connection. A connection
// accepted with nothing queued keeps its real address.
type fakePeerListener struct {
	net.Listener
	mu    sync.Mutex
	queue []net.Addr
}

func (l *fakePeerListener) next(a net.Addr) {
	l.mu.Lock()
	l.queue = append(l.queue, a)
	l.mu.Unlock()
}

func (l *fakePeerListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.queue) == 0 {
		return c, nil
	}
	a := l.queue[0]
	l.queue = l.queue[1:]
	return &fakePeerConn{Conn: c, remote: a}, nil
}

type fakePeerConn struct {
	net.Conn
	remote net.Addr
}

func (c *fakePeerConn) RemoteAddr() net.Addr { return c.remote }

// CloseWrite keeps the half-close the per-IP refusal relies on.
func (c *fakePeerConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

// peerCountingListener counts the server's open accepted sockets, in total
// and per peer IP, and records the maxima. When labeled, it also gives every
// accepted connection the peer IP a test registered for its client port with
// dialAs, so concurrent dialers get exact labels over loopback.
type peerCountingListener struct {
	net.Listener
	labeled bool

	mu       sync.Mutex
	labels   map[int]netip.Addr
	total    int
	maxTotal int
	open     map[netip.Addr]int
	maxOpen  map[netip.Addr]int
}

func newPeerCountingListener(labeled bool) *peerCountingListener {
	return &peerCountingListener{
		labeled: labeled,
		labels:  make(map[int]netip.Addr),
		open:    make(map[netip.Addr]int),
		maxOpen: make(map[netip.Addr]int),
	}
}

// dialAs dials the server and labels the connection as coming from ip.
func (l *peerCountingListener) dialAs(ip netip.Addr, timeout time.Duration) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", l.Addr().String(), timeout)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.labels[c.LocalAddr().(*net.TCPAddr).Port] = ip
	l.mu.Unlock()
	return c, nil
}

// takeLabel waits (briefly: dialAs labels right after its dial returns) for
// the label of a client port.
func (l *peerCountingListener) takeLabel(port int, real netip.Addr) netip.Addr {
	deadline := time.Now().Add(2 * time.Second)
	for {
		l.mu.Lock()
		ip, ok := l.labels[port]
		delete(l.labels, port)
		l.mu.Unlock()
		if ok {
			return ip
		}
		if time.Now().After(deadline) {
			return real
		}
		time.Sleep(200 * time.Microsecond)
	}
}

func (l *peerCountingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.total++
	l.maxTotal = max(l.maxTotal, l.total)
	l.mu.Unlock()
	ap := c.RemoteAddr().(*net.TCPAddr).AddrPort()
	ip := ap.Addr().Unmap()
	if l.labeled {
		ip = l.takeLabel(int(ap.Port()), ip)
	}
	l.mu.Lock()
	l.open[ip]++
	l.maxOpen[ip] = max(l.maxOpen[ip], l.open[ip])
	l.mu.Unlock()
	return &countedConn{Conn: c, l: l, ip: ip, remote: net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, ap.Port()))}, nil
}

func (l *peerCountingListener) maxima() (int, map[netip.Addr]int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	perIP := make(map[netip.Addr]int, len(l.maxOpen))
	for ip, n := range l.maxOpen {
		perIP[ip] = n
	}
	return l.maxTotal, perIP
}

type countedConn struct {
	net.Conn
	l      *peerCountingListener
	ip     netip.Addr
	remote net.Addr
	once   sync.Once
}

func (c *countedConn) RemoteAddr() net.Addr { return c.remote }

func (c *countedConn) CloseWrite() error {
	return c.Conn.(*net.TCPConn).CloseWrite()
}

func (c *countedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		c.l.mu.Lock()
		c.l.total--
		c.l.open[c.ip]--
		c.l.mu.Unlock()
	})
	return err
}

func tcpAddrOf(ip string) net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}
}

// opaqueAddr is a peer address that is not an IP (as a non-TCP transport
// might report).
type opaqueAddr string

func (a opaqueAddr) Network() string { return "opaque" }
func (a opaqueAddr) String() string  { return string(a) }

// startWSServerWith starts a WSServer on a loopback port; configure may set
// its test hooks before Start.
func startWSServerWith(t *testing.T, mutate func(*Config), configure func(*WSServer)) *WSServer {
	t.Helper()
	disp := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	cfg := DefaultConfig()
	cfg.EnableHTTP = false
	cfg.WSPort = 0
	if mutate != nil {
		mutate(&cfg)
	}
	s := NewWSServer(cfg, disp, NewSubscriptionManager(DefaultMaxSubsPerConn, DefaultMaxSubsGlobal))
	if configure != nil {
		configure(s)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("WSServer.Start: %v", err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	return s
}

func startIPLimitWSServer(t *testing.T, mutate func(*Config)) (*WSServer, *fakePeerListener) {
	t.Helper()
	return startIPLimitWSServerWith(t, mutate, nil)
}

func startIPLimitWSServerWith(t *testing.T, mutate func(*Config), ipHook func(*wsIPLimitListener)) (*WSServer, *fakePeerListener) {
	t.Helper()
	fake := &fakePeerListener{}
	s := startWSServerWith(t, mutate, func(s *WSServer) {
		s.listenerHook = func(ln net.Listener) net.Listener {
			fake.Listener = ln
			return fake
		}
		s.ipLimitHook = ipHook
	})
	return s, fake
}

func dialRaw(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	return c
}

func upgradeRequest(host string) string {
	var key [16]byte
	_, _ = rand.Read(key[:])
	return "GET / HTTP/1.1\r\n" +
		"Host: " + host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: " + base64.StdEncoding.EncodeToString(key[:]) + "\r\n\r\n"
}

// sendRequest writes raw on c and returns the response, bounded by timeout.
func sendRequest(c net.Conn, raw string, timeout time.Duration) (*http.Response, *bufio.Reader, error) {
	_ = c.SetDeadline(time.Now().Add(timeout))
	if raw != "" {
		if _, err := c.Write([]byte(raw)); err != nil {
			return nil, nil, err
		}
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		return nil, nil, err
	}
	_ = c.SetDeadline(time.Time{})
	return resp, br, nil
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// expectServerClosed asserts the server closes c (EOF or reset) well before
// any keep-alive IdleTimeout: a read deadline timeout means it kept c open.
func expectServerClosed(t *testing.T, what string, c net.Conn, br *bufio.Reader) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	var one [1]byte
	_, err := br.Read(one[:])
	if err == nil || isTimeout(err) {
		t.Fatalf("%s: server kept the connection open after its reply (read err=%v), want EOF", what, err)
	}
}

// expectClosedWithoutReply asserts the server closes c without writing a
// byte.
func expectClosedWithoutReply(t *testing.T, what string, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	var buf [64]byte
	n, err := c.Read(buf[:])
	if n > 0 {
		t.Fatalf("%s: got a reply %q, want the connection closed without one", what, buf[:n])
	}
	if err == nil || isTimeout(err) {
		t.Fatalf("%s: connection still open (read err=%v), want it closed without a reply", what, err)
	}
}

func upgradeAs(t *testing.T, s *WSServer, fake *fakePeerListener, from net.Addr) (net.Conn, int) {
	t.Helper()
	if from != nil {
		fake.next(from)
	}
	c := dialRaw(t, s.Addr())
	resp, _, err := sendRequest(c, upgradeRequest(s.Addr()), 3*time.Second)
	if err != nil {
		_ = c.Close()
		t.Fatalf("upgrade from %v: %v", from, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = c.Close()
		return nil, resp.StatusCode
	}
	return c, resp.StatusCode
}

// expectRPCWorks sends a JSON-RPC call over an upgraded client connection
// and expects its response.
func expectRPCWorks(t *testing.T, what string, c net.Conn) {
	t.Helper()
	if err := writeWSFrame(c, wsOpText, []byte(`{"jsonrpc":"2.0","id":1,"method":"nope.nope"}`), true); err != nil {
		t.Fatalf("%s: write RPC: %v", what, err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, msg, err := readWSMessageMode(bufio.NewReader(c), MaxWSFrameSize, false, nil, nil, nil); err != nil ||
		!strings.Contains(string(msg), `"id":1`) {
		t.Fatalf("%s: RPC = (%s, %v)", what, msg, err)
	}
	_ = c.SetReadDeadline(time.Time{})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func ipLimitOf(t *testing.T, s *WSServer) *wsIPLimitListener {
	t.Helper()
	s.mu.Lock()
	l := s.ipLimit
	s.mu.Unlock()
	if l == nil {
		t.Fatal("WSServer has no per-IP listener")
	}
	return l
}

// wsGlobalInUse returns the MaxWSConnections slots in use, including the
// one a pending Accept holds.
func wsGlobalInUse(t *testing.T, s *WSServer) int {
	t.Helper()
	s.mu.Lock()
	ln := s.listener
	s.mu.Unlock()
	switch l := ln.(type) {
	case *limitListener:
		return len(l.sem)
	case *wsIPLimitListener:
		return l.inUse()
	}
	t.Fatalf("unexpected WS listener %T", ln)
	return 0
}

func TestWSPerIPLimitDefaultIsDisabled(t *testing.T) {
	if got := DefaultConfig().MaxWSConnectionsPerIP; got != 0 {
		t.Fatalf("DefaultConfig().MaxWSConnectionsPerIP = %d, want 0 (off, upstream parity)", got)
	}
	if got := (Config{}).withDefaults().MaxWSConnectionsPerIP; got != 0 {
		t.Fatalf("withDefaults() MaxWSConnectionsPerIP = %d, want 0", got)
	}

	s, _ := startIPLimitWSServer(t, nil)
	s.mu.Lock()
	ipLimit := s.ipLimit
	s.mu.Unlock()
	if ipLimit != nil {
		t.Fatal("per-IP listener installed although MaxWSConnectionsPerIP == 0")
	}
	// With the limit off, one IP may hold many WebSockets and idle sockets.
	var held []net.Conn
	defer func() {
		for _, c := range held {
			_ = c.Close()
		}
	}()
	for i := 0; i < 4; i++ {
		held = append(held, dialRaw(t, s.Addr()))
	}
	for i := 0; i < 8; i++ {
		c, status := upgradeAs(t, s, nil, nil)
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("upgrade %d with per-IP limit off = %d, want 101", i, status)
		}
		held = append(held, c)
	}
	waitFor(t, "8 active WebSockets", func() bool { return s.ActiveConnections() == 8 })
}

// The issue's attack: one IP opens sockets and never sends a header. They
// must be capped at MaxWSConnectionsPerIP when accepted, so they can hold
// neither the global MaxWSConnections slots nor block another IP's upgrade.
func TestWSPerIPLimitSlowPreUpgradeSocketsCannotStarveOtherIPs(t *testing.T) {
	const perIP = 2
	const maxConns = 8
	s, fake := startIPLimitWSServerWith(t, func(c *Config) {
		c.MaxWSConnectionsPerIP = perIP
		c.MaxWSConnections = maxConns
	}, func(l *wsIPLimitListener) {
		// Responders stay in flight until their clients close below.
		l.refusalBudget = time.Minute
	})
	l := ipLimitOf(t, s)
	addrA := tcpAddrOf(testIPA.String())

	// IP A: 12 idle sockets that never send a byte (more than the global cap).
	var idle []net.Conn
	defer func() {
		for _, c := range idle {
			_ = c.Close()
		}
	}()
	for i := 0; i < 12; i++ {
		fake.next(addrA)
		idle = append(idle, dialRaw(t, s.Addr()))
	}
	// The first perIP are held by http.Server waiting for headers. The next
	// one is refused at Accept with a 429 although it sent nothing, and its
	// responder waits for A to close it. A already has its one responder,
	// so every later socket is closed at once, without a reply.
	resp, br, err := sendRequest(idle[perIP], "", 3*time.Second)
	if err != nil {
		t.Fatalf("first idle socket over the per-IP cap: %v, want an immediate 429", err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusTooManyRequests || !resp.Close || string(body) != wsPerIPRefusalBody {
		t.Fatalf("first idle socket over the cap = (%d, close=%v, %q), want 429 Connection: close", resp.StatusCode, resp.Close, body)
	}
	expectServerClosed(t, "per-IP refusal", idle[perIP], br)
	for _, c := range idle[perIP+1:] {
		expectClosedWithoutReply(t, "idle socket past A's responder", c)
	}
	if got := l.count(testIPA); got != perIP {
		t.Fatalf("IP A holds %d slots, want %d", got, perIP)
	}
	if n := l.refusals(); n != maxWSPerIPRefusalsPerIP {
		t.Fatalf("refusals in flight = %d, want %d (A's one responder, its client still open)", n, maxWSPerIPRefusalsPerIP)
	}
	// A's admitted sockets, its responder, and the slot Accept holds.
	waitFor(t, "global slots of A", func() bool { return l.inUse() == perIP+1+1 })

	// IP B still gets both of its WebSockets and they work, while A's idle
	// sockets and its responder are still open.
	addrB := tcpAddrOf(testIPB.String())
	var bConns []net.Conn
	for i := 0; i < perIP; i++ {
		c, status := upgradeAs(t, s, fake, addrB)
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("IP B upgrade %d while IP A holds idle sockets = %d, want 101", i, status)
		}
		bConns = append(bConns, c)
	}
	expectRPCWorks(t, "IP B's WebSocket", bConns[0])

	// B is capped too, and a refused upgrade is a 429, as before #70: 6 of
	// the 8 global slots are in use, so B's responder can take one and still
	// leave one free.
	if c, status := upgradeAs(t, s, fake, addrB); status != http.StatusTooManyRequests {
		if c != nil {
			_ = c.Close()
		}
		t.Fatalf("IP B upgrade over its cap = %d, want 429", status)
	}
	if got := l.count(testIPB); got != perIP {
		t.Fatalf("IP B holds %d slots, want %d", got, perIP)
	}

	// Closing releases every slot (pre-upgrade sockets, hijacked WebSockets
	// and responders alike) and removes the IPs from the map.
	for _, c := range idle {
		_ = c.Close()
	}
	idle = nil
	for _, c := range bConns {
		_ = c.Close()
	}
	waitFor(t, "all per-IP slots released", func() bool {
		return l.count(testIPA) == 0 && l.count(testIPB) == 0 && l.trackedIPs() == 0
	})
	waitFor(t, "no active WebSockets", func() bool { return s.ActiveConnections() == 0 })
	waitFor(t, "no refusals in flight", func() bool { return l.refusals() == 0 })
	waitFor(t, "only Accept's global slot held", func() bool { return l.inUse() == 1 })

	// A can connect again once its slots are free.
	c, status := upgradeAs(t, s, fake, addrA)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("IP A upgrade after its sockets closed = %d, want 101", status)
	}
	_ = c.Close()
}

// Codex review of #70: the sockets kept open to answer refused connections
// with a 429 count against MaxWSConnections, so the server never holds more
// sockets than that, and they never take the slots an eligible IP needs: an
// honest IP connects at once while other IPs flood over-cap connections
// whose responders wait on their stalled clients.
func TestWSPerIPRefusalsStayWithinGlobalCap(t *testing.T) {
	cases := []struct {
		name            string
		maxConns, perIP int
		flooders        []netip.Addr
		honest          []netip.Addr
	}{
		// A holds its slots and floods; B must get all of its slots.
		{"one flooder", 5, 2, []netip.Addr{testIPA}, []netip.Addr{testIPB}},
		// Two flooders' responders could fill every free slot if refusals
		// could take the last ones; B and C must still get in.
		{"two flooders", 5, 1,
			[]netip.Addr{testIPA, netip.MustParseAddr("198.51.100.8")},
			[]netip.Addr{testIPB, netip.MustParseAddr("203.0.113.10")}},
		// Room for many responders: one IP still gets only one.
		{"wide global cap", 8, 2, []netip.Addr{testIPA}, []netip.Addr{testIPB}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pc := newPeerCountingListener(true)
			s := startWSServerWith(t, func(c *Config) {
				c.MaxWSConnections = tc.maxConns
				c.MaxWSConnectionsPerIP = tc.perIP
			}, func(s *WSServer) {
				s.listenerHook = func(ln net.Listener) net.Listener {
					pc.Listener = ln
					return pc
				}
				// A responder waits on its stalled client for the whole
				// test: if responders held the slots honest IPs need, their
				// upgrades would wait a minute.
				s.ipLimitHook = func(l *wsIPLimitListener) { l.refusalBudget = time.Minute }
			})
			l := ipLimitOf(t, s)

			var mu sync.Mutex
			var clients []net.Conn
			keep := func(c net.Conn) {
				mu.Lock()
				clients = append(clients, c)
				mu.Unlock()
			}
			defer func() {
				mu.Lock()
				defer mu.Unlock()
				for _, c := range clients {
					_ = c.Close()
				}
			}()
			dialAs := func(ip netip.Addr) net.Conn {
				t.Helper()
				c, err := pc.dialAs(ip, 2*time.Second)
				if err != nil {
					t.Fatalf("dial as %v: %v", ip, err)
				}
				keep(c)
				return c
			}

			// Each flooder takes its slots with sockets that never send a byte.
			for _, f := range tc.flooders {
				for i := 0; i < tc.perIP; i++ {
					dialAs(f)
				}
				waitFor(t, "flooder slots", func() bool { return l.count(f) == tc.perIP })
			}
			// Then over-cap sockets that send part of a request, then neither
			// send more nor close: each gets a 429 from a responder that then
			// waits on it, or is closed at once without a reply.
			answered := 0
			for _, f := range tc.flooders {
				for i := 0; i < 6; i++ {
					c := dialAs(f)
					resp, _, err := sendRequest(c, "GET / HTTP/1.1\r\nHost: x\r\n", 3*time.Second)
					switch {
					case err == nil && resp.StatusCode == http.StatusTooManyRequests:
						answered++
					case err == nil:
						t.Fatalf("over-cap socket of %v = %d, want 429 or a close", f, resp.StatusCode)
					case isTimeout(err):
						t.Fatalf("over-cap socket of %v neither answered nor closed: %v", f, err)
					}
				}
			}
			if answered == 0 {
				t.Fatal("no over-cap socket got a 429")
			}
			if n := l.refusals(); n != answered {
				t.Fatalf("responders in flight = %d, want %d (one per answered socket, all still open)", n, answered)
			}

			// Keep flooding from every flooder while the honest IPs connect.
			floodTG := common.NewTaskGroup(context.Background())
			for _, f := range tc.flooders {
				floodTG.Go(func(ctx context.Context) {
					var ring []net.Conn
					defer func() {
						for _, c := range ring {
							_ = c.Close()
						}
					}()
					for ctx.Err() == nil {
						c, err := pc.dialAs(f, 200*time.Millisecond)
						if err != nil {
							// The accept queue is full while every global
							// slot is in use.
							time.Sleep(time.Millisecond)
							continue
						}
						_, _ = c.Write([]byte("GET / HTTP/1.1\r\n"))
						ring = append(ring, c)
						time.Sleep(time.Millisecond)
						if len(ring) > 32 {
							_ = ring[0].Close()
							ring = ring[1:]
						}
					}
				})
			}

			var honestConns []net.Conn
			for _, h := range tc.honest {
				for i := 0; i < tc.perIP; i++ {
					start := time.Now()
					c := dialAs(h)
					resp, _, err := sendRequest(c, upgradeRequest(s.Addr()), 3*time.Second)
					if err != nil {
						floodTG.Stop()
						t.Fatalf("honest %v upgrade %d during the flood: %v (starved by refusals?)", h, i, err)
					}
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusSwitchingProtocols {
						floodTG.Stop()
						t.Fatalf("honest %v upgrade %d during the flood = %d, want 101", h, i, resp.StatusCode)
					}
					if d := time.Since(start); d > 2*time.Second {
						floodTG.Stop()
						t.Fatalf("honest %v upgrade %d took %v during the flood", h, i, d)
					}
					honestConns = append(honestConns, c)
				}
			}
			expectRPCWorks(t, "honest WebSocket during the flood", honestConns[0])
			floodTG.Stop()

			maxTotal, maxOpen := pc.maxima()
			if maxTotal > tc.maxConns {
				t.Fatalf("server held %d sockets at once (admitted + 429 responders), MaxWSConnections is %d", maxTotal, tc.maxConns)
			}
			for _, f := range tc.flooders {
				// Its admitted sockets, its responder, and the one being
				// refused.
				if limit := tc.perIP + maxWSPerIPRefusalsPerIP + 1; maxOpen[f] > limit {
					t.Fatalf("flooder %v held %d sockets at once, want <= %d", f, maxOpen[f], limit)
				}
				if got := l.count(f); got != tc.perIP {
					t.Fatalf("flooder %v holds %d per-IP slots, want %d", f, got, tc.perIP)
				}
			}
			for _, h := range tc.honest {
				if maxOpen[h] > tc.perIP {
					t.Fatalf("honest %v held %d sockets, want <= %d", h, maxOpen[h], tc.perIP)
				}
			}
			t.Logf("max sockets %d of %d, answered %d, per IP %v", maxTotal, tc.maxConns, answered, maxOpen)

			mu.Lock()
			for _, c := range clients {
				_ = c.Close()
			}
			clients = nil
			mu.Unlock()
			waitFor(t, "every slot released", func() bool {
				return l.trackedIPs() == 0 && l.refusals() == 0 && l.inUse() <= 1
			})
		})
	}
}

// Every reply that is not an upgrade closes its TCP connection at once
// (keep-alives disabled), so a refused request never idles for
// HTTPIdleTimeout holding a listener slot or a per-IP slot.
func TestWSRejectedRequestsCloseConnectionPromptly(t *testing.T) {
	cases := []struct {
		name   string
		req    func(host string) string
		status int
	}{
		{"bad upgrade headers", func(h string) string {
			return "GET / HTTP/1.1\r\nHost: " + h + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"
		}, http.StatusBadRequest},
		{"plain GET", func(h string) string { return "GET / HTTP/1.1\r\nHost: " + h + "\r\n\r\n" }, http.StatusBadRequest},
		{"disallowed origin", func(h string) string {
			return strings.Replace(upgradeRequest(h), "\r\n\r\n", "\r\nOrigin: https://evil.example\r\n\r\n", 1)
		}, http.StatusForbidden},
		{"POST", func(h string) string {
			return "POST / HTTP/1.1\r\nHost: " + h + "\r\nContent-Length: 2\r\n\r\n{}"
		}, http.StatusMethodNotAllowed},
		{"non-root path", func(h string) string {
			return strings.Replace(upgradeRequest(h), "GET / ", "GET /foo ", 1)
		}, http.StatusOK},
		{"keep-alive requested", func(h string) string {
			return "GET / HTTP/1.1\r\nHost: " + h + "\r\nConnection: keep-alive\r\n\r\n"
		}, http.StatusBadRequest},
	}
	for _, perIP := range []int{0, 1} {
		s, _ := startIPLimitWSServer(t, func(c *Config) {
			c.MaxWSConnectionsPerIP = perIP
			c.WSOrigins = []string{"https://wallet.znn"}
		})
		for _, tc := range cases {
			c := dialRaw(t, s.Addr())
			resp, br, err := sendRequest(c, tc.req(s.Addr()), 3*time.Second)
			if err != nil {
				_ = c.Close()
				t.Fatalf("perIP=%d %s: %v", perIP, tc.name, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.status {
				_ = c.Close()
				t.Fatalf("perIP=%d %s = %d, want %d", perIP, tc.name, resp.StatusCode, tc.status)
			}
			if !resp.Close {
				t.Errorf("perIP=%d %s: reply lacks Connection: close", perIP, tc.name)
			}
			// The server closes first; the client still holds its end.
			expectServerClosed(t, tc.name, c, br)
			if perIP > 0 {
				l := ipLimitOf(t, s)
				waitFor(t, tc.name+" per-IP slot release", func() bool { return l.trackedIPs() == 0 })
			}
			_ = c.Close()
		}
		// With MaxWSConnectionsPerIP = 1 this succeeds only because every
		// refused request above gave its slot back.
		c, status := upgradeAs(t, s, nil, nil)
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("perIP=%d upgrade after refused requests = %d, want 101", perIP, status)
		}
		_ = c.Close()
		if perIP > 0 {
			l := ipLimitOf(t, s)
			waitFor(t, "WebSocket slot release", func() bool { return l.trackedIPs() == 0 })
		}
		// Browsers that send "Connection: keep-alive, Upgrade" still upgrade
		// with keep-alives disabled.
		kc := dialRaw(t, s.Addr())
		kreq := strings.Replace(upgradeRequest(s.Addr()), "Connection: Upgrade", "Connection: keep-alive, Upgrade", 1)
		kresp, _, err := sendRequest(kc, kreq, 3*time.Second)
		if err != nil || kresp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("perIP=%d keep-alive, Upgrade = (%v, %v), want 101", perIP, kresp, err)
		}
		_ = kc.Close()
		if err := s.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	}
}

// Codex review of #70: after a reply that is not an upgrade, net/http drains
// the unread request body before closing the connection, with no deadline
// of its own. A client that declares a body, sends part of it, and then
// keeps its socket open without sending more must still lose the connection
// promptly, giving back its per-IP and MaxWSConnections slots.
type incompleteBodyCase struct {
	name   string
	req    func(host string) string
	status int
}

func TestWSRejectedRequestWithIncompleteBodyReleasesSlots(t *testing.T) {
	cases := []incompleteBodyCase{
		{"POST", func(h string) string {
			return "POST / HTTP/1.1\r\nHost: " + h + "\r\nContent-Length: 1024\r\n\r\nabcd"
		}, http.StatusMethodNotAllowed},
		{"chunked POST", func(h string) string {
			return "POST / HTTP/1.1\r\nHost: " + h + "\r\nTransfer-Encoding: chunked\r\n\r\n400\r\nabcd"
		}, http.StatusMethodNotAllowed},
		{"GET with a body", func(h string) string {
			return "GET / HTTP/1.1\r\nHost: " + h + "\r\nContent-Length: 1024\r\n\r\nabcd"
		}, http.StatusBadRequest},
		{"disallowed origin with a body", func(h string) string {
			return strings.Replace(upgradeRequest(h), "\r\n\r\n",
				"\r\nOrigin: https://evil.example\r\nContent-Length: 1024\r\n\r\nabcd", 1)
		}, http.StatusForbidden},
		{"non-root path with a body", func(h string) string {
			return "GET /foo HTTP/1.1\r\nHost: " + h + "\r\nContent-Length: 1024\r\n\r\nabcd"
		}, http.StatusOK},
	}
	for _, perIP := range []int{0, 1} {
		// Each case waits out net/http's 500ms reset-avoidance pause.
		t.Run(map[int]string{0: "per-IP off", 1: "per-IP on"}[perIP], func(t *testing.T) {
			t.Parallel()
			testWSIncompleteBodyReleasesSlots(t, perIP, cases)
		})
	}
}

func testWSIncompleteBodyReleasesSlots(t *testing.T, perIP int, cases []incompleteBodyCase) {
	t.Helper()
	// Two global slots: one leaked connection would leave only the slot
	// Accept holds, and the next case could not even be accepted.
	s, _ := startIPLimitWSServer(t, func(c *Config) {
		c.MaxWSConnectionsPerIP = perIP
		c.MaxWSConnections = 2
		c.WSOrigins = []string{"https://wallet.znn"}
	})
	var stalled []net.Conn
	for _, tc := range cases {
		c := dialRaw(t, s.Addr())
		stalled = append(stalled, c)
		resp, br, err := sendRequest(c, tc.req(s.Addr()), 3*time.Second)
		if err != nil {
			t.Fatalf("perIP=%d %s: %v", perIP, tc.name, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.status {
			t.Fatalf("perIP=%d %s = %d, want %d", perIP, tc.name, resp.StatusCode, tc.status)
		}
		// The client keeps its socket open and never sends the rest of
		// its body; the server closes anyway.
		start := time.Now()
		expectServerClosed(t, tc.name, c, br)
		waitFor(t, tc.name+" slot release", func() bool {
			if perIP > 0 && ipLimitOf(t, s).trackedIPs() != 0 {
				return false
			}
			return wsGlobalInUse(t, s) <= 1
		})
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("perIP=%d %s: slots released after %v", perIP, tc.name, d)
		}
	}
	// Every stalled client is still connected, yet a WebSocket upgrade
	// gets a slot.
	c, status := upgradeAs(t, s, nil, nil)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("perIP=%d upgrade while stalled clients stay connected = %d, want 101", perIP, status)
	}
	_ = c.Close()
	for _, c := range stalled {
		_ = c.Close()
	}
	if err := s.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

// The whole upgrade request must arrive within the request read timeout
// (http.Server ReadTimeout and ReadHeaderTimeout), but an upgraded WebSocket
// is not bound by it: the hijack clears the request deadline.
func TestWSRequestReadTimeoutSparesUpgradedWebSockets(t *testing.T) {
	def := startWSServerWith(t, nil, nil)
	def.mu.Lock()
	rt, rht := def.srv.ReadTimeout, def.srv.ReadHeaderTimeout
	def.mu.Unlock()
	if rt != HTTPReadTimeout || rht != HTTPReadTimeout {
		t.Fatalf("WS server ReadTimeout=%v ReadHeaderTimeout=%v, want both %v", rt, rht, HTTPReadTimeout)
	}
	_ = def.Stop()

	const readTimeout = 200 * time.Millisecond
	// With the per-IP limit on, the cap leaves room for the slow request
	// beside the WebSocket, so it is timed out rather than refused.
	for _, perIP := range []int{0, 2} {
		s := startWSServerWith(t, func(c *Config) { c.MaxWSConnectionsPerIP = perIP },
			func(s *WSServer) { s.requestReadTimeout = readTimeout })
		ws, status := upgradeAs(t, s, nil, nil)
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("perIP=%d upgrade = %d, want 101", perIP, status)
		}

		// A request still incomplete when the timeout passes is cut off.
		slow := dialRaw(t, s.Addr())
		if _, err := slow.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n")); err != nil {
			t.Fatalf("write partial request: %v", err)
		}
		expectClosedWithoutReply(t, "request slower than its read timeout", slow)
		_ = slow.Close()

		// The WebSocket, idle for several read timeouts, still works.
		time.Sleep(4 * readTimeout)
		expectRPCWorks(t, "WebSocket idle past the request read timeout", ws)
		_ = ws.Close()
		if err := s.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	}
}

// ::ffff:a.b.c.d and a.b.c.d are one peer; addresses that are not IPs share
// one bucket instead of being exempt.
func TestWSPeerIPNormalization(t *testing.T) {
	v4 := netip.MustParseAddr("192.0.2.1")
	cases := []struct {
		name string
		addr net.Addr
		want netip.Addr
	}{
		{"ipv4 4-byte", &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1).To4(), Port: 1}, v4},
		{"ipv4 16-byte", &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1).To16(), Port: 2}, v4},
		{"ipv4-mapped ipv6", &net.TCPAddr{IP: net.ParseIP("::ffff:192.0.2.1"), Port: 3}, v4},
		{"ipv6", &net.TCPAddr{IP: net.ParseIP("2001:db8::1"), Port: 4}, netip.MustParseAddr("2001:db8::1")},
		{"ipv6 zone", &net.TCPAddr{IP: net.ParseIP("fe80::1"), Zone: "en0"}, netip.MustParseAddr("fe80::1%en0")},
		{"string mapped", opaqueAddr("[::ffff:192.0.2.1]:80"), v4},
		{"string bare ip", opaqueAddr("192.0.2.1"), v4},
		{"nil", nil, netip.Addr{}},
		{"typed nil tcp", (*net.TCPAddr)(nil), netip.Addr{}},
		{"tcp without ip", &net.TCPAddr{Port: 5}, netip.Addr{}},
		{"unix", &net.UnixAddr{Name: "/tmp/sock", Net: "unix"}, netip.Addr{}},
		{"opaque", opaqueAddr("pipe"), netip.Addr{}},
	}
	for _, tc := range cases {
		if got := wsPeerIP(tc.addr); got != tc.want {
			t.Errorf("%s: wsPeerIP = %v, want %v", tc.name, got, tc.want)
		}
	}
	if wsPeerIP(&net.TCPAddr{IP: net.ParseIP("::1")}) == wsPeerIP(&net.TCPAddr{IP: net.ParseIP("127.0.0.1")}) {
		t.Fatal("::1 and 127.0.0.1 share a bucket")
	}

	// End to end: an IPv4-mapped peer and a plain IPv4 peer share one slot.
	s, fake := startIPLimitWSServer(t, func(c *Config) { c.MaxWSConnectionsPerIP = 1 })
	l := ipLimitOf(t, s)
	c1, status := upgradeAs(t, s, fake, &net.TCPAddr{IP: net.ParseIP("::ffff:198.51.100.7"), Port: 1000})
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("mapped peer upgrade = %d, want 101", status)
	}
	if got := l.count(testIPA); got != 1 {
		t.Fatalf("mapped peer counted under %v: count=%d, want 1", testIPA, got)
	}
	if _, status := upgradeAs(t, s, fake, &net.TCPAddr{IP: net.IPv4(198, 51, 100, 7).To4(), Port: 1001}); status != http.StatusTooManyRequests {
		t.Fatalf("plain IPv4 peer while its mapped form holds the slot = %d, want 429", status)
	}
	_ = c1.Close()
	waitFor(t, "mapped slot release", func() bool { return l.trackedIPs() == 0 })

	// Unparseable peers are limited together, not exempted.
	c2, status := upgradeAs(t, s, fake, opaqueAddr("pipe-1"))
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("first opaque peer upgrade = %d, want 101", status)
	}
	if _, status := upgradeAs(t, s, fake, opaqueAddr("pipe-2")); status != http.StatusTooManyRequests {
		t.Fatalf("second opaque peer upgrade = %d, want 429 (shared bucket)", status)
	}
	_ = c2.Close()
	waitFor(t, "opaque slot release", func() bool { return l.trackedIPs() == 0 })
}

// Concurrent upgrades and closes, by clients and by the server, never let an
// IP exceed its cap, never leak or double-release a slot, and leave the map
// empty (run under -race).
func TestWSPerIPLimitConcurrentUpgradesAndCloses(t *testing.T) {
	const perIP = 4
	pc := newPeerCountingListener(false)
	s := startWSServerWith(t, func(c *Config) {
		c.MaxWSConnectionsPerIP = perIP
		c.MaxWSConnections = 64
	}, func(s *WSServer) {
		s.listenerHook = func(ln net.Listener) net.Listener {
			pc.Listener = ln
			return pc
		}
	})
	l := ipLimitOf(t, s)

	// l.count is the number of open admitted server-side sockets of the IP:
	// taken at Accept, given back when the socket is closed.
	// (ActiveConnections is not sampled: a WebSocket leaves s.conns just
	// after its socket is closed, so it can briefly overlap the upgrade that
	// took the freed slot.)
	var over atomic.Int32
	sampleTG := common.NewTaskGroup(context.Background())
	sampleTG.Go(func(ctx context.Context) {
		for ctx.Err() == nil {
			if n := l.count(loopIP); n > perIP {
				over.Store(int32(n))
			}
			time.Sleep(100 * time.Microsecond)
		}
	})

	var upgraded, refused, closedRefused atomic.Int32
	var failures sync.Map
	tg := common.NewTaskGroup(context.Background())
	for w := 0; w < 16; w++ {
		tg.Go(func(context.Context) {
			for i := 0; i < 12; i++ {
				c, err := net.DialTimeout("tcp", s.Addr(), 2*time.Second)
				if err != nil {
					failures.Store(err.Error(), true)
					return
				}
				resp, br, err := sendRequest(c, upgradeRequest(s.Addr()), 5*time.Second)
				if err != nil {
					_ = c.Close()
					if isTimeout(err) {
						failures.Store("upgrade: "+err.Error(), true)
					} else {
						// Refused while the IP's responder was busy:
						// closed without a reply.
						closedRefused.Add(1)
					}
					continue
				}
				switch resp.StatusCode {
				case http.StatusTooManyRequests:
					refused.Add(1)
					_ = c.Close()
				case http.StatusSwitchingProtocols:
					upgraded.Add(1)
					switch (w + i) % 3 {
					case 0: // client drops the socket
					case 1: // client sends a close frame
						_ = writeWSFrame(c, wsOpClose, []byte{0x03, 0xe8}, true)
					case 2: // invalid JSON: the server closes the WebSocket
						_ = writeWSFrame(c, wsOpText, []byte(`{bad`), true)
						_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
						_, _ = io.Copy(io.Discard, br)
					}
					_ = c.Close()
				default:
					_ = c.Close()
					failures.Store("unexpected status "+resp.Status, true)
				}
			}
		})
	}
	tg.Stop()
	sampleTG.Stop()

	failures.Range(func(k, _ any) bool {
		t.Errorf("client failure: %v", k)
		return true
	})
	if n := over.Load(); n != 0 {
		t.Fatalf("observed %d connections for one IP, cap is %d", n, perIP)
	}
	if upgraded.Load() == 0 {
		t.Fatal("no upgrade succeeded")
	}
	_, maxOpen := pc.maxima()
	if limit := perIP + maxWSPerIPRefusalsPerIP + 1; maxOpen[loopIP] > limit {
		t.Fatalf("the IP held %d sockets at once (admitted + responders), want <= %d", maxOpen[loopIP], limit)
	}
	waitFor(t, "all per-IP slots released", func() bool { return l.trackedIPs() == 0 })
	waitFor(t, "no active WebSockets", func() bool { return s.ActiveConnections() == 0 })
	waitFor(t, "no refusals in flight", func() bool { return l.refusals() == 0 })
	waitFor(t, "only Accept's global slot held", func() bool { return l.inUse() == 1 })
	t.Logf("upgraded=%d refused=%d closedRefused=%d maxOpen=%d", upgraded.Load(), refused.Load(), closedRefused.Load(), maxOpen[loopIP])

	// The full cap is available again.
	var conns []net.Conn
	for i := 0; i < perIP; i++ {
		c, status := upgradeAs(t, s, nil, nil)
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("upgrade %d after churn = %d, want 101", i, status)
		}
		conns = append(conns, c)
	}
	// Server shutdown closes the WebSockets and releases their slots.
	if err := s.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	for _, c := range conns {
		_ = c.Close()
	}
	if n := l.trackedIPs(); n != 0 {
		t.Fatalf("%d IPs still hold slots after Stop", n)
	}
	if n := l.inUse(); n != 0 {
		t.Fatalf("%d global slots still held after Stop", n)
	}
}

// chanListener feeds the per-IP listener connections built by the test.
type chanListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener() *chanListener {
	return &chanListener{ch: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		if pc, ok := c.(*pipeServerConn); ok {
			pc.accepted()
		}
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return opaqueAddr("chan") }

// pipeConns counts the server ends of net.Pipe connections that a
// chanListener has accepted and that are not yet closed, and their maximum.
type pipeConns struct {
	mu        sync.Mutex
	open, max int
}

type pipeServerConn struct {
	fakePeerConn
	p        *pipeConns
	once     sync.Once
	isOpened atomic.Bool
}

func (c *pipeServerConn) accepted() {
	c.isOpened.Store(true)
	c.p.mu.Lock()
	c.p.open++
	c.p.max = max(c.p.max, c.p.open)
	c.p.mu.Unlock()
}

func (c *pipeServerConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		if !c.isOpened.Load() {
			return
		}
		c.p.mu.Lock()
		c.p.open--
		c.p.mu.Unlock()
	})
	return err
}

// newConn returns the server end, labeled as from ip, and the client end of
// a new net.Pipe. It has no buffer, so a refusal's 429 write blocks for as
// long as the client does not read.
func (p *pipeConns) newConn(ip netip.Addr) (net.Conn, net.Conn) {
	srvSide, cliSide := net.Pipe()
	return &pipeServerConn{fakePeerConn: fakePeerConn{Conn: srvSide, remote: net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, 1))}, p: p}, cliSide
}

func (p *pipeConns) maxOpen() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.max
}

// acceptHarness runs Accept on a wsIPLimitListener over a chanListener.
type acceptHarness struct {
	t       *testing.T
	inner   *chanListener
	l       *wsIPLimitListener
	pipes   pipeConns
	results chan acceptResult
	clients []net.Conn
}

type acceptResult struct {
	c   net.Conn
	err error
}

func newAcceptHarness(t *testing.T, maxConns, perIP int, spawn func(func(context.Context)) bool, budget time.Duration) *acceptHarness {
	h := &acceptHarness{t: t, inner: newChanListener(), results: make(chan acceptResult, 512)}
	h.l = newWSIPLimitListener(h.inner, maxConns, perIP, spawn)
	h.l.refusalBudget = budget
	acceptTG := common.NewTaskGroup(context.Background())
	acceptTG.Go(func(context.Context) {
		for {
			c, err := h.l.Accept()
			h.results <- acceptResult{c, err}
			if err != nil {
				return
			}
		}
	})
	t.Cleanup(func() {
		// Unblocks Accept (even one waiting for a global token), and any
		// refusal stuck writing to a peer.
		_ = h.l.Close()
		for _, c := range h.clients {
			_ = c.Close()
		}
		acceptTG.Stop()
	})
	return h
}

// feed hands the listener a connection from ip and returns its client end.
func (h *acceptHarness) feed(ip netip.Addr) net.Conn {
	h.t.Helper()
	srvSide, cliSide := h.pipes.newConn(ip)
	select {
	case h.inner.ch <- srvSide:
	case <-time.After(2 * time.Second):
		h.t.Fatalf("Accept stalled: connection from %v not taken", ip)
	}
	h.clients = append(h.clients, cliSide)
	return cliSide
}

// admit feeds a connection from ip and expects Accept to return it.
func (h *acceptHarness) admit(ip netip.Addr) net.Conn {
	h.t.Helper()
	h.feed(ip)
	select {
	case r := <-h.results:
		if r.err != nil || wsPeerIP(r.c.RemoteAddr()) != ip {
			h.t.Fatalf("Accept for %v = (%v, %v)", ip, r.c, r.err)
		}
		return r.c
	case <-time.After(2 * time.Second):
		h.t.Fatalf("connection from %v under its cap was not admitted", ip)
		return nil
	}
}

func expectPipeEOF(t *testing.T, what string, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("%s: read err = %v, want immediate EOF (closed without a response)", what, err)
	}
}

func testIPN(i int) netip.Addr {
	return netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)})
}

// A refused peer that never reads cannot stall Accept; at most
// maxWSPerIPRefusalsPerIP responders run for one IP and at most
// maxPendingWSPerIPRefusals in total, past which a refused connection is
// closed at once; and every responder holds a global token until it ends.
func TestWSPerIPRefusalNeverBlocksAccept(t *testing.T) {
	tg := common.NewTaskGroup(context.Background())
	defer tg.Stop()
	// Long enough that no refusal below ends on its own before the test
	// releases it.
	h := newAcceptHarness(t, 256, 1, tg.Go, time.Minute)
	l := h.l

	var admitted, stalled []net.Conn
	// IP 0: admitted, then refused; the responder's 429 write blocks on a
	// peer that never reads.
	admitted = append(admitted, h.admit(testIPN(0)))
	stalled = append(stalled, h.feed(testIPN(0)))
	waitFor(t, "IP 0's responder", func() bool { return l.refusals() == 1 })
	// One responder per IP: IP 0's next refused connection is closed at once.
	expectPipeEOF(t, "second refusal of one IP", h.feed(testIPN(0)))

	// Responders for 63 more IPs reach the global bound.
	for i := 1; i < maxPendingWSPerIPRefusals; i++ {
		admitted = append(admitted, h.admit(testIPN(i)))
		stalled = append(stalled, h.feed(testIPN(i)))
	}
	waitFor(t, "every responder running", func() bool { return l.refusals() == maxPendingWSPerIPRefusals })
	// Past the bound, a refused connection is closed at once.
	admitted = append(admitted, h.admit(testIPN(maxPendingWSPerIPRefusals)))
	expectPipeEOF(t, "refusal past the bound", h.feed(testIPN(maxPendingWSPerIPRefusals)))

	// Accept is not stalled: another IP is admitted while every responder
	// is blocked on a peer that does not read.
	admitted = append(admitted, h.admit(testIPB))
	// Each admitted connection and each responder holds a global token,
	// and Accept holds one for the next connection.
	waitFor(t, "global tokens of admitted connections and responders", func() bool {
		return l.inUse() == len(admitted)+maxPendingWSPerIPRefusals+1
	})

	// A responder ends when its peer goes away and gives its token back.
	for _, c := range stalled {
		_ = c.Close()
	}
	waitFor(t, "responders released after their peers closed", func() bool {
		return l.refusals() == 0 && l.inUse() == len(admitted)+1
	})

	// Admitted connections give their slots back exactly once.
	for _, c := range admitted {
		_ = c.Close()
		_ = c.Close()
	}
	if n := l.trackedIPs(); n != 0 {
		t.Fatalf("%d IPs tracked after close, want 0", n)
	}
	if n := l.inUse(); n != 1 {
		t.Fatalf("global tokens in use = %d after every connection closed, want 1 (Accept's)", n)
	}

	// A server that is stopping closes a refused connection without spawning
	// and without leaking its reservation.
	tg.Stop()
	held := h.admit(testIPA)
	expectPipeEOF(t, "refusal while stopping", h.feed(testIPA))
	if n := l.refusals(); n != 0 {
		t.Fatalf("refusal leaked when spawn failed: %d", n)
	}
	if n := l.inUse(); n != 2 {
		t.Fatalf("global tokens in use = %d after a failed spawn, want 2", n)
	}
	_ = held.Close()
	_ = h.inner.Close()
	if r := <-h.results; !errors.Is(r.err, net.ErrClosed) {
		t.Fatalf("Accept after close = %v, want net.ErrClosed", r.err)
	}
	if n := l.inUse(); n != 0 {
		t.Fatalf("global tokens in use = %d after Accept returned, want 0", n)
	}
}

// Codex review of #70: a responder takes a global token of its own, only
// without blocking and only if a slot stays free besides the one Accept
// holds, so admitted sockets plus responders never exceed MaxWSConnections
// and two more eligible connections are always admitted at once.
func TestWSPerIPRefusalsChargeGlobalSlots(t *testing.T) {
	tg := common.NewTaskGroup(context.Background())
	defer tg.Stop()
	const maxConns = 4
	h := newAcceptHarness(t, maxConns, 1, tg.Go, time.Minute)
	l := h.l
	ipC, ipD := testIPN(3), testIPN(4)

	a := h.admit(testIPA)
	defer func() { _ = a.Close() }()
	// A's refusal takes a token: A + responder + Accept's leaves one free.
	stalledA := h.feed(testIPA)
	waitFor(t, "A's responder", func() bool { return l.refusals() == 1 && l.inUse() == 3 })

	b := h.admit(testIPB)
	defer func() { _ = b.Close() }()
	// No slot would stay free for B's responder: closed at once.
	expectPipeEOF(t, "refusal without a free global slot", h.feed(testIPB))
	if n := l.refusals(); n != 1 {
		t.Fatalf("responders = %d, want 1", n)
	}
	// Accept's token still admits the next eligible connection.
	c := h.admit(ipC)
	defer func() { _ = c.Close() }()
	if n := l.inUse(); n != maxConns {
		t.Fatalf("global tokens in use = %d, want %d", n, maxConns)
	}

	// Every token is held (A, B, C and A's responder): D waits.
	srvD, cliD := h.pipes.newConn(ipD)
	h.clients = append(h.clients, cliD)
	select {
	case h.inner.ch <- srvD:
		t.Fatal("connection accepted past MaxWSConnections while a responder holds a slot")
	case <-time.After(100 * time.Millisecond):
	}
	// A's responder ends when its peer leaves; its token admits D.
	_ = stalledA.Close()
	select {
	case h.inner.ch <- srvD:
	case <-time.After(2 * time.Second):
		t.Fatal("responder's global slot not given back")
	}
	r := <-h.results
	if r.err != nil || wsPeerIP(r.c.RemoteAddr()) != ipD {
		t.Fatalf("Accept for D = (%v, %v)", r.c, r.err)
	}
	defer func() { _ = r.c.Close() }()
	if m := h.pipes.maxOpen(); m > maxConns {
		t.Fatalf("%d server sockets open at once, MaxWSConnections is %d", m, maxConns)
	}
}

// A refused peer that neither reads nor closes is dropped at the refusal
// budget.
func TestWSPerIPRefusalEndsAtBudget(t *testing.T) {
	tg := common.NewTaskGroup(context.Background())
	defer tg.Stop()
	refusalDone := make(chan time.Time, 1)
	h := newAcceptHarness(t, 16, 1, func(fn func(context.Context)) bool {
		return tg.Go(func(ctx context.Context) {
			fn(ctx)
			refusalDone <- time.Now()
		})
	}, 50*time.Millisecond)
	l := h.l

	held := h.admit(testIPA)
	defer func() { _ = held.Close() }()

	start := time.Now()
	cli := h.feed(testIPA)
	var ended time.Time
	select {
	case ended = <-refusalDone:
	case <-time.After(3 * time.Second):
		t.Fatal("refusal of a peer that neither reads nor closes outlived its budget")
	}
	if d := ended.Sub(start); d < l.refusalBudget {
		t.Fatalf("refusal ended after %v, before its %v budget although its peer was still there", d, l.refusalBudget)
	}
	waitFor(t, "refusal released", func() bool { return l.refusals() == 0 && l.inUse() == 2 })
	if _, err := cli.Read(make([]byte, 1)); err == nil {
		t.Fatal("refused peer still readable after its refusal ended")
	}
}

// Closing a connection any number of times, concurrently, gives its IP's slot
// and its global token back exactly once, so repeated closes cannot let the
// IP past its cap or the server past MaxWSConnections.
func TestWSPerIPSlotReleasedExactlyOnce(t *testing.T) {
	tg := common.NewTaskGroup(context.Background())
	defer tg.Stop()
	const perIP = 2
	h := newAcceptHarness(t, 16, perIP, tg.Go, wsPerIPRefusalBudget)
	l := h.l

	c1, c2 := h.admit(testIPA), h.admit(testIPA)
	if got := l.count(testIPA); got != perIP {
		t.Fatalf("count = %d, want %d", got, perIP)
	}
	closeTG := common.NewTaskGroup(context.Background())
	for i := 0; i < 8; i++ {
		closeTG.Go(func(context.Context) { _ = c1.Close() })
	}
	closeTG.Stop()
	if got := l.count(testIPA); got != perIP-1 {
		t.Fatalf("count after closing one connection 8 times = %d, want %d", got, perIP-1)
	}
	if got := l.inUse(); got != perIP-1+1 {
		t.Fatalf("global tokens after closing one connection 8 times = %d, want %d", got, perIP)
	}

	// Exactly one slot is free: one more connection is admitted, the next
	// is refused.
	c3 := h.admit(testIPA)
	cli := h.feed(testIPA)
	_ = cli.SetReadDeadline(time.Now().Add(2 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(cli), nil)
	if err != nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("connection over the cap after repeated closes = (%v, %v), want 429", resp, err)
	}
	_ = resp.Body.Close()
	if got := l.count(testIPA); got != perIP {
		t.Fatalf("count = %d, want %d", got, perIP)
	}
	_ = c2.Close()
	_ = c3.Close()
	_ = c3.Close()
	if n := l.trackedIPs(); n != 0 {
		t.Fatalf("%d IPs tracked after every connection closed, want 0", n)
	}
	_ = cli.Close()
	waitFor(t, "only Accept's global token held", func() bool { return l.refusals() == 0 && l.inUse() == 1 })
}

// Codex review of #70: every concurrent Stop caller returns only after the
// per-IP refusals in flight have exited, including one blocked on a stalled
// peer, which Stop cuts short instead of waiting out its budget.
func TestWSStopJoinsInFlightRefusalsForConcurrentCallers(t *testing.T) {
	var lingered atomic.Bool
	s, fake := startIPLimitWSServerWith(t, func(c *Config) { c.MaxWSConnectionsPerIP = 1 }, func(l *wsIPLimitListener) {
		l.refusalBudget = time.Minute
		spawn := l.spawn
		l.spawn = func(fn func(context.Context)) bool {
			return spawn(func(ctx context.Context) {
				fn(ctx)
				// Outlive the refusal itself, so that a Stop that does not
				// join the responder returns before this is set.
				time.Sleep(200 * time.Millisecond)
				lingered.Store(true)
			})
		}
	})
	l := ipLimitOf(t, s)
	addrA := tcpAddrOf(testIPA.String())
	ws, status := upgradeAs(t, s, fake, addrA)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade = %d, want 101", status)
	}
	defer func() { _ = ws.Close() }()

	// A's next connection is refused; its responder writes the 429 and then
	// blocks reading from a client that neither finishes its request nor
	// closes.
	fake.next(addrA)
	stalled := dialRaw(t, s.Addr())
	defer func() { _ = stalled.Close() }()
	resp, br, err := sendRequest(stalled, "GET / HTTP/1.1\r\nHost: x\r\n", 3*time.Second)
	if err != nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("over-cap connection = (%v, %v), want 429", resp, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	if n := l.refusals(); n != 1 {
		t.Fatalf("responders in flight = %d, want 1", n)
	}

	type stopResult struct {
		err      error
		joined   bool
		refusals int
	}
	results := make(chan stopResult, 2)
	start := time.Now()
	stopTG := common.NewTaskGroup(context.Background())
	for i := 0; i < 2; i++ {
		stopTG.Go(func(context.Context) {
			err := s.Stop()
			results <- stopResult{err, lingered.Load(), l.refusals()}
		})
	}
	for i := 0; i < 2; i++ {
		select {
		case r := <-results:
			if r.err != nil || !r.joined || r.refusals != 0 {
				t.Fatalf("Stop caller %d returned (err=%v, responder exited=%v, refusals=%d), want (nil, true, 0)", i, r.err, r.joined, r.refusals)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Stop did not return although it cancels in-flight refusals")
		}
	}
	stopTG.Stop()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("concurrent Stop took %v", d)
	}
	// A later Stop returns at once.
	start = time.Now()
	if err := s.Stop(); err != nil {
		t.Fatalf("Stop after Stop: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Stop after Stop took %v", d)
	}
	expectServerClosed(t, "refusal cut by Stop", stalled, br)
	if n := l.inUse(); n != 0 {
		t.Fatalf("global tokens in use after Stop = %d, want 0", n)
	}
}
