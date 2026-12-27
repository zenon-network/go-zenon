package libp2p

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"net"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

// sixToFourAddr builds a 6to4 (RFC 3056) address 2002:V4ADDR:<subnet>::<host>.
func sixToFourAddr(v4 net.IP, subnet uint16, host uint64) net.IP {
	ip := make(net.IP, net.IPv6len)
	ip[0], ip[1] = 0x20, 0x02
	copy(ip[2:6], v4.To4())
	binary.BigEndian.PutUint16(ip[6:8], subnet)
	binary.BigEndian.PutUint64(ip[8:16], host)
	return ip
}

// teredoAddr builds a Teredo (RFC 4380) address 2001:0:<server>:<flags>:<^port>:<^client>.
func teredoAddr(server, client net.IP, flags, port uint16) net.IP {
	ip := make(net.IP, net.IPv6len)
	ip[0], ip[1] = 0x20, 0x01
	copy(ip[4:8], server.To4())
	binary.BigEndian.PutUint16(ip[8:10], flags)
	binary.BigEndian.PutUint16(ip[10:12], ^port)
	c := client.To4()
	for i := 0; i < net.IPv4len; i++ {
		ip[12+i] = ^c[i]
	}
	return ip
}

func TestAddressBuildersMatchRFCLayouts(t *testing.T) {
	t.Parallel()
	// RFC 4380 / RFC 5991 canonical Teredo example: server 65.54.227.120,
	// cone flag, client 192.0.2.45:40000.
	want := net.ParseIP("2001:0:4136:e378:8000:63bf:3fff:fdd2")
	got := teredoAddr(net.ParseIP("65.54.227.120"), net.ParseIP("192.0.2.45"), 0x8000, 40000)
	if !got.Equal(want) {
		t.Fatalf("teredoAddr = %s, want %s", got, want)
	}
	want6to4 := net.ParseIP("2002:cb00:7105:1::1")
	if got := sixToFourAddr(net.ParseIP("203.0.113.5"), 1, 1); !got.Equal(want6to4) {
		t.Fatalf("sixToFourAddr = %s, want %s", got, want6to4)
	}
}

type originCase struct {
	name       string
	ip         string
	wantGroup  string
	wantExempt bool
}

func runOriginCases(t *testing.T, cases []originCase) {
	t.Helper()
	for _, tc := range cases {
		ip := net.ParseIP(tc.ip)
		if ip == nil {
			t.Fatalf("%s: bad test IP %q", tc.name, tc.ip)
		}
		g, ex := OriginGroupFromIP(ip)
		if g != tc.wantGroup || ex != tc.wantExempt {
			t.Errorf("%s: OriginGroupFromIP(%s) = (%q, %v), want (%q, %v)",
				tc.name, tc.ip, g, ex, tc.wantGroup, tc.wantExempt)
		}
	}
}

// TestOriginGroup6to4UsesEmbeddedIPv4Slash16 covers LUP-173 (#81): a 6to4
// address is grouped by the IPv4 /16 its tunnel terminates at, so it shares a
// bucket with native traffic from that /16.
func TestOriginGroup6to4UsesEmbeddedIPv4Slash16(t *testing.T) {
	t.Parallel()
	native, nativeExempt := OriginGroupFromIP(net.ParseIP("203.0.113.5"))
	if native != "ipv4:203.0.0.0/16" || nativeExempt {
		t.Fatalf("native 203.0.113.5 = (%q, %v)", native, nativeExempt)
	}
	runOriginCases(t, []originCase{
		{"6to4 203.0.113.1", "2002:cb00:7101::1", native, false},
		{"6to4 203.0.113.2", "2002:cb00:7102::1", native, false},
		{"6to4 203.0.255.255 other subnet/host", "2002:cb00:ffff:abcd:1:2:3:4", native, false},
		{"6to4 203.0.0.0", "2002:cb00:0000::1", native, false},
		{"6to4 neighbouring /16", "2002:cb01:7101::1", "ipv4:203.1.0.0/16", false},
		{"6to4 public 198.51.100.7", "2002:c633:6407::1", "ipv4:198.51.0.0/16", false},
	})
}

