package libp2p

import (
	"fmt"
	"net"

	ma "github.com/multiformats/go-multiaddr"
)

// Special origin group labels for non-direct connections (spec/08 §1.3).
const (
	OriginRelayed    = "relayed"
	OriginUnobserved = "unobserved"
)

// ReservedOutbound returns the number of peer slots reserved exclusively for
// outbound connections: min(minConn, maxPeers/2) (spec/08 §1.3).
func ReservedOutbound(minConn, maxPeers int) int {
	if minConn < 0 || maxPeers <= 0 {
		return 0
	}
	half := maxPeers / 2
	if minConn < half {
		return minConn
	}
	return half
}

// MaxInbound returns the maximum number of inbound peers permitted given
// minConnectedPeers and maxPeers (e.g., 60 - 16 = 44).
func MaxInbound(minConn, maxPeers int) int {
	if maxPeers <= 0 {
		return 0
	}
	m := maxPeers - ReservedOutbound(minConn, maxPeers)
	if m < 0 {
		return 0
	}
	return m
}

// MaxInboundPerOrigin returns the per-origin-group inbound cap:
// max(maxInbound/4, 2) (spec/08 §1.3; e.g., max(44/4, 2) = 11).
func MaxInboundPerOrigin(maxInbound int) int {
	q := maxInbound / 4
	if q < 2 {
		return 2
	}
	return q
}

// isExemptIP reports whether ip is private, loopback, link-local, or unspecified.
func isExemptIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified()
}

// ipv4OriginGroup formats the /16 origin group label for a 4-byte IPv4 address.
func ipv4OriginGroup(ip4 []byte) string {
	return fmt.Sprintf("ipv4:%d.%d.0.0/16", ip4[0], ip4[1])
}

// tunneledIPv4 extracts the IPv4 address that an IPv6 transition address is
// routed to, for the transition mechanisms whose /48 would otherwise let one
// IPv4 host spread across many IPv6 origin groups:
//
//   - 6to4 (RFC 3056, 2002::/16): 2002:WWXX:YYZZ::/48 embeds the IPv4 /32
//     WW.XX.YY.ZZ in bytes 2..5. Return traffic is encapsulated to that IPv4,
//     so each /48 maps one-to-one onto an IPv4 /32. A single IPv4 /16 would
//     otherwise yield 65,536 distinct "ipv6:2002:wwxx:..../48" groups.
//   - Teredo (RFC 4380, 2001:0::/32): bytes 4..7 hold the Teredo server IPv4,
//     which the client picks and which data delivery does not depend on.
//     Bytes 4..5 fall inside the /48, so one client could otherwise pick
//     65,536 /48 groups. Bytes 12..15 hold the client's mapped (NAT-external)
//     IPv4 with every bit inverted. Relays deliver to that address, so it
//     identifies the origin.
//
// Other IPv4-embedding forms need no special case:
//   - IPv4-mapped ::ffff:0:0/96 is folded to IPv4 by net.IP.To4 before this
//     is called.
//   - NAT64 64:ff9b::/96 (RFC 6052), local-use 64:ff9b:1::/48 (RFC 8215), SIIT
//     ::ffff:0:0:0/96 and IPv4-compatible ::/96 each fit inside one /48. They
//     collapse to one group and cannot be split.
//   - ISATAP embeds IPv4 in the interface identifier (bytes 8..15), which the
//     /48 mask drops.
func tunneledIPv4(ip16 net.IP) (net.IP, bool) {
	switch {
	case ip16[0] == 0x20 && ip16[1] == 0x02: // 6to4 2002::/16
		return net.IPv4(ip16[2], ip16[3], ip16[4], ip16[5]).To4(), true
	case ip16[0] == 0x20 && ip16[1] == 0x01 && ip16[2] == 0x00 && ip16[3] == 0x00: // Teredo 2001:0::/32
		return net.IPv4(^ip16[12], ^ip16[13], ^ip16[14], ^ip16[15]).To4(), true
	}
	return nil, false
}

// OriginGroupFromIP classifies a net.IP into a /16 IPv4 or /48 IPv6 origin group
// and reports whether it is exempt (private/loopback/link-local).
//
// 6to4 and Teredo addresses are grouped by the /16 of the IPv4 address they
// tunnel to (see tunneledIPv4). That puts them in the same group as native
// traffic from that IPv4 /16.
//
// Exemption is decided only by the observed (outer) address, never by an
// embedded IPv4. 2002::/16 and 2001:0::/32 are global unicast, so 6to4 and
// Teredo addresses never get an address-based exemption (bootstrap identity
// exemption is applied by the caller). An embedded private, loopback or
// link-local IPv4 is never a valid tunnel endpoint (RFC 3056, RFC 3964,
// RFC 4380), so exempting on it would let anyone with such an address skip
// the per-origin cap. The IPv4-mapped form is the one exception, because it is a
// dual-stack socket's representation of a real IPv4 peer. net.IP.To4 folds it
// to IPv4 first, and it is classified like any other IPv4 address.
func OriginGroupFromIP(ip net.IP) (group string, exempt bool) {
	if ip == nil {
		return OriginUnobserved, false
	}
	exempt = isExemptIP(ip)
	if ip4 := ip.To4(); ip4 != nil {
		return ipv4OriginGroup(ip4), exempt
	}
	ip16 := ip.To16()
	if ip16 == nil {
		return OriginUnobserved, false
	}
	if v4, ok := tunneledIPv4(ip16); ok {
		return ipv4OriginGroup(v4), exempt
	}
	masked := make(net.IP, net.IPv6len)
	copy(masked[:6], ip16[:6])
	return fmt.Sprintf("ipv6:%s/48", masked.String()), exempt
}

// OriginGroup classifies a libp2p multiaddr into its Eclipse-defense origin group
// (/16 IPv4, /48 IPv6, "relayed", or "unobserved") and reports whether it is exempt
// from per-origin inbound limits (private/loopback). /ip6 6to4 and Teredo
// addresses go into the /16 group of their tunneled IPv4 (see OriginGroupFromIP).
func OriginGroup(addr ma.Multiaddr) (group string, exempt bool) {
	if addr == nil {
		return OriginUnobserved, false
	}
	if _, err := addr.ValueForProtocol(ma.P_CIRCUIT); err == nil {
		return OriginRelayed, false
	}
	if v4, err := addr.ValueForProtocol(ma.P_IP4); err == nil {
		return OriginGroupFromIP(net.ParseIP(v4))
	}
	if v6, err := addr.ValueForProtocol(ma.P_IP6); err == nil {
		return OriginGroupFromIP(net.ParseIP(v6))
	}
	return OriginUnobserved, false
}

// OriginGroupFromAddrs picks the canonical origin group across a peer's multiaddrs.
// Bootstrap peers are always marked exempt from inbound per-origin caps.
func OriginGroupFromAddrs(addrs []ma.Multiaddr, isBootstrap bool) (group string, exempt bool) {
	group = OriginUnobserved
	seenRelayed := false
	for _, a := range addrs {
		g, ex := OriginGroup(a)
		if g == OriginRelayed {
			seenRelayed = true
			continue
		}
		if g != OriginUnobserved {
			group = g
			exempt = ex
			break
		}
	}
	if group == OriginUnobserved && seenRelayed {
		group = OriginRelayed
	}
	if isBootstrap {
		exempt = true
	}
	return group, exempt
}
