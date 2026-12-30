package legacy

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

// LUP-172 (issue #37): sender-aware filtering of node records relayed in PacketNeighbors.

// ip4 returns the 4-byte form of an IPv4 literal; ip16 returns the 16-byte form of any
// literal, so IPv4 literals come back as IPv4-mapped IPv6 (::ffff:a.b.c.d).
func ip4(s string) net.IP { return net.ParseIP(s).To4() }

func ip16(s string) net.IP { return net.ParseIP(s).To16() }

func mustPrefixes(ps ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ps))
	for i, p := range ps {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

// relaySenders are representative sender addresses for each trust class. Every
// representation of a class must behave identically.
var relaySenders = []struct {
	class string // senderTrust.String(): "public", "lan" or "loopback"
	ip    net.IP
}{
	{"public", ip4("8.8.8.8")},
	{"public", ip16("8.8.8.8")}, // IPv4-mapped public
	{"public", ip16("2606:4700:4700::1111")},
	{"public", ip16("64:ff9b::808:808")},         // NAT64 of a public IPv4
	{"public", ip16("64:ff9b::a00:14")},          // NAT64 of 10.0.0.20: the translator's network, not ours
	{"public", ip16("64:ff9b::7f00:1")},          // NAT64 of 127.0.0.1
	{"public", ip16("64:ff9b:1::a00:14")},        // RFC 8215 local-use translation
	{"public", ip16("64:ff9b:1:ffff::c0a8:101")}, // local-use translation of 192.168.1.1
	{"public", ip4("100.64.0.20")},               // RFC 6598 shared CGNAT space
	{"public", ip4("100.127.255.254")},
	{"public", ip16("100.64.0.20")}, // IPv4-mapped CGNAT
	{"public", ip16("fec0::20")},    // deprecated site-local
	{"public", ip16("::a00:14")},    // IPv4-compatible 10.0.0.20
	{"public", ip4("192.0.2.7")},    // special-purpose senders get no extra trust
	{"public", ip4("192.0.0.9")},
	{"public", ip16("2001:db8::7")},
	{"public", ip16("2002:a00:1::1")}, // 6to4 tunnels arrive over the internet
	{"public", nil},                   // unknown sender
	{"public", net.IP{}},
	{"public", net.IP{10, 0, 0}}, // malformed
	{"public", ip4("224.0.0.1")}, // invalid sender
	{"public", ip4("0.0.0.0")},   // invalid sender
	{"public", ip16("::")},       // invalid sender
	{"lan", ip4("10.0.0.1")},     // RFC 1918
	{"lan", ip16("10.0.0.1")},    // IPv4-mapped private
	{"lan", ip4("172.16.0.1")},   // RFC 1918
	{"lan", ip4("172.31.255.254")},
	{"lan", ip4("192.168.1.20")},  // RFC 1918
	{"lan", ip4("169.254.10.1")},  // IPv4 link-local
	{"lan", ip16("169.254.10.1")}, // IPv4-mapped link-local
	{"lan", ip16("fc00::20")},     // ULA
	{"lan", ip16("fd00::20")},     // ULA
	{"lan", ip16("fe80::20")},     // IPv6 link-local
	{"loopback", ip4("127.0.0.1")},
	{"loopback", ip4("127.1.2.3")},
	{"loopback", ip16("127.0.0.1")}, // IPv4-mapped loopback
	{"loopback", ip16("::1")},
}

// relayIPCases lists relayed destinations with the expected checkRelayIP error for each
// sender trust class (no attached prefixes, so no directed-broadcast rejection).
var relayIPCases = []struct {
	name                          string
	ip                            net.IP
	scope                         ipScope
	fromPublic, fromLAN, fromLoop error
}{
	// Invalid targets: rejected from every sender.
	{"nil", nil, ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"empty", net.IP{}, ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"3-byte", net.IP{10, 0, 0}, ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"5-byte", net.IP{10, 0, 0, 1, 2}, ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"v4 unspecified", ip4("0.0.0.0"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"v4 this-network", ip4("0.1.2.3"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"v4 limited broadcast", ip4("255.255.255.255"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"v4 multicast", ip4("224.0.0.1"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"v4 multicast top", ip4("239.255.255.250"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"mapped unspecified", ip16("0.0.0.0"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"mapped broadcast", ip16("255.255.255.255"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"mapped multicast", ip16("224.0.0.251"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"v6 unspecified", ip16("::"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"v6 all-nodes multicast", ip16("ff02::1"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"v6 site multicast", ip16("ff05::2"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"v6 global multicast", ip16("ff0e::1"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},
	{"nat64 of multicast", ip16("64:ff9b::e000:1"), ipScopeInvalid, errRelayInvalidIP, errRelayInvalidIP, errRelayInvalidIP},

	// Loopback: only a loopback sender may relay it.
	{"v4 loopback", ip4("127.0.0.1"), ipScopeLoopback, errRelayLoopback, errRelayLoopback, nil},
	{"v4 loopback /8", ip4("127.255.255.254"), ipScopeLoopback, errRelayLoopback, errRelayLoopback, nil},
	{"mapped loopback", ip16("127.0.0.1"), ipScopeLoopback, errRelayLoopback, errRelayLoopback, nil},
	{"v6 loopback", ip16("::1"), ipScopeLoopback, errRelayLoopback, errRelayLoopback, nil},
	{"nat64 of loopback", ip16("64:ff9b::7f00:1"), ipScopeLoopback, errRelayLoopback, errRelayLoopback, nil},

	// LAN: only a LAN or loopback sender may relay it.
	{"v4 10/8", ip4("10.0.0.1"), ipScopeLAN, errRelayLAN, nil, nil},
	{"v4 172.16/12 low", ip4("172.16.0.0"), ipScopeLAN, errRelayLAN, nil, nil},
	{"v4 172.16/12 high", ip4("172.31.255.255"), ipScopeLAN, errRelayLAN, nil, nil},
	{"v4 192.168/16", ip4("192.168.1.1"), ipScopeLAN, errRelayLAN, nil, nil},
	{"v4 CGNAT low", ip4("100.64.0.0"), ipScopeLAN, errRelayLAN, nil, nil},
	{"v4 CGNAT high", ip4("100.127.255.255"), ipScopeLAN, errRelayLAN, nil, nil},
	{"v4 link-local metadata", ip4("169.254.169.254"), ipScopeLAN, errRelayLAN, nil, nil},
	{"mapped 10/8", ip16("10.0.0.1"), ipScopeLAN, errRelayLAN, nil, nil},
	{"mapped link-local", ip16("169.254.169.254"), ipScopeLAN, errRelayLAN, nil, nil},
	{"mapped CGNAT", ip16("100.100.100.100"), ipScopeLAN, errRelayLAN, nil, nil},
	{"v6 ULA fc", ip16("fc00::1"), ipScopeLAN, errRelayLAN, nil, nil},
	{"v6 ULA fd", ip16("fd12:3456:789a::1"), ipScopeLAN, errRelayLAN, nil, nil},
	{"v6 link-local", ip16("fe80::1"), ipScopeLAN, errRelayLAN, nil, nil},
	{"v6 site-local", ip16("fec0::1"), ipScopeLAN, errRelayLAN, nil, nil},
	{"v6 local-use nat64", ip16("64:ff9b:1::a00:1"), ipScopeLAN, errRelayLAN, nil, nil},
	{"nat64 of 10/8", ip16("64:ff9b::a00:1"), ipScopeLAN, errRelayLAN, nil, nil},
	{"nat64 of link-local", ip16("64:ff9b::a9fe:a9fe"), ipScopeLAN, errRelayLAN, nil, nil},

	// Special-purpose: only a LAN or loopback sender may relay it.
	{"v4 TEST-NET-1", ip4("192.0.2.1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v4 TEST-NET-2", ip4("198.51.100.1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v4 TEST-NET-3", ip4("203.0.113.1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v4 benchmarking", ip4("198.19.255.255"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v4 IETF protocol", ip4("192.0.0.8"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v4 6to4 relay anycast", ip4("192.88.99.1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v4 AS112", ip4("192.175.48.1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v4 reserved", ip4("240.0.0.1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v4 reserved high", ip4("255.255.255.254"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"mapped TEST-NET-3", ip16("203.0.113.5"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v6 documentation", ip16("2001:db8::1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v6 documentation 3fff", ip16("3fff::1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v6 6to4", ip16("2002:a00:1::1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v6 teredo", ip16("2001::1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v6 ORCHIDv2", ip16("2001:20::1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v6 discard", ip16("100::1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v6 ipv4-compatible", ip16("::a00:1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v6 ipv4-compatible loopback", ip16("::7f00:1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v6 SRv6 SID", ip16("5f00::1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"v6 outside 2000::/3", ip16("4000::1"), ipScopeSpecial, errRelaySpecial, nil, nil},
	{"nat64 of TEST-NET-1", ip16("64:ff9b::c000:201"), ipScopeSpecial, errRelaySpecial, nil, nil},

	// Globally routable: accepted from every sender.
	{"v4 public", ip4("8.8.8.8"), ipScopePublic, nil, nil, nil},
	{"v4 below CGNAT", ip4("100.63.255.255"), ipScopePublic, nil, nil, nil},
	{"v4 above CGNAT", ip4("100.128.0.0"), ipScopePublic, nil, nil, nil},
	{"v4 below 172.16/12", ip4("172.15.255.255"), ipScopePublic, nil, nil, nil},
	{"v4 above 172.16/12", ip4("172.32.0.0"), ipScopePublic, nil, nil, nil},
	{"v4 192.0.1.x", ip4("192.0.1.1"), ipScopePublic, nil, nil, nil},
	{"v4 1.0.0.1", ip4("1.0.0.1"), ipScopePublic, nil, nil, nil},
	{"v4 223.255.255.255", ip4("223.255.255.255"), ipScopePublic, nil, nil, nil},
	{"mapped public", ip16("8.8.8.8"), ipScopePublic, nil, nil, nil},
	{"v6 public", ip16("2606:4700:4700::1111"), ipScopePublic, nil, nil, nil},
	{"v6 public 2a00", ip16("2a00:1450:4001::1"), ipScopePublic, nil, nil, nil},
	{"v6 IANA 2001:200", ip16("2001:200::1"), ipScopePublic, nil, nil, nil},
	{"nat64 of public", ip16("64:ff9b::808:808"), ipScopePublic, nil, nil, nil},
}

func TestRelaySenderTrustClassification(t *testing.T) {
	t.Parallel()
	for _, s := range relaySenders {
		if got := classifySenderTrust(s.ip); got.String() != s.class {
			t.Errorf("classifySenderTrust(%v) = %s, want %s", s.ip, got, s.class)
		}
	}
}

func TestRelayDestinationScopeClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range relayIPCases {
		if got := classifyIPScope(tc.ip); got != tc.scope {
			t.Errorf("classifyIPScope(%s %v) = %s, want %s", tc.name, tc.ip, got, tc.scope)
		}
	}
}

func TestCheckRelayIPSenderMatrix(t *testing.T) {
	t.Parallel()
	for _, tc := range relayIPCases {
		for _, s := range relaySenders {
			var want error
			switch s.class {
			case "public":
				want = tc.fromPublic
			case "lan":
				want = tc.fromLAN
			case "loopback":
				want = tc.fromLoop
			}
			if got := checkRelayIP(s.ip, tc.ip, nil); !errors.Is(got, want) {
				t.Errorf("checkRelayIP(sender %s %v, %s %v) = %v, want %v", s.class, s.ip, tc.name, tc.ip, got, want)
			}
		}
	}
}

// TestCheckRelayIPTranslatedAndCGNATSendersArePublic pins Codex finding 1: NAT64
// (well-known and local-use) and RFC 6598 CGNAT senders are destinations a LAN peer may
// name, but they never earn LAN sender trust themselves.
func TestCheckRelayIPTranslatedAndCGNATSendersArePublic(t *testing.T) {
	t.Parallel()
	senders := []net.IP{
		ip16("64:ff9b:1::a00:14"),        // local-use NAT64 of 10.0.0.20
		ip16("64:ff9b:1::1"),             // local-use NAT64
		ip16("64:ff9b:1:ffff::c0a8:101"), // local-use NAT64 of 192.168.1.1
		ip16("64:ff9b::a00:14"),          // well-known NAT64 of 10.0.0.20
		ip16("64:ff9b::a9fe:a9fe"),       // well-known NAT64 of 169.254.169.254
		ip16("64:ff9b::7f00:1"),          // well-known NAT64 of 127.0.0.1
		ip4("100.64.0.1"),                // RFC 6598 CGNAT
		ip4("100.100.100.100"),           // RFC 6598 CGNAT
		ip4("100.127.255.254"),           // RFC 6598 CGNAT
		ip16("100.64.0.1"),               // IPv4-mapped CGNAT
		ip16("fec0::1"),                  // deprecated site-local
		ip4("192.0.0.9"),                 // special-use
		ip16("2001:db8::1"),              // special-use
		ip16("2606:4700:4700::1111"),     // public
		ip16("64:ff9b:1:0:0:0:6440:1"),   // local-use NAT64 of 100.64.0.1
		ip16("64:ff9b::6440:1"),          // well-known NAT64 of 100.64.0.1
		ip16("100.127.0.1"),              // IPv4-mapped CGNAT, high
	}
	targets := []struct {
		ip   net.IP
		want error
	}{
		{ip4("127.0.0.1"), errRelayLoopback},
		{ip16("::1"), errRelayLoopback},
		{ip4("10.0.0.1"), errRelayLAN},
		{ip4("172.16.0.1"), errRelayLAN},
		{ip4("192.168.1.1"), errRelayLAN},
		{ip16("192.168.1.1"), errRelayLAN},
		{ip4("169.254.169.254"), errRelayLAN},
		{ip4("100.64.0.2"), errRelayLAN},
		{ip16("fd00::1"), errRelayLAN},
		{ip16("fe80::1"), errRelayLAN},
		{ip16("64:ff9b:1::a00:1"), errRelayLAN},
		{ip16("64:ff9b::a00:1"), errRelayLAN},
		{ip4("192.0.2.1"), errRelaySpecial},
		{ip4("192.0.0.9"), errRelaySpecial},
		{ip16("2001:db8::1"), errRelaySpecial},
		{ip4("8.8.8.8"), nil},
		{ip16("2606:4700:4700::1111"), nil},
	}
	for _, s := range senders {
		if got := classifySenderTrust(s); got != senderTrustPublic {
			t.Errorf("classifySenderTrust(%v) = %s, want public", s, got)
		}
		for _, tc := range targets {
			if got := checkRelayIP(s, tc.ip, nil); !errors.Is(got, tc.want) {
				t.Errorf("checkRelayIP(sender %v, %v) = %v, want %v", s, tc.ip, got, tc.want)
			}
		}
	}

	// Contrast: genuine RFC 1918 / ULA / link-local senders may relay LAN destinations,
	// including CGNAT and translated ones, but still not loopback.
	for _, s := range []net.IP{ip4("10.0.0.20"), ip4("172.16.0.20"), ip4("192.168.1.20"), ip16("fd00::20"), ip4("169.254.1.1"), ip16("fe80::20")} {
		for _, tgt := range []net.IP{ip4("10.0.0.1"), ip4("100.64.0.2"), ip16("64:ff9b:1::a00:1"), ip16("fd00::1"), ip4("192.0.2.1")} {
			if err := checkRelayIP(s, tgt, nil); err != nil {
				t.Errorf("checkRelayIP(LAN sender %v, %v) = %v, want nil", s, tgt, err)
			}
		}
		if err := checkRelayIP(s, ip4("127.0.0.1"), nil); !errors.Is(err, errRelayLoopback) {
			t.Errorf("checkRelayIP(LAN sender %v, 127.0.0.1) = %v, want %v", s, err, errRelayLoopback)
		}
	}
}

// TestRelaySpecialUseExclusionPolicy pins Codex finding 5: the IANA IETF protocol
// assignment blocks 192.0.0.0/24 and 2001::/23 are excluded whole, including the
// anycast service entries IANA marks globally reachable (PCP, TURN, AMT, AS112-v6,
// ORCHIDv2). No validator runs on those addresses, so a public peer may never relay
// them; the documented local-sender deviation still applies.
func TestRelaySpecialUseExclusionPolicy(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		ip    net.IP
		scope ipScope
	}{
		{"192.0.0.0/24 start", ip4("192.0.0.0"), ipScopeSpecial},
		{"IPv4 service continuity", ip4("192.0.0.1"), ipScopeSpecial},
		{"PCP anycast v4 (IANA globally reachable)", ip4("192.0.0.9"), ipScopeSpecial},
		{"TURN anycast v4 (IANA globally reachable)", ip4("192.0.0.10"), ipScopeSpecial},
		{"NAT64/DNS64 discovery", ip4("192.0.0.170"), ipScopeSpecial},
		{"192.0.0.0/24 end", ip4("192.0.0.255"), ipScopeSpecial},
		{"mapped PCP anycast", ip16("192.0.0.9"), ipScopeSpecial},
		{"below 192.0.0.0/24", ip4("191.255.255.255"), ipScopePublic},
		{"above 192.0.0.0/24", ip4("192.0.1.0"), ipScopePublic},

		{"Teredo", ip16("2001::1"), ipScopeSpecial},
		{"PCP anycast v6 (IANA globally reachable)", ip16("2001:1::1"), ipScopeSpecial},
		{"TURN anycast v6 (IANA globally reachable)", ip16("2001:1::2"), ipScopeSpecial},
		{"benchmarking v6", ip16("2001:2::1"), ipScopeSpecial},
		{"AMT (IANA globally reachable)", ip16("2001:3::1"), ipScopeSpecial},
		{"AS112-v6 (IANA globally reachable)", ip16("2001:4:112::1"), ipScopeSpecial},
		{"ORCHIDv2 (IANA globally reachable)", ip16("2001:20::1"), ipScopeSpecial},
		{"2001::/23 end", ip16("2001:1ff:ffff:ffff:ffff:ffff:ffff:ffff"), ipScopeSpecial},
		{"below 2001::/23", ip16("2000:ffff:ffff:ffff:ffff:ffff:ffff:ffff"), ipScopePublic},
		{"above 2001::/23", ip16("2001:200::1"), ipScopePublic},
	}
	for _, tc := range cases {
		if got := classifyIPScope(tc.ip); got != tc.scope {
			t.Errorf("%s: classifyIPScope(%v) = %s, want %s", tc.name, tc.ip, got, tc.scope)
		}
		wantPublic := error(nil)
		if tc.scope == ipScopeSpecial {
			wantPublic = errRelaySpecial
		}
		if got := checkRelayIP(ip4("8.8.8.8"), tc.ip, nil); !errors.Is(got, wantPublic) {
			t.Errorf("%s: checkRelayIP(public sender, %v) = %v, want %v", tc.name, tc.ip, got, wantPublic)
		}
		if got := checkRelayIP(ip4("10.0.0.1"), tc.ip, nil); got != nil {
			t.Errorf("%s: checkRelayIP(LAN sender, %v) = %v, want nil", tc.name, tc.ip, got)
		}
	}
}

func TestCheckRelayNode(t *testing.T) {
	t.Parallel()
	id := mustKey(t).NodeID()
	loop := ip4("127.0.0.1")
	cases := []struct {
		name   string
		sender net.IP
		node   *p2p.Enode
		local  []netip.Prefix
		want   error
	}{
		{"nil node", loop, nil, nil, errRelayInvalidIP},
		{"zero UDP port", loop, &p2p.Enode{ID: id, IP: ip4("8.8.8.8"), UDP: 0, TCP: 30303}, nil, errRelayZeroPort},
		{"zero UDP port beats IP check", ip4("8.8.8.8"), &p2p.Enode{ID: id, IP: loop, UDP: 0, TCP: 30303}, nil, errRelayZeroPort},
		{"zero TCP port allowed", loop, &p2p.Enode{ID: id, IP: ip4("8.8.8.8"), UDP: 30303, TCP: 0}, nil, nil},
		{"public relays loopback", ip4("8.8.8.8"), &p2p.Enode{ID: id, IP: loop, UDP: 30303}, nil, errRelayLoopback},
		{"public relays LAN", ip4("8.8.8.8"), &p2p.Enode{ID: id, IP: ip4("10.0.0.1"), UDP: 30303}, nil, errRelayLAN},
		{"CGNAT relays LAN", ip4("100.64.0.1"), &p2p.Enode{ID: id, IP: ip4("10.0.0.1"), UDP: 30303}, nil, errRelayLAN},
		{"loopback relays loopback", loop, &p2p.Enode{ID: id, IP: ip4("127.0.0.2"), UDP: 30303}, nil, nil},
		{"multicast", loop, &p2p.Enode{ID: id, IP: ip4("224.0.0.1"), UDP: 30303}, nil, errRelayInvalidIP},
		{"attached /24 broadcast", ip4("172.18.0.2"), &p2p.Enode{ID: id, IP: ip4("172.18.0.255"), UDP: 30303}, mustPrefixes("172.18.0.0/24"), errRelayBroadcast},
		{"attached /16 host", ip4("172.18.0.2"), &p2p.Enode{ID: id, IP: ip4("172.18.0.255"), UDP: 30303}, mustPrefixes("172.18.0.0/16"), nil},
	}
	for _, tc := range cases {
		if got := checkRelayNode(tc.sender, tc.node, tc.local); !errors.Is(got, tc.want) {
			t.Errorf("%s: checkRelayNode = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestRelayIsDirectedBroadcast pins Codex finding 4 at the helper level: whether an
// address is a broadcast address depends on the prefix it is attached under.
func TestRelayIsDirectedBroadcast(t *testing.T) {
	t.Parallel()
	cases := []struct {
		ip    string
		local []string
		want  bool
	}{
		{"172.18.0.255", []string{"172.18.0.0/24"}, true},    // directed broadcast of a /24
		{"172.18.0.255", []string{"172.18.0.0/16"}, false},   // ordinary host of a /16
		{"172.18.0.255", []string{"172.18.0.254/31"}, false}, // RFC 3021 point-to-point
		{"172.18.0.255", []string{"172.18.0.255/32"}, false}, // host route
		{"172.18.0.254", []string{"172.18.0.254/31"}, false},
		{"172.18.255.255", []string{"172.18.0.0/16"}, true},
		{"172.18.0.0", []string{"172.18.0.0/24"}, true},  // network address
		{"172.18.0.0", []string{"172.18.0.0/16"}, true},  // network address
		{"172.18.1.0", []string{"172.18.0.0/16"}, false}, // ordinary host of a /16
		{"172.18.1.0", []string{"172.18.0.0/24"}, false}, // not on the attached subnet
		{"172.18.1.255", []string{"172.18.0.0/24"}, false},
		{"10.0.0.3", []string{"10.0.0.0/30"}, true},
		{"10.0.0.0", []string{"10.0.0.0/30"}, true},
		{"10.0.0.2", []string{"10.0.0.0/30"}, false},
		{"127.255.255.255", []string{"127.0.0.0/8"}, true},
		{"8.8.8.7", []string{"8.8.8.0/29"}, true}, // public subnet
		{"8.8.8.6", []string{"8.8.8.0/29"}, false},
		{"172.18.0.255", []string{"10.0.0.0/8", "fd00::/64", "172.18.0.0/24"}, true},
		{"172.18.0.255", nil, false},
		{"fd00::ff", []string{"172.18.0.0/24", "fd00::/120"}, false}, // IPv6 has no broadcast
	}
	for _, tc := range cases {
		if got := isDirectedBroadcast(netip.MustParseAddr(tc.ip), mustPrefixes(tc.local...)); got != tc.want {
			t.Errorf("isDirectedBroadcast(%s, %v) = %v, want %v", tc.ip, tc.local, got, tc.want)
		}
	}
}

// TestCheckRelayIPDirectedBroadcastDependsOnAttachedPrefix: the same relayed IP from the
// same LAN or loopback sender is rejected as a broadcast address under an attached /24
// and accepted as a host under an attached /16, /31 or /32.
func TestCheckRelayIPDirectedBroadcastDependsOnAttachedPrefix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		local []netip.Prefix
		want  error
	}{
		{"/24 broadcast", mustPrefixes("172.18.0.0/24"), errRelayBroadcast},
		{"/16 host", mustPrefixes("172.18.0.0/16"), nil},
		{"/31 point-to-point", mustPrefixes("172.18.0.254/31"), nil},
		{"/32 host route", mustPrefixes("172.18.0.255/32"), nil},
		{"unattached", mustPrefixes("10.0.0.0/8"), nil},
		{"no prefixes", nil, nil},
	}
	for _, tc := range cases {
		for _, target := range []net.IP{ip4("172.18.0.255"), ip16("172.18.0.255")} {
			for _, sender := range []net.IP{ip4("172.18.0.2"), ip16("172.18.0.2"), ip4("10.0.0.1"), ip4("127.0.0.1")} {
				if got := checkRelayIP(sender, target, tc.local); !errors.Is(got, tc.want) {
					t.Errorf("%s: checkRelayIP(sender %v, %v) = %v, want %v", tc.name, sender, target, got, tc.want)
				}
			}
		}
	}
	// A directed broadcast of an attached public subnet is rejected even though a public
	// sender may otherwise relay public destinations; its neighbor host is not.
	local := mustPrefixes("8.8.8.0/29")
	if got := checkRelayIP(ip4("1.1.1.1"), ip4("8.8.8.7"), local); !errors.Is(got, errRelayBroadcast) {
		t.Errorf("public subnet broadcast from public sender = %v, want %v", got, errRelayBroadcast)
	}
	if got := checkRelayIP(ip4("1.1.1.1"), ip4("8.8.8.6"), local); got != nil {
		t.Errorf("public subnet host from public sender = %v, want nil", got)
	}
	// The limited broadcast stays invalid with or without attached prefixes.
	if got := checkRelayIP(ip4("127.0.0.1"), ip4("255.255.255.255"), mustPrefixes("172.18.0.0/16")); !errors.Is(got, errRelayInvalidIP) {
		t.Errorf("limited broadcast = %v, want %v", got, errRelayInvalidIP)
	}
}

func TestRelayIPv4InterfacePrefixes(t *testing.T) {
	t.Parallel()
	addrs := []net.Addr{
		&net.IPNet{IP: net.IPv4(172, 18, 0, 1), Mask: net.CIDRMask(24, 32)}, // 16-byte IP, 4-byte mask (Linux)
		&net.IPNet{IP: ip4("10.1.2.3"), Mask: net.CIDRMask(8, 32)},          // 4-byte IP
		&net.IPNet{IP: ip16("192.168.7.9"), Mask: net.CIDRMask(120, 128)},   // mapped IP, 128-bit mask
		&net.IPNet{IP: ip4("172.20.0.254"), Mask: net.CIDRMask(31, 32)},     // point-to-point
		&net.IPNet{IP: ip4("127.0.0.1"), Mask: net.CIDRMask(8, 32)},         // loopback
		&net.IPNet{IP: ip16("fd00::1"), Mask: net.CIDRMask(64, 128)},        // IPv6: skipped
		&net.IPNet{IP: ip4("10.9.9.9"), Mask: net.IPMask{255, 0, 255, 0}},   // non-canonical: skipped
		&net.IPNet{IP: ip16("192.168.8.1"), Mask: net.CIDRMask(64, 128)},    // mapped, mask < 96: skipped
		&net.IPNet{IP: net.IP{1, 2, 3}, Mask: net.CIDRMask(8, 32)},          // malformed: skipped
		&net.IPAddr{IP: ip4("10.8.8.8")},                                    // not an IPNet: skipped
		(*net.IPNet)(nil),                                                   // skipped
	}
	want := mustPrefixes("172.18.0.0/24", "10.0.0.0/8", "192.168.7.0/24", "172.20.0.254/31", "127.0.0.0/8")
	got := ipv4InterfacePrefixes(addrs)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("ipv4InterfacePrefixes = %v, want %v", got, want)
	}
}

func TestRelayIfacePrefixCacheTTL(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	loads := 0
	fail := false
	c := &ifacePrefixCache{
		load: func() ([]net.Addr, error) {
			loads++
			if fail {
				return nil, errors.New("interface lookup failed")
			}
			bits := 24
			if loads > 1 {
				bits = 16
			}
			return []net.Addr{&net.IPNet{IP: ip4("172.18.0.1"), Mask: net.CIDRMask(bits, 32)}}, nil
		},
		now: func() time.Time { return now },
		ttl: time.Minute,
	}
	check := func(step string, wantLoads int, want string) {
		t.Helper()
		got := c.get()
		if loads != wantLoads || fmt.Sprint(got) != want {
			t.Fatalf("%s: get() = %v after %d loads, want %s after %d", step, got, loads, want, wantLoads)
		}
	}
	check("first use", 1, "[172.18.0.0/24]")
	now = now.Add(time.Minute - time.Nanosecond)
	check("within TTL", 1, "[172.18.0.0/24]")
	now = now.Add(time.Nanosecond)
	check("TTL expired", 2, "[172.18.0.0/16]")
	fail = true
	now = now.Add(time.Minute)
	check("failed reload keeps previous", 3, "[172.18.0.0/16]")
	check("failed reload is not retried within TTL", 3, "[172.18.0.0/16]")
}

// TestRelayDefaultInterfacePrefixesRejectAttachedBroadcast checks the production wiring:
// a DiscoveryV4 built by NewDiscoveryV4 consults this host's real interface prefixes.
func TestRelayDefaultInterfacePrefixesRejectAttachedBroadcast(t *testing.T) {
	t.Parallel()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skipf("net.InterfaceAddrs: %v", err)
	}
	var bcast net.IP
	for _, p := range ipv4InterfacePrefixes(addrs) {
		if p.Bits() < 31 {
			a := p.Masked().Addr().As4()
			binary.BigEndian.PutUint32(a[:], binary.BigEndian.Uint32(a[:])|^uint32(0)>>uint(p.Bits()))
			bcast = net.IP(a[:])
			break
		}
	}
	if bcast == nil {
		t.Skip("no attached IPv4 prefix shorter than /31")
	}
	d, err := NewDiscoveryV4(DiscoveryV4Config{Key: mustKey(t), ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Stop()
	// A loopback sender may relay every valid scope, so only the broadcast check can fire.
	n := &p2p.Enode{ID: mustKey(t).NodeID(), IP: bcast, UDP: 30303, TCP: 30303}
	if err := checkRelayNode(ip4("127.0.0.1"), n, d.localIPv4Prefixes()); !errors.Is(err, errRelayBroadcast) && !errors.Is(err, errRelayInvalidIP) {
		t.Fatalf("broadcast %v of an attached prefix: checkRelayNode = %v, want %v", bcast, err, errRelayBroadcast)
	}
	d.addCandidateNode(ip4("127.0.0.1"), n)
	if tableContains(d, n.ID) {
		t.Fatalf("broadcast %v of an attached prefix entered the routing table", bcast)
	}
}

func tableContains(d *DiscoveryV4, id p2p.NodeID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, b := range d.buckets {
		for _, n := range b {
			if n.ID == id {
				return true
			}
		}
	}
	return false
}

func TestAddCandidateNodeRelayFilter(t *testing.T) {
	t.Parallel()
	d, err := NewDiscoveryV4(DiscoveryV4Config{Key: mustKey(t), ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Stop()
	local := mustPrefixes("172.18.0.0/24")
	d.localPrefixes = func() []netip.Prefix { return local }

	cases := []struct {
		sender net.IP
		ip     net.IP
		udp    uint16
		want   bool
	}{
		{ip4("8.8.8.8"), ip4("127.0.0.1"), 30303, false},
		{ip4("8.8.8.8"), ip16("127.0.0.1"), 30303, false},
		{ip4("8.8.8.8"), ip16("::1"), 30303, false},
		{ip4("8.8.8.8"), ip4("10.1.2.3"), 30303, false},
		{ip4("8.8.8.8"), ip16("10.1.2.3"), 30303, false},
		{ip4("8.8.8.8"), ip4("169.254.169.254"), 30303, false},
		{ip4("8.8.8.8"), ip4("100.64.0.1"), 30303, false},
		{ip4("8.8.8.8"), ip16("fd00::1"), 30303, false},
		{ip4("8.8.8.8"), ip16("fe80::1"), 30303, false},
		{ip4("8.8.8.8"), ip4("192.0.2.1"), 30303, false},
		{ip4("8.8.8.8"), ip4("8.8.4.4"), 30303, true},
		{ip4("8.8.8.8"), ip16("2606:4700:4700::1111"), 30303, true},
		{ip4("100.64.0.9"), ip4("10.1.2.3"), 30303, false},
		{ip4("100.64.0.9"), ip4("100.64.0.10"), 30303, false},
		{ip16("64:ff9b:1::a00:9"), ip4("10.1.2.3"), 30303, false},
		{ip16("64:ff9b::a00:9"), ip4("192.168.1.2"), 30303, false},
		{ip4("192.168.1.1"), ip4("192.168.1.2"), 30303, true},
		{ip4("192.168.1.1"), ip4("100.64.0.10"), 30303, true},
		{ip4("192.168.1.1"), ip4("127.0.0.1"), 30303, false},
		{ip4("172.18.0.2"), ip4("172.18.0.255"), 30303, false}, // attached /24 broadcast
		{ip4("172.18.0.2"), ip4("172.18.0.0"), 30303, false},   // attached /24 network address
		{ip4("172.18.0.2"), ip4("172.18.0.7"), 30303, true},
		{ip4("127.0.0.1"), ip4("127.0.0.2"), 30303, true},
		{ip4("127.0.0.1"), ip4("192.0.2.2"), 30303, true},
		{ip4("127.0.0.1"), ip4("224.0.0.1"), 30303, false},
		{ip4("127.0.0.1"), ip16("ff02::1"), 30303, false},
		{ip4("127.0.0.1"), ip4("255.255.255.255"), 30303, false},
		{ip4("127.0.0.1"), ip4("9.9.9.9"), 0, false},
		{nil, ip4("10.0.0.1"), 30303, false},
	}
	for i, tc := range cases {
		n := &p2p.Enode{ID: mustKey(t).NodeID(), IP: tc.ip, UDP: tc.udp, TCP: 30303}
		d.addCandidateNode(tc.sender, n)
		if got := tableContains(d, n.ID); got != tc.want {
			t.Errorf("case %d: addCandidateNode(sender %v, %v:%d) in table = %v, want %v", i, tc.sender, tc.ip, tc.udp, got, tc.want)
		}
		if _, persisted := d.db.Node(n.ID); persisted {
			t.Errorf("case %d: relayed candidate %v must not be persisted to NodeDB", i, tc.ip)
		}
	}
}

// relayedRecord is a node record placed in a crafted PacketNeighbors. ip is written to
// the wire verbatim, so 16-byte IPv4-mapped forms reach the decoder unchanged.
type relayedRecord struct {
	name                          string
	ip                            net.IP
	udp                           uint16
	fromPublic, fromLAN, fromLoop bool
	id                            p2p.NodeID
}

func encodeRawNeighborsRLP(nodes []relayedRecord, exp uint64) []byte {
	var nodesBuf []byte
	for _, n := range nodes {
		var body []byte
		body = rlp.AppendBytes(body, n.ip)
		body = rlp.AppendUint64(body, uint64(n.udp))
		body = rlp.AppendUint64(body, uint64(n.udp))
		body = rlp.AppendBytes(body, n.id[:])
		nodesBuf = append(nodesBuf, rlp.AppendList(nil, body)...)
	}
	var body []byte
	body = rlp.AppendList(body, nodesBuf)
	body = rlp.AppendUint64(body, exp)
	return rlp.AppendList(nil, body)
}

// publicRecords returns n records on distinct globally routable IPv4 addresses, which
// every sender may relay.
func publicRecords(t *testing.T, n int) []relayedRecord {
	t.Helper()
	recs := make([]relayedRecord, n)
	for i := range recs {
		recs[i] = relayedRecord{
			name: fmt.Sprintf("public-%d", i),
			ip:   net.IP{8, 20, byte(i), 1},
			udp:  30303,
			id:   mustKey(t).NodeID(),
		}
	}
	return recs
}

// filteredFromPublic are destinations a public-trust sender may not relay.
var filteredFromPublic = []net.IP{
	ip4("127.0.0.1"), ip4("10.0.0.1"), ip4("192.168.1.1"), ip4("169.254.169.254"),
	ip4("100.64.0.1"), ip4("192.0.2.1"), ip16("fd00::1"), ip16("fe80::1"),
	ip16("::1"), ip4("224.0.0.1"), ip16("64:ff9b:1::a00:1"), ip4("172.16.0.1"),
}

// filteredRecords returns n records a public-trust sender may not relay.
func filteredRecords(t *testing.T, n int) []relayedRecord {
	t.Helper()
	recs := make([]relayedRecord, n)
	for i := range recs {
		ip := filteredFromPublic[i%len(filteredFromPublic)]
		recs[i] = relayedRecord{name: "filtered " + ip.String(), ip: ip, udp: 30303, id: mustKey(t).NodeID()}
	}
	return recs
}

// capturedPacket is a datagram DiscoveryV4 tried to send.
type capturedPacket struct {
	to    *net.UDPAddr
	ptype byte
	mac   [32]byte
}

// captureWriter replaces the UDP socket as DiscoveryV4's packet writer: datagrams are
// decoded and queued instead of sent, so tests can query peers on public or LAN
// addresses without any traffic leaving the host.
type captureWriter struct{ ch chan capturedPacket }

func (w *captureWriter) WriteToUDP(b []byte, addr *net.UDPAddr) (int, error) {
	_, mac, ptype, _, err := DecodeDiscV4Packet(b)
	if err != nil {
		return 0, err
	}
	select {
	case w.ch <- capturedPacket{to: addr, ptype: ptype, mac: mac}:
	default:
	}
	return len(b), nil
}

type findNodeResult struct {
	out []*p2p.Enode
	err error
}

const fakeRemotePort = 30303

// findNodeHarness drives one FindNode against a simulated remote peer at an arbitrary IP.
// Our datagrams are captured; the remote's are signed with its key and injected through
// handlePacket, exercising decode -> dispatch -> FindNode matcher -> addCandidateNode.
type findNodeHarness struct {
	t      *testing.T
	d      *DiscoveryV4
	w      *captureWriter
	key    *p2p.PrivateKey
	remote *p2p.Enode
	res    chan findNodeResult
}

// newFindNodeHarness builds the harness. With bonded, the remote already has a
// port-verified bond, so FindNode sends FINDNODE immediately; otherwise it pings first. local
// is the attached-prefix list used for the directed-broadcast check.
func newFindNodeHarness(t *testing.T, remoteIP net.IP, bonded bool, local []netip.Prefix) *findNodeHarness {
	t.Helper()
	d, err := NewDiscoveryV4(DiscoveryV4Config{Key: mustKey(t), ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Stop() })
	w := &captureWriter{ch: make(chan capturedPacket, 64)}
	d.out = w
	d.localPrefixes = func() []netip.Prefix { return local }

	key := mustKey(t)
	remote := &p2p.Enode{ID: key.NodeID(), IP: remoteIP, UDP: fakeRemotePort, TCP: fakeRemotePort}
	if bonded {
		// An IP-only bond no longer vouches for an endpoint (LUP-175): FindNode
		// skips the ping only for a bond verified at the remote's exact UDP port.
		if _, _, err := d.db.CommitBond(remote, true, time.Time{}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return &findNodeHarness{t: t, d: d, w: w, key: key, remote: remote}
}

func (h *findNodeHarness) start() {
	h.res = make(chan findNodeResult, 1)
	go func() {
		out, err := h.d.FindNode(context.Background(), h.remote, h.remote.ID)
		h.res <- findNodeResult{out, err}
	}()
}

// expect waits for the next datagram sent to the remote and checks its type.
func (h *findNodeHarness) expect(ptype byte) capturedPacket {
	h.t.Helper()
	select {
	case p := <-h.w.ch:
		if p.ptype != ptype {
			h.t.Fatalf("sent packet type %d, want %d", p.ptype, ptype)
		}
		if !p.to.IP.Equal(h.remote.IP) || p.to.Port != fakeRemotePort {
			h.t.Fatalf("sent packet to %v, want %v:%d", p.to, h.remote.IP, fakeRemotePort)
		}
		return p
	case <-time.After(5 * time.Second):
		h.t.Fatalf("no packet of type %d sent to the remote", ptype)
	}
	return capturedPacket{}
}

// inject delivers a datagram signed by the remote's key from fromIP.
func (h *findNodeHarness) inject(fromIP net.IP, ptype byte, payload []byte) {
	h.t.Helper()
	pkt, _, err := EncodeDiscV4Packet(h.key, ptype, payload)
	if err != nil {
		h.t.Fatal(err)
	}
	h.d.handlePacket(context.Background(), &net.UDPAddr{IP: fromIP, Port: fakeRemotePort}, pkt)
}

func (h *findNodeHarness) injectNeighbors(fromIP net.IP, recs []relayedRecord) {
	h.t.Helper()
	h.inject(fromIP, PacketNeighbors, encodeRawNeighborsRLP(recs, uint64(time.Now().Add(DiscV4Expiration).Unix())))
}

// pendingNeighbors counts registered NEIGHBORS matchers for the remote. dispatchReply
// removes a finished matcher and closes its doneCh synchronously inside handlePacket, so
// this deterministically tells whether the last injected datagram completed FindNode,
// i.e. whether FindNode returns now or only at DiscV4RespTimeout.
func (h *findNodeHarness) pendingNeighbors() int {
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	n := 0
	for _, p := range h.d.pending {
		if p.from == h.remote.ID && p.ptype == PacketNeighbors {
			n++
		}
	}
	return n
}

func (h *findNodeHarness) requirePending(step string, want int) {
	h.t.Helper()
	if got := h.pendingNeighbors(); got != want {
		h.t.Fatalf("%s: %d pending NEIGHBORS matchers, want %d", step, got, want)
	}
}

func (h *findNodeHarness) result() ([]*p2p.Enode, error) {
	h.t.Helper()
	select {
	case r := <-h.res:
		return r.out, r.err
	case <-time.After(5 * time.Second):
		h.t.Fatal("FindNode did not return")
	}
	return nil, nil
}

// requireExactly checks that out holds exactly the records in want and that none of the
// records in notWant were returned or entered the routing table.
func (h *findNodeHarness) requireExactly(out []*p2p.Enode, want, notWant []relayedRecord) {
	h.t.Helper()
	got := make(map[p2p.NodeID]bool, len(out))
	for _, n := range out {
		got[n.ID] = true
	}
	for _, r := range want {
		if !got[r.id] {
			h.t.Errorf("%s %v missing from FindNode result", r.name, r.ip)
		}
	}
	for _, r := range notWant {
		if got[r.id] {
			h.t.Errorf("%s %v must not be returned", r.name, r.ip)
		}
		if tableContains(h.d, r.id) {
			h.t.Errorf("%s %v must not enter the routing table", r.name, r.ip)
		}
	}
	if len(out) != len(want) {
		h.t.Errorf("FindNode returned %d records, want %d", len(out), len(want))
	}
}

// relayGroups are the PacketNeighbors payloads replayed from every sender. Each group
// fits one packet (<= DiscV4MaxNeighbors records).
func relayGroups(t *testing.T) map[string][]relayedRecord {
	groups := map[string][]relayedRecord{
		"ipv4": {
			{name: "loopback", ip: ip4("127.0.0.1"), udp: 30303, fromLoop: true},
			{name: "loopback /8", ip: ip4("127.8.9.10"), udp: 30303, fromLoop: true},
			{name: "10/8", ip: ip4("10.0.0.1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "172.16/12", ip: ip4("172.16.5.4"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "192.168/16", ip: ip4("192.168.1.1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "CGNAT", ip: ip4("100.64.1.1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "link-local metadata", ip: ip4("169.254.169.254"), udp: 80, fromLAN: true, fromLoop: true},
			{name: "TEST-NET-1", ip: ip4("192.0.2.1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "benchmarking", ip: ip4("198.18.0.1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "public", ip: ip4("8.8.4.4"), udp: 30303, fromPublic: true, fromLAN: true, fromLoop: true},
			{name: "multicast", ip: ip4("224.0.0.1"), udp: 30303},
			{name: "limited broadcast", ip: ip4("255.255.255.255"), udp: 30303},
		},
		"mapped+invalid": {
			{name: "mapped loopback", ip: ip16("127.0.0.1"), udp: 30303, fromLoop: true},
			{name: "mapped 10/8", ip: ip16("10.0.0.1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "mapped link-local", ip: ip16("169.254.169.254"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "mapped TEST-NET-3", ip: ip16("203.0.113.5"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "mapped public", ip: ip16("8.8.8.8"), udp: 30303, fromPublic: true, fromLAN: true, fromLoop: true},
			{name: "mapped multicast", ip: ip16("224.0.0.251"), udp: 30303},
			{name: "mapped broadcast", ip: ip16("255.255.255.255"), udp: 30303},
			{name: "unspecified", ip: ip4("0.0.0.0"), udp: 30303},
			{name: "this-network", ip: ip4("0.1.2.3"), udp: 30303},
			{name: "public UDP 0", ip: ip4("9.9.9.9"), udp: 0},
		},
		"ipv6": {
			{name: "v6 loopback", ip: ip16("::1"), udp: 30303, fromLoop: true},
			{name: "ULA", ip: ip16("fd12:3456::1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "link-local", ip: ip16("fe80::1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "site-local", ip: ip16("fec0::1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "local-use nat64", ip: ip16("64:ff9b:1::a00:1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "nat64 of 10/8", ip: ip16("64:ff9b::a00:1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "documentation", ip: ip16("2001:db8::1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "6to4", ip: ip16("2002:a00:1::1"), udp: 30303, fromLAN: true, fromLoop: true},
			{name: "public", ip: ip16("2606:4700:4700::1111"), udp: 30303, fromPublic: true, fromLAN: true, fromLoop: true},
			{name: "nat64 of public", ip: ip16("64:ff9b::808:808"), udp: 30303, fromPublic: true, fromLAN: true, fromLoop: true},
			{name: "all-nodes multicast", ip: ip16("ff02::1"), udp: 30303},
			{name: "unspecified", ip: ip16("::"), udp: 30303},
		},
	}
	for name, g := range groups {
		if len(g) > DiscV4MaxNeighbors {
			t.Fatalf("group %s has %d records, max %d per packet", name, len(g), DiscV4MaxNeighbors)
		}
		for i := range g {
			g[i].id = mustKey(t).NodeID()
		}
	}
	return groups
}

// TestDiscoveryV4FindNodeFiltersRelayedNeighborsBySender queries a peer at each sender
// address and has it answer from that same address (replies from any other address are
// ignored, see TestDiscoveryV4FindNodeRelayIgnoresRepliesFromUnqueriedIP). Each reply
// carries fewer than DiscV4BucketSize records and no terminator, so FindNode returns its
// filtered records at DiscV4RespTimeout.
func TestDiscoveryV4FindNodeFiltersRelayedNeighborsBySender(t *testing.T) {
	t.Parallel()
	senders := []struct {
		class string
		ip    net.IP
	}{
		{"public", ip4("8.8.8.8")},
		{"public", ip16("8.8.8.8")},
		{"public", ip16("2606:4700:4700::1111")},
		{"public", ip4("100.64.0.20")},        // CGNAT
		{"public", ip16("64:ff9b:1::a00:14")}, // local-use NAT64
		{"public", ip16("64:ff9b::a00:14")},   // well-known NAT64 of 10.0.0.20
		{"lan", ip4("192.168.1.20")},
		{"lan", ip16("10.0.0.20")},
		{"lan", ip16("fd00::20")},
		{"lan", ip4("169.254.10.1")},
		{"loopback", ip4("127.0.0.1")},
		{"loopback", ip16("127.0.0.1")},
		{"loopback", ip16("::1")},
	}
	for _, s := range senders {
		for gname, group := range relayGroups(t) {
			s, gname, group := s, gname, group
			t.Run(s.class+"/"+s.ip.String()+"/"+gname, func(t *testing.T) {
				t.Parallel()
				h := newFindNodeHarness(t, s.ip, true, nil)
				h.start()
				h.expect(PacketFindNode)
				h.injectNeighbors(s.ip, group)
				h.requirePending("after a short reply", 1)
				out, err := h.result()
				if err != nil {
					t.Fatalf("FindNode: %v", err)
				}
				var want, notWant []relayedRecord
				for _, r := range group {
					ok := map[string]bool{"public": r.fromPublic, "lan": r.fromLAN, "loopback": r.fromLoop}[s.class]
					if ok {
						want = append(want, r)
						if !tableContains(h.d, r.id) {
							t.Errorf("%s %v from %s sender %v: not added to the routing table", r.name, r.ip, s.class, s.ip)
						}
					} else {
						notWant = append(notWant, r)
					}
				}
				h.requireExactly(out, want, notWant)
			})
		}
	}
}

// TestDiscoveryV4FindNodeRelayIgnoresRepliesFromUnqueriedIP pins Codex finding 2: a
// NEIGHBORS datagram signed by the queried NodeID but arriving from another IP must not
// contribute records, mark the request answered or complete the matcher, and a later
// reply from the queried IP still completes it.
func TestDiscoveryV4FindNodeRelayIgnoresRepliesFromUnqueriedIP(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                      string
		queried, spoofed, genuine net.IP
	}{
		{"public", ip4("8.8.8.8"), ip4("9.9.9.9"), ip4("8.8.8.8")},
		{"mapped query, v4 reply", ip16("8.8.8.8"), ip4("8.8.4.4"), ip4("8.8.8.8")},
		{"v4 query, mapped reply", ip4("8.8.8.8"), ip16("8.8.4.4"), ip16("8.8.8.8")},
		{"LAN", ip4("192.168.1.20"), ip4("192.168.1.21"), ip16("192.168.1.20")},
		{"loopback query, LAN spoof", ip4("127.0.0.1"), ip4("10.0.0.1"), ip4("127.0.0.1")},
		{"public query, loopback spoof", ip4("8.8.8.8"), ip4("127.0.0.1"), ip4("8.8.8.8")},
		{"IPv6", ip16("2606:4700:4700::1111"), ip16("2606:4700:4700::1001"), ip16("2606:4700:4700::1111")},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFindNodeHarness(t, tc.queried, true, nil)
			h.start()
			h.expect(PacketFindNode)

			// A full bucket plus an empty terminator from the wrong source: any one of
			// these would complete the request if it were matched.
			spoofed := publicRecords(t, DiscV4BucketSize)
			h.injectNeighbors(tc.spoofed, spoofed[:DiscV4MaxNeighbors])
			h.injectNeighbors(tc.spoofed, spoofed[DiscV4MaxNeighbors:])
			h.injectNeighbors(tc.spoofed, nil)
			h.requirePending("after spoofed replies", 1)
			select {
			case r := <-h.res:
				t.Fatalf("FindNode returned after spoofed replies only: %d records, err %v", len(r.out), r.err)
			default:
			}

			genuine := publicRecords(t, DiscV4BucketSize)
			h.injectNeighbors(tc.genuine, genuine[:DiscV4MaxNeighbors])
			h.requirePending("after the first genuine datagram", 1)
			h.injectNeighbors(tc.genuine, genuine[DiscV4MaxNeighbors:])
			h.requirePending("after the second genuine datagram", 0)
			out, err := h.result()
			if err != nil {
				t.Fatalf("FindNode: %v", err)
			}
			h.requireExactly(out, genuine, spoofed)
		})
	}

	t.Run("spoofed only times out", func(t *testing.T) {
		t.Parallel()
		h := newFindNodeHarness(t, ip4("8.8.8.8"), true, nil)
		h.start()
		h.expect(PacketFindNode)
		spoofed := publicRecords(t, DiscV4BucketSize)
		h.injectNeighbors(ip4("9.9.9.9"), spoofed[:DiscV4MaxNeighbors])
		h.injectNeighbors(ip4("9.9.9.9"), spoofed[DiscV4MaxNeighbors:])
		h.injectNeighbors(ip4("9.9.9.9"), nil)
		out, err := h.result()
		if !errors.Is(err, ErrDiscTimeout) {
			t.Fatalf("FindNode with only spoofed replies = %d records, err %v; want ErrDiscTimeout", len(out), err)
		}
		if fails := h.d.db.FindFails(h.remote.ID); fails != 1 {
			t.Fatalf("findFails = %d, want 1 (spoofed replies must not count as an answer)", fails)
		}
		h.requireExactly(nil, nil, spoofed)
	})
}

// TestDiscoveryV4FindNodeRelaySpoofedReplyDoesNotSuppressFreshBondRetry pins the second
// half of Codex finding 2: after a fresh bond, FindNode re-sends FINDNODE after 40ms
// unless a reply arrived. A NEIGHBORS datagram from another IP is not that reply.
func TestDiscoveryV4FindNodeRelaySpoofedReplyDoesNotSuppressFreshBondRetry(t *testing.T) {
	t.Parallel()
	queried := ip4("8.8.8.8")
	h := newFindNodeHarness(t, queried, false, nil)
	h.start()

	// Complete the fresh bond: answer our PING with a PONG from the queried endpoint.
	ping := h.expect(PacketPing)
	h.inject(queried, PacketPong, encodePongRLP(pongPacket{
		To:         rpcEndpoint{IP: ip4("127.0.0.1"), UDP: 1, TCP: 1},
		ReplyTok:   ping.mac,
		Expiration: uint64(time.Now().Add(DiscV4Expiration).Unix()),
	}))
	h.expect(PacketFindNode)

	spoofed := publicRecords(t, 4)
	h.injectNeighbors(ip4("9.9.9.9"), spoofed)
	h.expect(PacketFindNode) // the fresh-bond retry still fires
	h.requirePending("after the spoofed reply", 1)

	genuine := publicRecords(t, DiscV4BucketSize)
	h.injectNeighbors(queried, genuine[DiscV4MaxNeighbors:])
	h.injectNeighbors(queried, genuine[:DiscV4MaxNeighbors])
	h.requirePending("after the genuine reply", 0)
	out, err := h.result()
	if err != nil {
		t.Fatalf("FindNode: %v", err)
	}
	h.requireExactly(out, genuine, spoofed)
}

// TestDiscoveryV4FindNodeRelayMultiPacketCompletion pins Codex finding 3: FindNode counts
// every received record (nreceived) separately from the records it accepts, finishes as
// soon as DiscV4BucketSize records arrived in any datagram order or the peer sends an
// explicit empty datagram, and otherwise waits for DiscV4RespTimeout. No case uses a
// synthetic empty terminator unless it is the case under test.
func TestDiscoveryV4FindNodeRelayMultiPacketCompletion(t *testing.T) {
	t.Parallel()
	type datagram struct{ valid, filtered int }
	cases := []struct {
		name    string
		packets []datagram
		// pending is the number of registered matchers after each datagram: 1 = still
		// collecting, 0 = finished by that datagram.
		pending []int
	}{
		{"12 valid then 4 filtered", []datagram{{12, 0}, {0, 4}}, []int{1, 0}},
		{"4 filtered then 12 valid", []datagram{{0, 4}, {12, 0}}, []int{1, 0}},
		{"12 valid then 3 valid + 1 filtered", []datagram{{12, 0}, {3, 1}}, []int{1, 0}},
		{"3 valid + 1 filtered then 12 valid", []datagram{{3, 1}, {12, 0}}, []int{1, 0}},
		{"12 filtered then 4 filtered", []datagram{{0, 12}, {0, 4}}, []int{1, 0}},
		// Fewer than DiscV4BucketSize records: a later sibling may still be in flight, so
		// FindNode waits for the timeout and then returns what it accepted, without error.
		{"4 filtered only", []datagram{{0, 4}}, []int{1}},
		{"5 valid only", []datagram{{5, 0}}, []int{1}},
		{"12 valid only", []datagram{{12, 0}}, []int{1}},
		// An explicit empty datagram is the peer's "table empty" answer.
		{"explicit empty", []datagram{{0, 0}}, []int{0}},
		{"5 valid then explicit empty", []datagram{{5, 0}, {0, 0}}, []int{1, 0}},
	}
	queried := ip4("8.8.8.8") // public sender: LAN, loopback and special records are filtered
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFindNodeHarness(t, queried, true, nil)
			h.start()
			h.expect(PacketFindNode)
			var valid, filtered []relayedRecord
			for i, p := range tc.packets {
				v, f := publicRecords(t, p.valid), filteredRecords(t, p.filtered)
				valid, filtered = append(valid, v...), append(filtered, f...)
				h.injectNeighbors(queried, append(v, f...))
				h.requirePending(fmt.Sprintf("after datagram %d", i+1), tc.pending[i])
			}
			out, err := h.result()
			if err != nil {
				t.Fatalf("FindNode: %v", err)
			}
			h.requireExactly(out, valid, filtered)
		})
	}
}

// TestDiscoveryV4FindNodeRelayDirectedBroadcastByAttachedPrefix pins Codex finding 4 end
// to end: the same records relayed by the same LAN peer are judged against this host's
// attached prefixes.
func TestDiscoveryV4FindNodeRelayDirectedBroadcastByAttachedPrefix(t *testing.T) {
	t.Parallel()
	queried := ip4("172.18.0.2")
	cases := []struct {
		name  string
		local []netip.Prefix
		// accepted reports, per record name, whether it is accepted under local.
		accepted map[string]bool
	}{
		{"/24", mustPrefixes("172.18.0.0/24"), map[string]bool{
			"172.18.0.255": false, "mapped 172.18.0.255": false, "172.18.0.0": false,
			"172.18.1.0": true, "172.18.0.7": true, "255.255.255.255": false,
		}},
		{"/16", mustPrefixes("172.18.0.0/16"), map[string]bool{
			"172.18.0.255": true, "mapped 172.18.0.255": true, "172.18.0.0": false,
			"172.18.1.0": true, "172.18.0.7": true, "255.255.255.255": false,
		}},
		{"/31", mustPrefixes("172.18.0.254/31"), map[string]bool{
			"172.18.0.255": true, "mapped 172.18.0.255": true, "172.18.0.0": true,
			"172.18.1.0": true, "172.18.0.7": true, "255.255.255.255": false,
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recs := []relayedRecord{
				{name: "172.18.0.255", ip: ip4("172.18.0.255")},
				{name: "mapped 172.18.0.255", ip: ip16("172.18.0.255")},
				{name: "172.18.0.0", ip: ip4("172.18.0.0")},
				{name: "172.18.1.0", ip: ip4("172.18.1.0")},
				{name: "172.18.0.7", ip: ip4("172.18.0.7")},
				{name: "255.255.255.255", ip: ip4("255.255.255.255")},
			}
			var want, notWant []relayedRecord
			for i := range recs {
				recs[i].udp, recs[i].id = 30303, mustKey(t).NodeID()
				if tc.accepted[recs[i].name] {
					want = append(want, recs[i])
				} else {
					notWant = append(notWant, recs[i])
				}
			}
			h := newFindNodeHarness(t, queried, true, tc.local)
			h.start()
			h.expect(PacketFindNode)
			h.injectNeighbors(queried, recs)
			out, err := h.result()
			if err != nil {
				t.Fatalf("FindNode: %v", err)
			}
			h.requireExactly(out, want, notWant)
		})
	}
}

// TestDiscoveryV4FindNodeLoopbackDevnetRelays runs the full UDP path between two
// loopback peers: a loopback sender may still relay loopback, LAN, special-purpose and
// public endpoints (single-host devnets), but never multicast, broadcast, this-network or
// UDP-port-0 records.
func TestDiscoveryV4FindNodeLoopbackDevnetRelays(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyA, keyB := mustKey(t), mustKey(t)
	discA, err := NewDiscoveryV4(DiscoveryV4Config{Key: keyA, ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	defer discA.Stop()
	discB, err := NewDiscoveryV4(DiscoveryV4Config{Key: keyB, ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	defer discB.Stop()

	type entry struct {
		ip    net.IP
		udp   uint16
		valid bool
	}
	// 15 entries, so discB's Closest(16) returns all of them alongside discA and its reply
	// reaches DiscV4BucketSize records.
	entries := []entry{
		{ip4("127.0.0.2"), 30303, true},
		{ip16("::1"), 30303, true},
		{ip4("10.0.0.1"), 30303, true},
		{ip4("100.64.0.1"), 30303, true},
		{ip4("169.254.169.254"), 30303, true},
		{ip16("fd00::1"), 30303, true},
		{ip4("192.0.2.1"), 30303, true},
		{ip16("2001:db8::1"), 30303, true},
		{ip4("8.8.8.8"), 30303, true},
		{ip16("2606:4700:4700::1111"), 30303, true},
		{ip4("224.0.0.1"), 30303, false},
		{ip4("255.255.255.255"), 30303, false},
		{ip4("0.1.2.3"), 30303, false},
		{ip16("ff02::1"), 30303, false},
		{ip4("8.8.4.4"), 0, false},
	}
	ids := make([]p2p.NodeID, len(entries))
	for i, e := range entries {
		ids[i] = mustKey(t).NodeID()
		discB.AddNode(&p2p.Enode{ID: ids[i], IP: e.ip, UDP: e.udp, TCP: 30303})
	}

	if err := discA.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := discB.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// Establish the IP-bound bond in both directions before FINDNODE.
	if err := discA.Ping(ctx, discB.SelfEnode()); err != nil {
		t.Fatalf("discA.Ping(B): %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !discB.db.HasBondWithIP(keyA.NodeID(), ip4("127.0.0.1"), DiscV4BondExpiration) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !discB.db.HasBondWithIP(keyA.NodeID(), ip4("127.0.0.1"), DiscV4BondExpiration) {
		t.Fatal("discB never bonded discA at 127.0.0.1")
	}

	out, err := discA.FindNode(ctx, discB.SelfEnode(), keyA.NodeID())
	if err != nil {
		t.Fatalf("FindNode: %v", err)
	}
	returned := make(map[p2p.NodeID]bool, len(out))
	for _, n := range out {
		returned[n.ID] = true
	}
	wantReturned := 0
	for i, e := range entries {
		if e.valid {
			wantReturned++
		}
		if returned[ids[i]] != e.valid {
			t.Errorf("%v:%d relayed by loopback peer: returned=%v, want %v", e.ip, e.udp, returned[ids[i]], e.valid)
		}
		if tableContains(discA, ids[i]) != e.valid {
			t.Errorf("%v:%d relayed by loopback peer: in table=%v, want %v", e.ip, e.udp, !e.valid, e.valid)
		}
	}
	if len(out) != wantReturned {
		t.Errorf("FindNode returned %d records, want %d", len(out), wantReturned)
	}
}