// TestOriginGroup6to4ExemptionIgnoresEmbeddedIPv4 guards the security
// requirement for LUP-173: an embedded private, loopback, link-local or
// unspecified IPv4 must not make a 6to4 address exempt. Such tunnels are
// invalid (RFC 3056/3964), and exempting them would remove the per-origin cap
// for anyone able to source a 2002::/16 address.
func TestOriginGroup6to4ExemptionIgnoresEmbeddedIPv4(t *testing.T) {
	t.Parallel()
	runOriginCases(t, []originCase{
		{"6to4 RFC1918 10.0.0.1", "2002:0a00:0001::1", "ipv4:10.0.0.0/16", false},
		{"6to4 loopback 127.0.0.1", "2002:7f00:0001::1", "ipv4:127.0.0.0/16", false},
		{"6to4 RFC1918 192.168.1.1", "2002:c0a8:0101::1", "ipv4:192.168.0.0/16", false},
		{"6to4 RFC1918 172.16.0.1", "2002:ac10:0001::1", "ipv4:172.16.0.0/16", false},
		{"6to4 link-local 169.254.1.1", "2002:a9fe:0101::1", "ipv4:169.254.0.0/16", false},
		{"6to4 unspecified 0.0.0.0", "2002:0000:0000::1", "ipv4:0.0.0.0/16", false},
	})
	// The same IPv4 addresses observed natively stay exempt. Exemption depends
	// only on the observed address, not on the group label.
	runOriginCases(t, []originCase{
		{"native 10.0.0.1", "10.0.0.1", "ipv4:10.0.0.0/16", true},
		{"native 127.0.0.1", "127.0.0.1", "ipv4:127.0.0.0/16", true},
		{"native 192.168.1.1", "192.168.1.1", "ipv4:192.168.0.0/16", true},
	})
}

// TestOriginGroupTeredoUsesClientIPv4Slash16 covers the Teredo sibling of
// LUP-173. The old /48 bucket included the client-chosen Teredo server IPv4
// (bytes 4..5). Teredo addresses are now grouped by the /16 of the client's
// mapped IPv4 (bytes 12..15, bit-inverted), which is where relays deliver
// traffic.
func TestOriginGroupTeredoUsesClientIPv4Slash16(t *testing.T) {
	t.Parallel()
	runOriginCases(t, []originCase{
		{"RFC 4380 example client 192.0.2.45", "2001:0:4136:e378:8000:63bf:3fff:fdd2", "ipv4:192.0.0.0/16", false},
	})
	native, _ := OriginGroupFromIP(net.ParseIP("203.0.113.5"))
	client := net.ParseIP("203.0.113.5")
	for _, server := range []string{"65.54.227.120", "1.1.1.1", "254.254.254.254", "10.0.0.1"} {
		ip := teredoAddr(net.ParseIP(server), client, 0x8000, 40000)
		g, ex := OriginGroupFromIP(ip)
		if g != native || ex {
			t.Errorf("Teredo %s (server %s) = (%q, %v), want (%q, false)", ip, server, g, ex, native)
		}
	}
	// Exemption comes from the outer 2001:0::/32 prefix only.
	for _, c := range []struct{ client, want string }{
		{"10.0.0.1", "ipv4:10.0.0.0/16"},
		{"127.0.0.1", "ipv4:127.0.0.0/16"},
		{"192.168.1.1", "ipv4:192.168.0.0/16"},
		{"169.254.1.1", "ipv4:169.254.0.0/16"},
	} {
		ip := teredoAddr(net.ParseIP("65.54.227.120"), net.ParseIP(c.client), 0, 1)
		g, ex := OriginGroupFromIP(ip)
		if g != c.want || ex {
			t.Errorf("Teredo client %s (%s) = (%q, %v), want (%q, false)", c.client, ip, g, ex, c.want)
		}
	}
}

// TestOriginGroupTunnelPrefixBoundaries pins the exact 2002::/16 and
// 2001:0::/32 prefixes. Neighbouring native IPv6 space keeps /48 grouping.
func TestOriginGroupTunnelPrefixBoundaries(t *testing.T) {
	t.Parallel()
	runOriginCases(t, []originCase{
		{"2003::/16 is native", "2003:cb00:7101::1", "ipv6:2003:cb00:7101::/48", false},
		{"2000::/16 is native", "2000:cb00:7101::1", "ipv6:2000:cb00:7101::/48", false},
		{"2102::/16 is native", "2102:cb00:7101::1", "ipv6:2102:cb00:7101::/48", false},
		{"0x2002 in 2nd hextet is native", "2a02:2002:cb00::1", "ipv6:2a02:2002:cb00::/48", false},
		{"2001:1::/32 is native", "2001:1:4136:e378:8000:63bf:3fff:fdd2", "ipv6:2001:1:4136::/48", false},
		{"2001:100::/32 is native", "2001:100:4136:e378:8000:63bf:3fff:fdd2", "ipv6:2001:100:4136::/48", false},
		{"2001:db8::/32 is native", "2001:db8:1234:5678:8000:63bf:3fff:fdd2", "ipv6:2001:db8:1234::/48", false},
		{"2000:0::/32 is native", "2000:0:4136:e378:8000:63bf:3fff:fdd2", "ipv6:2000:0:4136::/48", false},
	})
}

// TestOriginGroupNativeIPv6Unchanged confirms that native IPv6 keeps /48
// grouping and the existing exemption rules.
func TestOriginGroupNativeIPv6Unchanged(t *testing.T) {
	t.Parallel()
	runOriginCases(t, []originCase{
		{"doc prefix", "2001:db8:1234::1", "ipv6:2001:db8:1234::/48", false},
		{"doc prefix other /64", "2001:db8:1234:ffff::1", "ipv6:2001:db8:1234::/48", false},
		{"global", "2606:4700:1234::1", "ipv6:2606:4700:1234::/48", false},
		{"global same /48", "2606:4700:1234:5678:9abc:def0:1234:5678", "ipv6:2606:4700:1234::/48", false},
		{"global next /48", "2606:4700:1235::1", "ipv6:2606:4700:1235::/48", false},
		{"ULA exempt", "fd00:1234:5678::1", "ipv6:fd00:1234:5678::/48", true},
		{"link-local exempt", "fe80::1", "ipv6:fe80::/48", true},
		{"loopback exempt", "::1", "ipv6:::/48", true},
		{"unspecified exempt", "::", "ipv6:::/48", true},
	})
}

// TestOriginGroupOtherIPv4EmbeddingForms records how the remaining IPv4
// transition forms behave. IPv4-mapped addresses are plain IPv4. NAT64, SIIT,
// IPv4-compatible and ISATAP addresses each fit inside one /48, so they cannot
// be split and stay on /48 grouping.
func TestOriginGroupOtherIPv4EmbeddingForms(t *testing.T) {
	t.Parallel()
	runOriginCases(t, []originCase{
		// IPv4-mapped is the dual-stack socket representation of a real IPv4
		// peer and cannot appear as an on-wire IPv6 source (RFC 4291 §2.5.5.2).
		// It keeps IPv4 grouping and IPv4 exemption.
		{"v4-mapped public", "::ffff:203.0.113.5", "ipv4:203.0.0.0/16", false},
		{"v4-mapped RFC1918", "::ffff:10.0.0.1", "ipv4:10.0.0.0/16", true},
		{"v4-mapped loopback", "::ffff:127.0.0.1", "ipv4:127.0.0.0/16", true},
		// NAT64 well-known prefix: the whole /96 collapses into one group.
		{"NAT64 WKP public", "64:ff9b::cb00:7105", "ipv6:64:ff9b::/48", false},
		{"NAT64 WKP other /16", "64:ff9b::c633:6407", "ipv6:64:ff9b::/48", false},
		{"NAT64 WKP RFC1918", "64:ff9b::a00:1", "ipv6:64:ff9b::/48", false},
		// RFC 8215 local-use NAT64 prefix is itself a single /48.
		{"NAT64 local-use", "64:ff9b:1::cb00:7105", "ipv6:64:ff9b:1::/48", false},
		{"NAT64 local-use other", "64:ff9b:1:ffff::c633:6407", "ipv6:64:ff9b:1::/48", false},
		// SIIT IPv4-translated and deprecated IPv4-compatible both live in ::/48.
		{"SIIT translated", "::ffff:0:cb00:7105", "ipv6:::/48", false},
		{"IPv4-compatible", "::cb00:7105", "ipv6:::/48", false},
		// ISATAP embeds IPv4 in the interface identifier, which the /48 mask drops.
		{"ISATAP", "2001:db8:1234:5678:0:5efe:cb00:7105", "ipv6:2001:db8:1234::/48", false},
		{"ISATAP other v4", "2001:db8:1234:5678:200:5efe:c633:6407", "ipv6:2001:db8:1234::/48", false},
	})
}

// TestOriginGroupTunnelSplitResistance is the LUP-173 attack in miniature. An
// attacker holding one IPv4 /16 sweeps every 6to4 /48 it owns (65,536 /32s),
// plus random subnet and host bits. Every address must land in the single
// IPv4 /16 bucket. The old code produced 65,536 distinct "ipv6:2002:..." groups.
// Teredo gets the same sweep over its client-chosen server field.
func TestOriginGroupTunnelSplitResistance(t *testing.T) {
	t.Parallel()
	const want = "ipv4:203.0.0.0/16"
	rng := rand.New(rand.NewSource(81))

	groups := make(map[string]int)
	for i := 0; i < 1<<16; i++ {
		v4 := net.IPv4(203, 0, byte(i>>8), byte(i))
		ip := sixToFourAddr(v4, uint16(rng.Uint32()), rng.Uint64())
		g, ex := OriginGroupFromIP(ip)
		if ex {
			t.Fatalf("6to4 %s unexpectedly exempt", ip)
		}
		groups[g]++
	}
	if len(groups) != 1 || groups[want] != 1<<16 {
		t.Fatalf("6to4 sweep of one IPv4 /16 produced %d groups (want only %q): sample %v",
			len(groups), want, sampleKeys(groups, 3))
	}

	groups = make(map[string]int)
	client := net.ParseIP("203.0.113.5")
	for i := 0; i < 1<<16; i++ {
		server := net.IPv4(byte(i>>8), byte(i), byte(rng.Uint32()), byte(rng.Uint32()))
		c := net.IPv4(203, 0, byte(rng.Uint32()), byte(rng.Uint32()))
		if i == 0 {
			c = client
		}
		ip := teredoAddr(server, c, uint16(rng.Uint32()), uint16(rng.Uint32()))
		g, ex := OriginGroupFromIP(ip)
		if ex {
			t.Fatalf("Teredo %s unexpectedly exempt", ip)
		}
		groups[g]++
	}
	if len(groups) != 1 || groups[want] != 1<<16 {
		t.Fatalf("Teredo sweep of one client IPv4 /16 produced %d groups (want only %q): sample %v",
			len(groups), want, sampleKeys(groups, 3))
	}
}

func sampleKeys(m map[string]int, n int) []string {
	out := make([]string, 0, n)
	for k := range m {
		if len(out) == n {
			break
		}
		out = append(out, k)
	}
	return out
}

// TestOriginGroupMultiaddr6to4AndTeredo exercises the multiaddr entry points
// used by the server, OriginGroup and OriginGroupFromAddrs, with /ip6 6to4 and
// Teredo addresses.
func TestOriginGroupMultiaddr6to4AndTeredo(t *testing.T) {
	t.Parallel()
	mustMA := func(s string) ma.Multiaddr {
		t.Helper()
		a, err := ma.NewMultiaddr(s)
		if err != nil {
			t.Fatalf("NewMultiaddr(%q): %v", s, err)
		}
		return a
	}
	native, _ := OriginGroup(mustMA("/ip4/203.0.113.5/tcp/35995"))
	if native != "ipv4:203.0.0.0/16" {
		t.Fatalf("native multiaddr group = %q", native)
	}
	for _, tc := range []struct {
		addr       string
		wantGroup  string
		wantExempt bool
	}{
		{"/ip6/2002:cb00:7101::1/tcp/35995", native, false},
		{"/ip6/2002:cb00:7102::1/tcp/35995", native, false},
		{"/ip6/2002:cb00:7102::1/udp/35995/quic-v1", native, false},
		{"/ip6/2002:0a00:0001::1/tcp/35995", "ipv4:10.0.0.0/16", false},
		{"/ip6/2002:7f00:0001::1/tcp/35995", "ipv4:127.0.0.0/16", false},
		{"/ip6/2002:c0a8:0101::1/tcp/35995", "ipv4:192.168.0.0/16", false},
		{"/ip6/2001:0:4136:e378:8000:63bf:34ff:8efa/tcp/35995", native, false}, // Teredo client 203.0.113.5
		{"/ip6/2001:0:4136:e378:8000:63bf:3fff:fdd2/tcp/35995", "ipv4:192.0.0.0/16", false},
		{"/ip6/::ffff:203.0.113.5/tcp/35995", native, false},
		{"/ip6/2001:db8:1234::1/tcp/35995", "ipv6:2001:db8:1234::/48", false},
		{"/ip6/2606:4700:1234::1/tcp/35995", "ipv6:2606:4700:1234::/48", false},
		{"/ip6/2002:cb00:7101::1/tcp/35995/p2p-circuit", OriginRelayed, false},
	} {
		a := mustMA(tc.addr)
		g, ex := OriginGroup(a)
		if g != tc.wantGroup || ex != tc.wantExempt {
			t.Errorf("OriginGroup(%s) = (%q, %v), want (%q, %v)", tc.addr, g, ex, tc.wantGroup, tc.wantExempt)
		}
		g, ex = OriginGroupFromAddrs([]ma.Multiaddr{a}, false)
		if g != tc.wantGroup || ex != tc.wantExempt {
			t.Errorf("OriginGroupFromAddrs(%s, false) = (%q, %v), want (%q, %v)", tc.addr, g, ex, tc.wantGroup, tc.wantExempt)
		}
		// Bootstrap peers are exempt whatever their address.
		if g, ex = OriginGroupFromAddrs([]ma.Multiaddr{a}, true); g != tc.wantGroup || !ex {
			t.Errorf("OriginGroupFromAddrs(%s, true) = (%q, %v), want (%q, true)", tc.addr, g, ex, tc.wantGroup)
		}
	}
}

// originCapConn and originCapStream are minimal fakes for driving
// handleInboundStream's admission checks on an unstarted server. Only the
// methods those checks use are implemented. Any other call hits the nil
// embedded interface and panics.
type originCapConn struct {
	network.Conn
	remotePeer peer.ID
	remoteMA   ma.Multiaddr
}

func (c *originCapConn) RemotePeer() peer.ID           { return c.remotePeer }
func (c *originCapConn) RemoteMultiaddr() ma.Multiaddr { return c.remoteMA }

type originCapStream struct {
	network.Stream
	conn   *originCapConn
	out    bytes.Buffer
	closed bool
	reset  bool
}

func (s *originCapStream) Conn() network.Conn                           { return s.conn }
func (s *originCapStream) Write(p []byte) (int, error)                  { return s.out.Write(p) }
func (s *originCapStream) SetDeadline(time.Time) error                  { return nil }
func (s *originCapStream) SetWriteDeadline(time.Time) error             { return nil }
func (s *originCapStream) Close() error                                 { s.closed = true; return nil }
func (s *originCapStream) Reset() error                                 { s.reset = true; return nil }
func (s *originCapStream) ResetWithError(network.StreamErrorCode) error { s.reset = true; return nil }

// TestInboundOriginCap6to4SharesNativeIPv4Bucket drives the real inbound
// admission path. Once the native ipv4:203.0.0.0/16 bucket is full, inbound
// streams from 6to4 or Teredo sources tunnelling to that /16 must be refused
// with DiscTooManyPeers, not admitted under a fresh IPv6 /48 bucket. 6to4
// sources that embed private or loopback IPv4 must also be capped, unlike
// native private IPv4, which stays exempt.
func TestInboundOriginCap6to4SharesNativeIPv4Bucket(t *testing.T) {
	t.Parallel()
	s, err := NewServer(ServerConfig{Key: mustKey(t), MaxPeers: 60, MinConnectedPeers: 16})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if s.maxInboundPerOrigin != 11 {
		t.Fatalf("maxInboundPerOrigin = %d, want 11", s.maxInboundPerOrigin)
	}
	// Model full buckets: 11 native peers already admitted from each /16.
	for _, g := range []string{"ipv4:203.0.0.0/16", "ipv4:10.0.0.0/16", "ipv4:127.0.0.0/16", "ipv4:192.168.0.0/16"} {
		s.originCounts[g] = s.maxInboundPerOrigin
	}

	inbound := func(addr string) *originCapStream {
		t.Helper()
		a, err := ma.NewMultiaddr(addr)
		if err != nil {
			t.Fatalf("NewMultiaddr(%q): %v", addr, err)
		}
		st := &originCapStream{conn: &originCapConn{remotePeer: mustPeerID(t), remoteMA: a}}
		s.handleInboundStream(st)
		s.mu.RLock()
		inFlight := len(s.inFlightOriginCounts) + len(s.inFlightHandshakes)
		s.mu.RUnlock()
		if inFlight != 0 {
			t.Fatalf("%s: in-flight accounting leaked (%d entries)", addr, inFlight)
		}
		return st
	}
	assertRefused := func(addr string) {
		t.Helper()
		st := inbound(addr)
		if !st.closed || st.reset {
			t.Fatalf("%s: admitted past a full origin bucket (closed=%v reset=%v)", addr, st.closed, st.reset)
		}
		msg, err := ReadStreamFrame(bytes.NewReader(st.out.Bytes()), HandshakePayloadCap)
		if err != nil {
			t.Fatalf("%s: reading disc frame: %v", addr, err)
		}
		if msg.Code != p2p.DiscMsgCode {
			t.Fatalf("%s: first frame code = %#x, want disc %#x", addr, msg.Code, p2p.DiscMsgCode)
		}
		reason, err := p2p.DecodeDiscReason(msg.Payload)
		if err != nil || reason != p2p.DiscTooManyPeers {
			t.Fatalf("%s: disc reason = %v (err %v), want DiscTooManyPeers", addr, reason, err)
		}
	}
	assertAdmitted := func(addr string) {
		t.Helper()
		st := inbound(addr)
		// An unstarted server lets the stream through the admission checks into
		// setupStream, which resets it without writing (tg/host are nil).
		if !st.reset || st.closed || st.out.Len() != 0 {
			t.Fatalf("%s: expected admission past origin cap (closed=%v reset=%v wrote=%d)",
				addr, st.closed, st.reset, st.out.Len())
		}
	}

	// Controls: the harness can tell admission from refusal.
	assertRefused("/ip4/203.0.113.5/tcp/35995")
	assertAdmitted("/ip6/2606:4700:1234::1/tcp/35995")
	assertAdmitted("/ip4/10.0.0.1/tcp/35995")     // native private: exempt
	assertAdmitted("/ip4/127.0.0.1/tcp/35995")    // native loopback: exempt
	assertAdmitted("/ip4/198.51.100.7/tcp/35995") // other public /16 has room

	// LUP-173: 6to4/Teredo sources tunnelling to the full IPv4 /16.
	assertRefused("/ip6/2002:cb00:7101::1/tcp/35995")
	assertRefused("/ip6/2002:cb00:7102::1/tcp/35995")
	assertRefused("/ip6/2002:cb00:ffff:1234::5/tcp/35995")
	assertRefused("/ip6/2001:0:4136:e378:8000:63bf:34ff:8efa/tcp/35995")
	assertRefused("/ip6/2001:0:101:101:8000:63bf:34ff:8efa/tcp/35995")

	// 6to4 embedding private/loopback IPv4 gets no exemption.
	assertRefused("/ip6/2002:0a00:0001::1/tcp/35995")
	assertRefused("/ip6/2002:7f00:0001::1/tcp/35995")
	assertRefused("/ip6/2002:c0a8:0101::1/tcp/35995")

	// Below the cap, 6to4/Teredo sources are admitted, so the fix is not a
	// blanket rejection. The neighbouring ipv4:203.1.0.0/16 bucket has exactly
	// one free slot. Admission fails in setupStream and releases its in-flight
	// slot, so each case sees the same free slot.
	const neighbour = "ipv4:203.1.0.0/16"
	s.originCounts[neighbour] = s.maxInboundPerOrigin - 1
	for _, addr := range []string{
		"/ip6/2002:cb01:7105::1/tcp/35995",                    // 6to4 for 203.1.113.5
		"/ip6/2001:0:4136:e378:8000:63bf:34fe:8efa/tcp/35995", // Teredo client 203.1.113.5
	} {
		a, err := ma.NewMultiaddr(addr)
		if err != nil {
			t.Fatalf("NewMultiaddr(%q): %v", addr, err)
		}
		if g, ex := OriginGroup(a); g != neighbour || ex {
			t.Fatalf("OriginGroup(%s) = (%q, %v), want (%q, false)", addr, g, ex, neighbour)
		}
		assertAdmitted(addr)
	}
}
